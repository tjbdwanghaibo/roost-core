# Service 领域服务

账号、邮件、聊天、排行这类能力有自己的数据和接口，框架把它们做成领域服务。这一篇讲怎么在本进程里使用它们，以及怎么把它们拆成单独的进程。

两个角色贯穿全篇：**owner** 是持有服务数据的一方，**client** 是调用方。领域实现和接口放在 `service`，配置和进程接线放在 `wiring`。

名词不熟的话先读[入门与术语](../getting-started/quickstart.md)。实现细节在[实现篇](../internals/09-services.md)，全部模块见[模块总目录](../README.md)。

## 1. 服务清单与目录

| 服务 | 领域实现位置 | 主要责任 | 详细文档 |
| --- | --- | --- | --- |
| mail | `service/mail` | 邮件信封、邮箱、发送意图与领取状态 | 见 §1B |
| match | `service/match` | 排队、分组、分区匹配、弹性成局与取消 | 见 §4.12～4.16 |
| session | `service/session` | 一次运行（Run）及关联资源、释放和清扫 | 见 §1A |
| account | `service/account` | 渠道身份验证、多游戏账号、票据、区服、合服与换服 | 见 §4.1～4.11 |
| platform | `service/platform` | 平台身份和相关管理能力 | — |
| global | `service/global` | 静态角色/区服路由 | — |
| activity | `service/activity` | 活动组、窗口、协调与结果投递 | — |
| chat | `service/chat` | 频道、消息保留与读取 | — |
| rank | `service/rank` | 排行更新、查询和幂等 | — |
| directory | `service/directory` | 全局名字目录的两阶段预留/提交/释放 | 见 §4.18 |
| physicsroom | `service/physicsroom` | 50Hz 原生 PhysX 多房间、关卡流程与骨骼复制 | [物理房间服务](physics-room.md) |
| lobby | `service/lobby` | 无玩法房间的创建、目录检索、准入校验与 relay 令牌签发 | [大厅服 lobby](../networking/lobby.md) |
| relay | `service/relay` | 房主即 host 的帧转发、成员席位与断线换 host | [转发服 relay](../networking/relay.md) |

全部十三个领域的实现和服务运行逻辑都在 `service/` 下，`wiring/` 提供对应的本地 Mod、远端 ClientMod 和进程接线。

`directory` 是嵌入能力，不单独起进程。`game-demo` 模板托管九个总线领域服务（account、activity、chat、global、mail、match、platform、rank、session），再加上 `game` 和 `alliance`，一共十一个进程；`alliance` 是联盟业务模块，见 [alliance 模块](../../modules/alliance/README.md)。`lobby` 与 `relay` 可通过 `roost project new -template lobby` 或 `roost add lobby / relay` 独立托管；`physicsroom` 使用固定 owner SID 装配，按物理玩法需要独立部署。

## 1A. Session：记录一次运行

`service/session` 管理副本、试炼这类“一次运行”的记录，领域对象叫 `Run`。它记录 owner、运行种类、请求幂等 ID、期限、终态和外部资源引用。

一次运行的流程：

1. 业务调用 `Enter` 建立运行。
2. 分配了场景或其他资源后，调用 `Attach` 登记资源引用。
3. `Finish`、`Leave` 和到期清扫都走统一的释放流程。

资源是什么、怎么释放，由业务实现的 `Releaser` 决定。配置里必须提供这个协作者。session 服务不模拟场景、战斗或 Room。

Run 和下面三种身份互相独立：

| 身份 | 表示什么 |
| --- | --- |
| Gate Session | 网络连接与绑定 |
| Account token | 登录认证 |
| Sync SessionID | 同步生命周期 |

所以玩家断线不会自动结束副本，释放一个 Run 也不会关闭玩家连接。两件事要分别处理。

周期运行由领域 Server 持有，Wiring 只构造 runtime 并把生命周期委托给它。源码入口：

- [Session 接口](../../service/session/session_rpc.go)
- [Run 与 Resource](../../service/session/types.go)
- [配置与释放流程](../../service/session/service.go)
- [待清扫入口](../../service/session/sweep_source.go)

Gate 属于网络接入层（`infra/network/gateway` 与 `wiring/gate`），不在领域服务清单内，支持嵌入 Game 与独立 Gate 两种部署，以及 TCP、WebSocket 和 Dual 混合传输，详见[Gate 与 Game 接入](../networking/gateway.md)。

## 1C. 物理房间、Lobby 与 Relay

这三个领域服务面向实时联机场景，不走通用总线队列组的随机路由，各有独立的接入形态：

| 服务 | 协议与路由特征 | 适用场景与详细文档 |
| --- | --- | --- |
| `service/physicsroom` | 50Hz PhysX 世界驻留内存，Game 经 Core NATS / MessagePack 向**固定 owner SID** 发起 `Rooms` RPC（`Describe` / `Create` / `Join` / `Submit` / `Poll` / `Leave` / `Destroy`），再经 Gate 推送 RP4/RC2 Chunk 帧 | 权威物理闯关、多刚体角色骨骼复制、关卡区域触发与重生；详参[物理房间服务](physics-room.md) |
| `service/lobby` | 无状态 HTTP JSON 服务，依赖 Redis 维护带 TTL 的房间目录，调用 `account.ValidateGameToken` 验权，经 etcd 发现 relay 实例并签发 `rt1` 令牌，经 NATS 接收房间事件与响应准入校验 | 房主客户端承载逻辑的开房间联机；详参[大厅服 lobby](../networking/lobby.md) |
| `service/relay` | 面向客户端的 TCP / WebSocket 帧转发服（复用 `client/wire` 16 字节头和 `wsconn`），不解析游戏载荷；维护房主/成员槽位、心跳、快照缓存与断线换 host，并经 NATS 向 lobby 验权与上报状态 | 与 lobby 配套的开房间联机转发；详参[转发服 relay](../networking/relay.md) |

## 1B. Mail：发全服邮件

受众是 `AudienceBroadcast` 的邮件发给一批人，范围可以是全服（`""`）、单服或公会。这类邮件怎样到达每个邮箱，由 `Config.Broadcast`（类型 `mail.Deliverer`）决定。缺省是 `nil`，这时广播会被拒绝。

框架内置一种策略 `mail.NewLazyBroadcast`：全局邮件只存一份信封，玩家的邮箱在拉取时把它合并进来。

### 启用内置策略

让生成骨架里的 `Broadcast()` 返回它：

```go
func Broadcast() mail.Deliverer { return mail.NewLazyBroadcast(mail.LazyBroadcastConfig{}) }
```

owner Mod 会在同一个 `key_prefix` 下给它一份 Redis 账本：账本在 `<key_prefix>:bcast:ledger`，版本提示在 `<key_prefix>:bcast:version`。

如果你直接调用 `mail.New`，要自己提供 `Index`：生产用 `NewRedisBroadcastIndex`，测试用 `NewMemoryBroadcastIndex`。

### 全局邮件 ID 与账本

广播发出时，`Deliver` 把它登记进账本，并分配一个单调递增的全局邮件 ID（`GlobalMail.ID`）。

账本是一个版本化文档。分配 ID 和登记在同一次 compare-and-set 里完成，所以账本头以下的 ID 全部可见，玩家的水位只需要记一个数字。登记按信封 id 幂等，发送重放是安全的。

### 拉取时机

- 登录端点调用一次 `Mail.PullBroadcasts(ctx, playerID, BroadcastProfile)`。
- `List` 和 `Summary` 之前会再检查一次。账本头不高于玩家水位时，只花一次 O(1) 的版本读。进程内缓存了账本，版本提示没变就不重读。
- 没调用过 `PullBroadcasts` 的玩家没有画像，不会合并。
- 没配置 LazyBroadcast 时，`PullBroadcasts` 只返回摘要，所以登录端点可以无条件调用它。

### 画像

`BroadcastProfile` 由登录端点给出，记在邮箱里。`List` 和 `Summary` 用最近一次的画像。主要字段：

| 字段 | 含义 |
| --- | --- |
| `Scopes` | 玩家所属的范围。用 `mail.ServerScope(sid)`、`mail.GuildScope(guildID)` 生成。发件方填 `SendRequest.Scope` 时用同一写法 |
| `RegisteredAtUnix` | 必填。取 account 的 `Role.CreatedAtUnix`。game-demo 由认证器写进 `svcaccount.RoleCreatedAtClaim`，在 `enter_game` 里读出 |
| `Attributes` | 业务谓词 `Eligible` 的输入 |

