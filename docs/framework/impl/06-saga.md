# Saga 长事务：实现与维护

有些操作要多个服务分几步完成，例如先扣道具，再创建跨服活动记录。Saga 记下这些步骤，某一步失败时按业务定义执行补偿。这一页写给要改 saga 实现的人：哪些契约不能破，改并发和失败处理时要查什么，源码和测试在哪里。

第一次接入 saga，先读[设计与使用](../guide/06-saga.md)，对外契约在 [SAGA.md](../SAGA.md)。准备改代码时，先读第 2、3 节，再按第 4、5 节找源码和已有用例。测试目录用来查找，不用从头读完。

## 1. 实现边界

| 位置 | 内容 |
| --- | --- |
| `framework/saga` 协调器 | JetStream 分区事件日志、单写者、快照与清理、准入、发起方 API |
| `framework/saga` 参与方 | 原生步骤的实体内回执、Mongo 步骤收件箱、步骤消费者、准入信号 |
| `framework/saga/transition.go` | 纯状态机 |
| `wiring/saga` | 装配：saga Mod、`Steps` 步骤运行时、配置规则 |

saga 不依赖 Redis，也没有 Store Service。Mongo **冷副本**是可选的只读回落，在 `cold_copy.go`，缺省关闭。

第 4、5 节的目录是从源码和测试声明里整理的定位索引，不含 testdata。

## 2. 必须保持的契约

每条契约后面列出守住它的回归用例。改动碰到哪条，就跑哪几个。

### 2.1 步骤转换集中在纯函数里

状态怎样变，只在 [transition.go](../../../framework/saga/transition.go) 的纯函数里判定。终态由完整的步骤集合决定，判定只有 `judgeCompletion` 一处。

协调器分区只做“取输入 → 判定 → 发布 → 提交”，不另写规则。

回归用例：

- `TestTransitionRulesMatchTheRecordedRedisCoordinator`：与旧 Redis 协调器录下的 75 步金样逐步比对。
- `TestJudgeCompletionIsTheUnifiedRule`

### 2.2 单写者与期望序号

每个分区只有一个写者。`saga.coordinators` 按 sid 静态分配分区，App 的单实例锁保证一个“服务类型 + sid”只有一个进程。部署时一个 sid 只能在一种服务类型里装 saga Mod，见 [SAGA.md](../SAGA.md) 的分区归属说明。

一轮事件只做一次 fenced 发布，首条带上分区事件过滤上的期望序号。PubAck 之后才改内存、才回复、才回答查询。

失败时的处理：

| 情况 | 结果 |
| --- | --- |
| 发布被拒，且最后一条不是自己写的 | `ErrPartitionFenced` |
| 结果未知超过 `saga.publish_unknown_budget` | 经 `RuntimeFailure` 让整个进程 fail-stop |
| 流满 | 经 `RuntimeFailure` 让整个进程 fail-stop |

fail-stop 是 App 级的统一保证，模块不自己恢复。

回归用例：

- `TestRealJetStreamCoordinatorFencesAStaleWriter`
- `TestRealJetStreamCoordinatorResolvesUnknownOutcomesAndRepublishesIncompleteBatches`
- `TestRealJetStreamCoordinatorFailsStopWhenTheStreamIsFull`

### 2.3 重放与在线运行走同一套判定

重启时从快照加日志尾巴重放。快照由 KV 清单和对象正文组成，加载时校验版本、分区、布局和摘要。重放用的判定和在线运行是同一套。

快照只在分区循环外写。清理的目标是 `min(InHi+1, LastEv, durable ack floor+1)`。

回归用例：

- `TestRealJetStreamCoordinatorSnapshotPurgeAndReplayAgree`
- `TestRealJetStreamCoordinatorKill9Replays`
- `TestPurgeBoundKeepsTheLastEventTheReplayStartAndUnackedCommands`

### 2.4 每条非终态 saga 都在时间轮里

每条非终态 saga 在时间轮里都有一个条目，落在它当前的 `NextRunAt`。安装时排一次，重放时也排。缺了这个条目，这条 saga 再也不会被看一眼。

这条不变量只在测试里查，不给热路径加开销：`unitPartition.round` 每轮之后调用 `partition.checkTimers`。

到期比较必须和时间轮用同一把尺子，也就是墙钟纳秒。原因见 `partition.decide` 里的注释。

