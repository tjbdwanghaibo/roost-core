package worldtbs

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

const (
	maxEffectsInstances  = 16
	maxEffectsRounds     = 1024
	maxEffectsStateBytes = 8192
)

// State-event vocabulary in the explicit v2 profile. Open events identify the
// container instance in Effect; close events identify the sealed status intent.
// Expiration Amount is the removed shield balance, or 1 for silence/DOT.
// Attempts/suppression carry raw Amount (zero for silence); applied silence is 1.
// DOT damage and absorption report actual HP/shield loss, never raw overkill.
const (
	FactEffectExpired       = "effect_expired"
	FactEffectAttempt       = "effect_attempt"
	FactEffectApplied       = "effect_applied"
	FactEffectSuppressed    = "effect_suppressed"
	FactEffectDOTAttempt    = "dot_attempt"
	FactEffectDOTSuppressed = "dot_suppressed"
	FactEffectDOTShield     = "dot_shield"
	FactEffectDOTDamage     = "dot_damage"
	FactEffectDOTDeath      = "dot_death"
)

// Unit contains only this immutable canonical JSON string, never a mutable
// container. The container remains the sole authority for stacking and expiry.
// Extra records are aligned one-to-one with Active in increasing instance order.
// Amount retains the original grant/raw DOT; Balance is the unspent grant.
type effectsState struct {
	Version uint8                     `json:"v"`
	Buffs   combat.BuffContainerState `json:"buffs"`
	Extras  []effectsExtra            `json:"extras,omitempty"`
}

type effectsExtra struct {
	Instance    combat.BuffInstanceID `json:"i"`
	Kind        string                `json:"k"`
	Intent      uint64                `json:"c"`
	Amount      int64                 `json:"a,omitempty"`
	Balance     int64                 `json:"b,omitempty"`
	DamageType  combat.DamageType     `json:"d,omitempty"`
	Penetration int64                 `json:"p,omitempty"`
}

func hasEffectsAttributes(u Unit) bool {
	return u.MaxHP != 0 || u.VampBP != 0 || u.ReflectBP != 0 || u.EffectsState != ""
}

// validateEffectsUnit permits all-zero legacy extensions. Requiring positive
// MaxHP for live v2 participants is the roster validator's responsibility.
func validateEffectsUnit(u Unit) error {
	return validateEffectsUnitUsing(u, nil)
}

func validateEffectsUnitUsing(u Unit, decoder *effectsDecoder) error {
	if !inStatRange(u.MaxHP) || u.MaxHP != 0 && u.MaxHP < u.HP || u.VampBP < 0 || u.VampBP > combat.BasisPointScale || u.ReflectBP < 0 || u.ReflectBP > combat.BasisPointScale {
		return fmt.Errorf("worldtbs: invalid effects attributes for %d", u.ID)
	}
	return decoder.validateState(u)
}

func effectsSpec(kind string, rounds uint32) (combat.BuffSpec, error) {
	var id combat.BuffID
	switch kind {
	case EffectShield:
		id = 1
	case EffectSilence:
		id = 2
	case EffectDOT:
		id = 3
	default:
		return combat.BuffSpec{}, fmt.Errorf("worldtbs: unknown effect kind %q", kind)
	}
	if rounds == 0 || rounds > maxEffectsRounds {
		return combat.BuffSpec{}, fmt.Errorf("worldtbs: invalid effect duration %d", rounds)
	}
	return combat.BuffSpec{ID: id, Tags: []combat.Tag{combat.Tag("worldtbs." + kind + ".v2")}, MaxStacks: 1, StackPolicy: combat.BuffIndependent, DurationTicks: int64(rounds)}, nil
}

