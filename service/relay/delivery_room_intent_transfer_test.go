package relay_test

import (
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// This uses a shared volatile Store for deterministic generation hand-off, not as
// evidence of physical durability. The real R3 kill test covers the process boundary.
func TestDeliveryRoomUndecidedIntentAfterRecoveredHostGrant(t *testing.T) {
	store := delivery.NewMemoryStore()
	a := dlrHarness(t, store)
	host, _ := dlrConnect(a, "undecided", "host", "recoverable", 1)
	member, _ := dlrConnect(a, "undecided", "member", "recoverable", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "game-at-zero")
	dlrBarrier(host)
	dlrSend(member, wire.DeliveryIntent, 1, 0, wire.DeliveryMeta{Request: "same-action", Msg: dlrMsg}, "action")
	dlrReceipt(member, "admitted")
	if got := dlrDown(host, wire.DeliveryIntent); got.Meta.Request != "same-action" || got.Meta.From != member.slot {
		t.Fatal(got)
	}
	// Switch writers without letting the old owner decide. The member is now a candidate.
	b := dlrHarness(t, store)
	candidate, w := dlrConnect(b, "undecided", "member", "recoverable", 2)
	if w.Host || candidate.slot != member.slot || w.Epoch != 1 {
		t.Fatal(w, candidate.slot)
	}
	if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatal(p)
	}
	if got := dlrDown(candidate, wire.DeliveryCheckpoint); string(got.Body) != "game-at-zero" {
		t.Fatal(got)
	}
	dlrReceipt(candidate, "caught_up")
	dlrBarrier(candidate) // no pending action before role grant
	dlrSend(candidate, wire.DeliveryReady, 2, 1, wire.DeliveryMeta{Cursor: 0}, "")
	if p := candidate.read(); p.MsgID != wire.RelayOpHostChanged || p.Seq != candidate.slot {
		t.Fatalf("grant must precede actionable intent, got %+v", p)
	}
	i := dlrDown(candidate, wire.DeliveryIntent)
	if i.Meta.From != member.slot || i.Meta.Request != "same-action" || string(i.Body) != "action" || i.Meta.Generation != 2 || i.Meta.Epoch != 1 {
		t.Fatal(i)
	}
	dlrSend(candidate, wire.DeliveryEvent, 2, 1, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "decision", From: i.Meta.From, Ref: i.Meta.Request}, "accepted")
	if got := dlrReceipt(candidate, "committed"); got.Meta.Cursor != 1 {
		t.Fatal(got)
	}
	dlrSend(candidate, wire.DeliveryQuery, 2, 1, wire.DeliveryMeta{Request: "same-action"}, "")
	if got := dlrReceipt(candidate, "committed"); got.Meta.Request != "same-action" {
		t.Fatal(got)
	}
}
