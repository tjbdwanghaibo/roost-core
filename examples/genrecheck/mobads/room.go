// Package mobads 是单房间 5v5 DS 的可执行测试切片，不是 Lockstep 或 Gate 入口。
package mobads

import (
	"encoding/binary"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	"github.com/tjbdwanghaibo/roost-core/infra/base/spatial"
)

const (
	seats       = 10
	units       = 2 * seats
	step        = 1
	strike      = 2
	health      = 10000
	initialMana = 2000
)

var be = binary.BigEndian

type intent struct {
	seq        uint32
	op, target byte
	dx         int8
}
type body struct {
	at   spatial.Point
	life combat.Combatant
}
type impact struct {
	target byte
	damage uint16
}
type room struct {
	tick          uint32
	aoi           *spatial.BlockIndex
	bodies        [units + 1]body // 1..10 为英雄；11..20 为固定陪练兵/野怪。
	seen, applied [seats + 1]uint32
	mana          [seats + 1]uint16
	hits          [seats + 1]impact // 只发当前 tick 的命中，不发指令或全局事件表。
}

func lanePoint(id int) spatial.Point {
	x := [...]int64{100, 220, 340, 350, 60, 109, 229, 420, 430, 700}
	y := [...]int64{100, 200, 300, 300, 450, 100, 200, 300, 300, 450}
	return spatial.Point{X: x[id-1], Y: y[id-1]}
}
func newRoom(fight bool) (*room, error) {
	a, err := spatial.NewBlockIndex(spatial.Rect{Max: spatial.Point{X: 1024, Y: 1024}}, 32)
	if err != nil {
		return nil, err
	}
	r := &room{aoi: a, tick: 1}
	for id := 1; id <= units; id++ {
		p := lanePoint((id-1)%seats + 1)
		if id > seats {
			p.X += 3
		} else {
			r.mana[id] = initialMana
			if fight {
				p = spatial.Point{X: int64(250 + (id-1)%5), Y: int64(600 + (id-1)/5*5)}
			}
		}
		r.bodies[id] = body{p, combat.Combatant{Alive: true, Health: health, MaxHealth: health, Armor: 20}}
		if !a.Add(int64(id), p) {
			return nil, fmt.Errorf("cannot index unit %d", id)
		}
	}
	return r, nil
}

// 阵营共享五个英雄的 AOI；队友本身始终可见。只在服务器使用此集合。
func (r *room) sight(team int) (v [units + 1]bool) {
	for id := team*5 + 1; id <= team*5+5; id++ {
		v[id] = true
		at := r.bodies[id].at
		for _, n := range r.aoi.QueryRadius(at, 25) {
			if spatial.WithinDistance(at, r.bodies[n].at, 24) {
				v[n] = true
			}
		}
	}
	return
}
func (r *room) move(id int, p spatial.Point) error {
	if !r.aoi.Move(int64(id), r.bodies[id].at, p) {
		return fmt.Errorf("cannot move unit %d", id)
	}
	r.bodies[id].at = p
	return nil
}

// seat 只取连接绑定，不在意图里。已消费序号留在房间，不随重连重置。
func (r *room) apply(seat int, c intent) error {
	if c.seq == 0 || c.seq != r.seen[seat]+1 {
		return nil
	}
	r.seen[seat] = c.seq
	b := &r.bodies[seat]
	if !b.life.Alive {
		return nil
	}
	switch c.op {
	case step:
		if (c.dx != 1 && c.dx != -1) || c.target != 0 {
			return nil
		}
		p := b.at
		p.X += int64(c.dx)
		if !r.aoi.Bounds().Contains(p) {
			return nil
		}
		if err := r.move(seat, p); err != nil {
			return err
		}
	case strike:
		id := int(c.target)
		team := (seat - 1) / 5
		if c.dx != 0 || id < 1 || id > units || (id <= seats && (id-1)/5 == team) || r.mana[seat] == 0 || !r.sight(team)[id] {
			return nil
		}
		target := &r.bodies[id]
		if !spatial.WithinDistance(b.at, target.at, 16) {
			return nil
		}
		out, ok := combat.ResolveDamage(&b.life, &target.life, combat.DamageInput{Type: combat.DamageTypePhysical, Amount: 12}, nil)
		if !ok || out.HealthDamage == 0 {
			return nil
		}
		r.mana[seat]--
		r.hits[seat] = impact{c.target, uint16(out.HealthDamage)}
	default:
		return nil
	}
	r.applied[seat] = c.seq
	return nil
}

