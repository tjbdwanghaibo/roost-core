package relay

import (
	"bytes"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

var (
	ErrOutboxFull      = errors.New("relay: DL1 outbox budget exhausted")
	ErrOutboxClosed    = errors.New("relay: DL1 outbox closed")
	ErrOutboxBusy      = errors.New("relay: DL1 outbox busy; publication not admitted")
	ErrOutboxDuplicate = errors.New("relay: DL1 request ID already queued or awaiting a terminal result")
)

// OutboxOptions bounds retained DL1 data, not TCP buffers. MaxBytes charges the encoded DL1
// header/metadata (before the handle adds epoch/generation) plus body, including the writing head.
// MaxRequests independently bounds IDs reserved at admission until explicitly settled. Zero limits
// select 128 frames, 4 MiB and 128 requests. Interval=0 uses the game's Flush clock exclusively.
type OutboxOptions struct {
	MaxFrames, MaxBytes, MaxRequests int
	Interval                         time.Duration
}

type outboxFrame struct {
	m    wire.DeliveryMessage
	size int
}

// DeliveryOutbox is an optional FIFO for ONE connection/term's game publications. Use one outbox
// per producer and route permission changes (SetGroup) through the same queue. On external
// revocation, abandon the old scope; don't flush old private data using a fresh grant. Admission
// returns ErrOutboxBusy instead of waiting behind another caller or a blocked socket. For unqueued
// operations that depend on order, serialize producers, Flush, then call the captured handle.
// A queued request is not a write; a write is not a commit. Keep the original business IDs and
// immutable command data in gameplay's own ledger for queries/recovery across reconnects or crashes.
type DeliveryOutbox struct {
	mu                sync.Mutex
	opts              OutboxOptions
	write             func(uint8, wire.DeliveryMeta, []byte) error
	frames            []outboxFrame
	bytes             int
	requests          map[string]bool // false: never attempted; true: written or result unknown
	timer             *time.Timer
	failure           error
	closed            bool
	epoch, generation uint64 // immutable even after reconnect
}

// NewDeliveryOutbox captures d itself, never a getter for the latest client/room. Obtain d from
// client.Delivery() once after Welcome (or from the authenticated callback). Close on teardown.
func NewDeliveryOutbox(d *Delivery, opts OutboxOptions) (*DeliveryOutbox, error) {
	if d == nil || d.c == nil || d.s == nil {
		return nil, ErrDeliveryStale
	}
	q, err := newDeliveryOutbox(d.send, opts)
	if err == nil {
		q.epoch, q.generation = d.Epoch(), d.Generation()
	}
	return q, err
}

func newDeliveryOutbox(write func(uint8, wire.DeliveryMeta, []byte) error, o OutboxOptions) (*DeliveryOutbox, error) {
	if o.MaxFrames < 0 || o.MaxBytes < 0 || o.MaxRequests < 0 || o.Interval < 0 {
		return nil, errors.New("relay: invalid DL1 outbox limits")
	}
	if o.MaxFrames == 0 {
		o.MaxFrames = 128
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = 4 << 20
	}
	if o.MaxRequests == 0 {
		o.MaxRequests = 128
	}
	return &DeliveryOutbox{opts: o, write: write, requests: make(map[string]bool)}, nil
}

func (q *DeliveryOutbox) armLocked() {
	if q.opts.Interval == 0 || q.timer != nil || q.closed || q.failure != nil || len(q.frames) == 0 {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(q.opts.Interval, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.timer == timer {
			q.timer = nil
			_ = q.flushLocked()
		}
	})
	q.timer = timer
}
func (q *DeliveryOutbox) stopLocked() {
	if q.timer != nil {
		q.timer.Stop()
		q.timer = nil
	}
}
func (q *DeliveryOutbox) removeLocked(i int) {
	q.bytes -= q.frames[i].size
	q.frames = slices.Delete(q.frames, i, i+1)
}
func (q *DeliveryOutbox) push(kind uint8, m wire.DeliveryMeta, body []byte) error {
	// Do not turn callers blocked behind a slow socket into a second, unbounded queue.
	if !q.mu.TryLock() {
		return ErrOutboxBusy
	}
	defer q.mu.Unlock()
	if q.closed {
		return ErrOutboxClosed
	}
	if q.failure != nil {
		return q.failure
	}
	if err := validatePublication(kind, m); err != nil {
		return err
	}
	if len(body) > q.opts.MaxBytes {
		return ErrOutboxFull
	}
	// Encode just the metadata before copying caller data. This both validates DL1 and bounds
	// temporary allocation on a rejected oversize command. Decode the tiny header to detach
	// strings/substrings and slots from caller-owned (potentially very large) backing arrays.
	header, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: m})
	if err != nil {
		return err
	}
	if len(header) > q.opts.MaxBytes-len(body) {
		return ErrOutboxFull
	}
	size := len(header) + len(body)
	replace := -1
	if kind == wire.DeliveryLatest {
		for i := len(q.frames) - 1; i >= 0; i-- {
			p := q.frames[i].m
			if p.Kind != kind {
				break
			}
			a := p.Meta
			if a.Msg != m.Msg || a.Stream != m.Stream || a.Key != m.Key {
				continue
			}
			if a.Target != m.Target || a.Group != m.Group {
				break
			}
			if m.Version <= a.Version {
				return nil
			}
			if a.After == m.After {
				replace = i
			}
			break
		}
	}
	occupied := q.bytes
	if replace >= 0 {
		occupied -= q.frames[replace].size
	} else if len(q.frames) >= q.opts.MaxFrames {
		return ErrOutboxFull
	}
	if size > q.opts.MaxBytes-occupied {
		return ErrOutboxFull
	}
	if m.Request != "" {
		if _, ok := q.requests[m.Request]; ok {
			return ErrOutboxDuplicate
		}
		if len(q.requests) >= q.opts.MaxRequests {
			return ErrOutboxFull
		}
	}
	owned, err := wire.DecodeDelivery(header)
	if err != nil {
		return err
	}
	owned.Body = bytes.Clone(body)
	if replace >= 0 {
		q.removeLocked(replace)
	} // keep surviving publications in sample order
	q.frames = append(q.frames, outboxFrame{owned, size})
	q.bytes += size
	if owned.Meta.Request != "" {
		q.requests[owned.Meta.Request] = false
	}
	q.armLocked()
	return nil
}

