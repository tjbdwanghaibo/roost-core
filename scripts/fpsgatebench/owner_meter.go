package main

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

type ownerCounts struct {
	Meters, PathMeters                                                                                           float64
	MovedSteps, Fire, Bolt, Hits, Deaths, Respawns, LiveSteps                                                    uint64
	PlayerWorldAccepted, NPCInputAttempts, NPCInputAccepted, NPCMoveAccepted, NPCShotAccepted, NPCSubmitRejected uint64
	PathRequested, PathApplied, PathFailed, PathQueueFull, PathStale                                             uint64
}

func (c *ownerCounts) add(d ownerCounts) {
	c.Meters += d.Meters
	c.PathMeters += d.PathMeters
	c.MovedSteps += d.MovedSteps
	c.Fire += d.Fire
	c.Bolt += d.Bolt
	c.Hits += d.Hits
	c.Deaths += d.Deaths
	c.Respawns += d.Respawns
	c.LiveSteps += d.LiveSteps
	c.PlayerWorldAccepted += d.PlayerWorldAccepted
	c.NPCInputAttempts += d.NPCInputAttempts
	c.NPCInputAccepted += d.NPCInputAccepted
	c.NPCMoveAccepted += d.NPCMoveAccepted
	c.NPCShotAccepted += d.NPCShotAccepted
	c.NPCSubmitRejected += d.NPCSubmitRejected
	c.PathRequested += d.PathRequested
	c.PathApplied += d.PathApplied
	c.PathFailed += d.PathFailed
	c.PathQueueFull += d.PathQueueFull
	c.PathStale += d.PathStale
}

type ownerSeat struct {
	Seat int
	Kind string
	ownerCounts
}
type ownerTick struct {
	Tick, Revision                                                                      uint64
	SampleNS, EndNS, SourceMonoNS, EndMonoNS, WorkNS, WorldNS, StartLateNS              int64
	Alive, CenterAlive, Bolts, Events, PlayerShots, NPCShots, MovingPlayers, MovingNPCs int
	Rejects, QueueDrops                                                                 uint64
	GateClosed, GateCloseBlocked                                                        bool
}
type ownerChange struct {
	Stage          string
	Closed         bool
	Tick, Revision uint64
	UnixNS         int64
	Build          *navbake.Stats `json:",omitempty"`
	Error          string         `json:",omitempty"`
}
type ownerSim struct {
	cfg  benchConfig
	done chan struct{}
	once sync.Once
	// Only the world owner touches this scratch, never the reporting goroutine.
	life                      context.Context
	m                         *r.AuthorityMap
	units                     []ownerUnit
	view                      []a.Entity
	lastSeq                   []uint32
	delta                     []ownerCounts
	fresh                     ownerTick
	bad                       string
	gateNext                  int
	gateTicket                <-chan navmanager.BuildResult
	gateResult                *navmanager.Snapshot
	prevRejected, prevQueue   uint64
	inputBaseline, inputDelta r.WorldInputCounts
	inputTick                 uint64
	clockStart                time.Time
	// Only committed state below is copied to a report. Never hold this lock for disk IO.
	mu                                      sync.Mutex
	rows                                    []ownerSeat
	ticks                                   []ownerTick // short windows only
	clockStartTick                          uint64
	spool                                   *ownerTickSpool
	spoolSealed, spoolOK                    bool
	hist                                    *[4]ownerHistogram
	samples                                 int
	lastMeasured                            ownerTick
	beforeEdge, afterEdge                   windowAnchor
	rejects, drops, alive, central          uint64
	changes                                 []ownerChange
	lastTick, dropTicks                     uint64
	lastSampleNS, preWindowNS, postWindowNS int64
	checkErr                                string
	inputTotal                              r.WorldInputCounts
	inputMismatches                         uint64
	initial                                 navbake.Stats
}

