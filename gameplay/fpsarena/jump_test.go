package fpsarena

import (
	"math"
	"testing"
)

func TestJumpTrajectoryAndAirborneEdges(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	w.entity(1).Pos = Vec3{X: 24}
	submit(t, w, 1, Input{Seq: 1, Jump: true})
	submit(t, w, 1, Input{Seq: 2, MoveX: 1}) // same-tick update must not erase a tap
	var peak float64
	var landed int
	for i := 1; i <= 60; i++ {
		if i > 1 && w.states[0].Flags&PlayerAirborne != 0 {
			submit(t, w, 1, Input{Seq: uint32(i + 1), Jump: true, MoveX: 1})
		}
		e := w.Step().Entities[0]
		peak = max(peak, e.Pos.Y)
		if e.Flags&PlayerAirborne != 0 {
			if landed != 0 {
				t.Fatal("midair input was buffered through landing", e)
			}
			time := float64(i) / SimHz
			if math.Abs(e.Pos.Y-(7.8*time-9*time*time)) > 1e-9 || math.Abs(e.Vel.Y-(7.8-18*time)) > 1e-9 || math.Abs(e.Vel.X-6) > 1e-9 {
				t.Fatal("wrong Y/Vy or lost horizontal control", i, e)
			}
		} else {
			if landed == 0 {
				landed = i
			}
			if e.Vel.Y != 0 || e.Pos.Y != 0 {
				t.Fatal("unstable landing", e)
			}
		}
	}
	if math.Abs(peak-1.69) > 1e-9 || landed < 52 || landed > 53 {
		t.Fatalf("peak=%.12f landing tick=%d", peak, landed)
	}
	submit(t, w, 1, Input{Seq: w.LastAcceptedSeq(1), Jump: true})
	if w.Step().Entities[0].Flags&PlayerAirborne != 0 {
		t.Fatal("duplicate sequence restarted a jump")
	}
	submit(t, w, 1, Input{Seq: w.LastAcceptedSeq(1) + 1, Jump: true})
	if e := w.Step().Entities[0]; e.Vel.Y <= 0 || e.Flags&PlayerAirborne == 0 {
		t.Fatal("fresh edge after landing did not jump", e)
	}
	t.Logf("outdoor peak %.2f m; landed on tick %d", peak, landed)
}

func jumpClear(t *testing.T, w *World, e Entity) {
	t.Helper()
	b, _ := shape(e)
	if w.scene.walkBlocked(0, b) || e.Pos.Y < w.scene.ground(e.Pos.X, e.Pos.Z) {
		t.Fatal("player penetrated static scene", w.tick, e)
	}
	for _, ob := range w.states[len(w.seats):] {
		if a, ok := shape(ob); ok && b.overlaps(a) {
			t.Fatal("player penetrated dynamic obstacle", w.tick, e, ob)
		}
	}
}

func TestJumpRoomCrateCeilingAndWalkOff(t *testing.T) {
	w := makeWorld(t, 1, "spread", "mesh")
	w.states[0].Pos = Vec3{X: 5.6, Z: 4} // real crate centred at (7,.75,4)
	var peak float64
	for i := 1; i <= 70; i++ {
		// Push against the side while ascending, then stop above the box.
		move := 1.0
		if w.states[0].Pos.X >= 6.95 {
			move = 0
		}
		submit(t, w, 1, Input{Seq: uint32(i), Jump: i == 1, MoveX: move})
		e := w.Step().Entities[0]
		jumpClear(t, w, e)
		peak = max(peak, e.Pos.Y)
		if i >= 40 && (e.Flags&PlayerAirborne != 0 || e.Pos.Y != 1.5 || e.Vel.Y != 0) {
			t.Fatal("not supported by indoor crate", i, e)
		}
	}
	if w.states[0].Pos.X < 6.95 || math.Abs(peak-1.6) > 1e-9 {
		t.Fatal("crate route/ceiling contact not reached", w.states[0], peak)
	}
	// From the top only 0.1 m of headroom remains; must still land on it.
	submit(t, w, 1, Input{Seq: 71, Jump: true})
	if e := w.Step().Entities[0]; e.Flags&PlayerAirborne == 0 || math.Abs(e.Pos.Y-1.6) > 1e-9 || e.Vel.Y != 0 {
		t.Fatal("jump from crate ignored roof", e)
	}
	for range 15 {
		jumpClear(t, w, w.Step().Entities[0])
	}
	if w.states[0].Pos.Y != 1.5 || w.states[0].Flags&PlayerAirborne != 0 {
		t.Fatal("did not settle onto crate")
	}
	fell := false
	for i := 0; i < 65; i++ {
		submit(t, w, 1, Input{Seq: uint32(72 + i), MoveX: -1})
		e := w.Step().Entities[0]
		jumpClear(t, w, e)
		if e.Pos.Y > 0 && e.Pos.Y < 1.5 {
			if e.Flags&PlayerAirborne == 0 || e.Vel.Y >= 0 {
				t.Fatal("no falling velocity off edge", e)
			}
			fell = true
		}
	}
	if !fell || w.states[0].Pos.Y != 0 || w.states[0].Flags&PlayerAirborne != 0 {
		t.Fatal("snapped off crate or did not land", w.states[0])
	}
	t.Logf("room apex %.2f m; stable crate support at 1.50 m", peak)
}

