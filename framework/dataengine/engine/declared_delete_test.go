package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	corenest "github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// 253/254 与同包仓储、卸载、旧显式伴生的 239～252 分开，注册跨 -count 重跑只执行一次。
const (
	declaredDeletePrincipalKind entity.EntityKind = 253
	declaredDeleteChildKind     entity.EntityKind = 254
)

type declaredDeletePrincipal struct{ *deleteTestEntity }
type declaredDeleteChild struct {
	*deleteTestEntity
	fail error
}

func (e *declaredDeleteChild) PrepareDelete(tx *corenest.RollbackTx) error {
	if err := e.deleteTestEntity.PrepareDelete(tx); err != nil {
		return err
	}
	return e.fail
}

var declaredDeleteKindsOnce sync.Once

func declaredDeleteFixture(t *testing.T) (*entity.EntityManager, *declaredDeletePrincipal, *declaredDeleteChild, *corenest.NestMgr, *deleteRecordingCommitter) {
	t.Helper()
	declaredDeleteKindsOnce.Do(func() {
		entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Category: entity.EntityCategoryOther, Kind: declaredDeletePrincipalKind,
			DaoBuilders: []entity.DaoBuilderFunc{func() entity.DaoInterface { return &unloadHeroDAO{} }},
			Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
				return &declaredDeletePrincipal{&deleteTestEntity{EntityBase: entity.NewEntityBaseWithMutex(p.Id, p.Category, false, p.Mutex, p.Kind)}}, nil
			},
		})
		entity.RegisterEntityBuilder(&entity.EntityBuilderParam{Category: entity.EntityCategoryOther, Kind: declaredDeleteChildKind,
			DaoBuilders: []entity.DaoBuilderFunc{func() entity.DaoInterface { return &unloadHeroDAO{} }},
			Builder: func(p *entity.EntityCreateParam) (entity.IThreadSafeEntity, error) {
				return &declaredDeleteChild{deleteTestEntity: &deleteTestEntity{EntityBase: entity.NewEntityBaseWithMutex(p.Id, p.Category, false, p.Mutex, p.Kind)}}, nil
			},
		})
		if err := entity.RegisterCompanionKind[*declaredDeletePrincipal, *declaredDeleteChild](declaredDeletePrincipalKind, declaredDeleteChildKind); err != nil {
			panic(err)
		}
		if err := entity.RegisterDeclaredCompanion(declaredDeletePrincipalKind, declaredDeleteChildKind); err != nil {
			panic(err)
		}
	})
	manager := entity.NewEntityManager()
	p, err := manager.Create(&entity.EntityCreateParam{IsCreate: true, Kind: declaredDeletePrincipalKind, UniqueID: 7091})
	if err != nil {
		t.Fatal(err)
	}
	childID, err := entity.CompanionID(p.ID(), declaredDeleteChildKind)
	if err != nil {
		t.Fatal(err)
	}
	child := manager.Get(childID).(*declaredDeleteChild)
	access := entity.NewManagerAccess(manager)
	runtime := &Runtime{Projector: &Projector{}, access: access}
	unregister, err := access.RegisterDeleteAdmitter(runtime.admitEntityDelete)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unregister)
	committer := &deleteRecordingCommitter{}
	n := corenest.NewEngine(corenest.NestOptionWithGetter(access), corenest.NestOptionWithTransactionCommitter(committer), corenest.NestOptionWithWorkerPools(corenest.WorkerPoolConfig{Workers: 1, QueueCap: 16}, corenest.WorkerPoolConfig{}, corenest.WorkerPoolConfig{}))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := n.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return manager, p.(*declaredDeletePrincipal), child, n, committer
}

