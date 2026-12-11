package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

// Interpolate the precise original closed-plane crossing. Only a single live
// grounded movement step that clears the jambs counts; neither walking round
// an end nor a respawn on the far side can satisfy this witness.
func crossesAperture(a, b fpsarena.Entity, c, h fpsarena.Vec3) bool {
	if a.HP <= 0 || b.HP <= 0 || a.Pos.Y != 0 || b.Pos.Y != 0 || !crosses(a.Pos.Z, b.Pos.Z, c.Z) {
		return false
	}
	dx, dz := b.Pos.X-a.Pos.X, b.Pos.Z-a.Pos.Z
	if math.Hypot(dx, dz) > .101 {
		return false
	}
	x := a.Pos.X + (c.Z-a.Pos.Z)/dz*dx
	return math.Abs(x-c.X) < h.X-.32
}

// Pure-Go acceptance through the same ordinary Submit + 60 Hz authority that
// the host drives: executed shots, actual later impacts, real door poses and
// same-life feet on both sides. No editing HP/spawns or directly toggling props.
func TestDynamicFieldTwoLoads(t *testing.T) {
	counts := map[string]int{}
	for _, profile := range []string{"burst", "sustain"} {
		t.Run(profile, func(t *testing.T) {
			w, err := fpsarena.NewWorld(fpsarena.Scenario{NPCBattle: true, NPCComplex: true, NPCDynamic: true, TraversalCourse: true, TraceMode: "proxy"})
			if err != nil {
				t.Fatal(err)
			}
			brain := fpsnpc.Brain{Profile: profile}
			prev := w.Snapshot()
			type seat struct {
				seq         uint32
				sent, shots int
				birth, last uint64
				metres      float64
			}
			var seats, warmSeats [103]seat
			var warmNav fpsarena.YardNavStats
			var opens, closes, panelHits, fire, bolt, liveBolts, delayedBoltHits, doorPass, wallPass, deaths, respawns int
			var openAt, closedAt, reopenedAt, firstDamage, downAt uint64
			// Receipt key must include the shooter; seq alone repeats across seats.
			type key struct {
				actor uint64
				seq   uint32
			}
			type launch struct {
				kind fpsarena.ShotKind
				tick uint64
			}
			launched := map[key]launch{}
			wallKinds := map[fpsarena.ShotKind]int{}
			getMap := func() (fpsarena.Entity, fpsarena.Entity) {
				d, _ := w.DynamicFixture(fpsarena.DynamicDoorID)
				p, _ := w.DynamicFixture(fpsarena.DynamicWallID)
				return d, p
			}
			door, wall := getMap()
			for range 38 * fpsarena.SimHz {
				var submitted [103]fpsarena.Input
				for id := uint64(1); id <= 102; id++ {
					s := &seats[id]
					in, ok := brain.DynamicInput(id, prev.Tick, w)
					due := id >= 3 && prev.Tick != 0 && prev.Tick%6 == 2*((id-3)%3) && prev.Entities[id-1].HP > 0
					if ok != due {
						t.Fatalf("decision cohort seat=%d tick=%d input=%t wanted=%t", id, prev.Tick, ok, due)
					}
					if !ok {
						continue
					}
					if s.birth == 0 {
						s.birth = prev.Tick
					}
					if in.Action == "fire" || in.Action == "bolt" {
						if profile == "burst" && (prev.Tick-s.birth)/6%12 >= 4 {
							t.Fatalf("seat %d fired outside burst gate on completed tick %d", id, prev.Tick)
						}
					}
					if in.Navigate || in.Jump || in.SeenTick != 0 || math.Hypot(in.MoveX, in.MoveZ) > .860000001 {
						t.Fatalf("unexpected movement/rewind: %+v", in)
					}
					s.seq++
					in.Seq = s.seq
					submitted[id] = in
					if err := w.Submit(id, in); err != nil {
						t.Fatalf("rejected %s seat %d tick %d: %v", in.Action, id, prev.Tick, err)
					}
					s.sent++
				}
				next, shots := w.StepWithShots()
				d, p := getMap()
				if next.Tick == 8*fpsarena.SimHz && (p.HP != fpsarena.DynamicWallMaxHP || d.Flags&1 != 0 || opens != 0) {
					t.Fatalf("warmup changed map: door=%+v panel=%+v", d, p)
				}
				for _, e := range shots {
					sh := e.Presentation(fpsarena.MaxFireSegment, func(uint64) bool { return true })
					if sh.Actor < 3 || sh.Actor > 102 {
						t.Fatal("non-NPC shot", sh)
					}
					s := &seats[sh.Actor]
					in := submitted[sh.Actor]
					if in.Seq != sh.Seq || s.last != 0 && sh.Tick-s.last < 6 {
						t.Fatalf("unmatched or too fast %+v", sh)
					}
					s.last = sh.Tick
					s.shots++
					launched[key{sh.Actor, sh.Seq}] = launch{sh.Kind, sh.Tick}
					switch sh.Kind {
					case fpsarena.ShotFire:
						if in.Action != "fire" {
							t.Fatal(sh, in)
						}
						fire++
					case fpsarena.ShotBolt:
						if in.Action != "bolt" {
							t.Fatal(sh, in)
						}
						bolt++
					default:
						t.Fatal(sh)
					}
				}
				for _, e := range next.Events {
					if e.Target == 1 || e.Target == 2 || e.Actor < 3 || e.Actor > 102 {
						t.Fatal("observer or unauthorized receipt", e)
					}
					f := launched[key{e.Actor, e.Seq}]
					if f.kind == fpsarena.ShotBolt && e.Tick > f.tick && e.Kind == "hit" {
						delayedBoltHits++
					}
					if e.Target == fpsarena.DynamicWallID && (e.Kind == "hit" || e.Kind == "shatter") {
						if f.tick == 0 || e.Actor != fpsarena.DynamicWallOperator {
							t.Fatalf("wall hit without matching real operator shot: %+v, %+v", e, f)
						}
						panelHits++
						wallKinds[f.kind]++
					}
					if e.Target == fpsarena.DynamicDoorID && e.Kind == "door" && (e.Actor != fpsarena.DynamicDoorOperator || submitted[e.Actor].Action != "use") {
						t.Fatal("non-operator toggle", e)
					}
				}
				if d.Flags&1 != door.Flags&1 {
					if d.Flags&1 != 0 {
						opens++
						if openAt == 0 {
							openAt = next.Tick
						} else if reopenedAt == 0 {
							reopenedAt = next.Tick
						}
					} else {
						closes++
						if closedAt == 0 {
							closedAt = next.Tick
						}
					}
				}
				if p.HP < wall.HP && firstDamage == 0 {
					firstDamage = next.Tick
				}
				if p.HP == 0 && wall.HP > 0 {
					downAt = next.Tick
				}
				for _, e := range next.Entities {
					if e.Kind == fpsarena.Bolt {
						liveBolts++
					}
				}
				for id := 1; id <= 102; id++ {
					a, b := prev.Entities[id-1], next.Entities[id-1]
					s := &seats[id]
					if id <= 2 && (b.HP != 100 || b.Pos != a.Pos) {
						t.Fatal("observer not intact/stationary", b)
					}
					if a.HP > 0 && b.HP == 0 {
						s.birth = 0
						deaths++
					}
					if a.HP == 0 && b.HP > 0 {
						respawns++
					}
					if a.HP > 0 && b.HP > 0 {
						s.metres += math.Hypot(a.Pos.X-b.Pos.X, a.Pos.Z-b.Pos.Z)
					}
					if crossesAperture(a, b, fpsarena.DynamicDoorClosed(), fpsarena.DynamicDoorHalfSize(false)) {
						if door.Flags&1 == 0 {
							t.Fatal("walked through closed door", next.Tick, id)
						}
						if id == int(fpsarena.DynamicDoorOperator) {
							doorPass++
						}
					}
					if crossesAperture(a, b, fpsarena.DynamicWallCenter(), fpsarena.DynamicWallHalfSize()) {
						if wall.HP != 0 {
							t.Fatal("walked through intact wall", next.Tick, id)
						}
						if id == int(fpsarena.DynamicWallOperator) {
							wallPass++
						}
					}
				}
				if next.Tick == 8*fpsarena.SimHz {
					warmSeats, warmNav = seats, w.DynamicNavStats()
				}
				prev, door, wall = next, d, p
			}
			nav := w.DynamicNavStats()
			for i, n := range nav.Seats {
				a, b := warmSeats[n.ID], seats[n.ID]
				m := warmNav.Seats[i]
				if n.Requests-m.Requests < 2 || n.Successes == m.Successes || n.Metres-m.Metres <= 1 || b.sent-a.sent < 2 || b.shots == a.shots || b.metres-a.metres <= 1 {
					t.Errorf("seat %d incomplete in 30 s window: %d requests, %d successes, %.2f path metres, %d inputs, %d executed shots, %.2f live metres", n.ID, n.Requests-m.Requests, n.Successes-m.Successes, n.Metres-m.Metres, b.sent-a.sent, b.shots-a.shots, b.metres-a.metres)
				}
			}
			if nav.Detours == 0 || nav.MapReplans == 0 || nav.Expansions == 0 || nav.DistinctMoved != 100 || nav.Peak > nav.Budget {
				t.Error("missing bounded A* route, replan or live movement", nav.YardNavCounters, nav.DistinctMoved, nav.Peak)
			}
			if opens < 2 || closes < 1 || !(8*60 < openAt && openAt < closedAt && closedAt < reopenedAt && reopenedAt <= 25*60) || !(8*60 < firstDamage && firstDamage < downAt && downAt <= 25*60) || doorPass == 0 || wallPass == 0 || panelHits != 5 || wallKinds[fpsarena.ShotFire] == 0 || wallKinds[fpsarena.ShotBolt] == 0 {
				t.Errorf("course open/close/reopen %d/%d/%d firstDamage/down %d/%d; passes door/wall %d/%d, damage shot kinds=%v", openAt, closedAt, reopenedAt, firstDamage, downAt, doorPass, wallPass, wallKinds)
			}
			if fire == 0 || bolt == 0 || liveBolts == 0 || delayedBoltHits == 0 || deaths == 0 || respawns == 0 {
				t.Error("missing actual combat", fire, bolt, liveBolts, delayedBoltHits, deaths, respawns)
			}
			counts[profile] = fire + bolt
			t.Logf("38 sim s: fire/bolt %d/%d, delayed bolt hit receipts %d, door opened/closed/reopened %d/%d/%d, wall hit/down %d/%d, operators crossed door/wall %d/%d, A* %+v", fire, bolt, delayedBoltHits, openAt, closedAt, reopenedAt, firstDamage, downAt, doorPass, wallPass, nav.YardNavCounters)
		})
	}
	if len(counts) == 2 && counts["sustain"] <= counts["burst"] {
		t.Errorf("expected higher actual sustained load, got %v", counts)
	}
}
