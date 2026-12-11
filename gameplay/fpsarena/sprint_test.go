package fpsarena

import (
	"math"
	"testing"
)

func sprintWorld(t *testing.T, imported, enabled bool) *World {
	t.Helper()
	cfg := Scenario{Players: 2, AllowSprint: enabled}
	if imported {
		pads := importPads()
		pads[0], pads[1] = Vec3{100, 0, 100}, Vec3{95, 0, 100}
		level, err := NewImportedLevel(geometrySource(t, importObjects()), pads, "gate")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Imported = level
	}
	w, err := NewWorld(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSprintFlatDistanceAndRelease(t *testing.T) {
	for _, src := range []struct {
		name     string
		imported bool
	}{{"imported", true}, {"station", false}} {
		t.Run(src.name, func(t *testing.T) {
			w := sprintWorld(t, src.imported, true)
			for _, x := range []float64{-1, 0, 1} {
				for _, z := range []float64{-1, 0, 1} {
					n := math.Hypot(x, z)
					if n == 0 {
						continue
					}
					w.states[0].Pos = Vec3{75, 0, 100} // clear, flat floor throughout all three legs
					for _, phase := range []struct {
						sprint bool
						speed  float64
					}{{false, 6}, {true, 9}, {false, 6}} {
						from := w.states[0].Pos
						importDrive(t, w, 1, Input{MoveX: x, MoveZ: z, Sprint: phase.sprint}, SimHz)
						got := sub(w.states[0].Pos, from)
						if math.Abs(got.X-phase.speed*x/n) > 1e-9 || math.Abs(got.Z-phase.speed*z/n) > 1e-9 || got.Y != 0 {
							t.Fatalf("axes (%v,%v), sprint %t: one-second displacement %+v, want %.1f m", x, z, phase.sprint, got, phase.speed)
						}
					}
				}
			}
		})
	}
}

func TestSprintCollidesAndRespectsBounds(t *testing.T) {
	for _, src := range []struct {
		name                  string
		imported              bool
		start                 Vec3
		wall, min, maxX, maxZ float64
	}{
		{"imported", true, Vec3{38, 0, 20}, 40, 0, 768, 512}, // closed gate, exported floor bounds
		{"station", false, Vec3{8, 0, 1}, 9.76, -mapHalf, mapHalf, mapHalf},
	} {
		t.Run(src.name, func(t *testing.T) {
			w := sprintWorld(t, src.imported, true)
			for _, sprint := range []bool{false, true} {
				w.states[0].Pos = src.start
				importDrive(t, w, 1, Input{MoveX: 1, Sprint: sprint}, 60)
				e := w.states[0]
				gap := src.wall - (e.Pos.X + .32)
				if gap < -1e-9 || gap > .15 || e.Pos.Y != 0 || e.Vel != (Vec3{}) {
					t.Fatalf("sprint=%t: wall gap %.4f, state %+v", sprint, gap, e)
				}
			}
			for _, s := range []float64{-1, 1} {
				x, z := src.maxX-.32, src.maxZ-.32
				if s < 0 {
					x, z = src.min+.32, src.min+.32
				}
				p := Vec3{X: x - s, Z: z - s}
				if !src.imported {
					p.Y = w.scene.ground(p.X, p.Z)
				}
				w.states[0].Pos = p
				importDrive(t, w, 1, Input{MoveX: s, MoveZ: s, Sprint: true}, 60)
				e := w.states[0]
				if e.Pos.X != x || e.Pos.Z != z || e.Vel != (Vec3{}) {
					t.Fatalf("bounds: got %+v, want centre at %.3f,%.3f", e, x, z)
				}
			}
		})
	}
}

func TestSprintRequiresOptInAndCannotLatch(t *testing.T) {
	for _, imported := range []bool{false, true} {
		w := sprintWorld(t, imported, false)
		if err := w.Submit(1, Input{Seq: 1, Sprint: true, MoveX: 1}); err == nil || w.LastAcceptedSeq(1) != 0 {
			t.Fatal("sprint changed legacy seat")
		}
	}
	w := sprintWorld(t, true, true)
	if err := w.Submit(1, Input{Seq: 1, Sprint: true, Navigate: true}); err == nil || w.LastAcceptedSeq(1) != 0 {
		t.Fatal("accepted sprinting a route")
	}
	try := func(in Input) { in.Seq = w.LastAcceptedSeq(1) + 1; submit(t, w, 1, in); w.Step() }
	try(Input{MoveX: 1, Sprint: true})
	try(Input{Sprint: true}) // Shift still down, all movement keys released
	stopped := func() {
		t.Helper()
		if w.states[0].Vel != (Vec3{}) || w.seats[0].sprint {
			t.Fatal("stale manual sprint", w.states[0], w.seats[0])
		}
	}
	stopped()
	try(Input{MoveZ: 1, Sprint: true})
	for range intentTicks {
		w.Step()
	}
	stopped()
	try(Input{MoveX: 1, Sprint: true})
	w.CancelSeatTraversal(1)
	w.Step()
	stopped()
	// Kill the runner mid-hold with a real current hitscan. No queued boost on death or next life.
	w.states[0].HP = 20
	try(Input{MoveX: 1, Sprint: true})
	d := sub(w.states[0].Pos, w.states[1].Pos)
	d.Y = 0
	d = mul(d, 1/math.Hypot(d.X, d.Z))
	importAct(t, w, 2, "fire", d, 0)
	if w.states[0].HP != 0 {
		t.Fatal("runner not killed", w.states[0])
	}
	stopped()
	seq := w.LastAcceptedSeq(1)
	if err := w.Submit(1, Input{Seq: seq + 1, MoveX: 1, Sprint: true}); err == nil {
		t.Fatal("accepted dead runner input")
	}
	for range importedRespawnTicks + 1 {
		w.Step()
	}
	if w.states[0].HP != 100 || w.states[0].Pos != w.imported.level.spawns[0] || w.LastAcceptedSeq(1) != seq {
		t.Fatal("incorrect new life", w.states[0])
	}
	stopped()
	try(Input{MoveX: 1})
	if math.Abs(w.states[0].Vel.X-6) > 1e-9 {
		t.Fatal("respawn inherited sprint", w.states[0])
	}
}