func encodeEffectsState(state effectsState) (string, error) {
	// Once used, an empty container keeps its sequence, so IDs never recycle.
	if state.Buffs.Sequence == 0 && len(state.Buffs.Active) == 0 && len(state.Extras) == 0 {
		return "", nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("worldtbs: encode effects: %w", err)
	}
	if len(data) > maxEffectsStateBytes {
		return "", fmt.Errorf("worldtbs: effects state exceeds %d bytes", maxEffectsStateBytes)
	}
	return string(data), nil
}

func restoreEffectsState(u Unit) (effectsState, *combat.BuffContainer, error) {
	bad := func(reason string) (effectsState, *combat.BuffContainer, error) {
		return effectsState{}, nil, fmt.Errorf("worldtbs: invalid effects state for %d: %s", u.ID, reason)
	}
	if u.EffectsState == "" {
		return effectsState{Version: 1}, combat.NewBuffContainer(), nil
	}
	if len(u.EffectsState) > maxEffectsStateBytes {
		return bad("size limit")
	}
	var state effectsState
	if err := json.Unmarshal([]byte(u.EffectsState), &state); err != nil {
		return bad("invalid JSON")
	}
	// Comparing the entire re-encoding also rejects unknown/duplicate/case-folded
	// keys, whitespace, omitted mandatory fields, null lists and alternate numbers.
	encoded, err := encodeEffectsState(state)
	if err != nil || encoded != u.EffectsState {
		return bad("noncanonical encoding")
	}
	if state.Version != 1 || state.Buffs.Sequence == 0 || state.Buffs.Sequence == math.MaxUint64 || state.Buffs.TenacityBP != 0 || len(state.Buffs.Active) > maxEffectsInstances || len(state.Buffs.Active) != len(state.Extras) || u.Round > math.MaxInt64 || !inStatRange(u.Shield) {
		return bad("version, sequence, capacity or round")
	}
	var previous combat.BuffInstanceID
	var previousTick int64
	var pools int64
	for i, buff := range state.Buffs.Active {
		extra := state.Extras[i]
		if buff.Instance <= previous || uint64(buff.Instance) > state.Buffs.Sequence || extra.Instance != buff.Instance || extra.Intent == 0 || buff.Source <= 0 || buff.Stacks != 1 {
			return bad("instance ordering, source or metadata")
		}
		if buff.Spec.DurationTicks < 1 || buff.Spec.DurationTicks > maxEffectsRounds {
			return bad("duration")
		}
		spec, err := effectsSpec(extra.Kind, uint32(buff.Spec.DurationTicks))
		if err != nil || !reflect.DeepEqual(spec, buff.Spec) {
			return bad("unexpected buff spec, policy or tags")
		}
		if buff.AppliedTick < 1 || buff.AppliedTick < previousTick || uint64(buff.AppliedTick) > u.Round+1 || buff.AppliedTick > math.MaxInt64-buff.Spec.DurationTicks || buff.DueTick != buff.AppliedTick+buff.Spec.DurationTicks || uint64(buff.DueTick) <= u.Round {
			return bad("application or expiration tick")
		}
		if !inStatRange(extra.Amount) || !inStatRange(extra.Balance) || !inStatRange(extra.Penetration) || extra.DamageType > combat.DamageTypeMagical {
			return bad("metadata amounts or damage channel")
		}
		switch extra.Kind {
		case EffectShield:
			if extra.Amount == 0 || extra.Balance > extra.Amount || extra.DamageType != combat.DamageTypeTrue || extra.Penetration != 0 {
				return bad("shield metadata")
			}
			pools += extra.Balance // at most 16 * MaxStat, well within int64
		case EffectSilence:
			if extra.Amount != 0 || extra.Balance != 0 || extra.DamageType != combat.DamageTypeTrue || extra.Penetration != 0 || u.City {
				return bad("silence metadata or city recipient")
			}
		case EffectDOT:
			if extra.Amount == 0 || extra.Balance != 0 || u.City {
				return bad("DOT metadata or city recipient")
			}
		}
		previous, previousTick = buff.Instance, buff.AppliedTick
	}
	if pools > u.Shield {
		return bad("temporary pools exceed aggregate shield")
	}
	container, err := combat.RestoreBuffContainer(state.Buffs)
	if err != nil {
		return bad(err.Error())
	}
	return state, container, nil
}

