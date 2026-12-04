package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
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
	tcp    net.Listener
	udp    net.PacketConn
	drop   atomic.Bool
	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

func gateDualProxy(t *testing.T, target string) *dualProxy {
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
		for {
			a, err := listener.Accept()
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
				_ = a.Close()
				_ = b.Close()
				p.mu.Unlock()
				return
			}
			p.conns = append(p.conns, a, b)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(a, b) }()
			go func() { _, _ = io.Copy(b, a) }()
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		var client net.Addr
		for {
			n, from, err := socket.ReadFrom(buf)
			if err != nil {
				return
			}
			if p.drop.Load() {
				continue
			}
			to := client
			if from.String() != target {
				client = from
				to = dest
			}
			if to != nil {
				_, _ = socket.WriteTo(buf[:n], to)
			}
		}
	}()
	return p
}

type dualFixture struct {
	server                    *TCPServer
	proxy                     *dualProxy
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
	f := &dualFixture{}
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	f.key = public
	config := DefaultTCPConfig()
	config.Addr = "127.0.0.1:0"
	config.RequestRate = 0
	config.Dual = DualConfig{Addr: "127.0.0.1:0", PrivateKey: private, FailoverTimeout: 300 * time.Millisecond, SessionTimeout: 5 * time.Second}
	server, err := NewTCPServer(config, func(ctx context.Context, s Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (any, error) {
		ordinal := f.calls.Add(1) - 1
		if id != 100 || kind != wire.PayloadProtobuf || len(payload) != dualPayloadSize(int(ordinal)) || int32(payload[0]) != ordinal || f.closed.Load() != 0 {
			f.failure.Store(true)
			return nil, errors.New("unexpected or repeated business request")
		}
		if ordinal == 10 && f.connection.Load().Stats().Mode == dualconn.Hybrid {
			f.proxy.drop.Store(true)
		}
		if err := s.(ConnectionSession).WritePacket(ctx, 200, 0, wire.PayloadSync, true, payload); err != nil {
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
	f.proxy = gateDualProxy(t, server.DualAddr().String())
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
			conn, err := dualconn.Dial(context.Background(), dualconn.DialOptions{Address: f.proxy.tcp.Addr().String(), ServerPublicKey: f.key, Mode: mode})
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
				_, port, _ := net.SplitHostPort(f.proxy.tcp.Addr().String())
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
