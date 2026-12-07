//go:build jolt && cgo

package dungeon

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

// 走公开构造器和真实 SDK；绝不把 probe 的伪采样当作物理证据。
func TestNativePartyWorld(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxInstances = 2
	cfg.MaxMembers = 5
	cfg.Workers = 0
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	p := func(x, y float32) jolt.Pose { return jolt.Pose{Position: jolt.Vec3{x, y, 0}} }
	pair := Pair{2, 1}
	s := Spec{ID: "five", Members: []int64{1, 2, 3, 4, 5}, Bodies: []jolt.Body{
		{ID: 1, Motion: jolt.Static, Shape: jolt.Box, Size: jolt.Vec3{.6, 1, .6}, Pose: p(0, -1)}, // 方柱顶面 y=0
		{ID: 2, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.25}, Pose: p(0, 1)},
		{ID: 3, Motion: jolt.Kinematic, Shape: jolt.Box, Size: jolt.Vec3{.1, .3, .1}, Pose: p(3, 2)},
		{ID: 4, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.15}, Mass: 1, Pose: p(3, 1)},
		{ID: 5, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.15}, Mass: 1, Pose: p(6, 1)},
	}, Points: []Point{{A: 3, B: 4, Anchor: jolt.Vec3{3, 1, 0}}}, ContactPairs: []Pair{pair}}
	a := create(t, m, s)
	s.ID = "unticked"
	b := create(t, m, s)
	var last Frame
	hit := false
	for i := range 120 {
		last, err = m.Tick(a, Hooks{
			Before: func(TickInfo, Frame) ([]Drive, error) { return []Drive{{ID: 3, Target: p(3.1, 2)}}, nil },
			Forces: func(TickInfo, Frame) ([]Force, error) {
				if i == 0 {
					return []Force{{ID: 5, F: jolt.Vec3{0, 360, 0}}}, nil
				}
				return nil, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if contact, present := last.Contacts[pair]; !present {
			t.Fatal("missing contact sample")
		} else if contact {
			hit = true
		}
		if i == 0 && last.Poses[5].Position[1] <= 1.05 {
			t.Fatalf("force not observed: %+v", last.Poses[5])
		}
	}
	near := func(got, want, tol float32) bool { return math.Abs(float64(got-want)) <= float64(tol) }
	if last.Tick != 120 || !hit || !near(last.Poses[2].Position[1], .25, .04) {
		t.Fatalf("sphere/pillar, hit=%v frame=%+v", hit, last)
	}
	if !near(last.Poses[3].Position[0], 3.1, .002) || !near(last.Poses[4].Position[0], 3.1, .03) || !near(last.Poses[4].Position[1], 1, .03) {
		t.Fatalf("driven anchor / constrained body: %+v", last.Poses)
	}
	unticked, err := m.Snapshot(b)
	if err != nil || unticked.Tick != 0 || len(unticked.Contacts) != 0 || unticked.Poses[2].Position[1] != 1 || unticked.Poses[3].Position[0] != 3 {
		t.Fatal(unticked, err)
	}
}
