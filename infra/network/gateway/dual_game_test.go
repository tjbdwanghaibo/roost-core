package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

// 两个正式高层入口共用已有 PB/Lockstep/两代重连消费者。第一代 Hybrid
// 在业务已 Ready 后黑洞 UDP；只有测试主动关闭会话才允许获取第二张连接票据。
func TestDualGateGameClients(t *testing.T) {
	for _, sdk := range []string{"NATIVE_GAME", "UNITY_GAME"} {
		path := os.Getenv("ROOST_DUAL_" + sdk)
		if path == "" {
			t.Run(sdk, func(t *testing.T) { t.Skip("SDK not built; use scripts/test-gate-dual.sh") })
			continue
		}
		for _, mode := range []string{"1", "2", "3"} {
			t.Run(sdk+"/"+mode, func(t *testing.T) { testDualGateGameClient(t, sdk, path, mode) })
		}
	}
}

func testDualGateGameClient(t *testing.T, sdk, path, mode string) {
	t.Helper()
	source, err := os.ReadFile("../../../client/spec/packets.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct{ Name, Hex string }
	if err := json.Unmarshal(source, &rows); err != nil {
		t.Fatal(err)
	}
	golden := make(map[string][]byte)
	for _, row := range rows {
		packet, err := hex.DecodeString(row.Hex)
		if err != nil || len(packet) < 16 {
			t.Fatalf("bad golden packet %q", row.Name)
		}
		golden[row.Name] = packet[16:]
	}
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	config := DefaultTCPConfig()
	config.Addr = "127.0.0.1:0"
	config.RequestRate = 0
	config.Dual = DualConfig{Addr: "127.0.0.1:0", PrivateKey: private,
		FailoverTimeout: 300 * time.Millisecond, SessionTimeout: 3 * time.Second}
	var proxy atomic.Pointer[dualProxy]
	var auth, requests, inputs, finished atomic.Int32
	var first, second atomic.Pointer[dualconn.Conn]
	var generationMu sync.Mutex
	var generations []uint64
	var failed atomic.Bool
	server, err := NewTCPServer(config, func(ctx context.Context, session Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (any, error) {
		connection := session.(ConnectionSession)
		switch id {
		case 42:
			count := requests.Add(1)
			if count > 2 || kind != wire.PayloadProtobuf || !bytes.Equal(payload, []byte{8, 1}) {
				failed.Store(true)
				return nil, errors.New("unexpected/replayed game request")
			}
			if count == 1 && mode == "3" {
				if first.Load().Stats().Active != dualconn.UDP {
					failed.Store(true)
				}
				proxy.Load().drop.Store(true)
			}
			return &TCPResponse{MessageID: 43, Sequence: seq, Payload: []byte{8, 2}}, nil
		case 50001:
			if inputs.Add(1) > 2 || kind != wire.PayloadLockstep || !bytes.Equal(payload, golden["lockstep_input"]) {
				failed.Store(true)
				return nil, errors.New("unexpected/replayed Lockstep input")
			}
			for _, name := range []string{"lockstep", "snapshot_first_chunk", "snapshot_next_chunk"} {
				if err := connection.WritePacket(ctx, 50002, 0, wire.PayloadLockstep, true, golden[name]); err != nil {
					return nil, err
				}
			}
			return nil, nil
		case 99:
			if finished.Add(1) != 1 || requests.Load() != 1 || inputs.Load() != 1 {
				failed.Store(true)
			}
			// 新 Session 从 UDP 重新开始；不要让旧故障阻止下一代业务鉴权。
			proxy.Load().drop.Store(false)
			return nil, session.Close(errors.New("test requested a real reconnect"))
		default:
			failed.Store(true)
			return nil, fmt.Errorf("unexpected game route %d", id)
		}
	}, AuthenticatorFunc(func(_ context.Context, ticket string, _ net.Addr) (Principal, error) {
		if ticket != "ticket" {
			return Principal{}, errors.New("incorrect business ticket")
		}
		auth.Add(1)
		return Principal{PlayerID: 1, SessionID: "dual-game", ServerID: 1}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	err = server.ConnectHandshake(handshakeTestHooks{
		before: func(_ context.Context, session ConnectionSession, _ string) error {
			generationMu.Lock()
			defer generationMu.Unlock()
			generation := session.Generation()
			if generation == 0 || len(generations) >= 2 || (len(generations) != 0 && generation <= generations[0]) {
				failed.Store(true)
				return errors.New("unexpected game connection generation")
			}
			generations = append(generations, generation)
			conn := session.(*tcpSession).connection.(*dualconn.Conn)
			if len(generations) == 1 {
				first.Store(conn)
			} else {
				second.Store(conn)
			}
			proxy.Load().drop.Store(false)
			return nil
		},
		after: func(ctx context.Context, session ConnectionSession) error {
			return session.WritePacket(ctx, 9, 0, wire.PayloadProtobuf, true, []byte{8, 3})
		},
		closed: func(ConnectionSession) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := server.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	proxy.Store(gateDualProxy(t, server.DualAddr().String()))
	_, port, _ := net.SplitHostPort(proxy.Load().tcp.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if sdk == "UNITY_GAME" {
		cmd = exec.CommandContext(ctx, "dotnet", path, port, public, mode)
	} else {
		cmd = exec.CommandContext(ctx, path, port, public, mode)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	t.Log(string(output))
	if failed.Load() || auth.Load() != 2 || requests.Load() != 2 || inputs.Load() != 2 || finished.Load() != 1 || second.Load() == nil {
		t.Fatalf("failed=%v auth=%d requests=%d inputs=%d requested_reconnects=%d", failed.Load(), auth.Load(), requests.Load(), inputs.Load(), finished.Load())
	}
	wantSwitches := uint64(0)
	if mode == "3" {
		wantSwitches = 1
	}
	if first.Load().Stats().Switches != wantSwitches || second.Load().Stats().Switches != 0 {
		t.Fatalf("unexpected takeover counts: first=%+v second=%+v", first.Load().Stats(), second.Load().Stats())
	}
}
