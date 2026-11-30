# mailbox

玩家邮箱在游戏服这一侧的全部代码：客户端列邮件、领附件的两条协议，把附件发到玩家身上的那笔事务，以及服务端给玩家发邮件的入口。邮件本身存在框架托管的 mail 服务里，那是另一个进程。补偿、活动奖励、升级奖励这类“先送到邮箱、玩家自己来领”的发放用它，每封邮件的附件至多到账一次。

```sh
roost module add mailbox
```

依赖 [wallet](../wallet/README.md)，安装时会一起装上。[cdkey](../cdkey/README.md) 和 [gift](../gift/README.md) 依赖它。

安装前后要满足这几条：

- 业务服务要有 nest 与 dataengine 两个 Mod。
- 业务服务要在 `roost.yaml` 里 `uses: [mail]`。工程还没有托管 mail 服务时，安装器会声明它并接上。
- 进程启动时会检查能不能取到 mail 服务的客户端，取不到进程起不来。
- 生成配置里 `nest.pipelined.allowlist` 是 `[]`，表示全部允许。你的工程写了非空名单时，要把 `handlerMailboxClaimReward` 列进去，否则领取会答 `nest.ErrPipelinedNotAllowed`。

装好之后，服务端发一封带 100 金币的邮件：

```go
mailer, _ := app.Lookup[svcmail.Mail](registry, svcmail.CapabilityName)
_, err := mailbox.SendTo(ctx, mailer, mailbox.Letter{
	To: playerID, Subject: "活动奖励", Attachment: mailbox.Coins(100),
	RequestID: "activity:" + activityID + ":" + strconv.FormatInt(playerID, 10),
})
```

客户端用 `MailboxList` 看到这封邮件，再用 `MailboxClaim` 领取，金币进钱包。

## 用法

### 让客户端读邮箱和领附件

模块自带两条请求 / 应答协议。读谁的邮箱、领谁的邮件都取自已认证的会话，请求里不带玩家号。

`MailboxList` 翻自己的邮箱，新的在前。

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `MailboxListRequest` | `Cursor` | 上一页回的 `NextCursor`，第一页留空 |
| | `Limit` | 页大小。0 用 mail 服务的缺省值，上限也由 mail 服务决定 |
| `MailboxListResponse` | `Code`、`Reason` | 错误码与原因 |
| | `Mails` | 这一页的邮件，每封是一个 `MailboxEntry` |
| | `NextCursor` | 下一页的游标，为空表示到底 |
| | `Unread` | 整个邮箱的未读数，不是这一页的 |

`MailboxEntry` 是客户端看到的一封邮件：

| 字段 | 含义 |
| --- | --- |
| `MailID` | 邮件 id，领取时带上 |
| `Subject`、`Body` | 标题与正文 |
| `Status` | 这名玩家对这封邮件的状态，由 mail 服务给出 |
| `HasAttachment` | 有没有附件 |
| `Claimable` | 现在领会不会成功：mail 服务说可以预留，并且附件的种类登记了发放方式。客户端按它显示“可领”，不要从 `Status` 推断 |
| `ExpiresAtUnix` | 过期时刻，Unix 秒 |
| `AttachmentType`、`AttachmentID`、`Amount` | 附件的种类、种类内部的号、数量。金币的号是 0。没有附件或附件解不出来时为空和 0 |

`MailboxClaim` 领一封邮件的附件。

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `MailboxClaimRequest` | `MailID` | 取自 `MailboxList` 的条目 |
| `MailboxClaimResponse` | `Code`、`Reason` | 错误码与原因 |
| | `AttachmentType`、`AttachmentID`、`Amount` | 这封邮件发了什么 |
| | `Held` | 到账后玩家持有多少。金币是余额，道具是这个道具号的数量 |

客户端没收到回包时，用同一个 `MailID` 重发，附件不会多发。上一次其实已经完整领完时，重发会收到 mail 服务的“已领取”码，客户端当作已领，持有量以自身视图为准。

