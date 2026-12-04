package worldtbs

import (
	"math"
	"reflect"
	"testing"
)

func TestEffectsCacheEmptyValidateMatchesLegacyRestore(t *testing.T) {
	var uncached *effectsDecoder
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"ordinary", func(*Unit) {}},
		{"round_over_maxint", func(u *Unit) { u.Round = uint64(math.MaxInt64) + 1 }},
		{"round_maxuint", func(u *Unit) { u.Round = math.MaxUint64 }},
		{"negative_shield", func(u *Unit) { u.Shield = -1 }},
		{"large_shield", func(u *Unit) { u.Shield = MaxStat + 1 }},
		{"city", func(u *Unit) { u.City = true }},
		{"city_bad_round_negative_shield", func(u *Unit) { u.City, u.Round, u.Shield = true, math.MaxUint64, -1 }},
		{"city_bad_round_large_shield", func(u *Unit) { u.City, u.Round, u.Shield = true, math.MaxUint64, MaxStat+1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := effectsStateTestUnit(2)
			tc.change(&u)
			wantState, wantContainer, wantErr := restoreEffectsState(u)
			if wantErr != nil || wantContainer == nil || !reflect.DeepEqual(wantState, effectsState{Version: 1}) {
				t.Fatal("empty restore oracle changed", wantState, wantErr)
			}
			d := &effectsDecoder{}
			effectsCacheSameError(t, d.validateState(u), wantErr)
			effectsCacheSameError(t, uncached.validateState(u), wantErr)
			if d.entries != nil {
				t.Fatal("empty validation allocated the zero-value decoder map")
			}
			// The validation-only shortcut must not change restoration's owned
			// state/container result, nor the nil receiver's uncached behavior.
			for _, decoder := range []*effectsDecoder{d, uncached} {
				state, container, err := decoder.restoreState(u)
				effectsCacheSameError(t, err, wantErr)
				if !reflect.DeepEqual(state, wantState) || container == nil || !reflect.DeepEqual(container.State(), wantContainer.State()) {
					t.Fatal("empty restore result drift", state, err)
				}
			}
			if d.entries != nil {
				t.Fatal("empty restoration allocated the zero-value decoder map")
			}
		})
	}
}

func TestEffectsCacheEmptyEvictsOnlyItsOwnerAndReleasesCapacity(t *testing.T) {
	a := effectsCacheUnit(t, EffectShield)
	b := a
	b.ID++
	d := &effectsDecoder{}
	for _, u := range []Unit{a, b} {
		if err := d.validateState(u); err != nil {
			t.Fatal(err)
		}
	}
	bEntry := d.entries[b.ID]
	bBefore := effectsCacheJSON(t, bEntry.state)
	emptyA := a
	emptyA.EffectsState = ""
	if err := d.validateState(emptyA); err != nil {
		t.Fatal(err)
	}
	if _, found := d.entries[a.ID]; found {
		t.Fatal("empty A retained its old cached state")
	}
	if got, found := d.entries[b.ID]; !found || len(d.entries) != 1 || got.raw != bEntry.raw || effectsCacheJSON(t, got.state) != bBefore {
		t.Fatal("clearing A changed B")
	}

	// The owner-bound test needs a full map, not MaxMembers repeat parses.
	// Owner ID is not encoded in state: reuse this fully validated immutable
	// entry as a test fixture without changing any of its nested state slices.
	d.entries = make(map[UnitID]effectsCacheEntry, MaxMembers)
	for id := 1; id <= MaxMembers; id++ {
		d.entries[UnitID(id)] = bEntry
	}
	unknown := a
	unknown.ID = UnitID(MaxMembers + 1)
	unknownEmpty := unknown
	unknownEmpty.EffectsState = ""
	if err := d.validateState(unknownEmpty); err != nil {
		t.Fatal(err)
	}
	if len(d.entries) != MaxMembers {
		t.Fatal("unknown empty owner evicted a full-cache entry", len(d.entries))
	}
	for id := 1; id <= MaxMembers; id++ {
		if entry, found := d.entries[UnitID(id)]; !found || entry.raw != bEntry.raw {
			t.Fatal("unknown empty owner changed another owner", id)
		}
	}
	if _, found := d.entries[unknown.ID]; found {
		t.Fatal("empty unknown owner was stored")
	}
	if err := d.validateState(emptyA); err != nil {
		t.Fatal(err)
	}
	if _, found := d.entries[a.ID]; found || len(d.entries) != MaxMembers-1 {
		t.Fatal("known empty owner did not free exactly one slot")
	}
	if err := d.validateState(unknown); err != nil {
		t.Fatal("released slot rejected a valid nonempty owner", err)
	}
	if entry, found := d.entries[unknown.ID]; !found || len(d.entries) != MaxMembers || entry.raw != unknown.EffectsState {
		t.Fatal("new nonempty owner did not occupy the released slot")
	}
	if _, found := d.entries[a.ID]; found {
		t.Fatal("new owner insertion resurrected cleared A")
	}
	if entry := d.entries[b.ID]; entry.raw != bEntry.raw || effectsCacheJSON(t, entry.state) != bBefore {
		t.Fatal("capacity release/reuse changed B's immutable state")
	}
}

