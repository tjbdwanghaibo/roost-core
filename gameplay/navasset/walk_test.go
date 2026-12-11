package navasset

import (
	"math"
	"os"
	"sync"
	"testing"
)

func TestWalkPhysicalFeetAndInvalidQueries(t *testing.T) {
	d := fixture(rect(8, 0, 0, 2, 2, 0, 0), rect(5, 0, 0, 2, 2, 4, 4))
	m := mesh(t, d)
	for _, tc := range []struct {
		from, to Vec3
		tol      float64
		want     bool
	}{
		{Vec3{.1, .13, .2}, Vec3{1.9, -.05, 1.6}, .15, true},
		{Vec3{.1, 4, .2}, Vec3{1.9, 4, 1.6}, .01, true},
		{Vec3{.1, 0, .2}, Vec3{1.9, 4, 1.6}, 10, false},
		{Vec3{1, 0, 1}, Vec3{1, 4, 1}, 10, false},
		{Vec3{1, 0, 1}, Vec3{1, .2, 1}, .25, true},
		{Vec3{1, 0, 1}, Vec3{1, 1.8, 1}, 10, false},
		{Vec3{.1, 2, .2}, Vec3{1.9, 0, 1.6}, 10, false},
		{Vec3{.1, 0, .2}, Vec3{1.9, 2, 1.6}, 10, false},
	} {
		if got := m.WalkSegment(tc.from, tc.to, tc.tol); got != tc.want {
			t.Errorf("WalkSegment(%v, %v, %g) = %v", tc.from, tc.to, tc.tol, got)
		}
	}
	inside := Vec3{.5, 0, .5}
	for _, p := range []Vec3{{.5, 2, .5}, {-.000001, 0, 0}, {0, math.NaN(), 0}, {math.Inf(1), 0, 0}, {0, 0, worldLimit + 1}} {
		if m.WalkPoint(p, 10) || m.WalkSegment(inside, p, 10) || m.WalkSegment(p, inside, 10) {
			t.Errorf("invalid/outside/ambiguous foot accepted: %v", p)
		}
	}
	for _, tol := range []float64{-1, math.NaN(), math.Inf(-1), math.Inf(1)} {
		if m.WalkPoint(inside, tol) || m.WalkSegment(inside, inside, tol) {
			t.Errorf("invalid tolerance accepted: %g", tol)
		}
	}
	for _, empty := range []*Mesh{nil, {}} {
		if empty.WalkPoint(inside, 2) || empty.WalkSegment(inside, inside, 2) {
			t.Fatal("empty mesh accepted")
		}
	}
}

func TestWalkFullChordNotDetourOrOtherFloor(t *testing.T) {
	const gap = .00005
	d := fixture(rect(0, 0, 0, 1, 1, 0, 0), rect(1, 1+gap, 0, 1, 1, 0, 0),
		rect(2, 0, 1, 2+gap, 1, 0, 0), rect(3, 0, 0, 2+gap, 1, 3, 3))
	d.Doors = []Portal{gateZ(0, 2, 1, 0, 1, 0), gateZ(2, 1, 1, 1+gap, 2+gap, 0)}
	m := mesh(t, d)
	a, b := Vec3{.2, 0, .9}, Vec3{1.8, 0, .9}
	route(t, m, a, b, 0) // legitimate detour exists
	if m.WalkSegment(a, b, 5) || m.WalkPoint(Vec3{1 + gap/2, 0, .9}, .1) {
		t.Fatal("crossed an uncovered slit: sampling, detour or bridge projection")
	}
	a.Y, b.Y = 3, 3
	if !m.WalkSegment(a, b, .1) {
		t.Fatal("actual bridge deck should pass")
	}
	// A route may accept a small *exported* portal mismatch. Its 2 mm load
	// slack must not fill the actual 50 micrometre slit for local walking.
	d.Doors = append(d.Doors, gateX(0, 1, 1, 0, 1, 0))
	m = mesh(t, d)
	a.Y, b.Y = 0, 0
	if m.WalkSegment(a, b, .1) {
		t.Fatal("load-time matching slack widened the actual ground")
	}
}

