package relay

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

func newDeliveryQueueTestConn(t *testing.T, frames, byteLimit int) (*conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { b.Close(); a.Close() })
	s := &Server{config: Config{SendQueueFrames: frames, SendQueueBytes: byteLimit, WriteTimeout: 3 * time.Second}.WithDefaults(), now: time.Now}
	c := newConn(s, a)
	c.deliveryQ = new(deliveryQueue)
	c.claims.Delivery = "session"
	return c, b
}

func dlTestRS(t *testing.T, flags byte, op, seq uint32, payload []byte) []byte {
	t.Helper()
	b, err := wire.EncodeRelay([]*wire.Packet{{Flags: flags, MsgID: op, Seq: seq, Payload: payload}}, max(1, len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// size 非零时用不透明 body 补足精确的 RS 帧长度；水位断言计的是实际上线的字节，不是消息数换算值。
func dlTestEncoded(t *testing.T, m wire.DeliveryMessage, size int) []byte {
	t.Helper()
	p, err := wire.EncodeDelivery(m)
	if err != nil {
		t.Fatal(err)
	}
	if size != 0 {
		if size < len(p)+wire.HeaderSize {
			t.Fatalf("%d-byte envelope would exceed %d", len(p)+wire.HeaderSize, size)
		}
		p = append(p, make([]byte, size-len(p)-wire.HeaderSize)...)
	}
	return dlTestRS(t, wire.FlagRelayControl, wire.RelayOpDeliveryDown, 0, p)
}

func dlTestEnqueue(t *testing.T, c *conn, m wire.DeliveryMessage, size int) []byte {
	t.Helper()
	data := dlTestEncoded(t, m, size)
	if !c.enqueueDelivery(m, data) {
		t.Fatalf("queue refused kind %d meta %+v (closing=%v reason=%v)", m.Kind, m.Meta, c.closing, c.reason)
	}
	return data
}

func dlTestReadPacket(t *testing.T, peer net.Conn) *wire.Packet {
	t.Helper()
	if err := peer.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	p, err := wire.ReadRelay(peer, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func dlTestMessage(t *testing.T, p *wire.Packet) wire.DeliveryMessage {
	t.Helper()
	if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpDeliveryDown || p.Seq != 0 {
		t.Fatalf("not a DL down frame: %+v", p)
	}
	m, err := wire.DecodeDelivery(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDL1TokenAndCapabilityMatchBeforeAdmission(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	key := []byte("queue-test-room-ticket-signing-key")
	old := token.Claims{Relay: "local", Room: "room", Account: "a", Role: token.RoleHost, MaxMembers: 4, ExpiresAt: now.Add(time.Minute)}
	ext := old
	ext.Delivery, ext.Generation, ext.Incarnation, ext.Policy = "session", 1, "inc1", "demo"
	sign := func(cl token.Claims) string {
		v, err := token.Sign(key, cl)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v1, v2 := sign(old), sign(ext)
	check := func(t *testing.T, s string, want wire.RelayReason, cl token.Claims) {
		c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
		c.claims, c.deliveryQ = token.Claims{}, nil
		c.server.config.TokenKey, c.server.config.Instance = key, "local"
		c.server.now = func() time.Time { return now }
		c.reader = bufio.NewReader(bytes.NewReader(dlTestRS(t, 0, 0, 0, []byte(s))))
		got, reason := c.readToken()
		c.idleTimer.Stop()
		if reason != want || got != cl || c.claims != cl || c.account != cl.Account || (c.deliveryQ != nil) != (cl.Delivery != "") || c.slot != 0 {
			t.Fatalf("reason %v want %v, returned %+v stored %+v account %q queue %t slot %d", reason, want, got, c.claims, c.account, c.deliveryQ != nil, c.slot)
		}
	}
	for _, tc := range []struct {
		name, s string
		cause   wire.RelayReason
		cl      token.Claims
	}{
		{"legacy", v1, wire.RelayReasonNone, old}, {"DL1", deliveryHello + v2, wire.RelayReasonNone, ext},
		{"stripped", v2, wire.RelayReasonTokenRejected, token.Claims{}}, {"upgraded", deliveryHello + v1, wire.RelayReasonTokenRejected, token.Claims{}},
		{"invalid signature", deliveryHello + v2 + "bad", wire.RelayReasonTokenRejected, token.Claims{}}, {"wrong preface", "DL1\r\n" + v2, wire.RelayReasonTokenRejected, token.Claims{}},
		{"oversize legacy", strings.Repeat("a", token.MaxBytes+1), wire.RelayReasonFrameTooBig, token.Claims{}},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.s, tc.cause, tc.cl) })
	}
	// 合法长票的 4 字节前导不吃掉票据的 1024 字节额度。
	for n := 0; ; n++ {
		ext.Account = strings.Repeat("a", n+1)
		s := sign(ext)
		if len(s)+len(deliveryHello) > token.MaxBytes {
			check(t, deliveryHello+s, wire.RelayReasonNone, ext)
			break
		}
	}
}

func TestDL1DirectionModeAndOuterSeq(t *testing.T) {
	up, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: "op"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		dl      bool
		flags   byte
		op, seq uint32
		p       []byte
	}{
		{"no raw game", true, wire.FlagRelayGame, 99, 0, []byte("game")},
		{"down is never up", true, wire.FlagRelayControl, wire.RelayOpDeliveryDown, 0, up},
		{"legacy no down", false, wire.FlagRelayControl, wire.RelayOpDeliveryDown, 0, up},
		{"legacy no up", false, wire.FlagRelayControl, wire.RelayOpDeliveryUp, 0, up},
		{"nonzero outer seq", true, wire.FlagRelayControl, wire.RelayOpDeliveryUp, 7, up},
		{"malformed DL", true, wire.FlagRelayControl, wire.RelayOpDeliveryUp, 0, []byte{1, 2, 0xff, 0xff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
			if !tc.dl {
				c.claims.Delivery = ""
				c.deliveryQ = nil
			}
			c.reader = bufio.NewReader(bytes.NewReader(dlTestRS(t, tc.flags, tc.op, tc.seq, tc.p)))
			if reason := c.readLoop(nil); reason != wire.RelayReasonProtocol {
				t.Fatalf("got %v", reason)
			}
		})
	}
	c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
	// nil room 是哨兵：旧 Ready 即使格式有效也不能调用 room.hostReady。
	if reason := c.control(nil, &wire.Packet{MsgID: wire.RelayOpHostReady, Payload: wire.EncodeRelayEpoch(7)}); reason != wire.RelayReasonNone {
		t.Fatalf("legacy ready: %v", reason)
	}
}

func TestDL1LatestScopeVersionAndOrderingBarriers(t *testing.T) {
	base := wire.DeliveryMeta{Stream: "main", Key: "p7#1.pos", Msg: 4, From: 1, Epoch: 9, Generation: 3, Version: 10}
	for _, scope := range []struct {
		name   string
		change func(*wire.DeliveryMeta)
	}{
		{"producer", func(a *wire.DeliveryMeta) { a.From++ }}, {"term", func(a *wire.DeliveryMeta) { a.Epoch++ }},
		{"takeover", func(a *wire.DeliveryMeta) { a.Generation++ }}, {"object generation", func(a *wire.DeliveryMeta) { a.Key = "p7#2.pos" }},
		{"message", func(a *wire.DeliveryMeta) { a.Msg++ }}, {"stream", func(a *wire.DeliveryMeta) { a.Stream = "other" }},
		{"subscription", func(a *wire.DeliveryMeta) { a.Group = "blue" }}, {"address", func(a *wire.DeliveryMeta) { a.Target = 3 }},
		{"after watermark", func(a *wire.DeliveryMeta) { a.After = 1 }}, {"cursor watermark", func(a *wire.DeliveryMeta) { a.Cursor = 1 }},
	} {
		t.Run(scope.name, func(t *testing.T) {
			c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
			a := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: base}
			before := dlTestEnqueue(t, c, a, 0)
			a.Meta.Version++
			scope.change(&a.Meta)
			after := dlTestEnqueue(t, c, a, 0)
			if c.queuedFrames != 2 || c.queuedBytes != len(before)+len(after) {
				t.Fatalf("crossed %s", scope.name)
			}
		})
	}
	c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
	m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: base}
	dlTestEnqueue(t, c, m, 224)
	m.Meta.Version++
	dlTestEnqueue(t, c, m, 160)
	for _, v := range []uint64{11, 10} {
		m.Meta.Version = v
		if c.enqueueDelivery(m, dlTestEncoded(t, m, 240)) {
			t.Fatal("queued old/equal value")
		}
	}
	if c.queuedFrames != 1 || c.queuedBytes != 160 {
		t.Fatalf("replace accounting %d/%d", c.queuedFrames, c.queuedBytes)
	}
	for _, kind := range []uint8{wire.DeliveryEvent, wire.DeliveryDelta, wire.DeliveryReceipt} {
		n := c.queuedFrames
		dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: kind}, 0)
		m.Meta.Version += 2
		dlTestEnqueue(t, c, m, 0)
		if c.queuedFrames != n+2 {
			t.Fatalf("crossed barrier %d", kind)
		}
	}
	n := c.queuedFrames
	c.enqueueControl(wire.RelayOpHostChanged, 2, wire.EncodeRelayHostChanged(wire.RelayHostChanged{Epoch: 10, Account: "b"}))
	m.Meta.Version++
	dlTestEnqueue(t, c, m, 0)
	if c.queuedFrames != n+2 {
		t.Fatal("replaced across native control")
	}
}

