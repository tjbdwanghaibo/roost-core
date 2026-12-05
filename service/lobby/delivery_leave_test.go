package lobby

import (
	"errors"
	"testing"
	"time"
)

// 头一笔丢了回执、头一个撤权的是正在换主的房主，都不得阻塞整房；迟到的确认也不能确认第二次离席。
func TestDeliveryLeaveQueueDrainsAcrossHostHandoff(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable, Password: "pw"})
		r := h.room(t, x.Room.ID)
		join := JoinRequest{Delivery: DeliveryRecoverable, Password: "pw"}
		for _, token := range []string{"gt-alice", "gt-bob"} {
			if _, err := h.join(token, r.ID, join); err != nil {
				t.Fatal(err)
			}
		}
		h.report(t, announcement(r, 1, "acc-host", "acc-alice", "acc-bob"))
		leave := func(token string) {
			t.Helper()
			if _, err := h.svc.LeaveRoom(t.Context(), token, r.ID, LeaveRequest{Game: "party"}); err != nil {
				t.Fatal(err)
			}
		}
		leave("gt-host")
		leave("gt-alice")
		leave("gt-alice")
		if q := h.room(t, r.ID); q.LeaveSeq != 2 || len(q.Leaving) != 2 {
			t.Fatalf("retry allocated another operation: %+v", q)
		}
		for _, p := range h.commands.commands() {
			if p.command.Account != "acc-host" || p.command.LeaveSeq != 1 {
				t.Fatalf("skipped queue head: %+v", p)
			}
		}
		// 丢了 member_left，使用当前写者的心跳确认；房主身份尚未更新，照样可处理下一笔撤权。
		beat := announcement(r, 3, "acc-bob")
		beat.LeaveSeq = 1
		h.report(t, beat)
		cmds := h.commands.commands()
		if last := cmds[len(cmds)-1].command; last.Account != "acc-alice" || last.LeaveSeq != 2 {
			t.Fatalf("next operation blocked by migrating host: %+v", last)
		}
		if _, err := h.join("gt-host", r.ID, join); !errors.Is(err, ErrLeavePending) {
			t.Fatalf("former host reauthorized before handoff: %v", err)
		}
		beat.Seq, beat.LeaveSeq = 4, 2
		h.report(t, beat)
		if _, err := h.join("gt-alice", r.ID, join); err != nil {
			t.Fatalf("host handoff blocked a confirmed account: %v", err)
		}
		leave("gt-alice")
		h.report(t, beat) // 旧的 seq=2 已确认过上一席，当前离席为 3
		if _, err := h.join("gt-alice", r.ID, join); !errors.Is(err, ErrLeavePending) {
			t.Fatalf("late ack released second departure: %v", err)
		}
		beat.Seq, beat.LeaveSeq, beat.Host, beat.Epoch = 5, 3, "acc-bob", 1
		h.report(t, beat)
		if got := h.room(t, r.ID); got.occupiedSeats() != 1 || len(got.Leaving) != 0 || got.HostReleased || got.Host != "acc-bob" {
			t.Fatalf("blocked directory: %+v", got)
		}
		if _, err := h.join("gt-host", r.ID, JoinRequest{Delivery: DeliveryRecoverable}); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("former host inherited reserve: %v", err)
		}
	})
}

func TestDeliveryLeaveRetriesOnNewWriterOnly(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable})
		r := h.room(t, x.Room.ID)
		join := JoinRequest{Delivery: DeliveryRecoverable}
		if _, err := h.join("gt-alice", r.ID, join); err != nil {
			t.Fatal(err)
		}
		h.report(t, announcement(r, 1, "acc-host", "acc-alice"))
		if _, err := h.svc.LeaveRoom(t.Context(), "gt-alice", r.ID, LeaveRequest{Game: "party"}); err != nil {
			t.Fatal(err)
		}
		h.svc.cfg.Relays = fakeRelays{capable("spare", "different-boot", "cards_v2", testDigest, 0)}
		if _, err := h.join("gt-host", r.ID, join); err != nil {
			t.Fatal(err)
		}
		old := announcement(r, 999, "acc-host")
		old.LeaveSeq = 1
		h.report(t, old)
		current := h.room(t, r.ID)
		if !current.leaving("acc-alice") {
			t.Fatal("superseded writer acknowledged release")
		}
		b := announcement(current, 1, "acc-host")
		h.report(t, b)
		cmds := h.commands.commands()
		last := cmds[len(cmds)-1]
		if last.subject != RelayCommandSubject(h.svc.cfg.Subject, "spare") || last.command.Generation != 2 || last.command.BootID != "different-boot" || last.command.LeaveSeq != 1 {
			t.Fatalf("wrong resend: %+v", last)
		}
		b.Seq, b.LeaveSeq = 2, 1
		h.report(t, b)
		if _, err := h.join("gt-alice", r.ID, join); err != nil {
			t.Fatalf("confirmed by new writer: %v", err)
		}
	})
}

func TestDeliveryReleaseNeedsFencedConfirmationBeforeRejoin(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable, MaxMembers: 2, Password: "pw"})
		r := h.room(t, x.Room.ID)
		join := JoinRequest{Delivery: DeliveryRecoverable, Password: "pw"}
		if _, err := h.join("gt-alice", r.ID, join); err != nil {
			t.Fatal(err)
		}
		h.report(t, announcement(r, 1, "acc-host", "acc-alice"))
		h.report(t, announcement(r, 2, "acc-host"))
		if _, err := h.svc.LeaveRoom(t.Context(), "gt-alice", r.ID, LeaveRequest{Game: "party"}); err != nil {
			t.Fatal(err)
		}
		if h.svc.VerifyRelayConnection(t.Context(), verifySeat(r, "acc-alice", false)).OK {
			t.Fatal("released seat verified")
		}
		if _, err := h.join("gt-alice", r.ID, join); !errors.Is(err, ErrLeavePending) {
			t.Fatalf("rejoin before release: %v", err)
		}
		if _, err := h.join("gt-bob", r.ID, join); !errors.Is(err, ErrRoomFull) {
			t.Fatalf("prior ACL still exists but space reused: %v", err)
		}
		left := announcement(r, 3, "acc-host")
		left.Account, left.Type, left.Reason = "acc-alice", EventMemberLeft, "disconnected"
		h.report(t, left)
		if !h.room(t, r.ID).leaving("acc-alice") {
			t.Fatal("socket loss acknowledged ACL removal")
		}
		pending := h.room(t, r.ID)
		cmds := h.commands.commands()
		for _, cmd := range cmds {
			if cmd.command != pending.leaveCommand("acc-alice") || cmd.command.LeaveSeq != 1 {
				t.Fatalf("unfenced leave: %+v", cmd)
			}
		}
		if len(cmds) < 2 {
			t.Fatal("unconfirmed offline release was not resent")
		}
		left.Seq, left.Reason = 4, ReasonLeft
		h.report(t, left)
		if !h.room(t, r.ID).leaving("acc-alice") {
			t.Fatal("an unnumbered / socket left cannot release a directory operation")
		}
		left.Seq, left.LeaveSeq = 5, 1
		h.report(t, left)
		if _, err := h.join("gt-alice", r.ID, JoinRequest{Delivery: DeliveryRecoverable}); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("released seat inherited authorization: %v", err)
		}
		if _, err := h.join("gt-alice", r.ID, join); err != nil {
			t.Fatal(err)
		}
	})
}
