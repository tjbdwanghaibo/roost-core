package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

// Run one minute of actual game steps, not a positional/health approximation.
// Count only live-to-live travel, not respawn offsets. Attribute hits to the
// authoritative receipt and shot types to execution, never to a sent intent.
func TestBattleMinute(t *testing.T) {
	world, err := fpsarena.NewWorld(fpsarena.Scenario{NPCBattle: true, TraversalCourse: true})
	if err != nil {
		t.Fatal(err)
	}
	var brain fpsnpc.Brain
	type stat struct {
		seq                      uint32
		fire, bolt, hits, deaths int
		metres                   float64
	}
	var seats [103]stat
	prev := world.Snapshot()
	totalHits, totalDeaths := 0, 0
	for range 60 * fpsarena.SimHz {
		for id := uint64(3); id <= 102; id++ {
			in, ok := brain.Input(id, prev.Tick, world.NPCEntity)
			if !ok {
				continue
			}
			seats[id].seq++
			in.Seq = seats[id].seq
			if err := world.Submit(id, in); err != nil {
				t.Fatalf("seat %d after tick %d: %v", id, prev.Tick, err)
			}
		}
		next, shots := world.StepWithShots()
		for _, shot := range shots {
			s := shot.Presentation(0, nil)
			switch s.Kind {
			case fpsarena.ShotFire:
				seats[s.Actor].fire++
			case fpsarena.ShotBolt:
				seats[s.Actor].bolt++
			}
		}
		for _, e := range next.Events {
			if e.Kind == "hit" {
				if e.Actor < 3 || e.Actor > 102 || e.Target < 3 || e.Target > 102 || e.Actor == e.Target {
					t.Fatal("not an NPC pair", e)
				}
				seats[e.Actor].hits++
				totalHits++
			}
		}
		for i := 2; i < 102; i++ {
			a, b := prev.Entities[i], next.Entities[i]
			if a.HP > 0 && b.HP > 0 {
				seats[b.ID].metres += math.Hypot(a.Pos.X-b.Pos.X, a.Pos.Z-b.Pos.Z)
			} else if a.HP > 0 && b.HP == 0 {
				seats[b.ID].deaths++
				totalDeaths++
			}
			if b.Pos.X < -22 || b.Pos.X > 22 || b.Pos.Z < -70 || b.Pos.Z > -38 {
				t.Fatal("left S01", b.ID, b.Pos)
			}
		}
		prev = next
	}
	minDistance := math.Inf(1)
	for id := 3; id <= 102; id++ {
		s := seats[id]
		if s.metres <= 1 || s.fire == 0 || s.bolt == 0 || s.hits == 0 {
			t.Errorf("seat %d did not move, execute both actions and land a hit: %+v", id, s)
		}
		minDistance = min(minDistance, s.metres)
	}
	if totalDeaths == 0 {
		t.Fatal("no authoritative deaths")
	}
	t.Logf("3600 steps; minimum live travel %.2f m, %d confirmed NPC hits and %d deaths", minDistance, totalHits, totalDeaths)
}