### 2.5 参与方至多执行一次

原生步骤的回执存在被修改的实体里（`StepReceipts`）。业务修改和回执是同一笔 Nest 事务，写在同一条 WAL 记录里。

- `Begin` 先查回执，再判截止。成功回执在任何代际都回放，拒绝回执只在本代际回放。
- `Complete` 写回执。

Mongo 步骤在一个 Mongo 事务里依次读回执、跑 handler、写回执。同一操作的两次并发尝试靠写冲突串行。

两种步骤都以回执为准。结果未知时 nak，重投后回放回执。

**操作键**是回执的键，格式为 `<saga ID>:<生命周期>:<方向>:<步骤>`，由 `operationKey` 生成。

- `Record.Lifecycle` 在分区新建记录时由 `newLifecycle` 随机生成，128 位。它随事件持久化，重放、快照、冷副本都原样恢复。
- 同一笔 saga 之内，重启、Resume、人工 Compensate 都不换生命周期。Resume 会换代际，`CommandID` 带上 `rN`。所以成功回执跨尝试、跨代际都能回放。
- 终态剪掉后，同一业务键再开的新一笔会换生命周期。上一笔的回执和 tombstone 对不上新一笔。上一笔迟到的结果在 `round.result` 里按“分区里没有这笔”计入 `UnknownSaga`，不进 `judgeCompletion`。

生命周期标识只由协调器产生，长度固定。启动尝试标识 `StartAttempt` 由发起方给出，长度可到 256，所以 `newStartRecord` 不沿用它。

回执保留期至少是每步 `Step.RetryWindow()` 的 `ReceiptRetentionFactor`（2）倍。检查函数是 `CheckReceiptRetention`，在两处调用：

- `Engine.Register`，在补齐步骤预算之后。
- `wiring/saga` 的 `checkStepBudgets`，Init 和 `CheckConfigAcrossMods` 都会调它。

参与方不知道操作的重试计划，所以剪枝处没有另加保护。超出计划的停顿见第 7 节。

回归用例：

- `step_receipt_test.go`，其中包括 `TestNativeStepReceiptOutlivesEveryAttemptOfTheRetryWindow`
- `TestASagaReopenedUnderTheSameBusinessKeyIsANewOperation`：剪掉后同一键的新一笔照常执行，上一笔迟到的结果不改新一笔，重启加 Resume 后仍回放。
- `TestRegisterRefusesStepsWhoseRetryWindowOutlivesTheReceipts`
- `TestReceiptRetentionMustCoverEveryStepsRetryWindow`
- `TestNativeSagaStepCommitsMutationAndReceiptAtomically`
- `TestMongoStepInboxReceiptRules`
- `TestRealMongoStepInboxSerializesConcurrentAttempts`

### 2.6 原生步骤成功的结果数据就是命令载荷

`StepReceipt` 不存 Data。`successData` 在 `Complete` 和回放时都取这一步的命令载荷。同一操作的各次尝试载荷相同，补偿命令会带上它。

载荷受 `saga.max_payload_bytes` 约束，命令发出前已经检查过，所以回执不会变大。

回归用例：`TestNativeStepSuccessCarriesItsCommandPayload`，以及 `late_success_test.go` 里三处补偿载荷断言。

### 2.7 消费者结算

步骤执行或回放之后，消费者把结果发到命令所属分区的 `in.res`，MsgID 是 `res.<生效的 CommandID>`。PubAck 之后才 ack。

| 情况 | 结算 |
| --- | --- |
| 结果已发布并收到 PubAck | ack |
| 命令过期，未执行 | 直接 ack |
| 步骤体出错 | nak |
| 结果发布失败 | nak |

在途处理数：原生步骤缺省 `min(32, MaxAckPending)`，Mongo 步骤缺省 1。

回归用例：

- `TestNativeStepConsumerPublishesToThePartitionThenAcks`
- `TestConsumerWorkersBoundExecutionAndDeferSettlement`

### 2.8 准入只拦新启动

参与方的 `LoadPublisher` 把本进程 DataEngine 的投影积压写进 LoadBucket。所有者 Watch 这些信号，带滞回，按本机时钟判断信号停更，初始化时 fail-closed。

被拒的启动返回 `ErrBackpressure`。这次 saga 没有建立，用同一请求重试即可。已经在运行的 saga 不受影响。

