package navmanager

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

// Ticket is returned only on acceptance. Done buffers exactly one result and
// then closes. Discarding a ticket or never reading Done cannot stall a worker.
type Ticket[T any] struct {
	RequestID uint64
	Done      <-chan T
}

// RouteResult carries the exact submitted snapshot, including on query errors.
// Path's slices belong to this result. A failed/cancelled query has an empty Path.
type RouteResult struct {
	Snapshot  *Snapshot
	RequestID uint64
	Path      navasset.RouteResult
	Err       error
}

// Matches verifies the publication identity and latest request number for the
// unit, against the caller's pinned tick (not the global current publication).
// Check Err separately before applying Path.
func (r RouteResult) Matches(tick *Snapshot, latestRequestID uint64) bool {
	return tick != nil && r.Snapshot == tick && latestRequestID != 0 && r.RequestID == latestRequestID
}

// QueryTiming uses monotonic wall time, not CPU time. Dispatch includes admission, queue and worker setup; Search is the actual call.
type QueryTiming struct {
	End              time.Time
	Dispatch, Search time.Duration
}

// TryRoute queues a value-only request against s. It never waits for capacity.
// The worker passes a context combining caller and manager shutdown cancellation
// into navigation projection/search/reconstruction. Cancelled results carry no path.
func (m *Manager) TryRoute(ctx context.Context, s *Snapshot, start, goal navasset.Vec3, verticalTolerance float64) (Ticket[RouteResult], error) {
	if s == nil || s.domain != m.domain {
		return Ticket[RouteResult]{}, ErrInvalidSnapshot
	}
	if ctx == nil {
		return Ticket[RouteResult]{}, ErrInvalidRequest
	}
	var sent time.Time
	if m.observeQuery != nil {
		sent = time.Now()
	}
	return submit(m, ctx, m.queries.jobs, func(ctx context.Context, id uint64) RouteResult {
		r := RouteResult{Snapshot: s, RequestID: id}
		if r.Err = m.interrupted(ctx); r.Err == nil {
			var startAt time.Time
			if m.observeQuery != nil {
				startAt = time.Now()
			}
			r.Path, r.Err = m.search(s, ctx, start, goal, verticalTolerance)
			if m.observeQuery != nil {
				endAt := time.Now()
				m.observeQuery(QueryTiming{End: endAt, Dispatch: startAt.Sub(sent), Search: endAt.Sub(startAt)})
			}
			if err := m.interrupted(ctx); err != nil {
				r.Err = err
			}
			if r.Err != nil {
				r.Path = navasset.RouteResult{}
			}
		}
		return r
	}, func(id uint64, p any) RouteResult {
		return RouteResult{Snapshot: s, RequestID: id, Err: fmt.Errorf("%w: %v", ErrQueryPanic, p)}
	})
}

func (m *Manager) interrupted(ctx context.Context) error {
	if m.current.Load().final != nil {
		return ErrClosed
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

type job func(worker context.Context)

// core 池只接纳固定数量的消费循环；业务 ticket 始终进同一个有界 FIFO，
// 不会因为某个哈希分片忙而在其他 worker 空闲时拒绝请求。
type cpuLane struct {
	jobs chan job
	pool *worker.Pool[drainLoop]
}

type drainLoop func()

func (drainLoop) OnRelease() {}
func (d drainLoop) run()     { d() }

func newLane(name string, capacity int) cpuLane {
	return cpuLane{jobs: make(chan job, capacity), pool: worker.NewPool(
		worker.PoolConfig{Name: name, WorkerNum: 1, QueueCap: 1}, drainLoop.run)}
}

func (l cpuLane) start(life context.Context, n int) error {
	drain := drainLoop(func() {
		ctx, cancel := context.WithCancel(life)
		defer cancel()
		for run := range l.jobs {
			run(ctx)
		}
	})
	l.pool.Start()
	// 复用池自带的一个 worker，其余 n-1 个循环也只在启动时注册，由 Stop 等待。
	if err := l.pool.TryDispatch(0, drain); err != nil {
		return err
	}
	for i := 1; i < n; i++ {
		if err := l.pool.TryGo(drain, drainLoop.run); err != nil {
			return err
		}
	}
	return nil
}

// Serialize the send with closing the channels. A failed admission consumes no
// ID and creates no goroutine. All expensive work is done by a worker, unlocked.
func submit[T any](m *Manager, ctx context.Context, queue chan<- job, work func(context.Context, uint64) T, onPanic func(uint64, any) T) (Ticket[T], error) {
	m.gate.Lock()
	defer m.gate.Unlock()
	var none Ticket[T]
	if err := m.interrupted(ctx); err != nil {
		return none, err
	}
	if m.lastID == math.MaxUint64 {
		return none, ErrOverflow
	}
	id := m.lastID + 1
	done := make(chan T, 1)
	select {
	case queue <- func(worker context.Context) {
		// 在每张 ticket 边界恢复，而不是让池恢复整个消费循环。失败结果必须
		// 保留提交身份，并丢弃 panic 前得到的路径或未发布的候选。
		var result T
		defer func() {
			if p := recover(); p != nil {
				result = onPanic(id, p)
			}
			done <- result
			close(done)
		}()
		// No per-job waiting goroutine. The parent contributes its deadline,
		// values and cause. The worker's cancellation callback is only armed
		// for an active job, and deregistered before moving on to the next.
		runCtx := ctx
		if worker.Err() == nil && ctx.Err() == nil {
			active, cancel := context.WithCancelCause(ctx)
			stop := context.AfterFunc(worker, func() { cancel(ErrClosed) })
			defer func() { stop(); cancel(nil) }()
			runCtx = active
		}
		result = work(runCtx, id)
	}:
		m.lastID = id
		return Ticket[T]{RequestID: id, Done: done}, nil
	default:
		return none, ErrBusy
	}
}
