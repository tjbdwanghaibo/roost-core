package relay

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func outboxOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func ballMeta(v uint64) wire.DeliveryMeta {
	return wire.DeliveryMeta{Msg: 203, Stream: "play", Key: "ball:7:1/pose", Version: v}
}

// Exercise the real Delivery bound writer and decode the actual 86 envelopes, not just enqueue counters.
func TestDeliveryOutboxWireAndTerm(t *testing.T) {
	p, d := dlPair(t, Options{}, true, nil)
	q, err := NewDeliveryOutbox(d, OutboxOptions{})
	outboxOK(t, err)
	defer q.Close()
	old := ballMeta(99)
	old.Epoch = d.Epoch() + 1
	if err := q.PublishLatest(old, nil); !errors.Is(err, ErrDeliveryStale) {
		t.Fatalf("explicit stale fence accepted: %v", err)
	}
	for i := 1; i <= 12; i++ {
		b := []byte{byte(i)}
		outboxOK(t, q.PublishLatest(ballMeta(uint64(i)), b))
		b[0] = 0
	}
	for _, id := range []string{"shot-1", "shot-2"} {
		outboxOK(t, q.CommitEvent(wire.DeliveryMeta{Request: id, Msg: 202, Stream: "play", Ref: "intent-" + id, From: 2}, []byte(id)))
	}
	p.barrier() // no sampling call wrote the socket
	outboxOK(t, q.Flush())
	pos := p.up(wire.DeliveryLatest)
	if pos.Meta.Version != 12 || !bytes.Equal(pos.Body, []byte{12}) {
		t.Fatal(pos)
	}
	for _, id := range []string{"shot-1", "shot-2"} {
		e := p.up(wire.DeliveryEvent)
		if e.Meta.Request != id || string(e.Body) != id || e.Meta.From != 2 || e.Meta.Ref != "intent-"+id {
			t.Fatal(e)
		}
	}
	p.barrier()
	if n, b, ids := q.Pending(); n != 0 || b != 0 || ids != 2 {
		t.Fatal(n, b, ids)
	}
	outboxOK(t, q.PublishLatest(ballMeta(13), nil))
	p.epoch = 8
	p.control(wire.RelayOpHostChanged, 2, wire.EncodeRelayHostChanged(wire.RelayHostChanged{Epoch: p.epoch, Account: "next"}))
	if m := p.up(wire.DeliveryResume).Meta; m.Stream != "" || m.Cursor != 0 {
		t.Fatal("demoted host did not rediscover as a reader", m)
	}
	p.barrier()
	if err := q.Flush(); !errors.Is(err, ErrDeliveryStale) {
		t.Fatalf("old term: %v", err)
	}
	p.barrier()
}

