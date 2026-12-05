package relaydeliverytest

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 同一个广播：一直在场的成员收到 play:4，主动离席再入的同账号收到 play:1。
func TestGoSDKExplicitLeaveRejoinStartsNewSeatStream(t *testing.T) {
	withRoom(t, 3, true, 0, func(f *room) {
		host, old, stayed := f.seats[0], f.seats[1], f.seats[2]
		var oldBook, stayedBook appBook
		submitEvents(t, host, 1, 2)
		for n := 1; n <= 2; n++ {
			oldBook.apply(t, readMessage(t, old), n)
			stayedBook.apply(t, readMessage(t, stayed), n)
		}
		// 离开时该席已经应用两笔，还没送出累计确认。用服务器的两侧通知确认 Leave 生效，而非本地 Close。
		send(t, old, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpLeave})
		expectClosed(t, old, wire.RelayReasonLeft)
		expectMember(t, host, wire.RelayOpMemberLeft, 2, old.slot)
		submitEvents(t, host, 3)
		stayedBook.apply(t, readMessage(t, stayed), 3)

		// 新客户端照常加载实际旧席进度；只有重新验权后的 Welcome 决定这份进度能否沿用。
		client := sdk.NewClient(nil, sdk.Options{Game: "court", Delivery: sdk.DeliverySession})
		defer func() {
			_ = client.Close()
			select {
			case <-client.Done():
			case <-time.After(ioLimit):
				t.Error("SDK did not shut down")
			}
		}()
		r := sdk.Room{ID: "court", Game: "court", Incarnation: "court-instance-1", Generation: "1", Delivery: sdk.DeliverySession}
		if err := client.RestoreDeliveryProgress(sdk.DeliveryProgress{RoomID: r.ID, Incarnation: r.Incarnation, Slot: old.slot, Applied: map[string]uint64{stream: uint64(len(oldBook.ids))}}); err != nil {
			t.Fatal(err)
		}
		// 回调串行：先记下实际应用的消息；收到服务端对 Applied(1) 的回执，再把此时的账本交给断言。
		var game []wire.DeliveryMessage
		confirmed := make(chan []wire.DeliveryMessage, 1)
		client.OnDelivery(func(_ *sdk.Delivery, m wire.DeliveryMessage) bool {
			switch m.Kind {
			case wire.DeliveryEvent:
				game = append(game, m)
				return true
			case wire.DeliveryReceipt:
				if m.Meta.Code == "applied" && m.Meta.Stream == stream && m.Meta.Cursor == 1 {
					select {
					case confirmed <- slices.Clone(game):
					default:
					}
				}
			}
			return false
		})
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		w, err := client.Connect(ctx, sdk.Ticket{Room: r, RelayAddr: f.addr, Token: f.ticket(t, 2, true), Delivery: r.Delivery, Generation: r.Generation, Incarnation: r.Incarnation})
		if err != nil {
			t.Fatal(err)
		}
		expectMember(t, host, wire.RelayOpMemberJoined, 2, w.Slot)
		if p := client.DeliveryProgress(); slices.Contains([]uint32{0, host.slot, old.slot, stayed.slot}, w.Slot) || p.Slot != w.Slot || p.Applied[stream] != 0 || f.admissions.Load() != 4 {
			t.Fatalf("same account did not start a fresh admitted seat: old slot=%d welcome=%+v progress=%+v admissions=%d", old.slot, w, p, f.admissions.Load())
		}

		submitEvents(t, host, 4)
		stayedBook.apply(t, readMessage(t, stayed), 4)
		if err := finishSeat(stayed, len(stayedBook.ids), true); err != nil {
			t.Fatal(err)
		}
		select {
		case events := <-confirmed:
			if len(events) != 1 {
				t.Fatalf("new seat applied %d events, want only the post-rejoin broadcast", len(events))
			}
			m := events[0]
			if m.Meta.Stream != stream || m.Meta.Msg != eventID || m.Meta.Cursor != 1 || m.Meta.Request != request(4) || !bytes.Equal(m.Body, item(event, 4).body) {
				t.Fatalf("new seat first event: %+v body=%x; want %s:1, request %s", m.Meta, m.Body, stream, request(4))
			}
		case <-ctx.Done():
			t.Fatalf("new seat did not apply and confirm its first event: %+v", client.DeliveryProgress())
		}
	})
}
