package dualconn

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	kcp "github.com/tjbdwanghaibo/roost-core/infra/network/dualconn/internal/kcp"
)

type discardPackets struct{ net.PacketConn }

func (discardPackets) WriteTo(p []byte, _ net.Addr) (int, error) { return len(p), nil }

func idleConn(t *testing.T, mode Mode) *Conn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second}, mode, bytes.Repeat([]byte{8}, 32), false, a, discardPackets{}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestHybridACKStallSwitchesDespiteUDPPackets(t *testing.T) {
	c := idleConn(t, Hybrid)
	if _, err := c.Write([]byte("pending")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.lastUDP, c.lastTCP = now, now
	c.lastAck = now.Add(-c.config.SessionTimeout)
	if err := c.pump(now); err != nil {
		t.Fatalf("ACK stall closed session before TCP replay: %v", err)
	}
	if c.Stats().Active != TCP || c.Stats().Switches != 1 {
		t.Fatalf("ACK stall did not switch: %+v", c.Stats())
	}
	if c.lastAck.Before(now) {
		t.Fatal("takeover retained expired ACK timer")
	}
	if err := c.pump(now.Add(c.config.FailoverTimeout)); err != nil {
		t.Fatalf("TCP replay got no fresh ACK grace: %v", err)
	}
}

func TestFirstWriteStartsFreshACKDeadline(t *testing.T) {
	c := idleConn(t, TCP)
	c.lastAck = time.Now().Add(-2 * c.config.SessionTimeout)
	if _, err := c.Write([]byte("first after idle")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.lastTCP = now
	if err := c.pump(now); err != nil {
		t.Fatalf("idle time consumed new write's ACK deadline: %v", err)
	}
}

func TestTakeoverStartsFreshTCPReceiveDeadline(t *testing.T) {
	c := idleConn(t, Hybrid)
	now := time.Now()
	c.lastTCP = now.Add(-2 * c.config.SessionTimeout)
	c.lastUDP = now.Add(-c.config.FailoverTimeout)
	if err := c.pump(now); err != nil {
		t.Fatalf("standby idle time consumed takeover grace: %v", err)
	}
	if c.epoch != 2 || !c.lastTCP.Equal(now) {
		t.Fatal("takeover did not start TCP receive grace")
	}
	if err := c.pump(now.Add(c.config.SessionTimeout)); err == nil {
		t.Fatal("actual TCP silence never timed out")
	}
}

func TestWriteMessageAtomicAdmissionAndChunking(t *testing.T) {
	c := idleConn(t, TCP)
	head := []byte{1, 2, 3, 4}
	body := bytes.Repeat([]byte{5}, chunkSize)
	n, err := c.WriteMessage(nil, head, nil, body, nil)
	if err != nil || n != int64(len(head)+len(body)) {
		t.Fatalf("write: %d, %v", n, err)
	}
	if len(c.tx) != 2 || len(c.tx[0].data) != chunkSize || len(c.tx[1].data) != 4 {
		t.Fatal("parts consumed separate chunks")
	}
	want := append(bytes.Clone(head), body...)
	got := append(bytes.Clone(c.tx[0].data), c.tx[1].data...)
	if !bytes.Equal(got, want) {
		t.Fatal("parts changed byte order")
	}
	head[0], body[0] = 9, 9
	if c.tx[0].data[0] != 1 || c.tx[0].data[4] != 5 {
		t.Fatal("write retained caller buffers")
	}
	before := c.txBytes
	if n, err = c.WriteMessage(head, bytes.Repeat([]byte{1}, c.config.MaxBufferedBytes)); n != 0 || !errors.Is(err, ErrCapacity) {
		t.Fatalf("oversized frame admitted: %d, %v", n, err)
	}
	if c.txBytes != before || c.txSeq != 2 {
		t.Fatal("failed admission left a partial frame")
	}
}

type pacingContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *pacingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestPaceWritesOnlyWaitsForCapturedFrontier(t *testing.T) {
	c := idleConn(t, TCP)
	if _, err := c.Write(bytes.Repeat([]byte{1}, 6*chunkSize)); err != nil {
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
		t.Fatal("pacer never waited")
	}
	if _, err := c.Write(bytes.Repeat([]byte{2}, 6*chunkSize)); err != nil {
		t.Fatal(err)
	}
	// 模拟该前沿已有两块交付；之后的并发写不能延长这次 pacing。
	c.highestSent = c.txSeq
	if err := c.acknowledge(2, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("pacer chased later writes")
	}
	if c.txBytes != 10*(chunkSize+messageHeader) {
		t.Fatal("pacer changed stream or byte accounting")
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if err := c.PaceWrites(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel ignored: %v", err)
	}
	_ = c.Close()
	if err := c.PaceWrites(context.Background()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("close ignored: %v", err)
	}
}

func TestPaceWritesBlockedCancellationAndClose(t *testing.T) {
	for _, closeConn := range []bool{false, true} {
		t.Run(fmt.Sprint(closeConn), func(t *testing.T) {
			c := idleConn(t, TCP)
			if _, err := c.Write(bytes.Repeat([]byte{1}, 5*chunkSize)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observed := &pacingContext{Context: ctx, entered: make(chan struct{})}
			result := make(chan error, 1)
			go func() { result <- c.PaceWrites(observed) }()
			select {
			case <-observed.entered:
			case <-time.After(time.Second):
				t.Fatal("pacer never blocked")
			}
			want := context.Canceled
			if closeConn {
				want = net.ErrClosed
				_ = c.Close()
			} else {
				cancel()
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			case <-time.After(time.Second):
				t.Fatal("blocked pacer did not wake")
			}
		})
	}
}

func TestDirectUDPControlAuthenticationAndCarrier(t *testing.T) {
	master := bytes.Repeat([]byte{8}, 32)
	for _, tc := range []struct {
		name              string
		link, flags, kind byte
		epoch             uint32
	}{
		{"data", linkUDP, udpControl, msgData, 1}, {"switch", linkUDP, udpControl, msgSwitch, 2},
		{"close_epoch2", linkUDP, udpControl, msgClose, 2}, {"wrong_epoch", linkUDP, udpControl, msgAck, 2},
		{"tcp_flag", linkTCP, udpControl, msgAck, 1}, {"unknown_flag", linkUDP, 3, msgAck, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := idleConn(t, Hybrid)
			peer := newProtector(master, true)
			m := message{kind: tc.kind, epoch: tc.epoch}
			if tc.kind == msgData {
				m.seq = 1
				m.payload = []byte{1}
			}
			packet := peer.sealRecord(tc.link, tc.flags, encodeMessage(m))
			if err := c.handle(incoming{link: tc.link, packet: packet, peer: c.udpPeer}, time.Now()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("accepted invalid direct carrier: %v", err)
			}
		})
	}
	c := idleConn(t, Hybrid)
	peer := newProtector(master, true)
	packet := peer.sealRecord(linkUDP, udpControl, encodeMessage(message{kind: msgPing, epoch: 1}))
	tampered := bytes.Clone(packet)
	tampered[5] = 0
	if err := c.handle(incoming{link: linkUDP, packet: tampered, peer: c.udpPeer}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if c.protect.replay[1].high != 0 {
		t.Fatal("tampered control advanced replay window")
	}
	if err := c.handle(incoming{link: linkUDP, packet: packet, peer: c.udpPeer}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if c.protect.replay[1].high != 1 {
		t.Fatal("authenticated control did not enter shared replay window")
	}
	if _, ok := c.protect.open(linkUDP, packet); ok {
		t.Fatal("duplicate control passed anti-replay")
	}
	// 关闭通知可以走不可靠 UDP 控制包：对端已确认全部数据后才发送，丢了按期限发现断开。
	closed := peer.sealRecord(linkUDP, udpControl, encodeMessage(message{kind: msgClose, epoch: 1}))
	if err := c.handle(incoming{link: linkUDP, packet: closed, peer: c.udpPeer}, time.Now()); !errors.Is(err, io.EOF) {
		t.Fatalf("UDP close control: %v, want io.EOF", err)
	}
}

type partialTCP struct{ net.Conn }

func (partialTCP) Read(p []byte) (int, error)  { return copy(p, "abc"), io.ErrUnexpectedEOF }
func (partialTCP) Write(p []byte) (int, error) { return min(len(p), 2), io.ErrClosedPipe }

func TestTransportStatsCountActualProgress(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, Diagnostics: true}, TCP, bytes.Repeat([]byte{8}, 32), false, partialTCP{a}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.tcp.Read(make([]byte, 8))
	_, _ = c.tcp.Write(make([]byte, 8))
	s := c.Stats()
	if s.TCPBytesRead != 3 || s.TCPBytesWritten != 2 || s.TCPLastReadUnixNS == 0 || s.TCPLastWriteUnixNS == 0 {
		t.Fatalf("partial socket progress lost: %+v", s)
	}
	packet := make([]byte, 2*kcp.IKCP_OVERHEAD)
	packet[4], packet[kcp.IKCP_OVERHEAD+4] = kcp.IKCP_CMD_PUSH, kcp.IKCP_CMD_PUSH
	binary.LittleEndian.PutUint32(packet[kcp.IKCP_OVERHEAD+12:], 1)
	c.countKCPSegments(packet)
	c.countKCPSegments(packet[:kcp.IKCP_OVERHEAD])
	s = c.Stats()
	if s.KCPSentSegments != 3 || s.KCPRetransmits != 1 {
		t.Fatalf("segment output/retransmit accounting: %+v", s)
	}
}

func TestCloseWakeRechecksStoredError(t *testing.T) {
	c := idleConn(t, TCP)
	c.closeWith(errors.New("dualconn: delivery acknowledgement timeout"))
	// 排除 changed 分支，确定性复现 done 把真实错误覆盖成 net.ErrClosed。
	// done 和 changed 都只负责唤醒，由调用方重新加锁读取首次关闭原因。
	if err := waitChange(context.Background(), make(chan struct{}), c.done, time.Time{}); err != nil {
		t.Fatalf("close wake fabricated a replacement error: %v", err)
	}
}

func TestCloseCausePreservedForStreamOperations(t *testing.T) {
	causes := []error{errors.New("dualconn: delivery acknowledgement timeout"), io.EOF, net.ErrClosed,
		&net.OpError{Op: "read", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1234}, Err: os.ErrDeadlineExceeded}}
	for _, cause := range causes {
		t.Run(cause.Error(), func(t *testing.T) {
			c := idleConn(t, TCP)
			// 让新的 Write 与 PaceWrites 都必须等待现有缓存释放。
			if c.Stats().CloseCause != "" {
				t.Fatal("open connection has a close cause")
			}
			payload := bytes.Repeat([]byte{1}, 5*chunkSize)
			c.config.MaxBufferedBytes = len(payload) + 5*messageHeader
			if _, err := c.Write(payload); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 3)
			go func() { _, err := c.Read(make([]byte, 1)); results <- err }()
			go func() { _, err := c.Write([]byte{2}); results <- err }()
			ctx := &pacingContext{Context: context.Background(), entered: make(chan struct{})}
			go func() { results <- c.PaceWrites(ctx) }()
			select {
			case <-ctx.entered:
			case <-time.After(time.Second):
				t.Fatal("pacer never blocked")
			}
			c.closeWith(cause)
			_ = c.Close() // 主动清理不能覆盖已经发生的关闭原因。
			for range 3 {
				select {
				case err := <-results:
					if err != cause {
						t.Fatalf("got %v, want original %v", err, cause)
					}
				case <-time.After(time.Second):
					t.Fatal("waiter did not wake")
				}
			}
			_, err := c.Read(make([]byte, 1))
			if err != cause {
				t.Fatalf("subsequent read changed cause: %v", err)
			}
			want := cause.Error()
			if op, ok := cause.(*net.OpError); ok {
				want = op.Err.Error()
			}
			if got := c.Stats().CloseCause; got != want {
				t.Fatalf("stats close cause=%q want=%q", got, want)
			}
		})
	}
}

func TestRejectsWrongLinkDataAndSwitch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  byte
		epoch uint32
		link  byte
	}{
		{"udp_switch", msgSwitch, 1, linkUDP},
		{"tcp_switch_without_epoch", msgSwitch, 1, linkTCP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := idleConn(t, Hybrid)
			m := message{kind: tc.kind, epoch: tc.epoch}
			if tc.kind == msgData {
				m.seq = 1
				m.payload = []byte("wrong link")
			}
			if err := c.receive(m, tc.link, time.Now()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("accepted invalid carrier: %v", err)
			}
		})
	}
}

