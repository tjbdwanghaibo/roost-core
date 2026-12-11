package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute/gateclient"
	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	core "github.com/tjbdwanghaibo/roost-core/infra/base/worker"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

const playerSetupTimeout = 12 * time.Second

func playerPause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return context.Cause(ctx)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
func playerEndpoint(ctx context.Context, dir string) (string, error) {
	for {
		b, err := os.ReadFile(filepath.Join(dir, "gate.json"))
		if err == nil {
			var m struct{ Addr string }
			if e := json.Unmarshal(b, &m); e != nil {
				return "", e
			}
			a, e := netip.ParseAddrPort(m.Addr)
			if e != nil || !a.Addr().Unmap().IsLoopback() || a.Port() == 0 {
				return "", errors.New("players require numeric loopback Gate TCP endpoint")
			}
			return m.Addr, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if e := playerPause(ctx, 50*time.Millisecond); e != nil {
			return "", e
		}
	}
}

type playerCommand struct {
	in  arena.Input
	due time.Time
}

// 读协程和写协程互不等待。每席只留一个待发 intent；异步 TCP 写并不算权威采纳。
// 写端按固定席位在每个复制拍内均摊，不让 50 席在同一微秒一齐抢 Gate。
func playerWriter(ctx context.Context, cfg benchConfig, m *playerConn, h *gateclient.Handle, ch <-chan playerCommand) error {
	r := m.row
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case cmd := <-ch:
			if d := time.Until(cmd.due); d > 0 {
				timer.Reset(d)
				select {
				case <-ctx.Done():
					return nil
				case <-timer.C:
				}
			}
			if ctx.Err() != nil {
				return nil
			}
			_, end := cfg.Window()
			if end != 0 && time.Now().UnixNano() >= end {
				continue
			}
			before := m.inputWrites
			seq, e := h.Submit(cmd.in)
			if e != nil {
				return fmt.Errorf("submit input at observed tick %d: %w", cmd.in.SeenTick, e)
			}
			r.InputsAll++
			if m.inputWrites != before+1 {
				return errors.New("input write did not produce exactly one complete RS packet")
			}
			if playerInWindow(m.lastInputWriteNS, cfg) {
				r.Inputs++
				if r.FirstInputSeq == 0 {
					r.FirstInputSeq = seq
				}
				r.LastInputSeq = seq
				switch cmd.in.Action {
				case "fire":
					r.FireInputs++
				case "bolt":
					r.BoltInputs++
				}
			}
		}
	}
}
func playerSession(parent context.Context, cfg benchConfig, pool *core.Pool[job], r *playerRow, addr, ticket string, pad playerPad, mark func(bool)) (ret error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	// Only one Dial ever, even after an authentication, access or stream failure.
	r.Stage = "dial"
	r.Attempted = true
	conn, e := (&net.Dialer{Timeout: playerSetupTimeout}).DialContext(ctx, "tcp", addr)
	if e != nil {
		return e
	}
	r.LocalTCP = conn.LocalAddr().String()
	m := &playerConn{Conn: conn, cfg: cfg, row: r, inputID: cfg.Catalog().IDs().FPSInput}
	defer func() { r.LastSocketReadNS = m.lastReadNS }()
	r.Stage = "authenticate"
	client, e := gateclient.Open(ctx, m, ticket, 1, gateclient.Config{Catalog: cfg.Catalog(), Timeout: playerSetupTimeout})
	if e != nil {
		return e
	}
	defer client.Close()
	r.LoggedIn = true
	r.Stage = "control-ack"
	if e = m.SetReadDeadline(time.Now().Add(playerSetupTimeout)); e != nil {
		return e
	}
	seq, e := client.Heartbeat()
	if e != nil {
		return e
	}
	ack, e := client.Read()
	if e != nil {
		return e
	}
	if ack.Kind != gateclient.GamePacket || ack.MsgID != 0 || ack.Seq != seq || ack.Game == nil || ack.Game.Flags != 0 || len(ack.Game.Payload) != 0 {
		return errors.New("invalid fixed heartbeat acknowledgement")
	}
	r.ControlACK = true
	r.Stage = "access"
	if e = m.SetReadDeadline(time.Now().Add(playerSetupTimeout)); e != nil {
		return e
	}
	r.AccessSeq, e = client.Access(gateclient.AccessRequest{RequestID: 10400, ResponseID: 10400, RoomID: cfg.roomID(), Epoch: 1, Round: 1, FrameMode: sessroute.FrameShots})
	if e != nil {
		return e
	}
	pilot := gatePilot{id: uint64(r.Seat), pad: pad, goal: (r.Seat - 1) % len(pad.Goals)}
	var prev fpsrep.Sample
	var lastSource int64
	var h *gateclient.Handle
	ch := make(chan playerCommand, 1)
	var writerDone chan struct{}
	var writerErr error // written only by writer; read after writerDone closes
	defer func() {
		if writerDone != nil {
			cancel(nil)
			<-writerDone
			if writerErr != nil && !errors.Is(ret, writerErr) {
				ret = errors.Join(ret, writerErr)
			}
		}
	}()
	for {
		if r.Baseline {
			deadline := time.Now().Add(7 * time.Second)
			if _, end := cfg.Window(); end != 0 {
				drain := time.Unix(0, end).Add(7 * time.Second)
				if drain.Before(deadline) {
					deadline = drain
				}
			}
			if e = m.SetReadDeadline(deadline); e != nil {
				return e
			}
		}
		before := r.RxAll
		event, e := client.Read()
		if e != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return fmt.Errorf("read after tick %d: %w", r.LastReadTick, e)
		}
		actual := r.RxAll - before
		if actual != uint64(event.WireBytes) {
			return fmt.Errorf("SDK packet length %d != actual TCP bytes %d", event.WireBytes, actual)
		}
		switch event.Kind {
		case gateclient.Installed:
			if h != nil || event.Handle == nil || event.MsgID != 10400 || event.Seq != r.AccessSeq {
				return errors.New("unexpected or duplicate admission")
			}
			h = event.Handle
			a := h.Admission()
			if a.Seat != uint64(r.Seat) {
				return fmt.Errorf("admission for wrong seat %d", a.Seat)
			}
			r.Stage = "baseline"
			r.RouteTag, r.WorldEpoch, r.AdmissionAcceptedSeq = a.RouteTag, a.WorldEpoch, a.LastAcceptedSeq
			if e = m.SetReadDeadline(time.Now().Add(playerSetupTimeout)); e != nil {
				return e
			}
			writerDone = make(chan struct{})
			if e = pool.TryGo(job(func() {
				defer close(writerDone)
				defer func() {
					if p := recover(); p != nil {
						writerErr = fmt.Errorf("writer panic: %v", p)
						cancel(writerErr)
					}
				}()
				if writerErr = playerWriter(ctx, cfg, m, h, ch); writerErr != nil {
					cancel(writerErr)
				}
			}), func(j job) { j() }); e != nil {
				close(writerDone)
				return e
			}
		case gateclient.FrameReceived:
			f := event.Frame
			if f == nil || event.Handle != h || h == nil || event.MsgID != cfg.Catalog().IDs().FPSFrameShots {
				return errors.New("frame outside negotiated shots stream")
			}
			me, ok := f.Objects[uint64(r.Seat)]
			if err := r.checkFrame(f, me, ok, lastSource); err != nil {
				return err
			}
			prevSource := lastSource
			lastSource = f.SourceUnixNano
			r.ReadFrames++
			r.LastReadTick = f.Tick
			if !r.Baseline {
				r.Baseline = true
				r.BaselineTick, r.BaselineNS = f.Tick, f.SourceUnixNano
				r.Stage = "stream"
				mark(true)
			}
			start, end := cfg.Window()
			if start != 0 && f.SourceUnixNano >= end {
				r.Tail = true
				r.Stage = "complete"
				return nil
			}
			if start != 0 && f.SourceUnixNano >= start {
				if r.Frames == 0 && prevSource >= start {
					return errors.New("formal window was not published before the first in-window frame")
				}
				if e = r.observe(f, me, prev, m.lastReadNS, actual); e != nil {
					return e
				}
			}
			prev = me
			if in, ok := pilot.intent(f, me); ok {
				slot := (r.Seat - 1) / 2
				phase := time.Duration(slot) * 28 * time.Millisecond / time.Duration(max(1, (cfg.Players+1)/2))
				cmd := playerCommand{in, time.Unix(0, m.lastReadNS).Add(phase)}
				select {
				case ch <- cmd:
				default:
					r.LateIntents++
				}
			}
		case gateclient.Closed, gateclient.Fenced:
			reason := "no active handle"
			if h != nil {
				_, reason = h.Status()
			}
			return fmt.Errorf("route %s after tick %d: %s", event.Kind, r.LastReadTick, reason)
		default:
			var accessErr *gateclient.AccessError
			if h == nil && event.Kind == gateclient.Rejected && event.MsgID == serverAccessID && event.Seq == r.AccessSeq && errors.As(event.Fault, &accessErr) && accessErr.Code == 1 && accessErr.Reason == fpsroute.ErrCapacity.Error() {
				r.Stage = "capacity-rejected"
				r.CapacityRejected = true
				return nil
			}
			if event.Fault != nil {
				return fmt.Errorf("SDK %s after tick %d: %w", event.Kind, r.LastReadTick, event.Fault)
			}
			return fmt.Errorf("unexpected SDK event %q id %d after tick %d", event.Kind, event.MsgID, r.LastReadTick)
		}
	}
}

