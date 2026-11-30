# Nest Pipelined 提交（DurabilityPipelined）

`DurabilityPipelined` 是 Nest handler 的一种持久级别。它在 WAL 记录入队、拿到 LSN 之后就放掉实体锁，fsync 在锁外由组提交完成。回复、AfterCommit、Sync 外发这些离开进程的东西，仍然要等记录持久之后才放行。

`DurabilityStrict` 在实体锁内等 WAL fsync，热点实体的锁持有时间因此包含一次毫秒级 fsync，排在后面的请求都被 I/O 拖住。pipelined 把锁持有时间和 fsync 时间分开。给写得多的 handler 选持久级别、写 AfterCommit 钩子，或者排查 pipelined 的回复延迟时，读这篇。

## 最短用法

在 handler 上声明 pipelined。如果同一时刻有很多请求打到同一个实体（全服唯一的 World、热点联盟），再加上 `completion=async`：

```go
//roost:nest rollback=undo durability=pipelined completion=async
func handlerRecordEnter(target view.IStatsEntity) error {
	target.Stats().RecordEnter()
	return nil
}
```

这段是 demo 里 World 的登录计数。加 `completion=async` 之前，先确认这个 handler 的 AfterCommit 钩子能在完成池上运行，见“AfterCommit 的运行环境”一节。

用 `wiring/dataengine` 装配时不用再写代码。下面三个配置键控制名单和完成池：

| 配置键 | 缺省 | 说明 |
| --- | --- | --- |
| `nest.pipelined.allowlist` | 空 | 允许 `durability=pipelined` 的 handler。空表示全部允许。声明 pipelined 的 saga 原生步骤由框架自动加入，不用写 |
| `nest.pipelined.async_workers` | 4 | 异步完成池的 worker 数，写 0 取缺省。进程里没有用异步完成的 handler 时不建完成池，本项不起作用 |
| `nest.pipelined.async_queue_capacity` | 8192 | 完成队列容量，写 0 取缺省。队列满时该事务降级为在派发 worker 上等 WAL，计入 `nest.pipelined.async_total{result="degraded"}` |

## 选择持久级别

| 级别 | 锁内做什么 | 回复时机 | 同一实体的下一条请求 |
| --- | --- | --- | --- |
| strict | WAL 写入 + fsync | 持久后 | 等这条回复后才开始，约每次 fsync 一条 |
| pipelined | 只把记录入队，拿到 LSN | 持久后，派发 worker 在锁外等 | 同上，约每次 fsync 一条 |
| pipelined + `completion=async` | 只把记录入队，拿到 LSN | 持久后，由完成池发出 | 这条入队后就开始，一次 fsync 覆盖一批 |

只声明 pipelined 解决的是锁被 fsync 占住的问题，解决不了单个热点实体经派发器的吞吐。原因是派发器按实体 ID 排一条准入链：同一实体的下一条消息要等这条作业结束才开始，作业包括回复。pipelined 的派发 worker 虽然放了锁，仍在锁外等票据，作业要到持久之后才结束。所以经 Sender / Dispatch 打到同一个实体的同步请求，在 strict 和只声明 pipelined 时都是“每次 fsync 一条”。

异步完成让派发 worker 在 Enqueue 之后就把收尾交给完成池，作业立即结束，准入链放下一条。回复仍在持久之后，同实体的回复按 LSN 顺序发出。

strict 的热点实体只能每次 fsync 一条，这是 strict 契约的固有代价：锁持有时间里就有 fsync。需要吞吐的热点写选 pipelined + 异步完成。只计数、不看结果的热点写，更简单的做法是只投递（`Send_`），不在请求关键路径上同步等。

## 和 strict 的差别

