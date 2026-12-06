package saga

import (
	"fmt"
	"time"
)

// DispatchWindow is the coordinator's finite receipt evidence about one operation, not one attempt. Until pins the
// original horizon: even increasing retention later cannot bring a receipt back.
// New receipts pin this finite horizon in the storage clock domain too.
type DispatchWindow struct {
	First time.Time `json:"first"`
	Until time.Time `json:"until"`
}

func (w DispatchWindow) limit(retention time.Duration) time.Time {
	if w.First.IsZero() { // issued by a legacy writer: historical retention unknown
		return time.Time{}
	}
	limit := w.First.UTC().Add(retention)
	if !w.Until.IsZero() && w.Until.Before(limit) {
		return w.Until
	}
	return limit
}

// A v4 state without the new entry is NOT evidence of a first dispatch. An
// issued v4 operation is either still open or has a tombstone (planTransition).
// Its historical retention is unknown, even if CreatedAt is recent. Conversely
// an operation that is neither open nor closed has never been issued, even if
// some *other* operation in this lifecycle was issued a long time ago.
func (s *sagaState) priorDispatch(op string) (DispatchWindow, bool) {
	if w, ok := s.Dispatches[op]; ok {
		return w, true
	}
	_, closed := s.Ops[op]
	if closed || openOperation(s.Record) == op {
		return DispatchWindow{}, true
	}
	return DispatchWindow{}, false
}

// operatorUnsafe runs only for a state-changing operator request. Do not
// abandon an unresolved hold for another direction, or reopen a previously
// issued target without coverage of its retry budget (the existing RR-A rule).
func (s *sagaState) operatorUnsafe(target Record, def Definition, now time.Time, retention time.Duration) bool {
	if s.Record.ReceiptHold != "" {
		return true
	}
	op := currentOperation(s.Record)
	unsettled := openOperation(s.Record) == op || (s.Record.Status == StatusManualRequired && s.Ops[op].Closure == OperationAbandoned)
	if op != currentOperation(target) && unsettled {
		w, _ := s.priorDispatch(op)
		step, ok := stepFor(s.Record, def)
		if !ok || !w.covers(now.Add(step.Timeout), step.Timeout, retention) {
			return true
		}
	}
	w, issued := s.priorDispatch(currentOperation(target))
	if !issued {
		return false
	}
	step, ok := stepFor(target, def)
	return !ok || now.Add(step.RetryWindow()).After(w.limit(retention)) || !w.covers(now.Add(step.Timeout), step.Timeout, retention)
}

// Drop the waiting-only IDs, not the operation's position, last attempt or
// dispatch history. The existing abandoned-operation transition still admits
// late results, but ManualRequired doesn't run timers or automatically undo.
func receiptHold(record Record, w DispatchWindow, now time.Time) Record {
	after := record.Clone()
	after.Version++
	after.Status, after.UpdatedAt, after.NextRunAt = StatusManualRequired, now, time.Time{}
	after.CommandID, after.OperationKey = "", ""
	after.ReceiptHold = currentOperation(record)
	window := "unknown historical receipt window"
	if !w.First.IsZero() {
		window = fmt.Sprintf("first dispatch %s, receipt horizon %s", w.First.Format(time.RFC3339Nano), w.Until.Format(time.RFC3339Nano))
	}
	after.LastError = fmt.Sprintf("step receipt window cannot cover redelivery: operation %s, incarnation %d, attempt %d, %s; reconciliation required", after.ReceiptHold, record.Incarnation, record.Attempt, window)
	return after
}

// Reserve one signed attempt duration for clock differences between the TTL /
// prune authority and an executing worker. R >= 2W leaves room for a full
// planned retry window W. Both deadlines are exclusive: equality is covered.
func (w DispatchWindow) covers(deadline time.Time, timeout, retention time.Duration) bool {
	return !w.First.IsZero() && timeout > 0 && !deadline.Add(timeout).After(w.limit(retention))
}

// A shorter setting on a different run must not prune an already promised
// receipt. Both stores use millisecond dates; round *up*, never shorten the
// promise by serializing it. Replaying a receipt doesn't extend its lifetime.
func (c Command) receiptExpiry(at time.Time, retention time.Duration) time.Time {
	end := at.Add(retention)
	if w := c.ReceiptWindow; w.Until.After(end) {
		end = w.Until
	}
	return end.Add(time.Millisecond - time.Nanosecond).UTC().Truncate(time.Millisecond)
}

func (c Command) receiptUnsafe(retention time.Duration) bool {
	w := c.ReceiptWindow
	// Even a signed first attempt may already have executed. Missing window:
	// replay only, including when the caller hands the inbox a detached command.
	return w.Until.IsZero() || w.First.After(c.CreatedAt) || !w.covers(c.DeadlineAt, c.DeadlineAt.Sub(c.CreatedAt), retention)
}
