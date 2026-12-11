package fpsarena

import (
	"math"
	"testing"
)

// Drive the public owner contract end to end. No scene.trace, hand-picked
// targets, injected HP changes or direct history/bolt reads in these tests.
func TestAuthorityTraceRange(t *testing.T) {
	for _, mode := range []string{"proxy", "mesh"} {
		for _, action := range []string{"fire", "bolt"} {
			for _, tc := range []struct {
				name       string
				z          float64
				gate       string
				open, miss bool
				event      string
				target     uint64
				end        float64
			}{
				{"front_body", 3, rangeShutter, false, false, "hit", 2, 6.68},
				{"thin_partition", 7, rangeShutter, false, false, "blocked", 0, 5.2},
				{"closed_shutter", 10, rangeShutter, false, false, "contact", ImportedGateID, 5.4},
				{"open_shutter", 10, rangeShutter, true, false, "hit", 2, 6.68},
				{"static_shutter", 10, "", false, false, "blocked", 0, 5.4},
				{"clear_miss", 3, "", false, true, "", 0, 3 - MaxFireSegment},
			} {
				t.Run(mode+"/"+action+"/"+tc.name, func(t *testing.T) {
					l := rangeLevel(t, []Vec3{{3, 0, tc.z}}, []Vec3{{7, 0, tc.z}, {9, 0, tc.z}}, tc.gate)
					w := rangeWorld(t, l, mode)
					if tc.open && !w.SetImportedGate(false) {
						t.Fatal("failed to open")
					}
					o := Vec3{3, ShotOriginHeight, tc.z}
					targetEye := Vec3{7, ShotOriginHeight, tc.z}
					if got := w.ImportedCombatSight(o, targetEye); got != (tc.event == "hit" || tc.miss) {
						t.Fatal("owner static/gate sight", got)
					}
					aim := Vec3{X: 1}
					if tc.miss {
						aim.X = -1
					}
					if err := w.Submit(1, Input{Seq: 1, Aim: aim, Action: action}); err != nil {
						t.Fatal(err)
					}
					s, shots := w.StepWithShots()
					if len(shots) != 1 {
						t.Fatal("missing executed shot")
					}
					v := shots[0].Presentation(MaxFireSegment, func(uint64) bool { return true })
					wantKind, wantEnd := ShotFire, tc.end
					if tc.event == "contact" || tc.event == "blocked" {
						// navsource stores Unity collider coordinates at float32 precision.
						wantEnd = float64(float32(tc.end))
					}
					if action == "bolt" {
						wantKind, wantEnd = ShotBolt, o.X+aim.X*MaxBoltSegment
					}
					if v.Actor != 1 || v.Tick != s.Tick || v.Seq != 1 || v.Start != o || v.Kind != wantKind || v.End.Y != o.Y || v.End.Z != o.Z || math.Abs(v.End.X-wantEnd) > 1e-8 {
						t.Fatal("presentation did not use actual sweep", v)
					}
					events := append([]Event(nil), s.Events...)
					if action == "bolt" {
						if len(events) != 0 || s.Entities[len(s.Entities)-1].Kind != Bolt {
							t.Fatal("launch is not a hit", s)
						}
						for range boltLifetime {
							s = w.Step()
							events = append(events, s.Events...)
						}
						if s.Entities[len(s.Entities)-1].Kind == Bolt {
							t.Fatal("bolt did not stop or expire")
						}
					}
					if tc.miss {
						if len(events) != 0 || len(s.Hot) != 0 {
							t.Fatal("miss authorized contact", events, s.Hot)
						}
					} else if len(events) != 1 || events[0].Actor != 1 || events[0].Seq != 1 || events[0].Target != tc.target || events[0].Kind != tc.event {
						t.Fatal(events)
					}
					wantHP := int16(100)
					if tc.event == "hit" {
						wantHP = 80
					}
					if s.Entities[0].HP != 100 || s.Entities[1].HP != wantHP || s.Entities[2].HP != 100 {
						t.Fatal("wrong damage or penetration", s.Entities)
					}
				})
			}
		}
	}
}