| 方面 | Strict | Pipelined |
| --- | --- | --- |
| 锁内 I/O | WAL 写入 + fsync | 只做 WAL 入队：内存拷贝和 LSN 分配 |
| 拒绝点 | `Commit` 可以拒绝，拒绝后内存回滚 | `Enqueue` 是唯一拒绝点，在锁内同步完成。校验、大小限制、缓冲背压都前移到这里，拒绝后内存回滚。Enqueue 成功之后不会再出现 CommitRejected |
| fsync 失败 | `ErrCommitIndeterminate`，事务 abandon，引擎 fence | 相同：票据以 `ErrCommitIndeterminate` 完成，事务 abandon，引擎 fence。内存不回滚，因为后续事务可能已经基于这个状态入队，回滚会造出第二条历史 |
| AfterCommit 钩子 | 持久后执行。在 Guard 作用域里排在放锁之后 | 放锁并且持久之后执行。钩子本来就只允许做外部副作用、不能碰实体状态。改用 pipelined 前审计已有钩子 |
| 回复时机 | 持久后，在锁内等 | 持久后，在锁外等；开了异步完成时由完成池发出 |

## 提前放锁为什么正确

1. Enqueue 在实体锁内做，所以同一实体上 LSN 的顺序就是变更的顺序。
2. WAL 只有一条日志，按 LSN 顺序 fsync，因此有**前缀持久性**：任一记录落盘，LSN 更小的记录都已落盘。
3. 由 1 和 2，进程内的级联脏读不用阻止。T2 读到 T1 还没落盘的状态时，T2 一定在 T1 入队之后才拿到实体锁，所以 T2 的 LSN 大于 T1。崩溃只会截掉 LSN 的后缀，重放出的历史不可能“有 T2 没 T1”。跨实体也一样：T2 入队时持有它读过的全部实体的锁，它的 LSN 分配晚于任何被它观察过的记录。
4. 唯一要堵住的是脏状态离开进程，这由**外化闸门**负责：一切离开进程的东西都等到 `durableLSN >= tx.LSN`。transactional outbox 的 Effects 内嵌在 `CommitRecord` 里，由 committer 在 fsync 之后投递，本来就满足闸门。

Nest 的四条运行时不变量在 pipelined 下全部保持。其中“成功不能先于 commit point 被观察”这一条，strict 靠不放锁保证，pipelined 靠外化闸门保证。

## 契约

下面这些在 pipelined 和异步完成下都成立：

- strict 回复前已持久。strict 仍在锁内等 fsync。
- async 回复前已写入页缓存，进程崩溃不丢。
- pipelined 的回复、AfterCommit、entitysync 外发、投影都在 `DurableLSN >= LSN` 之后。
- 同一实体的提交按锁序分配 LSN，完成按 LSN 序。异步完成之后在同一实体上提交的普通事务，回复不早于它。
- WAL 只有一条日志，任一记录持久则 LSN 更小的都持久。`DurableLSN` 只由成功的 fsync 推进，只覆盖这次 fsync 开始之前已经写完的记录。
- checkpoint 不越过已刷盘的内容：`WAL.Ack` 先刷段，再存 checkpoint。WAL 进入 terminal 之后，checkpoint 不再前进，`DurableLSN` 不再前进，也不再 fsync。
- fsync 失败是粘滞的：一次失败就以 `ErrCommitIndeterminate` 进入 terminal，之后任何“成功”都不采信。

## 接口

接口在 `framework/nest`：

```go
const (
	durabilityUnset DurabilityPolicy = iota // 未声明
	DurabilityMemory
	DurabilityAsync
	DurabilityStrict
	DurabilityPipelined // 配置与 //roost:nest 里写 "pipelined"
)

// CommitTicket 在已入队记录持久时完成。
type CommitTicket interface {
	LSN() uint64
	Done() <-chan struct{}
	Err() error // nil 或 ErrCommitIndeterminate，不允许其他错误
}

// PipelinedTransactionCommitter 是 committer 的可选能力。
// Enqueue 在持实体锁时调用：同步完成全部可拒绝的校验与缓冲准入，分配 LSN 后立即返回；
// 组提交负责完成票据。
// DurableLSN 是单调水位：LSN 不大于它的记录都已持久（前缀持久）。
type PipelinedTransactionCommitter interface {
	TransactionCommitter
	Enqueue(ctx context.Context, record CommitRecord) (CommitTicket, error)
	DurableLSN() uint64
}
```

约束：

