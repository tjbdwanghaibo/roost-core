# stamina

给玩家加一条按服务器业务时间**惰性恢复**的体力：服务端不启定时器，状态记录上次结算结果，读写时按时间差即时算出当前体力。支持服务端扣减、发放，以及客户端花金币补满。

```sh
roost module add stamina
```

依赖 [wallet](../wallet/README.md) 和 [rules](../rules/README.md)（rules 依赖 enter），安装时会一并装上。工程需要 `nest` Mod、名为 `Player` 的实体和 `-template game` 目录结构。

## 用法

### 在服务端读写、扣减与发放体力

体力组件挂在 Player 上（`stamina.CompTypeStamina`，接口在 `game/view/component_stamina.go`）。在持有 Player 锁的 handler 中（目标声明为 `view.IStaminaEntity` 或 `view.PlayerEntity`）通过 `Stamina()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Current(nowUnixMilli int64) int64` | 只读计算此刻体力，不写字段 |
| `Spend(n, nowUnixMilli int64) (int64, error)` | 扣 `n` 点并返回剩余体力；不足时拒绝，不做部分扣除 |
| `Grant(n, nowUnixMilli int64) (StaminaGrantResult, error)` | 发 `n` 点，可超出上限直到硬顶，超出硬顶部分截断不报错；返回值 `{Granted, Value}` 报告实际增加点数 |
| `Refill(nowUnixMilli int64) (StaminaRefillResult, error)` | 花金币把体力补至上限（`StaminaRefill` 协议调用） |

`nowUnixMilli` 必须传 Nest handler 的业务时间参数，不要用 `time.Now()` 或客户端时间，以保证同事务内时间一致。

```go
_, err := target.Stamina().Spend(cost, nowUnixMilli)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
```

不在该玩家事务里且无需判重时，可用生成的同步 Sender 调 `handlerStaminaGrant`（仅限服务端，无客户端协议）：

```go
result, err := sender.NewStaminaGrantSender(client).Sync_StaminaGrant(ctx, playerEntityID, amount)
```

### 消耗体力时顺带做别的事

`Spend` 成功后在同一笔事务内发布 `event.StaminaSpent{Amount, NowUnixMilli}`（`Grant` 和 `Refill` 不发布）：

```go
//roost:listen
func (c *Component) OnStaminaSpent(ev event.StaminaSpent) error {
	// 与消耗同事务执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时整笔事务回滚。

### 让客户端补满与显示当前体力

客户端发 `StaminaRefill` 协议（无请求字段，价格按当日第几次购买由服务端决定）：

- 体力已满（含自然恢复刚好满）返回 `stamina_full`；今日次数用尽返回 `stamina_refill_limit`；金币不足返回 `wallet_short`。
- 扣金币与补体力同事务提交；价格为 0 时不调用 wallet。
- 补满后恢复时钟停止（`SettledAt` 归 0），原不足一个周期的零头作废，下次消耗起重新计时。
- 当日购买次数按业务日（默认 UTC 零点）惰性清零。

自然恢复不推送同步。客户端需用服务器业务时间 `now`（Unix 毫秒，装了 servertime 时用 `NowUnixMilli` 加单调时钟增量，切勿用设备时间）和规则快照 `StaminaRulesPush` 里的上限与恢复周期，按以下与服务端一致的公式推算当前体力：

```text
Value >= Max                               当前体力 = Value
否则，RegenMillis <= 0 或 now <= SettledAt  当前体力 = Value
否则 n = (now - SettledAt) / RegenMillis（整除）
     当前体力 = min(Max, Value + n)
     未满时，距下一点还剩 RegenMillis - (now - SettledAt) % RegenMillis 毫秒
