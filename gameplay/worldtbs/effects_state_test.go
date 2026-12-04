package worldtbs

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// These fixtures deliberately depend only on the state contract, not resolver,
// store, campaign or API-owner test helpers.
func effectsStateTestUnit(id UnitID) Unit {
	return Unit{ID: id, Zone: 1, Epoch: 1, Round: 1, HP: 100, MaxHP: 100, Faction: int32(id), Actions: 1}
}

func effectsStateTestIntent(id uint64, kind string, amount int64, rounds uint32) StatusIntent {
	return StatusIntent{ID: id, Source: 1, Target: 2, Kind: kind, Amount: amount, Rounds: rounds}
}

func effectsStateTestApply(t *testing.T, source, target Unit, intents ...StatusIntent) (Unit, map[UnitID][]Fact) {
	t.Helper()
	units := map[UnitID]Unit{source.ID: source, target.ID: target}
	facts, err := applyEndStatuses(target.Round, units, intents)
	if err != nil {
		t.Fatal(err)
	}
	return units[target.ID], facts
}

func effectsStateTestOpen(t *testing.T, u Unit) (Unit, []Fact) {
	t.Helper()
	units, facts, err := RoundOpenEffects(u.Round+1, []Unit{u})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 {
		t.Fatalf("wrong roster: %+v", units)
	}
	return units[0], facts[u.ID]
}

func effectsStateTestDecode(t *testing.T, u Unit) effectsState {
	t.Helper()
	state, _, err := restoreEffectsState(u)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func effectsStateTestKinds(facts []Fact) []string {
	var kinds []string
	for _, fact := range facts {
		kinds = append(kinds, fact.Kind)
	}
	return kinds
}

func TestEffectsStateNumericValidationAndComparability(t *testing.T) {
	legacy := effectsStateTestUnit(1)
	legacy.MaxHP = 0
	if hasEffectsAttributes(legacy) {
		t.Fatal("legacy zero extensions are not empty")
	}
	if err := validateEffectsUnit(legacy); err != nil {
		t.Fatal(err)
	}
	valid := effectsStateTestUnit(1)
	valid.VampBP, valid.ReflectBP = 10000, 10000
	if err := validateEffectsUnit(valid); err != nil {
		t.Fatal(err)
	}
	if !hasEffectsAttributes(valid) {
		t.Fatal("missing effects attributes")
	}
	// Compilation of the map and lookup asserts the public snapshot stays comparable.
	comparable := map[Unit]bool{valid: true}
	if !comparable[valid] {
		t.Fatal("snapshot lost value identity")
	}
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"negative_max", func(u *Unit) { u.MaxHP = -1 }},
		{"large_max", func(u *Unit) { u.MaxHP = MaxStat + 1 }},
		{"max_below_hp", func(u *Unit) { u.MaxHP = u.HP - 1 }},
		{"negative_vamp", func(u *Unit) { u.VampBP = -1 }},
		{"large_vamp", func(u *Unit) { u.VampBP = 10001 }},
		{"negative_reflect", func(u *Unit) { u.ReflectBP = -1 }},
		{"large_reflect", func(u *Unit) { u.ReflectBP = 10001 }},
		{"bad_payload", func(u *Unit) { u.EffectsState = "{}" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := valid
			tc.change(&u)
			if err := validateEffectsUnit(u); err == nil {
				t.Fatal("accepted invalid attributes")
			}
		})
	}
}

