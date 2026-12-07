package encounter

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

type link struct {
	idx    int
	id     uint64
	radius float64
}
type World struct {
	Manager     *dungeon.Manager
	Ref         dungeon.Ref
	cfg         dungeon.Config
	drive       Drive
	links       []link
	parts       []battleasset.Part
	last, prior dungeon.Frame
}
type PartPose struct {
	ID string     `json:"id"`
	P  Vec        `json:"p"`
	Q  [4]float64 `json:"q"`
}
type Sample struct {
	Tick        uint64
	Parts       []PartPose
	TailMotions []battleasset.SphereMotion
	Contact     bool
}

func toNative(p [3]float64) jolt.Vec3 { return jolt.Vec3{float32(p[0]), float32(p[1]), float32(p[2])} }
func fromNative(p jolt.Vec3) Vec      { return Vec{float64(p[0]), float64(p[1]), float64(p[2])} }
func nativePose(p battleasset.Pose) jolt.Pose {
	return jolt.Pose{Position: toNative(p.P), Rotation: jolt.Quat{float32(p.Q[0]), float32(p.Q[1]), float32(p.Q[2]), float32(p.Q[3])}}
}

// Open does not report ready until the backend exists and all bodies/constraints/initial poses succeeded.
func Open(c *battleasset.Clip, s Scene) (*World, Sample, error) {
	if err := s.validate(); err != nil {
		return nil, Sample{}, err
	}
	w := &World{parts: c.Parts(), drive: s.Drive, cfg: dungeon.DefaultConfig()}
	w.cfg.Gravity = jolt.Vec3{}
	w.cfg.Workers = 0
	w.cfg.MaxInstances = 1
	w.cfg.MaxMembers = 5
	w.cfg.MaxBodies = len(s.Chain) + 1
	w.cfg.TickInterval = time.Second / time.Duration(s.Hz)
	if steps := math.Ceil(c.Duration() / w.cfg.TickInterval.Seconds()); !(steps >= 1 && steps <= 200000) {
		return nil, Sample{}, fmt.Errorf("clip/tickHz needs %.0f steps; limit 200000", steps)
	}
	initial := make([]battleasset.Pose, len(w.parts))
	if err := c.Sample(0, initial); err != nil {
		return nil, Sample{}, err
	}
	byID := map[string]int{}
	for i, p := range w.parts {
		byID[p.ID] = i
	}
	spec := dungeon.Spec{ID: "live-dragon"}
	for _, p := range s.Players {
		spec.Members = append(spec.Members, p.ID)
	}
	for i, name := range s.Chain {
		idx, ok := byID[name]
		if !ok {
			return nil, Sample{}, fmt.Errorf("no clip part %q", name)
		}
		p := w.parts[idx]
		if p.Radius < 0.001 || p.Radius > 1000 || s.Pillar.Overlaps(initial[idx].P, p.Radius) {
			return nil, Sample{}, fmt.Errorf("invalid initial sphere for %q (radius or pillar overlap)", name)
		}
		l := link{idx, uint64(i + 1), p.Radius}
		b := jolt.Body{ID: l.id, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{float32(p.Radius)}, Pose: nativePose(initial[idx]), Mass: float32(s.Drive.Mass)}
		if i == 0 {
			b.Motion = jolt.Kinematic
			b.Mass = 0
		} else {
			prev := w.links[i-1]
			var anchor Vec
			for k := range anchor {
				anchor[k] = 0.5 * (initial[idx].P[k] + initial[prev.idx].P[k])
			}
			spec.Points = append(spec.Points, dungeon.Point{A: prev.id, B: l.id, Anchor: toNative(anchor)})
			spec.ContactPairs = append(spec.ContactPairs, dungeon.Pair{A: l.id, B: 0})
		}
		w.links = append(w.links, l)
		spec.Bodies = append(spec.Bodies, b)
	}
	spec.Bodies = append(spec.Bodies, jolt.Body{ID: 0, Motion: jolt.Static, Shape: jolt.Box, Size: toNative(*s.Pillar.Half), Pose: jolt.Pose{Position: toNative(*s.Pillar.Center)}})
	m, err := dungeon.New(w.cfg)
	if err != nil {
		return nil, Sample{}, err
	}
	w.Manager = m
	ready := false
	defer func() {
		if !ready {
			m.Shutdown()
		}
	}()
	if w.Ref, err = m.CreateDungeon(spec); err != nil {
		return nil, Sample{}, err
	}
	if w.last, err = m.Snapshot(w.Ref); err != nil {
		return nil, Sample{}, err
	}
	w.prior = w.last
	if w.last.Ref != w.Ref || w.last.Tick != 0 || !slices.Equal(w.last.Members, spec.Members) {
		return nil, Sample{}, fmt.Errorf("unexpected native initial frame")
	}
	sample, err := w.sample(w.last, initial)
	if err != nil {
		return nil, Sample{}, err
	}
	ready = true
	return w, sample, nil
}
func (w *World) Close()                  { w.Manager.Shutdown() }
func (w *World) Interval() time.Duration { return w.cfg.TickInterval }

