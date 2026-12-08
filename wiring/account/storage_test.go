package account

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	domain "github.com/tjbdwanghaibo/roost-core/service/account"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// Run the production Provide and queries. Record only the boundary I/O: a failure at the
// population gate may not leak either capability, and a successful query must hit the
// deployment's etcd paths, not similarly named Redis keys or the discovery namespace.
type boundaryRedis struct {
	fredis.IRedis
	eval func(ctx context.Context, keys []string) (any, error)
}

func (r *boundaryRedis) Eval(ctx context.Context, _ string, keys []string, _ ...any) (any, error) {
	return r.eval(ctx, keys)
}

type boundaryEtcd struct {
	fetcd.IEtcd
	reads []string
}

func (e *boundaryEtcd) Get(_ context.Context, key string) (*fetcd.KV, error) {
	e.reads = append(e.reads, key)
	return nil, fetcd.ErrKeyNotFound
}
func (e *boundaryEtcd) GetWithPrefix(_ context.Context, prefix string) ([]*fetcd.KV, error) {
	e.reads = append(e.reads, prefix)
	return nil, nil
}

func TestProvideGatesBothCapabilitiesAndUsesTheDeploymentDirectory(t *testing.T) {
	const prefix = "roost:{planet}/../acct"
	// Literal expected RawURL encoding of the entire prefix, including braces and dot segment.
	const root = "/roost/account/v1/cm9vc3Q6e3BsYW5ldH0vLi4vYWNjdA/"
	cfg := modConfig()
	cfg.Set("account.key_prefix", prefix)
	m := NewMod(acceptingVerifier(), &durableAllocator{}, simpleNameRules(), nil)
	if err := m.Init(cfg); err != nil {
		t.Fatal(err)
	}
	r := app.NewRegistry(cfg)
	noOwner := func() {
		t.Helper()
		for _, name := range []app.ModName{domain.CapabilityName, domain.LocalCapabilityName} {
			if _, ok := r.Get(name); ok {
				t.Fatalf("capability %s published before ready", name)
			}
		}
	}
	register := func(name app.ModName, value any) {
		t.Helper()
		if err := r.Register(name, value); err != nil {
			t.Fatal(err)
		}
	}
	requireMissing := func(name app.ModName) {
		t.Helper()
		if err := m.Provide(r); err == nil || !strings.Contains(err.Error(), string(name)) {
			t.Fatalf("Provide without %s: %v", name, err)
		}
		noOwner()
	}
	redis, etcd := &boundaryRedis{}, &boundaryEtcd{}
	register(mods.ModRedis, redis)
	requireMissing(mods.ModEtcd)
	register(mods.ModEtcd, etcd)
	requireMissing(mods.ModNatsRaw)
	register(mods.ModNatsRaw, &liveTestRaw{})
	var blocked = true
	calls := 0
	redis.eval = func(ctx context.Context, keys []string) (any, error) {
		calls++
		noOwner()
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 30*time.Second {
			t.Fatalf("startup gate has no positive <=30s budget: %v", deadline)
		}
		if !slices.Equal(keys, []string{prefix + ":population:v1:repair", prefix + ":population:v1:ready"}) {
			t.Fatalf("baseline read %q", keys)
		}
		if blocked {
			return int64(3), nil
		} // stored legacy/unready marker
		return int64(0), nil // already ready
	}
	if err := m.Provide(r); !errors.Is(err, domain.ErrPopulationUninitialized) {
		t.Fatalf("unready baseline: %v", err)
	}
	noOwner()
	blocked = false
	if err := m.Provide(r); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("baseline checked %d times for two starts", calls)
	}
	svc := app.MustLookup[domain.Accounts](r, domain.CapabilityName)
	if _, ok := app.Lookup[*domain.Service](r, domain.LocalCapabilityName); !ok {
		t.Fatal("owner implementation not published")
	}
	if _, err := svc.ListServers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListServerPresence(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(etcd.reads, []string{root + "servers/0", root + "endpoints/"}) {
		t.Fatalf("owner read %q", etcd.reads)
	}
}

func TestOperatorConfigSharesTheHostsServiceAndIntervalDeclarations(t *testing.T) {
	const services = "account.services"
	tool := viper.New() // no session_secret, games or unrelated information needed
	if got, err := ConfiguredServices(tool); err != nil || len(got) != 0 {
		t.Fatalf("no services: %v, %v", got, err)
	}
	entries := map[string]any{"party": map[string]any{"kind": "game"}, "brawl": map[string]any{"kind": "game"}, "hall": map[string]any{"kind": "lobby"}, "relay": map[string]any{"kind": "relay"}}
	tool.Set(services, entries)
	host := modConfig()
	host.Set(services, entries)
	m := NewMod(acceptingVerifier(), &durableAllocator{}, simpleNameRules(), nil)
	if err := m.Init(host); err != nil {
		t.Fatal(err)
	}
	got, err := ConfiguredServices(tool)
	if err != nil || len(got) != len(entries) {
		t.Fatalf("services = %v, %v", got, err)
	}
	for _, target := range m.services {
		if !slices.Contains(got, target) {
			t.Fatalf("host service %v missing from %v", target, got)
		}
	}
	for _, bad := range []map[string]any{{"9bad": map[string]any{"kind": "game"}}, {"party": map[string]any{"kind": "other"}}} {
		tool.Set(services, bad)
		if got, err := ConfiguredServices(tool); err == nil || len(got) != 0 {
			t.Fatalf("accepted %v as %v", bad, got)
		}
	}
	const key = "account.population_refresh_interval"
	for _, tc := range []struct {
		value string
		want  time.Duration
		valid bool
	}{{"", 30 * time.Second, true}, {"0s", 0, true}, {"1s", time.Second, true}, {"75s", 75 * time.Second, true}, {"1h", time.Hour, true}, {"500ms", 0, false}, {"61m", 0, false}, {"-1s", 0, false}} {
		tool, host := viper.New(), modConfig()
		if tc.value != "" {
			tool.Set(key, tc.value)
			host.Set(key, tc.value)
		}
		got, err := PopulationRefreshInterval(tool)
		hostErr := m.Init(host)
		if tc.valid && (err != nil || hostErr != nil || got != tc.want || got != m.populationRefreshInterval) {
			t.Errorf("interval %q: tool=(%s,%v), host=(%s,%v)", tc.value, got, err, m.populationRefreshInterval, hostErr)
		}
		if !tc.valid && (err == nil || hostErr == nil || !strings.Contains(err.Error(), key) || !strings.Contains(hostErr.Error(), key)) {
			t.Errorf("bad interval %q: tool=%v, host=%v", tc.value, err, hostErr)
		}
	}
}
