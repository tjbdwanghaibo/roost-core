# quota

给玩家加限次：每日、每周或终身最多做几次。规则写在一张配置表里，几个玩法引用同一条规则时，扣的是同一名玩家的同一份次数。玩家之间互不影响。

```sh
roost module add quota
```

没有模块依赖。它带一张配置表，需要 configdata，工程里还没有时安装器会补上。

这个模块只把组件挂在 Player 上。要给联盟一份全体成员共享的次数，再装 [quota_alliance](../quota_alliance/README.md)，它会把 quota 一起装上。只装 alliance 和 quota 不会让联盟有次数。

## 用法

在 `configs/table/quota.csv` 里写一条规则，然后运行 `roost generate`。下面这条是“每个玩家每业务日 5 次”：

```csv
id,scope,period,limit
1,player,daily,5
```

在玩法的 handler 里按规则 ID 扣次数：

```go
//roost:nest rollback=undo
func handlerBuyLimited(target view.IQuotaEntity, n int64) error {
	if err := target.Quota().Consume(1, n); err != nil {
		return err
	}
	// 同一笔事务里的其它修改写在这里。后面返回错误时，次数一起退回
	return nil
}
```

额度是挂在 Player 上的一个组件，通过 `Quota()` 拿到。规则 ID 和数量都是 `int64`。

| 方法 | 作用 |
| --- | --- |
| `Remaining(ruleID int64) (int64, error)` | 读这条规则本期还剩多少。只读 |
| `Check(ruleID, amount int64) error` | 看 `amount` 现在够不够扣。只读，不预留 |
| `Consume(ruleID, amount int64) error` | 检查并扣除，一步完成。`amount` 是正数且不超过剩余量才会写入 |

### 扣次数

直接调 `Consume`，不用先 `Check`。它自己会检查，不够时返回 `quota.ErrLimit`，什么都不改。

调用的地方要满足两个条件，否则返回 `quota.ErrHost`，不修改数据：

- 当前 Nest handler 锁住的就是这个玩家。`Remaining` 和 `Check` 也有这条要求。
- handler 声明了 `rollback=undo`。不写 `rollback` 时缺省是 `state`，只写了 `durability=memory` 时是不回滚。这两种情况 `Consume` 都会拒绝。

handler 的目标参数声明成 `view.IQuotaEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。装了 quota_alliance 之后，组件挂在两种实体上，归属不同服务，收 `view.IQuotaEntity` 的 handler 要在 `//roost:nest` 里写明 `target=<实体>`。

`Consume` 返回的错误要原样返回给 Nest，让整笔事务回滚。扣次数之后的业务失败时也一样返回错误，次数会和其它修改一起退回。事务回滚只撤销 DAO 里的修改，已经发出去的外部调用撤不回来。

### 几个玩法共用一条规则

让它们用同一个规则 ID 调 `Consume`，不要各自建计数器。比如商店和活动都调 `Consume(1, n)`，两边加起来每业务日最多 5 次。

### 只查不扣

`Remaining` 和 `Check` 不写任何数据，也不预留次数。`Check` 通过之后，次数仍然可能被别的请求先扣掉，真正扣的时候以 `Consume` 的结果为准。

规则不存在，或者规则不属于这种宿主时，`Remaining` 返回错误。这时不要把它当成“不限次”。

### 处理客户端重发

`Consume` 不判重，成功调用几次就扣几次。请求可能重发时，在同一个 handler 里先查你自己记的“这一笔做过没有”，没做过再调 `Consume`，并把这条记录和次数在同一笔事务里一起提交。

## 配置表

`configs/table/quota.csv` 的每一行是一条规则。改完运行 `roost generate`。

| 列 | 取值 | 含义 |
| --- | --- | --- |
| `id` | `1` 到 `4096`，全表唯一 | 规则 ID，调用方法时传它 |
| `scope` | `player` 或 `alliance` | 规则给哪种宿主用 |
| `period` | `daily`、`weekly`、`lifetime` | 多久换一期 |
| `limit` | `0` 到 int64 上限 | 每期上限。`0` 表示暂时不让消费 |

