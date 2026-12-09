package fpsrep

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

const (
	headerSize  = 52
	trailerSize = 4
	maxRecords  = 2 * maxObjects
	maxFrame    = 4 << 20
	version     = 1
)
const (
	put    byte = 1
	patch  byte = 2
	remove byte = 3
)

var le = binary.LittleEndian
var crcTable = crc32.MakeTable(crc32.Castagnoli)

type sent struct {
	value   packed
	tick    uint64
	tier    uint8
	spatial bool // 仅空间入场可获得 110 m 离场滞回，战斗授权本身不会获得。
}
type record struct {
	id             uint64
	value          packed
	op, tier, mask byte
}

// Encoder 一条可靠有序连接一个，零值可用，不支持同连接并发。Encode 成功即提交发送游标；
// 后续写失败/消息被丢弃时务必连同连接丢弃 Encoder，重连首包必须重新建基线。
type Encoder struct {
	mode              Mode
	epoch, tick, seat uint64
	sum               uint32
	last, spare       map[uint64]sent
	records           []record
}

func (e *Encoder) Encode(i *Index, seat uint64, mode Mode) ([]byte, error) {
	if e == nil || i == nil || modeByte(mode) == 0 {
		return nil, errors.New("fpsrep: invalid index, encoder or mode")
	}
	n, ok := i.byID[seat]
	if !ok || i.all[n].data.kind != fpsarena.Player {
		return nil, errors.New("fpsrep: seat is not a live player entity")
	}
	if e.mode != "" && e.epoch == i.epoch && i.tick <= e.tick {
		return nil, errors.New("fpsrep: tick did not advance")
	}
	same := e.mode == mode && e.epoch == i.epoch && e.seat == seat
	full := !same || mode == GlobalFull || mode == AOIFull
	var out []byte
	if mode == GlobalFull {
		i.globalOnce.Do(func() {
			rs := make([]record, 0, len(i.all))
			for _, b := range i.all {
				rs = append(rs, record{id: b.id, value: b.data, op: put, tier: TierHot, mask: 255})
			}
			i.global = frame(rs, mode, true, i.epoch, i.tick, 0, 0, 0)
		})
		out = bytes.Clone(i.global)
		e.last = nil
		e.spare = nil
	} else {
		prev := e.last
		if !same {
			prev = nil
		}
		next := e.spare
		if next == nil {
			next = make(map[uint64]sent, len(prev))
		} else {
			clear(next)
		}
		rs := e.records[:0]
		i.visit(i.all[n], prev, mode, func(b entry, tier uint8, spatial bool) {
			old, known := prev[b.id]
			r := record{id: b.id, value: b.data, tier: tier}
			if full || !known || b.data.kind != old.value.kind {
				r.op = put
				r.mask = 255
			} else {
				// 以最后一次实际采样计时。入场、升/降档及 HP/flags 变化跳过节流，立即发送同 tick 的完整逻辑样本。
				if mode == TieredDelta && tier != TierHot && old.tier == tier && old.value.hp == b.data.hp && old.value.flags == b.data.flags {
					interval := uint64(fpsarena.SimHz / 10)
					if tier == TierCold {
						interval = fpsarena.SimHz / 2
					}
					if i.tick-old.tick < interval {
						old.spatial = spatial
						next[b.id] = old
						return
					}
				}
				r.op = patch
				r.mask = fieldMask(old.value, b.data)
			}
			rs = append(rs, r)
			next[b.id] = sent{value: b.data, tier: tier, tick: i.tick, spatial: spatial}
		})
		if !full {
			for id := range prev {
				if _, ok := next[id]; !ok {
					rs = append(rs, record{id: id, op: remove})
				}
			}
		}
		var base uint64
		var sum uint32
		if !full {
			base = e.tick
			sum = e.sum
		}
		out = frame(rs, mode, full, i.epoch, i.tick, base, seat, sum)
		e.last, e.spare, e.records = next, e.last, rs[:0]
	}
	e.mode, e.epoch, e.tick, e.seat, e.sum = mode, i.epoch, i.tick, seat, le.Uint32(out[len(out)-trailerSize:])
	return out, nil
}

func fieldMask(a, b packed) byte {
	var mask byte
	for j, v := range b.motion {
		if a.motion[j] != v {
			mask |= 1 << j
		}
	}
	if a.hp != b.hp {
		mask |= 1 << 6
	}
	if a.flags != b.flags {
		mask |= 1 << 7
	}
	return mask
}

func frame(rs []record, mode Mode, full bool, epoch, tick, base, seat uint64, baseSum uint32) []byte {
	slices.SortFunc(rs, func(a, b record) int { return cmp.Compare(a.id, b.id) })
	capHint := headerSize + trailerSize + 8*len(rs)
	if full {
		capHint = headerSize + trailerSize + 32*len(rs)
	}
	b := make([]byte, headerSize, capHint)
	copy(b, "FPSR")
	b[4] = version
	b[5] = modeByte(mode)
	if full {
		b[6] = 1
	}
	le.PutUint64(b[8:], epoch)
	le.PutUint64(b[16:], tick)
	le.PutUint64(b[24:], base)
	le.PutUint64(b[32:], seat)
	le.PutUint32(b[40:], baseSum)
	le.PutUint32(b[44:], uint32(len(rs)))
	for _, r := range rs {
		b = append(b, r.op|r.tier<<2)
		b = binary.AppendUvarint(b, r.id)
		switch r.op {
		case remove:
			continue
		case put:
			b = append(b, byte(r.value.kind))
		case patch:
			b = append(b, r.mask)
		}
		for j, v := range r.value.motion {
			if r.mask&(1<<j) != 0 {
				b = le.AppendUint32(b, uint32(v))
			}
		}
		if r.mask&(1<<6) != 0 {
			b = le.AppendUint16(b, uint16(r.value.hp))
		}
		if r.mask&(1<<7) != 0 {
			b = le.AppendUint16(b, r.value.flags)
		}
	}
	le.PutUint32(b[48:], uint32(len(b)-headerSize))
	return le.AppendUint32(b, crc32.Checksum(b, crcTable))
}
