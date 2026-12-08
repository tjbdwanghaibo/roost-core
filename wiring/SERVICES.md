# 领域服务接入

账号、邮件、聊天、排行榜、匹配这些与玩法无关的公共服务，以库的形式提供给业务工程装配。领域实现放在 `service/<领域>`：请求和响应类型、RPC 接口和生成的传输层、服务端实现、存储、运维操作面。Wiring 在 `wiring/<领域>` 提供本地 Mod、远端 ClientMod 和进程接线。

同一份业务代码在合并部署和拆分部署下都不用改。哪些服务放在同一个进程里，由业务工程的 `app.Service` 进程壳决定。

## 最短用法

持有 mail 的进程装 `mail.NewMod`，别的进程装 `mail.NewClientMod`。下面的代码取自 [examples/split](examples/split)：

```go
// 持有 mail 的进程
app.New("roost-example", "0.0.1").
	RegisterServer(
		app.ServiceName(maildomain.ServiceType),
		mail.NewServer(),
		kitredis.NewRedisMod(),
		mail.NewMod(nil, nil), // 不接广播投递，不上报指标
	)

// 只调用 mail 的进程（实际部署还要装总线的 Mod）
app.New("roost-example", "0.0.1").
	RegisterServer("game", &GameService{}, mail.NewClientMod())
```

持有进程的配置：

```yaml
mail:
  key_prefix: roost:mail   # 必填，没有缺省
  send_ttl: 24h            # 必填，要长于客户端最长的重试时间
  claim_lease: 30s         # 可选，缺省 30s
```

两边的业务代码一样，都在 `Init` 里按接口取能力：

```go
svc, ok := app.Lookup[maildomain.Mail](registry, maildomain.CapabilityName)
```

持有进程里这个能力是本地的 `*Service`，其他进程里是 `BusClient`。能力在注册时包装过，只满足接口，所以按 `*maildomain.Service` 或 `*maildomain.BusClient` 去取，两种部署下都取不到。同一个进程同时注册 Mod 和 ClientMod 会在启动时失败，因为两者发布同一个能力名。

使用说明和业务边界见 [Service 使用说明](../docs/services/domain-services.md)。

## 服务一览

| 服务 | 职责 |
| --- | --- |
| `directory` | 唯一键预留的两阶段提交原语。被 `account` 嵌入，没有 RPC 面 |
| `rank` | 榜单提交与查询。排名需要的信息都编进 sorted set 的 member，读一页只要一次往返，排名和分数不会不一致 |
| `match` | 匹配：队列状态机、原子成组提交（分区内 `Commit`，同一逻辑队列跨分区 `CommitAcross`）、Redis 存储（每个分区一个键，hash tag 是逻辑队列）、`Matchmaker` RPC。大队列按 `Partition` 拆键 |
| `account` | 账号与角色目录、角色会话令牌、换服与合服承载服映射，以及基于独立 Redis 哈希表的区服在线状态登记（`RedisPresenceStore`） |
| `global` | 跨服路由绑定，迁移用 epoch 做 CAS。进程存活由 App 单实例锁提供（`app.SingletonLiveness.Live`），这里没有游戏服租约 |
| `activity` | 跨服活动协调：从首个 notify 起算的宽限窗、先预留后应用的进度账本、拒绝即审计、带 ACK 令牌的结果投递 |
| `chat` | 频道消息的发布、历史和保留。`PublishRequest` 里没有发送者或可信字段，系统消息只能走 `PublishSystem` 加服务端签发的 `SystemToken` |
| `mail` | 邮件：信封、邮箱状态机、三段式领取、Redis 存储、错误码段和 `Mail` RPC。领取令牌由服务端生成，同一封邮件始终是同一个 |
| `platform` | 渠道边缘：凭证换会话，支付回调换恰好一次发货。订单是仅插入的持久记录。验签通过只是发货的前提之一 |
| `session` | 有界 run 原语：幂等的 `Enter`、每个 owner 一个活 run、资源恰好释放一次、运维操作面、Redis 存储和 `Session` RPC |
| `lobby` | 开房间大厅服：提供 HTTP 建房/列房/加入/离开/改状态接口，依赖 `account` 校验游戏账号令牌，通过 etcd 租约发现可用的 `relay`，在符合传输与能力要求的实例中按 Redis 房间数样本选址，再签发 relay 令牌，通过 Redis（CAS + ZSET 索引）维护房间目录，并与 `relay` 经 NATS 交换房间事件和离房命令 |
| `relay` | 开房间转发服：只读帧头（通道、槽位）转发而不解析玩法载荷，承载游戏通道、房间通道与控制帧；本地验签令牌并向 `lobby` 做进房准入核验，支持房主断线宽限期、最新快照缓存与自动换 host，用 etcd 租约广播地址与能力，把本实例已建房间数定期写入 Redis，并经 NATS 上报房间心跳 |
| `physicsroom` | 进程内权威的瞬态物理房间，见下面的“物理房间”一节 |

