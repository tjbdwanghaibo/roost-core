package main

import (
	"context"
	"errors"
	"math"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe" // compile-time Sizeof only; no unsafe memory access

	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

const (
	ortPeriod     = time.Second
	ortThreshold  = 50 * time.Millisecond
	ortQueueCap   = 256 // > one second of two 60 Hz worlds; loss is never silent
	ortSpikeCap   = 4096
	ortMaxRetries = 2 // later periodic reads for a GC straddling a spike's end
)

var ortNames = [...]string{
	"/gc/heap/live:bytes", "/gc/heap/objects:objects", "/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/unused:bytes", "/memory/classes/heap/free:bytes", "/memory/classes/heap/released:bytes",
	"/gc/cycles/automatic:gc-cycles", "/sched/pauses/total/gc:seconds", "/sched/pauses/total/other:seconds", "/sched/latencies:seconds",
}

const ortHist = 7 // first histogram in ortNames

type ortEvent struct {
	end            time.Time
	work, lateness time.Duration
}

type ortPending struct{ index, tries int }

type ownerRuntimeObserver struct {
	cfg    benchConfig
	pool   *worker.Pool[job]
	cancel context.CancelFunc
	origin time.Time
	queue  chan ortEvent
	// Only threshold crossings touch this gate. TryRLock never waits for the
	// cancellation barrier; every accepted event happens-before final drain.
	gate                       sync.RWMutex
	closed                     bool
	triggers, afterClose, full atomic.Uint64
	stopOnce                   sync.Once
	stopErr                    error
	// Single writer: startup baseline, then the core worker, then publication
	// after pool.Stop has joined the worker. No disk I/O in the formal window.
	rep      ownerRuntimeReport
	buf      [len(ortNames)]metrics.Sample
	prev     [len(ortNames) - ortHist][]uint64 // cannot alias metrics.Read's reused histogram
	lastSlot int64
	gcStats  debug.GCStats
	pending  []ortPending
}

func startOwnerRuntime(parent context.Context, cfg benchConfig) (*ownerRuntimeObserver, error) {
	if parent == nil || cfg.s == nil || cfg.Seconds < 1 || cfg.Seconds > 1800 {
		return nil, errors.New("owner runtime: invalid bounded configuration")
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	sampleLimit := cfg.Seconds + 512 // includes bounded role startup, warmup and shutdown headroom
	o := &ownerRuntimeObserver{cfg: cfg, origin: time.Now(), queue: make(chan ortEvent, ortQueueCap)}
	o.rep = ownerRuntimeReport{
		SchemaVersion: 1, Scope: "shared-owner-process", PeriodNS: int64(ortPeriod), SpikeThresholdNS: int64(ortThreshold),
		SpikeLimit: ortSpikeCap, QueueLimit: ortQueueCap, SampleLimit: sampleLimit,
		HistogramMethod: "runtime/metrics raw interval count increments [bucketIndex,count], zero buckets omitted. Add -Inf and +Inf around histogramBoundsSec (seconds); native buckets [lo,hi). Baseline has no interval. Samples are bounded by adjacent readStartNS/readEndNS, not exact event times; scheduler samples concern any runnable goroutine in the process, not a particular world. retainedHistogramBackingBytes counts cumulative saved pair capacity through this row, after its metric read; fixedReportBackingBytes counts the two startup-reserved report arrays separately. Neither measures allocator rounding, total observer heap or RSS.",
		GCMethod:        "Trigger: in-window source tick with workNS+startLateNS >= spikeThresholdNS. Unix begin/schedule are projections from monotonic durations at end (assume a stable wall clock locally). Trigger batches only: debug.ReadGCStats reads the completed-cycle ring, not a trace. For [a,b], sum reported cycle pause totals after last end < a through first end >= b, inclusive. This is an upper bound on reported GC pause time attributable to the interval under consistent clocks; it includes time outside the interval. End markers inside are evidence of GC proximity, not duration or causation. Does not bound concurrent GC, GC assist or unrelated scheduling. A non-bracketed upper value is unavailable, not zero.",
		Samples:         make([]ownerRuntimeSample, 0, sampleLimit), Spikes: make([]ownerRuntimeSpike, 0, ortSpikeCap),
	}
	o.rep.FixedReportBackingBytes = uint64(cap(o.rep.Samples))*uint64(unsafe.Sizeof(ownerRuntimeSample{})) + uint64(cap(o.rep.Spikes))*uint64(unsafe.Sizeof(ownerRuntimeSpike{}))
	for i, n := range ortNames {
		o.buf[i].Name = n
	}
	if !o.sample("baseline") {
		return nil, errors.New("owner runtime: unsupported metrics or histogram layout")
	}
	ctx, cancel := context.WithCancel(parent)
	o.cancel = cancel
	o.pool = worker.NewPool(worker.PoolConfig{Name: "benchmark.owner-runtime", WorkerNum: 1, QueueCap: 1}, func(j job) { j() })
	o.pool.Start()
	if err := o.pool.TryDispatch(0, job(func() { o.loop(ctx) })); err != nil {
		cancel()
		o.pool.Stop()
		return nil, err
	}
	return o, nil
}

// ObserveTick is deliberately not a metrics reader. The caller filters ticks
// by SOURCE time before entry; filtering by end time would lose boundary ticks.
func (o *ownerRuntimeObserver) ObserveTick(end time.Time, work, startLate time.Duration) {
	if o == nil || work+startLate < ortThreshold {
		return
	}
	o.triggers.Add(1)
	if !o.gate.TryRLock() {
		o.afterClose.Add(1)
		return
	}
	defer o.gate.RUnlock()
	if o.closed {
		o.afterClose.Add(1)
		return
	}
	select {
	case o.queue <- ortEvent{end, work, startLate}:
	default:
		o.full.Add(1)
	}
}

func ortDelta(now, prev []uint64) (ownerRuntimeDelta, bool) {
	if len(now) != len(prev) {
		return nil, false
	}
	changed := 0
	for i, v := range now {
		if v < prev[i] {
			return nil, false
		}
		if v > prev[i] {
			changed++
		}
	}
	// Allocate the final retained backing just once, not a sequence of
	// doubling arrays; the exact capacity is independently auditable from JSON.
	d := make(ownerRuntimeDelta, 0, changed)
	for i, v := range now {
		if v > prev[i] {
			d = append(d, [2]uint64{uint64(i), v - prev[i]})
		}
	}
	return d, true
}

func (o *ownerRuntimeObserver) sample(kind string) bool {
	if len(o.rep.Samples) >= o.rep.SampleLimit {
		o.rep.Gaps.SampleOverflow++
		return false
	}
	start := time.Now()
	metrics.Read(o.buf[:])
	end := time.Now()
	s := ownerRuntimeSample{Kind: kind, ReadStartNS: start.UnixNano(), ReadEndNS: end.UnixNano(), ElapsedNS: int64(start.Sub(o.origin)), ReadDurationNS: int64(end.Sub(start))}
	s.Slot = s.ElapsedNS / int64(ortPeriod)
	var vals [ortHist]uint64
	for i := range vals {
		if o.buf[i].Value.Kind() != metrics.KindUint64 {
			return false
		}
		vals[i] = o.buf[i].Value.Uint64()
	}
	s.HeapLiveBytes, s.HeapObjects, s.HeapObjectBytes = vals[0], vals[1], vals[2]
	s.HeapInuseBytes, s.HeapFreeBytes, s.HeapReleasedBytes, s.AutoGCCycles = vals[2]+vals[3], vals[4], vals[5], vals[6]
	dst := [...]*ownerRuntimeDelta{&s.GCPauseDelta, &s.OtherPauseDelta, &s.SchedLatencyDelta}
	for i, dp := range dst {
		v := o.buf[ortHist+i].Value
		if v.Kind() != metrics.KindFloat64Histogram {
			return false
		}
		h := v.Float64Histogram()
		if kind == "baseline" {
			b := h.Buckets
			if len(b) < 2 || len(b) > 1024 || len(h.Counts) != len(b)-1 || !math.IsInf(b[0], -1) || !math.IsInf(b[len(b)-1], 1) {
				return false
			}
			for j := 1; j < len(b); j++ {
				if !(b[j] > b[j-1]) {
					return false
				}
			}
			if i == 0 {
				o.rep.HistogramBoundsSec = slices.Clone(b[1 : len(b)-1])
			} else if !slices.Equal(o.rep.HistogramBoundsSec, b[1:len(b)-1]) {
				return false
			}
			o.prev[i] = make([]uint64, len(h.Counts))
			*dp = ownerRuntimeDelta{}
		} else {
			var ok bool
			if *dp, ok = ortDelta(h.Counts, o.prev[i]); !ok {
				return false
			}
		}
	}
	// Commit all three baselines together, never partially advance on failure.
	for i := range dst {
		copy(o.prev[i], o.buf[ortHist+i].Value.Float64Histogram().Counts)
	}
	if s.Slot > o.lastSlot+1 {
		o.rep.Gaps.MissedPeriods += uint64(s.Slot - o.lastSlot - 1)
	}
	o.lastSlot = s.Slot
	if n := len(o.rep.Samples); n > 0 {
		s.RetainedHistogramBackingBytes = o.rep.Samples[n-1].RetainedHistogramBackingBytes
	}
	s.RetainedHistogramBackingBytes += uint64(cap(s.GCPauseDelta)+cap(s.OtherPauseDelta)+cap(s.SchedLatencyDelta)) * uint64(unsafe.Sizeof([2]uint64{}))
	o.rep.Samples = append(o.rep.Samples, s)
	return true
}

// Cycles partition the GCStats accounting, not time spent in concurrent GC.
// Scan monotonically ordered records, oldest first. The upper bound must
// include the *following* cycle, which can have an earlier pause in [a,b].
func ortGCInterval(g *debug.GCStats, a, b int64) ownerRuntimeGC {
	out := ownerRuntimeGC{Status: "history_gap"}
	if b < a || len(g.Pause) != len(g.PauseEnd) {
		out.Status = "clock_order"
		return out
	}
	var sum, last int64
	for i := len(g.Pause) - 1; i >= 0; i-- {
		e := g.PauseEnd[i].UnixNano()
		if e <= last || g.Pause[i] < 0 {
			return ownerRuntimeGC{Status: "clock_order"}
		}
		last = e
		switch {
		case e < a:
			out.PreviousEndNS = e
		case out.ThroughEndNS == 0:
			sum += int64(g.Pause[i])
			if e <= b {
				if out.InsideEnds == 0 {
					out.FirstInsideEndNS = e
				}
				out.InsideEnds++
				out.LastInsideEndNS = e
			}
			if e >= b {
				out.ThroughEndNS = e
			}
		}
	}
	switch {
	case out.PreviousEndNS == 0: // lack of recorded left anchor is not evidence of no GC
	case out.ThroughEndNS == 0:
		out.Status = "await_next_gc"
	default:
		out.Status = "bracketed"
		out.CyclePauseUpperNS = sum
	}
	return out
}

// Drain at most one queue's worth. With admission closed this drains them all;
// during a periodic sample this prevents an unbounded stream starving timing.
func (o *ownerRuntimeObserver) drainSpikes() {
	for range len(o.queue) {
		e := <-o.queue
		if len(o.rep.Spikes) >= o.rep.SpikeLimit {
			o.rep.Gaps.SpikeOverflow++
			continue
		}
		end := e.end.UnixNano()
		s := ownerRuntimeSpike{EndNS: end, WorkNS: int64(e.work), StartLateNS: int64(e.lateness), BeganNS: end - int64(e.work), ScheduledNS: end - int64(e.work+e.lateness), EndElapsedNS: int64(e.end.Sub(o.origin))}
		o.pending = append(o.pending, ortPending{index: len(o.rep.Spikes)})
		o.rep.Spikes = append(o.rep.Spikes, s)
	}
	if len(o.pending) == 0 {
		return
	}
	start := time.Now()
	debug.ReadGCStats(&o.gcStats)
	o.rep.MaxGCStatsReadNS = max(o.rep.MaxGCStatsReadNS, int64(time.Since(start)))
	o.rep.GCStatsReads++
	keep := o.pending[:0]
	for _, p := range o.pending {
		s := &o.rep.Spikes[p.index]
		for _, x := range [...]struct {
			g  *ownerRuntimeGC
			lo int64
		}{{&s.ScheduledGC, s.ScheduledNS}, {&s.WorkGC, s.BeganNS}} {
			if x.g.Status == "" || x.g.Status == "await_next_gc" {
				*x.g = ortGCInterval(&o.gcStats, x.lo, s.EndNS)
			}
		}
		if (s.ScheduledGC.Status == "await_next_gc" || s.WorkGC.Status == "await_next_gc") && p.tries < ortMaxRetries {
			p.tries++
			keep = append(keep, p)
		}
	}
	o.pending = keep
}

func (o *ownerRuntimeObserver) pass(kind string) {
	if !o.sample(kind) && len(o.rep.Samples) < o.rep.SampleLimit {
		o.rep.Gaps.InvalidMetricReads++
	}
	o.drainSpikes()
}

func (o *ownerRuntimeObserver) loop(ctx context.Context) {
	// One aligned timer, no catch-up bursts or manufactured nominal timestamps.
	t := time.NewTimer(time.Until(o.origin.Add(ortPeriod)))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			o.gate.Lock()
			o.closed = true
			o.gate.Unlock()
			o.pass("stop")
			o.rep.Drained = true
			return
		case <-t.C:
			o.pass("periodic")
			next := time.Since(o.origin)/ortPeriod + 1
			t.Reset(time.Until(o.origin.Add(next * ortPeriod)))
		}
	}
}

