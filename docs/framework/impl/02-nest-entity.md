# Nest 调度与实体：实现

同一个玩家可能同时收到购买、聊天、领取奖励等请求。Nest 负责安排执行顺序，并保护需要一起修改的数据。

这一篇写给要改 Nest、实体或事务代码的人。第一次接入请先读[设计与使用](../guide/02-nest-entity.md)。改代码前先看第 2、3 节的契约和检查项，需要找文件时再展开第 4 节的目录。测试清单用来找已有用例，不需要从头读完。版本之间的变化见 [CHANGELOG](../../../CHANGELOG.md)。

## 1. 实现范围

本篇覆盖这些包：

- `framework/nest`
- `framework/entity`
- `gameplay/actionflow`
- `infra/base/fctx`
- `infra/base/lock`
- `infra/base/worker`
- `infra/base/goroutine`

## 2. 必须保持的契约

1. 同一 ID 的消息按准入顺序执行。冷目标改道到 I/O 阶段时不能丢掉排队位置。
2. memory 事务拒绝本地持久写。`rollback=none` 不承诺恢复。
3. pipelined 的不可回滚边界早于持久确认，任何外发都必须等确认。
4. 长、短业务池不能阻塞等待池任务或 I/O。锁由同一个 GuardScope 取得并释放。I/O 池不能取得 Guard。
5. Await 先预留 I/O 容量，当前段结束、释放 Guard 和 tail 之后才执行查询。恢复段按完整目标重新准入。

下面几节是改动最容易踩错的契约。

### 目标不存在或已删档时的错误码

声明目标在权威存储里不存在或删过档时，Nest 把加载错误包装成稳定的客户端码：

| 权威状态 | loader 报告 | DataEngine 对应错误 | 回复包装成 | 稳定码 |
| --- | --- | --- | --- | --- |
| 不存在 | `entity.ErrAuthorityEntityNotFound` | `ErrEntityAggregateNotFound` | `errcode.ErrEntityNotFound` | `errcode.CodeEntityNotFound = 2` |
| 删过档 | `entity.ErrAuthorityEntityDeleted` | `ErrEntityAggregateDeleted` | `errcode.ErrEntityDeleted` | `errcode.CodeEntityDeleted = 3` |

`ErrEntityAggregateDeleted` 满足 deleted，**不**满足 not found。

客户端拿到的是这个码，而不是 `CodeInternal`，所以生成的 endpoint 不会按 ERROR 记录。原错误仍在错误链上，`errors.Is` 照常能判别。

包装只在一个地方做：[io_load.go](../../../framework/nest/io_load.go) 的 `entityStateError`，由 `targetLoadError` 调用。调用位置是声明目标的加载：`singleDispatch`、`dispatchMany`、I/O 准备阶段的多目标 `GetMany`，以及 Remote 声明目标写准入的 `prepareRemoteWriteBatch`。链上已经有业务码时不改写。handler 里业务自己返回的错误不经过它。

### 不持久的种类

不持久的种类（`noPersist`，或者一个 DAO 都没有）没有权威存储，不在内存里就是不存在。`ManagerAccess` 不把它交给加载器。判定函数是 `kindHasNoAuthority`，条件和 DataEngine Repository 拒绝加载的条件完全相同。

这类实体不在内存时：

| 调用 | 答复 |
| --- | --- |
| `Get` / `GetMany` | nil |
| `IsLoaded` | true，准入不会转到 I/O 阶段 |
| 业务阶段（`LoadedEntitiesOnly`）的读取 | nil，不返回 `ErrColdLoadInLogic` |

Nest 派发处理 nil 目标的方式不变。单目标消息和多目标消息的第一个目标回复 `EntityNotFoundError()`。它满足 `ErrEntityNotFound`，带上一节的 `errcode.ErrEntityNotFound` 码。其余位置把 nil 交给 handler。生成的分发包装遇到 nil 目标同样回复 `EntityNotFoundError()`，不当成 `ErrEntityTypeMismatch`。

持久种类和没有登记 builder 的 kind 照旧交给加载器。

相关测试：`TestManagerAccessAnswersAbsentNonPersistentKindsWithoutTheLoader`（manager_access_test.go）、`TestAbsentNonPersistentTargetIsAnsweredWithoutTheLoader`（cold_target_test.go）、awaitflow 的 `TestGeneratedDispatchAnswersANilTargetAsNotFound`。

### 事务只属于绑定它的请求上下文

`withRollbackTx` 把事务记在当前 `fctx.Context` 上，同时在 `RollbackTx.boundCtx` 里记下这个上下文。`CurrentRollbackTx` 只在同一个上下文里返回它。

上下文快照会把事务指针复制到别的 goroutine，例如同步 `Request` 携带的 KV、共享加载的 goroutine。在那些地方一律视为不在事务内。所以在 `RunDetachedTransaction` 里发起同步 `Request` 时，被调 handler 的 setter、`AfterCommit` 和嵌套事务都不能登记到调用方的事务上。否则调用方超时后，无论提交还是回滚都会丢掉被调方的提交后动作，并发改调用方的事务也是数据竞争。

包级 `AfterCommit` 返回 true，只表示回调已经交给一个尚未结束的事务。没有当前事务，或者当前事务已经提交、回滚、abandon，它返回 false。调用方这样写：

```go
if !nest.AfterCommit(fn) {
	fn()
}
```

已结束的事务不包含调用方此刻的修改，所以立即执行和在事务外调用效果一致。方法 `(*RollbackTx).AfterCommit` 对已结束的事务直接忽略登记。

不要在 AfterAdmission 回调里给同一事务登记 AfterCommit，不同持久策略的结果不一样：

| 持久策略 | `commit` 的顺序 | 回调里登记 AfterCommit |
| --- | --- | --- |
| strict / async / memory | 先置已提交，再执行 AfterAdmission 回调 | 被忽略 |
| pipelined | 置已提交之前执行 AfterAdmission 回调 | 有效 |

现有调用方（`dataengine/engine` 的删除收尾）没有这样用。

相关测试：`TestAfterCommitRefusesAClosedTransaction`、`TestSyncRequestDoesNotHandTheCallersTransactionToTheCallee`（transaction_test.go）。

### 提交条件的判定顺序

锁外的兴趣事实队列用提交条件 `SubjectSyncState.SyncCommitCondition` 决定应用还是丢弃事实。对被拒绝的提交，它只能给出“未就绪”或“丢弃”。

被拒绝的门在 `ready` 里算已放行，不再阻塞后续提交。但本提交自己被拒绝，事实要丢弃。所以必须**先判就绪，后判丢弃**。拒绝和回滚标记只会由假变真：后读的丢弃判断为假，先读的就绪就不可能来自本提交的拒绝。

顺序反过来，`Reject` / `RejectEntities` 落下的那一刻，被拒绝的 Remote 移动会被报成就绪并应用进 AOI。在策略层，这表现为 `TestPureRemoteRejectDiscardsItsInterestFacts/async` 偶发 `rejected Remote move was applied`。

相关测试：`TestCommitConditionNeverReportsARejectedCommitReady`（subject_sync_test.go）。

### 实体事件

- 事件只在发布它的实体上同步分发，并且要求当前 Guard 持有该实体。`guardedByCurrentScope` 和 `EntityGuard.holding` 用同一个判据。不要求可回滚事务。
- 登记表在第一次 `Publish` 时冻结，之后只读、不加锁。
- 事件栈放在 `EntityBase` 上，只在持锁期间读写。defer 弹栈，不 recover，最外层返回时清空。
- 监听返回的错误只包成一次 `*EventError`。已经是 `EventError` 或 `ErrEventLimit` 的原样外传。

改这些规则时，要同时改[设计与使用](../guide/02-nest-entity.md)的“实体事件”一节，以及生成器里的登记顺序（`codegen/internal/entity/event.go`）。相关测试在 `entity_event_test.go`。

## 2A. 事务提交路径

### 同步提交

[nest/rollback.go](../../../framework/nest/rollback.go) 的 `durableCommit` 先处理没有 effect 的 memory 事务。这个分支在带 Remote 写批次时先检查 fence，然后检查本地持久写。它不能在没有任何持久落点的情况下返回成功。

其他事务先调用 `prepareCommitRecord`：

1. 记录为空，直接返回。
2. 记录不为空，检查外层回滚域和 fence，然后要求有 `TransactionCommitter`。
3. `Commit` 返回结果未知时保持未知。其他错误包装成 `ErrCommitRejected`。成功后调用 `acceptPersistence`。

