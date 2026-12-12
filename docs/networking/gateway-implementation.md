# 独立 Gate：实现契约

独立 Gate 把客户端的 TCP、WebSocket 和可选 Dual（TCP + KCP/UDP）连接放在单独进程里，经 Core NATS 定向送到固定 Game。这篇说明它的内部架构与边界：多传输接入、绑定、内部通道、出站、广播、资源上限、停机规则，以及可选的会话路由。修改 `infra/network/gateway`、`infra/network/wsconn`、`infra/network/dualconn`、`wiring/gate`，调整资源上限或配置 NATS ACL 时读它。

只需把工程接成独立 Gate 部署时，读 [Gate 手册](gateway.md) 即可：

- Gate 进程声明 `wiring/gate.NewGateMod(options)`。
- Game 进程声明生成的 `player/tcp.NewIngressMod(options)`，并关闭本地 player TCP。
- `options` 从 `gate.DefaultOptions()` 开始，两端都启用 App singleton，接入同一应用命名空间下的 NATS。

## 1. 链路与代码位置

### 1.1 Gate ↔ Game（Core NATS）转发架构

```mermaid
flowchart LR
    subgraph Listeners["客户端监听入口（均归入 TCPServer.acceptLoop）"]
        L1["TCP Listener<br/>net.Listen"]
        L2["WebSocket Listener<br/>wsconn.Listen"]
        L3["Dual/KCP Listener<br/>dualconn.Listen"]
    end

    subgraph GateProc["Gate 进程 (infra/network/gateway + wiring/gate)"]
        Accept["TCPServer<br/>握手 · RS v2 校验 · 鉴权 · 限流"]
        GSession["Gate Binding & 本地连接表<br/>每连接唯一 socket writer"]
        Accept --> GSession
    end

    subgraph NATSBus["Core NATS（MessagePack 内部信封）"]
        C1["control<br/>Bind / Activate / Renew / Unbind / Close"]
        C2["forward<br/>定向业务包（单次尝试）"]
        C3["outbound<br/>每绑定有序 OutSeq 回包与推送"]
        C4["broadcast<br/>game / system 扇出到各 Gate"]
    end

    subgraph GameProc["Game 进程 (GameIngress + 业务运行时)"]
        GIng["GameIngress<br/>来源/代次校验 · 绑定表 · 控制/转发工作池"]
        Reg["playeraccess.ProtocolRegistry<br/>DispatchPayload"]
        Nest["Nest Sender → Nest Handler → Entity / DataEngine"]
        OutQ["AsyncTransport 每绑定有序出站队列<br/>PB 响应 / EntitySync / Lockstep"]
        GIng --> Reg --> Nest
        Nest --> OutQ
    end

    L1 --> Accept
    L2 --> Accept
    L3 --> Accept

    GSession <--> C1 <--> GIng
    GSession --> C2 --> GIng
    OutQ --> C3 --> GSession
    GameProc -.-> C4 -.-> GSession
```

Gate 不注册游戏 controller，不持有 Entity，不运行业务 Nest。Game 一侧的接入适配器实现 `gateway.Session`，因此 `ProtocolRegistry` 复用原有分发接口。

所有业务都经本地生成的 Sender 进入 Nest。Gate、NATS callback 和接入工作协程不得直接获取 Entity local 锁。Nest 三个池的分工不变：short 和 long 池执行 handler，io 池只做允许的前置 I/O、Remote 获取/释放及等待；转发等待不占用业务池。

### 1.2 多传输接入实现（TCP / WebSocket / Dual）

`infra/network/gateway/tcp.go` 的 `TCPServer` 是三种传输的统一宿主，所有监听入口在 `Start` 时按配置启动并汇入同一个 `acceptLoop`：连接上限、按 IP 限额、握手并发槽、`serveConnection`、会话登记和 `Stop` 排空共用同一套逻辑。

| 传输 | 实现包 | 监听与连接包装 | 写帧与会话差异 |
| --- | --- | --- | --- |
| 原生 TCP | `infra/network/gateway` | 标准 `net.Listen` | `writeFrameBytes` 用 `net.Buffers` writev 写出 16 字节 RS 头 + 载荷 |
| WebSocket | `infra/network/wsconn` | `wsconn.Listen`（`coder/websocket`），校验 `Path`、`AllowedOrigins` 与 `TrustedProxies`（`X-Forwarded-For`）后将连接包成 `*wsconn.Conn`（`net.Conn`） | `writeFrameBytes` 调用 `(*wsconn.Conn).WriteMessage` 把帧头和载荷合并为**单条二进制消息**，避免 `net.Buffers` 拆成多条 WS 消息；单条消息上限为 `max_payload_bytes + 16`；读写期限仅在单次 I/O 期间挂接底层库，`Close` 立即关闭底层 socket |
| Dual/KCP（TCP-only、UDP-only、Hybrid） | `infra/network/dualconn` | `dualconn.Listen` 在同一端口同时监听 TCP 与 UDP，通过 RH04 协商 RD05/RD04 并完成 X25519/BLAKE2b/XChaCha20-Poly1305 认证加密后交付 `*dualconn.Conn`（`net.Conn`） | 实时与大块两条 lane 各自有序；Hybrid 的 UDP 失效后，仍可用的原 TCP 可接管续传。若双方协商 RM01，换网后也可通过认证的新路径接回同一进程内仍存活的 Session，不另建 Binding。`wiring/gate.GateMod` 通过 `TCP.Dual` 透传配置并暴露 `DualAddr()`；Game 的 `PushBound` 仍只做队列准入，不因客户端换成 Dual 而增加写出回执 |

