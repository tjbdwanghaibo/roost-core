package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func fcTicket() Ticket {
	return Ticket{FramePolicy: "clock_1", FrameDigest: strings.Repeat("ab", 32), FrameHz: 60, Room: Room{ID: "r", FramePolicy: "clock_1"}, RelayAddr: "loop:1", Token: "rt3.test"}
}
func fcBytes(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

const fcTimeline uint64 = 0xfedcba9876543210
const fcT = "fedcba9876543210"
const fcK = "0020000000000001" // exceeds JS Number exact integer range
const fcBase uint64 = 0x0020000000000001
const fcBegin = fcT + fcK + "3c80000001"
const fcCut = fcT + "0020000000000002" + "0002" + "0000000180000001fffffff1000300ff41" + "8000000280000002fffffff20000"

type fcPeer struct {
	sock    net.Conn
	packets chan *wire.Packet
}

func fcSocket(t *testing.T) (net.Conn, *fcPeer) {
	t.Helper()
	a, b := net.Pipe()
	p := &fcPeer{b, make(chan *wire.Packet, 256)}
	go func() {
		for {
			v, e := wire.ReadRelay(b, wire.DefaultMaxPayload)
			if e != nil {
				return
			}
			p.packets <- v
		}
	}()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return a, p
}
func (p *fcPeer) write(t *testing.T, op, slot uint32, body []byte) {
	t.Helper()
	_ = p.sock.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := wire.WriteRelay(p.sock, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Seq: slot, Payload: body}}, wire.DefaultMaxPayload); err != nil {
		t.Fatal(err)
	}
}
func (p *fcPeer) expect(t *testing.T, op uint32, body []byte) {
	t.Helper()
	v := dlTake(t, p.packets)
	if v.Flags != wire.FlagRelayControl || v.MsgID != op || v.Seq != 0 || !bytes.Equal(v.Payload, body) {
		t.Fatalf("unexpected packet: flags=%d op=%d slot=%d payload=%x", v.Flags, v.MsgID, v.Seq, v.Payload)
	}
}
func (p *fcPeer) welcome(t *testing.T, token string) {
	t.Helper()
	v := dlTake(t, p.packets)
	if v.Flags != 0 || v.MsgID != 0 || v.Seq != 0 || string(v.Payload) != token {
		t.Fatalf("hello: %+v", v)
	}
	p.write(t, wire.RelayOpWelcome, 1, wire.EncodeRelayWelcome(wire.RelayWelcome{Host: true, HostSlot: 1, Epoch: 1}))
}
func fcConnect(t *testing.T, l *Lobby, configure func(*Options)) (*Client, *fcPeer, chan net.Conn) {
	t.Helper()
	dials := make(chan net.Conn, 3)
	a, p := fcSocket(t)
	dials <- a
	o := Options{FramePolicy: "clock_1", ShortHeader: true, PingInterval: time.Hour, HostPingInterval: time.Hour, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case x := <-dials:
			return x, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	if configure != nil {
		configure(&o)
	}
	c := NewClient(l, o)
	result := make(chan error, 1)
	tkt := fcTicket()
	tkt.ShortHeader = true
	rejected := make(chan Rejected, 1)
	c.OnRejected(func(r Rejected) { rejected <- r })
	go func() { _, e := c.Connect(context.Background(), tkt); result <- e }()
	p.welcome(t, "FC1\nrt3.test")
	p.expect(t, 91, make([]byte, 16))
	p.write(t, 69, 0, fcBytes("5b020000000000000000")) // explicit rate rejection proves capability, NOT a live stream
	if r := dlTake(t, rejected); r.Op != 91 || r.Code != wire.RelayRejectTooSoon {
		t.Fatal(r)
	}
	c.OnRejected(nil)
	if e := dlTake(t, result); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = c.Close(); dlTake(t, c.Done()) })
	return c, p, dials
}
func fcStart(t *testing.T, c *Client, p *fcPeer) {
	t.Helper()
	ch := make(chan FrameBegin, 1)
	c.OnFrameBegin(func(b FrameBegin) { ch <- b })
	if e := c.SyncFrames(0, 0); e != nil {
		t.Fatal(e)
	}
	p.expect(t, 91, make([]byte, 16))
	p.write(t, 74, 0, fcBytes(fcBegin))
	b := dlTake(t, ch)
	c.OnFrameBegin(nil)
	if b.Timeline != fcTimeline || b.Hz != 60 || b.BaseFrame != fcBase || b.NextOwnSeq != 0x80000001 || b.LastRequest != (FrameCursor{}) {
		t.Fatal(b)
	}
}

