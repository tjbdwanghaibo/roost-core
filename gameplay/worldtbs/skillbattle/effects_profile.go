package skillbattle

import (
	"cmp"
	"fmt"
	"slices"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

func cloneChains(chains []w.Chain) []w.Chain {
	chains = slices.Clone(chains)
	for i := range chains {
		chains[i].Targets = slices.Clone(chains[i].Targets)
	}
	return chains
}

func clonePlan(p w.Plan) w.Plan {
	p.Members, p.Orders = slices.Clone(p.Members), slices.Clone(p.Orders)
	p.Statuses, p.Chains, p.Withdrawn = slices.Clone(p.Statuses), cloneChains(p.Chains), slices.Clone(p.Withdrawn)
	return p
}

func sameChains(a, b []w.Chain) bool {
	return slices.EqualFunc(a, b, func(a, b w.Chain) bool {
		return a.Line == b.Line && a.RateBP == b.RateBP && slices.Equal(a.Targets, b.Targets)
	})
}

func samePlan(a, b w.Plan) bool {
	return a.ID == b.ID && a.RuleID == b.RuleID && a.Round == b.Round && a.CombatProfile == b.CombatProfile && a.CombatSeed == b.CombatSeed &&
		slices.Equal(a.Members, b.Members) && slices.Equal(a.Orders, b.Orders) && slices.Equal(a.Statuses, b.Statuses) &&
		sameChains(a.Chains, b.Chains) && slices.Equal(a.Withdrawn, b.Withdrawn)
}

func cloneCastEffects(effects []CastEffects) []CastEffects {
	effects = slices.Clone(effects)
	for i := range effects {
		effects[i].Statuses = slices.Clone(effects[i].Statuses)
		if effects[i].Chain != nil {
			chain := *effects[i].Chain
			chain.Targets = slices.Clone(chain.Targets)
			effects[i].Chain = &chain
		}
	}
	return effects
}

func sameCastEffects(a, b []CastEffects) bool {
	return slices.EqualFunc(a, b, func(a, b CastEffects) bool {
		if a.Line != b.Line || !slices.Equal(a.Statuses, b.Statuses) || (a.Chain == nil) != (b.Chain == nil) {
			return false
		}
		return a.Chain == nil || sameChains([]w.Chain{*a.Chain}, []w.Chain{*b.Chain})
	})
}

// normalizeCastEffects checks the binding relationship, never rewrites Source or
// targets. Core admission checks the full combat semantics in a detached probe.
func normalizeCastEffects(effects []CastEffects, bindings []skillcast.Binding) ([]CastEffects, error) {
	if len(effects) > len(bindings) {
		return nil, fmt.Errorf("skillbattle: too many cast payloads")
	}
	byLine := make(map[uint64]skillcast.Binding, len(bindings))
	for _, b := range bindings {
		if _, exists := byLine[b.Line]; exists {
			return nil, fmt.Errorf("skillbattle: duplicate cast line")
		}
		byLine[b.Line] = b
	}
	out := cloneCastEffects(effects)
	slices.SortFunc(out, func(a, b CastEffects) int { return cmp.Compare(a.Line, b.Line) })
	var previous uint64
	statusCount := 0
	for i := range out {
		e := &out[i]
		b, exists := byLine[e.Line]
		statusCount += len(e.Statuses)
		if !exists || e.Line == 0 || e.Line == previous || statusCount > w.MaxStatuses || (len(e.Statuses) == 0 && e.Chain == nil) {
			return nil, fmt.Errorf("skillbattle: invalid cast payload line %d", e.Line)
		}
		previous = e.Line
		slices.SortFunc(e.Statuses, func(a, b w.StatusIntent) int { return cmp.Compare(a.ID, b.ID) })
		for _, s := range e.Statuses {
			if s.Source != b.Source {
				return nil, fmt.Errorf("skillbattle: effect %d source differs from paid cast", s.ID)
			}
		}
		if e.Chain != nil && e.Chain.Line != b.Line {
			return nil, fmt.Errorf("skillbattle: chain line differs from paid cast")
		}
	}
	return out, nil
}

func payloadMap(effects []CastEffects) map[uint64]CastEffects {
	out := make(map[uint64]CastEffects, len(effects))
	for _, e := range effects {
		out[e.Line] = e
	}
	return out
}

func appendPayload(p *w.Plan, e CastEffects) {
	p.Statuses = append(p.Statuses, e.Statuses...)
	if e.Chain != nil {
		p.Chains = append(p.Chains, *e.Chain)
	}
}

func effectsPreview(round uint64, units map[w.UnitID]w.Unit) (map[w.UnitID]w.Unit, error) {
	values := make([]w.Unit, 0, len(units))
	for _, u := range units {
		values = append(values, u)
	}
	opened, _, err := w.RoundOpenEffects(round, values)
	if err != nil {
		return nil, err
	}
	out := make(map[w.UnitID]w.Unit, len(opened))
	for _, u := range opened {
		out[u.ID] = u
	}
	return out, nil
}

// The cause is reproducible from the original sealed starts plus the manifest.
// A status target's death is NOT a cancellation cause (core emits suppression),
// nor is an extra chain target's death (core ends the frozen chain there).
func effectsCutoff(b skillcast.Binding, e CastEffects, opened map[w.UnitID]w.Unit, withdrawn map[w.UnitID]bool) (string, error) {
	if withdrawn[b.Source] || withdrawn[b.Target] {
		return "withdrawn_endpoint", nil
	}
	if opened[b.Source].ID == 0 || opened[b.Target].ID == 0 || opened[b.Source].HP == 0 || opened[b.Target].HP == 0 {
		return "dead_endpoint", nil
	}
	silenced, err := w.EffectsSilenced(opened[b.Source])
	if err != nil {
		return "", err
	}
	if silenced {
		return "source_silenced", nil
	}
	for _, status := range e.Statuses {
		if withdrawn[status.Target] {
			return "withdrawn_payload_target", nil
		}
	}
	if e.Chain != nil {
		for _, id := range e.Chain.Targets {
			if withdrawn[id] {
				return "withdrawn_payload_target", nil
			}
		}
	}
	return "", nil
}

func withdrawnSet(p w.Plan) map[w.UnitID]bool {
	out := make(map[w.UnitID]bool, len(p.Withdrawn))
	for _, id := range p.Withdrawn {
		out[id] = true
	}
	return out
}

// Admission includes all new frozen payloads before any Start. They are only
// previewed here, NOT installed in this round's Plan; release installs them next
// round. This conservative union also catches host/frozen ID and line conflicts.
func effectsAdmissionPlan(result Result) (w.Plan, error) {
	probe := clonePlan(result.Plan)
	for _, e := range result.StartedEffects {
		appendPayload(&probe, e)
	}
	return w.NormalizePlan(probe)
}

func validateResultEffects(result Result) error {
	if result.Plan.CombatProfile != w.SkillCombatV2 {
		if len(result.StartedEffects)+len(result.ReleasedEffects)+len(result.CancelledEffects) != 0 {
			return fmt.Errorf("skillbattle: payloads require v2")
		}
		return nil
	}
	for _, pair := range []struct {
		effects  []CastEffects
		bindings []skillcast.Binding
	}{
		{result.StartedEffects, result.Started}, {result.ReleasedEffects, result.Released}, {result.CancelledEffects, result.Cancelled},
	} {
		normal, err := normalizeCastEffects(pair.effects, pair.bindings)
		if err != nil {
			return err
		}
		if !sameCastEffects(normal, pair.effects) {
			return fmt.Errorf("skillbattle: noncanonical frozen payload")
		}
		if len(pair.effects) != 0 {
			// Check cancelled payload syntax too, without falsely re-admitting
			// withdrawn endpoints or applying cancelled effects to this round.
			probe := clonePlan(result.Plan)
			probe.Orders, probe.Statuses, probe.Chains, probe.Withdrawn = nil, nil, nil, nil
			for _, b := range pair.bindings {
				probe.Orders = append(probe.Orders, w.Order{Line: b.Line, Slot: b.Slot, Phase: w.Intercept, Source: b.Source, Target: b.Target})
			}
			for _, e := range pair.effects {
				appendPayload(&probe, e)
			}
			if _, err := w.NormalizePlan(probe); err != nil {
				return err
			}
		}
	}
	statuses := make(map[uint64]w.StatusIntent, len(result.Plan.Statuses))
	for _, s := range result.Plan.Statuses {
		statuses[s.ID] = s
	}
	chains := make(map[uint64]w.Chain, len(result.Plan.Chains))
	for _, chain := range result.Plan.Chains {
		chains[chain.Line] = chain
	}
	for _, e := range result.ReleasedEffects {
		for _, s := range e.Statuses {
			if statuses[s.ID] != s {
				return fmt.Errorf("skillbattle: released status differs from frozen payload")
			}
		}
		if e.Chain != nil {
			if !sameChains([]w.Chain{chains[e.Line]}, []w.Chain{*e.Chain}) {
				return fmt.Errorf("skillbattle: released chain differs from frozen payload")
			}
		}
	}
	// A cancelled payload must never leak into current host intents either.
	for _, e := range result.CancelledEffects {
		for _, s := range e.Statuses {
			if _, exists := statuses[s.ID]; exists {
				return fmt.Errorf("skillbattle: cancelled status ID reused by host")
			}
		}
		if e.Chain != nil {
			if _, exists := chains[e.Line]; exists {
				return fmt.Errorf("skillbattle: cancelled chain reused by host")
			}
		}
	}
	_, err := effectsAdmissionPlan(result)
	return err
}

// Check against this candidate's original starts, not post-combat projections.
// Previewing the opening clock proves silence/DOT eligibility and cancellation
// without mutating the control runtime, authoritative units or charge balances.
func validateEffectsEligibility(result Result, starts map[w.UnitID]w.Unit) error {
	opened, err := effectsPreview(result.Number, starts)
	if err != nil {
		return err
	}
	withdrawn := withdrawnSet(result.Plan)
	// Campaign ordinary orders use the same opened eligibility as Step, not
	// merely the pre-DOT starts accepted by core. Silence only gates casts.
	for _, order := range result.Plan.Orders {
		if order.Line&VolleyLine != 0 {
			continue
		}
		source, sourceOK := opened[order.Source]
		target, targetOK := opened[order.Target]
		if !sourceOK || !targetOK || source.HP == 0 || target.HP == 0 || withdrawn[order.Source] || withdrawn[order.Target] {
			return fmt.Errorf("skillbattle: ineligible opened ordinary order endpoint on line %d", order.Line)
		}
	}
	for _, pair := range []struct {
		bindings  []skillcast.Binding
		payloads  []CastEffects
		cancelled bool
	}{
		{result.Started, result.StartedEffects, false}, {result.Released, result.ReleasedEffects, false}, {result.Cancelled, result.CancelledEffects, true},
	} {
		payloads := payloadMap(pair.payloads)
		for _, b := range pair.bindings {
			cause, err := effectsCutoff(b, payloads[b.Line], opened, withdrawn)
			if err != nil {
				return err
			}
			if (cause != "") != pair.cancelled {
				return fmt.Errorf("skillbattle: cast %d cutoff classification mismatch (%s)", b.Line, cause)
			}
		}
	}
	probe, err := effectsAdmissionPlan(result)
	if err != nil {
		return err
	}
	if err := w.ValidateRoster(probe, starts); err != nil {
		return err
	}
	if len(result.StartedEffects) != 0 {
		// Check the delayed application tick/encoded capacity as well, not only
		// today's windup. These remain private previews, never Begin snapshots.
		probe.Round++
		if err := w.ValidateRoster(probe, opened); err != nil {
			return err
		}
	}
	return nil
}
