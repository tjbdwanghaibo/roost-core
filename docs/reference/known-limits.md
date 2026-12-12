# Roost v1.64.0 已知限制与验证边界

本文面向使用和运维 Roost `v1.64.0` 的服务端、客户端与运维工程师，集中说明当前源码明确生效的兼容性约束、运行时边界、能力限制及版本验证范围。能力全貌见 [能力清单](capabilities.md)，版本变动摘要见 [CHANGELOG](../../CHANGELOG.md)。

## 1. 版本兼容性与升级边界

- **最低 core 版本与整套对齐**：`v1.64.0` CLI 生成工程要求的最低 core 为 `v1.64.0`，不承诺新旧 CLI、core、多语言 SDK、原生插件与存储格式混搭。若旧工程暂不升级，需同时将 `roost.yaml` 的 `versions.core`、生成 Makefile 的 `CORE_VERSION`、CI 中使用的 `roost` CLI 及各端 SDK / Native 插件固定在 `v1.63.0`。新旧服务端应隔离存储与消息命名空间，新版开始写入后不保证可无损回读或倒灌回旧版。
- **旧标签与旧目录布局拒绝**：早期工程若仍在 DAO 声明中使用旧 `bson` 标签（须改写为 `store:`），或沿用早期 `game/controllers/player/` 分层子目录布局（现行生成器要求单包 `game/controllers`），生成器会直接拒绝而不提供自动迁移。
- **事务升级与非验证路径**：`roost project upgrade` 会在暂存副本中核验 Go 实际解析到的 core 版本，确认满足要求后才提交改动；代理尚未同步目标版本时会退出并保持原工程不变。普通 `roost project sync` 不是事务升级（依赖解析失败前模板文件可能已写入），`--skip-deps` 跳过依赖解析，两者均不构成已发布版本验证。
- **Go 公开结构体与可比较性**：
  - `gateway.TCPConfig`、`client/relay.Options` 等公开结构体应始终使用具名字段字面量构造，避免依赖字段位置。
  - `lobby.GameRule`、`lobby.RedisRooms`、`lobby.Relay` 与 `wiring/relay.Advertisement` 包含不可比较字段，不能直接使用 `==` 比较或作为 Go `map` 键；业务侧应使用稳定的实体或实例 ID 作键，并按业务字段比较。
- **配置文件发现顺序**：间接依赖 `locafero` 升级至 `v0.12.0`。框架默认按显式配置路径顺序读取；若业务自定义 Viper Finder 依赖多路径查找行为，需注意新版按顺序查找并在遇到首个失败时直接返回。

## 2. 玩家接入、Gate Dual 与传输层

- **不提供玩家 Gate QUIC 入口**：本版没有玩家侧 Gate QUIC 监听或拨号实现（不存在 `player-quic`、`player_access.tcp.quic` 配置项或 `ROOST_WITH_QUIC` 构建开关）。
- **Dual 仅限独立 Gate**：嵌入式 TCP 接入模板中的 `player_access.tcp.dual` 是封闭（`closed`）保留空段，配置其下任意键都会被拒绝；只有独立 Gate 进程支持 `player_access.gate.dual`。详见 [Gate Dual 传输设计与接入](../networking/gateway-dual-transport.md)。
- **Gate KCP Hybrid 与换网续传边界**：
  - Hybrid 采用原生 KCP 确认机制（ACK/UNA、快重传、超时重传）与 RD05 紧凑编码（兼容 RD04），**不提供运行时 KCP 调参 ABI 或 `kcp_tuning` 配置**，也不做主动小包保护冗余副本或额外提前快 ACK。
  - 双方协商 RM01 后，客户端切网或更换源地址可在恢复期限内接回**同一 Gate 进程内仍存活的原会话**，保留玩家鉴权与 Binding；不支持跨 Gate 实例迁移、Gate 进程重启恢复或会话过期后续传。
