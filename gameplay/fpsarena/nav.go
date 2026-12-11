package fpsarena

import "math"

const (
	navStepBudget     = 2048
	navCooldown       = SimHz / 2
	navPendingTimeout = 10 * SimHz
	navMaxProps       = 256 // production layout has 3*8 persistent props (not players or bolts)
	navFlags          = PlayerNavFollowing | PlayerNavPending | PlayerNavFailed
)

type navStage uint8

const (
	navIdle navStage = iota
	navLocate
	navDirect
	navSearch
	navRoute
	navFollow
)

// One bounded, reusable per-seat scratch. BFS uses a sparse-set membership
// test against the live prefix of queue. Beginning another search is O(1),
// with neither a whole-grid clear nor a generation-counter wraparound.
const navPage = 32

type navEntry struct {
	queue, slot, parent uint16
	way                 Vec3
}

type navScratch [navCellCap / navPage]*[navPage]navEntry

// First use allocates a small page, never a whole 1024-cell workspace per
// seat in the same tick. Subsequent searches retain and reuse those pages.
func (s *navScratch) entry(index int) *navEntry {
	p := &s[index/navPage]
	if *p == nil {
		*p = new([navPage]navEntry)
	}
	return &(*p)[index%navPage]
}

type navJob struct {
	stage                           navStage
	seq                             uint32
	goal, from, expected            Vec3
	checkStep                       bool
	nextCmd, pendingSince, revision uint64
	start, end, index               int
	head, tail, edge                int
	ways, at, stuck, replans        int
	scratch                         *navScratch
}

type navCollider struct {
	b  box
	on bool
}
type navSystem struct {
	mesh                 navMesh
	jobs                 [maxPlayers]navJob
	props                []navCollider
	active, cursor, work int
}

// NavWorkLastStep returns deterministic work from the last Step, not a timer
// or a per-player allowance. One unit is one seat/prop poll (including one
// steering update), one mesh build primitive (see navMesh.buildOne), or one
// planner microstep: one cell/segment-obstacle/edge/waypoint or queue/phase
// operation. Boundary and terrain work per primitive is constant on this map.
// Input does O(1) bookkeeping only. Call on the serialized world owner.
func (w *World) NavWorkLastStep() (used, limit int) { return w.nav.work, navStepBudget }

func (w *World) navCanAccept(seat uint64, in Input) bool {
	if !in.Navigate {
		return true
	}
	if seat == 0 || seat > uint64(len(w.seats)) {
		return false
	}
	g := Vec3{X: in.GoalX, Z: in.GoalZ}
	j := &w.nav.jobs[seat-1]
	// Comparisons in contains reject NaNs and infinities. An in-bounds but
	// physically unreachable destination completes with a private failure.
	return navBounds.contains(g) && w.tick >= j.nextCmd && (j.stage == navIdle || (j.stage == navFollow && g != j.goal))
}

func (w *World) navCancel(seat uint64) {
	if seat == 0 || seat > uint64(len(w.seats)) {
		return
	}
	i := int(seat - 1)
	j := &w.nav.jobs[i]
	if j.stage != navIdle {
		w.nav.active--
		w.seats[i].move, w.seats[i].validUntil = Vec3{}, 0
	}
	*j = navJob{scratch: j.scratch}
	w.states[i].Flags &^= navFlags
}

func (w *World) navInput(seat uint64, in Input) {
	i := int(seat - 1)
	j := &w.nav.jobs[i]
	if in.MoveX != 0 || in.MoveZ != 0 {
		// Submit owns the new normalized manual intent. Preserve it and the
		// cooldown (cancel/reissue must not bypass the submission gate).
		next, m, until := j.nextCmd, w.seats[i].move, w.seats[i].validUntil
		w.navCancel(seat)
		j.nextCmd, w.seats[i].move, w.seats[i].validUntil = next, m, until
		return
	}
	if !in.Navigate {
		return
	}
	if j.stage == navIdle {
		w.nav.active++
	}
	*j = navJob{stage: navDirect, seq: in.Seq, goal: Vec3{X: in.GoalX, Z: in.GoalZ}, scratch: j.scratch, nextCmd: w.tick + navCooldown}
	w.navRestart(i)
}

