# 物理房间 service

物理房间服务让一个 owner 进程同时跑多个互相独立的 PhysX 房间。服务器以 50Hz 推进物理，玩家经 Gate 发输入、收 Chunk 帧。物理和 Chunk 同步复用 [PhysX 与 Chunk](../gameplay/chunk-physics.md)。

代码分两处：领域实现和生成的 RPC 传输在 `service/physicsroom`，装配在 `wiring/physicsroom`。想先在本机跑起来，看[本机三进程](#本机三进程)，入口是 `wiring/physicsroom/cmd/physicsroom-local`。原生物理和 Unity 的数值对照工具在 `scripts/physics/comparison-host`。

下文的 `domain` 指 `service/physicsroom`，`physicsroom` 指 `wiring/physicsroom`。

**可选 Jolt 玩法**：同一个 `Rooms` RPC、成员生命周期和 Game 回推也能承载 Jolt。下文是原 PhysX 模式的刚体、同步与提交流程；Jolt 不使用 RP4，其建房名单、输入和帧格式见 [Jolt 接入同一套 Rooms](jolt-rooms.md)。

## 调用链

```
已认证的 Game 入口
  → 固定 owner SID 的 Rooms RPC（Core NATS / MessagePack）
  → 房间的输入邮箱 → 独立 World，物理 50Hz
  → NestCommit → 业务房间 Entity Guard → AcceptTick（StateDAO.Accept；有流程时同一笔里处理事实与回执）
  → 已提交快照 → XYZ AOI → Chunk Plan
  → Game Relay（20Hz Poll / ack）→ PushBound → Gate → TCP 客户端
```

RPC 的请求、响应和 handler 都从 `Rooms` 接口生成。生成的协议文件不要手改。普通服务的生成装配会随机挑一个实例，物理房间不能这样，所以装配里显式固定 owner SID。

房间可以带一份关卡流程，包括区域触发、检查点、重生、终点和公开变量，见[关卡流程](#关卡流程区域检查点与重生)。不带流程的房间，行为和成本都不变。同一服务也能托管 owner 本机登记的非 PhysX 玩法，见[玩法房间与开局期限](#玩法房间与开局期限)。

房间状态只存在内存里，进程退出，房间就结束。这份内存状态就是实时物理的权威状态。PhysX 的 Foundation 和 PxPhysics 全进程共享，每个房间有自己的 Scene 和一个 native worker。房间数上限由 `MaxRooms` 控制。

## Rooms API

| 方法 | 作用与契约 |
| --- | --- |
| `Describe()` | 返回 owner 进程代际。调用方把它填进 `Spec.Instance`，同一个 Create 请求重试时保留原值。owner 重启后，带旧代际的请求会被拒绝，一次结果未知的重试不会变成新建房间。 |
| `Create(Spec)` | 可信调用方提供全局唯一的房间 ID、静态和动态刚体、寿命秒数。同 ID 的房间还活着时，配置完全一致就返回原 `Ref`，不一致就拒绝。创建失败不占房间槽。返回的 `Ref` 带一个随机 `Epoch`。可选的玩法房间（`Play` / `Seats`）和绝对开局期限见[玩法房间与开局期限](#玩法房间与开局期限)。 |
| `Join(Ref, Binding, bodyID)` | Game 从认证连接取得完整 `Binding`，指定这个玩家控制的动态刚体。一个房间里一个玩家只有一个成员，一个刚体只有一个控制者。相同绑定重试返回原令牌；换绑定必须先结束旧成员。`Ref` 代际不符直接拒绝。 |
| `Submit(Member, Input)` | 校验令牌和序号。加速度必须是有限值，模长不超过 20。同序号同载荷算重试，不刷新控制有效期。服务端只保留最新一条输入；默认 250ms 没有新输入就停止施加加速度，已有速度由物理继续推进。 |
| `Poll(Member, ack)` | 最多 20Hz 产生新帧，返回完整的 Chunk 包。`ack` 只确认此前发给这个成员的 pending 帧；RPC 响应丢了，再 Poll 会拿到同一帧。每个成员最多一个 pending 帧，大小不超过 `MaxFrameBytes`，慢接收者身后不会堆积历史快照。 |
| `Leave(Member)` | 精确核对成员令牌。旧连接迟到的 Leave 不会删掉新成员。 |
| `Destroy(Ref)` | 停止准入，取消模拟，等在途提交退出后释放原生资源。超时只返回“完成状态未知”，后台继续排空，不会提前 Close。 |

### 移动与跳跃输入

`Input` 有 `Sequence`、`Acceleration`、`Jump` 和 `GrabTarget`。`Acceleration` 只允许 X 和 Z 分量，Y 必须为 0。

跳跃的规则：

- 同序号的重放不会再触发一次跳跃，也不会延长旧输入的 TTL。
- 新的移动输入不会覆盖还没消费的跳跃。
- 过期的跳跃不会被后续输入复活。
- 服务器从刚体向下打一条排除自身的射线，确认脚下有支撑面，再看刚体相对支撑点的竖直速度。确认落地后，给刚体加 7m/s 的向上速度增量。

这套落地判定只服务于物理房间，不是通用的 CharacterController。

## 身份与信任

内部总线是可信的服务边界。`Binding.Validate` 只检查格式，不做远程认证。客户端不能自己填 `Binding` 或 `PlayerID` 来调这些 RPC。

成员 Token 不要放进公开的房间列表。房间 ID 和 `Epoch` 总是一起携带。

房间销毁后，它的 ID 在 `MaxLifetime` 内都会拒绝重建。这类保留记录达到 `MaxRooms×16` 条时，服务暂时拒绝新建房间。所以每次开房都要生成新的房间 ID，过了保留期也不要重试旧的建房请求。

## 接入步骤

1. 先编译 native 库，再用 `-tags physx` 构建服务。没有启用物理后端时，`domain.New` 会直接失败，不会发布一个建不了世界的服务。
2. 在业务 Nest 里创建房间 Entity 和 Getters，登记一个处理 `physicsroom.FrameCommit` 的 handler。handler 检查 Room Ref，调用 `physicsroom.AcceptTick(state, flow, ref, tick)`，把返回的 `domain.Settled` 原样作为结果返回。`AcceptTick` 内部调用 Entity 的 `gameplay/physics.StateDAO.Accept`，有流程时在同一笔里处理事实和回执；没有流程的房间 `flow` 传 nil。handler 登记为 `RollbackUndo`、`DurabilityMemory`。创建物理房间前，目标 Entity 必须已经加载。
3. 用 `commit := physicsroom.NestCommit(engine, handlerName, resolveRoomEntityID)` 得到提交函数。`domain.Commit` 的签名是 `func(ctx, Ref, Tick) (Settled, error)`。等待 `RequestSettled` 的是房间执行器，物理模拟不占 Nest 的 short、long、io worker。提交失败会停掉这个房间，不再推进无法回滚的原生状态。
4. `cfg := domain.DefaultConfig(commit)`，再按部署显式调整容量。用 `physicsroom.NewMod(cfg, nestModName)` 注册房间能力；依赖名保证停房先于 Nest 停止。
5. Game 侧用 `domain.NewOwnerClient(bus, ownerSID, timeout)` 或 `physicsroom.NewClientMod(ownerSID, timeout)` 拿到客户端。`NewClientMod` 依赖 NATS Mod。先调 `Describe`，把进程代际保留到 `Create`；之后这个房间的所有调用都固定发往同一个 SID。不要用通用生成的 `NewBusClient` / `NewDiscovered` 路由。有多个 owner 时，业务自己维护 Room Ref 到 owner SID 的映射。
6. 把已认证连接接到房间，见下文“接入玩家连接”。

没有自己的房间 Entity 时，第 2 到 4 步可以换成 `physicsroom.NewEntityHostMod()`。它按 `physicsroom.*` 配置建下文的 EntityHost 和房间 Service。配置范围只在 `domain.New` 里检查一次，Provide 时报错，错误带 `physicsroom config:` 前缀。停止时先排空房间，成功后才关闭 Host。`NewMod` 和 `NewEntityHostMod` 提供同一个能力名，一个进程只装其中一个。

`physicsroom.NewServer()` 实现了 `app.Service`，可以和现有的 NATS Mod 一起装进独立进程。进程入口和 SID 由业务的部署仓决定。

### `physicsroom.*` 配置

`NewEntityHostMod` 读下面这些键：

| 键 | 默认 | 说明 |
| --- | --- | --- |
| `physicsroom.entity_kind` | 必填，1..255 | 房间 Entity 的 kind，由部署方分配。未登记时按 `entity_category` 登记；已登记成别的分类则启动失败。 |
| `physicsroom.entity_category` | 必填，1..255 | 房间 Entity 的 category |
| `physicsroom.commit_workers` | 2（1..64） | 房间 Nest 引擎 short 池的 worker 数，只跑帧提交和快照读取 |
| `physicsroom.commit_queue` | 128（1..65536） | 房间 Nest 引擎 short 池的队列容量 |
| `physicsroom.max_rooms` | 64（1..1024） | 同时存活的房间上限 |
| `physicsroom.max_players` | 20（1..1024） | 每房成员上限 |
| `physicsroom.max_bodies` | 256（1..4096） | 每房刚体上限，含静态体 |
| `physicsroom.max_frame_bytes` | 65536（256..1MiB） | 每成员单帧字节上限 |
| `physicsroom.input_ttl` | 250ms（不超过 1s） | 输入多久没更新就停止施力 |
| `physicsroom.member_ttl` | 5s（不小于 `input_ttl`，不超过 1m） | 成员多久不 Poll / Submit 就被回收 |
| `physicsroom.max_lifetime` | 1h（1s..24h） | 房间寿命上限，也是销毁后房间 ID 拒绝重建的保留期 |
| `physicsroom.aoi_radius` | 12 | XYZ 球形 AOI 的进入半径（米） |
| `physicsroom.aoi_margin` | 2 | AOI 退出滞回（米），半径加滞回不超过 100 |

### 接入玩家连接

Game 完成 Join 后，每个 Member 只运行一个 Relay：

```go
physicsroom.Relay(ctx, rooms, gameIngress, binding, member, messageID, levelMessageID)
```

`levelMessageID` 为 0 时不推送流程状态。输入由认证处理器处理：取服务端保存的 Member 调 `Submit`，不信任客户端传来的成员令牌。

标准接线是 `physicsroom.NewPlayerIngress(PlayerIngressConfig{InputMessageID, FrameMessageID, Seat})`，它返回 `(*PlayerIngress, error)`。它本身是一个 Mod，依赖 `GameIngressMod` 和房间能力，Provide 时接上两者，停止时先于两者排空。把它的 `Dispatch`、`Ready`、`OnActive`、`OnClosed` 交给 `wiring/gate.NewGameIngressMod`。它的行为：

- 连接的首个输入调用业务的 `Seat(binding)` 选房间和刚体，然后 Join，并为这个成员启动唯一的 Relay。`Seat` 返回错误时这次输入失败，下一次输入重试。
- 之后的输入都 `Submit`。
- 连接关闭时取消 Relay，由 Relay 负责 Leave。
- Relay 因出站或 RPC 错误结束时，关闭这条连接。
- 输入载荷是 Protobuf `RoomInput`，定义在 `client/physics-viewer/room_input.proto`。解码会拒绝重复字段、未知字段和不是 0/1 的 `jump`。`grab_target`（字段 5）是抓取目标，0 表示松手。输入应答是 `RoomInputAck`，带成员代际。
- 其他消息号返回 `ErrRequestInvalid`。业务有自己的协议分发时，把输入消息号转给 `Dispatch`。

`PlayerIngressConfig` 的消息号由业务分配，不能为 0，也不能相同。可选的 `ContentMessageID` 和 `Content` 必须成对设置，消息号不能和输入、帧消息号相同。客户端用空载荷请求这个消息号时，服务端按已认证绑定返回 `RoomLevel`（关卡字节、SHA-256 和受控刚体），不会 Join。可选的 `LevelMessageID` 非 0 时，流程的公开状态用这个消息号推给客户端。

Relay 在可靠出站准入成功后，于下一次 Poll 时确认这一帧。PushBound 失败、RPC 失败或取消都会结束 Relay 并尝试 Leave。网络故障让 Leave 发不出去时，`MemberTTL` 到期会回收成员。重连会建立新的 Member 和新的基线，不能接着用旧 Cursor。出站的有界队列和慢连接关闭仍由 Gate 负责。

自己写接线时，应用要在 `OnClosed` 里取消对应的 Relay，并且先完成旧成员的 Leave，再用新 Binding Join。

## 玩法房间与开局期限

同一个房间服务还能托管 owner 本机登记的非 PhysX 玩法（例如 Jolt 战斗），叫玩法房间。原有 PhysX 房间、`RoomInput` 输入和 RP4 帧协议都不变；不设下面这些字段的调用方行为也不变。这些能力都要业务自己装配，`roost module add room` 和生成工程不会替你打开。房间轮次的完整接线见 [roomrun](../../wiring/roomrun/README.md)。

### 在 owner 上登记玩法

`domain.Config.OpenPlay func(key string) (PlayWorld, error)` 按玩法键打开一个新实例，未知键返回错误。每次建房得到独立实例，由房间负责关闭。只配 `OpenPlay`、不配 `Commit` 的 owner 只能开玩法房间，不需要 `physx` 构建标签；两个都配、并用 `physx` 构建的 owner 两种房间都能开。示例 owner 见 `scripts/testdata/jolt-room-owner`。

`domain.PlayWorld` 由玩法实现，owner 串行调用它的方法，玩法不能回调自己的房间：

| 方法 | 契约 |
| --- | --- |
| `Interval()` | 固定步长，必须大于 0 |
| `Join(seat)` / `Leave(seat)` | 入席、释放这次入席的输入状态。`Join` 出错时不能改状态，原请求可以重试 |
| `Submit(seat, sequence, in)` | 收一条输入意图 `PlayInput{X, Z, Attack, Roll}`。出错时不能改状态 |
| `Step(now)` | 按 `Interval` 推进一步。出错就停房，不发布这一步的部分状态 |
| `Frame(seat)` | 返回这个席位当前的完整基线（不透明 PB），不能为空 |
| `Close()` | 释放实例 |

还可以实现 `ValidSeat(uint64) bool`，建房时先核对席位范围。玩法房间不走 Nest 提交，状态只在 owner 内存里。

### 开玩法房间

`Spec.Play` 写玩法键（最长 128 字节），`Spec.Seats` 写 `PlayerID → 席位号`：

- 两项都由可信开房方给出，建房时冻结。客户端不能传玩法资源或构造器。
- 玩法房间不能带 `Bodies`、`Motions`、`Joints`、`Rigs`、`Players`、`Regions`、`Spawns`、`DefaultSpawn`、`Flow`；PhysX 房间不能带 `Seats`。
- 席位号非 0、不重复，人数不超过 `MaxPlayers`。
- `Join(Ref, Binding, bodyID)` 的 `bodyID` 就是席位号，必须和 `Seats[Binding.PlayerID]` 一致，否则返回 `ErrMember`。返回的 `Member.Play` 是玩法键，PhysX 房间为空。
- `Submit` 只看 `Input.Play` 和 `Sequence`（不超过 `MaxInt64`），方向 `(X, Z)` 长度不超过 1.00001；`Acceleration`、`Jump`、`GrabTarget` 必须为零。
- `Poll` 每次给完整基线，最多 20Hz；同样冻结到 ack，回包丢了重发同一帧。超过 `MaxFrameBytes` 返回 `ErrCapacity`。
- 步长比 `MemberTTL` 长时，owner 另按 `MemberTTL` 扫一遍，断线席位不用等下一步才释放。

### 开局期限

`Spec.CreateBeforeUnixMilli` 和 `Spec.UntilUnixMilli` 是一对可选的绝对期限（Unix 毫秒），两项都设或都不设：

- `CreateBeforeUnixMilli` 是建房截止。过了截止，同 spec 重试只能拿到已有的房间 `Ref`，房间不在就返回 `ErrCreateExpired`（错误码 640108），不会再建。截止不能晚于现在加 `MaxLifetime`。
- `UntilUnixMilli` 必须晚于建房截止。房间运行到它和 `LifetimeSeconds` 中更早的那个为止。
- 旧 owner 的线上解码会忽略这两个字段，悄悄失去截止保护。用之前先用 `domain.SupportsFencedCreate(Describe 返回的 instance)` 确认 owner 支持，不支持就别往它上面开房。

### 接入玩家连接

`PlayerIngressConfig` 的相关字段：

| 字段 | 作用 |
| --- | --- |
| `Seat` / `Route` | 二选一。`Seat` 用固定 owner；`Route` 是 `SeatRoute`，按已认证绑定从服务端开局记录取 owner 客户端、房间和席位，同一入口可以服务多个 owner。`Route` 一旦返回有效席位，这条连接就固定在那个 owner 上 |
| `RouteDependencies` | 只给 `Route` 用：提供开局记录的部署 Mod 名 |
| `Play` | 为 true 时主消息号 `InputMessageID` / `FrameMessageID` 只接玩法房间 |
| `PlayInputMessageID` / `PlayFrameMessageID` | 混合入口：`Play` 为 false 时成对设置，主消息号仍接 PhysX，这一对接玩法房间 |

玩法输入是 Protobuf：`uint64 sequence=1`（1..MaxInt64）、`float x=2`、`float z=3`、`bool attack=4`、`bool roll=5`。应答仍是 `RoomInputAck`（成员代际）。玩法帧用帧消息号原样推送 owner 编好的字节。Join 回来的成员类型必须和这条输入的消息号一致，对不上就归还成员并拒绝；已入席的连接错用另一类输入号时，这条输入被丢掉、不回应答，席位不受影响。所有消息号由业务分配，不能为 0，也不能重复。

业务 Game 已有自己的协议分发时，在 `ProtocolRegistry.Seal` 之前调 `players.RegisterInputs(registry)`，把输入、玩法输入和内容消息号登记进同一个注册表，经过同一套鉴权和写闸门。出错就终止启动，丢掉这份没发布的注册表。它和把 `Dispatch` 直接当成 GameIngress 的 dispatcher 是两种装法，只能选一种。

## 默认预算

`domain.DefaultConfig` 的默认值：

| 配置 | 默认 |
| --- | ---: |
| MaxRooms | 64 |
| 每房 MaxPlayers | 20 |
| 每房 MaxBodies（含静态体） | 256 |
| 每成员 MaxFrameBytes | 64KiB |
| InputTTL / MemberTTL | 250ms / 5s |
| MaxLifetime | 1h |
| AOI 进入 / 退出 | 12m / 14m |

这些默认值是准入限制，不是容量承诺。

建房时按最坏情况检查整帧预算：每个非静态对象 57 字节，加 56 字节头。这样对象分散到不同 Chunk 时也不会越界。

待确认载荷的预算基数是 `MaxRooms×MaxPlayers×MaxFrameBytes`。实际内存还包括编码计划和它的载荷副本、已确认和待确认的视图账本、世界、快照和临时分配，所以这个乘积不是进程内存的上界。

NATS bus 自己的 `WorkerNum` / `QueueCap` 和 Gate 的出站预算由部署方配置。

## 停止与指标

`Shutdown` 先封闭服务准入，取消所有房间，然后逐个等房间结束。如果业务 Commit 一直不返回，`Shutdown` 超时，这时依赖和 native 资源都要保留。Mod 提供 `StopWithContext`，App 按这个约定执行。

指标通过 `infra/observe/servicemetrics` 上报，不带 RoomID、PlayerID 标签：

- create、input、join 的接受数
- create 重放、create 容量拒绝
- 成员过期 `member_expired`
- 房间失败 `room_failed`
- 房间数 `rooms`

带流程的房间另外上报：

- 流程出错停房 `level_failed`，和 `room_failed` 分开计
- 动作 accepted / refused，refused 包括 `retry`
- `receipt_stale`
- `action_unsettled`
- 在途业务动作数 `actions_inflight`

## Nest 提交适配

`NestCommit` 用的是 `NestMgr.RequestSettled`，不是普通的 `Request`。`RequestSettled` 在准入前照常遵守取消和 worker 限制；一旦准入，就等真实的完成回复，不会被普通同步请求的超时提前结束。

这一点决定了 Destroy 的正确性：handler 卡住时，Destroy 超时不会宣称已经完成，要等 handler 放行后销毁才完成。如果换成普通 `Request`，调用一取消就会误判提交已经结束。

## 运行测试

先构建原生库，再启动一个私有 NATS。下面的命令不用故障注入：

```sh
GOWORK=off go generate ./service/physicsroom
GOWORK=off go test -race -tags physx -count=2 ./service/physicsroom ./wiring/physicsroom ./infra/network/servicerpc
ROOST_PHYSICS_TEST_NATS_URL=nats://127.0.0.1:14229 ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:14229 GOWORK=off go test -race -tags 'physx integration' -count=2 -run 'TestRealNATSRoomLifecycle|TestRealGatePhysicsRoomRelay|TestRealGateInputMovesRoomBodyAndStreamsChunks' ./service/physicsroom ./wiring/gate ./wiring/physicsroom
```

也可以用专用脚本，它会跑原生单测和真实 NATS / Gate / TCP 的集成用例：

```sh
scripts/physics/build-native.sh
ROOST_PHYSICS_TEST_NATS_URL=nats://127.0.0.1:14229 scripts/physics/verify-service.sh
```

脚本没有 NATS 配置时直接失败。它还要求 `CGO_ENABLED=1`，否则所有 native 用例都会被构建条件排除，看上去像是通过了。

`TestRealGateInputMovesRoomBodyAndStreamsChunks` 需要 `integration && physx && cgo` 三个条件。没有 PhysX SDK 时它不会编译，要先跑 `scripts/physics/build-native.sh`。

单元测试里有一个轻量的 Commit 模拟实现，只用来隔离服务契约和网络契约；Nest 链路另有用真实 Engine 的测试。

## 房间 Entity 宿主

`physicsroom.NewEntityHost(kind, category, maxRooms, nestOptions...)` 提供一个现成的瞬态 RoomEntity 宿主。部署方要先注册 kind 和 category，Host 会检查注册的分类是否一致。

Host 自带一个专用 Nest 引擎，只负责 Guard 里的帧提交和快照读取；原生 Step 仍在房间执行器里。每个 Ref 第一次提交时创建一个 Entity，之后的帧必须是同一个 Epoch、连续的 Tick。StateDAO 不落库，读写快照都拷贝 slice。

```go
import (
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
)

host, err := physicsroom.NewEntityHost(roomKind, roomCategory, maxRooms, nestOptions...)
// 检查 err；roomKind / roomCategory 要先在业务里注册。
cfg := domain.DefaultConfig(host.Commit)
cfg.MaxRooms = maxRooms
cfg.Closed = host.Forget
rooms, err := domain.New(cfg)
```

`Closed` 在模拟和在途提交结束、native world 释放之后调用，`Host.Forget` 移除对应的 Entity。不要从别的业务路径提前调 `Forget`。

关闭顺序是 `Service.Shutdown` 成功后再 `Host.Close`。`Shutdown` 超时时让 Host 继续活着。

开房、玩家权限和结算由业务决定，Host 不实现这些规则。

Unity 的 `Room.unity` 经下文本机三进程里的 Gate 连到这套 Host 和 Service，用来测试移动、跳跃和 Chunk 显示。业务登录和开房 UI 留给使用方。具体操作和协议见[客户端说明](../../client/physics-viewer/README.md)。

## 本机三进程

`wiring/physicsroom/cmd/physicsroom-local` 是一个二进制，按子命令起三个 App 服务，全部用标准 Mod 装配。配置在同目录的 `configs/` 下。

| 子命令 | Mod | 说明 |
| --- | --- | --- |
| `physicsroom`（sid 7801） | NATS Mod、`NewEntityHostMod` | 房间 owner；`NewServer` 在 bus 上登记生成的 Rooms handler |
| `game`（sid 22） | NATS Mod、etcd Mod（只发现）、`NewClientMod(7801)`、`gate.NewGameIngressMod`、`PlayerIngress` | 启动时固定一个关卡：缺省是 CrowdScene，slot N 控制刚体 50+N；加 `--level <json>` 时用校验过的 UGC 关卡，slot N 控制 `Players[N-1]`。首个输入时按需建房，寿命 1h，停服时销毁。`0x50485903` 内容握手返回关卡字节、SHA-256 和受控刚体 |
| `gate`（sid 11） | NATS Mod、etcd Mod（只发现）、`gate.NewGateMod` | TCP 监听 `127.0.0.1:19093`，经 etcd 找到 sid 22 的 game |

外部依赖是 NATS（4222）和 etcd（2379）。etcd 有两个用处：App 单实例锁（`wiring/gate` 要求启用），以及 Gate 发现 Game。

### 启动

```sh
scripts/physics/build-native.sh   # 一次
GOWORK=off go build -tags physx -o artifacts/physicsroom-local ./wiring/physicsroom/cmd/physicsroom-local
artifacts/physicsroom-local physicsroom --config wiring/physicsroom/cmd/physicsroom-local/configs/config.physicsroom.yaml
artifacts/physicsroom-local game        --config wiring/physicsroom/cmd/physicsroom-local/configs/config.game.yaml
# UGC 关卡：先导出可编辑示例，再让 game 用它开房（改关卡要重启 game 开新房）
artifacts/physicsroom-local export-level artifacts/obstacles.json
artifacts/physicsroom-local game --level artifacts/obstacles.json --config wiring/physicsroom/cmd/physicsroom-local/configs/config.game.yaml
artifacts/physicsroom-local gate        --config wiring/physicsroom/cmd/physicsroom-local/configs/config.gate.yaml
```

三个进程的启动顺序没有要求：房间在首个输入时创建，Gate 在登录时才解析 Game。停止时先停 Gate 和 Game，再停 physicsroom。同一套配置不能起第二份，单实例锁会让后起的进程等待后失败。

GoLand 用户可以用 `.run/` 下的 Physics Service、Physics Game、Physics Gate 三个配置，Physics Stack 一次起三个。

三个配置都是 `log.level: debug`。连接、加入、离开每次都记录；输入每 20 个序号记一次，每次跳跃都记；Chunk 每 20 帧记一次。

### 链路

Unity → Gate（RS v2 握手、`physics-slot-N`）→ NATS → GameIngress → PlayerIngress → 固定 owner 的 Rooms RPC（MessagePack）→ 房间 PhysX 50Hz → RoomEntity 的 Nest Guard / StateDAO → AOI / Chunk → Relay → PushBound → Gate → Unity。

### 本机专用的部分

只有三处是本机专用的，都在 `main.go` 里：

- `physics-slot-N`（N=1..20）票据鉴权
- `Seat`：首个输入时按需建房、选座
- `Content`：关卡内容

生产部署时，账号鉴权、开房、选座和内容发布由业务提供，其余接线照搬。Gate 不读关卡；票据的槽号超出所选关卡的槽数时，由 game 的 `Seat` / `Content` 拒绝。

SID、消息号和 Gate 地址都是 `main.go` 里的常量，game 启动时会核对自己的 sid。本机用的消息号：

| 消息号 | 用途 |
| --- | --- |
| `0x50485901` | 帧 |
| `0x50485902` | 输入 |
| `0x50485903` | 内容握手 |
| `0x50485904` | 流程公开状态 `RoomLevelView`，关卡没有流程时不推送 |

## Unity UGC 多人闯关

这一节讲怎么在物理房间上做 Unity 多人闯关：移动机关、摆锤、抓取、玩家自建关卡和本地预测。

物理房间只产生权威的运动事实。认证、开房权限、关卡发布审核、淘汰和永久奖励仍由业务入口负责。客户端说自己通关了，不能拿来当发奖依据。

检查点、掉落重生和到达终点可以写进关卡自带的流程，由房间在服务器上判定和执行，见[关卡流程](#关卡流程区域检查点与重生)。发奖这类业务动作由流程发出请求，交给业务登记的执行者完成。

### 玩法与接口

| 玩法 | 框架接口及接法 | 权威边界 |
| --- | --- | --- |
| 转杆、升降台、往复平台 | `physx.Body.Motion=Kinematic`，`Spec.Motions` 填 `physics.MotionTrack`；服务器每 20ms tick 求一次姿态，用 `setKinematicTarget` 交给碰撞求解器处理接触 | 客户端不能指定目标位置；被网络 AOI 隐藏的对象仍留在物理世界里 |
| 摆锤、转轴马达 | 动态 Box 加 `Spec.Joints` 中的 `physx.Hinge`；锚点局部 X 轴是旋转轴，B=0 表示世界锚点，`MotorSpeed` 单位 rad/s，`MotorForce` 是驱动力上限 | 关节来自可信的建房配置，玩家不能远程创建 |
| 按住抓取、松手 | `Input.GrabTarget`，填 0 表示松手；每个控制者最多一条 Distance 弹簧。中心距离 ≤2.5m 才能抓，绳长 1.2m，刚度 100，阻尼 10，断裂力 300 | 服务器按上一已提交帧检查，排除自身、静态和运动学目标；输入过期、距离越界、Leave、成员过期时释放 |
| 玩家自建关卡 | `physics.Level` → `DecodeLevel` / `Validate` → `Level.Program(业务能力表)` → `Content` → SHA-256 → `Spec{Bodies,Motions,Joints,Rigs,Players,Regions,Spawns,DefaultSpawn,Flow}` | 关卡只允许已知字段和基础几何，不执行用户代码；流程是声明式规则，只能用登记过的事件和动作；房间创建后配置固定 |
| Unity 本地预测与纠偏 | `InputPrediction.Record` 保存输入；`Reconcile` 用已提交快照中实际采样到的序号重置基线，再重放未确认的输入；Unity 适配器做胶囊扫掠和地面检测 | RPC 接收响应只返回成员的 `InputGeneration`；只有快照里同一代际的 `InputSequence` 才确认模拟；服务器不接收预测后的坐标 |

### 刚体运动类型与机关上限

`MotionDefault` 沿用旧场景的语义：Box 是静态，其余形状是动态。新关卡可以显式指定 Static、Dynamic 或 Kinematic。

快照和帧预算都把动态对象和运动学对象算在内。控制成员只能绑定动态对象。

通用 World 提供 `AddJoint` / `RemoveJoint`，和 Step 共用同一把锁。Room 只在物理执行器上调用它们。

一个房间最多配置 128 条运动轨迹和 256 个关节（`MaxLevelJoints`）。抓取关节的 ID 占用高位保留区，所以房间刚体和配置关节的 ID 必须小于 2^63。

### 关卡文件

关卡格式是 Level schema 3，只接受 `Version` 为 3 的文件。`Rigs` 保存固定的多刚体分组与骨骼映射；旧关卡应按当前定义重新验证、发布，不做自动格式兼容。

区域、出生点和流程都是可选的，见[关卡流程](#关卡流程区域检查点与重生)。控制槽到 Body 的映射由认证后的 Game 按 `Players` 决定。Unity 端对对象数量没有固定要求。

发布验证会拒绝超出下表的关卡：

| 项目 | 限制 |
| --- | --- |
| Name | 非空，最长 128 字节 |
| Revision | 非零 |
| 刚体数 | 最多 256 |
| 控制槽 | 最多 20 |
| 精确发布字节 | 最多 256KiB |
| 坐标绝对值 | ≤1000m |
| 形状尺寸 | ≤100m |
| 有效半径或 Box 半厚度 | ≥0.05m |
| 非静态刚体质量 | 0.01～10000 |
| 几何类型 | 只有 Box、Capsule、Sphere |

这些上限只用来挡住异常配置。关卡能不能玩、性能够不够，要靠试玩和性能测试。

### 跳跃期限

`jumpAt` 单独记录跳跃输入到达的时间，超过 `InputTTL`（默认 250ms）就算过期。Submit 时和消费跳跃时都会检查它，过期的跳跃不会执行。所以 Commit 慢的时候，后续不断到来的移动输入不会把一个已经过期的跳跃拖到后面才起跳。

相同序号的重试不会重新触发跳跃，也不会刷新期限。

### 输入确认

- 成员每次重新 Join 都会分到新的 `InputGeneration`。旧连接的快照可能还会在视图里停留一会儿，客户端不会拿旧代际的序号去确认新输入。
- 每帧在采样输入后记下 Sequence，等 PhysX Step 和 Nest 提交都成功后才发布。
- `InputActive=false` 表示这一帧没有继续施加该成员的输入。
- 输入邮箱只保留最新状态，不保证每条收到的输入都被模拟一次。

### 帧协议与升级

Room 帧由 RP4 私有帧头、可为空的关节关系增量段和 RC2 姿态字段增量组成。完整的量化对象仍是 34 字节，输入确认只发给当前接收的成员。客户端只认 RP4，关系与姿态必须整帧验证、原子应用。

`scripts/physics/comparison-host` 里的原生与 Unity 数值对照仍用 RC1 和 70 字节的无损对象，不要拿它测 Room 带宽。

当前 Native ABI 是 4，Go 侧只认 ABI 4。`rp_joint_read` 在 Step 完成后读取约束真实断裂状态，`rp_add_pose` 增加胶囊自由旋转参数；保留已有 `rp_set_pose` 能力。

Native ABI、Level schema 和 RP 帧版本任何一个变了，都要按下面的顺序升级：

1. 停掉旧服务。
2. 用 `scripts/physics/build-native.sh` 重建原生库。
3. 重建 Go 程序。
4. 重新发布关卡。
5. 新 Unity 工程用 `scripts/physics/create-viewer.sh` 创建；已有工程同步 `client/physics-viewer/*.cs` 全部源码。该创建脚本会拒绝覆盖已有工程。

新旧版本不能混跑。旧客户端连上新服务，会在第一帧报帧格式错误。原生库的 ABI 和 Go 程序对不上时，创建物理世界会报 `physx: native ABI mismatch; rebuild native library`。房间没有持久数据，升级不需要迁移。

### 多刚体角色

一个角色由多个动态刚体和它们之间的关节组成（Rig），比如躯干、四肢分别是刚体，客户端把每个刚体映射到模型的一根骨骼上。`Level.Rigs` 和 `Spec.Rigs` 用同一个 `physics.Rig` 定义：

```go
Rigs: []physics.Rig{{Root: 1, Bones: []physics.BoneBinding{
    {BodyID: 1, Bone: "hips"},
    {BodyID: 7, Bone: "hips/spine/head",
        PositionOffset: physx.Vec3{0, .1, 0}},
}}},
Players: []uint64{1}, // Rig 只能用 Root 作为控制槽
```

刚体、固定关节和骨骼路径随关卡内容和 SHA-256 握手发布，房间里不能热改映射。填好声明后，Service 自动建立共享的分组索引，把 AOI、复制策略、单角色控制权和传送都接上。

声明规则：

- 每组最多 32 个动态刚体，一个刚体只能属于一组。Root 必须有骨骼映射。
- 骨骼路径是模型根下的相对路径，最多 128 个 UTF-8 字节。
- 位置和旋转偏移把刚体的世界姿态换算成骨骼的世界姿态。位置偏移每个分量的绝对值不超过 100。全零的四元数偏移表示单位旋转，其他旋转偏移的模长平方和 1 相差不能超过 1e-4。服务器和查看器用同一个算法检查（按 double 累加），服务器能发布的值查看器一定接受。
- 所有刚体仍计入房间的 `MaxBodies`，分组不能绕过容量限制。
- 胶囊默认保持直立。肢体用的胶囊要显式设 `Body.CapsuleFreeRotation=true` 才能旋转，只能用在动态 Capsule 上。

#### 可见性和采样

任意一个成员进入 AOI，整个角色都加进来；所有成员都离开滞回范围后才移除。这样肢体总是完整的，代价是角色跨度越大，AOI 扩展成本越大，而且不会自动减少刚体数。

组内按最重要的成员选 LOD，自己的角色和抓取关联的角色保持近档。跨 Chunk、新成员、升档和传送都会整组刷新，字段增量仍然省略没有变化的成员。Unity 用组内最新的采样 Tick 更新各成员的插值时钟，不会把被省略的成员当成过期的肢体。

#### 关节和确认

PhysX 每次 Step 之后采样关节的连接和断裂状态，放进 `Frame.Joints`，经 Nest 的 `StateDAO` 和姿态一起提交。提交失败就停止房间，不发布半帧。

建立、断裂和移除只在状态变化时复制。已经断开的抓取不会因为玩家一直按着输入而每拍重建，要有新的抓取意图才会再建。

每个成员的姿态、关节和输入确认共用同一个 pending 帧。丢了 ACK 就重发相同的字节，收到 ACK 之后才推进姿态和关节两个基线。重新进入视野或重连时，发送需要的全量关系。

关系表示的是当前状态。两次采样之间发生又消失的事件不保证都送到，需要逐次结算的业务不能依赖表现层的回调。

#### 整组传送

重生或传送时，按 Root 计算位姿变换，统一移动所有成员、清零速度并标记不连续，组内的连接保留。抓取连接在同一个 BeforeStep 里释放。

如果角色和世界或组外有配置约束，传送会被明确拒绝，即使那个配置关节已经断了也一样，以免传送后角色又被拉回去。原生操作失败时停止房间，不会发布半组。

关节断裂不会自动拆开 Rig 的可见性分组。

#### Unity 端

在 `CrowdViewer.LevelReady` 之后创建 prefab，调用 `BindRig(root, modelRoot)` 用 `RigBinding` 接上实际模型。路径只解析一次，插值后按父先子后的顺序写世界姿态。Animator 不能同时写这些骨骼。

`JointChanged` 在主线程报告 Created、Updated、Broken、Removed，可以用来做表现和音效。

多刚体角色用服务器权威插值，不启用原来的单胶囊本地预测。绑定 API 和例子见 [viewer](../../client/physics-viewer/README.md)。带宽数据见[多刚体角色的复制带宽](../performance/physics-rig.md)。

### 本地预测

预测是一个有界的近似模型。重放和外推最长 250ms，历史最多保留 32 条输入。历史溢出或快照停顿时，客户端回到权威位置。

预测不复制服务器的整个 PhysX Scene，也不回滚其他玩家和抓取关节。不同 PhysX 版本之间不保证数值一致。移动平台上的摩擦、角色贴边和复杂接触都可能引起纠偏。

### 跑测试

原生库和真实链路（真实 TCP、NATS、Gate 和 EntityHost/Nest 提交）：

```sh
ROOST_PHYSICS_TEST_NATS_URL=<私有地址> scripts/physics/verify-service.sh
```

C# 预测核心：

```sh
dotnet run --project client/physics-viewer/tests/Prediction.Tests.csproj
```

在 Unity 里怎么操作、怎么导出关卡，见 [viewer 使用说明](../../client/physics-viewer/README.md)中的“UGC 关卡与本地预测”一节。

## Room 同步压缩

服务器按完整精度模拟。发到网络之前先量化，再比较量化后的字段，只发变化的部分。AOI 仍按真实位置判断。

| 用途 | API |
| --- | --- |
| RC2 字段增量 | `Cursor.PlanFields` / `Replica.ApplyFields` |
| RC1（旧格式） | `Cursor.Plan` / `Replica.Apply` |
| Room 发送端 | `NewQuantizedSpatialFrame` |
| Room 接收端 | `RoomReplica` |

Room 帧带私有头，不要直接交给通用的 RC1 解码器。

### 帧头

私有头 24 字节：

| 偏移 | 字节 | 内容 |
| ---: | ---: | --- |
| 0 | 2 | `RP` |
| 2 | 1 | 版本，当前为 4 |
| 3 | 1 | InputActive |
| 4 | 8 | Sequence，little-endian |
| 12 | 8 | Generation，little-endian |
| 20 | 4 | 关节关系段长度，uint32 little-endian；无变化为 0 |

确认来自成功提交的物理帧，只包含接收成员自己的序号。同一个 pending 帧重发时，确认也一起冻结。Generation 每帧只带一次，不放进每个广播对象。

私有头后先放关系段，再放 RC2。原有的 36 字节 Chunk 头以及对象 ID 和长度保持不变。关系段非空时先写 removed / upsert 数量（各 uint16），再写删除 ID（各 uint64）与更新记录（各 50 字节）：ID / A / B 各 uint64、Kind / Flags 各 1 字节、两端锚点共六个 int32 厘米。Flags bit0 是 Broken，其余位拒绝；B=0 表示世界锚点。每类变化以及最终关系表至多 1024 项，重复 ID、非法长度和非法端点拒绝。

RC2 的 full 标志同时重建关系基线，full 不带删除。未变化关系不重复发；仅有空关系段长度的额外成本为 4 字节/帧。关系表只要求至少一端可见，不沿关系递归扩张 AOI；对端暂不可见时客户端保留关系事实，待两端姿态齐全才显示。

### 对象字段

| 字段（完整对象偏移） | 字节 | 网络精度与表示 |
| --- | ---: | --- |
| 位置（0） | 8 | Chunk 内 X、Z 为 int16 厘米，Y 为 int32 厘米 |
| 旋转（8） | 7 | 最大分量的索引 1 字节，其余三个分量 int16；q 和 -q 统一符号 |
| 线速度（15） | 12 | 三个 int32，0.01m/s，避免高速下落时 int16 饱和 |
| 角速度（27） | 6 | 三个 int16，0.01rad/s |
| 状态（33） | 1 | 见下表 |

状态字节：

| 位 | 常量 | 含义 |
| --- | --- | --- |
| bit0 | | 休眠 |
| bit1 | `ViewDisplayOnly` | 展示档，速度被省略 |
| bit2 | `ViewTrajectory` | 轨迹档，必须同时设置 bit1 |
| bit3 | `ViewTeleported` | 自接收方上次收到以来被传送过，客户端直接放到新位置，不插值 |

### 增量规则

每个变化的对象先发 1 字节字段掩码，后面只跟变化的字段。

以下情况发送完整字段：首次可见、跨 Chunk、离开后重新进入、重新连接。

接收端拒绝这些帧：没有可信基线的部分补丁、非法位、截断、多余字节。整帧校验通过后才替换状态。

量化越界时拒绝发布，不会静默夹紧。角速度的编码范围约 ±327.67rad/s，原生侧的角速度上限是 50。

建房时按最坏情况检查帧预算：`56 + 非静态对象数 × 57` 字节。这个数已经包含每个对象各占一个 Chunk 的情况。超过 `MaxFrameBytes`（默认 64KiB）时建房返回 `ErrCapacity`。

### 带宽对照

`TestRoomBandwidthSamePhysicsFrames` 用同一份 PhysX 模拟结果比较各种编码：71 个动态对象，50Hz 求解，20Hz 采样，20 个观察者，20 秒模拟时间，共 400 帧，平均每个观察者看到 9.68 个对象。每种编码用的帧和 AOI 完全相同。

| 编码阶段 | 总载荷字节 |
| --- | ---: |
| 原 70 字节对象 RC1 | 6,315,788 |
| 输入确认私有化，公共对象 53 字节 | 5,229,076 |
| 完整量化对象 34 字节 | 3,566,536 |
| RP4 + RC2 字段增量（原对照样本采集于无关系段的早期版本；现行 RP4 每帧多 4 字节空关系段头） | 3,048,113 |

这个样本减少了 51.74%，每个客户端平均从约 15.79 kB/s 降到 7.62 kB/s（十进制）。逐帧解码测得的最大单轴位置误差约 0.005m。

统计包含 Chunk 头和私有头，不含外层 RS、TCP/IP 和 NATS。场景、可见人数、运动方式和频率变了，结果也会变。

自己跑：

```sh
go test -tags physx -run TestRoomBandwidthSamePhysicsFrames -count=1 -v ./gameplay/physics
```

### 升级客户端

先停旧服务再起新服务。更新 Room 服务和 Unity 的 `PackedBodyCodec.cs`、`ChunkReplica.cs`、`CrowdViewer.cs`，推荐同步全部 viewer 源码。客户端重新连接后会重新建立全量基线。

## 按接收者分频、字段裁剪与轨迹显示

`DefaultConfig` 默认启用 `Replication: gameplay/physics.DefaultReplicationPolicy()`。自定义配置时零值表示禁用。想和不分频的情况对照，可以显式设 `cfg.Replication.Enabled = false`，这时所有可见对象都按全频发送字段增量。

### 默认策略

| 对象档位 | 更新间隔 | 内容 |
| --- | --- | --- |
| 自己、抓取关联对象、近处对象 | 每个新帧，最高 20Hz | 完整可用的物理字段 |
| 中距对象 | 至少 5 个物理 tick，约 10Hz | 位置、旋转和状态；速度清零并显式标记省略 |
| 远距对象 | 至少 10 个 tick，约 5Hz | 同上 |
| 远处带固定 MotionTrack 的运动学障碍 | 至少 50 个 tick，约 1Hz 校准 | 权威姿态加轨迹档标记；客户端用固定关卡里的轨迹 |

实际频率还受 Poll ACK 和每秒最多 20 个新帧的限制。

### 分档规则

- 近、中分界默认是 5m 和 9m。
- 距离用两个对象包围球的表面间距，再预留相对线速度 × 0.2s 的接近距离。
- 降档时多留 1m 滞回。升档立即发生，并立即补发当前字段。
- 长转杆这类对象按包围球保护，不会因为中心离得远就降频。
- 抓取关系的两端都受保护。
- 新可见、跨 Chunk、升档时立即刷新。退出视野时立即删除。
- 规划基于已 ACK 的视图基线。pending 帧和它的分频计划一起冻结。重连从全量开始。

这套策略不改变服务器物理、Nest 提交，也不改变原有按中心距离计算的 AOI。超大障碍要不要扩大 AOI，由场景接入时自己决定。

### 展示档

`RoomReplica.Profiles` 和 Unity 的 `BodyState.DisplayOnly` 会标明速度被省略。**展示档里的零速度不是物理事实，不要拿它做判断。** 升档时标记清除，并恢复最新速度。

### 轨迹档

轨迹参数在 Level.Motions 里，随关卡一起经过摘要校验：

- 正弦平移：`Translation` / `PeriodSeconds`。
- 世界旋转：`Axis` / `AngularSpeed`。
- 时间原点是房间 tick 0，步长是 float32 的 0.02 秒。

Unity 的 `ReplicationPlayback.cs` 用最近一次服务器姿态和该对象的采样 tick 校准，再按已接收帧的显示时间求姿态。它不积分，所以不会累积误差。它也不跟着墙钟无限外推，收包停顿时就停止推进。

动态马达锤、抓取物和不带 MotionTrack 的刚体不走轨迹模式。客户端收到轨迹档却没有对应的固定关卡元数据时，会拒绝继续显示。

### Unity 插值

Unity 为每个对象保留它自己的采样 tick。普通对象按自身的采样间隔插值，间隔上限 200ms。别的对象来了新帧，不会重置这个对象的插值。

近身预测用的支撑速度只取完整档的对象。

### 分频后的带宽

同一个 20 人 Crowd 样本里，上一节的字段增量是 3,048,113 字节。加上分频和裁剪（含档位标记）后是 2,252,525 字节，又降了 26.10%，每个客户端平均从 7.62 kB/s 降到 5.63 kB/s。这个 Crowd 样本里没有规则运动轨迹。

单独的原生轨迹场景（10 秒，20Hz，一名观察者，一个远处的运动学平台）从 21,136 字节降到 11,668 字节，平台校准样本的最大年龄是 48 tick。

两组都是同帧编码对照。约 5mm 的单轴量化误差没有算上降频后持有旧状态和插值延迟带来的偏差。

### 跑测试和看指标

```sh
go test -race -tags physx ./gameplay/physics ./service/physicsroom
```

真实链路仍用 `scripts/physics/verify-service.sh`。

指标见[可观测性清单](../operations/observability.md)的“物理房间同步”一节。真实 Room Poll 路径会分别统计新帧字节和重试字节、Full 和 Delta、字段次数、档位变化和暂缓、ACK 等待。Poll 返回的字节数不等于 socket 写成功的字节数。

## Relay 轮询节奏

Relay 在 Game 侧为每个成员循环调用 `Poll`。下一次轮询从上一次 Poll 响应完成时起算，间隔 50ms。等待计时可以和随后的出站推送重叠，但同一个 Relay 不会并发发出两次 Poll。

服务端要求相邻两次取到新帧至少隔 50ms。如果 Relay 按固定 50ms 节拍轮询，RPC 准入延迟在 15ms 和 0ms 之间交替时，两次请求到达服务端只隔约 35ms，第二次就会拿到空响应。从响应完成起算可以避开这种抖动。pending 重发和 ACK 规则不受影响。

这个节奏只消除抖动带来的空轮询，ACK 并没有流水化。长 RPC、慢出站或高 RTT 仍然会拉低实际交付频率。Relay 的 ACK 只表示 Game 已经接受了可靠出站，不表示 Unity 已经收到。

真实 Gate / NATS / TCP 链路的回归测试是 `wiring/gate` 的 `TestRealGatePhysicsRoomRelay`，构建标签为 `integration && physx && cgo`。它覆盖延迟注入、连续解码，以及取消后旧成员被拒绝。

## 共享复制索引

一个房间只建一次 `ReplicationScene`，里面存形状的包围半径和轨迹 ID。每个已提交帧建一次 `ReplicationFrame` 状态索引，和 AOI 帧在同一把锁内发布。所有接收成员共用这份只读索引，私有输入确认也直接按 body ID 查它。

`ReplicationFrame` 的状态索引是按 ID 严格递增的切片，查询用二分。两种建法：

| 方法 | 行为 |
| --- | --- |
| `ReplicationScene.Frame(states)` | 复制输入后建索引 |
| `ReplicationScene.AdoptFrame(states)` | 输入已按 ID 严格递增时直接只读引用；否则先复制再排序，同 ID 取最后一个。从不修改调用方切片 |

房间提交路径用 `AdoptFrame`，直接引用本 Tick `World.Step` 新建的状态切片。原生侧按 ID 有序读出，所以通常不需要复制。ACK 之后才提交的成员视图账本仍然各自独立。

自己做规划时有两种入口：

- 单个接收者：便捷函数 `PlanView(...)`，每次调用自己建索引。
- 多个接收者共享：`NewReplicationScene(bodies, tracks).Frame(states).Plan(...)`，索引只建一次。

**`Frame.States` 只读。** `service/physicsroom.Commit` 的实现任何时候都不能修改 `Tick.Frame.States`，因为房间把这块切片直接用作本帧共享的只读视图索引。需要保留状态的实现自己复制。`EntityHost` 经 `StateDAO.Accept` 本来就会复制。

## 多房间负载与内存

这一节给出多房间负载、Go 分配和长稳内存的测法与参考数字。

### 多房间负载测量

`TestMultiRoomReplicationLoad`（`wiring/physicsroom`，构建标签 `physx && cgo`）实际运行 Room + PhysX + EntityHost / Nest，不经过 Gate / NATS / TCP、Unity 或 WAN。测试配置如下：

- 每个房间 20 个独立逻辑客户端。每个客户端提交输入后 Poll，再从响应完成起等 50ms。
- 1 秒预热，5 秒采集，每档跑一次。
- 普通场景有 71 个非静态刚体。机关场景另加 8 个运动学转杆和 4 个动态铰链马达，共 83 个。
- 20 个玩家持续提交移动输入。50 个 NPC 胶囊只参与物理碰撞，不调用 CrowdCommands 自主巡逻。
- 每个世界一个原生 worker，Nest short pool 4 个 worker。

先构建原生库并加载仓库的 Go 环境，然后运行：

```sh
go test -run '^$' -bench BenchmarkRecipientViewIndex -benchmem -count=3 ./gameplay/physics
ROOST_PHYSICS_LOAD=1 go test -tags physx -run '^TestMultiRoomReplicationLoad$' -count=1 -timeout=2m -v ./wiring/physicsroom
ROOST_PHYSICS_LOAD=1 go test -race -tags physx -run 'TestMultiRoomReplicationLoad/mechanisms/8$' -count=1 -timeout=1m ./wiring/physicsroom
```

负载测试默认跳过，看到 SKIP 不算通过。race 档用来查并发正确性，性能数字取不带 race 的六档输出。测试输出的 JSON 含原始统计、实际频率、空 Poll 次数、分配和 GC，可以同口径复测。输出里的 `MallocsPerSecond`、`AllocKBPerFrame`、`AllocsPerFrame` 是进程级分配按交付帧摊分的结果，含每 Tick 和驱动本身的分配，只适合同口径前后对照。

下面的数字来自 Linux amd64、Go 1.27.2、GOMAXPROCS=4，CPU 为 Xeon Platinum 8573C。GOMAXPROCS=4 不代表独占四个物理核。

`BenchmarkRecipientViewIndex` 在同一份 71 对象完整快照上，比较每个接收者重建索引和共享索引，测三次：

| 规划方式 | ns/op 范围 | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| 每接收者重建索引 | 20,018～20,468 | 37,688 | 94 |
| 共享索引 | 11,518～11,716 | 19,064 | 85 |

共享索引让单次规划的分配量下降 49.4%，耗时中位数下降约 43.4%。建房和每帧建索引的成本在规划循环之外，所以整个服务器的 CPU 和内存不会按同样比例下降。完整链路里还有快照、视图、编码和载荷副本的分配。

`TestMultiRoomReplicationLoad` 的六档结果：

| 场景 | 房间/逻辑客户端 | 平均物理 Hz/房间 | 交付 Hz/客户端 | 物理阶段 P99 ms | Poll P99 ms | Go 分配 MB/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 普通 | 1 / 20 | 49.99 | 19.80 | 0.703 | 0.351 | 8.69 |
| 普通 | 4 / 80 | 49.99 | 19.80 | 1.024 | 0.414 | 34.88 |
| 普通 | 8 / 160 | 49.32 | 19.48 | 1.690 | 0.562 | 68.29 |
| 机关 | 1 / 20 | 49.99 | 19.80 | 0.715 | 0.260 | 10.10 |
| 机关 | 4 / 80 | 50.05 | 19.80 | 1.379 | 0.622 | 40.76 |
| 机关 | 8 / 160 | 50.00 | 19.80 | 1.200 | 0.513 | 80.81 |

六档的采样窗口里都没有空 Poll，所有房间持续提交连续 tick。物理阶段耗时取自 `Frame.StepTime`，包含前置机制、输入、原生 Step 和读回，不含 Nest 提交和网络。

机关 8 房间档的其他数据：Nest Commit P99 为 0.367ms，提交间隔 P99 为 21.312ms，载荷约 5.96kB/s/逻辑客户端。五秒内有 141 次 Go GC，累计暂停约 28.3ms。普通 8 房间档的实际均频略低于 50Hz。这份短测不能当作“稳定满 50Hz”的承诺。

Go 分配和 GC 统计的是整个测试进程，含驱动，不含 PhysX 原生堆，也不是 RSS。这些数据不足以给出生产容量上限，也不能解释所有尾延迟。表里的分配数字是下一节削减之前的。

### Go 分配

这一节和下一节的数字来自另一台机器，只在节内互相比较：Apple M5（10 核）、macOS 26、Go 1.27.3、GOMAXPROCS=10。该历史基线采集时按 [PhysX 与 Chunk](../gameplay/chunk-physics.md) 的“原生构建”一节，用同一份 PhysX 4.1.2 源码在私有构建目录编出 arm64 动态库（采集时原生库为早期版本，当前版本要求 ABI 4）。负载与上一节同口径，只跑 8 房间两档。每组对比都是两个预编译测试二进制同机交替 3 轮，取中位数。

两组削减之后，机关 8 房间约 23.5MB/s，普通 8 房间约 19.9MB/s。削减前的同机基线分别是 81.57MB/s 和 70.04MB/s。机关档的基线和上一节 Linux 的 80.81MB/s 接近，说明这部分分配主要来自 Go 侧逻辑，与平台关系不大。

第一组削减前后：

| 场景 8 房间 / 160 客户端 | Go 分配 MB/s | 分配次数 k/s | KB / 交付帧 | 分配次数 / 交付帧 | 5 秒 GC 次数 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 机关 削减前 | 81.57 [81.56–81.73] | 520.0 | 25.75 | 164.2 | 164–167 |
| 机关 削减后 | 31.15 [31.15–31.16] | 191.5 | 9.83 | 60.5 | 52–55 |
| 普通 削减前 | 70.04 [69.75–70.04] | 450.7 | 22.11 | 142.3 | 177–193 |
| 普通 削减后 | 27.38 [27.35–27.39] | 173.4 | 8.64 | 54.7 | 60–62 |

方括号里是 3 次样本的范围。分配字节下降约 61～62%，分配次数下降约 62～63%。物理均频 50.00Hz、交付 19.80Hz/客户端前后相同，复制载荷逐字节不变。

逐项改动和效果如下。每项都和前一状态交替 3 轮，数字是 8 房间 MB/s 中位数：

| 改动 | 机关 | 普通 |
| --- | ---: | ---: |
| 抓取校验改查已提交帧的共享索引 `r.viewFrame`，可控集合在建房时固定；删除只供它用的 `r.states` 每帧副本 | 81.30→71.10 | 69.85→59.64 |
| `Plan` / `Visible` 的对象表与可见集合按已知规模预留 | 71.14→63.54 | 59.96→53.31 |
| `Cursor.plan` 精确计算帧长、一次分配；用 `AppendUint*` 代替 `binary.Write`；用按 (Chunk, ID) 排序的单个切片代替分组 map；RC2 字段直接写进帧；基线没变时沿用旧副本 | 63.43→59.85（487k→267k allocs/s） | 53.45→50.74 |
| `Commit` 换下的基线 map 清空后留作下一次 plan 的 spare | 59.79→53.16 | 50.84→45.58 |
| 成员视野和视图账本双缓冲：ACK 换下的旧 map 交给 `VisibleInto` / `PlanInto` | 52.87→42.75 | 45.24→37.70 |
| `World.Step` 的 input / raw / seen 交换缓冲按 World 复用 | 42.91→39.79 | 37.73→35.01 |
| 量化快照的对象载荷切自同一块数组 | 39.79→39.40（233k→200k allocs/s） | 35.01→34.77 |
| 每 Tick 输入命令按轨迹数 + 成员数一次预留（`AppendMotionCommands`） | 39.40→38.94 | 34.77→33.75 |
| 游标临时变化表复用；房间级 Poll 临时对象表复用 | 38.78→33.62 | 33.77→28.83 |
| 修正上一项：`Commit` 的 `*c = p.next` 曾覆盖变化表，使复用只在未提交重做时生效；现在提交时保留变化表 | 33.81→31.15 | 28.96→27.38 |
| `ReplicationFrame` 每帧状态索引由 `map[uint64]State`（83 个刚体约 12KB / 帧）改为按 ID 严格递增的切片；房间提交路径用 `AdoptFrame` 直接引用 `World.Step` 的切片 | 30.95→25.56 | 27.29→21.78 |
| `SpatialFrame` 的位置 map 和 Block map 改为与对象同下标的位置切片，加上按 (Block, 下标) 稳定排序的条目切片；查询时对每个 Block 二分找起点 | 25.44→23.54（187k→168k allocs/s） | 21.76→19.89 |

最后两项合计：机关 30.90→23.46MB/s（−24%，189.0k→167.5k allocs/s，GC 由 54 次降到 37～39 次 / 5 秒），普通 27.29→19.87MB/s（−27%，171.4k→151.8k allocs/s）。物理 50.00Hz、交付 19.60Hz/客户端前后相同。

CPU profile 里 Go 业务代码占比很小，主要是调度唤醒和 cgo。GC 标记约占 6～12%，`mallocgc` 约 5%。

#### 剩下的分配

机关 8 房间在 7 秒内约分配 142MB。剩下的大头和不再削减的原因：

| 来源 | 占比 | 不再削减的原因 |
| --- | ---: | --- |
| `StateDAO.Accept` 的状态副本 | 约 14%，约 3MB/s | 这是 Nest undo 保护的权威事实和网络侧索引之间的所有权边界。去掉它要让 DAO 和本帧只读索引共用一块切片，“不得修改”的约定要经可插拔的 `Commit` 跨 service / wiring 两层传递，一处违约就会静默改坏权威状态 |
| `StateDAO.Accept` 的查重 map | 约 4%，约 0.8MB/s | 收益太小 |
| `World.Step` 返回的状态切片 | 约 13% | 它就是被 `AdoptFrame` 引用的本帧索引，按帧保留，不能复用 |
| `QuantizedSnapshot` | 约 10% | 每帧一块不可变载荷，所有接收者共享，已经是一帧一次分配 |
| 每接收者部分：`PlanInto` 载荷副本、`Cursor.plan` 帧缓冲、`RoomPayload` 和 `Delivery` 返回副本 | — | 都是交给网络或视图账本的所有权副本，已经是每次一次分配 |

另外，`metrics.metricKey` 每次带标签调用都会拼一个字符串，也占一部分分配。

#### 复用缓冲的所有权

下面这些复用缓冲都不离开所属的锁，也不交给网络或异步消费者。改这部分代码时要守住这些约定：

| 缓冲 | 约定 |
| --- | --- |
| `Cursor.spare` | `Commit` 换下的上一代基线 map。旧 Plan 的 `next` 只在 `Commit` 通过序号校验时才被读取；持有这张 map 的 Plan 已经提交过，序号不会再匹配。Plan 取走 spare 后归该计划，没有提交就随计划丢弃 |
| `Cursor.changes` | 只在一次 `plan` 调用内使用，返回前清零 |
| 游标整体 | `spare` 和 `changes` 都依赖游标“调用方串行使用、不按值复制”的既有契约。`Plan.Data` 每次新分配，不和任何复用缓冲共享 |
| 成员 `spareView` / `spareVisible` | ACK 时被替换下来的旧账本和旧视野，只由该成员在 `r.mu` 下持有。交给 `PlanInto` / `VisibleInto` 后成为 `next*`，规划失败时随结果丢弃。spare 永远不是 previous，previous 是刚确认的那份。账本里的 `ViewEntry` 按值复制，载荷字节由 Plan 复制或沿用已确认条目 |
| 房间 `visibleObjects` / `viewObjects` | 只在 `Poll` 持有 `r.mu` 期间使用。`Cursor.PlanFields` 返回后，游标和视图账本都已复制了对象值，二者清零后留给本房间下一次 `Poll`。交付载荷来自 `RoomPayload` 的新数组，`Delivery.Payload` 再复制一次，和这些缓冲无关 |
| `World.input` / `raw` / `seen` | 只在 `w.mu` 下使用，每次使用前清零。C 侧在调用返回前读写完毕，不保留指针。返回给调用方的 `[]State` 每次新建 |
| 量化快照共享数组 | 每帧新建，生成后不再修改。各对象切片的容量截断到本对象，需要改写的 `Plan` 先复制 |
| `ReplicationFrame.states` | 建好后只读，见上文“共享复制索引” |
| `SpatialFrame.positions` / `blocks` | 每帧新建，建好后只读 |

`SpatialFrame` 遇到重复 ID 时，非观察者对象用各自的位置，观察者仍取同 ID 的最后一个。这只影响随后会被 `chunksync` 以 duplicate object 拒绝的出错路径。

#### 核对输出没有变

下面三个测试锁住复制输出。改动上述代码后跑它们：

| 测试 | 包 | 覆盖内容 |
| --- | --- | --- |
| `TestPlanFramesStayByteIdentical` | `framework/sync/chunksync` | RC1/RC2 的进入、离开、跨 Chunk、未确认重做、epoch 切换，逐帧字节与金样相同 |
| `TestRoomReplicationPipelineStaysByteIdentical` | `gameplay/physics` | 量化快照、AOI、视图分档、字段增量、私有确认，并断言场景覆盖 near / middle / far / motion / 暂缓 / 移出 / 跨 Chunk。对“每次新建”和“按 Poll 方式复用”两种方式都校验，把 spare 错设成 previous 会失败 |
| `TestSpatialVisibilityKeepsBlockOrder` | `gameplay/physics` | 可见对象的输出次序：用逐对象参考实现对照有序和乱序输入，同 Block 内次序反转会失败 |

```sh
go test -run 'TestPlanFramesStayByteIdentical' ./framework/sync/chunksync
go test -run 'TestRoomReplicationPipelineStaysByteIdentical|TestSpatialVisibilityKeepsBlockOrder' ./gameplay/physics
```

单独复跑热路径内存分配基准时，可直接编译运行 `wiring/physicsroom` 下的 PhysX 测试二进制并采集 `-memprofile`（更多复跑说明见[性能基线与复跑](../performance/README.md)）：

```sh
GOWORK=off go test -tags physx -run '^$' -bench . -benchmem ./wiring/physicsroom
```

### 长稳与内存

#### 运行长稳测试

`TestPhysicsRoomSoak`（`wiring/physicsroom`，构建标签 `physx && cgo`）使用与上一节相同的测试配置：机关场景 8 房间 × 20 逻辑客户端，每房 83 个非静态刚体，每个客户端按 Relay 节奏提交输入后 Poll，不经过 Gate / NATS / TCP。

| 环境变量 | 含义 |
| --- | --- |
| `ROOST_PHYSICS_SOAK_MINUTES` | 运行分钟数，取值 (0, 55]。不设时测试跳过。上限来自房间寿命上限 1 小时 |
| `ROOST_PHYSICS_SOAK_INTERVAL` | 记录窗口秒数，缺省 15 |
| `ROOST_PHYSICS_SOAK_TSV` | 设置后把每个窗口的记录写进这个 TSV 文件 |
| `ROOST_PHYSICS_SOAK_FLOW` | 设为 `1` 时房间挂上关卡流程，其余不变 |

每个窗口记一行：

- Go `runtime/metrics`：heap 对象字节与个数、累计分配、GC 次数、goroutine 数、Go 映射与已归还。
- `ps` 看到的 RSS。
- 该窗口的物理频率、交付频率和分位数。
- 客户端一圈的分段均值：整圈、Submit、Poll、定时器晚醒（`timer_late_mean`），以及 1 分钟负载。

每个窗口的原始记录整体换出，测试程序自身的内存不随时长增长。测试只断言链路一直在工作：没有客户端失败，每个房间每个窗口都有连续 tick。是否有无界增长，要对预热后的稳定窗口离线拟合斜率来判断。

进程外的 `sample.py` 每 30 秒跑一次 `footprint`，每 2 分钟跑一次 `vmmap --summary`。在 `footprint` 里，untagged VM_ALLOCATE 是 Go 堆与栈映射，MALLOC_* 是 libc malloc。`vmmap --summary` 给出 malloc 区已分配的字节数和个数。

直接运行 20 分钟长稳测试并输出窗口统计 TSV（更多基线汇总见[性能基线与复跑](../performance/README.md)）：

```sh
GOWORK=off ROOST_PHYSICS_SOAK_MINUTES=20 ROOST_PHYSICS_SOAK_TSV=/tmp/physics-soak.tsv \
  go test -tags physx -v -timeout 30m -run '^TestPhysicsRoomSoak$' ./wiring/physicsroom
```

测量期间用 `caffeinate -d -i` 防止休眠和关屏，并留意 `timer_late_mean`。显示器关闭就是一个已知的干扰：关屏时交付频率降约 0.7%，开屏后回升。

#### 原生内存怎么算

binding 用 PhysX 自带的 `PxDefaultAllocator`，没有分配回调或计数器。它在 macOS 上走 libc `malloc`，而 Go 运行时不用 malloc。所以 malloc 区已分配字节就是 PhysX 的原生堆，加上少量 libSystem 的分配（空 Go 程序约 12KB）。

另一个口径是“估算原生 = footprint − Go 映射 dirty”。它还包含 malloc 元数据、页表和库的 dirty 数据段。

`vmmap` 会挂起目标进程约 0.4～0.5 秒，含它的窗口物理均频约 48.7Hz。下面判断频率时排除了这些窗口。

#### 20 分钟结果

环境：Apple M5（10 核）、macOS 26.5.2（25F84）、Go 1.27.3、GOMAXPROCS=10，PhysX 4.1.2 arm64 动态库（历史采集版本，当前构建请按 [PhysX 与 Chunk](../gameplay/chunk-physics.md) 的“原生构建”一节编译 ABI 4）。这组数据在上一节最后两项削减之前测得。预热 5 分钟之后算稳定窗口，斜率用最小二乘，单位是每分钟。

| 指标 | 起点 | 5 分钟 | 终点 | 稳定窗口均值 | 斜率 / 分钟 |
| --- | ---: | ---: | ---: | ---: | ---: |
| footprint（MB） | 25.7（建房中） | 42.5 | 40.9 | 41.4 | −0.020 |
| Go 映射 dirty（MB） | 13.5 | 28.9 | 27.1 | 27.7 | −0.023 |
| 估算原生 = footprint − Go dirty（MB） | 12.2 | 13.67 | 13.72 | 13.70 | +0.003 |
| malloc 已分配（vmmap，MiB） | 9.15 | 9.64 | 9.66 | 9.64 | +0.002 |
| malloc 分配个数（vmmap） | 6365 | 6527 | 6526 | 6525 | −0.07 |
| RSS（ps，MB） | 49.9 | 56.2 | 56.7 | 56.5 | +0.035 |
| Go heap 对象字节（MB，4 分钟段内最低 / 最高） | 8.3 / 14.0 | 9.9 / 14.1 | 9.6 / 13.9 | 12.0 | 锯齿 |
| Go 映射 − 已归还（MB） | 25.9 | 31.4 | 30.5 | 31.2 | +0.003 |
| goroutine | 206 | 206 | 206 | 206 | 0 |
| 物理均频 / 房间（不含 vmmap 窗口最低） | — | — | — | 49.85（最低 49.93） | 0.000 |
| 交付频率 / 客户端（Hz） | 19.33 | 19.73 | 19.53 | 19.55 | −0.016 |
| Step P99 / Poll P99（ms） | 1.15 / 0.60 | 1.27 / 0.47 | 1.31 / 0.46 | 1.22 / 0.44 | ≈0 |

累计分配 30.57MB/s，GC 4.8 次/s。80 个窗口的空 Poll 合计为 0，每个房间每个窗口提交的 tick 都连续。

结论是没有发现无界增长：

- footprint、Go 映射 dirty、Go 映射 − 已归还、goroutine 的稳定窗口斜率都在 0 附近。
- Go heap 对象字节每 4 分钟段的最低值（第 4 分钟起）依次为 9.9、9.9、10.0、9.6MB，不随时间升高。
- PhysX 侧 malloc 已分配在第 2～18 分钟只增加 0.04MB（10,087,424→10,126,336 字节，约 0.4%），分配个数在 6513～6527 之间持平。每秒有 400 个 Tick，逐 Tick 泄漏哪怕 1 字节，每分钟也会涨 24KB，个数也会跟着涨，这里没有这种形态。
- 8 房间的 PhysX 原生堆约 9.6MiB，含 SDK / foundation 共用部分，平均每房间不超过约 1.2MiB。没有按房间分开测。

RSS 在稳定窗口每分钟涨 0.035MB，而 footprint 持平，RSS − footprint 从 11MB 升到约 15.8MB，说明增长落在不计入 footprint 的页上。在同一测试配置上跑 8 分钟、用逐区域 `vmmap -w` 核对的结果是：增长主要来自 Go 映射里已经归还给系统、但在没有内存压力时仍然常驻的页（VM_ALLOCATE 常驻比脏页多 1.3～1.9MB，与 `go_released_bytes` 同向），其次是测试二进制代码段的按需换入。PhysX 原生堆（MALLOC_SMALL）和 `libroost_physx.dylib` 各段都不增长。

交付频率从前 8 分钟的 19.66Hz 降到最后 8 分钟的约 19.48Hz（−0.9%）。空 Poll 为 0 时，交付频率就是客户端循环频率（50ms 定时器加提交与 Poll），Poll P99 和物理频率没有同步变化。复现后确认，变化全在客户端循环的定时器晚醒和 Submit / Poll 的 CPU 时间上，随本机状态成台阶变化，与运行时长无关。

上一节最后两项削减之后，同口径跑 4 分钟：估算原生 13.58MB 持平（+0.005MB/分钟），malloc dirty 10.11MB 不变，footprint 41.7MB，goroutine 206，累计分配 23.66MB/s，GC 3.73 次/s。

## 关卡流程：区域、检查点与重生

房间可以带一份 [LevelComponent](../gameplay/level-component.md) 流程。关卡声明区域和出生点，房间在服务器上判定谁进了哪个区域。流程按规则请求动作：传送、记检查点、重生这三个物理动作由房间执行，发奖之类的其余动作由业务登记的执行者执行。流程的公开状态推给客户端。

### 调用链

```
每个物理 Tick（房间执行器上，50Hz）
  → 执行上一笔提交交回的物理动作（World.SetPose）→ Step
  → 区域判定（上一已提交帧 → 本帧）得到进入 / 离开事实，加上成员加入 / 离开事实
  → Commit(Tick{帧, 事实, 回执})：Nest undo 事务里 StateDAO.Accept + LevelComponent（回执 → 事实 → 定时器）
  → 提交成功后才采纳 Settled{待执行动作, 公开视图}
       物理动作：排到下一个 Tick 的 Step 之前
       业务动作：独立 goroutine 调 ActionHandler.Execute，结果作为之后某个 Tick 的回执
       公开视图：随下一次 Poll 交付，Relay 推在同一次交付的帧之前
```

物理帧、流程状态、回执三者在同一笔事务里一起生效或一起撤回。提交失败时房间停止，所以不会出现“帧已提交但流程没动”或者反过来的情况。

动作只在提交成功之后执行，所以从触发（比如掉进区域）到效果（重生后的位置出现在已提交帧里）隔一个 Tick。在本机三进程上，从球心进入掉落区到客户端收到带传送标记的帧，测得 1.6～3.0 个物理步。下发是 20Hz，一帧对应 2.5 步。

### 在关卡里声明区域、出生点和流程

`physics.Level`（schema 3）有四个可选字段，房间的 `Spec` 有同名字段：

| 字段 | 内容 | 限制 |
| --- | --- | --- |
| `Regions` | 有向包围盒：`ID`、`Center`、`HalfExtents`、`Rotation`（零值按单位旋转）、`Watch`（只看这些刚体；空 = 全部 `Players`） | 最多 64 个；半尺寸 0.05～100m |
| `Spawns` | 命名出生点：`ID`、`Positions`（按玩家在 `Players` 里的下标取，超出则回绕）、可选朝向 | 最多 64 个，每个最多 20 个位置 |
| `DefaultSpawn` | 没有记过检查点时重生到哪里 | 有出生点就必须写，没有就不能写 |
| `Flow` | `gameplay/level.Definition` 的 JSON，`TimeDomain` 必须是 `tick`（时间就是物理 Tick 序号） | 256KiB |

ID 由 1～64 个字母、数字、`_`、`-` 组成。

区域按刚体的**中心点**判定：

- 进入看区域本身，离开要走出向外扩 0.25m 的范围。
- 两帧都在区域外、但两点连线穿过区域时，同一帧给出进入和离开各一条。
- 被传送的刚体只按终点判定。

流程能用的事件和动作定义在 `gameplay/physics/flow.go`：

| 名字 | 参数 | 含义 |
| --- | --- | --- |
| 事件 `region.enter` / `region.leave` | `actor:int`、`region:string` | 刚体进入 / 离开区域 |
| 事件 `member.join` / `member.leave` | `actor:int` | 成员加入 / 离开（含超时回收），`actor` 是它控制的刚体 |
| 动作 `physics_teleport` | `actor:int`、`spawn:string` | 放到命名出生点，线速度与角速度清零 |
| 动作 `physics_checkpoint` | `actor:int`、`spawn:string` | 只记检查点，不移动 |
| 动作 `physics_respawn` | `actor:int` | 回到最近记下的检查点，没有就用 `DefaultSpawn` |

流程分三个阶段检查：

- `DecodeLevel` / `Validate` 只查流程能不能解码，以及时间域对不对。
- `Level.Program(业务能力表)` 或 `physics.CompileFlow` 把上表的声明和业务能力合并后编译流程，并核对流程里写死的出生点名和区域名。
- 建房时 `Create` 会再编译一次，编译不过就拒绝建房。

内置示例 `physics.ObstacleLevel()` 带一个掉落区、两个检查点、一个终点、三个出生点和公开变量 `falls`。用 `physicsroom-local export-level <file>` 把它导出成 JSON，可以照着改。

物理动作在下面这些情况下会失败：

- 传送的目标不是动态刚体，或者被 `Spec.Joints` 连着。
- 记检查点或重生的目标不在 `Spec.Players` 里。
- 出生点不存在。

失败时动作以失败回执结束，房间不停。流程可以用 `action.done` 的 `success` 分支处理。

传送还有两个副作用。被传送的刚体如果正抓着别人或被别人抓着，弹簧在同一个 Tick 的 Step 之前释放，下一帧提交前不会按旧位置重新抓上。传送前按下、还没生效的跳跃会作废。

### 接入业务动作

流程请求的动作如果不是上面三个物理动作，就交给 `Config.Actions`，类型是 `ActionHandler`：

```go
type ActionHandler interface {
	Registry() level.Registry
	Execute(ctx context.Context, room Ref, e level.Effect) (success bool, err error)
}
```

`Registry()` 声明业务动作的名字和参数类型，和物理房间自带的声明合并后编译流程，重名时建房失败。`Execute` 执行动作并给出成败。用 `EntityHostMod.WithActions(handler)` 登记。

- `Execute` 在独立的 goroutine 上调用，可以阻塞，不影响物理频率。`ctx` 取消后要尽快返回。
- 每个房间同时在途的调用最多 `ActionConcurrency` 个（缺省 16），每次调用的期限是 `ActionTimeout`（缺省 5s）。
- **`Execute` 必须按 `e.ID` 幂等。** 超时或返回错误表示结果未知。这时房间不给失败回执，而是带着同一个 ID 退避重试，直到拿到明确结果或房间结束。
- ID 的形式是 `<实例>:<Epoch>:<序号>`，同一个房间里不会复用。
- 房间结束时会取消并等待在途的调用。还没有结果的动作记入指标 `action_unsettled`，由业务按 ID 对账。

### 客户端收到的内容

**传送标记。** 帧里每个对象的状态字节 bit3（`ViewTeleported`）表示这一帧的位置和上一帧不连续。它只出现在传送后发给该接收方的第一帧里。远档 5Hz 的接收方即使错过了传送那一 Tick，下一次收到这个对象时也会带上标记。

客户端收到标记就直接把对象放到新位置，不插值。自己的刚体被传送后，本地预测丢弃已确认的历史，不拿旧输入外推，之后的输入照常重放。对应的接口是 `SparsePosePlayback.Sample` 和 `InputPrediction.Reconcile` 的不连续参数。

**流程视图。** `PlayerIngressConfig.LevelMessageID` 不为零时，Relay 把流程的公开状态作为普通推送发给房间里的每个成员。格式是 `RoomLevelView`（Protobuf，定义在 `client/physics-viewer/room_input.proto`），编码后上限 16KiB。

- 成员加入后，第一帧之前一定先收到一份。
- 之后流程状态每变化一次（版本号 `Revision` 递增）推一份。
- 它和帧走同一条确认与重发路径，在同一次交付里排在帧之前。

内容包括阶段（`waiting / preparing / running / finishing / closing / closed`）、结果、活动的阶段和公开变量。变量的键带作用域前缀，例如 `global/falls`。私有变量和动作账本不下发。

示例进程 `physicsroom-local` 用 `0x50485904` 推流程视图，其余消息号见[本机三进程](#本机三进程)里“本机专用的部分”的表。

### 预算与停止

| 项 | 值 |
| --- | --- |
| 每笔提交交给流程的事实 | 最多 64 条，超出的按序留到之后的 Tick，不丢 |
| 事实积压 | 4096 条仍交不完时房间停止（`level_failed`） |
| 流程自身的预算 | `gameplay/level` 的缺省：每次操作 512 步、128 个定时器、1024 个**同时未完成的**动作、64 个来源 |
| 流程视图 | 编码后 16KiB |

流程出错时（预算用尽、冲突、未声明的事件），提交返回带 `ErrLevel`（640107）的错误。房间按提交失败的既有契约停止，指标记 `level_failed`。

流程走到终局（`finish`）之后，房间继续模拟，但不再投递事实。什么时候销毁房间由业务决定。

**动作账本只留未完成的。** `LevelComponent` 缺省会把完成了的动作也留在账本里，并计入 1024 的上限。房间给自己的流程组件打开了 `ForgetSettledActions()`（见 [LevelComponent](../gameplay/level-component.md) 的“预算与验证范围”一节）。如果你自己建房间 Entity、自己建 `LevelComponent`，也要调用它。否则重生累计 1024 次后房间就会停，提交耗时也会随累计次数上涨。

流程是瞬态的，跟房间一起结束。物理世界不可恢复，流程即使落库也和世界对不上。

### 流程的成本

测量环境是 macOS ARM64，同机、同一测试配置：`TestMultiRoomReplicationLoad` 机关场景，每房 83 个非静态刚体、20 个逻辑客户端，不经过 Gate / NATS / TCP。“引入流程前”“流程关”“流程开”三种代码交替 3 轮。“流程开”是 32 个区域铺满围场，每个客户端约每 3.8 秒重生一次，每次重生给全房间推一次流程视图。原始数据和 1 / 4 / 8 房间全部三档在 [physx-level-actions-20261119](../performance/README.md)。

| 8 房间 × 20 客户端（中位数） | 引入流程前 | 流程关 | 流程开 |
| --- | ---: | ---: | ---: |
| 物理均频 Hz | 49.82 | 50.00 | 50.00 |
| 交付 Hz / 客户端 | 19.79 | 19.76 | 19.80 |
| Go 分配 MB/s | 23.63 | 23.70 | 28.72 |
| 载荷 KB/s / 客户端 | 5.99 | 5.99 | 6.96 |
| 提交 p50 ms | — | 0.025 | 0.038 |

- 不带流程的房间不付成本：在 1 / 4 / 8 房间三档上，分配比引入流程前多 0.1%～0.5%，载荷持平，都在轮次波动以内。
- 带流程的房间物理均频不变，三档的中位数差在 −0.4%～0%。Go 分配多 21%～22%。每客户端下行载荷多 16%～18.5%，多出来的是传送后的强制刷新，每次传送每个接收方两帧。重生越少，这两项越接近流程关。
- 8 分钟长稳（8 房间 × 20，流程开，每房间累计重生约 1630 次）：goroutine 数不变；PhysX 原生内存和另外两种代码一样在 13.8～13.9MB，斜率每分钟不到 0.01MB；Go 堆没有上升趋势；提交 p50 没有随时间变化的趋势。
- 测量时这台机器同时有别的负载（1 分钟负载 7～32）。Step p99、提交 p99 和长稳里的物理均频（三次都在 48.9～49.4Hz）带着这个噪声，不能当作流程成本的结论，也不是容量数据。

## 限制

### 房间与部署

- 物理房间只驻留内存，不提供经济事务、掉线恢复快照、跨机物理迁移或接管；owner 重启后旧 `Spec.Instance` 与房间 ID 保留记录均失效，调用方须重新 `Describe` 并用新房间 ID 建房。
- 框架不提供多 owner 自动路由，Room Ref 到 owner SID 的映射由业务维护；`MaxRooms×MaxPlayers×MaxFrameBytes` 只是待确认载荷基数而非进程内存上限，上线前需结合 NATS 与 Gate 预算独立评估。
- 业务 Commit 卡住不返回时，`Shutdown` 会超时并保留依赖与 native 资源，`Destroy` 超时只表示完成状态未知，房间仍在后台排空。
- 玩法房间（`Spec.Play`）的状态只在 owner 内存里，不经 Nest 提交、不落库；每次 `Poll` 发完整基线，没有增量与 AOI 裁剪，帧大小受 `MaxFrameBytes` 限制。玩法与它的帧格式、输入消息号都要业务自己登记和分配，生成工程不带。

### 连接、同步与玩法

- Relay 的 ACK 仅确认 Game 已接纳可靠出站，不代表 Unity 已收到，且无 ACK 流水线，长 RPC 或高 RTT 会直接拉低交付频率。
- 输入邮箱只留最新输入，客户端须按快照里的 `InputSequence` 确认；展示档的速度字段已清零，不可用于物理判断；`service/physicsroom.Commit` 实现严禁原地修改 `Tick.Frame.States`。
- 房间不提供 Raycast、碰撞业务事件、运行期增删刚体或网格碰撞烘焙，抓取无视线遮挡检测；本地预测有界（最长 250ms、32 条历史），多刚体角色不提供主动布娃娃肌肉控制、关节预测或整场物理回滚。
- Native ABI（当前 ABI 4）、Level schema（当前 schema 3）和 RP4 帧协议均不向后兼容；任一版本升级都必须按停服 → 重建原生库与 Go 程序 → 重发关卡 → 同步客户端 viewer 源码的顺序整体切换。

### 关卡流程与验证范围

- `ActionHandler.Registry()` 允许声明业务事件，但房间目前无外部业务事件投递入口；业务动作必须按 `e.ID` 幂等，房间结束时尚未结算的动作记入 `action_unsettled` 交由业务对账。
- 自建房间 Entity 与 `LevelComponent` 时若未调用 `ForgetSettledActions()`，重生累计满 1024 次会触发流程预算上限并停房。
- 本文带宽与多房间/长稳数据未覆盖真实 Gate/NATS/TCP/WAN、跨机部署、小时级反复开关房以及 Linux 上的分配与长稳复测；Unity 编辑器里的碰撞手感、多刚体 Play Mode 绑定与弱网表现需在目标终端实测验收。
