package dungeon

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

// 只供包内单元测试观测生命周期。公开构造器没有注入或降级路径。
type world interface {
	Add(jolt.Body) error
	PointConstraint(uint64, uint64, jolt.Vec3) error
	InContact(uint64, uint64) (bool, error)
	MoveKinematic(uint64, jolt.Pose, float32) error
	AddForce(uint64, jolt.Vec3) error
	Step(float32) error
	Pose(uint64) (jolt.Pose, error)
	Close()
}

type openWorld func(jolt.Config) (world, error)

// Manager 持有各个原生世界。用 New 构造，不可复制。表锁不等待建场、模拟、回调或释放原生资源。
type Manager struct {
	mu     sync.Mutex
	cfg    Config
	live   map[string]*instance
	closed bool
	done   chan struct{}
	open   openWorld
}

type instance struct {
	mu      sync.Mutex // 建场、驱动、采样、销毁共用的执行锁。
	ref     Ref
	world   world
	bodyIDs []uint64
	pairs   []Pair
	motions map[uint64]jolt.Motion
	last    Frame
	failed  error
	retired bool
}

// 代际跨本进程的 Manager 分配。只保留一个计数器，不因创建过的不同 ID 数量永久增长。
var lastGeneration atomic.Uint64

func allocateGeneration() (uint64, error) {
	for {
		prev := lastGeneration.Load()
		if prev == math.MaxUint64 {
			return 0, fmt.Errorf("%w: exhausted generations", ErrCapacity)
		}
		if lastGeneration.CompareAndSwap(prev, prev+1) {
			return prev + 1, nil
		}
	}
}

// New 仅校验配置。首个世界在 CreateDungeon 时分配；没有原生 Jolt 时原样返回后端错误。
func New(cfg Config) (*Manager, error) {
	return newManager(cfg, func(c jolt.Config) (world, error) {
		w, err := jolt.New(c)
		if err != nil {
			return nil, err
		}
		return w, nil
	})
}

func newManager(cfg Config, open openWorld) (*Manager, error) {
	if cfg.MaxInstances < 1 || cfg.MaxInstances > 64 || cfg.MaxBodies < 1 || cfg.MaxBodies > 4096 ||
		cfg.MaxMembers < 1 || cfg.MaxMembers > 1024 || cfg.Workers < 0 || cfg.Workers > 8 ||
		cfg.TickInterval < time.Microsecond || cfg.TickInterval > 250*time.Millisecond {
		return nil, fmt.Errorf("%w: limits, workers or tick interval", ErrInvalid)
	}
	if !validVector(cfg.Gravity) {
		return nil, fmt.Errorf("%w: gravity", ErrInvalid)
	}
	return &Manager{cfg: cfg, live: make(map[string]*instance), done: make(chan struct{}), open: open}, nil
}

// 检查切片长度只需常量工作；所有随场景规模增长的校验和分配留在占用名额之后。
func (m *Manager) checkLimits(spec Spec) error {
	if len(spec.ID) == 0 || len(spec.ID) > 128 {
		return fmt.Errorf("%w: ID length", ErrInvalid)
	}
	if len(spec.Members) > m.cfg.MaxMembers || len(spec.Bodies) > m.cfg.MaxBodies ||
		len(spec.Points) > 4*m.cfg.MaxBodies || len(spec.ContactPairs) > 4*m.cfg.MaxBodies {
		return fmt.Errorf("%w: members, bodies, points or contact pairs", ErrCapacity)
	}
	return nil
}

func checkScene(spec Spec) error {
	players := make(map[int64]bool, len(spec.Members))
	for _, id := range spec.Members {
		if id <= 0 || players[id] {
			return fmt.Errorf("%w: member %d", ErrInvalid, id)
		}
		players[id] = true
	}
	bodies := make(map[uint64]jolt.Motion, len(spec.Bodies))
	for _, body := range spec.Bodies {
		if _, exists := bodies[body.ID]; exists {
			return fmt.Errorf("%w: duplicate body %d", ErrInvalid, body.ID)
		}
		bodies[body.ID] = body.Motion
	}
	for _, point := range spec.Points {
		a, okA := bodies[point.A]
		b, okB := bodies[point.B]
		if !okA || !okB || point.A == point.B || (a != jolt.Dynamic && b != jolt.Dynamic) {
			return fmt.Errorf("%w: point endpoints %d/%d", ErrInvalid, point.A, point.B)
		}
	}
	seen := make(map[Pair]bool, len(spec.ContactPairs))
	for _, pair := range spec.ContactPairs {
		_, okA := bodies[pair.A]
		_, okB := bodies[pair.B]
		if !okA || !okB || pair.A == pair.B || seen[pair] || seen[Pair{A: pair.B, B: pair.A}] {
			return fmt.Errorf("%w: contact pair %v", ErrInvalid, pair)
		}
		seen[pair] = true
	}
	return nil
}

