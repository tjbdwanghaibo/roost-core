package physicsroom

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/chunksync"
	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/servicemetrics"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

type Service struct {
	instance string
	mu       sync.Mutex
	cfg      Config
	rooms    map[string]*room
	retired  map[string]retiredRoom
	stopping bool
	metrics  servicemetrics.Sink
	// 全部房间在途的业务动作数，只用于指标。计数与上报在同一把锁里：分开做的话，两个同时结束的动作
	// 可能后减的先报，仪表就停在一个过时的值上。
	inflightMu sync.Mutex
	inflight   int64
}
type retiredRoom struct {
	ref   Ref
	until time.Time
}

type room struct {
	mu          sync.Mutex
	ref         Ref
	spec        Spec
	world       *physx.World
	play        PlayWorld // 与 world 互斥；发布后在 mu 下执行玩法操作。
	interval    time.Duration
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	stopped     atomic.Bool
	members     map[int64]*memberState
	latest      *gamephysics.SpatialFrame
	rigs        *gamephysics.RigIndex
	replication *gamephysics.ReplicationScene
	// viewFrame 是最近一个已提交帧的只读索引；Poll 规划视图与 updateGrabs 校验距离共用它。
	viewFrame *gamephysics.ReplicationFrame
	// dynamic 是建房时固定的可控刚体集合，建房后只读，不随 Tick 重建。
	dynamic     map[uint64]bool
	grabs       map[uint64]uint64
	grabIntents map[uint64]grabIntent
	brokenGrabs map[uint64]bool
	// grabs/brokenGrabs 是物理执行中的事实；Poll 只读随成功提交发布的这两份快照。
	committedGrabs map[uint64]uint64
	joints         []gamephysics.JointRelation
	// visibleObjects / viewObjects 是 Poll 规划视图的临时对象表，只在 r.mu 下使用。
	// Cursor.PlanFields 返回后它们不再被引用（游标与视图账本都复制对象值），
	// 清零后留给本房间下一次 Poll；Poll 串行持有 r.mu，不会两次规划同时使用。
	visibleObjects, viewObjects []chunksync.Object
	// flow 是关卡流程的执行状态，没有流程的房间为 nil（建房后不变）。memberFacts 是成员加入 / 离开的
	// 变更队列，只在有流程时记录；levelView 是流程公开状态的最新编码，每次整体换新、不原地修改。
	// memberFacts、levelView、levelRevision 在 r.mu 下读写。
	flow          *flow
	memberFacts   []memberFact
	levelView     []byte
	levelRevision uint64
}
type memberState struct {
	member                          Member
	binding                         gateway.Binding
	body                            uint64
	input                           Input
	jumpPending                     bool
	grabVersion                     uint64
	inputAt, jumpAt, seenAt, sentAt time.Time
	cursor                          chunksync.Cursor
	pending                         *chunksync.Plan
	pendingPayload                  []byte
	sequence                        uint64
	visible, nextVisible            map[uint64]bool
	view, nextView                  map[uint64]gamephysics.ViewEntry
	joints, nextJoints              map[uint64]gamephysics.JointRelation
	// spareVisible / spareView 是 ACK 时被替换下来的上一代视野与视图账本，
	// 只由本成员在 r.mu 下持有，下一次规划清空后复用；交给规划后即成为 next*。
	spareVisible map[uint64]bool
	spareView    map[uint64]gamephysics.ViewEntry
	// levelRevision 是这个成员已经确认收到的流程视图版本；pendingLevel 随 pending 帧一起冻结、重发、确认。
	levelRevision, pendingLevelRevision uint64
	pendingLevel                        []byte
}

