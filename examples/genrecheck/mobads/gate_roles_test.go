//go:build mobagate

package mobads

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
)

const mobaGameSID int32 = 1

// Only observe actual NATS calls: no dispatch, reply, synthetic forwarding or retry.
type mobaRoleChannel struct {
	fnats.RawClient
	forward, forwardErr, push, pushErr atomic.Int64
}

func (c *mobaRoleChannel) RequestContext(ctx context.Context, subject string, data []byte) ([]byte, error) {
	reply, err := c.RawClient.RequestContext(ctx, subject, data)
	if strings.HasSuffix(subject, ".forward") {
		c.forward.Add(1)
		if err != nil {
			c.forwardErr.Add(1)
		}
	}
	return reply, err
}

func (c *mobaRoleChannel) PublishOnce(subject string, data []byte) error {
	err := c.RawClient.PublishOnce(subject, data)
	if strings.HasSuffix(subject, ".outbound") {
		c.push.Add(1)
		if err != nil {
			c.pushErr.Add(1)
		}
	}
	return err
}

// Ready 和 stats 只在内容完整且关闭文件后一次发布，不会把部分 JSON 暴露给编排进程。
func mobaRolePublish(dir, name string, data any) error {
	buf, err := json.Marshal(data)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(buf, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func mobaStopRole(t *testing.T, stop func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := stop(ctx); err != nil {
		t.Errorf("role drain: %v", err)
	}
}

type mobaRole struct {
	dir, name string
	cfg       gateway.Config
	gameID    gateway.ProcessIdentity
	gateID    gateway.ProcessIdentity
	channel   *mobaRoleChannel
	auth      *mobaRoleAuth
	stats     map[string]any
}

func (r *mobaRole) matches(_ context.Context, role string, id gateway.ProcessIdentity) (bool, error) {
	return (role == "game" && id == r.gameID) || (role == "gate" && id == r.gateID), nil
}

// 仅在客户端已关闭第一代全部连接后看一次退役屏障。正常收发、计时窗口与入场均不读它。
func (r *mobaRole) retireBarrier(game *gateway.GameIngress) (bool, error) {
	if _, err := os.Stat(filepath.Join(r.dir, "client.closed-all")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if game.SessionCount() != 0 {
		return false, nil
	}
	for seat := 1; seat <= seats; seat++ {
		if game.ActiveSessions(int64(seat)) != 0 {
			return false, nil
		}
	}
	return true, mobaRolePublish(r.dir, "game.retired-all.json", map[string]int{"active_sessions": 0, "seats_checked": seats})
}

func (r *mobaRole) runUntilStop(t *testing.T, ready any, ownerDone <-chan struct{}, game *gateway.GameIngress) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), r.cfg.RequestTimeout)
	err := r.channel.FlushContext(ctx)
	cancel()
	if err != nil {
		t.Fatalf("%s flush: %v", r.name, err)
	}
	if err := mobaRolePublish(r.dir, r.name+".ready.json", ready); err != nil {
		t.Fatal(err)
	}
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-ownerDone:
			t.Fatal("room owner stopped before the stop barrier")
		case <-poll.C:
			if game != nil {
				retired, err := r.retireBarrier(game)
				if err != nil {
					t.Fatal(err)
				}
				if retired {
					game = nil // one ACK only; future reconnects do not affect the first-generation verdict.
				}
			}
			if _, err := os.Stat(filepath.Join(r.dir, "stop")); err == nil {
				return
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
}

func (r *mobaRole) runGame(t *testing.T, fight bool) {
	t.Helper()
	ds, err := newGateDS(fight)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ds.close(); err != nil {
			t.Errorf("room close: %v", err)
		}
		r.stats["room"] = ds.stats()
	}()
	game, err := gateway.NewGameIngress(r.cfg, r.gameID, gateway.GameDependencies{
		Client: r.channel, Authenticator: r.auth, QueueFactory: gatewiring.AsyncQueueFactory,
		Ready: func() bool { return true }, Matches: r.matches, Dispatch: ds.dispatch,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		r.stats["before_stop_gauges"] = game.Stats()
		mobaStopRole(t, game.Stop)
		r.stats["after_stop_gauges"] = game.Stats()
	}()
	ds.attach(game) // OnSessionClosed disconnects the exact binding; join is an explicit, authenticated request.
	if err := game.Start(); err != nil {
		t.Fatal(err)
	}
	r.runUntilStop(t, map[string]any{"sid": r.gameID.ServerID}, ds.done, game)
}

func (r *mobaRole) runGate(t *testing.T) {
	t.Helper()
	g, err := gateway.NewGate(r.cfg, r.gateID, gateway.GateDependencies{
		Client: r.channel, QueueFactory: gatewiring.AsyncQueueFactory, Ready: func() bool { return true }, Matches: r.matches,
		ResolveGame: func(_ context.Context, sid int32) (gateway.ProcessIdentity, error) {
			if sid != r.gameID.ServerID {
				return gateway.ProcessIdentity{}, gateway.ErrBindingStale
			}
			return r.gameID, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var server *gateway.TCPServer
	defer func() {
		r.stats["before_stop_gauges"] = g.Stats()
		mobaStopRole(t, g.Stop)
		if server != nil {
			mobaStopRole(t, server.Stop)
		}
		r.stats["after_stop_gauges"] = g.Stats()
	}()
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := gateway.DefaultTCPConfig()
	cfg.Enabled, cfg.Addr = true, "127.0.0.1:0"
	cfg.MaxPayloadBytes = uint32(r.cfg.MaxPayloadBytes)
	cfg.Dual = gateway.DualConfig{Addr: "127.0.0.1:0", PrivateKey: private}
	server, err = gateway.NewTCPServer(cfg, g.Forward, r.auth)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.ConnectHandshake(g); err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	r.runUntilStop(t, map[string]string{"addr": server.DualAddr().String(), "public_key": public}, nil, nil)
}

func (r *mobaRole) writeStats(t *testing.T) {
	t.Helper()
	counters := make(map[string]int64)
	for _, m := range metrics.Snapshot() {
		if m.Labels["role"] != r.name || (m.Name != "gate.channel.result_total" && m.Name != "gate.channel.failure_total") {
			continue
		}
		k := m.Name + ":" + m.Labels["phase"]
		if result := m.Labels["result"]; result != "" {
			k += ":" + result
		}
		counters[k] = m.Value
	}
	r.stats["channel_counters"] = counters
	r.stats["auth_accepted"], r.stats["auth_rejected"] = r.auth.accepted.Load(), r.auth.rejected.Load()
	if r.name == "gate" {
		r.stats["forward_rpc_calls"], r.stats["forward_rpc_errors"] = r.channel.forward.Load(), r.channel.forwardErr.Load()
	} else {
		r.stats["outbound_publish_calls"], r.stats["outbound_publish_errors"] = r.channel.push.Load(), r.channel.pushErr.Load()
	}
	if err := mobaRolePublish(r.dir, r.name+".stats.json", r.stats); err != nil {
		t.Error(err)
	}
}

// TestMobaGateRole is a subprocess entry point, never a standalone server using default environment credentials.
func TestMobaGateRole(t *testing.T) {
	role, dir, broker := os.Getenv("MOBA_GATE_ROLE"), os.Getenv("MOBA_GATE_DIR"), os.Getenv("MOBA_GATE_NATS")
	if role == "" {
		t.Skip("started by the isolated Gate orchestrator")
	}
	if (role != "gate" && role != "game") || dir == "" {
		t.Fatal("expected role=gate|game and the private run directory")
	}
	u, err := url.Parse(broker)
	if err != nil || u.Scheme != "nats" || strings.Contains(broker, ",") || !net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" || u.User != nil || u.RequestURI() != "/" || u.Fragment != "" {
		t.Fatal("expected a single private loopback NATS endpoint without credentials")
	}
	var setup struct {
		Fight   bool     `json:"fight"`
		Tickets []string `json:"tickets"`
	}
	buf, err := os.ReadFile(filepath.Join(dir, "setup.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(buf, &setup); err != nil || len(setup.Tickets) != seats {
		t.Fatalf("invalid setup; require %d issued tickets", seats)
	}
	// 本轮固定角色路由，不伪称 etcd 发现、生产 NATS ACL 或跨机部署；代际随本轮目录变化。
	run := sha256.Sum256([]byte(filepath.Clean(dir)))
	r := mobaRole{dir: dir, name: role, cfg: gateway.DefaultConfig(), stats: make(map[string]any),
		gameID: gateway.ProcessIdentity{ServerID: mobaGameSID, Incarnation: fmt.Sprintf("game_%x", run[:16])},
		gateID: gateway.ProcessIdentity{ServerID: 2, Incarnation: fmt.Sprintf("gate_%x", run[:16])},
	}
	r.cfg.Namespace = "moba.access"
	id := r.gameID
	if role == "gate" {
		id = r.gateID
	}
	prefix, err := gateway.InboxPrefix(r.cfg.Namespace, role, id)
	if err != nil {
		t.Fatal(err)
	}
	nc, err := driver.NewClient(fnats.DefaultConfig(broker), driver.ClientOptions{InboxPrefix: prefix, IgnoreDiscoveredServers: true, ReconnectBufferBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	r.channel = &mobaRoleChannel{RawClient: nc}
	r.auth = &mobaRoleAuth{auth: gatewiring.AccountAuthenticator{Accounts: newMobaAccountsClient(t, broker)}}
	defer r.writeStats(t)
	if role == "game" {
		r.runGame(t, setup.Fight)
	} else {
		r.runGate(t)
	}
}