公会成员关系由业务提供。玩家入会或退会后，要再调一次 `PullBroadcasts`。

### 合并

每个玩家有一个水位 `Mailbox.BroadcastWatermark`，表示已合并到的最大全局邮件 ID。

合并在邮箱的同一次 compare-and-set 里完成。符合下面全部条件的全局邮件会写成邮箱条目：ID 大于水位、范围匹配、未过期、未撤回、满足条件。条目的键是广播信封 id，`Entry.GlobalID` 和 `Item.GlobalID` 记全局邮件 ID。然后水位推进到账本头。

合并后的行为：

- 并发的登录加 List、重复拉取，都只合并一次。
- 已读、已领、删除记在玩家自己的那一条上。附件沿用恒定 token，只能领一次。
- 删除后即使条目被保留策略清掉，水位也会挡住再次合并。
- 合并来的范围邮件领取时不必再给 scope。条目带 `GlobalID` 就是收件凭证。

### 邮箱满时

邮箱满（全是未读）时，合并停在放不下的那封之前，水位不越过它。玩家腾出位置后会补上。这时会计 `refused:merge_broadcast:mailbox_full`。

这是正常背压，`List`、`Summary` 和 `PullBroadcasts` 仍然成功。`Summary.BroadcastsBehind` 标出这一次合并没有追平。需要确认“已追平”的调用方必须看这个字段。例如换服离开前按旧范围合并（mailbox 的 `with/rehome`），遇到它就中止换服。

### 条件

内置条件是“注册时间早于发送时间”，按秒比较，严格早于。所以新注册的玩家收不到旧补偿。

业务谓词 `LazyBroadcastConfig.Eligible(profile, mail)` 在内置条件之后过滤，输入放进 `Attributes`。它在 compare-and-set 回调里，可能执行多次，所以必须是纯函数，不做 I/O。

被判为不满足的邮件，水位会越过它，之后不再重新判断。

### 单角色换服

- 源服用 `CloseBroadcastScope` 把“已追平”和“停用旧画像”一起落库。还没追平就不能换走。
- 等待新画像期间，`List` 返回 `CodeBroadcastProfileRequired`，不按旧范围推进水位。
- `PullBroadcasts` 用权威绑定代数和换服序号隔离过期调用。

部署顺序和自定义入口的要求见 [mailbox 模块说明](../../modules/mailbox/README.md)。

### 有效期

`Summary` 和 `List` 都会清理已知过期、且没有未决领取的条目，不需要等新广播或先打开列表。

全局邮件过期后不再合并。已合并的那份按个人邮件的有效期处理：条目的过期就是信封自己的 `ExpiresAtUnix`，和全局邮件相同。撤回或从账本回收都不影响它。

### 撤回

调用 `Mail.RevokeBroadcast(mailID)`：

- 还没合并的不再合并，已经合并的不动。
- 重复撤回返回 false。
- 账本里没有这封（不是 lazy 广播，或已过期）时报 `ErrMailMissing`。

### 账本上界与回收

未过期的全局邮件最多 `LazyBroadcastConfig.MaxActive` 条，缺省 `DefaultMaxActiveBroadcasts` = 1000。超过时发布以 `ErrBroadcastFull`（590116）拒绝，发送方看到 `ErrConflict`，可以重试。

过期记录在下一次发布或撤回时从账本移除。撤回的记录保留到过期，用来挡住发送重放再次登记。所以账本至多是“上界条数 + 上次写入后才过期的条数”。

源码入口：[broadcast.go](../../service/mail/broadcast.go)、[service.go](../../service/mail/service.go) 的 `PullBroadcasts` 与 `refreshMailbox`、[mail_mod.go](../../wiring/mail/mail_mod.go)。

## 2. owner 与调用方

owner Mod 持有存储，发布公开接口和 `.local`。Server 注册总线 handler，运行周期工作。

调用方使用 ClientMod 或 BusClient，只依赖公开契约。同进程也走同一个能力接口。业务不要把公开接口断言成具体的 Service。

RPC 生成物分两半：

| 半边 | 所在位置 | 内容 |
| --- | --- | --- |
| 传输 | 接口包 | wire、handler、BusClient |
| 装配 | wiring | 接线 Server、ClientMod、OwnerCapabilities |

Admin、Sweep、ForceRelease 这类运维本地能力不要自动暴露成任意总线调用。affinity 需要 discovery 支撑，缺了 discovery 时不要装成一个看似有效的路由。

### 接收端期限

普通 Bus RPC（`Bus.HandleRpc` / `CallTo`）的 handler 拿到的 `RpcContext.Context()` 是接收端 Bus 的基础 context（见 [dispatchRpc](../../infra/network/bus/bus.go)），只在 Bus 停止时取消。调用方的 deadline 不会随请求传过来，调用方超时只是不再等待。

JetStream RPC 会按调用方的截止时间建立处理期限。

业务自己注册普通 RPC 时，要给整次处理一个自己的预算。超过预算后的成功不要回复成功，让调用方用原身份重试。接法和在真实 NATS 上的核对见 [SLG 接入](../genres/slg.md)的“往生产推进的接法要点”一节（`receiverBudget`）。

### 接收端的并发与顺序

规则在 [rpc_dispatch.go](../../infra/network/bus/rpc_dispatch.go)，轻量 RPC 和 JetStream RPC 相同。

请求信封可以带顺序键 `OrderKey`，客户端用 `bus.WithOrderKey(ctx, key)` 设置。

- 带键的请求在接收实例上按键排队。同一个键的请求按到达顺序逐个进 handler，前一个答复发出后才轮到下一个。
- 不同键之间、不带键的请求之间互不等待。同一方法的请求也并行。

哪些请求带键：

| 调用 | 顺序键 |
| --- | --- |
| 路由 RPC（`CallRoutedChecked`） | 目标实体 ID，自动设置 |
| affinity 方法（`CallDiscoveredChecked`） | affinity 键，`KeyAffinityPicker` 取到键时设置 |
| 不标 route / affinity 的方法（创建类、mail 等） | 不带键，不承诺顺序 |

生成代码不用改。

容量和派发：

- 本实例在跑与排队的 RPC 请求合计不超过 `bus.Config.RPCMaxPending`，缺省是 `nats.worker_num` × 队列容量 1024。超出的轻量 RPC 答 `CodeRetryable`，确定没执行。JetStream RPC 交还 broker 重投。
- RPC 不占模块消息的派发 worker。模块消息（`Bus.Handle`）仍按目标模块派到固定 worker，同一模块的消息按到达顺序逐个处理。
- JetStream RPC 的 consumer 回调推迟结算（`DeferSettle`），交给同一套派发后立即返回。handler 返回、应答发布之后才确认。排队期间照常发 in-progress。排队时已经过了调用方期限的请求会被确认，但不执行。

顺序只在一个接收实例上成立。发往不同实例的请求、调用方并发发出的请求不在承诺之内。

**警告：** 在同一实例上，如果一个键的 handler 同步调用一个发往本实例、同一个键的 RPC，这个调用会排在自己后面，一直等到调用方超时。不要在 handler 里对同一实体发同步 RPC 回到自己。

## 2A. 路由 RPC 与改投

实体服务可能有多个实例，例如独占全部联盟的 alliance 服务。某个实体归哪个实例，只由 Remote 的持久所有权记录决定。

实体 ID 不编码实例，也没有分片配置。owner 加载实体时，在 Redis 登记一份带过期的路由提示。调用方按提示找 owner，找错了由服务端改投纠正。

这里不用 `KeyAffinityPicker`。它按当前发现到的实例取模，实例增减时映射会跟着变。

### 两类方法

**路由 RPC** 用于对已有实体的写和权威读。路由键是完整的 Entity ID，kind 包含在 ID 里。

客户端在 `*servicerpc.BusClient` 上调用：

```go
err := client.CallRoutedChecked(ctx, resolver, entityID, method, req, resp, fallback)
```

查找顺序是：本客户端的路由缓存 → 查找接口 `servicerpc.RouteResolver`（Redis 登记 → 持久所有权记录）。都找不到时答“实体不存在”（`servicerpc.EntityNotFound`，`errcode.CodeEntityNotFound`，业务拒绝），请求不会发出去。

**创建类 RPC** 用于新建实体，不标路由。它走生成客户端缺省的队列组（`Bus.Call`），NATS 只在已注册 handler 的实例里选一个。接到请求的实例新建实体、经首写认领所有权、登记路由。

创建的幂等要锚在一个按稳定 ID 路由的实体上，或者由调用方在路由之前定下新实体的 ID。

### 客户端行为

