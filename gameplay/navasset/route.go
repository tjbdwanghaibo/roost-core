package navasset

import (
	"container/heap"
	"context"
	"fmt"
	"math"
)

type item struct {
	i, id int
	g, f  float64
}
type frontier []item

func (h frontier) Len() int { return len(h) }
func (h frontier) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.f == b.f {
		return a.id < b.id
	}
	return a.f < b.f
}
func (h frontier) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *frontier) Push(x any)   { *h = append(*h, x.(item)) }
func (h *frontier) Pop() any     { n := len(*h) - 1; x := (*h)[n]; *h = (*h)[:n]; return x }

type record struct {
	cost       float64
	prev, edge int
}

// Route projects at the input XZ (never horizontally across a wall), rejects
// ambiguous height, then searches directed native links using area costs. It
// returns explicit crossings and surface-following midpoint waypoints, not a
// shortest Euclidean path. Query scratch is private and sparse.
func (m *Mesh) Route(start, goal Vec3, verticalTolerance float64) (RouteResult, error) {
	return m.RouteContext(context.Background(), start, goal, verticalTolerance)
}

// RouteContext allows a worker pool to cancel projection, search and reconstruction on a pinned immutable map.
func (m *Mesh) RouteContext(ctx context.Context, start, goal Vec3, verticalTolerance float64) (RouteResult, error) {
	var empty RouteResult
	if ctx == nil {
		return empty, ErrInvalidQuery
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if m == nil || !validVec(start) || !validVec(goal) || math.IsNaN(verticalTolerance) || math.IsInf(verticalTolerance, 0) || verticalTolerance < 0 {
		return empty, ErrInvalidQuery
	}
	s, err := m.locateContext(ctx, start, verticalTolerance)
	if err != nil {
		return empty, fmt.Errorf("start: %w", err)
	}
	g, err := m.locateContext(ctx, goal, verticalTolerance)
	if err != nil {
		return empty, fmt.Errorf("goal: %w", err)
	}
	ends := make(map[int]Vec3, len(g))
	goalIslands := make(map[int]bool, len(g))
	for _, h := range g {
		goalIslands[m.polys[h.i].island] = true
		ends[h.i] = h.q
	}
	starts := make(map[int]Vec3, len(s))
	seen := make(map[int]record)
	open := frontier{}
	for _, h := range s {
		p := &m.polys[h.i]
		if e, ok := ends[h.i]; ok {
			return RouteResult{Corridor: []int{p.id}, Portals: []Portal{}, Waypoints: p.walk([]Vec3{h.q}, h.q, e)}, nil
		}
		if !goalIslands[p.island] {
			continue
		}
		starts[h.i] = h.q
		c := dist(h.q, p.center) * p.cost
		seen[h.i] = record{c, -1, -1}
		heap.Push(&open, item{h.i, p.id, c, c + dxz(p.center, goal)*m.minCost})
	}
	// The horizontal Euclidean distance times the cheapest cost is an admissible
	// lower bound on this weighted 3D center–portal–center graph (virtual endpoints).
	winner := -1
	best := math.Inf(1)
	for pops := 0; len(open) > 0; pops++ {
		if pops&63 == 0 {
			if err := ctx.Err(); err != nil {
				return empty, err
			}
		}
		top := heap.Pop(&open).(item)
		if top.f > best {
			break
		}
		if top.g != seen[top.i].cost {
			continue
		}
		p := &m.polys[top.i]
		if e, ok := ends[top.i]; ok {
			c := top.g + dist(p.center, e)*p.cost
			if c < best || c == best && (winner < 0 || p.id < m.polys[winner].id) {
				best = c
				winner = top.i
			}
		}
		for j := range p.out {
			if j > 0 && j&255 == 0 {
				if err := ctx.Err(); err != nil {
					return empty, err
				}
			}
			e := &p.out[j]
			next := &m.polys[e.to]
			g2 := top.g + e.weight
			if old, ok := seen[e.to]; ok && g2 >= old.cost {
				continue
			}
			f := g2 + dxz(next.center, goal)*m.minCost
			if f > best {
				continue
			}
			seen[e.to] = record{g2, top.i, j}
			heap.Push(&open, item{e.to, next.id, g2, f})
		}
	}
	if winner < 0 {
		return empty, ErrNoPath
	}
	var path []int
	for at := winner; at >= 0; at = seen[at].prev {
		if len(path)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return empty, err
			}
		}
		path = append(path, at)
	}
	n := len(path)
	result := RouteResult{Corridor: make([]int, 0, n), Portals: make([]Portal, 0, n-1)}
	pos := starts[path[n-1]]
	result.Waypoints = []Vec3{pos}
	for j := n - 1; j >= 0; j-- {
		if j&63 == 0 {
			if err := ctx.Err(); err != nil {
				return empty, err
			}
		}
		idx := path[j]
		p := &m.polys[idx]
		result.Corridor = append(result.Corridor, p.id)
		if j == 0 {
			result.Waypoints = p.walk(result.Waypoints, pos, ends[idx])
			break
		}
		e := &p.out[seen[path[j-1]].edge]
		result.Portals = append(result.Portals, e.portal)
		result.Waypoints = p.walk(result.Waypoints, pos, e.exit)
		result.Waypoints = appendPoint(result.Waypoints, e.enter)
		pos = e.enter
	}
	return result, nil
}
