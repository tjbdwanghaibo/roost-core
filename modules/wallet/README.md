# wallet

给玩家加一种货币（金币）：余额、发放、扣除，外加一条让客户端花钱的协议。

```sh
roost module add wallet
```

没有依赖。checkin、task、stamina、shop、gacha、idle、mailbox、purchase 都要用它，装这些模块时会把它一起装上。

## 用法

钱包是挂在 Player 上的一个组件。在已经锁住 Player 的 handler 里，通过 `Wallet()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Add(delta int64) (int64, error)` | 余额加 `delta`，负数就是扣。返回新余额。不判重，调一次改一次 |
| `Apply(key string, delta int64) (int64, error)` | 带业务键的加减。同一个 `key` 重复调用只生效一次 |
| `Balance() int64` | 读当前余额 |

### 在玩家自己的 handler 里扣钱

把 handler 的目标参数声明成 `view.IWalletEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
balance, err := target.Wallet().Add(-cost)
if err != nil {
	return err // 余额不足时什么都不会改。错误要原样返回，让整笔事务回滚
}
```

签到、任务奖励、商店这类功能自己记着“这一次做过没有”，用 `Add` 就够了。

### 客户端可能重发的请求

客户端带一个自己生成的请求键，服务端用 `Apply`：

```go
balance, err := target.Wallet().Apply(request.Key, -request.Amount)
```

同一个键再来一次，余额不会再变，返回的是第一次生效时的余额。同一个键换了金额，返回 `wallet_conflict`。

模块自带的 `WalletSpend` 协议就是这么做的：请求 `WalletSpendRequest{Key, Amount}`，应答 `WalletSpendResponse{Code, Reason, Balance}`。扣的是发请求的玩家自己的钱，玩家身份取自登录会话，请求里不用带玩家号。

### 从别处给玩家发钱

别的实体的结算、后台任务这些不在该玩家事务里的地方，用生成的 Sender：

```go
err := sender.NewWalletGrantSender(client).Sync_WalletGrant(ctx, playerEntityID, key, amount)
```

`amount` 必须是正数，内部走的是 `Apply`。这个入口只给服务端用，客户端调不到。

### 扣款时顺带做点别的

每次扣款成功，组件会在 Player 上发布事件 `event.WalletSpent{Amount, NowUnixMilli}`。在你自己的组件或实体上写一个监听：

```go
//roost:listen
func (c *Component) OnWalletSpent(ev event.WalletSpent) error {
	// 和扣款在同一笔事务里执行，只能改同一个实体，不能做 I/O
	return nil
}
```

监听返回错误时，要把错误一路返回给 Nest，让整笔事务回滚。这时余额已经在事务里改过了，吞掉错误会让钱白扣。发放不发布这个事件，`Apply` 命中重复请求时也不发布。

### 给别的实体也挂一个钱包

公会金库、活动奖池都可以用同一个组件，不用新写模块：

1. 在那个实体的 DAO（`db/def/<实体>.go`）里加两个字段。store 键自己起，发布后不要再改。

   ```go
   Wallet       WalletState  `store:"wallet" dao:"persist,sync"`
   WalletLedger WalletLedger `store:"wallet_ledger" dao:"nosync"`
   ```

2. 在实体结构体里加组件字段，然后运行 `roost generate`。

   ```go
   wallet *wallet.Component `comp:"wallet.CompTypeWallet"`
   ```

之后 `view.IWalletEntity` 的 handler 对这个实体同样适用。挂了钱包的实体分属不同服务时，handler 要写明 `target=<实体>`。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Wallet`（`WalletState{Coins}`） | 余额 | 是 | 是，只有玩家本人可见 |
| `PlayerDao.WalletLedger`（`WalletLedger{Receipts, NextSeq}`） | `Apply` 的去重记录 | 是 | 否 |

余额变化通过玩家的自身视图同步，没有单独的推送协议。

## 错误码

| 码 | 含义 |
| --- | --- |
| `wallet_short` | 余额不足 |
| `wallet_invalid` | 键不合规，或者金额是 0、不是正数 |
| `wallet_conflict` | 同一个键换了金额 |
| `wallet_overflow` | 余额超过 int64 上限 |

## 和其他模块配合

- 装了 gm：多一条 GM 命令 `gm.player.coins`，参数 `{player_id, delta, note}`，直接改余额，不会自动重试。
- 装了 task：每次扣款成功，任务事件 `wallet.spent` 记 1 次，和扣款在同一笔事务里。

## 限制

- 只有一种货币。要多种货币、玩家间转账或充值到账，需要自己扩展；充值到账可以装 purchase。
- 业务键长度 1 到 64 字节（`wallet.KeyMaxLen`），只能用 ASCII 字母、数字和 `-`、`_`、`:`。
- `Apply` 只记最近 128 个键（`wallet.ReceiptWindow`）。一个键之后又发生了 128 次带键的加减，再用它会被当成新请求执行。需要长期“只发一次”的奖励，由调用方在自己的状态里记下已经发过，然后用 `Add`。
- 去重记录不是流水账，查不了历史。要对账请自己记流水。
- 所有入口都只在持有该实体的进程里有效。一笔操作要同时改两个实体（比如玩家向公会金库捐款），用多实体 handler、Remote 实体或 Saga 来写。
- 整机掉电时，最后一小段已经回复客户端的修改可能丢失。余额和去重记录会一起丢，所以同一个请求键重发只会再执行一次，不会执行两次。

## 测试

```sh
roost module verify wallet
```

模块自带的用例使用真实的 Nest 引擎和生成的代码，存储用内存替身，不经过真实的 TCP、MongoDB 和 WAL。
