package remoteentity

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 本用例使用正式 Runtime、文件 WAL、Nest 与 Remote Manager；只有外部 Mongo/Redis/总线是替身。
// 231/232 与同包其他注册类型分开，覆盖普通主体和 managed 伴生混合删档。
const (
	mixedDeleteParentKind entity.EntityKind = 231
	mixedDeleteChildKind  entity.EntityKind = 232
)

type mixedDeleteDAO struct {
	id      int64
	tracker coredata.Tracker
}

func (d *mixedDeleteDAO) Id() int64                            { return d.id }
func (d *mixedDeleteDAO) SetId(id int64)                       { d.id = id }
func (*mixedDeleteDAO) DbName() string                         { return "mixed_game" }
func (*mixedDeleteDAO) CollName() string                       { return "mixed_state" }
func (d *mixedDeleteDAO) Dirty() entity.IDirty                 { return &d.tracker }
func (d *mixedDeleteDAO) CleanDirty()                          { d.tracker.SelfClean() }
func (d *mixedDeleteDAO) DirtyTracker() *coredata.Tracker      { return &d.tracker }
func (d *mixedDeleteDAO) BindAggregate(a *entity.DaoAggregate) { d.tracker.BindAggregate(a) }
func (*mixedDeleteDAO) SchemaVersion() uint32                  { return 1 }
func (d *mixedDeleteDAO) RestorePersisted(_ []byte, _ uint32, version uint64) error {
	d.tracker.SetVersion(version)
	return nil
}
func (d *mixedDeleteDAO) CaptureRollback(tx *nest.RollbackTx) error {
	snapshot := d.tracker.Snapshot()
	tx.DeferRollback(func() error { d.tracker.Restore(snapshot); return nil })
	return nil
}
func (d *mixedDeleteDAO) PrepareMutation(change nest.PersistChange) (coredata.Mutation, error) {
	m := coredata.Mutation{Key: coredata.DocumentKey{Database: d.DbName(), Resource: d.CollName(), ID: d.id}, Kind: coredata.MutationPut, ExpectedVersion: d.tracker.Version(), NextVersion: d.tracker.Version() + 1, Mask: change.Mask, Schema: 1, Codec: "bson-v2"}
	if change.Delete {
		m.Kind = coredata.MutationDelete
	} else {
		m.Data, _ = bson.Marshal(bson.M{"_id": d.id, "value": "visible"})
	}
	return m, nil
}
func (d *mixedDeleteDAO) AcceptMutation(m coredata.Mutation) error {
	return d.tracker.AcceptVersion(m.ExpectedVersion, m.NextVersion)
}
func (*mixedDeleteDAO) RemoteViewDefinitions(entity.EntityKind) []entity.RemoteDAOViewDefinition {
	return []entity.RemoteDAOViewDefinition{{Scope: 41, Schema: 42}}
}
func (d *mixedDeleteDAO) BuildRemoteViews(id int64, kind entity.EntityKind, _ uint64) ([]entity.RemoteSnapshotRecord, error) {
	data, _ := bson.Marshal(bson.M{"value": "visible"})
	return []entity.RemoteSnapshotRecord{{Key: entity.RemoteSnapshotKey{EntityID: id, Kind: kind, Scope: 41}, Schema: 42, Codec: 1, Full: true, Data: data, Checksum: entity.RemoteSnapshotChecksum(data)}}, nil
}

type mixedDeleteParent struct {
	*entity.EntityBase
	dao    *mixedDeleteDAO
	reject atomic.Bool
}

func (p *mixedDeleteParent) Base() *entity.EntityBase              { return p.EntityBase }
func (p *mixedDeleteParent) RangeDao(fn func(entity.DaoInterface)) { fn(p.dao) }
func (p *mixedDeleteParent) PrepareDelete(tx *nest.RollbackTx) error {
	if p.reject.Load() {
		return errors.New("mixed delete deliberately rejected")
	}
	return tx.MarkPersistDelete(p.dao)
}

type mixedDeleteChild struct {
	entity.RemoteEntityBase
	dao           *mixedDeleteDAO
	initialCommit entity.RemoteCommit
}

