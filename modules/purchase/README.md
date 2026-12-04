# purchase

充值到账模块。玩家在外部支付渠道付款后，托管的 platform 服务验签并记单，将不可变的奖励快照写入 Redis 顺序待发队列；玩家进入游戏或主动补领时，game 在一笔 Player 事务里发奖并推进连续的发货游标。无论回调和补领重放多少次，每笔订单都只发一次。

游戏内金币购买请用 [shop](../shop/README.md)。purchase 也不需要 Saga。

```sh
roost module add purchase
```

依赖 [wallet](../wallet/README.md)，安装时会一起装上，并替换 `services/platform/collaborators.go`（若工程已修改该文件，安装会被拒绝）。要发道具或进入游戏时自动补领，再装 [bag](../bag/README.md) 和 [enter](../enter/README.md)：

```sh
roost module add bag enter
```

业务服务需要 `nest`、`redis` 两个 Mod，且 `uses: [platform]`。

**渠道验签缺省全部拒绝。** 上线前必须按下面“接入支付渠道”实现验签与查单。

## 用法

### 接入支付渠道

在 `services/platform/purchase_channels.go` 的 `verifyPaymentCallback(ctx, raw, signature)` 中实现渠道验签和查单，通过后返回 `nil`。

platform 收到回调后会先对原文校验内部 HMAC，再调用该函数。HMAC 只证明请求来自持有内部回调密钥的接入方，不能代替外部渠道的支付凭据验证。外部渠道的 HTTPS 入口，以及“渠道凭据 → 内部支付 JSON”的转换也由工程实现，切勿信任客户端自报“付款成功”。

### 配置商品

商品目录定义在 `game/modules/purchase/products.go` 的 `LookupProduct(id)` 中，缺省仅包含样例 `coins_100`（99 美分换 100 金币，金额用货币最小单位整数）。

platform 首次投递订单时按 `LookupProduct` 核对商品、币种与金额，核对不符不入队，通过后将奖励快照写入 Redis。后续改价或下架不影响已入队订单。

同一文件里的 `StoragePrefix` 是待发队列的 Redis 命名空间，缺省为 `roost:<工程名>:purchase`。game 和 platform 必须连同一个 Redis 并使用相同的 `StoragePrefix`。模块没有配置表和配置键。

### 让客户端补领

客户端发 `PurchaseCollect`（无请求字段，身份取自认证会话），一次最多处理 32 笔（`purchase.BatchLimit`）。

应答 `PurchaseCollectResponse{Code, Reason, Receipts}` 返回本次确认的回执列表。一批中途失败时，已确认的回执照样返回并附带错误码。若某张回执的 `Settled` 为 `true`，表示该笔订单已退款或人工结清，仅推进了游标而未发奖，客户端不要显示成发奖成功。

装了 enter 后，玩家每次进入游戏都会自动补领一批。

### 在服务端替玩家补领

```go
controller, err := controllers.FromRegistry(registry)
if err != nil {
	return err
}
receipts, err := controller.PurchaseCollect(ctx, playerID)
```

`PurchaseCollect` 必须在 Nest 事务之外调用，行为与协议端点一致。

### 扩展奖励种类

奖励种类通过 `game/components/purchase` 包的 `RegisterPurchaseReward(kind, PurchaseReward{Validate, Grant})` 注册。内置 `coins` 经 `Wallet().Add` 发放。

参考 bag 联动注册 `item` 的写法（`with/bag/game/components/purchase/purchase_item.go`），月卡、礼包等新种类可在同包下新增文件并在 `init` 中登记：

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

`Validate` 和 `Grant` 在发货的 Player 事务内执行，不能做 I/O；返回错误时整笔回滚、游标不动。仅在 `init` 中登记，重名会 panic。

在 Player handler 里可通过 `owner.Dao().GetPurchase().GetApplied()` 读取玩家已发到的序号。

## 发货流程

