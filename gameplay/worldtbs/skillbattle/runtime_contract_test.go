package skillbattle_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

// The memory-candidate test build selects the other public constructor while
// keeping every business-contract assertion below unchanged.
var contractConstruct = b.New

func contractProgram(t *testing.T) *skill.Program {
	t.Helper()
	def, err := skill.Parse(skillcast.Definition("skill.test.runtime.volley"))
	if err != nil {
		t.Fatal(err)
	}
	env := skill.DefaultCompileEnvironment()
	skillcast.ConfigureEnvironment(&env)
	p, diagnostics := skill.Compile(def, env)
	if p == nil {
		t.Fatal(diagnostics)
	}
	return p
}
func contractUnits() []w.Unit {
	return []w.Unit{{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 100, Power: 8, Actions: 2}, {ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 100, Power: 4, Actions: 1}, {ID: 3, Zone: 2, Epoch: 1, Faction: 2, HP: 100, Power: 3, Actions: 2}}
}
func contractCharges() map[w.UnitID]int64 { return map[w.UnitID]int64{1: 3, 2: 0, 3: 3} }
func contractNew(t *testing.T, cfg b.Config, units []w.Unit, charges map[w.UnitID]int64) *b.Campaign {
	t.Helper()
	if cfg.Program == nil {
		cfg.Program = contractProgram(t)
	}
	if cfg.Workers == 0 {
		cfg.Workers = 2
	}
	c, err := contractConstruct(cfg, units, charges)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}
