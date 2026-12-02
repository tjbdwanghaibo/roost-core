package transport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

type playerDualHandshake struct{ bound, closed atomic.Int32 }

func (h *playerDualHandshake) BeforeACK(_ context.Context, session gateway.ConnectionSession, token string) error {
	if session.Generation() == 0 || token != "robot-ticket" {
		return fmt.Errorf("missing player auth envelope")
	}
	h.bound.Add(1)
	return nil
}
func (*playerDualHandshake) AfterACK(context.Context, gateway.ConnectionSession) error { return nil }
func (h *playerDualHandshake) Closed(gateway.ConnectionSession)                        { h.closed.Add(1) }

// 经过真实 Gate 监听与鉴权；Hybrid 的 UDP 黑洞仍保留同一个 PlayerConn、业务绑定与请求映射。
func TestPlayerDualGateAuthRequestPush(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      dualconn.Mode
		blackhole bool
	}{
		{"tcp", dualconn.TCP, false}, {"udp", dualconn.UDP, false},
		{"hybrid", dualconn.Hybrid, false}, {"default-hybrid-udp-blackhole", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			private, public, err := dualconn.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			var authenticated, calls atomic.Int32
			hooks := &playerDualHandshake{}
			cfg := gateway.DefaultTCPConfig()
			cfg.Addr = "127.0.0.1:0"
			cfg.RequestRate = 0
			cfg.Dual = gateway.DualConfig{Addr: "127.0.0.1:0", PrivateKey: private, FailoverTimeout: 150 * time.Millisecond, SessionTimeout: 3 * time.Second}
			server, err := gateway.NewTCPServer(cfg, func(ctx context.Context, session gateway.Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (any, error) {
				ordinal := calls.Add(1)
				if id != 100 || seq != uint32(ordinal+1) || kind != wire.PayloadProtobuf {
					return nil, fmt.Errorf("player request changed: id=%d seq=%d ordinal=%d", id, seq, ordinal)
				}
				if err := session.(gateway.ConnectionSession).WritePacket(ctx, 101, seq, wire.PayloadSync, true, payload); err != nil {
					return nil, err
				}
				return &gateway.TCPResponse{MessageID: 101, Sequence: seq, Payload: append([]byte(nil), payload...)}, nil
			}, gateway.AuthenticatorFunc(func(_ context.Context, token string, peer net.Addr) (gateway.Principal, error) {
				if token != "robot-ticket" || peer == nil {
					return gateway.Principal{}, fmt.Errorf("bad ticket or peer")
				}
				authenticated.Add(1)
				return gateway.Principal{PlayerID: 1, SessionID: "robot-dual", ServerID: 1}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err := server.ConnectHandshake(hooks); err != nil {
				t.Fatal(err)
			}
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := server.Stop(ctx); err != nil {
					t.Error(err)
				}
			})
			endpoint := server.DualAddr().String()
			if tc.blackhole {
				endpoint = playerDualTCPOnlyProxy(t, endpoint)
			}
			traffic := &Traffic{}
			conn, err := Dial(context.Background(), Config{Type: PlayerDualType, Endpoint: endpoint, Traffic: traffic, Dual: PlayerDualConfig{ServerPublicKey: public, Mode: tc.mode}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			player, ok := conn.(*PlayerConn)
			if !ok {
				t.Fatalf("dial returned %T, want PlayerConn", conn)
			}
			if err := player.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := conn.WritePackets([]*Packet{AuthPacket("robot-ticket")}); err != nil {
				t.Fatal(err)
			}
			ack, err := conn.ReadPacket()
			if err != nil || ack.MsgID != AuthMessageID || ack.Seq != 0 {
				t.Fatalf("auth ack = %+v: %v", ack, err)
			}
			for i := range 8 {
				payload := bytes.Repeat([]byte{byte(i + 1)}, 20<<10)
				seq := uint32(1000 + i)
				if err := conn.WritePackets([]*Packet{{MsgID: 100, Seq: seq, Payload: payload}}); err != nil {
					t.Fatal(err)
				}
				var push, response bool
				for range 2 {
					packet, err := conn.ReadPacket()
					if err != nil {
						t.Fatal(err)
					}
					if packet.MsgID != 101 || !bytes.Equal(packet.Payload, payload) {
						t.Fatal("payload or message ID changed")
					}
					if packet.Flags&wire.FlagPush != 0 {
						if push || packet.Seq != 0 {
							t.Fatalf("push consumed request mapping: %+v", packet)
						}
						push = true
					} else {
						if response || packet.Seq != seq {
							t.Fatalf("response lost request mapping: seq=%d want=%d", packet.Seq, seq)
						}
						response = true
					}
				}
				if !push || !response {
					t.Fatal("missing response or push")
				}
			}
			if authenticated.Load() != 1 || hooks.bound.Load() != 1 || hooks.closed.Load() != 0 || calls.Load() != 8 {
				t.Fatalf("auth=%d bind=%d closed=%d calls=%d", authenticated.Load(), hooks.bound.Load(), hooks.closed.Load(), calls.Load())
			}
			if tc.blackhole && player.conn.(*dualconn.Conn).Stats().Active != dualconn.TCP {
				t.Fatal("UDP blackhole did not take over on TCP")
			}
			if traffic.Snapshot().MeasuredConnections != 0 {
				t.Fatal("logical stream reported as raw socket traffic")
			}
		})
	}
}

// 只转 TCP：同端口 UDP 被黑洞，能精确验证默认 Hybrid 不重建业务会话的兜底。
func playerDualTCPOnlyProxy(t *testing.T, target string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp", listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close(); _ = udp.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := udp.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	go func() {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			return
		}
		defer upstream.Close()
		done := make(chan struct{})
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close(); close(done) }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		<-done
	}()
	return listener.Addr().String()
}
