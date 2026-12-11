package fpsarena

import (
	"fmt"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

// A separate 24 x 16 m indoor range: clear lane, thin static partition,
// owner-operated shutter and a raised deck. No Crosscourt assets or coordinates.
const rangeShutter = "shutter-west"

func rangeBoxes() []navbake.Object {
	return []navbake.Object{
		unityBox("slab", Vec3{0, -1, 0}, Vec3{24, 0, 16}),
		unityBox("partition", Vec3{5.2, 0, 6}, Vec3{5.21, 3, 8}),
		unityBox(rangeShutter, Vec3{5.4, 0, 9}, Vec3{5.45, 3, 12}),
		unityBox("loft", Vec3{12, 2.5, 8}, Vec3{21, 3, 15}),
	}
}

func rangeSource(t *testing.T, objects []navbake.Object) *navbake.Source {
	t.Helper()
	return geometrySourceInBounds(t, objects, Vec3{-1, -2, -1}, Vec3{25, 5, 17})
}
func rangeLevel(t *testing.T, players, npcs []Vec3, gate string) *ImportedLevel {
	t.Helper()
	l, err := NewAuthorityLevel(rangeSource(t, rangeBoxes()), players, npcs, gate)
	if err != nil {
		t.Fatal(err)
	}
	return l
}
func rangeWorld(t *testing.T, l *ImportedLevel, mode string) *World {
	t.Helper()
	w, err := NewWorld(Scenario{Players: 99, Imported: l, TraceMode: mode}) // level, not Scenario.Players, owns the roster
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestAuthorityLevelRoster(t *testing.T) {
	src := rangeSource(t, rangeBoxes()[:1])
	for _, tc := range [][2]int{{1, 0}, {3, 2}, {16, 0}, {100, 0}, {1, 100}, {100, 100}, {0, 1}, {101, 0}, {1, 101}, {100, 101}} {
		p, n := tc[0], tc[1]
		t.Run(fmt.Sprintf("%d+%d", p, n), func(t *testing.T) {
			feet := make([]Vec3, p+n)
			for i := range feet {
				feet[i] = Vec3{X: float64(i%20 + 1), Z: float64(i/20 + 1)}
			}
			l, err := NewAuthorityLevel(src, feet[:p], feet[p:], "")
			if p == 0 || p > 100 || n > 100 {
				if err == nil {
					t.Fatal("invalid roster accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if pp, nn := l.Roster(); pp != p || nn != n {
				t.Fatal(pp, nn)
			}
			first, last := feet[0], feet[len(feet)-1]
			feet[0], feet[len(feet)-1] = Vec3{}, Vec3{}
			w := rangeWorld(t, l, "proxy")
			s := w.Step()
			if len(s.Entities) != p+n || s.Entities[0].Pos != first || s.Entities[p+n-1].Pos != last || w.SetImportedGate(false) || w.SetImportedGate(true) {
				t.Fatal("phantom seats, gate or mutable spawn alias")
			}
			for i, e := range s.Entities {
				if e.ID != uint64(i+1) || e.Kind != Player || w.NPCCanBolt(e.ID) != (i >= p) {
					t.Fatal(i, e)
				}
			}
			for _, id := range []uint64{0, uint64(p + n + 1), ImportedGateID, math.MaxUint64} {
				if _, ok := w.CombatSeat(id); ok || w.NPCCanBolt(id) || w.Submit(id, Input{Seq: 1}) == nil {
					t.Fatal("out of roster", id)
				}
			}
			if err := w.ApplyLabFixture(1, "spread", 0); err == nil {
				t.Fatal("legacy station relocation entered an imported room")
			}
		})
	}
}

func TestAuthorityLevelRejectsInvalidGeometryAndGate(t *testing.T) {
	boxes := rangeBoxes()
	src := rangeSource(t, boxes)
	p := []Vec3{{X: 2, Z: 3}}
	for _, tc := range []struct {
		src  *navbake.Source
		n    []Vec3
		gate string
	}{
		{nil, nil, ""}, {src, nil, "absent"}, {rangeSource(t, boxes[1:]), nil, ""},
		{src, p, ""}, {src, []Vec3{{X: 3, Y: .1, Z: 3}}, ""}, {src, []Vec3{{X: 5.42, Z: 10}}, rangeShutter},
		{src, []Vec3{{X: 5.42, Z: 10}}, ""}, {src, []Vec3{{X: math.NaN()}}, ""},
	} {
		if _, err := NewAuthorityLevel(tc.src, p, tc.n, tc.gate); err == nil {
			t.Fatal("invalid contract accepted", tc.gate, tc.n)
		}
	}
	boxes[1].Indices[0] = boxes[1].Indices[1] // degenerate face, both as static collider and as gate
	for _, gate := range []string{"", "partition"} {
		if _, err := NewAuthorityLevel(rangeSource(t, boxes), p, nil, gate); err == nil {
			t.Fatal("malformed geometry accepted", gate)
		}
	}
	if _, err := NewImportedLevel(geometrySource(t, importObjects()), importPads(), ""); err == nil {
		t.Fatal("legacy empty gate accepted")
	}
}

func TestAuthorityLevelLastSeatBlocksGateClose(t *testing.T) {
	l := rangeLevel(t, []Vec3{{2, 0, 3}}, []Vec3{{4.4, 0, 10}}, rangeShutter)
	w := rangeWorld(t, l, "proxy")
	if !w.SetImportedGate(false) {
		t.Fatal("open")
	}
	importDrive(t, w, 2, Input{MoveX: 1}, 10)
	if e, ok := w.CombatSeat(2); !ok || math.Abs(e.Pos.X-5.4) > 1e-8 || w.SetImportedGate(true) {
		t.Fatal("shutter closed on last NPC", e)
	}
	importDrive(t, w, 2, Input{MoveX: 1}, 10)
	if !w.SetImportedGate(true) {
		t.Fatal("clear shutter did not close")
	}
}

func TestAuthorityLevelStaticOnlySupport(t *testing.T) {
	boxes := []navbake.Object{unityBox("near", Vec3{0, -1, 0}, Vec3{8, 0, 8}), unityBox("far", Vec3{13, -1, 0}, Vec3{24, 0, 8})}
	l, err := NewAuthorityLevel(rangeSource(t, boxes), []Vec3{{7, 0, 3}}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if l.PatrolStand(Vec3{10, 0, 3}) {
		t.Fatal("invented support between slabs")
	}
	w := rangeWorld(t, l, "mesh")
	importDrive(t, w, 1, Input{MoveX: 1}, 25)
	if e := w.Snapshot().Entities[0]; e.Pos.X < 9 || e.Pos.Y >= 0 || e.Flags&PlayerAirborne == 0 {
		t.Fatal("legacy terrain in gap", e)
	}
}

func TestAuthorityLevelRotatedLifeAndCheckpoint(t *testing.T) {
	base := rangeLevel(t, []Vec3{{3, 0, 3}}, []Vec3{{9, 0, 3}}, "")
	var rings ImportedNPCPads
	rings[0] = [4]Vec3{{7, 0, 3}, {15, 3, 10}, {18, 3, 12}, {12, 0, 3}}
	l, err := base.WithNPCPads(rings)
	if err != nil {
		t.Fatal(err)
	}
	w := rangeWorld(t, l, "mesh")
	if other := rangeWorld(t, base, "mesh"); other.Snapshot().Entities[1].Pos.X != 9 {
		t.Fatal("derived level changed original birth")
	}
	pin(t, w, walkFixture(t, []walkQuad{walkRect(0, 0, 24, 0, 16, 0, 0), walkRect(1, 12, 21, 8, 15, 3, 3)}))
	for n := 0; n < 5; n++ {
		if n > 0 {
			for range cooldownTicks - 1 {
				w.Step()
			}
		}
		importAct(t, w, 1, "fire", Vec3{X: 1}, 0)
	}
	if dead := w.Snapshot().Entities[1]; dead.HP != 0 || w.NPCCanBolt(2) || w.Submit(2, Input{Seq: 1, Jump: true}) == nil {
		t.Fatal("NPC death", dead)
	}
	for range importedRespawnTicks - 1 {
		w.Step()
	}
	if w.Snapshot().Entities[1].HP != 0 {
		t.Fatal("early birth")
	}
	if e := w.Step().Entities[1]; e.HP != 100 || e.Pos != rings[0][1] || !w.NPCCanBolt(2) {
		t.Fatal("wrong actual birth", e)
	}
	// Corrupt only the owner's simulation state: a previous life or an XZ-only
	// check would return this NPC to the slab under its actual new checkpoint.
	w.states[1].Pos.Y = 0
	if e := w.Step().Entities[1]; e.Pos != rings[0][1] {
		t.Fatal("lost deck checkpoint", e)
	}
	if _, recovered := w.ImportedBoundaryStats(); recovered != 1 {
		t.Fatal(recovered)
	}
	if w.returnCrossesGate(rings[0][1], rings[0][2]) || !w.clearRetreat(rings[0][1], rings[0][2]) {
		t.Fatal("fictitious gate on retreat")
	}
}
