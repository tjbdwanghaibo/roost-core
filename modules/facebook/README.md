# facebook

给每名玩家配一个伴生的 **Facebook 实体**，当作邀请收件箱。Player 只有承载它的 game 进程能写，所以邀请没法直接交给连在别的 game 上、或者此刻离线的玩家。Facebook 是共享模式的 Remote 实体，任何 game 进程都能在 Nest 事务里写它：邀请先记进收件人的 Facebook，再告知收件人连着的那个 game 进程去推送。

```sh
roost module add facebook
```

没有模块依赖。它需要 nest 和 remote_entity 两个 Mod，安装时会自动补上 remote_entity，同步总线随它一起带上。运行时需要 Mongo、Redis、NATS。

team 依赖它，装 team 时会一起装上，所以通常不用单独装。只在一个进程里、不用落库的提醒直接推送就行，用不着它。

## 用法

要让别的功能也能跨 game 投邀请，做三件事。下面的入口都在 `game/modules/facebook` 包里。`Deliver` 和 `Invites` 要做 I/O，只能在 Nest handler 之外调用。

### 投递一份邀请

邀请先在来源实体（比如队伍）上提交。提交之后调 `Deliver`：

```go
invite := facebook.Invite{To: invitee, Source: teamID, From: inviter, ExpireAt: expireAt}
if err := facebook.Deliver(ctx, registry, nestClient, invite); err != nil {
	slog.DebugContext(ctx, "invite not recorded", "err", err) // 邀请已经成交，这里只记日志
}
```

`Deliver` 依次做三步：

1. 把收件人的 Facebook 装进本进程内存（`Ensure`）。
2. 用一笔 Nest 事务把邀请记进收件箱。
3. 告知：本进程直接交给登记的处理，同时在同步总线上广播给别的 game 进程。

第 1、2 步失败也照样告知，因为推送里带着来源号，收件人凭它就能接受。返回值是记录这一步的错误，没记下时是 `ErrNotRecorded`。来源实体上的邀请不会因为投递失败而撤销。

`Invite` 的字段不合法时，`Deliver` 直接返回 `ErrNotRecorded`，不记录也不告知。

### 在收件人所在的进程推送

在 `init` 里按来源实体的种类登记一个处理：

```go
func init() {
	facebook.OnInvite(teamentity.EntityKindTeam, notifyInvite)
}

func notifyInvite(ctx context.Context, registry *app.Registry, invite facebook.Invite) {
	// 收件人连在本进程就推送，不在就什么都不做
}
```

每个收到告知的 game 进程都会调用这个处理，收件人是否连在本进程由它自己判断。它在投递或总线回调的 goroutine 里执行，不在任何实体锁里，不要阻塞太久。

`OnInvite` 只能在 `init` 里调用。传 nil 或者同一个种类登记两次会 panic。

### 查收件箱

```go
invites, err := facebook.Invites(ctx, registry, nestClient, playerID)
```

返回还没过期的邀请，按来源号升序。收件箱里可能混着几种来源，按来源种类过滤出自己的，再逐条到来源实体上核对。team 的 `TeamInvites` 就是这么做的。

模块没有客户端协议。客户端查邀请要走使用它的功能自己的协议。

## 服务端入口

包 `game/modules/facebook`：

| 入口 | 作用 |
| --- | --- |
| `EntityID(player int64) (int64, error)` | 算出玩家的 Facebook 号 |
| `Ensure(ctx, registry, player) (int64, error)` | 把 Facebook 装进本进程内存，返回号。权威里有就读出来，没有就新建一个空的 |
| `Deliver(ctx, registry, client, invite Invite) error` | 投递一份已经在来源实体上成交的邀请 |
| `Invites(ctx, registry, client, player) ([]view.FacebookInvite, error)` | 读收件箱里还没过期的邀请 |
| `OnInvite(kind entity.EntityKind, notify Notify)` | 登记某种来源实体的告知处理 |
| `Start(registry) (func(context.Context) error, error)` | 模块运行时，订阅同步总线上的告知。由清单的 `runtime.start` 调用 |

`registry` 是 `*app.Registry`，`client` 是 `nest.Client`。

相关的类型和常量：

