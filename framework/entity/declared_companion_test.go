package entity

import (
	"context"
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

func declaredCompanionFixture(t *testing.T) *EntityManager {
	t.Helper()
	m := companionFixture(t)
	if err := RegisterDeclaredCompanion(companionTestP, companionTestC); err != nil {
		t.Fatal(err)
	}
	return m
}

type missingDeclaredCompanionLoader struct {
	calls int
	err   error
}

func (l *missingDeclaredCompanionLoader) LoadEntity(context.Context, int64, EntityKind) (IThreadSafeEntity, error) {
	l.calls++
	return nil, l.err
}

func TestDeclaredCompanionMissingAuthorityDoesNotInventData(t *testing.T) {
	for _, failure := range []error{ErrAuthorityEntityNotFound, ErrAuthorityEntityDeleted} {
		t.Run(failure.Error(), func(t *testing.T) {
			m := declaredCompanionFixture(t)
			p := makeCompanion(t, m, EntityCreateParam{Kind: companionTestP, UniqueID: 394})
			// 该测试只验证加载失败分流；真实 DAO 水合由仓储和生成工程契约测试覆盖。
			entry := *kindEntryOf(companionTestC)
			builder := *entry.builder
			builder.NoPersist = false
			builder.DaoBuilders = []DaoBuilderFunc{func() DaoInterface { return &factoryTestDao{coll: "declared_child"} }}
			entry.builder = &builder
			kindEntries[companionTestC].Store(&entry)
			access := NewManagerAccess(m)
			loader := &missingDeclaredCompanionLoader{err: failure}
			if _, err := access.ConfigureLoader(loader); err != nil {
				t.Fatal(err)
			}
			if _, err := access.PrepareDeclaredCompanions(t.Context(), p.ID()); !errors.Is(err, failure) {
				t.Fatalf("wrong failure: %v", err)
			}
			if m.Len() != 1 || loader.calls != 1 {
				t.Fatalf("unexpected creation/load: entities=%d calls=%d", m.Len(), loader.calls)
			}
		})
	}
}

func TestDeclaredCompanionPrepareRefusesBusinessWorker(t *testing.T) {
	m := declaredCompanionFixture(t)
	p := makeCompanion(t, m, EntityCreateParam{Kind: companionTestP, UniqueID: 395})
	_, release := fctx.NewContext(fctx.WithShortWorker())
	defer release()
	if _, err := NewManagerAccess(m).PrepareDeclaredCompanions(context.Background(), p.ID()); !errors.Is(err, fctx.ErrBlockingInBusinessWorker) {
		t.Fatal(err)
	}
	if m.Len() != 1 {
		t.Fatal("business worker performed preparation")
	}
}

func TestDeclaredCompanionCreationAndIdentity(t *testing.T) {
	m := declaredCompanionFixture(t)
	p := makeCompanion(t, m, EntityCreateParam{Kind: companionTestP, UniqueID: 391, IsCreate: true})
	ids := DeclaredCompanionIDs(p.ID())
	if len(ids) != 1 {
		t.Fatal(ids)
	}
	c := m.Get(ids[0])
	if c == nil || c.UniqueID() != p.UniqueID() || c.ID() == p.ID() || DeclaredPrincipalID(c.ID()) != p.ID() {
		t.Fatalf("wrong companion: %v", c)
	}
	if !m.DeclaredCompanionsReady(p.ID()) || !m.DeclaredCompanionsReady(c.ID()) {
		t.Fatal("created relationship not attached")
	}
	withCompanionView(t, []IThreadSafeEntity{p, c}, nil, func() {
		got, err := GetCompanion[*companionTestChild]()
		if err != nil || got != c {
			t.Fatalf("got %v: %v", got, err)
		}
	})
	if err := m.DetachCompanion(c.ID()); !errors.Is(err, ErrCompanionRelation) {
		t.Fatalf("fixed relation detached: %v", err)
	}
}

func TestDeclaredCompanionFailedCreationRevokesPrincipal(t *testing.T) {
	m := declaredCompanionFixture(t)
	entry := kindEntryOf(companionTestC)
	next := *entry
	builder := *entry.builder
	failure := errors.New("child constructor failed")
	builder.Builder = func(*EntityCreateParam) (IThreadSafeEntity, error) { return nil, failure }
	next.builder = &builder
	kindEntries[companionTestC].Store(&next)
	p, err := m.Create(&EntityCreateParam{Kind: companionTestP, UniqueID: 392, IsCreate: true})
	if p != nil || !errors.Is(err, failure) || m.Len() != 0 {
		t.Fatalf("partial creation: %v %v len=%d", p, err, m.Len())
	}
}

func TestDeclaredCompanionRestoresFromDefinition(t *testing.T) {
	m := declaredCompanionFixture(t)
	// 模拟仓储先后水合的两个独立文档，没有手写 CompanionOf，也没有手工 Attach。
	p := makeCompanion(t, m, EntityCreateParam{Kind: companionTestP, UniqueID: 393})
	c := makeCompanion(t, m, EntityCreateParam{Kind: companionTestC, UniqueID: 393})
	if m.DeclaredCompanionsReady(p.ID()) {
		t.Fatal("cold declaration attached before preparation")
	}
	access := NewManagerAccess(m)
	if access.IsLoaded(p.ID()) {
		t.Fatal("partial aggregate reported ready")
	}
	if ids, err := access.PrepareDeclaredCompanions(context.Background(), c.ID()); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
	if err := access.AttachDeclaredCompanions(entitypermit.System(), c.ID(), nil); err != nil {
		t.Fatal(err)
	}
	if !m.DeclaredCompanionsReady(p.ID()) {
		t.Fatal("fixed relationship not restored")
	}
	if err := access.AttachDeclaredCompanions(entitypermit.System(), p.ID(), nil); err != nil {
		t.Fatal("non-idempotent restore", err)
	}
}
