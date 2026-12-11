package fpsarena

import (
	"errors"
	"math"
	"sort"
	"sync"
)

type Scenario struct {
	Imported        *ImportedLevel `json:"-"` // uses the level's roster and collision scene, not Players or the legacy stations
	Players         int
	Layout          string
	Epoch           uint64
	TraceMode       string
	AllowSprint     bool `json:",omitempty"` // opt-in manual movement modifier; never changes route or NPC speeds
	TraversalCourse bool // opt-in fixed outdoor obstacles; legacy scene remains unchanged
	NPCBattle       bool `json:",omitempty"` // fixed roster; ignores Players and spawns in S01
	NPCComplex      bool `json:",omitempty"` // opt-in Switchyard overlay; requires NPCBattle
	NPCDynamic      bool `json:",omitempty"` // opt-in authoritative Switchyard door and wall; requires NPCComplex
}

const (
	maxPlayers      = 128
	lagTicks        = 12 // 200 ms at 60 Hz
	intentTicks     = 12
	cooldownTicks   = 6
	perTickInputs   = 4
	sequenceWindow  = 4096
	moveSpeed       = 6.0
	sprintSpeed     = 9.0
	eyeHeight       = 1.55
	boltSpeed       = 120.0
	boltLifetime    = 90
	maxBoltsPerSeat = 2
)

var (
	errScenario = errors.New("fpsarena: invalid scenario")
	errInput    = errors.New("fpsarena: invalid input or seat")
	errSequence = errors.New("fpsarena: stale or out-of-window sequence")
	errTime     = errors.New("fpsarena: observed tick outside history")
	errRate     = errors.New("fpsarena: tick or action budget exhausted")
	sharedScene = sync.OnceValue(buildScene) // immutable after construction
)

type seatState struct {
	seq                    uint32
	submissions            int
	move                   Vec3
	sprint                 bool // held only with the latest accepted nonzero manual axes
	validUntil, nextAction uint64
	action                 Input
	jump                   bool // an accepted edge for the next step, never a held intent
	bolts                  int
}
type projectile struct {
	entity         Entity
	actor, expires uint64
	seq            uint32
}
type historic struct {
	tick   uint64
	states []Entity
}

// Single owner: Submit/Step/Snapshot are serialized by the caller. Returned
// snapshots own all three slices; mutation by a consumer cannot change authority or history.
type World struct {
	epoch, tick uint64
	mesh        bool
	allowSprint bool
	scene       *scene
	seats       []seatState
	nav         navSystem
	yardNav     *yardNavigator // lazy, only used by opt-in Switchyard A*
	dynamic     *DynamicStats  // per-world; nil outside NPCDynamic
	battle      *npcBattle     // nil in every legacy scenario
	imported    *importedRoom  // nil outside the opt-in imported level
	states      []Entity       // ascending ID: seats, then persistent props
	bolts       []projectile   // increasing IDs; deletion is stable
	nextBolt    uint64
	history     [lagTicks + 1]historic
	sampled     []Entity
	events      []Event
	shotSink    *[]ExecutedShot // only set during the single-owner StepWithShots call
	hotUntil    map[Pair]uint64
}

