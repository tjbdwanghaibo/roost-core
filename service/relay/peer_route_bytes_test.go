package relay_test

import (
	"bytes"
	"net"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 只包客户端 TCP 连接：写入对应 Relay ingress，读出对应 egress；不含 TCP/IP 头。
type peerRouteMeter struct {
	net.Conn
	rx, tx int
}

func (m *peerRouteMeter) Read(p []byte) (int, error) {
	n, err := m.Conn.Read(p)
	m.rx += n
	return n, err
}

func (m *peerRouteMeter) Write(p []byte) (int, error) {
	n, err := m.Conn.Write(p)
	m.tx += n
	return n, err
}

// 普通房 SendRoom 的定向路由与 SendGame 经房主原样转发：只比较 B 收到同一正文的流量，
// 不比较两种通道的语义，也不模拟房主校验或结算。
func TestPeerRouteBytes(t *testing.T) {
	const room, msg = "peer-route-bytes", 101
	const frames, bodySize = 16, 64
	h := newHarness(t, false, nil)
	dial := h.dialer
	h.dialer = func() net.Conn { return &peerRouteMeter{Conn: dial()} }
	host, a, b := h.room3(room)
	witness, _ := h.connect(room, "witness", token.RoleMember, 8)
	host.expectMember(wire.RelayOpMemberJoined, witness.slot, wire.RelayReasonNone, "witness")
	peers := []*client{a, host, b, witness}

	for _, route := range []struct {
		name    string
		flag    byte
		channel wire.RelayChannel
		last    *client // 给 B 发帧的那一端
	}{
		{"targeted-room", wire.FlagRelayRoom, wire.RelayRoom, a},
		{"host-forward-game", wire.FlagRelayGame, wire.RelayGame, host},
	} {
		for _, c := range peers { // 握手、入房通知及上一轮屏障均已读完。
			m := c.conn.(*peerRouteMeter)
			m.rx, m.tx = 0, 0
		}
		for i := range frames {
			body := bytes.Repeat([]byte{byte(i)}, bodySize)
			a.send(route.flag, msg, b.slot, body) // 游戏通道不看成员写的目标。
			if route.last == host {
				p := host.read()
				if p.Flags != route.flag || p.MsgID != msg || p.Seq != a.slot || !bytes.Equal(p.Payload, body) {
					t.Fatalf("%s frame %d at H: %+v", route.name, i, p)
				}
				host.send(p.Flags, p.MsgID, b.slot, p.Payload)
			}
			p := b.read()
			if p.Flags != route.flag || p.MsgID != msg || p.Seq != route.last.slot || !bytes.Equal(p.Payload, body) {
				t.Fatalf("%s frame %d at B: %+v", route.name, i, p)
			}
		}

		var ingress, egress int
		for _, c := range peers {
			m := c.conn.(*peerRouteMeter)
			var wantRX, wantTX int
			if c == b || (route.last == host && c == host) {
				wantRX = frames * (wire.HeaderSize + bodySize)
			}
			if c == a || (route.last == host && c == host) {
				wantTX = frames * (wire.HeaderSize + bodySize)
			}
			if m.rx != wantRX || m.tx != wantTX {
				t.Fatalf("%s slot %d: RX/TX %d/%d B; want %d/%d", route.name, c.slot, m.rx, m.tx, wantRX, wantTX)
			}
			ingress += m.tx
			egress += m.rx
		}
		hm := host.conn.(*peerRouteMeter)
		t.Logf("%s: %d × %d B payload; RS bytes: relay in=%d out=%d total=%d, H rx=%d tx=%d", route.name, frames, bodySize, ingress, egress, ingress+egress, hm.rx, hm.tx)

		// 同一发送连接在数据之后广播标记；每个收件人的下一帧必须是标记，不能有误投或重复。
		// 发送者不会收到自己的广播，用同连接的 Pong 检查它。屏障流量不计入上面的读数。
		const marker = msg + 1
		route.last.send(route.flag, marker, wire.RelayAll, nil)
		route.last.ping("end")
		for _, c := range peers {
			if c != route.last {
				c.expect(route.channel, marker, route.last.slot, "")
			}
		}
	}
}
