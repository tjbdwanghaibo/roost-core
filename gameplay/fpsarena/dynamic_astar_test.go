package fpsarena

import (
	"encoding/json"
	"math"
	"testing"
)

func astarWorld(t *testing.T) *World {
	t.Helper()
	w, err := NewWorld(Scenario{NPCBattle: true, NPCComplex: true, NPCDynamic: true, TraversalCourse: true})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func yardDecision(t *testing.T, w *World, id uint64, goal Vec3) {
	t.Helper()
	x, z := w.DynamicSteer(id, goal)
	if math.Hypot(x, z) > yardAxis+1e-12 {
		t.Fatal("axis budget", x, z)
	}
	if err := w.Submit(id, Input{Seq: w.LastAcceptedSeq(id) + 1, MoveX: x, MoveZ: z}); err != nil {
		t.Fatal(err)
	}
}

type walkEvidence struct {
	metres       float64
	maxExcursion float64
	crossed      bool
}

// Select a goal, not a route. Travel via the actual input stream, movement
// collision, support and gravity. Prove the crossing at the aperture plane
// by interpolation on a pair of consecutive authoritative positions.
func yardDrive(t *testing.T, w *World, id uint64, goal, center Vec3, halfWidth float64) walkEvidence {
	t.Helper()
	var r walkEvidence
	start := w.states[id-1].Pos
	for tick := 0; tick < 1200; tick++ {
		old := w.states[id-1].Pos
		if tick%yardDecisionTicks == 0 {
			yardDecision(t, w, id, goal)
		}
		w.Step()
		e := w.states[id-1]
		p := e.Pos
		step := yardDist(old, p)
		if e.HP <= 0 || p.Y != start.Y || e.Flags&PlayerAirborne != 0 || step > yardAxis*moveSpeed/SimHz+1e-8 {
			t.Fatal("not a continuous supported physical walk", tick, old, e)
		}
		r.metres += step
		r.maxExcursion = max(r.maxExcursion, math.Abs(p.X-center.X))
		if (old.Z < center.Z && p.Z >= center.Z) || (old.Z > center.Z && p.Z <= center.Z) {
			x := old.X + (p.X-old.X)*(center.Z-old.Z)/(p.Z-old.Z)
			if math.Abs(x-center.X) <= halfWidth-navBody.hi.X {
				r.crossed = true
			}
		}
		if yardDist(p, goal) < 1e-6 {
			return r
		}
	}
	s := w.DynamicNavStats()
	t.Fatalf("failed physical arrival %d from %+v to %+v, now %+v; counters %+v", id, start, goal, w.states[id-1], s.Seats[id-battleObservers-1])
	return r
}

func TestDynamicAStarClosedDetoursAndRealOpenCrossings(t *testing.T) {
	for _, name := range []string{"door", "wall"} {
		t.Run(name, func(t *testing.T) {
			w := astarWorld(t)
			const id uint64 = 60
			center, half := DynamicDoorClosed(), DynamicDoorHalfSize(false).X
			if name == "wall" {
				center, half = DynamicWallCenter(), DynamicWallHalfSize().X
			}
			center.Y = 0
			a, b := add(center, Vec3{Z: -2.4}), add(center, Vec3{Z: 3.2})
			if name == "door" {
				b.Z += 1.6
			}
			w.states[id-1].Pos = a
			closed := yardDrive(t, w, id, b, center, half)
			if closed.crossed || closed.maxExcursion < half || closed.metres < yardDist(a, b)+1 {
				t.Fatal("not a closed-aperture detour", closed)
			}
			if s := w.DynamicNavStats(); s.Detours == 0 || s.Successes != 1 || s.DistinctMoved != 1 || math.Abs(s.Metres-closed.metres) > 1e-6 {
				t.Fatal("invented or missing traversal", s.Seats[id-battleObservers-1], closed)
			}
			// Start a closed return plan. Change the authority while that plan
			// exists, without changing the seat's goal; it must acquire a shorter one.
			yardDecision(t, w, id, a)
			w.Step()
			pre := w.DynamicNavStats()
			if name == "door" {
				if !w.toggle(w.entity(DynamicDoorID)) {
					t.Fatal("door refused real clearance")
				}
			} else {
				for k := 0; k < 5; k++ {
					w.impact(DynamicWallOperator, uint32(k+1), hit{ok: true, id: DynamicWallID, kind: Crate})
				}
			}
			open := yardDrive(t, w, id, a, center, half)
			if !open.crossed || math.Abs(open.metres-yardDist(a, b)) > 1e-5 || open.maxExcursion > .001 {
				t.Error("not the actual open centre lane", open)
			}
			post := w.DynamicNavStats()
			if post.Successes <= pre.Successes || post.MapReplans <= pre.MapReplans || post.DistinctRequested != 1 || post.Peak > post.Budget {
				t.Fatal("no real revision replan", pre.Seats[id-battleObservers-1], post.Seats[id-battleObservers-1])
			}
			if math.Abs(post.Metres-closed.metres-open.metres) > 1e-6 || pre.Metres != closed.metres {
				t.Fatal("snapshots are not independent and exact", pre.Metres, post.Metres, closed, open)
			}
			t.Logf("closed %.2f m (around), open %.2f m (across); %d expansions, %d map replans", closed.metres, open.metres, post.Expansions, post.MapReplans)
		})
	}
}

func TestDynamicAStarOverUnderClearanceAndGap(t *testing.T) {
	w := astarWorld(t)
	const high, low = uint64(90), uint64(70)
	w.states[high-1].Pos = yardPoint(-14, yardDeck, 0)
	w.states[low-1].Pos = yardPoint(-10, 0, -4)
	// Concurrent over/under pair; goal attachment on either side of the same crossing.
	hg, lg := yardPoint(14, yardDeck, 0), yardPoint(-10, 0, 4)
	for tick := 0; tick < 400; tick++ {
		if tick%6 == 0 {
			yardDecision(t, w, high, hg)
			yardDecision(t, w, low, lg)
		}
		w.Step()
		if w.states[high-1].Pos.Y != yardDeck || w.states[low-1].Pos.Y != 0 {
			t.Fatal("lost assigned floor")
		}
	}
	if yardDist(w.states[high-1].Pos, hg) > 1e-6 || yardDist(w.states[low-1].Pos, lg) > 1e-6 {
		t.Fatal("missed actual crossing goals")
	}
	n := w.yardNav
	// Upper shortcut across an open gap: both endpoints supported, chord NOT.
	far := yardPoint(-25, yardDeck, -18)
	if n.clear(hg, far) || !n.clear(far, far) {
		t.Fatal("invalid deck chord / top support")
	}
	// Centre ray skirts this stack. Standing body's edge cannot clip its corner.
	if n.clear(yardPoint(-3, 0, -.52), yardPoint(3, 0, -.52)) {
		t.Fatal("used a centre ray instead of a full-body sweep")
	}
	walked := yardDrive(t, w, high, far, Vec3{}, 1)
	if walked.metres < yardDist(hg, far)+1 {
		t.Fatal("walked midair", walked)
	}
	before := w.DynamicNavStats()
	yardDecision(t, w, high, yardPoint(-25, 0, -18))
	for i := 0; i < 12; i++ {
		w.Step()
	}
	after := w.DynamicNavStats()
	if after.Failures != before.Failures+1 || w.states[high-1].Pos != far && yardDist(w.states[high-1].Pos, far) > 1e-6 || w.states[high-1].Pos.Y != yardDeck {
		t.Fatal("accepted cross-floor walk without an ascent", after.Seats[high-battleObservers-1])
	}
}

func TestDynamicAStarRoomBudgetBirthAndIdle(t *testing.T) {
	legacy := switchWorld(t, false)
	legacy.DynamicSteer(3, yardPoint(7, 0, 2))
	legacy.Step()
	if legacy.yardNav != nil || legacy.DynamicNavStats().Requests != 0 {
		t.Fatal("legacy allocated dynamic planner")
	}
	w := astarWorld(t)
	for i := 0; i < 5; i++ {
		w.Step()
	}
	if w.yardNav != nil {
		t.Fatal("allocated while idle")
	}
	var goals [yardNPCCount]Vec3
	for i := range goals {
		e := w.states[i+battleObservers]
		goals[i] = yardPoint(math.Copysign(26, -e.Pos.X), e.Pos.Y, -19)
	}
	var partial bool
	for tick := 0; tick < 120; tick++ {
		if tick%6 == 0 {
			for i, g := range goals {
				w.DynamicSteer(uint64(i+battleObservers+1), g)
			}
		} // NO submitted inputs
		w.Step()
		s := w.DynamicNavStats()
		if s.LastStep > yardSearchBudget || s.Peak > 2048 {
			t.Fatal("per-room budget exceeded", s.LastStep)
		}
		if s.LastStep == s.Budget && s.Successes+s.Failures < s.Requests {
			partial = true
		}
		if s.Successes+s.Failures == yardNPCCount {
			break
		}
	}
	s := w.DynamicNavStats()
	if !partial || s.Requests != yardNPCCount || s.Successes != yardNPCCount || s.DistinctSucceeded != yardNPCCount || s.Metres != 0 || s.MoveTicks != 0 {
		t.Fatalf("not a resumable room-budgeted search or counted unsent intent: %d/%d success/fail; %d peak, %v metres", s.Successes, s.Failures, s.Peak, s.Metres)
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatal(err)
	}
	const id uint64 = 12
	w.states[id-1].HP = 0
	w.battle.respawnAt[id-1] = w.tick + 2
	for i := 0; i < intentTicks+2; i++ {
		w.Step()
	}
	idle := w.DynamicNavStats()
	if w.states[id-1].HP != 100 || idle.Expansions != s.Expansions || idle.LastStep != 0 || idle.Metres != 0 || w.yardNav.active != 0 {
		t.Fatal("idle work or counted respawn")
	}
	yardDecision(t, w, id, goals[id-battleObservers-1])
	w.Step()
	if w.DynamicNavStats().Requests != s.Requests+1 {
		t.Fatal("respawn reused stale path")
	}
	t.Logf("all %d real birth positions joined in %d expansions, peak=%d, no accepted inputs -> %.1f metres", s.DistinctSucceeded, s.Expansions, s.Peak, s.Metres)
}
