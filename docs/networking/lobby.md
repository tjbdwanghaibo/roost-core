# 大厅服 lobby

lobby 是开房间联机的大厅服。这种玩法里房主的客户端就是 host，服务器不跑玩法，只负责让玩家找到房间、连到同一个 relay 转发服。要接入开房间联机、写客户端调用大厅，或者排查房间为什么列不出、进不去时读这篇。

代码在三个包里：

| 包 | 内容 |
|---|---|
| `service/lobby` | 业务与 HTTP 接口 |
| `wiring/lobby` | Mod 与 Server |
| `service/relay/token` | relay 令牌：lobby 签发，relay 校验 |

转发一侧见 [RELAY](relay.md)，三份客户端 SDK 见 [client/README](../../client/README.md)。

## 最短用法

只开房间、不带 game 服务的新工程：

```sh
roost project new party -module example.com/party -template lobby   # account、lobby、relay 和独立的 rank
cd party
roost module add portal                  # 客户端登录、拿 gt2 的 HTTP 入口
```

已有工程用 `roost add lobby` 和 `roost add relay` 添加大厅与转发。旧工程只运行 `roost project sync` 不会自动启用排行榜；要升级，在工程根运行 `roost add lobby`（自定义大厅名时用 `roost add lobby <大厅服务名>`）。它为大厅声明出站 Rank 依赖，复用或新增独立 Rank；部署时也要启动这个 Rank 进程。单独添加 Relay 不引入排行榜。

客户端的调用顺序：

1. `POST /portal/login`，带上 `game`，拿到游戏账号 token（gt2）。
2. 带 `Authorization: Bearer <gt2>` 调 `POST /rooms` 建房，或者 `POST /rooms/{id}/join` 加入。答复里有 `relay_addr` 和 relay 令牌 `token`。
3. 用这个令牌连 `relay_addr`。

## 1. 职责与边界

lobby 只做三件事：

- 让玩家找到房间：建房、列房。
- 把玩家连到同一个 relay 实例：给地址，签 relay 令牌。
- 跟着 relay 的报告维护房间目录：人数、房主、关房。

lobby 不做玩法校验，只看人数、密码和房主身份。玩法逻辑只在房主客户端。

进程无状态，可以多开。房间目录在 Redis，每条记录带 TTL。房间的寿命只由 relay 的报告续，见 §4 的“过期”。

一个 lobby 服务可以服务多个游戏，在 `lobby.games` 里列出。房间按 `game` 隔开，`mode` 是列表用的标签。给玩法配了交付规则或房间时钟时，`mode` 还决定房间用哪条规则，见 §2.3 和 §2.4。

## 2. HTTP 接口

请求和答复全部是 JSON。除 OPTIONS 预检外，每个请求都要带 `Authorization: Bearer gt2...`，这是 account 签发的游戏账号 token。请求里的 `game` 必须在 `lobby.games` 里，而且等于 token 里的游戏。

| 接口 | 请求 | 答复 |
|---|---|---|
| `POST /rooms` | `{game, mode, max_members?, name?, password?, attrs?, transport?, delivery?, frame_policy?}` | `{room, relay_addr, token, expires_at}`，调用者是房主 |
| `GET /rooms?game=&mode=&limit=` | `limit` 缺省 50，上限 100 | `{rooms: [room]}` |
| `POST /rooms/{id}/join` | `{game, password?, transport?, delivery?, frame_policy?}` | `{room, relay_addr, token, expires_at}` |
| `POST /rooms/{id}/leave` | `{game}` | `{room}` |
| `POST /rooms/{id}/state` | `{game, state?, attrs?}`，只有当前房主能调 | `{room}` |

交付策略房间（§2.3）建房和加入的答复还带 `delivery`、`incarnation`、`generation` 三个字段。带房间时钟的房间（§2.4）还带 `frame_policy`、`frame_hz`、`frame_digest`。

字段：

| 字段 | 说明 |
|---|---|
| `room` | `{id, game, mode, name, max_members, members, has_password, state, host, host_epoch, attrs, created_at_unix}`；交付策略房间多一个 `delivery`，房间时钟房间多一个 `frame_policy` |
| `state` | `open`（可加入）或 `started`（已开始） |
| `password` | 至多 64 字节。lobby 只存哈希，不回给客户端 |
| `max_members` | 含房主。不写时取 `lobby.games.<game>.max_members`，也不能超过它 |
| `attrs` | 自定义属性，不超过 1KB。lobby 不解析，原样存、原样给 |
| `mode`、游戏名 | 只许字母、数字、`_`、`-`，1～64 个字符，因为它们会进 Redis 索引键 |
| `name` | 至多 64 个字符 |
| `transport` | `tcp`（缺省）或 `ws` |
| `relay_addr` | 按 `transport` 返回：tcp 是 `host:port`，ws 是完整的 `ws://` 或 `wss://` URL |
| `token` | relay 令牌 |
| `expires_at` | relay 令牌的过期时刻，Unix 秒 |
| `short_header` | 可选。普通房所选 Relay 实例支持定向短头时为 `true`；交付策略房间和房间时钟房间不给。它只是发起协商的提示，不是切换命令；旧房或能力无法复核时省略，[客户端仍须等本连接 Accept](relay-routing-modes.md)。 |
| `delivery` | 请求里：客户端声明自己按哪种交付能力连 relay，不写、`session` 或 `recoverable`，必须和服务端给这个玩法定的一致。答复里：房间的交付能力，普通房没有这个字段 |
| `incarnation` | 房间实例的随机标识，建房时生成，之后不变。只有交付策略房间有 |
| `generation` | relay 接管代次，十进制字符串。建房时是 `"1"`，房间每换一次 relay 加 1。只有交付策略房间有 |
| `frame_policy` | 请求里：客户端声明这个玩法的房间时钟策略名，没配时不写，必须和服务端给这个玩法定的一致。答复里：房间建房时定下的策略名，没有房间时钟的房间没有这个字段 |
| `frame_hz` | 房间时钟的频率，30 或 60。建房时从所选 relay 的广播里取，之后不变 |
| `frame_digest` | 这条策略在所选 relay 上的规则摘要，64 个小写十六进制字符。建房时定下，之后 join 签出的令牌都绑定它 |

列表只列同时满足下面几条的房间：

- 同 game、同 mode；
- 可加入，未满；
- 未关闭，未过期；
- relay 已经报告过，也就是房主已经连上了 relay。

新建的房间排在前面。

出错时答 `{error, message}`：

