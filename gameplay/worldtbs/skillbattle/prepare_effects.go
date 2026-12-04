package skillbattle

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

func (c *Campaign) prepareEffects(round Round) (state, error) {
	old := c.state
	if round.Number == 0 || round.Number > math.MaxInt64 || round.Number != old.Control.Round+1 || len(round.Orders)+len(round.Casts) > w.MaxOrders || len(round.Withdrawn) > len(old.Units) || len(round.Statuses) > w.MaxStatuses || len(round.Chains) > w.MaxOrders || len(round.CastEffects) > len(round.Casts) {
		return state{}, fmt.Errorf("skillbattle: expected the next bounded effects round")
	}
	// Never replace next.Units or the Store.Begin starts with these opened values.
	starts := make(map[w.UnitID]w.Unit, len(old.Units))
	for _, u := range old.Units {
		starts[u.ID] = u
	}
	opened, err := effectsPreview(round.Number, starts)
	if err != nil {
		return state{}, err
	}
	withdrawn := make(map[w.UnitID]bool, len(round.Withdrawn))
	for _, id := range round.Withdrawn {
		if starts[id].ID == 0 || withdrawn[id] {
			return state{}, fmt.Errorf("skillbattle: unknown or duplicate withdrawn unit %d", id)
		}
		withdrawn[id] = true
	}
	eligible := func(id w.UnitID) bool { return opened[id].ID != 0 && opened[id].HP > 0 && !withdrawn[id] }
	control, err := c.restoreControl(old.Control)
	if err != nil {
		return state{}, err
	}
	result := Result{Number: round.Number, Plan: w.Plan{ID: round.ID, RuleID: old.RuleID, Round: round.Number, CombatProfile: old.CombatProfile, CombatSeed: old.CombatSeed,
		Statuses: slices.Clone(round.Statuses), Chains: cloneChains(round.Chains), Withdrawn: slices.Clone(round.Withdrawn)}}
	// Every owner advances exactly once, including dead/withdrawn owners.
	for _, u := range old.Units {
		result.Plan.Members = append(result.Plan.Members, w.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
	}
	payloads := payloadMap(old.ActiveEffects)
	reserved := make(map[actionSlot]bool)
	cancelledLines := make(map[uint64]bool)
	for _, cast := range control.Pending() {
		reserved[actionSlot{cast.Source, cast.Slot}] = true
		cause, err := effectsCutoff(cast, payloads[cast.Line], opened, withdrawn)
		if err != nil {
			return state{}, err
		}
		if cause != "" {
			cancelled, err := control.Cancel(cast.CastID)
			if err != nil {
				return state{}, err
			}
			result.Cancelled = append(result.Cancelled, cancelled)
			cancelledLines[cast.Line] = true
			if e, exists := payloads[cast.Line]; exists {
				result.CancelledEffects = append(result.CancelledEffects, e)
			}
		}
	}
	result.Released, err = control.Advance(round.Number)
	if err != nil {
		return state{}, err
	}
	for _, cast := range result.Released {
		cause, err := effectsCutoff(cast, payloads[cast.Line], opened, withdrawn)
		if err != nil {
			return state{}, err
		}
		if cause != "" {
			return state{}, fmt.Errorf("skillbattle: released cast has cutoff %s", cause)
		}
		result.Plan.Orders = append(result.Plan.Orders, w.Order{Line: cast.Line, Slot: cast.Slot, Phase: w.Clash, Source: cast.Source, Target: cast.Target})
		if e, exists := payloads[cast.Line]; exists {
			result.ReleasedEffects = append(result.ReleasedEffects, e)
			appendPayload(&result.Plan, e)
		}
	}
	orders, casts := slices.Clone(round.Orders), slices.Clone(round.Casts)
	slices.SortFunc(orders, func(a, b w.Order) int { return cmp.Compare(a.Line, b.Line) })
	slices.SortFunc(casts, func(a, b w.Order) int { return cmp.Compare(a.Line, b.Line) })
	for _, order := range orders {
		if order.Line&VolleyLine != 0 {
			return state{}, fmt.Errorf("skillbattle: ordinary order uses volley line namespace")
		}
		if reserved[actionSlot{order.Source, order.Slot}] {
			return state{}, fmt.Errorf("skillbattle: slot reserved by paid cast")
		}
		if !eligible(order.Source) || !eligible(order.Target) {
			return state{}, fmt.Errorf("skillbattle: ineligible order endpoint")
		}
		result.Plan.Orders = append(result.Plan.Orders, order)
	}
	for _, order := range casts {
		if order.Line&VolleyLine == 0 || order.Phase != w.Intercept || starts[order.Source].City || starts[order.Target].City {
			return state{}, fmt.Errorf("skillbattle: casts need a volley Intercept line between troops")
		}
		if reserved[actionSlot{order.Source, order.Slot}] || cancelledLines[order.Line] {
			return state{}, fmt.Errorf("skillbattle: slot or line reserved by paid cast")
		}
		if !eligible(order.Source) || !eligible(order.Target) {
			return state{}, fmt.Errorf("skillbattle: ineligible cast endpoint")
		}
		silenced, err := w.EffectsSilenced(opened[order.Source])
		if err != nil {
			return state{}, err
		}
		if silenced {
			return state{}, fmt.Errorf("skillbattle: silenced source %d cannot start a cast", order.Source)
		}
		result.Plan.Orders = append(result.Plan.Orders, order)
		result.Started = append(result.Started, skillcast.Binding{Line: order.Line, Slot: order.Slot, Source: order.Source, Target: order.Target})
	}
	result.StartedEffects, err = normalizeCastEffects(round.CastEffects, result.Started)
	if err != nil {
		return state{}, err
	}
	result.ReleasedEffects, err = normalizeCastEffects(result.ReleasedEffects, result.Released)
	if err != nil {
		return state{}, err
	}
	result.CancelledEffects, err = normalizeCastEffects(result.CancelledEffects, result.Cancelled)
	if err != nil {
		return state{}, err
	}
	result.Plan, err = w.NormalizePlan(result.Plan)
	if err != nil {
		return state{}, err
	}
	if err := validateResultEffects(result); err != nil {
		return state{}, err
	}
	// Core capacity/admission sees the conservative union of host, releasing,
	// and newly frozen payloads before even the first private Activate/PayCosts.
	if err := validateEffectsEligibility(result, starts); err != nil {
		return state{}, err
	}
	result.Started = nil
	for _, order := range casts {
		binding, err := control.Start(skillcast.Binding{Line: order.Line, Slot: order.Slot, Source: order.Source, Target: order.Target})
		if err != nil {
			return state{}, err
		}
		result.Started = append(result.Started, binding)
	}
	next := old
	next.Control, err = sealControl(control, c.memoryCandidates)
	if err != nil {
		return state{}, err
	}
	owned := cloneResult(result)
	next.candidate = &owned
	return next, nil
}