func newOwnerSim(cfg benchConfig) *ownerSim {
	s := &ownerSim{cfg: cfg, done: make(chan struct{})}
	if cfg.Seconds > ownerShortWindowSeconds || cfg.ObserveOwnerRuntime {
		s.spool = &ownerTickSpool{}
		s.hist = new([4]ownerHistogram)
	}
	n := cfg.Players + cfg.NPCs
	if cfg.Players < 1 || cfg.Players > 100 || cfg.NPCs < 1 || cfg.NPCs > 100 {
		return s
	}
	s.delta = make([]ownerCounts, n)
	s.view = make([]a.Entity, n)
	s.rows = make([]ownerSeat, n)
	s.units = make([]ownerUnit, cfg.NPCs)
	s.lastSeq = make([]uint32, cfg.Players)
	for i := range s.rows {
		kind := "player"
		if i >= cfg.Players {
			kind = "npc"
		}
		s.rows[i] = ownerSeat{Seat: i + 1, Kind: kind}
	}
	return s
}
func (s *ownerSim) hooks(ctx context.Context, m *r.AuthorityMap, places []ownerPlace) managed.SimulationHooks {
	s.life, s.m = ctx, m
	for i := range s.units {
		s.units[i].goals = places[s.cfg.Players+i].Goals
	}
	s.mu.Lock()
	s.initial = m.Navigation.Pin().Bake().Stats()
	s.mu.Unlock()
	return managed.SimulationHooks{Start: s.start, Before: s.before, Observe: s.observe, WorldInputs: s.worldInputs, EndStep: s.endStep}
}

