# shop

给玩家开一个用金币买道具的商店。扣钱、发货、记限购和请求去重在同一笔事务里完成，支持每日限购和终身限购。

```sh
roost module add shop
```

依赖 [wallet](../wallet/README.md)、[bag](../bag/README.md) 和 [rules](../rules/README.md)（rules 依赖 enter），安装时会一起装上。工程需要 `nest` Mod、配置表功能，且实体名为 `Player`。普通购买不需要 Saga。

装上后自带三行样例商品，上线前记得替换成自己的目录。

## 配置商品

商品目录是配置表 `shop_goods`，数据在 `configs/table/shop_goods.csv`，列定义在 `configs/schema/shop_goods.go`。改完 CSV 后运行 `roost generate`。配置支持热更新，新增商品无需改代码。

| 列 | 字段 | 含义 |
| --- | --- | --- |
| `id` | `ID` | 商品号，至少为 1，不能重复 |
| `item_id` | `ItemID` | 发放的道具号，须存在于 `item` 表 |
| `item_count` | `ItemCount` | 每份包含的道具数，至少为 1 |
| `price` | `Price` | 每份金币价格，至少为 1 |
| `limit` | `Limit` | 限购类型：0 不限（`ShopLimitNone`），1 每业务日（`ShopLimitDaily`），2 终身（`ShopLimitLifetime`） |
| `limit_count` | `LimitCount` | 限购周期内最多买几份，最小 0 |
| `off` | `Off` | 设为 `true` 临时下架 |

限购按份数计算，不按道具个数。免费发放请走奖励逻辑，不要配零价商品。

自带的三行样例商品：

| `id` | 内容 | 价格 | 限购 |
| --- | --- | --- | --- |
| 1 | 1 个道具 1001 | 10 金币 | 不限 |
| 2 | 5 个道具 1002 | 30 金币 | 每业务日 3 份 |
| 3 | 1 个道具 1003 | 200 金币 | 终身 1 份 |

临时停售请把 `off` 设为 `true`，玩家已买的限购计数会保留。

## 用法

### 让客户端购买

客户端发 `ShopBuy` 协议（`protocol/def/shop_buy.go`），用金币买 `Count` 份商品 `GoodsID`。玩家身份取自登录会话，只能给自己买。

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `ShopBuyRequest` | `Key`、`GoodsID`、`Count` | `Key` 为客户端生成的请求键；`Count` 为购买份数，须为正数 |
| `ShopBuyResponse` | `Code`、`Reason`、`Cost`、`Balance`、`ItemID`、`Gained`、`Held`、`Bought` | 成交那一刻的扣费、余额、道具发放和限购周期内已买份数（不限购为 0） |

请求键 `Key` 长度 1 到 64 字节（`ShopKeyMaxLen`），只能包含 ASCII 字母、数字和 `-`、`_`、`:`（UUID 或“会话号:递增号”都可以）：

- 超时或断线重发时带同一个 `Key`、`GoodsID` 和 `Count`。服务端命中回执后会直接返回第一次的结果，不做校验、扣款或任何写入（连每日清零也不做）。
- 同一个 `Key` 换了商品或份数，返回 `shop_key_conflict`。
- 被拒绝的购买不留记录，同一个 `Key` 可直接重试。
- 新的购买一律换新的 `Key`。

应答返回成交时的快照，最新余额、背包和限购计数以玩家自身视图同步下来的 `Wallet`、`Bag`、`Shop` 为准。

### 给客户端展示商品目录

`ShopRules` 协议（`protocol/def/shop_rules.go`）只定义数据结构，不单独发送。由 `shop/with/rules` 以名称 `shop` 登记到 rules 模块的统一规则快照里，玩家进入游戏时下发。

快照只包含未下架的商品，按商品号升序排列，读取当前请求钉住的配置快照：

- `ShopRulesPush{Goods}`：`ShopGoodsRule` 列表。
- `ShopGoodsRule{ID, ItemID, ItemCount, Price, Limit, LimitCount}`：与配置表同名列一致。

客户端展示每日剩余可买份数前，先拿 `Player.Shop.Day` 与 servertime 下发的当前业务日 `Day` 比较；不是同一天就把 `Daily` 当成全空，不要按设备时区推算。

### 在服务端代玩家购买

商店是挂在 Player 上的组件 `shop.Component`（`shop.CompTypeShop`，对外接口在 `game/view/component_shop.go`）。在已锁住 Player 的 Nest handler 里通过 `Shop()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Buy(key string, goodsID, count, nowUnixMilli int64) (ShopResult, error)` | 用金币买 `count` 份 `goodsID`，按 `key` 防重发。`nowUnixMilli` 传 handler 收到的业务时间 |

把 handler 目标参数声明成 `view.IShopEntity`（同事务还需其他组件时用 `view.PlayerEntity`）：

```go
result, err := target.Shop().Buy(key, goodsID, count, nowUnixMilli)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
```

**不要吞掉 `Buy` 的错误。** 背包放不下时钱已在事务里扣过，必须交还 Nest 回滚。

