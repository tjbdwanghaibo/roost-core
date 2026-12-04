//go:build worldtbsownerperf

package handler_test

import (
	"fmt"
	"testing"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

// Keep ownerPerfRound unchanged: the admission regression deliberately uses its
// rejected same-expiry-round refresh. Accepted measurements select an explicit
// mode here; a lifecycle empty round is never labelled steady full-state work.
func ownerMeasuredRound(mode string, units []w.Unit, states int, round uint64) (b.Round, error) {
	result := ownerPerfRound(units, 0, round)
	grant := false
	duration := uint32(0)
	switch mode {
	case "steady":
		// First grant starts on round 2 and expires on 1026. Do not extend this
		// window, replace the battle silently or include an expired steady sample.
		if states > 0 && round >= 1026 {
			return b.Round{}, fmt.Errorf("steady measurement exhausted its fixed-state window")
		}
		grant = round == 1
		duration = 1024
	case "lifecycle":
		grant = round%9 == 1
		duration = 7
	default:
		return b.Round{}, fmt.Errorf("unknown measurement mode %q", mode)
	}
	if grant {
		result.Statuses = ownerPerfRound(units, states, 1).Statuses
		for i := range result.Statuses {
			result.Statuses[i].Rounds = duration
		}
	}
	return result, nil
}
func ownerExpectedPhase(mode string, states int, round uint64) (phase string, active, applied, expired int) {
	if mode == "steady" {
		if round == 1 {
			return "steady_seed", states, states, 0
		}
		return "steady_filled", states, 0, 0
	}
	switch round % 9 {
	case 1:
		return "lifecycle_grant", states, states, 0
	case 0:
		return "lifecycle_expire_empty", 0, 0, states
	default:
		return "lifecycle_live", states, 0, 0
	}
}
func TestOwnerPerfWorkloadSchedule(t *testing.T) {
	units := []w.Unit{{ID: 1, Actions: 2}, {ID: 2, Actions: 2}}
	for _, mode := range []string{"steady", "lifecycle"} {
		for _, states := range []int{0, 8, 16} {
			for round := uint64(1); round <= 20; round++ {
				request, err := ownerMeasuredRound(mode, units, states, round)
				if err != nil {
					t.Fatal(err)
				}
				phase, active, applied, expired := ownerExpectedPhase(mode, states, round)
				if len(request.Orders) != 2 || len(request.Casts) != int(round%2)*2 || len(request.Statuses) != applied*2 {
					t.Fatal("incorrect workload schedule")
				}
				if mode == "steady" {
					if active != states || expired != 0 {
						t.Fatal("steady includes empty/expiry round")
					}
				} else if round%9 == 0 {
					if phase != "lifecycle_expire_empty" || active != 0 || expired != states {
						t.Fatal("expiry hidden in full-state samples")
					}
				}
				for _, intent := range request.Statuses {
					want := uint32(7)
					if mode == "steady" {
						want = 1024
					}
					if intent.Rounds != want {
						t.Fatal("wrong status lifetime")
					}
				}
			}
		}
	}
	if _, err := ownerMeasuredRound("steady", units, 16, 1025); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerMeasuredRound("steady", units, 16, 1026); err == nil {
		t.Fatal("steady crossed expiry")
	}
	if len(ownerPerfRound(units, 16, 9).Statuses) != 32 {
		t.Fatal("original rejection probe was weakened")
	}
}
