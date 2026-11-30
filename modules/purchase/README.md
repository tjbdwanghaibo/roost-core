# purchase

充值到账。玩家在支付渠道付了钱，这个模块负责把东西发到他的游戏账号上。托管的 platform 服务验签、记订单，把一份不可变的奖励快照写进 Redis 的待发队列。玩家进入游戏或主动补领时，game 在一笔 Player 事务里发奖，同时推进一个连续的发货游标。同一笔订单不管回调和补领重放多少次，都只发一次。

用游戏内金币买东西请用 [shop](../shop/README.md)，那里一笔 Player 事务就能完成。purchase 也不用 Saga。

```sh
roost module add purchase
```

purchase 依赖 [wallet](../wallet/README.md)，安装时会一起装上，并接好 platform 的协作者、发货组件和 `PurchaseCollect` 协议。要发道具，或者要在进入游戏时自动补领，再装 [bag](../bag/README.md) 和 [enter](../enter/README.md)：

```sh
roost module add bag enter
```

业务服务需要 nest 和 redis 两个 Mod，并且 `uses: [platform]`。安装会替换 `services/platform/collaborators.go`。如果这个文件已经被工程改过，安装会被拒绝。

**渠道缺省全部拒绝。** 不做任何配置也能启动，但所有付款回调都会被拒。上线前要按下面“接入支付渠道”一节实现验签。

## 用法

### 接入支付渠道

渠道验签和查单写在 `services/platform/purchase_channels.go` 的 `verifyPaymentCallback(ctx, raw, signature)` 里。验证通过才返回 nil。

platform 收到回调后先对原文校验 HMAC，再调这个函数。HMAC 只证明请求来自持有内部回调密钥的接入方，不能代替渠道的支付凭据验证。

渠道的 HTTPS 入口，以及“渠道凭据 → 内部支付 JSON”的转换，也要工程自己写。不要相信客户端自报的“付款成功”。

### 配置商品

商品表是 `game/modules/purchase/products.go` 里的 `LookupProduct(id)`，返回商品、价格、币种和奖励。缺省只有一个 `coins_100`：99 美分换 100 金币。金额用货币最小单位的整数。

platform 第一次投递订单时，按 `LookupProduct` 核对商品、币种和金额，再把奖励快照写进 Redis。价格、币种或商品对不上的订单不入队。之后改价或下架，不影响已经入队的订单。

同一个文件里的 `StoragePrefix` 是待发队列的 Redis 命名空间，缺省是 `roost:<工程名>:purchase`。game 和 platform 必须用同一个 Redis 和同一个 `StoragePrefix`。

模块没有配置表，也没有配置键，规则都在这两个文件里。

### 让客户端补领

客户端发 `PurchaseCollect` 请求，补领自己的待发订单。请求 `PurchaseCollectRequest` 没有字段，玩家身份取自认证会话。

