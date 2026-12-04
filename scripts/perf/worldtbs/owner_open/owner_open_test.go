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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
)

type ownerOpenSample struct {
	Index      int                `json:"index"`
	Battle     int                `json:"battle"`
	Ordinal    int                `json:"ordinal"`
	PlannedNS  int64              `json:"planned_ns"`
	OfferedNS  int64              `json:"offered_ns"`
	DequeuedNS int64              `json:"dequeued_ns"`
	Status     string             `json:"status"`
	Error      string             `json:"error,omitempty"`
	Execution  ownerOpenExecution `json:"execution"`
}
type ownerOpenProjection struct {
	Sequence  int    `json:"sequence"`
	AtNS      int64  `json:"at_ns"`
	Unacked   uint64 `json:"wal_unacked"`
	Failures  uint64 `json:"projection_failures"`
	Conflicts uint64 `json:"fatal_projection_conflicts"`
	Rejected  uint64 `json:"admission_rejected"`
}
type ownerOpenMemory struct {
	Sequence   int    `json:"sequence"`
	AtNS       int64  `json:"at_ns"`
	RSS        uint64 `json:"rss_bytes"`
	HeapAlloc  uint64 `json:"heap_alloc"`
	HeapInuse  uint64 `json:"heap_inuse"`
	TotalAlloc uint64 `json:"total_alloc"`
	GCs        uint32 `json:"gc_cycles"`
}

func ownerOpenMemoryAt(ctx context.Context, origin time.Time) (ownerOpenMemory, error) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(probe, "ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return ownerOpenMemory{}, err
	}
	rss, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return ownerOpenMemory{}, err
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return ownerOpenMemory{AtNS: time.Since(origin).Nanoseconds(), RSS: rss * 1024, HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, TotalAlloc: m.TotalAlloc, GCs: m.NumGC}, nil
}
func ownerOpenProjectionAt(h *ownerFixture, origin time.Time) ownerOpenProjection {
	s := h.runtime.Projector.Stats()
	return ownerOpenProjection{AtNS: time.Since(origin).Nanoseconds(), Unacked: s.WALUnacked, Failures: s.ProjectionFailures, Conflicts: s.FatalProjectionConflicts, Rejected: s.AdmissionRejected}
}
func ownerOpenStatsClean(s engine.ProjectorStats) bool {
	return s.WALUnacked == 0 && s.ProjectionFailures == 0 && s.FatalProjectionConflicts == 0 && s.AdmissionRejected == 0
}

func TestWorldtbsOwnerOpenAcceptance(t *testing.T) {
	raw := os.Getenv("ROOST_WORLDTBS_OPEN_CONFIG")
	if raw == "" {
		t.Skip("explicit A+B open-loop acceptance configuration required")
	}
	var cfg ownerOpenConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	shape, err := ownerOpenShapeFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runOwnerOpen(t, cfg, shape, ownerOpenHooks{protocol: "worldtbs.owner.ab.v1"})
}

// Diagnostic entry points share the scheduling and business verifier, not the
// formal protocol/shape gate. Nil hooks leave the original observations intact.
type ownerOpenHooks struct {
	protocol     string
	reportConfig any
	phase        func(string, *ownerFixture, time.Time)
}

func (hooks ownerOpenHooks) mark(name string, h *ownerFixture, at time.Time) {
	if hooks.phase != nil {
		hooks.phase(name, h, at)
	}
}

func (hooks ownerOpenHooks) markNow(name string, h *ownerFixture) {
	if hooks.phase != nil {
		hooks.phase(name, h, time.Now())
	}
}

func (hooks ownerOpenHooks) markOffset(name string, h *ownerFixture, origin time.Time, ns int64) {
	if hooks.phase != nil {
		hooks.phase(name, h, origin.Add(time.Duration(ns)))
	}
}

func ownerOpenStopObservers(stop func(), observers *sync.WaitGroup) {
	stop()
	observers.Wait()
}

