# DataEngine 持久化：实现与维护

这一篇写给要修改 DataEngine 代码的人。进程突然退出后，已经确认的游戏数据要能找回来。DataEngine 负责把业务修改变成可恢复的持久记录：先进 WAL，再投影到 Mongo。

普通 DAO 支持由 setter 路径驱动的嵌套 struct / map / list 增量持久化，写库用 BSON `$set` / `$unset`。完整替换的边界和事务独立性见[递归增量持久化](../DATAENGINE-INCREMENTAL-PERSISTENCE.md)。Remote 托管实体仍按完整 payload 提交。

## 阅读顺序

第一次接入先读[设计与使用](../guide/03-dataengine.md)。准备改代码时，先读第 2 节的契约和第 3 节的修改检查，再按第 4 节找源码。第 5 节的测试目录用来找已有用例，不用从头读完。容易踩的约束汇总在最后的“限制”一节。

## 1. 涉及的包

| 包 | 负责 |
| --- | --- |
| `framework/dataengine` | 持久化的数据契约：Mutation、事务记录、Tracker、Store，以及逻辑库名映射 `DatabaseMap` |
| `framework/dataengine/engine` | WAL 准入、Mongo 投影和 outbox 交付 |
| `framework/nestwal` | Nest 事务的单写者分段提交日志 |
| `infra/storage/versionstore` | 每次修改都做版本校验的状态契约，带 Redis 和内存两种实现 |
| `framework/cache` | 本地、分层、读穿透、副本和 Redis 缓存存储 |
| `infra/storage/mongo` | Mongo 客户端封装、驱动（`driver`）和测试替身（`mongotest`） |
| `infra/storage/redis` | Redis 客户端封装、CAS、版本锁、驱动（`driver`）和测试替身（`redistest`） |

## 2. 必须保持的契约

1. WAL 只有 codec 7 一条解码路径。遇到旧格式直接拒绝，不推进 checkpoint。
2. 所有 DAO 的 schema 校验都在水合发布之前完成。
3. 投影依赖、held 和版本 CAS 保持不变。文档版本更高不能证明这次写入是幂等的。
4. 提交结果未知时 fence。WAL 回复成功只说明记录已持久，Mongo 不一定已落库。
5. 删过档的实体返回 `ErrEntityAggregateDeleted`，不算 not found。删过档指全部 DAO 只剩墓碑；Remote 托管 kind 看元数据墓碑。这个检查只在 GetOrCreate 上做。直接 Create 不读存储，靠“必须用 id-gen 分配新 ID”的约束保证不撞上墓碑。不要为了让重建成功而放宽版本条件、在投影时跳过冲突或覆盖墓碑。
6. outbox 由投影器的暂存唤醒驱动，轮询只做兜底。见下面“6. outbox 唤醒”。

   6A. 一批 effect 的认领和确认各是常数次往返。见下面“6A. outbox 批量认领与确认”。
7. checkpoint 只决定崩溃后从哪里重放，所以可以按阈值合并确认。见下面“7. checkpoint 合并确认”和“7A. 后台 checkpoint 写者”。
8. DAO 的库名在 WAL 里是逻辑名，只在投影时经启动时冻结的 `DatabaseMap` 换成物理名。见下面“8. DAO 库名映射”。
9. 运维卸载单个实体的四步顺序不能调换。见下面“9. 运维卸载单个实体”。
10. Put 是整文档替换，管道更新里的业务数据必须包 `$literal`。见下面“10. 投影写法”。
11. Mongo 部署前提分两处检查：启动时查拓扑和会话，运维工具查版本等其余项。见下面“11. Mongo 部署前提”。
12. 新建实体本身就落库并写齐每个 DAO。冷加载把缺的 DAO 补空，由下一笔持久提交写出。见下面“12. 新建实体落库与冷加载补空”。
13. 交出实体建立在第 9 条的卸载屏障上，五步顺序不能调换。见下面“13. 交出实体”。
14. 常驻实体只能经 `EntityManager.Destroy` 移出内存，带许可的调用方只有三处。见下面“14. 常驻实体”。

### 致命投影冲突

致命投影冲突是粘滞的终态。每次 `ReplayPass` 在取得回放锁后都会复查 fatal，这样排队期间发生的冲突也能被发现。`Flush` 和直接回放共用这个边界。

发生 fatal 的那一轮，仍会等已经启动的并行通道返回，并确认连续成功的前缀。之后的调用直接返回原来的 fatal，不再调用存储。普通的临时错误仍然可以重试，取消不会升级为 fatal。

### 6. outbox 唤醒

outbox 由两样东西驱动：

- 暂存唤醒。投影器在一个单元里把 effect 暂存进 outbox、事务已经提交之后，同步调用 `ProjectorOptions.OnEffectsStaged`。`Assembly.Start` 把它接到 `OutboxWorker.Kick`。
- 轮询。`PollInterval` 的轮询保留为兜底，处理重试退避到期和别的进程暂存的 effect。

`Kick` 背后是容量为 1 的唤醒通道。多次唤醒会合并；空闲的循环先醒；`RunOnce` 期间到达的唤醒留到下一轮，不会丢。

唤醒只是提示，不改变投影和 checkpoint 的顺序与持久语义。outbox 在 Projector 之前构造，所以唤醒在回放开始前就已接好。

回归用例：`TestProjectedEffectWakesTheOutboxWithoutWaitingForThePoll`（正式装配，轮询间隔 1 小时）、`TestOutboxKickWakesALoopCoalescesAndStopsCleanly`。

### 6A. outbox 批量认领与确认

逐条用 `FindOneAndUpdate` 认领、逐条 `DeleteOne` 确认时，多个认领循环会在同一批候选上逐条撞车，加 worker 也提不高发布速率。所以认领和确认都按批做。

`MongoOutboxStore.Claim` 固定三次往返：

1. 按 `available_at, _id` 查候选。
2. 一次条件 `UpdateMany`。条件仍是“到期且没有有效租约”，由服务端逐文档原子判定。它写入租约，推进 `lease_token`，并打上本次认领的随机标记 `lease_claim`。
3. 按候选 `_id` 和标记读回。

两次查询之间被别人认领、被 Nack 推迟或已经删除的候选不会被改写。读回只认本次的标记，所以租约语义和逐条 CAS 相同。

`OutboxWorker.RunOnce` 在一批内仍按认领顺序逐条同步投递，等到 PubAck。存储实现了可选的 `OutboxBatchAcker` 时，投递成功的那些在批尾一次 `AckMany`。它是一次 `BulkWrite`，每条仍按 `_id` + owner + token 删除；租约已经不属于自己的那条不删，并报 `ErrOutboxLeaseConflict`。存储没实现这个接口时逐条 `Ack`。

推迟确认只是拉长了“已投递、未删除”的窗口，这个窗口远短于租约。窗口内崩溃造成的重投由代理按 effect ID 去重，结果和逐条确认之间崩溃一样。

同机 game-demo 联盟 Join 压测下，outbox 发布约 220～310 条/s，见[联盟 Join 基准](../../performance/benchmarks/alliance-join-1000-20261105/README.md)。

回归用例：`TestMongoOutboxStoreClaimsABatchInConstantRoundTrips`、`TestMongoOutboxStoreAckManyDeletesByLeaseInOneRoundTrip`、`TestOutboxWorkerAcknowledgesABatchInOneRoundTrip`。

### 7. checkpoint 合并确认

`WAL.Ack` 写 checkpoint 槽并清理已确认的段。checkpoint 只决定崩溃后从哪里重放，进程内外没有别的读者依赖它：

- 投影完成通知、票据、实体屏障在投影成功时发出。
- saga 等回执读的是 Mongo。
- `Flush` 和 `Shutdown` 的每一轮 `ReplayPass` 在退出前确认已成功的前缀。

所以 `ReplayPass` 对批次、多 mutation 记录，以及带 effect、回执或 Remote 写的特殊记录，统一按三个条件之一合并确认：

| 条件 | 缺省 |
| --- | --- |
| 上次确认之后成功投影的记录数达到 `CheckpointRecords` | 256 |
| 距上次确认已过 `CheckpointInterval` | 20 ms |
| 一轮回放结束 | — |

特殊记录逐条投影约 16 ms，积压时的合并系数约为 2。调大 `CheckpointInterval` 能提高合并系数，代价是重放窗口和未确认额度变长。

合并确认的前提是 Store 实现 `BatchProjectionStore`，并保证这些记录在后续版本写入之后仍能重放。`MongoStore.Project` 在事务里**先**查事务标记。标记和业务写、回执、outbox、Remote 提交在同一个事务里。重放时返回首次投影的结论（已应用），不会重复暂存。

例外只有两种，仍然逐单元立即确认：

- 单 mutation 快路记录（`projectsOnFastPath`）。它不写事务标记，只靠 `_last_tx`。判定和 `MongoStore.Project` 选择快路用的是同一个。
- 只实现了 `ProjectionStore` 的 Store。

崩溃后重放的已投影记录不超过 `CheckpointRecords` 条，并且只来自大约一个间隔加一个单元的窗口。不要为了少重放而把确认提前到投影成功之前，也不要在 ack 失败后跳过后续的段。

回归用例：

- `TestSpecialRecordsShareCheckpointThresholds`、`TestFastPathRecordStillConfirmsPrecedingSpecialRecords`、`TestSpecialRecordCheckpointLossReplaysTheWholeUnconfirmedPrefix`。
- 真实 Mongo：`TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint`（[projector_replay_integration_test.go](../../../framework/dataengine/engine/projector_replay_integration_test.go)）。带回执和 effect 的特殊记录已在 Mongo 提交，进程在 checkpoint 落盘前退出。重启后重放返回首次投影的结论，业务值、回执、事务标记恰好一次，effect 不重新暂存。
- saga 级崩溃恢复：`framework/saga` 的 `TestRealJetStreamParticipantKill9`（[step_participant_real_integration_test.go](../../../framework/saga/step_participant_real_integration_test.go)）。参与方由真实 Nest、nestwal WAL 和 DataEngine 投影组成，在 Nest 事务、未发出的结果和未投影的 WAL 都在途时被 kill -9。用同一个 WAL 重启后，全部 saga 到达终态，Mongo 里每个账户的余额等于按终态算出的预期。任何操作生效两次或丢失都会对不上。它验证的是端到端恰好一次，不单独构造“checkpoint 丢失”的时刻，那个时刻由上一条用例覆盖。

### 7A. 后台 checkpoint 写者

开关是 `ProjectorOptions.BackgroundCheckpoint`，对应配置 `dataengine.projection.background_checkpoint`。配置的缺省值是 true，`ProjectorOptions` 的零值是 false。

[projector_checkpoint.go](../../../framework/dataengine/engine/projector_checkpoint.go) 的 `replayCheckpointWriter` 只活在一次 `ReplayPass` 内。`newReplayCheckpointWriter` 在读出本轮记录后创建它，`defer close()` 在退出确认之后执行。它持有本轮 `records` / `fences` 的下标，不复制记录，也不建跨轮的链表。

后台模式下，`ReplayPass` 的 `checkpoint(wait)` 只调用 `submit(processed)`。目标取最大值，多次提交合并成最新的前缀。`wait` 为真时，等写者确认到这个目标。

必须保持：

1. 写者调用的仍是 `projector.ack` → `WAL.Ack`。`syncActive → storeCheckpoint → 内存确认 → 回收段` 的顺序和同步契约不变，排队不算持久成功。
2. `acknowledge` 只在 `WAL.Ack` 成功后由写者调用。它释放未确认账本，也决定 `waitProjectedRecordsConfirmed` 看到的集合。
3. 需要等确认的点和同步路径相同：`!replaySafe` 单元（快路、非 `BatchProjectionStore`）调用 `checkpoint(true)`；并行窗口开始前调用 `checkpoint(true)`；窗口内有快路记录时，窗口结束后等待；退出时 defer `checkpoint(true)`。
4. 写者 ack 失败后记下 `err` 并退出。串行段在每个单元投影前查 `failure()`，失败就停止投影并跳过退出确认（`ackFailed`），错误回传给本轮。`wait` 不因 ctx 到期提前返回，因为 `WAL.Ack` 的物理写可能还在进行。
5. 同一时刻只有本轮一个写者，`replayGate` 保证回放单写。`ReplayPass` 返回前写者已经退出，所以 `Flush`、`HandOffEntity`、`Shutdown` 和下一轮都不需要第二份游标。

回归用例：[projector_checkpoint_test.go](../../../framework/dataengine/engine/projector_checkpoint_test.go) 的 `TestBackgroundCheckpointAllowsSafeProjectionButKeepsAdmission`（确认还没落盘时下一单元已投影，账本未释放）、`TestBackgroundCheckpointCoalescesOnlyLatestSuccessfulPrefix`、`TestBackgroundCheckpointFailureStopsBeforeNextFastPath`、`TestBackgroundCheckpointProjectionFailureConfirmsOnlyPrefix`。真实 Mongo 的 `TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint` 分配置关、开两个子例。

### 8. DAO 库名映射

`DocumentKey.Database` 和 `RemoteDataMutation.Database` 是逻辑库名，WAL 里只记逻辑名。物理库名只能经启动时冻结的 [DatabaseMap](../../../framework/dataengine/databases.go) 得到。

`NewDatabaseMap` 的规则：

- 每个逻辑库只有一个来源：配置，或者回调的非空结果。两者都没有时取 identity，即物理名等于逻辑名。
- 配置里已经写了的逻辑库，回调只能返回空串或同一个值。返回不同的值会拒绝启动。不要改回“回调覆盖配置”。
- 校验项：未声明的逻辑名；物理名是否合法、是否是系统库、加上 `_<sid>` 后是否超过 63 字节；物理库是否唯一；回调与配置是否冲突；回调是否报错。
- 回调与配置的冲突只在 Init 时判断。`ValidateDatabaseConfig`（`--check-config` 和 doctor 用）不调用回调。

两个强制点，规则相同：

| 一侧 | 位置 | 行为 |
| --- | --- | --- |
| DataEngine | [mongo_store.go](../../../framework/dataengine/engine/mongo_store.go) `physicalDatabase` | 单条投影、批量分组、冷加载和墓碑都经 `collection` 走到这里。带库名而 `MongoStoreConfig.Databases` 为 nil 时返回 `dataengine.ErrDatabaseMapNotBound`，在访问任何 DAO 集合之前拒绝。空库名取默认库，不需要映射表 |
| Remote | [mongo_committer.go](../../../framework/remoteentity/mongo_committer.go) `dataDB` | `BindDatabaseMap` 绑定一次。`boundDatabaseMap` 是唯一强制点：无论怎么构造，只要提交里有带库名的 DAO 写入或删除而表未绑定，就返回包着同一个哨兵的错误，在写任何 DAO 文档之前拒绝，整个 Mongo 事务回滚。只写控制库的提交不需要表 |

