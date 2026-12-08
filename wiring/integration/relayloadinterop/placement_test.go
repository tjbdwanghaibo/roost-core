//go:build relayloadinterop && unix

package relayloadinterop

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
	kitlobby "github.com/tjbdwanghaibo/roost-core/wiring/lobby"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// 唯一替身是游戏账号校验，不替代 Relay 票据、NATS 准入、Redis 房间目录或发现/排名。
type testAccounts struct{}

func (testAccounts) ValidateGameToken(_ context.Context, token, game string) (string, error) {
	if token != "fixture-host" || game != "party" {
		return "", lobby.ErrUnauthorized
	}
	return "host", nil
}

type probe struct {
	t        *testing.T
	etcd     fetcd.IEtcd
	loads    *relayload.Store
	dir      lobby.EtcdRelays
	svc      *lobby.Service
	httpAddr string
}

func lobbyProbe(t *testing.T, s services) probe {
	t.Helper()
	cfg := s.config("lobby", 1)
	cfg.Set("lobby.listen", "127.0.0.1:0")
	cfg.Set("lobby.key_prefix", "loopback:{room}")
	cfg.Set("lobby.games.party.max_members", 4)
	cfg.Set("lobby.token_key_env", fixtureKey)
	cfg.Set("lobby.relay_registry_prefix", prefix)
	cfg.Set("lobby.subject", subject)
	cfg.Set("lobby.room_ttl", "2m")
	r := registry(t, cfg, kitlobby.NewMod(testAccounts{}))
	ls := kitlobby.NewServer()
	serve(t, r, ls)
	await(t, "lobby", func() error {
		if ls.Addr() == "" {
			return errors.New("not bound")
		}
		return nil
	})
	prod, ok := app.Lookup[*kitlobby.Lobby](r, kitlobby.CapabilityName)
	if !ok {
		t.Fatal("missing wired Lobby")
	}
	e, ok := app.Lookup[fetcd.IEtcd](r, mods.ModEtcd)
	if !ok {
		t.Fatal("missing etcd")
	}
	redis, err := mods.Redis(r)
	must(t, err)
	loads, err := relayload.New(redis, prefix)
	must(t, err)
	return probe{t, e, loads, lobby.EtcdRelays{Client: e, Prefix: prefix, Loads: loads}, prod.Service, ls.Addr()}
}

func (p probe) create(want string, join bool) {
	t := p.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "POST", "http://"+p.httpAddr+"/rooms", strings.NewReader(`{"game":"party","mode":"local","transport":"tcp"}`))
	must(t, e)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fixture-host")
	res, e := http.DefaultClient.Do(req)
	must(t, e)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("create returned %d: %s", res.StatusCode, b)
	}
	var ticket lobby.Ticket
	must(t, json.NewDecoder(res.Body).Decode(&ticket))
	if ticket.RelayAddr != want || ticket.Room.ID == "" || ticket.Token == "" {
		t.Fatalf("ticket addr=%q (want %q), room=%q, token issued=%t", ticket.RelayAddr, want, ticket.Room.ID, ticket.Token != "")
	}
	if !join {
		return
	}
	conn, e := net.DialTimeout("tcp4", ticket.RelayAddr, time.Second)
	must(t, e)
	t.Cleanup(func() { conn.Close() })
	must(t, conn.SetDeadline(time.Now().Add(4*time.Second)))
	must(t, wire.WriteRelay(conn, []*wire.Packet{{Payload: []byte(ticket.Token)}}, 0))
	frame, e := wire.ReadRelay(bufio.NewReader(conn), 0)
	must(t, e)
	if frame.RelayChannel() != wire.RelayControl || frame.MsgID != wire.RelayOpWelcome {
		t.Fatalf("handshake: expected Welcome, got channel=%v op=%d", frame.RelayChannel(), frame.MsgID)
	}
}

func (p probe) ad(name, addr string) *fetcd.KV {
	t := p.t
	t.Helper()
	var kv *fetcd.KV
	await(t, "advertisement "+name, func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var err error
		kv, err = p.etcd.Get(ctx, prefix+name)
		return err
	})
	var fields map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(kv.Value), &fields))
	var a lobby.Relay
	must(t, json.Unmarshal([]byte(kv.Value), &a))
	if _, present := fields["rooms"]; present || a.Instance != name || a.TCPAddr != addr || a.WSAddr != "" || kv.Lease == 0 || kv.ModRevision <= 0 {
		t.Fatalf("unexpected raw advertisement: %+v", kv)
	}
	return kv
}
func (p probe) noAd(name string) {
	t := p.t
	t.Helper()
	await(t, "advertisement removed: "+name, func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		kv, e := p.etcd.Get(ctx, prefix+name)
		if errors.Is(e, fetcd.ErrKeyNotFound) {
			return nil
		}
		return fmt.Errorf("ad=%+v err=%v", kv, e)
	})
}
func ref(name string, kv *fetcd.KV) relayload.Ref {
	return relayload.Ref{Instance: name, Lease: kv.Lease}
}

// -1 只表示测试期望缺少样本；Redis 永远不写哨兵，0 必须确有样本。
func (p probe) sample(r relayload.Ref, n int) {
	t := p.t
	t.Helper()
	await(t, fmt.Sprintf("Redis %s=%d", r.Instance, n), func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		counts, e := p.loads.Read(ctx, []relayload.Ref{r})
		if e != nil {
			return e
		}
		v, ok := counts[r]
		if ok == (n >= 0) && (!ok || v == n) {
			return nil
		}
		return fmt.Errorf("value=%d present=%t", v, ok)
	})
}
func (p probe) directory(want map[string]int, addresses map[string]string) {
	t := p.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ads, e := p.dir.Relays(ctx)
	must(t, e)
	if len(ads) != len(want) {
		t.Fatalf("directory=%+v want=%v", ads, want)
	}
	seen := map[string]bool{}
	for _, a := range ads {
		v, ok := want[a.Instance]
		if !ok || seen[a.Instance] || a.TCPAddr != addresses[a.Instance] || a.RoomsKnown != (v >= 0) || (a.RoomsKnown && a.Rooms != v) {
			t.Fatalf("unexpected relay %+v in %+v, want %v at %v", a, ads, want, addresses)
		}
		seen[a.Instance] = true
	}
}

