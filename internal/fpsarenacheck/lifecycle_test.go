package fpsarenacheck

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	rep "github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

func TestRunDirectAndLimitedSameSamples(t *testing.T) {
	var direct Report
	for _, limit := range []int{0, 256} {
		r, err := Run(t.Context(), 2, 2, "hotspot", rep.TieredDelta, limit)
		if err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
		if r.SeatOneLimitKiBps != limit || r.SamplesPerSeat != 60 || r.ActualAppBytes == 0 || r.NonSelfHotOpportunities == 0 || r.HotFresh != r.HotOpportunities {
			t.Fatalf("limit %d: incomplete measurements: %+v", limit, r)
		}
		if limit == 0 {
			direct = r
		} else if r.WorldSHA256 != direct.WorldSHA256 || r.ActualAppBytes != direct.ActualAppBytes || r.TierFreshSamples != direct.TierFreshSamples {
			t.Fatalf("proxy changed replay, bytes or decoded samples: direct=%+v limited=%+v", direct, r)
		}
	}
}

func TestRunCancelDuringLimitedRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, 2, 120, "hotspot", rep.TieredDelta, 1)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || ctx.Err() == nil {
			t.Fatalf("expected interrupted benchmark, got %v (ctx=%v)", err, ctx.Err())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancellation did not join the live benchmark")
	}
}

type panicReaderConn struct{ net.Conn }

func (panicReaderConn) Read([]byte) (int, error) { panic("injected upstream read") }

func TestPanickingIOCompletes(t *testing.T) {
	pool := worker.NewPool(worker.PoolConfig{Name: "test.panic", WorkerNum: 1, QueueCap: 1}, benchJob.run)
	pool.Start()
	defer pool.Stop()
	res := make(chan seatResult, 1)
	if err := pool.TryGo(seatReader(2, res, func(*seatResult) { panic("injected seat read") }), benchJob.run); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-res:
		if r.seat != 2 || r.err == nil || !strings.Contains(r.err.Error(), "injected seat read") {
			t.Fatalf("lost seat panic: %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("panicked reader stranded the results collector")
	}

	// Without the uplink's deferred Close the downstream stays in server.Read until its deadline.
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	server.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := pool.TryGo(uplink(server, panicReaderConn{peer}), benchJob.run); err != nil {
		t.Fatal(err)
	}
	if _, err := server.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("upstream panic did not wake downstream: %v", err)
	}
}

func startTestLink(t *testing.T, target string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	p := worker.NewPool(worker.PoolConfig{Name: "test.link", WorkerNum: 1, QueueCap: 1}, benchJob.run)
	p.Start()
	stop := func() {
		cancel()
		wait, end := context.WithTimeout(context.Background(), 3*time.Second)
		defer end()
		if err := p.StopWithContext(wait); err != nil {
			t.Fatalf("proxy did not join: %v", err)
		}
	}
	t.Cleanup(stop)
	addr, err := limitedDownlink(ctx, p, target, 1)
	if err != nil {
		t.Fatal(err)
	}
	return addr, stop
}

func TestLimitedDownlinkStopBeforeAccept(t *testing.T) {
	addr, stop := startTestLink(t, "127.0.0.1:1")
	stop()
	if c, err := net.DialTimeout("tcp4", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("stopped proxy listener still accepts connections")
	}
}

func TestLimitedDownlinkPacesOnlyDownstream(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr, stop := startTestLink(t, ln.Addr().String())
	client, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(4 * time.Second)
	ln.SetDeadline(deadline)
	server, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client.SetDeadline(deadline)
	server.SetDeadline(deadline)

	transfer := func(w, r net.Conn, data []byte) {
		t.Helper()
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(data))
		if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("incomplete proxy transfer: err=%v", err)
		}
	}
	// A symmetric limiter would need 16 seconds to transfer this upstream; the deadline is four.
	transfer(client, server, bytes.Repeat([]byte("u"), 16*1024))
	start := time.Now()
	transfer(server, client, bytes.Repeat([]byte("d"), 256))
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Fatalf("256 bytes passed 1 KiB/s downlink in %s", elapsed)
	}

	// Keep both peers open until Stop returns: the proxy itself must interrupt both blocked copies.
	stop()
	for _, c := range []net.Conn{client, server} {
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("proxy peer not closed after join: %v", err)
		}
	}
}