### 给玩家发邮件

`mailbox.SendTo(ctx, mailer, Letter)` 给一名玩家发一封邮件，返回 mail 服务产生的信封。`mailer` 是 mail 服务的客户端，用 `app.Lookup[svcmail.Mail](registry, svcmail.CapabilityName)` 取。

| `Letter` 字段 | 含义 |
| --- | --- |
| `To` | 收件人的玩家 id |
| `Subject` | 标题，不能为空。长度上限由 mail 服务决定 |
| `Body` | 正文，可以为空 |
| `Attachment` | 附件，例如 `mailbox.Coins(100)`。零值表示不带附件 |
| `ExpiresInSeconds` | 邮件保留多久，单位秒。0 用 `DefaultExpiresInSeconds`，也就是 7 天。负数会被拒绝 |
| `RequestID` | 这一次发件的幂等键，必填 |

`RequestID` 相同的发件只产生一封邮件，重发返回第一次的信封。键要取“这件事”自己的身份：事件 id、订单号、“活动 id + 玩家 id”、GM 命令的 trace id。一件事给多名玩家各发一封时，键里带上玩家 id。不同来源的键加上各自的前缀，例如 `gift:`、`activity:`。**不要用当前时间、随机数或自增计数做键**，那样每次重试都是一封新邮件，带附件时就是多发一份奖励。

`SendTo` 返回的错误分三种：

| 错误 | 含义 | 怎么办 |
| --- | --- | --- |
| `errors.Is(err, mailbox.ErrLetterInvalid)` | 这封信本身发不出去：没有收件人、标题、幂等键，保留期为负，或者附件没通过校验。这时还没有调 mail 服务 | 不要重试 |
| mail 服务的带码拒绝 | 邮箱已满、标题过长等。用 `errcode.ClientError` 取码 | 重试也会被拒绝 |
| 其余错误 | 传输或存储失败 | 用同一个 `RequestID` 重试是安全的 |