// Outbox 只为一条连接、一个任期排队。它的句柄在本地必定拒绝的发布——信封超过单帧或基线上限、带上任期后
// 元数据超长、角色不允许、句柄已过期——在接纳时就要拒绝，并且不占队列和请求 ID。这类队头多数没有请求 ID，
// Settle 丢不掉，Retry 只会再得到同一个本地错误；放进队列就把后面的发布永久挡住。
func TestDeliveryOutboxRefusesWhatItsHandleCannotSend(t *testing.T) {
	const frame = 64 << 10 // Options 的缺省 DL1 帧上限
	p, d := dlPair(t, Options{}, true, nil)
	q, err := NewDeliveryOutbox(d, OutboxOptions{})
	outboxOK(t, err)
	defer q.Close()
	delta := ballMeta(2)
	delta.Base = 1
	admitted := q.PublishDelta(delta, make([]byte, frame)) // Delta 不能分片
	behind := q.PublishLatest(ballMeta(3), []byte{3})
	flushed := q.Flush()
	if !errors.Is(admitted, wire.ErrPacketTooBig) {
		n, _, _ := q.Pending()
		t.Fatalf("an unsendable delta was queued (admission err=%v); then Flush=%v, Retry=%v, FailedRequest=%q, and %d frames are stuck", admitted, flushed, q.Retry(), q.FailedRequest(), n)
	}
	outboxOK(t, behind)
	outboxOK(t, flushed)
	if m := p.up(wire.DeliveryLatest); m.Meta.Version != 3 {
		t.Fatal(m)
	}
	want := func(what string, err, target error) {
		t.Helper()
		if !errors.Is(err, target) {
			t.Fatalf("%s: admission returned %v, want %v", what, err, target)
		}
	}
	want("oversize event", q.CommitEvent(wire.DeliveryMeta{Request: "big", Stream: "play", Msg: 202}, make([]byte, frame)), wire.ErrPacketTooBig)
	want("baseline above the protocol cap", q.PublishLatest(ballMeta(4), make([]byte, wire.DeliveryMaxAssembly)), wire.ErrPacketTooBig)
	// 元数据不带任期时恰好放得下，句柄加上 epoch / generation 后超过 4096 字节。
	// 文本字段各有 128 字节的上限，撑不到这个大小；能撑到的只有组的席位表。
	wide := make([]uint32, wire.DeliveryMaxSlots)
	for i := range wide {
		wide[i] = math.MaxUint32 - uint32(i)
	}
	for ; ; wide = wide[1:] {
		if _, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "g", Slots: wide}}); err == nil {
			break
		}
	}
	want("metadata that only overflows with the fence", q.SetGroup("g", wide), wire.ErrInvalidPacket)
	want("intent from the host", q.SubmitIntent("i", 101, nil), ErrDeliveryMode)
	if n, b, ids := q.Pending(); n != 0 || b != 0 || ids != 0 {
		t.Fatalf("refused publications left a reservation: frames=%d bytes=%d ids=%d", n, b, ids)
	}
	// 被拒的请求 ID 没有被占用；单帧放不下但不超过基线上限的 Latest 仍然接纳，分片发出。
	outboxOK(t, q.CommitEvent(wire.DeliveryMeta{Request: "big", Stream: "play", Msg: 202}, []byte("fits")))
	big := bytes.Repeat([]byte{9}, frame)
	outboxOK(t, q.PublishLatest(ballMeta(6), big))
	outboxOK(t, q.Flush())
	if e := p.up(wire.DeliveryEvent); e.Meta.Request != "big" {
		t.Fatal(e)
	}
	var assembler wire.DeliveryAssembler
	for {
		pkt := dlTake(t, p.packets)
		if pkt.MsgID != wire.RelayOpDeliveryChunkUp {
			t.Fatalf("expected a chunked baseline: %+v", pkt.MsgID)
		}
		full, err := assembler.Push(pkt.Payload, 0, time.Now())
		outboxOK(t, err)
		if full != nil {
			if m, err := wire.DecodeDelivery(full); err != nil || m.Meta.Version != 6 || !bytes.Equal(m.Body, big) {
				t.Fatal("wrong baseline", err)
			}
			break
		}
	}
	// 成员的句柄不能排房主才能发的操作；任期变了之后旧句柄的队列不再接纳。
	p2, member := dlPair(t, Options{}, false, nil)
	mq, err := NewDeliveryOutbox(member, OutboxOptions{})
	outboxOK(t, err)
	defer mq.Close()
	want("group change from a member", mq.SetGroup("g", []uint32{2}), ErrNotRoomHost)
	want("event from a member", mq.CommitEvent(wire.DeliveryMeta{Request: "e", Stream: "play", Msg: 202}, nil), ErrNotRoomHost)
	outboxOK(t, mq.SubmitIntent("i", 101, nil))
	outboxOK(t, mq.Flush())
	p2.up(wire.DeliveryIntent)
	p2.control(wire.RelayOpYouAreMember, 2, wire.EncodeRelayEpoch(p2.epoch)) // 同一 epoch，新的角色序号
	p2.barrier()
	want("publication on a superseded handle", mq.SubmitIntent("j", 101, nil), ErrDeliveryStale)
}

