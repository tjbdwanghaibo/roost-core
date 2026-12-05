package delivery

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// Build the base image using admissions, not a parallel encoder or a synthetic
// description of what valid internals ought to look like. Event 1 is already
// pruned, 2 survives the checkpoint only because of debt, and 3..4 are the
// entire authority suffix. A receipt for a decided intent is not a writer.
func restoreFixtureDL1(t *testing.T) (*Ledger, []Seat) {
	t.Helper()
	seats := []Seat{{1, "host", true}, {2, "A", true}, {3, "B", false}}
	h, a := dlActor(1, seats...), dlActor(2, seats...)
	l := NewLedger()
	dlRun(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Msg: 5, Request: "first", Stream: "private", Target: 2}, "prune me")
	dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "private", Cursor: 1}, "")
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "g", Slots: []uint32{2, 3}}, "")
	group := wire.DeliveryMeta{Msg: 6, Request: "second", Stream: "team", Group: "g"}
	dlRun(t, l, h, wire.DeliveryEvent, group, "owed at checkpoint")
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 2}, "game at 2")
	dlRun(t, l, a, wire.DeliveryIntent, wire.DeliveryMeta{Msg: 7, Request: "action"}, "input")
	dlRun(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Msg: 5, Request: "decision", Stream: "private", From: 2, Ref: "action", Target: 2}, "effect")
	group.Request = "fourth"
	dlRun(t, l, h, wire.DeliveryEvent, group, "owed after checkpoint")
	seats[2].Online = true
	for _, a := range []Actor{a, dlActor(3, seats...)} {
		dlRun(t, l, a, wire.DeliveryIntent, wire.DeliveryMeta{Msg: 7, Request: "waiting"}, "same request name, separate accounts")
	}
	dlRun(t, l, h, wire.DeliveryLatest, wire.DeliveryMeta{Msg: 8, Key: "position", Group: "g", Version: 1}, "full")
	return dlClone(t, l), seats
}

