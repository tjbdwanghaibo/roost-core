# login

把玩家 TCP 握手接到托管的 account 服务上。客户端握手时出示 account 签发的票据，认证器把票据交给 account 校验，通过后把这个角色由哪个服承载写进会话。有 game 的工程要让真实客户端连进来，就装它。

```sh
roost module add login
```

依赖 [account_auth](../account_auth/README.md)，安装时会一起装上。没有模块依赖 login。[portal](../portal/README.md) 发的握手票据由它来认，enter、rehome、mailbox 会读它写进会话的记录，见[和其他模块配合](#和其他模块配合)。

三方的分工是：票据由 account 签发和校验，account 只管账号和玩家号的对应，角色名和玩家数据由游戏服建。所以这个模块里没有任何密钥，也不碰名字。模块不往任何实体上加字段，账号、角色映射、区服记录都在 account 服务的存储里。

## 安装

```sh
roost module plan login          # 只预览
roost module add login enter     # enter 不是依赖。两个都装着时多一组联动
roost module verify
```

安装会替换生成的拒绝桩 `internal/access/player/tcp/auth.go`，把两个 manager 登记进 `game/managers/managers.go` 的 `Managers()`，并写下运维命令 `cmd/accountctl`。承载玩家接入的业务服务要在 `roost.yaml` 的 `uses` 里有 `account`，认证器取不到 account 的客户端时进程不启动。

装完还有五件事要自己做。`roost module plan` 和 `roost module add` 的输出里也列着：

1. 打开监听。生产示例配置里它仍是关的，上线时自己开。

   ```sh
   roost config enable player-tcp
   ```

2. 打开开发登录。在 `configs/service/config.account.yaml` 末尾加下面两行，只写在开发配置里。细节见 account_auth 的 README。

   ```yaml
   login:
     dev_token: dev-local   # 必须以 dev- 开头，后面随便写
   ```

3. 登记区服。account 里要有状态是 open 的服，新号才进得去，登录入口的区服清单才不是空的。服号就是 game 进程的 `sid`。本机用 `make dev-run`（也就是 `deploy/dev/run.sh start`）起全部服务时，脚本用 account 的配置自动登记。新部署先准备好 etcd、Redis 和 NATS，用独立 `account.key_prefix`。手工登记时从生成工程的根目录执行：

   ```sh
   go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid <sid>
   ```

4. 给客户端一个登录入口。account 只在内部总线上，客户端连不到它。装 portal（`roost module add portal`），得到 HTTP 的登录、清单与推荐、进服端点。或者由工程自己的入口代客户端调 account：先 `Login`，再 `IssueEnterTicket`。也可以走 `CreateRole`、`SelectRole` 那条路。
5. 上线前接渠道。在 `services/account/login_channels.go` 的 `verifyChannel` 里按 `identity.Channel` 分支接平台验签。这个文件属于 account_auth，细节见它的 README。要守住三条规则：
   - 验不过时，返回包着 `svcaccount.ErrIdentityDenied` 的错误。
   - 问不到渠道时，返回包着 `svcaccount.ErrVerifierUnavailable` 的错误。
   - 返回渠道确认的 `OpenID`，不要照抄客户端提交的那个。

## 握手

握手的规则都在 `game/modules/login/login.go`。接入层的 `auth.go` 只做接线。

### 票据

握手帧里的票据有两种写法：

| 票据 | 从哪来 | 认证器做什么 | 会话上多带的 claims |
| --- | --- | --- | --- |
| **进服票据** `enter:<票据>` | account 的 `IssueEnterTicket(账号, 服)`。portal 的进服端点给的就是拼好的这一串 | 原样交给 account 的 `EnterServer`。account 验票据，按“账号 + 服”解析玩家号，没有映射就新建。所以这一步可能写数据 | `enter_ticket=1`。映射是这一次握手新建的，再带 `new_role=1` |
| **角色会话令牌** `session:<player_id>:<token>` | account 的 `SelectRole` 返回的 `Session.Token`。走这条路的角色，名字在 `CreateRole` 里起过了 | 交给 account 的 `ValidateSession`。玩家号只用来告诉 account 问的是哪个角色 | 无 |

两种写法下，会话里的身份都取自 account 校验之后返回的角色，不取自票据。`player_id` 是十进制正整数，不带符号和前导零。票据超过 `MaxTicketBytes`（8192 字节）时不问 account，直接拒绝。

同一张进服票据重放，或者两条连接同时握手，account 保证只建一个映射。

### 握手的结果

`Authenticator.Authenticate(ctx, ticket)` 有三种结果：

| 结果 | 返回 | 什么时候 | 客户端该做什么 |
| --- | --- | --- | --- |
| 通过 | `gateway.Principal` | account 认了这张票据 | 接着进入游戏 |
| 拒绝 | `gateway.ErrUnauthenticated` | 票据格式不对。票据验不过：签名不对、过期、别的域的票据、会话密钥已轮换。账号不在或被封。服没登记。新号进不了非 open 的服。account 的回答对不上票据 | 重新登录，重新要票据 |
| 判断不了 | `login.ErrAccountUnavailable` | account 不可达、超时、存储出错、对账中的冲突、没见过的码 | 稍后拿同一张票据重试 |

通过时，`Principal` 里是玩家号、承载服、claims，以及每次握手一个新的会话号。同一名玩家的两条连接靠会话号区分。

两种失败在连接上都只是被关掉，握手失败不带原因。握手成功与否只由 account 决定，不等游戏服。

认证器不拒绝“不该由本服服务”的角色。那种情况要给客户端一个明确的码，所以只记进 claims，由进入游戏的那一步回答，见 [`Admit`](#自己写进入流程时拦住不归本服的玩家)。

### 会话里的 claims

**claims** 是握手通过后记进会话（`gateway.Principal.Claims`）的键值，全部取自 account 返回的角色，是握手那一刻的快照。其中**承载服**指现在由哪个 game sid 服务这个角色，**原服**指角色绑定的服。

| 常量 | 键名 | 含义 | 谁读 |
| --- | --- | --- | --- |
| `svcaccount.ServerIDClaim` | `server_id` | 承载服。原服并入别的服之后，是那个服 | `Admit`、rehome 的进入前检查、mailbox 的全服邮件范围 |
| `svcaccount.OriginServerIDClaim` | `origin_server_id` | 原服。没合服时与承载服相同 | mailbox：合服前发给原服的全服邮件 |
| `svcaccount.RoleCreatedAtClaim` | `role_created_at` | 映射创建时间，Unix 秒 | mailbox：注册早于发送才收得到 |
| `svcaccount.BindEpochClaim` | `bind_epoch` | 绑定代数。没换过服是 `0`，每换一次服加一 | rehome |
| `svcaccount.TransferClaim` | `transfer` | 只在换服在途时有：目标 sid 与换服 ID，用 `svcaccount.ParseTransferClaim` 读回 | rehome |
| `svcaccount.NewRoleClaim` | `new_role` | 只在这一次进服票据握手新建了映射时有，值 `1`。只是提示 | 没有功能依赖它。玩家数据要不要新建，由游戏服按自己的档判断 |
| `login.EnterTicketClaim` | `enter_ticket` | 只在用进服票据握手的会话上有，值 `1` | 与 enter 的联动：这样的会话先新建再进入 |

读承载服用 `ServingServer(claims)`。没有这个键，或者值不是正的 sid 时，它返回 `ok=false`，调用方不能当成“在本服”。

## 用法

下面的例子把 `game/modules/login` 包导入为 `gamelogin`，和生成的代码一样。

### 握手之后对会话做告知

握手成功、会话已经能收推送之后，认证器会把这条会话交给别的功能登记的**告知**。游戏服想让客户端知道的事放在这里推，比如这名玩家在本服建成了没有。

```go
func init() {
	gamelogin.OnSessionActive("名字", func(ctx context.Context, registry *app.Registry, session gamelogin.Active) {
		// session.PlayerID、session.SessionID、session.Claims
		// 可以读档、调别的服务、推送
	})
}
```

- 只在 `init` 里登记。空名、nil、重名会直接 panic。多条告知按名字顺序执行。
- 告知在后台执行，不在握手协程里。`ctx` 带着期限，一条会话的全部告知合计至多 5 秒（`NoticeTimeout`）。
- 同时至多处理 256 条会话（`MaxPendingNotices`），超过的直接丢弃。告知 panic 只记一条 Error。
- 同一名玩家的每条会话各调一次。执行时会话可能已经断开。
- 告知改不了握手的结论。要让一条不该留在本服的会话离开，自己推送原因并断开它。
- 没有登记任何告知的工程，这一步什么都不做。

**任何规则都不能只在告知里执行**，因为它可能被丢弃。权威判断要放在客户端随后发的请求里。

后台执行由 manager `NewLoginNotices()` 管，文件是 `game/managers/login_notices.go`：

- Start 时建一个 `Notifier`，以能力名 `gamelogin.NoticesCapability` 发布。
- Stop 时不再接新的会话，取消在途告知的 `ctx`，在停机期限内等它们返回。期限先到时返回期限错误，manager Mod 会用新期限再停一次。玩家 TCP 传输的 Mod 先停，停到这里时已经没有新的会话激活。
- `Managers()` 里没有这一行时，告知全部丢弃，第一次丢弃记一条 Error。

接线是这样的：生成的传输 Mod 认认证器的可选接口 `SessionObserver`，定义在 `internal/access/player/tcp/server_gen.go`。模块的 `auth.go` 实现了它的 `SessionActive`，经 `gamelogin.AnnounceActive` 按能力名取进程里的 `Notifier`。认证器自己不起协程。嵌入 TCP 在鉴权 ACK 写出、自身视图登记之后调用。独立 Gate 部署由 Game Ingress 的激活通知 `OnActivated` 调用。两种部署下，告知拿到的都是这条会话认证出来的 claims。

### 自己写进入流程时拦住不归本服的玩家

装了 enter 时这一步由联动接好，不用自己写。没装 enter 的工程，在加载 Player 之前调 `Admit`：

```go
if err := gamelogin.Admit(self, playerID, claims); err != nil {
	return err // 不要继续加载，把错误的码答给客户端
}
```

`self` 是本进程的 `sid`。签名是 `Admit(self int32, playerID int64, claims map[string]string) error`。

| 会话记的承载服 | 返回 |
| --- | --- |
| 就是本进程的 `sid` | nil |
| 别的服 | `login_elsewhere`，带 `owner_sid` |
| 没有记，或者不是正的 sid | `login_elsewhere`，`owner_sid` 为 0 |

不拦的话，连错服的玩家会在一个不该写他的进程里被加载，没有档时还会被新建一份空档。合服或换服之后连到旧地址、客户端选错了服，都属于这种情况。

`Admit` 只读，不问任何服务，可以重复调用。换服在途的角色它不拒，那是 rehome 的事。

### 给客户端工具和机器人拼握手票据

```go
handshake := gamelogin.EnterTicket(ticket)       // enter:<进服票据>
handshake = gamelogin.Ticket(playerID, token)    // session:<player_id>:<token>
```

`ParseEnterTicket` 和 `ParseTicket` 把握手票据拆回去。它们只看形状，不判断票据真假。

### 改握手规则和玩家号

模块写下的文件归工程所有，可以直接改：

| 想改什么 | 改哪里 |
| --- | --- |
| 多记会话事实，比如渠道、设备、白名单标记 | `game/modules/login/login.go` 的 `Claims`，在里面加键 |
| 把区服编进玩家号 | account_auth 的 `login_player_id.go` 的 `Allocate`。有玩家之后不要调小 `firstPlayerID` |
| 换名字规则。只影响 `CreateRole` 那条路 | account_auth 的 `collaborators.go` 的 `NameRules` |
| 加运维子命令 | 在 `cmd/accountctl` 里另写一个文件，见[加自己的子命令](#加自己的子命令) |

握手票据的两种写法和已有 claims 的键名不要改。portal、rehome、mailbox 的联动按它们读写。

## 把区服入口地址报给登录入口

在 game 服务配置里写上 `login.presence.addr`，game 就会定期把客户端可用的入口地址报给 account，供 portal 列服；能测得人数时一起上报。没写地址就不上报，启动时记一条 Info。

```yaml
login:
  presence:
    addr: gate.example.com:7000          # 客户端经 TCP 连得到的 host:port，通常是本服前面的 Gate
    ws_addr: wss://play.example.org/ws   # 可选。客户端经 WebSocket 连得到的完整 URL
    interval: 10s                        # 可选。上报间隔
    tags: [new]                          # 可选。给客户端与推荐规则看的标签
```

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `login.presence.addr` | 空，不上报 | 带主机的 `host:port`，至多 255 字节。要写客户端连得到的地址。监听地址 `0.0.0.0` 和独立 Gate 的地址，进程自己猜不出来 |
| `login.presence.ws_addr` | 空 | `ws://` 或 `wss://` 的完整 URL。要先写 `addr` |
| `login.presence.interval` | `10s` | 1 秒到 200 秒。account 那边的期限是它的三倍，缺省 30 秒，错过两次上报还在 |
| `login.presence.tags` | 空 | 至多 8 个，每个至多 32 字节 |

上报由第二个 manager `NewLoginPresence()` 做，文件是 `game/managers/login_presence.go`：

- 启动时生成本次实例的 `owner`，建立实时人数的 NATS 应答订阅，再开始周期上报。`ReportServerPresence` 把地址/临时标签发布为 **etcd 租约端点**，本轮是否测得人数（`load_known`）与人数（`load`）是独立的 **Redis 短期样本**，不是 etcd 数据。缺样本不删除端点。
- Portal 的清单和进服结果按承载服找地址。已上报的 TCP/WS 分别盖住 `portal.servers` / `portal.websocket_servers` 的静态地址；目录读错则是故障，不回静态伪装成功。`portal.population_mode: periodic` 读与当前实例和版本匹配的已知样本；`live` 则当次问这台 Game，不返回上轮样本。
- 进程崩溃或断网之后，期限一到，这个服的动态地址就从清单里消失，回到静态配置的地址或者没有地址。
- 正常停机时先停报告和实时问答，再用 `WithdrawOwnedServerPresence(sid, owner)` 撤销。旧 owner 的迟到停止不能摘新地址；同 sid 新实例须等原实例撤销或租约到期才能接管。
- account 不可达时不影响本服，只记日志，下一轮再报。从成功变失败、从失败变成功各记一条。

`load_known: true` 时，`load` 是当前承载服上至少有一条已激活会话的不同正 `PlayerID` 数；同一玩家有多条会话仍算一人，测得无人就是 `load: 0`。manager 经 `access.player.tcp` 的 `OnlinePlayerCount(sid)` 采样：嵌入接入取本机 `TCPRuntime`，独立 Gate 部署只取 Game 端的 `GameIngress`，不加 Gate 的连接数。

接入层没有计数能力，或本轮暂不可测时，上报 `load_known: false`。此时不能把 `load` 当作零人，也不沿用上一轮人数或用 `SessionCount` 补数。TCP 地址、WebSocket 地址、标签仍按原间隔上报，登记期限不变。

### WebSocket 地址

| 情况 | 上报的 WebSocket 地址 |
| --- | --- |
| 写了 `login.presence.ws_addr` | 用它 |
| 没写，但本进程开着嵌入的 WebSocket 监听：`player_access.tcp.enabled` 为真，`player_access.tcp.websocket.addr` 非空 | `ws://<login.presence.addr 的主机>:<监听端口><路径>`。路径取 `player_access.tcp.websocket.path`，缺省 `/ws` |
| 两样都没有 | 不报 |

推出来的地址用的是给客户端的主机，不是监听的 `0.0.0.0`，和 TCP 的做法相同。下面三种情况推不出对的地址，要自己写 `ws_addr`：

- 前面有终结 TLS 的负载均衡，客户端要用 `wss`。
- 端口被映射过。
- 玩家接入在独立 Gate 上。这时嵌入 TCP 关着，game 看不到 Gate 的 WebSocket 配置。

没报 WebSocket 地址时，portal 对要 `ws` 的客户端答 `portal_transport_unavailable`，或者用 `portal.websocket_servers` 的静态地址。

`ws_addr` 的规则是 `svcaccount.CheckWebSocketAddr`。浏览器解析不了的写法在启动时被拒绝，比如数字主机 `192.0.2.300`，或者不带方括号的 IPv6 `ws://2001:db8::1:7080/ws`。

### 配置写错

下面这些写法，进程启动到这个 manager 时会报错退出：

- `addr` 不是带主机的 `host:port`。
- `ws_addr` 不是 ws 或 wss 的 URL，或者写了 `ws_addr` 却没写 `addr`。
- `interval` 不在 1 秒到 200 秒之间。
- 标签超过 8 个，或者有标签为空、超过 32 字节。
- 写了 `addr`，而 `sid` 不是正数。

这几个键由 manager 自己读，`--check-config` 查不到。

## 用 accountctl 管理区服和账号

`cmd/accountctl` 使用与 account owner 相同的存储装配：区服卡、开关、运营标签、别名和索引直连 **etcd 持久目录**；身份/账号/角色及其人数派生索引在 **Redis**。实时在线另经受限 NATS 请求当前 Game。这是新部署的契约，不导入旧 Redis 区服，也不读取旧心跳兜底。以下省略 `-config` 的例子只适用连接参数匹配的本地开发环境；其他部署一律在子命令前带 `-config configs/service/config.account.yaml`。

```sh
go run ./cmd/accountctl upsert-server -sid 1000        # 登记并开放，名字缺省 <业务服务名>-1000
go run ./cmd/accountctl show-server -sid 1000
go run ./cmd/accountctl list-servers                   # 已登记的全部区服
go run ./cmd/accountctl upsert-server -sid 1000 -name 一服 -status maintenance   # 整条覆盖：只改状态也要带上名字
go run ./cmd/accountctl revoke-game-tokens -account 17
go run ./cmd/accountctl ban -account 17 -note "外挂，工单 123"
go run ./cmd/accountctl unban -account 17 -note "申诉通过"
```

自带命令的结果都以 JSON 打印。

### 连接旗标

旗标写在子命令前。**推荐 `-config configs/service/config.account.yaml`**：与实际运行的 account 共用 etcd/Redis 连接、`_env` 鉴权和前缀，实时在线查询还要相应 NATS 配置和权限；不要把明文口令放到命令行。`-config` 不与手填连接旗标混用。一般命令时限 10s，`refresh-population` 默认 10m、`rebuild-population` 默认 1h；可用 `-timeout` 显式调整。

| 旗标 | 缺省 | 对应的配置键 |
| --- | --- | --- |
| `-etcd-endpoints` | `127.0.0.1:2379` | `etcd.endpoints`，逗号分隔 |
| `-etcd-username`、`-etcd-password` | 空 | `etcd.username`、`etcd.password` |
| `-redis` | `127.0.0.1:6379` | `redis.addr` |
| `-redis-username` | 空 | `redis.username` |
| `-redis-password` | 空 | `redis.password` |
| `-redis-db` | `0` | `redis.db` |
| `-redis-cluster` | 空 | `redis.cluster_addrs`，逗号分隔。写了就不用 `-redis` 和 `-redis-db` |
| `-prefix` | `roost:<工程名>:account` | `account.key_prefix` |

### 区服命令

| 命令 | 作用 |
| --- | --- |
| `upsert-server -sid N [-name NAME] [-status STATUS] [-region R] [-service GAME_SERVICE] [-tags a,b] [-first-opened-at RFC3339]` | 登记或更新一个区服，打印写下的记录 |
| `show-server -sid N` | 打印一个区服的记录，含合服字段。没登记过的服是错误 |
| `list-servers` | 打印已登记的全部区服，按服号升序。一个都没有时是 `[]` |

`upsert-server` 的旗标：

| 旗标 | 缺省 | 说明 |
| --- | --- | --- |
| `-sid` | 必填 | 区服号，也就是 game 进程的 `sid` |
| `-name` | `<业务服务名>-<sid>` | 显示名 |
| `-status` | `open` | `open`、`maintenance`、`full`、`closed`。只有 open 的服能建新角色 |
| `-region` | 空 | 区域标签，account 不解释它 |
| `-first-opened-at` | 省略保留原值 | 显式输入带时区的实际首次运营开启时刻，如 `2026-06-03T15:30:00+08:00`。etcd 区服卡的 `first_opened_at_unix` 固定记业务时区当天 00:00:00 的 Unix 秒，不是输入的时分秒。未知时不返回；同日可重放、跨日不可覆盖。 |
| `-tags` | 省略保留原值 | 逗号分隔的持久运营标签；显式 `-tags ''` 清空。不是随心跳过期的 `login.presence.tags` |
| `-service` | 空 | 区服归属的 game 服务。`account.services` 里有几个 `kind: game` 的服务时要写，名字要和 account 配置里的一致。只有一个 game 服务时不用写 |

日期按 `time.business_timezone`（缺省 UTC）；非 UTC 部署请用 `-config` 传 account 实际配置，手工连接不读部署时区。日期不按玩法每日重置点；只登记 `open` 不自动计时。合服、解并、维护和重启均不重置开服日，详见[开服日示例](../../docs/operations/server-state-storage.md)。

`upsert-server` 整条覆盖名字、状态和区域，合服字段由 account 原样保留。只想改状态时也要带上名字，不带就回到缺省名。`-config` 会按宿主的 `account.services` 校验服务类型；更新时可沿用记录里的归属。仅手工传连接旗标、不加载宿主配置时，更新具名记录须带同一个 `-service`。

### 查询与校准人数

| 子命令（在 `-config` 之后） | 查什么，谁写入 |
| --- | --- |
| `population -game demo [-mode live\|periodic] [-sids 1000,1001]` | `demo` 换为实际游戏名。输出该游戏的注册数、每个**绑定服**角色数及每个**承载服**在线数；省略 sid 时用已登记清单。`live` 的注册/角色数当次读 Redis，在线按租约身份问 Game；`periodic` 是快照/心跳样本（默认）。`live` 连不上 NATS 时在线数按未知输出，注册数与角色数照常，命令在 `-timeout` 内结束 |
| `refresh-population -game demo` | 立即刷新该游戏注册和绑定服角色的 Redis 周期快照，不代替 Game 的在线报告 |
| `rebuild-population -writers-stopped` | **维护窗**内停所有相关写者及 Cluster 迁槽后，按现存有效身份/账号和角色/slot 重建统计索引；不会搬运旧区服卡或端点，不是业务在线时的刷新命令 |

`registered_known`、各 `known` 为假表示未观测，不是零。新空部署由 owner 在就绪前认证基线；缺可信基线的已有数据不可默认为空。注册/角色快照逾 3 倍刷新间隔不再标已知。部署配置、ACL、样本的 TTL/代次匹配与逐项验收见[区服状态手册](../../docs/operations/server-state-storage.md)。

### 吊销游戏账号 token

`revoke-game-tokens -account <账号号>` 调 account 的 `RevokeGameTokens`。它由账号号找到这个人的身份，把身份上的 token 代数加一。这个人在所有游戏里此前签发的游戏账号 token（gt2）全部失效，之后签发的照常可用。命令打印 `{"account_id", "game_token_generation"}`。再执行一次会再加一。

- `-account` 是账号号，不是玩家号。它是 account 发的十进制数，一个游戏一个，也就是 `/portal/login` 之后客户端和游戏服看到的那个。
- 封号状态、账号票据、进服票据不受影响。已经连上 relay 的房间不断开，只拦以后的大厅调用。
- 改密码不用调它。渠道在登录验证时返回凭证版本，版本变了的那次登录会自动吊销，见 account_auth 的 README。这个命令留给运维当场吊销，比如有人报告泄露，或者改密之后玩家还没再登录。

### 封号和解封

`ban` 和 `unban` 调 account 的 `Admin.SetIdentityBanned`。这个接口不在总线上。

- 封的是身份。由账号号找到这个人，他在所有游戏的账号一起封或解封。不能只封某一个游戏的账号。
- `-note` 必填，至多 512 字节，记在身份记录上。
- 命令打印身份记录：渠道、open id、各游戏的账号号、是否被封。
- 封号对已经签出去的账号票据、进服票据和 gt2 当场生效，因为校验时都会读身份记录。对已签发的角色会话令牌不生效。要立刻踢人，用运维命令 `entity.kick`。

### 加自己的子命令

不用改 `main.go`。在 `cmd/accountctl` 里另写一个文件，用 `init` 登记：

```go
func init() {
	registerCommand("merge-server", "merge-server -from A -into B -note TEXT", mergeServer)
}
```

第三个参数的类型是 `func(ctx context.Context, service *svcaccount.Service, args []string, out io.Writer) error`。它拿到的是 account 服务本身，和运行中的 account 进程共用同一份存储。`args` 是子命令名之后的参数，结果写到 `out`。返回错误时命令以非零状态退出。空名、nil、与自带命令重名、重复登记都会 panic。

game-demo 就是这样加了 `merge-server`、`unmerge-server`、`show-role`、`transfer-role`。

`deploy/dev/run.sh` 按旗标名调用 `upsert-server -sid`，改旗标的名字会让自动登记失败。

## 改成独立 Gate

缺省是 game 进程自己监听玩家 TCP。要让玩家连独立的 Gate 进程，装好本模块之后执行：

```sh
roost add gate            # Gate 服务名缺省 gate
roost project doctor      # 看 gate:* 检查
```

这条命令做三件事：

- 声明 Gate 服务。它带 NATS、不自动登记的 etcd、account 的 `NewClientMod()` 和生成的 `accessplayertcp.NewGateMod()`。它不带工程的认证器，用 `wiring/gate` 缺省的 `AccountAuthenticator`，认 `enter:` 和 `session:` 两种票据。
- game 的 `bootstrap.New()` 改走 Game Ingress，并登记发现。认证器是本模块 `auth.go` 的 `NewAuthenticator`，claims 和会话激活后的告知都靠它。
- 改配置。game 的 `player_access.tcp.enabled` 设为 `false`。两端的 `player_access.gate.namespace` 相同，都打开单实例锁。`login.presence.addr` 写 Gate 的地址。

命令的前提、生成物和拒绝条件见 `roost help gate`。运行时的约定见 [Gate 与 Game 接入](../../docs/networking/gateway.md)。

独立 Gate 和嵌入 TCP 有两处不同：

- 每次握手，account 的 `EnterServer` 执行两次。Gate 一次，Game Ingress 绑定会话时用同一张票据再认证一次。第二次读到的是已经建好的映射，所以 game 侧的会话上没有 `new_role`。
- 别的服的票据在 Gate 上握手时直接被断开，客户端收不到 `login_elsewhere`。

## 参考

### 函数

都在 `game/modules/login` 包里。

| 函数或常量 | 文件 | 作用 |
| --- | --- | --- |
| `Authenticator{Accounts}`、`Authenticate(ctx, ticket)` | `login.go` | 用 account 校验握手票据。零值不可用，`Accounts` 为 nil 时答 `ErrAccountUnavailable`。没有可变状态，可以并发调用 |
| `Ticket(playerID, token)`、`EnterTicket(ticket)` | `login.go` | 拼握手票据 |
| `ParseTicket(ticket)`、`ParseEnterTicket(handshake)` | `login.go` | 拆握手票据，只看形状 |
| `MaxTicketBytes` | `login.go` | 票据长度上限，8192 |
| `ErrAccountUnavailable` | `login.go` | account 没有给出结论 |
| `Claims(role)` | `login.go` | 握手通过后记进会话的键值 |
| `ServingServer(claims)` | `login.go` | 读回会话里记的承载服 |
| `EnterTicketClaim` | `login_active.go` | claims 键 `enter_ticket` |
| `OnSessionActive(name, notice)` | `login_active.go` | 登记一条会话激活后的告知 |
| `Active{PlayerID, SessionID, Claims}` | `login_active.go` | 告知拿到的会话。`Claims` 只读 |
| `MaxPendingNotices`、`NoticeTimeout` | `login_active.go` | 同时在途的会话上限 256，每条会话全部告知的期限 5 秒 |
| `Notifier`、`NewNotifier()`、`NoticesCapability` | `login_active.go` | 执行告知的后台。生产上由 manager 建，测试可以直接建 |
| `AnnounceActive(registry, principal)` | `login_active.go` | 认证器的会话激活通知调的入口 |
| `HasNotices()` | `login_active.go` | 有没有登记任何告知 |
| `Admit(self, playerID, claims)` | `login_admit.go` | 本服该不该让这名玩家进入 |

### 文件

| 文件 | 内容 |
| --- | --- |
| `game/modules/login/login.go` | 票据的写法、`Authenticator`、`Claims` |
| `game/modules/login/login_active.go` | 会话激活后的告知 |
| `game/modules/login/login_admit.go` | `Admit` |
| `internal/access/player/tcp/auth.go` | 握手认证器的接线，替换生成的拒绝桩。之后归工程所有，`project sync` 和 `upgrade` 不改写 |
| `internal/errors/login.go` | 错误码 `login_elsewhere` |
| `game/managers/login_notices.go` | manager `NewLoginNotices()`：告知的后台执行 |
| `game/managers/login_presence.go` | manager `NewLoginPresence()`：区服入口上报 |
| `cmd/accountctl/main.go`、`cmd/accountctl/population.go` | 运维与人数统计命令 |

account 这一侧的文件在 `services/account/` 下，属于 account_auth：开发登录、渠道入口 `login_channels.go`、Redis 玩家号计数器、名字规则、指标。

### 配置

| 键 | 写在哪 | 说明 |
| --- | --- | --- |
| `login.dev_token` | `configs/service/config.account.yaml` | 开发登录的令牌，必须以 `dev-` 开头。生产配置里写了它，account 进程不启动。属于 account_auth |
| `login.presence.addr`、`login.presence.ws_addr`、`login.presence.interval`、`login.presence.tags` | game 服务的配置 | 区服入口上报，见[把区服入口地址报给登录入口](#把区服入口地址报给登录入口)。不写不上报 |

### 错误码

| 码 | 定义 | 含义 |
| --- | --- | --- |
| `login_elsewhere` | `internal/errors/login.go` 的 `ErrLoginElsewhere` | 这条会话的角色不由本服承载。客户端重新选角，按结果里的承载服去连对的服 |

握手失败没有码，连接直接被关掉。

### 指标和日志

| 名字 | 类型 | 说明 |
| --- | --- | --- |
| `login.notice_dropped_total` | Counter，Prometheus 名 `login_notice_dropped_total` | 没有被告知的会话数。标签 `reason`：`busy` 是在途已满，`stopping` 是停机之后到达 |

告知被丢弃只记 Debug 日志，数量看上面这个计数。

| 事件 | 级别 | 内容 |
| --- | --- | --- |
| 握手认证成功 | Info | 玩家、承载服、握手方式、是否新建映射 |
| 票据被拒绝 | Debug | 对端地址、票据长度、原因 |
| account 给不出结论 | Warn | 对端地址、票据长度、原因 |

日志不记录票据和 claims。这些日志用来排查问题，不能当流水账。

## 和其他模块配合

### enter

login 和 enter 都装着时多三个联动文件。它们在玩家 TCP 接入包的 `init` 里调 `RegisterEnterChecks()`，接上三件事：

| 登记 | 做什么 |
| --- | --- |
| `OnEntering("login", …)` | 进入前检查，调 `Admit`。承载服不是本进程的 `sid`，或者没有记，答 `login_elsewhere`，不加载也不创建 Player |
| `RequireCreateFirst("login", EnterTicketSession)` | 用进服票据握手的会话先新建、再进入。`EnterGame` 不代建，没建成答 `enter_need_create`。客户端发 `EnterCreate{name}` 建成之后再发 `EnterGame`。用会话令牌握手的会话照旧由 `EnterGame` 加载或创建 |
| `OnSessionActive("enter", …)` | 会话激活后调 enter 的 `Announce`，推 `EnterStatus{code, reason, need_create}`。本服不该服务的会话，推完断开 |

新号的完整顺序：

| 客户端发 | 服务器答 |
| --- | --- |
| 握手 `enter:<进服票据>` | ACK |
| 无 | 推送 `EnterStatus`，`need_create=true` |
| `EnterCreate{name}` | `code=0`。名字不合规或被占时换个名字再发。答 `enter_created` 表示早就建成了 |
| `EnterGame` | `first=true` |

`EnterStatus` 只是告知，以两个请求的应答为准。

联动的函数在 `game/modules/login/login_enter.go`，登记在 `internal/access/player/tcp/login_enter.go`。推 `EnterStatus` 的 `Announce` 由 `game/controllers/login_enter.go` 的 `init` 经 `RegisterEnterAnnounce` 交给 `game/modules/login`，因为后者不能反过来 import controllers 包。

场景测试不 import 接入包，所以这三条登记在测试里缺省不生效。要在测试里打开它们，在测试包里调一次 `gamelogin.RegisterEnterChecks()`。

和 rehome 一起装时，两条进入前检查按名字顺序执行，`login` 在前。承载服不是本服的会话因此答 `login_elsewhere`，不是 `rehome_elsewhere`。对客户端是同一件事：重新选角。

### 其他模块

| 模块 | 关系 |
| --- | --- |
| [portal](../portal/README.md) | 不依赖 login，不带 game 的工程也能装。它的进服端点自己拼 `enter:` 前缀（`EnterTicketPrefix`），和本模块的 `EnterTicket` 是两边各写一份的约定。`portal/with/login` 用本模块真实的认证器核对这个约定。三个模块都装着时，`portal/with/enter` 多一条从 HTTP 登录到进入游戏的整链路场景。两者都只有测试 |
| [mailbox](../mailbox/README.md) | 它和 enter 的联动读会话里的 `role_created_at`、`server_id`、`origin_server_id`，决定全服邮件的范围 |
| [rehome](../rehome/README.md) | 它和 enter 的联动读 `server_id`、`bind_epoch`、`transfer` |
| [account_auth](../account_auth/README.md) | 依赖。account 的协作者都在它那里 |

别的模块里只有 portal 带 `with/login`。

## 测试

```sh
roost module verify login
```

它跑模块装进工程的测试文件里名字匹配 `^(TestLogin|TestPopulationCommand|TestPresenceRuntime)` 的顶层用例，要求恰好 41 个通过、零跳过。`accountctl` 的人数命令，以及区服上报和实时在线取人数的接入层（嵌入 TCP 或独立 Gate 后的 Game Ingress）都在其中。

默认用例是离线的：认证器/区服入口用 `account.Service` 加内存存储，独立 Gate 下的告知直接调用 `SessionActive`；不能把这些用例当作真实 etcd、Redis、NATS 或 Gate 演练。生成工程另有受 `integration` 标签保护的实时人数用例：在专用的测试 NATS 设置 `ROOST_DATAENGINE_IT_NATS_URL` 后，运行 `go test -count=1 -tags=integration -run '^TestLiveOnlineBeforeNextHeartbeat$' -v ./game/managers`。它在下一次心跳之前改变本机计数，用真实 NATS 检查 live/periodic 和换代；不填 URL 会跳过，不是通过该路径。

要跑真实进程的整条登录链路，用 roost-core 仓库的 `scripts/test-demo-login.sh`。

## 限制

- 渠道验签、开发令牌与玩家号计数器都由 [account_auth](../account_auth/README.md) 负责：上线前要接入真实渠道并从预发/生产配置去掉 `login.dev_token`，备份与迁移时连同 `<account.key_prefix>:player_id` 一起保留。
- 新号用进服票据握手时，account 当场建立账号到玩家号的映射并占掉名额与玩家号，不等游戏服建成；没新建就离开的账号下次来还是同一个玩家号。
- 票据不能单张吊销，有效期是 `account.session_ttl`（缺省 30 分钟）。封号对进服票据立即生效，对已签发的会话令牌不生效，要立刻踢人用 `entity.kick`；要让全部在外的票据作废，轮换 `account.session_secret`。
- claims 是握手那一刻的快照，握手之后发生的合服或换服要等下次握手才看得见。没装 rehome 时源服不会拒绝换服在途的角色，自己调换服接口的工程要在进入前检查里拦住。
- 告知是尽力而为的（在途上限 256、总期限 5 秒、停机取消），不能用来做必须生效的业务规则；`EnterStatus` 拒绝后 300 毫秒断开连接，客户端没收到时直接发 `EnterGame` 拿同一结论，且不要假定握手后第一帧一定是 `EnterGame` 应答。
- 工程自己维护驻留表时（例如 game-demo），告知读档装载的 Player 副本不经驻留表，握手后不进入就断开的已有玩家会留在内存直到进程重启；game-demo 的 `EnterGame` / `EnterCreate` 返 `player_elsewhere` 而告知推 `login_elsewhere`，客户端两个都要认，对外前也要替换它的 `demo` 渠道。
- `accountctl` 的 etcd/Redis 或 `-prefix` 指错部署可能仍正常返回；优先用同一份 `-config`，登记后用 `list-servers`、Portal 实际清单和握手交叉核对；自带子命令不含合服和换服的人工兜底，需要时自行登记。没有运行 Nest 的业务服务（例如 `-template lobby`）装不了本模块，也就没有 `accountctl`。
- `internal/access/player/tcp/auth.go` 或 `services/account/collaborators.go` 被改过，或已有 `cmd/accountctl/main.go` 时，安装会被拒绝。
- 区服入口是 Game 自报；owner 用于代次隔离而非鉴权，不向玩家开放内部总线。动态地址的新鲜度以租约为界（缺省 30 秒），统计失败不应摘掉这段期限内的地址。
- 独立 Gate 部署只在单机真实进程验证过，跨机部署和非 `game` 命名的业务服务上线前需要自行演练。