回归用例：

- `admission_test.go`
- `TestRealJetStreamLoadPublisherDrivesAdmission`

### 2.9 配置规则只写一次

`wiring/saga` 的配置声明（结构体加 tag）由 Init、`app.CheckConfig`、`--check-config` 和 doctor 共用。规则按“需要看到什么”分在四处：

| 位置 | 规则 |
| --- | --- |
| 声明的 tag | `saga.publish_unknown_budget` 下限 21s |
| `ValidateConfig` | 每条流 ≤ 50 个分区；`stream_groups ≤ partitions`；`saga.coordinators` 是不重复的正整数 sid；`publish_timeout` < `publish_unknown_budget`；`duplicate_window` ≥ 2 × `publish_unknown_budget`；`terminal_retention` ≤ `receipt_retention`；准入 `low_records` < `high_records`、`stale_after` ≥ 5 × `signal_interval`；`start_effect_workers` 不超过 `start_effect_max_ack_pending`；配置里写的步骤超时 < `DefaultStepAckWait`；生产环境 `saga.replicas=3`，协调器进程启用 `singleton.enabled` |
| `checkStepBudgets` | 要用到 saga 定义的规则：解析预算后每步超时 < `DefaultStepAckWait`；`receipt_retention` ≥ 2 × 每步重试窗口。Init 和 `CheckConfigAcrossMods` 都调它 |
| `CheckConfigAcrossMods` | 跨 Mod 的规则：冷副本开启时本进程要有 Mongo Mod；同一进程注册了 DataEngine 时，`saga.start_effect_*` 写了就必须与 `dataengine.effects` 一致，准入开启时 `dataengine.projection.max_unacked_records` 必须设置且 ≥ 4 × `saga.admission.high_records` |

回归用例：

- `TestSagaConfigRulesNameTheirKeys`
- `TestSagaProductionRules`
- `TestConfigCheckRequiresAProjectionCapAboveTheAdmissionWatermark`

### 2.10 冷副本不参与任何判定

读取时的回落规则：

- `Engine.Get` 和 `GetByBusinessKey` 只在所有者回答“内存里没有”时回落到 `ColdCopy.Get`。所有者不可用时仍返回 `ErrPartitionUnavailable`。
- `List` 把冷副本一页的 ID 随散播发给所有者（`queryRequest.Known`）。所有者回答其中哪些在自己内存里（`queryReply.Held`），这些 ID 不用冷副本那条。结果截到冷副本已读的最后一条，是精确前缀，最多翻 4 页。
- 启动判定的补查（`submitIntent`）和 `WaitTerminal` 用 `getOwned`，只看内存。

投影器 `ColdCopyProjector` 只在拥有分区的进程里运行：

- 每条流一个 R1 内存 durable。
- 攒批到 `batch_size` 条或等满 `max_wait`。同一 saga 只取最新的一条，比较函数是 `coldNewer`，先比 `created_at` 再比版本。
- 一批一次 BulkWrite。每条是受 `coldCopyNewer` 门控的 `$replaceWith` 管道 upsert。
- **每条投递由写它的那次 BulkWrite 逐条结算**：用推迟结算 `DeferSettle`，写成功 ack，写失败 nak。不用 AckAll。

清理守卫：冷副本开启时，`partition.purge` 把缺失的 `-cold-copy` durable 按 floor 0 计，也就是不清理。投影器每 5s 核对一次，durable 缺了就重建订阅。

回归用例：

- `TestColdCopyProjectorWritesTheNewestRecordPerSagaAndSettlesEachDelivery`
- `TestColdCopyProjectorNaksEveryDeliveryOfAFailedBatchAndRedeliveryIsIdempotent`
- `TestGetFallsBackToTheColdCopyOnlyWhenTheOwnerLacksTheRecord`
- `TestListAddsOnlyColdRecordsTheOwnersDoNotHold`
- `TestStartVerdictPollIgnoresTheColdCopy`
- `TestWaitTerminalIgnoresTheColdCopy`
- `TestColdCopyDurableGuardsThePartitionPurge`
- 真实依赖：`TestRealMongoColdCopyVersionGate`、`TestRealJetStreamColdCopyKill9Converges`、`TestRealJetStreamColdCopyKeepsUpWithoutBlockingThePurge`