这个函数只覆盖同步提交。pipelined 的 Enqueue 和票据、解锁、完成回调要沿执行收尾路径逐一检查。修改时同时确认三件事：拒绝会回滚，结果未知会 fence，成功回复晚于对应的确认点。

### 参与方登记

事务用 `participantOrder` / `participantChanges` 记录本事务的变化。不能用 DAO 上一次遗留的 dirty 代替这两个事务局部集合。

第一次登记某个参与方时，`includeUnpersistedDAOs` 把同一实体里版本为 0（还没有持久文档）的其他 DAO 以整文档一并登记。`CaptureCreatedEntity` 捕获 handler 里新建的实体时，经 `includeCreatedEntity` 调用同一个函数，所以没改任何字段的新建实体也会写齐每个 DAO。冷加载补空的 DAO 随下一笔持久提交写出，见 [DataEngine 实现篇](03-dataengine.md)第 2 节第 12 条。

这一步不能挪到某个创建入口。detached 事务、事务外新建、冷加载补空这些来源都会因此漏掉。

### 新建失败时撤销登记

新建在交给 `CaptureCreatedEntity` 之前可能失败：builder、组件 Init 或 OnInitFinish 返回错误，取锁冲突，TryAdd 发布失败。这时构建期间以新实体 DAO 登记的修改不能随外层事务提交。

撤销的流程：

1. `CreateInScope` 在构建前调用 `CreatedEntityCapturer.BeginCreatedEntityBuild`，拿到撤销入口。每个失败出口都经 `abandonCreated` 调用它。
2. `RollbackTx.abandonCreatedEntityBuild` 按构建开始时记下的标记 `createdBuildMark`，把之后以这些 DAO 登记的参与方从 `participantOrder` / `participantChanges` 摘掉。这些 DAO 只属于没发布的实体，所以撤销是精确的。tracker 恢复和逆操作留在回滚列表里，只作用于被丢弃的对象。
3. 丢弃构建期间登记的 AfterCommit / AfterAdmission。
4. 构建期间如果还留下别的参与方、提交参与者、mutation、effect、receipt、删除意图或已捕获的新实体，就把 `ErrFailedCreateLeftEffects` 记进 `captureFailed`，handler 结束时整条回滚。

构建失败不会一律让事务失败。只做了校验或只写了自己 DAO 的失败，是业务可以处理的普通错误。例如 GetOrCreate 撞上已有实例时改为读取。

### 其他新建路径

- memory 快路径的 `memoryHandlerCreates` 拒绝新建持久实体，返回 `ErrMemoryTransactionPersistentWrite`，`CreateInScope` 撤销发布。
- 没有事务捕获者时，`EntityManager.Create` 把持久 kind 交给 DataEngine 注册的 `CreateAdmitter`，补一笔 strict 事务。
- `refuseMemoryPersistentWrite` 排除 Remote 认领的参与者和 mutation，对剩下的本地内容给出点名实体和字段的错误。

## 3. 修改并发、失败与恢复代码

### 失败创建的检测标记

`createdBuildMark` 除了各项登记列表的长度，还保存已有 DAO 的持久登记 revision。所有 MarkPersist 变体都经 `persistChange` 增加 revision，所以重复写相同 mask 也能被发现。构建失败时，如果发现别的已有 DAO 被再次写入，就记录 `ErrFailedCreateLeftEffects` 并整条回滚，不去猜局部逆操作。

只在创建时复制已有参与者的代次。普通 setter 不新增 map 或历史列表。

回执和 effect 的检测方式：

| 登记 | 失败创建怎么检测 |
| --- | --- |
| `AddReceipt` | 同键同摘要直接返回，不替换旧 payload。新增回执由列表长度检测 |
| `SetReceiptPayload` | 增加事务内回执修改代次（同值替换也加），失败创建比对这个代次 |
| best_effort effect | 存在独立的 `tx.bestEffort`，不进提交记录，但提交后会经 publisher 发出。标记同样保存并比对它的长度 |

构建期间 Emit 了 best_effort effect 的失败创建，和 reliable 一样整条回滚。

以后新增更新持久登记的 API，必须核对失败创建的边界：追加型集合检查长度，可以原位修改的登记检查代次。只查集合长度会漏掉原位修改。

相关测试：`TestAFailedCreateDoesNotPublishItsEffects`（三个失败阶段 × strict / async / pipelined）、`TestFailedBuildReceiptPayload`（吞错、同值、传播、嵌套、成功创建、同摘要 AddReceipt）、[failed_create_review_test.go](../../../framework/nest/failed_create_review_test.go)（builder 改写 handler 已写的 DAO 后失败，业务吞掉错误）。

### 改动前的检查

- 沿正式调用入口确认拥有者、锁或事务的作用域、准入点和释放点。
- 明确拒绝、已经接纳、结果未知、持久确认、投影完成这五种情况，分别写清给什么错误、由谁收尾。
- 改公开类型、配置或线格式时，同时更新生成器、调用方和使用篇，避免同一个 tag 的实现和文档有两套契约。
- 修并发问题时，用可控的 barrier 或时钟构造修复前的失败。不要用 sleep 碰概率。
- 停机测试要检查在途回调和依赖释放。持久测试要检查恢复后的数据和重复输入。外部系统的真实故障测试单独做。

### 三池调度与续行

#### 派发队列

[dispatch_queue.go](../../../framework/nest/dispatch_queue.go) 用一个 `lanes` 数组。每一项聚合一条通道的配置、等待链和就绪链、运行数量、内部续行、唤醒条件和统计。

短业务、I/O、长业务三条通道共用 mutex、tails、依赖链和 pending。不能各建一套 ID 顺序。

#### worker 循环

worker 循环 `work` 在循环顶部持锁。结束一项工作（`finishJobLocked`）后，在同一次持锁里接着 `take` 下一项。没有工作时才在通道的 `wake` 上停放。

消息登记的出队后动作 `afterQueue`（Await 的 I/O 启动）在本项结束、ID 尾撤下之后运行。它不持锁，并且在本 worker 执行下一项之前完成。

执行本身在 `run` 里。请求上下文的选项每个 worker 只建一次。

#### 每个 handler 开始前的检查

`NestMgr.checkHandlerStart`（[nest_dispatch.go](../../../framework/nest/nest_dispatch.go)）是所有路径共用的入口：普通派发（`dispatchNest` 阶段开始时，`runNestLogic` 在 handler 之前）、广播的每个目标、批量作业的每个目标。

| 情况 | 返回 |
| --- | --- |
| 引擎已 fence | `FenceError()`，包裹 `ErrNestFenced` |
| 请求上下文已取消 | `ErrNestCanceled` |

它只读 `NestMgr.fenced`（`Fence` 时置位的原子标志）和 `ctx.Err`，不加锁，不分配。

Fence 允许已经开始的 handler 收尾，不允许还没开始的目标执行业务。一个作业有多个目标时（广播、批量作业），前一个目标可能在执行中途 fence 引擎，例如 handler 主动 `Fence`，或者提交结果未知。所以**每个目标开始前都要调用**，不能用作业或一组开始时读到的状态代替。

这是一次性检查，不是临界区。检查之后才被别的 goroutine fence 的情况，由 `refuseCommitAfterFence` 和 WAL terminal 兜底。

#### 实体有效性

实体有效性取决于取到的实体，不在 `checkHandlerStart` 里。但每条路径对每个目标都做同样两步：

1. 只读已加载的实体，并 `Touch`。
2. 取锁时用 `RequireEntity` / `TryRequireEntity` 拒绝已清理、已摘除的实例。有锁组时用 `validateDispatchGroupSnapshots` 核对锁组没有变。

失败后的处理因路径而异：普通派发可以原地转 I/O 准备，批量作业交回调用方，广播跳过。

相关测试：`TestTryBatchStopsUnstartedTargetsAfterFenceInsideGroup`（覆盖 handler 主动 Fence 和 committer 返回结果未知两种触发）、`TestTryBatchBusyTargetIsHandedBackAfterFenceInsideGroup`、`TestBroadcastSkipsUnstartedTargetsAfterFence`。

#### 按 goroutine 登记的表

Guard 作用域（`entity.guardScopes`）和当前派发消息（`nest.currentNestDispatchMsgs`）这两张表用 `goroutine.LocalMap`：按 goroutine ID 分 64 片，每片一把读写锁，和 fctx 的请求上下文表做法相同。

不要换回 `sync.Map`。worker 的 goroutine ID 固定，每条消息先存后删。`sync.Map` 在同一内部节点上的 Store / Delete 争用会让空闲 P 偷活空转。测量见 [Nest 批量心跳性能报告](../../performance/NEST-BATCH-HEARTBEAT-20261021.md)的前置实验一节。

