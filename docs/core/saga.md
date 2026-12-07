# Saga 长事务：快速上手与选型指南

跨多个独立事务域的业务流程（例如先在玩家所在服扣道具，再到目标服务发奖或记录跨服活动）无法用单个 Nest 事务或单次 MongoDB 事务保证原子性。**Saga** 将这类流程持久化为一份分步状态机：每一步各自在本地事务提交，某一步失败时按已生效步骤的倒序执行业务补偿。

> **选型底线**：如果一次 Nest handler、同一个 MongoDB 事务或单次 `RemoteWriteBatch` 就能完成，**不要用 Saga**。补偿是业务动作，无法像数据库回滚那样把整个世界倒回过去；每一步都必须考虑重复投递与失败处置。

完整协议契约、分区事件日志细则、失败恢复与跨服交易设计见 [Saga 契约参考](saga-reference.md)；内部实现见[实现篇](../internals/06-saga.md)。

## 1. JetStream Saga 状态流转与执行模型

Roost Saga 协调器以 **NATS JetStream 分区事件日志**（要求 NATS ≥ 2.12.1，生产 R3 文件存储）为权威存储，按 `IDOf(Type, BusinessKey)` 将每笔 Saga 哈希到固定分区。每个分区由 `saga.coordinators` 静态分配给单一 `sid`（配合 App 单实例锁实现单写者）：每轮批处理读取输入（启动/步骤结果/运维指令/到期定时器）→ 纯函数状态机判定 → 将“新状态 + 待派发命令”原子发布到分区 subject，**收到 PubAck 后才更新内存并回复调用方**。

```mermaid
stateDiagram-v2
    [*] --> Running: StartSaga / EmitStart 准入通过
    Running --> Running: 正向步骤成功，进入下一步
    Running --> Completed: 全部正向步骤完成
    Running --> Compensating: 不可重试拒绝 / 重试耗尽 / 超时 / 人工 Compensate
    Running --> ManualRequired: 回执保护期无法证实 (停派对账)
    Compensating --> Compensating: 倒序补偿上一步
    Compensating --> Compensated: 已生效步骤全部补偿完成
    Compensating --> Failed: 尚无已生效步骤即失败结束
    Compensating --> ManualRequired: 补偿被拒绝或重试耗尽
    ManualRequired --> Running: 运维修复后 Resume (新 Incarnation)
    ManualRequired --> Compensating: 运维 Resume 补偿流程
    Failed --> Compensating: 放弃后收到迟到正向成功 (自动重开补偿)
    Compensated --> Compensating: 放弃后收到迟到正向成功 (自动重开补偿)
    Completed --> [*]
    Compensated --> [*]
    Failed --> [*]
```

**部署前提**：

- 协调器不依赖 Redis 或 Store Service，MongoDB 也不在协调器关键路径上（仅 Mongo 步骤回执、DataEngine 投影与可选冷副本需要 MongoDB 副本集）。
- **一条关键部署约定**：**同一个 `sid` 只能在一种服务类型里装配 `saga` Mod**（App 单实例锁按“服务类型 + `sid`”生效，两种不同服务类型使用相同 `sid` 且都装了 `saga` Mod 会争抢同一组分区并互相 fenced fail-stop；只作发起方、不在 `saga.coordinators` 里的服务不受此限）。

## 2. 最短上手：用生成器建骨架

使用 CLI 为服务生成 Saga 定义、步骤模板、原生 Nest handler 与回执字段：

```bash
roost add saga gift -service game \
  -steps debit,credit,audit \
  -native debit,credit \
  -routed debit \
  -entity Player -component Wallet

roost add effect player.level_up -consumer game
```

生成器产出的都是业务文件（只创建一次，默认骨架返回拒绝以免未实现就误报成功），服务的 `Init`/`Shutdown` 由业务挂载：

| 生成文件 | 用途 |
| --- | --- |
| `saga/<name>/definition.go` | Saga 定义、步骤主题常量、`EmitStart` / `Start` 与按业务键查结果的 `Lookup` |
| `saga/<name>/steps.go` | 流程 `State` 编解码、每步正向/补偿函数与 `RegisterSteps` / `StartSteps` |
| `game/handler/<name>_<step>.go`（及 `_compensation.go`） | 每个原生步骤对应的两个 Nest handler，默认带 `//roost:nest rollback=undo durability=pipelined` |
| 实体 DAO 与 `game/entities/<x>/saga_receipts.go` | 在目标实体上新增持久回执表 `SagaReceipts`（同一实体加第二个 Saga 不重复改写） |

### 在服务生命周期中登记并启动步骤

