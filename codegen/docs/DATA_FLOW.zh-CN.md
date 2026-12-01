# 生成工程里的数据流

这篇按路径讲一次客户端请求进来之后发生了什么：字节往哪走，每一层守什么不变量，失败在哪一层处理，重放时靠什么幂等。其他文档按功能组织，讲怎么加一个 handler、怎么配一张表。

写业务代码之前先读这一篇。“这个调用为什么不能放在锁里”这类问题，答案都在这里。

例子都取自 `roost project new … -template game-demo` 生成的工程，路径是生成后的真实路径。demo 的用法见生成工程里的 `demo/README.md`，模板源见 [demo/README.md](../../demo/README.md)，每项设计取舍见 [demo/WALKTHROUGH.md](../../demo/WALKTHROUGH.md)。

## 0. 六条路径速查

| # | 路径 | 用在什么上 | 谁保证原子性 | 幂等键 | 失败后谁重试 |
| --- | --- | --- | --- | --- | --- |
| A | 请求 → Nest 事务 → Data Engine | 改自己进程的实体（加道具、加经验） | Nest 一次 handler 一条 WAL 记录 | 无（调用方自带，如帧序号） | 客户端 |
| B | 事务 → effect outbox → 消费者 | 一次提交要引发的后续动作（升级 → 奖励邮件） | outbox 与实体变更同一条记录 | EffectID（消费者收据 + 下游 RequestID） | JetStream 重投 |
| C | 端点 → bus RPC → 托管服务 | 调另一个进程的服务（match / chat / mail / session） | 没有跨进程事务，只有各自的 | 调用方给的 RequestID | 调用方（或不重试） |
| D | Nest 事务 → saga → 步骤 / 补偿 | 跨两个事务域的一次业务操作（送礼：背包 + 邮件） | 每步自己原子，整体靠补偿 | saga id + 每步的 IdempotencyKey | saga 协调器 |
| E | lockstep 房间 → 帧广播 | 实时战斗（确定性模拟） | 不落库，没有事务 | 帧号 + 座位（重放窗口） | 包内冗余 / 补发历史 |
| F | 配置数据 → 请求快照 | 读表（道具、掉落） | 快照不可变 | 不适用 | 不适用 |

## 1. 路径 A：改本进程的实体

```
玩家 TCP 帧
  → internal/access/player/tcp        解帧、鉴权、按 msg id 分发（生成）
  → game/controllers/*.go             端点：错误边界（业务代码，一个包）
  → game/handler/syncsender/*_gen.go  Sender：类型化的 Nest 客户端（从 handler 签名生成）
  → Nest 锁住实体，按参数顺序          （运行时）
  → game/handler/*.go                 handler：唯一能改实体的地方（业务代码）
  → 组件方法 → 生成的 DAO mutator      dirty 追踪 / undo 日志 / 持久化 patch
  → Data Engine：WAL → 投影 → Mongo
```

### 端点：不持锁，只翻译

端点只做两件事：把协议消息翻成 Sender 的参数，把错误翻成响应里的 `Code` / `Reason`。

**警告：** 端点返回 `error`，生成的 TCP server 会把它当成坏帧并断开连接。所以业务失败一律用 `errcode.ClientError(err)` 换成码。只有框架真的坏了才返回 error。

### handler：在锁内，不做阻塞调用

handler 在实体锁内运行，所以不能做任何会阻塞的外部调用。bus 调用、HTTP、直接查 Mongo 都不行。

这类调用有两个去处：放在端点里，在进锁之前或出锁之后做；或者放进 effect 消费者，见路径 B。

### 只用生成的 mutator

改实体只走生成的 mutator，例如 `dao.SetItems(...)`。直接写字段时，dirty 追踪、undo 和 patch 都看不见这次修改。表现是内存改了、库里没有，而且 `rollback=undo` 回滚不掉。

### 回滚与提交

`rollback=undo` 下（durability 缺省 async），handler 返回 error 时，本次调用过的所有 mutator 都会回滚。提交成功时，这条 WAL 记录里的实体变更、收据和 effect 一起生效。

