//go:build integration

package relay

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	gonats "github.com/nats-io/nats.go"
	gojs "github.com/nats-io/nats.go/jetstream"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
)

// 只对显式指定的私有 File/R3 测试集群执行，真实 NATS Mod 发布的 nats.log 必须可用。
// 配错 R1 的存量桶不能被自动升级，也不能在启动失败时还广播 recoverable。
func TestRealRelayDeliveryDeployment(t *testing.T) {
	url := os.Getenv("ROOST_NATS_CLUSTER_URL")
	if url == "" {
		t.Skip("set ROOST_NATS_CLUSTER_URL to a private three-node JetStream cluster (scripts/nats-cluster.sh)")
	}
	t.Setenv(testKeyEnv, testKey)
	nc, err := gonats.Connect(url, gonats.Timeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := gojs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	for _, incompatible := range []bool{true, false} {
		name := "file-r3"
		if incompatible {
			name = "existing-r1"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			bucket := "DL1_WIRING_" + rand.Text()
			if _, err := js.KeyValue(ctx, bucket); !errors.Is(err, gojs.ErrBucketNotFound) {
				t.Fatalf("test requires a fresh bucket: %v", err)
			}
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
				defer stop()
				if err := js.DeleteKeyValue(cleanup, bucket); err != nil && !errors.Is(err, gojs.ErrBucketNotFound) {
					t.Error(err)
				}
			})
			if incompatible {
				if _, err := js.CreateKeyValue(ctx, gojs.KeyValueConfig{Bucket: bucket, Storage: gojs.FileStorage, Replicas: 1}); err != nil {
					t.Fatal(err)
				}
			}
			cfg := deliveryConfig(t, "delivery_bucket: "+bucket+"\n  "+deliveryTestPolicies)
			cfg.Set("nats.url", url)
			cfg.Set("nats.prefix", "roost_"+bucket)
			r := app.NewRegistry(cfg)
			registerTestRedis(t, r) // 此用例只检查部署；不启动 advertiser。
			if err := r.Register(mods.ModEtcd, newFakeEtcd()); err != nil {
				t.Fatal(err)
			}
			n := kitnats.NewNatsMod(nil)
			if err := n.Init(cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				stop, done := context.WithTimeout(context.Background(), 5*time.Second)
				defer done()
				if err := n.StopWithContext(stop); err != nil {
					t.Error(err)
				}
			})
			if err := n.Provide(r); err != nil {
				t.Fatal(err)
			}
			if err := n.Start(); err != nil {
				t.Fatal(err)
			}
			m := NewMod()
			if err := m.Init(cfg); err != nil {
				t.Fatal(err)
			}
			err := m.Provide(r)
			if incompatible {
				if err == nil {
					t.Fatal("existing R1 accepted as recoverable")
				}
				if _, ok := r.Get(runtimeName); ok {
					t.Fatal("registered despite incompatible bucket")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				rt := app.MustLookup[*runtime](r, runtimeName)
				var ad lobby.Relay
				if err := json.Unmarshal([]byte(rt.advertiser.value()), &ad); err != nil {
					t.Fatal(err)
				}
				if rt.server.Config().DeliveryStore == nil || !slices.Contains(ad.DeliveryProfiles, "recoverable") || ad.BootID != rt.server.Config().DeliveryBootID || ad.DeliveryPolicies["party-v1"] == "" {
					t.Fatalf("unexpected installed capabilities: %+v", ad)
				}
			}
			stream, err := js.Stream(ctx, "KV_"+bucket)
			if err != nil {
				t.Fatal(err)
			}
			info, err := stream.Info(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantReplicas := 3
			if incompatible {
				wantReplicas = 1
			}
			if info.Config.Replicas != wantReplicas || info.Config.Storage != gojs.FileStorage {
				t.Fatalf("wrong storage after deployment: replicas=%d storage=%v", info.Config.Replicas, info.Config.Storage)
			}
		})
	}
}
