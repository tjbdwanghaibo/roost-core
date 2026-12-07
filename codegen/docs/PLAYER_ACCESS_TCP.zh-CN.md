# Player TCP 接入

玩家客户端通过 TCP 直接连到业务进程时，用的就是这套接入：listener、帧协议、主动推送和资源上限由生成代码提供，登录票据的校验由应用在 `auth.go` 里实现。
`access.player` 是与传输无关的协议分发层，TCP 是单独声明的一种传输。两者分开，所以测试可以绕过 socket，以后加别的传输也不影响 Entity、Component 和 Nest handler。

给服务加玩家 TCP 接入、写登录鉴权、从业务代码推送消息、准备上线时读这篇。独立 Gate 部署和浏览器用的 WebSocket 监听见[网关设计](../../docs/networking/gateway.md)；WebSocket 监听要求先有 tcp，用 `roost add transport websocket` 添加。

最短路径：

```bash
roost add access player --service game
roost add transport tcp
# 在 internal/access/player/tcp/auth.go 里实现票据校验
roost config enable player-tcp
```

## 1. 生成的文件

`roost add transport tcp` 会在 `roost.yaml` 的 `access.player.transports` 里加上 tcp，并生成下面这些文件：

| 路径 | 所有者 | 用途 |
| --- | --- | --- |
| `internal/access/player/tcp/server_gen.go` | codegen | listener、帧、Session、主动推送、Mod 生命周期 |
| `internal/access/player/tcp/server_gen_test.go` | codegen | 帧往返、分配前限包、Principal 隔离、主动推送测试 |
| `internal/access/player/tcp/auth.go` | 应用 | 校验登录票据；`project sync` 不覆盖 |
| `cmd/playerprobe/main.go` | codegen | 只做连接和鉴权的探针 |
| `configs/examples/access.player.tcp.yaml` | codegen | 自动写入 Service 配置时使用的安全默认值参考 |
| `docs/PLAYER_ACCESS_TCP.zh-CN.md` | codegen | 项目内的接入说明 |

刚生成的工程有两道独立的关闭防线：`auth.go` 默认返回 `gateway.ErrUnauthenticated`，listener 默认不开。这样脚手架不会一生成就暴露一个相信客户端自报 PlayerID 的公网端口。

