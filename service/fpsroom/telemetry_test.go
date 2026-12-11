package fpsroom

import (
	"context"
	"errors"
	"io"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

type partialUpdate struct{}

func (partialUpdate) Write(p []byte) (int, error) { return len(p) / 2, io.ErrUnexpectedEOF }
func TestTelemetrySourceMatchesPublicationAndLocalDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var origin time.Time
	var ticks []TickTiming
	s, err := New(Config{Scenario: arena.Scenario{Players: 1}, Tokens: map[string]uint64{"observer-seat": 1}, Telemetry: &Telemetry{
		OnStart: func(_ arena.Snapshot, start time.Time) { origin = start },
		EndStep: func(tick TickTiming) {
			ticks = append(ticks, tick)
			if len(ticks) == 2 {
				cancel()
			}
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := &peer{id: 1, view: 1, ctx: ctx, out: make(chan publication, 1)}
	s.active[1] = p
	if err := s.simulate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ticks) != 2 || len(p.out) != 1 {
		t.Fatalf("got %d ticks and %d updates", len(ticks), len(p.out))
	}
	for _, x := range ticks {
		if x.Source.Before(origin) || x.End.Before(x.Source) || x.End.Sub(origin)-x.Work-x.StartLate != time.Duration(x.Tick)*time.Second/arena.SimHz {
			t.Fatalf("incoherent local tick timing: %+v", x)
		}
	}
	if got := (<-p.out).source; got != ticks[1].Source.UnixNano() {
		t.Fatalf("sent timestamp %d does not match measured source %v", got, ticks[1].Source)
	}
}

func TestTelemetryPartialUpdateBytes(t *testing.T) {
	var b atomic.Uint64
	err := writeAll(measuredWriter{partialUpdate{}, &b}, make([]byte, 100))
	if !errors.Is(err, io.ErrUnexpectedEOF) || b.Load() != 50 {
		t.Fatalf("partial write: %d %v", b.Load(), err)
	}
}
func TestTelemetryDoesNotChangeSnapshotOrLegacyStream(t *testing.T) {
	run := func(measure bool) (arena.Snapshot, []arena.ExecutedShot, TickTiming) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var snap arena.Snapshot
		var shots []arena.ExecutedShot
		var timing TickTiming
		cfg := Config{Scenario: arena.Scenario{Players: 2}, Tokens: map[string]uint64{"test-seat": 1}, BeforeStep: func(n uint64, w *arena.World) {
			if n == 1 {
				if err := w.Submit(1, arena.Input{Seq: 1, Aim: arena.Vec3{Y: 1}, Action: "fire"}); err != nil {
					t.Fatal(err)
				}
			}
		}, OnSnapshot: func(s arena.Snapshot) { snap = s; cancel() }}
		if measure {
			cfg.Telemetry = &Telemetry{Observe: func(_ arena.Snapshot, a []arena.ExecutedShot) { shots = a }, EndStep: func(v TickTiming) { timing = v }}
		}
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if !measure && s.transport != nil {
			t.Fatal("default telemetry allocated")
		}
		// A legacy (not graphics) peer cannot receive observer-only shots.
		p := &peer{id: 1, view: 1, ctx: context.Background(), out: make(chan publication, 1)}
		s.active[1] = p
		if err := s.simulate(ctx); err != nil {
			t.Fatal(err)
		}
		if len(p.oddShots.items) != 0 {
			t.Fatal("legacy peer retained monitored shots")
		}
		return snap, shots, timing
	}
	a, _, _ := run(false)
	b, shots, timing := run(true)
	if !reflect.DeepEqual(a, b) || len(shots) != 1 || shots[0].Presentation(0, nil).Kind != arena.ShotFire {
		t.Fatal("observer changed authority or missed actual shot")
	}
	if timing.Tick != 1 || timing.Work < timing.WorldStep || timing.WorldStep <= 0 || timing.StartLate < 0 || timing.End.Before(time.Unix(0, 0)) {
		t.Fatalf("invalid timing: %+v", timing)
	}
}
