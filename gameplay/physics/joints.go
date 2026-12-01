package physics

import (
	"cmp"
	"encoding/binary"
	"errors"
	"maps"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

const MaxJointRelations = 1024
const JointRelationBytes = 50

// JointRelation 是已提交帧里的连接事实。B=0 表示世界锚点；Broken 由服务器求解器采样，
// 客户端不能据此驱动权威模拟。Anchor 是刚体局部坐标，世界端则是世界坐标。
type JointRelation struct {
	ID, A, B         uint64
	Kind             physx.JointKind
	AnchorA, AnchorB physx.Vec3
	Broken           bool
}

// JointDelta 与姿态共用接收方的 ACK 基线；这是状态复制，不保证逐个交付两次采样间的瞬时事件。
type JointDelta struct {
	Removed []uint64
	Upserts []JointRelation
}

func validateJointRelation(j JointRelation) error {
	if j.ID == 0 || j.A == 0 || j.A == j.B || (j.Kind != physx.Distance && j.Kind != physx.Hinge) {
		return errors.New("physics: invalid joint relation")
	}
	for _, anchor := range []physx.Vec3{j.AnchorA, j.AnchorB} {
		for _, v := range anchor {
			cm := math.Round(float64(v) * 100)
			if math.IsNaN(cm) || math.IsInf(cm, 0) || cm < math.MinInt32 || cm > math.MaxInt32 {
				return errors.New("physics: joint anchor range")
			}
		}
	}
	return nil
}

// ValidateJointRelations 校验提交事实；静态端点不在 Frame.States 中，不能用姿态表判断端点是否存在。
// 端点归属由建房/机制变更时的 native 世界校验。
func ValidateJointRelations(joints []JointRelation) error {
	if len(joints) > MaxJointRelations {
		return errors.New("physics: joint relation limit")
	}
	seen := make(map[uint64]bool, len(joints))
	for _, j := range joints {
		if err := validateJointRelation(j); err != nil {
			return err
		}
		if seen[j.ID] {
			return errors.New("physics: duplicate joint relation")
		}
		seen[j.ID] = true
	}
	return nil
}

// PlanJointRelations 只复制至少一端可见的连接，不沿连接递归扩大 AOI。
// 返回的 next 只有对应的整帧得到 ACK 后才能成为 previous。
func PlanJointRelations(current []JointRelation, visible map[uint64]bool, previous map[uint64]JointRelation) (JointDelta, map[uint64]JointRelation, error) {
	if err := ValidateJointRelations(current); err != nil {
		return JointDelta{}, nil, err
	}
	next := make(map[uint64]JointRelation)
	var delta JointDelta
	for _, j := range current {
		if !visible[j.A] && (j.B == 0 || !visible[j.B]) {
			continue
		}
		// 账本按线上精度保存，避免低于厘米的抖动重复发送关系元数据。
		for i := range 3 {
			j.AnchorA[i] = float32(math.Round(float64(j.AnchorA[i])*100) / 100)
			j.AnchorB[i] = float32(math.Round(float64(j.AnchorB[i])*100) / 100)
		}
		next[j.ID] = j
		if old, ok := previous[j.ID]; !ok || old != j {
			delta.Upserts = append(delta.Upserts, j)
		}
	}
	for id := range previous {
		if _, ok := next[id]; !ok {
			delta.Removed = append(delta.Removed, id)
		}
	}
	slices.Sort(delta.Removed)
	slices.SortFunc(delta.Upserts, func(a, b JointRelation) int { return cmp.Compare(a.ID, b.ID) })
	return delta, next, nil
}

func encodeJointDelta(delta JointDelta) ([]byte, error) {
	if len(delta.Removed) == 0 && len(delta.Upserts) == 0 {
		return nil, nil
	}
	if len(delta.Removed) > MaxJointRelations || len(delta.Upserts) > MaxJointRelations {
		return nil, errors.New("physics: joint delta limit")
	}
	if err := ValidateJointRelations(delta.Upserts); err != nil {
		return nil, err
	}
	// 复制后排序，不改调用方的待确认帧。
	removed := slices.Sorted(slices.Values(delta.Removed))
	upserts := slices.Clone(delta.Upserts)
	slices.SortFunc(upserts, func(a, b JointRelation) int { return cmp.Compare(a.ID, b.ID) })
	seen := make(map[uint64]bool, len(removed)+len(upserts))
	out := make([]byte, 4+8*len(removed)+JointRelationBytes*len(upserts))
	binary.LittleEndian.PutUint16(out, uint16(len(removed)))
	binary.LittleEndian.PutUint16(out[2:], uint16(len(upserts)))
	at := 4
	for _, id := range removed {
		if id == 0 || seen[id] {
			return nil, errors.New("physics: duplicate joint change")
		}
		seen[id] = true
		binary.LittleEndian.PutUint64(out[at:], id)
		at += 8
	}
	for _, j := range upserts {
		if seen[j.ID] {
			return nil, errors.New("physics: duplicate joint change")
		}
		seen[j.ID] = true
		b := out[at : at+JointRelationBytes]
		binary.LittleEndian.PutUint64(b, j.ID)
		binary.LittleEndian.PutUint64(b[8:], j.A)
		binary.LittleEndian.PutUint64(b[16:], j.B)
		b[24] = byte(j.Kind)
		if j.Broken {
			b[25] = 1
		}
		for i := range 3 {
			binary.LittleEndian.PutUint32(b[26+i*4:], uint32(int32(math.Round(float64(j.AnchorA[i])*100))))
			binary.LittleEndian.PutUint32(b[38+i*4:], uint32(int32(math.Round(float64(j.AnchorB[i])*100))))
		}
		at += JointRelationBytes
	}
	return out, nil
}

func applyJointDelta(data []byte, previous map[uint64]JointRelation, full bool) (map[uint64]JointRelation, error) {
	next := make(map[uint64]JointRelation)
	if !full {
		maps.Copy(next, previous)
	}
	if len(data) == 0 {
		return next, nil
	}
	if len(data) < 4 {
		return nil, errors.New("physics: truncated joint delta")
	}
	removed, upserts := int(binary.LittleEndian.Uint16(data)), int(binary.LittleEndian.Uint16(data[2:]))
	if removed+upserts == 0 || removed > MaxJointRelations || upserts > MaxJointRelations || full && removed != 0 || len(data) != 4+8*removed+JointRelationBytes*upserts {
		return nil, errors.New("physics: invalid joint delta size")
	}
	seen := make(map[uint64]bool, removed+upserts)
	at := 4
	for range removed {
		id := binary.LittleEndian.Uint64(data[at:])
		if id == 0 || seen[id] {
			return nil, errors.New("physics: duplicate joint change")
		}
		seen[id] = true
		delete(next, id)
		at += 8
	}
	for range upserts {
		b := data[at : at+JointRelationBytes]
		j := JointRelation{ID: binary.LittleEndian.Uint64(b), A: binary.LittleEndian.Uint64(b[8:]), B: binary.LittleEndian.Uint64(b[16:]), Kind: physx.JointKind(b[24]), Broken: b[25]&1 != 0}
		for i := range 3 {
			j.AnchorA[i] = float32(int32(binary.LittleEndian.Uint32(b[26+i*4:]))) / 100
			j.AnchorB[i] = float32(int32(binary.LittleEndian.Uint32(b[38+i*4:]))) / 100
		}
		if j.ID == 0 || j.A == 0 || j.A == j.B || j.Kind > physx.Hinge || b[25] > 1 || seen[j.ID] {
			return nil, errors.New("physics: invalid joint change")
		}
		// 线上锚点已是有界 int32。不能把还原后的 float32 再编码校验：靠近端点时的浮点舍入
		// 可能越过 int32 边界，从而拒绝本来合法的字节，也会与其他语言的解码器产生差异。
		seen[j.ID] = true
		next[j.ID] = j
		at += JointRelationBytes
	}
	if len(next) > MaxJointRelations {
		return nil, errors.New("physics: joint relation limit")
	}
	return next, nil
}