共享件：

| 位置 | 内容 |
| --- | --- |
| `infra/observe/servicemetrics` | 指标上报接口 `Reporter` 和测试用的 `Recorder` |
| `wiring/mods` | 能力名表和各 Mod 共用的配置读取 |
| `wiring/integration` | 跨服务的真实 Redis 测试：所有服务装在一个 Redis 上跑通，键命名空间互不冲突，整套 Mod 生命周期端到端 |

## 装配服务

每个服务提供一个 `app.Mod`，Mod 名就是它发布的能力名（如 `service.mail`）。Mod 只负责基础设施接线：Redis 客户端从 Registry 取，键前缀和各种 TTL 从配置读。

配置给不出的协作者是 `NewMod` 的必填参数，没有缺省实现。缺了任何一个，`Init` 会点名拒绝启动：

| 服务 | 必填协作者 |
| --- | --- |
| `account` | `IdentityVerifier`、`PlayerIDAllocator`、`NameValidator` |
| `platform` | `Verifier`、`PlayerResolver`、`Deliverer` |
| `session` | `Releaser` |
| `chat` | `ChannelPolicy`、`BodyRegistry`、`SystemAuthenticator`。频道规则可以留空，留空时用 `DefaultChannelRules` |
| `directory` | `Normalizer` |

这些东西故意不给缺省值。鉴权缺席看起来就像一个缺省值，进程内计数器当玩家号分配器会在每个进程里都从 1 开始。

其他参数：

- 除 `physicsroom` 和 `relay` 外，每个服务的 `NewMod` 都收一个 `servicemetrics.Reporter`。传 `nil` 表示不上报，不会让任何操作失败。
- `lobby` 与 `relay` 不经 `servicerpc` 暴露总线 ClientMod：客户端直接走 HTTP 连接 `lobby`、走 TCP / WebSocket 连接 `relay`，两者之间通过 etcd（实例发现）和 NATS（房间事件、进房验权与离房命令）协同，`lobby` 内部经 `account.NewClientMod()` 校验游戏账号令牌。
- `mail.NewMod` 的广播投递可以传 `nil`。这时 `Send` 会直接拒绝全服广播，只发单人邮件的部署不用接它。
- 每个服务的 `<服务>.key_prefix` 必填，没有缺省。缺省值在每套部署里都一样，共用一个 Redis 的两套部署会静默共享状态。

`global` 和 `activity` 是两个独立的 Mod，各有配置段（`global:`、`activity:`）、错误码段（5701xx、6201xx）和进程壳，不共享类型和存储。

## 跨进程调用

Registry 里放的是接口。持有进程放 `*Service`，其他进程放生成的 `BusClient`。传输层由 servicerpc 生成器（`codegen/cmd/servicerpc`）从手写的 `//roost:rpc` 接口生成：线上类型、handler 注册、带类型的 client、`Server`、`ClientMod` 和能力包装。接口改了，传输层跟着重新生成，两边不会对不上。写法见 [命令与标记参考](../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) 的 servicerpc 一节。