func contractStep(t *testing.T, c *b.Campaign, r b.Round) b.Result {
	t.Helper()
	out, err := c.Step(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if out.Number != r.Number || out.Plan.Round != r.Number {
		t.Fatal("round identity lost")
	}
	return out
}
func contractUnit(t *testing.T, c *b.Campaign, id w.UnitID) w.Unit {
	t.Helper()
	for _, u := range c.Units() {
		if u.ID == id {
			return u
		}
	}
	t.Fatalf("missing unit %d", id)
	return w.Unit{}
}
func contractCharge(t *testing.T, c *b.Campaign, id w.UnitID, want int64) {
	t.Helper()
	got, ok := c.Charge(id)
	if !ok || got != want {
		t.Fatalf("charge %d=%d/%v, want %d", id, got, ok, want)
	}
}
func contractCast() w.Order {
	return w.Order{Line: b.VolleyLine | 1, Slot: 1, Phase: w.Intercept, Source: 1, Target: 2}
}
func contractEffects() []w.Unit {
	us := contractUnits()
	for i := range us {
		us[i].MaxHP = 100
	}
	return us
}
func contractFacts(r b.Result, kind string) []w.Fact {
	var out []w.Fact
	for _, o := range r.Outcomes {
		for _, f := range o.Facts {
			if f.Kind == kind {
				out = append(out, f)
			}
		}
	}
	return out
}

func TestCampaignRuntimeStartupChargeAndDelayedVolley(t *testing.T) {
	c := contractNew(t, b.Config{}, contractUnits(), contractCharges())
	n, err := c.NextRound()
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	first := contractStep(t, c, b.Round{ID: "start", Number: n, Casts: []w.Order{contractCast()}})
	if len(first.Started) != 1 || len(first.Released) != 0 || len(contractFacts(first, w.FactDamage)) != 0 {
		t.Fatal(first)
	}
	contractCharge(t, c, 1, 2)
	second := contractStep(t, c, b.Round{ID: "release", Number: n + 1})
	if !reflect.DeepEqual(second.Released, first.Started) || len(second.Started) != 0 || contractUnit(t, c, 2).HP != 88 {
		t.Fatal(second)
	}
	contractCharge(t, c, 1, 2)
	facts := contractFacts(second, w.FactDamage)
	if len(facts) != 1 || facts[0].Amount != 12 || facts[0].Line != contractCast().Line {
		t.Fatal(facts)
	}
	second.Outcomes[0].Unit.HP = 0
	second.Released[0].Target = 3
	if contractUnit(t, c, 1).HP != 100 {
		t.Fatal("returned state alias")
	}
}
func TestCampaignRuntimeRetargetAndFrozenOwnership(t *testing.T) {
	c := contractNew(t, b.Config{}, contractUnits(), contractCharges())
	order := w.Order{Line: 2, Slot: 2, Phase: w.Clash, Source: 1, Target: 2}
	first := contractStep(t, c, b.Round{ID: "a", Number: 1, Orders: []w.Order{order}, Casts: []w.Order{contractCast()}})
	order.Target = 3
	second := contractStep(t, c, b.Round{ID: "b", Number: 2, Orders: []w.Order{order}})
	if !reflect.DeepEqual(first.Started, second.Released) || contractUnit(t, c, 2).HP != 80 || contractUnit(t, c, 3).HP != 92 {
		t.Fatal(second)
	}
	contractCharge(t, c, 1, 2)
}
func TestCampaignRuntimeWithdrawalCancelsWithoutRefund(t *testing.T) {
	for _, id := range []w.UnitID{1, 2} {
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			c := contractNew(t, b.Config{}, contractUnits(), contractCharges())
			first := contractStep(t, c, b.Round{ID: "a", Number: 1, Casts: []w.Order{contractCast()}})
			second := contractStep(t, c, b.Round{ID: "b", Number: 2, Withdrawn: []w.UnitID{id}})
			if !reflect.DeepEqual(first.Started, second.Cancelled) || len(second.Released) != 0 {
				t.Fatal(second)
			}
			contractCharge(t, c, 1, 2)
			third := contractStep(t, c, b.Round{ID: "c", Number: 3})
			if len(third.Released) != 0 || contractUnit(t, c, 2).HP != 100 {
				t.Fatal("cancelled cast resurrected")
			}
		})
	}
}
func TestCampaignRuntimeFreshEncounterDropsPaidUnreleasedCast(t *testing.T) {
	durable := map[w.UnitID]w.Unit{}
	for _, u := range contractUnits() {
		durable[u.ID] = u
	}
	charges := contractCharges()
	commit := func(_ context.Context, c b.OwnerCommit) error {
		if durable[c.Before.ID] != c.Before || charges[c.Before.ID] != c.ChargeBefore {
			return errors.New("CAS mismatch")
		}
		durable[c.Before.ID] = c.Outcome.Unit
		charges[c.Before.ID] = c.ChargeAfter
		return nil
	}
	c := contractNew(t, b.Config{Commit: commit}, contractUnits(), charges)
	first := contractStep(t, c, b.Round{ID: "paid", Number: 1, Casts: []w.Order{contractCast()}})
	if len(first.Started) != 1 {
		t.Fatal(first)
	}
	c.Close()
	current := []w.Unit{durable[1], durable[2], durable[3]}
	fresh := contractNew(t, b.Config{Commit: commit}, current, charges)
	n, err := fresh.NextRound()
	if err != nil {
		t.Fatal(err)
	}
	result := contractStep(t, fresh, b.Round{ID: "fresh", Number: n})
	if len(result.Released) != 0 || len(result.Started) != 0 || durable[2].HP != 100 || charges[1] != 2 {
		t.Fatal("old progress restored", result, charges)
	}
}
func TestCampaignRuntimePartialBusinessCommitStopsAndRebuilds(t *testing.T) {
	for _, mode := range []string{"before-write", "after-write", "panic", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			initial := contractUnits()
			durable := map[w.UnitID]w.Unit{}
			for _, u := range initial {
				durable[u.ID] = u
			}
			charges := contractCharges()
			cause := errors.New("business write outcome uncertain")
			var calls []w.UnitID
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			callback := func(_ context.Context, c b.OwnerCommit) error {
				calls = append(calls, c.Outcome.Unit.ID)
				if c.Before != initial[c.Before.ID-1] {
					t.Fatal("first Before not original entity")
				}
				if c.Outcome.Unit.ID == 2 && mode == "before-write" {
					return cause
				}
				durable[c.Before.ID] = c.Outcome.Unit
				charges[c.Before.ID] = c.ChargeAfter
				if c.Outcome.Unit.ID == 1 && mode == "cancel" {
					cancel()
				}
				if c.Outcome.Unit.ID == 2 {
					if mode == "panic" {
						panic("ambiguous business panic")
					}
					return cause
				}
				return nil
			}
			c := contractNew(t, b.Config{Commit: callback}, initial, charges)
			_, err := c.Step(ctx, b.Round{ID: "old", Number: 1, Casts: []w.Order{contractCast()}, Orders: []w.Order{{Line: 9, Slot: 1, Phase: w.Clash, Source: 2, Target: 1}}})
			if !errors.Is(err, b.ErrFenced) {
				t.Fatal(err)
			}
			if mode == "cancel" {
				if !errors.Is(err, context.Canceled) || !slices.Equal(calls, []w.UnitID{1}) {
					t.Fatal(err, calls)
				}
			} else if !slices.Equal(calls, []w.UnitID{1, 2}) {
				t.Fatal(calls)
			}
			if mode != "cancel" && mode != "panic" && !errors.Is(err, cause) {
				t.Fatal("cause lost", err)
			}
			if durable[1].HP != 96 || charges[1] != 2 || durable[3] != initial[2] {
				t.Fatal("committed prefix rolled back or later owner written", durable, charges)
			}
			if c.Units() != nil {
				t.Fatal("fenced state usable")
			}
			if _, ok := c.Charge(1); ok {
				t.Fatal("fenced charge usable")
			}
			if _, err := c.NextRound(); !errors.Is(err, b.ErrFenced) {
				t.Fatal(err)
			}
			beforeCalls := len(calls)
			if _, err := c.Step(t.Context(), b.Round{ID: "retry", Number: 2}); !errors.Is(err, b.ErrFenced) || len(calls) != beforeCalls {
				t.Fatal("old instance retried", err)
			}
			current := []w.Unit{durable[1], durable[2], durable[3]}
			fresh := contractNew(t, b.Config{}, current, charges)
			n, _ := fresh.NextRound()
			out := contractStep(t, fresh, b.Round{ID: "new", Number: n})
			if len(out.Released) != 0 || contractUnit(t, fresh, 1).HP != 96 || contractUnit(t, fresh, 2).HP != 100 {
				t.Fatal("fresh encounter replayed abandoned work", out)
			}
			contractCharge(t, fresh, 1, 2)
		})
	}
}
func TestCampaignRuntimeInvalidCandidateHasNoBusinessEffects(t *testing.T) {
	var calls int
	c := contractNew(t, b.Config{Commit: func(context.Context, b.OwnerCommit) error { calls++; return nil }}, contractUnits(), contractCharges())
	before := c.Units()
	bad := contractCast()
	bad.Target = 99
	for _, r := range []b.Round{{ID: "bad", Number: 1, Casts: []w.Order{bad}}, {ID: "bad", Number: 2}, {ID: "bad", Number: 1, Orders: []w.Order{{Line: b.VolleyLine | 9, Source: 1, Target: 2, Slot: 1, Phase: w.Clash}}}} {
		if _, err := c.Step(t.Context(), r); err == nil || errors.Is(err, b.ErrFenced) {
			t.Fatal("pure rejection lost", err)
		}
		if calls != 0 || !reflect.DeepEqual(before, c.Units()) {
			t.Fatal("invalid candidate leaked state")
		}
		contractCharge(t, c, 1, 3)
	}
	contractStep(t, c, b.Round{ID: "valid", Number: 1, Casts: []w.Order{contractCast()}})
	if calls != 3 {
		t.Fatal(calls)
	}
}
func TestCampaignRuntimeDamageAttributesAndTwoPools(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		kind                           combat.DamageType
		armor, pen, chance, mult, want int64
	}{
		{"true", combat.DamageTypeTrue, 100, 0, 0, 0, 8}, {"physical", combat.DamageTypePhysical, 100, 50, 0, 0, 5}, {"magical", combat.DamageTypeMagical, 100, 50, 10000, 20000, 10}, {"default-critical", combat.DamageTypeTrue, 0, 0, 10000, 0, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us := contractUnits()
			us[0].DamageType, us[0].Penetration, us[0].CriticalChanceBP, us[0].CriticalMultiplierBP = tc.kind, tc.pen, tc.chance, tc.mult
			us[1].Armor, us[1].MagicResistance = tc.armor, tc.armor
			c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV1, CombatSeed: strings.Repeat("0", 64)}, us, contractCharges())
			out := contractStep(t, c, b.Round{ID: "attrs", Number: 1, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}})
			if contractUnit(t, c, 2).HP != 100-tc.want {
				t.Fatal(out)
			}
		})
	}
	us := contractUnits()
	us[0].HP, us[0].Power, us[0].CriticalChanceBP, us[0].CriticalMultiplierBP = w.MaxStat, w.MaxStat, 10000, 20000
	us[1].HP, us[1].Shield = w.MaxStat, w.MaxStat
	c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV1, CombatSeed: strings.Repeat("0", 64)}, us, contractCharges())
	contractStep(t, c, b.Round{ID: "max", Number: 1, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}})
	if u := contractUnit(t, c, 2); u.HP != 0 || u.Shield != 0 {
		t.Fatal(u)
	}
}
func TestCampaignRuntimeCriticalSeedMatchesAcrossWorkers(t *testing.T) {
	us := contractUnits()
	us[0].HP, us[1].HP, us[2].HP = 10000, 10000, 10000
	us[0].CriticalChanceBP = 5000
	play := func(workers int) []b.Result {
		c := contractNew(t, b.Config{Workers: workers, CombatProfile: w.SkillCombatV1, CombatSeed: strings.Repeat("1", 64)}, us, contractCharges())
		var out []b.Result
		for round := uint64(1); round <= 32; round++ {
			out = append(out, contractStep(t, c, b.Round{ID: fmt.Sprintf("crit.%d", round), Number: round, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}}))
		}
		return out
	}
	a, z := play(1), play(4)
	if !reflect.DeepEqual(a, z) {
		t.Fatal("worker-dependent random results")
	}
	hits := 0
	for _, r := range a {
		hits += len(contractFacts(r, w.FactCritical))
	}
	if hits == 0 || hits == 32 {
		t.Fatal("fixture must contain both critical branches", hits)
	}
}
func TestCampaignRuntimeBusinessFactsAreDetachedAndFinalCommitWinsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	c := contractNew(t, b.Config{Commit: func(_ context.Context, change b.OwnerCommit) error {
		calls++
		for i := range change.Outcome.Facts {
			change.Outcome.Facts[i].Amount = 999
		}
		if change.Outcome.Unit.ID == 3 {
			cancel()
		}
		return nil
	}}, contractUnits(), contractCharges())
	out, err := c.Step(ctx, b.Round{ID: "owned-facts", Number: 1, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}})
	if err != nil || calls != 3 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("last acknowledged commit lost", calls, err)
	}
	facts := contractFacts(out, w.FactDamage)
	if len(facts) != 1 || facts[0].Amount != 8 || contractUnit(t, c, 2).HP != 92 {
		t.Fatal("callback mutated retained result", out)
	}
	out.Outcomes[1].Facts[0].Amount = 998
	next, err := c.NextRound()
	if err != nil || next != 2 {
		t.Fatal("successful commit fenced by late cancellation", next, err)
	}
}