实现在 `infra/network/servicerpc` 的 `routed.go`。

- 缓存：每个 `BusClient` 一份，按实体 ID 存 owner sid。有效期 `RouteCacheTTL`（30s，与 Redis 登记的 TTL 相同），最多 `RouteCacheCapacity`（65536）条，LRU 淘汰。缓存只是提示，正确性靠改投。不缓存“实体不存在”，因为刚建好的实体可能被别的进程立刻访问。
- 改投：服务端答 `CodeRedirect`，并且响应实现了 `RedirectProvider`（`RedirectSID() int32`）给出另一个 sid 时，缓存改成新 sid，改投一次。改投后仍然不对，就答 `CodeRedirect`，归为“可重试”。
- no responders：目标 sid 上没有这个方法的订阅，可能是 owner 下线、缩容后的旧缓存或恢复中。这时 NATS 客户端已经按它的重试策略处理过。客户端删掉缓存，经查找接口重新查一次。查到不同的 sid 才再发一次，否则原样返回（可重试，未执行）。
- 全部尝试共用 `BusClient` 的一份 timeout 预算。再次发送前会把响应清零，所以 `resp` 必须是指针。
- 必须在 I/O 段调用。
- 查找接口的其他错误（Redis 和所有权记录都读不了）按 `Retryable` 返回。

指标：

| 指标 | 含义 |
| --- | --- |
| `servicerpc_route_lookup_total{service,source=cache\|resolver}` | 路由查找，按来源分 |
| `servicerpc_route_redirect_total{service}` | 改投次数 |
| `servicerpc_route_relookup_total{service}` | no responders 后重新查找的次数 |

### 取得查找接口

`wiring/remoteentity.RouteSource(registry)` 返回注册表里的 `mods.ModRemoteRoute`。

| 进程 | 提供者 | 所有权记录怎么读 |
| --- | --- | --- |
| owner 进程 | `RemoteEntityMod` | 经写 Manager 读 |
| 只读进程 | `RemoteMirrorMod` | 经只读的 Mongo 查询读，需要 mongo Mod |

只读进程用 `WithMirrorLoader` 换掉了 Mongo 又没装 mongo Mod 时，没有这个能力。

### 服务端前置检查

路由 RPC 的 handler 在进 Nest 之前调用 `wiring/remoteentity` 的：

```go
err := remoteentity.RPCRouteCheck(ctx, owners, localSID, id)
```

签名和 `RPCWriteAnswer` 同一风格，`owners` 是注册表里的 Remote Manager。

实体已在本地加载、所有权是本 sid 时返回 nil，不做 I/O。否则读持久所有权记录：

| 情况 | 返回 |
| --- | --- |
| 没有记录 | `servicerpc.EntityNotFound` |
| owner 是本 sid | 冷加载、登记路由，返回 nil |
| owner 是本 sid，但权威里没有这个实体（空认领） | nil，不登记 |
| 删过档 | `errcode.ErrEntityDeleted` |
| owner 是别的 sid | `servicerpc.Redirect(ownerSID, cause)` |
| 读不了或加载失败 | `Retryable` |

没有记录时直接答“实体不存在”，非创建类请求就不必白进一趟 Nest。写准入本身对内存和权威里都不存在的 ID 也不会认领，会答 `entity_not_found`，见 [Remote Entity](../core/remote-entity.md) 的“独占写准入”一节。

空认领是指认领它的事务被拒绝回滚，或者在提交前崩溃了，见 [Remote Entity](../core/remote-entity.md) 的“路由登记”一节。这时创建类请求照常首写，其余请求由 Nest 答 `entity_not_found`。

进 Nest 之后，写准入照常按所有权记录加 fence 裁决。前置检查只是省掉一次白进 Nest。

### 写错误转成答复

Remote 实体写的错误用 `wiring/remoteentity.RPCWriteAnswer(ctx, owners, localSID, id, err)` 转成答复：

- fence 时读一次权威所有权，owner 是别的 sid 就改投。
- 重载、转移中、写额度满、准入版本冲突，给可重试。
- 结果未知的原样返回。

它读所有权要做 I/O，只能在 RPC handler（I/O 段）里调用。

### 服务端答复函数

| 函数 | 用途 |
| --- | --- |
| `servicerpc.Redirect(ownerSID, cause)` | 改投到 owner。owner 未知时退化为 `Retryable` |
| `servicerpc.Retryable(cause)` | 确定没执行，可重试 |
| `servicerpc.EntityNotFound(id)` | 实体不存在 |
| `servicerpc.Error(answer)` | 取响应的状态码 |
| `servicerpc.RedirectSID(answer)` | 取改投目标 |

框架码：`errcode.CodeRetryable = 4`，`errcode.CodeRedirect = 5`。

### 路由登记、预加载与缩容

契约见 [Remote Entity](../core/remote-entity.md) 的“路由登记”一节。

- 登记的 kind 用 `wiring/remoteentity.WithRouteKinds(kinds...)` 交给本服务的 `RemoteEntityMod`。生成器从实体注解 `service=` 推出这些 kind，不是 YAML 键。
- 起服预加载是实体类型的显式策略：`WithPreloadKinds(kinds...)` 加 `NewRemotePreloadMod()`。路由 RPC 的 owner Mod 把 `mods.ModRemoteEntityPreload` 写进 `OptionalDependsOn`，预加载完成前不注册 handler。
- 被拒绝的创建（例如建盟被拒）留下的空认领不会自动消失。在持有它的实例上用运维命令 `remote_entity.empty_claims` 清理：不写 `delete` 时先列出候选，`delete=true` 才删。用指标 `remote_entity.empty_claim_total{event="left"}` 看是否在累积。它只删从没提交过、仍是判定时那一代的所有权记录，见 [Remote Entity](../core/remote-entity.md) 的“删除空认领”一节。

缩容一个实例的步骤：

1. 让它退出创建类方法的队列组：`(*bus.Bus).LeaveRPCQueue(method)`，经 `bus.RPCQueueLeaver` 断言取得。实例主题照常接路由 RPC。
2. 把它持有的实体用 `TransferRemoteOwnership` 转走。按 owner 枚举用 `Manager.ListOwnedRemoteEntities`，分页，代价与本实例持有数成正比。
3. 确认持有数为 0 后再停。

`LeaveRPCQueue` 只支持轻量 RPC。JetStream RPC 的服务级 consumer 是全部实例共享的 durable，会返回 `bus.ErrRPCQueueLeaveUnsupported`。退出后不能重新加入，要加入就重启实例。

### 四类答复

`servicerpc.Classify(err)` 把错误归成四类：

| 结论 | 包含 | 调用方怎么做 |
| --- | --- | --- |
| `OutcomeOK` | 成功 | 使用响应 |
| `OutcomeRejected` | 业务错误码、“实体不存在” | 不重试 |
| `OutcomeRetryable` | no responders、`CodeRetryable`、`CodeRedirect`，确定没执行 | 用原 RequestID 重试 |
| `OutcomeUnknown` | 超时、取消、`CodeInternal`、传输或解码错误等一切拿不准的 | 用原 RequestID 查结果或重发 |

### 自动重试与幂等

轻量 RPC 遇到 no responders 时，NATS 客户端（`infra/network/nats/driver` 的 `RPCClient.Call`）按重试策略 `nats.RetryPolicy` 退避重试，直到 `MaxAttempts` 或调用期限用完。目标在这期间恢复的话，请求就在这次调用里执行。

框架装配的客户端用 `DefaultRetryPolicy`，其中 `MaxAttempts` 是 1。也就是说默认不在传输层重试，no responders 直接按“可重试，未执行”返回给调用方。

BusClient 总给调用带期限，单次尝试会用满整个期限，所以超时不会在同一次调用里重发。

但调用方自己的重试、JetStream RPC 的重投，仍会让同一请求送达多次。所以写 RPC 必须按 RequestID 幂等，超时一律按结果未知处理。普通 Bus RPC 不把调用方截止时间传到接收端，见上面的“接收端期限”。

### 恢复完成前不接请求

App 按依赖顺序逐个 Start Mod，共享 Mod 先于服务专属 Mod：

- DataEngine Mod 的 Start 在返回前把 WAL 里未投影的记录排空（`Runtime.drainAtStartup`，受 `dataengine.startup_timeout` 约束）。
- Nest Mod 可选依赖 DataEngine 和 `remote_entity`。
- 预加载 Mod 依赖 `remote_entity` 和 `nest`，可选依赖 DataEngine。它的 Start 跑完预加载才返回。