func (s *ownerSim) start(snap a.Snapshot, origin time.Time) {
	s.clockStart = origin // same world-thread time.Time (including monotonic reading)
	s.mu.Lock()
	s.clockStartTick = snap.Tick
	s.mu.Unlock()
}
func (s *ownerSim) change(c ownerChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, c)
}
func (s *ownerSim) gate(t uint64, w *a.World, pin *navmanager.Snapshot) {
	now := time.Now().UnixNano()
	if s.gateTicket != nil {
		select {
		case v, ok := <-s.gateTicket:
			s.gateTicket = nil
			if !ok || v.Err != nil || v.Published == nil {
				msg := "no published mesh"
				if v.Err != nil {
					msg = v.Err.Error()
				}
				s.change(ownerChange{Stage: "rebake_failed", Closed: s.gateNext == 2, Tick: t, Revision: pin.Revision(), UnixNS: now, Error: msg})
				s.gateNext = 2
			} else {
				s.gateResult = v.Published
			}
		default:
		}
	}
	if s.gateResult != nil && pin == s.gateResult {
		b := pin.Bake().Stats()
		s.change(ownerChange{Stage: "observed_publication", Closed: s.gateNext == 2, Tick: t, Revision: pin.Revision(), UnixNS: now, Build: &b})
		s.gateResult = nil
	}
	start, end := s.cfg.Window()
	if start == 0 || now >= end || s.gateNext >= 2 || s.gateTicket != nil || s.gateResult != nil || now < start+(end-start)*int64(s.gateNext+1)/3 {
		return
	}
	closed := s.gateNext == 1
	if !w.SetImportedGate(closed) {
		s.fresh.GateCloseBlocked = true
		return
	}
	s.gateNext++
	c := ownerChange{Stage: "physical_change_and_build_submitted", Closed: closed, Tick: t, Revision: pin.Revision(), UnixNS: now}
	q, err := s.m.TryGateMesh(s.life, pin, closed)
	if err != nil {
		c.Stage = "physical_change_build_rejected"
		c.Error = err.Error()
		s.gateNext = 2
	} else {
		s.gateTicket = q.Done
	}
	s.change(c)
}
func (s *ownerSim) before(t uint64, w *a.World, pin *navmanager.Snapshot) {
	clear(s.delta)
	s.fresh = ownerTick{Tick: t, Revision: pin.Revision()}
	s.bad = ""
	s.gate(t, w, pin)
	s.drive(t, w, pin)
	for i := range s.lastSeq {
		seq := w.LastAcceptedSeq(uint64(i + 1))
		if seq != s.lastSeq[i] {
			s.delta[i].PlayerWorldAccepted++
			s.lastSeq[i] = seq
		}
	}
}
func (s *ownerSim) observe(snap a.Snapshot, shots []a.ExecutedShot) {
	// Source is not available until EndStep. Observe borrowed state now; the
	// half-open Source window decides whether to commit this scratch later.
	f := &s.fresh
	if len(snap.Entities) < len(s.delta) || snap.Tick != f.Tick {
		s.bad = "incomplete authority snapshot"
		return
	}
	foundGate := false
	for i, e := range snap.Entities {
		if i >= len(s.delta) {
			if e.Kind == a.Bolt {
				f.Bolts++
			}
			if e.Kind == a.Door && e.ID == a.ImportedGateID {
				foundGate = true
				f.GateClosed = e.Flags&1 == 0
			}
			continue
		}
		if e.Kind != a.Player || e.ID != uint64(i+1) || s.view[i].ID != e.ID {
			s.bad = "authority snapshot seat mismatch"
			continue
		}
		d := &s.delta[i]
		prev := s.view[i]
		if e.HP > 0 {
			f.Alive++
			d.LiveSteps++
			if math.Abs(e.Pos.X) <= 65 && math.Abs(e.Pos.Z) <= 55 {
				f.CenterAlive++
			}
			if prev.HP > 0 {
				m := math.Hypot(e.Pos.X-prev.Pos.X, e.Pos.Z-prev.Pos.Z)
				if m > 0 {
					d.Meters += m
					d.MovedSteps++
					if i < s.cfg.Players {
						f.MovingPlayers++
					} else {
						f.MovingNPCs++
						if s.units[i-s.cfg.Players].onPath {
							d.PathMeters += m
						}
					}
				}
			} else {
				d.Respawns++
			}
		} else if prev.HP > 0 {
			d.Deaths++
		}
	}
	if !foundGate {
		s.bad = "named physical gate missing from snapshot"
	}
	f.Events = len(snap.Events)
	for _, e := range snap.Events {
		if e.Kind == "hit" && e.Actor > 0 && e.Actor <= uint64(len(s.delta)) {
			s.delta[e.Actor-1].Hits++
		}
	}
	for _, v := range shots {
		p := v.Presentation(0, nil)
		if p.Tick != snap.Tick || p.Actor < 1 || p.Actor > uint64(len(s.delta)) {
			s.bad = "invalid executed shot"
			continue
		}
		d := &s.delta[p.Actor-1]
		switch p.Kind {
		case a.ShotFire:
			d.Fire++
		case a.ShotBolt:
			d.Bolt++
		default:
			s.bad = "unknown executed shot"
			continue
		}
		if p.Actor <= uint64(s.cfg.Players) {
			f.PlayerShots++
		} else {
			f.NPCShots++
		}
	}
}
func (s *ownerSim) worldInputs(t r.TickTiming, c r.WorldInputCounts) {
	for i, n := range c {
		s.inputDelta[i] = n - s.inputBaseline[i]
	}
	s.inputTick = t.Tick
	s.inputBaseline = c
}
func (s *ownerSim) endStep(t r.TickTiming, rejected, queue uint64) {
	f := s.fresh
	f.SampleNS = t.Source.UnixNano()
	f.EndNS = t.End.UnixNano()
	if !s.clockStart.IsZero() && !t.Source.IsZero() {
		f.SourceMonoNS = t.Source.Sub(s.clockStart).Nanoseconds()
		f.EndMonoNS = t.End.Sub(s.clockStart).Nanoseconds()
	}
	f.WorkNS, f.WorldNS, f.StartLateNS = int64(t.Work), int64(t.WorldStep), int64(t.StartLate)
	f.Rejects, f.QueueDrops = rejected-s.prevRejected, queue-s.prevQueue
	s.prevRejected, s.prevQueue = rejected, queue
	start, end := s.cfg.Window()
	s.mu.Lock()
	if (t.Source.IsZero() || s.clockStart.IsZero()) && s.checkErr == "" {
		s.checkErr = "missing world-clock origin or authority source stamp"
	}
	s.lastTick = t.Tick
	prev := s.lastSampleNS
	s.lastSampleNS = f.SampleNS
	switch {
	case start == 0 || f.SampleNS < start:
		s.preWindowNS = f.SampleNS
		if s.cfg.PhaseWindow {
			s.beforeEdge = s.phaseAnchor(f)
		}
	case f.SampleNS >= end:
		if s.postWindowNS == 0 {
			s.postWindowNS = f.SampleNS
			if s.cfg.PhaseWindow {
				s.afterEdge = s.phaseAnchor(f)
			}
			s.once.Do(func() { close(s.done) })
		}
	default:
		s.cfg.observeTick(t)
		if s.inputTick != t.Tick || s.inputDelta.Rejected() != f.Rejects {
			s.inputMismatches++
		}
		for i, v := range s.inputDelta {
			s.inputTotal[i] += v
		}
		if s.checkErr == "" {
			s.checkErr = s.bad
		}
		if s.samples == 0 && prev >= start {
			s.checkErr = "measurement window became available after its start"
		}
		if s.samples > 0 && s.lastMeasured.Tick+1 != f.Tick {
			s.checkErr = "non-contiguous tick log"
		}
		s.samples++
		s.lastMeasured = f
		s.rejects += f.Rejects
		s.drops += f.QueueDrops
		s.alive += uint64(f.Alive)
		s.central += uint64(f.CenterAlive)
		if s.spool != nil {
			for i, ns := range f.timings() {
				s.hist[i].add(ns)
			}
			if s.spoolSealed {
				s.dropTicks++
			} else {
				s.dropTicks += s.spool.offer(f)
			}
		} else if len(s.ticks) >= max(256, min(s.cfg.Seconds, ownerShortWindowSeconds)*120+256) {
			s.dropTicks++
		} else {
			s.ticks = append(s.ticks, f)
		}
		for i := range s.delta {
			s.rows[i].add(s.delta[i])
		}
	}
	s.mu.Unlock()
}

