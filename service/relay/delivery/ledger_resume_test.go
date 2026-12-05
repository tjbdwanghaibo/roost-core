package delivery

import (
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func dlActor(slot uint32, seats ...Seat) Actor {
	return Actor{Slot: slot, Host: slot == 1, Seats: seats}
}
func dlRun(t *testing.T, l *Ledger, a Actor, kind uint8, m wire.DeliveryMeta, body string) []Output {
	t.Helper()
	m.Epoch = a.Epoch
	out, err := l.Handle(a, wire.DeliveryMessage{Kind: kind, Meta: m, Body: []byte(body)})
	if err != nil {
		t.Fatalf("kind %d: %v", kind, err)
	}
	return out
}

// No subsequent event in this stream is needed to discover the debt. Another
// seat's stream must not be disclosed by enumerating global event history.
func TestLedgerDiscoverFirstStreamCreatedWhileOffline(t *testing.T) {
	l := NewLedger()
	seats := []Seat{{1, "host", true}, {2, "returning", false}, {3, "other", true}}
	h := dlActor(1, seats...)
	out := dlRun(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Request: "r1", Stream: "first", Msg: 17, Target: 2}, "first ever")
	for _, o := range out {
		if o.Slot == 2 {
			t.Fatal("sent live to offline seat")
		}
	}
	dlRun(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Request: "r2", Stream: "other-only", Msg: 17, Target: 3}, "private")
	seats[1].Online = true
	a := dlActor(2, seats...)
	out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{}, "")
	if len(out) != 1 || out[0].Slot != 2 || out[0].Message.Kind != wire.DeliveryReceipt || out[0].Message.Meta.Code != "resume_required" || out[0].Message.Meta.Stream != "first" {
		t.Fatalf("discovery: %+v", out)
	}
	out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{Stream: "first"}, "")
	if len(out) != 2 || out[0].Message.Kind != wire.DeliveryEvent || out[0].Message.Meta.Cursor != 1 || string(out[0].Message.Body) != "first ever" || out[1].Message.Meta.Code != "caught_up" {
		t.Fatalf("replay: %+v", out)
	}
	dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "first", Cursor: 1}, "")
	// There is no unpaid event now. Discovery must still let a client with an
	// older save learn about a gap rather than silently accepting that save.
	out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{}, "")
	if len(out) != 1 || out[0].Slot != 2 || out[0].Message.Meta.Stream != "first" || out[0].Message.Meta.Code != "resume_required" {
		t.Fatalf("fully acknowledged stream disappeared from discovery: %+v", out)
	}
	out = dlRun(t, l, a, wire.DeliveryResume, wire.DeliveryMeta{Stream: "first"}, "")
	if len(out) != 1 || out[0].Message.Meta.Code != "gap" {
		t.Fatalf("rolled back game incorrectly caught up: %+v", out)
	}
	out = dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "first", Cursor: 0}, "")
	dlWant(t, out, 2, "gap", 1)
}
