package worldtbs

import (
	"context"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func effectsCacheResolveCompare(t *testing.T, p Plan, starts map[UnitID]Unit, compute Compute) ([]Outcome, []Hit) {
	t.Helper()
	beforePlan, beforeStarts := effectsCacheJSON(t, p), maps.Clone(starts)
	var cachedTasks, oracleTasks []Task
	wrap := func(tasks *[]Task) Compute {
		if compute == nil {
			return nil
		}
		return func(ctx context.Context, task Task) (Hit, error) {
			*tasks = append(*tasks, task)
			return compute(ctx, task)
		}
	}
	got, tape, gotErr := resolveEffects(context.Background(), p, starts, wrap(&cachedTasks))
	want, wantTape, wantErr := resolveEffectsUsing(context.Background(), p, starts, wrap(&oracleTasks), nil)
	effectsCacheSameError(t, gotErr, wantErr)
	if gotErr != nil {
		t.Fatalf("invalid resolve differential fixture: %v", gotErr)
	}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(tape, wantTape) || !reflect.DeepEqual(cachedTasks, oracleTasks) {
		t.Fatalf("cached/oracle ordered result or callback drift:\ncached=%+v\noracle=%+v\ntape=%+v\noracleTape=%+v", got, want, tape, wantTape)
	}
	if effectsCacheJSON(t, got) != effectsCacheJSON(t, want) || effectsCacheJSON(t, tape) != effectsCacheJSON(t, wantTape) {
		t.Fatal("cached/oracle serialized outcomes or proposal tape differ")
	}
	if effectsCacheJSON(t, p) != beforePlan || !maps.Equal(starts, beforeStarts) {
		t.Fatal("resolver changed caller plan or snapshots")
	}
	return got, tape
}

func effectsCacheNextPlan(rows []Outcome, orders ...Order) (Plan, map[UnitID]Unit) {
	units := make([]Unit, 0, len(rows))
	for _, row := range rows {
		units = append(units, row.Unit)
	}
	return effectsResolvePlan(units, orders...)
}

func TestEffectsCacheResolveMultiphaseChainAndCloseDifferential(t *testing.T) {
	for _, seed := range []string{strings.Repeat("0", 64), strings.Repeat("1", 64)} {
		t.Run(seed[:1], func(t *testing.T) {
			a, b, c := effectsResolveUnit(1), effectsCacheUnit(t, EffectShield, EffectDOT), effectsResolveUnit(3)
			a.Round, c.Round = b.Round, b.Round
			a.HP, a.Power, a.VampBP, a.CriticalChanceBP = 40, 100, 6000, 5000
			b.Power, b.Counter, b.ReflectBP, b.Actions = 20, 15, 5000, 8
			p, starts := effectsResolvePlan([]Unit{c, b, a},
				effectsResolveOrder(1, Intercept, 1, 2, 1),
				effectsResolveOrder(2, Clash, 2, 1, 1),
				effectsResolveOrder(3, Clash, 1, 3, 2))
			p.ID, p.CombatSeed = "cache-multiphase-"+seed[:1], seed
			p.Chains = []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 7000}}
			p.Statuses = []StatusIntent{
				{ID: 2, Source: 2, Target: 2, Kind: EffectShield, Amount: 4, Rounds: 1},
				{ID: 1, Source: 1, Target: 3, Kind: EffectDOT, Amount: 3, Rounds: 1},
			}
			rows, tape := effectsCacheResolveCompare(t, p, starts, DefaultCompute)
			if len(tape) != 3 || len(effectsResolveFacts(rows, FactChainAttempt)) == 0 || len(effectsResolveFacts(rows, FactReflectAttempt)) == 0 || len(effectsResolveFacts(rows, FactEffectAttempt)) != 2 {
				t.Fatal("multiphase fixture did not exercise chains, feedback and close", rows, tape)
			}
		})
	}
}

func TestEffectsCacheResolveReflectionBeforeVampDifferential(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsCacheUnit(t, EffectShield)
	a.Round = b.Round
	a.HP, a.VampBP = 10, 10000
	b.HP, b.ReflectBP = 20, 10000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsCacheResolveCompare(t, p, starts, effectsResolveRaw(32))
	if effectsResolveRow(t, rows, 1).Unit.HP != 0 || effectsResolveRow(t, rows, 2).Unit.HP != 0 || effectsResolveSum(rows, FactVampSuppressed) != 20 || effectsResolveSum(rows, FactReflectDamage) != 10 {
		t.Fatal("fixture did not exercise fatal reflection before vamp", rows)
	}
}