Dual 协议状态机与配置校验详见[Gate Dual 传输设计与接入](gateway-dual-transport.md)，WebSocket 来源限制与代理配置详见[Gate 手册第 6 节](gateway.md#6-websocket-接入)。

### 1.3 代码位置

| 位置 | 内容 | 边界 |
| --- | --- | --- |
| `infra/network/gateway/` | TCP/会话宿主（`tcp.go`、`tcp_session.go`）、binding、packet、ingress、outbound、NATS adapter 与内部信封 | 基础设施核心，含绑定、续期、收发、广播和排空；不依赖业务生成物、Nest、Entity 或 Wiring |
| `infra/network/wsconn/` | WebSocket 监听与 `net.Conn` 适配（`wsconn.go`） | Gate、嵌入 TCP 与 relay 共用，负责 Origin 校验、可信代理地址解析、帧边界与读写期限适配 |
| `infra/network/dualconn/` | 玩家 Gate Dual（TCP + KCP）传输（`listener.go`、`conn.go`、`dial.go`、`wire.go`、`config.go`、`internal/kcp/`） | 可靠 UDP 与 TCP 共用一条 Session、双 lane 确认与背压、认证加密与故障接管 |
| `wiring/gate/` | Gate Mod（`NewGateMod`）、Game Ingress Mod（`NewGameIngressMod`）、`AccountAuthenticator`（`auth.go`）、发现（`discovery.go`）、`AsyncQueueFactory`（`queue.go`）与 Sync/Lockstep 传输（`transport.go`） | 只做配置解析、依赖注入与生命周期委托，不持有运行队列，不实现收发与续期循环 |
| `infra/network/nats/`、`driver/`、`wiring/nats/` | 带 context 的原始请求、实际载荷上限、接收缓冲上限与 `ForInbox` 共享回信订阅 | driver 与 runtime 实现底层能力，Wiring 接上现有连接并管启停 |
| `infra/network/bus/`、`infra/network/servicerpc/` | MessagePack Codec、默认装配、请求和响应信封 | 普通结构体直接编解码；RPC 路由、业务错误和持久传输契约不变 |
| `codegen/internal/roost/` | 服务目录、配置声明（`gate.go`、`player_tcp_config.go`）、Gate/Game 装配与嵌入 TCP 接线（`render_player_tcp.go`、`render_access.go`） | 保留业务注册、编码器和配置映射；通用连接运行循环只有一份实现 |
| `framework/sync/` | 接上既有的 Transport、SessionLifecycle、错误回调和帧大小上限 | 原帧、profile、AOI、on_change 和 Lockstep 恢复协议照常复用 |

`wiring/gate` 显式注入认证、发现、incarnation 核对和业务分发，不反向 import `framework/app` 或业务包。连接会话归 `gateway`，与管理副本运行记录的 `service/session` 互相独立。

### 1.4 两种部署

嵌入 Game 和独立 Gate 共用 `TCPServer`：嵌入时接本地 dispatcher，独立时接远端 forwarder。生成的 TCP / WebSocket 监听两者均可用；可选 Dual 配置只在独立 Gate 的 `player_access.gate.dual` 开放。

| 部署 | Gate 进程 | Game 进程 |
| --- | --- | --- |
| 嵌入 Game | 无 | 声明生成的 player TCP Mod |
| 独立 Gate | 声明 `wiring/gate.NewGateMod` | 声明生成的 `player/tcp.NewIngressMod`，禁用本地监听 |

生成接线会拒绝重复提供同一 capability，也拒绝“独立 Gate 同时开启嵌入监听”的组合。

通用连接层的 dispatcher 输入和输出都是原始 payload、MsgID、Seq、PayloadKind。业务 PB 编码与 Response 类型留在生成接线里，Response 通过 `TCPReply` 交付已编码字节，生成的 `ProtocolRegistry` 不会被反向引用进 `gateway`。

## 2. 绑定

### 2.1 认证和定向路由

Gate 用真实的 `Account.ValidateSession` 或应用自己的鉴权器，得到 PlayerID、SessionID 和固定的 ServerID。装配边界把它们转成显式的可信 Route，之后每个包不再重新解释 Claims。

原始票据只用于绑定时的认证，不进日志、指标，也不随后续数据包发送。

发现只查指定 Game ServerID 的可用实例，不会轮询选别的区服。发现结果只是地址和代次的候选，不授予实体写权。

生产环境两端都启用 App singleton。Bind 时用 `app.SingletonIdentityChecker` 核对对端当前持锁进程的身份（incarnation），并检查 ingress 是否 ready。`SingletonLiveness` 只能说明某个 sid 活着，不能拿来核对远端 incarnation。锁存储仍归 App。

Game 在 Bind 阶段自己校验真实票据和固定 ServerID，并确认自己已经可以安全接纳业务。之后普通业务包只引用已确认的绑定身份，不再每包访问 Account。

App 失锁时按现有 fail-stop 规则停止接纳。Gate 不会把请求自动切到另一个 Game。

### 2.2 绑定身份

一条绑定的完整身份是 `gateway.Binding`。`Gate` 和 `Game` 都是 `ProcessIdentity{ServerID, Incarnation}`。

| 字段 | 谁生成 | 限制 |
| --- | --- | --- |
| `PlayerID` | 鉴权结果 | 非 0 |
| `SessionID` | 鉴权结果 | 非空，最长 128 |
| `Gate` | Gate 进程的 SID 和 incarnation | ServerID 大于 0，Incarnation 16～128 |
| `ConnectionNonce` | Gate 接受连接时随机生成 | 32 |
| `Game` | 目标 Game 的 SID 和 incarnation | ServerID 大于 0，Incarnation 16～128 |
| `BindID` | 目标 Game 确认绑定时随机生成 | 32 |

Bind 携带的票据最长 8192 字节。外部 Seq 只用来把请求和响应对上，不用于业务去重。

Gate 持有 socket 和本地连接表。Game 持有绑定表和已认证的 principal。两端连接关系以 Game 的 BindID 为准。

Sync 的数值 SessionID 由 Game 按绑定分配，旧生命周期退出之前不会复用。同一玩家可以同时有多个不同 SessionID 的连接，框架不做全局单点登录。

### 2.3 状态和替换规则

```text
Gate：accepted → authenticating → binding → active → draining → closed
Game：binding → active → closing → closed
```

- 同一 ConnectionNonce 的 Bind 重试只返回同一个结果。Unbind 之后，迟到的 Bind 不能把绑定复活。
- 终态记录（tombstone）的保留时间覆盖控制请求有效期、续期窗口和时钟余量，总数有上限。过期请求直接拒绝，不为防重放无限保存历史。
- 同一 SessionID 的替换只在 Game 原子更新绑定时发生，并在对外放行业务之前完成。旧的 Unbind、Kick 和发送错误只关闭自己持有的 BindID。

同一 SessionID 的新旧连接按下面的规则定谁胜出：

| 情形 | 判定依据 | 结果 |
| --- | --- | --- |
| 同一 Gate 实例 | Bind 携带的连接接受序号 `ControlRequest.Admission` | 接受得更晚的连接胜出，迟到的旧 Bind 被拒 |
| 跨 Gate 实例 | Bind 携带的客户端连接代号 `ControlRequest.Generation`，来自认证帧里的代号信封 | 两边都带了代号，且迟到的 Bind 到达 Game 早于已有绑定被确认时，拒绝代号更小的一方 |
| 跨 Gate 实例的其他情形 | 完成先后 | 后完成的胜出 |

为了做这个判定，绑定记录保存两个时刻：Bind 到达 Game 的时刻（`receiveControl` 收下请求时，不含控制队列等待），以及确认时刻。同一 ConnectionNonce 的重复 Bind 必须带同一个接受序号和连接代号。连接代号的格式和客户端怎么生成，见 [Gate 手册](gateway.md)的“绑定与请求结果”一节。

### 2.4 激活顺序

1. Bind 成功。
2. Gate 写出外部鉴权 ACK。此时绑定已经存在，但 Sync session 保持 held。
3. Gate 的 ACK 写出、准备好接收业务之后，发送 Activate。之后 Game 才可以主动推送。

Activate 和 ACK 的丢失、重复、超时都按幂等处理。一直没激活的绑定到期清理。

需要 EnterGame 才建立订阅的业务，照常走标准 handler。Bind 里不会顺带执行登录业务。

### 2.5 续期和断线

Bind、Renew、Unbind、Close 都要求完整的代次匹配。Gate 和 Game 用有限租期续期。控制消息有自己的小额容量，不会被大量业务包挤掉。

断线通知用来加快释放。通知可能丢，所以 Game 还会定时核对绑定租期和进程身份。

会话退订通过 Sync lifecycle 和必要的 Nest 调度完成，通知协程里不能改 Entity。

租期失效会阻止新的业务进入，但不撤销之前已经接纳的事务。

新进程或新连接要重新认证、Bind，并建立新的 Sync epoch。Lockstep 通过现有的追帧入口恢复。静态 Player 换机器时，以落库数据为准。

## 3. 内部通道

### 3.1 传输

Gate 和 Game 之间用 **Core NATS 的非持久 request/reply**，复用当前的 NATS Assembly。

- Gate 通道每次只尝试一次传输，不受普通 servicerpc 的 JetStream 配置影响。
- 客户端的写请求不经 JetStream 自动重投。
- 不用共享的 service queue 随机选 Game。

### 3.2 MessagePack 编码

数据通道的信封是带显式版本号的 MessagePack 二进制格式，原业务字节放在 `[]byte` 字段里，不经 JSON 和 Base64 双层编码。Game 和 Gate 只接受当前内部版本，未知版本在进入业务之前拒绝。

编码库是 `vmihailenco/msgpack/v5`，对普通 Go 结构体直接编解码，不需要 proto 文件、生成方法或必填 tag。

- 用结构体 map 形式，键是导出字段名。
- 现有的 JSON tag 不会被当成 MessagePack 的字段重命名。
- 字段改名就是内部协议变化，两端和版本号要一起改。
- 不默认用数组模式。数组模式省掉字段名，但会把字段声明顺序变成协议。

统一的 Codec（`bus.MessagePackCodec`）负责紧凑整数策略、字节所有权和解码边界，调用方不各自设置 Encoder 参数。Encoder 和 Decoder 不在多个 goroutine 之间共享可变状态，复用时 Reset 后重新应用同样的策略。编解码性能按实际类型的 ns/op、B/op、allocs/op 和编码字节数衡量。

Bus 也用这个 Codec：

- 请求体、NatsMsg 外层信封、成功响应体、成功和失败信封都经过它，`[]byte` 用二进制值，没有 Base64 开销。
- servicerpc 和生成的 Server / ClientMod 用同一套默认装配。
- 体和信封仍然分两层，业务错误和传输错误分开。
- 现有 JetStream RPC 同样用这个 Codec。编码不改变它的重投、inbox、TTL 和准入规则。

所以改 Codec 的默认值会影响普通的异步 Bus 消息和 JetStream RPC，测试要覆盖这些路径，不能只测 Gate 或 RPC 客户端。下面这些类型的 MessagePack 行为和 JSON 不一样，改内部结构体时要单独测：int64 ID、枚举、nil 和空值、嵌套类型、map、原始字节、时间、自定义编解码类型。

NATS 和 JetStream 自己定义的 JSON 控制消息（例如 PubAck）仍按官方格式解析。Sync、Lockstep 和客户端 PB 的格式不变，变的只是内部信封。

### 3.3 接收与并发准入

接收 callback 只检查总大小、来源是否合法、信封的基本字段，然后做有界准入。NATS callback 里不等 Nest。

- Game 上每条绑定同一时刻最多执行一个业务请求，不同绑定之间可以并行。
- 并发数和总绑定数都有硬上限。
- 等待中的任务要先拿到条目、字节和在途额度才能启动，完成后归还。
- 不会因为只有一个 `Forward` 方法名，就把所有玩家塞进同一个顺序 worker。

### 3.4 subject 与信任边界

生产环境的前提是 NATS 只在内网可达，并开连接级账号。NATS 只供内部服务用，信任边界是内网加 Gate 的客户端鉴权。客户端永远不直连 NATS。

内部 subject 的格式：

| 用途 | 格式 |
| --- | --- |
| 通道 | `<namespace>.<目标角色>.<目标 SID>.<目标 incarnation>.from.<来源角色>.<来源 SID>.<来源 incarnation>.<通道>` |
| 回信 inbox 前缀 | `<namespace>.reply.<角色>.<SID>.<incarnation>` |

角色是 `gate`、`game` 或 `system`。Game 订阅 `control` 和 `forward` 通道，Gate 订阅 `outbound`、`close`，以及来自 `game` 和 `system` 的 `broadcast`。

接收方会校验 subject 和信封内容一致，回信主题限定在约定的 inbox 前缀里，请求方不能指定任意业务发布主题。不开 ACL 时，这些检查防的是误投。

要防内网进程冒充，可以按服务身份配置 NATS 的 [subject 授权规则](https://docs.nats.io/learn/security/authorization)，限制每个进程能发布的来源前缀和能订阅的 inbox。NATS 当前的 Msg 不暴露已认证的发布者身份，只有这样，payload 里的 GateID 才算经过鉴权。这是可选加固。

`wiring/gate` 的 ACL 测试用的权限配置如下（namespace `access`，Gate SID 11，Game SID 22），`allow_responses` 只给有限的一次回信权限：

```text
authorization { users: [
 {user: gate11, password: fixture, permissions: {
 publish: ["access.game.*.*.from.gate.11.gate000000000001.control", "access.game.*.*.from.gate.11.gate000000000001.forward"]
 subscribe: ["access.gate.11.gate000000000001.from.game.*.*.>", "access.reply.gate.11.gate000000000001.*"]
 allow_responses: {max: 1, expires: 2s}
 }},
 {user: game22, password: fixture, permissions: {
 publish: ["access.gate.*.*.from.game.22.game000000000001.>"]
 subscribe: ["access.game.22.game000000000001.from.gate.*.*.>", "access.reply.game.22.game000000000001.*"]
 allow_responses: {max: 1, expires: 2s}
 }}
]}
```

生产环境还要给现有的 Bus、账户 RPC 等声明它们实际需要的权限。这份测试配置不是完整的生产配置。

### 3.5 消息

| 消息 | 关键字段和返回 | 作用 |
| --- | --- | --- |
| Bind / Activate | 进程身份、ConnectionNonce、可信认证证明、目标 Game；Bind 另带连接接受序号和客户端连接代号（没带为 0）；返回 BindID | 确认路由和绑定，控制重复和激活窗口；同一 Gate 内按接受先后、跨 Gate 按连接代号定同一 SessionID 的新旧 |
| Forward | 完整绑定、RequestID、MsgID、外部 Seq、PayloadKind、期限、剩余预算、原字节 | Game 校验后走现有 ProtocolRegistry 和 Sender |
| Outbound | 完整绑定、每绑定 OutSeq、response 或 push 类别、MsgID/Seq、PayloadKind、原字节 | Game 统一出站。默认单向发布，Gate 核对序号连续后入队，不回包；任一端是旧版时 Gate 入队后返回逐包准入回执，见 4.6 |
| Broadcast | 来源进程和权限、BroadcastID、目标 Gate 代次、显式受众、MsgID、PB 字节、期限 | 每个 Gate 收一份广播，再按本地活动连接有界扇出；返回准入统计 |
| Renew / Unbind / Close | 完整绑定、控制请求期限、明确原因 | 幂等清理、到期恢复，不影响新绑定 |

### 3.6 执行结果

内部结果分三种：

| 结果 | 含义 |
| --- | --- |
| `NotAdmitted` | Game 能证明请求没有进入 Nest |
| `Completed` | 业务按自身的持久策略完成，必要的响应已经进入发送链路。不表示客户端已收到，也不表示 Mongo 已投影 |
| `Unknown` | Nest 已接纳之后超时，或者回信丢了 |

业务错误走现有的业务响应协议，不会全部伪装成 `NotAdmitted`。

Forward 只返回内部执行状态。给客户端的业务响应作为 Outbound 的 response 项，和主动推送走同一条出站顺序，所以 RPC 响应和推送不会互相越序。没有响应的 Notify 只返回内部完成状态。

外部 RS v2 没有通用错误包。业务前失败或传输结果未知时，按现有的关闭和重连行为处理。需要查结果的写操作，用业务自己的幂等 ID 和查询接口。内部的 `Unknown` 只进日志和指标，客户端不认识这个状态。

这个通道不保证所有业务 exactly-once，也不会给非幂等 handler 自动补持久去重。结果未知的 Forward 默认不重发。

### 3.7 总预算

Gate 读完一帧、准备做业务准入时，记录本地单调时间和总 deadline。Gate 排队、发现、传输、Game 排队、Nest 等待都消耗这同一份预算。

信封里带绝对期限和发送时的剩余预算。Game 收到后立刻据此设置一个缩短的 context，检查期限之后才进入执行：

- 跨机器不能共享 Go 的单调时钟。Game 对绝对期限先扣掉保守余量 `ClockSkew`，再和剩余预算、接入最大预算 `RequestTimeout` 取最小值。
- 之后出队还要扣掉本地等待的时间。
- 只传剩余预算的话，网络停顿的时间不会被扣掉，所以 Game 同时看绝对期限。这要求两端的时钟偏差有界，部署时要监控。
- socket 读半包的超时由 TCP 读期限单独约束。

预算用完时：

- Game 能证明请求没进 Nest，才返回 `NotAdmitted`。
- Nest 已接纳之后超时或回信丢失，归为 `Unknown`。已接纳的事务按原契约提交或恢复。
- 连接取消只停止等待，不能证明远端没执行。
- 绑定换代也不撤销旧代已经接纳的扣款类操作。

## 4. 出站与 Sync

### 4.1 Game 每绑定有序出站

Game 给每条绑定一个有界、有序的出站口。所有 PB 响应、主动推送、Sync 和 Lockstep 都从这里出去。

- Game 分配 OutSeq 和队列准入在同一个临界区里完成。
- Gate 只接受 BindID 匹配、序号连续的包。
- 重复的 OutSeq 不重复写。出现缺口或超时就关闭这条绑定，不猜测哪个包可以跳过。
- 不同生产者之间按入队先后传输。框架不保证“业务响应一定早于这个 handler 引起的 Sync”。

### 4.2 Gate 每连接一个 writer

Gate 每个连接只有一个 writer，鉴权 ACK、心跳 ACK 和 Game 送来的出站包都由它写。

Game 的 OutSeq 不是 RS 外部序号。PB 响应沿用请求的 Seq，推送序号由 Gate writer 按写出顺序分配。

任何一个包写出部分字节后失败，都会关闭 socket，不会把 Sync entity 包按字节截断后接着发。

### 4.3 复用 AsyncTransport

出站队列复用 `nettransport.AsyncTransport` 的可靠队列、字节预算、最大年龄和失败回调。`wiring/gate.AsyncQueueFactory` 通过 `gateway.ReliableQueue` 接口把现有实现注入进来，并转换 SessionID。`gateway` 不反向 import framework，适配器自己不另持队列，也不复制容量和生命周期状态机。

Game 本地队列准入成功后，Sync 可以按现有规则推进帧状态。后台发送器每条绑定只有一个，按 OutSeq 顺序把包发给 Gate：单向模式下 `PublishOnce` 成功就算发出，旧模式要等 Gate 的逐包准入回执。两种模式都不说明包已写进 socket，更不说明客户端已处理。丢包由 Gate 按 4.6 的规则发现并关闭连接，客户端重连后恢复全量或追帧。

### 4.4 发送失败

- Game 本地 `PublishOnce` 失败，或旧模式下 Gate 的准入回执丢失、超时：包可能已经入队，框架不重发，而是退役这条绑定，通过新 epoch 恢复。
- 单向模式下包在 NATS 上丢了：Gate 见到序号缺口当场关连接；丢的是末尾几帧时，等续期带回的发布水位，超过 `outbound.max_age` 仍没补齐才关。
- Gate 入队后 writer 失败、队列里的包过龄、进程退出时，通知 Game 关闭这个 lifetime。通知没送到，由租期和定时核对兜底。
- 旧的失败回调不能关闭新的 lifetime。

队列满时，不会丢掉一个 Sync delta 再接着发后面的 delta。可靠 PB、状态帧、Lockstep 帧都按完整包准入。被拒或之后发送失败，走对应的关闭、全量或追帧恢复。

基础设施暂时不可用、包还没准入时，可以用原来的 `ErrRetryLater` 保持 pending。一旦旧链路的连续性未知，就必须终止这个 lifetime。

### 4.5 on_change

on_change 的流程不变：setter 标脏 → handler 汇总变更 → Guard 内冻结 → 释放全部锁并满足提交水位 → 唤醒 Sync → 出站。

20Hz 仍是兜底，不会因为有了 Gate 就改成每个 setter 发一次包。所有 NATS 和 socket 写等待都发生在 Guard 和 Nest 业务 worker 之外。

### 4.6 单向下行与丢尾检测

Game→Gate 的出站有两种模式，每条绑定在 Bind 时定下，之后不变：

| 模式 | 什么时候用 | Game 怎么发 | Gate 怎么收 |
| --- | --- | --- | --- |
| 单向（默认） | Gate 和 Game 都是新版 | `PublishOnce`，不等回包 | 核对序号连续后入队，不回包 |
| 逐包回执 | 任一端是旧版 | request/reply，等 Gate 的准入回执 | 入队后回 `Completed`，拒绝时回 `NotAdmitted` |

协商过程：

1. 新 Gate 在 Bind 里带 `PublishOutbound=true` 提议单向。
2. 新 Game 接受，在 Bind 结果里带回 `PublishOutbound=true`。旧 Game 不认这个字段，结果里没有它，这条绑定就用逐包回执。
3. 旧 Gate 不提议，新 Game 也用逐包回执。
4. Activate 和之后的 Renew 都要带回 Bind 定下的模式，对不上就按旧绑定处理并关闭。不会根据收到的第一帧猜模式。

字段带 `omitempty`，旧端忽略，所以内部协议版本 `InternalVersion` 仍是 3，新旧进程可以滚动混跑。

单向模式下，Gate 用 [`infra/network/bus/orderedpush`](../../infra/network/bus/orderedpush) 判断每帧和发现丢尾：

- **缺口**：`orderedpush.Classify` 判出序号跳号，当场关闭连接，不跳过缺的帧接着写。重复帧不重写。
- **丢尾**：最后几帧丢了，后面又没有新帧，序号检查发现不了。Game 记下本绑定 `PublishOnce` 成功的连续水位（不是入队水位），在每次 Renew 结果里以 `PublishedOutSeq` 带回。Gate 拿它和自己已入队的序号比，落后就开始计时（`orderedpush.Checkpoint`），超过 `outbound.max_age` 仍没补齐就关闭连接。续期结果可能先于数据到达，所以给这段宽限；之后再来的更高水位不会延长同一缺口的期限。
- 连接只是安静、Game 只是入队没发出去，都不会触发关闭。
- 检测最迟在下一次续期（默认 `RenewInterval` 5s）之后，再加 `outbound.max_age` 和一次 sweep（不超过 1s）。

Gate 的 outbound 订阅因 NATS pending 超限丢消息时，订阅仍可用，Gate 不再整体标为不健康，只计 `gate.channel.failure_total{role="gate",phase="outbound_slow_consumer"}`。回调拿不到丢的是哪条绑定，所以不据此踢掉别的连接；真正丢了包的绑定由上面的缺口或丢尾规则关闭。逐包回执模式下，丢了的包没有回执，由 Game 退役那条绑定。outbound 订阅的其他错误，以及 `close`、`broadcast` 订阅出错，仍会把 Gate 标为不健康。

`orderedpush` 只是纯判定逻辑，不起协程、不依赖编解码。会话路由的下行帧（见 11 节）用同一套序号判定。

## 5. 广播

Gate 提供面向客户端的广播能力。广播什么、谁有权发、发给谁，由业务决定。Gate 不执行公告规则，不维护游戏房间，不计算 AOI。

### 5.1 发送入口

底层入口是 `gateway.BroadcastSender.Send(ctx, id, audience, messageID, payload)`：

- `BroadcastSender` 要填 `Config`、`Identity`、`Role`（`game` 或 `system`）、`Client`，以及返回目标 Gate 列表的 `Gates`。
- `id` 是 BroadcastID，用 `gateway.NewBroadcastID()` 生成。
- `payload` 是编码好的 PB 字节，大小受 `MaxPayloadBytes` 限制。

业务把 PB 只编码一次，各 Gate 收到的是同一份冻结字节，不会为每个客户端重新编码。框架目前没有生成按 PB 值广播的 `Broadcast(ctx, audience, messageID, value)` 入口。

### 5.2 受众

| 受众 | 语义 | 路由 |
| --- | --- | --- |
| AllOnline | 当前应用或部署命名空间内全部已激活连接 | 发给这次发现到的全部就绪 Gate |
| GameOnline(ServerID) | 固定区服的已激活连接，可能分布在多个 Gate | 向就绪 Gate 扇出，各 Gate 按可信绑定的 ServerID 筛选 |
| Players(PlayerIDs) | 指定玩家的全部已激活会话 | 玩家列表去重、限制目标数（`MaxBroadcastPlayers`）并分批；各 Gate 查本地连接表 |

框架没有全局在线目录。Players 会发给全部 Gate 查找，多花一点控制投递，换来广播不需要每条消息查一次中央目录。

房间、队伍、公会广播由业务给出明确的玩家集合，Game 可以按已持有的绑定位置合并到各 Gate。需要严格限定绑定代次或会话范围时，用显式的 binding 目标，不用 PlayerID 列表去猜旧连接。

### 5.3 每个 Gate 怎样投递

每个 Gate 只收一次编码好的广播，对本地匹配的 active binding 做快照，然后分批、有界地放进各连接的统一发送队列。

- 快照之后的新连接收不到这次广播。
- 快照里的旧 binding 关闭或被替换时跳过，不会转投到新连接。
- 不同 Gate 做快照的时刻可能不同。发现之后才加入的 Gate 不在这次目标里。框架不提供集群级的原子在线快照。

广播发到具名的 GateID/incarnation subject，逐个 Gate 收准入结果，不用 queue group，否则广播只会落到一个 Gate。

发送侧的并发 Gate 数、待发广播数和字节、Gate 扇出任务数、快照目标数、去重记录数都有硬上限。一个慢连接失败不会阻塞或撤销其他连接已经成功的准入。被拒时报告失败数，持续写阻塞按统一策略关闭那条绑定。框架不会为每个目标起无界的 goroutine。

### 5.4 结果统计

每个 Gate 对自己这次快照返回 `Matched`、`Accepted`、`Refused`、`Stale` 计数（`BroadcastResponse`）。发送侧按目标 Gate 记录结果 `Completed`、`NotAdmitted`、`Unknown`，即确认、拒绝、未知（`BroadcastResult.Gates`）。

- 已准入只表示进了发送队列，不等于 socket 已写出，更不等于客户端已处理。
- 部分成功会显式返回。回信丢失的 Gate 记为 `Unknown`，不能当成零投递。
- 只统计已确认的 Gate。计数按连接算，同一玩家多个会话分别计数，所以加起来不是精确的全局在线玩家数。

### 5.5 BroadcastID 去重

BroadcastID 由来源进程代次和唯一请求身份组成。用同一个 ID 重试时，内容和受众必须一致，否则被拒。

Gate 在有效期（`BroadcastTTL`）内保存首次准入结果。重复请求返回原结果，不会再次投递，无论原来成功还是失败。换 ID 就是一次新的广播。

请求过期直接拒绝。去重记录满时先拒绝新任务，不会淘汰仍有效的记录来假装幂等。

### 5.6 权限

来源权限和受众一起检查：

- Game 默认只能广播自己的绑定区服或玩家。
- 跨区服的 AllOnline 由明确授权的系统服务（`system` 角色）发起，并限制在当前应用命名空间内。
- 客户端不能通过普通 Forward 调用内部 Broadcast，也不能靠填 ServerID 拿到别的区服的广播权限。

### 5.7 与其他输出的顺序

通用 Broadcast 只接受 **PB push**，和其他输出共用 socket writer。它在 Gate 准入时确定和其他包的先后，不参与 Game 的 OutSeq 计数，不同广播来源之间也没有全局顺序。业务上有顺序要求的消息，由 Game 通过每绑定的有序出站口提交。

Sync 的 profile、AOI、基线和每绑定 epoch 各不相同，同一份 delta 不能广播给任意客户端。

Lockstep 的房间帧可以复用同一份 C7 payload，按房间当前的 binding 合并成 Gate 批次投递。但每个接收者的绑定身份、连续 OutSeq、准入反馈和追帧责任都要保留。这属于 Lockstep 的出站接线，不走通用 PB Broadcast，Gate 也不需要持有 Match 成员的真相。

## 6. Lockstep 接入

Lockstep 和 PB、Entity Sync 共用 Gate、Core NATS 和 MessagePack 信封，没有单独的 Lockstep Gate 服务。协议入口、会话映射、发送和恢复各自有接线，通用 Forward / Outbound 能通不等于 Lockstep 接通了。

| 当前位置 | 原有职责 | 独立 Gate 的接线 |
| --- | --- | --- |
| [command.go](../../framework/sync/lockstep/command.go) | 原始 Command 编解码；HandleCommand 按认证 session 处理 Input / Hash / Catchup | Gate 原样转发 flags=4 的字节；Game 校验 PayloadKind 后解码，把完整 BindID 映射到当前数值 session，再进入 Match 的串行入口 |
| [match.go](../../framework/sync/lockstep/match.go) | 席位和旁观者绑定、输入收集、C7 广播、历史追帧 | Match 和成员真相留在 Game；连接换代通过 Attach 或旁观者入口更新，追帧复用当前的 History / Catchup |
| [tcp.go](../../framework/sync/lockstep/tcp.go) | TCPSender 把实时通道接到 PushLockstepSession（只准入），可靠通道接到 PushLockstepSessionWritten（嵌入 TCP 入队并等写出，追帧随链路放慢） | 独立 Gate 用 [wiring/gate.Transport](../../wiring/gate/transport.go)：两条通道都经 Game 的有序 Gate 出站，只做本地准入；resolver、包大小、不阻塞业务 worker 的契约相同 |
| [生成 TCP](../../codegen/internal/roost/render_player_tcp.go)、[ProtocolRegistry](../../codegen/internal/roost/render_access.go) | flags=4 上行，flags=5 推送；显式注册 Lockstep Notify | Gate 保留 RS 头和类型校验；Game 保留路由注册；Gate writer 写出原始 C7 和追帧字节 |

MessagePack 只编码内部信封，不重新编码 Command、C7 或追帧页。实时帧和追帧页最终都走 Gate 的 TCP，有界发送，不采用“只保留最新帧”。Match 的实时接口叫 `SendDatagram`，但经 Gate 时走的仍是 TCP。

### 6.1 调度

输入、Attach / Detach、Tick 都由 Match 现有的串行拥有者调度。多人共享一个 Match，只按玩家或连接串行保护不了它。

Tick 驱动放在业务 worker 和 Entity 锁之外。出站只在本地有界队列准入，NATS 和 socket 的等待交给后台任务。单个追帧的玩家或慢客户端不会卡住整个 Match 的帧推进。

### 6.2 断线和重连

断线时，在同一个 Match 串行作用域里用 `Match.DetachSession(player, session)` 解绑：只有当前 session 仍是这次断线所属的那一个，才会解绑。`Match.Detach(player)` 只看玩家，迟到的旧断线直接调用它，会把重连后的新 session 错误解绑。

重连后的输入、hash 和追帧都用新的绑定身份。旁观者仍然只有追帧权限。

### 6.3 测试

独立 Gate 下的 Lockstep 通路测试在 `wiring/gate/lockstep_real_test.go`，走真实客户端 → Gate → NATS → Game Match。[e2e_gate_test.go](../../framework/sync/lockstep/e2e_gate_test.go) 测的是 KCP 回环，和独立 Gate 服务无关。运行方法见“10. 测试”一节。

## 7. 资源与配置

### 7.1 资源上限

| 资源 | 必须限制的维度 | 拒绝和收尾 |
| --- | --- | --- |
| TCP | 现有的连接数、IP、握手、包大小、速率，以及读写期限 | 超限在业务之前拒绝，释放连接和字节 |
| 绑定 | Game 和 Gate 的总绑定数、未激活绑定数、控制包大小、终态记录数 | 绑定准入失败，或过期后释放 |
| 上行 | 每连接在途 1 个，排队条目和字节；每 Gate 总额；每 Game 分额 | 有界拒绝；一个 Game 出故障不能占满其他 Game 的额度 |
| 下行 | 每绑定和每进程的条目、驻留字节、在途字节、最大年龄 | 未准入时明确返回；准入之后失败就终止绑定，不静默丢包 |
| 广播 | 发送侧和 Gate 的任务、字节、并发上限，快照目标数，有效去重记录数 | 部分成功和未知显式返回；单个慢连接被隔离，不重复放大广播，不无限驻留 payload |
| NATS | server MaxPayload、客户端 pending 条目和字节、重连缓冲、inbox 数 | 启动时校验；outbound 订阅丢包只计 `outbound_slow_consumer`，丢了包的绑定按 4.6 关闭；其他订阅出错让 Gate 不健康 |
| 控制面 | Bind / Renew / Close 专用的小额预算和超时 | 不和数据面无限争抢；耗尽时同样有界失败 |

### 7.2 包大小

对外允许的最大完整业务包必须装得进内部信封。上限计算包含最长的合法身份字段、字段名和 MessagePack 开销，并按实际编码长度复核。NATS 上限不够时启动失败，配置检查或运行日志会给出需要调到多少，不会悄悄缩小对外包上限。

Sync 的 `MaxFrameBytes` 适配器会传出有效上限。分帧按完整的 entity sync 包来，不按裸字节切。

### 7.3 运行入口和默认值

运行入口是 `gateway.NewGate` 和 `gateway.NewGameIngress`，便捷接入是 `wiring/gate.NewGateMod` 和生成的 `player/tcp.NewIngressMod`。

`wiring/gate.Options` 接上 Authenticator、Ready、固定 SID 的 resolver、OnActive / OnClosed 和依赖。`RegisterDiscovery` 要配合 `etcd.WithoutServiceRegistration`，避免两个 Mod 重复登记。

`gateway.DefaultConfig()` 的默认值：

| 配置 | 默认值 | 含义 |
| --- | --- | --- |
| Namespace | `roost.access` | NATS subject 和 inbox 的命名空间 |
| MaxBindings / MaxPayloadBytes | 4096 / 512KiB | 绑定数和完整业务载荷；启动时按真实编码验证完整的内部信封放得下 |
| ForwardWorkers / PerGameInFlight | 256 / 128 | Gate 网络执行并发和单个 Game 的份额，不是 Nest worker；Game Ingress 也按 ForwardWorkers 启动 forward worker |
| MaxForwardRequests / MaxForwardBytes / PerBindingRequests | 4096 / 64MiB / 8 | 等待中和执行中合计的驻留预算 |
| ControlWorkers / MaxControlRequests / MaxControlBytes | 64 / 4096 / 16MiB | Game 控制面的固定 worker，以及含执行中在内的条目和字节预算；排队不刷新期限 |
| SubscriptionMessages / SubscriptionBytes | 1024 / 16MiB | 每个通道订阅的 pending 上限 |
| RequestTimeout / ClockSkew | 3s / 5ms | 接入预算，以及跨进程期限的保守余量 |
| Lease / RenewInterval | 15s / 5s | 绑定租期和续期间隔 |
| MaxTombstones / TombstoneTTL | 8192 / 30s | 保留有效的终态记录，满了就拒绝新的 Bind |
| Outbound.MaxSessions / MaxPacketBytes | 4096 / 1MiB | 出站会话数和单包上限 |
| Outbound.QueueEntries / PerSessionBytes / ResidentBytes | 32 / 2MiB / 128MiB | 既有 AsyncTransport 维护的条目和字节预算，只此一份 |
| Outbound.MaxAge / SendTimeout | 250ms / 250ms | 从最初准入时算起；发送持续失败时关闭对应 binding |
| MaxBroadcastPlayers | 4096 | Players 受众的目标数上限 |
| BroadcastWorkers / MaxBroadcastRecords / BroadcastTTL | 8 / 4096 / 30s | 有界的广播准入、去重容量和去重窗口 |

`Config.Validate` 会检查这些值之间的关系，例如 `RenewInterval*2+ClockSkew` 必须小于 `Lease`，`TombstoneTTL` 至少是 `Lease+RequestTimeout+ClockSkew`，`PerGameInFlight` 不超过 `ForwardWorkers`。

### 7.4 共享 NATS 的回信订阅

共享 NATS Client 的 `ForInbox` 按 namespace、role、SID、incarnation 创建命名句柄。

- 每个前缀一个有界回信订阅，4096 条 / 16MiB。
- 每个前缀最多 65536 个 waiter。
- 一个 Client 最多 16 个前缀。

句柄和订阅只归共享 Client 的生命周期管。Mod Stop 不会去关别的能力也在用的 NATS 连接。

请求取消时删除 waiter，迟到的回信直接丢弃。不会每次 Request 新建订阅，也没有自动重投。

回信订阅积压超过上限时，nats.go 报慢消费者，该句柄从此失败，它上面的请求都直接报错。Gate 在装配时取一次句柄，失败后按 fail-stop 处理。再按同一前缀调用 `ForInbox` 时，驱动退订旧订阅并重建，得到的是新句柄。account 的 `live` 在线数每次查询都重新取句柄，所以溢出只让当次查询报未知，下一次查询就恢复。

## 8. 停机

停止顺序：

1. 标记 ingress 不再接纳。
2. Gate 停止新握手和新业务。
3. 在同一份预算内，等已接纳的操作和可发送的结果。
4. 关闭绑定和 socket。
5. 退订通道。
6. 等实际在途的任务退出。
7. 释放 NATS 和其他依赖。

排空超时时，不会先销毁仍被事务或发送任务用着的依赖。

readiness 和 singleton 活性是两件事。进程还持着锁，不代表可以接纳新玩家。

## 9. 指标

指标按阶段区分：

- Gate 排队和转发
- Game 接入和 Nest 等待
- Game 下行准入
- Gate 入队和 socket 写出

同时记录字节水位、最老队列年龄，以及拒绝、未知、旧代拒绝、续期失败、发送失败、恢复的次数。

PlayerID、SessionID、BindID 不做 metrics label。需要关联到个体时，看受控的日志和 trace。

## 10. 测试

`wiring/gate` 的真实环境测试带 `integration` build tag，需要一个私有的 NATS：

```sh
ROOST_DATAENGINE_IT_NATS_URL=<私有 NATS 地址> go test -tags integration -count=1 ./wiring/gate/
```

| 测试 | 额外条件 |
| --- | --- |
| 大部分真实 NATS 测试（转发、推送、双 Gate 双 Game、控制容量、故障、Lockstep） | `ROOST_DATAENGINE_IT_NATS_URL` 指向私有 NATS，没设置时跳过 |
| `TestRealNATSACLRejectsForgedSourceAndForeignInbox` | `PATH` 里有 `nats-server`；测试自己起一个临时 broker 和临时用户，不碰共享 broker |
| `TestRealGateLockstepCatchupOverASlowLinkDrill` | 除了 `ROOST_DATAENGINE_IT_NATS_URL`，还要设 `ROOST_DATAENGINE_IT_TOXIPROXY_URL` 和 `LS_DRILL_RATES`；这是测量，不是通过与否的断言 |
| `TestRealGatePhysicsRoomRelay` | 除了 `ROOST_DATAENGINE_IT_NATS_URL`，还要加 build tag `physx` 并开启 cgo |

## 11. 会话路由

会话路由让一条已经绑定的玩家连接，和 Game 之外的一个受信进程（叫 owner，例如独立的 FPS 权威世界）直接交换高频帧，不经 Game 的业务 handler。Game 只负责发授权和撤销；帧在 Gate 和 owner 之间走。

### 11.1 怎么接

会话路由是可选的，只能手工装配：

- 在 Gate 进程设 `wiring/gate.Options.Routes`（类型 `*gateway.RouteOptions`），或直接给 `gateway.GateDependencies.Routes`。不设就没有会话路由，Game 的 dispatcher 也不受影响。
- `roost add gate` 生成的 Gate 不设它。要用就自己写 Gate 的接线。
- 现成的接线是 [`wiring/fpsroute`](../../wiring/fpsroute/README.md)：Gate 用 `node.RouteOptions()`，Game 用 `node.Gates()` 安装和撤销授权，owner 用 `node.Push` 发帧。
- 协议号来自工程的协议声明（`//roost:protocol session_route`，见[协议标签](../../codegen/docs/TAGS.zh-CN.md#会话路由协议)），生成的 `msgid.FreezeSessionRoutes()` 返回 `*sessroute.Directory`。

`RouteOptions` 在 `NewGate` 时冻结：

| 字段 | 说明 |
| --- | --- |
| `Catalog` / `Directory` | 路由目录，二选一。单 FPS 组用 `Catalog`，多组用 `Directory`。目录必须含 `RouteClosed` 控制号 |
| `MaxTag` | 每条连接的短号上限，0 取 `sessroute.MaxTag`（16383） |
| `ReadyTimeout` | 安装后多久内必须收到首帧，0 取 10s，超时退役这条路由 |
| `Authorize` | 安装时的冷路径核对，例如 owner 实例和目录摘要是否登记过 |
| `Forward` | 把客户端上行帧交给授权里的 owner；返回前要复制还要用的 body |

`NewGate` 还会检查目录里最大的帧装得进 `MaxPayloadBytes`、单连接出站字节和一半驻留预算，装不下就启动失败。

### 11.2 Gate 的三个入口

这三个方法由 Gate 进程里的受信控制端调用（`wiring/fpsroute` 从认证过的 NATS 通道调），`source` 来自认证通道，不取报文自述。

| 方法 | 谁调 | 做什么 |
| --- | --- | --- |
| `InstallRoute(ctx, source, grant, replaceGrantID, version)` | Game | 给一条完整绑定装授权，返回连接内的短号 tag。`source` 必须是 `grant.Binding.Game`。同组控制版本单调；同一 `GrantID` 只能续期（只改 `ExpiresUnixMilli`）。短号回绕复用时先给客户端写 `RouteReuseFence`，客户端回 `RouteReuseFenceAck` 之前返回 `ErrRouteFencePending`，Game 用同版本、同内容重试 |
| `RevokeRoute(ctx, source, binding, group, grantID, version)` | Game | 精确撤销，给客户端发 `RouteClosed`。撤销可以先于安装到达，Gate 记下版本，挡住迟到的旧安装 |
| `DeliverRoute(ctx, source, frame)` | owner | 下行帧。`source` 必须等于 `grant.Owner`。只确认进了 Gate 的有界出站，不等 socket |

一条路由的顺序：

1. Game 安装，拿到 tag 告诉客户端。
2. 客户端发本组的 Ready。Ready 之前 owner 的帧一律拒收。
3. owner 发第一帧，必须是基线（`Baseline`），序号为 1。之后序号逐一递增，用 `orderedpush.Classify` 判断。
4. 收到基线之后，客户端的输入才转给 owner。

### 11.3 出错怎么收尾

- 下行帧跳号、首帧不是基线、长度超出声明范围：退役这条路由，给客户端发 `RouteClosed`（原因 `invalid-frame`）。重复帧拒收，不重写。
- 下行入队失败（`outbound-capacity`）、上行执行槽满（`forward-capacity`）、`Forward` 出错（`owner-unavailable`）、授权过期或首帧超时（`expired`）：同样只退役这条路由。
- 拒收或退役一条路由不关大厅连接，普通 PB 请求照常走。
- 路由上行和普通转发共用执行槽和驻留上限，最多占 `ForwardWorkers` 的一半。

需要“状态帧不能断”的组，调 `Gate.EnableStateStreamRecovery(group, silence)`。启用后，这个组的路由从 Ready 起超过 `silence` 没有新帧，或者下行出错（跳号、首帧不是基线、入队失败、过期），Gate 不再只发 `RouteClosed`，而是关闭整条物理连接，客户端用新连接恢复。撤销、替换、上行执行槽满和 `Forward` 出错仍只退役路由。Gate 侧的传输适配器发现某个状态帧已过期、到不了 Gate 准入点时，调 `DisconnectStateRoute` 封住连接。FPS 部署要用的容量预算由 `Gate.EnableFPSCapacity` 开启，详见 `wiring/fpsroute`。

### 11.4 限制

- 只在原 TCP 和 WebSocket 连接上可用。Dual/KCP 连接的跨 lane 投递没法用同一个 Fence 回执作证，安装返回 `ErrRouteUnsupported`。
- 帧丢了不重放旧增量，只能重新授权、拿新基线。
- Gate 只核对授权和序号，不解码帧内容，也不判断玩法是否合法。

## 限制

### 请求、出站与事务

- 通道不保证 exactly-once；结果未知的 `Forward` 不会重发，非幂等 handler 须通过业务幂等 ID 与查询接口对账。外部 RS v2 无通用错误包，客户端不感知内部 `Unknown`。
- 同一绑定的输出仅按入队先后排序，不保证业务响应一定早于该 handler 触发的 Sync；租期失效与绑定换代不会撤销已接纳的事务。
- 出站包不重放：单向模式下 NATS 丢的包由 Gate 按序号缺口或续期水位发现后关闭连接，逐包回执模式下回执丢失由 Game 退役绑定，都靠客户端重连走全量或追帧恢复；单向模式的丢尾最迟要到下一次续期加 `outbound.max_age` 后才发现，期间客户端可能停在旧状态。
- 跨机期限预算依赖有界时钟偏差，超出 `ClockSkew` 会导致剩余预算失真；`Lease` 15s 与 `RenewInterval` 5s 为默认配置而非实测恢复时间。

### 广播、Lockstep 与传输边界

- 广播无集群级原子快照、去重记录不持久化（Gate 重启后丢失），结果未知时不自动重试，统计口径按连接计而非精确全局在线玩家数；不同来源的广播之间无全局顺序。
- 独立 Gate 的 NATS 内部出站不回传客户端写出回执，Lockstep 追帧在独立 Gate 模式下只做本地队列准入，即使客户端连 Dual，也没有嵌入 TCP 路径的端到端分页写出背压。
- 原生 TCP/WebSocket 监听只走 TCP 字节流；需要同会话 UDP/KCP 承载与故障接管时，须启用 Dual 监听（见 [Dual 传输设计与接入](gateway-dual-transport.md)）。

### 升级与安全

- 内部 MessagePack 信封只认当前版本（`InternalVersion` 3），不做跨版本号双读；版本号变化时需同步更新两端与生成物，并先排空旧持久队列。版本 3 内新增的单向下行靠 Bind 协商，新旧 Gate/Game 混跑时那条绑定退回逐包回执。
- 不开 NATS ACL 时，payload 自报的 GateID 与 subject 仅防误投不防内网进程冒充；文中 ACL 样例仅覆盖 Gate 通道，生产配置须补齐 Bus、Account RPC 等其余服务权限。