func TestEffectsStateSilenceUsesNextRoundAndIndependentUnion(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	intents := []StatusIntent{effectsStateTestIntent(20, EffectSilence, 0, 2), effectsStateTestIntent(10, EffectSilence, 0, 1)}
	before := slices.Clone(intents)
	target, applied := effectsStateTestApply(t, source, target, intents...)
	if !slices.Equal(intents, before) {
		t.Fatal("application reordered caller intents")
	}
	if got := effectsStateTestKinds(applied[2]); !slices.Equal(got, []string{FactEffectAttempt, FactEffectApplied, FactEffectAttempt, FactEffectApplied}) {
		t.Fatalf("close facts: %v", got)
	}
	if applied[2][0].Effect != 10 || applied[2][2].Effect != 20 || applied[2][1].Amount != 1 || applied[2][1].Stage != "close" {
		t.Fatalf("intent attribution: %+v", applied[2])
	}
	state := effectsStateTestDecode(t, target)
	for _, buff := range state.Buffs.Active {
		if buff.AppliedTick != 2 || buff.Stacks != 1 || buff.Spec.MaxStacks != 1 || buff.Spec.StackPolicy != combat.BuffIndependent {
			t.Fatalf("wrong shared buff spec: %+v", buff)
		}
	}
	if silenced, err := EffectsSilenced(target); err != nil || silenced {
		t.Fatalf("premature silence: %v / %v", silenced, err)
	}
	for round := uint64(2); round <= 4; round++ {
		var facts []Fact
		target, facts = effectsStateTestOpen(t, target)
		silenced, err := EffectsSilenced(target)
		if err != nil || silenced != (round < 4) {
			t.Fatalf("round %d silence=%v: %v", round, silenced, err)
		}
		if round > 2 && (len(facts) != 1 || facts[0].Kind != FactEffectExpired || facts[0].Effect != round-2 || facts[0].Stage != "open") {
			t.Fatalf("expiry attribution: %+v", facts)
		}
	}
	state = effectsStateTestDecode(t, target)
	if len(state.Buffs.Active) != 0 || state.Buffs.Sequence != 2 || target.EffectsState == "" {
		t.Fatalf("empty state forgot sequence: %q", target.EffectsState)
	}
	source.Round = target.Round
	target, _ = effectsStateTestApply(t, source, target, effectsStateTestIntent(30, EffectSilence, 0, 1))
	if got := effectsStateTestDecode(t, target).Buffs.Active[0].Instance; got != 3 {
		t.Fatalf("reused instance ID: %d", got)
	}
}

func TestEffectsStateTemporaryShieldFIFOAndRemainderExpiry(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target.Shield = 7
	target, _ = effectsStateTestApply(t, source, target,
		effectsStateTestIntent(1, EffectShield, 10, 1),
		effectsStateTestIntent(2, EffectShield, 20, 2),
		effectsStateTestIntent(3, EffectShield, 15, 2))
	if target.Shield != 52 {
		t.Fatalf("shield grants: %d", target.Shield)
	}
	target, _ = effectsStateTestOpen(t, target)
	target.Shield -= 22 // shared damage pipeline has already spent the aggregate
	u, err := consumeEffectShield(target, 22)
	if err != nil {
		t.Fatal(err)
	}
	if u.Shield != 30 {
		t.Fatalf("shield was subtracted twice: %d", u.Shield)
	}
	state := effectsStateTestDecode(t, u)
	for i, balance := range []int64{0, 8, 15} {
		if state.Extras[i].Balance != balance {
			t.Fatalf("pool %d balance=%d, want %d", i, state.Extras[i].Balance, balance)
		}
	}
	before := u
	u, facts := effectsStateTestOpen(t, u)
	if before.Round != 2 || u.Shield != 30 || len(facts) != 1 || facts[0].Amount != 0 {
		t.Fatalf("depleted pool expiry: %+v / %+v", u, facts)
	}
	u, facts = effectsStateTestOpen(t, u)
	if u.Shield != 7 || len(facts) != 2 || facts[0].Amount != 8 || facts[1].Amount != 15 {
		t.Fatalf("remaining balances did not expire: %+v / %+v", u, facts)
	}
	if len(effectsStateTestDecode(t, u).Extras) != 0 {
		t.Fatal("expired metadata retained")
	}
}

