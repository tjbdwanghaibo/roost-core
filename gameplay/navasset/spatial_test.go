package navasset

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

func TestSpatialIndexOverlappingLayersAndSparseIDs(t *testing.T) {
	d := fixture()
	const floors = 24
	for z := 0; z < 4; z++ {
		for x := 0; x < 5; x++ {
			for y := 0; y < floors; y++ {
				id := (y*20 + z*5 + x) * 13
				d.Polys = append(d.Polys, rect(id, float64(x), float64(z), 1, 1, float64(y)*4, float64(y)*4))
			}
		}
	}
	random := rand.New(rand.NewSource(3))
	random.Shuffle(len(d.Polys), func(i, j int) { d.Polys[i], d.Polys[j] = d.Polys[j], d.Polys[i] })
	m := mesh(t, d)
	for _, p := range d.Polys {
		s := p.V[0]
		s.X += .49
		s.Z += .1
		s.Y += .7
		g := s
		g.Z += .7
		r := route(t, m, s, g, 200)
		if !slices.Equal(r.Corridor, []int{p.ID}) {
			t.Fatalf("at %v: got %v, want %d", s, r.Corridor, p.ID)
		}
	}
	mustError(t, m, Vec3{1.1, 42, 2.1}, Vec3{1.2, 44, 2.2}, 200, ErrAmbiguous)
}

func TestNonplanarSegmentsFollowAllCrossedFaces(t *testing.T) {
	// Independent piecewise surface oracle for a 2x2 twisted square. The
	// four sectors are each the points nearest one side of the footprint.
	height := func(x, z float64) float64 {
		side := min(x, z, 2-x, 2-z)
		switch side {
		case z:
			return x
		case 2 - x:
			return 2 - z
		case 2 - z:
			return 2 - x
		default:
			return z
		}
	}
	p := rect(90, 0, 0, 2, 2, 0, 0)
	p.V[1].Y = 2
	p.V[3].Y = 2
	random := rand.New(rand.NewSource(6))
	for winding := 0; winding < 2; winding++ {
		slices.Reverse(p.V)
		m := mesh(t, fixture(p))
		point := func() Vec3 { x, z := random.Float64()*2, random.Float64()*2; return Vec3{x, height(x, z), z} }
		for it := 0; it < 200; it++ {
			s, g := point(), point()
			r := route(t, m, s, g, 0)
			for j := 1; j < len(r.Waypoints); j++ {
				for k := 0; k <= 10; k++ {
					q := lerp(r.Waypoints[j-1], r.Waypoints[j], float64(k)/10)
					if math.Abs(q.Y-height(q.X, q.Z)) > 1e-8 {
						t.Fatalf("%v -> %v via %v; left surface at %v", s, g, r.Waypoints, q)
					}
				}
			}
		}
	}
}
