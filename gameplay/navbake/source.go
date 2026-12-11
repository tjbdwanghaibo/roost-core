// Package navbake builds immutable server navigation maps from geometry, in a separate Recast process.
// Its output is a complete candidate; publishing it atomically is the caller's responsibility.
package navbake

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

type Vec3 = navasset.Vec3

// Object vertices are world coordinates in metres, Y up. Native cross-product gives the outward normal.
type Object struct {
	ID       string `json:"id"`
	Area     int    `json:"area"`
	Vertices []Vec3 `json:"vertices"`
	Indices  []int  `json:"indices"`
}
type settings struct {
	Format  string  `json:"format"`
	Version int     `json:"version"`
	AgentID int     `json:"agentTypeId"`
	Min     Vec3    `json:"boundsMin"`
	Max     Vec3    `json:"boundsMax"`
	CS      float64 `json:"cellSize"`
	CH      float64 `json:"cellHeight"`
	Tile    int     `json:"tileSize"`
	Radius  float64 `json:"agentRadius"`
	Height  float64 `json:"agentHeight"`
	Climb   float64 `json:"agentClimb"`
	Slope   float64 `json:"agentSlope"`
}
type bounds struct{ lo, hi Vec3 }
type object struct {
	Object
	box  bounds
	hash [32]byte
}

// Source is immutable, including its geometry. For edits use Source.Change rather than modifying vertex arrays.
type Source struct {
	cfg           settings
	costs         [32]float64
	nx, nz, count int
	items         map[string]*object
	ids           []string
}

const maxSourceBytes = 32 << 20
const maxTris = 250_000
const maxObjects = 16_384
const maxTiles = 4096

