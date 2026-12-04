package worldtbs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// V2-only receipt vocabulary. Stage distinguishes these events from round-open
// DOT and round-close state events. Attempt records raw input (including zero),
// shield/damage/heal record actual pool changes, and suppressed records the raw
// amount discarded because the recipient is dead. No suppressed event changes
// a pool. Primary/counter keep the existing attempt/critical/pool/death names.
//
// Feedback Cause is "primary" or "counter", and Line is the originating root
// line. Reflection Source is the original victim, even when that victim died.
// Vamp Source and Unit both identify the beneficiary; Cause + Line identify the
// strike whose actual HP loss funded it. Chain Source remains the root attacker.
const (
	FactHitSuppressed     = "hit_suppressed"
	FactChainAttempt      = "chain_attempt"
	FactChainSuppressed   = "chain_suppressed"
	FactChainShield       = "chain_shield"
	FactChainDamage       = "chain_damage"
	FactChainDeath        = "chain_death"
	FactReflectAttempt    = "reflect_attempt"
	FactReflectSuppressed = "reflect_suppressed"
	FactReflectShield     = "reflect_shield"
	FactReflectDamage     = "reflect_damage"
	FactReflectDeath      = "reflect_death"
	FactVampAttempt       = "vamp_attempt"
	FactVampHeal          = "vamp_heal"
	FactVampSuppressed    = "vamp_suppressed"
)

type effectsFeedback struct {
	hit    Hit
	cause  string
	amount int64
}

type effectsChainWave struct {
	hit   Hit // root source/key; current hop's target/raw
	chain Chain
	hop   int
}

type effectsResolver struct {
	ctx         context.Context
	plan        Plan
	units       map[UnitID]Unit
	facts       map[UnitID][]Fact
	counterUsed map[UnitID]bool
	decoder     *effectsDecoder // private to this one resolve, never shared with its proof replay
}

// resolveEffects settles exactly one detached front. It never reads a live
// world or store, and neither starts, p, nor the callback's value snapshots are
// writable aliases of its state. The caller owns proposal retries.
//
// Proposals are made and returned in normalized Plan.Orders order, NOT damage
// order. Within each phase all proposals observe the same phase-start snapshot.
// Damage order is target ID, then Line. Chains run breadth-first in that same
// order in each wave; only after every wave do surviving root recipients issue
// at most one counter for the round. All issued counters survive their source's
// subsequent death. Feedback queues retain primary settlement order followed
// by counter settlement order: every reflection precedes every heal. Close
// statuses and handoff run after all three phases.
func resolveEffects(ctx context.Context, p Plan, starts map[UnitID]Unit, propose Compute) ([]Outcome, []Hit, error) {
	// Each independent proof/recovery invocation validates its own input afresh.
	// This decoder never crosses that trust boundary or becomes store state.
	return resolveEffectsUsing(ctx, p, starts, propose, &effectsDecoder{})
}