所以实体服务的 RPC owner Mod 声明依赖 `nest`（可再可选依赖预加载 Mod）后，它在 Start 里注册总线 handler 时，恢复和预加载都已完成。在此之前到达的轻量 RPC 得到 no responders，即“可重试，未执行”。

JetStream RPC 下请求先进流，handler 注册后才投递，不会出现 no responders。

### 停机先撤 handler

App 停机的第一步，在 `Service.Shutdown` 和任何 Mod 停止之前，经 nats Mod 的 `CloseIngress` 调用 `(*bus.Bus).CloseIngress`。它一次撤下总线上全部已注册的 RPC 方法，并停止接收模块消息。详见 [App 与生命周期](../core/app-lifecycle.md)的“关闭外部输入”一节。

handler 不论是 owner Mod 在 Start 时注册的、生成的独立进程 `Server` 在 `Service.Init` 时注册的，还是框架内置服务注册的，都由这里统一撤下，各自不用再撤。

每个方法走 `WithdrawRpc` 的三步：

1. 关准入。之后到达本实例的请求不进 handler，答 `errcode.CodeRetryable`，确定没执行。
2. 撤订阅。轻量 RPC 排空并退掉队列组和实例主题。之后发往本 sid 的请求得到 no responders，不指定 sid 的落到别的实例。排空会把服务端处理退订之前已发出的请求照常交给第 1 步的答复，不会丢成超时。
3. 在停机预算内，等已进 handler 的请求答复完。

JetStream RPC 没有 no responders。它停掉该方法的服务级 consumer，共享的 durable 交给别的实例。本实例的 consumer 留到 Bus 停止，期间投递来的请求答 `CodeRetryable` 并确认。

撤下之后，`HandleRpc` 返回错误。出向的 `Send` / `Call` 和 JetStream RPC 的应答 consumer 照常工作，直到 nats Mod 停止。

派发拒绝的请求同样答 `CodeRetryable`，包括在跑与排队的请求到了上限、调度器没在运行两种情况。

`WithdrawRpc` 也可以单独用来撤某个方法，比如缩容时。重复撤下是空操作。

如果没有这一步，handler 会一直挂到 nats Mod 停止，中间到达的请求进入已停的 Nest。`ErrNestStopped` 经 `RPCWriteAnswer` 原样返回成 `CodeInternal`，调用方只能按结果未知处理。

### 多个实例同时建同一个 durable

effect 消费者、服务级 RPC consumer、saga 步骤消费者，都是全部实例共用的 durable。同时起服的实例会同时去建它，JetStream 集群这时可能只回答其中一个请求。

驱动的 `JetStreamClient.Subscribe` 建消费者时单次等 2s。没有回答、且调用方 ctx 还没结束时，用同一配置重发（`CreateOrUpdate` 是幂等的），最多 4 次。重发会计 `nats.jetstream.consumer_create_retry.total` 并打 WARN 日志。

### 自己跑相关测试

路由、改投、接收端顺序和停机撤 handler 的测试在这些位置：

| 包 | 测试 |
| --- | --- |
| `infra/network/servicerpc` | `routed_test.go`、`TestRoutedCallsToDifferentEntitiesRunInParallelAndOneEntityInArrivalOrder`、`TestAffinityAndRoutedCallsCarryAnOrderKey` |
| `framework/remoteentity` | `route_test.go`、`route_redis_integration_test.go` |
| `wiring/remoteentity` | `route_test.go`、`rpc_answer_test.go` |
| `infra/network/bus` | `rpc_contract_test.go`（`TestLeaveRPCQueueDropsOnlyThatMethodsQueueSubscription`、`TestWithdrawRpcStopContract`、`TestWithdrawnRPCIsAnsweredRetryableAndNeverReachesTheHandler`、`TestWithdrawnJetStreamRPCStopsTheServiceConsumerAndAnswersRetryable`）；关输入与派发拒绝 `TestCloseIngressClosesEveryInputOfTheBus`、`TestRefusedRPCIsAnsweredAtOnceWhenTheQueueIsFull`；并发与顺序 `TestRPCWithoutOrderKeyRunsConcurrentlyWithinOneMethod`、`TestJetStreamRPCDispatchesByOrderKeyAndSettlesAfterTheReply`；真实 NATS `TestRealLeaveRPCQueueStopsNewQueueRequestsReachingTheInstance`、`TestRealWithdrawRpcAnswersEveryRequestDefinitely` |
| `infra/network/nats/driver` | `TestSubscribeSendsTheConsumerCreateAgainWhenTheReplyIsLost` |
| `codegen/internal/roost` | `TestGeneratedRPCOwnerHandlersAreWithdrawnWhenTheAppStops` |
| `framework/app` | `ingress_test.go` |

## 3. 存储与幂等

这些服务多数用 Redis 或 versionstore 存自己的记录，和玩家 DAO 的 WAL 是两条独立的存储路径。

- `key_prefix` 必填，并且按环境隔离。
- rank 的 Lua、mail 的信封等有各自独立的原语。
- 写操作用请求 ID、令牌或状态条件保证业务重试安全。传输超时和业务拒绝用不同的错误表达。

versionstore 写入结果未知时，调用方仍要保留这个不确定状态。不要假设每种服务都能自动恢复所有未知结果。

重试时必须保持同一个幂等身份和输入摘要。不要用新 ID 反复发起可能已经生效的扣发。

## 4. 关键业务边界

这一节按服务列出接入时要守住的契约：account 的身份、区服、票据、合服与换服，match 的保留期与分区，以及名字唯一。

### 4.1 账号身份与建角

身份验证、玩家号分配和名字校验由接入方提供。不要用默认信任的身份或进程内计数器代替它们。

一个账号在一个区服只有一个角色，这由 slot 的 insert-only 写入和建角计划保证。每个 slot 和角色都带建角身份：slot 上是计划 ID，角色上是 `CreationID`。缺这两样的记录不会被推断补全：

| 记录 | 缺什么 | 结果 |
| --- | --- | --- |
| slot | 建角计划 | `ErrConflict`，交线下处理 |
| 角色 | `CreationID` | `ErrNotResolvable`，交线下处理 |

`SelectRole` 的 accountID 来自可信的服务边界。外部请求要先绑定已认证的身份，再调用它。

### 4.2 查一个账号在某个服上的角色

`Accounts.RoleOnServer(accountID, serverID)` 只读地返回账号在某个服上的角色。登录入口（portal 模块）用它让换了设备的客户端认回自己的角色。

它按 slot 读，结果带上承载服和在途的换服。

| 情况 | 回答 |
| --- | --- |
| 没有角色 | `ErrRoleMissing` |
| 建角计划还没发布 | `ErrRoleMissing` |
| 换服在目标服留下的占位 | `ErrRoleMissing` |
| slot 和角色对不上 | `ErrConflict` |

查询以绑定服为准。已经并入别的服的角色，要用它的原服号来问。

存储是键值的，所以没有“列出账号的全部角色”这个接口。登录入口对 `ListServers` 给出的每个服各问一次。

### 4.3 列出区服

`Accounts.ListServers()` 只读地返回登记过的全部区服，按服号升序，至多 `MaxServers` = 1024 个。

新部署的区服卡、状态、运营标签、合服别名和清单索引以 **etcd 持久键**为权威，不随 Game 租约到期。`UpsertServer` 和 `MergeServer` 保留原来的清单契约：在写服务器记录之前先把服号记进 Servers 存储的保留键 0。`ListServers` 先取这个索引，再逐条读取；不是前缀扫描，也不是跨键的一致性快照。

- 先写索引，后写记录。中途停下只会留下一个没有记录的服号，读清单时跳过它。
- 索引满了之后，登记新的服号答 `ErrRangeInvalid`。已经在索引里的服照常更新。
- etcd 查询出错返回错误，不给空清单或半份结果。标准装配不读旧 Redis 区服键、不导入旧清单。对已有环境不要直接替换写者；新部署的步骤与键名见[区服状态手册](../operations/server-state-storage.md)。

### 4.4 上报区服的连接地址和负载

客户端该连哪个地址、这个服现在有多少在线玩家，不写在区服卡里。Game 同次报告两类事实：account 先把地址/实例标签写到 **etcd 租约端点**，再把这一轮的去重人数样本写到 **Redis**。地址成功、人数失败是允许的中间结果，见[拆分存储](../../service/account/presence_split.go)。

