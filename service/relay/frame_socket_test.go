package relay_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// Deliberately use the published bytes, not the relay's encoder, to exercise an independent peer.
const (
	fcBegin   = 74
	fcCut     = 75
	fcKey     = 76
	fcInput   = 89
	fcPublish = 90
	fcSync    = 91
	fcAction  = 210
	fcLatest  = 211
)

var fcBE = binary.BigEndian

func fcPolicy(hz int) wire.FrameClockPolicy {
	return wire.FrameClockPolicy{Hz: hz, Inputs: []uint32{fcAction}, Latest: []uint32{fcLatest}}
}
func fcHarness(t *testing.T, hz int) *harness {
	return newHarness(t, false, func(c *relay.Config) {
		c.FramePolicies = map[string]wire.FrameClockPolicy{"fc": fcPolicy(hz)}
		c.RoomFramesPerSecond = 1
		c.HostIdleTimeout = 30 * time.Second
	})
}
func fcClaims(h *harness, room, acct string, role token.Role) token.Claims {
	return token.Claims{Room: room, Account: acct, Role: role, Relay: testInstance, ExpiresAt: time.Now().Add(time.Minute), MaxMembers: 8, FramePolicy: "fc", FrameDigest: h.server.Config().FramePolicies["fc"].Digest()}
}
func fcSigned(t *testing.T, cl token.Claims) string {
	t.Helper()
	s, err := token.Sign(testKey, cl)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func fcConnect(h *harness, room, acct string, role token.Role) *client {
	h.t.Helper()
	c := h.raw()
	c.sendToken("FC1\n" + fcSigned(h.t, fcClaims(h, room, acct, role)))
	p := c.read()
	if p.MsgID != wire.RelayOpWelcome || p.Seq == 0 {
		h.t.Fatalf("no Welcome: %+v", p)
	}
	c.slot = p.Seq
	return c
}
func fcPair(t, n uint64) []byte { return fcBE.AppendUint64(fcBE.AppendUint64(nil, t), n) }
func fcInputPayload(t uint64, seq, msg uint32, s string) []byte {
	return append(fcBE.AppendUint32(fcBE.AppendUint32(fcBE.AppendUint64(nil, t), seq), msg), s...)
}
func fcRead(c *client, op uint32) *wire.Packet {
	c.t.Helper()
	for range 256 {
		p := c.read()
		if p.RelayChannel() != wire.RelayControl {
			c.t.Fatalf("unexpected data: %+v", p)
		}
		if p.MsgID == op {
			if op >= fcBegin && op <= fcKey && p.Seq != 0 {
				c.t.Fatalf("nonzero outer slot: %+v", p)
			}
			return p
		}
		if p.MsgID != fcCut && p.MsgID != wire.RelayOpMemberJoined && p.MsgID != wire.RelayOpMemberLeft {
			c.t.Fatalf("expected %d, got op=%d payload=%x", op, p.MsgID, p.Payload)
		}
	}
	c.t.Fatal("too many unrelated cuts")
	return nil
}
func fcGetBegin(c *client, hz int) (timeline, base uint64, next uint32) {
	c.t.Helper()
	p := fcRead(c, fcBegin).Payload
	if len(p) != 21 || int(p[16]) != hz || fcBE.Uint64(p) == 0 {
		c.t.Fatalf("bad begin: %x", p)
	}
	return fcBE.Uint64(p), fcBE.Uint64(p[8:]), fcBE.Uint32(p[17:])
}
func fcSubscribe(c *client, hz int, t, n uint64) (uint64, uint64, uint32) {
	c.t.Helper()
	c.send(wire.FlagRelayControl, fcSync, 0, fcPair(t, n))
	return fcGetBegin(c, hz)
}
func fcReject(c *client, op uint32, code wire.RelayRejectCode, seq uint64) {
	c.t.Helper()
	r, e := wire.DecodeRelayRejected(fcRead(c, wire.RelayOpRejected).Payload)
	if e != nil || r != (wire.RelayRejected{Op: op, Code: code, Seq: seq}) {
		c.t.Fatalf("rejection %+v %v, wanted (%d,%d,%d)", r, e, op, code, seq)
	}
}

func TestFC1TicketNegotiationNoDowngradeAndLegacyCoexist(t *testing.T) {
	h := fcHarness(t, 30)
	host := fcConnect(h, "fc-room", "host", token.RoleHost)
	legacy, _ := h.connect("legacy", "host", token.RoleHost, 8)
	cl := fcClaims(h, "fc-room", "guest", token.RoleMember)
	signed := fcSigned(t, cl)
	h.rejected(signed, wire.RelayReasonTokenRejected)
	h.rejected("FC1\n"+h.token("fc-room", "guest", token.RoleMember, 8), wire.RelayReasonTokenRejected)
	h.rejected(h.token("fc-room", "guest", token.RoleMember, 8), wire.RelayReasonLobbyRejected)
	cl.Room = "legacy"
	h.rejected("FC1\n"+fcSigned(t, cl), wire.RelayReasonLobbyRejected)
	cl.Room = "fc-room"
	cl.FrameDigest = fcPolicy(60).Digest()
	h.rejected("FC1\n"+fcSigned(t, cl), wire.RelayReasonLobbyRejected)
	cl = fcClaims(h, "fc-room", "guest", token.RoleMember)
	cl.Delivery, cl.Policy, cl.Incarnation, cl.Generation = "session", "play", "inc", 1
	cl.BootID, cl.PolicyDigest = h.server.Config().DeliveryBootID, fcPolicy(30).Digest()
	h.rejected("FC1\nDL1\n"+fcSigned(t, cl), wire.RelayReasonLobbyRejected) // no matching DL policy
	calls := h.lobby.seen()
	if len(calls) != 2 || calls[0].FramePolicy != "fc" || calls[0].FrameDigest != fcPolicy(30).Digest() || calls[1].FramePolicy != "" {
		t.Fatalf("admission calls %+v", calls)
	}
	guest, _ := h.connect("legacy", "guest", token.RoleMember, 8)
	legacy.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	guest.send(wire.FlagRelayRoom, fcAction, wire.RelayAll, []byte("legacy"))
	legacy.expect(wire.RelayRoom, fcAction, guest.slot, "legacy")
	guest.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(1, 1, fcAction, "no"))
	guest.expectClosed(wire.RelayReasonProtocol)
	host.send(wire.FlagRelayControl, fcCut, 0, fcPair(1, 1))
	host.expectClosed(wire.RelayReasonProtocol)
}

