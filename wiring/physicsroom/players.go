package physicsroom

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"sync"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
	"google.golang.org/protobuf/encoding/protowire"
)

// PlayersName 是 PlayerIngress 作为 Mod 的名字。
const PlayersName app.ModName = "physicsroom.players"

// Seat 由业务决定一个已认证绑定进入哪个房间、控制哪个动态刚体（开房、权限与匹配属于业务）。
// 它在该连接的首个输入上调用一次，可以阻塞（例如按需建房）；返回错误时本次输入失败，下一次输入重试。
type Seat func(ctx context.Context, binding gateway.Binding) (room domain.Ref, bodyID uint64, err error)

// SeatRoute 从已认证绑定的服务端开局记录原子地取得固定 owner client、房间和受控刚体。
// 不得使用客户端传来的 owner、Ref 或刚体号。解析失败可重试；一旦返回有效席位，即使 Join 回包丢失，
// 同一绑定也只在该 owner 上重试。要进入另一局必须换绑定。
type SeatRoute func(ctx context.Context, binding gateway.Binding) (rooms domain.Rooms, room domain.Ref, bodyID uint64, err error)

// Game 是 PlayerIngress 用到的 Game 侧接入能力；*gateway.GameIngress 实现它。
type Game interface {
	Pusher
	SessionReceiver(sessionID string) (gateway.Binding, uint64, bool)
}

// Content 由业务返回某个已认证绑定所在房间的固定内容（UGC 关卡字节、SHA-256 与受控刚体）。
// 必须与 Seat 或 SeatRoute 对同一绑定选出的房间和刚体一致；内容发布、审核与存储属于业务。
type Content func(ctx context.Context, binding gateway.Binding) (RoomContent, error)

// RoomContent 是内容握手的应答：客户端按 SHA256 校验 Data 后再按描述建场景，Body 是服务器选定的受控刚体。
type RoomContent struct {
	Data   []byte
	SHA256 string
	Body   uint64
}

// PlayerIngressConfig 的消息号属于客户端协议，由业务分配（不能为 0，也不能相同）。
// 默认输入载荷是 Protobuf RoomInput：uint64 sequence=1; float acceleration_x=2; float acceleration_z=3; bool jump=4;
// uint64 grab_target=5（0 松手，可否抓取由房间服务校验）。输入应答是 RoomInputAck：uint64 input_generation=1
// （成员代际；实际采样序列随已提交帧的 RP4 私有头下发，不能用应答裁剪客户端预测历史）。
// ContentMessageID 与 Content 可选、同时设置：空载荷请求返回 RoomLevel：bytes content=1; string sha256=2;
// uint64 controlled_body=3。
// LevelMessageID 可选：非 0 时把流程的公开状态（Protobuf RoomLevelView，见 domain.LevelView）用这个消息号推给
// 客户端，每个版本一次，重连后先收到最新的一份；为 0 时不推送。
type PlayerIngressConfig struct {
	InputMessageID uint32
	FrameMessageID uint32
	Seat           Seat      // 固定 owner，与 Route 恰好设置一个。
	Route          SeatRoute // 按绑定选择 owner，同一入口可服务多个 owner。
	// RouteDependencies 是 Route 使用的部署 Mod 名（如提供开局注册表或成员查询的 Mod），不是能力名。
	// 仅用于 Route 模式；GameIngress 和提供总线的 NATS Mod 已是硬依赖，无需重复列出。
	RouteDependencies []app.ModName
	ContentMessageID  uint32
	Content           Content
	LevelMessageID    uint32
	// Play 表示主消息号只接 Jolt 玩法房间；Join 回执里的类型必须与输入协议一致，不从帧内容猜协议。
	// 输入为 Protobuf：uint64 sequence=1（1..MaxInt64），float x=2、z=3（方向长度 ≤ 1.00001），
	// bool attack=4、roll=5。输入应答仍是成员代际；帧改用 Protobuf，原样推送 owner 编好的字节。
	Play bool
	// 混合入口：Play 为 false 时可成对设置，主消息号仍属物理协议，另用这对消息号接玩法房间。
	// 两类连接共用同一套配座回调和连接表；已入席后错用另一类输入号会被丢弃（无应答），不退席。
	PlayInputMessageID uint32
	PlayFrameMessageID uint32
}

