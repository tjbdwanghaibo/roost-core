package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	sr "github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// 真正的 RS TCP 和 Gate/GameIngress 两端；内部 Game 通道复用包内有序 broker 替身，owner 用记录准入的端点。
type routeEvent struct {
	grant RouteGrant
	id    uint32
	body  []byte
}
type routeFixture struct {
	t       *testing.T
	gate    *Gate
	server  *TCPServer
	conn    net.Conn
	binding Binding
	seq     uint32
	dir     *sr.Directory
	events  chan routeEvent
	auth    chan Binding
	gameRaw fnats.RawClient
	owners  [2]RoutePeer
}

func newRouteFixture(t *testing.T, configure ...func(*RouteOptions)) *routeFixture {
	t.Helper()
	f := &routeFixture{t: t, seq: 1, events: make(chan routeEvent, 32), auth: make(chan Binding, 4)}
	ids := sr.DefaultIDs()
	extra := sr.FPSGroup(ids, 4096)
	extra.Name = "arena.alt/v1"
	extra.ReadyID += 100
	for i := range extra.FrameIDs {
		extra.FrameIDs[i] += 100
	}
	for i := range extra.Messages {
		extra.Messages[i].ID += 100
		extra.Messages[i].Name += "Alt"
	}
	var err error
	f.dir, err = sr.FreezeDirectory(ids.Controls(), []sr.GroupSpec{sr.FPSGroup(ids, 4096), extra}, stuckRequestID, stuckResponseID)
	if err != nil {
		t.Fatal(err)
	}
	broker := newLoopbackBroker()
	gid := ProcessIdentity{11, "gate000000000001"}
	game := ProcessIdentity{22, "game000000000001"}
	inbox, e := InboxPrefix(standaloneTestNamespace, "game", game)
	if e != nil {
		t.Fatal(e)
	}
	f.gameRaw = broker.client(inbox)
	f.owners = [2]RoutePeer{{"fps", ProcessIdentity{31, "fpsowner00000001"}}, {"fps", ProcessIdentity{32, "fpsowner00000002"}}}
	auth := AuthenticatorFunc(func(context.Context, string, net.Addr) (Principal, error) {
		return Principal{PlayerID: 7, SessionID: "same-player", ServerID: 22}, nil
	})
	startStandaloneGame(t, broker, game, auth, func(b Binding) { f.auth <- b })
	options := &RouteOptions{Directory: f.dir, MaxTag: 3, Authorize: func(_ context.Context, src ProcessIdentity, g RouteGrant) error {
		if src != game || (g.Owner != f.owners[0] && g.Owner != f.owners[1]) || g.RunID != "room-"+g.GrantID {
			return ErrBindingStale
		}
		return nil
	}, Forward: func(_ context.Context, g RouteGrant, id uint32, b []byte) error {
		f.events <- routeEvent{g, id, bytes.Clone(b)}
		return nil
	}}
	for _, configure := range configure {
		configure(options)
	}
	f.server = startStandaloneRoutedGate(t, broker, gid, game, auth, options)
	f.gate = f.server.handshake.(*Gate)
	f.login()
	return f
}
func (f *routeFixture) login() {
	f.t.Helper()
	f.conn = dialPending(f.t, f.server, "ticket")
	if !handshakeOutcome(f.t, f.server, f.conn) {
		f.t.Fatal("no auth ACK")
	}
	select {
	case f.binding = <-f.auth:
	case <-time.After(time.Second):
		f.t.Fatal("no active binding")
	}
	f.seq = 1
	f.lobby()
}
func (f *routeFixture) lobby() {
	f.t.Helper()
	f.seq++
	if err := echoRequest(f.server, f.conn, f.seq); err != nil {
		f.t.Fatalf("lobby (also checks no unexpected route packet): %v", err)
	}
}
func (f *routeFixture) raw(id uint32, p []byte) {
	f.t.Helper()
	f.seq++
	if err := wire.Write(f.conn, []*wire.Packet{{MsgID: id, Seq: f.seq, Payload: p}}, 8192); err != nil {
		f.t.Fatal(err)
	}
}
func (f *routeFixture) send(id uint32, tag uint16, body []byte) {
	f.t.Helper()
	p, err := sr.Encode(tag, body)
	if err != nil {
		f.t.Fatal(err)
	}
	f.raw(id, p)
}
func (f *routeFixture) read(id uint32) []byte {
	f.t.Helper()
	_ = f.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	p, err := wire.Read(f.conn, 8192)
	if err != nil || p.MsgID != id || p.Flags != wire.FlagPush {
		f.t.Fatalf("want push %d got %v, %v", id, p, err)
	}
	return p.Payload
}
func (f *routeFixture) event(g RouteGrant, id uint32) []byte {
	f.t.Helper()
	select {
	case e := <-f.events:
		if e.grant != g || e.id != id {
			f.t.Fatalf("wrong owner event %+v, want %s/%d", e, g.GrantID, id)
		}
		return e.body
	case <-time.After(time.Second):
		f.t.Fatal("no owner event")
	}
	return nil
}
func (f *routeFixture) none() {
	f.t.Helper()
	f.lobby()
	select {
	case v := <-f.events:
		f.t.Fatalf("unexpected owner event %+v", v)
	default:
	}
}
func (f *routeFixture) grant(key string, version uint64, other bool, owner int) RouteGrant {
	group := sr.Group
	var frame uint32 = sr.FPSFrame
	if other {
		group = "arena.alt/v1"
		frame += 100
	}
	spec, _ := f.dir.Group(group)
	return RouteGrant{Binding: f.binding, Group: group, Profile: spec.Profile, GrantID: key, AdmissionID: "admit-" + key, RunID: "room-" + key, InstallVersion: version, WorldEpoch: version, Seat: 11, Owner: f.owners[owner], FrameMessageID: frame, ExpiresUnixMilli: time.Now().Add(time.Minute).UnixMilli()}
}
func (f *routeFixture) install(g RouteGrant, replace string, tag uint16) {
	f.t.Helper()
	n, err := f.gate.InstallRoute(f.t.Context(), f.binding.Game, g, replace, g.InstallVersion)
	if n != tag || err != nil {
		f.t.Fatalf("install %s: tag=%d err=%v", g.GrantID, n, err)
	}
}
func (f *routeFixture) closed(g RouteGrant, tag uint16) {
	f.t.Helper()
	group, n, id, _, err := sr.DecodeClosed(f.read(sr.RouteClosed))
	if err != nil || n != tag || id != g.AdmissionID || group != g.Group {
		f.t.Fatalf("wrong close %s/%d/%s: %v", group, n, id, err)
	}
}
func (f *routeFixture) deliver(g RouteGrant, seq uint64, base bool, b string) error {
	return f.gate.DeliverRoute(f.t.Context(), g.Owner, RouteFrame{g, g.FrameMessageID, seq, base, []byte(b)})
}
func (f *routeFixture) active(g RouteGrant, tag uint16) {
	f.t.Helper()
	id := g.FrameMessageID - 2
	f.send(id, tag, nil)
	f.event(g, id)
	if err := f.deliver(g, 1, true, "baseline:"+g.GrantID); err != nil {
		f.t.Fatal(err)
	}
	n, b, err := sr.Decode(f.read(g.FrameMessageID))
	if err != nil || n != tag || string(b) != "baseline:"+g.GrantID {
		f.t.Fatalf("baseline %d %q %v", n, b, err)
	}
}