func NewWorld(cfg Scenario) (*World, error) {
	if (cfg.NPCComplex && !cfg.NPCBattle) || (cfg.NPCDynamic && !cfg.NPCComplex) {
		return nil, errScenario
	}
	limit := maxPlayers
	if cfg.Imported != nil {
		if cfg.NPCBattle || cfg.TraversalCourse || cfg.Imported.scene == nil {
			return nil, errScenario
		}
		cfg.Players, limit = len(cfg.Imported.spawns), ImportedSeats
	} else if cfg.NPCBattle {
		cfg.Players = battleSeats
	}
	if cfg.Players < 1 || cfg.Players > limit || (cfg.Layout != "" && cfg.Layout != "spread" && cfg.Layout != "hotspot") || (cfg.TraceMode != "" && cfg.TraceMode != "proxy" && cfg.TraceMode != "mesh") {
		return nil, errScenario
	}
	if cfg.Epoch == 0 {
		cfg.Epoch = 1
	}
	n := cfg.Players
	w := &World{epoch: cfg.Epoch, mesh: cfg.TraceMode == "mesh", allowSprint: cfg.AllowSprint, seats: make([]seatState, n), nextBolt: 10000, hotUntil: make(map[Pair]uint64)}
	if cfg.Imported != nil {
		w.initImported(cfg.Imported)
		w.record()
		return w, nil
	}
	switch {
	case cfg.NPCComplex && cfg.TraversalCourse:
		w.scene = sharedComplexTraversalScene()
	case cfg.NPCComplex:
		w.scene = sharedComplexScene()
	case cfg.TraversalCourse:
		w.scene = sharedTraversalScene()
	default:
		w.scene = sharedScene()
	}
	w.states = make([]Entity, n, n+3*len(sites))
	// 道具先就位，让新战区的出生占位检查读到实际形状。
	for g := range sites {
		w.states = append(w.states, roomProps(g)...)
	}
	if cfg.NPCDynamic {
		w.initDynamicMap()
	}
	if cfg.NPCBattle {
		w.battle = &npcBattle{complex: cfg.NPCComplex}
		if !w.initNPCBattle() {
			return nil, errScenario
		}
	} else {
		w.initLegacySeats(n, cfg.Layout)
	}
	w.record()
	return w, nil
}

func (w *World) initLegacySeats(n int, layout string) {
	at := 0
	groups := (n + 15) / 16
	if layout == "hotspot" {
		groups = 1
	}
	for g := 0; g < groups; g++ {
		size := n / groups
		if g < n%groups {
			size++
		}
		for i := 0; i < size; i++ {
			p := spreadSpawn(g, i)
			if layout == "hotspot" {
				p = hotSpawn(i, n)
			}
			p.Y = w.scene.ground(p.X, p.Z)
			w.states[at] = Entity{ID: uint64(at + 1), Kind: Player, Pos: p, HP: 100}
			at++
		}
	}
}
func validAxis(v float64) bool { return v >= -1 && v <= 1 } // also rejects NaN and infinities
// MoveX/Z are normalized world axes, not a displacement. The latest accepted
// movement is held for at most 12 steps; send zeros to stop. One sequence stream
// per authenticated seat and epoch; no wrap within an epoch. Duplicate last seq is an idempotent no-op.
func (w *World) Submit(seat uint64, in Input) error {
	_, err := w.SubmitClassified(seat, in)
	return err
}