// PlayerIngress 是 Game 进程里把已认证连接接到物理房间的正式接线（PHYSICS-ROOM-SERVICE「装配」第 6 步）：
//
//   - OnActive 记下绑定并给它一个随连接结束而取消的上下文；OnClosed 取消它。两者只改内存表，快速返回。
//   - Dispatch 按入口配置解码输入；首个输入经 Seat 或 Route 取得可信席位、Join，并为这个成员
//     启动唯一的 Relay；之后每个输入 Submit 到服务端保存的 Member。Binding 取自 GameIngress 的认证记录，
//     不采信客户端字段；成员令牌不出 Game 进程。
//   - Relay 随连接取消而结束并 Leave；Relay 因出站或 RPC 错误结束时关闭该连接，客户端重连得到新成员与新基线。
//
// 其他消息号返回 ErrRequestInvalid：业务有自己的协议分发时，把这个消息号转给 Dispatch。
// 固定 owner 时依赖 GameIngressMod 与房间能力；按绑定路由时依赖 GameIngressMod、NATS 及部署声明的 Mod。
type PlayerIngress struct {
	cfg PlayerIngressConfig

	mu      sync.Mutex
	route   SeatRoute // Attach 时确定；固定 owner 模式把旧 Seat 适配到同一条入席路径。
	game    Game
	closing bool
	conns   map[gateway.Binding]*playerConn
	work    sync.WaitGroup // 已准入的 Dispatch 及 Relay；排空后才可停其依赖。
}

type playerSeat struct {
	rooms domain.Rooms
	ref   domain.Ref
	body  uint64
}

type playerConn struct {
	mu      sync.Mutex // 串行化同一连接的 Join 与 Submit；不跨连接持有
	ctx     context.Context
	cancel  context.CancelFunc
	joined  bool
	seat    playerSeat // c.mu 保护；Route 成功后直到断链都不换 client/ref/body。
	member  domain.Member
	binding gateway.Binding
}

type inputRoute struct {
	play    bool
	frameID uint32
}

func NewPlayerIngress(cfg PlayerIngressConfig) (*PlayerIngress, error) {
	if (cfg.Seat == nil) == (cfg.Route == nil) || (cfg.Route == nil && len(cfg.RouteDependencies) != 0) {
		return nil, domain.ErrRequestInvalid
	}
	if cfg.InputMessageID == 0 || cfg.FrameMessageID == 0 || (cfg.ContentMessageID == 0) != (cfg.Content == nil) {
		return nil, domain.ErrRequestInvalid
	}
	if (cfg.PlayInputMessageID == 0) != (cfg.PlayFrameMessageID == 0) || (cfg.Play && cfg.PlayInputMessageID != 0) {
		return nil, domain.ErrRequestInvalid
	}
	ids := [...]uint32{cfg.InputMessageID, cfg.FrameMessageID, cfg.ContentMessageID, cfg.LevelMessageID, cfg.PlayInputMessageID, cfg.PlayFrameMessageID}
	for i, id := range ids {
		if id != 0 && slices.Contains(ids[:i], id) {
			return nil, domain.ErrRequestInvalid
		}
	}
	cfg.RouteDependencies = slices.Clone(cfg.RouteDependencies)
	return &PlayerIngress{cfg: cfg, conns: make(map[gateway.Binding]*playerConn)}, nil
}

