package lobby

import (
	"errors"
	"testing"
	"time"
)

func TestReportOfRoomLocalWriterLossDoesNotEndGame(t *testing.T) {
	for _, reason := range []string{ReasonRouteLost, "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			backends(t, time.Minute, func(t *testing.T, h *harness) {
				deliveryHarness(h, time.Hour)
				x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable})
				r := h.room(t, x.Room.ID)
				h.report(t, announcement(r, 1, "acc-host"))
				r = h.room(t, r.ID)
				e := announcement(r, 2)
				e.Type, e.Reason = EventClosed, reason
				wrong := e
				wrong.BootID = "old"
				h.report(t, wrong)
				if h.room(t, r.ID).RouteLost {
					t.Fatal("other boot evicted current writer")
				}
				h.clock.Advance(2 * time.Second)
				h.report(t, e)
				got := h.room(t, r.ID)
				if !got.RouteLost || got.Closed || got.RecoveryUntilUnixMilli != r.RecoveryUntilUnixMilli {
					t.Fatalf("loss extended retention or ended game: %+v", got)
				}
				if h.svc.VerifyRelayConnection(t.Context(), verifySeat(r, "acc-host", false)).OK {
					t.Fatal("revoked writer passed verification")
				}
				h.report(t, announcement(r, 3, "acc-host"))
				if h.room(t, r.ID).RelaySeq != 2 {
					t.Fatal("revoked writer revived its route")
				}
				req := JoinRequest{Delivery: DeliveryRecoverable}
				if _, err := h.join("gt-host", r.ID, req); !errors.Is(err, ErrNoRelay) {
					t.Fatalf("same boot reselected: %v", err)
				}
				// 原实例仍健康、仍在 etcd；只这一个游戏必须选不同所有者。
				h.svc.cfg.Relays = append(h.svc.cfg.Relays.(fakeRelays), capable("spare", "other", "cards_v2", testDigest, 4))
				y, err := h.join("gt-host", r.ID, req)
				if err != nil || y.Generation != 2 || y.RelayAddr != "spare:7100" {
					t.Fatalf("reroute: %+v, %v", y, err)
				}
				e.Seq = 999
				h.report(t, e)
				after := h.room(t, r.ID)
				if after.RouteLost || after.Closed || after.Generation != 2 {
					t.Fatal("old route_lost evicted new writer")
				}
			})
		})
	}
}