func TestDL1QueueReservesAndExplicitExit(t *testing.T) {
	for _, bound := range []struct {
		name                                            string
		frames, bytes, size, lossy, state, strict, ctrl int
	}{
		{"frames", 16, 1 << 20, 128, 8, 2, 4, 2}, {"bytes", 64, 1024, 128, 4, 1, 2, 1},
	} {
		t.Run(bound.name, func(t *testing.T) {
			c, _ := newDeliveryQueueTestConn(t, bound.frames, bound.bytes)
			tip := wire.DeliveryMessage{Kind: wire.DeliveryTransient, Meta: wire.DeliveryMeta{TTL: 60000}}
			for i := 0; i < bound.lossy; i++ {
				dlTestEnqueue(t, c, tip, bound.size)
			}
			if c.enqueueDelivery(tip, dlTestEncoded(t, tip, bound.size)) || c.closing {
				t.Fatal("hint consumed reservation or retired the seat")
			}
			// 房间社交帧也不能借原 enqueue 绕过水位。
			c.enqueue(dlTestRS(t, wire.FlagRelayRoom, 13, 2, make([]byte, bound.size-wire.HeaderSize)))
			if c.queuedFrames != bound.lossy {
				t.Fatalf("room traffic consumed reservation: %d", c.queuedFrames)
			}
			for i := 0; i < bound.state; i++ {
				dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Key: fmt.Sprint(i), Version: 1}}, bound.size)
			}
			for i := 0; i < bound.strict; i++ {
				dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryEvent}, bound.size)
			}
			for i := 0; i < bound.ctrl; i++ {
				dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryReceipt}, bound.size)
			}
			n := bound.lossy + bound.state + bound.strict + bound.ctrl
			if c.queuedFrames != n || c.queuedBytes != n*bound.size {
				t.Fatalf("full: %d/%d", c.queuedFrames, c.queuedBytes)
			}
			// 继续提交严格帧：可缺失流量先让位；真正无空间时必须显式退场，不假装已排队。
			e := wire.DeliveryMessage{Kind: wire.DeliveryEvent}
			data := dlTestEncoded(t, e, bound.size)
			for i := 0; i <= n; i++ {
				if !c.enqueueDelivery(e, data) {
					break
				}
			}
			if !c.closing || c.closeReason() != wire.RelayReasonSlowConsumer || c.queuedBytes != 0 {
				t.Fatalf("overrun %v/%v/%d", c.closing, c.closeReason(), c.queuedBytes)
			}
			batch, _ := c.takeDeliveryLocked(time.Now())
			if len(batch) != 1 {
				t.Fatalf("terminal batch %d", len(batch))
			}
			p, err := wire.DecodeRelay(batch[0], 1)
			if err != nil || len(p) != 1 || p[0].MsgID != wire.RelayOpClosed || !bytes.Equal(p[0].Payload, []byte{byte(wire.RelayReasonSlowConsumer)}) {
				t.Fatalf("terminal frame %v, %v", p, err)
			}
		})
	}
}

