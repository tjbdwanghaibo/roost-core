package fpsroom

import (
	"net"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

func TestWelcomeWatermarkAfterAppliedInput(t *testing.T) {
	cfg := config()
	start := make(chan struct{})
	cfg.Start = start
	cfg.BeforeStep = func(n uint64, w *fpsarena.World) {
		if n == 1 {
			if e := w.Submit(2, fpsarena.Input{Seq: 29}); e != nil {
				t.Error(e)
			}
		}
	}
	f := runRoom(t, cfg, false)
	old := f.dial(t, "one")
	if n, ok := old.Welcome().NextInputSeq(); !ok || n != 1 {
		t.Fatalf("initial seq: %d %v", n, ok)
	}
	if e := old.Send(fpsarena.Input{Seq: 17, MoveZ: .5}); e != nil {
		t.Fatal(e)
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.active[1].in) == 1 })
	close(start)
	first := read(t, old)
	if first.Objects[1].Vel.Z == 0 {
		t.Fatal("initial command not applied")
	}
	hooked := f.dial(t, "two")
	if hooked.Welcome().LastAcceptedSeq != 29 {
		t.Fatalf("not authoritative for hook inputs: %+v", hooked.Welcome())
	}
	old.Close()
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[1] == nil })
	c := f.dial(t, "one")
	welcome := c.Welcome()
	seq, ok := welcome.NextInputSeq()
	if welcome.Seat != 1 || welcome.Epoch != first.Epoch || !ok || seq != 18 {
		t.Fatalf("wrong welcome after reconnect: %+v", welcome)
	}
	if e := old.Send(fpsarena.Input{Seq: 20, MoveX: 1}); e == nil {
		t.Fatal("closed session still writes")
	}
	if e := c.Send(fpsarena.Input{Seq: seq, Action: "use", Aim: fpsarena.Vec3{Y: 1}}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 5; i++ {
		u := read(t, c)
		if u.Tick <= first.Tick || u.Objects[1].SourceTick != u.Tick {
			t.Fatal("replacement has no fresh baseline")
		}
		for _, e := range u.Events {
			if e.Seq == seq && e.Actor == 1 {
				return
			}
		}
	}
	t.Fatal("replacement action not accepted")
}

func TestReadRejectsEvenStepAndEventOrderViolations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tick  uint64
		ticks []uint64
	}{{"odd", 3, nil}, {"future-event", 2, []uint64{3}}, {"stale-event", 4, []uint64{2}}, {"reordered-events", 4, []uint64{4, 3}}} {
		t.Run(tc.name, func(t *testing.T) {
			idx, e := fpsrep.Build(fpsarena.Snapshot{Epoch: 7, Tick: tc.tick, Entities: []fpsarena.Entity{{ID: 1, Kind: fpsarena.Player}}})
			if e != nil {
				t.Fatal(e)
			}
			var enc fpsrep.Encoder
			body, e := enc.Encode(idx, 1, fpsrep.AOIDelta)
			if e != nil {
				t.Fatal(e)
			}
			var events []fpsarena.Event
			for _, tick := range tc.ticks {
				events = append(events, fpsarena.Event{Tick: tick, Actor: 1, Kind: "ack"})
			}
			b, e := updateFrame(time.Now().UnixNano(), body, events)
			if e != nil {
				t.Fatal(e)
			}
			a, other := net.Pipe()
			defer other.Close()
			c := Client{conn: a, hello: Welcome{Seat: 1, Epoch: 7}, stopWatch: func() bool { return false }}
			go func() { writeAll(other, b) }()
			u, e := c.Read()
			if e == nil || u.Tick != 0 || u.WireBytes != 0 || u.Objects != nil {
				t.Fatalf("invalid frame counted as applied: %+v %v", u, e)
			}
		})
	}
}
