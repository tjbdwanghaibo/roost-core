package worldtbs

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func effectsResolveUnit(id UnitID) Unit {
	return Unit{ID: id, Zone: 1, Epoch: 1, HP: 100, MaxHP: 100, Power: 20, Faction: int32(id), Actions: 8}
}

func effectsResolvePlan(units []Unit, orders ...Order) (Plan, map[UnitID]Unit) {
	p := Plan{ID: "effects-resolve", RuleID: DefaultEffectsRuleID, Round: units[0].Round + 1,
		CombatProfile: SkillCombatV2, CombatSeed: strings.Repeat("0", 64), Orders: orders}
	starts := make(map[UnitID]Unit, len(units))
	for _, u := range units {
		p.Members = append(p.Members, Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
		starts[u.ID] = u
	}
	return p, starts
}

func effectsResolveOrder(line uint64, phase Phase, source, target UnitID, slot uint16) Order {
	return Order{Line: line, Phase: phase, Source: source, Target: target, Slot: slot}
}

func effectsResolveRaw(amount int64) Compute {
	return func(_ context.Context, task Task) (Hit, error) {
		return Hit{Key: task.Key, Source: task.Source.ID, Target: task.Target.ID, Damage: amount}, nil
	}
}

func effectsResolveRun(t *testing.T, p Plan, starts map[UnitID]Unit, compute Compute) ([]Outcome, []Hit) {
	t.Helper()
	out, tape, err := resolveEffects(context.Background(), p, starts, compute)
	if err != nil {
		t.Fatal(err)
	}
	return out, tape
}

func effectsResolveRow(t *testing.T, rows []Outcome, id UnitID) Outcome {
	t.Helper()
	for _, row := range rows {
		if row.Unit.ID == id {
			return row
		}
	}
	t.Fatalf("missing unit %d", id)
	return Outcome{}
}

func effectsResolveFacts(rows []Outcome, kind string) []Fact {
	var result []Fact
	for _, row := range rows {
		for _, f := range row.Facts {
			if f.Kind == kind {
				result = append(result, f)
			}
		}
	}
	return result
}

func effectsResolveSum(rows []Outcome, kind string) int64 {
	var amount int64
	for _, f := range effectsResolveFacts(rows, kind) {
		amount += f.Amount
	}
	return amount
}

func TestEffectsResolveFormulaChannelsRoundingAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		channel                                            combat.DamageType
		raw, armor, magic, penetration, chance, multiplier int64
		hp, shield, wantHP, wantShield                     int64
	}{
		{name: "true_bypasses_resistance", raw: 100, armor: 900, magic: 800, hp: 200, wantHP: 100},
		{name: "physical", channel: combat.DamageTypePhysical, raw: 100, armor: 100, magic: 900, hp: 200, wantHP: 150},
		{name: "magical", channel: combat.DamageTypeMagical, raw: 100, armor: 900, magic: 100, hp: 200, wantHP: 150},
		{name: "penetration", channel: combat.DamageTypePhysical, raw: 100, armor: 150, penetration: 50, hp: 200, wantHP: 150},
		{name: "overpenetration", channel: combat.DamageTypeMagical, raw: 100, magic: 50, penetration: 100, hp: 200, wantHP: 100},
		{name: "floor_before_critical", channel: combat.DamageTypePhysical, raw: 3, armor: 100, chance: 10000, hp: 200, wantHP: 199},
		{name: "complete_mitigation", channel: combat.DamageTypePhysical, raw: 1, armor: 100, hp: 200, wantHP: 200},
		{name: "shield_before_health", raw: 50, hp: 100, shield: 30, wantHP: 80},
		{name: "critical_two_pools", raw: MaxStat, chance: 10000, hp: MaxStat, shield: MaxStat, wantHP: MaxStat / 2},
		{name: "largest_critical", raw: MaxStat, chance: 10000, multiplier: MaxStat, hp: MaxStat, shield: MaxStat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := effectsResolveUnit(1), effectsResolveUnit(2)
			a.DamageType, a.Penetration = tc.channel, tc.penetration
			a.CriticalChanceBP, a.CriticalMultiplierBP = tc.chance, tc.multiplier
			b.HP, b.MaxHP, b.Shield = tc.hp, tc.hp, tc.shield
			b.Armor, b.MagicResistance = tc.armor, tc.magic
			p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
			rows, tape := effectsResolveRun(t, p, starts, effectsResolveRaw(tc.raw))
			got := effectsResolveRow(t, rows, 2).Unit
			if got.HP != tc.wantHP || got.Shield != tc.wantShield || len(tape) != 1 || tape[0].Damage != tc.raw {
				t.Fatalf("pools/tape: %+v / %+v", got, tape)
			}
			if n := effectsResolveSum(rows, FactDamage) + effectsResolveSum(rows, FactShield); n != tc.hp+tc.shield-tc.wantHP-tc.wantShield || n > 2*MaxStat {
				t.Fatalf("actual loss %d does not reconcile", n)
			}
			if critical := effectsResolveSum(rows, FactCritical); (critical == 1) != (tc.chance == 10000) {
				t.Fatalf("critical receipt = %d", critical)
			}
		})
	}
}

func TestEffectsResolveMaxFeedbackIsBoundedByActualHealth(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, a.MaxHP, a.Shield, a.VampBP = MaxStat, MaxStat, MaxStat, 10000
	a.CriticalChanceBP, a.CriticalMultiplierBP = 10000, MaxStat
	b.HP, b.MaxHP, b.Shield, b.ReflectBP = MaxStat, MaxStat, MaxStat, 10000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(MaxStat))
	if effectsResolveSum(rows, FactShield)+effectsResolveSum(rows, FactDamage) != 2*MaxStat || effectsResolveSum(rows, FactReflectAttempt) != MaxStat || effectsResolveSum(rows, FactReflectShield) != MaxStat || effectsResolveSum(rows, FactVampAttempt) != MaxStat || effectsResolveSum(rows, FactVampHeal) != 0 {
		t.Fatal("maximum critical/feedback overflow or raw feedback amplification", rows)
	}
	if got := effectsResolveRow(t, rows, 1).Unit; got.HP != MaxStat || got.Shield != 0 {
		t.Fatal("maximum feedback pools", got)
	}
}