| 状态 | error | 情形 |
|---|---|---|
| 400 | `bad_request` | 参数不合法 |
| 401 | `unauthorized` | 没带 token；token 无效、过期；token 的游戏与请求不符；账号不在或被封 |
| 403 | `game_not_served` / `not_host` / `wrong_password` / `kicked` | 游戏不在 `lobby.games` 里；不是房主；密码不对；被房主踢出过这个房间（`ErrKicked`） |
| 404 | `room_not_found` | 房间不存在、已过期、已关闭，或属于别的游戏 |
| 409 | `room_full` / `room_started` / `transport_unavailable` | 满员；已开始；房间所在的 relay 没有这种接入方式 |
| 409 | `delivery_mismatch` / `leave_pending` / `recovery_only` | 请求里的 `delivery` 和这个玩法或这个房间的不一致；这个账号上一次离开还在等 relay 确认；可接管房正在等原席位恢复，别的人暂时进不来。见 §2.3 |
| 409 | `frame_policy_mismatch` | 请求里的 `frame_policy` 和这个玩法或这个房间的不一致。见 §2.4 |
| 413 | `too_large` | 请求体超过 16KiB |
| 503 | `no_relay` / `unavailable` | 没有可用的 relay，或者会话房所在的 relay 这一次没查到（见 §4 的“会话房的 relay 查不到时”）；Redis、account、etcd 不可达，细节只进日志。两种都可以稍后重试 |

### 2.1 加入、离开与房主

#### 重复加入与断线重连

已经在房间里的人再调 join 是幂等的，房主也一样。这时 lobby 不再查密码、人数和“已开始”，也不算新人，满员也放行。席位预留期重新计算，并重新签一张令牌。断线重连就走这条路。

#### 席位

join、relay 报告和 relay 验权都按同一条规则 `Room.holdsSeat` 判断谁占着**席位**。

占席位的有三种人：relay 报告在线的人、房主本人、预留期内的人。

**预留期**是给签了令牌、还没连上 relay 的人留的，长度是 relay 令牌寿命再加 15s。过了预留期还没连上，就让出席位。

房间没开局时（`open`，包括从 `started` 改回 `open`），不在线又过了预留期的人让出席位。

房间已开始（`started`）后，规则不同：

- relay 报告过连上的人（记录里的 `connected`）掉线后，席位一直留着，预留过期也不让出。直到他主动离开、被踢或房间关闭，席位才空出来。
- 他再 join 就是回到原座：不受“已开始”限制，不算新人，签新令牌，relay 验权也会通过。
- 掉线后不回来的人会一直占着位子，要房主踢掉才空出来。
- 开局那一刻还在预留期、从没连上 relay 的人不算掉线成员。他按没开局的规则处理，预留过期就让出席位。之后再 join 算新人，答 `room_started`。这样做是因为 relay 上没有他的座位，房主踢不到他，留着就永远空不出来。
- 新账号 join 照旧答 `room_started`。

#### 离开

| 情形 | 结果 |
|---|---|
| 成员经 lobby 离开 | 立即让出席位，并经 NATS 让 relay 断开他（§5.2 的 `leave` 命令） |
| 成员在 relay 上发 `leave` 控制帧 | relay 报 `room.member_left`，原因 `left`。lobby 清掉他的 `connected`，席位按没开局的规则让出，已开始的房间也不留 |
| 房主离开 | 目录里的房主先不变，由 relay 换 host，新房主经 `room.host_changed` 报告回来。lobby 同时清掉他的 `connected`。换完 host 后他不再是房主，席位按没开局的规则让出，已开始的房间也不给主动离开的人留座 |
| 房主离开，而房间还没被 relay 报告过（房主从没连上） | 立即关房 |
| 不在房间里的人调 leave | 空操作 |
| 房间已关闭或过了寿命 | 按 §4 的“过期”答 `room_not_found`，不复活、不续命房间 |

最常见的 `room_not_found` 是房间里最后一个人离开：SDK 先在 relay 上发 `Leave` 帧，relay 随即关房并报 `room.closed`，lobby 的 leave 晚到一步。三份 SDK 的高层离开把这个答复当离开成功，因为房间已经不在，人自然也不在里面：

| SDK | 高层离开 | “房间已不在”标志 |
|---|---|---|
| Go | `Client.Leave` | `LeaveResult.RoomGone` |
| C# | `LeaveAsync` | `RelayLeaveResult.RoomGone` |
| TS | `leave()` | `roomGone` |

房间已不在时标志为 true，正常离开为 false，调用方能分清两者。只调 lobby 接口（`LobbyClient` 的 leave）的仍然拿到 `room_not_found`。

#### 在途报告不会撤销离开

离开的人会记进房间记录的 `leaving` 名单，直到 relay 报他的 `room.member_left`（任何原因），或者他重新 join。

在这之前，relay 在他离开前发出、晚到 lobby 的在线名单不会把他补回目录，也不会把留在目录里的房主重新记成连上过。如果新的报告里他仍在线，lobby 会再发一次 `leave` 命令。

#### 被踢

房主在 relay 上踢人后，relay 报 `room.member_left`，原因 `kicked`。lobby 把账号记进房间记录的被踢名单 `kicked`，让出他的席位。名单随房间记录一起过期。

之后这个账号 join 答 `kicked`，relay 的验权也拒绝他（§5.2），手里没过期的令牌也用不了。

lobby 的名单是权威。relay 本地也记一份，房间存续期间有效：同一个 relay 上被踢的人再连，直接收到 `Closed{kicked}`。relay 重启后房间本身就没了（见 §5.2 验权的“重启即丢房”），旧令牌连进来是 `Closed{room_not_found}`。

#### 令牌角色

令牌里的角色按 Redis 里的当前房主填：房主拿 `host`，其他人拿 `member`。

lobby 与 relay 短暂不一致时以 relay 为准：房间建好以后，relay 不信令牌里的角色。

### 2.2 CORS

`lobby.cors_origins` 列出允许跨域调用的游戏页面 Origin，`"*"` 表示任何 Origin。

写法与 `portal.cors_origins` 相同，由 `httpserver.CheckCORSOrigins` 检查：

- 格式是 `scheme://host[:port]`；
- 主机名小写；
- 不带路径、结尾 `/` 和默认端口；
- 端口不带前导零；
- 数字主机写成浏览器序列化后的样子：IPv4 用点分十进制，IPv6 用压缩写法。

浏览器永远发不出的写法在读配置时就会被拒绝，报错里给出该写的值。

凭证放在 `Authorization` 头里，不用 cookie，所以放开 Origin 不会让别的站点借用玩家的登录。

| Origin | 答复 |
|---|---|
| 在列表里 | 带 `Access-Control-Allow-Origin: <Origin>`；预检答 204，允许 `GET, POST`，允许的请求头是 `Authorization, Content-Type` |
| 不在列表里 | 没有 CORS 头；预检答 403 |

### 2.3 交付策略房间

游戏或其中某个玩法可以要求房间带**交付策略**：relay 按登记的消息规则给每个席位记账和补发，不只是转发。消息语义见 [Relay 消息交付设计](relay-delivery.md)，三端的接法见[玩法接入](relay-delivery-examples.md)。这一节只讲大厅一侧。

要不要策略、用哪一种，由服务端的 `lobby.games` 决定（§6）。客户端不能选，也不能降级，只在建房和 join 时用 `delivery` 声明自己按哪种能力连接：

| 这个玩法的规则 | 请求里的 `delivery` |
|---|---|
| 没配，或配成 `legacy` | 不写 |
| `session` | `session` |
| `recoverable` | `recoverable` |

