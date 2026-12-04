# Nest Pipelined 提交（DurabilityPipelined）

`DurabilityPipelined` 是面向高并发写场景的持久级别。相比 `DurabilityStrict` 在持有实体锁期间同步等待毫秒级 WAL `fsync`，`pipelined` 在锁内仅完成 WAL 入队与 LSN 分配就立即释放实体锁，将 `fsync` 移至锁外由组提交完成；而一切会离开进程边界的结果（客户端回复、`AfterCommit` 钩子、Sync 增量外发与数据库投影）依然严格等待该 LSN 持久化确认后才放行。

为高频写 handler 选型持久策略、为热点单实体启用异步完成、编写 `AfterCommit` 钩子，或排查提交延迟时，参考本文。

## 1. 业务 handler 用法与配置

对于常规高频写 handler，声明 `durability=pipelined` 即可把 `fsync` 耗时移出实体锁。若大量并发请求会同时涌向**同一个热点实体**（例如全服唯一的 World、大型热点联盟），需进一步加上 `completion=async`：

```go
//roost:nest rollback=undo durability=pipelined completion=async
func handlerRecordEnter(target view.IStatsEntity) error {
	target.Stats().RecordEnter()
	return nil
}
```

声明约束：
- `durability=pipelined` 必须搭配可回滚策略（`rollback=undo` 或 `rollback=state`），与 `rollback=none` 组合会在注册期报 `ErrRollbackUnsupported`。
- `completion=async`（对应 `HandlerMeta.AsyncCompletion = true`）只能与 `durability=pipelined` 一起使用，搭配其他持久级别会在生成期与注册期均报错（`ErrAsyncCompletionRequiresPipelined`）。

使用 `wiring/dataengine` 装配时无需额外手写接线代码，只需按需配置以下三个参数：

| 配置键 | 缺省值 | 说明 |
| --- | --- | --- |
| `nest.pipelined.allowlist` | 空 | 允许使用 `durability=pipelined` 的 handler 白名单；为空表示全部放行（生产环境建议显式固定名单）。声明了 pipelined 的 Saga 原生步骤由框架自动纳入，无需手写 |
| `nest.pipelined.async_workers` | `4` | 异步完成池 worker 数量（`0` 取缺省）。若进程内无任何启用异步完成的 handler，则不创建完成池，此项不生效 |
| `nest.pipelined.async_queue_capacity` | `8192` | 异步完成泵队列容量（`0` 取缺省）。队列满时当前事务同步降级为在派发 worker 上原地等 WAL，并计入 `nest.pipelined.async_total{result="degraded"}` |

## 2. 持久级别对比与选型

| 策略组合 | 持实体锁期间的工作 | 回复时机 | 同一实体的下一条请求何时启动 |
| --- | --- | --- | --- |
| `strict` | WAL 写入 + 等待 `fsync` | 持久确认后 | 等待本条回复后，约每次 fsync 推进 1 条 |
| `pipelined` | 仅 WAL 入队（内存拷贝 + 分配 LSN） | 持久确认后（派发 worker 锁外等待） | 等待本条作业回复后，约每次 fsync 推进 1 条 |
| `pipelined` + `completion=async` | 仅 WAL 入队（内存拷贝 + 分配 LSN） | 持久确认后（由完成池按 LSN 序发出） | 本条入队后立即启动，单次 fsync 批量覆盖多条 |

**为什么仅声明 `pipelined` 无法提升单个热点实体的吞吐？**  
因为 Nest 派发器按实体 ID 维护顺序准入链，同一实体的下一条消息必须等到当前作业完全结束（含回复）才会释放准入尾。仅用 `pipelined` 时，虽然实体锁已提前释放，但派发 worker 仍在锁外阻塞等待票据直至 `fsync` 完成，因此单实体经 Sender / Dispatch 的同步请求仍受限于每次 `fsync` 一条。加上 `completion=async` 后，派发 worker 在 `Enqueue` 成功后就把收尾工作移交完成泵并立即释放准入链，后续请求随即进入，一次组提交即可批量确认多条热点写入。

> 如果某个热点写只需要异步计数、不关心结果（如非关键统计），更简单的方案是直接异步投递 `Send_`，避免在请求关键路径上同步等待。

### 与 `strict` 的语义差异

| 维度 | `strict` | `pipelined` |
| --- | --- | --- |
| 拒绝点 | `Commit` 阶段可拒绝，拒绝后回滚内存 | `Enqueue` 是**唯一**拒绝点，在持锁期同步完成校验、大小检查与队列背压检查；拒绝后回滚内存。`Enqueue` 成功后绝不再出现 `ErrCommitRejected` |
| `fsync` 失败 | 返回 `ErrCommitIndeterminate`，事务 abandon，引擎触发安全熔断（fence，禁止新写入以防脑裂） | 一致：票据以 `ErrCommitIndeterminate` 结束，事务 abandon、不回滚内存（避免污染已基于该状态入队的后续事务），引擎安全熔断 |
| `AfterCommit` | 持久后在 Guard 放锁之后执行 | 放锁且持久后执行（开了 `completion=async` 时运行在完成池 goroutine） |

