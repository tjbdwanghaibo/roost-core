package fpsrep

import (
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"testing"
)

func TestShotNeedsSpatialShooterNotCombatOrGlobalReplication(t *testing.T) {
	w, err := fpsarena.NewWorld(fpsarena.Scenario{Players: 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Submit(1, fpsarena.Input{Seq: 1, Action: "fire", Aim: fpsarena.Vec3{X: 1}}); err != nil {
		t.Fatal(err)
	}
	s, shots := w.StepWithShots()
	if len(shots) != 1 {
		t.Fatal(shots)
	}
	// Actor 1 is at X=-2; originally hit 2 (+X, 1.68 metres to its body).
	for _, mode := range []Mode{GlobalFull, AOIFull, AOIDelta, TieredDelta} {
		t.Run(string(mode), func(t *testing.T) {
			var enc Encoder
			step := func(distance, previousDistance, targetDistance float64, want bool, muzzleOnly bool) {
				t.Helper()
				s.Tick += 2
				base := s.Entities[0].Pos
				s.Entities[1].Pos = fpsarena.Vec3{X: base.X + targetDistance}
				s.Entities[2].Pos = fpsarena.Vec3{X: base.X - distance}
				s.Hot = []fpsarena.Pair{{A: 3, B: 1}, {A: 3, B: 2}}
				idx, err := Build(s)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := enc.Encode(idx, 3, mode); err != nil {
					t.Fatal(err)
				}
				v, ok := enc.ProjectShot(idx, shots[0], fpsarena.Vec3{X: base.X - previousDistance})
				if ok != want {
					t.Fatalf("distance=%.0f previous=%.0f delivered=%t", distance, previousDistance, ok)
				}
				if ok && (v.End == v.Start) != muzzleOnly {
					t.Fatalf("distance=%.0f hidden endpoint or missing visible segment: %+v", distance, v)
				}
			}
			step(150, 150, 2, false, false) // pure combat grant
			step(105, 105, 2, false, false) // pure combat in hysteresis band still isn't spatial
			step(10, 10, 2, true, false)
			step(10, 10, 300, true, true)               // target no longer spatial; combat subscription must not reveal contact point
			step(10, 500, 2, false, false)              // viewer just teleported into range after odd step
			step(105, 105, 2, mode != GlobalFull, true) // retained spatial membership, but give no endpoint beyond observable range
			step(115, 115, 2, false, false)
		})
	}
}