func resolveEffectsUsing(ctx context.Context, p Plan, starts map[UnitID]Unit, propose Compute, decoder *effectsDecoder) ([]Outcome, []Hit, error) {
	if ctx == nil {
		return nil, nil, fmt.Errorf("worldtbs: nil effects context")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if p.CombatProfile != SkillCombatV2 {
		return nil, nil, fmt.Errorf("worldtbs: effects settlement requires %s", SkillCombatV2)
	}
	var err error
	p, err = NormalizePlan(p)
	if err != nil {
		return nil, nil, err
	}
	if err := validateRosterUsing(p, starts, decoder); err != nil {
		return nil, nil, err
	}
	if propose == nil && len(p.Orders) != 0 {
		return nil, nil, fmt.Errorf("worldtbs: nil effects proposal function")
	}
	initial := make([]Unit, 0, len(p.Members))
	for _, m := range p.Members {
		initial = append(initial, starts[m.ID])
	}
	opened, openFacts, err := roundOpenEffectsUsing(p.Round, initial, decoder)
	if err != nil {
		return nil, nil, err
	}
	r := effectsResolver{
		ctx: ctx, plan: p, units: make(map[UnitID]Unit, len(opened)),
		facts: make(map[UnitID][]Fact, len(opened)), counterUsed: make(map[UnitID]bool), decoder: decoder,
	}
	for _, u := range opened {
		r.units[u.ID] = u
		r.facts[u.ID] = slices.Clone(openFacts[u.ID])
	}
	chains := make(map[uint64]Chain, len(p.Chains))
	for _, c := range p.Chains {
		chains[c.Line] = c
	}
	var tape []Hit
	pos := 0
	for phase := Intercept; phase <= Siege; phase++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		frozen := maps.Clone(r.units)
		rules, err := newCombatRulesUsing(p, frozen, decoder)
		if err != nil {
			return nil, nil, err
		}
		var roots []Hit
		for pos < len(p.Orders) && p.Orders[pos].Phase == phase {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			o := p.Orders[pos]
			pos++
			task := Task{Key: TaskKey{Plan: p.ID, Round: p.Round, Phase: phase, Line: o.Line}, Source: frozen[o.Source], Target: frozen[o.Target]}
			h := Hit{Key: task.Key, Source: o.Source, Target: o.Target}
			if task.Source.HP > 0 && task.Target.HP > 0 {
				h, err = propose(ctx, task)
				if err != nil {
					return nil, nil, err
				}
			}
			if h.Key != task.Key || h.Source != o.Source || h.Target != o.Target || !inStatRange(h.Damage) {
				return nil, nil, fmt.Errorf("worldtbs: invalid effects proposal on line %d", o.Line)
			}
			tape = append(tape, h)
			roots = append(roots, h)
		}
		if err := r.phase(rules, frozen, roots, chains); err != nil {
			return nil, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	closeFacts, err := applyEndStatusesUsing(p.Round, r.units, p.Statuses, decoder)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Outcome, 0, len(p.Members))
	for _, m := range p.Members {
		u := r.units[m.ID]
		if m.MoveTo != 0 && m.MoveTo != m.Zone {
			u.Zone = m.MoveTo
			u.Epoch++ // overflow and city handoff rejected by roster validation
		}
		if err := validateUnitUsing(u, decoder); err != nil {
			return nil, nil, err
		}
		if u.HP > u.MaxHP || u.Round != p.Round {
			return nil, nil, fmt.Errorf("worldtbs: invalid settled effects unit %d", u.ID)
		}
		facts := append(r.facts[u.ID], closeFacts[u.ID]...)
		out = append(out, Outcome{Unit: u, Facts: facts})
	}
	return out, tape, nil
}

func effectsHitLess(a, b Hit) int {
	return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Key.Line, b.Key.Line))
}

func (r *effectsResolver) emit(h Hit, stage, cause, kind string, hop uint16, amount int64) {
	r.facts[h.Target] = append(r.facts[h.Target], Fact{
		Round: r.plan.Round, Unit: h.Target, Phase: h.Key.Phase, Kind: kind,
		Source: h.Source, Line: h.Key.Line, Amount: amount, Stage: stage, Hop: hop, Cause: cause,
	})
}

