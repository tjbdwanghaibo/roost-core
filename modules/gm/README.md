# gm

给运维和客服用的命令入口，用来做加币、发补偿邮件、发起换服这类可信操作。模块只管四件事：登记命令、要求填写操作者和备注、记审计日志、把业务错误码带回给调用方。HTTP 监听、token 认证和请求期限都沿用框架 ops 的 `/admin` 端点，模块不另开端口。

```sh
roost module add gm
```

不依赖别的模块，只需要 game 模板自带的 ops Mod。没有模块依赖它。

模块自己不带任何命令。wallet、bag、profile、mailbox、rehome、notice 里哪个和 gm 同时装着，就多出对应的命令，先装哪个都可以。

模块没有客户端协议，不往实体上加字段，也没有自己的配置键。

## 打开运维入口

安装不会自动打开 `/admin`，也不会生成 token。按部署环境在配置里打开 ops 的 admin：

```yaml
ops:
  enabled: true
  addr: 127.0.0.1:9100
  admin_enabled: true
  admin_token: "${OPS_ADMIN_TOKEN}"
```

`${OPS_ADMIN_TOKEN}` 表示部署时注入真实的 token，不要照抄这个字符串。

| 配置键 | 作用 |
| --- | --- |
| `ops.enabled` | 打开 ops 端点 |
| `ops.addr` | ops 监听地址，默认 `127.0.0.1:9100` |
| `ops.admin_enabled` | 打开 `/admin` 命令。打开时必须写 `ops.admin_token` |
| `ops.admin_token` | `/admin` 的令牌 |
| `ops.allow_dev_token` | 允许使用 `dev-` 开头的开发 token。生产配置即使写了它也会拒绝 `dev-` token |
| `ops.admin_timeout` | 一条命令的执行期限，默认 `10s` |

## 执行一条命令

装了 wallet 之后，给玩家 1001 加 100 金币：

```sh
curl -sS -X POST http://127.0.0.1:9100/admin/execute \
  -H "X-Admin-Token: $OPS_ADMIN_TOKEN" \
  -d '{"name":"gm.player.coins","operator":"support-17","payload":{"player_id":1001,"delta":100,"note":"工单 42 已核对"}}'
```

ops 提供两个端点：

| 端点 | 作用 |
| --- | --- |
| `GET /admin/commands` | 列出本进程的全部 admin 命令名。现有 GM 命令都以 `gm.` 开头 |
| `POST /admin/execute` | 执行一条命令 |

认证用请求头 `X-Admin-Token: <token>`，或者 `Authorization: Bearer <token>`。

### 请求

