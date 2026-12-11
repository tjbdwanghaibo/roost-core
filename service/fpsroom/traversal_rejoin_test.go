package fpsroom

import (
	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"math"
	"testing"
)

func TestDisconnectStopsRouteButJumpLandsAndSeqSurvives(t *testing.T) {
	cfg := config()
	cfg.Scenario.TraversalCourse = true
	f := runRoom(t, cfg, false)
	c := f.dial(t, "one")
	b := f.dial(t, "two")
	if err := c.Send(a.Input{Seq: 1, Navigate: true, GoalX: 7, GoalZ: -5}); err != nil {
		t.Fatal(err)
	}
	var tick uint64
	for {
		u := read(t, c)
		if u.Objects[1].Flags&a.PlayerNavFollowing != 0 {
			tick = u.Tick
			break
		}
	}
	if err := c.Send(a.Input{Seq: 2, Jump: true}); err != nil {
		t.Fatal(err)
	}
	for {
		u := read(t, c)
		if u.Objects[1].Flags&a.PlayerAirborne != 0 {
			tick = u.Tick
			break
		}
	}
	c.Close()
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[1] == nil })
	rejoined := f.dial(t, "one")
	if rejoined.Welcome().LastAcceptedSeq != 2 {
		t.Fatal("sequence lost on replacement")
	}
	u := read(t, rejoined)
	if u.Objects[1].Flags&(a.PlayerNavPending|a.PlayerNavFollowing) != 0 {
		t.Fatal("old route kept by replacement")
	}
	var pos a.Vec3
	for {
		v := read(t, b)
		p := v.Objects[1]
		if v.Tick > tick+4 && p.Flags&a.PlayerAirborne == 0 {
			if math.Abs(p.Pos.Y) > .001 || p.Flags&(a.PlayerNavPending|a.PlayerNavFollowing) != 0 {
				t.Fatal(p)
			}
			pos = p.Pos
			break
		}
	}
	for range 4 {
		u := read(t, b)
		if p := u.Objects[1]; p.Pos != pos || p.SourceTick != u.Tick {
			t.Fatal("stale route moved disconnected seat", p)
		}
	}
}
