package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func fcJointTicket() Ticket {
	x := fcTicket()
	x.Room.Delivery, x.Delivery = DeliverySession, DeliverySession
	x.Generation, x.Incarnation = "1", "one-session"
	return x
}

func TestFC1SessionRequiresBothCapabilities(t *testing.T) {
	x := fcJointTicket()
	for _, opt := range []Options{{}, {FramePolicy: x.FramePolicy}, {Delivery: DeliverySession}, {Delivery: DeliveryRecoverable, FramePolicy: x.FramePolicy}} {
		opt.Dial = func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dialed without negotiated capabilities")
			return nil, nil
		}
		c := NewClient(nil, opt)
		_, e := c.Connect(t.Context(), x)
		_ = c.Close()
		if !errors.Is(e, ErrFrameTicket) && !errors.Is(e, ErrDeliveryTicket) {
			t.Fatalf("options %s/%s: %v", opt.FramePolicy, opt.Delivery, e)
		}
	}
	// Refuse an unsupported profile before asking the Lobby to create or reserve a seat.
	l := NewLobby("", nil, nil)
	if _, e := l.CreateRoom(t.Context(), CreateRoomRequest{Delivery: DeliveryRecoverable, FramePolicy: x.FramePolicy}); !errors.Is(e, ErrFrameTicket) {
		t.Fatal(e)
	}
	if _, e := l.JoinRoom(t.Context(), x.Room.ID, JoinRoomRequest{Delivery: DeliveryRecoverable, FramePolicy: x.FramePolicy}); !errors.Is(e, ErrFrameTicket) {
		t.Fatal(e)
	}
	for _, p := range []DeliveryPolicy{DeliverySession, DeliveryRecoverable} {
		if _, _, e := dlTicket(p, "1").contexts(p, ""); e != nil {
			t.Fatalf("rt2/%s: %v", p, e)
		}
	}
}