func restoreBytesDL1(t *testing.T, l *Ledger) []byte {
	t.Helper()
	b, err := l.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkRejectRestoreDL1(t *testing.T, install func(*Ledger) error) {
	t.Helper()
	old := NewLedger()
	dlRun(t, old, dlActor(1, Seat{1, "old", true}), wire.DeliveryCheckpoint, wire.DeliveryMeta{}, "keep the installed image")
	before := restoreBytesDL1(t, old)
	if err := install(old); !errors.Is(err, ErrStoreCorrupt) {
		t.Fatalf("restore error = %v; want ErrStoreCorrupt", err)
	}
	if !bytes.Equal(before, restoreBytesDL1(t, old)) {
		t.Fatal("failed restore replaced the installed ledger")
	}
}

func TestLedgerRestoreRejectsInconsistentChecksummedImages(t *testing.T) {
	good, _ := restoreFixtureDL1(t)
	bad := func(l *Ledger) *lane { return l.Readers[2].Streams["team"] }
	waiting := requestKey("A", "waiting")
	for _, tc := range []struct {
		name string
		edit func(*Ledger)
	}{
		{"tail-hole", func(l *Ledger) { delete(l.Events, 3) }},
		{"tail-without-checkpoint", func(l *Ledger) { l.Checkpoint = nil }},
		{"checkpoint-ahead", func(l *Ledger) { l.Checkpoint.Meta.Cursor = l.Tail + 1 }},
		{"checkpoint-wrong-stream", func(l *Ledger) { l.Checkpoint.Meta.Stream = "team" }},
		{"checkpoint-future-term", func(l *Ledger) { l.Checkpoint.Meta.Epoch = l.Term + 1 }},
		{"event-outside-tail", func(l *Ledger) { l.Events[5] = l.Events[4] }},
		{"null-event", func(l *Ledger) { l.Events[3] = nil }},
		{"event-payload-digest", func(l *Ledger) { l.Events[3].Message.Body[0] ^= 1 }},
		{"impossible-high", func(l *Ledger) { bad(l).High = l.Tail + 1 }},
		{"low-underflow", func(l *Ledger) { bad(l).High = 1 }},
		{"offered-above-high", func(l *Ledger) { bad(l).Offered++ }},
		{"offered-below-applied", func(l *Ledger) { l.Readers[2].Streams["private"].Offered = 0 }},
		{"reset-above-applied", func(l *Ledger) { bad(l).Reset++ }},
		{"debt-missing-event", func(l *Ledger) { bad(l).IDs[0] = 1 }},
		{"debt-duplicate", func(l *Ledger) { bad(l).IDs[1] = bad(l).IDs[0] }},
		{"debt-wrong-stream", func(l *Ledger) { bad(l).IDs[0] = 3 }},
		{"debt-no-group-rights", func(l *Ledger) { delete(l.Groups["g"], 2) }},
		{"debt-not-counted", func(l *Ledger) { l.Events[2].Debts-- }},
		{"seat-bytes", func(l *Ledger) { l.Readers[2].Bytes-- }},
		{"null-lane", func(l *Ledger) { l.Readers[2].Streams["private"] = nil }},
		{"null-reader", func(l *Ledger) { l.Readers[2] = nil }},
		{"extra-acknowledged-writer", func(l *Ledger) { l.Requests[requestKey("other", "r")] = l.Requests[requestKey("host", "first")] }},
		{"missing-pruned-writer", func(l *Ledger) { delete(l.Requests, requestKey("host", "first")) }},
		{"orphan-decision", func(l *Ledger) { l.Requests[requestKey("A", "action")].Code = "rejected" }},
		{"bad-result-key", func(l *Ledger) { l.Requests["bad key"] = l.Requests[waiting]; delete(l.Requests, waiting) }},
		{"invalid-terminal", func(l *Ledger) { l.Requests[requestKey("A", "action")].Code = "unknown" }},
		{"pending-missing", func(l *Ledger) { l.Requests[waiting].Pending = nil }},
		{"pending-zero-source", func(l *Ledger) { l.Requests[waiting].Pending.Meta.From = 0 }},
		{"pending-digest", func(l *Ledger) { l.Requests[waiting].Digest = requestKey("not", "the digest") }},
		{"pending-duplicate-order", func(l *Ledger) { l.Requests[waiting].Order = l.Requests[requestKey("B", "waiting")].Order }},
		{"pending-duplicate-source", func(l *Ledger) { l.Requests[waiting].Pending.Meta.From = 3 }},
		{"null-state", func(l *Ledger) {
			for id := range l.States {
				l.States[id] = nil
			}
		}},
		{"wrong-state-domain", func(l *Ledger) {
			for _, s := range l.States {
				s.Message.Meta.Key = "another"
			}
		}},
		{"state-self-delivery", func(l *Ledger) {
			for _, s := range l.States {
				s.Targets[1] = "host"
			}
		}},
		{"max-groups", func(l *Ledger) {
			for i := range maxGroups {
				l.Groups[fmt.Sprint(i)] = map[uint32]bool{2: true}
			}
		}},
		{"max-total-weight", func(l *Ledger) {
			// Both messages are individually valid and the encoded envelope fits;
			// only the conservative admission weight is exceeded.
			l.Checkpoint.Body = bytes.Repeat([]byte{1}, 275<<10)
			for _, s := range l.States {
				s.Message.Body = bytes.Repeat([]byte{2}, 275<<10)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := dlClone(t, good)
			tc.edit(l)
			b := restoreBytesDL1(t, l) // MarshalBinary calculates a fresh, correct SHA-256.
			checkRejectRestoreDL1(t, func(old *Ledger) error { return old.UnmarshalBinary(b) })
		})
	}
}

func TestLedgerRestoreCountsFanoutAndPendingLimits(t *testing.T) {
	t.Run("shared-body-not-a-fanout-discount", func(t *testing.T) {
		const peers = 64
		seats := make([]Seat, peers+1)
		for i := range seats {
			seats[i] = Seat{Slot: uint32(i + 1), Account: fmt.Sprint(i + 1), Online: i == 0}
		}
		h := dlActor(1, seats...)
		l := NewLedger()
		dlRun(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Request: "one", Msg: 1, Stream: "play"}, "shared")
		l = dlClone(t, l)
		e := l.Events[1]
		e.Message.Body = make([]byte, 3*(maxFanoutBytes/peers)/4)
		w := msgWeight(e.Message)
		if w > maxSeatDebtBytes || peers*w <= maxFanoutBytes || l.weight() > imageBudget {
			t.Fatal("fixture did not isolate the fanout limit")
		}
		for _, r := range l.Readers {
			r.Bytes = w
		}
		m := e.Message
		m.Meta.From = 0
		var err error
		l.Requests[requestKey(seats[0].Account, "one")].Digest, err = digest(m)
		if err != nil {
			t.Fatal(err)
		}
		b := restoreBytesDL1(t, l)
		checkRejectRestoreDL1(t, func(old *Ledger) error { return old.UnmarshalBinary(b) })
	})
	t.Run("pending-count", func(t *testing.T) {
		a := dlActor(2, Seat{1, "host", true}, Seat{2, "peer", true})
		l := NewLedger()
		for i := range maxPending {
			dlRun(t, l, a, wire.DeliveryIntent, wire.DeliveryMeta{Request: fmt.Sprint(i), Msg: 1}, "")
		}
		l = dlClone(t, l) // the exact limit is legal
		m := wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Request: "additional", Msg: 1}}
		d, err := digest(m)
		if err != nil {
			t.Fatal(err)
		}
		m.Meta.From = a.Slot
		l.Requests[requestKey("peer", m.Meta.Request)] = &result{Digest: d, Code: "admitted", Pending: &m, Order: maxPending + 1}
		b := restoreBytesDL1(t, l)
		checkRejectRestoreDL1(t, func(old *Ledger) error { return old.UnmarshalBinary(b) })
	})
}

