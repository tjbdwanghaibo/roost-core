# checkin

每日签到。每名玩家每个业务日可以签到一次，奖励是金币，连续签到的天数越多奖励越高。

```sh
roost module add checkin
```

依赖 [wallet](../wallet/README.md)，安装时会一起装上。工程需要 `nest` Mod，实体必须叫 `Player`。没有模块依赖它。装了 task 时两者有联动，见[和其他模块配合](#和其他模块配合)。

## 规则

**业务日**是按部署配置的业务时区和每日重置时刻划分的一天，由框架的 `clock.BusinessDay` 计算，缺省在 UTC 零点切日。时区和重置时刻是部署配置 `time.business_timezone`、`time.business_day_start`，不属于本模块。

- 每个业务日至多成功签到 1 次。同一天再签返回 `checkin_done`，不写任何字段。
- 上一次签到是昨天，连续天数加 1。否则连续天数从 1 重新计。
- 连续第 n 天发 `10 × min(n, 7)` 金币。
- “昨天”按日历算：取今天业务日起点之前那一刻所在的业务日。不按固定 24 小时往回推，因为夏令时切换那天不是 24 小时。
- 进度、金币和事件监听的写入在同一笔 Nest 事务里。任何一步被拒绝，全部一起回滚。

奖励没有配置表。两个数字是 `game/components/checkin/checkin.go` 里的常量：

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `CheckinBaseReward` | 10 | 第 1 天的金币数 |
| `CheckinStreakCap` | 7 | 倍数封顶 |

## 用法

### 客户端签到

客户端发 `CheckinClaim`，领今天的奖励。请求 `CheckinClaimRequest` 没有字段。签到的是发请求的玩家自己，身份取自登录会话。时间由服务端填，客户端不传。

应答 `CheckinClaimResponse`：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `Code` | int32 | 业务码，成功时是 0 |
| `Reason` | string | 业务码的说明 |
| `Streak` | int32 | 连续天数 |
| `Reward` | int64 | 这一次发的金币 |
| `Balance` | int64 | 发放后的余额 |

请求重发是安全的。“领过没有”记在签到自己的进度里，第二次只会得到 `checkin_done`。

### 客户端显示进度

没有“查询签到进度”的协议。进度在 `PlayerDao.Checkin` 里，随同步下发给玩家本人，字段见[数据](#数据)。

进度只在签到那一次写入时更新。跨天之后、当天签到之前，客户端手里还是上一次的记录，显示前要拿 `LastDay` 和当前业务日比对：

| `LastDay` | 含义 |
| --- | --- |
| 等于今天 | 今天已签 |
| 等于昨天 | 今天还没签，连续天数还作数 |
| 更早 | 连续已断，按 0 显示，下一次签到从 1 计 |

当前业务日由 [servertime](../servertime/README.md) 模块下发，“今天”和“昨天”分别是它的 `Day` 和 `PrevDay`。没装 servertime 时，客户端要按业务时区自己推算。

### 在服务端代玩家签到

已经持有这名 `Player` 的锁时，在自己的 Nest handler 里直接调组件。把 handler 的目标参数声明成 `view.ICheckinEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
result, err := target.Checkin().Claim(nowUnixMilli)
if err != nil {
	return err // 今天签过时是 checkin_done，什么都不会改
}
```

`Claim(nowUnixMilli int64) (CheckinResult, error)` 返回的 `CheckinResult` 带 `Streak`、`Reward`、`Balance`。`nowUnixMilli` 是业务时间。照 `handlerCheckinClaim` 的写法，给 handler 加一个 `nowUnixMilli int64` 参数，Nest 会填上这条消息冻结的业务时间。

没有持锁时，用协议 handler 的生成 Sender，包在 `game/handler/syncsender`：

```go
resp, err := syncsender.NewCheckinClaimSender(client).Sync_CheckinClaim(ctx, playerEntityID, &pb.CheckinClaimRequest{})
```

`playerEntityID` 是这名 `Player` 的完整实体号。模块没有另外提供专给服务端用的 handler。

### 读进度

在持有 `Player` 锁的 handler 里，目标参数声明成 `view.PlayerEntity`，然后读 DAO：

```go
state := target.Dao().GetCheckin()
lastDay, streak, total := state.GetLastDay(), state.GetStreak(), state.GetTotal()
```

读到的同样是上一次签到时写下的值。是否已断签，要按[客户端显示进度](#客户端显示进度)里的表自己比对。

### 签到成功时顺带做别的事

每次签到成功，组件会在 Player 上发布事件 `event.CheckinClaimed`：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `Streak` | int32 | 连续天数 |
| `Reward` | int64 | 这一次发的金币 |
| `Balance` | int64 | 发放后的余额 |
| `NowUnixMilli` | int64 | 这条 Nest 消息冻结的业务时间 |

任务进度、活动计数这类功能不用改 `Claim`。在你自己的组件或 Player 实体上写一个监听：

```go
//roost:listen
func (c *Component) OnCheckinClaimed(ev event.CheckinClaimed) error {
	// 和签到在同一笔事务里、Player 的实体锁内执行
	return nil
}
```

`roost generate` 会登记它。多个监听按 `priority` 和固定规则排序执行。

监听只能改这名 `Player` 的状态，不能发消息，也不能调别的服务。

监听返回错误，这一次签到整笔回滚：奖励、进度和此前监听写的内容都撤销，玩家之后可以再签。不想让签到因为你的功能失败，就在监听里把自己的业务错误吞掉。监听里再 `Publish` 返回的错误必须原样返回。

一个业务日只随成功的签到发布一次。被拒绝的签到不发布。

### 改奖励

- 改数额或封顶：改 `CheckinBaseReward`、`CheckinStreakCap`，或者直接改 `Claim` 里算 `reward` 的那几行。常量可以改名或删掉，测试不引用它们。
- 改成道具或多种奖励：在 `Claim` 里把 `Wallet().Add` 换成同一个实体上别的组件的调用，或者再加一个调用。保持在同一笔事务里。

改了规则，要同时改 `game/handler/checkin_test.go` 里写死样例数字的两条用例：

| 用例 | 写死的内容 |
| --- | --- |
| `TestCheckinFirstClaimPaysTheBaseReward` | 第 1 天的奖励和余额 |
| `TestCheckinConsecutiveDaysGrowTheStreakAndReward` | 逐天的奖励表，样例是 `10, 20, …, 70, 70, 70` |

其余用例拿应答里的 `Reward`、`Balance` 比对，不用改。task 的签到联动用例（`TestWithTaskCheckin*`）也不写死签到奖励。

### 照着写别的每日功能

每日礼包、每日免费抽这类“每天一次”的功能，可以照抄三点：

- 用 `clock.BusinessDay` 切日。
- 把“做过没有”记在自己的状态里，不靠货币模块的去重。
- 用 `clock.DayStart(now).Add(-time.Nanosecond)` 求昨天。

## 数据

状态是 `PlayerDao.Checkin`，类型 `CheckinState`。DAO 标记是 `persist,sync`：落库，并随同步下发给玩家本人。

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `LastDay` | int64 | 最近一次签到的业务日，写成 `YYYYMMDD` 的十进制数，例如 `20261110`。0 表示从未签到 |
| `Streak` | int32 | 连续签到天数，断签后从 1 重新计 |
| `Total` | int32 | 累计签到次数 |

## 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `protocol/def/checkin_claim.go` | 协议 `CheckinClaim` 的定义 |
| `game/controllers/checkin.go` | 协议端点 `HandleCheckinClaim` |
| `game/handler/checkin_claim.go` | Nest handler `handlerCheckinClaim`，协议背后的事务，持久级别是缺省的 `async` |
| `game/components/checkin/checkin.go` | 组件逻辑 `Claim`、类型号 `checkin.CompTypeCheckin`、工厂登记、奖励常量 |
| `game/view/component_checkin.go` | 组件对外的接口 `view.Checkin`、`view.CheckinHolder` 和结果类型 `view.CheckinResult` |
| `game/event/checkin.go` | 事件 `event.CheckinClaimed` |
| `db/def/checkin.go` | 状态类型 `CheckinState` |
| `internal/errors/checkin.go` | 错误码 |
| `game/handler/checkin_test.go` | 模块自带的用例 |

窄实体接口 `view.ICheckinEntity` 由 `roost generate` 生成。

## 错误码

| 码 | 含义 |
| --- | --- |
| `checkin_done` | 这个业务日已经签过 |

## 日志

签到成功并且提交返回之后，端点打一条 Info 日志 `checkin: claim completed`，带 `player_id`、`streak`、`reward`、`balance`。幂等确认可能让这条日志重复出现，所以它不能当资产流水用。

## 和其他模块配合

- wallet：奖励通过同一个 `Player` 上的 `Wallet().Add` 发放，和进度在同一笔事务里。
- 装了 [task](../task/README.md)：签到成功时任务事件 `checkin.claimed` 记 1 次，和签到在同一笔事务里。实现是 task 组件上监听 `event.CheckinClaimed` 的 `OnCheckinClaimed`。
- 装了 servertime：客户端用它下发的 `Day`、`PrevDay` 判断签到进度是否过期。

## 限制

- 没有补签、按月的签到日历、累计签到里程碑奖励、道具奖励和奖励配置表，只发金币。月历式签到和补签需要另写状态结构，不适合在这个模块上改。
- 断签后连续天数从 1 重新计，不保留历史最高值。要显示最高连续天数，自己加字段记。
- 进度只在签到时更新。跨天后客户端和服务端读到的都还是上一次的记录，要按[客户端显示进度](#客户端显示进度)里的表比对当前业务日。
- 判断“今天签过没有”用的是 `LastDay >= 今天`。业务时钟被往回拨之后，在重新走过上次签到那一天之前都不能再签。
- 模块只能装在名为 `Player` 的实体上，文件按 `-template game` 的目录布局写。实体叫别的名字的工程装不了。
- 组件的宿主类型是 `view.PlayerEntity`，不能挂到别的实体上。
- 所有入口都只在持有这名 `Player` 的进程里有效。
- wallet 的 `Apply` 只记最近 128 个键，不能用来保证长期“每天只发一次”。签到靠 `LastDay` 判重，用 `Add` 发奖。改 `Claim` 时保持这个做法。
- handler 用缺省的 `async` 持久级别。整机掉电时，最后一小段已经回复客户端的签到可能丢失。进度和金币在同一笔事务里，会一起丢，玩家可以重新签到。

## 测试

```sh
roost module verify checkin
```

它运行 `./game/handler` 下名字匹配 `^TestCheckin` 的用例。用例使用真实的 Nest 引擎、生成的 DAO 和 Sender、真实的 wallet 组件。提交器是不落盘的替身，业务时钟由用例拨动，按缺省的 UTC 零点切日。

用例不经过真实的数据库和客户端 TCP 链路，也没有覆盖非 UTC 业务时区和夏令时切换当天。代码按日历计算，但你的业务时区不是 UTC 或者有夏令时的话，上线前请自己补用例。
