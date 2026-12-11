package fpsarena

const (
	battleObservers    = 2
	battleSeats        = battleObservers + 100
	battleRespawnTicks = 3 * SimHz
	battleCols         = 15
	battleRows         = 11
	battlePads         = battleCols * battleRows
)

type npcBattle struct {
	complex bool
	// Set only on a lethal authoritative impact; respawning does not advance the epoch.
	respawnAt [battleSeats]uint64
}

// NPCEntity reads a single battle seat (including the two observers), living or
// dead. The serialized owner can inspect HP after each Step or in BeforeStep
// for the preceding step: >0 -> 0 is death, 0 -> 100 is respawn. No Snapshot,
// slice copy, internal pointer or new protocol event is needed.
func (w *World) NPCEntity(id uint64) (Entity, bool) {
	if w.battle == nil || id == 0 || id > battleSeats {
		return Entity{}, false
	}
	return w.states[id-1], true
}

func (w *World) combatBodies(view []Entity) []Entity {
	if w.battle != nil {
		return view[battleObservers:] // immutable suffix, also for historical casts and swept bolts
	}
	return view
}

func (w *World) initNPCBattle() bool {
	for i := range w.seats {
		id := uint64(i + 1)
		var e Entity
		var ok bool
		if id <= battleObservers {
			p := Vec3{X: -4 + float64(i)*8, Z: -29}
			if w.battle.complex {
				p = yardPoint(p.X, lookoutHeight, 23)
			}
			e, ok = w.battleVacancy(id, p)
		} else if pad, designated := DynamicControlPad(id); w.dynamic != nil && designated {
			e, ok = w.battleVacancy(id, pad)
		} else {
			e, ok = w.npcSpawn(id)
		}
		if !ok {
			return false
		}
		w.states[i] = e
	}
	return true
}

// Start each pair at the same home centres used by its roaming brain. On an
// occupied home choose the closest safe backup pad (165 pads, 3 m apart in
// S01). The regular enumeration breaks ties independently of map iteration.
func (w *World) npcSpawn(id uint64) (Entity, bool) {
	if w.battle.complex {
		return w.switchyardSpawn(id)
	}
	i := int(id) - battleObservers - 1
	pair := i / 2
	home := Vec3{X: float64(pair%5-2)*8 + (float64(i%2)-.5)*3.6, Z: -54 + (float64(pair/5)-4.5)*3}
	if e, ok := w.battleVacancy(id, home); ok {
		return e, true
	}
	var best Entity
	var bestD float64
	for k := 0; k < battlePads; k++ {
		p := Vec3{X: -21 + 3*float64(k%battleCols), Z: -69 + 3*float64(k/battleCols)}
		d := sub(p, home)
		d2 := dot(d, d)
		if best.ID != 0 && d2 >= bestD {
			continue
		}
		if e, ok := w.battleVacancy(id, p); ok {
			best, bestD = e, d2
		}
	}
	return best, best.ID != 0
}

func (w *World) battleVacancy(id uint64, p Vec3) (Entity, bool) {
	floor := w.scene.ground(p.X, p.Z)
	spacing := 1.5
	if !w.battle.complex {
		p.Y = floor
	} else {
		spacing = yardSpawnSpacing
	}
	e := Entity{ID: id, Kind: Player, Pos: p, HP: 100}
	if p.Y != floor {
		// Keep the route's own elevation. A body under the bridge must
		// stay below it; a missing deck must never result in a floating birth.
		if y, supported := w.verticalMove(&e, 0, floor); !supported || y != p.Y {
			return Entity{}, false
		}
	}
	b, _ := shape(e)
	if w.scene.walkBlocked(0, b) {
		return Entity{}, false
	}
	for _, other := range w.states {
		if other.ID == id {
			continue
		}
		if other.Kind == Player && other.HP > 0 {
			// Reserve a little room to step out, even under an airborne player.
			dx, dz := p.X-other.Pos.X, p.Z-other.Pos.Z
			if dx*dx+dz*dz < spacing*spacing {
				return Entity{}, false
			}
		} else if ob, solid := shape(other); solid && b.overlaps(ob) {
			return Entity{}, false
		}
	}
	return e, true
}

// Called after moves, actions and projectile sweeps, before recording history:
// a fresh full-health pose is visible on due tick, not targetable a step early.
func (w *World) respawnNPCs() {
	for i := battleObservers; i < battleSeats; i++ {
		if due := w.battle.respawnAt[i]; due == 0 || due > w.tick {
			continue
		}
		id := uint64(i + 1)
		e, ok := w.npcSpawn(id)
		if !ok {
			continue // keep the corpse in place; retry next tick instead of overlapping a solid
		}
		w.restoreLife(i, e)
		w.battle.respawnAt[i] = 0
	}
}

func (w *World) restoreLife(i int, e Entity) {
	id := e.ID
	w.CancelSeatTraversal(id)
	s := &w.seats[i]
	// The sequence watermark and live-bolt quota belong to the seat, not this life.
	*s = seatState{seq: s.seq, bolts: s.bolts}
	w.states[i] = e
	for j := range w.history {
		if f := &w.history[j]; len(f.states) > i {
			f.states[i].HP = 0
		} // neither shooter nor target before birth
	}
	for p := range w.hotUntil {
		if p.A == id || p.B == id {
			delete(w.hotUntil, p)
		}
	}
}