func TestEffectsCacheResolveTemporaryShieldStagesDifferential(t *testing.T) {
	for _, stage := range []string{"primary", "counter", "chain", "reflect"} {
		t.Run(stage, func(t *testing.T) {
			a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
			a.Round, b.Round, c.Round = 1, 1, 1
			b.Shield = 11
			b, _ = effectsStateTestApply(t, a, b,
				effectsStateTestIntent(1, EffectShield, 5, 1), effectsStateTestIntent(2, EffectShield, 8, 2))
			order := effectsResolveOrder(1, Clash, 1, 2, 1)
			switch stage {
			case "counter":
				a.Counter = 7
				order = effectsResolveOrder(1, Clash, 2, 1, 1)
			case "chain":
				order = effectsResolveOrder(1, Clash, 1, 3, 1)
			case "reflect":
				a.ReflectBP = 10000
				order = effectsResolveOrder(1, Clash, 2, 1, 1)
			}
			p, starts := effectsResolvePlan([]Unit{a, b, c}, order)
			if stage == "chain" {
				p.Chains = []Chain{{Line: 1, Targets: []UnitID{2}, RateBP: 10000}}
			}
			rows, _ := effectsCacheResolveCompare(t, p, starts, effectsResolveRaw(7))
			if got := effectsResolveRow(t, rows, 2).Unit; got.HP != 100 || got.Shield != 17 {
				t.Fatal("shield stage fixture did not debit temporary pools", got)
			}
			for round := uint64(3); round <= 4; round++ {
				p, starts = effectsCacheNextPlan(rows)
				rows, _ = effectsCacheResolveCompare(t, p, starts, nil)
				want := int64(17)
				if round == 4 {
					want = 11
				}
				if effectsResolveRow(t, rows, 2).Unit.Shield != want {
					t.Fatal("temporary FIFO/expiry fixture drift", round, rows)
				}
			}
		})
	}
}

func TestEffectsCacheResolveDOTExpiryWithdrawnAndHandoffDifferential(t *testing.T) {
	t.Run("expiry_precedes_dot", func(t *testing.T) {
		a, b := effectsStateTestUnit(1), effectsStateTestUnit(2)
		b, _ = effectsStateTestApply(t, a, b,
			effectsStateTestIntent(1, EffectShield, 10, 1), effectsStateTestIntent(2, EffectDOT, 5, 2))
		p, starts := effectsResolvePlan([]Unit{a, b})
		rows, _ := effectsCacheResolveCompare(t, p, starts, nil)
		p, starts = effectsCacheNextPlan(rows)
		rows, _ = effectsCacheResolveCompare(t, p, starts, nil)
		if got := effectsResolveRow(t, rows, 2).Unit; got.HP != 95 || got.Shield != 0 {
			t.Fatal("expiry/DOT fixture drift", got)
		}
	})
	for _, absent := range []bool{false, true} {
		name := "dead_source_withdrawn_target"
		if absent {
			name = "absent_source_withdrawn_target"
		}
		t.Run(name, func(t *testing.T) {
			a, b := effectsStateTestUnit(1), effectsStateTestUnit(2)
			a.Penetration, b.Armor = 50, 150
			intent := effectsStateTestIntent(1, EffectDOT, 20, 1)
			intent.DamageType = combat.DamageTypePhysical
			b, _ = effectsStateTestApply(t, a, b, intent)
			a.HP, a.Penetration = 0, 0
			units := []Unit{b}
			if !absent {
				units = append(units, a)
			}
			p, starts := effectsResolvePlan(units)
			p.Withdrawn = []UnitID{2}
			rows, _ := effectsCacheResolveCompare(t, p, starts, nil)
			if effectsResolveRow(t, rows, 2).Unit.HP != 90 {
				t.Fatal("persisted penetration/source fixture drift", rows)
			}
		})
	}
	t.Run("dot_death_zero_proposals", func(t *testing.T) {
		a, b := effectsStateTestUnit(1), effectsCacheUnit(t, EffectDOT)
		b.HP, b.ReflectBP, b.Counter = 3, 10000, 100
		p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
		rows, tape := effectsCacheResolveCompare(t, p, starts, func(context.Context, Task) (Hit, error) {
			t.Fatal("open DOT death must suppress the proposal callback")
			return Hit{}, nil
		})
		if len(tape) != 1 || tape[0].Damage != 0 || effectsResolveRow(t, rows, 2).Unit.HP != 0 {
			t.Fatal("DOT death fixture drift", rows, tape)
		}
	})
	t.Run("dead_handoff_and_withdrawn", func(t *testing.T) {
		a, b, c := effectsStateTestUnit(1), effectsCacheUnit(t, EffectDOT), effectsStateTestUnit(3)
		a.HP = 0
		p, starts := effectsResolvePlan([]Unit{c, b, a})
		p.Withdrawn = []UnitID{2, 1}
		p.Members[2].MoveTo = 4
		rows, _ := effectsCacheResolveCompare(t, p, starts, nil)
		if got := effectsResolveRow(t, rows, 1).Unit; got.Zone != 4 || got.Epoch != 2 || got.HP != 0 {
			t.Fatal("dead handoff fixture drift", got)
		}
		if effectsResolveRow(t, rows, 2).Unit.HP != 97 {
			t.Fatal("withdrawn target skipped open effects", rows)
		}
	})
	t.Run("city_shield_capture", func(t *testing.T) {
		a, b, city := effectsStateTestUnit(1), effectsStateTestUnit(2), effectsStateTestUnit(3)
		city.City, city.HP, city.ReflectBP = true, 10, 10000
		intent := effectsStateTestIntent(1, EffectShield, 5, 2)
		intent.Target = 3
		city, _ = effectsStateTestApply(t, a, city, intent)
		p, starts := effectsResolvePlan([]Unit{a, b, city}, effectsResolveOrder(90, Siege, 1, 3, 1), effectsResolveOrder(10, Siege, 2, 3, 1))
		rows, _ := effectsCacheResolveCompare(t, p, starts, effectsResolveRaw(20))
		if effectsResolveRow(t, rows, 3).Unit.Faction != 2 || len(effectsResolveFacts(rows, FactCapture)) != 1 {
			t.Fatal("city shield/capture fixture drift", rows)
		}
	})
}