- **底层房间传输与 Gate 隔离**：`framework/sync/nettransport.QUICTransport` 与 `nettransport.KCPTransport` 仍作为底层/房间传输独立保留，但与玩家 Gate 协议族不互通、不可互拨。MOBA 5v5 仍沿用房间 `nettransport.KCPTransport` 与三帧冗余广播，不经由玩家 Gate。
- **原生库 ABI 与 WebGL 路线**：C++ / Native 客户端 C ABI 仍为 `2`，但新增符号要求同步更新原生动态库、头文件以及 .NET / Unity / Unreal 绑定，禁止旧库配新绑定或反之。Unity WebGL 继续走托管浏览器 WebSocket 路线，不依赖原生 Dual 插件；C++ 客户端不支持 WebSocket 与 TLS。
- **有界出站队列与慢消费者语义**：
  - 嵌入 TCP 与独立 Gate 均采用单连接有界异步出站队列。单连接队列满、写超时、帧超龄（独立 Gate `outbound.max_age`）或序号不连续时，接入层会直接关闭该慢消费者连接，由客户端重连后重新获取全量同步或执行追帧。
  - 独立 Gate 与新 Game 协商后，Game 下行改为单向有序发布、不逐包等回执。NATS 丢了末尾几帧时，Gate 最迟要到下一次续期（默认 5s）再加 `outbound.max_age` 才发现并断开，期间客户端可能停在旧状态；任一端是旧版时仍逐包回执。详见 [独立 Gate 实现契约](../networking/gateway-implementation.md#46-单向下行与丢尾检测)。
  - 嵌入 TCP 另有全进程驻留预算 `player_access.tcp.outbound.resident_bytes`；该全局预算耗尽时返回 `gateway.ErrResidentBudgetExhausted` 而非立即断开单连接，由调用方按背压重试（`self_sync` 视作可重试退避）。详见 [Gate 与 Game 接入](../networking/gateway.md)。

- **Gate 会话路由只能手工装配**：会话路由（`wiring/gate.Options.Routes`）要在业务里手工装配，`roost add gate` 生成的 Gate 不带；只支持原 TCP 与 WebSocket 连接，Dual / KCP 连接装路由返回 `ErrRouteUnsupported`。会话路由协议的改号检查只比对上一次生成的 `protocol_manifest.json`，更早停用过的号要工程自己保留。详见 [会话路由](../networking/gateway-implementation.md#11-会话路由) 与 [会话路由协议](../../codegen/docs/TAGS.zh-CN.md#会话路由协议)。
- **NATS 首连重试不可配置**：首次连接遇到网络错误或无可用节点时每 500ms 重试，窗口 30s，都是常量，也不接受 context；服务启动和离线工具（sidmerge 等）在 NATS 不可达时最多等约 30s 才报错。`accountctl population -mode live` 不受影响：等不到连接时在线数报未知。详见 [NATS 驱动](../../infra/network/nats/driver/README.md)。

## 3. 开房间（Lobby / Relay）与 DL1 可靠交付

- **普通房主制 Relay 为尽力恢复**：普通房（含 Go 侧可选辅助包 `client/relay/besteffort`）不保证零丢失，也不跨 Relay 进程持久化（Relay 进程崩溃即丢失房间）。成员重连由房主单发当前可见玩法快照；房主断线换主时，候选加载 Relay 留存的最近快照，并仅能补放自己本地收到、且属于同一玩法历史与来源任期的连续关键结果，遇缺号即停。详见 [普通房主制尽力恢复](../networking/relay-hosted-recovery.md)。
- **普通房定向短头 SH1 默认关闭**：`relay.short_header` 与三端客户端短头开关均为显式 opt-in，按连接、按方向协商，支持与未开启短头的旧客户端同房混连；短头仅作用于普通房非零槽位的定向数据帧（正文上限 64 KiB），控制帧、广播帧、超出范围的帧以及 DL1 房仍使用标准 RS 帧头。详见 [房主中转与成员定向中继](../networking/relay-routing-modes.md)。
- **可选 Relay 房间时钟 FC1 边界**：FC1（30/60 Hz 离散输入封帧）默认关闭，可单独用于普通房或与 DL1 `session` 房组合，**不支持与 `recoverable` DL1 组合**；热历史仅保留 120 个 Cut（30 Hz 约 4 s / 60 Hz 约 2 s），Key 正文上限 64 KiB，慢消费者将断开或重取基线；全房下行队列共用 8 MiB / 32768 帧额度，被卡住的成员占满后，碰上额度的健康成员也会按慢消费者断开，且当前仅提供 Go 与 TypeScript 客户端支持（无 C#/Unity/C++ FC1 API）。详见 [可选 Relay 房间时钟 FC1](../networking/relay-optional-frame-sync.md)。
- **托管房（固定名单房间）**：只有同进程的 Go 入口（`*Lobby.Service` 的 `OpenManaged / ManagedTicket / EndManaged`），没有 HTTP；只走普通房转发，玩法配了 DL1 或 FC1 时 `OpenManaged` 直接拒绝。托管房与带房间时钟的普通房都固定在原 Relay 进程上，Relay 崩溃即丢失、不迁移；之后 `EndManaged` 仍会写下关闭标记，但在结束时刻之前每次都因拿不到回执而返回错误（按代码整理，未经测试验证）。到期或被结束时 Relay 直接关 socket，客户端不一定先收到 `Closed`。详见 [Lobby 手册 §7](../networking/lobby.md#7-托管房可信服务开的固定名单房间)。
- **DL1 扩展房升级与镜像格式**：
  - DL1 可靠交付扩展房（`service/relay/delivery`）要求 Relay、Lobby 以及 Go / TypeScript / C# 三端 SDK 同步升级。
  - 可接管房的 JetStream 账本镜像格式标记为 `DLJ2`，**不再读取早期开发版镜像**；升级前已存在的可接管房不能在新版 Relay 上恢复。
- **DL1 帧分片、基线预算与超时**：
  - 上行默认按 64 KiB 单帧上限分片（Go `Options.DeliveryFrameBytes`、TS `delivery.maxFrameBytes`），修改 Relay `max_payload_bytes` 时三端客户端须同步对齐。
  - 分片上行重组限时 5 秒，超时仅作废该笔上行并返回 `timeout` 回执，不断开连接。
  - 完整 `Latest` / `Checkpoint` 基线信封受协议上限 **384 KiB** 约束（客户端缺省值对齐 Relay 重组预算 `SnapshotMaxBytes + 8192`），超限在本地直接返回 `wire.ErrPacketTooBig`。
- **DL1 语义与流控约束**：
  - 状态发布的 `After` 因果依赖仅限具名流与单席 `Target`；广播或组发布携带 `After` 在 Relay 与三端 SDK 本地均会被拒绝。TypeScript SDK 的 `EventRequest.stream` 为必填字段。
  - 成员来源的账本额度按账号分份；单成员耗尽自身份额时返回带阻塞席位信息的 `capacity` 回执而不拖垮全房；单次发布超过一秒流量额度直接返回 `too_big`。
  - 扩展房在尚未提交任何检查点前拒绝主动转交房主，房主收到 `need_checkpoint` 回执并保留原房主身份。详见 [Relay 消息交付设计](../networking/relay-delivery.md) 与 [线协议](../networking/relay-delivery-wire.md)。
- **Lobby 调度倾斜与 Rank 边界**：
  - Lobby 从 etcd 租约发现 Relay，按 Redis 的周期房间数样本调度（只计 Relay 已建房间，不预占名额），高并发连续建房可能短时集中倾斜到同一 Relay；Relay 异常退出后需等待租约过期（`relay.registry_ttl` 缺省 10s）才会从候选池摘除。
  - 独立部署的 Rank 服务在大厅工程中仅供 Lobby 业务经内部 NATS RPC 调用，不向玩家暴露 HTTP 榜单接口。详见 [大厅服 Lobby](../networking/lobby.md)。

## 4. Sync、Lockstep 与分区场景

- **Lockstep 单流与分通道 Sender 区分**：五参 `lockstep.NewTCPSender` 仅适用于单一有序流（普通 TCP 或 WebSocket）。接入分离的实时/恢复双通道或 Gate Dual 时，必须改用六参 `lockstep.NewTCPSenderWithFlush` 并提供真实可靠的写屏障，保证恢复尾帧可靠送达后再接入实时帧；切到双通道却沿用单流假设会导致状态衔接错乱。
- **慢链路追帧与历史裁剪**：
  - 慢速嵌入式 TCP 客户端若持续落后并超出 `HistoryRetainFrames` 历史保留窗口，不保证能够追齐；`catchup` 模式下直接计数 `lockstep.catchup.unservable.total` 并通知客户端结束本场，`auto` / `snapshot` 模式转入快照恢复。
  - 宿主手动调用 `Match.TrimHistory` 越过已取回快照的衔接帧导致恢复快照失效时，按单次快照取回计入 `lockstep.snapshot.failed.total{reason="invalid",transfer="recovery"}`（不按等待会话数重复计数）。详见 [Sync 与 Lockstep 指南](../core/sync.md)。
- **分区场景 `cellworld` 连接接替边界**：
  - 玩家一旦绑定过连接准入水位，后续无连接的 `Enter` / `EnsureEntered` 一律返回 `cellworld.ErrSessionRequired`；业务须调用 `AdmitSession` 携带当前连接重入，仅查询状态应使用 `BaseStateOf`。
  - 新生成的场景接线仅向当前进场连接下发新场景帧，接替前已经入队的帧无法撤回；原有 Gate 对同一登录 `SessionID` 的顶号替换规则保持不变。
  - `cellworld` 为固定网格一进程一 Cell 拓扑，不支持动态拆格、单进程多 Cell 或跨格原子战斗结算。在 `game-demo` 中分区配置已迁至顶层 `cellworld` 段，旧 `scene.partition` 为封闭保留段（写入任意键即拒绝启动且无别名兼容）。详见 [CellWorld README](../../gameplay/cellworld/README.md)。
- **Sync 订阅上限与同屏聚集敏感性**：`self_sync` 与 Interest / AOI 受单 subject 最大订阅者数（`ManagerConfig.MaxSubscribersPerSubject`，默认 `1024`）及单会话对象配额限制；超额新对象按优先级暂缓并等待自然空位，无距离策略（如 `Group`、`Direct`、`AOICluster`）不会自动收紧视野。在极端高密度同屏聚集布局下，帧打包与出站存在明显延迟敏感性，需结合业务压测设置配额与节奏。详见 [Entity Sync 机制](../core/entity-sync.md)。

## 5. Core 运行时：App、Nest、DataEngine、Remote 与 Saga

- **App 停机排空不完整（`app.ErrDrainIncomplete`）**：当任意 `IngressCloser` 在停机排空阶段返回包装 `app.ErrDrainIncomplete` 的错误、发生 panic 或等待超时，表示入口虽已停止接收新请求但无法证实已接受的在途处理已全部结束。此时 App 会判定停机不完整并跳过下游 `Service.Shutdown`，**保留 Nest、DataEngine 与单实例锁不被强停或提前释放**，避免残余回调访问已停依赖或引发脑裂。详见 [App 生命周期](../core/app-lifecycle.md)。
- **Nest、定时器与行为调度边界**：
  - `short` 池严禁执行阻塞 I/O 或同步远程调用；慢操作必须放入 `io` 池或经 `nest.Await` 释放实体锁后执行。
  - 业务逻辑时间应始终从 handler `ctx` / 注入的业务时钟获取，不得直接读取系统本地时间；生产环境 `time.logic_offset` 须保持 `0`。
  - 实体持久定时器在实体离线时不主动唤醒（下次上线补触一次），且不支持 Remote 托管实体与 `nopersist` 实体；实体心跳仅提供 50ms～60s 十档，不持久化、不追帧，Remote 共享模式不可挂载；`actionflow` 与 `Skill` Runtime 不在 Nest 事务回滚域内；局部场景时间域不影响全局业务时间。详见 [时间与定时器](../core/time-and-timers.md)。
- **DataEngine 与存储运维边界**：
  - `durability=async` 仅保证本地 WAL 追加确认，**不等同 WAL `fsync` 完成，也不等同 Mongo 投影可见**；`durability=pipelined` 在实体锁外等待 WAL `fsync` 确认后才放行回复、`AfterCommit` 与 Sync（同样不等同 Mongo 投影完成）。
  - 实体删档后同 ID 不可随意重建；运行期禁止手工修改 MongoDB 权威集合，Schema 调整与批量改档必须先停写并通过离线迁移工具执行。
  - `mongo.database_prefix` 不记录在 WAL `databases.json` 中，不可在存量数据库上原地切换；修改库名映射或前缀必须严格执行“停写 → 确认 WAL 排空 → 离线迁库 → 修改配置重启”。详见 [DataEngine 持久化](../core/dataengine.md) 与 [玩家迁移与合服](../operations/player-migration.md)。
  - **新区服状态存储仅适用于新部署**：标准 `account` 装配将区服卡/首次开服日/租约端点存入 etcd、在线/注册/角色统计存入 Redis，不导入旧版 Redis `:srv:*` / `:presence`，无双写或后备回读，新旧写者严禁共用 `account.key_prefix`。首次开服日只能经 accountctl 与 Accounts 的 `GetServer` / `ListServers` 读到，Portal 响应和 game 模板里没有出口。详见 [区服状态运维手册](../operations/server-state-storage.md)。
- **Remote Entity 与 Mirror**：跨进程 Remote 写调用返回超时或结果未知错误时，禁止盲目重试，业务须结合幂等键回查权威实体状态。Mirror 仅提供最终一致的只读快照，不保证线性一致，也不充当权限过滤机制。详见 [Remote 与 Mirror](../core/remote-mirror.md)。
- **实体身份与 Kind 清单不可原地修改**：实体的 `Kind`、分类位与 `Remote` 位在身份清单登记后不得原地篡改或手改生成代码；重命名、释放或伴生换号须显式通过 `roost id rename` / `release` / `reassign` 维护。详见 [Codegen 参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)。
- **Saga 回执保护、升级与查询**：
  - 若一笔操作可能已生效，但现有记录无法证明它仍处于去重回执保护窗口内，协调器会停止派发并转入 `ManualRequired` 等待人工对账；此时 `Resume` 与 `Compensate` 均会拒绝执行并返回 `saga.ErrReceiptsExpired`，无法通过换代或延长截止时间绕过。
  - 升级 Saga 协调器或步骤消费者前，必须先停止旧派发、排清在途并核对 TTL 索引后再启用新版本，**禁止新旧执行者在同一个流上混跑**。
  - 冷副本 `List` 已保证翻页期间记录变动不会导致同一 ID 重复占位，但仍不提供跨页一致性快照。详见 [Saga 契约参考](../core/saga-reference.md)。

## 6. WorldTBS、物理房间、FPS 权威房与导航

- **WorldTBS 不跨重启续战**：
  - `v1.63.0` 已移除 `FileStore`、`OpenFileStore`、`PendingPlans()` 与旧文件账本恢复机制，新版 `SnapshotStore` 契约要求实现 `Finish`。
  - 进程中断即放弃未结交战，**不提供从旧账本恢复战局或自动迁移器**；新交战须通过 `worldtbs.FreshBattleUnits` 从业务权威实体的已确认状态重新起盘。详见 [WorldTBS 手册](../gameplay/world-tbs.md)。
- **`worldtbs_owner` 持久化与排空边界**：
  - 仅持久化已确认的单位结果与最近提交回执，不保存也不恢复中断中的战局状态。
  - `worldtbs charge` 是模块自有的作战资源字段，**不自动映射到 `wallet` 或 `Player`**。
  - 多 owner 提交过程中，任一单 owner 提交失败、版本/代际冲突、超时结果不明或返回快照不符，都会立即封锁整场交战并返回 `skillbattle.ErrFenced`；此前已成功提交的 owner 变更保持为已确认事实，**绝不回滚**。
  - 停机排空阶段若任意 `closer` 返回错误或发生 panic，`Session.Close` 会保留该会话的占用登记不清除、不重试部分执行的 `closer`，并向 App 返回 `app.ErrDrainIncomplete`。详见 [worldtbs_owner 模块说明](../../modules/worldtbs_owner/README.md)。
- **PhysX 物理房间（RP4 / Level schema 3 / ABI 4）**：
  - 帧协议 RP4、关卡格式 Level schema 3 与 Native ABI 4 均不向后兼容；任一项升级都必须同步重建原生 PhysX 动态库、Go 服务、关卡文件与客户端代码。
  - UGC 关卡仅支持受限的基础几何体、固定轨迹与多刚体分组描述；**不包含实时网格碰撞烘焙、Raycast、碰撞业务事件、运行期增删刚体、整场物理回滚或跨机物理接管**。物理房间仅驻留内存，owner 重启后旧房间实例与保留记录全部失效；玩法房间（`Spec.Play`）同样只在 owner 内存里，不经 Nest、不落库，每次 Poll 发完整基线，没有增量和 AOI 裁剪。详见 [物理房间手册](../services/physics-room.md)。
- **单区权威 FPS 房与 FPSR v1 复制**：`service/fpsroom` + `gameplay/fpsrep` + `wiring/fpsroute` 提供 60 Hz 单区权威模拟与 30/10/2 Hz 分档字段增量复制，仅适用于可靠有序的 TCP 连接（不用于裸 UDP 或 Dual/KCP 多 lane）；不包含跨进程分区、视线遮挡剔除、自动客户端渲染/预测或公网容量承诺。`wiring/fpsroute`、`service/fpsroom` 是库，没有服务进程入口、配置键和生成模板，要在业务里手工装配；启用 reserved 容量档时，`node.Start` 必须在 Gate 接受第一个绑定之前完成（让 Gate 的 Ready 在此之前为 false）。`gameplay/fpsnpc` 只是固定脚本的基准 NPC，不是通用战术 AI。详见 [FPSR v1 复制协议](../../gameplay/fpsrep/README.md)、[FPS 进程传输](../../wiring/fpsroute/README.md) 与 [大地图 FPS 权威评估](../performance/fps-authority-60-30.md)。启用 reserved 容量档时，发出后既没回执也没迟到回执的信用一直记为欠账，只能等迟到回执或重启进程恢复：数据欠账让这一席这一局再发不出输入、这一局的 Gate 预留收不回，同一对端 8 笔冷控制欠账后 `End` 等回收调用返回 `ErrCapacity`（见 [fpsroute](../../wiring/fpsroute/README.md)）。
- **地面导航资产与分块重烘（`gameplay/navasset` / `gameplay/navmanager` / `tools/navrecast`）**：`roost.navmesh` v1 仅表达静态凸多边形地面与显式有向门（台阶差上限 0.60 m），不支持 OffMeshConnection、跳跃、梯子或实时帧耗时保证；`roost-navbake` 的 Detour tile 缓存仅限同一可执行构建在服务器内存内复用，禁止来自外部、网络或跨版本磁盘缓存。Unity 导出包（`tools/unitynav`）的 C# 代码没有自动化测试，导出参数的其余上下限由 `navbake.Read` 统一检查。详见 [navasset README](../../gameplay/navasset/README.md)、[navbake README](../../gameplay/navbake/README.md) 与 [roost-navbake README](../../tools/navrecast/README.md)。
- **可选 Jolt 权威副本（`service/dungeon`，`-tags jolt`）**：独立于 `service/physicsroom` 与 `modules/dungeon`，仅作为进程内、宿主驱动的固定步长物理战斗实例，不内置网络端点、房间发现、持久化、跨服迁移或物理回滚；未编译原生 Jolt 支持时调用 `CreateDungeon` 显式返回 `jolt.ErrUnavailable`。运行期删刚体（`RemoveBodies`）与 Tick 共用实例锁，只能在两次 Tick 之间调用，从 Tick 钩子里调用会永久阻塞；校验通过后原生删除仍失败时，本批可能只生效一部分，副本按 tick 失败停机。详见 [Jolt 权威副本](../services/jolt-dungeon.md) 与 [service/dungeon README](../../service/dungeon/README.md)。

## 7. v1.64.0 验证边界与未实测项

### 已验证范围

- **发版门禁**：`go generate` 不改动源码树，`go build` / `go vet` / `go mod tidy` 干净，全量 `go test`（含根包分层与覆盖门禁），C# 与 TypeScript 客户端 SDK 测试。
- **代码生成器与业务模块**：`roost` CLI、全量模块安装校验（含 room、login 新增用例），以及 20 个生成工程脚本的离线模式回归（含 WorldTBS owner）。
- **本版新增能力的定向回归**：区服状态与人数统计（etcd / Redis 的集成用例需真实依赖，按各自 README 运行）、Relay 短头 / Redis 房间数 / FC1 / 托管房、独立 Gate 单向下行与会话路由、FPS 权威房与 fpsroute（私有 nats-server 的集成用例）、导航资产与 navtool edit、Jolt 运行期删刚体（`-tags jolt`，本机构建原生库）。

### 未实测项（上线前须按目标环境补测）

- **Unity Editor 与移动真机切网**：未在 Unity Editor 交互环境及真实移动设备（iOS / Android 蜂窝网与 Wi-Fi 切换）上实测 Gate Dual 切网续传、客户端配置表加载与各引擎目标版本矩阵。
- **本版未重跑的真实依赖演练**：v1.63.0 做过的本机私有三节点 NATS JetStream、MongoDB 副本集、Redis 与 etcd 环境下的 WAL 恢复、Saga 故障、合服换服与 DL1 杀进程接管演练，本版没有重跑；Relay / Lobby / FPS 的真实回环套件（`relayloadinterop`、`scripts/test-room-rounds.sh`、`scripts/fpsgatebench`）与 `navintegration` 重烘测试也没有在发版时运行。
- **百席弱网 Lockstep 正式成绩**：Linux 百席 Lockstep 夹具（`scripts/qa/lockstep100`）仅完成单元测试、离线逐席裁定回归与交叉编译验证，**未产出新一轮百席弱网实测成绩**。
- **真实公开消费端解析**：仓内的生成与构建测试用本检出的源码。经 Go 模块代理拉取本版的消费路径不在仓内门禁里，要在外部工程以 `GOWORK=off`、无本地 `replace` 单独验证拉取、生成与构建。
- **Windows 与跨平台发布工件**：Windows 仅作为 CLI / 客户端构建验证目标而非服务端运行平台；Windows 与跨平台原生发布工件由正式发布工作流覆盖，未在当前开发机全矩阵实测。