- 持久的 handler 都要求 `Rollback != RollbackNone`。pipelined 的 Enqueue 被拒绝时仍靠内存回滚。
- `Enqueue` 遇到背压时同步拒绝，不排队等待。调用方持着实体锁，等待会把背压变成锁占用。
- committer 没有实现 `PipelinedTransactionCommitter` 时，派发直接报错，不会悄悄降级成 strict。悄悄降级会掩盖部署配置错误。

| 错误 | 什么时候出现 |
| --- | --- |
| `ErrPipelinedCommitterRequired` | handler 声明了 pipelined，装配的 committer 没有实现 `PipelinedTransactionCommitter` |
| `ErrPipelinedNotAllowed` | handler 声明了 pipelined，但不在引擎的 pipelined 白名单里 |
| `ErrAsyncCompletionRequiresPipelined` | 注册期错误：`HandlerMeta.AsyncCompletion` 和非 pipelined 的持久级别一起声明。生成期按同一条规则报错 |
| `ErrRollbackUnsupported` | 注册期错误：持久的 handler 声明了 `RollbackNone` |
| `ErrCommitIndeterminate` | Enqueue 成功后 fsync 结果未知。事务 abandon、不回滚，引擎 fence |

## 提交顺序

`invokeWithTransaction` 里没开异步完成的 pipelined 提交：

```text
1. handler 成功 → prepareCommitRecord()          # participant 物化 after-image，锁内
2. ticket, err := committer.Enqueue(ctx, record)  # 锁内，唯一拒绝点
   err != nil → tx.Rollback() → 返回错误          # 与 Strict 的 CommitRejected 路径相同
3. 为每个捕获实体记录 lastCommitLSN = ticket.LSN() # 锁内，EntityBase 与 SubjectSyncState 各一份原子副本
4. releaseLocks()                                 # 提前放锁
5. <-ticket.Done()                                # 锁外等持久
   Err() == ErrCommitIndeterminate → tx.abandon() + fence
6. tx.Commit()（AfterCommit 钩子）→ 结果返回回复路径
```

下面两条路径不提前放锁，在锁内等持久，表现和 strict 相同，语义仍然正确：

- `RemoteWriteBatch != nil` 的跨服写事务。跨服写有自己的两阶段协议和 fence 逻辑。
- `broadcastDispatch` 的每实体事务。它的放锁和 Guard 清理绑在一起。批量作业（try-batch）同样在锁内提交。

这些路径经 `committer.Commit` → `WAL.Append` 提交，记录上的持久级别仍是 pipelined。`Append` 对 strict 和 pipelined 记录都等所在批 fsync 之后才返回，所以放锁、Sync Confirm、AfterCommit 都不会早于持久。

## 外化闸门

`EntityBase.lastCommitLSN` 是闸门用到的实体状态。它是原子值，在 Enqueue 成功后、仍持锁时更新。实体启用 subject sync 时，`SubjectSyncState` 同时持有一份副本。

entitysync 通过 `entitysync.ManagerConfig.DurableWatermark`（`func() uint64`）拿到水位。`Manager.Flush` 对每个 subject 的捕获判断 `CommitLSN <= watermark()`。delta 和快照都带 `CommitLSN`，和内容在同一把实体锁下取得。不满足时整个 subject 本 tick 跳过，dirty 和待发快照保留，下个 tick 重试，并计入 `entitysync_durability_gate_deferred_total`。组提交的 fsync 是毫秒级，同步 tick 是几十毫秒级，闸门带来的延迟在噪声水平。

Data Engine 的 Mongo 投影只消费已经进入统一 WAL 的记录，没有让实体快照抢先落地的第二条路径。

## nestwal 的实现

根模块的 `framework/nestwal` 实现了 `PipelinedTransactionCommitter`。

Enqueue：

- 编码记录，校验大小（超限返回 `ErrRecordTooLarge`），按 `MaxDiskBytes` 预留磁盘容量（不够返回 `ErrCapacity`）。
- WAL 已关闭返回 `ErrClosed`，已进入 terminal 返回 terminal 错误。
- 在 `enqueueMu` 下分配单调递增的 LSN，非阻塞地送进写入队列，并登记票据。LSN 顺序就是日志顺序。
- 写入队列满时同步拒绝，返回 `ErrCapacity`，计入 `nestwal.reject.total{reason="queue_full"}`。
- 成功返回后，唯一可能的失败是票据上的 `ErrCommitIndeterminate`。