func TestFC1ReportsAndDirectoryLeaveBindCurrentBoot(t *testing.T) {
	h := fcHarness(t, 30)
	host := fcConnect(h, "bound", "host", token.RoleHost)
	g := fcConnect(h, "bound", "guest", token.RoleMember)
	host.expectMember(wire.RelayOpMemberJoined, g.slot, wire.RelayReasonNone, "guest")
	boot := h.server.Config().DeliveryBootID
	for _, op := range []struct {
		inc, boot string
		gen, seq  uint64
	}{{"", "", 0, 0}, {"", "other", 0, 0}, {"foreign", boot, 0, 0}, {"", boot, 1, 0}, {"", boot, 0, 1}} {
		h.server.LeaveBoundSeq("bound", "guest", op.inc, op.gen, op.boot, op.seq)
	}
	g.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("alive"))
	g.expect(wire.RelayControl, wire.RelayOpPong, 0, "alive")
	h.server.LeaveBoundSeq("bound", "guest", "", 0, boot, 0)
	g.expectClosed(wire.RelayReasonLeft)
	host.expectMember(wire.RelayOpMemberLeft, g.slot, wire.RelayReasonLeft, "guest")
	host.send(wire.FlagRelayControl, wire.RelayOpLeave, 0, nil)
	host.expectClosed(wire.RelayReasonLeft)
	h.reports.wait(t, func(r relay.Report) bool { return r.Type == relay.EventClosed })
	h.reports.mu.Lock()
	defer h.reports.mu.Unlock()
	for _, r := range h.reports.reports {
		if r.BootID != boot || r.Incarnation != "" || r.Generation != 0 || r.LeaveSeq != 0 {
			t.Fatalf("unbound FC report: %+v", r)
		}
	}
}

