package fpsroom

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// 大端长度包括类型，不包括长度字段自身。各消息另有更严格的上限。
const (
	hello     byte = 0x11
	welcome   byte = 0x12
	inputMsg  byte = 0x13
	updateMsg byte = 0x14
	maxToken       = 128
	maxUpdate      = 1 << 20
	maxEvents      = 4096
	inputSize      = 53

	// 输入负载的 p[4]：低两位沿用原动作值，导航复用两条移动轴的位置。
	inputActionMask byte = 0x03
	inputSprint     byte = 0x20 // reserved unless this room explicitly enables it
	inputNavigate   byte = 0x40
	inputJump       byte = 0x80
)

var be = binary.BigEndian
var errWire = errors.New("fpsroom: invalid v1 frame")

func frame(kind byte, n int) []byte {
	b := make([]byte, 5+n)
	be.PutUint32(b, uint32(1+n))
	b[4] = kind
	return b
}
func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, e := w.Write(b)
		if e != nil {
			return e
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}
func readFrame(r io.Reader, kind byte, limit int) ([]byte, error) {
	p, _, err := readFrameEither(r, kind, kind, limit)
	return p, err
}
func readFrameEither(r io.Reader, kind, alternative byte, limit int) ([]byte, byte, error) {
	var h [5]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return nil, 0, e
	}
	n := be.Uint32(h[:4])
	if n < 1 || n > uint32(limit+1) || (h[4] != kind && h[4] != alternative) {
		return nil, 0, errWire
	}
	b := make([]byte, n-1)
	_, e := io.ReadFull(r, b)
	return b, h[4], e
}
func validToken(s string) bool { return len(s) > 0 && len(s) <= maxToken }

var actions = [...]string{"", "fire", "bolt", "use"}

func inputFrame(in fpsarena.Input) ([]byte, error) {
	var action int
	for action = 0; action < len(actions) && actions[action] != in.Action; action++ {
	}
	if action == len(actions) {
		return nil, errWire
	}
	flags := byte(action)
	if in.Sprint {
		if in.Navigate {
			return nil, errWire
		}
		flags |= inputSprint
	}
	if in.Jump {
		flags |= inputJump
	}
	x, z := in.MoveX, in.MoveZ
	if in.Navigate {
		if x != 0 || z != 0 {
			return nil, errWire // 目标与手动轴共享字段，不能静默丢弃其中之一。
		}
		flags |= inputNavigate
		x, z = in.GoalX, in.GoalZ
	} else if in.GoalX != 0 || in.GoalZ != 0 {
		return nil, errWire
	}
	b := frame(inputMsg, inputSize)
	p := b[5:]
	be.PutUint32(p, in.Seq)
	p[4] = flags
	be.PutUint64(p[5:], in.SeenTick)
	for i, v := range [...]float64{x, z, in.Aim.X, in.Aim.Y, in.Aim.Z} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errWire
		}
		be.PutUint64(p[13+8*i:], math.Float64bits(v))
	}
	return b, nil
}
func parseInput(p []byte, allowSprint bool) (fpsarena.Input, error) {
	var in fpsarena.Input
	allowed := inputJump | inputNavigate | inputActionMask
	if allowSprint {
		allowed |= inputSprint
	}
	if len(p) != inputSize || p[4]&^allowed != 0 || p[4]&(inputNavigate|inputSprint) == inputNavigate|inputSprint {
		return in, errWire
	}
	in.Seq = be.Uint32(p)
	in.Action = actions[p[4]&inputActionMask]
	in.Jump = p[4]&inputJump != 0
	in.Sprint = p[4]&inputSprint != 0
	in.Navigate = p[4]&inputNavigate != 0
	in.SeenTick = be.Uint64(p[5:])
	x, z := &in.MoveX, &in.MoveZ
	if in.Navigate {
		x, z = &in.GoalX, &in.GoalZ // 只是米制地面目标，不是可应用到玩家的坐标。
	}
	for i, dst := range [...]*float64{x, z, &in.Aim.X, &in.Aim.Y, &in.Aim.Z} {
		v := math.Float64frombits(be.Uint64(p[13+8*i:]))
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return in, errWire
		}
		*dst = v
	}
	return in, nil
}

// 更新：采样的 Unix 纳秒、复制负载长度、事件数、复制负载、当事人事件。
func updateFrame(stamp int64, rep []byte, ev []fpsarena.Event) ([]byte, error) {
	return encodeUpdate(stamp, rep, ev, false, nil)
}
func encodeUpdate(stamp int64, rep []byte, ev []fpsarena.Event, graphics bool, shots []fpsarena.Shot) ([]byte, error) {
	n := 14 + len(rep)
	kind := updateMsg
	if graphics {
		if len(shots) > maxShots {
			return nil, errWire
		}
		n += 2 + len(shots)*shotSize
		kind = shotUpdate
	}
	if len(ev) > maxEvents || n > maxUpdate || len(rep) == 0 {
		return nil, errWire
	}
	for _, v := range ev {
		if len(v.Kind) == 0 || len(v.Kind) > 255 {
			return nil, errWire
		}
		n += 29 + len(v.Kind)
	}
	if n > maxUpdate {
		return nil, errWire
	}
	b := frame(kind, n)
	p := b[5:]
	if graphics {
		be.PutUint16(p, uint16(len(shots)))
		p = p[2:]
		for _, v := range shots {
			if !putShot(p, v) {
				return nil, errWire
			}
			p = p[shotSize:]
		}
	}
	be.PutUint64(p, uint64(stamp))
	be.PutUint32(p[8:], uint32(len(rep)))
	be.PutUint16(p[12:], uint16(len(ev)))
	copy(p[14:], rep)
	p = p[14+len(rep):]
	for _, v := range ev {
		be.PutUint64(p, v.Tick)
		be.PutUint64(p[8:], v.Actor)
		be.PutUint64(p[16:], v.Target)
		be.PutUint32(p[24:], v.Seq)
		p[28] = byte(len(v.Kind))
		copy(p[29:], v.Kind)
		p = p[29+len(v.Kind):]
	}
	return b, nil
}
func parseUpdate(p []byte, seat uint64) (stamp int64, rep []byte, ev []fpsarena.Event, err error) {
	if len(p) < 14 {
		return 0, nil, nil, errWire
	}
	stamp = int64(be.Uint64(p))
	n := be.Uint32(p[8:])
	k := int(be.Uint16(p[12:]))
	p = p[14:]
	if stamp <= 0 || n == 0 || uint64(n) > uint64(len(p)) || k > maxEvents {
		return 0, nil, nil, errWire
	}
	rep = p[:n]
	p = p[n:]
	if k > len(p)/30 {
		return 0, nil, nil, errWire
	}
	if k > 0 {
		ev = make([]fpsarena.Event, 0, k)
	}
	for i := 0; i < k; i++ {
		if len(p) < 29 {
			return 0, nil, nil, errWire
		}
		l := int(p[28])
		if l == 0 || 29+l > len(p) {
			return 0, nil, nil, errWire
		}
		v := fpsarena.Event{Tick: be.Uint64(p), Actor: be.Uint64(p[8:]), Target: be.Uint64(p[16:]), Seq: be.Uint32(p[24:]), Kind: string(p[29 : 29+l])}
		if v.Actor != seat && v.Target != seat {
			return 0, nil, nil, errWire
		}
		ev = append(ev, v)
		p = p[29+l:]
	}
	if len(p) != 0 {
		return 0, nil, nil, errWire
	}
	return stamp, rep, ev, nil
}
