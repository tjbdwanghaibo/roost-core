package fpsarena

import (
	"container/heap"
	"math"
	"slices"
)

const (
	yardSearchBudget  = 256 // heap removals per room per Step, including virtual endpoints
	yardDecisionTicks = 6
	yardAxis          = .86
	yardNPCCount      = battleSeats - battleObservers
)

type YardNavCounters struct {
	Requests   uint64  `json:"requests"`
	Successes  uint64  `json:"successes"`
	Failures   uint64  `json:"failures"`
	Expansions uint64  `json:"expansions"`
	MapReplans uint64  `json:"map_replans"`
	Detours    uint64  `json:"detours"` // successful non-direct paths through graph vertices
	MoveTicks  uint64  `json:"move_ticks"`
	Metres     float64 `json:"metres"` // measured from accepted path input and two successive live poses
}
type YardSeatNavStats struct {
	ID uint64 `json:"id"`
	YardNavCounters
}
type YardNavStats struct {
	YardNavCounters
	Tick              uint64                         `json:"tick"`
	Budget            int                            `json:"budget"`
	LastStep          int                            `json:"last_step"`
	Peak              int                            `json:"peak"`
	DistinctRequested int                            `json:"distinct_requested"`
	DistinctSucceeded int                            `json:"distinct_succeeded"`
	DistinctMoved     int                            `json:"distinct_moved"`
	Seats             [yardNPCCount]YardSeatNavStats `json:"seats"` // ordered ID 3..102, value copy
}

type yardPhase uint8

const (
	yardIdle yardPhase = iota
	yardQueued
	yardSearching
	yardFollowing
	yardArrived
	yardFailed
)

type yardLabel struct {
	id, slot, parent int
	generation       uint64
	g, f             float64
}
type yardOpen []*yardLabel

func (h yardOpen) Len() int { return len(h) }
func (h yardOpen) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.f != b.f {
		return a.f < b.f
	}
	if a.g != b.g {
		return a.g > b.g
	}
	return a.id < b.id
}
func (h yardOpen) Swap(i, j int) { h[i], h[j] = h[j], h[i]; h[i].slot = i; h[j].slot = j }
func (h *yardOpen) Push(x any)   { e := x.(*yardLabel); e.slot = len(*h); *h = append(*h, e) }
func (h *yardOpen) Pop() any {
	old := *h
	n := len(old) - 1
	e := old[n]
	old[n] = nil
	*h = old[:n]
	e.slot = -1
	return e
}

type yardJob struct {
	phase                    yardPhase
	goal, from               Vec3
	rev, lastUse, generation uint64
	labels                   []yardLabel
	open                     yardOpen
	path                     []Vec3
	at                       int
	issued                   Vec3 // steering intent only; Submit still has to accept it
	baseline                 Vec3
	measureTick              uint64
}
type yardNavigator struct {
	g              *yardGraph
	rev            uint64
	obstacles      [2][]navRect
	blocked        []bool
	jobs           [yardNPCCount]yardJob
	active, cursor int
	stats          YardNavStats
}

// DynamicNavStats 返回 owner 当前已完成帧的值快照。逐席数组和总计均为值，
// 后续步进不改旧快照；未提交输入、原地抵墙、死亡/重生的位置变化不算路程。
func (w *World) DynamicNavStats() YardNavStats {
	var s YardNavStats
	if w.yardNav != nil {
		s = w.yardNav.stats
	}
	s.Tick = w.tick
	s.Budget = yardSearchBudget
	for i := range s.Seats {
		s.Seats[i].ID = uint64(i + battleObservers + 1)
		if w.yardNav != nil {
			w.yardNav.measure(w, i, w.tick, &s)
		}
	}
	return s
}

func (n *yardNavigator) measure(w *World, i int, tick uint64, s *YardNavStats) {
	j := &n.jobs[i]
	if tick == 0 || j.measureTick != tick {
		return
	}
	e := w.states[i+battleObservers]
	if e.HP <= 0 || e.Pos.Y != j.baseline.Y {
		return
	}
	d := yardDist(j.baseline, e.Pos)
	if d < 1e-8 || d > yardAxis*moveSpeed/SimHz+1e-7 {
		return
	}
	a := &s.Seats[i]
	if a.MoveTicks == 0 {
		s.DistinctMoved++
	}
	a.MoveTicks++
	a.Metres += d
	s.MoveTicks++
	s.Metres += d
}

