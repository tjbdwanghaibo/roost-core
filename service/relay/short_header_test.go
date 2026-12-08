package relay_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/wsconn"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

func offerShort(c *client) {
	c.t.Helper()
	c.send(wire.FlagRelayControl, wire.RelayOpShortOffer, 0, []byte{1})
}

func upgradeShort(c *client) {
	c.t.Helper()
	offerShort(c)
	c.expect(wire.RelayControl, wire.RelayOpShortAccept, 0, "\x01")
}

func writeRaw(c *client, b []byte) {
	c.t.Helper()
	if n, err := c.conn.Write(b); err != nil || n != len(b) {
		c.t.Fatalf("write %d/%d bytes: %v", n, len(b), err)
	}
}

func shortData(t *testing.T, flags byte, id, slot uint32, body []byte) []byte {
	t.Helper()
	b, err := wire.EncodeRelayShort(&wire.Packet{Flags: flags, MsgID: id, Seq: slot, Payload: body}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func expectShort(c *client, flags byte, id, slot uint32, body string) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	p, err := wire.ReadRelayShort(c.reader, 1<<20) // 只解短头，与 expect 的 RS-only 断言相互独立
	if err != nil || p.Flags != flags || p.MsgID != id || p.Seq != slot || string(p.Payload) != body {
		c.t.Fatalf("slot %d expected short {%02x %d %d %q}, got %+v, %v", c.slot, flags, id, slot, body, p, err)
	}
}

func TestShortHeaderMixedRoom(t *testing.T) {
	const room = "sh-mixed"
	h := newHarness(t, false, func(c *relay.Config) {
		c.ShortHeader = true
		c.MaxPayloadBytes, c.RoomBytesPerSecond = 128<<10, 256<<10
	})
	host, legacy, guest := h.room3(room)
	upgradeShort(host)
	// 已经转出的数据可能比 Accept 先到。RS-only 的旧客户端从不发 Offer。
	legacy.send(wire.FlagRelayRoom, 9, guest.slot, []byte("early"))
	legacy.ping("fence")
	offerShort(guest)
	guest.expect(wire.RelayRoom, 9, legacy.slot, "early")
	guest.expect(wire.RelayControl, wire.RelayOpShortAccept, 0, "\x01")

	const game = wire.FlagRelayGame | wire.FlagPush | wire.FlagSync
	const roomFlags = wire.FlagRelayRoom | wire.FlagLockstep
	// 成员写第三人的槽，Game 依旧只到房主；零目标的旧上行，到房主也是实际单播。
	writeRaw(guest, shortData(t, game, 202, legacy.slot, []byte("host-only")))
	expectShort(host, game, 202, guest.slot, "host-only")
	legacy.send(game, 202, 0, []byte("legacy-up"))
	expectShort(host, game, 202, legacy.slot, "legacy-up")
	writeRaw(host, shortData(t, game, 203, legacy.slot, []byte("old")))
	p := legacy.read() // 只认 RS；此处也证明上面的第三人并未误投。
	if p.Flags != game || p.MsgID != 203 || p.Seq != host.slot || string(p.Payload) != "old" {
		t.Fatalf("legacy peer received %+v", p)
	}

	// 同一 TCP 写入短帧 / RS 广播 / 短帧 / RS 定向，正文可含帧首字节。
	broadcast, err := wire.EncodeRelay([]*wire.Packet{{Flags: roomFlags, MsgID: 5, Seq: 0, Payload: []byte("all")}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := wire.EncodeRelay([]*wire.Packet{{Flags: roomFlags, MsgID: 6, Seq: host.slot, Payload: []byte("rs")}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(guest, bytes.Join([][]byte{shortData(t, roomFlags, 4, host.slot, []byte("RS\x08")), broadcast,
		shortData(t, roomFlags, 0, host.slot, nil), ordinary}, nil))
	expectShort(host, roomFlags, 4, guest.slot, "RS\x08")
	host.expect(wire.RelayRoom, 5, guest.slot, "all") // 来源非零仍不是单播
	legacy.expect(wire.RelayRoom, 5, guest.slot, "all")
	expectShort(host, roomFlags, 0, guest.slot, "")
	expectShort(host, roomFlags, 6, guest.slot, "rs")
	host.send(game, 303, 0, nil)
	guest.expect(wire.RelayGame, 303, host.slot, "")
	legacy.expect(wire.RelayGame, 303, host.slot, "")

	// 部署允许较大普通帧时，超过 SH1 硬顶的定向帧仍要双向收发 RS。
	big := bytes.Repeat([]byte{'x'}, 65537)
	host.send(game, 7, guest.slot, big)
	p = guest.read()
	if p.MsgID != 7 || p.Flags != game || p.Seq != host.slot || !bytes.Equal(p.Payload, big) {
		t.Fatal("large RS fallback changed the directed frame")
	}
	guest.ping("still-rs")
	// 禁言仍按账号挡 Room，不能靠给正文改用短头绕开；Game 不受禁言影响。
	host.send(wire.FlagRelayControl, wire.RelayOpMute, guest.slot, []byte{1})
	guest.expect(wire.RelayControl, wire.RelayOpMuted, guest.slot, "\x01")
	writeRaw(guest, bytes.Join([][]byte{shortData(t, roomFlags, 20, host.slot, []byte("muted")), shortData(t, game, 21, host.slot, nil)}, nil))
	expectShort(host, game, 21, guest.slot, "")

	// 同一账号顶替原 socket、复用同一 slot，也不继承已接受的能力。
	replacement, _ := h.connect(room, "acc-b", token.RoleMember, 8)
	replacement.expect(wire.RelayControl, wire.RelayOpMuted, guest.slot, "\x01") // 禁言是房间状态，会随席位保留
	guest.expectClosed(wire.RelayReasonReplaced)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonReplaced, "acc-b")
	writeRaw(host, shortData(t, game, 8, guest.slot, []byte("reset")))
	replacement.expect(wire.RelayGame, 8, host.slot, "reset")
	writeRaw(replacement, []byte{8, 0, 1, 0})
	replacement.expectClosed(wire.RelayReasonProtocol)
}

func TestShortHeaderNegotiationGates(t *testing.T) {
	h := newHarness(t, false, func(c *relay.Config) {
		c.ShortHeader = true
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1 << wire.DeliveryIntent}}
	})
	for _, tc := range []struct {
		name string
		op   uint32
		slot uint32
		body []byte
	}{{"unsolicited-accept", wire.RelayOpShortAccept, 0, []byte{1}}, {"wrong-slot", wire.RelayOpShortOffer, 1, []byte{1}},
		{"no-version", wire.RelayOpShortOffer, 0, nil}, {"extra", wire.RelayOpShortOffer, 0, []byte{1, 1}},
		{"unknown-version", wire.RelayOpShortOffer, 0, []byte{2}}} {
		c, _ := h.connect(tc.name, "host", token.RoleHost, 8)
		c.send(wire.FlagRelayControl, tc.op, tc.slot, tc.body)
		c.expectClosed(wire.RelayReasonProtocol)
	}
	pre := h.raw()
	offerShort(pre)
	pre.expectClosed(wire.RelayReasonProtocol)
	pre = h.raw()
	writeRaw(pre, []byte{8, 0, 1, 0}) // 首帧连 16 字节都没有，不等超时
	pre.expectClosed(wire.RelayReasonProtocol)
	c, _ := h.connect("pre-accept", "host", token.RoleHost, 8)
	writeRaw(c, []byte{8, 0, 1, 0})
	c.expectClosed(wire.RelayReasonProtocol)

	dl, _ := dlrConnect(h, "only-dl", "host", "session", 1)
	offerShort(dl)
	dl.ping("no-sh") // DL1 忽略 Offer（没有 Accept），连社交通道也不能用短头
	writeRaw(dl, []byte{16, 0, 1, 0})
	dl.expectClosed(wire.RelayReasonProtocol)

	off := newHarness(t, false, nil)
	c, _ = off.connect("opt-out", "host", token.RoleHost, 8)
	offerShort(c)
	c.ping("still-rs")
	writeRaw(c, []byte{8, 0, 1, 0})
	c.expectClosed(wire.RelayReasonProtocol)
}

func TestShortHeaderLimits(t *testing.T) {
	h := newHarness(t, false, func(c *relay.Config) {
		c.ShortHeader = true
		c.MaxPayloadBytes, c.RoomBytesPerSecond = 64, 64
		c.RoomFramesPerSecond = 100 // 第二帧仅因正文字节额度耗尽而丢
		c.SnapshotMaxBytes = 256
	})
	host, a, b := h.room3("sh-limits")
	upgradeShort(host)
	upgradeShort(a)
	first := shortData(t, wire.FlagRelayRoom, 11, host.slot, make([]byte, 64))
	second := shortData(t, wire.FlagRelayRoom, 12, host.slot, make([]byte, 64))
	writeRaw(a, bytes.Join([][]byte{first, second, shortData(t, wire.FlagRelayGame, 13, b.slot, nil)}, nil))
	expectShort(host, wire.FlagRelayRoom, 11, a.slot, string(make([]byte, 64)))
	expectShort(host, wire.FlagRelayGame, 13, a.slot, "") // 超额的第二条 Room 被丢，不影响 Game
	host.snapshot(11, make([]byte, 257))
	host.expectRejected(wire.RelayRejected{Op: wire.RelayOpSnapshot, Code: wire.RelayRejectTooBig, Seq: 11})
	host.ping("discarded")
	writeRaw(a, []byte{8, 0, 1, 65}) // 正文未到也要按本地普通上限立即拒绝
	a.expectClosed(wire.RelayReasonFrameTooBig)
	host.expectMember(wire.RelayOpMemberLeft, a.slot, wire.RelayReasonFrameTooBig, "acc-a")
	upgradeShort(b)
	writeRaw(b, []byte{8, 0x80, 0, 1, 0}) // 非规范 ID，不能静默改按 RS 解或跳过去
	b.expectClosed(wire.RelayReasonProtocol)
}

func TestShortHeaderSharesFrameRateWithRS(t *testing.T) {
	h := newHarness(t, false, func(c *relay.Config) {
		c.ShortHeader = true
		c.FramesPerSecond = 3
	})
	host, _ := h.connect("sh-frame-rate", "host", token.RoleHost, 8)
	upgradeShort(host) // Offer 也属于上行帧
	rs, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayGame, Seq: host.slot}}, 64)
	if err != nil {
		t.Fatal(err)
	}
	// 使用自己作目标，不会产生下行；混排数据帧不能分开享用两个令牌桶。
	short := shortData(t, wire.FlagRelayGame, 0, host.slot, nil)
	writeRaw(host, bytes.Join([][]byte{short, rs, short, rs}, nil))
	host.expectClosed(wire.RelayReasonRateLimited)
}

