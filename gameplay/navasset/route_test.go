package navasset

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"
)

type testPoly struct {
	ID   int    `json:"id"`
	Area int    `json:"area"`
	V    []Vec3 `json:"vertices"`
}
type testArea struct {
	ID   int     `json:"id"`
	Cost float64 `json:"cost"`
}
type doc struct {
	Format    string     `json:"format"`
	Version   int        `json:"version"`
	Units     string     `json:"units"`
	Up        string     `json:"up"`
	AgentType int        `json:"agentTypeId"`
	Unity     string     `json:"unityVersion"`
	Radius    float64    `json:"agentRadius"`
	Height    float64    `json:"agentHeight"`
	Areas     []testArea `json:"areas"`
	Polys     []testPoly `json:"polygons"`
	Doors     []Portal   `json:"portals"`
}

func fixture(polys ...testPoly) doc {
	return doc{"roost.navmesh", 1, "m", "Y", -7, "test", .3, 1.8, []testArea{{0, 1}}, polys, []Portal{}}
}
func rect(id int, x, z, w, h, y0, y1 float64) testPoly {
	return testPoly{id, 0, []Vec3{{x, y0, z}, {x + w, y1, z}, {x + w, y1, z + h}, {x, y0, z + h}}}
}
func gateX(a, b int, x, z0, z1, y float64) Portal {
	return Portal{a, b, Vec3{x, y, z0}, Vec3{x, y, z1}}
}
func gateZ(a, b int, z, x0, x1, y float64) Portal {
	return Portal{a, b, Vec3{x0, y, z}, Vec3{x1, y, z}}
}
func reverse(p Portal) Portal { return Portal{p.To, p.From, p.Right, p.Left} }
func encode(t testing.TB, d doc) []byte {
	t.Helper()
	v, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func mesh(t testing.TB, d doc) *Mesh {
	t.Helper()
	m, err := Load(bytes.NewReader(encode(t, d)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func route(t testing.TB, m *Mesh, s, g Vec3, tol float64) RouteResult {
	t.Helper()
	r, e := m.Route(s, g, tol)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func mustError(t *testing.T, m *Mesh, s, g Vec3, tol float64, want error) {
	t.Helper()
	_, e := m.Route(s, g, tol)
	if !errors.Is(e, want) {
		t.Fatalf("%v -> %v: expected %v, got %v", s, g, want, e)
	}
}
func ramp() doc {
	d := fixture(rect(30, 0, 0, 2, 2, 0, 1), rect(5, 2, 0, 2, 2, 1.28, 2.28))
	slices.Reverse(d.Polys[1].V)
	d.Doors = []Portal{gateX(30, 5, 2, .4, 1.6, 1)}
	return d
}

func TestRampStepAndDirectedPortal(t *testing.T) {
	d := ramp()
	m := mesh(t, d)
	s, g := Vec3{.25, .2, .2}, Vec3{3.75, 2.1, 1.9}
	r := route(t, m, s, g, .1)
	if !slices.Equal(r.Corridor, []int{30, 5}) || !slices.Equal(r.Portals, d.Doors) {
		t.Fatal(r)
	}
	want := []Vec3{{.25, .125, .2}, {2, 1, 1}, {2, 1.28, 1}, {3.75, 2.155, 1.9}}
	if len(r.Waypoints) != len(want) {
		t.Fatal(r)
	}
	for i, q := range want {
		if dist(q, r.Waypoints[i]) > 1e-8 {
			t.Fatalf("waypoint %d: %v != %v", i, r.Waypoints[i], q)
		}
	}
	mustError(t, m, g, s, .1, ErrNoPath)
	mustError(t, m, s, g, .02, ErrOutsideMesh)
	i := m.Info()
	if i.Polygons != 2 || i.Portals != 1 || i.AgentTypeID != -7 || i.Areas != 1 || i.AgentHeight != 1.8 {
		t.Fatal(i)
	}
}
func TestFloorsAmbiguityIslandsAndFootprint(t *testing.T) {
	d := fixture(rect(10, 0, 0, 2, 2, 0, 0), rect(3, 0, 0, 2, 2, 4, 4), rect(8, 2, 0, 2, 2, 0, 0))
	m := mesh(t, d)
	for _, tc := range []struct {
		y  float64
		id int
	}{{-.2, 10}, {1.99, 10}, {2.01, 3}, {4, 3}} {
		r := route(t, m, Vec3{.5, tc.y, .5}, Vec3{1.5, tc.y, 1.5}, 10)
		if !slices.Equal(r.Corridor, []int{tc.id}) {
			t.Fatal(r)
		}
	}
	mustError(t, m, Vec3{1, 2, 1}, Vec3{1, 0, 1}, 2, ErrAmbiguous)
	mustError(t, m, Vec3{1, 0, 1}, Vec3{1, 2, 1}, 2, ErrAmbiguous)
	mustError(t, m, Vec3{1, 0, 1}, Vec3{1, 4, 1}, .1, ErrNoPath)
	mustError(t, m, Vec3{1, 0, 1}, Vec3{3, 0, 1}, .1, ErrNoPath)
	mustError(t, m, Vec3{-.001, 0, 1}, Vec3{1, 0, 1}, 1000, ErrOutsideMesh)
	for _, x := range []float64{-1, math.NaN(), math.Inf(1)} {
		mustError(t, m, Vec3{}, Vec3{}, x, ErrInvalidQuery)
	}
	mustError(t, m, Vec3{math.NaN(), 0, 0}, Vec3{}, 0, ErrInvalidQuery)
}
func TestOneLongEdgeTwoSubPortals(t *testing.T) {
	d := fixture(rect(0, 0, 0, 1, 2, 0, 0), rect(1, 1.0005, 0, 1, 1, 0, 0), rect(2, 1, 1, 1, 1, .2, .2))
	d.Doors = []Portal{gateX(0, 1, 1, 0, 1, 0), gateX(0, 2, 1, 1, 2, 0)}
	m := mesh(t, d)
	a := Vec3{.5, 0, .5}
	for j, b := range []Vec3{{1.5, 0, .8}, {1.5, .2, 1.5}} {
		r := route(t, m, a, b, 0)
		if !slices.Equal(r.Portals, []Portal{d.Doors[j]}) {
			t.Fatal(r)
		}
	}
	// At a shared edge, equal-height incident polygons are valid endpoint seeds;
	// this does not introduce a link when the same edge is inside a longer route.
	r := route(t, m, Vec3{1, .2, 1.5}, Vec3{1.4, .2, 1.4}, 0)
	if !slices.Equal(r.Corridor, []int{2}) {
		t.Fatal(r)
	}
}
func TestSharedBoundaryCanStartOnEitherSameHeightFace(t *testing.T) {
	d := fixture(rect(0, 0, 0, 1, 1, 0, 0), rect(2, 1, 0, 1, 1, 0, 0), rect(3, 2, 0, 1, 1, 0, 0))
	d.Doors = []Portal{gateX(2, 3, 2, 0, 1, 0)}
	m := mesh(t, d)
	r := route(t, m, Vec3{1, 0, .5}, Vec3{2.5, 0, .5}, 0)
	if !slices.Equal(r.Corridor, []int{2, 3}) {
		t.Fatal(r)
	}
	mustError(t, m, Vec3{.9, 0, .5}, Vec3{2.5, 0, .5}, 0, ErrNoPath)
}
func TestAreaCostAndBentCorridor(t *testing.T) {
	// 0--1--2 (short but expensive); 3--4--5 is the longer cheap detour.
	d := fixture()
	for i := 0; i < 6; i++ {
		d.Polys = append(d.Polys, rect(i, float64(i%3), float64(i/3), 1, 1, 0, 0))
	}
	d.Polys[1].Area = 1
	d.Areas = append(d.Areas, testArea{1, 50})
	doors := []Portal{gateX(0, 1, 1, 0, 1, 0), gateX(1, 2, 2, 0, 1, 0), gateZ(0, 3, 1, 0, 1, 0), gateX(3, 4, 1, 1, 2, 0), gateX(4, 5, 2, 1, 2, 0), gateZ(5, 2, 1, 2, 3, 0)}
	for _, p := range doors {
		d.Doors = append(d.Doors, p, reverse(p))
	}
	s, g := Vec3{.5, 0, .5}, Vec3{2.5, 0, .5}
	r := route(t, mesh(t, d), s, g, 0)
	if !slices.Equal(r.Corridor, []int{0, 3, 4, 5, 2}) || len(r.Waypoints) != 6 {
		t.Fatal(r)
	}
	for i, p := range r.Portals {
		if p.From != r.Corridor[i] || p.To != r.Corridor[i+1] || r.Waypoints[i+1] != lerp(p.Left, p.Right, .5) {
			t.Fatal(r)
		}
	}
	for i, id := range r.Corridor {
		p := d.Polys[id]
		for j := 0; j <= 16; j++ {
			v := lerp(r.Waypoints[i], r.Waypoints[i+1], float64(j)/16)
			if v.X < p.V[0].X || v.Z < p.V[0].Z || v.X > p.V[2].X || v.Z > p.V[2].Z {
				t.Fatalf("segment %d left polygon %d at %v", i, id, v)
			}
		}
	}
	d.Areas[1].Cost = .5
	r = route(t, mesh(t, d), s, g, 0)
	if !slices.Equal(r.Corridor, []int{0, 1, 2}) {
		t.Fatal(r)
	}
}
func TestTwistedQuadUsesSurfaceNotAirChord(t *testing.T) {
	// Four vertices on a folded roof: opposite diagonal endpoints at y=0,
	// other corners y=2; the arithmetic hub lies at y=1. A straight 3D
	// chord between the low corners would miss that hub by one metre.
	p := rect(9, 0, 0, 2, 2, 0, 0)
	p.V[1].Y = 2
	p.V[3].Y = 2
	m := mesh(t, fixture(p))
	s, g := p.V[0], p.V[2]
	r := route(t, m, s, g, 0)
	want := []Vec3{s, {1, 1, 1}, g}
	if !slices.Equal(r.Waypoints, want) {
		t.Fatal(r)
	}
	for i := 1; i < len(want); i++ {
		for j := 0; j <= 10; j++ {
			q := lerp(want[i-1], want[i], float64(j)/10)
			if _, err := m.locate(q, 0); err != nil {
				t.Fatal(q, err)
			}
		}
	}
}
func TestConcurrentResultsAreDetached(t *testing.T) {
	m := mesh(t, ramp())
	s, g := Vec3{.5, .25, .3}, Vec3{3, 1.78, 1}
	want := route(t, m, s, g, 0)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				r, e := m.Route(s, g, 0)
				if e != nil || !reflect.DeepEqual(r, want) {
					t.Errorf("%v %v", r, e)
					return
				}
				r.Corridor[0] = -1
				r.Portals[0].Left.Y = 100
				r.Waypoints[0].X = -1
				_ = m.Info()
			}
		}()
	}
	wg.Wait()
}

func BenchmarkLocalOnLargeDisconnectedMap(b *testing.B) {
	d := fixture()
	for i := 0; i < 20_000; i++ {
		d.Polys = append(d.Polys, rect(i, float64(i)*2, 0, 1, 1, 0, 0))
	}
	m := mesh(b, d)
	s, g := Vec3{17000.1, 0, .2}, Vec3{17000.8, 0, .9}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := m.Route(s, g, .01); err != nil {
			b.Fatal(err)
		}
	}
}
