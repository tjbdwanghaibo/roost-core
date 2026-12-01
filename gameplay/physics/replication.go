package physics

import (
	"bytes"
	"cmp"
	"errors"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/chunksync"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

// 房间协议的状态字节 bit0 是休眠，bit1 表示展示档（速度省略），bit2 表示轨迹档，bit3 表示位置不连续。
const ViewDisplayOnly byte = 2
const ViewTrajectory byte = 4

// ViewTeleported：这个对象自接收方上次收到它以来被传送过，客户端要直接放到新位置，不能当成高速移动去插值或纠偏。
// 它按接收方各自的视图账本置位：只出现在传送后发给该接收方的第一帧里，下一帧清掉。
const ViewTeleported byte = 8

// ReplicationPolicy 只裁剪接收者网络视图，不改变物理步长或 AOI。
// 零值禁用；距离按包围球表面计算，另预留相对速度 * 0.2s 的接近距离。
type ReplicationPolicy struct {
	Enabled                            bool
	Near, Middle                       float64
	MiddleTicks, FarTicks, MotionTicks uint64
}

func DefaultReplicationPolicy() ReplicationPolicy {
	return ReplicationPolicy{Enabled: true, Near: 5, Middle: 9, MiddleTicks: 5, FarTicks: 10, MotionTicks: 50}
}
func (p ReplicationPolicy) Validate() error {
	if !p.Enabled {
		return nil
	}
	if !bounded(p.Near, 100) || !bounded(p.Middle, 100) || p.Near < 2.5 || p.Middle < p.Near || p.MiddleTicks < 3 || p.FarTicks < p.MiddleTicks || p.FarTicks > 10 || p.MotionTicks < p.FarTicks || p.MotionTicks > 50 {
		return errors.New("physics: invalid replication policy")
	}
	return nil
}

type ViewEntry struct {
	Object chunksync.Object
	Tick   uint64
	Class  string
	// Teleports 是这个对象上次发给该接收方时的传送计数（physx.State.Teleports）。与当前帧不等说明
	// 期间发生过传送：不管它在哪一档、该档的周期到没到，这一帧都刷新并带 ViewTeleported。
	Teleports uint32
}
type ViewPlan struct {
	Snapshot          chunksync.Snapshot
	Entries           map[uint64]ViewEntry
	Samples, Deferred map[string]int
}

// PlanView 基线必须来自已 ACK 的计划；调用方在 ACK 时才替换 Entries。
// 暂缓更新保留旧对象而不是删除；新可见/跨区/升档/被传送立即刷新。退出视野不延迟。
// 传送标记跟着基线走：计划没被 ACK（调用方重发同一份已冻结的载荷）时基线不变，标记不会丢，也不会多发。
func PlanView(snapshot chunksync.Snapshot, states []physx.State, bodies []physx.Body, tracks []MotionTrack, observer uint64, grabs map[uint64]uint64, previous map[uint64]ViewEntry, policy ReplicationPolicy) (ViewPlan, error) {
	return NewReplicationScene(bodies, tracks).Frame(states).Plan(snapshot, observer, grabs, previous, policy)
}

// ReplicationScene 拥有建房时固定的形状和轨迹索引；不保留调用方切片。
type ReplicationScene struct {
	radii   map[uint64]float64
	motions map[uint64]bool
	rigs    *RigIndex
}

func NewReplicationScene(bodies []physx.Body, tracks []MotionTrack) *ReplicationScene {
	return NewReplicationSceneWithRigs(bodies, tracks, nil)
}

// NewReplicationSceneWithRigs 共享已经验证的分组索引；同组按最重要成员统一分档与采样时刻。
func NewReplicationSceneWithRigs(bodies []physx.Body, tracks []MotionTrack, rigs *RigIndex) *ReplicationScene {
	scene := &ReplicationScene{rigs: rigs, radii: make(map[uint64]float64, len(bodies)), motions: make(map[uint64]bool, len(tracks))}
	for _, b := range bodies {
		scene.radii[b.ID] = bodyRadius(b)
	}
	for _, m := range tracks {
		scene.motions[m.ID] = true
	}
	return scene
}

// ReplicationFrame 每个已提交帧只创建一次；所有接收者共享只读索引。
// states 按 ID 严格递增（同一 ID 只留最后一个，与按 ID 覆盖写入的语义相同），按 ID 二分查找；
// 建好后不再修改。比每帧一张 map 少一次散列表分配，原生读出的状态本来就按 ID 有序。
type ReplicationFrame struct {
	scene  *ReplicationScene
	states []physx.State
}

// Frame 复制 states 建索引；调用方之后可以继续使用、修改自己的切片。
func (s *ReplicationScene) Frame(states []physx.State) *ReplicationFrame {
	return s.frame(slices.Clone(states), true)
}

// AdoptFrame 与 Frame 相同，但 states 已按 ID 严格递增时直接只读引用、不复制（否则复制后排序，
// 从不修改 states）。调用方保证此后没有任何人再修改这块切片。用于每帧新建、交出后不再改动的
// 状态：物理房间提交路径上 World.Step 的返回值（原生按 ID 有序读出），Commit 已返回，
// 量化快照与 AOI 索引也已复制所需值。
func (s *ReplicationScene) AdoptFrame(states []physx.State) *ReplicationFrame {
	return s.frame(states, false)
}

// frame 建索引；owned 为真时 states 归索引所有，可以原地排序。
func (s *ReplicationScene) frame(states []physx.State, owned bool) *ReplicationFrame {
	increasing := true
	for i := 1; i < len(states) && increasing; i++ {
		increasing = states[i-1].ID < states[i].ID // 相等也走下面的去重
	}
	if !increasing {
		if !owned {
			states = slices.Clone(states)
		}
		slices.SortStableFunc(states, func(a, b physx.State) int { return cmp.Compare(a.ID, b.ID) })
		// 稳定排序后同 ID 相邻且保持原次序，只留最后一个；out 的写位置不超过读位置。
		out := states[:0]
		for i := range states {
			if i+1 < len(states) && states[i+1].ID == states[i].ID {
				continue
			}
			out = append(out, states[i])
		}
		states = out
	}
	return &ReplicationFrame{scene: s, states: states}
}
func (f *ReplicationFrame) State(id uint64) (physx.State, bool) {
	i, ok := slices.BinarySearchFunc(f.states, id, func(s physx.State, id uint64) int { return cmp.Compare(s.ID, id) })
	if !ok {
		return physx.State{}, false
	}
	return f.states[i], true
}
func (f *ReplicationFrame) Plan(snapshot chunksync.Snapshot, observer uint64, grabs map[uint64]uint64, previous map[uint64]ViewEntry, policy ReplicationPolicy) (ViewPlan, error) {
	return f.PlanInto(nil, nil, snapshot, observer, grabs, previous, policy)
}

// PlanInto 与 Plan 相同，但复用调用方交回的存储（nil 时新建）：
//   - objects 截为 0 后作为 ViewPlan.Snapshot 的对象表，调用方在下一次复用前必须已用完上一次结果，
//     也不能与 snapshot.Objects 共用底层数组；
//   - entries 先清空再写入新视图账本，返回的 ViewPlan.Entries 就是这张 map；它必须已不再使用
//     （典型是 ACK 后换下的旧账本），不能是 previous，也不能仍被其他计划引用。
func (f *ReplicationFrame) PlanInto(objects []chunksync.Object, entries map[uint64]ViewEntry, snapshot chunksync.Snapshot, observer uint64, grabs map[uint64]uint64, previous map[uint64]ViewEntry, policy ReplicationPolicy) (ViewPlan, error) {
	if entries == nil {
		entries = make(map[uint64]ViewEntry, len(snapshot.Objects))
	} else {
		clear(entries)
	}
	// 每个输入对象恰好产出一个视图对象（暂缓的沿用旧对象），按输入长度一次预留。
	objects = slices.Grow(objects[:0], len(snapshot.Objects))
	out := ViewPlan{Snapshot: chunksync.Snapshot{Epoch: snapshot.Epoch, Tick: snapshot.Tick, Objects: objects}, Entries: entries, Samples: make(map[string]int), Deferred: make(map[string]int)}
	if err := policy.Validate(); err != nil {
		return out, err
	}
	self, ok := f.State(observer)
	if !ok {
		return out, errors.New("physics: missing view observer")
	}
	rigs := f.scene.rigs
	observerRoot := rigs.Root(observer)
	critical := map[uint64]bool{observerRoot: true}
	for a, b := range grabs {
		if rigs.Root(a) == observerRoot || rigs.Root(b) == observerRoot {
			critical[rigs.Root(a)] = true
			critical[rigs.Root(b)] = true
		}
	}
	groups, err := f.groupViews(snapshot, self, critical, previous, policy)
	if err != nil {
		return out, err
	}
	for _, object := range snapshot.Objects {
		s, ok := f.State(object.ID)
		if !ok || len(object.Data) != QuantizedBodyBytes {
			return out, errors.New("physics: invalid view object")
		}
		old, exists := previous[object.ID]
		view, grouped := groups[rigs.Root(object.ID)]
		if !grouped {
			view.class, view.period = f.viewClass(s, self, old, critical, policy)
			view.teleported = exists && old.Teleports != s.Teleports
			view.refresh = needsViewRefresh(old, exists, object, s, snapshot.Tick, view.class, view.period)
		}
		class := view.class
		if !view.refresh {
			out.Entries[object.ID] = old
			out.Snapshot.Objects = append(out.Snapshot.Objects, old.Object)
			out.Deferred[class]++
			continue
		}
		object.Data = slices.Clone(object.Data)
		if class != "near" {
			clear(object.Data[15:33])
			object.Data[33] |= ViewDisplayOnly
			if class == "motion" {
				object.Data[33] |= ViewTrajectory
			}
		} // 展示档显式清零速度，升档重新携带当前权威速度。
		if view.teleported {
			object.Data[33] |= ViewTeleported
		}
		entry := ViewEntry{Object: object, Tick: snapshot.Tick, Class: class, Teleports: s.Teleports}
		out.Entries[object.ID] = entry
		out.Snapshot.Objects = append(out.Snapshot.Objects, object)
		if !exists || old.Object.Chunk != object.Chunk || !bytes.Equal(old.Object.Data, object.Data) {
			out.Samples[class]++
		}
	}
	return out, nil
}

// viewClass 只决定一个成员的重要性。组内取最高重要性，再统一决定刷新，避免半身使用旧采样。
func (f *ReplicationFrame) viewClass(state, self physx.State, old ViewEntry, critical map[uint64]bool, policy ReplicationPolicy) (string, uint64) {
	if !policy.Enabled || critical[f.scene.rigs.Root(state.ID)] {
		return "near", 0
	}
	var distance, speed float64
	for i := range 3 {
		d := float64(state.Position[i] - self.Position[i])
		distance += d * d
		v := float64(state.Velocity[i] - self.Velocity[i])
		speed += v * v
	}
	gap := math.Sqrt(distance) - f.scene.radii[self.ID] - f.scene.radii[state.ID] - math.Sqrt(speed)*.2
	// 降档增加 1m 滞回；升档以当前权威距离立即发生。
	near, middle := policy.Near, policy.Middle
	if old.Class == "near" {
		near++
	}
	if old.Class == "middle" {
		middle++
	}
	if gap <= near {
		return "near", 0
	}
	if f.scene.motions[state.ID] {
		return "motion", policy.MotionTicks
	}
	if gap > middle {
		return "far", policy.FarTicks
	}
	return "middle", policy.MiddleTicks
}

func viewRank(class string) int {
	switch class {
	case "near":
		return 0
	case "middle":
		return 1
	case "far":
		return 2
	default:
		return 3
	}
}

func needsViewRefresh(old ViewEntry, exists bool, object chunksync.Object, state physx.State, tick uint64, class string, period uint64) bool {
	// 带过传送标记的下一帧必须清掉；基线只有 ACK 后才前进，未确认的计划不会消耗标记。
	marked := len(old.Object.Data) == QuantizedBodyBytes && old.Object.Data[33]&ViewTeleported != 0
	return !exists || old.Teleports != state.Teleports || marked || old.Object.Chunk != object.Chunk || viewRank(class) < viewRank(old.Class) || tick < old.Tick || tick-old.Tick >= period
}

type groupView struct {
	class      string
	period     uint64
	count      int
	refresh    bool
	teleported bool
}

func (f *ReplicationFrame) groupViews(snapshot chunksync.Snapshot, self physx.State, critical map[uint64]bool, previous map[uint64]ViewEntry, policy ReplicationPolicy) (map[uint64]groupView, error) {
	rigs := f.scene.rigs
	if rigs == nil || len(rigs.members) == 0 {
		return nil, nil
	}
	groups := make(map[uint64]groupView)
	seen := make(map[uint64]bool)
	for _, object := range snapshot.Objects {
		root := rigs.roots[object.ID]
		if root == 0 {
			continue
		}
		state, ok := f.State(object.ID)
		if !ok || len(object.Data) != QuantizedBodyBytes || seen[object.ID] {
			return nil, errors.New("physics: invalid rig view object")
		}
		seen[object.ID] = true
		class, period := f.viewClass(state, self, previous[object.ID], critical, policy)
		group := groups[root]
		if group.count == 0 || viewRank(class) < viewRank(group.class) {
			group.class, group.period = class, period
		}
		group.count++
		groups[root] = group
	}
	for root, group := range groups {
		if group.count != len(rigs.members[root]) {
			return nil, errors.New("physics: incomplete rig in view snapshot")
		}
	}
	for _, object := range snapshot.Objects {
		root := rigs.roots[object.ID]
		if root == 0 {
			continue
		}
		group := groups[root]
		state, _ := f.State(object.ID)
		old, exists := previous[object.ID]
		group.refresh = group.refresh || needsViewRefresh(old, exists, object, state, snapshot.Tick, group.class, group.period)
		// 任一成员传送时整组禁止插值，防止骨骼短暂拉伸到旧位置。
		group.teleported = group.teleported || exists && old.Teleports != state.Teleports
		groups[root] = group
	}
	return groups, nil
}

func bodyRadius(b physx.Body) float64 {
	switch b.Shape {
	case physx.Box:
		return math.Sqrt(float64(b.Dimensions[0])*float64(b.Dimensions[0]) + float64(b.Dimensions[1])*float64(b.Dimensions[1]) + float64(b.Dimensions[2])*float64(b.Dimensions[2]))
	case physx.Capsule:
		return float64(b.Dimensions[0] + b.Dimensions[1])
	default:
		return float64(b.Dimensions[0])
	}
}
