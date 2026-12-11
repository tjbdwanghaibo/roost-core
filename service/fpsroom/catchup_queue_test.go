package fpsroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// Source.Sub(worldStart) minus the deadline of base tick from the original
// wall-diagnostic-30min CSVs. The offline trace runner checks all 44 values
// against those files. A regular go test needs no 30-minute artifacts.
var catchupSourceSchedules = [][]int64{
	{16882751, 51663501, 52798959, 186215293, 191406084, 192423418, 195000918, 195297793, 196712626, 197316834, 198163334, 200823459, 264393751, 275790084, 281842501, 284625751, 284822334, 310112168, 323738834, 335071543, 350594126, 367644209},
	{20895542, 35987917, 50106167, 186329584, 190252917, 191580167, 192390209, 193088500, 193366125, 193998084, 194537417, 200033750, 275736125, 280520959, 280893042, 282013125, 285705084, 308950584, 325489209, 338545042, 350435375, 367251459},
}

type cqEvent struct {
	Stage string
	Seat  int
	Tick  uint64
	AtNS  int64
}
type cqCheckpoint struct {
	Tick         uint64
	AtNS, LateNS int64
	Depth        [2]int
	OldestQueued [2]uint64
	InFlight     [2]uint64
	Drops        uint64
	SlowClosed   bool
}
type cqRun struct {
	Case                     string
	Room, BaseTick, Capacity int
	FirstRejected            uint64
	SlowACKs, HealthyACKs    []uint64
	MaxDepth                 int
	BindingTaps              bool
}

// The optional runner instruments the three actual channel operation sites in
// a private Go overlay. This no-op keeps the same boundary test in normal CI.
func bindCatchupTap(s *Server, tap func(string, uint64, int64)) bool { return false }

func TestOwnerCatchupQueueBoundary(t *testing.T) {
	for i, offsets := range catchupSourceSchedules {
		for _, name := range []string{"no_hold", "release_after_five", "release_after_eight", "hold_through_ninth", "one_dequeue_before_ninth"} {
			t.Run(fmt.Sprintf("room%d/%s", i+1, name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { runCatchupBoundary(t, i+1, []int{18550, 18534}[i], offsets, name) })
			})
		}
	}
	t.Run("evenly_spaced/hold_through_ninth", func(t *testing.T) {
		var v []int64
		for n := 1; n <= 22; n++ {
			v = append(v, int64(n)*int64(time.Second)/60)
		}
		synctest.Test(t, func(t *testing.T) { runCatchupBoundary(t, 0, 0, v, "hold_through_ninth") })
	})
}

// Separate counterfactuals for the incident's 250 ms Node data-call budget.
// The local pre-dispatch hold is an injected condition, not an observed host delay.
func TestOwnerCatchupBudgetBoundary(t *testing.T) {
	for i, v := range catchupSourceSchedules {
		for _, name := range []string{"rpc_deadline", "late_dispatch"} {
			t.Run(fmt.Sprintf("room%d/%s", i+1, name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { runCatchupBoundary(t, i+1, []int{18550, 18534}[i], v, name) })
			})
		}
	}
}

