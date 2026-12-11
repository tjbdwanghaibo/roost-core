package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

func TestStandardProfileUsesOriginalIntents(t *testing.T) {
	var original fpsnpc.Brain
	named := fpsnpc.Brain{Profile: "standard"}
	get := func(id uint64) (fpsarena.Entity, bool) { return player(id, float64(id%7), -54), true }
	for tick := uint64(0); tick < 600; tick++ {
		for id := uint64(3); id <= 102; id++ {
			a, ok := original.Input(id, tick, get)
			b, okNamed := named.Input(id, tick, get)
			if a != b || ok != okNamed {
				t.Fatalf("seat %d tick %d: standard differs from zero profile", id, tick)
			}
		}
	}
}

func TestComplexDecisionWindows(t *testing.T) {
	for _, profile := range []string{"burst", "sustain"} {
		t.Run(profile, func(t *testing.T) {
			brain := fpsnpc.Brain{Profile: profile}
			var opportunities [103]int
			get := func(id uint64) (fpsarena.Entity, bool) {
				if id < 3 || id > 102 {
					t.Fatalf("looked outside NPC roster: %d", id)
				}
				return player(id, float64(id%3), -54), true
			}
			for tick := uint64(0); tick <= 144; tick++ {
				for id := uint64(1); id <= 103; id++ {
					in, ok := brain.Input(id, tick, get)
					if ok != (id >= 3 && id <= 102 && tick > 0 && tick%6 == 2*((id-3)%3)) {
						t.Fatalf("wrong decision cohort: seat %d tick %d", id, tick)
					}
					if !ok {
						continue
					}
					want := "fire"
					if profile == "burst" && opportunities[id]%12 >= 4 {
						want = ""
					}
					if in.Action != want || in.Seq != 0 || in.SeenTick != 0 || math.Hypot(in.MoveX, in.MoveZ) > .86+1e-12 {
						t.Fatalf("seat %d opportunity %d: got %+v, want action %q", id, opportunities[id], in, want)
					}
					opportunities[id]++
				}
			}
		})
	}
}

func TestPatrolRefreshesTargetAndLifeIndependently(t *testing.T) {
	brain := fpsnpc.Brain{Profile: "burst"}
	view := map[uint64]fpsarena.Entity{3: player(3, 0, -54), 6: player(6, 4, -54), 102: player(102, -2, -54)}
	get := func(id uint64) (fpsarena.Entity, bool) { e, ok := view[id]; return e, ok }
	if in, _ := brain.Input(3, 6, get); in.Action != "fire" || in.Aim.X <= 0 {
		t.Fatalf("no first target: %+v", in)
	}
	if in, _ := brain.Input(6, 6, get); in.Action != "fire" {
		t.Fatal("other seat did not start its own cycle")
	}
	dead := view[6]
	dead.HP = 0
	view[6] = dead
	if in, _ := brain.Input(3, 12, get); in.Action != "fire" || in.Aim.X >= 0 {
		t.Fatalf("did not discard dead cached target and discover remote seat ID: %+v", in)
	}
	if _, ok := brain.Input(6, 12, get); ok {
		t.Fatal("submitted for dead seat")
	}
	delete(view, 102)
	view[101] = player(101, 19, -54) // available to the full-world adapter, beyond the local range
	view[100] = player(99, -1, -54)  // wrong ID
	view[99] = fpsarena.Entity{ID: 99, Kind: fpsarena.Crate, HP: 1}
	if in, _ := brain.Input(3, 18, get); in.Action != "" {
		t.Fatalf("used missing, far or invalid target: %+v", in)
	}
	view[6] = player(6, -4, -54)
	if in, _ := brain.Input(6, 30, get); in.Action != "fire" {
		t.Fatal("reborn seat did not start a fresh burst")
	}
	if in, _ := brain.Input(3, 30, get); in.Action != "" {
		t.Fatal("another seat's death reset the living seat's cycle")
	}
}

func TestReacquireRespawnSegment(t *testing.T) {
	// A fresh pad can be in the middle of another edge, well away from
	// the old corner. Check both an observed death and a skipped dead seat.
	for _, observed := range []bool{true, false} {
		brain := fpsnpc.Brain{Profile: "sustain"}
		r := fpsarena.ComplexRoute(3)
		mid := func(a, b fpsarena.Vec3) fpsarena.Vec3 {
			return fpsarena.Vec3{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2, Z: (a.Z + b.Z) / 2}
		}
		self := player(3, 0, 0)
		self.Pos = mid(r[0], r[1])
		get := func(id uint64) (fpsarena.Entity, bool) { return self, id == self.ID }
		brain.Input(3, 6, get)
		tick := uint64(192)
		if observed {
			self.HP = 0
			brain.Input(3, 12, get)
			tick = 18 // exercise explicit reset, independently of elapsed-time recovery
		}
		self.HP, self.Pos = 100, mid(r[2], r[3])
		in, ok := brain.Input(3, tick, get)
		x, z := r[3].X-self.Pos.X, r[3].Z-self.Pos.Z
		d := math.Hypot(x, z)
		if !ok || math.Hypot(in.MoveX-.86*x/d, in.MoveZ-.86*z/d) > 1e-9 {
			t.Fatalf("observed death %v: old cursor after respawn, got %+v", observed, in)
		}
	}
}