func TestEffectsResolveCriticalDomainFixedVector(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.CriticalChanceBP = 6000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rules, err := newCombatRules(p, starts)
	if err != nil {
		t.Fatal(err)
	}
	// Independently calculated HMAC-SHA256 values bind the profile, rule,
	// plan and seed; purpose and coordinates select the individual roll.
	if got := hex.EncodeToString(rules.key[:]); got != "9e9b604fe03100994db4425b7e469eb10c2e1c7c799f45bad5033e1956d241be" {
		t.Fatal("v2 random domain changed", got)
	}
	coords := []uint64{1, uint64(Clash), 1, 1, 2}
	if got := combat.RollValue(rules.key[:], "worldtbs.primary.critical.v1", coords...); got != 5579 {
		t.Fatal("primary vector", got)
	}
	if got := combat.RollValue(rules.key[:], "worldtbs.counter.critical.v1", coords...); got != 6090 {
		t.Fatal("counter vector", got)
	}
	b.Round = p.Round
	h := Hit{Key: TaskKey{Plan: p.ID, Round: p.Round, Phase: Clash, Line: 1}, Source: 1, Target: 2, Damage: 10}
	for _, primary := range []bool{true, false} {
		_, outcome, err := rules.resolve(b, h, primary)
		if err != nil || outcome.Critical != primary {
			t.Fatal("critical purpose was not independent", primary, outcome, err)
		}
	}
	for _, field := range []string{"plan", "rule", "seed", "profile"} {
		other := p
		otherStarts := maps.Clone(starts)
		switch field {
		case "plan":
			other.ID += "-other"
		case "rule":
			other.RuleID = "custom.effects.rules"
		case "seed":
			other.CombatSeed = strings.Repeat("1", 64)
		case "profile":
			other.CombatProfile = SkillCombatV1
			other.RuleID = DefaultCombatRuleID
			for id, u := range otherStarts {
				u.MaxHP = 0
				otherStarts[id] = u
			}
		}
		r, err := newCombatRules(other, otherStarts)
		if err != nil || r.key == rules.key {
			t.Fatal("random domain not separated", field, err)
		}
	}
}

func TestEffectsResolveTapeOrderDiffersFromRecipientLineOrder(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	b.HP = 10
	p, starts := effectsResolvePlan([]Unit{c, b, a}, effectsResolveOrder(10, Clash, 3, 2, 1), effectsResolveOrder(90, Clash, 1, 2, 1))
	var called []uint64
	compute := func(ctx context.Context, task Task) (Hit, error) {
		called = append(called, task.Key.Line)
		if task.Target.HP != 10 {
			t.Fatal("callback saw already-settled target", task.Target)
		}
		return effectsResolveRaw(10)(ctx, task)
	}
	rows, tape := effectsResolveRun(t, p, starts, compute)
	if !slices.Equal(called, []uint64{90, 10}) || len(tape) != 2 || tape[0].Key.Line != 90 || tape[1].Key.Line != 10 {
		t.Fatalf("proposal tape did not follow normalized orders: %v / %+v", called, tape)
	}
	lost := effectsResolveFacts(rows, FactDamage)
	if len(lost) != 1 || lost[0].Line != 10 || lost[0].Source != 3 || lost[0].Stage != "primary" {
		t.Fatal("root settlement ignored recipient Line ordering", lost)
	}
	if rows[0].Unit.ID != 1 || rows[1].Unit.ID != 2 || rows[2].Unit.ID != 3 {
		t.Fatal("unsorted outcomes", rows)
	}
	if skipped := effectsResolveFacts(rows, FactHitSuppressed); len(skipped) != 1 || skipped[0].Line != 90 || skipped[0].Amount != 10 {
		t.Fatal("late overkill not explicitly suppressed", skipped)
	}
}

func TestEffectsResolvePhaseSnapshotsAndDeadEndpointTape(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.HP, a.Power, b.Power, c.Power = 10, 100, 15, 1
	p, starts := effectsResolvePlan([]Unit{a, b, c},
		effectsResolveOrder(1, Intercept, 2, 1, 1),
		effectsResolveOrder(2, Intercept, 1, 2, 1),
		effectsResolveOrder(3, Clash, 1, 3, 2),
		effectsResolveOrder(4, Clash, 3, 1, 1))
	var calls []uint64
	compute := func(ctx context.Context, task Task) (Hit, error) {
		calls = append(calls, task.Key.Line)
		return DefaultCompute(ctx, task)
	}
	rows, tape := effectsResolveRun(t, p, starts, compute)
	if !slices.Equal(calls, []uint64{2, 1}) || len(tape) != 4 || tape[2].Damage != 0 || tape[3].Damage != 0 {
		t.Fatalf("dead callback or missing zero tape: %v / %+v", calls, tape)
	}
	if effectsResolveRow(t, rows, 2).Unit.HP != 90 || effectsResolveRow(t, rows, 1).Unit.HP != 0 {
		t.Fatal("same-phase issued attack died with its source", rows)
	}
}

