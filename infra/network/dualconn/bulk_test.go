package dualconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"
)

func TestHybridBulkRouteUsesWholeWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    Mode
		parts   [][]byte
		wantTCP int
	}{
		{"small", Hybrid, [][]byte{make([]byte, chunkSize-1)}, 0},
		{"boundary", Hybrid, [][]byte{make([]byte, chunkSize)}, 1},
		{"tail", Hybrid, [][]byte{make([]byte, chunkSize+1)}, 2},
		{"parts", Hybrid, [][]byte{make([]byte, 4), make([]byte, chunkSize-4)}, 1},
		{"tcp_small", TCP, [][]byte{[]byte("small")}, 1},
		{"udp_bulk", UDP, [][]byte{make([]byte, chunkSize+1)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := idleConn(t, tc.mode)
			if _, err := c.WriteMessage(tc.parts...); err != nil {
				t.Fatal(err)
			}
			if err := c.pump(time.Now()); err != nil {
				t.Fatal(err)
			}
			peer := newProtector(bytes.Repeat([]byte{8}, 32), true)
			var gotTCP int
			for len(c.tcpOutput) > 0 {
				plain, ok := peer.open(linkTCP, <-c.tcpOutput)
				if !ok {
					t.Fatal("TCP record authentication")
				}
				m, err := decodeMessage(plain)
				if err != nil || m.kind != msgData {
					t.Fatalf("unexpected TCP message: %+v %v", m, err)
				}
				gotTCP++
			}
			if gotTCP != tc.wantTCP {
				t.Fatalf("TCP chunks=%d want=%d", gotTCP, tc.wantTCP)
			}
			for _, item := range c.tx {
				if item.sentTCP != (tc.wantTCP > 0) {
					t.Fatal("tail chunk used a different carrier")
				}
			}
			if tc.wantTCP == 0 && c.kcp.WaitSnd() == 0 {
				t.Fatal("UDP data was not submitted to KCP")
			}
		})
	}
}

func TestHybridMixedOrderSharesReceiveBudget(t *testing.T) {
	c := idleConn(t, Hybrid)
	b := &budget{limit: 1 << 20}
	b.used.Store(int64(c.transportBytes))
	c.budget = b
	now := time.Now()
	put := func(seq uint64, data string, link byte) error {
		return c.receive(message{kind: msgData, epoch: 1, seq: seq, payload: []byte(data)}, link, now)
	}
	if err := put(3, "third", linkTCP); err != nil {
		t.Fatal(err)
	}
	if c.recvSeq != 0 || len(c.rx) != 0 {
		t.Fatal("gap was exposed to Read/ACK")
	}
	cost := len("third") + messageHeader
	if err := put(3, "third", linkUDP); err != nil {
		t.Fatal(err)
	}
	if c.rxBytes != cost || b.used.Load() != int64(c.transportBytes+cost) {
		t.Fatal("duplicate charged budget twice")
	}
	if err := put(3, "other", linkTCP); !errors.Is(err, ErrProtocol) {
		t.Fatalf("conflicting duplicate: %v", err)
	}
	if err := put(1, "first", linkUDP); err != nil {
		t.Fatal(err)
	}
	if c.recvSeq != 1 {
		t.Fatal("ACK crossed unresolved sequence2")
	}
	if err := put(2, "second", linkTCP); err != nil {
		t.Fatal(err)
	}
	if c.recvSeq != 3 || len(c.rxPending) != 0 {
		t.Fatal("contiguous pending prefix not promoted")
	}
	want := []byte("firstsecondthird")
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("ordered read=%q %v", got, err)
	}
	if c.rxBytes != 0 || b.used.Load() != int64(c.transportBytes) {
		t.Fatal("Read did not return pending ownership")
	}
	if err := put(3, "third", linkTCP); err != nil || c.rxBytes != 0 {
		t.Fatal("delivered replay allocated again")
	}
	if err := put(5, "unfilled", linkUDP); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if b.used.Load() != 0 || len(c.rxPending) != 0 {
		t.Fatal("Close leaked out-of-order budget")
	}
}