### 2.11 被杀进程遗留的 Mongo 事务

进程被杀后，它的 Mongo 事务会一直持锁，直到 Mongo 的 `transactionLifetimeLimitSeconds` 才被回收。服务端每隔半个参数值扫一次，所以最晚是 1.5 倍。部署要求这个参数设为 20s。

框架在两处应对：

- 参与方 `Steps.Start` 只读探测这个参数（`probeTransactionLifetime`）。它超过缺省步骤预算窗口时打告警，不拒绝启动。
- DataEngine 启动排空在 `dataengine.startup_timeout`（缺省 60s）内退避重试，实现在 `Runtime.drainAtStartup` 和 `startupDrainContext`。调用方给了期限就只用它；没给期限时上限 2 分钟。

回归用例：

- `TestStepsProbeTheMongoTransactionLifetimeAgainstTheStepWindow`
- `TestAssemblyStartupDrainRetriesALeftoverTransactionWithinTheDeadline`
- `TestStartupDrainDeadlineFollowsTheCallerAndCapsOnlyWithoutOne`
- `TestDataEngineStartupTimeoutDefaultOutlastsALeftoverTransaction`
- 真实依赖：`TestRealMongoStartupDrainOutlastsALeftoverTransaction`

### 2.12 终态等待只认一轮生命周期

`WaitTerminal` 的流程：

1. 首次权威查询拿到记录的 Lifecycle。
2. 登记一个只接受这一轮事件的等待者。
3. 再补查一次，覆盖查询和登记之间已经到达的终态。

| 情况 | 行为 |
| --- | --- |
| 首次查询时记录不存在，或所有者暂时不可用 | 按 200ms 间隔重查 |
| 还没绑定到一轮 | 不采纳旧 follower 看到的终态 |
| 补查发现换了一轮 | 返回 `ErrLifecycleChanged`，不自动转去等新一轮 |
| 已绑定的记录消失 | 返回 `ErrNotFound` |
| 同一轮里 Resume 之后 | 按已知 Version 过滤旧终态 |
| 调用方取消 | 返回 ctx 错误，等待者总会注销 |

`WaitTerminal` 不用冷副本推断当前是哪一轮，也不按生命周期缓存终态，免得缓存无限增长。

回归用例：[terminal_lifecycle_test.go](../../../framework/saga/terminal_lifecycle_test.go)，覆盖旧轮终态先到或后到、登记间隙完成、换轮、初次不存在、查询暂不可用和取消。

## 3. 改并发、失败与恢复时的检查

改之前，沿正式调用入口确认拥有者、锁或事务的作用域、准入点和释放点。对明确拒绝、已经接纳、结果未知、持久确认这四种结局，分别写清返回什么错误、谁负责收尾。

分区状态只在分区循环的 goroutine 里读写。查询和判定回复经队列进入循环，不加锁读状态。

改公开类型、配置或线格式（`WireVersion`）时，同时更新生成器、调用方和使用篇。线格式目前不做旧版本兼容：版本号加一，解码按版本精确匹配，旧版本直接拒绝。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败。不要用 sleep 让用例碰运气通过。

| 要测的东西 | 用什么 |
| --- | --- |
| 分区判定 | `unitPartition` / `simEngine`：同步 decide + install，不真发布 |
| 真实发布、隔离、重放 | 三节点私有集群（`scripts/nats-cluster.sh test`） |

## 4. 源码目录

### saga

