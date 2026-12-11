package fpsarena

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func navTestWorld(t *testing.T, n int) *World {
	t.Helper()
	w, err := NewWorld(Scenario{Players: n})
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func navTestPlace(w *World, seat int, p Vec3) {
	p.Y = w.scene.ground(p.X, p.Z)
	w.states[seat-1].Pos = p
}
func navTestRequest(t *testing.T, w *World, seat uint64, seq uint32, goal Vec3) {
	t.Helper()
	if err := w.Submit(seat, Input{Seq: seq, Navigate: true, GoalX: goal.X, GoalZ: goal.Z}); err != nil {
		t.Fatal(err)
	}
}

// Validate actual movement and authoritative solids on every step, not the
// planner's internal path. The axis-split intermediate body must also fit.
func navTestStep(t *testing.T, w *World) Snapshot {
	t.Helper()
	before := w.states[0].Pos
	snap := w.Step()
	e := snap.Entities[0]
	if used, limit := w.NavWorkLastStep(); used > limit || used < 0 {
		t.Fatalf("work %d/%d", used, limit)
	}
	if d := math.Hypot(e.Pos.X-before.X, e.Pos.Z-before.Z); d > moveSpeed/SimHz+1e-8 {
		t.Fatalf("teleport %v -> %v", before, e.Pos)
	}
	if e.Flags&PlayerAirborne != 0 || e.Pos.Y != w.scene.ground(e.Pos.X, e.Pos.Z) {
		t.Fatalf("not ground movement: %+v", e)
	}
	for _, p := range []Vec3{{X: e.Pos.X, Z: before.Z}, e.Pos} {
		p.Y = w.scene.ground(p.X, p.Z)
		body, _ := shape(Entity{Kind: Player, HP: 1, Pos: p})
		if w.scene.walkBlocked(0, body) {
			t.Fatalf("inside static wall or crate: %v", p)
		}
		for _, ob := range w.states[len(w.seats):] {
			if b, on := shape(ob); on && b.overlaps(body) {
				t.Fatalf("inside prop %d: %v", ob.ID, p)
			}
		}
	}
	return snap
}
func navTestResult(t *testing.T, w *World, seq uint32, kind string, maxSteps int, check func(Entity)) {
	t.Helper()
	for range maxSteps {
		s := navTestStep(t, w)
		if check != nil {
			check(s.Entities[0])
		}
		for _, evt := range s.Events {
			if evt.Kind != "nav-arrived" && evt.Kind != "nav-failed" {
				continue
			}
			if evt.Kind != kind || evt.Actor != 1 || evt.Seq != seq || evt.Target != 0 || len(s.Hot) != 0 {
				t.Fatalf("bad private result at %v: %+v, hot %+v", s.Entities[0].Pos, evt, s.Hot)
			}
			return
		}
	}
	t.Fatalf("timed out, pos=%+v flags=%x goal=%+v stage=%v at=%d/%d", w.states[0].Pos, w.states[0].Flags, w.nav.jobs[0].goal, w.nav.jobs[0].stage, w.nav.jobs[0].at, w.nav.jobs[0].ways)
}

func TestNavClearLongChordDoesNotBuildOrSampleAlongLine(t *testing.T) {
	plan := func(end float64) (steps, work int) {
		w := navTestWorld(t, 1)
		w.scene = sharedTraversalScene()
		navTestPlace(w, 1, Vec3{X: -990, Z: 990})
		navTestRequest(t, w, 1, 1, Vec3{X: end, Z: 990})
		for steps = 1; steps <= 4; steps++ {
			navTestStep(t, w)
			used, _ := w.NavWorkLastStep()
			work += used
			if w.states[0].Flags&PlayerNavFollowing != 0 {
				if w.nav.mesh.stage != navCut || len(w.nav.mesh.links) != 0 {
					t.Fatal("clear path waited for a full portal graph")
				}
				return
			}
		}
		t.Fatal("clear chord did not start promptly")
		return
	}
	sa, wa := plan(-980)
	sb, wb := plan(990)
	if sa != sb || wa != wb {
		t.Fatalf("10 m vs 1980 m used %d/%d steps, %d/%d work", sa, sb, wa, wb)
	}
}

func TestNavStationToStationViaTwoDoorways(t *testing.T) {
	w := navTestWorld(t, 1)
	if !w.toggle(w.entity(propBase)) || !w.toggle(w.entity(propBase+7*3)) {
		t.Fatal("door setup")
	}
	goal := add(sites[7], Vec3{X: 1, Z: 1})
	navTestRequest(t, w, 1, 29, goal)
	nonflat, leftRoom, enteredRoom := false, false, false
	navTestResult(t, w, 29, "nav-arrived", 16000, func(e Entity) {
		nonflat = nonflat || math.Abs(e.Pos.Y) > 1
		leftRoom = leftRoom || (e.Pos.Z >= 7.9 && e.Pos.Z <= 8.1 && e.Pos.X >= 2.32 && e.Pos.X <= 3.68)
		enteredRoom = enteredRoom || (e.Pos.Z >= 7.9 && e.Pos.Z <= 8.1 && e.Pos.X >= sites[7].X+2.32 && e.Pos.X <= sites[7].X+3.68)
	})
	if !nonflat || !leftRoom || !enteredRoom || math.Hypot(w.states[0].Pos.X-goal.X, w.states[0].Pos.Z-goal.Z) > 1e-8 {
		t.Fatalf("incorrect cross-station route, nonflat=%v portals=%v/%v pos=%v", nonflat, leftRoom, enteredRoom, w.states[0].Pos)
	}
}

func TestNavStaticTrainingAndDynamicCrates(t *testing.T) {
	for _, training := range []bool{false, true} {
		w := navTestWorld(t, 1)
		if training {
			w.scene = sharedTraversalScene()
		}
		navTestPlace(w, 1, Vec3{X: 1, Z: -29})
		navTestRequest(t, w, 1, 1, Vec3{X: 1, Z: -18})
		detour := false
		navTestResult(t, w, 1, "nav-arrived", 1000, func(e Entity) { detour = detour || math.Abs(e.Pos.X-1) > 3.3 })
		if detour != training {
			t.Fatalf("training=%v detour=%v", training, detour)
		}
	}
	w := navTestWorld(t, 1)
	navTestPlace(w, 1, Vec3{X: 7, Z: 0})
	navTestRequest(t, w, 1, 1, Vec3{X: 7, Z: 7})
	detour := false
	navTestResult(t, w, 1, "nav-arrived", 500, func(e Entity) { detour = detour || math.Abs(e.Pos.X-7) >= 1.1 })
	if !detour {
		t.Fatal("did not route around dynamic crate")
	}
}

func TestNavMovingCrateInvalidatesObstructedLeg(t *testing.T) {
	w := navTestWorld(t, 1)
	navTestPlace(w, 1, Vec3{X: 12, Z: -20})
	goal := Vec3{X: 24, Z: -12}
	navTestRequest(t, w, 1, 13, goal)
	for i := 0; w.states[0].Pos.X < 13 && i < 160; i++ {
		navTestStep(t, w)
	}
	if w.states[0].Pos.X < 13 {
		t.Fatal("not moving before obstruction")
	}
	w.entity(propBase + 2).Pos = Vec3{X: 18, Y: .75, Z: -16} // move onto the diagonal *after* planning
	navTestResult(t, w, 13, "nav-arrived", 400, nil)
	if w.nav.jobs[0].replans == 0 {
		t.Fatal("dynamic box did not exercise replanning")
	}
}

func TestNavDoorClosesWhileFollowingAndReopens(t *testing.T) {
	w := navTestWorld(t, 1)
	navTestPlace(w, 1, Vec3{X: 3, Z: 18})
	goal := Vec3{X: 3, Z: 2}
	door := w.entity(propBase)
	if !w.toggle(door) {
		t.Fatal("open setup")
	}
	navTestRequest(t, w, 1, 7, goal)
	for tries := 0; w.states[0].Pos.Z > 16 && tries < 256; tries++ {
		navTestStep(t, w)
	}
	if w.states[0].Pos.Z > 16 || w.states[0].Flags&PlayerNavFollowing == 0 {
		t.Fatal("not following")
	}
	if !w.toggle(door) {
		t.Fatal("closing setup")
	}
	// A Look/zero movement heartbeat does not cancel; later sequence is not
	// the sequence reported on completion of the original command.
	if err := w.Submit(1, Input{Seq: 8}); err != nil {
		t.Fatal(err)
	}
	navTestResult(t, w, 7, "nav-failed", 400, nil)
	if door.Flags&1 != 0 || w.states[0].Pos.Z < 8.4 || w.states[0].Flags&PlayerNavFailed == 0 {
		t.Fatalf("walked through/opened door or missed failure: %+v", w.states[0])
	}
	if !w.toggle(door) {
		t.Fatal("reopen setup")
	}
	navTestRequest(t, w, 1, 9, goal)
	navTestResult(t, w, 9, "nav-arrived", 400, nil)
}

func TestNavNoSillOrDiagonalCornerCut(t *testing.T) {
	w := navTestWorld(t, 1)
	w.entity(propBase + 1).HP = 0
	navTestPlace(w, 1, Vec3{X: -3, Z: -12})
	navTestRequest(t, w, 1, 1, Vec3{X: -3, Z: -5})
	navTestResult(t, w, 1, "nav-failed", 160, nil)
	if _, _, _, _, ok := navPortal(navRect{0, 0, 1, 1}, navRect{1, 1, 2, 2}); ok {
		t.Fatal("corner-only cells linked")
	}
	// Two offset barriers run from the front wall to the back wall. The gap
	// between their diagonal corners is *exactly* one player footprint, so
	// the expanded obstacles meet at only a point. No positive-width portal.
	w = navTestWorld(t, 1)
	w.scene = buildScene() // private scene; never mutate sharedScene
	h := navBody.hi.X
	w.scene.addBox(box{Vec3{-1, 0, -8}, Vec3{-h, 2, -h}})
	w.scene.addBox(box{Vec3{h, 0, h}, Vec3{1, 2, 8}})
	w.scene.tree = nil
	w.scene.build(0, len(w.scene.items))
	navTestPlace(w, 1, Vec3{X: -4, Z: 4})
	navTestRequest(t, w, 1, 1, Vec3{X: 4, Z: -4})
	navTestResult(t, w, 1, "nav-failed", 160, nil)
	// Enclosed destination in the footprint of the long training crate is
	// unreachable on the ground, even if the player could manually jump up.
	w = navTestWorld(t, 1)
	w.scene = sharedTraversalScene()
	navTestPlace(w, 1, Vec3{Z: -32})
	navTestRequest(t, w, 1, 1, Vec3{Z: -23})
	navTestResult(t, w, 1, "nav-failed", 160, nil)
}

func TestNavCancelManualTeleportAndThrottle(t *testing.T) {
	w := navTestWorld(t, 16)
	navTestPlace(w, 1, Vec3{X: 20, Z: 18})
	goal := Vec3{X: 150, Z: 18}
	for _, v := range []float64{math.NaN(), math.Inf(1), -mapHalf - 1, mapHalf} {
		if w.Submit(1, Input{Seq: 1, Navigate: true, GoalX: v}) == nil {
			t.Fatalf("accepted invalid center %v", v)
		}
	}
	navTestRequest(t, w, 1, 1, goal)
	if w.Submit(1, Input{Seq: 2, Navigate: true, GoalX: 100}) == nil {
		t.Fatal("replaced pending job")
	}
	x := w.states[0].Pos.X
	if err := w.Submit(1, Input{Seq: 2, MoveX: -1}); err != nil {
		t.Fatal(err)
	}
	navTestStep(t, w)
	if w.states[0].Pos.X >= x || w.states[0].Flags&navFlags != 0 || w.nav.active != 0 {
		t.Fatal("manual movement not authoritative")
	}
	if w.Submit(1, Input{Seq: 3, Navigate: true, GoalX: 150}) == nil {
		t.Fatal("cancellation bypassed cooldown")
	}
	for range navCooldown {
		w.Step()
	}
	navTestRequest(t, w, 1, 3, goal)
	for i := 0; i < 200 && w.states[0].Flags&PlayerNavFollowing == 0; i++ {
		w.Step()
	}
	if w.states[0].Flags&PlayerNavFollowing == 0 {
		t.Fatal("not following before teleport")
	}
	if err := w.ApplyLabFixture(1, "visit", 3); err != nil {
		t.Fatal(err)
	}
	pad := w.states[0].Pos
	for range 40 {
		s := w.Step()
		if s.Entities[0].Flags&navFlags != 0 || s.Entities[0].Pos != pad || len(s.Events) != 0 {
			t.Fatal("old route survived teleport")
		}
	}
}

func TestNavFloodCannotReplacePendingOrExtendDeadline(t *testing.T) {
	w := navTestWorld(t, 1)
	navTestPlace(w, 1, Vec3{Z: 15})
	navTestRequest(t, w, 1, 17, Vec3{X: 3})
	for step := 0; step < navPendingTimeout+5; step++ {
		if !w.toggle(w.entity(propBase)) {
			t.Fatal("door churn fixture")
		}
		if err := w.Submit(1, Input{Seq: 18, Navigate: true, GoalX: float64(20 + step%100)}); err == nil || w.LastAcceptedSeq(1) != 17 {
			t.Fatalf("replaced pending route at tick %d", step)
		}
		s := w.Step()
		used, lim := w.NavWorkLastStep()
		if used > lim {
			t.Fatal("room budget exceeded")
		}
		if len(s.Events) != 0 {
			ev := s.Events[0]
			if ev.Kind != "nav-failed" || ev.Actor != 1 || ev.Seq != 17 || ev.Target != 0 || step < navCooldown {
				t.Fatalf("unexpected failure: step %d, %+v", step, ev)
			}
			return
		}
	}
	t.Fatal("changing topology kept the planner occupied indefinitely")
}

// Diagnostic only: full Step (movement, history and Snapshot included) during
// a cold 80-seat burst. There is deliberately no wall-clock pass/fail gate.
func BenchmarkNavCrowdedBurst(b *testing.B) {
	var worst time.Duration
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		w, err := NewWorld(Scenario{Players: 80, TraversalCourse: true})
		if err != nil {
			b.Fatal(err)
		}
		for i := range w.seats {
			navTestPlace(w, i+1, Vec3{X: -21 - float64(i), Z: -29})
			goal := Vec3{X: 860, Z: 945}
			if i%2 == 0 {
				goal = sites[0]
			}
			if err := w.Submit(uint64(i+1), Input{Seq: 1, Navigate: true, GoalX: goal.X, GoalZ: goal.Z}); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		for range 120 {
			start := time.Now()
			w.Step()
			worst = max(worst, time.Since(start))
		}
	}
	b.ReportMetric(float64(worst.Nanoseconds())/1e6, "worst-ms/step")
}

func TestNavSharedBudgetAndDeterministicReplay(t *testing.T) {
	const seats = 80
	makeWorld := func() *World {
		w := navTestWorld(t, seats)
		w.scene = sharedTraversalScene()
		for i := 0; i < seats; i++ {
			navTestPlace(w, i+1, Vec3{X: -900 + float64(i), Z: -910})
			goal := Vec3{X: 810 + float64(i), Z: 920}
			if i%2 == 0 {
				goal = sites[2]
			} // closed room vs. cross-map clear ground
			navTestRequest(t, w, uint64(i+1), 1, goal)
		}
		return w
	}
	a, b := makeWorld(), makeWorld()
	saturated, failed := 0, 0
	for step := 0; step < 320; step++ {
		x, y := a.Step(), b.Step()
		ua, lim := a.NavWorkLastStep()
		ub, _ := b.NavWorkLastStep()
		if ua != ub || ua > lim || !reflect.DeepEqual(x, y) {
			t.Fatalf("budget or replay mismatch at step %d, work %d/%d (%d)", step, ua, lim, ub)
		}
		if ua == lim {
			saturated++
		}
		for _, ev := range x.Events {
			if ev.Kind != "nav-failed" || ev.Actor%2 != 1 || ev.Target != 0 || ev.Seq != 1 {
				t.Fatalf("wrong outcome %+v", ev)
			}
			failed++
		}
	}
	t.Logf("80-seat replay: %d steps at full budget, %d closed-room failures, %d open-ground followers; %d walk cells", saturated, failed, seats-failed, len(a.nav.mesh.cells))
	if saturated < 2 || failed != seats/2 {
		t.Fatalf("work not exercised: saturated %d failed %d", saturated, failed)
	}
	for i, e := range a.states[:seats] {
		if (i%2 == 1) != (e.Flags&PlayerNavFollowing != 0) {
			t.Fatalf("starved/misrouted seat %d flags=%x", i+1, e.Flags)
		}
	}
}
