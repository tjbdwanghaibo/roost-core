package navasset

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

const (
	edgeSlack    = 0.002 // XZ, m; only for matching *exported* native portals
	portalYSlack = 0.02
	maxStep      = 0.60
	minFeature   = 0.00001
	pointEps     = 1e-9 // numerical containment only, not horizontal snapping
	heightEps    = 1e-7
)

func lerp(a, b Vec3, t float64) Vec3 {
	return Vec3{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t, a.Z + (b.Z-a.Z)*t}
}
func dist(a, b Vec3) float64           { x, y, z := a.X-b.X, a.Y-b.Y, a.Z-b.Z; return math.Sqrt(x*x + y*y + z*z) }
func dxz(a, b Vec3) float64            { return math.Hypot(a.X-b.X, a.Z-b.Z) }
func cross(x, z, u, v float64) float64 { return x*v - z*u }
func side(a, b, q Vec3) float64        { return cross(b.X-a.X, b.Z-a.Z, q.X-a.X, q.Z-a.Z) }

type bounds struct{ lo, hi Vec3 }

func (b *bounds) add(q Vec3) {
	b.lo = Vec3{min(b.lo.X, q.X), min(b.lo.Y, q.Y), min(b.lo.Z, q.Z)}
	b.hi = Vec3{max(b.hi.X, q.X), max(b.hi.Y, q.Y), max(b.hi.Z, q.Z)}
}
func (b bounds) hits(q Vec3, t float64) bool {
	return q.X >= b.lo.X-pointEps && q.X <= b.hi.X+pointEps && q.Z >= b.lo.Z-pointEps && q.Z <= b.hi.Z+pointEps && q.Y >= b.lo.Y-t-heightEps && q.Y <= b.hi.Y+t+heightEps
}

func (p *polygon) prepare() error {
	n := len(p.v)
	if n < 3 {
		return errors.New("at least three vertices required")
	}
	p.box = bounds{p.v[0], p.v[0]}
	var area float64
	for i, v := range p.v {
		p.box.add(v)
		p.center.X += v.X
		p.center.Y += v.Y
		p.center.Z += v.Z
		area += side(p.v[0], v, p.v[(i+1)%n])
		for j := 0; j < i; j++ {
			if dxz(v, p.v[j]) <= minFeature {
				return errors.New("coincident XZ vertices")
			}
		}
	}
	p.center.X /= float64(n)
	p.center.Y /= float64(n)
	p.center.Z /= float64(n)
	p.ccw = math.Copysign(1, area)
	// 检查每条边对所有顶点的支撑半平面；只比较相邻转角会漏掉五角星等自交边序。
	for i, a := range p.v {
		b := p.v[(i+1)%n]
		scale := p.ccw / dxz(a, b)
		if side(a, b, p.center)*scale <= minFeature {
			return errors.New("degenerate projection or non-convex winding")
		}
		for _, v := range p.v {
			if side(a, b, v)*scale < -pointEps {
				return errors.New("not an ordered convex XZ polygon")
			}
		}
	}
	p.planar = true
	for _, v := range p.v {
		if math.Abs(triHeight(p.center, p.v[0], p.v[1], v)-v.Y) > 1e-8 {
			p.planar = false
			break
		}
	}
	return nil
}

// Barycentric height at fixed XZ; prepare guarantees nonzero projected fan triangles.
func triHeight(o, a, b, q Vec3) float64 {
	d := side(o, a, b)
	u := cross(q.X-o.X, q.Z-o.Z, b.X-o.X, b.Z-o.Z) / d
	v := side(o, a, q) / d
	return o.Y + u*(a.Y-o.Y) + v*(b.Y-o.Y)
}
func (p *polygon) project(q Vec3) (Vec3, bool) {
	for i, a := range p.v {
		b := p.v[(i+1)%len(p.v)]
		if p.ccw*side(a, b, q) < -pointEps*dxz(a, b) {
			return Vec3{}, false
		}
	}
	q.Y = p.heightAt(q)
	return q, true
}

func (p *polygon) heightAt(q Vec3) float64 {
	// Ordered sectors partition the interior. Pick the most interior sector in
	// barycentric coordinates; this also handles roundoff on a spoke or at the hub.
	best := math.Inf(-1)
	which := 0
	for i, a := range p.v {
		b := p.v[(i+1)%len(p.v)]
		d := side(p.center, a, b)
		score := min(side(p.center, a, q)/d, side(p.center, q, b)/d)
		if score > best {
			best = score
			which = i
		}
	}
	return triHeight(p.center, p.v[which], p.v[(which+1)%len(p.v)], q)
}