func TestEffectsResolveLaterPhaseUsesHealedSnapshot(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.HP, a.Power, a.VampBP = 40, 100, 10000
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Intercept, 1, 2, 1), effectsResolveOrder(2, Clash, 1, 3, 2))
	var sourceHP []int64
	rows, tape := effectsResolveRun(t, p, starts, func(ctx context.Context, task Task) (Hit, error) {
		sourceHP = append(sourceHP, task.Source.HP)
		return DefaultCompute(ctx, task)
	})
	if !slices.Equal(sourceHP, []int64{40, 80}) || tape[1].Damage != 80 || effectsResolveRow(t, rows, 1).Unit.HP != 100 {
		t.Fatal("phase freeze omitted preceding phase heal", sourceHP, tape, rows)
	}
}

func TestEffectsResolveRootKillReflectsBeforeVampNoResurrection(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, a.VampBP, a.Armor, a.MagicResistance = 10, 10000, MaxStat, MaxStat
	b.HP, b.ReflectBP = 20, 10000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if effectsResolveRow(t, rows, 1).Unit.HP != 0 || effectsResolveRow(t, rows, 2).Unit.HP != 0 {
		t.Fatal("death/vamp ordering", rows)
	}
	if effectsResolveSum(rows, FactReflectDamage) != 10 || effectsResolveSum(rows, FactVampAttempt) != 20 || effectsResolveSum(rows, FactVampSuppressed) != 20 || len(effectsResolveFacts(rows, FactVampHeal)) != 0 {
		t.Fatal("feedback receipts", rows)
	}
	facts := effectsResolveRow(t, rows, 1).Facts
	reflectAt, vampAt := -1, -1
	for i, f := range facts {
		if f.Kind == FactReflectDeath {
			reflectAt = i
		}
		if f.Kind == FactVampAttempt {
			vampAt = i
		}
		if f.Stage == "reflect" && (f.Cause != "primary" || f.Source != 2) {
			t.Fatal("dead reflector attribution", f)
		}
	}
	if reflectAt < 0 || vampAt <= reflectAt {
		t.Fatal("vamp preceded reflection", facts)
	}
}

func TestEffectsResolveFeedbackUsesActualHPNotRawOrShield(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, a.VampBP, a.Shield = 20, 5000, 10
	b.HP, b.Shield, b.ReflectBP = 7, 13, 5000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(100))
	got := effectsResolveRow(t, rows, 1).Unit
	if got.HP != 23 || got.Shield != 7 || effectsResolveSum(rows, FactReflectAttempt) != 3 || effectsResolveSum(rows, FactVampHeal) != 3 {
		t.Fatal("feedback did not floor actual 7 HP loss * 50%", got, rows)
	}
}

func TestEffectsResolveFullyShieldedRootStillChainsAndCounters(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.VampBP = 10000
	b.Shield, b.Counter, b.ReflectBP = 40, 7, 10000
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 5000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if effectsResolveRow(t, rows, 1).Unit.HP != 93 || effectsResolveRow(t, rows, 2).Unit.HP != 100 || effectsResolveRow(t, rows, 3).Unit.HP != 90 {
		t.Fatal("absorbed positive raw lost chain/counter", rows)
	}
	if len(effectsResolveFacts(rows, FactReflectAttempt)) != 0 || len(effectsResolveFacts(rows, FactVampAttempt)) != 0 {
		t.Fatal("shield loss incorrectly funded feedback", rows)
	}
}

func TestEffectsResolveChainRawFloorNoCriticalNoFeedbackNoCounter(t *testing.T) {
	a, b, c, d, e, f := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4), effectsResolveUnit(5), effectsResolveUnit(6)
	a.CriticalChanceBP, a.CriticalMultiplierBP, a.VampBP, a.DamageType = 10000, 20000, 10000, combat.DamageTypePhysical
	b.Shield = 100
	for _, u := range []*Unit{&c, &d, &e, &f} {
		u.Counter = 100
		u.ReflectBP = 10000
	}
	c.Armor = 100
	p, starts := effectsResolvePlan([]Unit{a, b, c, d, e, f}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3, 4, 5, 6}, RateBP: 5000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(15))
	if effectsResolveRow(t, rows, 2).Unit.Shield != 70 {
		t.Fatal("root critical missing", rows)
	}
	if got := effectsResolveFacts(rows, FactChainAttempt); len(got) != 4 || got[0].Amount != 7 || got[1].Amount != 3 || got[2].Amount != 1 || got[3].Amount != 0 {
		t.Fatal("chain did not decay previous raw", got)
	}
	for i, want := range []int64{97, 97, 99, 100} {
		if effectsResolveRow(t, rows, UnitID(i+3)).Unit.HP != want {
			t.Fatalf("hop %d channel/rounding", i+1)
		}
	}
	if effectsResolveRow(t, rows, 1).Unit.HP != 100 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 0 || len(effectsResolveFacts(rows, FactReflectAttempt)) != 0 || len(effectsResolveFacts(rows, FactVampAttempt)) != 0 {
		t.Fatal("chain generated feedback/counter", rows)
	}
	for _, fact := range effectsResolveFacts(rows, FactChainAttempt) {
		if fact.Hop < 1 || fact.Hop > 4 || fact.Source != 1 || fact.Line != 1 || fact.Stage != "chain" {
			t.Fatal("bad chain provenance", fact)
		}
	}
}

func TestEffectsResolveDeadChainLinkStopsWithoutRetarget(t *testing.T) {
	a, b, c, d, e := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4), effectsResolveUnit(5)
	c.HP = 5
	p, starts := effectsResolvePlan([]Unit{a, b, c, d, e}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 5, 3, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3, 4}, RateBP: 10000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(10))
	if effectsResolveRow(t, rows, 4).Unit.HP != 100 || len(effectsResolveFacts(rows, FactChainAttempt)) != 1 || effectsResolveSum(rows, FactChainSuppressed) != 10 {
		t.Fatal("dead chain link retargeted or continued", rows)
	}
}

