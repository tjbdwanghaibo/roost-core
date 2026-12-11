package fpsroom

import (
	"context"
	"testing"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func TestWorldInputsCountOnlyDrainedPlayerDecisions(t *testing.T) {
	s, err := New(Config{Scenario: a.Scenario{Players: 2}, nativeSeats: []uint64{1}})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Native()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &peer{id: 1, view: 1, ctx: ctx, cancel: cancel, in: make(chan a.Input, inputDepth)}
	s.active[p.id] = p
	v := &NativeSeat{world: n, p: p}

	// Trusted world owner's own submissions (including a rejected NPC command)
	// bypass the player inbox even if made in the same step.
	if s.world.Submit(2, a.Input{Seq: 1}) != nil || s.world.Submit(2, a.Input{Seq: 0}) == nil {
		t.Fatal("NPC setup")
	}
	if v.Input([]byte{1}) == nil {
		t.Fatal("accepted malformed wire body")
	}
	inputs := []a.Input{{Seq: 3}, {Seq: 3, SeenTick: 999}, {Seq: 1}, {Seq: 4, SeenTick: 999}, {Seq: 4}}
	for _, in := range inputs {
		b, err := inputFrame(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = v.Input(b[5:]); err != nil {
			t.Fatal(err)
		}
	}
	var want WorldInputCounts
	check := func() {
		t.Helper()
		if got := n.WorldInputCounts(); got != want || s.WorldInputCounts() != want || s.RejectedInputs() != want.Rejected() || s.TransportTotals().RejectedInputs != want.Rejected() {
			t.Fatalf("drain snapshot %+v; want %+v", got, want)
		}
	}
	check() // successful Input is only enqueue
	for i, reason := range []a.InputOutcome{a.InputAccepted, a.InputDuplicate, a.InputStaleSequence, a.InputSeenTickFuture} {
		s.drain()
		want[reason]++
		check()
		if want.Drained() != uint64(i+1) {
			t.Fatal("incorrect denominator", want)
		}
	}
	v.Close() // one successfully enqueued command is never submitted
	s.drain()
	check()
	if got := s.world.LastAcceptedSeq(1); got != 3 {
		t.Fatal(got)
	}
}

func TestWorldInputsConcurrentScrapeSeesWholeDrain(t *testing.T) {
	s, err := New(Config{Scenario: a.Scenario{Players: 2}, nativeSeats: []uint64{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range s.ids {
		if err := s.world.Submit(id, a.Input{Seq: 2}); err != nil {
			t.Fatal(err)
		}
		s.active[id] = &peer{id: id, view: id, ctx: t.Context(), in: make(chan a.Input, 1)}
	}
	// One duplicate and one stale command every drain. Per-bin atomics alone
	// could expose one half of a drain to a concurrent collector.
	const n = 512
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range n {
			s.active[1].in <- a.Input{Seq: 2}
			s.active[2].in <- a.Input{Seq: 1}
			s.drain()
		}
	}()
	defer func() { <-done }()
	for {
		c := s.WorldInputCounts()
		if c[a.InputDuplicate] != c[a.InputStaleSequence] || c.Drained() != 2*c.Rejected() {
			t.Fatal("torn read", c)
		}
		select {
		case <-done:
			if final := s.WorldInputCounts(); final[a.InputDuplicate] != n || final[a.InputStaleSequence] != n || final.Drained() != 2*n {
				t.Fatal("incomplete final sample", final)
			}
			return
		default:
		}
	}
}
