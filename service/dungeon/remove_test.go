package dungeon

import (
	"errors"
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

// removableProbe 在 probe 上加 RemoveBodies，只记录调用、按需注入故障，不实现物理。
type removableProbe struct {
	probe
	removed [][]uint64
}

func (p *removableProbe) RemoveBodies(ids []uint64) error {
	p.removed = append(p.removed, slices.Clone(ids))
	if err := p.event("remove"); err != nil {
		return err
	}
	for _, id := range ids {
		delete(p.poses, id)
	}
	return nil
}

func removalScene(id string) Spec {
	return Spec{ID: id, Bodies: []jolt.Body{
		{ID: 1, Motion: jolt.Kinematic, Shape: jolt.Box, Size: jolt.Vec3{.5, 2, .5}},
		{ID: 2, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.25}, Pose: jolt.Pose{Position: jolt.Vec3{3, 0, 0}}},
		{ID: 3, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.25}, Pose: jolt.Pose{Position: jolt.Vec3{6, 0, 0}}},
	}, Points: []Point{{A: 1, B: 2}}, ContactPairs: []Pair{{A: 2, B: 1}, {A: 3, B: 2}, {A: 3, B: 1}}}
}

func TestRemoveBodiesBetweenTicks(t *testing.T) {
	p := new(removableProbe)
	m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) { return p, nil })
	r := create(t, m, removalScene("x"))
	if _, err := m.Tick(r, Hooks{}); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Snapshot(r)

	// The whole list is checked before the world sees it; rejected lists change nothing.
	for _, ids := range [][]uint64{{2, 9}, {3, 3}, {1, 2, 3, 1}} {
		if err := m.RemoveBodies(r, ids); !errors.Is(err, ErrInvalid) {
			t.Fatalf("RemoveBodies(%v) = %v", ids, err)
		}
	}
	if len(p.removed) != 0 {
		t.Fatalf("world called for a rejected list: %v", p.removed)
	}
	if err := m.RemoveBodies(r, []uint64{2}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.removed[0], []uint64{2}) {
		t.Fatalf("world removal = %v", p.removed)
	}

	// The published frame keeps its tick and drops the removed body and every pair touching it.
	f, err := m.Snapshot(r)
	if err != nil || f.Tick != before.Tick {
		t.Fatal(f, err)
	}
	if _, ok := f.Poses[2]; ok || len(f.Poses) != 2 {
		t.Fatalf("removed pose still published: %v", f.Poses)
	}
	if _, ok := f.Contacts[Pair{A: 3, B: 1}]; !ok || len(f.Contacts) != 1 {
		t.Fatalf("contacts after removal: %v", f.Contacts)
	}
	if _, ok := before.Poses[2]; !ok {
		t.Fatal("earlier snapshot copy was modified")
	}

	// The clock continues from the same tick, sampling survivors only.
	p.events = nil
	next, err := m.Tick(r, Hooks{})
	if err != nil || next.Tick != before.Tick+1 || len(next.Poses) != 2 || len(next.Contacts) != 1 {
		t.Fatal(next, err)
	}
	if n := countEvents(p.events, "pose"); n != 2 {
		t.Fatalf("sampled %d poses after removal: %v", n, p.events)
	}
	if n := countEvents(p.events, "contact"); n != 1 {
		t.Fatalf("sampled %d contacts after removal: %v", n, p.events)
	}
	// A removed ID is unknown to later commands as well as later removals.
	if err := m.RemoveBodies(r, []uint64{2}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := m.RemoveBodies(r, nil); err != nil {
		t.Fatal(err)
	}

	if err := m.Destroy(r); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveBodies(r, []uint64{1}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	m.Shutdown()
	if err := m.RemoveBodies(r, []uint64{1}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestRemoveBodiesWorldWithoutRemoval(t *testing.T) {
	m := withProbe(t, DefaultConfig())
	r := create(t, m, scene("x"))
	if err := m.RemoveBodies(r, []uint64{2}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if f, err := m.Snapshot(r); err != nil || len(f.Poses) != 2 {
		t.Fatal(f, err)
	}
}

// 校验通过后原生删除仍失败，说明世界与服务记账已不一致：实例按 tick 失败的方式停止。
func TestRemoveBodiesNativeFailureStopsInstance(t *testing.T) {
	p := new(removableProbe)
	m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) { return p, nil })
	r := create(t, m, removalScene("x"))
	if _, err := m.Tick(r, Hooks{}); err != nil {
		t.Fatal(err)
	}
	p.fail = "remove"
	if err := m.RemoveBodies(r, []uint64{2}); !errors.Is(err, ErrStopped) || !errors.Is(err, errInjected) {
		t.Fatal(err)
	}
	if p.closes != 1 {
		t.Fatalf("world not closed after failed removal: %d", p.closes)
	}
	f, err := m.Snapshot(r)
	if !errors.Is(err, ErrStopped) || f.Tick != 1 || len(f.Poses) != 3 {
		t.Fatal(f, err)
	}
	if _, err := m.Tick(r, Hooks{}); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	if err := m.RemoveBodies(r, []uint64{3}); !errors.Is(err, ErrStopped) || len(p.removed) != 1 {
		t.Fatal(err, p.removed)
	}
	if err := m.Destroy(r); err != nil {
		t.Fatal(err)
	}
}

func countEvents(events []string, name string) int {
	n := 0
	for _, e := range events {
		if e == name {
			n++
		}
	}
	return n
}