func TestEffectsResolveChainKilledByOwnHopStillForwards(t *testing.T) {
	a, b, c, d := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4)
	c.HP = 1
	p, starts := effectsResolvePlan([]Unit{a, b, c, d}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3, 4}, RateBP: 5000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if effectsResolveRow(t, rows, 3).Unit.HP != 0 || effectsResolveRow(t, rows, 4).Unit.HP != 95 {
		t.Fatal("own-hop kill incorrectly broke chain", rows)
	}
}

func TestEffectsResolveChainWavesNotDepthFirst(t *testing.T) {
	a, b, c, d, e, f := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4), effectsResolveUnit(5), effectsResolveUnit(6)
	e.HP = 5
	p, starts := effectsResolvePlan([]Unit{a, b, c, d, e, f}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 3, 4, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{6, 5}, RateBP: 10000}, {Line: 2, Targets: []UnitID{5, 6}, RateBP: 10000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(10))
	facts := effectsResolveRow(t, rows, 5).Facts
	var attempts []Fact
	for _, fact := range facts {
		if fact.Kind == FactChainAttempt {
			attempts = append(attempts, fact)
		}
	}
	if len(attempts) != 2 || attempts[0].Line != 2 || attempts[0].Hop != 1 || attempts[1].Line != 1 || attempts[1].Hop != 2 {
		t.Fatal("chains were not breadth-first", facts)
	}
}

func TestEffectsResolveChainsFinishBeforeCounterSelection(t *testing.T) {
	a, b, c, d := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4)
	b.HP, b.Counter = 10, 100
	p, starts := effectsResolvePlan([]Unit{a, b, c, d}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 3, 4, 1))
	p.Chains = []Chain{{Line: 2, Targets: []UnitID{2}, RateBP: 10000}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(5))
	if effectsResolveRow(t, rows, 2).Unit.HP != 0 || effectsResolveRow(t, rows, 1).Unit.HP != 100 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 0 {
		t.Fatal("chain-killed recipient issued counter", rows)
	}
}

func TestEffectsResolveCounterFirstPositiveRootAndOncePerRound(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	b.Counter = 7
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(10, Intercept, 1, 2, 1), effectsResolveOrder(20, Intercept, 3, 2, 1), effectsResolveOrder(30, Clash, 1, 2, 2))
	rows, tape := effectsResolveRun(t, p, starts, func(ctx context.Context, task Task) (Hit, error) {
		n := int64(1)
		if task.Key.Line == 10 {
			n = 0
		}
		return effectsResolveRaw(n)(ctx, task)
	})
	counter := effectsResolveFacts(rows, FactCounterAttempt)
	if len(tape) != 3 || tape[0].Damage != 0 || len(counter) != 1 || counter[0].Unit != 3 || counter[0].Line != 20 || counter[0].Phase != Intercept || effectsResolveRow(t, rows, 1).Unit.HP != 100 {
		t.Fatal("wrong counter selection or per-phase reset", counter, rows)
	}
}

func TestEffectsResolveMitigatedPositiveRootSelectsCounter(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.DamageType = combat.DamageTypePhysical
	b.Armor, b.Counter = 100, 7
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(1))
	if effectsResolveRow(t, rows, 2).Unit.HP != 100 || effectsResolveRow(t, rows, 1).Unit.HP != 93 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 1 {
		t.Fatal("zero effective root lost counter", rows)
	}
}

func TestEffectsResolveCounterUsesFrozenOffenseNotSurvivingHP(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.MagicResistance, a.Shield = 150, 2
	b.HP, b.Counter, b.Penetration, b.CriticalChanceBP, b.DamageType = 2, 9, 50, 10000, combat.DamageTypeMagical
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(1))
	if effectsResolveRow(t, rows, 1).Unit.HP != 96 || effectsResolveRow(t, rows, 1).Unit.Shield != 0 || effectsResolveRow(t, rows, 2).Unit.HP != 1 || effectsResolveSum(rows, FactCounterAttempt) != 9 || effectsResolveSum(rows, FactCounterCritical) != 1 {
		t.Fatal("counter source/recipient projection", rows)
	}
}

func TestEffectsResolveIssuedCounterSurvivesSourceDeath(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, b.HP, a.Counter, b.Counter = 2, 2, 20, 20
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 2, 1, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(1))
	if effectsResolveRow(t, rows, 1).Unit.HP != 0 || effectsResolveRow(t, rows, 2).Unit.HP != 0 || len(effectsResolveFacts(rows, FactCounterDamage)) != 2 {
		t.Fatal("issued counter canceled on subsequent source death", rows)
	}
}

func TestEffectsResolveCounterAlsoFundsReflectionAndVamp(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.ReflectBP = 5000
	b.HP, b.Counter, b.VampBP = 50, 10, 10000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(1))
	if effectsResolveRow(t, rows, 1).Unit.HP != 90 || effectsResolveRow(t, rows, 2).Unit.HP != 54 {
		t.Fatal("counter feedback arithmetic/order", rows)
	}
	for _, kind := range []string{FactReflectAttempt, FactVampAttempt} {
		facts := effectsResolveFacts(rows, kind)
		if len(facts) != 1 || facts[0].Cause != "counter" || facts[0].Line != 1 || facts[0].Unit != 2 {
			t.Fatal("counter feedback origin", kind, facts)
		}
	}
}