var ErrSourceConflict = errors.New("navbake: geometry changed since edit was prepared")

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func valid(v Vec3) bool {
	return finite(v.X) && finite(v.Y) && finite(v.Z) && math.Abs(v.X) <= 100000 && math.Abs(v.Y) <= 100000 && math.Abs(v.Z) <= 100000
}
func f32(v float64) float64 { return float64(float32(v)) }
func minv(a, b Vec3) Vec3   { return Vec3{X: min(a.X, b.X), Y: min(a.Y, b.Y), Z: min(a.Z, b.Z)} }
func maxv(a, b Vec3) Vec3   { return Vec3{X: max(a.X, b.X), Y: max(a.Y, b.Y), Z: max(a.Z, b.Z)} }
func narrow(v Vec3) Vec3    { return Vec3{X: f32(v.X), Y: f32(v.Y), Z: f32(v.Z)} }
func (src *Source) configure() error {
	s := &src.cfg
	if s.Format != "roost.navsource" || s.Version != 1 || int64(s.AgentID) < math.MinInt32 || int64(s.AgentID) > math.MaxInt32 {
		return errors.New("navbake: unsupported geometry header")
	}
	s.Min, s.Max = narrow(s.Min), narrow(s.Max)
	s.CS, s.CH, s.Radius, s.Height, s.Climb, s.Slope = f32(s.CS), f32(s.CH), f32(s.Radius), f32(s.Height), f32(s.Climb), f32(s.Slope)
	if !valid(s.Min) || !valid(s.Max) || s.Max.X <= s.Min.X || s.Max.Y <= s.Min.Y || s.Max.Z <= s.Min.Z || !(s.CS >= .01 && s.CS <= 4 && s.CH >= .005 && s.CH <= 4) || !(s.Height > 0 && s.Radius > 0 && s.Climb >= 0 && s.Climb < s.Height && s.Slope >= 0 && s.Slope < 90) || s.Tile < 16 || s.Tile > 256 {
		return errors.New("navbake: invalid fixed bounds, agent or voxel/tile settings")
	}
	if math.Ceil(s.Radius/s.CS) > 64 || math.Ceil(s.Height/s.CH) > 255 || math.Ceil((s.Max.Y-s.Min.Y)/s.CH) > 8190 {
		return errors.New("navbake: radius/height or vertical bounds exceed voxel limits")
	}
	side := float64(s.Tile) * s.CS
	src.nx = int(math.Ceil((s.Max.X - s.Min.X) / side))
	src.nz = int(math.Ceil((s.Max.Z - s.Min.Z) / side))
	if src.nx < 1 || src.nz < 1 || int64(src.nx)*int64(src.nz) > maxTiles {
		return errors.New("navbake: grid exceeds tile budget")
	}
	return nil
}
func (src *Source) prepare(v Object) (*object, error) {
	s := &src.cfg
	if strings.TrimSpace(v.ID) == "" || len(v.ID) > 256 || v.Area < 0 || v.Area > 31 || len(v.Indices) == 0 || len(v.Indices)%3 != 0 || len(v.Indices)/3 > maxTris || len(v.Vertices) < 3 || len(v.Vertices) > maxTris*3 {
		return nil, fmt.Errorf("navbake: invalid object %q", v.ID)
	}
	v.Vertices = append([]Vec3(nil), v.Vertices...)
	v.Indices = append([]int(nil), v.Indices...)
	h := sha256.New()
	h.Write([]byte{byte(v.Area)})
	var buf [8]byte
	write := func(n uint32) { binary.LittleEndian.PutUint32(buf[:], n); h.Write(buf[:4]) }
	write(uint32(len(v.Vertices)))
	var bb bounds
	for i, q := range v.Vertices {
		if !valid(q) {
			return nil, fmt.Errorf("%s: invalid vertex", v.ID)
		}
		q = narrow(q)
		v.Vertices[i] = q
		if q.X < s.Min.X || q.X > s.Max.X || q.Y < s.Min.Y || q.Y > s.Max.Y || q.Z < s.Min.Z || q.Z > s.Max.Z {
			return nil, fmt.Errorf("%s: vertex outside fixed bake bounds", v.ID)
		}
		if i == 0 {
			bb = bounds{q, q}
		} else {
			bb.lo = minv(bb.lo, q)
			bb.hi = maxv(bb.hi, q)
		}
		for _, n := range []float64{q.X, q.Y, q.Z} {
			write(math.Float32bits(float32(n)))
		}
	}
	for _, i := range v.Indices {
		if i < 0 || i >= len(v.Vertices) {
			return nil, fmt.Errorf("%s: vertex index outside mesh", v.ID)
		}
		write(uint32(i))
	}
	o := &object{Object: v, box: bb}
	copy(o.hash[:], h.Sum(nil))
	return o, nil
}
func (s *Source) index() error {
	s.ids = make([]string, 0, len(s.items))
	s.count = 0
	for k, o := range s.items {
		s.ids = append(s.ids, k)
		s.count += len(o.Indices) / 3
	}
	if len(s.ids) > maxObjects || s.count > maxTris {
		return errors.New("navbake: geometry limit exceeded")
	}
	sort.Strings(s.ids)
	return nil
}

