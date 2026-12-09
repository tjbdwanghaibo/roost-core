package relay

import (
	"bufio"
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func fcSessionPipe(t *testing.T, cfg Config) (*conn, net.Conn, *frameQueueBudget) {
	t.Helper()
	c, peer := frameTestConn(t, cfg, 1)
	c.claims.Delivery = "session"
	c.deliveryQ = new(deliveryQueue)
	b := new(frameQueueBudget)
	c.bindFrameQueue(b)
	return c, peer, b
}
func fcSessionWriter(t *testing.T, c *conn, peer net.Conn) {
	t.Helper()
	go c.writeLoop()
	_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
	t.Cleanup(func() {
		peer.Close()
		c.finish(wire.RelayReasonDisconnected, false)
		select {
		case <-c.writerDone:
		case <-time.After(3 * time.Second):
			t.Error("writer did not exit")
		}
	})
}
func fcPipeRead(t *testing.T, peer net.Conn, op uint32) *wire.Packet {
	t.Helper()
	p, err := wire.ReadRelay(peer, 1<<20)
	if err != nil || p.MsgID != op || p.RelayChannel() != wire.RelayControl {
		t.Fatalf("want op %d; packet %+v, error %v", op, p, err)
	}
	return p
}
func fcPipeRejected(t *testing.T, peer net.Conn, op uint32, seq uint64, code wire.RelayRejectCode) {
	t.Helper()
	v, err := wire.DecodeRelayRejected(fcPipeRead(t, peer, wire.RelayOpRejected).Payload)
	if err != nil || v != (wire.RelayRejected{Op: op, Seq: seq, Code: code}) {
		t.Fatalf("unexpected FC rejection: %+v %v", v, err)
	}
}

func TestFC1SessionOrderedBeginRejectIncludingOversize(t *testing.T) {
	c, peer, b := fcSessionPipe(t, Config{})
	f := newFrameClock(&frameRules{hz: 30}, time.Now())
	c.fc.wanted = true
	c.bindFrameQueue(&f.queue)
	_ = b
	r := &room{clock: f, delivery: new(roomDelivery), members: map[uint32]*conn{1: c}, server: c.server}
	// Queue both FC responses BEFORE starting the writer. An accidental enqueueControl for
	// ANY rejection would move it ahead of Begin, with no dependence on goroutine timing.
	r.waitForFrameKeyLocked(c)
	body := frameTestInput(f.timeline, 17, frameInputBytes+1)
	raw, err := wire.EncodeRelay([]*wire.Packet{body}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	c.reader = bufio.NewReader(bytes.NewReader(raw))
	if p, err := c.readFrame(); err != nil || p != nil {
		t.Fatal(p, err)
	}
	c.enqueueControl(wire.RelayOpPong, 0, []byte("DL/control"))
	if c.deliveryQ.pending.Len() != 1 || len(c.fc.dlPending) != 3 {
		t.Fatalf("wrong lanes: dl=%d fc=%d", c.deliveryQ.pending.Len(), len(c.fc.dlPending))
	}
	fcSessionWriter(t, c, peer)
	fcPipeRead(t, peer, wire.RelayOpPong)
	fcPipeRead(t, peer, frameBegin)
	fcPipeRejected(t, peer, frameSync, 0, wire.RelayRejectStaleSeq)
	fcPipeRejected(t, peer, frameInput, 17, wire.RelayRejectTooBig)
}

func TestFC1SessionSlowLaneKeepsInFlightAndDrainsDLFirst(t *testing.T) {
	c, peer, roomBudget := fcSessionPipe(t, Config{SendQueueFrames: 32, SendQueueBytes: 64 << 10, WriteTimeout: 3 * time.Second})
	frames, byteLimit := c.frameDLLimits()
	if frames < 2 {
		t.Fatal(frames)
	}
	data := frameRS(frameCut, make([]byte, byteLimit/frames-wire.HeaderSize))
	if !c.enqueueClock(data) {
		t.Fatal("first FC item")
	}
	fcSessionWriter(t, c, peer)
	// net.Pipe's first write cannot finish until we read it. All following admissions are
	// deterministic: one FC item is writing; the rest and every original DL item are queued.
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		inFlight := c.deliveryQ.writingBytes == len(data) && len(c.fc.dlPending) == 0
		c.mu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writer did not take first FC item")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 1; i < frames; i++ {
		if !c.enqueueClock(data) {
			t.Fatal("rejected within lane limit")
		}
	}
	dl := func(kind uint8, text, scope string) bool {
		return c.enqueueDelivery(wire.DeliveryMessage{Kind: kind, Meta: wire.DeliveryMeta{Group: scope}}, frameRS(wire.RelayOpDeliveryDown, []byte(text)))
	}
	if !dl(wire.DeliveryEvent, "strict", "") || !dl(wire.DeliveryCheckpoint, "restore", dlRoleQueue) || !c.enqueueControl(wire.RelayOpPong, 0, nil) {
		t.Fatal("FC consumed original DL reservation")
	}
	c.onRestoreDrained(func() { dl(wire.DeliveryEvent, "restore continuation", dlRoleQueue) })
	c.mu.Lock()
	used := c.fc.dlUsed
	c.mu.Unlock()
	roomBudget.mu.Lock()
	rf, rb := roomBudget.frames, roomBudget.bytes
	roomBudget.mu.Unlock()
	if used.frames != frames || used.bytes != byteLimit || rf != frames || rb != byteLimit {
		t.Fatalf("in-flight not charged: conn=%+v room=%d/%d", used, rf, rb)
	}
	if c.enqueueClock(data) {
		t.Fatal("FC exceeded limit including first in-flight item")
	}
	c.mu.Lock()
	kept := c.deliveryQ.pending.Len() == 3 && c.fc.dlUsed == (deliveryMeter{1, len(data)}) && !c.closing
	c.mu.Unlock()
	if !kept {
		t.Fatal("FC overflow purged strict/restore/control or released an in-flight charge")
	}
	fcPipeRead(t, peer, frameCut)
	for _, want := range []string{"strict", "restore"} {
		if got := string(fcPipeRead(t, peer, wire.RelayOpDeliveryDown).Payload); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
	fcPipeRead(t, peer, wire.RelayOpPong)
	if got := string(fcPipeRead(t, peer, wire.RelayOpDeliveryDown).Payload); got != "restore continuation" {
		t.Fatal(got)
	}
	if !bytes.Equal(fcPipeRead(t, peer, wire.RelayOpClosed).Payload, []byte{byte(wire.RelayReasonSlowConsumer)}) {
		t.Fatal("missing explicit slow-consumer termination")
	}
	<-c.writerDone
	if c.fc.dlUsed != (deliveryMeter{}) || c.queuedBytes != 0 || c.queuedFrames != 0 || roomBudget.frames != 0 || roomBudget.bytes != 0 {
		t.Fatalf("leaked queue charges: seat=%+v, room=%d/%d", c.fc.dlUsed, roomBudget.frames, roomBudget.bytes)
	}
}