func runOwnerOpen(t *testing.T, cfg ownerOpenConfig, shape ownerOpenShape, hooks ownerOpenHooks) {
	t.Helper()
	if (cfg.Stage == "smoke") != ownerPerfRace {
		t.Fatal("only smoke may use race instrumentation")
	}
	if hooks.protocol == "" {
		t.Fatal("missing explicit execution protocol")
	}
	reportConfig := hooks.reportConfig
	if reportConfig == nil {
		reportConfig = cfg
	}
	h := openOwnerFixture(t, "openperf")
	hooks.markNow("runtime_ready", h)
	battles := ownerOpenBattles(t, h, shape.Battles, shape.Units)
	hooks.markNow("battles_open", h)
	for round := 0; round < shape.Warmup; round++ {
		var wg sync.WaitGroup
		errors := make([]error, len(battles))
		for i, p := range battles {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				_, errors[index] = ownerOpenStep(t.Context(), p, cfg.Mode, shape.States, time.Now())
			}(i)
		}
		wg.Wait()
		for _, err := range errors {
			if err != nil {
				t.Fatal("warmup", err)
			}
		}
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial := ownerRows{}
	for _, p := range battles {
		for _, id := range p.ids {
			initial[id] = h.read(t, id)
		}
	}
	writeOwnerJSON(t, filepath.Join(h.root, "measurement-start.json"), initial)
	hooks.markNow("warmup_complete", h)
	offsets := ownerOpenOffsets(shape)
	samples := make([]ownerOpenSample, len(offsets)*shape.Battles)
	for ordinal, offset := range offsets {
		for battle := range battles {
			index := ordinal*shape.Battles + battle
			samples[index] = ownerOpenSample{Index: index, Battle: battle, Ordinal: ordinal + 1, PlannedNS: offset, Status: "planned"}
		}
	}
	initialMemory, err := ownerOpenMemoryAt(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	initialMemoryAt := time.Now()
	origin := time.Now().Add(100 * time.Millisecond)
	initialMemory.AtNS = initialMemoryAt.Sub(origin).Nanoseconds()
	duration := time.Duration(shape.Seconds) * time.Second
	loadStop := origin.Add(duration)
	hooks.mark("load_start", h, origin)
	runCtx, cancel := context.WithDeadline(t.Context(), loadStop.Add(30*time.Second))
	defer cancel()
	queues := make([]*ownerOpenQueue, len(battles))
	for index, p := range battles {
		fenced := false
		queues[index] = ownerOpenNewQueue(func(sampleIndex int) {
			sample := &samples[sampleIndex]
			sample.DequeuedNS = time.Since(origin).Nanoseconds()
			if fenced {
				sample.Status = "fenced"
				sample.Error = "prior accepted execution failed"
				return
			}
			if err := runCtx.Err(); err != nil {
				sample.Status = "cancelled"
				sample.Error = err.Error()
				return
			}
			execution, err := ownerOpenStep(runCtx, p, cfg.Mode, shape.States, origin)
			sample.Execution = execution
			if err != nil {
				sample.Status = "error"
				sample.Error = err.Error()
				fenced = true
				return
			}
			sample.Status = "completed"
		})
	}
	// Observation arrays have explicit duration-derived capacity and retain only
	// scalar diagnostics, never request payloads. No forced GC during offered load.
	projectionCapacity := (shape.Seconds+50)*50 + 100
	memoryCapacity := shape.Seconds + 60
	projection := make([]ownerOpenProjection, 0, projectionCapacity)
	memory := make([]ownerOpenMemory, 0, memoryCapacity)
	projection = append(projection, ownerOpenProjectionAt(h, origin))
	memory = append(memory, initialMemory)
	projectionCaptures, memoryCaptures := 1, 1
	stopObservation := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopObservation) }) }
	var observers sync.WaitGroup
	defer ownerOpenStopObservers(stop, &observers)
	observers.Add(2)
	projectionOverflow, memoryOverflow := false, false
	memoryError := ""
	go func() {
		defer observers.Done()
		if ownerOpenUntil(t.Context(), origin) != nil {
			return
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		sample := func() {
			item := ownerOpenProjectionAt(h, origin)
			item.Sequence = projectionCaptures
			projectionCaptures++
			if len(projection) < cap(projection) {
				projection = append(projection, item)
			} else {
				projectionOverflow = true
			}
		}
		sample()
		for {
			select {
			case <-ticker.C:
				sample()
			case <-stopObservation:
				sample()
				return
			case <-t.Context().Done():
				return
			}
		}
	}()
	go func() {
		defer observers.Done()
		if ownerOpenUntil(t.Context(), origin) != nil {
			return
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		sample := func() {
			item, err := ownerOpenMemoryAt(t.Context(), origin)
			item.Sequence = memoryCaptures
			memoryCaptures++
			if err != nil {
				memoryError = err.Error()
				return
			}
			if len(memory) < cap(memory) {
				memory = append(memory, item)
			} else {
				memoryOverflow = true
			}
		}
		sample()
		for {
			select {
			case <-ticker.C:
				sample()
			case <-stopObservation:
				sample()
				return
			case <-t.Context().Done():
				return
			}
		}
	}()
	// No ticker-driven request loss and no waiting for a previous battle/round.
	// Simultaneous planned arrivals are ordered by battle index only for dispatch.
	for index := range samples {
		sample := &samples[index]
		if err := ownerOpenUntil(runCtx, origin.Add(time.Duration(sample.PlannedNS))); err != nil {
			sample.Status = "cancelled"
			sample.Error = err.Error()
			sample.OfferedNS = time.Since(origin).Nanoseconds()
			continue
		}
		sample.OfferedNS = time.Since(origin).Nanoseconds()
		if sample.OfferedNS >= int64(duration) {
			sample.Status = "late"
			continue
		}
		sample.Status = "queued"
		if !queues[sample.Battle].offer(index) {
			sample.Status = "busy"
		}
	}
	dispatchEndNS := time.Since(origin).Nanoseconds()
	for _, q := range queues {
		close(q.requests)
	}
	allDone := make(chan struct{})
	go func() {
		defer close(allDone)
		for _, q := range queues {
			<-q.done
		}
	}()
	_ = ownerOpenUntil(t.Context(), loadStop)
	hooks.mark("load_stop", h, loadStop)
	drainTimedOut := false
	select {
	case <-allDone:
	case <-runCtx.Done():
		drainTimedOut = true
		cancel()
		select {
		case <-allDone:
		case <-time.After(10 * time.Second):
			t.Fatal("workers failed to settle after the 30s drain deadline and diagnostic grace")
		}
	}
	settledNS := time.Since(origin).Nanoseconds()
	hooks.markOffset("settled", h, origin, settledNS)
	cancel()
	projectionAtStop := h.runtime.Projector.Stats()
	flushStarted := time.Now()
	flushCtx, flushCancel := context.WithTimeout(t.Context(), 10*time.Second)
	flushErr := h.runtime.Flush(flushCtx)
	flushCancel()
	flushNS := time.Since(flushStarted).Nanoseconds()
	flushedNS := time.Since(origin).Nanoseconds()
	ownerOpenStopObservers(stop, &observers)
	hooks.markOffset("flushed", h, origin, flushedNS)
	finalStats := h.runtime.Projector.Stats()
	executed := make([]int, len(battles))
	counts := map[string]int{}
	errors := []string{}
	for _, sample := range samples {
		counts[sample.Status]++
		if sample.Status == "completed" {
			executed[sample.Battle]++
		}
		if sample.Error != "" {
			errors = append(errors, fmt.Sprintf("request %d: %s", sample.Index, sample.Error))
		}
	}
	if flushErr != nil {
		errors = append(errors, "flush: "+flushErr.Error())
	}
	if !ownerOpenStatsClean(finalStats) {
		errors = append(errors, "final persistence statistics contain backlog or errors")
	}
	if projectionOverflow || memoryOverflow || memoryError != "" {
		errors = append(errors, "observation overflow/error: "+memoryError)
	}
	report := map[string]any{"protocol": hooks.protocol, "control_memory_candidates": ownerMemoryCandidates, "config": reportConfig, "shape": shape, "race": ownerPerfRace, "go_version": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0), "planned": len(samples), "samples": samples, "counts": counts, "warmup_rounds": shape.Warmup, "executed_per_battle": executed, "load_stop_ns": int64(duration), "dispatch_end_ns": dispatchEndNS, "settled_ns": settledNS, "flush_call_ns": flushNS, "flush_completed_ns": flushedNS, "drain_timed_out": drainTimedOut, "projection_before_flush": projectionAtStop, "final_projection_stats": finalStats, "projection_samples": projection, "memory_samples": memory, "projection_capacity": projectionCapacity, "memory_capacity": memoryCapacity, "projection_capture_count": projectionCaptures, "memory_capture_count": memoryCaptures, "observation_errors": errors, "open_loop": true, "queue_capacity_per_battle": 1, "worker_count_per_battle": 1, "fixed_phase": "all battles at t=0, half-open interval [0,duration)", "full_mongo_equality": false, "durability": "async append acknowledgement; stop-origin drain and flush separately measured"}
	writeOwnerJSON(t, filepath.Join(h.root, "acceptance.json"), report)
	if len(errors) > 0 {
		t.Fatal("open-loop execution/observation failed; partial evidence retained", errors)
	}
	final := ownerOpenVerifyFinal(t, h, battles, executed, shape.Warmup)
	writeOwnerJSON(t, filepath.Join(h.root, "authority.json"), final)
	encoded, err := os.ReadFile(filepath.Join(h.root, "authority.json"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(encoded)
	report["authority_file_sha256"] = hex.EncodeToString(digest[:])
	report["full_mongo_equality"] = true
	hooks.markNow("authority_verified", h)
	for _, p := range battles {
		if err := p.session.Close(); err != nil {
			t.Fatal(err)
		}
	}
	report["campaigns_closed"] = true
	hooks.markNow("campaigns_closed", h)
	writeOwnerJSON(t, filepath.Join(h.root, "acceptance.json"), report)
	t.Logf("open acceptance execution complete: profile=%s mode=%s stage=%s planned=%d completed=%d busy=%d stop_to_flushed=%s (SLO independently evaluated)", cfg.Profile, cfg.Mode, cfg.Stage, len(samples), counts["completed"], counts["busy"], time.Duration(flushedNS-int64(duration)))
}
