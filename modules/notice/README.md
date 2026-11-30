# notice

让服务端发全服公告和跑马灯。一段文字以系统身份发到 chat 的世界频道，存进频道历史，并推给本进程在线的玩家。公告和跑马灯走的是同一条路，区别只是文字前缀。

```sh
roost module add notice
```

依赖 [chat](../chat/README.md)，安装时会把它一起装上。没有模块依赖它。同时装着 [gm](../gm/README.md) 时，多出两条运维命令。

模块只有一个给服务端代码调用的入口。它没有客户端协议，不往实体上加字段，也没有配置键和配置表。

运行时需要 chat 服务。业务服务在 `roost.yaml` 里要有 `uses: [chat]`，装 chat 时安装器会补上。启动时取不到 chat 的能力，进程起不来。

## 用法

### 从服务端代码发一条

```go
publisher, err := notice.FromRegistry(registry) // game/modules/notice 包
if err != nil {
	return err
}
err = publisher.Publish(ctx, "announce", "维护完成", "maintenance-20261112")
```

`Publish` 的三个参数是类别、正文和业务键。

类别决定文字前缀：

| `kind` | 前缀 | 用途 |
| --- | --- | --- |
| `"announce"` | `公告：` | 公告 |
| `"marquee"` | `跑马灯：` | 跑马灯 |

`key` 是这一次业务事件的稳定键，比如维护单号。同一个键重发不会多存一条历史，所以超时之后可以放心重试。同一个键的正文不能变。两种类别的键互不相干，同一个键可以各发一次。

`Publish` 会等 chat 服务应答。不要在 Nest handler 的事务里直接调，放到事务之外，或者经 effect 在提交之后发。

### 在客户端显示

客户端不用接新协议。公告就是一条世界频道的聊天消息：

- 服务端用 `ChatMessage` 推送。消息的 `System` 为真，`FromID` 为 0。
- `Text` 以 `公告：` 或 `跑马灯：` 开头，客户端按前缀选表现。
- 推送可能漏。客户端用 `ChatHistory` 读世界频道，按 `Seq` 补读和去重。

这两条协议的字段见 chat 的 README。

### 用运维命令发

同时装着 gm 模块时，可以经 ops 的 `/admin` 入口发：

```sh
curl -sS -X POST http://127.0.0.1:9100/admin/execute \
  -H "X-Admin-Token: $OPS_ADMIN_TOKEN" \
  -d '{"name":"gm.notice.announce","operator":"support-17","payload":{"text":"维护完成","key":"maintenance-20261112","note":"工单 42"}}'
```

安装不会自动打开 `/admin`，也不会生成 token。怎么打开见 gm 的 README。

### 周期播放

模块自己不定时播放。用工程自己的调度器，每次播放调一次 `Publish`，每次用一个新的稳定键，比如 `活动号-第几次`。

### 加一种展示类别

模块的代码装完就归工程，直接改：

1. 在 `game/modules/notice/notice.go` 的 `Publish` 里加一个 `kind` 和它的前缀。
2. 需要运维命令时，在 `game/modules/gm/notice.go` 的 `init` 里再登记一条：

   ```go
   Register(Definition{Name: "gm.notice.popup", Description: "发弹窗公告：{text, key, note}", Handler: publishNotice("popup")})
   ```

## 服务端接口

都在 `game/modules/notice/notice.go`。

