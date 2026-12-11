package fpsarena

import (
	"math"
	"slices"
	"sync"
)

// ComplexSolid is one closed, world-space Switchyard box, in metres. Coordinates
// are feet/Y-up, as in Entity.Pos. Both the host's layout file and the authority
// consume this inventory; the Unity scene need not reconstruct any dimensions.
type ComplexSolid struct {
	Role string `json:"role"`
	Min  Vec3   `json:"min"`
	Max  Vec3   `json:"max"`
}

const (
	yardZ            = -54.0
	yardDeck         = 4.0
	yardSoffit       = 3.6
	lookoutHeight    = 3.5
	yardSpawnSpacing = 2.4
)

func yardPoint(x, y, z float64) Vec3 { return Vec3{x, y, yardZ + z} }

var yardInventory = buildSwitchyard()

// ComplexGeometry returns an owned copy of the additive S01 solids. Terrain,
// other stations, movable props and the optional traversal course stay separate.
func ComplexGeometry() []ComplexSolid { return slices.Clone(yardInventory) }

func buildSwitchyard() []ComplexSolid {
	var solids []ComplexSolid
	box := func(role string, x0, y0, z0, x1, y1, z1 float64) {
		solids = append(solids, ComplexSolid{role, yardPoint(x0, y0, z0), yardPoint(x1, y1, z1)})
	}
	// A cutout runs from the ground to the lintel. There is no invisible
	// door proxy behind it. Connected runs meet beneath the overhead ring.
	type gap struct{ lo, hi float64 }
	wall := func(alongX bool, fixed, start, end float64, doors ...gap) {
		panel := func(role string, a, y, b float64) {
			if alongX {
				box(role, a, y, fixed-.2, b, yardSoffit, fixed+.2)
			} else {
				box(role, fixed-.2, y, a, fixed+.2, yardSoffit, b)
			}
		}
		for _, g := range doors {
			panel("wall", start, 0, g.lo)
			panel("lintel", g.lo, 2.75, g.hi)
			start = g.hi
		}
		panel("wall", start, 0, end)
	}
	wall(true, -22, -32.2, 32.2, gap{-2.5, 2.5}) // rear entrance to the transverse hall
	wall(true, -14, -18, 18, gap{-10.5, -5.5}, gap{5.5, 10.5})
	for _, side := range []float64{-1, 1} {
		x0, x1 := min(32*side, 18*side), max(32*side, 18*side)
		wall(false, 32*side, -22, 12, gap{-7.5, -2.5}, gap{5.5, 10.8})
		wall(false, 18*side, -14, 12, gap{-12, -6}, gap{4.8, 11.4})
		wall(true, 12, x0, x1, gap{min(29.5*side, 20.5*side), max(29.5*side, 20.5*side)})
		box("deck", x0-.2, yardSoffit, -14, x1+.2, yardDeck, 12.2)
		box("rail", 32*side-.12, yardDeck, -21.8, 32*side+.12, yardDeck+.55, 11.8)
	}
	box("deck", -32.2, yardSoffit, -22.2, 32.2, yardDeck, -14)
	box("deck", -17.8, yardSoffit, -2.6, 17.8, yardDeck, 2.6) // level crossing above the lower court
	box("rail", -32.2, yardDeck, -22.2, 32.2, yardDeck+.55, -21.9)
	for _, x := range []float64{-6.2, 6.2} {
		for _, z := range []float64{-2.15, 2.15} {
			box("support", x-.3, 0, z-.3, x+.3, yardSoffit, z+.3)
		}
	}
	// Lower court: two open mouths looking into the interior, interrupted
	// sight lines at player height, and asymmetric stacks on the two floors.
	for _, span := range [][2]float64{{-18, -5.6}, {-.4, 4.6}, {9.4, 18}} {
		box("wall", span[0], 0, 11.8, span[1], 2.25, 12.2)
	}
	box("crate", -1.8, 0, -4.4, 1.8, 1.7, -.8)
	box("crate", -.9, 1.7, -3.7, 1.1, 2.75, -1.6)
	box("crate", -8.7, 0, 1, -6.8, 1.35, 3.6)
	box("crate", 5.2, 0, -4.9, 8.4, 2.05, -3.3)
	box("crate", -31, 0, -16.6, -29.2, 1.9, -13.1)
	box("crate", 20, 0, -4, 21.8, 2.3, -.8)
	box("crate", 23.3, yardDeck, -13.7, 27, yardDeck+1.65, -9)
	box("crate", -27, yardDeck, -6.5, -24.2, yardDeck+1.3, -3.2)
	// No wall between the two spectators and the action. The rear kerb is
	// behind their eyes and the four piers meet the same slab they stand on.
	box("deck", -7, lookoutHeight-.4, 20, 7, lookoutHeight, 26)
	box("rail", -7, lookoutHeight, 25.7, 7, lookoutHeight+.55, 26)
	for _, x := range []float64{-6.4, 6.4} {
		for _, z := range []float64{20.7, 25.3} {
			box("support", x-.38, 0, z-.38, x+.38, lookoutHeight-.4, z+.38)
		}
	}
	return solids
}

