package fpsnpc_test

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsnpc"
)

func crosses(a, b, plane float64) bool { return a < plane && b >= plane || a >= plane && b < plane }

// The actual wall-centre plane, within its open jambs and below its lintel,
// not just a position inside a hall or an input pointing toward the door.
func throughDoor(a, b fpsarena.Vec3, solids []fpsarena.ComplexSolid) bool {
	for _, v := range solids {
		if v.Role != "lintel" || max(a.Y, b.Y) >= v.Min.Y {
			continue
		}
		x, z := (a.X+b.X)/2, (a.Z+b.Z)/2
		if v.Max.X-v.Min.X < v.Max.Z-v.Min.Z {
			if z > v.Min.Z && z < v.Max.Z && crosses(a.X, b.X, (v.Min.X+v.Max.X)/2) {
				return true
			}
		} else if x > v.Min.X && x < v.Max.X && crosses(a.Z, b.Z, (v.Min.Z+v.Max.Z)/2) {
			return true
		}
	}
	return false
}

func stoppedAtWall(s fpsarena.Shot, solids []fpsarena.ComplexSolid) bool {
	const eps = 1e-7
	front := func(start, end, lo, hi float64) bool {
		return start < lo && math.Abs(end-lo) < eps || start > hi && math.Abs(end-hi) < eps
	}
	o, p := s.Start, s.End
	for _, v := range solids {
		lo, hi := v.Min, v.Max
		if v.Role != "wall" || p.X < lo.X-eps || p.X > hi.X+eps || p.Y < lo.Y-eps || p.Y > hi.Y+eps || p.Z < lo.Z-eps || p.Z > hi.Z+eps {
			continue
		}
		if front(o.X, p.X, lo.X, hi.X) || front(o.Z, p.Z, lo.Z, hi.Z) || front(o.Y, p.Y, lo.Y, hi.Y) {
			return true // near face, not the far end of a penetrated wall
		}
	}
	return false
}

// Remove only the other seats from each lookup, so a bad corner can't be
// hidden by the actor dying there. Allow reaching the first observed node,
// then one complete loop, including up to one decision interval per corner.
// Every seat must return to that node in forward order at route height.
func TestPatrolCompletesEveryCircuit(t *testing.T) {
	w := complexWorld(t)
	brain := fpsnpc.Brain{Profile: "sustain"}
	type tracker struct {
		route  []fpsarena.Vec3
		first  int
		passed int
		seq    uint32
	}
	var seats [103]tracker
	steps := 0
	for id := 3; id <= 102; id++ {
		r := fpsarena.ComplexRoute(uint64(id))
		if len(r) < 3 {
			t.Fatalf("seat %d lacks a circuit", id)
		}
		seats[id] = tracker{route: r, first: -1}
		var length, longestEdge float64
		for i, a := range r {
			b := r[(i+1)%len(r)]
			edge := math.Hypot(a.X-b.X, a.Z-b.Z)
			length += edge
			longestEdge = max(longestEdge, edge)
		}
		steps = max(steps, int(math.Ceil((length+longestEdge)/5.16*fpsarena.SimHz))+6*(len(r)+2))
	}
	prev := w.Snapshot()
	for range steps {
		for id := uint64(3); id <= 102; id++ {
			in, ok := brain.Input(id, prev.Tick, func(q uint64) (fpsarena.Entity, bool) {
				if q == id {
					return w.NPCEntity(q)
				}
				return fpsarena.Entity{}, false
			})
			if ok {
				seats[id].seq++
				in.Seq = seats[id].seq
				if in.Action != "" || w.Submit(id, in) != nil {
					t.Fatalf("invalid solo patrol intent %+v", in)
				}
			}
		}
		prev = w.Step()
		for id := 3; id <= 102; id++ {
			s := &seats[id]
			if s.passed == len(s.route)+1 {
				continue
			}
			p := prev.Entities[id-1].Pos
			reached := func(q fpsarena.Vec3) bool {
				return math.Abs(q.Y-p.Y) < .05 && math.Hypot(q.X-p.X, q.Z-p.Z) < .1
			}
			if s.first < 0 {
				for i, q := range s.route {
					if reached(q) {
						s.first, s.passed = i, 1
						break
					}
				}
			} else if reached(s.route[(s.first+s.passed)%len(s.route)]) {
				s.passed++
			}
		}
	}
	for id := 3; id <= 102; id++ {
		if s := seats[id]; s.passed != len(s.route)+1 {
			t.Errorf("seat %d reached %d/%d stops including loop closure, ended at %+v", id, s.passed, len(s.route)+1, prev.Entities[id-1].Pos)
		}
	}
}
