package player

import (
	"context"
	"errors"
	"testing"
	"time"

	"example.com/planet/db"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nest/entitytimer"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() {
	entity.RegisterComponentFactory(compTypeLoadCheck, func(any, *entity.EntityCreateParam) (entity.ComponentInterfaceBase, error) { return &LoadCheck{}, nil })
}

// This ordinary component runs after the timer component by type number.
func (*LoadCheck) OnInitFinish(param *entity.EntityCreateParam, _ bool) error {
	return param.Param.(func() error)()
}

var destroyed int

func (*LoadCheck) OnDestroy(entity.EntityDestroyReason) { destroyed++ }

type tickQueue struct {
	nest.Client
	ids []int64
}

func (q *tickQueue) Dispatch(_ context.Context, _ nest.HandlerName, id int64, _ nest.Params, _ ...nest.SendOpt) error {
	q.ids = append(q.ids, id)
	return nil
}

type committer struct{}

func (committer) Commit(context.Context, nest.CommitRecord) error { return nil }

func TestTimerBuild(t *testing.T) {
	RegisterEntity()
	destroyed = 0
	ctx := t.Context()
	manager := entity.NewEntityManager()
	access := entity.NewManagerAccess(manager)
	q := &tickQueue{}
	d := TimerDriver
	now := time.Unix(1_800_000_000, 0)
	d.SetClock(func() time.Time { return now })
	if err := d.Bind(q, manager.Get); err != nil {
		t.Fatal(err)
	}
	id, err := entity.BuildEntityID(42, EntityKindPlayer)
	if err != nil {
		t.Fatal(err)
	}
	// Enter the same no-transaction restore path as the repository, with one saved deadline.
	load := func(due time.Time, check func() error) (entity.IThreadSafeEntity, error) {
		raw, err := bson.Marshal(bson.M{"_id": id, "timer_seed": int64(1), "timers": bson.M{
			"1": bson.M{"type": TimerTypeExample, "end_unix_milli": due.UnixMilli(), "delay_millis": int64(1000)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		dao := db.NewPlayerDao()
		if err := dao.RestorePersisted(raw, db.PlayerDaoSchemaVersion, 1); err != nil {
			t.Fatal(err)
		}
		return manager.Create(&entity.EntityCreateParam{Id: id, Kind: EntityKindPlayer,
			Dao: map[string]entity.DaoInterface{db.PlayerDaoCollection: dao}, Param: check})
	}
	refused := errors.New("later component refused initialization")
	for _, inFlight := range []bool{false, true} {
		due := now.Add(time.Second)
		owner, err := load(due, func() error {
			if got, ok := d.NextDue(); !ok || !got.Equal(due) || manager.Get(id) != nil {
				t.Fatalf("before Init failure: next due %v (%t), published %t", got, ok, manager.Get(id) != nil)
			}
			if inFlight {
				now = due
				if d.DeliverDue(ctx) != 1 || len(q.ids) != 1 || q.ids[0] != id {
					t.Fatalf("expected one admitted Tick while still loading, got %v", q.ids)
				}
				q.ids = nil // This admitted message cannot be recalled. Count only future dispatches.
			}
			return refused
		})
		if !errors.Is(err, refused) || owner != nil || manager.Get(id) != nil || destroyed != 0 {
			t.Fatalf("failed build: err %v, returned %v, published %t, destroys %d", err, owner, manager.Get(id) != nil, destroyed)
		}
		now = due
		var rounds [3]int
		for i := range rounds {
			rounds[i] = d.DeliverDue(ctx)
			now = now.Add(entitytimer.DefaultRedeliver)
		}
		if rounds != [3]int{} || len(q.ids) != 0 || d.Pending() != 0 {
			t.Fatalf("after failed build (inflight=%t), deadline and two redeliveries: deliveries %v, ids %v, pending %d", inFlight, rounds, q.ids, d.Pending())
		}
	}

	// The same ID can load successfully. A due tick while building is legitimate; process it after publication.
	owner, err := load(now, func() error {
		if manager.Get(id) != nil || d.DeliverDue(ctx) != 1 || len(q.ids) != 1 || q.ids[0] != id {
			t.Fatalf("loading owner: published %t, ticks %v", manager.Get(id) != nil, q.ids)
		}
		return nil
	})
	if err != nil || owner == nil || manager.Get(id) != owner {
		t.Fatalf("successful load: owner %v, err %v", owner, err)
	}
	mgr := nest.NewEngine(nest.NestOptionWithGetter(access), nest.NestOptionWithTransactionCommitter(committer{}))
	attempts := 0
	mgr.MustRegisterHandlerWithMeta(d.Handler(), func(es []entity.IThreadSafeEntity, _ []any, _ ...nest.HandlerOption) (any, error) {
		attempts++
		comp := es[0].(*Player).TimerComp()
		if _, present := comp.Timer(1); !present {
			return nil, errors.New("expected the saved node on both the first Tick and its retry")
		}
		if n := comp.Tick(); n != 0 {
			return nil, errors.New("the restored timer did not fire")
		}
		if attempts == 1 {
			return nil, refused
		}
		// Leave a future deadline so unload has a real index entry to cancel.
		return comp.NewTimer(time.Minute, TimerTypeExample, 0, 0, nil), nil
	}, nest.HandlerMeta{Rollback: nest.RollbackUndo, Durability: nest.DurabilityStrict})
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())
	if _, err := mgr.Request(ctx, d.Handler(), q.ids[0], nil); !errors.Is(err, refused) {
		t.Fatalf("first Tick: %v", err)
	}
	if d.DeliverDue(ctx) != 0 {
		t.Fatal("rolled-back tick retried too early")
	}
	now = now.Add(entitytimer.DefaultRedeliver)
	if d.DeliverDue(ctx) != 1 || len(q.ids) != 2 || q.ids[1] != id {
		t.Fatalf("rolled-back tick was not redelivered: %v", q.ids)
	}
	if _, err := mgr.Request(ctx, d.Handler(), q.ids[1], nil); err != nil {
		t.Fatal(err)
	}
	if due, ok := d.DueOf(owner); !ok || !due.Equal(now.Add(time.Minute)) {
		t.Fatalf("committed retry: due %v (%t)", due, ok)
	}
	if runErr := mgr.RunLocal(ctx, func() { err = access.Unload(ctx, owner) }); runErr != nil {
		t.Fatal(runErr)
	}
	if err != nil || manager.Get(id) != nil || destroyed != 1 || d.Pending() != 0 {
		t.Fatalf("unload: err %v, published %t, destroys %d, pending %d", err, manager.Get(id) != nil, destroyed, d.Pending())
	}
	now = now.Add(time.Minute)
	if d.DeliverDue(ctx) != 0 || len(q.ids) != 2 {
		t.Fatal("delivered after unload")
	}
}
