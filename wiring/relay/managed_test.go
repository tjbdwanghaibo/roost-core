package relay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
)

// 只替换消息总线与持久目录；客户端到 Relay 始终走真实 TCP 帧，验权/报告/停服走生产 JSON 消费者。
type managedBridge struct {
	dropCommands
	server *domain.Server
}

func (b *managedBridge) RequestContext(_ context.Context, subject string, data []byte) ([]byte, error) {
	if subject != "test.lobby.relay.r" || !handleCommand(b.server, data) {
		return nil, errors.New("stop not applied")
	}
	return data, nil
}

func managedFixture(t *testing.T, afterApproval func()) (*lobby.Service, *domain.Server) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rooms, err := lobby.NewMemoryRooms(time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopBridge := &managedBridge{}
	svc, err := lobby.New(lobby.Config{Games: map[string]lobby.GameRule{"party": {MaxMembers: 4}}, Rooms: rooms, Tokens: bridgeTokens{"gt-host": "h"}, Relays: bridgeRelays{{Instance: "r", TCPAddr: ln.Addr().String(), ManagedBoot: "boot"}}, Commands: stopBridge, Subject: "test.lobby", RelayTokenKey: []byte(testKey)})
	if err != nil {
		t.Fatal(err)
	}
	bridge := lobbyBridge{t: t, lobby: svc, crash: &atomic.Bool{}}
	admit := natsAdmission{client: bridge, subject: lobby.VerifySubject("test.lobby")}
	srv, err := domain.NewServer(domain.Config{Instance: "r", TokenKey: []byte(testKey), DeliveryBootID: "boot", HostIdleTimeout: time.Minute}, bridge, domain.AdmissionFunc(func(ctx context.Context, req domain.AdmitRequest) error {
		err := admit.Admit(ctx, req)
		if err == nil && afterApproval != nil {
			afterApproval()
		}
		return err
	}))
	if err != nil {
		t.Fatal(err)
	}
	stopBridge.server = srv
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	})
	return svc, srv
}

func managedPlan(id string) lobby.ManagedSpec {
	return lobby.ManagedSpec{ID: id, Game: "party", Mode: "duel", Host: "h", Accounts: []string{"h", "m"}, UntilUnix: time.Now().Add(time.Minute).Unix()}
}

func personal(t *testing.T, s *lobby.Service, plan lobby.ManagedSpec, account string) lobby.Ticket {
	t.Helper()
	ticket, err := s.ManagedTicket(t.Context(), plan, account)
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}
func seated(t *testing.T, ticket lobby.Ticket) *relayClient {
	t.Helper()
	c := dialWithToken(t, ticket.RelayAddr, ticket.Token)
	c.expectControl(t, wire.RelayOpWelcome, nil)
	return c
}
func assertDisconnected(t *testing.T, c *relayClient) {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if p, err := wire.ReadRelay(c.reader, 0); err == nil {
		t.Fatalf("old seat still received a frame: %+v", p)
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal("socket stayed open")
	}
}
func exchangeManaged(t *testing.T, host, member *relayClient, value string) {
	t.Helper()
	input := &wire.Packet{Flags: wire.FlagRelayGame, MsgID: 25, Payload: []byte(value)}
	if err := wire.WriteRelay(member.conn, []*wire.Packet{input}, 0); err != nil {
		t.Fatal(err)
	}
	host.expectData(t, wire.RelayGame, 25, 2, value)
	input.Seq = 2
	if err := wire.WriteRelay(host.conn, []*wire.Packet{input}, 0); err != nil {
		t.Fatal(err)
	}
	member.expectData(t, wire.RelayGame, 25, 1, value)
}

// 既在内存夹具里跑，也在集成测试中用真实 Lobby Mod、Redis、NATS、etcd、Relay Mod 重跑。
func exerciseManaged(t *testing.T, svc *lobby.Service) {
	t.Helper()
	ctx := t.Context()
	first, second := managedPlan("game/launch:1"), managedPlan("game/launch:2")
	open := func(p lobby.ManagedSpec) (lobby.Ticket, *relayClient, *relayClient) {
		t.Helper()
		if err := svc.OpenManaged(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := svc.OpenManaged(ctx, p); err != nil {
			t.Fatal(err)
		}
		ht := personal(t, svc, p, "h")
		host := seated(t, ht)
		m := seated(t, personal(t, svc, p, "m"))
		host.expectControl(t, wire.RelayOpMemberJoined, nil)
		return ht, host, m
	}
	old, h1, m1 := open(first)
	exchangeManaged(t, h1, m1, "first")
	fresh, h2, m2 := open(second)
	if fresh.Room.ID == old.Room.ID {
		t.Fatal("two plans shared a relay room")
	}
	exchangeManaged(t, h2, m2, "second")
	if err := svc.EndManaged(ctx, first); err != nil {
		t.Fatal(err)
	}
	assertDisconnected(t, h1)
	assertDisconnected(t, m1)
	dialWithToken(t, old.RelayAddr, old.Token).expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonRoomNotFound)})
	if err := svc.EndManaged(ctx, first); err != nil {
		t.Fatal(err)
	}
	exchangeManaged(t, h2, m2, "second stays open")
	if err := svc.EndManaged(ctx, second); err != nil {
		t.Fatal(err)
	}
}
func TestManagedR1OverTCP(t *testing.T) { svc, _ := managedFixture(t, nil); exerciseManaged(t, svc) }
func TestManagedHardExpiryWithoutEnd(t *testing.T) {
	svc, _ := managedFixture(t, nil)
	plan := managedPlan("expiring")
	plan.UntilUnix = time.Now().Unix() + 2
	if err := svc.OpenManaged(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	h := seated(t, personal(t, svc, plan, "h"))
	m := seated(t, personal(t, svc, plan, "m"))
	h.expectControl(t, wire.RelayOpMemberJoined, nil)
	assertDisconnected(t, h)
	assertDisconnected(t, m)
	if err := svc.OpenManaged(t.Context(), plan); !errors.Is(err, lobby.ErrRoomMissing) {
		t.Fatalf("expired plan: %v", err)
	}
}
func TestManagedEndFencesAlreadyApprovedHost(t *testing.T) {
	approved, resume := make(chan struct{}), make(chan struct{})
	svc, srv := managedFixture(t, func() { close(approved); <-resume })
	plan := managedPlan("in-flight")
	if err := svc.OpenManaged(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	ht := personal(t, svc, plan, "h")
	host := dialWithToken(t, ht.RelayAddr, ht.Token)
	select {
	case <-approved:
	case <-time.After(2 * time.Second):
		close(resume)
		t.Fatal("host did not reach approval barrier")
	}
	err := svc.EndManaged(t.Context(), plan)
	close(resume)
	if err != nil {
		t.Fatal(fmt.Errorf("end before relay allocation: %w", err))
	}
	host.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonRoomNotFound)})
	if srv.Stats().Rooms != 0 {
		t.Fatal("late host re-created room")
	}
}
