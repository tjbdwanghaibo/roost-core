# cdkey

兑换码。玩家输入一个码，服务端核对后给他发一封带金币附件的邮件。码写在配置表里，分两种：`player` 每名玩家可以兑一次，`once` 全服只有第一个人能兑。

```sh
roost module add cdkey
```

依赖 mailbox，mailbox 又依赖 wallet，安装时会一起装上。没有模块依赖 cdkey。

业务服务需要 nest 和 directory 两个 Mod，并且 `uses: [mail]`。工程里还没有 directory Mod 或托管的 mail 服务时，安装器会补上。进程启动时会检查 directory 和 mail 的客户端，取不到就起不来。

上线前把 `configs/table/cdkey.csv` 里的两行示例码换掉，改表后运行 `roost generate`。

## 用法

### 配置兑换码

码写在 `configs/table/cdkey.csv` 里，一行一个码。列定义在 `configs/schema/cdkey.go`。

| 字段 | CSV 列 | 含义 | 规则 |
| --- | --- | --- | --- |
| `Code` | `code` | 兑换码，表的主键 | 见下面的格式 |
| `Mode` | `mode` | 兑换方式 | 只能是 `player` 或 `once` |
| `Coins` | `coins` | 奖励的金币数 | 正数 |
| `Subject` | `subject` | 邮件标题 | 非空，不超过 128 字节 |
| `Body` | `body` | 邮件正文 | 不超过 4096 字节 |
| `ExpiresInSeconds` | `expires_in_seconds` | 邮件有效期，秒 | 1 秒到 365 天 |
| `StartsAtUnix` | `starts_at_unix` | 开始时刻，Unix 秒 | 0 表示没有开始限制 |
| `EndsAtUnix` | `ends_at_unix` | 结束时刻，Unix 秒 | 0 表示没有结束限制；非 0 时必须大于 `StartsAtUnix` |

模块自带两行示例：

```csv
code,mode,coins,subject,body,expires_in_seconds,starts_at_unix,ends_at_unix
WELCOME,player,100,兑换奖励,欢迎来到游戏,604800,0,0
ONE-GIFT,once,500,限量兑换奖励,全服仅一份,604800,0,0
```

码的格式：只能用 ASCII 大写字母、数字、`-`、`_`，长度 1 到 64 字节。玩家输入的码会先去掉两侧空白、转成大写，再拿去查表，所以表里的 `code` 要写成大写。

兑换时刻要落在 `[StartsAtUnix, EndsAtUnix)` 内。上面这些规则在玩家兑换时检查，不合规的行一律答 `cdkey_invalid`。

### 让客户端兑换

模块自带协议 `CdkeyRedeem`，定义在 `protocol/def/cdkey_redeem.go`。

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `CdkeyRedeemRequest` | `Cdkey` | 玩家输入的码 |
| `CdkeyRedeemResponse` | `Code`、`Reason` | 错误码和原因，成功时为 0 和空 |
| | `MailID` | 发出的邮件号 |

兑换的是发请求的玩家自己，玩家身份取自登录会话。奖励不直接进钱包。玩家拿到 `MailID` 之后，用 mailbox 的 `MailboxList` 和 `MailboxClaim` 领附件，见 [mailbox](../mailbox/README.md)。

### 在服务端代玩家兑换

GM、活动这类可信的服务端代码，和客户端走同一个入口：

```go
controller, err := controllers.FromRegistry(registry)
if err != nil {
	return err
}
intent, err := controller.CdkeyRedeem(ctx, playerID, code)
```

`playerID` 是原始玩家号。成功时 `intent.MailID` 是邮件号。这个入口要做跨进程调用，只能在实体事务之外调用。

### 查玩家兑过哪些码

在持有 Player 锁的 handler 里读 `owner.Dao().GetCdkey()`。它的 `Receipts` 是“码 → 回执”的 map，回执的 `MailID` 非空表示邮件已经发出并确认。

## 兑换流程

一次兑换分四步，由 `CdkeyRedeem` 依次驱动：

| 步骤 | 做什么 | 在哪里 |
| --- | --- | --- |
| 1 | 记下**意图**，把奖励冻结进玩家账本 | Player 事务 `handlerCdkeyPrepare` |
| 2 | 占用这个码：先 `Reserve` 再 `Commit`，之后不释放 | directory |
| 3 | 用固定的请求键发件 | `mailbox.SendTo` |
| 4 | 把邮件号记进玩家账本 | Player 事务 `handlerCdkeyComplete` |