#### 批量作业

批量作业的入口是 [try_batch.go](../../../framework/nest/try_batch.go) 的 `NestMgr.DispatchTryBatch`。Nest 侧入口和派发队列的支持始终存在。没有批量作业时，`take` 只多一次“批量链是否为空”的判断。

心跳是否走批量作业由 `heartbeat.delivery` 决定，缺省是 `batch`。上面的 worker 同锁取下一项和分片登记表对所有消息都生效。

必须保持：

1. 准入（`admitTryBatch`）占一个名额，不写 `tails`。就绪后进入通道的 `tryBatches`。`take` 在普通作业和批量作业之间交替（`preferOrdinary`），两者不共用一条 FIFO。
2. 同 ID 顺序在 `q.mu` 下逐组安排（`prepareTryBatchGroupLocked`），一组 `tryBatchGroup` = 4 个目标，`TestTryBatchParametersAreTheMeasuredDefaults` 钉住这个值。
   - `tails[id]` 已有登记（包括已准入未执行）时，`convertTryBatchTargetLocked` 当场建一条和 `Dispatch` 相同的 `MsgTypeSingle` 消息，走 `admitLocked` 排到冲突作业之后。
   - 否则把 `claims[i]` 写进 `tails[id]` 认领。**认领先于 `TryRequireEntity`**。
   - 执行时取不到实体锁或锁组，同样转成单目标消息，先挂在认领后面。
   - 一组结束时，在同一次持锁里转换取锁失败的目标，用 `releaseTryBatchClaimsLocked` 撤销认领（和作业结束共用 `releaseIDsLocked` 唤醒后继），再安排下一组。
   - 只有这几种情况交回调用方：转成的单目标消息被 `admitLocked` 拒绝、目标不在内存、fence、取消、handler 不存在。
   - 引擎已 fence 时不转单目标：`convertTryBatchTargetLocked` 返回 `errTryBatchFenced`，交回 `ErrNestFenced`。转成的作业反正会被开始检查拒绝。这一条覆盖的情况是：同组前面的目标取锁失败、要到收尾才转换，而同组后面的目标已经 fence 了引擎。
3. 每个目标开始前先过 `checkHandlerStart`（见“每个 handler 开始前的检查”）。`prepareTryBatchGroupLocked` 读到的 fence 只决定本组怎么安排（已 fence 就不认领、不转换），不代表执行时的状态。
   - 每个目标用自己的 `entity.NewGuardScope` 和 `invokeTryBatchTransaction`。后者和 `invokeHandlerTransaction` 用同样的 pipelined 白名单和结果未知 fence，但不传提前放锁的闭包，pipelined 在锁内提交。
   - 实体只从 `loadedGetter` 取，只用 `TryRequire`。
   - 逐目标复用同一个 `MsgTypeTryBatch` 消息对象，`resetMsg` 清零运行状态。当前消息只登记一次。
   - 每个目标开始前恢复请求上下文快照（`ctxSnapshot`）并调用 `fctx.Context.Refreeze`。业务时间（`fctx.Now`，心跳的 `Beat.Now`）和 `fctx.Frozen` 的派生值（场景时间域的域时间）每个目标各冻结一次，不是整批共用。
   - `Await` 拒绝 `MsgTypeTryBatch`。
4. 时间片 `tryBatchSlice` = 100µs，`TestTryBatchParametersAreTheMeasuredDefaults` 钉住。一组结束后检查时间片，所以一个 worker 一次被占住的时长约为“时间片 + 一组的执行时间”，这是普通消息 p99 的主要来源。超出时间片时 `yieldTryBatchLocked` 把作业放回 `tryBatches` 末尾。pending 不变，认领已撤销。
5. 交回在放锁后调用（`collectHandBacks` / `flushHandBacks`）。回调 panic 只记日志。执行循环意外退出时，剩余目标以 `errTryBatchAborted` 交回，残留认领撤销。

组大小和时间片的测量数据见 [Nest 批量心跳性能报告](../../performance/NEST-BATCH-HEARTBEAT-20261021.md)。

#### Await

[await.go](../../../framework/nest/await.go) 在当前 memory 段内预留 I/O 名额。

- pending 包含尚未启动的预留，保证 Shutdown 不会提前退出。
- 普通 I/O 和 Await 共用容量，预算包含正在运行的 I/O。
- 前一段失败时归还预留。成功时在队列释放 tail 之后启动 work。
- 恢复段使用匿名 `handlerEntry`，复用正式的加载、Guard、同步和回复链路，不把旧实体指针带进 I/O。

动态目标出错、取消、停机和过载都有明确的终态。具体用法、旧 Cast 的迁移和测试命令见[三池与 Await](../NEST-AWAIT.md)。

## 4. 文件、类型与职责定位

<details>
<summary>需要定位代码时，展开源码文件与类型目录</summary>

下面各表只列定位常用的文件。

### actionflow

| 源码 | 导出类型（定位用） |
| --- | --- |
| [action_runner.go](../../../gameplay/actionflow/action_runner.go) | `ActionSnapshot`、`ActionRunnerHooks`、`ActionRunnerConfig`、`ActionRunner` |
| [action_types.go](../../../gameplay/actionflow/action_types.go) | `ActionKind`、`ActionGroup`、`MissionKind`、`ActionStatus`、`MissionStatus`、`ActionResult`、`ActionReason`、`MissionNextMode`、`MissionNext`、`MissionStep`、`MissionPlan`、`MissionInfo` |
| [mission_runner.go](../../../gameplay/actionflow/mission_runner.go) | `MissionRunnerHooks`、`MissionRunnerConfig`、`MissionRunner` |
| [plan.go](../../../gameplay/actionflow/plan.go) | `PlanMission` |
| [registry.go](../../../gameplay/actionflow/registry.go) | `ActionBuilder`、`MissionBuilder`、`Registry` |
| [runtime.go](../../../gameplay/actionflow/runtime.go) | `ActionContext`、`Action`、`TickIntervaler`、`ActionList`、`MissionContext`、`Mission`、`MissionManager`、`MissionRuntimeSetter` |
| [heartbeat.go](../../../gameplay/actionflow/heartbeat.go) | `BeatConfig`、`BeatRunner`（心跳驱动的 runner，契约见[时间与定时器实现篇](10-time.md)的“2C. 移动与动作的心跳驱动”） |
| [behavior.go](../../../gameplay/actionflow/behavior.go) | `Behavior`、`BehaviorConfig`、`Observer`（ActionList 的默认装配，契约见[时间与定时器实现篇](10-time.md)的“2D. 行为控制”） |

### entity