1. platform 校验内部 HMAC，并调用 `verifyPaymentCallback`。
2. platform 记单后调用协作者 `Deliver()`：按 `LookupProduct` 核对商品，在 Redis 中用同一条 `HSET` 写入奖励快照并分配按玩家连续递增的序号。同一订单重复投递返回原序号和原快照。此时 platform 将订单标为 `delivered`（表示已入待发队列，尚未到账）。
3. 补领时取出一批待发快照。在实体锁外逐笔向 platform 查单：只有处于 `delivered` 或 `settled` 终态、且无在途投递的订单才会发往 Nest 执行 `PurchaseGrant`。
4. `PurchaseGrant` 在一笔 Player 事务里发奖并把游标 `Applied` 推进到该序号（要求序号恰好等于 `Applied + 1`）。序号小于等于 `Applied` 的重放不写任何字段并直接返回原回执。
5. Nest 确认提交后，补领调用 `Ack` 推进 Redis 的 `acked` 并删除快照。`Ack` 失败可安全重试。

`PurchaseGrant` 使用 `durability=pipelined`：入队后先释放实体锁，等该笔记录 fsync 落盘后才回复。这样补领收到回执再调用 `Ack` 时，本地发货已经持久落盘，不会因整机掉电造成“快照已删但本地回退、后续订单永远报 `purchase_sequence`”。若 fsync 失败导致 WAL 进入 terminal 状态，Sender 返回 `nest.ErrCommitIndeterminate`，补领不会 `Ack`，实例从 WAL 恢复后下次补领按游标自动续上。

## 协议与服务端接口

协议定义在 `protocol/def/purchase_collect.go`：

| 消息 | 字段 |
| --- | --- |
| `PurchaseCollectRequest` | 无 |
| `PurchaseCollectResponse` | `Code`、`Reason`、`Receipts`（`[]PurchaseReceipt`） |
| `PurchaseReceipt` | `OrderID`（string）、`Sequence`（uint64）、`Kind`（string）、`ItemID`（int64，`coins` 为 0）、`Count`（int64）、`Settled`（bool） |

核心服务端接口：

| 接口 | 位置 | 说明 |
| --- | --- | --- |
| `controller.PurchaseCollect(ctx, playerID)` | `game/controllers/purchase.go` | 替玩家补领一批，在 Nest 事务外调用 |
| `handlerPurchaseGrant(grant)` | `game/handler/purchase_grant.go` | `rollback=undo durability=pipelined`，将待发快照应用到 Player |
| `purchase.Queue`（`Record`、`Pending`、`Ack`） | `game/modules/purchase/purchase.go` | 顺序待发队列接口，Redis 实现在 `queue.go`（`RedisQueue`） |
| `purchase.BatchLimit` | `game/modules/purchase/purchase.go` | 单次补领上限，32 |
| `RegisterPurchaseReward` | `game/components/purchase/purchase.go` | 登记奖励发放逻辑 |
| `Deliver()`、`Verify()`、`Players()` | `services/platform/collaborators.go` | platform 协作者；`Verify` 和 `Players` 一律拒绝（充值不管登录） |
| `LookupProduct`、`StoragePrefix` | `game/modules/purchase/products.go` | 商品目录与 Redis 命名空间 |
| `verifyPaymentCallback` | `services/platform/purchase_channels.go` | 渠道验签入口 |

## 数据

Player 上是 `PlayerDao.Purchase`（`PurchaseState{Applied}`，store 键 `purchase`，只落库、不下发），大小固定为常量。

Redis 中每名玩家一个 hash，键为 `<StoragePrefix>:{<玩家号>}`：

| 字段 | 值 |
| --- | --- |
| `next` | 已分配到的最大序号 |
| `acked` | 已清理到的最大序号 |
| `o:<订单号>` | 订单对应的序号 |
| `g:<序号>` | 该序号的奖励快照 JSON |

## 错误码

模块错误码定义在 `internal/errors/purchase.go`：

| 错误码 | 含义 |
| --- | --- |
| `purchase_invalid` | 待发记录不完整，或玩家号不匹配 |
| `purchase_sequence` | 前一笔订单尚未发货，不能跳号 |
| `purchase_reward` | 奖励种类未登记 |

