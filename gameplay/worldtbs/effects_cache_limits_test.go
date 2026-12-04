package worldtbs

import (
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func effectsCacheLimitsState(t *testing.T, d *effectsDecoder, u Unit, sequence uint64, count int) effectsState {
	t.Helper()
	state, container, err := d.restoreState(u)
	if err != nil || container == nil || state.Version != 1 || state.Buffs.Sequence != sequence || state.Buffs.TenacityBP != 0 || len(state.Buffs.Active) != count || len(state.Extras) != count {
		t.Fatalf("state at round %d: %+v, container=%v, error=%v", u.Round, state, container, err)
	}
	if !reflect.DeepEqual(container.State(), state.Buffs) {
		t.Fatal("restored container differs from its persisted state")
	}
	raw, err := json.Marshal(state)
	if err != nil || u.EffectsState == "" || string(raw) != u.EffectsState {
		t.Fatalf("lost canonical nonempty state: %q / %v", u.EffectsState, err)
	}
	return state
}

func effectsCacheLimitsError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v, want %q", err, want)
	}
}

func effectsCacheLimitsReject(t *testing.T, d *effectsDecoder, u Unit, want string) {
	t.Helper()
	effectsCacheLimitsError(t, d.validateState(u), want)
	state, container, err := d.restoreState(u)
	effectsCacheLimitsError(t, err, want)
	if !reflect.DeepEqual(state, effectsState{}) || container != nil {
		t.Fatalf("rejection returned usable state/container: %+v / %v", state, container)
	}
}

func TestEffectsCacheLimitsMaximumTickAndSequence(t *testing.T) {
	u := effectsStateTestUnit(2)
	u.Round = math.MaxInt64 - 2
	// A legal, previously used empty container, two below MaxUint64.
	u.EffectsState = `{"v":1,"buffs":{"sequence":18446744073709551613}}`
	d := &effectsDecoder{}
	effectsCacheLimitsState(t, d, u, math.MaxUint64-2, 0)
	intent := StatusIntent{ID: 1, Source: 2, Target: 2, Kind: EffectShield, Amount: 1, Rounds: 1}
	units := map[UnitID]Unit{2: u}
	facts, err := applyEndStatusesUsing(u.Round, units, []StatusIntent{intent}, d)
	wantClose := map[UnitID][]Fact{2: {
		{Round: math.MaxInt64 - 2, Unit: 2, Source: 2, Kind: FactEffectAttempt, Amount: 1, Stage: "close", Effect: 1},
		{Round: math.MaxInt64 - 2, Unit: 2, Source: 2, Kind: FactEffectApplied, Amount: 1, Stage: "close", Effect: 1},
	}}
	if err != nil || !reflect.DeepEqual(facts, wantClose) {
		t.Fatalf("last append: facts=%+v, error=%v", facts, err)
	}
	u = units[2]
	state := effectsCacheLimitsState(t, d, u, math.MaxUint64-1, 1)
	buff := state.Buffs.Active[0]
	wantExtra := effectsExtra{Instance: math.MaxUint64 - 1, Kind: EffectShield, Intent: 1, Amount: 1, Balance: 1}
	if u.Round != math.MaxInt64-2 || u.Shield != 1 || buff.Instance != math.MaxUint64-1 || buff.Source != 2 || buff.Stacks != 1 || buff.AppliedTick != math.MaxInt64-1 || buff.DueTick != math.MaxInt64 || buff.Spec.DurationTicks != 1 || state.Extras[0] != wantExtra {
		t.Fatalf("last legal shield/ticks: %+v / %+v", u, state)
	}
	raw := u.EffectsState
	if d.entries[2].raw != raw {
		t.Fatal("next open must start with the exact raw already warm")
	}
	out, facts, err := roundOpenEffectsUsing(math.MaxInt64-1, []Unit{u}, d)
	if err != nil || len(out) != 1 || len(facts) != 0 {
		t.Fatalf("penultimate open: %+v / %+v / %v", out, facts, err)
	}
	u = out[0]
	if u.Round != math.MaxInt64-1 || u.Shield != 1 || u.EffectsState != raw || !reflect.DeepEqual(effectsCacheLimitsState(t, d, u, math.MaxUint64-1, 1), state) {
		t.Fatal("warm open changed a live duration-one shield")
	}
	out, facts, err = roundOpenEffectsUsing(math.MaxInt64, []Unit{u}, d)
	wantExpiry := map[UnitID][]Fact{2: {{Round: math.MaxInt64, Unit: 2, Source: 2, Kind: FactEffectExpired, Amount: 1, Stage: "open", Effect: math.MaxUint64 - 1}}}
	if err != nil || len(out) != 1 || !reflect.DeepEqual(facts, wantExpiry) {
		t.Fatalf("last-tick expiry: %+v / %+v / %v", out, facts, err)
	}
	u = out[0]
	if u.Round != math.MaxInt64 || u.Shield != 0 {
		t.Fatalf("last-tick snapshot: %+v", u)
	}
	effectsCacheLimitsState(t, d, u, math.MaxUint64-1, 0)

	// Lower only the round: exhaustion, not the tick limit, must reject append.
	u.Round = 1
	units = map[UnitID]Unit{2: u}
	before := maps.Clone(units)
	facts, err = applyEndStatusesUsing(1, units, []StatusIntent{intent}, d)
	effectsCacheLimitsError(t, err, "worldtbs: effects capacity or sequence exhausted for 2")
	if facts != nil || !maps.Equal(units, before) {
		t.Fatal("exhausted sequence append published facts or changed the input")
	}
	effectsCacheLimitsState(t, d, units[2], math.MaxUint64-1, 0)
}

