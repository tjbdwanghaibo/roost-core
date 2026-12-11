package fpsarena

import (
	"math"
	"sort"
)

// All query distances are fractions of a finite segment. Static surfaces win ties.
const queryEpsilon = 1e-10

type box struct{ lo, hi Vec3 }
type triangle struct{ a, b, c Vec3 }
type hit struct {
	ok   bool
	t    float64
	id   uint64
	kind Kind
}

func add(a, b Vec3) Vec3         { return Vec3{a.X + b.X, a.Y + b.Y, a.Z + b.Z} }
func sub(a, b Vec3) Vec3         { return Vec3{a.X - b.X, a.Y - b.Y, a.Z - b.Z} }
func mul(v Vec3, s float64) Vec3 { return Vec3{v.X * s, v.Y * s, v.Z * s} }
func dot(a, b Vec3) float64      { return a.X*b.X + a.Y*b.Y + a.Z*b.Z }
func cross(a, b Vec3) Vec3       { return Vec3{a.Y*b.Z - a.Z*b.Y, a.Z*b.X - a.X*b.Z, a.X*b.Y - a.Y*b.X} }
func around(p, h Vec3) box       { return box{sub(p, h), add(p, h)} }
func (b box) merge(c box) box {
	return box{Vec3{min(b.lo.X, c.lo.X), min(b.lo.Y, c.lo.Y), min(b.lo.Z, c.lo.Z)}, Vec3{max(b.hi.X, c.hi.X), max(b.hi.Y, c.hi.Y), max(b.hi.Z, c.hi.Z)}}
}
func (b box) overlaps(c box) bool {
	return b.lo.X < c.hi.X && b.hi.X > c.lo.X && b.lo.Y < c.hi.Y && b.hi.Y > c.lo.Y && b.lo.Z < c.hi.Z && b.hi.Z > c.lo.Z
}
func clip(lo, hi, o, d float64, near, far *float64) bool {
	if d == 0 {
		return lo <= o && o <= hi
	}
	a, b := (lo-o)/d, (hi-o)/d
	if a > b {
		a, b = b, a
	}
	*near = max(*near, a)
	*far = min(*far, b)
	return *near <= *far
}
func (b box) entry(o, d Vec3, limit float64) (float64, bool) {
	near, far := 0.0, limit
	ok := clip(b.lo.X, b.hi.X, o.X, d.X, &near, &far) && clip(b.lo.Y, b.hi.Y, o.Y, d.Y, &near, &far) && clip(b.lo.Z, b.hi.Z, o.Z, d.Z, &near, &far)
	return near, ok
}
func (tri triangle) entry(o, d Vec3, limit float64) (float64, bool) {
	e1, e2 := sub(tri.b, tri.a), sub(tri.c, tri.a)
	p := cross(d, e2)
	det := dot(e1, p)
	if math.Abs(det) < queryEpsilon {
		return 0, false
	}
	s := sub(o, tri.a)
	u := dot(s, p) / det
	if u < -queryEpsilon || u > 1+queryEpsilon {
		return 0, false
	}
	q := cross(s, e1)
	v := dot(d, q) / det
	if v < -queryEpsilon || u+v > 1+queryEpsilon {
		return 0, false
	}
	t := dot(e2, q) / det
	return t, t >= 0 && t <= limit
}

// A mesh obstacle and its cheaper compound-box alternative occupy the same volume.
// Terrain is not a bounding box: both modes query its actual terrain triangles.
type surface struct {
	bounds       box
	start, count int
	solid        bool
}
type node struct {
	bounds                  box
	left, right, begin, end int
}
type scene struct {
	items        []surface
	faces        []triangle
	tree         []node
	elevations   [terrainN + 1][terrainN + 1]float64
	imported     bool // exported solids, never the legacy terrain heightfield
	importedGate *box // exact immutable geometry; closed/open comes from the queried entity view
}

func (s *scene) addBox(b box) {
	a, c := b.lo, b.hi
	v := [8]Vec3{{a.X, a.Y, a.Z}, {c.X, a.Y, a.Z}, {c.X, c.Y, a.Z}, {a.X, c.Y, a.Z}, {a.X, a.Y, c.Z}, {c.X, a.Y, c.Z}, {c.X, c.Y, c.Z}, {a.X, c.Y, c.Z}}
	start := len(s.faces)
	for _, q := range [6][4]int{{0, 1, 2, 3}, {4, 5, 6, 7}, {0, 1, 5, 4}, {3, 2, 6, 7}, {0, 3, 7, 4}, {1, 2, 6, 5}} {
		s.faces = append(s.faces, triangle{v[q[0]], v[q[1]], v[q[2]]}, triangle{v[q[0]], v[q[2]], v[q[3]]})
	}
	s.items = append(s.items, surface{b, start, 12, true})
}
func (s *scene) addTerrain(t triangle) {
	b := box{t.a, t.a}.merge(box{t.b, t.b}).merge(box{t.c, t.c})
	s.items = append(s.items, surface{b, len(s.faces), 1, false})
	s.faces = append(s.faces, t)
}

