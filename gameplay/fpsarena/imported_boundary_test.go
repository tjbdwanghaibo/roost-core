package fpsarena

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

type walkQuad struct {
	ID       int             `json:"id"`
	Area     int             `json:"area"`
	Vertices []navasset.Vec3 `json:"vertices"`
}

func walkRect(id int, x0, x1, z0, z1, y0, y1 float64) walkQuad {
	return walkQuad{id, 0, []navasset.Vec3{{X: x0, Y: y0, Z: z0}, {X: x1, Y: y1, Z: z0}, {X: x1, Y: y1, Z: z1}, {X: x0, Y: y0, Z: z1}}}
}

func walkFixture(t *testing.T, polys []walkQuad, links ...navasset.Portal) *navasset.Mesh {
	t.Helper()
	data, err := json.Marshal(map[string]any{"format": "roost.navmesh", "version": 1, "units": "m", "up": "Y", "agentTypeId": 0, "unityVersion": "fixture", "agentRadius": .5, "agentHeight": 2, "areas": []map[string]int{{"id": 0, "cost": 1}}, "polygons": polys, "portals": append([]navasset.Portal{}, links...)})
	if err != nil {
		t.Fatal(err)
	}
	m, err := navasset.Load(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func flatPin(t *testing.T) *navasset.Mesh {
	return walkFixture(t, []walkQuad{walkRect(0, 0, 768, 0, 512, .125, .125)})
}
func pin(t *testing.T, w *World, m *navasset.Mesh) {
	t.Helper()
	if err := w.SetImportedWalkMesh(m); err != nil {
		t.Fatal(err)
	}
}
func boundaryWorld(t *testing.T, objs []navbake.Object, pads []Vec3) *World {
	t.Helper()
	l, err := NewImportedLevel(geometrySource(t, objs), pads, "gate")
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorld(Scenario{Imported: l, AllowSprint: true})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestBoundaryProgressiveEdgesAndSeams(t *testing.T) {
	for _, tc := range []struct {
		name             string
		solidGap, navGap float64
		jump, diagonal   bool
	}{
		{"physical_void", 3, 0, false, false}, {"physical_sliver", .015, 0, false, false}, {"mesh_sliver", 0, .015, false, false},
		{"jump_over_mesh_sliver", 0, .015, true, false}, {"jump_over_physical_sliver", .015, 0, true, true}, {"diagonal_slide", 0, .015, false, true}, {"touching_slabs", 0, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := importObjects()
			objs[0] = unityBox("floor", Vec3{0, -1, 0}, Vec3{100, 0, 512})
			objs = append(objs, unityBox("right", Vec3{100 + tc.solidGap, -1, 0}, Vec3{768, 0, 512}))
			pads := importPads()
			pads[0] = Vec3{98, 0, 35}
			m := flatPin(t)
			if tc.navGap > 0 {
				m = walkFixture(t, []walkQuad{walkRect(0, 0, 100, 0, 512, 0, 0), walkRect(1, 100+tc.navGap, 768, 0, 512, 0, 0)})
			}
			run := func(on bool) (Entity, float64, uint64, uint64) {
				w := boundaryWorld(t, objs, pads)
				if on {
					pin(t, w, m)
				}
				apex := 0.
				for i := 0; i < 90; i++ {
					if i%9 == 0 {
						in := Input{Seq: w.LastAcceptedSeq(1) + 1, MoveX: 1, Sprint: true, Jump: tc.jump && i == 9}
						if tc.diagonal {
							in.MoveZ = 1
						}
						if err := w.Submit(1, in); err != nil {
							t.Fatal(err)
						}
					}
					e := w.Step().Entities[0]
					apex = max(apex, e.Pos.Y)
					if on && (tc.navGap > 0 || tc.solidGap > 0) && e.Pos.X > 100 {
						t.Fatalf("published beyond edge at step %d: %+v", i, e)
					}
				}
				blocked, rec := w.ImportedBoundaryStats()
				return w.states[0], apex, blocked, rec
			}
			raw, _, _, _ := run(false)
			e, apex, blocked, rec := run(true)
			t.Logf("x opt-out %.3f vs pinned %.3f; apex %.3f; blocked/recovered %d/%d", raw.Pos.X, e.Pos.X, apex, blocked, rec)
			if raw.Pos.X < 107 || (tc.solidGap == 3 && raw.Pos.Y >= 0) {
				t.Fatal("unconstrained control did not cross", raw)
			}
			if rec != 0 || e.Pos.Y != 0 || e.Flags&PlayerAirborne != 0 {
				t.Fatal("boundary relied on fall/reset", e)
			}
			if tc.navGap > 0 || tc.solidGap > 0 {
				if e.Pos.X < 99.85 || e.Pos.X > 100 || blocked == 0 {
					t.Fatal("stopped too early or not at all", e)
				}
			} else if raw != e || blocked != 0 {
				t.Fatal("solid seam changed normal sprint", raw, e)
			}
			if tc.jump && apex < 1.68 || tc.diagonal && e.Pos.Z < 44 {
				t.Fatal("lost jump or sliding axis", e, apex)
			}
		})
	}
}

func boundaryStairs(t *testing.T) *navasset.Mesh {
	q := []walkQuad{walkRect(0, 0, 768, 0, 49, 0, 0), walkRect(1, 0, 768, 57, 512, 0, 0), walkRect(2, 4, 8, 50, 56, .125, .125), walkRect(3, 8, 24, 50, 56, .125, 4.125), walkRect(4, 24, 45, 50, 56, 4.125, 4.125), walkRect(5, 25, 45, 50, 56, .125, .125)}
	var links []navasset.Portal
	for _, edge := range []struct {
		a, b int
		x, y float64
	}{{2, 3, 8, .125}, {3, 4, 24, 4.125}} {
		l, r := navasset.Vec3{X: edge.x, Y: edge.y, Z: 50}, navasset.Vec3{X: edge.x, Y: edge.y, Z: 56}
		links = append(links, navasset.Portal{From: edge.a, To: edge.b, Left: l, Right: r}, navasset.Portal{From: edge.b, To: edge.a, Left: r, Right: l})
	}
	return walkFixture(t, q, links...)
}

func TestBoundaryStairsDeckAndUnderpass(t *testing.T) {
	pads := importPads()
	pads[0], pads[1], pads[2] = Vec3{7, 0, 53}, Vec3{26, 0, 53}, Vec3{30, 4, 53}
	w := boundaryWorld(t, importObjects(), pads)
	pin(t, w, boundaryStairs(t))
	importDrive(t, w, 1, Input{MoveX: 1}, 220)
	if p := w.states[0].Pos; p.X < 28.99 || p.Y != 4 {
		t.Fatal("ascent", p)
	}
	importDrive(t, w, 1, Input{MoveX: -1}, 220)
	if p := w.states[0].Pos; p.X > 7.01 || p.Y != 0 {
		t.Fatal("descent", p)
	}
	importDrive(t, w, 2, Input{MoveX: 1}, 120)
	if p := w.states[1].Pos; p.X < 37.99 || p.Y != 0 {
		t.Fatal("underpass", p)
	}
	importDrive(t, w, 3, Input{MoveX: 1, Sprint: true}, 100)
	if p := w.states[2].Pos; p.X < 39.85 || p.X > 40 || p.Y != 4 {
		t.Fatal("bad bake past deck ledge was accepted, or deck motion disabled", p)
	}
	if _, rec := w.ImportedBoundaryStats(); rec != 0 {
		t.Fatal("unexpected recoveries on ordinary stairs/deck:", rec)
	}
}

func TestBoundaryCorruptStateRecoveredBeforeSampling(t *testing.T) {
	pads := importPads()
	pads[0] = Vec3{28, 4, 53}
	w := boundaryWorld(t, importObjects(), pads)
	pin(t, w, boundaryStairs(t))
	importDrive(t, w, 1, Input{MoveX: 1}, 11)
	safe := w.states[0].Pos
	if safe.X <= 28 {
		t.Fatal(safe)
	}
	e := &w.states[0]
	e.HP = 60
	for _, corrupt := range []func(*Entity){func(e *Entity) { e.Pos = Vec3{-5.45, -41571.71, 64.26} }, func(e *Entity) { e.Pos.Y = 0 }, func(e *Entity) { e.Pos.X = math.NaN() }, func(e *Entity) { e.Vel.Z = math.Inf(1) }, func(e *Entity) { e.Flags |= PlayerAirborne; e.Vel.Y = -9000 }} {
		seq := w.LastAcceptedSeq(1) + 1
		if err := w.Submit(1, Input{Seq: seq, MoveX: 1, MoveZ: 1, Sprint: true, Jump: true}); err != nil {
			t.Fatal(err)
		}
		corrupt(e)
		got := w.Step()
		s := got.Entities[0]
		if s.Pos != safe || s.Vel != (Vec3{}) || s.Flags&PlayerAirborne != 0 || s.HP != 60 || w.LastAcceptedSeq(1) != seq || w.sampled[0] != s || w.history[got.Tick%uint64(len(w.history))].states[0] != s || len(got.Events) != 0 {
			t.Fatal("invalid snapshot or semantic reset", s)
		}
		if w.Step().Entities[0] != s {
			t.Fatal("replayed stale movement after recovery")
		}
	}
	if _, r := w.ImportedBoundaryStats(); r != 5 {
		t.Fatal(r)
	}
}

func TestBoundaryPinAndPhysicalGateIndependent(t *testing.T) {
	pads := importPads()
	pads[0] = Vec3{38, 0, 18}
	w := boundaryWorld(t, importObjects(), pads)
	open := flatPin(t)
	pin(t, w, open)
	if n := testing.AllocsPerRun(100, func() {
		if err := w.SetImportedWalkMesh(open); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Fatal("repin allocated", n)
	}
	closed := walkFixture(t, []walkQuad{walkRect(0, 0, 39.5, 0, 512, 0, 0), walkRect(1, 40.75, 768, 0, 512, 0, 0)})
	importDrive(t, w, 1, Input{MoveX: 1}, 40)
	if p := w.states[0].Pos; p.X < 39.55 || p.X > 39.68 {
		t.Fatal("open bake bypassed closed collider", p)
	}
	w.SetImportedGate(false)
	pin(t, w, closed)
	importDrive(t, w, 1, Input{MoveX: 1}, 40)
	if p := w.states[0].Pos; p.X < 39.39 || p.X > 39.50+queryEpsilon {
		t.Fatal("open collider bypassed closed bake", p)
	}
	if w.SetImportedWalkMesh(nil) == nil || w.SetImportedWalkMesh(&navasset.Mesh{}) == nil || w.imported.boundary.mesh != closed {
		t.Fatal("bad revision replaced working constraint")
	}
	pin(t, w, open)
	importDrive(t, w, 1, Input{MoveX: 1}, 7)
	if p := w.states[0].Pos; p.X < 39.9 || p.X > 40.3 {
		t.Fatal("pinned open gate would not admit", p)
	}
	w.states[0].Pos.Y = math.Inf(-1)
	if !w.SetImportedGate(true) {
		t.Fatal("gate close")
	}
	s := w.Step().Entities[0]
	if s.Pos != pads[0] || w.importedBlocked(s) {
		t.Fatal("recovered into closed checkpoint", s)
	}
	legacy, _ := NewWorld(Scenario{Players: 1})
	if legacy.SetImportedWalkMesh(open) == nil {
		t.Fatal("opted in a legacy world")
	}
}

func TestBoundaryReclosedMeshRetreatsOnSameSide(t *testing.T) {
	pads := importPads()
	pads[0] = Vec3{38, 0, 18} // west of gate [40,40.25]
	w := boundaryWorld(t, importObjects(), pads)
	pin(t, w, flatPin(t))
	w.SetImportedGate(false)
	importDrive(t, w, 1, Input{MoveX: 1, Sprint: true}, 38)
	if !w.SetImportedGate(true) {
		t.Fatal("did not cross to east of gate")
	}
	importDrive(t, w, 1, Input{MoveX: -1, Sprint: true}, 38)
	east := w.states[0].Pos
	if east.X < 40.57 || east.X > 40.73 {
		t.Fatal(east)
	}
	// Deliberately make the safe west edge CLOSER than the safe east edge.
	// No nearest-point search may drag the player back through the closed leaf.
	stranded := walkFixture(t, []walkQuad{walkRect(0, 0, 39.90, 0, 512, 0, 0), walkRect(1, 44, 768, 0, 512, 0, 0)})
	if err := w.SetImportedWalkMesh(stranded); err == nil || w.Step().Entities[0].Pos != east {
		t.Fatal("dirty revision with valid births but no same-side return stranded a live actor")
	}
	closed := walkFixture(t, []walkQuad{walkRect(0, 0, 39.90, 0, 512, 0, 0), walkRect(1, 41.80, 768, 0, 512, 0, 0)})
	pin(t, w, closed)
	e := w.Step().Entities[0]
	if e.Pos.X < 41.80 || e.Pos.X > 42 || e.Pos.Y != 0 || e.Vel != (Vec3{}) || e.HP != 100 {
		t.Fatal("crossed the shut gate or failed to use a near same-layer return", east, e)
	}
	importDrive(t, w, 1, Input{MoveX: -1}, 20)
	if w.states[0].Pos.X < 41.80 || w.states[0].Pos.X > e.Pos.X {
		t.Fatal(w.states[0])
	}
	t.Logf("closed east-side physical stop X=%.3f; eroded mesh return X=%.3f (spawn X=%.2f)", east.X, e.Pos.X, pads[0].X)
}

func TestBoundaryDeathAndRotatedBirth(t *testing.T) {
	base, ring := importRingFixture(t)
	l, err := base.WithNPCPads(ring)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorld(Scenario{Imported: l})
	if err != nil {
		t.Fatal(err)
	}
	pin(t, w, flatPin(t))
	i := ImportedPlayerSeats
	id := uint64(i + 1)
	importDrive(t, w, id, Input{MoveX: 1}, 15)
	old := w.states[i].Pos
	w.states[i].HP = 20
	w.impact(1, 1, hit{id: id, ok: true})
	seq := w.LastAcceptedSeq(id)
	for range importedRespawnTicks - 1 {
		s := w.Step().Entities[i]
		if s.HP != 0 || s.Pos != old {
			t.Fatal("premature reset/birth", s)
		}
	}
	born := w.Step().Entities[i]
	if born.Pos != ring[0][1] || born.HP != 100 || w.LastAcceptedSeq(id) != seq {
		t.Fatal("normal local birth changed", born)
	}
	w.states[i].Pos = Vec3{-5.45, -41571.71, 64.26}
	s := w.Step().Entities[i]
	if s != born {
		t.Fatal("old life's checkpoint survived", old, born, s)
	}
	if _, n := w.ImportedBoundaryStats(); n != 1 {
		t.Fatal(n)
	}
}
