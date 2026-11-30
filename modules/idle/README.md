# idle

挂机收益。玩家每次点“领取”，服务器按上一次结算到现在过了多久算出金币，经 wallet 发到账上。没有定时器，也不看玩家是否在线，适合只有一条产出线的离线收益或放置收益。

```sh
roost module add idle
```

依赖 wallet，安装时会一起装上。还需要 nest Mod。没有别的模块依赖它，它和别的模块之间也没有联动。

## 用法

### 客户端领取

协议 `IdleClaim` 是一问一答，定义在 `protocol/def/idle_claim.go`。玩家身份取自已认证的会话，请求里不用带玩家号。

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `IdleClaimRequest` | `Sequence` | 领取序号，从 1 开始，每次新的领取加 1 |
| `IdleClaimResponse` | `Code`、`Reason` | 错误码和原因，成功时 `Code` 为 0 |
| | `Reward` | 这次发了多少金币 |
| | `Balance` | 到账后的余额 |
| | `SettledAt` | 已经结算到的服务器时刻，Unix 毫秒 |
| | `Sequence` | 这次领取的序号 |
| | `Capped` | 是否触到了时间上限或金额上限 |

请求里只有序号。时间、离线时长和奖励数额都由服务器决定，客户端传不进来。

序号这样用：

1. 第一次发 `Sequence=1`。这一次只建立计时起点，`Reward` 为 0，建档之前的时间不算。
2. 之后每次新的领取，用上次成功的序号加 1。当前序号在自身同步视图的 `Idle.Sequence` 里。
3. 请求超时了，先用同一个序号重试。那一次如果已经成功，服务器返回原回包，不会再结算一遍。如果没有成功，这次重试按正常领取结算。

更旧的序号和跳号都会被拒绝，返回 `idle_sequence`。

### 在服务端代码里结算

组件 `Idle()` 挂在 Player 上，只有一个方法：

| 方法 | 作用 |
| --- | --- |
| `Claim(sequence, nowUnixMilli int64) (IdleResult, error)` | 按 `nowUnixMilli` 结算并发金币。返回 `IdleResult{Reward, Balance, SettledAt, Sequence, Capped}` |

在自己的 Nest handler 里，把目标参数声明成 `view.IIdleEntity`，再声明一个 `nowUnixMilli int64` 参数。参数名必须是 `nowUnixMilli`，Nest 生成的分发包装按这个名字把这条消息冻结的业务时间（毫秒）填进去，客户端传不进来：

```go
result, err := target.Idle().Claim(sequence, nowUnixMilli)
if err != nil {
	return nil, err // 原样返回，让整笔事务回滚
}
```

`Claim` 只能在持有 Player 锁的 Nest 事务里调用。发金币、前移游标、记序号、写回执在同一笔事务里。钱包溢出或提交被拒时全部回滚，之后可以用同一个序号重试。

只想读当前游标和序号时，读 `PlayerDao.Idle`。

模块自带的入口是这几个：

| 入口 | 文件 | 说明 |
| --- | --- | --- |
| 组件 `Idle()` | `game/components/idle/idle.go` | 逻辑、类型号 `idle.CompTypeIdle` 和工厂登记。对外接口在 `game/view/component_idle.go` |
| 结算函数 `idleAccrue(last, now, rules)` | `game/components/idle/idle.go` | 按整周期数一次算出收益，不逐秒循环 |
| Nest handler `handlerIdleClaim` | `game/handler/idle_claim.go` | `rollback=undo`，持久级别用缺省的 async |
| 端点 `HandleIdleClaim` | `game/controllers/idle.go` | 把客户端请求直接分发给上面的 handler |

模块不挂进入游戏的钩子。领取成功后没有钩子，也不发事件。

### 改速率和上限

规则不在配置表里，是工程的业务文件 `game/components/idle/rules.go`。改 `idleRules()` 的返回值就行：

```go
func (component *Component) idleRules() IdleRules {
	return IdleRules{PeriodMillis: 60000, CoinsPerPeriod: 1, OfflineCapMillis: 28800000, RewardCap: 480}
}
```

| 字段 | 缺省值 | 含义 |
| --- | --- | --- |
| `PeriodMillis` | 60000 | 一个周期的毫秒数 |
| `CoinsPerPeriod` | 1 | 每个周期发多少金币 |
| `OfflineCapMillis` | 28800000 | 最多累计多长时间，缺省 8 小时 |
| `RewardCap` | 480 | 一次领取最多发多少金币 |

`idleRules()` 是组件的方法，可以读同一个 Player 上别的组件。要按玩家等级给不同规则，在这里判断后返回。

规则要满足四条：`PeriodMillis`、`CoinsPerPeriod`、`RewardCap` 都是正数，`OfflineCapMillis` 不小于 `PeriodMillis`。不满足时，建立起点之后的每次新领取都返回 `idle_rules`。

### 发别的资源

改 `game/components/idle/idle.go` 里 `Claim` 的 `Wallet().Add(reward)` 那一步。新的发放要和游标、序号、回执留在同一笔事务里。

改 `Claim` 时保留两处写法：

