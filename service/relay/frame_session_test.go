package relay_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

func sessionFCHarness(t *testing.T) *harness {
	return newHarness(t, false, func(c *relay.Config) {
		c.HostIdleTimeout = 30 * time.Second
		c.HostReadyTimeout = 3 * time.Second
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1<<wire.DeliveryEvent | 1<<wire.DeliveryLatest | 1<<wire.DeliveryIntent}}
		c.FramePolicies = map[string]wire.FrameClockPolicy{"fc": {Hz: 30, Inputs: []uint32{fcAction}}, "overlap": {Hz: 30, Inputs: []uint32{dlrMsg}}, "latest": fcPolicy(30)}
	})
}
func sessionFCClaims(h *harness, room, user string) token.Claims {
	role := token.RoleMember
	if user == "host" {
		role = token.RoleHost
	}
	cl := fcClaims(h, room, user, role)
	cfg := h.server.Config()
	cl.Delivery, cl.Policy, cl.Generation, cl.Incarnation = "session", "game-v1", 1, "inc-"+room
	cl.BootID, cl.PolicyDigest = cfg.DeliveryBootID, delivery.PolicyDigest(cfg.DeliveryPolicies[cl.Policy])
	return cl
}
func sessionFCConnect(h *harness, room, user string) *client {
	h.t.Helper()
	c := h.raw()
	c.sendToken("FC1\nDL1\n" + fcSigned(h.t, sessionFCClaims(h, room, user)))
	p := c.read()
	if p.MsgID != wire.RelayOpWelcome || p.Seq == 0 {
		h.t.Fatalf("missing Welcome: %+v", p)
	}
	c.slot = p.Seq
	return c
}
func TestFC1SessionAdmissionAndNoRawLane(t *testing.T) {
	h := sessionFCHarness(t)
	base := sessionFCClaims(h, "bindings", "host")
	raw := fcSigned(t, base)
	for _, prefix := range []string{"", "DL1\n", "FC1\n", "DL1\nFC1\n"} {
		h.rejected(prefix+raw, wire.RelayReasonTokenRejected)
	}
	for _, mutate := range []func(*token.Claims){func(c *token.Claims) { c.BootID += "-old" }, func(c *token.Claims) { c.PolicyDigest = c.FrameDigest }, func(c *token.Claims) { c.FramePolicy = "overlap" }, func(c *token.Claims) { c.FramePolicy = "latest" }} {
		cl := base
		mutate(&cl)
		cl.FrameDigest = h.server.Config().FramePolicies[cl.FramePolicy].Digest()
		h.rejected("FC1\nDL1\n"+fcSigned(t, cl), wire.RelayReasonLobbyRejected)
	}
	if n := len(h.lobby.seen()); n != 0 {
		t.Fatalf("invalid binding reached directory: %d", n)
	}
	host := sessionFCConnect(h, "bindings", "host")
	calls := h.lobby.seen()
	if len(calls) != 1 || !calls[0].Create || calls[0].PolicyDigest != base.PolicyDigest || calls[0].FrameDigest != base.FrameDigest || calls[0].BootID != base.BootID || calls[0].Incarnation != base.Incarnation {
		t.Fatalf("admission %+v", calls)
	}
	for _, flags := range []byte{wire.FlagRelayGame, wire.FlagRelayRoom} {
		guest := sessionFCConnect(h, "bindings", "guest")
		host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
		guest.send(flags, 9329, host.slot, []byte("not a registered message"))
		guest.expectClosed(wire.RelayReasonProtocol)
		host.expectMember(wire.RelayOpMemberLeft, guest.slot, wire.RelayReasonProtocol, "guest")
	}
}

