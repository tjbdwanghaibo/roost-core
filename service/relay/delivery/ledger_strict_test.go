package delivery

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func dlReject(t *testing.T, l *Ledger, a Actor, m wire.DeliveryMessage, want error) {
	t.Helper()
	before, err := l.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	out, err := l.Handle(a, m)
	if !errors.Is(err, want) || len(out) != 0 {
		t.Fatalf("kind %d: got %+v, %v; want %v", m.Kind, out, err, want)
	}
	after, err := l.MarshalBinary()
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("a refused operation changed the durable image", err)
	}
}
func dlWant(t *testing.T, out []Output, slot uint32, code string, n uint64) {
	t.Helper()
	for _, o := range out {
		if o.Slot == slot && o.Message.Kind == wire.DeliveryReceipt && o.Message.Meta.Code == code && o.Message.Meta.Cursor == n {
			return
		}
	}
	t.Fatalf("missing receipt %q(%d) to %d: %+v", code, n, slot, out)
}
func dlEvent(id, stream string) wire.DeliveryMeta {
	return wire.DeliveryMeta{Request: id, Stream: stream, Msg: 202}
}
func dlClone(t *testing.T, l *Ledger) *Ledger {
	t.Helper()
	b, err := l.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	copy := NewLedger()
	if err := copy.UnmarshalBinary(b); err != nil {
		t.Fatal(err)
	}
	return copy
}

func TestLedgerStrictIdentityVerdictsAndRetries(t *testing.T) {
	s := []Seat{{1, "captain", true}, {2, "left", true}, {3, "right", true}}
	h, p, q := dlActor(1, s...), dlActor(2, s...), dlActor(3, s...)
	l := NewLedger()
	intent := wire.DeliveryMeta{Request: "shot", Msg: 101, Generation: 1}
	for _, a := range []Actor{p, q} {
		out := dlRun(t, l, a, wire.DeliveryIntent, intent, "kick")
		dlWant(t, out, a.Slot, "admitted", 0)
		if len(out) != 2 || out[1].Slot != 0 || out[1].Message.Meta.From != a.Slot {
			t.Fatalf("incorrect authority route: %+v", out)
		}
	}
	intent.Generation = 9
	out := dlRun(t, l, p, wire.DeliveryIntent, intent, "kick")
	if len(out) != 1 {
		t.Fatal("duplicate intent forwarded")
	}
	dlWant(t, out, 2, "admitted", 0)
	dlReject(t, l, p, wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: intent, Body: []byte("kick harder")}, ErrInvalid)
	e := dlEvent("verdict", "play")
	e.Ref, e.From = "shot", 2
	out = dlRun(t, l, h, wire.DeliveryEvent, e, "scored")
	dlWant(t, out, 1, "committed", 1)
	dlWant(t, out, 2, "committed", 0)
	for _, slot := range []uint32{2, 3} {
		var events int
		for _, o := range out {
			if o.Slot == slot && o.Message.Kind == wire.DeliveryEvent && o.Message.Meta.Cursor == 1 && o.Message.Meta.From == 2 && o.Message.Meta.Ref == "shot" {
				events++
			}
		}
		if events != 1 {
			t.Fatal("missing or duplicate recipient", slot, out)
		}
	}
	dlWant(t, dlRun(t, l, p, wire.DeliveryQuery, wire.DeliveryMeta{Request: "shot"}, ""), 2, "committed", 0)
	dlWant(t, dlRun(t, l, p, wire.DeliveryQuery, wire.DeliveryMeta{Request: "verdict"}, ""), 2, "unknown", 0)
	dlWant(t, dlRun(t, l, q, wire.DeliveryQuery, wire.DeliveryMeta{Request: "shot"}, ""), 3, "admitted", 0)
	bad := e
	bad.Request = "second-verdict"
	dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: bad}, ErrInvalid)
	dlRun(t, l, h, wire.DeliveryRejectIntent, wire.DeliveryMeta{From: 3, Ref: "shot"}, "")
	dlWant(t, dlRun(t, l, q, wire.DeliveryIntent, intent, "kick"), 3, "rejected", 0)
	dlRun(t, l, h, wire.DeliveryRejectIntent, wire.DeliveryMeta{From: 3, Ref: "shot"}, "")
	l.Revoke(2)
	h = dlActor(1, s[0], s[2])
	h.Epoch = 2
	e.Generation = 22
	out = dlRun(t, l, h, wire.DeliveryEvent, e, "scored")
	if len(out) != 1 || l.Tail != 1 {
		t.Fatal("retry after revoked reference/new term executed again", out, l.Tail)
	}
	dlWant(t, out, 1, "committed", 1)
	e.Target, e.Epoch = 3, h.Epoch
	dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: e, Body: []byte("scored")}, ErrInvalid)
}