| 名字 | 内容 |
| --- | --- |
| `Invite{To, Source, From, ExpireAt}` | 一份要投递的邀请。`To`、`From` 是玩家号，`Source` 是发出邀请的实体完整号，`ExpireAt` 是过期时刻（业务时间，Unix 毫秒） |
| `view.FacebookInvite{Source, From, ExpireAt}` | 收件箱里的一份邀请。接受时要用的是 `Source` |
| `Notify` | `func(ctx context.Context, registry *app.Registry, invite Invite)` |
| `Topic` | 同步总线上告知的主题，值是 `"facebook"` |
| `ErrNotRecorded` | 收件箱没有记下这份邀请：已经过期、来源或邀请人不合法，或者收件箱满了 |

`Invites` 在两种情况下直接返回空，不报错：

- Facebook 还没有所有权记录，也就是从来没有邀请投递成功过。这时只读一次所有权，不经过 Nest。
- 所有权记录在，但还没有任何提交，比如别的 game 第一次写到一半。

模块没有配置键，也没有错误码。

## 组件和 handler

组件 `Facebook` 在 `game/components/facebook/facebook.go`，对外接口是 `view.Facebook`。只在 Facebook 被 Nest 锁住期间调用。

| 方法 | 作用 |
| --- | --- |
| `Note(source, from, expireAt, now int64) bool` | 把一份邀请记进收件箱，返回记下没有 |
| `Invites(now int64) []view.FacebookInvite` | 列出此刻还没过期的邀请，按来源号升序。只读 |

Nest handler 在 `game/handler/`，目标参数是 `view.IFacebookEntity`，都只锁一个 Facebook：

| handler | 标记 | 作用 |
| --- | --- | --- |
| `handlerFacebookNote` | `rollback=undo`，持久级别是缺省的 async | 调 `Note`，返回记下没有。由 `Deliver` 调用 |
| `handlerFacebookInvites` | `durability=memory` | 调 `Invites`，只读。由模块入口 `Invites` 调用 |

### 收件箱的规则

`Note` 按下面的规则记录：

- 邀请已经过期、来源不是实体号、或者没有邀请人时不记，也不写任何东西。
- 每次记录前先清掉已经过期的记录。
- 同一个来源再来一份邀请，只会延长过期时刻，不会缩短。迟到的旧告知不会覆盖续期。
- 收件箱最多 64 条（`MaxInvites`），各来源合计。记满时新来源的邀请不记，已有来源的照常续期。
- 恰好到过期时刻那一刻就算过期。

## 实体和数据

实体 `Facebook` 在 `game/entities/facebook`，声明是：

```text
category=entity.EntityCategoryRemote remote=managed service=<game> ownership=shared
```

它和 team 的 Team 一样归 game 服务，是共享 kind，不挂心跳。共享 kind 的机制见 [Remote 实体](../../docs/framework/REMOTE_ENTITY.md)。

Facebook 的号由玩家号直接算出来：`entity.BuildEntityID(玩家号, facebook.EntityKindFacebook)`。它和 Player 用同一个唯一号，只是 kind 不同。所以不需要发号器，只用 `GetOrCreate`，不用 `Create`。号和承载 sid 无关，玩家换服时 Facebook 不用搬。

第一次要写它的 game 负责建它，目前就是发邀请的一方。`Ensure` 只把实体装进内存，所有权记录在第一次写入时建立，一条插入就写成共享的。两个 game 同时第一次投给同一个人，两份都记得上。新建的实例如果在第一次写入之前进程就停了，不会留下任何东西。写入认领之后、提交之前进程停了，留下的是一条共享的空记录，别的 game 照常写。

状态定义在 `db/def/facebook.go`，集合 `facebook`，在主库：

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `FacebookDao.Invites` | 收件箱。键是发出邀请的实体完整号，值是 `FacebookInvite{From, ExpireAt}` | 是 | 否 |

`From` 是邀请人的玩家号，`ExpireAt` 是过期时刻。

## 告知

`Start` 订阅同步总线的 `facebook` 主题。订阅登记为 App 的外部输入，停机第一步就退订并排空在途的回调。

每次投递向全部 game 进程广播一条消息：