func TestSessionRouteRealTCPSharedTagsOrderedFenceAndOwnerSwitch(t *testing.T) {
	f := newRouteFixture(t)
	ctx := t.Context()
	a := f.grant("first", 1, false, 0)
	side := f.grant("independent", 1, true, 0)
	b := f.grant("second", 3, false, 1)
	c := f.grant("reused", 5, false, 0)
	input := bytes.Repeat([]byte{0x45}, 53)
	f.send(sr.FPSInput, 1, input)
	f.none()
	f.install(a, "", 1)
	f.install(a, "", 1)
	f.install(side, "", 2)
	f.active(side, 2)
	f.send(sr.FPSInput, 1, input)
	f.none()
	f.active(a, 1)
	f.send(sr.FPSStreamReady, 1, nil)
	f.send(sr.FPSInput, 1, input)
	if !bytes.Equal(f.event(a, sr.FPSInput), input) {
		t.Fatal("input changed")
	}
	f.lobby()
	// 旧帧已准入并可能已取出，唯独还没取得物理写权。撤销期间不能被写锁阻塞。
	f.gate.mu.Lock()
	s := f.gate.connections[f.binding.ConnectionNonce].session.(*tcpSession)
	f.gate.mu.Unlock()
	s.writeMu.Lock()
	err := f.deliver(a, 2, false, "delayed old frame")
	err = errors.Join(err, f.gate.RevokeRoute(ctx, f.binding.Game, f.binding, a.Group, a.GrantID, 2))
	s.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	f.closed(a, 1)
	f.install(b, "", 3)
	f.active(b, 3)
	f.send(sr.FPSInput, 1, input)
	f.send(sr.FPSInput, 3, input)
	if !bytes.Equal(f.event(b, sr.FPSInput), input) {
		t.Fatal("second owner input")
	}
	f.none() // no Fence / no Ack before wrap
	// 重放旧撤销得到清理成功，既不封新业务，也不改变另一组。
	if err = f.gate.RevokeRoute(ctx, f.binding.Game, f.binding, a.Group, a.GrantID, 2); err != nil {
		t.Fatal(err)
	}
	if err = f.deliver(a, 3, false, "late"); err == nil {
		t.Fatal("old owner callback reached new route")
	}
	f.send(sr.FPSInput+100, 2, input)
	f.event(side, sr.FPSInput+100)
	if err = f.gate.RevokeRoute(ctx, f.binding.Game, f.binding, b.Group, b.GrantID, 4); err != nil {
		t.Fatal(err)
	}
	f.closed(b, 3)
	pending := func() {
		t.Helper()
		tag, e := f.gate.InstallRoute(ctx, f.binding.Game, c, "", 5)
		if tag != 0 || !errors.Is(e, ErrRouteFencePending) {
			t.Fatalf("unsafe reuse: %d %v", tag, e)
		}
	}
	pending()
	tag, nonce, err := sr.DecodeFence(f.read(sr.RouteReuseFence))
	if tag != 1 || nonce == "" || err != nil {
		t.Fatal(tag, nonce, err)
	}
	bad, _ := sr.EncodeFence(tag, "old-nonce")
	f.raw(sr.RouteReuseFenceAck, bad)
	f.send(sr.FPSInput, 1, input)
	f.none()
	pending()
	ack, _ := sr.EncodeFence(tag, nonce)
	f.raw(sr.RouteReuseFenceAck, ack)
	f.send(sr.FPSInput, 1, input)
	f.none()
	f.install(c, "", 1)
	f.active(c, 1)
	if err = f.deliver(a, 4, false, "late after reuse"); err == nil {
		t.Fatal("stale callback")
	}
	f.send(sr.FPSInput, 1, input)
	f.event(c, sr.FPSInput)
	f.send(sr.FPSInput+100, 2, input)
	f.event(side, sr.FPSInput+100)
	f.none()
	// 再次转过同一号：上一轮真正的 nonce 也不能确认下一次 Fence。
	cur := c
	curTag := uint16(1)
	for i, want := range []uint16{3, 1} {
		next := f.grant(fmt.Sprintf("extra-%d", i), cur.InstallVersion+1, false, 1)
		if _, e := f.gate.InstallRoute(ctx, f.binding.Game, next, cur.GrantID, next.InstallVersion); !errors.Is(e, ErrRouteFencePending) {
			t.Fatal(e)
		}
		f.closed(cur, curTag)
		n, newNonce, e := sr.DecodeFence(f.read(sr.RouteReuseFence))
		if n != want || e != nil || newNonce == nonce {
			t.Fatal(n, newNonce, e)
		}
		f.raw(sr.RouteReuseFenceAck, ack)
		f.none()
		if _, e = f.gate.InstallRoute(ctx, f.binding.Game, next, cur.GrantID, next.InstallVersion); !errors.Is(e, ErrRouteFencePending) {
			t.Fatal("old ACK worked", e)
		}
		p, _ := sr.EncodeFence(n, newNonce)
		f.raw(sr.RouteReuseFenceAck, p)
		f.none()
		f.install(next, cur.GrantID, n)
		cur = next
		curTag = n
	}
}