补领还会原样透出 platform 错误码：

| 码 | platform 错误 | 含义 |
| --- | --- | --- |
| 600106 | `ErrOrderMismatch` | 待发记录与 platform 订单不一致 |
| 600107 | `ErrDeliveryHeld` | 投递仍在途，或订单未进入终态 |

## 日志

| 级别 | 消息 | 位置 | 时机 |
| --- | --- | --- | --- |
| Info | `purchase: order queued` | `services/platform/collaborators.go` | 订单写入待发队列 |
| Warn | `purchase: order enqueue failed` | `services/platform/collaborators.go` | 订单入队失败 |
| Info | `purchase: grant confirmed` | `game/controllers/purchase.go` | 发货确认后、队列 `Ack` 之前 |
| Warn | `purchase: queued order mismatch` | `game/controllers/purchase.go` | 待发记录与 platform 订单不符 |
| Warn | `purchase collect incomplete` | `game/controllers/purchase.go` | 协议补领中途失败 |

确认日志在提交返回后写入，重试时可能重复出现，不能当资产流水对账。

## 和其他模块配合

- bag：通过 `purchase/with/bag` 登记 `item` 奖励种类，道具与游标在同一笔事务里提交；背包满或道具未知时整笔回滚。
- enter：通过 `purchase/with/enter` 在玩家进入游戏后自动补领一批；失败仅记日志，不阻断进入，玩家后续仍可发 `PurchaseCollect`。

## 测试

```sh
roost module verify purchase
```

自带用例使用真实 Nest 引擎配合内存提交器、内存队列与内存 platform，模拟区分 `async` 与 `pipelined` 落盘，验证不会在本地持久前 `Ack`。

Redis Lua 脚本的集成测试（需 `integration` 构建标签，在生成工程中运行）：

```sh
ROOST_PURCHASE_REDIS_ADDR=127.0.0.1:6379 GOWORK=off go test -tags=integration -race -count=2 -run '^TestPurchaseRedis' ./game/modules/purchase
```

端到端脚本见 [scripts/test-operations-real.sh](../../scripts/test-operations-real.sh)（需提供 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`、`OPERATIONS_REAL_OUT` 以及本机 `etcd` 和 `redis-server`），验证真实 NATS、TCP、Nest、DataEngine、Mongo、WAL 与 Redis 重启后的跨服补领幂等性。

## 限制

- 不内置真实支付渠道接入、下单、价签、到账推送和退款流程；回执中也不含余额。
- 每次补领最多处理 32 笔，超出部分需再次补领。
- 队列严格按序号连续处理。某一笔发不出去（如背包满、奖励种类未登记、platform 订单未终结）会阻塞其后的订单，直到该笔解决。
- 订单无过期时间，未履行的待发记录与 platform 历史会一直占用空间。
- Redis 队列、Player 的 `Applied` 与 platform 订单三处状态必须成组恢复，切勿单独重置或回退其中一处，也不要手工将旧订单重新入队或将其他非充值业务混入该队列。
- 有在途发货时不要修改 `StoragePrefix`；快照结构变更不会自动迁移 Redis 中的已有订单。
- 序号上限为 2^53−1（受 Redis Lua 数值精度限制）。
- 若工程在 `nest.pipelined.allowlist` 中配置了非空名单，须把 `handlerPurchaseGrant` 加入其中，否则补领会返回 `nest.ErrPipelinedNotAllowed`（默认 `[]` 允许全部，无需修改）。
- Redis 自身的持久化（AOF/副本策略）由部署负责。
- 不要修改 `purchase.Component.Apply` 的游标校验、`queue.go` 中的四段 Lua、`PurchaseGrant` 的 `durability=pipelined`，以及“先查 platform、Nest 确认后再 `Ack`”的顺序。
- platform 投递耗尽后的重试与人工结清走 platform 受控管理流程；清理结果未知的投递前，先确认外部尝试确已终止。
- 真实支付渠道对接、Redis 主从切换、整机掉电与长期积压容量需在业务环境中自行验证。