func (r *effectsResolver) phase(rules *combatRules, frozen map[UnitID]Unit, roots []Hit, chains map[uint64]Chain) error {
	slices.SortFunc(roots, effectsHitLess)
	first := make(map[UnitID]Hit)
	var wave []effectsChainWave
	var reflects, heals []effectsFeedback
	feedback := func(h Hit, cause string, loss int64) error {
		if loss == 0 {
			return nil
		}
		if bp := frozen[h.Target].ReflectBP; bp > 0 {
			n := combat.ScaleBasisPoints(loss, bp)
			if !inStatRange(n) {
				return fmt.Errorf("worldtbs: reflection outside raw damage bound on line %d", h.Key.Line)
			}
			reflects = append(reflects, effectsFeedback{hit: Hit{Key: h.Key, Source: h.Target, Target: h.Source, Damage: n}, cause: cause, amount: n})
		}
		if bp := frozen[h.Source].VampBP; bp > 0 {
			n := combat.ScaleBasisPoints(loss, bp)
			if !inStatRange(n) {
				return fmt.Errorf("worldtbs: vamp outside raw healing bound on line %d", h.Key.Line)
			}
			heals = append(heals, effectsFeedback{hit: Hit{Key: h.Key, Source: h.Source, Target: h.Source}, cause: cause, amount: n})
		}
		return nil
	}
	for _, h := range roots {
		live := r.units[h.Target].HP > 0
		damage, err := r.damage(rules, frozen, h, "primary", "", 0)
		if err != nil {
			return err
		}
		if err := feedback(h, "primary", damage.HealthDamage); err != nil {
			return err
		}
		if !live || h.Damage == 0 {
			continue
		}
		if _, ok := first[h.Target]; !ok {
			first[h.Target] = h
		}
		if c, ok := chains[h.Key.Line]; ok && len(c.Targets) > 0 {
			next := h
			next.Target, next.Damage = c.Targets[0], combat.ScaleBasisPoints(h.Damage, c.RateBP)
			wave = append(wave, effectsChainWave{hit: next, chain: c, hop: 1})
		}
	}
	for len(wave) > 0 {
		slices.SortFunc(wave, func(a, b effectsChainWave) int { return effectsHitLess(a.hit, b.hit) })
		var nextWave []effectsChainWave
		for _, w := range wave {
			live := r.units[w.hit.Target].HP > 0
			if _, err := r.damage(rules, frozen, w.hit, "chain", "", uint16(w.hop)); err != nil {
				return err
			}
			// A dead link ends this chain, including when an earlier hit in this
			// wave killed it. A link killed by its own hop still forwards raw.
			if live && w.hop < len(w.chain.Targets) {
				w.hit.Target = w.chain.Targets[w.hop]
				w.hit.Damage = combat.ScaleBasisPoints(w.hit.Damage, w.chain.RateBP)
				w.hop++
				nextWave = append(nextWave, w)
			}
		}
		wave = nextWave
	}
	var counters []Hit
	for _, m := range r.plan.Members {
		u := r.units[m.ID]
		h, ok := first[m.ID]
		if !ok || u.City || u.HP == 0 || r.counterUsed[m.ID] || frozen[m.ID].Counter == 0 {
			continue
		}
		r.counterUsed[m.ID] = true
		counters = append(counters, Hit{Key: h.Key, Source: m.ID, Target: h.Source, Damage: frozen[m.ID].Counter})
	}
	slices.SortFunc(counters, effectsHitLess)
	for _, h := range counters {
		damage, err := r.damage(rules, frozen, h, "counter", "", 0)
		if err != nil {
			return err
		}
		if err := feedback(h, "counter", damage.HealthDamage); err != nil {
			return err
		}
	}
	for _, f := range reflects {
		if _, err := r.damage(rules, frozen, f.hit, "reflect", f.cause, 0); err != nil {
			return err
		}
	}
	for _, f := range heals {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		r.emit(f.hit, "vamp", f.cause, FactVampAttempt, 0, f.amount)
		u := r.units[f.hit.Target]
		if u.HP == 0 {
			r.emit(f.hit, "vamp", f.cause, FactVampSuppressed, 0, f.amount)
			continue
		}
		target := combat.Combatant{Alive: true, Health: u.HP, MaxHealth: u.MaxHP}
		heal, ok := combat.ResolveHeal(&target, f.amount)
		if !ok {
			return fmt.Errorf("worldtbs: invalid vamp recipient on line %d", f.hit.Key.Line)
		}
		u.HP = target.Health
		r.units[u.ID] = u
		// Keep effective zero: it distinguishes a live full-health recipient
		// from a dead beneficiary whose promised heal was suppressed.
		r.emit(f.hit, "vamp", f.cause, FactVampHeal, 0, heal.Effective)
	}
	return nil
}