func TestEffectsResolveVampWaitsForAllPrimaryAndCounterDamage(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.HP, a.VampBP = 10, 10000
	b.Counter, b.ReflectBP = 20, 10000
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 1, 3, 2))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(10))
	if effectsResolveRow(t, rows, 1).Unit.HP != 0 || len(effectsResolveFacts(rows, FactVampSuppressed)) != 2 || len(effectsResolveFacts(rows, FactVampHeal)) != 0 {
		t.Fatal("early vamp rescued unit from counter", rows)
	}
	if effectsResolveSum(rows, FactReflectAttempt) != 10 || effectsResolveSum(rows, FactReflectSuppressed) != 10 || len(effectsResolveFacts(rows, FactReflectDamage)) != 0 {
		t.Fatal("reflection into counter-killed recipient was not explicitly suppressed", rows)
	}
}

func TestEffectsResolveReflectionNeverGeneratesRecursiveFeedback(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, a.ReflectBP, a.VampBP = 60, 10000, 10000
	b.ReflectBP, b.VampBP = 10000, 10000
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if effectsResolveRow(t, rows, 1).Unit.HP != 60 || effectsResolveRow(t, rows, 2).Unit.HP != 80 || len(effectsResolveFacts(rows, FactReflectAttempt)) != 1 || len(effectsResolveFacts(rows, FactVampAttempt)) != 1 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 0 {
		t.Fatal("reflection recursively generated feedback", rows)
	}
}

func TestEffectsResolveVampCapAndFlooredFeedback(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		hp, raw, bp, wantHP, wantHeal int64
	}{
		{"cap_at_explicit_max", 99, 20, 10000, 100, 1},
		{"already_full", 100, 20, 10000, 100, 0},
		{"positive_rate_floors_to_zero", 90, 1, 1, 90, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := effectsResolveUnit(1), effectsResolveUnit(2)
			a.HP, a.VampBP = tc.hp, tc.bp
			p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
			rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(tc.raw))
			if effectsResolveRow(t, rows, 1).Unit.HP != tc.wantHP || effectsResolveSum(rows, FactVampHeal) != tc.wantHeal || len(effectsResolveFacts(rows, FactVampHeal)) != 1 || len(effectsResolveFacts(rows, FactVampSuppressed)) != 0 {
				t.Fatal("effective zero/cap indistinguishable from suppression", rows)
			}
		})
	}
}

func TestEffectsResolveZeroRootHasTapeButNoEffects(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.VampBP = 10000
	b.Counter, b.ReflectBP = 100, 10000
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 10000}}
	rows, tape := effectsResolveRun(t, p, starts, effectsResolveRaw(0))
	if len(tape) != 1 || tape[0].Damage != 0 {
		t.Fatal("lost zero root", tape)
	}
	for _, row := range rows {
		if row.Unit.HP != 100 {
			t.Fatal("zero raw changed health", rows)
		}
	}
	for _, kind := range []string{FactChainAttempt, FactCounterAttempt, FactReflectAttempt, FactVampAttempt} {
		if len(effectsResolveFacts(rows, kind)) != 0 {
			t.Fatal("zero root proc", kind, rows)
		}
	}
}

func TestEffectsResolveEndStatusesOnlyAffectFollowingRound(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Intercept, 1, 2, 1), effectsResolveOrder(2, Clash, 1, 2, 2))
	p.Statuses = []StatusIntent{{ID: 3, Source: 1, Target: 2, Kind: EffectDOT, Amount: 7, Rounds: 1}, {ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 20, Rounds: 1}, {ID: 2, Source: 1, Target: 2, Kind: EffectSilence, Rounds: 1}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	b = effectsResolveRow(t, rows, 2).Unit
	if b.HP != 60 || b.Shield != 20 || len(effectsResolveFacts(rows, FactEffectDOTAttempt)) != 0 {
		t.Fatal("end status affected its application round", rows)
	}
	if silent, err := EffectsSilenced(b); err != nil || silent {
		t.Fatal("early silence", silent, err)
	}
	applied := effectsResolveFacts(rows, FactEffectApplied)
	if len(applied) != 3 || applied[0].Effect != 1 || applied[1].Effect != 2 || applied[2].Effect != 3 {
		t.Fatal("end intents not in ID order", applied)
	}
	for _, fact := range applied {
		if fact.Stage != "close" {
			t.Fatal("wrong close stage", fact)
		}
	}
	a = effectsResolveRow(t, rows, 1).Unit
	p, starts = effectsResolvePlan([]Unit{a, b})
	rows, _ = effectsResolveRun(t, p, starts, nil)
	b = effectsResolveRow(t, rows, 2).Unit
	if b.HP != 60 || b.Shield != 13 {
		t.Fatal("round-open DOT did not hit new shield", rows)
	}
	if silent, err := EffectsSilenced(b); err != nil || !silent {
		t.Fatal("missing effective silence", silent, err)
	}
	a = effectsResolveRow(t, rows, 1).Unit
	p, starts = effectsResolvePlan([]Unit{a, b})
	rows, _ = effectsResolveRun(t, p, starts, nil)
	b = effectsResolveRow(t, rows, 2).Unit
	if b.HP != 60 || b.Shield != 0 || len(effectsResolveFacts(rows, FactEffectExpired)) != 3 {
		t.Fatal("one-round statuses did not expire", rows)
	}
	if silent, err := EffectsSilenced(b); err != nil || silent {
		t.Fatal("expired silence", silent, err)
	}
}

func TestEffectsResolveOpenExpiresShieldBeforeDOT(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	p, starts := effectsResolvePlan([]Unit{a, b})
	p.Statuses = []StatusIntent{{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 10, Rounds: 1}, {ID: 2, Source: 1, Target: 2, Kind: EffectDOT, Amount: 5, Rounds: 2}}
	rows, _ := effectsResolveRun(t, p, starts, nil)
	for round := uint64(2); round <= 3; round++ {
		a, b = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit
		p, starts = effectsResolvePlan([]Unit{a, b})
		rows, _ = effectsResolveRun(t, p, starts, nil)
	}
	b = effectsResolveRow(t, rows, 2).Unit
	if b.HP != 95 || b.Shield != 0 {
		t.Fatal("expired shield absorbed DOT or original grant subtracted", rows)
	}
	facts := effectsResolveRow(t, rows, 2).Facts
	if len(facts) < 3 || facts[0].Kind != FactEffectExpired || facts[0].Amount != 5 || facts[1].Kind != FactEffectDOTAttempt {
		t.Fatal("expire/DOT ordering", facts)
	}
}

