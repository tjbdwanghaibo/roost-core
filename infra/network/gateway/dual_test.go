package gateway

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

type dualProxy struct {
	tcp               net.Listener
	udp               net.PacketConn
	drop              atomic.Bool
	refuseNextTCP     atomic.Bool
	dropOriginalTCP   atomic.Bool
	dropOriginalUDP   atomic.Bool
	slowNewUDP        atomic.Bool
	dropOneSmall      atomic.Bool
	droppedSmallBytes atomic.Int32
	sameSmallRecord   atomic.Bool
	delayKCPPackets   atomic.Bool
	ackStall          atomic.Pointer[kcpACKStall]
	migrations        atomic.Int32
	allowedMigrations atomic.Int32
	mu                sync.Mutex
	conns             []net.Conn
	closed            bool
}

// Keep authentic UDP controls flowing while withholding one application request.
// The Native client should only choose a TCP standby that still answers.
type kcpACKStall struct {
	silentStandby bool
	started       time.Time // owned by routeUDP
}

func (s *kcpACKStall) drop(p *dualProxy, record []byte) bool {
	if len(record) < 6 || string(record[:4]) != "RD05" || record[5] != 0 {
		return false
	}
	if s.started.IsZero() {
		// Ordinal 3 is a small request. Skip transport-only KCP ACKs.
		if len(record) < 120 || len(record) > 256 {
			return false
		}
		s.started = time.Now()
		p.dropOriginalTCP.Store(s.silentStandby)
	}
	return time.Since(s.started) < time.Second
}

// Preserve both original TCP sockets and discard their bytes, as a route blackhole would.
type faultableTCPWriter struct {
	target net.Conn
	drop   *atomic.Bool
}

func (w faultableTCPWriter) Write(p []byte) (int, error) {
	if w.drop.Load() {
		return len(p), nil
	}
	return w.target.Write(p)
}

func gateDualProxy(t *testing.T, target string) *dualProxy {
	t.Helper()
	return gateTransportProxy(t, target, false)
}

func gateTransportProxy(t *testing.T, target string, migrate bool) *dualProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dest, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		t.Fatal(err)
	}
	p := &dualProxy{tcp: listener, udp: socket}
	t.Cleanup(func() {
		_ = listener.Close()
		_ = socket.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed = true
		for _, c := range p.conns {
			_ = c.Close()
		}
	})
	go func() {
		first := true
		for {
			a, err := listener.Accept()
			if err != nil {
				return
			}
			if p.refuseNextTCP.Swap(false) {
				a.Close()
				continue
			}
			b, err := net.Dial("tcp", target)
			if err != nil {
				_ = a.Close()
				return
			}
			p.mu.Lock()
			if p.closed {
				_ = a.Close()
				_ = b.Close()
				p.mu.Unlock()
				return
			}
			p.conns = append(p.conns, a, b)
			p.mu.Unlock()
			if first && migrate {
				go func() { _, _ = io.Copy(faultableTCPWriter{a, &p.dropOriginalTCP}, b) }()
				go func() { _, _ = io.Copy(faultableTCPWriter{b, &p.dropOriginalTCP}, a) }()
			} else {
				go func() { _, _ = io.Copy(a, b) }()
				go func() { _, _ = io.Copy(b, a) }()
			}
			first = false
		}
	}()
	if migrate {
		go p.routeUDP(dest)
	} else {
		go p.forwardUDP(dest)
	}
	return p
}

// KCP 夹具仅注入整条 UDP 链路的故障，重连后将返回流量交给新的客户端。
func (p *dualProxy) forwardUDP(dest *net.UDPAddr) {
	buf := make([]byte, 2048)
	var client net.Addr
	for {
		n, from, err := p.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		if p.drop.Load() {
			continue
		}
		to := client
		if from.String() != dest.String() {
			client = from
			to = dest
		}
		if to != nil {
			_, _ = p.udp.WriteTo(buf[:n], to)
		}
	}
}

