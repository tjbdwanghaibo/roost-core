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
