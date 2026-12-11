package fpsarena

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

// Unity exporter corner convention; arbitrary object/triangle ordering is legal.
func unityBox(id string, lo, hi Vec3) navbake.Object {
	o := navbake.Object{ID: id, Indices: []int{0, 2, 3, 0, 3, 1, 4, 5, 7, 4, 7, 6, 0, 4, 6, 0, 6, 2, 1, 3, 7, 1, 7, 5, 0, 1, 5, 0, 5, 4, 2, 6, 7, 2, 7, 3}}
	for i := 0; i < 8; i++ {
		p := lo
		if i&1 != 0 {
			p.X = hi.X
		}
		if i&2 != 0 {
			p.Y = hi.Y
		}
		if i&4 != 0 {
			p.Z = hi.Z
		}
		o.Vertices = append(o.Vertices, navbake.Vec3(p))
	}
	return o
}

func importObjects() []navbake.Object {
	o := []navbake.Object{
		unityBox("floor", Vec3{0, -1, 0}, Vec3{768, 0, 512}),
		unityBox("gate", Vec3{40, 0, 15}, Vec3{40.25, 5, 30}),
		unityBox("wall", Vec3{60, 0, 15}, Vec3{60.25, 5, 30}),
		unityBox("deck", Vec3{25, 3.5, 50}, Vec3{40, 4, 56}),
	}
	for i := 0; i < 16; i++ {
		o = append(o, unityBox(fmt.Sprintf("step%d", i), Vec3{float64(9 + i), 0, 50}, Vec3{float64(10 + i), .25 * float64(i+1), 56}))
	}
	return o
}
func geometrySource(t *testing.T, objects []navbake.Object) *navbake.Source {
	t.Helper()
	return geometrySourceInBounds(t, objects, Vec3{-1, -2, -1}, Vec3{769, 10, 513})
}
func geometrySourceInBounds(t *testing.T, objects []navbake.Object, lo, hi Vec3) *navbake.Source {
	t.Helper()
	data, err := json.Marshal(map[string]any{"format": "roost.navsource", "version": 1, "boundsMin": lo, "boundsMax": hi, "cellSize": 1, "cellHeight": .1, "tileSize": 64, "agentHeight": 1.8, "agentRadius": .32, "agentClimb": .25, "agentSlope": 45, "objects": objects})
	if err != nil {
		t.Fatal(err)
	}
	s, err := navbake.Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func importPads() []Vec3 {
	p := make([]Vec3, ImportedSeats)
	for i := range p {
		p[i] = Vec3{X: 200 + float64(i%20)*2, Z: 200 + float64(i/20)*2}
	}
	p[0], p[100], p[199] = Vec3{35, 0, 18}, Vec3{45, 0, 18}, Vec3{65, 0, 18}
	return p
}
func importWorld(t *testing.T, pads []Vec3, mesh string) *World {
	t.Helper()
	l, err := NewImportedLevel(geometrySource(t, importObjects()), pads, "gate")
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorld(Scenario{Imported: l, TraceMode: mesh})
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func importDrive(t *testing.T, w *World, id uint64, in Input, ticks int) {
	t.Helper()
	for i := 0; i < ticks; i++ {
		if i%10 == 0 {
			in.Seq = w.LastAcceptedSeq(id) + 1
			if err := w.Submit(id, in); err != nil {
				t.Fatal(err)
			}
		}
		w.Step()
	}
}
func importAct(t *testing.T, w *World, id uint64, action string, direction Vec3, seen uint64) Snapshot {
	t.Helper()
	if err := w.Submit(id, Input{Action: action, Aim: direction, Seq: w.LastAcceptedSeq(id) + 1, SeenTick: seen}); err != nil {
		t.Fatal(err)
	}
	return w.Step()
}

func TestImportedGeometryValidation(t *testing.T) {
	pads := importPads()
	src := geometrySource(t, importObjects())
	for _, p := range []Vec3{{.31, 0, 70}, {15, .01, 10}, {40, 0, 22}, {60.2, 0, 20}, {20, 0, 53}, {26, 3.75, 53}, {35, 0, 18}, {math.NaN(), 0, 1}} {
		q := append([]Vec3(nil), pads...)
		q[8] = p
		if _, err := NewImportedLevel(src, q, "gate"); err == nil {
			t.Errorf("accepted bad pad %v", p)
		}
	}
	if _, err := NewImportedLevel(src, pads[:199], "gate"); err == nil {
		t.Fatal("short roster accepted")
	}
	if _, err := NewImportedLevel(src, pads, "not-the-gate"); err == nil {
		t.Fatal("missing gate accepted")
	}
	for _, bad := range []func(*navbake.Object){
		func(o *navbake.Object) { o.Vertices[0].X += .125 },
		func(o *navbake.Object) { o.Vertices[0] = o.Vertices[1] },
		func(o *navbake.Object) { o.Indices = o.Indices[:33] },
		func(o *navbake.Object) { copy(o.Indices[:3], o.Indices[3:6]) },
		func(o *navbake.Object) { o.Indices[0], o.Indices[1] = o.Indices[1], o.Indices[0] },
		func(o *navbake.Object) { copy(o.Indices[3:6], []int{0, 2, 1}) }, // shares edge, half uncovered
		func(o *navbake.Object) { o.Indices[0] = 4 },                     // internal triangle
	} {
		os := importObjects()
		bad(&os[2])
		if _, err := NewImportedLevel(geometrySource(t, os), pads, "gate"); err == nil {
			t.Fatal("malformed source became a solid AABB")
		}
	}
}

func TestImportedRosterAndOptIn(t *testing.T) {
	pads := importPads()
	w := importWorld(t, pads, "proxy")
	s := w.Snapshot()
	if len(s.Entities) != ImportedSeats+1 || len(w.scene.items) != len(importObjects())-1 {
		t.Fatal("legacy scene/props or missing seats")
	}
	for i, p := range pads {
		e, ok := w.CombatSeat(uint64(i + 1))
		if !ok || e != s.Entities[i] || e.ID != uint64(i+1) || e.Kind != Player || e.Pos != p || e.HP != 100 {
			t.Fatal(i, e)
		}
	}
	if _, ok := w.CombatSeat(ImportedGateID); ok {
		t.Fatal("prop reported as seat")
	}
	if _, ok := w.NPCEntity(1); ok {
		t.Fatal("old observer mode was enabled")
	}
	if w.NPCCanBolt(100) || !w.NPCCanBolt(101) || !w.NPCCanBolt(200) {
		t.Fatal("wrong NPC range")
	}
	for _, c := range []Scenario{{Players: 129}, {Players: 200}, {Imported: &ImportedLevel{}}, {Imported: w.imported.level, NPCBattle: true}, {Imported: w.imported.level, TraversalCourse: true}} {
		if _, err := NewWorld(c); err == nil {
			t.Fatal("accepted invalid scenario")
		}
	}
	if err := w.Submit(200, Input{Seq: 1, Navigate: true, GoalX: 1, GoalZ: 1}); err == nil {
		t.Fatal("accepted incompatible legacy single-layer planner")
	}
	w.CancelSeatTraversal(200)
	importDrive(t, w, 200, Input{MoveZ: 1}, 15)
	if p := w.states[199].Pos; p.Z < 19.49 || p.Y != 0 {
		t.Fatal("normal owner input failed on high seat", p)
	}
	legacy, err := NewWorld(Scenario{Players: maxPlayers})
	if err != nil || legacy.SetImportedGate(false) {
		t.Fatal("legacy cap or gate contract changed", err)
	}
}

func TestImportedMovementLayersAndBoundary(t *testing.T) {
	pads := importPads()
	pads[0] = Vec3{8, 0, 53}
	pads[1] = Vec3{30, 0, 47}
	pads[2] = Vec3{30, 4, 53}
	pads[3] = Vec3{767.5, 0, 300}
	w := importWorld(t, pads, "mesh")
	importDrive(t, w, 1, Input{MoveX: 1}, 200)
	if p := w.states[0].Pos; p.X < 27.99 || p.Y != 4 || w.states[0].Flags&PlayerAirborne != 0 {
		t.Fatal("did not ascend the sixteen exported treads", p)
	}
	importDrive(t, w, 1, Input{MoveX: -1}, 200)
	if p := w.states[0].Pos; p.X > 8.01 || p.Y != 0 {
		t.Fatal("did not descend stairs", p)
	}
	importDrive(t, w, 2, Input{MoveZ: 1}, 60)
	if p := w.states[1].Pos; p.Z < 52.99 || p.Y != 0 || w.states[2].Pos.Y != 4 {
		t.Fatal("stacked actors changed floors", p, w.states[2])
	}
	importDrive(t, w, 4, Input{MoveX: 1}, 20)
	if math.Abs(w.states[3].Pos.X-(768-.32)) > 1e-9 || w.states[3].Pos.Y != 0 {
		t.Fatal("body left floor bounds", w.states[3])
	}
	for _, query := range []struct {
		o, d Vec3
		want float64
	}{{Vec3{31, 1, 54}, Vec3{Y: 5}, .5}, {Vec3{31, 2, 54}, Vec3{Y: -4}, .5}} {
		h := w.scene.trace(query.o, query.d, w.states, 0, true)
		if !h.ok || h.id != 0 || math.Abs(h.t-query.want) > 1e-8 {
			t.Fatal("wrong exported floor/deck entry", h)
		}
	}
}

func TestImportedStepUsesRealHeadroomAndSupport(t *testing.T) {
	objects := importObjects()
	objects = append(objects,
		unityBox("low-step", Vec3{80, 0, 80}, Vec3{85, .125, 90}),
		unityBox("overhang", Vec3{80, 1.95, 80}, Vec3{85, 2.5, 90}),
		unityBox("too-high", Vec3{85, 0, 80}, Vec3{90, .5, 90}),
	)
	// A deliberate missing strip between two floor slabs exposes any fallback heightfield.
	objects[0] = unityBox("floor", Vec3{0, -1, 0}, Vec3{680, 0, 512})
	objects = append(objects, unityBox("far-floor", Vec3{700, -1, 0}, Vec3{768, 0, 512}))
	pads := importPads()
	pads[0], pads[1] = Vec3{79, 0, 85}, Vec3{679, 0, 150}
	src := geometrySource(t, objects)
	level, err := NewImportedLevel(src, pads, "gate")
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorld(Scenario{Imported: level})
	if err != nil {
		t.Fatal(err)
	}
	importDrive(t, w, 1, Input{MoveX: 1}, 80)
	if p := w.states[0].Pos; p.Y != .125 || p.X > 84.69 || p.X < 84.55 {
		t.Fatal("did not climb the lower tread or passed a too-high riser", p)
	}
	importDrive(t, w, 2, Input{MoveX: 1}, 35)
	if p := w.states[1].Pos; p.Y >= 0 || p.X < 682 {
		t.Fatal("invented floor in exported gap", p)
	}
	pads[7] = Vec3{690, 0, 130}
	if _, err := NewImportedLevel(src, pads, "gate"); err == nil {
		t.Fatal("bad pad in gap")
	}
}

func TestImportedCurrentAndHistoricGate(t *testing.T) {
	for _, mode := range []string{"proxy", "mesh"} {
		t.Run(mode, func(t *testing.T) {
			w := importWorld(t, importPads(), mode)
			other, err := NewWorld(Scenario{Imported: w.imported.level})
			if err != nil {
				t.Fatal(err)
			}
			closed := w.Step().Tick
			if !w.SetImportedGate(false) || other.entity(ImportedGateID).Flags != 0 {
				t.Fatal("gate state was shared")
			}
			x := Vec3{X: 1}
			s := importAct(t, w, 1, "fire", x, closed)
			if w.states[100].HP != 100 || len(s.Events) != 1 || s.Events[0].Target != ImportedGateID || s.Events[0].Kind != "contact" {
				t.Fatal("historical closed gate lost real 15m width", s.Events)
			}
			open := s.Tick
			for i := 0; i < cooldownTicks-1; i++ {
				w.Step()
			}
			w.SetImportedGate(true)
			s = importAct(t, w, 1, "fire", x, open)
			if w.states[100].HP != 80 {
				t.Fatal("historical open gate blocked shot", s.Events)
			}
			// This bolt has already advanced once at x=37 when the gate closes.
			for i := 0; i < cooldownTicks-1; i++ {
				w.Step()
			}
			w.SetImportedGate(false)
			importAct(t, w, 1, "bolt", x, 0)
			w.SetImportedGate(true)
			w.Step()
			s = w.Step()
			if len(w.bolts) != 0 || w.seats[0].bolts != 0 || w.states[100].HP != 80 || len(s.Events) != 1 || s.Events[0].Target != ImportedGateID {
				t.Fatal("in-flight bolt did not use newly closed gate", s.Events)
			}
			// Opening after launch must likewise stop blocking on the next sweep.
			for i := 0; i < cooldownTicks; i++ {
				w.Step()
			}
			importAct(t, w, 1, "bolt", x, 0)
			w.SetImportedGate(false)
			for i := 0; i < 5; i++ {
				w.Step()
			}
			if w.states[100].HP != 60 {
				t.Fatal("in-flight bolt saw stale closed gate")
			}
			s = importAct(t, w, 101, "fire", x, 0)
			if len(s.Events) != 1 || s.Events[0].Kind != "blocked" || w.states[199].HP != 100 {
				t.Fatal("static exported wall did not block hit", s.Events)
			}
			w.SetImportedGate(true)
			importDrive(t, w, 1, Input{MoveX: 1}, 60)
			if p := w.states[0].Pos; p.X > 39.68 || p.X < 39.55 {
				t.Fatal("movement missed full gate shape", p)
			}
			// No ordinary 'use' can mutate the gate even when in range.
			importAct(t, w, 1, "use", x, 0)
			if w.entity(ImportedGateID).Flags != 0 {
				t.Fatal("player controlled owner-only gate")
			}
			w.SetImportedGate(false)
			importDrive(t, w, 1, Input{MoveX: 1}, 5)
			if w.SetImportedGate(true) {
				t.Fatal("closed on an occupying body")
			}
			importDrive(t, w, 1, Input{MoveX: 1}, 10)
			if !w.SetImportedGate(true) {
				t.Fatal("clear gate did not close")
			}
		})
	}
}

func TestImportedTwoSecondLifeForEitherRole(t *testing.T) {
	for _, roles := range [][2]uint64{{101, 1}, {1, 101}, {101, 200}} {
		t.Run(fmt.Sprint(roles), func(t *testing.T) {
			shooter, target := roles[0], roles[1]
			pads := importPads()
			pads[shooter-1], pads[target-1] = Vec3{70, 0, 72}, Vec3{75, 0, 72}
			w := importWorld(t, pads, "mesh")
			// Make the target move off its pad, then put ordinary damage through both ranges.
			importDrive(t, w, target, Input{MoveX: 1}, 5)
			if err := w.Submit(target, Input{Seq: 2}); err != nil {
				t.Fatal(err)
			}
			for n := 0; n < 5; n++ {
				if n != 0 {
					for i := 0; i < cooldownTicks-1; i++ {
						w.Step()
					}
				}
				importAct(t, w, shooter, "fire", Vec3{X: 1}, 0)
			}
			dead := w.tick
			if w.states[target-1].HP != 0 || w.states[target-1].Pos == pads[target-1] {
				t.Fatal("did not die away from pad")
			}
			if err := w.Submit(target, Input{Seq: 3, Jump: true}); err == nil {
				t.Fatal("accepted a new intent while dead")
			}
			for w.tick < dead+2*SimHz-1 {
				w.Step()
			}
			if w.states[target-1].HP != 0 {
				t.Fatal("premature respawn")
			}
			// Model an outstanding quota at birth (normal bolt expiry is shorter).
			w.seats[target-1].bolts = 1
			w.Step()
			born := w.states[target-1]
			if born.Pos != pads[target-1] || born.HP != 100 || born.Flags != 0 || born.Vel != (Vec3{}) || w.seats[target-1] != (seatState{seq: 2, bolts: 1}) {
				t.Fatal("life reset leaked intent or quota", born, w.seats[target-1])
			}
			for _, h := range w.history {
				if h.tick < w.tick && h.states[target-1].HP != 0 {
					t.Fatal("rewind exposes previous life")
				}
			}
			w.Step()
			if w.states[target-1].Pos != pads[target-1] {
				t.Fatal("respawn replayed movement")
			}
		})
	}
}