| 接口 | 作用 |
| --- | --- |
| `Accounts.ReportServerPresence(ServerPresence{ServerID, Owner, Addr, WSAddr, Load, LoadKnown, Tags, …}, ttlSeconds)` | 登记或由同一实例续报；另一个 owner 不能覆盖活端点 |
| `WithdrawOwnedServerPresence(serverID, owner)` | 仅撤销本代端点，避免重启前的停机请求误摘新地址。单参数 `WithdrawServerPresence` 不用于新部署 |
| `ListServerPresence()` | 只读地给出没过期的条目，按服号升序 |

条目的字段规则：

| 字段 | 规则 |
| --- | --- |
| `ttlSeconds` | 1～`MaxPresenceTTLSeconds` = 600 秒 |
| `ServerID` | 正数 |
| `Owner` | 实例启动时新生成的 32 个小写十六进制字符，不是 sid 或访问凭证。租约到期/正常撤销后新实例才能接管 |
| `Addr` | 带主机的 `host:port`，客户端经 TCP 连它 |
| `WSAddr` | 可选。客户端经 WebSocket 连的完整 URL，规则见下 |
| `LoadKnown`、`Load` | `LoadKnown=true` 时，`Load` 是本承载服已激活的去重在线 PlayerID 数，不小于 0。无样本时 `LoadKnown=false`，`Load=0` 只作占位，不能当作实测无人；地址、标签仍然有效。 |
| `Tags` | 至多 8 个，每个 1～32 字节 |

`WSAddr` 的规则写在 `CheckWebSocketAddr` 一处：

- scheme 是小写的 ws 或 wss。
- 有主机，并且浏览器能解析，规则在 `httpserver.BrowserHost`。末段是数字的主机必须是点分十进制 IPv4。IPv6 写在方括号里，不带区域号。
- 写了端口时，端口在 1～65535。
- 不带用户名密码，不带片段，不含空白。
- 至多 255 字节。

`WSAddr` 是 URL 而不是 `host:port`，因为前面常有终结 TLS 的负载均衡，这时它是负载均衡的 wss 地址。不带 `WSAddr` 的条目等同只有 TCP。存储和总线上，它是 JSON 里一个可省略的 `ws_addr` 字段。

登记表至多容纳 `MaxServers` 个没过期的服。满了之后，新的服号答 `ErrRangeInvalid`，已登记的照常续期。

存储和读写方：

- [标准接线](../../wiring/account/storage.go)使用部署 `account.key_prefix` 派生的独立 etcd 目录。每个 sid 只有一个当前租约端点；撤销比对 owner 和修改版本。Redis 只有带 TTL 的在线样本，不是端点后备库。
- 读取周期样本须匹配端点的 sid、owner 和 etcd 修改版本。样本缺失、过期或 Redis 样本读取失败，保留已查到的地址，人数未知。内存实现供测试/手动接线，不能据此推断生产布局。
- 上报方是 login 模块的 manager，配置键是 `login.presence.addr` 和 `login.presence.ws_addr`。读方是 Portal 缺省目录：按需用上报 TCP、WS 分别覆盖 `portal.servers`、`portal.websocket_servers` 的非空地址；动态目录查询失败则返回故障，不能当作没有端点。客户端在请求里写 `transport` 选要哪种地址。

登记表里有、`ListServers` 里没有的服，不会出现在区服清单里。owner 隔离迟到写入而非验证调用者，部署应限制内部总线与目录的读写权限。

`Accounts.QueryPopulation(game, boundSIDs, servingSIDs, mode)` 给可信选服入口三份数据：票据所属游戏的注册数、每个**绑定服**当前已发布角色数、每个**承载服**在线 PlayerID 去重数。`live` 当次读 Redis 有效关系计数，在线用 NATS 请求租约登记的当前 Game；`periodic` 读 account 周期刷新的注册/角色快照、Game 心跳产生的在线样本。每项独立区分已知/未知。服务端 `portal.population_mode` 选来源，`portal.recommendation` 可设 `newest`、`least_online` 或 `fewest_registered_roles`；不能把未知当 0，不能把多个别名行的在线相加。详见[两种模式、命令与逐项验收](../operations/server-state-storage.md)。

### 4.5 一套 account 服务多个游戏

账号号属于一个游戏。映射键是（游戏, 渠道, open id）→ 账号号，所以同一个人在两个游戏里有两个账号号。`Account{ID, Game, …}` 是一个游戏里的账号，lobby、relay、game 和客户端看到的都是它。

账号号由 account 自己的全局计数器发：`Config.AccountIDs`，生产是 Redis 的 `<prefix>:account_id`（`RedisStores.AccountIDs`）。号在各游戏间不重复，递增，十进制，不随机化。

身份记录只在 account 内部。`IdentityRecord` 以渠道和 open id 为键（`Config.Identities`，Redis `<prefix>:ident:`），记着 {游戏: 账号号}、封号、凭证版本和 gt2 代数。

- 账号记录上的身份键 `Account.Identity` 只存在存储里。`Login` 和 `ValidateAccountTicket` 交出去的记录上它是空的。
- 没有任何总线接口返回身份记录或别的游戏的账号号。只有运维面的 `Admin.SetIdentityBanned` 返回它。

登录必须落到一个游戏。`Identity.Game` 必须在 `account.games` 里。为空时取 `account.default_game`；没写这个键而 `account.games` 只有一个游戏时取那一个；否则答 `ErrGameInvalid`（560120）。渠道验证器看得到 `Identity.Game`，所以同一个渠道在不同游戏里可以对应不同的应用。

新身份或新游戏第一次登录时的顺序：

1. 发号。
2. insert-only 建账号记录。号被占用答 `ErrConflict`，说明计数器被重置过。
3. 把号写进身份记录。

同一身份、同一游戏的并发登录，以先写进身份记录的为准。输的那一方建的账号记录没人引用，留着不删。

`wiring/account` 的 Mod 要求 `account.games` 至少有一个游戏。生成器给新工程写一个以工程名命名的游戏。

封号、凭证版本和 gt2 代数在身份级，各游戏共用。封一个人就是封他在所有游戏的账号：校验票据、换 token、建角、进服都会读身份记录。凭证版本在任何一个游戏登录时比较，变了就让所有游戏的 gt2 失效。`RevokeGameTokens(accountID)` 由账号号找到身份，吊销所有游戏的 gt2。

角色、slot、进服票据、换服、合服、lobby 房间和被踢名单都按账号号工作。账号号本来就属于一个游戏，所以这些代码不用区分游戏。

源码在 [identity_accounts.go](../../service/account/identity_accounts.go)。

### 4.6 票据的签发和校验

票据统一由 account 签发和校验。三种票据用同一把 `account.session_secret`，各在自己的域里，互不相通。它们都是无状态的 HMAC-SHA256，至多 `MaxTicketBytes` = 1024 字节。任何一种无效，包括格式错、签名错、过期、拿别的域的票据冒充，都答同一个 `ErrSessionInvalid`。

| 票据 | 签发 | 校验 | 有效期 |
| --- | --- | --- | --- |
| 账号票据 `at2.<过期秒>.<游戏>.<账号>.…`（绑定账号与游戏） | `IssueAccountTicket(accountID)`（`Login` 之后） | `ValidateAccountTicket(ticket)` → 账号（票据的游戏必须是账号的游戏） | `account.ticket_ttl`，缺省 10 分钟 |
| 进服票据 `et1.…`（绑定账号与服） | `IssueEnterTicket(accountID, serverID)` | `EnterServer(ticket)` → `ServerEntry{Role, Created}` | `account.session_ttl` |
| 角色会话令牌 | `SelectRole` | `ValidateSession` | `account.session_ttl` |

校验账号票据和凭票进服时，account 会再读一次账号和它的身份记录。所以封号对已经发出去的这两种票据立即生效。

`PeekEnterTicket` 只读出进服票据上写的服号，不做验证。认证器用它核对 account 的回答。

### 4.7 进服时建立账号与角色的映射

account 映射的是账号 id ↔ 角色 id，不带名字。

`EnterServer(ticket)` 验进服票据，返回账号在那个服上的角色。没有映射就新建：分配玩家号，占住这个账号在这个服的名额，`Created` 为 true。

它不接触角色名。建角判定表因此多了一种“无名计划”：slot 的建角计划里名字为空，不走名字目录的两阶段占用。

- 应答丢失后重试，凭 slot 里的计划续完。
- 带名字的 `CreateRole` 遇到无名计划，答 `ErrRoleLimit`。
- 运维的 `ResolvePendingCreation` 不释放无名计划。它没有能被别人占走的东西，总能做完。

新映射只在状态是 open、并且没有并入别的服的服上建。已有映射的账号在任何状态下都能进。