func (n *yardNavigator) request(i int, goal Vec3, rev uint64, changed bool) {
	j := &n.jobs[i]
	a := &n.stats.Seats[i]
	if j.phase == yardIdle {
		n.active++
	}
	if a.Requests == 0 {
		n.stats.DistinctRequested++
	}
	a.Requests++
	n.stats.Requests++
	if changed {
		a.MapReplans++
		n.stats.MapReplans++
	}
	j.phase, j.rev, j.goal, j.issued = yardQueued, rev, goal, Vec3{}
}

// DynamicSteer 只给出世界轴输入，绝不移动/传送实体。每六步取一次，现有 Submit、
// 水平碰撞和重力仍是唯一移动权威；没有路径、异层、刚请求或已到达时返回零。
func (w *World) DynamicSteer(id uint64, goal Vec3) (x, z float64) {
	if w.dynamic == nil || id <= battleObservers || id > battleSeats || !yardBounds.contains(goal) || yardLayer(goal.Y) < 0 {
		return 0, 0
	}
	e := w.states[id-1]
	if e.HP <= 0 || e.Flags&PlayerAirborne != 0 {
		return 0, 0
	}
	if w.yardNav == nil {
		w.yardNav = &yardNavigator{}
	}
	n := w.yardNav
	i := int(id) - battleObservers - 1
	j := &n.jobs[i]
	j.lastUse = w.tick
	rev := w.DynamicRevision()
	changed := j.phase != yardIdle && j.rev != rev
	if j.phase == yardIdle || j.goal != goal || changed {
		n.request(i, goal, rev, changed)
		return 0, 0
	}
	if j.phase != yardFollowing {
		return 0, 0
	}
	for j.at < len(j.path) {
		p := j.path[j.at]
		dx, dz := p.X-e.Pos.X, p.Z-e.Pos.Z
		d := math.Hypot(dx, dz)
		if !n.clear(e.Pos, p) {
			n.request(i, goal, rev, false)
			return 0, 0
		}
		if d < 1e-6 {
			j.at++
			continue
		}
		scale := min(yardAxis/d, float64(SimHz)/(yardDecisionTicks*moveSpeed))
		j.issued = Vec3{X: dx * scale, Z: dz * scale}
		return j.issued.X, j.issued.Z
	}
	j.phase, j.issued = yardArrived, Vec3{}
	return 0, 0
}

func (n *yardNavigator) syncWorld(w *World) {
	if n.g != nil && n.rev == w.DynamicRevision() {
		return
	}
	if n.g == nil {
		n.g = buildYardGraph(w.scene)
		n.blocked = make([]bool, len(n.g.edges))
	}
	n.rev = w.DynamicRevision()
	for i := range n.obstacles {
		n.obstacles[i] = n.obstacles[i][:0]
	}
	for _, e := range w.states[len(w.seats):] {
		if b, on := shape(e); on {
			yardAddObstacle(&n.obstacles, b)
		}
	}
	for i, e := range n.g.edges {
		a, b := n.g.nodes[e.a].pos, n.g.nodes[e.b].pos
		n.blocked[i] = !yardClear(n.obstacles[yardLayer(a.Y)], a, b)
	}
}
func (n *yardNavigator) clear(a, b Vec3) bool {
	return n.g.clear(a, b) && yardClear(n.obstacles[yardLayer(a.Y)], a, b)
}

