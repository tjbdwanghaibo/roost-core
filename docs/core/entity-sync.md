# Entity Sync 生产契约

Entity Sync 负责把服务端实体状态可靠推送给客户端。它提供两种发送模式：周期同步（`ModePeriodic`）和变化驱动（`ModeOnChange`，实体锁内冻结、解锁并确认提交后唤醒发送，另有 50ms 兜底），两者共用本文定义的全部生产契约。

正式部署通过 `NestOptionWithEntitySync`（或 `wiring/nest.NestSyncObserverProvider`）将 Manager 接入 Nest 提交流程，生成 DAO 的变更由框架自动收集，业务无须手动发包。

## 1. 四层架构与写入模型

Entity Sync 的职责分为四层，每层只依赖下一层：

| 层 | 包 | 职责 |
| --- | --- | --- |
| 内容层 | `framework/entity` | `SubjectSyncState`（版本、脏位、packer、CommitLSN、Namespace）与单次锁内 `PrepareViews` |
| 机制层 | `framework/sync/entitysync` | `Manager`（subject/session 注册、每 subject 订阅表、分帧、预算、held/ready、超额降级） |
| 组织层 | `framework/sync/entitysync/policy` | 可见性关系：`Interest`、`Group`、`Direct`，以及生命周期封装 `SelfView`、`GroupView` |
| 应用层 | 业务启动与接入层 | `Transport` 适配、会话生命周期、地图与业务规则 |

写入与脏追踪规则：

- 正式 Nest 接入自动消费生成实体的 `TakeEntitySyncChanges()`；给客户端的脏位与服务间同步脏位互相独立。
- 手写同步字段通过 `EntityBase.MarkSyncDirty` 标脏，在事务作用域内暂存，事务准入成功后生效。
- setter 只标脏不发包。packer 始终在 Entity mutex 内执行并返回不可变的 `FrozenSyncPayload`，返回后业务不得保留可变引用。
- Entity 只存状态内容，不保存 session、observer 或历史；订阅者表由 Manager 维护。

## 2. 会话、订阅与命名空间

### 会话生命周期

| 方法 | 语义 |
| --- | --- |
| `OpenSession(id)` | 打开可出帧会话（订阅前必须先打开） |
| `OpenHeldSession(id)` | 打开 **held** 会话：允许建立订阅，暂不出帧（消除登录应答前首帧竞态，如 demo 在 `enter_game` 开 held，`scene_ready` 时 Ready） |
| `ReadySession(id)` | 结束 held，下一帧起以新 epoch 下发 `FrameFull` |
| `HoldSession(id)` | 暂停正在收帧的会话并准备重启（重连、客户端重置或权限重算） |
| `CloseSession(id)` | 销毁会话并清除其在所有 subject 上的订阅，不欠任何帧 |

`ReadySession` 允许服务端恢复发帧，不会直接修改客户端对象表。客户端**应用新 epoch（代次）的第一帧 Full 时**才清除旧对象，再按实际收到的创建记录重建视图。仍有订阅但它指向已卸载、等待重载的实体时，这一帧可以晚于 Ready 后的下一次 Flush；在它到达前，客户端可能仍看到 held 期间已撤订的对象。

- 新 epoch 的全量使上一个 epoch 的全部对象失效，因此 held 期间或新全量发出前撤掉的订阅不欠 remove；
- 若全部订阅都已撤空且该会话 lifetime 曾交付过帧，Manager 会补发一帧不含对象的空 Full（`session.owesEmptyFull`），确保客户端清空旧对象；
- Manager 为每个会话 lifetime 维护 subject 反向索引，`Hold`/`Ready`/`Close` 仅遍历关联 subject；旧 Push 严格校验会话代际，不会污染重开后的新状态。

### 多来源订阅与 Profile 仲裁

`Manager.Subscribe` / `Unsubscribe` 使用默认来源；叠加多个政策时，每个政策持有独立的 `manager.NewSubscriptionSource()`：