四步不是一笔事务。任何一步结果未知，意图都会保留。玩家用同一个码再兑一次，就从已有的事实接着做：directory 按同一个属主认出自己的占用，发件按同一个请求键返回原来那封邮件。所以不会多发，也不会被自己的占用挡住。同一名玩家并发重发同一个码，也只产生一封邮件。

已经确认的码再兑一次，直接返回原来的 `MailID`。这时不调外部服务，不写任何字段，码从配置表里下架了也照样返回。

外部步骤用的键由意图算出，对同一个码永远不变：

| 方法 | 结果 | 用途 |
| --- | --- | --- |
| `Intent.ClaimKey(playerID)` | `once` 码是 `cdkey:once:<码>`，`player` 码是 `cdkey:player:<玩家号>:<码>` | directory 的占用键 |
| `Intent.RequestID(playerID)` | `cdkey:reward:<玩家号>:<码>` | 发件的幂等键 |

directory 占用的属主是玩家号。`Reserve` 的临时占用有效期是 1 分钟，紧接着 `Commit` 成永久占用。安装器接入的 directory Mod 会把键转成小写再存。

## 接口

平时只需要 `CdkeyRedeem`。下面这些在扩展模块时会用到。

| 入口 | 位置 | 说明 |
| --- | --- | --- |
| `Controller.CdkeyRedeem(ctx, playerID int64, code string) (gamecdkey.Intent, error)` | `game/controllers/cdkey.go` | 客户端和服务端共用的协调入口 |
| `Controller.HandleCdkeyRedeem` | `game/controllers/cdkey.go` | 协议 `CdkeyRedeem` 的端点 |
| `handlerCdkeyPrepare(target view.ICdkeyEntity, code string, nowUnixMilli int64)` | `game/handler/cdkey.go` | Nest handler，`rollback=undo`，持久级别是缺省的 async |
| `handlerCdkeyComplete(target view.ICdkeyEntity, code string, mailID string)` | `game/handler/cdkey.go` | 同上 |
| `Cdkey().Prepare(raw string, nowUnixMilli int64)` | `game/components/cdkey/cdkey.go` | 组件方法：规范化、查表、检查、写入意图 |
| `Cdkey().Complete(code, mailID string)` | `game/components/cdkey/cdkey.go` | 组件方法：给已受理的码记下邮件号 |
| `gamecdkey.Normalize(code string) (string, bool)` | `game/modules/cdkey/cdkey.go` | 去两侧空白、转大写、校验字符 |
| `gamecdkey.MaxReceipts` | `game/modules/cdkey/cdkey.go` | 常量，128 |

handler 和组件方法都返回 `(gamecdkey.Intent, error)`。两个 handler 只操作玩家账本，不发 RPC。它们由 `CdkeyRedeem` 经生成的 `sender.NewCdkeySender(client)` 调用，一般不用直接调。

组件挂在 Player 上，类型号是 `cdkey.CompTypeCdkey`。组件的对外接口 `view.Cdkey` 和意图结构体 `view.CdkeyIntent` 在 `game/view/component_cdkey.go`，`gamecdkey.Intent` 是 `view.CdkeyIntent` 的别名。意图的字段是 `Code`、`Mode`、`Coins`、`Subject`、`Body`、`ExpiresInSeconds`、`MailID`。

模块没有登记点，也不和别的模块联动。它直接调用 mailbox 的 `SendTo`。

## 数据