// PublishLatest admits a complete, independently applicable value. Key includes object generation
// and property family. Only stream/msg/key/target/group/after within the same FIFO interval match.
func (q *DeliveryOutbox) PublishLatest(m wire.DeliveryMeta, body []byte) error {
	return q.publish(wire.DeliveryLatest, m, body)
}
func (q *DeliveryOutbox) PublishDelta(m wire.DeliveryMeta, body []byte) error {
	return q.publish(wire.DeliveryDelta, m, body)
}
func (q *DeliveryOutbox) CommitEvent(m wire.DeliveryMeta, body []byte) error {
	return q.publish(wire.DeliveryEvent, m, body)
}

func (q *DeliveryOutbox) publish(kind uint8, m wire.DeliveryMeta, body []byte) error {
	// Never strip an explicit but stale fence from a DTO and accidentally re-authorize its data.
	if m.Epoch != 0 && m.Epoch != q.epoch || m.Generation != 0 && m.Generation != q.generation {
		return ErrDeliveryStale
	}
	m.Epoch, m.Generation = 0, 0 // actual writer adds and rechecks its captured fence
	if m.Cursor != 0 || m.Code != "" || m.TTL != 0 || len(m.Slots) != 0 {
		return wire.ErrInvalidPacket
	}
	if kind == wire.DeliveryEvent {
		if m.Key != "" || m.Version != 0 || m.Base != 0 || m.After != 0 {
			return wire.ErrInvalidPacket
		}
	} else if m.From != 0 || m.Ref != "" || m.Request != "" || kind == wire.DeliveryLatest && m.Base != 0 {
		return wire.ErrInvalidPacket
	}
	return q.push(kind, m, body)
}
func (q *DeliveryOutbox) SubmitIntent(id string, msg uint32, body []byte) error {
	return q.push(wire.DeliveryIntent, wire.DeliveryMeta{Request: id, Msg: msg}, body)
}
func (q *DeliveryOutbox) SetGroup(group string, slots []uint32) error {
	return q.push(wire.DeliveryGroup, wire.DeliveryMeta{Group: group, Slots: slots}, nil)
}

func (q *DeliveryOutbox) flushLocked() error {
	q.stopLocked()
	if q.closed {
		return ErrOutboxClosed
	}
	if q.failure != nil {
		return q.failure
	}
	for len(q.frames) > 0 {
		m := q.frames[0].m
		if m.Meta.Request != "" {
			q.requests[m.Meta.Request] = true
		}
		if err := q.write(m.Kind, m.Meta, m.Body); err != nil {
			q.failure = err
			return err
		}
		q.removeLocked(0)
	}
	return nil
}

// Flush writes in surviving sample order. On error the attempted head (possibly delivered) AND
// untouched suffix stay charged and frozen. Later Flush/timer calls do not retry them.
func (q *DeliveryOutbox) Flush() error { q.mu.Lock(); defer q.mu.Unlock(); return q.flushLocked() }

// Retry explicitly attempts the identical head and drains its suffix using the original handle.
// Reconcile unknown IDs first. Never use a fresh request ID or transfer this queue to a new term.
func (q *DeliveryOutbox) Retry() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.failure = nil
	return q.flushLocked()
}

// Failure reports the most recent unresolved write failure, including asynchronous clock failures.
func (q *DeliveryOutbox) Failure() error { q.mu.Lock(); defer q.mu.Unlock(); return q.failure }

// FailedRequest identifies the frozen, attempted business request to query (empty for a non-request head).
func (q *DeliveryOutbox) FailedRequest() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failure != nil && len(q.frames) > 0 {
		return q.frames[0].m.Meta.Request
	}
	return ""
}

// Pending includes the unknown head. Unsettled counts both queued and written request IDs.
func (q *DeliveryOutbox) Pending() (frames, bytes, unsettled int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames), q.bytes, len(q.requests)
}

// Settle releases an attempted ID ONLY after gameplay verifies a terminal result for it on the
// correct seat/room (e.g. committed/rejected, never a local write, timeout or admitted intent).
// If that result resolves the failed head, its suffix is unblocked without resending the head.
func (q *DeliveryOutbox) Settle(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.requests[id] {
		return false
	}
	delete(q.requests, id)
	if q.failure != nil && len(q.frames) > 0 && q.frames[0].m.Meta.Request == id {
		q.removeLocked(0)
		q.failure = nil
		q.armLocked()
	}
	return true
}

// Close explicitly abandons local scheduling (not a cancellation of anything already written).
// The application remains responsible for reconciling its business ledger by the original IDs.
func (q *DeliveryOutbox) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopLocked()
	q.closed = true
	q.frames = nil
	q.bytes = 0
	clear(q.requests)
}