func TestEffectsCacheResolveCloseSuppressionDifferential(t *testing.T) {
	a, b, c := effectsStateTestUnit(1), effectsCacheUnit(t, EffectShield), effectsStateTestUnit(3)
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Statuses = []StatusIntent{
		{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 10, Rounds: 1},
		{ID: 2, Source: 2, Target: 3, Kind: EffectSilence, Rounds: 1},
		{ID: 3, Source: 3, Target: 2, Kind: EffectDOT, Amount: 7, Rounds: 1},
	}
	rows, _ := effectsCacheResolveCompare(t, p, starts, effectsResolveRaw(112))
	if len(effectsResolveFacts(rows, FactEffectSuppressed)) != 3 || len(effectsResolveFacts(rows, FactEffectApplied)) != 0 {
		t.Fatal("close dead-endpoint suppression fixture drift", rows)
	}
}

func TestEffectsCacheRulesAndRosterDoNotBypassAdmission(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield)
	p, starts := effectsResolvePlan([]Unit{base})
	for _, tc := range []struct {
		name   string
		change func(*Plan, map[UnitID]Unit)
	}{
		{"unsupported_profile", func(p *Plan, _ map[UnitID]Unit) { p.CombatProfile = "unsupported" }},
		{"v1_effects", func(p *Plan, _ map[UnitID]Unit) { p.CombatProfile, p.RuleID = SkillCombatV1, DefaultCombatRuleID }},
		{"legacy_effects", func(p *Plan, _ map[UnitID]Unit) { p.CombatProfile, p.CombatSeed, p.RuleID = "", "", DefaultRuleID }},
		{"short_seed", func(p *Plan, _ map[UnitID]Unit) { p.CombatSeed = "0" }},
		{"uppercase_seed", func(p *Plan, _ map[UnitID]Unit) { p.CombatSeed = strings.Repeat("A", 64) }},
		{"missing_critical_seed", func(p *Plan, m map[UnitID]Unit) { p.CombatSeed = ""; u := m[2]; u.CriticalChanceBP = 1; m[2] = u }},
		{"invalid_scalar", func(_ *Plan, m map[UnitID]Unit) { u := m[2]; u.MaxHP = -1; m[2] = u }},
		{"mismatched_map_id", func(_ *Plan, m map[UnitID]Unit) { u := m[2]; u.ID = 3; m[2] = u }},
	} {
		t.Run("rules/"+tc.name, func(t *testing.T) {
			d := &effectsDecoder{}
			if _, err := newCombatRulesUsing(p, starts, d); err != nil {
				t.Fatal(err)
			}
			q, m := p, maps.Clone(starts)
			tc.change(&q, m)
			_, want := newCombatRulesUsing(q, m, nil)
			_, got := newCombatRulesUsing(q, m, d)
			if want == nil {
				t.Fatal("bad rule fixture was accepted")
			}
			effectsCacheSameError(t, got, want)
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*Plan, map[UnitID]Unit)
	}{
		{"route_zone", func(p *Plan, _ map[UnitID]Unit) { p.Members[0].Zone++ }},
		{"route_epoch", func(p *Plan, _ map[UnitID]Unit) { p.Members[0].Epoch++ }},
		{"stale_round", func(p *Plan, _ map[UnitID]Unit) { p.Round-- }},
		{"skipped_v2_round", func(p *Plan, _ map[UnitID]Unit) { p.Round++ }},
		{"old_profile", func(p *Plan, _ map[UnitID]Unit) { p.CombatProfile = SkillCombatV1 }},
		{"missing_critical_seed", func(p *Plan, m map[UnitID]Unit) { p.CombatSeed = ""; u := m[2]; u.CriticalChanceBP = 1; m[2] = u }},
		{"maxhp", func(_ *Plan, m map[UnitID]Unit) { u := m[2]; u.MaxHP = 0; m[2] = u }},
		{"city_handoff", func(p *Plan, m map[UnitID]Unit) { p.Members[0].MoveTo = 4; u := m[2]; u.City = true; m[2] = u }},
		{"exhausted_handoff", func(p *Plan, m map[UnitID]Unit) {
			p.Members[0].MoveTo, p.Members[0].Epoch = 4, math.MaxUint64
			u := m[2]
			u.Epoch = math.MaxUint64
			m[2] = u
		}},
		{"mismatched_snapshot", func(_ *Plan, m map[UnitID]Unit) { u := m[2]; u.ID = 3; m[2] = u }},
	} {
		t.Run("roster/"+tc.name, func(t *testing.T) {
			d := &effectsDecoder{}
			if err := validateRosterUsing(p, starts, d); err != nil {
				t.Fatal(err)
			}
			q, m := p, maps.Clone(starts)
			q.Members = slices.Clone(p.Members)
			tc.change(&q, m)
			want := validateRosterUsing(q, m, nil)
			if want == nil {
				t.Fatal("bad roster fixture was accepted")
			}
			effectsCacheSameError(t, validateRosterUsing(q, m, d), want)
		})
	}
	// Cache hits must not freeze a previously derived random stream/domain.
	d := &effectsDecoder{}
	first, err := newCombatRulesUsing(p, starts, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"plan", "rule", "seed"} {
		q := p
		switch field {
		case "plan":
			q.ID += "-other"
		case "rule":
			q.RuleID = "custom.cache.rules"
		case "seed":
			q.CombatSeed = strings.Repeat("1", 64)
		}
		got, gotErr := newCombatRulesUsing(q, starts, d)
		want, wantErr := newCombatRulesUsing(q, starts, nil)
		effectsCacheSameError(t, gotErr, wantErr)
		if gotErr != nil || !reflect.DeepEqual(got, want) || got.key == first.key {
			t.Fatal("warm state bypassed random domain separation", field, gotErr)
		}
	}
}

