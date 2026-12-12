# Jolt 接入同一套 Rooms

`physicsroom` 是既有服务类型。建房、可信成员绑定、固定 owner SID、输入幂等、帧重发和销毁只有一套；房内可以是 PhysX，也可以是 owner 显式登记的 `PlayWorld`。两种物理引擎没有共用刚体 API，也不交换物理帧。

| 环节 | PhysX | Jolt 示例 |
|---|---|---|
| 建房 | 原来的 `Spec.Bodies/Joints/...`，`Spec.Play` 为空 | `Spec.Play` 选本机登记的玩法，`Spec.Seats` 固定 `PlayerID → 席号`；不接受 PhysX 场景字段、客户端席号或资源路径 |
| 固定步 | 原有物理房间 50 Hz | `service/dungeon` 的世界由玩法推进；仓内基础龙场配置 120 Hz |
| 输入 | 原 RoomInput：加速度、跳跃、抓取 | 单位圆内的 X/Z 移动意图、攻击；协议留有翻滚位，基础龙场不支持，收到即拒绝 |
| 下发 | 原 RP4/Chunk，`PayloadSync` | 完整玩法帧，`PayloadProtobuf`；不是 RP4，也不经过 PhysX 的 AOI/关节编码 |

## 开局和入席

生成工程的 [`modules/room`](../../modules/room/README.md#房主开局成员入场原房再玩) 已有现成的邀请、准备与开局入口：在业务 Game 按[适配目录](../../wiring/roomrun/README.md)注册模式，用 `RoomStart` 冻结名单、`RoomAccess` 选本人席位。业务房决定谁能组队、谁能开局；下面是这条接线所用的底层契约，自有业务房也可单独使用。**在开局名单确定后**，由可信 Game 选择 owner 和唯一房间 ID，将玩家映射到场景席位。固定的是**一局的 owner**，不是整个 Game 只能访问一个 owner。

1. 用 `service/physicsroom.NewOwnerClient(bus, ownerSID, timeout)` 或现有 `wiring/physicsroom.NewClientMod` 固定 owner。`Describe` 的进程代际、建房请求及成功返回的 `Ref` 都应随本次开局保存；结果未知时以同一请求重试，不换 owner。
2. 例：`rooms.Create(ctx, domain.Spec{Instance: incarnation, ID: runID, Play: "jolt-dragon", Seats: map[int64]uint64{playerID: 1}, LifetimeSeconds: 600})`。相同房间同一份名单可重试；不是把席位号当 PlayerID。`jolt-dragon` 用该场景声明的席号（仓内场景为 1–5）。
3. 把 GameIngress 的 `Dispatch/Ready/OnActive/OnClosed` 接到一个 `PlayerIngress`。在首条合法输入上，只按**已认证绑定及服务端开局记录**配座；owner 在 `Join` 时再核对冻结名单。成员令牌只在可信 Game 与 owner 之间传递。配座选以下一种，不同时配置：
   - **入口固定 owner**：`PlayerIngressConfig.Seat` 返回 `Ref` 和刚体号或玩法席号；手动装配用 `Attach(rooms, game)`。作为 Mod 时仍依赖固定的 Rooms 提供者。本模式可用 `backends.PhysicsSeat(ownerSID, active)`。
   - **各局可在不同 owner**：`PlayerIngressConfig.Route = backends.PhysicsRoute(active)`。`active` 从服务端读取该绑定当前在席的 Running 局；Route 核验该模式的 plan、receipt 和成员后，一次返回该局的固定 owner client、`Ref` 和刚体号或玩法席号。手动装配用 `Attach(nil, game)`；作为 Mod 时依赖 GameIngress 和提供总线的 NATS Mod，无需默认 Rooms。用 `RouteDependencies` 列出路由所需的额外**部署 Mod 名**，保证它们先就绪、后停止（`bus` 是能力名，不是 Mod 名）。
4. Route 首次成功后，同一绑定即使 `Join` 回包丢失，也不会重选 owner。`Submit`、`Poll` 与断链 `Leave` 都发到该绑定选定的 client；客户端不能指定或切换 owner、房间代际或受控刚体。每个绑定一个回推循环：`Poll → PushBound → 下次 Poll 携带 ack`。这里确认的是 Game 到 Gate 的可靠出站准入，不是客户端收包；每席最多一份待确认帧，新帧最多 20 Hz，与物理步频无关。断链释放成员；同一 Ref 内全员离开不会偷偷重开战斗。由业务在房间结束时 `Destroy`，或按建房寿命到期释放。

## Game 协议

只有 Jolt 输入时设置 `PlayerIngressConfig.Play: true`，用业务分配的 `InputMessageID/FrameMessageID`；默认零值继续使用 PhysX 协议。同一个 Game 同时接两类房间时，保留原物理消息号，另配一对 `PlayInputMessageID` / `PlayFrameMessageID`（不再设 `Play: true`）。仍然只有一个 `PlayerIngress`；所有消息号必须互异，已入席连接不能靠换消息号改成另一种玩法。两种模式都要将同一房间的调用固定到实际持有它的 owner。

- **输入 protobuf**：1 `uint64 sequence`（1 到 MaxInt64）；2/3 `float x/z`；4 `bool attack`；5 `bool roll`。只提交意图，不能提交身份或伤害。输入 ACK 字段 1 是本次入席代际，不代表招式命中或该动作已被客户端显示。
- **Jolt 示例推送 protobuf**：1 `uint64 seat`（本连接的场景席号）；2 `bytes frame_json`（该玩法现有的完整权威帧，含 tick）。见 `scripts/jolt/dungeon-host` 的 `frameDTO`。该帧格式保留现有战斗数据，并非生产带宽优化格式。资源、版本和角色/席位的显示映射仍由业务在开局时下发。
- 现在的 Unity 查看器仍走原 HTTP 接口，不会自动变成 Gate 客户端。

## 复用已有 owner 进程入口

先按 [Jolt 编译说明](jolt-dungeon.md) 准备 SDK，在仓库根目录 `source /path/to/jolt-sdk/env.sh`。以下是**可选** owner 模式示例，要求配置对应的 NATS 和 etcd 已就绪。不要把两个 owner 启在相同 SID 上。

```bash
# 柱后龙场；可信开房方选 jolt-dragon
go run -tags=jolt ./scripts/jolt/dungeon-host physicsroom --config scripts/jolt/configs/config.physicsroom.yaml
```

这个入口复用 `wiring/physicsroom.NewServer/NewMod`、NATS Rooms RPC 和 App 单实例锁，不对玩家开放 HTTP。仅运行配置检查时追加 `--check-config`。实际原生世界和场景在 `Create` 时打开，缺少 SDK 或资产错误会拒绝开房，没有 Go 模拟回退。不开 `physicsroom` 子命令时，本机 HTTP 试玩保持原行为，包括最后一席离开后重开新场。

业务自定义 owner 可给 `domain.Config.OpenPlay` 登记按 key 构造独立玩法实例的工厂，再用同一个 `NewMod(cfg)`。只配置 `OpenPlay` 的进程无需 PhysX；同一进程需要两种引擎时，另配原有 PhysX `Commit`、原生库和对应构建标签。Jolt 的战斗结算、发奖、持久化及跨进程恢复没有隐式接线。构建内 RPC 两端应同时升级并固定到登记了该玩法的 owner；旧 PhysX 客户端的消息号和字节格式不变。

## 验证

```bash
# 不需 NATS 或原生 SDK：双 owner 同一入口、断链隔离、服务端开局选择及旧固定入口回归
go test -count=1 ./wiring/roomrun ./wiring/physicsroom
# 基础龙场：固定席、同一代重连、拒绝旧成员、真实 Jolt 帧
go test -count=1 -tags=jolt -run '^TestDragonThroughRooms$' ./scripts/jolt/dungeon-host
```

要验证业务等待房而非直接调用 Rooms 建房，在仓库根运行 `ROOST_JOLT_ENV=/path/to/jolt/env.sh bash scripts/test-room-rounds.sh`。脚本从当前检出生成消费工程，在同一业务房内依次运行 Relay、PhysX、Jolt 各两局，逐轮检查双方数据、上一局的票或成员失效，以及收尾后房主不变、每人仍在线且留在原席、准备位已清。六局测试的登录绑定和业务存储提交器使用夹具；物理帧在可信 Game → owner 接口读取，不含真实玩家 TCP 经 Gate 回推。以上均为单机验收，不含 Unity 登录、生产存储恢复或多机容量。

### 业务房从 Mongo 冷恢复

```bash
ROOST_JOLT_ENV=/path/to/jolt/env.sh bash scripts/test-jolt-room-recovery.sh
```

这条命令只启动本轮专用的回环 NATS、etcd、原生 Jolt owner 和单节点 Mongo 副本集，不需要现有服务地址。需要 `mongod`、`mongosh`、`etcd`、`nats-server`、Go、protoc、Python 3 和本机 Jolt 桥。先在新生成的 `room` 工程开局，等待业务数据刷入 Mongo，强制终止承载 Room 的测试进程；随后让 `mongod` 在同一数据目录重启，等它成为主节点，再用新进程冷加载。冷加载使用单独的空 WAL 目录，是为了证明不是旧 WAL 替 Mongo 重放；不删除原 WAL，也不是线上恢复操作指南。

重启的是业务进程和数据库，**不是 Jolt owner**：本用例要求业务侧找回原房主、席位、轮次和原生世界，不承诺能从 Mongo 重建物理模拟。该存储用例也不替代 Portal 渠道验签、Gate 登录、Unity 试玩或多节点 Mongo 故障切换验收。