// 写 socket 可能卡到写超时。卡住期间入队明确返回 ErrOutboxBusy；查询、Settle、再次 Flush 和 Close 都不等
// 这次写：Outbox 自己的锁不跨网络写持有。
func TestDeliveryOutboxBlockedWriteDoesNotHoldTheQueue(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	ambiguous := errors.New("partial transport write")
	q, e := newDeliveryOutbox(func(_ uint8, _ wire.DeliveryMeta, _ []byte) error { close(entered); <-release; return ambiguous }, OutboxOptions{})
	outboxOK(t, e)
	outboxOK(t, q.SubmitIntent("one", 101, []byte{1}))
	outboxOK(t, q.SubmitIntent("two", 101, []byte{2}))
	first := make(chan error, 1)
	go func() { first <- q.Flush() }()
	dlTake(t, entered)
	type view struct {
		frames, ids      int
		failure, busy    error
		failed           string
		queued, settled  bool
		admission, again error
	}
	seen := make(chan view, 1)
	go func() {
		var v view
		v.frames, _, v.ids = q.Pending()
		v.failure, v.failed = q.Failure(), q.FailedRequest()
		v.admission = q.PublishLatest(ballMeta(2), nil)
		v.busy, v.again = q.Flush(), q.Retry()
		// 队头已经写过，它的终局结果可以先于写调用返回而到达；还没写到的 ID 不能结算。
		v.queued, v.settled = q.Settle("two"), q.Settle("one")
		q.Close()
		seen <- v
	}()
	var v view
	select {
	case v = <-seen:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("Pending / Failure / Flush / Close waited behind a blocked socket write")
	}
	busy := errors.Is(v.admission, ErrOutboxBusy) && errors.Is(v.busy, ErrOutboxBusy) && errors.Is(v.again, ErrOutboxBusy)
	if v.frames != 2 || v.ids != 2 || v.failure != nil || v.failed != "" || !busy || v.queued || !v.settled {
		t.Fatalf("view during the write: %+v", v)
	}
	close(release)
	if err := dlTake(t, first); err != ambiguous {
		t.Fatalf("the interrupted Flush must still report its own write: %v", err)
	}
	if n, b, ids := q.Pending(); n != 0 || b != 0 || ids != 0 {
		t.Fatal("Close during a write did not abandon the queue", n, b, ids)
	}
	if err := q.Flush(); !errors.Is(err, ErrOutboxClosed) {
		t.Fatal(err)
	}
}

// 真实连接上写失败就断开，句柄从此作废：失败后的队列不会自己恢复，Retry 只是再次在原句柄上尝试，
// 既不会写出后缀，也不会把队列带到新连接上。出口是核对队头的 ID 后 Settle，再 Close，在新句柄上新建队列。
func TestDeliveryOutboxWriteFailureEndsItsHandle(t *testing.T) {
	c := NewClient(nil, Options{})
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	broken := errors.New("connection reset")
	var attempts int
	d := dlResumeWriter(t, c, dlResumeConn{a, func([]byte) (int, error) { attempts++; return 0, broken }})
	q, err := NewDeliveryOutbox(d, OutboxOptions{})
	outboxOK(t, err)
	defer q.Close()
	outboxOK(t, q.SubmitIntent("shot", 101, []byte{1}))
	outboxOK(t, q.PublishLatest(ballMeta(1), nil))
	if err := q.Flush(); !errors.Is(err, broken) || q.FailedRequest() != "shot" || attempts != 1 {
		t.Fatalf("first failure: %v, head %q, attempts %d", err, q.FailedRequest(), attempts)
	}
	if err := q.Retry(); err == nil || q.Failure() == nil || q.FailedRequest() != "shot" {
		t.Fatalf("Retry on a dead connection: %v", err)
	}
	// 重连之后是另一条连接：旧队列不能把队头或后缀写到它上面。
	x, y := net.Pipe()
	t.Cleanup(func() { _ = x.Close(); _ = y.Close() })
	fresh := 0
	next := dlResumeWriter(t, c, dlResumeConn{x, func(p []byte) (int, error) { fresh++; return len(p), nil }})
	if err := q.Retry(); !errors.Is(err, ErrDeliveryStale) || fresh != 0 {
		t.Fatalf("old queue reached the new connection: err=%v writes=%d", err, fresh)
	}
	if !q.Settle("shot") {
		t.Fatal("cannot settle the reconciled head")
	}
	if err := q.Flush(); !errors.Is(err, ErrDeliveryStale) || fresh != 0 {
		t.Fatalf("suffix crossed connections: err=%v writes=%d", err, fresh)
	}
	q.Close()
	nq, err := NewDeliveryOutbox(next, OutboxOptions{})
	outboxOK(t, err)
	defer nq.Close()
	outboxOK(t, nq.PublishLatest(ballMeta(1), nil))
	if err := nq.Flush(); err != nil || fresh != 1 {
		t.Fatalf("new queue on the new handle: err=%v writes=%d", err, fresh)
	}
}