### 只在持有进程里能用的方法

上总线的接口比进程内 API 小。下面这些方法故意不上总线：

| 服务 | 方法 | 原因 |
| --- | --- | --- |
| `mail` | `Deliver`、`Mailbox` | 持有者内部路径 |
| `rank` | `Reset` | 清空整个榜。放上总线，任何服务进程都能抹掉一个排行榜 |
| `session`、`match` | `Sweep` | 持有者的周期工作 |
| `platform` | `ValidateSession` | 没有 ctx，不做 I/O，只用本进程的密钥重算 MAC。做成 RPC 会让全集群的会话校验排在一个进程后面 |
| `platform` | `AttemptDelivery` | 重试归持有者的 `run` |
| `account` | `UpsertServer` | 控制面写，决定所有玩家能登进哪些服 |
| `chat` | `Resolve`、`Prune`、`Stats` | `Resolve` 没有 ctx，而且 `ChannelRef` 的键字段未导出，ref 只能来自 `Resolve`，过总线会丢键。`Prune`、`Stats` 依赖它，本身也是维护动作 |
| `activity` | `AdvanceExpired`、`DueDispatches` | 持有者的周期工作 |
| `activity` | `NotifyAudits`、`AuditOverflow` | 诊断面，给运维用 |
| `directory` | 全部 | 被 `account` 嵌入的原语，不是服务 |

`global` 的方法全部上总线。`Bind` 是仅插入的，第二次 `Bind` 会在 `Create` 上被拒，所以它只能建立不存在的绑定。三个迁移步骤都带 `expectEpoch`，在 CAS 内部校验。

各服务的运维操作面 `Admin` 也都不上总线，见下面的“运维操作”一节。

### 身份和信任

服务间总线是可信的进程边界。`Publish`、`History`、`Conversation`、`Scrollback` 把发送者或观看者作为参数收下。跨进程时，这个参数由持有会话的进程给出，也就是已经认证过玩家的网关。身份是独立的实参，不在请求体里，所以原样转发的玩家包造不出身份。`SelectRole` 的 accountID、`NotifyPhase` 的 gameSID 也由调用方传入。

`chat.PublishSystem` 在总线接口里，但令牌不上线。`SystemPublishRequest` 带频道、actor 标签、类型、正文和幂等键，不带令牌。令牌由持有进程里部署提供的 `SystemAuthenticator`，根据 handler ctx 里的传输身份签发。签不出令牌时，`PublishSystem` 返回 `ErrSystemDenied`。

## 后台循环

每个服务手写一个 `run(ctx)` 钩子。没有周期工作的服务也显式写出来。

| 服务 | `run(ctx)` 做什么 | 为什么需要 |
| --- | --- | --- |
| `match` | 每 15s 扫过期票，并移除结束超过 `match.retention`（缺省 10m）的票、比赛和排队请求记录 | 过期时间要有人读才生效。队列状态整体读写，不清理已结束记录，每次操作会随历史变慢 |
| `session` | 每 30s 扫过期 run | 截止时间要有人读才生效 |
| `platform` | 每 30s 重试发货失败的订单 | 订单的 `Attempts`、`NextAttemptAtUnix` 只有调用 `AttemptDelivery` 才会推进，否则玩家付了钱拿不到货 |
| `chat` | 每 5min 按保留期裁剪 | `Prune` 没人调，消息永远不会过期 |
| `activity` | 每 20s 推进过期活动，重试到期的投递 | 某个游戏服永远不通知时，只有宽限窗能让活动收尾 |
| `rank` | 无 | 分数在 CAS 下写入，不会自己过期。`Reset` 是运维动作 |
| `account` | 每 30s 中止过期的换服。角色存储没有换服索引时不扫，启动时记一条 Warn | 会话带 `ExpiresAtUnix`，每次 `ValidateSession` 都会读，不用扫。在途的换服占着目标服的名额，源服可能再也不来提交，期限到了没有别的东西能让它了结 |
| `global` | 无 | 路由绑定只在调用方的 CAS 里变化，不随时间失效 |