func TestEffectsCacheLimitsFullShieldPool(t *testing.T) {
	const pool = int64(62_500_000)
	if MaxStat%16 != 0 || MaxStat/16 != pool || maxEffectsInstances != 16 {
		t.Fatal("fixture must be exactly sixteen equal pools totaling MaxStat")
	}
	u := effectsStateTestUnit(2)
	units := map[UnitID]Unit{2: u}
	var intents []StatusIntent
	for id := uint64(1); id <= 16; id++ {
		intents = append(intents, StatusIntent{ID: id, Source: 2, Target: 2, Kind: EffectShield, Amount: pool, Rounds: 2})
	}
	d := &effectsDecoder{}
	facts, err := applyEndStatusesUsing(1, units, intents, d)
	if err != nil || len(facts[2]) != 32 {
		t.Fatalf("full-pool application: %+v / %v", facts, err)
	}
	u = units[2]
	state := effectsCacheLimitsState(t, d, u, 16, 16)
	var total int64
	for i, buff := range state.Buffs.Active {
		id := combat.BuffInstanceID(i + 1)
		want := effectsExtra{Instance: id, Kind: EffectShield, Intent: uint64(id), Amount: pool, Balance: pool}
		if buff.Instance != id || buff.Source != 2 || buff.Stacks != 1 || buff.AppliedTick != 2 || buff.DueTick != 4 || state.Extras[i] != want {
			t.Fatalf("pool %d: %+v / %+v", i, buff, state.Extras[i])
		}
		total += state.Extras[i].Balance
	}
	if u.Round != 1 || u.Shield != MaxStat || total != MaxStat {
		t.Fatalf("full aggregate: round=%d, shield=%d, pools=%d", u.Round, u.Shield, total)
	}
	entry := effectsCacheEntry{raw: u.EffectsState, state: cloneEffectsState(state)}
	short := u
	short.Shield = MaxStat - 1
	effectsCacheLimitsReject(t, d, short, "worldtbs: invalid effects state for 2: temporary pools exceed aggregate shield")
	if len(d.entries) != 1 || !reflect.DeepEqual(d.entries[2], entry) {
		t.Fatal("one-point shortfall changed the last successful entry")
	}
	effectsCacheLimitsState(t, d, u, 16, 16)

	settled := u
	settled.Shield = 0 // The damage pipeline has already settled the aggregate.
	spent, err := consumeEffectShieldUsing(settled, MaxStat, d)
	if err != nil || spent.Round != 1 || spent.Shield != 0 || spent.EffectsState == u.EffectsState {
		t.Fatalf("maximum absorption: %+v / %v", spent, err)
	}
	wantSpent := cloneEffectsState(state)
	for i := range wantSpent.Extras {
		wantSpent.Extras[i].Balance = 0
	}
	if !reflect.DeepEqual(effectsCacheLimitsState(t, d, spent, 16, 16), wantSpent) {
		t.Fatal("maximum absorption did not empty every pool while retaining instances and sequence")
	}
	spentRaw := spent.EffectsState
	for round := uint64(2); round <= 4; round++ {
		out, gotFacts, err := roundOpenEffectsUsing(round, []Unit{spent}, d)
		if err != nil || len(out) != 1 {
			t.Fatalf("spent-pool open %d: %+v / %v", round, out, err)
		}
		spent = out[0]
		if spent.Round != round || spent.Shield != 0 {
			t.Fatalf("spent pools were charged twice at round %d: %+v", round, spent)
		}
		if round < 4 {
			if spent.EffectsState != spentRaw || len(gotFacts) != 0 {
				t.Fatal("unexpired empty pools changed state or emitted expiry")
			}
			continue
		}
		var expired []Fact
		for id := uint64(1); id <= 16; id++ {
			expired = append(expired, Fact{Round: 4, Unit: 2, Source: 2, Kind: FactEffectExpired, Amount: 0, Stage: "open", Effect: id})
		}
		if !reflect.DeepEqual(gotFacts, map[UnitID][]Fact{2: expired}) {
			t.Fatalf("depleted-pool expiry facts: %+v", gotFacts)
		}
		effectsCacheLimitsState(t, d, spent, 16, 0)
	}
}

