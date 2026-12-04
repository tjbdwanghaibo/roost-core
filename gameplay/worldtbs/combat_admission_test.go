package worldtbs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

const (
	combatAdmissionSeedA = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	combatAdmissionSeedB = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

func combatAdmissionPlan() ([]Unit, Plan) {
	us, p := enginePair()
	p.ID = "combat-admission"
	p.CombatProfile = SkillCombatV1
	return us, p
}

func combatAdmissionConfig(fn Compute) Config {
	c := engineConfig(fn)
	c.CombatProfile = SkillCombatV1
	c.RuleID = ""
	if fn != nil {
		c.RuleID = DefaultCombatRuleID
	}
	return c
}

func combatAdmissionRoster(us []Unit) map[UnitID]Unit {
	r := make(map[UnitID]Unit, len(us))
	for _, u := range us {
		r[u.ID] = u
	}
	return r
}

func combatAdmissionNormalize(t *testing.T, p Plan) Plan {
	t.Helper()
	q, err := NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// These are literal old JSON bytes, not expected values marshaled through the
// current structs. Field order and the populated example were checked against
// 59bd1ad8:gameplay/worldtbs/{types.go,store_test.go}. This is a JSON/digest
// compatibility fixture, not a claim to be a pre-integration checkpoint file.
// This historical digest exists only to freeze wire bytes. The runtime no
// longer serializes or hashes a plan on admission; it compares full identity.
func planDigest(p Plan) ([sha256.Size]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func TestCombatAdmissionLegacyJSONBytes(t *testing.T) {
	const zeroUnit = `{"ID":0,"Zone":0,"Epoch":0,"Round":0,"HP":0,"Shield":0,"Power":0,"Faction":0,"City":false,"Actions":0,"Counter":0}`
	const oldUnit = `{"ID":2,"Zone":2,"Epoch":3,"Round":0,"HP":8,"Shield":2,"Power":0,"Faction":2,"City":false,"Actions":0,"Counter":3}`
	const zeroPlan = `{"RuleID":"","ID":"","Round":0,"Members":null,"Orders":null}`
	const oldPlan = `{"RuleID":"custom.v1","ID":"first","Round":7,"Members":[{"ID":1,"Zone":1,"Epoch":1,"MoveTo":0},{"ID":2,"Zone":2,"Epoch":3,"MoveTo":4},{"ID":3,"Zone":3,"Epoch":1,"MoveTo":0}],"Orders":[{"Line":27,"Slot":1,"Phase":2,"Source":1,"Target":2}]}`
	const oldOutcome = `{"Unit":{"ID":2,"Zone":4,"Epoch":4,"Round":7,"HP":3,"Shield":0,"Power":0,"Faction":2,"City":false,"Actions":0,"Counter":3},"Facts":[{"Round":7,"Unit":2,"Phase":2,"Kind":"shield","Source":1,"Line":27,"Amount":2},{"Round":7,"Unit":2,"Phase":2,"Kind":"damage","Source":1,"Line":27,"Amount":5}]}`
	us, p, _, defender := ledgerFixture()
	p = combatAdmissionNormalize(t, p)
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"zero_unit", Unit{}, zeroUnit},
		{"populated_unit", us[1], oldUnit},
		{"zero_plan", Plan{}, zeroPlan},
		{"normalized_plan", p, oldPlan},
		{"outcome", defender, oldOutcome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, []byte(tc.want)) {
				t.Fatalf("legacy bytes changed:\n got %s\nwant %s", got, tc.want)
			}
		})
	}
	var restored Unit
	if err := json.Unmarshal([]byte(oldUnit), &restored); err != nil || restored != us[1] {
		t.Fatalf("old unit did not decode with zero combat attributes: %+v, %v", restored, err)
	}
	var restoredPlan Plan
	if err := json.Unmarshal([]byte(oldPlan), &restoredPlan); err != nil || !reflect.DeepEqual(restoredPlan, p) {
		t.Fatalf("old plan did not decode unchanged: %+v, %v", restoredPlan, err)
	}
	gotHash, err := planDigest(p)
	if err != nil || gotHash != sha256.Sum256([]byte(oldPlan)) {
		t.Fatalf("legacy sealed-plan digest changed: %x, %v", gotHash, err)
	}
}

func TestCombatAdmissionProfileAndSeedEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, profile, seed string
		valid               bool
	}{
		{"legacy", "", "", true},
		{"armor_only", SkillCombatV1, "", true},
		{"lowercase_hex", SkillCombatV1, combatAdmissionSeedA, true},
		{"zero_seed_is_explicit", SkillCombatV1, strings.Repeat("0", 64), true},
		{"all_f", SkillCombatV1, combatAdmissionSeedB, true},
		{"legacy_seed", "", combatAdmissionSeedA, false},
		{"unknown_profile", "skill.combat.future", "", false},
		{"profile_case", "Skill.combat.v1", "", false},
		{"profile_space", SkillCombatV1 + " ", "", false},
		{"short", SkillCombatV1, combatAdmissionSeedA[:63], false},
		{"long", SkillCombatV1, combatAdmissionSeedA + "0", false},
		{"uppercase", SkillCombatV1, strings.ToUpper(combatAdmissionSeedA), false},
		{"nonhex", SkillCombatV1, "g" + combatAdmissionSeedA[1:], false},
		{"space", SkillCombatV1, " " + combatAdmissionSeedA[1:], false},
		{"newline", SkillCombatV1, combatAdmissionSeedA[:63] + "\n", false},
		{"nul", SkillCombatV1, "\x00" + combatAdmissionSeedA[1:], false},
		{"unicode", SkillCombatV1, strings.Repeat("０", 64), false},
		{"hex_prefix", SkillCombatV1, "0x" + combatAdmissionSeedA, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateCombatProfile(tc.profile, tc.seed); (err == nil) != tc.valid {
				t.Fatalf("valid=%t, err=%v", tc.valid, err)
			}
			us, p := combatAdmissionPlan()
			p.CombatProfile, p.CombatSeed = tc.profile, tc.seed
			q, err := NormalizePlan(p)
			if (err == nil) != tc.valid {
				t.Fatalf("NormalizePlan valid=%t, err=%v", tc.valid, err)
			}
			if err := ValidateRoster(p, combatAdmissionRoster(us)); (err == nil) != tc.valid {
				t.Fatalf("ValidateRoster valid=%t, err=%v", tc.valid, err)
			}
			if tc.valid && (q.CombatProfile != tc.profile || q.CombatSeed != tc.seed) {
				t.Fatal("normalization replaced, synthesized or dropped the sealed combat selector")
			}
		})
	}
}

func TestCombatAdmissionUnitAttributeBounds(t *testing.T) {
	fields := []struct {
		name string
		set  func(*Unit, int64)
		max  int64
	}{
		{"hp", func(u *Unit, n int64) { u.HP = n }, MaxStat},
		{"shield", func(u *Unit, n int64) { u.Shield = n }, MaxStat},
		{"power", func(u *Unit, n int64) { u.Power = n }, MaxStat},
		{"counter", func(u *Unit, n int64) { u.Counter = n }, MaxStat},
		{"armor", func(u *Unit, n int64) { u.Armor = n }, MaxStat},
		{"magic_resistance", func(u *Unit, n int64) { u.MagicResistance = n }, MaxStat},
		{"penetration", func(u *Unit, n int64) { u.Penetration = n }, MaxStat},
		{"critical_multiplier", func(u *Unit, n int64) { u.CriticalMultiplierBP = n }, MaxStat},
		{"critical_chance", func(u *Unit, n int64) { u.CriticalChanceBP = n }, 10000},
	}
	check := func(t *testing.T, u Unit, valid bool) {
		t.Helper()
		p := enginePlan("attribute-bounds", []Unit{u}) // Include idle units, not only order endpoints.
		p.CombatProfile, p.CombatSeed = SkillCombatV1, combatAdmissionSeedA
		if err := ValidateUnit(u); (err == nil) != valid {
			t.Fatalf("ValidateUnit valid=%t: %+v, %v", valid, u, err)
		}
		if err := ValidateRoster(p, map[UnitID]Unit{u.ID: u}); (err == nil) != valid {
			t.Fatalf("ValidateRoster valid=%t: %+v, %v", valid, u, err)
		}
		if _, err := NewMemoryStore([]Unit{u}); (err == nil) != valid {
			t.Fatalf("memory genesis valid=%t: %v", valid, err)
		}
	}
	for _, field := range fields {
		for _, n := range []int64{0, field.max, -1, field.max + 1, math.MinInt64, math.MaxInt64} {
			t.Run(fmt.Sprintf("%s/%d", field.name, n), func(t *testing.T) {
				u := engineUnit(1, 1, 1)
				field.set(&u, n)
				check(t, u, n >= 0 && n <= field.max)
			})
		}
	}
	for _, n := range []combat.DamageType{0, 1, 2, 3, 255, 65535} {
		t.Run(fmt.Sprintf("damage_type/%d", n), func(t *testing.T) {
			u := engineUnit(1, 1, 1)
			u.DamageType = n
			check(t, u, n <= 2)
		})
	}
}