func TestHybridReorderLimitsAndSingleCarrierOrdering(t *testing.T) {
	t.Run("gap", func(t *testing.T) {
		c := idleConn(t, Hybrid)
		m := message{kind: msgData, epoch: 1, seq: 4097, payload: []byte{1}}
		if err := c.receive(m, linkTCP, time.Now()); !errors.Is(err, ErrProtocol) {
			t.Fatalf("gap=%v", err)
		}
		m.seq = 4096
		if err := c.receive(m, linkTCP, time.Now()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		c := idleConn(t, Hybrid)
		c.config.MaxBufferedBytes = messageHeader + 1
		m := message{kind: msgData, epoch: 1, seq: 2, payload: []byte{1}}
		if err := c.receive(m, linkTCP, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := c.receive(m, linkUDP, time.Now()); err != nil {
			t.Fatal("duplicate at full budget", err)
		}
		m.seq = 1
		if err := c.receive(m, linkUDP, time.Now()); !errors.Is(err, ErrCapacity) {
			t.Fatalf("gap fill exceeded byte budget: %v", err)
		}
	})
	t.Run("combined_count", func(t *testing.T) {
		c := idleConn(t, Hybrid)
		now := time.Now()
		for seq := uint64(1); seq < 4096; seq++ {
			if err := c.receive(message{kind: msgData, epoch: 1, seq: seq, payload: []byte{1}}, linkUDP, now); err != nil {
				t.Fatal(err)
			}
		}
		m := message{kind: msgData, epoch: 1, seq: 4097, payload: []byte{2}}
		if err := c.receive(m, linkTCP, now); err != nil {
			t.Fatal(err)
		}
		m.seq = 4096
		if err := c.receive(m, linkUDP, now); !errors.Is(err, ErrCapacity) {
			t.Fatalf("combined chunk count escaped limit: %v", err)
		}
		if _, err := c.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		if err := c.receive(m, linkUDP, now); err != nil {
			t.Fatal(err)
		}
		if c.recvSeq != 4097 || len(c.rx) != 4096 || len(c.rxPending) != 0 {
			t.Fatal("slot release did not permit ordered promotion")
		}
	})
	for _, mode := range []Mode{TCP, UDP} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			c := idleConn(t, mode)
			link := byte(linkTCP)
			if mode == UDP {
				link = linkUDP
			}
			m := message{kind: msgData, epoch: 1, seq: 2, payload: []byte{1}}
			if err := c.receive(m, link, time.Now()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("single carrier accepted gap: %v", err)
			}
			m.seq = 1
			wrong := byte(linkUDP)
			if link == linkUDP {
				wrong = linkTCP
			}
			if err := c.receive(m, wrong, time.Now()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("single carrier accepted wrong link: %v", err)
			}
		})
	}
}

func TestHybridUnsubmittedTCPBulkUsesKCPWhenOutputStalls(t *testing.T) {
	c := idleConn(t, Hybrid)
	// 合法控制记录填满输出队列；首块 bulk 尚未成功提交任何链路。
	for i := 0; i < tcpOutputCapacity; i++ {
		if !c.sendTCP(message{kind: msgPing, epoch: 1}) {
			t.Fatal("failed to fill TCP output with control records")
		}
	}
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	if c.sentSeq != 0 || c.highestSent != 0 || c.Stats().BulkTCPDisabled {
		t.Fatal("full TCP queue unexpectedly submitted or disabled the first chunk")
	}
	now := start.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	s := c.Stats()
	if s.BulkTCPDisabled || s.BulkTCPRescueThrough != 1 || s.Active != UDP || s.Switches != 0 || c.epoch != 1 {
		t.Fatalf("TCP admission stall incorrectly selected epoch2: %+v", s)
	}
	if c.sentSeq != 1 || c.highestSent != 1 || c.tx[0].sentTCP || c.kcp.WaitSnd() == 0 {
		t.Fatal("first chunk was not submitted to KCP after TCP admission stalled")
	}
	if !c.lastAck.Equal(start) || len(c.tcpOutput) != tcpOutputCapacity {
		t.Fatal("fallback extended the deadline or disturbed queued TCP controls")
	}
}

