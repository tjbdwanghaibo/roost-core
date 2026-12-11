package navmanager

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

func TestParallelPinnedQueriesAndIndependentCAS(t *testing.T) {
	ctx := t.Context()
	entered := make(chan *Snapshot, 2)
	release := make(chan struct{})
	var searches atomic.Int32
	m := manager(t, Options{QueryWorkers: 2, QueryQueue: 1}, func(s *Snapshot, c context.Context, a, b navasset.Vec3, dy float64) (navasset.RouteResult, error) {
		searches.Add(1)
		entered <- s
		select {
		case <-c.Done():
			return navasset.RouteResult{}, c.Err()
		case <-release:
		}
		return s.RouteContext(c, a, b, dy)
	})
	tick := m.Pin()
	q1 := submitRoute(t, ctx, m, tick)
	if receive(t, entered) != tick {
		t.Fatal("wrong map")
	}
	q2 := submitRoute(t, ctx, m, tick)
	if receive(t, entered) != tick {
		t.Fatal("queries not concurrent or wrong map")
	}
	queued, cancel := context.WithCancelCause(ctx)
	q3 := submitRoute(t, queued, m, tick)
	if j, e := m.TryRoute(ctx, tick, p, p, 0); !errors.Is(e, ErrBusy) || j.Done != nil {
		t.Fatal(e)
	}
	cause := errors.New("unit despawned")
	cancel(cause)
	started, finish := make(chan bool, 1), make(chan struct{})
	newMesh := mesh(t, 2)
	update := submitBuild(t, ctx, m, tick, func(c context.Context, _ *Snapshot) (Candidate, error) {
		started <- true
		select {
		case <-c.Done():
			return Candidate{}, c.Err()
		case <-finish:
		}
		return Candidate{Mesh: newMesh}, nil
	})
	receive(t, started)
	// Force contention on admission. Neither publication nor pinned reads nor
	// already accepted queries may require the lifecycle gate to finish.
	m.gate.Lock()
	defer m.gate.Unlock()
	close(finish)
	n := result(t, update)
	if n.Err != nil || m.Pin() != n.Published {
		t.Fatal(n)
	}
	corridor(t, m.Pin(), 2)
	corridor(t, tick, 1)
	close(release)
	for _, j := range []Ticket[RouteResult]{q1, q2} {
		r := result(t, j)
		if r.Err != nil || !r.Matches(tick, j.RequestID) || r.Matches(m.Pin(), j.RequestID) || len(r.Path.Corridor) != 1 || r.Path.Corridor[0] != 1 {
			t.Fatal(r)
		}
	}
	r := result(t, q3)
	if !errors.Is(r.Err, cause) || searches.Load() != 2 || r.Path.Corridor != nil {
		t.Fatal(r)
	}
}

func TestBuildBackpressureCancellationAndUnobservedResults(t *testing.T) {
	m := manager(t, Options{BuildWorkers: 1, BuildQueue: 1}, nil)
	base := m.Pin()
	ctx := t.Context()
	running, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	entered := make(chan bool, 1)
	one := submitBuild(t, running, m, base, func(ctx context.Context, s *Snapshot) (Candidate, error) {
		entered <- true
		<-ctx.Done()
		return Candidate{Mesh: s.Mesh()}, nil
	})
	receive(t, entered)
	var calls atomic.Int32
	queued, cancel := context.WithCancel(ctx)
	ignored := submitBuild(t, queued, m, base, func(context.Context, *Snapshot) (Candidate, error) { calls.Add(1); return Candidate{}, nil })
	cancel()
	if j, e := m.TryRebuild(ctx, base, fixed(Candidate{})); !errors.Is(e, ErrBusy) || j.Done != nil {
		t.Fatal(e)
	}
	// The build pool is stopped at the barrier; queries are still served.
	if r := result(t, submitRoute(t, ctx, m, base)); r.Err != nil {
		t.Fatal(r)
	}
	cancelRun()
	if r := result(t, one); !errors.Is(r.Err, context.Canceled) || r.Published != nil {
		t.Fatal(r)
	}
	// Do not consume the queued completion until after shutdown. Delivery must
	// not stall the worker even if the client goes away.
	m.Close()
	if r := result(t, ignored); !(errors.Is(r.Err, context.Canceled) || errors.Is(r.Err, ErrClosed)) || r.Published != nil || calls.Load() != 0 || m.Pin() != base {
		t.Fatal(r)
	}
}

