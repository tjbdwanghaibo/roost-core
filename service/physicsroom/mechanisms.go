package physicsroom

import (
	"errors"
	"slices"
	"time"

	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

type grabIntent struct {
	target, generation, version uint64
}

// updateGrabs 只从物理执行器调用，基于上一已提交帧验证距离。每个控制者至多
// 一条约束；松手、过期、离开都会释放。拒绝非法目标不终止房间、不允许客户端造关节。
// 位置直接查 r.viewFrame 的共享索引、可控集合用建房时的 r.dynamic，每 Tick 不再复制全部刚体。
func (s *Service) updateGrabs(r *room) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	desired := make(map[uint64]uint64)
	intents := make(map[uint64]grabIntent)
	now := time.Now()
	for _, m := range r.members {
		target := m.input.GrabTarget
		if target == 0 || r.rigs.Root(target) == r.rigs.Root(m.body) || !r.dynamic[target] || now.Sub(m.inputAt) > s.cfg.InputTTL || now.Sub(m.seenAt) > s.cfg.MemberTTL {
			continue
		}
		intent := grabIntent{target: target, generation: m.member.InputGeneration, version: m.grabVersion}
		intents[m.body] = intent
		// 本 Tick 刚被传送的刚体：r.viewFrame 还是传送前的位置，按它量距离会把已经不在身边的东西重新抓上。
		// 等下一帧提交（带着新位置）之后再判断。
		if r.flow != nil && (r.flow.teleported[m.body] || r.flow.teleported[target]) {
			continue
		}
		// 断裂是这次抓取的终态。即使两个物体又靠近，也要先松手或换目标才能重新抓取。
		if r.brokenGrabs[m.body] && r.grabIntents[m.body] == intent {
			desired[m.body] = target
			continue
		}
		a, aok := r.viewFrame.State(m.body)
		b, bok := r.viewFrame.State(target)
		if !aok || !bok {
			continue
		}
		distance := float32(0)
		for i := range 3 {
			d := a.Position[i] - b.Position[i]
			distance += d * d
		}
		if distance > 2.5*2.5 {
			continue
		}
		desired[m.body] = target
	}
	for body, target := range r.grabs {
		if desired[body] != target || r.grabIntents[body] != intents[body] {
			if err := r.world.RemoveJoint(body | 1<<63); err != nil {
				return err
			}
			delete(r.grabs, body)
			delete(r.grabIntents, body)
			delete(r.brokenGrabs, body)
		}
	}
	keys := make([]uint64, 0, len(desired))
	for body := range desired {
		keys = append(keys, body)
	}
	slices.Sort(keys)
	for _, body := range keys {
		target := desired[body]
		if r.grabs[body] == target {
			continue
		}
		if err := r.world.AddJoint(physx.Joint{ID: body | 1<<63, A: body, B: target, Kind: physx.Distance, MaxDistance: 1.2, Stiffness: 100, Damping: 10, BreakForce: 300}); err != nil {
			return err
		}
		r.grabs[body] = target
		r.grabIntents[body] = intents[body]
	}
	return nil
}

// sampleJoints 只从物理执行器采样。返回的关系与 active-grab 表是独立快照，Commit 成功后才交给 Poll。
// 配置关节与抓取关节断裂后仍保留记录；移除和 Broken 的含义不同，客户端据此关闭约束表现。
func (r *room) sampleJoints() ([]gamephysics.JointRelation, map[uint64]uint64, error) {
	states, err := r.world.JointStates()
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	definitions := make(map[uint64]physx.Joint, len(r.spec.Joints)+len(r.grabs))
	for _, joint := range r.spec.Joints {
		definitions[joint.ID] = joint
	}
	for body, target := range r.grabs {
		id := body | 1<<63
		definitions[id] = physx.Joint{ID: id, A: body, B: target, Kind: physx.Distance}
	}
	if len(states) != len(definitions) {
		return nil, nil, errors.New("physicsroom: incomplete joint state")
	}
	relations := make([]gamephysics.JointRelation, 0, len(states))
	active := make(map[uint64]uint64, len(r.grabs))
	for _, state := range states {
		joint, ok := definitions[state.ID]
		if !ok {
			return nil, nil, errors.New("physicsroom: unknown joint state")
		}
		relations = append(relations, gamephysics.JointRelation{ID: state.ID, A: joint.A, B: joint.B, Kind: joint.Kind, AnchorA: joint.AnchorA, AnchorB: joint.AnchorB, Broken: state.Broken})
		if state.ID&(1<<63) != 0 {
			r.brokenGrabs[joint.A] = state.Broken
			if !state.Broken {
				active[joint.A] = joint.B
			}
		}
	}
	return relations, active, nil
}
