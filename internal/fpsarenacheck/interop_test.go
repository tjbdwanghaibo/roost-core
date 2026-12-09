package fpsarenacheck_test

import (
	"context"
	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	rep "github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	room "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"net"
	"testing"
	"time"
)

// Both geometry backends expose the same actual window. This test observes only the public TCP
// clients: the shooter receives a verdict; the nearby bystander sees the glass change but no
// private shot receipt. No world hooks or fake client coordinates are used.
func TestWindowOnTheWire(t *testing.T) {
	for _, backend := range []string{"proxy", "mesh"} {
		t.Run(backend, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			start := make(chan struct{})
			s, e := room.New(room.Config{Scenario: arena.Scenario{Players: 4, Layout: "spread", Epoch: 7, TraceMode: backend}, Mode: rep.TieredDelta, Tokens: map[string]uint64{"left": 1, "bystander": 3}, Start: start})
			if e != nil {
				t.Fatal(e)
			}
			ln, e := net.Listen("tcp4", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			end := make(chan error, 1)
			go func() { end <- s.Serve(ctx, ln) }()
			defer func() {
				cancel()
				ln.Close()
				if e := <-end; e != nil {
					t.Error(e)
				}
			}()
			a, e := room.Dial(ctx, ln.Addr().String(), "left")
			if e != nil {
				t.Fatal(e)
			}
			defer a.Close()
			b, e := room.Dial(ctx, ln.Addr().String(), "bystander")
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			close(start)
			initial, e := a.Read()
			if e != nil {
				t.Fatal(e)
			}
			var glass uint64
			for id, ob := range initial.Objects {
				if ob.Kind == arena.Glass && ob.HP > 0 {
					glass = id
					break
				}
			}
			if glass == 0 {
				t.Fatal("no intact window in baseline")
			}
			shoot := arena.Input{Seq: 1, Aim: arena.Vec3{X: -.125, Z: -1}, Action: "fire", SeenTick: initial.Tick}
			for range 2 {
				if e = a.Send(shoot); e != nil {
					t.Fatal(e)
				}
			}
			receipt := 0
			var thru uint64
			for n := 0; n < 10; n++ {
				u, e := a.Read()
				if e != nil {
					t.Fatal(e)
				}
				thru = u.Tick
				for _, v := range u.Events {
					if v.Kind == "shatter" && v.Target == glass && v.Seq == 1 {
						receipt++
					}
				}
				if n >= 3 && receipt == 1 && u.Objects[glass].HP == 0 {
					break
				}
			}
			if receipt != 1 {
				t.Fatalf("wanted exactly one authoritative shatter, got %d", receipt)
			}
			for {
				u, e := b.Read()
				if e != nil {
					t.Fatal(e)
				}
				if len(u.Events) > 0 {
					t.Fatalf("bystander received private verdict: %+v", u.Events)
				}
				if u.Tick >= thru {
					v, ok := u.Objects[glass]
					if !ok || v.HP != 0 || v.Flags&1 == 0 {
						t.Fatalf("missing replicated break: %+v", v)
					}
					break
				}
			}
		})
	}
}