```json
{
  "name": "gm.mail.send",
  "operator": "support-17",
  "trace_id": "incident-42-send-1",
  "payload": {
    "player_id": 1001,
    "subject": "故障补偿",
    "body": "维护期间奖励补发",
    "attachment": {"type": "coins", "amount": 100},
    "request_id": "incident-42-player-1001",
    "note": "工单 42 已核对"
  }
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `name` | 是 | 命令名 |
| `operator` | 是 | 操作者，1 到 64 字节 |
| `trace_id` | 否 | 用来在日志里对齐这次调用。不填时 ops 会生成一个 |
| `payload` | 是 | 命令参数，一个 JSON 对象。出现命令不认识的字段会被拒绝 |
| `payload.note` | 是 | 备注，1 到 256 字节 |

`operator` 和 `payload.note` 不能是空白，必须是合法 UTF-8。不满足时答 `gm_invalid`，命令不执行。

### 应答

请求交给命令表之后，应答是一个 JSON 对象，字段有 `name`、`trace_id`、`ok`、`message`、`data`、`started_at`、`ended_at`。成功时 `ok` 为 `true`，命令的结果在 `data` 里。命令被拒绝时 `ok` 为 `false`，`data.code` 是业务错误码。基础设施异常时 `data.code` 是框架的 internal 码。

请求在交给命令表之前就被 ops 拒绝时，应答只有 `ok` 和 `error` 两个字段。这包括 401、503、admin 没打开的 404，以及请求体不是合法 JSON 的 400。

| HTTP 状态 | 含义 |
| --- | --- |
| 200 | 执行成功 |
| 400 | 请求体不是合法 JSON，或者命令参数、审计信息不合法（`gm_invalid`） |
| 401 | token 不对 |
| 404 | admin 没打开，或者没有这条命令 |
| 405 | `/admin/execute` 用的不是 POST |
| 500 | 命令被业务拒绝或执行出错，原因看 `data.code` |
| 503 | 进程正在停止，命令没有执行 |
| 504 | 命令没有在 `ops.admin_timeout` 内结束，结果未知 |

## 命令

每条命令的 payload 都还要带 `note`。`player_id` 可以写玩家唯一号，也可以写完整的 EntityID。

| 同装模块 | 命令 | payload | 成功时的 `data` |
| --- | --- | --- | --- |
| [wallet](../wallet/README.md) | `gm.player.coins` | `player_id`、`delta`。正数增加，负数扣除，不能为 0 | `player_id`、`entity_id`、`balance` |
| [bag](../bag/README.md) | `gm.player.add_item` | `player_id`、`item_id`、`count`，后两个必须是正数 | `player_id`、`entity_id`、`item_id`、`count`（该道具的持有量） |
| [profile](../profile/README.md) | `gm.player.add_exp` | `player_id`、`amount`，必须是正数 | `player_id`、`entity_id`、`levels_gained` |
| [mailbox](../mailbox/README.md) | `gm.mail.send` | `player_id`、`subject`、`body`、`attachment`（可选）、`request_id` | `mail_id`、`recipients` |
| [rehome](../rehome/README.md) | `gm.player.rehome` | `player_id`、`to`，`to` 必须是正数 | `player_id`、`accepted`、`transfer_id`、`from`、`to` |
| [notice](../notice/README.md) | `gm.notice.announce`、`gm.notice.marquee` | `text`、`key` | `kind`、`key` |

几条命令的细节：

- `gm.player.coins`、`gm.player.add_item`、`gm.player.add_exp` 经生成的 Sender 进正式的 Nest 事务。调用一次就执行一次，不判重。
- `gm.mail.send` 发单人补偿邮件。`subject` 不能为空。`request_id` 是你自己定的稳定业务键，1 到 64 字节，和 `trace_id` 无关。同一件事不管重试几次、换哪个进程，都用同一个 `request_id`，重发得到的是同一个 `mail_id`。附件的写法见 mailbox 的 README。
- `gm.player.rehome` 发起单个玩家换服。它不受玩家冷却和目标白名单约束，但各模块登记的换服检查照样生效。
- `gm.notice.announce` 发公告，`gm.notice.marquee` 发跑马灯。`key` 是稳定业务键，同一个键的内容不能变。命令直接调 notice 的服务端入口，不经 Nest。

## 给自己的功能加一条命令

在工程的 `game/modules/gm/` 下新写一个文件，在 `init` 里登记：

```go
func init() {
	Register(Definition{Name: "gm.player.reset_daily", Description: "重置每日状态：{player_id, note}", Handler: resetDaily})
}

