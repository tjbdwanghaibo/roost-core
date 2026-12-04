package skillbattle_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

func TestMemoryCandidateCampaignFullResultOracle(t *testing.T) {
	for _, profile := range []string{"", w.SkillCombatV1, w.SkillCombatV2} {
		t.Run(profile, func(t *testing.T) {
			units := contractUnits()
			for i := range units {
				units[i].HP = 10000
				if profile == w.SkillCombatV2 {
					units[i].MaxHP = 10000
				}
			}
			p := contractProgram(t)
			charges := map[w.UnitID]int64{1: 1000, 2: 1000, 3: 1000}
			var oldCommits, newCommits []b.OwnerCommit
			config := func(to *[]b.OwnerCommit) b.Config {
				return b.Config{Program: p, Workers: 2, CombatProfile: profile, Commit: func(_ context.Context, c b.OwnerCommit) error { c.BattleID = ""; *to = append(*to, c); return nil }}
			}
			old, err := b.New(config(&oldCommits), units, charges)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			memory, err := b.NewWithMemoryCandidates(config(&newCommits), units, charges)
			if err != nil {
				t.Fatal(err)
			}
			defer memory.Close()
			for round := uint64(1); round <= 20; round++ {
				input := b.Round{ID: fmt.Sprintf("oracle-%d", round), Number: round}
				if round%2 == 1 {
					input.Casts = []w.Order{contractCast()}
				}
				if round == 8 {
					input.Withdrawn = []w.UnitID{1}
				}
				if profile == w.SkillCombatV2 && round == 1 {
					input.Statuses = []w.StatusIntent{{ID: 11, Source: 1, Target: 2, Kind: w.EffectDOT, Amount: 3, Rounds: 2}}
					input.CastEffects = []b.CastEffects{{Line: contractCast().Line, Statuses: []w.StatusIntent{{ID: 12, Source: 1, Target: 1, Kind: w.EffectShield, Amount: 5, Rounds: 2}}}}
				}
				left, le := old.Step(t.Context(), input)
				right, re := memory.Step(t.Context(), input)
				if le != nil || re != nil || !reflect.DeepEqual(left, right) {
					t.Fatalf("round %d result mismatch: %v / %v", round, le, re)
				}
				if !reflect.DeepEqual(oldCommits, newCommits) || !reflect.DeepEqual(old.Units(), memory.Units()) {
					t.Fatalf("round %d commit/state mismatch", round)
				}
				for id := range charges {
					a, ok := old.Charge(id)
					c, found := memory.Charge(id)
					if !ok || !found || a != c {
						t.Fatal("charge mismatch", id)
					}
				}
				a, ae := old.NextRound()
				c, ce := memory.NextRound()
				if ae != nil || ce != nil || a != c {
					t.Fatal("next round mismatch")
				}
			}
		})
	}
}
