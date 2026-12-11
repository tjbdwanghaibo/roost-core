package fpsroom

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// net.Pipe 没有内核写缓冲：可精确让 writer 卡在真实 Write，亦可只替换一侧故障方法。
type ioTestListener struct {
	offers chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *ioTestListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.offers:
		if c == nil {
			panic("test accept failure")
		}
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *ioTestListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *ioTestListener) Addr() net.Addr { return &net.TCPAddr{} }

const ioTestWait = 2 * time.Second

type ioTestRoom struct {
	*Server
	ln     *ioTestListener
	cancel context.CancelFunc
	done   chan struct{}
	err    error // read only after done
}

func startIORoom(t *testing.T, s *Server) *ioTestRoom {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &ioTestRoom{Server: s, ln: &ioTestListener{offers: make(chan net.Conn), closed: make(chan struct{})}, cancel: cancel, done: make(chan struct{})}
	go func() { defer close(r.done); r.err = s.Serve(ctx, r.ln) }()
	t.Cleanup(func() { cancel(); r.wait(t) })
	return r
}
func (r *ioTestRoom) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		if len(r.active) != 0 {
			t.Fatalf("Serve returned with %d registered peers", len(r.active))
		}
		return r.err
	case <-time.After(ioTestWait):
		t.Fatal("Serve did not join accept, sessions and writers")
	}
	return nil
}
func (r *ioTestRoom) offer(t *testing.T, c net.Conn) {
	t.Helper()
	select {
	case r.ln.offers <- c:
	case <-time.After(ioTestWait):
		t.Fatal("accept stalled")
	}
}
func (r *ioTestRoom) socket(t *testing.T, wrap func(net.Conn) net.Conn) net.Conn {
	t.Helper()
	c, s := net.Pipe()
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(ioTestWait)); err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		s = wrap(s)
	}
	r.offer(t, s)
	return c
}
func joinPipe(t *testing.T, c net.Conn, token string) {
	t.Helper()
	b := frame(hello, len(token))
	copy(b[5:], token)
	if err := writeAll(c, b); err != nil {
		t.Fatal(err)
	}
	if p, err := readFrame(c, welcome, 20); err != nil || len(p) != 20 {
		t.Fatalf("welcome: %x / %v", p, err)
	}
}
func expectPipeEOF(t *testing.T, c net.Conn) {
	t.Helper()
	var b [1]byte
	if n, err := c.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("wanted closed socket, got %x / %v", b[:n], err)
	}
}
func ioRoomConfig(t *testing.T, cfg Config) *ioTestRoom {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return startIORoom(t, s)
}

type testFaultConn struct {
	net.Conn
	readPanic bool
	update    func()
}

func (c *testFaultConn) Read(b []byte) (int, error) {
	// readPeer 的单字节探测只在 welcome 写出且 writer 准入后运行。
	if c.readPanic && len(b) == 1 {
		panic("test read failure")
	}
	return c.Conn.Read(b)
}
func (c *testFaultConn) Write(b []byte) (int, error) {
	if len(b) >= 5 && b[4] == updateMsg && c.update != nil {
		c.update()
	}
	return c.Conn.Write(b)
}

