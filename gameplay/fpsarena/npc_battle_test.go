package fpsarena

import (
	"reflect"
	"testing"
)

func battleWorld(t *testing.T, mode string) *World {
	t.Helper()
	w, err := NewWorld(Scenario{NPCBattle: true, TraceMode: mode, TraversalCourse: true})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNPCBattleRosterAndOwnerRead(t *testing.T) {
	w := battleWorld(t, "proxy")
	s := w.Snapshot()
	var players []Entity
	for _, e := range s.Entities {
		if e.Kind == Player {
			players = append(players, e)
		}
	}
	if len(players) != 102 || len(s.Entities) != 102+3*len(sites) {
		t.Fatalf("got %d players among %d entities", len(players), len(s.Entities))
	}
	for i, e := range players {
		got, ok := w.NPCEntity(uint64(i + 1))
		if !ok || got != e || e.ID != uint64(i+1) || e.HP != 100 || e.Pos.Y != w.scene.ground(e.Pos.X, e.Pos.Z) {
			t.Fatalf("seat %d: %+v", i+1, e)
		}
		if i < 2 {
			if e.Pos.X != -4+float64(i)*8 || e.Pos.Z != -29 {
				t.Fatal("observer not at S01", e)
			}
		} else {
			pair := (i - 2) / 2
			x := float64(pair%5-2)*8 + (float64((i-2)%2)-.5)*3.6
			z := -54 + (float64(pair/5)-4.5)*3
			if e.Pos.X != x || e.Pos.Z != z || x < -22 || x > 22 || z < -70 || z > -38 {
				t.Fatal("not at S01 pair home", e)
			}
		}
		b, _ := shape(e)
		if w.scene.walkBlocked(0, b) {
			t.Fatal("spawn inside static geometry", e)
		}
		for _, prop := range s.Entities[102:] {
			if pb, solid := shape(prop); solid && pb.overlaps(b) {
				t.Fatalf("%d overlaps prop %d", e.ID, prop.ID)
			}
		}
		for _, prior := range players[:i] {
			d := sub(e.Pos, prior.Pos)
			if dot(d, d) < 9 {
				t.Fatalf("%d and %d start too close", prior.ID, e.ID)
			}
		}
	}
	for _, id := range []uint64{0, 103, propBase} {
		if _, ok := w.NPCEntity(id); ok {
			t.Fatalf("unexpected seat %d", id)
		}
	}
	got, _ := w.NPCEntity(4)
	got.HP--
	if again, _ := w.NPCEntity(4); again == got {
		t.Fatal("perception aliases authority")
	}
	if a := testing.AllocsPerRun(100, func() { _, _ = w.NPCEntity(4) }); a != 0 {
		t.Fatalf("per-seat read allocated %.1f times", a)
	}
	submit(t, w, 1, Input{Seq: 1, MoveZ: -1, Jump: true})
	submit(t, w, 102, Input{Seq: 1, MoveX: 1})
	n := w.Step()
	if n.Entities[0].Pos.Z >= players[0].Pos.Z || n.Entities[0].Pos.Y <= players[0].Pos.Y || n.Entities[101].Pos.X <= players[101].Pos.X {
		t.Fatal("observer or NPC cannot move")
	}
}

// Keep the rest of the S01 roster in place. The two observers stand directly
// on the line from NPC 3 to NPC 4; z=-38 is just clear of every other NPC row.
func battleLane(w *World) {
	for i, x := range []float64{-2, 0, -4, 4} {
		w.states[i].Pos = Vec3{X: x, Z: -38}
	}
}

func TestNPCBattleObserversNeverShootOrBlock(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		for _, action := range []string{"current", "historical", "bolt"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				w := battleWorld(t, mode)
				battleLane(w)
				for _, id := range []uint64{1, 2} {
					for _, forbidden := range []string{"fire", "bolt", "use"} {
						if err := w.Submit(id, Input{Seq: 1, Action: forbidden, Aim: Vec3{X: 1}}); err == nil || w.LastAcceptedSeq(id) != 0 {
							t.Fatal("observer action accepted", id, forbidden)
						}
					}
				}
				first := w.Step()
				in := Input{Seq: 1, Action: "fire", Aim: Vec3{X: 1}}
				if action == "historical" {
					in.SeenTick = first.Tick
				} else if action == "bolt" {
					in.Action = "bolt"
				}
				submit(t, w, 3, in)
				s, shots := w.StepWithShots()
				if len(shots) != 1 || shots[0].Shooter() != 3 {
					t.Fatal("expected one executed NPC shot", shots)
				}
				for action == "bolt" && len(s.Events) == 0 && s.Tick < first.Tick+6 {
					s = w.Step()
				}
				eventIs(t, s, 3, 4, "hit")
				if s.Entities[3].HP != 80 || s.Entities[0].HP != 100 || s.Entities[1].HP != 100 {
					t.Fatal("bad damage through observers", s.Entities[:4])
				}
			})
		}
	}
}

