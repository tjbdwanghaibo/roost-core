package fpsnpc

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// DynamicInput is the serialized, in-room Switchyard driver. As for Input,
// tick is the LAST completed world tick; the caller owns the sequence stream.
// Use a fresh Brain for each run, not alternating this method and Input for
// the same seats. No clock, RNG, snapshot copy or second simulation here.
func (b *Brain) DynamicInput(id, tick uint64, w *fpsarena.World) (fpsarena.Input, bool) {
	if w == nil || id < first || id >= first+count || tick == 0 || tick%6 != 2*((id-first)%3) || w.DynamicRevision() == 0 || (b.Profile != "burst" && b.Profile != "sustain") {
		return fpsarena.Input{}, false
	}
	s := &b.seats[id-first]
	me, ok := w.NPCEntity(id)
	if !ok || me.HP <= 0 {
		s.lastTick = 0
		return fpsarena.Input{}, false
	}
	// The fixed per-seat storage also serves this profile: entry is the actual
	// destination, next the count of aimed fire opportunities (not decisions).
	born := s.lastTick == 0 || tick <= s.lastTick || tick-s.lastTick >= 3*fpsarena.SimHz
	if born {
		s.birth, s.target, s.next = tick, 0, 0
		s.route = fpsarena.ComplexRoute(id)
	}
	s.lastTick = tick
	wall, _ := w.DynamicFixture(fpsarena.DynamicWallID)
	job := benchmarkJob(id, tick, me.Pos, w, wall)
	switch {
	case job.active:
		s.entry = job.goal
	case born || horizontal(me.Pos, s.entry) < .30 || (tick/6+id*13)%110 == 0:
		s.entry = dynamicDestination(id, tick, me.Pos, s.route)
	}
	// Every live decision, including while operating a fixture. The brain
	// never derives an axis from route segments or writes a world transform.
	x, z := w.DynamicSteer(id, s.entry)
	in := fpsarena.Input{MoveX: x, MoveZ: z}
	if job.use {
		in.Action, in.Aim = "use", dynamicAim(me.Pos, job.point)
		return in, true
	}
	if (job.hold && !job.shoot) || (b.Profile == "burst" && (tick-s.birth)/6%12 >= 4) {
		return in, true
	}
	if job.shoot {
		in.Aim = dynamicAim(me.Pos, job.point)
	} else {
		// The two course operators are not opponents in this fixture workload.
		// They remain ordinary damageable bodies, including stray bolt hits.
		// Do not intentionally select a shot with the intact test panel as its
		// backdrop; an unrelated missed shot mustn't finish the course early.
		target, found := s.liveTarget(id, me.Pos, func(q uint64) (fpsarena.Entity, bool) {
			if q == fpsarena.DynamicDoorOperator || q == fpsarena.DynamicWallOperator {
				return fpsarena.Entity{}, false
			}
			e, ok := w.NPCEntity(q)
			if !ok || e.HP <= 0 || wall.HP > 0 && wallBackdrop(me.Pos, e.Pos, wall.Pos) {
				return fpsarena.Entity{}, false
			}
			return e, true
		})
		if !found {
			return in, true
		}
		p := target.Pos
		p.Y++ // ordinary player body, not the floor at its feet
		in.Aim = dynamicAim(me.Pos, p)
	}
	if in.Aim == (fpsarena.Vec3{}) {
		return in, true
	}
	s.next++
	in.Action = "fire"
	if (s.next+int(id%4))%4 == 0 && w.NPCCanBolt(id) {
		in.Action = "bolt"
	}
	return in, true
}

func horizontal(a, b fpsarena.Vec3) float64 { return math.Hypot(a.X-b.X, a.Z-b.Z) }

// The polyline supplies only DISTINCT supported landmarks at the NPC's floor
// height. Select a distant one from an identity/time-rotated start. Never
// follow a polyline edge or assume consecutive goals have line of sight.
func dynamicDestination(id, tick uint64, p fpsarena.Vec3, landmarks []fpsarena.Vec3) fpsarena.Vec3 {
	start := int((id*31 + tick/6*17) % uint64(len(landmarks)))
	for j := range landmarks {
		q := landmarks[(start+j)%len(landmarks)]
		if horizontal(p, q) >= 10 {
			return q
		}
	}
	return landmarks[start]
}

func dynamicAim(feet, point fpsarena.Vec3) fpsarena.Vec3 {
	x, y, z := point.X-feet.X, point.Y-(feet.Y+fpsarena.ShotOriginHeight), point.Z-feet.Z
	d := math.Sqrt(x*x + y*y + z*z)
	if d < 1e-6 {
		return fpsarena.Vec3{}
	}
	return fpsarena.Vec3{X: x / d, Y: y / d, Z: z / d}
}

// Conservative aiming filter, NOT a hit or visibility verdict: does the
// forward ray towards this candidate also pass the still-standing panel?
// Expand it by one simulation step because the shooter moves before firing.
func wallBackdrop(feet, target, centre fpsarena.Vec3) bool {
	h := fpsarena.DynamicWallHalfSize()
	o := feet
	o.Y += fpsarena.ShotOriginHeight
	d := fpsarena.Vec3{X: target.X - feet.X, Y: target.Y + 1 - o.Y, Z: target.Z - feet.Z}
	near, far := 0., math.Inf(1)
	axis := func(p, v, half float64) bool {
		half += .11
		if math.Abs(v) < 1e-12 {
			return math.Abs(p) <= half
		}
		a, b := (-half-p)/v, (half-p)/v
		near, far = max(near, min(a, b)), min(far, max(a, b))
		return near <= far
	}
	return axis(o.X-centre.X, d.X, h.X) && axis(o.Z-centre.Z, d.Z, h.Z) && axis(o.Y-centre.Y, d.Y, h.Y)
}
