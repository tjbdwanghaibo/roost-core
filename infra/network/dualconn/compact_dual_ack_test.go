package dualconn

import (
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// Deliver four realtime blocks and one bulk block. Both lanes share a socket,
// not a cumulative frontier or deadline. Inspect the authenticated standalone ACKs.
func TestCompactDualACKLaneThresholdAndTail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, wire, peer := captureUDPConn(t)
		c.protect.compact, peer.compact = true, true
		deliver := func(id byte, seq uint64) {
			t.Helper()
			m := message{kind: msgData, epoch: 1, lane: id, seq: seq, payload: []byte{1}}
			if err := c.receive(m, linkUDP, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		ack := func(id byte, seq uint64) {
			t.Helper()
			if len(wire.packets) != 1 || wire.packets[0][5] != udpControl {
				t.Fatalf("expected one standalone control, got %d", len(wire.packets))
			}
			plain, ok := peer.open(linkUDP, wire.packets[0])
			if !ok {
				t.Fatal("unauthenticated control")
			}
			m, err := peer.decodeMessage(plain)
			if err != nil || m.kind != msgAck || m.lane != id || m.ack != seq || uint64(m.held) != seq {
				t.Fatalf("ACK %+v: %v", m, err)
			}
			wire.packets = nil
		}
		deliver(laneBulk, 1)
		for seq := uint64(1); seq < 4; seq++ {
			deliver(laneRealtime, seq)
		}
		if len(wire.packets) != 0 {
			t.Fatal("combined frontiers or premature tail ACK")
		}
		deliver(laneRealtime, 4)
		ack(laneRealtime, 4)
		time.Sleep(19 * time.Millisecond)
		if err := c.pump(time.Now()); err != nil || len(wire.packets) != 0 {
			t.Fatalf("bulk ACK before deadline: %v", err)
		}
		time.Sleep(time.Millisecond)
		if err := c.pump(time.Now()); err != nil {
			t.Fatal(err)
		}
		ack(laneBulk, 1)
	})
}

type failedACKSocket struct{ *capturedUDP }

func (*failedACKSocket) WriteTo([]byte, net.Addr) (int, error) { return 0, io.ErrShortWrite }

type shortNativeSocket struct{ *capturedUDP }

func (*shortNativeSocket) WriteTo(b []byte, _ net.Addr) (int, error) { return len(b) - 1, nil }

func TestCompactDualACKFailedWriteRetries(t *testing.T) {
	for _, short := range []bool{false, true} {
		c, wire, peer := captureUDPConn(t)
		c.protect.compact, peer.compact = true, true
		c.ackPending, c.recvSeq = true, 4
		c.udp = &failedACKSocket{wire}
		if short {
			c.udp = &shortNativeSocket{wire}
		}
		if err := c.pump(time.Now()); err != nil || !c.ackPending || c.ackSent != 0 {
			t.Fatalf("failed write advanced or cleared ACK: %v", err)
		}
		c.udp = wire
		if err := c.pump(time.Now()); err != nil || c.ackPending || len(wire.packets) != 1 {
			t.Fatalf("standalone retry: %v", err)
		}
		b, ok := peer.open(linkUDP, wire.packets[0])
		m, err := peer.decodeMessage(b)
		if !ok || err != nil || wire.packets[0][5] != udpControl || m.kind != msgAck || m.ack != 4 || m.held != 4 {
			t.Fatalf("bad ACK retry: %+v %v", m, err)
		}
	}
}