func TestEffectsStateShieldAbsorptionCanReachIntrinsicPool(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target.Shield = 8
	target, _ = effectsStateTestApply(t, source, target, effectsStateTestIntent(1, EffectShield, 5, 1))
	target, _ = effectsStateTestOpen(t, target)
	target.Shield -= 11
	got, err := consumeEffectShield(target, 11)
	if err != nil || got.Shield != 2 {
		t.Fatalf("intrinsic consumption: %+v / %v", got, err)
	}
	got, _ = effectsStateTestOpen(t, got)
	if got.Shield != 2 {
		t.Fatal("expiry charged original grant instead of remainder")
	}
	for _, amount := range []int64{-1, MaxStat + 1} {
		if _, err := consumeEffectShield(got, amount); err == nil {
			t.Fatalf("accepted absorption %d", amount)
		}
	}
	got.Shield = MaxStat
	if _, err := consumeEffectShield(got, 1); err == nil {
		t.Fatal("accepted impossible original aggregate")
	}
}

func TestEffectsStateDOTUsesSharedChannelsFrozenPenetrationAndAbsentSource(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel combat.DamageType
		wantHP  int64
	}{
		{"true", combat.DamageTypeTrue, 72},
		{"physical", combat.DamageTypePhysical, 93},
		{"magical", combat.DamageTypeMagical, 72},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
			source.Penetration, source.CriticalChanceBP, source.CriticalMultiplierBP, source.VampBP = 50, 10000, 90000, 10000
			target.Armor, target.MagicResistance, target.Shield, target.ReflectBP = 150, 50, 13, 10000
			intent := effectsStateTestIntent(1, EffectDOT, 41, 2)
			intent.DamageType = tc.channel
			target, _ = effectsStateTestApply(t, source, target, intent)
			frozen := target
			source.Penetration, source.HP = 0, 0
			// No source is included at all; the persisted metadata is authoritative.
			got, facts := effectsStateTestOpen(t, target)
			pipelineSource := combat.Combatant{Penetration: 50}
			pipelineTarget := combat.Combatant{Alive: true, Health: frozen.HP, Shield: frozen.Shield, Armor: frozen.Armor, MagicResistance: frozen.MagicResistance}
			out, ok := combat.ResolveDamage(&pipelineSource, &pipelineTarget, combat.DamageInput{Amount: 41, Type: tc.channel}, nil)
			if !ok || got.HP != tc.wantHP || got.HP != pipelineTarget.Health || got.Shield != pipelineTarget.Shield || out.Critical {
				t.Fatalf("DOT pipeline drift: %+v / %+v", got, out)
			}
			if !slices.Equal(effectsStateTestKinds(facts), []string{FactEffectDOTAttempt, FactEffectDOTShield, FactEffectDOTDamage}) {
				t.Fatalf("unexpected feedback: %+v", facts)
			}
			if facts[0].Amount != 41 || facts[1].Amount != 13 || facts[2].Amount != 100-tc.wantHP {
				t.Fatalf("wrong actual amounts: %+v", facts)
			}
			for _, f := range facts {
				if f.Source != 1 || f.Unit != 2 || f.Effect != 1 || f.Stage != "open" || f.Phase != 0 || f.Cause != "" {
					t.Fatalf("bad DOT attribution: %+v", f)
				}
			}
			if source.HP != 0 {
				t.Fatal("DOT resurrected source")
			}
			if target != frozen {
				t.Fatal("open mutated caller snapshot")
			}
		})
	}
}

func TestEffectsStateAllExpirationPrecedesDOT(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	// DOT is first in instance order: expiration must still happen before it.
	target, _ = effectsStateTestApply(t, source, target,
		effectsStateTestIntent(1, EffectDOT, 5, 2), effectsStateTestIntent(2, EffectShield, 10, 1))
	target, _ = effectsStateTestOpen(t, target)
	if target.HP != 100 || target.Shield != 5 {
		t.Fatalf("round 2: %+v", target)
	}
	target, facts := effectsStateTestOpen(t, target)
	if target.HP != 95 || target.Shield != 0 {
		t.Fatalf("expired pool absorbed round 3 DOT: %+v", target)
	}
	if !slices.Equal(effectsStateTestKinds(facts), []string{FactEffectExpired, FactEffectDOTAttempt, FactEffectDOTDamage}) || facts[0].Amount != 5 || facts[0].Effect != 2 {
		t.Fatalf("wrong ordering/remainder: %+v", facts)
	}
}

