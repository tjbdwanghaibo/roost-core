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
	if out, err := l.Restore(c); err == nil || len(out) != 0 {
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
	if _, err := l.Restore(p); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("ordinary reader got recovery", err)
	}
	dlReject(t, l, c, wire.DeliveryMessage{Kind: wire.DeliveryReady, Meta: wire.DeliveryMeta{Epoch: c.Epoch, Cursor: 3}}, ErrUnauthorized)
	out, err := l.Restore(c)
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
	if len(out) != 2 {
		t.Fatal(out)
	}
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
