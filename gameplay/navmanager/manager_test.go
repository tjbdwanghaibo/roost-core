package navmanager

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

var p = navasset.Vec3{X: .25, Z: .25}

func loadMesh(id, agent int, radius, height float64) (*navasset.Mesh, error) {
	return navasset.Load(strings.NewReader(fmt.Sprintf(`{"format":"roost.navmesh","version":1,"units":"m","up":"Y","agentTypeId":%d,"unityVersion":"test","agentRadius":%g,"agentHeight":%g,"areas":[{"id":0,"cost":1}],"polygons":[{"id":%d,"area":0,"vertices":[{"x":0,"y":0,"z":0},{"x":0,"y":0,"z":1},{"x":1,"y":0,"z":1},{"x":1,"y":0,"z":0}]}],"portals":[]}`, agent, radius, height, id)))
}

func mesh(t *testing.T, id int) *navasset.Mesh {
	t.Helper()
	m, err := loadMesh(id, 0, .5, 2)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func manager(t *testing.T, opts Options, search searchFunc) *Manager {
	t.Helper()
	if search == nil {
		search = (*Snapshot).RouteContext
	}
	m, err := newManager(mesh(t, 1), opts, search)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-c:
		if !ok {
			t.Fatal("channel closed before result")
		}
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for result")
		var zero T
		return zero
	}
}

