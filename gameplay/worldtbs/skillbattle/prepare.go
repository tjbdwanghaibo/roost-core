package skillbattle

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

type actionSlot struct {
	source w.UnitID
	slot   uint16
}

func compareUnits(a, b w.Unit) int { return cmp.Compare(a.ID, b.ID) }

func validateUnits(units []w.Unit) error {
	if len(units) == 0 || len(units) > w.MaxMembers {
		return fmt.Errorf("skillbattle: roster size outside 1..%d", w.MaxMembers)
	}
	var previous w.UnitID
	for _, u := range units {
		if err := w.ValidateUnit(u); err != nil {
			return err
		}
		if u.ID <= previous {
			return fmt.Errorf("skillbattle: unordered or duplicate unit identity")
		}
		previous = u.ID
	}
	return nil
}

func (c *Campaign) prepare(round Round) (state, error) {
	if c.state.CombatProfile == w.SkillCombatV2 {
		return c.prepareEffects(round)
	}
	if len(round.Statuses) != 0 || len(round.Chains) != 0 || len(round.CastEffects) != 0 {
		return state{}, fmt.Errorf("skillbattle: effects require v2")
	}
	old := c.state
	// A one-tick window cannot overflow the signed skill tick domain.
	if round.Number == 0 || round.Number > math.MaxInt64 || round.Number != old.Control.Round+1 || len(round.Orders)+len(round.Casts) > w.MaxOrders || len(round.Withdrawn) > len(old.Units) {
		return state{}, fmt.Errorf("skillbattle: expected the next bounded logical round")
	}
	control, err := c.restoreControl(old.Control)
	if err != nil {
		return state{}, err
	}
	units := make(map[w.UnitID]w.Unit, len(old.Units))
	for _, u := range old.Units {
		units[u.ID] = u
	}
	withdrawn := make(map[w.UnitID]bool, len(round.Withdrawn))
	for _, id := range round.Withdrawn {
		if units[id].ID == 0 || withdrawn[id] {
			return state{}, fmt.Errorf("skillbattle: unknown or duplicate withdrawn unit %d", id)
		}
		withdrawn[id] = true
	}
	eligible := func(id w.UnitID) bool { return units[id].ID != 0 && units[id].HP > 0 && !withdrawn[id] }
	result := Result{Number: round.Number, Plan: w.Plan{
		ID: round.ID, RuleID: old.RuleID, Round: round.Number,
		CombatProfile: old.CombatProfile, CombatSeed: old.CombatSeed,
	}}
	reserved := make(map[actionSlot]bool)
	for _, cast := range control.Pending() {
		reserved[actionSlot{cast.Source, cast.Slot}] = true
		if !eligible(cast.Source) || !eligible(cast.Target) {
			cancelled, err := control.Cancel(cast.CastID)
			if err != nil {
				return state{}, err
			}
			result.Cancelled = append(result.Cancelled, cancelled)
		}
	}
	result.Released, err = control.Advance(round.Number)
	if err != nil {
		return state{}, err
	}
	for _, cast := range result.Released {
		if !eligible(cast.Source) || !eligible(cast.Target) {
			return state{}, fmt.Errorf("skillbattle: invalid released endpoint")
		}
		result.Plan.Orders = append(result.Plan.Orders, w.Order{Line: cast.Line, Slot: cast.Slot, Phase: w.Clash, Source: cast.Source, Target: cast.Target})
	}
	// Every input is copied before sorting; order never depends on caller slices
	// or map iteration, including Runtime cast IDs and cost-payment order.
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
		if order.Line&VolleyLine == 0 || order.Phase != w.Intercept || units[order.Source].City || units[order.Target].City {
			return state{}, fmt.Errorf("skillbattle: casts need a volley Intercept line between troops")
		}
		if reserved[actionSlot{order.Source, order.Slot}] {
			return state{}, fmt.Errorf("skillbattle: slot reserved by paid cast")
		}
		if !eligible(order.Source) || !eligible(order.Target) {
			return state{}, fmt.Errorf("skillbattle: ineligible cast endpoint")
		}
		result.Plan.Orders = append(result.Plan.Orders, order)
	}
	starts := make(map[w.UnitID]w.Unit)
	for _, u := range old.Units {
		if !withdrawn[u.ID] {
			result.Plan.Members = append(result.Plan.Members, w.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
			starts[u.ID] = u
		}
	}
	if len(starts) == 0 {
		// NormalizePlan requires a member. Validate the caller's ID with a
		// non-submitted sentinel manifest rather than silently dropping it.
		u := old.Units[0]
		probe := result.Plan
		probe.Members = []w.Member{{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch}}
		if _, err := w.NormalizePlan(probe); err != nil {
			return state{}, err
		}
		if len(result.Plan.Orders) != 0 {
			return state{}, fmt.Errorf("skillbattle: orders without participants")
		}
	} else {
		result.Plan, err = w.NormalizePlan(result.Plan)
		if err != nil {
			return state{}, err
		}
		if err := w.ValidateRoster(result.Plan, starts); err != nil {
			return state{}, err
		}
	}
	// Only after all action-slot, roster and line checks do we invoke Activate.
	// The control runtime is still private, so even a later cast's payment
	// failure discards every candidate cost and keeps the confirmed state intact.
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
	next.candidate = &result
	return next, nil
}
