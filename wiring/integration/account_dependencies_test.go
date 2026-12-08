//go:build integration

package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fe "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	ed "github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
	fn "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	nd "github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/wiring/account"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// The Redis integration job supplies these two dedicated peers for tests that instantiate the
// actual account owner. Never infer endpoints on a developer's machine. All directories are
// derived from the calling test's unique account namespace, not a global deployment default.
func accountDependencies(t *testing.T, r *app.Registry, cfg *viper.Viper) {
	t.Helper()
	et, nats := os.Getenv("ROOST_WIRING_IT_ETCD"), os.Getenv("ROOST_WIRING_IT_NATS")
	if et == "" || nats == "" {
		t.Fatal("account owner tests need dedicated ROOST_WIRING_IT_ETCD and ROOST_WIRING_IT_NATS in addition to the test Redis")
	}
	prefix, err := account.KeyPrefix(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cards, endpoints, err := account.DirectoryPrefixes(prefix)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ed.NewClient(fe.DefaultConfig([]string{et}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer ec.Close()
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, k := range []string{cards, endpoints} {
			if _, err := ec.DeleteWithPrefix(ctx, k); err != nil {
				t.Errorf("cleanup test directory: %v", err)
			}
		}
	})
	if err := r.Register(mods.ModEtcd, ec); err != nil {
		t.Fatal(err)
	}
	raw, err := nd.NewClient(fn.DefaultConfig(nats), nd.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	if err := r.Register(mods.ModNatsRaw, raw); err != nil {
		t.Fatal(err)
	}
}
