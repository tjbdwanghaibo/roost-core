package worldtbs

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func rulesFixture() (Plan, map[UnitID]Unit) {
	p := Plan{ID: "encounter.mix-2_a", Round: 20, Members: []Member{
		{ID: 3, Zone: 1, Epoch: 5}, {ID: 1, Zone: 7, Epoch: 2}, {ID: 2, Zone: 8, Epoch: 3},
	}, Orders: []Order{
		{Line: math.MaxUint64, Slot: 3, Phase: Siege, Source: 1, Target: 3},
		{Line: 4, Slot: 1, Phase: Intercept, Source: 2, Target: 1},
		{Line: 2, Slot: 2, Phase: Intercept, Source: 1, Target: 2},
		{Line: 12, Slot: 1, Phase: Intercept, Source: 1, Target: 2},
	}}
	u := map[UnitID]Unit{
		1: {ID: 1, Zone: 7, Epoch: 2, Round: 12, HP: 9, Faction: 1, Actions: 3},
		2: {ID: 2, Zone: 8, Epoch: 3, Round: 3, HP: 4, Faction: 2, Actions: 1},
		3: {ID: 3, Zone: 1, Epoch: 5, HP: 7, Faction: 3, City: true},
	}
	return p, u
}

func TestRulesNormalizeDetachedAndCanonical(t *testing.T) {
	p, _ := rulesFixture()
	originalMembers, originalOrders := slices.Clone(p.Members), slices.Clone(p.Orders)
	q, err := NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range q.Members {
		if m.ID != UnitID(i+1) {
			t.Fatalf("member order: %v", q.Members)
		}
	}
	for i, line := range []uint64{12, 2, 4, math.MaxUint64} {
		if q.Orders[i].Line != line {
			t.Fatalf("order order: %v", q.Orders)
		}
	}
	slices.Reverse(p.Members)
	slices.Reverse(p.Orders)
	other, err := NormalizePlan(p)
	if err != nil || !reflect.DeepEqual(other, q) {
		t.Fatalf("permutation changed normalized plan: %#v, %v", other, err)
	}
	slices.Reverse(p.Members)
	slices.Reverse(p.Orders)
	q.Members[0].ID = 123
	q.Orders[0].Line = 456
	if !slices.Equal(p.Members, originalMembers) || !slices.Equal(p.Orders, originalOrders) {
		t.Fatal("normalization mutated input or shared its slices")
	}
	p.Orders = []Order{}
	empty, err := NormalizePlan(p)
	if err != nil || empty.Orders != nil {
		t.Fatalf("empty orders must have a unique encoding: %#v, %v", empty, err)
	}
}

func TestRulesVersionNormalization(t *testing.T) {
	p, u := rulesFixture()
	implicit, err := NormalizePlan(p)
	if err != nil || implicit.RuleID != DefaultRuleID || p.RuleID != "" {
		t.Fatal("default rule normalization or input preservation:", implicit.RuleID, p.RuleID, err)
	}
	if err := ValidateRoster(p, u); err != nil {
		t.Fatal("direct admission with implicit default:", err)
	}
	p.RuleID = DefaultRuleID
	explicit, err := NormalizePlan(p)
	if err != nil || !reflect.DeepEqual(implicit, explicit) {
		t.Fatal("default spellings must have identical canonical forms", err)
	}
	for _, valid := range []string{"season-2.v7", strings.Repeat("A", MaxPlanID)} {
		p.RuleID = valid
		q, err := NormalizePlan(p)
		if err != nil || q.RuleID != valid || q.ID != p.ID || q.Round != p.Round {
			t.Fatal("custom rule ID not retained:", q, err)
		}
		if err := ValidateRoster(p, u); err != nil {
			t.Fatal("valid custom version:", err)
		}
	}
	for _, invalid := range []string{"../rules", "v 2", "v\x00x", "未校验版本", strings.Repeat("a", MaxPlanID+1)} {
		p.RuleID = invalid
		if _, err := NormalizePlan(p); err == nil {
			t.Fatalf("normalized unsafe rule %q", invalid)
		}
		if err := ValidateRoster(p, u); err == nil {
			t.Fatalf("admitted unsafe rule %q", invalid)
		}
	}
}