func TestRoomIOSocketPanicReleasesPeerAndWriter(t *testing.T) {
	for _, side := range []string{"read", "write"} {
		t.Run(side, func(t *testing.T) {
			cfg := config()
			cfg.Tokens = map[string]uint64{"one": 1}
			start := make(chan struct{})
			if side == "read" {
				cfg.Start = start // 只测试读端故障，不穿插正常帧。
			}
			r := ioRoomConfig(t, cfg)
			// 重复超过整个 lane 的容量；只清身份、不交还准入名额也会失败。
			for range len(cfg.Tokens) + 9 {
				c := r.socket(t, func(c net.Conn) net.Conn {
					f := &testFaultConn{Conn: c, readPanic: side == "read"}
					if side == "write" {
						f.update = func() { panic("test write failure") }
					}
					return f
				})
				joinPipe(t, c, "one")
				expectPipeEOF(t, c)
				await(t, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.active[1] == nil })
			}
			again := r.socket(t, nil)
			joinPipe(t, again, "one")
			close(start)
			if _, err := readFrame(again, updateMsg, maxUpdate); err != nil {
				t.Fatalf("replacement writer: %v", err)
			}
			r.cancel()
			if err := r.wait(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRoomIOSaturatedAdmissionAndShutdown(t *testing.T) {
	cfg := config()
	start := make(chan struct{})
	cfg.Start = start
	cfg.Telemetry = &Telemetry{}
	r := ioRoomConfig(t, cfg)
	var stalled []net.Conn
	for range 8 {
		stalled = append(stalled, r.socket(t, nil))
	} // 保持握手不完成。
	var peers []net.Conn
	writing := make(chan struct{})
	var once sync.Once
	for _, tok := range []string{"one", "two", "three"} {
		c := r.socket(t, func(c net.Conn) net.Conn {
			return &testFaultConn{Conn: c, update: func() { once.Do(func() { close(writing) }) }}
		})
		joinPipe(t, c, tok)
		peers = append(peers, c)
	}
	expectPipeEOF(t, r.socket(t, nil))
	if v := r.TransportTotals(); v.Admitted != 3 || v.Refused != 1 {
		t.Fatalf("admission at hard limit: %+v", v)
	}
	close(start)
	select {
	case <-writing:
	case <-time.After(ioTestWait):
		t.Fatal("all session slots occupied; writer could not run")
	}
	// 一位从不读，另外两位仍独立收到更新。
	for _, c := range peers[1:] {
		if _, err := readFrame(c, updateMsg, maxUpdate); err != nil {
			t.Fatal(err)
		}
	}
	r.cancel()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range append(stalled, peers...) {
		expectPipeEOF(t, c)
	}
	if v := r.TransportTotals(); v.Ended != 3 || v.Connected != 0 {
		t.Fatal(v)
	}
}

type ioTestSlowClose struct {
	net.Conn
	entered, release chan struct{}
}

func (c *ioTestSlowClose) Close() error {
	_ = c.Conn.Close() // I/O 已解除阻塞，但 Close 回调尚未退出。
	close(c.entered)
	<-c.release
	panic("test close failure")
}

func TestRoomIOJoinsCloseCallback(t *testing.T) {
	cfg := config()
	cfg.Start = make(chan struct{})
	r := ioRoomConfig(t, cfg)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c := r.socket(t, func(c net.Conn) net.Conn { return &ioTestSlowClose{c, entered, release} })
	joinPipe(t, c, "one")
	r.cancel()
	select {
	case <-entered:
	case <-time.After(ioTestWait):
		t.Fatal("cancel did not interrupt peer I/O")
	}
	await(t, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.active) == 0 })
	select {
	case <-r.done:
		t.Fatal("Serve returned while socket Close was still running")
	default:
	}
	unblock()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
}

func TestRoomIOAuthorityAndListenerFailStop(t *testing.T) {
	for _, where := range []string{"before", "after", "accept"} {
		t.Run(where, func(t *testing.T) {
			cfg := config()
			start := make(chan struct{})
			cfg.Start = start
			last := uint64(0)
			cfg.BeforeStep = func(tick uint64, _ *fpsarena.World) {
				if where == "before" && tick == 2 {
					panic("test before failure")
				}
			}
			cfg.OnSnapshot = func(s fpsarena.Snapshot) {
				if where == "after" && s.Tick == 2 {
					panic("test after failure")
				}
				last = s.Tick
			}
			r := ioRoomConfig(t, cfg)
			var peers []net.Conn
			for _, tok := range []string{"one", "two"} {
				c := r.socket(t, nil)
				joinPipe(t, c, tok)
				peers = append(peers, c)
			}
			if where == "accept" {
				r.offer(t, nil)
			} else {
				close(start)
			}
			if err := r.wait(t); err == nil || !strings.Contains(err.Error(), "test "+where+" failure") {
				t.Fatalf("lost failure: %v", err)
			}
			want := map[string]uint64{"before": 1, "after": 2, "accept": 0}[where]
			if got := r.world.Snapshot().Tick; got != want || last != min(want, 1) {
				t.Fatalf("unexpected continuation: world=%d last completed hook=%d", got, last)
			}
			for _, c := range peers {
				expectPipeEOF(t, c)
			} // 客户端没有收到失败 tick 的帧。
		})
	}
}
