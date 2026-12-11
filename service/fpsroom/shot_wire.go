package fpsroom

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// 三种独立消息类型显式选择表现流。token、welcome、input 和内嵌 FPSR 内容不变。
const (
	shotHello   byte = 0x15
	shotWelcome byte = 0x16
	shotUpdate  byte = 0x17
	maxShots         = 2 * 128 // two simulation steps; at most one executed weapon per player per step
	shotSize         = 45      // BE tick:u64, actor:u64, seq:u32, kind:u8, 6 x i32 mm
)

func putShot(p []byte, v fpsarena.Shot) bool {
	if v.Tick == 0 || v.Actor == 0 || v.Seq == 0 || (v.Kind != fpsarena.ShotFire && v.Kind != fpsarena.ShotBolt) {
		return false
	}
	be.PutUint64(p, v.Tick)
	be.PutUint64(p[8:], v.Actor)
	be.PutUint32(p[16:], v.Seq)
	p[20] = byte(v.Kind)
	for i, x := range [...]float64{v.Start.X, v.Start.Y, v.Start.Z, v.End.X, v.End.Y, v.End.Z} {
		mm := math.Round(x * 1000)
		if !(mm >= math.MinInt32 && mm <= math.MaxInt32) {
			return false
		}
		be.PutUint32(p[21+4*i:], uint32(int32(mm)))
	}
	return true
}

func splitShots(p []byte) ([]byte, []fpsarena.Shot, error) {
	if len(p) < 2 {
		return nil, nil, errWire
	}
	n := int(be.Uint16(p))
	p = p[2:]
	if n > maxShots || n > len(p)/shotSize {
		return nil, nil, errWire
	}
	var shots []fpsarena.Shot
	if n != 0 {
		shots = make([]fpsarena.Shot, n)
	}
	vec := func(p []byte) fpsarena.Vec3 {
		return fpsarena.Vec3{X: float64(int32(be.Uint32(p))) / 1000, Y: float64(int32(be.Uint32(p[4:]))) / 1000, Z: float64(int32(be.Uint32(p[8:]))) / 1000}
	}
	for i := range shots {
		v := fpsarena.Shot{Tick: be.Uint64(p), Actor: be.Uint64(p[8:]), Seq: be.Uint32(p[16:]), Kind: fpsarena.ShotKind(p[20]), Start: vec(p[21:]), End: vec(p[33:])}
		cap := float64(fpsarena.MaxFireSegment)
		if v.Kind == fpsarena.ShotBolt {
			cap = fpsarena.MaxBoltSegment
		} else if v.Kind != fpsarena.ShotFire {
			return nil, nil, errWire
		}
		dx, dy, dz := v.End.X-v.Start.X, v.End.Y-v.Start.Y, v.End.Z-v.Start.Z
		// Independent mm rounding of both endpoints: < sqrt(3) mm of length error.
		if v.Tick == 0 || v.Seq == 0 || v.Actor == 0 || dx*dx+dy*dy+dz*dz > (cap+.002)*(cap+.002) || (i > 0 && shots[i-1].Tick > v.Tick) {
			return nil, nil, errWire
		}
		shots[i] = v
		p = p[shotSize:]
	}
	return p, shots, nil
}
