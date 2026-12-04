package skillbattle_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

func TestMemoryCandidateCampaignSecondPaymentFailureOracle(t *testing.T) {
	for _, memory := range []bool{false, true} {
		for _, profile := range []string{"", w.SkillCombatV2} {
			for _, pending := range []bool{false, true} {
				t.Run(fmt.Sprintf("memory_%v/%s/pending_%v", memory, profile, pending), func(t *testing.T) {
					factory := b.New
					if memory {
						factory = b.NewWithMemoryCandidates
					}
					units := contractUnits()
					if profile == w.SkillCombatV2 {
						units = contractEffects()
					}
					program := contractProgram(t)
					var actualCommits, oracleCommits []b.OwnerCommit
					config := func(to *[]b.OwnerCommit) b.Config {
						return b.Config{Program: program, Workers: 2, CombatProfile: profile, Commit: func(_ context.Context, c b.OwnerCommit) error { c.BattleID = ""; *to = append(*to, c); return nil }}
					}
					charges := map[w.UnitID]int64{1: 2, 2: 0, 3: 2}
					actual, err := factory(config(&actualCommits), units, charges)
					if err != nil {
						t.Fatal(err)
					}
					defer actual.Close()
					oracle, err := factory(config(&oracleCommits), units, charges)
					if err != nil {
						t.Fatal(err)
					}
					defer oracle.Close()
					round := uint64(1)
					if pending {
						input := b.Round{ID: "prior-paid", Number: 1, Casts: []w.Order{{Line: b.VolleyLine | 3, Slot: 1, Phase: w.Intercept, Source: 3, Target: 1}}}
						if profile == w.SkillCombatV2 {
							input.CastEffects = []b.CastEffects{{Line: b.VolleyLine | 3, Statuses: []w.StatusIntent{{ID: 7, Source: 3, Target: 1, Kind: w.EffectDOT, Amount: 2, Rounds: 2}}}}
						}
						a, ae := actual.Step(t.Context(), input)
						o, oe := oracle.Step(t.Context(), input)
						if ae != nil || oe != nil || !reflect.DeepEqual(a, o) {
							t.Fatal("initial pending differs", ae, oe)
						}
						round = 2
					}
					before := actual.Units()
					beforeCommits := len(actualCommits)
					balances := map[w.UnitID]int64{}
					for id := range charges {
						balances[id], _ = actual.Charge(id)
					}
					first := w.Order{Line: b.VolleyLine | 10, Slot: 1, Phase: w.Intercept, Source: 1, Target: 2}
					second := w.Order{Line: b.VolleyLine | 11, Slot: 1, Phase: w.Intercept, Source: 2, Target: 1}
					if _, err = actual.Step(t.Context(), b.Round{ID: "retry", Number: round, Casts: []w.Order{second, first}}); !errors.Is(err, skill.ErrInsufficientResource) || errors.Is(err, b.ErrFenced) {
						t.Fatal("wrong candidate failure", err)
					}
					if len(actualCommits) != beforeCommits || !reflect.DeepEqual(before, actual.Units()) {
						t.Fatal("failed preparation published units or committed")
					}
					next, err := actual.NextRound()
					if err != nil || next != round {
						t.Fatal("failed preparation advanced/fenced", next, err)
					}
					for id, want := range balances {
						got, ok := actual.Charge(id)
						if !ok || got != want {
							t.Fatal("failed private fee escaped", id)
						}
					}
					for _, input := range []b.Round{{ID: "retry", Number: round, Casts: []w.Order{first}}, {ID: "release", Number: round + 1}} {
						a, ae := actual.Step(t.Context(), input)
						o, oe := oracle.Step(t.Context(), input)
						if ae != nil || oe != nil || !reflect.DeepEqual(a, o) || !reflect.DeepEqual(actualCommits, oracleCommits) || !reflect.DeepEqual(actual.Units(), oracle.Units()) {
							t.Fatalf("retry differs from clean oracle at round %d: %v / %v", input.Number, ae, oe)
						}
					}
				})
			}
		}
	}
}