func TestRulesPlanAdmission(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a..b", "../p", "p/q", `a\b`, "p\x00q", "ab\n", "p:q", "含", strings.Repeat("x", MaxPlanID+1)} {
		p, _ := rulesFixture()
		p.ID = bad
		if _, err := NormalizePlan(p); err == nil {
			t.Errorf("accepted unsafe/oversized name %q", bad)
		}
	}
	for name, change := range map[string]func(*Plan){
		"round zero": func(p *Plan) { p.Round = 0 }, "no members": func(p *Plan) { p.Members = nil },
		"id zero": func(p *Plan) { p.Members[0].ID = 0 }, "negative id": func(p *Plan) { p.Members[0].ID = -3 },
		"zone zero": func(p *Plan) { p.Members[0].Zone = 0 }, "epoch zero": func(p *Plan) { p.Members[0].Epoch = 0 },
		"negative move": func(p *Plan) { p.Members[0].MoveTo = -1 }, "duplicate member": func(p *Plan) { p.Members = append(p.Members, p.Members[0]) },
		"line zero": func(p *Plan) { p.Orders[0].Line = 0 }, "duplicate line across sources": func(p *Plan) { p.Orders[1].Line = p.Orders[0].Line },
		"spent across phases": func(p *Plan) { p.Orders[0].Slot = p.Orders[3].Slot }, "slot zero": func(p *Plan) { p.Orders[0].Slot = 0 },
		"phase zero": func(p *Plan) { p.Orders[0].Phase = 0 }, "unknown phase": func(p *Plan) { p.Orders[0].Phase = 255 },
		"self": func(p *Plan) { p.Orders[0].Target = p.Orders[0].Source }, "unknown source": func(p *Plan) { p.Orders[0].Source = 99 }, "unknown target": func(p *Plan) { p.Orders[0].Target = 99 },
	} {
		t.Run(name, func(t *testing.T) {
			p, u := rulesFixture()
			change(&p)
			if _, err := NormalizePlan(p); err == nil {
				t.Fatal("accepted bad plan")
			}
			if err := ValidateRoster(p, u); err == nil {
				t.Fatal("roster entry point bypassed plan validation")
			}
		})
	}
}

func TestRulesManifestLimits(t *testing.T) {
	p := Plan{ID: strings.Repeat("x", MaxPlanID), Round: math.MaxUint64, Members: make([]Member, MaxMembers), Orders: make([]Order, MaxOrders)}
	for i := range p.Members {
		p.Members[i] = Member{ID: UnitID(MaxMembers - i), Zone: math.MaxInt32, Epoch: math.MaxUint64}
	}
	for i := range p.Orders {
		p.Orders[i] = Order{Line: math.MaxUint64 - uint64(i), Slot: uint16(i + 1), Phase: Clash, Source: 1, Target: 2}
	}
	if _, err := NormalizePlan(p); err != nil {
		t.Fatal("legal limit:", err)
	}
	p.Members = append(p.Members, Member{ID: MaxMembers + 1, Zone: 1, Epoch: 1})
	if _, err := NormalizePlan(p); err == nil {
		t.Fatal("member limit not enforced")
	}
	p.Members = p.Members[:MaxMembers]
	p.Orders = append(p.Orders, Order{Line: 1, Phase: Clash, Slot: math.MaxUint16, Source: 1, Target: 2})
	if _, err := NormalizePlan(p); err == nil {
		t.Fatal("order limit not enforced")
	}
}

func TestRulesUnitBounds(t *testing.T) {
	u := Unit{ID: math.MaxInt64, Zone: math.MaxInt32, Epoch: math.MaxUint64, Round: math.MaxUint64, HP: MaxStat, Shield: MaxStat, Power: MaxStat, Counter: MaxStat, Faction: math.MaxInt32, Actions: math.MaxUint16}
	if err := ValidateUnit(u); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUnit(Unit{ID: 1, Zone: 1, Epoch: 1, Faction: 1}); err != nil {
		t.Fatal("passive zero stats:", err)
	}
	for _, bad := range []int64{-1, MaxStat + 1, math.MinInt64, math.MaxInt64} {
		for _, set := range []func(*Unit){func(u *Unit) { u.HP = bad }, func(u *Unit) { u.Counter = bad }, func(u *Unit) { u.Shield = bad }, func(u *Unit) { u.Power = bad }} {
			x := u
			set(&x)
			if err := ValidateUnit(x); err == nil {
				t.Fatalf("accepted %#v", x)
			}
		}
	}
	for _, set := range []func(*Unit){func(u *Unit) { u.ID = 0 }, func(u *Unit) { u.ID = -1 }, func(u *Unit) { u.Zone = -2 }, func(u *Unit) { u.Zone = 0 }, func(u *Unit) { u.Epoch = 0 }, func(u *Unit) { u.Faction = 0 }, func(u *Unit) { u.Faction = -2 }} {
		x := u
		set(&x)
		if err := ValidateUnit(x); err == nil {
			t.Fatalf("accepted %#v", x)
		}
	}
}