// damage projects just the current recipient pools into the shared damage
// pipeline. Critical-capable strikes use combatRules; chains use frozen source
// penetration/channel without critical, and reflection is unmodified true damage.
// No pipeline call is allowed to run immediate vamp or any proc hooks.
func (r *effectsResolver) damage(rules *combatRules, frozen map[UnitID]Unit, h Hit, stage, cause string, hop uint16) (combat.DamageOutcome, error) {
	if err := r.ctx.Err(); err != nil {
		return combat.DamageOutcome{}, err
	}
	if err := rules.validateHit(h); err != nil {
		return combat.DamageOutcome{}, err
	}
	attempt, shield, damage, death, suppressed := FactAttempt, FactShield, FactDamage, FactDeath, FactHitSuppressed
	switch stage {
	case "counter":
		attempt, shield, damage, death = FactCounterAttempt, FactCounterShield, FactCounterDamage, FactCounterDeath
	case "chain":
		attempt, shield, damage, death, suppressed = FactChainAttempt, FactChainShield, FactChainDamage, FactChainDeath, FactChainSuppressed
	case "reflect":
		attempt, shield, damage, death, suppressed = FactReflectAttempt, FactReflectShield, FactReflectDamage, FactReflectDeath, FactReflectSuppressed
	}
	r.emit(h, stage, cause, attempt, hop, h.Damage)
	u := r.units[h.Target]
	if u.HP == 0 {
		r.emit(h, stage, cause, suppressed, hop, h.Damage)
		return combat.DamageOutcome{}, nil
	}
	if h.Damage == 0 {
		return combat.DamageOutcome{}, nil
	}
	var outcome combat.DamageOutcome
	var err error
	if stage == "primary" || stage == "counter" {
		u, outcome, err = rules.resolve(u, h, stage == "primary")
		if err != nil {
			return combat.DamageOutcome{}, err
		}
	} else {
		source := combat.Combatant{}
		channel := combat.DamageTypeTrue
		if stage == "chain" {
			source.Penetration, channel = frozen[h.Source].Penetration, frozen[h.Source].DamageType
		}
		target := combat.Combatant{Alive: true, Health: u.HP, Shield: u.Shield, Armor: u.Armor, MagicResistance: u.MagicResistance}
		var ok bool
		outcome, ok = combat.ResolveDamage(&source, &target, combat.DamageInput{Amount: h.Damage, Type: channel}, nil)
		if !ok {
			return combat.DamageOutcome{}, fmt.Errorf("worldtbs: invalid %s recipient on line %d", stage, h.Key.Line)
		}
		u.HP, u.Shield = target.Health, target.Shield
	}
	if outcome.Absorbed > 0 {
		u, err = consumeEffectShieldUsing(u, outcome.Absorbed, r.decoder)
		if err != nil {
			return combat.DamageOutcome{}, err
		}
	}
	if outcome.Critical {
		kind := FactCritical
		if stage == "counter" {
			kind = FactCounterCritical
		}
		r.emit(h, stage, cause, kind, hop, 1)
	}
	if outcome.Absorbed > 0 {
		r.emit(h, stage, cause, shield, hop, outcome.Absorbed)
	}
	if outcome.HealthDamage > 0 {
		r.emit(h, stage, cause, damage, hop, outcome.HealthDamage)
	}
	if outcome.Killed {
		r.emit(h, stage, cause, death, hop, 1)
		if stage == "primary" && u.City {
			winner := frozen[h.Source].Faction
			if winner <= 0 || winner == u.Faction {
				return combat.DamageOutcome{}, fmt.Errorf("worldtbs: no effects conqueror on line %d", h.Key.Line)
			}
			u.Faction = winner
			r.emit(h, stage, cause, FactCapture, hop, int64(winner))
		}
	}
	r.units[u.ID] = u
	return outcome, nil
}