func TestNPCBattleRealDeathAndNextLife(t *testing.T) {
	w := battleWorld(t, "proxy")
	battleLane(w)
	// NPC 4 is moving and has two long-lived upward bolts when killed. Every
	// lost HP below has an actual fire -> trace -> impact -> hit receipt.
	for shot := 1; shot <= 5; shot++ {
		for w.tick < uint64((shot-1)*cooldownTicks) {
			w.Step()
		}
		switch shot {
		case 1, 2:
			submit(t, w, 4, Input{Seq: uint32(shot), Action: "bolt", Aim: Vec3{Y: 1}})
		case 3:
			if w.Submit(4, Input{Seq: 3, Action: "bolt", Aim: Vec3{Y: 1}}) != errRate {
				t.Fatal("a third bolt was accepted")
			}
			submit(t, w, 4, Input{Seq: 3, MoveX: 1})
		case 5:
			submit(t, w, 4, Input{Seq: 4, Navigate: true, GoalX: 14, GoalZ: -38})
		}
		submit(t, w, 3, Input{Seq: uint32(shot), Action: "fire", Aim: Vec3{X: 1}})
		s := w.Step()
		eventIs(t, s, 3, 4, "hit")
		if e := s.Entities[3]; e.HP != int16(100-20*shot) {
			t.Fatalf("shot %d -> %+v", shot, e)
		}
	}
	dead, _ := w.NPCEntity(4)
	deathTick := w.tick
	if dead.HP != 0 || dead.Pos.X <= 4 || w.seats[3].bolts != 2 || w.nav.jobs[3].stage != navIdle {
		t.Fatal("bad death state", dead, w.seats[3])
	}
	for n := 1; n <= 179; n++ {
		if err := w.Submit(4, Input{Seq: 5, MoveX: -1, Action: "fire", Aim: Vec3{X: 1}}); err == nil {
			t.Fatal("dead seat queued input")
		}
		s := w.Step()
		if e := s.Entities[3]; e != dead || w.LastAcceptedSeq(4) != 4 || len(w.bolts) > 2 {
			t.Fatal("early respawn/movement or stale intent", n, e)
		}
	}
	born := w.Step()
	fresh, ok := w.NPCEntity(4)
	if !ok || born.Tick != deathTick+180 || fresh != born.Entities[3] || fresh.ID != dead.ID || fresh.HP != 100 || fresh.Vel != (Vec3{}) || fresh.Flags != 0 {
		t.Fatal("not reborn cleanly after 180 steps", born.Tick, fresh)
	}
	if w.seats[3] != (seatState{seq: 4}) || len(w.bolts) != 0 || len(born.Hot) != 0 || w.nav.active != 0 {
		t.Fatal("previous life not cleared", w.seats[3], born.Hot)
	}
	if err := w.Submit(4, Input{Seq: 1, MoveX: 1}); err != errSequence {
		t.Fatal("previous life sequence replayed", err)
	}
	for _, f := range w.history {
		if f.tick < born.Tick && f.states[3].HP != 0 {
			t.Fatalf("pre-birth frame %d exposes a live target", f.tick)
		}
	}
	submit(t, w, 3, Input{Seq: 6, Action: "fire", Aim: Vec3{X: 1}, SeenTick: born.Tick - 1})
	submit(t, w, 4, Input{Seq: 5, Action: "fire", Aim: Vec3{Y: 1}, SeenTick: born.Tick - 1})
	s, shots := w.StepWithShots()
	if len(shots) != 1 || shots[0].Shooter() != 3 || s.Entities[3] != fresh {
		t.Fatal("pre-birth target/origin or old navigation leaked", shots, s.Events, s.Entities[3])
	}
	for _, e := range s.Events {
		if e.Target == 4 || e.Actor == 4 {
			t.Fatalf("new life involved in pre-birth combat: %+v", e)
		}
	}
	for i := uint32(6); i <= 7; i++ {
		for j := 1; j < cooldownTicks; j++ {
			w.Step()
		}
		submit(t, w, 4, Input{Seq: i, Action: "bolt", Aim: Vec3{Y: 1}})
		w.Step()
	}
	for j := 1; j < cooldownTicks; j++ {
		w.Step()
	}
	if w.LastAcceptedSeq(4) != 7 || w.seats[3].bolts != 2 || len(w.bolts) != 2 || w.Submit(4, Input{Seq: 8, Action: "bolt", Aim: Vec3{Y: 1}}) != errRate {
		t.Fatal("bad new-life sequence or bolt budget")
	}
}

