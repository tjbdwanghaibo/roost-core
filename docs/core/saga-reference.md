# Roost Saga 契约参考

本文是 Roost Saga 的完整生产契约参考，涵盖一致性模型、JetStream 分区事件日志、快照与清理、冷副本、API、步骤预算、原生步骤与 Mongo 步骤执行细则、按 `sid` 路由、准入背压、失败恢复、跨服交易约束及部署升级。

快速上手、生成器用法与步骤选型见 [Saga 快速上手与选型指南](saga.md)；内部实现见[实现篇](../internals/06-saga.md)。

## 1. 一致性模型与消息版本

每个步骤在本地事务域提交，跨步骤遵循最终一致；失败时按已生效步骤的倒序执行业务补偿（推荐使用 `available → reserved → consumed / released` 资源状态机，并以 `Command.IdempotencyKey` 作为业务唯一键）。

协调器核心保证：

- **单写者与先持久后生效**：每个分区仅有一个所有者循环。每次状态推进将“新状态 + 待派发命令”原子追加到分区事件 subject（无独立 outbox），**收到 JetStream PubAck 后才修改内存并回复**。
- **操作实例与尝试身份分离**：同一尝试的重投共享 `CommandID`；同一步骤同一方向的所有尝试共享稳定的 `IdempotencyKey`（`<saga>:<lifecycle>:<phase>:<step>`）。同一 `CommandID` 出现不同结论按身份冲突处理。
- **期望序号防脑裂**：每次发布首条消息携带分区事件过滤的期望序号（内存记录的最后事件序号）；若被其他写者抢先推进，服务端拒绝发布，本进程通过 `RuntimeFailure` 整体 fail-stop。
- **操作关闭 Tombstone**：操作结束时在状态内记 tombstone（区分“带结果关闭”与“放弃关闭”），随 Saga 终态保留期一起清理。
- **放弃后迟到的成功**：正向步骤在放弃后送达成功时，协调器自动补做该步补偿（终态 `Failed`/`Compensated` 会被重开回 `Compensating`）；补偿步骤在放弃后送达成功则记 ERROR 并计 `saga.completion.late_after_abandon_total{phase="compensate"}`，交运维核对后 `Resume`。

### 线上消息版本与坏输入处理

全部线上消息（分区事件、输入、快照清单、准入信号、Nest 启动 effect）严格使用 **`WireVersion = 4`**，按版本精确匹配解码，不兼容旧版本（1/2/3）。

| 坏输入位置 | 处理行为 | 指标与日志 |
| --- | --- | --- |
| 分区输入（`in.*`） | 跳过，不 Term，输入水位照常推进 | `saga.partition.rejected_input_total{kind,reason}` |
| 步骤消费者、启动中继坏信封 | 立即 Term | `saga.consumer.rejected_total{consumer}`，ERROR |
| 启动中继确定性拒绝（`ErrInvalidRecord`、`ErrIdentityConflict`） | 立即 Term | `saga.start.rejected_total{saga_type,reason}` |
| 启动中继可重试错误（`ErrDefinitionMissing`、`ErrBackpressure`、`ErrStartUnconfirmed`） | nak 退避重投 | — |

## 2. 协调器：JetStream 分区事件日志

### 运行前提与分区布局

- NATS 服务端版本 **≥ 2.12.1**（支持原子批量 `MsgID`，`EnsureLogStream` 启动期强校验），生产采用 **R3 文件存储**（`saga.replicas: 3`），协调器与 NATS 同子网；MongoDB 与 etcd 不在协调器关键路径上。
- 布局由 `saga.subject_prefix`、`saga.stream`、`saga.partitions`（P）、`saga.stream_groups`（G）确定，所有进程必须完全一致：
  - `SagaID = IDOf(Type, BusinessKey)`（SHA-256 前 128 位十六进制）；
  - 分区号 `k = FNV-1a(ID) mod P`，落在第 `k mod G` 条流 `<stream>_G<g>`；
  - 单流分区数 `ceil(P/G) ≤ 50`（服务端单流在途原子批上限，`Layout.Validate` 在配置检查与启动期统一校验）。
- 首个启动的所有者将布局写入快照桶 `layout` 键，后续不一致的进程报 `ErrLayoutMismatch` 拒绝启动。**修改 P 或 G 只能离线操作**（全部 Saga 到终态 → 停全部协调器 → 删流与桶 → 新配置启动）。