写入与刷盘：

- 唯一的 writer goroutine 只写不刷。一批写完，async 记录立即回复。经 `Append` 到达的 strict 记录，以及回退到 strict 路径的 pipelined 记录，带着写入序号登记为等待者。批里有要求持久的记录时，writer 敲一下刷盘 goroutine。
- 刷盘 goroutine（`syncerLoop`）被敲，或者组提交 ticker 到期时，调用 `syncActive`：持 `syncMu`，在 `stateMu` 内取快照（写入序号、writtenLSN、当前段文件），放开 `stateMu` 做 fsync，再取 `stateMu` 发布结果。发布时把 syncedSeq 和 `DurableLSN` 推进到快照的位置，先推进水位，再按序完成快照覆盖的票据和等待者。
- fsync 进行中 writer 照常写、照常敲。敲门通道容量为 1，多次合并成一次。下一次 fsync 覆盖这期间写完的全部记录。
- `syncMu` 把物理 fsync 和当前段的轮转、关闭串起来：持 `syncMu` 时段文件不会被关闭或换掉。锁顺序是 `lifecycleMu → enqueueMu → ticketMu` 和 `checkpointMu → syncMu → stateMu → ticketMu`。writer 轮转时先放 `stateMu`，再按这个顺序取锁。writer 是唯一写者，放锁期间段和偏移不会变。
- fsync 失败，或者 fsync 期间写失败，WAL 进入 terminal，这次结果不发布。等待者和票据一律以 `ErrCommitIndeterminate` 完成，同时通过 `OnFatal` 通知宿主进程熔断。写入在 `stateMu` 内先查 terminal，terminal 之后不再写、不再登记等待者。
- 关闭时 writer 先停掉刷盘 goroutine，最后一次刷盘由 writer 自己做，覆盖排空时写入的全部记录。

阻塞式的 `Append` 是 `Projector.Commit` 和 `CommitSystem` 的入口。async 记录只等写入，由组提交 ticker 周期刷盘。strict 和 pipelined 记录等所在批 fsync 成功后才返回。`ctx` 只约束入队，入队之后一定等 writer 给出结论。

## 异步完成

### 开启方式

pipelined handler 满足下面任一条件时走异步完成：

- 自己声明：`HandlerMeta.AsyncCompletion = true`，生成标记写 `//roost:nest ... durability=pipelined completion=async`。只能和 pipelined 一起声明。
- 被 `NestOptionWithPipelinedAsyncCompletion(workers, queueCap, handlers...)` 的 `handlers` 点名。

`NestOptionWithPipelinedAsyncCompletion` 的规则：

- `workers` 和 `queueCap` 小于等于 0 时取缺省值 4 和 8192。多次调用时名单累加，`workers` 和 `queueCap` 取最后一次。
- `handlers` 为空时这个选项只给完成池定规模。没有任何 handler 声明 `AsyncCompletion` 时不建完成泵。
- 没有“全部”通配。点名的 handler 不是 pipelined 时没有作用。
- 引擎构造或实例注册时发现有 handler 声明了 `AsyncCompletion`，就在 Start 之前建完成泵。

异步完成只在走派发器的 single / multi / multi-group 路径上生效。直调、broadcast、批量作业（try-batch，锁内提交，不传完成路线）和 Remote 批次维持原来的语义。

名单和声明在引擎构造（包级注册表快照）、实例注册（`NestMgr.RegisterHandlerWithMeta`）和包级回退查找时解析成 `handlerEntry.asyncCompletion`。派发热路径只读这个布尔值，不按名字查表。

生产装配（`wiring/dataengine`）把 `saga.PipelinedNativeStepHandlers()` 作为点名名单传入，见“装配与观测”。框架内目前只有 saga 原生步骤用 pipelined，心跳不支持 pipelined。业务自己声明 pipelined 的 handler 不会悄悄得到异步完成，要异步完成得自己写 `completion=async`。

### 执行模型