### 一次改多个实体

一个 handler 可以有多个实体参数。demo 的 `AddExp` 同时改 Player 和 World。Nest 按锁档顺序一次锁齐，两边的变更进同一条记录。

跨进程的实体不能这样做，要用路径 C 或路径 D。

## 2. 路径 B：提交后触发后续动作

发邮件、通知别的服务这类后续动作，不能在 handler 里直接做。handler 在锁内，而且“提交成功”和“动作做了”必须同生共死。

做法是把动作写成一条 **effect**。它和实体变更进同一条 WAL 记录，提交之后由 Data Engine 的 outbox 投递。

```
handler 里 nest.Emit(effect)            意图，和实体变更同一条记录
  → Data Engine outbox（Mongo 集合）     提交后可见
  → JetStream（ROOST_EFFECTS 流）         投递，至少一次
  → 消费者（业务代码）                     Mongo 收据去重 → 做事
```

### 两层幂等

范例是 demo 里的 `game/modules/mailbox/mailbox_profile.go`，它由 mailbox 与 profile 两个模块联动生成，负责升级发奖励邮件。

1. 消费者在自己的 Mongo inbox 里按 EffectID 提交一条收据。重投的 effect 能认出来，直接跳过。
2. 下游服务按 `RequestID` 去重，而 `RequestID` 就是 EffectID。假如收据提交了、进程却在 ack 之前死掉，重投时下游返回已经产出的那封邮件，不会再发第二封。

需要两层，是因为消费者的 Mongo 事务只能保证“收据 + 同一个 Mongo 里的写”原子。发邮件是 bus 调用，不在那个事务里。只要事务里做了不可回滚的外部动作，就要找到第二层幂等在哪里。

### 积压会熔断

outbox 有硬上限 `dataengine.outbox.max_oldest_age`，生成的配置里是 30m。outbox 里最老的 effect 积压到这个期限还没被 ack，进程会 fail-stop。这是有意的：积压不该静默增长。

本机最容易撞上的情况是：在同一个 Mongo 上用同一个工程名重新生成，然后重跑。库名按工程名派生，新工程会接着用上一轮的库，上一轮留下的 outbox 行没有消费者 ack，game 就绪后几秒就报 `dataengine outbox: hard backlog limit exceeded`。处理办法是删掉以工程名开头的库，或者换一个工程名，具体命令见 [demo/README.md](../../demo/README.md) 的“本地实跑”一节。

## 3. 路径 C：调用另一个进程的服务

`services.<name>.uses` 声明的托管服务（account / chat / mail / match / session）运行在**别的进程**里。生成的客户端是类型化的 servicerpc，访问器在 `internal/service/<x>/framework_clients_gen.go`，调用走 NATS 请求-响应。

```
端点（无锁）
  → svcmatch.Matchmaker.Enqueue(ctx, queue, subject, requestID)
  → NATS 请求 roost.rpc.match.…
  → match 服务进程：自己的存储与事务
  ← 响应（或 coded error）
```

### 每个写调用都带幂等键

没有跨进程事务。调用成功，说明对面的事务成功了。调用超时，你**不知道**对面成没成功。

所以每个写调用都要带幂等键，重试才安全。demo 用“玩家 + 会话 + 帧序号”当幂等键。

### 错误码原样穿过

对面返回的 coded error 会原样传回来。`errcode.ClientError` 把它翻成响应里的码，不会变成 internal。

### 不在实体锁里调用

这类调用从普通 goroutine 发起，不要放进实体锁。demo 的 matchmaker（`internal/service/game/matchmaker.go`）就是这样：先在锁外调 match 服务，World 的计数之后再用 World 自己的 Nest handler 补上。

## 4. 路径 D：跨两个事务域的业务操作

送礼要扣发送方的背包，这是一笔 Nest 事务；还要给收件人发邮件，这在 mail 服务里。没有事务能同时覆盖两边，只能让每一步各自原子，失败了再补偿。这就是 **saga**。