func TestLedgerPerSeatInterleaveAndScopedRevocation(t *testing.T) {
	s := []Seat{{1, "host", true}, {2, "A", true}, {3, "B", false}, {4, "C", true}}
	h := dlActor(1, s...)
	l := NewLedger()
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "red", Slots: []uint32{2, 3, 3}}, "")
	e := dlEvent("private", "tactics")
	e.Group = "red"
	out := dlRun(t, l, h, wire.DeliveryEvent, e, "secret-1")
	if len(out) != 2 || out[1].Slot != 2 {
		t.Fatal(out)
	}
	pub := dlEvent("start", "public")
	dlRun(t, l, h, wire.DeliveryEvent, pub, "start")
	direct := dlEvent("note", "public")
	direct.Target = 2
	out = dlRun(t, l, h, wire.DeliveryEvent, direct, "only A")
	if out[1].Message.Meta.Cursor != 2 || out[1].Slot != 2 {
		t.Fatal(out)
	}
	dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "red", Slots: []uint32{2, 500}}}, ErrInvalid)
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "red", Slots: []uint32{2, 4}}, "")
	s[2].Online = true
	b := dlActor(3, s...)
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{}, "")
	if len(out) != 1 || out[0].Message.Meta.Stream != "public" {
		t.Fatal("revoked stream disclosed in discovery", out)
	}
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics"}, "")
	dlWant(t, out, 3, "gap", 0)
	out = dlRun(t, l, dlActor(4, s...), wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics"}, "")
	dlWant(t, out, 4, "gap", 0)
	e.Request = "private2"
	dlRun(t, l, h, wire.DeliveryEvent, e, "secret-2")
	out = dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "red", Slots: []uint32{2, 3, 4}}, "")
	dlWant(t, out, 3, "reset", 1)
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{}, "")
	if len(out) != 1 || out[0].Message.Meta.Stream != "public" {
		t.Fatal("rejoin restored private debt", out)
	}
	// This seat is authorized again but no new event is owed. Discovery cannot
	// supply this floor; a known-stream Resume must reveal only the reset.
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics"}, "")
	dlWant(t, out, 3, "reset", 1)
	if len(out) != 1 || len(out[0].Message.Body) != 0 {
		t.Fatal("old subscription replayed before a new event", out)
	}
	e.Request = "private3"
	dlRun(t, l, h, wire.DeliveryEvent, e, "secret-3")
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics"}, "")
	dlWant(t, out, 3, "reset", 1)
	if len(out) != 1 {
		t.Fatal(out)
	}
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics", Cursor: 1}, "")
	if len(out) != 2 || string(out[0].Message.Body) != "secret-3" || out[0].Message.Meta.Cursor != 2 {
		t.Fatal(out)
	}
	out = dlRun(t, l, dlActor(2, s...), wire.DeliveryResume, wire.DeliveryMeta{Stream: "tactics"}, "")
	if len(out) != 4 || string(out[0].Message.Body) != "secret-1" || string(out[1].Message.Body) != "secret-2" {
		t.Fatal("retained seat lost unrelated obligations", out)
	}
	out = dlRun(t, l, b, wire.DeliveryResume, wire.DeliveryMeta{Stream: "public"}, "")
	if len(out) != 2 || string(out[0].Message.Body) != "start" || out[0].Message.Meta.Cursor != 1 {
		t.Fatal(out)
	}
}

