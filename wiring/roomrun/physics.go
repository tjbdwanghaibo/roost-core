package roomrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	physicswiring "github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
)

// PhysicsConfig 由部署提供。Scene 只含 PhysX 场景字段，或只有 Jolt 的 Play key。
// SlotBodies 显式映射业务席号到 PhysX 的玩家动态刚体（组内必须是 Root）或 Jolt 注册玩法的席位。
// OpenWindow + Timeout 必须小于 Lifetime；owner 接受的 Lifetime 又不大于其墓碑保留期 MaxLifetime。
type PhysicsConfig struct {
	Mode                          string
	OwnerSID                      int32
	MinPlayers                    int // 0 等价于 1；不要求坐满。
	Timeout, OpenWindow, Lifetime time.Duration
	Scene                         domain.Spec
	SlotBodies                    map[int32]uint64
}

type Physics struct {
	cfg      PhysicsConfig
	configID string
	rooms    domain.Rooms
}

// NewPhysics 不发现 owner 或在失败时换服；Plan 的 Describe 与其他所有调用始终固定到同一 SID。
func NewPhysics(b bus.IBus, cfg PhysicsConfig) (*Physics, error) {
	if nilValue(b) {
		return nil, ErrInvalid
	}
	rooms, err := domain.NewOwnerClient(b, cfg.OwnerSID, cfg.Timeout)
	if err != nil {
		return nil, err
	}
	return newPhysics(rooms, cfg)
}

func newPhysics(rooms domain.Rooms, cfg PhysicsConfig) (*Physics, error) {
	if nilValue(rooms) || !modeKey.MatchString(cfg.Mode) || cfg.OwnerSID <= 0 || cfg.MinPlayers < 0 || cfg.MinPlayers > len(cfg.SlotBodies) || cfg.Timeout <= 0 || cfg.OpenWindow <= 0 || cfg.Lifetime < time.Second || cfg.Lifetime > 24*time.Hour || cfg.Lifetime%time.Second != 0 || cfg.Timeout >= cfg.Lifetime || cfg.OpenWindow >= cfg.Lifetime-cfg.Timeout || len(cfg.SlotBodies) == 0 || len(cfg.SlotBodies) > 1024 {
		return nil, ErrInvalid
	}
	// 冻结嵌套切片和映射，部署外部的改动不会改变同一个 Spec 的重试。
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var frozen PhysicsConfig
	if err = json.Unmarshal(raw, &frozen); err != nil {
		return nil, err
	}
	cfg = frozen
	s := cfg.Scene
	if s.ID != "" || s.Instance != "" || s.LifetimeSeconds != 0 || s.CreateBeforeUnixMilli != 0 || s.UntilUnixMilli != 0 || len(s.Seats) != 0 {
		return nil, ErrInvalid
	}
	var controllable map[uint64]bool
	if s.Play != "" {
		if !modeKey.MatchString(s.Play) || !reflect.DeepEqual(s, domain.Spec{Play: s.Play}) {
			return nil, fmt.Errorf("%w: Play accepts no PhysX fields", ErrInvalid)
		}
	} else {
		if len(s.Bodies) == 0 || len(s.Bodies) > 4096 || len(s.Players) == 0 {
			return nil, fmt.Errorf("%w: scene requires bodies and explicit Players", ErrInvalid)
		}
		rigs, err := gamephysics.NewRigIndex(s.Bodies, s.Rigs)
		if err != nil {
			return nil, err
		}
		bodies := make(map[uint64]physx.Motion, len(s.Bodies))
		for _, b := range s.Bodies {
			if _, exists := bodies[b.ID]; exists || b.ID == 0 || b.ID >= 1<<63 {
				return nil, ErrInvalid
			}
			if err = b.Validate(); err != nil {
				return nil, err
			}
			bodies[b.ID] = b.MotionType()
		}
		controllable = make(map[uint64]bool, len(s.Players))
		for _, body := range s.Players {
			motion, ok := bodies[body]
			if !ok || motion != physx.Dynamic || rigs.Root(body) != body || controllable[body] {
				return nil, fmt.Errorf("%w: invalid player body %d", ErrInvalid, body)
			}
			controllable[body] = true
		}
		if err = gamephysics.ValidateMechanisms(s.Bodies, s.Motions, s.Joints); err != nil {
			return nil, err
		}
		if err = gamephysics.ValidateRegions(s.Bodies, s.Players, s.Regions, s.Spawns, s.DefaultSpawn); err != nil {
			return nil, err
		}
	}
	used := make(map[uint64]bool, len(cfg.SlotBodies))
	for slot, body := range cfg.SlotBodies {
		if slot <= 0 || body == 0 || used[body] || controllable != nil && !controllable[body] {
			return nil, fmt.Errorf("%w: invalid mapping for slot %d", ErrInvalid, slot)
		}
		used[body] = true
	}
	return &Physics{cfg: cfg, configID: digest("physics/v1:" + string(raw)), rooms: rooms}, nil
}

