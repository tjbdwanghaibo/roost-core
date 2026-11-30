# Saga 长事务

有些操作要多个服务分几步完成，例如先扣道具，再创建跨服活动记录。Saga 把这些步骤记成一份持久的状态机，某一步失败时，按业务定义的补偿把已经生效的步骤倒序撤回。需要写跨服扣发、跨服交易这类“分几步、可能半途失败”的操作时读这篇。

补偿不等于把整个世界倒回过去。每一步都要自己设计重复请求和失败时的处理。

跨服交易的使用约束与容量见 [SAGA.md](../SAGA.md) 的“用 Saga 做跨服交易”一节。名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/06-saga.md)，其他模块见[模块总目录](../README.md)。

## 最短用法

用生成器给 game 服务加一笔 saga，再加一个效果消费者：

```bash
roost add saga gift -service game -steps debit,credit,audit -native debit,credit -entity Player -component Wallet
roost add effect player.level_up -consumer game
```

生成的骨架默认拒绝，写完业务之前不会报告成功。每个文件生成什么、怎样在服务里启动，见 [2.5 用生成器建骨架](#25-用生成器建骨架)。

## 部署依赖

协调器的权威是 NATS JetStream 的分区事件日志，要求 NATS ≥ 2.12.1，生产用 R3 文件存储。状态在分区所有者进程的内存里，快照放在 JetStream KV 和对象存储。

协调器不用 Redis，也不用 Store Service，Mongo 不在它的关键路径上。Mongo 步骤的回执和 DataEngine 投影仍然要求 Mongo 副本集。

生成工程加 saga 时带上 `nats`、`mongo`、`dataengine` 三个 Mod，并在配置里写 `saga.coordinators`，即跑协调器的 sid 列表。协调器的契约与运维见 [SAGA.md](../SAGA.md) 的“协调器：JetStream 分区事件日志”一节。

**部署规则：一个 sid 只能在一种服务类型里装 saga Mod。** App 的单实例锁按“服务类型 + sid”生效，挡不住两种类型的同号进程。它们会认领同一组分区，其中一方被期望序号隔离并 fail-stop。配置检查看不到别的服务类型，这条只能靠部署约定保证。

## 1. 模型

Saga 是持久的步骤状态机，不提供跨服务 ACID。

- 协调器记录计划、步骤、尝试、预算和终态。
- 执行端处理步骤，写回执。
- 正向步骤失败后，按已经生效的步骤倒序补偿。

补偿自身也可能失败。这时要重试、停止或人工介入。框架不能保证所有外部副作用都能自动撤销。

## 2. 执行路径

每笔 saga 有一个 ID，由类型和业务键派生，按 ID 落在固定分区上。每个分区只有一个写者：`saga.coordinators` 把分区静态分给各个 sid，App 单实例锁保证一个“服务类型 + sid”只有一个进程。

分区每一轮的处理是：

1. 取一批输入，包括启动意图、步骤结果、运维意图，以及到期的定时器。
2. 用纯函数状态机（`transition.go`）判定。
3. 把这一轮的事件一次发布到分区 subject。PubAck 之后才改内存、才回复调用方。

事件就是新状态加上要派发的命令。参与方的 durable 按步骤主题过滤命令事件，执行后把结果直接发回命令所属的分区。旧写者由期望序号隔离，整体 fail-stop。

步骤有两种，各自的幂等方式不同，不能随意互换：

| 步骤 | 一步是什么 | 回执放在哪 |
| --- | --- | --- |
| 原生步骤 | 一笔 Nest 事务。业务修改与这一步的回执在同一条 WAL 记录里，落盘后结果直接发回协调器 | 被改的实体里 |
| Mongo 步骤 | 一个 Mongo 事务：读回执、执行业务、写回执 | Mongo（`saga.database`） |

### 从 Nest 发起 saga

Nest 里发起的启动（`EmitStart`）由 DataEngine 发布到效果流，即 `dataengine.effects.stream` 和 `dataengine.effects.subject_prefix`。装了 saga Mod 的进程里有一个启动中继，订阅同一条流，把启动转发到分区。

中继订阅的流由 `saga.start_effect_stream` 和 `saga.start_effect_prefix` 决定，不写时取 `dataengine.effects` 的值。同一进程注册了 DataEngine 时，这两个键写了就必须和 `dataengine.effects` 相同，否则配置检查拒绝，并点名两边的键。

同一条检查还要求：同一进程注册了 DataEngine 且准入开启时，`dataengine.projection.max_unacked_records` 必须写，并且 ≥ 4 × `saga.admission.high_records`。

这些规则在 `wiring/saga` 的 `CheckConfigAcrossMods` 里，启动前、`--check-config` 和 doctor 的 `config-check:<service>` 都会执行。

### 2.1 登记步骤

业务只登记“名字 → 步骤体”。命令消费、结果发布、durable、回执、准入信号、停止和指标，都由 `wiring/saga` 的 `Steps` 按 saga Mod 与 DataEngine Mod 的声明组装（`kitsaga.ParticipantSettings`），没有额外的配置键。

服务在 Init 里 Start，在 Shutdown 里 Drain：

```go
steps, err := kitsaga.NewSteps(registry, "game-gift")            // durable = game-gift-<step>，每条 saga 流上一个
// 路由步骤：只投给本进程 sid，durable = game-gift-debit-<sid>；admitBound 是属主核对（防第二个写者的最后一道）
steps.Native("debit", giftitem.TopicDebit, s.debit, kitsaga.WithSidRoute(), kitsaga.WithAdmit(s.admitBound))
steps.Native("debit-undo", giftitem.TopicDebitCompensation, s.refund, kitsaga.WithSidRoute(), kitsaga.WithAdmit(s.admitBound))
steps.Mongo("deliver", giftitem.TopicDeliver, s.deliver)          // coresaga.StepHandler，Mongo 事务里运行
if err := steps.Start(ctx); err != nil { ... }                   // 登记错误（重名、非法名、空处理函数）也在这里返回
// Shutdown：steps.Drain(ctx)；超时再 steps.Stop()
```

[gift 模块](../../../modules/gift/README.md)的 `game/modules/gift/runtime/gift_saga.go` 和 [alliance 模块](../../../modules/alliance/README.md)的 `game/modules/alliance/runtime` 是完整样例。

底层 API `SubscribeNativeStep`、`SubscribeMongoStep`、`RunNativeStep`、`NewLoadPublisher` 也是公开的，只在需要自定义消费者参数时直接用。

#### 幂等键

**幂等键**是 `Command.IdempotencyKey`，格式为 `<saga>:<生命周期>:<方向>:<步骤>`。一个幂等键对应一个操作实例，也就是这一笔 saga 某一步的某个方向。

同一操作实例的全部尝试，包括重启后和 `Resume` 后的尝试，至多一次生效。这由实体锁和实体里的回执保证，步骤体不用自己再做幂等。

同一业务键在终态剪掉之后可以再开一笔。新的一笔由协调器生成新的生命周期身份，是新的操作实例，不会被上一笔的回执当成已经执行过。业务键与查询的定义见 [SAGA.md](../SAGA.md) 的“定义”一节。

#### 消费者怎样处理一条命令

- 同一订阅同时在途的命令：原生步骤至多 `min(32, MaxAckPending)` 条，Mongo 步骤默认 1 条，可以用 `MongoWorkers` 调大。
- 执行或回放之后，把结果发到命令所属分区的 `in.res`，PubAck 之后才 ack。
- 命令过了截止还没执行，直接 ack，不执行。
- 同一实体上的事务由 Nest 实体锁串行。

#### 准入信号

有原生步骤时，`Steps` 把本进程 DataEngine 投影的积压发到准入信号桶。积压过高时，新的 saga 被拒，返回 `ErrBackpressure`。经 `EmitStart` 发起的启动会自动重试。准入的细节见 [SAGA.md](../SAGA.md) 的“准入”一节。

### 2.2 原生步骤

原生步骤的业务就是一笔 Nest 事务。步骤体的签名是 `func(ctx context.Context, step saga.NativeStep) error`，它把 `step` 作为参数交给自己的 Nest handler。`//roost:nest` handler 的参数可以是 `saga.NativeStep`，`durability` 必须是 strict 或 pipelined。

生成的 Nest 包装在业务函数之前调用 `step.Begin(第一个锁目标)`：

- 已有回执：回放上次的结论，不执行业务。
- 已过截止：跳过。
- 否则执行业务。业务在事务里改实体，并调用 `step.Complete(success, reason)` 写回执。

锁目标的实体要有回执字段。`roost add saga -native -entity X` 会生成 `SagaReceipts` 字段和 `game/entities/<x>/saga_receipts.go`。

业务拒绝同样调用 `Complete(false, reason)`。这只提交一条拒绝回执，协调器随即开始补偿。补偿也被拒绝时，这笔 saga 进入 manual_required。

步骤体返回错误时，结果是未知的：Nest 提交可能已经发生。消费者会 nak，重投时读到回执就回放。

#### 提交方式

原生步骤推荐 `durability=pipelined`，`roost add saga -native` 默认就这样生成。saga 步骤是 Nest pipelined 白名单的标准用户。

生成的注册代码通过 `saga.MustRegisterNativeStepHandler` 记下“这是原生步骤”。`wiring/dataengine` 启动时会：

- 在写了 `nest.pipelined.allowlist` 时，自动把声明 pipelined 的原生步骤补进名单。
- 只为这些原生步骤打开 Nest 异步完成。它按 handler 生效，没有开关配置，项目不用手写。

其他 handler 不受影响。业务自己声明 pipelined 的 handler，仍然由派发 worker 等票据。框架内只有 saga 原生步骤用 pipelined，心跳不支持 pipelined。alliance 模块的联盟服务里，被 Saga 步骤调到的写也声明了 pipelined，写了 `nest.pipelined.allowlist` 时要自己把它们列进去。

也可以显式选 strict，但 strict 在锁内等 fsync，会占满生产缺省的 short 池。

同一实体上紧跟在原生步骤后面的普通请求，回复和 AfterCommit 排在原生步骤完成之后，最多多等一次组提交。这样同一实体对外可见的效果按提交顺序出现。具体数字与运维信号见 [SAGA.md](../SAGA.md) 的“原生步骤的提交方式”一节。

### 2.3 Mongo 步骤

handler 的类型是 `coresaga.StepHandler`。它通过传入 ctx 做的 Mongo 写，和回执在同一个事务里。

调用别的服务（比如发邮件）不在这个事务里，必须按 `IdempotencyKey` 做幂等。gift 模块用它拼 mail 的 RequestID。

### 2.4 按 sid 路由

有些步骤只能在某个 sid 上执行，比如扣某个玩家身上的道具。这类步骤叫**路由步骤**：

1. 定义里写 `Routed: true`。生成时用 `roost add saga ... -routed <step>`。
2. 发起方在 `StartRequest.Route` 里写 `saga.SidRoute(属主 sid)`。定义里有路由步骤而没写 Route，启动被拒绝。
3. 参与方登记时加 `kitsaga.WithSidRoute()`。

协调器把命令发到 `ev.to.<sid>.<topic>`，只有那个 sid 的 durable 收得到，非属主进程收不到。结果一次投递就发出，不受 nak 退避控制。

属主仍然用 `WithAdmit` 核对实体归属。核对的结果有三种返回：

| 情况 | 返回 | 效果 |
| --- | --- | --- |
| 实体不在本服，或正在换服 | `saga.BounceStep(route, reason)` | 退回协调器，不执行，零写入，可以带新地址。退回不算重试，不消耗尝试次数；正向仍受 saga 截止约束 |
| 永远不能执行 | `saga.RejectStep(reason)` | 拒收，发回不可重试的失败，协调器随即补偿 |
| 暂时不能执行 | 普通错误 | nak，命令回到同一个 sid |

细则与 JetStream 资源的变化见 [SAGA.md](../SAGA.md) 的“按 sid 路由步骤”一节。

### 2.5 用生成器建骨架

`roost add saga` 和 `roost add effect` 生成上面写法的骨架。生成物都是业务文件，只建一次。服务的 Init / Shutdown 归业务，生成器不改写。

| 参数 | 含义 |
| --- | --- |
| `-service` | 目标服务。用了 `-native` 时，这个服务要有 nest Mod |
| `-steps` | 逗号分隔的步骤，按执行顺序 |
| `-native` | 业务是 Nest 事务的步骤，必须是 `-steps` 的子集 |
| `-routed` | 只投给实体属主 sid 的步骤，必须是 `-steps` 的子集 |
| `-entity` | 原生步骤所属的实体，它的 DAO 会加回执字段 |
| `-component` | Nest handler 用的 Component |
| `-consumer`（`roost add effect`） | 消费这个效果的服务 |

生成的文件：

| 文件 | 内容 |
| --- | --- |
| `saga/<name>/definition.go` | 定义、步骤主题常量、`EmitStart` / `Start`，以及按业务键查结果的 `Lookup(ctx, engine, businessKey)` |
| `saga/<name>/steps.go` | `State` 与编解码；每步正向和补偿的步骤体；`RegisterSteps(steps, deps)` 按 `-steps` 顺序、按主题常量登记；`StartSteps(ctx, registry, deps)`，等于 `NewSteps(registry, "<service>-<name>")` + `RegisterSteps` + `Start` |
| `game/handler/<name>_<step>.go`、`game/handler/<name>_<step>_compensation.go` | 每个原生步骤两个 Nest handler，参数带 `saga.NativeStep`，声明 `//roost:nest rollback=undo durability=pipelined` |
| `-entity` 的 DAO、实体的 `saga_receipts.go` | 回执字段。同一实体上的第二个原生 saga 不再改动它们 |

`Lookup` 返回 `ErrNotFound` 表示这笔还没开始，或者已经结束超过 `saga.terminal_retention`。开启 `saga.cold_copy` 后，保留期之外的终态从 Mongo 冷副本读回。

用了 `-routed` 时，这些步骤在定义里是 `Routed: true`，生成的登记加上 `kitsaga.WithSidRoute()`，`EmitStart` / `Start` 多一个 `route` 参数。

生成了却没有服务启动时，`roost project doctor` 的 `saga-steps:<name>` 和 `effect-consumer:<service>/<func>` 会给出只读的 WARN。

gift 模块声明了 Saga 定义和 Player 上的原生步骤回执，安装器会生成 `saga_receipts.go`，与联盟步骤共用同一张回执表。game-demo 只决定启动顺序：先建驻留表，再把它传给模块的 `StartSteps`，不自己实现步骤。

## 3. 幂等与结果未知

传输可能重复，回复可能丢失。请求身份、步骤身份、摘要、attempt 和 incarnation 要一起核对。相同的请求身份带着不同的内容，按冲突处理。

| 情况 | 结果 | 说明 |
| --- | --- | --- |
| 启动请求身份相同、摘要不同 | `ErrIdentityConflict` | 相同身份带着不同内容 |
| 同一 CommandID 给出不同结论 | 身份冲突 | 相同身份带着不同内容 |
| 启动结果未知 | `ErrStartUnconfirmed` | 意图已经持久，用同一请求重试是安全的 |
| 准入关闭 | `ErrBackpressure` | 这次没有建立，用同一请求重试 |

步骤结果未知时，不能当成“没有生效”就无条件开始补偿。回执才是权威。外部的非事务系统，要由业务自己提供幂等。

## 4. 预算与终态

总预算、步骤预算和重试退避是三个独立的约束。重试不会把剩余的总预算重新充满。完成判定只依据必要步骤的持久结论，集中在 `judgeCompletion` 一处。

| 配置键 | 缺省 | 作用 |
| --- | --- | --- |
| `saga.terminal_retention` | 1h | 终态在内存里留多久。这段时间内同业务键去重，迟到的成功可以补偿。之后剪掉，`ManualRequired` 常驻。不能超过 `saga.receipt_retention` |
| `saga.receipt_retention` | 168h | 参与方回执保留多久。必须至少是每步重试窗口的 2 倍，`Register` 和配置检查都会强制 |
| `saga.cold_copy.enabled` | false | 开启 Mongo 冷副本，见下文 |

每步的重试窗口 = 超时 × 次数 + 退避上限 × (次数 − 1)。

终态剪掉之后，同一业务键可以再开一笔。新的一笔带新的生命周期标识，上一笔的回执和迟到结果都对不上它。

超时之后仍可能有要收尾的工作。停机必须排空已经承担的责任：参与方调 `Steps.Drain`，协调器走三步停机。

### 冷副本

需要更久的历史查询时，开冷副本（`saga.cold_copy.enabled`）。协调器进程把终态事件批量投影进 `<saga.database>.sagas`。`Get`、`GetByBusinessKey`、`List` 在所有者内存里找不到这条记录时，回落去读它。

冷副本只读，最终一致。kill -9 之后，最晚一个 AckWait 追平。

**冷副本不参与唯一性。** 同一业务键在保留期之后仍可以再开一笔，冷副本里旧的一笔会被新的一笔覆盖。

冷副本的 durable 会挡住分区清理，所以开着它就要求 Mongo 可写。关掉冷副本时，要删掉每条流上的 `-cold-copy` durable，见 [SAGA.md](../SAGA.md) 的“冷副本”一节。

## 5. 接入与运维

业务要提供：

- 稳定的业务键。
- 可以重复执行的步骤输入。
- 补偿策略。
- 有限的超时。
- 人工处理的入口。

上线后要观察准入状态、分区 fail-stop、清理阻塞、步骤时延、失败终态和补偿积压。指标见 [OBSERVABILITY](../OBSERVABILITY.md) 的“Saga（framework/saga）”一节。

容量要按全链路测，不要用 handler 微基准代替。协调器原型的实测数字见[原型报告](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/SAGA-JETSTREAM-LOG-PROTO-20261027.md)。正式实现的压测入口是 `scripts/perf/saga-js-scan.sh`。原生档按推荐配置开准入；`@noadmission` 是不开准入的诊断档，见 [SAGA.md](../SAGA.md) 的“准入”一节。

## 限制

- 一个 sid 在两种服务类型里都装了 saga Mod，两个进程会认领同一组分区，其中一方 fail-stop。配置检查查不出来，部署时自己保证。
- 补偿可能失败，外部副作用不一定能撤销。补偿被拒绝的 saga 进入 manual_required，要人工处理。
- 原生步骤选 strict 会在锁内等 fsync，占满生产缺省的 short 池。没有特别理由就用 pipelined。
- 写了 `nest.pipelined.allowlist` 时，原生步骤以外、自己声明 pipelined 的 handler（比如 alliance 里被 Saga 步骤调到的写）要手工列进名单。
- 同一实体上紧跟在原生步骤后面的普通请求，回复最多多等一次组提交。
- 停机或积压超过“回执保留期 − 重试窗口”之后才执行的重试，不再受回执保护。
- Mongo 步骤里调用的外部服务不在事务里，必须按 `IdempotencyKey` 自己做幂等。
- 冷副本不参与唯一性，旧的一笔会被同业务键的新一笔覆盖。开着冷副本时 Mongo 必须可写，否则分区清理会被挡住。