- 同来源重复订阅幂等，切换 profile 覆盖该来源原值；不同来源独立计数，最后一个来源离开时若会话已持有或首次 create 在途则保留 remove 意图。
- 生效 profile 唯一确定：先按 `ProfilePriorities` 升序（未配时取 LOD），再按 `LOD`、`Key`、`SchemaVersion` 升序；只有生效 profile 改变时才补发全量。
- `Unregister` 表示实体退役，释放所有来源并在最后一个 remove 发出后遗忘该 subject。
- 权限、LOD、阵营视图用有限个 `SyncProfile` 表达，勿把 subscriber ID 塞进 Entity packer。

### 命名空间（`syncNamespace`）与分池上限

`EntitySyncBuilderParam.Namespace`（codegen 注解 `syncNamespace=`）随 subject 的每个组件下发，是客户端唯一的分流键（帧头 `StreamID` 恒为 `1`）。

> **`syncNamespace=` 校验规则**：写成首字母大写的裸标识符（形如未导包 Go 常量）会被 codegen 直接拒绝；必须写成带引号字符串、小写标识，或带包名的常量引用。

#### 按命名空间分池（`Namespaces`）

当某类对象数量大或全量重（如地形块）时，可在 `ManagerConfig.Namespaces` 按 `syncNamespace` 单独配置 `NamespaceLimits{MaxObjects, SnapshotBudget}`，避免挤占玩家与怪物：

- **独立计数**：列出的命名空间使用各自的 `MaxObjects`（必须为正），未列出的命名空间统一归入 `*` 池并沿用 `Limits.MaxObjects`；会话总对象引用表上限为 `Limits.MaxObjects + Σ NamespaceLimits.MaxObjects`（总和 ≤ 65535）。
- **独立快照预算**：各命名空间拥有独立冷创建预算通道（`snapshotLane`），互不占额度；`NamespaceLimits.SnapshotBudget` 零值表示该池不限快照（不继承 Manager 级预算）。
- **帧切分不变**：每帧对象数仍按 `Limits.MaxObjects` 切分，接收端（Go `frame.Limits`、C# `SyncFrame.Decode`）无须改帧上限；但若客户端显式限制了对象表总容量（如 C# `EntityViews.maxObjects`，默认 10000），该值必须 ≥ 所有命名空间上限之和，否则超容 create 会抛出 `InvalidDataException`。
- **game-demo 地形参考配置**（`demo/internal/service/game/terrain_sync.go.tmpl`）：玩家/怪物/场景/建筑共用默认池（**普通场景 `164`，分区场景 `100`**，不限快照）；`terrain` 命名空间独立上限 **`64`**，每会话每次 Flush 至多 **`4`** 个全量。

## 3. 同步节奏与 Flush 管道

### 按实体类型设置同步节奏

`ManagerConfig.TypeSchedules` 按 `SubjectSyncState.SubjectKind()`（即 EntityKind）配置同步节奏，同一命名空间内不同实体类型可混用不同节奏：

```go
entitysync.ManagerConfig{
    Mode:     entitysync.ModeOnChange,
    Interval: 50 * time.Millisecond, // 到期检查与兜底粒度
    TypeSchedules: map[uint32]entitysync.TypeSchedule{
        uint32(terrain_chunk.EntityKindTerrainChunk): {
            Mode: entitysync.ModePeriodic, Interval: time.Second,
        },
    },
}
```

规则与行为：

- 显式 `ModePeriodic` 要求 `Interval > 0`；显式 `ModeOnChange` 要求 `Interval == 0` 且 Manager 本身是 `ModeOnChange`。
- 正式接入必须使用 `NestOptionWithEntitySync` 或 `wiring/nest.NestSyncObserverProvider`（仅调用 `BindSyncProducer` 收不到提交捕获）；Nest 仅允许单个 EntitySync 观察者，重复装配报 `ErrEntitySyncObserverConflict`。
- 周期类型在提交时不冻结内容，从首次变脏计时，到期前常规 Flush 不发 live 增量；**但首次全量、恢复/换 profile 全量与 remove 不等周期**（通过 `PrepareSnapshotViews` 只对当前可交付的非 held 订阅捕获，且不清除待发脏变化）。注意：即时快照会推进内容版本，使下次周期捕获改发全量，新玩家频繁涌入编辑热点时需实测带宽。
- 周期调度无时间轮且非硬实时；积累 1 秒的大量变更可能触及 DAO 变化树预算而整树回退。`Drain` / `Stop` 跳过周期等待，但持久水位与发送预算照常生效。