// Median-split spatial hierarchy, built once. Leaves hold <= 6 submeshes; no global triangle scan per ray.
func (s *scene) build(begin, end int) int {
	b := s.items[begin].bounds
	for _, it := range s.items[begin+1 : end] {
		b = b.merge(it.bounds)
	}
	n := len(s.tree)
	s.tree = append(s.tree, node{bounds: b, begin: begin, end: end})
	if end-begin <= 6 {
		return n
	}
	xs := s.items[begin:end]
	wideX := (b.hi.X - b.lo.X) > (b.hi.Z - b.lo.Z)
	sort.Slice(xs, func(i, j int) bool {
		a, c := xs[i].bounds, xs[j].bounds
		if wideX {
			return a.lo.X+a.hi.X < c.lo.X+c.hi.X
		}
		return a.lo.Z+a.hi.Z < c.lo.Z+c.hi.Z
	})
	mid := begin + (end-begin)/2
	l := s.build(begin, mid)
	r := s.build(mid, end)
	s.tree[n].left = l
	s.tree[n].right = r
	return n
}
func (s *scene) walkBlocked(n int, body box) bool {
	k := s.tree[n]
	if !k.bounds.overlaps(body) {
		return false
	}
	if k.left != 0 {
		return s.walkBlocked(k.left, body) || s.walkBlocked(k.right, body)
	}
	for _, p := range s.items[k.begin:k.end] {
		if p.solid && p.bounds.overlaps(body) {
			return true
		}
	}
	return false
}
func (s *scene) cast(n int, o, d Vec3, mesh bool, best *hit) {
	k := s.tree[n]
	if _, ok := k.bounds.entry(o, d, best.t); !ok {
		return
	}
	if k.left != 0 {
		s.cast(k.left, o, d, mesh, best)
		s.cast(k.right, o, d, mesh, best)
		return
	}
	for _, it := range s.items[k.begin:k.end] {
		u, ok := it.bounds.entry(o, d, best.t)
		if !ok {
			continue
		}
		if it.solid && (!mesh || u == 0) {
			*best = hit{ok: true, t: u}
			continue
		}
		for _, f := range s.faces[it.start : it.start+it.count] {
			if t, ok := f.entry(o, d, best.t); ok {
				*best = hit{ok: true, t: t}
			}
		}
	}
}

func shape(e Entity) (box, bool) {
	switch e.Kind {
	case Player:
		return around(add(e.Pos, Vec3{Y: 0.9}), Vec3{0.32, 0.9, 0.32}), e.HP > 0
	case Crate:
		if e.Flags&DynamicWallFlag != 0 {
			return around(e.Pos, DynamicWallHalfSize()), e.HP > 0
		}
		return around(e.Pos, Vec3{0.8, 0.75, 0.8}), true
	case Glass:
		return around(e.Pos, Vec3{0.94, 0.8, 0.025}), e.HP > 0
	case Door:
		return around(e.Pos, DynamicDoorHalfSize(e.Flags&1 != 0)), true
	}
	return box{}, false
}

// Imported doors are removed, not swung. Looking up the immutable box by ID
// keeps its real extents for current and historical views without a wire change.
func (s *scene) shape(e Entity) (box, bool) {
	if s.imported {
		if s.importedGate != nil && e.Kind == Door && e.ID == ImportedGateID {
			return *s.importedGate, e.Flags&1 == 0
		}
		if e.Kind == Player {
			// The foot is an authored contact coordinate, not (y+.9)-.9.
			return box{add(e.Pos, Vec3{X: -.32, Z: -.32}), add(e.Pos, Vec3{.32, bodyHeight, .32})}, e.HP > 0
		}
	}
	return shape(e)
}

// Complete authority view, never an AOI subscription. Actors and doors/windows all come from the same slice/tick.
func (s *scene) trace(o, d Vec3, entities []Entity, ignore uint64, mesh bool) hit {
	best := hit{t: 1}
	s.cast(0, o, d, mesh, &best)
	for _, e := range entities {
		if e.ID == ignore {
			continue
		}
		b, ok := s.shape(e)
		if !ok {
			continue
		}
		t, ok := b.entry(o, d, best.t)
		if ok && (!best.ok || t < best.t-queryEpsilon) {
			best = hit{true, t, e.ID, e.Kind}
		}
	}
	return best
}