func TestWalkDirectedPartialPortalAndStep(t *testing.T) {
	d := ramp()
	m := mesh(t, d)
	for _, z := range []float64{.4, 1, 1.6} {
		a, b := Vec3{1.99, .91, z}, Vec3{2.01, 1.39, z}
		if !m.WalkSegment(a, b, .12) || m.WalkSegment(b, a, .12) {
			t.Fatalf("step or directed partial seam at z=%g", z)
		}
	}
	for _, z := range []float64{.39999, 1.60001} {
		a, b := Vec3{1.99, .995, z}, Vec3{2.01, 1.285, z}
		if m.WalkSegment(a, b, 10) {
			t.Errorf("crossed closed part of actual common boundary at z=%g", z)
		}
	}
	// The *metadata* can be rounded sideways; if the real boundaries agree,
	// their projected portal is still a valid zero-width horizontal crossing.
	d.Doors[0].Left.X += .0004
	d.Doors[0].Right.X += .0004
	if !mesh(t, d).WalkSegment(Vec3{1.9, .95, 1}, Vec3{2.1, 1.33, 1}, .01) {
		t.Fatal("rounded portal on true shared edge was lost")
	}
}

func TestWalkVertexFanSplitEdgesAndParallel(t *testing.T) {
	d := fixture(rect(0, 0, 0, 1, 2, 0, 0), rect(1, 1, 0, 1, 1, 0, 0), rect(2, 1, 1, 1, 1, 0, 0), rect(3, 2, 0, 1, 2, 0, 0))
	for _, p := range []Portal{gateX(0, 1, 1, 0, 1, 0), gateX(0, 2, 1, 1, 2, 0), gateX(1, 3, 2, 0, 1, 0), gateX(2, 3, 2, 1, 2, 0), gateZ(1, 2, 1, 1, 2, 0)} {
		d.Doors = append(d.Doors, p, reverse(p))
	}
	m := mesh(t, d)
	for _, tc := range [][2]Vec3{
		{{.5, 0, 1}, {2.5, 0, 1}}, {{1, 0, .2}, {1, 0, 1.8}},
		{{.25, 0, .25}, {1.75, 0, 1.75}}, {{1, 0, 1}, {2.25, 0, 1}},
		{{0, 0, 0}, {3, 0, 0}}, {{1.00001, 0, .2}, {1.00001, 0, 1.8}},
	} {
		if !m.WalkSegment(tc[0], tc[1], 0) || !m.WalkSegment(tc[1], tc[0], 0) {
			t.Errorf("valid tiled/parallel chord rejected: %v", tc)
		}
	}
	// This diagonal has zero chord length in the intermediate face. Its two
	// links meet at the common vertex, so both must be processed at the same t.
	d = fixture(rect(0, 0, 0, 1, 1, 0, 0), rect(1, 1, 0, 1, 1, 0, 0), rect(2, 1, 1, 1, 1, 0, 0))
	d.Doors = []Portal{gateX(0, 1, 1, 0, 1, 0), gateZ(1, 2, 1, 1, 2, 0)}
	a, b := Vec3{.5, 0, .5}, Vec3{1.5, 0, 1.5}
	m = mesh(t, d)
	if !m.WalkSegment(a, b, 0) || m.WalkSegment(b, a, 0) {
		t.Fatal("incorrect traversal through a vertex fan")
	}
	a.Z += .00001
	if m.WalkSegment(a, b, 0) {
		t.Fatal("near miss snapped to a vertex")
	}
	d.Doors = d.Doors[:1]
	a.Z -= .00001
	if mesh(t, d).WalkSegment(a, b, 0) {
		t.Fatal("vertex contact alone synthesized a missing edge")
	}
}

func TestWalkSeamCannotLaunderDirectionBetweenTicks(t *testing.T) {
	d := fixture(rect(19, 0, 0, 1, 1, 0, 0), rect(3, 1, 0, 1, 1, 0, 0))
	a, seam, b := Vec3{.5, 0, .5}, Vec3{1, 0, .5}, Vec3{1.5, 0, .5}
	m := mesh(t, d)
	if m.WalkPoint(seam, 0) || m.WalkSegment(a, seam, 0) && m.WalkSegment(seam, b, 0) {
		t.Fatal("unlinked common boundary is ambiguous")
	}
	for _, p := range []Portal{gateX(19, 3, 1, 0, 1, 0), gateX(3, 19, 1, 0, 1, 0)} {
		d.Doors = []Portal{p}
		m := mesh(t, d)
		if p.From == 3 {
			a, b = b, a
		}
		if !m.WalkPoint(seam, 0) || !m.WalkSegment(a, seam, 0) || !m.WalkSegment(seam, b, 0) || m.WalkSegment(b, seam, 0) && m.WalkSegment(seam, a, 0) {
			t.Fatal("splitting at a one-way seam must preserve its direction", p)
		}
	}
}