func TestCombatAdmissionLegacyNeverSilentlyIgnoresAttributes(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Unit)
	}{
		{"physical", func(u *Unit) { u.DamageType = combat.DamageTypePhysical }},
		{"magical", func(u *Unit) { u.DamageType = combat.DamageTypeMagical }},
		{"armor", func(u *Unit) { u.Armor = 1 }},
		{"magic_resistance", func(u *Unit) { u.MagicResistance = 1 }},
		{"penetration", func(u *Unit) { u.Penetration = 1 }},
		{"critical_chance", func(u *Unit) { u.CriticalChanceBP = 1 }},
		{"critical_multiplier", func(u *Unit) { u.CriticalMultiplierBP = 1 }},
	} {
		for _, backend := range []string{"memory"} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				u := engineUnit(1, 1, 1)
				tc.set(&u)
				us := []Unit{u}
				p := enginePlan("legacy-attributes", us)
				s, err := NewMemoryStore(us)
				if err != nil {
					t.Fatal(err)
				}
				if err := ValidateRoster(p, combatAdmissionRoster(us)); err == nil {
					t.Fatal("legacy roster silently ignored a nonzero attribute")
				}
				if _, err := s.Begin(p); err == nil {
					t.Fatal("legacy ledger admitted a nonzero attribute")
				}
				if len(s.PendingPlansForTest()) != 0 {
					t.Fatal("failed roster reserved a plan")
				}
				if got, ok := s.Lookup(u.ID); !ok || got != u {
					t.Fatal("rejected admission changed the snapshot", got)
				}
				p.CombatProfile = SkillCombatV1
				if u.CriticalChanceBP > 0 {
					p.CombatSeed = combatAdmissionSeedA
				}
				if _, err := s.Begin(p); err != nil {
					t.Fatal("rejected input retained a reservation or poisoned its ID:", err)
				}
			})
		}
	}
}

func TestCombatAdmissionSeedRequirementUsesWholeRoster(t *testing.T) {
	for _, role := range []string{"attacker", "target", "idle"} {
		for _, chance := range []int64{0, 1, 9999, 10000} {
			for _, seed := range []string{"", combatAdmissionSeedA} {
				t.Run(fmt.Sprintf("%s/chance_%d/seed_%t", role, chance, seed != ""), func(t *testing.T) {
					us, p := combatAdmissionPlan()
					i := 0
					if role == "target" {
						i = 1
					}
					if role == "idle" {
						us = append(us, engineUnit(3, 3, 3))
						p.Members = append(p.Members, Member{ID: 3, Zone: 3, Epoch: 1})
						i = 2
					}
					us[i].CriticalChanceBP = chance
					p.CombatSeed = seed
					// Encoding alone cannot know whether the roster requires a seed.
					if err := ValidateCombatProfile(p.CombatProfile, p.CombatSeed); err != nil {
						t.Fatal(err)
					}
					r := combatAdmissionRoster(us)
					before := maps.Clone(r)
					valid := chance == 0 || seed != ""
					if err := ValidateRoster(p, r); (err == nil) != valid {
						t.Fatalf("valid=%t: %v", valid, err)
					}
					if !maps.Equal(r, before) {
						t.Fatal("validation mutated the frozen roster")
					}
					s := engineStore(t, us)
					if _, err := s.Begin(p); (err == nil) != valid {
						t.Fatalf("Begin valid=%t: %v", valid, err)
					}
					if !valid {
						if len(s.PendingPlansForTest()) != 0 {
							t.Fatal("missing seed consumed admission")
						}
						p.CombatSeed = combatAdmissionSeedA
						if _, err := s.Begin(p); err != nil {
							t.Fatal("corrected seed could not claim the same ID:", err)
						}
					}
				})
			}
		}
	}
}

