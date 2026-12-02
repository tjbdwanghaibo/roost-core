package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	roomwiring "github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
	"google.golang.org/protobuf/encoding/protowire"
)

// 本适配器只替换部署边界：认证后的 Gate 会话直连正式 Room API，省去 RPC/NATS。
// PhysX、Nest 提交、AOI、RP4/RC2 编解码都使用生产实现；Poll 的 ACK 和 Relay 一样
// 表示可靠出站准入，客户端是否应用由独立 observer 测量。
type roomScenario struct {
	cfg                 scenarioConfig
	host                *roomwiring.EntityHost
	rooms               *domain.Service
	ref                 domain.Ref
	level               gamephysics.Level
	content             []byte
	digest              string
	mu                  sync.Mutex
	members             map[int]*roomMember
	lifetime            context.Context
	stop                context.CancelFunc
	relays              sync.WaitGroup
	closing             bool
	relayErrors         []error
	reportedRelayErrors int
}

type roomMember struct {
	member  domain.Member
	binding gateway.Binding
	session gateway.ConnectionSession
}

func newRoomScenario(cfg scenarioConfig) (scenario, error) {
	if cfg.Players < 1 || cfg.Players > gamephysics.CrowdPlayers || cfg.Period != 50*time.Millisecond {
		return nil, errors.New("room benchmark requires 1..20 players and a 50ms replication period")
	}
	if physx.Version() == "unavailable" {
		return nil, physx.ErrUnavailable
	}
	l, content, digest, err := roomBenchmarkLevel(cfg.Players)
	if err != nil {
		return nil, err
	}
	// 仅本压测程序使用的 Entity kind；不向生产库注册固定业务 kind。
	if err = entity.RegisterEntityKindCategory(242, 1); err != nil {
		return nil, err
	}
	host, err := roomwiring.NewEntityHost(242, 1, 1, nest.NestOptionWithWorkerPools(
		nest.WorkerPoolConfig{Workers: 4, QueueCap: 256},
		nest.WorkerPoolConfig{Workers: 1, QueueCap: 16},
		nest.WorkerPoolConfig{Workers: 1, QueueCap: 16}))
	if err != nil {
		return nil, err
	}
	s := &roomScenario{cfg: cfg, host: host, level: l, content: content, digest: digest, members: make(map[int]*roomMember)}
	s.lifetime, s.stop = context.WithCancel(context.Background())
	applied := make(map[uint64]uint64) // Commit 由单个物理执行器串行调用。
	roomCfg := domain.DefaultConfig(func(ctx context.Context, ref domain.Ref, tick domain.Tick) (domain.Settled, error) {
		settled, err := host.Commit(ctx, ref, tick)
		if err == nil {
			s.record("commit", 0, tick.Frame.Tick)
			for _, state := range tick.Frame.States {
				player := int(state.ID) - gamephysics.CrowdCapsules
				if player >= 1 && player <= cfg.Players && state.InputSequence > applied[state.ID] {
					applied[state.ID] = state.InputSequence
					s.record("input_applied", player, state.InputSequence)
				}
			}
		}
		return settled, err
	})
	roomCfg.MaxRooms = 1
	roomCfg.Closed = host.Forget
	s.rooms, err = domain.New(roomCfg)
	if err != nil {
		s.stop()
		_ = host.Close(context.Background())
		return nil, err
	}
	instance, err := s.rooms.Describe(context.Background())
	if err == nil {
		s.ref, err = s.rooms.Create(context.Background(), domain.Spec{Instance: instance, ID: "weaknet-room", Bodies: l.Bodies, Players: l.Players, LifetimeSeconds: 3600})
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// 额外静态建筑属于真实碰撞世界，在围场外，不改变围场内 AOI 内容。所有矩阵行
// 使用同一关卡；大快照只改变内容同步时刻，不改变物理场景或填充无效字节。
func roomBenchmarkLevel(players int) (gamephysics.Level, []byte, string, error) {
	l := gamephysics.Level{Version: gamephysics.LevelVersion, Revision: 1, Name: "weaknet-crowd-256", Bodies: gamephysics.CrowdScene()}
	for p := 1; p <= players; p++ {
		l.Players = append(l.Players, uint64(gamephysics.CrowdCapsules+p))
	}
	for i := 0; len(l.Bodies) < 256; i++ {
		l.Bodies = append(l.Bodies, physx.Body{ID: uint64(30000 + i), Shape: physx.Box, Motion: physx.Static,
			Position:   physx.Vec3{100 + float32(i%16)*4, 1 + float32(i%7)/4, 100 + float32(i/16)*4},
			Dimensions: physx.Vec3{1 + float32(i%3)/4, 1 + float32(i%7)/4, 1 + float32(i%5)/4}})
	}
	data, digest, err := l.Content()
	return l, data, digest, err
}

func (s *roomScenario) record(event string, player int, sequence uint64) {
	if s.cfg.Record != nil {
		s.cfg.Record(event, player, sequence, time.Now())
	}
}
func (s *roomScenario) Join(ctx context.Context, player int, session gateway.ConnectionSession) error {
	if player < 1 || player > s.cfg.Players || session == nil || session.Principal().PlayerID != int64(player) {
		return domain.ErrRequestInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return domain.ErrStopping
	}
	if old := s.members[player]; old != nil {
		if old.session.ConnectionID() == session.ConnectionID() {
			return nil
		}
		return domain.ErrMember // 本矩阵不自动重连或重用旧游标。
	}
	binding := gateway.Binding{PlayerID: int64(player), SessionID: session.Principal().SessionID,
		ConnectionNonce: session.ConnectionID(), BindID: session.ConnectionID(),
		Gate: gateway.ProcessIdentity{ServerID: 1, Incarnation: "weaknet-local-gate"},
		Game: gateway.ProcessIdentity{ServerID: 2, Incarnation: "weaknet-local-game"}}
	member, err := s.rooms.Join(ctx, s.ref, binding, uint64(gamephysics.CrowdCapsules+player))
	if err != nil {
		return err
	}
	m := &roomMember{member: member, binding: binding, session: session}
	s.members[player] = m
	s.relays.Add(1)
	go func() {
		defer s.relays.Done()
		err := roomwiring.Relay(s.lifetime, s.rooms, roomRelayPusher{s, m}, binding, member, stateMessage, 0)
		if err != nil && s.lifetime.Err() == nil {
			s.mu.Lock()
			s.relayErrors = append(s.relayErrors, fmt.Errorf("room player %d relay: %w", player, err))
			s.mu.Unlock()
			_ = session.Close(err)
		}
	}()
	return nil
}
func (s *roomScenario) lookup(player int) (*roomMember, error) {
	s.mu.Lock()
	m := s.members[player]
	s.mu.Unlock()
	if m == nil {
		return nil, domain.ErrMember
	}
	return m, nil
}
func (s *roomScenario) Input(ctx context.Context, player int, sequence uint64) error {
	m, err := s.lookup(player)
	if err != nil {
		return err
	}
	// 输入由业务序号确定，跨 TCP/Hybrid 运行不依赖墙钟或上次收到的物理位置。
	a := (float64(player)-.5)*2*math.Pi/gamephysics.CrowdPlayers + float64((sequence-1)/60%4)*math.Pi/2
	return s.rooms.Submit(ctx, m.member, domain.Input{Sequence: sequence,
		Acceleration: physx.Vec3{float32(-10 * math.Cos(a)), 0, float32(-10 * math.Sin(a))}, Jump: sequence%100 == 0})
}
func (s *roomScenario) Snapshot(ctx context.Context, player int) error {
	m, err := s.lookup(player)
	if err != nil {
		return err
	}
	data := roomContentPacket(s.content, s.digest, uint64(gamephysics.CrowdCapsules+player))
	s.record("snapshot_started", player, uint64(len(data)))
	if err = s.push(ctx, m, snapshotDataMessage, wire.PayloadProtobuf, data); err == nil {
		s.record("snapshot_sent", player, uint64(len(data)))
	}
	return err
}
func (s *roomScenario) Tick(ctx context.Context) error {
	// 物理 50Hz 和每成员 Relay 20Hz 各自由正式执行器驱动，压测总循环不再
	// 串行 Poll 所有成员。这里只转交异步失败，避免网络延迟改变其他成员采样率。
	s.mu.Lock()
	defer s.mu.Unlock()
	err := errors.Join(s.relayErrors[s.reportedRelayErrors:]...)
	s.reportedRelayErrors = len(s.relayErrors)
	return errors.Join(ctx.Err(), err)
}

type roomRelayPusher struct {
	scenario *roomScenario
	member   *roomMember
}

func (p roomRelayPusher) PushBound(ctx context.Context, binding gateway.Binding, id uint32, kind wire.PayloadKind, data []byte) error {
	if binding != p.member.binding || id != stateMessage || kind != wire.PayloadSync {
		return domain.ErrRequestInvalid
	}
	if err := p.scenario.push(ctx, p.member, id, kind, data); err != nil {
		return err
	}
	// RP4 的关节段后是正式 RC2 header；这里只读 tick 作入队阶段记录，不替代客户端 Apply。
	jointBytes := int(binary.LittleEndian.Uint32(data[20:24]))
	tick := binary.LittleEndian.Uint64(data[gamephysics.RoomHeaderBytes+jointBytes+20:])
	p.scenario.record("frame_queued", int(binding.PlayerID), tick)
	return nil
}

func (s *roomScenario) push(ctx context.Context, m *roomMember, messageID uint32, kind wire.PayloadKind, data []byte) error {
	if s.cfg.Runtime == nil {
		// 仅领域正确性测试使用内存会话；正式 server 总是注入 TCPRuntime。
		return m.session.WritePacket(ctx, messageID, 0, kind, true, data)
	}
	// 会话 ID 已在认证后绑定；整个实验拒绝重连。必须通过每连接有界队列，
	// 不能在串行 Tick 里同步写 socket，否则一个 TCP 停读者会拖住其他玩家。
	if kind == wire.PayloadSync {
		return s.cfg.Runtime.PushSyncSession(ctx, m.session.Principal().SessionID, messageID, data)
	}
	return s.cfg.Runtime.PushSession(ctx, m.session.Principal().SessionID, messageID, data)
}
func (s *roomScenario) Close() error {
	s.mu.Lock()
	s.closing = true
	s.stop()
	s.mu.Unlock()
	s.relays.Wait() // Relay 先 Leave；再排空物理提交，最后停 Nest。
	s.mu.Lock()
	relayErr := errors.Join(s.relayErrors...)
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s.rooms != nil {
		if err := s.rooms.Shutdown(ctx); err != nil {
			return errors.Join(relayErr, err)
		}
	}
	return errors.Join(relayErr, s.host.Close(ctx))
}
func (s *roomScenario) Details() map[string]any {
	// Tick 只报告新增错误；完整记录保留到最终报告，包括末次 Tick 后退出的 Relay。
	s.mu.Lock()
	relayErrors := make([]string, len(s.relayErrors))
	for i, err := range s.relayErrors {
		relayErrors[i] = err.Error()
	}
	s.mu.Unlock()
	return map[string]any{"scenario": "room", "physics": physx.Version(), "physics_hz": 50, "replication_hz": 20,
		"relay_errors": relayErrors,
		"players":      s.cfg.Players, "bodies": len(s.level.Bodies), "player_balls": 20, "capsules": 50, "large_balls": 1,
		"aoi_radius": 12, "aoi_margin": 2, "requested_snapshot_bytes": s.cfg.SnapshotBytes,
		"actual_snapshot_bytes": len(roomContentPacket(s.content, s.digest, 51)), "level_json_bytes": len(s.content),
		"level_content_limit_bytes": gamephysics.MaxLevelBytes, "level_view_limit_bytes": domain.MaxLevelViewBytes,
		"room_frame_limit_bytes": 64 << 10, "snapshot_kind": "RoomLevel protobuf: validated Level JSON + SHA256 + controlled_body",
		"state_kind": "RP4 input ack + RC2 AOI field deltas", "commit": "EntityHost/Nest RequestSettled",
		"adapter":       "authenticated Gate session -> local Room API + formal per-member Relay; bypasses PlayerIngress, RPC and NATS",
		"delivery_ack":  "reliable Gate outbound admission; client application measured separately",
		"capsule_input": "passive PhysX bodies; Room service has no NPC input producer"}
}

// 与 PlayerIngress.content 的 RoomLevel 字段一致，不另造压测大帧格式。
func roomContentPacket(content []byte, digest string, body uint64) []byte {
	out := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), content)
	out = protowire.AppendString(protowire.AppendTag(out, 2, protowire.BytesType), digest)
	return protowire.AppendVarint(protowire.AppendTag(out, 3, protowire.VarintType), body)
}