func TestEffectsCacheEmptyOuterErrorsPrecedeEviction(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield)
	for _, tc := range []struct {
		name     string
		validate func(Unit, *effectsDecoder) error
		change   func(*Unit)
	}{
		{"effects/maxhp_negative", validateEffectsUnitUsing, func(u *Unit) { u.MaxHP = -1 }},
		{"effects/maxhp_large", validateEffectsUnitUsing, func(u *Unit) { u.MaxHP = MaxStat + 1 }},
		{"effects/maxhp_below_hp", validateEffectsUnitUsing, func(u *Unit) { u.MaxHP = u.HP - 1 }},
		{"effects/vamp_negative", validateEffectsUnitUsing, func(u *Unit) { u.VampBP = -1 }},
		{"effects/vamp_large", validateEffectsUnitUsing, func(u *Unit) { u.VampBP = 10001 }},
		{"effects/reflect_negative", validateEffectsUnitUsing, func(u *Unit) { u.ReflectBP = -1 }},
		{"effects/reflect_large", validateEffectsUnitUsing, func(u *Unit) { u.ReflectBP = 10001 }},
		{"unit/identity_id", validateUnitUsing, func(u *Unit) { u.ID = 0 }},
		{"unit/identity_zone", validateUnitUsing, func(u *Unit) { u.Zone = 0 }},
		{"unit/identity_epoch", validateUnitUsing, func(u *Unit) { u.Epoch = 0 }},
		{"unit/identity_faction", validateUnitUsing, func(u *Unit) { u.Faction = 0 }},
		{"unit/hp_negative", validateUnitUsing, func(u *Unit) { u.HP = -1 }},
		{"unit/hp_large", validateUnitUsing, func(u *Unit) { u.HP = MaxStat + 1 }},
		{"unit/shield_negative", validateUnitUsing, func(u *Unit) { u.Shield = -1 }},
		{"unit/shield_large", validateUnitUsing, func(u *Unit) { u.Shield = MaxStat + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := base
			u.EffectsState = ""
			tc.change(&u)
			warm := base
			// The decoder intentionally does not validate outer identity. Warm
			// the matching key even in the ID=0 counterexample, so an early
			// empty-state shortcut would visibly delete the entry under test.
			warm.ID = u.ID
			d := &effectsDecoder{}
			if err := d.validateState(warm); err != nil {
				t.Fatal("invalid warm-state fixture", err)
			}
			before := effectsCacheJSON(t, d.entries[warm.ID].state)
			want := tc.validate(u, nil)
			if want == nil {
				t.Fatal("outer-error fixture accepted by uncached oracle")
			}
			effectsCacheSameError(t, tc.validate(u, d), want)
			entry, found := d.entries[warm.ID]
			if !found || len(d.entries) != 1 || entry.raw != warm.EffectsState || effectsCacheJSON(t, entry.state) != before {
				t.Fatal("outer rejection reached empty validation and deleted/changed the old entry")
			}
		})
	}
}

