package relay

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func frameTestConn(t *testing.T, cfg Config, slot uint32) (*conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	c := newConn(&Server{config: cfg.WithDefaults(), now: time.Now}, a)
	c.fc = newFrameConnection()
	c.slot = slot
	return c, b
}
func frameTestInput(id uint64, seq uint32, size int) *wire.Packet {
	p := binary.BigEndian.AppendUint64(nil, id)
	p = binary.BigEndian.AppendUint32(p, seq)
	p = binary.BigEndian.AppendUint32(p, 7)
	return &wire.Packet{Flags: wire.FlagRelayControl, MsgID: frameInput, Payload: append(p, make([]byte, size)...)}
}

func TestFC1LateReaderSealsExpiredBucketsAndPerSeatQuota(t *testing.T) {
	start := time.Now().Add(-210 * time.Millisecond)
	f := newFrameClock(&frameRules{hz: 30, inputs: map[uint32]bool{7: true}}, start)
	a, _ := frameTestConn(t, Config{}, 2)
	b, _ := frameTestConn(t, Config{}, 1)
	a.fc.live, b.fc.live = true, true
	r := &room{server: a.server, clock: f, maxMembers: 8, members: map[uint32]*conn{2: a, 1: b}}
	// Simulate a delayed timer. First network input must seal expired buckets itself, not backdate the input.
	r.frameControl(a, frameTestInput(f.timeline, 1, 0))
	initial := f.head
	if initial < 6 || len(f.pending) != 1 {
		t.Fatalf("head=%d pending=%d", f.head, len(f.pending))
	}
	input := func(c *conn, n uint32, size int) {
		p := frameTestInput(f.timeline, n, size)
		r.frameInputLocked(c, f.timeline, p.Payload[8:])
	}
	for n := uint32(2); n <= frameSeatItems+1; n++ {
		input(a, n, 0)
	}
	if f.lastSeq[a.slot] != frameSeatItems || len(f.pending) != frameSeatItems {
		t.Fatal("seat overran quota")
	}
	input(b, 1, 0)
	r.advanceFrameLocked(start.Add(time.Duration((initial+1)*uint64(time.Second)/30 + 1)))
	for n := uint64(1); n <= initial+1; n++ {
		raw := f.history[n%frameHistory]
		packets, err := wire.DecodeRelay(raw, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		p := packets[0].Payload
		if binary.BigEndian.Uint64(p[8:]) != n {
			t.Fatal("wrong frame")
		}
		if n <= initial && len(p) != 18 {
			t.Fatal("rewrote an expired cut")
		}
		if n > initial {
			if binary.BigEndian.Uint16(p[16:]) != 9 {
				t.Fatal("wrong batch")
			}
			for i := 0; i < 9; i++ {
				slot, seq := binary.BigEndian.Uint32(p[18+i*14:]), binary.BigEndian.Uint32(p[22+i*14:])
				if (i == 0 && (slot != 1 || seq != 1)) || (i > 0 && (slot != 2 || seq != uint32(i))) {
					t.Fatalf("unordered input %d,%d", slot, seq)
				}
			}
		}
	}
	// A 1024-seat room reserves wire fanout, rather than admitting a fixed 16 KiB cut and multiplying it by 1024.
	r.maxMembers = 1024
	input(a, 9, 256)
	if len(f.pending) != 0 || f.lastSeq[a.slot] != 8 {
		t.Fatal("fanout/seat seq charged on refusal")
	}
	input(a, 9, 0)
	if f.lastSeq[a.slot] != 9 {
		t.Fatal("per-tick quota not released")
	}
}

func TestFC1QueueRoomBoundIncludesInFlightAndReturnsOnWriterFailure(t *testing.T) {
	q := new(frameQueueBudget)
	cfg := Config{SendQueueBytes: 8 << 20, SendQueueFrames: 128}
	a, peer := frameTestConn(t, cfg, 1)
	b, _ := frameTestConn(t, cfg, 2)
	a.bindFrameQueue(q)
	b.bindFrameQueue(q)
	data := make([]byte, frameRoomQueueBytes/2)
	if !a.enqueueFrame(data, deliveryControl) {
		t.Fatal("first enqueue")
	}
	go a.writeLoop()
	deadline := time.Now().Add(time.Second)
	for {
		a.mu.Lock()
		inFlight := a.queuedFrames == 1 && len(a.queue) == 0
		a.mu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writer did not take first batch")
		}
		time.Sleep(time.Millisecond)
	}
	if !b.enqueueFrame(data, deliveryControl) {
		t.Fatal("second enqueue")
	}
	q.mu.Lock()
	s, n := q.bytes, q.frames
	q.mu.Unlock()
	if s != frameRoomQueueBytes || n != 2 {
		t.Fatalf("room charge %d/%d", s, n)
	}
	if b.enqueueFrame([]byte{1}, deliveryControl) || b.closeReason() != wire.RelayReasonSlowConsumer {
		t.Fatal("silently lost a frame or exceeded shared limit")
	}
	go b.writeLoop()
	<-b.writerDone
	peer.Close()
	<-a.writerDone
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.bytes != 0 || q.frames != 0 {
		t.Fatalf("leaked pending/in-flight charge: %d/%d", q.bytes, q.frames)
	}
}

