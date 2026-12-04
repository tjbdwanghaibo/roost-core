//go:build worldtbsperf

// lifecycle is a bounded, closed-loop, no-orders v2 lifecycle diagnostic.
// It verifies natural status expiry against integer formulas, not against a
// second call to the production resolver. It is not a durable Commit benchmark.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
	"github.com/tjbdwanghaibo/roost-core/scripts/perf/worldtbs/internal/effectsbench"
)

type config struct {
	Mode       string  `json:"mode"`
	Battles    int     `json:"battles"`
	Units      int     `json:"units_per_battle"`
	States     int     `json:"initial_states_per_owner"`
	Rounds     int     `json:"minimum_rounds"`
	Seconds    float64 `json:"minimum_seconds"`
	Timeout    float64 `json:"timeout_seconds"`
	Workers    int     `json:"workers"`
	P          int     `json:"gomaxprocs"`
	ProbeEvery int     `json:"memory_probe_every_rounds"`
}

func (c config) validate() error {
	if (c.Mode != "engine" && c.Mode != "campaign") || c.Battles < 1 || c.Battles > 16 || c.Units < 2 || c.Units > 4096 || c.Units%2 != 0 || c.Units*c.Battles > 4096 || (c.States != 0 && c.States != 8 && c.States != 16) || c.Rounds < 1 || c.Rounds > 200000 || !(c.Seconds >= 0 && c.Seconds <= 600) || !(c.Timeout > 0 && c.Timeout <= 1200) || c.Timeout <= c.Seconds || c.Workers < 1 || c.Workers > 16 || c.P < 1 || c.P > 64 || c.ProbeEvery < 0 {
		return fmt.Errorf("invalid bounded lifecycle configuration")
	}
	return nil
}

type battle struct {
	units    []w.Unit
	campaign *b.Campaign
}
type waveResult struct {
	out     []w.Outcome
	plan    w.Plan
	elapsed int64
	err     error
}
type report struct {
	Kind               string         `json:"kind"`
	Config             config         `json:"config"`
	Rounds             int            `json:"rounds_per_battle"`
	OwnersChecked      uint64         `json:"owner_results_checked"`
	ExpiryChecked      bool           `json:"expiry_checked"`
	FinalDigest        string         `json:"ordered_outcome_sha256"`
	PrefixDigests      map[int]string `json:"prefix_digests"`
	DurableCommit      bool           `json:"durable_commit"`
	FormulaOracle      bool           `json:"independent_no_orders_formula_oracle"`
	OpenLoop           bool           `json:"open_loop"`
	ProductionAccepted bool           `json:"production_performance_accepted"`
	WholeNS            int64          `json:"whole_run_ns"`
	MeasuredLoopNS     int64          `json:"measured_loop_ns"`
}

type memoryPoint struct {
	Kind        string  `json:"kind"`
	Phase       string  `json:"phase"`
	Iteration   int     `json:"iteration"`
	HeapAlloc   uint64  `json:"heap_alloc_bytes"`
	HeapInuse   uint64  `json:"heap_inuse_bytes"`
	HeapObjects uint64  `json:"heap_objects"`
	TotalAlloc  uint64  `json:"cumulative_alloc_bytes"`
	NumGC       uint32  `json:"gc_cycles"`
	Goroutines  int     `json:"goroutines"`
	RSS         *uint64 `json:"rss_bytes"`
	RSSError    string  `json:"rss_error,omitempty"`
}

func readRSS() (*uint64, error) {
	var value uint64
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		data, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			return nil, err
		}
		kb, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if err != nil {
			return nil, err
		}
		value = kb * 1024
	case "linux":
		data, err := os.ReadFile("/proc/self/statm")
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(data))
		if len(fields) < 2 {
			return nil, fmt.Errorf("short statm")
		}
		pages, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, err
		}
		value = pages * uint64(os.Getpagesize())
	default:
		return nil, fmt.Errorf("RSS collection unsupported on %s", runtime.GOOS)
	}
	return &value, nil
}
func sampleMemory(phase string, iteration int) memoryPoint {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	result := memoryPoint{Kind: "memory", Phase: phase, Iteration: iteration, HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapObjects: m.HeapObjects, TotalAlloc: m.TotalAlloc, NumGC: m.NumGC, Goroutines: runtime.NumGoroutine()}
	result.RSS, _ = readRSS()
	if result.RSS == nil {
		result.RSSError = "RSS unavailable; not treated as zero"
	}
	return result
}
func statePhase(states, iteration int) string {
	if states == 0 {
		return "no-effects"
	}
	if iteration <= 1024 {
		return "active"
	}
	if iteration == 1025 {
		return "expiry"
	}
	return "expired"
}
func expectedPools(states, iteration int) (hp, shield int64) {
	s, d := 0, 0
	for j := 0; j < states; j++ {
		if j%3 == 0 {
			s++
		}
		if j%3 == 1 {
			d++
		}
	}
	total := int64(min(iteration, 1024) * d * 7)
	granted := int64(s * 8)
	return w.MaxStat - 1_000_000 - max(int64(0), total-granted), max(int64(0), granted-total)
}