```
handler 里 saga.EmitStart(...)                start 意图，与本次事务同一条 WAL 记录
  → outbox → ROOST_EFFECTS 的 saga.start
  → saga 协调器（saga Mod，在进程里）           写 saga 记录，按分区发步骤命令
  → ROOST_SAGA_G<g> 流：<prefix>.<k>.ev.cmd.<topic>
  → 步骤消费者                                 查回执 → 跑业务 → 发完成
  → <prefix>.<k>.in.res                        协调器收完成，推进或补偿
```

`<prefix>` 是 `saga.subject_prefix`，缺省 `roost.saga`。`<k>` 是分区号，`<g>` 是流号，流名前缀是 `saga.stream`，缺省 `ROOST_SAGA`。路由步骤的命令投给指定的路由键，subject 是 `<prefix>.<k>.ev.to.<route>.<topic>`。

### 开始和业务同生共死

start 是 effect，不是 RPC。它和发起它的 Nest 事务在同一条 WAL 记录里，所以不会出现“检查通过了，saga 却没开”。

### 两种步骤

步骤按 `IdempotencyKey` 幂等。一个操作实例（saga + 步骤 + 方向）的所有尝试里，框架保证至多一次生效。按业务是什么，选两种步骤之一。范例是 gift 模块生成的 `game/modules/gift/runtime/gift_saga.go`，两种都用到了。

| 步骤 | 登记方式 | 适用 | 回执放在哪 | 业务里还要自己幂等吗 |
| --- | --- | --- | --- | --- |
| 原生步骤 | `Steps.Native`（底层 `saga.SubscribeNativeStep`） | 业务本身就是一笔 Nest 事务，例如扣背包 | 被改的实体里，和业务修改同一条 WAL 记录 | 不用 |
| Mongo 步骤 | `Steps.Mongo`（底层 `saga.SubscribeMongoStep`） | 业务要调别的服务，例如发邮件 | saga 库里的 Mongo inbox，在步骤的 Mongo 事务里写 | 外部动作要用 |

原生步骤的 Nest handler 接收 `saga.NativeStep` 参数，在事务里调用 `step.Complete`。生成的包装会在业务函数之前调用 `step.Begin`，重投时读到回执就直接回放。实体的回执字段由 `roost add saga -native` 生成。

Mongo 步骤的外部动作不在 inbox 的事务里，回滚掉的那次尝试可能已经把邮件发出去了。所以外部动作要有自己的幂等键。gift 用 `"gift:" + command.IdempotencyKey` 当邮件的 `RequestID`。

### 分清拒绝和故障

| 情况 | 步骤怎么返回 | 结果 |
| --- | --- | --- |
| 业务拒绝（对方没进过游戏、邮箱满） | `saga.Completion{Success: false, Retryable: false, Error: reason}`，失败必须带 `Error` | 协调器补偿已完成的步骤 |
| 基础设施故障（Mongo、bus、Nest 不可用） | 返回 error | 投递退避后重试 |

两者混淆的代价是：该补偿的没补偿，或者该重试的被当成业务失败。

原生步骤返回 error 表示结果未知，因为 Nest 提交可能已经发生。命令会重投，如果提交确实发生过，生成的包装会回放回执。

### 补偿失败

补偿自己也可能被拒绝，例如退回道具时背包叠加已满。这时 saga 进入 `manual_required`，等运维处理。demo 的 GM 命令 `gm.saga.list` 就是用来找这些记录的。

## 5. 路径 E：实时战斗的帧同步

这是确定性模拟。服务器不发状态，只把所有人的输入排成编号的帧，广播出去。

```
客户端输入 → BattleInput 请求 → 端点 → 房间的串行 goroutine
  → lockstep.Match.SubmitInput（提交窗口内）
  → Tick 切帧 → 编码（带最近几帧冗余）→ 广播给每个座位
客户端 ← BattleFrame 推送 → 组装器按序释放 → 应用到本地模拟 → 下一帧输入 + 关键帧哈希
```