不一致就答 `delivery_mismatch`。建房时比的是配置里这个玩法的规则，join 时比的是房间建房时定下的规则。找玩法的规则时不分 `mode` 的大小写，见 §6。

#### 建房

lobby 只在广播了这种能力和这条策略的 relay 里选（§5.1），并记下这个 relay 广播的策略摘要。之后改 `lobby.games` 只影响新建的房间，已经开的房间继续用建房时的规则。

答复里多出 `delivery`、`incarnation`、`generation`，令牌是 `rt2` 格式（§5.3）。

#### 两种房间

| | 会话房 `session` | 可接管房 `recoverable` |
|---|---|---|
| relay 进程退出 | 房间结束 | 原席位再 join 时换到另一个 relay 进程续局 |
| 目录寿命 | 最后一条被接受的报告之后 `room_ttl`，和普通房一样 | 最后一条被接受的报告之后 `room_ttl` 加 `recovery_window` |
| relay 需要 | 登记了这条策略 | 登记了这条策略，并配了持久存储 `relay.delivery_bucket` |

会话房找不到 relay 时怎样答复，见 §4 的“会话房的 relay 查不到时”。

#### 可接管房换 relay

原 relay 进程的广播消失、换了 `boot_id`，或者它报告自己失去了这个房间的写权之后，下一次 join 会触发接管：

- 只有原来的席位能触发：房主，或者 relay 报告过连上的成员，而且没有在等离开确认。别的人答 `recovery_only`，拿过令牌但从没连上的人也算别的人。
- lobby 在别的 relay 进程里选一个广播了同一条策略、摘要也相同的。同名实例重启后的新进程也可以。
- 选中后 `generation` 加 1，签新令牌。房间号和 `incarnation` 不变。旧进程即使还活着，它的报告和验权也不再被接受。
- 没有合适的 relay 答 `no_relay`。
- 接管和反复 join 都不延长目录寿命，过了寿命答 `room_not_found`。

心跳已经过期但还在恢复窗口里的房间，以及接管后新 relay 还没报告过的房间，同样只放原席位进来。

#### 离开

交付策略房间里，经 lobby 离开的人要等 relay 确认已经撤掉他的读取权，席位才算让出。确认之前：

- 他的席位仍然计入人数；
- 他再 join 答 `leave_pending`；
- 他是房主的话，改房间状态答 `not_host`。

只要还有没确认的离开，relay 的每条新报告到达时 lobby 都会重发最早的那条 `leave` 命令。客户端重试 leave 也会重发。

### 2.4 房间时钟（FC1）

某个玩法可以要求 relay 以 30 或 60 Hz 给离散输入封帧。机制、线上格式和客户端接法见[可选的 Relay 房间时钟 FC1](relay-optional-frame-sync.md)，这一节只讲大厅一侧。

要不要房间时钟，由服务端的 `lobby.games.<游戏>.modes.<玩法>.frame_policy` 决定（§6）。只能按玩法开，游戏级没有这一项。它能和普通房、会话房（`session`）组合，不能和可接管房（`recoverable`）组合，写了加载配置时就报错。

客户端建房和 join 都要用 `frame_policy` 声明同一个策略名；会话组合还要同时带 `delivery: session`。不一致答 `frame_policy_mismatch`。建房时比的是配置里这个玩法的值，join 时比的是房间建房时定下的值。lobby 先比 `frame_policy`，再比 `delivery`。

建房：

- lobby 只在广播了这条策略的 relay 里选：广播带 `boot_id`，策略的频率是 30 或 60，摘要格式正确。会话组合还要求这个 relay 在 `frame_session_pairs` 里声明这条帧策略和这条交付策略兼容。
- 没有合适的 relay 答 `no_relay`。
- 选中后，策略名、频率和摘要记进房间记录，答复和令牌都带上它们。之后改 relay 配置只影响新房间。

join 和 relay 的报告、验权都按会话房的规则核对原 relay 进程：实例名、`boot_id`、这条策略的频率和摘要都要对上。原 relay 这一次没查到答 `no_relay`，同名实例换了 `boot_id` 答 `room_not_found`，见 §4 的“会话房的 relay 查不到时”。带房间时钟的普通房也不换 relay。

## 3. 鉴权

lobby 不持有 account 的密钥，也不自己验签。流程是：

1. 收到请求后，把 token 交给 account 的 `ValidateGameToken` RPC。
2. 用返回的 `GameAccount` 调 `RequireGame(请求的 game)` 核对游戏。
3. `wiring/lobby.AccountTokens` 转换结果：`session_invalid`、`identity_denied`、`account_missing`、`game_invalid` 都答 401；其他错误（比如 account 不可达）答 503。

`service/lobby.GameTokenValidator` 是 lobby 里的最小接口。单测用模拟实现；自带账号体系的工程也可以通过 `lobby.NewMod(validator)` 注入自己的实现。

### 账号号按游戏区分

一套 account 可以服务多个游戏，同一个人在每个游戏里是不同的账号号。lobby 拿到的、写进房间记录和 relay 令牌的、relay 交给房主的，都是 token 所属游戏的账号号。别的游戏的账号号，以及“是同一个人”这层关联，都不会离开 account。

lobby 不用为此分游戏处理，房间本来就按游戏隔开。

### 吊销

gt2 的格式是 `gt2.<过期秒>.<游戏>.<账号>.<代数>.<签名>`。account 校验时会重读账号与身份（为了看封号），同时把 token 里的代数与身份记录上的当前值比较。

代数在身份级，这个人的各个游戏共用。account 的 `RevokeGameTokens(账号)` 把代数加一，这个人所有游戏的 token 一起失效：之前签发的 token 一律答 `session_invalid`（401），之后签发的照常可用。

触发吊销的入口：

- 运维命令 `accountctl revoke-game-tokens -account <账号号>`，属于 login 模块；
- 需要当场吊销的一方经总线调用；
- 改密码之后的下一次登录：渠道验证器在 `Verified.CredentialVersion` 里返回凭证版本，account 在任何一个游戏登录时发现它与身份上存的不同，就自动把代数加一。

lobby 只拿校验结果，接口不变。吊销只拦以后的大厅调用（建房、列房、加入、离开、改状态）。已经发出的 relay 令牌和已经连上的 relay 连接不受影响，也不能单张吊销。

封号也在身份级：被封答 `identity_denied`，这个人的所有游戏一起受影响。

### 3.1 客户端怎样拿到 gt2

gt2 由 account 签发（`IssueGameToken`），寿命是 `account.games.<游戏>.token_ttl`。account 只在内部总线上，客户端经 **portal 模块**的 HTTP 入口拿 token。这个入口挂在托管 account 的进程上，地址是 `web.addr`。

| 接口 | 作用 |
|---|---|
| `POST /portal/login {channel, open_id, credential, game}` | 渠道登录到 `game` 这个游戏的账号，答复里同时有 `game_token`（gt2）和 `game_token_expires_at`。`game` 必须在 `account.games` 里（`roost add lobby` 会写入），否则整个请求答 `560120`。不带 `game` 时登录到 `account.default_game`（只有一个游戏时就是它），只给账号票据 |
| `POST /portal/game-token {account_ticket, game}` | 刷新：只给票据自己的游戏重签。别的游戏答 `560120`。要玩另一个游戏，带那个游戏重新登录 |

