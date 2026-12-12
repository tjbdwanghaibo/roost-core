# Sync、Lockstep 与客户端

服务端数据变化需要推送给客户端，帧同步对局则需要按帧收集并广播所有玩家的输入。Sync 模块提供这两类能力：

- **状态同步（Entity Sync）**：适用于背包、属性、大世界位置与多人视野。服务端权威修改状态，按视图白名单将全量/增量帧下发给订阅客户端。
- **帧同步（Lockstep）**：适用于按同一份确定性输入推进战斗的对局。服务端只汇集输入、切帧广播、提供历史追帧与快照恢复；各端模拟一致性由业务保证。

```mermaid
flowchart LR
    subgraph 状态同步 Entity Sync
        D[DAO setter 标脏] --> N[Nest 提交 / 持久水位门]
        P[Policy：SelfView / GroupView / Interest] --> M[EntitySync Manager<br/>捕获 · 编帧 · 预算 · 超额降级]
        N --> M
    end
    subgraph 帧同步 Lockstep
        I[客户端 Input / Hash / Catchup] --> L[lockstep.Match<br/>切帧 · 3600帧窗口 · SnapshotProvider]
    end
    M --> T[传输层：嵌入 TCP / 独立 Gate（玩家侧可选 Dual）]
    L --> T
    T --> C[客户端 Decoder / Assembler]
```

