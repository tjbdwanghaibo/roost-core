package fpsroom

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func TestWorldTickAdmitsAtStartAndDefersMidStepJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		gate := make(chan struct{})
		var s *Server
		mk := func(id uint64) join {
			return join{peer: &peer{id: id, view: id, ctx: ctx, out: make(chan publication, 1)}, reply: make(chan admission, 1)}
		}
		pre, first, second, mid := mk(1), mk(2), mk(3), mk(4)
		cfg := Config{Start: gate, Scenario: fpsarena.Scenario{Players: 4}, nativeSeats: []uint64{1, 2, 3, 4}, Telemetry: &Telemetry{}}
		cfg.Telemetry.OnStart = func(_ fpsarena.Snapshot, _ time.Time) { s.joins <- first; s.joins <- second }
		cfg.BeforeStep = func(n uint64, _ *fpsarena.World) {
			if n == 1 {
				if len(first.reply) != 1 || len(second.reply) != 1 {
					t.Errorf("not all queued joins admitted before advance")
				}
				s.joins <- mid
			} else if n == 2 && len(mid.reply) != 1 {
				t.Errorf("next tick did not admit deferred join")
			}
		}
		cfg.Telemetry.EndStep = func(x TickTiming) {
			if x.Tick == 1 && (len(mid.reply) != 0 || len(pre.peer.out) != 0) {
				t.Errorf("mid-step admission or odd-tick frame")
			}
			if x.Tick == 2 {
				for _, j := range []join{pre, first, second, mid} {
					if len(j.peer.out) != 1 {
						t.Errorf("seat %d missing publication", j.peer.id)
					}
				}
				cancel()
			}
		}
		var err error
		s, err = New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.simulate(ctx) }()
		s.joins <- pre
		if a := <-pre.reply; !a.accepted {
			t.Fatal("pre-start handshake refused")
		}
		if s.world.Snapshot().Tick != 0 {
			t.Fatal("start gate advanced world")
		}
		close(gate)
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if tick := s.world.Snapshot().Tick; tick != 2 {
			t.Fatalf("cancellation tick = %d", tick)
		}
	})
}