func (b *Physics) Plan(ctx context.Context, req Request) (string, error) {
	req, err := canonical(req, b.cfg.Mode, b.cfg.MinPlayers)
	if err != nil {
		return "", err
	}
	for _, seat := range req.Seats {
		if b.cfg.SlotBodies[seat.Slot] == 0 {
			return "", ErrInvalid
		}
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	instance, err := b.rooms.Describe(ctx)
	if err != nil {
		return "", err
	}
	if !domain.SupportsFencedCreate(instance) {
		return "", fmt.Errorf("%w: owner does not advertise absolute create deadlines", ErrInvalid)
	}
	return encode(savedPlan{Version: 1, Config: b.configID, Request: req, Created: time.Now().UnixNano(), OwnerSID: b.cfg.OwnerSID, Instance: instance})
}

func (b *Physics) read(raw string) (savedPlan, error) {
	p, err := readPlan(raw, b.configID, b.cfg.Mode, b.cfg.MinPlayers)
	if err != nil || !domain.SupportsFencedCreate(p.Instance) || p.OwnerSID != b.cfg.OwnerSID || len(p.Accounts) != 0 {
		return p, ErrInvalid
	}
	for _, s := range p.Request.Seats {
		if b.cfg.SlotBodies[s.Slot] == 0 {
			return p, ErrInvalid
		}
	}
	return p, nil
}

type physicsReceipt struct {
	Plan string
	Ref  domain.Ref
}

func (p savedPlan) ref(plan, receipt string) (domain.Ref, error) {
	var r physicsReceipt
	if len(receipt) > 1024 || json.Unmarshal([]byte(receipt), &r) != nil || r.Plan != digest(plan) || r.Ref.ID != runID(p.Request) || r.Ref.Epoch == 0 {
		return domain.Ref{}, ErrInvalid
	}
	return r.Ref, nil
}

func (b *Physics) create(ctx context.Context, p savedPlan) (domain.Ref, error) {
	s := b.cfg.Scene
	s.CreateBeforeUnixMilli, s.UntilUnixMilli = p.until(b.cfg.OpenWindow).UnixMilli(), p.until(b.cfg.Lifetime).UnixMilli()
	s.Instance, s.ID, s.LifetimeSeconds = p.Instance, runID(p.Request), int64(b.cfg.Lifetime/time.Second)
	if s.Play != "" {
		s.Seats = make(map[int64]uint64, len(p.Request.Seats))
		for _, seat := range p.Request.Seats {
			s.Seats[seat.PlayerID] = b.cfg.SlotBodies[seat.Slot]
		}
	}
	ref, err := b.rooms.Create(ctx, s)
	if err != nil {
		return domain.Ref{}, err
	}
	if ref.ID != s.ID || ref.Epoch == 0 {
		return domain.Ref{}, ErrInvalid
	}
	return ref, nil
}

func (b *Physics) Open(ctx context.Context, plan string) (string, error) {
	p, err := b.read(plan)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	// 创建窗之后也允许原请求问回已发布的 Ref。owner 在锁内决定是重放还是拒绝；
	// 不从现在重新计算任一期限。
	ctx, stop, err := p.openContext(ctx, b.cfg.Lifetime)
	if err != nil {
		return "", err
	}
	defer stop()
	ref, err := b.create(ctx, p)
	if err != nil {
		return "", err
	}
	return encode(physicsReceipt{Plan: digest(plan), Ref: ref})
}

// owner 只核对已存 Instance；它的返回值决不用于生成第二份 Create 请求。
func (b *Physics) owner(ctx context.Context, p savedPlan) error {
	instance, err := b.rooms.Describe(ctx)
	if err != nil {
		return err
	}
	if instance == "" {
		return ErrInvalid
	}
	if instance != p.Instance {
		return ErrOwner
	}
	return nil
}

func (b *Physics) resolve(ctx context.Context, plan, receipt string, player int64) (domain.Ref, Seat, uint64, error) {
	p, err := b.read(plan)
	if err != nil {
		return domain.Ref{}, Seat{}, 0, err
	}
	ref, err := p.ref(plan, receipt)
	if err != nil {
		return domain.Ref{}, Seat{}, 0, err
	}
	s, ok := member(p.Request, player)
	if !ok {
		return domain.Ref{}, Seat{}, 0, ErrMember
	}
	ctx, cancel, err := p.openContext(ctx, b.cfg.Lifetime)
	if err != nil {
		return domain.Ref{}, Seat{}, 0, err
	}
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, b.cfg.Timeout)
	defer stop()
	// receipt 来自已提交的成功 Open，所以该 Ref 一定已存在过：在创建窗内，销房后有墓碑；
	// 窗外，owner 只重放活房。此处不能重新分配世界；身份、墓碑或代际不符均不交付入口。
	live, err := b.create(ctx, p)
	if err != nil {
		return domain.Ref{}, Seat{}, 0, err
	}
	if live != ref {
		return domain.Ref{}, Seat{}, 0, ErrInvalid
	}
	return ref, s, b.cfg.SlotBodies[s.Slot], nil
}

