package fpsarena

import (
	"math"
	"slices"
)

// S01 is a flat apron, with a separate walkable deck above it. No terrain
// vertex is a nav vertex. Road samples are only candidates: every connection,
// including the two off-network endpoint connectors, needs a free body sweep.
var yardBounds = navRect{-42, yardZ - 26, 42, yardZ + 20}

const (
	yardRoadStep  = 2.7
	yardLinkRange = 5.0
	yardJoinRange = 9.0
)

type yardVertex struct {
	pos   Vec3
	links []yardLink
}
type yardLink struct {
	to, edge int
	metres   float64
}
type yardEdge struct{ a, b int }
type yardGraph struct {
	nodes []yardVertex
	edges []yardEdge
	// Expanded rectangles in body-centre configuration space, one list per
	// elevation. A lintel or deck slab above the head cannot block the lower lane.
	static [2][]navRect
}

func yardLayer(y float64) int {
	switch y {
	case 0:
		return 0
	case yardDeck:
		return 1
	default:
		return -1
	}
}

func yardDist(a, b Vec3) float64 { return math.Hypot(a.X-b.X, a.Z-b.Z) }

func yardExpanded(b box) navRect {
	const skin = 1e-6
	return navRect{b.lo.X - navBody.hi.X - skin, b.lo.Z - navBody.hi.Z - skin, b.hi.X - navBody.lo.X + skin, b.hi.Z - navBody.lo.Z + skin}
}

func yardAddObstacle(layers *[2][]navRect, b box) {
	r := yardExpanded(b)
	if r.x1 < yardBounds.x0 || r.z1 < yardBounds.z0 || r.x0 > yardBounds.x1 || r.z0 > yardBounds.z1 {
		return
	}
	for layer, feet := range [...]float64{0, yardDeck} {
		if feet+navBody.hi.Y > b.lo.Y && feet+navBody.lo.Y < b.hi.Y {
			layers[layer] = append(layers[layer], r)
		}
	}
}

func yardClear(obs []navRect, a, b Vec3) bool {
	for _, r := range obs {
		if r.cuts(a, b) {
			return false
		}
	}
	return true
}

func (g *yardGraph) clear(a, b Vec3) bool {
	l := yardLayer(a.Y)
	return l >= 0 && b.Y == a.Y && yardBounds.contains(a) && yardBounds.contains(b) && yardClear(g.static[l], a, b)
}

func buildYardGraph(s *scene) *yardGraph {
	g := &yardGraph{}
	var tops []navRect
	xs, zs := []float64{yardBounds.x0, yardBounds.x1}, []float64{yardBounds.z0, yardBounds.z1}
	for _, it := range s.items {
		if !it.solid {
			continue
		}
		b := it.bounds
		yardAddObstacle(&g.static, b)
		if b.hi.Y != yardDeck || b.hi.X <= yardBounds.x0 || b.lo.X >= yardBounds.x1 || b.hi.Z <= yardBounds.z0 || b.lo.Z >= yardBounds.z1 {
			continue
		}
		r := navRect{max(b.lo.X, yardBounds.x0), max(b.lo.Z, yardBounds.z0), min(b.hi.X, yardBounds.x1), min(b.hi.Z, yardBounds.z1)}
		tops = append(tops, r)
		xs = append(xs, r.x0, r.x1)
		zs = append(zs, r.z0, r.z1)
	}
	// Subtract the exact union of upper slab top faces, BEFORE inflating its
	// complement by the foot width. Shrinking each slab separately would make
	// artificial gaps along real seams. No ray sampling that can step over air.
	slices.Sort(xs)
	xs = slices.Compact(xs)
	slices.Sort(zs)
	zs = slices.Compact(zs)
	for xi := 1; xi < len(xs); xi++ {
		for zi := 1; zi < len(zs); zi++ {
			a, b := Vec3{X: xs[xi-1], Z: zs[zi-1]}, Vec3{X: xs[xi], Z: zs[zi]}
			mid := mul(add(a, b), .5)
			covered := false
			for _, r := range tops {
				if r.contains(mid) {
					covered = true
					break
				}
			}
			if !covered {
				g.static[1] = append(g.static[1], yardExpanded(box{a, b}))
			}
		}
	}
	// Ground support is used only on terrain triangles known to be flat at
	// y=0 across this apron; non-flat cells are excluded, not used as nav cells.
	for z := 0; z < terrainN; z++ {
		for x := 0; x < terrainN; x++ {
			if s.elevations[z][x] == 0 && s.elevations[z+1][x] == 0 && s.elevations[z][x+1] == 0 && s.elevations[z+1][x+1] == 0 {
				continue
			}
			a := Vec3{X: float64(x)*cellMetres - mapHalf, Z: float64(z)*cellMetres - mapHalf}
			b := add(a, Vec3{X: cellMetres, Z: cellMetres})
			r := yardExpanded(box{a, b})
			if r.x1 >= yardBounds.x0 && r.x0 <= yardBounds.x1 && r.z1 >= yardBounds.z0 && r.z0 <= yardBounds.z1 {
				g.static[0] = append(g.static[0], r)
			}
		}
	}
	seen := map[Vec3]bool{}
	for _, route := range yardLoops {
		for i, a := range route.nodes {
			b := route.nodes[(i+1)%len(route.nodes)]
			n := int(math.Ceil(yardDist(a, b) / yardRoadStep))
			for k := 0; k < n; k++ {
				p := add(a, mul(sub(b, a), float64(k)/float64(n)))
				if !seen[p] && g.clear(p, p) {
					seen[p] = true
					g.nodes = append(g.nodes, yardVertex{pos: p})
				}
			}
		}
	}
	// The new loading-lane door is between a stack and the gallery wall,
	// off the original loop. Sample the lane and its side exit as well. These
	// points are just candidates; open/closed is never inferred from their IDs.
	p := DynamicDoorClosed()
	p.Y = 0
	for _, offset := range [][2]float64{{0, -3.5}, {0, -1.6}, {0, 1.2}, {0, 3.9}, {0, 5.1}, {3.8, 4.4}, {3.8, -2.2}} {
		q := add(p, Vec3{X: offset[0], Z: offset[1]})
		if !seen[q] && g.clear(q, q) {
			seen[q] = true
			g.nodes = append(g.nodes, yardVertex{pos: q})
		}
	}
	// Neighbourhood is geometric rather than same-route/index based. Both
	// directions cost their physical length; opposite lanes and intersecting
	// polylines join only if a standing body can really move between them.
	for i := range g.nodes {
		for j := 0; j < i; j++ {
			a, b := g.nodes[i].pos, g.nodes[j].pos
			d := yardDist(a, b)
			if a.Y != b.Y || d > yardLinkRange || !g.clear(a, b) {
				continue
			}
			e := len(g.edges)
			g.edges = append(g.edges, yardEdge{i, j})
			g.nodes[i].links = append(g.nodes[i].links, yardLink{j, e, d})
			g.nodes[j].links = append(g.nodes[j].links, yardLink{i, e, d})
		}
	}
	return g
}
