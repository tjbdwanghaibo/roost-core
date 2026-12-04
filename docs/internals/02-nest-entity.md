# 02 Nest 调度与实体

Nest 负责把面向实体的并发请求按目标 ID 保序派发到三池工作线程，在 `EntityGuard` 锁域内执行业务 Handler，并编排本地回滚、WAL 持久提交（`strict`/`async`/`pipelined`/`memory`）、Await 异步续行、伴生域与对等组锁组。接入与使用请先读 [Nest 与实体](../core/nest-entity.md)、[三池与 Await](../core/nest-await.md)、[Pipelined 提交](../core/nest-pipelined-commit.md)、[伴生实体](../core/entity-companions.md) 和 [实体对等组](../core/entity-peer-groups.md)。

## 1. 内部架构与调度链路

短业务池、I/O 池、长业务池共用 [dispatch_queue.go](../../framework/nest/dispatch_queue.go) 内的同一套 `mu`、`tails` 和依赖链，保证同一目标 ID 无论落在哪条通道、还是冷目标转去 I/O 加载，都不会破坏全局执行顺序。

```mermaid
flowchart TB
  Req[Dispatch / Request / Cast / TryBatch] --> Q[dispatch_queue 单一有序队列\n共享 mu / tails / 依赖链]
  Q --> LaneIO[I/O 池：冷加载 / Remote 准入 / Await 外部查询\n禁止取 EntityGuard]
  Q --> LaneShort[短业务池：常规 Handler / TryBatch]
  Q --> LaneLong[长业务池：长计算 Handler]

  LaneIO -. 加载就绪，保持队列位置 .-> Q
  LaneShort --> Check[checkHandlerStart\n查 fenced + ctx 取消]
  LaneLong --> Check
  Check --> Guard[EntityGuard / GuardScope\n按分类与 ID 升序取锁\n锁组/伴生域快照复验]
  Guard --> Tx[RollbackTx 绑定当前 fctx\n执行 Handler + 实体事件]
  Tx --> Commit{提交路径}
  Commit -- memory --> MemDone[拒绝本地持久写 → 释放锁 → 回调]
  Commit -- strict / async --> SyncCommit[durableCommit → WAL 确认 → 解锁 → AfterCommit]
  Commit -- pipelined --> PipeCommit[Enqueue 拿票据 → 可提前解锁\n外发/回包必须等持久确认]
  Commit -- Await --> AwaitStep[预留 IO 名额 → 结束本段并释放 Guard 与 tail\n出队后跑 afterQueue → 重准入恢复段]
```

## 2. 关键设计不变量与并发/锁序约束

### 调度、三池隔离与多形态加锁序

1. **同 ID 全局保序**：三条通道共用 `tails` 与依赖链；冷目标在业务阶段缺席而改道 I/O 准备时，不得丢弃原排队位置。worker 在 `work` 循环顶部持锁，完成一项（`finishJobLocked`）后在同一次持锁里直接 `take` 下一项，仅在无活可干时停放。
2. **三池非阻塞铁律**：短/长业务池严禁阻塞等待池任务或同步 I/O；I/O 池严禁获取 `EntityGuard`。实体锁只能由同一个 `GuardScope` 取得并释放。
3. **固定加锁序与多形态锁规则**：

| 调度形态 | 锁获取入口与规则 | 关键不变量 |
| --- | --- | --- |
| **普通单/多目标** | `lockDispatchEntities` → `Guard.RequireEntity` | 按 `EntityCategory` 与 ID 升序加锁，禁止逆序；拒绝已清理或已摘除实例 |
| **跨分类 Cast** | [cast.go](../../framework/nest/cast.go) + `mayLockEntity` | 只允许向更高分类（如 Player → Alliance → Other）扩展锁；Remote 目标不可在本地锁之后才准备分布式锁 |
| **实体新建** | [manager_factory.go](../../framework/entity/manager_factory.go) `build` | **必须先规范化完整 ID 再向 `LockManager` 取锁**；否则仅给 UniqueID 新建的实体会退化共用 ID 0 的锁 |
| **对等组锁组** | [peer_group_dispatch.go](../../framework/nest/peer_group_dispatch.go) `lockOrdinaryDispatch` | 持锁后用 `validateDispatchGroupSnapshots` 复核成员与 epoch 未变，变化即放锁重试；存在挂起迁移直接拒绝 |
| **伴生域** | [companion.go](../../framework/nest/companion.go) + [companion_domain.go](../../framework/entity/companion_domain.go) | 无锁组且命中伴生目标时切入独立伴生域路径，走代表锁与 `CompanionDomainSnapshot.Valid` 防 ABA；伴生变更要求持原锁内明确本地提交且无 Remote 数据写 |

4. **Goroutine 局部登记表**：`entity.guardScopes` 与 `nest.currentNestDispatchMsgs` 统一使用 64 分片 `goroutine.LocalMap`，**禁止换回 `sync.Map`**（固定 worker 高频 Store/Delete 会在 `sync.Map` 内部节点产生严重争用）。

