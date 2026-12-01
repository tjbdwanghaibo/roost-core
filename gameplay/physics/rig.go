package physics

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

const MaxRigBones = 32

// Rig 把多个权威动态刚体归为一个角色；Root 是输入、流程 actor 和展示的统一角色标识，也必须在 Bones 中。
// Players 只能引用 Root，每组至多一个控制槽。
// 固定骨骼映射随 Level 发布一次，逐帧只同步刚体姿态；分组不会改变 PhysX 的求解方式。
type Rig struct {
	Root  uint64
	Bones []BoneBinding
}

// BoneBinding 将刚体世界姿态映射到模型相对骨骼路径。偏移在刚体局部空间，零旋转按单位旋转处理。
type BoneBinding struct {
	BodyID         uint64
	Bone           string
	PositionOffset physx.Vec3
	RotationOffset physx.Quat
}

// RigIndex 是建房时建立的不可变分组索引，AOI、LOD 和服务层共用；不保留调用方的切片。
type RigIndex struct {
	roots   map[uint64]uint64
	members map[uint64][]uint64
}

func NewRigIndex(bodies []physx.Body, rigs []Rig) (*RigIndex, error) {
	if len(rigs) == 0 {
		return nil, nil
	}
	if len(rigs) > len(bodies) {
		return nil, errors.New("physics: rig count exceeds body budget")
	}
	index := &RigIndex{roots: make(map[uint64]uint64), members: make(map[uint64][]uint64, len(rigs))}
	dynamic := make(map[uint64]bool, len(bodies))
	for _, body := range bodies {
		dynamic[body.ID] = body.MotionType() == physx.Dynamic
	}
	for _, rig := range rigs {
		if rig.Root == 0 || rig.Root >= 1<<63 || len(rig.Bones) == 0 || len(rig.Bones) > MaxRigBones || index.members[rig.Root] != nil {
			return nil, errors.New("physics: invalid rig root or bone count")
		}
		names := make(map[string]bool, len(rig.Bones))
		members := make([]uint64, 0, len(rig.Bones))
		for _, bone := range rig.Bones {
			if !dynamic[bone.BodyID] || bone.BodyID == 0 || bone.BodyID >= 1<<63 || index.roots[bone.BodyID] != 0 || !bonePath(bone.Bone) || names[bone.Bone] || !unitOrZero(bone.RotationOffset) {
				return nil, errors.New("physics: invalid, repeated or non-dynamic rig bone")
			}
			for _, offset := range bone.PositionOffset {
				if !bounded(float64(offset), 100) {
					return nil, errors.New("physics: rig bone offset limit")
				}
			}
			names[bone.Bone] = true
			index.roots[bone.BodyID] = rig.Root
			members = append(members, bone.BodyID)
		}
		if !slices.Contains(members, rig.Root) {
			return nil, errors.New("physics: rig root must bind a bone")
		}
		index.members[rig.Root] = members
	}
	return index, nil
}

// Root 对未分组的刚体返回自身；nil 索引表示没有任何分组。
func (r *RigIndex) Root(bodyID uint64) uint64 {
	if r != nil {
		if root := r.roots[bodyID]; root != 0 {
			return root
		}
	}
	return bodyID
}

// AppendMembers 复制所在组的成员；未分组时追加自身，不向调用方泄露索引内部切片。
func (r *RigIndex) AppendMembers(dst []uint64, bodyID uint64) []uint64 {
	if r != nil {
		if members := r.members[r.roots[bodyID]]; members != nil {
			return append(dst, members...)
		}
	}
	return append(dst, bodyID)
}

func bonePath(path string) bool {
	if len(path) == 0 || len(path) > 128 || !utf8.ValidString(path) || strings.Contains(path, "\\") {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return false
		}
	}
	return !strings.ContainsFunc(path, unicode.IsControl)
}
