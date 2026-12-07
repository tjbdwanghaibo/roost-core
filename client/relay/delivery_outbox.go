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
// returns ErrOutboxBusy instead of waiting behind a blocked socket. For unqueued
// operations that depend on order, serialize producers, Flush, then call the captured handle.
// A queued request is not a write; a write is not a commit. Keep the original business IDs and
// immutable command data in gameplay's own ledger for queries/recovery across reconnects or crashes.
//
// 入队时就拒绝句柄在本地必定发不出去的发布（过大、角色不允许、句柄已过期），返回句柄自己的错误，不占队列。
// 所以 Flush 的失败只剩两种，对这条句柄都是终局：写 socket 失败（连接随即关闭）、连接或任期已经换了。
// 失败后的队列不会自己恢复：按 FailedRequest 核对队头，Close，在新连接 / 新任期的句柄上新建 Outbox，
// 由玩法账本按原 ID 重新入队。
//
// mu 只保护队列状态，不跨网络写持有：写 socket 期间 writing 为 true，入队、Flush、Retry 返回 ErrOutboxBusy，
// 查询与 Close 立即返回。
type DeliveryOutbox struct {
	mu                sync.Mutex
	opts              OutboxOptions
	write             func(uint8, wire.DeliveryMeta, []byte) error
	admissible        func(uint8, wire.DeliveryMeta, int) error // 句柄的本地结论；nil 时不查
	frames            []outboxFrame
	bytes             int
	requests          map[string]bool // false: never attempted; true: written or result unknown
	timer             *time.Timer
	armed             uint64 // 发送时钟的代次：到期回调凭它确认自己还是当前这一次
	failure           error
	closed            bool
	writing           bool   // 队头正在锁外写 socket；此时只有 Close 能动 frames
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
		q.admissible = d.admissible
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
	q.armed++
	clock := q.armed
	q.timer = time.AfterFunc(q.opts.Interval, func() { _ = q.flush(clock, false) })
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
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrOutboxClosed
	}
	// Do not turn callers blocked behind a slow socket into a second, unbounded queue.
	if q.writing {
		return ErrOutboxBusy
	}
	if q.failure != nil {
		return q.failure
	}
	if err := validatePublication(kind, m, len(body)); err != nil {
		return err
	}
	// 发不出去的发布不能进队列：它会成为一个丢不掉的队头，把后面的发布全部挡住。
	if q.admissible != nil {
		if err := q.admissible(kind, m, len(body)); err != nil {
			return err
		}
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

// flush 依次写出队列。clock 非 0 表示由那一次发送时钟触发：时钟已被取消或被别的 Flush 接手时什么都不做。
// retry 为 true 时先清掉上一次的失败。每一帧都在锁外写，写的期间 writing 挡住入队和别的 Flush；
// Close 可以在写的中途放弃队列，这次写回来后不再动它。
func (q *DeliveryOutbox) flush(clock uint64, retry bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if clock != 0 && (q.timer == nil || q.armed != clock) {
		return nil
	}
	q.stopLocked()
	if q.closed {
		return ErrOutboxClosed
	}
	if q.writing {
		return ErrOutboxBusy
	}
	if retry {
		q.failure = nil
	}
	if q.failure != nil {
		return q.failure
	}
	q.writing = true
	defer func() { q.writing = false }()
	for len(q.frames) > 0 {
		m := q.frames[0].m
		if m.Meta.Request != "" {
			q.requests[m.Meta.Request] = true
		}
		q.mu.Unlock()
		err := q.write(m.Kind, m.Meta, m.Body)
		q.mu.Lock()
		if q.closed {
			if err == nil {
				err = ErrOutboxClosed
			}
			return err
		}
		if err != nil {
			q.failure = err
			return err
		}
		q.removeLocked(0)
	}
	return nil
}

// Flush writes in surviving sample order. On error the attempted head (possibly delivered) AND
// untouched suffix stay charged and frozen. Later Flush/timer calls do not retry them.
// 另一处 Flush（含发送时钟）正在写 socket 时返回 ErrOutboxBusy，不等它。
func (q *DeliveryOutbox) Flush() error { return q.flush(0, false) }

// Retry 清掉上一次的失败，在原句柄上重发同一个队头并继续写后缀；先核对结果未知的 ID。它不换请求 ID，
// 也不会把队列带到新的连接或任期：真实连接上写失败即断开，原句柄此后只会返回过期或写错误，所以断线、
// 换任期之后不要等 Retry 成功，按类型说明另建 Outbox。
func (q *DeliveryOutbox) Retry() error { return q.flush(0, true) }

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
// 结果可能在写 socket 的调用返回之前就到了：此时只释放 ID，队头仍由那次写收尾。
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
// 不等正在进行的 socket 写：那一帧可能已经发出，写回来后队列不再被改动。
func (q *DeliveryOutbox) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopLocked()
	q.closed = true
	q.frames = nil
	q.bytes = 0
	clear(q.requests)
}
