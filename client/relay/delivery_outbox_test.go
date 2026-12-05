package relay

import (
	"bytes"
	"errors"
	"fmt"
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
	pose(5, 0, "g", 0)
	pose(6, 1, "g", 0)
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
	outboxOK(t, q.CommitEvent(wire.DeliveryMeta{Request: "shot", Msg: 202}, nil))
	pose(11, 0, "g", 0)
	pose(12, 0, "g", 0)
	outboxOK(t, q.Flush())
	want := []string{"3/g/0/3/0", "3//2/4/0", "3/g/0/5/0", "3/g/0/6/1", "3/g/0/7/0", "group[2 3]", "3/g/0/8/0", "4/g/0/9/0", "3/g/0/10/0", "shot", "3/g/0/12/0"}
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