### 不落库

帧不是状态，是所有人将要重放的输入。所以这条路径不落库，也没有事务。

### 房间是单所有者状态

`lockstep.Match` 内部没有锁，所有调用都要在同一条 goroutine 上。端点把命令投进 channel，由房间的 goroutine 处理。

### 丢包靠冗余自愈

每个广播包都带最近 N 帧。丢了一个包，后面的包会补上，不重传，也不加延迟。缺口太大时，客户端才请求补发历史，补发走可靠通道并分页。

### desync 由房间判定

客户端在关键帧上报模拟哈希，房间按法定人数判定。少数派就是 outlier。

### 给房间留收尾窗口

客户端要应用了关键帧，才报得出那一帧的哈希。所以最后一个关键帧的报告一定晚于模拟结束。房间切完最后一帧就关，会正好拒掉裁决需要的那批报告。

## 6. 路径 F：读配置表

`//roost:table`（或 cfggen 的 meta）生成 loader 和类型化访问器。运行时 `framework/configdata` 持有一份不可变快照，**一次请求钉一份**。所以热更新落在请求中间，同一次处理也不会读到两份配置。

`required` / `unique` 等规则在转表时就检查，坏数据在 `make generate` 时报错，不会等到玩家请求才出问题。每次加载和重载也按同一份规则检查，违反时整次拒绝，旧快照保持不变。

## 7. 一次请求经过的边界

按顺序排列。每个边界都有一个过了就不能回头的动作。

| 边界 | 过了之后 | 失败怎么表现 |
| --- | --- | --- |
| 解帧 / 鉴权 | 会话上的 principal 确定 | 断连 |
| 端点入口 | 参数已是类型化的请求 | 响应里的 coded error |
| Nest 锁 | 实体归你，别人等着 | handler 返回 error → 全部回滚 |
| 事务提交 | WAL 记录落盘，effect 已入 outbox | 提交失败 = 什么都没发生 |
| outbox 投递 | 下游会收到，至少一次 | 消费者去重 / 积压熔断 |
| bus 调用 | 对面可能已经做了 | 超时 = 不确定，靠幂等键重试 |
| saga 步骤完成 | 协调器会推进或补偿 | 拒绝 → 补偿；补偿再拒 → manual_required |

## 8. 排错

| 现象 | 先看什么 |
| --- | --- |
| 请求没反应 | 端点是不是返回了 error（断连）而不是 coded error。生成的 server 日志里有记录 |
| 内存改了、库里没有 | 多半绕过了生成的 mutator，或者嵌套结构没有重新生成 |
| effect 不动 | 消费者的 durable 名、Mongo inbox 集合，以及 outbox 是否在积压（`/metrics`） |
| 跨服务调用超时 | 对面进程的 `/readyz`，以及 bus 的 subject 前缀。`nats.prefix` 每个环境要独立 |
| saga 卡住 | 用 `gm.saga.get` 看 `status` / `last_error` / `attempt`。协调器日志里 `kind=result` 的 `saga: partition skipped an invalid input` 说明完成消息被拒 |
| 战斗卡住 | 房间是否还活着（进程内状态，重启即结束），以及客户端是不是在会话读循环里做了阻塞调用 |

## 9. 限制

- 跨进程没有事务。bus 调用超时后，对面可能已经执行，只能带幂等键重试。
- outbox 里最老的 effect 超过 `dataengine.outbox.max_oldest_age` 还没投递出去，进程会 fail-stop，积压不会静默增长。
- Mongo 步骤和 effect 消费者里的外部动作不受框架的“至多一次”保护。下游要按 `RequestID` 去重。
- 原生步骤只能用于本身就是一笔 Nest 事务的步骤，不能修改 Remote 实体。调用别的服务的步骤要用 Mongo 步骤。
- 补偿被拒绝后，saga 停在 `manual_required`，框架不会自己恢复，需要运维介入。
- lockstep 房间是进程内状态。进程重启，正在进行的战斗就结束了。