func TestWalkCollinearPortalsRequireForwardProgress(t *testing.T) {
	d := fixture(rect(0, 0, 0, 3, 1, 0, 0), rect(1, 1, 1, 3, 1, 0, 0), rect(2, 2, 0, 3, 1, 0, 0))
	d.Doors = []Portal{gateZ(0, 1, 1, 2.5, 3, 0), gateZ(1, 2, 1, 2, 2.25, 0)}
	a, b := Vec3{.5, 0, 1}, Vec3{4.5, 0, 1}
	m := mesh(t, d)
	route(t, m, a, b, 0)
	if m.WalkSegment(a, b, 0) {
		t.Fatal("followed two collinear portals in decreasing chord order")
	}
	d.Doors[1] = gateZ(1, 2, 1, 2.5, 2.6, 0)
	if !mesh(t, d).WalkSegment(a, b, 0) {
		t.Fatal("must use the overlapping intervals, not just portal midpoints")
	}
}

func TestWalkNativeExport(t *testing.T) {
	load := func(name string) *Mesh {
		t.Helper()
		f, err := os.Open("../../tools/unitynav/verification~/samples/" + name + ".nav.json")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		m, err := Load(f)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// Baked area/tile fixture: cross split portals and walk along tile borders.
	m := load("tile-area-seam")
	for _, ends := range [][2]Vec3{{{-3, 0, 3}, {4, 0, 3}}, {{-10, 0, 0}, {12, 0, 0}}, {{0, 0, -9}, {0, 0, 9}}} {
		if !m.WalkSegment(ends[0], ends[1], .1) || !m.WalkSegment(ends[1], ends[0], .1) {
			t.Fatalf("native tile chord failed: %v", ends)
		}
	}
	// Upper floor is reachable via a real ramp elsewhere, not straight up.
	m = load("stacked-ramp")
	lower, upper := Vec3{-6, 0, 0}, Vec3{-6, 4, 0}
	route(t, m, lower, upper, .15)
	for _, foot := range []Vec3{lower, upper} {
		if !m.WalkPoint(foot, .15) {
			t.Fatalf("actual foot %v rejected at overlapping tile seam", foot)
		}
		a, b := foot, foot
		a.Z, b.Z = -.05, .05
		if !m.WalkSegment(a, b, .15) || !m.WalkSegment(b, a, .15) {
			t.Fatalf("cannot cross this floor's overlapping tile seam at %v", foot)
		}
	}
	if m.WalkSegment(lower, upper, .15) {
		t.Fatal("native stacked floors not isolated at the same XZ")
	}
	upper.X += .05
	if m.WalkSegment(lower, upper, 10) {
		t.Fatal("nearby physical feet snapped to another floor")
	}
}

func TestConcurrentWalk(t *testing.T) {
	m := mesh(t, ramp())
	a, b := Vec3{1.9, .95, 1}, Vec3{2.1, 1.33, 1}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if !m.WalkPoint(a, .1) || !m.WalkSegment(a, b, .1) || m.WalkSegment(b, a, .1) {
					t.Error("unexpected concurrent result")
					return
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkWalk200Actors(b *testing.B) {
	const n = 16384
	d := fixture()
	for i := range n {
		d.Polys = append(d.Polys, rect(i, float64(i), 0, 1, 1, 0, 0))
		if i > 0 {
			p := gateX(i-1, i, float64(i), 0, 1, 0)
			d.Doors = append(d.Doors, p, reverse(p))
		}
	}
	m := mesh(b, d)
	type motion struct{ from, to Vec3 }
	var paths [200]motion
	for i := range paths {
		x := float64(i * 7919 % (n - 2))
		paths[i] = motion{Vec3{x + .75, .08, .3}, Vec3{x + .95, .08, .32}}
		if i%2 == 1 { // half cross a native seam
			paths[i].to.X += .1
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, p := range paths {
			if !m.WalkSegment(p.from, p.to, .12) {
				b.Fatal(p)
			}
		}
	}
}