// 真实 WS 消息与 TCP 连接在同一普通房内互通：上行按流分帧，而下行给浏览器每条二进制消息恰好一帧。
func TestShortHeaderTCPAndWebSocket(t *testing.T) {
	const room = "sh-tcp-ws"
	h := newHarness(t, false, func(c *relay.Config) { c.ShortHeader = true })
	host, _ := h.connect(room, "host", token.RoleHost, 8)
	upgradeShort(host)
	l, err := wsconn.Listen("127.0.0.1:0", wsconn.Config{Path: "/relay", HandshakeTimeout: 3 * time.Second, MaxMessageBytes: int64(h.server.Config().MaxFrameBytes())})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- h.server.Serve(l) }()
	t.Cleanup(func() {
		_ = l.Close()
		if err := <-served; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve WS: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://"+l.Addr().String()+"/relay", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	write := func(frame []byte) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageBinary, frame); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []byte {
		t.Helper()
		kind, b, err := ws.Read(ctx)
		if err != nil || kind != websocket.MessageBinary {
			t.Fatalf("WS read: type=%v err=%v", kind, err)
		}
		return b
	}
	rs := func(p wire.Packet) []byte {
		t.Helper()
		b, err := wire.EncodeRelay([]*wire.Packet{&p}, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	write(rs(wire.Packet{Payload: []byte(h.token(room, "ws", token.RoleMember, 8))}))
	welcome, err := wire.DecodeRelay(read(), 65536)
	if err != nil || len(welcome) != 1 || welcome[0].MsgID != wire.RelayOpWelcome || welcome[0].Seq != 2 {
		t.Fatalf("WS welcome: %+v, %v", welcome, err)
	}
	host.expectMember(wire.RelayOpMemberJoined, 2, wire.RelayReasonNone, "ws")
	write(rs(wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpShortOffer, Payload: []byte{1}}))
	if got := read(); !bytes.Equal(got, rs(wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpShortAccept, Payload: []byte{1}})) {
		t.Fatalf("WS Accept message: %x", got)
	}
	frame := shortData(t, wire.FlagRelayRoom, 128, host.slot, []byte("ws"))
	write(frame[:2]) // 分在两条 WS 消息里，中间恰好是未收完的 varint
	write(append(frame[2:], rs(wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing})...))
	expectShort(host, wire.FlagRelayRoom, 128, 2, "ws")
	if got := read(); !bytes.Equal(got, rs(wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPong})) {
		t.Fatalf("WS Pong message: %x", got)
	}
	short := []byte{8, 0, 2, 0}
	writeRaw(host, bytes.Repeat(short, 2))
	for range 2 {
		if got := read(); !bytes.Equal(got, []byte{8, 0, 1, 0}) {
			t.Fatalf("WS expected one complete 4B frame per message, got %x", got)
		}
	}
}
