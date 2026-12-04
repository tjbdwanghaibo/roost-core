package worldtbs

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func attributeCombatRules(t *testing.T, units ...Unit) (*combatRules, Plan, map[UnitID]Unit) {
	t.Helper()
	p := Plan{ID: "combat-attributes", Round: 91, RuleID: DefaultCombatRuleID, CombatProfile: SkillCombatV1, CombatSeed: strings.Repeat("0", 64)}
	starts := make(map[UnitID]Unit, len(units))
	for _, u := range units {
		starts[u.ID] = u
	}
	r, err := newCombatRules(p, starts)
	if err != nil {
		t.Fatal(err)
	}
	return r, p, starts
}

func attributeHit(p Plan, phase Phase, line uint64, source, target UnitID, amount int64) Hit {
	return Hit{Key: TaskKey{Plan: p.ID, Round: p.Round, Phase: phase, Line: line}, Source: source, Target: target, Damage: amount}
}

func TestCombatAttributesChannelsRoundingAndLargeCritical(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		damageType                                         combat.DamageType
		raw, armor, magic, penetration, chance, multiplier int64
		hp, shield, wantHP, wantShield                     int64
		critical                                           bool
	}{
		{name: "true", raw: 100, armor: 500, magic: 700, hp: 200, wantHP: 100},
		{name: "physical", damageType: combat.DamageTypePhysical, raw: 100, armor: 100, magic: 900, hp: 200, wantHP: 150},
		{name: "magical", damageType: combat.DamageTypeMagical, raw: 100, armor: 900, magic: 100, hp: 200, wantHP: 150},
		{name: "penetration", damageType: combat.DamageTypePhysical, raw: 100, armor: 150, penetration: 50, hp: 200, wantHP: 150},
		{name: "overpenetration", damageType: combat.DamageTypeMagical, raw: 100, magic: 50, penetration: 100, hp: 200, wantHP: 100},
		{name: "round_before_critical", damageType: combat.DamageTypePhysical, raw: 3, armor: 100, chance: 10000, hp: 200, wantHP: 199, critical: true},
		{name: "full_shield_and_health_damage", raw: MaxStat, chance: 10000, hp: MaxStat, shield: MaxStat, wantHP: MaxStat / 2, critical: true},
		{name: "largest_multiplier_not_clipped", raw: MaxStat, chance: 10000, multiplier: MaxStat, hp: MaxStat, shield: MaxStat, critical: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, target := rulesUnit(1), rulesUnit(2)
			source.DamageType, source.Penetration = tc.damageType, tc.penetration
			source.CriticalChanceBP, source.CriticalMultiplierBP = tc.chance, tc.multiplier
			target.HP, target.Shield, target.Counter = tc.hp, tc.shield, 0
			target.Armor, target.MagicResistance = tc.armor, tc.magic
			rules, p, starts := attributeCombatRules(t, source, target)
			before := maps.Clone(starts)
			h := attributeHit(p, Clash, 7, 1, 2, tc.raw)
			next, facts, ret, err := foldPrimaryCombat(phaseFrame{Unit: target}, Clash, []Hit{h}, nil, rules)
			if err != nil || ret != nil || next.Unit.HP != tc.wantHP || next.Unit.Shield != tc.wantShield || !maps.Equal(starts, before) {
				t.Fatalf("state/source changed: %+v / %+v / %v", next, ret, err)
			}
			want := []Fact{rulesFact(h, FactAttempt, tc.raw)}
			if tc.critical {
				want = append(want, rulesFact(h, FactCritical, 1))
			}
			if n := tc.shield - tc.wantShield; n > 0 {
				want = append(want, rulesFact(h, FactShield, n))
			}
			if n := tc.hp - tc.wantHP; n > 0 {
				want = append(want, rulesFact(h, FactDamage, n))
			}
			if tc.wantHP == 0 {
				want = append(want, rulesFact(h, FactDeath, 1))
			}
			if !slices.Equal(facts, want) {
				t.Fatalf("facts = %+v, want %+v", facts, want)
			}
		})
	}
}