不要恢复任何一侧“没有表时按逻辑名访问库”的回退。有表、但表里没有某个逻辑库时，仍按 `DatabaseMap.Physical` 的 identity 规则处理。哨兵和绑定接口 `DatabaseMapBinder` 定义在 [framework/dataengine/databases.go](../../../framework/dataengine/databases.go)。

规则在装配时强制一次。`NewMongoStore` 在 `Databases` 为 nil、而 `DeclaredDatabases()` 非空时，构造就拒绝。如果等记录进了 WAL 再在投影时失败，只会卡住投影器。访问时的检查兜底那些没有声明库名的进程。

绑定只有一个入口：`MongoStore.SetRemoteProjection`，由 `Assemble` 调用。Remote 存储实现了 `DatabaseMapBinder`、且本存储有表时，先绑表；绑定失败（已经绑了另一张表）就不接上投影并返回错误。本存储没有表时不绑，两边都会拒绝带库名的写。wiring 的 Mod 不单独绑定。

[wiring/dataengine/databases.go](../../../wiring/dataengine/databases.go) 在 Mod Init 时合成映射，交给 `Assemble`，并发布 `dataengine.databases` 能力。工具入口是 `LoadDatabaseMapFile` 和 `DAOCollection`。

控制库不经映射，直接用配置给出的物理名：DataEngine 自己的 `dataengine.database`、Remote 的 `remote_entity.mongo.database`、saga 库。

启动时核对映射：[Assembly.Start](../../../framework/dataengine/engine/assembly.go) 在打开 WAL 之后、构造 Projector（构造即回放）之前，调用 [reconcileDatabaseMapping](../../../framework/dataengine/engine/databases.go)。它读 WAL 目录下的 `databases.json`（[nestwal/databases.go](../../../framework/nestwal/databases.go)）。如果 `HasUnacknowledgedRecords` 为真，而上次映射里任一逻辑库的换算结果变了，就返回 `ErrDatabaseMappingChanged`。文件不存在时按 identity 比较。没有变化时原子写入本次映射。

不要在投影之前把逻辑名换成物理名写进 WAL。Remote 提交的 digest 覆盖了库名，改写会让发布路径的重放校验失败。也不要在运行中调用回调。

回归用例：

- `TestDatabaseMapPriorityAndResolverCalledOncePerLogicalDatabase`、`TestDatabaseMapRefusesResolverConflictingWithConfig`、`TestDatabaseMapRefusesEachInvalidMapping`
- `TestMongoStoreResolvesLogicalDatabasesOnEveryDocumentPath`、`TestMongoStoreWithoutDatabaseMapRefusesLogicalDatabases`、`TestReconcileDatabaseMapping*`
- `TestMongoCommitterWritesDAODocumentsIntoTheMappedDatabase`、`TestSetRemoteProjectionBindsTheDataEngineDatabaseMap`、`TestInspectReportsTheRecordedDatabaseMapping`
- wiring：`TestDataEngineModProjectsLogicalDatabaseIntoMappedPhysicalDatabase`、`TestDataEngineModFreezesTheMappingAtInitAndRefusesInvalidConfig`、`TestDataEngineModBindsTheFrozenMapToRemoteStorageAndPublishesIt`、`TestSelfAssembledMongoStoreRequiresAMapWhenDatabasesAreDeclared`、`TestToolsReadTheSameDatabaseMapping`
- 根包：`TestNoMongoDatabaseOpenedWithALogicalDAOName`
- 真实依赖：`TestSagaNativeStepsAndEffectRealDependencies`（逻辑库 main 映射到唯一的物理库）

### 9. 运维卸载单个实体

运维命令 `entity.unload` 的实现在 [entity_unload.go](../../../framework/dataengine/engine/entity_unload.go)。四步的顺序不能调换：

1. 在业务池经 `ManagerAccess.WithLocked` 取实体锁，并确认它仍是当前托管的实例。这一步会等持有它的事务结束，受 ctx 约束。那个事务的准入在锁内，结束时要么已经登记了在途投影，要么已经回滚。然后在 `heldMu` 下登记屏障（`Projector.beginEntityUnload`）。锁序和锁内准入相同：实体锁 → heldMu。DataEngine 不直接 import `infra/base/lock`，三大块的依赖方向由根包 `TestCorePillarDependencyDirection` 守住。
2. 在命令 goroutine 上调用 `WaitEntityProjection`。
3. 在业务池调用 `ManagerAccess.Unload`。
4. defer 撤销屏障。

屏障在 `reserve` 的同一个临界区里检查（`checkUnloadingEntitiesLocked`）。所以登记之后写到这个实体的记录，一定在进 WAL 之前就以 `coredata.ErrEntityUnloading` 被拒绝，Nest 回滚。这是“第 2 步之后内存等于库”一直成立的唯一原因。

不能改成先登记屏障再等锁，那样持有实体的在途事务会被拒绝。也不能省掉第 1 步的锁或第 2 步的等待。去掉锁，`TestEntityUnloadWaitsForOrRefusesATransactionHoldingTheEntity` 会失败；去掉等待，`TestEntityUnloadDrainsProjectionsRefusesWritesThenColdLoadsTheSameState` 会失败。

失败时都不卸载，并撤销屏障：

| 情况 | 错误 |
| --- | --- |
| 取锁超时、另一次卸载正在进行、Remote 所有权不稳定 | `ErrEntityUnloadBusy` |
| 等投影超时 | `ErrEntityUnloadTimeout` |
| `AutoPersist=false` | `ErrEntityUnloadNotPersistent` |

这些错误不包裹 ctx 错误。否则 admin 审计会把它记成 unknown，而实际结论是确定的。

在业务 worker 上调用 `UnloadEntity` 会直接返回 `fctx.ErrBlockingInBusinessWorker`。

admin 命令在 [admin.go](../../../framework/dataengine/engine/admin.go) 的 `RegisterAdminCommands`，wiring/dataengine 的 Mod 在 Provide 时注册。`entity.kick` 在 [gateway/admin.go](../../../infra/network/gateway/admin.go)（`PlayerRuntime.CloseSessions`），由 wiring/gate 的 `RegisterPlayerAdminCommands` 注册；GameIngressMod 和生成的嵌入 TCP Mod 在 Provide 时调用它。

### 10. 投影写法

实现在 [mongo_store.go](../../../framework/dataengine/engine/mongo_store.go) 的 `applyPut` 和 [mongo_projection.go](../../../framework/dataengine/engine/mongo_projection.go) 的 `batchMutationModel`。

Put 是整文档替换，有两条路径：

| 路径 | 写法 |
| --- | --- |
| 单条（快路和事务内） | `FindOneAndUpdate(版本条件, [{$replaceWith: {$literal: doc}}], upsert, 返回新文档)` |
| 批量 | `ReplaceOne` upsert 模型 |

同一条 mutation 经两条路径存下的文档必须相同，都等于 WAL 里的 `Data` 加上 `_version`、`_schema`、`_last_tx`。

**`$replaceWith` 的参数是聚合表达式，必须包 `$literal`。** 不包的话，以 `$` 开头的业务字符串会被当成字段路径或变量求值：

- `"$name"` 让字段消失，或者取到旧文档的值。
- `"$$ROOT"` 变成整份旧文档。
- 单独的 `"$"`、未定义的变量 `"$$foo"` 让投影报错，并一直重试。

Patch 和删档墓碑是普通的 `$set` / `$unset` 更新文档，值按字面量写入，不受影响。saga 冷副本的门控替换同样包了 `$literal`（[cold_copy.go](../../../framework/saga/cold_copy.go) `coldCopyUpsert`）。今后在管道更新或聚合表达式里放业务数据，也要包 `$literal`。

没有改用 `FindOneAndReplace`。它能保留版本过滤、upsert、返回新文档和 `classifyNoMatch`，但 `ICollection.FindOneAndReplace` 没有 upsert 选项，要扩接口。收益只是不依赖管道更新；管道更新从 MongoDB 4.2 起支持，版本下限见设计篇的“准备 MongoDB”一节。

测试替身 [mongotest.go](../../../infra/storage/mongo/mongotest/mongotest.go) 的 `applyPipeline` 按服务器规则对 `$replaceWith` 的参数求值：支持字段路径、`$$ROOT` / `$$CURRENT` 和 `$literal`，其余运算符报 `ErrUnsupported`。不要退回“参数当字面量存”，否则单元测试看不见这类缺陷。

回归用例：`TestMongoStorePutStoresDollarStringsVerbatim`（替身）；`TestRealMongoPutStoresDollarStringsVerbatim`（[mongo_store_integration_test.go](../../../framework/dataengine/engine/mongo_store_integration_test.go)，真实副本集，`-tags integration`）；`TestReplaceWithEvaluatesExpressionsLikeTheServer`（替身自身）；saga 的 `TestRealMongoColdCopyVersionGate`（`last_error` 以 `$` 开头）。

### 11. Mongo 部署前提

启动时不强制检查版本。部署前提分两处检查：

| 检查方 | 检查项 |
| --- | --- |
| Mongo Mod 启动，经 [driver/client.go](../../../infra/storage/mongo/driver/client.go) 的 `ValidateDeployment` | 拒绝单机部署（`mongo.require_replica_set` 为 `true` 时）和不支持会话的服务端 |
| 运维工具 [cmd/mongocheck](../../../cmd/mongocheck/check.go) 的 `Evaluate`，只读 | 版本、FCV、`transactionLifetimeLimitSeconds`、存储引擎 |

`Evaluate` 的判定和[设计与使用](../guide/03-dataengine.md)里“准备 MongoDB”一节的表一一对应，拓扑判定和 `ValidateDeployment` 用同一条规则。改判定规则时，要同步改设计篇的表。

工具的连接串只从环境变量读。驱动错误经 `describeError` 只输出服务端错误名、错误码或类别，不原样输出，因为驱动的错误文本可能含主机和连接串片段。单测在 `cmd/mongocheck/check_test.go`，覆盖判定边界、错误脱敏、连接串不从命令行读。

### 12. 新建实体落库与冷加载补空

两条规则：

- 新建的持久实体本身就落库，并写齐每个 DAO。创建它的事务一个字段都没改也一样。
- 冷加载时，缺文档的 DAO 补成空值，由这个实体的下一笔持久提交写出。上线后给已有 kind 新增 DAO 是常态，存量实体没有新 DAO 的文档。

#### Nest 里的同一处规则

[persist_change.go](../../../framework/nest/persist_change.go) 的 `includeUnpersistedDAOs`：事务第一次登记某个 DAO 时，把同一实体里版本 0（还没有持久文档）、尚未登记的 DAO 以 `AllFields` 一并登记。版本 0 的 DAO 在准备时生成整文档 Put。Remote 托管实体经同一份登记，由 `RemotePersistChangeFor` 认领：整份 payload，数据文档用 upsert 的 ReplaceOne 写。

聚合由 [entity_factory.go](../../../framework/entity/entity_factory.go) 的 `BuildEntity` 经 `bindDaoAggregate` 绑定，时机在 builder 之前，因为组件 Init 或 `OnInitFinish` 里的 setter 就可能是第一笔登记。新建和冷加载都会绑定。同一个 `entity.DaoAggregate`（按集合名排序）交给每个 DAO 的 tracker：`DaoInterface.Dirty()` 实现 `entity.AggregateMember`，生成的 DAO 用的是 [dataengine.Tracker](../../../framework/dataengine/tracker.go)。

确认每个 DAO 都有文档后调用 `MarkAllPersisted`，此后 `Tracker.Aggregate()` 为 nil，热路径只多一次原子读。版本只在提交被接受时前进，不会退回 0，标记也只置一次。

整文档登记的掩码是 `AllFields`，最高位为 1。Remote 事务记录按位另存掩码（[mongo_committer.go](../../../framework/remoteentity/mongo_committer.go) 的 `storeRemoteCommits` / `loadRemoteCommits`，回归用例 `TestMongoCommitterStoresEveryMutationMaskBitForBit`）。如果原样存 uint64，BSON 会报 `overflows int64`，结果是记录已经持久而投影永远失败。

版本 0 的 DAO 有两种来源：新建和冷加载补空。

#### 新建

[rollback.go](../../../framework/nest/rollback.go) 的 `CaptureCreatedEntity` 捕获新实体时调用 `includeCreatedEntity`，所以创建它的事务没改任何字段也会写齐全部 DAO。

谁来捕获，按入口分（[manager_factory.go](../../../framework/entity/manager_factory.go) 的 `Create`）：

| 入口 | 捕获者 | 行为 |
| --- | --- | --- |
| Guard 上绑定了 `CreatedEntityCapturer`：Nest handler 内，包括 handler 里的 detached / isolated 事务 | 该事务 | 事务回滚时撤销发布，不落库 |
| 没有捕获者，kind 落库且不是 Remote 托管 | `EntityManager` 注册的 `CreateAdmitter`（[entity_create.go](../../../framework/dataengine/engine/entity_create.go) 的 `entityCreateAdmitter`） | 开 Guard 作用域，用 `RunIsolatedTransaction`（strict）把事务绑成捕获者，再 `CreateInScope`。提交被接受后才返回、才放锁。会等 WAL，业务 worker 上以 `fctx.BlockingError` 拒绝；结果未知时 fail-stop，和删除准入相同 |
| memory 快路径 handler（rollback=none、durability=memory） | handler 期间绑在 Guard 上的 `memoryHandlerCreates` | 新建持久实体返回 `ErrMemoryTransactionPersistentWrite`，并撤销发布 |
| 有 RollbackTx 的 memory 事务 | 该事务 | 按 `refuseMemoryPersistentWrite` 在提交点整条拒绝，撤销这次新建 |

`entityCreateAdmitter` 由 `Runtime.Start` 和加载器、删除门一起注册，停机时注销。装了准入门时，在没有捕获者的作用域上直接对持久 kind 调用 `CreateInScope`，返回 `entity.ErrPersistentCreateOutsideTransaction`，不会悄悄只发布到内存。

