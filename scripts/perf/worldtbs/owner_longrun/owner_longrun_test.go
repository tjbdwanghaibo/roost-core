//go:build worldtbsownerperf && worldtbsownerlongrun

package handler_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
)

const ownerLongProtocol = "worldtbs.owner.longrun.v1"

type ownerLongConfig struct {
	Profile         string `json:"profile"`
	Mode            string `json:"mode"`
	Stage           string `json:"stage"`
	Repeat          int    `json:"repeat"`
	Seconds         int    `json:"seconds"`
	CooldownSeconds int    `json:"cooldown_seconds"`
}

func ownerLongShapeFor(c ownerLongConfig) (ownerOpenConfig, ownerOpenShape, error) {
	base := ownerOpenConfig{Profile: c.Profile, Mode: c.Mode, Stage: c.Stage, Repeat: c.Repeat}
	shape, err := ownerOpenShapeFor(base)
	if err != nil {
		return base, shape, err
	}
	if c.Repeat != 0 || (c.Stage != "target" && c.Stage != "smoke") {
		return base, shape, fmt.Errorf("invalid diagnostic stage/repeat")
	}
	if c.Stage == "smoke" {
		if c.Seconds != 12 || c.CooldownSeconds != 2 {
			return base, shape, fmt.Errorf("invalid diagnostic smoke duration")
		}
	} else if c.Seconds < 180 || c.Seconds > 3600 || c.CooldownSeconds != 30 {
		return base, shape, fmt.Errorf("invalid diagnostic duration/cooldown")
	}
	shape.Seconds = c.Seconds
	planned := (shape.Seconds*shape.RateN + shape.RateD - 1) / shape.RateD
	if c.Mode == "steady" && planned+shape.Warmup >= 1026 {
		return base, shape, fmt.Errorf("steady would include expired states")
	}
	return base, shape, nil
}

type ownerLongMemory struct {
	ownerOpenMemory
	HeapObjects  uint64 `json:"heap_objects"`
	HeapIdle     uint64 `json:"heap_idle"`
	HeapReleased uint64 `json:"heap_released"`
	HeapSys      uint64 `json:"heap_sys"`
	StackInuse   uint64 `json:"stack_inuse"`
	Sys          uint64 `json:"sys"`
	Mallocs      uint64 `json:"mallocs"`
	Frees        uint64 `json:"frees"`
	PauseTotalNS uint64 `json:"gc_pause_total_ns"`
	ForcedGCs    uint32 `json:"forced_gc_cycles"`
	Goroutines   int    `json:"goroutines"`
}

type ownerLongPhase struct {
	Name     string `json:"name"`
	AtNS     int64  `json:"at_ns"`
	Entities int    `json:"entities"`
}

