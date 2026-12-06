package dualconn

import (
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// 原路由全失且同一 Gate 的新 TCP 无法到达，恢复窗口须有上限。
func TestQUICRecoveryExpiresWithoutNewLink(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	proxy := newBlackholeProxy(t, l.Addr().String())
	c, _ := dialQUICPair(t, l, trust, DialOptions{Address: proxy.tcp.Addr().String(), Mode: Hybrid, SessionTimeout: 1200 * time.Millisecond})
	proxy.drop.Store(true)
	_ = proxy.tcp.Close()
	proxy.mu.Lock()
	old := slices.Clone(proxy.connections)
	proxy.mu.Unlock()
	for _, tcp := range old {
		_ = tcp.Close()
	}
	if _, err := c.Write([]byte("queued during outage")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var b [1]byte
	if _, err := c.Read(b[:]); err == nil || !strings.Contains(err.Error(), "recovery timed out") {
		t.Fatalf("unexpected close %v", err)
	}
	select {
	case <-c.stopped:
	case <-time.After(time.Second):
		t.Fatal("recovery goroutines still running")
	}
	if err := c.MigrateQUIC(t.Context(), nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed session migrated: %v", err)
	}
}

func TestQUICACKWaitsForPiggybackWithBoundedDelay(t *testing.T) {
	c := &Conn{secureStreams: true, mode: Hybrid, epoch: 1, config: Config{}.normalized()}
	now := time.Now()
	lane := orderedLane{recvSeq: 1}
	if c.ackReady(&lane, now) || c.ackReady(&lane, now.Add(19*time.Millisecond)) || !c.ackReady(&lane, now.Add(20*time.Millisecond)) {
		t.Fatal("single chunk must allow piggyback until ACK timer expires")
	}
	lane.recvSeq = 4
	if !c.ackReady(&lane, now) {
		t.Fatal("four chunks must acknowledge immediately")
	}
	lane.recvSeq = 1
	c.epoch = 2
	if !c.ackReady(&lane, now) {
		t.Fatal("TCP takeover must replay current cumulative ACK immediately")
	}
}
