package worldtbs

import (
	"context"
	"errors"
	"testing"
)

func TestAgendaScheduleCombatIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Plan)
	}{
		{"seed_changed", func(p *Plan) { p.CombatSeed = combatAdmissionSeedB }},
		{"seed_removed", func(p *Plan) { p.CombatSeed = "" }},
		{"profile_removed", func(p *Plan) { p.CombatProfile, p.CombatSeed = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, original := combatAdmissionPlan()
			// A custom rule is legal for both profiles, so the identity check,
			// not the reserved-rule guard, must reject the downgrade.
			original.RuleID = "agenda.identity.v1"
			original.CombatSeed = combatAdmissionSeedA
			original = combatAdmissionNormalize(t, original)
			changed := agendaCopy(original)
			tc.edit(&changed)
			changed = combatAdmissionNormalize(t, changed)
			a, err := NewAgenda(1)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Schedule(10, original); err != nil {
				t.Fatal(err)
			}
			if err := a.Schedule(10, changed); !errors.Is(err, ErrRevision) {
				t.Fatalf("changed combat identity accepted as duplicate: %v", err)
			}
			if err := a.Schedule(10, original); err != nil {
				t.Fatal("exact retry rejected:", err)
			}
			got, rev, sealed, ok := a.Inspect(original.ID)
			if !ok || sealed || rev != 1 || !sameEnginePlan(got, original) {
				t.Fatalf("rejected request changed open slot: %+v, revision=%d sealed=%v ok=%v", got, rev, sealed, ok)
			}
		})
	}
}

func TestAgendaReplaceCombatIdentityRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Plan)
	}{
		{"seed_changed", func(p *Plan) { p.CombatSeed = combatAdmissionSeedB }},
		{"seed_removed", func(p *Plan) { p.CombatSeed = "" }},
		{"profile_removed", func(p *Plan) { p.CombatProfile, p.CombatSeed = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units, original := combatAdmissionPlan()
			original.RuleID = "agenda.identity.v1"
			original.CombatSeed = combatAdmissionSeedA
			original = combatAdmissionNormalize(t, original)
			changed := agendaCopy(original)
			tc.edit(&changed)
			changed = combatAdmissionNormalize(t, changed)
			a, err := NewAgenda(1)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Schedule(10, original); err != nil {
				t.Fatal(err)
			}
			// Before cutoff the current revision can still explicitly amend a
			// plan. Preserve that existing contract; only retries must be exact.
			if rev, err := a.Replace(1, changed); err != nil || rev != 2 {
				t.Fatalf("explicit edit failed: revision=%d err=%v", rev, err)
			}
			if rev, err := a.Replace(1, original); !errors.Is(err, ErrRevision) || rev != 2 {
				t.Fatalf("stale identity accepted as retry: revision=%d err=%v", rev, err)
			}
			if rev, err := a.Replace(1, changed); err != nil || rev != 2 {
				t.Fatalf("exact edit retry failed: revision=%d err=%v", rev, err)
			}
			got, rev, sealed, ok := a.Inspect(original.ID)
			if !ok || sealed || rev != 2 || !sameEnginePlan(got, changed) {
				t.Fatalf("wrong revised slot: %+v, revision=%d sealed=%v ok=%v", got, rev, sealed, ok)
			}
			store := engineStore(t, units)
			cfg := engineConfig(DefaultCompute)
			cfg.RuleID, cfg.CombatProfile = changed.RuleID, changed.CombatProfile
			engine := engineStart(t, cfg, store)
			batch, err := a.Dispatch(context.Background(), engine, 10, 1)
			if err != nil || len(batch) != 1 || batch[0].Err != nil || batch[0].Run == nil {
				t.Fatalf("dispatch failed: %+v %v", batch, err)
			}
			if _, err := engineWait(t, batch[0].Run); err != nil {
				t.Fatal(err)
			}
			for _, member := range changed.Members {
				if u, ok := store.Lookup(member.ID); !ok || u.Round != changed.Round {
					t.Fatal("revised round not installed", u)
				}
			}
			if _, err := store.Begin(changed); err == nil {
				t.Fatal("finished identity admitted again")
			}
			if _, err := store.Begin(original); err == nil {
				t.Fatal("sealed history accepted original combat identity")
			}
			if err := a.Schedule(10, changed); !errors.Is(err, ErrCutoff) {
				t.Fatal("dispatch lost cutoff:", err)
			}
		})
	}
}