// Call after runOwner returns (all hook producers joined). Even if cancelled,
// publish partial evidence and fail explicitly for admission/coverage losses.
func (o *ownerRuntimeObserver) StopAndPublish() error {
	if o == nil {
		return nil
	}
	o.stopOnce.Do(func() {
		o.cancel()
		o.pool.Stop()
		r := &o.rep
		r.WindowStartNS, r.WindowEndNS = o.cfg.Window()
		if n := len(r.Samples); n >= 2 {
			first, last := r.Samples[0], r.Samples[n-1]
			r.WindowCovered = r.WindowEndNS > r.WindowStartNS && first.Kind == "baseline" && first.ReadEndNS <= r.WindowStartNS && last.Kind == "stop" && last.ReadStartNS >= r.WindowEndNS
		}
		r.Triggers = o.triggers.Load()
		r.Gaps.QueueFull, r.Gaps.AfterClose = o.full.Load(), o.afterClose.Load()
		for _, s := range r.Spikes {
			if s.ScheduledGC.Status != "bracketed" || s.WorkGC.Status != "bracketed" {
				r.Gaps.UnbracketedGC++
			}
		}
		var gap error
		g := r.Gaps
		if !r.Drained || !r.WindowCovered || g.QueueFull+g.AfterClose+g.MissedPeriods+g.SampleOverflow+g.SpikeOverflow+g.InvalidMetricReads > 0 || r.Triggers != uint64(len(r.Spikes))+g.QueueFull+g.AfterClose+g.SpikeOverflow {
			gap = errors.New("owner runtime: incomplete observation (see gaps)")
		}
		o.stopErr = errors.Join(gap, o.cfg.Publish("owner-runtime.json", r))
	})
	return o.stopErr
}
