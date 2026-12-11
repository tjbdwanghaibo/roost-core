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
			return join{peer: &peer{seat: id, ctx: t.Context(), out: make(chan publication, 1)}, reply: make(chan admission, 1)}
		}
		pre, first, second, mid := mk(1), mk(2), mk(3), mk(4)
		cfg := Config{Start: gate, Scenario: fpsarena.Scenario{Players: 4}, Tokens: map[string]uint64{"one": 1, "two": 2, "three": 3, "four": 4}}
		cfg.BeforeStep = func(n uint64, _ *fpsarena.World) {
			if n == 1 {
				if len(first.reply) != 1 || len(second.reply) != 1 {
					t.Error("not all queued joins admitted before advance")
				}
				s.joins <- mid
			} else if n == 2 && len(mid.reply) != 1 {
				t.Error("next tick did not admit deferred join")
			}
		}
		cfg.OnSnapshot = func(x fpsarena.Snapshot) {
			if x.Tick == 1 && len(mid.reply) != 0 {
				t.Error("mid-step admission")
			}
			if x.Tick == 2 {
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
		synctest.Wait() // owner is now waiting for the first deadline
		s.joins <- first
		s.joins <- second
		time.Sleep(time.Millisecond)
		if len(first.reply) != 0 || len(second.reply) != 0 {
			t.Fatal("join woke owner before the first deadline")
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if tick := s.world.Snapshot().Tick; tick != 2 {
			t.Fatalf("cancellation tick = %d", tick)
		}
		for _, j := range []join{pre, first, second, mid} {
			if len(j.peer.out) != 1 {
				t.Errorf("seat %d: want exactly one even-tick update", j.peer.seat)
			}
		}
	})
}