| 接口 | 作用 |
| --- | --- |
| `FromRegistry(registry *app.Registry) (*Publisher, error)` | 取模块启动时发布的入口。模块没启动时返回错误 |
| `(*Publisher).Publish(ctx context.Context, kind, text, key string) error` | 发一条公告或跑马灯 |
| `Start(registry *app.Registry) (func(context.Context) error, error)` | 模块的运行时入口。只发布 `notice.publisher` 这个能力，不起后台任务，不登记运维命令，也不要求进程里有 ops 的 admin 命令表 |
| `Capability` | 能力名，值是 `notice.publisher` |
| `ErrInvalid`、`ErrStopped` | `Publish` 返回的两个错误，见[错误](#错误) |

`Publish` 实际调的是 chat controller 的 `AnnounceWorld(ctx, 前缀+text, "notice:"+kind+":"+key)`。

`Start` 经生成的 `controllers.FromRegistry` 取 chat 的系统发布入口。它要求 Nest 客户端已经发布，有 chat 协议的进程里总有。

## 运维命令

模块自己不登记命令。两条命令在联动文件 `game/modules/gm/notice.go` 里，经 gm 的登记点装进运维命令表。两个模块都装着时才有这个文件，先装哪个都可以。

| 命令 | 作用 |
| --- | --- |
| `gm.notice.announce` | 发公告 |
| `gm.notice.marquee` | 发跑马灯 |

两条命令的 payload 相同：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `text` | 是 | 正文 |
| `key` | 是 | 稳定业务键，同一个键的内容不能变 |
| `note` | 是 | 备注，gm 的必填项 |

请求还要带 `operator`。成功时 `data` 是 `{"kind": …, "key": …}`。

命令沿用 gm 的必填检查和审计：执行前后各记一条日志，按 `trace_id` 对齐。命令在实体锁之外调 `Publish`，不经 Nest。

被拒绝时，原因在应答的 `data.code` 里：

| `data.code` | 什么时候出现 |
| --- | --- |
| `gm_invalid` | 缺操作者或备注，正文或键不合法，或者 payload 带了未知字段 |
| `gm_unavailable` | notice 没启动或已经停止 |
| 其他 | chat 的错误原样返回。错误带码时是它的码，不带码时是框架的 internal 码 |

## 错误

模块没有客户端协议，所以没有自己的业务错误码。`Publish` 返回的错误可以用 `errors.Is` 判断：

| 错误 | 含义 |
| --- | --- |
| `notice.ErrInvalid` | 类别、正文或键不合法。这时没有调 chat |
| `notice.ErrStopped` | 模块没启动或已经停止。文案是 `notice: publisher is stopped` |
| 其他 | chat 的错误，原样返回 |

## 日志

`Publish` 成功记一条 Debug 日志 `notice: publish completed`，字段是 `kind` 和 `key`，不打印正文。同一个键重发成功时会再记一次，不要拿它当发布流水。

## 限制

- 只有服务端能发。没有玩家发公告的协议。
- 不做定向公告，不能按服、按渠道或按玩家发。也不做富文本和多语言。需要定向或带结构的公告，另写协议。
- 没有公告列表和已读状态，也没有“登录时弹出最新公告”的入口。公告和玩家发言共用世界频道的历史，缺省只保留最近 200 条，被挤出去之后就读不到了。需要长期可查的公告，另写一套存储。
- 前缀加正文至多 256 字节，这是 chat 的 `MaxTextBytes`。算下来公告正文至多 247 字节，跑马灯至多 244 字节。正文必须是合法 UTF-8，不能全是空白。
- `key` 必填，至多 64 字节，不能全是空白。
- 同一个键换了正文再发，新正文不会存下来。改了内容就换一个键。
- 去重只在 chat 服务还记着这个键的时候有效。公告被挤出历史之后再用旧键重发，可能被 chat 拒绝，也可能当成新公告再存一条。不要拿很久以前的键重发。
- 重试时在线推送可能重复。客户端按 `Seq` 去重。
- 只推给本进程在线名单里的玩家，多个 game 进程之间不互相转发。别的进程上的玩家靠 `ChatHistory` 补读。也可以在每个进程各调一次 `Publish`，用同一个 `key`，历史只存一条。
- 玩家进了 chat 的在线名单才收得到推送。缺省情况下，玩家发过言或翻过历史之后才加入。装了 [enter](../enter/README.md) 时，进入游戏就加入。
- 推送不保证送达，失败不重试。chat 服务里存下的那条才是记录。
- 运维命令只在装了 gm 时才有。没装 gm 时，只能由工程自己的服务端代码调 `Publish`。
- 模块停止之后，`Publish` 一律返回 `notice.ErrStopped`。
- 系统消息入口、在线名单的其他限制，见 chat 的 README 的“限制”一节。

## 测试

```sh
roost module verify notice
```

同时装着 gm 时，这条命令也会跑两条运维命令的用例。

模块自带的用例是离线的，chat 服务用替身。真实的 NATS、Redis 和 TCP 推送、多进程广播、真实的 ops HTTP 都不在这些用例里，上线前请自己联调。