func TestDL1ExpiryAndBoundedWriterBatches(t *testing.T) {
	c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
	now := time.Now()
	tip := wire.DeliveryMessage{Kind: wire.DeliveryTransient, Meta: wire.DeliveryMeta{TTL: 1000}}
	for i := 0; i < 32; i++ {
		dlTestEnqueue(t, c, tip, 128)
	}
	// 推进队列时钟而不是 sleep；制造压力，仍能入队的一条提示不代表全部旧提示被输出。
	live := deliveryFrame{class: deliveryLossy, data: dlTestEncoded(t, tip, 128), expires: now.Add(time.Hour), solo: true}
	if !c.pushDeliveryLocked(live, now.Add(2*time.Second)) || c.queuedFrames != 1 {
		t.Fatalf("expiry on pressure: %d frames", c.queuedFrames)
	}
	if batch, _ := c.takeDeliveryLocked(now.Add(2 * time.Hour)); len(batch) != 0 || c.queuedBytes != 0 {
		t.Fatalf("expired reached writer: %d/%d", len(batch), c.queuedBytes)
	}
	for _, tc := range []struct{ n, size, want int }{{10, 128, 8}, {8, 10000, 3}, {3, 40000, 1}} {
		c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
		m := wire.DeliveryMessage{Kind: wire.DeliveryEvent}
		for i := 0; i < tc.n; i++ {
			dlTestEnqueue(t, c, m, tc.size)
		}
		batch, u := c.takeDeliveryLocked(now)
		if len(batch) != tc.want || u[deliveryStrict] != (deliveryMeter{tc.want, tc.want * tc.size}) || c.queuedBytes != tc.n*tc.size {
			t.Fatalf("%dx%d: batch %d charged %+v resident %d", tc.n, tc.size, len(batch), u, c.queuedBytes)
		}
	}
}