func TestDeliveryOutboxIntervalsAndClock(t *testing.T) {
	var seen []string
	q, e := newDeliveryOutbox(func(k uint8, m wire.DeliveryMeta, b []byte) error {
		switch k {
		case wire.DeliveryGroup:
			seen = append(seen, fmt.Sprintf("group%v", m.Slots))
		case wire.DeliveryEvent:
			seen = append(seen, m.Request)
		default:
			seen = append(seen, fmt.Sprintf("%d/%s/%d/%d/%d", k, m.Group, m.Target, m.Version, m.After))
		}
		return nil
	}, OutboxOptions{})
	outboxOK(t, e)
	defer q.Close()
	pose := func(v, after uint64, g string, target uint32) {
		m := ballMeta(v)
		m.After = after
		m.Group = g
		m.Target = target
		outboxOK(t, q.PublishLatest(m, nil))
	}
	pose(1, 0, "g", 0)
	pose(3, 0, "g", 0)
	pose(2, 0, "g", 0)
	pose(4, 0, "", 2)
	pose(5, 1, "", 2) // after 不同的两份不能互相覆盖；after 只配单席
	pose(6, 1, "", 2)
	pose(7, 0, "g", 0)
	slots := []uint32{2, 3}
	outboxOK(t, q.SetGroup("g", slots))
	slots[0] = 99
	pose(8, 0, "g", 0)
	d := ballMeta(9)
	d.Group = "g"
	d.Base = 8
	outboxOK(t, q.PublishDelta(d, nil))
	pose(10, 0, "g", 0)
	outboxOK(t, q.CommitEvent(wire.DeliveryMeta{Request: "shot", Stream: "play", Msg: 202}, nil))
	pose(11, 0, "g", 0)
	pose(12, 0, "g", 0)
	outboxOK(t, q.Flush())
	want := []string{"3/g/0/3/0", "3//2/4/0", "3//2/6/1", "3/g/0/7/0", "group[2 3]", "3/g/0/8/0", "4/g/0/9/0", "3/g/0/10/0", "shot", "3/g/0/12/0"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatal(seen, want)
	}
	// A stopped producer never has to supply another sample to trigger the send clock.
	ch := make(chan uint64, 1)
	clock, e := newDeliveryOutbox(func(_ uint8, m wire.DeliveryMeta, _ []byte) error { ch <- m.Version; return nil }, OutboxOptions{Interval: time.Millisecond})
	outboxOK(t, e)
	defer clock.Close()
	outboxOK(t, clock.PublishLatest(ballMeta(99), nil))
	if dlTake(t, ch) != 99 {
		t.Fatal("trailing sample")
	}
}

