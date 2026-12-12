//go:build mobagate

package mobads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
)

type gateSeatRow struct {
	Seat       int            `json:"seat"`
	Initial    gateFrameCount `json:"initial_full"`
	Live       gateFrameCount `json:"live_delta"`
	Window     float64        `json:"live_window_s"`
	RFRate     float64        `json:"live_rf_bytes_per_s"`
	RSRate     float64        `json:"live_rs_bytes_per_s"`
	Feedback   quantiles      `json:"input_to_client_applied"`
	Hits       int            `json:"hit_samples"`
	Moves      int            `json:"move_samples"`
	OldEpoch   uint32         `json:"initial_epoch"`
	NewEpoch   uint32         `json:"reconnect_epoch"`
	Rejoin     gateFrameCount `json:"reconnect_full"`
	RejoinMS   float64        `json:"reconnect_dial_to_full_applied_ms"`
	After      gateFrameCount `json:"reconnect_following_delta"`
	ReplayOK   bool           `json:"replayed_cast_no_second_effect"`
	Paths      gatePaths      `json:"initial_session_path"`
	RejoinPath gatePaths      `json:"reconnect_session_path"`
}

// 全量的实际值独立于服务端投影及前一连接的最后一帧：后者可能早于别席的最后操作。
// 不仅检查可见 ID/私有字段，还检查持久坐标、HP、法力、序号，且新连接不得重播瞬时命中。
func gateCheckFull(c *gatePeer, rec received, fight bool, epoch, last uint32) error {
	if rec.Kind != frame.Full || rec.Epoch != epoch || rec.SchemaVersion != 1 {
		return fmt.Errorf("expected full epoch=%d schema=1; got kind=%d epoch=%d schema=%d", epoch, rec.Kind, rec.Epoch, rec.SchemaVersion)
	}
	if err := audit(c.client, rec, fight); err != nil {
		return err
	}
	strikes, dx := 0, 0
	for seq := uint32(1); seq <= last; seq++ {
		cmd := order(fight, c.seat, seq)
		if cmd.op == strike {
			strikes++
		} else {
			dx += int(cmd.dx)
		}
	}
	if seq, mana := c.own(); seq != last || int(mana) != initialMana-strikes {
		return fmt.Errorf("full lost seat continuation: seq=%d mana=%d", seq, mana)
	}
	for id := 1; id <= units; id++ {
		if !expected(fight, c.seat, id) {
			continue
		}
		at := lanePoint((id-1)%seats + 1)
		hp := health
		if id > seats {
			at.X += 3
			if !fight {
				hp -= strikes * 10
			}
		} else if fight {
			at.X, at.Y = int64(250+(id-1)%5), int64(600+(id-1)/5*5)
			hp -= strikes * 10
		} else {
			at.X += int64(dx)
		}
		y := be.Uint16([]byte(c.state[id][public])[2:])
		if c.x(id) != int(at.X) || int(y) != int(at.Y) || c.hp(id) != hp || c.state[id][hit] != "" {
			return fmt.Errorf("wrong full on epoch=%d for visible unit %d", epoch, id)
		}
	}
	return nil
}

// 重放旧施法并以紧随其后的新意图作有序屏障。期间每个旧序号的投影必须不变，
// 且最终只能看到一次真实扣血/耗蓝/命中，不能用写成功或 ACK 证明幂等。
func gateCheckReplay(c *gatePeer, fight bool, row *gateSeatRow) error {
	if err := c.deadline(); err != nil {
		return err
	}
	prev := order(fight, c.seat, samples)
	if prev.op != strike {
		return errors.New("replay check requires a previously applied cast")
	}
	if err := c.send(gateInputID, gateInput(prev)); err != nil {
		return err
	}
	next := prev
	next.seq++
	b, err := c.packet(gateInputID, gateInput(next))
	if err != nil {
		return err
	}
	last, mana := c.own()
	hp := c.hp(int(prev.target))
	receive := func() (received, error) {
		rec, err := c.receiveState()
		if err == nil {
			// 先检查副本权限/完整性再读取业务字段。
			if err = audit(c.client, rec, fight); err == nil {
				if seq, m := c.own(); seq == last && (m != mana || c.hp(int(prev.target)) != hp || c.state[c.seat][hit] != "") {
					err = errors.New("replayed cast changed state before the new cast")
				}
			}
		}
		return rec, err
	}
	if _, err = c.observeInput(next, fight, b, receive, row.After.add); err != nil {
		return err
	}
	row.ReplayOK = true
	return nil
}

