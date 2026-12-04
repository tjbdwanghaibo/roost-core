//go:build integration

package lobby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/redis/redistest"
	"github.com/tjbdwanghaibo/roost-core/service/account"
	domain "github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/service/rank"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	kitrank "github.com/tjbdwanghaibo/roost-core/wiring/rank"
	kitredis "github.com/tjbdwanghaibo/roost-core/wiring/redis"
)

// 父进程是 Lobby（独立业务通过 Registry 取 Rank）；子进程是 Redis-backed Rank owner。
// 使用隔离故障矩阵导出的 Redis 和 NATS 地址，不回退到默认地址。加载该矩阵的 env.sh 后可单独复测：
//
//	go test -tags=integration -count=1 -run '^TestLobbyCallsSeparateRankOwner$' ./wiring/lobby
func TestLobbyCallsSeparateRankOwner(t *testing.T) {
	natsURL := os.Getenv("ROOST_DATAENGINE_IT_NATS_URL")
	if natsURL == "" {
		t.Skip("ROOST_DATAENGINE_IT_NATS_URL is not set")
	}
	redisAddr := os.Getenv("ROOST_DATAENGINE_IT_REDIS_ADDR")
	if redisAddr == "" {
		t.Skip("ROOST_DATAENGINE_IT_REDIS_ADDR is not set")
	}
	const ownerEnv = "ROOST_LOBBY_TEST_RANK_OWNER_NAMESPACE"
	ns := os.Getenv(ownerEnv)
	owner := ns != ""
	cfg := viper.New()
	if owner {
		cfg.Set("sid", 2)
		cfg.Set("server_type", rank.ServiceType)
		cfg.Set("rank.key_prefix", ns+":rank")
	} else {
		ns = fmt.Sprintf("lobbyrank_%d_%d", os.Getpid(), time.Now().UnixNano())
		redistest.Cleanup(t, redisAddr, ns)
		t.Setenv(keyEnv, testKey)
		cfg = validConfig(ns + ":rooms")
		cfg.Set("sid", 1)
		cfg.Set("server_type", "lobby")
		cfg.Set("lobby.subject", ns+".lobby")
	}
	cfg.Set("redis.addr", redisAddr)
	cfg.Set("nats.url", natsURL)
	cfg.Set("nats.prefix", ns)
	r := app.NewRegistry(cfg)
	startRankTestMods(t, r, kitredis.NewRedisMod(), kitnats.NewNatsMod(nil))
	if owner {
		startRankTestMods(t, r, kitrank.NewMod(nil))
		srv := kitrank.NewServer()
		if err := srv.Init(r); err != nil {
			t.Fatal(err)
		}
		// 父进程关闭 stdin 后走正常停机；父进程意外退出同样会收到 EOF。
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
		if err := srv.Serve(ctx); err != nil {
			t.Fatal(err)
		}
		if err := srv.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 房间目录、总线与 Rank 均走正式实现；只有账号校验、Relay 发现复用本包的替身。
	if err := r.Register(mods.ModEtcd, fakeEtcd{kvs: []*fetcd.KV{{Key: "/test/relays/r1", Value: `{"instance":"r1","tcp_addr":"127.0.0.1:7100"}`}}}); err != nil {
		t.Fatal(err)
	}
	accounts := fakeAccounts{tokens: map[string]account.GameAccount{"gt": {AccountID: "42", Game: "party"}}}
	if err := r.Register(account.CapabilityName, accounts); err != nil {
		t.Fatal(err)
	}
	startRankTestMods(t, r, kitrank.NewClientMod(), NewMod(nil))
	remote, ok := app.Lookup[rank.Rank](r, rank.CapabilityName)
	if !ok || remote == nil {
		t.Fatal("Lobby has no Rank capability")
	}
	if _, local := r.Get(rank.LocalCapabilityName); local {
		t.Fatal("Lobby registered an owner-only Rank capability")
	}

	// 与 framework/remoteentity 的子进程用例一样重入测试二进制；管道只定生存期，不传榜单或 RPC 结果。
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^"+t.Name()+"$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), ownerEnv+"="+ns)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	life, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = life.Close()
		t.Fatal(err)
	}
	stopOwner := sync.OnceFunc(func() {
		_ = life.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("Rank owner did not shut down cleanly: %v", err)
		}
	})
	t.Cleanup(stopOwner)
	ctx := t.Context()
	board := rank.Board{ID: "party", Scope: rank.ScopeGlobal, Season: 1}
	ready, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		size, err := remote.Size(ready, board)
		if err == nil && size == 0 {
			break
		}
		if !errors.Is(err, fnats.ErrNoResponders) || ready.Err() != nil {
			t.Fatalf("waiting for empty board on Rank owner: size=%d err=%v", size, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Lobby 进程内受信业务调用，不是玩家报分接口。同一结算重放不加分，另一场结算仍然加分。
	score := rank.Score{OwnerID: 42, Value: 7, Tie: 1}
	want := rank.Entry{Rank: 1, Score: score}
	for _, event := range []struct {
		id    string
		total int64
	}{{"result-1", 7}, {"result-1", 7}, {"result-2", 14}} {
		want.Score.Value = event.total
		got, err := remote.Submit(ctx, board, score, rank.UpdateAdd, event.id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Submit(%q) = %+v, %v; want %+v", event.id, got, err, want)
		}
	}
	page, err := remote.Page(ctx, board, 0, 10)
	if err != nil || page.Total != 1 || !reflect.DeepEqual(page.Entries, []rank.Entry{want}) {
		t.Fatalf("remote Page = %+v, %v; want only %+v", page, err, want)
	}
	got, found, err := remote.Rank(ctx, board, score.OwnerID)
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("remote Rank = %+v, %v, %v; want %+v", got, found, err, want)
	}

	t.Logf("Lobby pid=%d → Rank pid=%d: Page.Total=%d, Rank=%d, score=%d", os.Getpid(), cmd.Process.Pid, page.Total, got.Rank, got.Score.Value)

	stopOwner()
	if _, err := remote.Size(ctx, board); !errors.Is(err, fnats.ErrNoResponders) {
		t.Fatalf("Rank owner is gone; want no responders, got %v", err)
	}
	// owner 已退出，单独从 Redis 读，排除只回显响应、只写进程内存的假通过。不在消费端登记此 store。
	client, err := mods.Redis(r)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := rank.NewRedisStore(client, rank.RedisConfig{Prefix: ns + ":rank"})
	if err != nil {
		t.Fatal(err)
	}
	got, found, err = stored.Rank(ctx, board, score.OwnerID)
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("persisted Rank after owner exit = %+v, %v, %v; want %+v", got, found, err, want)
	}

	lobby := app.MustLookup[*Lobby](r, CapabilityName)
	handler := lobby.Service.Handler(lobby.CORSOrigins)
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer gt")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s with Rank offline = %d %s; want %d", method, path, rec.Code, rec.Body, status)
		}
		return rec
	}
	created := request(http.MethodPost, "/rooms", `{"game":"party","mode":"duel"}`, http.StatusOK)
	var ticket domain.Ticket
	if err := json.Unmarshal(created.Body.Bytes(), &ticket); err != nil || ticket.Room.ID == "" || ticket.Room.Host != "42" || ticket.Token == "" {
		t.Fatalf("create room with Rank offline = %s, %v", created.Body, err)
	}
	request(http.MethodPost, "/rooms/"+ticket.Room.ID+"/join", `{"game":"party"}`, http.StatusOK)
	request(http.MethodGet, "/rank", "", http.StatusNotFound)
	request(http.MethodPost, "/rank/submit", `{"value":99}`, http.StatusNotFound)
	t.Logf("owner exited: no RPC responders; Redis score=%d; room create/join=200; /rank and /rank/submit=404", got.Score.Value)
}

func startRankTestMods(t *testing.T, r *app.Registry, group ...app.Mod) {
	t.Helper()
	for _, m := range group {
		if err := m.Init(r.Config()); err != nil {
			t.Fatalf("%s Init: %v", m.Name(), err)
		}
		t.Cleanup(m.Stop)
		if err := m.Provide(r); err != nil {
			t.Fatalf("%s Provide: %v", m.Name(), err)
		}
		if err := m.Start(); err != nil {
			t.Fatalf("%s Start: %v", m.Name(), err)
		}
	}
}