func TestFC1TicketAndLobby(t *testing.T) {
	good := fcTicket()
	for _, modify := range []func(*Ticket){func(t *Ticket) { t.FramePolicy = "other" }, func(t *Ticket) { t.Room.FramePolicy = "other" }, func(t *Ticket) { t.Room.FrameHz = 30 }, func(t *Ticket) { t.FrameHz = 45 }, func(t *Ticket) { t.FrameDigest = strings.Repeat("A", 64) }, func(t *Ticket) { t.Room.FrameDigest = "other" }, func(t *Ticket) { t.Token = "rt1.x" }, func(t *Ticket) { t.Token = "rt2.x" }, func(t *Ticket) { t.Token = "rt3." }, func(t *Ticket) { t.Token = "rt3.\n" }, func(t *Ticket) { t.Token = "rt3.é" }, func(t *Ticket) { t.Token = "rt3." + strings.Repeat("x", 1021) }, func(t *Ticket) { t.Generation = "1" }, func(t *Ticket) { t.Delivery = DeliverySession }} {
		x := good
		modify(&x)
		if _, _, err := x.contexts(DeliveryLegacy, good.FramePolicy); err == nil {
			t.Fatalf("accepted mismatched ticket: %+v", x)
		}
	}
	for _, name := range []string{"", "CLOCK", strings.Repeat("a", 65), "clock\n", "時鐘"} {
		if _, _, e := good.contexts(DeliveryLegacy, name); !errors.Is(e, ErrFrameTicket) {
			t.Fatalf("invalid capability %q: %v", name, e)
		}
	}
	for _, p := range []DeliveryPolicy{DeliverySession, DeliveryRecoverable} {
		if _, _, err := good.contexts(p, good.FramePolicy); err == nil {
			t.Fatal("mixed DL1 and FC1")
		}
	}
	var bodies = make(chan map[string]any, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		bodies <- m
		_ = json.NewEncoder(w).Encode(good)
	}))
	defer srv.Close()
	l := NewLobby(srv.URL, StaticGameToken("gt2.test"), srv.Client())
	if _, e := l.CreateRoom(context.Background(), CreateRoomRequest{FramePolicy: good.FramePolicy}); e != nil {
		t.Fatal(e)
	}
	if _, e := l.JoinRoom(context.Background(), good.Room.ID, JoinRoomRequest{FramePolicy: good.FramePolicy}); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		m := dlTake(t, bodies)
		if m["frame_policy"] != good.FramePolicy || m["frame_hz"] != nil || m["frame_digest"] != nil || m["delivery"] != nil {
			t.Fatal(m)
		}
	}
}