func TestConcurrentCloseCutoffCompletionAndActiveSearchCancellation(t *testing.T) {
	ctx := t.Context()
	qentered, qCancelled, bentered, bCancelled := make(chan bool, 1), make(chan bool, 1), make(chan bool, 1), make(chan bool, 1)
	m := manager(t, Options{QueryWorkers: 1, BuildWorkers: 1}, func(_ *Snapshot, c context.Context, _, _ navasset.Vec3, _ float64) (navasset.RouteResult, error) {
		qentered <- true
		<-c.Done()
		qCancelled <- true
		return navasset.RouteResult{Corridor: []int{999}}, nil
	})
	tick := m.Pin()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	var queuedBuilds atomic.Int32
	q := submitRoute(t, ctx, m, tick)
	receive(t, qentered)
	b := submitBuild(t, ctx, m, tick, func(c context.Context, s *Snapshot) (Candidate, error) {
		bentered <- true
		<-c.Done()
		bCancelled <- true
		<-gate
		return Candidate{Mesh: s.Mesh()}, nil
	})
	receive(t, bentered)
	// Deliberately leave every result channel unread during Close.
	q2 := submitRoute(t, ctx, m, tick)
	b2 := submitBuild(t, ctx, m, tick, func(context.Context, *Snapshot) (Candidate, error) { queuedBuilds.Add(1); return Candidate{}, nil })
	closed := make(chan bool, 4)
	for range 4 {
		go func() { m.Close(); closed <- true }()
	}
	receive(t, qCancelled)
	receive(t, bCancelled)
	if j, e := m.TryRoute(ctx, tick, p, p, 0); !errors.Is(e, ErrClosed) || j.Done != nil {
		t.Fatal(e)
	}
	if j, e := m.TryRebuild(ctx, tick, fixed(Candidate{})); !errors.Is(e, ErrClosed) || j.Done != nil {
		t.Fatal(e)
	}
	select {
	case <-closed:
		t.Fatal("Close returned with a live callback")
	default:
	}
	release()
	for range 4 {
		receive(t, closed)
	}
	for _, j := range []Ticket[RouteResult]{q, q2} {
		r := result(t, j)
		if !errors.Is(r.Err, ErrClosed) || !r.Matches(tick, j.RequestID) || r.Path.Corridor != nil {
			t.Fatal(r)
		}
	}
	for _, j := range []Ticket[BuildResult]{b, b2} {
		r := result(t, j)
		if !errors.Is(r.Err, ErrClosed) || r.Base != tick || r.Published != nil || r.RequestID != j.RequestID {
			t.Fatal(r)
		}
	}
	if queuedBuilds.Load() != 0 || m.Pin() != tick {
		t.Fatal("work started or published after close")
	}
	corridor(t, tick, 1)
}

func TestCallerCancelsAnActiveRouteAndDoesNotStarveNext(t *testing.T) {
	entered := make(chan bool, 1)
	var calls atomic.Int64
	m := manager(t, Options{QueryWorkers: 1}, func(s *Snapshot, c context.Context, a, b navasset.Vec3, dy float64) (navasset.RouteResult, error) {
		if calls.Add(1) == 1 {
			entered <- true
			<-c.Done()
			return navasset.RouteResult{Corridor: []int{17}}, c.Err()
		}
		return s.RouteContext(c, a, b, dy)
	})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tick := m.Pin()
	q := submitRoute(t, ctx, m, tick)
	receive(t, entered)
	q2 := submitRoute(t, t.Context(), m, tick)
	cause := errors.New("goal replaced")
	cancel(cause)
	if r := result(t, q); !errors.Is(r.Err, cause) || r.Path.Corridor != nil {
		t.Fatal(r)
	}
	if r := result(t, q2); r.Err != nil || r.Path.Corridor[0] != 1 {
		t.Fatal(r)
	}
}

func TestConcurrentAdmissionsRaceClose(t *testing.T) {
	// Race many senders against channel closure, with tiny queues. Check each
	// accepted request to distinguish intentional backpressure from lost jobs.
	for range 8 {
		m := manager(t, Options{QueryWorkers: 2, BuildWorkers: 2, QueryQueue: 3, BuildQueue: 3}, nil)
		base := m.Pin()
		start := make(chan struct{})
		var all sync.WaitGroup
		var queries [16]Ticket[RouteResult]
		var builds [16]Ticket[BuildResult]
		for i := range 32 {
			all.Go(func() {
				<-start
				if i%2 == 0 {
					j, e := m.TryRoute(t.Context(), base, p, p, 0)
					if e == nil {
						queries[i/2] = j
					} else if !errors.Is(e, ErrClosed) && !errors.Is(e, ErrBusy) {
						t.Error(e)
					}
				} else {
					j, e := m.TryRebuild(t.Context(), base, fixed(Candidate{Mesh: base.Mesh()}))
					if e == nil {
						builds[i/2] = j
					} else if !errors.Is(e, ErrClosed) && !errors.Is(e, ErrBusy) {
						t.Error(e)
					}
				}
			})
		}
		all.Go(func() { <-start; m.Close() })
		close(start)
		all.Wait()
		for _, j := range queries {
			if j.Done != nil {
				if r := result(t, j); r.Err != nil && !errors.Is(r.Err, ErrClosed) {
					t.Error(r.Err)
				}
			}
		}
		for _, j := range builds {
			if j.Done != nil {
				if r := result(t, j); r.Err != nil && !errors.Is(r.Err, ErrConflict) && !errors.Is(r.Err, ErrClosed) {
					t.Error(r.Err)
				}
			}
		}
		pinned := m.Pin()
		if pinned.Revision() != 1 && pinned.Revision() != 2 {
			t.Fatal("more than one candidate won", pinned.Revision())
		}
		corridor(t, pinned, 1)
	}
}

func TestUninitializedPin(t *testing.T) {
	var m *Manager
	if m.Pin() != nil || new(Manager).Pin() != nil {
		t.Fatal("uninitialized manager unexpectedly has map")
	}
}
