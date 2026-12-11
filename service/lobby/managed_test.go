package lobby

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

type managedCommands struct {
	recordingPublisher
	loseReply bool
	requests  int
}

func (c *managedCommands) RequestContext(_ context.Context, subject string, data []byte) ([]byte, error) {
	if err := c.Publish(subject, data); err != nil {
		return nil, err
	}
	c.requests++
	if c.loseReply {
		c.loseReply = false
		return nil, context.DeadlineExceeded
	}
	return data, nil
}

func TestManagedPrivacyAndTombstone(t *testing.T) {
	backends(t, 50*time.Millisecond, func(t *testing.T, h *harness) {
		ctx := t.Context()
		service := h.svc
		commands := &managedCommands{}
		service.cfg.Commands = commands
		service.cfg.Relays = fakeRelays{{Instance: "legacy", TCPAddr: "old"}, {Instance: "new", ManagedBoot: "boot", TCPAddr: "good"}}
		spec := ManagedSpec{ID: "private/plan:1", Game: "party", Mode: "duel", Host: "acc-host", Accounts: []string{"acc-host", "acc-alice"}, UntilUnix: h.clock.Now().Add(10 * time.Second).Unix()}
		if err := service.OpenManaged(ctx, spec); err != nil {
			t.Fatal(err)
		}
		// 重试即使发现暂不可用也不重选。名单顺序是集合语义，默认传输等同于显式 TCP。
		retry := spec
		retry.Accounts = []string{"acc-alice", "acc-host"}
		retry.Transport = TransportTCP
		service.cfg.Relays = fakeRelays{}
		if err := service.OpenManaged(ctx, retry); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(spec.Accounts, []string{"acc-host", "acc-alice"}) {
			t.Fatal("mutated caller roster")
		}
		for _, change := range []func(*ManagedSpec){func(s *ManagedSpec) { s.Host = "acc-alice" }, func(s *ManagedSpec) { s.Accounts = []string{"acc-host", "acc-bob"} }, func(s *ManagedSpec) { s.UntilUnix++ }, func(s *ManagedSpec) { s.Transport = TransportWS }, func(s *ManagedSpec) { s.Mode = "other" }} {
			other := spec
			change(&other)
			if err := service.OpenManaged(ctx, other); !errors.Is(err, ErrManagedConflict) {
				t.Fatalf("open conflict: %v", err)
			}
			if err := service.EndManaged(ctx, other); !errors.Is(err, ErrManagedConflict) {
				t.Fatalf("end conflict: %v", err)
			}
			if _, err := service.ManagedTicket(ctx, other, "acc-host"); !errors.Is(err, ErrManagedConflict) {
				t.Fatalf("ticket conflict: %v", err)
			}
		}
		for _, tc := range []struct {
			account string
			role    token.Role
		}{{"acc-host", token.RoleHost}, {"acc-alice", token.RoleMember}} {
			ticket, err := service.ManagedTicket(ctx, retry, tc.account)
			if err != nil {
				t.Fatal(err)
			}
			claims, err := token.Verify(testKey, ticket.Token, "new", h.clock.Now())
			if err != nil || claims.Role != tc.role || claims.Account != tc.account || claims.Room != ticket.Room.ID || claims.ExpiresAt.Unix() != spec.UntilUnix || ticket.RelayAddr != "good" {
				t.Fatalf("bad personal claims: %+v, %v", claims, err)
			}
		}
		expiredOther := spec
		expiredOther.UntilUnix = h.clock.Now().Unix() - 1
		if err := service.EndManaged(ctx, expiredOther); !errors.Is(err, ErrManagedConflict) {
			t.Fatalf("expired conflicting end: %v", err)
		}
		if _, err := service.ManagedTicket(ctx, spec, "acc-bob"); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("nonmember: %v", err)
		}
		ticket, _ := service.ManagedTicket(ctx, spec, "acc-host")
		key, _, ok := token.ManagedRoom(ticket.Room.ID)
		if !ok {
			t.Fatal("not a managed wire ID")
		}
		for _, id := range []string{key, ticket.Room.ID, spec.ID} {
			for _, gt := range []string{"gt-host", "gt-bob"} {
				if _, err := service.JoinRoom(ctx, gt, id, JoinRequest{Game: "party"}); !errors.Is(err, ErrRoomMissing) {
					t.Fatalf("public join: %v", err)
				}
				if _, err := service.JoinRoom(ctx, gt, id, JoinRequest{Game: "party", Delivery: DeliverySession}); !errors.Is(err, ErrRoomMissing) {
					t.Fatalf("public DL1 join: %v", err)
				}
				if _, err := service.LeaveRoom(ctx, gt, id, LeaveRequest{Game: "party"}); !errors.Is(err, ErrRoomMissing) {
					t.Fatalf("public leave: %v", err)
				}
				if _, err := service.SetRoomState(ctx, gt, id, StateRequest{Game: "party", State: StateOpen}); !errors.Is(err, ErrRoomMissing) {
					t.Fatalf("public state: %v", err)
				}
			}
		}
		views, err := service.ListRooms(ctx, "gt-host", "party", "duel", 10)
		if err != nil || len(views) != 0 {
			t.Fatalf("public list: %+v %v", views, err)
		}
		req := RelayVerifyRequest{Room: ticket.Room.ID, Relay: "new", BootID: "boot", Account: "acc-host", Create: true}
		if reply := service.VerifyRelayConnection(ctx, req); !reply.OK {
			t.Fatalf("valid host rejected: %+v", reply)
		}
		for _, change := range []func(*RelayVerifyRequest){func(r *RelayVerifyRequest) { r.Account = "acc-bob"; r.Create = false }, func(r *RelayVerifyRequest) { r.BootID = "other" }, func(r *RelayVerifyRequest) { r.BootID = "" }, func(r *RelayVerifyRequest) { r.Account = "acc-alice" }, func(r *RelayVerifyRequest) { r.Delivery = DeliverySession }} {
			bad := req
			change(&bad)
			if service.VerifyRelayConnection(ctx, bad).OK {
				t.Fatalf("invalid admission %+v", bad)
			}
		}
		commands.loseReply = true
		if err := service.EndManaged(ctx, spec); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lost ack claimed success: %v", err)
		}
		if _, err := service.ManagedTicket(ctx, spec, "acc-host"); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("issued after end: %v", err)
		}
		if service.VerifyRelayConnection(ctx, req).OK {
			t.Fatal("old host ticket still admissible")
		}
		if err := service.EndManaged(ctx, retry); err != nil {
			t.Fatal(err)
		}
		if err := service.EndManaged(ctx, spec); err != nil || commands.requests != 2 {
			t.Fatalf("end retry: requests=%d err=%v", commands.requests, err)
		}
		if h.redisAddr != "" {
			time.Sleep(80 * time.Millisecond)
		} else {
			h.clock.Advance(time.Second)
		} // plan marker must outlive normal room TTL
		if err := service.OpenManaged(ctx, spec); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("resurrected stopped room: %v", err)
		}
		h.clock.Advance(time.Minute)
		if err := service.OpenManaged(ctx, spec); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("resurrected expired plan: %v", err)
		}
	})
}