响应 `PurchaseCollectResponse{Code, Reason, Receipts}` 里，每张 `PurchaseReceipt` 是本次确认的一笔，字段见[协议](#协议)。`Settled=true` 的一笔是退款或人工结清，只推进了游标，没有发奖。客户端不要把它显示成发奖成功。

一次最多处理 32 笔。一批中途失败时，已确认的回执照样返回，同时带错误码。

装了 enter 之后，玩家每次进入游戏都会自动补领一批。

### 在服务端替玩家补领

```go
controller, err := controllers.FromRegistry(registry)
if err != nil {
	return err
}
receipts, err := controller.PurchaseCollect(ctx, playerID)
```

`PurchaseCollect` 要在 Nest 事务之外调用。它和协议端点的规则一样：每次最多一批，失败时也带回已经确认的回执。

### 加一种奖励

奖励种类用 `RegisterPurchaseReward(kind, PurchaseReward{Validate, Grant})` 登记，它在 `game/components/purchase` 包里。内置的 `coins` 经 wallet 的 `Add` 加金币。

下面是 bag 联动登记 `item` 的写法（`with/bag/game/components/purchase/purchase_item.go`）。月卡、礼包这类新种类，在同一个包里另建一个文件照着写：

```go
func init() {
	RegisterPurchaseReward("item", PurchaseReward{
		Validate: func(reward purchase.Reward) error {
			if reward.ID <= 0 {
				return apperrors.ErrPurchaseInvalid
			}
			return nil
		},
		Grant: func(owner view.PlayerEntity, reward purchase.Reward) error {
			_, err := owner.Bag().Add(reward.ID, reward.Count)
			return err
		},
	})
}
```

`Validate` 和 `Grant` 都在发货的那笔 Player 事务里执行，不能做 I/O。返回错误时这一笔不发，游标不动。只在 `init` 里登记，种类重名会直接 panic。

### 查玩家发到第几号

在 Player handler 里读 `owner.Dao().GetPurchase().GetApplied()`。

## 发货流程

1. platform 对回调原文校验 HMAC，再调工程的 `verifyPaymentCallback`。
2. platform 记订单，调发货协作者 `Deliver()`。第一次投递时按 `LookupProduct` 核对商品，把奖励快照写进 Redis，并分配一个按玩家连续的序号。序号和快照用同一条 HSET 写入。同一订单重复投递，拿到的还是原来的序号和快照。这时 platform 把订单标成 `delivered`，但这只表示写进了待发队列，奖励还没到账。
3. 补领时取一批待发。每一笔先在实体锁外向 platform 查订单。只有状态是 `delivered` 或 `settled`、并且没有在途投递的订单，才会进 Nest 执行 `PurchaseGrant`。
4. `PurchaseGrant` 在一笔 Player 事务里发奖，并把游标 `Applied` 推到这个序号。提交失败时两者都不变，可以重放。序号必须正好是游标加一。序号小于等于游标的重放不写任何字段，返回同样的回执。
5. 提交之后补领调 `Ack`，推进 Redis 的 `acked`，删掉快照。这时 platform 的这笔订单已经终结，不会再被重新打开，在途投递也已清空，所以删快照是安全的。之前取出的旧消息带的是旧序号，Player 不会再发一次。`Ack` 失败可以原样重试，同样不会重发。

`PurchaseGrant` 用 **pipelined** 持久级别（`durability=pipelined`）。Nest 入队后先放开实体锁，等这笔记录 fsync 之后才回复。所以补领拿到回执再 `Ack` 时，本地发货已经落盘。

如果改成缺省的 async，回复只说明写进了 WAL 文件，数据可能还在页缓存里。整机掉电或内核崩溃会丢掉已经回复的发货，而快照已经删了。Player 的 `Applied` 停在上一号，Redis 的 `acked` 却已经越过，这笔奖励就丢了，之后的订单永远答 `purchase_sequence`。

fsync 失败、WAL 进入 terminal 状态时，Sender 答 `nest.ErrCommitIndeterminate`，实例被 fence。这一笔不算回执，也不 `Ack`，快照留在 Redis。实例从 WAL 恢复后，下一次补领按游标判断：这笔已经落盘就重放，没有就重发。不会丢，也不会重复。

## 协议

定义在 `protocol/def/purchase_collect.go`。

| 消息 | 字段 |
| --- | --- |
| `PurchaseCollectRequest` | 无 |
| `PurchaseCollectResponse` | `Code`、`Reason`、`Receipts` |

`PurchaseReceipt` 的字段：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `OrderID` | string | 订单号 |
| `Sequence` | uint64 | 这名玩家的发货序号 |
| `Kind` | string | 奖励种类，如 `coins`、`item` |
| `ItemID` | int64 | 道具号，`coins` 为 0 |
| `Count` | int64 | 数量 |
| `Settled` | bool | 退款或人工结清，只推进游标，没有发奖 |

## 服务端接口

| 接口 | 位置 | 说明 |
| --- | --- | --- |
| `controller.PurchaseCollect(ctx, playerID) ([]purchase.Receipt, error)` | `game/controllers/purchase.go` | 替一名玩家补领一批，在 Nest 事务之外调用。`controller` 用 `controllers.FromRegistry(registry)` 取得 |
| handler `PurchaseGrant(grant)` | `game/handler/purchase_grant.go`，`rollback=undo durability=pipelined` | 把一笔待发记录应用到 Player。参数只能来自待发队列 |
| `purchase.Queue`：`Record(ctx, order)`、`Pending(ctx, playerID, limit)`、`Ack(ctx, grant)` | `game/modules/purchase/purchase.go` | 待发队列。`Record` 由 platform 在第一次投递时调用，写入快照。实现是 `game/modules/purchase/queue.go` 的 `RedisQueue` |
| `purchase.BatchLimit` | `game/modules/purchase/purchase.go` | 每次补领最多处理的笔数，32 |
| `RegisterPurchaseReward(kind, PurchaseReward{Validate, Grant})` | `game/components/purchase/purchase.go` | 登记一种奖励怎么发 |
| `Deliver()`、`Verify()`、`Players()` | `services/platform/collaborators.go` | platform 的协作者。`Deliver()` 把订单记进待发队列。`Verify()` 和 `Players()` 一律拒绝，充值不管登录 |
| `LookupProduct(id)`、`StoragePrefix` | `game/modules/purchase/products.go` | 商品表和 Redis 命名空间，留给工程改 |
| `verifyPaymentCallback(ctx, raw, signature)` | `services/platform/purchase_channels.go` | 渠道验签和查单，留给工程实现，缺省全部拒绝 |

## 数据

Player 上是 `PlayerDao.Purchase`，即 `db/def/purchase.go` 的 `PurchaseState{Applied}`，记录已经发到第几号。它只落库，不下发给客户端。大小是常量，不随订单数增长。

Redis 里每名玩家一个 hash，键是 `<StoragePrefix>:{<玩家号>}`：

| 字段 | 值 |
| --- | --- |
| `next` | 已经分配到第几号 |
| `acked` | 已经清理到第几号 |
| `o:<订单号>` | 这笔订单的序号 |
| `g:<序号>` | 这个序号的奖励快照 |

## 错误码

模块自己的错误码在 `internal/errors/purchase.go`：

| 错误码 | 含义 |
| --- | --- |
| `purchase_invalid` | 待发记录不合法，或者不是这名玩家的 |
| `purchase_sequence` | 前一笔还没发，不能越过 |
| `purchase_reward` | 奖励种类没有登记 |

补领时还会原样带回 platform 的错误码：

| 码 | platform 错误 | 含义 |
| --- | --- | --- |
| 600106 | `ErrOrderMismatch` | 订单对不上 |
| 600107 | `ErrDeliveryHeld` | 投递还在途，或者订单还没终结 |

## 日志

| 级别 | 消息 | 位置 | 时机 |
| --- | --- | --- | --- |
| Info | `purchase: order queued` | `services/platform/collaborators.go` | 订单入队 |
| Warn | `purchase: order enqueue failed` | `services/platform/collaborators.go` | 入队失败 |
| Info | `purchase: grant confirmed` | `game/controllers/purchase.go` | 一笔发货确认，在队列 `Ack` 之前 |
| Warn | `purchase: queued order mismatch` | `game/controllers/purchase.go` | 待发记录和 platform 订单的身份或商品对不上 |
| Warn | `purchase collect incomplete` | `game/controllers/purchase.go` | 协议补领中途失败 |

日志记录玩家、订单、序号、奖励和结清状态。重试时按订单号关联。成功日志只在提交返回之后写，幂等确认可能重复出现，不能当资产流水。

## 和其他模块配合

- purchase + bag：登记奖励种类 `item`（`with/bag/game/components/purchase/purchase_item.go`）。道具和发货游标在同一笔事务里进背包。背包拒绝时，比如道具未知或放不下，游标不动。
- purchase + enter：登记 enter 的进入之后钩子（`with/enter/game/controllers/purchase_enter.go`），每次进入游戏补领一批。失败只由 enter 记日志，不阻断登录，玩家可以再发 `PurchaseCollect`。
- 别的模块没有和 purchase 的联动文件。

## 借鉴到别的场景

补偿、跨服奖励这类“外部系统欠玩家东西”的场景，可以借鉴这里的做法：按玩家连续编号的待发队列，加上 Player 上一个常量大小的游标。这样重放是安全的，玩家档里也不用存一张无限增长的订单表。

不要直接拿这个模块的队列去发别的东西。它的序号空间和 platform 的订单绑在一起。

## 限制

- 模块不接任何真实渠道，没有渠道的 HTTPS 入口，也没有验签和查单实现。这些都要工程自己做。
- 渠道缺省全部拒绝。能启动不等于已经接入支付，上线前一定要实现 `verifyPaymentCallback`。
- 模块不下单，不出价签，不推送到账通知，回执里也不带余额。
- 没有退款流程。platform 已经标成结清的订单只推进游标，不发奖。
- 每次补领最多 32 笔，剩下的要等下一次补领。
- 队列按序号连续处理。某一笔发不出去时，比如背包满、奖励种类没登记、platform 那边订单还没终结或查不到，它和它后面的订单都会留在队列里，直到它解决。
- 订单没有失效时间。离线期间的订单不会被丢弃，Redis 里没履行的订单和 platform 的支付历史会一直占空间。
- Redis 的游标和待发、Player 的 `Applied`、platform 的订单，这三处必须一起恢复。不要单独重置或回退其中一处，也不要把旧订单手工放回队列。
- 有在途发货时不要改 `StoragePrefix`。
- 序号上限是 2^53−1，受 Redis Lua 的数值精度限制。
- 待发快照没有格式迁移。改了快照结构后，Redis 里已有的旧订单不会自动转换。
- 工程在 `nest.pipelined.allowlist` 里写了非空名单时，必须把 `handlerPurchaseGrant` 加进去，否则补领会答 `nest.ErrPipelinedNotAllowed`。生成的配置是 `[]`，表示全部允许，不用动。框架只会自动补 saga 原生步骤。
- Redis 的持久性由部署负责，模块不调整 AOF 或副本策略。
- 不要改 `purchase.Component.Apply` 的游标判断、`queue.go` 里的四段 Lua、`PurchaseGrant` 的 `durability=pipelined`，也不要改 `Collect` 里“先查 platform、Nest 确认之后才 `Ack`”的顺序。同一订单只发一次靠的就是这几处。
- platform 投递次数耗尽之后的重新投递和人工结清，走 platform 自己的受控管理流程。清理结果未知的投递之前，先确认外部的尝试确实已经终止。

## 测试

```sh
roost module verify purchase
```

模块自带的用例使用真实的 Nest 引擎和替身提交器，待发队列和 platform 是内存替身。替身提交器区分持久级别：async 提交只算写进了 WAL，pipelined 提交要等模拟的 fsync 完成才算持久。每个补领用例结束时都会检查，没有一笔订单在本地持久之前就被 `Ack`。

Redis 上的 Lua 脚本有单独的集成用例，构建标签是 `integration`，`roost module verify` 不会跑它们。在生成的工程里这样跑：

```sh
ROOST_PURCHASE_REDIS_ADDR=127.0.0.1:6379 GOWORK=off go test -tags=integration -race -count=2 -run '^TestPurchaseRedis' ./game/modules/purchase
```

要走真实入口，可以在框架仓库里跑 [scripts/test-operations-real.sh](../../scripts/test-operations-real.sh)。它生成 game-demo，用开发用的模拟渠道经真实 NATS 送单，玩家通过 TCP 补领，经正式的 Nest、DataEngine、Mongo 和 WAL 入账。脚本会在发货已经 fsync、队列还没 `Ack` 时杀掉进程，并重启它自己启动的 Redis，然后检查玩家换到另一个服之后补领不会多发。脚本需要你提供 Mongo 副本集和 NATS（环境变量 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`），用 `OPERATIONS_REAL_OUT` 指定一个绝对路径存放输出，并且本机要装有 `etcd` 和 `redis-server`。

这些用例都不涉及真实支付渠道、Redis 主从切换和整机掉电，也不测长期积压和容量。这些需要在你自己的环境里验证。
