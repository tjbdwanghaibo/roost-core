package lobby

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// 同一发现快照里，普通 FC、普通 DL1 或两者分别可用都不能代替已验证的联合能力。
func TestFrameSessionDualFreezeAndWriter(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		owner := configureFrames(h)
		frameDigest := owner.FramePolicies[frameTestPolicy].Digest
		policy := "reliable"
		dlDigest := strings.Repeat("42", 32)
		g := h.svc.cfg.Games["party"]
		g.Modes = map[string]ModeRule{"duel": {Delivery: DeliverySession, Policy: policy}}
		h.svc.cfg.Games["party"] = g
		owner.DeliveryProfiles = []string{DeliverySession}
		owner.DeliveryPolicies = map[string]string{policy: dlDigest}
		create := CreateRequest{Game: "party", Mode: "duel", FramePolicy: frameTestPolicy, Delivery: DeliverySession}
		notJoint := owner
		notJoint.Instance = "a-older"
		h.svc.cfg.Relays = fakeRelays{notJoint}
		if _, err := h.svc.CreateRoom(t.Context(), "gt-host", create); !errors.Is(err, ErrNoRelay) {
			t.Fatalf("independent adverts imply joint support: %v", err)
		}
		owner.FrameSessionPairs = map[string][]string{frameTestPolicy: {policy}}
		h.svc.cfg.Relays = fakeRelays{notJoint, owner}
		for _, mutation := range []func(*CreateRequest){func(q *CreateRequest) { q.FramePolicy = "" }, func(q *CreateRequest) { q.Delivery = "" }} {
			q := create
			mutation(&q)
			if _, err := h.svc.CreateRoom(t.Context(), "gt-host", q); err == nil {
				t.Fatal("partial negotiation created a room")
			}
		}
		host := h.create(t, "gt-host", create)
		c := verifyToken(t, host, owner.Instance)
		r := h.room(t, host.Room.ID)
		if c.FramePolicy != frameTestPolicy || c.FrameDigest != frameDigest || c.PolicyDigest != dlDigest || c.BootID != owner.BootID || c.Delivery != DeliverySession || c.Policy != policy || c.Generation != 1 || c.Incarnation == "" || !strings.HasPrefix(host.Token, "rt3.") || r.PolicyDigest != dlDigest || r.FrameDigest != frameDigest || r.Relay.BootID != owner.BootID {
			t.Fatalf("incomplete joint claims or room: %+v %+v", c, r)
		}
		req := RelayVerifyRequest{Room: r.ID, Account: c.Account, Relay: c.Relay, BootID: c.BootID, FramePolicy: c.FramePolicy, FrameDigest: c.FrameDigest, Policy: c.Policy, PolicyDigest: c.PolicyDigest, Delivery: c.Delivery, Generation: c.Generation, Incarnation: c.Incarnation, Create: true}
		check := func(q RelayVerifyRequest, yes bool) {
			t.Helper()
			got := h.svc.VerifyRelayConnection(t.Context(), q)
			if got.OK != yes || (yes && got.PolicyDigest != dlDigest) || (!yes && got.PolicyDigest != "") {
				t.Fatalf("admission %+v: %+v", q, got)
			}
		}
		check(req, true)
		for _, change := range []func(*RelayVerifyRequest){func(q *RelayVerifyRequest) { q.PolicyDigest = "" }, func(q *RelayVerifyRequest) { q.PolicyDigest = frameDigest }, func(q *RelayVerifyRequest) { q.BootID = "new" }, func(q *RelayVerifyRequest) { q.FramePolicy, q.FrameDigest = "", ""; q.PolicyDigest = "" }, func(q *RelayVerifyRequest) { q.FrameDigest = dlDigest }, func(q *RelayVerifyRequest) { q.Generation++ }, func(q *RelayVerifyRequest) { q.Incarnation = "another" }} {
			q := req
			change(&q)
			check(q, false)
		}
		join := JoinRequest{FramePolicy: frameTestPolicy, Delivery: DeliverySession}
		for _, q := range []JoinRequest{{Delivery: DeliverySession}, {FramePolicy: frameTestPolicy}, {}} {
			if _, err := h.join("gt-alice", r.ID, q); err == nil {
				t.Fatal("partial renewal accepted")
			}
		}
		joined, err := h.join("gt-alice", r.ID, join)
		if err != nil {
			t.Fatal(err)
		}
		member := verifyToken(t, joined, owner.Instance)
		if member.PolicyDigest != dlDigest || member.FrameDigest != frameDigest || member.BootID != c.BootID {
			t.Fatal("join did not sign both frozen policies and boot")
		}
		for _, change := range []func(*Relay){func(a *Relay) { a.FrameSessionPairs = nil }, func(a *Relay) { a.FrameSessionPairs = map[string][]string{frameTestPolicy: {"other"}} }, func(a *Relay) { a.DeliveryPolicies = map[string]string{policy: frameDigest} }, func(a *Relay) {
			a.FramePolicies = map[string]FramePolicyAd{frameTestPolicy: {Hz: 60, Digest: dlDigest}}
		}} {
			a := owner
			change(&a)
			h.svc.cfg.Relays = fakeRelays{a}
			check(req, false)
			if _, err := h.join("gt-bob", r.ID, join); !errors.Is(err, ErrNoRelay) {
				t.Fatalf("changed capabilities: %v", err)
			}
		}
		reboot := owner
		reboot.BootID = "different"
		other := owner
		other.Instance = "same-digests"
		h.svc.cfg.Relays = fakeRelays{other, reboot}
		check(req, false)
		if _, err := h.join("gt-host", r.ID, join); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("session migrated: %v", err)
		}
		end := h.room(t, r.ID)
		if !end.Closed || end.Relay.BootID != owner.BootID || end.Generation != 1 {
			t.Fatalf("unexpected takeover: %+v", end)
		}
	})
}
