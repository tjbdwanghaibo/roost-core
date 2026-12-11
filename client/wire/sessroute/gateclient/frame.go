package gateclient

import (
	"encoding/binary"
	"maps"
	"math"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

var be = binary.BigEndian

// Frame is an immutable-in-time, caller-owned view. For delayed rendering pass
// the original event to Client.Dispatch; never resolve its tag again.
type Frame struct {
	WorldEpoch, Tick                   uint64
	SourceUnixNano                     int64
	Objects                            map[uint64]fpsrep.Sample
	Events                             []fpsarena.Event
	Shots                              []fpsarena.Shot
	BodyBytes, PayloadBytes, WireBytes int
}

// Peel the two FPS outer update layouts. FPSR CRC, base checksum, records and
// per-object updates are decoded by the same fpsrep.Decoder as the direct link.
func decodeFrame(d *fpsrep.Decoder, a sessroute.Admission, body []byte) (Frame, error) {
	bad := sessroute.ErrWire
	var f Frame
	p := body
	f.BodyBytes = len(p)
	if a.FrameMode == sessroute.FrameShots {
		if len(p) < 2 {
			return Frame{}, bad
		}
		n := int(be.Uint16(p))
		p = p[2:]
		if n > 256 || n > len(p)/45 {
			return Frame{}, bad
		}
		vec := func(p []byte) fpsarena.Vec3 {
			return fpsarena.Vec3{X: float64(int32(be.Uint32(p))) / 1000, Y: float64(int32(be.Uint32(p[4:]))) / 1000, Z: float64(int32(be.Uint32(p[8:]))) / 1000}
		}
		for range n {
			s := fpsarena.Shot{Tick: be.Uint64(p), Actor: be.Uint64(p[8:]), Seq: be.Uint32(p[16:]), Kind: fpsarena.ShotKind(p[20]), Start: vec(p[21:]), End: vec(p[33:])}
			p = p[45:]
			limit := float64(fpsarena.MaxFireSegment)
			if s.Kind == fpsarena.ShotBolt {
				limit = fpsarena.MaxBoltSegment
			} else if s.Kind != fpsarena.ShotFire {
				return Frame{}, bad
			}
			dx, dy, dz := s.End.X-s.Start.X, s.End.Y-s.Start.Y, s.End.Z-s.Start.Z
			if s.Seq == 0 || s.Actor == 0 || s.Tick == 0 || dx*dx+dy*dy+dz*dz > (limit+.002)*(limit+.002) || (len(f.Shots) > 0 && s.Tick < f.Shots[len(f.Shots)-1].Tick) {
				return Frame{}, bad
			}
			f.Shots = append(f.Shots, s)
		}
	}
	if len(p) < 14 {
		return Frame{}, bad
	}
	f.SourceUnixNano = int64(be.Uint64(p))
	nr := be.Uint32(p[8:])
	ne := int(be.Uint16(p[12:]))
	p = p[14:]
	if f.SourceUnixNano <= 0 || uint64(nr) > uint64(len(p)) || nr < 56 || ne > 4096 {
		return Frame{}, bad
	}
	rep := p[:nr]
	p = p[nr:]
	le := binary.LittleEndian
	t := le.Uint64(rep[16:])
	if le.Uint64(rep[8:]) != a.WorldEpoch || le.Uint64(rep[32:]) != a.Seat || t == 0 || t%2 != 0 || (d.Tick == 0 && rep[6] != 1) || (d.Tick > 0 && (d.Tick > math.MaxUint64-2 || t != d.Tick+2)) {
		return Frame{}, bad
	}
	for range ne {
		if len(p) < 29 {
			return Frame{}, bad
		}
		l := int(p[28])
		if l == 0 || l > len(p)-29 {
			return Frame{}, bad
		}
		e := fpsarena.Event{Tick: be.Uint64(p), Actor: be.Uint64(p[8:]), Target: be.Uint64(p[16:]), Seq: be.Uint32(p[24:]), Kind: string(p[29 : 29+l])}
		if (e.Actor != a.Seat && e.Target != a.Seat) || e.Tick < t-1 || e.Tick > t || (len(f.Events) > 0 && e.Tick < f.Events[len(f.Events)-1].Tick) {
			return Frame{}, bad
		}
		f.Events = append(f.Events, e)
		p = p[29+l:]
	}
	if len(p) != 0 {
		return Frame{}, bad
	}
	if err := d.Apply(rep); err != nil {
		return Frame{}, err
	}
	for _, s := range f.Shots {
		if s.Tick < t-1 || s.Tick > t || d.Objects[s.Actor].Kind != fpsarena.Player {
			return Frame{}, bad
		}
	}
	f.WorldEpoch = d.Epoch
	f.Tick = t
	f.Objects = maps.Clone(d.Objects)
	return f, nil
}

// InputBody encodes the same 53-byte intent as the direct FPS protocol; no
// legacy type or length prefix. The caller supplies an authoritative sequence.
func InputBody(in fpsarena.Input) ([]byte, error) {
	var flags byte
	switch in.Action {
	case "":
	case "fire":
		flags = 1
	case "bolt":
		flags = 2
	case "use":
		flags = 3
	default:
		return nil, sessroute.ErrWire
	}
	x, z := in.MoveX, in.MoveZ
	if in.Navigate {
		if in.Sprint || x != 0 || z != 0 {
			return nil, sessroute.ErrWire
		}
		flags |= 0x40
		x, z = in.GoalX, in.GoalZ
	} else if in.GoalX != 0 || in.GoalZ != 0 {
		return nil, sessroute.ErrWire
	}
	if in.Jump {
		flags |= 0x80
	}
	if in.Sprint {
		flags |= 0x20
	}
	p := make([]byte, sessroute.InputSize)
	be.PutUint32(p, in.Seq)
	p[4] = flags
	be.PutUint64(p[5:], in.SeenTick)
	for i, x := range [...]float64{x, z, in.Aim.X, in.Aim.Y, in.Aim.Z} {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, sessroute.ErrWire
		}
		be.PutUint64(p[13+8*i:], math.Float64bits(x))
	}
	return p, nil
}