// 三个卡住的成员把全房额度占满时，碰上额度的健康成员（自己队列为空）不能被当成慢消费者断开；
// 让位的是占得最多的卡住成员，健康成员这一帧照常入队，其余卡住成员不受牵连。
func TestFC1RoomQueueFullEvictsTheLargestHolderNotTheHealthyMember(t *testing.T) {
	q := new(frameQueueBudget)
	cfg := Config{SendQueueBytes: 8 << 20, SendQueueFrames: 128}
	stuckA, _ := frameTestConn(t, cfg, 1)
	stuckB, _ := frameTestConn(t, cfg, 2)
	stuckC, _ := frameTestConn(t, cfg, 3)
	healthy, _ := frameTestConn(t, cfg, 4)
	for _, c := range []*conn{stuckA, stuckB, stuckC, healthy} {
		c.bindFrameQueue(q)
	}
	// 没有 writer 在跑：三个成员的帧都积在各自队列里，合计正好占满全房字节额度。
	const mib = 1 << 20
	for c, n := range map[*conn]int{stuckA: 4, stuckB: 3, stuckC: 1} {
		for range n {
			if !c.enqueueFrame(make([]byte, mib), deliveryControl) {
				t.Fatalf("slot %d: filling enqueue refused", c.slot)
			}
		}
	}
	if !healthy.enqueueFrame(make([]byte, 1024), deliveryControl) {
		t.Fatalf("healthy member with an empty queue was cut as %v", healthy.closeReason())
	}
	if got := stuckA.closeReason(); got != wire.RelayReasonSlowConsumer {
		t.Fatalf("largest holder close reason = %v, want slow consumer", got)
	}
	for _, c := range []*conn{stuckB, stuckC, healthy} {
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			t.Fatalf("slot %d was cut although the largest holder already made room", c.slot)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.bytes != 4*mib+1024 || q.frames != 5 {
		t.Fatalf("room charge after eviction = %d bytes / %d frames", q.bytes, q.frames)
	}
}

// 请求者自己就是占得最多的那个时，仍按慢消费者断开它自己，不拿别人让位。
func TestFC1RoomQueueFullCutsTheRequesterWhenItHoldsTheMost(t *testing.T) {
	q := new(frameQueueBudget)
	cfg := Config{SendQueueBytes: 8 << 20, SendQueueFrames: 128}
	big, _ := frameTestConn(t, cfg, 1)
	small, _ := frameTestConn(t, cfg, 2)
	big.bindFrameQueue(q)
	small.bindFrameQueue(q)
	const mib = 1 << 20
	for range 6 {
		if !big.enqueueFrame(make([]byte, mib), deliveryControl) {
			t.Fatal("filling enqueue refused")
		}
	}
	for range 2 {
		if !small.enqueueFrame(make([]byte, mib), deliveryControl) {
			t.Fatal("filling enqueue refused")
		}
	}
	if big.enqueueFrame([]byte{1}, deliveryControl) || big.closeReason() != wire.RelayReasonSlowConsumer {
		t.Fatal("the largest holder made a smaller member yield")
	}
	small.mu.Lock()
	defer small.mu.Unlock()
	if small.closing {
		t.Fatal("smaller member was cut for the largest holder's frame")
	}
}

func TestFC1ReplayBudgetRefusesBeforePartialReplay(t *testing.T) {
	now := time.Now()
	f := newFrameClock(&frameRules{hz: 60}, now)
	a, _ := frameTestConn(t, Config{}, 1)
	r := &room{server: a.server, clock: f, maxMembers: 8, members: map[uint32]*conn{1: a}}
	r.advanceFrameLocked(now.Add(time.Second))
	f.replay.tokens = 0
	r.frameSyncLocked(a, 0, 0, now)
	if a.fc.live || len(a.queue) != 1 {
		t.Fatal("partially queued replay")
	}
	pkt, err := wire.DecodeRelay(a.queue[0], 1024)
	if err != nil {
		t.Fatal(err)
	}
	rejection, err := wire.DecodeRelayRejected(pkt[0].Payload)
	if err != nil || pkt[0].MsgID != wire.RelayOpRejected || rejection.Code != wire.RelayRejectTooSoon {
		t.Fatalf("expected explicit reject: %+v %v", rejection, err)
	}
	f.replay = newBucket(frameAuxBPS)
	r.frameSyncLocked(a, f.timeline, 55, now)
	if !a.fc.live || len(a.queue) != 1+1+5 {
		t.Fatal("non-contiguous warm replay")
	}
	pkt, err = wire.DecodeRelay(a.queue[1], 1024)
	if err != nil || pkt[0].MsgID != frameBegin || binary.BigEndian.Uint64(pkt[0].Payload[8:]) != 55 {
		t.Fatal("wrong warm base")
	}
}