| 源码 | 导出类型（定位用） |
| --- | --- |
| [category_order.go](../../../framework/entity/category_order.go) | `EntityCategoryDef` |
| [comp_sort.go](../../../framework/entity/comp_sort.go) | 没有导出类型 |
| [component_base.go](../../../framework/entity/component_base.go) | `ComponentBase` |
| [entity.go](../../../framework/entity/entity.go) | `IThreadSafeEntity`、`IThreadSafeEntityBase`、`Getter`、`LoadedChecker`、`AggregateLoader`、`IDirty`、`DaoInterface`、`DatabaseScope`、`DatabaseScopedDao`、`PersistedDaoLoader`、`Guardable`、`EntityCreateParam` |
| [entity_base.go](../../../framework/entity/entity_base.go) | `EntityBase`、`ComponentInterfaceBase`、`ComponentManager`、`ComponentFactory`、`DaoManager` |
| [entity_event.go](../../../framework/entity/entity_event.go) | 实体事件：`EntityBase.Publish`、`RegisterEventListener`、`SetEventDispatch`、`DispatchEvent`、`SetEventLimits`、`EventError`、`ErrEventNotGuarded` / `ErrEventDispatchMissing` / `ErrEventLimit`；契约见[设计与使用](../guide/02-nest-entity.md)的“实体事件” |
| [entity_factory.go](../../../framework/entity/entity_factory.go) | `EntityBuilderFunc`、`DaoBuilderFunc`、`EntityBuilderParam` |
| [entity_group.go](../../../framework/entity/entity_group.go) | `EntityGroupTransitionState` |
| [entity_guard.go](../../../framework/entity/entity_guard.go) | `EntityGuard`、`GuardScope` |
| [entity_kind.go](../../../framework/entity/entity_kind.go) | `EntityCategory`、`EntityKind`、`EntityKindCategory`、`EntityKindDef`、`ComponentType`、`EntityDestroyReason` |
| [entity_manager.go](../../../framework/entity/entity_manager.go) | `EntityManager`、`EntityManagerOption`、`DeleteAdmission`、`DeleteAdmitter`；`WithLocked`（持实体锁执行，只对当前托管实例，卸载屏障用它） |
| [entity_remote.go](../../../framework/entity/entity_remote.go) | `IThreadSafeRemoteEntity`、`RemoteEntityBase` |
| [idgen.go](../../../framework/entity/idgen.go) | `IDGen` |
| [local_executor.go](../../../framework/entity/local_executor.go) | 没有导出类型 |
| [manager_access.go](../../../framework/entity/manager_access.go) | `ManagerAccess` |
| [manager_factory.go](../../../framework/entity/manager_factory.go) | `CreatedEntityCapturer`；`build` 先把 Id / UniqueID 规范成完整 ID，再按这个 ID 向 `LockManager` 取实体锁。只给唯一号的新建（生成的 lifecycle `Create` / `GetOrCreate`）如果按仍为 0 的 Id 取锁，运行期新建的实体会共用 ID 0 的一把锁，不同实体的 Nest 消息互相串行，同 ID 的加载与新建也不互斥。测试：`TestEntityManagerCreateByUniqueIDGetsItsOwnLock` |
| [policy.go](../../../framework/entity/policy.go) | `RemotePolicy`、`EntityLifetime` |
| [remote_manager.go](../../../framework/entity/remote_manager.go) | `IRemoteEntityLoader`、`IRemoteEntityLocalLookup`、`IRemoteEntityUnloader`、`IRemoteEntityBackend`、`IRemoteEntityOwnershipStore`、`RemoteEntityMarkerLease`、`IRemoteEntityManager` |
| [remote_mirror.go](../../../framework/entity/remote_mirror.go) | `RemoteObservation`、`RemoteSnapshotRead`、`RemoteSnapshotReadOnly`、`RemoteMirrorSpec`、`RemoteMirrorValue`、`RemoteMirrorReader` |
| [remote_protocol.go](../../../framework/entity/remote_protocol.go) | `RemoteOwnershipState`、`RemoteVersionVector`、`RemoteWriteMode`、`RemoteWriteLease`、`RemoteTransactionID`、`RemotePersistChange`、`RemotePersistChangeSource`、`RemoteDeleteIntentSource`、`RemoteTransactionOutcome`、`RemoteSnapshotRecord`、`RemoteDataMutation`、`RemoteDataDelete`、`RemoteCommit`、`RemoteCommitReceipt`、`RemoteCommitState`、`RemoteCommitStatus`、`IRemoteCommitParticipant`、`IRemoteCommitter`、`IRemoteAtomicBatchCommitter`、`IRemoteCommitOutbox`、`RemoteOutboxCursor`、`IRemoteCommitOutboxPager`、`IRemoteStorageInitializer`、`IRemoteSnapshotPublisher`、`IRemoteSnapshotLoader`、`RemoteWriteBatch`、`RemoteOutcomeDeferrer`、`RemoteWriteBatchManager`、`RemoteOwnershipManager`、`RemoteSnapshotInterest`、`RemoteSnapshotInterestManager`、`RemoteCommitApplier`、`RemoteSnapshotReader` |
| [remote_snapshot.go](../../../framework/entity/remote_snapshot.go) | `RemoteReadConsistency`、`RemoteSnapshotKey`、`FrozenRemoteSnapshotPayload`、`RemoteSnapshotEnvelope`、`RemoteSnapshotLoader`、`RemoteSnapshotCacheConfig`、`RemoteSnapshotCache`、`RemoteSnapshotReplica`、`RemoteSnapshotBootstrapStats`、`RemoteSnapshotVersionedDeleter` |
| [remote_snapshot_codec.go](../../../framework/entity/remote_snapshot_codec.go) | `RemoteSnapshotDecodeFunc`、`RemoteSnapshotDeltaFunc`、`RemoteChecksum` |
| [remote_view.go](../../../framework/entity/remote_view.go) | `RemoteAcquireMode`、`RemoteReadOption`、`RemoteSnapshotSource`、`RemoteSnapshot`、`RemoteViewRef` |
| [resolver.go](../../../framework/entity/resolver.go) | `EntityIDMeta` |
| [subject_sync.go](../../../framework/entity/subject_sync.go) | `SyncProfile`、`FrozenSyncPayload`、`SubjectSyncPacker`、`SubjectSyncPackFunc`、`SubjectSyncDirtyNotifier`、`SubjectSyncCreateParam`、`EntitySyncCreateParam`、`EntitySyncBuilderParam`、`SubjectSyncUpdate`、`SubjectSyncState`、`PreparedSubjectSync`、`PreparedSubjectSyncBatch` |
| [sync_commit.go](../../../framework/entity/sync_commit.go) | `SyncCommitObserver`、`SyncSubjectRetractor`、`SyncChangeCollector`、`SyncMutation`、`SyncChangeMapper` |
| [sync_frozen.go](../../../framework/entity/sync_frozen.go) | 没有导出类型 |
| [sync_view.go](../../../framework/entity/sync_view.go) | `SyncView`、`SyncViewSet`、`NamedSyncView` |
| [unload_resync.go](../../../framework/entity/unload_resync.go) | `UnloadedSubjectSync`、`UnloadResyncConfig`、`UnloadResyncStats` |

### fctx

| 源码 | 导出类型（定位用） |
| --- | --- |
| [context.go](../../../infra/base/fctx/context.go) | `Context`、`ContextSnapshot`、`TraceMeta`、`RequestMeta`、`Option` |
| [runtime_context.go](../../../infra/base/fctx/runtime_context.go) | 没有导出类型 |
| [worker.go](../../../infra/base/fctx/worker.go) | 没有导出类型 |

### goroutine

| 源码 | 导出类型（定位用） |
| --- | --- |
| [goid_prod.go](../../../infra/base/goroutine/goid_prod.go) | 没有导出类型 |
| [goid_race.go](../../../infra/base/goroutine/goid_race.go) | 没有导出类型 |
| [local_map.go](../../../infra/base/goroutine/local_map.go) | `LocalMap` |
| [mpsc_queue.go](../../../infra/base/goroutine/mpsc_queue.go) | `MPSCQueue` |
| [parallel.go](../../../infra/base/goroutine/parallel.go) | `ParallelMapOption` |
| [safe_func.go](../../../infra/base/goroutine/safe_func.go) | 没有导出类型 |
| [task_pool.go](../../../infra/base/goroutine/task_pool.go) | `Task`、`TaskFunc`、`TaskPoolConfig`、`TaskPool` |

### lock

| 源码 | 导出类型（定位用） |
| --- | --- |
| [lock.go](../../../infra/base/lock/lock.go) | `Mutex`、`LockIdGetter` |
| [lock_manager.go](../../../infra/base/lock/lock_manager.go) | `MutexFactory`、`LockManager` |
| [reentrant_mutex.go](../../../infra/base/lock/reentrant_mutex.go) | `ReentrantMutex` |

### nest

