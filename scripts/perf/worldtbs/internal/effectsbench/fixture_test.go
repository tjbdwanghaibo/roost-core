//go:build worldtbsperf

package effectsbench

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func TestBaseUnitsAndPlan(t *testing.T) {
	for _, shape := range []string{"ring", "pairs", "star"} {
		t.Run(shape, func(t *testing.T) {
			u, err := BaseUnits(shape, 16)
			if err != nil {
				t.Fatal(err)
			}
			p, err := Plan(shape, u, "fixture", 1)
			if err != nil {
				t.Fatal(err)
			}
			orders := 16
			if shape == "star" {
				orders--
			}
			if len(p.Members) != 16 || len(p.Orders) != orders || p.CombatSeed != Seed || p.CombatProfile != worldtbs.SkillCombatV2 {
				t.Fatalf("bad plan: %+v", p)
			}
			for i, unit := range u {
				if unit.ID != worldtbs.UnitID(i+1) || unit.Zone != worldtbs.ZoneID(i%16+1) || unit.Round != 0 || unit.EffectsState != "" || unit.HP != worldtbs.MaxStat-1_000_000 || unit.MaxHP != worldtbs.MaxStat || unit.City || unit.Power != 1000 || unit.Counter != 100 || unit.Actions != 1 || unit.DamageType != combat.DamageTypePhysical || unit.Armor != 100 || unit.Penetration != 40 || unit.CriticalChanceBP != 5000 || unit.CriticalMultiplierBP != 15000 || unit.VampBP != 2500 || unit.ReflectBP != 1000 {
					t.Fatalf("bad base owner: %+v", unit)
				}
				if err := worldtbs.ValidateUnit(unit); err != nil {
					t.Fatal(err)
				}
			}
			for i, o := range p.Orders {
				target := (i + 1) % len(u)
				if shape == "pairs" {
					target = i ^ 1
				}
				if shape == "star" {
					target = len(u) - 1
				}
				if o.Source != u[i].ID || o.Target != u[target].ID || o.Line != uint64(u[i].ID) || o.Slot != 1 || o.Phase != worldtbs.Clash {
					t.Fatalf("bad order: %+v", o)
				}
			}
			p.Members[0].Zone = 99
			p2, err := Plan(shape, u, "fixture", 1)
			if err != nil {
				t.Fatal(err)
			}
			if p2.Members[0].Zone != 1 || u[0].Zone != 1 {
				t.Fatal("mutable alias")
			}
		})
	}
}

func TestFixtureGuards(t *testing.T) {
	for _, n := range []int{-2, 0, 1, 3, 4098} {
		if _, err := BaseUnits("ring", n); err == nil {
			t.Fatalf("accepted n=%d", n)
		}
	}
	if _, err := BaseUnits("unknown", 2); err == nil {
		t.Fatal("accepted shape")
	}
	u, _ := BaseUnits("pairs", 2)
	for _, states := range []int{-1, 17} {
		if _, err := StatusIntents(u, states, nil); err == nil {
			t.Fatal("accepted density")
		}
	}
	if _, err := StatusIntents(u, 2, nil); err == nil {
		t.Fatal("accepted absent hostile callback")
	}
	if _, _, err := Seeded(nil, "ring", 2, 0); err == nil {
		t.Fatal("accepted nil context")
	}
	if _, err := Plan("pairs", u, "bad/id", 1); err == nil {
		t.Fatal("accepted bad ID")
	}
	if _, err := Plan("pairs", u, "bad-round", 2); err == nil {
		t.Fatal("accepted v2 skipped round")
	}
}

func TestStatusIntentsAmountsAndCounts(t *testing.T) {
	u, _ := BaseUnits("pairs", 4)
	for states := 0; states <= 16; states++ {
		intents, err := StatusIntents(u, states, func(unit worldtbs.Unit) worldtbs.UnitID { return worldtbs.UnitID(10 + 3 - unit.Faction) })
		if err != nil || len(intents) != len(u)*states {
			t.Fatalf("density %d: %d %v", states, len(intents), err)
		}
		ids := map[uint64]bool{}
		for i, s := range intents {
			j := i % states
			kind, amount := worldtbs.EffectShield, int64(8)
			if j%3 == 1 {
				kind, amount = worldtbs.EffectDOT, 7
			}
			if j%3 == 2 {
				kind, amount = worldtbs.EffectSilence, 0
			}
			if ids[s.ID] || s.ID == 0 || s.Kind != kind || s.Amount != amount || s.Rounds != 1024 || s.DamageType != combat.DamageTypeTrue || s.Target != u[i/states].ID {
				t.Fatalf("bad intent %+v", s)
			}
			ids[s.ID] = true
			if kind == worldtbs.EffectShield && s.Source != s.Target {
				t.Fatal("shield not self sourced")
			}
			if kind != worldtbs.EffectShield && s.Source != worldtbs.UnitID(10+3-u[i/states].Faction) {
				t.Fatal("hostile callback not used")
			}
		}
	}
}

