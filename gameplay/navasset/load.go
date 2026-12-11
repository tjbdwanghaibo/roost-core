package navasset

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

const (
	maxBytes    = 64 << 20
	maxPolygons = 200_000
	maxPortals  = 600_000
	maxVertices = 1_000_000
	maxPerPoly  = 32
	worldLimit  = 100_000.0
)

type parser struct{ d *json.Decoder }

// Read exactly the schema's case-sensitive fields once each, in any order. Reading
// tokens rather than decoding whole arrays enforces cardinality before allocation.
func (p parser) object(fields []string, field func(int) error) error {
	if err := p.delim('{'); err != nil {
		return err
	}
	var seen uint64
	for p.d.More() {
		k, err := p.d.Token()
		if err != nil {
			return err
		}
		key, ok := k.(string)
		if !ok {
			return errors.New("expected object key")
		}
		i := 0
		for i < len(fields) && fields[i] != key {
			i++
		}
		if i == len(fields) {
			return fmt.Errorf("unknown field %.80q", key)
		}
		bit := uint64(1) << i
		if seen&bit != 0 {
			return fmt.Errorf("duplicate field %q", key)
		}
		seen |= bit
		if err := field(i); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for i, k := range fields {
		if seen&(1<<i) == 0 {
			return fmt.Errorf("missing field %q", k)
		}
	}
	return p.delim('}')
}
func (p parser) delim(want json.Delim) error {
	t, err := p.d.Token()
	if err != nil {
		return err
	}
	if t != want {
		return fmt.Errorf("expected %c", want)
	}
	return nil
}
func (p parser) array(max int, elem func() error) error {
	if err := p.delim('['); err != nil {
		return err
	}
	for n := 0; p.d.More(); n++ {
		if n >= max {
			return fmt.Errorf("array exceeds %d elements", max)
		}
		if err := elem(); err != nil {
			return fmt.Errorf("[%d]: %w", n, err)
		}
	}
	return p.delim(']')
}
func (p parser) str(dst *string) error {
	t, err := p.d.Token()
	if err != nil {
		return err
	}
	v, ok := t.(string)
	if !ok || len(v) > 128 {
		return errors.New("expected string <= 128 bytes")
	}
	*dst = v
	return nil
}
func (p parser) integer(dst *int) error {
	t, err := p.d.Token()
	if err != nil {
		return err
	}
	n, ok := t.(json.Number)
	if !ok {
		return errors.New("expected integer")
	}
	v, e := n.Int64()
	if e != nil || v < math.MinInt32 || v > math.MaxInt32 {
		return errors.New("expected signed 32-bit integer")
	}
	*dst = int(v)
	return nil
}
func (p parser) number(dst *float64) error {
	t, err := p.d.Token()
	if err != nil {
		return err
	}
	n, ok := t.(json.Number)
	if !ok {
		return errors.New("expected number")
	}
	v, e := n.Float64()
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return errors.New("expected finite number")
	}
	*dst = v
	return nil
}
func (p parser) vec(v *Vec3) error {
	err := p.object([]string{"x", "y", "z"}, func(i int) error { return p.number([3]*float64{&v.X, &v.Y, &v.Z}[i]) })
	if err == nil && !validVec(*v) {
		return errors.New("point exceeds world bounds")
	}
	return err
}
func validVec(v Vec3) bool {
	return math.Abs(v.X) <= worldLimit && math.Abs(v.Y) <= worldLimit && math.Abs(v.Z) <= worldLimit
}