type pausedDiscovery struct{ start, resume chan struct{} }

func (d pausedDiscovery) Relays(context.Context) ([]Relay, error) {
	close(d.start)
	<-d.resume
	return []Relay{{Instance: "r", TCPAddr: "addr", ManagedBoot: "boot"}}, nil
}

func TestManagedEndBeforeLateOpen(t *testing.T) {
	backends(t, time.Second, func(t *testing.T, h *harness) {
		d := pausedDiscovery{make(chan struct{}), make(chan struct{})}
		h.svc.cfg.Relays = d
		h.svc.cfg.Commands = &managedCommands{}
		spec := ManagedSpec{ID: "late", Game: "party", Mode: "duel", Host: "h", Accounts: []string{"h"}, UntilUnix: h.clock.Now().Add(time.Minute).Unix()}
		result := make(chan error, 1)
		go func() { result <- h.svc.OpenManaged(t.Context(), spec) }()
		<-d.start
		err := h.svc.EndManaged(t.Context(), spec)
		close(d.resume)
		late := <-result
		if err != nil || !errors.Is(late, ErrRoomMissing) {
			t.Fatalf("end=%v late open=%v", err, late)
		}
	})
}

func TestManagedDoesNotDowngradeDeliveryOrStop(t *testing.T) {
	clock := &manualClock{now: time.Now()}
	rooms, _ := NewMemoryRooms(time.Minute, clock.Now)
	h := newHarness(t, rooms, clock, "")
	s := h.svc
	spec := ManagedSpec{ID: "plan", Game: "party", Mode: "duel", Host: "h", Accounts: []string{"h"}, UntilUnix: clock.Now().Add(time.Minute).Unix()}
	s.cfg.Games["party"] = GameRule{MaxMembers: 4, Modes: map[string]ModeRule{"duel": {Delivery: DeliverySession, Policy: "match"}}}
	if err := s.OpenManaged(t.Context(), spec); !errors.Is(err, ErrDeliveryMismatch) {
		t.Fatalf("silently downgraded DL1: %v", err)
	}
	spec.Mode = "other"
	if err := s.OpenManaged(t.Context(), spec); err == nil {
		t.Fatal("accepted publish-only stop")
	}
	s.cfg.Commands = &managedCommands{}
	if err := s.OpenManaged(t.Context(), spec); !errors.Is(err, ErrNoRelay) {
		t.Fatalf("legacy relay accepted: %v", err)
	}
}