| Subject | 作用 |
| --- | --- |
| `<prefix>.<k>.ev.cmd.<topic>` / `.ev.done` / `.ev.none` | 分区事件（带命令 / 终态 / 无命令推进），携带完整新状态 |
| `<prefix>.<k>.ev.to.<route>.<topic>` | 路由步骤命令事件，仅投给指定 `<route>`（按 `sid` 路由时为十进制 `sid`） |
| `<prefix>.<k>.in.start` / `.in.res` / `.in.op` | 分区输入：启动意图、步骤结果、运维操作（Resume / Compensate） |
| `<prefix>.q.<k>` / `<prefix>.q.list` | 核心 NATS 查询（不进流）：`Get` / 判定补查与 `List` 散播 |

流属性固定为：文件存储、`AllowAtomicPublish`、`AllowDirect`、`MaxAge=0`、`Discard=New`、`Duplicates=saga.duplicate_window`、`MaxBytes=saga.stream_max_bytes`（流满绝不静默丢旧消息，而是拒绝新写并触发协调器 fail-stop）。

### 分区归属与 sid 隔离规则

`saga.coordinators` 排序后，本进程 `sid` 下标为 `i` 时独占 `{k : k mod len == i}` 分区；不在列表中的进程只作为发起方。生产协调器进程**必须开启 `singleton.enabled=true`**（配置检查强制）。写者身份编码在事件 `MsgID` 中（`<sid>-<单实例锁启动 token>`）。分区无租约与自动漂移：协调器宕机期间其分区暂停，直至同 `sid` 重启恢复；调整 `coordinators` 列表建议停全量协调器后统一起服。

> **跨服务 `sid` 规则**：所有装配了 `saga` Mod 且参与协调的服务类型之间，`sid` 严禁重叠（App 单实例锁按“服务类型 + `sid`”隔离，不同服务同号会认领同一组分区并互相触发 `saga.partition.fail_stop_total{reason="fenced"}`；启动期无法跨服务检查，须由部署保证）。

### 发布结果判定

| 发布返回 | 处理逻辑 |
| --- | --- |
| `nil` | 已持久 |
| 结果未知 | 用相同 `MsgID` 与期望序号重发；遇 Duplicate、批重复（10201）或过滤末条为自身即判已提交；超过 `saga.publish_unknown_budget`（默认 30s，需 ≥ 3×7s 选主停顿，且 `duplicate_window ≥ 2×budget`）返回 `ErrPublishUnknown` 并 fail-stop |
| 批不完整（10176） | 立即重发 |
| 流满等明确拒绝 | `ErrPartitionRejected`，fail-stop |
| 期望序号被拒：末条是自己 | 已提交 |
| 期望序号被拒：末条序号仍等于期望序号 | 命中服务端未清理 in-flight 窗口（10164），原样重发并计 `Stats.FenceBusy` |
| 期望序号被拒：序号已前进且末条非己 | `ErrPartitionFenced`，fail-stop |

流选主停顿约 5–7s，略长于默认步骤 `Timeout`（5s），停顿期间可能多触发一次步骤重试（由回执幂等回放，不影响正确性）。

### 快照、终态保留与日志清理

- **快照**：每 `saga.snapshot_every_events`（2000）条事件或每 `saga.snapshot_interval`（30s，期间有事件）触发一次：分区循环浅拷贝已提交状态 → 独立快照 goroutine 写入对象存储 `<STREAM>_SNAPOBJ` → 按修订号 CAS 更新 `<STREAM>_SNAP` 的 `p<k>` 清单（CAS 冲突发现被他者覆盖时 fail-stop）。加载快照校验版本、分区、布局、长度与 SHA-256，不符直接报 `ErrSnapshotIncompatible` 拒绝启动（绝不退回从头重放）。
- **终态保留**：`Completed` / `Compensated` / `Failed` 在内存与快照中保留 `saga.terminal_retention`（默认 1h）后剪除；**`ManualRequired` 与非终态常驻**。内存按“保留期内终态数 × 单笔大小”规划（例：700/s × 1 KiB × 1h ≈ 2.5 GB 分摊到各协调器）。
- **日志清理**：清理至 `min(输入水位+1, 最后一条事件, 全部 durable 的 ack floor + 1)` 且始终保留最后一条事件。单 durable 阻塞清理超过 `saga.purge_stall_alarm`（10m）时告警并计 `saga.log.purge_blocked_seconds`；未回答的 durable 按 floor 0 暂停本轮清理。**下线步骤后必须由运维手动删除每条流上对应的 durable**，否则流最终写满并 fail-stop。
- **启动重放**：Mod Start 等待全部拥有分区完成“读快照 → 读尾部事件与未处理输入 → 重建时间轮”，上限 2 分钟。

