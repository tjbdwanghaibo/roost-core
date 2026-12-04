//go:build worldtbsownerperf

package handler_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

// Existing conservative admission retains effects that will expire on open.
// Verify the precise boundary against real persistent owners, without changing
// production admission or replacing a rejected full-state load by fewer effects.
func TestWorldtbsOwnerFullStatusAdmissionBoundary(t *testing.T) {
	h := openOwnerFixture(t, "capacity")
	ids := []int64{901, 902}
	units := []w.Unit{}
	for i, id := range ids {
		u := ownerUnit(t, id, int32(i+1))
		u.MaxHP = 1000
		units = append(units, u)
		if _, err := h.owners.Bootstrap(t.Context(), id, state.BootstrapRequest{Key: "capacity.seed", Unit: u, Charge: 20}); err != nil {
			t.Fatal(err)
		}
	}
	var campaign *b.Campaign
	session, err := h.owners.Open(t.Context(), ids, func(_ context.Context, s *worldowners.Session) (func(), error) {
		current, charges, err := s.Inputs()
		if err != nil {
			return nil, err
		}
		campaign, err = ownerNewSkillCampaign(h.registry, b.Config{Workers: 2, CombatProfile: w.SkillCombatV2, Commit: s.Commit}, current, charges)
		if err != nil {
			return nil, err
		}
		return campaign.Close, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Error(err)
		}
	})
	for round := uint64(1); round <= 8; round++ {
		if _, err = campaign.Step(t.Context(), ownerPerfRound(units, 16, round)); err != nil {
			t.Fatal(round, err)
		}
	}
	before := ownerRows{}
	for _, id := range ids {
		before[id] = h.read(t, id)
		h.assertMongo(t, before[id])
		if before[id].State.Unit.Round != 8 || before[id].State.Charge != 16 {
			t.Fatal("wrong pre-boundary state")
		}
	}
	beforeUnits := campaign.Units()
	bad := ownerPerfRound(units, 16, 9)
	_, err = campaign.Step(t.Context(), bad)
	if err == nil || !strings.Contains(err.Error(), "effects capacity or sequence exhausted") || errors.Is(err, b.ErrFenced) {
		t.Fatal("expected pure conservative capacity rejection", err)
	}
	if next, err := campaign.NextRound(); err != nil || next != 9 {
		t.Fatal("admission rejection advanced/fenced live battle", next, err)
	}
	if !reflect.DeepEqual(beforeUnits, campaign.Units()) {
		t.Fatal("rejection changed battle units")
	}
	for _, id := range ids {
		if got := h.read(t, id); got != before[id] {
			t.Fatal("rejected capacity request charged or mutated owner")
		}
		h.assertMongo(t, before[id])
	}
	// The same round may expire the old 16 without reserving another 16. A later
	// round can grant 16 again after the authoritative previous state is empty.
	expire := bad
	expire.Statuses = nil
	result, err := campaign.Step(t.Context(), expire)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range result.Outcomes {
		e := decodeOracleEffects(t, out.Unit)
		if len(e.Buffs.Active) != 0 {
			t.Fatal("expiry round did not clear old effects")
		}
		count := 0
		for _, fact := range out.Facts {
			if fact.Kind == w.FactEffectExpired {
				count++
			}
		}
		if count != 16 {
			t.Fatal("missing expiration events", count)
		}
	}
	refresh := ownerPerfRound(units, 16, 10)
	refresh.Statuses = bad.Statuses
	if _, err = campaign.Step(t.Context(), refresh); err != nil {
		t.Fatal("grant after confirmed expiry was rejected", err)
	}
	after := ownerRows{}
	for _, id := range ids {
		row := h.read(t, id)
		e := decodeOracleEffects(t, row.State.Unit)
		if row.State.Unit.Round != 10 || len(e.Buffs.Active) != 16 || row.State.Charge != 15 || row.Revision != before[id].Revision+2 {
			t.Fatal("wrong refreshed full-state authority")
		}
		h.assertMongo(t, row)
		after[id] = row
	}
	writeOwnerJSON(t, filepath.Join(h.root, "boundary.json"), map[string]any{"same_expiry_round_refresh_rejected": true, "rejected_round": 9, "existing_instances": 16, "requested_instances": 16, "conservative_reservation": 32, "owner_snapshot_unchanged_on_reject": true, "battle_not_fenced": true, "expiry_only_round": 9, "later_full_refresh_round": 10, "before": before, "after": after})
}