拿到 gt2 后，每个大厅请求都带 `Authorization: Bearer <gt2>`。过期了就重新登录，或者凭新的账号票据再换一张。

#### 安装 portal

| 工程 | 命令 |
|---|---|
| 不带 game 的开房间工程（`roost project new <名> -template lobby`；独立的 rank 不承担登录） | `roost module add portal` |
| 有 game 的工程 | `roost module add login portal`。login 管握手，portal 管入口 |

两种装法都会连带装上 `account_auth`。它是 account 的登录协作者，提供开发登录 `login.dev_token`、渠道入口 `login_channels.go` 和玩家号计数器。托管 account 的服务没有 web Mod 时，安装会补上一个，开发端口是 8080 加 account 的端口块号。

`account_auth` 和 `portal` 都不需要业务服务。不带 game 的工程里没有区服：`/portal/servers` 的区服清单为空，`/portal/enter` 答 account 的 `560104`。

开发登录：在 `configs/service/config.account.yaml` 写 `login.dev_token: dev-…`，客户端用渠道 `dev`、凭据填这个值登录。

生成器只出框架骨架，`-template lobby` 不预装这两个模块。没装时 `services/account/collaborators.go` 是拒绝一切的桩，`roost project doctor` 的 `collaborators:account` 报 FAIL，并给出安装命令。

## 4. 房间目录（Redis）

| 键 | 内容 |
|---|---|
| `<key_prefix>:room:<id>` | 房间记录（versionstore 信封 + JSON），PX = `lobby.room_ttl`，每次写入重置；房间本身的寿命是记录里的 `alive_until_unix_ms`。可接管房的键保留到记录里的 `recovery_until_unix_ms` |
| `<key_prefix>:rooms:<game>:<mode>` | 可列出房间的索引（ZSET，分数是负的建房秒），与记录在同一个脚本里增删 |

### 写入

每次修改都走 versionstore 的 compare-and-set。加入、离开、改状态、relay 报告之间没有“读、判断、写”的窗口。

### Redis Cluster

记录与索引在同一个脚本里改，所以 `key_prefix` 要带 hash tag，例如 `roost:{party}:lobby`。

### 过期

relay 不再报告时（崩溃或房间关闭），房间在最后一条报告之后 `room_ttl` 内消失：列表里看不到，join、leave、改状态答 `room_not_found`，验权也答 `room_not_found`。

只有 relay 的报告给房间续命。建房和每一条被接受的报告会把 `alive_until_unix_ms` 设为此刻加 `room_ttl`。join（包括断线重连的幂等 join）、leave、改状态也会写记录、重置键的 PX，但不改寿命。过了寿命的记录等键自己过期。这样设计是因为 relay 崩溃后，客户端会按 SDK 的重连策略反复 join；如果 join 也续命，房间会一直留在目录里、一直列在大厅里，直到客户端放弃重连。

寿命按处理请求的那个 lobby 的系统时间比较。多个 lobby 实例之间的时钟差会直接算进寿命。

迟到的报告不会让过期的房间复活：Update 遇到不存在的房间直接返回。

可接管房（§2.3）多一段恢复窗口。过了 `room_ttl` 没有报告，房间就不再出现在列表里，但记录还留着，原席位可以 join 触发接管。恢复期限是最后一条被接受的报告之后 `room_ttl` 加 `recovery_window`，过了才答 `room_not_found`。

房间号是 64 位随机数，从不复用。所以列表读到记录已经不在的索引项时，直接删掉它。

### 会话房的 relay 查不到时

会话房（`delivery: session`）固定在建房时的那个 relay 进程上，不换 relay。join 时 lobby 在 etcd 里找这个进程的广播，实例名和 `boot_id` 都要对上。

找不到时，lobby 先照常核对调用者：被踢、密码不对、满员、已开始的答复和平时一样，这样的请求不会改动房间。核对通过后分两种情况：

| 发现结果 | 答复 | 房间 |
|---|---|---|
| 这个实例名没有广播 | 503 `no_relay` | 不变。广播回来后原席位照常 join，房间号、`incarnation`、`generation` 都不变 |
| 同一个实例名在用另一个 `boot_id` 广播 | 404 `room_not_found` | 标成已关闭，之后同名 relay 怎样广播都不复活 |

第一种情况可能只是 etcd 租约抖动，对局还在原进程上，所以只让这一次请求重试。`boot_id` 每个进程固定，续租时不换；它变了就说明原进程已经退出，房间随进程结束。

进程没了、也没有同名实例起来时，房间按上面“过期”的规则结束：广播不在期间 relay 的报告不被接受，最后一条被接受的报告之后 `room_ttl` 内房间消失。relay 正常停机会报 `room.closed`，房间立即关闭。

### 关闭的房间

关闭的房间会标成已关闭并撤出索引，记录等 TTL 到期。

## 5. 与 relay 的契约

### 5.1 Relay 实例发现（etcd）与房间负载（Redis）

| 项 | 约定 |
|---|---|
| 键 | `<lobby.relay_registry_prefix><instance>`，例如 `/party/relays/relay-1` |
| 值 | JSON，例如 `{"instance":"relay-1","tcp_addr":"10.0.0.5:7100","ws_addr":"wss://relay1.example.com/relay"}` |

relay 写这个键时要遵守：

- 键挂在 relay 进程的租约上，进程没了，键随之消失。
- `instance` 等于键的最后一段，只许字母、数字、`_`、`-`，1～64 个字符。它也是 relay 令牌里的实例名和命令主题的最后一段。
- 没开哪种接入，就不写对应的地址字段。
- 不在 etcd 写 `rooms`；即使旧广告带有这个字段，Lobby 也不会用它选址。

按 relay 开了哪些能力，广播里还会有下面这些字段：

| 字段 | 什么时候写 | 说明 |
|---|---|---|
| `boot_id` | 开了短头、交付策略或房间时钟任一项 | 进程每次启动随机生成，续租时不换。lobby 用它区分“同一个进程”和“同名的新进程” |
| `short_header` | `relay.short_header: true` | 为 `true` 且带 `boot_id` 时，普通房的票据才会带 `short_header` 提示 |
| `delivery_profiles` | 登记了交付策略 | 这个实例支持的交付能力：`session`，配了持久存储的还有 `recoverable` |
| `delivery_policies` | 登记了交付策略 | 策略名到规则摘要的表。摘要是这条策略实际生效的消息规则表的 SHA-256，64 个小写十六进制字符 |
| `frame_policies` | 登记了房间时钟策略 | 策略名到 `{hz, digest}` 的表，`digest` 是这条策略规范化后的 SHA-256。消息号白名单不进 etcd |
| `frame_session_pairs` | 同时登记了房间时钟和交付策略 | 帧策略名到可以与它组合的交付策略名列表。只有输入消息号和交付策略的消息号不重叠、且没有 `latest` 的帧策略才会出现 |
| `managed_boot` | `relay.managed_rooms: true` | 托管房（§7）只分给带这个字段的实例。值是本进程的启动标识，lobby 发 `end_managed` 时带上它，只有同一个进程会回执 |