func TestCombatAttributesCounterUsesFrozenSourceAndCurrentRecipient(t *testing.T) {
	a, b := rulesUnit(1), rulesUnit(2)
	a.Shield, a.MagicResistance, a.Armor = 0, 150, 999
	b.HP, b.Shield, b.Counter = 2, 0, 9
	b.DamageType, b.Penetration, b.CriticalChanceBP = combat.DamageTypeMagical, 50, 10000
	rules, p, starts := attributeCombatRules(t, a, b)
	// Mutating caller-owned input must not alter the captured source attributes.
	changed := starts[2]
	changed.HP, changed.Counter, changed.Penetration = 0, 1, 0
	starts[2] = changed
	h := attributeHit(p, Clash, 7, 1, 2, 1)
	next, _, ret, err := foldPrimaryCombat(phaseFrame{Unit: b}, Clash, []Hit{h}, nil, rules)
	if err != nil || ret == nil || ret.Damage != 9 || next.Unit.HP != 1 || !next.CounterUsed {
		t.Fatalf("counter must not be capped to surviving HP: %+v / %+v / %v", next, ret, err)
	}
	// The receiver has already taken primary damage in this phase. Retaliation
	// reads its current pools, not its starting HP/shield, and only B's offense.
	a.HP, a.Shield = 13, 2
	end, facts, err := foldReturnsCombat(phaseFrame{Unit: a, CounterUsed: true}, Clash, []Hit{*ret}, rules)
	want := []Fact{rulesFact(*ret, FactCounterAttempt, 9), rulesFact(*ret, FactCounterCritical, 1), rulesFact(*ret, FactCounterShield, 2), rulesFact(*ret, FactCounterDamage, 4)}
	if err != nil || end.Unit.HP != 9 || end.Unit.Shield != 0 || !end.CounterUsed || !slices.Equal(facts, want) {
		t.Fatalf("wrong counter source/snapshot: %+v / %+v / %v", end, facts, err)
	}
}

func TestCombatAttributesZeroMitigationRetainsAttemptAndCounter(t *testing.T) {
	a, b := rulesUnit(1), rulesUnit(2)
	a.DamageType = combat.DamageTypePhysical
	b.Armor, b.Shield = 100, 0
	rules, p, starts := attributeCombatRules(t, a, b)
	h := attributeHit(p, Clash, 7, 1, 2, 1)
	next, facts, ret, err := foldPrimaryCombat(phaseFrame{Unit: b}, Clash, []Hit{h}, nil, rules)
	if err != nil || next.Unit != b || !next.CounterUsed || ret == nil || !slices.Equal(facts, []Fact{rulesFact(h, FactAttempt, 1)}) {
		t.Fatalf("fully mitigated attempt lost: %+v / %+v / %+v / %v", next, facts, ret, err)
	}
	p.Orders = []Order{{Line: 7, Slot: 1, Phase: Clash, Source: 1, Target: 2}}
	r := &sealedPlan{plan: p, starts: starts, lines: map[uint64]Order{7: p.Orders[0]}, combat: rules}
	seat := &storeSeat{member: Member{ID: 2, Zone: b.Zone, Epoch: b.Epoch}}
	if err := r.checkOutcome(seat, Outcome{Unit: b, Facts: facts}); err != nil {
		t.Fatal("attempt with zero pool loss was rejected", err)
	}
	h.Damage = 0
	next, facts, ret, err = foldPrimaryCombat(phaseFrame{Unit: b}, Clash, []Hit{h}, nil, rules)
	if err != nil || next != (phaseFrame{Unit: b}) || facts != nil || ret != nil {
		t.Fatal("zero raw damage emitted an attempt or counter", next, facts, ret, err)
	}
	kill := attributeHit(p, Clash, 1, 1, 2, MaxStat)
	bad := attributeHit(p, Clash, 2, 99, 2, 0)
	if next, facts, ret, err := foldPrimaryCombat(phaseFrame{Unit: b}, Clash, []Hit{kill, bad}, nil, rules); err == nil || next != (phaseFrame{Unit: b}) || facts != nil || ret != nil {
		t.Fatal("late invalid source was not checked atomically", next, facts, ret, err)
	}
}

