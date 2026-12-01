package remoteentity

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

// 239/240 未被本包既有测试占用；不同类型避免与手工伴生 209/210 的注册角色冲突。
const declaredPlayerKind entity.EntityKind = 239
const declaredActivityKind entity.EntityKind = 240

type declaredPlayer struct{ *entity.EntityBase }

func (p *declaredPlayer) Base() *entity.EntityBase { return p.EntityBase }

type declaredActivity struct{ *companionActivity }

var declaredBuildOffBusiness atomic.Bool
var registerDeclaredFixture = sync.OnceFunc(func() {
	entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Kind: declaredPlayerKind, Category: entity.EntityCategoryPlayer, NoPersist: true, Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
		return &declaredPlayer{entity.NewEntityBaseWithMutex(p.Id, p.Category, true, p.Mutex, p.Kind)}, nil
	}})
	entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Kind: declaredActivityKind, Category: entity.EntityCategoryPlayerScoped, NoPersist: true, RemotePolicy: entity.RemotePolicyManaged, Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
		if !fctx.InBusinessWorker() {
			declaredBuildOffBusiness.Store(true)
		}
		r := &testRemoteEntity{}
		r.RemoteEntityBase.EntityBase = *entity.NewEntityBaseWithMutex(p.Id, p.Category, true, p.Mutex, p.Kind)
		r.dao = testRemoteDao{id: p.Id, dirty: &r.dirty}
		return &declaredActivity{&companionActivity{r}}, nil
	}})
	if err := entity.RegisterCompanionKind[*declaredPlayer, *declaredActivity](declaredPlayerKind, declaredActivityKind); err != nil {
		panic(err)
	}
	if err := entity.RegisterDeclaredCompanion(declaredPlayerKind, declaredActivityKind); err != nil {
		panic(err)
	}
})

func TestDeclaredManagedCompanionAutomaticallyPreparesAndRollsBack(t *testing.T) {
	registerDeclaredFixture()
	declaredBuildOffBusiness.Store(false)
	n := newWriterNodes(t, writerNodesSetup{db: newRemoteMongoFake(), database: "control", redis: &authorityLockRedis{unlockEvalStub: newUnlockEvalStub()}, kind: declaredActivityKind}, 5411, nil, 1000)[0]
	p, err := n.manager.Create(&entity.EntityCreateParam{IsCreate: true, Kind: declaredPlayerKind, UniqueID: 5411})
	if err != nil {
		t.Fatal(err)
	}
	cid, err := entity.CompanionID(p.ID(), declaredActivityKind)
	if err != nil {
		t.Fatal(err)
	}
	if n.manager.Get(cid) != nil {
		t.Fatal("managed child constructed without I/O admission")
	}
	engine := nest.NewEngine(nest.NestOptionWithGetter(n.access), nest.NestOptionWithRemoteEntityManager(n.mgr), nest.NestOptionWithWorkerPools(nest.WorkerPoolConfig{Workers: 2, QueueCap: 32}, nest.WorkerPoolConfig{}, nest.WorkerPoolConfig{}))
	write := nest.NewHandlerName("declared_companion_write")
	reject := nest.NewHandlerName("declared_companion_reject")
	failure := errors.New("business rejected")
	meta := nest.HandlerMeta{Rollback: nest.RollbackState, Durability: nest.DurabilityMemory}
	handler := func(es []entity.IThreadSafeEntity, _ []any, _ ...nest.HandlerOption) (any, error) {
		c, err := entity.GetCompanion[*declaredActivity]()
		if err != nil {
			return nil, err
		}
		want, err := entity.CompanionID(es[0].ID(), declaredActivityKind)
		if err != nil || !nest.CurrentRemoteWriteBatchContains(c.ID()) || c.UniqueID() != es[0].UniqueID() || c.ID() != want {
			return nil, errors.New("missing exact managed grant or wrong derived ID")
		}
		c.dirty.set(true)
		return nil, nil
	}
	engine.MustRegisterHandlerWithMeta(write, handler, meta)
	engine.MustRegisterHandlerWithMeta(reject, func(es []entity.IThreadSafeEntity, params []any, opts ...nest.HandlerOption) (any, error) {
		if _, err := handler(es, params, opts...); err != nil {
			return nil, err
		}
		return nil, failure
	}, meta)
	if err := engine.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Shutdown(context.Background()) })
	if _, err := engine.Request(t.Context(), reject, p.ID(), nest.NewParams()); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	c, ok := n.manager.Get(cid).(*declaredActivity)
	if !ok || c.dirty.Dirty() {
		t.Fatal("rejected handler did not roll back freshly prepared child")
	}
	if !entity.DeclaredCompanionsReady(p) {
		t.Fatal("fixed relation lost after business rollback")
	}
	// 同一个主体的首批请求同时到来：只构建一个 managed 伴生，业务仍按原 ID 顺序执行。
	second, err := n.manager.Create(&entity.EntityCreateParam{IsCreate: true, Kind: declaredPlayerKind, UniqueID: 5412})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := engine.Request(t.Context(), write, second.ID(), nest.NewParams()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n.manager.Len() != 4 || declaredBuildOffBusiness.Load() {
		t.Fatalf("duplicate companions or constructor ran outside business pool: len=%d off=%v", n.manager.Len(), declaredBuildOffBusiness.Load())
	}
}

func TestDeclaredManagedCompanionRequiresRemoteRuntimeBeforeCreation(t *testing.T) {
	registerDeclaredFixture()
	m := entity.NewEntityManager()
	p, err := m.Create(&entity.EntityCreateParam{IsCreate: true, Kind: declaredPlayerKind, UniqueID: 5415})
	if err != nil {
		t.Fatal(err)
	}
	engine := nest.NewEngine(nest.NestOptionWithGetter(entity.NewManagerAccess(m)))
	handler := nest.NewHandlerName("declared_companion_without_remote")
	engine.MustRegisterHandlerWithMeta(handler, func(_ []entity.IThreadSafeEntity, _ []any, _ ...nest.HandlerOption) (any, error) {
		t.Error("handler ran without remote runtime")
		return nil, nil
	}, nest.HandlerMeta{Rollback: nest.RollbackState, Durability: nest.DurabilityMemory})
	if err := engine.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Shutdown(context.Background()) })
	if _, err := engine.Request(t.Context(), handler, p.ID(), nest.NewParams()); !errors.Is(err, entity.ErrNoRemoteRuntime) {
		t.Fatal(err)
	}
	if m.Len() != 1 {
		t.Fatal("created managed companion before validating remote runtime")
	}
}