角色名和玩家数据由游戏服建，见 enter 模块的 `EnterCreate`。带名字的老路 `CreateRole(accountID, serverID, name)` 和 `SelectRole` 仍然保留，game-demo 和配方在用。

### 4.8 合服

`GameServer.MergedInto` 非 0 表示这个服已经并入另一个服。实现在 [service/account/merge.go](../../service/account/merge.go)。

角色的 `ServerID` 是原服，建角时写定，slot 也按它。合服不改写它，只有下一小节的单个角色换服会改。返回给调用方的 `Role` 和 `Session` 另带一个只读的 `ServingServerID`，也就是承载服。存储里的角色记录不带这个字段。

承载服只由 account 内部的 `servingServer` 一处解析：

- 没有合服时，承载服等于原服。
- 已经并入时，承载服是 `MergedInto`。
- 承载服的记录缺失，报 `ErrServerInvalid`。
- 遇到第二跳，报 `ErrServerMergeCycle`。

后两种情况下角色登录失败，account 不去猜一个服。

合服记录永远只有一跳。`MergeServer` 会拍平：并入时，把原来并入来源服的那些服一并改指新的承载服。目标服自己不能已经并入别处。

消费者按承载服路由和驻留。Gate 的 `AccountAuthenticator` 用承载服填 `Principal.ServerID`。嵌入 TCP 的认证器把承载服写进 `ServerIDClaim`，原服写进 `OriginServerIDClaim`。原服怎么显示由业务决定。

合服对其他接口的影响：

- 已经并入的服，`CreateRole` 一律答 `ErrServerClosed`，与服的状态无关。
- `UpsertServer` 不碰合服字段。
- `Accounts.GetServer` 是只读的总线方法。装配了 account、承载玩家的 game 进程启动时，经 `wiring/account.ServingGuardMod` 用它确认本服没有被并入；已经并入就拒绝启动。DataEngine Mod 排在它之后。

#### 执行合服

`MergeServer` 和 `UnmergeServer` 是 `Admin` 上的本地方法，不上总线。game-demo 经 `cmd/accountctl merge-server`、`unmerge-server`、`show-server` 调用。备注必填，写进服务器记录。

每条记录按版本条件写，跨记录的写不是原子的。写入顺序保证中途停下不会出现两跳，结束时还会复核一次。并发合服造成的两跳报 `ErrServerMergeCycle`，并给出修复命令。被并走的服如果是在途换服的来源或目标，`MergeServer` 答 `ErrTransferInProgress`，先了结那些换服再合。

跟着 sid 走的数据和运维步骤，见[玩家迁移](../operations/player-migration.md)的“合服：把服 A 并入服 B”一节。

### 4.9 单个角色换服

游戏侧的 rehome 已经接上 account 的换服接口。实现在 [service/account/transfer.go](../../service/account/transfer.go)。

角色记录上和换服有关的字段：

| 字段 | 含义 |
| --- | --- |
| `Role.ServerID` | 当前绑定服 |
| `Role.BindEpoch` | 绑定的代数，每次换服提交加 1 |
| `Role.TransferSeq` | 换服尝试的序号，每受理一次发起、每记下一次中止加 1 |
| `Role.Transfer` | 非空表示换服在途 |

发起换服必须带上读到的 `TransferSeq`（`ExpectSeq`）。所以中止之前发出的 Begin 不能被重放复活。

四个接口在 `Accounts` 上，经总线调用：

| 接口 | 作用 |
| --- | --- |
| `RoleBinding` | 只读 |
| `BeginRoleTransfer` | 登记换服，在目标服占位。角色仍绑定源服，照常可以登录 |
| `CommitRoleTransfer` | 改绑 |
| `AbortRoleTransfer` | 撤销，并把这个 ID 记为已中止 |

一致性规则：

- 角色记录是唯一的权威。提交还是中止，由它的一次版本比较决定。已提交的不能被中止，已中止的不能被提交。
- slot 先加后删，角色任何时刻都有一个可用的 slot。
- 任何一步之后停下，重发同一个请求就能补完。同一个 ID 幂等。
- 目标服的占位以角色记录为准。Begin 占完位会再读一次角色，换服已经了结就撤掉占位，并带回当前绑定。没有角色记录认的占位，由之后经过它的入口撤掉。
- 换服有期限，由 account 执行。过了期限的提交被拒绝，并当场记为已中止；没有人提交的，由清扫中止。

**警告：** account 不检查源服是否已经停写。保证这一点是 `CommitRoleTransfer` 调用方的责任。

换服在途时：

- `ValidateSession` 和 `SelectRole` 照常返回源服，并带上 `Transfer`。
- 认证器另写 `BindEpochClaim`，在途时还写 `TransferClaim`。
- 目标服的占位对 `CreateRole` 一律答 `ErrRoleLimit`。

换服专用的错误码：

| 错误 | 码 | 含义 |
| --- | --- | --- |
| `ErrTransferStale` | 560118 | 调用方手里的绑定或换服 ID 已过期，同时带回当前绑定 |
| `ErrTransferInProgress` | 560119 | 另一次换服在途；`MergeServer` 答它表示被并走的服还有在途换服 |

运维的人工兜底是 `cmd/accountctl show-role` 和 `transfer-role begin|commit|abort`，`-note` 必填。人工提交走不上总线的 `Admin.CommitRoleTransferWithNote`。

换服不涉及已经并入另一服的服。接口表、每一步中途停下后怎么重跑、runbook 和边界，见[玩家迁移](../operations/player-migration.md)的“单个玩家换服（account 一侧）”一节。

### 4.10 游戏账号 token

开房间类游戏的大厅（lobby）用游戏账号 token 认人。token 回答“哪个账号、玩哪个游戏”，不带区服和角色。源码在 [game_token.go](../../service/account/game_token.go)。

格式是 `gt2.<过期秒>.<游戏>.<账号 base64url>.<代数>.<签名>`。它和账号票据 at2、进服票据 et1 用同一把 `account.session_secret`，但有独立的域前缀 `roost.account.game-token\n` 和不同的段数，互相不能冒充。游戏名写在签名里，改了游戏段签名就对不上。

#### 配置游戏

`account.games.<游戏>.token_ttl` 列出服务的游戏和各自的 token 寿命。寿命必填，至多 24h。配置加载器看不见没有键的空条目，所以寿命必须写。游戏名以小写字母开头，只含小写字母、数字、`_` 和 `-`，至多 32 字节。

#### 签发

`IssueGameToken(ctx, accountTicket, game) (GameToken, error)` 先校验 at2，账号只从票据里取，被封的当场拒绝。然后检查游戏：不在 `account.games` 里，或者不是票据自己的游戏，答 `ErrGameInvalid`（560120）。它只给票据的游戏重签，也就是刷新。拿 A 游戏的票据换不到 B 游戏的 token。

#### 校验

`ValidateGameToken(ctx, token) (GameAccount{AccountID, Game, ExpiresAtUnix}, error)` 是只读、无状态的。

| 情况 | 回答 |
| --- | --- |
| token 无效：过期、被改、拿 at2 / et1 / 角色会话令牌冒充 | `ErrSessionInvalid`（560111） |
| token 的游戏已经从配置里去掉 | `ErrGameInvalid` |
| 重读账号，账号不在 | `ErrAccountMissing`（560103） |
| 重读身份，已被封 | `ErrIdentityDenied`（560102） |
| token 的游戏不是账号的游戏 | `ErrSessionInvalid` |
| token 的代数不等于身份上的当前代数 | `ErrSessionInvalid` |

它不核对调用方是哪个游戏。大厅要调 `GameAccount.RequireGame(自己的游戏)` 比较，不一致答 `ErrSessionInvalid`。这样 A 游戏的 token 进不了 B 游戏的大厅。

#### 按身份整代吊销

token 不能单张吊销。`IdentityRecord.GameTokenGeneration` 是这个人的 token 代数，各游戏共用。签发时代数写进 token，签名覆盖它；校验时和重读到的身份记录比较，不多一次读。

- 总线接口 `RevokeGameTokens(ctx, accountID) (generation, error)` 由账号号找到身份，把代数加一并落库。这个人所有游戏在此之前签发的 gt2 全部失效，之后签发的照常可用。
- 账号不在，答 `ErrAccountMissing`。被封的账号也可以吊销。
- 运维入口是 login 模块的 `accountctl revoke-game-tokens -account <账号号>`。
- 吊销不断开已经连上 relay 的房间，不影响 at2 和 et1。

#### 改密码后自动吊销