失败的新建不留下 DAO 写。聚合在 builder 之前绑定，组件 Init 或 `OnInitFinish` 里的 setter 已经在当前事务登记。如果新建在被捕获之前失败（构建、取锁、TryAdd 发布），[manager_factory.go](../../../framework/entity/manager_factory.go) 的 `abandonCreated` 会调用 `CreatedEntityCapturer.BeginCreatedEntityBuild` 取得的入口，由 `RollbackTx.abandonCreatedEntityBuild` 撤销构建期间以这些 DAO 登记的修改。业务吞掉错误时，事务照常提交其余修改，库里没有失败的实体。构建还留下了自身 DAO 以外的持久登记时，无法逐项撤销，事务带着 `nest.ErrFailedCreateLeftEffects` 整条回滚。准入门路径本来就把错误上抛，整条回滚。

事务外新建由框架补一笔持久事务，而不是要求必须在事务内创建、事务外报错。原因是生成的登录建号和服务 Init 里的 `EnsureWorld` 都在 Nest 之外调用 `GetOrCreate`，报错会让这两条正式路径编译通过、运行失败。代价是这类调用多一次 strict WAL 等待，每次新建是一条独立的 WAL 记录，之后的修改是第二笔。

#### 冷加载补空

[entity_repository.go](../../../framework/dataengine/engine/entity_repository.go) 的 `readAggregate` 在一次一致性读里分类：

| 读到的文档 | 结论 |
| --- | --- |
| 全部缺失 | not found。Remote 托管实体先查元数据墓碑 |
| 没有活文档，有墓碑 | deleted。删档之后才加的 DAO 没有墓碑，不能因此把删过档的实体当作部分存在而复活 |
| 活文档和墓碑混在一起 | corrupt |
| 至少一个活文档，其余缺失 | 缺的 DAO 用 builder 给出的初值补上（`filled`，版本 0，不校验 schema、不水合）。Remote 托管实体此时还查元数据墓碑，删过档的按 corrupt 拒绝 |

`reportFilledDAOs` 对每个补上的 DAO 计一次 `dataengine.aggregate.dao_filled.total{kind,collection}`，并打一条 WARN，带 kind、实体 ID 和集合名。

读路径不写库。补上的 DAO 随这个实体的下一笔持久提交写出。没有下一笔提交，就一直没有文档，下次加载再补、再计数。

补空选择“下次持久提交时一起写”，而不是加载后立即补写。读路径要写库，就得在 I/O 阶段起事务，和卸载、重载、投影屏障交错。补上的初值和“没有文档”在下次加载时等价，延后写不丢信息。丢写或误删被静默补空的风险，由 WARN 和计数器暴露：新增 DAO 后每个存量实体各出现一次，其余时候应该为零。

#### 边界

- handler 之外的 `RunDetachedTransaction` 里新建：新建那笔事务独立提交，外层随后回滚也不会撤销新实体。外层没有能把新实体锁持到提交的 Guard 作用域。
- Remote 托管 kind 在 Nest 之外新建不经准入门，因为 Remote 持久写只能走消息声明的批次。它照旧在第一笔 Remote 批次提交时写齐。
- handler 内新建的 Remote 托管实体经 `CaptureEntities` 的 `remoteBatchCovers` 判断。不在本消息的批次里时返回 `ErrDurableRemoteWriteUnsupported`，捕获失败让事务整条回滚、撤销发布（回归用例 `TestCreateInHandlerRefusesARemoteEntityTheMessageDidNotDeclare`）。
- 没有 DataEngine（没注册准入门）时，事务外新建只在内存里。
- tracker 没实现 `AggregateMember` 的手写 DAO（自己用 `AddMutation` 落库）不参与写齐，由写它的代码保证。
- `noPersist` 实体不绑定聚合。

#### 回归用例

- [entity_repository_test.go](../../../framework/dataengine/engine/entity_repository_test.go) 的 `TestNewEntityIsStoredWithEveryDAOByItsCreatingTransaction`、`TestColdLoadFillsADAOAddedAfterTheEntityWasStored`。用正式 Nest、文件 WAL 和 Mongo 替身，覆盖：handler 内改字段和不改字段、handler 外 detached、事务外、回滚、memory handler、初始化写了 DAO 后失败（handler 处理错误、事务外经准入门）；旧版本 kind 写入后升级重启补空，并由下一笔提交写出；删过档不复活。每例都用全新的仓库冷加载。
- `TestEntityRepositoryFillsMissingDAOsOfAStoredAggregate`：四种分类和 Remote 元数据墓碑。
- [persist_change_test.go](../../../framework/nest/persist_change_test.go)：`TestNewEntityFirstPersistentCommitWritesEveryDAO`、`TestColdLoadedEntityNextCommitWritesTheFilledDAO`、`TestCapturedNewEntityWritesEveryDAOWithoutAnyChange`、`TestMemoryHandlerRefusesToCreateAPersistentEntity`、`TestNewEntityAggregateRegistrationRollsBackWithTheTransaction`、`TestNewRemoteEntityFirstCommitClaimsEveryDAO`。
- [entity_factory_test.go](../../../framework/entity/entity_factory_test.go)：`TestBuildEntityBindsTheDAOAggregateForPersistentEntities`、`TestEntityManagerCreateOutsideATransactionGoesThroughTheCreateAdmitter`。
- 真实 Mongo 的生成工程用例：`TestGeneratedDataEngineCreatedEntityWritesEveryDAOAndReloads`（handler 内只改 wallet、不改、事务外新建；async / strict / pipelined；重启后冷加载）和 `TestGeneratedDataEngineColdLoadFillsADAOAddedLater`。

### 13. 交出实体

`Runtime.HandOffEntity` 的实现在 [entity_handoff.go](../../../framework/dataengine/engine/entity_handoff.go)，用法见[设计与使用](../guide/03-dataengine.md)的“交出实体”一节。它建立在第 9 条的卸载屏障上，只加了入口，不改 `UnloadEntity` 和投影路径。

五步的顺序不能调换：

1. 立进行中屏障。和运维卸载用同一张表（`beginEntityUnload`）：实体常驻在内存时经 `raiseUnloadBarrier` 持实体锁登记，不常驻时直接登记。这一段里的写入拿到可重试的 `coredata.ErrEntityUnloading`。交出、`Release`、运维卸载在同一个实体上靠它互斥，后来者得到 `ErrEntityUnloadBusy`。
2. `WaitEntityProjection` 排空投影。
3. `waitProjectedRecordsConfirmed` 等 checkpoint。
4. 在业务池卸载此刻常驻的实例。
5. `holdEntityHandOff` 在 `heldMu` 下登记交出屏障（`Projector.handedOffEntities`），然后才撤掉进行中屏障。两张表有重叠，准入处没有空档。

`reserve` 在同一个临界区里先查卸载屏障，再查交出屏障（`checkHandedOffEntitiesLocked`；没有交出时只是一次空表判断）。所以交出进行中的实体先拿到可重试错误，交出成立之后才是 `ErrEntityHandedOff`。

#### 为什么要等 checkpoint

第 7 条说 checkpoint 之外没有读者依赖它，这在“只有本进程写这份文档”时成立。交出之后有了第二个写者。快路记录处在“已投影、checkpoint 未确认”时，如果文档被第二个写者推进了，重放就是 fatal：`classifyNoMatch` 会比较 `_version` 和 `_last_tx`。

刻画用例是 `TestUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`（替身）和 `TestRealMongoUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`（真实副本集）。同一进程的下一轮回放、重启后的启动排空都会 fatal；没有别的写者时重放是幂等的；写了事务标记的记录重放安全。

并行窗口里别的通道失败时，快路记录可以长时间停在“已投影、未确认”，不只是崩溃那一瞬间。

#### 第 3 步怎么等

投影完成后，投影器不再记录事务属于哪个实体。所以第 3 步取“此刻已投影、未确认”的全部事务，也就是在 `admitted` 里、不在 `pendingTransactions` 里的那些。两张表都在 `heldMu` 下，后者是前者的子集。然后每 2 ms 轮询一次，直到它们都离开 `admitted`。`acknowledge` 只在 `WAL.Ack` 成功后把事务移出。

调用方持有屏障并已经排空，所以这个实体的记录此刻要么已确认，要么就在这个集合里。集合大小以一轮回放读取的记录数为上限（`replayReadRecords`），和积压无关。checkpoint 按 WAL 顺序前进，多等的只是本来就排在前面或同一轮里的记录。

这一步只读登记：不驱动回放，不改 checkpoint 时机，也不在 checkpoint 路径上加通知。轮询里只查 fatal、WAL terminal 和关闭（`confirmationStopped`），不查 `WAL.Healthy`，因为它要读目录。

#### Release

交出期间不拦加载，`unload_resync` 或任何访问都能把实体读回来。这期间的实例只读，并且可能落后于库。所以 `Release` 不只是撤屏障：

1. 在进行中屏障下，等这个实体在途的冷加载落定（`EntityRepository.awaitLoadFlight`）。
2. 在业务池卸载常驻的实例（`unloadResident`）。卸载不掉时返回 `ErrEntityUnloadBusy`，屏障保持。
3. 按令牌撤销交出屏障。旧返回值里的令牌对不上，不会解除之后的另一次交出。

重复交出走同一个流程：再卸载一次，`holdEntityHandOff` 返回原来的令牌。

屏障只在内存里，重启后实体归谁由调用方的权威来源回答。Remote 托管实体直接拒绝（`ErrEntityHandOffUnsupported`），因为保持中的屏障会挡住 Remote 自己的收尾记录。

#### 守护各步骤的用例

[entity_handoff_test.go](../../../framework/dataengine/engine/entity_handoff_test.go)：

| 改动 | 会失败的用例 |
| --- | --- |
| 去掉第 3 步 | `TestEntityHandOffWaitsForTheCheckpointToCoverItsRecords`、`TestEntityHandOffAcrossShutdown` |
| `Release` 不卸载 | `TestEntityHandOffKeepsRefusingWritesUntilReleased`、`TestEntityHandOffWithSubscribersReloadsButKeepsRefusingWrites` |
| 去掉第 4 步 | 五条用例 |
| 不比较令牌 | `TestEntityHandOffRepeatedAndReleasedTwice` |

### 14. 常驻实体

常驻实体是 `lifetime=resident` 的实体，规则在 [framework/entity/resident.go](../../../framework/entity/resident.go)。

把实例移出内存的唯一入口是 `EntityManager.Destroy`。例外是事务内新建被撤销的 `revokeCreated`，那时实体从未提交。`refuseResidentUnload` 在取锁之前检查：`deleteFromDB=false`、实例的 `Lifetime()` 是 resident、并且 ctx 没有 `entity.WithResidentRelease` 许可时，返回 `entity.ErrEntityResident`，打 WARN，并计 `entity.resident_unload_refused_total{kind}`。

带许可的调用方只有三处，不要增加：

| 调用方 | 场景 |
| --- | --- |
| `unloadResident` | 交出和 `Release` 时的卸载 |
| `deferEntityDelete` | 删除准入之后的收尾 |
| `unloadEntity(allowResident=true)` | `RefreshEntity` |

各入口对常驻实体的处理：

- `UnloadEntity` 在立屏障之前就拒绝常驻实例，不挡写入，也不排空。
- `RefreshEntity` 卸载后经 `reloadEntity` 载回。`reloadEntity` 调用 `access.Get`，和按需加载走同一个共享冷加载。常驻 kind 此刻不在内存时直接载回；已经交出时返回 `ErrEntityHandedOff`。
- `Release` 在撤销屏障之后，对常驻 kind 同样载回。
- 载回失败时记 ERROR 和 `dataengine.resident_reload_total{result=error}`。`Release` 不因此失败，`RefreshEntity` 返回错误。
- admin `entity.unload` 的 `force` 只对常驻 kind 生效，走 `RefreshEntity`。

注册期检查：`ValidateEntityRegistry` 的 `residentDaoScopeProblems` 要求常驻 kind 的每个 DAO 都是 `dbscope=sid`，否则报 `entity.ErrResidentDaoScope`。常驻和 nopersist、Remote 的冲突由 `ValidateEntityPolicy` 拒绝。

回归用例：

- entity：`TestResidentEntityStaysInMemory`、`TestValidateEntityRegistryRejectsAResidentKindWithAGlobalDao`
- engine：`TestResidentEntityUnloadIsRefusedAndForceRefreshesIt`、`TestResidentEntityIsHandedOffAndReloadedOnRelease`、`TestDataEngineDeleteFinalizesAResidentEntity`
- 真实副本集：`TestRealMongoResidentEntityRefreshAndReloadAfterAbortedHandOff`（[entity_handoff_integration_test.go](../../../framework/dataengine/engine/entity_handoff_integration_test.go)，`-tags integration`）。覆盖：运维卸载被拒；人工修库后 `RefreshEntity` 载入库里的状态；交出后另一个写者推进文档，`Release` 立刻载回那个版本并接着写。

## 2A. 聚合恢复与投影

### 冷加载一个聚合

冷加载的入口是 [EntityRepository](../../../framework/dataengine/engine/entity_repository.go) 的 `LoadEntity`。同一个 ID 的并发加载合并成一个 flight。flight 先等这个实体必要的投影完成，再进入 `loadAggregate`。

`loadAggregate` 按下面的顺序执行，前一步没有全部成功就不进入下一步：

1. `readAggregate` 在一次一致性读里读出 builder 声明的全部 DAO 文档并分类。
2. `checkAggregateSchemas` 逐个比较每个 DAO 的存储 schema 和 `Descriptor.SchemaVersion()`。
3. `hydrateAggregate` 对每个 DAO 调 `RestorePersisted`，并校验解码出的 ID 属于本实体。
4. 经 `entity.RunLocal` 回到业务池，创建并发布实体，执行 loaded hooks。

所以前一个 DAO 已经解码、后一个失败时，半个实体不会被发布。

两条恢复责任由仓库自己承担，调用方不需要补 sleep：

- `readAggregate` 的读取回调运行在数据库事务里，驱动重试时会再次执行。所有累积结果在每次进入回调时重置。
- flight 里发生 panic 时，flight 照样结束并唤醒等待者。

### 区分不存在、删过档和损坏

`readAggregate` 用 `LoadSpec.IncludeDeleted` 读到墓碑。MongoStore 默认过滤 `_deleted: true` 的文档，其他读取路径照旧只读活文档。

