package dualconn

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testListener(t *testing.T) (*Listener, string) {
	return testListenerConfig(t, Config{FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second})
}
func testListenerConfig(t *testing.T, config Config) (*Listener, string) {
	t.Helper()
	private, public, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	config.Addr, config.PrivateKey = "127.0.0.1:0", private
	l, err := Listen(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, public
}
func acceptConn(t *testing.T, l *Listener) <-chan *Conn {
	t.Helper()
	ch := make(chan *Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			ch <- c.(*Conn)
		}
	}()
	return ch
}
func TestModesRoundTrip(t *testing.T) {
	for _, mode := range []Mode{TCP, UDP, Hybrid} {
		t.Run(map[Mode]string{TCP: "tcp", UDP: "udp", Hybrid: "hybrid"}[mode], func(t *testing.T) {
			// 大首包要经过 KCP 初始拥塞窗口；正常路径使用正式默认切换期限。
			l, key := testListenerConfig(t, Config{SessionTimeout: 3 * time.Second})
			accepted := acceptConn(t, l)
			client, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode, SessionTimeout: 3 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server := <-accepted
			defer server.Close()
			_ = client.SetDeadline(time.Now().Add(2 * time.Second))
			_ = server.SetDeadline(time.Now().Add(2 * time.Second))
			body := bytes.Repeat([]byte("room-joint-state"), 8192)
			errors := make(chan error, 1)
			go func() {
				got := make([]byte, len(body))
				_, err := io.ReadFull(server, got)
				if err == nil && !bytes.Equal(got, body) {
					err = ErrProtocol
				}
				if err == nil {
					_, err = server.Write(got)
				}
				errors <- err
			}()
			if _, err = client.Write(body); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(body))
			if _, err = io.ReadFull(client, got); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, body) {
				t.Fatal("payload mismatch")
			}
			if err = <-errors; err != nil {
				t.Fatal(err)
			}
			want := mode
			if mode == Hybrid {
				want = UDP
			}
			if client.Stats().Active != want {
				t.Fatalf("unexpected active link: %+v", client.Stats())
			}
		})
	}
}

type blackholeProxy struct {
	tcp              net.Listener
	udp              net.PacketConn
	target           *net.UDPAddr
	drop             atomic.Bool
	dropUp           atomic.Bool
	dropDown         atomic.Bool
	dropRoamReady    atomic.Bool
	delayRoamReady   atomic.Int64 // 纳秒，仅延迟下一条经过代理的 RM01 Ready。
	droppedRoamReady atomic.Int64
	closed           bool
	wait             sync.WaitGroup
	mu               sync.Mutex
	client           net.Addr
	connections      []net.Conn
	packets          atomic.Int64
}

