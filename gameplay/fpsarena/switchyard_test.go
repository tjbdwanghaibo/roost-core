package fpsarena

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func switchWorld(t *testing.T, course bool) *World {
	t.Helper()
	w, err := NewWorld(Scenario{NPCBattle: true, NPCComplex: true, TraversalCourse: course})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSwitchyardOverlayAndContract(t *testing.T) {
	if _, err := NewWorld(Scenario{Players: 4, NPCComplex: true}); err == nil {
		t.Fatal("complex field accepted without battle roster")
	}
	g := ComplexGeometry()
	roles := make(map[string]int)
	for _, b := range g {
		if b.Min.X >= b.Max.X || b.Min.Y >= b.Max.Y || b.Min.Z >= b.Max.Z {
			t.Fatalf("degenerate solid %+v", b)
		}
		roles[b.Role]++
	}
	for _, r := range []string{"wall", "lintel", "deck", "support", "crate", "rail"} {
		if roles[r] == 0 {
			t.Fatal("missing geometry class", r)
		}
	}
	data, err := json.Marshal(ComplexSolid{"deck", Vec3{1, 2, 3}, Vec3{4, 5, 6}})
	if err != nil || string(data) != `{"role":"deck","min":{"X":1,"Y":2,"Z":3},"max":{"X":4,"Y":5,"Z":6}}` {
		t.Fatal("layout JSON contract", string(data), err)
	}
	g[0].Min.X++
	if g[0] == ComplexGeometry()[0] {
		t.Fatal("caller changed shared inventory")
	}
	for _, course := range []bool{false, true} {
		base, err := NewWorld(Scenario{NPCBattle: true, TraversalCourse: course})
		if err != nil {
			t.Fatal(err)
		}
		w := switchWorld(t, course)
		if w.scene == base.scene || len(w.scene.items)-len(base.scene.items) != len(g) || len(w.scene.faces)-len(base.scene.faces) != 12*len(g) || w.scene.elevations != base.scene.elevations || !reflect.DeepEqual(w.scene.faces[:len(base.scene.faces)], base.scene.faces) {
			t.Fatal("overlay replaced or mutated base geometry", course)
		}
		if !reflect.DeepEqual(base.states[battleSeats:], w.states[battleSeats:]) {
			t.Fatal("changed legacy props")
		}
		// A fresh index contains every original surface and all (and only) the new boxes.
		counts := make(map[surface]int)
		for _, s := range w.scene.items {
			counts[s]++
		}
		for _, s := range base.scene.items {
			counts[s]--
		}
		for i, b := range ComplexGeometry() {
			counts[surface{box{b.Min, b.Max}, len(base.scene.faces) + 12*i, 12, true}]--
		}
		for s, n := range counts {
			if n != 0 {
				t.Fatal("BVH inventory differs", course, s, n)
			}
		}
	}
	t.Logf("additive world: %d solids (%v), %d additional mesh triangles", len(g), roles, 12*len(g))
}

func onLoop(p Vec3, nodes []Vec3) bool {
	for i, a := range nodes {
		e := sub(nodes[(i+1)%len(nodes)], a)
		u := max(0., min(1., dot(sub(p, a), e)/dot(e, e)))
		d := sub(p, add(a, mul(e, u)))
		if dot(d, d) < 1e-12 {
			return true
		}
	}
	return false
}

func TestSwitchyardSpawnsAndContinuousRouteClearance(t *testing.T) {
	w := switchWorld(t, true)
	for _, id := range []uint64{0, 1, 2, 103, propBase} {
		if ComplexRoute(id) != nil {
			t.Fatal("non-NPC has route", id)
		}
	}
	minSpacing, maxRadius := math.Inf(1), 0.
	elevated := 0
	for i, e := range w.states[:battleSeats] {
		if e.ID != uint64(i+1) || e.HP != 100 {
			t.Fatal("bad seat", e)
		}
		if i >= battleObservers {
			if !onLoop(e.Pos, ComplexRoute(e.ID)) {
				t.Fatal("off-route spawn", e)
			}
			if e.Pos.Y == yardDeck {
				elevated++
			}
		} else if e.Pos.Y != lookoutHeight {
			t.Fatal("observer not on lookout", e)
		}
		body, _ := shape(e)
		if w.scene.walkBlocked(0, body) {
			t.Fatal("blocked seat", e)
		}
		if y, ok := w.verticalMove(&e, 0, w.scene.ground(e.Pos.X, e.Pos.Z)); !ok || y != e.Pos.Y {
			t.Fatal("unsupported seat", e)
		}
		for _, prior := range w.states[:i] {
			minSpacing = min(minSpacing, math.Hypot(e.Pos.X-prior.Pos.X, e.Pos.Z-prior.Pos.Z))
		}
		maxRadius = max(maxRadius, math.Hypot(e.Pos.X, e.Pos.Z-yardZ))
	}
	if minSpacing < yardSpawnSpacing-1e-8 || maxRadius >= 100 || elevated != 16 {
		t.Fatal(minSpacing, maxRadius, elevated)
	}
	for _, e := range w.Step().Entities[:battleSeats] {
		if e.Flags&PlayerAirborne != 0 || e.Vel != (Vec3{}) {
			t.Fatal("spawn settles/falls on first authority step", e)
		}
	}
	// Each straight edge gets one swept body covering the entire edge, NOT
	// just the endpoints. Full horizontal torso width + a lateral margin for
	// steering near corners. Probe footprint support along both sides too.
	cornerCount := 0
	for j, r := range yardLoops {
		for i, a := range r.nodes {
			b := r.nodes[(i+1)%len(r.nodes)]
			d := sub(b, a)
			previous := sub(a, r.nodes[(i+len(r.nodes)-1)%len(r.nodes)])
			if dot(d, d) == 0 || (d.X != 0 && d.Z != 0) || math.Abs(dot(previous, d)) > 1e-7 {
				t.Fatal("not a real right-angle turn", j, i)
			}
			cornerCount++
			start := Entity{ID: 3, Kind: Player, HP: 100, Pos: a}
			end := start
			end.Pos = b
			ab, _ := shape(start)
			bb, _ := shape(end)
			swept := ab.merge(bb)
			margin := Vec3{X: .30, Z: .30}
			swept = box{sub(swept.lo, margin), add(swept.hi, margin)}
			if w.scene.walkBlocked(0, swept) {
				t.Errorf("route %d edge %d (%+v -> %+v) insufficient full-body clearance", j, i, a, b)
			}
			for _, ob := range w.states[battleSeats:] {
				if pb, ok := shape(ob); ok && pb.overlaps(swept) {
					t.Fatal("prop obstructs route", j, i, ob)
				}
			}
			steps := int(math.Ceil(math.Sqrt(dot(d, d)) / .25))
			for k := 0; k <= steps; k++ {
				p := add(a, mul(d, float64(k)/float64(steps)))
				if math.Hypot(p.X, p.Z-yardZ) >= 100 {
					t.Fatal("route outside AOI", p)
				}
				for _, dx := range []float64{-.32, .32} {
					for _, dz := range []float64{-.32, .32} {
						o := add(p, Vec3{dx, .1, dz})
						h := w.scene.trace(o, Vec3{Y: -.2}, nil, 0, true)
						if !h.ok || math.Abs(h.t-.5) > 1e-7 {
							t.Fatalf("missing exact floor below body on route %d edge %d, p=%+v, hit=%+v", j, i, p, h)
						}
					}
				}
			}
		}
	}
	t.Logf("%d loops, %d turns/continuous swept edges, %d lower / %d upper NPCs; minimum initial XZ separation %.3f m, outermost spawn %.3f m from AOI centre", len(yardLoops), cornerCount, 100-elevated, elevated, minSpacing, maxRadius)
}

func TestSwitchyardSightlinesFromActualSeatsAndPortals(t *testing.T) {
	w := switchWorld(t, true)
	// Check first entry, not simply 'somewhere along the ray'. A deferred
	// decorative wall or a substituted, full-box door proxy would fail here.
	for _, mesh := range []bool{false, true} {
		check := func(label string, a, b Vec3, at float64) {
			t.Helper()
			h := w.scene.trace(a, sub(b, a), nil, 0, mesh)
			if (at < 0 && h.ok) || (at >= 0 && (!h.ok || math.Abs(h.t-at) > 1e-7 || h.id != 0)) {
				t.Errorf("%s mesh=%t expected %.4f, hit %+v", label, mesh, at, h)
			}
		}
		for i, x := range []float64{-1, 1} {
			eye := add(w.states[i].Pos, Vec3{Y: eyeHeight})
			check("lookout to hall interior", eye, yardPoint(23*x, 1.55, 7), -1)
			check("lookout to upper runner", eye, yardPoint(12*x, yardDeck+1.4, 0), -1)
			check("through inner side door", yardPoint(13*x, 1.55, -8), yardPoint(23*x, 1.55, -8), -1)
			check("side jamb blocks", yardPoint(13*x, 1.55, -4), yardPoint(23*x, 1.55, -4), .48)
			check("side lintel blocks", yardPoint(13*x, 3, -8), yardPoint(23*x, 3, -8), .48)
			check("side to rear interior", yardPoint(25*x, 1.55, 5), yardPoint(25*x, 1.55, -19), -1)
			check("rear to court door", yardPoint(8*x, 1.55, -18), yardPoint(8*x, 1.55, -9), -1)
		}
		check("rear hall joins wings", yardPoint(-25, 1.55, -18), yardPoint(25, 1.55, -18), -1)
		check("beneath cross bridge", yardPoint(-10, 1.55, -4), yardPoint(-10, 1.55, 4), -1)
		check("over same bridge", yardPoint(-15, yardDeck+1.55, 0), yardPoint(15, yardDeck+1.55, 0), -1)
		check("bridge separates floors", yardPoint(-10, 1.55, 0), yardPoint(-10, 5.55, 0), (yardSoffit-1.55)/4)
		check("stack blocks court sight", yardPoint(-5, 1.55, -2), yardPoint(3, 1.55, -2), 3.2/8)
	}
}

func TestSwitchyardWalksThroughPortalAndBothLevelsAtOnce(t *testing.T) {
	w := switchWorld(t, true)
	// Put two actual seat bodies on their own route centre lines; their
	// planar trajectories cross at exactly the same tick, 4 m apart in Y.
	const low, high, hall = 59, 87, 3
	w.states[low-1].Pos = yardPoint(-10, 0, 3)
	w.states[high-1].Pos = yardPoint(-13, yardDeck, 0)
	w.states[hall-1].Pos = yardPoint(-20, 0, -8)
	for _, id := range []int{low, high, hall} {
		if !onLoop(w.states[id-1].Pos, ComplexRoute(uint64(id))) {
			t.Fatal("off-route walk fixture", id)
		}
	}
	for frame := 1; frame <= 120; frame++ {
		if (frame-1)%10 == 0 {
			seq := uint32(1 + (frame-1)/10)
			if frame < 61 {
				submit(t, w, low, Input{Seq: seq, MoveZ: -1})
				submit(t, w, high, Input{Seq: seq, MoveX: 1})
			} else {
				submit(t, w, low, Input{Seq: seq})
				submit(t, w, high, Input{Seq: seq})
			}
			h := Input{Seq: seq}
			switch {
			case frame <= 40:
				h.MoveX = 1
			case frame <= 80:
				h.MoveZ = 1
			default:
				h.MoveX = -1
			}
			submit(t, w, hall, h)
		}
		w.Step()
		a, b, c := w.states[low-1], w.states[high-1], w.states[hall-1]
		if a.Pos.Y != 0 || b.Pos.Y != yardDeck || (a.Flags|b.Flags)&PlayerAirborne != 0 {
			t.Fatal("level crossing lost support", frame, a, b)
		}
		if frame == 30 && math.Hypot(a.Pos.X-b.Pos.X, a.Pos.Z-b.Pos.Z) > 1e-7 {
			t.Fatal("missing simultaneous under/over traversal", a, b)
		}
		if frame == 60 && (math.Abs(a.Pos.Z-(yardZ-3)) > 1e-7 || math.Abs(b.Pos.X+7) > 1e-7) {
			t.Fatal("did not traverse bridge", a, b)
		}
		if frame == 40 && math.Abs(c.Pos.X+16) > 1e-7 {
			t.Fatal("could not walk through doorway", c)
		}
		if frame == 120 && (math.Abs(c.Pos.Z-(yardZ-4)) > 1e-7 || c.Pos.X < -17.49 || c.Pos.X > -17.38 || c.Vel.X != 0) {
			t.Fatal("turn/movement against adjacent wall failed", c)
		}
	}
}

func TestSwitchyardBirthStaysOnAssignedFloor(t *testing.T) {
	w := switchWorld(t, true)
	// A real trace on the upper deck. Both active bolts leave vertically, so
	// the third submission tests the seat budget, not an obstruction.
	const shooter, victim = 87, 88
	original := w.states[victim-1]
	w.states[shooter-1].Pos, w.states[victim-1].Pos = yardPoint(-14, yardDeck, 0), yardPoint(-12, yardDeck, 0)
	for n := 1; n <= 5; n++ {
		for w.tick < uint64((n-1)*cooldownTicks) {
			w.Step()
		}
		if n <= 2 {
			submit(t, w, victim, Input{Seq: uint32(n), Action: "bolt", Aim: Vec3{Y: 1}})
		}
		if n == 3 && w.Submit(victim, Input{Seq: 3, Action: "bolt", Aim: Vec3{Y: 1}}) != errRate {
			t.Fatal("third bolt allowed")
		}
		submit(t, w, shooter, Input{Seq: uint32(n), Action: "fire", Aim: Vec3{X: 1}})
		s := w.Step()
		eventIs(t, s, shooter, victim, "hit")
		if got := s.Entities[victim-1].HP; got != int16(100-20*n) {
			t.Fatal("damage", n, got)
		}
	}
	death := w.tick
	for w.tick < death+battleRespawnTicks-1 {
		if w.Step().Entities[victim-1].HP > 0 {
			t.Fatal("early birth")
		}
	}
	w.states[1].Pos = original.Pos // reserve the initially used spawn pad
	fresh := w.Step().Entities[victim-1]
	dx, dz := fresh.Pos.X-original.Pos.X, fresh.Pos.Z-original.Pos.Z
	if fresh.HP != 100 || fresh.ID != victim || w.LastAcceptedSeq(victim) != 2 || fresh.Pos.Y != yardDeck || !onLoop(fresh.Pos, ComplexRoute(victim)) || math.Hypot(dx, dz) < yardSpawnSpacing {
		t.Fatal("invalid fallback birth", fresh, original)
	}
	if _, ok := w.battleVacancy(victim, yardPoint(0, 7, 0)); ok {
		t.Fatal("allowed a floating spawn")
	}
	if got := w.Step().Entities[victim-1]; got != fresh {
		t.Fatal("not resting on actual deck", got)
	}
}