func TestFC1GoldenDuplexAndCalibration(t *testing.T) {
	c, p, _ := fcConnect(t, nil, nil)
	if _, e := c.SubmitFrameInput(1, nil); !errors.Is(e, ErrFrameNotReady) {
		t.Fatal(e)
	}
	fcStart(t, c, p)
	if e := c.SendControl(89, 0, nil); !errors.Is(e, ErrFrameMode) {
		t.Fatal(e)
	}
	if _, e := c.Delivery(); !errors.Is(e, ErrDeliveryMode) {
		t.Fatal(e)
	}
	n, e := c.SubmitFrameInput(0xfffffff1, []byte{0, 255, 65})
	if e != nil || n != 0x80000001 {
		t.Fatal(n, e)
	}
	p.expect(t, 89, fcBytes(fcT+"80000001fffffff100ff41"))
	if e = c.SendFrameInput(fcTimeline, n, 1, nil); !errors.Is(e, ErrFrameStale) {
		t.Fatal(e)
	}
	if e = c.SendFrameInput(fcTimeline-1, n+1, 1, nil); !errors.Is(e, ErrFrameStale) {
		t.Fatal(e)
	}
	if e := c.SendFrameCheckpoint(fcTimeline, fcBase, []byte{0xde, 0xad}); e != nil {
		t.Fatal(e)
	}
	p.expect(t, 90, fcBytes(fcT+fcK+"dead"))
	events := make(chan any, 4)
	c.OnFrameCut(func(f FrameCut) { events <- f })
	c.OnFrameCheckpoint(func(k FrameCheckpoint) { events <- k })
	p.write(t, 75, 0, fcBytes(fcCut))
	p.write(t, 76, 0, fcBytes(fcT+fcK+"dead"))
	b := dlTake(t, events).(FrameCut)
	if b.Timeline != fcTimeline || b.Frame != fcBase+1 || len(b.Inputs) != 2 || b.Inputs[1].Slot != 0x80000002 || b.Inputs[1].Seq != 0x80000002 || b.Inputs[1].MsgID != 0xfffffff2 || !bytes.Equal(b.Inputs[0].Body, []byte{0, 255, 65}) {
		t.Fatal(b)
	}
	k := dlTake(t, events).(FrameCheckpoint)
	if k.Timeline != fcTimeline || k.Frame != fcBase || k.ReceivedThrough != fcBase+1 || !bytes.Equal(k.Body, []byte{0xde, 0xad}) {
		t.Fatal(k)
	}
	rejected := make(chan Rejected, 1)
	c.OnRejected(func(r Rejected) { rejected <- r })
	p.write(t, 69, 0, fcBytes("59030000000080000001"))
	if r := dlTake(t, rejected); r.Op != 89 || r.Code != wire.RelayRejectStaleSeq || r.Seq != uint64(n) {
		t.Fatal(r)
	}
	if _, e := c.SubmitFrameInput(1, nil); !errors.Is(e, ErrFrameNotReady) {
		t.Fatal("silently sent after stale rejection", e)
	}
	if err := c.SyncFrames(fcTimeline, fcBase); err != nil {
		t.Fatal(err)
	}
	p.expect(t, 91, fcBytes(fcT+fcK))
	p.write(t, 74, 0, fcBytes(fcBegin))
	p.write(t, 69, 0, fcBytes("5b03"+fcK))
	_ = dlTake(t, rejected)
	prog, ok := c.FrameProgress()
	if !ok || !prog.WaitingForBaseline || prog.NextOwnSeq != 0 {
		t.Fatal(prog)
	}
	p.write(t, 74, 0, fcBytes(fcBegin))
	p.write(t, 76, 0, fcBytes(fcT+fcK+"dead"))
	p.write(t, 75, 0, fcBytes(fcCut))
	if dlTake(t, events).(FrameCheckpoint).ReceivedThrough != fcBase || dlTake(t, events).(FrameCut).Frame != fcBase+1 {
		t.Fatal("missing checkpoint-first replay order")
	}
}

func TestFC1FailsClosedOnBadDownstream(t *testing.T) {
	for _, tc := range []struct {
		name     string
		op, slot uint32
		p        string
	}{{"cut gap", 75, 0, fcT + "00200000000000030000"}, {"stale timeline", 75, 0, "1122334455667788" + "00200000000000020000"}, {"malformed entry length", 75, 0, fcCut[:len(fcCut)-2]}, {"trailing cut bytes", 75, 0, fcCut + "00"}, {"unordered entries", 75, 0, fcT + "00200000000000020002" + "0000000100000002000000010000" + "0000000100000001000000020000"}, {"misaddressed", 75, 8, fcCut}, {"future checkpoint", 76, 0, fcT + "0020000000000002"}, {"unsolicited same Begin", 74, 0, fcBegin}, {"upstream reflected", 91, 0, fcT + fcK}, {"wrong rate", 74, 0, fcT + fcK + "1e00000001"}} {
		t.Run(tc.name, func(t *testing.T) {
			c, p, _ := fcConnect(t, nil, nil)
			fcStart(t, c, p)
			dis := make(chan Disconnect, 1)
			c.OnDisconnected(func(d Disconnect) { dis <- d })
			p.write(t, tc.op, tc.slot, fcBytes(tc.p))
			if d := dlTake(t, dis); d.Reason != wire.RelayReasonProtocol || !errors.Is(d.Err, wire.ErrInvalidPacket) || d.Reconnecting {
				t.Fatal(d)
			}
		})
	}
}

func TestFC1ConcurrentSequenceFollowsSocketOrder(t *testing.T) {
	c, p, _ := fcConnect(t, nil, nil)
	fcStart(t, c, p)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			_, e := c.SubmitFrameInput(0xffffffff, nil)
			if e != nil {
				t.Error(e)
			}
			_, _ = c.FrameProgress()
			c.OnFrameCut(nil)
		})
	}
	wg.Wait()
	for i := range 32 {
		v := dlTake(t, p.packets)
		if v.MsgID != 89 || binary.BigEndian.Uint32(v.Payload[8:]) != uint32(0x80000001+i) {
			t.Fatal(i, v)
		}
	}
}