func (w *World) navRestart(i int) {
	j := &w.nav.jobs[i]
	j.stage, j.start, j.end, j.index = navDirect, -1, -1, 0
	j.head, j.tail, j.edge, j.ways, j.at, j.stuck = 0, 0, 0, 0, 0, 0
	j.from, j.checkStep = w.states[i].Pos, false
	j.pendingSince, j.revision = w.tick, w.nav.mesh.rev
	w.seats[i].move, w.seats[i].validUntil = Vec3{}, 0
	w.states[i].Flags = w.states[i].Flags&^navFlags | PlayerNavPending
}

func (w *World) navDone(i int, ok bool) {
	j := &w.nav.jobs[i]
	j.stage = navIdle
	w.nav.active--
	w.states[i].Flags &^= navFlags
	w.seats[i].move, w.seats[i].validUntil = Vec3{}, 0
	kind := "nav-arrived"
	if !ok {
		w.states[i].Flags |= PlayerNavFailed
		kind = "nav-failed"
	}
	w.emit(uint64(i+1), 0, j.seq, kind)
}

// Check authoritative footprints only while a plan is needed. A follower owns
// its waypoints, not pointers into this mesh. An unrelated door opening will
// not cancel every cross-station walk. A newly blocked follower cannot pass
// the real walk collision check and requests a fresh path after a short stall.
func (w *World) navSyncProps() bool {
	n := &w.nav
	props := w.states[len(w.seats):]
	if len(props) > navMaxProps {
		return false
	}
	changed := len(n.props) != len(props)
	if changed {
		n.props = make([]navCollider, len(props))
	}
	for i, p := range props {
		n.work++
		b, on := shape(p)
		c := navCollider{b, on}
		if c != n.props[i] {
			n.props[i] = c
			changed = true
		}
	}
	if changed {
		n.mesh.invalidate()
	}
	return true
}

func (w *World) navTick() {
	n := &w.nav
	n.work = 0
	if n.active == 0 {
		return
	}
	var pending [maxPlayers]int
	count := 0
	for k := 0; k < len(w.seats); k++ {
		i := (n.cursor + k) % len(w.seats)
		n.work++
		j := &n.jobs[i]
		if j.stage == navIdle {
			continue
		}
		if w.states[i].HP <= 0 {
			w.navCancel(uint64(i + 1))
			continue
		}
		if w.states[i].Flags&PlayerAirborne != 0 {
			j.checkStep = false
			w.seats[i].move, w.seats[i].validUntil = Vec3{}, 0
			continue
		}
		if j.stage == navFollow {
			w.navSteer(i)
		}
		if j.stage == navIdle || j.stage == navFollow {
			continue
		}
		if w.tick-j.pendingSince > navPendingTimeout {
			w.navDone(i, false)
			continue
		}
		pending[count] = i
		count++
	}
	if count == 0 {
		return
	}
	if !w.navSyncProps() {
		for _, i := range pending[:count] {
			n.work++
			w.navDone(i, false)
		}
		return
	}
	// All seats need the list of solids, but only obstructed routes need the
	// free-space decomposition. Do not delay a clear 2 km chord behind a
	// cold all-pairs portal build. Both paths use the same remaining tokens.
	for n.work < navStepBudget && n.mesh.stage <= navProps {
		n.work++
		n.mesh.buildOne(w)
	}
	if n.mesh.stage <= navProps {
		return
	}
	// Round-robin across (not per) seats. On exhaustion the next tick starts
	// after the last serviced seat; a long blocked query cannot monopolize it.
	for k := 0; count > 0 && n.work < navStepBudget; {
		i := pending[k]
		n.cursor = (i + 1) % len(w.seats)
		n.work++
		j := &n.jobs[i]
		switch {
		case j.stage == navDirect || j.revision != n.mesh.rev || n.mesh.stage == navReady:
			w.navPlanOne(i)
		case n.mesh.stage == navOverflow:
			w.navDone(i, false)
		default:
			n.mesh.buildOne(w)
		}
		switch n.jobs[i].stage {
		case navIdle, navFollow:
			count--
			pending[k] = pending[count]
		default:
			k++
		}
		if k >= count {
			k = 0
		}
	}
}