### 一次 Flush 的执行阶段

1. **捕获与冻结复用**：遍历 pending subject 调用 `PrepareViews`，同一次捕获内每个不同 profile 只 pack 一次。`on_change` 下每个 subject 持有单个冻结槽（新冻结覆盖旧冻结）；若在途捕获提交使基线版本推进，Flush 校验基线不符后自动在锁内按新基线重捕，避免已有观察者误收全量或重放列表操作。
2. **单 tick 组件编码缓存**：同一 tick 内 `(subject, profile, full/delta)` 只编码一次，不跨 tick / 重试 / 版本复用。
3. **持久化门槛**：按 `CommitLSN` 守住整个 subject；任一捕获高于 `DurableWatermark()` 时整个 subject 本轮不发，保留脏位下轮重试。
4. **组帧与快照预算**：以完整实体包为最小分帧单位，单包超硬上限明确失败（Transport 可实现 `FrameSizeLimiter`）。`SnapshotBudget`（`MaxObjects` / `MaxBytes` / `PerSessionObjects`）仅限制冷创建与基线恢复快照，不限增量和 remove；单实体超软字节预算时允许独占一次额度保进度。
5. **推送与失败处理**：同 tick 内**先 remove 再 create**，满容替换不会误拒。每帧成功即推进会话时钟与 ObjectRef 表；失败按三类处理：
   - `ctx` 取消：中止本轮，保留重试，不罚会话；
   - `ErrRetryLater`（如进程出站驻留预算耗尽）：从被拒会话起中止推送，将受影响 subject 重新 pending，下轮从被拒会话轮转重试，不关会话；
   - 其他错误：触发 `loseSession` 关闭会话、清理订阅并回调 `SessionLost`。
6. **结算**：全部会话处理完毕后整批 `Commit`，普通捕获按代际清脏，即时快照保留脏位，退役且无订阅者的 subject 被清理。

### 异步传输背压与优雅停止

- `nettransport.AsyncTransportConfig` 提供全进程 `MaxResidentReliableBytes`（超限触发背压）和 `MaxReliableAge`（超时终止该会话发送并经 `OnError` 通知业务，业务必须将其接到会话关闭/重建流程，不可丢弃旧增量续发新增量）。
- `Stop(ctx)` 取消周期循环并执行末次 Flush；停止未完成前再次 `Start` 返回 `ErrManagerStopping`。`Close(ctx)` 超时后维持 closing 状态并允许再次调用完成清理；Transport 必须响应 `Push` 的 `ctx`，否则无法强制中断。

## 4. 政策选型与组同步（Groups）

| 政策（`entitysync/policy`） | 适用场景 |
| --- | --- |
| `Interest` | 空间视野（距离档 + LOD + 块覆盖）与关系视野（显式集合） |
| `Group` | subject 集合与成员全互见（会话由业务自行开关） |
| `Direct` | 显式一对一 `Bind` / `Unbind` |
| `SelfView` | 玩家自身视图（`access.player.self_sync`） |
| `GroupView` | 房间/队伍等组实体视图，与 `SelfView` 共享玩家会话（`access.player.sync_groups`） |

### 为什么组同步使用 `GroupView`（`wiring/selfsync.Groups`）

开启 `self_sync` 后，不能为房间另建 Manager 挂到 Nest（触发 `ErrEntitySyncObserverConflict` 且多出一套连接推送号和解码器），也不能把裸 `Group` 直接挂到 `self_sync` 的 Manager 上（会话生命周期归 `SelfView` 管理，断线重连后组订阅会被清理且业务拿不到重开时机）。

`GroupView` 挂载在同一个 Manager 上且政策阶段排在 `SelfView` 之后：

