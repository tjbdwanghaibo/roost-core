package delivery

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func TestLedgerPagedCatchupPinsContiguousOfferedBoundary(t *testing.T) {
	seats := []Seat{{1, "host", true}, {2, "offline", false}}
	h := dlActor(1, seats...)
	l := NewLedger()
	for i := 1; i <= replayPageEvents+3; i++ {
		dlRun(t, l, h, wire.DeliveryEvent, dlEvent(fmt.Sprint(i), "moves"), fmt.Sprint(i))
	}
	seats[1].Online = true
	a := dlActor(2, seats...)
	dlReject(t, l, a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "moves", Cursor: 1}}, ErrInvalid)
	out := dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{Stream: "moves"}, "")
	if len(out) != replayPageEvents+1 {
		t.Fatal(len(out))
	}
	for i, o := range out[:len(out)-1] {
		if o.Message.Meta.Cursor != uint64(i+1) || string(o.Message.Body) != fmt.Sprint(i+1) {
			t.Fatal(out)
		}
	}
	dlWant(t, out, 2, "resume_page", replayPageEvents)
	dlReject(t, l, a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "moves", Cursor: replayPageEvents + 1}}, ErrInvalid)
	// Commit during replay: it belongs after the debt, never before the next page.
	out = dlRun(t, l, h, wire.DeliveryEvent, dlEvent("live", "moves"), "new")
	if len(out) != 1 {
		t.Fatal("live item bypassed catchup", out)
	}
	dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "moves", Cursor: replayPageEvents}, "")
	out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{Stream: "moves", Cursor: replayPageEvents}, "")
	if len(out) != 5 || out[0].Message.Meta.Cursor != replayPageEvents+1 || string(out[3].Message.Body) != "new" {
		t.Fatal(out)
	}
	dlWant(t, out, 2, "caught_up", replayPageEvents+4)
	out = dlRun(t, l, h, wire.DeliveryEvent, dlEvent("another", "moves"), "live again")
	if len(out) != 2 || out[1].Message.Meta.Cursor != replayPageEvents+5 {
		t.Fatal(out)
	}
}

func TestLedgerBudgetRefusalPreservesEveryPromise(t *testing.T) {
	l := NewLedger()
	s := []Seat{{1, "host", true}, {2, "slow", false}}
	h := dlActor(1, s...)
	body := bytes.Repeat([]byte{0x81}, 32<<10)
	n := 0
	for i := 1; i < 200; i++ {
		m := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: dlEvent(fmt.Sprint(i), "debt"), Body: body}
		before, _ := l.MarshalBinary()
		out, err := l.Handle(h, m)
		if err != nil {
			if !errors.Is(err, ErrCapacity) || len(out) != 0 {
				t.Fatal(err, out)
			}
			after, _ := l.MarshalBinary()
			if !bytes.Equal(before, after) {
				t.Fatal("capacity partially admitted event")
			}
			break
		}
		n++
	}
	if n == 0 || n == 199 {
		t.Fatal("no effective admission bound", n)
	}
	s[1].Online = true
	a := dlActor(2, s...)
	m := wire.DeliveryMeta{Stream: "debt"}
	for i := 1; i <= n; i++ {
		out := dlRun(t, l, a, wire.DeliveryResume, m, "")
		if len(out) != 2 || out[0].Message.Meta.Cursor != uint64(i) || !bytes.Equal(out[0].Message.Body, body) {
			t.Fatal("lost a promised large event", i)
		}
		m.Cursor++
		dlRun(t, l, a, wire.DeliveryApplied, m, "")
	}
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: uint64(n)}, "compact")
	dlRun(t, l, h, wire.DeliveryEvent, dlEvent("fits-after-ack", "debt"), "small")
}

func TestLedgerMalformedMetadataAndRolesAreAtomic(t *testing.T) {
	seats := []Seat{{1, "host", true}, {2, "user", true}}
	l := NewLedger()
	h, u := dlActor(1, seats...), dlActor(2, seats...)
	for _, tc := range []struct {
		a   Actor
		m   wire.DeliveryMessage
		err error
	}{
		{u, wire.DeliveryMessage{Kind: wire.DeliveryReceipt, Meta: wire.DeliveryMeta{Code: "committed"}}, ErrInvalid},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: dlEvent("forged", "play")}, ErrUnauthorized},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Request: "i", Target: 1, Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: "r", Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: "r", Stream: authorityStream, Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: "r", Stream: "s", Cursor: 2, Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: "r", Stream: "s", From: 2, Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: "r", Stream: "s", From: 2, Ref: "not-admitted", Msg: 1}}, ErrInvalid},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Request: "r", Msg: 1}}, ErrUnauthorized},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "g", Slots: []uint32{2}}}, ErrUnauthorized},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryResume, Meta: wire.DeliveryMeta{Cursor: 1}}, ErrInvalid},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryResume, Meta: wire.DeliveryMeta{Stream: "s"}, Body: []byte("not metadata")}, ErrInvalid},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "s", Cursor: 1}}, ErrInvalid},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Body: []byte("forged")}, ErrUnauthorized},
		{h, wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint}, ErrInvalid},
		{u, wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: "x", Epoch: 2}}, ErrUnauthorized},
		{dlActor(2, Seat{1, "host", true}, Seat{2, "off", false}), wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: "x"}}, ErrUnauthorized},
	} {
		dlReject(t, l, tc.a, tc.m, tc.err)
	}
}