// SubmitClassified applies Submit's rules exactly once, returning the actual
// outcome alongside the original error (including nil for an idempotent replay).
// Keep short-circuit order: a dead seat with malformed input, for example,
// is not necessarily rejected by a death check.
func (w *World) SubmitClassified(seat uint64, in Input) (InputOutcome, error) {
	if seat == 0 || seat > uint64(len(w.seats)) || in.Seq == 0 || !validAxis(in.MoveX) || !validAxis(in.MoveZ) || !validAxis(in.Aim.X) || !validAxis(in.Aim.Y) || !validAxis(in.Aim.Z) {
		return InputInvalidSeatSeqAxes, errInput
	}
	if in.Sprint {
		if !w.allowSprint || in.Navigate {
			return InputInvalidSprint, errInput
		}
		if w.states[seat-1].HP <= 0 {
			return InputDeadAtApply, errInput
		}
	}
	if in.Navigate {
		// The destination is a player centre; the whole body must fit inside the map.
		switch {
		case w.imported != nil:
			return InputInvalidNavigation, errInput
		case w.states[seat-1].HP <= 0:
			return InputDeadAtApply, errInput
		case in.MoveX != 0 || in.MoveZ != 0 || !navBounds.contains(Vec3{X: in.GoalX, Z: in.GoalZ}):
			return InputInvalidNavigation, errInput
		}
	} else if in.GoalX != 0 || in.GoalZ != 0 {
		return InputUnexpectedGoal, errInput
	}
	if in.Action != "" && in.Action != "fire" && in.Action != "bolt" && in.Action != "use" {
		return InputUnknownAction, errInput
	}
	if in.Action != "" && dot(in.Aim, in.Aim) < 1e-12 {
		return InputEmptyAim, errInput
	}
	s := &w.seats[seat-1]
	if in.Seq == s.seq {
		return InputDuplicate, nil
	}
	if w.battle != nil && seat <= battleObservers && in.Action != "" {
		return InputObserverAction, errInput
	}
	if (w.battle != nil || w.imported != nil) && w.states[seat-1].HP <= 0 {
		return InputDeadAtApply, errInput // cannot queue an input for the next life
	}
	if in.Seq < s.seq {
		return InputStaleSequence, errSequence
	}
	if in.Seq-s.seq > sequenceWindow {
		return InputSequenceAhead, errSequence
	}
	// An action accepted now runs on tick+1. Validate before mutating any intent or sequence.
	if in.SeenTick > w.tick {
		return InputSeenTickFuture, errTime
	}
	if in.SeenTick != 0 && w.tick+1-in.SeenTick > lagTicks {
		return InputSeenTickExpired, errTime
	}
	if s.submissions >= perTickInputs {
		return InputTickBudget, errRate
	}
	if in.Action != "" {
		switch {
		case s.action.Action != "":
			return InputActionPending, errRate
		case w.tick+1 < s.nextAction:
			return InputActionCooldown, errRate
		case in.Action == "bolt" && s.bolts >= maxBoltsPerSeat:
			return InputBoltLimit, errRate
		}
	}
	if !w.navCanAccept(seat, in) {
		return InputNavigationRate, errRate
	}
	m := Vec3{X: in.MoveX, Z: in.MoveZ}
	if d := dot(m, m); d > 1 {
		m = mul(m, 1/math.Sqrt(d))
	}
	s.move = m
	s.sprint = in.Sprint && (m.X != 0 || m.Z != 0)
	s.validUntil = w.tick + intentTicks
	s.seq = in.Seq
	s.submissions++
	s.jump = s.jump || (in.Jump && w.states[seat-1].HP > 0)
	if w.imported == nil {
		w.navInput(seat, in)
	} // imported navigation is supplied by its room owner
	if in.Action != "" {
		in.Aim = mul(in.Aim, 1/math.Sqrt(dot(in.Aim, in.Aim)))
		s.action = in
		s.nextAction = w.tick + 1 + cooldownTicks
	}
	return InputAccepted, nil
}

// CancelSeatTraversal drops jump/navigation and opt-in manual movement on the serialized owner
// (for instance at a seat handoff), not the epoch, accepted sequence, or weapons.
// A jump already in the air is physical state: it must finish under gravity,
// rather than freezing the avatar or teleporting it to the ground.
func (w *World) CancelSeatTraversal(seat uint64) {
	if seat == 0 || seat > uint64(len(w.seats)) {
		return
	}
	s := &w.seats[seat-1]
	s.jump = false
	if w.allowSprint {
		s.move, s.sprint, s.validUntil = Vec3{}, false, 0
	}
	if w.imported == nil {
		w.navCancel(seat)
	}
}

// LastAcceptedSeq is the authenticated seat's accepted input watermark in this world epoch.
// Call on the world owner, just like Submit and Step. Acceptance is not a hit verdict.
func (w *World) LastAcceptedSeq(seat uint64) uint32 {
	if seat == 0 || seat > uint64(len(w.seats)) {
		return 0
	}
	return w.seats[seat-1].seq
}

func (w *World) record() {
	f := &w.history[w.tick%uint64(len(w.history))]
	f.tick = w.tick
	f.states = append(f.states[:0], w.states...)
}
func (w *World) entity(id uint64) *Entity {
	if id > 0 && id <= uint64(len(w.seats)) {
		return &w.states[id-1]
	}
	if id >= propBase && id-propBase < uint64(len(w.states)-len(w.seats)) {
		return &w.states[len(w.seats)+int(id-propBase)]
	}
	return nil
}
func (w *World) walk(e *Entity, d Vec3) {
	if w.imported != nil {
		w.importedWalk(e, d)
		return
	}
	p := add(e.Pos, d)
	p.X = max(-mapHalf+0.32, min(mapHalf-0.32, p.X))
	p.Z = max(-mapHalf+0.32, min(mapHalf-0.32, p.Z))
	floor := w.scene.ground(p.X, p.Z)
	if e.Flags&PlayerAirborne == 0 && e.Pos.Y == w.scene.ground(e.Pos.X, e.Pos.Z) {
		p.Y = floor // legacy slope following, only for feet already on the terrain
	} else {
		p.Y = max(p.Y, floor) // never snap a descending body or a crate rider downwards
	}
	candidate := *e
	candidate.Pos = p
	b, _ := shape(candidate)
	if w.scene.walkBlocked(0, b) {
		return
	}
	for _, ob := range w.states[len(w.seats):] {
		a, on := shape(ob)
		if on && a.overlaps(b) {
			return
		}
	}
	e.Pos = p
}

