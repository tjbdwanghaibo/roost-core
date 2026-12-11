package main

// The historical Crosscourt hotspot brain is private to a package main. This
// adapter uses its placements, six cohorts, real async A* and firing cadence,
// but indexes seats by the actual roster (including smaller smoke runs). No
// goroutine per NPC, and no path or simulation result is invented by a client.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

type ownerPlace struct {
	Pos   navasset.Vec3
	Goals []navasset.Vec3
}

func ownerPlaces(cfg benchConfig) ([]ownerPlace, error) {
	b, e := os.ReadFile(filepath.Join(cfg.Level, "placements.json"))
	if e != nil {
		return nil, e
	}
	var source struct{ Hotspot []ownerPlace }
	if e = json.Unmarshal(b, &source); e != nil {
		return nil, e
	}
	if len(source.Hotspot) != 200 || cfg.Players < 1 || cfg.Players > 100 || cfg.NPCs < 1 || cfg.NPCs > 100 {
		return nil, fmt.Errorf("invalid Crosscourt hotspot roster")
	}
	places := append([]ownerPlace{}, source.Hotspot[:cfg.Players]...)
	places = append(places, source.Hotspot[100:100+cfg.NPCs]...)
	for i, p := range places {
		if len(p.Goals) < 2 {
			return nil, fmt.Errorf("hotspot seat %d has no goal pair", i+1)
		}
	}
	return places, nil
}

type ownerUnit struct {
	goals                        []navasset.Vec3
	goal, waypoint, stuck, probe int
	path                         []navasset.Vec3
	pin                          *navmanager.Snapshot
	q                            navmanager.Ticket[navmanager.RouteResult]
	cancel                       context.CancelFunc
	alive, moving, onPath        bool
	last, origin                 navasset.Vec3
	refresh, retry, shots        uint64
}

func (u *ownerUnit) clear() {
	if u.cancel != nil {
		u.cancel()
	}
	u.cancel = nil
	u.q = navmanager.Ticket[navmanager.RouteResult]{}
	u.path = nil
	u.pin = nil
	u.waypoint = 0
	u.stuck = 0
}
func (u *ownerUnit) next()               { u.goal = (u.goal + 1) % len(u.goals) }
func ownerXZ(p, q navasset.Vec3) float64 { return math.Hypot(p.X-q.X, p.Z-q.Z) }
func (u *ownerUnit) queryStart(p navasset.Vec3) navasset.Vec3 {
	if u.probe > 0 {
		d := [8][2]float64{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {.707, .707}, {-.707, .707}, {.707, -.707}, {-.707, -.707}}
		off := d[(u.probe-1)%8]
		r := .14
		if u.probe > 8 {
			r = .30
		}
		p.X += off[0] * r
		p.Z += off[1] * r
	}
	return p
}
func ownerAim(me a.Entity, view []a.Entity, humans int) (a.Vec3, bool) {
	best := math.Inf(1)
	near := false
	var target a.Entity
	for i := range view {
		e := &view[i]
		if e.ID == me.ID || e.HP <= 0 {
			continue
		}
		dx, dy, dz := e.Pos.X-me.Pos.X, e.Pos.Y-me.Pos.Y, e.Pos.Z-me.Pos.Z
		d := dx*dx + dy*dy + dz*dz
		local := i < humans && d <= 18*18
		if local && !near || local == near && d < best {
			near, best, target = local, d, *e
		}
	}
	if target.ID == 0 {
		return a.Vec3{}, false
	}
	x, y, z := target.Pos.X-me.Pos.X, target.Pos.Y+1-me.Pos.Y-a.ShotOriginHeight, target.Pos.Z-me.Pos.Z
	d := math.Sqrt(x*x + y*y + z*z)
	if d < 1e-8 {
		return a.Vec3{}, false
	}
	return a.Vec3{X: x / d, Y: y / d, Z: z / d}, true
}

