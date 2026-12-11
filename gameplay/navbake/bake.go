package navbake

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

// Backend names a trusted native Recast executable, not a shell command. The server and its query path remain pure Go.
type Backend struct{ Executable string }
type Stats struct {
	HelperUserMS   float64 `json:"helperUserMs,omitempty"`
	HelperSystemMS float64 `json:"helperSystemMs,omitempty"`
	HelperWallMS   float64 `json:"helperWallMs,omitempty"`
	HelperPeakRSS  uint64  `json:"helperPeakRssBytes,omitempty"`
	Tiles          int     `json:"tiles"`
	Dirty          int     `json:"dirtyTiles"`
	Reused         int     `json:"reusedTiles"`
	Triangles      int     `json:"sourceTriangles"`
	Milliseconds   float64 `json:"wallMs"`
}

// State binds original geometry, private per-tile Detour bytes and the validated immutable Go graph.
// Never store these as three independent atomics. A caller should publish *State together with Mesh() in a single snapshot.
type identity struct{ nonzero byte } // pointer identity, deliberately not a zero-size allocation

type State struct {
	id, parent *identity
	source     *Source
	mesh       *navasset.Mesh
	tiles      [][]byte
	producer   string
	stats      Stats
}

// IsSuccessorOf rejects a completed candidate replayed against a different base; tokens do not retain earlier maps.
func (s *State) IsSuccessorOf(base *State) bool {
	return s != nil && base != nil && base.id != nil && s.parent == base.id
}

func (s *State) Source() *Source {
	if s == nil || s.source == nil {
		return nil
	}
	h := *s.source
	return &h
}
func (s *State) Mesh() *navasset.Mesh {
	if s == nil || s.mesh == nil {
		return nil
	}
	h := *s.mesh
	return &h
}
func (s *State) Stats() Stats { return s.stats }

// View copies only the private value header. Mesh, geometry and tile backing data remain shared and immutable.
func (s *State) View() *State {
	if s == nil {
		return nil
	}
	h := *s
	return &h
}

// Full builds every tile once. Never mix Unity-native tile blobs with server-generated Recast tiles.
func (b Backend) Full(ctx context.Context, s *Source) (*State, error) {
	if s == nil || len(s.items) == 0 {
		return nil, errors.New("navbake: missing source")
	}
	dirty := make([]bool, s.nx*s.nz)
	for i := range dirty {
		dirty[i] = true
	}
	h := *s
	return b.run(ctx, &h, nil, dirty)
}

