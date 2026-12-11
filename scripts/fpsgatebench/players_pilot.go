package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute/gateclient"
	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

type playerPad struct {
	Pos   arena.Vec3
	Goals []arena.Vec3
}

func playerPads(dir string, n int) ([]playerPad, error) {
	b, e := os.ReadFile(filepath.Join(dir, "placements.json"))
	if e != nil {
		return nil, e
	}
	var m struct{ Hotspot []playerPad }
	if e = json.Unmarshal(b, &m); e != nil {
		return nil, e
	}
	if len(m.Hotspot) < n {
		return nil, fmt.Errorf("hotspot has %d placements, need %d", len(m.Hotspot), n)
	}
	for i, p := range m.Hotspot[:n] {
		if len(p.Goals) < 2 {
			return nil, fmt.Errorf("hotspot seat %d lacks two local goals", i+1)
		}
	}
	return m.Hotspot[:n], nil
}

type gatePilot struct {
	id                          uint64
	pad                         playerPad
	goal                        int
	probeTick, dodgeTill, shots uint64
	turns                       int
	probe                       arena.Vec3
}

// Crosscourt 的逐席目标和堵墙侧移；绝不从 owner 或别的玩家读取状态。
func (p *gatePilot) move(t uint64, pos arena.Vec3) (x, z float64) {
	count := len(p.pad.Goals) + 1
	if p.probeTick == 0 || t-p.probeTick >= 24 {
		if p.probeTick != 0 && math.Hypot(pos.X-p.probe.X, pos.Z-p.probe.Z) < .2 {
			p.goal = (p.goal + 1) % count
			p.turns++
			p.dodgeTill = t + 20
		}
		p.probeTick, p.probe = t, pos
	}
	for range count {
		g := p.pad.Pos
		if p.goal < len(p.pad.Goals) {
			g = p.pad.Goals[p.goal]
		}
		x, z = g.X-pos.X, g.Z-pos.Z
		if d := math.Hypot(x, z); d > .55 {
			x, z = x/d, z/d
			break
		}
		p.goal = (p.goal + 1) % count
		x, z = 0, 0
	}
	if x == 0 && z == 0 {
		a := float64(p.id+t/30) * 2.4
		x, z = math.Cos(a), math.Sin(a)
	}
	if t < p.dodgeTill {
		if (int(p.id)+p.turns)%2 == 0 {
			return -z, x
		}
		return z, -x
	}
	return
}
func (p *gatePilot) intent(f *gateclient.Frame, me fpsrep.Sample) (arena.Input, bool) {
	phase := p.id - 1
	if me.HP <= 0 {
		p.probeTick, p.dodgeTill = 0, 0
		return arena.Input{}, false
	}
	if f.Tick/2%2 != phase%2 {
		return arena.Input{}, false
	}
	x, z := p.move(f.Tick, me.Pos)
	in := arena.Input{SeenTick: f.Tick, MoveX: x, MoveZ: z}
	if f.Tick/2%6 != phase%6 {
		return in, true
	}
	in.Action = "fire"
	if (phase+p.shots)%4 == 3 {
		in.Action = "bolt"
	}
	p.shots++
	in.Aim = arena.Vec3{X: x, Z: z}
	best, bestID := math.Inf(1), uint64(0)
	for id, o := range f.Objects {
		if id == me.ID || o.Kind != arena.Player || o.HP <= 0 {
			continue
		}
		v := arena.Vec3{X: o.Pos.X - me.Pos.X, Y: o.Pos.Y + 1.05 - (me.Pos.Y + arena.ShotOriginHeight), Z: o.Pos.Z - me.Pos.Z}
		d := v.X*v.X + v.Y*v.Y + v.Z*v.Z
		if d > 1e-12 && (d < best || (d == best && id < bestID)) {
			best, bestID, in.Aim = d, id, v
		}
	}
	if bestID != 0 {
		n := math.Sqrt(best)
		in.Aim.X /= n
		in.Aim.Y /= n
		in.Aim.Z /= n
	}
	return in, true
}