// Tick/epoch/size are actual stream invariants. Wall rollback is still a strict
// timing failure, but diagnostic clients must not disconnect a healthy transport
// and turn the rest of an owner memory measurement into an idle-world trial.
func (r *playerRow) checkFrame(f *gateclient.Frame, me fpsrep.Sample, found bool, prevWall int64) error {
	if !found || me.Kind != arena.Player || me.SourceTick != f.Tick || f.WorldEpoch != r.WorldEpoch || r.LastReadTick != 0 && f.Tick != r.LastReadTick+2 || f.WireBytes != f.PayloadBytes+wire.HeaderSize || f.PayloadBytes != sessroute.EnvelopeSize(r.RouteTag, f.BodyBytes) {
		return fmt.Errorf("self/epoch/tick/length invariant at tick %d after %d", f.Tick, r.LastReadTick)
	}
	if f.SourceUnixNano < prevWall {
		if !r.observeWall {
			return fmt.Errorf("source wall time regressed at tick %d after %d", f.Tick, r.LastReadTick)
		}
		r.WallRegressions++
		r.LargestRollbackNS = max(r.LargestRollbackNS, prevWall-f.SourceUnixNano)
	}
	return nil
}

// clients-ready covers EVERY requested seat, not just admitted ones. Failure of
// one owned socket does not cancel any other socket or trigger a replacement.
func runPlayers(parent context.Context, cfg benchConfig) error {
	if cfg.Players < 1 || cfg.Players > 100 {
		return fmt.Errorf("invalid player count %d", cfg.Players)
	}
	rows := make([]playerRow, cfg.Players*cfg.roomCount())
	for i := range rows {
		rows[i].Seat = i%cfg.Players + 1
		rows[i].RoomID = cfg.scoped(i / cfg.Players).roomID()
		rows[i].PlayerID = i + 1
		rows[i].observeWall = cfg.ObserveOwnerRuntime
		if cfg.Seconds > 60 {
			rows[i].hist = new(delayHistogram)
		}
		if cfg.roomCount() > 1 {
			rows[i].initSourceTrace()
		}
		rows[i].Stage = "setup"
	}
	failSetup := func(err error) error {
		for i := range rows {
			rows[i].Error = err.Error()
		}
		return saveAllPlayerResults(cfg, rows, err)
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.Warm+cfg.Seconds+90)*time.Second)
	defer cancel()
	boot, stop := context.WithTimeout(ctx, 18*time.Second)
	addr, e := playerEndpoint(boot, cfg.Dir)
	stop()
	if e != nil {
		return failSetup(e)
	}
	if len(cfg.Tickets) != len(rows) || cfg.Catalog() == nil {
		return failSetup(errors.New("invalid roster/catalog"))
	}
	pads, e := playerPads(cfg.Level, cfg.Players)
	if e != nil {
		return failSetup(e)
	}
	// Exactly N long-lived readers and at most one writer per reader => <=2N
	// TryGo jobs. Hashed fixed-worker queues would serialize permanent readers.
	pool := core.NewPool(core.PoolConfig{Name: "fpsgatebench.players", WorkerNum: 1, QueueCap: 1}, func(j job) { j() })
	pool.Start()
	defer pool.Stop()
	type status struct {
		room     int
		baseline bool
	}
	ready := make(chan status, len(rows))
	done := make(chan struct{}, len(rows))
	launch := time.Now()
	for i := range rows {
		r := &rows[i]
		ri := i / cfg.Players
		sc := cfg.scoped(ri)
		e = pool.TryGo(job(func() {
			defer func() { done <- struct{}{} }()
			marked := false
			mark := func(ok bool) {
				if !marked {
					ready <- status{ri, ok}
					marked = true
				}
			}
			defer func() {
				if p := recover(); p != nil {
					r.Error = fmt.Sprintf("client panic: %v", p)
				}
				mark(false)
			}()
			if e := playerPause(ctx, time.Until(launch.Add(time.Duration((r.Seat-1)*cfg.roomCount()+ri)*20*time.Millisecond/time.Duration(cfg.roomCount())))); e != nil {
				r.Error = e.Error()
				return
			}
			if err := playerSession(ctx, sc, pool, r, addr, cfg.Tickets[i], pads[r.Seat-1], mark); err != nil {
				r.Error = err.Error()
			}
		}), func(j job) { j() })
		if e != nil {
			r.Error = e.Error()
			ready <- status{ri, false}
			done <- struct{}{}
		}
	}
	n := 0
	byRoom := make([]int, cfg.roomCount())
	for range rows {
		st := <-ready
		if st.baseline {
			n++
			byRoom[st.room]++
		}
	}
	runErr := cfg.Publish("clients-ready.json", map[string]any{"baselines": n, "requested": len(rows), "baselinesByRoom": byRoom})
	if runErr != nil {
		cancel()
	} else {
		// Even if all handshakes or all active streams fail, keep the same formal
		// window as the owner. No invented frames, bytes, distances or latencies.
		publicationDeadline := time.Now().Add(20 * time.Second)
		for {
			_, end := cfg.Window()
			if end > 0 {
				runErr = playerPause(ctx, time.Until(time.Unix(0, end)))
				break
			}
			if time.Now().After(publicationDeadline) {
				runErr = errors.New("formal window not published")
				cancel()
				break
			}
			if e = playerPause(ctx, 25*time.Millisecond); e != nil {
				runErr = e
				break
			}
		}
	}
	for range rows {
		<-done
	}
	return saveAllPlayerResults(cfg, rows, runErr)
}
