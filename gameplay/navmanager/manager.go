// Package navmanager atomically publishes immutable navigation snapshots and
// runs bounded route and rebuild work outside the world/tick thread.
package navmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

var (
	ErrClosed           = errors.New("navmanager: closed")
	ErrBusy             = errors.New("navmanager: queue full")
	ErrConflict         = errors.New("navmanager: base no longer current")
	ErrInvalidBake      = errors.New("navmanager: mixed, missing or unrelated bake state")
	ErrInvalidMesh      = errors.New("navmanager: nil or empty mesh")
	ErrIncompatibleMesh = errors.New("navmanager: agent or coordinate system changed")
	ErrInvalidSnapshot  = errors.New("navmanager: expected snapshot from this manager")
	ErrInvalidRequest   = errors.New("navmanager: nil context or operation")
	ErrInvalidOptions   = errors.New("navmanager: invalid worker count or queue capacity")
	ErrOverflow         = errors.New("navmanager: sequence exhausted")
	ErrQueryPanic       = errors.New("navmanager: query operation panicked")
	ErrBuildPanic       = errors.New("navmanager: build operation panicked")
)

// Options sizes two independent pools. Zero chooses the defaults documented in README.
// InitialSource is an optional complete source document for an ordinary mesh.
// Alternatively provide only InitialBake and pass nil as New's initial mesh.
type Options struct {
	QueryWorkers, QueryQueue int
	BuildWorkers, BuildQueue int
	InitialSource            []byte
	InitialBake              *navbake.State
	// ObserveQuery, when set, runs on the query worker after a search; it must not block.
	ObserveQuery func(QueryTiming)
}

// Non-zero-sized so distinct live manager identities have distinct addresses.
// A pinned snapshot does not need to keep its manager and newer meshes alive.
type domain struct{ tag byte }

// Snapshot is read-only. Retain its pointer; never overwrite the pointed-to value.
type Snapshot struct {
	domain   *domain
	revision uint64
	mesh     navasset.Mesh
	source   []byte
	bake     *navbake.State
	// Only the internal close sentinel sets final. Pin unwraps it; a submitted
	// base can never compare equal to this sentinel, even if last to publish.
	final *Snapshot
}

// Revision starts at one; equal revisions from different managers have no relation.
func (s *Snapshot) Revision() uint64 { return s.revision }

// Source returns a private copy, never a borrowed mutable slice.
func (s *Snapshot) Source() []byte { return bytes.Clone(s.source) }

// Bake returns the single immutable geometry/tile/graph state, nil in plain mesh mode.
// Neither the state nor its contents may be overwritten by callers.
func (s *Snapshot) Bake() *navbake.State { return s.bake.View() }

// Mesh returns a fresh header sharing only the asset's private, immutable geometry.
func (s *Snapshot) Mesh() *navasset.Mesh { mesh := s.mesh; return &mesh }

// RouteContext searches this snapshot with cancellation inside navasset's search.
func (s *Snapshot) RouteContext(ctx context.Context, start, goal navasset.Vec3, verticalTolerance float64) (navasset.RouteResult, error) {
	return s.mesh.RouteContext(ctx, start, goal, verticalTolerance)
}

// Route searches this pinned snapshot synchronously, not the manager's current map.
func (s *Snapshot) Route(start, goal navasset.Vec3, verticalTolerance float64) (navasset.RouteResult, error) {
	return s.mesh.Route(start, goal, verticalTolerance)
}

// Manager must be constructed with New and never copied.
type Manager struct {
	current      atomic.Pointer[Snapshot]
	domain       *domain
	queries      cpuLane
	builds       cpuLane
	search       searchFunc
	observeQuery func(QueryTiming)
	stop         context.CancelCauseFunc

	// Only admission and channel shutdown. Snapshot searches, publication and
	// the close-vs-commit decision never acquire this lock.
	gate   sync.Mutex
	closed bool
	lastID uint64
}

type searchFunc func(*Snapshot, context.Context, navasset.Vec3, navasset.Vec3, float64) (navasset.RouteResult, error)

// New fully initializes the first publication before starting the two worker pools.
func New(initial *navasset.Mesh, opts Options) (*Manager, error) {
	return newManager(initial, opts, (*Snapshot).RouteContext)
}

