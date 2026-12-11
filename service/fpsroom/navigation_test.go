package fpsroom

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

// Force a publish *inside* tick 1. This test-only barrier checks the scheduler's identity guarantee, not performance.
func TestNavigationSnapshotSpansWholeTick(t *testing.T) {
	load := func(name string) *navasset.Mesh {
		t.Helper()
		f, e := os.Open("../../tools/unitynav/verification~/samples/" + name + ".nav.json")
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		m, e := navasset.Load(f)
		if e != nil {
			t.Fatal(e)
		}
		return m
	}
	closed, opened := load("stacked-closed"), load("stacked-ramp")
	mgr, e := navmanager.New(closed, navmanager.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var before, first, newMap *navmanager.Snapshot
	cfg := Config{Scenario: fpsarena.Scenario{Players: 2}, Tokens: map[string]uint64{"test-seat": 1}, Navigation: &NavigationHooks{Manager: mgr, Before: func(tick uint64, w *fpsarena.World, s *navmanager.Snapshot) {
		before = s
		if tick == 1 {
			first = s
			ticket, err := mgr.TryRebuild(ctx, s, func(context.Context, *navmanager.Snapshot) (navmanager.Candidate, error) {
				return navmanager.Candidate{Mesh: opened}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-ticket.Done:
				if r.Err != nil {
					t.Fatal(r.Err)
				}
				newMap = r.Published
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}, After: func(s fpsarena.Snapshot, nav *navmanager.Snapshot) {
		if before != nav {
			t.Fatal("mixed map versions inside a tick")
		}
		switch s.Tick {
		case 1:
			if nav != first || nav == mgr.Pin() {
				t.Fatal("tick did not retain old version across CAS")
			}
		case 2:
			if nav != newMap || nav.Revision() != first.Revision()+1 {
				t.Fatal("next tick did not pick up published version")
			}
			cancel()
		}
	}}}
	room, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = room.simulate(ctx); e != nil {
		t.Fatal(e)
	}
	if newMap == nil || before != newMap {
		t.Fatal("second tick missing")
	}
}
