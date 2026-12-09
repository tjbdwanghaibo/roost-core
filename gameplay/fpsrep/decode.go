package fpsrep

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"maps"
	"math/bits"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// Decoder 一条可靠有序流一个，零值可用。公开视图只读；Apply 被拒时，旧视图和基线都不变。
type Decoder struct {
	Epoch, Tick uint64
	Objects     map[uint64]Sample
	mode        Mode
	seat        uint64
	sum         uint32
}

var (
	errHeader   = errors.New("fpsrep: invalid frame envelope")
	errBaseline = errors.New("fpsrep: missing or mismatched baseline")
	errRecord   = errors.New("fpsrep: invalid object record")
)

func (d *Decoder) Apply(b []byte) error {
	if d == nil || len(b) < headerSize+trailerSize || len(b) > maxFrame || string(b[:4]) != "FPSR" || b[4] != version || b[6] > 1 || b[7] != 0 {
		return errHeader
	}
	mode := modeFor(b[5])
	full := b[6] == 1
	epoch, tick, base, seat := le.Uint64(b[8:]), le.Uint64(b[16:]), le.Uint64(b[24:]), le.Uint64(b[32:])
	baseSum := le.Uint32(b[40:])
	num := le.Uint32(b[44:])
	payload := b[headerSize : len(b)-trailerSize]
	sum := le.Uint32(b[len(b)-trailerSize:])
	if mode == "" || (mode == GlobalFull) != (seat == 0) || num > maxRecords || le.Uint32(b[48:]) != uint32(len(payload)) || num > uint32(len(payload)/2) || crc32.Checksum(b[:len(b)-trailerSize], crcTable) != sum {
		return errHeader
	}
	if d.mode != "" && epoch == d.Epoch && tick <= d.Tick {
		return errBaseline
	}
	var next map[uint64]Sample
	if full {
		if base != 0 || baseSum != 0 || num > maxObjects || num > uint32(len(payload)/31) {
			return errHeader
		}
		next = make(map[uint64]Sample, int(num))
	} else {
		if (mode != AOIDelta && mode != TieredDelta) || d.mode != mode || d.seat != seat || d.Epoch != epoch || base != d.Tick || baseSum != d.sum {
			return errBaseline
		}
		next = maps.Clone(d.Objects)
	}
	var previous uint64
	deletes := 0
	for range num {
		if len(payload) < 2 {
			return errRecord
		}
		tag := payload[0]
		op, tier := tag&3, tag>>2
		payload = payload[1:]
		id, n := binary.Uvarint(payload)
		if n <= 0 || (n > 1 && payload[n-1] == 0) || id <= previous || tier > TierCold || (mode != TieredDelta && tier != TierHot) || (full && op != put) {
			return errRecord
		}
		previous = id
		payload = payload[n:]
		obj, exists := next[id]
		if op == remove {
			if !exists || tier != 0 {
				return errRecord
			}
			delete(next, id)
			deletes++
			continue
		}
		if len(payload) == 0 {
			return errRecord
		}
		mask := payload[0]
		payload = payload[1:]
		switch op {
		case put:
			k := fpsarena.Kind(mask)
			if !validKind(k) || (exists && k == obj.Kind) {
				return errRecord
			}
			obj = Sample{Entity: fpsarena.Entity{ID: id, Kind: k}}
			mask = 255
		case patch:
			if !exists {
				return errBaseline
			}
		default:
			return errRecord
		}
		required := 4*bits.OnesCount8(mask&63) + 2*bits.OnesCount8(mask>>6)
		if len(payload) < required {
			return errRecord
		}
		fields := [6]*float64{&obj.Pos.X, &obj.Pos.Y, &obj.Pos.Z, &obj.Vel.X, &obj.Vel.Y, &obj.Vel.Z}
		for j, f := range fields {
			if mask&(1<<j) != 0 {
				*f = float64(int32(le.Uint32(payload))) / 1000
				payload = payload[4:]
			}
		}
		if mask&(1<<6) != 0 {
			obj.HP = int16(le.Uint16(payload))
			payload = payload[2:]
		}
		if mask&(1<<7) != 0 {
			obj.Flags = le.Uint16(payload)
			payload = payload[2:]
		}
		obj.SourceTick = tick
		obj.Tier = tier
		next[id] = obj
	}
	if len(payload) != 0 || len(next) > maxObjects || (mode == AOIDelta && len(next)+deletes != int(num)) {
		return errRecord
	}
	if seat != 0 {
		me, ok := next[seat]
		if !ok || me.Kind != fpsarena.Player || me.Tier != TierHot || me.SourceTick != tick {
			return errRecord
		}
	}
	d.Objects, d.Epoch, d.Tick, d.mode, d.seat, d.sum = next, epoch, tick, mode, seat, sum
	return nil
}