最短上手——让玩家收到自己 Player 的属性变化，只需在 `roost.yaml` 打开 `self_sync` 并给需要同步的 DAO 字段标 `sync`（详见[自身视图](#让玩家看到自己的状态自身视图)）：

```yaml
access:
  player:
    self_sync: true # 默认关
```

相关文档：[Entity Sync 生产契约](entity-sync.md)、[Interest 空间索引与手写空间组件](interest-block-aoi.md)、[DAO 同步使用 Protobuf](dao-sync-protobuf.md)、[Gate Dual 传输设计与接入](../networking/gateway-dual-transport.md)、[实现篇](../internals/04-sync.md)。

## 1. 子系统与包分工

同步流、对局与空间区域分别用 `StreamID`、`lockstep.Match` 和 `AreaID` 表示。`StreamID` 仅在单条连接或同步上下文内有效（Entity Sync 每会话固定为 `1`），不要拿它充当地图 ID 或副本 ID。

| 包（`framework/sync/` 下） | 职责 |
| --- | --- |
| `entitysync` | 维护 subject、session、subscription、profile、每会话帧流与超额降级 |
| `entitysync/policy` | 可见性策略：`Direct`、`Group`、`Interest`（空间/关系视野）、`SelfView`、`GroupView` |
| `frame` | 外层帧格式（协议 v2）与有序接收器 |
| `nettransport` | 异步发送能力、驻留预算与背压 |
| `syncbus`、`syncbus/mirror` | 服务间可丢广播与数据镜像复制 |
| `syncstream` | 带基线、增量与 journal 的同步流 |
| `lockstep` | 帧同步输入汇集、C7/C9/CA 协议、追帧与快照恢复 |

空间 AOI 默认使用 Block 索引，手写 `SpatialComponent` 即可让移动经 Nest 提交门进入 Interest（无须改动生成器）：空间事实走独立短锁入队，每批先串行更新空间再并行重算 observer，实体内容必须同时通过提交门与空间政策结算后才会下发。详见 [Interest 空间索引与手写空间组件](interest-block-aoi.md)。

## 2. 状态同步工作流

单个会话的生命周期按以下顺序推进：

1. 注册 subject；
2. `OpenSession` 或 `OpenHeldSession`（处于 held 状态可先订阅不出帧，避免登录首帧竞态）；
3. `Subscribe` 建立订阅（多来源各自持有引用，最后一个来源离开时才真正退订）；
4. `ReadySession` 开启新 epoch，第一帧下发全量；
5. 由周期 Flush 或 `on_change` 驱动持续出帧。

对正在收帧的会话调用 `HoldSession` 再 `ReadySession`，客户端对象表会重置为 Ready 时刻仍存活的订阅集合（即使一个不剩也会下发空 Full 清空旧表）。`PrepareViews` 按优先级筛选并合并视图白名单，不会放大字段权限。快照预算仅限制“尚未持有对象”的冷创建。

如果某类对象数量多、全量大（如地形块），可在 `ManagerConfig.Namespaces` 按命名空间配置独立的 `NamespaceLimits{MaxObjects, SnapshotBudget}`，与玩家/怪物互不挤占额度（详见 [Entity Sync 生产契约](entity-sync.md)的[按命名空间分池](entity-sync.md#按命名空间分池namespaces)）。

### 让玩家看到自己的状态：自身视图

在生成工程中开启玩家自身状态推送：

1. 在 `roost.yaml` 的 `access.player` 设置 `self_sync: true`；
2. 代码生成器自动将 Nest Mod 切换为 `NewModWithEntitySync`，并装配 `wiring/selfsync`；
3. Player 默认 `sync=true`，未指定 `subjectPacker=` 时生成包含全部 sync 字段的 `self` 视图 packer；需要裁剪字段时自写 packer 并填 `subjectPacker=`；
4. 给需要下发的 DAO 字段添加 `sync` 标记即可（步骤与客户端解码见[玩家接入](../networking/player-access.md)）。

运行时由 `policy.SelfView` 自动接管：鉴权 ACK 后登记连接，下一个 tick 打开会话并绑定 `self` 视图，首帧发全量、后续发增量；实体尚未加载时等待出现后自动绑定；断线重连和顶号都从新 epoch 全量开始；所有连接断开后关闭会话并注销 subject。

两条硬约束：

- **帧上限跟随接入层**：嵌入 TCP 取 `player_access.tcp.max_payload_bytes`，独立 Gate 取 Game Ingress 载荷上限，避免发出接入层无法承载的帧。
- **Subject 与 Nest 观察者独占**：同一个 `SubjectSyncState` 只能注册在一个 Manager 上（重复注册报 `entitysync.ErrSubjectRegisteredElsewhere`）；一个 Nest 也只接受一个 EntitySync 观察者（冲突报 `ErrEntitySyncObserverConflict`）。已有 `self_sync` 时，房间等多人视图应通过下节 `sync_groups` 挂载到同一个 Manager 上。

当活着的连接拒收一帧（慢消费者）时，`wiring/selfsync.PushPlayerFrame` 会关闭该玩家全部连接并关掉会话，客户端重连后从全量恢复；只有全进程出站驻留预算耗尽时不关连接，保留脏状态并在下轮从该会话起重试。

### 按组同步房间和队伍

需要把房间或队伍实体推送给同组成员时，在打开 `self_sync` 的基础上配置 `access.player.sync_groups`：

```yaml
access:
  player:
    self_sync: true
    sync_groups: [party_room]
```

`roost project sync` 会在实体包生成 `sync_group.go`，业务把其中的视图键改为 packer 识别的名称，在 handler 中调用 `SyncGroup.Join(roomID, playerID)` / `Leave` / `Disband`（在 Nest 事务内调用自动延迟到提交后生效，回滚不执行）。

- **框架自动处理**：成员断线期间保留组关系，重连首个周期补发房间全量；顶号随新 epoch 重发；房间实体卸载重载后自动重登；`Disband` 自动给成员发 remove；单个慢成员断开不影响同组其他成员。
- **业务负责**：成员增删时机、宽限期满调用 `Leave`、关房调用 `Disband` 后销毁实体，以及进程重启后在玩家重连 handler 中重新 `Join`（成员关系不持久化）。

自身视图与组视图共用同一条连接、推送号与会话，单帧可同时携带玩家和房间对象，客户端按 `syncNamespace` 和视图键分流，只需一个 `entitysync.Decoder`。完整接入示例见[派对房间手册](../genres/party-room.md)。未启用 `self_sync`、自行管理会话开关的进程可直接使用 `policy.Group`。

### 视野：空间视野与关系视野（`policy.Interest`）

`policy.Interest` 将多种可见来源归并为每个 `(玩家, 目标)` 的单一订阅。先区分三个 ID：

- **玩家 ID**：即 Manager 的会话 ID；
- **实体 ID**：被观察的目标；
- **视野 ID（`policy.ViewID`，`int64`）**：由业务自由分配（联盟号、阵营单位、眼位等）；`0` 保留给玩家主视野（`policy.MainView`），业务视野不可用 `0`。

#### 定义与管理视野

玩家与视野为多对多关系，视野分为两类：

| 视野类型 | 含义与同步层级 | 核心接口 |
| --- | --- | --- |
| **空间视野** | 视点 + `ObserverView{LOD, Radius}` + 可选跟随实体；层级按 `InterestConfig.BandLayer(level, band)` 决定（默认 0 档 default、n 档 `bandN`；额外块覆盖用 `BlockLayer`） | `DefineSpatialView(id, at, sight, follow)`、`MoveSpatialView`、`SetSpatialView`、`SetViewFollow` |
| **关系视野** | 显式维护的实体集合（联盟、队伍、好友、全阵营单位等）；使用定义时指定的单一层级 | `DefineRelationView(id, layer)`、`SetViewMembers(id, subjects)`、`AddViewMembers(id, subjects...)`、`RemoveViewMembers(id, subjects...)` |

挂接与移除接口：

- `AttachView(playerID, id)` / `DetachView(playerID, id)`：将视野挂接给玩家或解除挂接。
- `RemoveView(id)`：销毁视野并自动从全部玩家身上解除，之后该 ID 可复用。
- 诊断读取：`ViewPlayers`、`ViewMembers`、`ViewVisible`、`Seen(playerID)`。

典型组合：联盟创建一个共享关系视野并 `AttachView` 给全体成员，成员变动只需调用 `SetViewMembers` / `AddViewMembers` / `RemoveViewMembers`；MOBA 阵营视野为每个友方单位建跟随型空间视野并挂接给全阵营；RTS 为玩家挂接多个单位空间视野。

#### 多视野合并与视图白名单

只要任一挂接视野仍持有 `(玩家, 目标)`，订阅就保持不断；最后一个视野释放时才退订。

用 `dataengine.NewSyncViewSet` 声明每个层级的可见字段白名单：

```go
var playerViews, _ = dataengine.NewSyncViewSet(db.PlayerDaoSyncFields(),
    entity.NamedSyncView{Profile: entity.SyncProfile{Key: "near"}, Fields: []string{"Name", "Level", "PosX", "PosY", "HP"}},
    entity.NamedSyncView{Profile: entity.SyncProfile{Key: "far", LOD: 1}, Fields: []string{"Name", "PosX", "PosY"}, Priority: 1},
    entity.NamedSyncView{Profile: entity.SyncProfile{Key: "alliance"}, Fields: []string{"Name", "AllianceRank", "Power"}},
)
```

同一目标被多个视野同时看到时：若字段存在包含关系，仅订阅字段更全的那个视图；否则订阅它们的并集 `entity.UnionSyncProfiles(...)`（Key 按序用 `+` 拼接，如 `alliance+far@1`，`SyncViewSet.Lookup` 自动展开并集，因此业务视图 Key 不得含 `+` 或 `@`）。

> **安全提醒**：不配 `BandLayer` 时主视野 0 档默认使用全量同步视图，会导致附近玩家收到他人的私有字段。务必为主视野配置“他人可见”的视图，将全量保留给 `SelfLayer`。配置 `InterestConfig.ViewSets` 后，构造期会自动校验每类实体是否声明了所有用到的层级，并通过 `entity.MergeSyncViewPriorities` 同步生成 Manager 的 `ProfilePriorities`。

#### 主视野、跟随实体与调用时机

| 角色 | 入口 | 主视野与 self | 移动 | 退出 |
| --- | --- | --- | --- | --- |
| 玩家 | `Enter(playerID, entityID, at, view)` | 跟随 `entityID` + 钉住 self | `Move(entityID, to)`（只动镜头用 `MoveView`） | `Leave(playerID, entityID)` |
| 观战 / GM | `Watch(playerID, at, view)` | 自由镜头，无 self | `MoveView(playerID, to)` | `Unwatch(playerID)` |
| 怪物 / 掉落 | `Show(entityID, at)` | 无视野，仅被观察 | `Move(entityID, to)` | `Hide(entityID)` |

使用注意点：已 `Enter` 的玩家不能直接转 `Watch`（返回 `ErrInterestConfig`，需先 `Leave`）；`Leave` 会撤掉主视野、self 并解除全部挂接、将该实体移出关系视野（业务视野本身保留）；`Hide` 也会移出关系视野，重新 `Show` / `Move` 进空间后自动恢复 self 并补全量。空间视野不会看到自己跟随的实体（`SetViewFollow(id, 0)` 解除跟随并停在原地）。

**调用时机与顺序保证**：

- 视野定义、成员增删与挂接不走 Nest 提交门，参数当场校验并追加有序日志，不做 AOI 计算，可在业务线程中于**事务提交后**直接调用。
- 位置是 DAO 驱动的事实，`QueueMove` / `QueueSpatial` 走 Nest 提交门，提交确认后移动目标及跟随它的视野，回滚则不生效。
- 所有写入口共享单一登记短锁并按调用顺序追加日志，由唯一应用方依次执行，严格保证“先调用先生效”；被后续 `Leave`/`Enter` 或 `Hide`/`Show` 越过的旧未确认移动会因代际号变化自动作废。
- 被每 subject 订阅者上限（`MaxSubscribersPerSubject`，默认 1024）拒绝的 pair 进入等空位队列（有观察者 remove 后按 FIFO 补位），self 为钉住订阅不受此限。`Apply()` 会阻塞等待进行中的步骤，**切勿在 Nest 快池调用**。

#### 容量上限与超额降级

| 配置项 | 范围 | 默认值 | 超出处理 |
| --- | --- | --- | --- |
| `AOIConfig.MaxVisible` | 单空间视野 | `0`（不限） | 更近的新目标挤掉最远目标 |
| `MaxObserverBlocks` | 单空间视野块数 | `1024` | 构造失败（`ErrInterestBudget`） |
| `MaxViewsPerPlayer` | 单玩家总挂接视野数（含主视野与关系视野） | `ApplySync`: `9`；`ApplyAsync`: `64` | 返回 `ErrViewLimit`（`ApplySync` 配 > 9 构造失败） |
| `MaxPlayersPerView` | 单视野挂接玩家数 | `4096` | 返回 `ErrViewLimit` |
| `MaxSpatialViews` | 单个 Interest 经 `DefineSpatialView` 创建总数（不含主视野） | `8192` | 返回 `ErrSpatialViewLimit`（`RemoveView` 归还） |
| `MaxPlayerBlocks` | 单玩家全部空间视野块数上限 | `1024 × 64` | 构造期按 `worstObserverBlocks × MaxViewsPerPlayer` 核算 |
| `Limits.MaxObjects` | 单会话持有对象上限 | `100`（可按命名空间分池） | 触发超额降级（不关会话） |

超过 `Limits.MaxObjects` 时框架**不会断开会话**，而是由 Manager 暂缓放不下的新对象（钉住 self 始终优先）并通知 Interest 收紧该玩家空间视野上限、从最远目标退订腾位，拥挤散去后按 1s→32s 冷却退避逐步放宽。超额降级仅作兜底，仍应保证“各空间视野 `MaxVisible` 之和 + 关系视野与自身目标数 ≤ `MaxObjects`”。详见 [Entity Sync 生产契约](entity-sync.md#5-容量与超额降级)。

### 选择排队事实的应用模式（`ApplySync` vs `ApplyAsync`）

| 对比维度 | `ApplySync`（默认） | `ApplyAsync` |
| --- | --- | --- |
| 执行位置 | Manager Flush 的政策阶段分批执行并结算，单次耗时不超过半个同步周期，超预算时顺延到下轮（至少推进 1 单位），无额外线程 | 每个 Interest 独立应用线程持续分批应用，Flush 政策阶段只负责结算 |
| 可见时机 | 提交后下一次 Flush（重负载超预算时延后 1–2 周期） | 应用线程处理完之后的下一次 Flush（测试/停机用 `Manager.Drain`） |
| 每玩家视野上限 | 主视野 + 8 个额外视野（上限 `9`） | 默认 `64` |
| 适用玩法 | MMO、卡牌、放置、塔防、自走棋、轻视野 SLG（额外视野 ≤ 8） | RTS、状态同步 MOBA 阵营视野、大量眼位/召唤物（额外视野 > 8） |

两种模式语义完全等价（仅已提交事实生效、按调用顺序应用、内容与进出视野同帧发布、`Drain` 排空所有在途条目）。队列上限 `MaxQueuedFacts` 默认 `65536`（满时返回 `ErrInterestQueueFull`）。监控关注 `entitysync_interest_fact_backlog`、`entitysync_interest_apply_duration`、`entitysync_interest_settle_delay` 以及 `ApplySync` 专用的 `entitysync.interest.log_backlog` 与 `budget_stop.total`：若 `log_backlog` 持续非零，需减少视野数或切换 `ApplyAsync`。

本机 loopback 压测参考（1000 玩家、1 万实体、20 Hz、`periodic`）：每玩家 +4 额外视野时 `ApplySync` / `ApplyAsync` 的 Flush 均值分别为 15ms / 10ms；+8 时为 25–27ms / 17ms（约占半个 50ms 周期，这也是 `ApplySync` 上限取主视野 + 8 的实测依据）；+16 时 `ApplySync` 接近 50ms 开始丢 tick。

### 响应客户端缩放与 LOD 切换

每个空间视野拥有独立的 `ObserverView{LOD, Radius}`：

- `AOIConfig.LODs` 定义多层距离分档（不能与 `Bands` 同时配置），由 `InterestConfig.BandLayer(level, band)` 映射每层每档的 `SyncProfile`。
- 视野半径 `Radius` 允许范围为 `[MinViewRadius, MaxLeaveRadius − 滞回量]`，按 `ViewRadiusStep` 向下量化；离开半径 = 视野半径 + 滞回量。块预算启动期按 `MaxLeaveRadius` 统一核算，`MaxVisible` 不分层。
- 接入层收到客户端缩放请求后调用 `Interest.SetObserverView(playerID, ObserverView{LOD, Radius})`：非法 LOD 返回 `ErrObserverView`，服务端自动夹取量化防外挂拉大视野，受 `ViewChangeInterval`（默认 1s）限速（超频返回 `ErrObserverViewRate`），生效后按新层分档与多视野合并规则重评可见集。

示例——层 0 近景按距离分 `near`/`far`，层 1 拉远切换为只含位置与图标的 `strategic` 视图：

```go
interest, err := policy.NewInterest(policy.InterestConfig{
    Manager: manager,
    AOI: policy.AOIConfig{
        Bounds: worldBounds, BlockSize: 256, EnterRadius: 200, LeaveRadius: 240,
        MaxLeaveRadius: 1240, ViewRadiusStep: 200,
        LODs:           [][]int64{{80}, {}},
        MaxVisible:     96,
    },
    BandLayer: func(level, band int) entity.SyncProfile {
        if level == 1 {
            return entity.SyncProfile{Key: "strategic", LOD: 2}
        }
        if band == 0 {
            return entity.SyncProfile{Key: "near"}
        }
        return entity.SyncProfile{Key: "far", LOD: 1}
    },
    ViewSets: map[string]*entity.SyncViewSet{"unit": unitViews},
})
```

game-demo 通过 `scene_view`（10025）接入该能力，对应错误码：`scene_view_lod`（100022）、`scene_view_rate`（100023）、`scene_position`（100013）。

## 3. 同步节奏与 `on_change_batch_window` 合批窗口

Entity Sync 支持 `periodic`（按 `interval` 定期扫描合并变化）与 `on_change`（事务提交解锁并满足持久水位后唤醒发送，另有 `interval` 兜底）两种模式，并允许按实体类型分别指定节奏（如 Player/Monster 用 `on_change`，TerrainChunk 每秒 `periodic`，详见 [Entity Sync 生产契约](entity-sync.md#按实体类型设置同步节奏)）。

在 `on_change` 模式下，如果需要把短时间内的多次已提交更新合并到同一次 Flush 中处理以降低发包频率，可配置合批窗口 `on_change_batch_window`（代码对应 `entitysync.ManagerConfig.OnChangeBatchWindow`，**默认 `0`**，收到唤醒立即处理）：

```yaml
sync:
  entity:
    mode: on_change
    interval: 50ms
    on_change_batch_window: 5ms # 示例值，默认 0
```

核心规则与行为边界：

- **固定窗口不顺延**：发送循环收到首次唤醒时开始计时，窗口内的新通知不延长计时；若周期 `interval` 先到点则提前 Flush，持续写入不会饿死。
- **校验与优先级**：
  - 负值直接拒绝启动；
  - `periodic` 模式下配置非零窗口直接拒绝启动；
  - 配置文件显式写 `on_change_batch_window: 0` 会覆盖代码中设定的非零默认值；
  - `EntitySyncSetup.Configure` 最后执行，拥有最终覆盖权；启动日志会打印实际生效值。
- **不阻塞控制流与预算**：手动 `Flush`、`Drain` 以及 `Stop` 的最终 Flush 不等待窗口；`interval` 依然决定冷创建快照预算周期；handler 冻结次数、提交水位与可靠增量语义不变。
- **资源权衡**：窗口会拉长冻结数据的存活时间，请结合业务载荷实测峰值内存与端到端延迟。

## 4. 传输、背压与停机排空

状态同步的全量、增量和 remove 全部走可靠有序通道。`Push` 返回 `nil` 仅表示传输层准入成功；返回 `ErrRetryLater` 时保留脏状态等待下轮重试。

### 接入层与 Gate Dual 传输指引

三种玩家接入传输的行为差异决定了背压和弱网体验：

- **嵌入 TCP**：`PushSync*` / `PushLockstep*` 写入单连接有界出站队列；读太慢的连接直接关闭，不会拖慢同 tick 其他玩家。
- **独立 Gate**：经 Game 有序出站口与 NATS 转发到 Gate；Game 侧仅做本地准入，不随客户端物理链路放慢（见[网关设计](../networking/gateway.md)）。
- **独立 Gate 的玩家 Dual 入口**：客户端与 Gate 之间可选 TCP、KCP/UDP 或 Hybrid。Hybrid 可在可用的 TCP 上接管；双方协商 RM01 后，新路径及时到达原 Gate 也可保留原 Session、Binding 和在途请求。这只改变玩家连接，**不会**让 Game 经 NATS 获得客户端写出回执，也不会把现有的 MOBA 房间 KCP 直连测试变成 Gate Dual 的 5v5 端到端验收。见 [Gate Dual 传输设计与接入](../networking/gateway-dual-transport.md)。

全进程出站驻留预算（嵌入 TCP 与独立 Gate 各有一份）耗尽时推送被拒但不关连接，Sync 下轮从被拒会话继续重试。若 Manager 编码失败（如单实体超帧上限），框架会通过 `selfsync.DisconnectLostPlayer` 主动断开该玩家（计 `player.sync.session_lost_disconnect.total{reason}`），客户端重连后从新 epoch 全量恢复。遇到基线缺口或 epoch 切换，客户端必须等待全量恢复，禁止在错基线上继续 apply delta。

### 停机排空（`Manager.Drain`）排障

`Manager.Drain(ctx)` 循环 Flush 直到无待处理条目；遇到永久暂缓的条目（如持久水位卡住、策略事实无法应用）会持续等待直到 `ctx` 到期，并返回 `*entitysync.DrainStalledError`（同时计 `entitysync_drain_timeout_total` 与 `entitysync_drain_remaining_entries`）。

通过 `errors.As` 取出 `*entitysync.DrainStalledError` 可直接定位卡住原因：最多包含 8 条 `Stalls`（每条含 `Source`：`subject` / `snapshot` / `session` / `policy` / `interest`，以及 `Reason`：`commit_pending` / `durability_wait` / `prepare_failed` / `snapshot_budget` / `subscribe_refused` / `subscriber_room` / `policy_pending`、`Waited` 与 `Err`）。在 Interest 政策下，连续被拒 10 次的订阅不再阻挡 Drain（计 `entitysync_interest_retry_stalled_total`），等空位的超订阅上限 pair 仅在当前出现空位或可复用槽时阻挡 Drain。

## 5. 服务间总线（SyncBus）与流

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `syncbus.prefix` | `roost.sync` | 主题前缀 |
| `syncbus.stream` | 由前缀推导（如 `ROOST_SYNC`） | JetStream 流名；需复用既有流与 durable 游标时显式指定 |

**SyncBus 定位为可丢广播**：普通 NATS 至多一次；JetStream 默认最多投递 5 次，超过 `MaxDeliver` / `MaxAge` / `MaxBytes` 后终止投递（仅记 `nats.jetstream.terminal.total{reason="max_deliver"}` 与日志，不自动修复订阅方）。

需要最终一致的状态，业务必须建立 **“连续版本号检测缺口 + 周期对账 + 拉快照整体替换”** 的闭环（完整可运行示例见 [`framework/sync/syncbus/example_test.go`](../../framework/sync/syncbus/example_test.go) 的 `Example_reconcileAfterLoss`）：

```go
switch current := r.applied[msg.Key]; {
case msg.Version <= current:
    return nil // 旧消息或重投，直接忽略
case msg.Version > current+1:
    return r.resync(ctx, msg.Key) // 发现缺口：拉权威快照整体替换并推进 applied
}
r.values[msg.Key] += delta.Add
r.applied[msg.Key] = msg.Version
```

仅靠缺口检测无法发现末尾丢包或停机期间过期，因此还需在启动、重订、定时或收到终止告警时向权威拉取版本摘要补齐。若消息本身携带完整状态，则只需“版本更大才覆盖 + 周期对账”。

另外：`syncstream` 接收端分片碎片按 `AssemblyTTL` 仅在新多片到达时顺带清扫；`FileJournal` 直接并发 `Append` 支持合批，但单 `History.Record` 写锁串行。

## 6. Lockstep 帧同步

Lockstep 客户端上行命令为 `Input`、`Hash`、`Catchup`。`Match` 按当前会话映射席位（不信任客户端自报 seat），按帧汇集输入并广播 C7 帧，同时提供历史追帧与快照恢复。两人局 hash 不一致时判定为 `NoMajority`，框架不裁决谁作弊，由业务处置。

**单帧广播在建房时选，不在 Gate 或 KCP 上选。** 对需要单帧的玩法，在已有的建房配置上设置：

```go
cfg.RedundancyDepth = 1 // cfg 是该房间已有的 lockstep.MatchConfig
room, err := lockstep.NewMatch(cfg)
```

`1` 表示每次实时广播只带刚切出的帧；生成的 battle 示例仍用 `3`，即当前帧加最多两个前帧。不设置该字段时，框架也按 `3` 处理。这个参数不会按监听器自动切换，不改变其他房间，也不会把服务端的历史窗口缩成一帧。缺帧仍走原有追帧流程。使用嵌入式 Gate 的 `TCPSender` 时，`SendDatagram` 成功只表示实时帧已入队，不表示玩家已经应用，也不表示底层是不可靠 UDP。

### 历史保留窗口（`HistoryRetainFrames`）

`MatchConfig.HistoryRetainFrames` 控制内存保留的最近帧数（含最新帧），每次 `Tick` 末尾先发送本轮追帧页再滚动裁剪窗口外帧与 hash 报告（hash 报告按 64 帧步长裁剪）：

| 配置取值 | 行为与容量 |
| --- | --- |
| `0`（默认） | **`DefaultHistoryRetainFrames = 3600` 帧**（60Hz 下 60 秒、30Hz 下 120 秒）。按 10 席、每席每帧 8 字节估算约 **1.5 MB / 局**，内存占用不随对局时长增长。 |
| 正数（≥ 64） | 按“目标断线容忍秒数 × 逻辑帧率 + 余量”配置。不得小于 `MinHistoryRetainFrames`（`64`），否则 `NewMatch` 返回 `ErrMatchConfigInvalid`。 |
| `lockstep.RetainFullHistory`（`-1`） | 关闭自动裁剪，由宿主自行调用 `TrimHistory` / `TrimHashReports`；仅用于整局回放且不另行落盘的场景。 |

> `History.ReadRange` 与 `Replay` 返回只读视图，在下一次 Append 或裁剪后失效；需要长期保存回放请自行拷贝持久化。若在恢复取快照期间手动调用 `TrimHistory` 越过钉住点，导致已取回的恢复快照之后的帧已不在窗口内，受影响会话会记录失败次数与 `Tick` 错误，并按该次共享取回计一次 `lockstep.snapshot.failed.total{reason="invalid",transfer="recovery"}`（不按会话数重复计；后台下载不需要续帧，不受此影响）。

### 落后会话的恢复策略（追帧、`SnapshotProvider` 与自动模式）

客户端缺帧且冗余包补不上时统一上行 `OpCatchup(from)`（不提供“客户端强制请求快照”的命令以防放大攻击）。服务端依据 `MatchConfig.Recovery` 决定下发 C7 历史页、CA 快照分块还是 C9 失败通知：

| `Recovery` | 窗口内且未超阈值 | 窗口内但缺口 > `AutoCatchupMaxFrames` | 起点已被裁出窗口 |
| --- | --- | --- | --- |
| `RecoveryUnset`（零值） | 未配 `Snapshots.Provider` 等价于 `RecoveryCatchup`；已配等价于 `RecoveryAuto` | — | — |
| `RecoveryCatchup` | 追帧 | 追帧（忽略阈值） | 返回 `*CatchupUnservableError`，发 C9 reason 1（`history_trimmed`），客户端终止 |
| `RecoveryAuto` | 追帧 | 发快照（取不到时回退追帧） | 发快照 |
| `RecoverySnapshot` | 发快照（后接续帧） | 发快照 | 发快照 |

宿主也可主动调用 `Match.StartSnapshot(player)` / `SpectatorSnapshot(session)`（例如 `OnDesync` 判出离群者时强制拉回）。

#### `MatchConfig.Snapshots` 关键参数

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `Provider` | `nil` | 实现 `SnapshotProvider.Snapshot(ctx, SnapshotRequest) (Snapshot, error)`（或 `SnapshotProviderFunc`） |
| `AutoCatchupMaxFrames` | `0` | `RecoveryAuto` 转快照的缺口阈值（例如 60Hz 最多重算 10 秒取 `600`） |
| `MaxBytes` | `4 MiB` | 单快照大小上限（硬顶 `64 MiB`），超限发 C9 reason 3（`snapshot_too_large`）并终止 |
| `ChunkBytes` | `16 KiB` | 单分块载荷字节，加上头长须不超过可靠通道单条上限 |
| `BytesPerTick` | `64 KiB` | 适用于实现 `nettransport.ReliablePacer` 的随链路限速通道（`TCPSender`、KCP、QUIC） |
| `UnpacedBytesPerTick` | `16 KiB` | 适用于仅做准入的通道（独立 Gate `gate.Transport`），直接决定发送速率 |
| `FetchTimeout` | `2s` | 单次 `Provider` 调用超时 |
| `PinFrames` | `= HistoryRetainFrames` | 恢复期间历史最多额外钉住的帧数；超时发 C9 reason 4（`recovery_expired`）并终止 |

> 每批至少发 1 块，预算低于 `ChunkBytes` 时必须同步调小 `ChunkBytes`。

#### 编写 `SnapshotProvider` 与已提交门

- **并发与不可变**：Match 在独立 goroutine 调用 `Provider`（不阻塞 `Tick`，也不在 Nest worker 上），实现必须并发安全、响应 `ctx`，交出的 `Snapshot.Data` 不可再改（多恢复会话共享）。推荐房间 owner 每 `K` 帧发布一份不可变检查点到 `atomic.Pointer`，`Provider` 只读最新检查点，不在 `[MinFrame, MaxFrame]` 范围内返回 `ErrSnapshotUnavailable`（参考 [`example_snapshot_test.go`](../../framework/sync/lockstep/example_snapshot_test.go) 与 [MOBA 手册](../genres/moba.md)）。
- **状态校验**：推荐填写 `StateHash` / `HasStateHash`（与 `ReportHash` 算法一致），客户端装入快照后核对它，不符直接终止。
- **窗口与检查点间隔**：配置快照后，保留窗口仍须覆盖 `max(AutoCatchupMaxFrames, K + 取快照延迟帧数 + 余量)`，否则最新检查点可能早于 `MinFrame` 导致一直取不到快照。
- **已提交门（`CommittedFrame`）**：先切帧、权威提交后才广播的宿主必须配置 `CommittedFrame func() FrameID`，确保后台追帧页与快照 `MaxFrame` 都不越过已提交帧，检查点同样只在提交成功后发布。

#### 下发、客户端恢复与后台检查点下载

快照经 `CA 01` 分块可靠下发（首块带帧号、总长、状态 hash 与 SHA-256），传完后从 `Frame + 1` 续发 C7 追帧页，追上头部再恢复实时广播。恢复期间同一局至多一次取快照在途，单会话至多一批分块在途；断连（`Detach`）清空恢复状态，重连后从头重传（不续传）。失败计数共用 `CatchupMaxFailures`（默认 8），通知统一走 C9 v2（`C9 02 reason from start`：1 `history_trimmed`、2 `snapshot_unavailable`、3 `snapshot_too_large`、4 `recovery_expired`）。

- **客户端接入**：Go 使用 `FrameAssembler.Receive(packet)`，收到校验通过的 `Snapshot` 后恢复模拟并校验 hash，再调 `ResumeAfterSnapshot(snapshot.Frame)`（在此之前再投包返回 `ErrSnapshotNotApplied`）；C# 使用 `LockstepClient(..., restore, maxSnapshotBytes)`（详见 [client README](../../client/README.md)）。任一校验失败一律终止本场。
- **正常运行时后台下载检查点**：录像基线或预取状态切勿调用会暂停模拟的 `StartSnapshot`，改用 `StartSnapshotDownload(player)` / `SpectatorSnapshotDownload(session)` 并配置独立的 `SnapshotConfig.DownloadSender`（必须使用与实时/恢复不同的消息号，且实现 `ReliablePacer`）。客户端用独立的 `SnapshotReceiver`（C#/native 用第二个 assembler）接收，不触碰正在运行的模拟状态。真实 `StartCatchup`/`StartSnapshot` 会优先取消后台下载。

指标观察：`lockstep.snapshot.total{reason}`、`lockstep.snapshot.bytes.total{transfer}`、`lockstep.snapshot.failed.total{reason,transfer}`（`transfer` 区分 `recovery` 与 `download`；宿主手动 `TrimHistory` 越过钉住点使已取回的恢复快照失效时，按该次共享取回计一次 `reason="invalid",transfer="recovery"`，不按会话数重复计，后台下载不受影响）以及 `lockstep.catchup.unservable.total`。

### 按帧率与带宽核对窗口和预算

设逻辑帧率为 `R`、断线时长为 `D`、快照大小为 `S`、玩家可用下行带宽为 `B`（扣除 Sync/PB）：

- **只追帧（窗口需 ≥ `D × R` + 10s 余量）**：30Hz 下默认 3600 帧覆盖 120s，60s 断线绰绰有余；**60Hz 下默认 3600 帧刚好 60s 无余量**，若需支持 60s 断线，请设 `HistoryRetainFrames ≥ 4200`（约 1.8 MB/局）或配置 `SnapshotProvider`。
- **随链路限速通道（嵌入 TCP 或底层 `nettransport` KCP / QUIC）**：速率为 `min(BytesPerTick × R, B)`。256 KB/s 下 1 MiB / 4 MiB 快照约 4s / 16s 完成；16 MiB 快照约 66s（60Hz 下超过默认 60s 钉住窗口，需调大 `PinFrames ≥ 4800` 或压缩快照）。64 KB/s 下 4 MiB 快照约 66s（30Hz 实测恢复，60Hz 同样会超默认 `PinFrames`）。
- **独立 Gate（不随链路放慢）**：固定按 `UnpacedBytesPerTick × R` 发送（默认 16 KiB × 30Hz ≈ 480 KiB/s）。超出链路带宽过多会撑爆缓冲并触发 Gate 写期限断开（日志 `i/o timeout`，指标 `player_tcp_write_deadline_total`），陷入“断开—重连—从头重传”循环。独立 Gate 必须满足：`UnpacedBytesPerTick × R ≤ B / 2`（预算 < 16 KiB 时同步调小 `ChunkBytes`），且 `S / (UnpacedBytesPerTick × R) < PinFrames / R`。

### 嵌入 TCP 与独立 Gate 的通道接线

| 部署方式 | 实时通道（`SendDatagram`） | 可靠通道（`SendReliable`） | 关键特性 |
| --- | --- | --- | --- |
| **嵌入 TCP**（`lockstep.NewTCPSenderWithFlush`） | `PushLockstepSession`（仅准入，不拖累其他玩家） | `PushLockstepSessionWritten`（入队并等写出，实现 `ReliablePacer` 随链路降速）+ 尾块屏障 `FlushLockstepSessionWritten` | 等写出仅在后台 `launchSend` goroutine 进行，`Tick` 至多共等 `CatchupSendWait`（5ms）；若手工给同进程的 `TCPServer` 接入 Dual，实时与恢复分走独立 lane，快照末块经 `FlushReliable` 屏障后再切回实时帧 |
| **独立 Gate**（`wiring/gate.Transport`） | `GameIngress.PushBound`（仅准入） | `GameIngress.PushBound`（仅准入，**不实现 `ReliablePacer`**） | 即使玩家侧启用 Dual，Game 侧仍靠 `UnpacedBytesPerTick` 固定节流。需要按链路背压发送大快照时，选择嵌入 TCP 或直接接线的底层传输 |

> 原五参 `NewTCPSender` 仍可用于同一条有序 TCP/WebSocket 流。若实时与恢复分走两条 lane，必须接六参 `NewTCPSenderWithFlush(messageID, maxPayload, resolve, push, pushWritten, flushWritten)`，由实际的 `flushWritten` 确认快照尾块先到；切勿颠倒 `push` 与 `pushWritten`，否则要么实时广播被停读连接卡死，要么追帧失去链路背压。

## 7. 公共客户端协议（RS v2）

RS v2 包头固定 16 字节：`RS` 魔数、版本、`Flags`、`MsgID`、`Seq`、`PayloadSize`。

| `Flags` 位 | 含义 |
| --- | --- |
| `bit 0` | `push` 标记 |
| `bits 1..2` | 载荷类型：`0`=PB、`1`=Sync、`2`=Lockstep（`3` 拒绝） |
| 其余位 | 保留（置位即拒绝） |

Lockstep 上行 `flags=4`、推送 `flags=5`；`MsgID=0` 为心跳且不得携带业务类型标记。Go wire 与生成 TCP 共用同一套校验；C# 与 Unity 适配目前仅经过源码级测试，在 Unity/Godot/Unreal 真机上线前需自行验收（无原生 C++ Lockstep 独立客户端）。
