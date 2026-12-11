package main

// owner-runtime.json (schema 1), once per process, never once per room.
// All timestamps are Unix ns unless explicitly monotonic (elapsedNS). No IDs,
// trace/stack strings, errors from the environment, or user-provided labels.
//
// Integration: startOwnerRuntime(ctx, cfg) before runOwner; call
// ObserveTick(t.End, t.Work, t.StartLate) at EndStep for ticks whose source is
// in the formal window. Call StopAndPublish after all producers have stopped.
// Nil observer is the opt-out. Join startup, shutdown and publication errors.
// Independent readers must require the file for an opt-in trial, check gaps,
// and check that interval samples actually bracket the formal window.

type ownerRuntimeReport struct {
	SchemaVersion           int                  `json:"schemaVersion"`
	Scope                   string               `json:"scope"`
	WindowStartNS           int64                `json:"windowStartNS"`
	WindowEndNS             int64                `json:"windowEndNS"`
	WindowCovered           bool                 `json:"windowCovered"` // baseline completed by start, final read began at/after end
	PeriodNS                int64                `json:"periodNS"`
	SpikeThresholdNS        int64                `json:"spikeThresholdNS"`
	SpikeLimit              int                  `json:"spikeLimit"`
	SampleLimit             int                  `json:"sampleLimit"`
	QueueLimit              int                  `json:"queueLimit"`
	FixedReportBackingBytes uint64               `json:"fixedReportBackingBytes"` // sample and spike struct arrays reserved at startup only
	HistogramBoundsSec      []float64            `json:"histogramBoundsSec"`
	HistogramMethod         string               `json:"histogramMethod"`
	GCMethod                string               `json:"gcMethod"`
	Samples                 []ownerRuntimeSample `json:"samples"`
	Spikes                  []ownerRuntimeSpike  `json:"spikes"`
	Triggers                uint64               `json:"triggers"`
	GCStatsReads            uint64               `json:"gcStatsReads"`
	MaxGCStatsReadNS        int64                `json:"maxGCStatsReadNS"`
	Drained                 bool                 `json:"drained"`
	Gaps                    ownerRuntimeGaps     `json:"gaps"`
}

type ownerRuntimeGaps struct {
	MissedPeriods      uint64 `json:"missedPeriods"`
	SampleOverflow     uint64 `json:"sampleOverflow"`
	QueueFull          uint64 `json:"queueFull"`
	AfterClose         uint64 `json:"afterClose"`
	SpikeOverflow      uint64 `json:"spikeOverflow"`
	InvalidMetricReads uint64 `json:"invalidMetricReads"`
	UnbracketedGC      uint64 `json:"unbracketedGC"`
}

// Sparse pairs [native bucket index, count increment]. Finite interior edges
// in histogramBoundsSec, prepend -Inf and append +Inf. Bucket i is [i,i+1).
// Empty baseline deltas have no interval; empty later deltas mean no events.
type ownerRuntimeDelta [][2]uint64

type ownerRuntimeSample struct {
	Kind                          string            `json:"kind"` // baseline | periodic | stop
	ReadStartNS                   int64             `json:"readStartNS"`
	ReadEndNS                     int64             `json:"readEndNS"`
	ElapsedNS                     int64             `json:"elapsedNS"` // monotonic elapsed at read start since baseline origin
	ReadDurationNS                int64             `json:"readDurationNS"`
	RetainedHistogramBackingBytes uint64            `json:"retainedHistogramBackingBytes"` // cumulative capacity bytes of saved delta pairs through this row, after reading heap metrics
	Slot                          int64             `json:"slot"`                          // one-second monotonic slot since baseline origin
	HeapLiveBytes                 uint64            `json:"heapLiveBytes"`                 // marked live at previous GC
	HeapObjects                   uint64            `json:"heapObjects"`                   // live or unswept count
	HeapObjectBytes               uint64            `json:"heapObjectBytes"`               // live or unswept bytes
	HeapInuseBytes                uint64            `json:"heapInuseBytes"`                // object bytes + unused bytes in object spans
	HeapFreeBytes                 uint64            `json:"heapFreeBytes"`                 // idle heap retained
	HeapReleasedBytes             uint64            `json:"heapReleasedBytes"`
	AutoGCCycles                  uint64            `json:"autoGCCycles"` // cumulative count, not per-sample count
	GCPauseDelta                  ownerRuntimeDelta `json:"gcPauseDelta"`
	OtherPauseDelta               ownerRuntimeDelta `json:"otherPauseDelta"`
	SchedLatencyDelta             ownerRuntimeDelta `json:"schedLatencyDelta"`
}

// The first and last markers come from debug.GCStats.PauseEnd; per-cycle
// pause totals are NOT single continuous pauses. No reconstructed pause start.
type ownerRuntimeGC struct {
	Status            string `json:"status"`        // bracketed | history_gap | await_next_gc | clock_order
	PreviousEndNS     int64  `json:"previousEndNS"` // last cycle ending strictly before interval
	ThroughEndNS      int64  `json:"throughEndNS"`  // first cycle ending at or after interval end
	FirstInsideEndNS  int64  `json:"firstInsideEndNS"`
	LastInsideEndNS   int64  `json:"lastInsideEndNS"`
	InsideEnds        uint64 `json:"insideEnds"`        // observed cycle ends in closed query interval
	CyclePauseUpperNS int64  `json:"cyclePauseUpperNS"` // only valid if bracketed; includes straddling cycle
}

type ownerRuntimeSpike struct {
	ScheduledNS  int64          `json:"scheduledNS"` // end minus monotonic work and start lag, projected onto wall
	BeganNS      int64          `json:"beganNS"`     // end minus work
	EndNS        int64          `json:"endNS"`
	WorkNS       int64          `json:"workNS"`
	StartLateNS  int64          `json:"startLateNS"`
	EndElapsedNS int64          `json:"endElapsedNS"` // monotonic relative to baseline origin
	ScheduledGC  ownerRuntimeGC `json:"scheduledGC"`  // query [scheduledNS,endNS]
	WorkGC       ownerRuntimeGC `json:"workGC"`       // query [beganNS,endNS]
}
