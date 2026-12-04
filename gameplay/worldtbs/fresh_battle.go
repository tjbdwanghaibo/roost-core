package worldtbs

import (
	"fmt"
	"slices"
)

// FreshBattleUnits creates a detached local clock for a NEW encounter from
// current authoritative entity snapshots. It does not resume any old plan or
// execute expiry/DOT. Different already-committed owner rounds are permitted.
// HP, shield balances, effect identities and remaining lifetimes are preserved.
// The first new round is baseline+1. Persisted entity versions are separate from
// this rebased combat clock; callers must retain the original input for CAS.
func FreshBattleUnits(current []Unit) (units []Unit, baseline uint64, err error) {
	if len(current) > MaxStoreUnits {
		return nil, 0, ErrStoreFull
	}
	states := make([]effectsState, len(current))
	seen := make(map[UnitID]bool, len(current))
	for i, u := range current {
		if err := ValidateUnit(u); err != nil {
			return nil, 0, err
		}
		if seen[u.ID] {
			return nil, 0, fmt.Errorf("worldtbs: duplicate fresh battle unit %d", u.ID)
		}
		seen[u.ID] = true
		state, _, err := restoreEffectsState(u)
		if err != nil {
			return nil, 0, err
		}
		states[i] = state
		for _, buff := range state.Buffs.Active {
			// Nonempty state validation bounds Round and all ticks to int64.
			// An effect may be sealed to start at old Round+1, giving need=0.
			need := int64(u.Round) - buff.AppliedTick + 1
			if need > int64(baseline) {
				baseline = uint64(need)
			}
		}
	}
	units = slices.Clone(current)
	for i := range units {
		oldRound := int64(units[i].Round)
		state := states[i]
		for j := range state.Buffs.Active {
			buff := &state.Buffs.Active[j]
			buff.AppliedTick = int64(baseline) + (buff.AppliedTick - oldRound)
			buff.DueTick = int64(baseline) + (buff.DueTick - oldRound)
		}
		units[i].Round = baseline
		units[i].EffectsState, err = encodeEffectsState(state)
		if err != nil {
			return nil, 0, err
		}
		if err = ValidateUnit(units[i]); err != nil {
			return nil, 0, err
		}
	}
	return units, baseline, nil
}