### 冷副本

开启 `saga.cold_copy.enabled: true`（默认关闭；要求本进程装配 Mongo Mod）后，协调器在每条流建立 R1 内存 durable `<stream>_G<g>-cold-copy`，批量（`batch_size=256`、`max_wait=50ms`）将终态事件（`terminal_only=true`，设 `false` 投全部事件）通过带版本门的 `BulkWrite` upsert 写入 `<saga.database>.<collection>`（默认集合 `sagas`），并逐条 ack（不用 AckAll 以防漏投）。

关键契约：

- **仅作读回落**：不参与唯一性、启动判定、判定补查和 `WaitTerminal`；终态保留期后重开的同业务键新 Saga 会以更新的 `created_at` 覆盖旧记录；开启前已被清理的终态不会补录；文档不自动过期，需运维按 `updated_at` 定期清理。
- **清理守卫与故障处置**：分区清理不会越过冷副本 durable 的 ack floor，因此开启期间必须保证 MongoDB 可写（且冷副本 Mongo 不要与 NATS 数据盘共用，避免磁盘争用）。若承载该 R1 durable 的 NATS 节点永久离线导致清理卡住，运维确认后执行 `nats consumer rm <stream> <stream>_G<g>-cold-copy`，投影器会在 5s 内自动重建并重投流内留存事件。关闭冷副本时同样须手工删除各流上的 `-cold-copy` durable。

## 3. API 契约

| API | 契约说明 |
| --- | --- |
| `StartSaga(ctx, StartRequest)` | 追加到 `in.start` 并等所有者判定：接受/同意图已存在返回记录；同键不同意图返回 `ErrIdentityConflict`；准入关闭返回 `ErrBackpressure`；缺定义返回 `ErrDefinitionMissing`；超时未决返回 `ErrStartUnconfirmed`（意图已持久，**同请求重试安全**）。 |
| `Get` / `GetByBusinessKey` | 所有者直接从内存回答；内存无记录时若开启冷副本则回落查冷副本，否则返回 `ErrNotFound`。所有者不可达返回 `ErrPartitionUnavailable`（不拿冷副本顶替以防读旧）。 |
| `List(Query)` | 向全部分区所有者散播合并（覆盖非终态、保留期内终态与全部 `ManualRequired`），单次上限 1000 条；任一分区无响应返回 `ErrPartitionUnavailable`。开启冷副本时自动去重补齐更早终态（最多翻 4 页，即冷副本页被内存 ID 占满时最多再翻 3 页，不足 `Limit` 可用 `UpdatedBefore` 续查）：① 各页不是同一时刻的跨页快照（并发更新下按偏移翻页可能漏项，仅数据稳定时为按 `(UpdatedAt, ID)` 排序的精确前缀）；② 按 ID 只选一次（第 1 页选入的内存记录即使后续翻页期间被剪除也按 ID 排除冷副本，冷副本后续页重复读到已选 ID 时保留首次记录、不重复占位）。 |
| `Resume` / `Compensate` | 将运维意图写入 `in.op` 并等待裁决。若会重做一笔已无法证明有回执保护的操作，返回 `ErrReceiptsExpired`。换代、推迟整笔截止或切方向不能解除未结的回执对账状态。 |
| `Complete(ctx, Completion)` | 追加结果到 `in.res`（`MsgID = res.<CommandID>`），供自定义参与方使用。 |
| `WaitTerminal(ctx, id)` | 等待首次查到的该 `Lifecycle` 到达终态（仅进程内等待；框架无跨进程终态推送默认实现）。 |
| `AdmissionState()` | 返回本进程观测到的准入状态。 |

- **`ErrBackpressure` 语义**：准入拒绝不写日志；若所有者在写下一条事件前崩溃，重放可能接纳该意图。因此收到 `ErrBackpressure` 后必须**用同一请求重试**，切勿换意图复用同一业务键。
- **判定补查**：`saga.start_verdict_timeout`（2s）内未收到核心 NATS 回复时，发起方每 200ms 轮询所有者**内存**（不回落冷副本），凭启动摘要核对结果。