```

显示今日已买次数前，先拿 `RefillDay` 与 servertime 下发的当前业务日 `Day` 比较；`RefillDay` 更早则按 0 显示。规则若随等级变化，升级后客户端需用 `RulesGet` 补取一次规则快照。

## 配置与自定义规则

默认配置声明在 `game/components/stamina/stamina_config.go`，安装时写入业务服务配置的 `stamina:` 段，支持 `--check-config` 和 `roost config check`（全部键最小值 0，跨键校验 `hard_cap >= max` 与 `regen_interval` 为整毫秒）：

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `stamina.max` | `100` | 自然恢复与金币补满上限 |
| `stamina.hard_cap` | `999` | 发放硬顶，不能低于 `stamina.max` |
| `stamina.regen_interval` | `5m` | 恢复 1 点耗时（整毫秒）；0 表示不自然恢复 |
| `stamina.refill_daily_limit` | `3` | 每业务日可补满次数；0 表示禁止购买 |
| `stamina.refill_price_step` | `50` | 当日第 n 次补满花费 n 倍步长（缺省 50、100、150）；0 表示免费 |

需要让上限随等级成长、接入配置表或自定义价格曲线时，修改 `game/components/stamina/rules.go` 中的 `staminaRules()` 和 `staminaRefillPrice(nth int32)`（两者均为组件方法，可读取同一 Player 上的其他组件；价格只取决于当日第几次，与缺口点数无关）。不要修改 `stamina.go` 中的 `staminaSettle` 和 `write`、DAO store 键及错误码值。

## 协议、数据、错误码与日志

协议：

| 协议 | 请求 | 应答 / 推送 | 说明 |
| --- | --- | --- | --- |
| `StaminaRefill` | `StaminaRefillRequest{}` | `StaminaRefillResponse{Code, Reason, Value, Cost, Balance, RefillCount}` | 花金币补满体力 |
| `StaminaRules` | 无 | `StaminaRulesPush{Max, HardCap, RegenMillis, RefillDailyLimit}` | 不单独发送，嵌入 rules 规则快照 |

数据（`db/def/stamina.go`，`PlayerDao.Stamina`，store 键 `stamina`，落库且仅本人同步）：

| 字段 | 含义 |
| --- | --- |
| `Value` | 上次结算后的体力（不为负，发放可超上限直至硬顶） |
| `SettledAt` | 恢复时钟起点（Unix 毫秒）；不低于上限时为 0 |
| `RefillDay` | 最近一次补满的业务日（YYYYMMDD 十进制，如 20261110；0 表示从未买过） |
| `RefillCount` | `RefillDay` 当日已买次数 |

零值状态按公式即为满体力（前提是 `regen_interval > 0`），新玩家无需初始化。

错误码（`internal/errors/stamina.go`）：`stamina_invalid`（点数非正）、`stamina_short`（体力不足）、`stamina_full`（体力已满）、`stamina_refill_limit`（今日补满次数用尽）；金币不足透出 `wallet_short`。

日志：`game/controllers/stamina.go` 在补满提交返回后记 Info 日志 `stamina: refill completed`（含 `player_id`、`cost`、`refill_count`、`value`、`balance`），不能当资产流水对账。

## 和其他模块配合

- rules（`stamina/with/rules`）：以名称 `stamina` 登记规则导出，在 Player 锁内只读输出 `StaminaRulesPush`。
- task（`task/with/stamina`）：监听 `event.StaminaSpent`，同事务为任务事件 `stamina.spent` 计入消耗点数。
- wallet：`Refill` 付费走 `Wallet().Add`，会触发一次 `event.WalletSpent`（装了 task 时记 1 次 `wallet.spent`）。

## 测试

```sh
roost module verify stamina
```

自带用例使用真实 Nest 引擎、生成 DAO/Sender、可控时钟与内存提交器，不经过真实 TCP、MongoDB 和 WAL。

## 限制

- 仅有一条体力，无客户端直接扣体力协议（消耗由服务端玩法在自身 handler 中调用 `Spend`），也不主动推送“体力回满”通知。
- `Spend`、`Grant` 与 `handlerStaminaGrant` 均不判重，重发会重复生效；需“只发一次”时调用方须在同事务自建去重标记。
- `Grant` 超过硬顶部分静默截断，在意溢出的调用方须检查返回的 `Granted`。
- `StaminaRefill` 不带请求键：紧随其后的重发因体力已满返回 `stamina_full`，但若两次请求间消耗过体力，重发会被当作新购买再次扣费。
- 业务时间回拨时不恢复也不倒扣，待时间重新越过 `SettledAt` 后恢复；业务日回拨时不清零已买次数。
- 规则在每次读写时即时生效：调高上限会让已满玩家立刻到达新上限，调低上限则保留超额体力但停止恢复；若客户端未同步新规则，前端推算会与服务端判定不一致。
- `stamina.regen_interval` 设为 0（不自然恢复）时，新玩家初始零值体力为 0 而非满体力。
- 配置文件只能为全服设统一数值，按玩家动态变化须修改 `rules.go` 代码。
- 所有入口仅在持有该 Player 的进程内有效。
