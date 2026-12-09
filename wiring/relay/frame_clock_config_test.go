package relay

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
)

func TestFrameConfigAdvertisement(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	cfg := deliveryConfig(t, `frame_policies:
    duel_v1: {hz: 60, inputs: [1, 42], latest: [4294967295]}
    practice: {hz: 30, inputs: [1]}`)
	mod := NewMod()
	if err := app.CheckConfig(cfg, mod); err != nil {
		t.Fatal(err)
	}
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	r := deliveryRegistry(t, cfg, nil)
	if err := mod.Provide(r); err != nil {
		t.Fatal(err)
	}
	rt := app.MustLookup[*runtime](r, runtimeName)
	active := rt.server.Config()
	want := map[string]wire.FrameClockPolicy{"duel_v1": {Hz: 60, Inputs: []uint32{1, 42}, Latest: []uint32{4294967295}}, "practice": {Hz: 30, Inputs: []uint32{1}}}
	if !reflect.DeepEqual(active.FramePolicies, want) {
		t.Fatalf("active clock policies: %+v", active.FramePolicies)
	}
	var ad lobby.Relay
	if err := json.Unmarshal([]byte(rt.advertiser.value()), &ad); err != nil {
		t.Fatal(err)
	}
	if ad.BootID == "" || ad.BootID != active.DeliveryBootID || len(ad.DeliveryProfiles) != 0 || len(ad.FramePolicies) != len(want) {
		t.Fatalf("bad FC-only advertisement: %+v", ad)
	}
	for name, p := range want {
		if got := ad.FramePolicies[name]; got.Hz != p.Hz || got.Digest != p.Digest() {
			t.Errorf("%s advertised %+v", name, got)
		}
	}
	for _, bad := range []string{`{'*': {hz: 60, inputs: [1]}}`, `{p: {hz: 0, inputs: [1]}}`, `{p: {hz: 59, inputs: [1]}}`, `{p: {hz: 60, latest: [2]}}`, `{p: {hz: 60, inputs: [1, 1]}}`, `{p: {hz: 30, inputs: [0]}}`, `{p: {hz: 30, inputs: [1], latest: [1]}}`, `{p: {hz: 30, inputs: [4294967296]}}`} {
		x := deliveryConfig(t, "frame_policies: "+bad)
		for _, err := range []error{app.CheckConfig(x, mod), mod.Init(x)} {
			if err == nil || !strings.Contains(err.Error(), "relay.frame_policies") {
				t.Errorf("invalid %s: %v", bad, err)
			}
		}
	}
}