建房从持有 etcd 租约、符合所请求传输与交付能力的实例中选择：优先有 Redis 样本的，取房间数最少者；同数或全未知时按实例名字典序。缺样本不撤销地址，也不降低协议要求。etcd 读错不能用 Redis 反查实例。如果 Redis 房间目录本身无法写入，建房仍会失败。

Relay 和 Lobby 须使用同一 Redis 数据库或 Cluster，以及同一 Relay 发现前缀。样本键为 `roost:relay-load:v1:{<发现前缀的无填充 URL-safe Base64>}:<instance>:<etcd lease ID（十进制）>`。Relay 每秒写一次绝对房间数并刷新 3 秒的样本 TTL；它与 etcd 的 `relay.registry_ttl` 独立。同名实例换租约就换键；旧样本未到期也不计入新实例。它与 Lobby 按房号存的房间记录不是同一份数据。

坏条目会被跳过并记日志：解不开的、实例名与键不符的、实例名不合写法的。

### 5.2 房间事件与命令（NATS）

`<subject>` 是 `lobby.subject`，relay 侧配置同一个值。

| 方向 | 主题 | 消息 |
|---|---|---|
| relay → lobby | `<subject>.events` | `RoomEvent`；lobby 用队列组 `lobby` 订阅，多个实例只有一个处理 |
| lobby → relay | `<subject>.relay.<instance>` | `RelayCommand`；relay 实例订阅自己名字的主题 |
| relay → lobby（request） | `<subject>.verify` | `RelayVerifyRequest` → `RelayVerifyReply`；lobby 用队列组 `lobby` 订阅，一个实例答复 |

一个 `subject` 对应一份房间目录，也就是一个 `key_prefix`。两个 lobby 服务共用 relay 时，必须共用 `key_prefix` 和 `subject`，各自只服务自己的游戏。

#### RoomEvent

```json
{"type":"room.heartbeat","room":"<id>","relay":"relay-1","seq":7,"online":["acc-1","acc-2"],"host":"acc-1","epoch":0,"account":"","reason":""}
```

| type | 什么时候发 |
|---|---|
| `room.heartbeat` | 定时发。间隔要明显短于 `lobby.room_ttl`，推荐 `room_ttl/3` |
| `room.member_joined` / `room.member_left` | 成员进出时立即发，`account` 是进出的人 |
| `room.host_changed` | 换 host 完成时立即发 |
| `room.closed` | 房间关闭时发 |

其他字段：

| 字段 | 说明 |
|---|---|
| `online`、`host`、`epoch` | 除 `room.closed` 外，每一条都带全量快照。`online` 是此刻连着的账号（含房主），`host`、`epoch` 是 relay 的当前房主与 `host_epoch`。建房时的房主是 epoch 0，每换一次 host 加 1 |
| `seq` | 同一房间内由 relay 严格递增，从 1 开始 |
| `reason` | `member_left` / `closed` 的原因名。lobby 只认 `member_left` 上的 `kicked`（被踢）和 `left`（主动离开），其余原因（`disconnected`、`idle_timeout` 等）都按掉线处理 |
| `relay` | 必须等于房间记录里的实例，不等就整条忽略 |

`host` / `epoch` 是 relay 上最近一个已就绪的房主。relay 选新房主的过程中仍报旧房主和旧 epoch，新房主回了 host_ready 才发 `room.host_changed`，带新 epoch。

#### lobby 怎样处理 RoomEvent

房主：lobby 按 epoch 做 CAS，只接受更大的 epoch，与消息类型无关。心跳也带着 epoch，所以丢了一条 `host_changed`，下一次心跳会补上。之后 `/rooms/{id}/state` 只认新房主，令牌角色也跟着变。

在线名单：只认 `seq` 更大的报告。迟到的旧报告不改名单，只续命，并记下其中更新的成员事实（见下面的 `presence_seq`）。

被踢：`member_left` 带 `kicked` 时，账号记进被踢名单、让出席位，不看 `seq`，因为踢出是永久的事实，迟到也照记。之后 relay 的在线名单里再出现他，也不补回席位。

连上过与主动离开：记录里的 `connected` 按成员自己的事实序号收敛，这个序号存在记录的 `presence_seq` 里，新旧报告都要看。

- 报告里他在线，表示“在这个序号上连着”，记 `connected`。
- `member_left` 带 `left`，表示“在这个序号上主动离开”，清掉 `connected`。如果此时他已不占席位（按 §2.1），就立即让出。
- 两种事实都只认比这个成员已记下的 `presence_seq` 更新的。迟到的旧 `left` 不会清掉回座后又连上的人，迟到的旧在线也不会把主动离开的人记回去。
- 不在名单里（掉线）不算关于 `connected` 的事实。

这里不按全房的 `seq` 水位判断，因为 relay 的报告可以从不同 goroutine 并发发出、乱序到达。比如只剩房主在线的心跳（seq 3）先到，主动离开的 `left`（seq 2）后到，`left` 仍是这个成员最新的事实。如果按全房水位把它丢掉，已开局房间里主动离开的人会被当成掉线留座，还能再 join 回去。

新席位的起始序号：新席位的 `presence_seq` 从建席时的房间 `seq` 水位起算。`/join` 给新加入的人建预留时记下当时的水位，同一账号上一个席位被删后再 join 也一样。水位以内的旧报告说的是上一个席位，不能把还没连上 relay 的新预留记成连上过。新连接一定发生在签出令牌之后，relay 在房间锁内给快照占序号，含这条连接的报告 `seq` 必然更大，所以这个下界不会吞掉真正的连接。relay 名单补进来的席位，取那条报告的 `seq`。

重算席位：lobby 按最新名单重算席位。

- 在线的记为在线，清掉预留。
- 不在线的按 §2.1 的席位规则决定留不留。
- 名单里有、目录里没有的人补上，因为 relay 是“谁连着”的权威。
- 例外是 `leaving` 名单里的人（见 §2.1 的“在途报告不会撤销离开”）：不补回，不记 `connected`；如果仍在线，就再发一次 `leave` 命令。

离开的确认：`seq` 更大的 `member_left`（任何原因）清掉这个账号的 `leaving`。经 lobby 离开在 relay 上没有自己的序号，这条确认就是它的序号。还占着席位的人会被记成在这个 `seq` 上主动离开：清掉 `connected`，`presence_seq` 记为这个 `seq`。房主经 lobby 离开时席位不动，就属于这种情况。否则，如果他在 leave 命令到达 relay 之前自己掉线（原因 `disconnected`），离开前那条连接的旧在线报告晚到，会在 `leaving` 清掉后把他记回连上过，换完 host 后已开始的房间仍会给他留座。

