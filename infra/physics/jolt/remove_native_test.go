//go:build jolt && cgo

package jolt

import (
	"errors"
	"testing"
)

func constraintCount(w *World) int {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.constraints
}

// 一根运动学吊点（1）用点约束吊住动态球（2）；另有一个独立动态球（3）落向静态地面（0）。
// 删除整批先校验，失败不改动；成功删除连带约束，其余刚体与已建约束容量照常。
func TestSDKRemoveBodies(t *testing.T) {
	w := newTestWorld(t, Config{Gravity: Vec3{0, -9.81, 0}, MaxBodies: 4})
	requireOK(t, w.Add(Body{ID: 0, Shape: Box, Size: Vec3{4, 0.2, 4}, Pose: Pose{Position: Vec3{0, -0.2, 0}}}))
	requireOK(t, w.Add(Body{ID: 1, Motion: Kinematic, Shape: Box, Size: Vec3{0.1, 0.1, 0.1}, Pose: Pose{Position: Vec3{0, 5, 0}}}))
	requireOK(t, w.Add(Body{ID: 2, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.2}, Pose: Pose{Position: Vec3{0, 4, 0}}}))
	requireOK(t, w.Add(Body{ID: 3, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.2}, Pose: Pose{Position: Vec3{3, 1, 0}}}))
	requireOK(t, w.PointConstraint(1, 2, Vec3{0, 4.5, 0}))
	requireOK(t, w.PointConstraintLocal(2, 1, Vec3{}, Vec3{0, -1, 0}))
	for i := 0; i < 30; i++ {
		requireOK(t, w.Step(tick))
	}
	near(t, position(t, w, 2)[1], 4, 0.02) // hanging, not falling

	// Whole batch is checked first: missing, repeated or oversized lists change nothing.
	for _, ids := range [][]uint64{{1, 99}, {2, 2}, {0, 1, 2, 3, 3}} {
		if err := w.RemoveBodies(ids); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RemoveBodies(%v) = %v", ids, err)
		}
	}
	for _, id := range []uint64{0, 1, 2, 3} {
		position(t, w, id)
	}
	if n := constraintCount(w); n != 2 {
		t.Fatalf("rejected batch changed constraints: %d", n)
	}
	requireOK(t, w.RemoveBodies(nil))

	hanging, falling := position(t, w, 2), position(t, w, 3)
	requireOK(t, w.RemoveBodies([]uint64{1}))
	if _, err := w.Pose(1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed body still readable: %v", err)
	}
	if _, err := w.InContact(1, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed body still queryable: %v", err)
	}
	if n := constraintCount(w); n != 0 {
		t.Fatalf("incident constraints not released: %d", n)
	}
	if position(t, w, 2) != hanging || position(t, w, 3) != falling {
		t.Fatal("removal moved surviving bodies")
	}
	// Without its pivot the sphere is free and falls; nothing native still holds it.
	for i := 0; i < 30; i++ {
		requireOK(t, w.Step(tick))
	}
	if y := position(t, w, 2)[1]; y > 3.5 {
		t.Fatalf("sphere still held after pivot removal: y=%.3f", y)
	}

	// The application ID and the body slot are free again; the constraint budget too.
	requireOK(t, w.Add(Body{ID: 1, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.2}, Pose: Pose{Position: Vec3{-3, 1, 0}}}))
	for i := 0; i < 16; i++ {
		requireOK(t, w.PointConstraintLocal(1, 3, Vec3{}, Vec3{0, 1, 0}))
	}
	if err := w.PointConstraintLocal(1, 3, Vec3{}, Vec3{}); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	requireOK(t, w.RemoveBodies([]uint64{3, 1}))
	if n := constraintCount(w); n != 0 {
		t.Fatalf("batch removal left %d constraints", n)
	}
	requireOK(t, w.Step(tick))
	position(t, w, 0)
	position(t, w, 2)

	w.Close()
	if err := w.RemoveBodies([]uint64{0}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestRemoveBodiesReclaimsSDKCapacityAndIncidentConstraints(t *testing.T) {
	w, err := New(Config{MaxBodies: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	add := func(id uint64, m Motion, x float32) {
		t.Helper()
		if e := w.Add(Body{ID: id, Motion: m, Shape: Sphere, Size: Vec3{.2, 0, 0}, Pose: Pose{Position: Vec3{x, 0, 0}}}); e != nil {
			t.Fatal(e)
		}
	}
	add(101, Kinematic, 0)
	add(102, Dynamic, 1)
	add(103, Dynamic, 2)
	if e := w.PointConstraint(101, 102, Vec3{.5, 0, 0}); e != nil {
		t.Fatal(e)
	}
	if e := w.PointConstraint(102, 103, Vec3{1.5, 0, 0}); e != nil {
		t.Fatal(e)
	}
	if e := w.RemoveBodies([]uint64{102, 104}); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	if e := w.RemoveBodies([]uint64{102, 102}); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	if _, e := w.Pose(102); e != nil {
		t.Fatal("invalid batch removed a real body")
	}
	if e := w.RemoveBodies([]uint64{103}); e != nil {
		t.Fatal(e)
	}
	if _, e := w.Pose(103); !errors.Is(e, ErrNotFound) {
		t.Fatal("body still readable", e)
	}
	if _, e := w.InContact(102, 103); !errors.Is(e, ErrNotFound) {
		t.Fatal("ghost contact", e)
	}
	if w.s.constraints != 1 {
		t.Fatal("wrong number of surviving joints")
	}
	// Fill the SAME SDK world back to its native capacity. Merely hiding the old pose or
	// filtering its contacts could not free an SDK slot or unlink the distal constraint.
	add(104, Dynamic, 2)
	if e := w.Step(1. / 60); e != nil {
		t.Fatal(e)
	}
	if e := w.RemoveBodies([]uint64{102, 104}); e != nil {
		t.Fatal(e)
	}
	if w.s.constraints != 0 {
		t.Fatal("dangling joint")
	}
	if _, e := w.Pose(101); e != nil {
		t.Fatal("root missing", e)
	}
}
