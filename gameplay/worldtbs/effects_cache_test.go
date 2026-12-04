package worldtbs

import (
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func effectsCacheUnit(t *testing.T, kinds ...string) Unit {
	t.Helper()
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	var intents []StatusIntent
	for i, kind := range kinds {
		amount := int64(0)
		if kind == EffectShield {
			amount = 12
		} else if kind == EffectDOT {
			amount = 3
		}
		intents = append(intents, effectsStateTestIntent(uint64(i+1), kind, amount, 3))
	}
	target, _ = effectsStateTestApply(t, source, target, intents...)
	if _, _, err := restoreEffectsState(target); err != nil {
		t.Fatalf("invalid cache fixture: %v", err)
	}
	return target
}

func effectsCacheSameError(t *testing.T, got, want error) {
	t.Helper()
	if (got == nil) != (want == nil) || got != nil && got.Error() != want.Error() {
		t.Fatalf("error drift: cached=%v; uncached=%v", got, want)
	}
}

func effectsCacheCompare(t *testing.T, d *effectsDecoder, u Unit) {
	t.Helper()
	want, wantContainer, wantErr := restoreEffectsState(u)
	got, gotContainer, gotErr := d.restoreState(u)
	effectsCacheSameError(t, gotErr, wantErr)
	effectsCacheSameError(t, d.validateState(u), wantErr)
	if !reflect.DeepEqual(got, want) || (gotContainer == nil) != (wantContainer == nil) {
		t.Fatalf("restore state drift: cached=%+v; uncached=%+v", got, want)
	}
	if wantContainer != nil && !reflect.DeepEqual(gotContainer.State(), wantContainer.State()) {
		t.Fatalf("restore container drift: cached=%+v; uncached=%+v", gotContainer.State(), wantContainer.State())
	}
}

func TestEffectsCacheContextDifferential(t *testing.T) {
	for _, fixture := range []struct {
		name  string
		kinds []string
	}{
		{"shield", []string{EffectShield}},
		{"silence", []string{EffectSilence}},
		{"dot", []string{EffectDOT}},
		{"ordered_mixed", []string{EffectShield, EffectDOT, EffectSilence}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			base := effectsCacheUnit(t, fixture.kinds...)
			for _, tc := range []struct {
				name   string
				change func(*Unit)
			}{
				{"unchanged", func(*Unit) {}},
				{"round_down", func(u *Unit) { u.Round = 0 }},
				{"round_up_valid", func(u *Unit) { u.Round = 2 }},
				{"round_expired", func(u *Unit) { u.Round = 5 }},
				{"round_maxint", func(u *Unit) { u.Round = math.MaxInt64 }},
				{"round_maxuint", func(u *Unit) { u.Round = math.MaxUint64 }},
				{"shield_zero", func(u *Unit) { u.Shield = 0 }},
				{"shield_negative", func(u *Unit) { u.Shield = -1 }},
				{"shield_over_limit", func(u *Unit) { u.Shield = MaxStat + 1 }},
				{"city", func(u *Unit) { u.City = true }},
				{"other_owner", func(u *Unit) { u.ID = 999 }},
				{"other_owner_error", func(u *Unit) { u.ID, u.Round = 999, 0 }},
				{"tick_before_city", func(u *Unit) { u.Round, u.City = 0, true }},
				{"city_before_pools", func(u *Unit) { u.City, u.Shield = true, 0 }},
				{"range_before_city", func(u *Unit) { u.City, u.Round, u.Shield = true, math.MaxUint64, -1 }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					d := &effectsDecoder{}
					effectsCacheCompare(t, d, base)
					u := base
					tc.change(&u)
					effectsCacheCompare(t, d, u)
					// Failure must not poison either the original context or another owner.
					effectsCacheCompare(t, d, base)
					u = base
					u.ID = 999
					effectsCacheCompare(t, d, u)
				})
			}
		})
	}
}

func TestEffectsCacheHitErrorPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		intents []StatusIntent
		round   uint64
		shield  int64
		want    string
	}{
		{
			name: "first_live_silence_before_later_expiration",
			intents: []StatusIntent{
				effectsStateTestIntent(1, EffectSilence, 0, 4),
				effectsStateTestIntent(2, EffectShield, 12, 1),
			},
			round: 3, shield: 12, want: "silence metadata or city recipient",
		},
		{
			name: "first_expiration_before_later_silence",
			intents: []StatusIntent{
				effectsStateTestIntent(1, EffectShield, 12, 1),
				effectsStateTestIntent(2, EffectSilence, 0, 4),
			},
			round: 3, shield: 12, want: "application or expiration tick",
		},
		{
			name: "live_silence_before_nonnegative_pool_shortfall",
			intents: []StatusIntent{
				effectsStateTestIntent(1, EffectSilence, 0, 4),
				effectsStateTestIntent(2, EffectShield, 12, 4),
			},
			round: 2, shield: 0, want: "silence metadata or city recipient",
		},
		{
			name: "negative_shield_before_live_silence",
			intents: []StatusIntent{
				effectsStateTestIntent(1, EffectSilence, 0, 4),
				effectsStateTestIntent(2, EffectShield, 12, 4),
			},
			round: 2, shield: -1, want: "version, sequence, capacity or round",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := effectsStateTestApply(t, effectsStateTestUnit(1), effectsStateTestUnit(2), tc.intents...)
			d := &effectsDecoder{}
			effectsCacheCompare(t, d, base)
			u := base
			u.City, u.Round, u.Shield = true, tc.round, tc.shield
			_, _, err := restoreEffectsState(u)
			if err == nil || !strings.HasSuffix(err.Error(), ": "+tc.want) {
				t.Fatalf("error-precedence fixture drift: %v; want %s", err, tc.want)
			}
			// This also requires the hit error to return zero state and nil
			// container, never the cached template alongside an error.
			effectsCacheCompare(t, d, u)
			effectsCacheCompare(t, d, base)
		})
	}
}

func TestEffectsCacheExactBytesDifferential(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield, EffectDOT, EffectSilence)
	mutate := func(change func(*effectsState)) string {
		state := effectsStateTestDecode(t, base)
		change(&state)
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"whitespace", " " + base.EffectsState},
		{"unknown_field", strings.TrimSuffix(base.EffectsState, "}") + `,"unknown":1}`},
		{"duplicate_field", strings.Replace(base.EffectsState, `"v":1`, `"v":1,"v":1`, 1)},
		{"case_fold_same_length", strings.Replace(base.EffectsState, `"v":1`, `"V":1`, 1)},
		{"version_same_length", mutate(func(s *effectsState) { s.Version = 2 })},
		{"truncated", base.EffectsState[:len(base.EffectsState)/2]},
		{"oversize", strings.Repeat(" ", maxEffectsStateBytes+1)},
		{"sequence_zero", mutate(func(s *effectsState) { s.Buffs.Sequence = 0 })},
		{"sequence_exhausted", mutate(func(s *effectsState) { s.Buffs.Sequence = math.MaxUint64 })},
		{"tenacity", mutate(func(s *effectsState) { s.Buffs.TenacityBP = 1 })},
		{"instance_zero", mutate(func(s *effectsState) { s.Buffs.Active[0].Instance = 0 })},
		{"instance_duplicate", mutate(func(s *effectsState) { s.Buffs.Active[1].Instance = s.Buffs.Active[0].Instance })},
		{"extra_instance", mutate(func(s *effectsState) { s.Extras[0].Instance++ })},
		{"extra_count", mutate(func(s *effectsState) { s.Extras = s.Extras[:1] })},
		{"intent_zero", mutate(func(s *effectsState) { s.Extras[0].Intent = 0 })},
		{"source_zero", mutate(func(s *effectsState) { s.Buffs.Active[0].Source = 0 })},
		{"stacks", mutate(func(s *effectsState) { s.Buffs.Active[0].Stacks = 2 })},
		{"duration", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.DurationTicks = 0 })},
		{"tags", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.Tags[0] = "worldtbs.invalid.v2" })},
		{"immunity", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{"forged"} })},
		{"empty_immunity_not_nil", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{} })},
		{"modifiers", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{{Flat: 1}} })},
		{"empty_modifiers_not_nil", mutate(func(s *effectsState) { s.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{} })},
		{"wrong_kind", mutate(func(s *effectsState) { s.Extras[0].Kind = "other" })},
		{"forbidden_channel", mutate(func(s *effectsState) { s.Extras[1].DamageType = combat.DamageTypeMagical + 1 })},
		{"shield_channel", mutate(func(s *effectsState) { s.Extras[0].DamageType = combat.DamageTypePhysical })},
		{"negative_amount", mutate(func(s *effectsState) { s.Extras[1].Amount = -1 })},
		{"balance_exceeds_grant", mutate(func(s *effectsState) { s.Extras[0].Balance = s.Extras[0].Amount + 1 })},
		{"application_zero", mutate(func(s *effectsState) { s.Buffs.Active[0].AppliedTick = 0 })},
		{"expiration_mismatch", mutate(func(s *effectsState) { s.Buffs.Active[0].DueTick++ })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.raw == base.EffectsState {
				t.Fatal("mutation did not change bytes")
			}
			if strings.Contains(tc.name, "same_length") && len(tc.raw) != len(base.EffectsState) {
				t.Fatal("same-length counterexample changed length")
			}
			d := &effectsDecoder{}
			effectsCacheCompare(t, d, base)
			u := base
			u.EffectsState = tc.raw
			if _, _, err := restoreEffectsState(u); err == nil {
				t.Fatal("bad-state fixture was accepted by uncached oracle")
			}
			effectsCacheCompare(t, d, u)
			u.ID = 999
			effectsCacheCompare(t, d, u)
			effectsCacheCompare(t, d, base)
		})
	}
	// Valid byte changes must also miss: an ID is not a parsed-state identity.
	changed := base
	changed.Shield--
	changed.EffectsState = mutate(func(s *effectsState) { s.Extras[0].Balance-- })
	d := &effectsDecoder{}
	for _, u := range []Unit{base, changed, base, changed} {
		effectsCacheCompare(t, d, u)
	}
}