续命与忽略：每一条被接受的报告都写一次记录，并给房间续命（见 §4 的“过期”）。房间已经不在（包括过了寿命）、已关闭，或者报告不是这个 relay 发的，都静默忽略。

#### 交付策略房间的附加字段

交付策略房间的 `RoomEvent`、`RelayCommand` 和验权请求都带上房间实例和写者的身份：

| 字段 | 出现在 | 说明 |
|---|---|---|
| `incarnation`、`generation`、`boot_id` | 三种消息 | 必须和房间记录里的实例标识、接管代次、relay 启动身份全部相符，否则报告被忽略、验权答 `wrong_relay`。普通房的消息不带这三个字段，带了也不认 |
| `delivery`、`policy` | 验权请求 | 必须和房间记录一致，否则答 `wrong_relay` |
| `leave_seq` | `RelayCommand`、`RoomEvent` | 命令里是这一笔离开的序号，同一房间从 1 递增。报告里是 relay 已经连续确认到第几笔。lobby 按这个水位让出席位。十进制字符串 |

`generation` 也是十进制字符串。

lobby 对这类房间的报告多做几件事：

- 每条报告都重新核对 relay 的广播还在，实例名、`boot_id`、策略摘要都没变。广播不在时报告被忽略，房间不续命。
- 只有 `seq` 更大的报告续命，`room.closed` 也只认 `seq` 更大的。
- `room.closed` 的原因是 `shutdown` 或 `route_lost` 时，可接管房不关闭，只记下这个写者已经失效，等原席位 join 触发接管。会话房照常关闭。

验权另有三条：在等离开确认的账号答 `not_member`；接管之后（`generation` 大于 1）`create` 为 true 的请求答 `room_not_found`，新 relay 只能加载已有的房间；广播的核对和 join 用同一个判据：这个实例名这一次完全没读到广播（可能只是 etcd 租约抖动，发请求的进程明明还在）答 `unavailable`，客户端重连时再验；同名实例在用另一个 `boot_id` 或对不上的策略摘要广播，答 `wrong_relay`。

#### RelayCommand

```json
{"type":"leave","room":"<id>","account":"<账号>"}
```

relay 收到后把这个账号移出房间，等同于他自己 leave；如果他是房主，relay 走换 host。

命令是尽力而为，发不出去只记日志，因为席位已经在目录里让出了。客户端调完 leave 也应该自己断开 relay 连接。单纯断开连接在已开始的房间里只算掉线，见 §2.1。

托管房（§7）另有一条结束命令，走 NATS request/reply，不是尽力而为：

```json
{"type":"end_managed","room":"m1-<64 个十六进制字符>-<结束秒>","account":"","boot_id":"<managed_boot>"}
```

`boot_id` 等于本进程广播的 `managed_boot` 时，relay 断开这一局的所有连接，把命令原样回到回信主题；对不上就不回。

#### 验权

relay 的每条连接在本地验签之后，都会发一条 request 到 `<subject>.verify`，包括重连和建房的第一条连接：

```json
{"room":"<id>","account":"<账号>","relay":"relay-1","create":false}
```

lobby 只读房间记录、不写，按下表的顺序核对，答复 `{"ok":true}` 或 `{"ok":false,"reason":"<原因>"}`：

| 原因 | 情形 |
|---|---|
| `room_not_found` | 房间不存在、已过期或已关闭 |
| `wrong_relay` | 房间不分在发请求的 relay 实例上 |
| `kicked` | 账号在被踢名单里 |
| `not_host` | `create` 为 true（relay 上还没有这个房间），账号却不是记录里的房主 |
| `room_not_found` | `create` 为 true，但房间已经被 relay 报告过（`relay_seq > 0`）。这说明 relay 在 `room_ttl` 内重启过，房间随旧进程丢了，**不会在新进程上重建**（重启即丢房）。目录随后在 `room_ttl` 内消失 |
| `not_member` | 账号不占席位：没 join，或已离开、席位已按 §2.1 让出 |
| `unavailable` | lobby 读 Redis 或发现出错，或扩展房所在 relay 的广播这一次没读到；relay 按 lobby 不可用处理，三个 SDK 对 `lobby_unavailable` 按退避重连 |
| `bad_request` | 请求解不开或缺字段 |

验权只核对能不能进房，不核对角色。换 host 之后目录里的房主可能比 relay 晚一步，角色以 relay 为准。

relay 一侧的处理，两种都会拒绝这条连接：

| lobby 的答复 | relay 关闭连接的原因 |
|---|---|
| 拒绝 | `Closed{lobby_rejected}` |
| `unavailable`、超时（`relay.admit_timeout`）、没有 lobby 订阅 | `Closed{lobby_unavailable}` |

代码：`service/lobby.VerifyRelayConnection` / `HandleRelayVerifyData`；`wiring/lobby.Server` 负责订阅，并把答复发到请求的回信主题。

### 5.3 relay 令牌

格式：

```text
rt1.<过期秒>.<relay 实例>.<房间号>.<账号>.<host|member>.<最大人数>.<签名>
```

- 实例、房间号、账号三段是 base64url。
- 签名是 HMAC-SHA256，带域前缀 `roost.relay.token\n`。
- 寿命是 `lobby.token_ttl`，缺省 30s。
- 最大人数是 lobby 给的房间人数上限，relay 以它为准。

交付策略房间的令牌是 `rt2`，在最大人数后面多四段，同样参与签名：

```text
rt2.<过期秒>.<relay 实例>.<房间号>.<账号>.<host|member>.<最大人数>.<session|recoverable>.<generation>.<incarnation>.<策略名>.<签名>
```

`generation` 是十进制数，`incarnation` 和策略名是 base64url。

`service/relay/token` 的接口：

| 接口 | 说明 |
|---|---|
| `Sign(key, Claims) (string, error)` | 签发 |
| `Verify(key, token, relay实例, now) (Claims, error)` | 校验。令牌里写的实例不是校验方自己就无效；各种无效一律返回 `ErrInvalid` |
| `KeyFromEnv(name)` | 从环境变量读密钥，至少 16 字节 |
| `Claims{Relay, Room, Account, Role, MaxMembers, ExpiresAt, Delivery, Generation, Incarnation, Policy}` | 令牌内容。后四项要么都有（签 `rt2`），要么都没有（签 `rt1`） |

## 6. 配置与装配

```yaml
lobby:
  listen: 0.0.0.0:8090                 # 缺省 127.0.0.1:8090
  key_prefix: roost:{party}:lobby       # 必填
  games:                                # 至少一个
    party:
      max_members: 8
      modes:                            # 可选：按玩法定交付规则和房间时钟
        ball: {delivery: session, policy: ball_v1}
        cards: {delivery: recoverable, policy: cards_v1, recovery_window: 10m}
        duel: {frame_policy: duel60}    # 房间时钟，策略在 relay.frame_policies 里登记
  room_ttl: 30s                         # 1s..10m
  token_ttl: 30s                        # relay 令牌寿命，1s..10m
  token_key_env: ROOST_RELAY_TOKEN_KEY  # 必填；与 relay.token_key_env 指向同一个变量
  relay_registry_prefix: /party/relays/ # 必填；与 relay 侧同一个值
  subject: roost.party.lobby            # 必填；与 relay 侧同一个值
  cors_origins: [https://play.example.com]
```

