package fpsarena

import (
	"math"
	"reflect"
	"testing"
)

func TestBoundedPublicInputs(t *testing.T) {
	for _, bad := range []Scenario{{Players: 0}, {Players: -1}, {Players: maxPlayers + 1}, {Players: 1, Layout: "invalid"}, {Players: 1, TraceMode: "none"}} {
		if _, err := NewWorld(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	w := makeWorld(t, 2, "", "")
	if w.mesh {
		t.Fatal("default must query proxies")
	}
	for _, in := range []Input{{}, {Seq: sequenceWindow + 1}, {Seq: 1, MoveX: math.Inf(1)}, {Seq: 1, MoveZ: math.NaN()}, {Seq: 1, Aim: Vec3{Y: math.NaN()}}, {Seq: 1, Action: "use"}, {Seq: 1, Action: "teleport"}, {Seq: 1, Aim: Vec3{X: 1.001}}, {Seq: 1, SeenTick: 1}} {
		if w.Submit(1, in) == nil {
			t.Fatal("accepted", in)
		}
	}
	for _, seat := range []uint64{0, 3, math.MaxUint64} {
		if w.Submit(seat, Input{Seq: 1}) == nil {
			t.Fatal("accepted seat", seat)
		}
	}
	for i := 1; i <= perTickInputs; i++ {
		submit(t, w, 1, Input{Seq: uint32(i)})
	}
	if w.Submit(1, Input{Seq: perTickInputs + 1}) != errRate {
		t.Fatal("unbounded submit")
	}
	w.Step()
	submit(t, w, 1, Input{Seq: perTickInputs + 1})
	if w.Submit(1, Input{Seq: 1}) != errSequence {
		t.Fatal("replayed old sequence")
	}
	for w.tick < 15 {
		w.Step()
	}
	if w.Submit(2, Input{Seq: 1, SeenTick: 3, Action: "fire", Aim: Vec3{X: 1}}) != errTime {
		t.Fatal("old rewind")
	}
	submit(t, w, 2, Input{Seq: 1, SeenTick: 4, Action: "fire", Aim: Vec3{X: 1}})
	if w.Submit(2, Input{Seq: 2, Action: "fire", Aim: Vec3{X: 1}}) != errRate {
		t.Fatal("duplicate action budget")
	}
	w.Step()
	if w.Submit(2, Input{Seq: 2, Action: "use", Aim: Vec3{X: 1}}) != errRate {
		t.Fatal("action cooldown")
	}
}
func TestExactlyOnceAndImmutableSnapshots(t *testing.T) {
	w := makeWorld(t, 2, "spread", "proxy")
	w.entity(1).Pos = Vec3{X: 14}
	w.entity(2).Pos = Vec3{X: 17}
	shot := Input{Seq: 1, Aim: Vec3{X: 1}, Action: "fire"}
	submit(t, w, 1, shot)
	submit(t, w, 1, shot)
	first := w.Step()
	if len(first.Events) != 1 || len(first.Hot) != 2 || first.Entities[1].HP != 80 {
		t.Fatal(first)
	}
	eventIs(t, first, 1, 2, "hit")
	if first.Hot[0] != (Pair{1, 2}) || first.Hot[1] != (Pair{2, 1}) {
		t.Fatal(first.Hot)
	}
	expected := w.Snapshot()
	// Neither future mutation by a caller nor later simulation may overwrite the old result.
	first.Events[0].Target = 99
	first.Hot[0].B = 99
	first.Entities[1].HP = 0
	if !reflect.DeepEqual(expected, w.Snapshot()) {
		t.Fatal("snapshot aliases authority")
	}
	submit(t, w, 1, shot)
	for i := 0; i < lagTicks; i++ {
		s := w.Step()
		if len(s.Events) != 0 || s.Entities[1].HP != 80 {
			t.Fatal("settled twice", s)
		}
	}
	if len(w.Snapshot().Hot) != 0 {
		t.Fatal("permanent combat relevance")
	}
	if expected.Events[0].Target != 2 || expected.Hot[0].B != 2 || expected.Entities[1].HP != 80 {
		t.Fatal("older snapshot was mutated")
	}
}
func TestMovementIsBoundedAndStops(t *testing.T) {
	w := makeWorld(t, 1, "spread", "")
	w.entity(1).Pos = Vec3{X: 22, Z: 20}
	start := w.entity(1).Pos
	submit(t, w, 1, Input{Seq: 1, MoveX: 1, MoveZ: 1})
	for i := 0; i < intentTicks; i++ {
		s := w.Step()
		if math.Abs(math.Sqrt(dot(s.Entities[0].Vel, s.Entities[0].Vel))-moveSpeed) > 1e-9 {
			t.Fatal(s.Entities[0])
		}
	}
	delta := sub(w.entity(1).Pos, start)
	if math.Abs(math.Sqrt(dot(delta, delta))-intentTicks*moveSpeed/SimHz) > 1e-8 {
		t.Fatal(delta)
	}
	p := w.entity(1).Pos
	if s := w.Step(); s.Entities[0].Vel != (Vec3{}) || s.Entities[0].Pos != p {
		t.Fatal("stale input was held", s)
	}
	// Walk into a solid wall; max step is smaller than the wall and the actor width.
	w.entity(1).Pos = Vec3{X: 3, Z: -7}
	submit(t, w, 1, Input{Seq: 2, MoveZ: -1})
	for i := 0; i < intentTicks; i++ {
		w.Step()
	}
	if w.entity(1).Pos.Z < -7.56 || w.entity(1).Pos.Z >= -7 {
		t.Fatal("wall collision", w.entity(1).Pos)
	}
	// Crates and door leaves are checked as queried shapes, not rigid bodies.
	w.entity(1).Pos = Vec3{X: 5.7, Z: 4}
	submit(t, w, 1, Input{Seq: 3, MoveX: 1})
	for i := 0; i < intentTicks; i++ {
		w.Step()
	}
	if w.entity(1).Pos.X > 5.88 {
		t.Fatal("inside crate", w.entity(1).Pos)
	}
}
func TestBothLayoutsInstantiateTheSameEightRooms(t *testing.T) {
	for _, n := range []int{1, 20, 80, 128} {
		a, b := makeWorld(t, n, "spread", "proxy"), makeWorld(t, n, "hotspot", "proxy")
		pa, pb := a.Snapshot().Entities[n:], b.Snapshot().Entities[n:]
		if len(pa) != 24 || !reflect.DeepEqual(pa, pb) || a.scene != b.scene {
			t.Fatal("map or persistent props changed with layout", n)
		}
		for site := range sites {
			for j, k := range []Kind{Door, Glass, Crate} {
				i := 3*site + j
				id := uint64(1001 + i)
				if pa[i].ID != id || pa[i].Kind != k || a.entity(id) != &a.states[n+i] || b.entity(id) != &b.states[n+i] {
					t.Fatalf("unstable lookup: site %d prop %d: %+v", site, j, pa[i])
				}
			}
		}
	}
}

func TestBreakVisibleGlassDoesNotAuthorizeBystanderOrPlayerBehindPane(t *testing.T) {
	w := makeWorld(t, 3, "spread", "proxy")
	// Seat 3 sees the pane in its 100 m AOI, but cannot see the shooter at -119 m.
	w.entity(1).Pos = Vec3{X: -3, Z: -119}
	w.entity(2).Pos = Vec3{X: -3, Z: -5}
	w.entity(3).Pos = Vec3{X: 20, Z: 1}
	for id, inside := range map[uint64]bool{1: false, propBase + 1: true} {
		d := sub(w.entity(3).Pos, w.entity(id).Pos)
		if (dot(d, d) <= 100*100) != inside {
			t.Fatal("invalid test placement")
		}
	}
	submit(t, w, 1, Input{Seq: 1, Action: "fire", Aim: Vec3{Z: 1}})
	s := w.Step()
	eventIs(t, s, 1, propBase+1, "shatter")
	if len(s.Events) != 1 || !reflect.DeepEqual(s.Hot, []Pair{{1, propBase + 1}}) || w.entity(2).HP != 100 {
		t.Fatalf("first surface leaked players: %+v %+v", s.Events, s.Hot)
	}
	for i := 0; i < cooldownTicks-1; i++ {
		w.Step()
	}
	submit(t, w, 1, Input{Seq: 2, Action: "fire", Aim: Vec3{Z: 1}})
	s = w.Step()
	eventIs(t, s, 1, 2, "hit")
	want := []Pair{{1, 2}, {1, propBase + 1}, {2, 1}}
	if len(s.Events) != 1 || !reflect.DeepEqual(s.Hot, want) {
		t.Fatalf("bystander got a combat grant: %+v %+v", s.Events, s.Hot)
	}
}

func TestLayoutsHaveRealPlayerDensity(t *testing.T) {
	for _, n := range []int{1, 8, 17, 20, 49, 80, 128} {
		for _, layout := range []string{"spread", "hotspot"} {
			w := makeWorld(t, n, layout, "proxy")
			s := w.Snapshot()
			var prev uint64
			for i, e := range s.Entities {
				if e.ID <= prev || (i < n && (e.ID != uint64(i+1) || e.Kind != Player)) {
					t.Fatal("unsorted or bad seat", e)
				}
				prev = e.ID
			}
			for i := 0; i < n; i++ {
				near, warm, visible := 0, 0, 0
				for _, other := range s.Entities[:n] {
					d := sub(other.Pos, s.Entities[i].Pos)
					d2 := dot(d, d)
					if d2 <= 20*20 {
						near++
					}
					if d2 > 20*20 && d2 <= 90*90 {
						warm++
					}
					if d2 <= 100*100 {
						visible++
					}
				}
				if layout == "hotspot" && near != n {
					t.Fatalf("hotspot n=%d seat %d near=%d", n, i+1, near)
				}
				if layout == "spread" && n >= 8 && (visible < 8 || visible > 20 || warm == 0) {
					t.Fatalf("spread n=%d seat %d visible=%d warm=%d", n, i+1, visible, warm)
				}
			}
		}
	}
}
func TestProjectilePoolAndEventsAreBounded(t *testing.T) {
	w := makeWorld(t, 1, "spread", "proxy")
	w.entity(1).Pos = Vec3{X: 25}
	for i := 0; i < maxBoltsPerSeat; i++ {
		submit(t, w, 1, Input{Seq: uint32(i + 1), Action: "bolt", Aim: Vec3{Y: 1}})
		w.Step()
		for j := 0; j < cooldownTicks-1; j++ {
			w.Step()
		}
	}
	if len(w.bolts) != maxBoltsPerSeat || w.Submit(1, Input{Seq: 3, Action: "bolt", Aim: Vec3{Y: 1}}) != errRate {
		t.Fatal("unbounded projectile budget")
	}
	for i := 0; i < boltLifetime; i++ {
		s := w.Step()
		if len(s.Events) > 3 {
			t.Fatal("single seat event overflow", s.Events)
		}
	}
	if len(w.bolts) != 0 || w.seats[0].bolts != 0 {
		t.Fatal("expired bolts not released")
	}
	submit(t, w, 1, Input{Seq: 3, Action: "bolt", Aim: Vec3{Y: 1}})
}
func TestSameTapeProducesSameSnapshotsInBothModes(t *testing.T) {
	a, b := makeWorld(t, 20, "spread", "mesh"), makeWorld(t, 20, "spread", "proxy")
	for i := 1; i <= 90; i++ {
		for seat := uint64(1); seat <= 20; seat++ {
			p := float64(i)/19 + float64(seat)
			in := Input{Seq: uint32(i), MoveX: math.Sin(p), MoveZ: math.Cos(p), Aim: Vec3{X: 1}}
			if i%15 == 0 {
				in.Action = "fire"
			}
			submit(t, a, seat, in)
			submit(t, b, seat, in)
		}
		if x, y := a.Step(), b.Step(); !reflect.DeepEqual(x, y) {
			t.Fatalf("parity failed at tick %d", i)
		}
	}
}