func TestLeaseScopedRelayLoad(t *testing.T) {
	if os.Getenv(childEnv) == "1" {
		relayProcess(t)
		return
	}
	t.Setenv(fixtureKey, "private-loopback-signing-key")
	s := dependencies(t)
	p := lobbyProbe(t, s)
	const a, z = "relay-a", "relay-z"
	s.sampling(t, a, true)
	s.sampling(t, z, true)
	pa, aa := s.relay(t, a, 2)
	before := p.ad(a, aa)
	ar := ref(a, before)
	p.sample(ar, 0)
	p.create(aa, true)
	p.create(aa, true)
	p.sample(ar, 2)
	after := p.ad(a, aa)
	if *after != *before {
		t.Fatalf("room changes rewrote etcd: before=%+v after=%+v", before, after)
	}
	t.Logf("%s Redis 0→2, unchanged etcd mod_revision=%d JSON=%s", a, after.ModRevision, after.Value)
	pz, za := s.relay(t, z, 3)
	addresses := map[string]string{a: aa, z: za}
	zr := ref(z, p.ad(z, za))
	p.sample(zr, 0)
	p.create(za, true)
	p.sample(zr, 1)
	p.directory(map[string]int{a: 2, z: 1}, addresses)
	p.create(za, false)
	t.Log("same TCP capability: a=2 z=1 → HTTP ticket for z")

	pz.graceful(t)
	if kv, err := p.etcd.Get(t.Context(), prefix+z); !errors.Is(err, fetcd.ErrKeyNotFound) {
		t.Fatalf("graceful shutdown returned before withdrawing z: kv=%+v err=%v", kv, err)
	}
	p.directory(map[string]int{a: 2}, addresses)
	p.create(aa, false)
	// 故障注入：旧写者迟到发布；新进程的初始采样暂未成功。两个租约同时受独立断言。
	must(t, p.loads.Write(t.Context(), zr, 41, time.Minute))
	s.sampling(t, z, false)
	_, za = s.relay(t, z, 3)
	addresses[z] = za
	fresh := ref(z, p.ad(z, za))
	if fresh.Lease == zr.Lease {
		t.Fatal("restart inherited old lease")
	}
	p.sample(zr, 41)
	p.sample(fresh, -1)
	p.directory(map[string]int{a: 2, z: -1}, addresses)
	t.Logf("graceful stop removed z; restart lease %d → %d, stale=41 current=unknown", zr.Lease, fresh.Lease)
	s.sampling(t, z, true)
	p.sample(fresh, 0)
	s.sampling(t, a, false)
	p.sample(ar, -1)
	p.directory(map[string]int{a: -1, z: 0}, addresses)
	p.create(za, false)
	t.Log("a=unknown z=known-zero → HTTP ticket for z")
	s.sampling(t, z, false)
	p.sample(fresh, -1)
	p.directory(map[string]int{a: -1, z: -1}, addresses)
	p.create(aa, true)
	t.Log("both unknown → HTTP ticket for a; TCP Welcome via production NATS verification")

	s.sampling(t, a, true)
	p.sample(ar, 3)
	pa.crash(t)
	p.noAd(a)
	p.sample(ar, -1)
	p.directory(map[string]int{z: -1}, addresses)
	p.create(za, false)
	t.Log("killed a: etcd lease expired, Redis sample expired, next HTTP ticket for z")
	s.sampling(t, z, true)
	p.sample(fresh, 0)
	// etcd 不应答，Redis 仍有有效样本：既不从 Redis 猜地址，也不把错误伪装成空目录。
	func() {
		must(t, s.etcd.cmd.Process.Signal(syscall.SIGSTOP))
		defer func() { must(t, s.etcd.cmd.Process.Signal(syscall.SIGCONT)) }()
		ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
		defer cancel()
		ads, err := p.dir.Relays(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || len(ads) != 0 {
			t.Fatalf("paused etcd: ads=%v err=%v", ads, err)
		}
		ctx2, stop := context.WithTimeout(t.Context(), 400*time.Millisecond)
		defer stop()
		ticket, err := p.svc.CreateRoom(ctx2, "fixture-host", lobby.CreateRequest{Game: "party", Mode: "local"})
		if !errors.Is(err, context.DeadlineExceeded) || ticket.Token != "" {
			t.Fatalf("create with etcd paused: ticket issued=%t err=%v", ticket.Token != "", err)
		}
	}()
	p.sample(fresh, 0)
	p.directory(map[string]int{z: 0}, addresses)
	t.Log("etcd paused, Redis healthy: discovery and CreateRoom returned deadline errors, no ticket")
	s.redis.crash(t)
	p.directory(map[string]int{z: -1}, addresses)
	// Redis 保持停机时撤去旧租约，观察 Relay 真实重新登记；不能靠缓存地址通过。
	must(t, p.etcd.Revoke(t.Context(), fresh.Lease))
	regranted := p.ad(z, za)
	if regranted.Lease == fresh.Lease {
		t.Fatal("no new advertisement lease")
	}
	p.directory(map[string]int{z: -1}, addresses)
	checkPort(t, za)
	t.Logf("Redis stopped: z re-advertised under lease %d, endpoint dialable, load unknown (room store unavailable)", regranted.Lease)
}