func TestCombatAttributesFixedRollVector(t *testing.T) {
	a, b := rulesUnit(1), rulesUnit(2)
	a.CriticalChanceBP = 5000
	b.HP, b.Shield = 100, 0
	rules, p, starts := attributeCombatRules(t, a, b)
	// Independently calculated HMAC-SHA256 vectors freeze encoding and domains,
	// not just repeated calls to the same implementation.
	if hex.EncodeToString(rules.key[:]) != "c43a2c10c105b5a8d65a9fd0680d64de220ca34ce03ae5f7e3e84ceac1bebc04" {
		t.Fatal("combat key derivation changed")
	}
	coords := []uint64{91, uint64(Clash), 7, 1, 2}
	if got := combat.RollValue(rules.key[:], "worldtbs.primary.critical.v1", coords...); got != 6681 {
		t.Fatal("primary roll changed", got)
	}
	if got := combat.RollValue(rules.key[:], "worldtbs.counter.critical.v1", coords...); got != 4010 {
		t.Fatal("counter roll changed", got)
	}
	h := attributeHit(p, Clash, 7, 1, 2, 20)
	for _, primary := range []bool{true, false} {
		for range 3 {
			_, outcome, err := rules.resolve(b, h, primary)
			if err != nil || outcome.Critical == primary {
				t.Fatal("purpose/retry changed critical", primary, outcome, err)
			}
		}
	}
	again, err := newCombatRules(p, starts)
	if err != nil || again.key != rules.key {
		t.Fatal("reconstruction changed random key", err)
	}
	otherPlan := p
	otherPlan.ID += "-different"
	other, err := newCombatRules(otherPlan, starts)
	if err != nil || other.key == rules.key {
		t.Fatal("PlanID failed to separate random key", err)
	}
	otherRule := p
	otherRule.RuleID = "custom.combat.v2"
	other, err = newCombatRules(otherRule, starts)
	if err != nil || other.key == rules.key {
		t.Fatal("RuleID failed to separate random key", err)
	}
}

func TestCombatAttributesActiveReceiptAudit(t *testing.T) {
	for _, backend := range []string{"memory"} {
		t.Run(backend, func(t *testing.T) {
			a, b := rulesUnit(1), rulesUnit(2)
			a.Round, b.Round = 0, 0
			a.CriticalChanceBP, a.Power = 10000, 1 // raw proposal deliberately comes from custom Compute
			b.HP, b.Shield, b.Counter = MaxStat, MaxStat, 0
			p := Plan{ID: "attributes-audit", RuleID: DefaultCombatRuleID, Round: 91, CombatProfile: SkillCombatV1, CombatSeed: strings.Repeat("0", 64),
				Members: []Member{{ID: 1, Zone: a.Zone, Epoch: a.Epoch}, {ID: 2, Zone: b.Zone, Epoch: b.Epoch}},
				Orders:  []Order{{Line: 7, Slot: 1, Phase: Clash, Source: 1, Target: 2}}}
			store, err := NewMemoryStore([]Unit{a, b})
			if err != nil {
				t.Fatal(err)
			}
			starts, err := store.Begin(p)
			if err != nil {
				t.Fatal(err)
			}
			rules, err := newCombatRules(p, starts)
			if err != nil {
				t.Fatal(err)
			}
			b.Round = p.Round
			h := attributeHit(p, Clash, 7, 1, 2, MaxStat)
			next, facts, _, err := foldPrimaryCombat(phaseFrame{Unit: b}, Clash, []Hit{h}, nil, rules)
			if err != nil || next.Unit.HP != MaxStat/2 || len(facts) != 4 {
				t.Fatal("large critical fixture", next, facts, err)
			}
			out := Outcome{Unit: next.Unit, Facts: facts}
			for _, mutate := range []func(*Outcome){
				func(o *Outcome) { o.Facts = o.Facts[1:] },
				func(o *Outcome) { o.Facts = append(o.Facts[:1], o.Facts[2:]...) },
				func(o *Outcome) { o.Facts[0].Amount-- },
				func(o *Outcome) { o.Facts[1].Amount = 2 },
				func(o *Outcome) { o.Facts[2].Amount--; o.Facts[3].Amount++ },
				func(o *Outcome) { o.Unit.Armor++ },
				func(o *Outcome) { o.Facts[0].Kind = FactCounterAttempt },
			} {
				bad := out
				bad.Facts = slices.Clone(out.Facts)
				mutate(&bad)
				if err := store.Commit(p.ID, bad); err == nil {
					t.Fatal("forged profile receipt accepted", bad)
				}
			}
			if err := store.Commit(p.ID, out); err != nil {
				t.Fatal("valid >MaxStat total damage rejected", err)
			}
			if err := store.Commit(p.ID, out); err != nil {
				t.Fatal("duplicate receipt changed across replay", err)
			}
			a.Round = p.Round
			if err := store.Commit(p.ID, Outcome{Unit: a}); err != nil {
				t.Fatal(err)
			}
			rows, complete := store.Results(p.ID)
			if !complete || len(rows) != 2 || rows[1].Unit != out.Unit || !slices.Equal(rows[1].Facts, out.Facts) {
				t.Fatal("recovery changed profile receipts", rows, complete)
			}
		})
	}
}