| 源码 | 导出类型（定位用） |
| --- | --- |
| [cast.go](../../../framework/nest/cast.go) | `CastTarget` |
| [client.go](../../../framework/nest/client.go) | `Client` |
| [dispatch_queue.go](../../../framework/nest/dispatch_queue.go) | `WorkerPoolConfig` |
| [dispatcher.go](../../../framework/nest/dispatcher.go) | `Dispatcher` |
| [dispatcher_series.go](../../../framework/nest/dispatcher_series.go) | 没有导出类型 |
| [execution.go](../../../framework/nest/execution.go) | 没有导出类型 |
| [group_lock.go](../../../framework/nest/group_lock.go) | `EntityLockGroupScope` |
| [group_transition.go](../../../framework/nest/group_transition.go) | `GroupTransitionRequest`、`GroupTransitionContinuation`、`GroupTransitionOptions`、`GroupTransitionOption` |
| [handler.go](../../../framework/nest/handler.go) | `HandlerOptionParam`、`HandlerOption`、`BaseHandler` |
| [msg.go](../../../framework/nest/msg.go) | `MsgType`、`Msg`、`TickMsg` |
| [nest.go](../../../framework/nest/nest.go) | `NestMgr`、`HandlerName`、`Params`、`NestOpts`、`NestOption`、`SendOpt` |
| [nest_dispatch.go](../../../framework/nest/nest_dispatch.go) | 没有导出类型 |
| [persist_change.go](../../../framework/nest/persist_change.go) | `PersistChange`、`MutationParticipant` |
| [pipelined_completion.go](../../../framework/nest/pipelined_completion.go) | 没有导出类型 |
| [remote_access.go](../../../framework/nest/remote_access.go) | `RemoteAcquireMode`、`RemoteAccess`、`RemoteAccessProvider`、`RemoteSnapshotResolver`、`RemoteKey`、`RemoteScopeProvider`、`RemoteDefaultTTLMillisProvider` |
| [remote_dispatch.go](../../../framework/nest/remote_dispatch.go) | 没有导出类型 |
| [rollback.go](../../../framework/nest/rollback.go) | `RollbackPolicy`、`HandlerMeta`、`RollbackParticipant`、`RollbackTx`、`PersistFieldNamer`、`RollbackSnapshotter` |
| [io_load.go](../../../framework/nest/io_load.go) | 没有导出类型 |
| [stats.go](../../../framework/nest/stats.go) | `DispatcherWorkStats`、`DispatchLaneStats`、`DispatchQueueStats`、`DispatcherStats` |
| [ticker.go](../../../framework/nest/ticker.go) | `TickCallbackName`、`Ticker` |
| [trace.go](../../../framework/nest/trace.go) | 没有导出类型 |
| [try_batch.go](../../../framework/nest/try_batch.go) | `TryBatchTarget`、`TryBatchDispatcher` |
| [transaction.go](../../../framework/nest/transaction.go) | `DurabilityPolicy`、`TransactionID`、`EntityMutation`、`Effect`、`CommitRecord`、`CommitFence`、`TransactionCommitter`、`TransactionReleaseNotifier`、`LocalExecutorBinder`、`CommitTicket`、`PipelinedTransactionCommitter`、`CommitParticipant` |

### worker

| 源码 | 导出类型（定位用） |
| --- | --- |
| [pool.go](../../../infra/base/worker/pool.go) | `PoolConfig`、`PoolStats`、`Pool` |
| [worker.go](../../../infra/base/worker/worker.go) | `Task`、`Worker` |

</details>

## 5. 验证改动

改完先跑受影响的包：

```sh
go test ./framework/nest/ ./framework/entity/ ./gameplay/actionflow/
go test ./infra/base/fctx/ ./infra/base/lock/ ./infra/base/worker/ ./infra/base/goroutine/
```

按主题筛选用例时，常用的方向是 `Test.*Memory`、`Test.*Pipelined`、`Test.*Guard`、`Test.*Cold`：

```sh
go test -run 'Test.*Pipelined' ./framework/nest/
```

其他情况：

- 行为变化跨了包，跑全仓测试。
- 改了并发相关的代码，加 `-race` 再跑一遍。
- 改了生成器，重新生成，确认没有漂移，并验证正式消费生成代码的工程。
- 依赖真实外部资源的测试，没有配置资源时会 SKIP。SKIP 不算通过，结果看 `go test` 实际输出的 PASS、FAIL 和 SKIP。
- 容量数字要有新的测量才能改。性能结论见[性能报告](../../performance/README.md)。

### 回归测试索引

下面按包列出测试文件和其中的代表用例，方便找到已有覆盖。多数文件只列了一部分用例，完整清单看文件本身。

<details>
<summary>准备验证改动时，展开测试目录</summary>

#### actionflow

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [action_runner_test.go](../../../gameplay/actionflow/action_runner_test.go) | `TestActionRunnerExplicitStartPrecedesQueue`、`TestActionRunnerEnqueueStartsIdleGroup`、`TestActionRunnerQueuedStartFailureContinuesQueue`、`TestActionRunnerRecoversTickPanic`、`TestRegistrySealAndBuilderPanic`、`TestAnActionThatCompletesInStartEndsAtOnceAndTheQueueMoves`、`TestTheCurrentActionCanKeepItselfOrRejectAReplacement`、`TestConflictRulesBlockOrPreemptOtherGroups`、`TestEndActionEndsTheCurrentOrAQueuedActionByID`、`TestFreezingIsCountedAndCancelModeInterruptsTheCurrentAction`、`TestCancelFreezeFromACallbackInterruptsAfterTheCallback` | |
| [deferred_test.go](../../../gameplay/actionflow/deferred_test.go) | `TestCallbackMutationsAreDeferredUntilTheOuterCallReturns`、`TestDirectStartFailureEndsTheActionOnce`、`TestDeferredStartThatCanNoLongerRunStillEndsItsID`、`TestHookStartStillPrecedesQueuedActions`、`TestEndAllEndsEverythingBeforeCallbackMutationsRun` | |
| [mission_test.go](../../../gameplay/actionflow/mission_test.go) | `TestMissionRunnerBuildFailurePreservesCurrent`、`TestMissionRunnerStartFailureCleansState`、`TestMissionCallbackMutationsAreDeferredUntilTheOuterCallReturns`、`TestDeferredMissionStartErrorsAreReported`、`TestMissionCallbacksThatKeepTriggeringEachOtherAreBounded` | |
| [heartbeat_test.go](../../../gameplay/actionflow/heartbeat_test.go) | `TestEachGroupBeatsAtItsCurrentActionsInterval`、`TestAGroupsBeatTicksOnlyThatGroupWithItsElapsed`、`TestAFrozenGroupStopsBeatingAndResumesOnRecover` | 经真实 Nest 和心跳驱动的用例在 `gameplay/movement` |
| [behavior_test.go](../../../gameplay/actionflow/behavior_test.go) | `TestBehaviorDeliversActionEndsToTheMissionBeforeTheObserver`、`TestBehaviorEndsAMissionsActionsWithTheMissionOnly`、`TestBehaviorClearLeavesNothingRunning`、`TestBehaviorFreezeAndRecoverThroughTheActionList`、`TestNewBehaviorRefusesABeatHostOfAnotherEntity`、`TestAMissionStepTimesOutRetriesAndFailsOnTheMissionHeartbeat`、`TestTheMissionHeartbeatFollowsTheCurrentStep`、`TestPlanRetriesAreCountedPerStep`、`TestBehaviorMetricsCountStartsEndsAndRunningActions` | |
| [nest_test.go](../../../gameplay/actionflow/nest_test.go) | `TestPlanStepTimeoutsRunOnTheRealMissionHeartbeat` | 真实 Nest 加心跳驱动 |