func TestEffectsStateDOTDeathSuppressionAndDeadProgression(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target.HP = 5
	target, _ = effectsStateTestApply(t, source, target,
		effectsStateTestIntent(1, EffectDOT, 10, 1), effectsStateTestIntent(2, EffectDOT, 20, 2))
	target, facts := effectsStateTestOpen(t, target)
	want := []string{FactEffectDOTAttempt, FactEffectDOTDamage, FactEffectDOTDeath, FactEffectDOTAttempt, FactEffectDOTSuppressed}
	if target.HP != 0 || !slices.Equal(effectsStateTestKinds(facts), want) || facts[1].Amount != 5 {
		t.Fatalf("overkill or feedback: %+v / %+v", target, facts)
	}
	target, facts = effectsStateTestOpen(t, target)
	if target.Round != 3 || target.HP != 0 || !slices.Equal(effectsStateTestKinds(facts), []string{FactEffectExpired, FactEffectDOTAttempt, FactEffectDOTSuppressed}) {
		t.Fatalf("dead unit stopped progressing: %+v / %+v", target, facts)
	}
	target, facts = effectsStateTestOpen(t, target)
	if target.Round != 4 || len(facts) != 1 || facts[0].Kind != FactEffectExpired || len(effectsStateTestDecode(t, target).Extras) != 0 {
		t.Fatalf("dead expiry: %+v / %+v", target, facts)
	}
}

func TestEffectsStateCloseSuppressesDeadEndpointsAndIsAtomic(t *testing.T) {
	for _, deadID := range []UnitID{1, 2} {
		units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: effectsStateTestUnit(2)}
		u := units[deadID]
		u.HP = 0
		units[deadID] = u
		before := maps.Clone(units)
		facts, err := applyEndStatuses(1, units, []StatusIntent{effectsStateTestIntent(1, EffectShield, 10, 1)})
		if err != nil || !maps.Equal(before, units) || !slices.Equal(effectsStateTestKinds(facts[2]), []string{FactEffectAttempt, FactEffectSuppressed}) {
			t.Fatalf("dead endpoint %d: %+v / %v", deadID, facts, err)
		}
	}
	units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: effectsStateTestUnit(2)}
	before := maps.Clone(units)
	bad := effectsStateTestIntent(2, EffectDOT, 1, 1)
	bad.Target = 99
	if _, err := applyEndStatuses(1, units, []StatusIntent{effectsStateTestIntent(1, EffectShield, 10, 1), bad}); err == nil || !maps.Equal(before, units) {
		t.Fatalf("failed close partially changed units: %+v / %v", units, err)
	}
	self := effectsStateTestIntent(1, EffectShield, 9, 1)
	self.Target = 1
	if _, err := applyEndStatuses(1, units, []StatusIntent{self}); err != nil || units[1].Shield != 9 {
		t.Fatalf("self shield: %+v / %v", units[1], err)
	}
}

func TestEffectsStateOpenPrivateSortedAndExactRound(t *testing.T) {
	a, b := effectsStateTestUnit(1), effectsStateTestUnit(2)
	b.HP = 0 // withdrawn/dead units are still part of the pure roster
	input := []Unit{b, a}
	before := slices.Clone(input)
	out, facts, err := RoundOpenEffects(2, input)
	if err != nil || len(facts) != 0 || !slices.Equal(input, before) || out[0].ID != 1 || out[1].ID != 2 || out[0].Round != 2 || out[1].Round != 2 {
		t.Fatalf("private/sorted open: %+v / %v", out, err)
	}
	out[0].HP = 17
	if !slices.Equal(input, before) {
		t.Fatal("returned roster aliases caller")
	}
	for _, round := range []uint64{0, 1, 3, math.MaxInt64 + 1, math.MaxUint64} {
		if _, _, err := RoundOpenEffects(round, input); err == nil {
			t.Fatalf("accepted round %d", round)
		}
	}
	if _, _, err := RoundOpenEffects(2, []Unit{a, a}); err == nil {
		t.Fatal("accepted duplicate member")
	}
	invalid := b
	invalid.EffectsState = "{}"
	failedInput := []Unit{a, invalid}
	failedBefore := slices.Clone(failedInput)
	if failedOut, failedFacts, err := RoundOpenEffects(2, failedInput); err == nil || failedOut != nil || failedFacts != nil || !slices.Equal(failedInput, failedBefore) {
		t.Fatal("invalid member was accepted, partially returned or caller mutated")
	}
}