不在该玩家事务里时，用生成的同步 Sender 调 `handlerShopBuy`（`game/handler/shop_buy.go`，`rollback=undo`）：

```go
resp, err := sender.NewShopBuySender(client).Sync_ShopBuy(ctx, playerEntityID, &pb.ShopBuyRequest{Key: key, GoodsID: goodsID, Count: count})
```

在 `shop` 包内查商品用 `shopGoodsByID(goodsID)`，包外用生成的 `generated.ShopGoodsByID` 或 `generated.ShopGoodsTable()`，读取的都是当前请求的配置快照。

### 购买成功后顺带做别的事

购买第一次生效时，组件会在同一笔事务内发布 `event.ShopBought`（`game/event/shop.go`），字段包括 `GoodsID`、`Count`、`Cost`、`Balance`、`ItemID`、`Gained`、`Held`、`Bought`、`NowUnixMilli`。回执重放和被拒绝的购买不发布。

```go
//roost:listen
func (c *Component) OnShopBought(ev event.ShopBought) error {
	// 与购买在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时，扣钱、发货、限购计数和回执一起回滚。

## 数据

定义在 `db/def/shop.go`：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Shop`（`ShopState{Day, Daily, Lifetime}`） | 有限购商品的已买份数。`Day` 为 `Daily` 所属业务日（YYYYMMDD，0 表示未买过每日限购） | `shop` | 是 | 是，仅本人可见 |
| `PlayerDao.ShopLedger`（`ShopLedger{Receipts, NextSeq}`） | 最近 64 次成功购买的回执（`ShopReceiptWindow`） | `shop_ledger` | 是 | 否 |

`Daily` 的跨天清零是惰性的，等到跨天后的下一次成功购买时才清零；每次成功购买还会顺手清理已删行或变更限购类型的旧计数（`dropStaleCounts`），使状态大小受目录上限约束。

## 错误码

定义在 `internal/errors/shop.go`，码值在安装时分配：

| 码 | 含义 |
| --- | --- |
| `shop_key_invalid` | 请求键为空、超过 64 字节或含不允许的字符 |
| `shop_key_conflict` | 同一个键换了商品或份数 |
| `shop_count_invalid` | 购买份数不是正数 |
| `shop_goods_invalid` | 商品不存在、已下架或目录行不合法 |
| `shop_overflow` | 总价或道具总数超出 int64 |
| `shop_limit` | 超过限购 |

金币不足或背包放不下时，原样透出 wallet 的 `wallet_short` 以及 bag 的 `bag_stack_full`、`bag_kinds_full`、`bag_item_invalid`。

## 日志

购买成功后，`game/controllers/shop.go` 在提交返回后用 `slog.InfoContext` 记录 `shop: buy completed`，附带玩家号、请求键、商品、份数、花费、道具发放和余额。重放命中回执也会记一条，不能把这条日志当资产流水对账。

## 和其他模块配合

- rules：通过 `shop/with/rules` 把在售商品接入统一规则快照。
- task：监听 `event.ShopBought`，购买首次生效时给任务事件 `shop.bought` 记购买份数，并推进对应商品号或道具号的任务；扣款还会经 `event.WalletSpent` 另记一次 `wallet.spent`。重放不重复计入。

## 修改指南

调价、增删商品和改限购只需修改 `configs/table/shop_goods.csv`。改代码时不要破坏以下三点：

- `game/components/shop/shop.go` 中“先做完商店校验、再首次写入”的顺序。
- `ShopState`、`ShopLedger` 的 store 键和错误码值。
- 独立于钱包的商店账本回执窗口（避免其他消费把购买回执挤出窗口）。

## 测试

```sh
roost module verify shop
```

自带用例使用真实的 Nest 引擎、生成的 DAO/Sender 和配置装载，存储使用内存提交器，不经过真实的 TCP、MongoDB 和 WAL。

## 限制

- 只能用金币买道具，不支持多货币、以物易物、全服库存、折扣、限时上架、刷新或购物车；付费充值请装 [purchase](../purchase/README.md)。
- 没有“期望价格”校验，规则快照也不冻结价格。目录展示与购买之间若配置热更新，按服务端当时价格成交，以购买应答为准。
- 超出限购时整笔拒绝，不做部分购买。
- 去重窗口只保留最近 64 次成功购买（`ShopReceiptWindow`）。超出窗口后复用旧键会被当成新购买再次扣费发货；重试须紧随原请求完成。
- 提交被拒时回执会一起回滚，同一个键重发会重新执行一次购买。
- 时钟回拨时不清每日限购计数，宁可少卖。
- 删掉商品行或改变其限购类型会在下次成功购买时清掉对应旧计数，复用商品号会串用终身限购计数。下架请改 `off` 而非删行或复用 ID。
- 所有入口仅在持有该 Player 的进程内有效。
- 使用默认 `async` 持久级别。整机掉电或内核崩溃时，最后一个组提交间隔内已回复的购买可能丢失；扣钱、发货、限购和回执同丢同留，用同一个请求键重发只会再执行一次。
