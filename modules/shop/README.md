# shop

给玩家开一个用金币买道具的商店。扣钱、发货、记限购在同一笔事务里完成，支持每日限购和终身限购，客户端重发同一个请求不会重复扣钱。

```sh
roost module add shop
```

它依赖 [wallet](../wallet/README.md)、[bag](../bag/README.md) 和 [rules](../rules/README.md)，rules 又依赖 enter，装 shop 时会把这些一起装上。还需要项目开了 nest Mod 和配置表功能，实体名是 `Player`。没有模块必须依赖 shop；task 装了会自动接上购买事件。普通购买不需要 Saga。

**注意：** 装上后自带三行样例商品，马上就能卖。上线前要换成你自己的目录。

## 上架商品

商品目录是配置表 `shop_goods`。数据在 `configs/table/shop_goods.csv`，列的定义和校验在 `configs/schema/shop_goods.go`。改完 CSV 运行 `roost generate`。运行中改配置可以热更新，新增商品不用改代码。

| 列 | 字段 | 含义 |
| --- | --- | --- |
| `id` | `ID` | 商品号，至少为 1，不能重复 |
| `item_id` | `ItemID` | 发放的道具号，必须是道具表里有的 |
| `item_count` | `ItemCount` | 每份里有几个道具，至少为 1 |
| `price` | `Price` | 每份多少金币，至少为 1 |
| `limit` | `Limit` | 限购类型：0 不限，1 每业务日，2 终身 |
| `limit_count` | `LimitCount` | 限购周期内最多买几份 |
| `off` | `Off` | 临时下架 |

`Limit` 的三个值在代码里是 `ShopLimitNone`、`ShopLimitDaily`、`ShopLimitLifetime`。限购按份数算，不按道具个数算。免费发放请走奖励，不要配零价商品。

装上时自带的样例：

| id | 内容 | 价格 | 限购 |
| --- | --- | --- | --- |
| 1 | 1 个道具 1001 | 10 金币 | 不限 |
| 2 | 5 个道具 1002 | 30 金币 | 每业务日 3 份 |
| 3 | 1 个道具 1003 | 200 金币 | 终身 1 份 |

想临时停售就把 `off` 设成 `true`，玩家已买的计数会保留。商品号、商品含义和限购类型上线后不要复用或改变，原因见“限制”一节。

## 让客户端购买

客户端发 `ShopBuy` 协议（`protocol/def/shop_buy.go`），用金币买 `Count` 份商品 `GoodsID`。只能给自己买，玩家身份取自登录会话。

| 请求 `ShopBuyRequest` | 含义 |
| --- | --- |
| `Key` | 客户端为这一次购买生成的请求键，用来防重发 |
| `GoodsID` | 商品号 |
| `Count` | 买几份，必须是正数 |

| 应答 `ShopBuyResponse` | 含义 |
| --- | --- |
| `Code`、`Reason` | 结果码和原因 |
| `Cost` | 这一笔扣了多少金币 |
| `Balance` | 扣完后的余额 |
| `ItemID` | 发放的道具号 |
| `Gained` | 这一笔发了几个道具 |
| `Held` | 发完后这个道具的持有数 |
| `Bought` | 这一笔之后，该商品在限购周期内已买的份数。每日限购是当天，终身限购是累计，不限购为 0 |

应答是成交那一刻的结果。当前的余额、背包和限购计数，以自身视图同步下来的 `Wallet`、`Bag`、`Shop` 为准。

### 请求键和重发

`Key` 长度 1 到 64 字节（`ShopKeyMaxLen`），只能用 ASCII 字母、数字和 `-`、`_`、`:`。UUID 或“会话号:本地递增号”都可以。

- 超时或断线后重发，要带同一个 `Key`、同一个 `GoodsID` 和 `Count`。服务端认出来后不扣钱、不发货、不记限购，原样返回第一次的结果。
- 同一个 `Key` 换了商品或份数，返回 `shop_key_conflict`。
- 被拒绝的购买不留记录。同一个 `Key` 重发会重新判断一遍，比如钱够了之后就会成功。
- 新的购买一律换新的 `Key`。

服务端认重发的检查放在所有校验和写入之前，命中时连每日清零都不做。

## 给客户端展示商品目录

`ShopRules` 协议（`protocol/def/shop_rules.go`）只定义推送的形状，不单独发送。它作为 rules 模块规则快照里登记名为 `shop` 的一项，在玩家进入时下发。

