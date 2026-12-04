# DataEngine 持久化

进程意外退出后，已确认的游戏数据必须能完整找回。DataEngine 负责把业务对实体的修改转成可恢复的持久记录：先写入本机预写日志（WAL），再由 **Projector（投影器，即异步落库组件）** 异步写入 MongoDB。

使用 DataEngine 之前先建立一个核心认知：**WAL 落盘确认和 MongoDB 异步落库不是同一时刻。** 选择持久级别、排查“写入成功但库里还没看到”、规划停机排空与跨服迁档，都围绕这个分离展开。

```mermaid
flowchart LR
    H[Nest Handler<br/>调用 DAO setter 改字段] --> C[事务提交<br/>生成 CommitRecord]
    C --> W[本机 WAL<br/>按持久级别 fsync / 票据确认]
    W -. "strict / pipelined 确认返回" .-> R[回复调用方 / 触发 AfterCommit]
    W --> P[异步落库 Projector<br/>按实体冲突键并行分片]
    P --> M[(MongoDB<br/>条件版本 CAS 写入)]
    P --> O[事务性 Outbox]
    O --> E[JetStream 效果流 / Effect 消费者]
```

相关延伸：[递归增量持久化](dataengine-incremental.md)、[实现细节](../internals/03-dataengine.md)、[模块总目录](../README.md)、[CHANGELOG](../../CHANGELOG.md)。

## 1. 持久链路与包分工

一次持久化修改经过以下链路：

`DAO 变更 → Nest CommitRecord → nestwal.WAL → dataengine/engine.Projector（异步落库）→ MongoStore / MongoDB → Outbox`

三个包的职责清晰分离：

| 包 | 职责 |
| --- | --- |
| `framework/dataengine` | 定义持久化与库名映射契约 |
| `framework/dataengine/engine` | 实现 Assembly、Runtime、EntityRepository 与 Projector |
| `wiring/dataengine` | 装配依赖、加载配置与接入应用生命周期 |

> 旧的独立 `nestwal.Committer` 与旧 Runtime 已退役，不要再作为新代码入口。

一条 `CommitRecord` 原子准入本次事务的全部 mutation（数据变更）、effect（事务性事件）与 receipt（回执）。Entity Tracker 中供 Sync 使用的脏标记，与本事务的持久变更是两份独立数据，客户端同步确认不会影响待持久化的变更。

单条 mutation 表达 Put、Patch 或 Delete，携带目标版本与事务身份。一个实体可以拥有多个 DAO，多 DAO 属于正式的批量提交契约，业务代码不应假设一个实体只对应单个 Mongo 文档。

普通本地 DAO 的嵌套 struct / map / list 按 setter 路径增量持久化，写入 MongoDB 时生成 BSON `$set` / `$unset`；整字段替换的触发边界和事务隔离规则见[递归增量持久化](dataengine-incremental.md)。Remote 托管实体仍按完整 payload 提交。

## 2. WAL 格式、独占约束与恢复

WAL 仅支持 **codec 7** 格式。启动时若遇到旧版 codec 记录，框架会直接返回 `ErrUnsupportedRecordVersion` 并停止消费：checkpoint 不会推进，框架也不会自动删除数据来“修复”启动，旧格式数据需由对应的旧版本程序排空落库后再升级。

运行与恢复遵循四条基本约束：

1. **目录单进程独占**：每个 WAL 目录在打开时会加进程独占锁，第二个进程试图共用同一目录会直接启动失败。未显式配置 `dataengine.wal.dir` 时，默认路径为 `data/wal/<server_type>/<sid>`，同一台机器按不同服务类型或 `--sid` 启动多个实例天然隔离；显式写死目录时只应分配给单一进程。
2. **损坏区分处理**：启动恢复会把“崩溃导致的尾部截断”、“校验和失败”和“结构完整的损坏记录”区别对待，不静默丢弃未知中间段。
3. **前缀式确认**：Ack 与 checkpoint 永远只推进连续已确认的前缀，且推进前必须先满足 WAL 自身的同步刷盘要求。
4. **结果未知不覆盖**：一旦持久结果处于不确定状态，框架会终止安全写入（fail-stop）；即便后续某次重试表面成功，也不能覆盖“结果未知”这一结论。

三种持久级别在 WAL 层的语义如下：