// Read-only DTOs: never fed into production, never used to synthesize state.
type effectDTO struct {
	Instance    uint64 `json:"i"`
	Kind        string `json:"k"`
	Intent      uint64 `json:"c"`
	Amount      int64  `json:"a,omitempty"`
	Balance     int64  `json:"b,omitempty"`
	DamageType  uint8  `json:"d,omitempty"`
	Penetration int64  `json:"p,omitempty"`
}
type buffDTO struct {
	Instance                             uint64
	Spec                                 json.RawMessage
	Stacks, Source, AppliedTick, DueTick int64
}
type stateDTO struct {
	Version int `json:"v"`
	Buffs   struct {
		Sequence   uint64    `json:"sequence"`
		TenacityBP int64     `json:"tenacity_bp,omitempty"`
		Active     []buffDTO `json:"active,omitempty"`
	} `json:"buffs"`
	Extras []effectDTO `json:"extras,omitempty"`
}

func verifyState(original, current w.Unit, states, iteration int, applied int64) (stateDTO, error) {
	var before, after stateDTO
	if states == 0 {
		if original.EffectsState != "" || current.EffectsState != "" {
			return before, fmt.Errorf("unexpected effects in d0")
		}
		return before, nil
	}
	if err := json.Unmarshal([]byte(original.EffectsState), &before); err != nil {
		return before, err
	}
	if err := json.Unmarshal([]byte(current.EffectsState), &after); err != nil {
		return before, err
	}
	if before.Version != 1 || before.Buffs.Sequence != uint64(states) || len(before.Buffs.Active) != states || len(before.Extras) != states || after.Version != 1 || after.Buffs.Sequence != before.Buffs.Sequence || after.Buffs.TenacityBP != 0 {
		return before, fmt.Errorf("state sequence/version/count changed")
	}
	count := states
	if iteration >= 1025 {
		count = 0
	}
	if len(after.Buffs.Active) != count || len(after.Extras) != count {
		return before, fmt.Errorf("active/extras residue at iteration %d", iteration)
	}
	dots := states / 3
	if states%3 == 2 {
		dots++
	}
	spent := int64(min(iteration, 1024) * dots * 7)
	for j, old := range before.Buffs.Active {
		extra := before.Extras[j]
		kind, amount := w.EffectShield, int64(8)
		if j%3 == 1 {
			kind, amount = w.EffectDOT, 7
		}
		if j%3 == 2 {
			kind, amount = w.EffectSilence, 0
		}
		if old.Instance != uint64(j+1) || extra.Instance != old.Instance || extra.Kind != kind || extra.Amount != amount || old.AppliedTick != 2 || old.DueTick != 1026 || old.Stacks != 1 {
			return before, fmt.Errorf("bootstrap identity/recipe differs")
		}
		if iteration >= 1025 {
			continue
		}
		now := after.Buffs.Active[j]
		if now.Instance != old.Instance || now.Source != old.Source || now.Stacks != old.Stacks || !bytes.Equal(now.Spec, old.Spec) || now.AppliedTick != applied || now.DueTick != applied+1024 {
			return before, fmt.Errorf("instance identity/tick differs")
		}
		if kind == w.EffectShield {
			extra.Balance = max(int64(0), 8-max(int64(0), spent-int64(j/3*8)))
		}
		if after.Extras[j] != extra {
			return before, fmt.Errorf("effect metadata/balance differs")
		}
	}
	return before, nil
}