type roomObserver struct {
	body              uint64
	replica           gamephysics.RoomReplica
	generation, input uint64
}

func newRoomObserver(player int) (observer, error) {
	if player < 1 || player > gamephysics.CrowdPlayers {
		return nil, domain.ErrRequestInvalid
	}
	return &roomObserver{body: uint64(gamephysics.CrowdCapsules + player)}, nil
}
func (o *roomObserver) Observe(packet *wire.Packet) (observed, error) {
	if packet == nil {
		return observed{}, wire.ErrInvalidPacket
	}
	switch packet.MsgID {
	case stateMessage:
		if packet.Flags != wire.FlagPush|wire.FlagSync {
			return observed{}, wire.ErrInvalidPacket
		}
		if err := o.replica.Apply(packet.Payload); err != nil {
			return observed{}, err
		}
		if _, ok := o.replica.States[o.body]; !ok {
			return observed{}, errors.New("room snapshot has no controlled body")
		}
		ack := o.replica.Ack
		if o.generation != 0 && ack.Generation != o.generation || ack.Sequence < o.input {
			return observed{}, errors.New("room input generation or sequence changed")
		}
		result := observed{Frame: o.replica.Tick}
		if ack.Sequence > o.input {
			o.generation, o.input = ack.Generation, ack.Sequence
			result.InputSequences = []uint64{ack.Sequence}
		}
		return result, nil
	case snapshotDataMessage:
		if packet.Flags != wire.FlagPush {
			return observed{}, wire.ErrInvalidPacket
		}
		if err := o.content(packet.Payload); err != nil {
			return observed{}, err
		}
		return observed{SnapshotComplete: true, SnapshotBytes: len(packet.Payload)}, nil
	default:
		return observed{}, fmt.Errorf("unexpected room message %d", packet.MsgID)
	}
}
func (o *roomObserver) content(data []byte) error {
	var content []byte
	var digest string
	var body uint64
	seen := byte(0)
	for len(data) != 0 {
		field, typ, n := protowire.ConsumeTag(data)
		if n < 0 || field < 1 || field > 3 || seen&(1<<field) != 0 {
			return errors.New("invalid RoomLevel field")
		}
		seen |= 1 << field
		data = data[n:]
		if field == 3 {
			if typ != protowire.VarintType {
				return errors.New("invalid RoomLevel body")
			}
			body, n = protowire.ConsumeVarint(data)
		} else {
			if typ != protowire.BytesType {
				return errors.New("invalid RoomLevel content")
			}
			var value []byte
			value, n = protowire.ConsumeBytes(data)
			if field == 1 {
				content = value
			} else {
				digest = string(value)
			}
		}
		if n < 0 {
			return errors.New("truncated RoomLevel")
		}
		data = data[n:]
	}
	if seen != 14 || body != o.body {
		return errors.New("RoomLevel missing fields or wrong controlled body")
	}
	sum := sha256.Sum256(content)
	if digest != hex.EncodeToString(sum[:]) {
		return errors.New("RoomLevel content digest mismatch")
	}
	l, err := gamephysics.DecodeLevel(content)
	if err != nil {
		return err
	}
	for _, player := range l.Players {
		if player == body {
			return nil
		}
	}
	return errors.New("RoomLevel controlled body is not a player")
}