**需要玩家换网续传时**：普通 TCP / WebSocket 不需要 Dual。生成的嵌入式 `player_access.tcp.dual` 是空保留段，不能通过它监听 KCP。要用 KCP Hybrid，请在独立 Gate 的 `player_access.gate.dual` 配置监听与 X25519 私钥；这不是新的 `access.player.transports` 条目。让 Dual 端口的 TCP/UDP 及换网后的流量到达持有会话的同一进程，上线前运行生成服务的 `--check-config`。双方协商 RM01 后可在恢复期内接回原会话；没有玩家 Gate QUIC 监听。见[Gate 配置与客户端接入](../../docs/networking/gateway-dual-transport.md#71-gate-配置)。

## 2. 帧协议

### 帧头

固定头 16 字节，整数用网络字节序：

| 偏移 | 长度 | 字段 | 规则 |
| --- | ---: | --- | --- |
| 0 | 2 | magic | ASCII `RS` |
| 2 | 1 | version | 当前为 2；旧格式直接拒绝 |
| 3 | 1 | flags | bit0 为推送；bits1..2 为载荷类型：0=PB、1=Sync、2=Lockstep |
| 4 | 4 | message_id | 0 用于首帧鉴权及鉴权后的心跳；业务消息必须非零 |
| 8 | 4 | sequence | 非零；客户端命令按单连接递增 |
| 12 | 4 | payload_length | 分配内存前检查配置上限 |
| 16 | N | payload | 鉴权 token、空心跳，或按类型编码的 PB/Sync/Lockstep 字节 |

### flags 取值

| flags | 方向 | 含义 |
| ---: | --- | --- |
| 0 | 客户端 → 服务端 | PB 请求；`message_id=0` 时是鉴权帧或心跳 |
| 4 | 客户端 → 服务端 | Lockstep Notify。消息号必须在 ProtocolRegistry 显式注册，服务端不回成功 ACK |
| 1 | 服务端推送 | PB |
| 3 | 服务端推送 | Sync |
| 5 | 服务端推送 | Lockstep |

客户端发来的其他 flags 一律拒绝。Sync 上行在分发前就被拒绝，载荷类型 3 和其余保留位也会被拒绝。载荷类型必须和消息号注册的类别一致，改类型位拿不到更多业务权限。

### 连接流程

1. 连接后第一帧必须是鉴权帧：`message_id=0`、flags=0、token 非空。
2. 鉴权成功时，服务端回一个 sequence 相同的空鉴权响应。失败直接断开。
3. 之后的业务请求按连接串行 Dispatch，响应沿用请求的 sequence。
4. 服务端推送使用每个 Session 独立递增的服务端 sequence，不占请求/响应的 sequence 空间。客户端要分别维护两个方向的序号。

下面这些情况服务端会关闭连接：

- sequence 倒序或重复
- 保留 flag
- 未知协议
- 解码失败
- 内部业务错误

稳定的业务错误由项目 endpoint 编码成明确的 errcode 返回，不要靠断连表达。

### 心跳

鉴权后的心跳是 `message_id=0`、flags=0、payload 为空的帧，占用正常递增的客户端 sequence。开启心跳时，服务端回一个序号相同的空 ACK。

客户端要在 `idle_timeout` 到期前发心跳或正常请求。服务端单方面推送不会延长读期限。

### 请求超时

每次 Dispatch 都在连接 ctx 上派生一个以 `dispatch_timeout` 为截止的 ctx。Session 被关闭时连接 ctx 会被取消，在途 Dispatch 随之结束，读循环、连接槽和按 IP 计数随连接一起释放。Session 关闭的原因包括同 SessionID 重连替换、`CloseSessions` 和网络错误。

截止只结束等待，不撤销 handler 已准入的事务。超时后结果可能已经提交，所以客户端对非幂等请求要按幂等键重试，或者先查询。

handler 在截止之后仍返回的响应照常写回。写回用连接 ctx，受 `write_timeout` 约束。超过预算的请求计入 `player_tcp_dispatch_timeout_total`。

## 3. 鉴权

在应用所有的 `auth.go` 里校验票据：服务端签名、有效期、登录代次、设备绑定和重放信息。成功时返回非零 `PlayerID` 和非空 `SessionID`。

- 不要接受客户端自报的 PlayerID。
- 不要把长期签名密钥写进仓库、镜像或 `roost.yaml`。生产环境从 Secret/KMS 注入密钥。
- 在 LB 或 sidecar 终止 TLS，或者只在受保护的内网开放端口。

### 认证器读配置

认证器要读的配置（密钥引用、开关）需要先声明再读：

1. 在 `auth.go` 里定义带 `config:"..."` tag 的结构体。
2. 由接入玩家的服务声明它：在 `internal/service/<service>/service.go` 里加 `func (*Service) ConfigSchema() app.ConfigSchema { return app.SchemaOf(tcp.AuthConfig{}) }`。
3. 在 `newApplicationAuthenticator` 里用 `app.LoadConfig(cfg, &settings)` 读。

直接调用 `cfg.GetString(...)` 会被 doctor 的 config-reads 检查拒绝。没声明的键会被 `roost config check` 当成拼错。

```go
// internal/access/player/tcp/auth.go（另 import "github.com/tjbdwanghaibo/roost-core/framework/app"）
type AuthConfig struct {
	KeyRef string `config:"player_access.tcp.auth_key_ref" help:"签名公钥的 Secret 引用"`
}

type applicationAuthenticator struct{ keyRef string }

func newApplicationAuthenticator(cfg *viper.Viper) (Authenticator, error) {
	var settings AuthConfig
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return nil, err
	}
	// 按 settings.KeyRef 取密钥，构造不可变的校验器
	return applicationAuthenticator{keyRef: settings.KeyRef}, nil
}
```

服务已经有 `ConfigSchema` 时不要再写第二个方法。例如 game-demo 的 game 服务返回 `settings.Schema()`，这时在 `service.go` 里用一个结构体把两者匿名嵌在一起：

```go
type serviceConfig struct {
	settings.Config
	tcp.AuthConfig
}
```

`ConfigSchema` 改为返回 `app.SchemaOf(serviceConfig{})`。

不要把 `tcp.AuthConfig` 嵌进 `game/settings`。controller 引用 settings，`tcp` 包经接入层间接引用 controller，会形成 import 环。

### 会话身份

同一 SessionID 再次登录时，新连接替换旧连接。同一玩家可以同时保留多个不同 SessionID 的会话。

Principal 的 Claims 在 transport 内复制，业务拿到的 map 改了也不会反过来改会话身份。

## 4. 配置

`roost add transport tcp` 会把下面这块以关闭状态加进开发配置和生产示例，不覆盖其他 YAML 内容：

```yaml
player_access:
  tcp:
    enabled: false
    addr: 0.0.0.0:7000
    heartbeat_enabled: true
    request_rate: 100
    request_burst: 200
    max_connections: 10000
    max_connections_per_ip: 128
    max_handshakes: 1024
    max_handshake_bytes: 8192
    max_payload_bytes: 1048576
    handshake_timeout: 5s
    idle_timeout: 90s
    write_timeout: 5s
    shutdown_timeout: 10s
    dispatch_timeout: 3s
    login_timeout: 2s
    outbound:
      resident_bytes: 268435456
```

键都在 `player_access.tcp` 下。“取值范围”一列是代码里的硬上限，超出时启动报错：

| 键 | 生成值 | 取值范围 | 说明 |
| --- | --- | --- | --- |
| `enabled` | `false` | | 是否开启 listener。用 `roost config enable/disable player-tcp` 切换 |
| `addr` | `0.0.0.0:7000` | `host:port` | 监听地址 |
| `heartbeat_enabled` | `true` | | 是否接受鉴权后的空心跳。关闭后收到消息号 0 的帧会断连 |
| `request_rate` | `100` | 0–100000 | 每连接令牌桶每秒的持续速率。0 表示关闭限流 |
| `request_burst` | `200` | 1–100000 | 每连接令牌桶的突发额度 |
| `max_connections` | `10000` | 1–1,000,000 | 全进程连接数上限 |
| `max_connections_per_ip` | `128` | 1 到 `max_connections` | 单个 IP 的连接数上限 |
| `max_handshakes` | `1024` | 1 到 `max_connections` | 同时进行的鉴权数上限 |
| `max_handshake_bytes` | `8192` | 1–64 KiB | 登录票据的独立上限 |
| `max_payload_bytes` | `1048576` | 1–16 MiB | 单帧 payload 上限，上下行都检查 |
| `handshake_timeout` | `5s` | 不超过 1 分钟 | 鉴权期限 |
| `idle_timeout` | `90s` | 不超过 24 小时 | 读期限。服务端推送不会延长它 |
| `write_timeout` | `5s` | 不超过 1 分钟 | 写出一帧的期限 |
| `shutdown_timeout` | `10s` | 不超过 5 分钟 | transport 停机排空连接的预算 |
| `dispatch_timeout` | `3s` | 不超过 5 分钟 | 单个请求的总预算 |
| `login_timeout` | `2s` | 大于 0，不大于 `dispatch_timeout` | 登录请求里接入玩家可用的份额 |
| `outbound.resident_bytes` | `268435456` | 不小于 `max_payload_bytes + 16`，不超过 1 TiB | 全进程出站队列的字节合计上限 |

### 限流

`request_rate` 和 `request_burst` 定义每条连接的令牌桶，缺省每秒 100、突发 200。心跳和业务请求共用额度。

超出额度会断开连接，客户端只看到 EOF。服务端计 `player_tcp_rate_limited_total`，并记一条带 `player_id` 的 Debug 日志 `player tcp rate limit exceeded, closing connection`。

### dispatch_timeout 和 login_timeout

`dispatch_timeout` 应和 `nest.request_timeout` 一致，因为 handler 里一次 Nest 调用已经有这个预算。键缺省时取同一配置里的 `nest.request_timeout`，那个也没有就是 3s。`add transport tcp` 补这个键时，会按该服务配置里已有的 `nest.request_timeout` 写入。

`login_timeout` 是登录请求里“把玩家接入本进程”可用的份额，包括归属 Claim 和冷加载。缺省为 min(2s, `dispatch_timeout`)。传输层自己不用它，只通过 `Runtime.LoginTimeout()` 发布给登录端点。game-demo 的 EnterGame 超出这个份额时回 `login_timeout` 错误码，客户端重试。

### outbound.resident_bytes

它限制全进程所有连接出站队列的字节合计，包括排队中的帧和写协程已取走、还没写完的帧。缺省 256 MiB，计算口径和独立 Gate 的 `outbound.resident_bytes` 相同。

超出时推送当场被拒，返回 `gateway.ErrResidentBudgetExhausted`，计 `player_tcp_outbound_budget_exhausted_total`。连接不关闭，调用方也不等待。Entity Sync 推送遇到它会整轮重试。读循环自己的回包和心跳 ACK 计入预算，但不会被拒。

## 5. 开启监听

写完 `auth.go` 后执行：

```bash
roost config enable player-tcp
```

命令先确认鉴权已不是默认骨架，然后只修改 `enabled` 这一个值。临时停流用 `roost config disable player-tcp`，不用手工改 YAML。

生产配置要显式指定文件：

```bash
roost config enable player-tcp --file configs/service/config.game.prod.yaml
```

### 用探针验证连接和鉴权

生成的 `cmd/playerprobe` 能直接验证真实 socket 和鉴权，不用自己拼帧：

```bash
read -rsp "ticket: " ROOST_PLAYER_TOKEN; export ROOST_PLAYER_TOKEN; echo
go run ./cmd/playerprobe -addr 127.0.0.1:7000
unset ROOST_PLAYER_TOKEN
```

探针只从环境变量读 token，拒绝命令行参数，免得票据出现在进程列表里。它只做连接和鉴权，业务协议用 endpoint 集成测试验证。

## 6. 主动推送

从 App Registry 取生成的 TCP Runtime：

```go
transport, ok := app.Lookup[*playertcp.Runtime](registry, playertcp.Name)
if !ok {
	return gateway.ErrTransportUnavailable
}
if err := transport.PushPlayer(ctx, playerID, msgid.PlayerNotice, notice); err != nil {
	return err
}
```

`gateway` 是 `github.com/tjbdwanghaibo/roost-core/infra/network/gateway`。

| 接口 | 作用 |
| --- | --- |
| `PushPlayer` | 推给玩家全部已认证会话。协议只编码一次，入队即返回，不等 socket 写出 |
| `PushSession` | 只推给指定 SessionID。和 `PushPlayer` 一样，连接收不下时关闭该会话 |
| `PushSyncPlayer` / `PushSyncSession` | 发送已经编码好的原始 Sync 帧，flags=3，不经过 PB encoder |
| `PushLockstepPlayer` / `PushLockstepSession` | 发送已有的 Lockstep 广播或追帧字节，flags=5，只准入 |
| `TCPRuntime.PushLockstepSessionWritten` | 同上，但入队后等到写出才返回。只给 Lockstep 追帧页用，是 `lockstep.TCPSender` 的可靠通道 |
| `ActiveSessions` | 返回玩家当前在线的会话数 |
| `ErrSessionNotFound` | 玩家或会话离线 |
| `ErrTransportUnavailable` | listener 未启动或正在关闭 |

PB 推送用 ProtocolRegistry 里注册的 encoder。Sync 和 Lockstep 由调用方提供对应格式的合法字节，传输层仍检查外层包大小。

### 推送返回 nil 的含义

返回 nil 表示已准入，也就是帧已进入出站队列。每条连接有一条有界队列和唯一的写协程，按入队顺序写出，推送、回包和心跳 ACK 共用这条队列。

所以推送不需要 `fctx.BlockingError` 守卫。场景或帧同步循环逐会话推送时，一个停止读取的客户端拖不住别人。入队之后，调用方的 ctx 不再影响写出。

### 连接收不下时

一条连接收不下的情况：

- 排队加上写协程已取走未写完的帧超过 1024 帧
- 或超过 `max(2 MiB, 2 × (max_payload_bytes + 16))` 字节
- 或连接已关闭

这时这条连接立即注销并关闭，客户端看到断线，需要重连。连接槽、按 IP 计数和会话关闭事件照常各释放一次。

`PushPlayer` 只要还有其他连接收下就返回 nil，没有任何连接收下才返回错误。

### 入队前被拒

下面几种情况推送在入队前就被拒绝，返回错误，但不关闭连接：

- ctx 已结束
- payload 超过上限
- 全进程驻留预算 `player_access.tcp.outbound.resident_bytes` 用尽，返回 `gateway.ErrResidentBudgetExhausted`

### 写出失败

写协程在 `write_timeout` 内写不出一帧、只写出半帧或 socket 出错时，关闭该连接。

`PushLockstepSessionWritten` 的行为不同：写出失败或连接关闭时立即返回错误；ctx 结束时撤回还没开始写的这一帧，连接不因此关闭。它会等 socket，不能在业务 worker 上调用。

## 7. 运行时行为

### 分发和读写

- `ProtocolRegistry` Seal 之后通过原子替换的不可变快照无锁分发。
- 每条连接一个顺序读循环。同一玩家的多条连接之间仍可能并发，由 Nest 和业务契约协调。
- 每条连接两个 goroutine：读循环和写协程。推送方只入队。
- 已入队的帧在连接存活期间不合并、不丢弃。连接关闭时剩余的帧丢弃，客户端重连后恢复。
- 服务端推送序号在写出时分配。回包写出之后才读下一个请求。
- 读循环不为每个请求起 goroutine。

### 资源保护

- payload 在读到长度、检查上限之后才分配。小于 64 KiB 的 buffer 有界复用。
- 慢客户端只影响自己：排队加在途超过上限，或 `write_timeout` 内写不进的连接会被关闭。全部连接的合计受 `outbound.resident_bytes` 约束，超出的推送被拒、不断开。
- 响应和主动推送同样检查 payload 上限，绕不过入站的限包。
- 登录票据有独立的 8 KiB 上限。鉴权并发和单 IP 连接数都有硬上限。
- accept 出错时指数退避，连接满时立即拒绝。TCP 开启 keepalive 和 no-delay。
- 重复 SessionID 替换、主动推送和断线交错，都由锁和幂等注销保护。

### 停机

认证前的连接也会被跟踪。收到 SIGTERM 时先停 listener，再关闭全部连接，等 goroutine 退出。

生成的 transport Mod 通过 `StopBudget()`（`app.ModStopBudgetProvider`）把 `shutdown_timeout` 声明为停机预算。App 在 `shutdown.total_timeout` 之内按这个值给它排空连接的时间，兼容的 `Stop()` 路径也用它。

应用的 `shutdown.total_timeout` 必须大于 transport 的预算。生成的 `total_timeout` 已经算上了它。调大 `shutdown_timeout` 时要同步调大 total，`roost project doctor` 会按配置判断并给出建议值。

### 观测

core obs 自动记录以下指标：

| 类别 | 指标 |
| --- | --- |
| 连接 | `player_tcp_connections`、`player_tcp_connection_rejected_total` |
| 鉴权 | `player_tcp_auth_failure_total` |
| 帧 | `player_tcp_frame_error_total` |
| 限流 | `player_tcp_rate_limited_total` |
| Dispatch | `player_tcp_dispatch_duration`（histogram）、`player_tcp_dispatch_timeout_total`、`player_tcp_dispatch_error_total` |
| 写出 | `player_tcp_write_error_total`、`player_tcp_write_deadline_total`、`player_tcp_outbound_overflow_total`、`player_tcp_outbound_budget_exhausted_total` |
| 推送 | `player_tcp_push_total`、`player_tcp_push_error_total`、`player_tcp_push_no_session_total`、`player_tcp_push_closed_total` |
| 会话关闭事件 | `player_tcp_session_closed_dropped_total`、`player_tcp_session_closed_callback_panics_total` |

业务指标放在 Authenticator 或 Protocol middleware 里。不要把 PlayerID 或 SessionID 当标签，那会制造高基数。

## 8. 部署

Docker 和 Kubernetes 模板会为 player TCP 所属的 Service 声明 7000 端口。Kubernetes 只允许带 `roost.tjbdwanghaibo.io/player-access=true` 标签的调用方命名空间访问它。

改监听端口时，要同步更新 Service、LB、NetworkPolicy 和防火墙。

**独立 Gate 的可选玩家 KCP**：`roost add gate` 后，如需在玩家换网时保留原会话，可在 `player_access.gate.dual` 设置独立的 `addr` 与 `private_key`（`addr` 为空则关闭）。客户端显式配置该地址并固定对应公钥；同一端口的 TCP、UDP 及换网恢复流量必须到达原 Gate 进程。Hybrid 双方协商 RM01 后可在原 Session 仍有效时换源续传；不跨进程重启。这不改变嵌入 TCP，也不替换 MOBA 的原房间 KCP。见 [Gate Dual 部署与接入](../../docs/networking/gateway-dual-transport.md)。

Linux 上还要配置 `nofile`、listen backlog、conntrack 和 LB idle timeout。LB idle timeout 应略大于应用的 `idle_timeout`。

## 9. 上线检查

```bash
roost project doctor --workflow player-tcp
roost generate --check
go test ./...
go test -race ./...
go vet ./...
make build
```

`player-tcp` doctor 检查这些内容：

- transport 已声明
- 生成的 runtime 存在
- `auth.go` 是否仍是默认拒绝的骨架
- 目标 Service 的配置已启用，连接数和限包值都是正数

上线前还需要安全评审，并测试伪造、过期、重放的票据，以及错误的登录代次和设备绑定。

另外压测这些场景：半包和粘包、超大长度、慢头、错误 token、sequence 重放、客户端不读响应、多会话推送、一万连接、SIGTERM、LB 断连与重连。

## 10. 限制

- 请求超时只结束等待，不撤销已准入的事务。超时的请求结果可能已经提交，非幂等请求要带幂等键重试或先查询。
- 超时依赖 handler 遵守 ctx。不遵守 ctx 的阻塞调用不会被传输层抢占，会一直占着这条连接的读循环。
- 服务端推送不会延长 `idle_timeout`。客户端必须自己定时发心跳或请求；服务端支持心跳，不等于每种客户端 SDK 都会自动定时发送。
- 限流只按单条连接计算。重连会得到新的令牌桶，没有跨连接或集群范围的限流。
- 同一玩家的多条连接之间可能并发。不要把单条连接上的顺序当成玩家的全局顺序。
- 每条连接的出站队列上限没有配置键：帧数固定 1024，字节数按 `max(2 MiB, 2 × (max_payload_bytes + 16))` 算。超出时连接被关闭，队列里剩余的帧丢弃。
- Runtime 的推送接口只查本进程的连接，没有跨 Gate 的全局推送或全局在线目录。
- 内存推送不是可靠事务。必须送达的奖励、交易、邮件或跨服事件要先写持久化记录或 outbox，在线推送只作为低延迟提示，客户端重连后从权威状态补齐。
- `roost config enable player-tcp` 只检查骨架是否改过，证明不了鉴权安全。上线前仍需安全评审。
- `cmd/playerprobe` 只验证连接和鉴权，不覆盖业务协议。