account 自己没有改密码的路径，身份由渠道确认。渠道验证器在 `Verified.CredentialVersion` 里返回凭证版本：一个不透明字符串，至多 128 字节，只比较是否相等。身份记录存着上一次的值 `IdentityRecord.CredentialVersion`。

`Login`（任何一个游戏）在同一次 `Identities.Update` 里比较：

| 情况 | 处理 |
| --- | --- |
| 存过，并且和这次不同 | 代数加一，换成新值 |
| 第一次见到 | 只记录 |
| 相同，或者渠道没给（空） | 不动 |

被封的账号登录照样被拒，但版本变化照样落库。并发登录各自基于最新提交的记录判断：同一个新版本只加一次；两个不同的新版本加两次，存下后提交的那个。和手动吊销并发时，两者都不会丢。

这条路径在改密之后的下一次登录才生效。要当场吊销，由渠道或工程自己的账号中心经总线调 `RevokeGameTokens`。

客户端拿 token 的方法见 portal 模块的 `/portal/game-token`，以及登录时可选的 `game` 字段。游客也走 account 的渠道拿账号，没有匿名登录。

### 4.11 多个服务

一套 account 可以同时服务一个工程里的多个服务。用 `account.services.<服务>.kind` 声明，取值是 `game`、`lobby` 或 `relay`。源码在 [services.go](../../service/account/services.go)。

`ListServices` 是只读的总线接口，按名字升序给出这些服务。没有配置时它返回空，工程按单一 game 服务处理：区服记录不带服务名，也写不进服务名。

配置了之后，区服记录多一个 `GameServer.Service` 字段：

- `UpsertServer` 没写服务名时，沿用记录里已有的；再没有，就归到唯一的 game 服务。
- game 服务不止一个时必须写明。写的必须是 kind=game 的服务，否则答 `ErrServerInvalid`，索引里也不留这个服号。
- `ListServers` 和 `GetServer` 交出去的记录已经填好服务名。
- 所有 game 服务的区服共用一个全局号段和一条区服索引，上限是 `MaxServers` = 1024。区服入口登记表用同一个上限。
- 合服只能在同一个 game 服务里进行，跨服务答 `ErrServerInvalid`。

login 模块的 `cmd/accountctl upsert-server` 用 `-service` 指定区服归属的 game 服务，只有一个 game 服务时不用写。`account.services` 有没有列全工程里的服务，由生成器的 doctor 检查。

### 4.12 match 的已结束记录保留多久

一个队列的全部状态是一个版本化值：等待票、已结束的票、比赛和排队请求记录。Redis 存储在每次 Enqueue、Commit、Sweep 时整体读写它。

已成局、取消、过期的票，已提交的比赛和排队请求记录，从结束起至少保留 `match.retention`。缺省 10 分钟，是票期限缺省值（`match.ticket_ttl` = 5 分钟）的两倍，覆盖匹配器和客户端的重试，以及玩家轮询结果。之后在下一次写入或 Sweep 时移除。比赛和它的票同时移除。等待中的票不论等了多久都不动。

| 操作 | 保留期内 | 超期后 |
| --- | --- | --- |
| 读票、读比赛 | 返回原结果 | 读到不存在 |
| 同一 requestID 的 Enqueue | 重放，返回原结果 | 一次新的排队 |
| 同一票集合的 Commit | 重放，返回原结果 | `ErrTicketMissing` |

被移除的票 ID 不会回到等待状态，所以超期的 Commit 重放不会成第二局。

状态的上限因此是“等待票（≤ `MaxQueueLength`）+ 保留期内的成局量”，见 [store.go](../../service/match/store.go) 和 [queue_store.go](../../service/match/queue_store.go) 的 `pruneResolvedLocked`。

匹配记录不是对局档案。开局后的长期身份（Match ID → 房间宿主 → 结算实体）由业务保存。

### 4.13 把大队列拆成分区

上一小节说的“一个队列”其实是一个分区。`Queue{Mode, GroupSize, Partition}` 的 Redis 键是 `<key_prefix>:queue:{<Mode>:<GroupSize>}:<Partition>`（`match.RedisKey`）。弹性人数队列的人数段写法见 4.15。

整体读写和单键争用只发生在一个分区内。Enqueue、Cancel、Ticket、Candidates、Commit、Sweep 都只碰自己的分区，调用按 `Queue.Key()` 路由。不同分区的票不会被单分区 Commit 放进同一局。

大队列建议按业务维度拆分区：

- 段位档（MMR 区间）
- 地区（延迟域）
- sid 组。game-demo 只为本进程服务的玩家组局，按 sid 分区正好对应。

本机 loopback Redis 上测过：每张等待票约 400 字节；分区里有 100 / 1000 / 3000 张等待票时，单次 Enqueue 约 0.9 / 6.8 / 18.8 ms。耗时随分区状态线性增长，同一分区的写是串行的。所以常态等待票宜保持在几百张，最多一千张左右。`MaxQueueLength`（10000）是拒绝上限，不是工作点。

分区的代价：

- 分区越细，单个分区凑齐一局越慢。
- 每个分区要各自写进 `match.sweep_queues`（`mode:size:partition`），才有后台过期扫描。
- hash tag 是逻辑队列。Redis Cluster 下，一个逻辑队列的全部分区在同一个 slot、同一个节点上。分区降低的是单次读写量和键争用，不会把一个逻辑队列摊到多个节点。不同的逻辑队列仍然分散。

`key_prefix` 自带 hash tag 也可以，这样整个匹配服务在一个 slot。但第一对花括号不能为空，否则 `NewRedisStore` 会拒绝。

### 4.14 跨分区成局

需要放宽匹配、一局的票来自同一逻辑队列的几个分区时，调用 `CommitAcross(ctx, TicketRefs)`，每张票带上自己分区的 Queue。同一逻辑队列指 Mode、GroupSize 和弹性规则都相同，只差 Partition。

它在一次多键比较并设置里读全部涉及的分区。Redis 上是一个多键 Lua 脚本（`fredis.CompareAndSetAll` / `versionstore.MultiUpdater`）。

1. 校验每张票仍在自己的分区等待，主体不重复。
2. 在每个涉及的分区写入同一场比赛，标记票已匹配。

要么所有分区同时生效，要么一个分区也不改。Mode、GroupSize 或弹性规则不同的分区以 `ErrQueueInvalid` 拒绝。全部票在一个分区时，等同于 Commit。

语义和 Commit 一致：保留期内同一票集合（顺序可以不同）的重放返回原 Match，超期报 `ErrTicketMissing`。

比赛在每个涉及的分区各存一份完整副本，`Match.TicketPartitions` 记着每张票的分区。所以用任一涉及分区的 Queue 调 `Match`，或者用票自己的分区调 `Ticket` 再按 MatchID 读，都能找到它。

保留期清理按分区各自进行。每个分区里，比赛和本分区的票同进同出，截止点相同：成局时刻 + `match.retention`。保留期内所有分区都还在，超期后各分区在各自下一次写入或 Sweep 时移除。

只在主分区凑不齐、需要放宽的少数局用它，常规成局仍走单分区 Commit。一次 CommitAcross 要读写几个分区的完整状态，并和这些分区上的单分区操作竞争。它按逻辑队列路由（`TicketRefs.LogicalKey()`）。

### 4.15 弹性人数成局

`Queue.GroupSize` 是一局人数的上限。`MinSize` 非 0 时，队列是弹性人数队列，要求 `2 ≤ MinSize < GroupSize`。

- 凑满 `GroupSize` 立即成局。
- 凑不满时，组里最早的一张票等满 `FillAfterSeconds` 后，`MinSize..GroupSize-1` 人也可以成局。`FillAfterSeconds` 是整秒，按业务时钟计；0 表示够 `MinSize` 就开。

规则只在 `Queue.FormableSize(可用张数, 最早一张的等待)` 一处实现：

- `FirstComeGrouping` 和 `ScoreWindowGrouping` 用它决定取几张。弹性队列要给 `FirstComeGrouping` 传 `NowUnix`。
- `Commit` 和 `CommitAcross` 在同一次比较并设置里，按存储时钟用它校验。存储时钟是 `Config.Now`，Mod 注入业务时钟。过早的不满员局报 `ErrGroupNotReady`（550110），状态不变。
- 重放判定在校验之前。已经成的局在时钟回拨后重放，仍返回原局。
- 时钟回拨时，等待按 0 计，不会因此提前开局。
- 等待按 Unix 秒取整，和票期限同一精度，最多提前不到 1 秒。