func TestCombatAdmissionCriticalBoundaryRunsUseRosterSeedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chance int64
		seed   string
		valid  bool
	}{
		{"zero_without_seed", 0, "", true},
		{"zero_with_seed", 0, combatAdmissionSeedA, true},
		{"one_basis_point_with_seed", 1, combatAdmissionSeedA, true},
		{"always_without_seed", 10000, "", false},
		{"always_with_seed", 10000, combatAdmissionSeedA, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, p := combatAdmissionPlan()
			us[0].DamageType = combat.DamageTypePhysical
			us[0].Penetration = 3
			us[0].CriticalChanceBP = tc.chance
			us[0].CriticalMultiplierBP = 18000
			us[1].Armor = 7
			p.CombatSeed = tc.seed
			s := engineStore(t, us)
			e := engineStart(t, combatAdmissionConfig(nil), s)
			r, err := e.Submit(context.Background(), p)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
			if !tc.valid {
				if r != nil || len(s.PendingPlansForTest()) != 0 {
					t.Fatal("guaranteed critical bypassed the positive-chance seed requirement")
				}
				// The rejection is not allowed to poison the ID or active slot.
				p.CombatSeed = combatAdmissionSeedA
				r = engineSubmit(t, e, p)
			}
			rows, err := engineWait(t, r)
			if err != nil || len(rows) != len(us) {
				t.Fatal("valid sealed combat did not complete", rows, err)
			}
			for _, row := range rows {
				original, ok := combatAdmissionRoster(us)[row.Unit.ID]
				if !ok {
					t.Fatal("unexpected receipt", row)
				}
				// Numerical critical outcomes are covered by the combat suite;
				// admission/recovery must preserve every immutable Unit field.
				original.Round = p.Round
				original.HP, original.Shield = row.Unit.HP, row.Unit.Shield
				if row.Unit != original {
					t.Fatal("run changed immutable attributes", row.Unit, original)
				}
			}
			if persisted, done := s.Results(p.ID); done || len(persisted) != 0 {
				t.Fatal("successful run retained execution state", persisted, done)
			}
			changed := p
			changed.CombatSeed = combatAdmissionSeedB
			if _, err := e.Submit(context.Background(), changed); err == nil {
				t.Fatal("completed plan accepted a different sealed seed")
			}
			if replayed, err := engineWait(t, r); err != nil || !reflect.DeepEqual(replayed, rows) {
				t.Fatal("completed replay changed accepted outcomes", replayed, err)
			}
		})
	}
}

func TestCombatAdmissionConfigRuleBinding(t *testing.T) {
	for _, tc := range []struct {
		name, profile, rule, wantRule string
		custom, valid                 bool
	}{
		{"legacy_implicit", "", "", DefaultRuleID, false, true},
		{"combat_implicit", SkillCombatV1, "", DefaultCombatRuleID, false, true},
		{"combat_explicit", SkillCombatV1, DefaultCombatRuleID, DefaultCombatRuleID, false, true},
		{"combat_old_rule", SkillCombatV1, DefaultRuleID, "", false, false},
		{"legacy_new_rule", "", DefaultCombatRuleID, "", false, false},
		{"unknown_profile", "skill.combat.future", "", "", false, false},
		{"builtin_cannot_claim_custom", SkillCombatV1, "custom.combat.v1", "", false, false},
		{"custom_requires_rule", SkillCombatV1, "", "", true, false},
		{"custom_old_rule", SkillCombatV1, DefaultRuleID, "", true, false},
		{"custom_legacy_new_rule", "", DefaultCombatRuleID, "", true, false},
		{"custom_invalid_rule", SkillCombatV1, "../rules", "", true, false},
		{"custom_combat", SkillCombatV1, "custom.combat.v1", "custom.combat.v1", true, true},
		{"instrumented_combat", SkillCombatV1, DefaultCombatRuleID, DefaultCombatRuleID, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, p := enginePair()
			p.Orders = nil
			p.RuleID, p.CombatProfile = tc.rule, tc.profile
			store := &engineBeginProbe{SnapshotStore: engineStore(t, us)}
			c := engineConfig(nil)
			c.CombatProfile, c.RuleID = tc.profile, tc.rule
			if tc.custom {
				c.Compute = DefaultCompute
			}
			e, err := NewEngine(c, store)
			if e != nil {
				defer e.Close()
			}
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
			if !tc.valid {
				if store.count.Load() != 0 {
					t.Fatal("invalid config touched Begin")
				}
				return
			}
			q := combatAdmissionNormalize(t, p)
			if q.RuleID != tc.wantRule || q.CombatProfile != tc.profile {
				t.Fatal("profile selected the wrong normalized rule", q)
			}
			if _, err := engineWait(t, engineSubmit(t, e, p)); err != nil {
				t.Fatal("config and plan did not agree on the default rule:", err)
			}
			if store.count.Load() != 1 {
				t.Fatal("valid plan did not reach Begin exactly once")
			}
		})
	}
}

