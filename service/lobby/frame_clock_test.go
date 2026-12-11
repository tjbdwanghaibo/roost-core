package lobby

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

const frameTestPolicy = "duel_v1"

func configureFrames(h *harness) Relay {
	h.svc.cfg.Games["party"] = GameRule{MaxMembers: 4, FramePolicies: map[string]string{"duel": frameTestPolicy}}
	r := Relay{Instance: "fc-relay", BootID: "original", TCPAddr: "fc:7100", FramePolicies: map[string]FramePolicyAd{frameTestPolicy: {Hz: 60, Digest: strings.Repeat("ab", 32)}}}
	h.svc.cfg.Relays = append(append(fakeRelays{}, testRelays...), r)
	return r
}

func TestFrameHTTPExplicitRuleAndTicket(t *testing.T) {
	h, server := newHTTPHarness(t)
	r := configureFrames(h)
	for _, tc := range []struct{ mode, name string }{{"duel", ""}, {"DuEl", "other"}, {"practice", frameTestPolicy}} {
		status, out := call(t, server, http.MethodPost, "/rooms", "gt-host", map[string]any{"game": "party", "mode": tc.mode, "frame_policy": tc.name})
		if status != 409 || out["error"] != "frame_policy_mismatch" {
			t.Fatalf("unexpected negotiation: %d %v", status, out)
		}
	}
	status, ticket := call(t, server, http.MethodPost, "/rooms", "gt-host", map[string]any{"game": "party", "mode": "DuEl", "frame_policy": frameTestPolicy, "frame_hz": 9, "frame_digest": "untrusted", "inputs": []int{123}})
	if status != 200 || ticket["frame_policy"] != frameTestPolicy || ticket["frame_hz"] != float64(60) || ticket["frame_digest"] != r.FramePolicies[frameTestPolicy].Digest || ticket["relay_addr"] != r.TCPAddr || !strings.HasPrefix(ticket["token"].(string), "rt3.") {
		t.Fatalf("policy did not come from eligible relay: %d %v", status, ticket)
	}
	id := ticket["room"].(map[string]any)["id"].(string)
	for _, p := range []string{"", "other"} {
		if _, err := h.join("gt-alice", id, JoinRequest{FramePolicy: p}); !errors.Is(err, ErrFrameMismatch) {
			t.Fatalf("wrong join acknowledgment %q: %v", p, err)
		}
	}
	joined, err := h.join("gt-alice", id, JoinRequest{FramePolicy: frameTestPolicy})
	if err != nil {
		t.Fatal(err)
	}
	c := verifyToken(t, joined, r.Instance)
	if c.FramePolicy != frameTestPolicy || c.FrameDigest != joined.FrameDigest || c.Account != "acc-alice" {
		t.Fatalf("wrong claims: %+v", c)
	}
	status, legacy := call(t, server, http.MethodPost, "/rooms", "gt-host", map[string]any{"game": "party", "mode": "practice"})
	if status != 200 || !strings.HasPrefix(legacy["token"].(string), "rt1.") {
		t.Fatal(legacy)
	}
	for _, k := range []string{"frame_policy", "frame_hz", "frame_digest"} {
		if _, ok := legacy[k]; ok {
			t.Fatalf("legacy ticket sent %s", k)
		}
	}
	if _, err := h.join("gt-bob", legacy["room"].(map[string]any)["id"].(string), JoinRequest{FramePolicy: frameTestPolicy}); !errors.Is(err, ErrFrameMismatch) {
		t.Fatalf("upgraded legacy room: %v", err)
	}
}