- 执行顺序：先判断当前序号的重放，再检查序号，然后结算，最后在同一笔事务里写游标和回执。
- `idleAccrue` 里先和金额上限比较，再做乘法。这是为了时间跨度极大时不溢出。

### 进入游戏时自动结算

自己写一个 Nest handler 调 `Idle().Claim`。这时序号由服务端决定，要和客户端约定好谁来推进序号，否则客户端下一次领取会对不上。

## 结算规则

收益只看两次结算之间的业务时间。业务时间由 Nest 在消息开始执行时冻结，见[时间](../../docs/framework/guide/10-time.md)。

| 情形 | 结果 |
| --- | --- |
| 第一次领取 | 只记下起点，`Reward` 为 0 |
| 没到上限 | 按整周期数发放。不满一个周期的零头留给下一次，游标只前移整周期数 |
| 过去的时间达到 `OfflineCapMillis`，或金币达到 `RewardCap` | `Capped` 为 true，金币最多发到 `RewardCap`。游标直接推到当前时刻，超出的时间和零头都丢弃 |
| 重发当前序号 | 返回那一次的原回包，不再结算，隔多久都一样 |
| 更旧的序号、跳号、非正数 | 拒绝，返回 `idle_sequence` |
| 业务时钟早于上次结算时刻 | 拒绝，返回 `idle_clock_back`，什么都不写 |

按缺省规则，每 60 秒 1 金币，最多累计 8 小时或 480 金币。

规则改了以后，新规则对还没结算的整个区间生效，包括改之前已经过去的时间。已经领取的结果不重算。

## 让客户端连上

客户端要从自身视图读 `Idle.Sequence`，所以模块需要玩家 TCP 接入和自身视图。工程里还没有时，安装器会替你执行 `roost add transport tcp`，并打开 `access.player.self_sync`。已经有的不会重复做。

真实客户端要连上，还有三件事要自己做：

1. 实现 `internal/access/player/tcp/auth.go`。生成的缺省实现拒绝所有连接。
2. 运行 `roost config enable player-tcp`。
3. 准备建档的入口。可以装 [enter](../enter/README.md) 模块，也可以用自己的进入流程。

## 数据

状态类型定义在 `db/def/idle.go`，大小固定，不随领取次数增长。

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Idle`（`IdleState{Initialized, SettledAt, Sequence}`） | 是否已建立起点、结算游标、最后成功的序号 | 是 | 是，只有玩家本人可见 |
| `PlayerDao.IdleReceipt`（`IdleReceipt{Reward, Balance, SettledAt, Capped}`） | 最后一次成功领取的完整回包，用来应答重发 | 是 | 否 |

## 错误码

定义在 `internal/errors/idle.go`。

| 码 | 含义 |
| --- | --- |
| `idle_sequence` | 序号不是下一个：更旧、跳号、非正数，或者序号已经用到 int64 上限 |
| `idle_clock_back` | 业务时钟早于上次结算时刻 |
| `idle_rules` | 规则不合法，或者业务时间不合法 |

金币余额溢出时，原样返回 wallet 的错误码。见 [wallet](../wallet/README.md) 的“错误码”一节。

## 日志

日志写在 `game/controllers/idle.go`。

| 时机 | 级别 | 消息 | 字段 |
| --- | --- | --- | --- |
| 领取成功 | Info | `idle: claim completed` | `player_id`、`sequence`、`reward`、`balance`、`capped` |
| 时钟回拨被拒 | Warn | `idle: clock moved backwards` | `player_id` |

成功日志在提交返回之后才写。重发当前序号也会成功，所以同一次领取可能记多条。

## 限制

- 不区分在线和离线。在线停留的时间同样累计，想只算离线时间要自己改结算。
- 只发 wallet 的金币，只有一条收益线。没有多货币、多条产线、生产队列、加速道具和按时段分段的规则。多建筑各自产出、带队列和加速的放置游戏，要自己为每条产线建模，惰性结算和序号防重放的写法可以照搬。
- 没有收益预览协议。客户端要显示“可领取多少”，只能按规则自己估算。
- 协议不回答“现在是第几号”。序号不对只返回 `idle_sequence`，客户端要从自身视图的 `Idle.Sequence` 取当前序号。
- 只保存最后一次领取的回执。重发只对当前序号有效，更旧的序号一律拒绝。
- 封顶时超出的时间和零头会丢弃。想让玩家少损失，把 `OfflineCapMillis` 和 `RewardCap` 调大。
- 改规则会影响还没领取的全部时间，包括改之前已经过去的那一段。要按新旧规则分段结算，需要自己记下规则生效的时刻。
- 业务时钟回拨到上次结算之前时，领取会被拒绝。等业务时钟走过上次结算时刻后才能再领。
- 一次领取只改一个 Player。要同时改别的实体，用多实体 handler、Remote 实体或 Saga 来写。
- 成功日志可能重复，不能当金币流水。要对账请自己记流水。
- 整机掉电时，最后一小段已经回复客户端的领取可能丢失。游标、序号和金币会一起丢，那段时间之后可以重新领取，不会多发。客户端重连后要从自身视图重新读 `Idle.Sequence`。

## 测试

```sh
roost module verify idle
```

模块自带的用例使用正式的协议、controller 和 Nest，提交用替身提交器，不经过真实存储和真实 TCP。