// Access 只下发 Game 入口要显示的席信息；客户端不拿 Rooms.Member，不能靠这个 JSON 加入任意 Ref。
func (b *Physics) Access(ctx context.Context, plan, receipt string, player int64) (string, error) {
	_, s, body, err := b.resolve(ctx, plan, receipt, player)
	if err != nil {
		return "", err
	}
	return encode(struct {
		Mode string `json:"mode"`
		Slot int32  `json:"slot"`
		Body uint64 `json:"body,string"`
		Play string `json:"play,omitempty"`
	}{b.cfg.Mode, s.Slot, body, b.cfg.Scene.Play})
}

func (b *Physics) End(ctx context.Context, plan, receipt string) error {
	p, err := b.read(plan)
	if err != nil {
		return err
	}
	var ref domain.Ref
	if receipt != "" {
		ref, err = p.ref(plan, receipt)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	if err = b.owner(ctx, p); err != nil {
		if errors.Is(err, ErrOwner) {
			return nil
		}
		return err
	}
	if receipt == "" {
		// 包括 End 抢在 Open 前的情况：先在原 owner 建立同一 Ref 再销毁，让墓碑挡住迟到的 Open。
		ref, err = b.create(ctx, p)
		// 相同 spec 在 owner 创建窗内会取得/占住 Ref；窗外只能查回旧 Ref，绝不重建。
		// 两种明确回复都由 owner 在锁内确认；网络超时、停服中或未知结果仍交给下次重试。
		if errors.Is(err, domain.ErrCreateExpired) || errors.Is(err, domain.ErrMissing) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	err = b.rooms.Destroy(ctx, ref)
	if errors.Is(err, domain.ErrMissing) {
		return nil
	} // 具体代际已不存在；旧 Instance 不会在重启后重新接受开房
	return err
}

// ActiveRun 从服务端读取当前绑定仍在席的 Running 局。不存在/已结束/连接已换代/多局歧义都须报错。
// 不得让客户端输入参与选择 mode、plan、receipt 或 body。
type ActiveRun func(context.Context, gateway.Binding) (mode, plan, receipt string, err error)

// PhysicsSeat 接到用同一个 ownerSID 的 NewOwnerClient 装配的 PlayerIngressConfig.Seat。
// 一条 ingress 可以承载同 SID 的多种玩法，但绝不把其他 owner 的 Ref 交给它。
func (r *Registry) PhysicsSeat(ownerSID int32, active ActiveRun) physicswiring.Seat {
	return func(ctx context.Context, binding gateway.Binding) (domain.Ref, uint64, error) {
		if active == nil || binding.Validate() != nil || ownerSID <= 0 {
			return domain.Ref{}, 0, ErrInvalid
		}
		mode, plan, receipt, err := active(ctx, binding)
		if err != nil {
			return domain.Ref{}, 0, err
		}
		backend, _ := r.Lookup(mode)
		b, ok := backend.(*Physics)
		if !ok || b == nil || b.cfg.OwnerSID != ownerSID || mode != b.cfg.Mode {
			return domain.Ref{}, 0, ErrInvalid
		}
		ref, _, body, err := b.resolve(ctx, plan, receipt, binding.PlayerID)
		return ref, body, err
	}
}

var _ Backend = (*Physics)(nil)
