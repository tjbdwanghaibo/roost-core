package worldtbs

import (
	"fmt"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// effectsDecoder reuses successful parses within one sequential operation. Its
// zero value is ready to use; a nil receiver retains the uncached oracle path.
// Entries own immutable snapshots and retain only the latest successful raw
// state per owner, with at most MaxMembers owners.
type effectsDecoder struct {
	entries map[UnitID]effectsCacheEntry
}

type effectsCacheEntry struct {
	raw   string
	state effectsState
}

func (d *effectsDecoder) validateState(u Unit) error {
	if d != nil {
		if u.EffectsState == "" {
			// The original empty-state restore unconditionally succeeds. This
			// validation-only caller discards its state/container, so do not
			// construct them. Keep the same owner eviction and leave both
			// restoration and the nil-receiver oracle on their original path.
			delete(d.entries, u.ID)
			return nil
		}
		if entry, ok := d.entries[u.ID]; ok && entry.raw == u.EffectsState {
			return validateCachedEffectsContext(u, entry.state)
		}
	}
	_, _, err := d.restoreState(u)
	return err
}

func (d *effectsDecoder) restoreState(u Unit) (effectsState, *combat.BuffContainer, error) {
	if d == nil {
		return restoreEffectsState(u)
	}
	if u.EffectsState == "" {
		// Empty state deliberately bypasses Round/Shield checks in the original
		// restore. Do not keep an entry for it or an older successful state.
		delete(d.entries, u.ID)
		return restoreEffectsState(u)
	}
	if entry, ok := d.entries[u.ID]; ok && entry.raw == u.EffectsState {
		if err := validateCachedEffectsContext(u, entry.state); err != nil {
			return effectsState{}, nil, err
		}
		state := cloneEffectsState(entry.state)
		// RestoreBuffContainer copies instances and every BuffSpec slice, so
		// neither the container nor state shares mutable storage with the cache
		// (or with each other).
		container, err := combat.RestoreBuffContainer(state.Buffs)
		if err != nil {
			return effectsState{}, nil, fmt.Errorf("worldtbs: invalid effects state for %d: %s", u.ID, err.Error())
		}
		return state, container, nil
	}

	// A changed byte must pass the entire original decoder, canonical check,
	// metadata validation and container restore. Failed reads leave prior
	// successful entries intact and never become cached results.
	state, container, err := restoreEffectsState(u)
	if err != nil {
		return state, container, err
	}
	if _, exists := d.entries[u.ID]; exists || len(d.entries) < MaxMembers {
		if d.entries == nil {
			d.entries = make(map[UnitID]effectsCacheEntry)
		}
		d.entries[u.ID] = effectsCacheEntry{raw: u.EffectsState, state: cloneEffectsState(state)}
	}
	// At capacity an unknown owner still gets the full uncached result.
	return state, container, nil
}

// validateCachedEffectsContext repeats every check that depends on Unit, in the
// original error order. All omitted checks depend only on the exact raw bytes:
// a successful full restore already proved canonical encoding, static metadata,
// tick relationships and container invariants. Deep-owned immutable entries
// keep that proof true; only Round, Shield and City can change acceptance, while
// the current ID must format every error. This is parsing reuse, not authority
// to skip the caller's separate scalar, identity or roster validation.
func validateCachedEffectsContext(u Unit, state effectsState) error {
	bad := func(reason string) error {
		return fmt.Errorf("worldtbs: invalid effects state for %d: %s", u.ID, reason)
	}
	if u.Round > math.MaxInt64 || !inStatRange(u.Shield) {
		return bad("version, sequence, capacity or round")
	}
	var pools int64
	for i, buff := range state.Buffs.Active {
		if uint64(buff.AppliedTick) > u.Round+1 || uint64(buff.DueTick) <= u.Round {
			return bad("application or expiration tick")
		}
		extra := state.Extras[i]
		switch extra.Kind {
		case EffectShield:
			pools += extra.Balance
		case EffectSilence:
			if u.City {
				return bad("silence metadata or city recipient")
			}
		case EffectDOT:
			if u.City {
				return bad("DOT metadata or city recipient")
			}
		}
	}
	if pools > u.Shield {
		return bad("temporary pools exceed aggregate shield")
	}
	return nil
}

func cloneEffectsState(state effectsState) effectsState {
	// slices.Clone preserves nil versus non-nil empty slices, unlike appending
	// to nil. Clone every Spec slice even when valid v2 states leave it empty.
	state.Buffs.Active = slices.Clone(state.Buffs.Active)
	for i := range state.Buffs.Active {
		spec := &state.Buffs.Active[i].Spec
		spec.Tags = slices.Clone(spec.Tags)
		spec.GrantsImmunityTo = slices.Clone(spec.GrantsImmunityTo)
		spec.Modifiers = slices.Clone(spec.Modifiers)
	}
	state.Extras = slices.Clone(state.Extras)
	return state
}