func TestACKBoundsDuplicatesAndTakeover(t *testing.T) {
	c := idleConn(t, Hybrid)
	if _, err := c.Write(bytes.Repeat([]byte{3}, chunkSize+1)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := c.acknowledge(1, now); !errors.Is(err, ErrProtocol) {
		t.Fatalf("ACK accepted bytes not handed to either link: %v", err)
	}
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if err := c.acknowledge(1, now); err != nil {
		t.Fatal(err)
	}
	if err := c.acknowledge(1, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !c.lastAck.Equal(now) {
		t.Fatal("duplicate ACK extended delivery timeout")
	}
	if err := c.switchTCP(now); err != nil {
		t.Fatal(err)
	}
	if err := c.acknowledge(2, now); err != nil {
		t.Fatalf("takeover rejected ACK for bytes sent on UDP: %v", err)
	}
	if c.Stats().UnacknowledgedBytes != 0 {
		t.Fatal("ACK did not release all send bytes")
	}
}

func TestTakeoverDuplicateAndOldPacketsPreserveReceiveBudget(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.config.MaxBufferedBytes = chunkSize + messageHeader
	payload := bytes.Repeat([]byte{7}, chunkSize)
	now := time.Now()
	first := message{kind: msgData, epoch: 1, seq: 1, payload: payload}
	if err := c.receive(first, linkUDP, now); err != nil {
		t.Fatal(err)
	}
	if err := c.receive(first, linkUDP, now); err != nil {
		t.Fatalf("UDP duplicate consumed receive capacity: %v", err)
	}
	if err := c.switchTCP(now); err != nil {
		t.Fatal(err)
	}
	first.epoch = 2
	if err := c.receive(first, linkTCP, now); err != nil {
		t.Fatalf("TCP replay consumed receive capacity twice: %v", err)
	}
	old := message{kind: msgData, epoch: 1, seq: 99, ack: ^uint64(0), payload: payload}
	if err := c.receive(old, linkUDP, now); err != nil {
		t.Fatalf("old epoch changed current session: %v", err)
	}
	if c.Stats().BufferedReceiveBytes != chunkSize+messageHeader {
		t.Fatalf("duplicate budget accounting: %+v", c.Stats())
	}
	next := message{kind: msgData, epoch: 2, seq: 2, payload: payload}
	if err := c.receive(next, linkTCP, now); !errors.Is(err, ErrCapacity) {
		t.Fatalf("slow receiver did not fail at hard capacity: %v", err)
	}
	got := make([]byte, chunkSize)
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read first payload: %v", err)
	}
	if err := c.receive(next, linkTCP, now); err != nil {
		t.Fatalf("reading failed to release receive budget: %v", err)
	}
}

func TestTCPRecordReserveDoesNotStarveACK(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	payload := []byte("full budget")
	shared := &budget{limit: int64(tcpRecordReserve + len(payload) + messageHeader)}
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second}, TCP, bytes.Repeat([]byte{8}, 32), false, a, nil, nil, shared)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if shared.used.Load() != tcpRecordReserve {
		t.Fatal("TCP records were not reserved before admission")
	}
	if _, err = c.Write(payload); err != nil {
		t.Fatal(err)
	}
	if shared.used.Load() != shared.limit {
		t.Fatal("test did not fill cache budget")
	}
	if err = c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !c.sendTCP(message{kind: msgAck, epoch: 1}) {
		t.Fatal("full payload budget starved control traffic")
	}
	if err = c.acknowledge(1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if shared.used.Load() != tcpRecordReserve {
		t.Fatal("ACK did not release payload budget")
	}
	_ = c.Close()
	_ = c.Close()
	if shared.used.Load() != 0 {
		t.Fatal("Close leaked or released budget twice")
	}
	tooSmall := &budget{limit: tcpRecordReserve - 1}
	if _, err = newConn(c.config, TCP, bytes.Repeat([]byte{8}, 32), false, a, nil, nil, tooSmall); !errors.Is(err, ErrCapacity) || tooSmall.used.Load() != 0 {
		t.Fatalf("unreservable session admitted: %v, used=%d", err, tooSmall.used.Load())
	}
}