## 运维操作

有几种状态，自动路径已经放弃，也没有别的代码能改变它。这些服务在 `admin.go` 里提供 `Admin` 接口：

| 服务 | 卡住的情况 | 操作 |
| --- | --- | --- |
| `platform` | 订单尝试次数用尽，玩家付了钱但货不会再发。`AttemptDelivery` 拒绝它，唯一痕迹是一行 `slog.Error` | `ReopenDelivery` 重回重试队列，`SettleOutOfBand` 记为已退款或已人工发货，`ResolvePendingAttempts` 在确认所有外部尝试都已停止并对过账后清掉未决尝试 |
| `activity` | 投递尝试次数用尽，某个游戏服永远收不到它的玩家参与过的活动结果。`AttemptDispatch` 不再发，`AckDispatch` 拒绝迟到的确认 | `ReopenDispatch` 重回重试队列，`ExhaustDispatch` 放弃给永久下线的游戏服投递 |
| `activity` | 账本故障后参与者的进度证明一直未确认，再提交会收到 `ErrProgressBacklog` | `ReconcileProgress` |
| `activity` | 窗口记录里有被外部写坏的条目，sweep 只跳过并计数，不会自动删 | `MalformedWindowEntries` 列出，`RemoveMalformedWindowEntry` 只删确实坏的条目 |
| `session` | `Releaser` 永远不会成功的资源（副本被带外删了，或 id 本来就无效），和暂时故障分不开，sweep 一直重试 | `ForceRelease` |
| `account` | 角色创建计划的名字被别的账号占了，这个账号在该服再也建不了角色 | `ResolvePendingCreation`。同一接口还有 `MergeServer`、`UnmergeServer`、`CommitRoleTransferWithNote`、`SetIdentityBanned` |

`session` 这一条比看上去严重，而且从 `Run.Live` 上看不出来：

```
Enter → owner 的 claim 被占 → resolveClaim → run 不 live
      → resolve() 释放资源 → 释放失败
      → resolveClaim 返回错误 → claim 永不释放
```

claim 在清理成功之后才释放，这是故意的。代价是一个永远不会成功的释放会让这个玩家永远进不去。挡住 `Enter` 的是 claim，不是 `Live`。

所有 `Admin` 操作的共同规则：

- 只有持有进程能调。人怎么连到那个进程（内部 listener、连同一个 Redis 的 CLI、部署自己认证的运维 RPC）由部署决定。
- `note` 必填，没有缺省，最长 512 字节（`MaxAdminNoteBytes`）。没有记录理由的干预事后无法复核。
- 不提供枚举。运维手里有 id：支付渠道出对账报表，玩家投诉会说出账号和服。拿到 id 后用 `Service.Order` 这类按 id 的查询确认状态。

两条容易反着做的规则：

- 重开投递时 ACK 令牌不换。游戏服可能已经收到并应用了结果，只是确认丢了。重开会把同一份结果再投一次，游戏服唯一能去重的就是这个令牌。
- 订单的 `settled` 是独立的第三种终态，和 `delivered` 分开。发货成功、我们放弃了、在别处解决了，是三个不同的事实，合并任何两个都会让支付账目无法审计。`AttemptDelivery` 遇到已结清的订单返回 `ErrOrderSettled`。

`global` 卡在迁移中可以用 `AbortMigration` 救回：状态是 `RouteMigrating`，epoch 从 `Resolve` 拿，这个方法本来就在总线接口上。

## 存储

大多数服务没有自己的存储代码。它们的状态就是 `versionstore.Store[K,V]`，生产实现是 `infra/storage/versionstore` 的 `NewRedisStore`：CAS 走 `infra/storage/redis.CompareAndSet`，带全抖动指数退避，有仅插入的 `Create` 和带版本校验的 `Delete`。每个包只有一个几十行的薄构造器 `redis_store.go`。

