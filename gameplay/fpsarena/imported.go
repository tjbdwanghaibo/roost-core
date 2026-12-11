package fpsarena

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

const (
	ImportedPlayerSeats         = 100
	ImportedSeats               = 200
	ImportedGateID       uint64 = propBase
	importedRespawnTicks        = 2 * SimHz
	importedStep                = .25
)

// ImportedLevel is immutable and can be shared by independent rooms. Gate state
// belongs only to the room's ordinary entity (bit 0 = open), including in rewind.
type ImportedLevel struct {
	scene   *scene
	bounds  box    // horizontal extent of the exported floor, not the padded bake volume
	players int    // first players seats are human, the remaining seats are NPCs
	spawns  []Vec3 // privately owned, immutable feet in contiguous seat-ID order
	// Optional, immutable region-local pads. Nil keeps the legacy respawn policy.
	npcPads *ImportedNPCPads
}

const ImportedPadsPerNPC = 4

type ImportedNPCPads [ImportedSeats - ImportedPlayerSeats][ImportedPadsPerNPC]Vec3

type importedRoom struct {
	boundary  *importedBoundary // nil until the serialized owner pins a walk mesh
	level     *ImportedLevel
	respawnAt []uint64
	padIndex  []uint8 // per room, never shared through the level
}

// Decode a closed outward-wound AABB, not merely the bounds of an arbitrary mesh.
// For each face the two triangles must share a diagonal, not an exterior edge
// (four corners and equal total area alone would still admit overlapping halves).
func importedBox(o navbake.Object) (box, error) {
	bad := fmt.Errorf("fpsarena: %q is not a closed axis-aligned BoxCollider", o.ID)
	if len(o.Vertices) != 8 || len(o.Indices) != 36 {
		return box{}, bad
	}
	p := Vec3(o.Vertices[0])
	b := box{p, p}
	for _, v := range o.Vertices[1:] {
		q := Vec3(v)
		b = b.merge(box{q, q})
	}
	if b.lo.X == b.hi.X || b.lo.Y == b.hi.Y || b.lo.Z == b.hi.Z {
		return box{}, bad
	}
	var corners [8]int
	seen := 0
	for i, v := range o.Vertices {
		k := 0
		for axis, x := range [...]float64{v.X, v.Y, v.Z} {
			lo := [...]float64{b.lo.X, b.lo.Y, b.lo.Z}
			hi := [...]float64{b.hi.X, b.hi.Y, b.hi.Z}
			if x == hi[axis] {
				k |= 1 << axis
			} else if x != lo[axis] {
				return box{}, bad
			}
		}
		if seen&(1<<k) != 0 {
			return box{}, bad
		}
		seen |= 1 << k
		corners[i] = k
	}
	var first, count [6]int
	center := mul(add(b.lo, b.hi), .5)
	for j := 0; j < len(o.Indices); j += 3 {
		i, k, l := o.Indices[j], o.Indices[j+1], o.Indices[j+2] // Source validated indices
		a, c, d := Vec3(o.Vertices[i]), Vec3(o.Vertices[k]), Vec3(o.Vertices[l])
		if dot(cross(sub(c, a), sub(d, a)), sub(a, center)) <= 0 {
			return box{}, bad
		}
		u, v, w := corners[i], corners[k], corners[l]
		different := (u ^ v) | (u ^ w)
		var axis int
		switch different {
		case 6:
			axis = 0
		case 5:
			axis = 1
		case 3:
			axis = 2
		default:
			return box{}, bad
		}
		f := 2*axis + ((u >> axis) & 1)
		mask := 1<<u | 1<<v | 1<<w
		switch count[f] {
		case 0:
			first[f] = mask
		case 1:
			common := first[f] & mask
			// Exactly the opposite two corners on this face must be common.
			if common != (1<<u|1<<(u^different)) && common != (1<<v|1<<(v^different)) && common != (1<<w|1<<(w^different)) {
				return box{}, bad
			}
		default:
			return box{}, bad
		}
		count[f]++
	}
	for _, n := range count {
		if n != 2 {
			return box{}, bad
		}
	}
	return b, nil
}

