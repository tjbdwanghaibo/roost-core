package fpsarena

import "math"

const (
	terrainN   = 32
	cellMetres = 64.0
	mapHalf    = terrainN * cellMetres / 2
)

// Centres are in a 2048 m square; each active spread party has its own room, >100 m from other parties.
var sites = [...]Vec3{{}, {X: -768, Z: -704}, {X: 704, Z: 704}, {X: -704, Z: 640}, {X: 768, Z: -768}, {Z: -640}, {Z: 704}, {X: 704}}

func buildScene() *scene {
	s := new(scene)
	for z := 0; z <= terrainN; z++ {
		for x := 0; x <= terrainN; x++ {
			wx, wz := float64(x)*cellMetres-mapHalf, float64(z)*cellMetres-mapHalf
			h := 9*math.Sin(wx/190) + 7*math.Cos(wz/153) + 4*math.Sin((wx+wz)/97)
			for _, c := range sites {
				if math.Abs(c.X-wx) <= 128 && math.Abs(c.Z-wz) <= 128 {
					h = 0
					break
				}
			}
			s.elevations[z][x] = h
		}
	}
	vertex := func(x, z int) Vec3 {
		return Vec3{float64(x)*cellMetres - mapHalf, s.elevations[z][x], float64(z)*cellMetres - mapHalf}
	}
	for z := 0; z < terrainN; z++ {
		for x := 0; x < terrainN; x++ {
			a, b, c, d := vertex(x, z), vertex(x+1, z), vertex(x+1, z+1), vertex(x, z+1)
			s.addTerrain(triangle{a, b, c})
			s.addTerrain(triangle{a, c, d})
		}
	}
	for _, c := range sites {
		s.room(c)
	}
	s.build(0, len(s.items))
	return s
}

// Piecewise-linear floor with the same diagonal as the two queried triangles per cell.
func (s *scene) ground(x, z float64) float64 {
	if s.imported {
		return math.Inf(-1)
	} // only exported solid faces can support an imported actor
	fx, fz := (x+mapHalf)/cellMetres, (z+mapHalf)/cellMetres
	ix, iz := min(terrainN-1, max(0, int(fx))), min(terrainN-1, max(0, int(fz)))
	u, v := fx-float64(ix), fz-float64(iz)
	a, b, c, d := s.elevations[iz][ix], s.elevations[iz][ix+1], s.elevations[iz+1][ix+1], s.elevations[iz+1][ix]
	if u >= v {
		return (1-u)*a + (u-v)*b + v*c
	}
	return (1-v)*a + u*c + (v-u)*d
}

// A real cut-out, not a single wall proxy. The front wall at z=-8 has a sill,
// lintel, jambs and centre mullion. One light is glazed; the adjacent light is empty.
func (s *scene) room(c Vec3) {
	block := func(x0, y0, z0, x1, y1, z1 float64) {
		s.addBox(box{add(c, Vec3{x0, y0, z0}), add(c, Vec3{x1, y1, z1})})
	}
	front := func(x0, x1, y0, y1 float64) { block(x0, y0, -8.12, x1, y1, -7.88) }
	front(-10, -4, 0, 3.4)
	front(0, 10, 0, 3.4)
	front(-4, 0, 0, 0.9)
	front(-4, 0, 2.5, 3.4)
	front(-4, -3.94, 0.9, 2.5)
	front(-2.06, -1.94, 0.9, 2.5)
	front(-0.06, 0, 0.9, 2.5)
	block(-10, 0, -8.12, -9.76, 3.4, 8.12)
	block(9.76, 0, -8.12, 10, 3.4, 8.12)
	block(-10, 0, 7.88, 2, 3.4, 8.12)
	block(4, 0, 7.88, 10, 3.4, 8.12)
	block(2, 2.8, 7.88, 4, 3.4, 8.12)
	block(-10, 3.4, -8.12, 10, 3.6, 8.12)
}

const propBase = 1001

func roomProps(i int) []Entity {
	c := sites[i]
	base := uint64(propBase + i*3)
	return []Entity{{ID: base, Kind: Door, Pos: add(c, Vec3{3, 1.4, 8})}, {ID: base + 1, Kind: Glass, Pos: add(c, Vec3{-3, 1.7, -8}), HP: 1}, {ID: base + 2, Kind: Crate, Pos: add(c, Vec3{7, 0.75, 4})}}
}

// For N>=8, balanced spread parties of 8..16. Indoor four + nearby outdoor pairs
// around ±30..41 m create real warm (20..90 m) sight recipients, not missing seats.
func spreadSpawn(group, local int) Vec3 {
	var p Vec3
	if local < 4 {
		p = Vec3{X: -2 + float64(local%2)*2, Z: float64(local/2) * 2}
	} else {
		j := local - 4
		side := 1.0
		if (j/2)%2 != 0 {
			side = -1
		}
		p = Vec3{X: side * (29 + float64(j/4)*5), Z: float64(j%2)*2 - float64(j/4)*3}
	}
	return add(sites[group], p)
}
func hotSpawn(i, n int) Vec3 {
	cols := int(math.Ceil(math.Sqrt(float64(n))))
	rows := (n + cols - 1) / cols
	return Vec3{X: (float64(i%cols) - float64(cols-1)/2), Z: (float64(i/cols) - float64(rows-1)/2)}
}