func TestAuthorityTraceHistoryWindow(t *testing.T) {
	for _, mode := range []string{"proxy", "mesh"} {
		t.Run(mode, func(t *testing.T) {
			w := rangeWorld(t, rangeLevel(t, []Vec3{{3, 0, 10}}, []Vec3{{7, 0, 10}}, rangeShutter), mode)
			w.Step()
			if !w.SetImportedGate(false) {
				t.Fatal("open")
			}
			seen := w.Step().Tick
			if !w.SetImportedGate(true) {
				t.Fatal("close")
			}
			if err := w.Submit(1, Input{Seq: 1, MoveZ: 1}); err != nil {
				t.Fatal(err)
			}
			if err := w.Submit(2, Input{Seq: 1, MoveZ: -1}); err != nil {
				t.Fatal(err)
			}
			const window = 12 // execution tick minus observed tick, at 60 Hz
			for range window - 1 {
				w.Step()
			}
			for _, bad := range []uint64{seen - 1, w.Snapshot().Tick + 1} {
				if err := w.Submit(1, Input{Seq: 2, Action: "fire", Aim: Vec3{X: 1}, SeenTick: bad}); err != errTime || w.LastAcceptedSeq(1) != 1 {
					t.Fatal("bad tick accepted or consumed sequence", bad, err)
				}
			}
			if err := w.Submit(1, Input{Seq: 2, Action: "fire", Aim: Vec3{X: 1}, SeenTick: seen}); err != nil {
				t.Fatal("oldest legal tick", err)
			}
			s, shots := w.StepWithShots()
			if s.Tick-seen != window || len(s.Events) != 1 || s.Events[0].Target != 2 || s.Entities[1].HP != 80 || len(shots) != 1 || shots[0].Origin() != (Vec3{3, ShotOriginHeight, 10}) || s.Entities[0].Pos.Z < 11 || s.Entities[1].Pos.Z > 9 {
				t.Fatal("did not rewind shooter, target and gate together", s, shots)
			}
			for range cooldownTicks - 1 {
				w.Step()
			}
			s = importAct(t, w, 1, "fire", Vec3{X: 1}, 0)
			if len(s.Events) != 1 || s.Events[0].Target != ImportedGateID || s.Entities[1].HP != 80 {
				t.Fatal("current frame reused old gate", s)
			}
		})
	}
}

func TestAuthorityTraceBoltUsesLiveGate(t *testing.T) {
	for _, mode := range []string{"proxy", "mesh"} {
		t.Run(mode, func(t *testing.T) {
			w := rangeWorld(t, rangeLevel(t, []Vec3{{3, 0, 10}}, []Vec3{{7, 0, 10}}, rangeShutter), mode)
			closed := w.Step().Tick
			// Player use within reach cannot change the shutter.
			if s := importAct(t, w, 1, "use", Vec3{X: 1}, 0); len(s.Events) != 0 || s.Entities[2].Flags != 0 {
				t.Fatal(s)
			}
			for range cooldownTicks - 1 {
				w.Step()
			}
			importAct(t, w, 1, "bolt", Vec3{X: 1}, closed)
			if !w.SetImportedGate(false) {
				t.Fatal("open")
			}
			s := w.Step()
			if len(s.Events) != 1 || s.Events[0].Target != 2 || s.Entities[1].HP != 80 {
				t.Fatal("bolt rewound or ignored newly opened gate", s)
			}
			for range cooldownTicks - 2 {
				w.Step()
			}
			open := w.Snapshot().Tick
			importAct(t, w, 1, "bolt", Vec3{X: 1}, open)
			if !w.SetImportedGate(true) {
				t.Fatal("close")
			}
			s = w.Step()
			if len(s.Events) != 1 || s.Events[0].Target != ImportedGateID || s.Entities[1].HP != 80 {
				t.Fatal("in-flight bolt ignored new obstruction", s)
			}
		})
	}
}