Remote 托管 kind 删档时，数据文档被物理删除，墓碑只留在 Remote 元数据里。所以 DAO 文档有缺失、又没有墓碑时，同一次一致性读里还会经 Store 可选的 `RemoteEntityDeleted` 查元数据墓碑。链路是 MongoStore → `remoteentity.Backend` → `MongoCommitter`，读的是 `_remote_entity_meta._deleted`。

分类规则：

| 读到的文档 | 结果 |
| --- | --- |
| 全部缺失 | `ErrEntityAggregateNotFound` |
| 全部缺失，Remote 元数据墓碑显示删过档 | `ErrEntityAggregateDeleted` |
| 没有活文档，有墓碑，其余缺失 | `ErrEntityAggregateDeleted` |
| 活文档和墓碑混在一起 | `ErrEntityAggregateCorrupt` |
| 至少一个活文档、其余缺失，Remote 元数据墓碑显示删过档 | `ErrEntityAggregateCorrupt` |
| 至少一个活文档、其余缺失 | 缺的 DAO 按 builder 初值补空，见第 2 节第 12 条 |

### WAL 记录格式

[codec.go](../../../framework/nestwal/codec.go) 的 `encodeRecord` 和 `decodeRecord` 固定 `codecVersion=7`。版本不对的记录在解析记录体之前就被拒绝。

格式校验不保证尾部截断安全。WAL 的文件恢复、fsync 和 checkpoint 各有自己的守卫。

### 按实体分片并行投影

实现在 [projector_parallel.go](../../../framework/dataengine/engine/projector_parallel.go)。

通道数是 `ProjectorOptions.ProjectionWorkers`，配置键 `dataengine.projection.workers`。缺省 32，`1` 表示串行。配置允许 1 到 64，`ProjectorOptions` 的 0 取缺省 32。

带回执、effect 或 Remote 写的记录，每条是一个 Mongo 事务，吞吐约等于“通道数 ÷ 单条事务时延”。同机联盟 Join 压测里，8 条通道约在每秒 150 次封顶，所以缺省取 32（[压测记录](../../performance/benchmarks/alliance-join-20261105/README.md)）。

通道数大于 1、并且 Store 声明了 `ParallelProjectionStore` 时，并行投影生效：

- 一轮回放最多读 `ReplayBatchRecords × ProjectionWorkers` 条记录，字节数仍受 `ReplayReadBytes` 限制。
- `planReplayWindows` 按冲突键对记录做并查集。分量数不少于 2 的段，按每个分量首条记录的位置，把整个分量分给当前记录数最少的通道。
- 通道内按 WAL 顺序用 `planProjectionSegments` 合批：普通记录走 `ProjectBatch`，特殊记录单条走 `Project`。
- 任一 mutation 的 `Key.ID == 0` 的记录是屏障，独占一个串行段。
- 整段记录互相冲突时，走原来的串行路径，快路和立即确认都不变。

冲突键：

| 冲突键 | 什么时候加 |
| --- | --- |
| 文档 `_id` | 每条 mutation 都加。同 ID 不同集合的文档也会串在一起 |
| 回执身份 `Namespace/ID` | 每个回执 |
| effect ID | 每个 effect |
| 事务 ID | 每条记录 |
| effect 顺序类 | `effect_order: wal` 时，全部带 effect 的记录共享一个。缺省不加，见下面“effect 顺序范围” |
| Remote 顺序类 | Store 没有声明 Remote 适配器可以并发调用时，全部 Remote 记录共享一个 |

修改这部分代码时，要保住下面五条不变量：

1. 冲突键有交集的记录只在同一条通道里，按 WAL 顺序投影（`planParallelWindow`）。
2. 单 mutation 快路不写事务标记。只有“本窗口里它的全部键都不再出现”的独占单条记录才能走快路（`fastPath`），其余进 `ProjectBatch` 写标记。逐条退回时，如果一条不是末条的快路记录成功了，这条通道就此停下（`truncated`），这一轮回放只确认到前缀。
3. 每条通道的第一个单元总会发出。之后任一通道失败，就不再补发新单元，已发出的单元等它返回。每个失败单独经 `isFatalProjection` 判定。
4. 窗口结束时只 ack 连续成功的前缀。前缀之后成功的记录，靠事务标记在下一轮或重启后幂等重放。
5. 成功单元的收尾（完成通知、`OnEffectsStaged`、计数）和串行路径共用 `finishProjectedUnit`。`OnEffectsStaged` 可能被多个通道并发调用。

通道是静态分配的，不逐条补位。一个慢单元只拖住它所在的通道和本窗口的确认。

测试在 [projector_parallel_test.go](../../../framework/dataengine/engine/projector_parallel_test.go) 和 [projector_remote_test.go](../../../framework/dataengine/engine/projector_remote_test.go)。真实副本集用例 `TestRealMongoParallelProjectionReplaysSuccessfulSuffixAfterRestart` 要加 `-tags integration`。

### 持久键与未知键

生成 DAO 的持久文档结构体 `<dao>PersistDoc` 是持久键的唯一声明，键取自定义里必填的 `store` 键。

`RestorePersisted` 在 schema 校验之后、解码之前调用 [StoredKeySet.WarnUnknown](../../../framework/dataengine/stored_keys.go)。它逐个读文档元素，不解码值：

- 库里有、结构体里没有的键，同一个 DAO 的同一个路径每个进程打一次 `slog.Warn`。
- 每次出现都计入 `dataengine.dao.unknown_stored_key.total{dao}`。
- 不拒绝加载。顶层以 `_` 开头的元数据键和缺失的键不报。

这些键**不读入**。持久文档结构体没有接收未知键的字段，解码器忽略它们，DAO 内存里也没有。结果是：

- 整文档写回会把它们从文档里去掉。整文档写回包括存储层的 Put（`$replaceWith` 和 ReplaceOne）以及 Remote data 信封替换。
- 单字段补丁只 `$set` 自己的键，旧键留在库里，但不再被读取。

版本条件、冲突分类和墓碑语义都不受影响。框架不提供清理入口。改名或删字段之前，保留原来的 `store` 键，或者先离线迁移，做法见[业务 schema 变更](../SCHEMA-MIGRATION.md)里“库里多出来的旧键”一节。

### effect 顺序范围

`ProjectorOptions.EffectOrder` 决定带 effect 的记录之间按什么范围保持 WAL 顺序。配置键 `dataengine.projection.effect_order`，取值 `entity` 或 `wal`，缺省 `entity`。配置加载时按 `enum` 声明拒绝其他取值；`NewProjector` 对空值取 `entity`，对未知值报错。

它只影响并行投影的冲突键（`projectionConflictKeys` 里的 `conflictScope.effectsInWALOrder`）：

| 取值 | 行为 |
| --- | --- |
| `entity`（缺省） | 带 effect 的记录只靠本来就有的实体键、回执键、effect ID 键和事务键串行。写同一实体、共享回执、同一 effect ID 的记录仍按 WAL 顺序投影和暂存。写不相干实体的记录分进不同通道并行投影，进 outbox 的先后（`available_at` 取暂存时刻）可能和 WAL 不同。一个窗口内乱序的范围不超过一轮读到的记录数（`batch_records × workers`） |
| `wal` | 全部带 effect 的记录共享 `effectOrderKey`，彼此按 WAL 顺序逐条投影，effect 暂存顺序和 WAL 相同。只给依赖“不同实体的 effect 按 WAL 顺序暂存”的进程打开 |

两种取值下都不变的规则：

- checkpoint 只确认连续成功的前缀。
- 前缀之后已投影的记录靠事务标记幂等重放。`MongoStore.Project` 在投影事务里先查标记，不会重复暂存 effect。
- `OnEffectsStaged` 只是唤醒提示。
- `workers: 1` 时全部串行，两种取值没有区别。

放宽到 `entity` 对 outbox 各条路径的影响：

| 路径 | 是否假设全局单调 | 放宽后 |
| --- | --- | --- |
| DataEngine effect outbox（[outbox_store.go](../../../framework/dataengine/engine/outbox_store.go)） | 否。没有序号和游标：每次 `Claim` 从头按 `available_at, _id` 查到期且没有有效租约的文档（一批三次往返，见第 6A 条），`Ack` / `AckMany` 删除文档，`Nack` 改 `available_at` | 晚暂存、`available_at` 较早的文档在下一次认领时就会被查到，不会漏。`_id` 就是 effect ID，重放靠事务标记不重复暂存，发布侧用 effect ID 作 JetStream MsgID 去重 |
| Remote 提交 outbox 恢复扫描（`MongoCommitter.PendingRemoteCommitPage`，游标 `created_at, _id`） | 游标只在一次扫描内使用（见 `IRemoteCommitOutboxPager` 的注释），下一次扫描从头开始。`created_at` 是写入时的墙钟，不是 WAL 位置 | 不受 effect 顺序影响。不带 effect 的 Remote 记录本来就按实体并行投影。一次扫描里错过的提交，会在下一次扫描（补发循环的 dirty 重扫、启动恢复）里被看到 |
| outbox 积压采样（`Backlog`：计数和最老的 `created_at`） | 否 | 只影响 `OldestAge` 读数的先后，不影响正确性 |

仓内的 effect 消费者都不依赖“不同实体之间的 effect 按 WAL 顺序”，所以生成的配置都不打开 `wal`：

| 消费者 | 为什么不依赖跨实体顺序 |
| --- | --- |
| saga 启动中继 `SubscribeNestStarts`（`saga.start`，`framework/saga/nest_start_consumer.go`） | `Workers` 可以并发，注释写明不保证回调顺序。`StartSaga` 按 saga 身份幂等，写按版本 CAS |
| 通用订阅 `wiring/dataengine.SubscribeEffects` 和 `roost add effect` 生成的骨架 | 共享 durable，`MaxAckPending` 缺省 256 条并发在途，失败重投。Mongo inbox 按 EffectID 去重。框架从来不承诺 effect 的全局顺序，[Nest 事务、WAL 与 Outbox](../NEST_TRANSACTION_WAL.md) 只承诺至少一次和按 `Effect.ID` 去重 |
| mailbox/profile 模块的 `mailbox.profile_reward` → 升级邮件 | 每条 effect 独立发一封邮件，按 EffectID 幂等。同一玩家的 effect 属于同一实体，仍按 WAL 顺序 |
| game-demo 的 `activity.phase_due` → `NotifyPhaseDue`（`activity.go`） | 只由 World 实体发出，同实体有序。inbox 去重，`NotifyPhase` 按 game sid 幂等，迟到或重投都答“已报告” |
| 联盟服务（`modules/alliance`） | 联盟写入不记录 effect，也不消费 effect。成员通知、预约期限、跨实例宣战的对方一侧，都由服务层在写答复之后直接做。发起联盟操作时 `saga.EmitStart` 写的是 saga 启动 effect，归第一行的 saga 启动中继 |
| 游戏服接收联盟通知（`modules/alliance` 生成的 `game/modules/alliance/runtime/notices.go`） | 走总线消息，不是 effect。尽力而为，容忍乱序 |
| genre 夹具（`scripts/testdata/*`）、`service/`、`gameplay/` | 没有 `nest.Emit`，也没有 effect 消费者 |

### effect 消费者的进程内并发

`wiring/dataengine.SubscribeEffects`（[effects.go](../../../wiring/dataengine/effects.go)）在一个进程里按信封 `Key` 并发处理 effect。

| 规则 | 内容 |
| --- | --- |
| 并发度 | `EffectConsumer.Workers`。不写时取 `dataengine.effect_consumer.workers`，缺省 16，范围 1 到 1024，配置加载时校验一次。`Workers` 为负数时拒绝订阅。`1` 表示在回调里同步处理、不推迟结算。传输不支持推迟结算（`DeferSettle == nil`，测试替身）时同样逐条处理 |
| 顺序 | 同一 `Key` 的 effect 在本进程按到达顺序逐条处理：前一条的 handler 返回并结算之后，才开始下一条。不同 `Key` 并发，同时在跑的 handler 不超过 Workers。`Key` 为空的 effect 各自处理，不和任何 effect 排序，因为没有实体可排，串成一条会让所有无 Key 的 effect 互相挡住 |
| 派发 | 回调解开信封（解不开就 Term），取一个在途名额，用 `JetStreamMsg.DeferSettle` 推迟结算，交给 [worker.KeyedDispatcher](../../../infra/base/worker/keyed.go) 后返回，nats.go 接着投下一条。派发的任务等一个 worker 名额，跑 inbox 事务，按结果 `settle` |
| 准入上界 | 已接纳但未结算（排队和在跑）的 effect 不超过消费者的 `MaxAckPending`，缺省 256，和 broker 侧的在途上限是同一个数。满了以后回调停在准入处等一条结算（背压）：这条既不确认也不 nak，nats.go 不再投后面的。订阅 Stop（handler ctx 取消）时，这条按 ctx 错误 nak 交还 broker |
| AckWait | 排队期间每 AckWait/2 发一次 in-progress（[fnats.KeepInProgress](../../../infra/network/nats/jetstream.go)，和总线 JetStream RPC 共用）。排队超过 AckWait/10 的，开始处理前再发一次，所以 broker 侧的重投期限不早于 handler 期限（AckWait，从开始处理算）减 AckWait/10。handler 开始之后不再发心跳 |
| 不变的部分 | inbox 事务、按 EffectID 去重、至少一次、ok / duplicate / retry / poison 计数和 Term 规则，以及 App 停机时 Drain 等全部推迟的结算完成（订阅的 `Closed`）。handler panic 只结束这一条（nak 重投），同 Key 后面的照常处理 |

几个设计取舍：

- 按 Key 排队，而不是哈希到固定 worker。handler 会同步调用别的服务，固定 worker 会让一个慢实体挡住同一 worker 上的其他实体。`KeyedDispatcher` 和总线 RPC 按顺序键派发用的是同一份实现（[rpc_dispatch.go](../../../infra/network/bus/rpc_dispatch.go)）。
- 准入满了选择等，而不是 nak。被 nak 的那条要退避之后才重投，同一实体后面的 effect 会先被接纳，顺序就乱了。
- handler 开始之后不发心跳。卡住的 handler 照样在 AckWait 之后被 broker 重投，不会被心跳无限续命。

测试在 [effects_test.go](../../../wiring/dataengine/effects_test.go)，替身按 nats.go 的方式逐条投递，并支持 `DeferSettle`。

经 `SubscribeEffects` 的仓内消费者，在“同 Key 有序、不同 Key 并发”下都成立，Key 都是实体：

