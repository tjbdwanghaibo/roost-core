package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

type v3 [3]float64

func add(a, b v3) v3           { return v3{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func sub(a, b v3) v3           { return v3{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func scale(a v3, s float64) v3 { return v3{a[0] * s, a[1] * s, a[2] * s} }
func dot(a, b v3) float64      { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func norm(a v3) float64        { return math.Sqrt(dot(a, a)) }
func native(a v3) jolt.Vec3    { return jolt.Vec3{float32(a[0]), float32(a[1]), float32(a[2])} }
func metres(a jolt.Vec3) v3    { return v3{float64(a[0]), float64(a[1]), float64(a[2])} }
func nativePose(p battleasset.Pose) jolt.Pose {
	return jolt.Pose{Position: native(p.P), Rotation: jolt.Quat{float32(p.Q[0]), float32(p.Q[1]), float32(p.Q[2]), float32(p.Q[3])}}
}

// 不接受 Go 数组解码器的截断/补零或 null 数组元素。
func (a *v3) UnmarshalJSON(b []byte) error {
	var values []*float64
	if err := json.Unmarshal(b, &values); err != nil {
		return err
	}
	if len(values) != 3 {
		return fmt.Errorf("expected exactly three coordinates")
	}
	for i, p := range values {
		if p == nil || math.Abs(*p) > 1e6 {
			return fmt.Errorf("invalid coordinate %d", i)
		}
		a[i] = *p
	}
	return nil
}

type probe struct {
	ID     int64   `json:"id"`
	Center *v3     `json:"center"`
	Radius float64 `json:"radius"`
}
type box struct {
	Center *v3 `json:"center"`
	Half   *v3 `json:"halfExtents"`
}
type drive struct {
	Mass  float64 `json:"massKg"`
	KP    float64 `json:"kp"`
	KD    float64 `json:"kd"`
	Limit float64 `json:"maxForceN"`
}
type scene struct {
	Version   int      `json:"version"`
	Hz        int      `json:"tickHz"`
	Chain     []string `json:"chain"`
	Players   []probe  `json:"players"`
	Protected int64    `json:"protectedPlayer"`
	Pillar    box      `json:"pillar"`
	Drive     drive    `json:"drive"`
}

func loadScene(r io.Reader) (scene, string, error) {
	var s scene
	const max = 1 << 20
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return s, "", err
	}
	if len(b) > max {
		return s, "", fmt.Errorf("scene exceeds 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&s); err != nil {
		return s, "", err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return s, "", fmt.Errorf("scene has trailing data")
	}
	return s, fmt.Sprintf("%x", sha256.Sum256(b)), s.validate()
}

func (s scene) validate() error {
	if s.Version != 1 || s.Hz < 4 || s.Hz > 1000 || len(s.Chain) < 3 || len(s.Chain) > 512 {
		return fmt.Errorf("need version 1, tickHz in [4,1000], 3..512 chain parts (root first)")
	}
	ids := map[string]bool{}
	for _, id := range s.Chain {
		if id == "" || ids[id] {
			return fmt.Errorf("empty or duplicate chain part %q", id)
		}
		ids[id] = true
	}
	if s.Pillar.Center == nil || s.Pillar.Half == nil {
		return fmt.Errorf("missing pillar center or halfExtents")
	}
	for _, v := range s.Pillar.Half {
		if v < 0.001 || v > 1000 {
			return fmt.Errorf("pillar half extents must be in [0.001,1000] m")
		}
	}
	d := s.Drive
	if !(d.Mass >= 1e-6 && d.Mass <= 1e9 && d.KP > 0 && d.KP <= 1e9 && d.KD > 0 && d.KD <= 1e9 && d.Limit > 0 && d.Limit <= 1e6) {
		return fmt.Errorf("drive requires massKg [1e-6,1e9], kp/kd (0,1e9], maxForceN (0,1e6]")
	}
	if len(s.Players) != 5 {
		return fmt.Errorf("exactly five player probes required")
	}
	players := map[int64]bool{}
	for _, p := range s.Players {
		if p.ID <= 0 || players[p.ID] || p.Center == nil || !(p.Radius > 0 && p.Radius <= 10000) {
			return fmt.Errorf("invalid or repeated probe %d", p.ID)
		}
		players[p.ID] = true
		if clearance(*p.Center, p.Radius, s.Pillar) < 0 {
			return fmt.Errorf("probe %d overlaps pillar; move it outside", p.ID)
		}
	}
	if !players[s.Protected] {
		return fmt.Errorf("protectedPlayer must be one of the five IDs")
	}
	return nil
}

// 球面到轴对齐柱的有符号距离；负数为重叠。仅作诊断/对照测量，绝不用它伪造 InContact。
func clearance(p v3, r float64, b box) float64 {
	var q, exterior v3
	for i := range q {
		q[i] = math.Abs(p[i]-(*b.Center)[i]) - (*b.Half)[i]
		exterior[i] = math.Max(q[i], 0)
	}
	return norm(exterior) + math.Min(0, math.Max(q[0], math.Max(q[1], q[2]))) - r
}

type link struct {
	idx  int
	part battleasset.Part
	id   uint64
}
type setup struct {
	scene
	clip    *battleasset.Clip
	links   []link
	config  dungeon.Config
	ticks   int
	initial []battleasset.Pose
}

func prepare(c *battleasset.Clip, s scene) (*setup, error) {
	parts := c.Parts()
	pos := make(map[string]int, len(parts))
	for i, p := range parts {
		pos[p.ID] = i
	}
	d := &setup{scene: s, clip: c, initial: make([]battleasset.Pose, len(parts))}
	if err := c.Sample(0, d.initial); err != nil {
		return nil, err
	}
	for i, id := range s.Chain {
		idx, ok := pos[id]
		if !ok {
			return nil, fmt.Errorf("clip has no part %q", id)
		}
		p := parts[idx]
		if p.Radius < 0.001 || p.Radius > 1000 {
			return nil, fmt.Errorf("part %q outside Jolt sphere radius range", id)
		}
		if clearance(d.initial[idx].P, p.Radius, s.Pillar) < 0 {
			return nil, fmt.Errorf("initial sphere %q overlaps authored pillar", id)
		}
		d.links = append(d.links, link{idx, p, uint64(i + 1)})
	}
	d.config = dungeon.DefaultConfig()
	d.config.Gravity = jolt.Vec3{}
	d.config.TickInterval = time.Second / time.Duration(s.Hz)
	d.config.Workers = 0
	d.config.MaxInstances = 1
	d.config.MaxMembers = 5
	d.config.MaxBodies = len(d.links) + 1
	steps := math.Ceil(c.Duration() / d.config.TickInterval.Seconds())
	if !(steps >= 1 && steps <= 200000) {
		return nil, fmt.Errorf("clip/tickHz needs %.0f steps, limit 200000", steps)
	}
	d.ticks = int(steps)
	return d, nil
}

func (d *setup) spec(name string, pillar bool) dungeon.Spec {
	s := dungeon.Spec{ID: name}
	for _, p := range d.Players {
		s.Members = append(s.Members, p.ID)
	}
	for i, l := range d.links {
		b := jolt.Body{ID: l.id, Motion: jolt.Dynamic, Mass: float32(d.Drive.Mass), Shape: jolt.Sphere, Size: jolt.Vec3{float32(l.part.Radius)}, Pose: nativePose(d.initial[l.idx])}
		if i == 0 {
			b.Motion = jolt.Kinematic
			b.Mass = 0
		}
		s.Bodies = append(s.Bodies, b)
		if i > 0 {
			prev := d.links[i-1]
			anchor := scale(add(d.initial[prev.idx].P, d.initial[l.idx].P), 0.5)
			s.Points = append(s.Points, dungeon.Point{A: prev.id, B: l.id, Anchor: native(anchor)})
		}
	}
	if pillar {
		const boxID = 0
		s.Bodies = append(s.Bodies, jolt.Body{ID: boxID, Motion: jolt.Static, Shape: jolt.Box, Size: native(*d.Pillar.Half), Pose: jolt.Pose{Position: native(*d.Pillar.Center)}})
		for _, l := range d.links[1:] {
			s.ContactPairs = append(s.ContactPairs, dungeon.Pair{A: l.id, B: boxID})
		}
	}
	return s
}
