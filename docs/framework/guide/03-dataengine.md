# DataEngine 持久化

进程突然退出后，已经确认过的游戏数据要能找回来。DataEngine 负责这件事：它把业务对实体的修改变成可恢复的持久记录，先写本机 WAL，再投影进 MongoDB。

用它之前先记住一点：WAL 确认和数据库落库不是同一时刻。选持久策略、排查“数据去哪了”，都从这一点出发。

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/03-dataengine.md)，各模块入口在[模块总目录](../README.md)，版本变化看 [CHANGELOG](../../../CHANGELOG.md)。

## 1. 持久链路

一次持久修改走这条链路：

DAO 变更 → Nest `CommitRecord` → `nestwal.WAL` → `dataengine/engine.Projector` → Store / Mongo → outbox

各包的分工：

| 包 | 职责 |
| --- | --- |
| `dataengine` | 定义契约 |
| `dataengine/engine` | 实现 Assembly、Runtime、Repository 和投影 |
| `wiring/dataengine` | 装配依赖、配置与生命周期 |

旧的独立 `nestwal.Committer` / Runtime 不是现行入口，不要再用。

一条 `CommitRecord` 原子准入本事务的 mutation、effect 与 receipt。Tracker 里给 Sync 用的脏状态和本事务的持久变更是两份数据。

Mutation 表达 Put、Patch、Delete，带版本和事务身份。一个实体可以有多个 DAO，多 DAO 是正式的批量契约。写代码时不要假定一个实体只对应一个文档。

普通 DAO 的嵌套 struct / map / list 按 setter 路径增量持久化，写进 Mongo 时用 BSON `$set` / `$unset`。完整替换的边界和事务独立性见[递归增量持久化](../DATAENGINE-INCREMENTAL-PERSISTENCE.md)。Remote 托管实体仍按完整 payload 提交。

## 2. WAL 格式与恢复

WAL 只支持 codec 7。遇到旧 codec 会报 `ErrUnsupportedRecordVersion`。这种记录不会被消费，checkpoint 不会推进，框架也不会删数据来让启动“修好”。

WAL 目录由一个进程独占。尾部截断、校验失败和完整的坏记录分开处理。Ack 和 checkpoint 只推进连续可确认的前缀，推进前先满足 WAL 的同步要求。

三种持久级别在 WAL 上的含义：

| 级别 | 含义 |
| --- | --- |
| `strict` | 等 WAL fsync。它不等 Mongo 提交。 |
| `async` | 允许先投影，但 Ack 之前仍要保证对应的 WAL 已同步。 |
| `pipelined` | 用 LSN 票据确认 fsync。 |

持久结果未知时，框架终止安全写入。之后某次重试成功，也不能用来覆盖“结果未知”这个结论。

## 3. 投影与幂等

记录在实体锁持有期间处于 held 状态，投影器不会越过这道边界去改权威数据。解锁后按依赖推进，同一实体的版本不会倒序。

Mongo 用条件版本、事务身份、receipt 和 fence 判定重复与冲突。“数据库里的版本更高”不会被无条件当成成功。

### 运行期改档与整档恢复

**警告：进程运行时不要直接改权威集合。** 加载着的实体以内存为权威，投影按 `_id` + `_version == expected` 条件写（`MongoStore`，`framework/dataengine/engine/mongo_store.go`）。直接改 Mongo 文档会出两种事：

- 只改字段、不动 `_version`：版本仍然匹配，下一次投影按内存状态覆盖你的改动，改动静默丢失。
- 改了 `_version`（例如恢复旧备份）：投影报 `ErrProjectionConflict`，这是 fatal，进程被 fence。重启时启动投影恢复仍然冲突，进程起不来。

正确做法：

- 在线改档：写成业务的 GM handler。它是一条普通 Nest 消息，走正式提交链路。
- 整档恢复：先停掉该 sid 的进程，确认 WAL 已排空（game-demo 的 `cmd/sidmove wal-drained`），再写回文档。启动后冷加载会以库里的版本继续。