业务通过 `wiring/saga` 的 `Steps` 按名称登记步骤体，命令消费、结果发布、durable 名、回执与背压准入信号均由框架自动装配（完整范例见 [gift 模块](../../modules/gift/README.md) 与 [alliance 模块](../../modules/alliance/README.md)）：

```go
steps, err := kitsaga.NewSteps(registry, "game-gift")
// 路由步骤仅投给属主 sid（durable = game-gift-debit-<sid>），admitBound 做最终属主核对
steps.Native("debit", giftitem.TopicDebit, s.debit, kitsaga.WithSidRoute(), kitsaga.WithAdmit(s.admitBound))
steps.Native("debit-undo", giftitem.TopicDebitCompensation, s.refund, kitsaga.WithSidRoute(), kitsaga.WithAdmit(s.admitBound))
steps.Mongo("deliver", giftitem.TopicDeliver, s.deliver)

if err := steps.Start(ctx); err != nil {
    return err
}
// 停机时：先 steps.Drain(ctx)，超时再 steps.Stop()
```

### 从 Nest 事务发起 Saga

需要让“本地实体修改”与“发起 Saga”原子绑定时，在 Nest handler 内调用 `saga.EmitStart`：启动意图与实体修改写进同一条 WAL 记录，由 DataEngine 投到效果流，再由进程内的启动中继转发给协调器分区（准入关闭或暂不可达时自动退避重投，不丢意图）。同一进程同时装了 DataEngine 与 Saga 且开启准入时，须确保 `dataengine.projection.max_unacked_records ≥ 4 × saga.admission.high_records`（`--check-config` 会强制检查）。

## 3. 步骤选型：原生步骤 vs Mongo 步骤

| 对比维度 | 原生步骤（`Steps.Native`） | Mongo 步骤（`Steps.Mongo`） |
| --- | --- | --- |
| 适用场景 | 修改本服 Nest 托管的本地实体（如玩家背包、货币） | 操作独立 Mongo 事务域或调用外部服务 |
| 生效与回执位置 | Nest 事务内业务修改与 `SagaReceipts` 同进一条 WAL 记录，落盘后回发结果 | 单个 Mongo 事务内原子读回执、执行业务写与写回执（位于 `saga.database`） |
| 幂等保障 | 生成包装自动在实体锁内调 `step.Begin(target)` 去重，业务只需调 `step.Complete(success, reason)` | 事务内通过传入 `ctx` 做的 Mongo 写自动幂等；事务外调用（如发邮件）须拿 `IdempotencyKey` 自做幂等 |
| 并发度 | 每订阅至多 `min(32, MaxAckPending)` 条在途 | 默认 `1`（串行），可通过 `MongoWorkers` 调大 |
| 限制 | 不能修改 Remote 托管实体（`Complete` 返回 `ErrNativeStepRemoteWrite`） | 不可直接操作已加载到内存的本地 Nest 实体 |

- **业务拒绝**：在原生步骤中明确拒绝某笔操作同样调用 `step.Complete(false, reason)`（提交拒绝回执，协调器随即启动补偿）；只有返回 Go `error` 时代表结果未知，消费者会 nak 重投并由回执去重。
- **按 `sid` 路由（`Routed: true`）**：如果步骤只能修改绑定在特定 `sid` 上的实体，将其声明为路由步骤（启动时传 `saga.SidRoute(ownerSID)` 与必填截止时间，消费端加 `kitsaga.WithSidRoute()`）。属主核对回调 `WithAdmit` 可返回三类结果：`saga.BounceStep(newRoute, reason)`（实体不在本服或换服中，零写入退回且不消耗重试次数）、`saga.RejectStep(reason)`（永久拒绝并触发补偿）或普通错误（nak 留在当前 `sid` 重试）。

## 4. 原生步骤提交方式与共享异步完成池

原生步骤的 Nest handler 要求 `durability` 为 `pipelined` 或 `strict`（不能用 `async`），**推荐默认使用 `durability=pipelined`**：

- `strict` 会在实体锁内同步等待组提交 `fsync`，容易占满生产默认的 `short` 池，拖慢同进程其他实体的请求。
- `pipelined` 在 WAL 记录入队后即释放实体锁，并通过 **Nest 异步完成池**在锁外等待 WAL 票据落盘后再执行 `AfterCommit` 与回复，结论依然严格在 WAL 落盘之后才发出。

### 异步完成池的适用范围（Saga 原生步骤与业务 Handler 共用）

Nest 的异步完成池（由 `nest.pipelined.async_workers` 与 `nest.pipelined.async_queue_capacity` 配置规模）**同时服务两类 handler**：

