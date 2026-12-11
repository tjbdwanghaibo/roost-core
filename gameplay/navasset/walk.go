package navasset

import (
	"context"
	"math"
)

// WalkPoint reports whether a physical foot has an unambiguous ground surface at
// its XZ. heightTolerance is vertical only, in metres; it never widens a polygon.
func (m *Mesh) WalkPoint(p Vec3, heightTolerance float64) bool {
	return m != nil && validVec(p) && walkTolerance(heightTolerance) && m.walkFace(p, heightTolerance) >= 0
}

func walkTolerance(t float64) bool { return t >= 0 && !math.IsInf(t, 1) }

// WalkSegment checks the entire XZ chord, not reachability by a detour. Heights
// are physical feet selecting the endpoint layers; intermediate ground follows
// the native surface, not a linearly interpolated airborne 3D chord.
func (m *Mesh) WalkSegment(from, to Vec3, heightTolerance float64) bool {
	if m == nil || !validVec(from) || !validVec(to) || !walkTolerance(heightTolerance) {
		return false
	}
	s := m.walkFace(from, heightTolerance)
	if s < 0 || from == to {
		return s >= 0
	}
	g := m.walkFace(to, heightTolerance)
	if g < 0 {
		return false
	}
	if from.X == to.X && from.Z == to.Z {
		// No horizontal crossing: allow foot quantisation on one surface, not
		// a vertical teleport (even with an excessively generous height band).
		return s == g && math.Abs(from.Y-to.Y) <= maxStep+heightEps
	}
	if s == g || m.polys[s].island != m.polys[g].island {
		return s == g // convex footprint includes the whole chord
	}
	line := newWalkLine(from, to)
	// Reachable states are native faces entered at an actual crossing on this
	// chord. By convexity the subsegment between any two such points in a face
	// stays inside it. Process earliest entry first: later entries into the
	// same face can never open a new forward crossing. Equal positions must be
	// allowed (a fan of directed portals may meet at exactly one vertex).
	var local [8]walkState
	queue := local[:1]
	queue[0] = walkState{face: s}
	done := make(map[int]bool)
	for len(queue) > 0 {
		var at walkState
		at, queue = popWalk(queue)
		if done[at.face] {
			continue
		}
		done[at.face] = true
		for j := range m.polys[at.face].out {
			e := &m.polys[at.face].out[j]
			if done[e.to] {
				continue
			}
			lo, hi, ok := line.crossing(e, &m.polys[at.face], &m.polys[e.to])
			if !ok || hi+pointEps < at.distance {
				continue
			}
			next := max(lo, at.distance)
			if e.clipWalk {
				p := lerp(from, to, next/line.length)
				if math.Abs(m.polys[at.face].heightAt(p)-m.polys[e.to].heightAt(p)) > maxStep+heightEps {
					continue
				}
			}
			if e.to == g {
				return true
			}
			queue = pushWalk(queue, walkState{e.to, next})
		}
	}
	return false
}

func (m *Mesh) walkFace(q Vec3, tol float64) int {
	var small [8]hit
	h, err := m.locateInto(context.Background(), q, tol, small[:0])
	if err != nil {
		return -1
	}
	if len(h) == 1 {
		return h[0].i
	}
	// A stateless caller may stop precisely on a seam and resume next tick.
	// Multiple unrelated surfaces here would let two accepted ticks launder
	// an unlinked wall. Require one locally linked fan and choose a stable
	// owner; crossing to/from that owner still checks the actual direction.
	var local [8]int
	parents := local[:]
	var indices map[int]int
	if len(h) > len(local) {
		parents = make([]int, len(h))
		indices = make(map[int]int, len(h))
	}
	owner := h[0].i
	for j, v := range h {
		parents[j] = j
		if indices != nil {
			indices[v.i] = j
		}
		if m.polys[v.i].id < m.polys[owner].id {
			owner = v.i
		}
	}
	root := func(i int) int {
		for parents[i] != i {
			parents[i] = parents[parents[i]]
			i = parents[i]
		}
		return i
	}
	groups := len(h)
	for j, v := range h {
		for k := range m.polys[v.i].out {
			e := &m.polys[v.i].out[k]
			var dest int
			if indices != nil {
				var ok bool
				if dest, ok = indices[e.to]; !ok {
					continue
				}
			} else {
				for dest < len(h) && h[dest].i != e.to {
					dest++
				}
				if dest == len(h) {
					continue
				}
			}
			u, w := root(j), root(dest)
			if u == w {
				continue
			}
			if !e.walkContainsHit(q) {
				continue
			}
			parents[u] = w
			groups--
			if groups == 1 {
				return owner
			}
		}
	}
	return -1
}