- 派发 worker 不再停在票据上。完成体（AfterCommit 钩子、release 通知、RetChan 回复）在实体锁内提交给引擎级的完成泵，worker 立即处理下一条消息。
- 泵只做一件事：按 FIFO 等票据，然后转发。业务钩子在按实体哈希分配的完成 worker 池里执行，不同实体的慢钩子互不造成队头阻塞。
- 完成体只捕获普通值：容量为 1 的回复 channel 和 handler 返回值，不持有池化的 `Msg`。RetChan 有缓冲，客户端超时离开后发送回复也不会阻塞。
- 泵队列满时，这笔事务降级为在派发 worker 上原地等票据。这是同步降级，不会丢。降级只牺牲延迟，因为 worker 被占住，不影响顺序和正确性。
- 引擎 Shutdown 把未决的完成当作已受理的工作，排空之后才结束。
- indeterminate 的处理不变：完成体 abandon，不回滚，回复错误，fence 流程照旧。

### 同实体的完成顺序

同一实体上的完成严格按提交顺序，也就是 LSN 顺序，而且无条件成立。

有完成泵的引擎上，每个 pipelined 事务，无论是否走异步完成，都在实体锁内领取这个实体完成链上的一个节点。链序就是 LSN 序。下面四条执行路径都先等前驱完成再执行：

- 泵交给池执行。
- 池饱和时在泵内就地执行。
- 泵满时在派发 worker 上降级执行。
- 没走异步完成的 pipelined handler。

链等待不会死锁：一个节点只等更早的前驱和自己的票据，票据由 WAL 独立推进。

没走异步完成的 pipelined handler 在有完成泵的引擎上，其他行为不变：派发 worker 等票据，AfterCommit 在派发 goroutine 上执行，回复照常由派发路径发出，错误注解、重排判断、await 计划都不变。它在仍持锁时占一个链节点，AfterCommit 之前等同一主实体上的前驱完成。前驱可能是完成池上的异步完成事务：A 先提交，作业结束放掉 ID 准入链，B 接着在同一实体上提交。没有这个占位，B 的 AfterCommit 和回复可能早于 LSN 更小的 A。反方向（B 在前）由准入链保证：同一 ID 的后继要等 B 的作业结束才开始。占位让顺序不依赖准入链。

### 普通事务排在异步完成之后

异步完成事务 T1 在 Enqueue 后就放锁、结束作业。同一实体上紧接着提交的普通事务 T2，它的回复和 AfterCommit 不会早于 T1 的完成。普通事务指 strict、async、memory，以及回退到 strict 路径的 pipelined。没有这条保证时，T2 可以先回复、先跑 AfterCommit，async 的 T2 回复还可能把 T1 尚未持久的状态带出进程。entitysync 外发本来就按持久水位放行，不受影响。

实现在 `framework/nest/pipelined_completion.go` 的 `commitOrdering`，入口在 `runTransaction`。

计数：完成泵按实体 ID 分片计数“已在链上占位、尚未释放的异步完成节点”（`completionPump.asyncPending`，256 片，每片独占一条缓存行）。`linkAsync` 在持实体锁时加一，`release` 在节点完成（AfterCommit、回复）之后最后减一。计数按 ID 放在泵里而不是实体上，因为链本身按 ID 登记，实例被替换（Destroy 后重建、卸载后重载）时计数仍跟着 ID。分片只会多报，不会漏报。多报指同一分片里别的 ID 有在途节点，代价是一次链登记，前驱为空时不用等。不会漏报，因为计数在持锁时加，读方拿到同一把锁后才读。没走异步完成的 pipelined 节点不计数：它的派发 worker 占着 ID 准入链尾直到回复，同一 ID 的后继本来就排在后面。

快路径：引擎有完成泵时，不走 pipelined 提交的事务在 handler 开始前、仍持声明实体的锁时，对每个声明实体做一次原子读。全为 0 时什么都不做：不取 `chainMu`，不分配，不查 Guard。没有完成泵的引擎只多一次 nil 判断。

慢路径：有在途节点的实体，各在完成链上占一个节点（`pump.link`），链序等于锁序等于提交序。`await` 登记为 Guard 解锁后的第一个回调。事务收尾时，`release` 用 `defer` 登记在解锁回调的末尾，panic 时同样执行。执行顺序是：

