//go:build worldtbsperf

// effects measures deterministic v2 settlements on a persistent engine.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"runtime/metrics"
	"sort"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/scripts/perf/worldtbs/internal/effectsbench"
)

const schema = "worldtbs.effects.runtime.v1"

type config struct {
	Shape          string  `json:"shape"`
	Units          int     `json:"units"`
	States         int     `json:"states"`
	C              int     `json:"c"`
	Z              int     `json:"z"`
	P              int     `json:"p"`
	Warmup         int     `json:"warmup"`
	Samples        int     `json:"samples"`
	MaxSeconds     float64 `json:"max_seconds"`
	TimeoutSeconds float64 `json:"timeout_seconds"`
	CPUProfile     string  `json:"cpu_profile"`
	AllocProfile   string  `json:"alloc_profile"`
	TraceStages    bool    `json:"trace_stages"`
	Scenario       string  `json:"scenario"`
	ChainHops      int     `json:"chain_hops"`
}

func flags(args []string, stderr io.Writer) (config, error) {
	var c config
	f := flag.NewFlagSet("effects", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&c.Shape, "shape", "ring", "ring|pairs|star")
	f.IntVar(&c.Units, "units", 64, "even owners, 2..4096 (store budget may reject large manifests)")
	f.IntVar(&c.States, "states", 0, "persisted states per owner, 0..16")
	f.IntVar(&c.C, "c", 2, "compute workers, 1..1024")
	f.IntVar(&c.Z, "z", 2, "zone workers, 1..1024")
	f.IntVar(&c.P, "p", 2, "GOMAXPROCS, 1..1024")
	f.IntVar(&c.Warmup, "warmup", 5, "fully checked unreported warmup samples, 0..10000")
	f.IntVar(&c.Samples, "samples", 100, "measured samples, 1..100000")
	f.Float64Var(&c.MaxSeconds, "max-seconds", 30, "measured-phase wall budget in seconds, (0,3600], checked between samples")
	f.Float64Var(&c.TimeoutSeconds, "timeout-seconds", 30, "per-round timeout seconds, (0,3600]")
	f.StringVar(&c.CPUProfile, "cpu-profile", "", "diagnostic driver-inclusive CPU profile; path must not exist")
	f.StringVar(&c.AllocProfile, "alloc-profile", "", "diagnostic driver-inclusive sampled allocation profile; path must not exist")
	f.BoolVar(&c.TraceStages, "trace-stages", false, "diagnostic overlapping Begin/SealEffects/Commit timing")
	f.StringVar(&c.Scenario, "scenario", "solo", "solo|mixed|after|far; closed-loop, not open-loop QPS")
	f.IntVar(&c.ChainHops, "chain-hops", 0, "0|1|4; nonzero requires ring and units>=10")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	if f.NArg() != 0 {
		return c, fmt.Errorf("effects: unexpected positional arguments")
	}
	return c, validateConfig(c)
}
func validateConfig(c config) error {
	if c.Shape != "ring" && c.Shape != "pairs" && c.Shape != "star" {
		return fmt.Errorf("effects: invalid shape")
	}
	if c.Units < 2 || c.Units > 4096 || c.Units%2 != 0 || c.States < 0 || c.States > 16 {
		return fmt.Errorf("effects: units must be even in 2..4096; states in 0..16")
	}
	if c.C < 1 || c.C > 1024 || c.Z < 1 || c.Z > 1024 || c.P < 1 || c.P > 1024 {
		return fmt.Errorf("effects: c,z,p must be 1..1024")
	}
	if c.Warmup < 0 || c.Warmup > 10000 || c.Samples < 1 || c.Samples > 100000 {
		return fmt.Errorf("effects: warmup must be 0..10000; samples 1..100000")
	}
	for _, n := range []float64{c.MaxSeconds, c.TimeoutSeconds} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n > 3600 || n < float64(time.Nanosecond)/float64(time.Second) {
			return fmt.Errorf("effects: time limits must be finite, 1ns..3600s")
		}
	}
	if c.Scenario != "solo" && c.Scenario != "mixed" && c.Scenario != "after" && c.Scenario != "far" {
		return fmt.Errorf("effects: invalid scenario")
	}
	if c.ChainHops != 0 && c.ChainHops != 1 && c.ChainHops != 4 {
		return fmt.Errorf("effects: chain-hops must be 0,1,4")
	}
	if c.ChainHops != 0 && (c.Shape != "ring" || c.Units < 10) {
		return fmt.Errorf("effects: chains require ring, units>=10")
	}
	if c.CPUProfile != "" && c.CPUProfile == c.AllocProfile {
		return fmt.Errorf("effects: profile paths must differ")
	}
	return nil
}