// NewImportedLevel consumes world-space Unity geometry. spawns are feet in ID
// order; we do not project bad points onto a different floor or synthesize pads.
func NewImportedLevel(source *navbake.Source, spawns []Vec3, gateID string) (*ImportedLevel, error) {
	if source == nil || len(spawns) != ImportedSeats || gateID == "" {
		return nil, errors.New("fpsarena: expected source, named gate and 200 spawn positions")
	}
	return NewAuthorityLevel(source, spawns[:ImportedPlayerSeats], spawns[ImportedPlayerSeats:], gateID)
}

// NewAuthorityLevel 从可信的轴对齐箱体源建场，不读取客户端碰撞或出生点。
// 玩家 ID 为 1..P，NPC 为 P+1..P+N。gateID 为空时所有箱体都保持静态；
// 非空时仅这个现有箱体由 owner 控制开闭。两种模式均要求有顶面 Y=0 的地板。
func NewAuthorityLevel(source *navbake.Source, playerSpawns, npcSpawns []Vec3, gateID string) (*ImportedLevel, error) {
	p, n := len(playerSpawns), len(npcSpawns)
	if source == nil || p < 1 || p > ImportedPlayerSeats || n > ImportedSeats-ImportedPlayerSeats {
		return nil, errors.New("fpsarena: expected source, 1..100 player and 0..100 NPC spawns")
	}
	s := &scene{imported: true}
	level := &ImportedLevel{scene: s, players: p, spawns: make([]Vec3, p+n)}
	copy(level.spawns, playerSpawns)
	copy(level.spawns[p:], npcSpawns)
	hasFloor := false
	for _, id := range source.IDs() {
		o, _ := source.Object(id)
		b, err := importedBox(o)
		if err != nil {
			return nil, err
		}
		if id == gateID {
			s.importedGate = &b
			continue
		}
		if b.hi.Y == 0 {
			if !hasFloor {
				level.bounds = b
				hasFloor = true
			} else {
				level.bounds = level.bounds.merge(b)
			}
		}
		start := len(s.faces)
		for i := 0; i < len(o.Indices); i += 3 {
			ix := o.Indices[i : i+3]
			s.faces = append(s.faces, triangle{Vec3(o.Vertices[ix[0]]), Vec3(o.Vertices[ix[1]]), Vec3(o.Vertices[ix[2]])})
		}
		s.items = append(s.items, surface{b, start, 12, true})
	}
	if !hasFloor || (gateID != "" && s.importedGate == nil) {
		return nil, errors.New("fpsarena: missing exported floor at y=0 or named gate")
	}
	s.build(0, len(s.items))
	pads := make([]box, len(level.spawns))
	for i, p := range level.spawns {
		body, _ := s.shape(Entity{Kind: Player, HP: 100, Pos: p})
		bounds := level.bounds
		if !(body.lo.X >= bounds.lo.X && body.hi.X <= bounds.hi.X && body.lo.Z >= bounds.lo.Z && body.hi.Z <= bounds.hi.Z) || math.IsNaN(p.Y) || math.IsInf(p.Y, 0) || s.walkBlocked(0, body) || s.gateOverlaps(body) {
			return nil, fmt.Errorf("fpsarena: seat %d outside map or intersecting a collider", i+1)
		}
		v := verticalSweep{body: body, from: p.Y, limit: p.Y}
		s.clipVertical(0, &v) // pads must remain supported with the gate removed
		if !v.hit {
			return nil, fmt.Errorf("fpsarena: seat %d has no foot support at %v", i+1, p)
		}
		for _, old := range pads[:i] {
			if old.overlaps(body) {
				return nil, fmt.Errorf("fpsarena: overlapping spawn for seat %d", i+1)
			}
		}
		pads[i] = body
	}
	return level, nil
}

// Roster 返回关卡的实际玩家和 NPC 席位数；不包含门或其他实体。
func (l *ImportedLevel) Roster() (players, npcs int) {
	if l == nil {
		return 0, 0
	}
	return l.players, len(l.spawns) - l.players
}

func (s *scene) gateOverlaps(b box) bool {
	return s.importedGate != nil && s.importedGate.overlaps(b)
}

