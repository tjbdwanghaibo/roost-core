package worldtbs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"testing"
)

// combatPipelineLegacySettle freezes the worldtbs.v1 arithmetic before the
// combat.ResolveDamage integration. It shares only the unchanged mailbox
// validation, never the production fold or combat pipeline. Keep this oracle
// independent: matching just HP would miss receipt, counter and capture drift.
func combatPipelineLegacySettle(f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32, primary bool) (phaseFrame, []Fact, *Hit, error) {
	hits, err := canonicalHits(f, phase, hits, primary)
	if err != nil {
		return f, nil, nil, err
	}
	next := f
	u := &next.Unit
	shieldKind, damageKind, deathKind := "shield", "damage", "death"
	if !primary {
		shieldKind, damageKind, deathKind = "counter_shield", "counter_damage", "counter_death"
	}
	var facts []Fact
	var first Hit
	for _, h := range hits {
		if u.HP == 0 {
			break
		}
		if h.Damage == 0 {
			continue
		}
		if first.Key.Line == 0 {
			first = h
		}
		emit := func(kind string, amount int64) {
			facts = append(facts, Fact{Round: u.Round, Unit: u.ID, Phase: phase, Kind: kind, Source: h.Source, Line: h.Key.Line, Amount: amount})
		}
		absorbed := min(u.Shield, h.Damage)
		if absorbed != 0 {
			u.Shield -= absorbed
			emit(shieldKind, absorbed)
		}
		lost := min(u.HP, h.Damage-absorbed)
		if lost == 0 {
			continue
		}
		u.HP -= lost
		emit(damageKind, lost)
		if u.HP == 0 {
			emit(deathKind, 1)
			if primary && u.City {
				winner := factions[h.Source]
				if winner <= 0 || winner == u.Faction {
					return f, nil, nil, fmt.Errorf("worldtbs: no eligible conqueror for line %d", h.Key.Line)
				}
				u.Faction = winner
				emit("capture", int64(winner))
			}
		}
	}
	if primary && !u.City && u.HP > 0 && !next.CounterUsed && u.Counter > 0 && first.Key.Line != 0 {
		next.CounterUsed = true
		return next, facts, &Hit{Key: first.Key, Source: u.ID, Target: first.Source, Damage: u.Counter}, nil
	}
	return next, facts, nil, nil
}

func combatPipelineAssertBytes(t *testing.T, got, want Outcome) {
	t.Helper()
	// The ledger persists JSON. Compare the entire Unit and every ordered Fact,
	// including nil versus empty receipts, not a projection onto damage totals.
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("outcome bytes changed:\n got %s\nwant %s", gotBytes, wantBytes)
	}
}

func combatPipelineCompare(t *testing.T, f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32, primary bool) (phaseFrame, []Fact, *Hit, error) {
	t.Helper()
	beforeHits, beforeFactions := slices.Clone(hits), maps.Clone(factions)
	want, wantFacts, wantCounter, wantErr := combatPipelineLegacySettle(f, phase, hits, factions, primary)
	got, facts, counter, err := settleHits(f, phase, hits, factions, primary)
	if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
		t.Fatalf("error changed: got %v, want %v", err, wantErr)
	}
	if got != want || !reflect.DeepEqual(counter, wantCounter) {
		t.Fatalf("state/counter changed: got %+v / %+v, want %+v / %+v", got, counter, want, wantCounter)
	}
	combatPipelineAssertBytes(t, Outcome{Unit: got.Unit, Facts: facts}, Outcome{Unit: want.Unit, Facts: wantFacts})
	if !slices.Equal(hits, beforeHits) || !maps.Equal(factions, beforeFactions) {
		t.Fatal("settlement mutated the caller's mailbox or factions")
	}
	return got, facts, counter, err
}