这个契约里没有无条件写，所以不会出现“一个实现用 CAS、另一个读后无条件写、却满足同一个接口”的情况。

薄构造器唯一的职责是键命名空间：多个存储共用一个前缀，彼此不能撞。`wiring/integration` 会驱动所有服务，然后 `SCAN` 回读 Redis，检查每个服务的新键都落在配置的前缀下，并且落在自己的子命名空间里。

除直接套用 `versionstore.RedisStore` 外，有几处按自身读写模式实现了专门的 Redis 存储或扩展：

- `rank`：基于 Redis sorted set 存储榜单成员与分数，一次分页往返即可拿到一致的排名与分值。
- `mail` 的 `EnvelopeStore`：信封写一次不再修改，读路径是批量的（一次 `IRedis.MGet`），因此契约提供 `GetMany`。
- `account` 的在线状态表（`service/account/redis_presence.go`）：`RedisPresenceStore` 直接基于单个 Redis 哈希键加 Lua 脚本实现（使用 Redis 服务器 `TIME` 判定租约与在线归属），不走 `versionstore`。
- `lobby` 的 `RedisRooms`（`service/lobby/redis_store.go`）：在 `versionstore.RedisStore` 信封与键 TTL 之上，使用同槽 Lua 脚本同步维护按 `game:mode` 排序的可加入房间 ZSET 索引。

## 写一个新服务

新服务按这些约定写：

1. 共享状态的变更只走 `versionstore`。不要自己手写“读-改-写”。
2. 生产包里不放内存版的权威数据。测试用的内存实现放在 `_test.go` 或单独的测试包里，比如 `mongotest`。
3. 每个服务有自己的错误码段。把 sentinel 直接写成 `errcode.Define(Code…, …)`，`errcode.ClientError` 就能穿过任意层 `fmt.Errorf` 找到错误码，不需要另写一张映射表。纯客户端错误不返回 `CodeInternal`，没分类的错误如实报 `CodeInternal`。
4. 至少一次的路径要幂等。幂等键由服务端生成或经账本预留，不采信客户端。
5. 玩家身份由已认证的入口绑定。`PublishSystem` 的令牌只约束进程内调用。
6. 每个服务都要有指标：队列深度、丢弃计数等。统一走 `infra/observe/servicemetrics` 的 `Reporter`，方法按事件命名（`Accepted`、`Refused`、`Replayed`、`Dropped`、`Conflict`、`Depth`），写错事件名是编译错误。按对象分开记深度用可选的 `KeyedReporter.DepthOf`，键只能来自有界集合，比如配置的队列或榜单 id。`Reporter` 为 `nil` 时不上报，所以调用点都可以无条件写。
7. 列表接口都要有上界，并且不能用 `0` 绕过。
8. 单元测试可使用带语义求值的内存模拟实现（例如 `infra/storage/mongo/mongotest`），并发不变量必须配并发测试。
9. 每个修掉的缺陷都要有一条回归测试，回退修复后它会变红。
10. 用 Go 代码模拟 Lua 脚本语义的单元测试查不出脚本文本本身的语法或运行时错误。这部分必须用 `//go:build integration` 的真实 Redis 测试覆盖，脚本尽量写小。

CAS 冲突不在服务里报。`infra/storage/versionstore` 统一计数：

| 指标 | 标签 | 含义 |
| --- | --- | --- |
| `versionstore.cas.total` | `store`、`result=applied\|lost` | 每次 compare-and-set 的结果。冲突率 = lost / (applied + lost) |
| `versionstore.conflict.total` | `store` | 重试预算用尽、返回 `ErrConflict` 的次数 |
| `versionstore.unknown_outcome.total` | `store`、`result=applied\|lost\|unresolved` | 写命令回复丢失后，用一次性写令牌核对的结果 |

`store` 是存储的键前缀。自己写 compare-and-set 循环的存储（如 `rank`）调 `versionstore.CountCompareAndSet` 和 `versionstore.CountConflict`。服务拿到 `versionstore.ErrConflict` 时不再另报 `Conflict`，`Conflict` 只留给业务冲突，比如仅插入撞号、已经绑定到别处。

