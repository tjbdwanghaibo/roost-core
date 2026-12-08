package relay

import (
	"net"
	"sync"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 不启动 writer，以便检查并发投递后的整条 FIFO，以及慢席包含在途字节的硬上限。
func shortQueueRoom(t *testing.T, queueBytes int) (*room, *conn, *conn, *conn) {
	t.Helper()
	s := &Server{config: Config{ShortHeader: true, SendQueueBytes: queueBytes}.WithDefaults()}
	r := &room{server: s, members: make(map[uint32]*conn)}
	for slot := uint32(1); slot <= 3; slot++ {
		a, b := net.Pipe()
		t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
		c := newConn(s, a)
		c.slot = slot
		r.members[slot] = c
	}
	r.host = r.members[1]
	return r, r.host, r.members[2], r.members[3]
}

func TestShortHeaderAcceptFIFO(t *testing.T) {
	r, host, a, b := shortQueueRoom(t, 1<<20)
	direct := &wire.Packet{Flags: wire.FlagRelayRoom, MsgID: 10, Seq: a.slot}
	offer := &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpShortOffer, Payload: []byte{1}}
	r.forwardRoom(host, direct) // 未协商
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			<-start
			for range 40 {
				r.forwardRoom(host, direct)
			}
		})
	}
	wg.Go(func() { <-start; a.control(r, offer) })
	close(start)
	wg.Wait()
	r.forwardRoom(host, direct) // 已协商
	a.control(r, offer)         // 重复 Offer 不能再排一个 Accept
	if len(a.queue) != 163 || !a.shortHeader {
		t.Fatalf("queue=%d, negotiated=%t", len(a.queue), a.shortHeader)
	}
	accepted := false
	for i, frame := range a.queue {
		if frame[0] == 'R' {
			p, err := wire.DecodeRelay(frame, 1)
			if err != nil || len(p) != 1 || accepted {
				t.Fatalf("unexpected RS at %d: %x (%v)", i, frame, err)
			}
			if p[0].MsgID == wire.RelayOpShortAccept {
				if p[0].Flags != wire.FlagRelayControl || p[0].Seq != 0 || string(p[0].Payload) != "\x01" {
					t.Fatalf("bad Accept at %d: %+v", i, p[0])
				}
				accepted = true
			}
		} else if !accepted || frame[0] != wire.FlagRelayRoom {
			t.Fatalf("short frame on wrong side of Accept at %d: %x", i, frame)
		}
	}
	if !accepted || a.queue[0][0] != 'R' || a.queue[len(a.queue)-1][0] != wire.FlagRelayRoom {
		t.Fatal("missing RS / Accept / SH1 boundary")
	}
	for _, flags := range []byte{wire.FlagRelayRoom, wire.FlagRelayGame} {
		p := &wire.Packet{Flags: flags, Seq: wire.RelayAll, Payload: []byte("shared")}
		if flags == wire.FlagRelayRoom {
			r.forwardRoom(host, p)
		} else {
			r.forwardGame(host, p)
		}
		x, y := a.queue[len(a.queue)-1], b.queue[len(b.queue)-1]
		if x[0] != 'R' || &x[0] != &y[0] {
			t.Fatal("broadcast no longer shares one RS frame across upgraded and legacy recipients")
		}
	}
}

func TestShortHeaderQueueLimit(t *testing.T) {
	offer := &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpShortOffer, Payload: []byte{1}}
	r, host, a, b := shortQueueRoom(t, 21) // 17B Accept + 4B 空短帧
	b.enqueue(make([]byte, 5))
	b.control(r, offer)
	if b.shortHeader || !b.closing || b.reason != wire.RelayReasonSlowConsumer || len(b.queue) != 1 {
		t.Fatalf("failed Accept published capability: short=%t reason=%v queue=%d", b.shortHeader, b.reason, len(b.queue))
	}
	a.control(r, offer)
	p := &wire.Packet{Flags: wire.FlagRelayRoom, Seq: a.slot}
	r.forwardRoom(host, p)
	if !a.shortHeader || a.queuedBytes != 21 || a.queuedFrames != 2 || a.closing {
		t.Fatalf("SH1 bytes not charged: bytes=%d frames=%d closing=%t", a.queuedBytes, a.queuedFrames, a.closing)
	}
	r.forwardRoom(host, p)
	if !a.closing || a.reason != wire.RelayReasonSlowConsumer || a.queuedBytes != 21 || host.closing {
		t.Fatalf("queue overflow: closing=%t reason=%v queued=%d", a.closing, a.reason, a.queuedBytes)
	}
}