func TestCombatAttributesAuditChecksCounterRawEvenWhenLossMatches(t *testing.T) {
	a, b := rulesUnit(1), rulesUnit(2)
	a.Shield, a.MagicResistance = 2, 150
	b.HP, b.Counter, b.Penetration = 1, 9, 50
	b.DamageType, b.CriticalChanceBP = combat.DamageTypeMagical, 10000
	rules, p, starts := attributeCombatRules(t, a, b)
	order := Order{Line: 7, Slot: 1, Phase: Clash, Source: 1, Target: 2}
	p.Orders = []Order{order}
	r := &sealedPlan{plan: p, starts: starts, lines: map[uint64]Order{7: order}, combat: rules}
	seat := &storeSeat{member: Member{ID: 1, Zone: a.Zone, Epoch: a.Epoch}}
	h := attributeHit(p, Clash, 7, 2, 1, 9)
	next, facts, err := foldReturnsCombat(phaseFrame{Unit: a}, Clash, []Hit{h}, rules)
	if err != nil {
		t.Fatal(err)
	}
	out := Outcome{Unit: next.Unit, Facts: facts}
	if err := r.checkOutcome(seat, out); err != nil {
		t.Fatal("legitimate counter rejected", err)
	}
	// Both raw 8 and 9 floor to 4 after resistance, then crit to 6. Verifying
	// pool loss alone misses this forged Counter input.
	bad := out
	bad.Facts = slices.Clone(out.Facts)
	bad.Facts[0].Amount = 8
	if err := r.checkOutcome(seat, bad); err == nil {
		t.Fatal("forged counter raw amount accepted despite matching pool loss")
	}
	bad.Facts = slices.Clone(out.Facts)
	bad.Facts = append(bad.Facts[:1], bad.Facts[2:]...)
	if err := r.checkOutcome(seat, bad); err == nil {
		t.Fatal("missing counter critical marker accepted")
	}
}

