package navasset

import "sort"

// AtlasSurface is drawing geometry in world metres, Y up. Faces retain native
// perimeter order and every vertex height. Edges are the blocked portions of
// directed source boundaries (an incoming link never opens the reverse side).
// Slices belong to the caller; no index or mesh data is exposed for mutation.
type AtlasSurface struct {
	Faces [][]float64  `json:"faces"`
	Edges [][6]float64 `json:"edges"`
}

type atlasWindow struct{ lo, hi float64 } // metres along the source edge in XZ

// Atlas extracts a visual snapshot, not a navigation/collision query. It
// neither welds coincident edges nor invents connections between nearby tiles.
func (m *Mesh) Atlas() AtlasSurface {
	s := AtlasSurface{Faces: [][]float64{}, Edges: [][6]float64{}}
	if m == nil {
		return s
	}
	s.Faces = make([][]float64, 0, len(m.polys))
	var windows []atlasWindow
	for i := range m.polys {
		p := &m.polys[i]
		face := make([]float64, 0, 3*len(p.v))
		for j, a := range p.v {
			face = append(face, a.X, a.Y, a.Z)
			b := p.v[(j+1)%len(p.v)]
			line := newWalkLine(a, b)
			windows = windows[:0]
			for k := range p.out {
				e := &p.out[k]
				// Load/join already proved exactly one edge matches both ends.
				// edgeSlack identifies that edge, NEVER enlarges its opening.
				l, r := e.portal.Left, e.portal.Right
				if dxz(nearestXZ(a, b, l), l) > edgeSlack || dxz(nearestXZ(a, b, r), r) > edgeSlack {
					continue
				}
				dest := &m.polys[e.to]
				lo, hi, ok := line.crossing(e, p, dest)
				if !ok || hi-lo <= pointEps {
					continue
				}
				if !e.clipWalk {
					windows = append(windows, atlasWindow{lo, hi})
				} else {
					windows = atlasStepWindows(windows, line, dest, lo, hi)
				}
			}
			sort.Slice(windows, func(i, j int) bool { return windows[i].lo < windows[j].lo })
			emit := func(lo, hi float64) {
				if hi-lo > pointEps {
					u, v := atlasPoint(line, lo), atlasPoint(line, hi)
					s.Edges = append(s.Edges, [6]float64{u.X, u.Y, u.Z, v.X, v.Y, v.Z})
				}
			}
			end := 0.0
			for _, w := range windows {
				emit(end, w.lo)
				end = max(end, w.hi)
			}
			emit(end, line.length)
		}
		s.Faces = append(s.Faces, face)
	}
	return s
}

func atlasPoint(line walkLine, d float64) Vec3 {
	if d <= 0 {
		return line.origin
	}
	if d >= line.length {
		return line.end
	}
	return lerp(line.origin, line.end, d/line.length)
}

// WalkSegment checks the actual step at a crossing on an inexact portal.
// The source edge is linear in Y; the destination surface is only piecewise
// linear (polygon centre fan). Split at its spokes before solving |dy|<=step.
func atlasStepWindows(out []atlasWindow, line walkLine, dest *polygon, lo, hi float64) []atlasWindow {
	const limit = maxStep + heightEps
	a, b := atlasPoint(line, lo), atlasPoint(line, hi)
	var local [maxPerPoly + 1]Vec3
	from := lo
	d0 := a.Y - dest.heightAt(a)
	for _, q := range dest.walk(local[:0], a, b) {
		to := min(hi, max(lo, line.along(q)))
		d1 := atlasPoint(line, to).Y - dest.heightAt(q)
		if min(d0, d1) <= limit && max(d0, d1) >= -limit {
			l, r := from, to
			if d1 != d0 {
				u, v := (-limit-d0)/(d1-d0), (limit-d0)/(d1-d0)
				l = from + (to-from)*max(0, min(u, v))
				r = from + (to-from)*min(1, max(u, v))
			}
			if r-l > pointEps {
				out = append(out, atlasWindow{l, r})
			}
		}
		from, d0 = to, d1
	}
	return out
}
