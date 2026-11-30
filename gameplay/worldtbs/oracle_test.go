package worldtbs_test

import (
	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"testing"
)

// Deliberately *not* the production dependency graph or fold functions. Use a serial global
// phase barrier on a tiny fixture as an oracle for the finer-grained execution schedule.
// A reciprocal pair can both die in a phase; a dead unit cannot fire in a subsequent phase.
func serialOracle(us []tb.Unit, p tb.Plan) map[tb.UnitID]tb.Unit {
	world := map[tb.UnitID]tb.Unit{}
	for _, u := range us {
		u.Round = p.Round
		world[u.ID] = u
	}
	ord := slices.Clone(p.Orders)
	sort.Slice(ord, func(i, j int) bool { return ord[i].Line < ord[j].Line })
	used := map[tb.UnitID]bool{}
	type strike struct {
		from, to tb.UnitID
		power    int64
	}
	apply := func(a strike, city bool) {
		d := world[a.to]
		if d.HP == 0 {
			return
		}
		absorb := min(d.Shield, a.power)
		d.Shield -= absorb
		d.HP = max(int64(0), d.HP-(a.power-absorb))
		if city && d.HP == 0 {
			d.Faction = world[a.from].Faction
		}
		world[a.to] = d
	}
	for _, phase := range []tb.Phase{tb.Intercept, tb.Clash, tb.Siege} {
		var strikes []strike
		for _, o := range ord {
			if o.Phase != phase {
				continue
			}
			s, t := world[o.Source], world[o.Target]
			if s.HP > 0 && t.HP > 0 && s.Power > 0 {
				strikes = append(strikes, strike{s.ID, t.ID, min(s.HP, s.Power)})
			}
		}
		for _, h := range strikes {
			apply(h, phase == tb.Siege)
		}
		var replies []strike
		for _, h := range strikes {
			d := world[h.to]
			if !used[d.ID] && !d.City && d.Counter > 0 && d.HP > 0 {
				replies = append(replies, strike{d.ID, h.from, d.Counter})
				used[d.ID] = true
			}
		}
		for _, h := range replies {
			apply(h, false)
		}
	}
	for _, m := range p.Members {
		if m.MoveTo != 0 && m.MoveTo != m.Zone {
			u := world[m.ID]
			u.Zone = m.MoveTo
			u.Epoch++
			world[u.ID] = u
		}
	}
	return world
}

func TestDependencyScheduleMatchesIndependentSerialPhaseOracle(t *testing.T) {
	bothGraphs(t, scheduleMatchesSerialOracle)
}
func scheduleMatchesSerialOracle(t *testing.T) {
	// Multiple incoming/outgoing lines, disconnected components, duplicate zone placement,
	// reciprocal attacks, delayed membership handoff, cities, shield-only hits and casualties.
	for seed := int64(1); seed <= 32; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var units []tb.Unit
		for i := 0; i < 16; i++ {
			u := unit(tb.UnitID(i+1), tb.ZoneID(1+rng.Intn(4)), int32(i%2+1), int64(1+rng.Intn(24)), int64(rng.Intn(14)))
			u.Shield = int64(rng.Intn(6))
			u.Counter = int64(rng.Intn(6))
			u.Actions = 3
			u.City = i >= 14
			units = append(units, u)
		}
		p := tb.Plan{ID: "matrix", Round: uint64(seed), Members: members(units)}
		lines := rng.Perm(42)
		for i, s := range units[:14] {
			for j := 0; j < 3; j++ {
				phase := tb.Phase(1 + rng.Intn(3))
				var choices []tb.UnitID
				for _, d := range units {
					if s.Faction != d.Faction && d.City == (phase == tb.Siege) {
						choices = append(choices, d.ID)
					}
				}
				p.Orders = append(p.Orders, tb.Order{Line: uint64(lines[3*i+j] + 1), Slot: uint16(j + 1), Phase: phase, Source: s.ID, Target: choices[rng.Intn(len(choices))]})
			}
		}
		p.Members[0].MoveTo = 5
		rng.Shuffle(len(p.Orders), func(i, j int) { p.Orders[i], p.Orders[j] = p.Orders[j], p.Orders[i] })
		rng.Shuffle(len(p.Members), func(i, j int) { p.Members[i], p.Members[j] = p.Members[j], p.Members[i] })
		want := serialOracle(units, p)
		var ref []tb.Outcome
		for _, n := range []int{1, 4} {
			e, _ := start(t, units, n, nil)
			got := wait(t, submit(t, e, p))
			e.Close()
			for _, o := range got {
				if o.Unit != want[o.Unit.ID] {
					t.Fatalf("seed %d workers %d unit %d: got %+v, want %+v", seed, n, o.Unit.ID, o.Unit, want[o.Unit.ID])
				}
			}
			if n == 1 {
				ref = got
			} else if !reflect.DeepEqual(ref, got) {
				t.Fatalf("seed %d: facts or order changed with worker count", seed)
			}
		}
	}
}