func TestLedgerImageRejectsTornOrInconsistentStateAtomically(t *testing.T) {
	s := []Seat{{1, "host", true}, {2, "peer", true}}
	l := NewLedger()
	h := dlActor(1, s...)
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{}, "cp")
	dlRun(t, l, h, wire.DeliveryEvent, dlEvent("one", "s"), "data")
	original, _ := l.MarshalBinary()
	dst := dlClone(t, l)
	seal := func(payload string) []byte {
		sum := sha256.Sum256([]byte(payload))
		return append(append([]byte(ledgerMagic), sum[:]...), []byte(payload)...)
	}
	badHash := bytes.Clone(original)
	badHash[len(badHash)-1] ^= 1
	bad := [][]byte{nil, original[:12], badHash, seal(`null`), seal(`{"tail":18446744073709551615}`), seal(`{"tail":1,"tail":1}`), seal(`{"futureSchema":true}`)}
	for _, breakImage := range []func(*Ledger){func(x *Ledger) { delete(x.Events, 1) }, func(x *Ledger) { x.Events[1].Debts++ }, func(x *Ledger) { x.Readers[2].Streams["s"].Offered = 2 }, func(x *Ledger) { x.Readers[2].Streams["s"].IDs = []uint64{2} }, func(x *Ledger) { x.Events[1].Message.Meta.Target = 3 }, func(x *Ledger) { x.Checkpoint.Meta.Cursor = 2 }, func(x *Ledger) { x.Readers[2].Bytes = 0 }} {
		x := dlClone(t, l)
		breakImage(x)
		b, err := x.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		bad = append(bad, b)
	}
	for i, b := range bad {
		if err := dst.UnmarshalBinary(b); !errors.Is(err, ErrStoreCorrupt) {
			t.Fatalf("bad image %d: %v", i, err)
		}
		after, _ := dst.MarshalBinary()
		if !bytes.Equal(original, after) {
			t.Fatal("partial replacement")
		}
	}
}

func TestLedgerScaleSharedImmutableFanout(t *testing.T) {
	for _, n := range []int{2, 8, 20, 60, 100, 257, maxSeats} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			l := NewLedger()
			s := make([]Seat, n)
			for i := range s {
				s[i] = Seat{uint32(i + 1), fmt.Sprint("acct", i+1), i != n-1}
			}
			h := dlActor(1, s...)
			e := dlEvent("broadcast", "shared")
			out := dlRun(t, l, h, wire.DeliveryEvent, e, "one body")
			if len(out) != n-1 || len(l.Events) != 1 || l.Events[1].Debts != n-1 {
				t.Fatalf("wrong fanout %d/%d", len(out), n)
			}
			for _, o := range out[1:] {
				if o.Message.Kind != wire.DeliveryEvent || o.Message.Meta.Cursor != 1 || &o.Message.Body[0] != &l.Events[1].Message.Body[0] {
					t.Fatal("per-seat cursor/body", o)
				}
			}
			data, err := l.MarshalBinary()
			if err != nil || bytes.Count(data, []byte("b25lIGJvZHk=")) != 1 {
				t.Fatal("body duplicated in durable representation", err)
			}
			l = dlClone(t, l)
			s[n-1].Online = true
			a := dlActor(uint32(n), s...)
			out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{}, "")
			dlWant(t, out, uint32(n), "resume_required", 0)
			if n >= 257 {
				dlReject(t, l, h, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: dlEvent("too-wide", "shared"), Body: make([]byte, 64<<10)}, ErrCapacity)
			}
		})
	}
}

func TestLedgerFailedJournalBranchesNeverPublishOrConsumeIDs(t *testing.T) {
	base := NewLedger()
	s := []Seat{{1, "writer", true}, {2, "member", true}}
	h := dlActor(1, s...)
	m := dlEvent("transaction", "turns")
	journal := dlClone(t, base)
	out := dlRun(t, journal, h, wire.DeliveryEvent, m, "one")
	dlWant(t, out, 1, "committed", 1)
	// Simulate Save failing before commit: discard BOTH this branch and out.
	dlWant(t, dlRun(t, base, h, wire.DeliveryQuery, wire.DeliveryMeta{Request: m.Request}, ""), 1, "unknown", 0)
	if base.Tail != 0 {
		t.Fatal("mutated base")
	}
	// Save actually commits; the acknowledgement is lost. Retry the same bytes
	// on the restored branch, with no second public delivery or bus effect.
	restored := dlClone(t, journal)
	out = dlRun(t, restored, h, wire.DeliveryEvent, m, "one")
	if len(out) != 1 || restored.Tail != 1 {
		t.Fatal(out)
	}
	dlWant(t, out, 1, "committed", 1)
}