// 故障只选第 5 号业务请求大小的实时 KCP 记录。即使多个无载荷 ACK 拼成同等量级，
// 明文也只是一串 24 字节段头；不必解密或修改线协议就能排除这类假阳性。
func singleLossCandidate(record []byte) bool {
	const prefix = 6 + 16 // RD05、UDP、实时通道、session ID；随后是变长计数和带 16 字节标签的密文。
	const tag, kcpHeader = 16, 24
	if len(record) < prefix+1+tag+kcpHeader+headerSize+dualPayloadSize(5) || len(record) > 256 || string(record[:6]) != "RD05\x02\x00" {
		return false
	}
	_, count := binary.Uvarint(record[prefix : len(record)-tag])
	kcpBytes := len(record) - prefix - count - tag
	return count > 0 && kcpBytes >= kcpHeader+headerSize+dualPayloadSize(5) && kcpBytes%kcpHeader != 0
}

func TestSingleLossCandidate(t *testing.T) {
	const kcpHeader = 24
	for _, tc := range []struct {
		name     string
		lane     byte
		kcpBytes int
		want     bool
	}{
		{"realtime request", 0, kcpHeader + 4 + headerSize + dualPayloadSize(5), true},
		{"ACKs only", 0, kcpHeader * 8, false},
		{"control", 1, kcpHeader + 4 + headerSize + dualPayloadSize(5), false},
		{"bulk", 2, kcpHeader + 4 + headerSize + dualPayloadSize(5), false},
	} {
		record := make([]byte, 6+16)
		copy(record, "RD05\x02")
		record[5] = tc.lane
		record = binary.AppendUvarint(record, 170)
		record = append(record, make([]byte, tc.kcpBytes+16)...)
		if got := singleLossCandidate(record); got != tc.want {
			t.Errorf("%s: selected=%t", tc.name, got)
		}
	}
}

// 每个客户端路径有独立的服务端源端口。出现第二条路径后丢弃原路径的双向流量，
// 这样 QUIC 的挑战和业务恢复经过真正的新地址，而不是由代理替它转回原路径。
func (p *dualProxy) routeUDP(dest *net.UDPAddr) {
	var active, original string
	var withheld []byte
	var upstream *net.UDPConn
	buf := make([]byte, 2048)
	for {
		n, clientAddr, err := p.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		// 在任何故障丢包之前观察再次发送的原密文。原生 KCP 重传会重新封装为另一条记录。
		if withheld != nil && bytes.Equal(buf[:n], withheld) {
			p.sameSmallRecord.Store(true)
		}
		if p.drop.Load() {
			continue
		}
		from := clientAddr.String()
		if stall := p.ackStall.Load(); stall != nil && stall.drop(p, buf[:n]) {
			continue
		}
		if p.dropOneSmall.Load() && singleLossCandidate(buf[:n]) {
			withheld = append([]byte(nil), buf[:n]...)
			p.dropOneSmall.Store(false)
			p.droppedSmallBytes.Store(int32(n))
			continue
		}
		if original == "" {
			original = from
		}
		if from == original && p.dropOriginalUDP.Load() {
			continue
		}
		if from != active {
			if active != "" && p.migrations.Load() >= p.allowedMigrations.Load() {
				continue
			}
			next, err := net.DialUDP("udp", nil, dest)
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				next.Close()
				return
			}
			p.conns = append(p.conns, next)
			p.mu.Unlock()
			if upstream != nil {
				upstream.Close()
				p.migrations.Add(1)
			}
			upstream, active = next, from
			go p.returnUDP(next, clientAddr, from == original)
		}
		_, _ = upstream.Write(buf[:n])
	}
}