func TestEffectsCacheLimitsWarmContextAndNewRaw(t *testing.T) {
	u := effectsStateTestUnit(2)
	u.Round = math.MaxInt64 - 2
	u.EffectsState = `{"v":1,"buffs":{"sequence":18446744073709551613}}`
	units := map[UnitID]Unit{2: u}
	d := &effectsDecoder{}
	intent := StatusIntent{ID: 1, Source: 2, Target: 2, Kind: EffectSilence, Rounds: 1}
	if _, err := applyEndStatusesUsing(u.Round, units, []StatusIntent{intent}, d); err != nil {
		t.Fatal(err)
	}
	u = units[2]
	state := effectsCacheLimitsState(t, d, u, math.MaxUint64-1, 1)
	if state.Buffs.Active[0].DueTick != math.MaxInt64 || state.Extras[0].Kind != EffectSilence {
		t.Fatal("fixture must retain live silence at the maximum due tick")
	}
	entry := effectsCacheEntry{raw: u.EffectsState, state: cloneEffectsState(state)}
	expired, city, changed := u, u, u
	expired.Round, city.City = math.MaxInt64, true
	state.Buffs.Sequence = math.MaxUint64
	raw, err := json.Marshal(state)
	if err != nil || len(raw) != len(u.EffectsState) || string(raw) == u.EffectsState {
		t.Fatal("sequence mutation must change bytes without changing their length", err)
	}
	changed.EffectsState = string(raw)
	for _, tc := range []struct {
		name string
		unit Unit
		want string
	}{
		{"warm_expired_tick", expired, "worldtbs: invalid effects state for 2: application or expiration tick"},
		{"warm_city", city, "worldtbs: invalid effects state for 2: silence metadata or city recipient"},
		{"new_raw_exhausted_sequence", changed, "worldtbs: invalid effects state for 2: version, sequence, capacity or round"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			effectsCacheLimitsReject(t, d, tc.unit, tc.want)
			if len(d.entries) != 1 || !reflect.DeepEqual(d.entries[2], entry) {
				t.Fatal("failed context/new bytes replaced or mutated the successful entry")
			}
			if got := effectsCacheLimitsState(t, d, u, math.MaxUint64-1, 1); !reflect.DeepEqual(got, entry.state) {
				t.Fatal("failed validation contaminated restoration of the original context")
			}
		})
	}
}