func TestStartCloseOrders(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprint(before), func(t *testing.T) {
			c := idleConn(t, Hybrid)
			if before {
				_ = c.Close()
				c.start()
			} else {
				var start sync.WaitGroup
				start.Add(2)
				go func() { defer start.Done(); c.start() }()
				go func() { defer start.Done(); _ = c.Close() }()
				start.Wait()
			}
			c.start()
			select {
			case <-c.stopped:
			case <-time.After(time.Second):
				t.Fatal("Close/start left transport workers alive")
			}
		})
	}
}

func TestConfigRejectsUnusableCapacityAndAddress(t *testing.T) {
	private, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"127.0.0.1", "localhost:bad", ":-1", ":65536", "[::1]"} {
		if err := (Config{Addr: addr, PrivateKey: private}).Validate(); err == nil {
			t.Fatalf("accepted address %q", addr)
		}
	}
	if err := (Config{PrivateKey: private, MaxBufferedBytes: chunkSize}).Validate(); !errors.Is(err, ErrCapacity) {
		t.Fatalf("accepted buffer smaller than a complete chunk: %v", err)
	}
}

func faultPair(t *testing.T, mode Mode) (*Conn, *Conn, *blackholeProxy) {
	t.Helper()
	l, key := testListenerConfig(t, Config{FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 700 * time.Millisecond})
	proxy := newBlackholeProxy(t, l.Addr().String())
	accepted := acceptConn(t, l)
	client, err := Dial(context.Background(), DialOptions{Address: proxy.tcp.Addr().String(), ServerPublicKey: key, Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	var server *Conn
	select {
	case server = <-accepted:
	case <-time.After(time.Second):
		t.Fatal("accept timeout")
	}
	t.Cleanup(func() { _ = server.Close() })
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	_ = server.SetDeadline(time.Now().Add(2 * time.Second))
	// 用一次应用交付确认两端已经交换 UDP 地址，而不是只观察发出的包。
	if _, err = client.Write([]byte("ready")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err = io.ReadFull(server, got); err != nil || string(got) != "ready" {
		t.Fatalf("warmup: %v", err)
	}
	if client.Stats().Active != UDP || server.Stats().Active != UDP {
		t.Fatal("warmup did not establish UDP")
	}
	return client, server, proxy
}

func TestHybridOneWayUDPBlackhole(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			client, server, proxy := faultPair(t, Hybrid)
			if direction == "up" {
				proxy.dropUp.Store(true)
			} else {
				proxy.dropDown.Store(true)
			}
			up, down := bytes.Repeat([]byte("up"), 4096), bytes.Repeat([]byte("down"), 2048)
			if _, err := client.Write(up); err != nil {
				t.Fatal(err)
			}
			if _, err := server.Write(down); err != nil {
				t.Fatal(err)
			}
			gotUp, gotDown := make([]byte, len(up)), make([]byte, len(down))
			read := make(chan error, 1)
			go func() { _, err := io.ReadFull(server, gotUp); read <- err }()
			if _, err := io.ReadFull(client, gotDown); err != nil {
				t.Fatal(err)
			}
			if err := <-read; err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(up, gotUp) || !bytes.Equal(down, gotDown) {
				t.Fatal("one-way failure lost, reordered or duplicated bytes")
			}
			for _, c := range []*Conn{client, server} {
				if s := c.Stats(); s.Active != TCP || s.Switches != 1 {
					t.Fatalf("takeover state: %+v", s)
				}
				select {
				case <-c.done:
					t.Fatal("logical session closed during failover")
				default:
				}
			}
		})
	}
}

