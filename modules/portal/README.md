# portal

portal 是客户端的登录入口。account 服务只在内部总线上，客户端连不到它。portal 在托管 account 的进程上开四个 HTTP 端点，代客户端去问 account：登录拿账号票据，凭票拿区服清单和推荐，选定一个服换进服票据和该连的地址。开房间类游戏没有区服，客户端凭票换一张**游戏账号 token**，拿去大厅。

它就是常说的 **manifest**（清单）那一层。客户端要经 HTTP 登录时装它。

```sh
roost module add portal
```

依赖 [account_auth](../account_auth/README.md)，安装时一起装上。没有模块依赖它。

入口只用 account 这一侧的接口，不 import 任何 game 包。所以不带 game 的开房间工程（`roost project new <名> -template lobby`）也能装。那种工程里 account 没有登记任何区服：`/portal/servers` 的区服清单是空的，推荐的服是 0，`/portal/enter` 对任何服号都答 `560104`。客户端用 `/portal/login` 带 `game`，或者 `/portal/game-token`，拿游戏账号 token 去大厅。

入口挂在托管 account 的进程上，不挂在 game 服上。game 服务不会因此多出 HTTP 监听。

## 安装

有 game 的工程，把握手的认证器和进入游戏一起装上：

```sh
roost module plan portal
roost module add login portal enter
roost module verify
```

不带 game 的开房间工程只装入口：

```sh
roost module add portal
# configs/service/config.account.yaml 末尾加 login.dev_token: dev-<随便什么>（开发登录）
roost project doctor      # collaborators:account 通过，0 FAIL
```

安装器会替你做这些事：

- 装上 account_auth。login 不会跟着装。握手的认证器、玩家 TCP 接入和 `cmd/accountctl` 都在 login 里，需要时运行 `roost module add login`。
- 托管 account 的服务没有 web Mod 时先补上，等同于 `roost add mod web -service <托管 account 的服务>`，连同 `web.*` 配置段。开发端口是 8080 加那个服务的端口块号。
- 工程还没有托管 account 的服务时，在同一次安装里声明它，web Mod 直接写进声明。名字 account 已经被业务服务占用时拒绝安装。

入口靠生成的 bootstrap 里那一行 `kitmodulehost.NewMod(...)` 挂到 account 进程上。自己手写 bootstrap 的工程要照着加。

装完不用任何配置就能启动、登录、拿清单、换进服票据，只是清单里没有连接地址。要走通整条链路还要做下面几步，`roost module plan / add` 的输出里也列着（`todo:` 行）：

