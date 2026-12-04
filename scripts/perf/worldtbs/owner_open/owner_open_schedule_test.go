//go:build worldtbsownerperf

package handler_test

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Exactly one consumer plus one buffered pending request. TryOffer never calls
// business code on rejection. A worker owns its Campaign for its whole lifetime.
type ownerOpenQueue struct {
	requests chan int
	done     chan struct{}
}

func ownerOpenNewQueue(handle func(int)) *ownerOpenQueue {
	q := &ownerOpenQueue{requests: make(chan int, 1), done: make(chan struct{})}
	go func() {
		defer close(q.done)
		for index := range q.requests {
			handle(index)
		}
	}()
	return q
}
func (q *ownerOpenQueue) offer(index int) bool {
	select {
	case q.requests <- index:
		return true
	default:
		return false
	}
}
func ownerOpenUntil(ctx context.Context, deadline time.Time) error {
	delay := time.Until(deadline)
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type ownerOpenConfig struct {
	Profile string `json:"profile"`
	Mode    string `json:"mode"`
	Stage   string `json:"stage"`
	Repeat  int    `json:"repeat"`
}
type ownerOpenShape struct {
	Battles int `json:"battles"`
	Units   int `json:"units_per_battle"`
	States  int `json:"states_per_owner"`
	Warmup  int `json:"warmup_rounds"`
	Seconds int `json:"seconds"`
	RateN   int `json:"rate_numerator_per_battle"`
	RateD   int `json:"rate_denominator_per_battle"`
}

func ownerOpenShapeFor(c ownerOpenConfig) (ownerOpenShape, error) {
	if c.Mode != "steady" && c.Mode != "lifecycle" {
		return ownerOpenShape{}, fmt.Errorf("invalid mode")
	}
	shape := ownerOpenShape{Warmup: 20, Seconds: 180, RateN: 3}
	switch c.Profile {
	case "A":
		shape.Battles = 4
		shape.Units = 16
		shape.States = 8
		shape.RateD = 2
	case "B":
		shape.Battles = 1
		shape.Units = 64
		shape.States = 16
		shape.RateD = 4
	default:
		return shape, fmt.Errorf("invalid profile")
	}
	switch c.Stage {
	case "target":
		if c.Repeat < 0 || c.Repeat > 2 {
			return shape, fmt.Errorf("invalid target repetition")
		}
	case "overload":
		shape.Seconds = 30
		shape.RateN *= 2
		if c.Repeat != 0 {
			return shape, fmt.Errorf("invalid overload repetition")
		}
	case "smoke":
		shape.Battles = 2
		shape.Units = 4
		shape.Warmup = 2
		shape.Seconds = 12
		shape.RateN = 3
		shape.RateD = 2
		if c.Repeat != 0 {
			return shape, fmt.Errorf("invalid smoke repetition")
		}
	default:
		return shape, fmt.Errorf("invalid stage")
	}
	return shape, nil
}
func ownerOpenOffsets(shape ownerOpenShape) []int64 {
	var offsets []int64
	duration := int64(shape.Seconds) * int64(time.Second)
	for i := int64(0); ; i++ {
		ns := i * int64(shape.RateD) * int64(time.Second) / int64(shape.RateN)
		if ns >= duration {
			return offsets
		}
		offsets = append(offsets, ns)
	}
}

func TestOwnerOpenAbsolutePlan(t *testing.T) {
	for _, profile := range []string{"A", "B"} {
		for _, stage := range []string{"target", "overload", "smoke"} {
			shape, err := ownerOpenShapeFor(ownerOpenConfig{Profile: profile, Mode: "steady", Stage: stage})
			if err != nil {
				t.Fatal(err)
			}
			offsets := ownerOpenOffsets(shape)
			want := shape.Seconds * shape.RateN / shape.RateD
			if len(offsets) != want || offsets[0] != 0 || offsets[len(offsets)-1] >= int64(shape.Seconds)*int64(time.Second) {
				t.Fatal("wrong absolute schedule count/boundary")
			}
			for i, n := range offsets {
				if n != int64(i)*int64(shape.RateD)*int64(time.Second)/int64(shape.RateN) {
					t.Fatal("schedule drift")
				}
			}
			if stage == "target" && ((profile == "A" && want*shape.Battles != 1080) || (profile == "B" && want != 135)) {
				t.Fatal("formal workload changed")
			}
		}
	}
	if _, err := ownerOpenShapeFor(ownerOpenConfig{Profile: "A", Mode: "steady", Stage: "target", Repeat: 3}); err == nil {
		t.Fatal("accepted extra repetition")
	}
}
func TestOwnerOpenBoundedQueue(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var started atomic.Int32
	executed := []int{}
	q := ownerOpenNewQueue(func(index int) {
		if started.Add(1) == 1 {
			close(entered)
			<-release
		}
		executed = append(executed, index)
	})
	if !q.offer(1) {
		t.Fatal("first request rejected")
	}
	<-entered
	if !q.offer(2) || q.offer(3) {
		t.Fatal("one-running/one-waiting capacity broken")
	}
	if started.Load() != 1 {
		t.Fatal("queued/rejected request executed while first blocked")
	}
	close(release)
	close(q.requests)
	<-q.done
	if !slices.Equal(executed, []int{1, 2}) {
		t.Fatal("rejected request had side effect", executed)
	}
}

func TestWorldtbsOwnerOpenRejectIsolation(t *testing.T) {
	h := openOwnerFixture(t, "openreject")
	battles := ownerOpenBattles(t, h, 1, 2)
	p := battles[0]
	entered := make(chan struct{})
	release := make(chan struct{})
	results := []error{}
	q := ownerOpenNewQueue(func(index int) {
		if index == 1 {
			close(entered)
			<-release
		}
		_, err := ownerOpenStep(t.Context(), p, "steady", 16, time.Now())
		results = append(results, err)
	})
	if !q.offer(1) {
		t.Fatal("first request rejected")
	}
	<-entered
	before := ownerRows{}
	for _, id := range p.ids {
		before[id] = h.read(t, id)
	}
	if !q.offer(2) || q.offer(3) {
		close(release)
		close(q.requests)
		<-q.done
		t.Fatal("queue did not reject third offer")
	}
	for _, id := range p.ids {
		if h.read(t, id) != before[id] {
			close(release)
			close(q.requests)
			<-q.done
			t.Fatal("rejected offer changed authority")
		}
		h.assertRawMongo(t, before[id])
	}
	close(release)
	close(q.requests)
	<-q.done
	if len(results) != 2 {
		t.Fatal("wrong admitted execution count")
	}
	for _, err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	final := ownerOpenVerifyFinal(t, h, battles, []int{2}, 0)
	writeOwnerJSON(t, h.root+"/rejection.json", map[string]any{"offered": 3, "admitted": 2, "busy": 1, "before": before, "final": final, "rejected_snapshot_and_mongo_unchanged": true})
}
