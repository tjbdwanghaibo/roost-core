package fpsarena

import (
	"math"
	"testing"
)

func TestSubmitClassifiedFirstApplicableBranch(t *testing.T) {
	// Intentionally overlap failures: later guards must not steal attribution.
	dead := func(w *World) { w.imported = &importedRoom{}; w.states[0].HP = 0 }
	limited := func(w *World) { s := &w.seats[0]; s.nextAction = 50; s.bolts = maxBoltsPerSeat }
	pending := func(w *World) { limited(w); w.seats[0].action.Action = "fire" }
	budget := func(w *World) { pending(w); w.seats[0].submissions = perTickInputs }
	bolt := Input{Seq: 9, Action: "bolt", Aim: Vec3{Z: 1}}
	var covered [InputOutcomeCount]bool
	for _, tc := range []struct {
		name  string
		setup func(*World)
		seat  uint64
		in    Input
		want  InputOutcome
		err   error
	}{
		{"new", nil, 1, Input{Seq: 9}, InputAccepted, nil},
		{"last-seq-before-death-time", dead, 1, Input{Seq: 8, SeenTick: 99}, InputDuplicate, nil},
		{"seat", nil, 0, Input{Seq: 9}, InputInvalidSeatSeqAxes, errInput},
		{"seq-zero", dead, 1, Input{}, InputInvalidSeatSeqAxes, errInput},
		{"nonfinite-axis-before-death", dead, 1, Input{Seq: 9, Aim: Vec3{Y: math.Inf(1)}}, InputInvalidSeatSeqAxes, errInput},
		{"sprint-disabled-before-death", dead, 1, Input{Seq: 9, Sprint: true}, InputInvalidSprint, errInput},
		{"sprint-dead-before-duplicate", func(w *World) { dead(w); w.allowSprint = true }, 1, Input{Seq: 8, Sprint: true}, InputDeadAtApply, errInput},
		{"imported-navigation-before-death", dead, 1, Input{Seq: 9, Navigate: true}, InputInvalidNavigation, errInput},
		{"nav-dead-before-mixed-axes", func(w *World) { w.states[0].HP = 0 }, 1, Input{Seq: 9, Navigate: true, MoveX: 1}, InputDeadAtApply, errInput},
		{"nav-mixed-axes", nil, 1, Input{Seq: 9, Navigate: true, MoveX: 1}, InputInvalidNavigation, errInput},
		{"unexpected-goal", dead, 1, Input{Seq: 9, GoalZ: 1}, InputUnexpectedGoal, errInput},
		{"unknown-action-before-duplicate", nil, 1, Input{Seq: 8, Action: "unknown"}, InputUnknownAction, errInput},
		{"empty-aim-before-death", dead, 1, Input{Seq: 9, Action: "bolt"}, InputEmptyAim, errInput},
		{"observer-before-death", func(w *World) { w.battle = &npcBattle{}; w.states[0].HP = 0 }, 1, bolt, InputObserverAction, errInput},
		{"dead-before-sequence", dead, 1, Input{Seq: 1, SeenTick: 99}, InputDeadAtApply, errInput},
		{"legacy-dead-move-still-accepted", func(w *World) { w.states[0].HP = 0 }, 1, Input{Seq: 9}, InputAccepted, nil},
		{"stale-before-seen", nil, 1, Input{Seq: 7, SeenTick: 99}, InputStaleSequence, errSequence},
		{"sequence-jump", nil, 1, Input{Seq: 9 + sequenceWindow}, InputSequenceAhead, errSequence},
		{"sequence-window-inclusive", nil, 1, Input{Seq: 8 + sequenceWindow}, InputAccepted, nil},
		{"seen-future-before-budget", budget, 1, Input{Seq: 9, SeenTick: 21}, InputSeenTickFuture, errTime},
		{"seen-expired", budget, 1, Input{Seq: 9, SeenTick: 20 - lagTicks}, InputSeenTickExpired, errTime},
		{"seen-oldest", nil, 1, Input{Seq: 9, SeenTick: 21 - lagTicks}, InputAccepted, nil},
		{"tick-before-pending", budget, 1, bolt, InputTickBudget, errRate},
		{"pending-before-cooldown", pending, 1, bolt, InputActionPending, errRate},
		{"cooldown-before-bolts", limited, 1, bolt, InputActionCooldown, errRate},
		{"bolts", func(w *World) { w.seats[0].bolts = maxBoltsPerSeat }, 1, bolt, InputBoltLimit, errRate},
		{"nav-rate", func(w *World) { w.nav.jobs[0].nextCmd = 21 }, 1, Input{Seq: 9, Navigate: true}, InputNavigationRate, errRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, legacy := range []bool{false, true} {
				w := makeWorld(t, 1, "", "")
				w.tick, w.seats[0].seq = 20, 8
				if tc.setup != nil {
					tc.setup(w)
				}
				prior := w.seats[0]
				if legacy {
					if err := w.Submit(tc.seat, tc.in); err != tc.err {
						t.Fatalf("Submit error identity: got %v want %v", err, tc.err)
					}
				} else {
					out, err := w.SubmitClassified(tc.seat, tc.in)
					if out != tc.want || err != tc.err {
						t.Fatalf("got %s / %v want %s / %v", out, err, tc.want, tc.err)
					}
					covered[out] = true
				}
				if tc.want != InputAccepted && w.seats[0] != prior {
					t.Fatal("non-acceptance mutated seat state")
				}
				if tc.want == InputAccepted && w.LastAcceptedSeq(tc.seat) != tc.in.Seq {
					t.Fatal("accepted sequence not committed")
				}
			}
		})
	}
	labels := make(map[string]bool)
	for i, tested := range covered {
		label := InputOutcome(i).String()
		if !tested || label == "" || label == "unknown" || labels[label] {
			t.Fatalf("missing coverage or invalid label: %d %q", i, label)
		}
		labels[label] = true
	}
}