func TestCombatAdmissionInvalidPlanNeverCallsBegin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Plan)
	}{
		{"unknown_profile", func(p *Plan) { p.CombatProfile = "skill.combat.future" }},
		{"short_seed", func(p *Plan) { p.CombatSeed = combatAdmissionSeedA[:63] }},
		{"uppercase_seed", func(p *Plan) { p.CombatSeed = strings.ToUpper(combatAdmissionSeedA) }},
		{"nonhex_seed", func(p *Plan) { p.CombatSeed = "z" + combatAdmissionSeedA[1:] }},
		{"legacy_seed", func(p *Plan) { p.CombatProfile = ""; p.CombatSeed = combatAdmissionSeedA }},
		{"old_rule_new_profile", func(p *Plan) { p.RuleID = DefaultRuleID }},
		{"wrong_profile", func(p *Plan) { p.CombatProfile = ""; p.RuleID = DefaultRuleID }},
		{"wrong_custom_rule", func(p *Plan) { p.RuleID = "different.v1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, valid := combatAdmissionPlan()
			valid.Orders = nil
			s := engineStore(t, us)
			probe := &engineBeginProbe{SnapshotStore: s}
			cfg := combatAdmissionConfig(nil)
			cfg.MaxActive = 1
			e := engineStart(t, cfg, probe)
			bad := valid
			tc.change(&bad)
			if run, err := e.Submit(context.Background(), bad); err == nil || run != nil {
				t.Fatalf("bad plan was admitted: %p, %v", run, err)
			}
			if probe.count.Load() != 0 || len(s.PendingPlansForTest()) != 0 {
				t.Fatal("bad plan reached Begin or consumed a ledger reservation")
			}
			if _, err := engineWait(t, engineSubmit(t, e, valid)); err != nil {
				t.Fatal("rejection consumed the only active slot:", err)
			}
		})
	}
}

func TestCombatAdmissionSameCustomRuleStillRequiresMatchingProfile(t *testing.T) {
	for _, profile := range []string{"", SkillCombatV1} {
		t.Run("engine_profile_"+profile, func(t *testing.T) {
			us, p := enginePair()
			p.Orders = nil
			p.RuleID = "shared.custom.v1"
			if profile == "" {
				p.CombatProfile = SkillCombatV1
			}
			// Both manifests are independently valid with this same custom
			// rule: only the explicit engine/profile binding can reject one.
			p = combatAdmissionNormalize(t, p)
			probe := &engineBeginProbe{SnapshotStore: engineStore(t, us)}
			cfg := engineConfig(DefaultCompute)
			cfg.RuleID, cfg.CombatProfile = p.RuleID, profile
			e := engineStart(t, cfg, probe)
			if run, err := e.Submit(context.Background(), p); err == nil || run != nil {
				t.Fatal("same custom rule bypassed engine/profile binding")
			}
			if probe.count.Load() != 0 {
				t.Fatal("mismatched profile reached Begin")
			}
			p.CombatProfile = profile
			if _, err := engineWait(t, engineSubmit(t, e, p)); err != nil {
				t.Fatal("matching profile did not recover the rejected admission:", err)
			}
		})
	}
}