func resetDaily(ctx context.Context, registry *app.Registry, command admin.Command) (admin.Result, error) {
	payload, err := Decode[struct {
		Audit
		PlayerID int64 `json:"player_id"`
	}](command)
	if err != nil {
		return admin.Result{}, err
	}
	unique, full, err := PlayerIDs(payload.PlayerID, player.EntityKindPlayer)
	if err != nil {
		return admin.Result{}, err
	}
	// 用 nestClient(registry) 拿到 Nest 客户端，再调你自己的 Sender，目标是 full
	return admin.Result{Data: map[string]any{"player_id": unique, "entity_id": full}}, nil
}
```

文件要导入标准库的 `context`、框架的 `framework/app` 和 `infra/observe/admin`，以及工程里的 `game/entities/player`。

写命令时注意三点：

- payload 结构体要内嵌 `Audit`，否则 `note` 会被当成未知字段拒绝。
- `Handler` 在实体锁之外执行。要改实体只能调生成的 Nest Sender，不能直接改 DAO。
- 参数不合法时返回 `Invalid(reason)`，调用方会在 `data.code` 里看到 `gm_invalid`。

## 替换已有命令的执行部分

有时一条现成的命令要多做一点事，比如加经验时还要同时改另一个实体。服务初始化时调 `Replace`，换掉这条命令的业务执行部分。必填检查、审计日志和停止后的拒绝保持不变。

profile 的联动为此提供了 `ProfileAddExpCommand(grant)`。它复用参数解析和应答，只把发放那一步交给你：

```go
err := gm.Replace(registry, gm.ProfileAddExpCommand(grantExp))
```

`grantExp` 的签名是 `func(ctx context.Context, registry *app.Registry, full, amount int64) (int32, error)`。`full` 是玩家的 EntityID，返回值是升了几级。它里面同样只能调 Nest Sender。

不要改 `gm.go` 里 `install` 包的那一层。停止后的拒绝、`operator` 和 `note` 的检查、审计日志、把业务码写进 `data.code`，都在这一层。

## 服务端接口

都在 `game/modules/gm/gm.go`。

| 接口 | 作用 |
| --- | --- |
| `Register(def Definition)` | 登记一条命令。只在 `init` 里调。名字为空、`Handler` 为 nil 或重名时 panic |
| `Replace(registry *app.Registry, def Definition) error` | 替换一条已登记命令的业务执行部分。模块没启动或已停止时返回 `gm_unavailable`，命令没登记过或 `Handler` 为 nil 时返回 `gm_invalid` |
| `Start(registry *app.Registry) (func(context.Context) error, error)` | 模块的运行时入口。启动时把登记的命令按名字顺序装进框架的 admin 命令表（`app.ModAdmin`）。返回的 stop 函数调用之后，再执行命令一律答 `gm_unavailable`。一条命令都没有也能启动 |
| `Decode[T any](command admin.Command) (T, error)` | 把 payload 解成结构体。有未知字段或多余内容时返回 `gm_invalid` |
| `Audit` | 内嵌进 payload 结构体，带 `note` 字段 |
| `PlayerIDs(raw int64, kind entity.EntityKind) (unique, full int64, err error)` | 接受玩家唯一号或完整 EntityID，返回两种写法 |
| `Invalid(reason string) error` | 带 `gm_invalid` 码的参数错误 |

`Definition` 有三个字段：`Name`、`Description`、`Handler`。`Handler` 的签名是 `func(context.Context, *app.Registry, admin.Command) (admin.Result, error)`。

## 错误码

定义在 `internal/errors/gm.go`。

| 码 | 含义 |
| --- | --- |
| `gm_invalid` | 命令参数或审计信息不合法 |
| `gm_unavailable` | admin 命令表不可用，模块已停止，或者命令依赖的能力不在 |

功能模块的命令被拒绝时，`data.code` 是那个模块自己的错误码。

## 日志

每次执行记两条 Info 日志，按 `trace_id` 对齐：

| 日志 | 时机 | 字段 |
| --- | --- | --- |
| `gm: executing` | 执行前 | `command`、`trace_id`、`operator`、`note` |
| `gm: completed` | 执行后 | `command`、`trace_id`、`operator`、`code` |

`code` 是结果码：成功是 0，被拒是业务码，基础设施异常是 internal。

必填检查没过，或者模块已经停止时，命令没有开始执行，这两条都不记。框架 admin 层自己的 `admin command started` 和 `admin command finished` 两条日志仍然会有。

具体的玩家变更由各模块的联动自己记。wallet 记 `wallet: GM adjustment confirmed`，bag 记 `bag: GM grant confirmed`，profile 只在升了级时记 `profile: level gain confirmed`。这些日志在事务提交返回之后才写。

## 限制

- `operator` 是调用方自己填的名字，模块不认证它。模块不做个人账号、权限分级和双人审批，拿到 admin token 的人能执行全部命令。需要这些时，在前面加一层自己的运营后台，把这个模块当作执行层。
- 加减币、加道具、加经验不判重，也不自动重试。网络超时或 504 不等于没生效，不要盲目重发。先按 `trace_id` 查日志确认。需要可以放心重试的补偿，用 `gm.mail.send` 加稳定的 `request_id`。
- 公告和跑马灯靠 `key` 去重。同一个键重发不会多存历史，但在线推送可能重复。
- 命令不会创建玩家。目标玩家由 Nest 冷加载，没建档的玩家不会被自动创建。
- 命令只作用于本进程能加载到的实体。
- 现有命令都针对单个玩家。没有全服发放，也没有按条件筛选。
- 审计只是日志。不记 token，不记整份 payload，也不落库，留存多久取决于你的日志系统。同一个请求重试并再次确认时，日志会再记一次，不要把日志当资产流水用。
- `gm.mail.send` 先用一条只读的 Nest 请求确认收件人存在，再在实体锁之外调 mail 服务。它不改玩家余额，奖励在玩家领取附件时才到账。道具在不在表里、背包有没有空间，也要到领取时才核对。
- `gm.player.rehome` 返回 `accepted` 只表示已受理。最终绑定到哪个服，要查 account 的角色记录。
- 换服提交之后、删除源库之前源服崩溃，源库会留下一份旧档。源服重启时由 rehome 的起服核对认出并清理，仍需运维介入的情形见 [rehome](../rehome/README.md) 的说明。
- 模块需要 ops Mod。admin 命令表取不到时，`Start` 返回 `gm_unavailable`。

## 测试

```sh
roost module verify gm
```

模块自带的用例直接对 admin 命令表执行，不经过真实的 ops HTTP。各联动的用例里，提交器、mail RPC、chat 服务、account 和实体交出都是替身。

要走真实入口，可以在框架仓库里跑 [scripts/test-operations-real.sh](../../scripts/test-operations-real.sh)。它生成 game-demo，经真实的 ops HTTP 发补偿邮件并让玩家通过 TCP 领取，再用 `gm.player.rehome` 把玩家换到另一个服。脚本需要你提供 Mongo 副本集和 NATS（环境变量 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`），用 `OPERATIONS_REAL_OUT` 指定一个绝对路径存放输出，并且本机要装有 `etcd` 和 `redis-server`。
