package handler_test

import (
	"errors"
	"testing"

	"example.com/worldtbs-owner-check/game/handler"
	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

func commitRequest(current state.Snapshot, round uint64) state.CommitRequest {
	next := current.State.Unit
	next.Round = round
	next.HP--
	return state.CommitRequest{ExpectedRevision: current.Revision, Generation: current.State.Generation, Executor: current.State.Executor, Commit: skillbattle.OwnerCommit{BattleID: "test.business.battle", PlanID: "reused.label", Before: current.State.Unit, Outcome: w.Outcome{Unit: next}, ChargeBefore: current.State.Charge, ChargeAfter: current.State.Charge - 1}}
}
func TestWorldtbsOwnerRealAtomicRevisionAndReplay(t *testing.T) {
	h := openOwnerFixture(t, "commit")
	seed := h.bootstrap(t, 101, 1, 5)
	if seed.Revision < 2 {
		t.Fatal("creation and initialization did not use real DAO revisions", seed.Revision)
	}
	initial := h.claim(t, 101, "executor.1")
	h.assertMongo(t, initial)
	req := commitRequest(initial, 1)
	id := int64(initial.State.Unit.ID)
	stale := req
	stale.ExpectedRevision--
	if _, err := h.settled.Commit(t.Context(), id, stale); !errors.Is(err, state.ErrRevision) {
		t.Fatal(err)
	}
	if got := h.read(t, 101); got != initial {
		t.Fatal("stale command changed authority")
	}
	// Execute the real handler and all real setters, then reject inside Nest.
	if _, err := h.scheduler.RequestSettled(t.Context(), handler.WorldTbsOwnerProbeName, id, nest.NewParams(req)); !errors.Is(err, handler.WorldTbsOwnerProbeRejected) {
		t.Fatal(err)
	}
	if got := h.read(t, 101); got != initial {
		t.Fatal("failed handler left a half-result/charge/receipt or advanced version")
	}
	h.assertMongo(t, initial)
	applied, err := h.settled.Commit(t.Context(), id, req)
	if err != nil {
		t.Fatal(err)
	}
	if applied.State.Unit.HP != initial.State.Unit.HP-1 || applied.State.Charge != initial.State.Charge-1 || applied.Revision != initial.Revision+1 {
		t.Fatal("owner result and charge did not commit together")
	}
	h.assertMongo(t, applied)
	replay, err := h.settled.Commit(t.Context(), id, req)
	if err != nil || replay != applied {
		t.Fatal("same-request replay changed version or charged again", err)
	}
	conflict := req
	conflict.Commit.Before.Power++
	if _, err = h.settled.Commit(t.Context(), id, conflict); !errors.Is(err, state.ErrConflict) {
		t.Fatal(err)
	}
	if got := h.read(t, 101); got != applied {
		t.Fatal("same key/different payload changed state")
	}
	second := commitRequest(applied, 3) // skipped owner round is legal; exact Before/CAS remain mandatory
	applied, err = h.settled.Commit(t.Context(), id, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.settled.Commit(t.Context(), id, req); !errors.Is(err, state.ErrRevision) {
		t.Fatal("old receipt window was reapplied", err)
	}
	newGeneration := h.claim(t, 101, "executor.2")
	stale = commitRequest(applied, 4)
	stale.ExpectedRevision = newGeneration.Revision
	if _, err = h.settled.Commit(t.Context(), id, stale); !errors.Is(err, state.ErrGeneration) {
		t.Fatal("old executor passed matching-state ABA", err)
	}
	retry, err := h.owners.Bootstrap(t.Context(), 101, state.BootstrapRequest{Key: "unit.initial.101", Unit: ownerUnit(t, 101, 1), Charge: 5})
	if err != nil || retry != newGeneration {
		t.Fatal("bootstrap reset current state", err)
	}
	h.assertMongo(t, newGeneration)
	h.close(t)
	cold := openOwnerFixture(t, "commit")
	if got := cold.read(t, 101); got != newGeneration {
		t.Fatal("fresh Runtime cold-load differs from committed Mongo document")
	}
	cold.assertMongo(t, newGeneration)
}
func TestWorldtbsOwnerRealPersistentSkillCampaign(t *testing.T) {
	h := openOwnerFixture(t, "campaign")
	a := h.bootstrap(t, 201, 1, 5)
	h.bootstrap(t, 202, 2, 5)
	h.bootstrap(t, 203, 2, 5)
	bID, err := worldowners.EntityID(202)
	if err != nil {
		t.Fatal(err)
	}
	battle, err := ownerNewPersistentSkillCampaign(t.Context(), h.registry, skillbattle.Config{Workers: 2}, []int64{201, 202, 203})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := battle.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := ownerNewPersistentSkillCampaign(t.Context(), h.registry, skillbattle.Config{Workers: 2}, []int64{201, 202}); !errors.Is(err, state.ErrBusy) {
		t.Fatal("overlapping encounter was admitted", err)
	}
	started, err := battle.Step(t.Context(), skillbattle.Round{ID: "charge", Number: 1, Casts: []w.Order{{Line: skillbattle.VolleyLine | 1, Slot: 1, Phase: w.Intercept, Source: a.State.Unit.ID, Target: w.UnitID(bID)}}})
	if err != nil || len(started.Started) != 1 {
		t.Fatal(started, err)
	}
	if charge, ok := battle.Charge(a.State.Unit.ID); !ok || charge != 4 {
		t.Fatal("cast did not charge at startup")
	}
	released, err := battle.Step(t.Context(), skillbattle.Round{ID: "release", Number: 2})
	if err != nil || len(released.Released) != 1 {
		t.Fatal(released, err)
	}
	expected := map[int64]state.Snapshot{}
	for _, unique := range []int64{201, 202, 203} {
		row := h.read(t, unique)
		expected[unique] = row
		h.assertMongo(t, row)
	}
	if expected[201].State.Charge != 4 || expected[202].State.Unit.HP >= 1000 {
		t.Fatal("real charge/outcome not installed")
	}
	if err := battle.Close(); err != nil {
		t.Fatal(err)
	}
	h.close(t)
	cold := openOwnerFixture(t, "campaign")
	for unique, row := range expected {
		if got := cold.read(t, unique); got != row {
			t.Fatal("cold entity differs", unique)
		}
	}
	fresh, err := ownerNewPersistentSkillCampaign(t.Context(), cold.registry, skillbattle.Config{Workers: 2}, []int64{201, 202, 203})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	})
	round, err := fresh.NextRound()
	if err != nil || round != 1 {
		t.Fatal("new battle resumed old clock", round, err)
	}
	result, err := fresh.Step(t.Context(), skillbattle.Round{ID: "fresh", Number: round})
	if err != nil || len(result.Released) != 0 {
		t.Fatal("old cast resumed", result, err)
	}
	if current := cold.read(t, 201); current.State.Charge != 4 {
		t.Fatal("fresh battle charged old cast again")
	}
}
func TestWorldtbsOwnerRealWithdrawalAndReentry(t *testing.T) {
	h := openOwnerFixture(t, "withdraw")
	first := h.bootstrap(t, 301, 1, 3)
	h.bootstrap(t, 302, 2, 3)
	h.bootstrap(t, 303, 2, 3)
	battle, err := ownerNewPersistentSkillCampaign(t.Context(), h.registry, skillbattle.Config{Workers: 2}, []int64{301, 302, 303})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := battle.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err = battle.Step(t.Context(), skillbattle.Round{ID: "same-label", Number: 1}); err != nil {
		t.Fatal(err)
	}
	before := h.read(t, 301)
	if _, err = battle.Step(t.Context(), skillbattle.Round{ID: "same-label", Number: 2, Withdrawn: []w.UnitID{first.State.Unit.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, 301); got != before {
		t.Fatal("withdrawn legacy owner unexpectedly submitted")
	}
	if _, err = battle.Step(t.Context(), skillbattle.Round{ID: "same-label", Number: 3}); err != nil {
		t.Fatal("valid reentry fenced persistent campaign", err)
	}
	after := h.read(t, 301)
	if after.State.Unit.Round != 3 || after.Revision != before.Revision+1 {
		t.Fatal("owner revision confused with campaign round")
	}
	h.assertMongo(t, after)
}