func TestEffectsStateRejectsNoncanonicalAndMalformedPayloads(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target, _ = effectsStateTestApply(t, source, target, effectsStateTestIntent(1, EffectShield, 9, 2))
	canonical := target.EffectsState
	var indented strings.Builder
	var object any
	if err := json.Unmarshal([]byte(canonical), &object); err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(object, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	indented.Write(pretty)
	for name, payload := range map[string]string{
		"truncated":      canonical[:len(canonical)-1],
		"whitespace":     " " + canonical,
		"trailing":       canonical + "{}",
		"unknown":        strings.Replace(canonical, "\"v\":1", "\"v\":1,\"unknown\":0", 1),
		"duplicate":      strings.Replace(canonical, "\"v\":1", "\"v\":1,\"v\":1", 1),
		"casefolded":     strings.Replace(canonical, "\"v\":1", "\"V\":1", 1),
		"pretty":         indented.String(),
		"null":           "null",
		"empty":          "{}",
		"zero_container": `{"v":1,"buffs":{"sequence":0}}`,
		"too_large":      strings.Repeat(" ", maxEffectsStateBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			u := target
			u.EffectsState = payload
			if err := validateEffectsUnit(u); err == nil {
				t.Fatalf("accepted bad encoding %q", payload)
			}
			if _, err := EffectsSilenced(u); err == nil {
				t.Fatal("silence query ignored invalid state")
			}
		})
	}
	if err := validateEffectsUnit(target); err != nil {
		t.Fatalf("canonical encoding rejected: %v", err)
	}
}