const (
	public  = 1
	private = 2
	hit     = 3
)

// 每组件至多 6 字节；actor 的私有序号/法力不是世界公开状态；事件的两端都要可见。
type fields [4]string
type view [units + 1]fields

func (r *room) projection(seat int, v [units + 1]bool, full bool) (out view) {
	for id := 1; id <= units; id++ {
		if !v[id] {
			continue
		}
		b := r.bodies[id]
		var data [6]byte
		be.PutUint16(data[0:], uint16(b.at.X))
		be.PutUint16(data[2:], uint16(b.at.Y))
		be.PutUint16(data[4:], uint16(b.life.Health))
		out[id][public] = string(data[:])
		if id == seat {
			be.PutUint32(data[:], r.applied[id])
			be.PutUint16(data[4:], r.mana[id])
			out[id][private] = string(data[:])
		}
		if !full && id <= seats {
			h := r.hits[id]
			if h.target != 0 && v[h.target] {
				data[0] = h.target
				be.PutUint16(data[1:], h.damage)
				out[id][hit] = string(data[:3])
			}
		}
	}
	return
}

type stream struct {
	last  view
	tick  uint32
	epoch uint32
}

// 先造该席投影，再与该连接已发送的投影求差。remove 只引用原先已发的对象。
func (s *stream) encode(r *room, seat int, v [units + 1]bool) ([]byte, error) {
	full := s.tick == 0
	next := r.projection(seat, v, full)
	f := frame.Frame{SnapshotMeta: frame.SnapshotMeta{StreamID: uint64(seat), Epoch: s.epoch, Tick: r.tick, SchemaVersion: 1}, Kind: frame.Delta, BaseTick: s.tick}
	if full {
		f.Kind = frame.Full
	}
	for id := 1; id <= units; id++ {
		cur, prev := next[id], s.last[id]
		if cur == prev && cur[hit] == "" {
			continue
		}
		obj := frame.ObjectDelta{Ref: frame.ObjectRef{ID: uint16(id), Generation: 1}, Operation: frame.ObjectUpdate}
		switch {
		case cur[public] == "":
			obj.Operation = frame.ObjectRemove
		case prev[public] == "":
			obj.Operation = frame.ObjectCreate
			obj.Archetype = 1
			if id > seats {
				obj.Archetype = 2
			}
		}
		if obj.Operation != frame.ObjectRemove {
			for kind := public; kind <= hit; kind++ {
				if cur[kind] == prev[kind] && !(kind == hit && cur[hit] != "") {
					continue
				}
				field := frame.ComponentDelta{TypeID: uint16(kind), Operation: frame.ComponentRemove}
				if cur[kind] != "" {
					field.Operation = frame.ComponentSet
					field.SchemaVersion = 1
					field.Data = []byte(cur[kind])
				}
				obj.Components = append(obj.Components, field)
			}
		}
		f.Objects = append(f.Objects, obj)
	}
	raw, err := frame.Encode(f, frame.DefaultLimits())
	if err == nil {
		s.last = next
		s.tick = r.tick
	}
	return raw, err
}

func (c intent) bytes() []byte {
	b := make([]byte, 7)
	be.PutUint32(b, c.seq)
	b[4], b[5], b[6] = c.op, c.target, byte(c.dx)
	return b
}
func parseIntent(b []byte) (intent, error) {
	if len(b) != 7 {
		return intent{}, fmt.Errorf("intent length %d", len(b))
	}
	return intent{be.Uint32(b), b[4], b[5], int8(b[6])}, nil
}