// reserve 在分配世界前占用名称和容量。进入表中的新实例持有执行锁，初始化完成或清理后才解锁。
func (m *Manager) reserve(id string) (*instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if m.live[id] != nil {
		return nil, ErrExists
	}
	if len(m.live) >= m.cfg.MaxInstances {
		return nil, ErrCapacity
	}
	gen, err := allocateGeneration()
	if err != nil {
		return nil, err
	}
	id = strings.Clone(id) // 即使传入大字符串的子串，也只保留有界 ID。
	d := &instance{ref: Ref{ID: id, Generation: gen}}
	d.mu.Lock() // 尚未对外发布，必定立即取得锁。
	m.live[id] = d
	return d, nil
}

// CreateDungeon 创建一个独占世界。有效的同名请求（包括相同 Spec）不会返回或重配旧实例，而是 ErrExists。
// 失败不会留下半个场景；建场与 Shutdown 并发时，Shutdown 等待在建实例并关闭它。
func (m *Manager) CreateDungeon(spec Spec) (Ref, error) {
	if err := m.checkLimits(spec); err != nil {
		return Ref{}, err
	}
	d, err := m.reserve(spec.ID)
	if err != nil {
		return Ref{}, err
	}
	defer d.mu.Unlock()
	ok := false
	defer func() {
		if !ok {
			m.retireLocked(d)
		}
	}()
	if err := checkScene(spec); err != nil {
		return Ref{}, err
	}
	w, err := m.open(jolt.Config{Gravity: m.cfg.Gravity, MaxBodies: m.cfg.MaxBodies, Workers: m.cfg.Workers})
	if err != nil {
		return Ref{}, err
	}
	d.world = w
	d.motions = make(map[uint64]jolt.Motion, len(spec.Bodies))
	d.bodyIDs = make([]uint64, 0, len(spec.Bodies))
	for _, body := range spec.Bodies {
		if err := w.Add(body); err != nil {
			return Ref{}, fmt.Errorf("dungeon: add body %d: %w", body.ID, err)
		}
		d.bodyIDs = append(d.bodyIDs, body.ID)
		d.motions[body.ID] = body.Motion
	}
	for _, point := range spec.Points {
		if err := w.PointConstraint(point.A, point.B, point.Anchor); err != nil {
			return Ref{}, fmt.Errorf("dungeon: point constraint %d/%d: %w", point.A, point.B, err)
		}
	}
	d.pairs = slices.Clone(spec.ContactPairs)
	d.last, err = d.sample(0, slices.Clone(spec.Members))
	if err != nil {
		return Ref{}, err
	}
	ok = true
	return d.ref, nil
}

func (m *Manager) lookup(ref Ref) (*instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	d := m.live[ref.ID]
	if d == nil || d.ref != ref {
		return nil, ErrStale
	}
	return d, nil
}

func (d *instance) closeWorld() {
	if d.world != nil {
		d.world.Close()
		d.world = nil
	}
}

// 调用者持 d.mu。先释放原生世界再归还名额，避免物理资源的瞬间超配。
func (m *Manager) retireLocked(d *instance) {
	if d.retired {
		return
	}
	d.retired = true
	d.closeWorld()
	d.last, d.bodyIDs, d.motions, d.pairs, d.failed = Frame{}, nil, nil, nil, nil
	m.mu.Lock()
	delete(m.live, d.ref.ID)
	m.mu.Unlock()
}

// Destroy 等待本实例正在运行的同步操作；只接受精确代际，重复销毁返回 ErrStale。
func (m *Manager) Destroy(ref Ref) error {
	d, err := m.lookup(ref)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return ErrStale
	}
	m.retireLocked(d)
	return nil
}

// Shutdown 拒绝新操作，等候在途的建场/tick 并释放所有世界；并发或重复调用都等候同一次清理。
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		<-m.done
		return
	}
	m.closed = true
	live := make([]*instance, 0, len(m.live))
	for _, d := range m.live {
		live = append(live, d)
	}
	m.mu.Unlock()
	for _, d := range live {
		d.mu.Lock()
		m.retireLocked(d)
		d.mu.Unlock()
	}
	close(m.done)
}