func TestJumpOutdoorTraversalCourse(t *testing.T) {
	for station, centre := range sites {
		for _, ob := range []struct {
			x, top float64
		}{{-10, .55}, {-6, 1.05}, {-2, 1.5}} {
			w, err := NewWorld(Scenario{Players: 1, TraversalCourse: true})
			if err != nil {
				t.Fatal(err)
			}
			ob.x += centre.X
			w.states[0].Pos = Vec3{X: ob.x - .45, Z: centre.Z - 23.5}
			// Enter from the ground; never place the character on the test surface.
			for i := 1; i <= 65; i++ {
				dx := 0.0
				if w.states[0].Pos.X < ob.x+.15 {
					dx = 1
				}
				submit(t, w, 1, Input{Seq: uint32(i), Jump: i == 1, MoveX: dx})
				e := w.Step().Entities[0]
				jumpClear(t, w, e)
			}
			start := w.states[0]
			if start.Pos.Y != ob.top || start.Flags&PlayerAirborne != 0 || start.Vel.Y != 0 {
				t.Fatal("could not mount course box", ob, start)
			}
			for i := 66; i <= 87; i++ {
				submit(t, w, 1, Input{Seq: uint32(i), MoveX: 1})
				e := w.Step().Entities[0]
				jumpClear(t, w, e)
				if e.Pos.Y != ob.top || e.Vel.Y != 0 || e.Flags&PlayerAirborne != 0 {
					t.Fatal("lost support crossing the flat top", ob, e)
				}
			}
			distance := w.states[0].Pos.X - start.Pos.X
			if distance < 2 {
				t.Fatal("could not move two metres on top", ob, distance)
			}
			falling := false
			for i := 88; i <= 160; i++ {
				submit(t, w, 1, Input{Seq: uint32(i), MoveZ: 1})
				e := w.Step().Entities[0]
				jumpClear(t, w, e)
				falling = falling || (e.Pos.Y < ob.top && e.Pos.Y > 0 && e.Vel.Y < 0 && e.Flags&PlayerAirborne != 0)
			}
			if e := w.states[0]; !falling || e.Pos.Y != 0 || e.Vel.Y != 0 || e.Flags&PlayerAirborne != 0 {
				t.Fatal("no fall or stable ground landing after walking off", ob, e)
			}
			t.Logf("station %d, course top %.2f m: traversed %.2f m at constant height before walking off", station+1, ob.top, distance)
		}
	}
}

func TestJumpClipsLintelOverhangingShoulder(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	if !w.toggle(w.entity(propBase)) {
		t.Fatal("could not open the door")
	}
	// The centre is OUTSIDE both roof and doorway, but the back edge of the
	// body remains under the 2.8 m lintel. A centre ray incorrectly misses it.
	w.states[0].Pos = Vec3{X: 3, Z: 8.35}
	submit(t, w, 1, Input{Seq: 1, Jump: true})
	var peak float64
	for range 60 {
		e := w.Step().Entities[0]
		jumpClear(t, w, e)
		peak = max(peak, e.Pos.Y)
	}
	if math.Abs(peak-1) > 1e-9 || w.states[0].Pos.Y != 0 {
		t.Fatal("partial-footprint lintel contact/landing failed", peak, w.states[0])
	}
}

func TestJumpAgainstWallDoorAndWorldLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		x, z float64
		dz   float64
	}{{"wall", 3, -7, -1}, {"door", 3, 7, 1}, {"window", -1, -9, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			w := makeWorld(t, 1, "spread", "proxy")
			w.states[0].Pos = Vec3{X: tc.x, Z: tc.z}
			for i := 1; i <= 60; i++ {
				submit(t, w, 1, Input{Seq: uint32(i), MoveZ: tc.dz, Jump: i == 1})
				e := w.Step().Entities[0]
				jumpClear(t, w, e)
				if math.Abs(e.Pos.Z-tc.z) >= 1 {
					t.Fatal("jump crossed barrier", e)
				}
			}
		})
	}
	w := makeWorld(t, 1, "spread", "proxy")
	x, z := mapHalf-.4, -mapHalf+.4
	w.states[0].Pos = Vec3{x, w.scene.ground(x, z), z}
	submit(t, w, 1, Input{Seq: 1, Jump: true, MoveX: 1, MoveZ: -1})
	for range 65 {
		e := w.Step().Entities[0]
		jumpClear(t, w, e)
		if e.Pos.X > mapHalf-.32 || e.Pos.Z < -mapHalf+.32 {
			t.Fatal("jump left playable extent", e)
		}
	}
	e := w.states[0]
	if e.Pos.X != mapHalf-.32 || e.Pos.Z != -mapHalf+.32 || e.Pos.Y != w.scene.ground(e.Pos.X, e.Pos.Z) || e.Vel != (Vec3{}) || e.Flags&PlayerAirborne != 0 {
		t.Fatal("did not settle at terrain edge", e)
	}
}

func TestJumpAndCombatShareFrozenPoses(t *testing.T) {
	w := makeWorld(t, 2, "spread", "proxy")
	w.states[0].Pos = Vec3{X: 25}
	w.states[1].Pos = Vec3{X: 30}
	// Both operators jump and shoot on the same step. Even a lethal first action
	// must not erase the second operator's shot from the frozen pre-action view.
	w.states[0].HP, w.states[1].HP = 20, 20
	submit(t, w, 1, Input{Seq: 1, Jump: true, Action: "fire", Aim: Vec3{X: 1}, Navigate: true, GoalX: 40})
	submit(t, w, 2, Input{Seq: 1, Jump: true, Action: "fire", Aim: Vec3{X: -1}, Navigate: true, GoalX: 42})
	s := w.Step()
	if len(s.Events) != 2 || s.Events[0].Actor != 1 || s.Events[1].Actor != 2 || s.Entities[0].HP != 0 || s.Entities[1].HP != 0 {
		t.Fatal("jump interfered with frozen shot order", s.Events, s.Entities[:2])
	}
	for _, e := range s.Entities[:2] {
		if e.Pos.Y <= 0 || e.Vel != (Vec3{}) || e.Flags != 0 {
			t.Fatal("death failed to clear jump or navigation", e)
		}
	}
	w = makeWorld(t, 2, "spread", "proxy")
	w.states[0].Pos, w.states[1].Pos = Vec3{X: 25}, Vec3{X: 30}
	w.Step() // both grounded, historic tick 1
	submit(t, w, 2, Input{Seq: 1, Jump: true})
	for range 10 {
		w.Step()
	}
	// Low shot that clears the ground but would pass below the currently rising target.
	aim := Vec3{X: 1, Y: -.24}
	o := add(w.states[0].Pos, Vec3{Y: eyeHeight})
	if h := w.scene.trace(o, mul(aim, 160), w.states, 1, false); h.id == 2 {
		t.Fatal("bad rewind control: current ray hits airborne target")
	}
	submit(t, w, 1, Input{Seq: 1, SeenTick: 1, Action: "fire", Aim: aim})
	eventIs(t, w.Step(), 1, 2, "hit")
	if w.states[1].HP != 80 || w.states[1].Flags&PlayerAirborne == 0 {
		t.Fatal("rewound damage ignored airborne player")
	}
}

