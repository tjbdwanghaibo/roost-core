package fpsarena

import (
	"math"
	"reflect"
	"testing"
)

func fixtureWorld(t *testing.T, n int) *World {
	t.Helper()
	w, e := NewWorld(Scenario{Players: n, Epoch: 12345})
	if e != nil {
		t.Fatal(e)
	}
	return w
}
func preset(t *testing.T, w *World, id uint64, verb string, site int) {
	t.Helper()
	if e := w.ApplyLabFixture(id, verb, site); e != nil {
		t.Fatal(e)
	}
}
func labDistance(a, b Vec3) float64 { d := sub(a, b); return math.Sqrt(dot(d, d)) }
func checkPlacement(t *testing.T, w *World) {
	t.Helper()
	for i, player := range w.states[:len(w.seats)] {
		body, on := shape(player)
		if !on || player.Pos.Y != w.scene.ground(player.Pos.X, player.Pos.Z) || w.scene.walkBlocked(0, body) {
			t.Fatalf("seat %d not safely on floor: %+v", player.ID, player)
		}
		for j, other := range w.states {
			if i == j {
				continue
			}
			if b, ok := shape(other); ok && body.overlaps(b) {
				t.Fatalf("%d overlaps %d", player.ID, other.ID)
			}
		}
	}
}
func TestLabFixturePlacementAndTiers(t *testing.T) {
	for n := 16; n <= 80; n++ {
		w := fixtureWorld(t, n)
		preset(t, w, 2, "spread", 0)
		checkPlacement(t, w)
		for i, p := range w.states[:n] {
			if i < 2 && labDistance(p.Pos, sites[i]) > 16 {
				t.Fatalf("seat %d not at numbered station %d", i+1, i+1)
			}
			var tiers [3]bool
			for j, q := range w.states[:n] {
				if i == j {
					continue
				}
				d := labDistance(p.Pos, q.Pos)
				switch {
				case d < 19:
					tiers[0] = true
				case d > 21 && d < 59:
					tiers[1] = true
				case d > 61 && d < 99:
					tiers[2] = true
				}
			}
			if tiers != [3]bool{true, true, true} {
				t.Fatalf("n=%d seat=%d lacks a stable distance band: %v", n, p.ID, tiers)
			}
		}
		initial := append([]Entity(nil), w.states...)
		preset(t, w, 1, "hotspot", 0)
		checkPlacement(t, w)
		for _, p := range w.states[:n] {
			if math.Abs(p.Pos.X) > 9.4 || math.Abs(p.Pos.Z) > 7.5 {
				t.Fatal("not inside station 1")
			}
			for _, q := range w.states[:n] {
				if labDistance(p.Pos, q.Pos) > 19 {
					t.Fatal("no hot movement margin")
				}
			}
		}
		preset(t, w, 2, "spread", 0)
		if !reflect.DeepEqual(w.states, initial) {
			t.Fatal("layout not repeatable")
		}
		for site := 1; site <= 8; site++ {
			for _, op := range []uint64{1, 2} {
				preset(t, w, op, "visit", site)
				checkPlacement(t, w)
				if labDistance(w.states[op-1].Pos, sites[site-1]) > 27 {
					t.Fatal("visit went to wrong station")
				}
			}
		}
	}
}
func TestLabFixtureRejectsOutsideContract(t *testing.T) {
	w := fixtureWorld(t, 16)
	before := w.Snapshot()
	for _, bad := range []struct {
		id   uint64
		verb string
		site int
	}{{0, "visit", 1}, {3, "spread", 0}, {1, "teleport", 1}, {1, "visit", 0}, {2, "visit", 9}, {1, "spread", 1}, {2, "hotspot", -1}} {
		if w.ApplyLabFixture(bad.id, bad.verb, bad.site) == nil {
			t.Fatal(bad)
		}
	}
	if !reflect.DeepEqual(before, w.Snapshot()) {
		t.Fatal("invalid request changed world")
	}
	for _, n := range []int{2, 15, 81, 128} {
		if fixtureWorld(t, n).ApplyLabFixture(1, "spread", 0) == nil {
			t.Fatalf("illegal lab player count %d", n)
		}
	}
}
func TestLabVisitClearsOnlyMovedSeatAndCombatHistory(t *testing.T) {
	w := fixtureWorld(t, 16)
	preset(t, w, 1, "spread", 0)
	// An unambiguous historical sightline in open terrain. Without history invalidation
	// a queued shot from #3 would damage #2 at its old location after #2 visited #1.
	w.states[2].Pos = add(w.states[1].Pos, Vec3{Z: -5})
	w.Step()
	oldTick := w.tick
	from := add(w.states[2].Pos, Vec3{Y: eyeHeight})
	if h := w.scene.trace(from, Vec3{Z: 160}, w.history[oldTick%13].states, 3, w.mesh); h.id != 2 {
		t.Fatalf("no pre-visit sightline: %+v", h)
	}
	if e := w.Submit(2, Input{Seq: 12, MoveX: 1, Aim: Vec3{X: 1}, Action: "fire"}); e != nil {
		t.Fatal(e)
	}
	if e := w.Submit(3, Input{Seq: 7, MoveZ: -.3, Aim: Vec3{Z: 1}, Action: "fire", SeenTick: oldTick}); e != nil {
		t.Fatal(e)
	}
	w.states[1].Vel = Vec3{X: 4}
	w.states[2].HP = 33
	w.seats[1].bolts = 1
	w.seats[2].bolts = 1
	w.bolts = []projectile{{entity: Entity{ID: 10000, Kind: Bolt}, actor: 2}, {entity: Entity{ID: 10001, Kind: Bolt, Pos: Vec3{X: 200, Y: 4}}, actor: 3, expires: 1000}}
	w.nextBolt = 10002
	w.emit(2, 1, 12, "contact")
	w.emit(3, 4, 7, "contact")
	// Keep the other operator, actor #3's pending action/budget, and a mutated prop.
	w.states[16+1].HP = 0
	w.states[16+1].Flags = 1
	unrelated := append([]Entity(nil), w.states...)
	other := w.seats[2]
	oldHistoryOther := w.history[oldTick%13].states[2]
	preset(t, w, 2, "visit", 1)
	if w.tick != oldTick || w.epoch != 12345 || w.nextBolt != 10002 || w.seats[1] != (seatState{seq: 12}) || w.states[1].Vel != (Vec3{}) || labDistance(w.states[0].Pos, w.states[1].Pos) > 20 {
		t.Fatal("visit reset an identity/watermark or left stale motion")
	}
	for i, e := range unrelated {
		if i != 1 && w.states[i] != e {
			t.Fatalf("unrelated entity %d changed", e.ID)
		}
	}
	if w.seats[2] != other || w.history[oldTick%13].states[2] != oldHistoryOther || len(w.bolts) != 1 || w.bolts[0].actor != 3 || len(w.events) != 1 || w.events[0].Actor != 3 || len(w.hotUntil) != 2 || w.hotUntil[Pair{3, 4}] == 0 {
		t.Fatal("crossed visit scope")
	}
	if e := w.Submit(2, Input{Seq: 11}); e != errSequence {
		t.Fatal("old replay accepted", e)
	}
	if e := w.Submit(2, Input{Seq: 12, MoveX: 1}); e != nil || w.seats[1].move != (Vec3{}) {
		t.Fatal("duplicate reintroduced old motion")
	}
	if e := w.Submit(2, Input{Seq: 13, Aim: Vec3{Z: -1}, Action: "fire", SeenTick: oldTick}); e != nil {
		t.Fatal(e)
	}
	s := w.Step()
	if s.Tick != oldTick+1 || s.Epoch != 12345 || s.Entities[1].HP != 100 || s.Entities[2].HP != 33 {
		t.Fatalf("historical shot crossed a visit: %+v", s.Events)
	}
	for _, ev := range s.Events {
		if ev.Actor == 2 || ev.Target == 2 {
			t.Fatalf("old source or target survived the visit: %+v", ev)
		}
	}
	if w.history[s.Tick%13].states[1].HP != 100 || w.LastAcceptedSeq(2) != 13 || w.LastAcceptedSeq(3) != 7 {
		t.Fatal("no post-visit authority baseline")
	}
	for _, mode := range []string{"hotspot", "spread"} {
		preset(t, w, 2, mode, 0)
		if w.LastAcceptedSeq(2) != 13 || w.LastAcceptedSeq(3) != 7 || w.epoch != 12345 || w.tick != s.Tick || w.states[16+1].Flags != 1 {
			t.Fatal("global preset changed stream or map state")
		}
	}
}