| 消费者 | Key | 说明 |
| --- | --- | --- |
| mailbox/profile 模块的 `mailbox.profile_reward` → 升级邮件 | 玩家 ID | 每条独立发一封邮件，`RequestID` 等于 EffectID，幂等。同一玩家仍按到达顺序 |
| `roost add effect` 生成的骨架 | 业务传给 `Emit<Topic>(key, …)` 的 key | 骨架注释和 `roost help effect` 写明“同 Key 有序、不同 Key 并发、无 Key 不排序、跨副本不保证” |

不经 `SubscribeEffects`、因此不受影响的：saga 启动中继 `SubscribeNestStarts` 有自己的 `Workers`，本来就不保证顺序；game-demo 的 `activity.phase_due` 用 `nestwal.SubscribeJetStreamEffects` 直接订阅，仍在回调里逐条处理。

### effect 持久性与顺序

effect 有两个维度：持久性由生产方声明（reliable 或 best_effort），消费顺序由消费者选（entity 或 none）。

best_effort 用来省掉只为发一条尽力而为通知而付出的可靠链路成本。一条可靠 effect 要经过 outbox 查重和插入、认领和删除、消费方 inbox 事务，在联盟 Join 这类请求里，约 22 条 Mongo 命令中有约 5 条花在它上面。

#### 在生产方声明持久性

持久性写在 `nest.Effect.Delivery` 上，它等于 `dataengine.Effect.Delivery`。取值 `EffectReliable`（零值，缺省）或 `EffectBestEffort`。

声明放在 Effect 上，而不是消费者配置里。原因是 `nest.Emit` 是唯一的生产入口，回滚、提交被拒、结果未知都在事务里判定，只有生产方知道一次写什么时候不会再丢。生成器在 effect 文件里把它声明成 `Delivery<Topic>` 常量，`Emit<Topic>` 带上它，消费者骨架引用同一个常量，两端只有一处声明。

reliable 的链路是：effect 进 CommitRecord，投影事务把它暂存进 outbox，发布到效果流，消费方的 Mongo inbox 按 EffectID 去重。投递语义是至少一次。

#### best_effort 的发送时机

实现在 [rollback.go](../../../framework/nest/rollback.go) 的 `Emit` / `scheduleBestEffort` 和 [execution.go](../../../framework/nest/execution.go) 的 `commitDurable` / `commitPipelined`。

best_effort effect 不进 CommitRecord，`ValidateCommitRecord` 会拒绝记录里的非 reliable effect。它没有 outbox、inbox 和回执，不产生额外的 Mongo 命令。

发送点就是这次写的持久点，和 `AfterCommit` 同一时刻、同一条路径：

| 事务 | 发送时机 |
| --- | --- |
| strict | WAL fsync 成功、Guard 解锁之后 |
| 带 Remote 批次 | Remote 持久结论之后。`remoteWriteBatch.Commit` 等到投影器的权威确认，和答复调用方同一时刻。它不挂在本地 WAL fsync 上，因为被 fence 的旧 owner 的 WAL 写可能永远到不了权威 |
| pipelined | 票据持久（durable LSN 越过）之后 |
| async | 一旦 Emit best_effort，这次事务升为 strict。async 的提交点早于 fsync，按它发出的通知可能对应一条丢掉的写 |
| memory | 没有持久变更，Commit 成功即发 |

原则是绝不通知一个可能丢掉的改动。回滚、提交被拒（`ErrCommitRejected`）、结果未知都不发，因为回调只在 Commit 成功的路径上登记。提交器不实现 `nest.BestEffortEffectPublisher` 时，这次提交以 `ErrBestEffortPublisherRequired` 被拒，不会静默丢弃。

#### best_effort 的发送和丢失

[wiring/dataengine](../../../wiring/dataengine/effects_best_effort.go) 的 Mod 实现 `PublishBestEffort`。它只入队，因为回调可能在快池上，不能等。队列容量是 `dataengine.effects.best_effort_queue`，缺省 8192。一个后台 goroutine 经 core NATS 发到 `<dataengine.effects.subject_prefix>_best_effort.<topic>`。这个主题必须在效果流的 `<prefix>.>` 之外，否则会被 JetStream 存下来。

best_effort 是至多一次。下面这些情况都会丢，计数是 `dataengine.effects.best_effort_total{result}`：

| 情况 | `result` |
| --- | --- |
| 持久之后、发出之前进程崩溃 | 无计数 |
| 停机开始后才入队 | `stopped` |
| 队列满 | `dropped` |
| 连接断开或发送失败 | `failed` |
| 进程没有装 NATS。每次入队打 WARN，不让事务失败 | `unavailable` |
| 此刻没有订阅者 | `published`（发出去了，但没人收） |

停机前已入队的 effect 在停机 ctx 内发完。ctx 先到时，剩下的随 NATS 连接关闭而发送失败。

所以 best_effort 只用于“丢了有别处补”的通知。仓内目前没有 best_effort 的生产方，两种模式留给业务服务使用。

#### 消费 best_effort

`EffectConsumer.Delivery` 必须和生产方一致。best_effort 订阅是 core NATS 队列订阅，队列组就是 `Durable`，没有 inbox，也没有重投：

- handler 出错或 panic 只记日志，计入 `dataengine.effect_consumer.handled_total{consumer,result="failed"}`。信封解不开计 `poison`。
- 生命周期和 `SubscribeEffects` 相同：登记成 App 输入，`Drain` 等在跑的 handler 结束。
- `Stop` 和 `Drain` 都是先关接纳，再等全部已接纳的回调返回，然后才关闭 `Closed`。`Workers` 为 1（回调在 nats.go 投递 goroutine 上就地处理）时也一样。
- `Stop` 立即关接纳，之后到达的消息计 `stopped`，不调 handler。
- `Drain` 先排空 nats.go 已缓冲的消息，再关接纳。

#### 消费顺序

`EffectConsumer.Order` 对两种持久性都适用：

| 取值 | 行为 |
| --- | --- |
| `entity`（缺省，空值同） | 同一 Key 按到达顺序逐条处理，不同 Key 并发，即上一节的规则 |
| `none` | 不按 Key 排队（走 `KeyedDispatcher` 的空键），只受 Workers 上限 |

全局顺序只能在生产端用 `dataengine.projection.effect_order: wal` 得到，消费者选不了。

测试分布：

- [transaction_test.go](../../../framework/nest/transaction_test.go)：`TestBestEffortEffectIsPublishedOnlyAfterTheCommitIsDurable`、`TestBestEffortEffectIsNotPublishedWithoutACommit`。
- [pipelined_commit_test.go](../../../framework/nest/pipelined_commit_test.go)：`TestBestEffortEffectWaitsForThePipelinedTicket`。
- [effects_test.go](../../../wiring/dataengine/effects_test.go)：`TestSubscribeEffectsWithOrderNoneDoesNotQueueByEntity`、`TestSubscribeEffectsBestEffortHasNoInboxAndNoRedelivery`、`TestBestEffortPublisherSendsAfterEnqueueAndDropsWhenFull`、`TestBestEffortSubscriptionClosesAfterAcceptedHandlers`。
- [create_in_handler_test.go](../../../framework/nest/create_in_handler_test.go)：`TestAFailedCreateDoesNotPublishItsEffects`，失败的创建不发 best_effort。

## 3. 修改并发、失败与恢复代码前的检查

修改之前，沿正式调用入口确认拥有者、锁和事务的作用域、准入点和释放点。明确拒绝、已经接纳、结果未知、持久确认、投影完成这几种结局，要分别给出错误和收尾责任。

改变公开类型、配置或线格式时，同时更新生成器、调用方和使用篇，免得同一个 tag 的实现和文档出现两套契约。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败，不要靠 sleep 碰运气通过。停机测试要检查在途回调和依赖的释放。持久测试要检查恢复后的数据和重复输入。外部系统的真实故障单独记录。

## 4. 源码文件与类型

<details>
<summary>需要定位代码时，展开源码文件与类型目录</summary>

### cache

| 源码 | 导出类型（定位用） |
| --- | --- |
| [atomic_local.go](../../../framework/cache/atomic_local.go) | `ExpiringStore`、`AtomicLocalConfig`、`AtomicLocalStats`、`AtomicLocalStore` |
| [grouped_local.go](../../../framework/cache/grouped_local.go) | `GroupedLocalStore` |
| [layered.go](../../../framework/cache/layered.go) | `LayeredOptions`、`LayeredStore` |
| [local.go](../../../framework/cache/local.go) | `LocalStore`、`LocalStoreOption` |
| [mirror.go](../../../framework/cache/mirror.go) | `ReplicaConfig`、`ReplicaSyncer` |
| [read_through.go](../../../framework/cache/read_through.go) | `Loader`、`ReadThroughOptions`、`ReadThroughStats`、`ReadThroughStore` |
| [redis_hash.go](../../../framework/cache/redis_hash.go) | `RedisHashKey`、`RedisHashKeyFunc`、`RedisJSONHashStore` |
| [redis_json.go](../../../framework/cache/redis_json.go) | `RedisKeyFunc`、`RedisJSONStore` |
| [redis_raw.go](../../../framework/cache/redis_raw.go) | `RedisRawJSONStore`、`RedisRawSortedSetStore` |
| [ref_hmap.go](../../../framework/cache/ref_hmap.go) | `RefHMapKeyStringFunc`、`RefHMapPatcher`、`RefHMapConfig`、`RedisRefHMapStore` |
| [replica_local.go](../../../framework/cache/replica_local.go) | `ReplicaStore`、`ReplicaLocalStore` |
| [store.go](../../../framework/cache/store.go) | `Store`、`KeyFunc`、`StaleFunc`、`ValidateKeyFunc`、`ValidateValueFunc`、`StoreConfig` |

### dataengine

| 源码 | 导出类型（定位用） |
| --- | --- |
| [databases.go](../../../framework/dataengine/databases.go) | `LogicalDatabase`、`DatabaseResolver`、`DatabaseMapConfig`、`DatabaseMapping`、`DatabaseMap`、`DatabaseMapBinder`；`NewDatabaseMap`、`ValidateDatabaseConfig`、`ErrDatabaseMapNotBound` |
| [doc.go](../../../framework/dataengine/doc.go) | 只有函数、方法或内部实现，见源码 |
| [hook.go](../../../framework/dataengine/hook.go) | `DirtyHook` |
| [load.go](../../../framework/dataengine/load.go) | `RawDocument`、`LoadSpec`、`Store`、`EntityExister`、`LoadTemplate`、`Loader` |
| [mutation_types.go](../../../framework/dataengine/mutation_types.go) | `TransactionID`、`Durability`、`MutationKind`、`DatabaseScope`、`DocumentKey`、`FieldPatch`、`Mutation`、`Effect`、`Receipt`、`CommitRecord`、`SyncFieldMeta` |
| [persist_paths.go](../../../framework/dataengine/persist_paths.go) | `PersistPaths` |
| [projection.go](../../../framework/dataengine/projection.go) | `Descriptor`、`ProjectionTicket`、`SystemCommitter` |
| [scope.go](../../../framework/dataengine/scope.go) | 只有函数、方法或内部实现，见源码 |
| [stored_keys.go](../../../framework/dataengine/stored_keys.go) | `StoredKeySet` |
| [sync_changes.go](../../../framework/dataengine/sync_changes.go) | `SyncStep`、`SyncPath`、`SyncChange`、`SyncChangeSnapshot` |
| [sync_view.go](../../../framework/dataengine/sync_view.go) | 只有函数、方法或内部实现，见源码 |
| [tracker.go](../../../framework/dataengine/tracker.go) | `Tracker`、`TrackerSnapshot` |
| [validate.go](../../../framework/dataengine/validate.go) | 只有函数、方法或内部实现，见源码 |

### dataengine/engine

| 源码 | 导出类型（定位用） |
| --- | --- |
| [admin.go](../../../framework/dataengine/engine/admin.go) | `UnloadCommand`；`RegisterAdminCommands`（`entity.unload`）、`DefaultEntityUnloadTimeout` |
| [assembly.go](../../../framework/dataengine/engine/assembly.go) | `AssemblyConfig`、`AssemblyDeps`、`Assembly` |
| [databases.go](../../../framework/dataengine/engine/databases.go) | `ErrDatabaseMappingChanged`；启动时核对映射的 `reconcileDatabaseMapping` |
| [doc.go](../../../framework/dataengine/engine/doc.go) | 只有函数、方法或内部实现，见源码 |
| [entity_copy.go](../../../framework/dataengine/engine/entity_copy.go) | `EntityCopy`、`EntityCopyDocument`、`ErrEntityNotHandedOff` / `ErrEntityCopyConflict`；`Runtime.CopyHandedOffEntity`、`Runtime.CopyForTransfer`、`Runtime.DropEntityCopy` |
| [entity_copy_fence.go](../../../framework/dataengine/engine/entity_copy_fence.go) | `CopyFence` |
| [entity_create.go](../../../framework/dataengine/engine/entity_create.go) | 事务外新建的准入门 `entityCreateAdmitter` |
| [entity_delete.go](../../../framework/dataengine/engine/entity_delete.go) | 只有函数、方法或内部实现，见源码 |
| [entity_handoff.go](../../../framework/dataengine/engine/entity_handoff.go) | `EntityHandOff`（`Release`）、`Runtime.HandOffEntity`、`ErrEntityHandedOff` / `ErrEntityHandOffUnsupported`；交出屏障 `holdEntityHandOff` / `checkHandedOffEntitiesLocked`、等 checkpoint 的 `waitProjectedRecordsConfirmed` |
| [entity_projection.go](../../../framework/dataengine/engine/entity_projection.go) | 只有函数、方法或内部实现，见源码 |
| [entity_repository.go](../../../framework/dataengine/engine/entity_repository.go) | `RecoveryGate`、`EntityRepository` |
| [entity_unload.go](../../../framework/dataengine/engine/entity_unload.go) | `EntityUnloadResult`、`Runtime.UnloadEntity`、`ErrEntityUnloadBusy` / `ErrEntityUnloadTimeout` / `ErrEntityUnloadNotPersistent`；卸载屏障 `beginEntityUnload` / `checkUnloadingEntitiesLocked` |
| [health.go](../../../framework/dataengine/engine/health.go) | 只有函数、方法或内部实现，见源码 |
| [local_preload.go](../../../framework/dataengine/engine/local_preload.go) | `LocalPreloadLimits`、`LocalPreloadCounts`、`LocalPreloadKindReport`、`LocalPreloadReport`、`LocalPreloadAdmit`；`Runtime.PreloadLocalEntities`、`Runtime.ListLocalEntityIDs` |
| [mongo_load.go](../../../framework/dataengine/engine/mongo_load.go) | 只有函数、方法或内部实现，见源码 |
| [mongo_projection.go](../../../framework/dataengine/engine/mongo_projection.go) | 只有函数、方法或内部实现，见源码 |
| [mongo_store.go](../../../framework/dataengine/engine/mongo_store.go) | `MongoStoreConfig`、`MongoStore`、`RemoteProjectionStore` |
| [operation_gate.go](../../../framework/dataengine/engine/operation_gate.go) | 只有函数、方法或内部实现，见源码 |
| [outbox_store.go](../../../framework/dataengine/engine/outbox_store.go) | `OutboxLease`、`OutboxItem`、`OutboxBacklog`、`OutboxStore`、`OutboxAck`、`OutboxBatchAcker`、`MongoOutboxStore` |
| [outbox_worker.go](../../../framework/dataengine/engine/outbox_worker.go) | `OutboxPublisher`、`OutboxWorkerOptions`、`OutboxWorkerStats`、`OutboxWorker` |
| [projection_plan.go](../../../framework/dataengine/engine/projection_plan.go) | 只有函数、方法或内部实现，见源码 |
| [projector.go](../../../framework/dataengine/engine/projector.go) | `ProjectionStore`、`BatchProjectionStore`、`RemoteParallelProjectionStore`、`ProjectorOptions`、`ProjectorStats`、`Projector` |
| [projector_parallel.go](../../../framework/dataengine/engine/projector_parallel.go) | 只有函数、方法或内部实现，见源码 |
| [projector_checkpoint.go](../../../framework/dataengine/engine/projector_checkpoint.go) | `replayCheckpointWriter`：`BackgroundCheckpoint` 打开时，一轮 `ReplayPass` 内唯一的后台 checkpoint 写者（见第 2 节第 7 条） |
| [projector_replay.go](../../../framework/dataengine/engine/projector_replay.go) | 只有函数、方法或内部实现，见源码 |
| [runtime.go](../../../framework/dataengine/engine/runtime.go) | `Runtime`、`PipelinedRuntimeConfig` |