func TestFrameAdmissionRequestFields(t *testing.T) {
	n := newFakeNats()
	req := domain.AdmitRequest{Room: "r", Account: "host", Relay: "fc-1", Create: true, FramePolicy: "p", FrameDigest: strings.Repeat("aa", 32), BootID: "owner"}
	if err := (natsAdmission{client: n, subject: "verify"}).Admit(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var got lobby.RelayVerifyRequest
	want := lobby.RelayVerifyRequest{Room: req.Room, Account: req.Account, Relay: req.Relay, Create: true, FramePolicy: req.FramePolicy, FrameDigest: req.FrameDigest, BootID: req.BootID}
	if err := json.Unmarshal(n.lastRequest().data, &got); err != nil || got != want {
		t.Fatalf("NATS admission: %+v, %v; want %+v", got, err, want)
	}
}

// 使用真正的 TCP 首帧/签名/Lobby 验权；目录与 NATS 传输用替身，不替换控制面的检查。
func TestFrameOrdinaryLobbyRelayAdmission(t *testing.T) {
	ctx := t.Context()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	addr := listener.Addr().String()
	rooms, err := lobby.NewMemoryRooms(time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	p := wire.FrameClockPolicy{Hz: 30, Inputs: []uint32{2}}
	const name = "ball_v1"
	const boot = "process-owning-room"
	svc, err := lobby.New(lobby.Config{Games: map[string]lobby.GameRule{"party": {MaxMembers: 4, FramePolicies: map[string]string{"ball": name}}}, Rooms: rooms,
		Tokens: bridgeTokens{"gt-host": "host", "gt-member": "member"}, Relays: bridgeRelays{{Instance: "fc-1", TCPAddr: addr, BootID: boot, FramePolicies: map[string]lobby.FramePolicyAd{name: {Hz: p.Hz, Digest: p.Digest()}}}}, Commands: dropCommands{}, Subject: "test", RelayTokenKey: []byte(testKey)})
	if err != nil {
		t.Fatal(err)
	}
	bridge := lobbyBridge{t: t, lobby: svc, crash: &atomic.Bool{}}
	s, err := domain.NewServer(domain.Config{Instance: "fc-1", TokenKey: []byte(testKey), DeliveryBootID: boot, FramePolicies: map[string]wire.FrameClockPolicy{name: p}}, bridge, natsAdmission{client: bridge, subject: "test.verify"})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(listener) }()
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Shutdown(stop)
	})
	fc, err := svc.CreateRoom(ctx, "gt-host", lobby.CreateRequest{Game: "party", Mode: "ball", FramePolicy: name})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := svc.CreateRoom(ctx, "gt-host", lobby.CreateRequest{Game: "party", Mode: "practice"})
	if err != nil {
		t.Fatal(err)
	}
	const hello = "FC1\n"
	refused := []byte{byte(wire.RelayReasonTokenRejected)}
	dialWithToken(t, addr, fc.Token).expectControl(t, wire.RelayOpClosed, refused)
	dialWithToken(t, addr, hello+plain.Token).expectControl(t, wire.RelayOpClosed, refused)
	dialWithToken(t, addr, plain.Token).expectControl(t, wire.RelayOpWelcome, nil)
	host := dialWithToken(t, addr, hello+fc.Token)
	_ = host.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	first, err := wire.ReadRelay(host.reader, 0)
	if err != nil || first.RelayChannel() != wire.RelayControl || first.MsgID != wire.RelayOpWelcome {
		t.Fatalf("FC1 host did not pass Lobby admission (want Welcome): %+v, %v", first, err)
	}
	// 首个建房报告也必须已绑定启动身份；不能依赖后续成员进出补救。
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec, _, err := rooms.Get(ctx, fc.Room.ID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.RelaySeq > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("FC opening heartbeat missing/has no owner BootID")
		}
		time.Sleep(5 * time.Millisecond)
	}
	guest, err := svc.JoinRoom(ctx, "gt-member", fc.Room.ID, lobby.JoinRequest{Game: "party", FramePolicy: name})
	if err != nil {
		t.Fatal(err)
	}
	client := dialWithToken(t, addr, hello+guest.Token)
	client.expectControl(t, wire.RelayOpWelcome, nil)
	// 事件同样要到达同一启动进程的目录记录，否则 ListRooms / 席位将在 TTL 后失效。
	deadline = time.Now().Add(2 * time.Second)
	for {
		rec, _, err := rooms.Get(ctx, fc.Room.ID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.RelaySeq > 0 && len(rec.Members) == 2 && rec.Members[1].Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("FC report did not bind to frozen boot: %+v", rec)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// 离开命令只允许当前 boot。旧命令不应驱逐成员，真的命令应关闭它。
	handleCommand(s, []byte(`{"type":"leave","room":"`+fc.Room.ID+`","account":"member","boot_id":"wrong"}`))
	ping := []byte("alive")
	if err := wire.WriteRelay(client.conn, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing, Payload: ping}}, 0); err != nil {
		t.Fatal(err)
	}
	client.expectControl(t, wire.RelayOpPong, ping)
	handleCommand(s, []byte(`{"type":"leave","room":"`+fc.Room.ID+`","account":"member","boot_id":"`+boot+`"}`))
	client.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLeft)})
}
