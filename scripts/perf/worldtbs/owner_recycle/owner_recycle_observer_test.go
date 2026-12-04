//go:build worldtbsownerperf && worldtbsownerlongrun && worldtbsownerrecycle

package handler_test

import (
	"context"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

type ownerRecyclePhase struct {
	Name     string `json:"name"`
	Epoch    int    `json:"epoch"`
	AtNS     int64  `json:"at_ns"`
	Entities int    `json:"entities"`
}

// Scalar-only, bounded observer. It never accepts a fixture, accessor, campaign,
// registry or their methods. Its roots survive all child test scopes by design.
type ownerRecycleObserver struct {
	origin   time.Time
	ctx      context.Context
	mu       sync.Mutex
	sampleMu sync.Mutex
	samples  []ownerLongMemory
	phases   []ownerRecyclePhase
	errors   []string
	captures int
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

func ownerRecycleObserve(t *testing.T) *ownerRecycleObserver {
	o := &ownerRecycleObserver{origin: time.Now(), ctx: t.Context(), samples: make([]ownerLongMemory, 0, 2048), phases: make([]ownerRecyclePhase, 0, 96), stop: make(chan struct{}), done: make(chan struct{})}
	o.sample()
	go func() {
		defer close(o.done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				o.sample()
			case <-o.stop:
				o.sample()
				return
			case <-o.ctx.Done():
				return
			}
		}
	}()
	return o
}
func (o *ownerRecycleObserver) sample() {
	o.sampleMu.Lock()
	defer o.sampleMu.Unlock()
	value, err := ownerOpenMemoryAt(o.ctx, o.origin)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	value.HeapAlloc, value.HeapInuse, value.TotalAlloc, value.GCs = m.HeapAlloc, m.HeapInuse, m.TotalAlloc, m.NumGC
	value.AtNS = time.Since(o.origin).Nanoseconds()
	item := ownerLongMemory{ownerOpenMemory: value, HeapObjects: m.HeapObjects, HeapIdle: m.HeapIdle, HeapReleased: m.HeapReleased, HeapSys: m.HeapSys, StackInuse: m.StackInuse, Sys: m.Sys, Mallocs: m.Mallocs, Frees: m.Frees, PauseTotalNS: m.PauseTotalNs, ForcedGCs: m.NumForcedGC, Goroutines: runtime.NumGoroutine()}
	o.mu.Lock()
	defer o.mu.Unlock()
	item.Sequence = o.captures
	o.captures++
	if err != nil {
		o.errors = append(o.errors, err.Error())
		return
	}
	if len(o.samples) == cap(o.samples) {
		o.errors = append(o.errors, "observation capacity exceeded")
		return
	}
	o.samples = append(o.samples, item)
}
func (o *ownerRecycleObserver) markOnly(name string, epoch, entities int, at time.Time) {
	o.mu.Lock()
	if len(o.phases) == cap(o.phases) {
		o.errors = append(o.errors, "phase capacity exceeded")
	} else {
		o.phases = append(o.phases, ownerRecyclePhase{Name: name, Epoch: epoch, AtNS: at.Sub(o.origin).Nanoseconds(), Entities: entities})
	}
	o.mu.Unlock()
}
func (o *ownerRecycleObserver) mark(name string, epoch, entities int, at time.Time) {
	o.markOnly(name, epoch, entities, at)
	// Only non-timed lifecycle boundaries sample synchronously.
	o.sample()
}
func (o *ownerRecycleObserver) finish(t *testing.T, path string, cfg ownerRecycleConfig, plan ownerRecyclePlan, ok bool) {
	o.once.Do(func() { close(o.stop) })
	<-o.done
	o.mu.Lock()
	defer o.mu.Unlock()
	writeOwnerJSON(t, path, map[string]any{"protocol": ownerRecycleProtocol, "purpose": "repeated-close diagnostic, not formal AB acceptance", "performance_accepted": false, "config": cfg, "plan": plan, "execution_ok": ok && !t.Failed(), "pid": os.Getpid(), "control_memory_candidates": ownerMemoryCandidates, "race": ownerPerfRace, "gomaxprocs": runtime.GOMAXPROCS(-1), "critical_path_sampling": false, "sampling_period_ns": int64(time.Second), "forced_collection_requested": false, "samples": o.samples, "capture_count": o.captures, "capacity": cap(o.samples), "phases": o.phases, "observation_errors": o.errors})
	if len(o.errors) != 0 {
		t.Error(o.errors)
	}
}