func TestMobaGateMeasure(t *testing.T) {
	dir := os.Getenv("MOBA_GATE_DIR")
	if dir == "" {
		t.Skip("requires scripts/test-moba-ds-gate.sh (isolated Game, Gate, NATS processes)")
	}
	read := func(name string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("invalid %s: %v", name, err)
		}
	}
	var setup struct {
		Fight   bool     `json:"fight"`
		Tickets []string `json:"tickets"`
	}
	read("setup.json", &setup)
	seen := make(map[string]bool)
	for _, ticket := range setup.Tickets {
		if ticket == "" || ticket[0] == 0 || ticket == gateUnissuedTicket || seen[ticket] {
			t.Fatal("invalid fixture ticket set")
		}
		seen[ticket] = true
	}
	if len(seen) != seats {
		t.Fatal("fixture requires ten distinct tickets")
	}
	var dst probeTarget
	read("gate.ready.json", &dst)
	if host, _, err := net.SplitHostPort(dst.Addr); err != nil || !net.ParseIP(host).IsLoopback() || dst.Key == "" {
		t.Fatal("missing loopback fixture endpoint or pinned public key")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	if err := rejectBadGateTicket(ctx, dst); err != nil {
		t.Fatal(err)
	}
	rows := make([]gateSeatRow, seats)
	var peers [seats]*gatePeer
	closeAll := func() {
		for i, c := range peers {
			if c != nil {
				c.Close()
				peers[i] = nil
			}
		}
	}
	defer closeAll()
	connect := func(rejoin bool) {
		parallel10(t, func(seat int) error {
			i := seat - 1
			r := &rows[i]
			r.Seat = seat
			paths := &r.Paths
			epoch, last := uint32(1), uint32(0)
			if rejoin {
				paths, epoch, last = &r.RejoinPath, r.OldEpoch+1, samples
			}
			at := time.Now()
			c, err := openGatePeer(ctx, dst, seat, paths)
			if err != nil {
				return err
			}
			peers[i] = c
			if err = c.join(setup.Tickets[i]); err != nil {
				return err
			}
			rec, err := c.receiveState()
			if err != nil {
				return err
			}
			if err = gateCheckFull(c, rec, setup.Fight, epoch, last); err != nil {
				return err
			}
			if rejoin {
				r.NewEpoch = rec.Epoch
				r.Rejoin.add(rec.size)
				r.RejoinMS = float64(rec.appliedAt.Sub(at)) / float64(time.Millisecond)
			} else {
				r.OldEpoch = rec.Epoch
				r.Initial.add(rec.size)
			}
			return nil
		})
		endpoints := make(map[string]bool)
		for _, c := range peers {
			addr := c.LocalAddr().String()
			if endpoints[addr] {
				t.Fatal("shared endpoint across simultaneously connected seats")
			}
			endpoints[addr] = true
		}
	}
	connect(false)
	parallel10(t, func(seat int) error {
		r, c := &rows[seat-1], peers[seat-1]
		times := make([]time.Duration, 0, samples)
		at := time.Now()
		for seq := uint32(1); seq <= samples; seq++ {
			cmd := order(setup.Fight, seat, seq)
			d, err := c.round(cmd, setup.Fight, &r.Live)
			if err != nil {
				return fmt.Errorf("live input %d: %w", seq, err)
			}
			times = append(times, d)
			if cmd.op == strike {
				r.Hits++
			} else {
				r.Moves++
			}
		}
		r.Window = time.Since(at).Seconds()
		r.RFRate, r.RSRate = float64(r.Live.RF)/r.Window, float64(r.Live.RS)/r.Window
		r.Feedback = quant(times)
		return nil
	})
	for _, c := range peers {
		if err := c.paths.observe(c.raw.Stats()); err != nil {
			t.Fatal(err)
		}
	}
	closeAt := time.Now()
	closeAll() // 全部断开，不让客户端旧座位状态参与新连接。
	if err := os.WriteFile(filepath.Join(dir, "client.closed-all"), []byte("closed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Only a measurement barrier, never an alternative input/state transport.
	// Close is asynchronous across Gate/NATS. Time this separately from the new handshakes.
	retireCtx, retireCancel := context.WithTimeout(ctx, 8*time.Second)
	defer retireCancel()
	for {
		if _, err := os.Stat(filepath.Join(dir, "game.retired-all.json")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-retireCtx.Done():
			t.Fatal("Game did not retire old connections")
		case <-time.After(10 * time.Millisecond):
		}
	}
	retireMillis := float64(time.Since(closeAt)) / float64(time.Millisecond)
	connect(true)
	parallel10(t, func(seat int) error {
		return gateCheckReplay(peers[seat-1], setup.Fight, &rows[seat-1])
	})
	for _, c := range peers {
		if err := c.paths.observe(c.raw.Stats()); err != nil {
			t.Fatal(err)
		}
	}
	name := "three_lane"
	if setup.Fight {
		name = "ten_hero_fight"
	}
	report := map[string]any{
		"schema": "moba-ds-gate/1", "scene": name, "started_utc": start.UTC().Format(time.RFC3339Nano),
		"seats": rows, "invalid_ticket_rejected": true, "ten_seats_close_to_observed_retirement_ms": retireMillis,
		"conditions": map[string]any{
			"go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "logical_cpus": runtime.NumCPU(), "gomaxprocs": runtime.GOMAXPROCS(0),
			"rooms": 1, "teams": 2, "heroes_per_team": 5, "practice_creatures": 10, "tick_hz": int(time.Second / period), "inputs_per_seat": samples,
			"network":           "loopback; 10 independent pinned-key Dual Hybrid sessions to Gate; NATS to Game; isolated local account service issues the fixture sessions",
			"workload":          "one outstanding fresh intent per seat; same ordering, RF Receiver, authorization audit and applied movement/hit oracle as direct reference",
			"quantiles":         "nearest rank, per seat; immediately before Dual Conn.Write of encoded RS to completed Receiver.Receive for matching changed state, not transport/RPC ACK",
			"live_window":       "first live iteration through last validated input; count every state delta consumed in that interval, including empty deltas; full frames separate",
			"bytes":             "downstream state pushes only: RF = payload length, RS = RF plus RS header; maximum is one frame on one seat, not a socket write or link burst; excludes control, KCP, encryption, retransmissions, TCP/IP, UDP/IP and NATS",
			"rs_header_bytes":   wire.HeaderSize,
			"path_observations": "client Dual Stats after dial, each RF apply and before close; switches is cumulative per transport session, including transparent failover; TCP/UDP observation counts are not byte or packet counts",
			"reconnect":         "all ten disconnect; new sockets, new Receivers, same tickets/room; one dial to full application measurement per seat, not included in live quantiles",
			"limits":            "single-host closed loop, short synthetic scene, no impairment injection or wire capture; not production load, cross-host latency, capacity or long-run percentiles",
		},
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "measurement.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(append(b, '\n'))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
	t.Logf("%s: %d seats x %d live applied inputs, %d checked reconnects; saved measurement.json", name, seats, samples, seats)
}