func TestEffectsStateRejectsCorruptBuffSpecsMetadataAndTime(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target, _ = effectsStateTestApply(t, source, target,
		effectsStateTestIntent(1, EffectShield, 9, 2), effectsStateTestIntent(2, EffectSilence, 0, 2))
	cases := []struct {
		name   string
		mutate func(*effectsState, *Unit)
	}{
		{"version", func(s *effectsState, _ *Unit) { s.Version = 2 }},
		{"sequence_zero", func(s *effectsState, _ *Unit) { s.Buffs.Sequence = 0 }},
		{"sequence_exhausted", func(s *effectsState, _ *Unit) { s.Buffs.Sequence = math.MaxUint64 }},
		{"instance_zero", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Instance = 0 }},
		{"instance_beyond_sequence", func(s *effectsState, _ *Unit) { s.Buffs.Active[1].Instance = 3 }},
		{"duplicate_instance", func(s *effectsState, _ *Unit) { s.Buffs.Active[1].Instance = 1 }},
		{"reverse_order", func(s *effectsState, _ *Unit) { slices.Reverse(s.Buffs.Active); slices.Reverse(s.Extras) }},
		{"tenacity", func(s *effectsState, _ *Unit) { s.Buffs.TenacityBP = 1 }},
		{"source_zero", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Source = 0 }},
		{"stacks", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Stacks = 2 }},
		{"wrong_spec_id", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.ID = 9 }},
		{"wrong_policy", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.StackPolicy = combat.BuffRefresh }},
		{"wrong_max_stacks", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.MaxStacks = 2 }},
		{"wrong_tags", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.Tags = []combat.Tag{"shield"} }},
		{"immunity", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{"dot"} }},
		{"modifiers", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{{}} }},
		{"tenacity_affected", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.TenacityAffected = true }},
		{"duration_cap", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.MaxDurationTicks = 1 }},
		{"permanent", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.DurationTicks = 0 }},
		{"too_long", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].Spec.DurationTicks = 1025 }},
		{"applied_zero", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].AppliedTick = 0 }},
		{"applied_future", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].AppliedTick = 3; s.Buffs.Active[0].DueTick = 5 }},
		{"expired", func(_ *effectsState, u *Unit) { u.Round = 4 }},
		{"wrong_due", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].DueTick++ }},
		{"no_due", func(s *effectsState, _ *Unit) { s.Buffs.Active[0].DueTick = 0 }},
		{"missing_extra", func(s *effectsState, _ *Unit) { s.Extras = s.Extras[:1] }},
		{"extra_instance", func(s *effectsState, _ *Unit) { s.Extras[0].Instance = 2 }},
		{"extra_kind", func(s *effectsState, _ *Unit) { s.Extras[0].Kind = "poison" }},
		{"extra_cause", func(s *effectsState, _ *Unit) { s.Extras[0].Intent = 0 }},
		{"shield_negative", func(s *effectsState, _ *Unit) { s.Extras[0].Balance = -1 }},
		{"shield_exceeds_grant", func(s *effectsState, _ *Unit) { s.Extras[0].Balance = 10 }},
		{"shield_exceeds_aggregate", func(_ *effectsState, u *Unit) { u.Shield = 8 }},
		{"shield_penetration", func(s *effectsState, _ *Unit) { s.Extras[0].Penetration = 1 }},
		{"shield_channel", func(s *effectsState, _ *Unit) { s.Extras[0].DamageType = combat.DamageTypePhysical }},
		{"silence_amount", func(s *effectsState, _ *Unit) { s.Extras[1].Amount = 1 }},
		{"silence_pool", func(s *effectsState, _ *Unit) { s.Extras[1].Balance = 1 }},
		{"silence_city", func(_ *effectsState, u *Unit) { u.City = true }},
		{"round_out_of_range", func(_ *effectsState, u *Unit) { u.Round = math.MaxUint64 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := target
			state := effectsStateTestDecode(t, u)
			tc.mutate(&state, &u)
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			u.EffectsState = string(data)
			if err := validateEffectsUnit(u); err == nil {
				t.Fatal("accepted corrupt state")
			}
		})
	}
}

func TestEffectsStateRejectsCorruptPersistedDOT(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target, _ = effectsStateTestApply(t, source, target, effectsStateTestIntent(1, EffectDOT, 9, 2))
	for _, tc := range []struct {
		name   string
		mutate func(*effectsState, *Unit)
	}{
		{"zero_raw", func(s *effectsState, _ *Unit) { s.Extras[0].Amount = 0 }},
		{"large_raw", func(s *effectsState, _ *Unit) { s.Extras[0].Amount = MaxStat + 1 }},
		{"pool", func(s *effectsState, _ *Unit) { s.Extras[0].Balance = 1 }},
		{"channel", func(s *effectsState, _ *Unit) { s.Extras[0].DamageType = 3 }},
		{"penetration", func(s *effectsState, _ *Unit) { s.Extras[0].Penetration = MaxStat + 1 }},
		{"negative_penetration", func(s *effectsState, _ *Unit) { s.Extras[0].Penetration = -1 }},
		{"city", func(_ *effectsState, u *Unit) { u.City = true }},
		{"tick_overflow", func(s *effectsState, u *Unit) {
			u.Round = math.MaxInt64 - 1
			s.Buffs.Active[0].AppliedTick = math.MaxInt64
			s.Buffs.Active[0].DueTick = math.MaxInt64
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := target
			state := effectsStateTestDecode(t, u)
			tc.mutate(&state, &u)
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			u.EffectsState = string(data)
			if err := validateEffectsUnit(u); err == nil {
				t.Fatal("accepted corrupt persisted DOT")
			}
		})
	}
}