func New(cfg Config) (*Service, error) {
	// 所有资源上限在启动时检查，0 不代表无限容量。
	if err := cfg.Replication.Validate(); err != nil {
		return nil, err
	}
	switch {
	case cfg.MaxRooms < 1 || cfg.MaxRooms > 1024,
		cfg.MaxPlayers < 1 || cfg.MaxPlayers > 1024,
		cfg.MaxBodies < 1 || cfg.MaxBodies > 4096:
		return nil, ErrRequestInvalid
	case cfg.MaxFrameBytes < 256 || cfg.MaxFrameBytes > chunksync.MaxPayload:
		return nil, ErrRequestInvalid
	case cfg.Commit == nil && cfg.OpenPlay == nil,
		cfg.InputTTL <= 0 || cfg.InputTTL > time.Second,
		cfg.MemberTTL < cfg.InputTTL || cfg.MemberTTL > time.Minute,
		cfg.MaxLifetime < time.Second || cfg.MaxLifetime > 24*time.Hour,
		cfg.ActionTimeout < 0 || cfg.ActionTimeout > time.Minute,
		cfg.ActionConcurrency < 0 || cfg.ActionConcurrency > 1024:
		return nil, ErrRequestInvalid
	case cfg.Radius <= 0 || cfg.Margin < 0,
		math.IsNaN(cfg.Radius+cfg.Margin) || math.IsInf(cfg.Radius+cfg.Margin, 0),
		cfg.Radius+cfg.Margin > 100:
		return nil, ErrRequestInvalid
	}

	if cfg.OpenPlay == nil && physx.Version() == "unavailable" {
		return nil, physx.ErrUnavailable
	}
	return &Service{instance: fencedInstancePrefix + token(), cfg: cfg, rooms: make(map[string]*room), retired: make(map[string]retiredRoom), metrics: servicemetrics.Wrap(cfg.Metrics)}, nil
}

const fencedInstancePrefix = "f1-"

// SupportsFencedCreate 识别支持 Spec 绝对截止的 owner。旧 owner 的 Instance 是纯十六进制随机串；
// 新调用者必须在 Plan 时拒绝旧 owner，否则旧 wire 解码器忽略新字段，悄悄失去防迟到围栏。
// 原有调用者始终把 Describe 的整个字符串当成不透明的代际，无需理解前缀。
func SupportsFencedCreate(instance string) bool {
	return strings.HasPrefix(instance, fencedInstancePrefix)
}

// Describe 返回 owner 进程代际，调用方保留在 Create 请求中，超时重试不重新获取。
func (s *Service) Describe(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return "", ErrStopping
	}
	return s.instance, nil
}

func epoch() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return binary.LittleEndian.Uint64(b[:]) | 1
}
func token() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }

// 创建在准入锁内完成：并发开房不能越过容量，失败释放已分配资源。模拟不占此锁。
func (s *Service) Create(ctx context.Context, spec Spec) (Ref, error) {
	if err := fctx.BlockingError("physicsroom.Create"); err != nil {
		return Ref{}, err
	}
	if err := ctx.Err(); err != nil {
		return Ref{}, err
	}
	if spec.Instance != s.instance || spec.ID == "" || len(spec.ID) > 128 {
		return Ref{}, ErrRequestInvalid
	}
	fenced := spec.CreateBeforeUnixMilli != 0 || spec.UntilUnixMilli != 0
	if fenced && (spec.CreateBeforeUnixMilli <= 0 || spec.UntilUnixMilli <= spec.CreateBeforeUnixMilli) {
		return Ref{}, ErrRequestInvalid
	}
	// 过窗的未建房也必须能收尾（例如此前因本 owner 人数/寿命/场景校验失败）。
	// 在任何场景校验和 native 分配前询问准入锁；另一个正在开房的调用会在同一把锁内复核绝对截止。
	if fenced && time.Now().UnixMilli() >= spec.CreateBeforeUnixMilli {
		s.mu.Lock()
		absent := s.rooms[spec.ID] == nil
		s.mu.Unlock()
		if absent {
			return Ref{}, ErrCreateExpired
		}
	}
	if spec.LifetimeSeconds <= 0 || spec.LifetimeSeconds > int64(s.cfg.MaxLifetime/time.Second) {
		return Ref{}, ErrRequestInvalid
	}
	var rigs *gamephysics.RigIndex
	var levelFlow *flow
	var err error
	if spec.Play != "" {
		if err = s.validatePlaySpec(spec); err != nil {
			return Ref{}, err
		}
		spec = cloneSpec(spec)
	} else {
		if s.cfg.Commit == nil || len(spec.Seats) != 0 || len(spec.Bodies) == 0 || len(spec.Bodies) > s.cfg.MaxBodies {
			return Ref{}, ErrRequestInvalid
		}
		spec.Seats = nil // 空扩展在线上会省略；本地重试空 map 和旧 wire 的 nil 必须等价。
		if err = gamephysics.ValidateMechanisms(spec.Bodies, spec.Motions, spec.Joints); err != nil {
			return Ref{}, err
		}
		if rigs, err = gamephysics.NewRigIndex(spec.Bodies, spec.Rigs); err != nil {
			return Ref{}, err
		}
		for _, player := range spec.Players {
			if rigs.Root(player) != player {
				return Ref{}, ErrRequestInvalid
			}
		}
		// 在准入锁之外编译流程，且只引用房间自己的定义。
		spec = cloneSpec(spec)
		if levelFlow, err = newFlow(spec, s.cfg.Actions); err != nil {
			return Ref{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return Ref{}, ErrStopping
	}
	if r := s.rooms[spec.ID]; r != nil {
		if !reflect.DeepEqual(r.spec, spec) {
			return Ref{}, ErrRequestInvalid
		}
		// 不能持有全局准入锁等待正在 Step 的玩法，否则慢房间会阻塞其他房间和 Shutdown。
		if r.isStopped() {
			return Ref{}, ErrStopping
		}
		s.metrics.Replayed("create")
		return r.ref, nil
	}
	now := time.Now()
	if fenced {
		// 在查活房之后、分配任何世界之前检查。远端请求即便早就出队，也不能在锁上等过了期限再发布。
		if now.UnixMilli() >= spec.CreateBeforeUnixMilli {
			return Ref{}, ErrCreateExpired
		}
		// 从本次准入开始，墓碑要覆盖最后一次合法的新建；不接受超长的未来截止。
		if time.UnixMilli(spec.CreateBeforeUnixMilli).After(now.Add(s.cfg.MaxLifetime)) {
			return Ref{}, ErrRequestInvalid
		}
	}
	for id, until := range s.retired {
		if now.After(until.until) {
			delete(s.retired, id)
		}
	}
	if _, exists := s.retired[spec.ID]; exists {
		return Ref{}, ErrMissing
	}
	if len(s.retired) >= s.cfg.MaxRooms*16 {
		return Ref{}, ErrCapacity
	}
	if len(s.rooms) >= s.cfg.MaxRooms {
		s.metrics.Refused("create", "capacity")
		return Ref{}, ErrCapacity
	}
	ref := Ref{ID: spec.ID, Epoch: epoch()}
	r := &room{ref: ref, spec: spec, done: make(chan struct{}), members: make(map[int64]*memberState), rigs: rigs, flow: levelFlow}
	if spec.Play != "" {
		err = s.openPlay(r)
	} else {
		err = s.openPhysX(r)
	}
	if err != nil {
		return Ref{}, err
	}
	lifetime := time.Duration(spec.LifetimeSeconds) * time.Second
	if fenced {
		// 工厂/原生分配本身可能很慢。未发布的世界只归此处，不能启动 Run 或触发 Closed。
		now = time.Now()
		if now.UnixMilli() >= spec.CreateBeforeUnixMilli {
			if r.play != nil {
				r.play.Close()
			} else {
				r.world.Close()
			}
			return Ref{}, ErrCreateExpired
		}
		deadline := time.UnixMilli(spec.UntilUnixMilli)
		if relative := now.Add(lifetime); relative.Before(deadline) {
			deadline = relative
		}
		r.ctx, r.cancel = context.WithDeadline(context.Background(), deadline)
	} else {
		r.ctx, r.cancel = context.WithTimeout(context.Background(), lifetime)
	}
	s.rooms[ref.ID] = r
	s.metrics.Accepted("create")
	s.metrics.Depth("rooms", int64(len(s.rooms)))
	go s.run(r.ctx, r)
	return ref, nil
}

func (s *Service) openPhysX(r *room) error {
	spec := r.spec
	w, err := physx.New(-9.81, 1)
	if err != nil {
		return err
	}
	for _, b := range spec.Bodies {
		if b.ID >= 1<<63 {
			w.Close()
			return ErrRequestInvalid
		}
		if err = w.Add(b); err != nil {
			w.Close()
			return err
		}
	}
	for _, j := range spec.Joints {
		if err = w.AddJoint(j); err != nil {
			w.Close()
			return err
		}
	}
	dynamic := 0
	for _, b := range spec.Bodies {
		if b.MotionType() != physx.Static {
			dynamic++
		}
	}
	// 最坏的全可见基线同时包含所有姿态、配置关节和每名成员的一条抓取关节。
	// 还预留上一视野的关系删除项；关节差量不按字节拆帧，准入时给它预留完整空间。
	jointCapacity := len(spec.Joints) + min(s.cfg.MaxPlayers, dynamic)
	bodyBytes := 36 + dynamic*(22+1+gamephysics.QuantizedBodyBytes)
	jointBytes := 4 + jointCapacity*(gamephysics.JointRelationBytes+8)
	if jointCapacity > gamephysics.MaxJointRelations || gamephysics.RoomHeaderBytes+bodyBytes+jointBytes > s.cfg.MaxFrameBytes {
		w.Close()
		return ErrCapacity
	}
	initial := gamephysics.InitialFrame(r.ref.Epoch, spec.Bodies)
	r.latest, err = gamephysics.NewQuantizedSpatialFrameWithRigs(initial, 10, r.rigs)
	if err != nil {
		w.Close()
		return err
	}
	r.world = w
	r.dynamic = make(map[uint64]bool)
	r.grabs, r.grabIntents, r.brokenGrabs = make(map[uint64]uint64), make(map[uint64]grabIntent), make(map[uint64]bool)
	r.joints, _, err = r.sampleJoints()
	if err != nil {
		w.Close()
		return err
	}
	if r.flow != nil {
		r.flow.instance = LevelInstance(r.ref)
	}
	for _, b := range spec.Bodies {
		if b.MotionType() == physx.Dynamic {
			r.dynamic[b.ID] = true
		}
	}
	r.replication = gamephysics.NewReplicationSceneWithRigs(spec.Bodies, spec.Motions, r.rigs)
	r.viewFrame = r.replication.Frame(initial.States)
	return nil
}

func cloneSpec(spec Spec) Spec {
	spec.Bodies = slices.Clone(spec.Bodies)
	spec.Motions = slices.Clone(spec.Motions)
	spec.Joints = slices.Clone(spec.Joints)
	spec.Rigs = slices.Clone(spec.Rigs)
	for i := range spec.Rigs {
		spec.Rigs[i].Bones = slices.Clone(spec.Rigs[i].Bones)
	}
	spec.Players = slices.Clone(spec.Players)
	spec.Regions = slices.Clone(spec.Regions)
	for i := range spec.Regions {
		spec.Regions[i].Watch = slices.Clone(spec.Regions[i].Watch)
	}
	spec.Spawns = slices.Clone(spec.Spawns)
	for i := range spec.Spawns {
		spec.Spawns[i].Positions = slices.Clone(spec.Spawns[i].Positions)
	}
	spec.Flow = slices.Clone(spec.Flow)
	spec.Seats = maps.Clone(spec.Seats)
	return spec
}
func (s *Service) lookup(ref Ref) (*room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, ErrStopping
	}
	r := s.rooms[ref.ID]
	if r == nil || r.ref != ref {
		return nil, ErrMissing
	}
	return r, nil
}
func (s *Service) run(ctx context.Context, r *room) {
	defer func() {
		r.mu.Lock()
		r.stopped.Store(true)
		if r.play != nil {
			for _, v := range r.members {
				r.removeMember(v)
			}
		}
		r.members = nil
		r.mu.Unlock()
		if r.flow != nil {
			// ctx 已取消（下面的 defer r.cancel() 先执行）：在途的业务动作各自返回后房间才算结束。
			r.flow.workers.Wait()
			if left := len(r.flow.waiting); left > 0 {
				s.metrics.Dropped("action_unsettled", left)
				slog.Warn("physicsroom: business actions never dispatched before room end", "room", r.ref.ID, "epoch", r.ref.Epoch, "count", left)
			}
		}
		if r.play != nil {
			r.play.Close()
		} else {
			r.world.Close()
		}
		if s.cfg.Closed != nil {
			s.cfg.Closed(r.ref)
		}
		s.mu.Lock()
		if s.rooms[r.ref.ID] == r {
			delete(s.rooms, r.ref.ID)
			s.retired[r.ref.ID] = retiredRoom{ref: r.ref, until: time.Now().Add(s.cfg.MaxLifetime)}
		}
		s.metrics.Depth("rooms", int64(len(s.rooms)))
		s.mu.Unlock()
		close(r.done)
	}()
	defer r.cancel()
	var err error
	if r.play != nil {
		err = s.runPlay(ctx, r)
	} else {
		err = s.runPhysX(ctx, r)
	}
	if err != nil && ctx.Err() == nil {
		reason := "room_failed"
		if errors.Is(err, ErrLevel) {
			reason = "level_failed"
		}
		s.metrics.Dropped(reason, 1)
		slog.Error("physicsroom: simulation or commit failed", "room", r.ref.ID, "epoch", r.ref.Epoch, "reason", reason, "error", err)
	}
}

func (s *Service) runPhysX(ctx context.Context, r *room) error {
	sampled := make(map[uint64]uint64)
	generations := make(map[uint64]uint64)
	active := make(map[uint64]bool)
	return gamephysics.Run(ctx, r.world, gamephysics.RunConfig{Epoch: r.ref.Epoch, Step: 20 * time.Millisecond, BeforeStep: func(uint64) error {
		if r.flow != nil {
			if err := s.runActions(r); err != nil {
				return err
			}
		}
		return s.updateGrabs(r)
	}, Input: func(tick uint64) []physx.Command {
		r.mu.Lock()
		defer r.mu.Unlock()
		now := time.Now()
		clear(active)
		out := gamephysics.AppendMotionCommands(make([]physx.Command, 0, len(r.spec.Motions)+len(r.members)), r.spec.Bodies, r.spec.Motions, tick)
		for _, m := range r.members {
			if s.expireMember(r, m, now) {
				continue
			}
			if !m.inputAt.IsZero() && now.Sub(m.inputAt) <= s.cfg.InputTTL {
				out = append(out, physx.Command{ID: m.body, Acceleration: m.input.Acceleration, Jump: m.jumpPending && now.Sub(m.jumpAt) <= s.cfg.InputTTL})
				m.jumpPending = false
				sampled[m.body] = m.input.Sequence
				generations[m.body] = m.member.InputGeneration
				active[m.body] = true
			}
		}
		// 稳定输入次序，不能让 map 遍历顺序成为物理重复运行的随机源。
		slices.SortFunc(out, func(a, b physx.Command) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
		return out
	}}, func(ctx context.Context, f gamephysics.Frame) error {
		joints, grabs, err := r.sampleJoints()
		if err != nil {
			return err
		}
		f.Joints = joints
		for i := range f.States {
			f.States[i].InputSequence = sampled[f.States[i].ID]
			f.States[i].InputGeneration = generations[f.States[i].ID]
			f.States[i].InputActive = active[f.States[i].ID]
			if r.flow != nil {
				f.States[i].Teleports = r.flow.teleports[f.States[i].ID]
			}
		}
		// f.States 是本 Tick World.Step 新建的切片：Commit 按契约不修改它（DAO 复制自己的一份），
		// 量化快照与 AOI 索引也复制所需值，之后没有人再修改它，所以本帧只读索引直接引用，不再复制。
		viewFrame := r.replication.AdoptFrame(f.States)
		tick := Tick{Frame: f}
		var occupancy gamephysics.RegionOccupancy
		if r.flow != nil {
			var err error
			if tick, occupancy, err = s.flowTick(r, f, viewFrame); err != nil {
				return err
			}
		}
		settled, err := s.cfg.Commit(ctx, r.ref, tick)
		if err != nil {
			return err
		}
		// 从这里开始才是“已提交”：流程交回的动作、新的区域占用、流程视图都只在提交成功后采纳。
		var levelView []byte
		var levelRevision uint64
		if r.flow != nil {
			if levelView, levelRevision, err = s.flowSettled(ctx, r, tick, occupancy, settled); err != nil {
				return err
			}
		}
		frame, err := gamephysics.NewQuantizedSpatialFrameWithRigs(f, 10, r.rigs)
		if err != nil {
			return err
		}
		r.mu.Lock()
		r.latest = frame
		r.viewFrame = viewFrame
		r.joints, r.committedGrabs = joints, grabs
		if levelView != nil {
			r.levelView, r.levelRevision = levelView, levelRevision
		}
		r.mu.Unlock()
		return nil
	})
}
func (s *Service) Join(ctx context.Context, ref Ref, binding gateway.Binding, bodyID uint64) (Member, error) {
	if err := ctx.Err(); err != nil {
		return Member{}, err
	}
	if binding.Validate() != nil {
		return Member{}, ErrRequestInvalid
	}
	r, err := s.lookup(ref)
	if err != nil {
		return Member{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isStopped() {
		return Member{}, ErrStopping
	}
	old := r.members[binding.PlayerID]
	if old != nil && r.play != nil && s.expireMember(r, old, time.Now()) {
		old = nil
	}
	if old != nil {
		if old.binding != binding || old.body != bodyID {
			return Member{}, ErrMember
		}
		old.seenAt = time.Now()
		return old.member, nil
	}
	if r.play != nil {
		seat, ok := r.spec.Seats[binding.PlayerID]
		if !ok || seat != bodyID {
			return Member{}, ErrMember
		}
	} else {
		if !r.dynamic[bodyID] || r.rigs.Root(bodyID) != bodyID {
			return Member{}, ErrRequestInvalid
		}
		for _, m := range r.members {
			if r.rigs.Root(m.body) == r.rigs.Root(bodyID) {
				return Member{}, ErrMember
			}
		}
	}
	if len(r.members) >= s.cfg.MaxPlayers {
		return Member{}, ErrCapacity
	}
	if r.play != nil {
		if err = r.play.Join(bodyID); err != nil {
			return Member{}, err
		}
	}
	m := Member{InputGeneration: epoch(), Room: ref, PlayerID: binding.PlayerID, Token: token(), Play: r.spec.Play}
	r.members[m.PlayerID] = &memberState{member: m, binding: binding, body: bodyID, seenAt: time.Now()}
	r.memberChanged(bodyID, true)
	s.metrics.Accepted("join")
	return m, nil
}

// memberChanged 记下一次成员加入或离开，供流程当事实用；调用方持有 r.mu。没有流程的房间不记。
func (r *room) memberChanged(body uint64, join bool) {
	if r.flow != nil {
		r.memberFacts = append(r.memberFacts, memberFact{body: body, join: join})
	}
}

// isStopped 同时覆盖 Destroy/Shutdown 已发出取消、但慢玩法调用尚未退出的窗口。
func (r *room) isStopped() bool { return r.stopped.Load() || (r.ctx != nil && r.ctx.Err() != nil) }

func (r *room) removeMember(v *memberState) {
	delete(r.members, v.member.PlayerID)
	if r.play != nil {
		r.play.Leave(v.body)
	}
	r.memberChanged(v.body, false)
}

func (s *Service) expireMember(r *room, v *memberState, now time.Time) bool {
	if now.Sub(v.seenAt) <= s.cfg.MemberTTL {
		return false
	}
	r.removeMember(v)
	s.metrics.Dropped("member_expired", 1)
	return true
}

func (s *Service) member(r *room, m Member) (*memberState, error) {
	if r.isStopped() {
		return nil, ErrStopping
	}
	v := r.members[m.PlayerID]
	if v == nil || v.member != m || (r.play != nil && s.expireMember(r, v, time.Now())) {
		return nil, ErrMember
	}
	return v, nil
}
func (s *Service) Submit(ctx context.Context, m Member, in Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	norm := float64(0)
	for _, v := range in.Acceleration {
		norm += float64(v) * float64(v)
	}
	if in.Acceleration[1] != 0 || in.Sequence == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) || norm > 400 {
		return ErrRequestInvalid
	}
	r, err := s.lookup(m.Room)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := s.member(r, m)
	if err != nil {
		return err
	}
	if r.play != nil {
		if in.GrabTarget != 0 || in.Jump || in.Acceleration != (physx.Vec3{}) || in.Sequence > math.MaxInt64 || !(math.Hypot(float64(in.Play.X), float64(in.Play.Z)) <= 1.00001) {
			return ErrRequestInvalid
		}
	} else if !in.Play.IsZero() {
		return ErrRequestInvalid
	}
	if in.Sequence == v.input.Sequence {
		if in != v.input {
			return ErrSequence
		}
		return nil
	}
	if in.Sequence < v.input.Sequence {
		return ErrSequence
	}
	if r.play != nil {
		if err = r.play.Submit(v.body, in.Sequence, in.Play); err != nil {
			return err // 失败不推进序号、邮箱和租期。
		}
	} else {
		if time.Since(v.jumpAt) > s.cfg.InputTTL {
			v.jumpPending = false
		}
		if v.input.GrabTarget != in.GrabTarget {
			v.grabVersion++
		}
		if in.Jump {
			v.jumpPending = true
			v.jumpAt = time.Now()
		}
	}
	v.input = in
	v.inputAt = time.Now()
	v.seenAt = v.inputAt
	s.metrics.Accepted("input")
	return nil
}

// Poll 仅以 ack 推进游标；响应丢失会重发同一 pending。每人最多一帧、最多 20Hz 新帧。
func (s *Service) Poll(ctx context.Context, m Member, ack uint64) (Delivery, error) {
	if err := ctx.Err(); err != nil {
		return Delivery{}, err
	}
	r, err := s.lookup(m.Room)
	if err != nil {
		return Delivery{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := s.member(r, m)
	if err != nil {
		return Delivery{}, err
	}
	if v.pendingPayload != nil && ack == v.sequence+1 {
		if v.pending != nil { // 只有 PhysX 有需要提交的差量游标；玩法帧总是完整基线。
			if err = v.cursor.Commit(v.pending); err != nil {
				return Delivery{}, err
			}
		}
		metrics.ObserveHistogram("physics.room.ack_wait", nil, time.Since(v.sentAt))
		metrics.IncCounter("physics.room.ack.total", nil, 1)
		v.spareView, v.view = v.view, v.nextView
		v.nextView = nil
		v.joints, v.nextJoints = v.nextJoints, nil
		v.pending = nil
		v.pendingPayload = nil
		v.sequence = ack
		v.spareVisible, v.visible = v.visible, v.nextVisible
		v.nextVisible = nil
		if v.pendingLevelRevision != 0 {
			v.levelRevision = v.pendingLevelRevision
		}
		v.pendingLevel, v.pendingLevelRevision = nil, 0
	} else if ack != v.sequence {
		return Delivery{}, ErrSequence
	}
	v.seenAt = time.Now()
	replay := v.pendingPayload != nil
	if !replay {
		if time.Since(v.sentAt) < 50*time.Millisecond {
			return Delivery{Room: r.ref, Sequence: v.sequence}, nil
		}
		if r.play != nil {
			err = s.planPlayFrame(r, v)
		} else {
			err = s.planPhysXFrame(r, v)
		}
		if err != nil {
			return Delivery{}, err
		}
		v.sentAt = time.Now()
	}
	kind := "new"
	if replay {
		kind = "retry"
	}
	metrics.IncCounter("physics.room.payload_bytes.total", metrics.Labels{"kind": kind}, int64(len(v.pendingPayload)))
	return Delivery{Room: r.ref, Sequence: v.sequence + 1, Payload: slices.Clone(v.pendingPayload), Level: slices.Clone(v.pendingLevel)}, nil
}

func (s *Service) planPhysXFrame(r *room, v *memberState) error {
	snapshot, visible, err := r.latest.VisibleInto(r.visibleObjects, v.spareVisible, v.body, s.cfg.Radius, s.cfg.Margin, v.visible)
	if err != nil {
		return err
	}
	// 备用 map 交给规划后即归本次结果所有；失败时随结果丢弃，下次重新分配。
	v.spareVisible = nil
	view, err := r.viewFrame.PlanInto(r.viewObjects, v.spareView, snapshot, v.body, r.committedGrabs, v.view, s.cfg.Replication)
	v.spareView = nil
	if err != nil {
		return err
	}
	p, err := v.cursor.PlanFields(view.Snapshot, gamephysics.QuantizedLayout())
	clear(snapshot.Objects) // 释放对载荷的引用，容量留给下一次 Poll。
	clear(view.Snapshot.Objects)
	r.visibleObjects, r.viewObjects = snapshot.Objects[:0], view.Snapshot.Objects[:0]
	if err != nil {
		return err
	}
	for class, count := range view.Samples {
		metrics.IncCounter("physics.room.view_changes.total", metrics.Labels{"class": class}, int64(count))
	}
	for class, count := range view.Deferred {
		metrics.IncCounter("physics.room.view_deferred.total", metrics.Labels{"class": class}, int64(count))
	}
	recordFrame(p.Data)
	var own gamephysics.InputAck
	if state, ok := r.viewFrame.State(v.body); ok && state.InputGeneration == v.member.InputGeneration {
		own = gamephysics.InputAck{Sequence: state.InputSequence, Generation: state.InputGeneration, Active: state.InputActive}
	}
	previousJoints := v.joints
	if p.Data[3] == 1 { // Chunk 全量基线也必须重置关系账本。
		previousJoints = nil
	}
	jointDelta, nextJoints, err := gamephysics.PlanJointRelations(r.joints, visible, previousJoints)
	if err != nil {
		return err
	}
	payload, err := gamephysics.RoomPayload(p.Data, own, jointDelta)
	if err != nil {
		return err
	}
	if len(payload) > s.cfg.MaxFrameBytes {
		return ErrCapacity
	}
	v.pending, v.pendingPayload = p, payload
	v.nextView, v.nextJoints = view.Entries, nextJoints
	// 流程视图搭这一帧走：成员还没确认过当前版本就带上，和帧一起冻结，确认后才算送达。
	if r.levelRevision > v.levelRevision {
		v.pendingLevel, v.pendingLevelRevision = r.levelView, r.levelRevision
	}
	v.nextVisible = visible
	return nil
}

func (s *Service) Leave(ctx context.Context, m Member) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := s.lookup(m.Room)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members[m.PlayerID] == nil {
		return nil
	}
	v, err := s.member(r, m)
	if err != nil {
		return err
	}
	r.removeMember(v)
	return nil
}
func (s *Service) Destroy(ctx context.Context, ref Ref) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fctx.BlockingError("physicsroom.Destroy"); err != nil {
		return err
	}
	r, err := s.lookup(ref)
	if err != nil {
		if errors.Is(err, ErrMissing) {
			s.mu.Lock()
			old, ok := s.retired[ref.ID]
			s.mu.Unlock()
			if ok && old.ref == ref {
				return nil
			}
		}
		return err
	}
	r.cancel()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown 超时只返回错误，后台仍等待真实提交退出后释放资源，不提前 Close。
func (s *Service) Shutdown(ctx context.Context) error {
	if err := fctx.BlockingError("physicsroom.Shutdown"); err != nil {
		return err
	}
	s.mu.Lock()
	s.stopping = true
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		rooms = append(rooms, r)
	}
	s.mu.Unlock()
	for _, r := range rooms {
		r.cancel()
	}
	for _, r := range rooms {
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