func TestHybridStandbyTCPFailureKeepsHealthyUDP(t *testing.T) {
	client, server, _ := faultPair(t, Hybrid)
	_ = client.tcp.Close()
	// 持续双向应用交付跨过两次 failover 周期，验证 standby EOF 不关闭逻辑连接。
	end := time.Now().Add(2 * client.config.FailoverTimeout)
	for time.Now().Before(end) {
		if _, err := client.Write([]byte("a")); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err := io.ReadFull(server, b[:]); err != nil || b[0] != 'a' {
			t.Fatalf("UDP after TCP EOF: %v", err)
		}
		if _, err := server.Write([]byte("b")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(client, b[:]); err != nil || b[0] != 'b' {
			client.mu.Lock()
			clientErr := client.closeErr
			client.mu.Unlock()
			server.mu.Lock()
			serverErr := server.closeErr
			server.mu.Unlock()
			<-client.stopped
			t.Fatalf("UDP reply after TCP EOF: %v (client=%v server=%v lastUDP=%v lastACK=%v sent=%d ack=%d received=%d)", err, clientErr, serverErr, time.Since(client.lastUDP), time.Since(client.lastAck), client.highestSent, client.txAck, client.recvSeq)
		}
	}
	if client.Stats().Active != UDP || server.Stats().Active != UDP {
		t.Fatal("standby EOF switched healthy UDP")
	}
}

func TestLinkLossEndsSessionWithinDeadline(t *testing.T) {
	for _, mode := range []Mode{UDP, Hybrid} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			client, server, proxy := faultPair(t, mode)
			proxy.drop.Store(true)
			if mode == Hybrid {
				// 模拟整条网络不可达。只关闭旧 TCP 时，启用迁移的 Hybrid 可拨新 TCP 续传。
				_ = proxy.tcp.Close()
				_ = client.tcp.Close()
			}
			for _, c := range []*Conn{client, server} {
				select {
				case <-c.done:
				case <-time.After(2 * time.Second):
					t.Fatal("lost links did not close logical session")
				}
				select {
				case <-c.stopped:
				case <-time.After(time.Second):
					t.Fatal("closed session retained workers")
				}
			}
		})
	}
}