| 源码 | 职责（导出类型） |
| --- | --- |
| [engine.go](../../../framework/saga/engine.go) | `Options`、`DefaultOptions`、`Engine`（生命周期、发起方 API `StartSaga` / `Complete` / `Resume` / `Compensate` / `Get` / `GetByBusinessKey` / `List`、`Stats`、`FailureCause`） |
| [assembly.go](../../../framework/saga/assembly.go) | `AssemblyConfig`、`Assembly`（协调器 + 启动中继，停机时先排空中继再停协调器） |
| [inspect.go](../../../framework/saga/inspect.go) | `InspectPartitions`：离线重放全部分区，合服检查用 |
| [partition.go](../../../framework/saga/partition.go) | 分区循环：判定（`decide`）、发布与结果未知判定（`publishChunk`）、提交（`install`）、查询应答、剪枝 |
| [partition_replay.go](../../../framework/saga/partition_replay.go) | 重放、快照、清理，清理卡住时告警 |
| [transition.go](../../../framework/saga/transition.go) | 纯状态机（`judgeCompletion`、步骤转换、`completionHistory`） |
| [wheel.go](../../../framework/saga/wheel.go) | 分区时间轮 |
| [log_layout.go](../../../framework/saga/log_layout.go) | `Layout`（分区 / 流 / subject / 桶名，`Validate` 含每流 ≤ 50 分区）、`IDOf` |
| [log_wire.go](../../../framework/saga/log_wire.go) | `WireVersion` 4 的事件、输入、判定、查询、快照清单与正文的编解码与校验 |
| [query.go](../../../framework/saga/query.go) | 判定回复路由、意图追加与等判定、`Get` / `List` 的请求与所有者订阅 |
| [terminal_watch.go](../../../framework/saga/terminal_watch.go) | `WaitTerminal` 与终态观察者 |
| [admission.go](../../../framework/saga/admission.go) | `AdmissionOptions`、`AdmissionState`、`OpenLoadBucket`、`LoadPublisher` |
| [record.go](../../../framework/saga/record.go) | `Status`、`Phase`、`Step`、`StepBudget`、`StepBudgets`、`Definition`、`Record`、`Command`、`Completion`、`StartRequest`、`ResumeRequest`、`Query`、`OperationClosure` |
| [observe.go](../../../framework/saga/observe.go) | 重开、迟到补偿、旧尝试 / 旧代际 / 放弃后到达的日志与计数 |
| [step_receipt.go](../../../framework/saga/step_receipt.go) | `StepReceipt`、`StepReceipts`、`StepReceiptHost`、`StepOutcome`、`RunNativeStep`；回执编码、`Begin` / `Complete`、`successData` |
| [native_step.go](../../../framework/saga/native_step.go) | `NativeStep`、`NativeStepBody` |
| [step_consumer.go](../../../framework/saga/step_consumer.go) | `StepConsumerConfig`、`StepHandler`、`SubscribeNativeStep`、`SubscribeMongoStep`、`publishCompletion`、`decodeCommandEvent` |
| [mongo_step_inbox.go](../../../framework/saga/mongo_step_inbox.go) | `MongoStepInbox`（每个操作一个回执文档） |
| [nest.go](../../../framework/saga/nest.go) | `EmitStart`、启动 effect 编解码 |
| [nest_start_consumer.go](../../../framework/saga/nest_start_consumer.go) | `NestStartConsumerConfig`、`Starter`（启动中继：效果流 → 分区 `in.start`） |
| [cold_copy.go](../../../framework/saga/cold_copy.go) | `ColdCopySettings`、`ColdCopy`（冷副本读写、版本门 `coldCopyNewer`）、`ColdCopyProjector`（每流一个 R1 内存 durable、攒批、逐条结算、durable 丢失后重建） |
| [errors.go](../../../framework/saga/errors.go) | 对外错误（`ErrBackpressure`、`ErrStartUnconfirmed`、`ErrPartitionFenced` 等） |

### wiring/saga

| 源码 | 职责 |
| --- | --- |
| [config.go](../../../wiring/saga/config.go) | 配置声明（含 `saga.cold_copy.*`）与 `ValidateConfig`、`ownedPartitions` |
| [mod.go](../../../wiring/saga/mod.go) | saga Mod（Writer = `<sid>-<单实例锁 incarnation>`；冷副本开启时取 Mongo 能力）、`CheckConfigAcrossMods`（含“冷副本要 Mongo Mod”）、`ParticipantSettings`（含 `StepWindow`） |
| [steps.go](../../../wiring/saga/steps.go) | `Steps`：登记、订阅（`WithSidRoute` 按 sid 路由的 durable 与定义核对）、准入信号、`probeTransactionLifetime`、Drain / Stop 与指标 |
| [step_budgets.go](../../../wiring/saga/step_budgets.go) | `saga.step_defaults` / `saga.steps` → `coresaga.StepBudgets` |

## 5. 测试目录

### saga 单元测试