## 4. 定义、步骤预算与业务键

```go
definition := saga.Definition{
    Type:    "alliance_rally",
    Version: 1,
    Steps: []saga.Step{{
        Name:            "reserve_troops",
        ForwardTopic:    "alliance_rally.reserve_troops",
        CompensateTopic: "alliance_rally.reserve_troops.compensate",
    }},
}
```

### 步骤预算与配置优先级

| 字段 | 默认值 | 全局配置键 |
| --- | --- | --- |
| `Timeout` | `5s` | `saga.step_defaults.timeout` |
| `MaxAttempts` | `5` | `saga.step_defaults.max_attempts` |
| `BackoffMin` | `100ms` | `saga.step_defaults.backoff_min` |
| `BackoffMax` | `5s` | `saga.step_defaults.backoff_max` |

补齐优先级（高 → 低）：`saga.steps.<type>.<step>.<field>` → 定义显式值 → `saga.step_defaults.*` → 框架默认（配置不存在的类型/步骤/字段在 `Init` 失败）。**每步 `Timeout` 必须短于步骤消费者 `AckWait`（默认 30s）**。

- **版本升级**：修改步骤顺序或补偿逻辑必须递增 `Definition.Version`；滚动升级期间保留旧版本定义直到 `Engine.List` 确认无存量非终态记录（缺定义版本会被 fence 到 `ManualRequired`）。
- **在 Nest handler 启动**：`saga.EmitStart` 在事务内校验 `Data` 大小不超过 `saga.max_payload_bytes`（默认 64 KiB），超限返回 `ErrInvalidRecord` 并回滚；仅在可靠消费者、运维任务或无需与本地写原子绑定处直接调 `StartSaga`。
- **业务键唯一性窗口**：仅覆盖“运行期 + `saga.terminal_retention`”。过后重开同业务键的新 Saga 会生成新 `Record.Lifecycle`（编入操作键），与旧回执和旧迟到结果完全隔离。需要永久唯一请由业务表自行约束。
- **传递状态**：`Completion.Data` 作为下一步 `Command.Payload`，切勿塞入大对象以免日志膨胀。

## 5. 原生步骤与 Mongo 步骤执行契约

### 原生步骤 8 条契约

原生步骤体签名为 `func(ctx context.Context, step saga.NativeStep) error`，把 `step` 传入带 `saga.NativeStep` 参数的 Nest handler（严禁将 `ctx` 或 `NativeStep` 交给异步 goroutine）：

1. **至多一次单位为操作实例（`IdempotencyKey`）**：同笔 Saga 内所有重试、重启、`Resume` 与人工 `Compensate` 共享同一操作键；终态清理后重开的新笔属于新操作实例。
2. **回执存于被改实体（`SagaReceipts`）**：随 Nest 事务原子提交或回滚。`step.Begin(target)` 在实体锁内判定：有成功回执（任意代际）或本代际拒绝回执 → 回放并重写一次回执以确保落盘序；否则若已过命令截止，或不能证明流中这次派发在该操作的回执保护期内 → 不执行业务；只有仍可安全执行时才由业务调 `step.Complete(success, reason)`。坏回执返回 `ErrInvalidRecord` 并 nak。
3. **生效点为本事务 WAL 落盘**：`durability` 必须为 `pipelined` 或 `strict`（`async` 在生成期与注册期双重拒绝）。落盘后经 `AfterCommit` 发往 `in.res`（`MsgID = res.<CommandID>`），**收到 PubAck 后才 ack 命令**；过期未执行直接 ack 并计 `saga.step.expired_unexecuted_total`。截止检查在事务开始时完成，落盘晚于截止由第 6 条迟到补偿兜底。
4. **返回 `error` 表示结果未知**：消费者 nak 退避重投并由回执去重；业务明确拒绝走 `Complete(false, reason)`。`Complete` 顺带修剪至多 16 条超出 `saga.receipt_retention` 的过期回执。配置检查强制 `receipt_retention ≥ 2 × (Timeout×MaxAttempts + BackoffMax×(MaxAttempts−1))`（按计划时间计算；若停机或积压超 `receipt_retention − 重试窗口`，过期回执不再提供保护，各参与方须配一致值）。
5. **协调器统一接收判定（`judgeCompletion`）**：成功只要操作开过且未带结果关闭即接收（含退避中与旧代际成功）；拒绝（本代际）与可重试失败（当前尝试）仅在协调器等待该操作时接收，过期代际/尝试分别计 `stale_incarnation_total` / `stale_attempt_total`。
6. **放弃后迟到的成功**：正向步骤迟到成功时写入 `LateStep = s+1` 与 `LateData`，立即补偿（若处于终态 `Failed`/`Compensated` 则重开回 `Compensating`，若正在其他补偿则顺延，若在 `ManualRequired` 则记录待 `Resume` 先补）；补偿方向迟到成功只记 ERROR 告警不自动改状态。终态剪除后才到的成功计 `saga.completion.unknown_saga_total` 并记 ERROR，需人工核对。
7. **禁止修改 Remote 实体**：`Complete` 检测到当前事务含 Remote 写批次直接返回 `ErrNativeStepRemoteWrite` 并回滚（生成器亦拒绝 `remote=managed` 与 `noPersist=true` 宿主）。Remote 写请置于 Saga 之外、按 `IdempotencyKey` 幂等执行。
8. **幂等边界**：生效点事务内修改由框架保证至多一次；事务外外部调用（如发邮件）仍须由业务按 `IdempotencyKey` 自行保证幂等。

