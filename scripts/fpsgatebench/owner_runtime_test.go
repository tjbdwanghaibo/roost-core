package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestOwnerRuntimeHistogramInterval(t *testing.T) {
	prev := []uint64{10, 20, 30}
	now := []uint64{10, 22, 35}
	got, ok := ortDelta(now, prev)
	if !ok || cap(got) != len(got) || !slices.Equal(got, ownerRuntimeDelta{{1, 2}, {2, 5}}) {
		t.Fatalf("delta=%v ok=%v", got, ok)
	}
	if d, ok := ortDelta(prev, prev); !ok || d == nil || len(d) != 0 {
		t.Fatal("zero interval must encode []")
	}
	if _, ok := ortDelta(prev, now); ok {
		t.Fatal("accepted decreasing histogram")
	}
	if _, ok := ortDelta(prev[:1], now); ok {
		t.Fatal("accepted changed shape")
	}
}

func TestOwnerRuntimeGCCycleBrackets(t *testing.T) {
	// Newest first: cycle ending at 300 can already have paused in [201,220].
	// The total in that cycle is not the duration of a single continuous pause.
	g := debug.GCStats{PauseEnd: []time.Time{time.Unix(0, 300), time.Unix(0, 200), time.Unix(0, 100)}, Pause: []time.Duration{11, 2, 31}}
	cases := []struct {
		a, b                            int64
		status                          string
		prev, through, sum, first, last int64
		inside                          uint64
	}{
		{140, 220, "bracketed", 100, 300, 13, 200, 200, 1},
		{140, 199, "bracketed", 100, 200, 2, 0, 0, 0},
		{200, 300, "bracketed", 100, 300, 13, 200, 300, 2},
		{250, 325, "await_next_gc", 200, 0, 0, 300, 300, 1},
		{99, 150, "history_gap", 0, 200, 0, 100, 100, 1},
	}
	for _, c := range cases {
		v := ortGCInterval(&g, c.a, c.b)
		if v.Status != c.status || v.PreviousEndNS != c.prev || v.ThroughEndNS != c.through || v.CyclePauseUpperNS != c.sum || v.FirstInsideEndNS != c.first || v.LastInsideEndNS != c.last || v.InsideEnds != c.inside {
			t.Fatalf("[%d,%d]: %+v", c.a, c.b, v)
		}
	}
	g.PauseEnd[2] = time.Unix(0, 201)
	if v := ortGCInterval(&g, 140, 260); v.Status != "clock_order" || v.CyclePauseUpperNS != 0 {
		t.Fatal(v)
	}
}