### 事务绑定、提交策略与回滚边界

- **事务严格绑定请求上下文**：`withRollbackTx` 将事务记在当前 `fctx.Context` 并在 `RollbackTx.boundCtx` 记下绑定上下文。经 `ContextSnapshot` 复制到其他 goroutine（如同步 `Request`、共享加载）时，`CurrentRollbackTx` 一律返回 nil，防止被调方误挂载到调用方事务上引发数据竞争或回调丢失。
- **`AfterCommit` 闭事务语义**：包级 `nest.AfterCommit(fn)` 返回 `true` 仅表示回调已交给尚未结束的事务；无事务或事务已结束时返回 `false`，调用方统一写 `if !nest.AfterCommit(fn) { fn() }`。**禁止在 `AfterAdmission` 回调里登记 `AfterCommit`**（`strict`/`async`/`memory` 此时已置提交完成会忽略，而 `pipelined` 尚有效）。

| 持久策略 | 锁释放与提交时机 | 失败 / 未知结局 | 关键边界 |
| --- | --- | --- | --- |
| **`memory`** | 锁内完成，不进 WAL | 本地持久写直接拒绝回滚 | `refuseMemoryPersistentWrite` 仅放行 Remote 认领项；`rollback=none` 不承诺恢复 |
| **`async`** | WAL 接纳后放锁 | 拒绝回滚；未知立即 fence | 若 Emit `best_effort` effect 自动升级为 `strict` |
| **`strict`** | WAL fsync 确认后放锁 | 拒绝回滚；未知立即 fence | 成功仅保证进 WAL，Mongo 投影异步进行 |
| **`pipelined`** | Enqueue 拿票据后可提前放锁 | 未知必须 fence | 不可回滚边界早于持久确认，**任何外发/同步/回包必须等持久确认** |

- **提交条件先就绪后丢弃**：锁外兴趣队列依赖 `SubjectSyncState.SyncCommitCondition`。因被拒绝的门在 `ready` 中视为放行且拒绝/回滚标志单调由假变真，判定必须**先读 ready、再读 discard**，反序会导致被拒绝的 Remote 移动偶发被误判为就绪并写入 AOI。

### 实体创建、未持久 DAO 写齐与失败撤销

- **聚合写齐唯一入口**：[persist_change.go](../../framework/nest/persist_change.go) 的 `includeUnpersistedDAOs` 在事务首次登记某个 DAO 时，把同实体内版本为 0 的其余 DAO 以整文档掩码（`AllFields`）一并纳入。`CaptureCreatedEntity` 也走同一函数，确保未改任何字段的新建实体写齐全部 DAO；冷加载补空 DAO 同理随下一笔持久提交写出（详见 [03-dataengine](03-dataengine.md)）。
- **新建失败精确撤销**：构建前 `CreateInScope` 调 `BeginCreatedEntityBuild` 记下 `createdBuildMark`（各登记表长度 + 已有 DAO 的持久修改 revision + 回执修改代次 + `bestEffort` 长度）。任一构建/取锁/TryAdd 失败时，`abandonCreatedEntityBuild` 精准摘除新实体自身 DAO 的登记与回调，允许业务吞错继续（如 `GetOrCreate` 撞上已有实例）；**若构建期间还污染了其他已有对象、回执或发出了 effect（含 `best_effort`）**，记录 `ErrFailedCreateLeftEffects` 令整条外层事务回滚。新增可原位修改持久登记的 API 时，必须同步增加代次字段。

### 加载状态码、无权威种类与实体事件

- **稳定错误码包装**：声明目标加载失败统一经 [io_load.go](../../framework/nest/io_load.go) `entityStateError` 转换：权威不存在 → `errcode.ErrEntityNotFound`（`CodeEntityNotFound = 2`），删过档 → `errcode.ErrEntityDeleted`（`CodeEntityDeleted = 3`，不匹配 not found），保留原始错误链且不覆盖已有业务码。
- **无权威种类（`kindHasNoAuthority`）**：`noPersist` 或无 DAO 的 kind 不走持久化加载器，`IsLoaded` 恒为 true，缺席时 `Get` 返回 nil，单/首目标派发直接回 `EntityNotFoundError()`，不触发 `ErrColdLoadInLogic`。
- **实体事件**：`EntityBase.Publish` 只能在当前 Guard 持有该实体时同步派发；监听器注册表在首次 `Publish` 时冻结只读；事件栈存于 `EntityBase` 并在 `defer` 弹栈（不 recover）；监听错误仅包装一次 `*EventError`。

### `TryBatch` 批量作业与 `Await` 异步续行

