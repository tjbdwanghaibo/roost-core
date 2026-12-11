package fpsarena

import "math"

// Exact horizontal configuration space for this arena: a heightfield floor,
// rectangular solids, and flat building pads. No walk through a sill or via
// a diagonal point-contact. There is no N×N raster for the 2 km landscape.
type navRect struct{ x0, z0, x1, z1 float64 }

func (r navRect) contains(p Vec3) bool {
	return r.x0 <= p.X && p.X <= r.x1 && r.z0 <= p.Z && p.Z <= r.z1
}

// Straight walk is performed X then Z within a simulation step. Its staircase
// stays within one move step of the chord. A close diagonal gets the portal
// route instead; length (even 2 km) does not change this test's cost.
func (r navRect) cuts(a, b Vec3) bool {
	dx, dz := b.X-a.X, b.Z-a.Z
	pad := 0.0
	if dx != 0 && dz != 0 {
		pad = moveSpeed / SimHz
	}
	lo, hi := 0., 1.
	return clip(r.x0-pad, r.x1+pad, a.X, dx, &lo, &hi) && clip(r.z0-pad, r.z1+pad, a.Z, dz, &lo, &hi)
}

var navBody, _ = shape(Entity{Kind: Player, HP: 1}) // standing body relative to feet
var navBounds = navRect{-mapHalf - navBody.lo.X, -mapHalf - navBody.lo.Z, mapHalf - navBody.hi.X, mapHalf - navBody.hi.Z}

func (s *scene) navObstacle(b box) (navRect, bool) {
	// A portal can lie exactly on an expanded face. Subtracting the body
	// half-width in walk may then round back *inside* the solid even though
	// expansion rounded outward originally. Keep a sub-micron numeric skin
	// (also larger than steering's arrival epsilon), not a gameplay radius.
	const skin = 1e-7
	r := navRect{b.lo.X - navBody.hi.X - skin, b.lo.Z - navBody.hi.Z - skin, b.hi.X - navBody.lo.X + skin, b.hi.Z - navBody.lo.Z + skin}
	// Heights on a terrain triangle are bounded by its three vertex heights.
	// Each obstacle on this map spans at most two cells per axis (one room
	// roof is the largest); the <=9 vertex reads also cover relocated props.
	cell := func(v float64) int { return max(0, min(terrainN-1, int((v+mapHalf)/cellMetres))) }
	low, high := math.Inf(1), math.Inf(-1)
	for z := cell(r.z0); z <= cell(r.z1)+1; z++ {
		for x := cell(r.x0); x <= cell(r.x1)+1; x++ {
			h := s.elevations[z][x]
			low, high = min(low, h), max(high, h)
		}
	}
	return r, low+navBody.lo.Y < b.hi.Y && high+navBody.hi.Y > b.lo.Y
}

const navCellCap = 1024 // hard ceiling, fail closed if a future layout exceeds it

// A portal is an entire shared edge interval, not a point at a wall corner.
func navPortal(a, b navRect) (vertical bool, axis, lo, hi float64, ok bool) {
	if a.x1 == b.x0 || a.x0 == b.x1 {
		axis = max(a.x0, b.x0)
		lo, hi = max(a.z0, b.z0), min(a.z1, b.z1)
		return true, axis, lo, hi, hi-lo > 1e-8
	}
	if a.z1 == b.z0 || a.z0 == b.z1 {
		axis = max(a.z0, b.z0)
		lo, hi = max(a.x0, b.x0), min(a.x1, b.x1)
		return false, axis, lo, hi, hi-lo > 1e-8
	}
	return false, 0, 0, 0, false
}

