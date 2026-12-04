# 06 Saga 长事务

Saga 通过 JetStream 分区日志与单写者协调器编排跨服务多步操作，在某一步失败时按业务定义执行补偿。Saga 不依赖 Redis，也无独立 Store Service，可选的 Mongo 冷副本仅用于历史只读回落。接入指南与对外契约见 [Saga 使用指南](../core/saga.md) 和 [Saga 完整参考](../core/saga-reference.md)。

## 1. 内部架构与分区单写模型

```mermaid
flowchart LR
  Caller[StartSaga / Nest 启动中继 Starter] --> InStart[分区输入 in.start]
  InStart --> Part["单写者分区循环 (partition.go)\n1. 仅单 goroutine 读写分区内存\n2. transition.go 纯状态机 decide\n3. Fenced 发布 (期望序号)\n4. PubAck 后 install + 时间轮"]
  Part --> Snap["KV 清单 + 对象正文快照\n与日志尾部重放"]
  Part --> StepCmd[步骤命令流]
  StepCmd --> Native["原生步骤消费者\n实体内 StepReceipts 与业务同 WAL 原子提交"]
  StepCmd --> MongoStep["Mongo 步骤消费者\nMongoStepInbox 同事务串行"]
  Native --> InRes[分区输入 in.res]
  MongoStep --> InRes
  InRes --> Part
  Part -. 可选只读投影 .-> Cold["ColdCopyProjector (DeferSettle)\n→ Mongo 冷副本"]
  Load["参与方 LoadPublisher\n(DataEngine 投影积压)"] -. 仅拦截新启动 .-> Part
```

## 2. 关键设计不变量与并发/恢复约束

### 纯状态机与分区单写者

1. **状态转换唯一集中点**：所有步骤推进、重试、补偿和终态判定（`judgeCompletion`）只存在于 [transition.go](../../framework/saga/transition.go) 的纯函数里；分区循环只做「取输入 → `decide` → Fenced 发布 → `install`」，绝不另写业务规则。
2. **无锁分区单 goroutine**：分区内存状态只由分区循环 goroutine 独占读写，查询和判定回复全部经队列进入循环，禁止跨 goroutine 加锁偷读。
3. **期望序号 Fenced 发布与 Fail-Stop**：每分区由 `saga.coordinators` 静态绑到唯一 sid（配 App 单实例锁，一个 sid 只能在一种服务类型装 saga Mod）。每轮事件合并一次 fenced 发布，首条携带分区事件过滤器上的期望序号，**收到 PubAck 后才修改内存、回复调用方或应答查询**：

| 发布 / 消费者场景 | 必须守住的处理行为 |
| --- | --- |
| 分区发布被拒且末条非己写 | 返回 `ErrPartitionFenced`，隔离旧写者 |
| 分区发布结果未知超 `publish_unknown_budget` 或流满 | 经 `RuntimeFailure` 触发整个进程 **fail-stop**，模块不自行恢复 |
| 步骤消费完成并发布结果至 `in.res` | MsgID 为 `res.<生效 CommandID>`，**收到 PubAck 后才 ack** |
| 命令过期未执行 | 直接 ack，不执行业务 |
| 步骤体报错或结果发布失败 | nak 交还 broker 重投（默认并发：原生 `min(32, MaxAckPending)`，Mongo 步骤 1） |

### 重放、快照清理与时间轮

- **重放与在线同源**：崩溃重启后加载快照（校验版本、分区、布局与摘要）并重放日志尾部，走与在线运行完全相同的 `transition` 逻辑。快照仅在分区循环外写；日志清理界严格取 `min(InHi+1, LastEv, durable ack floor+1)`。
- **非终态必在时间轮**：每条非终态 saga 在安装和重放后都必须在时间轮上存在位于 `NextRunAt` 的条目（测试中每轮 `checkTimers` 强制核对），超时比较统一使用墙钟纳秒。

### 参与方至多执行一次与操作键

- **原子回执**：原生步骤把回执 `StepReceipts` 存在被修改实体中，与业务变更进同一笔 Nest 事务、同一条 WAL 记录；Mongo 步骤在同一 Mongo 事务内依次读回执、执行 handler、写回执，靠写冲突串行并发尝试。`Begin` 先查回执再判截止：成功回执跨代际回放，拒绝回执仅本代际回放；结果未知时 nak 等重投回放。
- **128 位 `Lifecycle` 操作键**：回执键格式为 `<saga ID>:<Lifecycle>:<方向>:<步骤>`。`Record.Lifecycle` 在协调器新建记录时随机生成并持久化（不复用发起方的 `StartAttempt`）：同笔 saga 内重启、Resume、人工 Compensate 均保持同一 Lifecycle；终态剪枝后同业务键再开新 saga 会换新 Lifecycle，旧轮迟到结果落入 `UnknownSaga`，不污染新轮。
- **成功数据复用载荷与保留期下限**：`StepReceipt` 不另存结果 Data，`Complete` 与回放统一取本步命令载荷（已受 `saga.max_payload_bytes` 限制）。配置与注册期双重强制 **`receipt_retention >= 2 × 每步 RetryWindow()`**（`CheckReceiptRetention`）。

### 准入背压与 `WaitTerminal` 单轮绑定

- **准入只拦新启动**：`LoadPublisher` 上报本地 DataEngine 投影积压到 LoadBucket；协调器带滞回 Watch 且初始化 fail-closed，按本机时钟判定信号停更。过载仅对新启动返回可重试的 `ErrBackpressure`，不影响在途 saga。
- **`WaitTerminal` 边界状态**：先权威查询取得 `Lifecycle`，登记只接受该轮的观察者后再补查一次填平窗口，绝不读冷副本推断轮次：

