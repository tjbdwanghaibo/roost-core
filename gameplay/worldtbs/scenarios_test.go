package worldtbs_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func unit(id tb.UnitID, z tb.ZoneID, f int32, hp, power int64) tb.Unit {
	return tb.Unit{ID: id, Zone: z, Epoch: 1, Faction: f, HP: hp, Power: power, Actions: 2}
}
func members(units []tb.Unit) []tb.Member {
	m := make([]tb.Member, len(units))
	for i, u := range units {
		m[i] = tb.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch}
	}
	return m
}
func order(id uint64, phase tb.Phase, a, b tb.UnitID) tb.Order {
	return tb.Order{Line: id, Phase: phase, Slot: 1, Source: a, Target: b}
}
func config(n int, fn tb.Compute) tb.Config {
	return tb.Config{RuleID: tb.DefaultRuleID, ZoneWorkers: n, ComputeWorkers: n, MaxActive: 8, MaxAttempts: 2, Compute: fn, DirectSiegeCommit: directSiege}
}
func start(t *testing.T, us []tb.Unit, n int, fn tb.Compute) (*tb.Engine, *tb.MemoryStore) {
	t.Helper()
	s, err := tb.NewMemoryStore(us)
	if err != nil {
		t.Fatal(err)
	}
	e, err := tb.NewEngine(config(n, fn), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e, s
}
func submit(t *testing.T, e *tb.Engine, p tb.Plan) *tb.Run {
	t.Helper()
	r, err := e.Submit(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func wait(t *testing.T, r *tb.Run) []tb.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	v, err := r.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func state(t *testing.T, s tb.SnapshotStore, id tb.UnitID) tb.Unit {
	t.Helper()
	u, ok := s.Lookup(id)
	if !ok {
		t.Fatalf("unit %d missing", id)
	}
	return u
}
func facts(all []tb.Outcome, k string) []tb.Fact {
	var a []tb.Fact
	for _, s := range all {
		for _, f := range s.Facts {
			if f.Kind == k {
				a = append(a, f)
			}
		}
	}
	return a
}

// An observed overlap, not an inference from elapsed time. Both fights cross the SAME pair
// of zones; a scheduler serializing everything that crosses a boundary would deadlock here.
func TestTwoIndependentBorderFightsActuallyComputeConcurrently(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 20, 8), unit(2, 2, 2, 20, 4), unit(3, 1, 1, 20, 6), unit(4, 2, 2, 20, 3)}
	entered := make(chan uint64, 2)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	e, s := start(t, us, 2, func(ctx context.Context, k tb.Task) (tb.Hit, error) {
		entered <- k.Key.Line
		select {
		case <-release:
		case <-ctx.Done():
			return tb.Hit{}, ctx.Err()
		}
		return tb.DefaultCompute(ctx, k)
	})
	defer unblock()
	p := tb.Plan{ID: "two-border-fights", Round: 1, Members: members(us), Orders: []tb.Order{order(10, tb.Clash, 1, 2), order(11, tb.Clash, 3, 4)}}
	r := submit(t, e, p)
	seen := map[uint64]bool{}
	for len(seen) < 2 {
		select {
		case k := <-entered:
			seen[k] = true
		case <-time.After(4 * time.Second):
			t.Fatalf("only lines %v reached concurrent compute", seen)
		}
	}
	unblock()
	wait(t, r)
	if state(t, s, 2).HP != 12 || state(t, s, 4).HP != 14 {
		t.Fatal("independent border results disagree")
	}
}

func TestThreeZonesShareShieldAndReturnOnlyOnce(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 20, 7), unit(2, 2, 1, 20, 6), unit(3, 3, 2, 15, 0)}
	us[2].Shield = 5
	us[2].Counter = 3
	// The second-listed order has the lower line ID, so it consumes the shield first and receives the sole return.
	p := tb.Plan{ID: "three-zones", Round: 8, Members: members(us), Orders: []tb.Order{order(80, tb.Clash, 1, 3), order(12, tb.Clash, 2, 3)}}
	var reference []tb.Outcome
	for _, n := range []int{1, 2, 4} {
		e, s := start(t, us, n, nil)
		run := submit(t, e, p)
		got := wait(t, run)
		if n == 1 {
			reference = got
		} else if !reflect.DeepEqual(reference, got) {
			t.Fatalf("%d workers changed outcomes: %v / %v", n, got, reference)
		}
		if u := state(t, s, 3); u.HP != 7 || u.Shield != 0 {
			t.Fatalf("bad shared defender: %+v", u)
		}
		if state(t, s, 1).HP != 20 || state(t, s, 2).HP != 17 {
			t.Fatal("counter hit the wrong attacker")
		}
		if len(facts(got, "counter_damage")) != 1 || len(facts(got, "shield")) != 1 {
			t.Fatal(got)
		}
		if again := wait(t, run); !reflect.DeepEqual(again, got) {
			t.Fatal("replay changed facts")
		}
	}
}

