package delivery

import (
	"bytes"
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
	// 缺口由 Resume 报告；确认是累计的，旧位置的确认只照实回答已确认到哪。
	out = dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "first", Cursor: 0}, "")
	dlWant(t, out, 2, "applied", 1)
}

// Applied 是累计确认，客户端在换任期或重连后会把本地游标再报一次。重复的确认不改变账本，也不是失败：
//   - 游标不超过已确认位置：回 applied(已确认位置)，账本镜像不变；
//   - 这条流上的读权已被收回（移出组）：回这条流结束订阅义务的 reset 边界，和移出时发的那条一样；
//   - 游标超过已下发的位置，或这个席位从没有过这条流：仍是拒绝，客户端不能确认没收到的事件。
func TestLedgerRepeatedAppliedIsCumulative(t *testing.T) {
	s := []Seat{{1, "host", true}, {2, "A", true}, {3, "B", false}}
	h, a := dlActor(1, s...), dlActor(2, s...)
	l := NewLedger()
	for _, id := range []string{"e1", "e2", "e3"} {
		dlRun(t, l, h, wire.DeliveryEvent, dlEvent(id, "play"), "turn")
	}
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "red", Slots: []uint32{2, 3}}, "")
	team := dlEvent("t1", "tactics")
	team.Group = "red"
	dlRun(t, l, h, wire.DeliveryEvent, team, "secret")

	dlWant(t, dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: 2}, ""), 2, "applied", 2)
	image := func() []byte {
		b, err := l.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := image()
	for _, cursor := range []uint64{2, 1, 0, 2} {
		out, err := l.Handle(a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "play", Cursor: cursor}})
		if err != nil || len(out) != 1 || out[0].Slot != 2 || out[0].Message.Kind != wire.DeliveryReceipt || out[0].Message.Meta.Code != "applied" || out[0].Message.Meta.Cursor != 2 || out[0].Message.Meta.Request != "" {
			t.Fatalf("repeated Applied(play, %d) with 2 already confirmed answered %+v, %v; want applied(2)", cursor, out, err)
		}
	}
	if !bytes.Equal(before, image()) {
		t.Fatal("a repeated confirmation changed the durable image")
	}
	dlReject(t, l, a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "play", Cursor: 4}}, ErrInvalid)
	dlReject(t, l, a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "never-offered", Cursor: 1}}, ErrInvalid)

	// A 确认了组流的第 1 条之后被移出组；B 离线时被移出，没收到当时的 reset，也没确认过。
	dlWant(t, dlRun(t, l, a, wire.DeliveryApplied, wire.DeliveryMeta{Stream: "tactics", Cursor: 1}, ""), 2, "applied", 1)
	dlRun(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "red", Slots: nil}, "")
	s[2].Online = true
	b := dlActor(3, s...)
	before = image()
	for _, who := range []Actor{a, b} {
		for _, cursor := range []uint64{1, 0} {
			out, err := l.Handle(who, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "tactics", Cursor: cursor}})
			if err != nil || len(out) != 1 || out[0].Slot != who.Slot || out[0].Message.Meta.Code != "reset" || out[0].Message.Meta.Stream != "tactics" || out[0].Message.Meta.Group != "red" || out[0].Message.Meta.Cursor != 1 {
				t.Fatalf("seat %d repeated Applied(tactics, %d) after losing the group answered %+v, %v; want reset(tactics, red, 1)", who.Slot, cursor, out, err)
			}
		}
		dlReject(t, l, who, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "tactics", Cursor: 2}}, ErrInvalid)
	}
	if !bytes.Equal(before, image()) {
		t.Fatal("a confirmation on a revoked stream changed the durable image")
	}
}