func TestCombatPipelineSharedShieldOverkillZeroAndCounter(t *testing.T) {
	type receipt struct {
		line   uint64
		kind   string
		amount int64
	}
	cases := []struct {
		name                string
		hp, shield, counter int64
		used                bool
		damage              []int64
		wantHP, wantShield  int64
		counterLine         uint64
		facts               []receipt
	}{
		{
			name: "multiple_lines_one_shield", hp: 20, shield: 5, counter: 7,
			damage: []int64{0, 3, 6, 8}, wantHP: 8, counterLine: 2,
			facts: []receipt{{2, "shield", 3}, {3, "shield", 2}, {3, "damage", 4}, {4, "damage", 8}},
		},
		{
			name: "first_positive_fully_absorbed", hp: 20, shield: 5, counter: 7,
			damage: []int64{0, 3, 0}, wantHP: 20, wantShield: 2, counterLine: 2,
			facts: []receipt{{2, "shield", 3}},
		},
		{
			name: "max_stat_and_counter_not_clamped_to_hp", hp: MaxStat, shield: MaxStat, counter: MaxStat,
			damage: []int64{0, MaxStat, MaxStat - 1}, wantHP: 1, counterLine: 2,
			facts: []receipt{{2, "shield", MaxStat}, {3, "damage", MaxStat - 1}},
		},
		{
			name: "overkill_and_late_hit_do_not_repeat_death", hp: MaxStat, shield: MaxStat, counter: MaxStat,
			damage: []int64{0, MaxStat, MaxStat - 1, MaxStat, MaxStat},
			facts:  []receipt{{2, "shield", MaxStat}, {3, "damage", MaxStat - 1}, {4, "damage", 1}, {4, "death", 1}},
		},
		{
			name: "exact_lethal", hp: 4, shield: 2, counter: 7,
			damage: []int64{6}, facts: []receipt{{1, "shield", 2}, {1, "damage", 4}, {1, "death", 1}},
		},
		{
			name: "already_used_counter", hp: 20, shield: 5, counter: 7, used: true,
			damage: []int64{1}, wantHP: 20, wantShield: 4, facts: []receipt{{1, "shield", 1}},
		},
		{
			name: "counter_disabled", hp: 20, shield: 5,
			damage: []int64{1}, wantHP: 20, wantShield: 4, facts: []receipt{{1, "shield", 1}},
		},
		{name: "zero_damage", hp: 20, shield: 5, counter: 7, damage: []int64{0, 0}, wantHP: 20, wantShield: 5},
		{name: "nil_mail", hp: 20, shield: 5, counter: 7, wantHP: 20, wantShield: 5},
		{name: "empty_mail", hp: 20, shield: 5, counter: 7, damage: []int64{}, wantHP: 20, wantShield: 5},
		{name: "already_dead_preserves_shield", shield: 5, counter: 7, damage: []int64{MaxStat}, wantShield: 5},
	}
	for _, phase := range []Phase{Intercept, Clash} {
		for _, primary := range []bool{true, false} {
			for _, tc := range cases {
				t.Run(fmt.Sprintf("phase_%d/primary_%t/%s", phase, primary, tc.name), func(t *testing.T) {
					f := phaseFrame{Unit: rulesUnit(30), CounterUsed: tc.used}
					f.Unit.HP, f.Unit.Shield, f.Unit.Counter = tc.hp, tc.shield, tc.counter
					var hits []Hit
					if tc.damage != nil {
						hits = make([]Hit, len(tc.damage))
					}
					for i, damage := range tc.damage {
						hits[i] = rulesHit(phase, uint64(i+1), UnitID(i+1), f.Unit.ID, damage)
					}
					want := f
					want.Unit.HP, want.Unit.Shield = tc.wantHP, tc.wantShield
					var wantFacts []Fact
					for _, receipt := range tc.facts {
						kind := receipt.kind
						if !primary {
							kind = "counter_" + kind
						}
						wantFacts = append(wantFacts, rulesFact(hits[receipt.line-1], kind, receipt.amount))
					}
					var wantCounter *Hit
					if primary && tc.counterLine != 0 {
						first := hits[tc.counterLine-1]
						want.CounterUsed = true
						wantCounter = &Hit{Key: first.Key, Source: f.Unit.ID, Target: first.Source, Damage: tc.counter}
					}
					// Both ordered and reverse delivery must yield identical full bytes;
					// the unsorted caller-owned mailbox must remain untouched.
					for delivery := 0; delivery < 2; delivery++ {
						next, facts, counter, err := combatPipelineCompare(t, f, phase, hits, nil, primary)
						if err != nil || next != want || !reflect.DeepEqual(counter, wantCounter) {
							t.Fatalf("delivery %d: got %+v / %+v / %v; want %+v / %+v", delivery, next, counter, err, want, wantCounter)
						}
						combatPipelineAssertBytes(t, Outcome{Unit: next.Unit, Facts: facts}, Outcome{Unit: want.Unit, Facts: wantFacts})
						slices.Reverse(hits)
					}
				})
			}
		}
	}
}

