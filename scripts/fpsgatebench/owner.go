package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

type ownerRPCCounts struct {
	PushPublished, PushPublishedBodyBytes                                                                       uint64
	Seat                                                                                                        int
	Inputs, InputMove, InputFire, InputBolt, InputsEnqueued, InputFailed, PushACK, PushFailed, PushACKBodyBytes uint64
}
type ownerIOPart struct {
	PushCompletion string // local_nats_publish or matched_gate_ack; neither promises TCP delivery
	Seats          []ownerRPCCounts
	Failures       map[string]uint64
}

func (p *ownerIOPart) add(seat uint64, op string, body []byte, err string) {
	if err != "" {
		p.Failures[op+": "+err]++
	}
	if seat < 1 || seat > uint64(len(p.Seats)) {
		return
	}
	d := &p.Seats[seat-1]
	switch op {
	case "input":
		d.Inputs++
		if len(body) == sessroute.InputSize {
			if body[4]&0x40 == 0 && (math.Float64frombits(binary.BigEndian.Uint64(body[13:])) != 0 || math.Float64frombits(binary.BigEndian.Uint64(body[21:])) != 0) {
				d.InputMove++
			}
			switch body[4] & 3 {
			case 1:
				d.InputFire++
			case 2:
				d.InputBolt++
			}
		}
		if err != "" {
			d.InputFailed++
		} else {
			d.InputsEnqueued++
		}
	case "push":
		if err != "" {
			d.PushFailed++
		} else if p.PushCompletion == "local_nats_publish" {
			d.PushPublished++
			d.PushPublishedBodyBytes += uint64(len(body))
		} else {
			d.PushACK++
			d.PushACKBodyBytes += uint64(len(body))
		}
	}
}
func (p ownerIOPart) copy() ownerIOPart {
	return ownerIOPart{PushCompletion: p.PushCompletion, Seats: slices.Clone(p.Seats), Failures: maps.Clone(p.Failures)}
}

type ownerIO struct {
	mu                  sync.Mutex
	cfg                 benchConfig
	all, window, source ownerIOPart
	pushes              ownerGauge
}

// The same mutex orders begin/end observations, never held across node.Push.
// Account for the constant concurrency between transitions as well: a push
// that starts in warmup and ends after the window still contributes to its peak.
type ownerGauge struct {
	Current, PeakThroughReport, PeakInWindow int
	lastNS                                   int64
}

func (g *ownerGauge) advance(now, start, end int64, delta int) {
	if start > 0 && g.lastNS < end && now > start && now > g.lastNS {
		g.PeakInWindow = max(g.PeakInWindow, g.Current)
	}
	g.Current += delta
	g.PeakThroughReport = max(g.PeakThroughReport, g.Current)
	if start > 0 && start <= now && now < end {
		g.PeakInWindow = max(g.PeakInWindow, g.Current)
	}
	g.lastNS = now
}
func (b *ownerIO) pushChange(delta int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	start, end := b.cfg.Window()
	b.pushes.advance(time.Now().UnixNano(), start, end, delta)
}
func (b *ownerIO) pushGauge() ownerGauge {
	b.mu.Lock()
	defer b.mu.Unlock()
	start, end := b.cfg.Window()
	b.pushes.advance(time.Now().UnixNano(), start, end, 0)
	return b.pushes
}

