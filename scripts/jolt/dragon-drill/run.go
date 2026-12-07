package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

type worldSample struct {
	Centers []v3 `json:"centersM"`
	// nil = 未查询（无柱或建场帧）。非 nil 时按 chain[1:] 顺序，是 Jolt InContact 的回答。
	InContact []bool            `json:"dynamicPillarInContact"`
	Hits      []battleasset.Hit `json:"hits"`
}
type traceFrame struct {
	Tick     int         `json:"tick"`
	T0       float64     `json:"t0S"`
	T1       float64     `json:"t1S"`
	BakedEnd float64     `json:"bakedEndS"`
	Targets  []v3        `json:"targetCentersM"`
	Open     worldSample `json:"open"`
	Pillar   worldSample `json:"pillar"`
}
type simulation struct {
	manager              *dungeon.Manager
	ref                  dungeon.Ref
	last                 dungeon.Frame
	older                dungeon.Frame // 上一个完整物理步首帧，用于估算速度。首步用零速度。
	strike               *battleasset.Strike
	result               *worldResult
	withPillar           bool
	targets              []battleasset.Target
	squaredPositionError float64 // 所有动态节在已完成 tick 上的误差平方和。
}

func (d *setup) open(name string, withPillar bool) (*simulation, error) {
	spec := d.spec(name, withPillar)
	m, err := dungeon.New(d.config)
	if err != nil {
		return nil, err
	}
	ref, err := m.CreateDungeon(spec)
	if err != nil {
		m.Shutdown()
		return nil, err
	}
	initial, err := m.Snapshot(ref)
	if err != nil {
		m.Shutdown()
		return nil, err
	}
	if initial.Ref != ref || initial.Tick != 0 || !slices.Equal(initial.Members, spec.Members) {
		m.Shutdown()
		return nil, fmt.Errorf("bad initial frame for %s", name)
	}
	s := &simulation{manager: m, ref: ref, last: initial, withPillar: withPillar, strike: d.clip.NewStrike(), result: &worldResult{Instance: ref, Frames: 1}}
	for _, p := range d.Players {
		s.targets = append(s.targets, battleasset.Target{ID: uint64(p.ID), Motion: battleasset.SphereMotion{Radius: p.Radius, From: *p.Center, To: *p.Center}})
		s.result.Players = append(s.result.Players, playerResult{ID: uint64(p.ID)})
	}
	return s, nil
}

func sampleFrame(d *setup, f dungeon.Frame, withPillar bool) (worldSample, error) {
	out := worldSample{Centers: make([]v3, len(d.links)), Hits: []battleasset.Hit{}}
	expect := 0
	if withPillar && f.Tick != 0 {
		expect = len(d.links) - 1
		out.InContact = make([]bool, expect)
	}
	if len(f.Contacts) != expect {
		return out, fmt.Errorf("tick %d: missing/unexpected contact samples", f.Tick)
	}
	for i, l := range d.links {
		p, ok := f.Poses[l.id]
		if !ok {
			return out, fmt.Errorf("tick %d missing pose for %s", f.Tick, l.part.ID)
		}
		out.Centers[i] = metres(p.Position)
		for _, x := range out.Centers[i] {
			if !(math.Abs(x) <= 1e6) {
				return out, fmt.Errorf("invalid native pose for %s", l.part.ID)
			}
		}
		if i > 0 && expect > 0 {
			hit, ok := f.Contacts[dungeon.Pair{A: l.id, B: 0}]
			if !ok {
				return out, fmt.Errorf("missing native contact for %s", l.part.ID)
			}
			out.InContact[i-1] = hit
		}
	}
	return out, nil
}

func pd(cfg drive, p0, p1, actual, velocity v3, dt float64) v3 {
	refVelocity := scale(sub(p1, p0), 1/dt)
	f := add(scale(sub(p0, actual), cfg.KP), scale(sub(refVelocity, velocity), cfg.KD))
	if n := norm(f); n > cfg.Limit {
		f = scale(f, cfg.Limit/n)
	}
	return f
}