func TestDeliveryOutboxBlockedWriterBackpressure(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	ambiguous := errors.New("partial transport write")
	q, e := newDeliveryOutbox(func(_ uint8, _ wire.DeliveryMeta, _ []byte) error { close(entered); <-release; return ambiguous }, OutboxOptions{MaxFrames: 1})
	outboxOK(t, e)
	outboxOK(t, q.SubmitIntent("one", 101, []byte{1}))
	_, size, _ := q.Pending()
	go func() { done <- q.Flush() }()
	dlTake(t, entered)
	refused := make(chan error, 1)
	go func() { refused <- q.SubmitIntent("two", 101, []byte{2}) }()
	var err error
	select {
	case err = <-refused:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("admission blocked behind writer")
	}
	close(release)
	if !errors.Is(err, ErrOutboxBusy) || dlTake(t, done) != ambiguous {
		t.Fatal("not explicit backpressure / unknown head", err)
	}
	if n, b, ids := q.Pending(); n != 1 || b != size || ids != 1 {
		t.Fatal("head lost its reservation", n, b, ids)
	}
	q.Close()
}

func TestDeliveryOutboxBoundedFailureAndReconcile(t *testing.T) {
	failure := errors.New("ambiguous partial write")
	for _, settle := range []bool{false, true} {
		t.Run(fmt.Sprintf("settle=%t", settle), func(t *testing.T) {
			var attempts []string
			var fail = true
			q, e := newDeliveryOutbox(func(k uint8, m wire.DeliveryMeta, b []byte) error {
				attempts = append(attempts, m.Request+":"+string(b))
				if fail && m.Request == "b" {
					return failure
				}
				return nil
			}, OutboxOptions{MaxFrames: 3, MaxRequests: 3})
			outboxOK(t, e)
			defer q.Close()
			put := func(id string) error { b := []byte(id); e := q.SubmitIntent(id, 1, b); b[0] = 0; return e }
			outboxOK(t, put("a"))
			outboxOK(t, put("b"))
			outboxOK(t, put("c"))
			if !errors.Is(put("d"), ErrOutboxFull) || q.Settle("c") {
				t.Fatal("admission/early settle")
			}
			if err := q.Flush(); err != failure || q.Failure() != failure || q.FailedRequest() != "b" {
				t.Fatal(err)
			}
			if q.Flush() != failure || q.Settle("c") {
				t.Fatal("clock retried/skipped head")
			}
			if n, b, ids := q.Pending(); n != 2 || b <= 0 || ids != 3 {
				t.Fatal(n, b, ids)
			}
			fail = false
			want := []string{"a:a", "b:b"}
			if settle {
				if !q.Settle("b") {
					t.Fatal("cannot settle attempted head")
				}
				outboxOK(t, q.Flush())
			} else {
				outboxOK(t, q.Retry())
				want = append(want, "b:b")
			}
			want = append(want, "c:c")
			if !reflect.DeepEqual(attempts, want) {
				t.Fatal(attempts, want)
			}
			if !errors.Is(put("a"), ErrOutboxDuplicate) {
				t.Fatal("write was treated as terminal")
			}
			if !settle && !errors.Is(put("d"), ErrOutboxFull) {
				t.Fatal("unsettled ID bound")
			}
			if !q.Settle("a") {
				t.Fatal("missing attempted id")
			}
			outboxOK(t, put("d"))
		})
	}
	var version uint64
	q, e := newDeliveryOutbox(func(_ uint8, m wire.DeliveryMeta, _ []byte) error { version = m.Version; return nil }, OutboxOptions{MaxFrames: 1, MaxBytes: 200})
	outboxOK(t, e)
	defer q.Close()
	outboxOK(t, q.PublishLatest(ballMeta(1), nil))
	_, header, _ := q.Pending()
	outboxOK(t, q.PublishLatest(ballMeta(2), make([]byte, 200-header)))
	if _, b, _ := q.Pending(); b != 200 {
		t.Fatal("byte accounting", b)
	}
	if !errors.Is(q.PublishLatest(ballMeta(3), make([]byte, 201-header)), ErrOutboxFull) {
		t.Fatal("oversize replacement admitted")
	}
	outboxOK(t, q.Flush())
	if version != 2 {
		t.Fatal("oversize replacement damaged queued value")
	}
}