func newOwnerIO(c benchConfig) *ownerIO {
	b := &ownerIO{cfg: c}
	for _, p := range []*ownerIOPart{&b.all, &b.window, &b.source} {
		p.PushCompletion = "local_nats_publish"
		if c.SlowTrace {
			p.PushCompletion = "matched_gate_ack"
		}
		p.Failures = map[string]uint64{}
		p.Seats = make([]ownerRPCCounts, min(100, max(0, c.Players)))
		for i := range p.Seats {
			p.Seats[i].Seat = i + 1
		}
	}
	return b
}
func ownerPushSource(f managed.Frame) int64 {
	p := f.Body
	if f.Grant.Shots {
		if len(p) < 2 {
			return 0
		}
		n := 2 + 45*int(binary.BigEndian.Uint16(p))
		if n > len(p) {
			return 0
		}
		p = p[n:]
	}
	if len(p) < 14 {
		return 0
	}
	return int64(binary.BigEndian.Uint64(p))
}
func (b *ownerIO) add(seat uint64, op string, body []byte, source int64, err error) {
	cause := ""
	if err != nil {
		switch err.Error() {
		case "fpsroom: native input queue full":
			cause = "native input queue full"
		case "fpsroom: invalid v1 frame":
			cause = "native input malformed"
		default:
			cause = serverFailure(err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UnixNano()
	start, end := b.cfg.Window()
	b.all.add(seat, op, body, cause)
	if start > 0 && start <= now && now < end {
		b.window.add(seat, op, body, cause)
	}
	if start > 0 && start <= source && source < end {
		b.source.add(seat, op, body, cause)
	}
}
func (b *ownerIO) snapshot() map[string]ownerIOPart {
	b.mu.Lock()
	defer b.mu.Unlock()
	return map[string]ownerIOPart{"throughReport": b.all.copy(), "completionInWindow": b.window.copy(), "pushFrameSourceInWindow": b.source.copy()}
}

// Instrument only actual authenticated calls dispatched to the production Host.
// The Node still performs all authentication/identity checks before dispatch.
type ownerIngress struct {
	*managed.Host
	cfg   benchConfig
	rooms []*ownerIO
}

func (b ownerIngress) Input(c context.Context, g managed.Grant, p []byte) error {
	err := b.Host.Input(c, g, p)
	if i, ok := b.cfg.rosterRoom(g.Binding.PlayerID); ok {
		b.rooms[i].add(g.Seat, "input", p, 0, err)
	}
	return err
}
func (b ownerIngress) Ready(c context.Context, g managed.Grant) error {
	err := b.Host.Ready(c, g)
	if err != nil {
		if i, ok := b.cfg.rosterRoom(g.Binding.PlayerID); ok {
			b.rooms[i].add(g.Seat, "ready", nil, 0, err)
		}
	}
	return err
}
func (b ownerIngress) Prepare(c context.Context, g managed.Grant) (r.Welcome, error) {
	v, err := b.Host.Prepare(c, g)
	if err != nil {
		if i, ok := b.cfg.rosterRoom(g.Binding.PlayerID); ok {
			b.rooms[i].add(g.Seat, "prepare", nil, 0, err)
		}
	}
	return v, err
}

// Finish the private CSV before publishing a verdict. A missing tick file or
// a writer error cannot leave a seemingly passing completeWindow/activityPass.
func (s *ownerSim) reportTicks(dir string) (map[string]any, error) {
	err := s.sealSpool()
	rep, rows := s.export()
	if p := s.spool; p != nil {
		rep["tickSpool"] = map[string]any{
			"pageRows": ownerTickPageRows, "pageCount": ownerTickPages, "capacityRows": ownerTickPageRows * ownerTickPages,
			"peakCheckedOutPages": p.peak, "writtenRows": p.written, "overflowRows": rep["tickOverflow"], "sealed": p.closed,
		}
	} else {
		err = ownerWriteTicks(dir, rows)
	}
	if err != nil {
		rep["tickFileError"] = err.Error()
		rep["completeWindow"], rep["activityPass"] = false, false
	}
	return rep, err
}

func runOwner(ctx context.Context, cfg benchConfig) (ret error) {
	meters := make([]*ownerSim, cfg.roomCount())
	ios := make([]*ownerIO, len(meters))
	loaded := make([]atomic.Bool, len(meters))
	epochs := make([]atomic.Uint64, len(meters))
	mapReady := make([]atomic.Int64, len(meters))
	clockStart := make([]atomic.Int64, len(meters))
	var phaseTarget atomic.Int64
	for i := range meters {
		meters[i] = newOwnerSim(cfg.scoped(i))
		ios[i] = newOwnerIO(cfg.scoped(i))
	}
	var overlap roomPushOverlap
	var host *managed.Host
	var node *fpsroute.Node
	var ncClose func()
	var atEnd *managed.Stats
	publish := func(reason string) error {
		var out error
		for i, meter := range meters {
			io := ios[i]
			sc := cfg.scoped(i)
			rep, e := meter.reportTicks(sc.Dir)
			rep["roomID"] = sc.roomID()
			rep["worldLoadStarted"] = loaded[i].Load()
			rep["worldEpoch"] = epochs[i].Load()
			rep["worldClockStartNS"] = clockStart[i].Load()
			if len(meters) > 1 {
				rep["mapReadyNS"] = mapReady[i].Load()
				if i == 1 {
					rep["mapReleaseTargetNS"] = phaseTarget.Load()
				}
			}
			rep["hostStatsScope"] = "entire shared owner, not per room"
			rep["reportReason"] = reason
			rep["io"] = io.snapshot()
			rep["pushConcurrency"] = io.pushGauge()
			rep["hostAtWindowReport"] = atEnd
			if host != nil {
				rep["hostThroughReport"] = host.Stats()
			}
			if ret != nil {
				rep["error"] = ret.Error()
			}
			out = errors.Join(out, e, sc.Publish("owner-result.json", rep))
		}
		if cfg.roomCount() > 1 {
			out = errors.Join(out, cfg.Publish("owner-overlap.json", overlap.snapshot(cfg)))
		}
		return out
	}
	defer func() { // Stop RPC admission and world/push lifetimes before final report. Do not close the broker at the window boundary.
		if node != nil {
			c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			ret = errors.Join(ret, node.Close(c))
			cancel()
		}
		if host != nil {
			c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			ret = errors.Join(ret, host.Close(c))
			cancel()
		}
		if ncClose != nil {
			ncClose()
		}
		ret = errors.Join(ret, publish("stopped"))
	}()
	places, err := ownerPlaces(cfg)
	if err != nil {
		return err
	}
	if cfg.Seconds <= 0 || cfg.Seconds > 1800 || !filepath.IsAbs(cfg.Helper) {
		return fmt.Errorf("owner requires a bounded window and absolute Recast helper")
	}
	for _, meter := range meters {
		if meter.spool != nil {
			if err := meter.spool.open(meter.cfg.Dir); err != nil {
				return err
			}
		}
	}
	pos := make([]a.Vec3, len(places))
	for i, p := range places {
		pos[i] = a.Vec3(p.Pos)
	}
	roomForSpec := func(s managed.Spec) (int, bool) {
		if len(s.Seats) != cfg.Players {
			return 0, false
		}
		idx := -1
		for player, seat := range s.Seats {
			i, ok := cfg.rosterRoom(player)
			if !ok || (idx != -1 && idx != i) || seat != uint64((int(player)-1)%cfg.Players+1) {
				return 0, false
			}
			idx = i
		}
		return idx, true
	}
	node, ncClose, err = cfg.Node(fpsroute.FPS)
	if err != nil {
		return err
	}
	host, err = managed.New(managed.Config{Instance: cfg.Peer(fpsroute.FPS).Incarnation, Profile: cfg.Catalog().Profile(), MaxRuns: cfg.roomCount(), MaxRecords: cfg.roomCount(), MaxGrants: cfg.Players * cfg.roomCount(),
		LoadMap: func(c context.Context, s managed.Spec) (*r.AuthorityMap, error) {
			i, ok := roomForSpec(s)
			if !ok || !loaded[i].CompareAndSwap(false, true) {
				return nil, errors.New("owner expects a distinct frozen Crosscourt roster per world")
			}
			f, e := os.Open(filepath.Join(cfg.Level, "crosscourt.navsource.json"))
			if e != nil {
				return nil, e
			}
			defer f.Close()
			m, err := r.LoadAuthorityMap(c, r.AuthorityMapConfig{Collision: f, RecastHelper: cfg.Helper, Players: pos[:cfg.Players], NPCs: pos[cfg.Players:], GateID: "court-gate", Workers: navmanager.Options{QueryWorkers: 4, QueryQueue: 256, BuildWorkers: 1, BuildQueue: 2}})
			if err != nil {
				return nil, err
			}
			// Align only the second *map handoff*, never pause a running world. Use
			// the first actual handoff as phase reference; construction and OS jitter
			// after release are not under our control. Source stamps prove the result.
			if i == 1 && mapReady[0].Load() > 0 {
				period := int64(time.Second) / 30
				base := mapReady[0].Load()
				now := time.Now().UnixNano()
				target := base + ((now-base)/period+1)*period
				phaseTarget.Store(target)
				if err := playerPause(c, time.Until(time.Unix(0, target))); err != nil {
					m.Close()
					return nil, err
				}
			}
			mapReady[i].Store(time.Now().UnixNano())
			return m, nil
		},
		Simulation: func(c context.Context, s managed.Spec, m *r.AuthorityMap) managed.SimulationHooks {
			i, _ := roomForSpec(s) // same validated, immutable Spec as LoadMap
			hooks := meters[i].hooks(c, m, places)
			meterStart := hooks.Start
			hooks.Start = func(snap a.Snapshot, start time.Time) {
				meterStart(snap, start)
				epochs[i].Store(snap.Epoch)
				clockStart[i].Store(start.UnixNano())
			}
			return hooks
		},
		Push: func(c context.Context, f managed.Frame) error {
			i, ok := cfg.rosterRoom(f.Grant.Binding.PlayerID)
			if !ok {
				return managed.ErrMember
			}
			io := ios[i]
			io.pushChange(1)
			if len(ios) > 1 {
				overlap.change(cfg, i, 1)
			}
			err := node.Push(c, f)
			if len(ios) > 1 {
				overlap.change(cfg, i, -1)
			}
			io.pushChange(-1)
			if err == nil {
				err = c.Err()
			}
			io.add(f.Grant.Seat, "push", f.Body, ownerPushSource(f), err)
			return err
		},
	})
	if err != nil {
		return err
	}
	if err = node.Start(ctx, fpsroute.Handlers{Owner: ownerIngress{host, cfg, ios}}); err != nil {
		return err
	}
	if err = cfg.Publish("owner.json", map[string]bool{"ready": true}); err != nil {
		return err
	}
	done := meters[0].done
	wanted := len(meters)
	if cfg.CapacityRooms > 0 {
		wanted = min(wanted, cfg.CapacityRooms, cfg.GateCapacityRooms)
	}
	next := 0
	phaseOffered := false
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-done:
			next++
			if next < wanted {
				done = meters[next].done
				continue
			}
			st := host.Stats()
			atEnd = &st
			done = nil
			if cfg.Seconds > ownerShortWindowSeconds {
				// Preserve long-window reporting at stop, but drain the private
				// writer now; no open file or unwritten tail survives the End.
				for _, meter := range meters {
					if err = meter.sealSpool(); err != nil {
						return err
					}
				}
				continue
			}
			if err = publish("window-ended"); err != nil {
				return err
			}
		case <-poll.C:
			if cfg.PhaseWindow && !phaseOffered {
				phaseOffered, err = offerWindowAnchors(cfg, meters)
				if err != nil {
					return err
				}
			}
			if _, err = os.Stat(filepath.Join(cfg.Dir, "stop")); err == nil {
				return nil
			}
			if done != nil && host.Stats().WorldFailures != 0 {
				// Do not seal a still-running sibling's spool mid-window. Stop
				// all world lifetimes first, then drain in the deferred report.
				if meters[0].spool != nil {
					return errors.New("owner world failed before measurement ended")
				}
				done = nil
				if err = publish("world-failed"); err != nil {
					return err
				}
			}
		}
	}
}
