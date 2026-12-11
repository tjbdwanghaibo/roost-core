// Package fpsnpc produces ordinary player intents for the S01 NPC field.
// It owns no world, transport, clock, randomness, sequence or combat verdicts.
package fpsnpc

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

const (
	first = 3
	count = 100
	// Strictly inside the replication hot radius (20 m). This caps the range
	// of an owner lookup too; replication range is not line of sight.
	sight = 18
)

// Lookup returns a role from this seat's current visible view, or false.
type Lookup func(id uint64) (fpsarena.Entity, bool)

// Brain is used by a serialized simulation owner (or a single socket client).
// The zero value and "standard" use the original stateless S01 behavior.
// For a complex-field run set Profile to "burst" or "sustain" before use;
// one Brain may drive all 100 NPCs without sharing their patrol cursors.
type Brain struct {
	Profile string
	seats   [count]patrolSeat
}

// Input uses the last *completed* simulation tick, exactly once per update.
// False means do not submit anything. The caller owns Seq and authentication.
func (b *Brain) Input(id, tick uint64, get Lookup) (fpsarena.Input, bool) {
	if id < first || id >= first+count || tick == 0 || tick%6 != 2*((id-first)%3) || get == nil {
		return fpsarena.Input{}, false
	}
	me, ok := get(id)
	complex := b.Profile == "burst" || b.Profile == "sustain"
	if !ok || me.ID != id || me.Kind != fpsarena.Player || me.HP <= 0 {
		if complex {
			b.seats[id-first].lastTick = 0 // next live observation starts a fresh patrol
		}
		return fpsarena.Input{}, false
	}
	if complex {
		return b.patrol(id, tick, me, get), true
	}
	x, z := wander(id, tick, me.Pos)
	in := fpsarena.Input{MoveX: x, MoveZ: z}
	// Two shots/second, interleaved across the three movement cohorts. A
	// bolt slot recurs only every 120 ticks (lifetime 90; room limit two).
	slot := tick/6 + (id-first)/3
	if slot%5 != 0 {
		return in, true
	}
	target, ok := pick(id, tick, me.Pos, get)
	if !ok {
		return in, true // continue patrolling, including when alone
	}
	dx := target.Pos.X - me.Pos.X
	dy := target.Pos.Y + 1.0 - (me.Pos.Y + fpsarena.ShotOriginHeight)
	dz := target.Pos.Z - me.Pos.Z
	length := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if length < 1e-6 {
		return in, true
	}
	in.Aim = fpsarena.Vec3{X: dx / length, Y: dy / length, Z: dz / length}
	in.Action = "fire"
	if slot%20 == 0 {
		in.Action = "bolt"
	}
	// The room resolves current positions, just like a non-rewinding client.
	// A late loopback frame should not make even movement fail lag validation.
	return in, true
}

// Bounded moving destinations, not transforms: only the world applies motion
// and collision. A pair's destinations share a phase but remain 3.6 m apart.
func wander(id, tick uint64, pos fpsarena.Vec3) (float64, float64) {
	n := id - first
	pair := n / 2
	x := (float64(pair%5)-2)*8 + (float64(n%2)-0.5)*3.6
	z := -54 + (float64(pair/5)-4.5)*3
	phase := 2 * math.Pi * float64((tick%240+pair*89)%240) / 240
	s, c := math.Sincos(phase)
	dx, dz := x+1.85*c-pos.X, z+1.4*s-pos.Z
	d := math.Hypot(dx, dz)
	if d < 1e-6 {
		return -.16 * s, .16 * c
	}
	scale := min(.76, max(.04, d*.8)) / d
	return dx * scale, dz * scale
}

// Prefer the other member of the pair. For a missing/dead/out-of-range
// partner, try local seat neighbours and four cycling candidates. The latter
// cover all 100 seats over successive fire opportunities without an all-seat
// scan, target lists, or a map per decision. Never even query observers 1/2.
func pick(id, tick uint64, p fpsarena.Vec3, get Lookup) (fpsarena.Entity, bool) {
	check := func(candidate uint64) (fpsarena.Entity, float64, bool) {
		if candidate == id {
			return fpsarena.Entity{}, 0, false
		}
		e, ok := get(candidate)
		if !ok || e.ID != candidate || e.Kind != fpsarena.Player || e.HP <= 0 {
			return fpsarena.Entity{}, 0, false
		}
		dx, dy, dz := e.Pos.X-p.X, e.Pos.Y-p.Y, e.Pos.Z-p.Z
		d2 := dx*dx + dy*dy + dz*dz
		return e, d2, d2 <= sight*sight
	}
	n := id - first
	buddy := first + (n ^ 1)
	if e, _, ok := check(buddy); ok {
		return e, true
	}
	var best fpsarena.Entity
	bestD := math.Inf(1)
	rot := 4 * ((tick / 30) % 25)
	for _, offset := range [...]uint64{count - 1, 1, count - 2, 2, rot, rot + 1, rot + 2, rot + 3} {
		candidate := first + (n+offset)%count
		if candidate == buddy {
			continue
		}
		if e, d, ok := check(candidate); ok && (d < bestD || d == bestD && e.ID < best.ID) {
			best, bestD = e, d
		}
	}
	return best, best.ID != 0
}