func TestLedgerRestoreLegitimatePruningAndSeatRevocation(t *testing.T) {
	l := NewLedger()
	if err := l.UnmarshalBinaryForRoom(restoreBytesDL1(t, l), map[string]uint32{"host": 1}, 2, 0); err != nil {
		t.Fatalf("zero-term founding room: %v", err)
	}
	l, seats := restoreFixtureDL1(t)
	h := dlActor(1, seats...)
	// End all recipient obligations but retain the authority tail until the
	// next checkpoint. Rejected and committed intent identities also survive.
	l.Revoke(2)
	l.Revoke(3)
	single := map[string]uint32{"host": 1}
	if err := l.UnmarshalBinaryForRoom(restoreBytesDL1(t, l), single, 4, h.Epoch); err != nil {
		t.Fatalf("historical reference to a departed seat: %v", err)
	}
	h = dlActor(1, seats[0])
	h.Epoch++ // current term newer than retained (no longer readable) baseline
	dlRun(t, l, h, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 4}, "all reflected")
	if len(l.Events) != 0 || len(l.Requests) == 0 || len(l.States) == 0 {
		t.Fatal("fixture did not preserve terminal dedup and revoked state domains")
	}
	if err := l.UnmarshalBinaryForRoom(restoreBytesDL1(t, l), single, 4, h.Epoch); err != nil {
		t.Fatal("legitimately pruned image refused:", err)
	}
}

func TestLedgerRestoreBindsCandidateToRoomRoster(t *testing.T) {
	good, _ := restoreFixtureDL1(t)
	seats := map[string]uint32{"host": 1, "A": 2, "B": 3}
	for _, tc := range []struct {
		name string
		edit func(*Ledger)
	}{
		{"unknown-pending-source", func(l *Ledger) { l.Requests[requestKey("A", "waiting")].Pending.Meta.From = 14 }},
		{"wrong-account-key", func(l *Ledger) {
			k := requestKey("A", "waiting")
			l.Requests[requestKey("B", "unrelated")] = l.Requests[k]
			delete(l.Requests, k)
		}},
		{"unknown-reader-after-removal", func(l *Ledger) { l.Readers[4] = l.Readers[3]; delete(l.Readers, 3); l.Groups["g"][4] = true }},
		{"writer-key-belongs-to-another-account", func(l *Ledger) {
			k := requestKey("host", "fourth")
			l.Requests[requestKey("A", "fourth")] = l.Requests[k]
			delete(l.Requests, k)
		}},
		{"future-room-term", func(l *Ledger) { l.Term++ }},
		{"wrong-state-account", func(l *Ledger) {
			for _, s := range l.States {
				s.Targets[2] = "different"
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := dlClone(t, good)
			tc.edit(l)
			b := restoreBytesDL1(t, l)
			if err := NewLedger().UnmarshalBinary(b); err != nil {
				t.Fatalf("expected internally valid image; got %v", err)
			}
			checkRejectRestoreDL1(t, func(old *Ledger) error { return old.UnmarshalBinaryForRoom(b, seats, 4, 0) })
		})
	}
}
