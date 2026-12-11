package fpsarena

const (
	jumpSpeed   = 7.8  // m/s; at 60 Hz, the unobstructed apex is 1.69 m after 26 ticks.
	jumpGravity = 18.0 // m/s²
	bodyHeight  = 1.8  // feet to crown of the Player collision box in shape
)

// Sweep the leading face of the whole player box, not a ray through its centre.
// Strict XZ overlap matches walkBlocked; Y is inclusive so resting contact counts.
// 'limit' moves towards 'from' as nearer surfaces are found, independent of visit order.
type verticalSweep struct {
	body        box
	from, limit float64
	up, hit     bool
}

func (v *verticalSweep) reaches(b box) bool {
	return v.body.lo.X < b.hi.X && v.body.hi.X > b.lo.X && v.body.lo.Z < b.hi.Z && v.body.hi.Z > b.lo.Z &&
		b.hi.Y >= min(v.from, v.limit) && b.lo.Y <= max(v.from, v.limit)
}

func (v *verticalSweep) clip(b box) {
	if !v.reaches(b) {
		return
	}
	if v.up && b.lo.Y >= v.from {
		v.limit, v.hit = b.lo.Y, true
	} else if !v.up && b.hi.Y <= v.from {
		v.limit, v.hit = b.hi.Y, true
	}
}

func (s *scene) clipVertical(n int, v *verticalSweep) {
	k := &s.tree[n]
	if !v.reaches(k.bounds) {
		return
	}
	if k.left != 0 {
		s.clipVertical(k.left, v)
		s.clipVertical(k.right, v)
		return
	}
	for _, p := range s.items[k.begin:k.end] {
		if p.solid {
			v.clip(p.bounds)
		}
	}
}

// 返回限制后的脚底高度和接触标志；dy=0 是精确支撑查询。地形沿用原行走高度场，
// 其余静态建筑走同一 BVH，道具走当前实形（含门的朝向和玻璃是否仍在）。
func (w *World) verticalMove(e *Entity, dy, ground float64) (float64, bool) {
	body, _ := w.scene.shape(*e)
	v := verticalSweep{body: body, from: e.Pos.Y, limit: e.Pos.Y + dy, up: dy > 0}
	if v.up {
		v.from += bodyHeight
		v.limit += bodyHeight
	} else if v.limit <= ground {
		v.limit, v.hit = ground, true
	}
	w.scene.clipVertical(0, &v)
	for _, ob := range w.states[len(w.seats):] {
		if b, solid := w.scene.shape(ob); solid {
			v.clip(b)
		}
	}
	if !v.hit {
		return e.Pos.Y + dy, false
	}
	if v.up {
		return v.limit - bodyHeight, true
	}
	return v.limit, true
}

// Step 的移动阶段只消费一次跳跃边缘。起跳不消耗动作槽；所有移动（含 Y）
// 完成后才冻结本 tick 的射击视图。走下支撑时从零垂速开始，空中请求不缓存到落地。
func (w *World) movePlayer(e *Entity, s *seatState) {
	jump := s.jump
	s.jump = false
	if e.HP <= 0 {
		e.Vel = Vec3{}
		return
	}
	old := e.Pos
	var vy float64
	if e.Flags&PlayerAirborne != 0 {
		vy = e.Vel.Y
	} else if jump {
		floor := w.scene.ground(old.X, old.Z)
		supported := old.Y == floor
		if !supported {
			_, supported = w.verticalMove(e, 0, floor)
		}
		if supported {
			e.Flags |= PlayerAirborne
			vy = jumpSpeed
		}
	}
	if w.tick <= s.validUntil {
		speed := moveSpeed
		if s.sprint {
			speed = sprintSpeed
		}
		d := mul(s.move, speed/SimHz)
		if d.X != 0 {
			w.walk(e, Vec3{X: d.X})
		}
		if d.Z != 0 {
			w.walk(e, Vec3{Z: d.Z})
		}
	} else {
		s.sprint = false
	}
	e.Vel = mul(sub(e.Pos, old), SimHz)
	ground := w.scene.ground(e.Pos.X, e.Pos.Z)
	if e.Flags&PlayerAirborne == 0 && e.Pos.Y == ground {
		return // preserve legacy terrain movement, including slope velocity
	}
	const dt = 1.0 / SimHz
	dy := (vy - 0.5*jumpGravity*dt) * dt
	y, hit := w.verticalMove(e, dy, ground)
	e.Pos.Y, e.Vel.Y = y, vy-jumpGravity*dt
	e.Flags |= PlayerAirborne
	if hit {
		e.Vel.Y = 0
		if dy <= 0 {
			e.Flags &^= PlayerAirborne
		}
	}
}