func TestInterceptionChangesSiegeInTheSameRound(t *testing.T) {
	bothGraphs(t, interceptionChangesSiege)
}
func interceptionChangesSiege(t *testing.T) {
	for _, tc := range []struct {
		hit, wantHP int64
		owner       int32
		kills       int
	}{{6, 0, 1, 1}, {10, 4, 2, 1}} {
		us := []tb.Unit{unit(1, 1, 1, 10, 10), unit(2, 2, 2, 12, tc.hit), unit(3, 3, 2, 4, 0)}
		us[2].City = true
		p := tb.Plan{ID: "march-to-city", Round: 4, Members: members(us), Orders: []tb.Order{order(1, tb.Siege, 1, 3), order(99, tb.Intercept, 2, 1)}}
		var ref []tb.Outcome
		for _, n := range []int{1, 3} {
			e, s := start(t, us, n, nil)
			got := wait(t, submit(t, e, p))
			c := state(t, s, 3)
			if c.HP != tc.wantHP || c.Faction != tc.owner || len(facts(got, "death")) != tc.kills {
				t.Fatalf("hit=%d, city=%+v, facts=%v", tc.hit, c, got)
			}
			if tc.hit == 6 && len(facts(got, "capture")) != 1 || tc.hit == 10 && len(facts(got, "capture")) != 0 {
				t.Fatal("incorrect capture", got)
			}
			if ref != nil && !reflect.DeepEqual(ref, got) {
				t.Fatal("worker-dependent interception")
			}
			ref = got
		}
	}
}

// Same admitted manifest. The blocked city's worker may not prevent an unrelated unit from
// committing, crossing the zone boundary, and playing its NEXT round while Wait is still pending.
func TestRemoteFrontAdvancesPastAStalledCity(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 25, 10), unit(2, 2, 2, 60, 0), unit(3, 3, 1, 25, 4), unit(4, 4, 2, 20, 0)}
	us[1].City = true
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	e, s := start(t, us, 2, func(ctx context.Context, k tb.Task) (tb.Hit, error) {
		if k.Key.Line == 20 {
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return tb.Hit{}, ctx.Err()
			}
		}
		return tb.DefaultCompute(ctx, k)
	})
	var finish sync.Once
	unblock := func() { finish.Do(func() { close(release) }) }
	defer unblock()
	p := tb.Plan{ID: "busy-map", Round: 1, Members: members(us), Orders: []tb.Order{order(20, tb.Siege, 1, 2), order(30, tb.Clash, 3, 4)}}
	p.Members[3].MoveTo = 5
	r := submit(t, e, p)
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("city did not start")
	}
	deadline := time.Now().Add(4 * time.Second)
	for state(t, s, 3).Round != 1 || state(t, s, 4).Round != 1 {
		if time.Now().After(deadline) {
			t.Fatal("remote front blocked on unrelated city")
		}
		time.Sleep(time.Millisecond)
	}
	far := state(t, s, 4)
	if far.HP != 16 || far.Zone != 5 || far.Epoch != 2 {
		t.Fatalf("bad handoff: %+v", far)
	}
	stale := tb.Plan{ID: "new-owner", Round: 2, Members: []tb.Member{p.Members[2], {ID: 4, Zone: 4, Epoch: 1}}, Orders: []tb.Order{order(31, tb.Clash, 3, 4)}}
	if _, err := e.Submit(context.Background(), stale); err == nil {
		t.Fatal("old zone was able to spend")
	}
	stale.Members[1] = tb.Member{ID: 4, Zone: 5, Epoch: 2}
	if _, err := e.Submit(t.Context(), stale); err == nil {
		t.Fatal("overlapping round escaped unfinished plan")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := r.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("city unexpectedly settled, or wait cancelled the round:", err)
	}
	unblock()
	wait(t, r)
	wait(t, submit(t, e, stale))
	if state(t, s, 4).HP != 12 {
		t.Fatal("next round lost/duplicated")
	}
}