// 标记真正进入 socket.Write 的时刻；在 net.Pipe 对端读取以前该写调用绝不返回。不用 sleep 推断提交边界。
type dlTestWriteGate struct {
	net.Conn
	entered chan struct{}
}

func (p *dlTestWriteGate) Write(b []byte) (int, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	return p.Conn.Write(b)
}

func dlTestStartWriter(t *testing.T, c *conn) <-chan struct{} {
	t.Helper()
	gate := &dlTestWriteGate{Conn: c.netConn, entered: make(chan struct{}, 1)}
	c.netConn = gate
	go c.writeLoop()
	t.Cleanup(func() {
		gate.Close()
		c.finish(wire.RelayReasonDisconnected, false)
		select {
		case <-c.writerDone:
		case <-time.After(3 * time.Second):
			t.Error("writer did not stop")
		}
	})
	return gate.entered
}

func dlTestWaitForWrite(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("writer did not reach socket")
	}
}

func TestDL1RevocationInFlightIsExactlyOnePrivateFrame(t *testing.T) {
	c, peer := newDeliveryQueueTestConn(t, 64, 1<<20)
	msg := func(group, id string) wire.DeliveryMessage {
		return wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Group: group, Request: id}}
	}
	first := dlTestEnqueue(t, c, msg("red", "r1"), 0)
	dlTestEnqueue(t, c, msg("red", "r2"), 0)
	blue := dlTestEnqueue(t, c, msg("blue", "b1"), 0)
	dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Group: "red", Key: "p", Version: 4}}, 0)
	entered := dlTestStartWriter(t, c)
	dlTestWaitForWrite(t, entered)
	c.revokeDelivery("red")
	c.mu.Lock()
	n, b := c.queuedFrames, c.queuedBytes
	c.mu.Unlock()
	if n != 2 || b != len(first)+len(blue) {
		t.Fatalf("should retain only in-flight red and pending blue: %d/%d", n, b)
	}
	if got := dlTestMessage(t, dlTestReadPacket(t, peer)).Meta.Request; got != "r1" {
		t.Fatal(got)
	}
	if got := dlTestMessage(t, dlTestReadPacket(t, peer)).Meta.Request; got != "b1" {
		t.Fatal(got)
	}
	dlTestEnqueue(t, c, msg("red", "rejoined"), 0)
	if got := dlTestMessage(t, dlTestReadPacket(t, peer)).Meta.Request; got != "rejoined" {
		t.Fatal(got)
	}
}