// EffectsSilenced is a runtime query after RoundOpenEffects. A newly sealed
// end-of-round status is deliberately not effective in its application round.
func EffectsSilenced(u Unit) (bool, error) {
	decoder := &effectsDecoder{}
	if err := validateEffectsUnitUsing(u, decoder); err != nil {
		return false, err
	}
	state, _, err := decoder.restoreState(u)
	if err != nil {
		return false, err
	}
	for i, buff := range state.Buffs.Active {
		if state.Extras[i].Kind == EffectSilence && uint64(buff.AppliedTick) <= u.Round {
			return true, nil
		}
	}
	return false, nil
}

func consumeEffectsPools(state *effectsState, absorbed int64) {
	for i := range state.Extras {
		extra := &state.Extras[i]
		if extra.Kind == EffectShield {
			n := min(absorbed, extra.Balance)
			extra.Balance -= n
			absorbed -= n
		}
		if absorbed == 0 {
			break
		}
	}
}

// consumeEffectShield accepts the already-settled aggregate shield. Reconstruct
// only its prior value for validation, then debit temporary pools FIFO before
// intrinsic shield. It never subtracts absorbed damage from u.Shield again.
func consumeEffectShield(u Unit, absorbed int64) (Unit, error) {
	return consumeEffectShieldUsing(u, absorbed, &effectsDecoder{})
}

func consumeEffectShieldUsing(u Unit, absorbed int64, decoder *effectsDecoder) (Unit, error) {
	if !inStatRange(absorbed) || !inStatRange(u.Shield) || absorbed > MaxStat-u.Shield {
		return u, fmt.Errorf("worldtbs: invalid shield absorption for %d", u.ID)
	}
	before := u
	before.Shield += absorbed
	if err := validateEffectsUnitUsing(before, decoder); err != nil {
		return u, err
	}
	state, _, err := decoder.restoreState(before)
	if err != nil {
		return u, err
	}
	consumeEffectsPools(&state, absorbed)
	encoded, err := encodeEffectsState(state)
	if err != nil {
		return u, err
	}
	u.EffectsState = encoded
	return u, nil
}

// RoundOpenEffects advances every supplied member exactly once, including dead
// and withdrawn members. Source units need not be supplied for persisted DOT.
// The returned snapshots/facts are private, with snapshots sorted by UnitID.
func RoundOpenEffects(round uint64, units []Unit) ([]Unit, map[UnitID][]Fact, error) {
	return roundOpenEffectsUsing(round, units, &effectsDecoder{})
}