func result[T any](t *testing.T, j Ticket[T]) T {
	t.Helper()
	if j.RequestID == 0 || j.Done == nil {
		t.Fatal("invalid accepted ticket")
	}
	v := receive(t, j.Done)
	select {
	case _, ok := <-j.Done:
		if ok {
			t.Fatal("multiple results")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("result channel not closed")
	}
	return v
}

func submitBuild(t *testing.T, ctx context.Context, m *Manager, s *Snapshot, op BuildFunc) Ticket[BuildResult] {
	t.Helper()
	j, err := m.TryRebuild(ctx, s, op)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func submitRoute(t *testing.T, ctx context.Context, m *Manager, s *Snapshot) Ticket[RouteResult] {
	t.Helper()
	j, err := m.TryRoute(ctx, s, p, p, 0)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func fixed(c Candidate) BuildFunc {
	return func(context.Context, *Snapshot) (Candidate, error) { return c, nil }
}
func corridor(t *testing.T, s *Snapshot, id int) {
	t.Helper()
	r, err := s.Route(p, p, 0)
	if err != nil || len(r.Corridor) != 1 || r.Corridor[0] != id {
		t.Fatalf("expected polygon %d, got %v, %v", id, r.Corridor, err)
	}
}

func TestIdentityAndImmutablePayload(t *testing.T) {
	ctx := t.Context()
	initial, src := mesh(t, 1), []byte("A")
	m, err := New(initial, Options{InitialSource: src})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	other := manager(t, Options{}, nil)
	old := m.Pin()
	src[0] = 'X'
	old.Source()[0] = 'Y'
	*initial = navasset.Mesh{}
	*old.Mesh() = navasset.Mesh{}
	if string(old.Source()) != "A" || old.Bake() != nil {
		t.Fatal("initial source alias or invalid bake")
	}
	corridor(t, old, 1)
	q := submitRoute(t, ctx, m, old)
	qa := result(t, q)
	q2 := submitRoute(t, ctx, m, old)
	qb := result(t, q2)
	foreign := other.Pin()
	fq := submitRoute(t, ctx, other, foreign)
	if fq.RequestID != q.RequestID || foreign.Revision() != old.Revision() {
		t.Fatal("test must exercise equal numeric IDs")
	}
	if qa.Err != nil || qb.Err != nil || !qa.Matches(old, q.RequestID) || qa.Matches(old, q2.RequestID) || qa.Matches(foreign, fq.RequestID) || (RouteResult{}).Matches(nil, 0) {
		t.Fatal("request/snapshot identity check")
	}
	qa.Path.Corridor[0] = 42
	if qb.Path.Corridor[0] != 1 {
		t.Fatal("shared path scratch")
	}
	if _, err := m.TryRoute(ctx, foreign, p, p, 0); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatal(err)
	}
	if _, err := m.TryRebuild(ctx, foreign, fixed(Candidate{})); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatal(err)
	}
	nextMesh, bytes := mesh(t, 2), []byte("B")
	j := submitBuild(t, ctx, m, old, fixed(Candidate{Mesh: nextMesh, Source: bytes}))
	r := result(t, j)
	if r.Err != nil || r.RequestID != j.RequestID || r.Base != old || r.Published != m.Pin() || r.Published == old || r.Published.Revision() != 2 {
		t.Fatalf("publish %+v", r)
	}
	*nextMesh = navasset.Mesh{}
	bytes[0] = 'X'
	if string(m.Pin().Source()) != "B" || !qa.Matches(old, q.RequestID) || qa.Matches(m.Pin(), q.RequestID) {
		t.Fatal("source alias or stale check used global revision")
	}
	corridor(t, old, 1)
	corridor(t, m.Pin(), 2)
	// Even a semantically identical candidate gets a fresh publication identity.
	n := result(t, submitBuild(t, ctx, m, r.Published, fixed(Candidate{Mesh: r.Published.Mesh(), Source: r.Published.Source()})))
	if n.Err != nil || n.Published == r.Published || n.Published.Revision() != 3 {
		t.Fatal(n)
	}
}

func TestTwoBuildersOneCASAndExplicitRebase(t *testing.T) {
	ctx := t.Context()
	m := manager(t, Options{BuildWorkers: 2}, nil)
	old := m.Pin()
	entered := make(chan byte, 2)
	var calls atomic.Int32
	operation := func(edit byte, release <-chan struct{}) BuildFunc {
		return func(ctx context.Context, s *Snapshot) (Candidate, error) {
			calls.Add(1)
			entered <- edit
			select {
			case <-ctx.Done():
				return Candidate{}, ctx.Err()
			case <-release:
			}
			data := append(s.Source(), edit)
			// Polygon ID visibly encodes the complete source, not just the last edit.
			var id int
			for _, b := range data {
				id = id*10 + int(b-'A') + 2
			}
			m, err := loadMesh(id, 0, .5, 2)
			return Candidate{Mesh: m, Source: data}, err
		}
	}
	a, b := make(chan struct{}), make(chan struct{})
	ja := submitBuild(t, ctx, m, old, operation('A', a))
	jb := submitBuild(t, ctx, m, old, operation('B', b))
	if receive(t, entered) == receive(t, entered) {
		t.Fatal("both operations did not start")
	}
	close(a)
	first := result(t, ja)
	if first.Err != nil || first.Published != m.Pin() {
		t.Fatal(first)
	}
	close(b)
	lost := result(t, jb)
	if !errors.Is(lost.Err, ErrConflict) || lost.Base != old || lost.RequestID != jb.RequestID || lost.Operation == nil || lost.Published != nil || m.Pin() != first.Published || calls.Load() != 2 {
		t.Fatal(lost)
	}
	stale := result(t, submitBuild(t, ctx, m, old, lost.Operation))
	if !errors.Is(stale.Err, ErrConflict) || calls.Load() != 2 {
		t.Fatal("stale base replayed")
	}
	merged := result(t, submitBuild(t, ctx, m, first.Published, lost.Operation))
	if merged.Err != nil || merged.RequestID == lost.RequestID || calls.Load() != 3 || string(merged.Published.Source()) != "AB" || string(first.Published.Source()) != "A" {
		t.Fatal(merged)
	}
	corridor(t, merged.Published, 23)
	corridor(t, first.Published, 2)
	corridor(t, old, 1)
}

func TestInvalidInputsAndBuildErrorsNeverPublish(t *testing.T) {
	ctx := t.Context()
	empty := new(navbake.State)
	for _, v := range []struct {
		mesh *navasset.Mesh
		opts Options
		err  error
	}{
		{nil, Options{}, ErrInvalidMesh}, {new(navasset.Mesh), Options{}, ErrInvalidMesh},
		{nil, Options{InitialBake: empty}, ErrInvalidMesh}, {nil, Options{InitialBake: empty, InitialSource: []byte{1}}, ErrInvalidBake},
		{mesh(t, 1), Options{InitialBake: empty}, ErrInvalidBake}, {mesh(t, 1), Options{QueryWorkers: -1}, ErrInvalidOptions},
		{mesh(t, 1), Options{BuildQueue: math.MaxInt}, ErrInvalidOptions},
	} {
		if m, e := New(v.mesh, v.opts); m != nil || !errors.Is(e, v.err) {
			t.Fatalf("expected %v, got %v", v.err, e)
		}
	}
	m := manager(t, Options{}, nil)
	base := m.Pin()
	failed := errors.New("bake failed")
	for _, v := range []struct {
		op  BuildFunc
		err error
	}{
		{fixed(Candidate{}), ErrInvalidMesh}, {fixed(Candidate{Mesh: new(navasset.Mesh)}), ErrInvalidMesh},
		{fixed(Candidate{Bake: empty}), ErrInvalidMesh}, {fixed(Candidate{Bake: empty, Mesh: base.Mesh()}), ErrInvalidBake},
		{fixed(Candidate{Bake: empty, Source: []byte("out-of-band")}), ErrInvalidBake},
		{func(context.Context, *Snapshot) (Candidate, error) { panic("unexpected backend failure") }, ErrBuildPanic},
		{func(context.Context, *Snapshot) (Candidate, error) { return Candidate{Mesh: base.Mesh()}, failed }, failed},
	} {
		r := result(t, submitBuild(t, ctx, m, base, v.op))
		if !errors.Is(r.Err, v.err) || r.Published != nil || m.Pin() != base || r.Operation == nil {
			t.Fatalf("want %v, got %+v", v.err, r)
		}
	}
	if _, err := (Candidate{Mesh: base.Mesh()}).snapshot(&Snapshot{bake: empty}); !errors.Is(err, ErrInvalidBake) {
		t.Fatal("allowed dropping bake mode")
	}
	for _, params := range [][3]float64{{1, .5, 2}, {0, .6, 2}, {0, .5, 1.9}} {
		other, err := loadMesh(2, int(params[0]), params[1], params[2])
		if err != nil {
			t.Fatal(err)
		}
		r := result(t, submitBuild(t, ctx, m, base, fixed(Candidate{Mesh: other})))
		if !errors.Is(r.Err, ErrIncompatibleMesh) || m.Pin() != base {
			t.Fatal(r)
		}
	}
	i := base.Mesh().Info()
	units, up := i, i
	units.Units = "cm"
	up.Up = "Z"
	if compatible(i, units) || compatible(i, up) {
		t.Fatal("coordinate system mismatch accepted")
	}
	if _, e := m.TryRoute(nil, base, p, p, 0); !errors.Is(e, ErrInvalidRequest) {
		t.Fatal(e)
	}
	if _, e := m.TryRebuild(ctx, base, nil); !errors.Is(e, ErrInvalidRequest) {
		t.Fatal(e)
	}
	if _, e := m.TryRoute(ctx, nil, p, p, 0); !errors.Is(e, ErrInvalidSnapshot) {
		t.Fatal(e)
	}
	j, e := m.TryRoute(ctx, base, p, p, -1)
	if e != nil {
		t.Fatal(e)
	}
	if r := result(t, j); !errors.Is(r.Err, navasset.ErrInvalidQuery) || r.Path.Waypoints != nil || !r.Matches(base, j.RequestID) {
		t.Fatal(r)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if j, e := m.TryRoute(cancelled, base, p, p, 0); j.Done != nil || !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestSequenceLimits(t *testing.T) {
	m := manager(t, Options{}, nil)
	base := m.Pin()
	// Set preconditions before any jobs are admitted; never mutate a pinned value.
	nearEnd := *base
	nearEnd.revision = math.MaxUint64 - 1
	m.current.Store(&nearEnd)
	op := fixed(Candidate{Mesh: base.Mesh()})
	s := result(t, submitBuild(t, t.Context(), m, &nearEnd, op)).Published
	if s == nil || s.Revision() != math.MaxUint64 {
		t.Fatal("max revision must be usable")
	}
	r := result(t, submitBuild(t, t.Context(), m, s, op))
	if !errors.Is(r.Err, ErrOverflow) || m.Pin() != s {
		t.Fatal(r)
	}
	m.gate.Lock()
	m.lastID = math.MaxUint64 - 1
	m.gate.Unlock()
	q := submitRoute(t, t.Context(), m, s)
	if q.RequestID != math.MaxUint64 || result(t, q).Err != nil {
		t.Fatal("last request failed")
	}
	if j, e := m.TryRoute(t.Context(), s, p, p, 0); !errors.Is(e, ErrOverflow) || j.Done != nil {
		t.Fatal(e)
	}
	if j, e := m.TryRebuild(t.Context(), s, op); !errors.Is(e, ErrOverflow) || j.Done != nil {
		t.Fatal(e)
	}
}