```text
事务照常在锁内提交（strict 等 fsync，async 写入，memory 无记录）
→ Guard 放掉全部实体锁
→ await 等前驱完成
→ 嵌套的独立事务与本事务的 AfterCommit
→ release
→ dispatchNest 回复
```

等待不持锁，也不会死锁：

- strict、async、memory 的 AfterCommit 本来就排在 Guard 解锁之后（`RollbackTx.commit` 在 Guard 内把它们挂到 post-release），回复又在那之后。所以等待放在解锁之后、AfterCommit 之前，不需要改执行结构。
- 等待期间不持任何实体锁，只占着派发 worker 和本消息 ID 的准入链尾。
- `await` 只等链上严格更早的节点。异步完成节点只等自己的解锁屏障（放锁时已关闭，早于 T2 拿到锁）、更早的节点和 WAL 票据。它在完成池、泵内就地或派发 worker 降级时执行，都不需要 T2 占着的 worker 或准入链尾。普通节点同样只等更早的节点。
- 一个节点的全部登记都在它持有全部相关锁时完成。前驱放锁之后，后继才能拿到同一把锁再登记，等待关系只指向更早登记的节点，构不成环。
- 前提：异步完成的 AfterCommit 不能同步等同一实体上的 Nest 请求，因为那个请求排在 T2 占着的准入链尾之后。saga 原生步骤的回调只记下结论。

多实体：普通事务按全部声明实体检查，包括主实体和次实体。每个有在途节点的实体各占一个节点，全部等完。异步完成事务自己只在主实体（`completionEntityID`，第一个非 nil 实体）上占位和计数，所以只碰它次实体的普通事务不排在它后面。handler 内用 Cast 动态取得的实体不检查，这和同 ID 准入顺序只覆盖声明 ID 一致。框架内的异步完成事务只有 saga 原生步骤，原生步骤只写自己的实体。

批量作业（try-batch，心跳）不在 worker 上等。取得目标实体锁后读计数，有在途异步完成就放锁，和取不到锁一样转成单目标作业，由普通派发排在后面。broadcast 的每个目标在自己的 Guard 作用域里走同一条规则。

### AfterCommit 的运行环境

开了异步完成的 handler，AfterCommit 钩子在完成池的 goroutine 上运行：

- 没有请求上下文。绑定在 goroutine 上的 fctx、guard、`CurrentRollbackTx` 都看不到。
- 不持任何实体锁。
- 不能同步等同一实体上的 Nest 请求。

开启前审计已有钩子。

### 为什么不默认开启

异步完成需要逐个 handler 显式声明，不给全部 pipelined handler 默认打开：

- 它改变 AfterCommit 的执行环境，框架判断不了钩子是否依赖原来的环境。已有钩子可能读请求 ctx，或者在钩子里同步调同一实体。默认打开时这些代码一行不改就换了环境，编译不报错，只在运行期偶发出错。只有写 handler 的人能确认，所以由声明承担这份确认。
- 收益只在热点单实体。同一时刻只有一两条请求的实体（例如玩家自己的档）打开也不会更快，反而每条多一次进完成池的转手，多一个有容量上限（`nest.pipelined.async_workers` / `async_queue_capacity`）的排队与背压环节。
- 持久性上开不开都一样：回复与 AfterCommit 在持久之后，同实体按 LSN 序完成，崩溃恢复不变。

## 装配与观测

`wiring/dataengine` 和 `wiring/nest` 的接线：

- Data Engine Mod 独占 WAL，在 recovery barrier 完成后提供 committer。它实现了 `PipelinedTransactionCommitter`。
- 引擎选项用 `dataEngineMod.NestOptions()`。它带上 committer、`nest.pipelined.allowlist`（写了才传）和 `NestOptionWithPipelinedAsyncCompletion`。后者总是传，名单为空时只给完成池定规模。不写配置、进程里也没有 pipelined 的 saga 原生步骤时，名单不限制任何 handler，也不点名任何 handler 走异步完成，行为和不加这些选项时一致。
- entitysync 的水位由 `wiring/nest` 自动接线：`ManagerConfig.DurableWatermark` 为空时，接到 committer 的 `DurableLSN`。committer 确定之前水位为 0，带 `CommitLSN` 的内容一律暂缓；committer 不支持 pipelined 时水位取最大值，不影响外发。自己装配时写 `entitysync.ManagerConfig{DurableWatermark: dataEngineMod.DurableLSN}`，或者用 `NestMgr.DurableWatermark()`。

