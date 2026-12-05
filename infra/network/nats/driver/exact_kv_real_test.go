//go:build integration

package driver

import (
	"testing"
	"time"

	gojs "github.com/nats-io/nats.go/jetstream"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

func TestRealLogExactKVRefusesToChangeExistingRoomData(t *testing.T) {
	log := logCluster(t)
	ctx := testCtx(t, 30*time.Second)
	cfg := fnats.LogKVConfig{Bucket: logUniqueName("DLEXACT"), History: 1, MaxBytes: 4 << 20, MaxValueSize: 128 << 10, Replicas: 3}
	kv, err := log.ExactKeyValue(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := kv.Create(ctx, "room", []byte("confirmed"))
	if err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Replicas = 1
	if _, err := log.ExactKeyValue(ctx, bad); err == nil {
		t.Fatal("changed existing replicas")
	}
	bad = cfg
	bad.MaxBytes /= 2
	if _, err := log.ExactKeyValue(ctx, bad); err == nil {
		t.Fatal("changed committed bucket capacity")
	}
	s, err := log.js.Stream(ctx, "KV_"+cfg.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.Storage != gojs.FileStorage || info.Config.Replicas != 3 || info.Config.MaxBytes != cfg.MaxBytes || info.Config.Discard != gojs.DiscardNew {
		t.Fatalf("unexpected changed stream config: %+v", info.Config)
	}
	reopened, err := log.ExactKeyValue(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	v, err := reopened.Get(ctx, "room")
	if err != nil || v.Revision != rev || string(v.Value) != "confirmed" {
		t.Fatalf("confirmed record changed: %+v %v", v, err)
	}
}
