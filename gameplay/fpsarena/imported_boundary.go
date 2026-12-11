package fpsarena

import (
	"errors"
	"fmt"
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

// Recast samples a surface, not the exact collider top (especially over stairs).
// This is ONLY a projection tolerance; a physical step is still at most .25 m.
const walkMeshHeight = .75

// A checkpoint belongs to one life. During flight foot follows the ground at
// the actor's XZ, not its airborne Y. safe remains the last actual standing pose.
// pos/vel/air are the last committed motion, independent of mutable entity state.
type boundarySeat struct {
	safe, foot, origin Vec3
	pos, vel           Vec3
	ready, air         bool
}

func (s *boundarySeat) remember(e Entity) {
	s.pos, s.vel, s.air, s.ready = e.Pos, e.Vel, e.Flags&PlayerAirborne != 0, true
}

func (s *boundarySeat) ground(e Entity) {
	s.safe, s.foot = e.Pos, e.Pos
	s.remember(e)
}

type importedBoundary struct {
	mesh               *navasset.Mesh
	seat               []boundarySeat
	pads               []uint8 // validated fixed pad / bits of this NPC's local ring
	dirty              bool    // recheck standing/flight projections after a revision or gate change
	blocked, recovered uint64
}

// SetImportedWalkMesh pins immutable navigation on the world owner. Reusing the
// same pin is O(1). Reject an unusable version atomically: never disable a live
// guard or accept a mesh from which a seat has no safe, gate-independent return.
func (w *World) SetImportedWalkMesh(m *navasset.Mesh) error {
	if w.imported == nil || m == nil {
		return errors.New("fpsarena: imported world and non-nil walk mesh required")
	}
	b := w.imported.boundary
	if b != nil && b.mesh == m {
		return nil
	}
	l := w.imported.level
	pads := make([]uint8, len(l.spawns))
	probe := importedBoundary{mesh: m}
	for i, p := range l.spawns {
		candidates := []Vec3{p}
		if i >= l.players && l.npcPads != nil {
			candidates = l.npcPads[i-l.players][:]
		}
		for j, p := range candidates {
			// Level construction already checked static headroom, bounds, and the
			// closed gate. Here also require centre support rather than an overhang.
			if w.scene.supportsSegment(p, p) && m.WalkPoint(navasset.Vec3(p), walkMeshHeight) {
				pads[i] |= 1 << j
			}
		}
		if pads[i] == 0 {
			return fmt.Errorf("fpsarena: walk mesh has no safe local spawn for seat %d", i+1)
		}
		// Even a dirty bake with valid births must not strand someone on the
		// far side of a door. Establish a same-side return before switching;
		// if none exists, reject the pin instead of teleporting across the leaf.
		if b != nil && w.states[i].HP > 0 && b.seat[i].ready && !m.WalkPoint(navasset.Vec3(b.seat[i].foot), walkMeshHeight) {
			for j, pad := range candidates {
				if pads[i]&(1<<j) != 0 && w.returnCrossesGate(b.seat[i].foot, pad) {
					if _, ok := probe.localReturn(w, &b.seat[i]); !ok {
						return fmt.Errorf("fpsarena: walk mesh strands seat %d across gate", i+1)
					}
					break
				}
			}
		}
	}
	if b == nil {
		b = &importedBoundary{seat: make([]boundarySeat, len(l.spawns))}
		w.imported.boundary = b
	}
	b.mesh, b.pads, b.dirty = m, pads, true
	return nil
}

// ImportedBoundaryStats counts rejected horizontal legs and live-seat resets.
// Like Step/Snapshot, read on the serialized owner; unchanged in opt-out rooms.
func (w *World) ImportedBoundaryStats() (blocked, recovered uint64) {
	if w.imported != nil && w.imported.boundary != nil {
		b := w.imported.boundary
		return b.blocked, b.recovered
	}
	return 0, 0
}

// The full foot box sets the actual standing height: its leading edge can
// already touch the next tread while its centre is still over the lower one.
// Separately cover the *entire centre segment* with real solid tops within one
// tread. Union closed intervals: a slab seam is OK, an interior void is not,
// even if both endpoints and the (possibly stale) bake say it is floor.
func (s *scene) supportsSegment(a, b Vec3) bool {
	d := sub(b, a)
	for t := 0.; t < 1; {
		next := s.supportEnd(0, a, d, t)
		if next <= t {
			return false
		}
		t = next
	}
	return true
}

// Furthest single support interval containing t. Usually one BVH descent.
func (s *scene) supportEnd(n int, a, d Vec3, t float64) float64 {
	k := &s.tree[n]
	interval := func(b box) (float64, float64, bool) {
		lo, hi := 0., 1.
		ok := clip(b.lo.X, b.hi.X, a.X, d.X, &lo, &hi) && clip(b.lo.Z, b.hi.Z, a.Z, d.Z, &lo, &hi) &&
			clip(b.lo.Y-importedStep-queryEpsilon, b.hi.Y+importedStep+queryEpsilon, a.Y, d.Y, &lo, &hi)
		return lo, hi, ok && lo <= t && hi > t
	}
	if _, _, ok := interval(k.bounds); !ok {
		return t
	}
	if k.left != 0 {
		v := s.supportEnd(k.left, a, d, t)
		if v == 1 {
			return 1
		}
		return max(v, s.supportEnd(k.right, a, d, t))
	}
	end := t
	for _, item := range s.items[k.begin:k.end] {
		b := item.bounds
		b.lo.Y = b.hi.Y // top face only
		if _, hi, ok := interval(b); item.solid && ok {
			end = max(end, hi)
		}
	}
	return end
}

func boundaryFinite(v Vec3) bool {
	return !math.IsNaN(v.X) && !math.IsNaN(v.Y) && !math.IsNaN(v.Z) && !math.IsInf(v.X, 0) && !math.IsInf(v.Y, 0) && !math.IsInf(v.Z, 0)
}

func (b *importedBoundary) stand(w *World, p Vec3) bool {
	if !boundaryFinite(p) {
		return false
	}
	e := Entity{Kind: Player, HP: 1, Pos: p}
	body, _ := w.scene.shape(e)
	bounds := w.imported.level.bounds
	if body.lo.X < bounds.lo.X || body.hi.X > bounds.hi.X || body.lo.Z < bounds.lo.Z || body.hi.Z > bounds.hi.Z || w.importedBlocked(e) {
		return false
	}
	_, hit := w.verticalMove(&e, 0, math.Inf(-1))
	return hit && w.scene.supportsSegment(p, p) && b.mesh.WalkPoint(navasset.Vec3(p), walkMeshHeight)
}

func (b *importedBoundary) segment(w *World, from, to Vec3) bool {
	return w.scene.supportsSegment(from, to) && b.mesh.WalkSegment(navasset.Vec3(from), navasset.Vec3(to), walkMeshHeight)
}

func (b *importedBoundary) walk(w *World, e *Entity, d Vec3) {
	s := &b.seat[e.ID-1]
	// Advance a grounded copy with the ORIGINAL step/headroom/gate rules. A
	// baked polygon over thin air cannot generate a support or start a freefall.
	floor := *e
	floor.Pos, floor.Flags = s.foot, floor.Flags&^PlayerAirborne
	w.importedPhysicsWalk(&floor, d)
	p := floor.Pos
	_, hit := w.verticalMove(&floor, 0, math.Inf(-1))
	if p == s.foot || !hit || !b.segment(w, s.foot, p) {
		b.blocked++
		return
	}
	// The two actual axis sweeps and the straight displacement between the
	// published poses must all stay on the surface. Still allow sliding on X.
	if p.X != s.origin.X && p.Z != s.origin.Z && !b.segment(w, s.origin, p) {
		b.blocked++
		return
	}
	if e.Flags&PlayerAirborne != 0 {
		next := *e
		next.Pos.X, next.Pos.Z = p.X, p.Z
		if p.Y > e.Pos.Y || math.Abs(p.Y-s.safe.Y) > importedStep+queryEpsilon || w.importedBlocked(next) {
			b.blocked++
			return
		}
		e.Pos = next.Pos
	} else {
		e.Pos = p
	}
	s.foot = p
}

// Only for recovery: keep a known side even if the collider currently happens
// to be open; it can close between the pin and Step. Sweep the body centre
// against the expanded actual leaf, not just a comparison of X/Y coordinates.
func (w *World) returnCrossesGate(a, p Vec3) bool {
	g := w.scene.importedGate
	if g == nil {
		return false
	}
	body, _ := w.scene.shape(Entity{Kind: Player, HP: 1, Pos: a})
	if g.overlaps(body) {
		return false // checkpoint in the doorway itself has no known side
	}
	expanded := box{sub(g.lo, Vec3{.32, bodyHeight, .32}), add(g.hi, Vec3{.32, 0, .32})}
	d := sub(p, a)
	lo, hi := 0., 1.
	return clip(expanded.lo.X, expanded.hi.X, a.X, d.X, &lo, &hi) && clip(expanded.lo.Y, expanded.hi.Y, a.Y, d.Y, &lo, &hi) && clip(expanded.lo.Z, expanded.hi.Z, a.Z, d.Z, &lo, &hi) && lo < hi
}

// A short same-height retreat is allowed through the *eroded nav margin*,
// never through a physical solid. The union AABB of both bodies encloses the
// whole swept body (conservative on a diagonal); centre support covers the
// entire segment as well. A valid point across a closed door is not a return.
func (w *World) clearRetreat(a, p Vec3) bool {
	if a.Y != p.Y {
		return false
	}
	body := func(q Vec3) box {
		b, _ := w.scene.shape(Entity{Kind: Player, HP: 1, Pos: q})
		return b
	}
	start := body(a)
	sweep := start.merge(body(p))
	leaf := w.scene.importedGate
	blocked := leaf != nil && leaf.overlaps(sweep) && (!leaf.overlaps(start) || w.importedGateClosed())
	return !blocked && !w.scene.walkBlocked(0, sweep) && w.scene.supportsSegment(a, p)
}

func (b *importedBoundary) localReturn(w *World, s *boundarySeat) (Vec3, bool) {
	if !s.ready {
		return Vec3{}, false
	}
	a := s.foot // trusted projection, NOT the possibly corrupt current entity
	if b.stand(w, s.safe) && (s.safe == a || w.clearRetreat(a, s.safe)) {
		return s.safe, true
	}
	if a != s.safe && b.stand(w, a) {
		return a, true
	}
	// A pin can erode a previously accepted standing position by a few cells.
	// Probe nearest first on this floor, out to two metres. This exceptional
	// search never runs on a regular walk or repeated pin of the same mesh.
	const diag = math.Sqrt2 / 2
	dirs := [...]Vec3{{X: 1}, {X: -1}, {Z: 1}, {Z: -1}, {X: diag, Z: diag}, {X: diag, Z: -diag}, {X: -diag, Z: diag}, {X: -diag, Z: -diag}}
	for step := 1; step <= 16; step++ {
		for _, d := range dirs {
			p := add(a, mul(d, float64(step)/8))
			if b.stand(w, p) && w.clearRetreat(a, p) {
				return p, true
			}
		}
	}
	return Vec3{}, false
}

// The last safe point may now be in a closed doorway or outside a newer bake.
// Do not run restoreLife: this is a motion correction, not a death or birth.
func (b *importedBoundary) recover(w *World, i int) {
	s, e, in := &b.seat[i], &w.states[i], &w.seats[i]
	p, local := b.localReturn(w, s)
	if !local {
		l := w.imported.level
		p = l.spawns[i]
		if i >= l.players && l.npcPads != nil {
			n := i - l.players
			for k := range ImportedPadsPerNPC {
				j := (int(w.imported.padIndex[n]) + k) % ImportedPadsPerNPC
				if b.pads[i]&(1<<j) != 0 {
					p = l.npcPads[n][j]
					if !w.padOccupied(p) {
						break
					}
				}
			}
		}
	}
	e.Pos, e.Vel, e.Flags = p, Vec3{}, e.Flags&^PlayerAirborne
	in.move, in.sprint, in.validUntil, in.jump = Vec3{}, false, 0, false
	s.ground(*e)
	b.recovered++
}

const maxJumpRise = jumpSpeed*jumpSpeed/(2*jumpGravity) + importedStep + queryEpsilon

// Attaching to an already-running imported world may catch an ordinary jump.
// Seed it only if there is an attainable, legal foot directly below that body.
func (b *importedBoundary) adopt(w *World, s *boundarySeat, e Entity) bool {
	if !boundaryFinite(e.Pos) || !boundaryFinite(e.Vel) || math.Hypot(e.Vel.X, e.Vel.Z) > sprintSpeed+queryEpsilon || math.Abs(e.Vel.Y) > jumpSpeed+1 || w.importedBlocked(e) {
		return false
	}
	p := e.Pos
	if e.Flags&PlayerAirborne != 0 {
		y, hit := w.verticalMove(&e, -maxJumpRise, math.Inf(-1))
		if !hit {
			return false
		}
		p.Y = y
	} else if e.Vel.Y != 0 {
		return false
	}
	if !b.stand(w, p) {
		return false
	}
	s.safe, s.foot = p, p
	s.remember(e)
	return true
}

func (b *importedBoundary) moveSeats(w *World) {
	for i := range w.seats {
		s, e, in := &b.seat[i], &w.states[i], &w.seats[i]
		if e.HP <= 0 {
			s.ready = false
			w.movePlayer(e, in) // ordinary dead seat: do not recover or change its due tick
			continue
		}
		if !s.ready {
			if !b.adopt(w, s, *e) {
				b.recover(w, i)
				continue
			}
		} else if s.pos != e.Pos || s.vel != e.Vel || s.air != (e.Flags&PlayerAirborne != 0) || (b.dirty && (!b.stand(w, s.foot) || w.importedBlocked(*e))) {
			b.recover(w, i)
			continue
		}
		s.origin = s.foot
		w.movePlayer(e, in) // physical head bumps, gravity and landing use the current real colliders
		if e.Flags&PlayerAirborne == 0 && e.Pos == s.foot {
			s.ground(*e)
		} else if e.Flags&PlayerAirborne != 0 && e.Pos.Y >= s.foot.Y && e.Pos.Y <= s.safe.Y+maxJumpRise && math.Abs(e.Vel.Y) <= jumpSpeed+1 {
			s.remember(*e)
		} else {
			b.recover(w, i) // never sample/record/publish an unsupported or wrong-layer landing
		}
	}
	b.dirty = false
}