// PatrolStand tests the authoritative 0.64 x 1.8 m character, including
// headroom, closed gate and support at the centre and all four foot corners.
// Small probe boxes avoid treating a seam between adjacent slabs as a hole.
// Deliberately stricter than a standing character (which can overhang a ledge).
func (l *ImportedLevel) PatrolStand(p Vec3) bool {
	if l == nil || l.scene == nil || math.IsNaN(p.Y) || math.IsInf(p.Y, 0) {
		return false
	}
	s := l.scene
	b, _ := s.shape(Entity{Kind: Player, Pos: p, HP: 100})
	if !(b.lo.X >= l.bounds.lo.X && b.hi.X <= l.bounds.hi.X && b.lo.Z >= l.bounds.lo.Z && b.hi.Z <= l.bounds.hi.Z) || s.walkBlocked(0, b) || s.gateOverlaps(b) {
		return false
	}
	for _, off := range [...]Vec3{{}, {X: -.32, Z: -.32}, {X: -.32, Z: .32}, {X: .32, Z: -.32}, {X: .32, Z: .32}} {
		q := add(p, off)
		v := verticalSweep{body: around(q, Vec3{X: 1e-8, Z: 1e-8}), from: p.Y, limit: p.Y}
		s.clipVertical(0, &v)
		if !v.hit {
			return false
		}
	}
	return true
}

// WithNPCPads returns a new immutable level, keeping every player position
// and the existing collision BVH. All possible births are valid even if the
// gate is closed. Only the first N rings are used (N = NPC count).
// Index zero is first birth, 1..3 are the next alternatives.
func (l *ImportedLevel) WithNPCPads(pads ImportedNPCPads) (*ImportedLevel, error) {
	if l == nil || l.scene == nil {
		return nil, errors.New("fpsarena: missing imported level")
	}
	next := *l
	next.spawns = slices.Clone(l.spawns)
	players, npcs := l.Roster()
	used := make([]box, 0, players+npcs*ImportedPadsPerNPC)
	for _, p := range l.spawns[:players] {
		b, _ := l.scene.shape(Entity{Kind: Player, Pos: p, HP: 100})
		used = append(used, b)
	}
	for i, ring := range pads[:npcs] {
		for j, p := range ring {
			if !l.PatrolStand(p) {
				return nil, fmt.Errorf("fpsarena: unsupported or obstructed NPC %d pad %d: %v", i+players+1, j, p)
			}
			b, _ := l.scene.shape(Entity{Kind: Player, Pos: p, HP: 100})
			for _, prev := range used {
				if b.overlaps(prev) {
					return nil, fmt.Errorf("fpsarena: occupied NPC %d pad %d", i+players+1, j)
				}
			}
			used = append(used, b)
		}
		next.spawns[i+players] = ring[0]
	}
	next.npcPads = &pads
	return &next, nil
}

// ImportedCombatSight only tests static world + current gate. Intervening
// characters still intercept the subsequent normal authoritative shot.
func (w *World) ImportedCombatSight(start, end Vec3) bool {
	if w.imported == nil {
		return false
	}
	d := sub(end, start)
	h := hit{t: 1}
	w.scene.cast(0, start, d, false, &h)
	if h.ok {
		return false
	}
	if w.importedGateClosed() {
		if _, hit := w.scene.importedGate.entry(start, d, 1); hit {
			return false
		}
	}
	return true
}

func (w *World) initImported(level *ImportedLevel) {
	players, npcs := level.Roster()
	n := players + npcs
	w.imported = &importedRoom{level: level, respawnAt: make([]uint64, n), padIndex: make([]uint8, npcs)}
	w.scene = level.scene
	w.states = make([]Entity, n, n+1)
	for i, p := range level.spawns {
		w.states[i] = Entity{ID: uint64(i + 1), Kind: Player, HP: 100, Pos: p}
	}
	if g := level.scene.importedGate; g != nil {
		w.states = append(w.states, Entity{ID: ImportedGateID, Kind: Door, Pos: mul(add(g.lo, g.hi), .5)})
	}
}

// CombatSeat returns a value from the serialized owner's current imported room;
// it is not a connection, visibility grant or permission to submit for that ID.
func (w *World) CombatSeat(id uint64) (Entity, bool) {
	if w.imported == nil || id == 0 || id > uint64(len(w.seats)) {
		return Entity{}, false
	}
	return w.states[id-1], true
}