func (n *yardNavigator) advance(w *World) {
	n.stats.LastStep = 0
	if n.active == 0 {
		return
	}
	n.syncWorld(w)
	var ready [yardNPCCount]int
	count := 0
	for k := 0; k < yardNPCCount; k++ {
		i := (n.cursor + k) % yardNPCCount
		j := &n.jobs[i]
		if j.phase == yardIdle {
			continue
		}
		n.measure(w, i, w.tick-1, &n.stats)
		j.measureTick = 0
		e, s := &w.states[i+battleObservers], &w.seats[i+battleObservers]
		if e.HP <= 0 || w.tick-j.lastUse > intentTicks || e.Flags&PlayerAirborne != 0 {
			j.phase, j.issued = yardIdle, Vec3{}
			n.active--
			continue
		}
		if j.rev != n.rev && j.phase != yardArrived {
			// Do not let an old six-tick command continue into a newly changed
			// path. Unrelated manual input is not owned by this planner.
			if j.issued != (Vec3{}) && j.issued == s.move {
				s.move = Vec3{}
			}
			n.request(i, j.goal, n.rev, true)
		}
		switch j.phase {
		case yardQueued, yardSearching:
			ready[count] = i
			count++
		case yardFollowing:
			if j.issued != (Vec3{}) && j.issued == s.move && w.tick <= s.validUntil {
				j.baseline, j.measureTick = e.Pos, w.tick
			}
		}
	}
	// Fair queue: one heap removal per ready seat per round. Open heap,
	// tentative g-costs and parents live on the job across Step boundaries.
	for count > 0 && n.stats.LastStep < yardSearchBudget {
		keep := 0
		for k := 0; k < count; k++ {
			i := ready[k]
			if n.stats.LastStep < yardSearchBudget {
				n.cursor = (i + 1) % yardNPCCount
				n.stats.LastStep++
				n.stats.Expansions++
				n.stats.Seats[i].Expansions++
				n.expand(w, i)
			}
			if n.jobs[i].phase == yardSearching || n.jobs[i].phase == yardQueued {
				ready[keep] = i
				keep++
			}
		}
		count = keep
	}
	n.stats.Peak = max(n.stats.Peak, n.stats.LastStep)
}

func (j *yardJob) relax(id, parent int, cost, h float64) {
	e := &j.labels[id]
	if e.generation == j.generation {
		if e.slot < 0 || cost >= e.g {
			return
		}
		e.g, e.f, e.parent = cost, cost+h, parent
		heap.Fix(&j.open, e.slot)
		return
	}
	*e = yardLabel{id: id, parent: parent, generation: j.generation, g: cost, f: cost + h}
	heap.Push(&j.open, e)
}
func (n *yardNavigator) finish(i int, found bool) {
	j := &n.jobs[i]
	a := &n.stats.Seats[i]
	if !found {
		j.phase = yardFailed
		a.Failures++
		n.stats.Failures++
		return
	}
	j.phase, j.at = yardFollowing, 0
	j.path = append(j.path[:0], j.goal)
	start := len(n.g.nodes)
	for u := j.labels[start+1].parent; u != start; u = j.labels[u].parent {
		j.path = append(j.path, n.g.nodes[u].pos)
	}
	slices.Reverse(j.path)
	if len(j.path) > 1 {
		a.Detours++
		n.stats.Detours++
	}
	if a.Successes == 0 {
		n.stats.DistinctSucceeded++
	}
	a.Successes++
	n.stats.Successes++
}
func (n *yardNavigator) expand(w *World, i int) {
	j := &n.jobs[i]
	start := len(n.g.nodes)
	end := start + 1
	if j.phase == yardQueued {
		j.from = w.states[i+battleObservers].Pos
		j.generation++
		j.phase = yardSearching
		if len(j.labels) == 0 {
			j.labels = make([]yardLabel, end+1)
		}
		j.open = j.open[:0]
		j.relax(start, -1, 0, yardDist(j.from, j.goal))
	}
	u := heap.Pop(&j.open).(*yardLabel)
	switch u.id {
	case end:
		n.finish(i, true)
		return
	case start:
		if j.from.Y == j.goal.Y && n.clear(j.goal, j.goal) {
			if n.clear(j.from, j.goal) {
				// Euclidean distance is both cost and lower bound: no graph
				// detour could improve this actual swept, supported direct edge.
				j.relax(end, start, yardDist(j.from, j.goal), 0)
			} else {
				for id := range n.g.nodes {
					p := n.g.nodes[id].pos
					if p.Y != j.from.Y {
						continue
					}
					if d := yardDist(j.from, p); d <= yardJoinRange && n.clear(j.from, p) {
						j.relax(id, start, d, yardDist(p, j.goal))
					}
				}
			}
		}
	default:
		node := &n.g.nodes[u.id]
		if d := yardDist(node.pos, j.goal); d <= yardJoinRange && n.clear(node.pos, j.goal) {
			j.relax(end, u.id, u.g+d, 0)
		}
		for _, link := range node.links {
			if !n.blocked[link.edge] {
				j.relax(link.to, u.id, u.g+link.metres, yardDist(n.g.nodes[link.to].pos, j.goal))
			}
		}
	}
	if len(j.open) == 0 {
		n.finish(i, false)
	}
}
