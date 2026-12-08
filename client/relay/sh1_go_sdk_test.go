package relay_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	relaysvc "github.com/tjbdwanghaibo/roost-core/service/relay"
)

// Tap the SDK side of a real loopback TCP socket. Record bytes, not calls/packet boundaries;
// the only fault injection is pausing one old-socket Write while that socket is disconnected.
type sh1Tap struct {
	net.Conn
	mu       sync.Mutex
	up, down []byte
	stall    func()
}

func sh1Dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, e := (&net.Dialer{}).DialContext(ctx, network, address)
	if e != nil {
		return nil, e
	}
	return &sh1Tap{Conn: conn}, nil
}
func (s *sh1Tap) Read(b []byte) (int, error) {
	n, err := s.Conn.Read(b)
	s.mu.Lock()
	s.down = append(s.down, b[:n]...)
	s.mu.Unlock()
	return n, err
}
func (s *sh1Tap) Write(b []byte) (int, error) {
	s.mu.Lock()
	stall := s.stall
	s.stall = nil
	s.mu.Unlock()
	if stall != nil {
		stall()
	}
	n, err := s.Conn.Write(b)
	s.mu.Lock()
	s.up = append(s.up, b[:n]...)
	s.mu.Unlock()
	return n, err
}
func (s *sh1Tap) take() (up, down []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, down, s.up, s.down = s.up, s.down, nil, nil
	return
}
func sh1RS(t *testing.T, flags byte, op, slot uint32, body []byte) []byte {
	t.Helper()
	b, err := wire.EncodeRelay([]*wire.Packet{{Flags: flags, MsgID: op, Seq: slot, Payload: body}}, wire.DefaultMaxPayload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func sh1Exact(t *testing.T, label string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: got %x, want %x", label, got, want)
	}
}

// Decode only the leading token, without logging its contents. Everything else is compared byte-for-byte.
func sh1AfterToken(t *testing.T, up []byte) []byte {
	t.Helper()
	r := bytes.NewReader(up)
	p, e := wire.ReadRelay(r, wire.DefaultMaxPayload)
	if e != nil || p.Flags != 0 || p.MsgID != 0 || p.Seq != 0 || !bytes.HasPrefix(p.Payload, []byte("rt1.")) {
		t.Fatal("connection did not start with a normal RS token")
	}
	return up[len(up)-r.Len():]
}

// A disabled Relay has the old server's extension behavior (unknown Offer ignored). The
// first ticket's stale hint must not block play; rejoin obtains a real, unadvertised ticket.
func TestSH1RealRSOnlyRelayIgnoresStaleAdvert(t *testing.T) {
	t.Setenv("ROOST_REDIS_TEST_ADDR", "")
	t.Setenv("ROOST_DATAENGINE_IT_REDIS_ADDR", "")
	peer := startPeer(t, relaysvc.Config{HostIdleTimeout: time.Minute, IdleTimeout: time.Minute})
	host, _, id := openRoom(t, peer, "rs-only", sdk.Options{HostPingInterval: time.Hour}, nil)
	member := newPlayer(t, peer, "stale-hint", sdk.Options{ShortHeader: true, Dial: sh1Dial, PingInterval: time.Hour,
		Reconnect: sdk.ReconnectPolicy{MinBackoff: time.Millisecond, MaxAttempts: 3}})
	ticket, err := member.lobby.JoinRoom(context.Background(), id, sdk.JoinRoomRequest{Game: game})
	if err != nil || ticket.ShortHeader {
		t.Fatalf("old route must not advertise SH1: %v", err)
	}
	ticket.ShortHeader = true // inject only a stale hint, not an Accept or any transport bytes
	w := member.connect(ticket)
	for i := range 2 {
		m := member.lastConn().(*sh1Tap)
		recv(t, host.joined, "join at RS-only host")
		if err := member.client.SendRoom(1, 41, nil); err != nil {
			t.Fatal(err)
		}
		mustFrame(t, recv(t, host.room, "no Accept needed"), wire.RelayRoom, w.Slot, 41, "")
		if err := host.client.SendGame(w.Slot, 40, nil); err != nil {
			t.Fatal(err)
		}
		mustFrame(t, recv(t, member.game, "RS down from old relay"), wire.RelayGame, 1, 40, "")
		up, down := m.take()
		expected := sh1RS(t, wire.FlagRelayRoom, 41, 1, nil)
		if i == 0 {
			expected = append(sh1RS(t, wire.FlagRelayControl, 88, 0, []byte{1}), expected...)
		}
		sh1Exact(t, "initial stale hint offers once; refreshed ticket never offers", sh1AfterToken(t, up), expected)
		r := bytes.NewReader(down)
		if p, e := wire.ReadRelay(r, wire.DefaultMaxPayload); e != nil || p.MsgID != wire.RelayOpWelcome {
			t.Fatal("missing Welcome")
		}
		sh1Exact(t, "only RS gameplay after Welcome, no Accept", down[len(down)-r.Len():], sh1RS(t, wire.FlagRelayGame, 40, 1, nil))
		if i == 0 {
			if e := m.Close(); e != nil {
				t.Fatal(e)
			}
			w = recv(t, member.reconnected, "RS-only rejoin")
		}
	}
}

func TestSH1RealGoSDKMixedAndReconnect(t *testing.T) {
	t.Setenv("ROOST_REDIS_TEST_ADDR", "")
	t.Setenv("ROOST_DATAENGINE_IT_REDIS_ADDR", "")
	peer := startPeer(t, relaysvc.Config{ShortHeader: true, HostIdleTimeout: time.Minute, IdleTimeout: time.Minute})
	quiet := sdk.Options{Dial: sh1Dial, PingInterval: time.Hour, HostPingInterval: time.Hour}
	host := newPlayer(t, peer, "sh1-rs", quiet) // zero-value option: old 16-byte RS in both directions
	ticket, err := host.lobby.CreateRoom(context.Background(), sdk.CreateRoomRequest{Game: game, Mode: "duel"})
	if err != nil || !ticket.ShortHeader {
		t.Fatalf("ordinary create did not advertise short_header: %v", err)
	}
	host.connect(ticket)
	h := host.lastConn().(*sh1Tap)
	quiet.ShortHeader = true
	quiet.Reconnect = sdk.ReconnectPolicy{MaxAttempts: 3, MinBackoff: time.Millisecond}
	member := newPlayer(t, peer, "sh1-opt-in", quiet)
	pongs := make(chan sdk.Frame, 2)
	member.client.OnControl(wire.RelayOpPong, func(f sdk.Frame) { pongs <- f })
	barrier := func() {
		t.Helper()
		if err := member.client.SendControl(wire.RelayOpPing, 0, []byte("b")); err != nil {
			t.Fatal(err)
		}
		mustFrame(t, recv(t, pongs, "Pong after Accept"), wire.RelayControl, 0, wire.RelayOpPong, "b")
	}
	ping := sh1RS(t, wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("b"))
	pong := sh1RS(t, wire.FlagRelayControl, wire.RelayOpPong, 0, []byte("b"))
	welcome := member.join(ticket.Room.ID, "")
	if !member.ticket.ShortHeader || welcome.HostSlot != 1 || welcome.Slot != 2 {
		t.Fatalf("expected advertised ordinary join, welcome %+v", welcome)
	}
	m := member.lastConn().(*sh1Tap)
	recv(t, host.joined, "member joined")
	barrier()
	offer := sh1RS(t, wire.FlagRelayControl, 88, 0, []byte{1})
	accept := sh1RS(t, wire.FlagRelayControl, 73, 0, []byte{1})
	hup, _ := h.take()
	mup, mdown := m.take()
	sh1Exact(t, "default client never offered", sh1AfterToken(t, hup), nil)
	sh1Exact(t, "one Offer on first socket", sh1AfterToken(t, mup), bytes.Join([][]byte{offer, ping}, nil))
	first := bytes.NewReader(mdown)
	if p, err := wire.ReadRelay(first, wire.DefaultMaxPayload); err != nil || p.MsgID != wire.RelayOpWelcome {
		t.Fatal("missing RS Welcome")
	}
	sh1Exact(t, "RS Accept directly after Welcome", mdown[len(mdown)-first.Len():], bytes.Join([][]byte{accept, pong}, nil))

	// No next frame or Ping to fill 16B. Check *both* streams for each direction; old recipient
	// sees rewritten source slot with RS, negotiated one sees rewritten source slot with SH1.
	if err := host.client.SendGame(2, 37, nil); err != nil {
		t.Fatal(err)
	}
	mustFrame(t, recv(t, member.game, "empty directed short"), wire.RelayGame, 1, 37, "")
	hup, _ = h.take()
	_, mdown = m.take()
	sh1Exact(t, "legacy uplink", hup, sh1RS(t, wire.FlagRelayGame, 37, 2, nil))
	sh1Exact(t, "SH1 downlink", mdown, []byte{8, 37, 1, 0})
	if err := member.client.SendRoom(1, 42, nil); err != nil {
		t.Fatal(err)
	}
	mustFrame(t, recv(t, host.room, "short -> RS"), wire.RelayRoom, 2, 42, "")
	mup, _ = m.take()
	_, hdown := h.take()
	sh1Exact(t, "SH1 uplink", mup, []byte{16, 42, 1, 0})
	sh1Exact(t, "legacy downlink", hdown, sh1RS(t, wire.FlagRelayRoom, 42, 2, nil))
	t.Logf("mixed SDK/Relay TCP: short up=%x down=%x; opposite legacy legs %d/%d bytes", mup, mdown, len(hdown), len(hup))
	if err := host.client.SendGame(sdk.All, 38, nil); err != nil {
		t.Fatal(err)
	}
	mustFrame(t, recv(t, member.game, "broadcast stays RS"), wire.RelayGame, 1, 38, "")
	_, mdown = m.take()
	h.take()
	sh1Exact(t, "RS broadcast to opted-in member", mdown, sh1RS(t, wire.FlagRelayGame, 38, 1, nil))

	// A Send is still blocked on the first socket. Replacement must get its own write lock,
	// offer again, and send RS from the reconnect callback (its reader hasn't consumed Accept).
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	m.mu.Lock()
	m.stall = func() { close(entered); <-release }
	m.mu.Unlock()
	oldWrite := make(chan error, 1)
	go func() { oldWrite <- member.client.SendRoom(1, 49, nil) }()
	recv(t, entered, "paused old Send")
	early := make(chan error, 1)
	member.client.OnReconnected(func(sdk.Welcome) { early <- member.client.SendRoom(1, 50, nil) })
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if e := recv(t, early, "new Send before reading new Accept"); e != nil {
		t.Fatal(e)
	}
	newSlot := recv(t, host.joined, "rejoined member").Slot
	mustFrame(t, recv(t, host.room, "pre-accept RS write"), wire.RelayRoom, newSlot, 50, "")
	barrier()
	q := member.lastConn().(*sh1Tap)
	up, _ := q.take()
	sh1Exact(t, "reconnect token -> fresh Offer -> RS data", sh1AfterToken(t, up), bytes.Join([][]byte{offer, sh1RS(t, wire.FlagRelayRoom, 50, 1, nil), ping}, nil))
	unblock()
	if e := recv(t, oldWrite, "old-socket write failure"); e == nil {
		t.Fatal("stale write succeeded")
	}
	if e := member.client.SendRoom(1, 51, nil); e != nil {
		t.Fatal(e)
	}
	mustFrame(t, recv(t, host.room, "fresh short write"), wire.RelayRoom, newSlot, 51, "")
	up, _ = q.take()
	sh1Exact(t, "new socket after its Accept (no stale data)", up, []byte{16, 51, 1, 0})
}