### mongo

| 源码 | 导出类型（定位用） |
| --- | --- |
| [bulk.go](../../../infra/storage/mongo/bulk.go) | `WriteModel`、`WriteModelType` |
| [client.go](../../../infra/storage/mongo/client.go) | `IMongo` |
| [collection.go](../../../infra/storage/mongo/collection.go) | `ICollection`、`IStreamingCollection`、`FindOption`、`FindOneAndUpdateOption`、`UpdateResult`、`BulkWriteResult` |
| [config.go](../../../infra/storage/mongo/config.go) | `Config` |
| [database.go](../../../infra/storage/mongo/database.go) | `IDatabase` |
| [errors.go](../../../infra/storage/mongo/errors.go) | 只有函数、方法或内部实现，见源码 |
| [index.go](../../../infra/storage/mongo/index.go) | `IndexConflictPolicy`、`IndexModel` |
| [session.go](../../../infra/storage/mongo/session.go) | `ISession` |

### mongo/driver

| 源码 | 导出类型（定位用） |
| --- | --- |
| [client.go](../../../infra/storage/mongo/driver/client.go) | `Client` |
| [collection.go](../../../infra/storage/mongo/driver/collection.go) | `IndexMigrationPolicy` |
| [database.go](../../../infra/storage/mongo/driver/database.go) | 只有函数、方法或内部实现，见源码 |
| [session.go](../../../infra/storage/mongo/driver/session.go) | 只有函数、方法或内部实现，见源码 |

### mongo/mongotest

| 源码 | 导出类型（定位用） |
| --- | --- |
| [mongotest.go](../../../infra/storage/mongo/mongotest/mongotest.go) | `Client`、`Database`、`Collection` |
| [transaction.go](../../../infra/storage/mongo/mongotest/transaction.go) | 只有函数、方法或内部实现，见源码 |

### nestwal

| 源码 | 导出类型（定位用） |
| --- | --- |
| [checkpoint.go](../../../framework/nestwal/checkpoint.go) | 只有函数、方法或内部实现，见源码 |
| [codec.go](../../../framework/nestwal/codec.go) | 只有函数、方法或内部实现，见源码 |
| [databases.go](../../../framework/nestwal/databases.go) | `ReadDatabaseMapping`、`WAL.WriteDatabaseMapping`、`WAL.HasUnacknowledgedRecords` |
| [dirsync_unix.go](../../../framework/nestwal/dirsync_unix.go) | 只有函数、方法或内部实现，见源码 |
| [dirsync_windows.go](../../../framework/nestwal/dirsync_windows.go) | 只有函数、方法或内部实现，见源码 |
| [effect_inbox.go](../../../framework/nestwal/effect_inbox.go) | `EffectHandler`、`MongoEffectInbox`、`EffectInboxOptions`、`JetStreamEffectConsumerConfig` |
| [inspect.go](../../../framework/nestwal/inspect.go) | `InspectOptions`、`CheckpointInspection`、`SegmentInspection`、`Inspection` |
| [inspect_snapshot.go](../../../framework/nestwal/inspect_snapshot.go) | 只有函数、方法或内部实现，见源码 |
| [effect_envelope.go](../../../framework/nestwal/effect_envelope.go) | `EffectEnvelope` |
| [lock_unix.go](../../../framework/nestwal/lock_unix.go) | 只有函数、方法或内部实现，见源码 |
| [lock_windows.go](../../../framework/nestwal/lock_windows.go) | 只有函数、方法或内部实现，见源码 |
| [wal.go](../../../framework/nestwal/wal.go) | `Options`、`Stats`、`WAL` |

### redis

| 源码 | 导出类型（定位用） |
| --- | --- |
| [cas.go](../../../infra/storage/redis/cas.go) | `ScriptRunner`、`CompareAndSetCommand`、`CompareAndSetIndex`、`CompareAndSetResult` |
| [client.go](../../../infra/storage/redis/client.go) | `IRedis`、`ReplicatedEvaler`、`ReplicatedEvalResult`、`ListTrimmer`、`ListRemover`、`Z` |
| [config.go](../../../infra/storage/redis/config.go) | `Config` |
| [errors.go](../../../infra/storage/redis/errors.go) | 只有函数、方法或内部实现，见源码 |
| [pipeline.go](../../../infra/storage/redis/pipeline.go) | `IPipeline`、`FutureBytes`、`FutureStringMap`、`FutureInt64` |
| [pubsub.go](../../../infra/storage/redis/pubsub.go) | `IPubSub`、`PubSubMessage` |
| [versioned_lock.go](../../../infra/storage/redis/versioned_lock.go) | `IVersionedLock`、`IFencedVersionedLock`、`VersionedLockOptions`、`IVersionedLockFactory` |

### redis/driver

| 源码 | 导出类型（定位用） |
| --- | --- |
| [assembly.go](../../../infra/storage/redis/driver/assembly.go) | `Assembly` |
| [client.go](../../../infra/storage/redis/driver/client.go) | `Client` |
| [cluster_recovery.go](../../../infra/storage/redis/driver/cluster_recovery.go) | 只有函数、方法或内部实现，见源码 |
| [pipeline.go](../../../infra/storage/redis/driver/pipeline.go) | 只有函数、方法或内部实现，见源码 |
| [pubsub.go](../../../infra/storage/redis/driver/pubsub.go) | 只有函数、方法或内部实现，见源码 |
| [replay.go](../../../infra/storage/redis/driver/replay.go) | 只有函数、方法或内部实现，见源码 |
| [replicated.go](../../../infra/storage/redis/driver/replicated.go) | 只有函数、方法或内部实现，见源码 |

### redis/redistest

测试辅助包，不进运行时。写真实 Redis 的用例用它按本测试唯一的前缀注册清理。单机和 Cluster（逐个主节点 SCAN）都只删键名含该前缀的键，不 FLUSH。仓库 CI 的 `service-redis` job 末尾检查 Redis 里没有残留键。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [redistest.go](../../../infra/storage/redis/redistest/redistest.go) | `Prefix`、`Cleanup`、`DeleteKeys` |

### versionstore

| 源码 | 导出类型（定位用） |
| --- | --- |
| [codec.go](../../../infra/storage/versionstore/codec.go) | `JSONCodec` |
| [memory_store.go](../../../infra/storage/versionstore/memory_store.go) | `MemoryStore` |
| [redis_store.go](../../../infra/storage/versionstore/redis_store.go) | `RedisClient`、`RedisConfig`、`RedisIndex`、`RedisStore` |
| [update_all.go](../../../infra/storage/versionstore/update_all.go) | `MutateAll`、`MultiUpdater`（多键原子更新，service/match 跨分区成局时用） |
| [versionstore.go](../../../infra/storage/versionstore/versionstore.go) | `Versioned`、`ConditionalDeleter`、`Mutate`、`Store`、`Codec`、`KeyFunc` |
| [write_token.go](../../../infra/storage/versionstore/write_token.go) | `UnknownOutcomeError` |

</details>

## 5. 回归测试

改了 DataEngine、缓存、WAL 或存储驱动之后，先在本节的测试目录里找到对应的测试文件，再跑它所在的包。

按名字筛选时，常用的方向是 `Test.*Schema`、`Test.*Codec`、`Test.*Ack`、`Test.*Projection`：

```sh
go test -count=1 -run 'Test.*Projection' ./framework/dataengine/engine
```

### 跑需要真实依赖的测试

有两类测试要真实的 Mongo、Redis 或 NATS：

- 带 `//go:build integration` 的文件，要加 `-tags integration` 才会编译。
- 不带标签、但读环境变量的用例。变量没设时它们会 SKIP。

最省事的做法是用隔离环境脚本。它会起好 Mongo 副本集、NATS 和 Redis，跑 integration 标签的测试，再跑生成工程里需要真实依赖的用例：

```sh
wiring/scripts/integration/dataengine-env.sh test
```

`test` 只跑 integration 标签的包和生成工程。下表里要自己设置的变量，它不会替你设置。

单独跑某个包时，先 `wiring/scripts/integration/dataengine-env.sh up`，再 source 它生成的 `env.sh`。`env.sh` 默认在 `/tmp/roost-dataengine-it/env.sh`。下面几个变量决定用例会不会真的连上依赖：

| 环境变量 | 用途 | 谁来设置 |
| --- | --- | --- |
| `ROOST_DATAENGINE_IT_MONGO_URI` | 真实 Mongo 副本集，用于 `framework/dataengine/engine` 和 `infra/storage/mongo/driver` 的真实副本集用例 | `env.sh` |
| `ROOST_DATAENGINE_IT`、`ROOST_DATAENGINE_IT_REDIS_ADDR` | 隔离 Redis，用于 `infra/storage/versionstore` 和 `infra/storage/redis/driver` 的丢失回复用例 | `env.sh` |
| `ROOST_DATAENGINE_IT_TOXIPROXY_URL` | toxiproxy，用于丢失回复和提交超时这类故障用例 | 装了 toxiproxy-server 时由 `env.sh` 导出 |
| `ROOST_REDIS_TEST_ADDR` | 隔离 Redis，用于 `framework/cache`、`infra/storage/redis/...`、`infra/storage/versionstore` 里不带标签的真实 Redis 用例 | 自己设置，指向一个隔离的 Redis |
| `ROOST_REVIEW_CLUSTER` | Redis Cluster 用例 | 自己设置，用 `wiring/scripts/integration/redis-cluster-suites.sh` 跑，不要指向共享集群 |
| `ROOST_MIRROR_LOCAL_REDIS_CLUSTER` | Redis Cluster 上的丢失回复用例 | `scripts/mirror-local.sh up` |

脚本的全部命令、端口偏移和故障注入见 [集成环境说明](../../../wiring/scripts/integration/README.md)。

**注意**：SKIP 的用例没有跑过。看结果时以 `go test` 实际输出的 PASS、FAIL、SKIP 为准。

### 测试目录

每个文件只列出最能说明它覆盖什么的用例，完整列表看文件本身。

<details>
<summary>展开测试目录</summary>

#### cache

| 文件 | 用例 |
| --- | --- |
| [admission_test.go](../../../framework/cache/admission_test.go) | `TestCacheAdmissionFatalRemoteSetIsNotDegraded`、`TestCacheAdmissionStaleWriteAcrossStores`、`TestCacheAdmissionBackfillAdmission`、`TestCacheAdmissionRemoteErrorPolicyOnGetAndDelete`、`TestCacheAdmissionLayeredRejectedReadFailures` |
| [atomic_local_test.go](../../../framework/cache/atomic_local_test.go) | `TestAtomicLocalStoreVersionTTLAndBounds`、`TestReadThroughStoreCoalescesMisses`、`TestAtomicLocalOrderBoundedUnderOverwrite`、`TestAtomicLocalOrderBoundedUnderDeleteChurn`、`TestAtomicLocalOrderBoundedUnderExpiryChurn` |
| [cache_test.go](../../../framework/cache/cache_test.go) | `TestLocalStoreRejectsStaleVersion`、`TestLocalStoreEvictsLeastRecentlyUsedEntry`、`TestLayeredStoreReadsThroughAfterTTL`、`TestReplicaSyncerAppliesUpdate`、`TestRedisRawJSONStoreUsesRedisString` |
| [layered_test.go](../../../framework/cache/layered_test.go) | `TestLayeredColdKeysHaveBoundedMetadata`、`TestLayeredExpiryEvictionRevalidatesAuthority`、`TestLayeredExpiryChurnAndColdExpiration`、`TestLayeredExpiredLocalCopyDoesNotVetoAuthority`、`TestLayeredExpiredLocalCopyDoesNotVetoAuthorityRealRedis` |
| [read_through_contract_test.go](../../../framework/cache/read_through_contract_test.go) | `TestReadThroughLoaderFillRefusalIsNotReadFailure`、`TestReadThroughRemoteFailurePolicyIsHonouredOnGetAndSet`、`TestReadThroughReturnsACanceledWaitersSlot` |
| [ref_hmap_contract_test.go](../../../framework/cache/ref_hmap_contract_test.go) | `TestRefHMapPatchPathRefusesEachShapeItCannotAddress`、`TestRefHMapLayoutRefusesTypesDeeperThanTheLimit`、`TestRedisJSONStoreRefusesStaleWritesAndMissingKeyFunc`、`TestRefHMapPatchKeepsTheWholeRecordAliveRealRedis`、`TestRefHMapGetTreatsAMissingReferencedHashAsMiss` |
| [ref_hmap_test.go](../../../framework/cache/ref_hmap_test.go) | `TestRedisRefHMapStoreStoresNestedStructsAsSameSlotKeyRefs`、`TestRedisRefHMapStoreSetDeletesPreviouslyRegisteredKeys`、`TestRedisRefHMapStoreDeleteUsesRegisteredKeys`、`TestRedisRefHMapStorePatchUpdatesOnlyTargetScalar`、`TestRedisRefHMapStoreTreatsTimeAsScalar` |
| [replica_contract_test.go](../../../framework/cache/replica_contract_test.go) | `TestReplicaDeleteAndUpsertShareVersionOrder`、`TestReplicaRejectsMissingIdentityExtractors`、`TestReplicaLocalStoreRetainsDeleteWatermarkAtCapacity`、`TestReplicaLocalStoreConcurrentDeletesAndWrites`、`TestReplicaPayloadIdentityBeforeStoreMutation` |

