package fpsarena

import (
	"math"
	"math/rand"
	"testing"
)

func makeWorld(t testing.TB, n int, layout, mode string) *World {
	t.Helper()
	w, e := NewWorld(Scenario{Players: n, Layout: layout, TraceMode: mode, Epoch: 77})
	if e != nil {
		t.Fatal(e)
	}
	return w
}
func submit(t testing.TB, w *World, id uint64, in Input) {
	t.Helper()
	if e := w.Submit(id, in); e != nil {
		t.Fatal(e)
	}
}
func eventIs(t testing.TB, s Snapshot, actor, target uint64, k string) {
	t.Helper()
	for _, e := range s.Events {
		if e.Tick == s.Tick && e.Actor == actor && e.Target == target && e.Kind == k {
			return
		}
	}
	t.Fatalf("missing event (%d,%d,%s) tick %d: %+v", actor, target, k, s.Tick, s.Events)
}

func TestWindowIsNotAFullWall(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		t.Run(mode, func(t *testing.T) {
			w := makeWorld(t, 1, "spread", mode)
			for _, tc := range []struct {
				name string
				x, y float64
				want bool
				id   uint64
			}{{"open-light", -1, 1.55, false, 0}, {"centre-mullion", -2, 1.55, true, 0}, {"glazed-light", -3, 1.55, true, propBase + 1}, {"sill", -1, .45, true, 0}, {"lintel", -1, 2.8, true, 0}, {"jamb", -3.97, 1.55, true, 0}, {"wall", 4, 1.55, true, 0}} {
				t.Run(tc.name, func(t *testing.T) {
					h := w.scene.trace(Vec3{tc.x, tc.y, -11}, Vec3{Z: 5}, w.states, 1, w.mesh)
					if h.ok != tc.want || h.id != tc.id {
						t.Fatalf("hit %+v", h)
					}
				})
			}
			w.entity(1).Pos = Vec3{X: -3, Z: -10}
			submit(t, w, 1, Input{Seq: 1, Action: "fire", Aim: Vec3{Z: 1}})
			s := w.Step()
			eventIs(t, s, 1, propBase+1, "shatter")
			if e := w.entity(propBase + 1); e.HP != 0 || e.Flags&1 == 0 {
				t.Fatal(e)
			}
			if h := w.scene.trace(Vec3{-3, 1.55, -11}, Vec3{Z: 5}, w.states, 1, w.mesh); h.ok {
				t.Fatal("glass did not open", h)
			}
		})
	}
}
func TestDoorHasActualOpenAndClosedQueries(t *testing.T) {
	for _, mode := range []string{"proxy", "mesh"} {
		t.Run(mode, func(t *testing.T) {
			w := makeWorld(t, 1, "spread", mode)
			w.entity(1).Pos = Vec3{X: 3, Z: 5.5}
			o := Vec3{3, eyeHeight, 5.5}
			d := Vec3{Z: 6}
			if h := w.scene.trace(o, d, w.states, 1, w.mesh); h.id != propBase {
				t.Fatal(h)
			}
			submit(t, w, 1, Input{Seq: 1, Action: "use", Aim: Vec3{Z: 1}})
			s := w.Step()
			eventIs(t, s, 1, propBase, "door")
			if h := w.scene.trace(o, d, w.states, 1, w.mesh); h.ok {
				t.Fatal("door aperture blocked", h)
			}
			if h := w.scene.trace(Vec3{3, eyeHeight, 7}, Vec3{X: -2}, w.states, 1, w.mesh); h.id != propBase {
				t.Fatal("open panel missing", h)
			}
			for i := 0; i < cooldownTicks-1; i++ {
				w.Step()
			}
			w.entity(1).Pos = Vec3{X: 3, Z: 7}
			submit(t, w, 1, Input{Seq: 2, Action: "use", Aim: Vec3{X: -1}})
			eventIs(t, w.Step(), 1, propBase, "door")
			if h := w.scene.trace(o, d, w.states, 1, w.mesh); h.id != propBase {
				t.Fatal("did not re-close", h)
			}
		})
	}
}
func TestUnsubscribedTargetIsBehindWallNotACandidateHint(t *testing.T) {
	for _, mode := range []string{"mesh", "proxy"} {
		w := makeWorld(t, 2, "spread", mode)
		w.entity(1).Pos = Vec3{X: 5}
		w.entity(2).Pos = Vec3{X: 5, Z: -120} // outside 100 m AOI, inside 160 m game ray
		o := Vec3{5, eyeHeight, 0}
		d := Vec3{Z: -160}
		if _, ok := func() (float64, bool) { b, _ := shape(*w.entity(2)); return b.entry(o, d, 1) }(); !ok {
			t.Fatal("test setup: target not on ray")
		}
		submit(t, w, 1, Input{Seq: 1, Aim: Vec3{Z: -1}, Action: "fire"})
		s := w.Step()
		eventIs(t, s, 1, 0, "blocked")
		if w.entity(2).HP != 100 || len(s.Hot) != 0 {
			t.Fatal("behind-wall target leaked or damaged", s.Hot)
		}
		for _, e := range s.Events {
			if e.Target == 2 {
				t.Fatal("blocked hit disclosed target")
			}
		}
		// Control: with eyes and target in the open, the very same out-of-AOI range can actually hit.
		w.entity(1).Pos = Vec3{X: 14}
		w.entity(2).Pos = Vec3{X: 14, Z: -120}
		for i := 0; i < cooldownTicks-1; i++ {
			w.Step()
		}
		submit(t, w, 1, Input{Seq: 2, Aim: Vec3{Z: -1}, Action: "fire"})
		eventIs(t, w.Step(), 1, 2, "hit")
	}
}
func TestBoltSweepsThroughTickButNotThroughCover(t *testing.T) {
	for _, tc := range []struct {
		name   string
		x      float64
		target uint64
		kind   string
	}{{"thin-wall", 4, 0, "blocked"}, {"thin-glass", -3, propBase + 1, "shatter"}, {"frame", -2, 0, "blocked"}, {"open-hole", -1, 2, "hit"}} {
		t.Run(tc.name, func(t *testing.T) {
			w := makeWorld(t, 2, "spread", "proxy")
			w.entity(1).Pos = Vec3{X: tc.x, Z: -9}
			w.entity(2).Pos = Vec3{X: tc.x, Z: -6}
			submit(t, w, 1, Input{Seq: 1, Aim: Vec3{Z: 1}, Action: "bolt"})
			s := w.Step()
			if tc.name == "open-hole" {
				if len(s.Events) != 0 || len(s.Hot) != 0 {
					t.Fatal("launch created unrelated business interest", s.Events, s.Hot)
				}
				if len(w.bolts) != 1 {
					t.Fatal("bolt vanished in empty light")
				}
				s = w.Step()
			}
			eventIs(t, s, 1, tc.target, tc.kind)
			if len(w.bolts) != 0 {
				t.Fatal("bolt not consumed")
			}
			if tc.target != 2 && w.entity(2).HP != 100 {
				t.Fatal("tunnel through cover")
			}
		})
	}
}
func TestHistoricQueriesUseOneTickForShooterDoorGlassAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		x, z, dz float64
		target   uint64
		kind     string
	}{{"door", 3, 5, 1, propBase, "contact"}, {"glass", -3, -11, 1, propBase + 1, "contact"}, {"player", 14, 0, 1, 2, "hit"}} {
		t.Run(tc.name, func(t *testing.T) {
			w := makeWorld(t, 2, "spread", "proxy")
			w.entity(1).Pos = Vec3{X: tc.x, Z: tc.z}
			w.entity(2).Pos = Vec3{X: tc.x, Z: tc.z + 7}
			w.Step() // authoritative historical tick 1
			// Move both away independently. They and the window/door must not mix frames.
			w.entity(1).Pos = Vec3{X: 45, Z: 5}
			w.entity(2).Pos = Vec3{X: 53, Z: 14}
			if !w.toggle(w.entity(propBase)) {
				t.Fatal("door setup")
			}
			w.entity(propBase + 1).HP = 0
			w.Step()
			submit(t, w, 1, Input{Seq: 1, Aim: Vec3{Z: tc.dz}, SeenTick: 1, Action: "fire"})
			s := w.Step()
			eventIs(t, s, 1, tc.target, tc.kind)
			if tc.target != 2 && w.entity(2).HP != 100 {
				t.Fatal("mixed historical geometry")
			}
		})
	}
}
func TestTerrainSurfaceMatchesWalkingHeight(t *testing.T) {
	s := sharedScene()
	heights := map[int]bool{}
	for i := 0; i < 200; i++ {
		x, z := -978.0+float64((i*43)%1922), -971.0+float64((i*97)%1910)
		y := s.ground(x, z)
		heights[int(y)] = true
		h := s.trace(Vec3{x, y + .12, z}, Vec3{Y: -.24}, nil, 0, true)
		if !h.ok || math.Abs(h.t-.5) > 1e-8 {
			t.Fatalf("floor %v h=%+v", Vec3{x, y, z}, h)
		}
	}
	if len(heights) < 5 {
		t.Fatal("flat placeholder terrain")
	}
}

