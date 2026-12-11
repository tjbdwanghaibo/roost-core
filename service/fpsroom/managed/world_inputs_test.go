package managed_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	m "github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func TestWorldInputsPerRunAndAcrossRetirement(t *testing.T) {
	cfg, spec := fixture(t)
	baselines := make(chan m.Ref, 2)
	cfg.Push = func(_ context.Context, f m.Frame) error {
		if f.Baseline {
			baselines <- f.Grant.Ref
		}
		return nil
	}
	type sample struct {
		id                                 string
		newTick, legacyTick, legacyRejects uint64
		counts                             r.WorldInputCounts
	}
	samples := make(chan sample, 16)
	cfg.Simulation = func(_ context.Context, s m.Spec, _ *r.AuthorityMap) m.SimulationHooks {
		var tick uint64
		var inputs r.WorldInputCounts
		var published bool
		return m.SimulationHooks{
			Before: func(next uint64, w *a.World, _ *navmanager.Snapshot) {
				_ = w.Submit(2, a.Input{Seq: uint32(next)}) // owner NPC, not a player dequeue
			},
			WorldInputs: func(t r.TickTiming, c r.WorldInputCounts) { tick, inputs = t.Tick, c },
			EndStep: func(t r.TickTiming, rejected, _ uint64) {
				if !published && inputs.Drained() >= 3 {
					samples <- sample{s.ID, tick, t.Tick, rejected, inputs}
					published = true
				}
			},
		}
	}
	h := host(t, cfg)
	ctx := t.Context()
	var total r.WorldInputCounts
	local := r.WorldInputCounts{a.InputAccepted: 1, a.InputDuplicate: 1, a.InputStaleSequence: 1}
	for i := 1; i <= 2; i++ {
		spec.ID = fmt.Sprintf("metered-%d", i)
		ref, err := h.Open(ctx, spec)
		expect(t, err, nil)
		g := grant(spec, ref, 1001, spec.ID, uint64(i))
		_, err = h.Prepare(ctx, g)
		expect(t, err, nil)
		expect(t, h.Ready(ctx, g), nil)
		select {
		case baseline := <-baselines:
			if baseline != ref {
				t.Fatal(baseline)
			}
		case <-time.After(time.Second):
			t.Fatal("baseline timeout")
		}
		if got := h.WorldInputCounts(); got != total {
			t.Fatalf("pre-input host counts %v; want %v", got, total)
		}
		for _, seq := range []uint32{2, 2, 1} {
			var b [53]byte
			binary.BigEndian.PutUint32(b[:], seq)
			expect(t, h.Input(ctx, g, b[:]), nil)
		}
		select {
		case s := <-samples:
			if s.id != spec.ID || s.newTick != s.legacyTick || s.legacyRejects != 1 || s.counts != local {
				t.Fatal(s)
			}
		case <-time.After(time.Second):
			t.Fatal("no per-run counters after drain")
		}
		for k, v := range local {
			total[k] += v
		}
		if got := h.WorldInputCounts(); got != total {
			t.Fatalf("live host counts %v; want %v", got, total)
		}
		expect(t, h.Revoke(ctx, g), nil)
		expect(t, h.End(ctx, spec, ref), nil)
		if got := h.WorldInputCounts(); got != total {
			t.Fatalf("retired host counts %v; want %v", got, total)
		}
	}
}