func TestEffectsCacheLimitsFailureAtomicity(t *testing.T) {
	a, b := effectsStateTestUnit(1), effectsStateTestUnit(2)
	units := map[UnitID]Unit{1: a}
	shield := StatusIntent{ID: 1, Source: 1, Target: 1, Kind: EffectShield, Amount: 9, Rounds: 1}
	if _, err := applyEndStatuses(1, units, []StatusIntent{shield}); err != nil {
		t.Fatal(err)
	}
	a, _ = effectsStateTestOpen(t, units[1])
	b.Round, b.EffectsState = 2, "{}"
	if a.Round != 2 || a.Shield != 9 || a.ID >= b.ID {
		t.Fatal("valid first member must expire a shield before the sorted bad member")
	}
	wantOpenFacts := map[UnitID][]Fact{1: {{Round: 3, Unit: 1, Source: 1, Kind: FactEffectExpired, Amount: 9, Stage: "open", Effect: 1}}}
	control, controlFacts, err := roundOpenEffectsUsing(3, []Unit{a}, nil)
	if err != nil || len(control) != 1 || control[0].Round != 3 || control[0].Shield != 0 || control[0].EffectsState == a.EffectsState || !reflect.DeepEqual(controlFacts, wantOpenFacts) {
		t.Fatalf("first member must perform real expiry work: %+v / %+v / %v", control, controlFacts, err)
	}
	d := &effectsDecoder{}
	effectsCacheLimitsState(t, d, a, 1, 1)
	input := []Unit{a, b}
	before := slices.Clone(input)
	out, facts, err := roundOpenEffectsUsing(3, input, d)
	effectsCacheLimitsError(t, err, "worldtbs: invalid effects state for 2: noncanonical encoding")
	if out != nil || facts != nil || !slices.Equal(input, before) {
		t.Fatal("failed open published partial output or mutated the actual input slice")
	}
	if len(d.entries) != 1 || d.entries[1].raw != control[0].EffectsState {
		t.Fatal("fixture did not reach the first member's changed working state before failure")
	}
	// The successful speculative parse is not authority to advance caller state.
	input[1].EffectsState = ""
	before = slices.Clone(input)
	out, facts, err = roundOpenEffectsUsing(3, input, d)
	wantB := input[1]
	wantB.Round = 3
	if err != nil || len(out) != 2 || out[0] != control[0] || out[1] != wantB || !reflect.DeepEqual(facts, wantOpenFacts) || !slices.Equal(input, before) {
		t.Fatalf("same-decoder open recovery used failed working state: %+v / %+v / %v", out, facts, err)
	}

	units = map[UnitID]Unit{1: a}
	unitsBefore := maps.Clone(units)
	intents := []StatusIntent{
		{ID: 2, Source: 1, Target: 1, Kind: EffectShield, Amount: 4, Rounds: 1},
		{ID: 3, Source: 1, Target: 99, Kind: EffectShield, Amount: 1, Rounds: 1},
	}
	intentsBefore := slices.Clone(intents)
	facts, err = applyEndStatusesUsing(2, units, intents, d)
	effectsCacheLimitsError(t, err, "worldtbs: invalid status endpoints for 3")
	if facts != nil || !maps.Equal(units, unitsBefore) || !slices.Equal(intents, intentsBefore) {
		t.Fatal("failed close published its first intent or changed caller inputs")
	}
	pending := d.entries[1]
	if pending.raw == a.EffectsState || pending.state.Buffs.Sequence != 2 || len(pending.state.Buffs.Active) != 2 || len(pending.state.Extras) != 2 || pending.state.Extras[1].Balance != 4 {
		t.Fatal("first close intent must have changed only the private working state")
	}
	facts, err = applyEndStatusesUsing(2, units, intents[:1], d)
	wantCloseFacts := map[UnitID][]Fact{1: {
		{Round: 2, Unit: 1, Source: 1, Kind: FactEffectAttempt, Amount: 4, Stage: "close", Effect: 2},
		{Round: 2, Unit: 1, Source: 1, Kind: FactEffectApplied, Amount: 4, Stage: "close", Effect: 2},
	}}
	got := units[1]
	if err != nil || got.Round != 2 || got.Shield != 13 || got.HP != 100 || got.EffectsState != pending.raw || !reflect.DeepEqual(facts, wantCloseFacts) || !slices.Equal(intents, intentsBefore) {
		t.Fatalf("same-decoder close recovery duplicated/skipped the first intent: %+v / %+v / %v", got, facts, err)
	}
	state := effectsCacheLimitsState(t, d, got, 2, 2)
	if state.Extras[0].Balance != 9 || state.Extras[1] != (effectsExtra{Instance: 2, Kind: EffectShield, Intent: 2, Amount: 4, Balance: 4}) || state.Buffs.Active[1].Instance != 2 || state.Buffs.Active[1].AppliedTick != 3 || state.Buffs.Active[1].DueTick != 4 {
		t.Fatalf("failed close changed pool balances or consumed a sequence: %+v", state)
	}
}
