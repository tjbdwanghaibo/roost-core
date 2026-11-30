package worldtbs

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ClockWorker is the optional third worker role, for hosts without an existing serialized
// scheduler loop. A single goroutine receives explicit trusted logic-clock pulses, pops due
// active manifests and admits them to Engine. It neither owns a wall-clock ticker nor waits
// for a fight. Hosts already owning the scheduler loop may call Agenda.Dispatch directly.
type ClockWorker struct {
	mu      sync.Mutex
	closed  bool
	inbox   chan *Pulse
	stopped chan struct{}
}

var ErrClockBusy = errors.New("worldtbs: scheduler pulse queue full")
var ErrClockClosed = errors.New("worldtbs: scheduler closed")

type Pulse struct {
	now     int64
	done    chan struct{}
	results []DispatchResult
	err     error
}

// queueCap bounds waiting pulses; maxAdmissions bounds work for a pulse. A host may post
// the same logical time again to drain a large due cohort. No pulse is coalesced silently.
func NewClockWorker(a *Agenda, e *Engine, queueCap, maxAdmissions int) (*ClockWorker, error) {
	if a == nil || e == nil || queueCap < 1 || queueCap > 4096 || maxAdmissions < 1 || maxAdmissions > 4096 {
		return nil, errors.New("worldtbs: invalid scheduler configuration")
	}
	w := &ClockWorker{inbox: make(chan *Pulse, queueCap), stopped: make(chan struct{})}
	go func() {
		defer close(w.stopped)
		for p := range w.inbox {
			p.results, p.err = a.Dispatch(context.Background(), e, p.now, maxAdmissions)
			close(p.done)
		}
	}()
	return w, nil
}

// Post never blocks a caller for a battle or an admission. A successful post is a promise
// to service the pulse even when its caller times out waiting or initiates a graceful stop.
func (w *ClockWorker) Post(now int64) (*Pulse, error) {
	if w == nil || now < 0 {
		return nil, errors.New("worldtbs: invalid scheduler pulse")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.inbox == nil {
		return nil, ErrClockClosed
	}
	p := &Pulse{now: now, done: make(chan struct{})}
	select {
	case w.inbox <- p:
		return p, nil
	default:
		return nil, ErrClockBusy
	}
}

// Wait returns admission receipts, not battle outcomes. Check each receipt.Err and use its
// Run.Wait for combat. Timing out is retryable on the SAME pulse without resubmitting it.
func (p *Pulse) Wait(ctx context.Context) ([]DispatchResult, error) {
	if p == nil || p.done == nil || ctx == nil {
		return nil, errors.New("worldtbs: invalid pulse wait")
	}
	select {
	case <-p.done:
	default:
		select {
		case <-p.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return slices.Clone(p.results), p.err
}

// Close drains accepted pulses, then joins the scheduler. It does not own Engine or Store;
// orderly shutdown is ClockWorker.Close → Engine.Close → FileStore.Close.
func (w *ClockWorker) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.inbox == nil {
		w.mu.Unlock()
		return
	}
	if !w.closed {
		w.closed = true
		close(w.inbox)
	}
	w.mu.Unlock()
	<-w.stopped
}