func TestListenerCloseStopsSessionsAndPendingHandshake(t *testing.T) {
	l, key := testListener(t)
	accepted := acceptConn(t, l)
	client, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: Hybrid})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	pending, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	closed := make(chan struct{})
	go func() { _ = l.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Listener.Close blocked on incomplete handshake")
	}
	select {
	case <-server.stopped:
	default:
		t.Fatal("Listener.Close returned before session workers stopped")
	}
	l.mu.Lock()
	sessions, handshakes := len(l.sessions), len(l.pending)
	l.mu.Unlock()
	if sessions != 0 || handshakes != 0 || l.budget.used.Load() != 0 {
		t.Fatalf("Close leaked resources: sessions=%d handshakes=%d bytes=%d", sessions, handshakes, l.budget.used.Load())
	}
}

func TestHandshakeNegotiatesSessionTimeout(t *testing.T) {
	l, key := testListenerConfig(t, Config{FailoverTimeout: 12 * time.Second, SessionTimeout: 20*time.Second + time.Millisecond})
	for _, upper := range []time.Duration{0, 15 * time.Second, 30 * time.Second} {
		c, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: TCP, SessionTimeout: upper})
		if err != nil {
			t.Fatal(err)
		}
		want := 20100 * time.Millisecond
		if upper != 0 {
			want = min(want, upper)
		}
		if c.config.SessionTimeout != want {
			t.Errorf("negotiated %v, want %v", c.config.SessionTimeout, want)
		}
		_ = c.Close()
	}
	if _, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: TCP, SessionTimeout: 10 * time.Second}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("accepted session upper bound below failover: %v", err)
	}
}