func TestCombatAttributesSiegeSixFactsAndCanonicalCapture(t *testing.T) {
	a, b, city := rulesUnit(1), rulesUnit(2), rulesUnit(3)
	a.CriticalChanceBP, b.CriticalChanceBP = 10000, 10000
	a.CriticalMultiplierBP, b.CriticalMultiplierBP = 20000, 20000
	city.City, city.HP, city.Shield = true, 30, 10
	rules, p, starts := attributeCombatRules(t, a, b, city)
	first := attributeHit(p, Siege, 3, 2, 3, 100)
	late := attributeHit(p, Siege, 7, 1, 3, 100)
	factions := map[UnitID]int32{1: 1, 2: 2}
	next, facts, ret, err := foldPrimaryCombat(phaseFrame{Unit: city}, Siege, []Hit{late, first}, factions, rules)
	want := []Fact{rulesFact(first, FactAttempt, 100), rulesFact(first, FactCritical, 1), rulesFact(first, FactShield, 10), rulesFact(first, FactDamage, 30), rulesFact(first, FactDeath, 1), rulesFact(first, FactCapture, 2)}
	if err != nil || ret != nil || next.CounterUsed || next.Unit.HP != 0 || next.Unit.Faction != 2 || !slices.Equal(facts, want) {
		t.Fatal("capture order, fact cap, city counter or overkill changed", next, facts, ret, err)
	}
	p.Orders = []Order{{Line: 3, Slot: 1, Phase: Siege, Source: 2, Target: 3}, {Line: 7, Slot: 1, Phase: Siege, Source: 1, Target: 3}}
	r := &sealedPlan{plan: p, starts: starts, lines: map[uint64]Order{3: p.Orders[0], 7: p.Orders[1]}, combat: rules}
	seat := &storeSeat{member: Member{ID: 3, Zone: city.Zone, Epoch: city.Epoch}}
	if err := r.checkOutcome(seat, Outcome{Unit: next.Unit, Facts: facts}); err != nil {
		t.Fatal("six-fact capture rejected", err)
	}
	bad := Outcome{Unit: next.Unit, Facts: slices.Clone(facts)}
	bad.Unit.Faction, bad.Facts[len(bad.Facts)-1].Amount = 1, 1
	if err := r.checkOutcome(seat, bad); err == nil {
		t.Fatal("wrong conqueror accepted")
	}
	factions[2] = 0
	if next, facts, ret, err := foldPrimaryCombat(phaseFrame{Unit: city}, Siege, []Hit{late, first}, factions, rules); err == nil || next != (phaseFrame{Unit: city}) || facts != nil || ret != nil {
		t.Fatal("invalid conqueror partially settled", next, facts, ret, err)
	}
}

func TestCombatAttributesLegacyJSONAndValidation(t *testing.T) {
	u := rulesUnit(1)
	data, err := json.Marshal(u)
	const oldJSON = `{"ID":1,"Zone":1,"Epoch":2,"Round":91,"HP":20,"Shield":5,"Power":11,"Faction":1,"City":false,"Actions":3,"Counter":7}`
	if err != nil || string(data) != oldJSON {
		t.Fatal("zero attributes changed legacy Unit JSON", string(data), err)
	}
	legacy := Plan{ID: "legacy", Round: 92}
	if r, err := newCombatRules(legacy, map[UnitID]Unit{1: u}); err != nil || r != nil {
		t.Fatal("zero attributes did not keep legacy path", r, err)
	}
	for _, change := range []func(*Plan, *Unit){
		func(p *Plan, u *Unit) { p.CombatProfile = "unknown" },
		func(p *Plan, u *Unit) { p.CombatProfile = ""; p.CombatSeed = ""; u.Armor = 1 },
		func(p *Plan, u *Unit) { p.CombatProfile = "" },
		func(p *Plan, u *Unit) { p.CombatSeed = strings.Repeat("A", 64) },
		func(p *Plan, u *Unit) { p.CombatSeed = "00" },
		func(p *Plan, u *Unit) { p.CombatSeed = ""; u.CriticalChanceBP = 1 },
		func(p *Plan, u *Unit) { u.DamageType = 3 },
		func(p *Plan, u *Unit) { u.Armor = -1 },
		func(p *Plan, u *Unit) { u.MagicResistance = MaxStat + 1 },
		func(p *Plan, u *Unit) { u.Penetration = -1 },
		func(p *Plan, u *Unit) { u.CriticalChanceBP = 10001 },
		func(p *Plan, u *Unit) { u.CriticalMultiplierBP = MaxStat + 1 },
	} {
		p := Plan{ID: "attributes-validation", Round: 92, CombatProfile: SkillCombatV1, CombatSeed: strings.Repeat("0", 64)}
		unit := u
		change(&p, &unit)
		if _, err := newCombatRules(p, map[UnitID]Unit{1: unit}); err == nil {
			t.Fatal("invalid combat configuration accepted", p.CombatProfile, unit)
		}
	}
}
