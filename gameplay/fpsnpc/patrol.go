package fpsnpc

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

const (
	patrolAxis = 215.0 / 250.0 // dimensionless game input; not a new world speed
	// Distance that the world covers in one decision interval at axis 1.
	axisMetresPerDecision = 6.0 * 6 / fpsarena.SimHz
	waypointEpsilon       = .04 // allow centimetre-quantized observations to arrive
)

type patrolSeat struct {
	route           []fpsarena.Vec3
	next            int
	entry           fpsarena.Vec3
	joining         bool
	birth, lastTick uint64
	target          uint64
}

// Enter the closest segment, not simply the closest vertex: a spawn can
// be halfway through a long corridor. Use Y too, so an upper deck isn't
// mistaken for a crossing underneath. First return to the segment itself;
// aiming straight for a later corner from an offset spawn could cut a wall.
func (s *patrolSeat) enter(p fpsarena.Vec3) {
	s.joining = false
	best := math.Inf(1)
	for i, a := range s.route {
		j := (i + 1) % len(s.route)
		b := s.route[j]
		x, y, z := b.X-a.X, b.Y-a.Y, b.Z-a.Z
		length2 := x*x + y*y + z*z
		if length2 == 0 {
			continue
		}
		u := min(1, max(0, ((p.X-a.X)*x+(p.Y-a.Y)*y+(p.Z-a.Z)*z)/length2))
		q := fpsarena.Vec3{X: a.X + u*x, Y: a.Y + u*y, Z: a.Z + u*z}
		dx, dy, dz := q.X-p.X, q.Y-p.Y, q.Z-p.Z
		if d := dx*dx + dy*dy + dz*dz; d < best {
			best, s.next, s.entry, s.joining = d, j, q, true
		}
	}
}

func (s *patrolSeat) move(p fpsarena.Vec3) (float64, float64) {
	// Bounded even if a route is empty or contains coincident closing nodes.
	for i := 0; len(s.route) > 0 && i <= len(s.route); i++ {
		q := s.route[s.next]
		if s.joining {
			q = s.entry
		}
		dx, dz := q.X-p.X, q.Z-p.Z
		d := math.Hypot(dx, dz)
		if d > waypointEpsilon {
			// At a corner only, reduce the held six-step intent to arrive on
			// the node. Straight sections keep the full 0.86 input magnitude.
			scale := min(patrolAxis/d, 1/axisMetresPerDecision)
			return dx * scale, dz * scale
		}
		if s.joining {
			s.joining = false
		} else {
			s.next = (s.next + 1) % len(s.route)
		}
	}
	return 0, 0
}

func (b *Brain) patrol(id, tick uint64, me fpsarena.Entity, get Lookup) fpsarena.Input {
	s := &b.seats[id-first]
	// Some adapters skip dead seats altogether. A gap long enough to span
	// an entire respawn, or an epoch clock restart, also requires reacquiring.
	if s.lastTick == 0 || tick < s.lastTick || tick-s.lastTick >= 3*fpsarena.SimHz {
		if s.route == nil {
			s.route = fpsarena.ComplexRoute(id)
		}
		s.enter(me.Pos)
		s.birth, s.target = tick, 0
	}
	s.lastTick = tick
	x, z := s.move(me.Pos)
	in := fpsarena.Input{MoveX: x, MoveZ: z}
	if b.Profile == "burst" && (tick-s.birth)/6%12 >= 4 {
		return in
	}
	e, ok := s.liveTarget(id, me.Pos, get)
	if !ok {
		return in
	}
	dx, dy, dz := e.Pos.X-me.Pos.X, e.Pos.Y+1-(me.Pos.Y+fpsarena.ShotOriginHeight), e.Pos.Z-me.Pos.Z
	if length := math.Sqrt(dx*dx + dy*dy + dz*dz); length > 1e-6 {
		in.Action = "fire" // existing non-rewinding hitscan, never an added projectile
		in.Aim = fpsarena.Vec3{X: dx / length, Y: dy / length, Z: dz / length}
	}
	return in
}

// This is a roster/range lookup, not optical visibility. Only the host trace
// knows about intervening walls. Re-read a cached ID each firing opportunity;
// if it has left the authorized view, try the other NPCs, in stable seat order.
func (s *patrolSeat) liveTarget(id uint64, p fpsarena.Vec3, get Lookup) (fpsarena.Entity, bool) {
	check := func(candidate uint64) (fpsarena.Entity, bool) {
		e, ok := get(candidate)
		if !ok || e.ID != candidate || e.Kind != fpsarena.Player || e.HP <= 0 {
			return fpsarena.Entity{}, false
		}
		dx, dy, dz := e.Pos.X-p.X, e.Pos.Y-p.Y, e.Pos.Z-p.Z
		return e, dx*dx+dy*dy+dz*dz <= sight*sight
	}
	if s.target != 0 {
		if e, ok := check(s.target); ok {
			return e, true
		}
	}
	for offset := uint64(1); offset < count; offset++ {
		candidate := first + (id-first+offset)%count
		if candidate != s.target {
			if e, ok := check(candidate); ok {
				s.target = candidate
				return e, true
			}
		}
	}
	s.target = 0
	return fpsarena.Entity{}, false
}