1. 打开开发登录：在 `configs/service/config.account.yaml` 里写 `login.dev_token: dev-<随便什么>`。有 game 时再做 [login](../login/README.md) 安装之后的那几步：打开玩家 TCP 监听、登记区服。
2. 给区服配地址，见“[给区服配地址](#给区服配地址)”。
3. 有浏览器客户端时再配 WebSocket 地址，见“[给浏览器客户端 WebSocket 地址](#给浏览器客户端-websocket-地址)”。

## 登录流程

```
POST /portal/login    {channel, open_id, credential}   -> 账号票据
POST /portal/servers  {account_ticket}                  -> 区服清单（地址、负载、本账号有没有角色）+ 推荐的服
POST /portal/enter    {account_ticket, server_id}       -> 握手票据 enter:<进服票据> + 该连的地址
连那个地址（Gate，或直连的 game），握手帧出示握手票据    -> 认证器问 account：这个账号在这个服上是哪一名玩家，没有就新建映射
game 推送 EnterStatus                                    -> 本服能不能进、要不要先新建（只是告知）
要新建：发 EnterCreate{name}                             -> game 建成这名玩家：建档、起名、初始发放
发 EnterGame                                             -> 进入
```

几种变化：

- 浏览器客户端在前三步都加 `transport: "ws"`，拿到的地址是 `ws://` 或 `wss://` 的 URL。
- 三步可以并成一步：`POST /portal/login {…, enter: {}}` 或 `{…, enter: {server_id}}`，一次拿到账号票据、握手票据和该连的地址。
- 开房间类游戏没有区服：`POST /portal/game-token {account_ticket, game}` 拿游戏账号 token，再去大厅。登录时带 `game` 也会一并给。

握手之后的三步属于 login 和 [enter](../enter/README.md) 两个模块，装了 enter 才有。没装 enter 的工程握手之后走自己的进入流程。

四个角色各管什么：

| 角色 | 管什么 | 在这套实现里是谁 |
| --- | --- | --- |
| account | 渠道身份到账号；账号 id 和角色 id 的映射（一个账号在一个服上一名玩家）；全部票据的签发与校验；区服记录。全局、无状态、可水平扩展 | 托管的 `service/account`，状态在 Redis |
| manifest | 登录之后给清单与推荐，选定之后换进服票据与连接地址。无状态的 HTTP | 本模块，缺省与 account 同进程 |
| gate | 握手：把进服票据交给 account，得到玩家号与归属。握手成不成只看 account，不等 game | login 模块的认证器。嵌入 TCP 时在 game 进程里，独立 Gate 时在 Gate 上 |
| game | 会话激活之后告诉客户端要不要先新建；新建（建档、角色名、初始发放）与进入各是一个请求 | enter 模块的 `EnterStatus` / `EnterCreate` / `EnterGame`，名字规则来自 profile / naming |

入口自己只守一件事：账号只取自 account 校验过的账号票据，不取自请求。请求里夹带账号不起作用。

## 本机走一遍

先把各服务和依赖启动起来。入口在 account 进程的 `web.addr` 上，开发端口是 8080 加 account 的端口块号（`roost.yaml` 的 `services.account.port_block`）。新建的 game 模板工程直接装 portal 时，以及 casual、turn-pvp 两个配方里，account 是第一个托管服务，块号 1，地址是 `127.0.0.1:8081`。下面的 `dev-local` 是 `config.account.yaml` 里 `login.dev_token` 的值。

```sh
go run ./cmd/accountctl upsert-server -sid 1000        # make dev-run 会自动做这一步

curl -s -X POST http://127.0.0.1:8081/portal/login \
  -H 'Content-Type: application/json' \
  -d '{"channel":"dev","open_id":"alice","credential":"dev-local"}'
# {"ok":true,"account_ticket":"at2.…","account_ticket_expires_at":…}

curl -s -X POST http://127.0.0.1:8081/portal/servers \
  -H 'Content-Type: application/json' \
  -d '{"account_ticket":"at2.…"}'
# {"ok":true,"recommended_server_id":1000,"transport":"tcp","servers":[{"server_id":1000,"name":"game-1000","status":"open","addr":"127.0.0.1:7000","addr_source":"directory","transports":["tcp"],"load":0,"role":null}]}

curl -s -X POST http://127.0.0.1:8081/portal/enter \
  -H 'Content-Type: application/json' \
  -d '{"account_ticket":"at2.…","server_id":1000}'
# {"ok":true,"ticket":"enter:et1.…","server_id":1000,"serving_server_id":1000,"expires_at":…,"addr":"127.0.0.1:7000","addr_source":"directory","transport":"tcp"}

read -rsp "ticket: " ROOST_PLAYER_TOKEN; export ROOST_PLAYER_TOKEN; echo
go run ./cmd/playerprobe -addr 127.0.0.1:7000
```

`playerprobe` 只验证握手。之后的 `EnterStatus` / `EnterCreate` / `EnterGame` 要客户端或 Robot 收发。

## 端点

四个端点都是 `POST`，请求与响应都是 JSON。没有 Nest 或 PB 协议。

| 端点 | 请求 | 响应 | 做什么 |
| --- | --- | --- | --- |
| `POST /portal/login` | `{channel, open_id, credential, game?, enter?}` | `{ok, account_ticket, account_ticket_expires_at, game_token?, game_token_expires_at?, enter?}` | 让 account 向渠道确认身份，再要一张账号票据。带 `game` 时另给一张游戏账号 token。带 `enter` 时顺带进服 |
| `POST /portal/servers` | `{account_ticket, service?, transport?}` | `{ok, recommended_server_id, transport, services[]?, servers[]}` | 区服清单和推荐的服。配置了 `account.services` 时另有服务清单 |
| `POST /portal/enter` | `{account_ticket, server_id, transport?}` | `{ok, ticket, server_id, serving_server_id, expires_at, addr, addr_source, transport}` | 向 account 要一张进服票据，连同承载服的地址交给客户端 |
| `POST /portal/game-token` | `{account_ticket, game}` | `{ok, game, game_token, expires_at}` | 凭账号票据换一张游戏账号 token |

请求体上限 16 KiB。不认识的字段被忽略。成功是 200 与 `"ok": true`。失败的形状是 web Mod 的缺省映射：

| 情况 | HTTP | 响应体 |
| --- | --- | --- |
| 业务拒绝，入口的或 account 的 | 400 | `{"ok":false,"code":<业务码>,"reason":"…"}`，客户端按 `code` 分支 |
| 请求体不是 JSON、类型不对 | 400 | `{"ok":false,"error":"decode request"}` |
| 请求体过大 | 413 | `{"ok":false,"error":"request body too large"}` |
| account 或区服目录给不出结论（不可达、超时、存储出错），或 account 的回答对不上问题 | 500 | `{"ok":false,"code":1,"reason":"server error"}`，原因只进服务端日志 |

业务码见“[错误码](#错误码)”。

### POST /portal/login

| 请求字段 | 上限 | 说明 |
| --- | --- | --- |
| `channel` | 32 字节 | 渠道。开发登录是 `dev`，其余是工程在 `services/account/login_channels.go` 接的 |
| `open_id` | 128 字节 | 渠道里的用户标识。它只是提示，账号以渠道确认的身份为准。拿自己的凭据配上别人的 `open_id`，得到的仍是自己的账号 |
| `credential` | 8 KiB | 交给渠道校验的凭据。开发登录是 `login.dev_token` 的值。不记日志、不回显 |
| `game` | 32 字节，可选 | 登录到哪个游戏，要在 `account.games` 里。不写时是 account 的缺省游戏 `account.default_game`；`account.games` 只有一个游戏时就是它。没有缺省游戏时答 `560120`。写了就在答复里一并给一张这个游戏的游戏账号 token |
| `enter` | 可选 | 登录时顺带进服，见下 |

`enter` 省掉 `/portal/servers` 与 `/portal/enter` 两个来回：

| `enter` 的写法 | 效果 |
| --- | --- |
| `{"server_id": 1001}` | 进那个服 |
| `{}` | 进推荐的服，与 `/portal/servers` 用同一条推荐规则 |
| `{"service": "slg"}` | 进推荐的服，只在那个 game 服务的服里挑。`service` 至多 32 字节 |
| 加 `"transport": "ws"` | 地址给 WebSocket 的。进推荐的服时只在支持它的服里挑。缺省 `tcp` |

服号为负、服号与 `service` 同时写、`service` 过长、`transport` 不是 `tcp` / `ws` 时答 `portal_request_invalid`。这些在问 account 之前就拒绝，不消耗渠道凭据。

响应：

```json
{"ok": true, "account_ticket": "at2.…", "account_ticket_expires_at": 1800000600}
```

- 账号票据有效期是 `account.ticket_ttl`，缺省 10 分钟。期内可以重复使用，过期了重新登录。它绑定登录的那个游戏。
- 带了 `game` 时另有 `"game_token": "gt2.…", "game_token_expires_at": 1800007200`。寿命是 `account.games.<游戏>.token_ttl`。
- `game` 不在 `account.games` 里时整个登录答 `560120`，不给账号票据。
- 带了 `enter` 时另有 `"enter": {"ticket": "enter:et1.…", "server_id": 1001, "serving_server_id": 1001, "expires_at": …, "addr": "…", "addr_source": "directory", "transport": "tcp"}`。字段与 `/portal/enter` 的响应相同，没有自己的 `ok`。账号票据照样给，之后换服、断线后进服照常凭它调 `/portal/enter`。

带 `enter` 时还有三种情况：

- 推荐规则一个服也没推荐时，登录照样成功，只是没有 `enter`。客户端改走 `/portal/servers` 让玩家自己选。
- 进服失败时整个登录失败，不给账号票据。原因可能是服号没在 account 登记（`560104`）、`service` 不是 game 服务、写的服没有所请求方式的地址（`portal_transport_unavailable`），或 account 问不到。渠道凭据如果是一次性的，客户端要重新向渠道取。
- 进推荐的服时入口先算一遍清单，开销同一次 `/portal/servers`。

### POST /portal/servers

请求 `{"account_ticket": "…"}`。可选 `"service": "slg"`，只列这个 game 服务的服。可选 `"transport": "ws"`，地址给 WebSocket 的，缺省 `tcp`。

响应（`transport` 是 `tcp` 时）：

```json
{
  "ok": true,
  "recommended_server_id": 1000,
  "transport": "tcp",
  "services": [
    {"name": "lobby", "kind": "lobby", "addr": "https://lobby.example.com"},
    {"name": "relay", "kind": "relay", "addr": ""},
    {"name": "slg", "kind": "game", "addr": ""}
  ],
  "servers": [
    {"server_id": 1000, "name": "game-1000", "service": "slg", "status": "open", "addr": "203.0.113.7:7000", "addr_source": "directory", "transports": ["tcp", "ws"], "load": 40, "tags": ["new"],
     "role": {"player_id": 100001, "serving_server_id": 1000, "created_at": 1800000000, "last_login_at": 1800000000}},
    {"server_id": 1001, "name": "game-1001", "service": "slg", "status": "closed", "merged_into": 1000, "addr": "203.0.113.7:7000", "addr_source": "directory", "transports": ["tcp", "ws"], "load": 40, "role": null}
  ]
}
```

顶层字段：

| 字段 | 说明 |
| --- | --- |
| `recommended_server_id` | 推荐规则挑的服，0 表示没有推荐。`transport: ws` 时只在有 WebSocket 地址的服里挑，一个都没有时是 0 |
| `transport` | 回显这份清单的地址是哪种连接方式的 |
| `services` | 只在配置了 `account.services` 时有。来自 account 的 `ListServices`，按名字升序 |
| `servers` | account 登记过的全部区服（`ListServers`），按服号升序，至多 1024 个。写了 `service` 时只有那个 game 服务的，推荐也只在其中挑 |

`services` 里的每一项：

| 字段 | 说明 |
| --- | --- |
| `name` | 服务名 |
| `kind` | `game`、`lobby` 或 `relay` |
| `addr` | 配置 `portal.services` 给这个服务的地址，没配是空串。game 服务的地址在各个区服上 |

`servers` 里的每一项：

| 字段 | 说明 |
| --- | --- |
| `server_id`、`name` | 服号与名字 |
| `service` | 这个服归属的 game 服务，取 account 的 `GameServer.Service`。记录没写时归到唯一的 game 服务。没有配置 `account.services` 的工程没有这一项 |
| `status` | account 里的状态：`open`、`maintenance`、`full`、`closed`。新号只进得了 `open` 的服，已有角色的在任何状态下都能进 |
| `merged_into` | 非 0 表示这个服已并入那个服。这里的老角色照常进，由那个服承载 |
| `addr`、`addr_source` | 进这个服该连的地址，是它的**承载服**在目录里、所请求连接方式下的地址。`transport: ws` 时是 `wss://play.example.org/ws` 这样的 URL。有地址时 `addr_source` 是 `directory`，目录里没有时 `addr` 为空、`addr_source` 是 `none` |
| `transports` | 承载服在目录里有地址的连接方式，按 `tcp`、`ws` 的顺序。目录里没有时是 `[]`。客户端据此挑能连的服 |
| `load`、`tags` | 目录给的负载与标签，入口不解释 |
| `role` | 本账号在这个服上的角色，取 account 的 `RoleOnServer`。没有是 `null`，客户端据此区分新号和老号 |

`role` 的字段：`player_id`、`serving_server_id`（现在承载它的服）、`created_at`、`last_login_at`（Unix 秒，还没进过是 0）。`transferring_to` 只在角色正在换服时有。角色名不在这里，名字是游戏服的数据。

几条规则：

- `service` 必须是 `account.services` 里的 game 服务。写了 lobby、relay、不认识的名字，或者工程没有配置 `account.services`，都答 `portal_request_invalid`。
- 目录里有、account 没登记的服不列出。
- 所有 game 服务的区服共用一个全局号段。

### POST /portal/enter

请求 `{"account_ticket": "…", "server_id": 1000}`，可选 `"transport": "ws"`，缺省 `tcp`。响应：

| 字段 | 说明 |
| --- | --- |
| `ticket` | 握手帧里出示的票据 `enter:<进服票据>`，原样使用 |
| `server_id`、`serving_server_id` | 选中的服、承载它的服。选中的服并入了别的服时两者不同。客户端连的是承载服 |
| `expires_at` | 进服票据的过期时刻，Unix 秒。有效期是 `account.session_ttl`，缺省 30 分钟。过期前可以反复握手（断线重连），过期后重新要一张 |
| `addr`、`addr_source` | 承载服在所请求连接方式下的地址。`tcp` 是 `host:port`，`ws` 是 `ws://` / `wss://` 的 URL。`tcp` 而目录里没有时 `addr` 为空、`addr_source` 是 `none`，票据照发 |
| `transport` | 回显 `addr` 是哪种连接方式的：`tcp` 或 `ws` |

请求 `ws` 而承载服没有 WebSocket 地址时，整个请求答 `portal_transport_unavailable`，不给票据，也不回落到 TCP。浏览器的例子：

```sh
curl -s -X POST http://127.0.0.1:8081/portal/enter \
  -H 'Content-Type: application/json' \
  -d '{"account_ticket":"at2.…","server_id":1000,"transport":"ws"}'
# {"ok":true,"ticket":"enter:et1.…","server_id":1000,"serving_server_id":1000,"expires_at":…,"addr":"wss://play.example.org/ws","addr_source":"directory","transport":"ws"}
# 这个服没有 WebSocket 地址时：{"ok":false,"code":<portal_transport_unavailable 的码>,"reason":"the server has no address for the requested connection type"}
```

进服票据只绑定账号与服，与连接方式无关。同一张票据经 TCP 或 WebSocket 握手都行。

服号必须是 account 登记过的服，否则答 `560104`。被封的账号拿不到票据。这个账号在那个服上是哪一名玩家、要不要新建映射，由握手时的认证器去问 account（`EnterServer`）。

### POST /portal/game-token

请求 `{"account_ticket": "…", "game": "party"}`。`game` 必填，至多 32 字节。响应：

```json
{"ok": true, "game": "party", "game_token": "gt2.<过期秒>.party.<账号>.<代数>.<签名>", "expires_at": 1800007200}
```

- 账号只取自账号票据，account 在 `IssueGameToken` 里校验它。被封的账号拿不到，答 `560102`。
- 只能换票据自己那个游戏的 token，用来刷新。`game` 不在 `account.games` 里，或不是票据的游戏，答 `560120`。
- 寿命是 `account.games.<游戏>.token_ttl`，至多 24h。期内可以重复使用，过期了凭新的账号票据再换一张。
- 大厅请求里带它：`Authorization: Bearer gt2.…`。大厅不持有密钥，经 account 的 `ValidateGameToken` 校验，再拿返回的游戏与自己服务的游戏比较。A 游戏的 token 进不了 B 游戏的大厅。
- 游戏账号 token 不能当账号票据用。拿它去要清单、进服票据或再换 token 都答 `560111`。反过来也一样。

## 给区服配地址

“有哪些服、叫什么、开没开、并没并”是 account 的数据。“客户端连哪里、现在多忙”由部署决定，通常是 Gate 的地址，会随扩缩容变化。入口把后一半交给**区服目录**（`Directory`），再按服号和 account 的数据拼成清单。

缺省目录有两个来源，上报的盖住配置的：

| 来源 | 写在哪里 | 什么时候用 |
| --- | --- | --- |
| game 定期上报 | game 服务配置的 `login.presence.addr` | 地址会变、要上报负载 |
| 静态配置 | 托管 account 的服务配置的 `portal.servers` | 地址固定 |

两个都不写时，清单照常列出每个服，只是没有地址。

### 写静态地址

在 `configs/service/config.account.yaml` 里：

```yaml
portal:
  servers:
    "1000": 203.0.113.7:7000
    "1001": 203.0.113.8:7000
```

有哪些服由 account 说了算，这里只给地址。写法规则见“[配置](#配置)”。

### 让 game 上报地址

在 game 服务的配置里写 `login.presence.addr`，login 模块的 manager `NewLoginPresence` 会定期把本服的地址和负载报给 account：

```yaml
login:
  presence:
    addr: gate.example.com:7000
```

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `login.presence.addr` | 空，不上报 | 客户端经 TCP 连得到的 `host:port`，通常是 Gate。监听地址 `0.0.0.0` 和独立 Gate 部署时进程猜不出来，所以必须写 |
| `login.presence.ws_addr` | 空 | 客户端经 WebSocket 连得到的完整 URL。写它就要同时写 `addr`。什么时候可以不写见“[给浏览器客户端 WebSocket 地址](#给浏览器客户端-websocket-地址)” |
| `login.presence.interval` | `10s` | 上报间隔，1s 到 200s。登记的期限是它的三倍 |
| `login.presence.tags` | 空 | 给客户端与推荐规则看的标签，至多 8 个，每个至多 32 字节 |

上报的链路：

```
game（login 模块的 manager NewLoginPresence）
  每 login.presence.interval（缺省 10s）：ReportServerPresence({sid, login.presence.addr, ws_addr, 在线连接数, login.presence.tags}, 期限 = 三倍间隔)
  正常停机：WithdrawServerPresence(sid)
        │ NATS（account 的总线接口，投给任意一个 account 副本）
        ▼
account：登记表（Redis 哈希 <prefix>:presence，到期的不给出）
        ▲ ListServerPresence（每次 /portal/servers、/portal/enter）
入口（任意副本）：Overlay(portal.servers + portal.websocket_servers, 登记表) → 清单与进服结果的 addr / transports / load / tags
```

- 登记表在 account 的共享存储里，过期用 Redis 自己的时钟判断。入口有多个副本、或者拆成独立服务时，读到的都是同一张表。
- 负载是那个 game 进程的在线连接数。独立 Gate 部署时是经 Gate 进来的会话数。
- 期限一到条目就不再给出，那个服回到静态配置的地址，没有配置就没有地址。正常停机时立刻撤销。
- 没写 `login.presence.addr` 的 game 不上报，那个服只有静态地址。

用 `roost add gate` 改成独立 Gate 的工程，命令已经把 `login.presence.addr` 写成 Gate 的地址。Gate 接过原来的客户端端口，已有的 `portal.servers` 不用改。`roost project doctor` 的 `gate:client-address` 会检查开发配置里这两处都等于 Gate 的 `player_access.gate.advertise_addr`。

上报的其余细节见 [login](../login/README.md) 的“把区服入口地址报给登录入口”。

运维或 Gate 也可以直接登记和撤销一个服的地址，调 account 的总线接口：

```go
err := accounts.ReportServerPresence(ctx, svcaccount.ServerPresence{ServerID: sid, Addr: addr, Load: load, Tags: tags}, ttlSeconds)
err = accounts.WithdrawServerPresence(ctx, sid)
```

它和 game 的上报写同一张表，后到的为准。期限至多 600 秒，要持续有效就写 `portal.servers`。

### 换一个地址来源

用哪个目录在 `services/account/portal/portal_rules.go` 的 `newDirectory` 里选。这个文件归工程所有，`project sync` 和 `upgrade` 不会改写它。

```go
func newDirectory(_ *app.Registry, configured, reported Directory) (Directory, func(context.Context) error, error) {
	return Overlay(configured, reported), nil, nil
}
```

`configured` 是静态配置的目录，`reported` 是 account 登记表的目录。入口启动时调一次。返回的停止函数在进程停机时调用，没有要停的东西就返回 `nil`。返回错误时进程不启动。

- 只用上报：`return reported, nil, nil`。
- 只用配置：`return configured, nil, nil`。
- 读服务发现：自己实现 `Directory`，在这里换掉或用 `Overlay` 叠上去。

目录的接口：

```go
type Entry struct {
	ServerID int32    // 区服号，正数
	Addr     string   // 客户端经 TCP 该连的 host:port，主机不能为空。空表示没有 TCP 地址
	WSAddr   string   // 客户端经 WebSocket 该连的 ws:// 或 wss:// URL。空表示没有 WebSocket 地址
	Load     int      // 多忙，刻度由工程自己定，不小于 0
	Tags     []string // 标签，至多 8 个，每个至多 32 字节
}

type Directory interface {
	Entries(ctx context.Context) ([]Entry, error)
}
```

实现时注意：

- 入口每个要地址的请求都问一次目录。实现要快：读内存，或者自己带缓存。请求是并发的，实现要并发安全。
- 返回错误表示“现在问不到”，入口答 500。
- `Addr` 与 `WSAddr` 至少要有一个。
- 不成样子的条目会被入口丢掉并记一条 Warn，那个服在清单里就是没有地址。重复的服号留第一个。至多认 1024 个条目。
- 读服务发现时，登记的要是客户端连得到的地址。托管 account 的进程缺省没有 etcd Mod，要自己加。

现成的构件：

| 构件 | 作用 |
| --- | --- |
| `NewStaticDirectory(addrs map[int32]string) (Directory, error)` | 只有 TCP 地址的静态目录 |
| `NewStaticTransportDirectory(addrs, wsAddrs map[int32]string) (Directory, error)` | 带 WebSocket 地址的静态目录。一个服可以只出现在其中一边。地址不成样子、服号不是正数、超过 1024 个服时返回错误 |
| `NewPresenceDirectory(accounts svcaccount.Accounts) Directory` | 读 account 登记表的目录，每次问一次 account |
| `Overlay(directories ...Directory) Directory` | 把几个目录叠起来，后面的盖住前面的。`nil` 的目录跳过，任何一个出错整体出错 |
| `DirectoryFunc` | 把一个函数当作 `Directory` |

`Overlay` 按连接方式分开叠。同一个服在后一层有 TCP 地址就用它的，没有就留前一层的。WebSocket 地址同样。负载与标签取后一层的。

## 给浏览器客户端 WebSocket 地址

玩家接入同时有 TCP 与 WebSocket，浏览器和 Unity WebGL 用后者，见 [Gate 与 Game 接入](../../docs/framework/GATEWAY.md)的“WebSocket 接入”一节。客户端在请求里写 `transport` 选一种：

| `transport` | 入口给的地址 |
| --- | --- |
| 不写，或 `"tcp"` | `host:port` |
| `"ws"` | 完整的 `ws://` 或 `wss://` URL。前面常有终结 TLS 的负载均衡，路径也由部署决定 |

`/portal/servers`、`/portal/enter` 和 `/portal/login` 的 `enter` 都认这个字段，响应里回显 `transport`。推荐只在支持所请求方式的服里挑。要进的服没有这种方式的地址时答 `portal_transport_unavailable`。入口只是 HTTP 服务，不代理任何连接。

先用 `roost add transport websocket` 打开 WebSocket 监听，再给区服配 WebSocket 地址。两种写法：

```yaml
# game 服务的配置：随上报一起报给 account
login:
  presence:
    addr: gate.example.com:7000
    ws_addr: wss://play.example.org/ws
```

```yaml
# 托管 account 的服务的配置：静态地址
portal:
  websocket_servers:
    "1000": wss://play.example.org/ws
```

嵌入 TCP 的 game 开着 WebSocket 监听（`player_access.tcp.enabled` 为真、`player_access.tcp.websocket.addr` 非空），并且写了 `login.presence.addr` 时，`ws_addr` 可以不写。上报取 `ws://<login.presence.addr 的主机>:<监听端口><player_access.tcp.websocket.path，缺省 /ws>`。主机取给客户端的地址，不取监听的 `0.0.0.0`。

下面三种情况推不出对的地址，要自己写：

- 前面有终结 TLS 的负载均衡，客户端连的是 `wss`。
- 端口被映射过。
- 玩家接入在独立 Gate 上。game 看不到 Gate 的 WebSocket 配置。

上报里的 WebSocket 地址和 TCP 地址一起来、一起过期。不带 WebSocket 地址的上报等同只支持 TCP，那个服的 WebSocket 地址仍取 `portal.websocket_servers`。

`roost add gate` 与 `make dev-run` 不写 WebSocket 地址，doctor 也不核对它。生成器只在开监听时才写 `websocket.addr`。

## 改推荐规则

推荐规则是 `services/account/portal/portal_rules.go` 的 `recommend`，每次 `/portal/servers` 调一次：

```go
func recommend(servers []ServerChoice) int32
```

`servers` 按服号升序。返回推荐的服号，没有可推荐的返回 0。缺省规则：

- 老号（至少在一个服有角色）：推荐最近登录过的那个角色所在的服。登录时间相同取服号大的。不看那个服现在的状态与负载。
- 新号：在状态是 `open`、没有并入别的服的服里推荐服号最大的，也就是最新开的。有地址的服优先于没有地址的。

想按负载分流、按标签或按渠道导量，改这个函数。阈值、白名单这类规则数据也放在这个文件里。

`ServerChoice` 的字段：

| 字段 | 内容 |
| --- | --- |
| `ServerID`、`Name` | 服号与名字 |
| `Status` | account 里的状态：`open`、`maintenance`、`full`、`closed`。只有 `open` 的服能建角 |
| `MergedInto` | 非 0 表示这个服已经并入那个服，不能在这里建新角色 |
| `Addr` | 客户端所请求连接方式下这个服的地址。为空表示目录里没有 |
| `Transports` | 这个服在目录里有地址的连接方式（`"tcp"`、`"ws"`） |
| `Load`、`Tags` | 目录给的负载与标签 |
| `HasRole` | 本账号在这个服上有没有角色 |
| `RoleLastLoginAt` | 那个角色最近一次登录的时间，Unix 秒，没登录过是 0 |

客户端要 `ws` 时，入口只把有 WebSocket 地址的服交给 `recommend`，规则不用自己判断连接方式。这时老号的角色所在的服如果没有 WebSocket 地址，缺省规则会改推有地址的服里最新开的那个。

规则返回一个不在 `servers` 里的服号时，入口按没有推荐处理。

## 允许浏览器跨域调用

网页里的游戏，或替游戏登录的外壳页面，与入口不同源时，要把网页的 Origin 写进 `portal.cors_origins`：

```yaml
portal:
  cors_origins:
    - https://play.example.com    # 以调用入口的网页实际的 Origin 为准
```

浏览器在跨域 `POST` JSON 之前先发预检（`OPTIONS`）。入口对四个端点都登记了 `OPTIONS`：

| 请求 | Origin 在名单里 | Origin 不在名单里 |
| --- | --- | --- |
| 预检 `OPTIONS` | 204，带 `Access-Control-Allow-Origin`（回写这个 Origin）、`Access-Control-Allow-Methods: POST`、`Access-Control-Allow-Headers: Content-Type`，缓存 600 秒 | 403 |
| `POST` | 响应带 `Access-Control-Allow-Origin` | 响应不带 CORS 头，请求照常处理 |

每个响应都带 `Vary: Origin`。入口不用 cookie，从不发 `Access-Control-Allow-Credentials`。`null` Origin 不放行。

不写 `portal.cors_origins` 时不允许跨域，只服务同源页面、原生客户端与服务端调用。Origin 的写法规则见“[配置](#配置)”。做法与大厅的 `lobby.cors_origins` 相同。

## 把入口拆成独立服务

入口只用 account 在总线上的接口，不依赖“与 account 同进程”。清单要缓存或分页、或者想让入口和 account 各自扩容时，可以把它拆出去：

1. 新建一个业务服务，`uses: [account]`，加 web Mod。
2. 在它的 `Init` 里调 `portal.Start(registry)`。它按能力名取 account：同进程时是本地服务，拆出去之后是总线客户端，代码不用改。
3. 把原来装在 account 进程上的那一行接线从 `roost.yaml` 的模块记录里拿掉（`modules.portal.runtime.framework`），再运行 `roost project sync`。

两个进程之间不需要共享任何密钥。票据是 account 的，入口每次都把票据交回 account 校验。入口的副本数与 account 的副本数互不相干。

入口用到的 account 接口：`Login`、`IssueAccountTicket`、`ValidateAccountTicket`、`ListServers`、`ListServices`、`ListServerPresence`、`RoleOnServer`、`IssueEnterTicket`、`IssueGameToken`。

要自己装配入口（独立服务里包一层、测试）时，用 `New` 和 `RegisterRoutes`，见“[服务端函数](#服务端函数)”。

## 参考

### 服务端函数

都在包 `services/account/portal` 里。

| 函数 | 作用 |
| --- | --- |
| `Start(registry *app.Registry) (func(context.Context) error, error)` | 模块的启动入口。读配置，取本进程的 account 服务与 web Mod，让 `newDirectory` 选区服目录，登记四个端点。任何一样不对都返回错误，进程不启动 |
| `New(options Options) (*Portal, error)` | 自己装配时构造处理器。构造之后只读，请求可以并发 |
| `(*Portal).RegisterRoutes(reg webroute.Registerer) error` | 把四个端点登记到 `reg`。每个端点一条 `POST` 加一条 `OPTIONS`。同一条路由登记两次会报错 |

`Options` 的字段：

| 字段 | 说明 |
| --- | --- |
| `Accounts svcaccount.Accounts` | account 服务，必填 |
| `Directory Directory` | 区服目录。`nil` 表示一个地址都没有 |
| `Recommend func([]ServerChoice) int32` | 推荐规则。`nil` 取 `portal_rules.go` 的 `recommend` |
| `ServiceAddrs map[string]string` | 服务名到地址，对应配置 `portal.services` |
| `CORSOrigins []string` | 允许跨域调用的 Origin，对应配置 `portal.cors_origins` |

常量：

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `PathLogin`、`PathServers`、`PathEnter`、`PathGameToken` | `/portal/login`、`/portal/servers`、`/portal/enter`、`/portal/game-token` | 四个端点的路径 |
| `TransportTCP`、`TransportWebSocket` | `"tcp"`、`"ws"` | 请求里 `transport` 的取值 |
| `EnterTicketPrefix` | `"enter:"` | 握手票据的前缀 |
| `AddrFromDirectory`、`AddrNone` | `"directory"`、`"none"` | `addr_source` 的取值 |

### 票据

入口不签也不验任何票据，也不持有密钥，全部交给 account：

| 票据 | 谁签 | 谁验 | 寿命 |
| --- | --- | --- | --- |
| 账号票据 `at2.…`，绑定游戏 | account 的 `IssueAccountTicket`，入口在 `Login` 之后调 | account 的 `ValidateAccountTicket`，入口每个带票据的请求都调 | `account.ticket_ttl`，缺省 10 分钟 |
| 进服票据 `et1.…`，握手时写作 `enter:et1.…` | account 的 `IssueEnterTicket`，入口的 `/portal/enter` 调 | account 的 `EnterServer`，握手的认证器调 | `account.session_ttl`，缺省 30 分钟 |
| 游戏账号 token `gt2.…` | account 的 `IssueGameToken`，入口的 `/portal/game-token` 与带 `game` 的登录调 | account 的 `ValidateGameToken`，大厅调 | `account.games.<游戏>.token_ttl`，至多 24h |

三种票据与角色会话令牌用同一把 `account.session_secret`。它们各有各的域，互相冒充不了。换 `account.session_secret` 会同时作废全部在外的票据。

### 配置

入口自己的键写在托管 account 的服务的配置里（`configs/service/config.account.yaml`），都可以不写：

```yaml
portal:
  servers:                   # 静态的区服目录：服号 -> 客户端经 TCP 连得到的地址；至多 1024 个
    "1000": 203.0.113.7:7000
    "1001": 203.0.113.8:7000
  websocket_servers:         # 服号 -> 客户端经 WebSocket 连得到的完整 URL（浏览器用）；至多 1024 个
    "1000": wss://play.example.org/ws
  services:                  # 服务的地址：服务名（account.services 里的）-> 客户端连得到的地址；至多 64 个
    lobby: https://lobby.example.com
  cors_origins:              # 允许跨域调用的网页 Origin；不写 = 不允许跨域
    - https://www.example.com
```

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `portal.servers` | 空 | 服号到带主机的 `host:port`，通常是 Gate。写了一个 account 没登记的服不会让它出现在清单里 |
| `portal.websocket_servers` | 空 | 服号到 `ws://` 或 `wss://` 的完整 URL。客户端请求 `transport: ws` 时给它，没写的服不支持 WebSocket。TLS 由前置负载均衡终结时写 `wss://负载均衡的主机/路径` |
| `portal.services` | 空 | 服务名到地址，清单的 `services` 里原样带上，例如大厅的 HTTP 地址。写了一个 account 没列出的服务不会让它出现在清单里 |
| `portal.cors_origins` | 空，不允许跨域 | 允许在浏览器里跨域调用四个端点的网页 Origin。`"*"` 表示任何 Origin，`null` 除外 |

这四个键都没有缺省值，也没有 example，安装器不往配置里写这一段。它们在 account 进程的配置声明里，结构体是 `portal_config.go` 的 `Config`。`--print-config` 会打印它们。`go run ./cmd/account --check-config` 与 `roost config check --service account` 会检查写法。写错了在检查时就报，进程也不启动。

各键的写法规则：

| 键 | 规则 |
| --- | --- |
| `portal.servers` 的键 | 正的服号，规范的十进制写法。`"+7"`、`"007"` 不算 |
| `portal.servers` 的值 | 带主机的 `host:port`，端口 1 到 65535，至多 255 字节。只写端口的 `":7000"` 不行 |
| `portal.websocket_servers` 的键 | 同 `portal.servers` |
| `portal.websocket_servers` 的值 | `ws` 或 `wss` 的 URL，有主机，至多 255 字节。可以带路径与查询串。不带用户名密码，不带 `#片段`，不含空白。写了端口时在 1 到 65535 |
| `portal.services` 的键 | 服务名的写法，同 `account.services`：小写字母开头，小写字母、数字、`_`、`-`，至多 32 字节 |
| `portal.services` 的值 | 非空，至多 255 字节，不含空白。形式由客户端与那个服务约定，入口不解释 |
| `portal.cors_origins` 的每一项 | `scheme://host[:port]`，http 或 https，主机名小写。不带路径，不带结尾的 `/`，不写默认端口（https 的 443、http 的 80） |

WebSocket 地址和 Origin 里的主机必须是浏览器能解析、也不会改写的写法：

| 写法 | 结果 |
| --- | --- |
| 末段是数字的主机不是点分十进制 IPv4，例如 `192.0.2.300`、`game.1` | 浏览器解析不了，拒绝 |
| `127.1` | 浏览器会改写成 `127.0.0.1`，拒绝 |
| 不带方括号的 IPv6，例如 `ws://2001:db8::1:7080/ws` | 浏览器解析不了，拒绝，并提示写成 `ws://[2001:db8::1]:7080/ws` |
| 带区域号的 IPv6 | 拒绝 |

`portal.cors_origins` 只收浏览器实际发出的那一种写法，因为别的写法永远对不上。`https://www.example.com/`、`https://www.example.com:443`、`https://www.example.com:08443` 都会在配置检查时被拒绝，并给出该写的值。端口不带前导零，在 1 到 65535。数字主机写成点分十进制 IPv4，或浏览器的 IPv6 压缩写法。

WebSocket 地址的规则在 `svcaccount.CheckWebSocketAddr`，account 收上报和 login 的 `login.presence.ws_addr` 用的是同一条。

入口还会用到别处的键：

| 键 | 在哪里 | 说明 |
| --- | --- | --- |
| `web.*` | 托管 account 的服务，web Mod | 入口的监听地址、超时、请求体上限。开发配置的端口是 8080 加这个服务的端口块号。生产环境 `web.addr` 不是回环地址时必须同时写 `web.allow_public_addr: true` |
| `account.ticket_ttl` | account Mod | 账号票据的有效期，缺省 `10m`。不写进生成的配置 |
| `account.session_ttl`、`account.session_secret` | account Mod | 进服票据的有效期与全部票据的签名密钥 |
| `account.games`、`account.default_game`、`account.services` | account Mod | 这套 account 服务哪些游戏（`games.<游戏>.token_ttl`，至少一个）、登录不带游戏时落到哪个、接受本账号体系的服务（`services.<服务>.kind`）。生成的工程写一个以工程名命名的游戏。详见[服务篇](../../docs/framework/guide/09-services.md)的“account 的游戏账号 token 与多个服务” |
| `login.presence.*` | game 服务，login 模块 | 动态地址的上报，见“[让 game 上报地址](#让-game-上报地址)” |
| `login.dev_token` | 托管 account 的服务，account_auth 模块 | 开发登录的令牌 |

### 错误码

入口自己的两个，定义在 `internal/errors/portal.go`。码值在安装时从 `roost.yaml` 的 `ids.errcode` 分配，发布后不要改。

| 码 | 含义 | 怎么办 |
| --- | --- | --- |
| `portal_request_invalid` | 请求不成样子：必填字段没填、字段超过长度上限、服号不是正数、`transport` 不是 `tcp` / `ws`、`service` 不是 `account.services` 里的 game 服务。除最后一种外，这样的请求没有去问 account | 改请求。重试同一个请求没有用 |
| `portal_transport_unavailable` | 要进的服（它的承载服）没有所请求连接方式的地址。例如要 `ws` 而那个服只有 TCP 地址 | 换一个清单里 `transports` 含这种方式的服，或改用别的方式 |

其余的拒绝是 account 的码，原样带回。常量在 `service/account`。

| 码 | 含义 |
| --- | --- |
| `560111` | 票据无效：过期、被改过、不是 account 签的、拿别的票据冒充，一律这一个码。重新登录。票据为空或超过 1024 字节时入口不去问 account，直接答这个码 |
| `560102` | 渠道拒绝了凭据（含开发登录没开、渠道没接），或账号被封 |
| `560103` | 账号不存在 |
| `560104` | 服没登记 |
| `560120` | 游戏不在 `account.games` 里；登录没带游戏而 account 没有缺省游戏；换 token 的游戏不是票据的游戏 |

### 上限

| 对象 | 上限 | 常量 |
| --- | --- | --- |
| 请求体 | 16 KiB | `MaxRequestBytes` |
| `channel` | 32 字节 | `MaxChannelBytes` |
| `open_id` | 128 字节 | `MaxOpenIDBytes` |
| `credential` | 8 KiB | `MaxCredentialBytes` |
| 账号票据 | 1024 字节 | `MaxTicketBytes` |
| `game`、`service` | 32 字节 | `MaxNameBytes` |
| 区服数，也是目录条目数 | 1024 | `MaxEntries`，等于 account 的 `svcaccount.MaxServers` |
| 目录条目的地址 | 255 字节 | `MaxAddrBytes` |
| 目录条目的标签 | 8 个，每个 32 字节 | `MaxTags`、`MaxTagBytes` |
| `portal.services` | 64 条 | `MaxServices` |
| 登记表一次登记的期限 | 600 秒 | `svcaccount.MaxPresenceTTLSeconds` |
| 登记表里没过期的服 | 1024 个 | `svcaccount.MaxServers` |

登记表满了之后，新的服号被拒，已登记的照常续期。上报条目的地址、负载、标签与目录条目是同样的上限，account 在上报时就拒绝不成样子的。

### 状态

无。入口不存任何东西。动态地址的登记表在 account 那边，入口每次请求读一次。

### 日志

记录在 `services/account/portal/portal.go`。这时角色还没分配，所以日志里用的是 `account_id`，没有 `player_id`。

| 日志 | 级别 | 字段 |
| --- | --- | --- |
| `portal: login completed` | Info | `account_id`、`channel`、`game` |
| `portal: channel login refused` | Info | `channel`、`code`。渠道拒绝凭据或账号被封时记 |
| `portal: enter ticket issued` | Info | `account_id`、`server_id`、`serving_server_id` |
| `portal: game token issued` | Info | `game` |
| `portal: the serving server has no address for the requested transport` | Info | `server_id`、`serving_server_id`、`transport` |
| `portal: login failed`、`server list failed`、`enter ticket failed`、`game token failed` | Error | `code`；`enter ticket failed` 另有 `server_id`，`game token failed` 另有 `game`。只在内部失败时记，不写错误文本 |
| 目录条目被丢弃 | Warn | `dropped`、`kept` |
| `portal: login entry registered on the web mod` | Info | 启动时记一次：四个路径、配置的 TCP 与 WebSocket 地址数、服务地址数、Origin 数 |

票据在有效期内可以重复使用，所以成功日志可能重复。不要把它当流水。

### 文件

| 文件 | 内容 | 能不能改 |
| --- | --- | --- |
| `services/account/portal/portal.go` | 启动入口 `Start`、四个端点、请求与响应的形状、“账号只取自票据”的检查 | 不要改 |
| `services/account/portal/portal_rules.go` | 用哪个区服目录（`newDirectory`）、推荐规则（`recommend`） | 归工程所有，改这里 |
| `services/account/portal/portal_directory.go` | 区服目录的接口、静态目录、account 登记表的目录、`Overlay` | 不要改 |
| `services/account/portal/portal_config.go` | `portal.*` 四个键的声明与检查 | 不要改 |
| `internal/errors/portal.go` | 入口自己的业务码 | 不要改 |
| `services/account/portal/portal_login_test.go` | 只在装了 login 时有：入口的握手票据交给 login 的认证器核对 | |
| `services/account/portal/portal_enter_test.go` | 只在 enter 与 login 都装着时有：整条链路的场景 | |

别的需求改哪里：

| 需求 | 改哪里 |
| --- | --- |
| 上报的负载刻度、标签 | login 的 `game/managers/login_presence.go` |
| 区服地址的来源 | `portal_rules.go` 的 `newDirectory` |
| 导量 | `portal_rules.go` 的 `recommend` |
| 登录渠道 | account_auth 留给工程的 `services/account/login_channels.go` |
| 限流、TLS | 反向代理 |
| 清单要缓存或分页 | 把入口拆成独立服务，在自己的服务里包一层 |

## 和其他模块配合

- account_auth：必需。开发登录、渠道入口、玩家号计数器都在那里。
- login：握手的认证器。入口给的握手票据 `enter:<进服票据>` 由入口自己拼（`EnterTicketPrefix`），login 的认证器按同一个前缀认。两个都装着时多一条测试 `TestWithPortalLogin`，把入口的握手票据交给 login 真实的认证器核对。只有测试，不加运行时代码。
- enter，并且装着 login：多整条链路的测试 `TestWithPortalEnter`。HTTP 登录、清单与推荐、进服票据、握手、游戏服告知要不要先新建、新建、进入。它还核对入口给的地址与进入时认的是同一个承载服。只有测试，不加运行时代码。三个模块里最后装上的那一个装上时写入。
- lobby：开房间类游戏的大厅凭游戏账号 token 认人。

game 服的业务代码没有理由调入口。入口在另一个进程里，账号与角色的事实直接问 account。

## 限制

对外暴露之前：

- 入口没有限流，也没有防撞库。四个端点谁都能调，`/portal/login` 每次都会去问渠道。对外时放在有限流的反向代理后面。
- 凭据与票据都在请求体里明文传，web Mod 不终止 TLS。生产环境 web Mod 缺省只绑回环地址。对外要放在终止 TLS 的代理后面，并显式写 `web.allow_public_addr: true`。生成的生产示例配置里 `web.addr` 是占位值，上线前要改。
- `portal.cors_origins` 不是访问控制。不在名单里的 Origin 发来的请求照常处理，只是浏览器读不到响应。非浏览器客户端不受 CORS 约束。要拒绝来源请在反向代理上做。
- 入口把 account 的登录渠道经 HTTP 放到了客户端够得着的地方。知道 `login.dev_token` 的人可以用任何账号名登录，预发配置里不要留这个键。`-template game-demo` 工程的 `demo` 渠道（凭据 `demo:<open_id>`）不校验身份，对外之前必须换掉 `services/account/login_channels.go`。

票据与账号：

- 票据不能单张吊销。账号票据、进服票据与游戏账号 token 都是无状态的签名，有效期内可以重复使用。封号对已经发出去的票据立即生效，因为 account 每次校验都再读账号。
- 游戏账号 token 只能按人整代吊销：account 的 `RevokeGameTokens`，运维用 login 模块的 `accountctl revoke-game-tokens`。这个人所有游戏在此之前签发的 token 全部失效。`-template lobby` 工程没装 login 就没有 `accountctl`，只能经总线调用。
- 吊销不影响账号票据与进服票据。账号票据还在有效期内（`account.ticket_ttl`）时，仍能换到同一个游戏的新 token。吊销也不会把人从已经连上的 relay 房间里断开。
- 玩家改密码后，要等他下一次经 `/portal/login` 登录（任何一个游戏），他所有游戏的旧 token 才自动失效，前提是渠道验证器返回了凭证版本。玩家不再登录时，旧 token 有效到过期。接法见 account_auth 的“改密码后吊销游戏账号 token”。要当场吊销就调 `RevokeGameTokens`。
- 入口没有登出接口。
- 封号是身份级的。封一个人就是封他所有游戏的账号（login 模块的 `accountctl ban`）。
- 账号号按游戏分开。同一个人在每个游戏里是不同的账号号，账号票据、清单里的角色、进服票据、游戏账号 token 都属于登录的那个游戏。要玩另一个游戏就带那个游戏重新登录。入口拿不到别的游戏的账号号。
- 游戏账号 token 只回答“哪个账号、哪个游戏”，不带区服和角色。入口不核对 token 用在哪个大厅，由大厅自己比较（`GameAccount.RequireGame`）。
- 入口不建角、不选角，不知道玩家号和角色名。名字是游戏服的数据。

清单与进服：

- 清单的开销随区服数增长。每次 `/portal/servers` 是 1 次清单（account 读 1 + N 条记录）、1 次登记表（account 读一个 Redis 哈希），再加每个服 1 次角色查询。这些顺序执行，没有缓存，也不分页。`/portal/enter` 也多 1 次登记表。区服很多、请求很密时，把入口拆成独立服务并自己加缓存。
- 清单要么完整要么失败。account、目录、登记表、任何一个服的角色记录问不到，整个请求答 500，不会回落到静态配置，客户端重试即可。某个服上本账号的记录对不上（`560113`）或合服别名有两跳时，也是整个请求失败。这种情况重试没有用，要检查 account 里的区服与角色记录。
- `/portal/enter` 不看区服状态。维护中的服老号照常能进。新号被送去非 `open` 的服时拿得到进服票据，握手才被拒，而握手失败客户端拿不到原因。客户端要按清单里的 `status` 与 `role` 自己判断。
- 账号和玩家号的映射在握手时才建。拿了进服票据而没去握手的新号，清单里仍是 `role: null`。握手过而没在游戏服新建的账号，清单里已经有 `role`，推荐规则会把那个服当作他玩过的服，游戏服那边仍会告知要新建。清单里的 `role` 说的是 account 的映射，不是游戏服的玩家数据。
- 同一张账号票据对同一个服反复 `enter` 不会多出玩家，映射的唯一性由 account 保证。
- `transport` 是 `tcp` 时地址可以是空的。零配置时清单与进服结果里 `addr` 为空、`addr_source` 是 `none`，票据照发。客户端要自己处理没有地址的情况。
- `transport` 是 `ws` 时不回落。没有 WebSocket 地址的服在清单里照常列出、`addr` 为空，但不会被推荐，进它答 `portal_transport_unavailable`。
- 一个服只有一个 WebSocket 地址，入口不在几个负载均衡地址之间挑。要多个入口时由负载均衡自己分。

动态地址：

- game 进程崩溃或断网之后，它的地址最多还会被发出去一个期限，缺省 30 秒。客户端连不上时，过一会儿重新拿清单。
- 上报者自报服号，account 不核对。总线只在内网，调用方可信。
- 登记表至多 1024 个没过期的服，一次登记的期限至多 600 秒。

部署与升级：

- 入口依赖 account 的这些总线接口：`ListServers`、`ListServices`、`ListServerPresence`、`RoleOnServer`、`IssueAccountTicket`、`ValidateAccountTicket`、`IssueEnterTicket`、`IssueGameToken`、`EnterServer`。入口拆出去之后如果比 account 进程新，请求会失败。升级时先升 account。
- 握手那一侧要 login，或者工程自己的认证器。自己的认证器要认同一个 `enter:` 前缀。
- 账号体系不在 roost 的 account 服务里时用不了这个模块。端点形状和“目录加推荐规则”的拆法可以借鉴，票据要换成自己的。
- 客户端登录也走长连接、不走 HTTP 时用不了这个模块。可以借鉴三步的顺序，以及“入口不持有密钥、每次把票据交回账号服校验”的做法。

## 测试

```sh
roost module verify portal
```

模块自带的用例是离线的。它们用真实的 `account.Service`（内存存储，票据由它签、由它验）和真实的路由引擎（不开端口）。握手那一侧直接问 account 的 `EnterServer`，联动用例里用 login 真实的认证器。它们不经过真实的监听端口、总线、Redis 和 TCP。CORS 头的规则、登记表的过期与上限、game 一侧的上报，分别由 `infra/network/httpserver`、`service/account` 和 login 模块的用例覆盖。

要用真实进程走一遍 game-demo 的登录链路，仓库里有 `scripts/test-demo-login.sh`。合服后老角色的登录用 `scripts/test-demo-merge.sh`。两个脚本都需要本机的 MongoDB、NATS、Redis 和 etcd。

自带用例和这两个脚本都没有覆盖：动态地址经真实进程的整条上报链路（game 上报、NATS、account、Redis、入口）、换服中的角色、生产配置、跨机部署。上线前请自己验证这几项。