func TestEffectsCacheEmptyLegacyAndNilOracle(t *testing.T) {
	d := &effectsDecoder{}
	base := effectsCacheUnit(t, EffectShield)
	effectsCacheCompare(t, d, base)
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"empty", func(*Unit) {}},
		{"empty_bad_round", func(u *Unit) { u.Round = math.MaxUint64 }},
		{"empty_bad_shield", func(u *Unit) { u.Shield = -1 }},
		{"empty_bad_both", func(u *Unit) { u.Round, u.Shield = math.MaxUint64, MaxStat+1 }},
		{"legacy_zero_extensions", func(u *Unit) { u.MaxHP, u.VampBP, u.ReflectBP = 0, 0, 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := base
			u.EffectsState = ""
			tc.change(&u)
			if _, _, err := restoreEffectsState(u); err != nil {
				t.Fatalf("empty restore contract changed: %v", err)
			}
			effectsCacheCompare(t, d, u)
			effectsCacheCompare(t, nil, u)
			effectsCacheSameError(t, validateUnitUsing(u, d), ValidateUnit(u))
			effectsCacheSameError(t, validateEffectsUnitUsing(u, d), validateEffectsUnit(u))
			effectsCacheCompare(t, d, base)
		})
	}
	effectsCacheCompare(t, nil, base)
	bad := base
	bad.EffectsState = " " + bad.EffectsState
	effectsCacheCompare(t, nil, bad)
}

func TestEffectsCacheOuterValidationCannotBeWarmedAway(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield)
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"id", func(u *Unit) { u.ID = 0 }},
		{"zone", func(u *Unit) { u.Zone = 0 }},
		{"epoch", func(u *Unit) { u.Epoch = 0 }},
		{"faction", func(u *Unit) { u.Faction = 0 }},
		{"hp_negative", func(u *Unit) { u.HP = -1 }},
		{"hp_large", func(u *Unit) { u.HP = MaxStat + 1 }},
		{"maxhp_missing", func(u *Unit) { u.MaxHP = 0 }},
		{"maxhp_low", func(u *Unit) { u.MaxHP = u.HP - 1 }},
		{"maxhp_large", func(u *Unit) { u.MaxHP = MaxStat + 1 }},
		{"vamp_negative", func(u *Unit) { u.VampBP = -1 }},
		{"vamp_large", func(u *Unit) { u.VampBP = 10001 }},
		{"reflect_negative", func(u *Unit) { u.ReflectBP = -1 }},
		{"reflect_large", func(u *Unit) { u.ReflectBP = 10001 }},
		{"armor", func(u *Unit) { u.Armor = -1 }},
		{"magic_resistance", func(u *Unit) { u.MagicResistance = MaxStat + 1 }},
		{"penetration", func(u *Unit) { u.Penetration = -1 }},
		{"power", func(u *Unit) { u.Power = -1 }},
		{"counter", func(u *Unit) { u.Counter = MaxStat + 1 }},
		{"critical_chance", func(u *Unit) { u.CriticalChanceBP = 10001 }},
		{"critical_multiplier", func(u *Unit) { u.CriticalMultiplierBP = -1 }},
		{"damage_channel", func(u *Unit) { u.DamageType = combat.DamageTypeMagical + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &effectsDecoder{}
			if err := validateUnitUsing(base, d); err != nil {
				t.Fatal(err)
			}
			u := base
			tc.change(&u)
			want := ValidateUnit(u)
			if want == nil {
				t.Fatal("invalid outer-scalar fixture accepted")
			}
			effectsCacheSameError(t, validateUnitUsing(u, d), want)
			effectsCacheSameError(t, validateEffectsUnitUsing(u, d), validateEffectsUnit(u))
			// The decoder itself must not start validating these outer fields.
			effectsCacheCompare(t, d, u)
			effectsCacheCompare(t, d, base)
		})
	}
}

