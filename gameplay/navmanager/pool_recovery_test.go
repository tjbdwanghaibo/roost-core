package navmanager

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

func TestPanicsCompleteTicketsAndFIFOConsumersSurvive(t *testing.T) {
	var observed atomic.Int32
	opts := Options{QueryWorkers: 1, QueryQueue: 2, BuildWorkers: 1, ObserveQuery: func(QueryTiming) {
		if observed.Add(1) == 1 {
			panic("collector failed after a successful search")
		}
	}}
	started := make(chan int, 3)
	release := make(chan struct{})
	m := manager(t, opts, func(s *Snapshot, ctx context.Context, a, _ navasset.Vec3, _ float64) (navasset.RouteResult, error) {
		started <- int(a.X)
		if a.X == 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
			panic("search failed")
		}
		return s.RouteContext(ctx, p, p, 0)
	})
	base := m.Pin()
	submit := func(key int) Ticket[RouteResult] {
		t.Helper()
		j, err := m.TryRoute(t.Context(), base, navasset.Vec3{X: float64(key)}, p, 0)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	q1 := submit(1)
	if receive(t, started) != 1 {
		t.Fatal("wrong active query")
	}
	q2, q3 := submit(2), submit(3)
	if j, err := m.TryRoute(t.Context(), base, p, p, 0); !errors.Is(err, ErrBusy) || j.Done != nil {
		t.Fatalf("full query lane: ticket=%+v err=%v", j, err)
	}
	// A saturated query lane cannot prevent the other pool from recovering and publishing.
	b := submitBuild(t, t.Context(), m, base, func(context.Context, *Snapshot) (Candidate, error) { panic("rebake failed") })
	if r := result(t, b); !errors.Is(r.Err, ErrBuildPanic) || r.Published != nil || r.RequestID != b.RequestID || r.Base != base || r.Operation == nil || m.Pin() != base {
		t.Fatalf("failed build: %+v", r)
	}
	next := result(t, submitBuild(t, t.Context(), m, base, fixed(Candidate{Mesh: mesh(t, 2)})))
	if next.Err != nil || m.Pin() != next.Published || base == next.Published {
		t.Fatalf("build after panic: %+v", next)
	}
	close(release)
	for _, j := range []Ticket[RouteResult]{q1, q2} {
		r := result(t, j)
		if !errors.Is(r.Err, ErrQueryPanic) || !r.Matches(base, j.RequestID) || r.Path.Corridor != nil || r.Path.Waypoints != nil {
			t.Fatalf("failed query/collector: %+v", r)
		}
	}
	r := result(t, q3)
	if r.Err != nil || !r.Matches(base, q3.RequestID) || len(r.Path.Corridor) != 1 || r.Path.Corridor[0] != 1 || observed.Load() != 2 {
		t.Fatalf("query after panics: %+v", r)
	}
	if receive(t, started) != 2 || receive(t, started) != 3 {
		t.Fatal("queued queries changed order")
	}
}

func TestCloseWithPanicOnEveryActiveCPUWorker(t *testing.T) {
	const nq, nb = 3, 2
	entered := make(chan struct{}, nq+nb)
	failOnClose := func(ctx context.Context) {
		entered <- struct{}{}
		<-ctx.Done()
		panic("callback failed during shutdown")
	}
	m := manager(t, Options{QueryWorkers: nq, BuildWorkers: nb, QueryQueue: 1, BuildQueue: 1}, func(_ *Snapshot, ctx context.Context, _, _ navasset.Vec3, _ float64) (navasset.RouteResult, error) {
		failOnClose(ctx)
		return navasset.RouteResult{}, nil
	})
	base := m.Pin()
	op := func(ctx context.Context, _ *Snapshot) (Candidate, error) {
		failOnClose(ctx)
		return Candidate{}, nil
	}
	var queries []Ticket[RouteResult]
	var builds []Ticket[BuildResult]
	for range nq {
		queries = append(queries, submitRoute(t, t.Context(), m, base))
		receive(t, entered)
	}
	for range nb {
		builds = append(builds, submitBuild(t, t.Context(), m, base, op))
		receive(t, entered)
	}
	// All five callbacks must be running simultaneously; one additional ticket per lane fits.
	queuedQ := submitRoute(t, t.Context(), m, base)
	queuedB := submitBuild(t, t.Context(), m, base, op)
	if j, err := m.TryRebuild(t.Context(), base, op); !errors.Is(err, ErrBusy) || j.Done != nil {
		t.Fatalf("full build lane: ticket=%+v err=%v", j, err)
	}
	closed := make(chan bool, 4)
	for range cap(closed) {
		go func() { m.Close(); closed <- true }()
	}
	for range cap(closed) {
		receive(t, closed)
	}
	for _, j := range queries {
		if r := result(t, j); !errors.Is(r.Err, ErrQueryPanic) || !r.Matches(base, j.RequestID) || r.Path.Corridor != nil {
			t.Fatalf("active query: %+v", r)
		}
	}
	for _, j := range builds {
		if r := result(t, j); !errors.Is(r.Err, ErrBuildPanic) || r.Published != nil || r.RequestID != j.RequestID || r.Base != base {
			t.Fatalf("active build: %+v", r)
		}
	}
	if r := result(t, queuedQ); !errors.Is(r.Err, ErrClosed) || !r.Matches(base, queuedQ.RequestID) {
		t.Fatalf("queued query: %+v", r)
	}
	if r := result(t, queuedB); !errors.Is(r.Err, ErrClosed) || r.Published != nil || r.Base != base || r.RequestID != queuedB.RequestID || m.Pin() != base {
		t.Fatalf("queued build: %+v", r)
	}
}
