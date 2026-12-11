package fpsarena

import "math"

// Shot 是可展示的一次权威发射，不是命中回执。没有目标、伤害、弹体 ID 或结果字段。
type Shot struct {
	Tick, Actor uint64
	Seq         uint32
	Kind        ShotKind
	Start, End  Vec3 // 世界坐标，米。零长度表示只能展示枪口。
}

type ShotKind byte

const (
	ShotFire         ShotKind = 1
	ShotBolt         ShotKind = 2
	ShotOriginHeight          = eyeHeight
	MaxFireSegment            = 24.0
	MaxBoltSegment            = boltSpeed / SimHz
)

// ExecutedShot 的原始接触只用于缩短表现段，不会交给 wire。
type ExecutedShot struct {
	segment Shot
	contact uint64 // 仅当这个对象实际决定表现段终点时非零
}

func (s ExecutedShot) Shooter() uint64 { return s.segment.Actor }
func (s ExecutedShot) Origin() Vec3    { return s.segment.Start }

// Presentation 只允许显示给已获空间订阅的接收者。不可见动态接触不给终点；
// 额外的长度预算由接收者的空间边缘决定，与命中结果无关。
func (s ExecutedShot) Presentation(budget float64, spatial func(uint64) bool) Shot {
	v := s.segment
	if budget <= 0 || (s.contact != 0 && !spatial(s.contact)) {
		v.End = v.Start
	} else if d := sub(v.End, v.Start); dot(d, d) > budget*budget {
		v.End = add(v.Start, mul(d, budget/math.Sqrt(dot(d, d))))
	}
	return v
}

func (w *World) collectShot(actor uint64, seq uint32, kind ShotKind, start, delta Vec3, h hit, capFraction float64) {
	var contact uint64
	if h.ok && h.t <= capFraction {
		capFraction, contact = h.t, h.id
	}
	v := Shot{Tick: w.tick, Actor: actor, Seq: seq, Kind: kind, Start: start, End: add(start, mul(delta, capFraction))}
	*w.shotSink = append(*w.shotSink, ExecutedShot{v, contact})
}

// StepWithShots 与 Step 运行同一步；仅此调用收集已执行发射（每席每步最多一次）。
// 返回切片归调用者；普通 Step 和 Snapshot 均不创建、复制或保留这份表现数据。
func (w *World) StepWithShots() (Snapshot, []ExecutedShot) {
	var shots []ExecutedShot
	w.shotSink = &shots
	s := w.Step()
	w.shotSink = nil
	return s, shots
}