func (t ownerTick) timings() [4]int64 {
	return [4]int64{t.WorkNS, t.WorldNS, t.StartLateNS, t.StartLateNS + t.WorkNS}
}

// sealSpool runs on the report/stop thread. No disk IO or worker join while
// holding the world mutex. Safe to call again at stop after the normal End.
func (s *ownerSim) sealSpool() error {
	if s.spool == nil {
		return nil
	}
	s.mu.Lock()
	s.spoolSealed = true
	n, dropped := s.samples, s.dropTicks
	s.mu.Unlock()
	err := s.spool.finish(n, dropped)
	s.mu.Lock()
	s.spoolOK = err == nil
	s.mu.Unlock()
	return err
}

type ownerTimeDist struct {
	P50MS, P99MS, MaxMS float64
	Over60HzBudget      int
}

func ownerDist(v []int64) ownerTimeDist {
	if len(v) == 0 {
		return ownerTimeDist{}
	}
	slices.Sort(v)
	q := func(p int) float64 { return float64(v[(len(v)*p+99)/100-1]) / 1e6 }
	over := len(v) - sortIndex(v, int64(time.Second)/a.SimHz+1)
	return ownerTimeDist{q(50), q(99), q(100), over}
}
func sortIndex(v []int64, x int64) int { i, _ := slices.BinarySearch(v, x); return i }

type ownerGroup struct {
	Seats, Moved, MovedOver1m, Fired, MovedOver1mAndFired, PathAppliedSeats int
	ownerCounts
}