// Caller already proved q is in both footprints on the same layer. Opposed
// boundary half-planes bound the overlap across the seam; the finite native
// opening bounds it along the seam.
func (e *link) walkContainsHit(q Vec3) bool {
	a, b := e.portal.Left, e.portal.Right
	if !e.clipWalk {
		return dxz(nearestXZ(a, b, q), q) <= pointEps
	}
	gate := newWalkLine(a, b)
	u := gate.along(q)
	return u >= -pointEps && u <= gate.length+pointEps
}

type walkLine struct {
	origin, end  Vec3
	x, z, length float64 // unit direction and length in metres
}

func newWalkLine(a, b Vec3) walkLine {
	d := dxz(a, b)
	return walkLine{a, b, (b.X - a.X) / d, (b.Z - a.Z) / d, d}
}

func (l walkLine) along(q Vec3) float64 {
	return (q.X-l.origin.X)*l.x + (q.Z-l.origin.Z)*l.z
}

// Some native tile exports overlap by a fraction of a float32 cell. Requiring
// coincident boundary lines loses these real seams. Only for non-exact gates,
// clip the chord to BOTH true footprints and to the exported tangent window:
// continuous overlap survives, empty space never does (no edgeSlack inflation).
func (l walkLine) crossing(e *link, src, dst *polygon) (lo, hi float64, ok bool) {
	a, b := e.portal.Left, e.portal.Right
	if !e.clipWalk {
		return l.interval(a, b)
	}
	lo, hi = 0, l.length
	clip := func(d0, d1, eps float64) bool {
		if math.Abs(d0) <= eps {
			d0 = 0
		}
		if math.Abs(d1) <= eps {
			d1 = 0
		}
		if d0 < 0 && d1 < 0 {
			return false
		}
		if d0 < 0 {
			lo = max(lo, l.length*(d0/(d0-d1)))
		} else if d1 < 0 {
			hi = min(hi, l.length*(d0/(d0-d1)))
		}
		return lo <= hi+pointEps
	}
	gate := newWalkLine(a, b)
	u, v := gate.along(l.origin), gate.along(l.end)
	if !clip(u, v, pointEps) || !clip(gate.length-u, gate.length-v, pointEps) {
		return 0, 0, false
	}
	for _, p := range [2]*polygon{src, dst} {
		for i, a := range p.v {
			b := p.v[(i+1)%len(p.v)]
			if !clip(p.ccw*side(a, b, l.origin), p.ccw*side(a, b, l.end), pointEps*dxz(a, b)) {
				return 0, 0, false
			}
		}
	}
	return lo, hi, true
}

// Intersection of the closed chord with one finite portal, in metres along
// the chord. Collinear overlap is an interval, not an arbitrary midpoint.
func (l walkLine) interval(a, b Vec3) (lo, hi float64, ok bool) {
	ax, az := a.X-l.origin.X, a.Z-l.origin.Z
	bx, bz := b.X-l.origin.X, b.Z-l.origin.Z
	da, db := cross(l.x, l.z, ax, az), cross(l.x, l.z, bx, bz)
	if min(da, db) > pointEps || max(da, db) < -pointEps {
		return 0, 0, false
	}
	ta, tb := ax*l.x+az*l.z, bx*l.x+bz*l.z
	switch {
	case math.Abs(da) <= pointEps && math.Abs(db) <= pointEps:
		lo, hi = min(ta, tb), max(ta, tb)
	case (da < 0) != (db < 0):
		lo = ta + (tb-ta)*(da/(da-db))
		hi = lo
	case math.Abs(da) <= pointEps:
		lo, hi = ta, ta
	default:
		lo, hi = tb, tb
	}
	if hi < -pointEps || lo > l.length+pointEps {
		return 0, 0, false
	}
	return max(0, min(l.length, lo)), max(0, min(l.length, hi)), true
}

type walkState struct {
	face     int
	distance float64
}

// Small typed min-heap: typical portal crossings fit on the query's stack.
func pushWalk(q []walkState, s walkState) []walkState {
	i := len(q)
	q = append(q, s)
	for i > 0 {
		p := (i - 1) / 2
		if q[p].distance <= s.distance {
			break
		}
		q[i] = q[p]
		i = p
	}
	q[i] = s
	return q
}

func popWalk(q []walkState) (walkState, []walkState) {
	root, last := q[0], q[len(q)-1]
	q = q[:len(q)-1]
	if len(q) != 0 {
		i := 0
		for 2*i+1 < len(q) {
			child := 2*i + 1
			if child+1 < len(q) && q[child+1].distance < q[child].distance {
				child++
			}
			if last.distance <= q[child].distance {
				break
			}
			q[i] = q[child]
			i = child
		}
		q[i] = last
	}
	return root, q
}