type ray struct{ o, d Vec3 }

func parityRays() []ray {
	r := rand.New(rand.NewSource(19))
	rays := make([]ray, 4096)
	for i := range rays {
		c := sites[i%len(sites)]
		rays[i] = ray{add(c, Vec3{r.Float64()*44 - 22, r.Float64()*10 - 1, r.Float64()*44 - 22}), Vec3{r.Float64()*80 - 40, r.Float64()*16 - 8, r.Float64()*80 - 40}}
	}
	return rays
}
func TestMeshProxyParity(t *testing.T) {
	w := makeWorld(t, 80, "spread", "proxy")
	for i, r := range parityRays() {
		a := w.scene.trace(r.o, r.d, w.states, 0, true)
		b := w.scene.trace(r.o, r.d, w.states, 0, false)
		if a.ok != b.ok || a.id != b.id || math.Abs(a.t-b.t) > 1e-8 {
			t.Fatalf("ray %d %+v: mesh %+v / proxy %+v", i, r, a, b)
		}
	}
}
func BenchmarkIndexedTrace(b *testing.B) {
	w := makeWorld(b, 80, "spread", "proxy")
	r := parityRays()
	for _, mode := range []string{"mesh", "proxy"} {
		b.Run(mode, func(b *testing.B) {
			mesh := mode == "mesh"
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				v := r[i%len(r)]
				w.scene.trace(v.o, v.d, w.states, 0, mesh)
			}
		})
	}
}