“同一票集合并发只成一局”“同 requestID 幂等”和分区容量建议都不变。大小不同、互相重叠的票集合争同一批票时，只有一个提交成功，其余答 `ErrConflict`。

`MinSize` 和 `FillAfterSeconds` 是队列身份的一部分，和 `GroupSize` 一样在代码里声明，Mod 没有对应的配置键。不同规则的队列是不同的池：

| 队列 | 人数段写法 | 例子 |
| --- | --- | --- |
| 固定人数 | `8` | |
| 弹性人数 | `2-8@20s` | 键 `<key_prefix>:queue:{party:2-8@20s}:eu`（`Queue.LogicalKey()`） |
| `match.sweep_queues` 条目 | 同上 | `party:2-8@20s:eu` |

`FillAfterSeconds` 不短于 `match.ticket_ttl` 的队列，在 Enqueue 和启动（sweep 队列）时以 `ErrQueueInvalid` 拒绝。

匹配器预判“候选够不够一局”时用 `queue.MinGroupSize()`，不要写死 `GroupSize`。

内存和 Redis 两种存储跑同一段规则代码，Redis 存储用的是 versionstore 的通用比较并设置脚本。

已开局房间的中途补位，按业务层写法做：房间票和玩家票在单独的补位队列里弹性成局，进房 handler 按座位拒绝超员。写法见[派对房间手册](../genres/party-room.md)里讲补位业务层写法的一节。

### 4.16 保留期也占分区容量

4.13 的等待票建议只算等待票。保留期内的已结束记录同样在每次整体读写里，每名已成局玩家约 510 B。所以分区状态按“每秒成局人数 × 已过时间”增长，单次操作耗时也随之线性上升。

本机 loopback 上的测量（压测端同机，单样本，不是目标负载）：

- 单分区“每秒成局人数 × `match.retention`”的持续上限约 4500 人，状态约 2.3 MB。
- 4 个分区各每秒成局 10 人、保留期 10 分钟（每个分区约 6000 人）时，第 8 分钟崩溃。CAS 冲突比例升到 0.94，请求超时，同一 Redis 上无关命令的 PING P99 升到 0.6 s。Redis 单线程执行几 MB 值的比较并设置，会拖慢同实例上的其他服务。
- `CommitAcross` 和相邻分区的匹配器抢同一批票时，冲突约 49%。这是有意的高竞争形态：10% 的局跨分区，只取相邻分区最早的票。跨分区成局要按冲突重试。
- Redis Cluster 主节点切换时，约 1～2 秒连接错误，多键脚本没有部分生效。

超过这个量时，按分区拆分，把成局量摊到更多分区；或者缩短 `match.retention`。缩短的代价是重放和读结果的窗口变短，至少要覆盖匹配器和客户端的重试。

### 4.17 玩家绑定、名字域与活动

Player 静态绑定 sid，框架不自动做动态的玩家租约迁移。

directory 的名字域是全局域。

activity 的 `groups_file` 写明组和 game 列表。每个开窗条目都带持久计划。没有计划的条目，和超过 `MaxPendingActivities` 的窗口，按畸形数据拒绝：报告并保留名额，sweep 返回 `ErrConflict`。由运维调 `RemoveMalformedWindowEntry` 或线下修复，不自动回收，不轮转扫描。

activity 的观察重试不会自动耗尽失联的投递。无法恢复的目标，按 `ExhaustDispatch` 这类人工管理流程收口。

### 4.18 名字唯一

角色名、公会名等的长度上限、敏感词、全服唯一，都是业务规则，框架层不处理。联盟模块的 `alliancerule.ValidateName` 只做字节层面的检查：拒绝空、全空白、超过 48 字节、含控制字符和非法 UTF-8 的名字。敏感词和全服唯一要业务自己加。

需要全服唯一时，用 `service/directory` 的两阶段占名。不要先查有没有、再写：并发下两个请求都会看到“没有”。

#### 装配

`wiring/directory.NewMod(normalize, reporter)` 依赖 redis Mod。`directory.key_prefix` 和 `directory.reservation_ttl` 必填，没有缺省值。

`normalize` 决定哪些写法算同一个名字。它是产品决定，不是配置项。`directory.NormalizeLower` 去掉首尾空白并折叠大小写。

业务从 registry 取能力：`app.Lookup[directory.Directory](r, mods.ModDirectory)`。

#### 占名的顺序

1. `Reserve(ctx, name, owner, ttl)` 占名。别人持有时答 `ErrKeyTaken`，可以回给客户端“名字已被占用”。
2. 做创建：保留 ID、建实体、走事务。
3. 成功后 `Commit(claim)`，预约转为永久。创建失败就 `Cancel(claim)` 释放。重复 Cancel 也成功，所以回滚可以重试。

改名、解散走 `Release(name, owner)`，只有持有者能释放。

#### 预约过期

`ttl` 缺省取 `reservation_ttl`。在 `ttl` 内没有 Commit 的预约自动失效。调用方在 Reserve 和 Commit 之间崩溃时，名字到期就会释放，不会被永久占死。`ttl` 要长于从 Reserve 到 Commit 的最长路径。

同一 owner 重复 Reserve 拿到同一个 claim，重试不会多占。

## 5. 接入检查

接入一个服务时，分别验证这几种情况：

- owner
- 本地调用
- 跨进程调用
- 重复请求
- 回复丢失
- 恢复与停止

时钟的分工：业务期限用业务时钟；系统令牌、裁剪和网络超时用系统时钟。亚秒期限不能因为截断成整数秒而改变行为。

默认的服务指标可以统一关闭。关闭指标不会关闭周期清扫，不要把两者混为一谈。

## 限制

### Session 与全服邮件

- 全服邮件按最近一次 `PullBroadcasts` 的画像合并：入会或退会后不重拉，`List` / `Summary` 会按旧范围推进水位，越过新公会已发邮件且无法补领；需要“入会后才收”时，把入会时间写入 `Attributes` 由 `Eligible` 判断。
- 被内置条件或 `Eligible` 判为不满足的邮件只判一次；内置条件按秒严格早于，与邮件同一秒注册的角色不会收到。
- 邮箱满（全未读）时合并暂停，期间过期的全局邮件不再补发；`Summary` 成功不代表已追平，调用方须检查 `Summary.BroadcastsBehind`。

### RPC 与路由

- 普通 Bus RPC 不透传调用方 deadline，自注册 handler 须自行控制处理预算；handler 内严禁对同一实体发同步 RPC 回到本实例（会自排在自己后面直到超时）。
- 集群中退订后，其他节点撤掉转发兴趣存在短暂窗口，期间转来的请求会超时；调用方应按 `servicerpc.Classify` 归为结果未知，用同一 RequestID 查结果或幂等重试。
- `LeaveRPCQueue` 仅支持轻量 RPC，退出后无法重新加入；被拒创建留下的空认领需在持有实例上运行 `remote_entity.empty_claims` 清理。

### account 与 match

- `account` 的区服清单与区服入口登记表上限均为 `MaxServers` = 1024；没有“列出账号全部角色”接口，需遍历 `ListServers` 逐服调用 `RoleOnServer`。
- 账号号为递增十进制，外部可推算注册先后；封号与 `RevokeGameTokens` 均作用于同一身份下的所有游戏，改密触发的自动吊销在下一次登录生效，且不会断开已连上的 relay 房间。
- `account` 不检查换服源服是否已停写，调用 `CommitRoleTransfer` 前须由调用方保证；已并入其他服的区服不支持单角色换服。
- 单个 `match` 分区的持续量级建议控制在“每秒成局人数 × `match.retention` ≤ 4500”，超出时拆分区或缩短保留期；Redis Cluster 下同一逻辑队列的全部分区落在同一个 slot，分区不能把单个逻辑队列摊到多个节点。
- 上述 match 容量数据基于本机 loopback 单样本，跨机 Redis 与 Redis Cluster 需按实际部署复测；中途补位由业务层另建补位队列并在进房 handler 校验座位。

### 名字、玩家绑定与活动

- `service/directory` 不是互斥锁（同一 owner 重复 `Reserve` 返回同一 claim）；需要“仅允许一次尝试”时应使用 insert-only 版本化状态（见 [directory 包注释](../../service/directory/directory.go)）。创建成功但 `Commit` 失败时，预约过期后名字可能被他人占用，需由业务对账。
- Player 静态绑定 sid，框架不自动迁移玩家租约；`activity` 的畸形窗口条目与失联投递不自动清理，需经 `RemoveMalformedWindowEntry` / `ExhaustDispatch` 等运维入口处理。
