package fpsarena

import "errors"

// ApplyLabFixture 是本机验证场的可信 owner 操作，不是玩家 Input；只接受固定预设，
// 不开放坐标、目标席或远程传送。调用者须在 BeforeStep 内串行调用。
// reset 的是被调动的角色（含复活），不是世界、道具、输入流或复制连接。
func (w *World) ApplyLabFixture(operator uint64, verb string, site int) error {
	n := len(w.seats)
	if w.imported != nil || n < 16 || n > 80 || (operator != 1 && operator != 2) {
		return errors.New("invalid lab room or operator")
	}
	switch verb {
	case "spread", "hotspot":
		if site != 0 {
			return errors.New("unexpected lab site")
		}
	case "visit":
		if site < 1 || site > len(sites) {
			return errors.New("invalid lab station")
		}
	default:
		return errors.New("unknown lab fixture")
	}
	first, last := 0, n
	var pad Vec3
	if verb == "visit" {
		first, last = int(operator-1), int(operator)
		// Independent visitor pads, outside the front facade. Also handle a human
		// who manually walked onto the requested pad: do not stack two players.
		found := false
		for j := 0; j < 88; j++ {
			i := (j + int(operator-1)*4) % 88
			pad = add(sites[site-1], Vec3{X: float64(i%11)*1.8 - 9, Z: -18 - float64(i/11)*1.8})
			pad.Y = w.scene.ground(pad.X, pad.Z)
			b, _ := shape(Entity{Kind: Player, HP: 100, Pos: pad})
			if w.scene.walkBlocked(0, b) { // optional course boxes can occupy a fallback pad
				continue
			}
			found = true
			for _, e := range w.states[:n] {
				if e.ID != operator {
					// Dead avatars can still be rendered; reserve their floor footprint too.
					e.HP = 1
					if body, on := shape(e); on && body.overlaps(b) {
						found = false
						break
					}
				}
			}
			if found {
				break
			}
		}
		if !found {
			return errors.New("lab station has no free visitor pad")
		}
	}
	// Each historical target AND shooter must be absent from pre-teleport queries.
	// Copying the *new* pose into old history would instead authorize a hit before arrival.
	for i := first; i < last; i++ {
		p := pad
		switch verb {
		case "spread":
			p = labSpread(i, n)
		case "hotspot":
			p = labHot(i, n)
		}
		p.Y = w.scene.ground(p.X, p.Z)
		e := &w.states[i]
		w.CancelSeatTraversal(e.ID)
		e.Pos, e.Vel, e.HP, e.Flags = p, Vec3{}, 100, 0
		w.seats[i] = seatState{seq: w.seats[i].seq}
		for j := range w.history {
			if len(w.history[j].states) > i {
				w.history[j].states[i].HP = 0
			}
		}
	}
	moved := func(id uint64) bool { return id > uint64(first) && id <= uint64(last) }
	bolts := w.bolts[:0]
	for _, p := range w.bolts {
		if !moved(p.actor) {
			bolts = append(bolts, p)
		}
	}
	w.bolts = bolts
	for p := range w.hotUntil {
		if moved(p.A) || moved(p.B) {
			delete(w.hotUntil, p)
		}
	}
	events := w.events[:0]
	for _, e := range w.events {
		if !moved(e.Actor) && !moved(e.Target) {
			events = append(events, e)
		}
	}
	w.events = events
	return nil
}

// 每个活动站至少 8 人，80 人时 8 站全部有角色。先按站轮转，绝不把 1、2 席放进同一组。
// Four pairs in front of the facade: every seat has a buddy, a warm and a cold player.
// The outer pair also lets an operator walk through the 100/110 m enter/leave band.
func labSpread(i, n int) Vec3 {
	stations := min(len(sites), n/8)
	station, local := i%stations, i/stations
	corner := [...]Vec3{{X: -4, Z: -14}, {X: 30, Z: -20}, {X: 70, Z: -30}, {X: 100, Z: -25}}[local/2%4]
	if local%2 != 0 {
		corner.X += 3
		corner.Z += 1.5
	}
	corner.Z -= float64(local/8) * 3
	if station%2 != 0 {
		corner.X = -corner.X
	}
	return add(sites[station], corner)
}

func labHot(i, n int) Vec3 {
	// Place the two operators at opposite ends of the front row facing the cluster.
	cols := 1
	for cols*cols < n {
		cols++
	}
	if i == 1 {
		i = cols - 1
	} else if i == cols-1 {
		i = 1
	}
	return add(sites[0], mul(hotSpawn(i, n), 1.3))
}