func (w *World) navFollowReady(i int) {
	j := &w.nav.jobs[i]
	j.stage, j.at, j.checkStep = navFollow, 0, false
	w.states[i].Flags = w.states[i].Flags&^navFlags | PlayerNavFollowing
}

func (w *World) navPlanOne(i int) {
	m, j := &w.nav.mesh, &w.nav.jobs[i]
	if j.revision != m.rev || j.from.X != w.states[i].Pos.X || j.from.Z != w.states[i].Pos.Z {
		// Do not let repeated topology changes extend the pending deadline.
		since := j.pendingSince
		w.navRestart(i)
		j.pendingSince = since
		return
	}
	switch j.stage {
	case navLocate:
		if j.index == len(m.cells) {
			w.navDone(i, false)
			return
		}
		r := m.cells[j.index].navRect
		if j.start < 0 && r.contains(j.from) {
			j.start = j.index
		}
		if j.end < 0 && r.contains(j.goal) {
			j.end = j.index
		}
		j.index++
		if j.start >= 0 && j.end >= 0 {
			if j.start == j.end {
				// Axis-split movement stays inside this one convex rectangle.
				w.navFollowReady(i)
				return
			}
			if j.scratch == nil {
				j.scratch = new(navScratch)
			}
			s := j.scratch
			j.stage, j.head, j.tail = navSearch, 0, 1
			s.entry(0).queue, s.entry(j.end).slot = uint16(j.end), 0
			j.edge = m.cells[j.end].first
		}
	case navDirect:
		if j.index == len(m.obs) {
			w.navFollowReady(i)
			return
		}
		blocked := m.obs[j.index].cuts(j.from, j.goal)
		j.index++
		if blocked {
			j.stage, j.index = navLocate, 0
		}
	case navSearch:
		s := j.scratch
		if j.edge == 0 {
			j.head++
			if j.head == j.tail {
				w.navDone(i, false)
				return
			}
			j.edge = m.cells[s.entry(j.head).queue].first
			return
		}
		link := m.links[j.edge-1]
		j.edge = link.next
		k := link.to
		node := s.entry(k)
		slot := int(node.slot)
		if slot < j.tail && int(s.entry(slot).queue) == k {
			return
		}
		node.slot, s.entry(j.tail).queue, node.parent = uint16(j.tail), uint16(k), s.entry(j.head).queue
		j.tail++
		if k == j.start {
			j.stage, j.index = navRoute, k
		}
	case navRoute:
		s := j.scratch
		if j.index == j.end {
			w.navFollowReady(i)
			return
		}
		p := j.from
		if j.ways > 0 {
			p = s.entry(j.ways - 1).way
		}
		k := int(s.entry(j.index).parent)
		s.entry(j.ways).way = navCrossing(m.cells[j.index].navRect, m.cells[k].navRect, p, j.goal)
		j.index = k
		j.ways++
	}
}

func (w *World) navSteer(i int) {
	j, e, s := &w.nav.jobs[i], &w.states[i], &w.seats[i]
	target := j.goal
	if j.at < j.ways {
		target = j.scratch.entry(j.at).way
	}
	dx, dz := target.X-e.Pos.X, target.Z-e.Pos.Z
	d := math.Hypot(dx, dz)
	if d <= 1e-8 {
		if j.at == j.ways {
			w.navDone(i, true)
			return
		}
		j.at++
		j.stuck, j.checkStep = 0, false
		s.move, s.validUntil = Vec3{}, 0
	} else {
		// Compare the authoritative step to the requested displacement. Wall
		// sliding on just one axis is an obstruction too, even if the other
		// axis keeps moving asymptotically toward the original waypoint.
		if j.checkStep && (math.Abs(e.Pos.X-j.expected.X) > 1e-7 || math.Abs(e.Pos.Z-j.expected.Z) > 1e-7) {
			j.stuck++
		} else {
			j.stuck = 0
		}
		if j.stuck >= 2 {
			if j.replans >= 3 {
				w.navDone(i, false)
				return
			}
			j.replans++
			w.navRestart(i)
			return
		}
		v := 1 / max(d, moveSpeed/SimHz)
		s.move, s.validUntil = Vec3{X: dx * v, Z: dz * v}, w.tick
		j.expected, j.checkStep = add(e.Pos, mul(s.move, moveSpeed/SimHz)), true
	}
}
