//go:build integration

package relay

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/redis/redistest"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	kitlobby "github.com/tjbdwanghaibo/roost-core/wiring/lobby"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// 两个正式 Mod；Game 在进程内取可信 *Lobby.Service，客户端只拿本人的票。不经过 public /rooms/join。
func TestRealRelayManagedLifecycle(t *testing.T) {
	natsURL, redisAddr := os.Getenv("ROOST_DATAENGINE_IT_NATS_URL"), os.Getenv("ROOST_DATAENGINE_IT_REDIS_ADDR")
	if natsURL == "" || redisAddr == "" {
		t.Skip("requires private ROOST_DATAENGINE_IT_NATS_URL and ROOST_DATAENGINE_IT_REDIS_ADDR")
	}
	etcdAddr := startPrivateEtcd(t)
	t.Setenv(testKeyEnv, testKey)
	name := fmt.Sprintf("managed%d", time.Now().UnixNano())
	subject := name + ".lobby"
	prefix := "/" + name + "/relays/"
	cfg := viper.New()
	cfg.Set("sid", 9)
	cfg.Set("server_type", "relay")
	cfg.Set("nats.url", natsURL)
	cfg.Set("nats.prefix", name)
	cfg.Set("etcd.endpoints", []string{etcdAddr})
	cfg.Set("relay.listen", "127.0.0.1:0")
	cfg.Set("relay.advertise_addr", "127.0.0.1:7100")
	cfg.Set("relay.token_key_env", testKeyEnv)
	cfg.Set("relay.subject", subject)
	cfg.Set("relay.registry_prefix", prefix)
	cfg.Set("relay.managed_rooms", true)
	cfg.Set("relay.ws_listen", "127.0.0.1:0")
	cfg.Set("relay.ws_advertise_addr", "ws://127.0.0.1:7101/relay")
	cfg.Set("relay.host_idle_timeout", "30s")
	cfg.Set("lobby.listen", "127.0.0.1:0")
	cfg.Set("lobby.subject", subject)
	cfg.Set("lobby.key_prefix", redistest.Prefix(t, redisAddr, "roost:{"+name+"}:lobby"))
	cfg.Set("lobby.games", map[string]any{"party": map[string]any{"max_members": 4}})
	cfg.Set("lobby.token_key_env", testKeyEnv)
	cfg.Set("lobby.relay_registry_prefix", prefix)
	r := startRealMods(t, cfg)
	lm := kitlobby.NewMod(bridgeTokens{"gt-host": "h"})
	if err := lm.Init(cfg); err != nil {
		t.Fatal(err)
	}
	if err := lm.Provide(r); err != nil {
		t.Fatal(err)
	}
	front, server := kitlobby.NewServer(), NewServer()
	if err := front.Init(r); err != nil {
		t.Fatal(err)
	}
	if err := server.Init(r); err != nil {
		t.Fatal(err)
	}
	// 测试绑定 :0；广播监听实际分配的端口，客户端必须使用票上给出的地址。
	server.rt.advertiser.base.TCPAddr = server.Addr().String()
	server.rt.advertiser.base.WSAddr = "ws://" + server.WSAddr().String() + "/relay"
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	go func() { done <- front.Serve(ctx) }()
	go func() { done <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		stop, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if err := server.Shutdown(stop); err != nil {
			t.Error(err)
		}
		if err := front.Shutdown(stop); err != nil {
			t.Error(err)
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	discovery := app.MustLookup[fetcd.IEtcd](r, mods.ModEtcd)
	deadline := time.Now().Add(5 * time.Second)
	for {
		ad, err := discovery.Get(ctx, prefix+"relay-9")
		if err == nil && ad != nil && front.Addr() != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no relay registration / lobby listener: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	svc := app.MustLookup[*kitlobby.Lobby](r, kitlobby.CapabilityName).Service
	exerciseManaged(t, svc)
	plan := managedPlan("game/websocket")
	plan.Transport = lobby.TransportWS
	if err := svc.OpenManaged(ctx, plan); err != nil {
		t.Fatal(err)
	}
	wsSeat := func(account string) *relayClient {
		t.Helper()
		ticket := personal(t, svc, plan, account)
		socket, _, err := websocket.Dial(ctx, ticket.RelayAddr, nil)
		if err != nil {
			t.Fatal(err)
		}
		conn := websocket.NetConn(ctx, socket, websocket.MessageBinary)
		t.Cleanup(func() { _ = socket.CloseNow(); _ = conn.Close() })
		if err := wire.WriteRelay(conn, []*wire.Packet{{Payload: []byte(ticket.Token)}}, 0); err != nil {
			t.Fatal(err)
		}
		c := &relayClient{conn: conn, reader: bufio.NewReader(conn)}
		c.expectControl(t, wire.RelayOpWelcome, nil)
		return c
	}
	host, member := wsSeat("h"), wsSeat("m")
	host.expectControl(t, wire.RelayOpMemberJoined, nil)
	exchangeManaged(t, host, member, "via websocket")
	if err := svc.EndManaged(ctx, plan); err != nil {
		t.Fatal(err)
	}
	assertDisconnected(t, host)
	assertDisconnected(t, member)
}
