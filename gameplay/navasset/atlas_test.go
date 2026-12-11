package navasset

import (
	"math"
	"reflect"
	"sort"
	"testing"
)

// Read positive-Z strokes on one X seam back out of the *drawing*; this is
// independent of portal matching. rect's west polygon faces east on this side.
func atlasZIntervals(s AtlasSurface, x, y float64) [][2]float64 {
	var got [][2]float64
	for _, e := range s.Edges {
		if e[0] == x && e[3] == x && e[1] == y && e[4] == y && e[5] > e[2] {
			got = append(got, [2]float64{e[2], e[5]})
		}
	}
	sort.Slice(got, func(i, j int) bool { return got[i][0] < got[j][0] })
	return got
}

func assertAtlasIntervals(t *testing.T, got, want [][2]float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("intervals %v; want %v", got, want)
	}
	for i, p := range got {
		if math.Abs(p[0]-want[i][0]) > 1e-8 || math.Abs(p[1]-want[i][1]) > 1e-8 {
			t.Fatalf("intervals %v; want %v", got, want)
		}
	}
}

func TestAtlasSharedInteriorAndExterior(t *testing.T) {
	d := fixture(rect(9, 0, 0, 1, 1, 0, 0), rect(3, 1, 0, 1, 1, 0, 0))
	p := gateX(9, 3, 1, 0, 1, 0)
	d.Doors = []Portal{p, reverse(p)}
	m := mesh(t, d)
	s := m.Atlas()
	if len(s.Edges) != 6 || len(s.Faces) != 2 || !reflect.DeepEqual(s.Faces[0], []float64{0, 0, 0, 1, 0, 0, 1, 0, 1, 0, 0, 1}) {
		t.Fatal(s)
	}
	for _, e := range s.Edges {
		if e[0] == 1 && e[3] == 1 {
			t.Fatal("shared edge drawn as wall", e)
		}
	}
	s.Faces[0][0], s.Edges[0][0] = 123, 456
	if fresh := m.Atlas(); fresh.Faces[0][0] != 0 || fresh.Edges[0][0] != 0 {
		t.Fatal("atlas exposes mutable graph data")
	}
}

func TestAtlasDirectedSplitAndStack(t *testing.T) {
	d := fixture(rect(9, 0, 0, 1, 4, 0, 0), rect(3, 1, 0, 1, 2, .2, .2),
		rect(1, 1, 2, 1, 2, .3, .3), rect(17, 0, 0, 1, 4, 3, 3))
	d.Doors = []Portal{gateX(9, 1, 1, 2, 3.7, .1), gateX(9, 3, 1, .3, 2, .1)}
	m := mesh(t, d)
	s := m.Atlas()
	assertAtlasIntervals(t, atlasZIntervals(s, 1, 0), [][2]float64{{0, .3}, {3.7, 4}})
	assertAtlasIntervals(t, atlasZIntervals(s, 1, 3), [][2]float64{{0, 4}})
	for _, e := range [][6]float64{{1, .2, 2, 1, .2, 0}, {1, .3, 4, 1, .3, 2}} {
		found := false
		for _, q := range s.Edges {
			found = found || q == e
		}
		if !found {
			t.Fatal("incoming-only opening removed receiver's blocked edge", e)
		}
	}
	for _, tc := range []struct {
		z, destY float64
		want     bool
	}{{.29, .2, false}, {.31, .2, true}, {1.99, .2, true}, {2.01, .3, true}, {3.69, .3, true}, {3.71, .3, false}} {
		a, b := Vec3{.9, 0, tc.z}, Vec3{1.1, tc.destY, tc.z}
		if m.WalkSegment(a, b, .01) != tc.want || m.WalkSegment(b, a, .01) {
			t.Fatal("physical oracle disagrees", tc)
		}
	}
}

func TestAtlasPhysicalSlitOverlapAndSkew(t *testing.T) {
	for _, tc := range []struct {
		name   string
		x0, x1 float64 // offset of destination edge at z=0, z=1
		want   [][2]float64
	}{
		{"microscopic slit", .00005, .00005, [][2]float64{{0, 1}}},
		{"overlapping native footprints", -.00005, -.00005, [][2]float64{{0, .1}, {.9, 1}}},
		{"rounded window on exact seam", 0, 0, [][2]float64{{0, .1}, {.9, 1}}},
		{"only half actually touches", -.00005, .00005, [][2]float64{{0, .1}, {.5, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := fixture(rect(0, 0, 0, 1, 1, 0, 0), rect(1, 1, 0, 1, 1, 0, 0))
			d.Polys[1].V[0].X += tc.x0
			d.Polys[1].V[3].X += tc.x1
			d.Doors = []Portal{gateX(0, 1, 1.0004, .1, .9, 0)}
			m := mesh(t, d)
			assertAtlasIntervals(t, atlasZIntervals(m.Atlas(), 1, 0), tc.want)
			for _, z := range []float64{.05, .25, .75, .95} {
				pass := true
				for _, blocked := range tc.want {
					pass = pass && !(blocked[0] <= z && z <= blocked[1])
				}
				if m.WalkSegment(Vec3{.9, 0, z}, Vec3{1.1, 0, z}, 0) != pass {
					t.Fatal("drawing must agree with physical chord", z, pass)
				}
			}
		})
	}
}

func TestAtlasTiltedPartialWindowKeepsSourceHeights(t *testing.T) {
	d := fixture(testPoly{71, 0, []Vec3{{-1, 0, -1}, {1, 0, -1}, {-1, 2, 1}}}, testPoly{900, 0, []Vec3{{1, 0, -1}, {1, 2, 1}, {-1, 2, 1}}})
	d.Doors = []Portal{{71, 900, Vec3{.5, .5, -.5}, Vec3{-.5, 1.5, .5}}}
	s := mesh(t, d).Atlas()
	var sloped [][6]float64
	for _, e := range s.Edges {
		if math.Abs(e[0]+e[2])+math.Abs(e[3]+e[5]) < 1e-8 {
			sloped = append(sloped, e)
		}
	}
	want := [][6]float64{{1, 0, -1, .5, .5, -.5}, {-.5, 1.5, .5, -1, 2, 1}, {-1, 2, 1, 1, 0, -1}}
	if len(sloped) != len(want) {
		t.Fatal(sloped)
	}
	for i, e := range sloped {
		for j, v := range e {
			if math.Abs(v-want[i][j]) > 1e-9 {
				t.Fatal(sloped)
			}
		}
	}
}

func TestAtlasPhysicalStepClipsAtActualSourceEdge(t *testing.T) {
	// Portal metadata is on the destination's west edge, 0.5 mm inside
	// source. At x=1 the destination is 0.0005 higher than on that edge.
	// Its height also rises 0.001 along Z; only the lower half can be crossed
	// directly at the source boundary within the physical 0.60 m step limit.
	d := fixture(rect(0, 0, 0, 1, 1, 0, 0), rect(1, .9995, 0, 1, 1, .599, 1.599))
	d.Polys[1].V[2].Y += .001
	d.Polys[1].V[3].Y += .001
	d.Doors = []Portal{gateX(0, 1, .9995, 0, 1, .6)}
	assertAtlasIntervals(t, atlasZIntervals(mesh(t, d).Atlas(), 1, 0), [][2]float64{{.5001, 1}})
}
