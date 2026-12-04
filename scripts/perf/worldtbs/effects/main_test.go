//go:build worldtbsperf

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/scripts/perf/worldtbs/internal/effectsbench"
)

func testConfig() config {
	return config{Shape: "pairs", Units: 4, States: 0, C: 1, Z: 2, P: 2, Warmup: 1, Samples: 2, MaxSeconds: 30, TimeoutSeconds: 30, Scenario: "solo"}
}

func TestFlagsAndCaps(t *testing.T) {
	c, err := flags(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Shape != "ring" || c.Units != 64 || c.States != 0 || c.C != 2 || c.Z != 2 || c.P != 2 || c.Warmup != 5 || c.Samples != 100 || c.MaxSeconds != 30 || c.TimeoutSeconds != 30 || c.Scenario != "solo" || c.ChainHops != 0 {
		t.Fatalf("wrong defaults %+v", c)
	}
	for _, args := range [][]string{{"-shape", "invalid"}, {"-units", "3"}, {"-units", "4098"}, {"-states", "17"}, {"-c", "0"}, {"-z", "1025"}, {"-p", "0"}, {"-warmup", "-1"}, {"-samples", "0"}, {"-samples", "100001"}, {"-max-seconds", "NaN"}, {"-max-seconds", "+Inf"}, {"-timeout-seconds", "0"}, {"-scenario", "open"}, {"-chain-hops", "2"}, {"-shape", "pairs", "-chain-hops", "1"}, {"-units", "8", "-chain-hops", "4"}, {"-cpu-profile", "same", "-alloc-profile", "same"}} {
		if _, err := flags(args, io.Discard); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if _, err := flags([]string{"-units", "10", "-chain-hops", "4", "-scenario", "mixed"}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestQuantilesNearestRank(t *testing.T) {
	s := summarize([]int64{10, 1, 8, 2, 9, 3, 7, 4, 6, 5})
	if *s.P50NS != 5 || *s.P95NS != 10 || *s.MaxNS != 10 || *s.MeanNS != 5.5 || s.P99NS != nil || s.P99Available {
		t.Fatalf("bad summary %+v", s)
	}
	v := make([]int64, 100)
	for i := range v {
		v[i] = int64(i + 1)
	}
	s = summarize(v)
	if *s.P50NS != 50 || *s.P95NS != 95 || *s.P99NS != 99 || !s.P99Available {
		t.Fatal("nearest rank incorrect")
	}
	if s := summarize(nil); s.Count != 0 || s.MeanNS != nil || s.P50NS != nil {
		t.Fatal("empty summary")
	}
}

func TestRuntimeCounterDeltas(t *testing.T) {
	s := rawSample{}
	if err := setDeltas(&s, counters{100, 20, 3}, counters{180, 29, 5}); err != nil {
		t.Fatal(err)
	}
	if s.AllocBytes != 80 || s.AllocObjects != 9 || s.GCCycles != 2 {
		t.Fatal("not exact counter subtraction")
	}
	if err := setDeltas(&s, counters{100, 20, 3}, counters{99, 20, 3}); err == nil {
		t.Fatal("accepted decreasing counters")
	}
	r, err := newMetricReader()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.read(); err != nil {
		t.Fatal(err)
	}
}

func TestHolderFreshHistoryAndForwarding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	u, p, err := effectsbench.Seeded(ctx, "pairs", 4, 8)
	if err != nil {
		t.Fatal(err)
	}
	s, err := worldtbs.NewMemoryStore(u)
	if err != nil {
		t.Fatal(err)
	}
	h := &holder{trace: true}
	if err := h.bind(s); err != nil {
		t.Fatal(err)
	}
	e, err := worldtbs.NewEngine(worldtbs.Config{ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 2, MaxAttempts: 1, CombatProfile: worldtbs.SkillCombatV2}, h)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var want string
	for i := 0; i < 2; i++ {
		if i > 0 {
			s, err = worldtbs.NewMemoryStore(u)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.bind(s); err != nil {
				t.Fatal(err)
			}
			if _, complete := h.Results(p.ID); complete {
				t.Fatal("reused previous history")
			}
			if h.ActivePlans() != 0 {
				t.Fatal("fresh store retained executions")
			}
		}
		r, err := e.Submit(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := r.Wait(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := effectsbench.Check(h, p, out); err != nil {
			t.Fatal(err)
		}
		if h.ActivePlans() != 0 {
			t.Fatal("Finish forwarding did not release execution")
		}
		digest, err := effectsbench.Digest(out)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = digest
		} else if want != digest {
			t.Fatal("fresh store receipt changed")
		}
		stages := h.stages()
		if stages.Begin.Count != 1 || stages.Commit.Count != 4 || stages.SealEffects.Count != 2 {
			t.Fatalf("store history was reused or stage forwarding broken: %+v", stages)
		}
	}
}

func TestHolderRefusesPendingRebind(t *testing.T) {
	u, err := effectsbench.BaseUnits("pairs", 2)
	if err != nil {
		t.Fatal(err)
	}
	p, err := effectsbench.Plan("pairs", u, "pending", 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := worldtbs.NewMemoryStore(u)
	if err != nil {
		t.Fatal(err)
	}
	h := &holder{}
	if err := h.bind(s); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Begin(p); err != nil {
		t.Fatal(err)
	}
	fresh, err := worldtbs.NewMemoryStore(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bind(fresh); err == nil {
		t.Fatal("rebound pending plan")
	}
	if h.stages() != nil {
		t.Fatal("trace allocated on normal path")
	}
}

func TestRuntimeJSONFairnessSmoke(t *testing.T) {
	for _, scenario := range []string{"solo", "mixed", "after", "far"} {
		t.Run(scenario, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := runCLI([]string{"-shape", "pairs", "-units", "4", "-states", "8", "-scenario", scenario, "-warmup", "1", "-samples", "2", "-c", "1"}, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("exit %d: %s", status, stderr.String())
			}
			var r report
			decoder := json.NewDecoder(&stdout)
			if err := decoder.Decode(&r); err != nil {
				t.Fatal(err)
			}
			var extra any
			if err := decoder.Decode(&extra); err != io.EOF {
				t.Fatal("stdout was not exactly one object")
			}
			if r.Schema != schema || r.SampleCount != 2 || len(r.Samples) != 2 || len(r.InputSHA256) != 64 || len(r.ReceiptSHA256) != 64 || r.StopReason != "samples" || r.Error != "" {
				t.Fatalf("bad report %+v", r)
			}
			if r.Verification.WarmupsChecked != 1 || r.Verification.SamplesChecked != 2 || !r.Verification.NoPending || !r.Verification.LookupsEqual || !r.Verification.IdenticalRepeatedReceipts || r.Verification.CrossCChecked || r.Verification.IndependentFormulaOracle {
				t.Fatal("bad verification")
			}
			if r.Summary.Primary.P99NS != nil || r.Diagnostic || !r.OfficialLatencyEligible || r.GOMAXPROCS != 2 || r.GoVersion == "" {
				t.Fatal("bad metadata")
			}
			for _, s := range r.Samples {
				if s.SubmitWaitNS <= 0 || s.WholeSampleNS < s.SubmitWaitNS {
					t.Fatal("invalid hot clocks")
				}
				if scenario == "far" {
					if s.MainNS != nil || s.MainSubmitNS != nil {
						t.Fatal("far-only ran main")
					}
				} else {
					if s.MainNS == nil || s.MainSubmitNS == nil || *s.MainNS < *s.MainSubmitNS {
						t.Fatal("missing main admission duration")
					}
				}
				if scenario == "solo" {
					if s.FarNS != nil || r.Summary.PrimaryName != "main" {
						t.Fatal("solo far unexpected")
					}
				} else {
					if s.FarNS == nil || s.FarStartOffsetNS == nil || r.Summary.PrimaryName != "far" || s.SubmitWaitNS != *s.FarNS {
						t.Fatal("missing far timing")
					}
					if scenario == "mixed" && *s.FarStartOffsetNS < *s.MainSubmitNS {
						t.Fatal("far started before main admission")
					}
					if scenario == "after" && *s.FarStartOffsetNS < *s.MainNS {
						t.Fatal("after far preceded main completion")
					}
				}
			}
		})
	}
}

func TestRuntimeCrossCHashesAndChain(t *testing.T) {
	for _, hops := range []int{0, 1, 4} {
		t.Run(fmt.Sprint(hops), func(t *testing.T) {
			c := testConfig()
			c.Shape = "ring"
			c.Units = 10
			c.States = 16
			c.ChainHops = hops
			c.Scenario = "mixed"
			c.Warmup = 0
			c.Samples = 1
			a, err := execute(c)
			if err != nil {
				t.Fatal(err)
			}
			c.C = 2
			b, err := execute(c)
			if err != nil {
				t.Fatal(err)
			}
			if a.InputSHA256 != b.InputSHA256 || a.ReceiptSHA256 != b.ReceiptSHA256 {
				t.Fatal("C changed fixture or receipts")
			}
		})
	}
}

func TestFarFixtureSameWorldAcrossScenarios(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var previous fixture
	for i, scenario := range []string{"mixed", "after", "far"} {
		c := testConfig()
		c.Scenario = scenario
		f, err := makeFixture(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.Units) != c.Units+2 || len(f.Far.Members) != 2 || f.Far.Members[0].ID != worldtbs.UnitID(c.Units+100) || f.Far.Members[1].ID != worldtbs.UnitID(c.Units+101) {
			t.Fatal("bad far world")
		}
		if i > 0 && !reflect.DeepEqual(previous, f) {
			t.Fatal("scenario changed world/plan input")
		}
		previous = f
	}
}

func TestChainTargetsOppositeAndUnique(t *testing.T) {
	c := testConfig()
	c.Shape = "ring"
	c.Units = 10
	c.ChainHops = 4
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f, err := makeFixture(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Main.Chains) != 10 {
		t.Fatal("missing root chains")
	}
	for i, chain := range f.Main.Chains {
		if chain.Line != f.Main.Orders[i].Line || chain.RateBP != 10000 || len(chain.Targets) != 4 {
			t.Fatal("bad chain")
		}
		seen := map[worldtbs.UnitID]bool{f.Main.Orders[i].Source: true, f.Main.Orders[i].Target: true}
		for j, id := range chain.Targets {
			if id != f.Units[(i+3+2*j)%10].ID || seen[id] || f.Units[int(id)-1].Faction == f.Units[i].Faction {
				t.Fatal("invalid extra target")
			}
			seen[id] = true
		}
	}
}

func TestBudgetStopsBetweenSamples(t *testing.T) {
	c := testConfig()
	c.MaxSeconds = 1e-9
	c.Samples = 3
	c.Warmup = 0
	r, err := execute(c)
	if err != nil {
		t.Fatal(err)
	}
	if r.SampleCount != 1 || r.StopReason != "time_budget" || r.Verification.SamplesChecked != 1 {
		t.Fatalf("bad budget %+v", r)
	}
}

func TestProfileRefusesExistingFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.pprof")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cpu := range []bool{false, true} {
		c := testConfig()
		if cpu {
			c.CPUProfile = path
		} else {
			c.AllocProfile = path
		}
		if _, err := OptionalProfile(c); err == nil {
			t.Fatal("overwrote existing profile")
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "keep" {
			t.Fatal("existing file changed")
		}
	}
}

func TestDiagnosticTraceMetadata(t *testing.T) {
	c := testConfig()
	c.TraceStages = true
	c.Samples = 1
	c.Warmup = 0
	r, err := execute(c)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Diagnostic || r.OfficialLatencyEligible || r.StageScope == "disabled" || r.Samples[0].Stages == nil {
		t.Fatal("diagnostic trace not labeled")
	}
	if r.Samples[0].Stages.Begin.Count != 1 || r.Samples[0].Stages.SealEffects.Count != 2 || r.Samples[0].Stages.Commit.Count != 4 {
		t.Fatal("missing real stage counts")
	}
}

func TestJSONErrorNonzero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-units", "3"}, &stdout, &stderr); code == 0 {
		t.Fatal("invalid config succeeded")
	}
	var r report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Error == "" || r.Schema != schema || r.StopReason != "error" {
		t.Fatal("missing structured error")
	}
}