| 持久级别 | WAL 确认语义 |
| --- | --- |
| `strict` | 持有实体锁期间等待本批 WAL `fsync` 完成；只保证进本机 WAL，不等 MongoDB 落库。 |
| `async` | 允许先返回并进入异步落库，但 WAL Ack 推进前仍保证对应记录已完成同步刷盘。 |
| `pipelined` | 记录入队后即释放实体锁，通过 LSN 票据在锁外确认 `fsync` 完成。 |

## 3. 异步落库（Projector）与幂等

在实体锁持有期间，刚入队的记录处于 held 状态，Projector 不会越过锁边界提前改写权威库；锁释放后按依赖顺序推进，同一实体的版本严格单调，不会倒序应用。

写入 MongoDB 时，框架结合条件版本（`_version == expected`）、事务身份、receipt 与 fence 共同判定重复或冲突，“数据库里的版本更高”永远不会被当作成功静默放过。

### 运行期改档与整档恢复

> **严禁在进程运行时直接修改 MongoDB 权威集合。** 常驻内存的实体是运行期权威，Projector 写入时严格校验 `_id` 与 `_version == expected`（`framework/dataengine/engine/mongo_store.go`）。

直接改库会引发两类后果：

- **只改业务字段、不动 `_version`**：版本号仍匹配，下一次异步落库会直接用内存状态覆盖你的手工改动，改动静默丢失。
- **连同 `_version` 一起改动（例如覆盖恢复旧备份）**：Projector 命中 `ErrProjectionConflict`，这是致命错误，进程立即被 fence 并停服；重启排空 WAL 时冲突依旧，进程无法拉起。

安全的操作方式：

- **在线改档**：编写业务的 GM handler，走普通 Nest `strict` 事务链路，并把操作者与原因记入业务日志或表。
- **整档恢复**：先停止持有该 `sid` 的进程，确认本机 WAL 已完全排空（如 game-demo 的 `cmd/sidmove wal-drained`），再写回 MongoDB 文档；进程重新启动后按库中版本冷加载继续服务。

