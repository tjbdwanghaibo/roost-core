// Package fieldbattle is an executable, synthetic reference encounter. Holding a
// delayed action on its original line is the constraint it demonstrates. The
// fixture IDs, roles, HP, action charges, next-round timing, eligibility policy
// and damage coefficients below are ORIGINAL EXAMPLE RULES, not any live game's
// tables, a server replay, or a business-ID-to-profession mapping.
package fieldbattle

import (
	"context"
	"fmt"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

const (
	RuleID              = "fieldbattle.ref.v1"
	InputVersion        = "fieldbattle.input.v1"
	DelayedLine  uint64 = 1 << 63
)

// ClassOf decodes only this fixture's numeric namespace. The entire positive
// UnitID range works for load generation without a shared mutable role table.
func ClassOf(u w.Unit) string {
	if u.City {
		return "city"
	}
	if u.ID%2 == 0 {
		return "pike"
	}
	return "horse"
}

func skill(line uint64, phase w.Phase) string {
	if phase == w.Siege {
		return "siege"
	}
	if line&DelayedLine != 0 {
		if phase == w.Intercept {
			return "windup"
		}
		return "volley"
	}
	if phase == w.Intercept {
		return "intercept"
	}
	return "strike"
}

// Compute uses only frozen units and the phase/line tag. Attack strength is
// capped by surviving troops. A pike has 125% strength vs horse or city; horse
// has 75% vs pike or city. Intercept adds 25 percentage points, volley adds 50.
// Integral damage rounds down (a nonzero strike does at least one). Windup
// issues zero damage; a confirmed cast consumes one reference charge instead.
func Compute(ctx context.Context, t w.Task) (w.Hit, error) {
	if ctx == nil {
		return w.Hit{}, fmt.Errorf("fieldbattle: nil context")
	}
	if err := ctx.Err(); err != nil {
		return w.Hit{}, err
	}
	if t.Key.Phase < w.Intercept || t.Key.Phase > w.Siege || t.Key.Line == 0 || t.Source.ID <= 0 || t.Target.ID <= 0 || t.Source.HP < 0 || t.Source.HP > w.MaxStat || t.Source.Power < 0 || t.Source.Power > w.MaxStat || t.Target.HP < 0 || t.Target.HP > w.MaxStat {
		return w.Hit{}, fmt.Errorf("fieldbattle: invalid task key, unit identity or combat stat")
	}
	h := w.Hit{Key: t.Key, Source: t.Source.ID, Target: t.Target.ID}
	base := min(t.Source.HP, t.Source.Power)
	action := skill(t.Key.Line, t.Key.Phase)
	if base == 0 || t.Target.HP == 0 || action == "windup" {
		return h, nil
	}
	source, target := ClassOf(t.Source), ClassOf(t.Target)
	rate := int64(100)
	switch {
	case source == "pike" && (target == "horse" || target == "city"):
		rate = 125
	case source == "horse" && (target == "pike" || target == "city"):
		rate = 75
	}
	switch action {
	case "intercept":
		rate += 25
	case "volley":
		rate += 50
	}
	h.Damage = min(w.MaxStat, max(int64(1), base*rate/100))
	return h, nil
}