## 3. 提前放锁的正确性与外化闸门

提前放锁之所以不会破坏一致性，建立在四条严密前提之上：

1. **锁内定序**：`Enqueue` 在实体锁内执行，同一实体上的 LSN 严格反映变更顺序。
2. **单日志前缀持久性**：WAL 只有一条全局日志并按 LSN 顺序刷盘，任意记录一旦落盘，所有 LSN 更小的记录必定均已落盘。
3. **进程内级联读天然安全**：若事务 T2 读到了 T1 尚未落盘的内存状态，T2 必定在 T1 完成 `Enqueue` 放锁后才拿到锁，因此必然满足 $\text{LSN}(T2) > \text{LSN}(T1)$。进程崩溃只会截掉未落盘的 LSN 后缀，重放历史绝不可能出现“有 T2 无 T1”；跨实体读写亦然。
4. **外化闸门（Externalization Gate）**：唯一需要拦住的是未落盘状态泄漏到进程之外。因此客户端回复、`AfterCommit`、Transactional Outbox（内嵌在 `CommitRecord` 中随 fsync 后投递）、MongoDB 投影以及客户端 Sync 增量，全部受控于 `DurableLSN >= tx.LSN`。

具体到客户端同步：`EntityBase.lastCommitLSN`（原子字段，启用 subject sync 时在 `SubjectSyncState` 保留一份副本）在 `Enqueue` 成功后、放锁前更新。`entitysync` 通过 `ManagerConfig.DurableWatermark` 读取当前持久水位，`Manager.Flush` 捕获每个 subject 的增量或快照时都会校验 `CommitLSN <= watermark()`；未达水位则跳过本 tick、保留脏标记待下次重试，并记录 `entitysync_durability_gate_deferred_total`。MongoDB 投影同样只消费统一 WAL，不存在绕过 WAL 抢先落库的旁路。

## 4. 核心接口、错误码与提交路径

核心类型定义在 `framework/nest`：

```go
const (
	durabilityUnset DurabilityPolicy = iota
	DurabilityMemory
	DurabilityAsync
	DurabilityStrict
	DurabilityPipelined // 注解与配置写 "pipelined"
)

type CommitTicket interface {
	LSN() uint64
	Done() <-chan struct{}
	Err() error // 仅返回 nil 或 ErrCommitIndeterminate
}

type PipelinedTransactionCommitter interface {
	TransactionCommitter
	Enqueue(ctx context.Context, record CommitRecord) (CommitTicket, error)
	DurableLSN() uint64
}
```

`Enqueue` 在持锁期遇到背压必须立刻同步拒绝而不能排队等待（否则会把存储背压转化为长时间持锁）；若装配的 committer 未实现 `PipelinedTransactionCommitter`，框架直接报错而不静默降级为 `strict`。

| 错误哨兵 | 出现时机 |
| --- | --- |
| `ErrPipelinedCommitterRequired` | handler 声明了 `pipelined`，但装配的 committer 未实现 `PipelinedTransactionCommitter` |
| `ErrPipelinedNotAllowed` | handler 不在 `nest.pipelined.allowlist` 白名单中 |
| `ErrAsyncCompletionRequiresPipelined` | 注册期/生成期：`AsyncCompletion` 与非 `pipelined` 持久级别混用 |
| `ErrRollbackUnsupported` | 注册期：持久 handler 声明了 `RollbackNone` |
| `ErrCommitIndeterminate` | `Enqueue` 成功后 `fsync` 结果未知：事务 abandon 不回滚，引擎安全熔断 |

### 标准提交步骤与回退路径

常规未开异步完成的 `pipelined` 提交顺序：

```text
1. handler 成功 -> prepareCommitRecord()          # 锁内物化 after-image
2. ticket, err := committer.Enqueue(ctx, record)  # 锁内唯一拒绝点；失败则 tx.Rollback()
3. 记录所有捕获实体的 lastCommitLSN = ticket.LSN() # 锁内更新原子水位
4. releaseLocks()                                 # 提前释放实体锁
5. <-ticket.Done()                                # 锁外等待 fsync；失败则 abandon + fence
6. tx.Commit()（执行 AfterCommit）-> 回复调用方
```