模块自带两行示例：规则 1 是 Player 每业务日 5 次，规则 2 是联盟每业务周 20 次。`scope=alliance` 的规则在 Player 上用不了，会返回 `quota.ErrRule`。

三种周期的换期时刻：

| `period` | 什么时候换期 |
| --- | --- |
| `daily` | 进入下一个业务日。业务日由进程配置 `time.business_timezone` 和 `time.business_day_start` 划分 |
| `weekly` | 进入下一个业务周的周一，时刻和业务日换日相同。按日历算，不按 168 小时算 |
| `lifetime` | 不换期 |

`time.business_timezone` 缺省 `UTC`，`time.business_day_start` 缺省 `00:00`。

时间取服务端处理这条消息时的 `fctx.Now()`，客户端传不了时间。一条消息处理期间，时间和配置表都是固定的，中途不会换期。

## 换期和改表

换期不靠定时器。新的一期第一次成功消费时，才把新期次和已用数写进存档。查询跨了期也不写数据，被拒绝的调用不会创建记录。

上线后可以热更 `limit`：

- 调低上限后，剩余量最少降到 0。已经用掉的数不会清掉，再调高时仍然按真实已用数计算。
- 把一条规则从表里删掉，玩家身上的记录还在。之后用同一个 ID 和同一个周期加回来，已用数接着算。

`id`、`scope`、`period` 上线后不要改，旧 ID 也不要拿去做别的用途。要换周期就用一个新 ID。玩家身上已有的记录和表里的周期对不上时，三个方法都返回 `quota.ErrState`。

服务器时钟被往回调时，沿用最后一次成功消费所在期次的已用数，不会退回更早的期次。时钟追平后也不会多给一期次数。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Quota`（`QuotaBook{Entries}`） | 规则 ID 到 `QuotaEntry{Period, Window, Used}` 的表 | 是 | 否 |

每条消费过的规则有一条记录。`Period` 是写入时的周期，`Window` 是所在的业务日或业务周的周一，终身规则是 0，`Used` 是这一期的已用数。

## 错误

方法返回的是 `game/components/quota` 包里的错误值，用 `errors.Is` 判断。

| 错误 | 含义 |
| --- | --- |
| `quota.ErrRule` | 规则 ID 不在 `1` 到 `4096` 之间，表里没有这条规则，规则的 `scope` 和宿主不符，或者配置表不可用 |
| `quota.ErrAmount` | 数量是 0 或负数 |
| `quota.ErrLimit` | 剩余量不够。数量大到相加会溢出时也是它 |
| `quota.ErrState` | 已有记录和表里的周期不兼容 |
| `quota.ErrHost` | 不在锁住该宿主的 Nest handler 里。`Consume` 还包括事务不是 `rollback=undo` |

## 测试

```sh
roost module verify quota
```

模块自带的用例使用真实生成的 Player、Nest 的锁和回滚、配置表快照，提交层使用内存提交器，不经过真实的数据库。联盟一侧的用例见 [quota_alliance](../quota_alliance/README.md)。

## 限制

- 只提供组件方法，不带协议、RPC、Sender、事件和 GM 命令，客户端入口与权限检查由业务 handler 自行编写。
- `Consume` 不判重，重发请求需由业务在同一笔事务里自行记录回执。
- 次数只能在持有该玩家的进程里、锁住该玩家的 `rollback=undo` 事务中读写；不要在一个服务查剩余量再到另一个服务改资产。
- 提交后没有退款接口，只能通过当前事务回滚退回次数。
- 次数到期整体重置，不随时间逐点恢复；需要逐点恢复请用 [stamina](../stamina/README.md) 或自行实现。
- 玩家与联盟、不同宿主之间各记各的，不能跨宿主借用；已有 [shop](../shop/README.md)、[stamina](../stamina/README.md) 等模块的限次不会自动迁入 quota。
- 每个宿主最多 4096 条规则记录（ID 范围 `1`～`4096`），不保存历史期次和调用流水；需要审计对账请自行记录。
