//go:build jolt && cgo

package dungeon

import (
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

// 真实 SDK：删掉吊点后，被点约束吊住的球开始下落；时钟与其余刚体照常推进。
func TestNativeRemoveBodies(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxInstances = 1
	cfg.Workers = 0
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	p := func(x, y float32) jolt.Pose { return jolt.Pose{Position: jolt.Vec3{x, y, 0}} }
	r := create(t, m, Spec{ID: "remove", Bodies: []jolt.Body{
		{ID: 1, Motion: jolt.Static, Shape: jolt.Box, Size: jolt.Vec3{8, .2, 8}, Pose: p(0, -.2)},
		{ID: 2, Motion: jolt.Kinematic, Shape: jolt.Box, Size: jolt.Vec3{.1, .1, .1}, Pose: p(0, 5)},
		{ID: 3, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.2}, Pose: p(0, 4)},
		{ID: 4, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.2}, Pose: p(3, .2)},
	}, Points: []Point{{A: 2, B: 3, Anchor: jolt.Vec3{0, 4.5, 0}}}, ContactPairs: []Pair{{A: 4, B: 1}, {A: 3, B: 2}}})
	tick := func(n int) Frame {
		t.Helper()
		var f Frame
		for range n {
			if f, err = m.Tick(r, Hooks{}); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	f := tick(30)
	if y := f.Poses[3].Position[1]; y < 3.9 {
		t.Fatalf("sphere not held by the pivot: y=%.3f", y)
	}
	if err := m.RemoveBodies(r, []uint64{3, 9}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := m.RemoveBodies(r, []uint64{2}); err != nil {
		t.Fatal(err)
	}
	f = tick(30)
	if f.Tick != 60 {
		t.Fatalf("clock moved by removal: tick %d", f.Tick)
	}
	if _, ok := f.Poses[2]; ok {
		t.Fatal("removed body still sampled")
	}
	if _, ok := f.Contacts[Pair{A: 3, B: 2}]; ok || !f.Contacts[Pair{A: 4, B: 1}] {
		t.Fatalf("contacts after removal: %v", f.Contacts)
	}
	if y := f.Poses[3].Position[1]; y > 3.5 {
		t.Fatalf("sphere still held after pivot removal: y=%.3f", y)
	}
}