func (s *simulation) advance(d *setup, tick int, t0, t1 float64, start, end []battleasset.Pose, diag bool) (worldSample, error) {
	dt := d.config.TickInterval.Seconds()
	prev := s.last
	hooks := dungeon.Hooks{
		Before: func(info dungeon.TickInfo, _ dungeon.Frame) ([]dungeon.Drive, error) {
			if int(info.Tick) != tick || info.DT != float32(dt) || info.Ref != s.ref {
				return nil, fmt.Errorf("tick clock mismatch")
			}
			root := d.links[0]
			return []dungeon.Drive{{ID: root.id, Target: nativePose(end[root.idx])}}, nil
		},
		Forces: func(_ dungeon.TickInfo, actual dungeon.Frame) ([]dungeon.Force, error) {
			cmd := make([]dungeon.Force, 0, len(d.links)-1)
			for _, l := range d.links[1:] {
				p := metres(actual.Poses[l.id].Position)
				var vel v3
				if actual.Tick != 0 {
					vel = scale(sub(p, metres(s.older.Poses[l.id].Position)), 1/dt)
				}
				f := native(pd(d.Drive, start[l.idx].P, end[l.idx].P, p, vel, dt))
				s.result.MaxForce = math.Max(s.result.MaxForce, norm(metres(f)))
				cmd = append(cmd, dungeon.Force{ID: l.id, F: f})
			}
			return cmd, nil
		},
	}
	f, err := s.manager.Tick(s.ref, hooks)
	if err != nil {
		return worldSample{}, err
	}
	if int(f.Tick) != tick || f.Ref != s.ref || !slices.Equal(f.Members, prev.Members) {
		return worldSample{}, fmt.Errorf("tick %d: frame continuity/membership mismatch", tick)
	}
	out, err := sampleFrame(d, f, s.withPillar)
	if err != nil {
		return out, err
	}
	motions := make([]battleasset.SphereMotion, 0, len(d.links)-1)
	for i, l := range d.links[1:] {
		motions = append(motions, battleasset.SphereMotion{From: metres(prev.Poses[l.id].Position), To: out.Centers[i+1], Radius: l.part.Radius})
		delta := sub(out.Centers[i+1], end[l.idx].P)
		s.squaredPositionError += dot(delta, delta)
		s.result.PeakDynamicError = math.Max(s.result.PeakDynamicError, norm(delta))
	}
	hits, err := s.strike.Step(t0, t1, motions, s.targets)
	if err != nil {
		return out, err
	}
	out.Hits = append(out.Hits, hits...)
	lo, hi := d.clip.Window()
	for _, h := range hits {
		found := false
		for i := range s.result.Players {
			pr := &s.result.Players[i]
			if pr.ID == h.ID {
				pr.Count++
				if pr.First == nil {
					at := h.Time
					pr.First = &at
				}
				found = true
				break
			}
		}
		if !found || h.Time < t0 || h.Time > t1 || h.Time < lo || h.Time >= hi {
			return out, fmt.Errorf("out-of-contract strike event: %+v", h)
		}
	}
	if diag {
		for i, p := range d.Players {
			pr := &s.result.Players[i]
			for j, m := range motions {
				v := nearest(t0, t1, lo, hi, m, p, d.links[j+1].part.ID)
				if v != nil && (pr.Closest == nil || v.Gap < pr.Closest.Gap) {
					pr.Closest = v
				}
			}
		}
	}
	s.last = f
	s.older = prev
	s.result.Steps++
	s.result.Frames++
	s.result.RMSDynamicError = math.Sqrt(s.squaredPositionError / float64(s.result.Steps*len(motions)))
	if slices.Contains(out.InContact, true) {
		s.result.ContactTicks++
		if s.result.FirstContact == nil {
			s.result.FirstContact = &tick
		}
	}
	return out, nil
}

func targetCenters(d *setup, poses []battleasset.Pose) []v3 {
	out := make([]v3, len(d.links))
	for i, l := range d.links {
		out[i] = poses[l.idx].P
	}
	return out
}

func run(d *setup, r *report, trace *json.Encoder, diag bool) error {
	a, err := d.open("open", false)
	if err != nil {
		return fmt.Errorf("create open: %w", err)
	}
	defer a.manager.Shutdown()
	r.Open = a.result
	b, err := d.open("pillar", true)
	if err != nil {
		return fmt.Errorf("create pillar: %w", err)
	}
	defer b.manager.Shutdown()
	r.Pillar = b.result
	ia, err := sampleFrame(d, a.last, false)
	if err != nil {
		return err
	}
	ib, err := sampleFrame(d, b.last, true)
	if err != nil {
		return err
	}
	if !slices.Equal(ia.Centers, ib.Centers) {
		return fmt.Errorf("different measured initial tail positions")
	}
	if trace != nil {
		if err := trace.Encode(struct {
			Type    string    `json:"type"`
			Input   *identity `json:"input"`
			Fixture *scene    `json:"fixture"`
		}{"metadata", r.Identity, &d.scene}); err != nil {
			return err
		}
		if err := trace.Encode(traceFrame{Tick: 0, Targets: targetCenters(d, d.initial), Open: ia, Pillar: ib}); err != nil {
			return err
		}
	}
	start := slices.Clone(d.initial)
	end := make([]battleasset.Pose, len(start))
	dt := d.config.TickInterval.Seconds()
	witnessClosed := false
	for n := 1; n <= d.ticks; n++ {
		t0, t1 := float64(n-1)*dt, float64(n)*dt
		sampleEnd := math.Min(t1, d.clip.Duration())
		if err := d.clip.Sample(sampleEnd, end); err != nil {
			return err
		}
		x, err := a.advance(d, n, t0, t1, start, end, diag)
		if err != nil {
			return fmt.Errorf("open tick %d: %w", n, err)
		}
		y, err := b.advance(d, n, t0, t1, start, end, diag)
		if err != nil {
			return fmt.Errorf("pillar tick %d: %w", n, err)
		}
		if !witnessClosed {
			r.Witness = measure(d, n, x, y, r.Witness)
			for _, h := range x.Hits {
				if h.ID == uint64(d.Protected) {
					witnessClosed = true
				}
			}
		}
		if trace != nil {
			if err := trace.Encode(traceFrame{n, t0, t1, sampleEnd, targetCenters(d, end), x, y}); err != nil {
				return err
			}
		}
		start, end = end, start
	}
	r.evaluate(d)
	return nil
}
