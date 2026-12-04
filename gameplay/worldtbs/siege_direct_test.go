package worldtbs_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// This package does not run parallel tests; bothGraphs selects config().
var directSiege bool

func bothGraphs(t *testing.T, f func(*testing.T)) {
	t.Helper()
	for _, direct := range []bool{false, true} {
		name := "default"
		if direct {
			name = "direct-siege"
		}
		t.Run(name, func(t *testing.T) { directSiege = direct; defer func() { directSiege = false }(); f(t) })
	}
}

// The first city may publish independently, but no source may publish until
// every target has folded. Close preserves that prefix and fences the plan.
func TestSiegeSourceWaitsForAllCitiesAcrossClose(t *testing.T) {
	bothGraphs(t, func(t *testing.T) {
		us := []tb.Unit{unit(1, 1, 1, 20, 4), unit(2, 2, 2, 10, 0), unit(3, 3, 2, 10, 0)}
		us[1].City, us[2].City = true, true
		us[2].Counter = 8
		a, b := order(1, tb.Siege, 1, 2), order(2, tb.Siege, 1, 3)
		b.Slot = 2
		p := tb.Plan{ID: "multi-city-cancel", Round: 1, Members: members(us), Orders: []tb.Order{a, b}}
		p.Members[0].MoveTo = 9
		entered := make(chan struct{})
		e, st := start(t, us, 3, func(ctx context.Context, q tb.Task) (tb.Hit, error) {
			if q.Key.Line == 2 {
				close(entered)
				<-ctx.Done()
				return tb.Hit{}, ctx.Err()
			}
			return tb.DefaultCompute(ctx, q)
		})
		r := submit(t, e, p)
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("second city never started")
		}
		for until := time.Now().Add(4 * time.Second); state(t, st, 2).Round != 1; time.Sleep(time.Millisecond) {
			if time.Now().After(until) {
				t.Fatal("first city not independently published")
			}
		}
		if state(t, st, 1) != us[0] {
			t.Fatal("source published before all target folds")
		}
		e.Close()
		if _, err := r.Wait(t.Context()); !errors.Is(err, tb.ErrEngineClosed) {
			t.Fatal(err)
		}
		if rows, ok := st.Results(p.ID); ok || len(rows) != 0 {
			t.Fatal("abandoned execution retained", rows)
		}
		if state(t, st, 2).HP != 6 || state(t, st, 1) != us[0] || state(t, st, 3) != us[2] {
			t.Fatal("close changed accepted prefix")
		}
		next, err := tb.NewEngine(config(2, nil), st)
		if err != nil {
			t.Fatal(err)
		}
		defer next.Close()
		if _, err := next.Submit(t.Context(), p); !errors.Is(err, tb.ErrBattleEnded) {
			t.Fatal("old encounter resumed", err)
		}
	})
}

func TestSiegeSharedShieldPriorPhaseAndHandoff(t *testing.T) {
	bothGraphs(t, func(t *testing.T) {
		us := []tb.Unit{unit(1, 1, 1, 20, 6), unit(2, 2, 2, 30, 0), unit(3, 3, 2, 20, 4)}
		us[0].Shield, us[0].Counter = 2, 3
		us[1].City, us[1].Shield = true, 5
		a, b := order(9, tb.Siege, 1, 2), order(7, tb.Siege, 1, 2)
		b.Slot = 2
		p := tb.Plan{ID: "shared-siege", Round: 3, Members: members(us), Orders: []tb.Order{a, b, order(4, tb.Intercept, 3, 1)}}
		p.Members[0].MoveTo = 8
		e, _ := start(t, us, 3, nil)
		got := wait(t, submit(t, e, p))
		if got[0].Unit.HP != 18 || got[0].Unit.Zone != 8 || got[1].Unit.HP != 23 || got[2].Unit.HP != 17 {
			t.Fatal("lost prior phase, shared pool, counter or handoff", got)
		}
	})
}

// Every nonempty old receipt subset is rejected rather than resumed. Empty
// fresh computation still matches the independent oracle and both graph modes.
func TestSiegeReceiptSubsetsCannotResume(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 55, 7), unit(2, 2, 2, 50, 9), unit(3, 3, 3, 60, 0), unit(4, 4, 3, 65, 0)}
	for i := range us {
		us[i].Actions, us[i].Shield, us[i].Counter = 4, 3, 2
	}
	us[2].City, us[3].City = true, true
	p := tb.Plan{ID: "siege-receipt-masks", Round: 4, Members: members(us), Orders: []tb.Order{order(1, tb.Intercept, 2, 1), order(2, tb.Clash, 1, 2), order(3, tb.Siege, 1, 3), order(4, tb.Siege, 1, 4), order(5, tb.Siege, 1, 3), order(6, tb.Siege, 2, 3)}}
	p.Orders[2].Slot, p.Orders[3].Slot, p.Orders[4].Slot, p.Orders[5].Slot = 2, 3, 4, 2
	p.Members[0].MoveTo = 9
	gold, _ := start(t, us, 1, nil)
	want := wait(t, submit(t, gold, p))
	oracle := serialOracle(us, p)
	for _, row := range want {
		if row.Unit != oracle[row.Unit.ID] {
			t.Fatal("independent phase oracle differs", row)
		}
	}
	bothGraphs(t, func(t *testing.T) {
		for mask := 0; mask < 1<<len(want); mask++ {
			s, err := tb.NewMemoryStore(us)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Begin(p); err != nil {
				t.Fatal(err)
			}
			before := append([]tb.Unit(nil), us...)
			for i, row := range want {
				if mask&(1<<i) != 0 {
					if err = s.Commit(p.ID, row); err != nil {
						t.Fatal(err)
					}
					before[i] = row.Unit
				}
			}
			var calls atomic.Int32
			e, err := tb.NewEngine(config(3, func(ctx context.Context, q tb.Task) (tb.Hit, error) { calls.Add(1); return tb.DefaultCompute(ctx, q) }), s)
			if err != nil {
				t.Fatal(err)
			}
			run, err := e.Submit(t.Context(), p)
			if mask == 0 {
				if err != nil {
					t.Fatal(err)
				}
				if got := wait(t, run); !reflect.DeepEqual(got, want) {
					t.Fatal("fresh graph differs", got)
				}
			} else {
				if err == nil || run != nil || calls.Load() != 0 {
					t.Fatalf("old subset %04b resumed: %v", mask, err)
				}
				for _, u := range before {
					if got, _ := s.Lookup(u.ID); got != u {
						t.Fatal("rejection changed accepted prefix", mask, u, got)
					}
				}
			}
			e.Close()
			if s.ActivePlans() != 0 {
				t.Fatal("execution not released")
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