以下两类特殊路径不提前放锁，而是经由 `committer.Commit` → `WAL.Append` 回退到锁内等 `fsync` 的路径（语义完全正确，吞吐等同 `strict`）：
- 带 `RemoteWriteBatch != nil` 的跨服写事务（保留跨服两阶段协议与熔断逻辑）；
- `broadcastDispatch` 的单实体广播与 `try-batch` 批量作业（放锁与 Guard 清理强绑定）。

### `nestwal` 侧实现要点

`framework/nestwal` 实现了 `PipelinedTransactionCommitter`：
- **`Enqueue`**：同步编码记录、校验单条大小（超限返 `ErrRecordTooLarge`）并按 `MaxDiskBytes` 预留磁盘空间（不足返 `ErrCapacity`）；在 `enqueueMu` 下分配单调 LSN、非阻塞投递写入队列并登记票据（队满返 `ErrCapacity`，记 `nestwal.reject.total{reason="queue_full"}`）。
- **读写分离的刷盘协程**：唯一 writer goroutine 只负责批量写文件并唤醒 `syncerLoop`；`syncerLoop` 持有 `syncMu`，在 `stateMu` 下拍下写入序号与段文件快照后即放开 `stateMu` 执行 `fsync`，从而允许 writer 在 `fsync` 期间持续写入下一批。刷盘成功后按序推进 `DurableLSN` 并关闭对应票据与等待者。
- **故障粘滞与关闭**：`fsync` 或并发写一旦报错，WAL 立即进入 terminal 状态，所有在途票据均以 `ErrCommitIndeterminate` 结束并通过 `OnFatal` 熔断进程，后续不再刷盘或推进 checkpoint。关闭时 writer 先停止 `syncerLoop`，再亲自完成最后一次排空刷盘。

## 5. 异步完成（`completion=async`）机制与顺序保障

### 开启条件与作用范围

满足以下任一条件的 `pipelined` handler 会启用异步完成：
1. 在 handler 上显式声明 `//roost:nest ... durability=pipelined completion=async`（即 `HandlerMeta.AsyncCompletion = true`）；
2. 被引擎选项 `NestOptionWithPipelinedAsyncCompletion(workers, queueCap, handlers...)` 点名（无通配符，多次调用名单累加，池参数取最后一次）。生产装配中 `wiring/dataengine` 会自动把 `saga.PipelinedNativeStepHandlers()` 列入点名名单（若用户配置了 `allowlist` 则追加合并，若 `allowlist` 为空则保持为空不收窄）。

异步完成仅作用于经派发器的 `single` / `multi` / `multi-group` 路径；直调、broadcast、`try-batch` 和 Remote 批次仍保持原路径。

### 执行模型与 `AfterCommit` 约束

启用异步完成后，派发 worker 在锁内将完成体（仅捕获容量为 1 的 `RetChan`、返回值及 `AfterCommit` 钩子，不持有池化 `Msg`）交予引擎级完成泵后立即返回处理下一条消息。完成泵按 FIFO 等待票据，再按实体哈希分发到完成池 worker 执行钩子与回复，避免不同实体的慢钩子造成队头阻塞。引擎 `Shutdown` 会等待所有未决完成体排空后才退出。

**开启前务必审计 `AfterCommit` 钩子**——在完成池 goroutine 上运行时：
- 没有原请求的 `fctx`、Guard 或 `CurrentRollbackTx` 上下文；
- 不持有任何实体锁；
- **严禁在钩子内同步等待同一实体的 Nest 请求**（会与排在准入链尾的后续普通请求形成死锁）。

这也是框架不默认对所有 `pipelined` handler 打开异步完成的原因：一方面钩子环境变化无法在编译期检测，必须由开发者显式确认；另一方面非热点实体的吞吐不受单实体 fsync 限制，默认开启反而徒增一次队列转手与背压开销。

### 同实体无条件按 LSN 顺序完成

在建有完成泵的引擎上，框架通过 `framework/nest/pipelined_completion.go` 的完成链（`commitOrdering`）保证同一实体上的所有完成与回复严格遵循提交序（LSN 序）：

1. **所有 `pipelined` 事务（无论是否开异步完成）** 都会在持锁期间向该实体的完成链追加一个节点，执行收尾前必须等待链上前驱节点完成——无论是泵交池执行、池饱和时泵内就地执行、队列满时在派发 worker 上降级执行，还是普通 `pipelined` handler，均遵循同一链序。
2. **后续普通事务（`strict`、`async`、`memory` 及回退到 `strict` 的 `pipelined`）排在在途异步完成之后**：完成泵维护一张 256 分片的按 ID 原子计数表 `asyncPending`（仅记录在途异步完成节点，随实体 ID 绑定，不受实例重载影响）。普通事务在持锁进入 handler 前对所有声明实体各做一次原子读：
   - **快路径**：计数全为 0 时零开销跳过（无锁、无分配）；
   - **慢路径**：若存在在途异步完成，则在锁内于完成链占位，待 Guard **放掉全部实体锁之后**、执行自身 `AfterCommit` 与回复之前，锁外等待前驱节点完成，最后通过 `defer` 释放占位。