func (c *mixedDeleteChild) Base() *entity.EntityBase              { return &c.EntityBase }
func (c *mixedDeleteChild) RangeDao(fn func(entity.DaoInterface)) { fn(c.dao) }
func (c *mixedDeleteChild) OnDataChange([]byte, int64)            {}
func (c *mixedDeleteChild) HasRemoteCommitLocked(o entity.RemoteTransactionOutcome) bool {
	if o.DeleteIntents != nil && o.DeleteIntents.RemoteDeleteRequested(c.ID()) {
		return true
	}
	if o.PersistChanges == nil {
		return false
	}
	_, ok := o.PersistChanges.RemotePersistChangeFor(c.dao)
	return ok
}
func (c *mixedDeleteChild) BuildRemoteCommitLocked(lease entity.RemoteWriteLease, o entity.RemoteTransactionOutcome) (entity.RemoteCommit, error) {
	commit := entity.RemoteCommit{TransactionID: o.TransactionID, EntityID: c.ID(), Kind: c.GetEntityKind(), BaseVersion: lease.BaseVersion, NextVersion: lease.BaseVersion + 1, MarkerEpoch: lease.MarkerEpoch, LockFence: lease.LockFence, RouteEpoch: lease.RouteEpoch, Schema: 1, Codec: 1}
	if o.DeleteIntents != nil && o.DeleteIntents.RemoteDeleteRequested(c.ID()) {
		if o.PersistChanges != nil {
			_, _ = o.PersistChanges.RemotePersistChangeFor(c.dao)
		}
		commit.Delete = true
		commit.Deletes = []entity.RemoteDataDelete{{Database: c.dao.DbName(), Collection: c.dao.CollName(), ID: c.ID()}}
		commit.Invalidations = entity.RemoteDAOViewKeys(c.dao, c.ID(), c.GetEntityKind())
		return commit, nil
	}
	change, ok := o.PersistChanges.RemotePersistChangeFor(c.dao)
	if !ok {
		return entity.RemoteCommit{}, errors.New("missing managed DAO change")
	}
	m, err := c.dao.PrepareMutation(nest.PersistChange{Mask: change.Mask})
	if err != nil {
		return commit, err
	}
	commit.Mutations = []entity.RemoteDataMutation{{Database: c.dao.DbName(), Collection: c.dao.CollName(), ID: c.ID(), Version: lease.BaseVersion + 1, Mask: change.Mask, Data: m.Data}}
	commit.Snapshots, err = entity.BuildRemoteDAOViews(c.dao, c.ID(), c.GetEntityKind(), change.Mask)
	for i := range commit.Snapshots {
		s := &commit.Snapshots[i]
		s.StateVersion, s.BaseVersion = commit.NextVersion, commit.BaseVersion
		s.MarkerEpoch, s.RouteEpoch = commit.MarkerEpoch, commit.RouteEpoch
	}
	if c.initialCommit.EntityID == 0 {
		c.initialCommit = commit.Clone()
	}
	return commit, err
}
func (c *mixedDeleteChild) AcknowledgeRemoteCommit(commit entity.RemoteCommit) error {
	return c.dao.tracker.AdvanceVersion(commit.NextVersion)
}
func (*mixedDeleteChild) RollbackRemoteCommit(entity.RemoteCommit) {}

var registerMixedDelete = sync.OnceFunc(func() {
	entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Kind: mixedDeleteParentKind, Category: entity.EntityCategoryPlayer,
		DaoBuilders: []entity.DaoBuilderFunc{func() entity.DaoInterface { return &mixedDeleteDAO{} }},
		Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
			return &mixedDeleteParent{EntityBase: entity.NewEntityBaseWithMutex(p.Id, p.Category, false, p.Mutex, p.Kind), dao: p.Dao["mixed_state"].(*mixedDeleteDAO)}, nil
		},
	})
	entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Kind: mixedDeleteChildKind, Category: entity.EntityCategoryPlayerScoped, RemotePolicy: entity.RemotePolicyManaged,
		DaoBuilders: []entity.DaoBuilderFunc{func() entity.DaoInterface { return &mixedDeleteDAO{} }},
		Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
			c := &mixedDeleteChild{dao: p.Dao["mixed_state"].(*mixedDeleteDAO)}
			c.EntityBase = *entity.NewEntityBaseWithMutex(p.Id, p.Category, false, p.Mutex, p.Kind)
			return c, nil
		},
	})
	if err := entity.RegisterCompanionKind[*mixedDeleteParent, *mixedDeleteChild](mixedDeleteParentKind, mixedDeleteChildKind); err != nil {
		panic(err)
	}
	if err := entity.RegisterDeclaredCompanion(mixedDeleteParentKind, mixedDeleteChildKind); err != nil {
		panic(err)
	}
})

type mixedViewOutbox struct{ publisher coredata.LocalViewPublisher }

func (p mixedViewOutbox) Publish(ctx context.Context, item engine.OutboxItem) error {
	change, err := coredata.DecodeLocalViews(item.Effect.Payload)
	if err != nil {
		return err
	}
	return p.publisher.PublishLocalViews(ctx, change)
}

