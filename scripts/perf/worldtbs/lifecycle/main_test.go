//go:build worldtbsperf

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"testing"
	"time"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/scripts/perf/worldtbs/internal/effectsbench"
)

func smallConfig(mode string, states int) config {
	return config{Mode: mode, Battles: 2, Units: 2, States: states, Rounds: 1026, Timeout: 60, Workers: 2, P: 2}
}
func TestBounds(t *testing.T) {
	valid := smallConfig("engine", 8)
	cases := []func(*config){func(c *config) { c.Mode = "invalid" }, func(c *config) { c.Battles = 0 }, func(c *config) { c.Units = math.MaxInt }, func(c *config) { c.Units = 3 }, func(c *config) { c.States = 9 }, func(c *config) { c.Rounds = 0 }, func(c *config) { c.Seconds = math.NaN() }, func(c *config) { c.Timeout = math.Inf(1) }, func(c *config) { c.Timeout = c.Seconds }, func(c *config) { c.Workers = 0 }, func(c *config) { c.ProbeEvery = -1 }}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for i, mutate := range cases {
		candidate := valid
		mutate(&candidate)
		if candidate.validate() == nil {
			t.Fatalf("accepted invalid case %d", i)
		}
	}
}
func TestFrozenPoolArithmetic(t *testing.T) {
	for _, row := range []struct {
		states, iteration int
		hp, shield        int64
	}{
		{0, 1026, 999000000, 0}, {8, 0, 999000000, 24}, {8, 1, 999000000, 3}, {8, 2, 998999982, 0},
		{8, 1024, 998978520, 0}, {8, 1025, 998978520, 0}, {16, 0, 999000000, 48}, {16, 1, 999000000, 13},
		{16, 2, 998999978, 0}, {16, 1024, 998964208, 0}, {16, 1025, 998964208, 0},
	} {
		hp, shield := expectedPools(row.states, row.iteration)
		if hp != row.hp || shield != row.shield {
			t.Fatalf("%+v got hp=%d shield=%d", row, hp, shield)
		}
	}
}
func handFirstRound(t *testing.T) ([]w.Unit, []w.Outcome) {
	t.Helper()
	original, err := effectsbench.BaseUnits("pairs", 2)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]w.Outcome, len(original))
	for i, u := range original {
		// Handwritten DTOs are only oracle unit-test inputs, never sent to Engine.
		var state stateDTO
		state.Version = 1
		state.Buffs.Sequence = 8
		for j := 0; j < 8; j++ {
			kind, amount := w.EffectShield, int64(8)
			if j%3 == 1 {
				kind, amount = w.EffectDOT, 7
			}
			if j%3 == 2 {
				kind, amount = w.EffectSilence, 0
			}
			balance := int64(0)
			if kind == w.EffectShield {
				balance = 8
			}
			state.Buffs.Active = append(state.Buffs.Active, buffDTO{Instance: uint64(j + 1), Source: int64(u.ID), Stacks: 1, AppliedTick: 2, DueTick: 1026, Spec: json.RawMessage(`{"DurationTicks":1024}`)})
			state.Extras = append(state.Extras, effectDTO{Instance: uint64(j + 1), Kind: kind, Intent: uint64(j + 1), Amount: amount, Balance: balance})
		}
		raw, e := json.Marshal(state)
		if e != nil {
			t.Fatal(e)
		}
		original[i].EffectsState = string(raw)
		original[i].Shield = 24
		original[i].Round = 1
		for j := range state.Extras {
			if state.Extras[j].Kind == w.EffectShield {
				state.Extras[j].Balance = 0
				if j == 6 {
					state.Extras[j].Balance = 3
				}
			}
		}
		raw, e = json.Marshal(state)
		if e != nil {
			t.Fatal(e)
		}
		u.Round = 2
		u.Shield = 3
		u.EffectsState = string(raw)
		out[i].Unit = u
		for j := 0; j < 3; j++ {
			out[i].Facts = append(out[i].Facts, w.Fact{Round: 2, Unit: u.ID, Kind: w.FactEffectDOTAttempt, Amount: 7, Effect: uint64(j*3 + 2), Source: u.ID, Stage: "open"})
		}
		out[i].Facts = append(out[i].Facts, w.Fact{Round: 2, Unit: u.ID, Kind: w.FactEffectDOTShield, Amount: 21, Effect: 2, Source: u.ID, Stage: "open"})
	}
	return original, out
}
func TestOracleRejectsCorruptFactsAndOwners(t *testing.T) {
	original, good := handFirstRound(t)
	if err := verify(original, good, 1, 8, 2); err != nil {
		t.Fatal(err)
	}
	mutations := []func([]w.Outcome){
		func(out []w.Outcome) { out[0].Unit.HP-- }, func(out []w.Outcome) { out[0].Unit.Shield-- },
		func(out []w.Outcome) { out[0].Unit.Zone++ }, func(out []w.Outcome) { out[0].Unit.ID = out[1].Unit.ID },
		func(out []w.Outcome) { out[0].Facts = out[0].Facts[1:] }, func(out []w.Outcome) { out[0].Facts[0].Round++ },
		func(out []w.Outcome) { out[0].Facts[0].Unit++ }, func(out []w.Outcome) { out[0].Facts[0].Amount++ },
		func(out []w.Outcome) { out[0].Facts[0].Kind = w.FactDamage },
		func(out []w.Outcome) { out[0].Facts[1].Effect = out[0].Facts[0].Effect },
		func(out []w.Outcome) { out[0].Unit.EffectsState = `{"v":1,"buffs":{"sequence":8}}` },
	}
	for i, mutate := range mutations {
		original, out := handFirstRound(t)
		mutate(out)
		if verify(original, out, 1, 8, 2) == nil {
			t.Fatalf("accepted corruption %d", i)
		}
	}
	if verify(original, good[:1], 1, 8, 2) == nil {
		t.Fatal("accepted missing owner")
	}
}
func TestOracleRejectsExpiryResidueAndDuplicateInstances(t *testing.T) {
	original, first := handFirstRound(t)
	out := make([]w.Outcome, len(original))
	for i, u := range original {
		u.Round = 1026
		u.HP = 998978520
		u.Shield = 0
		u.EffectsState = `{"v":1,"buffs":{"sequence":8}}`
		out[i].Unit = u
		for j := 0; j < 8; j++ {
			amount := int64(1)
			if j%3 == 0 {
				amount = 0
			}
			out[i].Facts = append(out[i].Facts, w.Fact{Round: 1026, Unit: u.ID, Kind: w.FactEffectExpired, Amount: amount, Effect: uint64(j + 1), Source: u.ID, Stage: "open"})
		}
	}
	if err := verify(original, out, 1025, 8, 1026); err != nil {
		t.Fatal(err)
	}
	out[0].Unit.EffectsState = first[0].Unit.EffectsState
	if verify(original, out, 1025, 8, 1026) == nil {
		t.Fatal("accepted expired active residue")
	}
	out[0].Unit.EffectsState = `{"v":1,"buffs":{"sequence":8}}`
	out[0].Facts[1].Effect = out[0].Facts[4].Effect
	if verify(original, out, 1025, 8, 1026) == nil {
		t.Fatal("accepted duplicated expiry")
	}
}
func TestContinuousEngineAndCampaignThroughExpiry(t *testing.T) {
	for _, mode := range []string{"engine", "campaign"} {
		for _, states := range []int{0, 8, 16} {
			t.Run(fmt.Sprintf("%s-d%d", mode, states), func(t *testing.T) {
				c := smallConfig(mode, states)
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				got, err := execute(ctx, c, io.Discard)
				if err != nil {
					t.Fatal(err)
				}
				if got.Rounds != 1026 || got.OwnersChecked != 4104 || !got.ExpiryChecked || !got.FormulaOracle || got.DurableCommit || got.ProductionAccepted || len(got.FinalDigest) != 64 || len(got.PrefixDigests[1025]) != 64 {
					t.Fatalf("incomplete lifecycle: %+v", got)
				}
			})
		}
	}
}
func TestCancelledLifecycleCannotReportCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := execute(ctx, smallConfig("engine", 8), io.Discard); err == nil {
		t.Fatal("cancelled run passed")
	}
}