// Real loopback TCP. Candidate never receives the private seat event. Its only legitimate
// path to that decision is the previous authority's checkpoint and the DL1 authority tail.
func TestFC1SessionCandidateProofAndRoleSwitch(t *testing.T) {
	h := sessionFCHarness(t)
	const room = "fc-election"
	host := sessionFCConnect(h, room, "host")
	candidate := sessionFCConnect(h, room, "candidate")
	other := sessionFCConnect(h, room, "other")
	host.expectMember(wire.RelayOpMemberJoined, candidate.slot, wire.RelayReasonNone, "candidate")
	host.expectMember(wire.RelayOpMemberJoined, other.slot, wire.RelayReasonNone, "other")
	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "authoritative checkpoint")
	dlrBarrier(host)
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Request: "stable-event-id", Target: other.slot, Stream: "play", Msg: dlrMsg}, "private authority tail")
	dlrReceipt(host, "committed")
	event := dlrDown(other, wire.DeliveryEvent)
	if event.Meta.Cursor != 1 {
		t.Fatal(event)
	}
	tl, _, _ := fcSubscribe(host, 30, 0, 0)
	if c, _, _ := fcSubscribe(candidate, 30, 0, 0); c != tl {
		t.Fatal("different timeline")
	}
	candidate.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 1, dlrMsg, "wrong lane"))
	fcReject(candidate, fcInput, wire.RelayRejectBadTarget, 1)
	candidate.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 1, fcAction, "button"))
	p := fcRead(host, fcCut).Payload
	for i := 0; i < 24 && !bytes.HasSuffix(p, []byte("button")); i++ {
		p = fcRead(host, fcCut).Payload
	}
	if fcBE.Uint16(p[16:]) != 1 || !bytes.HasSuffix(p, []byte("button")) {
		t.Fatal("missing sealed input")
	}
	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, candidate.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	fcRead(host, wire.RelayOpYouAreMember)
	fcRead(candidate, wire.RelayOpYouAreHost)
	if cp := dlrDown(candidate, wire.DeliveryCheckpoint); string(cp.Body) != "authoritative checkpoint" || cp.Meta.Cursor != 0 {
		t.Fatal(cp)
	}
	if tail := dlrDown(candidate, wire.DeliveryEvent); string(tail.Body) != "private authority tail" || tail.Meta.Stream != delivery.AuthorityStream || tail.Meta.Cursor != 1 {
		t.Fatal(tail)
	}
	dlrReceipt(candidate, "caught_up")
	candidate.send(wire.FlagRelayControl, wire.RelayOpHostReady, 0, wire.EncodeRelayEpoch(1))
	dlrSend(candidate, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: 0}, "")
	dlrReceipt(candidate, "not_ready")
	// An untouched third seat can finish its FC handshake DURING the election. Neither Sync,
	// old HostReady, invalid Ready nor a candidate FC Key can thaw the timeline.
	other.send(wire.FlagRelayControl, fcSync, 0, fcPair(0, 0))
	fcReject(other, fcSync, wire.RelayRejectTooSoon, 0)
	candidate.send(wire.FlagRelayControl, fcPublish, 0, append(fcPair(tl, 0), "unproven"...))
	fcReject(candidate, fcPublish, wire.RelayRejectTooSoon, 0)
	other.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 2, fcAction, "no ingress"))
	fcReject(other, fcInput, wire.RelayRejectTooSoon, 2)
	candidate.expectSilence(75 * time.Millisecond)
	dlrSend(candidate, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: 1}, "")
	for _, c := range []*client{candidate, host, other} {
		grant := fcRead(c, wire.RelayOpHostChanged)
		if grant.Seq != candidate.slot {
			t.Fatal(grant)
		}
	}
	var fresh uint64
	for _, c := range []*client{candidate, host, other} {
		id, base, next := fcGetBegin(c, 30)
		if id == tl || base != 0 || next != 1 || fresh != 0 && id != fresh {
			t.Fatalf("unexpected reset %d/%d/%d", id, base, next)
		}
		fresh = id
		fcReject(c, fcSync, wire.RelayRejectStaleSeq, 0)
	}
	host.send(wire.FlagRelayControl, fcPublish, 0, fcPair(fresh, 0))
	fcReject(host, fcPublish, wire.RelayRejectNotHost, 0)
	candidate.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 1, fcAction, "old"))
	fcReject(candidate, fcInput, wire.RelayRejectStaleEpoch, 1)
	other.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(fresh, 1, fcAction, "before new baseline"))
	fcReject(other, fcInput, wire.RelayRejectBadTarget, 1)
	key := append(fcPair(fresh, 0), "new authoritative world"...)
	candidate.send(wire.FlagRelayControl, fcPublish, 0, key)
	for _, c := range []*client{candidate, host, other} {
		id, b, n := fcGetBegin(c, 30)
		if id != fresh || b != 0 || n != 1 || !bytes.Equal(fcRead(c, fcKey).Payload, key) {
			t.Fatal("baseline did not restart same term")
		}
		if cut := fcRead(c, fcCut).Payload; fcBE.Uint64(cut) != fresh || fcBE.Uint64(cut[8:]) != 1 || len(cut) != 18 {
			t.Fatalf("first new cut %x", cut)
		}
	}
	// No Applied was sent. New FC world and role grant must not ack the other seat's DL debt.
	dlrSend(other, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "play", Cursor: 0}, "")
	replay, err := wire.DecodeDelivery(fcRead(other, wire.RelayOpDeliveryDown).Payload)
	if err != nil || replay.Kind != wire.DeliveryEvent || replay.Meta.Cursor != 1 || !bytes.Equal(replay.Body, event.Body) {
		t.Fatalf("unapplied debt lost: %+v %v", replay, err)
	}
}