func TestLedgerRecoveryCheckpointTailAndPendingAfterReady(t *testing.T) {
	s := []Seat{{1, "old", true}, {2, "next", true}, {3, "member", true}}
	l := NewLedger()
	h := dlActor(1, s...)
	p := dlActor(3, s...)
	c := dlActor(2, s...)
	c.Candidate = true
	c.Epoch = 1
	if out, err := l.Restore(c, 0, 0); err == nil || len(out) != 0 {
		t.Fatal("offered without checkpoint")
	}
	for i := 1; i <= 2; i++ {
		e := dlEvent(fmt.Sprintf("e%d", i), "play")
		dlRun(t, l, h, wire.DeliveryEvent, e, "before cp")
	}
	dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Meta: wire.DeliveryMeta{Cursor: 1}, Body: []byte("misaligned")}, ErrInvalid)
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 2}, "game-at-two")
	e := dlEvent("hidden", "private")
	e.Target = 3
	dlRun(t, l, h, wire.DeliveryEvent, e, "authority only, not candidate's seat debt")
	dlRun(t, l, p, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "private", Cursor: 1}, "")
	dlRun(t, l, p, wire.DeliveryIntent, wire.DeliveryMeta{Request: "i-one", Msg: 101}, "one")
	dlRun(t, l, p, wire.DeliveryIntent, wire.DeliveryMeta{Request: "i-two", Msg: 101}, "two")
	l = dlClone(t, l)
	if _, err := l.Restore(p, 0, 0); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("ordinary reader got recovery", err)
	}
	dlReject(t, l, c, wire.DeliveryMessage{Kind: wire.DeliveryReady, Meta: wire.DeliveryMeta{Epoch: c.Epoch, Cursor: 3}}, ErrUnauthorized)
	out, err := l.Restore(c, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].Message.Kind != wire.DeliveryCheckpoint || out[0].Message.Meta.Cursor != 2 || string(out[0].Message.Body) != "game-at-two" || out[1].Message.Meta.Stream != authorityStream || out[1].Message.Meta.Code != "private" || out[1].Message.Meta.Cursor != 3 {
		t.Fatalf("recovery not only checkpoint+tail+boundary: %+v", out)
	}
	dlWant(t, out, 2, "caught_up", 3)
	for _, o := range out {
		if o.Slot != c.Slot || o.Message.Meta.Epoch != 1 {
			t.Fatal("authority exposure outside the offer", o)
		}
	}
	// The offer is never a durable permission token. A restored runtime must
	// offer again before even this correctly authenticated candidate can Ready.
	paused := dlClone(t, l)
	dlReject(t, paused, c, wire.DeliveryMessage{Kind: wire.DeliveryReady, Meta: wire.DeliveryMeta{Epoch: 1, Cursor: 3}}, ErrUnauthorized)
	dlReject(t, l, c, wire.DeliveryMessage{Kind: wire.DeliveryReady, Meta: wire.DeliveryMeta{Epoch: 1, Cursor: 2}}, ErrUnauthorized)
	dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: dlEvent("stale", "play")}, ErrUnauthorized)
	out = dlRun(t, l, c, wire.DeliveryReady, wire.DeliveryMeta{Cursor: 3}, "")
	if len(out) != 3 {
		t.Fatal(out)
	}
	dlWant(t, out[:1], 2, "reset", 2) // 新房主当成员时欠的 play 流 1、2 两条不再是义务
	out = out[1:]
	for i, name := range []string{"i-one", "i-two"} {
		m := out[i].Message
		if out[i].Slot != 2 || m.Kind != wire.DeliveryIntent || m.Meta.Request != name || m.Meta.Epoch != 1 || m.Meta.From != 3 {
			t.Fatal("wrong pending after grant", out)
		}
	}
	c.Host, c.Candidate = true, false
	e = dlEvent("on-new-host", "play")
	e.From, e.Ref = 3, "i-one"
	dlRun(t, l, c, wire.DeliveryEvent, e, "decided")
	dlRun(t, l, c, wire.DeliveryRejectIntent, wire.DeliveryMeta{From: 3, Ref: "i-two"}, "")
	p.Epoch = 1
	dlWant(t, dlRun(t, l, p, wire.DeliveryQuery, wire.DeliveryMeta{Request: "i-one"}, ""), 3, "committed", 0)
	dlWant(t, dlRun(t, l, p, wire.DeliveryQuery, wire.DeliveryMeta{Request: "i-two"}, ""), 3, "rejected", 0)
}