func TestEffectsCacheReturnedStateAndContainerAreOwned(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield, EffectDOT, EffectSilence)
	d := &effectsDecoder{}
	for pass := 0; pass < 2; pass++ { // Exercise both the initial miss and later hit.
		state, container, err := d.restoreState(base)
		if err != nil {
			t.Fatal(err)
		}
		want, oracle, err := restoreEffectsState(base)
		if err != nil || !reflect.DeepEqual(state, want) || !reflect.DeepEqual(container.State(), oracle.State()) {
			t.Fatal("clone changed nil/empty or container semantics", err)
		}
		state.Extras[0].Balance = 0
		state.Buffs.Sequence++
		state.Buffs.Active[0].Stacks++
		state.Buffs.Active[0].Spec.Tags[0] = "mutated.state"
		// Valid v2 specs require these slices to be nil. Replacing them must
		// not mutate a cached Active element; nonnil encodings are tested above.
		state.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{"mutated.immunity"}
		state.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{{Flat: 7}}
		if !reflect.DeepEqual(container.State(), oracle.State()) {
			t.Fatal("returned state aliases its returned container")
		}
		active := container.Active()
		active[0].Spec.Tags[0] = "mutated.active"
		snapshot := container.State()
		snapshot.Active[0].Spec.Tags[0] = "mutated.snapshot"
		snapshot.Active[0].Spec.GrantsImmunityTo = []combat.Tag{"snapshot.immunity"}
		snapshot.Active[0].Spec.Modifiers = []combat.Modifier{{Flat: 9}}
		spec, err := effectsSpec(EffectShield, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, outcome := container.Apply(spec, 2, 1); outcome != combat.BuffApplied {
			t.Fatal("container mutation fixture failed", outcome)
		}
		container.SetTenacityBP(100)
		container.Tick(100)
		effectsCacheCompare(t, d, base)
	}
	// A previously used but empty container retains its sequence, not slices.
	empty := effectsCacheUnit(t, EffectShield)
	for empty.Round < 5 {
		empty, _ = effectsStateTestOpen(t, empty)
	}
	if empty.EffectsState == "" {
		t.Fatal("fixture lost the used-container encoding")
	}
	effectsCacheCompare(t, d, empty)
	effectsCacheCompare(t, d, empty)
	state, _, err := d.restoreState(empty)
	if err != nil || state.Buffs.Active != nil || state.Extras != nil {
		t.Fatal("nil slices changed on a used empty container", state, err)
	}
}

func TestEffectsCacheClonePreservesAllNestedSlices(t *testing.T) {
	// Production v2 rejects nonnil immunity/modifier lists. Exercise the
	// actual clone helper with richer in-memory data, without pretending that
	// such data is a valid persisted effects state.
	state := effectsStateTestDecode(t, effectsCacheUnit(t, EffectShield))
	state.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{"immune"}
	state.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{{Flat: 4}}
	before := effectsCacheJSON(t, state)
	cloned := cloneEffectsState(state)
	if !reflect.DeepEqual(cloned, state) {
		t.Fatal("clone changed values")
	}
	cloned.Extras[0].Balance++
	cloned.Buffs.Active[0].Source++
	cloned.Buffs.Active[0].Spec.Tags[0] = "changed"
	cloned.Buffs.Active[0].Spec.GrantsImmunityTo[0] = "changed"
	cloned.Buffs.Active[0].Spec.Modifiers[0].Flat++
	if effectsCacheJSON(t, state) != before {
		t.Fatal("deep clone aliases Extras, Active or nested BuffSpec slices")
	}
	for _, nonnil := range []bool{false, true} {
		s := effectsState{Version: 1}
		if nonnil {
			s.Extras = []effectsExtra{}
			s.Buffs.Active = []combat.BuffInstance{}
		}
		if !reflect.DeepEqual(cloneEffectsState(s), s) {
			t.Fatal("nil/empty top-level slices changed", nonnil)
		}
		s.Buffs.Active = []combat.BuffInstance{{}}
		if nonnil {
			s.Buffs.Active[0].Spec.Tags = []combat.Tag{}
			s.Buffs.Active[0].Spec.GrantsImmunityTo = []combat.Tag{}
			s.Buffs.Active[0].Spec.Modifiers = []combat.Modifier{}
		}
		if !reflect.DeepEqual(cloneEffectsState(s), s) {
			t.Fatal("nil/empty BuffSpec slices changed", nonnil)
		}
	}
}