// Update rerasterizes the union of old/new object bounds plus agent and raster border. Non-dirty tile bytes are reused.
func (b Backend) Update(ctx context.Context, base *State, edit ...Change) (*State, error) {
	if base == nil || base.source == nil || base.producer != b.Executable {
		return nil, errors.New("navbake: incompatible base/backend")
	}
	s, d, e := base.source.apply(edit)
	if e != nil {
		return nil, e
	}
	if ctx == nil {
		return nil, errors.New("nil context")
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	for _, f := range d {
		if f {
			next, err := b.run(ctx, s, base.tiles, d)
			if err != nil {
				return nil, err
			}
			next.parent = base.id
			return next, nil
		}
	}
	return nil, errors.New("navbake: unchanged geometry")
}

const tileLimit = 64 << 20
const graphLimit = 64 << 20

// Limit helper output even on a broken/incompatible installation.
type limited struct {
	buf   bytes.Buffer
	limit int
}

func (w *limited) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		return 0, errors.New("navbake: subprocess output limit exceeded")
	}
	return w.buf.Write(p)
}
func (b Backend) run(ctx context.Context, s *Source, prev [][]byte, dirty []bool) (*State, error) {
	if ctx == nil || !filepath.IsAbs(b.Executable) {
		return nil, errors.New("navbake: absolute trusted helper path and context required")
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	begin := time.Now()
	n := s.nx * s.nz
	st := Stats{Tiles: n, Triangles: s.count}
	buf := new(bytes.Buffer)
	buf.Grow(84 + 40*s.count + 4*n)
	u := func(i uint32) { var a [4]byte; binary.LittleEndian.PutUint32(a[:], i); buf.Write(a[:]) }
	f := func(x float64) { u(math.Float32bits(float32(x))) }
	buf.WriteString("RNB1")
	u(uint32(s.nx))
	u(uint32(s.nz))
	p := s.cfg
	u(uint32(p.Tile))
	u(uint32(p.AgentID))
	for _, v := range []float64{p.Min.X, p.Min.Y, p.Min.Z, p.Max.X, p.Max.Y, p.Max.Z, p.CS, p.CH, p.Radius, p.Height, p.Climb, p.Slope} {
		f(v)
	}
	u(uint32(s.count))
	for _, k := range s.ids {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		o := s.items[k]
		for i := 0; i < len(o.Indices); i += 3 {
			u(uint32(o.Area))
			for _, ix := range o.Indices[i : i+3] {
				q := o.Vertices[ix]
				f(q.X)
				f(q.Y)
				f(q.Z)
			}
		}
	}
	u(uint32(n))
	for i, d := range dirty {
		if d {
			st.Dirty++
			u(math.MaxUint32)
			continue
		}
		st.Reused++
		p := prev[i]
		u(uint32(len(p)))
		buf.Write(p)
	}
	c := exec.CommandContext(ctx, b.Executable)
	c.Stdin = buf
	out := &limited{limit: tileLimit + graphLimit + 4*n + 16}
	diagnostic := &limited{limit: 8192}
	c.Stdout = out
	c.Stderr = diagnostic
	helperStart := time.Now()
	if e := c.Run(); e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("navbake helper: %w: %s", e, diagnostic.buf.String())
	}
	st.HelperWallMS = float64(time.Since(helperStart)) / 1e6
	st.HelperUserMS = float64(c.ProcessState.UserTime()) / 1e6
	st.HelperSystemMS = float64(c.ProcessState.SystemTime()) / 1e6
	st.HelperPeakRSS = helperRSS(c.ProcessState)
	data := out.buf.Bytes()
	take := func(n int) ([]byte, error) {
		if n < 0 || n > len(data) {
			return nil, errors.New("navbake: truncated or excessive helper output")
		}
		v := data[:n:n]
		data = data[n:]
		return v, nil
	}
	num := func() (int, error) {
		a, e := take(4)
		if e != nil {
			return 0, e
		}
		return int(binary.LittleEndian.Uint32(a)), nil
	}
	sig, _ := take(4)
	count, e := num()
	if string(sig) != "RNO1" || e != nil || count != n {
		return nil, errors.New("navbake: bad helper response header")
	}
	tiles := make([][]byte, n)
	total := 0
	for i := range tiles {
		k, e := num()
		if e != nil || k < 0 || k > tileLimit-total {
			return nil, errors.New("navbake: bad tile size")
		}
		total += k
		blob, e := take(k)
		if e != nil {
			return nil, e
		}
		if !dirty[i] {
			if !bytes.Equal(blob, prev[i]) {
				return nil, errors.New("navbake: helper changed an unaffected tile")
			}
			tiles[i] = prev[i]
		} else {
			tiles[i] = bytes.Clone(blob)
		}
	}
	k, e := num()
	if e != nil || k != len(data) || k <= 0 || k > graphLimit {
		return nil, errors.New("navbake: invalid returned graph size")
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	data, e = s.costed(data)
	if e != nil {
		return nil, e
	}
	mesh, e := navasset.Load(bytes.NewReader(data))
	if e != nil {
		return nil, fmt.Errorf("navbake: candidate graph rejected: %w", e)
	}
	info := mesh.Info()
	if info.AgentTypeID != p.AgentID || math.Abs(info.AgentRadius-p.Radius) > 1e-5 || math.Abs(info.AgentHeight-p.Height) > 1e-5 {
		return nil, errors.New("navbake: helper returned different agent dimensions")
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	st.Milliseconds = float64(time.Since(begin)) / float64(time.Millisecond)
	return &State{id: new(identity), source: s, mesh: mesh, tiles: tiles, producer: b.Executable, stats: st}, nil
}

// Recast stores area identifiers on polygons, not project-specific agent area prices.
func (s *Source) costed(raw []byte) ([]byte, error) {
	allOne := true
	for _, v := range s.costs {
		if v != 1 {
			allOne = false
			break
		}
	}
	if allOne {
		return raw, nil
	}
	var doc map[string]json.RawMessage
	if e := json.Unmarshal(raw, &doc); e != nil {
		return nil, e
	}
	var areas []struct {
		ID   int     `json:"id"`
		Cost float64 `json:"cost"`
	}
	if e := json.Unmarshal(doc["areas"], &areas); e != nil {
		return nil, e
	}
	for i := range areas {
		n := areas[i].ID
		if n < 0 || n >= 32 {
			return nil, errors.New("bad baked area id")
		}
		areas[i].Cost = s.costs[n]
	}
	a, e := json.Marshal(areas)
	if e != nil {
		return nil, e
	}
	doc["areas"] = a
	return json.Marshal(doc)
}