func TestEffectsStateAdmissionCapacityIncludesPendingAndExpiringInstances(t *testing.T) {
	units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: effectsStateTestUnit(2)}
	starts := maps.Clone(units)
	for id, u := range starts {
		u.Round = 0
		starts[id] = u
	}
	p := Plan{Round: 1}
	for i := uint64(1); i <= maxEffectsInstances; i++ {
		p.Statuses = append(p.Statuses, effectsStateTestIntent(i, EffectSilence, 0, 1))
	}
	before := maps.Clone(starts)
	if err := validateStatusCapacity(p, starts); err != nil {
		t.Fatalf("16 instances should fit: %v", err)
	}
	if !maps.Equal(starts, before) {
		t.Fatal("admission mutated snapshots")
	}
	if _, err := applyEndStatuses(1, units, p.Statuses); err != nil {
		t.Fatal(err)
	}
	full := units[2]
	if len(effectsStateTestDecode(t, full).Buffs.Active) != 16 {
		t.Fatal("lost independent instances")
	}
	p.Round = 2
	p.Statuses = []StatusIntent{effectsStateTestIntent(100, EffectSilence, 0, 1)}
	if err := validateStatusCapacity(p, units); err == nil {
		t.Fatal("accepted 17th pending instance")
	}
	full, _ = effectsStateTestOpen(t, full)
	source := units[1]
	source.Round = 2
	p.Round = 3
	if err := validateStatusCapacity(p, map[UnitID]Unit{1: source, 2: full}); err == nil {
		t.Fatal("admission discounted instances expiring on next open")
	}
	if _, err := applyEndStatuses(2, map[UnitID]Unit{1: source, 2: full}, p.Statuses); err == nil {
		t.Fatal("close accepted 17th instance")
	}
}

func TestEffectsStateLargestPayloadAndRoundBoundary(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	source.Round, target.Round = math.MaxInt64-1025, math.MaxInt64-1025
	source.ID, source.Penetration = UnitID(math.MaxInt64), MaxStat
	var intents []StatusIntent
	for i := uint64(0); i < 16; i++ {
		intent := effectsStateTestIntent(math.MaxUint64-i, EffectDOT, MaxStat, 1024)
		intent.Source, intent.DamageType = source.ID, combat.DamageTypeMagical
		intents = append(intents, intent)
	}
	target, _ = effectsStateTestApply(t, source, target, intents...)
	if len(target.EffectsState) > maxEffectsStateBytes {
		t.Fatalf("legal maximum payload exceeds byte budget: %d", len(target.EffectsState))
	}
	state := effectsStateTestDecode(t, target)
	// Also exercise maximum-width IDs, not only maximum-width ticks and source.
	state.Buffs.Sequence = math.MaxUint64 - 1
	for i := range state.Buffs.Active {
		id := combat.BuffInstanceID(state.Buffs.Sequence - 15 + uint64(i))
		state.Buffs.Active[i].Instance, state.Extras[i].Instance = id, id
	}
	var err error
	target.EffectsState, err = encodeEffectsState(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateEffectsUnit(target); err != nil {
		t.Fatal(err)
	}
	for _, instance := range state.Buffs.Active {
		if instance.DueTick != math.MaxInt64 {
			t.Fatalf("wrong boundary expiration: %+v", instance)
		}
	}
	bad := intents[0]
	if err := validateEffectsIntent(source.Round+1, bad); err == nil {
		t.Fatal("accepted saturated expiration tick")
	}
	plain := effectsStateTestUnit(1)
	plain.Round = math.MaxInt64 - 1
	opened, _, err := RoundOpenEffects(math.MaxInt64, []Unit{plain})
	if err != nil || opened[0].Round != math.MaxInt64 {
		t.Fatalf("last valid logical round: %v", err)
	}
}

func TestEffectsStateRejectsIntentShapeAndCityDOT(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*StatusIntent)
	}{
		{"zero_id", func(i *StatusIntent) { i.ID = 0 }},
		{"zero_source", func(i *StatusIntent) { i.Source = 0 }},
		{"zero_target", func(i *StatusIntent) { i.Target = 0 }},
		{"unknown_kind", func(i *StatusIntent) { i.Kind = "unknown" }},
		{"negative_amount", func(i *StatusIntent) { i.Amount = -1 }},
		{"zero_dot", func(i *StatusIntent) { i.Amount = 0 }},
		{"large_amount", func(i *StatusIntent) { i.Amount = MaxStat + 1 }},
		{"zero_rounds", func(i *StatusIntent) { i.Rounds = 0 }},
		{"large_rounds", func(i *StatusIntent) { i.Rounds = 1025 }},
		{"invalid_channel", func(i *StatusIntent) { i.DamageType = 3 }},
		{"silence_amount", func(i *StatusIntent) { i.Kind = EffectSilence }},
		{"silence_channel", func(i *StatusIntent) { i.Kind = EffectSilence; i.Amount = 0; i.DamageType = combat.DamageTypePhysical }},
		{"shield_channel", func(i *StatusIntent) { i.Kind = EffectShield; i.DamageType = combat.DamageTypePhysical }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: effectsStateTestUnit(2)}
			before := maps.Clone(units)
			intent := effectsStateTestIntent(1, EffectDOT, 1, 1)
			tc.change(&intent)
			if _, err := applyEndStatuses(1, units, []StatusIntent{intent}); err == nil || !maps.Equal(units, before) {
				t.Fatalf("invalid intent changed units: %v", err)
			}
		})
	}
	units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: effectsStateTestUnit(2)}
	city := units[2]
	city.City = true
	units[2] = city
	if _, err := applyEndStatuses(1, units, []StatusIntent{effectsStateTestIntent(1, EffectDOT, 1, 1)}); err == nil {
		t.Fatal("silently accepted city DOT")
	}
	duplicate := effectsStateTestIntent(1, EffectShield, 1, 1)
	if _, err := applyEndStatuses(1, units, []StatusIntent{duplicate, duplicate}); err == nil {
		t.Fatal("accepted duplicate intent IDs")
	}
}

