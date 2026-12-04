//go:build worldtbsownerperf

package handler_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

// Reuse the frozen baseline's workload functions and real generated fixture.
// This setup intentionally retains its business values and commit-clock scope;
// only request scheduling, observations and acceptance checks are new.
func ownerOpenBattles(t *testing.T, h *ownerFixture, count, units int) []*ownerPerfBattle {
	t.Helper()
	battles := make([]*ownerPerfBattle, count)
	for index := range battles {
		p := &ownerPerfBattle{initial: ownerRows{}, expected: map[w.UnitID]state.Snapshot{}, requests: map[w.UnitID]state.CommitRequest{}}
		battles[index] = p
		for i := 0; i < units; i++ {
			unique := int64(100001 + index*units + i)
			u := ownerUnit(t, unique, int32(i%2+1))
			u.Zone = w.ZoneID(i%16 + 1)
			u.HP = w.MaxStat - 1_000_000
			u.MaxHP = w.MaxStat
			u.Power = 1000
			u.Counter = 100
			u.DamageType = combat.DamageTypePhysical
			u.Armor = 100
			u.Penetration = 40
			u.CriticalChanceBP = 5000
			u.CriticalMultiplierBP = 15000
			u.VampBP = 2500
			u.ReflectBP = 1000
			if _, err := h.owners.Bootstrap(t.Context(), unique, state.BootstrapRequest{Key: fmt.Sprintf("perf.unit.%d", unique), Unit: u, Charge: 1_000_000}); err != nil {
				t.Fatal(err)
			}
			p.ids = append(p.ids, unique)
			p.units = append(p.units, u)
		}
		session, err := h.owners.Open(t.Context(), p.ids, func(_ context.Context, s *worldowners.Session) (func(), error) {
			input, charges, err := s.Inputs()
			if err != nil {
				return nil, err
			}
			p.campaign, err = ownerNewSkillCampaign(h.registry, b.Config{Workers: 2, CombatProfile: w.SkillCombatV2, CombatSeed: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Commit: func(ctx context.Context, change b.OwnerCommit) error {
				previous, ok := p.expected[change.Before.ID]
				cost := int64(p.round % 2)
				if !ok || change.Before != previous.State.Unit || change.ChargeBefore != previous.State.Charge || change.ChargeAfter != previous.State.Charge-cost || change.Outcome.Unit.Round != p.round {
					return fmt.Errorf("incorrect per-owner before/charge/round")
				}
				req := state.CommitRequest{ExpectedRevision: previous.Revision, Generation: previous.State.Generation, Executor: previous.State.Executor, Commit: change}
				started := time.Now()
				err := s.Commit(ctx, change)
				elapsed := time.Since(started).Nanoseconds()
				p.currentCommitNS = append(p.currentCommitNS, elapsed)
				if err == nil {
					p.committed++
					previous.Revision++
					previous.State.Unit = change.Outcome.Unit
					previous.State.Charge = change.ChargeAfter
					p.expected[change.Before.ID] = previous
					req.Commit.Outcome.Facts = slices.Clone(req.Commit.Outcome.Facts)
					p.requests[change.Before.ID] = req
				}
				return err
			}}, input, charges)
			if err != nil {
				return nil, err
			}
			return p.campaign.Close, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		p.session = session
		t.Cleanup(func() {
			if err := session.Close(); err != nil {
				t.Error(err)
			}
		})
		for _, unique := range p.ids {
			row := h.read(t, unique)
			p.initial[unique] = row
			p.expected[row.State.Unit.ID] = row
		}
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	return battles
}

type ownerOpenExecution struct {
	Round        uint64  `json:"round"`
	Phase        string  `json:"phase"`
	ActiveStates int     `json:"active_states_per_owner"`
	StepStartNS  int64   `json:"step_start_ns"`
	StepEndNS    int64   `json:"step_end_ns"`
	VerifiedNS   int64   `json:"verified_ns"`
	CommitNS     []int64 `json:"owner_commit_ns"`
	Applied      int     `json:"applied"`
	Expired      int     `json:"expired"`
}

func ownerOpenStep(ctx context.Context, p *ownerPerfBattle, mode string, states int, origin time.Time) (ownerOpenExecution, error) {
	p.round++
	p.currentCommitNS = p.currentCommitNS[:0]
	request, err := ownerMeasuredRound(mode, p.units, states, p.round)
	if err != nil {
		return ownerOpenExecution{}, err
	}
	phase, active, wantApplied, wantExpired := ownerExpectedPhase(mode, states, p.round)
	result := ownerOpenExecution{Round: p.round, Phase: phase, ActiveStates: active, StepStartNS: time.Since(origin).Nanoseconds()}
	value, err := p.campaign.Step(ctx, request)
	result.StepEndNS = time.Since(origin).Nanoseconds()
	result.CommitNS = slices.Clone(p.currentCommitNS)
	if err != nil {
		return result, err
	}
	units := len(p.units)
	wantStarted, wantReleased := 0, 0
	if p.round%2 == 1 {
		wantStarted = units
	} else {
		wantReleased = units
	}
	if value.Number != p.round || len(value.Started) != wantStarted || len(value.Released) != wantReleased || len(value.Cancelled) != 0 || len(value.Outcomes) != units || len(result.CommitNS) != units {
		return result, fmt.Errorf("wrong round/cast/release/outcome/commit count")
	}
	got := p.campaign.Units()
	if len(got) != units {
		return result, fmt.Errorf("campaign lost units")
	}
	for index, out := range value.Outcomes {
		if out.Unit != got[index] || out.Unit.Round != p.round || out.Unit.HP == 0 {
			return result, fmt.Errorf("published result differs from campaign state")
		}
		var effects struct {
			Buffs struct {
				Active []json.RawMessage `json:"active"`
			} `json:"buffs"`
		}
		if out.Unit.EffectsState != "" {
			if err := json.Unmarshal([]byte(out.Unit.EffectsState), &effects); err != nil {
				return result, err
			}
		}
		if len(effects.Buffs.Active) != active {
			return result, fmt.Errorf("wrong active state count")
		}
		applied, expired := 0, 0
		for _, fact := range out.Facts {
			if fact.Kind == w.FactEffectApplied {
				applied++
			}
			if fact.Kind == w.FactEffectExpired {
				expired++
			}
		}
		if applied != wantApplied || expired != wantExpired {
			return result, fmt.Errorf("wrong apply/expiry counts")
		}
		result.Applied += applied
		result.Expired += expired
	}
	p.last = value.Outcomes
	result.VerifiedNS = time.Since(origin).Nanoseconds()
	return result, nil
}

func ownerOpenVerifyFinal(t *testing.T, h *ownerFixture, battles []*ownerPerfBattle, executed []int, warmup int) ownerRows {
	t.Helper()
	final := ownerRows{}
	for index, p := range battles {
		if p.round != uint64(warmup+executed[index]) || p.committed != (warmup+executed[index])*len(p.units) {
			t.Fatal("admitted executions do not match business rounds/commits")
		}
		for i, unique := range p.ids {
			row := h.read(t, unique)
			initial := p.initial[unique]
			if row.State.Unit != p.last[i].Unit || row.State.Charge != 1_000_000-int64((p.round+1)/2) || row.Revision != initial.Revision+p.round || row.State.Generation != initial.State.Generation || row.State.Executor != initial.State.Executor {
				t.Fatal("final authority/charge/revision disagrees with accepted rounds")
			}
			expected := p.expected[row.State.Unit.ID]
			req := p.requests[row.State.Unit.ID]
			encoded, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(encoded)
			expected.State.Last = state.Receipt{Key: state.Key{BattleID: req.Commit.BattleID, Round: p.round, UnitID: row.State.Unit.ID}, Digest: hex.EncodeToString(hash[:]), ExpectedRevision: req.ExpectedRevision, Revision: expected.Revision}
			if expected != row {
				t.Fatal("final full business receipt differs from last real request")
			}
			h.assertRawMongo(t, expected)
			final[unique] = row
		}
	}
	checkOwnerEvidenceRoundTrip(t, final)
	return final
}