// The real service test exercises commits and receipts. This scripted TCP peer can additionally
// change the timeline or return inconsistent renewals on demand. It never signs or interprets rt3.
func TestFC1SessionTCPRejoinPinsBothIdentities(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	x := fcJointTicket()
	x.RelayAddr = ln.Addr().String()
	tickets := make(chan Ticket, 1)
	httpd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q JoinRoomRequest
		if r.Method != http.MethodPost || r.URL.Path != "/rooms/r/join" || json.NewDecoder(r.Body).Decode(&q) != nil || q.Delivery != DeliverySession || q.FramePolicy != x.FramePolicy {
			http.Error(w, "wrong renewal request", http.StatusBadRequest)
			return
		}
		select {
		case ticket := <-tickets:
			_ = json.NewEncoder(w).Encode(ticket)
		default:
			http.Error(w, "unexpected renewal", http.StatusInternalServerError)
		}
	}))
	defer httpd.Close()
	var dials atomic.Int32
	c := NewClient(NewLobby(httpd.URL, StaticGameToken("game-token"), httpd.Client()), Options{
		FramePolicy: x.FramePolicy, Delivery: DeliverySession, ShortHeader: true, PingInterval: time.Hour, HostPingInterval: time.Hour,
		ConnectTimeout: 3 * time.Second,
		Dial: func(ctx context.Context, n, a string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, n, a)
		},
	})
	t.Cleanup(func() { _ = c.Close(); dlTake(t, c.Done()) })
	begins := make(chan FrameBegin, 4)
	disconnects := make(chan Disconnect, 2)
	var raw atomic.Int32
	c.OnFrameBegin(func(b FrameBegin) { begins <- b })
	c.OnGame(func(Frame) { raw.Add(1) })
	c.OnRoom(func(Frame) { raw.Add(1) })
	c.OnDisconnected(func(d Disconnect) { disconnects <- d })
	c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		return m.Kind == wire.DeliveryEvent && string(m.Body) == "goal"
	})

	read := func(conn net.Conn) *wire.Packet {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		p, e := wire.ReadRelay(conn, wire.DefaultMaxPayload)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	up := func(p *fcPeer, kind uint8) wire.DeliveryMeta {
		t.Helper()
		f := read(p.sock)
		m, e := wire.DecodeDelivery(f.Payload)
		if e != nil || f.MsgID != wire.RelayOpDeliveryUp || f.Flags != wire.FlagRelayControl || f.Seq != 0 || m.Kind != kind || m.Meta.Generation != 1 || m.Meta.Epoch != 7 {
			t.Fatalf("expected DL1 kind %d, got op %d, %+v: %v", kind, f.MsgID, m, e)
		}
		return m.Meta
	}
	begin := func(p *fcPeer, timeline uint64) {
		t.Helper()
		b := fcBytes(fcBegin)
		binary.BigEndian.PutUint64(b, timeline)
		p.write(t, FrameOpBegin, 0, b)
		if got := dlTake(t, begins); got.Timeline != timeline || got.LastRequest != (FrameCursor{}) {
			t.Fatal(got)
		}
	}
	open := func(ticket Ticket, timeline uint64, rejoin bool) *fcPeer {
		t.Helper()
		result := make(chan error, 1)
		if rejoin {
			tickets <- ticket
			go func() { _, e := c.Rejoin(t.Context()); result <- e }()
		} else {
			go func() { _, e := c.Connect(t.Context(), ticket); result <- e }()
		}
		_ = ln.SetDeadline(time.Now().Add(3 * time.Second))
		sock, e := ln.AcceptTCP()
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = sock.Close() })
		p := &fcPeer{sock: sock}
		if v := read(sock); v.Flags != 0 || v.MsgID != 0 || v.Seq != 0 || string(v.Payload) != "FC1\nDL1\n"+ticket.Token {
			t.Fatal("missing exact joint token handshake")
		}
		p.write(t, wire.RelayOpWelcome, 2, wire.EncodeRelayWelcome(wire.RelayWelcome{HostSlot: 1, Epoch: 7}))
		if v := read(sock); v.Flags != wire.FlagRelayControl || v.MsgID != FrameOpSync || v.Seq != 0 || !bytes.Equal(v.Payload, make([]byte, 16)) {
			t.Fatalf("expected cold Sync: %+v", v)
		}
		if _, e := c.Delivery(); !errors.Is(e, ErrNotConnected) {
			t.Fatalf("published before joint proof: %v", e)
		}
		begin(p, timeline)
		if e := dlTake(t, result); e != nil {
			t.Fatal(e)
		}
		if m := up(p, wire.DeliveryResume); m.Stream != "" || m.Cursor != 0 {
			t.Fatal(m)
		}
		return p
	}
	// A genuine applied Event is retained across a timeline transition and a new socket.
	p := open(x, 100, false)
	d, e := c.Delivery()
	if e != nil {
		t.Fatal(e)
	}
	body, e := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Epoch: 7, Generation: 1, Stream: "score", Cursor: 1, Msg: 305}, Body: []byte("goal")})
	if e != nil {
		t.Fatal(e)
	}
	p.write(t, wire.RelayOpDeliveryDown, 0, body)
	if m := up(p, wire.DeliveryApplied); m.Stream != "score" || m.Cursor != 1 {
		t.Fatal(m)
	}
	begin(p, 101)
	if c.DeliveryProgress().Applied["score"] != 1 {
		t.Fatal("timeline restart rewrote gameplay progress")
	}
	endByRaw := func(p *fcPeer, channel byte) {
		t.Helper()
		done := c.Done()
		if e := wire.WriteRelay(p.sock, []*wire.Packet{{Flags: channel, MsgID: 305, Seq: 1}}, wire.DefaultMaxPayload); e != nil {
			t.Fatal(e)
		}
		dlTake(t, done)
		disc := dlTake(t, disconnects)
		if !errors.Is(disc.Err, ErrDeliveryMode) || disc.Reason != wire.RelayReasonProtocol || raw.Load() != 0 {
			t.Fatalf("raw dispatch: %+v, callbacks %d", disc, raw.Load())
		}
		if _, ok := c.FrameProgress(); ok {
			t.Fatal("disconnected timeline is live")
		}
	}
	endByRaw(p, wire.FlagRelayRoom)
	// Every ticket changes just the named field; all must fail before a second socket is opened.
	for _, tc := range []struct {
		name   string
		want   error
		change func(*Ticket)
	}{
		{"digest", ErrFrameTicket, func(t *Ticket) { t.FrameDigest = strings.Repeat("0", 64) }},
		{"hz", ErrFrameTicket, func(t *Ticket) { t.FrameHz = 30 }},
		{"profile", ErrDeliveryTicket, func(t *Ticket) { t.Delivery = ""; t.Room.Delivery = "" }},
		{"incarnation", ErrDeliveryTicket, func(t *Ticket) { t.Incarnation = "different" }},
		{"generation", ErrDeliveryTicket, func(t *Ticket) { t.Generation = "2" }},
		{"room", ErrDeliveryTicket, func(t *Ticket) { t.Room.ID = "other" }},
		{"room_claim", ErrDeliveryTicket, func(t *Ticket) { t.Room.Incarnation = "different" }},
		{"frame_policy", ErrFrameTicket, func(t *Ticket) { t.FramePolicy = ""; t.Room.FramePolicy = "" }},
		{"rt2", ErrFrameTicket, func(t *Ticket) { t.Token = "rt2.fresh" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			y := x
			tc.change(&y)
			tickets <- y
			if _, e := c.Rejoin(t.Context()); !errors.Is(e, tc.want) || dials.Load() != 1 {
				t.Fatalf("%v, dials=%d", e, dials.Load())
			}
		})
	}
	y := x
	y.Token = "rt3.renewed"
	q := open(y, 102, true)
	if m := up(q, wire.DeliveryResume); m.Stream != "score" || m.Cursor != 1 {
		t.Fatal("fresh socket resumed wrong gameplay cursor", m)
	}
	if !errors.Is(d.Applied("score"), ErrDeliveryStale) || c.DeliveryProgress().Applied["score"] != 1 {
		t.Fatal("old handle or cursor unexpectedly rebound")
	}
	checkJointCandidateReady(t, c, q, read)
	endByRaw(q, wire.FlagRelayGame)
}