| 键 | 缺省 / 范围 | 说明 |
|---|---|---|
| `lobby.listen` | `127.0.0.1:8090` | HTTP 监听地址，对客户端开放 |
| `lobby.key_prefix` | 必填 | Redis 键前缀；Redis Cluster 上要带 hash tag |
| `lobby.games.<游戏>.max_members` | 必填，1..1024 | 这个游戏的房间人数上限，含房主。至少写一个游戏 |
| `lobby.games.<游戏>.delivery` | 不写 | 这个游戏的房间要求的交付能力：不写或 `legacy` 是普通房，`session` 是会话房，`recoverable` 是可接管房 |
| `lobby.games.<游戏>.policy` | 写了 `session` 或 `recoverable` 就必填 | relay 上登记的消息规则名，也就是 `relay.delivery_policies` 的键 |
| `lobby.games.<游戏>.recovery_window` | `5m`，上限 24h | 只用于 `recoverable`：最后一条被接受的报告过了 `room_ttl` 之后，目录再保留多久等原席位回来 |
| `lobby.games.<游戏>.modes.<玩法>` | 空 | 按玩法覆盖上面三项，写成 `{delivery, policy, recovery_window}`。整条覆盖，不继承游戏级的值；没列出的玩法用游戏级的规则 |
| `lobby.games.<游戏>.modes.<玩法>.frame_policy` | 不写 | 这个玩法要求的房间时钟策略名，也就是 `relay.frame_policies` 的键；不写就不用房间时钟。只能和不写、`legacy`、`session` 的 `delivery` 一起用，见 §2.4 |
| `lobby.room_ttl` | `30s`，1s..10m | 房间寿命，relay 的每条报告续一次 |
| `lobby.token_ttl` | `30s`，1s..10m | relay 令牌寿命 |
| `lobby.token_key_env` | 必填 | relay 令牌密钥所在的环境变量名，与 `relay.token_key_env` 指向同一个变量；值至少 16 字节 |
| `lobby.relay_registry_prefix` | 必填 | relay 在 etcd 里的键前缀，与 relay 侧同一个值 |
| `lobby.subject` | 必填 | 与 relay 之间的 NATS 主题前缀，与 relay 侧同一个值 |
| `lobby.cors_origins` | 空 | 允许跨域调用的 Origin，见 §2.2 |

交付规则在加载配置时检查，写错了进程起不来，`--check-config` 也查得出：

- `delivery` 只能是 `legacy`、`session`、`recoverable`；
- 没有 `delivery`（或 `legacy`）时不能写 `policy` 和 `recovery_window`；
- `recovery_window` 只能和 `recoverable` 一起写；
- `policy` 只许小写字母、数字、`_`、`-`，1～64 个字符，和 relay 登记策略名的写法相同；
- `frame_policy` 的写法同 `policy`，不能和 `recoverable` 一起写。

配置文件的键不分大小写，加载后一律是小写，值保持原样：

- 玩法名是键。`modes.Ball` 和 `modes.ball` 是同一条规则。lobby 按请求里 `mode` 的小写形式找规则，客户端传 `Ball` 还是 `ball` 用的都是它。房间列表仍然按 `mode` 的原样分开。
- 游戏名也是键。`games.Party` 加载后是 `party`，请求里的 `game` 要写 `party`。
- `policy` 是值。relay 那边策略名是键，只会是小写，所以这里写了大写永远对不上，加载时直接报错。