// This observer intentionally includes startup and the post-cleanup period.
// Its bounded scalar records do not retain a fixture, controller or authority.
// The extra ReadMemStats/ps sampling is diagnostic overhead, not hidden work in
// the frozen formal benchmark. No forced collection is used anywhere here.
func TestWorldtbsOwnerLongRun(t *testing.T) {
	encoded := os.Getenv("ROOST_WORLDTBS_LONG_CONFIG")
	if encoded == "" {
		t.Skip("explicit long-run diagnostic configuration required")
	}
	var cfg ownerLongConfig
	if err := json.Unmarshal([]byte(encoded), &cfg); err != nil {
		t.Fatal(err)
	}
	base, shape, err := ownerLongShapeFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if (cfg.Stage == "smoke") != ownerPerfRace {
		t.Fatal("race/diagnostic stage mismatch")
	}
	root := os.Getenv("ROOST_WORLDTBS_WAL")
	if root == "" {
		t.Fatal("explicit diagnostic evidence root required")
	}
	origin := time.Now()
	var access atomic.Pointer[entity.ManagerAccess]
	var mu sync.Mutex
	capacity := shape.Seconds + cfg.CooldownSeconds + 180
	observations := make([]ownerLongMemory, 0, capacity)
	phases := make([]ownerLongPhase, 0, 16)
	errors := []string{}
	captures := 0
	mark := func(name string, at time.Time) {
		count := -1
		if value := access.Load(); value != nil {
			count = value.Len()
		}
		mu.Lock()
		phases = append(phases, ownerLongPhase{Name: name, AtNS: at.Sub(origin).Nanoseconds(), Entities: count})
		mu.Unlock()
	}
	sample := func() {
		value, err := ownerOpenMemoryAt(t.Context(), origin)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		// Reuse the ps reading but consistently use one MemStats read for all heap
		// fields in this richer observation, rather than mixing two GC epochs.
		value.HeapAlloc, value.HeapInuse, value.TotalAlloc, value.GCs = m.HeapAlloc, m.HeapInuse, m.TotalAlloc, m.NumGC
		value.AtNS = time.Since(origin).Nanoseconds()
		item := ownerLongMemory{ownerOpenMemory: value, HeapObjects: m.HeapObjects, HeapIdle: m.HeapIdle, HeapReleased: m.HeapReleased, HeapSys: m.HeapSys, StackInuse: m.StackInuse, Sys: m.Sys, Mallocs: m.Mallocs, Frees: m.Frees, PauseTotalNS: m.PauseTotalNs, ForcedGCs: m.NumForcedGC, Goroutines: runtime.NumGoroutine()}
		mu.Lock()
		defer mu.Unlock()
		item.Sequence = captures
		captures++
		if err != nil {
			errors = append(errors, err.Error())
			return
		}
		if len(observations) == cap(observations) {
			errors = append(errors, "resource observation capacity exhausted")
			return
		}
		observations = append(observations, item)
	}
	mark("process_baseline", origin)
	sample()
	stop := make(chan struct{})
	done := make(chan struct{})
	var stopOnce sync.Once
	stopAndJoin := func() { stopOnce.Do(func() { close(stop) }); <-done }
	defer stopAndJoin()
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				sample()
			case <-stop:
				sample()
				return
			case <-t.Context().Done():
				return
			}
		}
	}()
	// The fixture registers cleanup on the child, not on this parent. In
	// particular no closed fixture is held here by a growing cleanup closure list.
	executionOK := t.Run("lifetime", func(child *testing.T) {
		child.Cleanup(func() {
			mark("fixture_cleanup_finished", time.Now())
			access.Store(nil)
		})
		runOwnerOpen(child, base, shape, ownerOpenHooks{protocol: ownerLongProtocol, reportConfig: cfg,
			phase: func(name string, h *ownerFixture, at time.Time) {
				access.Store(h.access)
				mark(name, at)
			},
		})
	})
	mark("scope_released", time.Now())
	// Bind resource phases to this exact completed execution/authority evidence,
	// without retaining its potentially large serialized request array.
	acceptanceSHA := ""
	file, readErr := os.Open(filepath.Join(root, "openperf", "acceptance.json"))
	if readErr == nil {
		digest := sha256.New()
		_, readErr = io.Copy(digest, file)
		closeErr := file.Close()
		if readErr == nil {
			readErr = closeErr
		}
		if readErr == nil {
			acceptanceSHA = hex.EncodeToString(digest.Sum(nil))
		}
	}
	if readErr != nil {
		mu.Lock()
		errors = append(errors, "execution evidence digest: "+readErr.Error())
		mu.Unlock()
	}
	cooldownStart := time.Now()
	if err := ownerOpenUntil(t.Context(), cooldownStart.Add(time.Duration(cfg.CooldownSeconds)*time.Second)); err != nil {
		t.Error(err)
	}
	mark("natural_cooldown_finished", time.Now())
	stopAndJoin()
	writeOwnerJSON(t, filepath.Join(root, "long-observations.json"), map[string]any{
		"protocol": ownerLongProtocol, "config": cfg, "shape": shape, "execution_ok": executionOK,
		"acceptance_file_sha256": acceptanceSHA,
		"memory_samples":         observations, "phases": phases, "capture_count": captures, "capacity": capacity,
		"observation_errors": errors, "cooldown_elapsed_ns": time.Since(cooldownStart).Nanoseconds(),
		"forced_collection_requested": false, "performance_accepted": false,
		"sampling_period_ns": int64(time.Second), "observation_note": "additional bounded diagnostic ps/ReadMemStats observer; not formal instrumentation",
	})
	if !executionOK || len(errors) > 0 {
		t.Fatal("long-run execution/observations failed; evidence retained")
	}
}

func TestOwnerLongObserverDrain(t *testing.T) {
	stopped, entered, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var observers sync.WaitGroup
	var once sync.Once
	stop := func() { once.Do(func() { close(stopped) }) }
	observers.Add(1)
	go func() {
		defer observers.Done()
		<-stopped
		close(entered)
		<-release
	}()
	go func() { ownerOpenStopObservers(stop, &observers); close(joined) }()
	<-entered
	select {
	case <-joined:
		t.Fatal("observer drain returned with a callback still running")
	default:
	}
	close(release)
	<-joined
	ownerOpenStopObservers(stop, &observers)
}

func TestOwnerLongPlanBoundaries(t *testing.T) {
	for _, tc := range []struct {
		profile                  string
		seconds, expected, round int
		valid                    bool
	}{
		{"A", 600, 3600, 920, true}, {"B", 600, 450, 470, true},
		{"A", 670, 4020, 1025, true}, {"A", 671, 0, 0, false},
		{"B", 1340, 1005, 1025, true}, {"B", 1341, 0, 0, false},
	} {
		_, shape, err := ownerLongShapeFor(ownerLongConfig{Profile: tc.profile, Mode: "steady", Stage: "target", Seconds: tc.seconds, CooldownSeconds: 30})
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
		if err != nil {
			continue
		}
		count := len(ownerOpenOffsets(shape))
		if count*shape.Battles != tc.expected || count+shape.Warmup != tc.round {
			t.Fatalf("wrong diagnostic plan: %+v", tc)
		}
	}
	for _, cfg := range []ownerLongConfig{
		{Profile: "A", Mode: "steady", Stage: "overload", Seconds: 30, CooldownSeconds: 30},
		{Profile: "A", Mode: "steady", Stage: "target", Repeat: 1, Seconds: 600, CooldownSeconds: 30},
		{Profile: "A", Mode: "steady", Stage: "target", Seconds: 600, CooldownSeconds: 0},
		{Profile: "B", Mode: "lifecycle", Stage: "target", Seconds: 3601, CooldownSeconds: 30},
	} {
		if _, _, err := ownerLongShapeFor(cfg); err == nil {
			t.Fatal("invalid diagnostic config accepted", cfg)
		}
	}
	for _, profile := range []string{"A", "B"} {
		formal, err := ownerOpenShapeFor(ownerOpenConfig{Profile: profile, Mode: "steady", Stage: "target"})
		if err != nil || formal.Seconds != 180 || formal.Warmup != 20 {
			t.Fatal("formal protocol changed", err)
		}
	}
}