func TestOwnerRuntimeTimestampedSamples(t *testing.T) {
	// Exercise the real 1 Hz timer and real metric descriptors without running
	// the benchmark, forcing GC or assuming a collection occurs in a short test.
	cfg := benchConfig{Seconds: 1, Dir: t.TempDir(), s: &benchState{}, Tickets: []string{"PRIVATE-CANARY-TICKET"}, RawURL: "PRIVATE-CANARY-URL"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o, err := startOwnerRuntime(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer o.StopAndPublish()
	started := time.Now()
	cfg.s.win.Store(&interval{StartNS: started.UnixNano(), EndNS: started.Add(time.Second).UnixNano()})
	time.Sleep(1050 * time.Millisecond)
	e := time.Now()
	o.ObserveTick(e, ortThreshold-time.Nanosecond, 0)
	o.ObserveTick(e, 18*time.Millisecond, 50*time.Millisecond)
	cancel()
	if err = o.StopAndPublish(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "owner-runtime.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("PRIVATE-CANARY")) || bytes.Contains(b, []byte(cfg.Dir)) {
		t.Fatal("private config serialized")
	}
	var r ownerRuntimeReport
	if err = json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.SchemaVersion != 1 || r.Scope != "shared-owner-process" || r.PeriodNS != int64(time.Second) || r.WindowStartNS != started.UnixNano() || !r.Drained || !r.WindowCovered || r.Triggers != 1 || len(r.Spikes) != 1 || r.GCStatsReads < 1 || r.GCStatsReads > 2 {
		t.Fatalf("wrong scope/count/timing: tr=%d reads=%d", r.Triggers, r.GCStatsReads)
	}
	s := r.Spikes[0]
	if s.WorkNS != 18e6 || s.StartLateNS != 50e6 || s.EndNS != e.UnixNano() || s.ScheduledNS != e.UnixNano()-68e6 || s.BeganNS != e.UnixNano()-18e6 || s.EndElapsedNS != int64(e.Sub(o.origin)) || s.WorkGC.Status == "" || s.ScheduledGC.Status == "" {
		t.Fatalf("bad trigger: %+v", s)
	}
	if len(r.Samples) < 3 || r.Samples[0].Kind != "baseline" || r.Samples[1].Kind != "periodic" || r.Samples[len(r.Samples)-1].Kind != "stop" {
		t.Fatalf("missing baseline/periodic/stop samples: %d", len(r.Samples))
	}
	if len(r.HistogramBoundsSec) < 2 || !slices.IsSorted(r.HistogramBoundsSec) {
		t.Fatal("missing bucket grid")
	}
	if r.FixedReportBackingBytes == 0 {
		t.Fatal("missing fixed report allocation")
	}
	var retained uint64
	for i, v := range r.Samples {
		// Compute from the delivered sparse arrays, not the capacities of decoded slices.
		retained += uint64(len(v.GCPauseDelta)+len(v.OtherPauseDelta)+len(v.SchedLatencyDelta)) * 16
		if v.RetainedHistogramBackingBytes != retained {
			t.Fatalf("row %d histogram backing=%d want %d", i, v.RetainedHistogramBackingBytes, retained)
		}
		if v.ReadStartNS <= 0 || v.ReadEndNS < v.ReadStartNS || v.ReadDurationNS < 0 || v.HeapObjects == 0 || v.HeapInuseBytes < v.HeapObjectBytes {
			t.Fatal("invalid sample", i)
		}
		if i > 0 && (v.ElapsedNS < r.Samples[i-1].ElapsedNS || v.AutoGCCycles < r.Samples[i-1].AutoGCCycles) {
			t.Fatal("counters/time regressed", i)
		}
		for _, d := range []ownerRuntimeDelta{v.GCPauseDelta, v.OtherPauseDelta, v.SchedLatencyDelta} {
			if d == nil || (i == 0 && len(d) != 0) {
				t.Fatal("invalid delta", i)
			}
			for j, x := range d {
				if x[1] == 0 || x[0] > uint64(len(r.HistogramBoundsSec)) || (j > 0 && d[j-1][0] >= x[0]) {
					t.Fatal("invalid sparse pair", i, x)
				}
			}
		}
	}
}

func TestOwnerRuntimeQueuesAndLimits(t *testing.T) {
	var nilObs *ownerRuntimeObserver
	nilObs.ObserveTick(time.Now(), time.Hour, 0)
	if err := nilObs.StopAndPublish(); err != nil {
		t.Fatal(err)
	}
	if _, err := startOwnerRuntime(context.Background(), benchConfig{}); err == nil {
		t.Fatal("accepted missing config")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := startOwnerRuntime(ctx, benchConfig{Seconds: 1, s: &benchState{}}); err == nil {
		t.Fatal("accepted pre-cancelled context")
	}
	// Deterministically fill a tiny test queue before its consumer runs.
	o := &ownerRuntimeObserver{origin: time.Now(), queue: make(chan ortEvent, 2), rep: ownerRuntimeReport{SpikeLimit: 1}}
	for range 3 {
		o.ObserveTick(o.origin, ortThreshold, 0)
	}
	o.drainSpikes()
	if o.triggers.Load() != 3 || o.full.Load() != 1 || len(o.rep.Spikes) != 1 || o.rep.Gaps.SpikeOverflow != 1 || o.rep.GCStatsReads != 1 {
		t.Fatal("incorrect cap/drop accounting")
	}
	o.closed = true
	o.ObserveTick(o.origin, ortThreshold, 0)
	if o.afterClose.Load() != 1 || len(o.queue) != 0 {
		t.Fatal("accepted trigger after close")
	}
	o.rep.SampleLimit = 0
	o.pass("stop")
	if o.rep.Gaps.SampleOverflow != 1 || o.rep.Gaps.InvalidMetricReads != 0 {
		t.Fatal("sample cap not reported")
	}
}

func TestOwnerRuntimeCancelsAndDrains(t *testing.T) {
	// Two worlds produce concurrently. Mutually exclusive with the consumer's
	// cancellation barrier: every trigger must be either classified or retained.
	cfg := benchConfig{Seconds: 1, Dir: t.TempDir(), s: &benchState{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o, err := startOwnerRuntime(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UnixNano()
	cfg.s.win.Store(&interval{StartNS: start, EndNS: start + 1})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				o.ObserveTick(time.Now(), ortThreshold, 0)
			}
		}()
	}
	cancel()
	wg.Wait()
	err = o.StopAndPublish()
	r := o.rep
	if !r.Drained || r.Triggers != 200 || uint64(len(r.Spikes))+r.Gaps.AfterClose != r.Triggers || len(o.queue) != 0 || r.Gaps.QueueFull != 0 {
		t.Fatal("lost accepted trigger on cancellation")
	}
	if (err != nil) != (r.Gaps.AfterClose > 0) {
		t.Fatalf("cancellation error=%v rejected=%d", err, r.Gaps.AfterClose)
	}
	if o.StopAndPublish() != err {
		t.Fatal("second stop changed error")
	}
}

func TestOwnerRuntimePartialWindowPublishedButFails(t *testing.T) {
	cfg := benchConfig{Seconds: 1, Dir: t.TempDir(), s: &benchState{}}
	o, err := startOwnerRuntime(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cfg.s.win.Store(&interval{StartNS: now.UnixNano(), EndNS: now.Add(time.Minute).UnixNano()})
	if err = o.StopAndPublish(); err == nil || o.rep.WindowCovered || !o.rep.Drained {
		t.Fatal("truncated formal window passed or was not drained")
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "owner-runtime.json")); err != nil {
		t.Fatal("partial evidence not published", err)
	}
}

func TestOwnerRuntimePublishFailure(t *testing.T) {
	cfg := benchConfig{Seconds: 1, Dir: filepath.Join(t.TempDir(), "absent"), s: &benchState{}}
	o, err := startOwnerRuntime(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = o.StopAndPublish(); !errors.Is(err, os.ErrNotExist) || !o.rep.Drained {
		t.Fatal("missing explicit I/O failure / drain")
	}
}