func TestFC1RealTimersEmptyCutsAndOpaqueInputReplay(t *testing.T) {
	for _, hz := range []int{30, 60} {
		t.Run(fmt.Sprint(hz), func(t *testing.T) {
			h := fcHarness(t, hz)
			host := fcConnect(h, "play", "host", token.RoleHost)
			g := fcConnect(h, "play", "g", token.RoleMember)
			tl, base, next := fcSubscribe(host, hz, 0, 0)
			if base != 0 || next != 1 {
				t.Fatal(base, next)
			}
			gTL, gBase, _ := fcSubscribe(g, hz, 0, 0)
			if gTL != tl || gBase != 0 {
				t.Fatal(gTL, gBase)
			}
			var last uint64
			start := time.Now()
			for range 10 {
				p := fcRead(host, fcCut).Payload
				last++
				if len(p) != 18 || fcBE.Uint64(p) != tl || fcBE.Uint64(p[8:]) != last || fcBE.Uint16(p[16:]) != 0 {
					t.Fatalf("empty cut %x", p)
				}
			}
			if elapsed := time.Since(start); elapsed < time.Duration(5)*time.Second/time.Duration(hz) || elapsed > 2*time.Second {
				t.Fatalf("%d Hz: ten cuts in %v", hz, elapsed)
			}
			packets := []*wire.Packet{}
			for i, s := range []string{"\x00\xffA", "B"} {
				packets = append(packets, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: fcInput, Payload: fcInputPayload(tl, uint32(i+1), fcAction, s)})
			}
			if err := wire.WriteRelay(g.conn, packets, 1<<20); err != nil {
				t.Fatal(err)
			}
			var action []byte
			for range 8 {
				p := fcRead(host, fcCut).Payload
				last++
				if fcBE.Uint64(p[8:]) != last {
					t.Fatal("hole in cuts")
				}
				if fcBE.Uint16(p[16:]) != 0 {
					action = p
					break
				}
			}
			want := fcBE.AppendUint16(fcPair(tl, last), 2)
			for i, s := range []string{"\x00\xffA", "B"} {
				want = fcBE.AppendUint32(want, g.slot)
				want = fcBE.AppendUint32(want, uint32(i+1))
				want = fcBE.AppendUint32(want, fcAction)
				want = append(fcBE.AppendUint16(want, uint16(len(s))), s...)
			}
			if !bytes.Equal(action, want) {
				t.Fatalf("single-seat actions not sealed intact: %x want %x", action, want)
			}
			g.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 3, fcAction, string(make([]byte, 1025))))
			fcReject(g, fcInput, wire.RelayRejectTooBig, 3)
			g.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 2, fcAction, "duplicate"))
			fcReject(g, fcInput, wire.RelayRejectStaleSeq, 2)
			g.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl^1, 3, fcAction, "stale"))
			fcReject(g, fcInput, wire.RelayRejectStaleEpoch, 3)
			g.send(wire.FlagRelayControl, fcInput, 0, fcInputPayload(tl, 3, fcLatest, "bad lane"))
			fcReject(g, fcInput, wire.RelayRejectBadTarget, 3)
			k := last - 1
			key := append(fcPair(tl, k), "snapshot"...)
			g.send(wire.FlagRelayControl, fcPublish, 0, key)
			fcReject(g, fcPublish, wire.RelayRejectNotHost, k)
			host.send(wire.FlagRelayControl, fcPublish, 0, key)
			for _, c := range []*client{host, g} {
				if !bytes.Equal(fcRead(c, fcKey).Payload, key) {
					t.Fatal("live correction changed")
				}
			}
			fresh := fcConnect(h, "play", "late", token.RoleMember)
			t2, b2, s2 := fcSubscribe(fresh, hz, 0, 0)
			if t2 != tl || b2 != k || s2 != 1 {
				t.Fatalf("cold Begin %d/%d/%d", t2, b2, s2)
			}
			if !bytes.Equal(fcRead(fresh, fcKey).Payload, key) || !bytes.Equal(fcRead(fresh, fcCut).Payload, action) {
				t.Fatal("lost K or K+1 action during replay")
			}
			for n := last + 1; n <= last+3; n++ {
				p := fcRead(fresh, fcCut).Payload
				if fcBE.Uint64(p[8:]) != n || len(p) != 18 {
					t.Fatalf("bad replay/live cut: %x", p)
				}
			}
			rejoined := fcConnect(h, "play", "g", token.RoleMember)
			_, rb, rseq := fcSubscribe(rejoined, hz, tl, last)
			if rejoined.slot != g.slot || rb != k || rseq != 3 {
				t.Fatalf("rejoin slot=%d base=%d next=%d", rejoined.slot, rb, rseq)
			}
		})
	}
}

