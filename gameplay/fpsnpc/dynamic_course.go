package fpsnpc

import "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"

// A deliberately fixed two-seat benchmark objective, not a general tactical
// AI. The schedule selects destinations, aim points and ordinary actions ONLY.
// The world must plan a path, move the live operator, trace a use/shot, veto
// an occupied door sweep, apply each impact and actually free the aperture.
// Cold observers get a full warmup and several seconds in each map state.
type dynamicJob struct {
	active, use, shoot, hold bool
	goal, point              fpsarena.Vec3
}

func benchmarkJob(id, tick uint64, feet fpsarena.Vec3, w *fpsarena.World, wall fpsarena.Entity) dynamicJob {
	const hz = fpsarena.SimHz
	near, assigned := fpsarena.DynamicControlPad(id)
	if !assigned {
		return dynamicJob{}
	}
	job := dynamicJob{active: true, goal: near}
	// Walk out, then come to the control point; merely spawning near the
	// object or passing time must not count as reaching or operating it.
	if tick < 4*hz {
		if id == fpsarena.DynamicDoorOperator {
			// A short shakedown inside the loading lane, not out into the
			// neighbouring crossfire. The operator is still fully damageable.
			job.goal.Z += 1.2
		} else {
			job.goal.Z += 4
		}
		return job
	}
	if id == fpsarena.DynamicDoorOperator {
		if tick < 10*hz {
			return job
		}
		door, _ := w.DynamicFixture(fpsarena.DynamicDoorID)
		far := near
		far.Z = fpsarena.DynamicDoorClosed().Z + 1.52
		cycle, phase := (tick-10*hz)/(11*hz), (tick-10*hz)%(11*hz)
		open, wantOpen := door.Flags&1 != 0, phase < 7*hz
		if open == wantOpen {
			// Cross once in alternating directions, then wait clear of the
			// hinge sweep on the same side throughout the closed interval.
			if cycle%2 == 0 {
				job.goal = far
			}
			return job
		}
		if feet.Z > fpsarena.DynamicDoorClosed().Z {
			job.goal = far
		}
		if horizontal(feet, job.goal) < .22 {
			job.use, job.point = true, door.Pos
		}
		return job
	}
	if tick < 12*hz {
		return job
	}
	if wall.HP > 0 {
		// Space actual hits so a receiver can observe partial wall HP.
		// Misses do NOT advance the schedule. Both weapon types still pass
		// the same birth-relative cadence and real per-seat action budget.
		notBefore := uint64(12*hz) + uint64((fpsarena.DynamicWallMaxHP-wall.HP)/20)*hz
		job.hold = true
		if tick >= notBefore && horizontal(feet, near) < .28 {
			job.shoot, job.point = true, wall.Pos
		}
		return job
	}
	if tick < 25*hz {
		job.goal.Z = wall.Pos.Z - 2.5
		return job
	}
	return dynamicJob{} // resume ordinary distant destinations after the crossing
}