// Attach 只调用一次。Seat 模式传固定 rooms；Route 模式必须传 nil，由回调提供各局的 client。
// 手动装配的部署负责在 Attach 前备好路由依赖，等 Close 排空后再停总线。
func (p *PlayerIngress) Attach(rooms domain.Rooms, game Game) error {
	if missingProvider(game) || (p.cfg.Route != nil && rooms != nil) || (p.cfg.Route == nil && missingProvider(rooms)) {
		return domain.ErrRequestInvalid
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing || p.game != nil {
		return domain.ErrStopping
	}
	p.game, p.route = game, p.cfg.Route
	if p.route == nil {
		p.route = func(ctx context.Context, binding gateway.Binding) (domain.Rooms, domain.Ref, uint64, error) {
			ref, body, err := p.cfg.Seat(ctx, binding)
			return rooms, ref, body, err
		}
	}
	return nil
}

// 拒绝装在接口里的 nil 指针，否则准入会成功却在第一次 RPC 时崩溃。
func missingProvider(provider any) bool {
	v := reflect.ValueOf(provider)
	return !v.IsValid() || (v.Kind() == reflect.Pointer && v.IsNil())
}

// Ready 供 GameIngress 的准入检查使用：已接上且未关闭。
func (p *PlayerIngress) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.game != nil && !p.closing
}

func (p *PlayerIngress) OnActive(binding gateway.Binding, _ uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return domain.ErrStopping
	}
	ctx, cancel := context.WithCancel(context.Background())
	if old := p.conns[binding]; old != nil {
		old.cancel()
	}
	p.conns[binding] = &playerConn{ctx: ctx, cancel: cancel, binding: binding}
	slog.Debug("physicsroom player active", "player", binding.PlayerID, "session", binding.SessionID)
	return nil
}

func (p *PlayerIngress) OnClosed(binding gateway.Binding, _ uint64) {
	p.mu.Lock()
	c := p.conns[binding]
	delete(p.conns, binding)
	p.mu.Unlock()
	if c != nil {
		c.cancel()
		slog.Debug("physicsroom player closed", "player", binding.PlayerID)
	}
}

func (p *PlayerIngress) Dispatch(ctx context.Context, session gateway.Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (any, error) {
	reply, err := p.dispatchResponse(ctx, session, id, seq, kind, payload)
	if reply == nil {
		return nil, err // 不能把“无应答”装成非 nil 的 interface。
	}
	return reply, err
}

func (p *PlayerIngress) dispatchResponse(ctx context.Context, session gateway.Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (*gateway.TCPResponse, error) {
	if session == nil || kind != wire.PayloadProtobuf || id == 0 {
		return nil, domain.ErrRequestInvalid
	}
	var route inputRoute
	switch id {
	case p.cfg.InputMessageID:
		route = inputRoute{play: p.cfg.Play, frameID: p.cfg.FrameMessageID}
	case p.cfg.PlayInputMessageID:
		route = inputRoute{play: true, frameID: p.cfg.PlayFrameMessageID}
	case p.cfg.ContentMessageID:
		if len(payload) != 0 {
			return nil, domain.ErrRequestInvalid
		}
	default:
		return nil, domain.ErrRequestInvalid
	}
	p.mu.Lock()
	game := p.game
	if p.closing || game == nil {
		p.mu.Unlock()
		return nil, domain.ErrStopping
	}
	p.work.Add(1)
	p.mu.Unlock()
	defer p.work.Done()
	binding, _, ok := game.SessionReceiver(session.Principal().SessionID)
	if !ok {
		return nil, gateway.ErrBindingStale
	}
	if id == p.cfg.ContentMessageID {
		return p.content(ctx, binding, id, seq)
	}
	p.mu.Lock()
	c := p.conns[binding]
	p.mu.Unlock()
	if c == nil {
		return nil, gateway.ErrBindingStale
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	// 已入席后先核对 owner 的成员类型，再解码。GameIngress 把 Dispatch 错误当作执行结果未知，
	// Gate 会因此断开连接；这里正常结束分发但不提交、不回 ack，保留原成员与 Relay。
	if c.joined && (c.member.Play != "") != route.play {
		return nil, nil
	}
	input, err := decodeInput(payload, route.play)
	if err != nil {
		return nil, err
	}
	if !c.joined {
		if err = p.join(ctx, game, session, c, route); err != nil {
			return nil, err
		}
	}
	if err = c.seat.rooms.Submit(ctx, c.member, input); err != nil {
		return nil, err
	}
	if route.play {
		if input.Sequence%20 == 0 {
			slog.Debug("physicsroom play input accepted", "player", binding.PlayerID, "sequence", input.Sequence, "play", input.Play)
		}
	} else if input.Jump || input.Sequence%20 == 0 {
		slog.Debug("physicsroom input accepted", "player", binding.PlayerID, "sequence", input.Sequence, "acceleration", input.Acceleration, "jump", input.Jump)
	}
	// RoomInputAck 只回成员代际：客户端重连后据此区分新旧成员的采样确认。
	ack := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), c.member.InputGeneration)
	return &gateway.TCPResponse{MessageID: id, Sequence: seq, Payload: ack}, nil
}

// content 应答内容握手；不建房、不 Join，只读业务给出的固定内容。
func (p *PlayerIngress) content(ctx context.Context, binding gateway.Binding, id, seq uint32) (*gateway.TCPResponse, error) {
	c, err := p.cfg.Content(ctx, binding)
	if err != nil {
		return nil, err
	}
	if len(c.Data) == 0 || c.SHA256 == "" || c.Body == 0 {
		return nil, domain.ErrRequestInvalid
	}
	data := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), c.Data)
	data = protowire.AppendString(protowire.AppendTag(data, 2, protowire.BytesType), c.SHA256)
	data = protowire.AppendVarint(protowire.AppendTag(data, 3, protowire.VarintType), c.Body)
	return &gateway.TCPResponse{MessageID: id, Sequence: seq, Payload: data}, nil
}

