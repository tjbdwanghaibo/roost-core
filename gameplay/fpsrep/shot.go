package fpsrep

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func distance2(a, b fpsarena.Vec3) float64 {
	x, y, z := a.X-b.X, a.Y-b.Y, a.Z-b.Z
	return x*x + y*y + z*z
}

// ProjectShot 在同连接的 Encode 成功之后调用。只认该帧的空间入场/滞回记录，
// 不认单独的远距交战授权。GlobalFull 虽复制全部对象，表现仍单独限制在 100m 内。
// shotSeatPos 为实际发射那一步的观察席位置；跨步移站不能揭示原站的枪口。
func (e *Encoder) ProjectShot(i *Index, shot fpsarena.ExecutedShot, shotSeatPos fpsarena.Vec3) (fpsarena.Shot, bool) {
	if i == nil || e.epoch != i.epoch || e.tick != i.tick || e.seat == 0 {
		return fpsarena.Shot{}, false
	}
	seat := i.all[i.byID[e.seat]]
	spatial := func(id uint64) bool {
		if e.mode != GlobalFull {
			return e.last[id].spatial
		}
		n, ok := i.byID[id]
		return ok && distance2(seat.pos, i.all[n].pos) <= enterRadius*enterRadius
	}
	if !spatial(shot.Shooter()) {
		return fpsarena.Shot{}, false
	}
	budget := float64(fpsarena.MaxFireSegment)
	if shot.Shooter() != e.seat {
		origin := shot.Origin()
		// Compare at muzzle height for the range gate, including stationary seats exactly on the AOI edge.
		origin.Y -= fpsarena.ShotOriginHeight
		d2 := max(distance2(origin, shotSeatPos), distance2(origin, seat.pos))
		if d2 > leaveRadius*leaveRadius {
			return fpsarena.Shot{}, false
		}
		// At the spatial fringe all segments share this conservative observable length,
		// regardless of contacts. Leave room for eye height, body bounds and rewind motion.
		budget = min(budget, enterRadius-5-math.Sqrt(d2))
	}
	return shot.Presentation(budget, spatial), true
}