func newBlackholeProxy(t *testing.T, target string) *blackholeProxy {
	t.Helper()
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	addr, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		t.Fatal(err)
	}
	p := &blackholeProxy{tcp: tcp, udp: udp, target: addr}
	t.Cleanup(func() {
		p.mu.Lock()
		p.closed = true
		connections := append([]net.Conn(nil), p.connections...)
		p.mu.Unlock()
		_ = tcp.Close()
		_ = udp.Close()
		for _, c := range connections {
			_ = c.Close()
		}
		p.wait.Wait()
	})
	p.wait.Add(2)
	go func() {
		defer p.wait.Done()
		for {
			a, err := tcp.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", target)
			if err != nil {
				_ = a.Close()
				return
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				_ = a.Close()
				_ = b.Close()
				return
			}
			p.connections = append(p.connections, a, b)
			p.wait.Add(2)
			p.mu.Unlock()
			go func() { defer p.wait.Done(); defer a.Close(); defer b.Close(); _, _ = io.Copy(a, b) }()
			go func() { defer p.wait.Done(); defer a.Close(); defer b.Close(); _, _ = io.Copy(b, a) }()
		}
	}()
	go func() {
		defer p.wait.Done()
		buf := make([]byte, 2048)
		for {
			n, from, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			p.packets.Add(1)
			up := from.String() != target
			if !up && n == helloSize && string(buf[:4]) == roamMagic && buf[4] == roamReady {
				if p.dropRoamReady.Load() {
					p.droppedRoamReady.Add(1)
					continue
				}
				if delay := p.delayRoamReady.Swap(0); delay > 0 {
					time.Sleep(time.Duration(delay))
				}
			}
			if p.drop.Load() || (up && p.dropUp.Load()) || (!up && p.dropDown.Load()) {
				continue
			}
			p.mu.Lock()
			to := p.client
			if from.String() != target {
				p.client = from
				to = p.target
			}
			p.mu.Unlock()
			if to != nil {
				_, _ = udp.WriteTo(buf[:n], to)
			}
		}
	}()
	return p
}
func TestHybridContinuesOnTCPWithPendingData(t *testing.T) {
	l, key := testListener(t)
	proxy := newBlackholeProxy(t, l.Addr().String())
	accepted := acceptConn(t, l)
	client, err := Dial(context.Background(), DialOptions{Address: proxy.tcp.Addr().String(), ServerPublicKey: key, Mode: Hybrid, SessionTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	_ = server.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = client.Write([]byte("before")); err != nil {
		t.Fatal(err)
	}
	before := make([]byte, 6)
	if _, err = io.ReadFull(server, before); err != nil {
		t.Fatal(err)
	}
	if proxy.packets.Load() == 0 || client.Stats().Active != UDP {
		t.Fatal("did not use UDP")
	}
	proxy.drop.Store(true)
	// 先分别写小消息，确保黑洞吞掉 UDP 连续前沿；后续大写入虽可经 TCP
	// 提前到达，也不能越过这个缺口交给 Read。读完整流必须经历真实 epoch2 接管。
	upHead, downHead := []byte("udp-gap-up"), []byte("udp-gap-down")
	if _, err = client.Write(upHead); err != nil {
		t.Fatal(err)
	}
	if _, err = server.Write(downHead); err != nil {
		t.Fatal(err)
	}
	upBody := bytes.Repeat([]byte("up"), 65536)
	downBody := bytes.Repeat([]byte("down"), 32768)
	up, down := append(bytes.Clone(upHead), upBody...), append(bytes.Clone(downHead), downBody...)
	if _, err = client.Write(upBody); err != nil {
		t.Fatal(err)
	}
	if _, err = server.Write(downBody); err != nil {
		t.Fatal(err)
	}
	gotUp, gotDown := make([]byte, len(up)), make([]byte, len(down))
	errors := make(chan error, 1)
	go func() { _, err := io.ReadFull(server, gotUp); errors <- err }()
	if _, err = io.ReadFull(client, gotDown); err != nil {
		t.Fatal(err)
	}
	if err = <-errors; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(up, gotUp) || !bytes.Equal(down, gotDown) {
		t.Fatal("lost, duplicated, or reordered bytes")
	}
	for _, c := range []*Conn{client, server} {
		s := c.Stats()
		if s.Active != TCP || s.Switches != 1 {
			t.Fatalf("bad takeover state %+v", s)
		}
		select {
		case <-c.done:
			t.Fatal("logical session was closed")
		default:
		}
	}
	if _, err = client.Write([]byte("after")); err != nil {
		t.Fatal(err)
	}
	after := make([]byte, 5)
	if _, err = io.ReadFull(server, after); err != nil {
		t.Fatal(err)
	}
	if string(after) != "after" {
		t.Fatal("session did not continue")
	}
}
func TestWrongServerKeyRejected(t *testing.T) {
	l, _ := testListener(t)
	_, wrong, _ := GenerateKey()
	_, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: wrong, Mode: TCP, HandshakeTimeout: time.Second})
	if err == nil {
		t.Fatal("wrong server identity accepted")
	}
}
func TestAEADAndReplayWindow(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a, b := newProtector(key, false), newProtector(key, true)
	one := a.seal(linkUDP, []byte("one"))
	two := a.seal(linkUDP, []byte("two"))
	two[len(two)-1] ^= 1
	if _, ok := b.open(linkUDP, two); ok {
		t.Fatal("forgery accepted")
	}
	two[len(two)-1] ^= 1
	if p, ok := b.open(linkUDP, two); !ok || string(p) != "two" {
		t.Fatal("valid packet rejected")
	}
	if _, ok := b.open(linkUDP, one); !ok {
		t.Fatal("reordering rejected")
	}
	if _, ok := b.open(linkUDP, one); ok {
		t.Fatal("replay accepted")
	}
}