// join 在持有 c.mu 时调用：选房、Join，并登记唯一的 Relay。Close 之后不再启动新的 Relay。
func (p *PlayerIngress) join(ctx context.Context, game Game, session gateway.Session, c *playerConn, route inputRoute) error {
	// 配座可能阻塞；无论是请求到期还是绑定关闭，正在进行的业务查询和 Join 都应停止。
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	// 保持旧 Seat 在入席失败后重新配座的约定。Route 则在首次解析成功时就固定，
	// 不能因 Join 结果未知而带着同一个绑定去另一个 owner 或另一局。
	if c.seat.rooms == nil || p.cfg.Route == nil {
		rooms, ref, body, err := p.route(ctx, c.binding)
		if err != nil {
			return err
		}
		if p.cfg.Route != nil && (missingProvider(rooms) || ref.ID == "" || ref.Epoch == 0 || body == 0) {
			return domain.ErrRequestInvalid
		}
		c.seat = playerSeat{rooms: rooms, ref: ref, body: body}
	}
	seat := c.seat
	if err := c.ctx.Err(); err != nil {
		return err
	}
	member, err := seat.rooms.Join(ctx, seat.ref, c.binding, seat.body)
	if err != nil {
		return err
	}
	// 席位的房间类型不符时，归还刚取得的成员；不能用错误的 codec 发哪怕一帧或一条输入。
	if (member.Play != "") != route.play {
		leaveMember(seat.rooms, member)
		return domain.ErrRequestInvalid
	}
	p.mu.Lock()
	if p.closing || p.conns[c.binding] != c {
		closing := p.closing
		p.mu.Unlock()
		leaveMember(seat.rooms, member)
		if closing {
			return domain.ErrStopping
		}
		return gateway.ErrBindingStale
	}
	p.work.Add(1)
	p.mu.Unlock()
	c.member, c.joined = member, true
	go func() {
		defer p.work.Done()
		kind := wire.PayloadSync
		if route.play {
			kind = wire.PayloadProtobuf
		}
		err := relay(c.ctx, seat.rooms, game, c.binding, member, route.frameID, p.cfg.LevelMessageID, kind)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("physicsroom relay ended", "player", c.binding.PlayerID, "room", member.Room.ID, "error", err)
			_ = session.Close(err)
		}
	}()
	slog.Debug("physicsroom player joined", "player", c.binding.PlayerID, "room", seat.ref.ID, "body", seat.body)
	return nil
}