// SetImportedGate immediately changes the current authoritative collider; old
// completed history frames retain their own state. A no-op is a successful set;
// no imported gate (including a static-only level) returns false.
func (w *World) SetImportedGate(closed bool) bool {
	if w.imported == nil || w.scene.importedGate == nil {
		return false
	}
	e := w.entity(ImportedGateID)
	if (e.Flags&1 == 0) == closed {
		return true
	}
	if closed {
		for _, p := range w.states[:len(w.seats)] {
			if b, on := w.scene.shape(p); on && w.scene.importedGate.overlaps(b) {
				return false
			}
		}
		e.Flags &^= 1
	} else {
		e.Flags |= 1
	}
	if b := w.imported.boundary; b != nil {
		b.dirty = true // a jumper's projection or an old checkpoint may be in the doorway
	}
	return true
}

// Test current shapes (including births earlier in this very tick), not the
// pre-action snapshot used for hitscan. Static geometry was validated up front.
func (w *World) padOccupied(p Vec3) bool {
	body, _ := w.scene.shape(Entity{Kind: Player, Pos: p, HP: 100})
	for _, e := range w.states {
		if b, solid := w.scene.shape(e); solid && b.overlaps(body) {
			return true
		}
	}
	return false
}

func (w *World) respawnImported() {
	players := w.imported.level.players
	for i, due := range w.imported.respawnAt {
		if due != 0 && due <= w.tick {
			p := w.imported.level.spawns[i]
			rings := w.imported.level.npcPads
			if rings != nil && i < players && w.padOccupied(p) {
				continue
			} // fixed player pad: defer, never relocate
			if rings != nil && i >= players {
				n := i - players
				found := false
				for k := 1; k <= ImportedPadsPerNPC; k++ {
					j := (int(w.imported.padIndex[n]) + k) % ImportedPadsPerNPC
					pad := rings[n][j]
					b := w.imported.boundary
					if (b == nil || b.pads[i]&(1<<j) != 0) && !w.padOccupied(pad) {
						p = pad
						w.imported.padIndex[n] = uint8(j)
						found = true
						break
					}
				}
				if !found {
					continue
				} // Leave due set. Try again next tick, never spawn through a body.
			}
			w.restoreLife(i, Entity{ID: uint64(i + 1), Kind: Player, HP: 100, Pos: p})
			if b := w.imported.boundary; b != nil {
				b.seat[i].ground(w.states[i]) // new life, including its actual rotated pad
			}
			w.imported.respawnAt[i] = 0
		}
	}
}

func (w *World) importedGateClosed() bool {
	return w.scene.importedGate != nil && w.entity(ImportedGateID).Flags&1 == 0
}

func (w *World) importedBlocked(e Entity) bool {
	b, _ := w.scene.shape(e)
	return w.importedGateClosed() && w.scene.importedGate.overlaps(b) || w.scene.walkBlocked(0, b)
}

// Horizontal motion is axis separated as in the original controller. Lift only
// from a real support, and only enough to reach a real tread. Test headroom at
// both ends; walking under a deck never chooses its top by XZ alone.
func (w *World) importedWalk(e *Entity, d Vec3) {
	if b := w.imported.boundary; b != nil {
		b.walk(w, e, d)
		return
	}
	w.importedPhysicsWalk(e, d)
}

func (w *World) importedPhysicsWalk(e *Entity, d Vec3) {
	next := *e
	next.Pos = add(next.Pos, d)
	bound := w.imported.level.bounds
	next.Pos.X = max(bound.lo.X+.32, min(bound.hi.X-.32, next.Pos.X))
	next.Pos.Z = max(bound.lo.Z+.32, min(bound.hi.Z-.32, next.Pos.Z))
	noTerrain := math.Inf(-1)
	grounded := e.Flags&PlayerAirborne == 0
	if grounded {
		_, grounded = w.verticalMove(e, 0, noTerrain)
	}
	if w.importedBlocked(next) {
		if !grounded {
			return
		}
		// Probe the foot, then test the body at the actual tread height. A low
		// ceiling may admit a 0.125 m step but not an artificial 0.25 m lift.
		next.Pos.Y += importedStep
		y, hit := w.verticalMove(&next, -importedStep, noTerrain)
		if !hit || y <= e.Pos.Y {
			return
		}
		next.Pos.Y = y
		if w.importedBlocked(next) {
			return
		}
		if raised, clipped := w.verticalMove(e, y-e.Pos.Y, noTerrain); clipped && raised < y-queryEpsilon {
			return
		}
	} else if grounded { // snap down one tread; a larger drop starts normal gravity
		if y, hit := w.verticalMove(&next, -importedStep, noTerrain); hit {
			next.Pos.Y = y
		}
	}
	e.Pos = next.Pos
}