### 原生步骤提交方式与共享异步完成池

原生步骤推荐 `durability=pipelined`（本机 128 并发对比：4-worker `short` 池下 `strict` 仅 242 saga/s、池占用 100%、他实体等待 105ms；`pipelined` + 异步完成达 1350–1379 saga/s、池占用 6–8%、他实体等待 ~70µs）。

**装配与共享规则**（实现在 `wiring/dataengine/mod.go`）：

- **两类 handler 共享同一完成池**：
  1. 声明 `durability=pipelined` 的 Saga 原生步骤（通过 `saga.MustRegisterNativeStepHandler` 自动加入 `AsyncHandlers`；若配置了非空 `nest.pipelined.allowlist`，Init 自动将其补入白名单）。
  2. 显式声明 `durability=pipelined completion=async` 的业务 handler（`HandlerMeta.AsyncCompletion = true`，如 `demo/game/handler/record_enter.go.tmpl` 中的 `handlerRecordEnter`）。
- 既无 Saga 原生步骤也无业务 `completion=async` handler 时，Nest 不创建完成池。
- 业务 handler 仅声明 `durability=pipelined` 而未声明 `completion=async` 时，仍在派发 worker 上同步等待 WAL 票据（若配了 `nest.pipelined.allowlist` 需手工加入名单，未入名单派发时报 `ErrPipelinedNotAllowed`）。心跳不支持 `pipelined`。
- 同一实体上在异步完成在途时到达的普通请求，会在解锁后等待前驱异步完成再回复与跑 `AfterCommit`，保证同实体对外效果严格按提交序出现（最多多等一次组提交）。
- 异步完成池配置：`nest.pipelined.async_workers`（0 取默认 4，生成配置 8）、`nest.pipelined.async_queue_capacity`（0 取默认 8192，生成配置 4096；满时降级回派发 worker 等 WAL，计 `nest.pipelined.async_total{result="degraded"}`）。

### Mongo 步骤收件箱（`MongoStepInbox`）

`MongoStepInbox.Handle` 在单次 MongoDB 事务（`WithTransaction`）内完成：读 `_id = IdempotencyKey` 回执 → 若有成功/本代际拒绝/本次尝试可重试失败则回放 → 核对命令截止与此次执行的回执保护期 → 执行 handler（须使用传入事务 `ctx`）→ 二次核对截止并条件 upsert 回执。集合为 `<saga.database>._<group>_step_inbox`，由 TTL 索引按 `saga.receipt_retention` 自动清理。`StepConsumerConfig.MongoWorkers` 默认 `1`，调大时业务 handler 须支持并发安全。

## 6. 按 `sid` 路由步骤

适用于只能由特定属主 `sid` 执行的步骤（如绑定在某服的玩家扣款）：

