package dualconn

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"testing/synctest"
	"time"

	upstream "github.com/xtaci/kcp-go/v5"
)

// 仅在当前测试 goroutine 调用 pump；收集完整加密 UDP 包，既不伪造 ACK，
// 也不依赖 loopback/socket 调度。后续 ACK 由未修改的上游 KCP 接收端产生。
type capturedUDP struct {
	net.PacketConn
	packets [][]byte
}

func (p *capturedUDP) LocalAddr() net.Addr { return &net.UDPAddr{Port: 2} }

func (p *capturedUDP) WriteTo(b []byte, _ net.Addr) (int, error) {
	p.packets = append(p.packets, bytes.Clone(b))
	return len(b), nil
}

func captureUDPConn(t *testing.T) (*Conn, *capturedUDP, *protector) {
	t.Helper()
	p := &capturedUDP{}
	key := bytes.Repeat([]byte{8}, 32)
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: time.Second, SessionTimeout: 3 * time.Second}, UDP, key, false, nil, p, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, p, newProtector(key, true)
}

func capturePayloads(t *testing.T, socket *capturedUDP, peer *protector) (payloads [][]byte, pushes int) {
	t.Helper()
	for _, packet := range socket.packets {
		plain, ok := peer.open(linkUDP, packet)
		if !ok {
			t.Fatal("UDP authentication failed")
		}
		if packet[5] == udpControl {
			continue
		}
		payloads = append(payloads, plain)
		for data := plain; len(data) >= upstream.IKCP_OVERHEAD; {
			size := int(binary.LittleEndian.Uint32(data[20:24]))
			if size > len(data)-upstream.IKCP_OVERHEAD {
				t.Fatal("invalid KCP output")
			}
			if data[4] == upstream.IKCP_CMD_PUSH {
				pushes++
			}
			data = data[upstream.IKCP_OVERHEAD+size:]
		}
	}
	socket.packets = nil
	return payloads, pushes
}

func TestUDPNewDataDoesNotWaitForUpdateDeadline(t *testing.T) {
	for _, firstWrite := range []bool{false, true} {
		name := "between_ticks"
		if firstWrite {
			name = "first_write"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, socket, peer := captureUDPConn(t)
				if !firstWrite {
					if err := c.pump(time.Now()); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Millisecond)
				}
				if _, err := c.Write(make([]byte, 128)); err != nil {
					t.Fatal(err)
				}
				queued := time.Now()
				if err := c.pump(queued); err != nil {
					t.Fatal(err)
				}
				_, pushes := capturePayloads(t, socket, peer)
				if pushes != 1 {
					t.Fatalf("new data did not produce its first PUSH in the enqueue turn: pushes=%d", pushes)
				}
				if !time.Now().Equal(queued) {
					t.Fatal("sending new data advanced the clock")
				}
			})
		})
	}
}

