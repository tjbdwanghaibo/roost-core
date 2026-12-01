//go:build integration

package remoteentity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	gonats "github.com/nats-io/nats.go"
	gojs "github.com/nats-io/nats.go/jetstream"
	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	natsdriver "github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	mongodriver "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo/driver"
)

// 用独立库、Redis 前缀及 JetStream 流验证真实链路，不重启/故障注入共享服务。
// ROOST_DATAENGINE_IT=1 且提供 _MONGO_URI / _REDIS_ADDR / _NATS_URL 时运行。
func TestRealLocalDAOViewsMongoRedisJetStream(t *testing.T) {
	if os.Getenv("ROOST_DATAENGINE_IT") != "1" || os.Getenv("ROOST_DATAENGINE_IT_MONGO_URI") == "" {
		t.Skip("set ROOST_DATAENGINE_IT=1 and isolated Mongo/Redis/NATS endpoints")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	redis := realRemoteRedis(t)
	env := newStep4JetStream(t, ctx)
	mongo, err := mongodriver.NewClient(fmongo.DefaultConfig(os.Getenv("ROOST_DATAENGINE_IT_MONGO_URI")), mongodriver.IndexMigrationPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("roost_local_views_%d", time.Now().UnixNano())
	dataDB, controlDB, mirrorDB := name+"_dao", name+"_engine", name+"_mirror"
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, db := range []string{dataDB, controlDB, mirrorDB} {
			if err := mongo.Database(db).Drop(cleanup); err != nil {
				t.Error(err)
			}
		}
		_ = mongo.Close(cleanup)
	})
	loader := NewMongoSnapshotLoader(mongo, mirrorDB)
	l2Prefix := "local-views:" + env.prefix
	l2, err := NewSnapshotL2StoreWithKeyPrefix(redis, time.Minute, l2Prefix)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: l2, Loader: loader, ConsumerSID: 8501})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: l2, Loader: loader, ConsumerSID: 8502})
	if err != nil {
		t.Fatal(err)
	}
	for i, client := range []*SnapshotClient{owner, reader} {
		if err := client.Start(env.bus(int32(8501 + i))); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Stop(context.Background()) })
	}
	publisher, err := NewLocalViewPublisher(mongo, mirrorDB, owner)
	if err != nil {
		t.Fatal(err)
	}
	nc, err := natsdriver.NewClient(fnats.DefaultConfig(env.url), natsdriver.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := natsdriver.NewJetStreamClient(nc)
	if err != nil {
		t.Fatal(err)
	}
	dbMap, _, err := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{})
	if err != nil {
		t.Fatal(err)
	}
	effectStream := "LOCAL_VIEWS_" + fmt.Sprint(time.Now().UnixNano())
	effectPrefix := "local-view-effects." + name
	asm, err := engine.Assemble(engine.AssemblyDeps{Mongo: mongo, JetStream: js, Access: entity.NewManagerAccess(entity.NewEntityManager()), LocalViews: publisher}, engine.AssemblyConfig{
		Mongo: engine.MongoStoreConfig{DefaultDatabase: controlDB, Databases: dbMap}, WAL: nestwal.DefaultOptions(t.TempDir()),
		Outbox:       engine.OutboxWorkerOptions{Owner: name, PollInterval: 10 * time.Millisecond},
		EffectPrefix: effectPrefix, EffectStream: fnats.JetStreamConfig{Name: effectStream, Subjects: []string{effectPrefix + ".>"}, Storage: fnats.JetStreamStorageMemory, MaxAge: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := asm.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := asm.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	})
	// effects 流归本用例；通过同一个真实 JetStream 客户端删除，不能清其他流。
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := deleteLocalViewEffectStream(cleanup, env.url, effectStream); err != nil {
			t.Error(err)
		}
	})
	makeRecord := func(seq byte, version uint64, value string, deleted bool) coredata.CommitRecord {
		record := localViewRecord(t, seq, version, value, deleted)
		record.Mutations[0].Key.Database = dataDB
		change, err := coredata.DecodeLocalViews(record.Effects[0].Payload)
		if err != nil {
			t.Fatal(err)
		}
		change.Document = record.Mutations[0].Key
		record.Effects[0].Payload, err = json.Marshal(change)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	first := makeRecord(41, 0, "first", false)
	change, _ := coredata.DecodeLocalViews(first.Effects[0].Payload)
	key := change.Snapshots[0].Key
	b27DeleteKeys(t, redis, l2Prefix+":"+remoteSnapshotL2Key(key))
	commit := func(record coredata.CommitRecord) {
		ticket, err := asm.Runtime().Projector.CommitSystem(ctx, record)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-ticket.Done():
			if err := ticket.Err(); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	commit(first)
	if got, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadMonotonic, 1); err != nil || !found || got.StateVersion != 1 {
		t.Fatalf("cold read found=%v version=%d err=%v", found, got.StateVersion, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !owner.interests.interested(key) || owner.interests.consumerLeases(8502) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("reader interest did not reach owner")
		}
		time.Sleep(10 * time.Millisecond)
	}
	commit(makeRecord(42, 1, "second", false))
	// 旧版本仍处于 L1 陈旧上限内；Cached 读到 v2 证明真实 JetStream 推送到了独立 reader。
	deadline = time.Now().Add(10 * time.Second)
	for {
		got, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadCached, 0)
		if err != nil {
			t.Fatal(err)
		}
		if found && got.StateVersion == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("view push did not reach reader")
		}
		time.Sleep(10 * time.Millisecond)
	}
	commit(makeRecord(43, 2, "", true))
	deadline = time.Now().Add(10 * time.Second)
	for {
		_, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadCached, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("delete push did not reach reader")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("authority delete found=%v err=%v", found, err)
	}
	if err := publisher.PublishLocalViews(ctx, change); err != nil {
		t.Fatal(err)
	}
	if _, found, err := l2.Get(ctx, key); err != nil || found {
		t.Fatalf("delayed old update resurrected view found=%v err=%v", found, err)
	}
	t.Log("ordinary DAO -> file WAL -> real cross-database Mongo transaction/outbox -> Redis L2 -> JetStream -> independent read-only Mirror; delete and delayed replay passed")
}

func deleteLocalViewEffectStream(ctx context.Context, url, stream string) error {
	nc, err := gonats.Connect(url, gonats.Timeout(2*time.Second))
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := gojs.New(nc)
	if err != nil {
		return err
	}
	return js.DeleteStream(ctx, stream)
}