func TestNPCBattleVacancyAndFallback(t *testing.T) {
	w := battleWorld(t, "proxy")
	if _, ok := w.battleVacancy(3, Vec3{X: -8.5, Z: -23.5}); ok {
		t.Fatal("vacancy inside static traversal box")
	}
	if _, ok := w.battleVacancy(3, Vec3{X: 7, Z: 4}); ok {
		t.Fatal("vacancy inside dynamic crate")
	}
	first, ok := w.npcSpawn(3)
	if !ok {
		t.Fatal("missing preferred pad")
	}
	w.entity(1).Pos = add(first.Pos, Vec3{X: 1}) // close to but not overlapping the candidate's body
	second, ok := w.npcSpawn(3)
	if !ok || second.Pos == first.Pos {
		t.Fatal("did not skip the occupied pad")
	}
	w.entity(propBase + 2).Pos = add(second.Pos, Vec3{Y: .75})
	third, ok := w.npcSpawn(3)
	if !ok || third.Pos == first.Pos || third.Pos == second.Pos || third.Pos.Y != w.scene.ground(third.Pos.X, third.Pos.Z) {
		t.Fatal("did not find a grounded, unoccupied fallback", third)
	}
}

func TestNPCBattleNeverForcesBlockedRespawn(t *testing.T) {
	w := battleWorld(t, "proxy")
	home := w.states[3].Pos
	battleLane(w)
	for shot := 1; shot <= 5; shot++ {
		for w.tick < uint64((shot-1)*cooldownTicks) {
			w.Step()
		}
		submit(t, w, 3, Input{Seq: uint32(shot), Action: "fire", Aim: Vec3{X: 1}})
		eventIs(t, w.Step(), 3, 4, "hit")
	}
	corpse := w.states[3]
	if corpse.HP != 0 {
		t.Fatal("shot did not kill target")
	}
	for i := 0; i < 179; i++ {
		w.Step()
	}
	// Close the entire apron with a test-only solid; never mutate the shared scene.
	open := w.scene
	w.scene = new(scene)
	w.scene.addBox(box{Vec3{-30, 0, -75}, Vec3{30, 2, -35}})
	w.scene.build(0, len(w.scene.items))
	for i := 0; i < 3; i++ {
		if got := w.Step().Entities[3]; got != corpse {
			t.Fatalf("respawned without a free pad: %+v", got)
		}
	}
	w.scene = open
	w.states[1].Pos = home // only the preferred home stays unavailable
	if got := w.Step().Entities[3]; got.HP != 100 || got.Pos == home || got.Pos == corpse.Pos || got.ID != corpse.ID {
		t.Fatalf("did not retry on a safe fallback pad: %+v", got)
	}
}

func TestNPCBattleOffKeepsLargeRoomManual(t *testing.T) {
	w := makeWorld(t, 102, "spread", "proxy")
	if w.battle != nil || w.states[0].Pos != spreadSpawn(0, 0) || !reflect.DeepEqual(w.states[102:105], roomProps(0)) {
		t.Fatal("opt-out changed the existing room")
	}
	if _, ok := w.NPCEntity(3); ok {
		t.Fatal("ordinary room unexpectedly has a battle roster")
	}
	w.states[0].Pos, w.states[1].Pos = Vec3{Z: -38}, Vec3{X: 4, Z: -38}
	for shot := 1; shot <= 5; shot++ {
		for w.tick < uint64((shot-1)*cooldownTicks) {
			w.Step()
		}
		submit(t, w, 1, Input{Seq: uint32(shot), Action: "fire", Aim: Vec3{X: 1}})
		eventIs(t, w.Step(), 1, 2, "hit")
	}
	for i := 0; i <= 180; i++ {
		if s := w.Step(); s.Entities[1].HP != 0 {
			t.Fatal("opt-out unexpectedly respawned seat 2")
		}
	}
}