func TestEffectsResolveOpenDOTDeathSkipsCallbacksAndHasNoFeedback(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.VampBP = 10000
	b.HP, b.ReflectBP, b.Counter = 5, 10000, 100
	p, starts := effectsResolvePlan([]Unit{a, b})
	p.Statuses = []StatusIntent{{ID: 1, Source: 1, Target: 2, Kind: EffectDOT, Amount: 5, Rounds: 1}}
	rows, _ := effectsResolveRun(t, p, starts, nil)
	a, b = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit
	p, starts = effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1), effectsResolveOrder(2, Clash, 2, 1, 1))
	calls := 0
	rows, tape := effectsResolveRun(t, p, starts, func(ctx context.Context, task Task) (Hit, error) { calls++; return effectsResolveRaw(100)(ctx, task) })
	if calls != 0 || len(tape) != 2 || tape[0].Damage != 0 || tape[1].Damage != 0 || effectsResolveRow(t, rows, 1).Unit.HP != 100 || effectsResolveRow(t, rows, 2).Unit.HP != 0 {
		t.Fatal("DOT-dead endpoints called custom compute", calls, tape, rows)
	}
	for _, kind := range []string{FactCounterAttempt, FactReflectAttempt, FactVampAttempt} {
		if len(effectsResolveFacts(rows, kind)) != 0 {
			t.Fatal("DOT generated feedback", kind, rows)
		}
	}
}

func TestEffectsResolvePersistedDOTWithAbsentOrDeadSourceAndWithdrawnTarget(t *testing.T) {
	for _, mode := range []string{"source_absent", "source_dead"} {
		t.Run(mode, func(t *testing.T) {
			a, b := effectsResolveUnit(1), effectsResolveUnit(2)
			a.Penetration, a.DamageType = 50, combat.DamageTypePhysical
			b.Armor = 150
			p, starts := effectsResolvePlan([]Unit{a, b})
			p.Statuses = []StatusIntent{{ID: 1, Source: 1, Target: 2, Kind: EffectDOT, Amount: 20, Rounds: 1, DamageType: combat.DamageTypePhysical}}
			rows, _ := effectsResolveRun(t, p, starts, nil)
			a, b = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit
			units := []Unit{b}
			if mode == "source_dead" {
				a.HP, a.Penetration = 0, 0
				units = append(units, a)
			}
			p, starts = effectsResolvePlan(units)
			p.Withdrawn = []UnitID{2}
			rows, _ = effectsResolveRun(t, p, starts, nil)
			if effectsResolveRow(t, rows, 2).Unit.HP != 90 || effectsResolveRow(t, rows, 2).Unit.Round != 2 {
				t.Fatal("persisted DOT read absent/live source or skipped withdrawal", rows)
			}
			facts := effectsResolveFacts(rows, FactEffectDOTDamage)
			if len(facts) != 1 || facts[0].Source != 1 || facts[0].Stage != "open" || facts[0].Effect == 0 {
				t.Fatal("DOT lost source/instance provenance", facts)
			}
		})
	}
}

func TestEffectsResolveSilenceLeavesOrdinaryAttacksCountersAndPassives(t *testing.T) {
	a, b := effectsResolveUnit(1), effectsResolveUnit(2)
	a.HP, a.VampBP = 50, 10000
	b.Counter = 7
	p, starts := effectsResolvePlan([]Unit{a, b})
	p.Statuses = []StatusIntent{{ID: 1, Source: 2, Target: 1, Kind: EffectSilence, Rounds: 1}, {ID: 2, Source: 1, Target: 2, Kind: EffectSilence, Rounds: 1}}
	rows, _ := effectsResolveRun(t, p, starts, nil)
	a, b = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit
	p, starts = effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
	rows, tape := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if tape[0].Damage != 20 || effectsResolveRow(t, rows, 1).Unit.HP != 63 || effectsResolveRow(t, rows, 2).Unit.HP != 80 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 1 || effectsResolveSum(rows, FactVampHeal) != 20 {
		t.Fatal("silence incorrectly disabled ordinary combat", rows, tape)
	}
	for _, row := range rows {
		if silent, err := EffectsSilenced(row.Unit); err != nil || !silent {
			t.Fatal("fixture not silenced", row, err)
		}
	}
}

func TestEffectsResolveEndStatusDeadEndpointsAreSuppressed(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1))
	p.Statuses = []StatusIntent{{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 10, Rounds: 1}, {ID: 2, Source: 2, Target: 3, Kind: EffectSilence, Rounds: 1}, {ID: 3, Source: 3, Target: 2, Kind: EffectDOT, Amount: 7, Rounds: 1}}
	rows, _ := effectsResolveRun(t, p, starts, effectsResolveRaw(100))
	if len(effectsResolveFacts(rows, FactEffectAttempt)) != 3 || len(effectsResolveFacts(rows, FactEffectSuppressed)) != 3 || len(effectsResolveFacts(rows, FactEffectApplied)) != 0 {
		t.Fatal("missing attempted/suppressed end receipts", rows)
	}
	for _, row := range rows {
		if row.Unit.EffectsState != "" || row.Unit.Shield != 0 {
			t.Fatal("dead endpoint admitted status", row)
		}
	}
}