func TestLedgerSharedBodyCheckpointDoesNotTrimUnackedDebt(t *testing.T) {
	s := []Seat{{1, "host", true}, {2, "fast", true}, {3, "slow", true}}
	l := NewLedger()
	h := dlActor(1, s...)
	e := dlEvent("r", "play")
	body := []byte("authoritative")
	out, err := l.Handle(h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: e, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	body[0] = '!'
	if len(out) != 3 || string(out[1].Message.Body) != "authoritative" || &out[1].Message.Body[0] != &out[2].Message.Body[0] {
		t.Fatal("input aliased or broadcast body duplicated")
	}
	dlRun(t, l, dlActor(2, s...), wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 1}, "")
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 1}, "full at 1")
	if len(l.Events) != 1 || l.Events[1].Debts != 1 {
		t.Fatal(l.Events)
	}
	l = dlClone(t, l)
	out = dlRun(t, l, dlActor(3, s...), wire.DeliveryResume, wire.DeliveryMeta{Stream: "play"}, "")
	if len(out) != 2 || string(out[0].Message.Body) != "authoritative" {
		t.Fatal("checkpoint impersonated application", out)
	}
	dlRun(t, l, dlActor(3, s...), wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 1}, "")
	if len(l.Events) != 0 {
		t.Fatal("discharged body retained")
	}
	out = dlRun(t, l, h, wire.DeliveryEvent, e, "authoritative")
	if len(out) != 1 {
		t.Fatal(out)
	}
	dlWant(t, out, 1, "committed", 1)
}

func TestLedgerRevokeSeatEndsPendingButKeepsRetryIdentity(t *testing.T) {
	s := []Seat{{1, "h", true}, {2, "same", true}}
	l := NewLedger()
	h := dlActor(1, s...)
	m := wire.DeliveryMeta{Request: "i", Msg: 10}
	dlRun(t, l, dlActor(2, s...), wire.DeliveryIntent, m, "same request")
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "g", Slots: []uint32{2}}, "")
	e := dlEvent("r", "s")
	e.Group = "g"
	dlRun(t, l, h, wire.DeliveryEvent, e, "data")
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 1}, "cp")
	l.Revoke(2)
	l.Revoke(2)
	s[1].Slot = 3
	a := dlActor(3, s...)
	out := dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{}, "")
	if len(out) != 0 || len(l.Readers) != 0 || len(l.Groups) != 0 || len(l.Events) != 0 {
		t.Fatal("retained old membership", out)
	}
	out = dlRun(t, l, a, wire.DeliveryIntent, m, "same request")
	if len(out) != 1 {
		t.Fatal(out)
	}
	dlWant(t, out, 3, "rejected", 0)
	b1, _ := l.MarshalBinary()
	cl := dlClone(t, l)
	b2, _ := cl.MarshalBinary()
	if !reflect.DeepEqual(b1, b2) {
		t.Fatal("image not deterministic")
	}
}