func TestEffectsCacheEmptyClearRestoresColdValidationAndSequenceChecks(t *testing.T) {
	base := effectsCacheUnit(t, EffectShield, EffectSilence)
	for _, tc := range []struct {
		name   string
		change func(*Unit)
		valid  bool
	}{
		{"same_old_raw", func(*Unit) {}, true},
		{"same_raw_round_down", func(u *Unit) { u.Round = 0 }, false},
		{"same_raw_expired", func(u *Unit) { u.Round = 5 }, false},
		{"same_raw_round_overflow", func(u *Unit) { u.Round = math.MaxUint64 }, false},
		{"same_raw_pool_shortfall", func(u *Unit) { u.Shield = 0 }, false},
		{"same_raw_negative_shield", func(u *Unit) { u.Shield = -1 }, false},
		{"same_raw_large_shield", func(u *Unit) { u.Shield = MaxStat + 1 }, false},
		{"same_raw_city", func(u *Unit) { u.City = true }, false},
		{"noncanonical_raw", func(u *Unit) { u.EffectsState = " " + u.EffectsState }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &effectsDecoder{}
			if err := d.validateState(base); err != nil {
				t.Fatal(err)
			}
			empty := base
			empty.EffectsState = ""
			if err := d.validateState(empty); err != nil || len(d.entries) != 0 {
				t.Fatal("empty validation failed to clear the old entry", err)
			}
			u := base
			tc.change(&u)
			_, _, want := restoreEffectsState(u)
			if (want == nil) != tc.valid {
				t.Fatal("cold-validation fixture drift", want)
			}
			// validateState goes first so restoration cannot prewarm the miss.
			effectsCacheSameError(t, d.validateState(u), want)
			if want != nil && len(d.entries) != 0 {
				t.Fatal("failed cold validation repopulated the cleared entry")
			}
			if want == nil {
				if entry, found := d.entries[u.ID]; !found || len(d.entries) != 1 || entry.raw != u.EffectsState {
					t.Fatal("valid old bytes were not decoded and cached again")
				}
			}
			effectsCacheCompare(t, d, u)
		})
	}

	sequenceOnly := effectsCacheUnit(t, EffectShield)
	for sequenceOnly.Round < 5 {
		sequenceOnly, _ = effectsStateTestOpen(t, sequenceOnly)
	}
	state := effectsStateTestDecode(t, sequenceOnly)
	if sequenceOnly.EffectsState == "" || state.Buffs.Sequence == 0 || len(state.Buffs.Active) != 0 || len(state.Extras) != 0 {
		t.Fatal("fixture must have a nonempty sequence-only encoding")
	}
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"round_overflow", func(u *Unit) { u.Round = math.MaxUint64 }},
		{"negative_shield", func(u *Unit) { u.Shield = -1 }},
		{"large_shield", func(u *Unit) { u.Shield = MaxStat + 1 }},
	} {
		t.Run("sequence_only/"+tc.name, func(t *testing.T) {
			u := sequenceOnly
			tc.change(&u)
			_, _, want := restoreEffectsState(u)
			if want == nil {
				t.Fatal("nonempty sequence-only encoding bypassed the oracle's scalar checks")
			}
			cold, warm := &effectsDecoder{}, &effectsDecoder{}
			if err := warm.validateState(sequenceOnly); err != nil {
				t.Fatal(err)
			}
			for _, d := range []*effectsDecoder{cold, warm} {
				effectsCacheSameError(t, d.validateState(u), want)
				effectsCacheCompare(t, d, u)
			}
			if cold.entries != nil {
				t.Fatal("failed sequence-only miss allocated a cache entry")
			}
			if entry, found := warm.entries[u.ID]; !found || len(warm.entries) != 1 || entry.raw != sequenceOnly.EffectsState {
				t.Fatal("sequence-only hit rejection cleared the last valid nonempty entry")
			}
		})
	}
}