func TestEffectsResolveTemporaryShieldFIFOForEveryDamageStage(t *testing.T) {
	for _, stage := range []string{"primary", "counter", "chain", "reflect"} {
		t.Run(stage, func(t *testing.T) {
			a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
			b.Shield = 11
			p, starts := effectsResolvePlan([]Unit{a, b, c})
			p.Statuses = []StatusIntent{{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 5, Rounds: 1}, {ID: 2, Source: 2, Target: 2, Kind: EffectShield, Amount: 8, Rounds: 2}}
			rows, _ := effectsResolveRun(t, p, starts, nil)
			a, b, c = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit, effectsResolveRow(t, rows, 3).Unit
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
			p, starts = effectsResolvePlan([]Unit{a, b, c}, order)
			if stage == "chain" {
				p.Chains = []Chain{{Line: 1, Targets: []UnitID{2}, RateBP: 10000}}
			}
			rows, _ = effectsResolveRun(t, p, starts, effectsResolveRaw(7))
			if got := effectsResolveRow(t, rows, 2).Unit; got.HP != 100 || got.Shield != 17 {
				t.Fatal("pool debit or aggregate double subtraction", got)
			}
			for round := uint64(3); round <= 4; round++ {
				a, b, c = effectsResolveRow(t, rows, 1).Unit, effectsResolveRow(t, rows, 2).Unit, effectsResolveRow(t, rows, 3).Unit
				p, starts = effectsResolvePlan([]Unit{a, b, c})
				rows, _ = effectsResolveRun(t, p, starts, nil)
				want := int64(17)
				if round == 4 {
					want = 11
				}
				if got := effectsResolveRow(t, rows, 2).Unit; got.Shield != want || got.HP != 100 {
					t.Fatal("expiry did not subtract FIFO remaining balance", round, got)
				}
			}
		})
	}
}

func TestEffectsResolveAllMembersAdvanceAndDeadHandoff(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.HP = 0
	p, starts := effectsResolvePlan([]Unit{c, b, a})
	p.Withdrawn = []UnitID{2, 1}
	p.Members[2].MoveTo = 4
	rows, tape := effectsResolveRun(t, p, starts, nil)
	if len(rows) != 3 || len(tape) != 0 {
		t.Fatal("lost isolated member", rows, tape)
	}
	for i, row := range rows {
		if row.Unit.ID != UnitID(i+1) || row.Unit.Round != 1 {
			t.Fatal("member not progressed exactly once", rows)
		}
	}
	got := effectsResolveRow(t, rows, 1).Unit
	if got.HP != 0 || got.Zone != 4 || got.Epoch != 2 {
		t.Fatal("dead boundary handoff", got)
	}
}

func TestEffectsResolveCityCaptureUsesCanonicalPrimaryLine(t *testing.T) {
	a, b, city := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	city.City, city.HP, city.Shield, city.Counter, city.ReflectBP = true, 10, 5, 100, 10000
	p, starts := effectsResolvePlan([]Unit{a, b, city}, effectsResolveOrder(90, Siege, 1, 3, 1), effectsResolveOrder(10, Siege, 2, 3, 1))
	rows, tape := effectsResolveRun(t, p, starts, effectsResolveRaw(20))
	if len(tape) != 2 || tape[0].Key.Line != 90 || effectsResolveRow(t, rows, 3).Unit.Faction != 2 || effectsResolveRow(t, rows, 2).Unit.HP != 90 || len(effectsResolveFacts(rows, FactCounterAttempt)) != 0 {
		t.Fatal("city capture/counter/reflection", rows, tape)
	}
	facts := effectsResolveFacts(rows, FactCapture)
	if len(facts) != 1 || facts[0].Line != 10 || facts[0].Amount != 2 || facts[0].Stage != "primary" {
		t.Fatal("capture causal line", facts)
	}
}

func TestEffectsResolveDoesNotMutateOrAliasCallerInputs(t *testing.T) {
	a, b, c, d := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3), effectsResolveUnit(4)
	p, starts := effectsResolvePlan([]Unit{d, c, b, a}, effectsResolveOrder(9, Clash, 1, 2, 2), effectsResolveOrder(8, Intercept, 1, 2, 1))
	p.Chains = []Chain{{Line: 9, Targets: []UnitID{3}, RateBP: 5000}}
	p.Withdrawn = []UnitID{4}
	p.Statuses = []StatusIntent{{ID: 2, Source: 1, Target: 2, Kind: EffectSilence, Rounds: 1}, {ID: 1, Source: 1, Target: 1, Kind: EffectShield, Amount: 3, Rounds: 1}}
	before := p
	before.Members = slices.Clone(p.Members)
	before.Orders = slices.Clone(p.Orders)
	before.Statuses = slices.Clone(p.Statuses)
	before.Withdrawn = slices.Clone(p.Withdrawn)
	before.Chains = slices.Clone(p.Chains)
	for i := range before.Chains {
		before.Chains[i].Targets = slices.Clone(p.Chains[i].Targets)
	}
	beforeStarts := maps.Clone(starts)
	compute := func(ctx context.Context, task Task) (Hit, error) {
		h, err := DefaultCompute(ctx, task)
		task.Source.HP = 0
		task.Target.Shield = MaxStat
		return h, err
	}
	rows, tape := effectsResolveRun(t, p, starts, compute)
	if !reflect.DeepEqual(p, before) || !maps.Equal(starts, beforeStarts) {
		t.Fatal("settlement changed caller-owned plan/snapshots", p, starts)
	}
	want, wantTape := effectsResolveRun(t, p, starts, compute)
	rows[0].Unit.HP = 0
	rows[0].Facts[0].Amount++
	tape[0].Damage++
	again, againTape := effectsResolveRun(t, p, starts, compute)
	if !reflect.DeepEqual(want, again) || !slices.Equal(wantTape, againTape) || !reflect.DeepEqual(p, before) || !maps.Equal(starts, beforeStarts) {
		t.Fatal("returned receipts/tape alias inputs or resolver state")
	}
}