#### entity

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [entity_base_test.go](../../../framework/entity/entity_base_test.go) | `TestTouchUnTouch`、`TestUnTouchPanicsOnReferenceUnderflow`、`TestTouchAfterRemoved`、`TestClearCompletesAfterCleanupHookPanic`、`TestConcurrentTouch` | |
| [entity_contract_test.go](../../../framework/entity/entity_contract_test.go) | `TestGuardLocksNewInstanceWithDifferentMutex`、`TestGuardTreatsInstanceSharingTheHeldMutexAsHeld`、`TestGuardLockOrderCheckUsesInstance`、`TestGuardReleaseEntityKeepsSupersededLockAccounted`、`TestGuardUncomparableCustomMutexValueDoesNotPanic` | |
| [entity_event_test.go](../../../framework/entity/entity_event_test.go) | `TestEntityEventPublishRequiresGuard`、`TestEntityEventListenersRunInOrderAndStopAtFirstError`、`TestEntityEventDepthLimit`、`TestEntityEventSameEventReentry`、`TestEntityEventPerRootLimitCountsUnheardEvents`、`TestEntityEventNestedErrorIsNotRewrapped`、`TestEntityEventPanicClearsStack` | “监听出错整笔回滚”用真实 Nest 事务验证，用例在模块场景里：profile 的升级事件、enter 的首次初始化 |
| [entity_factory_test.go](../../../framework/entity/entity_factory_test.go) | `TestNewEntity_Create`、`TestEntityManagerCreateUsesInstanceDependencies`、`TestEntityManagerCreateInScopeLocksBeforePublication`、`TestEntityManagerCreateByUniqueIDGetsItsOwnLock`、`TestInitEntitySyncInstallsContentState`、`TestBuildEntity_RemoteManagedRequiresRemoteInterface`、`TestBuildEntityBindsTheDAOAggregateForPersistentEntities`、`TestEntityManagerCreateOutsideATransactionGoesThroughTheCreateAdmitter` | `CreateByUniqueID`：只给唯一号新建的实体用自己 ID 的锁。最后两条：持久实体绑定聚合，事务外新建经过准入门，契约见 [DataEngine 实现篇](03-dataengine.md)“必须保持的契约”第 12 条 |
| [entity_group_test.go](../../../framework/entity/entity_group_test.go) | `TestEntityGroupBaseDefaultsAndMutation`、`TestEntityGroupManagerIndexTracksAddUpdateRemove`、`TestEntityGroupManagerLifecycleEdges` | |
| [entity_manager_test.go](../../../framework/entity/entity_manager_test.go) | `TestEntityManager_AddGet`、`TestEntityManager_GetWithCategory`、`TestEntityManager_DuplicatePanics`、`TestEntityManager_Remove`、`TestEntityManagerDestroyRequiresDurableAdmissionBeforeRemoval`、`TestEntityManagerWithLockedRunsUnderTheEntityLockOnlyForTheManagedInstance` | |
| [entity_remote_test.go](../../../framework/entity/entity_remote_test.go) | `TestRemoteEntityBase_Interface`、`TestRemoteEntityBase_VersionVectorIsCoherent`、`TestRemoteEntityBase_IsRemoteCapable`、`TestRemoteEntityBase_GUId`、`TestRemoteSnapshotAllowStaleDoesNotBypassExpiry` | |
| [example_gen_test.go](../../../framework/entity/example_gen_test.go) | | |
| [kind_contract_test.go](../../../framework/entity/kind_contract_test.go) | `TestRegisterEntityKindDefsLeavesNoHalfBatch`、`TestBuiltEntityPolicyUsesKindPolicy`、`TestBuilderDefaultLifetimeFollowsKindPolicy`、`TestLateKindPolicyUpgradeConflictingWithBuilderIsRefused`、`TestRegisterEntityKindCategoryRefusesEachInvalidPair` | |
| [load_test.go](../../../framework/entity/load_test.go) | `TestLateRunLocalAfterNonNestLeaderLoadCompletedDoesNotBlock`、`TestNonNestLeaderHoldingAnotherLockColdLoadsWithoutDeadlock`、`TestNonNestLeaderHoldingLockNeededByPublishDoesNotDeadlock`、`TestALoaderPanicDoesNotWedgeTheEntity`、`TestWaitersOfAPanickingLoadAreReleased` | |
| [manager_access_test.go](../../../framework/entity/manager_access_test.go) | `TestManagerAccessPreservesOrderAndMissingEntries`、`TestManagerAccessGetManyLoadsColdEntitiesConcurrently`、`TestManagerAccessColdLoadIsSingleFlight`、`TestManagerAccessFlightWaiterHonorsOwnContext`、`TestLoadedOnlyLookupNeverStartsOrJoinsColdLoad` | |
| [registry_fixture_test.go](../../../framework/entity/registry_fixture_test.go) | | |
| [remote_mirror_test.go](../../../framework/entity/remote_mirror_test.go) | `TestRemoteObservationCoversFollowsAdmissionOrder`、`TestRemoteMirrorReaderDTOMutationDoesNotPolluteCache`、`TestRemoteMirrorReaderNeedsNoRegistrationBesideTheOwner`、`TestRemoteMirrorReaderRejectsForeignIdentityAndSchema`、`TestRemoteSnapshotReadExitsShareOnePostCondition` | |
| [remote_snapshot_test.go](../../../framework/entity/remote_snapshot_test.go) | `TestRemoteSnapshotCacheAppliesDeltaAndRejectsGap`、`TestRemoteSnapshotCacheBoundsVersionWaiters`、`TestRemoteSnapshotPayloadCannotMutateCache`、`TestRemoteSnapshotLinearizableAlwaysLoadsAuthority`、`TestRemoteSnapshotCachedMissDoesNotLoadAuthority` | |
| [remote_snapshot_write_guard_test.go](../../../framework/entity/remote_snapshot_write_guard_test.go) | `TestRemoteSnapshotCacheWritesStayInTheListedFunctions` | |
| [subject_sync_test.go](../../../framework/entity/subject_sync_test.go) | `TestFrozenSyncPayloadOwnership`、`TestSubjectSyncPrepareCommitProfiles`、`TestSubjectSyncReclaimsAbandonedPrepare`、`TestSubjectSyncAbortAndConcurrentDirty`、`TestSubjectSyncSnapshotDoesNotAdvanceVersion` | |
| [unload_resync_test.go](../../../framework/entity/unload_resync_test.go) | `TestUnloadReloadsSubscribedSubjectFromAuthority`、`TestUnloadWithoutSubscribersDoesNotReload`、`TestUnloadRetractsWhenAuthorityHasNoEntity`、`TestUnloadRetractsAfterBoundedReloadFailures`、`TestUnloadResyncSharesTheLoadWithConcurrentAccess` | |

#### fctx

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [ctx_test.go](../../../infra/base/fctx/ctx_test.go) | `TestCurrentContext_NilWithoutStore`、`TestCurrentContext_Release`、`TestCurrentContext_NestedReleaseRestoresParent`、`TestCurrentContext_PerGoroutine`、`TestContext_KV` | |
| [worker_test.go](../../../infra/base/fctx/worker_test.go) | `TestShortWorkerIsLocalExecutionState`、`TestLongAndIOWorkerStateDoesNotTravelWithSnapshot` | |

#### goroutine

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [goroutine_test.go](../../../infra/base/goroutine/goroutine_test.go) | `TestParallelSlice`、`TestParallelSliceCollect`、`TestSafeFuncWithTryCountWrapsLastError`、`TestSafeFuncWithTryCountRecoversPanic`、`TestSafeFuncWithTryCountZeroCountStillRunsOnce`、`TestLocalMapKeepsEachGoroutineEntrySeparate` | |
| [mpsc_queue_test.go](../../../infra/base/goroutine/mpsc_queue_test.go) | `TestMPSCQueue_Basic`、`TestMPSCQueue_Full`、`TestMPSCQueue_MPSC`、`TestMPSCQueue_PowerOfTwo` | |
| [task_pool_test.go](../../../infra/base/goroutine/task_pool_test.go) | `TestTaskPoolNormalizesZeroWorkerCount`、`TestSubmitRefusesAPoolThatIsNotRunningAndAClosedWorker`、`TestTaskPoolStartAfterShutdownIsRefused`、`TestTaskPoolShutdownBeforeStartStillStopsALaterStart`、`TestSubmitRacingShutdownNeverPanics` | |

#### lock

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [cputime_unix_test.go](../../../infra/base/lock/cputime_unix_test.go) | | |
| [cputime_windows_test.go](../../../infra/base/lock/cputime_windows_test.go) | | |
| [lock_test.go](../../../infra/base/lock/lock_test.go) | `TestReentrantMutexInnerUnlockDoesNotReleaseTheLock`、`TestReentrantMutexTryLockIsReentrantForOwnerOnly`、`TestReentrantMutexUnlockWithoutOwnershipPanics`、`TestReentrantMutex_TryLock`、`TestReentrantMutex_Contention` | |
| [reentrant_mutex_bench_test.go](../../../infra/base/lock/reentrant_mutex_bench_test.go) | | 基准 |