func runCatchupBoundary(t *testing.T, room, base int, offsets []int64, name string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	start := make(chan struct{})
	endStep := make(chan TickTiming)
	resume := make(chan struct{})
	var origin time.Time
	meter := &Telemetry{OnStart: func(_ fpsarena.Snapshot, now time.Time) { origin = now; time.Sleep(time.Duration(offsets[0])) }, EndStep: func(m TickTiming) {
		select {
		case endStep <- m:
		case <-ctx.Done():
			return
		}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}}
	s, err := New(Config{Scenario: fpsarena.Scenario{Epoch: 77, Players: 2}, nativeSeats: []uint64{1, 2}, Start: start, Telemetry: meter})
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Native()
	if err != nil {
		t.Fatal(err)
	}
	pool := newRoomIO(3)
	defer pool.pool.Stop()
	defer cancel()
	worldEnd := make(chan error, 1)
	if err := pool.start(func() { worldEnd <- w.Run(ctx) }); err != nil {
		t.Fatal(err)
	}
	slowAck := make(chan struct{}, 1)
	byStamp := map[int64]uint64{}
	var events []cqEvent
	var mu sync.Mutex
	var zero time.Time
	// A time.Time captured in the synctest bubble advances only when all tasks are durably blocked.
	zero = time.Now()
	for n, ns := range offsets {
		byStamp[zero.Add(time.Duration(ns)).UnixNano()] = uint64(n + 1)
	}
	record := func(stage string, id int, tick uint64) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, cqEvent{stage, id, tick, time.Since(zero).Nanoseconds()})
	}
	taps := bindCatchupTap(s, func(st string, id uint64, source int64) { record(st, int(id), byStamp[source]) })
	var seats [2]*NativeSeat
	var streamEnds [2]chan error
	var acked, entered [2][]uint64
	var flight [2]atomic.Uint64
	for i := range seats {
		id := uint64(i + 1)
		seat, wel, e := w.Reserve(ctx, id, false)
		if e != nil || wel.Seat != id {
			t.Fatal(wel, e)
		}
		seats[i] = seat
		streamEnds[i] = make(chan error, 1)
		if e = pool.start(func() {
			var decoder fpsrep.Decoder
			streamEnds[i] <- seat.Stream(func(life context.Context, body []byte) error {
				stamp, rep, _, e := parseUpdate(body, id)
				if e != nil {
					return e
				}
				if e = decoder.Apply(rep); e != nil {
					return e
				}
				tick := decoder.Tick
				seq := len(entered[i])
				if tick != 2*uint64(seq+1) || tick != byStamp[stamp] || decoder.Epoch != 77 || decoder.Objects[id].SourceTick != tick {
					return fmt.Errorf("wrong stream seat=%d tick=%d stamp=%d", id, tick, stamp)
				}
				entered[i] = append(entered[i], tick)
				record("push_enter", i+1, tick)
				budgeted := i == 0 && tick == 2 && (name == "rpc_deadline" || name == "late_dispatch")
				if budgeted && name == "late_dispatch" {
					time.Sleep(130 * time.Millisecond)
				}
				pending := life
				if budgeted {
					var stop context.CancelFunc
					pending, stop = context.WithTimeout(life, 250*time.Millisecond)
					defer stop()
					record("test_rpc_start", i+1, tick)
				}
				flight[i].Store(tick)
				if i == 0 && name != "no_hold" && (tick == 2 || name == "one_dequeue_before_ninth" && tick == 4) {
					select {
					case <-slowAck:
					case <-pending.Done():
						flight[i].Store(0)
						if errors.Is(pending.Err(), context.DeadlineExceeded) {
							record("test_rpc_deadline", i+1, tick)
						} else {
							record("push_cancelled", i+1, tick)
						}
						return pending.Err()
					}
				}
				acked[i] = append(acked[i], tick)
				flight[i].Store(0)
				record("test_ack_return", i+1, tick)
				return nil
			})
		}); e != nil {
			t.Fatal(e)
		}
	}
	synctest.Wait()
	close(start)
	depth := cap(seats[0].p.out)
	if depth != 8 || cap(seats[1].p.out) != 8 {
		t.Fatalf("test requires unchanged default queues, got %d", depth)
	}
	expectedDrop := uint64(0)
	if name == "hold_through_ninth" || name == "late_dispatch" {
		expectedDrop = 20
	}
	if name == "one_dequeue_before_ninth" {
		expectedDrop = 22
	}
	out := cqRun{Case: name, Room: room, BaseTick: base, Capacity: depth, BindingTaps: taps}
	var checkpoints []cqCheckpoint
	for j, ns := range offsets {
		n := uint64(j + 1)
		m := <-endStep
		synctest.Wait() // no new world step; consumers are now quiescent at this exact virtual instant
		if m.Tick != n || m.Source.Sub(origin).Nanoseconds() != ns || !origin.Equal(zero) {
			t.Fatalf("tick %d source gap: %+v target %d", n, m, ns)
		}
		if n%2 == 0 {
			cp := cqCheckpoint{Tick: n, AtNS: ns, LateNS: m.StartLate.Nanoseconds(), InFlight: [2]uint64{flight[0].Load(), flight[1].Load()}, Drops: s.QueueDisconnects(), SlowClosed: seats[0].p.ctx.Err() != nil}
			for i := range seats {
				cp.Depth[i] = len(seats[i].p.out)
				if cp.Depth[i] > 0 {
					cp.OldestQueued[i] = uint64(2 * (len(entered[i]) + 1))
				}
			}
			if cp.Depth[1] != 0 || len(acked[1]) != int(n/2) || acked[1][len(acked[1])-1] != n {
				t.Fatalf("control seat did not drain at %d: %+v", n, cp)
			}
			wantDepth := 0
			switch name {
			case "rpc_deadline":
				wantDepth = min(7, int(n/2)-1)
			case "hold_through_ninth", "late_dispatch":
				wantDepth = min(depth, int(n/2)-1)
			case "release_after_five":
				if n <= 12 {
					wantDepth = int(n/2) - 1
				}
			case "release_after_eight":
				if n <= 18 {
					wantDepth = int(n/2) - 1
				}
			case "one_dequeue_before_ninth":
				wantDepth = min(depth, int(n/2)-1)
				if n > 18 {
					wantDepth = min(depth, int(n/2)-2)
				}
			}
			dropped := expectedDrop != 0 && n >= expectedDrop
			timedOut := name == "rpc_deadline" && ns >= offsets[1]+250_000_000
			var wantDrops uint64
			if dropped {
				wantDrops = 1
			}
			if cp.SlowClosed != (dropped || timedOut) || cp.Depth[0] != wantDepth || cp.Drops != wantDrops {
				t.Fatalf("tick %d: got %+v want queued=%d dropped=%t", n, cp, wantDepth, dropped)
			}
			if cp.Drops > 0 && out.FirstRejected == 0 {
				out.FirstRejected = n
			}
			out.MaxDepth = max(out.MaxDepth, cp.Depth[0])
			checkpoints = append(checkpoints, cp)
			if name == "release_after_five" && n == 12 || (name == "release_after_eight" || name == "one_dequeue_before_ninth") && n == 18 {
				record("release_test_ack", 1, flight[0].Load())
				slowAck <- struct{}{}
				synctest.Wait()
				if name == "one_dequeue_before_ninth" {
					if len(seats[0].p.out) != 7 || flight[0].Load() != 4 {
						t.Fatal("exactly one slot was not freed", flight[0].Load())
					}
				} else if len(seats[0].p.out) != 0 || len(acked[0]) != int(n/2) {
					t.Fatal("stream did not drain at release")
				}
			}
		}
		if j+1 < len(offsets) {
			time.Sleep(time.Until(origin.Add(time.Duration(offsets[j+1]))))
			resume <- struct{}{}
		}
	}
	cancel()
	if e := <-worldEnd; e != nil {
		t.Fatal(e)
	}
	for i, ch := range streamEnds {
		expect := context.Canceled
		if i == 0 && name == "rpc_deadline" {
			expect = context.DeadlineExceeded
		}
		if e := <-ch; !errors.Is(e, expect) {
			t.Fatalf("seat %d end: %v", i+1, e)
		}
	}
	out.SlowACKs, out.HealthyACKs = acked[0], acked[1]
	if expectedDrop == 0 && name != "rpc_deadline" && !slices.Equal(acked[0], acked[1]) || (name == "hold_through_ninth" || name == "rpc_deadline" || name == "late_dispatch") && len(acked[0]) != 0 || name == "one_dequeue_before_ninth" && !slices.Equal(acked[0], []uint64{2}) {
		t.Fatal("unexpected callback acknowledgements", acked)
	}
	if taps {
		checkCatchupSites(t, events, checkpoints, expectedDrop, name)
	}
	if os.Getenv("ROOST_CATCHUP_TRACE") == "1" {
		emit := func(kind string, v any) {
			b, e := json.Marshal(v)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("CATCHUP_%s %s", kind, b)
		}
		emit("RUN", out)
		for _, cp := range checkpoints {
			emit("CHECKPOINT", cp)
		}
		for _, ev := range events {
			emit("EVENT", ev)
		}
	}
}