- **声明与必填项**：`Step.Routed = true`；启动请求必须提供 `StartRequest.Route`（≤ 64 字节 subject token，纳入启动摘要）**及 `StartRequest.DeadlineAt`**（缺一返回 `ErrInvalidRecord`；`Resume` 可改截止不可清除）。
- **投递与消费**：命令发往 `<prefix>.<k>.ev.to.<route>.<topic>`；消费端传 `kitsaga.WithSidRoute()`，在每条流上建立每 `sid` 独立的 durable `<group>-<step>-<sid>`（注意评估 `流数 × 路由方向数 × sid 数` 的 JetStream durable 总量）。同进程存在协调器时 `Steps.Start` 会校验路由声明一致性。
- **属主核对（`WithAdmit`）**：
  - `saga.BounceStep(newRoute, reason)`：零写入退回分区，不消耗 `MaxAttempts`（按退回次数在 `BackoffMin..BackoffMax` 退避重派，正向受 `DeadlineAt` 约束，补偿无截止一直等到属主收下；有效尝试数为 `Attempt − Bounces`）；
  - `saga.RejectStep(reason)`：永久拒收（正向立即补偿，补偿进入 `ManualRequired`；旧格式载荷亦按拒收处理）；
  - 其他错误：nak 退避重投回同一 `sid` 的 durable。
- **属主停机**：命令留在属主 durable 上，超时按预算继续推进，恢复后由回执去重。
- **当前限制**：单笔 Saga 仅支持一个 `Record.Route`（全部路由步骤发往同一 `sid`），暂不支持单笔 Saga 内将不同步骤路由到两个不同 `sid`（如双玩家跨服直连交易）。

## 7. 准入背压与失败恢复

### 准入背压

- 有原生步骤的参与方每 `saga.admission.signal_interval`（200ms）把本进程 DataEngine 未投影 WAL 记录数写入 `<STREAM>_LOAD` 桶的 `part.<group>.<sid>`（`Steps.Drain` 主动删键，桶 TTL 30s 自动剔除崩溃节点）。
- 协调器取全参与方最大积压：初始关闭（`backpressure_not_ready`）；积压 ≥ `high_records`（5000）或任一信号超 `stale_after`（2s）未更新即关闭，回落至 ≤ `low_records`（2500）重开。
- 准入仅拦截新启动（在途推进、重试、补偿与 `Resume` 不受限）。配合硬上限 `dataengine.projection.max_unacked_records ≥ 4 × high_records`（生成配置 20000），可将持续负载稳在投影速率（本机约 1.5–1.8k/s）内，确保停压后 30s 内追平。

### 失败、人工处理、重开与强杀恢复

**一步可能已经生效，回执又可能已过期：不重做。** 例如服务断开前最后一条命令是“发一件物品”。玩家可能已经拿到物品，只是协调器没收到成功结果。此时查不到回执，不等于没发过。协调器把这一笔置为可查询的 `ManualRequired`，保留步骤、方向、最后一次尝试和原因，不再签发同一步，也不据此自动补偿。可用 `Get` 核对单笔，或用 `List` 查人工态；按操作键核对物品流水、原回执和迟到结果，不要把“未找到回执”登记为业务失败。

- **按操作，不按整笔年龄。** 同一生命周期里的正向步骤与对应补偿是不同的操作。重试沿用原操作的安全期限；不能因超时、重启或恢复而把时钟重新起算。新命令的整个可执行时间都要落在保护期内，不只是发送时还没过期。
- **收到原结论不是再执行。** 参与方优先回放已有的有效回执；协调器继续接收可以归属到原操作的迟到成功。某步被置为人工后，迟到结论留下核对证据，不会自行发起一次新的业务执行。能证明确实从未派发的下一步仍可首次执行。
- **升级要覆盖消费者。** 只升级协调器不能撤回流里已签发的命令。先让旧写方停派，等待既有执行结算并核对最早未决命令；升级所有协调器与参与方后再放行。每个参与方都必须遵守相同的回执保留约定；需要缩短保留期或修正大幅时钟偏差时，先暂停、结算在途并对账。调大保留期不会令已被清理的旧回执重新出现。已有业务 handler 无需新增永久去重表；事务外副作用仍由业务负责。

