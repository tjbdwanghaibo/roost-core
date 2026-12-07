package dualconn

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func sendPayload(t *testing.T, from, to *Conn, msg string) {
	t.Helper()
	_ = from.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = to.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := from.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(to, got); err != nil || string(got) != msg {
		t.Fatalf("read %q, want %q: %v", got, msg, err)
	}
}

func TestKCPRoamLostUDPReadyUsesHigherTCPGeneration(t *testing.T) {
	c, s, proxy := faultPair(t, Hybrid)
	proxy.dropRoamReady.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.NotifyNetworkChanged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if proxy.droppedRoamReady.Load() == 0 {
		t.Fatal("fixture did not drop a committed UDP Ready")
	}
	for _, d := range []*Conn{c, s} {
		if st := d.Stats(); st.PathGeneration != 2 || st.Active != TCP {
			t.Fatalf("uncertain UDP commit did not converge: %+v", st)
		}
	}
	sendPayload(t, c, s, "after-uncertain-ready")
	sendPayload(t, s, c, "same-session")
}

func TestKCPAutomaticRoamHonorsChallengeFromSlowerNewPath(t *testing.T) {
	c, s, proxy := faultPair(t, Hybrid)
	proxy.delayRoamReady.Store(int64(75 * time.Millisecond))
	if err := c.attemptKCPMove(t.Context(), nil, "link_loss", 35*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Active != UDP || st.PathGeneration != 1 || proxy.delayRoamReady.Load() != 0 {
		t.Fatalf("new route answered the first probe but TCP took over: %+v", st)
	}
	sendPayload(t, c, s, "new-route")
}

func TestKCPRoamRepairsInitiallyRefusedStandby(t *testing.T) {
	c, s, proxy := faultPair(t, Hybrid)
	address := proxy.tcp.Addr().String()
	if err := proxy.tcp.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := c.NotifyNetworkChanged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.PathGeneration != 1 || st.Active != UDP || !st.BulkTCPDisabled {
		t.Fatalf("expected UDP-only primary: %+v", st)
	}
	sendPayload(t, c, s, "udp-while-tcp-unavailable")

	// 同一地址稍后才恢复监听。客户端应主动补回这个代次的备用 TCP。
	available, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer available.Close()
	_ = available.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	in, err := available.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := net.Dial("tcp", proxy.target.String())
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	go func() { _, _ = io.Copy(in, out) }()
	go func() { _, _ = io.Copy(out, in) }()
	for {
		c.mu.Lock()
		attached, changed := c.standbyAttached, c.changed
		c.mu.Unlock()
		if attached {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-changed:
		}
	}
	if st := c.Stats(); st.PathGeneration != 1 || st.Active != UDP || st.BulkTCPDisabled {
		t.Fatalf("standby repair changed primary: %+v", st)
	}
	sendPayload(t, s, c, "udp-after-repair")
}

func TestKCPRoamConcurrentNotificationsShareGeneration(t *testing.T) {
	c, _, proxy := faultPair(t, Hybrid)
	proxy.dropRoamReady.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- c.NotifyNetworkChanged(ctx, nil) }()
	// 第一个 UDP confirm 已在 Gate 提交，但还没有在客户端安装，两个通知都从代次零开始。
	for proxy.droppedRoamReady.Load() == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	go func() { results <- c.NotifyNetworkChanged(ctx, nil) }()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Stats().PathGeneration; got != 2 {
		t.Fatalf("overlapping notifications advanced to %d", got)
	}
}

func TestKCPRoamCloseCancelsStandbyRepair(t *testing.T) {
	c, _, proxy := faultPair(t, Hybrid)
	address := proxy.tcp.Addr().String()
	_ = proxy.tcp.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := c.NotifyNetworkChanged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	available, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer available.Close()
	_ = available.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	hanging, err := available.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer hanging.Close()
	_ = hanging.SetReadDeadline(time.Now().Add(time.Second))
	var open roamPacket
	if _, err = io.ReadFull(hanging, open[:]); err != nil || open[4] != roamOpen {
		t.Fatalf("no standby attempt: %v", err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.stopped:
	case <-time.After(time.Second):
		t.Fatal("closed Session retained standby dial workers")
	}
	if _, err = hanging.Read(open[:]); err != io.EOF {
		t.Fatalf("standby socket outlived Session: %v", err)
	}
}