func navCrossing(a, b navRect, from, goal Vec3) Vec3 {
	vertical, axis, lo, hi, _ := navPortal(a, b)
	u, v, gu, gv := from.X, from.Z, goal.X, goal.Z
	if !vertical {
		u, v, gu, gv = v, u, gv, gu
	}
	t := 1.0
	if gu != u {
		t = max(0., min(1., (axis-u)/(gu-u)))
	}
	margin := min((hi-lo)/2, 0.15)
	z := max(lo+margin, min(hi-margin, v+t*(gv-v)))
	if vertical {
		return Vec3{X: axis, Z: z}
	}
	return Vec3{X: z, Z: axis}
}

type navCell struct {
	navRect
	first int // 1-based link or 0
}
type navLink struct{ to, next int }

type navBuild uint8

const (
	navStatic navBuild = iota
	navProps
	navCut
	navJoin
	navReady
	navOverflow
)

type navMesh struct {
	stage   navBuild
	rev     uint64
	obs     []navRect
	statics int // complete static prefix; dynamic rebuilds reuse it
	cells   []navCell
	links   []navLink
	i, j    int // persistent build cursors
}

func (m *navMesh) invalidate() {
	m.rev++
	if m.stage == navStatic {
		return
	}
	m.stage, m.i, m.j = navProps, 0, 0
	m.obs = m.obs[:m.statics]
}

// One call handles one surface, prop, rectangle subtraction, rectangle-pair
// adjacency check, or phase transition. No recursive search or bulk rasterize.
func (m *navMesh) buildOne(w *World) {
	switch m.stage {
	case navStatic:
		if m.i == len(w.scene.items) {
			m.statics = len(m.obs)
			m.stage, m.i = navProps, 0
			return
		}
		it := w.scene.items[m.i]
		m.i++
		if it.solid {
			if r, on := w.scene.navObstacle(it.bounds); on {
				m.obs = append(m.obs, r)
			}
		}
	case navProps:
		props := w.states[len(w.seats):]
		if m.i == len(props) {
			m.cells = append(m.cells[:0], navCell{navRect: navBounds})
			m.links = m.links[:0]
			m.stage, m.i, m.j = navCut, 0, 0
			return
		}
		b, on := shape(props[m.i])
		m.i++
		if on {
			if r, blocks := w.scene.navObstacle(b); blocks {
				m.obs = append(m.obs, r)
			}
		}
	case navCut:
		if m.i == len(m.obs) {
			m.stage, m.i, m.j = navJoin, 0, 1
			return
		}
		if m.j < 0 {
			m.i++
			m.j = len(m.cells) - 1
			return
		}
		k := m.j
		m.j--
		a, b := m.cells[k].navRect, m.obs[m.i]
		x0, x1, z0, z1 := max(a.x0, b.x0), min(a.x1, b.x1), max(a.z0, b.z0), min(a.z1, b.z1)
		if x0 >= x1 || z0 >= z1 {
			return
		}
		// Descending cursor: only previously examined cells or new fragments
		// can move into k. None of the four fragments intersects this cutter.
		n := len(m.cells) - 1
		m.cells[k] = m.cells[n]
		m.cells = m.cells[:n]
		for _, r := range [...]navRect{{a.x0, a.z0, x0, a.z1}, {x1, a.z0, a.x1, a.z1}, {x0, a.z0, x1, z0}, {x0, z1, x1, a.z1}} {
			if r.x0 < r.x1 && r.z0 < r.z1 {
				if len(m.cells) >= navCellCap {
					m.stage = navOverflow
					return
				}
				m.cells = append(m.cells, navCell{navRect: r})
			}
		}
	case navJoin:
		if m.i >= len(m.cells) {
			m.stage = navReady
			return
		}
		if m.j >= len(m.cells) {
			m.i++
			m.j = m.i + 1
			return
		}
		i, j := m.i, m.j
		m.j++
		if _, _, _, _, ok := navPortal(m.cells[i].navRect, m.cells[j].navRect); !ok {
			return
		}
		m.links = append(m.links, navLink{j, m.cells[i].first}, navLink{i, m.cells[j].first})
		m.cells[i].first, m.cells[j].first = len(m.links)-1, len(m.links)
	}
}