func withSwitchyard(base *scene) *scene {
	// The BVH builder reorders items in place: never append into or sort the
	// backing arrays used by a running legacy world (including the course).
	s := *base
	s.items, s.faces, s.tree = slices.Clone(base.items), slices.Clone(base.faces), nil
	for _, solid := range yardInventory {
		s.addBox(box{solid.Min, solid.Max})
	}
	s.build(0, len(s.items))
	return &s
}

var sharedComplexScene = sync.OnceValue(func() *scene { return withSwitchyard(sharedScene()) })
var sharedComplexTraversalScene = sync.OnceValue(func() *scene { return withSwitchyard(sharedTraversalScene()) })

type yardLoop struct {
	seats int
	nodes []Vec3
	// Absolute arc length at the end of each edge, including the closing edge.
	ends []float64
}

func loop(seats int, y float64, coords ...[2]float64) yardLoop {
	r := yardLoop{seats: seats, nodes: make([]Vec3, len(coords)), ends: make([]float64, len(coords))}
	total := 0.0
	for i, c := range coords {
		r.nodes[i] = yardPoint(c[0], y, c[1])
		next := coords[(i+1)%len(coords)]
		total += math.Hypot(next[0]-c[0], next[1]-c[1])
		r.ends[i] = total
	}
	return r
}

var yardLoops = buildYardLoops()

func buildYardLoops() []yardLoop {
	var routes []yardLoop
	for _, side := range []float64{-1, 1} {
		// Through the end doors, turn in the rear gallery and return
		// through the inner corner doors, with distinct incoming lanes.
		routes = append(routes, loop(16, 0, [2]float64{27 * side, 16}, [2]float64{27 * side, -19.3},
			[2]float64{8 * side, -19.3}, [2]float64{8 * side, -8}, [2]float64{23 * side, -8}, [2]float64{23 * side, 16}))
	}
	for _, side := range []float64{-1, 1} {
		// Dogleg from the outside loading lane, across the side gallery,
		// into the open yard and back behind the portal wall.
		routes = append(routes, loop(12, 0, [2]float64{30 * side, -5}, [2]float64{36 * side, -5},
			[2]float64{36 * side, 7.5}, [2]float64{12 * side, 7.5}, [2]float64{12 * side, -10.5}, [2]float64{30 * side, -10.5}))
	}
	routes = append(routes,
		loop(16, 0, [2]float64{-10, 5}, [2]float64{-10, -6}, [2]float64{3, -6}, [2]float64{3, -11},
			[2]float64{13.8, -11}, [2]float64{13.8, 6}, [2]float64{7, 6}, [2]float64{7, 15}, [2]float64{-3, 15}, [2]float64{-3, 5}),
		loop(12, 0, [2]float64{-25, 9.5}, [2]float64{-25, -17}, [2]float64{25, -17}, [2]float64{25, 9.5},
			[2]float64{10.5, 9.5}, [2]float64{10.5, -7}, [2]float64{-5, -7}, [2]float64{-5, 9.5}),
		// One continuous elevated level, no invisible elevator or step-up.
		loop(16, yardDeck, [2]float64{-22, 0}, [2]float64{25, 0}, [2]float64{25, -7}, [2]float64{29, -7},
			[2]float64{29, -18}, [2]float64{-25, -18}, [2]float64{-25, -9}, [2]float64{-22, -9}))
	return routes
}

func yardAssignment(id uint64) (*yardLoop, int) {
	if id <= battleObservers || id > battleSeats {
		return nil, 0
	}
	slot := int(id) - battleObservers - 1
	for i := range yardLoops {
		r := &yardLoops[i]
		if slot < r.seats {
			return r, slot
		}
		slot -= r.seats
	}
	return nil, 0
}

// ComplexRoute returns a shared READ-ONLY closed patrol polyline for a battle
// NPC. The last node leads to the first; invalid IDs and observers return nil.
// The Y component is the supported foot elevation, not head height.
func ComplexRoute(id uint64) []Vec3 {
	r, _ := yardAssignment(id)
	if r == nil {
		return nil
	}
	return r.nodes
}

func (r *yardLoop) pointAt(fraction float64) Vec3 {
	d := (fraction - math.Floor(fraction)) * r.ends[len(r.ends)-1]
	start := 0.0
	for i, end := range r.ends {
		if d <= end {
			a, b := r.nodes[i], r.nodes[(i+1)%len(r.nodes)]
			return add(a, mul(sub(b, a), (d-start)/(end-start)))
		}
		start = end
	}
	return r.nodes[0]
}

func (w *World) switchyardSpawn(id uint64) (Entity, bool) {
	r, slot := yardAssignment(id)
	if r == nil {
		return Entity{}, false
	}
	// Equal arc length, not equal node index: the long halls start occupied
	// throughout their length. Search outward on THIS loop if home is taken.
	home := (float64(slot) + .37) / float64(r.seats)
	const samples = 128
	for n := 0; n < samples; n++ {
		offset := (n + 1) / 2
		if n%2 == 0 {
			offset = -offset
		}
		if e, ok := w.battleVacancy(id, r.pointAt(home+float64(offset)/samples)); ok {
			return e, true
		}
	}
	return Entity{}, false // no safe slot; next simulation tick retries
}