func TestCombatAdmissionBrokenRosterNeverComputesOrCommits(t *testing.T) {
	// Snapshot attributes are obtained from Begin, unlike profile/seed syntax.
	// A broken external adapter must be rejected immediately AFTER that read,
	// before any Compute, Results or Commit, and must release engine capacity.
	for _, tc := range []struct {
		name   string
		change func(*Unit)
	}{
		{"armor", func(u *Unit) { u.Armor = -1 }},
		{"resistance", func(u *Unit) { u.MagicResistance = MaxStat + 1 }},
		{"penetration", func(u *Unit) { u.Penetration = -1 }},
		{"multiplier", func(u *Unit) { u.CriticalMultiplierBP = MaxStat + 1 }},
		{"chance", func(u *Unit) { u.CriticalChanceBP = 10001 }},
		{"type", func(u *Unit) { u.DamageType = 3 }},
		{"positive_chance_without_seed", func(u *Unit) { u.CriticalChanceBP = 10000 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, p := combatAdmissionPlan()
			s := engineStore(t, us)
			var computes, commits, results atomic.Int32
			adapter := &engineFaultStore{SnapshotStore: s}
			adapter.begin = func(Plan) (map[UnitID]Unit, error) {
				r := combatAdmissionRoster(us)
				u := r[2]
				tc.change(&u)
				r[2] = u
				return r, nil
			}
			adapter.results = func(id string) ([]Outcome, bool) { results.Add(1); return s.Results(id) }
			adapter.commit = func(id string, out Outcome) error { commits.Add(1); return s.Commit(id, out) }
			cfg := combatAdmissionConfig(func(ctx context.Context, task Task) (Hit, error) {
				computes.Add(1)
				return DefaultCompute(ctx, task)
			})
			cfg.MaxActive = 1
			e := engineStart(t, cfg, adapter)
			if run, err := e.Submit(context.Background(), p); err == nil || run != nil {
				t.Fatalf("invalid adapter snapshot admitted: %p, %v", run, err)
			}
			if computes.Load() != 0 || commits.Load() != 0 || results.Load() != 0 {
				t.Fatal("invalid roster progressed past validation")
			}
			adapter.begin = nil
			p.Orders = nil
			if _, err := engineWait(t, engineSubmit(t, e, p)); err != nil {
				t.Fatal("roster rejection stranded capacity:", err)
			}
		})
	}
}

func TestCombatAdmissionNormalizeAndIdentity(t *testing.T) {
	p, _ := rulesFixture()
	p.CombatProfile, p.CombatSeed = SkillCombatV1, combatAdmissionSeedA
	beforeMembers, beforeOrders := slices.Clone(p.Members), slices.Clone(p.Orders)
	q := combatAdmissionNormalize(t, p)
	if q.RuleID != DefaultCombatRuleID || q.CombatProfile != SkillCombatV1 || q.CombatSeed != combatAdmissionSeedA {
		t.Fatal("normalization lost sealed strings or selected the legacy rule", q)
	}
	if !slices.Equal(p.Members, beforeMembers) || !slices.Equal(p.Orders, beforeOrders) || p.RuleID != "" {
		t.Fatal("normalization changed the caller's manifest")
	}
	if &q.Members[0] == &p.Members[0] || &q.Orders[0] == &p.Orders[0] {
		t.Fatal("normalization retained caller-owned slices")
	}
	slices.Reverse(p.Members)
	slices.Reverse(p.Orders)
	p.RuleID = DefaultCombatRuleID
	permuted := combatAdmissionNormalize(t, p)
	if !sameEnginePlan(q, permuted) || !reflect.DeepEqual(q, permuted) {
		t.Fatal("permutation/default spelling changed normalized replay identity")
	}
	p.CombatSeed, p.CombatProfile = combatAdmissionSeedB, ""
	p.Members[0].MoveTo = 9
	p.Orders[0].Line = 12345
	if q.CombatSeed != combatAdmissionSeedA || q.CombatProfile != SkillCombatV1 || !reflect.DeepEqual(q, permuted) {
		t.Fatal("caller reassignment or slice mutation changed the normalized copy")
	}
	q.Members[0].MoveTo = 8
	q.Orders[0].Line = 54321
	if slices.Equal(q.Members, permuted.Members) || slices.Equal(q.Orders, permuted.Orders) {
		t.Fatal("separate normalization calls share writable slices")
	}
	base := permuted
	for _, tc := range []struct {
		name   string
		change func(*Plan)
	}{
		{"seed", func(p *Plan) { p.CombatSeed = combatAdmissionSeedB }},
		{"profile", func(p *Plan) { p.CombatProfile = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.change(&changed)
			if sameEnginePlan(base, changed) || sameEnginePlan(changed, base) {
				t.Fatal("sameEnginePlan ignored a sealed combat identity field")
			}
			a, err := planDigest(base)
			if err != nil {
				t.Fatal(err)
			}
			b, err := planDigest(changed)
			if err != nil {
				t.Fatal(err)
			}
			if a == b {
				t.Fatal("planDigest ignored a sealed combat identity field")
			}
		})
	}
	base.Orders = []Order{}
	empty := combatAdmissionNormalize(t, base)
	base.Orders = nil
	nilOrders := combatAdmissionNormalize(t, base)
	if empty.Orders != nil || !sameEnginePlan(empty, nilOrders) {
		t.Fatal("nil and empty orders changed identity")
	}
}