func TestEffectsCacheFreshProofRejectsTamperedStateAndTape(t *testing.T) {
	a, b := effectsStateTestUnit(1), effectsCacheUnit(t, EffectShield)
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	var err error
	p, err = NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	rows, tape := effectsCacheResolveCompare(t, p, starts, effectsResolveRaw(20))
	proof := EffectsSettlement{Front: p.Members[0].ID, Proposals: tape}
	front := effectsFrontProof{plan: p, starts: starts}
	if _, err := replayEffectsProof(&front, proof); err != nil {
		t.Fatal("valid independent proof rejected", err)
	}
	// A preceding successful resolve must not confer authority on changed raw
	// bytes or scalar context when the proof independently replays snapshots.
	for _, change := range []func(*Unit){
		func(u *Unit) { u.EffectsState = " " + u.EffectsState },
		func(u *Unit) { u.Shield = 0 },
	} {
		badFront := front
		badFront.starts = maps.Clone(starts)
		u := badFront.starts[2]
		change(&u)
		badFront.starts[2] = u
		if _, err := replayEffectsProof(&badFront, proof); err == nil {
			t.Fatal("fresh proof trusted an earlier resolved state")
		}
	}
	badTape := proof
	badTape.Proposals = slices.Clone(tape)
	badTape.Proposals[0].Source = 999
	if _, err := replayEffectsProof(&front, badTape); err == nil {
		t.Fatal("fresh proof accepted a forged tape endpoint")
	}
	store, err := NewMemoryStore([]Unit{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin(p); err != nil {
		t.Fatal(err)
	}
	if err := store.SealEffects(p.ID, proof); err != nil {
		t.Fatal(err)
	}
	divergent := proof
	divergent.Proposals = slices.Clone(tape)
	divergent.Proposals[0].Damage++
	if err := store.SealEffects(p.ID, divergent); err == nil {
		t.Fatal("already sealed proof accepted divergent tape after a cached resolve")
	}
	for _, row := range rows {
		if err := store.Commit(p.ID, row); err != nil {
			t.Fatal("rejected proof contaminated the original sealed projection", err)
		}
	}
}