// 仅从已确认接触生成当事人事件。Actor -> Target 是显式定向授权，不传递给
// Target 的空间订阅者；只有命中另一席位才给该席位反向授权。每步至多 3*players 条。
func (w *World) emit(actor, target uint64, seq uint32, kind string) {
	w.events = append(w.events, Event{Tick: w.tick, Actor: actor, Target: target, Seq: seq, Kind: kind})
	if target == 0 || target == actor {
		return
	}
	w.hotUntil[Pair{actor, target}] = w.tick + lagTicks
	if target <= uint64(len(w.seats)) {
		w.hotUntil[Pair{target, actor}] = w.tick + lagTicks
	}
}
func (w *World) impact(actor uint64, seq uint32, h hit) {
	if !h.ok {
		return // no contact: no event and no authorized pair
	}
	if h.id == 0 {
		w.emit(actor, 0, seq, "blocked")
		return
	}
	e := w.entity(h.id)
	switch e.Kind {
	case Crate:
		if w.dynamic != nil && e.ID == DynamicWallID && e.Flags&DynamicWallFlag != 0 {
			w.hitDynamicWall(actor, seq, e)
			return
		}
	case Glass:
		if e.HP > 0 {
			e.HP = 0
			e.Flags |= 1
			w.emit(actor, e.ID, seq, "shatter")
			return
		}
	case Player:
		if w.battle != nil && (actor <= battleObservers || e.ID <= battleObservers) {
			return // observer immunity in both directions, including at the damage boundary
		}
		if e.HP > 0 {
			e.HP = max(int16(0), e.HP-20)
			if e.HP == 0 {
				e.Vel = Vec3{}
				e.Flags &^= PlayerAirborne
				w.CancelSeatTraversal(e.ID)
				if w.battle != nil {
					w.battle.respawnAt[e.ID-1] = w.tick + battleRespawnTicks
				} else if w.imported != nil {
					w.imported.respawnAt[e.ID-1] = w.tick + importedRespawnTicks
				}
			}
			w.emit(actor, e.ID, seq, "hit")
			return
		}
	}
	w.emit(actor, e.ID, seq, "contact")
}
func (w *World) toggle(e *Entity) bool {
	next := *e
	shift := Vec3{-0.99, 0, -0.99}
	if e.Flags&1 != 0 {
		shift = mul(shift, -1)
	}
	next.Pos = add(next.Pos, shift)
	next.Flags ^= 1
	dynamicDoor := w.dynamic != nil && e.ID == DynamicDoorID
	leaf, _ := shape(next)
	for _, p := range w.states[:len(w.seats)] {
		if b, on := shape(p); on && (leaf.overlaps(b) || (dynamicDoor && dynamicDoorSweeps(b))) {
			return false
		}
	}
	*e = next
	if dynamicDoor {
		w.dynamic.Revision++
		if e.Flags&1 != 0 {
			w.dynamic.DoorOpens++
		} else {
			w.dynamic.DoorCloses++
		}
	}
	return true
}
func (w *World) act(actor uint64, in Input) {
	// Current queries read one frozen post-movement, pre-action view. Historical
	// hitscan queries rewind *all* dynamic collision shapes including shooter together.
	// Door use and new/projected bolt motion always use current authority, never stale client poses.
	view := w.sampled
	if in.Action == "fire" && in.SeenTick != 0 {
		f := &w.history[in.SeenTick%uint64(len(w.history))]
		if f.tick != in.SeenTick {
			return
		}
		view = f.states
	}
	shooter := view[actor-1]
	if shooter.HP <= 0 || w.sampled[actor-1].HP <= 0 {
		return
	}
	o := add(shooter.Pos, Vec3{Y: eyeHeight})
	view = w.combatBodies(view)
	switch in.Action {
	case "fire":
		d := mul(in.Aim, 160)
		h := w.scene.trace(o, d, view, actor, w.mesh)
		if w.shotSink != nil {
			w.collectShot(actor, in.Seq, ShotFire, o, d, h, MaxFireSegment/160)
		}
		w.impact(actor, in.Seq, h)
	case "use":
		if w.dynamic != nil {
			// Earlier uses in this tick may have moved the actual leaf out of reach.
			view = w.combatBodies(w.states)
		}
		h := w.scene.trace(o, mul(in.Aim, 3.5), view, actor, w.mesh)
		if h.kind == Door && w.imported == nil && w.toggle(w.entity(h.id)) {
			w.emit(actor, h.id, in.Seq, "door")
		} else if h.ok && h.id == 0 {
			w.emit(actor, 0, in.Seq, "blocked") // actual static obstruction, actor only
		}
	case "bolt":
		e := Entity{ID: w.nextBolt, Kind: Bolt, Pos: o, Vel: mul(in.Aim, boltSpeed)}
		w.nextBolt++
		w.bolts = append(w.bolts, projectile{e, actor, w.tick + boltLifetime, in.Seq})
		w.seats[actor-1].bolts++
		// Motion replicates normally; merely launching a bolt grants no combat sight.
	}
}
func (w *World) advanceBolts() {
	live := w.bolts[:0]
	for _, p := range w.bolts {
		d := mul(p.entity.Vel, 1.0/SimHz)
		h := w.scene.trace(p.entity.Pos, d, w.combatBodies(w.states), p.actor, w.mesh)
		if w.shotSink != nil && p.expires == w.tick+boltLifetime {
			// Only the actual first sweep, after all actions and earlier bolts; never cast ahead.
			w.collectShot(p.actor, p.seq, ShotBolt, p.entity.Pos, d, h, 1)
		}
		if h.ok {
			w.impact(p.actor, p.seq, h)
		} else if w.tick+1 < p.expires {
			p.entity.Pos = add(p.entity.Pos, d)
			live = append(live, p)
			continue
		}
		w.seats[p.actor-1].bolts--
	}
	w.bolts = live
}
func (w *World) Step() Snapshot {
	w.tick++
	w.events = w.events[:0]
	w.navTick()
	if w.yardNav != nil {
		w.yardNav.advance(w)
	}
	for k, t := range w.hotUntil {
		if w.tick >= t {
			delete(w.hotUntil, k)
		}
	}
	if w.imported != nil && w.imported.boundary != nil {
		w.imported.boundary.moveSeats(w)
	} else {
		for i := range w.seats {
			w.movePlayer(&w.states[i], &w.seats[i])
		}
	}
	w.sampled = append(w.sampled[:0], w.states...)
	for i := range w.seats {
		s := &w.seats[i]
		if s.action.Action != "" {
			w.act(uint64(i+1), s.action)
			s.action = Input{}
		}
		s.submissions = 0
	}
	w.advanceBolts()
	if w.battle != nil {
		w.respawnNPCs()
	} else if w.imported != nil {
		w.respawnImported()
	}
	w.record()
	return w.Snapshot()
}
func (w *World) Snapshot() Snapshot {
	s := Snapshot{Epoch: w.epoch, Tick: w.tick, Entities: make([]Entity, 0, len(w.states)+len(w.bolts)), Events: append([]Event(nil), w.events...)}
	s.Entities = append(s.Entities, w.states...)
	for _, p := range w.bolts {
		s.Entities = append(s.Entities, p.entity)
	}
	if len(w.hotUntil) > 0 {
		s.Hot = make([]Pair, 0, len(w.hotUntil))
		for p := range w.hotUntil {
			s.Hot = append(s.Hot, p)
		}
		sort.Slice(s.Hot, func(i, j int) bool { a, b := s.Hot[i], s.Hot[j]; return a.A < b.A || (a.A == b.A && a.B < b.B) })
	}
	return s
}