func TestCampaignRuntimeConfigurationAndCommitKeys(t *testing.T) {
	p := contractProgram(t)
	for _, cfg := range []b.Config{{Program: p, Workers: 1, CombatProfile: "unknown"}, {Program: p, Workers: 1, CombatSeed: "bad"}, {Program: p, Workers: 257}, {Workers: 1}} {
		if c, err := contractConstruct(cfg, contractUnits(), contractCharges()); err == nil || c != nil {
			t.Fatal("invalid config accepted")
		}
	}
	keys := map[b.OwnerCommitKey]bool{}
	callback := func(_ context.Context, c b.OwnerCommit) error {
		if keys[c.Key()] {
			t.Fatal("business key collision", c.Key())
		}
		keys[c.Key()] = true
		return nil
	}
	for instance := 0; instance < 2; instance++ {
		c := contractNew(t, b.Config{Commit: callback}, contractUnits(), contractCharges())
		for i, label := range []string{"A", "B", "A"} {
			contractStep(t, c, b.Round{ID: label, Number: uint64(i + 1)})
		}
	}
	if len(keys) != 18 {
		t.Fatal("missing owner commits", len(keys))
	}
}
func TestCampaignRuntimeEffectsDOTShieldAndWithdrawal(t *testing.T) {
	c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV2}, contractEffects(), contractCharges())
	contractStep(t, c, b.Round{ID: "apply", Number: 1, Statuses: []w.StatusIntent{{ID: 1, Source: 1, Target: 2, Kind: w.EffectDOT, Amount: 7, Rounds: 2}, {ID: 2, Source: 2, Target: 2, Kind: w.EffectShield, Amount: 10, Rounds: 1}}})
	if u := contractUnit(t, c, 2); u.HP != 100 || u.Shield != 10 {
		t.Fatal("same-round effect", u)
	}
	second := contractStep(t, c, b.Round{ID: "withdraw", Number: 2, Withdrawn: []w.UnitID{1, 2, 3}})
	if u := contractUnit(t, c, 2); u.HP != 100 || u.Shield != 3 || len(contractFacts(second, w.FactEffectDOTAttempt)) != 1 {
		t.Fatal(u, second)
	}
	third := contractStep(t, c, b.Round{ID: "expiry", Number: 3})
	if u := contractUnit(t, c, 2); u.HP != 93 || u.Shield != 0 || len(contractFacts(third, w.FactEffectExpired)) != 1 {
		t.Fatal(u, third)
	}
	fourth := contractStep(t, c, b.Round{ID: "done", Number: 4})
	if contractUnit(t, c, 2).HP != 93 || len(contractFacts(fourth, w.FactEffectDOTAttempt)) != 0 {
		t.Fatal("extra DOT tick", fourth)
	}
}
func TestCampaignRuntimeEffectsSilenceAndFrozenPayload(t *testing.T) {
	c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV2}, contractEffects(), contractCharges())
	payload := b.CastEffects{Line: contractCast().Line, Statuses: []w.StatusIntent{{ID: 3, Source: 1, Target: 3, Kind: w.EffectDOT, Amount: 4, Rounds: 2}}}
	first := contractStep(t, c, b.Round{ID: "paid", Number: 1, Casts: []w.Order{contractCast()}, CastEffects: []b.CastEffects{payload}, Statuses: []w.StatusIntent{{ID: 1, Source: 2, Target: 1, Kind: w.EffectSilence, Rounds: 1}}})
	before := c.Units()
	bad := contractCast()
	bad.Source, bad.Target = 3, 1
	if _, err := c.Step(t.Context(), b.Round{ID: "bad-line", Number: 2, Casts: []w.Order{bad}}); err == nil {
		t.Fatal("cancelled paid line reused by different source")
	}
	if _, err := c.Step(t.Context(), b.Round{ID: "bad-silence", Number: 2, Casts: []w.Order{contractCast()}}); err == nil {
		t.Fatal("silenced cast started")
	}
	if !reflect.DeepEqual(before, c.Units()) {
		t.Fatal("rejected candidate leaked")
	}
	contractCharge(t, c, 1, 2)
	second := contractStep(t, c, b.Round{ID: "cancel", Number: 2})
	if !reflect.DeepEqual(second.Cancelled, first.Started) || len(second.Released) != 0 || len(second.CancelledEffects) != 1 {
		t.Fatal(second)
	}
	third := contractStep(t, c, b.Round{ID: "new-cast", Number: 3, Casts: []w.Order{contractCast()}, CastEffects: []b.CastEffects{payload}})
	payload.Statuses[0].Target = 2
	third.StartedEffects[0].Statuses[0].Amount = 99
	fourth := contractStep(t, c, b.Round{ID: "release", Number: 4})
	if len(fourth.ReleasedEffects) != 1 || fourth.ReleasedEffects[0].Statuses[0].Target != 3 || fourth.ReleasedEffects[0].Statuses[0].Amount != 4 {
		t.Fatal("payload changed", fourth)
	}
	contractCharge(t, c, 1, 1)
}
func TestCampaignRuntimeEffectsFeedbackAndBoundedChain(t *testing.T) {
	us := contractEffects()
	us[0].HP, us[0].Power, us[0].VampBP, us[0].ReflectBP = 50, 20, 5000, 2500
	us[1].Counter, us[1].VampBP, us[1].ReflectBP = 4, 5000, 5000
	c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV2}, us, contractCharges())
	out := contractStep(t, c, b.Round{ID: "feedback", Number: 1, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}, Chains: []w.Chain{{Line: 1, Targets: []w.UnitID{3}, RateBP: 5000}}})
	if contractUnit(t, c, 1).HP != 46 || contractUnit(t, c, 2).HP != 81 || contractUnit(t, c, 3).HP != 90 {
		t.Fatal(out)
	}
	if len(contractFacts(out, w.FactChainAttempt)) != 1 || len(contractFacts(out, w.FactReflectAttempt)) != 2 || len(contractFacts(out, w.FactVampAttempt)) != 2 {
		t.Fatal("recursive or missing feedback", out)
	}
	us = contractEffects()
	us[0].HP, us[0].Power, us[0].VampBP = 5, 5, 10000
	us[1].ReflectBP = 10000
	c2 := contractNew(t, b.Config{CombatProfile: w.SkillCombatV2}, us, contractCharges())
	dead := contractStep(t, c2, b.Round{ID: "death", Number: 1, Orders: []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}})
	if contractUnit(t, c2, 1).HP != 0 || len(contractFacts(dead, w.FactVampSuppressed)) != 1 {
		t.Fatal("vamp resurrected", dead)
	}
}
func TestCampaignRuntimeEffectsWorkersAndOriginalBefore(t *testing.T) {
	play := func(workers int) ([]b.Result, []w.Unit) {
		c := contractNew(t, b.Config{Workers: workers, CombatProfile: w.SkillCombatV2}, contractEffects(), contractCharges())
		var out []b.Result
		out = append(out, contractStep(t, c, b.Round{ID: "effects-a", Number: 1, Casts: []w.Order{contractCast()}, Statuses: []w.StatusIntent{{ID: 1, Source: 1, Target: 2, Kind: w.EffectDOT, Amount: 3, Rounds: 3}, {ID: 2, Source: 1, Target: 1, Kind: w.EffectShield, Amount: 11, Rounds: 2}}}))
		out = append(out, contractStep(t, c, b.Round{ID: "effects-b", Number: 2}))
		return out, c.Units()
	}
	a, current := play(1)
	z, _ := play(4)
	if !reflect.DeepEqual(a, z) {
		t.Fatal("worker-dependent effects")
	}
	original := slices.Clone(current)
	seen := map[w.UnitID]b.OwnerCommit{}
	c := contractNew(t, b.Config{CombatProfile: w.SkillCombatV2, Commit: func(_ context.Context, change b.OwnerCommit) error {
		seen[change.Before.ID] = change
		change.Outcome.Facts = nil
		return nil
	}}, current, contractCharges())
	n, _ := c.NextRound()
	out := contractStep(t, c, b.Round{ID: "fresh-effects", Number: n})
	if len(out.Released) != 0 || len(seen) != 3 {
		t.Fatal("old cast restored or missing commit")
	}
	for _, u := range original {
		if seen[u.ID].Before != u {
			t.Fatal("rebased Before used for business CAS")
		}
	}
	firstAfter := maps.Clone(seen)
	contractStep(t, c, b.Round{ID: "next-effects", Number: n + 1})
	for id, commit := range seen {
		if commit.Before != firstAfter[id].Outcome.Unit {
			t.Fatal("second Before is not last committed result")
		}
	}
	if !bytes.Equal([]byte(current[1].EffectsState), []byte(original[1].EffectsState)) {
		t.Fatal("input state mutated")
	}
}