relay 一侧要在 `relay.delivery_policies` 里登记同名的策略，可接管房还要配 `relay.delivery_bucket`。配置样例见[玩法接入](relay-delivery-examples.md#用什么房间复测)。没有 relay 登记这条策略时，建房答 `no_relay`。

进程装配（`framework: lobby` 托管服务）：

- Mods：`redis`、`nats`、`etcd`、`account.NewClientMod()`、`lobby.NewMod(nil)`；带独立 Rank 的工程还在大厅装 `rank.NewClientMod()`，不装 Rank 的本地存储或服务端；
- Service：`lobby.NewServer()`。

各部分的职责：

| 部分 | 做什么 |
|---|---|
| Mod | 读配置，从环境变量读令牌密钥（没设或不足 16 字节都起不来），装配后登记 `*lobby.Lobby`，能力名 `service.lobby`。Mod 不起 goroutine |
| `Server.Serve` | 先订阅 `<subject>.events`，再绑定 `lobby.listen`，开始处理 HTTP |
| `Server.Shutdown` | 先退订，再停 HTTP，并在停机预算内等在途请求结束 |

HTTP 的超时用 `httpserver` 的缺省值：读请求头 5s，读请求 15s，写响应 15s，空闲 60s。

### 6.1 在大厅业务里访问独立排行榜

玩家登录后仍通过 Lobby / Relay 开房联机，不直连 Rank。排行榜走另一条路径：**大厅业务 → Rank 客户端 → 内部 NATS RPC → 独立 Rank 进程 → Redis**。榜单键前缀由 Rank 所有；Lobby 不直接访问榜单 Redis，不注册 Rank 应答器。Rank 不属于 `account.services`，不要为它开玩家端口或加 `/rank` 路由。没有排行操作时，建房、进房和转发不等待 Rank。

要在生成工程里写排行逻辑，可以运行 `roost add mod manager -service lobby`，在项目自有的 `services/lobby/managers.go` 登记业务 Manager。其 `Start` 从本进程取客户端并保存；获取客户端本身不发请求，也不代表远端已经就绪：

```go
// app 来自 framework/app，rank 来自 service/rank。
func (m *SeasonBoard) Start(r *app.Registry) error {
    client, ok := app.Lookup[rank.Rank](r, rank.CapabilityName)
    if !ok || client == nil { return fmt.Errorf("大厅未装配 Rank 客户端") }
    m.rank = client // SeasonBoard.rank 的类型为 rank.Rank
    return nil
}
```

例如，项目已有**可信结算记录**时，才能用其中的玩家 ID 和分数更新榜单。下例做的是「本赛季个人最高分」，不是每次都加分；榜名由服务端固定，`ownerID` 是项目校验过的非零 `int64` 玩家标识，不是 Relay 槽位。

```go
func (m *SeasonBoard) recordBest(ctx context.Context, season, ownerID, points int64, settlementID string) (rank.Entry, error) {
    board := rank.Board{ID: "party_best", Scope: rank.ScopeGlobal, Season: season}
    return m.rank.Submit(ctx, board, rank.Score{OwnerID: ownerID, Value: points},
        rank.UpdateMax, settlementID)
}
```

`recordBest` 成功时，`entry.Rank` 就是本次提交后的名次；之后可用 `m.rank.Rank(ctx, board, ownerID)` 重查。超时不能当作提交失败或成功的凭据，重试沿用同一结算 ID。

`room.closed` 表示房间关了，不包含比分；房主也是玩家，转发成功不等于服务端承认比分。没有可信来源就不写榜。若改用累加榜 `UpdateAdd`，重试要沿用该笔结算的稳定 ID；Rank 只记有限个近期 ID，跨此窗口的重放须由业务结算账本防重。榜单不可用只处理本次排行操作，不回滚房间生命周期。游戏消息的合并、定向发送与事件保留见 [Relay 游戏层发送准则](relay.md#4b-游戏层发送准则)。

## 7. 托管房：可信服务开的固定名单房间

托管房是可信的服务端（下面叫 Game，比如匹配完成后开局的服务）替一局玩家在 relay 上开的房间。名单、初始房主和结束时刻都由 Game 定，玩家不经 `/rooms` 建房或 join。房间开出来后，转发、换 host、踢人和普通房一样。

### 谁能开

只有 Go 入口，故意没有 HTTP 路由，不要给它加玩家接口。

Game 和 lobby 装在同一个进程里，用 `app.Lookup[*lobby.Lobby](r, lobby.CapabilityName)`（`wiring/lobby`）取到 `*Lobby`，调它 `Service` 上的三个方法：

| 方法 | 作用 |
|---|---|
| `OpenManaged(ctx, spec)` | 占下目录、选 relay。不替房主登录；房主的第一条真实连接到了 relay 才建房 |
| `ManagedTicket(ctx, spec, account)` | 给名单里的一个账号签 relay 令牌。`account` 要取自 Game 已认证的会话，不能转传客户端提交的值 |
| `EndManaged(ctx, spec)` | 结束这一局，等原 relay 回执才算成功 |

三个方法都传同一份 `ManagedSpec`，它应该来自 Game 持久化的开局记录：

| 字段 | 说明 |
|---|---|
| `ID` | 计划 ID，非空 UTF-8，一局一个。lobby 只用它的 SHA-256 做房间号 |
| `Game`、`Mode` | 写法同 §2 的游戏名和 `mode`，`Game` 要在 `lobby.games` 里 |
| `Host` | 初始房主，必须在名单里 |
| `Accounts` | 全部账号，含房主。1 到 1024 个、不重复、不多于 `lobby.games.<游戏>.max_members`；顺序无关 |
| `UntilUnix` | 绝对结束时刻，Unix 秒 |
| `Transport` | `tcp`（缺省）或 `ws` |

同一个 ID 用同一份规格重试是幂等的，不会重选 relay。同一个 ID 换了任何一项，三个方法都返回 `ErrManagedConflict`。

### 开关

- relay 一侧配 `relay.managed_rooms: true`（缺省关闭），广播里才有 `managed_boot`（§5.1）。没有这样的 relay 时，`OpenManaged` 返回 `ErrNoRelay`。
- lobby 一侧没有开关，但要跑 `lobby.NewServer()`（报告与验权订阅），命令通道要支持 NATS request/reply。标准装配满足这两条。

### 名单与绝对期限

- 房间一开就是 `started`，不出现在列表里。公开的 join、leave、改状态，无论拿哪种房间号都答 `room_not_found`。
- 名单固定，不加新座位。名单外的账号 `ManagedTicket` 返回 `ErrUnauthorized`，relay 验权答 `not_member`；被房主踢过的返回 `ErrKicked`。
- 令牌是普通的 `rt1`，房间号形如 `m1-<64 个十六进制字符>-<结束秒>`，期限一并签进令牌。令牌过期时间取 `token_ttl` 与结束时刻中较早的一个。
- 只有分到的那个 relay 实例、而且 `managed_boot` 相同的进程能通过验权。
- 到了结束时刻，relay 直接关掉这一局所有连接的 socket，不管还有没有流量，客户端不一定先收到 `Closed`；lobby 不再签令牌，验权一律拒绝。目录记录保留到结束时刻后 1 秒。
- relay 的报告只更新当前房主、被踢名单和“已关闭”，不改名单，也不延长期限。
- relay 上的房间关了（比如房主走时没有在线成员，或只剩房主超过 `empty_room_timeout`），这一局就结束，同一个计划不再签令牌。要再开一局，用新的计划 ID。

### 结束

`EndManaged` 分两步：

1. 先在目录里写下关闭标记。之后不再签令牌，验权一律拒绝。从没 Open 过也会写一条已结束的记录，挡住之后迟到的 `OpenManaged`。
2. 再经 NATS request 把 `end_managed` 命令发给原 relay 实例，带上 `managed_boot`，最多等 3 秒。relay 核对是本进程后，断开这一局的所有连接，记住这个房间号直到结束时刻（已经验权通过、还没进房的房主也建不了房），然后原样回执。

收到回执才返回成功。回执丢了返回错误，可以原样重试。结束时刻已过时，`EndManaged` 直接返回成功，relay 自己会按期限关房。

### 不支持的组合

托管房只用普通房的转发。玩法在 `lobby.games` 里配了交付策略（DL1）时 `OpenManaged` 返回 `ErrDeliveryMismatch`，配了 `frame_policy`（FC1）时返回 `ErrFrameMismatch`，不会静默降级成普通房。

### 原 relay 崩溃后

房间随进程丢失，不迁移到别的 relay。同名实例重启后 `managed_boot` 变了，旧令牌验权答 `wrong_relay`，连不进去。

这时调 `EndManaged`：第一步的关闭标记照常写下，所以之后不再签令牌；但已经没有进程能回执，每次调用都在第二步返回错误，直到结束时刻过去才返回成功。Game 应该把这种错误当作“已经停止签票，但没拿到 relay 的确认”。这一段是按代码整理的，未经测试验证。

## 8. 限制

- 建房调度使用 Relay 在 Redis 定期刷新的运行时已建房间数，而非 Lobby 的建房请求数，并发或短时间连续建房可能落到同一个 relay；relay 宕机后需等租约（`relay.registry_ttl`，缺省 10s）过期才会从候选列表消失。
- 过期房间的列表索引项仅在拉取列表时惰性清理，长期无人查询的 `game`/`mode` 索引会残留房间号条目。
- relay 重启后其已报告过的房间不会在新进程重建（目录在 `room_ttl` 后自然消失）；多个 lobby 实例之间的系统时钟偏差会直接影响寿命判定。
- 吊销 gt2 仅拦截后续大厅请求，不影响已签发的 relay 令牌或已建立的 relay 连接；已开始房间内掉线不归的玩家会持续占座，须由房主踢出。
- 会话房所在 relay 的 etcd 广播缺席期间，lobby 不接受它的报告，也不给这个房间签令牌、不通过验权。缺席超过 `room_ttl`，即使进程还在，房间也会从目录里消失，掉线的人回不去。
- 一个 `subject` 只能对应一份房间目录，不同目录共用同一 `subject` 会导致事件被错误消费并丢弃。
- 托管房只有同进程的 Go 入口，只支持普通房转发，不能配 DL1 或 FC1；原 relay 崩溃后房间丢失、不迁移，`EndManaged` 在结束时刻之前拿不到回执。