func TestHybridTCPBulkStallReplaysWithoutExtendingDeadline(t *testing.T) {
	c := idleConn(t, Hybrid)
	if _, err := c.Write(make([]byte, chunkSize+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("small")); err != nil {
		t.Fatal(err)
	}
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	if !c.tx[0].sentTCP || !c.tx[1].sentTCP || c.tx[2].sentTCP {
		t.Fatal("unexpected initial route")
	}
	oldTCP := len(c.tcpOutput)
	now := start.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.bulkTCPDisabled || c.bulkTCPRescueThrough != 3 || c.epoch != 1 || !c.lastAck.Equal(start) {
		t.Fatal("bulk fallback changed Session/epoch/deadline")
	}
	for _, item := range c.tx {
		if item.sentTCP {
			t.Fatal("pending chunk not replayed over KCP")
		}
	}
	if len(c.tcpOutput) != oldTCP || c.kcp.WaitSnd() == 0 {
		t.Fatal("fallback did not use UDP")
	}
	c.rescueBulkTCP(c.bulkTCPRescueThrough)
	if c.sentSeq != c.txSeq {
		t.Fatal("duplicate rescue frontier restarted replay")
	}
	beforeKCP := c.kcp.WaitSnd()
	now = start.Add(c.config.FailoverTimeout * 2)
	c.lastUDP = now
	if err := c.pump(now); err != nil || c.epoch != 1 {
		t.Fatalf("ACK-only stall reselected failed TCP: %v", err)
	}
	if c.kcp.WaitSnd() != beforeKCP {
		t.Fatal("ACK-only stall submitted the same rescue range again")
	}
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(now); err != nil || len(c.tcpOutput) != oldTCP+1 || !c.tx[len(c.tx)-1].sentTCP {
		t.Fatal("new bulk did not retain TCP after temporary stall", err)
	}
	if c.bulkTCPRescueThrough != 3 {
		t.Fatal("new tail extended rescue before the head progressed")
	}
	now = start.Add(c.config.SessionTimeout)
	c.lastUDP = now
	if err := c.pump(now); err == nil {
		t.Fatal("bulk fallback indefinitely extended delivery deadline")
	}
}

func TestHybridUDPHeadIsNotBlamedOnLaterTCPBulk(t *testing.T) {
	c := idleConn(t, Hybrid)
	_, _ = c.Write([]byte("UDP head"))
	_, _ = c.Write(make([]byte, chunkSize))
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	now := start.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.epoch != 2 || c.bulkTCPDisabled {
		t.Fatal("later TCP chunk misattributed earlier UDP hole")
	}
}

func TestHybridTCPRescueAdvancesOnlyAfterPrefixAcknowledged(t *testing.T) {
	c := idleConn(t, Hybrid)
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	now := start.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.Stats().BulkTCPRescueThrough != 1 {
		t.Fatal("first rescue did not capture its exact frontier")
	}
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(now); err != nil || !c.tx[1].sentTCP {
		t.Fatal("new bulk tail could not use TCP during rescue", err)
	}
	beforeKCP := c.kcp.WaitSnd()
	now = now.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.bulkTCPRescueThrough != 1 || c.kcp.WaitSnd() != beforeKCP || c.epoch != 1 {
		t.Fatal("unacknowledged rescue head captured the future tail or replayed again")
	}
	if err := c.acknowledge(1, now); err != nil {
		t.Fatal(err)
	}
	ackTime := now
	now = now.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.bulkTCPRescueThrough != 2 || c.bulkTCPDisabled || c.tx[0].sentTCP || !c.lastAck.Equal(ackTime) {
		t.Fatal("new TCP head did not get an independent bounded rescue")
	}
	beforeKCP = c.kcp.WaitSnd()
	now = now.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil || c.kcp.WaitSnd() != beforeKCP {
		t.Fatal("second rescue repeated the same Session sequence", err)
	}
}

func TestHybridTCPClosureReplaysAndWaitsForDeliveryDeadline(t *testing.T) {
	c := idleConn(t, Hybrid)
	_, _ = c.Write(make([]byte, chunkSize))
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	if err := c.handle(incoming{link: linkTCP, err: io.EOF}, start); err != nil {
		t.Fatal(err)
	}
	now := start.Add(c.config.FailoverTimeout)
	c.lastUDP = now
	if err := c.pump(now); err != nil || c.epoch != 1 || !c.bulkTCPDisabled || c.tx[0].sentTCP {
		t.Fatalf("TCP close lost healthy UDP: %v", err)
	}
	seq := c.sentSeq
	if err := c.handle(incoming{link: linkTCP, err: io.ErrClosedPipe}, now); err != nil || c.sentSeq != seq {
		t.Fatal("duplicate TCP error restarted replay", err)
	}
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(now); err != nil || c.tx[len(c.tx)-1].sentTCP || !c.Stats().BulkTCPDisabled {
		t.Fatal("hard TCP close allowed future bulk back onto TCP", err)
	}
	now = start.Add(c.config.SessionTimeout)
	c.lastUDP = now
	if err := c.pump(now); err == nil {
		t.Fatal("closed TCP bypassed final delivery deadline")
	}
}

func TestHybridTakeoverPreservesMixedPendingAndBypassesRescueRange(t *testing.T) {
	c := idleConn(t, Hybrid)
	now := time.Now()
	m := message{kind: msgData, epoch: 1, seq: 2, payload: []byte("second")}
	if err := c.receive(m, linkTCP, now); err != nil {
		t.Fatal(err)
	}
	cost := c.rxBytes
	if _, err := c.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	c.rescueBulkTCP(c.txSeq)
	c.lastUDP = now.Add(-c.config.FailoverTimeout)
	if err := c.pump(now); err != nil || c.epoch != 2 {
		t.Fatal("actual UDP loss could not use surviving TCP", err)
	}
	if !c.tx[0].sentTCP {
		t.Fatal("epoch2 did not override the old KCP rescue route")
	}
	m.epoch = 2
	if err := c.receive(m, linkTCP, now); err != nil || c.rxBytes != cost {
		t.Fatal("epoch2 duplicate charged pending twice", err)
	}
	if err := c.receive(message{kind: msgData, epoch: 2, seq: 1, payload: []byte("first")}, linkTCP, now); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("firstsecond"))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "firstsecond" {
		t.Fatalf("takeover reordered stream: %q %v", got, err)
	}
	if err := c.receive(message{kind: msgData, epoch: 1, seq: 3, payload: []byte("old")}, linkUDP, now); err != nil || c.rxBytes != 0 {
		t.Fatal("old epoch mutated recovered stream", err)
	}
}

func TestHybridBulkPacingSurvivesKCPReplay(t *testing.T) {
	c := idleConn(t, Hybrid)
	_, _ = c.Write(make([]byte, 5*chunkSize))
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	observed := &pacingContext{Context: ctx, entered: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- c.PaceWrites(observed) }()
	select {
	case <-observed.entered:
	case <-ctx.Done():
		t.Fatal("pacer did not wait")
	}
	c.rescueBulkTCP(c.txSeq)
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		t.Fatalf("replay released pacing without ACK: %v", err)
	default:
	}
	if err := c.acknowledge(1, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("four-chunk frontier did not release pacer")
	}
}