#### dataengine

| 文件 | 用例 |
| --- | --- |
| [load_test.go](../../../framework/dataengine/load_test.go) | `TestLoaderRespectsDependenciesAndSkipsLoadedOrDeletedDocuments`、`TestLoaderRejectsUnknownCircularAndStrictCallbackFailures`、`TestLoaderNonStrictSkipIsCountedAndStrictStillFails` |
| [model_test.go](../../../framework/dataengine/model_test.go) | `TestCommitRecordEmptyIncludesReceipts`、`TestCloneEffectPreservesAndDetachesHeaders`、`TestResolveDatabaseScopeDefaultsAndUsesTypedScope`、`TestMapPatchPathBuildsOnlySafeNestedPaths`、`TestWaitProjectionHonorsTicketAndContext` |
| [tracker_test.go](../../../framework/dataengine/tracker_test.go) | `TestTrackerAcceptVersionIsConsecutiveAndCompareAndSwap`、`TestTrackerAdvanceVersionAllowsRemoteEntityJumpsAndIsIdempotent`、`TestTrackerPersistenceAcceptDoesNotConsumeSyncDirty`、`TestTrackerSnapshotRestoreCoversVersionAndSyncState` |
| [stored_keys_test.go](../../../framework/dataengine/stored_keys_test.go) | `TestStoredKeySetReportsKeysTheDocumentStructDoesNotDeclare`、`TestStoredKeySetWarnsOncePerKey` |
| [validate_test.go](../../../framework/dataengine/validate_test.go) | `TestValidateMutationRefusesEachMalformedShape`、`TestValidateMutationCrossChecksRemoteCommitAgainstHeader`、`TestValidateCommitRecordRefusesEachMalformedPart`、`TestLoaderAndTrackerGuards` |

库里有文档结构体没声明的旧键时，生成 DAO 的行为不在这个包里测：

- 加载期 WARN、旧键不读入：`codegen/internal/dao/testdata/runtime/roundtrip_test.go` 的 `TestUnknownStoredKeysWarnOncePerKeyAndAreNotLoaded`。
- 真实 Mongo 上的行为：同目录的 `stored_keys_mongo_test.go`。它覆盖补丁不碰旧键、整文档写回时去掉旧键、重放幂等和 Remote 载荷。

这两组都由 `codegen/scripts/dao-golden-runtime.sh` 运行。

#### dataengine/engine

| 文件 | 用例 | 说明 |
| --- | --- | --- |
| [admission_reserve_benchmark_test.go](../../../framework/dataengine/engine/admission_reserve_benchmark_test.go) | 无 | 基准测试 |
| [assembly_test.go](../../../framework/dataengine/engine/assembly_test.go) | `TestAssembleRefusesEachMissingDependency`、`TestJetStreamOutboxPublisherRefusesIncompleteEffects`、`TestAssemblyRetriedShutdownHandsOverWALWithoutCheckpointRegression`、`TestAssemblyKeepsTheRuntimeUntilShutdownCompletes`、`TestRuntimeRepeatedStartPreservesReadyAndOutbox` | |
| [batch_limits_test.go](../../../framework/dataengine/engine/batch_limits_test.go) | `TestMultiBatchCapabilityAndSpecialBoundaries`、`TestMultiCheckpointThresholdsAndFailurePrefix`、`TestMultiCheckpointLossKeepsEntireSuccessfulPrefix`、`TestMultiCheckpointFlushesBeforeHeldAndOnCancel`、`TestMarkerlessSingleRecordStillCheckpointsImmediately` | |
| [entity_delete_test.go](../../../framework/dataengine/engine/entity_delete_test.go) | `TestDataEngineDeleteDefersMemoryRemovalUntilTransactionAdmission`、`TestDataEngineDeleteRollbackLeavesEntityLive`、`TestDataEngineDeleteAdmissionPanicFencesAndStopsServingEntity`、`TestShortWorkerRemoteDeleteIsDefiniteRejection`、`TestDeleteAdmissionOtherPanicStaysIndeterminate` | |
| [entity_handoff_test.go](../../../framework/dataengine/engine/entity_handoff_test.go) | `TestUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`、`TestEntityHandOffKeepsRefusingWritesUntilReleased`、`TestEntityHandOffBarsAnEntityThatIsNotLoaded`、`TestEntityHandOffWaitsForTheCheckpointToCoverItsRecords`、`TestEntityHandOffRepeatedAndReleasedTwice`、`TestEntityHandOffRefusals`、`TestEntityHandOffAndOrdinaryUnload`、`TestEntityHandOffUnderConcurrentWrites`、`TestEntityHandOffAcrossShutdown`、`TestEntityHandOffWithSubscribersReloadsButKeepsRefusingWrites` | 正式 Nest、文件 WAL、Mongo 替身。第一条刻画的是当前行为：快路记录已投影、checkpoint 还没确认时，另一个写者推进了文档，重放会 fatal |
| [entity_handoff_integration_test.go](../../../framework/dataengine/engine/entity_handoff_integration_test.go) | `TestRealMongoUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`、`TestRealMongoEntityHandOffThenAnotherWriterThenRelease` | `-tags integration`，真实副本集，后台投影循环 |
| [entity_repository_test.go](../../../framework/dataengine/engine/entity_repository_test.go) | `TestEntityRepositorySingleFlightsCompleteAggregate`、`TestEntityRepositoryRecoveryBarrierAndIncompleteAggregate`、`TestEntityRepositoryRejectsTombstone`、`TestEntityRepositorySeparatesAbsentFromDeleted`、`TestEntityRepositoryReadsRemoteTombstoneForAbsentRemoteAggregate`、`TestEntityRepositoryPreservesRemoteVersionVector`、`TestEntityRepositoryFillsMissingDAOsOfAStoredAggregate`、`TestNewEntityIsStoredWithEveryDAOByItsCreatingTransaction`、`TestColdLoadFillsADAOAddedAfterTheEntityWasStored` | 区分全部缺失、全部墓碑和 Remote 元数据墓碑；部分 DAO 缺失时补空；新建实体由创建它的事务带着全部 DAO 落库，对应第 2 节第 12 条契约 |
| [entity_unload_test.go](../../../framework/dataengine/engine/entity_unload_test.go) | `TestEntityUnloadDrainsProjectionsRefusesWritesThenColdLoadsTheSameState`、`TestEntityUnloadTimesOutWithoutTouchingTheEntity`、`TestEntityUnloadWaitsForOrRefusesATransactionHoldingTheEntity`、`TestEntityUnloadRefusals`、`TestEntityUnloadRemoteManagedEntity` | 正式 Nest、文件 WAL、Mongo 替身 |
| [failure_integration_test.go](../../../framework/dataengine/engine/failure_integration_test.go) | `TestNATSOutageDoesNotBlockProjectionAndBacklogRecoversByEffectID` | |
| [projector_replay_integration_test.go](../../../framework/dataengine/engine/projector_replay_integration_test.go) | `TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint` | `-tags integration`，真实副本集 |
| [mongo_store_integration_test.go](../../../framework/dataengine/engine/mongo_store_integration_test.go) | `TestRealMongoPutStoresDollarStringsVerbatim` | `-tags integration`，真实副本集 |
| [mongo_benchmark_test.go](../../../framework/dataengine/engine/mongo_benchmark_test.go) | 无 | 基准测试 |
| [mongo_store_test.go](../../../framework/dataengine/engine/mongo_store_test.go) | `TestMongoStoreUsesAbsoluteExpiryForReceipts`、`TestMongoStorePatchExactVersionAndReplay`、`TestMongoStorePatchRejectsWrongOrMissingBase`、`TestMongoStorePutUpsertsWhenNoBaseVersionExpected`、`TestMongoStoreProjectBatchUsesOneTransactionAndDurableMarkers`、`TestMongoStorePutStoresDollarStringsVerbatim` | |
| [outbox_test.go](../../../framework/dataengine/engine/outbox_test.go) | `TestOutboxCloseBeforeStartIsTerminal`、`TestOutboxConcurrentStartClose`、`TestOutboxRetryDelayStartsAfterFailedPublish`、`TestMongoOutboxStoreClaimTakesLeaseByTokenCAS`、`TestMongoOutboxStoreSkipsEffectsNotYetAvailable`、`TestMongoOutboxStoreClaimsABatchInConstantRoundTrips`、`TestMongoOutboxStoreAckManyDeletesByLeaseInOneRoundTrip`、`TestOutboxWorkerAcknowledgesABatchInOneRoundTrip`、`TestProjectedEffectWakesTheOutboxWithoutWaitingForThePoll`、`TestOutboxKickWakesALoopCoalescesAndStopsCleanly` | 最后两条测投影完成后唤醒 outbox |
| [projection_test.go](../../../framework/dataengine/engine/projection_test.go) | `TestPlanProjectionSegmentsPreservesMixedOrder`、`TestBatchProjectionEligibilityMatchesMongoContract`、`TestPlanProjectionSegmentsBoundsOrdinaryBatches`、`TestPlanProjectionSegmentsHonorsMaxRecords`、`TestPlanProjectionSegmentsPreservesEveryRecordAndFence` | |
| [projector_benchmark_test.go](../../../framework/dataengine/engine/projector_benchmark_test.go) | 无 | 基准测试 |
| [projector_checkpoint_test.go](../../../framework/dataengine/engine/projector_checkpoint_test.go) | `TestBackgroundCheckpointAllowsSafeProjectionButKeepsAdmission`、`TestBackgroundCheckpointCoalescesOnlyLatestSuccessfulPrefix`、`TestBackgroundCheckpointFailureStopsBeforeNextFastPath`、`TestBackgroundCheckpointProjectionFailureConfirmsOnlyPrefix` | |
| [projector_parallel_test.go](../../../framework/dataengine/engine/projector_parallel_test.go) | `TestEntityParallelIndependentEntityCompletesWhileFirstIsBlocked`、`TestEntityParallelSameEntityRecordsKeepWALOrder`、`TestEntityParallelMultiEntityRecordOrdersOverlappingRecords`、`TestEntityParallelFailedPrefixStopsAckAndRestartReplaysSuffixIdempotently`、`TestEntityParallelFatalConflictFailStopsEveryLane` | |
| [projector_remote_test.go](../../../framework/dataengine/engine/projector_remote_test.go) | `TestRemoteProjectionIndependentEntityCompletesWhileFirstBlocked`、`TestRemoteProjectionFailureOnlyAcknowledgesPrefixAndReplaysSuffix`、`TestRemoteProjectionCheckpointFailureKeepsWindow`、`TestRemoteProjectionCancellationJoinsWorkers`、`TestRemoteProjectionFatalSuffixIsNotHiddenByEarlierTransientFailure` | |
| [projector_test.go](../../../framework/dataengine/engine/projector_test.go) | `TestProjectorAckNotBlockedByPublisherFailure`、`TestProjectorFatalConflictInvokesFence`、`TestProjectorCommitSystemTicketCompletesAfterProjection`、`TestProjectorUsesAtomicBatchStoreForBacklog`、`TestProjectorAcknowledgesSuccessfulPrefixBeforeLaterSegmentFailure` | |

运维卸载在真实 Mongo 上的同一流程，是生成工程里的 `TestGeneratedDataEngineAdminUnload`，用 `scripts/test-dataengine-generated.sh` 运行。卸载命令的注册由 wiring 的 `TestModRegistersEntityUnloadAdminCommand` 覆盖。

#### mongo/driver

| 文件 | 用例 |
| --- | --- |
| [client_test.go](../../../infra/storage/mongo/driver/client_test.go) | `TestClientConcurrentCloseWaitsForTheFirstDisconnect`、`TestClientCloseRetriesAfterAFailedDisconnect`、`TestIndexCreationRetriesThroughAnElectionWithinBounds`、`TestWithTransactionKeepsTheLastCallbackErrorWhenTheWindowClosesInBackoff`、`TestWithTransactionFailuresBeforeTheCommitAreNotResultUnknown` |
| [collection_test.go](../../../infra/storage/mongo/driver/collection_test.go) | `TestIsIndexDefinitionConflict`、`TestIsIndexNotFound`、`TestIndexConflictPolicyRequiresExplicitAutoRecreate`、`TestMongoIndexModelDistinguishesRelativeAndAbsoluteExpiry`、`TestStringifyIDDoesNotExposeNilSentinel` |
| [real_mongo_promises_test.go](../../../infra/storage/mongo/driver/real_mongo_promises_test.go) | `TestRealMongoValidateDeploymentRefusesAStandalone`、`TestRealMongoIndexConflictIsSurfacedUnlessRecreationIsAllowed` |
| [real_mongo_transaction_test.go](../../../infra/storage/mongo/driver/real_mongo_transaction_test.go) | `TestRealMongoWriteErrorAbortsTransactionAndKeepsDriverChain` |
| [transaction_deadline_integration_test.go](../../../infra/storage/mongo/driver/transaction_deadline_integration_test.go) | `TestRealMongoCommitIsBoundedByTransactionTimeout`、`TestRealMongoEndSessionAfterCommitTimeoutIsBounded` |

#### mongo/mongotest

