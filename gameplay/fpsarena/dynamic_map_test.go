package fpsarena

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func dynamicTestWorld(t *testing.T, mode string) *World {
	t.Helper()
	w, err := NewWorld(Scenario{NPCBattle: true, NPCComplex: true, NPCDynamic: true, TraversalCourse: true, TraceMode: mode})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestDynamicMapIsolatedRosterAndReplication(t *testing.T) {
	for _, cfg := range []Scenario{{Players: 1, NPCDynamic: true}, {NPCBattle: true, NPCDynamic: true}, {NPCComplex: true, NPCDynamic: true}} {
		if _, err := NewWorld(cfg); err == nil {
			t.Fatal("dynamic without Switchyard roster", cfg)
		}
	}
	w := dynamicTestWorld(t, "proxy")
	other := dynamicTestWorld(t, "proxy")
	legacy := switchWorld(t, true)
	initial := other.Snapshot()
	if w.scene != legacy.scene || len(ComplexGeometry()) != 62 || len(w.states) != battleSeats+26 || !reflect.DeepEqual(w.states[battleSeats:battleSeats+24], legacy.states[battleSeats:]) {
		t.Fatal("changed static map or old roster/props")
	}
	upper := 0
	for i, e := range initial.Entities[:battleSeats] {
		if e.ID != uint64(i+1) || e.HP != 100 {
			t.Fatal(e)
		}
		if i < battleObservers && e != legacy.states[i] {
			t.Fatal("observer moved", e)
		}
		if i >= battleObservers && e.Pos.Y == yardDeck {
			upper++
		}
		for _, prev := range initial.Entities[:i] {
			if math.Hypot(e.Pos.X-prev.Pos.X, e.Pos.Z-prev.Pos.Z) < yardSpawnSpacing {
				t.Fatal("spawn overlap", e, prev)
			}
		}
	}
	if upper != 16 {
		t.Fatal("upper roster", upper)
	}
	for _, tc := range []struct {
		id   uint64
		kind Kind
	}{{1025, Door}, {1026, Crate}} {
		e, ok := w.DynamicFixture(tc.id)
		if !ok || e.ID != tc.id || e.Kind != tc.kind || e != initial.Entities[battleSeats+int(tc.id-propBase)] {
			t.Fatal(e, tc)
		}
		if _, ok := legacy.DynamicFixture(tc.id); ok {
			t.Fatal("present in old scene")
		}
	}
	if _, ok := w.DynamicFixture(1001); ok || legacy.DynamicRevision() != 0 {
		t.Fatal("legacy fixture counted")
	}
	if w.DynamicRevision() == 0 || w.DynamicMapStats().WallHP != DynamicWallMaxHP {
		t.Fatal(w.DynamicMapStats())
	}
	for _, e := range w.states[battleSeats+24:] {
		b, on := shape(e)
		if !on || w.scene.walkBlocked(0, b) {
			t.Fatal("fixture overlaps permanent collision", e, b)
		}
	}
	if err := w.Submit(1, Input{Seq: 1, Action: "fire", Aim: Vec3{Z: -1}}); err == nil {
		t.Fatal("observer used weapon")
	}
	submit(t, w, DynamicWallOperator, Input{Seq: 1, Action: "fire", Aim: Vec3{Z: -1}})
	w.Step()
	if other.DynamicMapStats().WallHP != 100 || !reflect.DeepEqual(other.Snapshot(), initial) || w.DynamicMapStats().WallHP != 80 {
		t.Fatal("shared authority state")
	}
}

func dynamicAct(t *testing.T, w *World, id uint64, action string, aim Vec3) Snapshot {
	t.Helper()
	for w.tick+1 < w.seats[id-1].nextAction {
		w.Step()
	}
	submit(t, w, id, Input{Seq: w.LastAcceptedSeq(id) + 1, Action: action, Aim: mul(aim, 1/math.Sqrt(dot(aim, aim)))})
	return w.Step()
}

func dynamicWalk(t *testing.T, w *World, id uint64, dz float64, steps int) {
	t.Helper()
	for n := 0; n < steps; n++ {
		if n%10 == 0 {
			submit(t, w, id, Input{Seq: w.LastAcceptedSeq(id) + 1, MoveZ: dz})
		}
		w.Step()
	}
	submit(t, w, id, Input{Seq: w.LastAcceptedSeq(id) + 1})
}

func TestDynamicDoorUseSweepsAndPassage(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		t.Run(mode, func(t *testing.T) {
			w := dynamicTestWorld(t, mode)
			doorID, id := DynamicDoorID, DynamicDoorOperator
			door := w.entity(doorID)
			actor := w.entity(id)
			ref := *door
			initial := w.DynamicMapStats()
			use := func() Snapshot { return dynamicAct(t, w, id, "use", sub(door.Pos, add(actor.Pos, Vec3{Y: eyeHeight}))) }
			cast := func() hit {
				return w.scene.trace(Vec3{19.3, 1.55, -60.4}, Vec3{Z: 3.5}, w.combatBodies(w.states), id, w.mesh)
			}
			if cast().id != doorID {
				t.Fatal("closed door not first contact", cast())
			}
			// A real projectile from the pad travels 2 m on its first step; the
			// next sweep contacts the closed door, not whatever is beyond it.
			dynamicAct(t, w, id, "bolt", Vec3{Z: 1})
			if len(w.bolts) != 1 {
				t.Fatal("closed door scored at launch")
			}
			eventIs(t, w.Step(), id, doorID, "contact")
			// No other body is moved to make the legitimate use succeed.
			s := use()
			eventIs(t, s, id, doorID, "door")
			if w.DynamicMapStats().DoorOpens != 1 || w.DynamicRevision() != initial.Revision+1 || cast().id == doorID {
				t.Fatal("door did not clear original ray", w.DynamicMapStats(), cast())
			}
			dynamicAct(t, w, id, "bolt", Vec3{Z: 1})
			w.Step()
			if len(w.bolts) != 1 || w.bolts[0].entity.Pos.Z <= ref.Pos.Z {
				t.Fatal("opened door still blocks bolt", w.bolts)
			}
			eventIs(t, use(), id, doorID, "door")
			if door.Flags != ref.Flags || math.Abs(door.Pos.Z-ref.Pos.Z) > 1e-10 || w.DynamicMapStats().DoorCloses != 1 {
				t.Fatal("close did not restore leaf", door)
			}
			// Player standing in the open sweep (but neither endpoint leaf) blocks opening.
			pinch := w.entity(6)
			old := pinch.Pos
			pinch.Pos = Vec3{19.0, 0, -59.1}
			before := w.DynamicRevision()
			use()
			if w.DynamicRevision() != before || door.Flags&1 != 0 {
				t.Fatal("opened through a player")
			}
			pinch.Pos = old
			dynamicWalk(t, w, id, 1, 36)
			if actor.Pos.Z >= door.Pos.Z || actor.Vel.Z != 0 {
				t.Fatal("walked through closed door", actor)
			}
			dynamicWalk(t, w, id, -1, 18) // back out of the swept arc before using the leaf
			eventIs(t, use(), id, doorID, "door")
			// A live body in the formerly closed doorway vetoes closing without incrementing revision.
			pinch.Pos = Vec3{19.6, 0, -58.12}
			before = w.DynamicRevision()
			use()
			if w.DynamicRevision() != before || door.Flags&1 == 0 {
				t.Fatal("closed on a player")
			}
			pinch.Pos = old
			dynamicWalk(t, w, id, 1, 43)
			if actor.Pos.Z < -57.5 || actor.Pos.X != 19.3 || actor.Pos.Y != 0 {
				t.Fatal("opened passage not traversable", actor)
			}
		})
	}
}

