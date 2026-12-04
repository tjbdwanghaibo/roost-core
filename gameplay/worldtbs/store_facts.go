package worldtbs

import "errors"

var errBadReceipt = errors.New("worldtbs: outcome/facts do not match the sealed route, causal lines or local transition")

// Intern validated names: retaining a caller's substring could pin arbitrarily
// many bytes for a four-byte kind despite the history cap.
func canonicalFactKind(kind string) string {
	switch kind {
	case FactAttempt:
		return FactAttempt
	case FactCritical:
		return FactCritical
	case FactCounterAttempt:
		return FactCounterAttempt
	case FactCounterCritical:
		return FactCounterCritical
	case FactShield:
		return FactShield
	case FactDamage:
		return FactDamage
	case FactDeath:
		return FactDeath
	case FactCapture:
		return FactCapture
	case FactCounterShield:
		return FactCounterShield
	case FactCounterDamage:
		return FactCounterDamage
	case FactCounterDeath:
		return FactCounterDeath
	}
	return ""
}

// Replay only this recipient's ordered facts against its own frozen snapshot. The
// scheduler is the trusted producer of hit proposals/eligibility; this ledger is
// not a network authentication endpoint and does not rerun other units' battles.
func (r *sealedPlan) checkOutcome(seat *storeSeat, out Outcome) error {
	if hasEffectsAttributes(out.Unit) {
		return errBadReceipt
	}
	for _, f := range out.Facts {
		if f.Stage != "" || f.Effect != 0 || f.Hop != 0 || f.Cause != "" {
			return errBadReceipt
		}
	}
	m := seat.member
	u := r.starts[m.ID]
	u.Round = r.plan.Round
	if m.MoveTo != 0 && m.MoveTo != m.Zone {
		u.Zone = m.MoveTo
		u.Epoch++
	}
	var prevStage int
	var prevLine uint64
	for i := 0; i < len(out.Facts); {
		f := out.Facts[i]
		o, ok := r.lines[f.Line]
		if !ok || f.Phase != o.Phase || u.HP == 0 {
			return errBadReceipt
		}
		counter := o.Source == u.ID
		src := o.Source
		stage := int(o.Phase) * 2
		shield, damage, death := FactShield, FactDamage, FactDeath
		if counter {
			src = o.Target
			stage++
			shield, damage, death = FactCounterShield, FactCounterDamage, FactCounterDeath
			if r.starts[src].City {
				return errBadReceipt
			}
		} else if o.Target != u.ID {
			return errBadReceipt
		}
		if stage < prevStage || (stage == prevStage && f.Line <= prevLine) {
			return errBadReceipt
		}
		prevStage, prevLine = stage, f.Line
		end := i
		var total int64
		limit := MaxStat
		if r.combat != nil {
			// Raw damage remains bounded by MaxStat, but a critical can consume
			// both a full shield and full health. Each pool remains bounded.
			limit = 2 * MaxStat
		}
		for end < len(out.Facts) && out.Facts[end].Line == f.Line {
			v := out.Facts[end]
			if v.Unit != u.ID || v.Source != src || v.Phase != o.Phase || v.Round != u.Round || v.Amount <= 0 {
				return errBadReceipt
			}
			if v.Kind == shield || v.Kind == damage {
				if v.Amount > limit-total {
					return errBadReceipt
				}
				total += v.Amount
			}
			end++
		}
		if r.combat != nil {
			next, err := r.checkCombatFacts(u, o, src, counter, out.Facts[i:end])
			if err != nil {
				return err
			}
			u, i = next, end
			continue
		}
		if total == 0 || (counter && total != min(r.starts[src].Counter, u.Shield+u.HP)) {
			return errBadReceipt
		}
		consume := func(kind string, n int64) bool {
			if i >= end || out.Facts[i].Kind != kind || out.Facts[i].Amount != n {
				return false
			}
			i++
			return true
		}
		absorbed := min(u.Shield, total)
		if absorbed > 0 {
			if !consume(shield, absorbed) {
				return errBadReceipt
			}
			u.Shield -= absorbed
		}
		lost := total - absorbed
		if lost > u.HP {
			return errBadReceipt
		}
		if lost > 0 {
			if !consume(damage, lost) {
				return errBadReceipt
			}
			u.HP -= lost
		}
		if u.HP == 0 {
			if !consume(death, 1) {
				return errBadReceipt
			}
			if u.City {
				u.Faction = r.starts[src].Faction
				if !consume(FactCapture, int64(u.Faction)) {
					return errBadReceipt
				}
			}
		}
		if i != end {
			return errBadReceipt
		}
	}
	if u != out.Unit {
		return errBadReceipt
	}
	return nil
}

// The first fact supplies the trusted scheduler's positive raw proposal. Audit
// the present hit, not whether another unit was entitled to issue it. Primary
// proposals may come from custom Compute; counter raw damage is always Counter.
// Reusing the pure profile resolver keeps combat and recovered WAL arithmetic
// identical without consulting live units or another seat's publication order.
func (r *sealedPlan) checkCombatFacts(u Unit, o Order, src UnitID, counter bool, facts []Fact) (Unit, error) {
	attempt, critical := FactAttempt, FactCritical
	shield, damage, death := FactShield, FactDamage, FactDeath
	if counter {
		attempt, critical = FactCounterAttempt, FactCounterCritical
		shield, damage, death = FactCounterShield, FactCounterDamage, FactCounterDeath
	}
	if len(facts) == 0 || facts[0].Kind != attempt || facts[0].Amount <= 0 || !inStatRange(facts[0].Amount) {
		return u, errBadReceipt
	}
	raw := facts[0].Amount
	if counter && raw != r.starts[src].Counter {
		return u, errBadReceipt
	}
	h := Hit{
		Key:    TaskKey{Plan: r.plan.ID, Round: r.plan.Round, Phase: o.Phase, Line: o.Line},
		Source: src, Target: u.ID, Damage: raw,
	}
	next, outcome, err := r.combat.resolve(u, h, !counter)
	if err != nil {
		return u, errBadReceipt
	}
	i := 1
	consume := func(kind string, amount int64) bool {
		if i >= len(facts) || facts[i].Kind != kind || facts[i].Amount != amount {
			return false
		}
		i++
		return true
	}
	if outcome.Critical && !consume(critical, 1) {
		return u, errBadReceipt
	}
	if outcome.Absorbed > 0 && !consume(shield, outcome.Absorbed) {
		return u, errBadReceipt
	}
	if outcome.HealthDamage > 0 && !consume(damage, outcome.HealthDamage) {
		return u, errBadReceipt
	}
	if outcome.Killed {
		if !consume(death, 1) {
			return u, errBadReceipt
		}
		if next.City {
			winner := r.starts[src].Faction
			if counter || winner <= 0 || winner == next.Faction || !consume(FactCapture, int64(winner)) {
				return u, errBadReceipt
			}
			next.Faction = winner
		}
	}
	if i != len(facts) {
		return u, errBadReceipt
	}
	return next, nil
}
