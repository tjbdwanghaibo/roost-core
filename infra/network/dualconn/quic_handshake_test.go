package dualconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func quicHandshakeFixture(t *testing.T) (*quicListener, *tls.Config) {
	t.Helper()
	// 使用标准库的测试 CA，客户端仍走完整的证书链与主机名校验。
	fixture := httptest.NewTLSServer(nil)
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	cfg := &tls.Config{Certificates: fixture.TLS.Certificates}
	fixture.Close()
	ln, err := ListenQUIC(Config{Addr: "127.0.0.1:0", MaxSessions: 1, MaxSessionsPerIP: 1}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.(*quicListener), &tls.Config{RootCAs: roots}
}

func dialQUICPair(t *testing.T, l *quicListener, trust *tls.Config, opts DialOptions) (*Conn, *Conn) {
	t.Helper()
	client, err := DialQUIC(t.Context(), opts, trust)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.closeWith(net.ErrClosed) })
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return client, server.(*Conn)
}

func sendQUICPayload(t *testing.T, from, to *Conn, msg string) {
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

func TestQUICHandshakeModes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode, active Mode
	}{
		{"tcp", TCP, TCP}, {"quic", UDP, UDP}, {"hybrid", Hybrid, UDP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, trust := quicHandshakeFixture(t)
			c, s := dialQUICPair(t, l, trust, DialOptions{Address: l.Addr().String(), Mode: tc.mode})
			if a, b := c.Stats(), s.Stats(); a.Active != tc.active || b.Active != tc.active {
				t.Fatalf("client=%+v server=%+v", a, b)
			}
			sendQUICPayload(t, c, s, "client-first")
			sendQUICPayload(t, s, c, "gate-reply")
		})
	}
}

func TestQUICHandshakeUDPBlocked(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	proxy := newBlackholeProxy(t, l.Addr().String())
	proxy.drop.Store(true)
	c, s := dialQUICPair(t, l, trust, DialOptions{Address: proxy.tcp.Addr().String(), Mode: Hybrid, HandshakeTimeout: 800 * time.Millisecond})
	if a, b := c.Stats(), s.Stats(); a.Active != TCP || b.Active != TCP {
		t.Fatalf("client=%+v server=%+v", a, b)
	}
	sendQUICPayload(t, c, s, "same-session")
}

func TestQUICHandshakeRejectsUntrustedPeer(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	for _, mode := range []Mode{UDP, Hybrid} {
		cert := trust.Clone()
		cert.ServerName = "invalid.example"
		if c, err := DialQUIC(t.Context(), DialOptions{Address: l.Addr().String(), Mode: mode}, cert); err == nil {
			c.Close()
			t.Fatal("accepted invalid hostname")
		}
	}
	bad := trust.Clone()
	bad.InsecureSkipVerify = true
	if _, err := DialQUIC(t.Context(), DialOptions{Address: l.Addr().String(), Mode: UDP}, bad); err == nil {
		t.Fatal("accepted unchecked TLS")
	}
	if _, err := ListenQUIC(Config{Addr: "127.0.0.1:0"}, nil); err == nil {
		t.Fatal("listener accepted missing certificate")
	}
}

// Hybrid 中 TCP 和 QUIC 各自认证；TCP 通过后，第二条链路校验失败也必须中止。
func TestQUICHandshakeHybridRejectsSecondPeer(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	var checks atomic.Int32
	trust.VerifyConnection = func(tls.ConnectionState) error {
		if checks.Add(1) == 2 {
			// 证书回调超时与 UDP 网络超时的降级语义不同。
			return context.DeadlineExceeded
		}
		return nil
	}
	c, err := DialQUIC(t.Context(), DialOptions{Address: l.Addr().String(), Mode: Hybrid}, trust)
	if err == nil || checks.Load() != 2 {
		if c != nil {
			c.Close()
		}
		t.Fatalf("unexpected hybrid result %v after %d TLS checks", err, checks.Load())
	}
	if len(l.accepts) != 0 {
		t.Fatal("Gate exposed a partially authenticated Session")
	}
}

func TestQUICResumeAtSessionCapacity(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	opts := DialOptions{Address: l.Addr().String(), Mode: Hybrid}
	c, s := dialQUICPair(t, l, trust, opts)
	sendQUICPayload(t, c, s, "before-transfer")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	transfer := func() {
		t.Helper()
		c.mu.Lock()
		generation := c.tcpGeneration
		c.mu.Unlock()
		if err := c.waitForNewTCP(ctx, generation); err != nil {
			t.Fatal(err)
		}
	}
	transfer()
	transfer()
	if a, b := c.Stats(), s.Stats(); a.Active != TCP || b.Active != TCP {
		t.Fatalf("client=%+v server=%+v", a, b)
	}
	sendQUICPayload(t, c, s, "after-first-and-second-transfer")
	sendQUICPayload(t, s, c, "reply")
	l.mu.Lock()
	unique := l.sessions.total == 1 && len(l.live) == 1 && len(l.accepts) == 0 && l.sessions.hosts["127.0.0.1"] == 1
	l.mu.Unlock()
	if !unique {
		t.Fatal("transport handover consumed another logical session or IP slot")
	}

	s.closeWith(net.ErrClosed)
	c.closeWith(net.ErrClosed)
	l.mu.Lock()
	released := l.sessions.total == 0 && len(l.sessions.hosts) == 0 && len(l.resumable) == 0 && len(l.live) == 0
	l.mu.Unlock()
	if !released {
		t.Fatal("closed Session retained a listener slot or a resume credential")
	}
	c2, s2 := dialQUICPair(t, l, trust, DialOptions{Address: opts.Address, Mode: TCP})
	sendQUICPayload(t, c2, s2, "slot-reused")
}