func TestDynamicWallAuthoritativeShotsSweepsAndWalk(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		t.Run(mode, func(t *testing.T) {
			w := dynamicTestWorld(t, mode)
			id := DynamicWallOperator
			wall := w.entity(DynamicWallID)
			actor := w.entity(id)
			exposure := Vec3{Z: -1}
			rev := w.DynamicRevision()
			before := w.DynamicMapStats()
			dynamicAct(t, w, id, "use", exposure)
			dynamicAct(t, w, id, "fire", Vec3{Y: 1})
			if wall.HP != 100 || w.DynamicMapStats().WallHits != 0 {
				t.Fatal("miss/use damaged wall")
			}
			if err := w.Submit(id, Input{Seq: w.LastAcceptedSeq(id) + 1, Action: "destroy", Aim: exposure}); err == nil {
				t.Fatal("client destruction verdict accepted")
			}
			dynamicWalk(t, w, id, -1, 38)
			if actor.Pos.Z <= wall.Pos.Z || actor.Vel.Z != 0 {
				t.Fatal("walk through intact wall", actor)
			}
			dynamicWalk(t, w, id, 1, 24) // genuine swept bolt takes two ticks, not hitscan
			dynamicAct(t, w, id, "bolt", exposure)
			if wall.HP != 100 || len(w.bolts) != 1 {
				t.Fatal("bolt scored on launch", actor.Pos, wall.HP)
			}
			eventIs(t, w.Step(), id, DynamicWallID, "hit")
			if wall.HP != 80 || len(w.bolts) != 0 || w.DynamicRevision() != rev {
				t.Fatal("sweep missed wall or reopened topology", wall, w.DynamicMapStats())
			}
			for i := 1; i <= 4; i++ {
				s := dynamicAct(t, w, id, "fire", exposure)
				want := "hit"
				if i == 4 {
					want = "shatter"
				}
				eventIs(t, s, id, DynamicWallID, want)
				if e := s.Entities[battleSeats+25]; e.ID != DynamicWallID || e.HP != int16(80-20*i) || e.Flags != DynamicWallFlag {
					t.Fatal("ordinary replicated wall state", e)
				}
			}
			s := w.DynamicMapStats()
			if s.WallHits != 5 || s.WallCollapses != 1 || s.WallHP != 0 || s.Tick != w.tick || s.Revision != rev+1 || before.WallHP != 100 {
				t.Fatal(before, s)
			}
			if _, err := json.Marshal(s); err != nil {
				t.Fatal(err)
			}
			// A fresh fire and a multi-tick bolt now contact the actual player on the far side;
			// the wall remains in replication but none of its old volume intercepts either.
			h := w.scene.trace(add(actor.Pos, Vec3{Y: eyeHeight}), Vec3{Z: -160}, w.combatBodies(w.states), id, w.mesh)
			if h.kind != Player {
				t.Fatal("no live seat on the far side", h)
			}
			target := w.entity(h.id)
			if target.Pos.Z >= wall.Pos.Z {
				t.Fatal("target not actually beyond the wall", target.Pos)
			}
			eventIs(t, dynamicAct(t, w, id, "fire", exposure), id, target.ID, "hit")
			dynamicAct(t, w, id, "bolt", exposure)
			for len(w.bolts) > 0 {
				w.Step()
			}
			if target.HP != 60 || w.DynamicMapStats().WallHits != 5 || w.DynamicRevision() != rev+1 {
				t.Fatal("post-collapse sweep", target, w.DynamicMapStats())
			}
			dynamicWalk(t, w, id, -1, 50)
			if actor.Pos.Z >= -43 || actor.Pos.X != 7 || actor.Pos.Y != 0 {
				t.Fatal("blocked after destruction", actor.Pos)
			}
		})
	}
}
