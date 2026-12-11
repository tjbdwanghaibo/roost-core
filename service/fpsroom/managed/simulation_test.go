package managed_test

import (
	"context"
	"testing"
	"time"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	m "github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// Exercise the actual managed -> NewAuthority -> NativeWorld path, not a
// separately ticked fixture. No client/stream is needed to observe a real shot.
func TestManagedPerRunSimulationLifecycle(t *testing.T) {
	cfg, spec := fixture(t)
	type sample struct {
		step           uint64
		distance       float64
		shots          int
		sequence       uint32
		timing         r.TickTiming
		rejects, drops uint64
	}
	events := make(chan sample, 8)
	var life context.Context
	cfg.Simulation = func(ctx context.Context, s m.Spec, world *r.AuthorityMap) m.SimulationHooks {
		life = ctx
		delete(s.Seats, 1001) // factory owns this copy, not the admission roster
		var cur sample
		var startX float64
		return m.SimulationHooks{Start: func(s a.Snapshot, _ time.Time) { startX = s.Entities[0].Pos.X }, Before: func(tick uint64, w *a.World, pin *navmanager.Snapshot) {
			cur = sample{step: tick}
			if tick == 1 && pin == world.Navigation.Pin() {
				_ = w.Submit(1, a.Input{Seq: 1, MoveX: 1, Action: "fire", Aim: a.Vec3{X: 1}})
			}
			cur.sequence = w.LastAcceptedSeq(1)
		}, Observe: func(snap a.Snapshot, shots []a.ExecutedShot) {
			cur.distance = snap.Entities[0].Pos.X - startX
			for _, s := range shots {
				if s.Shooter() == 1 {
					cur.shots++
				}
			}
		}, EndStep: func(t r.TickTiming, r, d uint64) {
			cur.timing = t
			cur.rejects, cur.drops = r, d
			select {
			case events <- cur:
			default:
			}
		}}
	}
	h := host(t, cfg)
	ctx := t.Context()
	ref, err := h.Open(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-events:
		if got.step != 1 || got.timing.Tick != got.step || got.timing.Work <= 0 || got.sequence != 1 || got.shots != 1 || got.distance <= 0 || got.rejects != 0 || got.drops != 0 {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("no owner callback")
	}
	if err = h.End(ctx, spec, ref); err != nil {
		t.Fatal(err)
	}
	if life.Err() == nil || h.Stats().LiveRuns != 0 {
		t.Fatal("run hooks outlived the room")
	}
}