func TestUDPImmediateBatchPreservesCongestionWindowAndMessageBoundaries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, socket, peer := captureUDPConn(t)
		// 初始化空窗口后，在同一调度批次提交两个独立业务消息。
		if err := c.pump(time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, body := range [][]byte{[]byte("first"), []byte("second")} {
			if _, err := c.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.pump(time.Now()); err != nil {
			t.Fatal(err)
		}
		packets, pushes := capturePayloads(t, socket, peer)
		if pushes != 1 {
			t.Fatalf("initial congestion window must permit exactly one segment, got %d", pushes)
		}
		// 没有 ACK/新数据的邻近 pump 和下一周期不能重复发包，也不能越过 cwnd。
		for _, wait := range []time.Duration{0, 10 * time.Millisecond} {
			time.Sleep(wait)
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, got := capturePayloads(t, socket, peer); got != 0 {
				t.Fatalf("empty pump bypassed congestion window or retransmitted early: %d PUSH", got)
			}
		}
		var acknowledgements [][]byte
		remote := upstream.NewKCP(binary.LittleEndian.Uint32(packets[0][:4]), func(p []byte, n int) {
			acknowledgements = append(acknowledgements, bytes.Clone(p[:n]))
		})
		remote.SetMtu(1152)
		remote.WndSize(128, 128)
		remote.NoDelay(1, 10, 2, 0)
		var received []string
		for len(packets) != 0 {
			for _, packet := range packets {
				if remote.Input(packet, upstream.IKCP_PACKET_REGULAR, true) != 0 {
					t.Fatal("upstream peer rejected packet")
				}
			}
			for size := remote.PeekSize(); size >= 0; size = remote.PeekSize() {
				data := make([]byte, size)
				if remote.Recv(data) != size {
					t.Fatal("upstream peer receive failed")
				}
				m, err := decodeMessage(data)
				if err != nil || m.seq != uint64(len(received)+1) {
					t.Fatalf("message boundary or sequence changed: %+v %v", m, err)
				}
				received = append(received, string(m.payload))
			}
			for _, ack := range acknowledgements {
				packet := peer.seal(linkUDP, ack)
				if err := c.handle(incoming{link: linkUDP, packet: packet, peer: c.udpPeer}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			acknowledgements = nil
			packets, pushes = capturePayloads(t, socket, peer)
			if pushes > 1 {
				t.Fatal("one peer ACK caused duplicate DATA transmission")
			}
		}
		if len(received) != 2 || received[0] != "first" || received[1] != "second" {
			t.Fatalf("upstream peer received %q", received)
		}
	})
}

func TestUDPNewBatchDoesNotDoubleFlushEarlyRetransmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, socket, peer := captureUDPConn(t)
		c.config.Diagnostics = true
		var acknowledgements [][]byte
		remote := upstream.NewKCP(binary.LittleEndian.Uint32(c.protect.id[:4]), func(p []byte, n int) {
			acknowledgements = append(acknowledgements, bytes.Clone(p[:n]))
		})
		remote.SetMtu(1152)
		remote.WndSize(128, 128)
		remote.NoDelay(1, 10, 2, 0)
		deliver := func(packet []byte) {
			t.Helper()
			if remote.Input(packet, upstream.IKCP_PACKET_REGULAR, true) != 0 {
				t.Fatal("upstream peer rejected packet")
			}
			for _, ack := range acknowledgements {
				if err := c.handle(incoming{link: linkUDP, packet: peer.seal(linkUDP, ack), peer: c.udpPeer}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			acknowledgements = nil
		}
		write := func() {
			t.Helper()
			// 两个这样的 PUSH 不能合入一个 MTU，故可仅延迟前一个完整数据报。
			if _, err := c.Write(make([]byte, 600)); err != nil {
				t.Fatal(err)
			}
		}
		pump := func() ([][]byte, int) {
			t.Helper()
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
			return capturePayloads(t, socket, peer)
		}
		// 通过真实对端 ACK 让窗口可容纳至少3个segment，不设置KCP私有字段。
		for i := 0; i < 3; i++ {
			write()
			packets, pushes := pump()
			if pushes != 1 || len(packets) != 1 {
				t.Fatal("unexpected priming packet count")
			}
			deliver(packets[0])
			if _, pushes := capturePayloads(t, socket, peer); pushes != 0 {
				t.Fatal("priming ACK retransmitted a delivered packet")
			}
		}
		write()
		write()
		packets, pushes := pump()
		if pushes != 2 || len(packets) != 2 {
			t.Fatal("expected two independently delayable UDP packets")
		}
		// 保留较早数据报，只交付后一个；产生一个合法的later-ACK证据，
		// 尚未达到fastresend=2，且窗口还可容纳一个新segment。
		deliver(packets[1])
		if _, pushes := capturePayloads(t, socket, peer); pushes != 0 {
			t.Fatal("one later ACK unexpectedly emitted DATA")
		}
		time.Sleep(10 * time.Millisecond)
		write()
		packets, pushes = pump()
		if pushes != 1 || c.Stats().KCPRetransmits != 0 {
			t.Fatalf("new batch performed a second early decision: PUSH=%d stats=%+v", pushes, c.Stats())
		}
		// 单次flush只发新SN5；错误的Update+Flush会额外重传被延迟的SN3。
		if len(packets) != 1 || binary.LittleEndian.Uint32(packets[0][12:16]) != 5 {
			t.Fatal("new batch did not preserve the original one-flush decision")
		}
	})
}
