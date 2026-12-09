// Package fpsrep 为可靠、有序的 FPS 连接提供带 AOI 滞回和对象采样时钟的快照复制。
package fpsrep

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

type Mode string

const (
	GlobalFull  Mode = "global-full"
	AOIFull     Mode = "aoi-full"
	AOIDelta    Mode = "aoi-delta"
	TieredDelta Mode = "tiered-delta"
)

const (
	TierHot uint8 = iota
	TierWarm
	TierCold
)

const (
	maxObjects    = 65536
	maxPairs      = 4 * maxObjects
	maxHotPerSeat = 1024 // 单席上界按有效目标去重后计数；超限拒绝整个快照，不静默遗漏交战者。
	cellSize      = 64.0 // XZ 稀疏格子，无需预先分配整个地图包围盒。
	enterRadius   = 100.0
	leaveRadius   = 110.0
)

type Sample struct {
	fpsarena.Entity
	SourceTick uint64 // 最近一次实际携带该对象样本的模拟 tick，不是最近收到的帧号。
	Tier       uint8
}

type packed struct {
	motion [6]int32 // mm、mm/s
	hp     int16
	flags  uint16
	kind   fpsarena.Kind
}
type entry struct {
	id   uint64
	pos  fpsarena.Vec3 // 未量化的权威位置，避免 AOI 边界被网络精度移动。
	data packed
}
type cell struct{ x, z int }

func cellAt(x, z float64) cell {
	return cell{int(math.Floor(x / cellSize)), int(math.Floor(z / cellSize))}
}

// Index 是一次采样的独立只读世界，可跨连接并发使用。全图帧按需编码一次，AOI 路径不枚举世界。
type Index struct {
	epoch, tick uint64
	all         []entry
	byID        map[uint64]int
	grid        map[cell][]int
	hot         map[uint64]map[int]struct{} // 观察席 -> 去重后的 all 下标；由权威快照生成，不接收订阅请求。
	globalOnce  sync.Once
	global      []byte
}

// Build 由采样发布者每拍调用一次；不保留 Snapshot 的切片引用，不复制地图和事件日志。
func Build(s fpsarena.Snapshot) (*Index, error) {
	if len(s.Entities) > maxObjects || len(s.Hot) > maxPairs {
		return nil, errors.New("fpsrep: world exceeds replication bounds")
	}
	i := &Index{epoch: s.Epoch, tick: s.Tick, all: make([]entry, len(s.Entities)), byID: make(map[uint64]int, len(s.Entities)), grid: make(map[cell][]int), hot: make(map[uint64]map[int]struct{})}
	for n, e := range s.Entities {
		if e.ID == 0 || !validKind(e.Kind) {
			return nil, fmt.Errorf("fpsrep: invalid entity %d kind %d", e.ID, e.Kind)
		}
		if _, ok := i.byID[e.ID]; ok {
			return nil, fmt.Errorf("fpsrep: duplicate entity %d", e.ID)
		}
		data := packed{hp: e.HP, flags: e.Flags, kind: e.Kind}
		for k, v := range [...]float64{e.Pos.X, e.Pos.Y, e.Pos.Z, e.Vel.X, e.Vel.Y, e.Vel.Z} {
			q := math.Round(v * 1000)
			if !(q >= math.MinInt32 && q <= math.MaxInt32) {
				return nil, fmt.Errorf("fpsrep: entity %d motion field %d outside millimetre range", e.ID, k)
			}
			data.motion[k] = int32(q)
		}
		i.all[n] = entry{id: e.ID, pos: e.Pos, data: data}
		i.byID[e.ID] = n
		c := cellAt(e.Pos.X, e.Pos.Z)
		i.grid[c] = append(i.grid[c], n)
	}
	for _, p := range s.Hot {
		a, ok := i.byID[p.A]
		if !ok || i.all[a].data.kind != fpsarena.Player {
			continue
		}
		b, ok := i.byID[p.B]
		if !ok {
			continue
		}
		targets := i.hot[p.A]
		if targets == nil {
			targets = make(map[int]struct{})
			i.hot[p.A] = targets
		}
		targets[b] = struct{}{}
		if len(targets) > maxHotPerSeat {
			return nil, fmt.Errorf("fpsrep: combat interests for seat %d exceed %d", p.A, maxHotPerSeat)
		}
	}
	return i, nil
}

func validKind(k fpsarena.Kind) bool { return k >= fpsarena.Player && k <= fpsarena.Bolt }

func modeByte(m Mode) byte {
	switch m {
	case GlobalFull:
		return 1
	case AOIFull:
		return 2
	case AOIDelta:
		return 3
	case TieredDelta:
		return 4
	}
	return 0
}
func modeFor(b byte) Mode {
	switch b {
	case 1:
		return GlobalFull
	case 2:
		return AOIFull
	case 3:
		return AOIDelta
	case 4:
		return TieredDelta
	}
	return ""
}

// visit 取该席的球形空间视野与可信定向交战订阅的并集。两路只交付一次，空间滞回与订阅分开记账。
func (i *Index) visit(seat entry, prev map[uint64]sent, mode Mode, f func(entry, uint8, bool)) {
	targets := i.hot[seat.id]
	spatial := func(b entry) (float64, bool) {
		dx, dy, dz := b.pos.X-seat.pos.X, b.pos.Y-seat.pos.Y, b.pos.Z-seat.pos.Z
		d2 := dx*dx + dy*dy + dz*dz
		return d2, d2 <= enterRadius*enterRadius || (d2 <= leaveRadius*leaveRadius && prev[b.id].spatial)
	}
	for n := range targets {
		b := i.all[n]
		_, inside := spatial(b)
		f(b, TierHot, inside)
	}
	lo := cellAt(seat.pos.X-leaveRadius, seat.pos.Z-leaveRadius)
	hi := cellAt(seat.pos.X+leaveRadius, seat.pos.Z+leaveRadius)
	for z := lo.z; z <= hi.z; z++ {
		for x := lo.x; x <= hi.x; x++ {
			for _, n := range i.grid[cell{x, z}] {
				if _, already := targets[n]; already {
					continue
				}
				b := i.all[n]
				d2, visible := spatial(b)
				if !visible {
					continue
				}
				tier := TierHot
				if mode == TieredDelta && seat.id != b.id && d2 > 20*20 {
					tier = TierWarm
					if d2 > 60*60 {
						tier = TierCold
					}
				}
				f(b, tier, true)
			}
		}
	}
}
