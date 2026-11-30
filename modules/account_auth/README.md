# account_auth

给托管的 account 服务装上登录协作者：开发登录、留给工程接渠道的入口、玩家号分配器。新工程生成的 `services/account/collaborators.go` 是一个拒绝桩，每一次登录和建角都会被拒绝，doctor 的 `collaborators:account` 报 FAIL。装上这个模块，桩被换掉，这项检查通过。

```sh
roost module add account_auth
```

没有模块依赖。[login](../login/README.md) 和 [portal](../portal/README.md) 都依赖它，装它们时会把它一起装上。

它只写托管 account 的那个包（`services/account/`），不碰业务服务。所以不带 game 的开房间工程也能装，也就是 `roost project new <名> -template lobby` 生成的、只托管 account、lobby、relay 的工程。

## 安装

按工程的情况选一条命令：

| 情况 | 命令 | 得到什么 |
| --- | --- | --- |
| 只要 account 的协作者 | `roost module add account_auth` | 本模块 |
| 不带 game 的开房间工程 | `roost module add portal` | 连同 account_auth 一起装。客户端经 HTTP 登录，拿游戏账号 token |
| 有 game 的工程 | `roost module add login portal` | 握手的认证器和 HTTP 登录入口，account_auth 跟着装 |

装完跑一次 `roost module verify`。

安装的前提是工程托管 account，也就是 `roost.yaml` 里有 `services.<名字>.framework: account`：

- 工程有业务服务时，安装器会在同一次安装里声明 account，并把它加进业务服务的 `uses`。
- 工程没有业务服务时，必须已经托管 account。`-template lobby` 的工程自带。

`services/account/collaborators.go` 被改过、不再是生成的桩时，安装会被拒绝，工程保持不变。

装上之后什么都不配，account 仍然拒绝每一次登录。接下来要做的事在 `roost module plan` 和 `roost module add` 输出的 `todo:` 行里，也就是下面三节：打开开发登录，接正式渠道，给客户端一个登录入口。

## 打开开发登录

在 `configs/service/config.account.yaml` 末尾加：

```yaml
login:
  dev_token: dev-local
```

令牌必须以 `dev-` 开头，后面随便写。然后用渠道 `dev` 登录，`svcaccount.Identity` 这样填：

| 字段 | 值 |
| --- | --- |
| `Channel` | `dev`（常量 `DevChannel`） |
| `OpenID` | 随便一个账号名，不能为空 |
| `Credential` | `login.dev_token` 的值，后面可以接 `#<密码版本>` |

登录之后的流程与正式渠道完全一样。

