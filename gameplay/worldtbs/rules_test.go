package worldtbs

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
)

func rulesUnit(id UnitID) Unit {
	return Unit{ID: id, Zone: 1, Epoch: 2, Round: 91, HP: 20, Shield: 5, Power: 11, Counter: 7, Faction: int32(id), Actions: 3}
}
func rulesHit(phase Phase, line uint64, source, target UnitID, damage int64) Hit {
	return Hit{Key: TaskKey{Plan: "raid_1", Round: 91, Phase: phase, Line: line}, Source: source, Target: target, Damage: damage}
}
func rulesFact(h Hit, kind string, n int64) Fact {
	return Fact{Round: h.Key.Round, Unit: h.Target, Phase: h.Key.Phase, Kind: kind, Source: h.Source, Line: h.Key.Line, Amount: n}
}

func TestRulesThreeFactionMailIsOneDefense(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(30)}
	a, b, c := rulesHit(Intercept, 2, 11, 30, 3), rulesHit(Intercept, 4, 12, 30, 6), rulesHit(Intercept, math.MaxUint64, 13, 30, 8)
	miss := rulesHit(Intercept, 1, 14, 30, 0)
	wantFacts := []Fact{rulesFact(a, "shield", 3), rulesFact(b, "shield", 2), rulesFact(b, "damage", 4), rulesFact(c, "damage", 8)}
	wantUnit := f.Unit
	wantUnit.HP = 8
	wantUnit.Shield = 0
	wantRet := Hit{Key: a.Key, Source: 30, Target: 11, Damage: 7}
	factions := map[UnitID]int32{11: 1, 12: 2, 13: 3, 14: 4, 30: 5}
	for _, ordered := range [][]Hit{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}} {
		hits := append(slices.Clone(ordered), miss)
		unchanged := slices.Clone(hits)
		next, facts, ret, err := foldPrimary(f, Intercept, hits, factions)
		if err != nil || next != (phaseFrame{Unit: wantUnit, CounterUsed: true}) || !slices.Equal(facts, wantFacts) || ret == nil || *ret != wantRet {
			t.Fatalf("order=%v: next=%+v facts=%+v counter=%+v err=%v", ordered, next, facts, ret, err)
		}
		if !slices.Equal(hits, unchanged) {
			t.Fatal("input reordered by fold")
		}
		keep, fs, again, err := foldPrimary(next, Clash, []Hit{rulesHit(Clash, 5, 13, 30, 1)}, factions)
		if err != nil || keep.Unit.HP != 7 || !keep.CounterUsed || len(fs) != 1 || again != nil {
			t.Fatalf("counter reset on next phase: %+v %+v %+v %v", keep, fs, again, err)
		}
	}
}

func TestRulesRetaliationNoRecursionOrDoubleDeath(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(4)}
	f.Unit.Shield = 6
	f.Unit.HP = 4
	a := rulesHit(Clash, 5, 1, 4, 5)
	b := rulesHit(Clash, 8, 2, 4, MaxStat)
	c := rulesHit(Clash, math.MaxUint64, 3, 4, MaxStat)
	// Original primary grazes the same target in this phase before returns arrive.
	pre := rulesHit(Clash, 1, 5, 4, 3)
	next, primaryFacts, _, err := foldPrimary(f, Clash, []Hit{pre}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(primaryFacts, []Fact{rulesFact(pre, "shield", 3)}) {
		t.Fatal(primaryFacts)
	}
	end, facts, err := foldReturns(next, Clash, []Hit{c, b, a})
	want := []Fact{rulesFact(a, "counter_shield", 3), rulesFact(a, "counter_damage", 2), rulesFact(b, "counter_damage", 2), rulesFact(b, "counter_death", 1)}
	if err != nil || !slices.Equal(facts, want) || end.Unit.HP != 0 || end.Unit.Shield != 0 || end.Unit.Faction != f.Unit.Faction {
		t.Fatalf("bad returns: %+v, %+v, %v", end, facts, err)
	}
	dead, fs, ret, err := foldPrimary(end, Clash, []Hit{a}, nil)
	if err != nil || dead != end || len(fs) != 0 || ret != nil {
		t.Fatalf("repeat death: %+v %+v %+v %v", dead, fs, ret, err)
	}
	x, fs, err := foldReturns(f, Clash, []Hit{a})
	if err != nil || x.CounterUsed || x.Unit.HP != 4 || x.Unit.Shield != 1 || len(fs) != 1 {
		t.Fatal("a surviving return target must not counter or spend counter", x, fs, err)
	}
}