func TestRulesRosterStrict(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Plan, map[UnitID]Unit)
	}{
		{"missing", func(_ *Plan, r map[UnitID]Unit) { delete(r, 1) }}, {"extra", func(_ *Plan, r map[UnitID]Unit) { r[99] = r[1] }},
		{"replaced key", func(_ *Plan, r map[UnitID]Unit) { r[99] = r[1]; delete(r, 1) }}, {"snapshot id", func(_ *Plan, r map[UnitID]Unit) { r[1] = r[2] }},
		{"route", func(p *Plan, _ map[UnitID]Unit) { p.Members[0].Zone++ }}, {"epoch", func(p *Plan, _ map[UnitID]Unit) { p.Members[0].Epoch++ }},
		{"same round", func(p *Plan, r map[UnitID]Unit) { p.Round = r[1].Round }}, {"old round", func(p *Plan, r map[UnitID]Unit) { p.Round = r[1].Round - 1 }},
		{"dead source", func(p *Plan, r map[UnitID]Unit) { p.Orders = p.Orders[:1]; x := r[1]; x.HP = 0; r[1] = x }}, {"dead target", func(p *Plan, r map[UnitID]Unit) { x := r[3]; x.HP = 0; r[3] = x }},
		{"siege troop", func(p *Plan, _ map[UnitID]Unit) { p.Orders[0].Target = 2 }}, {"intercept city", func(p *Plan, _ map[UnitID]Unit) { p.Orders[2].Target = 3 }},
		{"clash city", func(p *Plan, _ map[UnitID]Unit) { p.Orders[0].Phase = Clash }}, {"allied", func(_ *Plan, r map[UnitID]Unit) { x := r[3]; x.Faction = r[1].Faction; r[3] = x }},
		{"slot too high", func(p *Plan, _ map[UnitID]Unit) { p.Orders[0].Slot = 4 }}, {"passive source", func(_ *Plan, r map[UnitID]Unit) { x := r[1]; x.Actions = 0; r[1] = x }},
		{"city source", func(p *Plan, r map[UnitID]Unit) {
			p.Orders = []Order{{Phase: Clash, Slot: 1, Line: 1, Source: 3, Target: 2}}
			x := r[3]
			x.Actions = 1
			r[3] = x
		}},
		{"city move", func(p *Plan, _ map[UnitID]Unit) { p.Members[0].MoveTo = 7 }},
		{"epoch overflow", func(p *Plan, r map[UnitID]Unit) {
			p.Members[1].MoveTo = 9
			p.Members[1].Epoch = math.MaxUint64
			x := r[1]
			x.Epoch = math.MaxUint64
			r[1] = x
		}},
		{"invalid stat on idle member", func(p *Plan, r map[UnitID]Unit) { p.Orders = nil; x := r[1]; x.Counter = MaxStat + 1; r[1] = x }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := rulesFixture()
			tc.mutate(&p, r)
			if ValidateRoster(p, r) == nil {
				t.Fatal("accepted invalid roster")
			}
		})
	}
	p, r := rulesFixture()
	if err := ValidateRoster(p, r); err != nil {
		t.Fatal(err)
	}
	// Large idle gap is legal; a maximal epoch is still usable without increment.
	p.Round = math.MaxUint64
	p.Orders[0].Slot = math.MaxUint16
	x := r[1]
	x.Actions = math.MaxUint16
	x.Epoch = math.MaxUint64
	x.Round = p.Round - 1
	r[1] = x
	p.Members[1].Epoch = x.Epoch
	p.Members[1].MoveTo = x.Zone
	if err := ValidateRoster(p, r); err != nil {
		t.Fatal("valid same-zone no-op/max slot:", err)
	}
}
