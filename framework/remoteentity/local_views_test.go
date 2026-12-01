package remoteentity

import (
	"context"
	"errors"
	"testing"
	"time"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 230 未被本包其他测试使用；普通 local kind，明确不能依赖 Remote grant。
const localViewTestKind entity.EntityKind = 230

type localViewTestDAO struct{ value string }

func (*localViewTestDAO) RemoteViewDefinitions(entity.EntityKind) []entity.RemoteDAOViewDefinition {
	return []entity.RemoteDAOViewDefinition{{Scope: 11, Schema: 12}}
}
func (d *localViewTestDAO) BuildRemoteViews(id int64, kind entity.EntityKind, mask uint64) ([]entity.RemoteSnapshotRecord, error) {
	if mask&1 == 0 {
		return nil, nil
	}
	data, err := bson.Marshal(bson.M{"value": d.value})
	return []entity.RemoteSnapshotRecord{{Key: entity.RemoteSnapshotKey{EntityID: id, Kind: kind, Scope: 11}, Schema: 12, Codec: 1, Full: true, Data: data, Checksum: entity.RemoteSnapshotChecksum(data)}}, err
}

func localViewRecord(t *testing.T, sequence byte, expected uint64, value string, deleted bool) coredata.CommitRecord {
	t.Helper()
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: localViewTestKind, Category: 1})
	id, err := entity.BuildEntityID(58001, localViewTestKind)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := bson.Marshal(bson.M{"_id": id, "value": value})
	mutation := coredata.Mutation{Key: coredata.DocumentKey{Database: "game", Resource: "local_players", ID: id}, Kind: coredata.MutationPut, ExpectedVersion: expected, NextVersion: expected + 1, Mask: 1, Schema: 1, Codec: "bson-v2", Data: data}
	if deleted {
		mutation.Kind, mutation.Data = coredata.MutationDelete, nil
	}
	effect, changed, err := coredata.FreezeLocalViews(&localViewTestDAO{value: value}, mutation)
	if err != nil || !changed {
		t.Fatalf("freeze changed=%v err=%v", changed, err)
	}
	record := coredata.CommitRecord{Durability: coredata.DurabilityStrict, Mutations: []coredata.Mutation{mutation}}
	record.ID[15] = sequence
	effect.ID = record.ID.String() + ":view"
	record.Effects = []coredata.Effect{effect}
	return record
}