func TestSeededUsesPublicEngineRoundOne(t *testing.T) {
	for _, states := range []int{0, 1, 8, 16} {
		t.Run(fmt.Sprint(states), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			u, p, err := Seeded(ctx, "ring", 4, states)
			if err != nil {
				t.Fatal(err)
			}
			if len(u) != 4 || len(p.Members) != 4 || p.ID != "effects-bench" || p.Round != 2 || len(p.Statuses) != 0 {
				t.Fatal("bad seeded plan")
			}
			for _, unit := range u {
				if unit.ID > 4 || unit.Round != 1 {
					t.Fatal("external caster leaked or round incorrect")
				}
				if err := worldtbs.ValidateUnit(unit); err != nil {
					t.Fatal(err)
				}
				if states == 0 {
					if unit.EffectsState != "" {
						t.Fatal("unexpected state")
					}
					continue
				}
				// Read-only evidence, never used to synthesize an EffectsState.
				var parsed struct {
					Extras []struct {
						Kind    string `json:"k"`
						Amount  int64  `json:"a"`
						Balance int64  `json:"b"`
					} `json:"extras"`
				}
				if err := json.Unmarshal([]byte(unit.EffectsState), &parsed); err != nil {
					t.Fatal(err)
				}
				if len(parsed.Extras) != states {
					t.Fatalf("want %d states, got %d", states, len(parsed.Extras))
				}
				var shields int64
				for j, extra := range parsed.Extras {
					kind, amount := worldtbs.EffectShield, int64(8)
					if j%3 == 1 {
						kind, amount = worldtbs.EffectDOT, 7
					}
					if j%3 == 2 {
						kind, amount = worldtbs.EffectSilence, 0
					}
					if extra.Kind != kind || extra.Amount != amount {
						t.Fatalf("bad persisted extra %+v", extra)
					}
					if kind == worldtbs.EffectShield {
						shields += 8
						if extra.Balance != 8 {
							t.Fatal("shield balance")
						}
					}
				}
				if unit.Shield != shields {
					t.Fatal("aggregate shield mismatch")
				}
			}
		})
	}
}

func TestSeededBlockBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	u, p, err := Seeded(ctx, "pairs", 258, 16)
	if err != nil {
		t.Fatal(err)
	}
	if len(u) != 258 || len(p.Members) != 258 {
		t.Fatal("bootstrap casters leaked")
	}
	for i, unit := range u {
		if unit.ID != worldtbs.UnitID(i+1) || unit.Round != 1 {
			t.Fatal("lost block boundary owner")
		}
		if err := worldtbs.ValidateUnit(unit); err != nil {
			t.Fatal(err)
		}
	}
}

func fixtureRun(t *testing.T, u []worldtbs.Unit, p worldtbs.Plan, c int) (*worldtbs.MemoryStore, []worldtbs.Outcome) {
	t.Helper()
	s, err := worldtbs.NewMemoryStore(u)
	if err != nil {
		t.Fatal(err)
	}
	e, err := worldtbs.NewEngine(worldtbs.Config{ZoneWorkers: 2, ComputeWorkers: c, MaxActive: 1, MaxAttempts: 1, CombatProfile: worldtbs.SkillCombatV2}, s)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := e.Submit(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(s, p, out); err != nil {
		t.Fatal(err)
	}
	return s, out
}

func TestDeterministicAcrossComputeCounts(t *testing.T) {
	for _, shape := range []string{"ring", "pairs", "star"} {
		for _, states := range []int{0, 8, 16} {
			t.Run(fmt.Sprintf("%s-%d", shape, states), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				u, p, err := Seeded(ctx, shape, 4, states)
				if err != nil {
					t.Fatal(err)
				}
				_, a := fixtureRun(t, u, p, 1)
				_, b := fixtureRun(t, u, p, 2)
				da, err := Digest(a)
				if err != nil {
					t.Fatal(err)
				}
				db, err := Digest(b)
				if err != nil {
					t.Fatal(err)
				}
				if da != db || !reflect.DeepEqual(a, b) {
					t.Fatal("worker-dependent receipts")
				}
				if len(a) != 4 {
					t.Fatal("owner count")
				}
				for _, out := range a {
					if out.Unit.HP <= 0 || out.Unit.Round != 2 {
						t.Fatal("fixture died or wrong round")
					}
				}
			})
		}
	}
}

func TestCheckRejectsAlteredReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	u, p, err := Seeded(ctx, "pairs", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	s, out := fixtureRun(t, u, p, 1)
	out[0].Unit.HP--
	if err := Check(s, p, out); err == nil {
		t.Fatal("accepted altered receipt")
	}
}