func (p *dualProxy) returnUDP(upstream *net.UDPConn, client net.Addr, original bool) {
	buf := make([]byte, 2048)
	readyDelayed := false
	for {
		n, err := upstream.Read(buf)
		if err != nil {
			return
		}
		if p.delayKCPPackets.Load() && n >= 24 && string(buf[:4]) == "RD05" && buf[5] == 0 {
			// 给真实 KCP 送入非零 RTT 样本，区分普通 KCP 重传和原密文的预先补发。
			time.Sleep(20 * time.Millisecond)
		}
		if !readyDelayed && !original && p.slowNewUDP.Load() && n == 128 && string(buf[:4]) == "RM01" && buf[4] == 4 {
			// 新 UDP 的 Challenge 马上返回，但 Ready 晚于旧路径 200–250ms 的估算。
			readyDelayed = true
			time.Sleep(350 * time.Millisecond)
		}
		if !p.drop.Load() && !(original && p.dropOriginalUDP.Load()) {
			_, _ = p.udp.WriteTo(buf[:n], client)
		}
	}
}

type dualFixture struct {
	server                    *TCPServer
	proxy                     atomic.Pointer[dualProxy]
	key                       string
	auth, bind, closed, calls atomic.Int32
	failure                   atomic.Bool
	connection                atomic.Pointer[dualconn.Conn]
}

// 交替覆盖 KCP 小消息和 Hybrid 的 TCP 大块；不能让接管验收只发送一种承载的数据。
func dualPayloadSize(ordinal int) int {
	if ordinal%2 == 0 {
		return 20 * 1024
	}
	return 128
}

func newDualFixture(t *testing.T) *dualFixture {
	t.Helper()
	return newDualFixtureFor(t, false, wire.PayloadSync)
}

func newDualFixtureFor(t *testing.T, quic bool, pushKind wire.PayloadKind) *dualFixture {
	t.Helper()
	return newPathFixture(t, quic, pushKind, "")
}

func testsStandbyACKStall(scenario string) bool {
	return scenario == "--kcp-stale-standby" || scenario == "--kcp-live-standby"
}