func TestActiveAgendaClosesRosterAndDoesNotLoseFailedSlots(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 20, 7), unit(2, 2, 2, 20, 0), unit(3, 3, 1, 20, 2)}
	e, s := start(t, us, 2, nil)
	a, err := tb.NewAgenda(4)
	if err != nil {
		t.Fatal(err)
	}
	p := tb.Plan{ID: "border", Round: 1, Members: members(us[:2]), Orders: []tb.Order{order(10, tb.Clash, 1, 2)}}
	if err := a.Schedule(10, p); err != nil {
		t.Fatal(err)
	}
	v, rev, closed, ok := a.Inspect(p.ID)
	if !ok || closed || rev != 1 {
		t.Fatal("not open")
	}
	v.Members = append(v.Members, members(us[2:])...)
	v.Orders = append(v.Orders, order(11, tb.Clash, 3, 2))
	if rv, err := a.Replace(rev, v); rv != 2 || err != nil {
		t.Fatal(rv, err)
	}
	if rv, err := a.Replace(rev, v); rv != 2 || err != nil {
		t.Fatal("idempotent edit", rv, err)
	}
	broken := p
	broken.ID = "a-bad"
	broken.Members = append([]tb.Member(nil), p.Members...)
	broken.Members[0].Epoch = 9
	if err := a.Schedule(10, broken); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty, err := a.Dispatch(ctx, e, 9, 1)
	if err != nil || len(empty) != 0 {
		t.Fatal("not due", empty, err)
	}
	bad, err := a.Dispatch(ctx, e, 10, 1)
	if err != nil || len(bad) != 1 || bad[0].Err == nil {
		t.Fatal("bad owner admitted", bad, err)
	}
	if _, err := a.Replace(2, v); !errors.Is(err, tb.ErrCutoff) {
		t.Fatal("late reinforcements accepted", err)
	}
	jobs, err := a.Dispatch(ctx, e, 10, 1)
	if err != nil || len(jobs) != 1 || jobs[0].Err != nil {
		t.Fatal("bad slot starved healthy one", jobs, err)
	}
	wait(t, jobs[0].Run)
	if state(t, s, 2).HP != 11 {
		t.Fatal("accepted reinforcement missing")
	}
	_, brokenRev, sealed, ok := a.Inspect(broken.ID)
	if !ok || !sealed {
		t.Fatal("lost refused manifest")
	}
	if err = a.Withdraw(broken.ID, brokenRev); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Dispatch(ctx, e, 9, 1); err == nil {
		t.Fatal("scheduler time went backwards")
	}
	if err := a.Schedule(10, p); !errors.Is(err, tb.ErrCutoff) {
		t.Fatal(fmt.Sprintf("late admission: %v", err))
	}
}

// 撤回后用同一个 ID 重排的名单是新名单：撤回前读到的修订号不能再修改或撤回它，
// 当前修订号的合法编辑和同一笔编辑的重试仍然有效。
func TestAgendaRevisionFromWithdrawnSlotCannotTouchRescheduledSlot(t *testing.T) {
	plan := func(unit tb.UnitID) tb.Plan {
		return tb.Plan{ID: "skirmish", Round: 1, Members: []tb.Member{{ID: unit, Zone: 1, Epoch: 1}}}
	}
	a, err := tb.NewAgenda(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Schedule(10, plan(1)); err != nil {
		t.Fatal(err)
	}
	_, old, _, _ := a.Inspect("skirmish")
	if err := a.Withdraw("skirmish", old); err != nil {
		t.Fatal(err)
	}
	if err := a.Schedule(20, plan(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Replace(old, plan(3)); !errors.Is(err, tb.ErrRevision) {
		t.Fatalf("late replace with the withdrawn slot's revision: err=%v, want ErrRevision", err)
	}
	if err := a.Withdraw("skirmish", old); !errors.Is(err, tb.ErrRevision) {
		t.Fatalf("late withdraw with the withdrawn slot's revision: err=%v, want ErrRevision", err)
	}
	got, current, _, ok := a.Inspect("skirmish")
	if !ok || len(got.Members) != 1 || got.Members[0].ID != 2 {
		t.Fatalf("rescheduled roster changed by a stale request: %+v ok=%v", got.Members, ok)
	}
	next, err := a.Replace(current, plan(3))
	if err != nil {
		t.Fatal("edit at the current revision:", err)
	}
	if again, err := a.Replace(current, plan(3)); err != nil || again != next {
		t.Fatal("retry of the same edit:", again, err)
	}
}