// 任何人都能发的 128 字节 UDP 垃圾包不能耗尽握手配额，让正常的 TCP / Hybrid 握手被拒。
func TestJunkUDPDoesNotStarveHandshakes(t *testing.T) {
	l, key := testListener(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	junk, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer junk.Close()
	target, _ := net.ResolveUDPAddr("udp", l.Addr().String())
	var stop atomic.Bool
	defer stop.Store(true)
	go func() {
		b := make([]byte, helloSize)
		for !stop.Load() {
			_, _ = junk.WriteTo(b, target)
		}
	}()
	time.Sleep(200 * time.Millisecond)
	for _, mode := range []Mode{TCP, Hybrid} {
		for i := 0; i < 5; i++ {
			c, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode, HandshakeTimeout: 500 * time.Millisecond})
			if err != nil {
				t.Fatalf("mode %d handshake %d rejected under a junk UDP flood: %v", mode, i, err)
			}
			_ = c.Close()
		}
	}
}

// UDP 握手在共享读循环里，过了 Accept 队列的容量检查之后才入队；TCP 握手在自己的协程里入队、不经这项检查，
// 可能在这个窗口里占掉最后一格。此时 UDP 握手若阻塞等队列，所有已建立会话的 UDP 都停住。
func TestFullAcceptQueueDoesNotStallUDPSessions(t *testing.T) {
	l, key := testListenerConfig(t, Config{MaxSessions: 300, MaxSessionsPerIP: 300, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second})
	dial := func(mode Mode) *Conn {
		t.Helper()
		c, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode, HandshakeTimeout: 2 * time.Second, SessionTimeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	client := dial(UDP)
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	server := accepted.(*Conn)
	defer server.Close()
	// 不 Accept，把队列填到只剩一格。拨号拿到握手回复就返回，服务端写完回复才入队，
	// 所以每拨一次都等队列长度到位再拨下一次；按当时的长度决定要不要再拨，会多拨一次把最后一格也占掉。
	for want := 1; want < cap(l.accepts); want++ {
		dial(UDP)
		for deadline := time.Now().Add(2 * time.Second); len(l.accepts) < want && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		if got := len(l.accepts); got != want {
			t.Fatalf("filling the accept queue: %d queued after %d handshakes", got, want)
		}
	}
	// 下一次 UDP 握手已过容量检查、还没入队时，一次 TCP 握手占掉最后一格。
	var armed atomic.Bool
	armed.Store(true)
	tcpErr := make(chan error, 1)
	handOffChecked := make(chan int, 1)
	l.mu.Lock()
	l.testBeforeHandOff = func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		go func() {
			c, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: TCP, HandshakeTimeout: 2 * time.Second})
			if err == nil {
				t.Cleanup(func() { _ = c.Close() })
			}
			tcpErr <- err
		}()
		for deadline := time.Now().Add(2 * time.Second); len(l.accepts) < cap(l.accepts) && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		handOffChecked <- len(l.accepts)
	}
	l.mu.Unlock()
	dial(UDP)
	if err := <-tcpErr; err != nil {
		t.Fatal(err)
	}
	// 两次拨号都是拿到握手回复就返回，服务端写完回复才启动连接并入队，钩子也还在读循环里等。
	// 所以要等钩子看完队列再断言，不能在拨号返回时直接读队列长度。
	select {
	case queued := <-handOffChecked:
		if queued != cap(l.accepts) {
			t.Fatalf("the TCP handshake did not take the last slot: %d of %d", queued, cap(l.accepts))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the UDP handshake never reached the Accept queue hand-off")
	}
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	_ = server.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Write([]byte("still-alive")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("still-alive"))
	if _, err := io.ReadFull(server, got); err != nil {
		t.Fatalf("an established UDP session stalled after the Accept queue filled: %v", err)
	}
}