## 重新生成传输层

```bash
go generate ./...
```

生成器是同一模块里的 `codegen/cmd/servicerpc`，`GOWORK=off` 下也能跑。领域包生成传输半，Wiring 包生成装配半，命令写在各包的 `//go:generate` 行里。

在 CI 里检查生成文件有没有过期，在包目录下用和 `//go:generate` 相同的参数加上 `-check`。它只校验和比对，不写文件，有任何差异就非零退出：

```bash
cd service/mail
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/servicerpc -dir . -emit transport -check
```

生成器会拒绝这些写法：

| 拒绝的写法 | 原因 |
| --- | --- |
| 未命名的参数或返回值 | 没有字段名可用 |
| `time.Duration`、`time.Time` 上线 | 纳秒整数抓包看不懂，非 Go 调用方也造不出来 |
| 未导出字段 | codec 会静默丢掉。`chat.SystemToken` 的授权就在未导出字段里 |
| 未导出类型 | 别的包的调用方造不出来 |
| 嵌套超过 8 层 | 多半是循环引用，或者嵌套深到不该上线 |
| 生成的名字和包里已有的声明撞名 | 例如包里已有 `type Server struct`。生成的 `pkg.Server`、`pkg.CapabilityName` 在每个服务里都要一致，所以要改的是你自己的声明 |
| 一个包里有两个 `//roost:rpc` 接口 | 生成文件在包级别声明一组固定名字。两个接口就是两个独立部署的服务，拆成两个包 |

校验会递归进包内结构体，`time.Duration` 藏在整体传递的结构体里也会被查出来。

## 物理房间

`service/physicsroom` 和 `wiring/physicsroom` 是物理世界的进程内权威，不做持久化。一个房间固定在一个 owner SID 上，进程重启房间就结束。它不能用普通服务的随机路由装配：领域 RPC 由接口生成，装配时显式用 `NewOwnerClient` 或 `NewClientMod(ownerSID, timeout)` 指定 owner。详见 [物理房间 service](../docs/services/physics-room.md)。

## 测试

跨服务的真实 Redis 测试：

```bash
REDIS_ADDR=127.0.0.1:6379 go test -race -tags integration ./wiring/integration/
```

## 限制

- 没有设置 `REDIS_ADDR` 时，`wiring/integration` 里的测试全部跳过，看起来是绿的。改了存储、脚本或 Mod 装配后，要连上真实 Redis 跑一遍上面的命令。
- `directory` 对同一个 owner 是幂等的，不能当互斥锁用。需要“只准尝试一次”时，用 versionstore 的 `Create`。
- 用 Go 模拟的单元测试查不出 Lua 脚本文本的错误。改了脚本要跑真实 Redis 的集成测试。
- 服务间总线信任调用方进程给出的身份。不要让总线能从部署外访问。
- 总线不带部署的 `SystemAuthenticator` 能认的调用方身份时，跨进程的 `chat.PublishSystem` 一律返回 `ErrSystemDenied`。
- `Admin` 不上总线。运维操作只能在持有进程里做，入口由部署自己提供。
- `Admin` 不能列出卡住的订单、投递或 run。先从渠道对账报表或玩家投诉拿到 id，再按 id 操作。
- `match` 的已结束记录超过 `match.retention` 后就读不到了，这时同一票集合的 `Commit` 重放会报 `ErrTicketMissing`。调小这个值时，不要短于匹配器和客户端的重试窗口。
- versionstore 写命令的回复丢失、令牌又核对不出结果时，服务会拿到 `versionstore.ErrOutcomeUnknown`。`versionstore.unknown_outcome.total{result=unresolved}` 持续增长，说明后端不应答，或者删除、新建遇到了回复丢失，要去查 Redis。
- 一个包只能有一个 `//roost:rpc` 接口。两个服务要拆成两个包。
- 物理房间不持久化。持有房间的进程重启，房间就结束。
