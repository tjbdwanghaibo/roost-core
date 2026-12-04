//go:build worldtbsownerperf

package handler_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

type ownerPerfConfig struct {
	Mode    string  `json:"mode"`
	Battles int     `json:"battles"`
	Units   int     `json:"units_per_battle"`
	States  int     `json:"states_per_owner"`
	Warmup  int     `json:"warmup_rounds"`
	Rounds  int     `json:"minimum_measured_rounds"`
	Seconds float64 `json:"minimum_measured_seconds"`
	Smoke   bool    `json:"smoke"`
}
type ownerPerfSample struct {
	Phase         string  `json:"phase"`
	ActiveStates  int     `json:"active_states_per_owner"`
	Wave          int     `json:"wave"`
	Battle        int     `json:"battle"`
	Round         uint64  `json:"round"`
	StepNS        int64   `json:"step_ns"`
	OwnerCommitNS []int64 `json:"owner_commit_ns"`
}
type ownerPerfMemory struct {
	Phase      string                `json:"phase"`
	Wave       int                   `json:"wave"`
	HeapAlloc  uint64                `json:"heap_alloc"`
	HeapInuse  uint64                `json:"heap_inuse"`
	TotalAlloc uint64                `json:"total_alloc"`
	Objects    uint64                `json:"heap_objects"`
	GCs        uint32                `json:"gc_cycles"`
	Goroutines int                   `json:"goroutines"`
	RSSBytes   uint64                `json:"rss_bytes"`
	Projection engine.ProjectorStats `json:"projection"`
}
type ownerPerfBattle struct {
	session         *worldowners.Session
	campaign        *b.Campaign
	ids             []int64
	units           []w.Unit
	initial         ownerRows
	expected        map[w.UnitID]state.Snapshot
	requests        map[w.UnitID]state.CommitRequest
	last            []w.Outcome
	currentCommitNS []int64
	committed       int
	round           uint64
}