- **逐目标起点检查**：[nest_dispatch.go](../../framework/nest/nest_dispatch.go) 的 `checkHandlerStart` 无锁无分配读取原子 `fenced` 与 `ctx.Err()`。多目标作业（广播、`TryBatch`）中前一个目标可能触发 fence，因此**每个目标开始前都必须调用**。
- **`TryBatch` 调度约束**（[try_batch.go](../../framework/nest/try_batch.go)）：准入占 1 名额、不写 `tails`，`take` 在普通队列与 `tryBatches` 间交替（`preferOrdinary`）；在 `q.mu` 下每组安排 `tryBatchGroup = 4` 个目标，遇 `tails[id]` 冲突转为普通 `MsgTypeSingle`，否则**先认领 `tails[id]` 再 `TryRequireEntity`**，取锁失败也转单目标（已 fence 则不转，直接交回 `ErrNestFenced`）；每目标独立 `GuardScope` 与 `fctx.Context.Refreeze`，禁止 `Await`；每组后检查时间片 `tryBatchSlice = 100µs`，超片撤认领让出，交回回调在放锁后执行。
- **`Await` 续行**（[await.go](../../framework/nest/await.go)）：在当前 memory 段预留 I/O 名额（计入 `pending` 防止 Shutdown 提前退出）；前段失败归还预留，成功则在 worker 释放 Guard 与 ID tail 后经 `afterQueue`（不持锁）执行查询；恢复段以匿名 `handlerEntry` 重新走完整准入、加载与加锁链路，严禁携带旧实体指针跨 I/O。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **三池队列与派发** | [framework/nest/dispatch_queue.go](../../framework/nest/dispatch_queue.go)、[dispatcher.go](../../framework/nest/dispatcher.go)、[nest_dispatch.go](../../framework/nest/nest_dispatch.go)、[try_batch.go](../../framework/nest/try_batch.go) | 三通道共用队列、worker 持锁交接、广播与 `TryBatch` 分组/时间片、`checkHandlerStart` |
| **事务、回滚与 Pipelined** | [framework/nest/rollback.go](../../framework/nest/rollback.go)、[transaction.go](../../framework/nest/transaction.go)、[persist_change.go](../../framework/nest/persist_change.go)、[execution.go](../../framework/nest/execution.go)、[pipelined_completion.go](../../framework/nest/pipelined_completion.go) | `RollbackTx`、未持久 DAO 写齐、新建失败撤销、memory/strict/pipelined 提交与确认收尾 |
| **Await、加载与 Cast** | [framework/nest/await.go](../../framework/nest/await.go)、[io_load.go](../../framework/nest/io_load.go)、[cast.go](../../framework/nest/cast.go)、[remote_dispatch.go](../../framework/nest/remote_dispatch.go)、[declared_delete.go](../../framework/nest/declared_delete.go) | Await 预留与续行、冷目标错误码映射、跨分类 Cast 加锁、Remote 写批次与声明式删除 |
| **锁组、伴生与对等组** | [framework/nest/group_lock.go](../../framework/nest/group_lock.go)、[group_transition.go](../../framework/nest/group_transition.go)、[companion.go](../../framework/nest/companion.go)、[peer_group_dispatch.go](../../framework/nest/peer_group_dispatch.go)、[peer_group_change.go](../../framework/nest/peer_group_change.go) | 锁组借用视图、组变更协议、声明伴生准备与伴生/对等组派发 |
| **实体管理、锁域与同步态** | [framework/entity/entity_guard.go](../../framework/entity/entity_guard.go)、[entity_manager.go](../../framework/entity/entity_manager.go)、[manager_factory.go](../../framework/entity/manager_factory.go)、[manager_access.go](../../framework/entity/manager_access.go)、[companion_domain.go](../../framework/entity/companion_domain.go)、[entity_event.go](../../framework/entity/entity_event.go)、[subject_sync.go](../../framework/entity/subject_sync.go) | `EntityGuard` 锁序、`CreateInScope`、无权威判断、伴生域快照、实体事件、同步条件与卸载重载 |
| **底层并发与动作流** | [infra/base/fctx/context.go](../../infra/base/fctx/context.go)、[infra/base/lock/reentrant_mutex.go](../../infra/base/lock/reentrant_mutex.go)、[infra/base/goroutine/local_map.go](../../infra/base/goroutine/local_map.go)、[infra/base/worker/keyed.go](../../infra/base/worker/keyed.go)、[gameplay/actionflow/action_runner.go](../../gameplay/actionflow/action_runner.go) | 请求上下文快照、可重入锁、分片 goroutine 表、按键保序派发器、动作/任务状态机 |

## 4. 验证与回归测试入口

```bash
# 核心包全量回归（含竞态检测）
GOWORK=off go test -race -count=1 ./framework/nest/... ./framework/entity/... ./gameplay/actionflow/...

# 底层并发原语与锁契约
GOWORK=off go test -race -count=1 ./infra/base/fctx/... ./infra/base/lock/... ./infra/base/worker/... ./infra/base/goroutine/... ./internal/nativelockcontract/...

# 高风险专题定向复测（Pipelined、失败创建、锁组/伴生、Await、TryBatch）
GOWORK=off go test -race -count=1 -run 'Test.*Pipelined|Test.*FailedCreate|Test.*TryBatch|Test.*Await|Test.*Guard|Test.*Companion|Test.*PeerGroup' ./framework/nest/ ./framework/entity/
```
