//go:build worldtbsperf

package main

import (
	"context"
	"fmt"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	fb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/examples/fieldbattle"
)

var ctx = context.Background()

const cityID = 1000

type rule struct {
	id      string
	compute w.Compute
}

func getRule(name string) rule {
	switch name {
	case "min":
		return rule{w.DefaultRuleID, w.DefaultCompute}
	case "field":
		return rule{fb.RuleID, fb.Compute}
	default:
		panic("unknown rule")
	}
}

type pair struct{ front, far w.Plan }
type batch struct {
	seeds  []w.Unit
	rounds []pair
}

// Two rule IDs, otherwise identical normalized physical inputs, including line tags.
// HP/power/shield and the topology are fixed. No failed/windup zero-lines.
func inputs(scene string, n int, r rule) batch {
	b := batch{}
	front, far := w.Plan{RuleID: r.id}, w.Plan{RuleID: r.id}
	add := func(p *w.Plan, id w.UnitID, z w.ZoneID, side int32, city bool) {
		u := w.Unit{ID: id, Zone: z, Epoch: 1, HP: 10000, Power: 3, Counter: 1, Shield: 4, Actions: 1, Faction: side}
		if city {
			u.HP, u.Shield, u.Power, u.Counter, u.Actions, u.City = 100000, 32, 0, 0, 0, true
		}
		p.Members = append(p.Members, w.Member{ID: id, Epoch: 1, Zone: z})
		b.seeds = append(b.seeds, u)
	}
	encounter := func(p *w.Plan, i int, id w.UnitID, a, z w.ZoneID) {
		add(p, id, a, 1, false)
		add(p, id+1, z, 2, false)
		l := uint64(len(p.Orders) + 1)
		clash := l + 1
		if i%2 == 0 {
			clash |= fb.DelayedLine
		}
		p.Orders = append(p.Orders, w.Order{Line: l, Slot: 1, Source: id, Target: id + 1, Phase: w.Intercept}, w.Order{Line: clash, Slot: 1, Source: id + 1, Target: id, Phase: w.Clash})
	}
	switch scene {
	case "wide":
		for i := 0; i < 64; i++ {
			encounter(&front, i, w.UnitID(2*i+1), w.ZoneID(1+i%16), w.ZoneID(1+(i+1)%16))
		}
	case "hot", "mixed":
		add(&front, cityID, 4, 2, true)
		for i := 1; i <= *citySize; i++ {
			id := w.UnitID(i)
			add(&front, id, w.ZoneID(1+(i-1)%3), 1, false)
			front.Orders = append(front.Orders, w.Order{Line: uint64(i), Slot: 1, Phase: w.Siege, Source: id, Target: cityID})
		}
	case "far":
	default:
		panic("unknown scene")
	}
	if scene == "mixed" || scene == "far" {
		encounter(&far, 0, 10001, 97, 97)
	}
	for i := 1; i <= n; i++ {
		a, f := front, far
		if len(a.Members) > 0 {
			a.ID = fmt.Sprintf("front-%d", i)
			a.Round = uint64(i)
		}
		if len(f.Members) > 0 {
			f.ID = fmt.Sprintf("far-%d", i)
			f.Round = uint64(i)
		}
		b.rounds = append(b.rounds, pair{a, f})
	}
	return b
}
func must[T any](v T, e error) T {
	if e != nil {
		panic(e)
	}
	return v
}

type receipt struct {
	Plan w.Plan
	Out  []w.Outcome
}

// Reconstruct primary amounts from committed facts, counting each key once even
// if split between shield and HP. Counters never count. All snapshots stay above
// the power cap; the fixture rule is independent of absolute HP in this region.
func verify(b batch, receipts []receipt, st *w.MemoryStore, r rule) (lines, delayed int) {
	units := map[w.UnitID]w.Unit{}
	for _, u := range b.seeds {
		units[u.ID] = u
	}
	for _, row := range receipts {
		p := row.Plan
		retained, complete := st.Results(p.ID)
		actual := row.Out
		if complete || len(retained) != 0 || len(actual) != len(p.Members) {
			panic("completed execution retained or incomplete owned result: " + p.ID)
		}
		expected := map[uint64]w.Order{}
		for _, o := range p.Orders {
			expected[o.Line] = o
		}
		settled := map[uint64]int64{}
		for _, out := range actual {
			u := out.Unit
			if p.Round == uint64(len(b.rounds)) {
				if live, ok := st.Lookup(u.ID); !ok || live != u {
					panic("final lookup does not match last receipt")
				}
			}
			if u.Round != p.Round || u.HP <= u.Power {
				panic("inactive, damaged below power cap, or stale member")
			}
			for _, f := range out.Facts {
				switch f.Kind {
				case w.FactDeath, w.FactCounterDeath, w.FactCapture:
					panic("unexpected death or capture")
				case w.FactShield, w.FactDamage:
					o, ok := expected[f.Line]
					if !ok || o.Source != f.Source || o.Target != u.ID || f.Unit != u.ID || o.Phase != f.Phase || f.Round != p.Round || f.Amount <= 0 {
						panic("unexpected primary fact")
					}
					settled[f.Line] += f.Amount
				}
			}
		}
		for line, amount := range settled {
			o := expected[line]
			h := must(r.compute(ctx, w.Task{Key: w.TaskKey{Plan: p.ID, Round: p.Round, Phase: o.Phase, Line: line}, Source: units[o.Source], Target: units[o.Target]}))
			if amount != h.Damage || amount <= 0 {
				panic(fmt.Sprintf("%s line %d settled=%d want=%d", p.ID, line, amount, h.Damage))
			}
			lines++
			if line&fb.DelayedLine != 0 {
				delayed++
			}
		}
		if len(settled) != len(p.Orders) {
			panic("missing actual line: " + p.ID)
		}
	}
	return lines, delayed
}