type fixture struct {
	Units []worldtbs.Unit `json:"units"`
	Main  worldtbs.Plan   `json:"main_plan"`
	Far   *worldtbs.Plan  `json:"far_plan,omitempty"`
}

func makeFixture(ctx context.Context, c config) (fixture, error) {
	u, p, err := effectsbench.Seeded(ctx, c.Shape, c.Units, c.States)
	if err != nil {
		return fixture{}, err
	}
	if c.ChainHops != 0 {
		for i, o := range p.Orders {
			chain := worldtbs.Chain{Line: o.Line, RateBP: 10000}
			for j := 0; j < c.ChainHops; j++ {
				chain.Targets = append(chain.Targets, u[(i+3+2*j)%len(u)].ID)
			}
			p.Chains = append(p.Chains, chain)
		}
		p, err = worldtbs.NormalizePlan(p)
		if err != nil {
			return fixture{}, err
		}
		starts := make(map[worldtbs.UnitID]worldtbs.Unit, len(u))
		for _, unit := range u {
			starts[unit.ID] = unit
		}
		if err := worldtbs.ValidateRoster(p, starts); err != nil {
			return fixture{}, err
		}
	}
	f := fixture{Units: u, Main: p}
	if c.Scenario != "solo" {
		far, _, err := effectsbench.Seeded(ctx, "pairs", 2, 0)
		if err != nil {
			return fixture{}, err
		}
		// These empty-state Round1 snapshots were produced by the engine, not
		// handwritten effects JSON; only the disjoint IDs/routes are assigned.
		for i := range far {
			far[i].ID = worldtbs.UnitID(c.Units + 100 + i)
			far[i].Zone = worldtbs.ZoneID(15 + i)
		}
		fp, err := effectsbench.Plan("pairs", far, "effects-far", 2)
		if err != nil {
			return fixture{}, err
		}
		f.Units = append(f.Units, far...)
		f.Far = &fp
	}
	return f, nil
}
func jsonHash(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

type rawSample struct {
	Index            int          `json:"index"`
	SubmitWaitNS     int64        `json:"submit_wait_ns"`
	MainSubmitNS     *int64       `json:"main_submit_ns"`
	MainNS           *int64       `json:"main_ns"`
	FarNS            *int64       `json:"far_ns"`
	FarStartOffsetNS *int64       `json:"far_start_offset_ns"`
	WholeSampleNS    int64        `json:"whole_sample_ns"`
	AllocBytes       uint64       `json:"alloc_bytes"`
	AllocObjects     uint64       `json:"alloc_objects"`
	GCCycles         uint64       `json:"gc_cycles"`
	Stages           *stageReport `json:"stages,omitempty"`
}

type counters struct{ bytes, objects, gc uint64 }
type metricReader struct{ samples []metrics.Sample }

func newMetricReader() (*metricReader, error) {
	r := &metricReader{samples: []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}, {Name: "/gc/heap/allocs:objects"}, {Name: "/gc/cycles/total:gc-cycles"}}}
	_, err := r.read() // prime names and validate the current runtime before hot work
	return r, err
}
func (r *metricReader) read() (counters, error) {
	metrics.Read(r.samples)
	for _, s := range r.samples {
		if s.Value.Kind() != metrics.KindUint64 {
			return counters{}, fmt.Errorf("effects: runtime metric unavailable: %s", s.Name)
		}
	}
	return counters{r.samples[0].Value.Uint64(), r.samples[1].Value.Uint64(), r.samples[2].Value.Uint64()}, nil
}
func setDeltas(s *rawSample, before, after counters) error {
	if after.bytes < before.bytes || after.objects < before.objects || after.gc < before.gc {
		return fmt.Errorf("effects: runtime counters decreased")
	}
	s.AllocBytes, s.AllocObjects, s.GCCycles = after.bytes-before.bytes, after.objects-before.objects, after.gc-before.gc
	return nil
}