3. **批量作业处理**：`try-batch` 心跳在拿到实体锁后若发现存在在途异步完成，立刻放锁并退化为普通单目标消息排队，绝不在批量 worker 上阻塞等待。

需要注意的是，异步完成事务仅在其**主实体**（第一个非 nil 实体）上占位计数；因此仅触及其次实体的普通事务，以及 handler 内通过 `Cast` 动态取得的实体，或绕过 Guard 作用域的直调（`RunIsolatedTransaction` / `RunDetachedTransaction`），不在上述排序覆盖范围内。

## 6. 装配接线、监控指标与性能参考

### 装配接线

`wiring/dataengine` 通过 `dataEngineMod.NestOptions()` 自动装配 committer、白名单及完成池配置；`wiring/nest` 在 `ManagerConfig.DurableWatermark` 为空时自动绑定 committer 的 `DurableLSN`（committer 就绪前水位为 0，暂缓带 `CommitLSN` 的同步外发；若 committer 不支持 pipelined，水位取最大值不阻断外发）。手动装配时传入 `entitysync.ManagerConfig{DurableWatermark: dataEngineMod.DurableLSN}` 或 `NestMgr.DurableWatermark()` 即可。

### 关键指标

| 指标 | 说明 |
| --- | --- |
| `nest.pipelined.durable_wait` | 按 `handler` 分组的等待耗时分布。未开异步完成时反映派发 worker 阻塞等待票据的时间；开启异步完成后反映“入队到完成”的并发管道总延迟，不应按 worker 占用率解读 |
| `nest.pipelined.async_total{result}` | 异步完成计数，`result` 取 `ok`、`indeterminate`、`completion_failed`、`degraded` |
| `entitysync_durability_gate_deferred_total` | 因持久水位尚未追上而被推迟到下个 tick 的 Sync subject 次数 |
| `nestwal.reject.total{reason="queue_full"}` | `Enqueue` 因 WAL 写入队列满同步拒绝的次数 |

### 实测参考与核心测试

- **锁持有时长（`BenchmarkCommitLockHold`，模拟 5ms fsync）**：`strict` 约 `5.0ms`，`pipelined` 约 `50ns`，端到端单次延迟相同。
- **热点单实体微基准**：仅 `pipelined` 约 `120 ops/s`，叠加 `completion=async` 后约 `2900 ops/s`（回复仍严格在持久确认之后）。
- **登录潮压测（demo World 同步计数 `Sync_RecordEnter`）**：`strict` 下 World 锁持有 12～13ms、超时超千次；改为 `pipelined + completion=async` 后，锁持有降至 0.02～0.03ms，超时与失败均归零。

可通过以下命令复跑核心回归与崩溃前缀测试（涵盖可控完成时机的测试提交器、跨实体级联读、异步完成保序、SIGKILL 崩溃前缀恢复及 terminal 粘滞行为）：

```sh
go test -count=1 -run 'Pipelined|Completion|OrdinaryCommit' ./framework/nest/
go test -count=1 ./framework/nestwal/
```

更详尽的调度基准与实现细节见[Nest 派发基准](../performance/nest-dispatch.md)与[Nest 实现篇](../internals/02-nest-entity.md)。

## 上线注意事项与已知边界

- **按 handler 渐进灰度**：生产部署应始终显式配置 `nest.pipelined.allowlist`，优先从高频写、非跨服、`AfterCommit` 逻辑简单的 handler 开始启用；若观测到 `nest.pipelined.async_total{result="degraded"}` 持续上升，需适当调大 `async_queue_capacity` 或 `async_workers`。
- **与普通请求共存时的延迟权衡**：当热点实体上存在在途异步完成时，打到同一实体的普通请求在解锁后最多会额外等待一次组提交 `fsync`（等待期间占用一个业务 worker，但不持实体锁）；无在途异步完成的实体走快路径无任何影响。
- **平台文件系统差异（macOS vs Linux）**：在 macOS（APFS）上执行 `F_FULLFSYNC` 期间，内核会阻塞对同一文件的 `write` 系统调用（实测并发 fsync 时 200B write 均耗约 190µs，无 fsync 时约 7µs），因此 macOS 下 `async` 写入仍可能受进行中的 fsync 拖慢；生产目标 Linux（ext4/xfs 追加写通常不受 fsync 阻塞）的表现需在目标机器上实测确认。
