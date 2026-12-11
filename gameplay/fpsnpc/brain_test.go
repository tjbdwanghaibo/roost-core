package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

func player(id uint64, x, z float64) fpsarena.Entity {
	return fpsarena.Entity{ID: id, Kind: fpsarena.Player, HP: 100, Pos: fpsarena.Vec3{X: x, Z: z}}
}

func TestFullAndEvenFramedCallersAgree(t *testing.T) {
	var owner, socket fpsnpc.Brain
	get := func(id uint64) (fpsarena.Entity, bool) {
		if id < 3 || id > 102 {
			t.Fatalf("read an observer or non-NPC: %d", id)
		}
		return player(id, float64((id-3)%10), -54+float64((id-3)/10)), true
	}
	var decisions, fires, bolts, lastAction, lastBolt [103]int
	for tick := 1; tick <= 600; tick++ {
		cohort := 0
		for id := uint64(3); id <= 102; id++ {
			in, ok := owner.Input(id, uint64(tick), get)
			if tick%2 == 0 {
				other, sok := socket.Input(id, uint64(tick), get)
				if ok != sok || in != other {
					t.Fatalf("caller difference seat=%d tick=%d", id, tick)
				}
			}
			if !ok {
				continue
			}
			if tick%2 == 1 || in.Seq != 0 || math.Hypot(in.MoveX, in.MoveZ) > 1 || (in.MoveX == 0 && in.MoveZ == 0) {
				t.Fatalf("bad movement/sequence/cadence seat=%d tick=%d %+v", id, tick, in)
			}
			cohort++
			decisions[id]++
			if in.Action != "" {
				if d := tick - lastAction[id]; lastAction[id] != 0 && d != 30 {
					t.Fatalf("bad action interval %d", d)
				}
				lastAction[id] = tick
				d := math.Sqrt(in.Aim.X*in.Aim.X + in.Aim.Y*in.Aim.Y + in.Aim.Z*in.Aim.Z)
				if math.Abs(d-1) > 1e-10 {
					t.Fatalf("bad aim length: %v", d)
				}
			}
			switch in.Action {
			case "":
			case "fire":
				fires[id]++
			case "bolt":
				bolts[id]++
				if d := tick - lastBolt[id]; lastBolt[id] != 0 && d < 90 {
					t.Fatalf("overlapping bolt lifetimes: %d", d)
				}
				lastBolt[id] = tick
			default:
				t.Fatal(in.Action)
			}
		}
		if tick%2 == 0 && (cohort < 33 || cohort > 34) {
			t.Fatalf("uneven cohort at %d: %d", tick, cohort)
		}
	}
	for seat := 3; seat <= 102; seat++ {
		if decisions[seat] != 100 || fires[seat] != 15 || bolts[seat] != 5 {
			t.Fatalf("seat %d: decisions=%d fire=%d bolt=%d", seat, decisions[seat], fires[seat], bolts[seat])
		}
	}
	never := func(uint64) (fpsarena.Entity, bool) { panic("invalid seat consulted perception") }
	for _, id := range []uint64{0, 1, 2, 103, math.MaxUint64} {
		if _, ok := owner.Input(id, 6, never); ok {
			t.Fatal("non-NPC issued input", id)
		}
	}
}

func TestPerceptionLossBackupAndRespawn(t *testing.T) {
	var brain fpsnpc.Brain
	environment := map[uint64]fpsarena.Entity{
		1: player(1, -1, -54), 2: player(2, -.5, -54), 3: player(3, 0, -54),
		4: player(4, 4, -54), 5: player(5, -3, -54), 6: player(6, 0, -54),
	}
	get := func(id uint64) (fpsarena.Entity, bool) {
		if id < 3 || id > 102 {
			t.Fatalf("invalid candidate: %d", id)
		}
		e, ok := environment[id]
		return e, ok
	}
	in, ok := brain.Input(3, 30, get)
	if !ok || in.Action != "fire" || in.Aim.X <= 0 {
		t.Fatal("did not prefer living partner", in)
	}
	delete(environment, 4) // absent from THIS seat's socket, regardless of actual world position
	in, ok = brain.Input(3, 60, get)
	if !ok || in.Action != "fire" || in.Aim.X >= 0 {
		t.Fatal("did not switch to visible backup", in)
	}
	dead := environment[5]
	dead.HP = 0
	environment[5] = dead
	environment[4] = player(4, 130, -54) // full-world adapter must not use this as a target
	environment[6] = fpsarena.Entity{ID: 6, Kind: fpsarena.Crate, HP: 1}
	in, ok = brain.Input(3, 90, get)
	if !ok || in.Action != "" || math.Hypot(in.MoveX, in.MoveZ) == 0 {
		t.Fatal("should move without firing with no legitimate target", in)
	}
	delete(environment, 4)
	private, _ := brain.Input(3, 90, get)
	if private != in {
		t.Fatal("private and unfiltered distant views must agree")
	}
	self := environment[3]
	self.HP = 0
	environment[3] = self
	for tick := uint64(91); tick <= 270; tick++ {
		if _, ok = brain.Input(3, tick, get); ok {
			t.Fatal("submitted while dead", tick)
		}
	}
	self.HP = 100
	environment[3], environment[4] = self, player(4, 2, -54)
	if in, ok = brain.Input(3, 276, get); !ok || math.Hypot(in.MoveX, in.MoveZ) == 0 {
		t.Fatal("did not resume on first live decision", in)
	}
	if in, ok = brain.Input(3, 300, get); !ok || in.Action != "fire" {
		t.Fatal("did not resume shooting", in)
	}
	delete(environment, 3)
	if _, ok = brain.Input(3, 306, get); ok {
		t.Fatal("submitted without self")
	}
}

func TestSparseViewDiscoveryCostsBoundedLookups(t *testing.T) {
	var brain fpsnpc.Brain
	for target := uint64(4); target <= 102; target++ {
		found := false
		for tick := uint64(30); tick <= 750 && !found; tick += 30 {
			calls := 0
			in, _ := brain.Input(3, tick, func(id uint64) (fpsarena.Entity, bool) {
				calls++
				if id == 3 || id == target {
					return player(id, float64(id%2), -54), true
				}
				return fpsarena.Entity{}, false
			})
			if calls > 10 {
				t.Fatalf("more than 10 reads for one decision: %d", calls)
			}
			found = in.Action != ""
		}
		if !found {
			t.Fatalf("never discovered the only visible NPC: %d", target)
		}
	}
}

func TestSteersInwardAtPlayfieldEdges(t *testing.T) {
	var brain fpsnpc.Brain
	for _, p := range []fpsarena.Vec3{{X: -22, Z: -70}, {X: -22, Z: -38}, {X: 22, Z: -70}, {X: 22, Z: -38}} {
		for tick := uint64(6); tick <= 240; tick += 6 {
			in, ok := brain.Input(3, tick, func(id uint64) (fpsarena.Entity, bool) { return player(id, p.X, p.Z), id == 3 })
			if !ok || p.X*in.MoveX >= 0 || (p.Z+54)*in.MoveZ >= 0 {
				t.Fatalf("steered outward at %+v: %+v", p, in)
			}
		}
	}
}