#### nest

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [admission_probe_bench_test.go](../../../framework/nest/admission_probe_bench_test.go) | | 基准 |
| [await_test.go](../../../framework/nest/await_test.go) | `TestBusinessPoolsShareAllTargetTails`、`TestAwaitReleasesTailAndRepliesOnlyAfterResume`、`TestAwaitDynamicTargetsAndWaitGuards`、`TestAwaitInvalidSignatureDoesNotStartWork`、`TestAwaitShutdownWaitsForIOAndReportsResumeRejection` | |
| [cast_test.go](../../../framework/nest/cast_test.go) | `TestCastPlayerCanCastAllianceAndOtherByCategoryOrder`、`TestCastAllianceCanCastOtherByCategoryOrder`、`TestCastRejectsReverseCategoryOrder`、`TestCastRejectsRemoteAfterLocalBeforePreparingDistributedLock`、`TestCastRejectsInvalidTargetID` | |
| [cast_transaction_test.go](../../../framework/nest/cast_transaction_test.go) | `TestCastTransactionRollbackWithoutSync`、`TestCastPipelinedReleasesAndStampsWithoutSync`、`TestCastCaptureFailureFailsTheTransactionEvenIfSwallowed`、`TestCastTargetRemovedWhileWaitingNamesTheTarget`、`TestReleaseCastOfDestroyedInstanceKeepsRecreatedLock` | |
| [client_test.go](../../../framework/nest/client_test.go) | `TestClientRequestCarriesContextAndReturnsResult`、`TestClientDispatchCarriesOnlyFrameworkEnvelope`、`TestClientAdmissionReportsQueueFull`、`TestClientRejectsCanceledContextBeforeAdmission`、`TestClientFenceRejectsAdmissionWithCause` | |
| [cold_target_test.go](../../../framework/nest/cold_target_test.go) | `TestColdTargetDeletedInAuthorityAnswersEntityDeletedCode`、`TestColdTargetMissingInAuthorityAnswersEntityNotFoundCode`、`TestDefaultSenderPreparesColdDeclaredTargetsOnIOWorker`、`TestDeclaredTargetEvictedAfterAdmissionMovesToIOKeepingOrder`、`TestAdmissionNeverRunsCustomGetterOnSender`、`TestDelayedAdmissionIsNotSerializedByCustomGetter`、`TestAdmissionColdProbeRequiresLoadedChecker` | 删过档的目标回 `CodeEntityDeleted`，错误不算 not found。权威里不存在的目标在单目标、多目标、分组三种形态下都回 `CodeEntityNotFound`，并保留原错误 |
| [commit_reply_test.go](../../../framework/nest/commit_reply_test.go) | `TestCommittedRemoteReplyIsNotRequeued`、`TestCommittedLocalReplyIsNotRequeued`、`TestAfterCommitPanicKeepsCauseChain`、`TestMemoryHandlerReleaseHookPanicCarriesSentinel`、`TestUncommittedLocalReleaseHookPanicHasNoSentinel` | |
| [create_in_handler_test.go](../../../framework/nest/create_in_handler_test.go) | `TestCreateInScopePipelinedWithoutWatermarkWaitsForDurable`、`TestCreateInScopeRevokedWhenHandlerFails`、`TestCreateInScopeRevokedWhenStrictCommitRejected`、`TestCreateInScopeCommittedEntitySyncsAfterCommit`、`TestCreateOutsideTransactionUnchanged`、`TestAFailedCreateLeavesNoPersistentWrite`、`TestACreateThatLosesToAnExistingIDLeavesNoPersistentWrite`、`TestAFailedCreateThatTouchedOtherStateRollsBackTheTransaction`、`TestCreateInHandlerRefusesARemoteEntityTheMessageDidNotDeclare` | `TestAFailedCreateLeavesNoPersistentWrite` 覆盖 builder、组件 Init、OnInitFinish 三处失败，每处都验证三种情形：isolated 事务里处理错误、handler 处理错误后继续、handler 把错误上抛。另有 memory 事务和成功对照。最后一条覆盖本消息批次之外的 Remote 托管实体：handler 里只能持久写本消息声明的 Remote 托管实体，见 [Remote 实体](../REMOTE_ENTITY.md) |
| [create_lock_bench_test.go](../../../framework/nest/create_lock_bench_test.go) | | 基准 |
| [create_lock_conflict_test.go](../../../framework/nest/create_lock_conflict_test.go) | `TestHandlerCreateCrossOrderResolvesWithoutDeadlock`、`TestHandlerCreateThenHigherGroupCastDoesNotFormCycle`、`TestSameIDCreateDoesNotOccupyShortPool`、`TestSwallowedCreateLockConflictStillRollsBack`、`TestMemoryHandlerCreateHoldsLockUntilHandlerEnds` | |
| [create_removal_window_test.go](../../../framework/nest/create_removal_window_test.go) | `TestHandlerCreateInsideDestroyWindowIsTreatedAsLockConflict`、`TestHandlerCreateInsideRevokeWindowIsTreatedAsLockConflict`、`TestOuterCreateAfterNestedRevokeInSameGuardFailsDeterministically`、`TestCreateInOtherManagerAfterSameIDRevokeKeepsRemovalWindowConflict`、`TestDestroyThenRecreateSameIDInHandlerLocksNewInstance` | |
| [dispatch_compare_bench_test.go](../../../framework/nest/dispatch_compare_bench_test.go) | `TestDispatchComparisonSingleIDContract`、`TestDispatchComparisonIDsStayInShortPool` | |
| [dispatch_metrics_test.go](../../../framework/nest/dispatch_metrics_test.go) | `TestDestroyedDispatchersLeaveNoSeries`、`TestADispatcherSharingItsNameKeepsTheSeries`、`TestADispatcherThatDidNotDrainKeepsItsSeriesUntilItDoes`、`TestTheIORerouteSeriesGoesWithItsDispatcher`、`TestNestStageMetricsFollowExecutionPaths` | |
| [dispatch_queue_test.go](../../../framework/nest/dispatch_queue_test.go) | `TestTwoPoolsOrderAllTargetsWithoutOccupyingShortWorker`、`TestQueueSharedPredecessorsJoinAndSplit`、`TestIOPoolUsesSharedWorkersAndBoundedWaiting`、`TestIOLoadAndHandlerUseDifferentWorkers`、`TestQueueStatsSeparateDependencyAndWorkerWait`、`TestQueueWorkerRunsAfterQueueBetweenJobsWithoutLock` | |
| [dispatch_test.go](../../../framework/nest/dispatch_test.go) | `TestDispatchLockingWithoutGuardScopeNeverReturnsCallerGuardToPool`、`TestDispatchLockingGroupRetryInScopeKeepsGuardUntilScopeEnds`、`TestDispatchEntriesRequireGuardScope`、`TestBroadcastReleasePanicBalancesTouchesAndContinues`、`TestDispatchRoutesPreserveArgumentsAndReleaseOnEveryOutcome` | |
| [short_stage_test.go](../../../framework/nest/short_stage_test.go) | `TestShortStageRejectsDirectColdAccessBeforeIO`、`TestShortContinuationRejectsSelfDispatchAndSavedIOExecutorRunsInline`、`TestShortBroadcastReportsColdTargetAndContinues`、`TestIOHandlerRunLocalDoesNotWaitForOwnPool`、`TestRunLocalExecutesOnTheShortPoolAndIsBoundToTheCommitter` | |
| [fixtures_test.go](../../../framework/nest/fixtures_test.go) | | 测试夹具 |
| [group_lock_test.go](../../../framework/nest/group_lock_test.go) | `TestEntityLockGroupScopeAvailableForGroupedDispatch`、`TestEntityLockGroupScopeNilForNormalDispatch`、`TestEntityLockGroupSnapshotDetectsMembershipChange`、`TestEntityLockGroupSnapshotDetectsPendingTransition`、`TestLockDispatchEntitiesForHandlerRetriesEpochChangeWhileWaiting` | |
| [handler_meta_test.go](../../../framework/nest/handler_meta_test.go) | `TestHandlerMetaRollbackRequiresExplicitDurability`、`TestDefaultHandlerRegistrationUsesDurableAsyncPolicy`、`TestTransactionPolicyParsingRejectsLegacyAndUnknownValues`、`TestHandlerHotcodePatch`、`TestInstanceScopedHandlersDoNotCollideAcrossEngines` | |
| [hot_path_bench_test.go](../../../framework/nest/hot_path_bench_test.go) | | 基准 |
| [memory_durability_test.go](../../../framework/nest/memory_durability_test.go) | `TestMemoryTransactionPersistentWriteFailsAndRollsBack`、`TestMemoryTransactionNonPersistentWriteSucceeds`、`TestMemoryFastPathPersistentSetterStillPanics`、`TestMemoryTransactionCreatedEntityPersistentWriteFails`、`TestMemoryRemoteBatchLocalPersistentWriteRefused` | |
| [nested_fence_wal_test.go](../../../framework/nest/nested_fence_wal_test.go) | `TestOuterCommitAfterNestedAcceptFailureIsRefusedBeforeWAL` | |
| [nested_isolated_test.go](../../../framework/nest/nested_isolated_test.go) | `TestIsolatedCommitThenOuterLockTimeoutIsNotRequeued`、`TestIsolatedCommitThenOuterFailureCarriesSentinel`、`TestIsolatedRejectedThenOuterLockTimeoutStillRequeues`、`TestNestedIsolatedIndeterminateFencesBeforeReturning`、`TestNestedIsolatedIndeterminatePropagatedKeepsSentinels` | |
| [non_rollback_requeue_test.go](../../../framework/nest/non_rollback_requeue_test.go) | `TestNonRollbackHandlerCreateConflictIsNotRequeued`、`TestNonRollbackHandlerCreateConflictSuppressesLaterLockTimeoutRequeue`、`TestNonRollbackHandlerCreateInLockOrderStillWaits`、`TestNonRollbackHandlerCastTargetRemovedWhileWaiting`、`TestNonRollbackHandlerTransientFailureIsNotRequeued` | |
| [optimization_bench_test.go](../../../framework/nest/optimization_bench_test.go) | | 基准 |
| [persist_change_test.go](../../../framework/nest/persist_change_test.go) | `TestMarkPersistRequiresActiveTransaction`、`TestPersistChangeCoalescesOneParticipant`、`TestMarkPersistFullDropsCoveredSubpaths`、`TestAddReceiptDeduplicatesAndRejectsDigestConflict`、`TestSetReceiptPayloadPreservesBoundIdentity`、`TestNewEntityFirstPersistentCommitWritesEveryDAO` | |
| [pipelined_bench_test.go](../../../framework/nest/pipelined_bench_test.go) | | 基准 |
| [pipelined_commit_test.go](../../../framework/nest/pipelined_commit_test.go) | `TestPipelinedCommitReleasesLocksBeforeDurable`、`TestPipelinedEnqueueRejectionRollsBack`、`TestPipelinedIndeterminateAbandonsWithoutRollback`、`TestPipelinedRequiresCapableCommitter`、`TestPipelinedAllowlistGatesHandlers` | |
| [pipelined_completion_test.go](../../../framework/nest/pipelined_completion_test.go) | `TestAsyncCompletionFreesWorkerDuringDurableWait`、`TestAsyncCompletionKeepsSameEntityCommitOrder`、`TestAsyncCompletionIsPerHandler`、`TestAsyncAndPhase1CompletionsKeepSameEntityLSNOrder`、`TestAsyncCompletionKeepsOrderWhenPumpIsSaturated`、`TestAsyncCompletionLeavesNonPipelinedHandlersUnchanged`、`TestOrdinaryCommitsWaitForEarlierAsyncCompletion`、`TestOrdinaryCommitOnOtherEntityIsNotDelayed`、`TestMultiEntityCommitWaitsForAsyncCompletionOnSecondaryEntity`、`TestTryBatchTargetBehindAsyncCompletionIsConverted`、`TestDeclaredAsyncCompletionLetsTheNextRequestOnTheEntityStart`、`TestAsyncCompletionDeclarationRequiresPipelined` | 有在途异步完成时，普通事务的回复不会先于它。同一实体上 async、strict、memory 事务的回复和 AfterCommit 都排在更早的异步完成之后，计数归 0 后走快路径。最后两条覆盖 handler 在 `HandlerMeta` 里声明异步完成。机制见 [Pipelined 提交](../NEST_PIPELINED_COMMIT.md) 的“异步完成”一节 |
| [remote_commit_test.go](../../../framework/nest/remote_commit_test.go) | `TestCachedRemoteAccessWithAllowStaleStillAcceptsAnOlderSnapshot`、`TestNestedCommitInRemotePrepareAlongsideCommittedLocalPartKeepsReplyText`、`TestRemoteReleaseHookPanicAfterDurableCommitStillCommits`、`TestRemoteManagedDispatchRejectsBroadcast`、`TestFinalizeRemoteWriteBatchProducesValidWALMutation` | |
| [remote_dispatch_test.go](../../../framework/nest/remote_dispatch_test.go) | `TestRemoteStagesDoNotBlockCostLogicWorker`、`TestRemoteStagesPreserveOrderAndDrainBeforeShutdown`、`TestRemoteStagesCancelAndFenceAfterPrepareCloseBatch`、`TestRemoteStagesFullShortQueueReservesContinuation`、`TestRemoteStagesReturnContextAndConfirmAfterGuardRelease` | |
| [sync_modes_test.go](../../../framework/nest/sync_modes_test.go) | `TestNestSyncModesShareCommitAndUnlockBoundaries`、`TestNestOnChangeRunsWithoutWaitingForInterval`、`TestNestSyncRollbackPreservesOlderPending`、`TestNestPipelinedSyncWaitsForConfirmationAndUnlock`、`TestNestSyncRejectedCommitDoesNotFreezeOrPublish` | |
| [ticker_test.go](../../../framework/nest/ticker_test.go) | `TestTickerPanickingCallbackStopsNeitherTheTickerNorItsPeers`、`TestTickerStopBeforeStartIsSafeAndFinal`、`TestTickCallbacksRegisteredAfterStartTakeEffectInOrder`、`TestTickerConcurrentStartStopAlwaysClosesStartedRun`、`TestTickerStateIsInstanceScoped` | |
| [try_batch_test.go](../../../framework/nest/try_batch_test.go) | `TestTryBatchConflictRunsAfterAdmittedSameIDJob`、`TestTryBatchClaimQueuesLaterSameIDJobBehindTheBeat`、`TestTryBatchLockBusyConvertsToSingleJob`、`TestTryBatchConversionRejectedIsHandedBack`、`TestTryBatchKeepsPerTargetTransactionSemantics`、`TestTryBatchYieldsWorkerAfterTimeSlice`、`TestTryBatchRefusesTargetsAfterFence`、`TestTryBatchStopsUnstartedTargetsAfterFenceInsideGroup`、`TestTryBatchBusyTargetIsHandedBackAfterFenceInsideGroup`、`TestTryBatchDrainsOnShutdown`、`TestTryBatchHandBackReasonsAndPoolRouting`、`TestTryBatchAlternatesWithOrdinaryJobs` | 前两条对应两条约束。一：冲突的目标转成单目标作业，排在已准入的同 ID 消息之后。二：认领期间后到的同 ID 消息在依赖队列里等这一拍 |
| [transaction_test.go](../../../framework/nest/transaction_test.go) | `TestCommitRunsEveryCallbackAndReportsAPanickingOne`、`TestCommitIsIdempotent`、`TestPreCommitRejectionsCarryErrCommitRejected`、`TestPrepareCommitRecordPreservesMutationIdentity`、`TestRollbackStateRestoresDaoAndDirty` | |