| 测试 | 覆盖内容 |
| --- | --- |
| [transition_test.go](../../../framework/saga/transition_test.go) | `TestTransitionRulesMatchTheRecordedRedisCoordinator`，金样在 `testdata/transition_golden.json` |
| [jetstream_coordinator_test.go](../../../framework/saga/jetstream_coordinator_test.go) | 分区判定、身份、准入回复、坏输入、剪枝、Resume 拒绝、选项校验、终态等待、回复路由、清理界；测试驱动 `unitPartition` / `simEngine` 与 `checkTimers` |
| [engine_test.go](../../../framework/saga/engine_test.go)、[engine_state_machine_test.go](../../../framework/saga/engine_state_machine_test.go) | 正向、补偿、幂等启动、定义版本、截止、重试、Resume 代际、运维拒绝 |
| [completion_test.go](../../../framework/saga/completion_test.go)、[late_success_test.go](../../../framework/saga/late_success_test.go)、[native_step_incarnation_test.go](../../../framework/saga/native_step_incarnation_test.go)、[native_step_operation_test.go](../../../framework/saga/native_step_operation_test.go) | 结果判定、迟到成功、重开、代际、tombstone、原生步骤与协调器交错 |
| [step_receipt_test.go](../../../framework/saga/step_receipt_test.go)、[nest_atomic_test.go](../../../framework/saga/nest_atomic_test.go) | 实体内回执 |
| [step_consumer_test.go](../../../framework/saga/step_consumer_test.go)、[consumer_test.go](../../../framework/saga/consumer_test.go) | 消费者结算、配置拒绝、坏信封、准入、过期、在途上限；Mongo 收件箱规则 |
| [start_contract_test.go](../../../framework/saga/start_contract_test.go)、[wire_validation_test.go](../../../framework/saga/wire_validation_test.go)、[log_wire_test.go](../../../framework/saga/log_wire_test.go) | 启动身份、线格式 |
| [assembly_test.go](../../../framework/saga/assembly_test.go)、[admission_test.go](../../../framework/saga/admission_test.go)、[wheel_test.go](../../../framework/saga/wheel_test.go) | 装配、准入、时间轮 |
| [terminal_lifecycle_test.go](../../../framework/saga/terminal_lifecycle_test.go) | `WaitTerminal` 的换轮与补查 |
| [cold_copy_test.go](../../../framework/saga/cold_copy_test.go) | 冷副本投影：攒批、版本只升、逐条结算、写失败逐条 nak、重投幂等、停止时 nak；回落读只在内存没有时发生；`List` 排除内存持有的 ID 并翻页；判定补查与 `WaitTerminal` 不读冷副本；冷副本 durable 的清理守卫 |

### saga 真实依赖测试

这些用例要加 `-tags integration`。

| 测试 | 覆盖内容 | 需要 |
| --- | --- | --- |
| [jetstream_coordinator_real_integration_test.go](../../../framework/saga/jetstream_coordinator_real_integration_test.go) | 正向与补偿、结果未知、隔离旧写者、快照清理重放、流满 fail-stop、准入停更、协调器 kill -9、参与方停机重试、迟到成功补偿、装配启停顺序 | `ROOST_NATS_CLUSTER_URL`（`scripts/nats-cluster.sh test`） |
| [step_participant_real_integration_test.go](../../../framework/saga/step_participant_real_integration_test.go) | 端到端、参与方 kill -9、Mongo 步骤写冲突、准入信号 | `ROOST_NATS_CLUSTER_URL`；需要 Mongo 的用例在没有 `ROOST_DATAENGINE_IT_MONGO_URI` 时跳过 |
| [cold_copy_real_integration_test.go](../../../framework/saga/cold_copy_real_integration_test.go) | 真实 Mongo 的版本门与字段往返、协调器 kill -9 后冷副本与权威终态最终一致、跟得上时不挡清理、durable 丢失后重建 | `ROOST_NATS_CLUSTER_URL` 与 `ROOST_DATAENGINE_IT_MONGO_URI` |

测试专用的环境变量：

| 变量 | 作用 |
| --- | --- |
| `ROOST_SAGA_JS_RESTART_DELAY` | 模拟长停机，例如 `60s`。参与方 kill -9 用例和协调器 kill -9 用例共用这个开关 |
| `ROOST_SAGA_MUTATE=nofence` | 去掉期望序号。隔离用例必须变红 |
| `ROOST_SAGA_MUTATE=noreceipt` | `Begin` 看不到已有回执。端到端与参与方 kill -9 用例必须变红 |
| `ROOST_SAGA_MUTATE=noadmit` | 协调器不做准入。`TestRealJetStreamLoadPublisherDrivesAdmission` 必须变红 |