| 场景 | 行为 |
| --- | --- |
| 首次查询不存在或所有者暂不可用 | 按 200ms 间隔重查；未绑定前不采纳旧终态 |
| 补查发现 Lifecycle 换轮 | 返回 `ErrLifecycleChanged`，不自动转等新一轮 |
| 已绑定记录消失 / 同轮 Resume | 消失返回 `ErrNotFound`；同轮 Resume 按已知 Version 过滤旧终态 |
| 调用方取消 | 返回 ctx 错误并始终注销等待者 |

### 冷副本、遗留事务与四层配置规则

- **冷副本只读回落**：`Engine.Get` / `GetByBusinessKey` 仅在所有者明确答“内存无此记录”时回落冷副本（所有者不可用仍报 `ErrPartitionUnavailable`）；`List` 通过 `queryRequest.Known` 排除所有者内存持有项；启动补查与 `WaitTerminal` 绝不查冷副本。[cold_copy.go](../../framework/saga/cold_copy.go) `ColdCopyProjector` 在 BulkWrite 管道 upsert 中用 `coldCopyNewer` 门控并包 `$literal`，用 `DeferSettle` **逐条 ack/nak**（严禁 AckAll）；开启期间缺失 `-cold-copy` durable 会锁住分区清理（关闭后须手动删除该 durable）。
- **Mongo 遗留事务窗口**：被杀进程遗留的 Mongo 事务最晚持锁 `1.5 × transactionLifetimeLimitSeconds`（部署要求设为 **20s**）；`Steps.Start` 只读探测告警，DataEngine 启动排空在 `dataengine.startup_timeout`（默认 60s）内退避重试。
- **线格式与四层配置守卫**：`WireVersion`（当前 v4）精确匹配不做旧版本兼容（升级须先排空旧版本并重建流/桶）。`wiring/saga` 将配置规则按视野分在四处：`config` Tag（`publish_unknown_budget >= 21s`）、`ValidateConfig`（每流 ≤ 50 分区、预算与去重窗口比例、生产 3 副本 + 单实例锁）、`checkStepBudgets`（步骤超时 < `DefaultStepAckWait` 与回执保留期 ≥ 2× 重试窗口）、`CheckConfigAcrossMods`（冷副本需 Mongo Mod、DataEngine 投影上限 ≥ 4 × `admission.high_records`）。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **协调器与分区状态机** | [framework/saga/engine.go](../../framework/saga/engine.go)、[partition.go](../../framework/saga/partition.go)、[partition_replay.go](../../framework/saga/partition_replay.go)、[transition.go](../../framework/saga/transition.go)、[wheel.go](../../framework/saga/wheel.go)、[assembly.go](../../framework/saga/assembly.go) | 发起/运维 API、分区主循环与 Fenced 发布、快照重放清理、纯状态机、时间轮与启停顺序 |
| **线格式、查询与准入** | [framework/saga/log_layout.go](../../framework/saga/log_layout.go)、[log_wire.go](../../framework/saga/log_wire.go)、[query.go](../../framework/saga/query.go)、[terminal_watch.go](../../framework/saga/terminal_watch.go)、[admission.go](../../framework/saga/admission.go)、[inspect.go](../../framework/saga/inspect.go) | 流/分区命名、WireVersion v4 编解码、意图判定/列表查询、`WaitTerminal`、背压准入与合服巡检 |
| **参与方步骤与启动中继** | [framework/saga/step_receipt.go](../../framework/saga/step_receipt.go)、[native_step.go](../../framework/saga/native_step.go)、[mongo_step_inbox.go](../../framework/saga/mongo_step_inbox.go)、[step_consumer.go](../../framework/saga/step_consumer.go)、[nest.go](../../framework/saga/nest.go)、[nest_start_consumer.go](../../framework/saga/nest_start_consumer.go) | 实体内回执、Mongo 收件箱事务、消费者并发与结算、Nest 启动 effect 中继 |
| **冷副本投影与装配** | [framework/saga/cold_copy.go](../../framework/saga/cold_copy.go)、[wiring/saga/mod.go](../../wiring/saga/mod.go)、[config.go](../../wiring/saga/config.go)、[steps.go](../../wiring/saga/steps.go)、[step_budgets.go](../../wiring/saga/step_budgets.go) | 冷副本攒批投影/回落读、Saga Mod 装配、步骤预算与跨 Mod 配置规则 |

## 4. 验证与回归测试入口

```bash
# 离线单测 + 竞态检测（含 75 步状态机金样、时间轮不变量、回执、冷副本与装配规则）
GOWORK=off go test -race -count=1 ./framework/saga/... ./wiring/saga/...

# 私有三节点 NATS JetStream 集群真实集成验收（含 fence、kill -9 重放、流满 fail-stop、准入）
ROOST_NATS_CLUSTER_ROOT=/tmp/roost-saga-nats bash scripts/nats-cluster.sh test

# 变异自检（验证真实测试能抓出破坏：nofence / noreceipt / noadmit）
# 在启动私有集群并 eval "$(bash scripts/nats-cluster.sh env)" 后运行：
ROOST_SAGA_MUTATE=nofence GOWORK=off go test -tags integration -count=1 -run 'TestRealJetStreamCoordinatorFencesAStaleWriter' ./framework/saga
```

> 真实 Mongo 步骤写冲突与冷副本集成用例需同时设置 `ROOST_NATS_CLUSTER_URL` 与 `ROOST_DATAENGINE_IT_MONGO_URI`。
