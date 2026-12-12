//go:build !jolt || !cgo

package jolt

import (
	"errors"
	"testing"
)

func TestUnavailableNeverSimulates(t *testing.T) {
	w, err := New(Config{})
	if w != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("New without SDK = %v / %v", w, err)
	}
	var zero World
	_, contact := zero.InContact(0, 1)
	_, pose := zero.Pose(0)
	for _, err := range []error{zero.Add(Body{}), zero.MoveKinematic(0, Pose{}, 1.0/60), zero.PointConstraint(0, 1, Vec3{}), zero.PointConstraintLocal(0, 1, Vec3{}, Vec3{}), zero.AddForce(0, Vec3{}), zero.Step(1.0 / 60), zero.RemoveBodies([]uint64{0}), contact, pose} {
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("stub did not reject with ErrUnavailable: %v", err)
		}
	}
	w.Close()
	zero.Close()
}
