package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/internal/configschema"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

const testKeyEnv = "ROOST_RELAY_WIRING_TEST_KEY"
const testKey = "wiring-test-key-0123456789"

func testConfig() *viper.Viper {
	cfg := viper.New()
	cfg.Set("sid", 3)
	cfg.Set("server_type", "relay")
	cfg.Set("relay.listen", "127.0.0.1:0")
	cfg.Set("relay.advertise_addr", "relay.test:7100")
	cfg.Set("relay.token_key_env", testKeyEnv)
	cfg.Set("relay.subject", "t.lobby")
	cfg.Set("relay.registry_prefix", "/t/relays/")
	cfg.Set("relay.heartbeat_interval", "50ms")
	return cfg
}

func TestModInitReadsConfigAndKey(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	mod := NewMod()
	if err := mod.Init(testConfig()); err != nil {
		t.Fatal(err)
	}
	if mod.domain.Instance != "relay-3" || string(mod.domain.TokenKey) != testKey || mod.domain.MaxPayloadBytes != domain.DefaultMaxPayloadBytes ||
		mod.domain.HeartbeatInterval != 50*time.Millisecond || mod.domain.EmptyRoomTimeout != domain.DefaultEmptyRoomTimeout {
		t.Fatalf("domain config %+v", mod.domain)
	}

	for name, mutate := range map[string]func(*viper.Viper){
		"key env unset":       func(c *viper.Viper) { c.Set("relay.token_key_env", "ROOST_RELAY_WIRING_TEST_UNSET") },
		"wildcard subject":    func(c *viper.Viper) { c.Set("relay.subject", "t.*") },
		"bad instance":        func(c *viper.Viper) { c.Set("relay.instance", "relay.1") },
		"no listen":           func(c *viper.Viper) { c.Set("relay.listen", "") },
		"room bytes too low":  func(c *viper.Viper) { c.Set("relay.room_bytes_per_second", 1024) },
		"negative idle":       func(c *viper.Viper) { c.Set("relay.idle_timeout", "-1s") },
		"no registry prefix":  func(c *viper.Viper) { c.Set("relay.registry_prefix", "") },
		"queue below 2 frame": func(c *viper.Viper) { c.Set("relay.send_queue_bytes", 1000) },
	} {
		cfg := testConfig()
		mutate(cfg)
		if err := NewMod().Init(cfg); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// 声明与读取一致（同 wiring/config_schema_test.go 的规则）：每个声明的键写成读不出来的值，Init 都点名它；
// 声明与 App 的声明合并不冲突；App 启动前的检查接受一份完整配置。
func TestModLoadsWhatItDeclares(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	schema := NewMod().ConfigSchema()
	wrong := map[configschema.Kind]any{configschema.KindInt: "8k", configschema.KindDuration: 15, configschema.KindString: []any{"a"}}
	checked := 0
	for _, key := range schema.Keys {
		value, ok := wrong[key.Kind]
		if !ok {
			continue
		}
		cfg := testConfig()
		cfg.Set(key.Name, value)
		if err := NewMod().Init(cfg); err == nil || !strings.Contains(err.Error(), key.Name) {
			t.Errorf("%s = %v: Init = %v; want a refusal naming the key", key.Name, value, err)
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("only %d keys checked", checked)
	}
	if _, err := configschema.Merge(app.AppConfigSchema(), schema); err != nil {
		t.Fatal(err)
	}
	if err := app.CheckConfig(testConfig(), NewMod()); err != nil {
		t.Fatal(err)
	}
}

// 正式链路：Mod.Init → Provide → Server.Init → Serve。客户端经 TCP 进房，报告发到 <subject>.events，
// lobby 的 leave 命令从 <subject>.relay.<instance> 收，房间数写到 Redis、不重写 etcd；租约丢了重新登记，停机撤销。
func TestServerReportsAdvertisesAndTakesLobbyCommands(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	nats := newFakeNats()
	etcd := newFakeEtcd()
	cfg := testConfig()
	registry := app.NewRegistry(cfg)
	if err := registry.Register(mods.ModNatsRaw, fnats.RawClient(nats)); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(mods.ModEtcd, fetcd.IEtcd(etcd)); err != nil {
		t.Fatal(err)
	}
	mod := NewMod()
	if !slices.Contains(mod.DependsOn(), mods.ModRedis) {
		t.Fatal("Redis missing from relay dependencies")
	}
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	if err := mod.Provide(registry); err == nil || !strings.Contains(err.Error(), string(mods.ModRedis)) {
		t.Fatalf("missing Redis: %v", err)
	}
	registerTestRedis(t, registry)
	if err := mod.Provide(registry); err != nil {
		t.Fatal(err)
	}
	if relay, ok := app.Lookup[*domain.Server](registry, CapabilityName); !ok || relay == nil {
		t.Fatal("relay capability missing")
	}
	server := NewServer()
	if err := server.Init(registry); err != nil {
		t.Fatal(err)
	}
	samples := make(sampleWriter, 16)
	server.rt.advertiser.loads = samples
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx) }()

	const key = "/t/relays/relay-3"
	advert := Advertisement{Instance: "relay-3", TCPAddr: "relay.test:7100"}
	lease := etcd.waitValue(t, key, advert)
	ref := relayload.Ref{Instance: advert.Instance, Lease: lease}
	samples.wait(t, ref, 0)
	samples.wait(t, ref, 0) // 房间数不变也要续 TTL，不能依赖入退房事件。

	host := dialRelay(t, server.Addr().String(), "room-1", "host", token.RoleHost)
	nats.waitReport(t, "t.lobby.events", func(r domain.Report) bool {
		return r.Type == domain.EventHeartbeat && r.Seq == 1 && r.Relay == "relay-3" && r.Room == "room-1" && slices.Equal(r.Online, []string{"host"})
	})
	samples.wait(t, ref, 1)
	if _, puts := etcd.counts(); puts != 1 {
		t.Fatalf("room creation rewrote static advertisement: %d writes", puts)
	}
	member := dialRelay(t, server.Addr().String(), "room-1", "acc-a", token.RoleMember)
	nats.waitReport(t, "t.lobby.events", func(r domain.Report) bool {
		return r.Type == domain.EventMemberJoined && r.Account == "acc-a" && slices.Equal(r.Online, []string{"host", "acc-a"})
	})
	// 每条连接都经 <subject>.verify 向 lobby 验权；lobby 拒绝、不可用时连接被拒。
	var asked verifyRequest
	if last := nats.lastRequest(); last.subject != "t.lobby.verify" || json.Unmarshal(last.data, &asked) != nil ||
		asked != (verifyRequest{Room: "room-1", Account: "acc-a", Relay: "relay-3"}) {
		t.Fatalf("verification request %s %s", last.subject, last.data)
	}
	nats.setAnswer(func(context.Context, []byte) ([]byte, error) { return []byte(`{"ok":false,"reason":"kicked"}`), nil })
	dialWithToken(t, server.Addr().String(), signTestToken(t, "room-1", "acc-x", token.RoleMember)).
		expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLobbyRejected)})
	nats.setAnswer(func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"ok":false,"reason":"unavailable"}`), nil
	})
	dialWithToken(t, server.Addr().String(), signTestToken(t, "room-1", "acc-x", token.RoleMember)).
		expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLobbyUnavailable)})
	nats.setAnswer(func(context.Context, []byte) ([]byte, error) {
		return nil, errors.New("nats: no responders available for request")
	})
	dialWithToken(t, server.Addr().String(), signTestToken(t, "room-1", "acc-x", token.RoleMember)).
		expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLobbyUnavailable)})
	nats.setAnswer(nil)
	nats.waitReport(t, "t.lobby.events", func(r domain.Report) bool { // 定时心跳
		return r.Type == domain.EventHeartbeat && r.Room == "room-1" && len(r.Online) == 2
	})

	// lobby 的 leave 命令。
	nats.deliver(t, "t.lobby.relay.relay-3", `{"type":"leave","room":"room-1","account":"acc-a"}`)
	member.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonLeft)})
	nats.waitReport(t, "t.lobby.events", func(r domain.Report) bool {
		return r.Type == domain.EventMemberLeft && r.Account == "acc-a" && r.Reason == "left"
	})
	nats.deliver(t, "t.lobby.relay.relay-3", `not json`) // 坏命令丢弃，不影响别的

	// 租约丢了：重新申请并重写键。
	etcd.loseLease()
	nextLease := etcd.waitValue(t, key, advert)
	if grants, puts := etcd.counts(); grants != 2 || puts != 2 || nextLease == lease {
		t.Fatalf("want one advertisement per lease: grants=%d puts=%d leases=%d,%d", grants, puts, lease, nextLease)
	}
	samples.wait(t, relayload.Ref{Instance: advert.Instance, Lease: nextLease}, 1)

	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	host.expectControl(t, wire.RelayOpClosed, []byte{byte(wire.RelayReasonShutdown)})
	if _, ok := etcd.value(key); ok {
		t.Fatal("etcd advertisement survived shutdown")
	}
	if !nats.drained() {
		t.Fatal("lobby command subscription was not drained")
	}
}

type relayClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

func dialRelay(t *testing.T, addr, room, account string, role token.Role) *relayClient {
	t.Helper()
	c := dialWithToken(t, addr, signTestToken(t, room, account, role))
	c.expectControl(t, wire.RelayOpWelcome, nil)
	return c
}

func signTestToken(t *testing.T, room, account string, role token.Role) string {
	t.Helper()
	signed, err := token.Sign([]byte(testKey), token.Claims{Relay: "relay-3", Room: room, Account: account, Role: role, MaxMembers: 4, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// dialWithToken 连上 relay、发令牌首帧，不读答复。
func dialWithToken(t *testing.T, addr, signed string) *relayClient {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := &relayClient{conn: conn, reader: bufio.NewReader(conn)}
	if err := wire.WriteRelay(conn, []*wire.Packet{{Payload: []byte(signed)}}, 0); err != nil {
		t.Fatal(err)
	}
	return c
}

// expectControl 跳过别的帧，直到读到操作码 op 的控制帧；payload 非 nil 时核对载荷。
func (c *relayClient) expectControl(t *testing.T, op uint32, payload []byte) {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		p, err := wire.ReadRelay(c.reader, 0)
		if err != nil {
			t.Fatalf("waiting for op %d: %v", op, err)
		}
		if p.RelayChannel() == wire.RelayControl && p.MsgID == op {
			if payload != nil && string(p.Payload) != string(payload) {
				t.Fatalf("op %d payload %v, want %v", op, p.Payload, payload)
			}
			return
		}
	}
}

// expectData 读下一帧，核对通道、message_id、槽位与载荷。
func (c *relayClient) expectData(t *testing.T, channel wire.RelayChannel, msgID, slot uint32, payload string) {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	p, err := wire.ReadRelay(c.reader, 0)
	if err != nil || p.RelayChannel() != channel || p.MsgID != msgID || p.Seq != slot || string(p.Payload) != payload {
		t.Fatalf("got %+v %v; want channel %d msg %d slot %d %q", p, err, channel, msgID, slot, payload)
	}
}

type fakeNats struct {
	mu        sync.Mutex
	published []published
	handlers  map[string]fnats.MsgHandler
	drainedOK bool
	requests  []published
	// answer 是 lobby 对验权请求的答复；nil 时一律放行（{"ok":true}）。
	answer func(ctx context.Context, data []byte) ([]byte, error)
}

type published struct {
	subject string
	data    []byte
}

func newFakeNats() *fakeNats { return &fakeNats{handlers: map[string]fnats.MsgHandler{}} }

func (f *fakeNats) RequestContext(ctx context.Context, subject string, data []byte) ([]byte, error) {
	f.mu.Lock()
	f.requests = append(f.requests, published{subject, append([]byte(nil), data...)})
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return []byte(`{"ok":true}`), nil
	}
	return answer(ctx, data)
}

func (f *fakeNats) setAnswer(answer func(ctx context.Context, data []byte) ([]byte, error)) {
	f.mu.Lock()
	f.answer = answer
	f.mu.Unlock()
}

func (f *fakeNats) lastRequest() published {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return published{}
	}
	return f.requests[len(f.requests)-1]
}
func (f *fakeNats) PublishOnce(subject string, data []byte) error {
	f.mu.Lock()
	f.published = append(f.published, published{subject, append([]byte(nil), data...)})
	f.mu.Unlock()
	return nil
}
func (f *fakeNats) MaxPayload() (int64, error)         { return 1 << 20, nil }
func (f *fakeNats) FlushContext(context.Context) error { return nil }
func (f *fakeNats) SubscribeBounded(subject string, _ fnats.PendingLimits, handler fnats.MsgHandler) (fnats.DrainSubscription, error) {
	f.mu.Lock()
	f.handlers[subject] = handler
	f.mu.Unlock()
	return fakeSub{f}, nil
}

func (f *fakeNats) deliver(t *testing.T, subject, data string) {
	t.Helper()
	f.mu.Lock()
	handler := f.handlers[subject]
	f.mu.Unlock()
	if handler == nil {
		t.Fatalf("nothing subscribed to %s", subject)
	}
	handler(&fnats.Msg{Subject: subject, Data: []byte(data)})
}

func (f *fakeNats) waitReport(t *testing.T, subject string, match func(domain.Report) bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, p := range f.published {
			var report domain.Report
			if p.subject == subject && json.Unmarshal(p.data, &report) == nil && match(report) {
				f.mu.Unlock()
				return
			}
		}
		f.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var seen []string
	for _, p := range f.published {
		seen = append(seen, p.subject+" "+string(p.data))
	}
	t.Fatalf("no matching report on %s among:\n%s", subject, strings.Join(seen, "\n"))
}

func (f *fakeNats) drained() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.drainedOK
}

type fakeSub struct{ f *fakeNats }

func (s fakeSub) Unsubscribe() error { return nil }
func (s fakeSub) IsValid() bool      { return true }
func (s fakeSub) DrainContext(context.Context) error {
	s.f.mu.Lock()
	s.f.drainedOK = true
	s.f.mu.Unlock()
	return nil
}

// fakeEtcd 只实现广播用到的租约与写键；其余方法不该被调用（嵌入的 nil 接口会 panic）。
type fakeEtcd struct {
	fetcd.IEtcd
	mu     sync.Mutex
	next   int64
	grants int
	puts   int
	lost   map[int64]chan struct{}
	keys   map[string]leasedValue
}

type leasedValue struct {
	value string
	lease int64
}

func newFakeEtcd() *fakeEtcd {
	return &fakeEtcd{lost: map[int64]chan struct{}{}, keys: map[string]leasedValue{}}
}

func (f *fakeEtcd) Grant(context.Context, int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.grants++
	f.lost[f.next] = make(chan struct{})
	return f.next, nil
}

func (f *fakeEtcd) KeepAlive(_ context.Context, lease int64) (<-chan struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lost[lease], nil
}

func (f *fakeEtcd) PutWithLease(_ context.Context, key, value string, lease int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, live := f.lost[lease]; !live {
		return errors.New("lease not found")
	}
	f.puts++
	f.keys[key] = leasedValue{value, lease}
	return nil
}

func (f *fakeEtcd) Revoke(_ context.Context, lease int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropLeaseLocked(lease)
	return nil
}

func (f *fakeEtcd) dropLeaseLocked(lease int64) {
	if ch, ok := f.lost[lease]; ok {
		close(ch)
		delete(f.lost, lease)
	}
	for key, v := range f.keys {
		if v.lease == lease {
			delete(f.keys, key)
		}
	}
}

// loseLease 模拟租约过期：键消失、续约信号结束。
func (f *fakeEtcd) loseLease() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for lease := range f.lost {
		f.dropLeaseLocked(lease)
	}
}

func (f *fakeEtcd) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.grants, f.puts
}

func (f *fakeEtcd) value(key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.keys[key]
	return v.value, ok
}

func (f *fakeEtcd) waitValue(t *testing.T, key string, want Advertisement) int64 {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		v, ok := f.keys[key]
		f.mu.Unlock()
		if ok {
			var got Advertisement
			if json.Unmarshal([]byte(v.value), &got) == nil && reflect.DeepEqual(got, want) && !strings.Contains(v.value, `"rooms":`) {
				return v.lease
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	value, _ := f.value(key)
	t.Fatalf("etcd %s = %q, want %+v", key, value, want)
	return 0
}
