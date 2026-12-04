package worldtbs

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// combatRules owns immutable, value-only starting snapshots. Source HP is never
// read here: Compute already applied the phase-start troop-strength limit, while
// retaliation uses Counter without an HP cap. No rule can mutate source state.
// This is also sufficient for the ledger's local, arrival-order-independent audit.
type combatRules struct {
	starts map[UnitID]Unit
	key    [sha256.Size]byte
	planID string
	round  uint64
}

func newCombatRules(p Plan, starts map[UnitID]Unit) (*combatRules, error) {
	return newCombatRulesUsing(p, starts, nil)
}

func newCombatRulesUsing(p Plan, starts map[UnitID]Unit, decoder *effectsDecoder) (*combatRules, error) {
	if p.CombatProfile != SkillCombatV2 && hasEffectsPlan(p) {
		return nil, fmt.Errorf("worldtbs: effects manifest requires v2")
	}
	if err := ValidateCombatProfile(p.CombatProfile, p.CombatSeed); err != nil {
		return nil, err
	}
	var seed []byte
	if p.CombatSeed != "" {
		var err error
		seed, err = hex.DecodeString(p.CombatSeed)
		if err != nil {
			return nil, fmt.Errorf("worldtbs: invalid combat seed: %w", err)
		}
	}
	for id, u := range starts {
		if id != u.ID {
			return nil, fmt.Errorf("worldtbs: mismatched combat snapshot for %d", id)
		}
		if err := validateUnitUsing(u, decoder); err != nil {
			return nil, err
		}
		if p.CombatProfile != SkillCombatV2 && hasEffectsAttributes(u) {
			return nil, fmt.Errorf("worldtbs: effects attributes require v2 for %d", id)
		}
		if p.CombatProfile == "" && hasCombatAttributes(u) {
			return nil, fmt.Errorf("worldtbs: combat attributes require an explicit combat profile for %d", id)
		}
		if u.CriticalChanceBP > 0 && len(seed) == 0 {
			return nil, fmt.Errorf("worldtbs: critical chance requires a combat seed for %d", id)
		}
	}
	if p.CombatProfile == "" {
		return nil, nil
	}
	// Profile + NUL + RuleID + NUL + PlanID is unambiguous: validated IDs
	// cannot contain NUL. Never derive a stream from worker order, retries,
	// live world state, or a mutable RNG; different rules get separate domains.
	mac := hmac.New(sha256.New, seed)
	_, _ = mac.Write([]byte(p.CombatProfile + "\x00"))
	_, _ = mac.Write([]byte(p.RuleID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(p.ID))
	r := &combatRules{starts: maps.Clone(starts), planID: strings.Clone(p.ID), round: p.Round}
	copy(r.key[:], mac.Sum(nil))
	return r, nil
}

func (r *combatRules) validateHit(h Hit) error {
	_, source := r.starts[h.Source]
	_, target := r.starts[h.Target]
	if h.Key.Plan != r.planID || h.Key.Round != r.round || !validPhase(h.Key.Phase) || h.Key.Line == 0 || !source || !target || h.Source == h.Target || !inStatRange(h.Damage) {
		return fmt.Errorf("worldtbs: hit does not match frozen combat inputs on line %d", h.Key.Line)
	}
	return nil
}

func (r *combatRules) resolve(u Unit, h Hit, primary bool) (Unit, combat.DamageOutcome, error) {
	if err := r.validateHit(h); err != nil {
		return u, combat.DamageOutcome{}, err
	}
	if u.ID != h.Target || u.Round != r.round || u.HP <= 0 {
		return u, combat.DamageOutcome{}, fmt.Errorf("worldtbs: invalid live combat recipient on line %d", h.Key.Line)
	}
	from := r.starts[h.Source]
	purpose := "worldtbs.primary.critical.v1"
	if !primary {
		purpose = "worldtbs.counter.critical.v1"
	}
	critical := combat.ChanceRoll(r.key[:], purpose, from.CriticalChanceBP,
		h.Key.Round, uint64(h.Key.Phase), h.Key.Line, uint64(h.Source), uint64(h.Target))
	// Deliberately exclude all hooks, healing, vamp, avoidance and mutable
	// attribute containers. Even a counter source killed later in this phase
	// retains its already-issued proposal; live Lookup must not affect this.
	source := combat.Combatant{
		Penetration: from.Penetration, CriticalMultiplierBP: from.CriticalMultiplierBP,
		ForceCritical: critical,
	}
	target := combat.Combatant{
		Alive: true, Health: u.HP, Shield: u.Shield,
		Armor: u.Armor, MagicResistance: u.MagicResistance,
	}
	outcome, ok := combat.ResolveDamage(&source, &target, combat.DamageInput{
		Amount: h.Damage, Type: from.DamageType, CanCritical: true,
	}, nil)
	if !ok {
		return u, combat.DamageOutcome{}, fmt.Errorf("worldtbs: invalid combat recipient on line %d", h.Key.Line)
	}
	u.HP, u.Shield = target.Health, target.Shield
	return u, outcome, nil
}

func settleCombatHits(f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32, primary bool, rules *combatRules) (phaseFrame, []Fact, *Hit, error) {
	hits, err := canonicalHits(f, phase, hits, primary)
	if err != nil {
		return f, nil, nil, err
	}
	// Validate even zero attempts and late overkill before changing local state.
	for _, h := range hits {
		if err := rules.validateHit(h); err != nil {
			return f, nil, nil, err
		}
	}
	next := f
	u := &next.Unit
	attemptKind, criticalKind := FactAttempt, FactCritical
	shieldKind, damageKind, deathKind := FactShield, FactDamage, FactDeath
	if !primary {
		attemptKind, criticalKind = FactCounterAttempt, FactCounterCritical
		shieldKind, damageKind, deathKind = FactCounterShield, FactCounterDamage, FactCounterDeath
	}
	var facts []Fact
	var first Hit // positive raw damage selects retaliation, even if mitigation floors it to zero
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
		settled, outcome, err := rules.resolve(*u, h, primary)
		if err != nil {
			return f, nil, nil, err
		}
		*u = settled
		emit := func(kind string, amount int64) {
			facts = append(facts, Fact{Round: u.Round, Unit: u.ID, Phase: phase, Kind: kind, Source: h.Source, Line: h.Key.Line, Amount: amount})
		}
		emit(attemptKind, h.Damage)
		if outcome.Critical {
			emit(criticalKind, 1)
		}
		if outcome.Absorbed > 0 {
			emit(shieldKind, outcome.Absorbed)
		}
		if outcome.HealthDamage == 0 {
			continue
		}
		emit(damageKind, outcome.HealthDamage)
		if u.HP == 0 {
			emit(deathKind, 1)
			if primary && u.City {
				winner := factions[h.Source]
				if winner <= 0 || winner == u.Faction {
					return f, nil, nil, fmt.Errorf("worldtbs: no eligible conqueror for line %d", h.Key.Line)
				}
				u.Faction = winner
				emit(FactCapture, int64(winner))
			}
		}
	}
	if primary && !u.City && u.HP > 0 && !next.CounterUsed && u.Counter > 0 && first.Key.Line != 0 {
		next.CounterUsed = true
		return next, facts, &Hit{Key: first.Key, Source: u.ID, Target: first.Source, Damage: u.Counter}, nil
	}
	return next, facts, nil, nil
}
