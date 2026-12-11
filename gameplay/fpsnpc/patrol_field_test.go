package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

func complexWorld(t *testing.T) *fpsarena.World {
	t.Helper()
	w, err := fpsarena.NewWorld(fpsarena.Scenario{NPCBattle: true, NPCComplex: true, TraversalCourse: true, TraceMode: "proxy"})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// Use the real Submit/Step boundary. Never count sent actions as shots, spawn
// offsets as motion, or the change from a corpse to a spawn pad as a climb.
func TestComplexBattleThirtySeconds(t *testing.T) {
	for _, profile := range []string{"burst", "sustain"} {
		t.Run(profile, func(t *testing.T) {
			w := complexWorld(t)
			brain := fpsnpc.Brain{Profile: profile}
			type seat struct {
				seq               uint32
				shots, still      int
				lastShot, deathAt uint64
				metres            float64
				heading           fpsarena.Vec3
			}
			var seats [103]seat
			var totalShots, hits, blocked, deaths, spawns, worstStill int
			var peak float64
			var doors, upperCrossings, turns, wallStops int
			solids := fpsarena.ComplexGeometry()
			minGap := uint64(math.MaxUint64)
			prev := w.Snapshot()
			for range 30 * fpsarena.SimHz {
				for id := uint64(3); id <= 102; id++ {
					in, ok := brain.Input(id, prev.Tick, w.NPCEntity)
					if !ok {
						continue
					}
					seats[id].seq++
					in.Seq = seats[id].seq
					if err := w.Submit(id, in); err != nil {
						t.Fatalf("submit seat %d tick %d: %v", id, prev.Tick, err)
					}
				}
				next, shots := w.StepWithShots()
				var segments [103]fpsarena.Shot
				for _, executed := range shots {
					shot := executed.Presentation(fpsarena.MaxFireSegment, func(uint64) bool { return true })
					if shot.Kind != fpsarena.ShotFire || shot.Actor < 3 || shot.Actor > 102 {
						t.Fatalf("not an NPC hitscan: %+v", shot)
					}
					s := &seats[shot.Actor]
					if s.lastShot != 0 {
						gap := shot.Tick - s.lastShot
						if gap < 6 || gap%6 != 0 {
							t.Fatalf("seat %d executed off cadence: gap %d", shot.Actor, gap)
						}
						minGap = min(minGap, gap)
					}
					segments[shot.Actor] = shot
					s.lastShot = shot.Tick
					s.shots++
					totalShots++
				}
				var contact [103]bool // one contact verdict per hitscan, never both blocked and hit
				for _, e := range next.Events {
					if e.Actor < 3 || e.Actor > 102 || contact[e.Actor] || segments[e.Actor].Seq != e.Seq {
						t.Fatalf("duplicate or unmatched shot verdict: %+v", e)
					}
					contact[e.Actor] = true
					switch e.Kind {
					case "hit":
						if e.Actor < 3 || e.Actor > 102 || e.Target < 3 || e.Target > 102 || e.Target == e.Actor {
							t.Fatalf("invalid damage receipt: %+v", e)
						}
						hits++
					case "blocked":
						if e.Target != 0 {
							t.Fatal("static obstruction disclosed a target", e)
						}
						blocked++
						if stoppedAtWall(segments[e.Actor], solids) {
							wallStops++
						}
					}
				}
				for id := 3; id <= 102; id++ {
					s := &seats[id]
					a, b := prev.Entities[id-1], next.Entities[id-1]
					switch {
					case a.HP > 0 && b.HP > 0:
						d := math.Hypot(b.Pos.X-a.Pos.X, b.Pos.Z-a.Pos.Z)
						s.metres += d
						peak = max(peak, d*fpsarena.SimHz)
						if d < 1e-6 {
							s.still++
							worstStill = max(worstStill, s.still)
						} else {
							s.still = 0
							h := fpsarena.Vec3{X: (b.Pos.X - a.Pos.X) / d, Z: (b.Pos.Z - a.Pos.Z) / d}
							if s.heading != (fpsarena.Vec3{}) && h.X*s.heading.X+h.Z*s.heading.Z < .5 {
								turns++
							}
							s.heading = h
							if throughDoor(a.Pos, b.Pos, solids) {
								doors++
							}
							if a.Pos.Y > 2 && b.Pos.Y > 2 && crosses(a.Pos.X, b.Pos.X, 0) {
								upperCrossings++ // actually crossed the field centre above ground
							}
						}
					case a.HP > 0:
						s.heading = fpsarena.Vec3{}
						s.still, s.deathAt = 0, next.Tick
						deaths++
					case b.HP > 0:
						if b.HP != 100 || next.Tick-s.deathAt < 3*fpsarena.SimHz {
							t.Fatalf("invalid rebirth seat %d at %d after death %d", id, next.Tick, s.deathAt)
						}
						spawns++
					}
				}
				prev = next
			}
			least := math.Inf(1)
			for id := 3; id <= 102; id++ {
				s := seats[id]
				if s.shots == 0 || s.metres <= 1 {
					t.Errorf("seat %d: %.2f live metres, %d shots", id, s.metres, s.shots)
				}
				least = min(least, s.metres)
			}
			if math.Abs(peak-5.16) > 1e-7 || minGap != 6 || deaths == 0 || spawns == 0 || blocked == 0 || worstStill > fpsarena.SimHz/2 {
				t.Errorf("peak %.9f m/s; minimum gap %d ticks; deaths %d; respawns %d; blocked %d; longest standstill %d ticks", peak, minGap, deaths, spawns, blocked, worstStill)
			}
			if doors == 0 || upperCrossings == 0 || turns == 0 || wallStops == 0 {
				t.Fatal("missing door/upper/turn/wall-stop evidence", doors, upperCrossings, turns, wallStops)
			}
			t.Logf("door crossings %d; upper centre crossings %d; turns >60° %d; blocked segments ending on a wall face %d", doors, upperCrossings, turns, wallStops)
			t.Logf("1800 steps; min live travel %.2f m; peak %.3f m/s; %d hitscans, min gap %d ticks; hits %d, static obstructions %d, deaths %d, respawns %d; longest live standstill %d ticks", least, peak, totalShots, minGap, hits, blocked, deaths, spawns, worstStill)
		})
	}
}
