package relaydeliverytest

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 与固定线枚举测试独立：真实 SDK 从玩法存档恢复。应用不给它新流名、不主动 Resume，房主不再发包。
func TestGoSDKDiscoversUnseenOfflineStream(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		local := makeOfflineHistory(t, f)
		client := sdk.NewClient(nil, sdk.Options{Game: "court", Delivery: sdk.DeliverySession})
		defer func() {
			_ = client.Close()
			select {
			case <-client.Done():
			case <-time.After(ioLimit):
				t.Error("SDK did not shut down")
			}
		}()
		identity := sdk.DeliveryProgress{RoomID: "court", Incarnation: "court-instance-1", Slot: f.seats[1].slot, Applied: map[string]uint64{stream: uint64(len(local.ids))}}
		if e := client.RestoreDeliveryProgress(identity); e != nil {
			t.Fatal(e)
		}
		// 回调串行。账本先真实更新再 return true；检查 caught_up 之前绝不把回调次数当作进度。
		book := map[string][]string{stream: slices.Clone(local.ids)}
		complete := make(chan error, 1)
		reached := map[string]bool{}
		finish := func(err error) {
			select {
			case complete <- err:
			default:
			}
		}
		client.OnDelivery(func(_ *sdk.Delivery, m wire.DeliveryMessage) bool {
			name := m.Meta.Stream
			switch m.Kind {
			case wire.DeliveryEvent:
				n := int(m.Meta.Cursor)
				if name == unseen {
					n += 2
				}
				if (name != stream && name != unseen) || m.Meta.Cursor != uint64(len(book[name])+1) || m.Meta.Msg != eventID || m.Meta.Request != request(n) || !bytes.Equal(m.Body, item(event, n).body) {
					finish(fmt.Errorf("incorrect/repeated SDK application kind=%d %+v after %v", m.Kind, m.Meta, book))
					return false
				}
				book[name] = append(book[name], m.Meta.Request)
				return true
			case wire.DeliveryReceipt:
				if m.Meta.Code == "caught_up" && (name == stream || name == unseen) {
					if m.Meta.Cursor != 2 || len(book[name]) != 2 {
						finish(fmt.Errorf("SDK reported caught_up too early: %+v, book=%v", m.Meta, book))
						return false
					}
					reached[name] = true
					if reached[stream] && reached[unseen] {
						if !slices.Equal(book[stream], []string{request(1), request(2)}) || !slices.Equal(book[unseen], []string{request(3), request(4)}) {
							finish(fmt.Errorf("wrong SDK books: %v", book))
						} else {
							finish(nil)
						}
					}
				}
			}
			return false
		})
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		r := sdk.Room{ID: "court", Game: "court", Incarnation: identity.Incarnation, Generation: "1", Delivery: sdk.DeliverySession}
		ticket := sdk.Ticket{Room: r, RelayAddr: f.addr, Token: f.ticket(t, 2, true), Delivery: r.Delivery, Generation: r.Generation, Incarnation: r.Incarnation}
		w, e := client.Connect(ctx, ticket)
		if e != nil || w.Slot != identity.Slot {
			t.Fatalf("SDK join %+v: %v", w, e)
		}
		expectMember(t, f.seats[0], wire.RelayOpMemberJoined, 2, w.Slot)
		select {
		case e := <-complete:
			if e != nil {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatalf("SDK did not discover/apply unknown offline stream: progress=%v", client.DeliveryProgress().Applied)
		}
		p := client.DeliveryProgress()
		if len(p.Applied) != 2 || p.Applied[stream] != 2 || p.Applied[unseen] != 2 {
			t.Fatalf("SDK progress after real gameplay callbacks: %+v", p)
		}
		t.Logf("idle publisher; SDK restored progress %v", p.Applied)
	})
}