快照里只有没下架的商品，按商品号升序排列，读的是当前请求的配置快照。

| `ShopRulesPush` | 含义 |
| --- | --- |
| `Goods` | `ShopGoodsRule` 列表 |

| `ShopGoodsRule` | 含义 |
| --- | --- |
| `ID`、`ItemID`、`ItemCount`、`Price`、`Limit`、`LimitCount` | 和配置表同名列一致 |

“今天还能买几份”用 `LimitCount` 减去 `Player.Shop` 里的已买份数。每日限购要先确认 `ShopState.Day` 是今天，见下面“数据”一节。

## 在服务端代玩家购买

商店是挂在 Player 上的组件 `shop.Component`，类型号 `shop.CompTypeShop`，逻辑在 `game/components/shop/shop.go`，对外接口在 `game/view/component_shop.go`。在已经锁住 Player 的 handler 里，通过 `Shop()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Buy(key string, goodsID, count, nowUnixMilli int64) (ShopResult, error)` | 用金币买 `count` 份 `goodsID`，按 `key` 防重发。`nowUnixMilli` 是这条消息冻结的业务时间，每日限购按它算业务日 |

`ShopResult{Cost, Balance, ItemID, Gained, Held, Bought}` 的字段和 `ShopBuyResponse` 同名字段一样，也是回执里存下、重发时原样返回的内容。

把 handler 的目标参数声明成 `view.IShopEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
result, err := target.Shop().Buy(key, goodsID, count, nowUnixMilli)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
```

**警告：** 不要吞掉 `Buy` 的错误。背包放不下时钱已经在这笔事务里扣过了，只有把错误交给 Nest 回滚，钱才会退回。

模块自带的 Nest handler 是 `handlerShopBuy`（`game/handler/shop_buy.go`，`rollback=undo`）。不在该玩家事务里的地方，用生成的 Sender：

```go
resp, err := sender.NewShopBuySender(client).Sync_ShopBuy(ctx, playerEntityID, &pb.ShopBuyRequest{Key: key, GoodsID: goodsID, Count: count})
```

在 shop 包内读一行商品用 `shopGoodsByID(goodsID)`（`game/components/shop/goods.go`）。包外用生成的配置访问器 `generated.ShopGoodsByID` 或 `generated.ShopGoodsTable()`。它们读的都是当前 Nest 请求钉住的配置快照。

## 购买成功后做别的事

购买第一次生效时，组件在 Player 上发布一次事件 `event.ShopBought`（`game/event/shop.go`）：

| 字段 | 含义 |
| --- | --- |
| `GoodsID`、`Count` | 买了哪个商品、几份 |
| `Cost`、`Balance` | 扣了多少金币、扣完的余额 |
| `ItemID`、`Gained`、`Held` | 发了哪个道具、几个、发完的持有数 |
| `Bought` | 限购周期内已买份数，不限购为 0 |
| `NowUnixMilli` | 这条消息冻结的业务时间 |

重发命中回执和被拒绝的购买都不发布。在你自己的组件或 Player 实体上写一个监听，比如记任务、成就、首购标记：

```go
//roost:listen
func (c *Component) OnShopBought(ev event.ShopBought) error {
	// 和购买在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时，扣钱、发货、限购计数和回执会一起回滚。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Shop`（`ShopState{Day, Daily, Lifetime}`） | 限购计数 | 是 | 是，只有玩家本人可见 |
| `PlayerDao.ShopLedger`（`ShopLedger{Receipts, NextSeq}`） | 请求键的去重窗口 | 是 | 否 |

定义在 `db/def/shop.go`，store 键分别是 `shop` 和 `shop_ledger`。

`ShopState` 只给有限购的商品记数：

- `Day` 是 `Daily` 属于哪个业务日，格式 YYYYMMDD。0 表示还没买过每日限购的商品。
- `Daily` 是商品号到当天已买份数，只有每日限购的商品。
- `Lifetime` 是商品号到累计已买份数，只有终身限购的商品，跨天不清。

每日清零是惰性的，跨天后要等下一次成功购买才清 `Daily`。客户端显示前，拿 `Day` 和 servertime 模块下发的当前业务日 `Day` 比较。不是同一天，就把 `Daily` 当成全空。不要按设备时区推算业务日。

`ShopLedger` 保留这名玩家最近 64 次成功购买的回执（`ShopReceiptWindow`），满了按先后淘汰最旧的一条。

