# stamina

给玩家加一条体力：随时间恢复到上限，服务端功能可以扣、可以发，客户端可以花金币补满。

```sh
roost module add stamina
```

依赖 wallet 和 rules，rules 又依赖 enter，装 stamina 时会把它们一起装上。还需要 nest Mod、名为 `Player` 的实体，以及 `-template game` 的目录结构。目前没有别的模块依赖它。

体力的恢复是**惰性恢复**：服务端不用定时器逐点加体力。状态里存的是上一次结算的结果，每次读写时按“距上次结算过了多久”现算出此刻的体力。

## 用法

体力是挂在 Player 上的一个组件，类型号 `stamina.CompTypeStamina`，逻辑在 `game/components/stamina/stamina.go`。对外接口是 `game/view/component_stamina.go` 里的 `view.Stamina`。在已经锁住 Player 的 handler 里，通过 `Stamina()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Current(nowUnixMilli int64) int64` | 读这一刻的体力。只读，不写任何字段 |
| `Spend(n, nowUnixMilli int64) (int64, error)` | 扣 `n` 点，返回扣完的体力。不够就拒绝，不会有多少扣多少 |
| `Grant(n, nowUnixMilli int64) (StaminaGrantResult, error)` | 发 `n` 点。可以超过上限，直到硬顶，超出硬顶的部分截掉 |
| `Refill(nowUnixMilli int64) (StaminaRefillResult, error)` | 扣金币把体力补到上限。`StaminaRefill` 协议用的就是它 |

`nowUnixMilli` 一律传所在 Nest handler 的最后一个参数，也就是这条消息冻结的业务时间。不要传 `time.Now()`，也不要传客户端给的时间。这样同一笔事务里的几次调用看到的是同一个时刻。

`Spend` 和 `Grant` 都不判重，调一次算一次。

### 在玩家自己的 handler 里扣体力