func (s *ownerSim) export() (map[string]any, []ownerTick) {
	s.mu.Lock()
	rows, ticks, changes := slices.Clone(s.rows), slices.Clone(s.ticks), slices.Clone(s.changes)
	reasons, mismatch := s.inputTotal, s.inputMismatches
	count, closed, startTick := s.samples, s.lastMeasured.GateClosed, s.clockStartTick
	rejects, drops, alive, central := s.rejects, s.drops, s.alive, s.central
	spoolOK := s.spool == nil || s.spoolOK
	var dist [4]ownerTimeDist
	if s.hist != nil {
		for i := range dist {
			dist[i] = s.hist[i].dist()
		}
	}
	beforeEdge, afterEdge := s.beforeEdge, s.afterEdge
	before, after, last, drop, err, initial := s.preWindowNS, s.postWindowNS, s.lastTick, s.dropTicks, s.checkErr, s.initial
	s.mu.Unlock()
	groups := [2]ownerGroup{}
	for i, r := range rows {
		g := &groups[0]
		if i >= s.cfg.Players {
			g = &groups[1]
		}
		g.Seats++
		g.add(r.ownerCounts)
		if r.Meters > 0 {
			g.Moved++
		}
		if r.Meters > 1 {
			g.MovedOver1m++
		}
		if r.Fire+r.Bolt > 0 {
			g.Fired++
			if r.Meters > 1 {
				g.MovedOver1mAndFired++
			}
		}
		if r.PathApplied > 0 {
			g.PathAppliedSeats++
		}
	}
	quantiles := "Exact nearest-rank P50/P99."
	if s.hist == nil {
		v := make([]int64, len(ticks))
		for k := range dist {
			for i, t := range ticks {
				v[i] = t.timings()[k]
			}
			dist[k] = ownerDist(v)
		}
	} else {
		quantiles = "Streamed window: P50/P99 nearest-rank upper edges of fixed 0.01 ms bins through 250 ms, clipped to observed max; overflow quantile uses observed max. Max and over-budget counts exact."
	}
	var centerFraction float64
	if alive > 0 {
		centerFraction = float64(central) / float64(alive)
	}
	start, end := s.cfg.Window()
	navOK := len(changes) == 4 && changes[1].Stage == "observed_publication" && !changes[1].Closed && changes[3].Stage == "observed_publication" && changes[3].Closed && changes[3].Revision == 3 && count > 0 && closed
	complete := count > 0 && spoolOK && drop == 0 && err == "" && before > 0 && before < start && after >= end
	bins := map[string]uint64{}
	for i, n := range reasons {
		bins[a.InputOutcome(i).String()] = n
	}
	return map[string]any{
		"worldInputReasons": bins, "worldInputReasonsMatched": mismatch == 0 && reasons.Rejected() == rejects,
		"worldInputDrained": reasons.Drained(), "worldInputMismatchedTicks": mismatch,
		"startNS": start, "endNS": end, "preWindowSampleNS": before, "postWindowSampleNS": after,
		"preWindowStep": beforeEdge, "postWindowStep": afterEdge,
		"lastSeenTick": last, "worldClockStartTick": startTick, "tickCount": count, "tickOverflow": drop,
		"completeWindow": complete, "snapshotError": err, "layout": "Crosscourt placements.json: hotspot [0:P] and [100:100+N]",
		"players": groups[0], "npcs": groups[1], "seats": rows, "centralFractionOfLiveSeatSamples": centerFraction,
		"ownerWork": dist[0], "worldStep": dist[1], "startLate": dist[2], "scheduledStartToFinish": dist[3],
		"worldRejectedPlayerInputs": rejects, "publicationQueueDisconnects": drops,
		"initialBake": initial, "navigationChanges": changes, "navigationCycleComplete": navOK,
		"activityPass": complete && groups[0].MovedOver1mAndFired == s.cfg.Players && groups[1].MovedOver1mAndFired == s.cfg.NPCs,
		"measurement": "60 Hz. sample_ns = source_ns = authority pre-Step wire source UnixNano, selected in [startNS,endNS). " +
			"source_mono_ns and end_mono_ns are local offsets from this world's monotonic Start origin. " +
			"Work includes drain, AI, step, snapshot observation and publication, not per-seat async encode/push. OverBudget >1/60 s. " + quantiles +
			" Meters = XZ displacement between consecutive live authority poses, no respawn jumps. Fire/Bolt count each executed shot once, including misses; RPC enqueue != World acceptance. Hit counts impact events, not shot requests.",
	}, ticks
}