func TestFrameAdmissionFreezesPolicyAndBoot(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		r := configureFrames(h)
		p := r.FramePolicies[frameTestPolicy]
		host := h.create(t, "gt-host", CreateRequest{FramePolicy: frameTestPolicy, Password: "pw"})
		id := host.Room.ID
		req := RelayVerifyRequest{Room: id, Account: host.Room.Host, Relay: r.Instance, BootID: r.BootID, FramePolicy: frameTestPolicy, FrameDigest: p.Digest, Create: true}
		check := func(q RelayVerifyRequest, want string) {
			t.Helper()
			got := h.svc.VerifyRelayConnection(t.Context(), q)
			if got.Reason != want || got.OK != (want == "") {
				t.Fatalf("verify %+v -> %+v; want %q", q, got, want)
			}
		}
		check(req, "")
		old := req
		old.BootID, old.FramePolicy, old.FrameDigest = "", "", ""
		check(old, VerifyWrongRelay)
		for _, change := range []func(*RelayVerifyRequest){func(q *RelayVerifyRequest) { q.BootID = "" }, func(q *RelayVerifyRequest) { q.BootID = "restarted" }, func(q *RelayVerifyRequest) { q.FrameDigest = strings.Repeat("22", 32) }, func(q *RelayVerifyRequest) { q.FramePolicy = "other" }, func(q *RelayVerifyRequest) { q.Delivery = "session" }} {
			x := req
			change(&x)
			check(x, VerifyWrongRelay)
		}
		x := req
		x.Create = false
		x.Account = "acc-alice"
		check(x, VerifyNotMember)
		if _, err := h.join("gt-alice", id, JoinRequest{FramePolicy: frameTestPolicy, Password: "bad"}); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("password: %v", err)
		}
		for _, ad := range []FramePolicyAd{{30, p.Digest}, {60, strings.Repeat("ff", 32)}, {0, ""}} {
			drift := r
			drift.FramePolicies = map[string]FramePolicyAd{frameTestPolicy: ad}
			h.svc.cfg.Relays = fakeRelays{drift}
			check(req, VerifyWrongRelay)
			if _, err := h.join("gt-alice", id, JoinRequest{FramePolicy: frameTestPolicy, Password: "pw"}); !errors.Is(err, ErrNoRelay) {
				t.Fatalf("drift joined: %v", err)
			}
		}
		h.svc.cfg.Relays = fakeRelays{}
		check(req, VerifyUnavailable)
		if room := h.room(t, id); len(room.Members) != 1 || room.FrameDigest != p.Digest || room.FrameHz != p.Hz {
			t.Fatalf("rejected join changed frozen room: %+v", room)
		}
		h.svc.cfg.Relays = fakeRelays{r}
		evt := RoomEvent{Type: EventHeartbeat, Room: id, Relay: r.Instance, BootID: "another", Online: []string{host.Room.Host}, Seq: 1}
		h.report(t, evt)
		if h.room(t, id).RelaySeq != 0 {
			t.Fatal("wrong-boot report applied")
		}
		evt.BootID = r.BootID
		h.report(t, evt)
		if h.room(t, id).RelaySeq != 1 || h.room(t, id).leaveCommand(host.Room.Host).BootID != r.BootID {
			t.Fatal("writer fence dropped")
		}
		restarted := r
		restarted.BootID = "restarted"
		h.svc.cfg.Relays = fakeRelays{restarted}
		req.Create = false
		check(req, VerifyWrongRelay)
		if _, err := h.join("gt-host", id, JoinRequest{FramePolicy: frameTestPolicy}); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("FC room migrated: %v", err)
		}
	})
}

func TestFrameManagedModeIsNotSilentlyDowngraded(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		r := configureFrames(h)
		r.ManagedBoot = "managed-boot"
		h.svc.cfg.Commands = &managedCommands{}
		h.svc.cfg.Relays = fakeRelays{r}
		spec := ManagedSpec{ID: "plan", Game: "party", Mode: "duel", Host: "acc-host", Accounts: []string{"acc-host"}, UntilUnix: h.clock.Now().Add(time.Minute).Unix()}
		if err := h.svc.OpenManaged(t.Context(), spec); !errors.Is(err, ErrFrameMismatch) {
			t.Fatalf("managed FC mode opened without policy: %v", err)
		}
		spec.Mode = "practice"
		if err := h.svc.OpenManaged(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		ticket, err := h.svc.ManagedTicket(t.Context(), spec, spec.Host)
		if err != nil || !strings.HasPrefix(ticket.Token, "rt1.") {
			t.Fatalf("old managed route: %v", err)
		}
		q := RelayVerifyRequest{Room: ticket.Room.ID, Account: spec.Host, Relay: r.Instance, BootID: r.ManagedBoot, FramePolicy: frameTestPolicy, FrameDigest: r.FramePolicies[frameTestPolicy].Digest}
		if reply := h.svc.VerifyRelayConnection(t.Context(), q); reply.OK || reply.Reason != VerifyWrongRelay {
			t.Fatalf("FC admission to managed room: %+v", reply)
		}
	})
}

func TestFrameDiscoveryAndMixedRuleFailClosed(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		r := configureFrames(h)
		p := r.FramePolicies[frameTestPolicy]
		for _, ad := range []FramePolicyAd{{0, p.Digest}, {59, p.Digest}, {30, ""}, {30, strings.Repeat("A", 64)}} {
			r.FramePolicies[frameTestPolicy] = ad
			h.svc.cfg.Relays = fakeRelays{r}
			if _, err := h.svc.CreateRoom(t.Context(), "gt-host", CreateRequest{Game: "party", Mode: "duel", FramePolicy: frameTestPolicy}); !errors.Is(err, ErrNoRelay) {
				t.Fatalf("bad ad accepted: %+v %v", ad, err)
			}
		}
		r.FramePolicies[frameTestPolicy] = p
		r.BootID = ""
		h.svc.cfg.Relays = fakeRelays{r}
		if _, err := h.svc.CreateRoom(t.Context(), "gt-host", CreateRequest{Game: "party", Mode: "duel", FramePolicy: frameTestPolicy}); !errors.Is(err, ErrNoRelay) {
			t.Fatalf("no boot: %v", err)
		}
		g := h.svc.cfg.Games["party"]
		g.Delivery, g.Policy = DeliveryRecoverable, "rules"
		if err := g.ValidateDelivery(); err == nil {
			t.Fatal("recoverable FC+DL1 rule accepted")
		}
	})
}
