package fpsarena

import "testing"

func importRingFixture(t *testing.T) (*ImportedLevel, ImportedNPCPads) {
	t.Helper()
	base := importWorld(t, importPads(), "mesh").imported.level
	var ring ImportedNPCPads
	for n := range ring {
		for j := range ring[n] {
			ring[n][j] = Vec3{X: 100 + float64(n%10)*20 + float64(j)*2, Z: 50 + float64(n/10)*5}
		}
	}
	return base, ring
}

func TestImportedPatrolPadValidationAndIsolation(t *testing.T) {
	base, ring := importRingFixture(t)
	p, e := base.WithNPCPads(ring)
	if e != nil {
		t.Fatal(e)
	}
	if base.npcPads != nil || base.spawns[100] == p.spawns[100] || base.scene != p.scene {
		t.Fatal("level overwritten or map rebuilt")
	}
	for i := 0; i < 100; i++ {
		if base.spawns[i] != p.spawns[i] {
			t.Fatal("player moved")
		}
	}
	for _, bad := range []Vec3{{Y: 0, Z: 5, X: .31}, {X: 35, Y: .02, Z: 76}, {X: 40.1, Z: 20}, {X: 60.1, Z: 20}, {X: 39.88, Y: 4, Z: 53}, {X: 25.5, Y: 3.75, Z: 54}, {X: 700, Y: 4, Z: 499}, base.spawns[0], ring[1][0]} {
		q := ring
		q[0][3] = bad
		if _, e := base.WithNPCPads(q); e == nil {
			t.Fatal("accepted bad alternative", bad)
		}
	}
	ring[0][1] = Vec3{}
	if (*p.npcPads)[0][1] == (Vec3{}) {
		t.Fatal("mutable caller alias")
	}
}

func TestImportedPatrolBirthDueFallbackDefer(t *testing.T) {
	base, ring := importRingFixture(t)
	l, e := base.WithNPCPads(ring)
	if e != nil {
		t.Fatal(e)
	}
	w, e := NewWorld(Scenario{Imported: l})
	if e != nil {
		t.Fatal(e)
	}
	target := ImportedPlayerSeats
	for n, p := range ring[0] {
		w.states[n].Pos = p
	} // all four occupied by actual live bodies
	w.states[target].HP = 0
	w.imported.respawnAt[target] = importedRespawnTicks
	for w.tick < importedRespawnTicks-1 {
		w.Step()
	}
	if w.states[target].HP != 0 {
		t.Fatal("premature")
	}
	w.Step()
	w.Step()
	if w.states[target].HP != 0 || w.imported.respawnAt[target] == 0 {
		t.Fatal("forced into an occupied pad or dropped due")
	}
	w.states[2].Pos = l.spawns[2]
	w.Step()
	if e := w.states[target]; e.Pos != ring[0][2] || e.HP != 100 {
		t.Fatal("did not take prevalidated free fallback", e)
	}
	// A second death rotates from the ACTUAL fallback, not from an assumed slot.
	w.states[3].Pos = l.spawns[3]
	w.states[target].HP = 0
	w.imported.respawnAt[target] = w.tick + importedRespawnTicks
	for range importedRespawnTicks {
		w.Step()
	}
	if w.states[target].HP != 100 || w.states[target].Pos != ring[0][3] {
		t.Fatal("did not rotate from previous birth")
	}
	// Fixed player seats in this mode may wait, but must not be relocated.
	w.states[0].HP = 0
	w.states[1].Pos = l.spawns[0]
	w.imported.respawnAt[0] = w.tick + 1
	w.Step()
	if w.states[0].HP != 0 {
		t.Fatal("player born through occupant")
	}
	w.states[1].Pos = l.spawns[1]
	w.Step()
	if w.states[0].HP != 100 || w.states[0].Pos != l.spawns[0] {
		t.Fatal("fixed player failed to return")
	}
	other, e := NewWorld(Scenario{Imported: l})
	if e != nil {
		t.Fatal(e)
	}
	if other.imported.padIndex[0] != 0 || other.states[target].Pos != ring[0][0] {
		t.Fatal("independent rooms shared respawn cursor")
	}
}

func TestImportedPatrolSightRespectsWallsAndCurrentGate(t *testing.T) {
	w := importWorld(t, importPads(), "mesh")
	a, b := Vec3{35, 1.3, 18}, Vec3{45, 1, 18}
	if w.ImportedCombatSight(a, b) {
		t.Fatal("saw through closed gate")
	}
	w.SetImportedGate(false)
	if !w.ImportedCombatSight(a, b) {
		t.Fatal("open gate still opaque")
	}
	if w.ImportedCombatSight(b, Vec3{65, 1, 18}) {
		t.Fatal("saw through wall")
	}
}