变异开关只在测试里生效，用来确认用例真的能抓住对应的破坏。

### 性能与基准

| 文件 | 用途 |
| --- | --- |
| [jetstream_performance_integration_test.go](../../../framework/saga/jetstream_performance_integration_test.go) | `TestRealSagaJSScanLevel` 压测一档，由 `scripts/perf/saga-js-scan.sh` 逐档调用 |
| [mongo_step_benchmark_test.go](../../../framework/saga/mongo_step_benchmark_test.go) | 基准 |
| [mongo_step_benchmark_real_mongo_integration_test.go](../../../framework/saga/mongo_step_benchmark_real_mongo_integration_test.go) | 基准，真实 Mongo |
| [mongo_step_latency_real_mongo_integration_test.go](../../../framework/saga/mongo_step_latency_real_mongo_integration_test.go) | 延迟基准，真实 Mongo |

### wiring 与生成器

| 位置 | 测试 |
| --- | --- |
| [wiring/saga](../../../wiring/saga) | `config_test.go`、`saga_mod_test.go`、`steps_test.go` |
| DataEngine 启动排空 | [assembly_test.go](../../../framework/dataengine/engine/assembly_test.go) 的 `TestAssemblyStartupDrainRetriesALeftoverTransactionWithinTheDeadline`；[failure_integration_test.go](../../../framework/dataengine/engine/failure_integration_test.go) 的 `TestRealMongoStartupDrainOutlastsALeftoverTransaction` |
| 生成工程的真实依赖 | `codegen/internal/roost` 的 `TestGeneratedSagaNativeStepsAndEffectConsumer`（`scripts/test-demo-generated.sh`） |

## 6. 跑测试

改动后先跑受影响包的测试。行为跨包时跑全仓测试。碰到并发的加 `-race`。碰到生成器的，确认重新生成没有漂移，并跑正式的消费工程。

真实协调器用例在私有三节点集群上跑，不要用共享的 nats-server：

```sh
export ROOST_NATS_CLUSTER_ROOT=<私有目录>
bash scripts/nats-cluster.sh test    # 起集群 → 跑真实用例 → 清理
```

`test` 失败时会保留集群和数据目录，方便查看现场。看完后运行 `bash scripts/nats-cluster.sh clean`。

想自己挑用例跑，分步来：

```sh
export ROOST_NATS_CLUSTER_ROOT=<私有目录>
bash scripts/nats-cluster.sh start
eval "$(bash scripts/nats-cluster.sh env)"
GOWORK=off go test -tags integration -race -count=1 -timeout 20m -run '^TestReal' ./framework/saga
bash scripts/nats-cluster.sh clean   # 停集群并删掉数据目录
```

真实依赖用例缺环境变量时会 SKIP。看结果时以 go test 实际输出的 PASS / FAIL / SKIP 为准，SKIP 不算通过。

没有新的测量，不要改容量承诺。性能数据见[性能报告](../../performance/README.md)，压测入口是 `scripts/perf/saga-js-scan.sh`。

## 7. 限制

- 参与方剪掉超过保留期的回执后，同一操作如果还在重试，会再执行一次业务。配置检查保证 `receipt_retention` 至少是每步重试窗口的 2 倍。参与方不知道操作的重试计划，超出计划的停顿不在保护范围内。
- 被杀进程遗留的 Mongo 事务最晚要等 1.5 × `transactionLifetimeLimitSeconds` 才释放。这个参数大于缺省步骤预算窗口时，在途步骤可能在这段时间里用完全部尝试，进入 manual_required。部署时把它设成 20s。
- 关闭冷副本后，各流上的 `<stream>_G<g>-cold-copy` durable 不会自动删除，会挡住分区清理。关闭后要手动删掉它们。
- `WaitTerminal` 的换轮、补查和取消只在受控查询与观察者下测过，没有真实 JetStream 长时间积压下的用例。
- 线格式不兼容旧版本。`WireVersion` 变化后，旧进程写的事件、快照和消息都会被拒绝。升级前先让全部 saga 到终态，停掉旧的协调器和步骤进程，删掉 saga 流、快照桶和准入桶，再起新版本。