## 错误码

码值在安装时分配，定义在 `internal/errors/shop.go`。

| 码 | 含义 |
| --- | --- |
| `shop_key_invalid` | 请求键为空、超过 64 字节或含不允许的字符 |
| `shop_key_conflict` | 同一个键换了商品或份数 |
| `shop_count_invalid` | 份数不是正数 |
| `shop_goods_invalid` | 商品不在目录里、已下架或目录行不合法 |
| `shop_overflow` | 总价或道具总数超出 int64 |
| `shop_limit` | 超过限购 |

钱不够、背包放不下时，原样返回其他模块的码：wallet 的 `wallet_short`，bag 的 `bag_stack_full`、`bag_kinds_full`、`bag_item_invalid`。

## 日志

每次购买成功，`game/controllers/shop.go` 在提交返回后用 `slog.InfoContext` 记一条 `shop: buy completed`，带玩家号、请求键、商品、份数、花费、奖励和余额。重发命中回执也会返回成功，所以同一笔购买可能记多条。

## 和其他模块配合

- rules：上面“给客户端展示商品目录”一节说的规则快照，由 `shop/with/rules` 接入。
- task：task 组件监听 `event.ShopBought`，每次购买第一次生效时给任务事件 `shop.bought` 记购买份数，也推进以这个商品号或道具号为目标的任务行。和购买在同一笔事务里，重发不计。同一笔购买的扣款还会通过 `event.WalletSpent` 另记一次 `wallet.spent`。

## 修改和借鉴

改商品、调价、加限购，只改 `configs/table/shop_goods.csv`。

改代码时有几处不要动：

- `game/components/shop/shop.go` 里校验和写入的先后。商店自己的校验都在第一次写入之前，被拒绝的购买不写任何字段。
- `ShopState`、`ShopLedger` 的 store 键。
- 错误码的码值。

多货币、以物易物、全服限量、随机刷新的神秘商店、需要永久防重的订单，不适合直接用这个模块。自己写这类功能时，可以借鉴它的几个做法：

- 回执记在商店自己的账本里，不占钱包的去重窗口。这样能认出“同一个键换了内容”，也存得下发货结果，别的消费也不会把购买的键挤出窗口。
- 用除法和减法做溢出和限购比较，避免乘法、加法回绕。
- 每次成功购买顺手清理过期计数（`dropStaleCounts`），让状态大小有上界。

## 限制

- 只能用金币一种货币，只卖道具。没有全服库存、折扣、限时上架、刷新和购物车，需要的话自己扩展。
- 不处理充值到账。要接付费，装 purchase 模块。
- 自带三行样例商品，装上就在卖。上线前换成你自己的目录。
- 没有“期望价格”校验。客户端目录和服务端不一致时，按服务端当时的价格成交，以购买应答为准。
- 规则快照不冻结价格。展示目录和购买是两次请求，中间配置可能热更新，以购买应答为准。
- 超过限购时整笔拒绝，不会“能买几份买几份”。
- 去重只覆盖这名玩家最近 64 次成功购买。一个键之后又成功买了 64 次，再用它重发会再扣一次钱、再发一次货，仍受限购约束。重发要在紧接着的重试里做完，不要重放很久以前的请求。
- 提交被拒时回执也会一起回滚，同一个键重发会重新买一次。
- 每日限购的清零要等跨天后的下一次成功购买才发生。客户端要自己比对业务日，做法见“数据”一节。
- 时钟回拨时不清每日计数，宁可少卖。
- 删掉一行商品或改变它的限购类型，玩家下一次成功购买时会清掉对应的旧计数。复用商品号会串用终身限购计数。要保留计数，用 `off` 下架。
- 购买日志不是资产流水，同一笔可能记多条。要对账请自己记流水。
- 所有入口都只在持有这名 Player 的进程里有效。
- 购买的持久级别是缺省的 async。进程崩溃不会丢已经回复的购买。整机掉电或内核崩溃时，最后一个组提交间隔里已经回复的购买可能丢失。扣钱、发货、计数和回执会一起丢，所以同一个键重发只会再执行一次，不会扣两次。

## 测试

```sh
roost module verify shop
```

模块自带的用例使用真实的 Nest 引擎、生成的 DAO 和 Sender、真实的配置装载，提交器是不落盘的替身，不经过真实的 TCP、MongoDB 和 WAL，也没有多进程。