func TestEffectsCacheLatestOwnerBoundAndNoErrorsStored(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield)
	d := &effectsDecoder{}
	empty := base
	empty.EffectsState = ""
	effectsCacheCompare(t, d, empty)
	bad := base
	bad.EffectsState = " " + bad.EffectsState
	effectsCacheCompare(t, d, bad)
	if d.entries != nil {
		t.Fatal("empty or failed restore allocated cache entries")
	}
	effectsCacheCompare(t, d, base)
	effectsCacheCompare(t, d, bad)
	if len(d.entries) != 1 || d.entries[base.ID].raw != base.EffectsState {
		t.Fatal("failed changed bytes replaced a successful owner entry")
	}
	changed := effectsCacheUnit(t, EffectSilence)
	effectsCacheCompare(t, d, changed)
	if len(d.entries) != 1 || d.entries[base.ID].raw != changed.EffectsState {
		t.Fatal("same owner retained multiple versions or a stale raw string")
	}
	effectsCacheCompare(t, d, empty)
	if len(d.entries) != 0 {
		t.Fatal("empty state retained an old owner entry")
	}
	// Fill the owner bound with small, legitimately expired container states.
	usedEmpty := base
	for usedEmpty.Round < 5 {
		usedEmpty, _ = effectsStateTestOpen(t, usedEmpty)
	}
	for id := 1; id <= MaxMembers; id++ {
		u := usedEmpty
		u.ID = UnitID(id)
		if err := d.validateState(u); err != nil {
			t.Fatal("bounded fixture rejected", id, err)
		}
	}
	if len(d.entries) != MaxMembers {
		t.Fatal("owner cache did not reach its bound", len(d.entries))
	}
	unknown := base
	unknown.ID = UnitID(MaxMembers + 1)
	effectsCacheCompare(t, d, unknown)
	if len(d.entries) != MaxMembers {
		t.Fatal("unknown owner grew the cache past its bound")
	}
	if _, found := d.entries[unknown.ID]; found {
		t.Fatal("full cache stored an unknown owner instead of uncached fallback")
	}
	bad.ID = unknown.ID
	effectsCacheCompare(t, d, bad)
	if len(d.entries) != MaxMembers {
		t.Fatal("error changed full cache size")
	}
	effectsCacheCompare(t, d, changed)
	if len(d.entries) != MaxMembers || d.entries[changed.ID].raw != changed.EffectsState {
		t.Fatal("full cache failed to replace an existing owner's latest value")
	}
	fresh := &effectsDecoder{}
	if fresh.entries != nil {
		t.Fatal("new decoder inherited another operation's entries")
	}
	effectsCacheCompare(t, fresh, base)
	if len(fresh.entries) != 1 || d.entries[base.ID].raw != changed.EffectsState {
		t.Fatal("separate operation caches share entries")
	}
}

