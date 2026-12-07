package dungeon

import (
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

func (f Frame) clone() Frame {
	f.Members = slices.Clone(f.Members)
	f.Poses = maps.Clone(f.Poses)
	f.Contacts = maps.Clone(f.Contacts)
	return f
}

// 必须在实例执行锁内从真实世界采样；不回显目标姿态，不将部分采样作为成功的一帧。
func (d *instance) sample(tick uint64, members []int64) (Frame, error) {
	f := Frame{Ref: d.ref, Tick: tick, Members: members, Poses: make(map[uint64]jolt.Pose, len(d.bodyIDs))}
	for _, id := range d.bodyIDs {
		p, err := d.world.Pose(id)
		if err != nil {
			return Frame{}, fmt.Errorf("dungeon: sample body %d: %w", id, err)
		}
		f.Poses[id] = p
	}
	f.Contacts = make(map[Pair]bool)
	if tick != 0 {
		for _, pair := range d.pairs {
			hit, err := d.world.InContact(pair.A, pair.B)
			if err != nil {
				return Frame{}, fmt.Errorf("dungeon: sample contact %v: %w", pair, err)
			}
			f.Contacts[pair] = hit
		}
	}
	return f, nil
}

// Snapshot 返回最近一次完整发布的帧。若实例已失败，仍返回最后成功的帧，同时返回 ErrStopped 及其原因；
// 不查询可能已被部分推进的原生世界。过期或关闭的句柄只得到零值和错误。
func (m *Manager) Snapshot(ref Ref) (Frame, error) {
	d, err := m.lookup(ref)
	if err != nil {
		return Frame{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return Frame{}, ErrStale
	}
	return d.last.clone(), d.failed
}

func validVector(v jolt.Vec3) bool {
	for _, x := range v {
		if !(x >= -1e6 && x <= 1e6) {
			return false
		}
	}
	return true
}

// 整批预检在两类原生命令之前完成。旋转由后端归一化，全零四元数沿用其单位旋转约定。
func (d *instance) commands(moves []Drive, forces []Force, dt float32) error {
	if len(moves) > len(d.bodyIDs) || len(forces) > len(d.bodyIDs) {
		return fmt.Errorf("%w: too many commands", ErrInvalid)
	}
	seen := make(map[uint64]bool, len(moves)+len(forces))
	for _, move := range moves {
		if d.motions[move.ID] != jolt.Kinematic || seen[move.ID] || !validVector(move.Target.Position) {
			return fmt.Errorf("%w: drive %d", ErrInvalid, move.ID)
		}
		for _, x := range move.Target.Rotation {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return fmt.Errorf("%w: rotation of drive %d", ErrInvalid, move.ID)
			}
		}
		seen[move.ID] = true
	}
	for _, force := range forces {
		if d.motions[force.ID] != jolt.Dynamic || seen[force.ID] || !validVector(force.F) {
			return fmt.Errorf("%w: force %d", ErrInvalid, force.ID)
		}
		seen[force.ID] = true
	}
	for _, move := range moves {
		if err := d.world.MoveKinematic(move.ID, move.Target, dt); err != nil {
			return fmt.Errorf("move body %d: %w", move.ID, err)
		}
	}
	for _, force := range forces {
		if err := d.world.AddForce(force.ID, force.F); err != nil {
			return fmt.Errorf("force on body %d: %w", force.ID, err)
		}
	}
	return nil
}

// Tick 只推进一个固定步，不读取墙钟。并发调用在同一实例上排队（不保证调用者之间的顺序）；
// 若宿主有多条输入，应自行排序并集中到同一时钟源。本方法不创建后台 ticker 或 goroutine。
func (m *Manager) Tick(ref Ref, hooks Hooks) (result Frame, err error) {
	d, err := m.lookup(ref)
	if err != nil {
		return Frame{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return Frame{}, ErrStale
	}
	if d.failed != nil {
		return Frame{}, d.failed
	}
	// 一旦进入该步，任何未完成的退出（包括回调 panic / Goexit）都不能继续推进。
	complete := false
	stage := "prepare"
	defer func() {
		if complete {
			return
		}
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		} else if err == nil {
			err = fmt.Errorf("interrupted")
		}
		d.failed = fmt.Errorf("%w after tick %d (%s): %w", ErrStopped, d.last.Tick, stage, err)
		d.closeWorld()
		result, err = Frame{}, d.failed
	}()
	if d.last.Tick == math.MaxUint64 {
		return Frame{}, fmt.Errorf("%w: exhausted tick sequence", ErrCapacity)
	}
	info := TickInfo{Ref: ref, Tick: d.last.Tick + 1, DT: float32(m.cfg.TickInterval.Seconds())}
	var moves []Drive
	var forces []Force
	if hooks.Before != nil {
		stage = "before"
		moves, err = hooks.Before(info, d.last.clone())
		if err != nil {
			return Frame{}, err
		}
	}
	if hooks.Forces != nil {
		stage = "forces"
		forces, err = hooks.Forces(info, d.last.clone())
		if err != nil {
			return Frame{}, err
		}
	}
	stage = "commands"
	if err := d.commands(moves, forces, info.DT); err != nil {
		return Frame{}, err
	}
	stage = "step"
	if err := d.world.Step(info.DT); err != nil {
		return Frame{}, err
	}
	stage = "sample"
	next, err := d.sample(info.Tick, d.last.Members)
	if err != nil {
		return Frame{}, err
	}
	if hooks.After != nil {
		stage = "after"
		if err := hooks.After(next.clone()); err != nil {
			return Frame{}, err
		}
	}
	result = next.clone()
	d.last = next
	complete = true
	return result, nil
}