func TestDL1RetireDropsPendingDirectAndPrivateFrames(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprint(revoke), func(t *testing.T) {
			c, peer := newDeliveryQueueTestConn(t, 32, 1<<20)
			c.enqueueControl(wire.RelayOpPong, 0, []byte("old"))
			entered := dlTestStartWriter(t, c)
			dlTestWaitForWrite(t, entered)
			dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Group: "red"}}, 0)
			dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Target: 3, Version: 1, Key: "p"}}, 0)
			if revoke {
				c.revokeDelivery("")
				c.mu.Lock()
				n := c.queuedFrames
				c.mu.Unlock()
				if n != 1 {
					t.Fatalf("seat revoke left %d frames", n)
				}
			}
			c.finish(wire.RelayReasonReplaced, true)
			if p := dlTestReadPacket(t, peer); p.MsgID != wire.RelayOpPong {
				t.Fatal("lost in-flight control")
			}
			if p := dlTestReadPacket(t, peer); p.MsgID != wire.RelayOpClosed || !bytes.Equal(p.Payload, []byte{byte(wire.RelayReasonReplaced)}) {
				t.Fatalf("private frame escaped before Closed: %+v", p)
			}
		})
	}
}

// socket 在第一帧写出 7 字节后报错。不能把其余已交给 writer 的字节也记成真实扇出。
type dlQueueShortWriter struct{ net.Conn }

func (dlQueueShortWriter) Write([]byte) (int, error) { return 7, io.ErrUnexpectedEOF }

func TestDL1QueueMetricsDistinguishAdmissionFlightAndShortWrite(t *testing.T) {
	c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
	m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Key: "p", Version: 1}}
	dlTestEnqueue(t, c, m, 128)
	m.Meta.Version++
	dlTestEnqueue(t, c, m, 160)
	dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryEvent}, 128)
	c.netConn = dlQueueShortWriter{c.netConn}
	c.writeLoop()
	s := c.server.DeliveryStats()
	if s.Enqueued != 3 || s.EnqueuedBytes != 416 || s.Replaced != 1 || s.QueuePeakBytes != 288 || s.WritingPeakBytes != 288 || s.FanoutBytes != 7 || c.queuedBytes != 0 {
		t.Fatalf("metrics=%+v resident=%d", s, c.queuedBytes)
	}
}

func TestDL1FastAndBlockedSeatTwelveUpdatesTwoEvents(t *testing.T) {
	fast, fpeer := newDeliveryQueueTestConn(t, 64, 1<<20)
	slow, speer := newDeliveryQueueTestConn(t, 64, 1<<20)
	dlTestStartWriter(t, fast)
	slow.enqueueControl(wire.RelayOpPong, 0, []byte("start"))
	entered := dlTestStartWriter(t, slow)
	dlTestWaitForWrite(t, entered)
	var fastBytes, slowBytes int
	send := func(m wire.DeliveryMessage) {
		data := dlTestEncoded(t, m, 0)
		if !fast.enqueueDelivery(m, data) || !slow.enqueueDelivery(m, data) {
			t.Fatal("seat retired")
		}
		p := dlTestReadPacket(t, fpeer)
		fastBytes += wire.HeaderSize + len(p.Payload)
		if got := dlTestMessage(t, p); !reflect.DeepEqual(got, m) {
			t.Fatalf("fast %+v want %+v", got, m)
		}
	}
	for v := uint64(1); v <= 12; v++ {
		send(wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Key: "ball#1.pose", Version: v}, Body: []byte{byte(v)}})
		if v%6 == 0 {
			send(wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Cursor: v / 6}, Body: []byte("shoot")})
		}
	}
	slow.mu.Lock()
	n := slow.queuedFrames
	slow.mu.Unlock()
	if n != 5 {
		t.Fatalf("expected 1 in flight + 4 pending, got %d", n)
	}
	if p := dlTestReadPacket(t, speer); p.MsgID != wire.RelayOpPong {
		t.Fatal("start frame")
	}
	var got []uint64
	for range 4 {
		p := dlTestReadPacket(t, speer)
		slowBytes += wire.HeaderSize + len(p.Payload)
		m := dlTestMessage(t, p)
		switch m.Kind {
		case wire.DeliveryLatest:
			got = append(got, m.Meta.Version)
		case wire.DeliveryEvent:
			got = append(got, 100+m.Meta.Cursor)
		default:
			t.Fatalf("kind %d", m.Kind)
		}
	}
	if !reflect.DeepEqual(got, []uint64{6, 101, 12, 102}) || slowBytes >= fastBytes {
		t.Fatalf("slow sequence %v; fast=%dB slow=%dB", got, fastBytes, slowBytes)
	}
	t.Logf("same 12 Latest + 2 Event inputs: fast 14 RS frames/%d bytes; blocked seat 4 RS frames/%d bytes (excludes the blocking Pong)", fastBytes, slowBytes)
}