`SendTo` 是跨进程调用，不要在 Nest handler 里调它，事务回滚收不回已经发出的邮件。要让“状态变化”和“发邮件”一起成立，在事务里记一条 effect，由消费者拿 `EffectID` 当 `RequestID` 来调 `SendTo`。和 profile 的联动就是这样做的，见[升级奖励邮件](#升级奖励邮件)。

### 加一种附件

附件只有三个字段：`Attachment{Type, ID, Amount}`。线上格式是 JSON，例如 `{"type":"coins","amount":100}`。金币内置，别的种类要登记两处。下面是 bag 联动登记道具附件的写法，照着改名字就行。

第一处在 `game/modules/mailbox` 下新建文件，登记种类的名字和校验，再给发件方一个构造函数：

```go
const TypeItem Type = "item"

func Item(itemID, amount int64) Attachment {
	return Attachment{Type: TypeItem, ID: itemID, Amount: amount}
}

func init() {
	RegisterType(TypeItem, validateItem)
}

func validateItem(attachment Attachment) error {
	if attachment.ID <= 0 {
		return fmt.Errorf("mailbox: %d is not an item id", attachment.ID)
	}
	return nil
}
```

第二处在 `game/components/mailbox` 下新建文件，登记这种附件怎么发到玩家身上：

```go
func init() {
	RegisterMailboxGrant(gamemailbox.TypeItem, MailboxGrant{
		Grant: func(owner view.PlayerEntity, attachment gamemailbox.Attachment) (int64, error) {
			return owner.Bag().Add(attachment.ID, attachment.Amount)
		},
		Held: func(owner view.PlayerEntity, attachment gamemailbox.Attachment) int64 {
			return owner.Bag().Count(attachment.ID)
		},
	})
}
```

写这两处时要遵守的规则：

- 校验函数是纯函数。发件、列表、领取都会调它，同一份附件每次的回答要一样，所以不能在里面读配置表。数量为正由 `Validate` 统一判断，校验函数只管号的规则。
- `Grant` 在领取的那笔事务里、Player 锁内执行。它只能经同一个 Player 的 DAO 或组件改状态，不加锁，不登记 undo，不能做跨进程调用或推送。发不了就返回带码错误，这个码会原样答给客户端，邮件保持未领。
- `Grant` 不用判重，“这封发过没有”由组件记账本。
- `Held` 只读，返回当前持有量，要和 `Grant` 返回的是同一个量。
- 两处都只能在 `init` 里登记。空名、nil、重名会 panic。给没有登记过校验的种类登记发放方式也会 panic。
- 新种类不要往 `Attachment` 里加字段。种类名是线上格式里 `type` 的值，发布后不要改。

### 调整账本宽限

模块只有一个配置键，在业务服务配置 `configs/service/config.<服务>.yaml` 的 `mailbox:` 段里：

| 键 | 缺省 | 范围 | 含义 |
| --- | --- | --- | --- |
| `mailbox.ledger_prune_grace` | `10m` | 至少 `2m`，必须是整秒 | 邮件过期之后，领取账本还记住它多久 |

`--check-config` 和 `roost config check` 会按声明检查这个键，进程启动时装载一次。代码里用 `mailbox.LedgerPruneGraceSeconds()` 读。调大只是让记录多留一会儿。调到小于 game 进程之间的业务时钟差，会放出重复发放。

模块没有配置表。

### 修改模块代码

装进工程之后这些文件就是你的业务代码，可以改。下面几处改了会放出重复发放或丢奖励，要保留：

- `mailbox.Component.Claim` 里判断的顺序：请求合法 → 附件发得了 → 已在账本 → 已过期 → 发放并记账。
- `ClaimWindowClosed` 和 `LedgerMayForget` 成对的定义。账本只有在这封邮件的首次发放一定会被拒绝之后才能忘掉它，去掉其中一步，晚到的旧预留就能把清理过的邮件再发一次。
- 发放 handler 的 `durability=pipelined`。它保证回复时这笔发放已经 fsync，随后的 `CommitClaim` 才不会比本地发放“活得久”。改成缺省的 async 后，整机掉电可能丢掉已经回复的发放，而邮件已经标成已领，没有人会补发。

## 领取的过程

领取是三次调用，在 `game/controllers/mailbox.go` 的 `HandleMailboxClaim` 里：

| 步 | 调用 | 做什么 |
| --- | --- | --- |
| 1 | mail 服务 `ReserveClaim` | 交出附件和 token。token 对同一名玩家的同一封邮件恒定 |
| 2 | Nest 事务 `Sync_MailboxClaimReward` | 锁住 Player，附件到账，邮件 id 记进**领取账本**，两者在同一次提交里 |
| 3 | mail 服务 `CommitClaim` | 把邮件标成已领。同一个 token 幂等 |

三次调用拼不成一个事务，保证“至多到账一次”的是第 2 步的账本。发放成功而 `CommitClaim` 丢了的时候，重试会再预留、再进发放事务一次。组件在账本上认出这封邮件，什么都不写，返回 `Claimed=false` 和当前持有量，端点再把确认补上。

第 2 步用 `durability=pipelined`：Nest 入队后先放实体锁，等这笔记录 fsync 之后才回复。所以第 3 步让 mail 服务确认时，本地的发放已经持久。

中途失败时各自的去向：

| 情况 | 结果 |
| --- | --- |
| 预留被拒：邮件不存在、不是收件人、已过期、已领、正被占用 | 原样答 mail 服务的码，什么都没动 |
| 附件发不了：解不出、带不认识的字段、种类没登记、没通过校验 | `CancelClaim` 归还预留，答 `mailbox_attachment`，邮件保持未领 |
| 发放被拒：种类没有登记发放方式、邮件在排队期间过期、余额溢出、背包放不下、玩家还没进入游戏、提交失败 | 事务回滚，归还预留，答对应的码，邮件保持未领 |
| 发放成功但 `CommitClaim` 失败 | 照常答成功并记 ERROR。玩家下次再领这一封时，账本挡住重复发放并补上确认 |
| Nest 调用等结果超时，事务其实已经提交 | 这一次答错误码并归还预留。重试时账本认出这封邮件，不发第二笔，补上确认 |
| fsync 失败，Sender 答 `nest.ErrCommitIndeterminate`，实例被 fence | 按发放失败处理。实例从 WAL 恢复后再领：这笔在，只补确认；不在，重新发 |
| 预留成功后、发放前进程崩溃 | 邮件被占到 mail 服务的租约到期，缺省 30 秒。之后可以再领，什么都没丢 |
| 上一次已经完整成功，只是回包丢了 | 重发收到 mail 服务的“已领取”码，客户端当作已领 |

账本怎么清理：每次首次发放时，组件顺手清掉“邮件过期后又过了 `mailbox.ledger_prune_grace`”的记录，没有单独的清扫任务。已经过期、又不在账本里的邮件一律拒绝首次发放，按发放执行时 Nest 冻结的业务时间判断，错误码和 mail 服务拒绝过期邮件时相同。

## 接口参考

### 服务端函数

`game/modules/mailbox` 包不碰实体，别的功能和测试都可以 import。附件的编码、校验和账本的时间规则是纯函数。`SendTo` 会调 mail 服务，`Start` 会启动消费者。

| 函数或常量 | 作用 |
| --- | --- |
| `SendTo(ctx context.Context, mailer Sender, letter Letter) (svcmail.Envelope, error)` | 给一名玩家发一封邮件 |
| `Coins(amount int64) Attachment` | 构造金币附件 |
| `Encode(attachment Attachment) ([]byte, error)` | 把附件编码成交给 mail 服务的字节，先校验 |
| `Decode(raw []byte) (Attachment, error)` | 解析附件字节。带不认识的字段、种类没登记、没通过校验都拒绝 |
| `Validate(attachment Attachment) error` | 种类登记过、数量为正、通过这个种类自己的校验。`Encode`、`Decode` 和发放入口共用它 |
| `RegisterType(kind Type, validate Validator)` | 登记一种附件的名字与校验 |
| `Registered(kind Type) bool` | 这个种类登记过没有 |
| `ClaimWindowClosed(expiresAtUnix, nowUnix int64) bool` | 这封邮件此刻是否已经不能首次发放 |
| `LedgerMayForget(expiresAtUnix, nowUnix int64) bool` | 这条账本记录此刻能否清掉 |
| `LedgerPruneGraceSeconds() int64` | 读配置的账本宽限，单位秒 |
| `UseConfig(value Config)`、`CurrentConfig() Config` | 换上和读取当前配置。进程启动时由 bootstrap 调一次 `UseConfig` |
| `Start(registry *app.Registry) (func(context.Context) error, error)` | 模块的运行时入口，启动联动登记的消费者。只装 mailbox 时没有消费者 |
| `TypeCoins` | 金币附件的种类名 `"coins"`，号必须为 0 |
| `DefaultExpiresInSeconds` | 邮件缺省保留期，7 天 |
| `ErrLetterInvalid` | 这封信本身发不出去 |

`game/components/mailbox` 包：

| 函数 | 作用 |
| --- | --- |
| `RegisterMailboxGrant(kind gamemailbox.Type, grant MailboxGrant)` | 登记一种附件的发放方式，`MailboxGrant{Grant, Held}` |
| `MailboxGrantable(kind gamemailbox.Type) bool` | 这个种类有没有登记发放方式。列表端点用它回答“可领” |

### 组件方法

Mailbox 组件挂在 Player 上，类型号是 `mailbox.CompTypeMailbox`。在已经锁住 Player 的 handler 里通过 `Mailbox()` 拿到它，handler 的目标参数写生成的 `view.IMailboxEntity`。

| 方法 | 作用 |
| --- | --- |
| `Claim(mailID string, attachment MailboxAttachment, expiresAtUnix, nowUnix int64) (MailboxClaimResult, error)` | 把这封邮件的附件发给玩家，每封至多一次。返回 `MailboxClaimResult{Claimed, Held}`，`Claimed` 为 false 表示这封已经到过账，这一次什么都没改 |
| `Claimed(mailID string) bool` | 这封邮件是否在账本里 |
| `LedgerSize() int` | 账本里的记录数 |

### 发放事务

Nest handler `handlerMailboxClaimReward` 在 `game/handler/mailbox_claim_reward.go`，声明是 `rollback=undo durability=pipelined`，不对客户端开放。它调组件的 `Claim`。端点用生成的 Sender 调它：

```go
result, err := syncsender.NewMailboxClaimRewardSender(client).Sync_MailboxClaimReward(
	ctx, entityID, mailID, attachmentType, attachmentID, amount, expiresAtUnix)
```

附件按种类、号、数量三个基本类型传。业务时间由 Nest 在发放执行时填，不由调用方传。

### 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.MailboxLedger`（`MailboxLedger{Claims}`） | 已到账的邮件 id → 这封邮件自己的过期时刻，Unix 秒 | 是 | 否 |

邮件正文、已读未读、是否已领都在 mail 服务里，不在 Player 上。

### 错误码

| 码 | 含义 |
| --- | --- |
| `mailbox_invalid` | 发放入口收到空的邮件 id、非正的数量，或者没有过期时刻 |
| `mailbox_attachment` | 附件这一版发不了：解不出、带不认识的字段、种类没登记、没通过校验、没有登记发放方式。邮件保持未领 |

邮件不存在、已过期、已领取、正被占用，由 mail 服务答它自己的码。余额溢出、背包放不下，原样透出 wallet、bag 的码。

### 日志

成功的操作各记一条 Info 日志：

| 日志 | 位置 | 字段 |
| --- | --- | --- |
| `mailbox: claim confirmed` | `game/controllers/mailbox.go` | `player_id`、`mail_id`、`attachment_type`、`item_id`、`amount`、`held`、`newly_granted` |
| `mailbox: send confirmed` | `game/modules/mailbox/mailbox_send.go` | `player_id`、`mail_id` |
| `mailbox: level reward mail confirmed` | `game/modules/mailbox/mailbox_profile.go` | `player_id`、`from_level`、`to_level`、`mail_id`、`effect_id` |

发件日志不记 `RequestID`、标题和正文，因为发件键可能由兑换码派生。重试用邮件号关联。

### 文件位置

| 路径 | 内容 |
| --- | --- |
| `protocol/def/mailbox_list.go`、`protocol/def/mailbox_claim.go` | 协议定义 |
| `game/controllers/mailbox.go` | 端点 `HandleMailboxList`、`HandleMailboxClaim` |
| `game/handler/mailbox_claim_reward.go` | 发放事务的 handler |
| `game/components/mailbox/mailbox.go` | 组件逻辑、类型号、工厂登记 |
| `game/components/mailbox/grant.go` | 发放方式的登记点 |
| `game/view/component_mailbox.go` | 组件对外接口，`MailboxAttachment`、`MailboxClaimResult` 的定义 |
| `game/modules/mailbox/mailbox.go` | 附件的格式、种类登记点、账本的时间规则 |
| `game/modules/mailbox/mailbox_send.go` | `SendTo` |
| `game/modules/mailbox/mailbox_config.go` | 配置声明 |
| `game/modules/mailbox/mailbox_runtime.go` | `Start` |
| `db/def/mailbox.go` | `MailboxLedger` |
| `internal/errors/mailbox.go` | 错误码 |

## 和其他模块配合

| 一起装的模块 | 多出来的东西 |
| --- | --- |
| [bag](../bag/README.md) | 道具附件 `item` |
| [enter](../enter/README.md) | 玩家进入游戏时把属于他的全服邮件合并进邮箱 |
| [gm](../gm/README.md) | GM 命令 `gm.mail.send` |
| [profile](../profile/README.md) | 升级奖励邮件 |
| [rehome](../rehome/README.md) | 换服离开前追平旧服的全服邮件 |
| [activity](../activity/README.md) | 活动结算发邮件 |

### 道具附件

装了 bag 之后多一种附件 `item`。发件方用 `mailbox.Item(itemID, amount)` 构造，线上格式是 `{"type":"item","id":1001,"amount":3}`。领取时道具经 `Bag().Add` 进背包，和账本在同一笔事务里。背包拒绝时邮件保持未领，玩家腾出位置之后还能再领。背包不会只放进一部分。

### 进入时拉全服邮件

装了 enter 之后，玩家进入游戏时会调 mail 服务的 `PullBroadcasts`，把离线期间发出、属于他的全服邮件合并进邮箱。mail 服务的全服邮件怎么启用，见 [Service 篇](../../docs/framework/guide/09-services.md)的“Mail 全服邮件”一节。工程没有启用时，这一步什么都不合并。

哪些邮件属于这名玩家由**画像**决定。画像规则在工程的 `BroadcastProfileOnEnter`（`game/controllers/mailbox_enter.go`），这个函数归你，可以改。缺省规则：

| 画像内容 | 缺省取值 |
| --- | --- |
| 注册时间 | 会话带着 account 的角色创建时间（`svcaccount.RoleCreatedAtClaim`，Unix 秒）时用它，否则用首次进入游戏的时间。两个都没有就不拉取 |
| 范围 | 会话带着承载服（`svcaccount.ServerIDClaim`）时加上这个服的范围 `svcmail.ServerScope`。原服（`svcaccount.OriginServerIDClaim`）与承载服不同时，另加原服的范围 |
| 业务条件 | 等级、渠道这类条件放进 `Attributes`，由 `LazyBroadcastConfig.Eligible` 判断 |

mail 服务内置的条件是“注册早于邮件发送才收得到”，所以新玩家收不到建号之前的全服邮件。

### GM 补偿邮件

装了 gm 之后多一条 GM 命令 `gm.mail.send`，给单个玩家发补偿邮件。

| 参数 | 含义 |
| --- | --- |
| `player_id` | 收件人 |
| `subject`、`body` | 标题与正文，标题不能为空 |
| `attachment` | 可选，格式同附件的线上格式 |
| `request_id` | 稳定的请求号，1 到 64 字节。同一个 `request_id` 可以重试，只产生一封 |
| `note` | 审计备注 |

命令先确认收件人存在，不会创建不存在的 Player。成功时返回 `mail_id` 和 `recipients`。

### 升级奖励邮件

`roost module add mailbox profile` 会装上三样东西：升级事件的监听、effect 的生产与消费、模块启动接线。不用手写服务初始化。

奖励规则归工程，在 `game/components/mailbox/mailbox_profile_rules.go`：

```go
var MailboxProfileReward = func(from, to int32) mailbox.Attachment {
	return mailbox.Attachment{}
}
```

缺省返回零值，不发奖，也不产生 effect。改成你的规则，例如每升一级送 10 金币：

```go
var MailboxProfileReward = func(from, to int32) mailbox.Attachment {
	return mailbox.Coins(int64(to-from) * 10)
}
```

装了 bag 时也可以返回 `mailbox.Item(id, count)`。

写规则时注意：

- 一次经验发放从 `from` 升到 `to`，规则只调用一次，只生成一封邮件，奖励要覆盖 `from+1` 到 `to` 的全部等级。不要逐级发邮件。
- 规则在升级事务里执行，不能做 I/O。
- 返回非法附件时，错误会返回给 Nest，升级、属性成长和奖励 effect 一起回滚。
- 这个函数变量只在启动前设置。要热更规则，就在函数内部读一个线程安全的规则源，不要并发改写变量本身。

它是这样工作的：

1. 组件上的监听 `OnProfileLevelUp`（`//roost:listen priority=20`）收到实体事件 `event.ProfileLevelUp`，调规则。
2. `ProfileReward`（`game/modules/mailbox/mailbox_profile.go`）在升级事务里冻结玩家号、起止等级和附件，经 `nest.Emit` 和 DAO 的变化进同一条 WAL。
3. 消费者走框架的 `SubscribeEffects`，拿 `EffectID` 当 `RequestID` 调 `SendTo`。

| 项 | 值 |
| --- | --- |
| effect topic | `mailbox.profile_reward`（`TopicProfileReward`） |
| 消费者的 durable 名 | `<业务服务>-profile-reward-mail` |
| 邮件保留期 | 7 天 |

消费者不再查奖励规则，所以热更只影响之后的升级。邮件已经发出而消费记录或 ACK 没完成时，重试返回原信封，不会用新奖励覆盖第一次的邮件。坏载荷和永久非法的附件标记为毒消息并告警，传输错误保留重试。订阅登记为 App 的输入，App 停机时先排空它，再关 Nest 与存储。

邮件的标题和正文写在 `consumeProfileReward` 里，要改文案就改那里。game-demo 也用这组联动，只改了奖励规则：一次升级操作送一瓶法力药水，连升多级也只送一瓶。

### 换服时的全服邮件

装了 rehome 之后，离开钩子（`game/controllers/mailbox_rehome.go`）先向换服目录核实在途绑定，再调 mail 服务的 `CloseBroadcastScope`。

离开源服时：

- 对已经拉过全服邮件的玩家，mail 服务在同一次邮箱更新里按旧画像合并到当前账本头，停用旧画像，并记下绑定代数与尝试序号。
- 邮箱满了还没追平时，只保存已经合并的进度，不停用画像，钩子以 `ErrMailboxFull` 中止换服。
- 已经关闭的同一次离开可以重试，不会消费界线之后的全服邮件。
- 工程没有启用全服邮件时不需要切换。从未提供过画像的玩家照常能读直接发给他的邮件。

到达目标服之后：

- enter 联动的进入钩子按当前绑定拉取。拉取失败不阻塞登录。新画像没送达 mail 服务之前，`Summary` 只汇总已有条目，不推进水位。
- 装了 enter 时，`MailboxList` 收到 `CodeBroadcastProfileRequired` 会从会话取注册时间、向目录核实当前服，重新拉取再列一次。仍然失败只拒绝这一次邮箱请求。
- 旧服迟到的请求不能重新启用旧画像。换服中止后，源服的新绑定快照可以恢复收信。

你自己写的拉取入口，例如公会或属性变化时重拉，在工程用了换服时也要带上可信的 `BroadcastProfile.Binding`。不要采信客户端请求里的这些值。

给已经在用换服的工程升级 mail 或本模块时，按这个顺序：

1. 暂停换服。
2. 升级全部 mail 实例。
3. 同步模板改动并升级 game，包括你自己写的画像提交方。
4. 恢复换服。

### 活动结算发邮件

装了 activity 之后多一个 `SendReward`，在 activity 这一侧。它用活动期次和收件人组成稳定的幂等键，再调 `mailbox.SendTo`，结算重试不会重复发件。

## 限制

发件：

- `SendTo` 一次只给一名玩家发一封，至多一份附件。它不发全服邮件，也不群发。“100 金币加 3 个道具”要发两封。
- 没有已读、删除、一键领取的协议，需要时要自己写。
- 没有玩家之间互发邮件的协议。玩家送礼可以装 gift。
- 邮件存在 mail 服务里。要把邮件存进游戏服自己的库，或者一封带多份附件，这个模块不适用，可以借鉴它“跨进程三步领取、中间一步在游戏服事务里记账本”的做法自己写。
- 发得出去不等于领得到。`Encode` 只跑纯函数校验，道具号在不在道具表里、数量超不超背包上限要到领取时才知道。发了超过单种上限的道具，这封邮件每次领取都会被背包拒绝，直到过期。发件方要自己保证道具存在、数量不超限。
- 只登记了校验、没登记发放方式的附件种类，解得出来，列表里看得见，但领不了。
- 不经 `Encode`、自己拼附件字节的发件方要注意两点：带不认识的字段会被拒绝；Go 的 JSON 解码对键名大小写不敏感。

领取：

- `CommitClaim` 丢失之后没有后台补偿。附件已经到账，邮件在列表里仍显示可领，要等玩家再点一次才补上确认。
- 列表不取实体锁。背包满的时候道具邮件仍显示可领，领取时被背包拒绝，邮件保持未领。
- 领取账本存在 Player 文档里，每次首次发放会遍历一遍。它的大小受 mail 服务对单个邮箱的上限约束。
- 账本在邮件过期后再过 `mailbox.ledger_prune_grace` 就忘掉这封邮件。game 进程之间的业务时钟差超过这个宽限时，已经忘掉的邮件可能被晚到的重放再发一次。让时钟差保持在宽限以内，不要把宽限调到比时钟差小。
- 新旧进程混跑时，旧进程把新种类当成未知附件拒绝并归还预留。玩家可能看到同一封邮件时而可领、时而不可领。邮件保持未领，认识这个种类的版本上线后还能领。
- 领取跨 game 和 mail 两个进程。mail 服务不可用时列表和领取都会失败。
- 成功日志在提交返回后才写，幂等确认时可能重复出现。不要拿它当资产流水，要对账请自己记流水。

全服邮件：

- 进入钩子不在事务里。它失败只记日志，不让登录失败，下一次进入再做。必须成功的事不要放在这个钩子里。
- 缺省画像只有注册时间和服的范围。要按公会发全服邮件，在 `BroadcastProfileOnEnter` 里加 `svcmail.GuildScope`，并在玩家进出公会之后再拉一次。不重拉的话，mail 服务会按旧范围合并，被越过的邮件之后补不回来。
- 会话里没有角色创建时间时，注册时间退回首次进入游戏的时间。这只会让玩家少收，不会多收。
- 换服前邮箱满、还有旧服的全服邮件没合并进来时，换服会被中止，要玩家先清邮件。中止原因只在 rehome 的 Warn 日志和向 account 中止时带的 reason 里，客户端没有专门的提示码。
- 升级不会回退全服邮件的水位。升级前已经被跳过的全服邮件不会自动补发。

规则：

- 升级奖励规则和全服邮件画像都是工程里的 Go 函数，没有配置表，改规则要改代码。

## 测试

```sh
roost module verify mailbox
```

模块自带的场景是离线的，在一个进程里跑：发放事务用真实的 Nest 引擎加替身提交器，端点用真实的 mail `Service` 加内存存储。场景按配置的缺省值跑，不读工程的 yaml。

真实依赖的用例不在 `roost module verify` 里，要带上构建标签单独跑。两个环境变量必填：

```sh
ROOST_MAILBOX_IT_NATS_URL=<NATS 地址> ROOST_MAILBOX_IT_REDIS_ADDR=<Redis 地址> \
  go test -tags=integration -count=1 -run '^TestMailboxRealDependencies' ./game/controllers
```

这组用例让端点经真实的 NATS 调用 Redis 存储的 mail 服务，core 与 jetstream 两种 RPC 传输各跑一遍，覆盖答复超时、mail 服务停机重启和连接断开后的重投。

测试没有覆盖这些情况，上线前要自己验证：

- 真实依赖的用例里 Nest 仍是替身提交器。Redis Cluster、跨机部署和容量没有跑过。
- 升级奖励联动的场景只证明事务内容和幂等调用的约定，没有覆盖真实 WAL、JetStream、Mongo、Redis 的故障恢复。
- 换服联动的场景用真实的 mail `Service` 加内存存储，没有在多进程的 Redis、NATS 部署下验证过。