| 文件 | 用例 |
| --- | --- |
| [identity_test.go](../../../infra/storage/mongo/mongotest/identity_test.go) | `TestMongoIdentityPromises`、`TestMongoIdentityBoundaries` |
| [index_test.go](../../../infra/storage/mongo/mongotest/index_test.go) | `TestMongoBoundaryPromises`、`TestIndexAndBulkBoundaryPromises`、`TestUniqueIndexOverAnArrayIsRefusedNotGuessed`、`TestUniqueIndexMissingFieldPromises` |
| [mongotest_test.go](../../../infra/storage/mongo/mongotest/mongotest_test.go) | `TestInsertRejectsDuplicateIDAndUniqueIndex`、`TestVersionCASSemantics`、`TestUpsertSeedsFromEqualityFieldsOnly`、`TestReplaceWithEvaluatesExpressionsLikeTheServer`、`TestLeaseFilterEvaluatesOwnerTokenStatusAndExpiry`、`TestClaimStealUsesTokenCAS` |
| [transaction_test.go](../../../infra/storage/mongo/mongotest/transaction_test.go) | `TestTransactionWriteErrorAbortsLikeTheServer`、`TestTransactionCommitAfterSwallowedWriteErrorIsRetried`、`TestTransactionNotFoundDoesNotAbortAndPlainErrorsAreNotRetried`、`TestTransactionSnapshotPromises` |

#### nestwal

| 文件 | 用例 | 说明 |
| --- | --- | --- |
| [codec_test.go](../../../framework/nestwal/codec_test.go) | `TestEncodeRejectsUnboundedUnsetPathsAndHeaders`、`TestDecodeRejectsEveryTruncationPoint`、`TestCodecPatchRoundTrip`、`TestCodecDeleteCarriesNoPayload`、`TestCodecRejectsUnknownRecordVersion` | |
| [codec_reference_test.go](../../../framework/nestwal/codec_reference_test.go) | `TestEncodeMatchesBinaryWriteReference`、`TestEncodeRejectsSameInputsAsBinaryWriteReference` | 手写的定长编码和 `binary.Write` 参照实现逐字节对照 |
| [corruption_test.go](../../../framework/nestwal/corruption_test.go) | `TestOpenRefusesSegmentGapsAndUnacknowledgedTruncation`、`TestOpenRefusesEachCorruptFrameHeaderField`、`TestOpenTruncatesZeroFilledTailOfLastSegment`、`TestOpenTruncatesZeroFilledTailStartingAtCheckpointFence`、`TestOpenRefusesTailThatIsNotAllZero` | |
| [crash_test.go](../../../framework/nestwal/crash_test.go) | `TestNestWALCrashChildProcess`、`TestNestWALCrashKeepsDurablePrefix` | |
| [effect_inbox_test.go](../../../framework/nestwal/effect_inbox_test.go) | `TestMongoEffectInboxDeduplicatesAndRejectsIdentityConflict`、`TestMongoEffectInboxHandlerFailureLeavesNoReceipt`、`TestMongoEffectInboxSurvivesTransactionRetry` | |
| [export_test.go](../../../framework/nestwal/export_test.go) | 无 | 测试辅助 |
| [inspect_test.go](../../../framework/nestwal/inspect_test.go) | `TestInspectAcceptsDurableCheckpointBoundary`、`TestInspectRefusesRunningWriterWithoutCreatingSnapshot`、`TestInspectPreservesCorruptRecordAndSuffix`、`TestInspectValidWALCancellationAndUnsafeDestinations`、`TestInspectNeverRepairsTornTailOrCheckpoint` | |
| [pipelined_strict_fallback_bench_test.go](../../../framework/nestwal/pipelined_strict_fallback_bench_test.go) | 无 | 基准测试 |
| [pipelined_strict_fallback_test.go](../../../framework/nestwal/pipelined_strict_fallback_test.go) | `TestAppendWaitsForFsyncOnStrictPathForStrictAndPipelined`、`TestBroadcastPipelinedIsInvisibleUntilFsync`、`TestPipelinedFastPathStillReleasesLockBeforeFsync`、`TestWALTerminalWakesEntityProjectionWaiters` | |
| [terminal_test.go](../../../framework/nestwal/terminal_test.go) | `TestAckRefusesTerminalWALAndKeepsCheckpoint`、`TestInflightAckFailsAfterFailedFinalSync`、`TestInflightAckAfterCleanCloseStillSucceeds`、`TestAckFirstFsyncFailureIsIndeterminateForTickets`、`TestSyncAfterTerminalNeverFsyncsOrAdvancesDurableLSN` | |
| [wal_benchmark_test.go](../../../framework/nestwal/wal_benchmark_test.go) | 无 | 基准测试 |
| [wal_test.go](../../../framework/nestwal/wal_test.go) | `TestWALReplayAckAndReopen`、`TestWALReplayStartsAtAckFenceAcrossRotation`、`TestWALConcurrentAppendAndRotation`、`TestWALRecoversTornTail`、`TestWALRejectsChecksumCorruption`、`TestAsyncAppendDoesNotWaitForAnOngoingSegmentSync`、`TestSyncOnlyCoversWritesFinishedBeforeItStarted` | 最后两条：fsync 在独立的刷盘 goroutine 上，只确认它开始之前已经写完的记录。背景见 [NEST_PIPELINED_COMMIT](../NEST_PIPELINED_COMMIT.md) 的“nestwal 的实现”一节 |

#### redis

| 文件 | 用例 |
| --- | --- |
| [cas_test.go](../../../infra/storage/redis/cas_test.go) | `TestCompareAndSetAppliesWhenExpectedValueMatches`、`TestCompareAndSetReturnsCurrentWhenExpectedValueDiffers`、`TestCompareAndSetCanRequireMissingKey`、`TestCompareAndSetRejectsIncompleteCommandsBeforeIO`、`TestCompareAndSetRejectsMalformedScriptReply` |

#### redis/driver

| 文件 | 用例 |
| --- | --- |
| [client_test.go](../../../infra/storage/redis/driver/client_test.go) | `TestMissingKeysSurfaceAsContractErrNil`、`TestNewClientRequiresAnAddress`、`TestRedisClientsHonourContextDeadlinesOnTheWire`、`TestClusterRecoveryPreservesErrorsWithoutReplayingCommands`、`TestAssembleBuildsTheClientAndRefusesNoAddress` |
| [close_test.go](../../../infra/storage/redis/driver/close_test.go) | `TestClientRepeatedCloseReturnsNilOnEveryDeployment`、`TestClientCloseErrorIsReportedOnce`、`TestClientConcurrentCloseAllReturnNil`、`TestAssemblyRepeatedCloseReturnsNil` |
| [mget_integration_test.go](../../../infra/storage/redis/driver/mget_integration_test.go) | `TestMGetReturnsOneElementPerKeyIncludingMisses`、`TestMGetWithNoKeysMakesNoRoundTrip`、`TestMGetPreservesBinaryValues` |
| [no_replay_test.go](../../../infra/storage/redis/driver/no_replay_test.go) | `TestAWriteWhoseReplyIsLostIsNotReplayedByTheDriver`、`TestNotExecutedErrorsAreStillResent`、`TestResendsStopAtTheConfiguredBudget`、`TestAPipelineWithAnExecutedCommandIsNotResent`、`TestReadsKeepTheDriverRetry` |
| [pipeline_errors_integration_test.go](../../../infra/storage/redis/driver/pipeline_errors_integration_test.go) | `TestIntegrationPipelineDoesNotHideWriteErrors`、`TestIntegrationPipelineFuturesAndLifecycle`、`TestIntegrationPipelinePreservesPostWriteUnknownError` |
| [write_lost_reply_integration_test.go](../../../infra/storage/redis/driver/write_lost_reply_integration_test.go) | `TestRealRedisAWriteWhoseReplyIsLostRunsOnce` |

#### redis/redistest

| 文件 | 用例 |
| --- | --- |
| [redistest_test.go](../../../infra/storage/redis/redistest/redistest_test.go) | `TestEscapeGlobMatchesPrefixLiterally`、`TestDeleteKeysRefusesAnEmptyPrefix`、`TestDeleteKeysRemovesOnlyKeysContainingThePrefix`、`TestDeleteKeysRemovesOnlyKeysContainingThePrefixOnCluster` |

#### versionstore

| 文件 | 用例 | 说明 |
| --- | --- | --- |
| [fake_redis_test.go](../../../infra/storage/versionstore/fake_redis_test.go) | 无 | 测试辅助 |
| [index_test.go](../../../infra/storage/versionstore/index_test.go) | `TestAnIndexedCreateEntersTheIndex`、`TestAnIndexedUpdateRetiresTheEntry`、`TestTheIndexIsReadByScoreAndBounded`、`TestAStoreWithoutAnIndexSaysSo`、`TestAPerOwnerIndexKeepsOwnersApart` | |
| [lost_reply_integration_test.go](../../../infra/storage/versionstore/lost_reply_integration_test.go) | `TestRealRedisUpdateWhoseReplyIsLostNeverWritesTwice` | |
| [update_all_test.go](../../../infra/storage/versionstore/update_all_test.go) | `TestUpdateAllWritesEveryKeyTogether`、`TestUpdateAllRetriesAsAWholeWhenAnyKeyMoved`、`TestUpdateAllRefusesBadArguments`、`TestUpdateAllSettlesALostReplyByItsTokens`、`TestUpdateAllReportsConflictWhenTheBudgetIsExhausted` | |
| [versionstore_test.go](../../../infra/storage/versionstore/versionstore_test.go) | `TestStoredVersionIsNeverZeroAndIncrementsPerWrite`、`TestUpdateDecliningToSaveChangesNothing`、`TestUpdatePropagatesMutateErrorWithoutWriting`、`TestCreateRefusesAnExistingKey`、`TestDeleteRequiresTheCallersVersion` | |
| [write_token_integration_test.go](../../../infra/storage/versionstore/write_token_integration_test.go) | `TestRealRedisAWriteWhoseReplyIsLostIsRecognisedByItsToken`、`TestRealRedisClusterAWriteWhoseReplyIsLostIsRecognisedByItsToken`、`TestRealRedisAnIndexedWriteWithANaNScoreChangesNothing` | |
| [write_token_test.go](../../../infra/storage/versionstore/write_token_test.go) | `TestAnUpdateWhoseReplyIsLostIsNotAppliedTwiceWhenTheCallerRetries`、`TestACreateWhoseReplyIsLostIsNotReportedAsTakenWhenTheCallerRetries`、`TestAnUpdateWhoseReplyIsLostStaysAppliedOnceAfterSomeoneElseWritesOnTop`、`TestAnUpdateThatNeverRanIsResentOnce`、`TestResumeReturnsTheEarlierWriteInsteadOfWritingAgain` | |

</details>

## 6. 验证改动

按改动的范围决定跑多少：

| 改动 | 要跑的 |
| --- | --- |
| 只动一个包 | 受影响包的测试 |
| 行为跨包变化 | 全仓测试 |
| 涉及并发 | 再加一遍 `-race` |
| 涉及生成器 | 重新生成，确认没有漂移；再跑正式消费工程，例如 `scripts/test-dataengine-generated.sh` 和 `codegen/scripts/dao-golden-runtime.sh` |

容量承诺只能凭新的测量来改。性能结论以[性能报告](../../performance/README.md)为准。

## 限制

### 投影、checkpoint 与部署

- 后台 checkpoint 的配置 `dataengine.projection.background_checkpoint` 缺省为 true，但直接构造 `ProjectorOptions` 时零值是 false；自己装配投影器时要显式设置。
- 并行投影的通道是静态分配的，不逐条补位，一个慢的投影单元会拖住它所在的通道和本窗口的 checkpoint 确认。
- 有未确认的 WAL 记录时改了 DAO 库名映射，启动会以 `ErrDatabaseMappingChanged` 失败；先用原映射把 WAL 排空，再改映射。
- 启动时只检查 Mongo 拓扑和会话支持，不检查版本、FCV、`transactionLifetimeLimitSeconds` 和存储引擎；部署前用 `cmd/mongocheck` 检查。

### 实体新建、加载与交出

- 冷加载补上的 DAO 要等这个实体的下一笔持久提交才写进库；一直没有提交时，每次加载都会再补一次、打 WARN 并计数。
- 库里有、DAO 没声明的持久键不会读入，下一次整文档写回就删掉它；改名或删字段之前要保留原 `store` 键或先离线迁移，框架只告警，不提供清理入口。
- Nest 之外新建持久实体会多等一次 strict WAL，不能在业务 worker 上调用。
- 在 handler 之外的 `RunDetachedTransaction` 里新建的实体独立提交，外层事务回滚不会撤销它。
- 没有 DataEngine 的进程里，事务外新建的持久实体只在内存里，不会落库。
- tracker 没实现 `entity.AggregateMember` 的手写 DAO 不会被自动写齐，要由写它的代码自己保证。
- 新建在构建期间失败、又留下了自身 DAO 以外的持久登记时，整个事务以 `nest.ErrFailedCreateLeftEffects` 回滚，业务吞掉错误也一样。
- 交出屏障只在内存里，进程重启后不保留；重启后实体归谁要由调用方的权威来源决定。
- Remote 托管实体不能交出，`HandOffEntity` 返回 `ErrEntityHandOffUnsupported`。

### effect

- 缺省 `effect_order: entity` 下，写不相干实体的 effect 进 outbox 的先后可能和 WAL 不同；依赖跨实体 WAL 顺序的进程要设 `dataengine.projection.effect_order: wal`。
- effect 消费者在同一进程里只保证同 Key 按到达顺序，不同 Key、跨副本、nak 重投之后都不保证顺序；`Key` 为空的 effect 不和任何 effect 排序，业务不要依赖跨实体的处理顺序。
- best_effort effect 是至多一次：崩溃、停机后入队、队列满、NATS 断开、进程没装 NATS、没有订阅者都会丢，只把它用在丢了有别处补的通知上，并盯住 `dataengine.effects.best_effort_total{result}`。
- 在 async 事务里 Emit best_effort effect 会把这次事务升为 strict，调用方要多等一次 WAL fsync。
- best_effort 消费者的 handler 出错或 panic 不会重投，只记日志和 `dataengine.effect_consumer.handled_total{result="failed"}`。

### 测试

- 需要真实 Mongo、Redis、Redis Cluster 或 toxiproxy 的用例在对应环境变量没设时会 SKIP，SKIP 不算通过。`dataengine-env.sh test` 只覆盖 integration 标签的包和生成工程；读 `ROOST_REDIS_TEST_ADDR`、`ROOST_REVIEW_CLUSTER`、`ROOST_MIRROR_LOCAL_REDIS_CLUSTER` 的用例，要按“跑需要真实依赖的测试”一节的变量表自己准备环境再跑。没装 toxiproxy-server 时，故障注入用例在 `test` 里也会 SKIP。
