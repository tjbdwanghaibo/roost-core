package relay_test

import (
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// Pong follows preceding upstream frames on this authenticated socket. Consume any optional
// success receipt for operations other than strict events without treating Pong as a commit.
func dlrBarrier(c *client) {
	c.t.Helper()
	c.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("barrier"))
	for range 20 {
		p := c.read()
		if p.MsgID == wire.RelayOpPong {
			return
		}
		if p.MsgID != wire.RelayOpDeliveryDown {
			c.t.Fatalf("unexpected barrier frame %+v", p)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil || m.Kind != wire.DeliveryReceipt || m.Meta.Code == "rejected" {
			c.t.Fatalf("unexpected result before barrier: %+v %v", m, err)
		}
	}
	c.t.Fatal("missing Pong")
}

func TestDeliveryRoomCrashBoundariesAndRecoveredAuthority(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fail, persist bool
		cursor        uint64
	}{{"before-save", true, false, 0}, {"after-save-before-answer", true, true, 1}, {"after-confirmation", false, true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			s := &dlrStoreGate{Store: delivery.NewMemoryStore()}
			h := dlrHarness(t, s)
			host, _ := dlrConnect(h, "boundary", "host", "recoverable", 1)
			peer, _ := dlrConnect(h, "boundary", "peer", "recoverable", 1)
			host.expectMember(wire.RelayOpMemberJoined, peer.slot, wire.RelayReasonNone, "peer")
			dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "game-at-zero")
			dlrBarrier(host)
			entered, release := s.arm(tc.fail, tc.persist)
			dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "one"}, "turn")
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("never reached Save")
			}
			close(release)
			if tc.fail {
				host.expectClosed(wire.RelayReasonLobbyUnavailable)
				peer.expectClosed(wire.RelayReasonLobbyUnavailable)
				report := h.reports.wait(t, func(e relay.Report) bool { return e.Room == "boundary" && e.Type == relay.EventClosed })
				if report.Reason != "shutdown" || report.Incarnation != "id-boundary" || report.Generation != 1 || report.BootID != h.server.Config().DeliveryBootID || report.Host != "" || len(report.Online) != 0 {
					t.Fatalf("not a writer-only loss signal: %+v", report)
				}
			} else {
				dlrReceipt(host, "committed")
				dlrDown(peer, wire.DeliveryEvent)
			}
			n := dlrHarness(t, s)
			candidate, w := dlrConnect(n, "boundary", "peer", "recoverable", 2)
			if w.Host || w.HostSlot != 0 || w.Epoch != 1 || candidate.slot != peer.slot {
				t.Fatalf("recovery granted authority or changed seat: %+v %d", w, candidate.slot)
			}
			if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
				t.Fatalf("expected frozen offer %+v", p)
			}
			cp := dlrDown(candidate, wire.DeliveryCheckpoint)
			if string(cp.Body) != "game-at-zero" || cp.Meta.Epoch != 1 || cp.Meta.Generation != 2 {
				t.Fatalf("wrong recovered checkpoint %+v", cp)
			}
			if tc.cursor == 1 {
				m := dlrDown(candidate, wire.DeliveryEvent)
				if m.Meta.Cursor != 1 || string(m.Body) != "turn" {
					t.Fatalf("wrong committed tail %+v", m)
				}
			}
			if m := dlrReceipt(candidate, "caught_up"); m.Meta.Cursor != tc.cursor {
				t.Fatalf("false recovery boundary %+v", m)
			}
			candidate.send(wire.FlagRelayControl, wire.RelayOpHostReady, 0, wire.EncodeRelayEpoch(1))
			dlrSend(candidate, wire.DeliveryReady, 2, 1, wire.DeliveryMeta{Cursor: tc.cursor + 1}, "")
			dlrReceipt(candidate, "not_ready")
			dlrSend(candidate, wire.DeliveryReady, 2, 1, wire.DeliveryMeta{Cursor: tc.cursor}, "")
			for range 6 {
				p := candidate.read()
				if p.MsgID == wire.RelayOpHostChanged {
					break
				}
				if p.MsgID != wire.RelayOpDeliveryDown {
					t.Fatal(p)
				}
			}
			dlrSend(candidate, wire.DeliveryEvent, 2, 1, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "two"}, "next")
			dlrReceipt(candidate, "committed")
			if !tc.fail {
				dlrSend(host, wire.DeliveryQuery, 1, 0, wire.DeliveryMeta{Request: "one"}, "")
				host.expectClosed(wire.RelayReasonLobbyUnavailable)
			}
		})
	}
}

func TestDeliveryRoomFencedLeaveAndRejoin(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "leave", "host", "session", 1)
	guest, _ := dlrConnect(h, "leave", "guest", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	h.server.Leave("leave", "guest")
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, "previous-boot", 1)
	h.server.LeaveBound("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID)
	dlrBarrier(guest)
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID, 1)
	guest.expectClosed(wire.RelayReasonLeft)
	host.expectMember(wire.RelayOpMemberLeft, guest.slot, wire.RelayReasonLeft, "guest")
	fresh, _ := dlrConnect(h, "leave", "guest", "session", 1)
	if fresh.slot <= guest.slot {
		t.Fatalf("explicit leave reused subscription generation %d", fresh.slot)
	}
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID, 1)
	dlrBarrier(fresh) // duplicate operation sees a new seat for the same account
}