1. **声明 `durability=pipelined` 的 Saga 原生步骤**：生成代码通过 `saga.MustRegisterNativeStepHandler` 自动登记，`wiring/dataengine` 启动时会自动把它们加入异步完成名单；若项目显式配置了 `nest.pipelined.allowlist`，框架也会自动将它们补进白名单，无需手写。
2. **显式声明 `durability=pipelined completion=async` 的业务 handler**：业务 handler 同样支持异步完成（例如 `demo/game/handler/record_enter.go.tmpl` 中的 `handlerRecordEnter`：`//roost:nest rollback=undo durability=pipelined completion=async`），在 `HandlerMeta` 中启用 `AsyncCompletion`，与 Saga 原生步骤共享同一个异步完成池。

需要注意两个细节：

- 业务若只声明了 `durability=pipelined` 而**未写 `completion=async`**（例如 alliance 模块里部分供 Saga RPC 调用的写），该 handler 仍在派发 worker 上同步等待票据；如果配置了非空的 `nest.pipelined.allowlist`，除 Saga 原生步骤外，其他业务 `pipelined` handler 需手工列入白名单。心跳（heartbeat）不支持 `pipelined`。
- 同一实体上紧跟在异步完成事务之后的普通请求，回复与 `AfterCommit` 会按提交顺序排队，最多多等一次 WAL 组提交。

## 5. 幂等键、保留期与冷副本

每一步的每个方向对应唯一的操作实例键 **`Command.IdempotencyKey`**（`<saga>:<lifecycle>:<phase>:<step>`）：同一笔 Saga 内的全部重试、重启恢复与人工 `Resume` 共享该键，保证至多生效一次；终态超过保留期被清理后，同一业务键可以重新发起新的一笔（带新 `Lifecycle` 标识，不被旧回执误拦）。

| 核心配置 | 默认值 | 说明 |
| --- | --- | --- |
| `saga.terminal_retention` | `1h` | 终态（`Completed`/`Compensated`/`Failed`）在协调器内存中的保留时长（期间去重并支持迟到成功自动补偿；`ManualRequired` 常驻不清理；不得超过 `receipt_retention`） |
| `saga.receipt_retention` | `168h` | 参与方回执保留期，必须 ≥ `2 × 单步重试窗口`（配置检查强制校验） |
| `saga.cold_copy.enabled` | `false` | 开启后由协调器将终态批量投影到 `<saga.database>.sagas`，供 `Get`/`GetByBusinessKey`/`List` 在保留期外回落查询 |

使用冷副本需注意：**冷副本只读且不参与业务键唯一性**（保留期后再开同业务键的新 Saga 会覆盖冷副本里的旧记录），且其 `-cold-copy` durable 会作为分区日志清理守卫——开启期间必须保证 MongoDB 可写，关闭后需手动删除各流上的 `-cold-copy` durable。`List` 合并内存与冷副本时，各页并非同一时刻的跨页快照（并发更新下按偏移翻页可能漏项），且按 ID 只选一次（第 1 页选入的内存记录即使后续被剪除也按 ID 排除冷副本，重复读到已选 ID 时保留首次记录）；详见 [Saga 契约参考](saga-reference.md#3-api-契约)与[冷副本](saga-reference.md#冷副本)。

**回执保护期与停派对账**：若某一步可能已生效、但协调器无法证实重派仍落在该操作的回执保护期内，协调器会停派并置为 `ManualRequired`（既不重签同一步，也不自动冲正，保留步骤、方向、尝试次数与原因供人工核对）；人工调用 `Resume` / `Compensate` 遇到未结的过窗回执保护时会返回 `ErrReceiptsExpired` 拒绝绕开（详见 [Saga 契约参考](saga-reference.md#失败人工处理重开与强杀恢复)）。

| 常见启动返回错误 | 含义与处理方式 |
| --- | --- |
| `ErrIdentityConflict` | 同一业务键在保留期内携带了不同启动意图，不可盲目重试 |
| `ErrStartUnconfirmed` | 启动意图已持久但未及时收到判定，**用同一请求重试是安全的** |
| `ErrBackpressure` | 参与方投影积压过高触发准入限流，用同一请求重试（`EmitStart` 会自动重试） |

## 6. 运维与压测入口

上线后重点观测准入状态、分区 fail-stop、日志清理阻塞、步骤时延、`ManualRequired` 数量与补偿积压（完整指标见[可观测性](../operations/observability.md)）。容量评估必须走全链路压测入口 `scripts/perf/saga-js-scan.sh`（默认开启准入，勿用单个 handler 微基准替代）。
