package fpsarena

import (
	"math"
	"reflect"
	"testing"
)

func TestExecutedSegmentsMatchAuthority(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		for _, tc := range []struct {
			name, action string
			start, aim   Vec3
			length       float64
			blocked      bool
		}{
			{"miss", "fire", Vec3{X: 25}, Vec3{Y: 1}, 24, false},
			{"launch", "bolt", Vec3{X: 25}, Vec3{Y: 1}, 2, false},
			{"fire-wall", "fire", Vec3{X: 5, Z: -7}, Vec3{Z: -1}, 0.88, true},
			{"bolt-wall", "bolt", Vec3{X: 5, Z: -7}, Vec3{Z: -1}, 0.88, true},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				w, control := makeWorld(t, 1, "spread", mode), makeWorld(t, 1, "spread", mode)
				in := Input{Seq: 37, Action: tc.action, Aim: tc.aim}
				for _, world := range []*World{w, control} {
					world.entity(1).Pos = tc.start
					submit(t, world, 1, in)
					submit(t, world, 1, in)
				}
				s, shots := w.StepWithShots()
				if !reflect.DeepEqual(s, control.Step()) || len(shots) != 1 {
					t.Fatalf("settlement changed or not exactly once: %+v", shots)
				}
				v := shots[0].Presentation(MaxFireSegment, func(uint64) bool { return true })
				kind := ShotFire
				if tc.action == "bolt" {
					kind = ShotBolt
				}
				if v.Tick != 1 || v.Seq != 37 || v.Actor != 1 || v.Kind != kind || v.Start != add(tc.start, Vec3{Y: eyeHeight}) || math.Abs(math.Sqrt(dot(sub(v.End, v.Start), sub(v.End, v.Start)))-tc.length) > 1e-8 {
					t.Fatal(v)
				}
				if tc.blocked {
					eventIs(t, s, 1, 0, "blocked")
				} else if len(s.Events) != 0 || len(s.Hot) != 0 {
					t.Fatal("miss or launch created private contact", s.Events, s.Hot)
				}
				if tc.action == "bolt" && (len(w.bolts) == 0) != tc.blocked {
					t.Fatal("first actual sweep did not agree with segment", w.bolts)
				}
				if w.Submit(1, Input{Seq: 38, Action: tc.action, Aim: tc.aim}) != errRate {
					t.Fatal("cooldown not enforced")
				}
				for i := 0; i < 4; i++ {
					s, shots = w.StepWithShots()
					if len(shots) != 0 || !reflect.DeepEqual(s, control.Step()) {
						t.Fatal("rejected/continuing shot replayed", shots)
					}
				}
			})
		}
	}
}

func TestShotRewindAndHiddenContact(t *testing.T) {
	w := makeWorld(t, 2, "spread", "proxy")
	w.entity(1).Pos = Vec3{X: 20}
	w.entity(2).Pos = Vec3{X: 40}
	w.Step()
	w.entity(1).Pos.X = 80
	w.entity(2).Pos.X = 160
	submit(t, w, 1, Input{Seq: 1, Action: "fire", Aim: Vec3{X: 1}, SeenTick: 1})
	s, shots := w.StepWithShots()
	eventIs(t, s, 1, 2, "hit")
	if len(shots) != 1 {
		t.Fatal(shots)
	}
	v := shots[0].Presentation(24, func(id uint64) bool { return id == 2 })
	if v.Tick != 2 || v.Start.X != 20 || math.Abs(v.End.X-39.68) > 1e-9 {
		t.Fatal(v)
	}
	if hidden := shots[0].Presentation(24, func(uint64) bool { return false }); hidden.End != hidden.Start {
		t.Fatal("hidden target endpoint", hidden)
	}
}

func TestSuppressedActionsAndTwoLiveBoltsNeverProduceLaunch(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	w.entity(1).Pos = Vec3{X: 25}
	for seq := uint32(1); seq <= 2; seq++ {
		submit(t, w, 1, Input{Seq: seq, Action: "bolt", Aim: Vec3{Y: 1}})
		_, shots := w.StepWithShots()
		if len(shots) != 1 {
			t.Fatal(shots)
		}
		for i := 1; i < cooldownTicks; i++ {
			w.Step()
		}
	}
	if w.Submit(1, Input{Seq: 3, Action: "bolt", Aim: Vec3{Y: 1}}) != errRate {
		t.Fatal("accepted third bolt")
	}
	_, shots := w.StepWithShots()
	if len(shots) != 0 || len(w.bolts) != 2 {
		t.Fatal(shots, w.bolts)
	}
	submit(t, w, 1, Input{Seq: 3, Action: "fire", Aim: Vec3{Y: 1}})
	w.entity(1).HP = 0
	_, shots = w.StepWithShots()
	if len(shots) != 0 {
		t.Fatal("accepted but not executed", shots)
	}
}