把 handler 的目标参数声明成 `view.IStaminaEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。先做完自己的检查，再扣体力，再写自己的状态：

```go
_, err := target.Stamina().Spend(cost, nowUnixMilli)
if err != nil {
	return err // 体力不够时什么都不会改。错误要原样返回，让整笔事务回滚
}
```

任何一步返回错误，整笔事务回滚，体力也会退回去。模块库里没有现成的玩法调用 `Spend`，副本之类要扣体力的玩法由工程自己接。

### 发体力

调用方自己记着“这一次发过没有”时（邮件附件、订单、任务奖励），在自己的 handler 里先判自己的状态，再发：

```go
result, err := target.Stamina().Grant(n, nowUnixMilli)
```

`StaminaGrantResult{Granted, Value}` 里的 `Granted` 是实际加上的点数。被硬顶截掉一部分时它小于 `n`，已经在硬顶时它是 0。截断不报错，所以要自己检查 `Granted`。

不在这名玩家的事务里、也不需要判重时，用生成的 Sender：

```go
result, err := sender.NewStaminaGrantSender(client).Sync_StaminaGrant(ctx, playerEntityID, amount)
```

返回的 `result` 和 `Grant` 一样是 `StaminaGrantResult`，同样要检查 `Granted`。

它调的是 Nest handler `handlerStaminaGrant`（`game/handler/stamina_grant.go`）。这个入口没有协议和端点，只给服务端用，客户端调不到。重发会多发。

### 让客户端花金币补满

客户端发 `StaminaRefill`，请求里没有字段。价格由服务端按当日第几次购买决定，客户端不传价格，也不传时间。对应的 Nest handler 是 `handlerStaminaRefill`（`game/handler/stamina_refill.go`）。

补满会在以下情况被拒绝，被拒时不改体力，也不扣金币：

- 此刻的体力已经不低于上限，包括刚好靠自然恢复满了的：`stamina_full`。
- 今天的购买次数用完：`stamina_refill_limit`。
- 金币不够：wallet 模块的 `wallet_short`。

扣金币和补体力在同一笔事务里，提交被拒时一起回滚。扣金币走 `Wallet().Add`，不留回执。价格为 0 的那一次不调钱包。

“今天”指业务日，由部署配置的业务时区和每日重置时刻决定，缺省是 UTC 零点。次数按业务日惰性清零：存着的 `RefillDay` 比今天早时，这次购买把它改成今天，次数从 0 算起。

补满之后恢复时钟停下。之前攒下的不足一个周期的时间作废，下一次消耗时重新计时。

### 消耗体力时顺带做点别的

每次 `Spend` 成功，组件会在 Player 上发布事件 `event.StaminaSpent{Amount, NowUnixMilli}`（`game/event/stamina.go`）。`Amount` 是实际扣掉的点数。在你自己的组件或 Player 实体上写一个监听：

```go
//roost:listen
func (c *Component) OnStaminaSpent(ev event.StaminaSpent) error {
	// 在 Player 锁内、和消耗同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时，`Spend` 会返回这个错误。调用方要把它一路返回给 Nest，让整笔事务回滚。`Grant` 和 `Refill` 不发布这个事件。

### 在客户端显示体力

自然恢复不产生任何推送，同步只在消耗、发放、补满这些写入时发生。所以客户端不能直接显示同步下来的 `Value`，要用当前业务时间 `now`（Unix 毫秒）按下面的公式推算。服务端每次读写用的也是这个公式。

```text
Value >= 上限                              当前体力 = Value
否则，恢复周期 <= 0 或 now <= SettledAt     当前体力 = Value
否则 n = (now - SettledAt) / 恢复周期（整除）
     当前体力 = min(上限, Value + n)
     还没满时，距下一点还有 恢复周期 - (now - SettledAt) % 恢复周期 毫秒
```

`now` 用服务器的业务时间，不用设备时间。装了 servertime 时，它是下发的 `NowUnixMilli` 加上收到之后单调时钟走过的毫秒数。业务时间可能带 `time.logic_offset`。

上限和恢复周期不在体力状态里。rules 模块在玩家进入时把它们作为 `StaminaRulesPush` 推下来，客户端也可以用 `RulesGet` 补取。规则随等级变化时，升级后要补取一次。

显示今日剩余购买次数时，拿 `RefillDay` 和当前业务日比。servertime 下发的 `Day` 就是当前业务日。`RefillDay` 更早时按 0 次显示。

## 调整规则

### 改数值

数值写在业务服务配置 `configs/service/config.<服务>.yaml` 的 `stamina:` 段里，安装时会写进去。键声明在 `game/components/stamina/stamina_config.go`：

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `stamina.max` | `100` | 自然恢复和花金币补满能到的上限 |
| `stamina.hard_cap` | `999` | 发放能到的硬顶，不能低于 `stamina.max` |
| `stamina.regen_interval` | `5m` | 恢复 1 点要的时间，必须是整毫秒。0 表示不自然恢复 |
| `stamina.refill_daily_limit` | `3` | 每个业务日能花金币补满的次数。0 表示不开放购买 |
| `stamina.refill_price_step` | `50` | 当日第 n 次补满花 n 倍，缺省就是 50、100、150。0 表示免费 |

所有键最小值都是 0。`--check-config` 和 `roost config check` 会按声明和跨键规则检查写错的值。配置在进程启动时装载一次，模块自带的用例按缺省值跑。

规则在每次读写时取一次，改了立刻对所有玩家生效，不用迁移存档。调高上限时，原来已满的玩家会直接到新上限。调低上限时，超出的体力不扣，只是不再恢复。

客户端推算体力要用同一份上限和恢复周期。服务端改了而客户端没拿到新规则，显示的体力就会和服务端判定的不一致。

### 让规则随玩家变化

上限随等级成长、接自己的配置表、改价格曲线，都改 `game/components/stamina/rules.go`。这个文件归工程所有，里面有两个函数：

| 函数 | 作用 |
| --- | --- |
| `staminaRules() StaminaRules` | 返回这名玩家当前适用的 `StaminaRules{Max, HardCap, RegenMillis, RefillDailyLimit}`，缺省就是配置里的数 |
| `staminaRefillPrice(nth int32) int64` | 返回当日第 `nth` 次（从 1 起）补满的价格。返回值不为正就是免费 |

只改函数体。文件头注释里有接配置表和读 profile 等级的写法。两个函数都是组件的方法，可以通过 `component.owner` 读到同一个玩家的别的组件。

价格只和当日第几次购买有关，和补多少点无关。差 1 点没满也是这个价。

不要改 `game/components/stamina/stamina.go` 里的 `staminaSettle` 和 `write`，客户端的推算公式和它们是同一份。也不要改 `StaminaState` 的 store 键和错误码的码值。

## 协议

| 协议 | 请求 | 应答 / 推送 | 说明 |
| --- | --- | --- | --- |
| `StaminaRefill`（`protocol/def/stamina_refill.go`） | `StaminaRefillRequest{}` | `StaminaRefillResponse{Code, Reason, Value, Cost, Balance, RefillCount}` | 花金币补满。`Value` 是补满后的体力，`Cost` 是这次花的金币，`Balance` 是花完的余额，`RefillCount` 是今天已买的次数，含这一次 |
| `StaminaRules`（`protocol/def/stamina_rules.go`） | 无 | `StaminaRulesPush{Max, HardCap, RegenMillis, RefillDailyLimit}` | 不单独发送，作为 rules 模块规则快照里的一项下发 |

没有“消耗体力”的客户端协议。消耗由服务端别的功能在自己的事务里调。

付费补满成功后，`game/controllers/stamina.go` 用 `slog.InfoContext` 记一条日志，带花费、次数、体力和余额。日志在提交返回后才写，重发确认可能重复记，不能当资产流水。`Spend` 不记日志，`Grant` 截断了多少由调用方自己记。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Stamina`（`StaminaState{Value, SettledAt, RefillDay, RefillCount}`，`db/def/stamina.go`） | 体力状态 | 是 | 是，只有玩家本人可见 |

| 字段 | 含义 |
| --- | --- |
| `Value` | 上次结算后的体力，不为负。被发放时可以超过上限，最多到硬顶 |
| `SettledAt` | 恢复时钟的起点，Unix 毫秒。不足一个周期的时间留在它之后。体力不低于上限时它是 0，时钟停着 |
| `RefillDay` | 最近一次补满所在的业务日，形如 `20261110` 的十进制数。0 表示从没买过 |
| `RefillCount` | `RefillDay` 那天已经买过的次数 |

从没写过体力的玩家是零值，按公式就是满体力，新玩家不用初始化。

## 错误码

码值在安装时从 `roost.yaml` 的 `ids.errcode` 分配，定义在 `internal/errors/stamina.go`：

| 码 | 含义 |
| --- | --- |
| `stamina_invalid` | 点数不是正数 |
| `stamina_short` | 体力不够 |
| `stamina_full` | 体力已满，不能买补满 |
| `stamina_refill_limit` | 今天的购买次数用完了 |

补满时金币不够，返回的是 wallet 模块的 `wallet_short`。

## 和其他模块配合

- rules（依赖，自动装上）：通过 `stamina/with/rules` 登记名为 `stamina` 的规则，在 Player 锁内把 `staminaRules()` 的结果编码成 `StaminaRulesPush` 放进规则快照。只读，不结算也不写状态。
- task：通过 `task/with/stamina`，task 组件监听 `event.StaminaSpent`，每次成功消耗给任务事件 `stamina.spent` 记实际消耗的点数，和消耗在同一笔事务里。
- wallet（依赖）：`Refill` 扣款走 `Wallet().Add`，会发布 wallet 的扣款事件 `event.WalletSpent`。装了 task 时，一次付费补满会给 `wallet.spent` 记 1 次。

## 测试

```sh
roost module verify stamina
```

模块自带的用例使用真实的 Nest 引擎和生成的 DAO、Sender，时钟可控，提交器是不落盘的替身，不经过真实的 TCP、MongoDB 和 WAL。

## 限制

- 客户端不能直接扣体力。没有消耗体力的客户端协议，要扣体力的玩法在服务端自己的 handler 里调 `Spend`。
- 只有一条体力。要多种体力或行动点各自恢复，需要另写模块，可以照搬 `staminaSettle` 的惰性结算写法。
- 自然恢复不推送。客户端要按公式和服务器业务时间自己推算，不能直接显示同步下来的 `Value`。
- 服务端不发“体力回满”的通知。需要这种提醒时要自己做。
- `Spend` 和 `Grant` 不判重，`handlerStaminaGrant` 重发会多发。需要“只发一次”时，调用方在自己的状态里记下已经发过，再调 `Grant`。
- `Grant` 超过硬顶的部分静默丢掉。调用方不看 `Granted` 就会少发。
- 补满协议不带请求键。紧接着的重发会得到 `stamina_full`，不会重复扣钱。但两次之间又消耗过体力的重发，会被当成新的一次购买扣钱。
- 跨业务日后没有新购买时，`RefillCount` 仍是前一天的数。客户端要先比对 `RefillDay` 和当前业务日。
- 业务时间往回拨时，体力不恢复也不倒扣，要等业务时间重新走过 `SettledAt` 才继续恢复。业务日回拨时购买次数不清零。
- 调高上限会让所有已满的玩家立刻到新上限。调低上限时超出的体力会保留。
- `stamina.regen_interval` 为 0 时不自然恢复，这时新玩家的体力是 0，不是满的。
- 规则要按玩家变化（按等级、接配置表），只能改 Go 写的 `rules.go`。配置文件只能给所有玩家设同一组数。
- 价格为 0 的免费补满只在组件包里用替身宿主测过，没有经过 Nest 的场景覆盖。要开免费档时，先在自己的工程里补一条用例。
- 所有入口都只在持有这名 Player 的进程里有效。
