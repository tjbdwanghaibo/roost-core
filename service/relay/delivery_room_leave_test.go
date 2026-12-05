package relay_test

import (
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// 服务端存储在写入前 / 写入后丢回包：旧写者均不准确认，新写者必须区分旧离线席仍有 ACL 和已撤权。
func TestDeliveryRoomOfflineLeaveRecoveryProof(t *testing.T) {
	for _, tc := range []struct {
		name    string
		applied bool
	}{{"not-written", false}, {"written-ack-lost", true}} {
		t.Run(tc.name, func(t *testing.T) {
			const room = "leave-boundary"
			s := &dlrStoreGate{Store: delivery.NewMemoryStore()}
			old := dlrHarness(t, s)
			host, _ := dlrConnect(old, room, "host", "recoverable", 1)
			guest, _ := dlrConnect(old, room, "guest", "recoverable", 1)
			host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
			dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "checkpoint")
			dlrBarrier(host)
			_ = guest.conn.Close()
			old.reports.wait(t, func(e relay.Report) bool { return e.Account == "guest" && e.Reason == "disconnected" })
			entered, release := s.arm(true, tc.applied)
			done := make(chan struct{})
			go func() {
				defer close(done)
				old.server.LeaveBoundSeq(room, "guest", "id-"+room, 1, old.server.Config().DeliveryBootID, 1)
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("offline revocation did not reach durable CAS")
			}
			// No published success either before CAS completion or after the ambiguous error.
			visible := func(e relay.Report) bool { return e.LeaveSeq > 0 || e.Account == "guest" && e.Reason == "left" }
			early := old.reports.count(visible)
			close(release)
			<-done
			if early != 0 || old.reports.count(visible) != 0 {
				t.Fatal("old writer reported speculative release")
			}
			n := dlrHarness(t, s)
			dlrConnect(n, room, "host", "recoverable", 2)
			boot := n.server.Config().DeliveryBootID
			restored := n.reports.wait(t, func(e relay.Report) bool {
				return e.Room == room && e.Type == relay.EventHeartbeat && e.Generation == 2 && e.BootID == boot
			})
			if (restored.LeaveSeq == 1) != tc.applied || restored.LeaveSeq > 1 {
				t.Fatalf("recovered wrong durable proof: %+v", restored)
			}
			n.server.LeaveBoundSeq(room, "guest", "id-"+room, 2, boot, 1)
			ack := n.reports.wait(t, func(e relay.Report) bool {
				return e.Generation == 2 && e.BootID == boot && e.LeaveSeq == 1 && e.Seq > restored.Seq
			})
			if tc.applied {
				if ack.Type != relay.EventHeartbeat {
					t.Fatalf("duplicate fabricated seat loss: %+v", ack)
				}
			} else if ack.Type != relay.EventMemberLeft || ack.Account != "guest" || ack.Reason != "left" || ack.Slot != guest.slot {
				t.Fatalf("offline seat not released: %+v", ack)
			}
			// 离席前只预留过，连槽位都没有时，也必须提交带操作号的确认。
			n.server.LeaveBoundSeq(room, "never-seated", "id-"+room, 2, boot, 2)
			n.reports.wait(t, func(e relay.Report) bool {
				return e.Type == relay.EventMemberLeft && e.LeaveSeq == 2 && e.Account == "never-seated" && e.Reason == "left" && e.Slot == 0
			})
			fresh, _ := dlrConnect(n, room, "guest", "recoverable", 2)
			if fresh.slot <= guest.slot {
				t.Fatalf("reused old ACL slot: %d", fresh.slot)
			}
			n.server.LeaveBoundSeq(room, "guest", "id-"+room, 2, boot, 4) // future command cannot skip 3
			n.server.LeaveBoundSeq(room, "guest", "id-"+room, 2, boot, 1)
			dlrBarrier(fresh)
		})
	}
}
