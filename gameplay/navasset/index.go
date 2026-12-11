package navasset

import (
	"context"
	"math"
	"sort"
)

// A static bounding-volume hierarchy over XYZ, not a raster or XZ edge welding.
// It can prune distant floors as well as distant ground footprints. Each polygon
// has one leaf entry regardless of its extent or proximity to the origin.
type bvhNode struct {
	box                     bounds
	left, right, begin, end int
}

func axis(v Vec3, k int) float64 {
	if k == 0 {
		return v.X
	}
	if k == 1 {
		return v.Y
	}
	return v.Z
}
func (m *Mesh) buildIndex() {
	m.order = make([]int, len(m.polys))
	for i := range m.order {
		m.order[i] = i
	}
	m.partition(0, len(m.order))
}
func (m *Mesh) partition(l, r int) int {
	order := m.order[l:r]
	p := &m.polys[order[0]]
	bb := p.box
	centers := bounds{p.center, p.center}
	for _, idx := range order[1:] {
		p := &m.polys[idx]
		bb.add(p.box.lo)
		bb.add(p.box.hi)
		centers.add(p.center)
	}
	i := len(m.tree)
	m.tree = append(m.tree, bvhNode{box: bb, begin: l, end: r})
	if r-l <= 8 {
		return i
	}
	k := 0
	for a := 1; a < 3; a++ {
		if axis(centers.hi, a)-axis(centers.lo, a) > axis(centers.hi, k)-axis(centers.lo, k) {
			k = a
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := &m.polys[order[i]], &m.polys[order[j]]
		x, y := axis(a.center, k), axis(b.center, k)
		if x == y {
			return a.id < b.id
		}
		return x < y
	})
	mid := l + (r-l)/2
	left := m.partition(l, mid)
	right := m.partition(mid, r)
	m.tree[i].left = left
	m.tree[i].right = right
	return i
}

type hit struct {
	i int
	q Vec3
}

func (m *Mesh) locate(q Vec3, tol float64) ([]hit, error) {
	return m.locateContext(context.Background(), q, tol)
}
func (m *Mesh) locateContext(ctx context.Context, q Vec3, tol float64) ([]hit, error) {
	hits, err := m.locateInto(ctx, q, tol, nil)
	if err == nil {
		sort.Slice(hits, func(i, j int) bool { return m.polys[hits[i].i].id < m.polys[hits[j].i].id })
	}
	return hits, err
}

// Walk queries reuse small stack buffers and do not require sorted results.
func (m *Mesh) locateInto(ctx context.Context, q Vec3, tol float64, hits []hit) ([]hit, error) {
	best := math.Inf(1)
	if len(m.tree) > 0 {
		var buf [64]int
		stack := append(buf[:0], 0)
		for visits := 0; len(stack) > 0; visits++ {
			if visits&63 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			i := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			node := &m.tree[i]
			band := min(tol, best)
			if !node.box.hits(q, band) {
				continue
			}
			if node.left != 0 {
				stack = append(stack, node.right, node.left)
				continue
			}
			for _, i := range m.order[node.begin:node.end] {
				p := &m.polys[i]
				if !p.box.hits(q, band) {
					continue
				}
				v, ok := p.project(q)
				d := math.Abs(q.Y - v.Y)
				if !ok || d > tol+heightEps || d > best+heightEps {
					continue
				}
				if d < best-heightEps {
					hits = hits[:0]
				}
				best = min(best, d)
				hits = append(hits, hit{i, v})
			}
		}
	}
	if len(hits) == 0 {
		return nil, ErrOutsideMesh
	}
	out := hits[:0]
	var lo, hi float64
	for _, h := range hits {
		if math.Abs(q.Y-h.q.Y) > best+heightEps {
			continue
		}
		if len(out) == 0 {
			lo, hi = h.q.Y, h.q.Y
		}
		lo = min(lo, h.q.Y)
		hi = max(hi, h.q.Y)
		out = append(out, h)
	}
	if hi-lo > heightEps {
		return nil, ErrAmbiguous
	}
	return out, nil
}