func TestHybridWaitsForUDPAddressBeforeKCPSequence(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.udpPeer = nil
	if _, err := c.Write([]byte("not sent yet")); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	if c.sentSeq != 0 || c.kcp.WaitSnd() != 0 {
		t.Fatal("KCP consumed sequence before it had a UDP destination")
	}
	if c.send(message{kind: msgPing, epoch: 1}) {
		t.Fatal("queued undeliverable initial probe")
	}
}

func modeName(mode Mode) string {
	return map[Mode]string{TCP: "tcp", UDP: "udp", Hybrid: "hybrid"}[mode]
}

// 接收端读得慢时，发送端必须被对端的接收窗口挡住，而不是把对端缓存写满后让整个 Session 因容量关闭。
// Hybrid 里大消息走 TCP、小消息走 UDP：已确认但尚未读走（包括还没拼完整的消息前缀）的块同样占用窗口。
func TestSlowReaderBackPressuresWriterInsteadOfClosing(t *testing.T) {
	const capacity = 96 << 10
	for _, mode := range []Mode{TCP, UDP, Hybrid} {
		t.Run(modeName(mode), func(t *testing.T) {
			l, key := testListenerConfig(t, Config{MaxBufferedBytes: capacity, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second})
			accepted := acceptConn(t, l)
			client, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode, MaxBufferedBytes: capacity})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server := <-accepted
			defer server.Close()
			big := bytes.Repeat([]byte{7}, 40<<10)
			small := bytes.Repeat([]byte{9}, 900)
			var sent bytes.Buffer
			blocked := false
			for i := 0; i < 12 && !blocked; i++ {
				payload := small
				if i%3 == 0 {
					payload = big
				}
				_ = client.SetWriteDeadline(time.Now().Add(400 * time.Millisecond))
				if _, err := client.Write(payload); err != nil {
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("write %d: %v", i, err)
					}
					blocked = true
					break
				}
				sent.Write(payload)
			}
			if !blocked {
				t.Fatal("writer was never back-pressured by an unread peer window")
			}
			time.Sleep(200 * time.Millisecond)
			if cause := server.Stats().CloseCause; cause != "" {
				t.Fatalf("receiver closed instead of back-pressuring: %s", cause)
			}
			if held := server.Stats().BufferedReceiveBytes; held > capacity {
				t.Fatalf("receiver holds %d bytes, window is %d", held, capacity)
			}
			// 读走后窗口重新打开，被挡住的写可以继续。
			done := make(chan error, 1)
			go func() {
				_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_, err := client.Write(big)
				done <- err
			}()
			sent.Write(big)
			_ = server.SetReadDeadline(time.Now().Add(3 * time.Second))
			got := make([]byte, sent.Len())
			if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(got, sent.Bytes()) {
				t.Fatalf("read after back-pressure: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("write after the window reopened: %v", err)
			}
		})
	}
}