// Even for a candidate, a valid FC key cannot authorize Ready. Only the application-accepted
// DL1 checkpoint followed by its matching caught_up boundary permits the fenced DL1 write.
func checkJointCandidateReady(t *testing.T, c *Client, q *fcPeer, read func(net.Conn) *wire.Packet) {
	t.Helper()
	const epoch, cursor = 8, 4
	marker := make(chan struct{}, 1)
	c.OnControl(505, func(Frame) { marker <- struct{}{} })
	barrier := func() { q.write(t, 505, 0, nil); dlTake(t, marker) }
	c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		return m.Kind == wire.DeliveryCheckpoint && string(m.Body) == "authority"
	})
	q.write(t, wire.RelayOpYouAreHost, 2, wire.EncodeRelayYouAreHost(wire.RelayYouAreHost{Epoch: epoch}))
	fp, ok := c.FrameProgress()
	if !ok {
		t.Fatal("missing timeline")
	}
	key := binary.BigEndian.AppendUint64(nil, fp.Timeline)
	key = binary.BigEndian.AppendUint64(key, cursor)
	q.write(t, FrameOpKey, 0, append(key, "world"...))
	barrier()
	d, e := c.Delivery()
	if e != nil || !c.Role().Candidate || d.Epoch() != epoch {
		t.Fatalf("candidate: %+v, %v", c.Role(), e)
	}
	if e := d.Ready(cursor); !errors.Is(e, ErrDeliveryNotReady) {
		t.Fatalf("Ready using only FC key: %v", e)
	}
	m := wire.DeliveryMeta{Epoch: epoch, Generation: 1, Stream: wire.DeliveryAuthorityStream, Cursor: cursor}
	down := func(kind uint8, b []byte) {
		v, e := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: m, Body: b})
		if e != nil {
			t.Fatal(e)
		}
		q.write(t, wire.RelayOpDeliveryDown, 0, v)
		barrier()
	}
	down(wire.DeliveryCheckpoint, []byte("authority"))
	if e := d.Ready(cursor); !errors.Is(e, ErrDeliveryNotReady) {
		t.Fatalf("Ready before caught_up: %v", e)
	}
	m.Code = "caught_up"
	down(wire.DeliveryReceipt, nil)
	if e := d.Ready(cursor); e != nil {
		t.Fatal(e)
	}
	f := read(q.sock)
	got, e := wire.DecodeDelivery(f.Payload)
	if e != nil || f.Flags != wire.FlagRelayControl || f.MsgID != wire.RelayOpDeliveryUp || got.Kind != wire.DeliveryReady || got.Meta.Epoch != epoch || got.Meta.Generation != 1 || got.Meta.Cursor != cursor || c.IsHost() || c.DeliveryProgress().Applied["score"] != 1 {
		t.Fatalf("Ready crossed a delivery or role boundary: %+v %v", got, e)
	}
}
