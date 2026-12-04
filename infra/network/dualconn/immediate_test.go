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

func TestKCPNativeACKScheduling(t *testing.T) {
	for _, format := range []string{"RD04", "RD05"} {
		for _, tc := range []struct {
			name              string
			start, count, una uint32
			acks              []uint32
		}{
			{"single", 0, 1, 1, []uint32{0}},
			{"eight_contiguous", 0, 8, 8, []uint32{7}},
			{"after_gap", 2, 2, 0, []uint32{2, 3}},
			{"native_clocking", 0, 48, 48, []uint32{47}}, // MTU / segment header
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c, wire, peer := captureUDPConn(t)
					c.protect.compact, peer.compact = format == "RD05", format == "RD05"
					for i := range tc.count {
						sn := tc.start + i
						body := peer.encodeMessage(message{kind: msgData, epoch: 1, seq: uint64(sn) + 1, payload: []byte{1}})
						segment := make([]byte, upstream.IKCP_OVERHEAD)
						copy(segment[:4], peer.id[:4])
						segment[4] = upstream.IKCP_CMD_PUSH
						binary.LittleEndian.PutUint16(segment[6:8], 128)
						binary.LittleEndian.PutUint32(segment[12:16], sn)
						binary.LittleEndian.PutUint32(segment[20:24], uint32(len(body)))
						in := incoming{link: linkUDP, peer: c.udpPeer, packet: peer.seal(linkUDP, append(segment, body...))}
						if err := c.handle(in, time.Now()); err != nil {
							t.Fatal(err)
						}
						if i+1 < 48 && len(wire.packets) != 0 {
							t.Fatalf("forced native ACK on input %d", i+1)
						}
					}
					if tc.count == 48 && len(wire.packets) != 1 {
						t.Fatal("native MTU clock did not flush ACKs")
					}
					time.Sleep(10 * time.Millisecond)
					if err := c.pump(time.Now()); err != nil {
						t.Fatal(err)
					}
					if tc.count == 1 && tc.start == 0 {
						controls := 0
						for _, record := range wire.packets {
							if record[5] == udpControl {
								controls++
							}
						}
						if format == "RD04" && controls != 1 || format == "RD05" && controls != 0 {
							t.Fatalf("%s: %d standalone controls for one block", format, controls)
						}
					}
					packets, _ := capturePayloads(t, wire, peer)
					if len(packets) != 1 || len(packets[0]) != len(tc.acks)*upstream.IKCP_OVERHEAD {
						t.Fatalf("native ACK output: %x", packets)
					}
					for i, want := range tc.acks {
						ack := packets[0][i*upstream.IKCP_OVERHEAD:]
						if ack[4] != upstream.IKCP_CMD_ACK || binary.LittleEndian.Uint32(ack[12:16]) != want || binary.LittleEndian.Uint32(ack[16:20]) != tc.una {
							t.Fatalf("unexpected ACK: %x", ack)
						}
					}
				})
			})
		}
	}
}

func TestCompactKCPPiggybackRequiresAnOpenSendWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, wire, peer := captureUDPConn(t)
		c.protect.compact, peer.compact = true, true
		write := func(text string) {
			t.Helper()
			if _, err := c.Write([]byte(text)); err != nil {
				t.Fatal(err)
			}
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		c.recvSeq, c.ackPending = 1, true
		write("first")
		if c.ackPending || c.ackSent != 1 || len(wire.packets) != 1 {
			t.Fatal("first PUSH should carry the cumulative ACK")
		}
		wire.packets = nil // 保持第一个 PUSH 在途，占住初始拥塞窗口。
		c.recvSeq, c.ackPending = 2, true
		write("second")
		if !c.ackPending || !c.kcp.HasUnsent() {
			t.Fatal("queued DATA consumed the pending ACK")
		}
		time.Sleep(20 * time.Millisecond)
		if err := c.pump(time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, record := range wire.packets {
			if record[5] != udpControl {
				continue
			}
			body, ok := peer.open(linkUDP, record)
			m, err := peer.decodeMessage(body)
			if !ok || err != nil || m.kind != msgAck || m.ack != 2 {
				t.Fatalf("unexpected control record: %+v, %v", m, err)
			}
			return
		}
		t.Fatal("no authenticated cumulative ACK escaped the full send window")
	})
}

func TestCompactKCPOutputMTU(t *testing.T) {
	c, wire, peer := captureUDPConn(t)
	c.protect.compact, peer.compact = true, true
	c.protect.counters[linkUDP-1] = ^uint64(0) - 1 // Full ten-byte counter.
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(wire.packets) != 1 || len(wire.packets[0]) != 1200 {
		t.Fatal("a full PUSH with the longest RD05 header must fit in 1200 bytes")
	}
	payloads, pushes := capturePayloads(t, wire, peer)
	if len(payloads) != 1 || len(payloads[0]) != 1152 || pushes != 1 {
		t.Fatal("unexpected authenticated KCP output size")
	}
}

func TestCompactKCPNoExtraCopiesAndRTO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, wire, peer := captureUDPConn(t)
		c.protect.compact, peer.compact = true, true
		if _, err := c.Write([]byte("input")); err != nil {
			t.Fatal(err)
		}
		pump := func() {
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		pump()
		time.Sleep(20 * time.Millisecond)
		pump()
		if len(wire.packets) != 1 {
			t.Fatalf("unexpected proactive write: %d datagrams", len(wire.packets))
		}
		// No peer ACK: the native RTO emits a newly sealed retransmission.
		time.Sleep(190 * time.Millisecond)
		pump()
		if len(wire.packets) != 2 || bytes.Equal(wire.packets[0], wire.packets[1]) {
			t.Fatal("missing native RTO write")
		}
		segments, pushes := capturePayloads(t, wire, peer)
		if pushes != 2 || len(segments) != 2 || !bytes.Equal(segments[0][12:16], segments[1][12:16]) || !bytes.Equal(segments[0][upstream.IKCP_OVERHEAD:], segments[1][upstream.IKCP_OVERHEAD:]) {
			t.Fatal("RTO did not retransmit the same PUSH and payload")
		}
	})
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