func roundOpenEffectsUsing(round uint64, units []Unit, decoder *effectsDecoder) ([]Unit, map[UnitID][]Fact, error) {
	if round == 0 || round > math.MaxInt64 || len(units) > MaxMembers {
		return nil, nil, fmt.Errorf("worldtbs: invalid effects round or roster size")
	}
	next := slices.Clone(units)
	slices.SortFunc(next, func(a, b Unit) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	facts := make(map[UnitID][]Fact)
	for i := range next {
		u := next[i]
		if i > 0 && next[i-1].ID == u.ID || u.Round != round-1 {
			return nil, nil, fmt.Errorf("worldtbs: duplicate effects unit or nonconsecutive round for %d", u.ID)
		}
		if err := validateUnitUsing(u, decoder); err != nil {
			return nil, nil, err
		}
		if err := validateEffectsUnitUsing(u, decoder); err != nil {
			return nil, nil, err
		}
		state, container, err := decoder.restoreState(u)
		if err != nil {
			return nil, nil, err
		}
		u.Round = round
		emit := func(kind string, source int64, instance combat.BuffInstanceID, amount int64) {
			facts[u.ID] = append(facts[u.ID], Fact{Round: round, Unit: u.ID, Kind: kind, Source: UnitID(source), Amount: amount, Stage: "open", Effect: uint64(instance)})
		}
		expired := container.Tick(int64(round))
		for _, buff := range expired {
			for j, extra := range state.Extras {
				if extra.Instance != buff.Instance {
					continue
				}
				amount := int64(1)
				if extra.Kind == EffectShield {
					amount = extra.Balance
					u.Shield -= amount
				}
				emit(FactEffectExpired, buff.Source, buff.Instance, amount)
				state.Extras = append(state.Extras[:j], state.Extras[j+1:]...)
				break
			}
		}
		state.Buffs = container.State()
		for j, buff := range state.Buffs.Active {
			extra := state.Extras[j]
			if extra.Kind != EffectDOT || uint64(buff.AppliedTick) > round {
				continue
			}
			emit(FactEffectDOTAttempt, buff.Source, buff.Instance, extra.Amount)
			if u.HP == 0 {
				emit(FactEffectDOTSuppressed, buff.Source, buff.Instance, extra.Amount)
				continue
			}
			source := combat.Combatant{Penetration: extra.Penetration}
			target := combat.Combatant{Alive: true, Health: u.HP, Shield: u.Shield, Armor: u.Armor, MagicResistance: u.MagicResistance}
			outcome, ok := combat.ResolveDamage(&source, &target, combat.DamageInput{Amount: extra.Amount, Type: extra.DamageType}, nil)
			if !ok {
				return nil, nil, fmt.Errorf("worldtbs: invalid DOT recipient %d", u.ID)
			}
			u.HP, u.Shield = target.Health, target.Shield
			consumeEffectsPools(&state, outcome.Absorbed)
			if outcome.Absorbed > 0 {
				emit(FactEffectDOTShield, buff.Source, buff.Instance, outcome.Absorbed)
			}
			if outcome.HealthDamage > 0 {
				emit(FactEffectDOTDamage, buff.Source, buff.Instance, outcome.HealthDamage)
			}
			if outcome.Killed {
				emit(FactEffectDOTDeath, buff.Source, buff.Instance, 1)
			}
		}
		u.EffectsState, err = encodeEffectsState(state)
		if err != nil {
			return nil, nil, err
		}
		if err := validateEffectsUnitUsing(u, decoder); err != nil {
			return nil, nil, err
		}
		next[i] = u
	}
	return next, facts, nil
}

func validateEffectsIntent(round uint64, intent StatusIntent) error {
	if intent.ID == 0 || intent.Source <= 0 || intent.Target <= 0 || round == 0 || round >= math.MaxInt64 || intent.Rounds == 0 || intent.Rounds > maxEffectsRounds || uint64(intent.Rounds) > math.MaxInt64-round-1 {
		return fmt.Errorf("worldtbs: invalid status identity, duration or round")
	}
	if _, err := effectsSpec(intent.Kind, intent.Rounds); err != nil {
		return err
	}
	if !inStatRange(intent.Amount) || intent.DamageType > combat.DamageTypeMagical {
		return fmt.Errorf("worldtbs: invalid status amount or damage type")
	}
	if intent.Kind == EffectSilence {
		if intent.Amount != 0 || intent.DamageType != combat.DamageTypeTrue {
			return fmt.Errorf("worldtbs: silence cannot carry damage")
		}
	} else if intent.Amount == 0 || intent.Kind == EffectShield && intent.DamageType != combat.DamageTypeTrue {
		return fmt.Errorf("worldtbs: invalid shield/DOT grant")
	}
	return nil
}

// appendEffectsIntent delegates creation/expiry to BuffContainer, retaining the
// host metadata alongside its immutable snapshot. It does not mutate Unit.
func appendEffectsIntent(state *effectsState, container *combat.BuffContainer, round uint64, intent StatusIntent, penetration int64) error {
	if len(state.Buffs.Active) >= maxEffectsInstances || state.Buffs.Sequence >= math.MaxUint64-1 {
		return fmt.Errorf("worldtbs: effects capacity or sequence exhausted for %d", intent.Target)
	}
	spec, err := effectsSpec(intent.Kind, intent.Rounds)
	if err != nil {
		return err
	}
	id, outcome := container.Apply(spec, int64(round+1), int64(intent.Source))
	if outcome != combat.BuffApplied || id == 0 {
		return fmt.Errorf("worldtbs: independent status was not applied")
	}
	extra := effectsExtra{Instance: id, Kind: intent.Kind, Intent: intent.ID, Amount: intent.Amount}
	if intent.Kind == EffectShield {
		extra.Balance = intent.Amount
	}
	if intent.Kind == EffectDOT {
		extra.DamageType, extra.Penetration = intent.DamageType, penetration
	}
	state.Buffs = container.State()
	state.Extras = append(state.Extras, extra)
	return nil
}

// applyEndStatuses mutates only on complete success. The caller owns units;
// factions, declared endpoints and withdrawn membership are checked by core.
func applyEndStatuses(round uint64, units map[UnitID]Unit, intents []StatusIntent) (map[UnitID][]Fact, error) {
	return applyEndStatusesUsing(round, units, intents, &effectsDecoder{})
}

func applyEndStatusesUsing(round uint64, units map[UnitID]Unit, intents []StatusIntent, decoder *effectsDecoder) (map[UnitID][]Fact, error) {
	if round == 0 || round > math.MaxInt64 || len(units) > MaxMembers || len(intents) > MaxStatuses {
		return nil, fmt.Errorf("worldtbs: invalid effects close round or size")
	}
	ordered := slices.Clone(intents)
	slices.SortFunc(ordered, func(a, b StatusIntent) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	changed := make(map[UnitID]Unit)
	facts := make(map[UnitID][]Fact)
	lookup := func(id UnitID) (Unit, bool) {
		if u, ok := changed[id]; ok {
			return u, true
		}
		u, ok := units[id]
		return u, ok
	}
	for i, intent := range ordered {
		if err := validateEffectsIntent(round, intent); err != nil {
			return nil, err
		}
		if i > 0 && ordered[i-1].ID == intent.ID {
			return nil, fmt.Errorf("worldtbs: duplicate status intent %d", intent.ID)
		}
		source, sourceOK := lookup(intent.Source)
		target, targetOK := lookup(intent.Target)
		if !sourceOK || !targetOK || source.ID != intent.Source || target.ID != intent.Target || source.Round != round || target.Round != round || !inStatRange(source.Penetration) || target.City && intent.Kind != EffectShield {
			return nil, fmt.Errorf("worldtbs: invalid status endpoints for %d", intent.ID)
		}
		if err := validateUnitUsing(source, decoder); err != nil {
			return nil, err
		}
		if err := validateUnitUsing(target, decoder); err != nil {
			return nil, err
		}
		if err := validateEffectsUnitUsing(source, decoder); err != nil {
			return nil, err
		}
		if err := validateEffectsUnitUsing(target, decoder); err != nil {
			return nil, err
		}
		emit := func(kind string, amount int64) {
			facts[target.ID] = append(facts[target.ID], Fact{Round: round, Unit: target.ID, Kind: kind, Source: source.ID, Amount: amount, Stage: "close", Effect: intent.ID})
		}
		emit(FactEffectAttempt, intent.Amount)
		if source.HP == 0 || target.HP == 0 {
			emit(FactEffectSuppressed, intent.Amount)
			continue
		}
		state, container, err := decoder.restoreState(target)
		if err != nil {
			return nil, err
		}
		if err := appendEffectsIntent(&state, container, round, intent, source.Penetration); err != nil {
			return nil, err
		}
		amount := intent.Amount
		if intent.Kind == EffectShield {
			if intent.Amount > MaxStat-target.Shield {
				return nil, fmt.Errorf("worldtbs: shield grant exceeds MaxStat for %d", target.ID)
			}
			recipient := combat.Combatant{Alive: true, Shield: target.Shield}
			var ok bool
			amount, ok = combat.AddShield(&recipient, intent.Amount)
			if !ok || amount != intent.Amount {
				return nil, fmt.Errorf("worldtbs: shield grant failed for %d", target.ID)
			}
			target.Shield = recipient.Shield
		} else if intent.Kind == EffectSilence {
			amount = 1
		}
		target.EffectsState, err = encodeEffectsState(state)
		if err != nil {
			return nil, err
		}
		if err := validateEffectsUnitUsing(target, decoder); err != nil {
			return nil, err
		}
		changed[target.ID] = target
		emit(FactEffectApplied, amount)
	}
	for id, u := range changed {
		units[id] = u
	}
	return facts, nil
}

// validateStatusCapacity conservatively reserves every incoming grant even if
// its source/target could die, and retains existing instances even if they will
// expire on open. It also reserves payload bytes, sequence and aggregate shield
// capacity, so state-limit errors are rejected before Store.Begin.
func validateStatusCapacity(p Plan, starts map[UnitID]Unit) error {
	return validateStatusCapacityUsing(p, starts, &effectsDecoder{})
}

func validateStatusCapacityUsing(p Plan, starts map[UnitID]Unit, decoder *effectsDecoder) error {
	if p.Round == 0 || p.Round > math.MaxInt64 || len(starts) > MaxMembers || len(p.Statuses) > MaxStatuses {
		return fmt.Errorf("worldtbs: invalid status admission round or size")
	}
	states := make(map[UnitID]effectsState, len(starts))
	containers := make(map[UnitID]*combat.BuffContainer, len(starts))
	shields := make(map[UnitID]int64, len(starts))
	for id, u := range starts {
		if id != u.ID || u.Round != p.Round-1 {
			return fmt.Errorf("worldtbs: invalid status admission snapshot %d", id)
		}
		if err := validateUnitUsing(u, decoder); err != nil {
			return err
		}
		if err := validateEffectsUnitUsing(u, decoder); err != nil {
			return err
		}
		state, container, err := decoder.restoreState(u)
		if err != nil {
			return err
		}
		states[id], containers[id], shields[id] = state, container, u.Shield
	}
	seen := make(map[uint64]struct{}, len(p.Statuses))
	// Allocation order is the sealed intent order, never caller input order.
	intents := slices.Clone(p.Statuses)
	slices.SortFunc(intents, func(a, b StatusIntent) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	for _, intent := range intents {
		if err := validateEffectsIntent(p.Round, intent); err != nil {
			return err
		}
		if _, duplicate := seen[intent.ID]; duplicate {
			return fmt.Errorf("worldtbs: duplicate status intent %d", intent.ID)
		}
		seen[intent.ID] = struct{}{}
		source, sourceOK := starts[intent.Source]
		target, targetOK := starts[intent.Target]
		if !sourceOK || !targetOK || target.City && intent.Kind != EffectShield {
			return fmt.Errorf("worldtbs: invalid status capacity endpoints")
		}
		state := states[intent.Target]
		if err := appendEffectsIntent(&state, containers[intent.Target], p.Round, intent, source.Penetration); err != nil {
			return err
		}
		if intent.Kind == EffectShield {
			if intent.Amount > MaxStat-shields[intent.Target] {
				return fmt.Errorf("worldtbs: status shield capacity exceeds MaxStat for %d", intent.Target)
			}
			shields[intent.Target] += intent.Amount
		}
		if _, err := encodeEffectsState(state); err != nil {
			return err
		}
		states[intent.Target] = state
	}
	return nil
}