#### worker

| 文件 | 代表用例 | 说明 |
| --- | --- | --- |
| [context_test.go](../../../infra/base/worker/context_test.go) | `TestWorkerCreatesFreshContextForEveryTask`、`TestPoolGoCreatesDetachedContext`、`TestPoolGoRejectsUntrackedLifetime` | |
| [worker_test.go](../../../infra/base/worker/worker_test.go) | `TestWorker_ProcessesTasksAndStops`、`TestWorker_AcceptedTasksSurviveConcurrentClose`、`TestWorker_CloseWakesIdleWorker`、`TestTryDispatchRefusesBeforeStartAfterStopAndWhenTheQueueIsFull`、`TestPoolStopWithContextReturnsWhenHandlerIsBlocked` | |

</details>

## 6. 调度队列的数据布局

### 排队对象的紧凑布局

`dispatchJob` 保留 ID tail 和多 ID 依赖计数。三个布尔标志放在一起，指针和切片放在前部。ID 和计数器不缩窄。

准入时刻和就绪时刻存成相对 `dispatchQueue.clockOrigin` 的单调偏移，等待统计用两个偏移相减。原点在构造队列时固定，转慢或停机重试都不会改变它。

不要把这两个时刻改成 UnixNano。墙钟一调整，等待时间就错了。

64 位下的对象大小和基准结果见[调度性能记录](../../performance/NEST-DISPATCH-BENCHMARK.md)。

### 调度目标的存储所有权

`newDispatchJob` 遇到单目标时，直接把 ID 写进 job 内嵌的数组，再建一个只读切片指向它。没有目标的消息也走这条路，用 ID 0 作为顺序域。多个目标由 `dispatchIDs` 复制、排序、去重。

不要把 job 的可变缓冲区交给通用函数去填。

job 发布到队列以后，目标集合一直不变，直到收尾。消息里的目标切片之后再怎么改，都不影响队列的依赖登记和释放。ID tail 的顺序，以及业务池和 I/O 池的容量契约，都不受这一布局影响。

## 限制

- `Await` 只能用在无回滚的 memory handler 里。在事务、Remote 写批次、广播或批量作业里调用会返回 `ErrAwaitContext`。
- Await 恢复段的新目标和原段的旧目标之间没有跨段原子性，不要指望两段像一笔事务一样提交。
- 删档码 `CodeEntityDeleted` 只守 GetOrCreate。handler 里直接 Create 不读存储，所以新建实体必须用 id-gen 分配的新 ID。
- 心跳缺省走批量作业，一个 worker 一次会被占住约“时间片 + 一组的执行时间”，普通业务消息的 p99 会略高。在乎这点时把 `heartbeat.delivery` 设为 `dispatch`，这个值启动时确定，运行期不能切换。
- 失败创建的相关测试用记录型 committer 检查提交边界，不覆盖真实 WAL 或 Mongo 的崩溃恢复。
- [调度对照基准](../../performance/NEST-DISPATCH-BENCHMARK.md)是早期两通道版本的样本，不能用来说明三池或反射恢复的性能。