func TestCombatAdmissionActiveBlockedComputeIdentity(t *testing.T) {
	us, p := combatAdmissionPlan()
	p.CombatSeed = combatAdmissionSeedA
	s := engineStore(t, us)
	probe := &engineBeginProbe{SnapshotStore: s}
	entered, leave := make(chan struct{}), make(chan struct{})
	defer closeIfOpen(leave)
	cfg := combatAdmissionConfig(func(ctx context.Context, task Task) (Hit, error) {
		close(entered)
		select {
		case <-leave:
			return DefaultCompute(ctx, task)
		case <-ctx.Done():
			return Hit{}, ctx.Err()
		}
	})
	cfg.MaxActive = 1
	e := engineStart(t, cfg, probe)
	r := engineSubmit(t, e, p)
	engineReceive(t, entered)
	duplicate := p
	duplicate.RuleID = DefaultCombatRuleID
	duplicate.Members = slices.Clone(p.Members)
	slices.Reverse(duplicate.Members)
	if engineSubmit(t, e, duplicate) != r {
		t.Fatal("identical sealed seed did not share the active run")
	}
	for _, seed := range []string{combatAdmissionSeedB, ""} {
		changed := p
		changed.CombatSeed = seed
		if got, err := e.Submit(context.Background(), changed); err == nil || got != nil || errors.Is(err, ErrMaxActive) {
			t.Fatalf("active ID with changed seed was not rejected as a conflict: %p, %v", got, err)
		}
	}
	legacy := p
	legacy.CombatProfile, legacy.CombatSeed, legacy.RuleID = "", "", DefaultRuleID
	if got, err := e.Submit(context.Background(), legacy); err == nil || got != nil {
		t.Fatal("active combat plan was downgraded to legacy")
	}
	if probe.count.Load() != 1 {
		t.Fatal("active duplicate or conflict called Begin again")
	}
	if engineSubmit(t, e, p) != r {
		t.Fatal("rejected conflict displaced the original active run")
	}
	close(leave)
	if _, err := engineWait(t, r); err != nil {
		t.Fatal("rejected conflicts canceled accepted work:", err)
	}
}

func TestCombatAdmissionPreparingWindowRejectsChangedSeed(t *testing.T) {
	us, p := combatAdmissionPlan()
	p.Orders = nil
	p.CombatSeed = combatAdmissionSeedA
	s := engineStore(t, us)
	entered, leave := make(chan struct{}), make(chan struct{})
	defer closeIfOpen(leave)
	var begins atomic.Int32
	adapter := &engineFaultStore{SnapshotStore: s}
	adapter.begin = func(p Plan) (map[UnitID]Unit, error) {
		begins.Add(1)
		close(entered)
		<-leave
		return s.Begin(p)
	}
	cfg := combatAdmissionConfig(nil)
	cfg.MaxActive = 1
	e := engineStart(t, cfg, adapter)
	type submitted struct {
		run *Run
		err error
	}
	first := make(chan submitted, 1)
	go func() { r, err := e.Submit(context.Background(), p); first <- submitted{r, err} }()
	engineReceive(t, entered)
	changed := p
	changed.CombatSeed = combatAdmissionSeedB
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if r, err := e.Submit(ctx, changed); err == nil || r != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrMaxActive) {
		t.Fatalf("changed seed waited for or joined a preparing plan: %p, %v", r, err)
	}
	wait, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if _, err := e.Submit(wait, p); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("same plan did not wait for original admission:", err)
	}
	if begins.Load() != 1 {
		t.Fatal("preparing duplicate/conflict called Begin again")
	}
	close(leave)
	result := engineReceive(t, first)
	if result.err != nil {
		t.Fatal(result.err)
	}
	if _, err := engineWait(t, result.run); err != nil {
		t.Fatal("duplicate caller timeout canceled first admission:", err)
	}
}

// The returned reopen operation is a no-op for memory and a real close/open
// with nil genesis for file. Both exercise identical public store operations.