func TestDeclaredMixedDeleteUsesDurableRuntimeAndInvalidatesMirrors(t *testing.T) {
	for _, updateInHandler := range []bool{false, true} {
		name := "outside_nest"
		if updateInHandler {
			name = "update_then_delete"
		}
		t.Run(name, func(t *testing.T) { runDeclaredMixedDelete(t, updateInHandler, false) })
	}
	t.Run("first_request_deletes", func(t *testing.T) { runDeclaredMixedDelete(t, false, true) })
}

func runDeclaredMixedDelete(t *testing.T, updateInHandler, firstRequestDeletes bool) {
	registerMixedDelete()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mongo := newRemoteMongoFake()
	manager := entity.NewEntityManager()
	access := entity.NewManagerAccess(manager)
	remoteStore := NewMongoCommitter(mongo, "mixed_control", 1000, 0)
	backend, err := NewBackend(access, remoteStore)
	if err != nil {
		t.Fatal(err)
	}
	l2 := NewSnapshotL2Store(newSnapshotRedisFake(), time.Minute)
	remote := NewManager(NewVersionedLockFactory(&authorityLockRedis{unlockEvalStub: newUnlockEvalStub()}, remoteStore), DefaultConfig(), 1000, l2)
	remote.SetBackend(backend)
	remote.SetOwnershipStore(remoteStore)
	if err := remoteStore.EnsureRemoteStorage(ctx); err != nil {
		t.Fatal(err)
	}
	bus := newLoopbackBus()
	if err := remote.snapshots.Start(bus); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = remote.StopFinalizer(context.Background())
		_ = remote.snapshots.Stop(context.Background())
	})
	loader := NewMongoSnapshotLoader(mongo, "mixed_control")
	reader, err := NewSnapshotClient(nil, SnapshotClientDeps{L2: l2, Loader: loader, ConsumerSID: 1001})
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Start(bus); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Stop(context.Background()) })
	publisher, err := NewLocalViewPublisher(mongo, "mixed_control", remote.snapshots)
	if err != nil {
		t.Fatal(err)
	}
	dbMap, _, err := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := engine.NewMongoStore(mongo, engine.MongoStoreConfig{DefaultDatabase: "mixed_control", Databases: dbMap})
	if err != nil {
		t.Fatal(err)
	}
	store.SetLocalViews(publisher)
	if err := store.SetRemoteProjection(remoteStore, remote); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureInfrastructure(ctx); err != nil {
		t.Fatal(err)
	}
	wal, err := nestwal.Open(nestwal.DefaultOptions(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	outboxStore, err := engine.NewMongoOutboxStore(store)
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := engine.NewOutboxWorker(outboxStore, mixedViewOutbox{publisher}, engine.OutboxWorkerOptions{Owner: "mixed-test", PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	projector, err := engine.NewProjector(wal, store, engine.ProjectorOptions{OnEffectsStaged: outbox.Kick})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := engine.NewRuntime(store, wal, projector, outbox, access, remote, nil, engine.PipelinedRuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	options := append(runtime.NestOptions(), nest.NestOptionWithGetter(access), nest.NestOptionWithRemoteEntityManager(remote), nest.NestOptionWithWorkerPools(nest.WorkerPoolConfig{Workers: 2, QueueCap: 32}, nest.WorkerPoolConfig{}, nest.WorkerPoolConfig{}))
	n := nest.NewEngine(options...)
	initialize := nest.NewHandlerName("mixed_initialize")
	n.MustRegisterHandlerWithMeta(initialize, func(_ []entity.IThreadSafeEntity, _ []any, _ ...nest.HandlerOption) (any, error) {
		_, err := entity.GetCompanion[*mixedDeleteChild]()
		if err != nil {
			return nil, err
		}
		return nil, nil
	}, nest.HandlerMeta{Rollback: nest.RollbackUndo, Durability: nest.DurabilityStrict})
	updateDelete := nest.NewHandlerName("mixed_update_delete")
	n.MustRegisterHandlerWithMeta(updateDelete, func(es []entity.IThreadSafeEntity, _ []any, _ ...nest.HandlerOption) (any, error) {
		child, err := entity.GetCompanion[*mixedDeleteChild]()
		if err != nil {
			return nil, err
		}
		if err := nest.CurrentRollbackTx().MarkPersist(child.dao, 1); err != nil {
			return nil, err
		}
		return nil, manager.Destroy(context.Background(), es[0], 1, true)
	}, nest.HandlerMeta{Rollback: nest.RollbackUndo, Durability: nest.DurabilityStrict})
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	value, err := manager.Create(&entity.EntityCreateParam{IsCreate: true, Kind: mixedDeleteParentKind, UniqueID: 58901})
	if err != nil {
		t.Fatal(err)
	}
	parent := value.(*mixedDeleteParent)
	if firstRequestDeletes {
		// managed 子实体仍未加载；首个请求就是删档，初始化变化必须被 tombstone 认领。
		childID, _ := entity.CompanionID(parent.ID(), mixedDeleteChildKind)
		if manager.Get(childID) != nil {
			t.Fatal("managed child prepared before first Nest request")
		}
		if err := manager.Destroy(ctx, parent, 1, true); err != nil {
			t.Fatal(err)
		}
		if err := runtime.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		if manager.Get(parent.ID()) != nil || manager.Get(childID) != nil {
			t.Fatal("cold aggregate retained after deletion")
		}
		if deleted, err := remoteStore.RemoteEntityDeleted(ctx, childID); err != nil || !deleted {
			t.Fatalf("initial managed delete tombstone=%v err=%v", deleted, err)
		}
		for _, key := range []entity.RemoteSnapshotKey{{EntityID: parent.ID(), Kind: mixedDeleteParentKind, Scope: 41}, {EntityID: childID, Kind: mixedDeleteChildKind, Scope: 41}} {
			if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
				t.Fatalf("initial delete left mirror %v found=%v err=%v", key, found, err)
			}
		}
		return
	}
	if _, err := n.RequestSettled(ctx, initialize, parent.ID(), nil); err != nil {
		t.Fatal(err)
	}
	childID, _ := entity.CompanionID(parent.ID(), mixedDeleteChildKind)
	child := manager.Get(childID).(*mixedDeleteChild)
	keys := []entity.RemoteSnapshotKey{{EntityID: parent.ID(), Kind: mixedDeleteParentKind, Scope: 41}, {EntityID: childID, Kind: mixedDeleteChildKind, Scope: 41}}
	if err := runtime.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if _, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadMonotonic, 1); err != nil || !found {
			t.Fatalf("initial mirror %v found=%v err=%v", key, found, err)
		}
	}
	// 主体准备拒绝发生在伴生已登记删除意图之后；双方必须仍然存活，且不得发布删除。
	parent.reject.Store(true)
	if err := manager.Destroy(ctx, parent, 1, true); err == nil {
		t.Fatal("rejected deletion succeeded")
	}
	if manager.Get(parent.ID()) != parent || manager.Get(childID) != child {
		t.Fatal("rejected deletion removed a member")
	}
	for _, key := range keys {
		if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 1); err != nil || !found {
			t.Fatalf("rejected mirror %v found=%v err=%v", key, found, err)
		}
	}
	parent.reject.Store(false)
	if updateInHandler {
		_, err = n.RequestSettled(ctx, updateDelete, parent.ID(), nil)
	} else {
		err = manager.Destroy(ctx, parent, 1, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if manager.Get(parent.ID()) != nil || manager.Get(childID) != nil || !parent.IsRemoved() || !child.IsRemoved() {
		t.Fatal("accepted deletion retained a member")
	}
	for _, key := range keys {
		if _, found, err := loader(ctx, key, entity.RemoteReadMonotonic, 0); err != nil || found {
			t.Fatalf("deleted authority mirror %v found=%v err=%v", key, found, err)
		}
	}
	for _, key := range keys {
		for {
			_, found, err := reader.ReadRemoteSnapshot(ctx, key, entity.RemoteReadCached, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("mirror deletion not delivered", key)
			case <-time.After(time.Millisecond):
			}
		}
	}
	if _, err := access.Get(ctx, childID, entity.EntityCategoryPlayerScoped); err == nil {
		t.Fatal("deleted managed companion reloaded")
	}
	// 模拟已确认旧提交在删除后的重复应用：既不能恢复 DAO，也不能再次发布旧 Mirror。
	old, err := remoteStore.CommitStatus(ctx, child.initialCommit.TransactionID)
	if err != nil || len(old.Commits) != 1 {
		t.Fatalf("original committed record: %+v %v", old, err)
	}
	if _, err := remote.ApplyRemoteCommits(ctx, old.TransactionID, old.Commits); err != nil {
		t.Fatal(err)
	}
	if _, found, err := reader.ReadRemoteSnapshot(ctx, keys[1], entity.RemoteReadMonotonic, 0); err != nil || found {
		t.Fatalf("old managed commit resurrected mirror found=%v err=%v", found, err)
	}
	if deleted, err := remoteStore.RemoteEntityDeleted(ctx, childID); err != nil || !deleted {
		t.Fatalf("managed tombstone lost: %v %v", deleted, err)
	}
}