- `Join` / `Leave` / `Disband` / `EntityLoaded` 只在短锁下记录事实，可在快池安全调用（Nest 事务内经 `AfterCommit` 延迟生效，回滚不执行）；
- 政策阶段统一对齐：组实体在内存即 `Register`，在线成员自动 `SubscribeStamped`，离线或尚未建好会话的成员留在 waiting 列表每周期复查（开销与含离线成员组的成员数成正比）；
- 借助 `SubscriptionSourceHooks.Released` 和 `Resubmit`，断线重连、顶号（Hold/Ready）和组实体卸载重载全部自动恢复；`Disband` 退订全员并 `Unregister`；
- 组关系不持久化，进程重启后需在玩家重连 handler 中重新 `Join`。

客户端只需一个 `entitysync.Decoder`，按每条更新的 `Namespace` 与 `Profile.Key` 分流：

| 视图 | 命名空间 | 视图键 |
| --- | --- | --- |
| 自身视图 | Player 的 `syncNamespace` | `self` |
| 组视图 | 组实体的 `syncNamespace` | `GroupsConfig.Profile.Key`（必填） |

## 5. 容量与超额降级

### 默认容量上限

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `ManagerConfig.MaxSubjects` | **`65536`** | Manager 最大可注册 subject 数 |
| `ManagerConfig.MaxSessions` | **`65536`** | Manager 最大同时打开会话数 |
| `ManagerConfig.MaxSubscribersPerSubject` | **`1024`** | 单 subject 最大订阅者数（只拦新会话，同会话多来源合并；已退订未发 remove 仍占位；钉住订阅不受此限） |
| `Limits.MaxObjects` | **`100`** | 单会话可持有对象数（配了 `Namespaces` 时管未列出命名空间） |
| `ManagerConfig.Namespaces[ns].MaxObjects` | 无（必填正数） | 指定命名空间独立持有上限 |

### 超额降级机制

`Subscribe` 不会因 `Limits.MaxObjects` 拒绝；当某会话某池子的 `已持有 − 本轮 remove + 本轮新对象` 超过上限时，Manager 在捕获之后、组帧之前触发**超额降级**（`over_limit.go`），**不关闭会话**，而是有序缩减同步对象：

1. **新对象准入排序**：钉住订阅（`SubscribePinned`，如 `SelfView` 与 Interest 的 self）最优先 → `ProfilePriorities`（或 LOD）小的优先 → 实体 ID 小的优先。放不下的新对象进入“超额暂缓”（不捕获、不占快照预算、不阻挡 `Drain`），空位出现时按相同顺序恢复。
2. **已持有对象与钉住驱逐**：Manager 不主动驱逐普通已持有对象；仅当钉住订阅放不下时，在同一池内驱逐优先级最低（优先级最大、同级 ID 最大）的未钉住对象（同帧先 remove 再 create，并带 `Evicted=true` 通知政策）。若全池均为钉住对象，新钉住订阅报 `pinned_blocked`（配置错误，需调大上限）。
3. **政策反馈与收紧/放宽**：暂缓时通过 `SubscriptionSourceHooks.Deferred` 通知来源（持续暂缓约每 1 秒重通知一次）：
   - `Interest`（有距离）：依次优先收紧该玩家独享空间视野 → 主视野 → 共享空间视野的可见上限，从最远且无其他来源持有的目标开始退订，腾出位置给更近对象；冷却 1 秒后每档放宽 `max(1, MaxVisible/8)`，若再次触发则冷却翻倍（上限 32 秒），无压后撤除临时上限。
   - `Group` / `Direct` / `GroupView` / `AOICluster`（无距离或不接回馈）：不收紧，新对象等待自然空位。

超额降级只是兜底，生产仍应让各空间视野 `MaxVisible` 之和加上关系视野和自身目标数 ≤ `MaxObjects`。

### 健康检查、指标与会话丢失

