package battleasset_test

import (
	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"strings"
	"testing"
)

func TestSweepUsesBothMovingBodiesAndWindow(t *testing.T) {
	clip, err := battleasset.Load(strings.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	s := clip.NewStrike()
	sphere := func(x, y float64) battleasset.SphereMotion {
		return battleasset.SphereMotion{From: [3]float64{x, 0, 0}, To: [3]float64{y, 0, 0}, Radius: .02}
	}
	a := []battleasset.SphereMotion{sphere(-1, 1), sphere(-1, 1)}
	v := []battleasset.Target{{ID: 5, Motion: sphere(.99, .99)}, {ID: 2, Motion: sphere(1, -1)}, {ID: 1, Motion: sphere(1, -1)}, {ID: 4, Motion: sphere(-.95, -.95)}}
	hits, err := s.Step(0, .25, a, v)
	if err != nil || len(hits) != 2 || hits[0].ID != 1 || hits[1].ID != 2 || !(hits[0].Time > .12 && hits[0].Time < .125) {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
	hits, err = s.Step(0, .25, a, v)
	if err != nil || len(hits) > 0 {
		t.Fatalf("repeat %v %v", hits, err)
	}
}
