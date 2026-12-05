package relay

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 两次真实 TCP 接入，第二个 Relay 接管相同房间并保留该席位；只替换存储和 NATS / etcd。
// 命令从 Server.Init 注册的订阅进入，并读取实际发布的离席回执。
func TestLeaveCommandFencesRecoveredSeatAndPreservesLegacy(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	store := delivery.NewMemoryStore() // 只用于模拟跨进程 CAS；正式部署的 R3 检查另测。
	boot := func() *Server {
		t.Helper()
		cfg := deliveryConfig(t, deliveryTestPolicies)
		cfg.Set("relay.host_idle_timeout", "20s")
		m, r := NewMod(), deliveryRegistry(t, cfg, nil)
		if err := m.Init(cfg); err != nil {
			t.Fatal(err)
		}
		m.domain.DeliveryStore = store
		if err := m.Provide(r); err != nil {
			t.Fatal(err)
		}
		s := NewServer()
		if err := s.Init(r); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			stop, release := context.WithTimeout(context.Background(), 5*time.Second)
			defer release()
			if err := s.Shutdown(stop); err != nil {
				t.Error(err)
			}
		})
		return s
	}
	const room, incarnation = "bound-room", "unique-incarnation"
	join := func(s *Server, acct string, role token.Role, generation uint64) *relayClient {
		t.Helper()
		ticket, err := token.Sign([]byte(testKey), token.Claims{Room: room, Account: acct, Role: role, Relay: "relay-3", MaxMembers: 4, ExpiresAt: time.Now().Add(time.Minute), Delivery: "recoverable", Policy: "party-v1", Incarnation: incarnation, Generation: generation})
		if err != nil {
			t.Fatal(err)
		}
		c := dialWithToken(t, s.Addr().String(), "DL1\n"+ticket)
		c.expectControl(t, wire.RelayOpWelcome, nil)
		return c
	}
	ping := func(c *relayClient) {
		t.Helper()
		if err := wire.WriteRelay(c.conn, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing, Payload: []byte("alive")}}, 0); err != nil {
			t.Fatal(err)
		}
		c.expectControl(t, wire.RelayOpPong, []byte("alive"))
	}
	s1 := boot()
	host := join(s1, "host", token.RoleHost, 1)
	join(s1, "guest", token.RoleMember, 1)
	host.expectControl(t, wire.RelayOpMemberJoined, nil)
	checkpoint, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Meta: wire.DeliveryMeta{Generation: 1}, Body: []byte("initial checkpoint")})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.WriteRelay(host.conn, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpDeliveryUp, Payload: checkpoint}}, 0); err != nil {
		t.Fatal(err)
	}
	ping(host)
	s2 := boot()
	guest := join(s2, "guest", token.RoleMember, 2)
	current := s2.Relay().Config().DeliveryBootID
	send := func(cmd lobby.RelayCommand) {
		t.Helper()
		b, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		s2.rt.nats.(*fakeNats).deliver(t, s2.rt.commandSubject, string(b))
	}
	valid := lobby.RelayCommand{Type: lobby.CommandLeave, Room: room, Account: "guest", Incarnation: incarnation, Generation: 2, BootID: current, LeaveSeq: 1}
	for _, cmd := range []lobby.RelayCommand{
		{Type: lobby.CommandLeave, Room: room, Account: "guest"},                                                           // 未绑定的旧消息也不能踢新房间的席位。
		{Type: lobby.CommandLeave, Room: room, Account: "guest", Incarnation: incarnation, Generation: 2, BootID: current}, // 匹配写者但缺序号
		{Type: lobby.CommandLeave, Room: room, Account: "guest", Incarnation: incarnation, Generation: 1, BootID: current, LeaveSeq: 1},
		{Type: lobby.CommandLeave, Room: room, Account: "guest", Incarnation: incarnation, Generation: 2, BootID: s1.Relay().Config().DeliveryBootID, LeaveSeq: 1},
		{Type: lobby.CommandLeave, Room: room, Account: "guest", Incarnation: "other", Generation: 2, BootID: current, LeaveSeq: 1},
	} {
		send(cmd)
		ping(guest)
	}
	// 留另一个连接承接换主，否则删除唯一候选会关闭房间，无法检验真正重进后重复消息无害。
	join(s2, "host", token.RoleHost, 2)
	send(valid)
	guest.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLeft)})
	s2.rt.nats.(*fakeNats).waitReport(t, "t.lobby.events", func(r domain.Report) bool {
		return r.Type == domain.EventMemberLeft && r.Room == room && r.Account == "guest" && r.Reason == "left" &&
			r.Incarnation == incarnation && r.Generation == 2 && r.BootID == current && r.LeaveSeq == 1
	})
	fresh := join(s2, "guest", token.RoleMember, 2)
	send(valid)
	ping(fresh)
	// 同一个支持 DL1 的实例仍处理 rt1 房间原样的 leave。
	dialRelay(t, s2.Addr().String(), "legacy-room", "h", token.RoleHost)
	oldGuest := dialRelay(t, s2.Addr().String(), "legacy-room", "g", token.RoleMember)
	send(lobby.RelayCommand{Type: lobby.CommandLeave, Room: "legacy-room", Account: "g"})
	oldGuest.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLeft)})
}