// Read an exported Unity source or a geometry package created by a trusted content pipeline. No tile bytes are read from disk.
func Read(r io.Reader) (*Source, error) {
	data, e := io.ReadAll(io.LimitReader(r, maxSourceBytes+1))
	if e != nil {
		return nil, e
	}
	if len(data) > maxSourceBytes {
		return nil, errors.New("navbake: source exceeds 32 MiB")
	}
	var in struct {
		settings
		Costs   []float64 `json:"areaCosts"`
		Objects []Object  `json:"objects"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if e = d.Decode(&in); e != nil {
		return nil, e
	}
	if e = d.Decode(new(any)); e != io.EOF {
		return nil, errors.New("navbake: trailing JSON")
	}
	if len(in.Objects) < 1 || len(in.Objects) > maxObjects {
		return nil, errors.New("navbake: empty or oversized object list")
	}
	s := &Source{cfg: in.settings, items: make(map[string]*object)}
	if e = s.configure(); e != nil {
		return nil, e
	}
	if in.Costs != nil && len(in.Costs) != 32 {
		return nil, errors.New("navbake: areaCosts must contain 32 values")
	}
	for i := range s.costs {
		s.costs[i] = 1
		if in.Costs != nil {
			c := in.Costs[i]
			if !(c >= 1 && c <= 1000000) {
				return nil, errors.New("navbake: invalid area cost")
			}
			s.costs[i] = c
		}
	}
	for _, v := range in.Objects {
		if _, ok := s.items[v.ID]; ok {
			return nil, fmt.Errorf("duplicate object id %q", v.ID)
		}
		o, e := s.prepare(v)
		if e != nil {
			return nil, e
		}
		s.items[v.ID] = o
	}
	if e = s.index(); e != nil {
		return nil, e
	}
	return s, nil
}

// IDs returns stable, sorted object names; the caller owns the returned slice.
func (s *Source) IDs() []string { return append([]string(nil), s.ids...) }

// Object returns a deep copy suitable for an edit (move/add/remove/replace arbitrary triangles).
func (s *Source) Object(id string) (Object, bool) {
	p, ok := s.items[id]
	if !ok {
		return Object{}, false
	}
	v := p.Object
	v.Indices = append([]int(nil), v.Indices...)
	v.Vertices = append([]Vec3(nil), v.Vertices...)
	return v, true
}

// Change is compare-before-edit: replaying it on a newer base is allowed only when this object's input still matches.
type Change struct {
	id       string
	exists   bool
	expected [32]byte
	after    *object
	config   settings
}

func (s *Source) Change(id string, after *Object) (Change, error) {
	c := Change{id: id, config: s.cfg}
	if old := s.items[id]; old != nil {
		c.exists = true
		c.expected = old.hash
	}
	if after == nil && !c.exists {
		return c, fmt.Errorf("unknown object %q", id)
	}
	if after != nil {
		if after.ID != id {
			return c, errors.New("navbake: change id mismatch")
		}
		var e error
		c.after, e = s.prepare(*after)
		if e != nil {
			return c, e
		}
	}
	return c, nil
}
func (s *Source) apply(cs []Change) (*Source, []bool, error) {
	if len(cs) == 0 {
		return nil, nil, errors.New("navbake: empty changeset")
	}
	q := *s
	q.items = make(map[string]*object, len(s.items))
	for k, v := range s.items {
		q.items[k] = v
	}
	dirty := make([]bool, q.nx*q.nz)
	seen := map[string]bool{}
	for _, c := range cs {
		if c.config != s.cfg || seen[c.id] {
			return nil, nil, errors.New("navbake: incompatible source settings or duplicate edit")
		}
		seen[c.id] = true
		old := s.items[c.id]
		if (old != nil) != c.exists || old != nil && old.hash != c.expected {
			return nil, nil, fmt.Errorf("%w: %s", ErrSourceConflict, c.id)
		}
		if old != nil && c.after != nil && old.hash == c.after.hash {
			continue
		}
		if old != nil {
			q.mark(dirty, old.box)
		}
		if c.after != nil {
			q.items[c.id] = c.after
			q.mark(dirty, c.after.box)
		} else {
			delete(q.items, c.id)
		}
	}
	if e := q.index(); e != nil {
		return nil, nil, e
	}
	return &q, dirty, nil
}
func (src *Source) mark(d []bool, b bounds) {
	s := src.cfg
	side := s.CS * float64(s.Tile)
	border := (math.Ceil(s.Radius/s.CS) + 4) * s.CS
	at := func(n, origin float64) int { return int(math.Floor((n - origin) / side)) }
	for z := max(0, at(b.lo.Z-border, s.Min.Z)); z <= min(src.nz-1, at(b.hi.Z+border, s.Min.Z)); z++ {
		for x := max(0, at(b.lo.X-border, s.Min.X)); x <= min(src.nx-1, at(b.hi.X+border, s.Min.X)); x++ {
			d[z*src.nx+x] = true
		}
	}
}