// Cross-check independent signals, not a predicted queue substituted for a delivery.
// Frozen virtual time gives send/receive the same stamp on a direct handoff; do not
// interpret lock order of the two tracing calls as transport order.
func checkCatchupSites(t *testing.T, events []cqEvent, checks []cqCheckpoint, rejected uint64, name string) {
	t.Helper()
	for id := 1; id <= 2; id++ {
		var enq, deq, enter, acks, full []uint64
		for _, e := range events {
			if e.Seat != id {
				continue
			}
			if e.Tick == 0 {
				t.Fatal("unmapped source stamp", e)
			}
			switch e.Stage {
			case "enqueue":
				enq = append(enq, e.Tick)
			case "dequeue":
				deq = append(deq, e.Tick)
			case "push_enter":
				enter = append(enter, e.Tick)
			case "queue_full":
				full = append(full, e.Tick)
			case "test_ack_return":
				acks = append(acks, e.Tick)
			}
		}
		var want []uint64
		for _, cp := range checks {
			if id == 1 && (rejected != 0 && cp.Tick >= rejected || name == "rpc_deadline" && cp.SlowClosed) {
				break
			}
			want = append(want, cp.Tick)
		}
		if !slices.Equal(enq, want) || !slices.Equal(deq, enter) || len(deq) > len(enq) || !slices.Equal(deq, enq[:len(deq)]) {
			t.Fatalf("queue trace seat %d: enq=%v deq=%v enter=%v", id, enq, deq, enter)
		}
		if id == 1 && rejected != 0 {
			if !slices.Equal(full, []uint64{rejected}) || len(deq) != len(acks)+1 {
				t.Fatal("retirement not at the full-queue branch", full, acks, name)
			}
		} else if id == 1 && name == "rpc_deadline" {
			if len(full) != 0 || len(deq) != 1 || len(acks) != 0 {
				t.Fatalf("data deadline misclassified: %v %v %v", full, deq, acks)
			}
		} else if len(full) != 0 || !slices.Equal(acks, enq) {
			t.Fatalf("healthy seat %d had drops or missing ACKs", id)
		}
	}
}