- **怎么判断还来得及。** 最早派发为 `F`，当时承诺的最晚保护时刻为 `U`，当前回执保留期为 `R`。上界取 `min(U, F+R)`；只有新命令的截止 `D` 加上该次尝试的超时 `T` 不晚于这个上界，才允许签发。额外的 `T` 是给执行方与存储剪枝时钟留的余量；部署必须把相对时钟偏差控制在这个余量内，发现越界先停派对账。
- **升级旧数据不猜。** 旧 v4 操作已发过但没有历史窗口时停派；已有旧命令可凭有效回执回放，缺少回执不执行。直接使用 `RunNativeStep` 或 `MongoStepInbox.Handle` 时传完整的协调器命令，不要自行拼命令或补写一个“今天开始”的期限。原生新回执用绝对到期时间，坏回执不删除。Mongo 旧文档沿用 `ttl_at`，新文档没有 `at`，只用 `expires_at` 上的 `expireAfterSeconds=0`。启动需能建索引；同名索引参数冲突要先人工核对，不会自动删除重建。
- **人工处理**：获准的 `Resume(ResumeRequest)` 开启新代际（`Incarnation+1`），原截止已过时须提供新未来截止或 `ClearDeadline`；`Compensate` 仅在无在途步骤时允许（对 `Completed` 返回 `ErrSagaCompleted`，对 `Compensated` 幂等返回，对补偿停滞的 `ManualRequired` 建议用 `Resume`）。
- **时间轮**：每分区独立哈希时间轮（`saga.tick=5ms`，1024 槽），不占 goroutine；每轮先处理输入再处理到期，墙钟回拨扫当前槽。
- **重开观测**：因迟到正向成功重开时计 `saga.reopened_total{saga_type,from_status,reason}`（`late_success` / `resume` / `compensate`）并递增 `Record.Version`；轮询终态的业务应按 `Record.Version` 感知重开并按 `SagaID` 做幂等处理。
- **强杀遗留 Mongo 事务**：参与方被 `kill -9` 后，遗留的投影或 Mongo 步骤事务会持锁至 `1.5 × transactionLifetimeLimitSeconds` 才回收。**生产必须将 MongoDB `transactionLifetimeLimitSeconds` 设为 `20`**（最晚 30s 回收，配合 `dataengine.startup_timeout` 默认 60s 留出 30s 排空余量；参与方 `Steps.Start` 只读探测该参数并在超过步骤预算窗口时打 WARN 并计 `saga.step.mongo_txn_lifetime_exceeds_budget`）。

## 8. 跨服交易设计与部署升级

### 跨服交易设计要求

1. **受理与完成分离**：接口返回受理交易号仅表示“处理中”，Nest handler 绝不持 Entity 锁等待整笔 Saga 结束；客户端通过状态查询或业务通知确认终态。
2. **固定业务键与预留模型**：遇 `ErrBackpressure`/`ErrStartUnconfirmed`/超时须用同一请求重试，切勿换新键重复扣款；余额/库存先预留再消费或释放，并在权威事务内自行隔离并发竞争。
3. **压测验收**：macOS 单机三节点 R3 + 4-worker `short` 池实测原生正向 128 并发约 1050 笔/秒（见[验收报告](../performance/demo-world-saga.md)）；上线前须在目标 Linux 跨机拓扑下用真实热点与故障注入（`kill -9`、NATS 切主）复测。

### 部署清单与格式升级

| 组件 | 生产要求 |
| --- | --- |
| NATS | ≥ 2.12.1，JetStream 文件存储，Saga 流 `saga.replicas: 3` |
| MongoDB | 副本集，`transactionLifetimeLimitSeconds=20`；开启冷副本时不与 NATS 共用磁盘 |
| 协调器进程 | `singleton.enabled=true`；装 Saga Mod 的不同服务类型之间 `sid` 互不重叠 |
| 步骤/冷副本下线 | 必须手动删除每条流上对应的 `<group>-<step>`（或 `-<sid>`）及 `-cold-copy` durable |

**升级至 `WireVersion = 4`（不迁移旧数据）**：

1. 在旧版本等待全部 Saga 到达终态（`List` 非终态为 0）；
2. 停止全部旧协调器与参与方进程，排空参与方 WAL；
3. 删除旧 Saga JetStream 流、快照桶、准入桶以及旧版遗留存储（Redis 权威键前缀、旧冷副本 `_sagas` / `_saga_completions` / `_saga_operations`、`_dataengine_step_operations`、旧 Mongo 步骤 `_operations` 与按 `CommandID` 的回执；从 v3 升级路由步骤时同步删除旧共享 durable `<group>-<step>`）；
4. 启动新版本自动重建流与桶。
