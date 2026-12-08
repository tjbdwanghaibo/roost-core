package gateway

import (
	"context"
	"net"
	"testing"
	"time"
)

// 两种部署都从认证结果取 sid，不能按地址、账号、原服或 SessionID 去重。
func onlineTestAuth(_ context.Context, ticket string, _ net.Addr) (Principal, error) {
	p := Principal{ServerID: 2, PlayerID: 7, SessionID: ticket}
	switch ticket {
	case "other-player":
		p.PlayerID = 8
	case "foreign":
		p.ServerID, p.PlayerID = 3, 9
	case "guest":
		p.PlayerID = 0
	case "negative":
		p.PlayerID = -1
	case "unknown-sid":
		p.ServerID = 0
	}
	return p, nil
}

type onlineCounter interface{ OnlinePlayerCount(int32) (int, bool) }

func expectOnline(t *testing.T, source onlineCounter, sid int32, want int) {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for {
		n, known := source.OnlinePlayerCount(sid)
		if known && n == want {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("sid %d: online = %d/%t, want %d/true", sid, n, known, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestOnlinePlayersEmbeddedTCPAndWebSocket(t *testing.T) {
	rt := NewTCPRuntime(nil, time.Second)
	if _, known := rt.OnlinePlayerCount(2); known {
		t.Fatal("unattached runtime returned a known count")
	}
	cfg := DefaultTCPConfig()
	cfg.Addr = "127.0.0.1:0"
	withWebSocket(&cfg)
	s, err := NewTCPServer(cfg, emptyTCPDispatch, AuthenticatorFunc(onlineTestAuth))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectRuntime(rt); err != nil {
		t.Fatal(err)
	}
	var pendingCount int
	if err := s.ConnectHandshake(handshakeTestHooks{
		before: func(context.Context, ConnectionSession, string) error { return nil },
		after: func(_ context.Context, session ConnectionSession) error {
			if session.Principal().SessionID == "refused" {
				pendingCount, _ = rt.OnlinePlayerCount(2)
				return ErrBindingHeld
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	_ = dialTCPClient(t, s, 0) // 只连 socket，未认证。
	expectOnline(t, rt, 2, 0)
	if handshakeOutcome(t, s, dialPendingGeneration(t, s, "guest", 1)) {
		t.Fatal("guest got an ACK")
	}
	// 等待确认拒绝的生命周期真正退出后再检验，避免读到回调之前的值。
	closed := make(chan struct{}, 1)
	unsubscribe := rt.OnSessionClosed(func(event TCPSessionClosed) {
		if event.SessionID == "refused" {
			closed <- struct{}{}
		}
	})
	defer unsubscribe()
	_ = dialAuthenticated(t, s, "refused")
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("AfterACK refusal was not closed")
	}
	if pendingCount != 0 {
		t.Fatalf("activating connection counted: %d", pendingCount)
	}
	old := dialAuthenticated(t, s, "mobile")
	expectOnline(t, rt, 2, 1)
	desktop := authenticate(t, s, dialWebSocketClient(t, s, 0), "desktop")
	other := dialAuthenticated(t, s, "other-player")
	expectOnline(t, rt, 2, 2)
	foreign := dialAuthenticated(t, s, "foreign")
	expectOnline(t, rt, 3, 1)
	for _, token := range []string{"negative", "unknown-sid"} {
		_ = dialAuthenticated(t, s, token)
	}
	// 同 SessionID 顶号，旧代迟到的摘除不影响新代。
	s.mu.RLock()
	oldSession := s.sessions["mobile"]
	s.mu.RUnlock()
	fresh := dialAuthenticated(t, s, "mobile")
	_ = old.Close()
	s.forgetSession(oldSession)
	_ = desktop.Close()
	_ = other.Close()
	expectOnline(t, rt, 2, 1)
	_ = fresh.Close()
	expectOnline(t, rt, 2, 0)
	expectOnline(t, rt, 3, 1)
	_ = foreign.Close()
	_ = dialAuthenticated(t, s, "mobile")
	expectOnline(t, rt, 2, 1)
}

func TestOnlinePlayersStandaloneGate(t *testing.T) {
	broker := newLoopbackBroker()
	identity := packetTestBinding()
	auth := AuthenticatorFunc(onlineTestAuth)
	activated := make(chan Binding, 16)
	var game *GameIngress
	var during int
	game = startStandaloneGame(t, broker, identity.Game, auth, func(b Binding) {
		if b.SessionID == "mobile" {
			during, _ = game.OnlinePlayerCount(2)
		}
		activated <- b
	})
	s := startStandaloneGate(t, broker, identity.Gate, identity.Game, auth, withWebSocket)
	if _, known := game.OnlinePlayerCount(3); known {
		t.Fatal("game claimed to measure another sid")
	}
	_ = dialTCPClient(t, s, 0)
	expectOnline(t, game, 2, 0)
	for _, ticket := range []string{"guest", "foreign"} {
		if handshakeOutcome(t, s, dialPendingGeneration(t, s, ticket, 1)) {
			t.Fatalf("invalid %s binding got an ACK", ticket)
		}
	}
	connect := func(ticket string, ws bool) (net.Conn, Binding) {
		t.Helper()
		var c net.Conn
		if ws {
			c = authenticate(t, s, dialWebSocketClient(t, s, 0), ticket)
		} else {
			c = dialAuthenticated(t, s, ticket)
		}
		// 收到业务回包，证明激活完整成功，再断言计数。
		if err := echoRequest(s, c, 2); err != nil {
			t.Fatal(err)
		}
		select {
		case b := <-activated:
			return c, b
		case <-time.After(2 * time.Second):
			t.Fatal("missing activation")
			return nil, Binding{}
		}
	}
	old, retired := connect("mobile", false)
	if during != 0 {
		t.Fatalf("OnActive counted before success: %d", during)
	}
	expectOnline(t, game, 2, 1)
	desktop, _ := connect("desktop", true)
	expectOnline(t, game, 2, 1)
	other, _ := connect("other-player", false)
	expectOnline(t, game, 2, 2)
	if n := game.SessionCount(); n != 3 {
		t.Fatalf("session count = %d, want 3", n)
	}
	fresh, _ := connect("mobile", false)
	_ = old.Close()
	late := game.handleControl(context.Background(), ControlRequest{Version: InternalVersion, Operation: Unbind, Binding: retired}, time.Now())
	if late.Outcome != Completed {
		t.Fatalf("late close not idempotent: %+v", late)
	}
	_ = desktop.Close()
	_ = other.Close()
	expectOnline(t, game, 2, 1)
	_ = fresh.Close()
	expectOnline(t, game, 2, 0)
	_, b := connect("mobile", true)
	expectOnline(t, game, 2, 1)
	// 已到期、尚未由 sweep 摘掉的绑定不能继续贡献人数。
	game.bindings.mu.Lock()
	game.bindings.bySession[b.SessionID].leaseUntil = time.Now().Add(-time.Second)
	game.bindings.mu.Unlock()
	expectOnline(t, game, 2, 0)
}
