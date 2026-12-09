package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

const frameSessionConfig = `frame_policies:
    fc: {hz: 30, inputs: [7]}
    standalone: {hz: 60, inputs: [9], latest: [11]}
  delivery_policies:
    dl: {'8': [event, latest]}
    overlaps: {'7': [intent]}`

func sessionRuntime(t *testing.T, addr string) (*runtime, lobby.Relay) {
	t.Helper()
	t.Setenv(testKeyEnv, testKey)
	cfg := deliveryConfig(t, frameSessionConfig)
	cfg.Set("relay.advertise_addr", addr)
	mod := NewMod()
	if err := app.CheckConfig(cfg, mod); err != nil {
		t.Fatal(err)
	}
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	reg := deliveryRegistry(t, cfg, nil)
	if err := mod.Provide(reg); err != nil {
		t.Fatal(err)
	}
	rt := app.MustLookup[*runtime](reg, runtimeName)
	var ad lobby.Relay
	if err := json.Unmarshal([]byte(rt.advertiser.value()), &ad); err != nil {
		t.Fatal(err)
	}
	return rt, ad
}

func TestFrameSessionPairAdvertisement(t *testing.T) {
	rt, ad := sessionRuntime(t, "relay:7100")
	if ad.BootID != rt.server.Config().DeliveryBootID || !reflect.DeepEqual(ad.FrameSessionPairs, map[string][]string{"fc": {"dl"}}) || len(ad.FramePolicies) != 2 || len(ad.DeliveryPolicies) != 2 {
		t.Fatalf("not a pair-wise eligibility check: %s", rt.advertiser.value())
	}
}

func TestFrameSessionOldLobbyCannotAcknowledgeDualIdentity(t *testing.T) {
	n := newFakeNats()
	a := natsAdmission{client: n, subject: "v"}
	q := domain.AdmitRequest{Room: "r", Relay: "s", Account: "a", Delivery: "session", Policy: "dl", PolicyDigest: strings.Repeat("ab", 32), FramePolicy: "fc", FrameDigest: strings.Repeat("ef", 32), Generation: 1, Incarnation: "room", BootID: "boot"}
	if err := a.Admit(t.Context(), q); !errors.Is(err, domain.ErrAdmissionDenied) {
		t.Fatalf("trusted non-specific OK: %v", err)
	}
	n.setAnswer(func(_ context.Context, b []byte) ([]byte, error) {
		var got lobby.RelayVerifyRequest
		if err := json.Unmarshal(b, &got); err != nil {
			return nil, err
		}
		if got.PolicyDigest != q.PolicyDigest || got.FrameDigest != q.FrameDigest || got.BootID != q.BootID {
			t.Fatalf("lost joint identity on NATS: %+v", got)
		}
		return json.Marshal(lobby.RelayVerifyReply{OK: true, PolicyDigest: got.PolicyDigest})
	})
	if err := a.Admit(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}

// 使用实际 YAML → 生效的 Server → etcd 广告字节 → Lobby 创建与签票 → TCP 首帧 → NATS 验权往返。
// 网络仅 TCP 为实连接；Redis 目录、NATS/etcd 基础设施为进程内替身。
func TestFrameSessionAndRT2ActualAdmission(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().String()
	rt, ad := sessionRuntime(t, addr)
	rooms, err := lobby.NewMemoryRooms(time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	games := map[string]lobby.GameRule{"party": {MaxMembers: 4, Modes: map[string]lobby.ModeRule{"duel": {Delivery: "session", Policy: "dl"}, "cards": {Delivery: "session", Policy: "dl"}}, FramePolicies: map[string]string{"duel": "fc"}}}
	svc, err := lobby.New(lobby.Config{Games: games, Rooms: rooms, Tokens: bridgeTokens{"gt-host": "host", "gt-member": "member"}, Relays: bridgeRelays{ad}, Commands: dropCommands{}, Subject: "test", RelayTokenKey: []byte(testKey)})
	if err != nil {
		t.Fatal(err)
	}
	n := rt.nats.(*fakeNats)
	n.setAnswer(func(ctx context.Context, data []byte) ([]byte, error) {
		return svc.HandleRelayVerifyData(ctx, data), nil
	})
	go func() { _ = rt.server.Serve(ln) }()
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = rt.server.Shutdown(stop)
	})
	legacy, err := svc.CreateRoom(t.Context(), "gt-host", lobby.CreateRequest{Game: "party", Mode: "cards", Delivery: "session"})
	if err != nil || !strings.HasPrefix(legacy.Token, "rt2.") {
		t.Fatalf("legacy: %v", err)
	}
	dialWithToken(t, addr, "DL1\n"+legacy.Token).expectControl(t, wire.RelayOpWelcome, nil)
	joint, err := svc.CreateRoom(t.Context(), "gt-host", lobby.CreateRequest{Game: "party", Mode: "duel", Delivery: "session", FramePolicy: "fc"})
	if err != nil || !strings.HasPrefix(joint.Token, "rt3.") {
		t.Fatalf("joint: %v", err)
	}
	reject := func(prefix, signed string) {
		t.Helper()
		cl := dialWithToken(t, addr, prefix+signed)
		_ = cl.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		p, err := wire.ReadRelay(cl.reader, 0)
		if err != nil || p.RelayChannel() != wire.RelayControl || p.MsgID != wire.RelayOpClosed {
			t.Fatalf("invalid admission not closed: %+v, %v", p, err)
		}
	}
	reject("DL1\n", joint.Token)
	reject("FC1\n", joint.Token)
	reject("FC1\nDL1\n", legacy.Token)
	const dual = "FC1\nDL1\n"
	claims, err := token.Verify([]byte(testKey), joint.Token, ad.Instance, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// 前缀正确、HMAC 也正确的 rt2，借用组合房的同一组 host/代次/房间号，仍不能创建它。
	downgraded := claims
	downgraded.FramePolicy, downgraded.FrameDigest, downgraded.PolicyDigest, downgraded.BootID = "", "", "", ""
	oldTicket, err := token.Sign([]byte(testKey), downgraded)
	if err != nil {
		t.Fatal(err)
	}
	reject("DL1\n", oldTicket)
	for _, alter := range []func(*token.Claims){func(c *token.Claims) { c.BootID = "other-boot" }, func(c *token.Claims) { c.PolicyDigest = strings.Repeat("ff", 32) }, func(c *token.Claims) { c.FrameDigest = strings.Repeat("aa", 32) }} {
		c := claims
		alter(&c)
		s, err := token.Sign([]byte(testKey), c)
		if err != nil {
			t.Fatal(err)
		}
		reject(dual, s)
	}
	host := dialWithToken(t, addr, dual+joint.Token)
	_ = host.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	first, err := wire.ReadRelay(host.reader, 0)
	if err != nil || first.RelayChannel() != wire.RelayControl || first.MsgID != wire.RelayOpWelcome {
		t.Fatalf("joint host expected Welcome; got %+v %v", first, err)
	}
	member, err := svc.JoinRoom(t.Context(), "gt-member", joint.Room.ID, lobby.JoinRequest{Game: "party", Delivery: "session", FramePolicy: "fc"})
	if err != nil {
		t.Fatal(err)
	}
	dialWithToken(t, addr, dual+member.Token).expectControl(t, wire.RelayOpWelcome, nil)
}