func TestRulesSiegeKillingLineNotArrivalOrLargestHit(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(5)}
	f.Unit.City = true
	f.Unit.HP = 10
	f.Unit.Shield = 1
	a, b, c := rulesHit(Siege, 1, 1, 5, 9), rulesHit(Siege, 3, 2, 5, 2), rulesHit(Siege, 4, 3, 5, MaxStat)
	fac := map[UnitID]int32{1: 10, 2: math.MaxInt32, 3: 99}
	want := []Fact{rulesFact(a, "shield", 1), rulesFact(a, "damage", 8), rulesFact(b, "damage", 2), rulesFact(b, "death", 1), rulesFact(b, "capture", math.MaxInt32)}
	for _, mail := range [][]Hit{{c, b, a}, {a, b, c}, {c, a, b}} {
		n, fs, ret, err := foldPrimary(f, Siege, mail, fac)
		if err != nil || n.Unit.Faction != math.MaxInt32 || n.Unit.HP != 0 || n.CounterUsed || !slices.Equal(fs, want) || ret != nil {
			t.Fatalf("unstable capture: %+v %+v %+v %v", n, fs, ret, err)
		}
	}
	n, fs, ret, err := foldPrimary(f, Siege, []Hit{a}, fac)
	if err != nil || n.Unit.Faction != 5 || n.Unit.HP != 2 || ret != nil || n.CounterUsed || len(fs) != 2 {
		t.Fatal("surviving city countered or changed faction", n, fs, ret, err)
	}
	for _, winners := range []map[UnitID]int32{nil, {2: -1}, {2: f.Unit.Faction}} {
		n, fs, ret, err := foldPrimary(f, Siege, []Hit{a, b}, winners)
		if err == nil || n != f || fs != nil || ret != nil {
			t.Fatalf("invalid winner partially applied: %+v %+v %+v %v", n, fs, ret, err)
		}
	}
}

func TestRulesInterceptionChangesSiegeStrength(t *testing.T) {
	for _, tc := range []struct {
		name           string
		incoming, want int64
	}{{"reduced", 6, 5}, {"destroyed", 12, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			attacker := rulesUnit(1)
			attacker.Shield = 0
			attacker.HP = 11
			attacker.Power = 12
			attacker.Counter = 0
			castle := rulesUnit(2)
			castle.City = true
			castle.Shield = 0
			after, _, ret, err := foldPrimary(phaseFrame{Unit: attacker}, Intercept, []Hit{rulesHit(Intercept, 1, 3, 1, tc.incoming)}, nil)
			if err != nil || ret != nil {
				t.Fatal(err, ret)
			}
			key := rulesHit(Siege, 3, 1, 2, 0).Key
			h, err := DefaultCompute(context.Background(), Task{Key: key, Source: after.Unit, Target: castle})
			if err != nil || h != (Hit{Key: key, Source: 1, Target: 2, Damage: tc.want}) {
				t.Fatalf("siege based on stale strength: %+v %v", h, err)
			}
			n, _, ret, err := foldPrimary(phaseFrame{Unit: castle}, Siege, []Hit{h}, nil)
			if err != nil || n.Unit.HP != castle.HP-tc.want || ret != nil {
				t.Fatalf("incorrect castle: %+v %v %+v", n, err, ret)
			}
		})
	}
}