| 项 | 值 |
| --- | --- |
| 主题 | `facebook`，实际主题前面加上 `syncbus.prefix` |
| 消息体 | JSON，字段 `to`、`source`、`from`、`expire_at` |
| `MessageID` | `facebook:<to>:<source>:<expire_at>` |
| `Key` | 收件人玩家号 |
| `Version` | 过期时刻 |

收到的告知按来源实体的种类交给 `OnInvite` 登记的处理。下面几种告知会被丢弃：收到时已经过期的、来源种类没有登记处理的、解不出来或字段不合法的、消息键和收件人对不上的。

传输是 JetStream 时用可确认订阅，从订阅之后的新消息开始收，不回放旧告知。普通 NATS 是至多一次。

投递、广播、推送失败都只记 Debug 日志。读收件箱成功不记日志。

## 扩展

- 改收件箱上限：改 `game/components/facebook/facebook.go` 里的 `MaxInvites`。
- 加别的社交记录，比如好友申请、关注：在 `FacebookDao` 上加字段，写对应的 handler，同样只锁一个 Facebook。

有三样东西不要改：

- `FacebookDao` 的 store 键和集合名。
- 实体类别 `EntityCategoryRemote` 和 `ownership=shared`。去掉 `ownership=shared` 之后，第一次写就会把 Facebook 独占给一个 game，别的 game 再也投不进来。
- 号由玩家号算出的规则。换了规则，Facebook 和玩家就不再一一对应。

## 和其他模块配合

team 依赖它（`requires: [facebook]`）。队伍邀请提交之后经 `Deliver` 投给被邀请人，`TeamInvites` 读收件箱，`OnInvite` 登记的处理推 `TeamInvited`。用法见 [team](../team/README.md)。

## 限制

- 收件箱只是提示。邀请是否成立以来源实体为准，收件箱里的记录可能已经被接受、撤销或者满员。查询时逐条到来源实体核对，接受时由来源实体的事务再查一次。
- 投递在来源事务之后，不在同一笔事务里。投递失败时邀请照样有效，只是收件箱里可能没有这一条。业务要求“邀请成功，收件箱里就一定有”时，把 Facebook 放进来源的同一笔事务，代价是多拿一个共享 Remote 的分布式锁。
- 重发邀请会再投一次，推送可能重复。客户端按来源号合并。
- 告知是广播，没有按收件人所在的 game 路由。每次投递，每个 game 进程都要判断一次收件人在不在线。
- 普通 NATS 下告知至多一次，丢了不会补发，由客户端查收件箱补上。离线玩家收不到推送，登录后查收件箱。
- 记录用的是 async 持久级别。`Deliver` 返回时记录已经写进本进程的 WAL，Mongo 里的权威要等投影。别的 game 这时立刻查这个收件箱，可能还看不到。收件人凭推送里的来源号仍然能接受。
- 收件箱记满 64 条时，新来源的邀请记不进去，`Deliver` 返回 `ErrNotRecorded`，告知照发。
- 邀请一个从没登录过、甚至不存在的玩家号，也会建出一个 Facebook。每个号最多一个，里面只有一份收件箱。
- Facebook 是共享 kind，每次读写都要走共享准入：一把分布式锁加一次写许可，没有独占实体的快路径。它也不能退出共享模式。
- 没有拒绝邀请、已读标记、离线推送补发，也没有好友申请之类的其他社交记录。需要的话自己加。

## 测试

```sh
roost module verify facebook
```

handler 的用例使用真实的 Nest 引擎和生成的 DAO、Sender，提交器、Remote 外部锁和权威回执是内存替身。模块入口的用例用替身检查投递和告知的顺序，不经过真实的 Mongo、Redis、NATS。

跨进程的用例在框架仓库里，是 `scripts/test-social-real.sh` 跑的 `TestAllianceE2ESocialTeamInvite`。它生成 game-demo，起两个 game 进程，连真实的 Mongo、Redis、NATS，验证邀请能投给连在另一个 game 上的玩家和离线的玩家。运行前要用 `scripts/mirror-local.sh up` 起一套自己的依赖环境，其中包括 toxiproxy。这个用例跑的是 JetStream，普通 NATS 的告知路径只有替身用例覆盖。