// verify is intentionally independent of production status/expiry helpers.
// It applies only to this no-Orders/no-Chains/no-new-Statuses fixture.
func verify(original []w.Unit, out []w.Outcome, iteration, states int, round uint64) error {
	applied := int64(round) - int64(iteration) + 1
	if len(out) != len(original) {
		return fmt.Errorf("owner coverage: %d != %d", len(out), len(original))
	}
	hp, shield := expectedPools(states, iteration)
	oldHP, oldShield := expectedPools(states, iteration-1)
	dots := 0
	for j := 0; j < states; j++ {
		if j%3 == 1 {
			dots++
		}
	}
	if iteration > 1024 {
		dots = 0
	}
	expired := 0
	if iteration == 1025 {
		expired = states
	}
	for i, row := range out {
		want := original[i]
		want.Round = round
		want.HP = hp
		want.Shield = shield
		want.EffectsState = row.Unit.EffectsState
		if row.Unit != want {
			return fmt.Errorf("round %d owner %d immutable fields/pools differ: HP=%d shield=%d", round, row.Unit.ID, row.Unit.HP, row.Unit.Shield)
		}
		state, err := verifyState(original[i], row.Unit, states, iteration, applied)
		if err != nil {
			return fmt.Errorf("owner %d: %w", row.Unit.ID, err)
		}
		seenExpiry, seenAttempt := map[uint64]bool{}, map[uint64]bool{}
		attempts, exp := 0, 0
		var damage, absorbed int64
		for _, fact := range row.Facts {
			if fact.Unit != row.Unit.ID || fact.Round != round || fact.Effect == 0 || fact.Effect > uint64(states) || fact.Stage != "open" {
				return fmt.Errorf("fact identity differs")
			}
			extra := state.Extras[fact.Effect-1]
			buff := state.Buffs.Active[fact.Effect-1]
			if int64(fact.Source) != buff.Source {
				return fmt.Errorf("fact source changed")
			}
			if fact.Kind != w.FactEffectExpired && extra.Kind != w.EffectDOT {
				return fmt.Errorf("non-DOT instance emitted DOT")
			}
			switch fact.Kind {
			case w.FactEffectDOTAttempt:
				attempts++
				if fact.Amount != 7 || seenAttempt[fact.Effect] {
					return fmt.Errorf("DOT raw/identity changed")
				}
				seenAttempt[fact.Effect] = true
			case w.FactEffectDOTDamage:
				damage += fact.Amount
			case w.FactEffectDOTShield:
				absorbed += fact.Amount
			case w.FactEffectExpired:
				amount := int64(1)
				if extra.Kind == w.EffectShield {
					amount = 0
				}
				if fact.Amount != amount || seenExpiry[fact.Effect] {
					return fmt.Errorf("expired identity/amount changed")
				}
				seenExpiry[fact.Effect] = true
				exp++
			default:
				return fmt.Errorf("unexpected no-orders fact %q", fact.Kind)
			}
		}
		if attempts != dots || exp != expired || damage != oldHP-hp || absorbed != oldShield-shield {
			return fmt.Errorf("round %d owner %d DOT/expiry oracle mismatch: attempts=%d expiry=%d hpLoss=%d shieldLoss=%d", round, row.Unit.ID, attempts, exp, damage, absorbed)
		}
	}
	return nil
}
func execute(ctx context.Context, c config, destination io.Writer) (result report, err error) {
	if err = c.validate(); err != nil {
		return result, err
	}
	started := time.Now()
	result = report{Kind: "complete", Config: c, FormulaOracle: true, PrefixDigests: map[int]string{}}
	writer := bufio.NewWriterSize(destination, 64<<10)
	enc := json.NewEncoder(writer)
	emit := func(value any) error { return enc.Encode(value) }
	defer func() {
		if e := writer.Flush(); err == nil {
			err = e
		}
	}()
	if err = emit(map[string]any{"kind": "metadata", "schema": "worldtbs.lifecycle.v1", "config": c, "go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "actual_gomaxprocs": runtime.GOMAXPROCS(0), "durable_commit": false, "open_loop": false, "fixture": "no root orders, no new statuses; natural 1024-tick expiry", "clock_scope": "Submit+Wait or Campaign.Step; plan construction, oracle, hashing, output and memory probes outside per-call clocks", "memory_scope": "whole process including bounded driver state; sampled RSS/heap is not an exact peak", "diagnostic": true, "periodic_probes": c.ProbeEvery > 0, "probe_boundary": "between drained waves; active means effects are active, not in-flight execution; close delta includes driver/fixture release", "production_performance_accepted": false}); err != nil {
		return result, err
	}
	if err = emit(sampleMemory("before-bootstrap", 0)); err != nil {
		return result, err
	}
	initial, _, err := effectsbench.Seeded(ctx, "pairs", c.Units*c.Battles, c.States)
	if err != nil {
		return result, err
	}
	input, err := json.Marshal(initial)
	if err != nil {
		return result, err
	}
	inputHash := sha256.Sum256(input)
	input = nil
	if err = emit(map[string]any{"kind": "fixture", "initial_units_sha256": hex.EncodeToString(inputHash[:]), "initial_round": 1}); err != nil {
		return result, err
	}
	groups := make([]battle, c.Battles)
	var store *w.MemoryStore
	var engine *w.Engine
	closeAll := func() error {
		if engine != nil {
			engine.Close()
			engine = nil
		}
		var closeErr error
		if store != nil {
			closeErr = store.Close()
			store = nil
		}
		for i := range groups {
			if groups[i].campaign != nil {
				groups[i].campaign.Close()
				groups[i].campaign = nil
			}
		}
		return closeErr
	}
	defer func() { err = errors.Join(err, closeAll()) }()
	var program *skill.Program
	if c.Mode == "campaign" {
		definition, e := skill.Parse(skillcast.Definition("skill.worldtbs.lifecycle.volley"))
		if e != nil {
			return result, e
		}
		env := skill.DefaultCompileEnvironment()
		skillcast.ConfigureEnvironment(&env)
		var diagnostics []skill.Diagnostic
		program, diagnostics = skill.Compile(definition, env)
		if program == nil {
			return result, fmt.Errorf("compile: %v", diagnostics)
		}
	} else {
		store, err = w.NewMemoryStore(initial)
		if err != nil {
			return result, err
		}
		engine, err = w.NewEngine(w.Config{ZoneWorkers: c.Workers, ComputeWorkers: c.Workers, MaxActive: c.Battles, MaxAttempts: 1, CombatProfile: w.SkillCombatV2}, store)
		if err != nil {
			return result, err
		}
	}
	for i := range groups {
		groups[i].units = slices.Clone(initial[i*c.Units : (i+1)*c.Units])
		if c.Mode == "campaign" {
			charges := map[w.UnitID]int64{}
			for _, u := range groups[i].units {
				charges[u.ID] = 0
			}
			groups[i].campaign, err = b.New(b.Config{Program: program, Workers: c.Workers, CombatProfile: w.SkillCombatV2, CombatSeed: effectsbench.Seed}, groups[i].units, charges)
			if err != nil {
				return result, err
			}
			groups[i].units = groups[i].campaign.Units()
		}
	}
	if err = emit(sampleMemory("after-bootstrap", 0)); err != nil {
		return result, err
	}
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	measured := time.Now()
	for iteration := 1; ; iteration++ {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		outcomes := make([]waveResult, c.Battles)
		// Prepare all plans before launching workers, so a preparation error cannot
		// strand already-launched goroutines behind an unopened barrier.
		for i := range groups {
			round := uint64(iteration + 1)
			if c.Mode == "campaign" {
				round, err = groups[i].campaign.NextRound()
				if err != nil {
					return result, err
				}
				if round != uint64(iteration) {
					return result, fmt.Errorf("campaign next round skipped")
				}
			}
			p := w.Plan{ID: fmt.Sprintf("lifecycle.%d", i), Round: round, CombatProfile: w.SkillCombatV2, CombatSeed: effectsbench.Seed}
			for _, u := range groups[i].units {
				p.Members = append(p.Members, w.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
			}
			outcomes[i].plan = p
		}
		var ready, done sync.WaitGroup
		ready.Add(c.Battles)
		done.Add(c.Battles)
		start := make(chan struct{})
		for i := range groups {
			go func(i int) {
				defer done.Done()
				ready.Done()
				<-start
				t := time.Now()
				var e error
				if c.Mode == "engine" {
					var run *w.Run
					run, e = engine.Submit(ctx, outcomes[i].plan)
					if e == nil {
						outcomes[i].out, e = run.Wait(ctx)
					}
				} else {
					var row b.Result
					row, e = groups[i].campaign.Step(ctx, b.Round{ID: outcomes[i].plan.ID, Number: outcomes[i].plan.Round})
					outcomes[i].out = row.Outcomes
					outcomes[i].plan = row.Plan
				}
				outcomes[i].elapsed = time.Since(t).Nanoseconds()
				outcomes[i].err = e
			}(i)
		}
		ready.Wait()
		close(start)
		done.Wait()
		var waveErr error
		for _, row := range outcomes {
			waveErr = errors.Join(waveErr, row.err)
		}
		if waveErr != nil {
			return result, errors.Join(waveErr, closeAll())
		}
		if store != nil && store.ActivePlans() != 0 {
			return result, fmt.Errorf("finished wave retained active plans")
		}
		for i, row := range outcomes {
			expectedRound := uint64(iteration + 1)
			if c.Mode == "campaign" {
				expectedRound = uint64(iteration)
			}
			if row.plan.Round != expectedRound {
				return result, fmt.Errorf("returned plan clock differs")
			}
			if err = verify(initial[i*c.Units:(i+1)*c.Units], row.out, iteration, c.States, row.plan.Round); err != nil {
				return result, err
			}
			if c.Mode == "engine" {
				if err = effectsbench.Check(store, row.plan, row.out); err != nil {
					return result, err
				}
			} else {
				current := groups[i].campaign.Units()
				if len(current) != len(row.out) {
					return result, fmt.Errorf("campaign owner coverage")
				}
				for j, o := range row.out {
					if current[j] != o.Unit {
						return result, fmt.Errorf("campaign current state differs")
					}
					if balance, ok := groups[i].campaign.Charge(o.Unit.ID); !ok || balance != 0 {
						return result, fmt.Errorf("ordinary no-orders round changed charges")
					}
				}
			}
			for j, o := range row.out {
				groups[i].units[j] = o.Unit
			}
			if err = encoder.Encode(row.out); err != nil {
				return result, err
			}
			result.OwnersChecked += uint64(len(row.out))
			if err = emit(map[string]any{"kind": "sample", "iteration": iteration, "round": row.plan.Round, "battle": i, "phase": statePhase(c.States, iteration), "elapsed_ns": row.elapsed, "owners": len(row.out)}); err != nil {
				return result, err
			}
		}
		result.Rounds = iteration
		if iteration == 1 || iteration == 2 || iteration == 1024 || iteration == 1025 || iteration == c.Rounds {
			result.PrefixDigests[iteration] = hex.EncodeToString(hash.Sum(nil))
		}
		if c.ProbeEvery > 0 && (iteration%c.ProbeEvery == 0 || iteration == 1025) {
			if err = emit(sampleMemory(statePhase(c.States, iteration), iteration)); err != nil {
				return result, err
			}
			if err = writer.Flush(); err != nil {
				return result, err
			}
		}
		if iteration >= c.Rounds && time.Since(measured).Seconds() >= c.Seconds {
			break
		}
		if iteration >= 200000 {
			return result, fmt.Errorf("round ceiling reached before duration target")
		}
	}
	result.MeasuredLoopNS = time.Since(measured).Nanoseconds()
	result.FinalDigest = hex.EncodeToString(hash.Sum(nil))
	result.ExpiryChecked = c.States == 0 || result.Rounds >= 1025
	if err = emit(sampleMemory("drained-before-close", result.Rounds)); err != nil {
		return result, err
	}
	if err = closeAll(); err != nil {
		return result, err
	}
	groups = nil
	initial = nil
	program = nil
	if err = emit(sampleMemory("closed-before-gc", result.Rounds)); err != nil {
		return result, err
	}
	runtime.GC() // explicit reclamation diagnostic only, after all hot operations
	if err = emit(sampleMemory("closed-after-explicit-gc", result.Rounds)); err != nil {
		return result, err
	}
	result.WholeNS = time.Since(started).Nanoseconds()
	err = emit(result)
	return result, err
}
func main() {
	c := config{}
	flag.StringVar(&c.Mode, "mode", "engine", "engine or campaign (nil Commit, memory-only)")
	flag.IntVar(&c.Battles, "battles", 4, "disjoint groups, 1..16")
	flag.IntVar(&c.Units, "units", 64, "even owners per group; total <=4096")
	flag.IntVar(&c.States, "states", 16, "initial independent effects: 0,8,16")
	flag.IntVar(&c.Rounds, "rounds", 1100, "minimum continuous rounds per group")
	flag.Float64Var(&c.Seconds, "seconds", 30, "minimum closed-loop duration, 0..600 seconds")
	flag.Float64Var(&c.Timeout, "timeout", 180, "context deadline seconds; admitted work is drained afterwards")
	flag.IntVar(&c.Workers, "workers", 2, "zone/compute workers, per Campaign when in campaign mode")
	flag.IntVar(&c.P, "p", 2, "GOMAXPROCS")
	flag.IntVar(&c.ProbeEvery, "probe-every", 100, "memory/RSS probe every N rounds; 0 disables periodic diagnostic probes")
	flag.Parse()
	if err := c.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	runtime.GOMAXPROCS(c.P)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.Timeout*float64(time.Second)))
	defer cancel()
	if _, err := execute(ctx, c, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