// Close 拒绝新的绑定与输入，取消全部连接的 Relay（各自 Leave），在 ctx 内排空它们和在途分发。
// 超时返回 ctx 的错误，Relay 仍在后台结束；调用方不得先停掉房间能力所依赖的总线。
func (p *PlayerIngress) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closing = true
	conns := p.conns
	p.conns = make(map[gateway.Binding]*playerConn)
	p.mu.Unlock()
	for _, c := range conns {
		c.cancel()
	}
	done := make(chan struct{})
	go func() { p.work.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Mod 接线只在固定 owner 模式要求 Rooms 能力；动态模式的 owner client 已由部署创建。
func (*PlayerIngress) Name() app.ModName { return PlayersName }
func (p *PlayerIngress) DependsOn() []app.ModName {
	if p.cfg.Route != nil {
		return append([]app.ModName{gatewiring.GameIngressName, mods.ModNats}, p.cfg.RouteDependencies...)
	}
	return []app.ModName{gatewiring.GameIngressName, domain.CapabilityName}
}
func (*PlayerIngress) Init(*viper.Viper) error { return nil }
func (p *PlayerIngress) Provide(r *app.Registry) error {
	game, ok := app.Lookup[*gateway.GameIngress](r, gatewiring.GameIngressName)
	if !ok {
		return errors.New("physicsroom players: game ingress missing")
	}
	if p.cfg.Route != nil {
		if b, ok := app.Lookup[bus.IBus](r, mods.ModBus); !ok || missingProvider(b) {
			return errors.New("physicsroom players: route bus missing")
		}
		return p.Attach(nil, game)
	}
	rooms, ok := app.Lookup[domain.Rooms](r, domain.CapabilityName)
	if !ok {
		return errors.New("physicsroom players: rooms capability missing")
	}
	return p.Attach(rooms, game)
}
func (*PlayerIngress) Start() error { return nil }
func (p *PlayerIngress) Stop()      { _ = p.StopWithContext(context.Background()) }
func (p *PlayerIngress) StopWithContext(ctx context.Context) error {
	return p.Close(ctx)
}

var _ app.Mod = (*PlayerIngress)(nil)
var _ app.ModStopperWithContext = (*PlayerIngress)(nil)
var _ Game = (*gateway.GameIngress)(nil)

// 两种输入的字段号和 wire type 相同，但语义不同。先严格解析公共布局，再按入口配置生成房间输入。
// 物理房间的加速度和抓取合法性仍由 Service.Submit 检查；不对旧协议施加 Play 的方向和序号限制。
func decodeInput(data []byte, play bool) (domain.Input, error) {
	var in domain.Input
	var x, z float32
	var action bool
	var fifth uint64
	seen := uint8(0)
	for len(data) > 0 {
		field, typ, n := protowire.ConsumeTag(data)
		if n < 0 || field < 1 || field > 5 {
			return in, domain.ErrRequestInvalid
		}
		data = data[n:]
		bit := uint8(1 << field)
		if seen&bit != 0 {
			return in, domain.ErrRequestInvalid
		}
		seen |= bit
		if field == 2 || field == 3 {
			if typ != protowire.Fixed32Type {
				return in, domain.ErrRequestInvalid
			}
			v, n := protowire.ConsumeFixed32(data)
			if n < 0 {
				return in, domain.ErrRequestInvalid
			}
			data = data[n:]
			if field == 2 {
				x = math.Float32frombits(v)
			} else {
				z = math.Float32frombits(v)
			}
			continue
		}
		if typ != protowire.VarintType {
			return in, domain.ErrRequestInvalid
		}
		v, n := protowire.ConsumeVarint(data)
		if n < 0 {
			return in, domain.ErrRequestInvalid
		}
		data = data[n:]
		if field == 1 {
			in.Sequence = v
		} else if field == 5 {
			fifth = v
		} else if v > 1 {
			return in, domain.ErrRequestInvalid
		} else {
			action = v == 1
		}
	}
	if in.Sequence == 0 {
		return in, domain.ErrRequestInvalid
	}
	if play {
		// 正向判断长度也会排除 NaN 和无穷大。
		if in.Sequence > math.MaxInt64 || fifth > 1 || !(math.Hypot(float64(x), float64(z)) <= 1.00001) {
			return in, domain.ErrRequestInvalid
		}
		in.Play = domain.PlayInput{X: x, Z: z, Attack: action, Roll: fifth == 1}
	} else {
		in.Acceleration[0], in.Acceleration[2] = x, z
		in.Jump, in.GrabTarget = action, fifth
	}
	return in, nil
}
