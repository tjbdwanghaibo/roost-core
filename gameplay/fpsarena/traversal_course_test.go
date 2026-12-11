package fpsarena

import "testing"

func TestOptionalOutdoorCratesAreAuthoritySolids(t *testing.T) {
	original, course := sharedScene(), sharedTraversalScene()
	if len(course.items)-len(original.items) != len(sites)*3 {
		t.Fatalf("not exactly three new static solids per station")
	}
	for _, c := range sites {
		for _, b := range trainingCrates {
			o := add(c, Vec3{X: (b.lo.X + b.hi.X) / 2, Y: 4, Z: (b.lo.Z + b.hi.Z) / 2})
			for _, mesh := range []bool{false, true} {
				d := Vec3{Y: -5}
				old, h := original.trace(o, d, nil, 0, mesh), course.trace(o, d, nil, 0, mesh)
				if !old.ok || !h.ok || old.id != 0 || h.id != 0 || absCourse(old.t-0.8) > 1e-6 || absCourse((4-5*h.t)-b.hi.Y) > 1e-6 {
					t.Fatalf("wrong top surface at %+v mesh=%v old=%+v new=%+v", o, mesh, old, h)
				}
			}
		}
	}
}
func absCourse(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