// 恢复流分页时 Ready 的围栏不放松：追平边界只跟在读到 Tail 的那一页后面，之前候选不能 Ready；候选在恢复流上
// Resume 会从给定游标重放，重放没到 Tail 就撤回此前的边界。普通成员读不到恢复流，范围外的游标得到
// gap(检查点游标) 且不改变已经给出的边界。
func TestLedgerRecoveryTailPagesKeepReadyFence(t *testing.T) {
	s := []Seat{{1, "old", true}, {2, "next", true}, {3, "member", true}}
	l := NewLedger()
	h, p, c := dlActor(1, s...), dlActor(3, s...), dlActor(2, s...)
	c.Candidate, c.Epoch = true, 1
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{}, "game-at-zero")
	const tail = 40
	for i := 1; i <= tail; i++ {
		dlRun(t, l, h, wire.DeliveryEvent, dlEvent(fmt.Sprintf("e%d", i), "play"), "turn")
	}
	ready := wire.DeliveryMessage{Kind: wire.DeliveryReady, Meta: wire.DeliveryMeta{Epoch: 1, Cursor: tail}}
	page := func(out []Output, from, to uint64, boundary bool) {
		t.Helper()
		want := int(to - from + 1)
		if boundary {
			want++
		}
		if len(out) != want {
			t.Fatalf("page %d..%d boundary=%v: %d outputs %+v", from, to, boundary, len(out), out)
		}
		for i := from; i <= to; i++ {
			m := out[i-from].Message
			if m.Kind != wire.DeliveryEvent || m.Meta.Stream != authorityStream || m.Meta.Code != "play" || m.Meta.Cursor != i || m.Meta.Epoch != 1 {
				t.Fatalf("page %d..%d entry %d: %+v", from, to, i, m.Meta)
			}
		}
		if boundary {
			dlWant(t, out[len(out)-1:], c.Slot, "caught_up", tail)
		}
	}
	out, err := l.Restore(c, 10, 1<<20)
	if err != nil || len(out) != 11 || out[0].Message.Kind != wire.DeliveryCheckpoint {
		t.Fatalf("first page: %+v %v", out, err)
	}
	page(out[1:], 1, 10, false)
	dlReject(t, l, c, ready, ErrUnauthorized)
	if out, err = l.RestoreTail(c, 10, 30, 1<<20); err != nil {
		t.Fatal(err)
	}
	page(out, 11, tail, true)

	// 候选从更早的游标续读：一页没读到 Tail，此前的边界作废。
	page(dlRun(t, l, c, wire.DeliveryResume, wire.DeliveryMeta{Stream: authorityStream, Cursor: 5}, ""), 6, 21, false)
	dlReject(t, l, c, ready, ErrUnauthorized)
	if out, err = l.RestoreTail(c, 21, 100, 1); err != nil {
		t.Fatal(err)
	}
	page(out, 22, 22, false) // 字节上限再小，一页也至少前进一条
	page(dlRun(t, l, c, wire.DeliveryResume, wire.DeliveryMeta{Stream: authorityStream, Cursor: 30}, ""), 31, tail, true)

	out = dlRun(t, l, c, wire.DeliveryResume, wire.DeliveryMeta{Stream: authorityStream, Cursor: tail + 1}, "")
	if len(out) != 1 || out[0].Message.Meta.Stream != authorityStream {
		t.Fatalf("resume past the tail: %+v", out)
	}
	dlWant(t, out, c.Slot, "gap", 0)
	p.Epoch = 1
	dlReject(t, l, p, wire.DeliveryMessage{Kind: wire.DeliveryResume, Meta: wire.DeliveryMeta{Epoch: 1, Stream: authorityStream}}, ErrUnauthorized)
	dlReject(t, l, p, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Epoch: 1, Stream: authorityStream, Cursor: 1}}, ErrInvalid)
	dlRun(t, l, c, wire.DeliveryReady, wire.DeliveryMeta{Cursor: tail}, "")
}