func TestEffectsStateAdmissionRejectsShieldOverflowAndSequenceExhaustion(t *testing.T) {
	a, b := effectsStateTestUnit(1), effectsStateTestUnit(2)
	a.Round, b.Round, b.Shield = 0, 0, MaxStat
	starts := map[UnitID]Unit{1: a, 2: b}
	p := Plan{Round: 1, Statuses: []StatusIntent{effectsStateTestIntent(1, EffectShield, 1, 1)}}
	if err := validateStatusCapacity(p, starts); err == nil {
		t.Fatal("admission accepted shield overflow")
	}
	a.Round, b.Round = 1, 1
	units := map[UnitID]Unit{1: a, 2: b}
	before := maps.Clone(units)
	if _, err := applyEndStatuses(1, units, p.Statuses); err == nil || !maps.Equal(units, before) {
		t.Fatal("overflow close was not atomic")
	}
	state := effectsState{Version: 1, Buffs: combat.BuffContainerState{Sequence: math.MaxUint64 - 1}}
	encoded, err := encodeEffectsState(state)
	if err != nil {
		t.Fatal(err)
	}
	b.Shield, b.EffectsState = 0, encoded
	if err := validateEffectsUnit(b); err != nil {
		t.Fatalf("valid last usable sequence rejected: %v", err)
	}
	if _, err := applyEndStatuses(1, map[UnitID]Unit{1: a, 2: b}, p.Statuses); err == nil {
		t.Fatal("wrapped/exhausted instance sequence")
	}
}

func TestEffectsStateRestoreDoesNotShareContainerOrMetadata(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	target, _ = effectsStateTestApply(t, source, target, effectsStateTestIntent(1, EffectShield, 9, 1))
	before := target
	state, container, err := restoreEffectsState(target)
	if err != nil {
		t.Fatal(err)
	}
	state.Extras[0].Balance = 0
	state.Buffs.Active[0].Spec.Tags[0] = "changed"
	if container.State().Active[0].Spec.Tags[0] == "changed" {
		t.Fatal("restore container aliases payload spec")
	}
	container.Tick(100)
	if target != before || effectsStateTestDecode(t, target).Extras[0].Balance != 9 {
		t.Fatal("restore mutation changed immutable Unit")
	}
}
