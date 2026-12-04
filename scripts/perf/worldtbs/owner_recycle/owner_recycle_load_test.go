//go:build worldtbsownerperf && worldtbsownerlongrun && worldtbsownerrecycle

package handler_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func ownerRecycleParallelRound(t *testing.T, battles []*ownerPerfBattle, states int) {
	t.Helper()
	var group sync.WaitGroup
	failures := make([]error, len(battles))
	for i, p := range battles {
		group.Add(1)
		go func() {
			defer group.Done()
			_, failures[i] = ownerOpenStep(t.Context(), p, "lifecycle", states, time.Now())
		}()
	}
	group.Wait()
	for _, err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Main and disposal tail have separate raw request arrays, origins and timing
// summaries. Tail requests never enter the main latency denominator.
func ownerRecycleLoad(t *testing.T, h *ownerFixture, battles []*ownerPerfBattle, shape ownerOpenShape, rounds, epoch int, label, folder string, observe *ownerRecycleObserver) {
	t.Helper()
	samples := make([]ownerOpenSample, rounds*shape.Battles)
	for ordinal := 0; ordinal < rounds; ordinal++ {
		for battle := range battles {
			index := ordinal*shape.Battles + battle
			samples[index] = ownerOpenSample{Index: index, Battle: battle, Ordinal: ordinal + 1, PlannedNS: int64(ordinal) * int64(shape.RateD) * int64(time.Second) / int64(shape.RateN), Status: "planned"}
		}
	}
	firstRound := battles[0].round + 1
	origin := time.Now().Add(100 * time.Millisecond)
	duration := time.Duration(int64(rounds) * int64(shape.RateD) * int64(time.Second) / int64(shape.RateN))
	loadStop := origin.Add(duration)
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
				sample.Error = "prior execution failed"
				return
			}
			execution, err := ownerOpenStep(runCtx, p, "lifecycle", shape.States, origin)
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
	projection := make([]ownerOpenProjection, 0, (int(duration/time.Second)+60)*50+200)
	captures := 0
	overflow := false
	stop := make(chan struct{})
	done := make(chan struct{})
	var stopOnce sync.Once
	stopAndJoin := func() { stopOnce.Do(func() { close(stop) }); <-done }
	sampleProjection := func() {
		item := ownerOpenProjectionAt(h, origin)
		item.Sequence = captures
		captures++
		if len(projection) == cap(projection) {
			overflow = true
			return
		}
		projection = append(projection, item)
	}
	sampleProjection()
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				sampleProjection()
			case <-stop:
				sampleProjection()
				return
			case <-t.Context().Done():
				return
			}
		}
	}()
	defer stopAndJoin()
	observe.markOnly(label+"_load_start", epoch, 64, origin)
	for ordinal := 0; ordinal < rounds; ordinal++ {
		offset := time.Duration(samples[ordinal*shape.Battles].PlannedNS)
		err := ownerOpenUntil(runCtx, origin.Add(offset))
		for battle, q := range queues {
			sample := &samples[ordinal*shape.Battles+battle]
			sample.OfferedNS = time.Since(origin).Nanoseconds()
			if err != nil || sample.OfferedNS >= int64(duration) {
				sample.Status = "late"
				continue
			}
			sample.Status = "offered"
			if !q.offer(sample.Index) {
				sample.Status = "busy"
			}
		}
	}
	if err := ownerOpenUntil(runCtx, loadStop); err != nil {
		t.Error(err)
	}
	observe.markOnly(label+"_load_stop", epoch, 64, loadStop)
	for _, q := range queues {
		close(q.requests)
	}
	for _, q := range queues {
		<-q.done
	}
	settled := time.Now()
	observe.markOnly(label+"_settled", epoch, 64, settled)
	flushStarted := time.Now()
	flushErr := h.runtime.Flush(runCtx)
	flushed := time.Now()
	observe.markOnly(label+"_flushed", epoch, 64, flushed)
	stopAndJoin()
	observe.sample()
	errorsText := []string{}
	if flushErr != nil {
		errorsText = append(errorsText, flushErr.Error())
	}
	for _, sample := range samples {
		if sample.Status != "completed" {
			errorsText = append(errorsText, "noncompleted planned request: "+sample.Status)
		}
	}
	if overflow || captures != len(projection) {
		errorsText = append(errorsText, "projection observations truncated")
	}
	if !ownerOpenStatsClean(h.runtime.Projector.Stats()) {
		errorsText = append(errorsText, "projection not clean after Flush")
	}
	writeOwnerJSON(t, filepath.Join(folder, label+".json"), map[string]any{"protocol": ownerRecycleProtocol, "epoch": epoch, "label": label, "first_round": firstRound, "planned_per_battle": rounds, "duration_ns": int64(duration), "load_origin_ns": origin.Sub(observe.origin).Nanoseconds(), "requests": samples, "wal_samples": projection, "wal_capture_count": captures, "wal_capacity": cap(projection), "stop_to_settled_ns": settled.Sub(loadStop).Nanoseconds(), "stop_to_flushed_ns": flushed.Sub(loadStop).Nanoseconds(), "flush_call_ns": flushed.Sub(flushStarted).Nanoseconds(), "errors": errorsText})
	if len(errorsText) > 0 {
		t.Fatal(errorsText)
	}
}