saga 原生步骤是 pipelined 白名单的标准用户。框架只替它们打开 pipelined 和异步完成，其他 handler 照旧，不改 Nest 池的缺省，也不加单独的 saga 池。生成的原生步骤 handler 声明 `durability=pipelined`，经 `saga.MustRegisterNativeStepHandler` 注册。`wiring/dataengine` 的 Init 读 `saga.PipelinedNativeStepHandlers()`：

- 配置写了 `nest.pipelined.allowlist` 时，把这些原生步骤补进名单。没写时不动，空名单表示全部允许，补名字反而会把它收窄。
- 这些原生步骤就是 Nest 异步完成的点名名单，没有开关配置。
- 别的 pipelined handler 和 strict / async / memory handler 不经过完成泵。

原生步骤为什么这样提交，见 [SAGA](SAGA.md) 中“原生步骤的提交方式”一节。

durability 是按 handler 声明的，可以逐个 handler 灰度。优先挑高频写、非跨服、AfterCommit 简单的 handler 试用。生产部署建议始终写死 `nest.pipelined.allowlist`。

指标：

| 指标 | 含义 |
| --- | --- |
| `nest.pipelined.durable_wait` | 按 `handler` 标签的时长分布。没开异步完成时，是派发 worker 因等票据阻塞的时长，可以看它占 worker 忙时的比例。开了异步完成时，是“入队到完成”的提交管道延迟（并发采样），不能按 worker 忙时比例读 |
| `nest.pipelined.async_total{result}` | 异步完成计数。`result` 取 `ok`、`indeterminate`、`completion_failed`、`degraded` |
| `entitysync_durability_gate_deferred_total` | 同步分发被持久水位推迟的 subject 次数 |
| `nestwal.reject.total{reason="queue_full"}` | Enqueue 因写入队列满被同步拒绝的次数 |

## 性能参考

- 锁持有时长：模拟 5ms fsync 时，strict 每次提交锁不可用约 5.0ms，pipelined 约 50ns。端到端回复延迟两者相同。对应基准 `BenchmarkCommitLockHold`。
- 热点单实体：本机微基准里，同一实体 pipelined 约 120 次/秒，声明异步完成后约 2900 次/秒，回复仍在持久之后。
- 登录潮：把 demo 的 World 登录计数改成同步等待（`Sync_RecordEnter`）压测时，strict 下 World 锁持有约 12～13ms，进入路径失败 540～653 人，请求超时 1032～1555 次。改成 pipelined + 异步完成后，锁持有约 0.02～0.03ms，进入路径失败和请求超时都是 0。

Nest 当前调度模型的测量见 [Nest 派发基准](../performance/NEST-DISPATCH-BENCHMARK.md)。实现与测试入口见 [Nest 实现篇](impl/02-nest-entity.md)。

## 测试

