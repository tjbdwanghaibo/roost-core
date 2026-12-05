package relay

import (
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// A failed event in the middle of a page can cause a bounded gap request for
// the missing prefix. The page-end receipt itself must not cause another one.
func TestDL1SubscriptionPageBoundary(t *testing.T) {
	const stream = "pages"
	p, d := dlPair(t, Options{}, false, nil)
	recovered := false
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		return m.Kind == wire.DeliveryEvent && (m.Meta.Cursor == 1 || recovered)
	})
	event := func(n uint64) { p.down(wire.DeliveryEvent, wire.DeliveryMeta{Stream: stream, Cursor: n}, nil) }
	page := func(n uint64) {
		code := "resume_page"
		if n == 0 {
			code = "resume_required"
		}
		p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: code, Stream: stream, Cursor: n}, nil)
	}
	up := func(kind uint8, n uint64) {
		t.Helper()
		if m := p.up(kind).Meta; m.Stream != stream || m.Cursor != n {
			t.Fatalf("uplink %d: %+v; want %s:%d", kind, m, stream, n)
		}
	}
	page(0)
	up(wire.DeliveryResume, 0) // discovery
	event(1)
	up(wire.DeliveryApplied, 1)
	page(0)
	up(wire.DeliveryResume, 1)
	event(2) // application declines the first event of this named request
	page(0)
	up(wire.DeliveryResume, 1) // a new discovery hint can retry that same cursor
	event(3)
	up(wire.DeliveryResume, 1) // event gap
	page(3)
	p.barrier() // not an invitation to refetch an unapplied page
	event(2)
	event(3)
	event(4)
	page(4)
	p.barrier() // even the replay cannot spin
	if n := p.c.DeliveryProgress().Applied[stream]; n != 1 {
		t.Fatalf("progress jumped to %d", n)
	}
	page(0)
	up(wire.DeliveryResume, 1) // the failed gap replay did not consume all future hints
	page(0)
	p.barrier()
	recovered = true
	if err := d.Resume(stream); err != nil {
		t.Fatal(err)
	}
	up(wire.DeliveryResume, 1)
	for _, n := range []uint64{2, 3, 4} {
		event(n)
		up(wire.DeliveryApplied, n)
	}
	page(4)
	up(wire.DeliveryResume, 4)
	p.barrier() // page actually applied, fetch the next
}

// The real ledger supplies both forms of reset: unsolicited on ACL edits, or the
// sole response to a named Resume below Reset after a client missed the ACL edits.
func TestDL1SubscriptionFloor(t *testing.T) {
	for _, offline := range []bool{false, true} {
		name := "online_leave_and_rejoin"
		if offline {
			name = "missed_resets_while_offline"
		}
		t.Run(name, func(t *testing.T) {
			const stream = "tactics"
			p, d := dlPair(t, Options{}, false, nil)
			l := delivery.NewLedger()
			seats := []delivery.Seat{{Slot: 1, Account: "host", Online: true}, {Slot: 2, Account: "reader", Online: true}}
			host := delivery.Actor{Slot: 1, Host: true, Epoch: p.epoch, Seats: seats}
			reader := delivery.Actor{Slot: 2, Epoch: p.epoch, Seats: seats}
			feed := func(a delivery.Actor, m wire.DeliveryMessage) {
				t.Helper()
				m.Meta.Epoch = a.Epoch
				out, err := l.Handle(a, m)
				if err != nil {
					t.Fatalf("ledger rejected %+v: %v", m, err)
				}
				for _, o := range out {
					if o.Slot == reader.Slot {
						p.down(o.Message.Kind, o.Message.Meta, o.Message.Body)
					}
				}
			}
			group := func(slots ...uint32) {
				feed(host, wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "red", Slots: slots}})
			}
			commit := func(id string) {
				feed(host, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Request: id, Stream: stream, Group: "red", Msg: 17}})
			}
			up := func(kind uint8, want uint64) wire.DeliveryMessage {
				t.Helper()
				m := p.up(kind)
				if m.Meta.Stream != stream || m.Meta.Cursor != want {
					t.Fatalf("got %v, want %s:%d", m, stream, want)
				}
				return m
			}
			var events, caught []uint64
			resets := 0
			p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
				if m.Kind == wire.DeliveryEvent {
					events = append(events, m.Meta.Cursor)
					return m.Meta.Cursor == 2
				}
				if m.Meta.Code == "reset" && m.Meta.Stream == stream && m.Meta.Group == "red" {
					resets++
				}
				if m.Meta.Code == "caught_up" {
					caught = append(caught, m.Meta.Cursor)
				}
				return false
			})
			group(2)
			commit("old")
			p.barrier() // application declined event 1, therefore no ACK
			seats[1].Online = !offline
			group()
			group(2)
			p.barrier() // neither ACL push is a reason to request private history
			if offline {
				commit("new") // debt 2 exists before reconnect, no live Event to drive catch-up
				seats[1].Online = true
				feed(reader, wire.DeliveryMessage{Kind: wire.DeliveryResume}) // fresh connection's discovery
				feed(reader, up(wire.DeliveryResume, 0))                      // ledger answers just reset(1)
				retry := up(wire.DeliveryResume, 1)
				p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "reset", Stream: stream, Group: "red", Cursor: 1}, nil)
				p.barrier()         // a duplicate reset cannot schedule a second retry
				feed(reader, retry) // actual replay page: Event(2), caught_up(2)
			} else {
				if resets != 2 || p.c.DeliveryProgress().Applied[stream] != 0 || d.Applied(stream) == nil {
					t.Fatal("ACL boundary was lost or treated as gameplay", resets)
				}
				if err := d.Resume("other"); err != nil {
					t.Fatal(err)
				}
				other := p.up(wire.DeliveryResume)
				if other.Meta.Stream != "other" || other.Meta.Cursor != 0 {
					t.Fatal("floor leaked across streams", other)
				}
				feed(reader, other)
				p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "gap", Stream: stream, Cursor: 8}, nil)
				p.barrier()
				if err := d.Resume(stream); err != nil {
					t.Fatal(err)
				}
				feed(reader, up(wire.DeliveryResume, 1))
				// Even an obsolete duplicate from the ended prefix is neither applied nor ACKed.
				p.down(wire.DeliveryEvent, wire.DeliveryMeta{Stream: stream, Group: "red", Cursor: 1}, nil)
				p.barrier()
				if !slices.Equal(caught, []uint64{1}) {
					t.Fatal("not caught up at subscription start", caught)
				}
				commit("new")
			}
			feed(reader, up(wire.DeliveryApplied, 2))
			p.barrier() // ledger itself accepted the only ACK
			if !slices.Equal(events, []uint64{1, 2}) || p.c.DeliveryProgress().Applied[stream] != 2 {
				t.Fatal(events, p.c.DeliveryProgress())
			}
		})
	}
}