func TestJumpDoesNotReserveActionOrEnlargeBoltPool(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	w.states[0].Pos = Vec3{X: 25}
	submit(t, w, 1, Input{Seq: 1, Jump: true})
	w.Step()
	for i := 0; i < 2; i++ {
		submit(t, w, 1, Input{Seq: uint32(2 + i), Jump: true, Action: "bolt", Aim: Vec3{Y: 1}})
		w.Step()
		p := w.bolts[i]
		if p.seq != uint32(2+i) || w.states[0].Flags&PlayerAirborne == 0 || math.Abs(p.entity.Pos.Y-(w.states[0].Pos.Y+eyeHeight+boltSpeed/SimHz)) > 1e-9 {
			t.Fatal("bolt not spawned at airborne authority's eye", p, w.states[0])
		}
		for range cooldownTicks - 1 {
			w.Step()
		}
	}
	if err := w.Submit(1, Input{Seq: 4, Jump: true, Action: "bolt", Aim: Vec3{Y: 1}}); err != errRate || w.LastAcceptedSeq(1) != 3 || len(w.bolts) != 2 || w.seats[0].jump {
		t.Fatal("accepted third simultaneous bolt/partial input", err, w.seats[0])
	}
}

func TestJumpSeatHandoffCancelsIntentNotAirbornePhysics(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	w.states[0].Pos = Vec3{X: 24}
	start := w.states[0].Pos
	submit(t, w, 1, Input{Seq: 1, Jump: true, Navigate: true, GoalX: 40})
	w.CancelSeatTraversal(1)
	if e := w.Step().Entities[0]; e.Pos != start || e.Flags != 0 || w.LastAcceptedSeq(1) != 1 {
		t.Fatal("handoff carried queued traversal or reset stream", e)
	}
	submit(t, w, 1, Input{Seq: 2, Jump: true})
	w.Step()
	w.CancelSeatTraversal(1)
	e := w.Step().Entities[0]
	if e.Pos.Y <= 0 || e.Flags&PlayerAirborne == 0 || e.Vel.Y <= 0 {
		t.Fatal("handoff teleported or suspended an airborne avatar", e)
	}
	for range 60 {
		w.Step()
	}
	if e := w.states[0]; e.Pos != start || e.Flags != 0 || e.Vel.Y != 0 || w.LastAcceptedSeq(1) != 2 {
		t.Fatal("did not finish physical jump after handoff", e)
	}
}

func TestJumpInvalidGoalAndFixtureReset(t *testing.T) {
	w := fixtureWorld(t, 16)
	for _, in := range []Input{{Seq: 1, Jump: true, GoalX: math.NaN()}, {Seq: 1, GoalZ: 4}, {Seq: 1, Navigate: true, GoalX: math.NaN()}, {Seq: 1, Navigate: true, GoalZ: math.Inf(-1)}, {Seq: 1, Navigate: true, GoalX: mapHalf}, {Seq: 1, Navigate: true, GoalX: mapHalf + .01}, {Seq: 1, Navigate: true, GoalZ: -mapHalf - 1}, {Seq: 1, Navigate: true, MoveX: .01}, {Seq: 1, Navigate: true, MoveZ: -1}} {
		if w.Submit(1, in) == nil || w.LastAcceptedSeq(1) != 0 || w.seats[0] != (seatState{}) {
			t.Fatalf("invalid goal consumed input: %+v", in)
		}
	}
	submit(t, w, 1, Input{Seq: 1, Jump: true, MoveX: 1})
	w.Step()
	if w.states[0].Flags&PlayerAirborne == 0 {
		t.Fatal("test did not launch")
	}
	submit(t, w, 1, Input{Seq: 2, Jump: true, Navigate: true, GoalX: 42, GoalZ: -15})
	if w.states[0].Flags&PlayerNavPending == 0 {
		t.Fatal("test did not queue navigation before visit")
	}
	preset(t, w, 1, "visit", 2)
	at := w.states[0].Pos
	for range 60 {
		e := w.Step().Entities[0]
		if e.Pos != at || e.Vel != (Vec3{}) || e.Flags != 0 || w.LastAcceptedSeq(1) != 2 {
			t.Fatal("visit carried old edge, momentum, navigation or rewound watermark", e)
		}
	}
}
