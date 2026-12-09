package fpsarena

import (
	"errors"
	"math"
	"sort"
	"sync"
)

type Scenario struct {
	Players   int
	Layout    string
	Epoch     uint64
	TraceMode string
}

const (
	maxPlayers      = 128
	lagTicks        = 12 // 200 ms at 60 Hz
	intentTicks     = 12
	cooldownTicks   = 6
	perTickInputs   = 4
	sequenceWindow  = 4096
	moveSpeed       = 6.0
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
	validUntil, nextAction uint64
	action                 Input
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
	scene       *scene
	seats       []seatState
	states      []Entity     // ascending ID: seats, then persistent props
	bolts       []projectile // increasing IDs; deletion is stable
	nextBolt    uint64
	history     [lagTicks + 1]historic
	sampled     []Entity
	events      []Event
	hotUntil    map[Pair]uint64
}

func NewWorld(cfg Scenario) (*World, error) {
	if cfg.Players < 1 || cfg.Players > maxPlayers || (cfg.Layout != "" && cfg.Layout != "spread" && cfg.Layout != "hotspot") || (cfg.TraceMode != "" && cfg.TraceMode != "proxy" && cfg.TraceMode != "mesh") {
		return nil, errScenario
	}
	if cfg.Epoch == 0 {
		cfg.Epoch = 1
	}
	n := cfg.Players
	w := &World{epoch: cfg.Epoch, mesh: cfg.TraceMode == "mesh", scene: sharedScene(), seats: make([]seatState, n), nextBolt: 10000, hotUntil: make(map[Pair]uint64)}
	groups := (n + 15) / 16
	if cfg.Layout == "hotspot" {
		groups = 1
	}
	for g := 0; g < groups; g++ {
		size := n / groups
		if g < n%groups {
			size++
		}
		for i := 0; i < size; i++ {
			p := spreadSpawn(g, i)
			if cfg.Layout == "hotspot" {
				p = hotSpawn(i, n)
			}
			p.Y = w.scene.ground(p.X, p.Z)
			w.states = append(w.states, Entity{ID: uint64(len(w.states) + 1), Kind: Player, Pos: p, HP: 100})
		}
	}
	// 环境按固定 site 顺序实例化；布局改变玩家密度，绝不改变地图或道具基数。
	for g := range sites {
		w.states = append(w.states, roomProps(g)...)
	}
	w.record()
	return w, nil
}
func validAxis(v float64) bool { return v >= -1 && v <= 1 } // also rejects NaN and infinities
// MoveX/Z are normalized world axes, not a displacement. The latest accepted
// movement is held for at most 12 steps; send zeros to stop. One sequence stream
// per authenticated seat and epoch; no wrap within an epoch. Duplicate last seq is an idempotent no-op.
func (w *World) Submit(seat uint64, in Input) error {
	if seat == 0 || seat > uint64(len(w.seats)) || in.Seq == 0 || !validAxis(in.MoveX) || !validAxis(in.MoveZ) || !validAxis(in.Aim.X) || !validAxis(in.Aim.Y) || !validAxis(in.Aim.Z) {
		return errInput
	}
	if in.Action != "" && in.Action != "fire" && in.Action != "bolt" && in.Action != "use" {
		return errInput
	}
	if in.Action != "" && dot(in.Aim, in.Aim) < 1e-12 {
		return errInput
	}
	s := &w.seats[seat-1]
	if in.Seq == s.seq {
		return nil
	}
	if in.Seq < s.seq || in.Seq-s.seq > sequenceWindow {
		return errSequence
	}
	// An action accepted now runs on tick+1. Validate before mutating any intent or sequence.
	if in.SeenTick > w.tick || (in.SeenTick != 0 && w.tick+1-in.SeenTick > lagTicks) {
		return errTime
	}
	if s.submissions >= perTickInputs || (in.Action != "" && (s.action.Action != "" || w.tick+1 < s.nextAction || (in.Action == "bolt" && s.bolts >= maxBoltsPerSeat))) {
		return errRate
	}
	m := Vec3{X: in.MoveX, Z: in.MoveZ}
	if d := dot(m, m); d > 1 {
		m = mul(m, 1/math.Sqrt(d))
	}
	s.move = m
	s.validUntil = w.tick + intentTicks
	s.seq = in.Seq
	s.submissions++
	if in.Action != "" {
		in.Aim = mul(in.Aim, 1/math.Sqrt(dot(in.Aim, in.Aim)))
		s.action = in
		s.nextAction = w.tick + 1 + cooldownTicks
	}
	return nil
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
	p := add(e.Pos, d)
	p.X = max(-mapHalf+0.32, min(mapHalf-0.32, p.X))
	p.Z = max(-mapHalf+0.32, min(mapHalf-0.32, p.Z))
	p.Y = w.scene.ground(p.X, p.Z)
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
	case Glass:
		if e.HP > 0 {
			e.HP = 0
			e.Flags |= 1
			w.emit(actor, e.ID, seq, "shatter")
			return
		}
	case Player:
		if e.HP > 0 {
			e.HP = max(int16(0), e.HP-20)
			if e.HP == 0 {
				e.Vel = Vec3{}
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
	leaf, _ := shape(next)
	for _, p := range w.states[:len(w.seats)] {
		if b, on := shape(p); on && leaf.overlaps(b) {
			return false
		}
	}
	*e = next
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
	switch in.Action {
	case "fire":
		w.impact(actor, in.Seq, w.scene.trace(o, mul(in.Aim, 160), view, actor, w.mesh))
	case "use":
		h := w.scene.trace(o, mul(in.Aim, 3.5), view, actor, w.mesh)
		if h.kind == Door && w.toggle(w.entity(h.id)) {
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
		h := w.scene.trace(p.entity.Pos, d, w.states, p.actor, w.mesh)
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
	for k, t := range w.hotUntil {
		if w.tick >= t {
			delete(w.hotUntil, k)
		}
	}
	for i := range w.seats {
		s := &w.seats[i]
		e := &w.states[i]
		old := e.Pos
		if e.HP > 0 && w.tick <= s.validUntil {
			d := mul(s.move, moveSpeed/SimHz)
			if d.X != 0 {
				w.walk(e, Vec3{X: d.X})
			}
			if d.Z != 0 {
				w.walk(e, Vec3{Z: d.Z})
			}
		}
		e.Vel = mul(sub(e.Pos, old), SimHz)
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