func TestCombatPipelineCounterSurvivesPhaseAndReturnFolds(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(8)}
	first := rulesHit(Intercept, 2, 1, 8, 2)
	next, _, counter, err := combatPipelineCompare(t, f, Intercept, []Hit{first, rulesHit(Intercept, 1, 2, 8, 0)}, nil, true)
	wantCounter := Hit{Key: first.Key, Source: 8, Target: 1, Damage: f.Unit.Counter}
	if err != nil || counter == nil || *counter != wantCounter || !next.CounterUsed {
		t.Fatalf("shield-only first hit lost retaliation: %+v / %+v / %v", next, counter, err)
	}
	// Return damage shares the remaining shield but must not recurse or reset
	// the per-round counter; the following phase must still see it as spent.
	next, _, counter, err = combatPipelineCompare(t, next, Intercept, []Hit{rulesHit(Intercept, 3, 3, 8, 1)}, nil, false)
	if err != nil || counter != nil || !next.CounterUsed || next.Unit.Shield != 2 {
		t.Fatalf("return changed counter or shield: %+v / %+v / %v", next, counter, err)
	}
	next, _, counter, err = combatPipelineCompare(t, next, Clash, []Hit{rulesHit(Clash, 4, 4, 8, 5)}, nil, true)
	if err != nil || counter != nil || !next.CounterUsed || next.Unit.HP != 17 || next.Unit.Shield != 0 {
		t.Fatalf("counter reset across phases: %+v / %+v / %v", next, counter, err)
	}
}

func TestCombatPipelineSiegeCaptureAndAtomicErrors(t *testing.T) {
	f := phaseFrame{Unit: rulesUnit(30)}
	f.Unit.City, f.Unit.HP = true, 10
	a := rulesHit(Siege, 2, 1, 30, 6)
	b := rulesHit(Siege, 3, 2, 30, 9)
	late := rulesHit(Siege, math.MaxUint64, 3, 30, MaxStat)
	hits := []Hit{late, b, rulesHit(Siege, 1, 4, 30, 0), a}
	factions := map[UnitID]int32{1: 10, 2: math.MaxInt32, 3: 99}
	next, facts, counter, err := combatPipelineCompare(t, f, Siege, hits, factions, true)
	want := f
	want.Unit.HP, want.Unit.Shield, want.Unit.Faction = 0, 0, math.MaxInt32
	wantFacts := []Fact{rulesFact(a, "shield", 5), rulesFact(a, "damage", 1), rulesFact(b, "damage", 9), rulesFact(b, "death", 1), rulesFact(b, "capture", math.MaxInt32)}
	if err != nil || next != want || counter != nil {
		t.Fatalf("capture changed: %+v / %+v / %v", next, counter, err)
	}
	combatPipelineAssertBytes(t, Outcome{Unit: next.Unit, Facts: facts}, Outcome{Unit: want.Unit, Facts: wantFacts})
	for _, winners := range []map[UnitID]int32{nil, {2: 0}, {2: -1}, {2: f.Unit.Faction}} {
		next, facts, counter, err := combatPipelineCompare(t, f, Siege, hits, winners, true)
		if err == nil || next != f || facts != nil || counter != nil {
			t.Fatalf("invalid conqueror partially settled: %+v / %+v / %+v / %v", next, facts, counter, err)
		}
	}
	// Validation still covers the whole mailbox, even entries after a lethal
	// hit that the damage loop would never reach. MaxStat remains a hard limit.
	for _, primary := range []bool{true, false} {
		f.Unit.City = false
		kill := rulesHit(Clash, 1, 1, 30, MaxStat)
		for _, amount := range []int64{-1, MaxStat + 1, math.MaxInt64} {
			bad := rulesHit(Clash, 2, 2, 30, amount)
			next, facts, counter, err := combatPipelineCompare(t, f, Clash, []Hit{bad, kill}, nil, primary)
			if err == nil || next != f || facts != nil || counter != nil {
				t.Fatalf("late invalid damage %d partially settled: %+v / %+v / %+v / %v", amount, next, facts, counter, err)
			}
		}
	}
}