func TestSessionRouteTrustExpiryVersionGapAndRelogin(t *testing.T) {
	f := newRouteFixture(t)
	ctx := t.Context()
	g := f.grant("a", 1, false, 0)
	other := g.Binding.Game
	other.Incarnation = "wrong-game-identity"
	if _, err := f.gate.InstallRoute(ctx, other, g, "", 1); err == nil {
		t.Fatal("wrong Game source")
	}
	for _, change := range []func(*RouteGrant){func(g *RouteGrant) { g.Profile = "wrong" }, func(g *RouteGrant) { g.Owner.Process.ServerID++ }, func(g *RouteGrant) { g.RunID = "foreign" }, func(g *RouteGrant) { g.FrameMessageID = sr.FPSInput }, func(g *RouteGrant) { g.ExpiresUnixMilli = 1 }, func(g *RouteGrant) { g.InstallVersion = 7 }} {
		bad := g
		change(&bad)
		if _, err := f.gate.InstallRoute(ctx, g.Binding.Game, bad, "", 1); err == nil {
			t.Fatalf("accepted altered grant %+v", bad)
		}
	}
	f.install(g, "", 1)
	wrong := g
	wrong.Seat++
	if _, err := f.gate.InstallRoute(ctx, g.Binding.Game, wrong, "", 1); err == nil {
		t.Fatal("conflicting same version")
	}
	if err := f.gate.RevokeRoute(ctx, other, f.binding, g.Group, g.GrantID, 2); err == nil {
		t.Fatal("unauthenticated revoke")
	}
	f.raw(sr.RouteClosed, []byte{1})
	f.raw(sr.RouteReuseFence, []byte{1})
	f.send(sr.FPSFrame, 1, []byte("fake frame"))
	f.raw(sr.FPSStreamReady, []byte{8, 1, 8, 1})
	f.send(sr.FPSInput, 1, []byte{1})
	f.none()
	if err := f.deliver(g, 1, true, "early"); err == nil {
		t.Fatal("early baseline")
	}
	f.active(g, 1)
	frame := RouteFrame{g, g.FrameMessageID, 2, false, []byte("delta")}
	badOwner := g.Owner
	badOwner.Process.Incarnation = "another-incarnation"
	if err := f.gate.DeliverRoute(ctx, badOwner, frame); err == nil {
		t.Fatal("forged owner")
	}
	wrongFrame := frame
	wrongFrame.MessageID = sr.FPSFrameShots
	if err := f.gate.DeliverRoute(ctx, g.Owner, wrongFrame); err == nil {
		t.Fatal("wrong format")
	}
	wrongFrame = frame
	wrongFrame.Grant.Seat++
	if err := f.gate.DeliverRoute(ctx, g.Owner, wrongFrame); err == nil {
		t.Fatal("wrong seat")
	}
	renewed := g
	renewed.ExpiresUnixMilli += 60000
	if tag, err := f.gate.InstallRoute(ctx, g.Binding.Game, renewed, "", 2); tag != 1 || err != nil {
		t.Fatal(tag, err)
	}
	if err := f.gate.DeliverRoute(ctx, g.Owner, frame); err != nil {
		t.Fatal(err)
	}
	f.read(sr.FPSFrame)
	if err := f.deliver(g, 4, false, "gap"); err == nil {
		t.Fatal("continued across gap")
	}
	f.closed(g, 1)
	f.send(sr.FPSInput, 1, make([]byte, 53))
	f.none()
	renewed.ExpiresUnixMilli++
	if _, err := f.gate.InstallRoute(ctx, g.Binding.Game, renewed, "", 3); err == nil {
		t.Fatal("renew resurrected retired grant")
	}
	late := f.grant("late", 8, false, 1)
	if err := f.gate.RevokeRoute(ctx, g.Binding.Game, f.binding, g.Group, late.GrantID, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := f.gate.InstallRoute(ctx, g.Binding.Game, late, "", 8); err == nil {
		t.Fatal("revoke lost before install")
	}
	fresh := f.grant("fresh", 10, false, 1)
	f.install(fresh, "", 2)
	f.active(fresh, 2)
	_ = f.conn.Close()
	f.login()
	if f.binding == fresh.Binding {
		t.Fatal("binding reused")
	}
	if err := f.deliver(fresh, 2, false, "old socket"); err == nil {
		t.Fatal("obsolete binding")
	}
	newLogin := f.grant("afterlogin", 1, false, 1)
	f.install(newLogin, "", 1)
	f.active(newLogin, 1)
	f.none()
}
