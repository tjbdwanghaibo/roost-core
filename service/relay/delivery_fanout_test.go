package relay

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// Use the real struct definition so a newly added field cannot accidentally
// disappear from the production comparator. Reflection is only used by this test.
func TestDeliveryFanoutMetaFields(t *testing.T) {
	var zero wire.DeliveryMeta
	typ := reflect.TypeOf(zero)
	if !equalDeliveryMeta(&zero, &zero) {
		t.Fatal("identical metadata did not match")
	}
	for i := 0; i < typ.NumField(); i++ {
		changed := zero
		v := reflect.ValueOf(&changed).Elem().Field(i)
		switch v.Kind() {
		case reflect.Uint32, reflect.Uint64:
			v.SetUint(7)
		case reflect.String:
			v.SetString("different")
		case reflect.Slice:
			v.Set(reflect.ValueOf([]uint32{2, 3}))
		default:
			t.Fatalf("add a nonzero test value for field %s", typ.Field(i).Name)
		}
		if equalDeliveryMeta(&zero, &changed) || equalDeliveryMeta(&changed, &zero) || !equalDeliveryMeta(&changed, &changed) {
			t.Fatalf("incorrect wire equality for field %s", typ.Field(i).Name)
		}
	}
	for _, tc := range []struct {
		a, b []uint32
		want bool
	}{{nil, []uint32{}, false}, {[]uint32{1, 2}, []uint32{1, 2}, true}, {[]uint32{1, 2}, []uint32{1, 3}, false}} {
		if equalDeliveryMeta(&wire.DeliveryMeta{Slots: tc.a}, &wire.DeliveryMeta{Slots: tc.b}) != tc.want {
			t.Fatalf("wrong equality for slots %#v and %#v", tc.a, tc.b)
		}
	}
}

// Two adjacent recipients may share the encoded frame, but only if their actual
// messages match. A previous private event makes seat 2's next cursor different.
func TestDeliveryFanoutSharesOnlyMatchingFrames(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "sharing", 4)
	private := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Request: "private", Stream: "play", Target: 2}, Body: []byte("one seat")}
	budgetSend(t, r, r.host, private)
	budgetDrain(t, r.members[2])
	public := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Request: "public", Stream: "play"}, Body: []byte("all seats")}
	budgetSend(t, r, r.host, public)
	frames := make(map[uint32][]byte)
	for slot, cursor := range map[uint32]uint64{2: 2, 3: 1, 4: 1} {
		q := &r.members[slot].deliveryQ.pending
		if q.Len() != 1 {
			t.Fatalf("seat %d: %d pending frames, want one broadcast", slot, q.Len())
		}
		frames[slot] = q.Front().Value.(*deliveryFrame).data
		p, err := wire.ReadRelay(bytes.NewReader(frames[slot]), 1024)
		if err != nil || p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpDeliveryDown || p.Seq != 0 {
			t.Fatalf("seat %d: wrong outer frame: %+v, %v", slot, p, err)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil || m.Kind != public.Kind || m.Meta.Cursor != cursor || m.Meta.From != r.hostSlot || m.Meta.Request != "public" || m.Meta.Stream != "play" || !bytes.Equal(m.Body, public.Body) {
			t.Fatalf("seat %d: wrong event: %+v, %v", slot, m, err)
		}
	}
	if &frames[2][0] == &frames[3][0] || &frames[3][0] != &frames[4][0] {
		t.Fatal("different cursors must be distinct; identical adjacent broadcasts should share bytes")
	}
}

// Measure only the production encode-and-stage portion, not the ledger, network
// or socket queues. Same initial state, immutable gameplay bytes and 99 receivers.
func BenchmarkDeliveryFanoutPrepare99(b *testing.B) {
	for _, kind := range []uint8{wire.DeliveryLatest, wire.DeliveryEvent} {
		name := map[uint8]string{wire.DeliveryLatest: "position", wire.DeliveryEvent: "operation"}[kind]
		b.Run(name, func(b *testing.B) {
			r := &room{server: budgetServer(), delivery: &roomDelivery{generation: 1}, members: make(map[uint32]*conn, 99), stage: &effects{}}
			m := wire.DeliveryMessage{Kind: kind, Meta: wire.DeliveryMeta{From: 1, Stream: "play", Msg: 1102, Key: "ball:7:spawn1:pose", Version: 1}, Body: make([]byte, 128)}
			if kind == wire.DeliveryEvent {
				m.Meta.Key, m.Meta.Version, m.Meta.Msg, m.Meta.Request, m.Meta.Cursor = "", 0, 1101, "shot-1", 1
				m.Body = make([]byte, 32)
			}
			out := make([]delivery.Output, 0, 99)
			for slot := uint32(2); slot <= 100; slot++ {
				r.members[slot] = &conn{slot: slot, account: fmt.Sprint(slot)}
				out = append(out, delivery.Output{Slot: slot, Message: m})
			}
			b.ReportAllocs()
			for b.Loop() {
				r.routeDeliveryLocked(out, false)
				r.stage.publish = r.stage.publish[:0]
			}
			if r.stage.invalid || cap(r.stage.publish) == 0 {
				b.Fatal("no valid broadcast was prepared")
			}
		})
	}
}