// 两条 lane 的序号独立，但发送容量共用：另一 lane 读走的窗口也必须能被主动探测回收。
func TestConsumedBulkWindowUnblocksRealtime(t *testing.T) {
	const capacity = 256 << 10
	for _, mode := range []Mode{TCP, UDP, Hybrid} {
		t.Run(modeName(mode), func(t *testing.T) {
			l, key := testListenerConfig(t, Config{MaxBufferedBytes: capacity, SessionTimeout: 3 * time.Second})
			accepted := acceptConn(t, l)
			client, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode, MaxBufferedBytes: capacity})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server := <-accepted
			bulk := bytes.Repeat([]byte{1}, 32<<10)
			if _, err := server.WriteBulkMessage(bulk); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := server.FlushBulkWrites(ctx); err != nil {
				t.Fatal(err)
			}
			// 先等对端确认，再读走；读走量不足窗口的 1/4，不触发主动通告。
			if _, err := io.ReadFull(client, make([]byte, len(bulk))); err != nil {
				t.Fatal(err)
			}
			// 下一条消息属于另一 lane，合法大小也能放进 bulk 的容量下限。
			// 共享容量被旧 bulk held 挡住时，必须探测 bulk，而不是只探测 realtime。
			live := bytes.Repeat([]byte{2}, 239<<10)
			_ = server.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err := server.WriteMessage(live); err != nil {
				t.Fatalf("consumed bulk still blocks realtime: %v; sender=%+v receiver=%+v", err, server.Stats(), client.Stats())
			}
			_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
			got := make([]byte, len(live))
			if _, err := io.ReadFull(client, got); err != nil || !bytes.Equal(got, live) {
				t.Fatalf("realtime delivery after window update: %v", err)
			}
		})
	}
}

