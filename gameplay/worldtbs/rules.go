package worldtbs

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// Fact kinds. Unit is always the receiving owner; Source is the actual dealer,
// even for retaliation. Amount is shield/HP actually lost, 1 for death, or
// the victorious faction for capture. Never record zero raw damage, overkill or a
// second death. The explicit combat profile also records positive raw attempts
// (including fully mitigated ones) and successful critical rolls.
const (
	FactAttempt         = "attempt"
	FactCritical        = "critical"
	FactCounterAttempt  = "counter_attempt"
	FactCounterCritical = "counter_critical"
	FactShield          = "shield"
	FactDamage          = "damage"
	FactDeath           = "death"
	FactCapture         = "capture"
	FactCounterShield   = "counter_shield"
	FactCounterDamage   = "counter_damage"
	FactCounterDeath    = "counter_death"
)

// DefaultCompute 只产生提议，不改血量、不扣盾。拦截减员后，后续线路的兵力上限自然下降。
func DefaultCompute(ctx context.Context, t Task) (Hit, error) {
	if ctx == nil {
		return Hit{}, fmt.Errorf("worldtbs: nil compute context")
	}
	if err := ctx.Err(); err != nil {
		return Hit{}, err
	}
	if !inStatRange(t.Source.HP) || !inStatRange(t.Target.HP) || !inStatRange(t.Source.Power) {
		return Hit{}, fmt.Errorf("worldtbs: invalid attack stats")
	}
	h := Hit{Key: t.Key, Source: t.Source.ID, Target: t.Target.ID}
	if t.Target.HP != 0 {
		h.Damage = min(t.Source.Power, t.Source.HP)
	}
	return h, nil
}

type phaseFrame struct {
	Unit        Unit
	CounterUsed bool // 本轮共享；跨阶段保留，不能按线路、阶段或来袭阵营重置。
}

// canonicalHits checks the whole mailbox (including misses and late overkill)
// before settling it. Reorder an owned copy only if delivery was unordered.
func canonicalHits(f phaseFrame, phase Phase, hits []Hit, primary bool) ([]Hit, error) {
	if hasEffectsAttributes(f.Unit) {
		return nil, fmt.Errorf("worldtbs: effects require whole-front v2 settlement")
	}
	if len(hits) > MaxOrders || !validPhase(phase) || f.Unit.Round == 0 {
		return nil, fmt.Errorf("worldtbs: invalid phase frame or mailbox size")
	}
	if err := ValidateUnit(f.Unit); err != nil {
		return nil, err
	}
	if len(hits) == 0 {
		return hits, nil
	}
	// 城市不能出击或反击；攻城阶段的反击收件箱必须为空。
	if (primary && (phase == Siege) != f.Unit.City) || (!primary && (f.Unit.City || phase == Siege)) {
		return nil, fmt.Errorf("worldtbs: invalid recipient for phase %d", phase)
	}
	plan := hits[0].Key.Plan
	if !validPlanID(plan) {
		return nil, fmt.Errorf("worldtbs: invalid mailbox plan ID")
	}
	compare := func(a, b Hit) int { return cmp.Compare(a.Key.Line, b.Key.Line) }
	if !slices.IsSortedFunc(hits, compare) {
		hits = slices.Clone(hits)
		slices.SortFunc(hits, compare)
	}
	var prev uint64 // 0 is not a valid line
	for _, h := range hits {
		if h.Key.Line <= prev || h.Key.Phase != phase || h.Key.Round != f.Unit.Round || h.Key.Plan != plan || h.Target != f.Unit.ID || h.Source <= 0 || h.Source == h.Target || !inStatRange(h.Damage) {
			return nil, fmt.Errorf("worldtbs: invalid hit on line %d for unit %d", h.Key.Line, f.Unit.ID)
		}
		prev = h.Key.Line
	}
	return hits, nil
}

// foldPrimary 目标的所有来袭共享同一份盾和血量，按 Line 升序逐笔结算。
// 攻城时，首笔使 HP 从正变零的线路决定占领阵营（不是到达时间或伤害最大者）。
func foldPrimary(f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32) (phaseFrame, []Fact, *Hit, error) {
	return settleHits(f, phase, hits, factions, true)
}

// foldReturns 初次伤害已结算，反击只在原攻击者的归属区落地，不再反击或占领。
func foldReturns(f phaseFrame, phase Phase, hits []Hit) (phaseFrame, []Fact, error) {
	next, fs, _, err := settleHits(f, phase, hits, nil, false)
	return next, fs, err
}

// The legacy entry points remain unchanged for old callers and the independent
// legacy arithmetic oracle. The scheduler selects the explicit profile here.
func foldPrimaryCombat(f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32, rules *combatRules) (phaseFrame, []Fact, *Hit, error) {
	if rules == nil {
		return foldPrimary(f, phase, hits, factions)
	}
	return settleCombatHits(f, phase, hits, factions, true, rules)
}

func foldReturnsCombat(f phaseFrame, phase Phase, hits []Hit, rules *combatRules) (phaseFrame, []Fact, error) {
	if rules == nil {
		return foldReturns(f, phase, hits)
	}
	next, facts, _, err := settleCombatHits(f, phase, hits, nil, false, rules)
	return next, facts, err
}

func settleHits(f phaseFrame, phase Phase, hits []Hit, factions map[UnitID]int32, primary bool) (phaseFrame, []Fact, *Hit, error) {
	hits, err := canonicalHits(f, phase, hits, primary)
	if err != nil {
		return f, nil, nil, err
	}
	next := f
	u := &next.Unit
	shieldKind, damageKind, deathKind := FactShield, FactDamage, FactDeath
	if !primary {
		shieldKind, damageKind, deathKind = FactCounterShield, FactCounterDamage, FactCounterDeath
	}
	var facts []Fact
	var first Hit // first strictly positive incoming, even when fully absorbed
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
		emit := func(kind string, amount int64) {
			facts = append(facts, Fact{Round: u.Round, Unit: u.ID, Phase: phase, Kind: kind, Source: h.Source, Line: h.Key.Line, Amount: amount})
		}
		// Only project the shared HP/shield state: proposals already contain damage.
		// No source, hooks or optional attributes means no new combat mechanics.
		// MaxStat * BasisPointScale fits int64, so default rates remain identity.
		target := combat.Combatant{Alive: true, Health: u.HP, Shield: u.Shield}
		// canonicalHits and the live-target guard above guarantee ok=true.
		outcome, _ := combat.ResolveDamage(nil, &target, combat.DamageInput{Amount: h.Damage, Type: combat.DamageTypeTrue}, nil)
		u.HP, u.Shield = target.Health, target.Shield
		if outcome.Absorbed != 0 {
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
