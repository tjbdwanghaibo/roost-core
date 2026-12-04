package worldtbs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Test-only inspection of incomplete ACTIVE plans. This is deliberately absent
// from the production API: it is not a saved queue or a restart entry point.
func (s *MemoryStore) PendingPlansForTest() []Plan {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Plan
	for _, p := range s.plans {
		if p.done < len(p.seats) {
			out = append(out, agendaCopy(p.plan))
		}
	}
	slices.SortFunc(out, func(a, b Plan) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return out
}
func disposableUnit(id UnitID) Unit {
	return Unit{ID: id, Zone: 1, Epoch: 1, Faction: int32(id), HP: 100, Power: 8, Actions: 1}
}
func disposablePlan(id string, round uint64, us ...Unit) Plan {
	p := Plan{ID: id, Round: round, RuleID: DefaultRuleID}
	for _, u := range us {
		p.Members = append(p.Members, Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
	}
	return p
}
func assertRuntimeBudget(t *testing.T, s *MemoryStore) {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	want := int64(512)
	for _, u := range s.world {
		want += currentUnitCost(u)
	}
	for _, p := range s.plans {
		want += p.remaining
	}
	if s.charged != want {
		t.Fatalf("charged=%d, live+reserved=%d", s.charged, want)
	}
}
func TestRuntimeReleasesBeyondFormerHistoricalPlanLimit(t *testing.T) {
	u := disposableUnit(1)
	s, err := NewMemoryStore([]Unit{u})
	if err != nil {
		t.Fatal(err)
	}
	for round := uint64(1); round <= MaxStorePlans+1; round++ {
		p := disposablePlan("label", round, u)
		if _, err = s.Begin(p); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		u.Round = round
		if err = s.Commit(p.ID, Outcome{Unit: u}); err != nil {
			t.Fatal(err)
		}
		if err = s.Finish(p, nil); err != nil {
			t.Fatal(err)
		}
		if s.ActivePlans() != 0 || len(s.held) != 0 || len(s.blocked) != 0 {
			t.Fatal("finished plan retained")
		}
		assertRuntimeBudget(t, s)
	}
	if _, err = s.Begin(disposablePlan("label", u.Round, u)); err == nil {
		t.Fatal("old round executed again")
	}
	if err = s.Close(); err != nil || s.charged != 0 || s.world != nil {
		t.Fatal("close retained battle", err)
	}
}
func TestRuntimeKeepsAllClaimsUntilFinishAndFencesFailedOwners(t *testing.T) {
	a, b := disposableUnit(1), disposableUnit(2)
	s, _ := NewMemoryStore([]Unit{a, b})
	p := disposablePlan("partial", 1, a, b)
	if _, err := s.Begin(p); err != nil {
		t.Fatal(err)
	}
	a.Round = 1
	if err := s.Commit(p.ID, Outcome{Unit: a}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin(disposablePlan("next", 2, a)); err == nil {
		t.Fatal("partially completed owner escaped its plan")
	}
	failure := errors.New("other owner failed")
	if err := s.Finish(p, failure); err != nil {
		t.Fatal(err)
	}
	if s.ActivePlans() != 0 || len(s.held) != 0 || len(s.blocked) != 2 {
		t.Fatal("failed execution not discarded/fenced")
	}
	if got, _ := s.Lookup(1); got != a {
		t.Fatal("accepted prefix rolled back")
	}
	if _, err := s.Begin(disposablePlan("next", 2, a)); !errors.Is(err, ErrBattleEnded) {
		t.Fatal(err)
	}
	if err := s.Commit(p.ID, Outcome{Unit: a}); !errors.Is(err, ErrPlanExpired) {
		t.Fatal("late receipt accepted", err)
	}
	assertRuntimeBudget(t, s)
}

type finishGate struct {
	SnapshotStore
	entered, release chan struct{}
	calls            atomic.Int32
	cause            error
}

func (g *finishGate) Finish(p Plan, cause error) error {
	g.calls.Add(1)
	g.cause = cause
	close(g.entered)
	<-g.release
	return g.SnapshotStore.Finish(p, cause)
}
func TestRuntimeCloseCannotChangeSelectedSuccessfulFinish(t *testing.T) {
	u := disposableUnit(1)
	s, _ := NewMemoryStore([]Unit{u})
	g := &finishGate{SnapshotStore: s, entered: make(chan struct{}), release: make(chan struct{})}
	e, err := NewEngine(Config{ZoneWorkers: 1, ComputeWorkers: 1, MaxActive: 1, MaxAttempts: 1}, g)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	defer closeIfOpen(g.release)
	run, err := e.Submit(t.Context(), disposablePlan("finish", 1, u))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Finish not entered")
	}
	closed := make(chan struct{})
	go func() { e.Close(); close(closed) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.Lock()
		closing := e.closed
		e.mu.Unlock()
		if closing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Close did not start")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("Close did not join Finish")
	default:
	}
	close(g.release)
	out, err := run.Wait(t.Context())
	if err != nil || len(out) != 1 || out[0].Unit.Round != 1 {
		t.Fatal("Close changed selected terminal outcome", out, err)
	}
	<-closed
	if g.calls.Load() != 1 || g.cause != nil || s.ActivePlans() != 0 || len(s.blocked) != 0 {
		t.Fatal("inconsistent Finish", g.calls.Load(), g.cause)
	}
	out[0].Unit.HP = 0
	again, err := run.Wait(t.Context())
	if err != nil || again[0].Unit.HP != 100 {
		t.Fatal("owned Run result aliased")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err = run.Wait(t.Context())
	if err != nil || again[0].Unit.HP != 100 {
		t.Fatal("store close destroyed caller result")
	}
}
func TestRuntimeCancellationDrainsBeforeReleasingClaims(t *testing.T) {
	a, b := disposableUnit(1), disposableUnit(2)
	s, _ := NewMemoryStore([]Unit{a, b})
	entered, leave := make(chan struct{}), make(chan struct{})
	var exited atomic.Bool
	e, err := NewEngine(Config{RuleID: "blocked", ZoneWorkers: 1, ComputeWorkers: 1, MaxActive: 1, MaxAttempts: 1, Compute: func(ctx context.Context, task Task) (Hit, error) {
		close(entered)
		<-ctx.Done()
		<-leave
		exited.Store(true)
		return Hit{}, ctx.Err()
	}}, s)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	defer closeIfOpen(leave)
	p := disposablePlan("cancel", 1, a, b)
	p.RuleID = "blocked"
	p.Orders = []Order{{Line: 1, Source: 1, Target: 2, Slot: 1, Phase: Clash}}
	run, err := e.Submit(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	done := make(chan struct{})
	go func() { e.Close(); close(done) }()
	select {
	case <-done:
		t.Fatal("Close returned before callback")
	case <-time.After(10 * time.Millisecond):
	}
	if s.ActivePlans() != 1 {
		t.Fatal("claims released before callback drained")
	}
	close(leave)
	<-done
	if _, err := run.Wait(t.Context()); !errors.Is(err, ErrEngineClosed) {
		t.Fatal(err)
	}
	if !exited.Load() || s.ActivePlans() != 0 || len(s.held) != 0 || len(s.blocked) != 2 {
		t.Fatal("drain/fence not complete")
	}
	assertRuntimeBudget(t, s)
}
func TestRuntimeEffectsBudgetTracksLiveGrowthAndExpiry(t *testing.T) {
	u := disposableUnit(1)
	u.MaxHP = 100
	s, _ := NewMemoryStore([]Unit{u})
	e, err := NewEngine(Config{ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 1, MaxAttempts: 1, CombatProfile: SkillCombatV2}, s)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for round := uint64(1); round <= 103; round++ {
		p := disposablePlan("effects", round, u)
		p.CombatProfile = SkillCombatV2
		p.RuleID = DefaultEffectsRuleID
		if round <= 99 && round%2 == 1 {
			p.Statuses = []StatusIntent{{ID: round, Source: 1, Target: 1, Kind: EffectShield, Amount: 9, Rounds: 1}}
		}
		run, err := e.Submit(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := run.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		u = out[0].Unit
		if s.ActivePlans() != 0 || len(s.held) != 0 {
			t.Fatal("retained completed effects graph")
		}
		assertRuntimeBudget(t, s)
	}
	state, _, err := restoreEffectsState(u)
	if err != nil || u.Shield != 0 || len(state.Buffs.Active) != 0 || state.Buffs.Sequence != 50 {
		t.Fatal("expiry/sequence drift", u, state, err)
	}
}
func TestFreshBattleUnitsPreservesMixedClocksAndRemainingDOT(t *testing.T) {
	source := disposableUnit(1)
	source.MaxHP = 100
	source.Round = 7
	a, b := disposableUnit(2), disposableUnit(3)
	a.MaxHP, b.MaxHP = 100, 100
	a.Round, b.Round = 7, 7
	units := map[UnitID]Unit{1: source, 2: a, 3: b}
	intents := []StatusIntent{{ID: 1, Source: 1, Target: 2, Kind: EffectDOT, Amount: 7, Rounds: 2}, {ID: 2, Source: 1, Target: 3, Kind: EffectDOT, Amount: 7, Rounds: 2}}
	if _, err := applyEndStatuses(7, units, intents); err != nil {
		t.Fatal(err)
	}
	a = units[2]
	b = units[3]
	opened, _, err := RoundOpenEffects(8, []Unit{a})
	if err != nil {
		t.Fatal(err)
	}
	a = opened[0]
	input := []Unit{a, b}
	before := slices.Clone(input)
	fresh, base, err := FreshBattleUnits(input)
	if err != nil || base != 1 || !slices.Equal(input, before) {
		t.Fatal(fresh, base, err)
	}
	if fresh[0].HP != 93 || fresh[1].HP != 100 {
		t.Fatal("rebase replayed damage")
	}
	for i, u := range fresh {
		old, _, _ := restoreEffectsState(input[i])
		now, _, _ := restoreEffectsState(u)
		if old.Buffs.Sequence != now.Buffs.Sequence || !reflect.DeepEqual(old.Extras, now.Extras) || len(now.Buffs.Active) != 1 {
			t.Fatal("identity changed")
		}
		if old.Buffs.Active[0].DueTick-int64(input[i].Round) != now.Buffs.Active[0].DueTick-int64(base) {
			t.Fatal("remaining lifetime changed")
		}
	}
	r2, _, err := RoundOpenEffects(base+1, fresh)
	if err != nil || r2[0].HP != 86 || r2[1].HP != 93 {
		t.Fatal("first new tick", r2, err)
	}
	r3, _, err := RoundOpenEffects(base+2, r2)
	if err != nil || r3[0].HP != 86 || r3[1].HP != 86 {
		t.Fatal("mixed remaining DOT count", r3, err)
	}
}
func TestFreshBattleUnitsMaximumTickShieldAndSequence(t *testing.T) {
	u := disposableUnit(2)
	u.MaxHP = 100
	u.Round = math.MaxInt64 - 2
	units := map[UnitID]Unit{2: u}
	if _, err := applyEndStatuses(u.Round, units, []StatusIntent{{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 9, Rounds: 1}}); err != nil {
		t.Fatal(err)
	}
	u = units[2]
	old, _, _ := restoreEffectsState(u)
	fresh, base, err := FreshBattleUnits([]Unit{u})
	if err != nil || base != 0 || fresh[0].HP != u.HP || fresh[0].Shield != 9 {
		t.Fatal(fresh, base, err)
	}
	state, _, _ := restoreEffectsState(fresh[0])
	if !reflect.DeepEqual(state.Extras, old.Extras) || state.Buffs.Sequence != 1 || state.Buffs.Active[0].AppliedTick != 1 || state.Buffs.Active[0].DueTick != 2 {
		t.Fatal(state)
	}
	next, _, err := RoundOpenEffects(1, fresh)
	if err != nil || next[0].Shield != 9 {
		t.Fatal(next, err)
	}
	next, _, err = RoundOpenEffects(2, next)
	if err != nil || next[0].Shield != 0 || next[0].EffectsState == "" {
		t.Fatal(next, err)
	}
	again, base, err := FreshBattleUnits(next)
	if err != nil || base != 0 || again[0].EffectsState != next[0].EffectsState {
		t.Fatal("sequence-only state cleared", err)
	}
	bad := u
	bad.EffectsState = "{}"
	if got, _, err := FreshBattleUnits([]Unit{u, bad}); err == nil || got != nil {
		t.Fatal("bad source accepted")
	}
}
func TestRuntimeMemoryAdmissionKeepsPublicSnapshotsDetached(t *testing.T) {
	a, b := disposableUnit(1), disposableUnit(2)
	s, _ := NewMemoryStore([]Unit{a, b})
	entered, release := make(chan struct{}), make(chan struct{})
	e, err := NewEngine(Config{RuleID: "frozen-starts", ZoneWorkers: 1, ComputeWorkers: 1, MaxActive: 1, MaxAttempts: 1, Compute: func(ctx context.Context, task Task) (Hit, error) {
		close(entered)
		<-release
		return DefaultCompute(ctx, task)
	}}, s)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	defer closeIfOpen(release)
	p := disposablePlan("frozen-starts", 1, a, b)
	p.RuleID = "frozen-starts"
	p.Orders = []Order{{Line: 1, Slot: 1, Phase: Clash, Source: 1, Target: 2}}
	r, err := e.Submit(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("compute did not enter")
	}
	starts, err := s.Begin(p)
	if err != nil {
		t.Fatal(err)
	}
	delete(starts, 1)
	starts[2] = Unit{}
	close(release)
	out, err := r.Wait(t.Context())
	if err != nil || len(out) != 2 || out[0].Unit.HP != 100 || out[1].Unit.HP != 92 {
		t.Fatal("public snapshots alias frozen admission", out, err)
	}
}

func TestRuntimeTwoMaxStatDamageAcrossGraphVariants(t *testing.T) {
	var want []Outcome
	for _, direct := range []bool{false, true} {
		a, b := disposableUnit(1), disposableUnit(2)
		a.HP, a.Power, a.CriticalChanceBP, a.CriticalMultiplierBP = MaxStat, MaxStat, 10000, 20000
		b.HP, b.Shield, b.Power, b.Actions, b.City = MaxStat, MaxStat, 0, 0, true
		s, _ := NewMemoryStore([]Unit{a, b})
		p := disposablePlan("two-max", 1, a, b)
		p.CombatProfile, p.RuleID, p.CombatSeed = SkillCombatV1, DefaultCombatRuleID, fmt.Sprintf("%064d", 0)
		p.Orders = []Order{{Line: 1, Source: 1, Target: 2, Slot: 1, Phase: Siege}}
		e, err := NewEngine(Config{ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 1, MaxAttempts: 1, CombatProfile: SkillCombatV1, DirectSiegeCommit: direct}, s)
		if err != nil {
			t.Fatal(err)
		}
		run, err := e.Submit(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := run.Wait(t.Context())
		e.Close()
		if err != nil {
			t.Fatal(err)
		}
		if out[1].Unit.HP != 0 || out[1].Unit.Shield != 0 {
			t.Fatal("full double pool not consumed", out)
		}
		if want == nil {
			want = out
		} else if !reflect.DeepEqual(want, out) {
			t.Fatal("graph changed exact two-MaxStat result")
		}
		if s.ActivePlans() != 0 {
			t.Fatal("completed plan retained")
		}
	}
}