type waitResult struct {
	out []worldtbs.Outcome
	err error
	end time.Time
}

// hotSample never constructs a store or computes an external hash. The actual
// engine/store's proof replay and production hashes remain inside these clocks.
// Metrics enclose the whole scenario (both plans in mixed/after), not just far.
func hotSample(e *worldtbs.Engine, f fixture, c config, m *metricReader) (s rawSample, main, far []worldtbs.Outcome, err error) {
	timeout := time.Duration(c.TimeoutSeconds * float64(time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	mainDone := make(chan waitResult, 1)
	before, err := m.read()
	if err != nil {
		return s, nil, nil, err
	}
	start := time.Now()
	if c.Scenario == "far" {
		farStart := time.Now()
		offset := farStart.Sub(start).Nanoseconds()
		s.FarStartOffsetNS = &offset
		r, submitErr := e.Submit(ctx, *f.Far)
		if submitErr != nil {
			return s, nil, nil, submitErr
		}
		far, err = r.Wait(ctx)
		duration := time.Since(farStart).Nanoseconds()
		s.FarNS = &duration
	} else {
		mainStart := start
		r, submitErr := e.Submit(ctx, f.Main)
		admission := time.Since(mainStart).Nanoseconds()
		s.MainSubmitNS = &admission
		if submitErr != nil {
			return s, nil, nil, submitErr
		}
		if c.Scenario == "mixed" {
			// Timestamp main independently, never after the driver's far Wait.
			go func() { out, err := r.Wait(ctx); mainDone <- waitResult{out: out, err: err, end: time.Now()} }()
		} else {
			main, err = r.Wait(ctx)
			duration := time.Since(mainStart).Nanoseconds()
			s.MainNS = &duration
			if err != nil {
				return s, nil, nil, err
			}
		}
		if c.Scenario == "mixed" || c.Scenario == "after" {
			farCtx, farCancel := context.WithTimeout(context.Background(), timeout)
			defer farCancel()
			farStart := time.Now()
			offset := farStart.Sub(start).Nanoseconds()
			s.FarStartOffsetNS = &offset
			fr, farErr := e.Submit(farCtx, *f.Far)
			if farErr == nil {
				far, farErr = fr.Wait(farCtx)
			}
			duration := time.Since(farStart).Nanoseconds()
			s.FarNS = &duration
			if c.Scenario == "mixed" {
				result := <-mainDone
				main, err = result.out, result.err
				mainDuration := result.end.Sub(mainStart).Nanoseconds()
				s.MainNS = &mainDuration
			}
			if farErr != nil {
				return s, nil, nil, farErr
			}
		}
	}
	s.WholeSampleNS = time.Since(start).Nanoseconds()
	after, metricErr := m.read()
	if err != nil {
		return s, nil, nil, err
	}
	if metricErr != nil {
		return s, nil, nil, metricErr
	}
	if err = setDeltas(&s, before, after); err != nil {
		return s, nil, nil, err
	}
	if c.Scenario == "solo" {
		s.SubmitWaitNS = *s.MainNS
	} else {
		s.SubmitWaitNS = *s.FarNS
	}
	return s, main, far, nil
}

type latencySummary struct {
	Count        int      `json:"count"`
	P50NS        *int64   `json:"p50_ns"`
	P95NS        *int64   `json:"p95_ns"`
	P99NS        *int64   `json:"p99_ns"`
	P99Available bool     `json:"p99_available"`
	P99Note      string   `json:"p99_note"`
	MaxNS        *int64   `json:"max_ns"`
	MeanNS       *float64 `json:"mean_ns"`
}

func nearestRank(sorted []int64, q float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}
func summarize(v []int64) latencySummary {
	s := latencySummary{Count: len(v), P99Note: "unavailable: fewer than 100 samples"}
	if len(v) == 0 {
		return s
	}
	v = append([]int64(nil), v...)
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	p50, p95, max := nearestRank(v, .5), nearestRank(v, .95), v[len(v)-1]
	var total float64
	for _, x := range v {
		total += float64(x)
	}
	mean := total / float64(len(v))
	s.P50NS, s.P95NS, s.MaxNS, s.MeanNS = &p50, &p95, &max, &mean
	if len(v) >= 100 {
		p99 := nearestRank(v, .99)
		s.P99NS = &p99
		s.P99Available = true
		s.P99Note = "nearest-rank; sample count alone is not a confidence guarantee"
	}
	return s
}

type summary struct {
	PrimaryName              string         `json:"primary_name"`
	Primary                  latencySummary `json:"primary"`
	Main                     latencySummary `json:"main"`
	MainSubmit               latencySummary `json:"main_submit"`
	WholeSample              latencySummary `json:"whole_sample"`
	UnitsPerSettlementSecond float64        `json:"units_per_settlement_second"`
	SettlementUnitsPerSample int            `json:"settlement_units_per_sample"`
	ThroughputScope          string         `json:"throughput_scope"`
}

func summarizeSamples(raw []rawSample, c config) summary {
	var primary, main, submit, whole []int64
	var total int64
	for _, s := range raw {
		primary = append(primary, s.SubmitWaitNS)
		whole = append(whole, s.WholeSampleNS)
		total += s.SubmitWaitNS
		if s.MainNS != nil {
			main = append(main, *s.MainNS)
		}
		if s.MainSubmitNS != nil {
			submit = append(submit, *s.MainSubmitNS)
		}
	}
	name, units := "main", c.Units
	if c.Scenario != "solo" {
		name, units = "far", 2
	}
	out := summary{PrimaryName: name, Primary: summarize(primary), Main: summarize(main), MainSubmit: summarize(submit), WholeSample: summarize(whole), SettlementUnitsPerSample: units, ThroughputScope: "primary units / summed primary Submit-to-Wait seconds; not sustained end-to-end throughput or open-loop QPS"}
	if total > 0 {
		out.UnitsPerSettlementSecond = float64(units) * float64(len(raw)) * 1e9 / float64(total)
	}
	return out
}

type verification struct {
	WarmupsChecked             int  `json:"warmups_checked"`
	SamplesChecked             int  `json:"samples_checked"`
	ResultsEqual               bool `json:"results_equal"`
	LookupsEqual               bool `json:"lookups_equal"`
	FinalRoundsMembersHandoffs bool `json:"final_rounds_members_handoffs"`
	NoPending                  bool `json:"no_pending"`
	IdenticalRepeatedInputs    bool `json:"identical_repeated_inputs"`
	IdenticalRepeatedReceipts  bool `json:"identical_repeated_receipts"`
	CrossCChecked              bool `json:"cross_c_checked"`
	IndependentFormulaOracle   bool `json:"independent_formula_oracle"`
}
type report struct {
	Fixture                 fixtureMetadata `json:"fixture"`
	EndHeapObjects          *heapBoundary   `json:"end_heap_objects,omitempty"`
	Schema                  string          `json:"schema"`
	Config                  config          `json:"config"`
	InputSHA256             string          `json:"input_sha256"`
	ReceiptSHA256           string          `json:"receipt_sha256"`
	MainReceiptSHA256       string          `json:"main_receipt_sha256,omitempty"`
	FarReceiptSHA256        string          `json:"far_receipt_sha256,omitempty"`
	SampleCount             int             `json:"sample_count"`
	StopReason              string          `json:"stop_reason"`
	Samples                 []rawSample     `json:"samples"`
	Summary                 summary         `json:"summary"`
	WholeRunNS              int64           `json:"whole_run_ns"`
	MeasuredPhaseNS         int64           `json:"measured_phase_ns"`
	Verification            verification    `json:"verification"`
	GoVersion               string          `json:"go_version"`
	GOMAXPROCS              int             `json:"gomaxprocs"`
	MetricScope             string          `json:"metric_scope"`
	MetricNames             []string        `json:"metric_names"`
	BudgetScope             string          `json:"budget_scope"`
	ClockScope              string          `json:"clock_scope"`
	Diagnostic              bool            `json:"diagnostic"`
	OfficialLatencyEligible bool            `json:"official_latency_eligible"`
	ProfileScope            string          `json:"profile_scope"`
	StageScope              string          `json:"stage_scope"`
	MainAdmissionCaveat     string          `json:"main_admission_caveat"`
	Error                   string          `json:"error,omitempty"`
}

func execute(c config) (result report, err error) {
	wholeStart := time.Now()
	result = report{Schema: schema, Config: c, Samples: make([]rawSample, 0), GoVersion: runtime.Version(), StopReason: "samples"}
	defer func() { result.WholeRunNS = time.Since(wholeStart).Nanoseconds() }()
	if err = validateConfig(c); err != nil {
		return result, err
	}
	oldP := runtime.GOMAXPROCS(c.P)
	defer runtime.GOMAXPROCS(oldP)
	result.GOMAXPROCS = runtime.GOMAXPROCS(0)
	result.Diagnostic = c.CPUProfile != "" || c.AllocProfile != "" || c.TraceStages
	result.OfficialLatencyEligible = !result.Diagnostic
	result.ProfileScope = "disabled"
	if c.CPUProfile != "" || c.AllocProfile != "" {
		result.ProfileScope = "driver-inclusive: setup/bootstrap, warmup, store resets, measurement, verification and shutdown; allocation profile uses process-lifetime runtime sampling, not hot-scope exact allocation"
	}
	result.StageScope = "disabled"
	if c.TraceStages {
		result.StageScope = "diagnostic wrapper calls: Begin/SealEffects/Commit counts and sums; parallel intervals overlap, never sum as wall-time percentages"
	}
	result.MetricScope = "process-global runtime/metrics counter deltas around primary hot scope; includes concurrent runtime work, counters may be batched"
	if c.Scenario == "mixed" || c.Scenario == "after" {
		result.MetricScope = "process-global runtime/metrics counter deltas around BOTH main and far hot scopes plus intervening driver scheduling; not far-only allocations; counters may be batched"
	}
	result.MetricNames = []string{"/gc/heap/allocs:bytes", "/gc/heap/allocs:objects", "/gc/cycles/total:gc-cycles"}
	result.BudgetScope = "measured-phase wall time including sample resets and checks, excluding bootstrap/warmups; checked between samples; may overshoot by one whole sample"
	result.ClockScope = "Submit through Wait (including real production proof replay/hashes); excludes engine creation, store reset/bind, runtime metric reads, external hashes/checks and JSON I/O; mixed main completion timestamped by independent waiter"
	result.MainAdmissionCaveat = "closed-loop sequential trials; mixed far Submit starts only after main Submit returns; main_submit_ns records that blocking delay, not a scheduled arrival blocked before admission; not open-loop QPS"
	profile, err := OptionalProfile(c)
	if err != nil {
		return result, err
	}
	defer func() {
		if closeErr := profile.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.TimeoutSeconds*float64(time.Second)))
	f, err := makeFixture(ctx, c)
	cancel()
	if err != nil {
		return result, fmt.Errorf("fixture: %w", err)
	}
	result.InputSHA256, err = jsonHash(f)
	if err != nil {
		return result, err
	}
	result.Fixture = metadata(f, c)
	initial, err := worldtbs.NewMemoryStore(f.Units)
	if err != nil {
		return result, err
	}
	h := &holder{trace: c.TraceStages}
	if err = h.bind(initial); err != nil {
		return result, err
	}
	engine, err := worldtbs.NewEngine(worldtbs.Config{ZoneWorkers: c.Z, ComputeWorkers: c.C, MaxActive: 2, MaxAttempts: 1, CombatProfile: worldtbs.SkillCombatV2}, h)
	if err != nil {
		return result, err
	}
	defer engine.Close()
	m, err := newMetricReader()
	if err != nil {
		return result, err
	}
	var measuredStart time.Time
	for i := 0; i < c.Warmup+c.Samples; i++ {
		measured := i >= c.Warmup
		if measured {
			if measuredStart.IsZero() {
				measuredStart = time.Now()
			} else if time.Since(measuredStart) >= time.Duration(c.MaxSeconds*float64(time.Second)) {
				result.StopReason = "time_budget"
				break
			}
		}
		// Bind only after both prior Waits and ALL external checks completed.
		store, makeErr := worldtbs.NewMemoryStore(f.Units)
		if makeErr != nil {
			return result, makeErr
		}
		if err = h.bind(store); err != nil {
			return result, err
		}
		s, main, far, sampleErr := hotSample(engine, f, c, m)
		if sampleErr != nil {
			return result, fmt.Errorf("sample %d: %w", i, sampleErr)
		}
		s.Stages = h.stages()
		if err = checkStages(s.Stages, result.Fixture, c); err != nil {
			return result, err
		}
		mainDigest, farDigest := "", ""
		if c.Scenario != "far" {
			if err = effectsbench.Check(store, f.Main, main); err != nil {
				return result, err
			}
			mainDigest, err = effectsbench.Digest(main)
			if err != nil {
				return result, err
			}
		}
		if c.Scenario != "solo" {
			if err = effectsbench.Check(store, *f.Far, far); err != nil {
				return result, err
			}
			farDigest, err = effectsbench.Digest(far)
			if err != nil {
				return result, err
			}
		}
		inputDigest, hashErr := jsonHash(f)
		if hashErr != nil {
			return result, hashErr
		}
		if inputDigest != result.InputSHA256 {
			return result, fmt.Errorf("effects: fixture mutated")
		}
		var digest string
		if c.Scenario == "solo" {
			digest = mainDigest
		} else if c.Scenario == "far" {
			digest = farDigest
		} else {
			digest, err = jsonHash(struct{ Main, Far []worldtbs.Outcome }{main, far})
			if err != nil {
				return result, err
			}
		}
		if result.ReceiptSHA256 == "" {
			result.ReceiptSHA256 = digest
			result.MainReceiptSHA256 = mainDigest
			result.FarReceiptSHA256 = farDigest
		} else if result.ReceiptSHA256 != digest || result.MainReceiptSHA256 != mainDigest || result.FarReceiptSHA256 != farDigest {
			return result, fmt.Errorf("effects: receipts changed across identical repetitions")
		}
		if measured {
			s.Index = len(result.Samples)
			result.Samples = append(result.Samples, s)
			result.Verification.SamplesChecked++
		} else {
			result.Verification.WarmupsChecked++
		}
	}
	if !measuredStart.IsZero() {
		result.MeasuredPhaseNS = time.Since(measuredStart).Nanoseconds()
	}
	result.SampleCount = len(result.Samples)
	result.Summary = summarizeSamples(result.Samples, c)
	v := &result.Verification
	v.ResultsEqual, v.LookupsEqual, v.FinalRoundsMembersHandoffs, v.NoPending = true, true, true, true
	v.IdenticalRepeatedInputs, v.IdenticalRepeatedReceipts = true, true
	// A single process does not claim a cross-C comparison or formula oracle.
	engine.Close()
	result.EndHeapObjects, err = endHeapBoundary()
	if err != nil {
		return result, err
	}
	return result, nil
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	c, err := flags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	result := report{Schema: schema, Config: c, Samples: make([]rawSample, 0)}
	if err == nil {
		result, err = execute(c)
	}
	status := 0
	if err != nil {
		result.Error = err.Error()
		result.StopReason = "error"
		result.SampleCount = len(result.Samples)
		status = 1
		fmt.Fprintln(stderr, "effects:", err)
	}
	if encodeErr := json.NewEncoder(stdout).Encode(result); encodeErr != nil {
		fmt.Fprintln(stderr, "effects: encode:", encodeErr)
		return 1
	}
	return status
}
func main() { os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr)) }