// 对端写完后立即 Close：已经写入的数据仍要交付，读完后得到 EOF，而不是等会话超时或丢掉已确认的数据。
func TestPeerCloseDeliversWrittenDataThenEOF(t *testing.T) {
	for _, mode := range []Mode{TCP, UDP, Hybrid} {
		t.Run(modeName(mode), func(t *testing.T) {
			l, key := testListenerConfig(t, Config{FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second})
			accepted := acceptConn(t, l)
			client, err := Dial(context.Background(), DialOptions{Address: l.Addr().String(), ServerPublicKey: key, Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server := <-accepted
			msg := []byte("kicked: logged in elsewhere")
			if _, err := server.Write(msg); err != nil {
				t.Fatal(err)
			}
			_ = server.Close()
			// 让对端先收到关闭再读：已确认的数据不能随关闭一起丢掉。
			time.Sleep(300 * time.Millisecond)
			_ = client.SetReadDeadline(time.Now().Add(time.Second))
			got := make([]byte, 64)
			n, err := client.Read(got)
			if err != nil || !bytes.Equal(got[:n], msg) {
				t.Fatalf("written message lost on peer close: n=%d err=%v", n, err)
			}
			start := time.Now()
			if _, err = client.Read(got); !errors.Is(err, io.EOF) {
				t.Fatalf("after the last message: %v, want io.EOF", err)
			}
			if wait := time.Since(start); wait > 500*time.Millisecond {
				t.Fatalf("peer close noticed after %v", wait)
			}
		})
	}
}

type flakyPackets struct {
	net.PacketConn
	fails int
}

func (p *flakyPackets) LocalAddr() net.Addr { return &net.UDPAddr{Port: 3} }
func (p *flakyPackets) WriteTo(b []byte, _ net.Addr) (int, error) {
	if p.fails > 0 {
		p.fails--
		return 0, syscall.ENOBUFS
	}
	return len(b), nil
}

// 一次 ENOBUFS 之类的瞬时写错误只是丢包：KCP 会重传，链路是否失效仍由期限判断，不能立刻结束 UDP Session。
func TestTransientUDPWriteErrorIsPacketLoss(t *testing.T) {
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second}, UDP, bytes.Repeat([]byte{8}, 32), false, nil, &flakyPackets{fails: 1}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err = c.Write([]byte("first packet hits ENOBUFS")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = c.pump(now); err != nil {
		t.Fatal(err)
	}
	if err = c.pump(now.Add(10 * time.Millisecond)); err != nil {
		t.Fatalf("one transient UDP write error ended the session: %v", err)
	}
}

// 已绑定 UDP 地址后，别处转发来的同一个包不能先推进防重放窗口，使真实来源的包被当成重放丢掉。
func TestForeignUDPAddressDoesNotConsumeReplayWindow(t *testing.T) {
	c := idleConn(t, Hybrid)
	peer := newProtector(bytes.Repeat([]byte{8}, 32), true)
	packet := peer.sealRecord(linkUDP, udpControl, encodeMessage(message{kind: msgPing, epoch: 1}))
	before := c.lastUDP
	foreign := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 9), Port: 9}
	if err := c.handle(incoming{link: linkUDP, packet: bytes.Clone(packet), peer: foreign}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.handle(incoming{link: linkUDP, packet: packet, peer: c.udpPeer}, time.Now().Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if !c.lastUDP.After(before) {
		t.Fatal("the bound peer's packet was rejected after a foreign copy used its counter")
	}
}

// Hybrid 初始阶段 TCP 断开后改由 UDP 继续：这条 TCP 的记录预留要归还共享驻留预算。
func TestHybridTCPLossReturnsRecordReserve(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	shared := &budget{limit: 64 << 20}
	c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second}, Hybrid, bytes.Repeat([]byte{8}, 32), false, a, discardPackets{}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, shared)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if shared.used.Load() != tcpRecordReserve {
		t.Fatalf("reserve %d", shared.used.Load())
	}
	if err = c.handle(incoming{link: linkTCP, err: io.EOF}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if used := shared.used.Load(); used != 0 {
		t.Fatalf("closed standby TCP still holds %d resident bytes", used)
	}
}

// TCP 软停滞补发只针对曾提交给 TCP 的块；已经在 KCP 里的块由 KCP 自己重传，不能再排进一份。
func TestHybridTCPRescueDoesNotRequeueKCPChunks(t *testing.T) {
	c := idleConn(t, Hybrid)
	if _, err := c.Write([]byte("small realtime message on KCP")); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	if c.sentSeq != 1 || c.kcp.WaitSnd() != 1 {
		t.Fatalf("setup: sent=%d kcp=%d", c.sentSeq, c.kcp.WaitSnd())
	}
	c.rescueBulkTCP(c.txSeq)
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	if waiting := c.kcp.WaitSnd(); waiting != 1 {
		t.Fatalf("rescue queued the KCP chunk again: %d segments waiting", waiting)
	}
}