func TestFC1RejoinResetsStateAndPinsTicket(t *testing.T) {
	response := make(chan Ticket, 2)
	requests := make(chan map[string]any, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		requests <- m
		_ = json.NewEncoder(w).Encode(<-response)
	}))
	defer srv.Close()
	l := NewLobby(srv.URL, StaticGameToken("gt2.test"), srv.Client())
	c, p, dials := fcConnect(t, l, nil)
	fcStart(t, c, p)
	done := c.Done()
	_ = p.sock.Close()
	dlTake(t, done)
	if _, ok := c.FrameProgress(); ok {
		t.Fatal("old progress survived disconnect")
	}
	a, p2 := fcSocket(t)
	dials <- a
	x := fcTicket()
	x.Token = "rt3.fresh"
	response <- x
	result := make(chan error, 1)
	go func() { _, e := c.Rejoin(context.Background()); result <- e }()
	if m := dlTake(t, requests); m["frame_policy"] != x.FramePolicy {
		t.Fatal(m)
	}
	p2.welcome(t, "FC1\nrt3.fresh")
	p2.expect(t, 91, make([]byte, 16))
	if _, e := c.SubmitFrameInput(1, nil); !errors.Is(e, ErrNotConnected) {
		t.Fatal("new socket installed before FC1 proof", e)
	}
	beg := make(chan FrameBegin, 1)
	order := make(chan string, 2)
	c.OnControl(555, func(Frame) { order <- "before Begin" })
	c.OnFrameBegin(func(b FrameBegin) { order <- "Begin"; beg <- b })
	p2.write(t, 555, 0, nil)
	p2.write(t, 74, 0, fcBytes(fcT+fcK+"3c80000077"))
	if e := dlTake(t, result); e != nil {
		t.Fatal(e)
	}
	if dlTake(t, order) != "before Begin" || dlTake(t, order) != "Begin" {
		t.Fatal("callbacks out of order")
	}
	if b := dlTake(t, beg); b.NextOwnSeq != 0x80000077 || b.LastRequest != (FrameCursor{}) {
		t.Fatal(b)
	}
	done = c.Done()
	_ = p2.sock.Close()
	dlTake(t, done)
	x.FrameDigest = strings.Repeat("0", 64)
	response <- x
	if _, e := c.Rejoin(context.Background()); !errors.Is(e, ErrFrameTicket) {
		t.Fatalf("changed digest on rejoin: %v", e)
	}
}

// 等全量（waiting）时应用显式重新 Sync，房主恰好先发了 Key：Relay 先推一条重放 Begin，
// 随后对那条 Sync 再回一条同时间线的 Begin。线上没有请求号，第二条 Begin 是合法的竞争结果，
// 不能当成协议错误断开；之后再来的同时间线 Begin 仍然非法。与 TS SDK 的规则一致。
func TestFC1BeginRacingAnExplicitSyncWhileWaitingIsAccepted(t *testing.T) {
	begin := func(timeline, base uint64) []byte {
		p := make([]byte, 21)
		binary.BigEndian.PutUint64(p, timeline)
		binary.BigEndian.PutUint64(p[8:], base)
		p[16] = 60
		binary.BigEndian.PutUint32(p[17:], 1)
		return p
	}
	f := &frameSession{id: frameIdentity{hz: 60}, requested: true, syncing: true}
	if _, err := f.begin(begin(7, 40)); err != nil {
		t.Fatal(err)
	}
	f.rejected(wire.RelayRejected{Op: FrameOpSync, Code: wire.RelayRejectStaleSeq})
	if !f.waiting {
		t.Fatal("Begin + Rejected{Sync, StaleSeq} must leave the seat waiting for a baseline")
	}
	f.syncing, f.lastRequest = true, FrameCursor{7, 40} // 应用按文档显式重试 Sync
	if _, err := f.begin(begin(7, 48)); err != nil {
		t.Fatal("checkpoint replay:", err)
	}
	if _, err := f.begin(begin(7, 48)); err != nil {
		t.Fatal("the reply to the explicit Sync, racing the checkpoint replay:", err)
	}
	if _, err := f.begin(begin(7, 48)); err == nil {
		t.Fatal("a further unsolicited same-timeline Begin was accepted")
	}
}