| 位置 | 内容 | 持久保存 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Cdkey`（`CdkeyLedger{Receipts}`，`db/def/cdkey.go`） | 码 → `CdkeyReceipt` 的 map，意图和回执都在这里 | 是 | 否 |
| directory（共享 Redis） | 码的占用记录 | 是 | 否 |

`CdkeyReceipt` 冻结首次受理时的 `Mode`、`Coins`、`Subject`、`Body`、`ExpiresInSeconds`，另有 `MailID`。`MailID` 为空表示这次兑换还在途，邮件可能已经发出、只是还没确认。

## 错误码

定义在 `internal/errors/cdkey.go`。

| 码 | 含义 |
| --- | --- |
| `cdkey_invalid` | 码格式不对、表里没有、配置行不合规，或不在有效期内 |
| `cdkey_full` | 玩家的兑换记录已满 128 条 |
| `cdkey_taken` | 全服码已被别人占用 |

## 日志

日志都在 `game/controllers/cdkey.go` 里。

| 级别 | 消息 | 时机 |
| --- | --- | --- |
| Info | `cdkey: redemption accepted` | 意图已受理 |
| Info | `cdkey: mail confirmed` | 发件已确认 |
| Info | `cdkey: redemption completed` | 邮件号已记进账本 |
| Warn | `cdkey: reserve unresolved`、`cdkey: reservation commit unresolved`、`cdkey: mail send unresolved`、`cdkey: completion unresolved` | 对应步骤结果未知 |
| Error | `cdkey: prepare failed`、`cdkey: request failed` | 内部错误 |

兑换码本身是凭证。日志只记码的长度，不记码，也不记由码算出的请求键。

## 扩展

- 加码、改有效期：改 `configs/table/cdkey.csv`，然后 `roost generate`。
- 奖励改成道具或多种附件：改 `game/controllers/cdkey.go` 的 `CdkeyRedeem` 里组装 `mailbox.Letter` 的那一行，现在是 `mailbox.Coins(intent.Coins)`。同时扩展 `configs/schema/cdkey.go`、`db/def/cdkey.go` 的 `CdkeyReceipt` 和 `view.CdkeyIntent`。奖励必须在 `Prepare` 时冻结进账本。
- 加渠道、等级这类兑换条件：在 `game/components/cdkey/cdkey.go` 的 `Prepare` 里、写入账本之前加检查。

需要海量一次性随机码时，配置表和 128 条的玩家账本都装不下，要另做码库。可以沿用这里的顺序：先在玩家档里记下意图并冻结奖励，再做外部占用和发件，最后记回执，所有外部步骤用永不变化的键。

## 限制

- 模块不生成码，也不支持一批随机码各用一次。
- 次数只有两种：每人一次，或全服一人。没有“每码限 N 人”，也不限渠道和区服。
- 奖励只有金币，以一封邮件发出，不发道具，不直接入账。
- 没有兑换失败次数限制，也没有防撞库。需要的话在端点前自己加。
- 每名玩家的账本最多 128 条，成功的回执和在途的意图都占位，不淘汰。满了之后新码答 `cdkey_full`，旧码仍然可以继续恢复。
- 全服码被别人占走时，本玩家那条拿不到奖励的意图也会留下，并占一个位置。
- 没有启动扫描和后台重试。意图记下了但后面的步骤没走完时，要等玩家用原码再发一次请求才会继续。
- 有效期只管首次受理。已受理的意图按冻结的奖励继续，不再看开始和结束时刻。
- 邮件过期后不会补发新邮件。玩家实际能领到什么时候，取决于邮件自己的有效期。
- 发行过的码不要复用，同一个码的 `Mode` 和奖励也不要改。已受理的玩家按冻结的旧内容走，新活动请用新码。
- 不要改 `ClaimKey` 和 `RequestID` 的格式。它们是已发行码的永久身份，改了之后旧码会被当成新请求。
- “全服一次”靠 directory 判定。所有 game 进程必须连同一套共享 Redis，并使用相同的 `directory.key_prefix`，否则“全服一次”不成立。
- 不要给 directory 的持久键配 TTL，也不要删除 `cdkey:*` 占用。占用丢了，`once` 码就能被第二个人兑走。Redis 的持久化和备份由部署负责。
- 两笔 Player 事务用缺省的 async 持久级别。整机掉电时，最后一小段已经回复的受理或确认可能丢失；这时占用和邮件还在，玩家用原码再兑一次就能恢复，不会多发。进程崩溃不会丢已回复的事务。
- `CdkeyRedeem` 只能在实体事务之外调用。
- 成功日志在提交返回之后才写，重试时会重复，不能当资产流水。

## 测试

```sh
roost module verify cdkey
```

模块自带的用例使用生成的协议、controller、Sender 和真实的 Nest 引擎。directory 和 mail 用框架的真实业务实现加内存存储，提交器是替身。用例不经过真实的 NATS、Redis、MongoDB、WAL 和 TCP，重启是通过重建 Player 并恢复持久数据来模拟的。真实依赖出故障时的表现，需要在你自己的环境里验证。