// Load consumes one bounded JSON document and builds all indices before publishing
// the Mesh. A malformed, unsupported or truncated document never yields a partial mesh.
func Load(r io.Reader) (*Mesh, error) {
	if r == nil {
		return nil, errors.New("navasset: nil reader")
	}
	lim := &io.LimitedReader{R: r, N: maxBytes + 1}
	d := json.NewDecoder(lim)
	d.UseNumber()
	p := parser{d}
	m := &Mesh{minCost: math.Inf(1)}
	f := &m.info
	ids := make(map[int]int)
	costs := make(map[int]float64)
	var portals []Portal
	nv := 0
	err := p.object([]string{"format", "version", "units", "up", "agentTypeId", "unityVersion", "agentRadius", "agentHeight", "areas", "polygons", "portals"}, func(i int) error {
		switch i {
		case 0:
			return p.str(&f.Format)
		case 1:
			return p.integer(&f.Version)
		case 2:
			return p.str(&f.Units)
		case 3:
			return p.str(&f.Up)
		case 4:
			return p.integer(&f.AgentTypeID)
		case 5:
			return p.str(&f.UnityVersion)
		case 6:
			return p.number(&f.AgentRadius)
		case 7:
			return p.number(&f.AgentHeight)
		case 8:
			return p.array(32, func() error {
				var id int
				var cost float64
				err := p.object([]string{"id", "cost"}, func(i int) error {
					if i == 0 {
						return p.integer(&id)
					}
					return p.number(&cost)
				})
				if err != nil {
					return err
				}
				if _, ok := costs[id]; ok || id < 0 || id >= 32 || cost < 1e-6 || cost > 1e6 {
					return fmt.Errorf("invalid or duplicate area %d (cost %g)", id, cost)
				}
				costs[id] = cost
				return nil
			})
		case 9:
			return p.array(maxPolygons, func() error {
				var poly polygon
				err := p.object([]string{"id", "area", "vertices"}, func(i int) error {
					switch i {
					case 0:
						return p.integer(&poly.id)
					case 1:
						return p.integer(&poly.area)
					default:
						return p.array(maxPerPoly, func() error {
							if nv >= maxVertices {
								return errors.New("total vertex limit exceeded")
							}
							var v Vec3
							if err := p.vec(&v); err != nil {
								return err
							}
							poly.v = append(poly.v, v)
							nv++
							return nil
						})
					}
				})
				if err != nil {
					return err
				}
				if _, ok := ids[poly.id]; ok || poly.id < 0 {
					return fmt.Errorf("negative or duplicate polygon id %d", poly.id)
				}
				if err := poly.prepare(); err != nil {
					return fmt.Errorf("polygon %d: %w", poly.id, err)
				}
				ids[poly.id] = len(m.polys)
				m.polys = append(m.polys, poly)
				return nil
			})
		default:
			return p.array(maxPortals, func() error {
				var q Portal
				err := p.object([]string{"from", "to", "left", "right"}, func(i int) error {
					switch i {
					case 0:
						return p.integer(&q.From)
					case 1:
						return p.integer(&q.To)
					case 2:
						return p.vec(&q.Left)
					default:
						return p.vec(&q.Right)
					}
				})
				if err == nil {
					portals = append(portals, q)
				}
				return err
			})
		}
	})
	if err == nil {
		_, trailing := d.Token()
		switch {
		case trailing == nil:
			err = errors.New("trailing JSON value")
		case trailing != io.EOF:
			err = trailing
		}
	}
	if lim.N <= 0 {
		return nil, fmt.Errorf("navasset: exceeds %d bytes", maxBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("navasset: at byte %d: %w", d.InputOffset(), err)
	}
	if f.Format != "roost.navmesh" || f.Version != 1 || f.Units != "m" || f.Up != "Y" {
		return nil, errors.New("navasset: expected roost.navmesh version 1, m, Y")
	}
	if strings.TrimSpace(f.UnityVersion) == "" || f.AgentRadius <= 0 || f.AgentRadius > 1000 || f.AgentHeight <= 0 || f.AgentHeight > 1000 {
		return nil, errors.New("navasset: invalid Unity version or agent dimensions")
	}
	if len(m.polys) == 0 {
		return nil, errors.New("navasset: no ground polygons")
	}
	for i := range m.polys {
		poly := &m.polys[i]
		cost, ok := costs[poly.area]
		if !ok {
			return nil, fmt.Errorf("navasset: polygon %d: unknown area %d", poly.id, poly.area)
		}
		poly.cost = cost
		m.minCost = math.Min(m.minCost, cost)
	}
	unions := make([]int, len(m.polys))
	for i := range unions {
		unions[i] = i
	}
	root := func(i int) int {
		for unions[i] != i {
			unions[i] = unions[unions[i]]
			i = unions[i]
		}
		return i
	}
	seen := make(map[[2]int]bool, len(portals))
	for i, q := range portals {
		a, oka := ids[q.From]
		b, okb := ids[q.To]
		key := [2]int{a, b}
		if !oka || !okb || a == b || seen[key] {
			return nil, fmt.Errorf("navasset: portals[%d] %d -> %d: unknown, self or duplicate link", i, q.From, q.To)
		}
		seen[key] = true
		e, err := join(&m.polys[a], &m.polys[b], q)
		if err != nil {
			return nil, fmt.Errorf("navasset: portals[%d] %d -> %d: %w", i, q.From, q.To, err)
		}
		unions[root(a)] = root(b)
		e.to = b
		m.polys[a].out = append(m.polys[a].out, e)
	}
	for i := range m.polys {
		m.polys[i].island = root(i)
		links := m.polys[i].out
		sort.Slice(links, func(i, j int) bool { return links[i].portal.To < links[j].portal.To })
	}
	f.Areas = len(costs)
	f.Polygons = len(m.polys)
	f.Portals = len(portals)
	m.buildIndex()
	return m, nil
}