type edgeMatch struct{ a, b, l, r Vec3 }

func nearestXZ(a, b, q Vec3) Vec3 {
	x, z := b.X-a.X, b.Z-a.Z
	t := ((q.X-a.X)*x + (q.Z-a.Z)*z) / (x*x + z*z)
	return lerp(a, b, max(0, min(1, t)))
}
func (p *polygon) match(l, r Vec3) (edgeMatch, error) {
	var hit edgeMatch
	found := false
	for i, a := range p.v {
		b := p.v[(i+1)%len(p.v)]
		pl, pr := nearestXZ(a, b, l), nearestXZ(a, b, r)
		if dxz(pl, l) > edgeSlack || dxz(pr, r) > edgeSlack {
			continue
		}
		if found {
			return hit, errors.New("ambiguous boundary edge")
		}
		hit = edgeMatch{a, b, pl, pr}
		found = true
	}
	if !found {
		return hit, fmt.Errorf("portal is not contained in a single boundary edge of polygon %d", p.id)
	}
	return hit, nil
}
func join(a, b *polygon, q Portal) (link, error) {
	var e link
	if dxz(q.Left, q.Right) <= 2*edgeSlack {
		return e, errors.New("portal width <= 4 mm")
	}
	s, err := a.match(q.Left, q.Right)
	if err != nil {
		return e, err
	}
	t, err := b.match(q.Left, q.Right)
	if err != nil {
		return e, err
	}
	// Interior normals must oppose; stacked or overlapping polygons sharing the
	// same side of an edge do not constitute a ground crossing.
	dot := ((s.b.X-s.a.X)*(t.b.X-t.a.X) + (s.b.Z-s.a.Z)*(t.b.Z-t.a.Z)) * a.ccw * b.ccw / (dxz(s.a, s.b) * dxz(t.a, t.b))
	if dot > -0.999 {
		return e, errors.New("edge interiors do not face opposite sides of the portal")
	}
	for _, v := range [][3]Vec3{{q.Left, s.l, t.l}, {q.Right, s.r, t.r}} {
		y, u, w := v[0].Y, v[1].Y, v[2].Y
		if math.Abs(u-w) > maxStep+heightEps || y < min(u, w)-portalYSlack || y > max(u, w)+portalYSlack {
			return e, errors.New("portal height inconsistent with its two edges or step exceeds 0.60 m")
		}
	}
	e.portal = q
	e.clipWalk = dxz(q.Left, s.l) > pointEps || dxz(q.Right, s.r) > pointEps ||
		dxz(q.Left, t.l) > pointEps || dxz(q.Right, t.r) > pointEps ||
		dxz(s.l, t.l) > pointEps || dxz(s.r, t.r) > pointEps
	e.exit = lerp(s.l, s.r, .5)
	e.enter = lerp(t.l, t.r, .5)
	e.weight = dist(a.center, e.exit)*a.cost + dist(e.exit, e.enter)*(a.cost+b.cost)*.5 + dist(e.enter, b.center)*b.cost
	return e, nil
}

func appendPoint(dst []Vec3, q Vec3) []Vec3 {
	if len(dst) > 0 && dst[len(dst)-1] == q {
		return dst
	}
	return append(dst, q)
}

// Trace a chord in XZ over the polygon's explicit surface interpolation. A single
// 3D chord can leave a twisted polygon; split it at fan spokes in that case.
func (p *polygon) walk(dst []Vec3, a, b Vec3) []Vec3 {
	if !p.planar && dxz(a, b) > 0 {
		rx, rz := b.X-a.X, b.Z-a.Z
		var cuts [maxPerPoly]float64
		ts := cuts[:0]
		for _, v := range p.v {
			sx, sz := v.X-p.center.X, v.Z-p.center.Z
			cx, cz := p.center.X-a.X, p.center.Z-a.Z
			den := cross(rx, rz, sx, sz)
			if den == 0 {
				continue
			}
			t := cross(cx, cz, sx, sz) / den
			u := cross(cx, cz, rx, rz) / den
			if t > 0 && t < 1 && u >= -1e-12 && u <= 1+1e-12 {
				ts = append(ts, t)
			}
		}
		sort.Float64s(ts)
		var last float64
		for _, t := range ts {
			if t == last {
				continue
			}
			last = t
			q := lerp(a, b, t)
			q.Y = p.heightAt(q)
			dst = appendPoint(dst, q)
		}
	}
	return appendPoint(dst, b)
}