func TestDeclaredDeleteUsesOneTransactionForWholeAggregate(t *testing.T) {
	m, p, c, n, committer := declaredDeleteFixture(t)
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(t.Context(), c, 1, true); !errors.Is(err, entity.ErrDeclaredCompanionDelete) {
		t.Fatalf("child deletion: %v", err)
	}
	if err := m.Destroy(t.Context(), p, 1, true); err != nil {
		t.Fatal(err)
	}
	if m.Get(p.ID()) != nil || m.Get(c.ID()) != nil || !p.IsRemoved() || !c.IsRemoved() {
		t.Fatal("aggregate still live after accepted deletion")
	}
	if len(committer.records) != 1 || len(committer.records[0].Mutations) != 2 || committer.records[0].Durability != coredata.DurabilityStrict {
		t.Fatalf("not one strict delete: %+v", committer.records)
	}
	for _, mutation := range committer.records[0].Mutations {
		if mutation.Kind != coredata.MutationDelete {
			t.Fatalf("not a tombstone: %+v", mutation)
		}
	}
}

func TestDeclaredDeleteCannotCommitHalfWhenBusinessSwallowsFailure(t *testing.T) {
	m, p, c, n, committer := declaredDeleteFixture(t)
	failure := errors.New("child prepare rejected after registering its mutation")
	c.fail = failure
	name := corenest.NewHandlerName("swallow-declared-delete-failure")
	if err := n.RegisterHandlerWithMeta(name, func(_ []entity.IThreadSafeEntity, _ []any, _ ...corenest.HandlerOption) (any, error) {
		if err := m.Destroy(context.Background(), p, 1, true); !errors.Is(err, failure) {
			return nil, errors.New("did not hit child failure")
		}
		return nil, nil
	}, corenest.HandlerMeta{Rollback: corenest.RollbackUndo, Durability: corenest.DurabilityStrict}); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Request(t.Context(), name, p.ID(), nil); !errors.Is(err, failure) {
		t.Fatalf("swallowed failure committed: %v", err)
	}
	if len(committer.records) != 0 || m.Get(p.ID()) != p || m.Get(c.ID()) != c {
		t.Fatal("partial deletion escaped failed transaction")
	}
	if !m.DeclaredCompanionsReady(p.ID()) {
		t.Fatal("rollback damaged fixed relation")
	}
}

func TestDeclaredDeleteRefusesOldInstanceAndRebindsAfterShutdown(t *testing.T) {
	m, p, _, n, committer := declaredDeleteFixture(t)
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(t.Context(), p, 1, true); err != nil {
		t.Fatal(err)
	}
	newValue, err := m.Create(&entity.EntityCreateParam{IsCreate: true, Kind: declaredDeletePrincipalKind, UniqueID: 7091})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(t.Context(), p, 1, true); !errors.Is(err, entity.ErrEntityNotManaged) && !errors.Is(err, entity.ErrEntityRemoved) {
		t.Fatalf("old pointer delete: %v", err)
	}
	if m.Get(newValue.ID()) != newValue || len(committer.records) != 1 {
		t.Fatal("old pointer deleted new incarnation")
	}
	if err := n.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(t.Context(), newValue, 1, true); !errors.Is(err, entity.ErrDeclaredDeleteDispatcher) {
		t.Fatalf("stopped dispatcher remained bound: %v", err)
	}
}

func TestDeclaredDeleteObserverDoesNotOwnWriterDispatcher(t *testing.T) {
	for _, observerFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("observer_first_%t", observerFirst), func(t *testing.T) {
			m, p, _, writer, committer := declaredDeleteFixture(t)
			observer := corenest.NewEngine(corenest.NestOptionWithGetter(entity.NewManagerAccess(m)))
			t.Cleanup(func() {
				if err := observer.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			if observerFirst {
				if err := observer.Start(); err != nil {
					t.Fatal(err)
				}
				if err := writer.Start(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := writer.Start(); err != nil {
					t.Fatal(err)
				}
				if err := observer.Start(); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Destroy(t.Context(), p, 1, true); err != nil {
				t.Fatal(err)
			}
			if len(committer.records) != 1 {
				t.Fatal("observer stole durable deletion")
			}
		})
	}
}