框架只提供两条与业务字段无关的运维命令：`entity.kick` 和 `entity.unload`，见第 6 节[单实体运维命令](#单实体运维命令)。改档与恢复不进框架。

### 投影的写法

| 变更 | 写法 |
| --- | --- |
| Put（新建实体的首个提交、整文档写回） | 整文档替换。单条路径用管道更新 `$replaceWith`，文档包在 `$literal` 里原样写入；批量路径用 `ReplaceOne`。 |
| Patch | 只 `$set` / `$unset` 自己的键。 |
| 删档 | 写墓碑。 |

Put 的两条路径存下的文档必须相同，并且等于 WAL 里的那份。以 `$` 开头的业务字符串（玩家名、宠物名）也照原样保存，不会被当成字段路径或变量。实现和不变量见[实现篇](../impl/03-dataengine.md)“必须保持的契约”第 10 条。

### 并行投影

投影器把一轮回放的记录按冲突键分成互不相干的组，分给至多 `dataengine.projection.workers` 条通道同时写 Mongo。缺省 32 条，1 表示串行。每条通道内照常合批。

下面这些记录之间仍按 WAL 顺序投影：

- 写同一实体（同一文档 `_id`）的记录。
- 写同一回执或协调文档的记录。
- 带同一 effect 的记录。

带 effect 的记录缺省按实体有序。不相干实体的带 effect 记录会并行投影，它们进 outbox 的先后可能与 WAL 不同。如果进程需要“全部带 effect 的记录按 WAL 顺序暂存”，设 `dataengine.projection.effect_order: wal`。这时全部带 effect 的记录走同一条串行通道。仓内消费者的核对见[实现篇](../impl/03-dataengine.md)“effect 顺序范围”。

checkpoint 只确认连续成功的前缀。前缀之后已经写入的记录，会在下一轮或重启后靠事务标记幂等重放。

一轮最多读 `batch_records × workers` 条记录，每条通道仍是满批。并行提高的是同一时刻在途的 Mongo 调用数，Mongo 在远端、RTT 大时收益最大。实测见[性能报告](../../performance/PROJECTOR-ENTITY-PARALLEL-20261027.md)。

### checkpoint 与重放

投影器可能重放同一条已提交记录，所以外部副作用必须用稳定身份去重。

WAL checkpoint 只决定崩溃后从哪里重放。投影器按条数或间隔合并确认，由 `dataengine.projection.checkpoint_records` 和 `checkpoint_interval` 控制，缺省 256 条或 20 ms。带回执或 effect 的记录（saga 原生步骤）和普通记录一样合并确认。只有单 mutation 快路记录仍逐条确认。

需要更高吞吐时可以调大 `checkpoint_interval`。代价是崩溃后的重放窗口和未确认额度变长。重放仍然幂等：这段已投影的记录由事务标记判定为已应用，lease fence、回执和 effect 都保持首次投影的结果。

effect 暂存进 outbox 后，投影器立即唤醒 outbox 发布。`dataengine.outbox.poll_interval`（缺省 100ms）只是兜底轮询，不决定 effect 的发布延迟。

WAL backlog、磁盘与年龄健康阈值、outbox 硬容量是分开处理的，超限后的反应各不相同，不会一律直接 fail-stop。启用前核对容量与保留期。仍有重放可能时，receipt 和事务标记不能提前过期。

### 后台 checkpoint

`dataengine.projection.background_checkpoint` 缺省打开，写 `false` 回到逐单元同步确认。

打开时，一轮回放内“已成功投影、靠事务标记可以幂等重放”的连续前缀交给这一轮唯一的后台写者去确认。投影不等 checkpoint 落盘，直接继续下一单元。写者只保留最新的待确认前缀。

打开后这些行为不变：

- `WAL.Ack` 仍是同步持久入口：先刷覆盖段，再写 checkpoint。
- 未确认额度（`max_unacked_records` 的账本）只在 checkpoint 持久成功后释放。已投影不等于已确认。
- 以下情况仍等真实确认：单 mutation 快路、只实现 `ProjectionStore` 的 Store、含快路的并行窗口、下一个并行窗口开始前、每轮退出前。
- 一轮回放返回前，写者已经排空退出。`Flush`、交出实体、`Shutdown` 和下一轮都不需要知道它。
- ack 失败会回传给这一轮回放，并停止后续投影。

它只在一轮回放内让 checkpoint 和 Mongo 写重叠，不跨轮。实现见[实现篇](../impl/03-dataengine.md)“必须保持的契约”第 7 条。

### 消费 effect

effect 是事务性 outbox 的产物。消费端用 `wiring/dataengine` 的 `SubscribeEffects`：

```go
SubscribeEffects(ctx, registry, EffectConsumer{Durable: ..., Topic: ...}, handler)
```

效果流、主题前缀和回执库按 DataEngine Mod 的声明（`dataengine.effects.*`、`dataengine.database`）取，消费方不用再写一份。

投递语义是至少一次投递、按 EffectID 至多一次生效：

- handler 在 Mongo 事务里运行。经传入 ctx 的 Mongo 写和回执原子提交。同一 effect 再次到达时，读到回执就跳过。
- Mongo 驱动可能重跑事务回调。事务外的副作用（例如调用别的服务）要按 EffectID 做幂等。demo 的升级邮件把 EffectID 当作 mail 的 RequestID。

`reliable` 消费者对 handler 结果的处理：

| 情况 | 处理 |
| --- | --- |
| 成功 | 写回执，确认。 |
| 返回普通错误 | 不写回执，按退避 nak 重投（缺省 250ms 到 30s），最多投递 `MaxDeliver` 次（缺省 25000）。 |
| 重投到 `MaxDeliver` 仍失败 | broker 侧 Term，计 `nats.jetstream.terminal.total{reason="max_deliver"}`，这个 effect 丢弃。 |
| 返回 `PoisonEffect(err)`、信封解不开，或同一 EffectID 内容不同 | 直接 Term，不重投。记 ERROR 日志并计 `dataengine.effect_consumer.handled_total{result="poison"}`。这个计数非零要人核对。 |
| handler 超过 `AckWait`（缺省 30s） | ctx 到截止时间被取消，nak。 |

回执 TTL（缺省 30 天）必须长于 `dataengine.effects.max_age`，否则拒绝订阅。

`EffectConsumer` 的字段：

| 字段 | 缺省 | 说明 |
| --- | --- | --- |
| `Durable` | 必填 | JetStream 持久消费者名。同一服务的全部副本共用，每个 effect 投给其中一个。 |
| `Topic` | 必填 | 生产方 `nest.Effect.Topic`，不带主题前缀。 |
| `Inbox` | `_effect_inbox_<Durable>` | 回执集合，在 `dataengine.database` 库里。两个消费者共用一个集合会按 EffectID 互相去重，所以缺省每个 durable 一个。 |
| `AckWait` | 30s | handler ctx 的截止时间。 |
| `MaxDeliver` | 25000 | 耗尽后 broker 侧 Term。 |
| `MaxAckPending` | 256 | 已接纳、还没结算的 effect 上限。 |
| `NakBackoffMin` / `NakBackoffMax` | 250ms / 30s | 出错重投的退避范围。 |
| `ReceiptTTL` | 30 天 | 必须长于 `dataengine.effects.max_age`。 |
| `Delivery` | `reliable` | 必须与生产方声明的相同，见下面“effect 的持久性”。`best_effort` 时 `Inbox`、`MaxDeliver`、`NakBackoff*`、`ReceiptTTL` 不起作用，handler 出错只记日志并计 `dataengine.effect_consumer.handled_total{result="failed"}`，不重投。 |
| `Order` | `entity` | 进程内处理顺序，`entity` 或 `none`。 |
| `Workers` | `dataengine.effect_consumer.workers`（缺省 16） | 本进程同时在跑的 handler 数，负数拒绝订阅。 |

### effect 消费者的并发与顺序

一个进程里同时跑至多 `EffectConsumer.Workers` 个 handler。1 表示在回调里逐条处理。

顺序按信封的 `Key` 决定。`Key` 来自生产方的 `nest.Effect.Key`，也就是生成的 `Emit<Topic>(key, …)` 里的 key：

- `Key` 相同的 effect，在本进程按到达顺序逐条处理。
- `Key` 不同的 effect 并发处理。
- 没有 `Key` 的 effect 不和任何 effect 排序。

所以 `Key` 要选“需要保持顺序的那个实体”，例如玩家 ID、联盟 ID。同一进程里不同实体的处理先后不跟流的顺序一致。共享 durable 的多个实例之间本来就没有顺序。

已接纳未结算的 effect 不超过 `MaxAckPending`。满了以后回调会等一条结算，这是背压，期间既不确认也不 nak。排队期间框架自动发 in-progress，broker 不会把排队中的 effect 重投给别的实例。契约见[实现篇](../impl/03-dataengine.md)“effect 消费者进程内并发”。

### effect 的持久性

持久性由生产方在 `nest.Effect.Delivery` 声明。生成的 effect 文件里有一个 `Delivery<Topic>` 常量，用 `roost add effect -delivery` 指定。

| Delivery | 怎么发 | 保证 | 代价与用途 |
| --- | --- | --- | --- |
| `reliable`（缺省） | 上面的事务性 outbox：进 WAL 记录，投影事务暂存，消费方 inbox 去重。 | 至少一次投递，按 EffectID 至多一次生效。 | 每条约多 5 条 Mongo 命令。 |
| `best_effort` | 不进 WAL 记录，没有 outbox 和 inbox。这次写到达持久点之后，经 core NATS 发一次，主题 `<subject_prefix>_best_effort.<topic>`。回滚、被拒、结果未知都不发。 | 至多一次。 | 只给“丢了有别处补”的通知用。 |

best_effort 的“持久点”按持久级别算：

| 持久级别 | 持久点 |
| --- | --- |
| strict | WAL fsync |
| 带 Remote 写 | Remote 的持久结论，与答复调用方同一时刻 |
| pipelined | 票据持久 |
| async | 带 best_effort effect 的 async 事务升为 strict，持久点是 WAL fsync |

消费顺序由消费者选。`EffectConsumer.Order` 为 `entity`（缺省）时同 `Key` 有序；为 `none` 时不按 `Key` 排队，只受 `Workers` 上限。需要全局顺序只有一个办法：生产端设 `dataengine.projection.effect_order: wal`。契约见[实现篇](../impl/03-dataengine.md)“effect 持久性（reliable / best_effort）与消费顺序（entity / none）”。

### outbox 发布并发

`dataengine.outbox.workers` 缺省 8。每个 worker 一批认领、发布、确认。本机测试中 2 个 worker 在约 330 次/秒的写入下开始积压，8 个能跟上，但会多占 Mongo。数据见 [alliance-join-1000 基准](../../performance/benchmarks/alliance-join-1000-20261105/README.md)。

### 相关配置

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `dataengine.projection.workers` | 32 | 并行投影通道数，1 = 串行（含 Remote 记录），上限 64。 |
| `dataengine.projection.effect_order` | `entity` | `entity` 或 `wal`，只在 workers > 1 时起作用。 |
| `dataengine.projection.batch_records` | 256 | 每条通道一批的记录数；一轮最多读 `batch_records × workers` 条。 |
| `dataengine.projection.checkpoint_records` | 256 | 合并确认的条数。 |
| `dataengine.projection.checkpoint_interval` | 20ms | 合并确认的间隔。 |
| `dataengine.projection.background_checkpoint` | `true` | 后台写者确认 checkpoint；`false` 回到逐单元同步确认。 |
| `dataengine.projection.max_unacked_records` | 0（不限） | 未投影 WAL 记录数的硬上限，到上限时新的 Nest 提交在 WAL 准入前被拒。 |
| `dataengine.outbox.workers` | 8 | outbox 发布 worker 数。 |
| `dataengine.outbox.poll_interval` | 100ms | outbox 兜底轮询间隔。 |
| `dataengine.effect_consumer.workers` | 16 | `EffectConsumer.Workers` 不写时的取值。 |
| `dataengine.effects.max_age` | 168h | 效果流保留期；effect 消费者的回执 TTL 必须长于它。 |
| `dataengine.effects.best_effort_queue` | 8192 | best_effort effect 的进程内发送队列容量。 |

### 逻辑库名与物理库名

DAO 标记里的 `db=` 是**逻辑库名**。它以小写字母开头，只含小写字母、数字和下划线，骨架写 `db=main`。`DocumentKey.Database`、WAL 记录和 Remote 提交里的库名都是逻辑库名。

Mongo 里的物理库名只由部署决定。启动时合成一张冻结的表 `dataengine.DatabaseMap`，之后只查表，不再计算。

#### 声明逻辑库

生成的 `db/gen_databases.go` 给每个逻辑库一个常量，例如 `DatabaseMain = "main"`，各 DAO 的 `<Dao>DBName` 引用它。它在 `init` 里调用 `dataengine.DeclareDatabases` 登记，是否有 DAO 按 sid 分库也一起登记。

#### 配置物理库名

有两个入口：

| 入口 | 用法 |
| --- | --- |
| 配置 `dataengine.databases` | 逻辑名 → 物理名。和其他配置一样经过声明、`--check-config` 与 doctor 的同一份规则。 |
| 代码回调 `kitdataengine.WithDatabaseResolver(func(logical string) (string, error))` | DataEngine Mod Init 时，对代码声明的每个逻辑库各调用一次。 |

同一逻辑库只能有一个来源：

- 配置没写的逻辑库，取回调返回的非空物理名。
- 配置写了的逻辑库，回调返回空串（沿用配置）或相同的值都可以。返回不同的非空值会拒绝启动，报错里点名逻辑库和两个值。
- 两边都没有时，物理名就是逻辑名本身，启动日志会告警。生成配置总是写 `main: <工程名派生的库>`，新工程不会落到名为 `main` 的库。

#### 库名前缀

映射表和 `dataengine.database` 里写的都是不带前缀的库名。

`mongo.database_prefix` 非空时，Mongo Mod 交给其他 Mod 的客户端（`wiring/mongo.WithDatabasePrefix`）打开每个业务库时加上 `<前缀>_`。按 sid 分库时是 `<前缀>_<库名>_<sid>`。系统库不加前缀。DataEngine、Remote、saga 和业务代码都用这同一个客户端，所以前缀只在这一层加一次。

生成配置把前缀写成工程名，同一台机器上共用一个 Mongo 的不同工程不会撞库。写成空串，库名就是业务自己写的名字。

交给运维工具和合服工具的是加了前缀的实际库名：`DAODatabaseFile` 给出的、合服工具打开的都是 `DatabaseMap.Effective`。`schemamigrate` 和 `sidmove players` 不传 `-db` 时，也会选到进程实际打开的那个库。

DataEngine 在 `--check-config` 和 Init 时都按加了前缀之后的名字核对 63 字节上限，超了拒绝启动并点名 `mongo.database_prefix`。

**警告：改前缀等于换库。** 前缀应在项目初期定下，正常不改。要改的话，先停写、排空 WAL、迁移数据，再改。

#### 启动时的校验

Init 时做一次校验，失败就拒绝启动并点名问题：

- 配置里出现代码没声明的逻辑名（多半是拼写错误）。二进制一个逻辑库都没声明时无从判断，只告警。
- 物理名为空、含 Mongo 禁止的字符、是系统库（admin / local / config），或者按 sid 分库时加上 `_<sid>` 超过 63 字节。
- 两个逻辑库映射到同一个物理库。大小写不同也算，没有允许开关。
- 回调与配置冲突。
- 回调返回错误。

#### 库名在哪里解析

全框架只有两个解析点，规则相同：

- 投影（单条与批量）、冷加载、删档墓碑经 `MongoStore` 的 `physicalDatabase`。
- Remote 写 DAO 文档经 `MongoCommitter.dataDB`。

没有表时，读写带库名的 DAO 文档一律返回 `dataengine.ErrDatabaseMapNotBound`，不会按逻辑名去访问名为 `main` 之类的库。只碰控制库或默认库的操作不需要表，包括事务标记、回执、outbox、Remote 元数据与快照。

表只给 DataEngine 一次：

- 用 wiring 时，DataEngine Mod 把冻结的表放进 `MongoStoreConfig.Databases`。
- 自己装配时，用 `dataengine.NewDatabaseMap` 合成。不配映射时传 `DatabaseMapConfig{Declared: dataengine.DeclaredDatabases()}`，逻辑名即物理名。

Remote 存储拿到同一张表的方式：

- `engine.Assemble` 或 `MongoStore.SetRemoteProjection` 接上 Remote 投影时，如果 Remote 存储实现了 `dataengine.DatabaseMapBinder`（`MongoCommitter`、`Backend` 都实现了），会自动把同一张表绑过去。
- Remote 存储已经绑了另一张表时，接线报错，不覆盖。
- Remote 要在接上投影之前就写 DAO 文档（例如先启动、恢复上一轮未完成的提交），可以提前调 `Backend.BindDatabaseMap` 绑同一张表。之后接线再绑同一张是无操作。

最早的拒绝点是 `NewMongoStore`。进程链接了声明逻辑库的 DAO（生成的 `gen_databases.go`）却没给表时，构造就失败，不等第一次投影。等到投影时记录已经进了 WAL，只能卡在投影上。没有声明的进程（手写 DAO、只用控制库的工具）由访问时的拒绝兜底。

业务代码和工具用 `kitdataengine.DAOCollection`、`Databases(registry)`（能力 `dataengine.databases`）或 `LoadDatabaseMapFile` 取库。不要把 `DbName()` 或 `<Dao>DBName` 直接交给 `.Database(`，根包的 `TestNoMongoDatabaseOpenedWithALogicalDAOName` 会拦下这种写法。

#### 改映射

改映射等于搬数据。WAL 只记逻辑名，投影时才换算。上次启动用的映射记在 WAL 目录的 `databases.json`。还有未投影记录而映射变了的进程，会以 `ErrDatabaseMappingChanged` 拒绝启动。没有该文件的旧 WAL 配上非 identity 映射，也算映射变了。

顺序是：停写 → 排空 WAL → 离线迁移数据 → 改映射启动。具体步骤见[静态 Player 迁移](../PLAYER-MIGRATION.md)的“改 DAO 库名映射”一节。

同一部署里所有会写同一批文档的进程，映射必须一致，包括跨进程写 Remote 实体的进程。

## 4. 冷加载与 schema

`EntityRepository` 读取聚合的一致性视图。它先验证所有持久 DAO 的完整性和当前 schema，再水合并发布 Entity。

旧 schema 和未来 schema 都会被拒绝。生成的 `RestorePersisted` 在解码前校验。

框架不做自动 schema 迁移。仓库里仍有一个通用 migration 包，但 Repository 不会用它自动转换旧 DAO。改了持久结构时，按[业务 schema 变更操作手册](../SCHEMA-MIGRATION.md)停写后离线转换。

### 冷加载怎么判断实体状态

冷加载把一个实体的持久 DAO 文档分成四类：

| 文档情况 | 结果 |
| --- | --- |
| 全部缺失 | 从未创建（not found） |
| 没有活文档，只有墓碑，其余缺失 | 删过档（deleted）。删档之后才给 kind 加的 DAO 本来就没有墓碑，不会让实体复活。 |
| 活文档与墓碑混在一起 | 损坏，`ErrEntityAggregateCorrupt` |
| 至少一个活文档，其余缺失 | 把缺的 DAO 按初值补上（builder 给出的零值或初值） |

补空是为了支持上线后给已有 kind 新增 DAO：存量实体没有新 DAO 的文档。补上的 DAO 处于“版本 0、库里没有文档”的状态。读路径本身不写库，这个实体的下一笔持久提交会把它以整文档写出。

每次补空都打一条 WARN（kind、实体 ID、集合名，不带业务数据），并计 `dataengine.aggregate.dao_filled.total{kind,collection}`。新增 DAO 之后，每个存量实体第一次加载时各出现一次是正常的。别的时候出现，说明有丢写、误删或投影缺口，要人核对。

Remote 托管实体部分缺失时，还会查 Remote 元数据墓碑。删过档的不补，按损坏拒绝。

### 新建实体何时落库

新建的持久实体本身就会落库。创建它的持久事务提交时，为它的每个 DAO 写整文档，与这笔事务改没改字段无关。新建后一个字段都不改，重启后也能加载。

由谁提交按入口分：

| 入口 | 谁提交 | 注意 |
| --- | --- | --- |
| Nest handler 内 `Create` / `GetOrCreate`，含 handler 里的 `RunDetachedTransaction` / `RunIsolatedTransaction` | 该事务捕获 | 事务回滚则不落库，撤销发布。 |
| Nest 之外直接 `Create` / `GetOrCreate`：登录时建号、服务 Init 里建 World、handler 之外的 `RunDetachedTransaction` | DataEngine 注册的新建准入门补一笔 strict 事务，提交被接受后才返回 | 会等 WAL。在业务 worker 上调用直接报 `fctx.ErrBlockingInBusinessWorker`。 |
| memory 快路径 handler（rollback=none、durability=memory） | 没有提交点 | 新建持久实体返回 `nest.ErrMemoryTransactionPersistentWrite`。有 RollbackTx 的 memory 事务按现有规则在提交点整条拒绝。 |
| Remote 托管 kind，在 Nest 之外新建 | 不经准入门 | Remote 持久写只能走消息声明的 Remote 批次，在第一笔 Remote 批次提交时写齐。 |
| Remote 托管 kind，在 handler 内新建 | 本消息的 Remote 批次 | 实体必须是本消息的声明目标，否则返回 `nest.ErrDurableRemoteWriteUnsupported`，撤销发布并整条回滚。规则见 [Remote Entity 生产协议](../REMOTE_ENTITY.md)里“handler 里只能持久写本消息声明的 Remote 托管实体”一段。 |
| 没有 DataEngine 的进程（纯内存、单元测试） | 无 | 没有库可落，事务外新建只在内存。 |

新建落库和冷加载补空在 Nest 里是同一处逻辑。事务第一次登记某个实体的 DAO 时，会把它版本 0（还没有文档）的 DAO 一并以整文档登记。新建实体的每个 DAO、冷加载补上的 DAO 都是版本 0。每个 DAO 都有文档之后，只写改过的 DAO。实现见[实现篇](../impl/03-dataengine.md)“必须保持的契约”第 12 条。

### 加载、缓存与发布

恢复 gate 未就绪时，不会对外发布“空的已恢复实体”。并发加载会合并成一次 flight。发布后，回调会重新连接 Sync 等协作者。

缓存只用来加速。缓存缺失或过期，不代表权威数据不存在。

### 删档后的 ID

删档后该 ID 不能再用。

`Destroy(deletePersisted=true)` 留下墓碑后，冷加载得到“删过档”。它和“从未创建”是两个不同的哨兵：

| 状态 | 错误 | 客户端码 |
| --- | --- | --- |
| 从未创建 | `ErrAuthorityEntityNotFound` | 2 |
| 删过档 | `entity.ErrAuthorityEntityDeleted` / `ErrEntityAggregateDeleted` | `entity_deleted = 3` |

删过档不满足 not found，所以“不存在就创建”的代码不会去重建它。这条规则只守 `GetOrCreate`：生成 lifecycle 的 `GetOrCreate` 不会重建，发往该 ID 的 Nest 请求回复码 3。

直接 `Create`（handler 内或 lifecycle 的 `Create`）不读存储，必须使用 id-gen 发的新 ID，不要复用删过档的确定性 ID。新建实体的首个提交是“版本 0 的整文档 Put”，WAL 准入只看内存版本链，不做 I/O。撞上墓碑或已有文档的冲突要到投影时才发现，那时记录已经持久、回复已经发出，进程只能 fail-stop。

Remote 托管实体删档时物理删除数据文档，冷加载靠 Remote 元数据墓碑区分删过档。

删档审计：墓碑保留删除前的字段、`_version`、`_deleted_at`（投影时间）和 `_last_tx`。“谁、为什么删”由删档入口自己记。

## 5. 外部驱动与结果未知

Redis 或 Mongo 写出后断线，不代表命令没执行。驱动只在能证明命令未执行时重发，结果未知交给调用方。

versionstore 用版本、写令牌、墓碑等表达 CAS 和重复。调用方仍然要用业务幂等键，并保留“结果未知”的结论。不要对结果未知的写做无限自动重放。

## 6. 维护与升级

要确认数据已经写进 Mongo，用明确的 Flush 或投影等待接口。strict handler 返回成功只说明 WAL 已经 fsync，不说明已经落库。

静态 Player 跨机迁移只认已经落库的数据。WAL 只负责本机恢复和落库，不能把本地 WAL 热搬到另一台机器。按 sid 搬机的步骤和检查点见[玩家迁移参考流程](../PLAYER-MIGRATION.md)。

从旧版本升级时：

1. 停写，排空。
2. 用旧程序把需要保留的数据全部落库，并留好备份。
3. 新程序使用新的 WAL 目录启动。

框架不会自动清库，也不会自动迁移 schema。

做只读故障分析时，用 `cmd/walinspect` 和 nestwal 的检查、完整副本入口。不要拿正在运行的权威 WAL 目录做破坏性实验。

### 准备 MongoDB

DataEngine 对 MongoDB 有三条部署要求：

| 要求 | 不满足时 |
| --- | --- |
| MongoDB 5.0 及以上 | 4.4 以下缺少代码用到的特性；4.4 已停止官方支持 |
| 副本集，单节点副本集即可 | 投影事务无法执行 |
| `transactionLifetimeLimitSeconds=20` | 进程被强杀后，重启排空可能在 `dataengine.startup_timeout` 内完不成 |

框架启动时只检查拓扑和会话支持（`ValidateDeployment`）。版本和服务端参数不在启动时检查，部署前用 [`cmd/mongocheck`](#部署前用-mongocheck-检查) 核对。

#### 版本

代码依赖的特性最晚到 4.4：

- Go 驱动 v2.6.0 本身要求 4.2（驱动的 `topology.MinSupportedMongoDBVersion`）。
- Put 单条投影是带 `$replaceWith` 的管道更新，4.2 起可用。
- 新建实体的首个提交通常同时 Put 多个 DAO 集合，走事务。事务里第一次写某个集合时会隐式建集合，4.4 起才允许。
- 启动检查发 `hello` 命令（[driver/client.go](../../../infra/storage/mongo/driver/client.go) `ValidateDeployment`）。`hello` 在 5.0 引入，4.4.2 等补丁版做了回补。

在这之上，部署下限定为 5.0，因为 4.4 已于 2024-02 结束官方支持。

#### 副本集

下面这些写入都在 Mongo 事务里完成：多 mutation 的记录、批量投影、带回执 / effect / Remote 写的记录。入口是 `MongoStore.Project` / `ProjectBatch`，经 `StartSession` + `WithTransaction` 执行。事务的读关注是 snapshot，写关注是 majority + journal（[driver/client.go](../../../infra/storage/mongo/driver/client.go) `StartSession`）。事务只能在副本集或分片集群上用。

`mongo.require_replica_set` 缺省为 `true`（[wiring/mongo/mongo_mod.go](../../../wiring/mongo/mongo_mod.go)）。为 `true` 时，Mongo Mod 启动经 `ValidateDeployment` 拒绝单机，判断依据是 `hello` 里没有 `setName`、也不是 mongos。不管这个键取什么值，服务端都必须支持会话（`logicalSessionTimeoutMinutes`）。

装配了 DataEngine 的进程要保持 `true`。DataEngine 自己不检查这个键，写成 `false` 又连上单机的话，事务投影会在运行期失败并一直重试。

#### 事务时限

把 `transactionLifetimeLimitSeconds` 设为 20。两种写法任选一种：

- 写进 mongod.conf 的 `setParameter:` 下：`transactionLifetimeLimitSeconds: 20`。
- 加启动参数：`--setParameter transactionLifetimeLimitSeconds=20`。

原因是：被 kill -9 的进程留下的投影事务会一直持锁到这个时限，服务端缺省是 60s，最晚在 1.5 倍时回收。这段时间里，重启排空写同一文档会一直写冲突。

`dataengine.startup_timeout` 缺省 60s，就是按 20s 时限（最晚 30s 回收）再加 30s 余量算的（[runtime.go](../../../framework/dataengine/engine/runtime.go) `drainAtStartup`）。

DataEngine 不探测这个参数。saga 参与方启动时会只读探测一次，超过步骤预算窗口时打告警，但不拒绝启动（[wiring/saga/steps.go](../../../wiring/saga/steps.go) `probeTransactionLifetime`）。完整说明见 [SAGA.md](../SAGA.md) 的“进程被强杀后遗留的 Mongo 事务”一节。

### 部署前用 mongocheck 检查

`cmd/mongocheck` 只读核对一个部署是否满足上面的要求，适合运维在生产或 staging 上跑。不需要 mongosh。

```bash
# 有 Go 时（本仓库，或任意引用了 roost-core 的工程里）：
ROOST_MONGO_URI='mongodb://<账号>:<口令>@<主机>:27017/?replicaSet=rs0&authSource=admin' \
  go run github.com/tjbdwanghaibo/roost-core/cmd/mongocheck
# 目标机器没有 Go：在本仓库交叉编译后拷过去（静态二进制，零运行期依赖）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o mongocheck ./cmd/mongocheck
```

连接串只从环境变量读，不接受命令行参数。把口令放进环境变量时注意 shell 历史，例如从密钥文件读：`export ROOST_MONGO_URI="$(cat …)"`。

| 参数 | 缺省 | 说明 |
| --- | --- | --- |
| `-uri-env NAME` | `ROOST_MONGO_URI` | 存放连接串的环境变量名 |
| `-timeout` | `15s` | 连接和全部检查的总期限 |

输出和错误里不含连接串、主机名或账号。驱动错误只输出服务端错误名和错误码，其余按类别描述。

它只发四个只读命令：`hello`、`buildInfo`、`getParameter`、`serverStatus`。后两个需要 `clusterMonitor` 角色。权限不够时对应项报 WARN，并说明需要什么权限。

服务进程的 Mongo Mod 也可以从环境变量读连接串和账号，用 `mongo.uri_env` / `username_env` / `password_env`，再加 `mongo.auth_source`，见 [Wiring](13-wiring.md) 的“连接与凭据的环境变量”一节。`mongocheck` 只读一个连接串变量。如果你的部署把账号单独放在变量里（例如 `MONGO_USERNAME` / `MONGO_PASSWORD`），跑它时把账号拼进连接串：`mongodb://<账号>:<口令>@…&authSource=admin`。

#### 检查项

| 检查项 | PASS | WARN | FAIL |
| --- | --- | --- | --- |
| `server-version`（`buildInfo`） | ≥ 5.0 | 4.4.x（满足代码硬底，已停止官方支持）、版本串无法解析 | < 4.4，或 `buildInfo` 失败 |
| `feature-compatibility-version`（`getParameter`） | ≥ 5.0 且与服务端主次版本一致 | 4.4、与服务端版本不一致（升级没做完）、读不到（权限不够 / 经 mongos） | < 4.4（事务里不能隐式建集合） |
| `topology`（`hello`，与 `ValidateDeployment` 同一规则） | 副本集（有 `setName`） | mongos：框架启动检查接受，但没在分片集群上验证过 | 单机（输出改单节点副本集的步骤） |
| `logical-sessions`（`hello.logicalSessionTimeoutMinutes`） | 有 | — | 没有（`ValidateDeployment` 拒绝启动） |
| `transaction-lifetime-limit`（`getParameter`，只读到所连成员） | = 20 | < 20（不是验证过的取值）、读不到 | > 20（服务端缺省 60 时遗留事务最晚 90s 回收，超过 `dataengine.startup_timeout` 缺省 60s 所按的 30s） |
| `storage-engine`（`serverStatus.storageEngine`） | `wiredTiger` | 其他引擎、读不到、mongos 不报告 | `persistent: false`（DataEngine 的写关注带 `j: true`） |

每条判定规则写在 [cmd/mongocheck/check.go](../../../cmd/mongocheck/check.go) 的 `Evaluate` 里，注释写明了依据。

#### 退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 没有 FAIL，可以有 WARN |
| 1 | 至少一项 FAIL |
| 2 | 用法错误或连不上，检查没有完成 |

写关注和读关注的集群缺省值不检查。DataEngine 在客户端显式设定了它们：写 majority + journal，读 majority，事务内 snapshot（[driver/client.go](../../../infra/storage/mongo/driver/client.go) `NewClient` / `StartSession`），不依赖服务端缺省。

### 把单机改成单节点副本集

已有数据原地保留。

1. 在 mongod.conf 里加 `replication.replSetName: rs0`。顺便按上面的要求写 `setParameter.transactionLifetimeLimitSeconds: 20`。
2. 重启 mongod。
3. 用 mongosh 执行一次 `rs.initiate({_id: "rs0", members: [{_id: 0, host: "<应用可达的主机名>:27017"}]})`。
4. 应用连接串加上 `replicaSet=rs0`。
5. 再跑一次 `cmd/mongocheck`。

第 3 步的 `host` 要写应用连得到的名字。驱动按它发现主节点，写 `localhost` 的话别的机器连不上。

如果开了认证（`security.authorization: enabled`），副本集还要求成员间认证，单节点也要配 `security.keyFile`。

### 单实体运维命令

框架自带两条针对单个实体的运维命令，业务不用手写：

- 每个装配了 DataEngine 的进程都有 `entity.unload`。
- 每个有玩家接入的进程都有 `entity.kick`。

它们经 ops 的 `/admin/execute` 调用。`ops.admin_enabled` 和 admin token 照常生效，没有另外的审批。审计靠 admin 注册表的 `admin command started / finished` 日志和 `admin.execute.total{command,outcome}` 指标。

两条命令都只作用于收到命令的那个进程。按 sid 绑定的玩家，要发给持有它的那个 sid。

```bash
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"entity.kick","payload":{"player_id":10001,"reason":"ticket 42"}}'
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"entity.unload","payload":{"player_id":10001,"timeout":"10s","reason":"ticket 42"}}'
```

| 命令 | 参数 | 做什么 / 回答 |
| --- | --- | --- |
| `entity.kick` | `player_id`、`reason?` | 关闭该玩家在本进程的全部会话。嵌入 TCP 时关连接；独立 Gate 部署下 Game Ingress 关绑定，Gate 随即断开客户端。关闭走与网络断开相同的路径，场景、聊天在线、自身视图照常清理。回答 `closed`（本次关闭的会话数），没有会话时 `closed=0`。不改实体状态、不卸载、不封禁，玩家可以立刻重新登录 |
| `entity.unload` | `entity_id`（完整 Entity ID）或 `player_id` + `kind?`；`timeout?`（Go 时长，缺省 5s）、`reason?`、`force?` | 先保证内存里每笔已提交的修改都已落库，再把实体从本进程内存卸载（不删数据），下一次访问按正常冷加载读回。回答 `entity_id`、`kind`、`resident`（命令开始时是否常驻）、`unloaded`、`drained`（等到投影完成的在途事务数）、`reloaded`。没有常驻时成功、`resident=false`，什么也不做。只给 `player_id` 时在本进程已加载的实体里找唯一号相同的那一个，多个 kind 都加载着时要求写 `kind` |

`entity.unload` 的 `timeout` 还受 `ops.admin_timeout` 约束，取两者中较早的截止时间。`reason` 只写进日志。

`force` 只对 `lifetime=resident` 的实体有意义。这类实体不会被卸载：不写 `force` 时命令失败（`entity.ErrEntityResident`）。写 `force=true` 是强制刷新（`Runtime.RefreshEntity`）：卸载后立刻从库重新载入，回答 `reloaded=true`，实体不离开内存。常驻实体此刻不在内存时，`force=true` 直接把它载回。重新载入失败时命令返回错误，实体留在库里，下一次访问照常冷加载。对其他实体 `force` 不起作用，照常卸载。

#### 卸载的过程

实现是 `Runtime.UnloadEntity`（`framework/dataengine/engine/entity_unload.go`）：

1. 在业务池取得实体锁。正在执行、持有该实体的事务会照常结束，不会被拒绝。然后在 WAL 准入处登记卸载屏障。从这时起，写到该实体的事务在准入处被拒绝，错误是可重试的 `dataengine.ErrEntityUnloading`，同时满足 `nest.ErrCommitRejected`，Nest 在 Guard 内回滚。其他实体照常。
2. 等屏障之前已准入、写到该实体的记录全部投影完成。这和冷加载用的是同一个屏障。
3. 在业务池卸载（`ManagerAccess.Unload`，`DestroyReasonMemoryUnload`）。这和 Remote 持久拒绝后的卸载是同一入口。
4. 撤销屏障。不管结果如何都会撤销。

#### 卸载失败

失败时不会强行卸载，实体不受影响。下面这些都是确定的“没有卸载”，ops 回 500 并带上原因，不会回表示结果未知的 504。

| 情况 | 错误 |
| --- | --- |
| 持有实体的事务在 `timeout` 内没结束 | `ErrEntityUnloadBusy` |
| 同一实体已有另一次卸载在进行 | `ErrEntityUnloadBusy` |
| Remote 托管实体的所有权处于 fenced / recovering / quarantined 或迁移中（由 Remote 运行时负责收尾） | `ErrEntityUnloadBusy` |
| 投影在 `timeout` 内没完成（Mongo 慢或中断）。记录留在 WAL 里照常投影 | `ErrEntityUnloadTimeout` |
| 实体不是自动持久化的（库里没有它） | `ErrEntityUnloadNotPersistent` |
| `lifetime=resident` 的实体，没写 `force` | `entity.ErrEntityResident` |

所有权稳定（local_owned / shared）的 Remote 托管实体，和本地实体走同一流程。

#### 什么时候用

用途有两个：让一个实体从库重建内存（例如怀疑非持久的派生状态有误），或者释放内存。

玩家在线、仍有 Sync 订阅时，卸载后框架会立刻为订阅者从库重载（`nest.unload_resync`）。要让实体真正离开内存，先执行 `entity.kick`。

**`entity.unload` 不能用来改档。** 卸载之后，任何一次访问都会立刻把实体重新加载回来，包括玩家请求、实体定时器、saga 步骤和订阅者重载。不存在“卸载着、可以改库”的窗口。运行期依然不能直接改权威集合，见第 3 节[运行期改档与整档恢复](#运行期改档与整档恢复)。

改档和整档恢复不在框架里：

- 在线改档写成业务的 GM handler。它是一条普通 Nest 消息，strict 写入，把操作者和原因写进业务记录。可以参考 `service/account` 的 `ResolvePendingCreation`。
- 整档恢复走第 3 节[运行期改档与整档恢复](#运行期改档与整档恢复)里的离线流程。

### 交出实体（HandOffEntity）

把一个实体的写权从本进程交给另一个进程时用它，例如单个玩家换服时源服这一侧。它不是 admin 命令，业务经 DataEngine Mod 调用：

```go
handOff, err := mod.HandOffEntity(ctx, entityID)
// ……下一个写者接手；交出被放弃或实体回到本进程时：
err = handOff.Release(ctx)
```

`mod` 是 `wiring/dataengine` 的 Mod，实现是 `engine.Runtime.HandOffEntity`（[entity_handoff.go](../../../framework/dataengine/engine/entity_handoff.go)）。

#### 成功返回时的保证

`HandOffEntity` 成功返回后，本进程保证下面三件事，一直保持到 `Release` 或进程退出：

1. 该实体在本进程已准入的写入都已落库，而且 WAL 的 checkpoint 已经盖过它们。本进程以后的回放（包括重启后的启动恢复）里不再有这个实体的记录。
2. 返回那一刻，实体不在本进程内存里。
3. 写到该实体的事务在 WAL 准入处被拒绝，错误是 `ErrEntityHandedOff`，同时满足 `nest.ErrCommitRejected`，Nest 在 Guard 内回滚。新建、删除它的记录走同一处准入，同样被拒。

`ErrEntityHandedOff` 和 `ErrEntityUnloading` 互不满足对方的 `errors.Is`。后者表示“稍后重试”。前者表示“这个实体不归本进程，不要在这里重试”，换服场景下应该把请求退回，或者指到它当前绑定的服。

#### 和 entity.unload 的区别

| | `UnloadEntity` | `HandOffEntity` |
| --- | --- | --- |
| 实体不在内存里 | 什么也不做 | 同样立屏障 |
| 等到什么 | 已准入的记录投影完成 | 投影完成，并且 checkpoint 盖过这些记录 |
| 屏障 | 返回时撤销 | 保持到 `Release` 或进程退出 |
| 返回后的写入 | 冷加载后照常 | 拒绝（`ErrEntityHandedOff`） |
| Remote 托管实体 | 所有权稳定时支持 | 不支持（`ErrEntityHandOffUnsupported`，归属由 Remote 运行时交接） |

交出要等 checkpoint，是因为投影完成早于 checkpoint。单 mutation 快路记录不写事务标记，重放时只靠文档上的 `_version` 和 `_last_tx` 认出“已应用”（见第 3 节）。下一个写者推进文档之后，这两个值都对不上，重放这条记录就是 fatal 的投影冲突：本进程的下一轮回放 fail-stop，重启后启动恢复失败、起不来。所以要等到本进程的 WAL 里不再有这个实体的记录可重放，才能让下一个写者动它。

#### 调用约束和错误

- `HandOffEntity` 和 `Release` 都会等待，只能在业务池之外调用，例如 io 池或独立 goroutine。在业务 worker 上调用会直接返回 `fctx.ErrBlockingInBusinessWorker`，什么也不做。
- 参数是完整 Entity ID。只传唯一号会被拒绝（`entity.ErrInvalidEntityID`）。
- `ctx` 约束取实体锁、等投影和等 checkpoint。调用时 `ctx` 已经结束：原样返回它的错误，什么也不做。
- 以下情况返回 `ErrEntityUnloadBusy` 或 `ErrEntityUnloadTimeout`（与运维卸载同名，不包裹 `ctx` 的错误）：等待中 `ctx` 到期或被取消、持有实体的事务不结束、同一实体上另一次交出 / 卸载 / `Release` 正在进行。
- 投影器已 fence、WAL 已 terminal、Runtime 停机时，返回对应的错误。
- 上面这些失败都是确定的“没有交出”：返回 `nil` 和错误，屏障已撤销，实体和正常运行时一样。调用方保留写权，可以重试或放弃。
- 交出还在进行、结论未定时，写到该实体的事务拿到的是可重试的 `ErrEntityUnloading`。
- 对已交出的实体再次调用是幂等的，返回值的 `AlreadyHandedOff` 为真。它返回同一份交出，并把期间被加载回来的实例再卸载一次。任一返回值调用 `Release` 都会解除交出，旧返回值不会解除之后的另一次交出。
- 屏障只在内存里，不新增持久状态。进程重启后屏障就没了：重启后还该不该写这个实体，由调用方的权威在准入时回答。换服场景下这个权威是 account 的绑定。

#### 调用顺序

1. 先断开，再交出：关闭该实体的会话，离开场景，退订它的 Sync 订阅。交出不拦加载。仍有订阅者时，卸载后框架会为订阅者把它从库重载（`nest.unload_resync`），之后任何一次访问也会把它冷加载回来。这样加载回来的实例只读，写入会被拒绝，而且在下一个写者写过之后会落后于库。
2. `HandOffEntity` 成功之后，才让下一个写者接手。换服场景下就是向 account 提交改绑。
3. 只在本进程（重新）拥有这个实体的写权之后才调用 `Release`：交出被放弃（换服 Abort），或者实体后来又回到了本进程。`Release` 先卸载此刻常驻的实例，再撤屏障。先卸载是因为这个实例可能落后于库，不卸载的话屏障一撤，落后实例上的第一笔写入就是投影冲突。常驻实例在 `ctx` 内卸载不掉时返回 `ErrEntityUnloadBusy`，屏障保持，可以重试。重复 `Release`、对 `nil` 调用、Runtime 已停机时都返回 `nil`。
4. 实体换走后不再回来，就不要调 `Release`。屏障会保持到进程退出，这正是“换走的玩家不在这里写”的进程内保证。

#### 和其他操作的关系

- 对已交出的实体执行 `entity.unload` 照常工作，卸载的是期间加载回来的实例。它撤的只是自己的屏障，交出的屏障还在。
- 停机不受屏障影响，`Runtime.Shutdown` 照常排空。交出还在等待时停机，交出以 `ErrRuntimeStopped` 失败。

相关指标是 `dataengine.entity_handoff.total{result}`、`dataengine.entity_handoff.admission_rejected.total` 和 `dataengine.entity_handoff.held`，含义见 [OBSERVABILITY](../OBSERVABILITY.md)。

## 限制

### WAL 与投影

- WAL 只认 codec 7，旧格式的 WAL 会以 `ErrUnsupportedRecordVersion` 拒绝且不会自动修复；旧格式的记录要用匹配的旧程序处理。
- 进程运行时直接改 Mongo 权威文档，只改字段会被下一次投影静默覆盖，改了 `_version` 会让投影冲突、进程 fence 且重启起不来；在线改档写 GM handler，整档恢复先停进程并排空 WAL。
- v1.12.2～v1.31.1 写下的 Put 单条路径没有包 `$literal`，以 `$` 开头的业务字符串可能被改写或让投影卡住；从这些版本升级的数据按 CHANGELOG 里的检测方法核对。
- `effect_order` 为缺省的 `entity` 时，不同实体的 effect 进 outbox 的顺序可能与 WAL 不同；依赖全局顺序的进程设 `dataengine.projection.effect_order: wal`，代价是带 effect 的记录全部串行投影。
- 调大 `checkpoint_interval` 能提高吞吐，但崩溃后的重放窗口和未确认额度会变长。

### effect

- effect 消费者的回执 TTL 不长于 `dataengine.effects.max_age` 时会拒绝订阅；调大 `max_age` 时同步调大 `ReceiptTTL`。
- effect 重投到 `MaxDeliver` 仍失败会被 broker Term 并丢弃；`PoisonEffect` 或信封损坏的 effect 直接 Term，`handled_total{result="poison"}` 非零时要人核对。
- best_effort effect 至多一次：持久后发出前进程崩溃、发送队列满、连接断开、消费方 handler 出错都会丢，不会补发；只用于丢了有别处补的通知。
- 同一消费者里没有 `Key` 的 effect 不和任何 effect 排序，不同 `Key` 并发处理；需要顺序的 effect 要带上对应实体的 `Key`。

### 库名映射

- 库名映射的回调与配置冲突只在 DataEngine Init 时检查，`--check-config` 和 doctor 发现不了。
- 改 `mongo.database_prefix` 等于换库，而 `databases.json` 不记前缀，有未投影记录时改前缀重启不会被拒绝，积压记录会投影进新前缀的库；改之前先停写、排空 WAL、迁移数据。
- WAL 里还有未投影记录时改 `dataengine.databases`，进程以 `ErrDatabaseMappingChanged` 拒绝启动；按停写、排空、迁移、改映射的顺序操作，并让所有写同一批文档的进程映射一致。

### 实体的创建、加载与运维

- 用 `Create` 复用删过档或已存在的 ID，冲突要到投影时才发现，进程会 fail-stop；新建实体一律用 id-gen 发的新 ID。
- 冷加载补空 DAO 的 WARN 和 `dataengine.aggregate.dao_filled.total` 在新增 DAO 之外出现，说明有丢写、误删或投影缺口，要人核对。
- 在 Nest 之外新建持久实体要等 WAL，在业务 worker 上这样调用会直接报 `fctx.ErrBlockingInBusinessWorker`。
- 没有 DataEngine 的进程在事务外新建实体只存在内存里，重启后不会有。
- `entity.unload` 之后任何一次访问都会把实体立刻重新加载，不能借它在运行期改库；改档写成业务的 GM handler，整档恢复走离线流程。
- `HandOffEntity` 的屏障只在内存里，进程重启后就没了；重启后能不能写这个实体，要由调用方的权威（例如 account 的绑定）在准入时判断。

### MongoDB 部署与外部驱动

- 框架只在 MongoDB 7.0 和 8.0 上跑过真实依赖测试。5.0、6.0 没有实测，4.4 只按代码和官方文档判断；用这些版本前先自己跑一遍真实依赖测试。
- 兼容 MongoDB API 的托管服务（如 AWS DocumentDB）没有验证过，不保证可用。
- 分片集群（mongos）能通过启动检查，但没有验证过；`mongocheck` 对它报 WARN。
- `mongo.require_replica_set` 写成 `false` 又连上单机时，DataEngine 的事务投影会在运行期失败并一直重试；装配了 DataEngine 的进程保持 `true`。
- `transactionLifetimeLimitSeconds` 大于 20 时，进程被 kill -9 后的重启可能在 `dataengine.startup_timeout` 内排不空而失败；部署时把它设为 20。
- 外部驱动结果未知时框架不会自动重放；调用方要用业务幂等键自己决定是否重试。