func TestEffectsResolveRootTapeRecomputesCompleteReceipts(t *testing.T) {
	a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
	a.HP, a.VampBP, a.CriticalChanceBP = 40, 6000, 5000
	b.Counter, b.ReflectBP = 15, 5000
	p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Intercept, 1, 2, 1), effectsResolveOrder(2, Clash, 2, 1, 1), effectsResolveOrder(3, Clash, 1, 3, 2))
	p.Chains = []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 7000}}
	p.Statuses = []StatusIntent{{ID: 1, Source: 1, Target: 3, Kind: EffectDOT, Amount: 3, Rounds: 1}}
	want, tape := effectsResolveRun(t, p, starts, DefaultCompute)
	byLine := make(map[uint64]Hit, len(tape))
	for _, h := range tape {
		byLine[h.Key.Line] = h
	}
	for i := 0; i < 4; i++ {
		got, again := effectsResolveRun(t, p, maps.Clone(starts), func(_ context.Context, task Task) (Hit, error) { return byLine[task.Key.Line], nil })
		if !reflect.DeepEqual(got, want) || !slices.Equal(again, tape) {
			t.Fatal("replayed root proposals did not reproduce all facts/state", i, got, want)
		}
	}
}

func TestEffectsResolveRejectsInvalidProposalAtomically(t *testing.T) {
	for _, kind := range []string{"key", "source", "target", "negative", "too_large"} {
		t.Run(kind, func(t *testing.T) {
			a, b := effectsResolveUnit(1), effectsResolveUnit(2)
			p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Intercept, 1, 2, 1), effectsResolveOrder(2, Clash, 1, 2, 2))
			before := maps.Clone(starts)
			rows, tape, err := resolveEffects(context.Background(), p, starts, func(ctx context.Context, task Task) (Hit, error) {
				h, _ := effectsResolveRaw(1)(ctx, task)
				if task.Key.Line == 2 {
					switch kind {
					case "key":
						h.Key.Line++
					case "source":
						h.Source = 99
					case "target":
						h.Target = 99
					case "negative":
						h.Damage = -1
					case "too_large":
						h.Damage = MaxStat + 1
					}
				}
				return h, nil
			})
			if err == nil || rows != nil || tape != nil || !maps.Equal(starts, before) {
				t.Fatal("bad proposal partially escaped", err, rows, tape)
			}
		})
	}
}

func TestEffectsResolveCancellationAndComputeErrorsDoNotRetryOrPublish(t *testing.T) {
	for _, kind := range []string{"nil_context", "canceled", "cancel_in_compute", "compute_error", "nil_compute"} {
		t.Run(kind, func(t *testing.T) {
			a, b := effectsResolveUnit(1), effectsResolveUnit(2)
			p, starts := effectsResolvePlan([]Unit{a, b}, effectsResolveOrder(1, Clash, 1, 2, 1))
			before := maps.Clone(starts)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var input context.Context = ctx
			calls := 0
			sentinel := errors.New("proposal failed")
			var compute Compute = func(ctx context.Context, task Task) (Hit, error) {
				calls++
				if kind == "compute_error" {
					return Hit{}, sentinel
				}
				if kind == "cancel_in_compute" {
					cancel()
				}
				return effectsResolveRaw(1)(ctx, task)
			}
			switch kind {
			case "nil_context":
				input = nil
			case "canceled":
				cancel()
			case "nil_compute":
				compute = nil
			}
			rows, tape, err := resolveEffects(input, p, starts, compute)
			if err == nil || rows != nil || tape != nil || calls > 1 || !maps.Equal(starts, before) {
				t.Fatal("failed settlement retried or published", calls, err, rows, tape)
			}
			if kind == "compute_error" && !errors.Is(err, sentinel) {
				t.Fatal("compute error identity lost", err)
			}
			if (kind == "canceled" || kind == "cancel_in_compute") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation identity lost", err)
			}
		})
	}
}

func TestEffectsResolveRejectsInvalidBoundaryInputs(t *testing.T) {
	for _, kind := range []string{"profile", "round_gap", "missing_member", "bad_state", "zero_maxhp", "bad_chain_rate", "withdrawn_endpoint", "handoff_overflow"} {
		t.Run(kind, func(t *testing.T) {
			a, b, c := effectsResolveUnit(1), effectsResolveUnit(2), effectsResolveUnit(3)
			p, starts := effectsResolvePlan([]Unit{a, b, c}, effectsResolveOrder(1, Clash, 1, 2, 1))
			switch kind {
			case "profile":
				p.CombatProfile = SkillCombatV1
			case "round_gap":
				p.Round = 2
			case "missing_member":
				delete(starts, 3)
			case "bad_state":
				b.EffectsState = "{}"
				starts[2] = b
			case "zero_maxhp":
				b.MaxHP = 0
				starts[2] = b
			case "bad_chain_rate":
				p.Chains = []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 10001}}
			case "withdrawn_endpoint":
				p.Withdrawn = []UnitID{2}
			case "handoff_overflow":
				a.Epoch = ^uint64(0)
				starts[1] = a
				p.Members[0].Epoch = a.Epoch
				p.Members[0].MoveTo = 2
			}
			before := maps.Clone(starts)
			calls := 0
			rows, tape, err := resolveEffects(context.Background(), p, starts, func(ctx context.Context, task Task) (Hit, error) { calls++; return DefaultCompute(ctx, task) })
			if err == nil || rows != nil || tape != nil || calls != 0 || !maps.Equal(starts, before) {
				t.Fatal("invalid boundary escaped before compute", kind, err, rows, tape)
			}
		})
	}
}
