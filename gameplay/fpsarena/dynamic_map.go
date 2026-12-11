package fpsarena

import "math"

// The two persistent fixtures follow the eight original stations' 24 props.
// Their state (including a collapsed wall with zero HP) stays in ordinary
// entity replication. No map event, actor-supplied contact or new wire kind.
const (
	DynamicDoorID       uint64 = uint64(propBase + 3*len(sites))
	DynamicWallID       uint64 = DynamicDoorID + 1
	DynamicWallFlag     uint16 = 1 << 12 // Crate only; unflagged crates ignore HP
	DynamicWallMaxHP    int16  = 100
	DynamicDoorOperator uint64 = 3
	DynamicWallOperator uint64 = 4
)

// DynamicDoorClosed and DynamicWallCenter are world-space centres, not feet.
// The door sits across the lane between the east gallery wall and the stack;
// the destructible panel sits between the east court jambs. Neither replaces
// a static face. The neighbouring gallery lane / west mouth remain usable.
func DynamicDoorClosed() Vec3   { return Vec3{19.30, 1.40, -58.12} }
func DynamicWallCenter() Vec3   { return Vec3{7, 1.35, -42} }
func DynamicWallHalfSize() Vec3 { return Vec3{1.95, 1.35, .14} }
func DynamicDoorHalfSize(open bool) Vec3 {
	if open {
		return Vec3{.09, 1.4, .99}
	}
	return Vec3{.99, 1.4, .09}
}

// DynamicControlPad gives the first-life foot position for the two designated
// NPCs. Respawns use the normal safe loop search, not a scripted reset here.
func DynamicControlPad(id uint64) (Vec3, bool) {
	switch id {
	case DynamicDoorOperator:
		return Vec3{19.30, 0, -60.40}, true
	case DynamicWallOperator:
		return Vec3{7, 0, -39.60}, true
	}
	return Vec3{}, false
}

type DynamicStats struct {
	Tick          uint64 `json:"tick"`
	Revision      uint64 `json:"revision"`
	DoorOpens     uint64 `json:"door_opens"`
	DoorCloses    uint64 `json:"door_closes"`
	WallHits      uint64 `json:"wall_hits"`
	WallCollapses uint64 `json:"wall_collapses"`
	DoorOpen      bool   `json:"door_open"`
	WallHP        int16  `json:"wall_hp"`
}

// 模式独占的拓扑版本；只在门真正转位或墙由实变空时递增，普通伤血不失效路径。
func (w *World) DynamicRevision() uint64 {
	if w.dynamic == nil {
		return 0
	}
	return w.dynamic.Revision
}

// DynamicMapStats returns a value snapshot, never a pointer to live counters.
func (w *World) DynamicMapStats() DynamicStats {
	if w.dynamic == nil {
		return DynamicStats{Tick: w.tick}
	}
	s := *w.dynamic
	s.Tick = w.tick
	s.DoorOpen = w.entity(DynamicDoorID).Flags&1 != 0
	s.WallHP = w.entity(DynamicWallID).HP
	return s
}

func (w *World) DynamicFixture(id uint64) (Entity, bool) {
	if w.dynamic == nil || (id != DynamicDoorID && id != DynamicWallID) {
		return Entity{}, false
	}
	return *w.entity(id), true
}

func (w *World) initDynamicMap() {
	w.dynamic = &DynamicStats{Revision: 1}
	w.states = append(w.states, Entity{ID: DynamicDoorID, Kind: Door, Pos: DynamicDoorClosed()},
		Entity{ID: DynamicWallID, Kind: Crate, Pos: DynamicWallCenter(), Flags: DynamicWallFlag, HP: DynamicWallMaxHP})
}

// The movable leaf is 1.98 m from hinge to tip and has thickness .18 m.
// Besides its final pose, reserve the whole swept quarter-turn at body height
// (a conservative skin at the hinge). Dead players and other floors do not
// occupy that volume; a body resting in the pinch point vetoes either turn.
func dynamicDoorSweeps(b box) bool {
	p := DynamicDoorClosed()
	h := DynamicDoorHalfSize(false)
	hx, hz := p.X-h.X, p.Z
	if b.hi.Y <= p.Y-h.Y || b.lo.Y >= p.Y+h.Y || b.hi.X <= hx-h.Z || b.lo.Z >= hz+h.Z {
		return false
	}
	dx := math.Max(0, math.Max(b.lo.X-hx, hx-b.hi.X))
	dz := math.Max(0, math.Max(b.lo.Z-hz, hz-b.hi.Z))
	return dx*dx+dz*dz < 4*h.X*h.X+h.Z*h.Z
}

// Only impact calls this, after the authority's first-contact trace/sweep. A
// stale rewind into a previously intact wall may stop a ray but cannot score
// a second destruction, award damage to a body behind it, or restore HP.
func (w *World) hitDynamicWall(actor uint64, seq uint32, e *Entity) {
	if e.HP <= 0 {
		return
	}
	e.HP = max(int16(0), e.HP-20)
	w.dynamic.WallHits++
	if e.HP == 0 {
		w.dynamic.WallCollapses++
		w.dynamic.Revision++
		w.emit(actor, e.ID, seq, "shatter")
	} else {
		w.emit(actor, e.ID, seq, "hit")
	}
}
