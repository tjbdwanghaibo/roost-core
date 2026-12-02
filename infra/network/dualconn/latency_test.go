package dualconn

import (
	"bytes"
	"encoding/binary"
	"net"
	"sort"
	"testing"
	"time"

	kcp "github.com/tjbdwanghaibo/roost-core/infra/network/dualconn/internal/kcp"
)

// 只调度完整 UDP 包，使用真实 KCP 时钟；不丢弃或拆改 TCP 应用字节。
// 固定抖动制造可重复的乱序，验证小消息在有拥塞控制时不会持续积压。
type delayedPacket struct {
	at   time.Time
	to   *Conn
	data []byte
}
type delayedPackets struct {
	net.PacketConn
	queue *[]delayedPacket
	peer  *Conn
	count int
}

func (p *delayedPackets) LocalAddr() net.Addr { return &net.UDPAddr{Port: 1} }
func (p *delayedPackets) WriteTo(b []byte, _ net.Addr) (int, error) {
	p.count++
	jitter := []int{0, 7, -7, 3, -3, 5, -5}[p.count%7]
	*p.queue = append(*p.queue, delayedPacket{time.Now().Add(time.Duration(20+jitter) * time.Millisecond), p.peer, bytes.Clone(b)})
	return len(b), nil
}

func TestUDPControlDoesNotAccumulateLatency(t *testing.T) {
	var queue []delayedPacket
	a, b := &delayedPackets{queue: &queue}, &delayedPackets{queue: &queue}
	config := Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 750 * time.Millisecond, SessionTimeout: 10 * time.Second}
	master := bytes.Repeat([]byte{8}, 32)
	client, err := newConn(config, UDP, master, false, nil, a, a.LocalAddr(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := newConn(config, UDP, master, true, nil, b, b.LocalAddr(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	a.peer, b.peer = server, client
	before := kcp.DefaultSnmp.Copy()
	start := time.Now()
	nextInput, nextFrame, nextProbe := start, start, start
	const count = 100
	sent := make([]time.Time, 0, count)
	var latencies []time.Duration
	var serverBytes, clientBytes []byte
	maxPending := 0
	drain := func(c *Conn, into *[]byte) {
		for c.Stats().BufferedReceiveBytes != 0 {
			buf := make([]byte, chunkSize)
			n, err := c.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			*into = append(*into, buf[:n]...)
		}
	}
	write := func(c *Conn, p []byte) {
		if _, err := c.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	writeFrame := func(header, body []byte) {
		if _, err := server.WriteMessage(header, body); err != nil {
			t.Fatal(err)
		}
	}
	for len(latencies) < count && time.Since(start) < 9*time.Second {
		now := time.Now()
		if len(sent) < count && !now.Before(nextInput) {
			var input [8]byte
			binary.BigEndian.PutUint64(input[:], uint64(len(sent)+1))
			sent = append(sent, now)
			write(client, input[:])
			nextInput = nextInput.Add(50 * time.Millisecond)
		}
		if !now.Before(nextFrame) && len(sent) < count {
			// Gate 的 header 与 payload 原来分别 Write；修复后走 WriteMessage。
			writeFrame(make([]byte, 4), make([]byte, 1600))
			nextFrame = nextFrame.Add(50 * time.Millisecond)
		}
		if !now.Before(nextProbe) {
			client.send(message{kind: msgPing, epoch: 1, ack: client.recvSeq})
			server.send(message{kind: msgPing, epoch: 1, ack: server.recvSeq})
			nextProbe = nextProbe.Add(100 * time.Millisecond)
		}
		sort.SliceStable(queue, func(i, j int) bool { return queue[i].at.Before(queue[j].at) })
		n := 0
		for n < len(queue) && !queue[n].at.After(now) {
			n++
		}
		ready := append([]delayedPacket(nil), queue[:n]...)
		queue = queue[n:]
		for _, p := range ready {
			if err := p.to.handle(incoming{link: linkUDP, packet: p.data, peer: a.LocalAddr()}, now); err != nil {
				t.Fatal(err)
			}
		}
		drain(server, &serverBytes)
		for len(serverBytes) >= 8 {
			var header [4]byte
			binary.BigEndian.PutUint32(header[:], 1)
			writeFrame(header[:], serverBytes[:8])
			serverBytes = serverBytes[8:]
		}
		drain(client, &clientBytes)
		for len(clientBytes) >= 4 {
			size := 1604
			if binary.BigEndian.Uint32(clientBytes[:4]) == 1 {
				size = 12
			}
			if len(clientBytes) < size {
				break
			}
			if size == 12 {
				seq := binary.BigEndian.Uint64(clientBytes[4:12])
				if seq != uint64(len(latencies)+1) {
					t.Fatalf("stream reordered: %d", seq)
				}
				latencies = append(latencies, now.Sub(sent[seq-1]))
			}
			clientBytes = clientBytes[size:]
		}
		for _, c := range []*Conn{client, server} {
			if err := c.pump(now); err != nil {
				t.Fatal(err)
			}
			maxPending = max(maxPending, c.kcp.WaitSnd())
		}
		time.Sleep(time.Millisecond)
	}
	after := kcp.DefaultSnmp.Copy()
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	if len(latencies) == 0 {
		t.Fatal("no responses")
	}
	p99 := latencies[(len(latencies)*99-1)/100]
	t.Logf("received=%d/%d p99=%v max_pending=%d retransmits=%d fast=%d early=%d rto=%d", len(latencies), count, p99, maxPending, after.RetransSegs-before.RetransSegs, after.FastRetransSegs-before.FastRetransSegs, after.EarlyRetransSegs-before.EarlyRetransSegs, after.LostSegs-before.LostSegs)
	if len(latencies) != count || p99 > 250*time.Millisecond {
		t.Fatalf("bounded 40ms RTT stream accumulated latency: received=%d p99=%v", len(latencies), p99)
	}
}

func TestUDPAcknowledgementBypassesFullKCPQueue(t *testing.T) {
	c := idleConn(t, Hybrid)
	for i := 0; i < 128; i++ {
		if c.kcp.Send(encodeMessage(message{kind: msgData, epoch: 1, seq: uint64(i + 1), payload: []byte{1}})) != 0 {
			t.Fatal("fill KCP")
		}
	}
	before := c.kcp.WaitSnd()
	if !c.send(message{kind: msgAck, epoch: 1, ack: 7}) {
		t.Fatal("full reliable queue blocks cumulative ACK")
	}
	if got := c.kcp.WaitSnd(); got != before {
		t.Fatalf("ACK entered reliable data queue: %d -> %d", before, got)
	}
}