// Step uses exactly one native Step. The sampled target is never substituted for a missing link.
func (w *World) Step(start, end []battleasset.Pose) (Sample, error) {
	if len(start) != len(w.parts) || len(end) != len(w.parts) {
		return Sample{}, fmt.Errorf("pose array size mismatch")
	}
	dt := w.cfg.TickInterval.Seconds()
	root := w.links[0]
	f, err := w.Manager.Tick(w.Ref, dungeon.Hooks{
		Before: func(i dungeon.TickInfo, _ dungeon.Frame) ([]dungeon.Drive, error) {
			if i.Tick != w.last.Tick+1 || i.Ref != w.Ref || i.DT != float32(dt) {
				return nil, fmt.Errorf("clock mismatch")
			}
			return []dungeon.Drive{{ID: root.id, Target: nativePose(end[root.idx])}}, nil
		},
		Forces: func(_ dungeon.TickInfo, actual dungeon.Frame) ([]dungeon.Force, error) {
			forces := make([]dungeon.Force, 0, len(w.links)-1)
			for _, l := range w.links[1:] {
				cur, ok := actual.Poses[l.id]
				old, ok2 := w.prior.Poses[l.id]
				if !ok || !ok2 {
					return nil, fmt.Errorf("missing feedback pose %d", l.id)
				}
				var v Vec
				for k := range v {
					pos := float64(cur.Position[k])
					velocity := (pos - float64(old.Position[k])) / dt
					targetVelocity := (end[l.idx].P[k] - start[l.idx].P[k]) / dt
					v[k] = w.drive.KP*(start[l.idx].P[k]-pos) + w.drive.KD*(targetVelocity-velocity)
				}
				n := math.Hypot(v[0], math.Hypot(v[1], v[2]))
				if n > w.drive.Limit {
					for k := range v {
						v[k] *= w.drive.Limit / n
					}
				}
				forces = append(forces, dungeon.Force{ID: l.id, F: toNative(v)})
			}
			return forces, nil
		},
	})
	if err != nil {
		return Sample{}, err
	}
	if f.Ref != w.Ref || f.Tick != w.last.Tick+1 || !slices.Equal(f.Members, w.last.Members) {
		return Sample{}, fmt.Errorf("native frame discontinuity")
	}
	out, err := w.sample(f, end)
	if err != nil {
		return Sample{}, err
	}
	w.prior, w.last = w.last, f
	return out, nil
}
func (w *World) sample(f dungeon.Frame, target []battleasset.Pose) (Sample, error) {
	out := Sample{Tick: f.Tick, Parts: make([]PartPose, len(target))}
	for i, p := range target {
		out.Parts[i] = PartPose{w.parts[i].ID, p.P, p.Q}
	}
	for i, l := range w.links {
		p, ok := f.Poses[l.id]
		if !ok {
			return Sample{}, fmt.Errorf("tick %d missing pose %d", f.Tick, l.id)
		}
		pos := fromNative(p.Position)
		for _, x := range pos {
			if !(math.Abs(x) <= 1e6) {
				return Sample{}, fmt.Errorf("bad position for %d", l.id)
			}
		}
		var q [4]float64
		var n2 float64
		for k, x := range p.Rotation {
			q[k] = float64(x)
			n2 += q[k] * q[k]
		}
		if !(math.Abs(n2-1) < 1e-3) {
			return Sample{}, fmt.Errorf("bad rotation for %d", l.id)
		}
		out.Parts[l.idx] = PartPose{w.parts[l.idx].ID, pos, q}
		if i == 0 || f.Tick == 0 {
			continue
		}
		hit, ok := f.Contacts[dungeon.Pair{A: l.id, B: 0}]
		if !ok {
			return Sample{}, fmt.Errorf("missing contact %d", l.id)
		}
		out.Contact = out.Contact || hit
		out.TailMotions = append(out.TailMotions, battleasset.SphereMotion{From: fromNative(w.last.Poses[l.id].Position), To: pos, Radius: l.radius})
	}
	return out, nil
}