| 文件 | 覆盖 |
| --- | --- |
| `framework/nest/pipelined_commit_test.go` | 用可控完成时机的假 committer：Enqueue 拒绝后回滚完好；indeterminate 时 abandon 不回滚；提前放锁（票据未完成时探针能抢到实体锁）；AfterCommit 严格晚于持久；committer 缺能力返回 `ErrPipelinedCommitterRequired`；白名单外返回 `ErrPipelinedNotAllowed`。`TestPipelinedCascadedReadGatesBothRepliesInOrder`：T2 跨实体读到 T1 未落盘的状态并入队，只完成 T1 时只有 T1 回复，全部完成后两者按序回复 |
| `framework/nest/pipelined_bench_test.go` | `BenchmarkCommitLockHold` 锁持有时长 |
| `framework/nest/pipelined_completion_test.go` | 异步完成：`TestAsyncCompletionIsPerHandler`、`TestAsyncCompletionLeavesNonPipelinedHandlersUnchanged`、`TestAsyncAndPhase1CompletionsKeepSameEntityLSNOrder`（两个方向的同实体顺序）、`TestOrdinaryCommitsWaitForEarlierAsyncCompletion`、`TestOrdinaryCommitOnOtherEntityIsNotDelayed`、`TestMultiEntityCommitWaitsForAsyncCompletionOnSecondaryEntity`、`TestTryBatchTargetBehindAsyncCompletionIsConverted`、`TestDeclaredAsyncCompletionLetsTheNextRequestOnTheEntityStart`、`TestAsyncCompletionDeclarationRequiresPipelined` |
| `codegen/internal/nest/handler_contract_test.go` | `TestGenerateAsyncCompletionHandlerMeta`：`completion=async` 生成 `HandlerMeta.AsyncCompletion` |
| `framework/nestwal/crash_test.go` | `TestNestWALCrashKeepsDurablePrefix`：子进程持续 Enqueue 时被 SIGKILL，重放结果必须是连续前缀，并覆盖每个已完成的票据 |
| `framework/nestwal/wal_test.go` | `TestAsyncAppendDoesNotWaitForAnOngoingSegmentSync`；`TestSyncOnlyCoversWritesFinishedBeforeItStarted`（fsync 进行中写入的记录不能被这次 fsync 确认） |
| `framework/nestwal/pipelined_strict_fallback_test.go` | `TestAppendWaitsForFsyncOnStrictPathForStrictAndPipelined`：回退路径上 strict 与 pipelined 记录都等 fsync |
| `framework/nestwal/terminal_test.go` | Enqueue 的票据持久后完成、重开后仍在；队列满时同步拒绝；terminal 之后未决和迟到的票据失败，不再 fsync，不推进 `DurableLSN`，checkpoint 不前进 |
| `framework/dataengine/engine/projector_test.go` | strict 与 pipelined 记录走同一条投影路径，事务放锁之前不投影 |

跑某一组：

```sh
go test -count=1 -run 'Pipelined|Completion|OrdinaryCommit' ./framework/nest/
go test -count=1 ./framework/nestwal/
```

## 限制

- 跨服写事务（`RemoteWriteBatch != nil`）、broadcast 和批量作业不提前放锁，pipelined 在这些路径上锁内等持久，吞吐和 strict 相同。
- 只声明 pipelined 不提高单个热点实体的吞吐，仍是每次 fsync 一条。需要吞吐时加 `completion=async`。
- strict 的热点实体每次 fsync 只能处理一条，这是 strict 契约的代价，不会改。
- 开了异步完成的 AfterCommit 钩子没有请求上下文、不持实体锁、不能同步等同一实体的 Nest 请求。依赖这些的钩子会在运行期偶发出错，编译期查不出来。
- 实体上有在途异步完成时，该实体上的普通请求在解锁后最多多等一次组提交（一个 fsync），期间占着一个 short 池 worker。没有在途异步完成的实体不受影响。
- 异步完成事务只在主实体上排序。只碰它次实体的普通事务，以及 handler 内用 Cast 动态取得的实体，不会排在它后面。
- 没有 Guard 作用域的直调（`RunIsolatedTransaction` / `RunDetachedTransaction`）不认领消息，不带完成路线，不在“普通事务排在异步完成之后”的覆盖范围内。它们在 handler 内的 AfterCommit 排在外层事务的等待之后。
- 带 Remote 批次的消息，`release` 在 Remote 收尾回调之前执行。等待仍在回复和全部回调之前。
- 完成队列满时事务降级为在派发 worker 上等 WAL，延迟变长，worker 被占住。看到 `nest.pipelined.async_total{result="degraded"}` 增长时调大 `nest.pipelined.async_queue_capacity` 或 `async_workers`。
- `nest.pipelined.allowlist` 为空表示全部允许。生产环境请写死名单。
- macOS（APFS）上 `F_FULLFSYNC` 进行时，同一文件的 `write` 在内核里等它。本机实测 fsync 循环期间 200 字节的 write 平均约 190µs，最长约一次 fsync；没有 fsync 时约 7µs。所以在 macOS 上，async 记录仍可能在内核里等一次进行中的 fsync。Linux（ext4 / xfs 的追加写一般不等 fsync）没有在本机测过，需要在目标 Linux 上对照。