func TestRulesDefaultComputeEdges(t *testing.T) {
	s, tar := rulesUnit(1), rulesUnit(2)
	key := rulesHit(Clash, math.MaxUint64, 1, 2, 0).Key
	for _, tc := range []struct{ hp, power, target, want int64 }{{1, MaxStat, 1, 1}, {MaxStat, 1, 1, 1}, {MaxStat, MaxStat, 1, MaxStat}, {MaxStat, 0, 1, 0}, {0, MaxStat, MaxStat, 0}, {MaxStat, MaxStat, 0, 0}} {
		s.HP = tc.hp
		s.Power = tc.power
		tar.HP = tc.target
		h, err := DefaultCompute(context.Background(), Task{Key: key, Source: s, Target: tar})
		if err != nil || h != (Hit{Key: key, Source: 1, Target: 2, Damage: tc.want}) {
			t.Fatalf("%+v: %+v %v", tc, h, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := DefaultCompute(ctx, Task{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
}

func TestRulesImpossibleCityMail(t *testing.T) {
	x := rulesHit(Siege, 1, 1, 8, 1)
	f := phaseFrame{Unit: rulesUnit(8)}
	if _, _, err := foldReturns(f, Siege, []Hit{x}); err == nil {
		t.Fatal("a siege defender is a city and cannot issue this counter")
	}
	f.Unit.City = true
	x.Key.Phase = Clash
	if _, _, err := foldReturns(f, Clash, []Hit{x}); err == nil {
		t.Fatal("a city cannot be the original attacking source")
	}
	if _, _, _, err := foldPrimary(f, Clash, []Hit{x}, nil); err == nil {
		t.Fatal("cities cannot be targets of a clash")
	}
	for _, phase := range []Phase{Intercept, Clash, Siege} {
		n, fs, r, err := foldPrimary(f, phase, nil, nil)
		if err != nil || n != f || fs != nil || r != nil {
			t.Fatalf("idle city primary %v: %+v %v", phase, n, err)
		}
		n, fs, err = foldReturns(f, phase, nil)
		if err != nil || n != f || fs != nil {
			t.Fatalf("idle city return %v: %+v %v", phase, n, err)
		}
	}
}

func TestRulesFoldRejectsCorruptionAtomically(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(8)}
	kill := rulesHit(Clash, 1, 2, 8, MaxStat)
	ok := rulesHit(Clash, 2, 2, 8, 0)
	for _, change := range []func(*Hit){func(h *Hit) { h.Key.Line = 0 }, func(h *Hit) { h.Key.Line = kill.Key.Line }, func(h *Hit) { h.Key.Plan = "other" }, func(h *Hit) { h.Key.Round++ }, func(h *Hit) { h.Key.Phase = Siege }, func(h *Hit) { h.Source = -1 }, func(h *Hit) { h.Target = 7 }, func(h *Hit) { h.Source = h.Target }, func(h *Hit) { h.Damage = -1 }, func(h *Hit) { h.Damage = math.MaxInt64 }} {
		bad := ok
		change(&bad)
		n, fs, r, err := foldPrimary(f, Clash, []Hit{kill, bad}, nil)
		if err == nil || n != f || fs != nil || r != nil {
			t.Fatalf("invalid even after kill: %+v %v %+v, %+v, %+v", bad, err, n, fs, r)
		}
	}
	if _, _, err := foldReturns(f, Clash, make([]Hit, MaxOrders+1)); err == nil {
		t.Fatal("oversized return mailbox accepted")
	}
}

func TestRulesBoundedLossesAndCounterEligibility(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(8)}
	f.Unit.HP = MaxStat
	f.Unit.Shield = MaxStat
	f.Unit.Counter = MaxStat
	a := rulesHit(Clash, 1, 3, 8, MaxStat)
	b := rulesHit(Clash, 2, 4, 8, MaxStat-1)
	c := rulesHit(Clash, 3, 5, 8, MaxStat)
	// Even with just one HP left, retaliation uses Counter, not ordinary Power or min(Counter,HP).
	n, fs, r, err := foldPrimary(f, Clash, []Hit{b, a}, nil)
	if err != nil || n.Unit.HP != 1 || n.Unit.Shield != 0 || !n.CounterUsed || r == nil || r.Damage != MaxStat || r.Target != 3 || !slices.Equal(fs, []Fact{rulesFact(a, "shield", MaxStat), rulesFact(b, "damage", MaxStat-1)}) {
		t.Fatalf("near limit: %+v %+v %+v %v", n, fs, r, err)
	}
	n, fs, r, err = foldPrimary(f, Clash, []Hit{c, b, a}, nil)
	if err != nil || r != nil || n.CounterUsed || n.Unit.HP != 0 || len(fs) != 4 || fs[2] != rulesFact(c, "damage", 1) || fs[3] != rulesFact(c, "death", 1) {
		t.Fatalf("death clamps last hit: %+v %+v %+v %v", n, fs, r, err)
	}
	a.Damage = 0
	n, fs, r, err = foldPrimary(f, Clash, []Hit{a}, nil)
	if err != nil || n != f || len(fs) != 0 || r != nil {
		t.Fatal("miss spent counter or emitted facts", n, fs, r, err)
	}
}