func newPathFixture(t *testing.T, quic bool, pushKind wire.PayloadKind, scenario string) *dualFixture {
	t.Helper()
	f := &dualFixture{}
	config := DefaultTCPConfig()
	config.Addr = "127.0.0.1:0"
	config.RequestRate = 0
	transport := DualConfig{Addr: "127.0.0.1:0", FailoverTimeout: 300 * time.Millisecond, SessionTimeout: 5 * time.Second}
	if scenario != "" {
		transport.FailoverTimeout = 0
	}
	if quic {
		transport.FailoverTimeout = 0 // Exercise the deployed QUIC failover deadline.
		cert, key := gateQUICCertificate(t)
		f.key = cert
		config.QUIC = QUICConfig{DualConfig: transport, TLSCertFile: cert, TLSKeyFile: key}
	} else {
		private, public, err := dualconn.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		f.key = public
		config.Dual = transport
		config.Dual.PrivateKey = private
	}
	server, err := NewTCPServer(config, func(ctx context.Context, s Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (any, error) {
		ordinal := f.calls.Add(1) - 1
		if id != 100 || kind != wire.PayloadProtobuf || len(payload) != dualPayloadSize(int(ordinal)) || int32(payload[0]) != ordinal || f.closed.Load() != 0 {
			f.failure.Store(true)
			return nil, errors.New("unexpected or repeated business request")
		}
		dropAt := int32(10)
		if quic || scenario == "--kcp-move" {
			dropAt = 20
			// 在下一次显式切网前开放新的 NAT 映射。其余时间旧源端口的迟到包继续被丢弃。
			if ordinal == 3 || ordinal == 13 {
				f.proxy.Load().allowedMigrations.Add(1)
			}
		}
		if scenario == "--kcp-standby" {
			switch ordinal {
			case 3:
				f.proxy.Load().allowedMigrations.Add(1)
				f.proxy.Load().refuseNextTCP.Store(true)
				// 模拟仅订阅状态的玩家。客户端换网后停止发请求，等 Gate 的主动推送。
				go func(session ConnectionSession) {
					wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
					defer cancel()
					tick := time.NewTicker(time.Millisecond)
					defer tick.Stop()
					for {
						select {
						case <-wait.Done():
							return
						case <-tick.C:
							if f.connection.Load().Stats().PathGeneration == 1 {
								if err := session.WritePacket(wait, 201, 0, pushKind, true, []byte{1}); err != nil {
									f.failure.Store(true)
								}
								return
							}
						}
					}
				}(s.(ConnectionSession))
			case 10:
				// The first candidate TCP never reached Gate. Wait for the timed retry
				// to bind a standby in the same UDP generation before killing UDP.
				wait, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				for {
					stats := f.connection.Load().Stats()
					if !f.proxy.Load().refuseNextTCP.Load() && stats.PathGeneration == 1 && stats.TCPRemoteAddr != "" {
						break
					}
					select {
					case <-wait.Done():
						return nil, errors.New("new UDP lost its TCP standby retry")
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
		}
		if (scenario == "--kcp-auto" || scenario == "--kcp-slow-udp") && ordinal == 3 {
			p := f.proxy.Load()
			if scenario == "--kcp-slow-udp" {
				p.allowedMigrations.Add(1)
				p.dropOriginalUDP.Store(true)
				p.slowNewUDP.Store(true)
			} else {
				p.drop.Store(true)
			}
			// 在回包送达前同时截断旧 UDP 与 TCP。客户端尚未收到本笔请求的应答。
			p.mu.Lock()
			for _, conn := range p.conns {
				if c, ok := conn.(*net.TCPConn); ok {
					_ = c.Close()
				}
			}
			p.mu.Unlock()
		}
		if scenario == "--kcp-silent" && ordinal == 3 {
			p := f.proxy.Load()
			p.dropOriginalTCP.Store(true)
			p.drop.Store(true)
		}
		if scenario == "--kcp-brief" {
			if ordinal == 3 {
				p := f.proxy.Load()
				p.drop.Store(true)
				time.AfterFunc(130*time.Millisecond, func() { p.drop.Store(false) })
			}
			if ordinal == 8 {
				stats := f.connection.Load().Stats()
				if stats.Active != dualconn.UDP || stats.PathGeneration != 0 {
					f.failure.Store(true)
				}
			}
		}
		if scenario == "--kcp-single-loss" {
			p := f.proxy.Load()
			switch ordinal {
			case 4:
				p.dropOneSmall.Store(true)
			case 5:
				if p.droppedSmallBytes.Load() == 0 {
					return nil, errors.New("small request arrived before the fixture withheld its realtime record")
				}
			}
		}
		if testsStandbyACKStall(scenario) {
			p := f.proxy.Load()
			if ordinal == 2 {
				p.ackStall.Store(&kcpACKStall{silentStandby: scenario == "--kcp-stale-standby"})
			}
			if ordinal == 3 {
				p.ackStall.Store(nil)
				p.dropOriginalTCP.Store(false)
			}
		}
		// ACK 停滞单项必须一直验证原代次；不要再叠加第 10 笔的独立 UDP 全断。
		if !testsStandbyACKStall(scenario) && ordinal == dropAt && f.connection.Load().Stats().Mode == dualconn.Hybrid {
			if (quic || scenario == "--kcp-move") && f.connection.Load().Stats().Active != dualconn.UDP {
				f.failure.Store(true)
			}
			f.proxy.Load().drop.Store(true)
		}
		if err := s.(ConnectionSession).WritePacket(ctx, 200, 0, pushKind, true, payload); err != nil {
			return nil, err
		}
		return &TCPResponse{MessageID: 101, Sequence: seq, Payload: append([]byte(nil), payload...)}, nil
	}, AuthenticatorFunc(func(context.Context, string, net.Addr) (Principal, error) {
		f.auth.Add(1)
		return Principal{PlayerID: 1, SessionID: "dual-fixture", ServerID: 1}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	err = server.ConnectHandshake(handshakeTestHooks{before: func(_ context.Context, s ConnectionSession, _ string) error {
		f.bind.Add(1)
		f.connection.Store(s.(*tcpSession).connection.(*dualconn.Conn))
		return nil
	}, after: func(context.Context, ConnectionSession) error { return nil }, closed: func(ConnectionSession) { f.closed.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	if err = server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := server.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	if quic {
		f.proxy.Store(gateTransportProxy(t, server.QUICAddr().String(), true))
	} else {
		f.proxy.Store(gateTransportProxy(t, server.DualAddr().String(), scenario != ""))
		f.proxy.Load().delayKCPPackets.Store(scenario == "--kcp-single-loss")
	}
	return f
}
func (f *dualFixture) verify(t *testing.T) {
	t.Helper()
	if f.auth.Load() != 1 || f.bind.Load() != 1 || f.calls.Load() != 32 || f.failure.Load() {
		t.Fatalf("auth=%d bind=%d calls=%d failure=%v", f.auth.Load(), f.bind.Load(), f.calls.Load(), f.failure.Load())
	}
}
func TestDualGateKeepsBindingDuringTakeover(t *testing.T) {
	for _, mode := range []dualconn.Mode{dualconn.TCP, dualconn.UDP, dualconn.Hybrid} {
		t.Run(strconv.Itoa(int(mode)), func(t *testing.T) {
			f := newDualFixture(t)
			conn, err := dualconn.Dial(context.Background(), dualconn.DialOptions{Address: f.proxy.Load().tcp.Addr().String(), ServerPublicKey: f.key, Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if err = wire.Write(conn, []*wire.Packet{{MsgID: 0, Seq: 1, Payload: []byte("dual-test")}}, 1<<20); err != nil {
				t.Fatal(err)
			}
			if _, err = wire.Read(conn, 1<<20); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 32; i++ {
				body := make([]byte, dualPayloadSize(i))
				for j := range body {
					body[j] = byte(i)
				}
				if err = wire.Write(conn, []*wire.Packet{{MsgID: 100, Seq: uint32(i + 2), Payload: body}}, 1<<20); err != nil {
					t.Fatal(err)
				}
				var gotResponse, gotPush bool
				for j := 0; j < 2; j++ {
					packet, err := wire.Read(conn, 1<<20)
					if err != nil {
						t.Fatal(err)
					}
					if len(packet.Payload) != len(body) || packet.Payload[0] != byte(i) {
						t.Fatal("payload mismatch")
					}
					switch packet.MsgID {
					case 101:
						if gotResponse {
							t.Fatal("duplicate response")
						}
						gotResponse = true
					case 200:
						if gotPush {
							t.Fatal("duplicate push")
						}
						gotPush = true
					default:
						t.Fatal("unexpected route")
					}
				}
				if !gotResponse || !gotPush {
					t.Fatal("missing delivery")
				}
			}
			f.verify(t)
			if f.closed.Load() != 0 {
				t.Fatal("business close during failover")
			}
			if mode == dualconn.Hybrid && conn.Stats().Active != dualconn.TCP {
				t.Fatal("no takeover")
			}
		})
	}
}

// 外部 SDK 必须实跑；由 scripts/test-gate-dual.sh 编译并传入，普通 Go 回归明确跳过跨语言项。
func TestDualGateNativeAndDotnet(t *testing.T) {
	for _, sdk := range []string{"NATIVE", "DOTNET", "LEGACY_NATIVE"} {
		path := os.Getenv("ROOST_DUAL_" + sdk)
		if path == "" {
			t.Run(sdk, func(t *testing.T) {
				t.Skip("SDK not built; use scripts/test-gate-dual.sh for cross-language acceptance")
			})
			continue
		}
		for _, mode := range []string{"1", "2", "3"} {
			t.Run(sdk+"/"+mode, func(t *testing.T) {
				f := newDualFixture(t)
				_, port, _ := net.SplitHostPort(f.proxy.Load().tcp.Addr().String())
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				var cmd *exec.Cmd
				if sdk == "DOTNET" {
					cmd = exec.CommandContext(ctx, "dotnet", path, port, f.key, mode)
				} else {
					cmd = exec.CommandContext(ctx, path, port, f.key, mode)
				}
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v\n%s", err, output)
				}
				t.Log(string(output))
				f.verify(t)
				if f.connection.Load().Stats().CompactKCP != (sdk != "LEGACY_NATIVE") {
					t.Fatal("unexpected KCP wire format for SDK generation")
				}
			})
		}
	}
}

// 禁止启动后才发现合法 RS 帧放不进传输缓存，或新监听占用已有入口端口。
func TestDualGateConfigBounds(t *testing.T) {
	private, _, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, addr, ws, problem string
		capacity                int
	}{
		{name: "frame capacity", addr: "127.0.0.1:7400", capacity: 16416, problem: "largest frame"},
		{name: "tcp port", addr: "0.0.0.0:7000", problem: "own TCP port"},
		{name: "websocket port", addr: "127.0.0.1:7400", ws: "127.0.0.1:7400", problem: "own TCP port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultTCPConfig()
			cfg.Dual = DualConfig{Addr: tc.addr, PrivateKey: private, MaxBufferedBytes: tc.capacity}
			cfg.WebSocket.Addr = tc.ws
			err := ValidateTCPConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("expected %s, got %v", tc.problem, err)
			}
		})
	}
	cfg := DefaultTCPConfig()
	if err := ValidateTCPConfig(cfg); err != nil {
		t.Fatalf("disabled dual requires no private key: %v", err)
	}
	cfg.Dual = DualConfig{Addr: "127.0.0.1:0", PrivateKey: private}
	if err := ValidateTCPConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

// 校验放行的最小 dual.max_buffered_bytes 必须能把一个最大帧写进 bulk 通道：恢复快照、追帧页走 bulk，
// 而 bulk 通道要给 ordered 通道留一块余量，只按帧本身估算会放行一个永远发不出最大帧的容量。
func TestDualGateCapacityFloorFitsLargestBulkFrame(t *testing.T) {
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultTCPConfig()
	valid := func(capacity int) bool {
		cfg.Dual = DualConfig{Addr: "127.0.0.1:7400", PrivateKey: private, MaxBufferedBytes: capacity}
		return ValidateTCPConfig(cfg) == nil
	}
	low, high := 16416, 64<<20
	for low < high {
		mid := (low + high) / 2
		if valid(mid) {
			high = mid
		} else {
			low = mid + 1
		}
	}
	l, err := dualconn.Listen(dualconn.Config{Addr: "127.0.0.1:0", PrivateKey: private, MaxBufferedBytes: low, SessionTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			accepted <- c
		}
	}()
	client, err := dualconn.Dial(context.Background(), dualconn.DialOptions{Address: l.Addr().String(), ServerPublicKey: public, Mode: dualconn.TCP, MaxBufferedBytes: low})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := (<-accepted).(*dualconn.Conn)
	defer server.Close()
	header := make([]byte, headerSize)
	if _, err := server.WriteBulkMessage(header, make([]byte, cfg.MaxPayloadBytes)); err != nil {
		t.Fatalf("max_buffered_bytes = %d passes validation but the largest frame cannot use the bulk lane: %v", low, err)
	}
}

// Export the standard library's loopback test identity to the Gate TLS loader.
func gateQUICCertificate(t *testing.T) (string, string) {
	t.Helper()
	fixture := httptest.NewTLSServer(nil)
	fixture.Close()
	cert := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, typ string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return write("cert.pem", "CERTIFICATE", cert.Certificate[0]), write("key.pem", "PRIVATE KEY", key)
}

func TestQUICGateNativeAndDotnet(t *testing.T) {
	for _, sdk := range []string{"NATIVE", "DOTNET", "UNITY"} {
		path := os.Getenv("ROOST_QUIC_" + sdk)
		if path == "" {
			t.Run(sdk, func(t *testing.T) { t.Skip("SDK not built; use scripts/test-gate-quic.sh") })
			continue
		}
		for _, mode := range []string{"1", "2", "3"} {
			t.Run(sdk+"/"+mode, func(t *testing.T) {
				kind := wire.PayloadSync
				if sdk == "UNITY" {
					kind = wire.PayloadProtobuf
				} // NativeGameClient automatically decodes Sync payloads.
				f := newDualFixtureFor(t, true, kind)
				_, port, _ := net.SplitHostPort(f.proxy.Load().tcp.Addr().String())
				args := []string{port, f.key, mode, "127.0.0.1"}
				program := path
				if sdk != "NATIVE" {
					program = "dotnet"
					args = append([]string{path}, args...)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				t.Log(string(out))
				f.verify(t)
				wantPaths := int32(2)
				if mode == "1" {
					wantPaths = 0
				}
				if got := f.proxy.Load().migrations.Load(); got != wantPaths {
					t.Fatalf("UDP source port migrations = %d, want %d", got, wantPaths)
				}
			})
		}
		if sdk == "NATIVE" {
			t.Run("wrong TLS identity/Hybrid", func(t *testing.T) {
				f := newDualFixtureFor(t, true, wire.PayloadSync)
				_, port, _ := net.SplitHostPort(f.proxy.Load().tcp.Addr().String())
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				out, err := exec.CommandContext(ctx, path, port, f.key, "3", "invalid.test", "reject").CombinedOutput()
				if err != nil || f.auth.Load() != 0 {
					t.Fatalf("auth=%d %v: %s", f.auth.Load(), err, out)
				}
			})
		}
	}
}

func TestDualGateSDKRoaming(t *testing.T) {
	for _, sdk := range []string{"NATIVE", "DOTNET", "UNITY_GAME"} {
		path := os.Getenv("ROOST_DUAL_" + sdk)
		if path == "" {
			t.Run(sdk, func(t *testing.T) { t.Skip("use scripts/test-gate-dual.sh") })
			continue
		}
		scenarios := []string{"--kcp-move", "--kcp-auto"}
		if sdk == "NATIVE" {
			scenarios = append(scenarios, "--kcp-standby", "--kcp-brief", "--kcp-silent", "--kcp-slow-udp", "--kcp-single-loss", "--kcp-stale-standby", "--kcp-live-standby")
		}
		for _, scenario := range scenarios {
			t.Run(sdk+"/"+scenario, func(t *testing.T) {
				kind := wire.PayloadSync
				if sdk == "UNITY_GAME" {
					kind = wire.PayloadProtobuf
				}
				f := newPathFixture(t, false, kind, scenario)
				_, port, _ := net.SplitHostPort(f.proxy.Load().tcp.Addr().String())
				program := path
				args := []string{port, f.key, "3", scenario}
				if sdk != "NATIVE" {
					program = "dotnet"
					args = append([]string{path}, args...)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
				if err != nil {
					if conn := f.connection.Load(); conn != nil {
						t.Logf("Gate session at failure: %+v", conn.Stats())
					}
					t.Fatalf("%v: %s", err, out)
				}
				f.verify(t)
				stats := f.connection.Load().Stats()
				wantMove := scenario != "--kcp-brief" && scenario != "--kcp-single-loss" &&
					!testsStandbyACKStall(scenario)
				wantLink := dualconn.TCP
				if scenario == "--kcp-stale-standby" {
					wantLink = dualconn.UDP
				}
				if !stats.KCPMigration || (stats.PathGeneration != 0) != wantMove || stats.Active != wantLink {
					t.Fatalf("unexpected recovered session %+v", stats)
				}
				if (scenario == "--kcp-standby" || scenario == "--kcp-slow-udp") && stats.PathGeneration != 1 {
					t.Fatal("replaced a healthy UDP generation while restoring standby")
				}
				if scenario == "--kcp-single-loss" {
					p := f.proxy.Load()
					if size := p.droppedSmallBytes.Load(); size == 0 {
						t.Fatal("small loss fixture did not drop the selected realtime packet")
					} else if p.sameSmallRecord.Load() {
						t.Fatalf("Native sent the identical %d-byte protected record again after single loss", size)
					}
				}
				if scenario == "--kcp-move" && (stats.PathGeneration != 2 || f.proxy.Load().migrations.Load() != 2) {
					t.Fatalf("missing authenticated path changes %+v", stats)
				}
				t.Logf("%s generation=%d", out, stats.PathGeneration)
			})
		}
	}
}
