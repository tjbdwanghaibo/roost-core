//go:build mobagate

package mobads

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
	"github.com/tjbdwanghaibo/roost-core/service/account"
	"github.com/tjbdwanghaibo/roost-core/service/directory"
)

// 只连接编排器为本轮分配的回环地址；不启用 JetStream RPC、Redis reliable bus 或节点发现。
func mobaAccountsBus(t *testing.T, broker, service string) (*bus.Bus, *driver.Client) {
	t.Helper()
	u, err := url.Parse(broker)
	if err != nil || u.Scheme != "nats" || u.User != nil || u.RequestURI() != "/" || u.Fragment != "" || strings.Contains(broker, ",") {
		t.Fatal("expected a single private Core NATS endpoint")
	}
	host, err := netip.ParseAddrPort(u.Host)
	if err != nil || host.Port() == 0 || !host.Addr().IsLoopback() {
		t.Fatal("expected a literal loopback address and port")
	}
	asm, err := driver.Assemble(fnats.DefaultConfig(broker), driver.ClientOptions{IgnoreDiscoveredServers: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mobaStopRole(t, asm.Close) })
	b := bus.New(asm.Client, asm.RPC, nil, bus.Config{
		Prefix: "mobads", SvcType: service, Sid: int32(os.Getpid()), WorkerNum: 2,
	})
	t.Cleanup(func() { mobaStopRole(t, b.StopWithContext) })
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	return b, asm.Client
}

// Gate 与 Game 各有一条独立的 Core NATS RPC 连接；它们不加载账号库或共享签名密钥。
func newMobaAccountsClient(t *testing.T, url string) account.Accounts {
	t.Helper()
	b, _ := mobaAccountsBus(t, url, "moba_auth_client")
	c, err := account.NewBusClient(b, account.ServiceType, account.DefaultCallTimeout)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// 仅计数经正式 RPC 到达的验票；不改变业务返回值，也不记录票据或角色身份。
type mobaCountedAccounts struct {
	account.Accounts
	accepted atomic.Int64
	rejected atomic.Int64
}

func (a *mobaCountedAccounts) ValidateSession(ctx context.Context, playerID int64, token string) (account.Role, error) {
	role, err := a.Accounts.ValidateSession(ctx, playerID, token)
	if err != nil {
		a.rejected.Add(1)
	} else {
		a.accepted.Add(1)
	}
	return role, err
}

func mobaIssueSessions(t *testing.T) (*account.Service, []string) {
	t.Helper()
	names, err := directory.New(versionstore.NewMemoryStore[string, directory.Entry](), directory.Config{Normalize: directory.NormalizeLower, DefaultTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	// 渠道凭证按席随机生成，仅在本进程内使用；用户名或席号本身不是登录凭证。
	const channel = "moba-fixture"
	credentials := make(map[string]string, seats)
	identities := make([]account.Identity, seats)
	for i := range identities {
		name, credential := fmt.Sprintf("seat%02d", i+1), rand.Text()
		credentials[name] = credential
		identities[i] = account.Identity{Channel: channel, OpenID: name, Credential: credential, Game: "moba"}
	}
	var next atomic.Int64
	svc, err := account.New(account.Config{
		Accounts: versionstore.NewMemoryStore[string, account.Account](), Identities: versionstore.NewMemoryStore[string, account.IdentityRecord](),
		AccountIDs: account.NewMemoryAccountIDs(), Roles: account.NewMemoryRoles(), Names: names,
		Slots: versionstore.NewMemoryStore[string, account.Slot](), Servers: versionstore.NewMemoryStore[int32, account.GameServer](),
		Games: []account.GameSpec{{Name: "moba"}}, SessionSecret: rand.Text(), SessionTTL: 5 * time.Minute,
		Verifier: account.VerifierFunc(func(_ context.Context, id account.Identity) (account.Verified, error) {
			if expected, ok := credentials[id.OpenID]; !ok || id.Channel != channel || id.Game != "moba" || id.Credential != expected {
				return account.Verified{}, account.ErrIdentityDenied
			}
			return account.Verified{Channel: id.Channel, OpenID: id.OpenID}, nil
		}),
		Allocator: account.AllocatorFunc(func(_ context.Context, serverID int32) (int64, error) {
			if id := next.Add(1); serverID == mobaGameSID && id <= seats {
				return id, nil
			}
			return 0, account.ErrRangeInvalid
		}),
		NameRules: account.NameValidatorFunc(func(name string) error {
			if _, ok := credentials[name]; !ok {
				return account.ErrNameInvalid
			}
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := svc.UpsertServer(ctx, account.GameServer{ID: mobaGameSID, Name: "moba-local", Status: account.ServerOpen}); err != nil {
		t.Fatal(err)
	}
	tickets := make([]string, seats)
	for i, identity := range identities {
		owner, err := svc.Login(ctx, identity)
		if err != nil {
			t.Fatalf("seat %d: login: %v", i+1, err)
		}
		role, err := svc.CreateRole(ctx, owner.ID, mobaGameSID, identity.OpenID)
		if err != nil {
			t.Fatalf("seat %d: create role: %v", i+1, err)
		}
		if role.PlayerID != int64(i+1) || role.AccountID != owner.ID || role.ServerID != mobaGameSID || role.ServingServerID != mobaGameSID {
			t.Fatalf("seat %d: wrong role, owner or server", i+1)
		}
		s, err := svc.SelectRole(ctx, owner.ID, role.PlayerID)
		if err != nil || s.Token == "" || s.PlayerID != role.PlayerID || s.AccountID != owner.ID || s.ServerID != mobaGameSID || s.ServingServerID != mobaGameSID {
			t.Fatalf("seat %d: select role did not return its session", i+1)
		}
		tickets[i] = fmt.Sprintf("session:%d:%s", s.PlayerID, s.Token)
	}
	return svc, tickets
}

// TestMobaGateAccount 是编排器独立启动的账号所有者，不是生产部署或外部渠道验收。
func TestMobaGateAccount(t *testing.T) {
	role, dir := os.Getenv("MOBA_GATE_ROLE"), os.Getenv("MOBA_GATE_DIR")
	if role == "" {
		t.Skip("started by the isolated Gate orchestrator")
	}
	if role != "account" || dir == "" {
		t.Fatal("expected role=account and a private run directory")
	}
	svc, tickets := mobaIssueSessions(t)
	observed := &mobaCountedAccounts{Accounts: svc}
	b, nc := mobaAccountsBus(t, os.Getenv("MOBA_GATE_NATS"), account.ServiceType)
	if err := account.RegisterHandlers(b, observed); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), account.DefaultCallTimeout)
	err := nc.FlushContext(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	// mobaRolePublish 用同目录 0600 临时文件 + rename；就绪文件绝不带渠道凭证或会话密钥。
	if err := mobaRolePublish(dir, "account.ready.json", map[string][]string{"tickets": tickets}); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-ticker.C:
			_, err := os.Stat(filepath.Join(dir, "stop"))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			mobaStopRole(t, b.CloseIngress) // 撤销订阅，等已进入的验票返回后再取终值。
			if err := mobaRolePublish(dir, "account.stats.json", map[string]int64{
				"validate_accepted": observed.accepted.Load(), "validate_rejected": observed.rejected.Load(),
			}); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}