凭据后面接 `#<密码版本>` 用来模拟改密码，例如 `dev-local#2`。版本与上次不同时，这个账号此前的游戏账号 token 全部失效，规则见“[改密码后吊销游戏账号 token](#改密码后吊销游戏账号-token)”。不带 `#` 的凭据不给版本，account 不动。

`login.dev_token` 不写或留空，开发登录就是关的。生产配置里写了它，account 进程不启动。生产配置指 `env`、`app.env`、`environment` 任意一个是 `prod` 或 `production`。

## 接正式渠道

应用商店、平台 SDK、自建账号都接在 `services/account/login_channels.go` 的 `verifyChannel` 里。除了渠道 `dev`，每一次登录都会走到这里，缺省全部拒绝。

按 `identity.Channel` 分支，把 `identity.Credential`（平台 token、签名、收据）拿去向那个渠道验：

```go
switch identity.Channel {
case "appstore":
	return verifyAppStore(ctx, identity) // 你自己写的验签函数
}
```

生成的 `verifyChannel` 把第一个参数写成了 `_`，要用它时改名成 `ctx`。

account 按下面三条信任 `verifyChannel` 的回答，接渠道时都要守住：

| 情况 | 返回 |
| --- | --- |
| 不认识的渠道，或者凭据验不过 | 包着 `svcaccount.ErrIdentityDenied` 的错误 |
| 问不到渠道（超时、对方 5xx） | 包着 `svcaccount.ErrVerifierUnavailable` 的错误，不能当成验过了 |
| 验过了 | `svcaccount.Verified`，其中 `OpenID` 取渠道回答里的用户标识 |

**`Verified.OpenID` 不能照抄客户端提交的 `identity.OpenID`。** 否则拿自己的凭据配上别人的 open id，就能登进别人的账号。

渠道的密钥、地址这类配置，写成带 `config` 标签的结构体，用 `app.LoadConfig` 读。写法照 `login_dev.go` 的 `devLoginConfig`；需要 Registry 时照 `identityVerifier` 的 `BindRegistry`。不要直接读环境变量。

### 同一个渠道服务多个游戏

渠道确认的是一个人（渠道加 open id）。account 在每个游戏里给他一个不同的账号号。

`verifyChannel` 收到的 `identity.Game` 是这次登录的游戏，已经按 `account.default_game` 补过。同一个渠道在不同游戏用不同应用号时，按它分支。验证器返回的身份决定是哪个人，游戏不能由验证器改。

## 改密码后吊销游戏账号 token

account 没有改密码或换绑的路径。身份由渠道确认，密码在渠道那一侧。你要做的是让 `verifyChannel` 在回答里带上**凭证版本** `Verified.CredentialVersion`：密码版本号、最后改密时刻、换绑次数都可以。

account 每次登录都拿它和身份记录上存的版本比较：

| 渠道这次给的版本 | account 怎么做 |
| --- | --- |
| 空（渠道不提供） | 不动，已存的版本保留 |
| 第一次见到 | 只记录 |
| 与存的相同 | 不动 |
| 与存的不同 | 游戏账号 token 的代数加一，换成新版本 |

代数加一之后，这个人此前签发的游戏账号 token（gt2）全部失效，之后签发的照常可用。代数和凭证版本记在身份上，各游戏共用：在任何一个游戏登录时发现变化，他在所有游戏里的旧 token 一起失效。它和 `RevokeGameTokens` 用的是同一个计数。

填这个字段时注意：

- 它是字符串，至多 128 字节。account 只比较是否相等。超长时登录答 `svcaccount.ErrIdentityInvalid`。
- 只在凭证真的变了时才能变。每次登录都不同的值（会话 token、随机数）会让每次登录都吊销一次。
- 不要放密码本身。
- 被封的账号登录照样被拒，但版本变化照样记下。解封之后旧 token 不会复活。

### 当场吊销

凭证版本要等玩家下一次登录才起作用。报告泄露、换绑、改密之后要立刻踢掉旧 token，用手动接口：

| 谁来做 | 怎么做 |
| --- | --- |
| 渠道或账号中心 | 经总线调 `svcaccount.Accounts` 的 `RevokeGameTokens(ctx, accountID)` |
| 运维 | login 模块的 `accountctl revoke-game-tokens -account <账号号>` |

`accountID` 是这个人在任何一个游戏里的账号号，也就是 `Login` 返回的那个。

## 给客户端一个登录入口

account 只在内部总线上，客户端连不到它。两种做法：

- 装 portal：`roost module add portal`。客户端经 HTTP 登录拿账号票据，带 game 时一并拿游戏账号 token。
- 由工程自己的入口代客户端调 account。

## 改玩家号和名字规则

模块写下的文件归工程所有，可以直接改：

| 想改什么 | 改哪里 |
| --- | --- |
| 把区服编进玩家号（高位是服、低位是序号） | `login_player_id.go` 的 `Allocate` |
| 角色名规则 | `collaborators.go` 的 `NameRules` |
| 关掉 account 的指标 | 配置里写 `service_metrics.enabled: false`，或者让 `collaborators.go` 的 `Metrics()` 返回 `nil` |

玩家号的缺省做法是 account 的 Redis 里的一个 INCR 计数器，键是 `<account.key_prefix>:player_id`。号从 100001 起，全服一个计数器，不分服。Redis 出错时 `Allocate` 返回错误，不发号，建角失败可以重试。

不带 game 的工程只登录、拿游戏账号 token，不建角，所以玩家号计数器不会被调用。

## 文件

模块在 `services/account/` 下写五个文件：

| 文件 | 内容 |
| --- | --- |
| `collaborators.go` | 交给 account Mod 的四项：`Verifier()`、`Allocator()`、`NameRules()`、`Metrics()` |
| `login_dev.go` | 开发登录：渠道 `dev`（`DevChannel`），凭据是配置里的 `login.dev_token` |
| `login_channels.go` | 工程自己的渠道入口 `verifyChannel`，缺省全部拒绝 |
| `login_player_id.go` | 玩家号计数器 |
| `login_test.go` | 模块自带的用例，名字都以 `TestLogin` 开头 |

`NameRules()` 的缺省规则是：去掉首尾空白后长度 1 到 32 字节，中间不含空格、制表符和换行。只有 `CreateRole` 那条路用得到它。

`Metrics()` 缺省把 account 的计数写进进程的指标注册表，在 ops 的 `/metrics` 端点上是 `service_*` 序列。

模块自己没有状态。账号和角色映射都在 account 服务的存储里。账号号由 account 自己的计数器发，键是 `<account.key_prefix>:account_id`，不经这里的玩家号计数器。

模块不带联动文件，和别的模块一起装时不会多写东西。

## 配置

| 键 | 写在哪 | 缺省 | 说明 |
| --- | --- | --- | --- |
| `login.dev_token` | `configs/service/config.account.yaml` | 空，开发登录关闭 | 开发登录的令牌，渠道 `dev` 的凭据。必须以 `dev-` 开头。生产配置里写了它，account 进程不启动 |

## 错误

模块不定义自己的错误码，拒绝时用 account 的错误：

| 错误 | 什么时候 |
| --- | --- |
| `svcaccount.ErrIdentityDenied`（560102） | 开发登录关着，开发凭据不对，或者渠道没接。验证器返回的其他错误，account 也按它答 |
| `svcaccount.ErrIdentityInvalid`（560101） | 登录提交的 `Channel` 或 `OpenID` 为空，验证器返回的渠道或 `OpenID` 为空，或者 `CredentialVersion` 超过 128 字节 |
| `svcaccount.ErrVerifierUnavailable` | 问不到渠道。account 原样返回，不会改成“被拒绝” |

## 限制

- 模块不做任何渠道验签。`verifyChannel` 缺省一个渠道都没接，doctor 的 `collaborators:account` 变 OK 只说明拒绝桩被换掉了。上线前要自己接渠道。
- 开发令牌只是一道门槛。知道 `login.dev_token` 的人可以用任何账号名登录，所以只把它写在开发配置里。
- 生产环境拒绝开发令牌，靠的是配置里的环境键（`env: prod` 等）加 `dev-` 前缀。没写环境键的预发环境带着令牌，谁都可以冒充任何账号。预发配置里不要留这个键，发布前用 `roost config check --production` 检查，它按 `dev-` 前缀认开发值。
- 玩家号计数器和 account 的数据同生共死。Redis 被清，或者换了 `account.key_prefix` 却没搬数据，计数器会从头再数，发出重复的号。备份和迁移时把 `<account.key_prefix>:player_id` 这个键算在内。
- 有玩家之后不要调小 `login_player_id.go` 里的 `firstPlayerID`，调小会把已经发出去的号再发一遍。
- 凭证版本带来的吊销在下一次登录时才生效。玩家改了密码却没有再登录，旧 token 一直有效到过期。要立刻吊销，调 `RevokeGameTokens`。
- 工程已经有自己的 account 协作者时装不上。保留你自己的实现就行，可以借鉴的是两点：“拒绝”和“问不到渠道”分成两种错误，返回渠道确认的身份。
- 自带的用例不经过真实的 Redis、真实的渠道和真实进程。接了渠道之后，验签和超时的行为要自己测。

## 测试

```sh
roost module verify account_auth
```

它跑 `services/account` 包里名字匹配 `^TestLogin` 的用例，覆盖四件事：开发令牌的对、错、关和生产配置拒绝，开发凭据带密码版本时旧的游戏账号 token 被拒，渠道缺省全拒，计数器的键和 Redis 出错时不发号。用例里的 account 是真实的 `svcaccount.Service`，存储在内存里，Redis 是只实现 INCR 的替身。
