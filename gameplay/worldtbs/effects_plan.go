package worldtbs

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func hasEffectsPlan(p Plan) bool {
	return len(p.Statuses) != 0 || len(p.Chains) != 0 || len(p.Withdrawn) != 0
}

func cloneEffectsPlan(p Plan) Plan {
	p.Statuses = append([]StatusIntent(nil), p.Statuses...)
	p.Chains = append([]Chain(nil), p.Chains...)
	for i := range p.Chains {
		p.Chains[i].Targets = append([]UnitID(nil), p.Chains[i].Targets...)
	}
	p.Withdrawn = append([]UnitID(nil), p.Withdrawn...)
	return p
}

func normalizeEffectsPlan(p Plan) Plan {
	p = cloneEffectsPlan(p)
	slices.SortFunc(p.Statuses, func(a, b StatusIntent) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(p.Chains, func(a, b Chain) int { return cmp.Compare(a.Line, b.Line) })
	slices.Sort(p.Withdrawn)
	return p
}

func sameEffectsPlan(a, b Plan) bool {
	return slices.Equal(a.Statuses, b.Statuses) && slices.Equal(a.Withdrawn, b.Withdrawn) && slices.EqualFunc(a.Chains, b.Chains, func(a, b Chain) bool {
		return a.Line == b.Line && a.RateBP == b.RateBP && slices.Equal(a.Targets, b.Targets)
	})
}

func validateEffectsPlan(p Plan) error {
	if p.CombatProfile != SkillCombatV2 {
		if hasEffectsPlan(p) {
			return fmt.Errorf("worldtbs: effects manifest requires v2")
		}
		return nil
	}
	if len(p.Statuses) > MaxStatuses || len(p.Chains) > len(p.Orders) || len(p.Withdrawn) > len(p.Members) {
		return fmt.Errorf("worldtbs: oversized effects manifest")
	}
	members := make(map[UnitID]bool, len(p.Members))
	for _, m := range p.Members {
		members[m.ID] = true
	}
	withdrawn := make(map[UnitID]bool, len(p.Withdrawn))
	for _, id := range p.Withdrawn {
		if !members[id] || withdrawn[id] {
			return fmt.Errorf("worldtbs: invalid withdrawn member %d", id)
		}
		withdrawn[id] = true
	}
	endpoint := func(id UnitID) bool { return members[id] && !withdrawn[id] }
	orders := make(map[uint64]Order, len(p.Orders))
	for _, o := range p.Orders {
		if !endpoint(o.Source) || !endpoint(o.Target) {
			return fmt.Errorf("worldtbs: withdrawn order endpoint on line %d", o.Line)
		}
		orders[o.Line] = o
	}
	ids := make(map[uint64]bool, len(p.Statuses))
	for _, s := range p.Statuses {
		if s.ID == 0 || ids[s.ID] || !endpoint(s.Source) || !endpoint(s.Target) || s.Rounds < 1 || s.Rounds > 1024 {
			return fmt.Errorf("worldtbs: invalid status intent %d", s.ID)
		}
		ids[s.ID] = true
		switch s.Kind {
		case EffectShield:
			if s.Amount < 1 || s.Amount > MaxStat || s.DamageType != combat.DamageTypeTrue {
				return fmt.Errorf("worldtbs: invalid shield intent %d", s.ID)
			}
		case EffectSilence:
			if s.Amount != 0 || s.DamageType != combat.DamageTypeTrue {
				return fmt.Errorf("worldtbs: invalid silence intent %d", s.ID)
			}
		case EffectDOT:
			if s.Amount < 1 || s.Amount > MaxStat || s.DamageType > combat.DamageTypeMagical {
				return fmt.Errorf("worldtbs: invalid dot intent %d", s.ID)
			}
		default:
			return fmt.Errorf("worldtbs: unknown status kind %q", s.Kind)
		}
	}
	lines := make(map[uint64]bool, len(p.Chains))
	for _, c := range p.Chains {
		o, ok := orders[c.Line]
		if !ok || lines[c.Line] || len(c.Targets) < 1 || len(c.Targets) > MaxChainTargets || c.RateBP < 1 || c.RateBP > 10000 {
			return fmt.Errorf("worldtbs: invalid chain on line %d", c.Line)
		}
		lines[c.Line] = true
		seen := map[UnitID]bool{o.Source: true, o.Target: true}
		for _, id := range c.Targets {
			if !endpoint(id) || seen[id] {
				return fmt.Errorf("worldtbs: invalid chain endpoint %d", id)
			}
			seen[id] = true
		}
	}
	return nil
}

func validateEffectsRoster(p Plan, starts map[UnitID]Unit) error {
	return validateEffectsRosterUsing(p, starts, &effectsDecoder{})
}

func validateEffectsRosterUsing(p Plan, starts map[UnitID]Unit, decoder *effectsDecoder) error {
	if p.CombatProfile != SkillCombatV2 {
		for _, u := range starts {
			if hasEffectsAttributes(u) {
				return fmt.Errorf("worldtbs: unit %d effects require v2", u.ID)
			}
		}
		return nil
	}
	for _, m := range p.Members {
		u := starts[m.ID]
		if u.Round == math.MaxUint64 || p.Round != u.Round+1 || u.MaxHP < u.HP || u.MaxHP > MaxStat || (u.HP > 0 && u.MaxHP <= 0) {
			return fmt.Errorf("worldtbs: invalid v2 round or max health for %d", u.ID)
		}
	}
	for _, s := range p.Statuses {
		a, b := starts[s.Source], starts[s.Target]
		// Frozen delayed intents retain dead endpoints: end settlement emits
		// suppression rather than letting the host silently remove the evidence.
		if s.Kind == EffectShield {
			if a.Faction != b.Faction {
				return fmt.Errorf("worldtbs: hostile shield intent %d", s.ID)
			}
		} else if a.Faction == b.Faction || a.City || b.City {
			return fmt.Errorf("worldtbs: status %d requires hostile troops", s.ID)
		}
		if p.Round == math.MaxUint64 || uint64(s.Rounds) > math.MaxUint64-p.Round-1 {
			return fmt.Errorf("worldtbs: status round overflow")
		}
	}
	orders := make(map[uint64]Order, len(p.Orders))
	for _, o := range p.Orders {
		orders[o.Line] = o
	}
	for _, c := range p.Chains {
		o := orders[c.Line]
		s := starts[o.Source]
		if starts[o.Target].City {
			return fmt.Errorf("worldtbs: chains require troop roots")
		}
		for _, id := range c.Targets {
			t := starts[id]
			// A dead extra target is legal: it terminates the remaining chain
			// at settlement without retargeting. Root orders still require live starts.
			if t.City || t.Faction == s.Faction {
				return fmt.Errorf("worldtbs: ineligible chain endpoint %d", id)
			}
		}
	}
	return validateStatusCapacityUsing(p, starts, decoder)
}

// effectsFronts partitions all write dependencies. Persisted DOT sources are
// metadata, not a source write. Isolated and withdrawn members still advance.
// Each returned plan owns every slice, including ordered chain targets.
func effectsFronts(p Plan) []Plan {
	parent := make(map[UnitID]UnitID, len(p.Members))
	for _, m := range p.Members {
		parent[m.ID] = m.ID
	}
	var find func(UnitID) UnitID
	find = func(id UnitID) UnitID {
		root := id
		for parent[root] != root {
			root = parent[root]
		}
		for id != root {
			next := parent[id]
			parent[id] = root
			id = next
		}
		return root
	}
	join := func(a, b UnitID) {
		a, b = find(a), find(b)
		if a > b {
			a, b = b, a
		}
		parent[b] = a
	}
	orders := make(map[uint64]Order, len(p.Orders))
	for _, o := range p.Orders {
		join(o.Source, o.Target)
		orders[o.Line] = o
	}
	for _, s := range p.Statuses {
		join(s.Source, s.Target)
	}
	for _, c := range p.Chains {
		for _, id := range c.Targets {
			join(orders[c.Line].Source, id)
		}
	}
	byRoot := make(map[UnitID]*Plan)
	for _, m := range p.Members {
		root := find(m.ID)
		if byRoot[root] == nil {
			f := p
			f.Members = nil
			f.Orders = nil
			f.Statuses = nil
			f.Chains = nil
			f.Withdrawn = nil
			byRoot[root] = &f
		}
		f := byRoot[root]
		f.Members = append(f.Members, m)
	}
	for _, o := range p.Orders {
		f := byRoot[find(o.Source)]
		f.Orders = append(f.Orders, o)
	}
	for _, s := range p.Statuses {
		f := byRoot[find(s.Source)]
		f.Statuses = append(f.Statuses, s)
	}
	for _, c := range p.Chains {
		f := byRoot[find(orders[c.Line].Source)]
		c.Targets = slices.Clone(c.Targets)
		f.Chains = append(f.Chains, c)
	}
	for _, id := range p.Withdrawn {
		f := byRoot[find(id)]
		f.Withdrawn = append(f.Withdrawn, id)
	}
	roots := make([]UnitID, 0, len(byRoot))
	for root := range byRoot {
		roots = append(roots, root)
	}
	slices.Sort(roots)
	out := make([]Plan, 0, len(roots))
	for _, root := range roots {
		f := *byRoot[root]
		slices.SortFunc(f.Members, func(a, b Member) int { return cmp.Compare(a.ID, b.ID) })
		out = append(out, f)
	}
	return out
}
