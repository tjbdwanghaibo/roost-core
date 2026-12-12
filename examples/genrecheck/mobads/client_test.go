package mobads

import (
	"fmt"
	"net"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
)

// 客户端只照线上的 create/update/remove 应用，不包含队伍、视野或权限逻辑。
type client struct {
	net.Conn
	seat  int
	rx    *frame.Receiver
	state view
}

func dial(s *server, seat int) (*client, error) {
	c, err := net.DialTimeout("tcp4", s.addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(45 * time.Second))
	if _, err = c.Write(s.keys[seat][:]); err != nil {
		c.Close()
		return nil, err
	}
	return &client{Conn: c, seat: seat, rx: frame.NewReceiver(frame.DefaultLimits())}, nil
}

type received struct {
	frame.Frame
	size      int
	appliedAt time.Time
}

func (c *client) receive() (received, error) {
	raw, err := readPacket(c.Conn)
	if err != nil {
		return received{}, err
	}
	return c.applyRF(raw, 4+len(raw))
}

// 两种入口共用同一 Receiver、投影和计时终点；只有外层分帧及其字节数不同。
func (c *client) applyRF(raw []byte, framedSize int) (received, error) {
	var rec received
	ok, err := c.rx.Receive(raw, func(f frame.Frame) error {
		if f.Kind == frame.Full {
			c.state = view{}
		}
		for _, o := range f.Objects {
			id := int(o.Ref.ID)
			if id < 1 || id > units {
				return fmt.Errorf("unknown id %d", id)
			}
			switch o.Operation {
			case frame.ObjectRemove:
				c.state[id] = fields{}
				continue
			case frame.ObjectCreate:
				if c.state[id][public] != "" {
					return fmt.Errorf("duplicate create %d", id)
				}
			case frame.ObjectUpdate:
				if c.state[id][public] == "" {
					return fmt.Errorf("update missing %d", id)
				}
			}
			for _, d := range o.Components {
				if d.TypeID < public || d.TypeID > hit {
					return fmt.Errorf("unknown component %d", d.TypeID)
				}
				if d.Operation == frame.ComponentRemove {
					c.state[id][d.TypeID] = ""
				} else {
					want := 6
					if d.TypeID == hit {
						want = 3
					}
					if len(d.Data) != want {
						return fmt.Errorf("bad length %d", len(d.Data))
					}
					c.state[id][d.TypeID] = string(d.Data)
				}
			}
		}
		rec.Frame = f
		return nil
	})
	if err != nil || !ok {
		return rec, fmt.Errorf("apply=%v: %v", ok, err)
	}
	rec.appliedAt = time.Now()
	rec.size = framedSize
	return rec, nil
}

// 测试独立白名单来自固定场景布局，不调用房间的 sight / projection；逐个检查实际收到的线字段，
// 不从客户端状态里删任何东西。测试窗口内，微步移动不跨视野边界。
func expected(fight bool, seat, id int) bool {
	if id < 1 || id > units {
		return false
	}
	if fight {
		return id <= seats
	}
	actor := (id-1)%seats + 1
	return (seat-1)/5 == (actor-1)/5 || (actor-1)%5 < 2
}
func audit(c *client, rec received, fight bool) error {
	if rec.StreamID != uint64(c.seat) {
		return fmt.Errorf("wrong stream %d", rec.StreamID)
	}
	for _, o := range rec.Objects {
		id := int(o.Ref.ID)
		if !expected(fight, c.seat, id) {
			return fmt.Errorf("seat %d received hidden id %d", c.seat, id)
		}
		for _, d := range o.Components {
			if d.TypeID == private && id != c.seat {
				return fmt.Errorf("seat %d received private field for %d", c.seat, id)
			}
			if d.TypeID == hit && d.Operation == frame.ComponentSet && !expected(fight, c.seat, int(d.Data[0])) {
				return fmt.Errorf("visible %d exposed hidden target %d", id, d.Data[0])
			}
		}
	}
	for id := 1; id <= units; id++ {
		if (c.state[id][public] != "") != expected(fight, c.seat, id) || (c.state[id][private] != "") != (id == c.seat) {
			return fmt.Errorf("wrong replicated fields seat=%d unit=%d", c.seat, id)
		}
	}
	return nil
}
func (c *client) own() (uint32, uint16) {
	b := []byte(c.state[c.seat][private])
	return be.Uint32(b), be.Uint16(b[4:])
}
func (c *client) x(id int) int  { return int(be.Uint16([]byte(c.state[id][public]))) }
func (c *client) hp(id int) int { return int(be.Uint16([]byte(c.state[id][public])[4:])) }
func order(fight bool, seat int, seq uint32) intent {
	if fight || seq%4 == 0 {
		target := seat + 10
		if fight {
			target = (seat-1+5)%seats + 1
		}
		return intent{seq: seq, op: strike, target: byte(target)}
	}
	dir := [8]int8{-1, 1, -1, 1, 1, -1, 1, -1}
	return intent{seq: seq, op: step, dx: dir[seq%8]}
}

type traffic struct {
	Frames int `json:"frames"`
	Bytes  int `json:"bytes"`
	Max    int `json:"max_single_write_bytes"`
}

func (t *traffic) add(n int) { t.Frames++; t.Bytes += n; t.Max = max(t.Max, n) }
func (c *client) roundTrip(cmd intent, fight bool, counts *traffic) (time.Duration, error) {
	return c.observeInput(cmd, fight, cmd.bytes(), c.receive, counts.add)
}

// buf 已完成传输封包。起点紧邻底层连接 Write；只有副本上的实际变化能完成样本。
func (c *client) observeInput(cmd intent, fight bool, buf []byte, receive func() (received, error), count func(int)) (time.Duration, error) {
	seq, mana := c.own()
	if cmd.seq != seq+1 {
		return 0, fmt.Errorf("own seq %d wanted previous of %d", seq, cmd.seq)
	}
	x := c.x(c.seat)
	hp := 0
	if cmd.op == strike {
		hp = c.hp(int(cmd.target))
	}
	start := time.Now()
	n, err := c.Write(buf)
	if err != nil || n != len(buf) {
		return 0, fmt.Errorf("write input: n=%d err=%v", n, err)
	}
	for {
		rec, err := receive()
		if err != nil {
			return 0, err
		}
		if rec.Kind != frame.Delta {
			return 0, fmt.Errorf("unexpected baseline")
		}
		count(rec.size)
		if err = audit(c, rec, fight); err != nil {
			return 0, err
		}
		actual, nowMana := c.own()
		if actual < cmd.seq {
			continue
		}
		if actual != cmd.seq {
			return 0, fmt.Errorf("wrong applied seq %d", actual)
		}
		if cmd.op == step {
			if c.x(c.seat) != x+int(cmd.dx) || nowMana != mana {
				return 0, fmt.Errorf("seq %d did not apply own movement", cmd.seq)
			}
		} else {
			target := int(cmd.target)
			h := []byte(c.state[c.seat][hit])
			if c.hp(target) != hp-10 || nowMana+1 != mana || len(h) != 3 || int(h[0]) != target || be.Uint16(h[1:]) != 10 {
				return 0, fmt.Errorf("seq %d did not apply one matching hit: hp %d->%d mana %d->%d event %x", cmd.seq, hp, c.hp(target), mana, nowMana, h)
			}
		}
		return rec.appliedAt.Sub(start), nil
	}
}