func newManager(initial *navasset.Mesh, opts Options, search searchFunc) (*Manager, error) {
	first, err := (Candidate{Mesh: initial, Source: opts.InitialSource, Bake: opts.InitialBake}).snapshot(nil)
	if err != nil {
		return nil, err
	}
	for _, opt := range []struct {
		value    *int
		def, max int
	}{
		{&opts.QueryWorkers, 2, 256}, {&opts.QueryQueue, 64, 65536},
		{&opts.BuildWorkers, 1, 256}, {&opts.BuildQueue, 8, 65536},
	} {
		if *opt.value < 0 || *opt.value > opt.max {
			return nil, ErrInvalidOptions
		}
		if *opt.value == 0 {
			*opt.value = opt.def
		}
	}
	life, stop := context.WithCancelCause(context.Background())
	m := &Manager{domain: &domain{}, queries: newLane("nav-query", opts.QueryQueue),
		builds: newLane("nav-build", opts.BuildQueue), search: search, stop: stop, observeQuery: opts.ObserveQuery}
	first.domain = m.domain
	first.revision = 1
	m.current.Store(first)
	if err := m.queries.start(life, opts.QueryWorkers); err != nil {
		m.Close()
		return nil, err
	}
	if err := m.builds.start(life, opts.BuildWorkers); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func compatible(a, b navasset.Info) bool {
	return a.Units == b.Units && a.Up == b.Up && a.AgentTypeID == b.AgentTypeID &&
		a.AgentRadius == b.AgentRadius && a.AgentHeight == b.AgentHeight
}

// Pin takes one atomic load. Call once at tick entry, then pass the same pointer
// to every query and result check belonging to that tick. A nil or uninitialized
// manager has nothing to pin and returns nil.
func (m *Manager) Pin() *Snapshot {
	if m == nil {
		return nil
	}
	s := m.current.Load()
	if s != nil && s.final != nil {
		return s.final
	}
	return s
}

// Close rejects new jobs and prevents further commits, cancels active work and
// joins the workers, including on repeated/concurrent calls. Pinned data survives.
// A build must cooperate with cancellation and must not call its own manager's Close.
func (m *Manager) Close() {
	// The cutoff is a CAS on the publication pointer, not a separate closed flag
	// checked before a commit. A losing publish can never overwrite it. Only
	// shutdown retries; losing geometry operations are returned to their owners.
	for {
		s := m.current.Load()
		if s.final != nil || m.current.CompareAndSwap(s, &Snapshot{final: s}) {
			break
		}
	}
	m.stop(ErrClosed)
	m.gate.Lock()
	if !m.closed {
		m.closed = true
		close(m.queries.jobs)
		close(m.builds.jobs)
	}
	m.gate.Unlock()
	m.queries.pool.Stop()
	m.builds.pool.Stop()
}

// Candidate transfers either a complete mesh/source pair or an immutable Bake
// state alone. Do not mutate the returned data. A nil Source denotes no document.
type Candidate struct {
	Mesh   *navasset.Mesh
	Source []byte
	Bake   *navbake.State
}

func (c Candidate) snapshot(base *Snapshot) (*Snapshot, error) {
	mesh := c.Mesh
	if c.Bake != nil {
		if mesh != nil || len(c.Source) != 0 {
			return nil, ErrInvalidBake
		}
		if base != nil && base.bake != nil && !c.Bake.IsSuccessorOf(base.bake) {
			// CAS protects the expected publication, not the callback's honesty
			// about which source produced its candidate. Do not publish a cached
			// sibling when its original operation is rebased onto a newer state.
			return nil, ErrInvalidBake
		}
		c.Bake = c.Bake.View()
		mesh = c.Bake.Mesh()
		c.Source = nil // bake state alone is authoritative, even for an empty slice
	} else if base != nil && base.bake != nil {
		return nil, ErrInvalidBake
	}
	if mesh == nil || mesh.Info().Polygons == 0 {
		return nil, ErrInvalidMesh
	}
	if base != nil && !compatible(base.mesh.Info(), mesh.Info()) {
		return nil, ErrIncompatibleMesh
	}
	return &Snapshot{mesh: *mesh, source: bytes.Clone(c.Source), bake: c.Bake}, nil
}

// BuildFunc must derive the whole candidate from the supplied base and the
// operation's immutable inputs, honor ctx and return. It does not publish.
type BuildFunc func(context.Context, *Snapshot) (Candidate, error)

// BuildResult always identifies the original base and operation. A caller that
// sees ErrConflict may explicitly merge/rebase, rather than replaying stale output.
type BuildResult struct {
	Base, Published *Snapshot
	RequestID       uint64
	Operation       BuildFunc
	Err             error
}

// TryRebuild admits work to the separate build pool or fails without waiting for
// capacity. Even a stale local base is admissible; its result reports ErrConflict.
func (m *Manager) TryRebuild(ctx context.Context, base *Snapshot, op BuildFunc) (Ticket[BuildResult], error) {
	if base == nil || base.domain != m.domain {
		return Ticket[BuildResult]{}, ErrInvalidSnapshot
	}
	if ctx == nil || op == nil {
		return Ticket[BuildResult]{}, ErrInvalidRequest
	}
	return submit(m, ctx, m.builds.jobs, func(ctx context.Context, id uint64) BuildResult {
		s, err := m.rebuild(ctx, base, op)
		return BuildResult{Base: base, Published: s, RequestID: id, Operation: op, Err: err}
	}, func(id uint64, p any) BuildResult {
		return BuildResult{Base: base, RequestID: id, Operation: op, Err: fmt.Errorf("%w: %v", ErrBuildPanic, p)}
	})
}

func (m *Manager) rebuild(ctx context.Context, base *Snapshot, op BuildFunc) (*Snapshot, error) {
	if err := m.interrupted(ctx); err != nil {
		return nil, err
	}
	if m.Pin() != base {
		return nil, ErrConflict
	}
	if base.revision == math.MaxUint64 {
		return nil, ErrOverflow
	}
	candidate, err := op(ctx, base)
	if interrupted := m.interrupted(ctx); interrupted != nil {
		return nil, interrupted
	}
	if err != nil {
		return nil, err
	}
	next, err := candidate.snapshot(base)
	if err != nil {
		return nil, err
	}
	next.domain = m.domain
	next.revision = base.revision + 1
	if err := m.interrupted(ctx); err != nil {
		return nil, err
	}
	if !m.current.CompareAndSwap(base, next) {
		if m.current.Load().final != nil {
			return nil, ErrClosed
		}
		return nil, ErrConflict
	}
	return next, nil
}