框架本身不内置业务改档命令，仅提供两条与业务字段无关的单实体运维命令 `entity.kick` 和 `entity.unload`（见第 6 节[单实体运维命令](#单实体运维命令)）。

### 写入形态（Put / Patch / Delete）

| 变更类型 | MongoDB 写入方式 |
| --- | --- |
| Put（新建实体首笔提交、整文档写回） | 整文档替换。单条路径采用管道更新 `$replaceWith`，并用 `$literal` 包裹原样写入；批量路径采用 `ReplaceOne`。 |
| Patch（增量更新） | 仅对变更路径执行 `$set` / `$unset`。 |
| Delete（删档） | 写入带删除时间戳与事务 ID 的墓碑文档。 |

Put 的单条路径与批量路径落盘结果完全一致，且与 WAL 记录逐字段相等。以 `$` 开头的业务字符串（如玩家昵称、宠物名）经 `$literal` 保护原样保存，不会被 MongoDB 误解析为字段路径或聚合变量（若从 `v1.12.2`–`v1.31.1` 旧版本升级，旧版单条 Put 尚未包裹 `$literal`，请按 [CHANGELOG](../../CHANGELOG.md) 中的检测方法排查历史数据）。

### 并行投影

Projector 会把一轮回放读出的 WAL 记录按冲突键拆分为互不相干的分组，交由至多 `dataengine.projection.workers` 条通道并发写入 MongoDB（默认 32，设为 1 退化为全串行，上限 64）；单条通道内照常批量提交。

以下记录之间严格保持 WAL 顺序，不会被分到不同并发通道：

- 修改同一实体（同一文档 `_id`）的记录；
- 修改同一回执或协调文档的记录；
- 携带同一 effect 的记录。

带 effect 的记录默认按实体保序（`dataengine.projection.effect_order: entity`）：不同实体的 effect 可并行投影，进入 outbox 的先后顺序可能与 WAL 顺序不同。如果业务依赖“全部 effect 严格按全局 WAL 顺序暂存”，可将 `effect_order` 设为 `wal`，代价是所有带 effect 的记录收敛到同一条串行通道。

无论并发通道执行快慢，checkpoint 只确认连续成功的前缀；前缀之后已写入 MongoDB 的记录，会在下一轮或重启恢复时凭借事务标记幂等跳过。每轮最多读取 `batch_records × workers` 条记录，远端 MongoDB RTT 较高时并行投影收益最明显（实测见[性能报告](../performance/README.md)）。

### Checkpoint、重放与后台确认

Projector 在崩溃重启或窗口重放时可能重新处理同一条已提交记录，因此外部副作用必须依赖稳定身份去重。

WAL checkpoint 仅决定崩溃后从何处开始重放。Projector 按 `dataengine.projection.checkpoint_records`（默认 256 条）或 `checkpoint_interval`（默认 20ms）合并推进 checkpoint；带回执或 effect 的记录（如 Saga 原生步骤）与普通记录同样合并确认，仅单 mutation 快路记录保持逐条确认。调大 `checkpoint_interval` 可换取更高吞吐，但崩溃后的重放窗口与未确认记录额度也会相应拉长（重放本身依然幂等，事务标记会保持首次投影的 lease fence、回执与 effect 结果）。

effect 暂存进 outbox 后，Projector 会立刻唤醒 outbox 发布 worker；`dataengine.outbox.poll_interval`（默认 100ms）只是兜底轮询周期，不决定正常发布延迟。WAL backlog、磁盘与未确认年龄告警、outbox 硬容量上限各自独立判定，启用前需核对保留期，确保仍在重放窗口内的 receipt 和事务标记不会提前过期。

**后台 checkpoint（`dataengine.projection.background_checkpoint`，默认 `true`）** 允许在同一轮回放内把“已成功投影、可凭事务标记幂等重放”的连续前缀交给本轮唯一的后台写者刷盘，使 checkpoint 写入与下一单元 MongoDB 写入重叠，而不跨轮。开启后关键保证不变：

- `WAL.Ack` 仍是同步持久入口（先刷覆盖段，再写 checkpoint）；
- `max_unacked_records` 未确认额度只在 checkpoint 真正落盘成功后释放；
- 单 mutation 快路、只实现 `ProjectionStore` 的 Store、含快路的并行窗口、相邻并行窗口交界处以及每轮退出前，依然同步等待确认完成；
- 每轮回放返回前后台写者必定排空退出，ack 失败会直接回传本轮并中止后续投影；写 `false` 可回退到逐单元同步确认。

### 事务性 Effect 消费

effect 是事务性 outbox 的下游产物。消费方通过 `wiring/dataengine` 的 `SubscribeEffects` 订阅，效果流、主题前缀与回执库自动读取 DataEngine Mod 声明（`dataengine.effects.*`、`dataengine.database`）：

```go
SubscribeEffects(ctx, registry, EffectConsumer{Durable: ..., Topic: ...}, handler)
```

默认（`reliable`）投递语义为**至少一次投递、按 `EffectID` 至多一次生效**：handler 运行在 MongoDB 事务内，通过传入 `ctx` 执行的数据库写入与消费回执原子提交；同一 effect 重复送达时命中回执直接跳过。由于 MongoDB 驱动可能重试事务回调，事务之外的外部调用（如跨服发邮件）仍需拿 `EffectID` 做业务幂等键。

`reliable` 消费者对 handler 返回值的处理：

| 情况 | 处理行为 |
| --- | --- |
| 返回 `nil` | 写入消费回执并向 JetStream ack。 |
| 返回普通错误 | 不写回执，按退避（默认 250ms–30s）nak 重投，最多投递 `MaxDeliver` 次（默认 25000）。 |
| 达到 `MaxDeliver` 仍失败 | Broker 侧 Term 丢弃该消息，计 `nats.jetstream.terminal.total{reason="max_deliver"}`。 |
| 返回 `PoisonEffect(err)`、信封无法解码，或同一 `EffectID` 内容冲突 | 立即 Term 不再重投，记 ERROR 日志并计 `dataengine.effect_consumer.handled_total{result="poison"}`（非零需人工核对）。 |
| 超过 `AckWait`（默认 30s） | `ctx` 超时取消并触发 nak 重投。 |

`EffectConsumer` 关键配置项（回执 TTL 必须严格长于 `dataengine.effects.max_age`，否则拒绝订阅）：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `Durable` | 必填 | JetStream 持久消费者名，同服务多副本共享。 |
| `Topic` | 必填 | 生产方 `nest.Effect.Topic`（不含主题前缀）。 |
| `Inbox` | `_effect_inbox_<Durable>` | 回执集合，位于 `dataengine.database`。不同消费者勿共用同一集合以免互相去重。 |
| `AckWait` | `30s` | handler `ctx` 截止时间。 |
| `MaxDeliver` | `25000` | 最大投递次数，耗尽后 Term。 |
| `MaxAckPending` | `256` | 已接纳未结算上限；满载时回调背压等待，框架自动发 in-progress 防止误重投。 |
| `NakBackoffMin` / `Max` | `250ms` / `30s` | 失败重投退避区间。 |
| `ReceiptTTL` | `30d` | 必须长于 `dataengine.effects.max_age`。 |
| `Delivery` | `reliable` | 必须与生产方声明一致；`best_effort` 下不写回执、不重投，失败仅记日志与 `result="failed"`。 |
| `Order` | `entity` | 进程内顺序：`entity`（同 `Key` 保序）或 `none`（仅受 `Workers` 限制）。 |
| `Workers` | `dataengine.effect_consumer.workers`（默认 16） | 单进程并发 handler 数；1 表示串行，负数拒绝订阅。 |

#### 并发顺序与持久性分级

消费者内部按信封 `Key`（即生产方 `Emit<Topic>(key, ...)` 传入的键）决定串并：同 `Key` 严格按到达顺序逐条执行，不同 `Key` 并发执行，无 `Key` 不参与排序。因此应把需要保序的实体 ID（如玩家 ID、联盟 ID）填入 `Key`。需要全流全局有序时，只能把生产端设为 `dataengine.projection.effect_order: wal`。

effect 的持久性由生产方通过 `roost add effect -delivery`（即 `nest.Effect.Delivery`）声明：

| Delivery | 发送机制 | 投递保证 | 适用场景与开销 |
| --- | --- | --- | --- |
| `reliable`（默认） | 随事务进 WAL → Projector 事务暂存 outbox → JetStream → 消费方 inbox 去重。 | 至少一次投递，按 `EffectID` 至多一次生效。 | 核心跨模块可靠通知；每条约增加 5 条 Mongo 命令。 |
| `best_effort` | 不进 WAL / outbox / inbox；事务到达持久点后经 core NATS 向 `<subject_prefix>_best_effort.<topic>` 发一次。回滚、拒绝或结果未知均不发送。 | 至多一次（发出前崩溃、队列满、断连或消费出错都会丢）。 | 仅适用于丢失后有其他机制兜底的轻量通知。 |

`best_effort` 触发发送的“持久点”对应如下：`strict` 为 WAL fsync；带 Remote 写为 Remote 持久结论（与答复同时）；`pipelined` 为票据落盘；携带 `best_effort` effect 的 `async` 事务会自动升级为 `strict`（以 WAL fsync 为持久点）。

`dataengine.outbox.workers` 默认为 8（本机基准中 2 个 worker 在约 330 次/秒写入下开始积压，8 个可平滑跟上，实测见[性能报告](../performance/README.md)）。

### 核心配置一览

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `dataengine.projection.workers` | `32` | 并行投影通道数（1 = 串行，上限 64）。 |
| `dataengine.projection.effect_order` | `entity` | `entity` 或 `wal`，仅在 `workers > 1` 时生效。 |
| `dataengine.projection.batch_records` | `256` | 单通道每批记录数；单轮最多读取 `batch_records × workers` 条。 |
| `dataengine.projection.checkpoint_records` | `256` | 合并确认 checkpoint 的记录数阈值。 |
| `dataengine.projection.checkpoint_interval` | `20ms` | 合并确认 checkpoint 的时间间隔。 |
| `dataengine.projection.background_checkpoint` | `true` | 是否在单轮回放内由后台写者确认可重放前缀。 |
| `dataengine.projection.max_unacked_records` | `0`（不限） | 未投影 WAL 记录硬上限；触顶时新事务在 WAL 准入前被拒。 |
| `dataengine.outbox.workers` | `8` | Outbox 发布并发 worker 数。 |
| `dataengine.outbox.poll_interval` | `100ms` | Outbox 兜底轮询间隔。 |
| `dataengine.effect_consumer.workers` | `16` | `EffectConsumer.Workers` 缺省并发度。 |
| `dataengine.effects.max_age` | `168h` | 效果流保留时长（消费者 `ReceiptTTL` 须长于它）。 |
| `dataengine.effects.best_effort_queue` | `8192` | `best_effort` effect 进程内发送队列容量。 |

### 逻辑库名与物理库名映射

DAO 注解中的 `db=` 是**逻辑库名**（小写字母开头，仅含小写字母、数字与下划线，如 `db=main`）。`DocumentKey.Database`、WAL 记录与 Remote 提交里都只记录逻辑库名；实际访问的 MongoDB 物理库名由部署配置在启动时冻结成一张只读的 `dataengine.DatabaseMap`。

- **声明**：生成的 `db/gen_databases.go` 在 `init()` 中调用 `dataengine.DeclareDatabases` 登记所有逻辑库以及是否按 `sid` 分库。
- **配置来源**：支持配置项 `dataengine.databases`（逻辑名 → 物理名）和代码回调 `kitdataengine.WithDatabaseResolver` 两种入口，但同一逻辑库不能产生冲突值（否则在 Init 拒绝启动；注意 `--check-config` 和 doctor 无法提前运行代码回调）。两边都未配置时沿用逻辑名并打印启动告警（生成配置默认会把 `main` 映射到工程派生库名）。
- **库名前缀**：`mongo.database_prefix` 非空时，Mongo Mod 提供的共享客户端会在打开业务库时自动拼上 `<前缀>_`（按 `sid` 分库则为 `<前缀>_<库名>_<sid>`），系统库不加前缀。`--check-config` 与 Init 均会按加前缀后的完整库名核对 MongoDB 63 字节上限。
- **启动校验**：拒绝未声明的逻辑名、空物理名、非法字符、系统库（`admin` / `local` / `config`）、超 63 字节、或两个逻辑库映射到同一物理库（不区分大小写）。
- **唯一解析点**：全框架仅 `MongoStore.physicalDatabase` 与 `MongoCommitter.dataDB` 解析该映射表。未绑表访问带库名的 DAO 会返回 `dataengine.ErrDatabaseMapNotBound`。Remote 投影接线（`engine.Assemble` / `SetRemoteProjection`）会自动复用同一张表；业务代码请使用 `kitdataengine.DAOCollection` 或 `Databases(registry)`，切勿把逻辑名直接传给 `.Database()`（单测 `TestNoMongoDatabaseOpenedWithALogicalDAOName` 会拦截）。
- **修改映射或前缀**：WAL 只存逻辑名，上次启动的映射保存在 WAL 目录的 `databases.json` 中；存在未投影 WAL 时修改 `dataengine.databases` 会触发 `ErrDatabaseMappingChanged` 拒绝启动。此外，`databases.json` 不记录 `mongo.database_prefix`，改动前缀等价于切换数据库。两者都必须严格按 **停写 → 排空 WAL → 离线迁库 → 修改配置重启** 执行（步骤见[玩家迁移流程](../operations/player-migration.md)），并确保所有写入同一批文档的进程（含跨进程 Remote 写者）使用完全一致的映射。

## 4. 冷加载、建档与删档

`EntityRepository` 负责按聚合一致性视图加载实体：先校验全部持久 DAO 的完整性与当前 `schema` 版本（旧 schema 与未来 schema 均在生成的 `RestorePersisted` 解码前拒绝），再水合并发布到内存。框架不做自动 schema 迁移，持久结构变更请按[业务 schema 变更手册](../operations/schema-migration.md)停写后离线转换。

### 冷加载状态判定

| 持久 DAO 文档状态 | 冷加载结果 |
| --- | --- |
| 全部缺失 | 从未创建（not found） |
| 无活文档，仅含墓碑，其余缺失 | 已删档（deleted）；删档后新增的 DAO 不会使实体复活 |
| 活文档与墓碑混存 | 聚合损坏，返回 `ErrEntityAggregateCorrupt` |
| 至少一个活文档，其余缺失 | 为缺失 DAO 补上 builder 初值（版本 0、库中无文档），读路径不写库，下次持久提交整文档补齐 |

补空机制用于支持上线后给既有 kind 追加新 DAO。每次补空会打一条 WARN 并计 `dataengine.aggregate.dao_filled.total{kind,collection}`：如果是新增 DAO 后存量实体的首次加载，属于正常现象；除此之外出现则意味着丢写、误删或投影缺口，需要人工排查。Remote 托管实体部分缺失时会额外查 Remote 元数据墓碑，已删档不补空而是按损坏拒绝。

恢复 gate 未就绪前不会对外发布空实体；同一 ID 的并发冷加载会合并为单次 flight；发布后通过回调重新接入 Sync 等协作者。缓存仅用于加速，缓存未命中不代表权威库无数据。

### 新建实体何时落库

新建持久实体的首个提交会为它的每个 DAO 写入完整文档，无论是否改过字段：

| 创建入口 | 提交方式与注意点 |
| --- | --- |
| Nest handler 内 `Create` / `GetOrCreate`（含 `RunDetachedTransaction` / `RunIsolatedTransaction`） | 由该事务捕获；回滚则撤销发布、不落库。 |
| Nest 之外直接 `Create` / `GetOrCreate`（登录建号、Init 建 World、handler 外 Detached 事务） | 由 DataEngine 新建准入门补一笔 `strict` 事务并等待 WAL；在业务 worker 中调用直接报 `fctx.ErrBlockingInBusinessWorker`。 |
| memory 快路径 handler（`rollback=none`、`durability=memory`） | 无提交点，直接返回 `nest.ErrMemoryTransactionPersistentWrite`。 |
| Remote 托管 kind（Nest 之外新建） | 不经新建准入门，由首条声明它的 Remote 批次写齐。 |
| Remote 托管 kind（handler 内新建） | 必须是本消息声明的目标，否则返回 `nest.ErrDurableRemoteWriteUnsupported` 并整条回滚（见 [Remote Entity 生产协议](remote-entity.md)）。 |
| 无 DataEngine 的纯内存 / 单测进程 | 仅存在内存，重启后不保留。 |

新建落库与冷加载补空共用同一机制：事务首次登记某实体的 DAO 时，会把该实体所有处于版本 0 的 DAO 一并以整文档登记；每个 DAO 都落库之后，仅增量写入改动过的 DAO。

### 删档后的 ID 不可复用

`Destroy(deletePersisted=true)` 会留下墓碑（Remote 托管实体则物理删数据文档并在 `_remote_entity_meta` 留墓碑），墓碑保留删前字段、`_version`、`_deleted_at` 与 `_last_tx`（操作原因由业务审计自行记录）。冷加载严格区分“从未创建”与“已删档”：

| 状态 | 内部错误 | 客户端错误码 |
| --- | --- | --- |
| 从未创建 | `ErrAuthorityEntityNotFound` | `2` |
| 已删档 | `entity.ErrAuthorityEntityDeleted` / `ErrEntityAggregateDeleted` | `entity_deleted = 3` |

`GetOrCreate` 遇到已删档不会重建，发往该 ID 的 Nest 请求直接返回码 3。直接调用 `Create` 不做前置读库，因此**新建实体必须使用 id-gen 分配的新 ID**，切勿复用已删档或已存在的确定性 ID——否则版本号冲突会延迟到 Projector 异步落库时才暴露，导致进程 fail-stop。

## 5. 外部驱动与结果未知

Redis 或 MongoDB 写出后发生断连，并不意味着服务端未执行该命令。驱动只在能够确定命令未发出时重试，结果未知则直接交还调用方。`versionstore` 通过版本号、写令牌和墓碑表达 CAS 与去重，调用方仍须维护业务幂等键并保留“结果未知”状态，切忌对结果未知的写入做无条件无限重放。

## 6. 维护、MongoDB 部署与单实体运维

要确认数据已真正落入 MongoDB，请调用显式的 `Flush` 或等待投影接口（`WaitEntityProjection`），不要把 `strict` handler 返回成功等同于已进 MongoDB。跨机静态迁服只认已落库数据，本地 WAL 不可直接热搬到另一台机器（详见[玩家迁移流程](../operations/player-migration.md)）。

版本升级若涉及不兼容存储变更，统一执行：**停写排空 → 旧程序落库并备份 → 新程序以全新 WAL 目录启动**。做只读故障分析时使用 `cmd/walinspect` 或离线副本，不要对运行中的权威 WAL 目录做破坏性操作。

### 准备 MongoDB

DataEngine 对 MongoDB 有三条核心部署要求：

| 要求 | 原因与不满足的后果 |
| --- | --- |
| **MongoDB ≥ 5.0** | 代码特性依赖 4.4（驱动 4.2、`$replaceWith` 4.2、事务内隐式建集合 4.4、`hello` 命令 4.4.2+/5.0），且 4.4 已停止官方支持。 |
| **副本集**（单节点副本集即可） | 多 mutation、批量投影、回执/effect/Remote 写全部在 `snapshot` + `majority/journal` 事务中执行，单机不支持事务。务必保持 `mongo.require_replica_set: true`；强行改为 `false` 连单机会导致运行期投影持续失败重试。 |
| **`transactionLifetimeLimitSeconds=20`** | 被 `kill -9` 的进程遗留的事务在服务端默认 60s（最晚 90s）才回收锁，会超过 `dataengine.startup_timeout`（默认 60s）导致重启排空失败。设为 20s 后最晚 30s 回收，预留 30s 排空余量。 |

> **已验证环境边界**：框架的真实依赖测试仅在 MongoDB **7.0 与 8.0** 上运行过；5.0 / 6.0、分片集群（`mongos`）及兼容 API 的托管服务（如 AWS DocumentDB）未经过完整实测，上线前需在目标环境自行运行真实依赖测试。

配置 `transactionLifetimeLimitSeconds` 可写入 `mongod.conf` 的 `setParameter` 段，或通过启动参数 `--setParameter transactionLifetimeLimitSeconds=20` 传入。DataEngine 启动时仅经 `ValidateDeployment` 检查拓扑与会话支持，不探测版本与事务时限（Saga 参与方启动时会只读探测一次并告警，见 [Saga 契约参考](saga-reference.md)）。

#### 部署前用 mongocheck 检查

运维部署前可使用零依赖的只读工具 `cmd/mongocheck` 核对 MongoDB（无需 `mongosh`）：

```bash
# 有 Go 环境直接运行
ROOST_MONGO_URI='mongodb://<user>:<pass>@<host>:27017/?replicaSet=rs0&authSource=admin' \
  go run github.com/tjbdwanghaibo/roost-core/cmd/mongocheck

# 无 Go 环境时静态交叉编译后拷贝执行
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o mongocheck ./cmd/mongocheck
```

连接串仅通过环境变量（`-uri-env`，默认 `ROOST_MONGO_URI`；超时 `-timeout`，默认 `15s`）读取，输出与报错不打印凭据或主机名。工具仅发送 `hello`、`buildInfo`、`getParameter`、`serverStatus` 四个只读命令（后两项需 `clusterMonitor` 角色）。退出码：`0` 无 FAIL（允许 WARN），`1` 至少一项 FAIL，`2` 用法错误或连接失败。

| 检查项 | PASS | WARN | FAIL |
| --- | --- | --- | --- |
| `server-version` | ≥ 5.0 | 4.4.x 或无法解析 | < 4.4 或查询失败 |
| `feature-compatibility-version` | ≥ 5.0 且与服务端一致 | 4.4、与版本不一致或无权限读取 | < 4.4 |
| `topology` | 副本集（含 `setName`） | `mongos`（未在分片集群验证） | 单机（会输出转换步骤） |
| `logical-sessions` | 支持会话 | — | 不支持 |
| `transaction-lifetime-limit` | `= 20` | `< 20` 或无权限读取 | `> 20` |
| `storage-engine` | `wiredTiger` | 其他引擎或无法读取 | `persistent: false` |

#### 将单机转换为单节点副本集（保留原数据）

1. 在 `mongod.conf` 中添加 `replication.replSetName: rs0` 与 `setParameter.transactionLifetimeLimitSeconds: 20`（若开启认证，还需配置 `security.keyFile`）。
2. 重启 `mongod`。
3. 在 `mongosh` 中执行 `rs.initiate({_id: "rs0", members: [{_id: 0, host: "<应用可达主机名>:27017"}]})`（`host` 勿填 `localhost`，以免其他机器无法发现主节点）。
4. 应用连接串加上 `replicaSet=rs0`，并执行 `cmd/mongocheck` 复验。

### 单实体运维命令

框架自动注册两条经 ops `/admin/execute` 调用的运维命令（复用 `ops.admin_enabled`、admin token 与审计日志，仅作用于收到命令的进程）：

- `entity.kick`（所有含玩家接入的进程自带）
- `entity.unload`（所有装配 DataEngine 的进程自带）

```bash
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"entity.kick","payload":{"player_id":10001,"reason":"ticket 42"}}'
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"entity.unload","payload":{"player_id":10001,"timeout":"10s","reason":"ticket 42"}}'
```

| 命令 | 参数 | 作用与返回 |
| --- | --- | --- |
| `entity.kick` | `player_id`、`reason?` | 关闭该玩家在本进程的全部会话（走正常断连清理流程），返回 `closed`。不改数据、不卸载、不封禁。 |
| `entity.unload` | `entity_id` 或 `player_id` + `kind?`；`timeout?`（默认 5s，受 `ops.admin_timeout` 约束）、`reason?`、`force?` | 排空该实体在途投影后从内存卸载（不删库），返回 `entity_id`、`kind`、`resident`、`unloaded`、`drained`、`reloaded`。对 `lifetime=resident` 实体，不传 `force` 会报错 `entity.ErrEntityResident`；传 `force=true` 执行卸载并立即重载刷新（`reloaded=true`）。 |

`UnloadEntity`（`framework/dataengine/engine/entity_unload.go`）依次执行：业务池取实体锁并登记卸载屏障（期间新写入在 WAL 准入处收到可重试的 `ErrEntityUnloading` 并回滚）→ 等待屏障前在途投影全部落库 → 业务池卸载（`DestroyReasonMemoryUnload`）→ 撤销屏障。超时、并发卸载、非持久实体或 Remote 托管实体处于非稳定所有权状态时会安全失败并原样保留内存实体（返回 `ErrEntityUnloadBusy` / `ErrEntityUnloadTimeout` / `ErrEntityUnloadNotPersistent`）。

**使用边界**：

- 若玩家仍在线且存在 Sync 订阅，卸载后会立刻触发 `nest.unload_resync` 自动重载；要真正释放内存，先执行 `entity.kick`。
- **`entity.unload` 不能用来制造“在线改库窗口”**——任何访问（请求、定时器、Saga 步骤、订阅重载）都会立即把实体重新加载进内存。在线改档必须走 GM handler，整档恢复必须走停机离线流程。

### 交出实体写权（HandOffEntity）

单玩家换服等需要把实体写权从本进程移交给另一进程的场景，由业务在 I/O 池或独立 goroutine 调用 DataEngine Mod 的 `HandOffEntity`（实现在 `framework/dataengine/engine/entity_handoff.go`；在业务 worker 中调用会直接报 `fctx.ErrBlockingInBusinessWorker`）：

```go
handOff, err := mod.HandOffEntity(ctx, entityID)
// 交接给下一个写者；仅在交出放弃或实体迁回本进程后释放：
err = handOff.Release(ctx)
```

成功返回后，在调用 `Release` 或进程退出前，本进程保证：

1. 该实体所有已准入写入均已落库，且 **WAL checkpoint 已推进越过它们**（避免单 mutation 快路在下一个写者修改库后重放触发 fatal 投影冲突）；
2. 返回瞬间实体已从本进程内存卸载；
3. 此后写往该实体的事务（含新建/删除）在 WAL 准入处被直接拒绝，返回 `ErrEntityHandedOff`（非可重试，区别于交出进行中返回的 `ErrEntityUnloading`）。

`HandOffEntity` 与 `UnloadEntity` 关键差异：

| 对比项 | `UnloadEntity` | `HandOffEntity` |
| --- | --- | --- |
| 实体不在内存时 | 空操作 | 同样设立写屏障 |
| 等待条件 | 在途记录投影完成 | 投影完成 **且 checkpoint 覆盖** |
| 屏障生命周期 | 返回时撤销 | 持续到 `Release` 或进程退出 |
| 返回后的新写入 | 冷加载后正常写 | 拒绝（`ErrEntityHandedOff`） |
| Remote 托管实体 | 所有权稳定时支持 | 不支持（`ErrEntityHandOffUnsupported`，由 Remote 运行时交接） |

标准调用顺序与约束：

1. **先断连退订，再交出**：先关闭玩家会话、离开场景并退订 Sync（交出本身不拦截只读加载，残留订阅会把实体重载为只读陈旧副本）。
2. **参数必须为完整 Entity ID**（只传唯一号返回 `entity.ErrInvalidEntityID`）；失败返回 `nil` 且已撤销屏障，调用方可安全重试或放弃；对已交出实体重复调用幂等（`AlreadyHandedOff=true`）。
3. **交出成功后再改绑**：例如向 account 提交目标服改绑。
4. **谨慎调用 `Release`**：实体迁走不再返回时**不要**调 `Release`，保持内存屏障至进程退出；仅当换服回滚或实体迁回本服时调用 `Release`（它会先卸载可能过时的内存副本再撤屏障）。
5. **屏障不持久化**：重启后内存屏障消失，进程能否重新接管该实体由外部权威（如 account 绑定）在准入层判定。

相关指标（`dataengine.entity_handoff.*`）见[可观测性参考](../operations/observability.md)。