func TestEffectsCacheCapacityFailureDoesNotPollute(t *testing.T) {
	source, target := effectsStateTestUnit(1), effectsStateTestUnit(2)
	var initial []StatusIntent
	for i := 0; i < maxEffectsInstances-1; i++ {
		initial = append(initial, effectsStateTestIntent(uint64(i+1), EffectShield, 1, 4))
	}
	target, _ = effectsStateTestApply(t, source, target, initial...)
	starts := map[UnitID]Unit{1: source, 2: target}
	before := maps.Clone(starts)
	intents := []StatusIntent{
		effectsStateTestIntent(100, EffectShield, 1, 2),
		effectsStateTestIntent(101, EffectShield, 1, 2),
	}
	p := Plan{Round: 2, Statuses: intents}
	d := &effectsDecoder{}
	effectsCacheCompare(t, d, target)
	want := validateStatusCapacityUsing(p, starts, nil)
	if want == nil {
		t.Fatal("capacity counterexample must overflow on its second intent")
	}
	effectsCacheSameError(t, validateStatusCapacityUsing(p, starts, d), want)
	if !maps.Equal(starts, before) {
		t.Fatal("capacity simulation changed input snapshots")
	}
	effectsCacheCompare(t, d, target)
	uncached, cached := maps.Clone(starts), maps.Clone(starts)
	wantFacts, wantErr := applyEndStatusesUsing(1, uncached, intents, nil)
	gotFacts, gotErr := applyEndStatusesUsing(1, cached, intents, d)
	effectsCacheSameError(t, gotErr, wantErr)
	if gotErr == nil || !reflect.DeepEqual(gotFacts, wantFacts) || !maps.Equal(cached, before) || !maps.Equal(uncached, before) {
		t.Fatal("failed close published its first successful intent", gotErr)
	}
	effectsCacheCompare(t, d, target)
	p.Statuses = intents[:1]
	if err := validateStatusCapacityUsing(p, starts, d); err != nil {
		t.Fatal("failure contaminated later capacity reservation", err)
	}
	wantFacts, wantErr = applyEndStatusesUsing(1, uncached, intents[:1], nil)
	gotFacts, gotErr = applyEndStatusesUsing(1, cached, intents[:1], d)
	effectsCacheSameError(t, gotErr, wantErr)
	if gotErr != nil || !reflect.DeepEqual(gotFacts, wantFacts) || !maps.Equal(cached, uncached) {
		t.Fatal("capacity failure contaminated a later successful close", gotErr)
	}
	effectsCacheCompare(t, d, target)
}

func TestEffectsCachePublicOperationsMatchUncached(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield, EffectDOT, EffectSilence)
	input := []Unit{base}
	before := slices.Clone(input)
	got, gotFacts, gotErr := RoundOpenEffects(2, input)
	want, wantFacts, wantErr := roundOpenEffectsUsing(2, input, nil)
	effectsCacheSameError(t, gotErr, wantErr)
	if gotErr != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotFacts, wantFacts) || !slices.Equal(input, before) {
		t.Fatal("public open differs from uncached or changes its input", gotErr)
	}
	oldResult, oldFacts := effectsCacheJSON(t, got), effectsCacheJSON(t, gotFacts)
	if _, _, err := RoundOpenEffects(3, got); err != nil {
		t.Fatal(err)
	}
	if effectsCacheJSON(t, got) != oldResult || effectsCacheJSON(t, gotFacts) != oldFacts {
		t.Fatal("later open changed previous returned snapshots/facts")
	}
	for _, absorbed := range []int64{0, 5, 12, -1, MaxStat + 1} {
		u := base
		if absorbed >= 0 && absorbed <= u.Shield {
			u.Shield -= absorbed
		}
		a, ae := consumeEffectShield(u, absorbed)
		b, be := consumeEffectShieldUsing(u, absorbed, nil)
		effectsCacheSameError(t, ae, be)
		if a != b {
			t.Fatal("public shield debit differs from uncached", absorbed, a, b)
		}
	}
	units := map[UnitID]Unit{1: effectsStateTestUnit(1), 2: base}
	intents := []StatusIntent{effectsStateTestIntent(99, EffectDOT, 2, 2)}
	uncached := maps.Clone(units)
	a, ae := applyEndStatuses(1, units, intents)
	b, be := applyEndStatusesUsing(1, uncached, intents, nil)
	effectsCacheSameError(t, ae, be)
	if ae != nil || !reflect.DeepEqual(a, b) || !maps.Equal(units, uncached) {
		t.Fatal("public close differs from uncached", ae)
	}
	p := Plan{Round: 2, Statuses: intents}
	effectsCacheSameError(t, validateStatusCapacity(p, units), validateStatusCapacityUsing(p, units, nil))
}

func effectsCacheJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEffectsCacheWarmValidationAllocatesLess(t *testing.T) {
	u := effectsCacheUnit(t, EffectShield, EffectDOT, EffectSilence)
	d := &effectsDecoder{}
	if err := d.validateState(u); err != nil {
		t.Fatal(err)
	}
	var cachedErr, uncachedErr error
	cached := testing.AllocsPerRun(20, func() { cachedErr = d.validateState(u) })
	uncached := testing.AllocsPerRun(20, func() { _, _, uncachedErr = restoreEffectsState(u) })
	if cachedErr != nil || uncachedErr != nil {
		t.Fatal("allocation fixture failed", cachedErr, uncachedErr)
	}
	if cached >= uncached {
		t.Fatalf("warm validation did not reduce allocations: cached=%g uncached=%g", cached, uncached)
	}
}