func TestLocalDAOViewWALReplayMirrorAndDeletion(t *testing.T) {
	ctx := context.Background()
	mongo := newRemoteMongoFake()
	mapConfig, _, err := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := engine.NewMongoStore(mongo, engine.MongoStoreConfig{DefaultDatabase: "game", Databases: mapConfig})
	if err != nil {
		t.Fatal(err)
	}
	loader := NewMongoSnapshotLoader(mongo, "control")
	l2 := NewSnapshotL2Store(newSnapshotRedisFake(), time.Minute)
	owner, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: l2, Loader: loader, ConsumerSID: 801})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: l2, Loader: loader, ConsumerSID: 802})
	if err != nil {
		t.Fatal(err)
	}
	bus := newLoopbackBus()
	for _, client := range []*SnapshotClient{owner, reader} {
		if err := client.Start(bus); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Stop(ctx) })
	}
	publisher, err := NewLocalViewPublisher(mongo, "control", owner)
	if err != nil {
		t.Fatal(err)
	}
	store.SetLocalViews(publisher)
	record := localViewRecord(t, 1, 0, "first", false)
	change, _ := coredata.DecodeLocalViews(record.Effects[0].Payload)
	key := change.Snapshots[0].Key
	if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("uncommitted view visible found=%v err=%v", found, err)
	}
	// 真实文件 WAL 关闭重开；恢复不依赖活 DAO、原进程缓存或 Remote 所有权。
	opts := nestwal.DefaultOptions(t.TempDir())
	wal, err := nestwal.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wal.Append(ctx, record); err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wal, err = nestwal.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := wal.Replay(ctx, func(_ nest.CommitFence, restored nest.CommitRecord) error { record = restored; return nil }); err != nil {
		t.Fatal(err)
	}
	projector, err := engine.NewProjector(wal, store, engine.ProjectorOptions{ManualReplay: true, CloseWAL: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = projector.Close(ctx) })
	if err := projector.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	// 权威落地后，另一个只读客户端即使尚未收到推送也能冷读。
	got, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadMonotonic, 1)
	if err != nil || !found || got.StateVersion != 1 {
		t.Fatalf("cold read found=%v version=%d err=%v", found, got.StateVersion, err)
	}
	outbox, err := engine.NewMongoOutboxStore(store)
	if err != nil {
		t.Fatal(err)
	}
	items, err := outbox.Claim(ctx, "test", time.Now(), 10, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("pending reliable publication=%d err=%v", len(items), err)
	}
	if err := publisher.PublishLocalViews(ctx, change); err != nil {
		t.Fatal(err)
	}
	// 事务 marker 的幂等重放不会再次改写权威视图。
	if err := store.Project(ctx, record); err != nil {
		t.Fatal(err)
	}
	second := localViewRecord(t, 2, 1, "second", false)
	if err := store.Project(ctx, second); err != nil {
		t.Fatal(err)
	}
	newer, _ := coredata.DecodeLocalViews(second.Effects[0].Payload)
	if err := publisher.PublishLocalViews(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := publisher.PublishLocalViews(ctx, change); err != nil {
		t.Fatal(err)
	}
	got, found, err = reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadMonotonic, 2)
	if err != nil || !found || got.StateVersion != 2 {
		t.Fatalf("reordered publication found=%v version=%d err=%v", found, got.StateVersion, err)
	}
	deleted := localViewRecord(t, 3, 2, "", true)
	if err := store.Project(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	tombstone, _ := coredata.DecodeLocalViews(deleted.Effects[0].Payload)
	if err := publisher.PublishLocalViews(ctx, tombstone); err != nil {
		t.Fatal(err)
	}
	if err := publisher.PublishLocalViews(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("deleted authority resurrected found=%v err=%v", found, err)
	}
	if _, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("deleted mirror resurrected found=%v err=%v", found, err)
	}
	// 模拟缓存全失（包含墓碑 TTL 已过）：持久 outbox 的旧记录仍不能复活权威已删除的视图。
	emptyL2 := NewSnapshotL2Store(newSnapshotRedisFake(), time.Minute)
	restarted, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: emptyL2, Loader: loader, ConsumerSID: 804})
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Start(newLoopbackBus()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Stop(ctx) })
	restartedPublisher, err := NewLocalViewPublisher(mongo, "control", restarted)
	if err != nil {
		t.Fatal(err)
	}
	if err := restartedPublisher.PublishLocalViews(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if _, found, err := emptyL2.Get(ctx, key); err != nil || found {
		t.Fatalf("expired tombstone replay found=%v err=%v", found, err)
	}
	if entity.GetEntityKindRemotePolicy(localViewTestKind).RemoteManaged() {
		t.Fatal("local view publishing changed entity ownership")
	}
}

func TestLocalDAOViewProjectionFailureIsAtomic(t *testing.T) {
	ctx := context.Background()
	mongo := newRemoteMongoFake()
	databases, _, _ := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{})
	store, err := engine.NewMongoStore(mongo, engine.MongoStoreConfig{DefaultDatabase: "game", Databases: databases})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := NewSnapshotClient(nil, SnapshotClientDeps{ConsumerSID: 803})
	t.Cleanup(func() { _ = client.Stop(ctx) })
	publisher, _ := NewLocalViewPublisher(mongo, "control", client)
	store.SetLocalViews(failAfterStageViews{LocalViewPublisher: publisher})
	record := localViewRecord(t, 11, 0, "rolled back", false)
	// 视图写入后注入失败；同一 Mongo 会话必须一起回滚 DAO、快照和 outbox。
	if err := store.Project(ctx, record); err == nil {
		t.Fatal("failed view staging succeeded")
	}
	change, _ := coredata.DecodeLocalViews(record.Effects[0].Payload)
	if _, found, err := NewMongoSnapshotLoader(mongo, "control")(ctx, change.Snapshots[0].Key, entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("rejected view found=%v err=%v", found, err)
	}
	var dao bson.M
	if err := mongo.Collection("game", "local_players").FindOne(ctx, bson.M{"_id": change.Document.ID}, &dao); !errors.Is(err, fmongo.ErrNotFound) {
		t.Fatalf("rejected DAO persisted: %v", err)
	}
	var outbox []bson.M
	if err := mongo.Collection("game", engine.OutboxCollection).Find(ctx, bson.M{}, &outbox); err != nil || len(outbox) != 0 {
		t.Fatalf("rejected outbox=%v err=%v", outbox, err)
	}
}

type failAfterStageViews struct{ coredata.LocalViewPublisher }

func (p failAfterStageViews) StageLocalViews(ctx context.Context, change coredata.LocalViewChange) error {
	if err := p.LocalViewPublisher.StageLocalViews(ctx, change); err != nil {
		return err
	}
	return errors.New("injected failure after snapshot write")
}