func TestCombatPipelineLegacyDifferentialBytes(t *testing.T) {
	// Include endpoints and values around basis-point boundaries. Neutral
	// pipeline scaling must preserve every integer, including MaxStat.
	edges := []int64{0, 1, 2, 9_999, 10_000, 10_001, MaxStat / 2, MaxStat - 1, MaxStat}
	rng := rand.New(rand.NewSource(731))
	stat := func() int64 {
		if rng.Intn(2) == 0 {
			return edges[rng.Intn(len(edges))]
		}
		return rng.Int63n(MaxStat + 1)
	}
	for _, mode := range []struct {
		phase   Phase
		primary bool
	}{{Intercept, true}, {Clash, true}, {Siege, true}, {Intercept, false}, {Clash, false}} {
		for sample := 0; sample < 256; sample++ {
			t.Run(fmt.Sprintf("phase_%d/primary_%t/sample_%d", mode.phase, mode.primary, sample), func(t *testing.T) {
				f := phaseFrame{Unit: Unit{
					ID: math.MaxInt64, Zone: math.MaxInt32, Epoch: math.MaxUint64, Round: math.MaxUint64,
					HP: stat(), Shield: stat(), Power: stat(), Counter: stat(),
					Faction: math.MaxInt32, City: mode.phase == Siege, Actions: math.MaxUint16,
				}, CounterUsed: rng.Intn(2) == 0}
				hits := make([]Hit, rng.Intn(13))
				factions := make(map[UnitID]int32, len(hits))
				for i := range hits {
					line := uint64(2*i + 1)
					if i == len(hits)-1 {
						line = math.MaxUint64
					}
					source := UnitID(i + 1)
					hits[i] = Hit{Key: TaskKey{Plan: "pipeline_oracle", Round: f.Unit.Round, Phase: mode.phase, Line: line}, Source: source, Target: f.Unit.ID, Damage: stat()}
					factions[source] = int32(i + 1)
				}
				rng.Shuffle(len(hits), func(i, j int) { hits[i], hits[j] = hits[j], hits[i] })
				if _, _, _, err := combatPipelineCompare(t, f, mode.phase, hits, factions, mode.primary); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestCombatPipelineComputeRemainsPureProposal(t *testing.T) {
	source, target := rulesUnit(1), rulesUnit(2)
	source.HP, source.Power, source.Shield = 7, MaxStat, MaxStat
	target.HP, target.Shield = MaxStat, MaxStat
	key := rulesHit(Clash, math.MaxUint64, 1, 2, 0).Key
	task := Task{Key: key, Source: source, Target: target}
	before := task
	want := Hit{Key: key, Source: source.ID, Target: target.ID, Damage: 7}
	for attempt := 0; attempt < 2; attempt++ {
		got, err := DefaultCompute(context.Background(), task)
		if err != nil || got != want || task != before {
			t.Fatalf("compute applied damage or changed its proposal: %+v / %+v / %v", task, got, err)
		}
	}
	next, facts, _, err := combatPipelineCompare(t, phaseFrame{Unit: target}, Clash, []Hit{want}, nil, true)
	if err != nil || next.Unit.HP != target.HP || next.Unit.Shield != target.Shield-7 || !slices.Equal(facts, []Fact{rulesFact(want, "shield", 7)}) {
		t.Fatalf("proposal was not applied exactly once at settlement: %+v / %+v / %v", next, facts, err)
	}
}