// 请求 ID 的去重表整房共用、不回收。一个成员只能用完自己的份额：它被拒绝之后，别的成员照常提交意图，
// 房主照常提交事件；它没被裁决的意图也只占自己的待决份额。用完份额不改变已有 ID 的裁决。
func TestLedgerMemberExhaustsOnlyItsOwnRequestShare(t *testing.T) {
	s := []Seat{{1, "host", true}, {2, "noisy", true}, {3, "quiet", true}}
	h, noisy, quiet := dlActor(1, s...), dlActor(2, s...), dlActor(3, s...)
	intent := func(l *Ledger, a Actor, id string) error {
		_, err := l.Handle(a, wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Request: id, Msg: 101}, Body: []byte("press")})
		return err
	}
	flood := func(l *Ledger, decide bool) int {
		t.Helper()
		for n := 0; n <= maxRequests; n++ {
			id := fmt.Sprint("n", n)
			if err := intent(l, noisy, id); err != nil {
				if !errors.Is(err, ErrCapacity) || n == 0 {
					t.Fatalf("intent %d: %v", n, err)
				}
				return n
			}
			if decide {
				dlRun(t, l, h, wire.DeliveryRejectIntent, wire.DeliveryMeta{From: 2, Ref: id}, "")
			}
		}
		t.Fatal("one member was never refused")
		return 0
	}
	for _, decide := range []bool{true, false} {
		l := NewLedger()
		n := flood(l, decide)
		if err := intent(l, quiet, "q1"); err != nil {
			t.Fatalf("decided=%v: after one member used up its share (%d intents), another member's intent: %v", decide, n, err)
		}
		if _, err := l.Handle(h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: dlEvent("host-turn", "play"), Body: []byte("turn")}); err != nil {
			t.Fatalf("decided=%v: after one member used up its share (%d intents), the host's commit: %v", decide, n, err)
		}
		want := "admitted"
		if decide {
			want = "rejected"
		}
		dlWant(t, dlRun(t, l, noisy, wire.DeliveryQuery, wire.DeliveryMeta{Request: "n0"}, ""), 2, want, 0)
		if err := intent(l, noisy, "n0"); err != nil {
			t.Fatalf("decided=%v: retry of a known ID refused after the share ran out: %v", decide, err)
		}
		dlClone(t, l)
	}
}

// 候选在检查点和权威尾部上追平、Ready 成为房主后，它当成员时还欠着的席位流事件不再是交付义务：权威状态里
// 都有了。这些欠账在 Ready 时结束，不再占它的欠账字节、不再挡住检查点裁剪事件；它在这些流上得到 reset 边界，
// 迟到的旧确认也回答这个边界，以后再当成员时从边界之后接着收。
func TestLedgerPromotedHostHasNoLeftoverSeatDebts(t *testing.T) {
	s := []Seat{{1, "old", true}, {2, "next", true}}
	l := NewLedger()
	h, c := dlActor(1, s...), dlActor(2, s...)
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{}, "game-at-zero")
	for i := 1; i <= 5; i++ {
		dlRun(t, l, h, wire.DeliveryEvent, dlEvent(fmt.Sprintf("e%d", i), "play"), "turn")
	}
	dlRun(t, l, c, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 2}, "") // 还欠 3、4、5
	c.Candidate, c.Epoch = true, 1
	if _, err := l.Restore(c, 0, 0); err != nil {
		t.Fatal(err)
	}
	granted := dlRun(t, l, c, wire.DeliveryReady, wire.DeliveryMeta{Cursor: 5}, "")
	c.Host, c.Candidate = true, false
	dlRun(t, l, c, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 5}, "game-at-five")
	if r := l.Readers[2]; len(l.Events) != 0 || r == nil || r.Bytes != 0 {
		t.Fatalf("the promoted host still holds its old seat debts: %d events kept past the checkpoint, reader %+v", len(l.Events), r)
	}
	dlWant(t, granted, 2, "reset", 5)
	late := dlRun(t, l, c, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 3}, "")
	dlWant(t, late, 2, "reset", 5)
	l = dlClone(t, l)
	// 再降为成员：新事件从边界之后接着编号。
	h.Epoch, h.Host, h.Candidate = 2, false, true
	if _, err := l.Restore(h, 0, 0); err != nil {
		t.Fatal(err)
	}
	dlRun(t, l, h, wire.DeliveryReady, wire.DeliveryMeta{Cursor: 5}, "")
	h.Host, h.Candidate, c.Host, c.Epoch = true, false, false, 2
	out := dlRun(t, l, h, wire.DeliveryEvent, dlEvent("e6", "play"), "turn")
	if len(out) != 2 || out[1].Slot != 2 || out[1].Message.Meta.Cursor != 6 {
		t.Fatalf("seat stream after returning to member: %+v", out)
	}
}
