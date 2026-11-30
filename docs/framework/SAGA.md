# Roost Saga

Saga 用来编排跨越多个独立事务域的业务流程，比如先在一个服务扣道具、再到另一个服务发奖励。每一步各自提交，失败时按相反顺序补偿。

如果一个 Nest handler、同一个 MongoDB 事务或一次 `RemoteWriteBatch` 就能完成，就不要用 Saga。

怎么写一个 saga 见[使用篇](guide/06-saga.md)，实现细节见[实现篇](impl/06-saga.md)。

## 一致性模型

每个步骤由本地事务提交，跨步骤是最终一致。失败时按相反顺序执行业务补偿。补偿是业务动作，不会回滚内存状态。

资源状态推荐设计成 `available -> reserved -> consumed` 或 `reserved -> released`，并用 `Command.IdempotencyKey` 作为业务唯一键。

### 协调器的保证

- 每个分区只有一个写者，就是分区所有者进程里的一个循环。
- saga 每推进一次，就往分区事件 subject 追加一条事件，内容是“新状态 + 要派发的命令”。**收到 PubAck 之后才改内存、才回复。** 命令就是事件本身，没有 outbox。
- 同一次尝试（attempt）的消息重投共享 `CommandID`。不同尝试之间共享稳定的 `IdempotencyKey`，它标识一个操作实例，见[原生步骤执行契约](#原生步骤执行契约)。
- 旧写者靠期望序号隔离。每次发布的第一条消息带上“分区事件过滤的期望序号”，也就是内存里记的最后一条事件序号。如果别的写者已经推进过，服务端会拒绝这次发布，本进程经 `RuntimeFailure` 整体 fail-stop。这是 App 级的统一保证。
- 按 `CommandID` 记的回执摘要和状态推进写在同一条事件里。同一个 `CommandID` 出现不同结论，按身份冲突处理。
- operation 关闭时，在 saga 状态里记一个 tombstone，写明关闭方式是“带结果”还是“放弃”。tombstone 随 saga 的保留期一起剪掉。
- 重复或迟到的 command / result 不会让状态重复推进。

### 放弃之后才到的成功

协调器放弃一个步骤之后，这个步骤的成功结果才送到，说明它其实已经生效：

- 正向步骤：协调器把 saga 带回补偿，只补偿这一步。已经是 `Failed` 或 `Compensated` 的 saga 会被重开，见 [saga 重开](#saga-重开)。
- 补偿步骤：只告警。计数 `saga.completion.late_after_abandon_total`，并记 ERROR 日志。

完整规则见[原生步骤执行契约](#原生步骤执行契约)第 6 条。

### 线上消息版本

全部线上消息使用严格的 `WireVersion=4`，包括分区事件、输入、快照清单、准入信号和 Nest 启动 effect。解码按版本精确匹配，不会猜字段做隐式兼容。

旧版本一律不兼容：

| 版本 | 内容 |
| --- | --- |
| 1 | 已删除的 Redis 协调器和它的信封 |
| 2 | 记录没有生命周期标识，操作键不带生命周期 |
| 3 | 记录和命令没有路由键 |

### 坏输入的处理

坏输入指解码失败、版本不对或内容校验不过的消息。

| 出现位置 | 处理 | 计数与日志 |
| --- | --- | --- |
| 分区输入 | 跳过。日志里的输入不能 Term，输入水位照常前进 | `saga.partition.rejected_input_total{kind,reason}` |
| 步骤消费者、启动中继收到坏信封 | Term | `saga.consumer.rejected_total{consumer}`，记 ERROR |
| 启动中继：`StartSaga` 确定性拒绝（`ErrInvalidRecord`、`ErrIdentityConflict`） | Term | `saga.start.rejected_total{saga_type,reason}` |
| 启动中继：`ErrDefinitionMissing`、`ErrBackpressure`、`ErrStartUnconfirmed` | 按可重试错误 nak | — |

## 协调器：JetStream 分区事件日志

### 运行前提

- JetStream 用 R3 文件存储，收到 PubAck 就不会丢。整个集群同时断电不在保证范围内。
- NATS 服务端版本 ≥ **2.12.1**。这个版本起原子批量支持 MsgID。`EnsureLogStream` 会检查，低于它拒绝启动。
- 协调器和 NATS 在同一子网。
- Mongo 和 etcd 都不在协调器的关键路径上。

### 分区布局

布局由 `saga.subject_prefix`、`saga.stream`、`saga.partitions`、`saga.stream_groups` 决定，全部进程必须相同。

- saga ID 固定是 `IDOf(Type, BusinessKey)`，即 `sha256` 的前 128 位十六进制。
- 分区 = FNV-1a(ID) mod P。
- 分区 k 落在第 k mod G 条流 `<stream>_G<g>` 上。
- 每条流上的分区数 `ceil(P/G)` 必须 ≤ 50。这是服务端一条流同时在途的原子批上限。检查由 `Layout.Validate` 完成，配置检查和协调器启动用的是同一个函数。

第一个启动的所有者会把布局登记在快照桶的 `layout` 键里。之后布局不一致的进程以 `ErrLayoutMismatch` 拒绝启动。

**改 P 或 G 只能离线进行**：先让全部 saga 到终态，停掉全部协调器，删掉流和桶，再用新值启动。

| subject | 内容 |
| --- | --- |
| `<prefix>.<k>.ev.cmd.<topic>` / `.ev.done` / `.ev.none` | 分区事件：带命令 / 终态 / 无命令的变化。事件携带这笔 saga 的完整新状态 |
| `<prefix>.<k>.ev.to.<route>.<topic>` | 路由步骤（`Step.Routed`）的命令事件，只投给路由键 `<route>`。按 sid 路由时就是十进制 sid，见[按 sid 路由步骤](#按-sid-路由步骤) |
| `<prefix>.<k>.in.start` / `.in.res` / `.in.op` | 输入：启动意图、步骤结果、运维意图（Resume / Compensate） |
| `<prefix>.q.<k>` / `<prefix>.q.list` | 所有者查询，走核心 NATS，不进流：Get / 判定补查；List 散播 |

流的配置：

| 项 | 值 |
| --- | --- |
| 存储 | 文件存储 |
| 副本数 | `saga.replicas`，**生产必须是 3** |
| 能力 | `AllowAtomicPublish`、`AllowDirect` |
| 去重窗口 | `saga.duplicate_window` |
| 保留 | `MaxAge=0`、`Discard=New` |
| 容量 | `MaxBytes=saga.stream_max_bytes` |

这是权威日志，所以不会按时间或容量静默删旧消息。满了就拒绝新写，协调器 fail-stop 告警。旧消息只由快照之后的清理删除。

### 分区归属

`saga.coordinators` 列出跑协调器的 sid。列表排序后，本进程 sid 的下标是 i，它就拥有 `{k : k mod len == i}` 这些分区。不在列表里的进程只做发起方，可以 `StartSaga`、查询和 `WaitTerminal`。

进程级唯一由 App 单实例锁保证。**协调器进程在生产必须开 `singleton.enabled=true`**，配置检查会强制。崩溃重启时新旧进程可能短暂重叠，这时由期望序号隔离，旧进程 fail-stop。

写者身份写进事件的 MsgID，格式是 `<sid>-<单实例锁本次启动的 token>`。

没有分区租约，也没有自动接管。一个协调器进程挂掉，它的分区就停住，直到它重启。在途 saga 的超时在重放后按原来的截止时刻继续。

改 `coordinators` 列表就是改归属。做法是停掉全部协调器再一起启动。不停也安全，但会经历一轮 fail-stop。

### 给装 saga Mod 的服务类型分配 sid

**规则：装了 saga Mod 的服务类型之间，sid 不能重叠。** 只做发起方的服务类型（sid 不在 `coordinators` 里）不受这条限制。

原因是 `saga.coordinators` 只写 sid，而 App 单实例锁按“服务类型 + sid”取锁。假如 game 1001 和 world 1001 都装了 saga Mod，两个进程都会认为自己拥有同一组分区，同时写同一条分区日志。其中一方会被期望序号隔离（`saga.partition.fail_stop_total{reason="fenced"}`），整个进程 fail-stop。它重启后又可能反过来隔离另一方。

启动时不会检查这条规则。每个服务类型的配置检查只看得到自己的配置，看不到别的服务类型是否也装了 saga Mod。所以这条靠部署约定保证，违反时的表现就是上面的 fenced fail-stop。

### 发布结果的判定

协调器发布一条分区事件后，按结果这样处理：

| 结果 | 处理 |
| --- | --- |
| `nil` | 已持久 |
| 结果未知（没收到答复） | 用同一个 MsgID、同一个期望序号重发。遇到 Duplicate、批重复（10201）或“分区过滤上最后一条是自己的”，就判为已提交。超过 `saga.publish_unknown_budget`（缺省 30s，**≥ 3 × 7s 选主停顿**）仍无结论，返回 `ErrPublishUnknown` 并 fail-stop |
| 批不完整（10176） | 立即重发 |
| 服务端明确拒绝（流满等） | `ErrPartitionRejected`，fail-stop |
| 期望序号被拒，分区事件过滤上的最后一条是自己这一块 | 已提交 |
| 期望序号被拒，最后一条的序号仍等于期望序号 | 还没有任何写入，原样重发，计 `Stats.FenceBusy` |
| 期望序号被拒，序号已前进且最后一条不是自己的 | `ErrPartitionFenced`，fail-stop |

“序号仍等于期望序号”这一行对应 nats-server 的一个窗口（10164）：服务端先回 PubAck，之后才清掉“这个期望序号过滤正在处理”的标记。单写者收到 ack 后立刻发下一轮，偶尔会撞上它。重发仍带同一个期望序号，所以别的写者落库之后照样会被隔离。

去重窗口必须 ≥ 2 × 预算。

一条流选主期间（5～7s），这条流上的分区不推进。步骤缺省 `Timeout` 是 5s，比这个停顿短，所以停顿之后可能多一次重试。新的尝试会读到回执回放，不影响正确性。

### 快照

每 `saga.snapshot_every_events`（2000）条事件，或每 `saga.snapshot_interval`（30s，期间有事件时）做一次快照：

1. 分区循环只浅拷贝已提交的状态。
2. 分区自己的快照 goroutine 负责编码，写进对象存储 `<STREAM>_SNAPOBJ`。
3. 按修订号 CAS 更新清单，清单在 `<STREAM>_SNAP` 的 `p<k>` 键。CAS 冲突时读回，如果更新它的不是自己，fail-stop。

加载快照时校验版本、分区、布局、对象长度和 SHA-256。不符就返回 `ErrSnapshotIncompatible`，分区不启动。**不会退回到从头重放**，因为日志已经按快照清理过了。

### 终态保留

终态（Completed / Compensated / Failed）在内存和快照里保留 `saga.terminal_retention`（缺省 1h），之后剪掉。**`ManualRequired` 和非终态一直保留。**

内存占用约等于保留期内的终态笔数 × 单笔记录大小，分散在全部协调器进程上。按 700 笔/秒、每笔记录 1 KiB、保留 1h 算，约 2.5 GB。业务 Data 小、速率低时按比例缩小。配置检查不会替你算内存。

### 日志清理

清理位置是 `purge(below = min(输入水位+1, 最后一条事件, 每个 durable 的 ack floor + 1))`，并且总是保留最后一条事件。

某个 durable 挡住清理超过 `saga.purge_stall_alarm`（10m）时，计 `saga.log.purge_blocked_seconds` 并打 WARN。清理不会跳过它。**下线一个步骤后，要由运维删掉它的 durable**，否则清理一直被挡，流最终写满、拒绝新写。

durable 的 floor 只取消费者 Raft 状态里的 AckFloor 和流 leader 的回答。消费者 leader 按本机副本报的待投递数不可信，因为那个副本可能落后。**没回答的 durable 按 floor 0 计算**，这一轮不清理。具体依据写在 `DurableAckFloors` 的注释里。

### 冷副本

冷副本可选，缺省关闭。开启后，Get、GetByBusinessKey 和 List 在终态过了保留期之后仍能从 Mongo 读到记录。

| 配置键 | 缺省 | 含义 |
| --- | --- | --- |
| `saga.cold_copy.enabled` | `false` | 开启冷副本 |
| `saga.cold_copy.terminal_only` | `true` | 只投影 `ev.done` 终态事件；`false` 时投影全部事件 |
| `saga.cold_copy.batch_size` | 256 | 一批最多的事件数 |
| `saga.cold_copy.max_wait` | 50ms | 一批最多等多久 |
| `saga.cold_copy.collection` | `sagas` | 集合名，库是 `saga.database` |

开启后，**协调器进程**（sid 在 `coordinators` 里）在每条流上建一个 durable `<stream>_G<g>-cold-copy`。它的消费者状态是 R1，只放内存。每批里同一个 saga 只写最新的一条，用一次 BulkWrite 写进 `<saga.database>.<saga.cold_copy.collection>`。

每条写是带**版本门**的整文档替换 upsert：

- 同一生（`created_at` 相同）的记录，版本更大才替换。
- 终态被剪掉后，同一业务键重开的新一生（`created_at` 更晚、版本从头算）会盖住旧的一生。
- 重投、乱序、多个协调器进程同时投影，结果都一样。

写成功后逐条 ack，写失败逐条 nak 重投。不用 AckAll，因为 AckAll 会把前一个进程取走、还没确认的事件一并确认掉，冷副本就会永远缺那几条。

冷副本只供读回落，见 [API](#api)。**它不参与唯一性、启动判定、判定补查和 `WaitTerminal`**，Mongo 不进任何判定路径。

本进程没有 Mongo Mod 却开了冷副本，配置检查（`CheckConfigAcrossMods`）会拒绝。

#### 冷副本也是清理守卫

分区清理不会越过冷副本 durable 的 ack floor。**找不到这个 durable 时不清理。**

R1 内存消费者会随承载它的服务端重启而消失。投影器每 5s 核对一次，发现消失就重建，并从流里还在的事件开始重投，计 `saga.cold_copy.resubscribed_total`。

冷副本写不进 Mongo 时，它的 floor 停住，清理也跟着停住。这时会看到 `saga.cold_copy.write_failures_total` 和 `saga.log.purge_blocked_seconds{consumer="…-cold-copy"}` 上涨，流最终写满并 fail-stop。所以开着冷副本就要求 Mongo 可写。

#### 冷副本 durable 所在节点回不来

冷副本 durable 是 R1。承载它的节点停机或长时间不回答时，分区清理按 floor 0 停住。超过 `saga.purge_stall_alarm` 后，`saga.log.purge_blocked_seconds{consumer="…-cold-copy"}` 会点名告警，流继续增长。

确认这个节点短期内回不来后，删掉这个 durable：

```sh
nats consumer rm <stream> <stream>_G<g>-cold-copy
```

投影器会在 5s 内在活着的节点上重建它，并从流里还在的事件开始重投。冷副本只用于查询回落，进度允许丢。框架不会自动删除。

#### 关掉冷副本

关掉冷副本后，要删掉每条流上的 `-cold-copy` durable，规则和下线步骤一样。否则它们会一直挡住清理。

#### 协调器被 kill -9

被杀进程取走、还没确认的终态事件，会在 AckWait（30s）之后重投给重启的进程。冷副本最终会和权威终态一致。

### 重放

所有者先恢复再服务。启动时：

1. 读快照。
2. 从 `min(输入水位, 最后一条事件)+1` 读到分区过滤上的最后一条。终点是 `LastMsg` 的序号，启动时就确定。
3. 事件只取快照之后的，按顺序覆盖状态。
4. 输入只留水位之后的，交给循环重新处理。这些处理都是幂等的。
5. 时间轮按记录里的 `NextRunAt` 重建。

Mod Start 要等全部拥有的分区重放完才返回，上限 2 分钟。

## API

| API | 语义 |
| --- | --- |
| `StartSaga(ctx, StartRequest)` | 把启动意图追加到分区 `in.start`，然后等所有者的判定。接受，或者同一意图已存在 → 返回记录；同一业务键、不同意图 → `ErrIdentityConflict`；准入关闭 → `ErrBackpressure`；所有者缺定义 → `ErrDefinitionMissing`；ctx 到期仍无判定 → `ErrStartUnconfirmed`，此时意图已持久、结果未知，**用同一请求重试是安全的** |
| `Get` / `GetByBusinessKey` | 由分区所有者从内存回答。内存里没有（还没启动，或终态过了保留期）时，开了冷副本就回落读冷副本，否则返回 `ErrNotFound`。所有者不在 → `ErrPartitionUnavailable`，**不拿冷副本顶替**，因为内存里可能有更新的版本 |
| `List(Query)` | 向全部分区所有者散播并合并，覆盖非终态、保留期内的终态和全部 `ManualRequired`。开了冷副本时，再补上**内存里没有的 ID**（更早的终态）：冷副本的一页 ID 随散播发给所有者，所有者回答哪些在内存里，这些 ID 以内存为准。结果按（更新时间，ID）排序，是精确前缀。冷副本的一页被内存持有的 ID 占掉时，最多再翻 3 页，之后可能少于 `Limit` 条，这时用 `UpdatedBefore` 缩小范围再查。有分区没回答 → `ErrPartitionUnavailable`（点名分区），不返回残缺结果 |
| `Resume` / `Compensate` | 把运维意图追加到 `in.op` 并等判定，规则见[人工处理](#人工处理)。记录最后一次更新早于“回执保留期 − 最长步骤窗口”时返回 `ErrReceiptsExpired` |
| `Complete(ctx, Completion) error` | 把结果追加到所属分区的 `in.res`，MsgID 是 `res.<CommandID>`。只承诺“已持久进入输入”。框架自带的步骤消费者直接发布结果，这个 API 留给自定义参与方 |
| `WaitTerminal(ctx, id)` | 等权威查询第一次发现的那个 Lifecycle 到终态。同一轮的多个等待者全部唤醒，不跨轮比较 Version |
| `AdmissionState()` | 本进程看到的准入状态，供健康检查和测试使用 |

### 处理 ErrBackpressure

**`ErrBackpressure` 表示“这次启动现在没有建立，用同一请求重试”。**

准入拒绝只回复触发它的那次尝试，不写日志，也不建记录。`Status` 里没有 Rejected。

拒绝不是持久承诺。被拒的意图已经在输入里，但输入水位要随下一条事件才持久。如果所有者在写下一条事件之前崩溃，重放时会按当时的准入重新判定这条意图，可能被接受。于是发起方先收到 `ErrBackpressure`，saga 之后却建立了。

- 用同一请求重试，会得到“已存在”。
- 经 `EmitStart` 的路径本来就会 nak 重试。
- 只有“收到拒绝后放弃，之后用同一业务键发**不同**意图”的调用方会得到身份冲突。业务里不要这样用。

### 判定怎样送达

所有者处理完后，经核心 NATS 回复这一次尝试。需要写事件的判定，在 PubAck 之后才回复。

`saga.start_verdict_timeout`（2s）内没收到回复时，发起方每 200ms 向所有者的**内存**问一次 `Get(id)`：

| 补查结果 | 结论 |
| --- | --- |
| 有记录，启动摘要相同 | 视为已接受 |
| 有记录，摘要不同 | `ErrIdentityConflict` |
| 没有记录 | 继续等 |

补查不回落冷副本，因为冷副本里旧一生的记录不能当成这次启动的判定。

启动尝试标识是 `<Engine 实例随机 128 位>.<实例内序号>`，全局唯一。如果第一次发布就被判重复，返回 `ErrStartIdentityReused`，表示标识生成出了问题。

## 定义

```go
definition := saga.Definition{
    Type: "alliance_rally",
    Version: 1,
    Steps: []saga.Step{
        {
            Name: "reserve_troops",
            ForwardTopic: "alliance_rally.reserve_troops",
            CompensateTopic: "alliance_rally.reserve_troops.compensate",
            // Timeout / MaxAttempts / BackoffMin / BackoffMax 可以不写，
            // Engine.Register 按 Options.StepBudgets 补齐，见下面“步骤预算”。
        },
    },
}
```

### 步骤预算

一次操作（同一步骤、同一方向）最多派发 `MaxAttempts` 次尝试。每次尝试等 `Timeout`，相邻两次之间按 `BackoffMin..BackoffMax` 退避。

| 字段 | 含义 | 框架缺省 | 全局配置键 |
| --- | --- | --- | --- |
| `Timeout` | 每次尝试等结果的时长 | 5s | `saga.step_defaults.timeout` |
| `MaxAttempts` | 一次操作最多派发的尝试次数 | 5 | `saga.step_defaults.max_attempts` |
| `BackoffMin` | 退避下限 | 100ms | `saga.step_defaults.backoff_min` |
| `BackoffMax` | 退避上限 | 5s | `saga.step_defaults.backoff_max` |

`Engine.Register` 按 `Options.StepBudgets` 逐个字段补齐，优先级从高到低：

1. 按步骤覆盖：`saga.steps.<saga type>.<step name>.<字段>`。
2. 定义里写的值。
3. `saga.step_defaults`。
4. 框架缺省。

`wiring/saga` 的 saga Mod 从这两组键读预算。`saga.steps` 下写了不存在的类型、步骤或字段时，`Init` 直接失败。

**步骤 `Timeout` 必须短于步骤消费者的 `AckWait`**（`saga.DefaultStepAckWait`，30s）。配置检查和 `Init` 会拒绝不满足的配置，报错里点名配置键或 `saga "<type>" step "<name>"`。

生成工程的测试可以用 `kitsaga.StepBudgetsFromConfig(cfg, definitions...)` 拿到和运行时相同的预算。

### 升级定义版本

步骤顺序或补偿语义变了，就递增 `Definition.Version`。记录里固化了启动时的版本，旧 saga 不会跑到新步骤上。

滚动升级期间，仍有存量流程的旧版本要和新版本一起注册。用 `Engine.List(Query{Type, DefinitionVersion, Statuses})` 确认某个版本已经没有非终态记录，才能删掉它的定义。

运行时缺少记录需要的版本时，协调器把记录 fence 到 `ManualRequired`。恢复定义后调用 `Resume`。

### 在 Nest handler 里启动

启动要和当前 Nest handler 的实体修改可靠绑定时，在 handler 里调用 `saga.EmitStart`。启动意图和实体修改写进同一条 Nest WAL 记录。

DataEngine 把它发布到效果流后，**启动中继**（`SubscribeNestStarts`）把它转发到分区。每个装了 saga Mod 的进程都跑启动中继。准入关闭或判定没到时，中继 nak 退避，意图只会延迟，不会丢。

`EmitStart` 在事务里就校验 `Data` 的大小，上限是 `saga.max_payload_bytes`（缺省 64 KiB，发起方和协调器共用一份声明）。超过时返回 `ErrInvalidRecord`，事务回滚。

直接调用 `StartSaga` 只用在三种入口：已经在可靠消息的消费者里、运维任务、不需要和另一笔提交原子绑定的地方。

### 业务键与查询

saga ID 由 `(Type, BusinessKey)` 派生。按业务键查询就是按 ID 查，唯一性和推进由同一个单写者判定。

**唯一性窗口是运行期间加终态保留期**。saga 运行时，以及结束后 `saga.terminal_retention` 之内，同一业务键只能有一笔：

- 同一意图再启动，返回已有记录。
- 不同意图再启动，返回 `ErrIdentityConflict`。

过了保留期，同一业务键可以再开一笔。新的一笔 saga ID 不变，但协调器新建记录时会给它一个新的**生命周期标识**（`Record.Lifecycle`）。它随机生成，随事件持久，重放、快照、冷副本都原样恢复。

生命周期标识编进每个操作键，所以前后两笔互不干扰：

- 参与方还留着的上一笔成功回执，对不上新一笔，新一笔照常执行。
- 上一笔迟到的结果按“分区里没有这笔”处理，只计 `saga.completion.unknown_saga_total`，不会改动新一笔。

业务需要“同一业务键永远只有一笔”时，在业务自己的数据里记下用过的键，不要依赖协调器。

查询用 `GetByBusinessKey`。saga 还没启动或已过保留期时返回 `ErrNotFound`。生成的 `saga/<name>/definition.go` 带 `Lookup(ctx, engine, businessKey)`。

业务键要取发起方能交还给客户端的值，例如请求号。框架没有终态通知的默认实现。

### 在步骤之间传递状态

`Completion.Data` 会成为下一步的 `Command.Payload`，用来传递流程状态。

不要在里面放大对象：事件携带完整状态，Data 大了日志会膨胀。业务实体仍然放在它的权威服务里。

### 原生步骤执行契约

**原生步骤**是业务本身就是一笔 Nest 事务的步骤。业务侧拿到的是 `saga.NativeStep`：

1. 步骤运行时（`wiring/saga` 的 `Steps.Native`）为每次投递构造一个 `NativeStep`。
2. 步骤体把它作为显式业务参数传进 Nest handler。
3. 生成的 Nest 包装在业务函数之前调用 `step.Begin(第一个锁目标)`。
4. 业务在事务里调用 `step.Complete(success, reason)`。

handler 的 context 和 `NativeStep` 都不能交给异步 goroutine。

```go
// 步骤体（Steps.Native 登记）：
func debit(ctx context.Context, step saga.NativeStep) error {
    _, err := syncsender.NewGiftDebitSender(nest).Sync_GiftDebit(ctx, entityID, itemID, count, step)
    return err
}
// Nest handler（生成的包装已先调 step.Begin(target)）：
return left, step.Complete(true, "")
```

契约如下，其他章节按编号引用。

1. **最多生效一次的单位是操作实例**：一笔 saga 的一个步骤的一个方向，也就是 `Command.IdempotencyKey`（`<saga>:<生命周期>:<phase>:<step>`）。
   - 一次操作可以有多次尝试（`MaxAttempts`），每次尝试有自己的 `CommandID`。
   - 同一操作实例的所有尝试里，至多一次让业务写和回执落盘。
   - 生命周期在同一笔之内不变，重启重放、`Resume`、人工 `Compensate` 都不换，所以这些情况下成功回执照样去重。
   - 同一业务键在终态被剪掉后再开的一笔，是新的操作实例（见“业务键与查询”）。

2. **回执存在被修改的实体里**。`roost add saga -native -entity X` 会生成两样东西：
   - X 的 DAO 上加 `SagaReceipts map[string][]byte`，持久、不同步。
   - `game/entities/<x>/saga_receipts.go`，实现 `saga.StepReceiptHost`。

   回执经 DAO 生成的 mutator 读写，随事务提交或回滚。同一实体的事务由实体锁串行，回执和业务修改是同一条 WAL 记录。

   `Begin` 在事务里、实体锁内判断：
   - 有**成功**回执（任何代际），或有**本代际的拒绝**回执：回放，不执行业务。
   - 否则，命令已过截止：过期未执行。
   - 否则：执行。

   回执编码由框架负责，带版本。坏回执报 `ErrInvalidRecord`（事务回滚、nak），不会当成“没有回执”。

   回放时把同一份回执再写一次，让回放事务本身也是一条 WAL 记录。pipelined 下，回执可能是另一笔还没落盘的事务写的。再写一次，回放的结论就一定晚于那笔事务落盘后才外发。

3. **生效点是 Nest 事务的 WAL 落盘**。strict 是锁内 fsync，pipelined 是本事务的 WAL 票据落盘。
   - 结论经 `nest.AfterCommit` 交给这次运行。Nest 请求返回后，消费者把结果发到命令所属分区的 `in.res`，MsgID 是 `res.<回执里的 CommandID>`。**PubAck 之后才 ack 命令**。
   - 过期未执行直接 ack，计 `saga.step.expired_unexecuted_total`。
   - 回放时即使命令已过期，也照样发回执里的成功。过期投递会重发成功。
   - 这类 handler 的 `durability` 必须是 `strict` 或 `pipelined`。async 不满足“落盘后才发”，生成器解析时拒绝，运行期 `saga.MustRegisterNativeStepHandler` 再拒绝一次。推荐 `pipelined`，见下面“原生步骤的提交方式”。
   - 截止检查在事务开始时做，WAL 落盘可能晚于截止。这种情况只能由迟到成功的补偿处理（第 6 条）。

4. **步骤体返回错误表示结果未知**，Nest 提交可能已经发生。
   - 消费者 nak 退避重投。重投时 `Begin` 读到回执就回放。没有租约、操作状态文档或投影里的 fence。
   - 业务拒绝也走 `Complete(false, reason)`：只提交拒绝回执，协调器随即补偿。补偿被拒时进入 `ManualRequired`。
   - 回执保留 `saga.receipt_retention`（缺省 168h）。`Complete` 在同一事务里顺手剪掉至多 16 条过期回执。Mongo 步骤的回执由 TTL 删除。
   - 保留期必须盖住同一操作的所有尝试。`Engine.Register` 和配置检查（`Init`、`--check-config`、doctor）按补齐后的每步预算要求 `receipt_retention ≥ 2 × 重试窗口`，不满足就拒绝。重试窗口 = 超时 × 次数 + 退避上限 × (次数 − 1)，由 `saga.CheckReceiptRetention` 计算。
   - 这个检查按计划时间算，实际延迟超出计划时的后果见文末“限制”。参与方进程按自己的 `saga.receipt_retention` 剪回执，各进程要配同一个值。

5. **协调器接收结果的统一规则**。判定只在 `judgeCompletion` 一处，行为回归测试在 `framework/saga/completion_test.go`。
   - **成功是操作的结论**。只要这个操作开过、还没有带结果关闭，就接收：记录还停在这个操作上，接收为它的结果；记录已离开（放弃关闭），补偿这一步（第 6 条）；已带结果关闭，算重复。
   - **拒绝是本代际这个操作的结论，可重试失败是一次尝试的结论**，两者只在协调器正等着时接收。
   - completion 的代际从 `CommandID` 解析：第 0 代是 `<key>:<attempt>`，第 N 代是 `<key>:rN:<attempt>`，和 `Record.Incarnation` 比较。旧一生的拒绝和失败不接收，计 `saga.completion.stale_incarnation_total`。旧一生的成功，在记录正停在这个操作上时接收为该操作的结果。
   - 同一生里较早一次尝试晚到的可重试失败不接收，计 `saga.completion.stale_attempt_total`。
   - 退避中送达的成功同样接收：操作已派发过、在重试退避时送达的成功，接收为该操作的结果。

6. **放弃之后迟到的成功**。协调器在重试用尽、saga 截止、人工 `Compensate` 或定义缺失时关闭操作，tombstone 记为“放弃关闭”。只有接收了成功才关闭的，记为“带结果关闭”。放弃关闭之后才到的成功，说明那一步已经生效，却不在 `CompletedSteps` 里。
   - **正向步骤 s：协调器补偿它**。同一条事件里记下这份成功的回执，tombstone 改为带结果关闭，记录写 `LateStep = s+1` 和 `LateData = 这份成功的 Data`。之后按记录所处的位置处理：

     | 记录此时 | 处理 |
     | --- | --- |
     | 在两个补偿之间，或已终态（`Failed` / `Compensated`） | 立即进入 `Compensating` 补偿第 s 步。**终态会被重开** |
     | 某个补偿正在等结果或在重试退避 | 不打断它。它接收结果后，先补第 s 步 |
     | `ManualRequired` | 只记下。运维 `Resume` 或 `Compensate` 时先补第 s 步 |

     补偿第 s 步的命令载荷是 `LateData`，它的结果不进入 `Data` 链。计 `saga.completion.late_after_abandon_total{phase="forward"}`，记 WARN。终态被重开另计 `saga.reopened_total`，见后文“运维观察”一节。
   - **补偿方向：只告警**。记 ERROR，计 `saga.completion.late_after_abandon_total{phase="compensate"}`，不改记录。补偿方向的放弃都停在 `ManualRequired`。运维核对该步业务数据后 `Resume`，新一生的同一补偿会回放这次成功，不会再执行。
   - **迟到成功受终态保留期约束**。终态被剪掉之后才到的成功，协调器找不到记录，只计 `saga.completion.unknown_saga_total` 并记 ERROR（点名 `saga_id`、`command_id`），不能自动补偿，要人工核对。成功送达的延迟大约是参与方重启时间加 AckWait，远小于缺省的 1h。

   同一个成功会多次送达，**按（操作，代际）只计一次**：正向由回执去重，补偿方向看 tombstone 上已告警的代际。之后的送达计入 `Duplicates`。

7. **原生步骤不能修改 Remote 实体**。`Complete` 发现当前事务带 Remote 写批次时，返回 `ErrNativeStepRemoteWrite`，事务回滚。生成器也在生成期拒绝 `remote=managed` 和 `noPersist=true` 的回执宿主实体。Remote 实体的修改放在 saga 之外、以 `IdempotencyKey` 幂等的 Remote 事务里。

8. **分工**。业务写在生效点的同一事务里时，步骤模板不用自己按 `IdempotencyKey` 做业务幂等。原生步骤的生效点是 Nest 事务，Mongo 步骤是 handler 拿到的 Mongo 事务 ctx。不在事务里的副作用不受这个保证，例如调用另一个服务（gift deliver 发邮件），仍要按 `IdempotencyKey` 幂等（mail 的 `RequestID`）。

### 按 sid 路由步骤

有的步骤只能在某个 sid 上执行，因为它改的是绑定在那个 sid 上的实体，例如 demo 赠礼的扣款和退款、公会 saga 的玩家步骤。把它声明为**路由步骤**，命令就直接投给属主 sid，不再由同一服务的全部进程争抢一个共享 durable。

#### 声明

- 在定义里写 `Step.Routed = true`。`roost add saga ... -routed <step>` 会生成它。正向和补偿共用这一个声明。
- 有路由步骤的定义，启动时必须带 `StartRequest.Route`。按 sid 路由用 `saga.SidRoute(属主 sid)`。生成的 `EmitStart` / `Start` 因此多一个 `route` 参数。
- 没有 Route 的启动被拒绝，返回 `ErrInvalidRecord`，分区计 `saga.partition.rejected_input_total{kind="start",reason="route"}`。
- Route 必须是至多 64 字节的 subject token。Route 进入启动摘要。
- **有路由步骤的 saga 还必须带截止**（`StartRequest.DeadlineAt`），缺了返回 `ErrInvalidRecord`。`Resume` 可以改截止，不能清掉。原因是退回不消耗尝试次数，截止是正向唯一的时间上限。

#### 投递

协调器派发路由步骤时，把这笔 saga 当前的 `Record.Route` 写进 `Command.Route`，命令事件发在 `<prefix>.<k>.ev.to.<route>.<topic>`。

这个 subject 仍在分区的 `<prefix>.<k>.>` 里，**流的 subjects 不变**。不路由的步骤照旧发 `ev.cmd.<topic>`。

#### 消费

参与方用 `kitsaga.WithSidRoute()` 登记，框架层对应 `StepConsumerConfig.Route`。

- durable 名是 `<group>-<step>-<sid>`，过滤 `<prefix>.*.ev.to.<sid>.<topic>`。只有这个 sid 的进程绑定它，别的进程收不到。
- **JetStream 资源**：每条 saga 流上，每个路由步骤的每个方向，durable 数从 1 个变成“部署的 sid 数”。demo 里赠礼 2 个方向加公会玩家步骤 6 个方向，就是每条流上每个 sid 8 个路由 durable。不路由的步骤仍各 1 个。
- 同一进程里有协调器时，`Steps.Start` 用 `Engine.RoutedTopic` 核对定义和消费者的路由设置是否一致，不一致就拒绝启动。一边路由一边不路由，命令永远到不了。协调器在别的进程时，靠两边用同一份生成的定义保证一致。
- 本进程没有 sid 时拒绝启动。

#### 属主核对

路由不能防止出现第二个写者。属主进程收到步骤后，`WithAdmit` 仍要核对“这个实体此刻是不是本进程的”。`StepConsumerConfig.Admit` 的结论有三种：

| 结论 | 怎么返回 | 行为 |
| --- | --- | --- |
| 退回发送端 | `saga.BounceStep(route, reason)` | 不执行、零写入，判定在步骤体和实体加载之前。把一份退回结果发回命令所属分区（`Completion.Bounced`，可重试失败，`Route` 带新地址，空表示照原地址），PubAck 之后 ack。计 `saga.step.bounced_total{consumer}` |
| 拒收 | `saga.RejectStep(reason)` | 命令永远不能执行，例如载荷里没有路由需要的 sid。发回不可重试失败：正向随即补偿，补偿方向进入 `ManualRequired`。记 ERROR，计 `saga.step.rejected_total{consumer}` |
| 暂时不能执行 | 其他错误，例如实体副本正在卸载 | nak，按退避重投给**同一个** durable，也就是同一个 sid |

退回的细节：

- **退回不算重试**。协调器按退回次数退避（`BackoffMin`～`BackoffMax`）后重派同一步，有新地址就改 `Record.Route`，不消耗 `MaxAttempts`。
- 退回的那次仍占一个 `Attempt`：下一次派发换新的 CommandID，命令和结果的 MsgID 都由它派生。另记 `Record.Bounces`，有效尝试数是 `Attempt - Bounces`。
- 时间上限是 saga 截止。正向的下一次派发不晚于截止，截止一到照常补偿。补偿方向没有截止，退回的补偿会一直等到属主收下。没有截止的 saga，正向也会一直等，按 `BackoffMax` 间隔重派。
- 两种典型用法：实体已不绑定本 sid 时退回并给出最新绑定；实体正在换服时退回但不给地址，换服完成前照原地址重派，完成后旧 sid 退回时给出新 sid。
- 退回不用 nak。路由 durable 只有本 sid 绑定，nak 只会投回自己。

旧格式载荷不做兼容和迁移，按拒收处理。

#### 属主停机

命令留在属主的 durable 上，处于未确认状态，别的 sid 拿不到。协调器照常按 `Timeout` 判超时，派下一次尝试到同一地址，尝试用尽就补偿。

属主恢复后，积压的各次尝试依次投给它。同一操作至多生效一次（靠回执），回放结果的 `CommandID` 是生效的那一次。协调器按回执摘要去重，按契约第 5 条接收迟到的成功。

#### 重复投递

JetStream 重投和协调器的新尝试都只到属主，沿用回执去重：原生步骤用实体里的回执，Mongo 步骤用收件箱。结果的 MsgID 是 `res.<CommandID>`。

同一条命令被退回两次，两份结果相同，算重复。换服完成前后退回的地址不同时，第二份按身份冲突被分区跳过（`saga.partition.rejected_input_total{reason="identity"}`）。这无害，协调器已经按第一份推进。

#### 路由的限制

一笔 saga 只有一个路由地址（`Record.Route`），全部路由步骤都投给同一个 sid。改两个不同 sid 上实体的 saga（例如两个玩家之间的交易）需要按步骤给地址，目前没有实现。

换服中的状态由业务提供。game-demo 的玩家是静态绑定，没有单个玩家换服。整服搬机器时 sid 不变，命令在 durable 上等新进程，见[玩家换服](PLAYER-MIGRATION.md)。所以 demo 的退回只用于“载荷里的 sid 与本服不符”。

### 原生步骤的提交方式

原生步骤推荐用 `durability=pipelined`。框架会配好 Nest 的 pipelined 白名单和异步完成。`strict` 仍然可以显式选择。

#### 为什么推荐 pipelined

原生步骤跑在参与方 Nest 的 short 池上。

- `strict` 在锁内等所在组提交的 fsync，worker 整段被占住。生产缺省的 short 池只有 GOMAXPROCS 个 worker，步骤一多，同进程其他实体的消息就要排队。
- `pipelined` 在 WAL 记录入队后就放开实体锁。异步完成把“等落盘 → AfterCommit → 回复”交给完成池，worker 立即去处理下一条。

结论仍然在本事务的 WAL 票据落盘之后才交给消费者，契约第 3 条不变。

本机 c128、正确性门槛全部为 0 时的对比：

| 配置 | saga/s | short 池忙占比 | 其他实体等 worker |
| --- | --- | --- | --- |
| strict，short=4（生产缺省） | 242 | 100% | 105ms |
| pipelined + `NestOptionWithPipelinedAsyncCompletion`，short=4 | 1350–1379 | 6–8% | 约 70µs |

#### 对其他 handler 的影响

其他 handler 不受影响。它们照旧按自己的声明提交，不写时是 async。Nest 的 short、long、io 池缺省不变，也没有专门的 saga 池。

框架里目前只有 saga 原生步骤用 pipelined。心跳不支持 pipelined，`heartbeat.WithDurability(nest.DurabilityPipelined)` 在登记时被拒绝。

其他 handler 仍可以自己声明 pipelined。它们不会自动得到异步完成，仍是第一阶段：派发 worker 等票据，AfterCommit 在派发 goroutine 上、回复之前执行。业务 handler 要异步完成，自己在 `HandlerMeta` 声明 `AsyncCompletion`（标记写 `completion=async`），不进框架的名单。

业务模块 alliance 就有这种第一阶段 pipelined handler：联盟服务一侧被 saga 步骤经 RPC 调到、结论要先持久再交给协调器的写，包括建盟、捐赠、守卫预约、领奖与撤销领奖。联盟实体是 Remote 托管，这些写实际走 strict 路径。模块的持久级别约定见 [modules 说明](../../modules/README.md)里“必须遵守的约定”下的“持久级别”。

工程写了 `nest.pipelined.allowlist` 时，要把这些 handler 也列进去。框架只自动补原生步骤。

#### 框架怎么配

项目不用手写配置。

- 生成的注册函数对原生步骤 handler 调用 `saga.MustRegisterNativeStepHandler`，而不是 `nest.MustRegisterHandlerWithMeta`。它除了登记到 Nest，还记下这是原生步骤、声明了什么 durability（`saga.PipelinedNativeStepHandlers`）。
- `roost add saga -native` 生成的 handler 标记是 `//roost:nest rollback=undo durability=pipelined`。
- `wiring/dataengine` 的 Init 按声明 pipelined 的原生步骤得出 Nest 的 pipelined 设置，这条规则只在这里执行：
  - `nest.pipelined.allowlist` 写了名单时，把这些 handler 补进去。没写时（空表示全部允许）不动，因为补名字会把“全部允许”收窄，改变别的 handler。
  - 异步完成的名单就是这些原生步骤（`NestOptionWithPipelinedAsyncCompletion(workers, queueCap, handlers...)`），没有开关配置。
  - 名单为空、也没有 handler 声明 `AsyncCompletion` 时，Nest 不建完成池。
  - 旧键 `nest.pipelined.async` 已删除。写了不生效，doctor 按未声明的键报 FAIL。
- 白名单之外的 handler 即使声明 pipelined，派发时也只会得到 `ErrPipelinedNotAllowed`，不会被悄悄放开。
- 手写装配（不经 `wiring/dataengine`）时，自己传 `nest.NestOptionWithPipelinedAllowlist` 和 `NestOptionWithPipelinedAsyncCompletion(workers, queueCap, saga.PipelinedNativeStepHandlers()...)`。

#### 异步完成按 handler 生效

Nest 在注册或引擎构造时，把名单和 `HandlerMeta.AsyncCompletion` 解析成每个 handler 的标志。只有被点名或自己声明了 `AsyncCompletion` 的 pipelined 事务交给完成泵。

其余 pipelined handler 在派发 worker 上等票据，只在同实体的完成链上排队，保持和异步完成事务之间的 LSN 序。细节见 [Nest Pipelined Commit](NEST_PIPELINED_COMMIT.md) 的“Phase 2 实现（异步完成）”一节。

strict、async、memory 走 `commitDurable` 或内存路径。实体上有在途的原生步骤异步完成时，它们在解锁后、AfterCommit 和回复之前等它完成，保证同一实体上每笔事务对外可见的效果按提交序出现。代价是这段时间里该实体的普通请求最多多等一次组提交，并占一个 short 池 worker。

#### 观察 short 池和完成池

| 观察点 | 含义 |
| --- | --- |
| 参与方 short 通道的 `NestMgr.Stats()`（`DispatchLaneStats`） | `WaitingForWorker` 长期大于 0、`Running` 贴着 worker 数，说明 short 池被占满，这是 strict 原生步骤的典型症状。压测结果里的 `short_busy_fraction` / `short_worker_wait_mean_us` 是同一组数 |
| `nest.pipelined.async_total{result="degraded"}` | 完成队列满，这笔事务降级为在派发 worker 上等 WAL。结论不变，只是又占住 worker。持续增长就调大队列 |
| `nest.pipelined.async_total{result="indeterminate"}` | WAL 结果未知，引擎随之 fence |
| `nest.pipelined.async_total{result="completion_failed"}` | 落盘后的回调失败 |
| `nest.pipelined.durable_wait{handler}` | 等落盘的时长 |

完成池的配置：

| 配置键 | 0 时取的缺省 | 生成的配置 |
| --- | --- | --- |
| `nest.pipelined.async_queue_capacity` | 8192 | 4096 |
| `nest.pipelined.async_workers` | 4 | 8 |

进程里没有使用异步完成的 handler 时不建完成池，这两项不起作用。

### Mongo 步骤

`MongoStepInbox.Handle` 在一个 Mongo 事务（`WithTransaction`，由驱动重试）里处理一次投递：

1. 读这个操作的回执文档（`_id = IdempotencyKey`）。
2. 有成功回执（任何代际）或本代际的拒绝：回放，不执行。
3. 有本次尝试自己的可重试失败：回放。
4. 已过截止：过期未执行。
5. 否则执行 handler（传入事务 ctx），再写回执。写前再查一次截止。回执是条件 upsert：文档不存在，或已有的是更旧代际的拒绝、别的尝试的可重试失败。
6. 条件不满足或已过截止：中止事务，业务写回滚。重跑时回放或过期。

同一操作的两次尝试并发写同一个回执文档时，Mongo 写冲突让后者整体重跑，读到前者的回执后回放。

- 集合在 saga 库（`saga.database`）里，名字是 `_<group>_step_inbox`（`wiring/saga` 的 `Steps`）。TTL 索引按 `expires_at = at + saga.receipt_retention` 删除。
- 可重试失败也写回执。它只对写它的那次尝试回放，不挡同一操作的下一次尝试。协调器对同一 CommandID 只接受一种结论，不留回执的话，同一尝试的重投可能交出另一个结论。
- 业务写必须用 handler 拿到的事务 ctx 写进这笔事务，才在契约内。事务外的副作用（如发邮件）要按 `IdempotencyKey` 幂等，因为被回滚的尝试可能已经发出了调用。
- `StepConsumerConfig.MongoWorkers` 控制并发，缺省 1，串行。调大后业务 handler 必须允许不同命令并发执行。

## 准入

准入按参与方的投影积压决定是否接纳新的 saga。

### 信号

有原生步骤的进程（`Steps.Start`）每隔 `saga.admission.signal_interval`（200ms）把本进程 DataEngine 投影器的 WAL 未投影记录数写进 `<STREAM>_LOAD` 桶的 `part.<group>.<sid>` 键。

- `Steps.Drain` 时删除自己的键，优雅下线不算停更。
- 桶的 MaxAge 和 LimitMarkerTTL 都是 30s。崩溃进程的键过期时，协调器能看到删除，不再计入。
- Mongo 步骤没有投影积压，不发布信号。

### 判定

每个协调器进程一份判定，全部分区共用。

- 积压取全部参与方未投影记录数的最大值。
- 积压 `≥ high_records`（5000）时关闭，关闭后 `≤ low_records`（2500）才重开。
- 某个参与方的信号按本机时钟超过 `stale_after`（2s）没更新，关闭（`backpressure_stale_signal`）。
- **初始化时是关闭的**：watch 的初始快照读完之前关闭（`backpressure_not_ready`）。

### 作用范围

准入只作用于新启动。

- 所有者处理 `in.start` 时判一次，这是权威判定。关闭时判定为 rejected，见 API 一节的 `ErrBackpressure`。
- 在途推进、重试、补偿、`Resume` 都不受影响。
- 所有者把状态写进同一个桶的 `admit` 键。`StartSaga` 和启动中继先看 3s 内的提示，关闭时不写意图，直接返回 `ErrBackpressure`。

### 硬上限

硬上限是 `dataengine.projection.max_unacked_records`。本进程有 DataEngine 且准入开启时，它必须 > 0 且 ≥ 4 × `high_records`，配置检查会强制。生成的配置写 20000。

到上限时，DataEngine 在 WAL 准入前拒绝，Nest 回滚、命令 nak，协调器按步骤预算重试。

### 推荐配置和调参

有原生步骤的部署要开准入：`saga.admission.enabled: true`。缺省和生成的配置都是开的。

准入把持续负载压在参与方投影速率以内。参与方投影器大约 1.5～1.8k 条/s。关掉准入时，c128 的接纳约 4k 条/s，积压一直涨，停止加压后追平要 45.9s（@strict64 是 39.8s），超过 30s 的目标。数据见[云 Mongo 复核](../performance/SAGA-CLOUD-C128-REPRO-20261029.md)。

关准入只用来测原始接纳能力，对应 `scripts/perf/saga-js-scan.sh` 的 `@noadmission` 诊断档。压测的原生档缺省按推荐配置开准入，并要求 30s 内追平。

高水位 = 投影器持续速率 × 允许的追平时间（目标 30s）。缺省 5000 在投影约 1.5k 条/s 时大约 3～4s 追平。阈值要按部署调整。

## 失败语义

| 情况 | 结果 |
| --- | --- |
| `Success=true` | 进入下一步 |
| `Success=false, Retryable=true` | 指数退避后重试 |
| `Success=false, Retryable=false` | 立即开始补偿 |
| 补偿持续失败 | 进入 `ManualRequired`。它常驻内存，不受终态保留期剪枝 |
| 放弃之后才到的正向成功 | 自动补偿那一步，`Failed` / `Compensated` 会被重开回 `Compensating`（契约第 6 条） |

### 人工处理

- `Resume(ResumeRequest)`：故障修复后继续失败或补偿流程，总是开新一生（`Incarnation+1`）。原 deadline 已过期时，必须显式提供一个未来的新 deadline，或设置 `ClearDeadline`。
- `Compensate`：只在没有 in-flight 步骤时允许人工发起补偿。
  - **`Completed` 的 saga 不能再 `Compensate`**，返回 `ErrSagaCompleted`，记录不动。
  - `Compensated` 的 saga 幂等返回原记录。
  - 在补偿方向停下的 `ManualRequired` 上调用时，和 `Resume` 一样进入新一生。**补偿方向的 `ManualRequired` 修好原因后，正确做法是 `Resume`**。
- 回执保留期守卫：记录最后一次更新早于 `now − saga.receipt_retention + 最长步骤窗口` 时，`Resume` 和补偿方向的 `Compensate` 返回 `ErrReceiptsExpired`。这时重新执行的操作可能已经没有参与方回执，会再生效一次。超过一周的人工 Resume，运维要先核对业务数据，再走业务冲正。

运维面用 `Engine.List` 按 `ManualRequired` / `Failed` 查询（单次最多 1000 条），再用 `Get` 查看错误和步骤，修复外部原因后 `Resume`。

### 等待和定时

等待不占用 goroutine。每个分区一个哈希时间轮，槽宽 `saga.tick`（5ms），1024 个槽。

- 时间轮里的条目只表示“到时看一眼”。状态机按记录当前的 `NextRunAt` / `DeadlineAt` 判定，陈旧条目不改状态。
- 墙钟回拨时扫当前槽。
- 同一轮先处理输入，再处理到期。已经在输入里的结果，先于同一轮的超时被接收。

### 故障与恢复

| 故障 | 行为 |
| --- | --- |
| 协调器 kill -9 | 已 PubAck 的事件在流里，内存丢失。同 sid 进程重启（单实例锁等旧锁过期）→ 快照 + 尾巴重放 → 服务。重启之前分区停顿 |
| 旧协调器还活着（SIGSTOP 后恢复、新旧重叠） | 下一次发布被期望序号拒绝 → `ErrPartitionFenced` → fail-stop |
| 参与方 kill -9 | 已确认（strict / pipelined 落盘之后）的提交在 WAL 里。重启先把 WAL 排空进 Mongo 再加载，回执随实体恢复。未 ack 的命令重投 → `Begin` 回放 |
| 参与方长时间停机 | 协调器每个步骤超时派一次新尝试。回来后每条积压命令经 Nest 跑一次 `Begin`（回放或过期 ack）。实测 300 笔、停 60s，约 1～3s 排空 |
| 发布结果未知 | 用同一 MsgID 重发判定，超过预算 fail-stop |
| 快照写冲突 | fail-stop |
| 快照不兼容 | 分区不启动 |
| 清理守卫卡住 | 不清理，告警。流满了拒绝新写 → fail-stop |

### 进程被强杀后遗留的 Mongo 事务

被 kill -9 的参与方留下的 DataEngine 投影事务和 Mongo 步骤事务，在服务端保持打开、持有锁，直到 `transactionLifetimeLimitSeconds`（服务端参数，缺省 60s）才被回收。这期间重启后的 WAL 排空写同一文档会一直 `WriteConflict`，该参与方不能服务，在途步骤在消耗重试预算。

**部署要求：把服务端的 `transactionLifetimeLimitSeconds` 设为 20**。两种设法：

```js
db.adminCommand({setParameter: 1, transactionLifetimeLimitSeconds: 20})
```

```bash
mongod --setParameter transactionLifetimeLimitSeconds=20
```

框架自己的事务受 `mongo.transaction_timeout` 约束，单次远短于 20s。业务里如果有单次超过 20s 的 Mongo 事务，按它调大这个参数，同时调大受影响步骤的预算。

服务端每隔半个参数值扫一次过期事务，所以遗留事务最晚在 1.5 倍参数值时回收。参数是 20s 时，最晚 30s。

参与方启动时只读探测这个参数（`Steps.Start`，`getParameter`）：

- 参数长于缺省步骤预算窗口时，WARN 一次并计 `saga.step.mongo_txn_lifetime_exceeds_budget`。窗口是 `saga.step_defaults` 补齐框架缺省后的 MaxAttempts × Timeout 加退避，框架缺省下是 26.5s。
- 托管库不让读这个参数时，只记一条“未探测”的 INFO。
- 探针从不拒绝启动，这个参数归部署管。

DataEngine 启动排空撞上写冲突时，在 `dataengine.startup_timeout`（**缺省 60s**）内重试：

1. 驱动在一次事务里重跑，直到 `mongo.transaction_timeout`。
2. 之后 Runtime 退避再排空，计 `dataengine.startup_drain_retry_total`。
3. 期限到了才启动失败，进程退出，由部署重启。

参数为 20s 时最坏回收时刻是 30s，60s 的期限在此之上留了 30s 余量。生成的部署启动等待按这个期限计算，包括 install.sh 的 `HEALTH_ATTEMPTS` 和 compose 的 `start_period`。调大参数或期限时，同步调大部署侧的启动等待。

直接装配、没有给期限的调用方，排空重试的上限是 2 分钟。

## 运维观察

协调器的计数都在 `Engine.Stats()` 里，saga Mod 的健康检查消息会列出其中一部分。指标标签只有 saga 类型、方向、原状态和原因，基数很低。完整的指标清单见 [OBSERVABILITY](OBSERVABILITY.md) 的 Saga 小节。

| 指标 | `Stats()` 字段 | 含义 | 要不要处理 |
| --- | --- | --- | --- |
| `saga.reopened_total{saga_type,from_status,reason}` | `Reopened` | saga 被**重开**，见下一节 | 不是故障，说明记录被改过 |
| `saga.completion.late_after_abandon_total{saga_type,phase}` | `LateAfterAbandon` | 协调器放弃之后才到的成功，每个（操作，代际）计一次 | `phase="forward"` 已自动补偿，记 WARN；`phase="compensate"` 要运维核对，记 ERROR |
| `saga.completion.unknown_saga_total` | `UnknownSaga` | 结果对应的 saga 已过终态保留期，被剪掉了 | **非零要人核对** |
| `saga.completion.stale_attempt_total{saga_type,phase}` | `StaleAttempt` | 同一生里较早一次尝试的可重试失败晚到，被忽略 | 正常现象 |
| `saga.completion.stale_incarnation_total{saga_type,phase}` | `StaleIncarnation` | `Resume` 之后旧一生的拒绝或失败晚到，被忽略 | 正常现象 |
| `saga.partition.fail_stop_total{reason}` | `FailStops` | 分区 fail-stop，`reason` 是 `fenced` / `publish_unknown` / `rejected` / `error` | **非零就要查**，进程会随之停下 |

`Completed`、`Compensated`、`Failed`、`ManualRequired` 按“到达终态的次数”计数。一笔 saga 被重开、补偿完再次到达终态时，会再计一次。

### saga 重开

正向步骤在协调器放弃它之后才送达成功时，saga 会被重开，见[原生步骤执行契约](#原生步骤执行契约)第 6 条。协调器把 saga 带回补偿，只补偿这一步。补偿结束后回到 `Compensated`；补偿失败则停在 `ManualRequired`。

每次重开计一次 `saga.reopened_total`，写一条 WARN。`reason` 和 `from_status` 的取值：

| `reason` | `from_status` | 场景 |
| --- | --- | --- |
| `late_success` | `failed` / `compensated` | 已结束的 saga 收到迟到的正向成功，立即重开为 `Compensating`，补偿这一步 |
| `resume` / `compensate` | `manual_required` | `ManualRequired` 期间收到的迟到成功只记在 `LateStep` 里，不自动处理；运维执行 `Resume` / `Compensate` 时先补这一步 |

以下情况不算重开：

- 迟到成功到达时 saga 还在补偿中、没到终态。这时只计 `late_after_abandon_total{phase="forward"}`。
- 没有迟到步骤的普通 `Resume`。

重开会写两条 WARN 日志：

| 日志 | 字段 |
| --- | --- |
| `saga: reopened to compensate a step that took effect after the coordinator abandoned it` | `saga_id`、`saga_type`、`from_status`、`reason`、`late_step`、`status`、`version` |
| `saga: step succeeded after the coordinator abandoned it; compensating it` | 含 `command_id`、`operation` |

saga 不会把终态推送给业务。`WaitTerminal` 只在进程内等一次。按终态做业务的一方要用 `Get` / `List` 读记录，所以要知道 `Failed` / `Compensated` 之后还可能变：

1. 读到终态时记下 `Record.Version`。之后 `Get` 返回更大的 `Version`，就说明记录被改过（重开或运维 `Resume`），按新状态重新处理。
2. 重开期间记录是 `Status=Compensating`、`LateStep>0`，正在补的是 `Step == LateStep-1`。`ManualRequired` 且 `LateStep>0` 表示有一步要等运维 `Resume` 时补偿。
3. 重开不改变业务结论。`Failed` 被重开后最终是 `Compensated`，`Compensated` 被重开后仍回到 `Compensated`。按终态做的业务动作按 saga id 做幂等就够了。

## 用 Saga 做跨服交易

Saga 的目标用途是跨服交易：跨多个独立事务域的扣款、资源预留、交付和失败补偿。

一次请求被接纳和整笔交易完成是两个时刻。客户端收到已接纳的交易号后显示“处理中”，再通过业务状态查询或结果通知确认结果。启动成功、请求超时、客户端断线都说明不了交易成败。Nest handler 不要持有 Entity 锁去等整笔 Saga 完成。

### 容量

正式实现在 macOS 单机上测过：三节点 JetStream R3，原生步骤 pipelined 加 Nest 异步完成，参与方 Nest short 池 4 个 worker。原生正向 128 并发约 1050 笔/秒，见[验收报告](../performance/SAGA-JETSTREAM-AUTHORITY-20261029.md)。

压测里参与方走框架层正式路径，账户 DAO 是同形手写的。`wiring/saga` 的 `Steps` 胶水不在压测路径上。

### 交易设计要求

- 同一笔交易用稳定的 BusinessKey 和一致的启动意图。遇到 `ErrBackpressure`、`ErrStartUnconfirmed` 或超时，先重查或用同一请求重试，不要换新键再扣一次款。
- 先预留余额或物品，再确认消耗或释放。框架不提供跨服瞬时原子可见，也不会自动推导退款公式。补偿要符合业务账本和并发变更规则。
- 本服已加载的玩家 Entity 走原生 Nest 步骤。只有独立的 Mongo 事务域才用 Mongo 步骤，事务内的写入必须用传入的 ctx。
- 框架只对同一操作去重，不会自动隔离不同交易对同一余额的竞争。预留和余额校验必须在权威事务内完成。热点玩家和公共库存要单独验收。
- 步骤的 Timeout、MaxAttempts 和 JetStream MaxDeliver 都有上限，恢复预算是有限的。`ManualRequired` 必须告警、可查询，并进入人工核对。

### 监控与上线验收

分别监控这些量：

- 接纳率：`AdmissionState`、`saga.start.rejected_total`
- 正向成功率
- 补偿、失败、人工状态的数量
- 端到端 P99
- 最老的未完成交易
- 分区 fail-stop 与清理阻塞

上线前在目标跨机拓扑上，用真实交易步骤和真实热点分布验证：正常负载与补偿负载、长尾、积压恢复，以及故障切换（协调器或参与方 kill -9、NATS leader 切换）。

## 部署与升级

### 部署要求

| 组件 | 要求 |
| --- | --- |
| NATS | ≥ 2.12.1，JetStream 文件存储，saga 流 R3（`saga.replicas: 3`） |
| Mongo | 副本集（Mongo 步骤和 DataEngine 投影要用事务），`transactionLifetimeLimitSeconds=20` |
| 协调器进程 | `singleton.enabled=true` |
| 冷副本（`saga.cold_copy.enabled`，开启时） | 协调器进程有 Mongo Mod，Mongo 可写。投影跑在协调器进程里。Mongo 和协调器同盘时会争用磁盘，冷副本用的 Mongo 不要和 NATS 数据盘共用 |

步骤消费者是每条 saga 流上的同名 durable，名字是 `<group>-<step>`。路由步骤每个 sid 一个，名字是 `<group>-<step>-<sid>`。

参与方和协调器必须用同一份 `saga.subject_prefix`、`saga.stream`、`saga.partitions`、`saga.stream_groups`。参与方用 `kitsaga.ParticipantSettings` 读取这些配置。

### 下线步骤和关闭冷副本

下线一个步骤时，要删掉它在每条流上的 durable，否则清理会被它挡住。关闭冷副本时同样要删掉每条流上的 `<stream>_G<g>-cold-copy`。原因见[日志清理](#日志清理)和[关掉冷副本](#关掉冷副本)。

### 升级 saga 数据格式

当前线上消息格式是 `WireVersion=4`。格式和存储都不兼容旧版本，旧数据不迁移。升级步骤：

1. 在旧版本上让全部 saga 到达终态，`List` 查非终态为 0。
2. 停掉旧的协调器进程和步骤进程，排空参与方 WAL。
3. 删除旧 saga 流、快照桶和准入桶，以及下面列出的旧数据。
4. 启动新版本，它会建新流、新桶。

旧版本留下的这些 saga 数据都不迁移，升级时一并删除：

- Redis 权威用的 Redis 键前缀
- Mongo 冷副本的 `_sagas`、`_saga_completions`、`_saga_operations`
- `_dataengine_step_operations`
- Mongo 步骤的 `_operations` 和按 CommandID 的回执

不清空就升级时，旧事件和快照解码失败，分区不启动；旧格式的启动 effect 会被中继拒收。`WireVersion 1` 的信封一律拒绝。

| 从哪个格式升级 | 格式变化 | 额外要处理的旧数据 |
| --- | --- | --- |
| 2 → 3 | 记录加 `Lifecycle`，操作键改为 `<saga>:<生命周期>:<phase>:<step>` | 参与方实体和 Mongo 收件箱里旧键形状的回执不会再被读到，按保留期剪掉即可 |
| 3 → 4 | 路由步骤：记录、命令、启动意图、退回结果多了 `Route`，摘要包含 Route，路由命令改发 `ev.to.<route>.<topic>` | 协调器和步骤进程都要停，旧进程订阅的共享 durable 收不到新的路由命令；改成路由的步骤留下的旧共享 durable（`<group>-<step>`）要删掉，否则挡住清理 |


## 限制

### 协调器与分区

- 一个协调器进程挂掉后，它的分区会停到它重启为止，没有租约和自动接管。要尽快拉起这个进程。
- `saga.partitions` 和 `saga.stream_groups` 不能在线修改。要先让全部 saga 到终态、停掉全部协调器、删掉流和桶。
- 两种服务类型的同号进程都装 saga Mod 时会互相隔离、反复 fail-stop，启动期查不出来。部署时让装 saga Mod 的服务类型之间 sid 不重叠。
- 一条流选主期间（5～7s）它上面的分区不推进，步骤可能因此多一次重试。正确性不受影响，但延迟预期要把这段停顿算进去。
- 快照校验不过时分区不启动，也不会从头重放。要按 `ErrSnapshotIncompatible` 的报错排查快照和布局。
- 终态记录占协调器内存，配置检查不会替你算。按“保留期内终态笔数 × 单笔记录大小”估算，并调整 `saga.terminal_retention`。

### 日志清理与冷副本

- 下线的步骤或关掉的冷副本留下的 durable 会一直挡住日志清理，流最终写满、协调器 fail-stop。要由运维在每条流上删掉这些 durable。
- 没在查询中回答的 durable 按 floor 0 处理，这一轮不清理。网络分区里已被罢免、还没察觉的旧流 leader 可能短暂回答旧状态，清理守卫不防这种情况。
- 开着冷副本时 Mongo 写不进会让清理停住、流最终写满。开冷副本就要保证 Mongo 可写。
- 冷副本 durable 是 R1，所在节点回不来时清理会一直停住。确认节点回不来后用 `nats consumer rm` 删掉它，框架不会自动删。
- 开启冷副本之前已经被清理掉的终态不会进冷副本。冷副本文档也不会过期，需要时由运维按 `updated_at` 清理。
- 带冷副本的 `List` 可能返回少于 `Limit` 条。用 `UpdatedBefore` 缩小范围再查。
- 冷副本的 Mongo 和协调器同盘时会争用磁盘。冷副本的 Mongo 不要和 NATS 数据盘共用。

### 启动与业务键

- 收到 `ErrBackpressure` 后，saga 仍可能在所有者崩溃重放后被建立。重试时用同一请求，不要换意图复用同一业务键。
- 同一业务键在终态保留期（`saga.terminal_retention`）过后可以再开一笔。业务需要永远唯一时，自己在业务数据里记下用过的键。
- 框架没有终态通知的默认实现。需要通知客户端时由业务自己做。

### 步骤执行与回执

- 回执保护按计划时间计算。协调器停机、分区或参与方积压超过 `receipt_retention − 重试窗口` 之后才到的同一操作的尝试不再受回执保护，可能再生效一次。各参与方进程要配同一个 `saga.receipt_retention`。
- 记录最后一次更新早于回执保留期减最长步骤窗口时，`Resume` 和补偿方向的 `Compensate` 返回 `ErrReceiptsExpired`。超过一周的人工恢复要先核对业务数据，再走业务冲正。
- 原生步骤的截止检查在事务开始时做，WAL 落盘可能晚于截止。这种情况由迟到成功的补偿兜底。
- 原生步骤不能修改 Remote 实体，`Complete` 会返回 `ErrNativeStepRemoteWrite`。Remote 修改放在 saga 之外、以 `IdempotencyKey` 幂等的 Remote 事务里。
- 不在生效点事务里的副作用（调用其他服务、发邮件）不受至多一次的保证。要按 `IdempotencyKey` 自己做幂等。
- 被 kill -9 的参与方留下的 Mongo 事务会持锁到服务端回收，期间该参与方无法服务。部署时把 `transactionLifetimeLimitSeconds` 设为 20。

### 迟到的结果

- 终态被剪掉之后才到的迟到成功无法自动补偿，只计 `saga.completion.unknown_saga_total` 并记 ERROR。非零时要人工核对业务数据。
- 补偿方向放弃之后才到的成功，协调器无法自己处理，只计 `late_after_abandon_total{phase="compensate"}` 并记 ERROR，记录停在 `ManualRequired`。要运维核对后 `Resume`。

### 路由步骤

- 一笔 saga 只有一个路由地址，改两个不同 sid 上实体的 saga（例如两个玩家之间的交易）目前做不了。
- 路由步骤的旧格式载荷不做兼容和迁移，会被拒收。

### 跨服交易与升级

- 框架不提供跨服瞬时原子可见，也不隔离不同交易对同一余额的竞争。预留和余额校验要放在权威事务里。
- 交易容量只在 macOS 单机测过，Linux 和跨机拓扑没测过。上线前要在目标拓扑上自己压测。
- saga 数据格式升级不迁移旧数据。升级前要让全部 saga 到终态，再清空旧流、桶和集合。
