// Package dungeon 提供进程内、显式时钟驱动的权威副本；不持久化，也不处理客户端连接。
package dungeon

import (
	"errors"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

var (
	ErrInvalid  = errors.New("dungeon: invalid argument")
	ErrCapacity = errors.New("dungeon: capacity exceeded")
	ErrExists   = errors.New("dungeon: ID already in use")
	ErrStale    = errors.New("dungeon: unknown or stale instance")
	ErrClosed   = errors.New("dungeon: manager shut down")
	ErrStopped  = errors.New("dungeon: tick failed; instance stopped")
)

// Config 在 New 时复制。各容量为正数；MaxMembers/MaxBodies/Workers 均是每个实例的上限或预算。
type Config struct {
	MaxInstances, MaxMembers, MaxBodies int
	TickInterval                        time.Duration
	Gravity                             jolt.Vec3
	Workers                             int
}

// DefaultConfig 是本地宿主的有界起点，不是容量或实时性承诺。
func DefaultConfig() Config {
	return Config{MaxInstances: 16, MaxMembers: 8, MaxBodies: 256,
		TickInterval: time.Second / 60, Gravity: jolt.Vec3{0, -9.81, 0}, Workers: 1}
}

// Spec 定义初始场景。Members 是冻结的参与者名单（正数且不重复），不把成员隐式映射到刚体。
// Bodies 按给定顺序创建，ID 在本世界内唯一。Points 在所有刚体就位后按声明顺序建立。
// ContactPairs 是固定的逐步采样清单；只查询这些刚体对。调用方不得在创建期间并发修改输入。
type Spec struct {
	ID           string
	Members      []int64
	Bodies       []jolt.Body
	Points       []Point
	ContactPairs []Pair
}

// Point 是原生点约束，两端刚体必须不同且至少一个是 Dynamic；Anchor 为初始世界空间锚点（米）。
type Point struct {
	A, B   uint64
	Anchor jolt.Vec3
}

// Pair 以声明的方向作为 Contacts 键；同一无向对不能重复声明，A 与 B 不能相同。
type Pair struct{ A, B uint64 }

// Ref 是本进程内的实例句柄。Generation 不重用；旧句柄不可用于操作重建的同名副本。
// 不是网络凭据，也不能跨进程或恢复后重放。
type Ref struct {
	ID         string
	Generation uint64
}

// Frame 来自原生世界的实际采样。Tick=0 表示创建完成；公开的切片和 map 均为调用方独占的副本。
type Frame struct {
	Ref     Ref
	Tick    uint64
	Members []int64
	Poses   map[uint64]jolt.Pose
	// Contacts 只记录完成 Step 后的原生接触结果；建场帧（Tick=0）尚无结果，map 为空。
	Contacts map[Pair]bool
}

// TickInfo 表示将执行的步；DT 是传给 MoveKinematic 和 Step 的同一个固定秒数。
type TickInfo struct {
	Ref  Ref
	Tick uint64
	DT   float32
}

// Drive 指定一个 Kinematic 刚体在本步结束时的目标；一个刚体每步最多指定一次。
// 未驱动时保持原生速度；需要停住时应显式指定当前姿态。
type Drive struct {
	ID     uint64
	Target jolt.Pose
}

// Force 指定一个 Dynamic 刚体本步施加在质心的世界空间力（N），每体每步至多一项。
type Force struct {
	ID uint64
	F  jolt.Vec3
}

// Hooks 同步运行于实例执行锁内。Before、Forces 分别收到上次发布帧的独立副本，After 收到本次已采样、尚未发布的帧。
// 三者均可为 nil。不要阻塞、回调 Manager、等待同一执行链，也不要异步修改交回的命令切片。
// 不允许取得或保留原生世界引用；回调需要留存的数据可使用收到的独立快照。
// 回调错误或 panic 均停止该实例；原生状态、回调已产生的外部效果不可回滚，不会自动重试。
type Hooks struct {
	Before func(TickInfo, Frame) ([]Drive, error)
	After  func(Frame) error
	Forces func(TickInfo, Frame) ([]Force, error)
}