// Called only on the native simulation owner. The only worker input is a
// pinned immutable nav snapshot plus two value positions. Dead/reborn seats
// and changed revisions cannot apply an outstanding result.
func (s *ownerSim) drive(t uint64, w *a.World, pin *navmanager.Snapshot) {
	for i := range s.view {
		s.view[i], _ = w.CombatSeat(uint64(i + 1))
	}
	for i := range s.units {
		u := &s.units[i]
		idx := s.cfg.Players + i
		me := s.view[idx]
		id := uint64(idx + 1)
		row := &s.delta[idx]
		p := navasset.Vec3(me.Pos)
		alive := me.HP > 0
		d := ownerXZ(p, u.last)
		if alive != u.alive || u.pin != nil && u.pin != pin || alive && d > .101 {
			if u.pin != nil {
				row.PathStale++
			}
			u.clear()
			u.retry = 0
			u.probe = 0
		} else if alive && u.moving {
			if d < .001 {
				u.stuck++
			} else {
				u.stuck = 0
			}
		}
		u.alive, u.last = alive, p
		if !alive {
			u.moving, u.onPath = false, false
			continue
		}
		send := func(in a.Input) bool {
			row.NPCInputAttempts++
			in.Seq = w.LastAcceptedSeq(id) + 1
			if err := w.Submit(id, in); err != nil {
				row.NPCSubmitRejected++
				return false
			}
			row.NPCInputAccepted++
			if in.MoveX != 0 || in.MoveZ != 0 {
				row.NPCMoveAccepted++
			}
			if in.Action != "" {
				row.NPCShotAccepted++
			}
			return true
		}
		if t%6 != uint64(i%6) {
			if u.moving && u.pin == nil && send(a.Input{}) {
				u.moving, u.onPath = false, false
			}
			continue
		}
		if u.q.Done != nil {
			select {
			case r, ok := <-u.q.Done:
				q := u.q
				u.q = navmanager.Ticket[navmanager.RouteResult]{}
				u.cancel()
				u.cancel = nil
				switch {
				case !ok || !r.Matches(pin, q.RequestID) || ownerXZ(u.origin, p) > .035 || math.Abs(u.origin.Y-p.Y) > .12:
					row.PathStale++
					u.clear()
				case r.Err != nil || len(r.Path.Waypoints) == 0 || len(r.Path.Corridor) == 0:
					row.PathFailed++
					if errors.Is(r.Err, navasset.ErrOutsideMesh) {
						u.probe = u.probe%16 + 1
					} else {
						u.probe = 0
					}
					u.clear()
					u.next()
					u.retry = t + 6*(1+id%3)
				default:
					u.path = r.Path.Waypoints
					u.waypoint, u.stuck, u.probe = 0, 0, 0
					u.refresh = t + 120 + id%43
					row.PathApplied++
				}
			default:
			}
		}
		if len(u.path) > 0 && (u.stuck >= 18 || t >= u.refresh) {
			if u.stuck >= 18 {
				u.next()
			}
			u.clear()
		}
		x, z := 0., 0.
		onPath := false
		for u.waypoint < len(u.path) {
			point := u.path[u.waypoint]
			dx, dz := point.X-p.X, point.Z-p.Z
			d := math.Hypot(dx, dz)
			if d > .055 {
				den := max(d, .6)
				x, z, onPath = dx/den, dz/den, u.waypoint > 0
				break
			}
			if math.Abs(point.Y-p.Y) > .75 {
				row.PathStale++
				break
			}
			u.waypoint++
		}
		if len(u.path) > 0 && x == 0 && z == 0 {
			u.clear()
			u.next()
			u.retry = t + 6
		}
		if u.pin == nil && t >= u.retry {
			for range len(u.goals) - 1 {
				if ownerXZ(p, u.goals[u.goal]) > .055 {
					break
				}
				u.next()
			}
			ctx, cancel := context.WithCancel(s.life)
			q, e := s.m.Navigation.TryRoute(ctx, pin, u.queryStart(p), u.goals[u.goal], .75)
			if e != nil {
				cancel()
				if errors.Is(e, navmanager.ErrBusy) {
					row.PathQueueFull++
				} else {
					row.PathFailed++
				}
				u.retry = t + 6*(1+id%3)
			} else {
				row.PathRequested++
				u.q, u.cancel, u.origin, u.pin = q, cancel, p, pin
			}
		}
		in := a.Input{MoveX: x, MoveZ: z}
		slot := t/6 + uint64(i/6)
		if slot%4 == 0 && t%180 < 174 {
			if aim, ok := ownerAim(me, s.view, s.cfg.Players); ok {
				in.Aim = aim
				in.Action = "fire"
				if (u.shots+uint64(i))%4 == 0 {
					in.Action = "bolt"
				}
			}
		}
		if send(in) {
			if in.Action != "" {
				u.shots++
			}
			u.moving, u.onPath = x != 0 || z != 0, onPath
		} else if in.Action != "" && send(a.Input{MoveX: x, MoveZ: z}) {
			u.moving, u.onPath = x != 0 || z != 0, onPath
		}
	}
}