- `CheckHealth()`：Manager 关闭或 subject/session 满时为 `Fail`；任一项达上限 80% 或 `OverLimitWaiting > 0` 时为 `Degraded`；其余 `OK`。
- 关键指标：`entitysync_frames_admitted_total`、`entitysync_sessions_lost_total`、`entitysync_durability_gate_deferred_total`、`entitysync_subscriber_limit_refused_total`、`entitysync_over_limit_deferred_total{namespace,reason}`、`entitysync_over_limit_waiting{namespace}`、`entitysync_interest_over_limit_total{action}`、`entitysync_interest_limited_views`。
- `SessionLost` 回调（不得阻塞或调用 Flush）收到 `*SessionLoss`，按 `LossReason(cause)` 分类：
  - `push_refused`：传输已断开玩家，接入层无须重复断开；
  - `too_large` / `encode_failed`：帧未交传输但会话已失，接入层需调用 `wiring/selfsync.DisconnectLostPlayer` 断开玩家让其重连（计 `player.sync.session_lost_disconnect.total{reason}`）。若根因持续存在（如单实体永久超帧上限）会导致反复断连重连，需结合告警修正数据。

## 6. 线格式（帧协议 v2 / 信封 v3）

实体同步全部走可靠通道（不使用 datagram 分片），线格式不承诺向旧版本兼容。

### 外层帧（`frame.ProtocolVersion = 2`）

魔数 `RF`、协议版本、帧类型各占 1–2 字节，其余整数一律使用最短 uvarint（非最短编码按损坏拒绝）。`Epoch` 在 Manager 内全局单调递增（每次 `OpenSession` / `HoldSession` 递增），客户端不得假设首帧 epoch 为 1。

| 段 | 字段 |
| --- | --- |
| 帧头（≤ `MaxHeaderBytes`） | `StreamID`（恒为 1）、`Epoch`、`Tick`、增量帧的 `Tick−BaseTick`、`SchemaVersion`、对象数 |
| 对象头（≤ `MaxObjectHeaderBytes`） | 操作（1 字节）、`Ref.ID`、`Ref.Generation`、`Archetype`（仅 create 携带）、组件数（remove 无） |
| 组件头（≤ `MaxComponentHeaderBytes`） | 操作、`TypeID`；set 另带 `SchemaVersion`、长度与载荷 |

### Subject 信封（`entitysync.WireVersion = 3`）

首字节为标志位（全量 / 带 mask / 带 reason）：

| 类型 | 字段 |
| --- | --- |
| 全量 | `SubjectID`、`Kind`、`Version`、`BaseVersion`、`[Mask]`、`[Reason]`、`Codec`、`LOD`、`Profile.SchemaVersion`、`Namespace`、视图键（`default` 编为空串）、载荷 |
| 增量 | `BaseVersion`、`Version−BaseVersion`（≥1）、`[Mask]`、`[Reason]`、载荷 |

增量信封省略了身份与视图元信息，依赖三条不变量：同一会话内 `ObjectRef` 与 subject 一一对应（换 subject 必先 remove 再全量 create）；每个对象逐一校验 `BaseVersion` 防乱序与丢帧；同一视图（命名空间 + 视图键）使用一致的 Codec。

**Codec 切换自动重同步**：Manager 按 `(session, subject)` 记录最近一次全量的基线 Codec。当某条非空增量的 Codec 与会话基线不一致时，不发送该增量，而是将该会话订阅转回待快照并在下一轮补发带新 Codec 的全量（`Reason = Resync`），计 `entitysync_codec_resyncs_total{namespace}`（正常应为 0）。

### 客户端解码与典型字节开销

增量信封不能独立解码，必须由每连接一份有状态的解码器维护对象基线：

| 语言 | 入口 |
| --- | --- |
| Go | `entitysync.Decoder.Decode(frameBytes)`（旧 epoch/tick 报 `ErrStaleFrame` 跳过；其他错误后只接受新全量） |
| C# | `SubjectUpdate.Decode(data, baseline)`（`EntityViews` 自动传递基线） |
| C++ | `roost::sync_receiver` |

DAO 同步 PB 的增量补丁同样省去 `entity_id`（见 [DAO 同步使用 Protobuf](dao-sync-protobuf.md)）。以 game-demo 主视野中单个角色移动一步仅改 `pos_x` 为例：帧头 10B + 对象头 4B + 组件头 4B + 信封 4B + DAO 补丁 8B = **30 字节**；同一帧每增加一个对象额外仅增 **20 字节**。

相关压测基准位于 `framework/sync/entitysync/benchmark_test.go` 与 `policy/benchmark_test.go`：

```sh
go test -run '^$' -bench . ./framework/sync/entitysync/...
```