func ownerPerfSampleMemory(t *testing.T, h *ownerFixture, phase string, wave int) ownerPerfMemory {
	t.Helper()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatal(err)
	}
	rss, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return ownerPerfMemory{Phase: phase, Wave: wave, HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, TotalAlloc: m.TotalAlloc, Objects: m.HeapObjects, GCs: m.NumGC, Goroutines: runtime.NumGoroutine(), RSSBytes: rss * 1024, Projection: h.runtime.Projector.Stats()}
}
func ownerPerfRound(units []w.Unit, states int, round uint64) b.Round {
	result := b.Round{ID: "continuous.owner.load", Number: round}
	for i, u := range units {
		target := units[i^1].ID
		result.Orders = append(result.Orders, w.Order{Line: uint64(u.ID), Slot: 2, Phase: w.Clash, Source: u.ID, Target: target})
		if round%2 == 1 {
			result.Casts = append(result.Casts, w.Order{Line: b.VolleyLine | uint64(u.ID), Slot: 1, Phase: w.Intercept, Source: u.ID, Target: target})
		}
		if round%8 == 1 {
			for j := 0; j < states; j++ {
				intent := w.StatusIntent{ID: uint64(i*states + j + 1), Source: u.ID, Target: u.ID, Kind: w.EffectShield, Amount: 8, Rounds: 7}
				if j%2 == 1 {
					intent.Source = target
					intent.Kind = w.EffectDOT
					intent.Amount = 7
				}
				result.Statuses = append(result.Statuses, intent)
			}
		}
	}
	return result
}
func TestWorldtbsOwnerCommitBaseline(t *testing.T) {
	raw := os.Getenv("ROOST_WORLDTBS_PERF_CONFIG")
	if raw == "" {
		t.Skip("opt-in, bounded owner commit diagnostic")
	}
	var cfg ownerPerfConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if (cfg.Mode != "steady" && cfg.Mode != "lifecycle") || (cfg.Mode == "lifecycle" && cfg.States == 0) || cfg.Battles < 1 || cfg.Battles > 16 || cfg.Units < 2 || cfg.Units > 256 || cfg.Units%2 != 0 || cfg.Battles*cfg.Units > 4096 || (cfg.States != 0 && cfg.States != 8 && cfg.States != 16) || cfg.Warmup < 2 || cfg.Warmup > 100 || cfg.Rounds < 10 || cfg.Rounds > 1000 || cfg.Seconds < 0 || cfg.Seconds > 60 {
		t.Fatal("invalid bounded baseline config")
	}
	if cfg.Smoke != ownerPerfRace {
		t.Fatal("race build only for smoke, non-race only for measurement")
	}
	h := openOwnerFixture(t, "perf")
	memory := []ownerPerfMemory{ownerPerfSampleMemory(t, h, "runtime_ready", 0)}
	battles := make([]*ownerPerfBattle, cfg.Battles)
	for index := range battles {
		battle := &ownerPerfBattle{initial: ownerRows{}, expected: map[w.UnitID]state.Snapshot{}, requests: map[w.UnitID]state.CommitRequest{}}
		battles[index] = battle
		for i := 0; i < cfg.Units; i++ {
			unique := int64(100001 + index*cfg.Units + i)
			unit := ownerUnit(t, unique, int32(i%2+1))
			unit.Zone = w.ZoneID(i%16 + 1)
			unit.HP = w.MaxStat - 1_000_000
			unit.MaxHP = w.MaxStat
			unit.Power = 1000
			unit.Counter = 100
			unit.DamageType = combat.DamageTypePhysical
			unit.Armor = 100
			unit.Penetration = 40
			unit.CriticalChanceBP = 5000
			unit.CriticalMultiplierBP = 15000
			unit.VampBP = 2500
			unit.ReflectBP = 1000
			if _, err := h.owners.Bootstrap(t.Context(), unique, state.BootstrapRequest{Key: fmt.Sprintf("perf.unit.%d", unique), Unit: unit, Charge: 1_000_000}); err != nil {
				t.Fatal(err)
			}
			battle.ids = append(battle.ids, unique)
			battle.units = append(battle.units, unit)
		}
		session, err := h.owners.Open(t.Context(), battle.ids, func(_ context.Context, s *worldowners.Session) (func(), error) {
			units, charges, err := s.Inputs()
			if err != nil {
				return nil, err
			}
			battle.campaign, err = ownerNewSkillCampaign(h.registry, b.Config{Workers: 2, CombatProfile: w.SkillCombatV2, CombatSeed: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Commit: func(ctx context.Context, change b.OwnerCommit) error {
				previous, ok := battle.expected[change.Before.ID]
				cost := int64(battle.round % 2)
				if !ok || change.Before != previous.State.Unit || change.ChargeBefore != previous.State.Charge || change.ChargeAfter != previous.State.Charge-cost || change.Outcome.Unit.Round != battle.round {
					return fmt.Errorf("incorrect per-owner before/charge/round")
				}
				req := state.CommitRequest{ExpectedRevision: previous.Revision, Generation: previous.State.Generation, Executor: previous.State.Executor, Commit: change}
				start := time.Now()
				err := s.Commit(ctx, change)
				elapsed := time.Since(start).Nanoseconds()
				battle.currentCommitNS = append(battle.currentCommitNS, elapsed)
				if err == nil {
					battle.committed++
					previous.Revision++
					previous.State.Unit = change.Outcome.Unit
					previous.State.Charge = change.ChargeAfter
					battle.expected[change.Before.ID] = previous
					req.Commit.Outcome.Facts = slices.Clone(req.Commit.Outcome.Facts)
					battle.requests[change.Before.ID] = req
				}
				return err
			}}, units, charges)
			if err != nil {
				return nil, err
			}
			return battle.campaign.Close, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		battle.session = session
		t.Cleanup(func() {
			if err := session.Close(); err != nil {
				t.Error(err)
			}
		})
		for _, unique := range battle.ids {
			row := h.read(t, unique)
			battle.initial[unique] = row
			battle.expected[row.State.Unit.ID] = row
		}
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	samples := []ownerPerfSample{}
	var ownersChecked uint64
	var expired, casts, releases, measuredExpired, measuredApplied uint64
	runWave := func(wave int, measured bool) {
		type result struct {
			sample ownerPerfSample
			value  b.Result
			err    error
		}
		results := make([]result, len(battles))
		var group sync.WaitGroup
		for i, battle := range battles {
			group.Add(1)
			go func(index int, p *ownerPerfBattle) {
				defer group.Done()
				p.round++
				p.currentCommitNS = p.currentCommitNS[:0]
				round, err := ownerMeasuredRound(cfg.Mode, p.units, cfg.States, p.round) // preparation excluded from Step clock
				if err != nil {
					results[index].err = err
					return
				}
				phase, active, _, _ := ownerExpectedPhase(cfg.Mode, cfg.States, p.round)
				started := time.Now()
				value, err := p.campaign.Step(t.Context(), round)
				elapsed := time.Since(started).Nanoseconds()
				results[index] = result{ownerPerfSample{Phase: phase, ActiveStates: active, Wave: wave, Battle: index, Round: p.round, StepNS: elapsed, OwnerCommitNS: slices.Clone(p.currentCommitNS)}, value, err}
			}(i, battle)
		}
		group.Wait()
		for i, result := range results {
			if result.err != nil {
				t.Fatalf("%s workload failed: wave=%d battle=%d round=%d: %v", cfg.Mode, wave, i, battles[i].round, result.err)
			}
			battle := battles[i]
			wantStarted, wantReleased := 0, 0
			if battle.round%2 == 1 {
				wantStarted = cfg.Units
			} else {
				wantReleased = cfg.Units
			}
			if len(result.value.Started) != wantStarted || len(result.value.Released) != wantReleased || len(result.value.Cancelled) != 0 || len(result.value.Outcomes) != cfg.Units || len(result.sample.OwnerCommitNS) != cfg.Units {
				t.Fatal("wrong cast/owner/commit counts")
			}
			if result.value.Number != battle.round {
				t.Fatal("wrong outcome round")
			}
			got := battle.campaign.Units()
			if len(got) != cfg.Units {
				t.Fatal("lost campaign units")
			}
			for k, out := range result.value.Outcomes {
				if out.Unit != got[k] || out.Unit.Round != battle.round || out.Unit.HP == 0 {
					t.Fatal("published result differs from continuous state")
				}
				var effects struct {
					Buffs struct {
						Active []json.RawMessage `json:"active"`
					} `json:"buffs"`
				}
				if out.Unit.EffectsState != "" {
					if err := json.Unmarshal([]byte(out.Unit.EffectsState), &effects); err != nil {
						t.Fatal(err)
					}
				}
				_, wantActive, wantApplied, wantExpired := ownerExpectedPhase(cfg.Mode, cfg.States, battle.round)
				if len(effects.Buffs.Active) != wantActive {
					t.Fatal("measured state load changed")
				}
				actualExpired, actualApplied := 0, 0
				for _, fact := range out.Facts {
					if fact.Kind == w.FactEffectExpired {
						actualExpired++
					}
					if fact.Kind == w.FactEffectApplied {
						actualApplied++
					}
				}
				if actualExpired != wantExpired || actualApplied != wantApplied {
					t.Fatal("wrong owner effect expiry/refresh count")
				}
				expired += uint64(actualExpired)
				if measured {
					measuredExpired += uint64(actualExpired)
					measuredApplied += uint64(actualApplied)
				}
			}
			ownersChecked += uint64(cfg.Units)
			casts += uint64(wantStarted)
			releases += uint64(wantReleased)
			battle.last = result.value.Outcomes
			if measured {
				samples = append(samples, result.sample)
			}
		}
	}
	for wave := 1; wave <= cfg.Warmup; wave++ {
		runWave(wave, false)
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	memory = append(memory, ownerPerfSampleMemory(t, h, "measurement_start", 0))
	start := time.Now()
	probe := start
	waves := 0
	peakUnacked := uint64(0)
	for waves < cfg.Rounds || time.Since(start).Seconds() < cfg.Seconds {
		waves++
		runWave(waves, true)
		stats := h.runtime.Projector.Stats()
		peakUnacked = max(peakUnacked, stats.WALUnacked)
		if stats.FatalProjectionConflicts != 0 || stats.ProjectionFailures != 0 || stats.AdmissionRejected != 0 {
			t.Fatal("unexpected persistence failure/backpressure", stats)
		}
		if time.Since(probe) >= time.Second {
			memory = append(memory, ownerPerfSampleMemory(t, h, "running", waves))
			probe = time.Now()
		}
	}
	measuredNS := time.Since(start).Nanoseconds()
	flushStart := time.Now() // no RSS subprocess between load stop and Flush
	projectionAtStop := h.runtime.Projector.Stats()
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	flushNS := time.Since(flushStart).Nanoseconds()
	memory = append(memory, ownerPerfSampleMemory(t, h, "projection_drained", waves))
	finalStats := h.runtime.Projector.Stats()
	if finalStats.WALUnacked != 0 || finalStats.FatalProjectionConflicts != 0 || finalStats.ProjectionFailures != 0 || finalStats.AdmissionRejected != 0 {
		t.Fatal("final projection drain contains backlog/failure/rejection", finalStats)
	}
	final := ownerRows{}
	for _, battle := range battles {
		if battle.committed != (waves+cfg.Warmup)*cfg.Units {
			t.Fatal("missing/extra committed callbacks")
		}
		for i, unique := range battle.ids {
			row := h.read(t, unique)
			initial := battle.initial[unique]
			wantCharge := int64(1_000_000) - int64((battle.round+1)/2)
			if row.State.Unit != battle.last[i].Unit || row.State.Charge != wantCharge || row.Revision != initial.Revision+battle.round || row.State.Generation != initial.State.Generation || row.State.Executor != initial.State.Executor || row.State.Last.Revision != row.Revision || row.State.Last.Key.Round != battle.round {
				t.Fatal("final authority/charge/revision differs from workload")
			}
			expected := battle.expected[row.State.Unit.ID]
			req := battle.requests[row.State.Unit.ID]
			encoded, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(encoded)
			expected.State.Last = state.Receipt{Key: state.Key{BattleID: req.Commit.BattleID, Round: battle.round, UnitID: row.State.Unit.ID}, Digest: hex.EncodeToString(hash[:]), ExpectedRevision: req.ExpectedRevision, Revision: expected.Revision}
			if expected != row {
				t.Fatal("full final business receipt/projection differs from submitted request")
			}
			h.assertRawMongo(t, expected)
			final[unique] = row
		}
		if err := battle.session.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.Mode == "steady" && (measuredExpired != 0 || measuredApplied != 0) {
		t.Fatal("steady phase changed its fixed state population")
	}
	if cfg.Mode == "lifecycle" && (expired == 0 || measuredExpired == 0 || measuredApplied == 0) {
		t.Fatal("no natural expiry observed")
	}
	memory = append(memory, ownerPerfSampleMemory(t, h, "campaigns_closed", waves))
	runtime.GC()
	memory = append(memory, ownerPerfSampleMemory(t, h, "campaigns_closed_gc", waves))
	checkOwnerEvidenceRoundTrip(t, final)
	writeOwnerJSON(t, filepath.Join(h.root, "authority.json"), final)
	encoded, err := os.ReadFile(filepath.Join(h.root, "authority.json"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(encoded)
	info, _ := debug.ReadBuildInfo()
	report := map[string]any{"config": cfg, "race": ownerPerfRace, "gomaxprocs": runtime.GOMAXPROCS(0), "go_version": runtime.Version(), "build_info": info, "measured_waves": waves, "measured_rounds": waves * cfg.Battles, "measured_owner_commits": waves * cfg.Battles * cfg.Units, "owners_checked_all_phases": ownersChecked, "started_casts_all_phases": casts, "released_casts_all_phases": releases, "expired_effects_all_phases": expired, "measured_loop_ns": measuredNS, "post_loop_flush_wait_ns": flushNS, "peak_unacked_at_wave_boundary": peakUnacked, "samples": samples, "memory": memory, "authority_file_sha256": hex.EncodeToString(digest[:]), "projection_at_load_stop": projectionAtStop, "final_projection_stats": finalStats, "expired_effects_measured": measuredExpired, "applied_effects_measured": measuredApplied, "retained_sample_count": len(samples), "retained_latency_payload_bytes": int64(len(samples)) * int64(cfg.Units) * 8, "full_mongo_equality": true, "open_loop": false, "performance_accepted": false, "durability": "async append acknowledgement; projection separately drained", "workload": "pairs; one basic attack/owner/round and one paid cast/owner/two rounds; steady fixed shield/DOT within expiry window, or separately labelled nine-round lifecycle; v2 crit/reflect/vamp"}
	writeOwnerJSON(t, filepath.Join(h.root, "baseline.json"), report)
	t.Logf("owner baseline (%s): battles=%d units=%d states=%d waves=%d owner_commits=%d duration=%s projection_drain=%s", cfg.Mode, cfg.Battles, cfg.Units, cfg.States, waves, waves*cfg.Battles*cfg.Units, time.Duration(measuredNS), time.Duration(flushNS))
}