func TestFC1LatestOnlyRegisteredRoomKeepsMuteAndTarget(t *testing.T) {
	h := fcHarness(t, 60)
	host := fcConnect(h, "r", "host", token.RoleHost)
	g := fcConnect(h, "r", "g", token.RoleMember)
	watch := fcConnect(h, "r", "watch", token.RoleMember)
	host.expectMember(wire.RelayOpMemberJoined, g.slot, wire.RelayReasonNone, "g")
	host.expectMember(wire.RelayOpMemberJoined, watch.slot, wire.RelayReasonNone, "watch")
	for i := range 60 {
		g.send(wire.FlagRelayRoom, fcLatest, host.slot, []byte{byte(i)})
		host.expect(wire.RelayRoom, fcLatest, g.slot, string([]byte{byte(i)}))
	}
	watch.expectSilence(40 * time.Millisecond)
	g.send(wire.FlagRelayGame, fcLatest, 0, []byte("wrong lane"))
	g.send(wire.FlagRelayGame, fcAction, 0, []byte("fake cut"))
	g.send(wire.FlagRelayRoom, fcAction, 0, []byte("fake input"))
	g.send(wire.FlagRelayGame, 9876, 0, []byte("game"))
	host.expect(wire.RelayGame, 9876, g.slot, "game")
	g.send(wire.FlagRelayRoom, fcLatest, 0, []byte("all"))
	host.expect(wire.RelayRoom, fcLatest, g.slot, "all")
	watch.expect(wire.RelayRoom, fcLatest, g.slot, "all")
	g.send(wire.FlagRelayRoom, 9000, host.slot, []byte("one"))
	g.send(wire.FlagRelayRoom, 9000, host.slot, []byte("drop"))
	host.expect(wire.RelayRoom, 9000, g.slot, "one")
	host.expectSilence(50 * time.Millisecond)
	host.send(wire.FlagRelayControl, wire.RelayOpMute, g.slot, []byte{1})
	g.expect(wire.RelayControl, wire.RelayOpMuted, g.slot, "\x01")
	g.send(wire.FlagRelayRoom, fcLatest, 0, []byte("muted"))
	host.expectSilence(50 * time.Millisecond)
	watch.expectSilence(40 * time.Millisecond)
}

func TestFC1ColdGapNeedsBaselineAndNewTermFencesOldHost(t *testing.T) {
	h := fcHarness(t, 60)
	host := fcConnect(h, "gap", "host", token.RoleHost)
	g := fcConnect(h, "gap", "g", token.RoleMember)
	tl, _, _ := fcSubscribe(g, 60, 0, 0)
	for range 122 {
		fcRead(g, fcCut)
	}
	t2, k, _ := fcSubscribe(host, 60, 0, 0)
	if t2 != tl || k < 121 {
		t.Fatal("missing recovery boundary", k)
	}
	fcReject(host, fcSync, wire.RelayRejectStaleSeq, k)
	host.expectSilence(35 * time.Millisecond)
	key := append(fcPair(tl, k), "current world"...)
	host.send(wire.FlagRelayControl, fcPublish, 0, key)
	_, b, _ := fcGetBegin(host, 60)
	if b != k || !bytes.Equal(fcRead(host, fcKey).Payload, key) || fcBE.Uint64(fcRead(host, fcCut).Payload[8:]) != k+1 {
		t.Fatal("waiting host could not bootstrap")
	}
	fcRead(g, fcKey)
	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, g.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{Epoch: 0}))
	fcRead(g, wire.RelayOpYouAreHost)
	if err := wire.WriteRelay(g.conn, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: fcInput, Payload: fcInputPayload(tl, 1, fcAction, "last old input")}, {Flags: wire.FlagRelayControl, MsgID: wire.RelayOpHostReady, Payload: wire.EncodeRelayEpoch(1)}}, 1<<20); err != nil {
		t.Fatal(err)
	}
	sawLast := false
	for {
		p := g.read()
		if p.MsgID == wire.RelayOpHostChanged {
			break
		}
		if p.MsgID != fcCut || fcBE.Uint64(p.Payload) != tl {
			t.Fatalf("unexpected frame before handoff: %+v", p)
		}
		if bytes.HasSuffix(p.Payload, []byte("last old input")) {
			sawLast = true
		}
	}
	if !sawLast {
		t.Fatal("ready discarded a previously accepted input")
	}
	newTL, b, n := fcGetBegin(g, 60)
	if newTL == tl || b != 0 || n != 1 {
		t.Fatal("host change did not establish a new timeline")
	}
	g.send(wire.FlagRelayControl, fcPublish, 0, key)
	fcReject(g, fcPublish, wire.RelayRejectStaleEpoch, k)
	fcRead(host, wire.RelayOpYouAreMember)
	fcRead(host, wire.RelayOpHostChanged)
	fcGetBegin(host, 60)
	host.send(wire.FlagRelayControl, fcPublish, 0, append(fcPair(newTL, 0), "old host"...))
	fcReject(host, fcPublish, wire.RelayRejectNotHost, 0)
	g.send(wire.FlagRelayControl, fcPublish, 0, append(fcPair(newTL, 0), "new world"...))
	if !bytes.Equal(fcRead(host, fcKey).Payload[16:], []byte("new world")) {
		t.Fatal("new host cannot publish")
	}
}
