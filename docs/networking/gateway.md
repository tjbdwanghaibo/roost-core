# Gate 与 Game 接入

玩家客户端有两种方式连进服务器：直接连 Game 进程里嵌入的 TCP，或者先连一个独立的 Gate 进程，再由 Gate 经 NATS 转给 Game。两种方式共用同一个 [TCPServer](../../infra/network/gateway/tcp.go)，业务请求都进入生成的 ProtocolRegistry → Nest Sender → Nest → Entity/DataEngine。

一个工程从嵌入 TCP 起步，需要把客户端连接放到单独进程时，一条命令改成独立 Gate，再用 doctor 检查：

```sh
roost add gate
roost project doctor
```

本机性能数据见[性能报告](../performance/gate-aoi.md)。

除原 TCP 和 WebSocket 外，生成的独立 Gate 还能增开 [Dual 监听](gateway-dual-transport.md)。它支持 TCP-only、KCP/UDP-only 与 Hybrid。Hybrid 在同一 Session 中让小消息优先 UDP、大块和 ≥16 KiB 的写入优先 TCP；UDP 失效时可由尚可用的 TCP 续传。两端协商 RM01 后，客户端换网也可用新路径接回原 Session，保留登录与 Binding。前提是新路径及时到达仍持有会话的同一 Gate 进程；不跨进程重启。Game 与内部 NATS 接线不变。

### 拓扑与传输选型

```mermaid
flowchart LR
    subgraph Clients["客户端承载"]
        C1["原生客户端<br/>TCP (RS v2)"]
        C2["浏览器 / Unity WebGL<br/>WebSocket (wsconn)"]
        C3["弱网原生 / C# 客户端<br/>Gate Dual (TCP + KCP)"]
    end

    subgraph ModeA["模式 A：嵌入式接入（单进程起步）"]
        EmbGame["Game 进程<br/>生成配置：TCP / WS<br/>→ ProtocolRegistry → Nest"]
    end

    subgraph ModeB["模式 B：独立 Gate（连接隔离与扩展）"]
        Gate["独立 Gate 进程 (1..N)<br/>TCPServer (TCP / WS / Dual)<br/>鉴权 · Binding · 广播扇出"]
        NATS["Core NATS<br/>MessagePack 信封<br/>Control / Forward / Outbound / Broadcast"]
        GameIng["Game 进程<br/>GameIngress → ProtocolRegistry → Nest"]
        Gate <--> NATS <--> GameIng
    end

    C1 -. "直连" .-> EmbGame
    C2 -. "直连 / L7 LB" .-> EmbGame

    C1 --> Gate
    C2 --> Gate
    C3 --> Gate
```

## 1. 职责与目录

| 位置 | 责任 |
| --- | --- |
| `infra/network/gateway` | TCP、鉴权边界、绑定、续期、有界转发/出站、广播、排空；不依赖 Nest/Entity/Service/Wiring |
| `infra/network/dualconn` | 可选 KCP Dual 在 TCP 和 KCP/UDP 间共享可靠会话，封装 `net.Listener` / `net.Conn`，负责认证加密、确认和承载接管 |
| `infra/network/wsconn` | WebSocket 接入适配器：把升级后的连接包成 `net.Conn` 交给 TCP 会话（见第 6 节），Gate、嵌入 TCP 与 relay 共用 |
| `wiring/gate` | App singleton、Account、发现、业务 dispatcher、Sync/Lockstep 的便捷接线 |
| `codegen/internal/roost` | 生成协议和配置、嵌入 TCP Mod、Game `NewIngressMod`；不生成另一份 TCP 运行循环 |
| `service/session` | 副本/试炼等运行记录，与 socket、Gate Binding、Sync SessionID 无关 |

独立部署的链路是：客户端 RS v2（经 TCP / WebSocket / Dual）→ Gate → Core NATS → Game Ingress → 业务 handler。

内部信封和默认 Bus/RPC 用 MessagePack。PB、Sync、Lockstep 发给客户端的格式保持原样。Gate 不处理 Entity 业务，也不获取 Entity local 锁。

## 2. 选择和装配接入方式

嵌入部署声明生成的 player TCP Mod。独立部署由两个 Mod 组成：

- Gate 进程声明 `wiring/gate.NewGateMod(options)`。
- Game 进程声明生成的 `player/tcp.NewIngressMod(options)`，并关闭本地的 player TCP listener。

嵌入 TCP Mod 和 Ingress Mod 提供同一个 capability，生成接线会拒绝重复提供。所以同一个 Game 只能装一种入口。

### 用 roost add gate 生成独立部署

命令格式是 `roost add gate [<name>] [--service <player service>]`。前提是工程已经有玩家 TCP 和托管的 account。`roost module add login` 会把这些一并做好。

命令在 roost.yaml 里加一个普通业务服务 gate（mods 是 etcd、nats，uses account），并写上 `access.player.gate: gate`。生成器据此改两边的接线。

Gate 服务装上：

- 不自动登记的 etcd。
- account 的 ClientMod。
- 生成的 `accessplayertcp.NewGateMod()`。它读 `player_access.gate` 下的 `namespace`、`addr`、`advertise_addr`，其余资源上限取 `DefaultOptions()`，Ready 恒为真。

玩家服务的 `bootstrap.New()` 换成 Game Ingress：

- 工程有 `NewAuthenticator` 时用它做认证器，否则用下面“鉴权”一节说的 Accounts。
- `RegisterDiscovery=true`，Ready 恒为真。
- 生成的 IngressMod 从同一段配置读 `namespace` 和 `advertise_addr`。

两端生成的接线都写实际服务名：`options.GateService = "<Gate 服务>"`、`options.GameService = "<玩家服务>"`。Gate 用 `roost add gate edge` 起名、玩家服务在 `roost project new` 时用 `-services world` 起名，这类自定义名字照样能握手，原理见下面“服务名与协议角色”。

命令同时写好配置：

- 玩家服务 `player_access.tcp.enabled: false`。
- 两端用同一个 namespace（`<工程>.access`），都打开 singleton。
- Gate 接过原来的客户端端口 7000。
- 装了 login 模块时，`login.presence.addr` 写成 Gate 的地址。WebSocket 的 `login.presence.ws_addr` 不会写，打开 Gate 的 WebSocket 监听时自己写，见第 6 节“客户端从哪里拿 WebSocket 地址”。

生成的 Gate 读这些键：

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `player_access.gate.namespace` | `roost.access`（命令写成 `<工程>.access`） | Gate 与 Game Ingress 之间内部主题的命名空间，两端必须相同 |
| `player_access.gate.addr` | `0.0.0.0:7000` | Gate 的客户端监听地址。只有 Gate 读这个键 |
| `player_access.gate.advertise_addr` | 无（命令写成 `127.0.0.1:7000`） | 客户端连 Gate 的地址 `host:port`。Gate 把它登记进发现，Game Ingress 把它写进自己的发现候选 |

需要玩家 Dual 时，在独立 Gate 的 `player_access.gate.dual` 设置 `addr` 与部署私钥；`addr` 留空则关闭。客户端显式配置 Dual 地址与对应固定公钥，不从 `advertise_addr` 推导。负载均衡须将这个端口的 TCP、UDP 和换源后的恢复流量路由到原 Gate；详情见[部署说明](gateway-dual-transport.md)。

一个工程生成一个 Gate 服务。多个 Gate 进程是同一个服务的不同 sid。

### 用 doctor 检查独立部署

`roost project doctor` 的 `gate:*` 检查这些约束：

| 检查 | 内容 |
| --- | --- |
| `gate:ingress` | 声明了 Gate ⇔ 玩家服务走 Game Ingress |
| `gate:config` | Gate 服务和玩家服务的配置文件都存在 |
| `gate:player-tcp` | 玩家服务的嵌入 TCP 已关闭 |
| `gate:namespace` | 两端的 `player_access.gate.namespace` 相同 |
| `gate:etcd-singleton` | 两端都装了 etcd、开了 singleton，`etcd.service_prefix` 相同 |
| `gate:client-address` | 给客户端的地址（`login.presence.addr`、`portal.servers`、玩家服务的 `advertise_addr`）等于 Gate 的 `advertise_addr` |

### 演练生成的 Gate

`scripts/testdata/gate-drill/gate-drill.sh` 在本机起一个 Gate 进程，跑一次登录。用 `DRILL_GATE_NAME` 和 `DRILL_PLAYER_SERVICE` 可以换成自定义服务名。

多个 Gate、故障重启用 game-demo 的手工接法脚本 `scripts/test-demo-login.sh` 演练。

### 手工接线

要调整 Gate 的资源上限，或者要多套 Gate 配置，按本节手工接线。参考 `scripts/testdata/demo-drill/gate.go.txt` 与 `ingress.go.txt`。

`DefaultOptions()` 提供资源默认值。在此基础上：

- Gate 要明确设置 `TCP.Enabled=true`、监听地址和业务 `Ready`。
- Game 要提供业务 `Ready`。
- Ready 只快速读取已经维护好的准入状态，不能每个包都做 I/O。
- 两端都要启用 App singleton，并依赖同一应用命名空间下的 NATS。

### 服务名与协议角色

`gate` / `game` 是协议角色，只出现在 NATS 主题和收件箱前缀里，和进程的服务名无关。

App 按实际服务名（`app.RegisterServer` 的名字）持有单实例锁 `<key_prefix>:<服务名>:<sid>`。wiring/gate 核对对端身份时用 `Options.GateService` / `GameService`，空串取 `gate` / `game`，incarnation 照常核对。发现候选也按实际服务名登记：Gate 登记 GateService，Game Ingress 登记 GameService。Gate 的 FixedGameResolver 按 GameService 查。

两端的 Options 必须写同一对名字。接线会这样检查：

- 本端的锁键和 Options 写的本端服务名不符时，`Provide` 拒绝启动，错误里给出锁键和接线名。
- 服务名不能含 `:` 或空白，GateService 和 GameService 不能相同，否则同样拒绝启动。
- 对端名字写错只能在握手时发现：握手被拒，客户端只看到 EOF。

生成工程的两端由生成器写同一对名字，不用手填。`system` 广播发起方按 `system` 服务名核对身份，没有映射。

### 鉴权

没有提供 Authenticator 时，接线用 `Accounts.ValidateSession` 校验签名 session 票据、PlayerID 和固定 Game SID。握手票据是 `enter:<进服票据>`（登录入口签发）时，交给 `Accounts.EnterServer`。新号第一次握手时，account 建出账号和玩家号的映射。

自定义 Authenticator 也必须返回可信的固定路由，不能按客户端自报的 SID 随机选 Game。

绑定阶段 Gate 和 Game 各自验证一次，之后的数据包不再查 Account。

### 发现

使用发现时，两端设置 `RegisterDiscovery=true`，并装配 `etcd.NewEtcdMod(etcd.WithoutServiceRegistration())`。

- 接入监听、订阅启动并且 NATS Flush 完成后，才登记候选。
- 一个 Discovery 只有一个登记拥有者。
- Game 候选必须带 `access.incarnation` 和 `access.ingress_ready=true`。
- Gate 默认用 FixedGameResolver 按 GameService 只查固定 SID，也可以显式注入 `ResolveGame`。
- 发现只给出候选，真正的身份由 SingletonIdentityChecker 核对。

### 信任边界

信任边界是内网加 Gate 的客户端鉴权。

NATS 只给内部服务用、只在内网可达，开连接级账号（`nats.username` / `password`）。Gate 有状态，只有鉴权并绑定成功的连接才能把数据经 NATS 送进 Game。

按 subject 限制每个进程来源前缀和 reply inbox 的 NATS ACL 是可选加固，部署时不要求。不开 ACL 时，应用 payload 自报的 GateID 和 subject 只防误投，防不住内网进程冒充。可选 ACL 的权限配置和测过的边界见[具体契约](gateway-implementation.md)。测试用私有 broker 和临时测试用户，不用改共享的业务 broker。

## 3. 绑定与请求结果

### 绑定顺序

完整绑定包含 PlayerID、SessionID、Gate/Game 的 SID 与 incarnation、连接 nonce，以及 Game 签发的 BindID。顺序是：先 Bind，再物理写出 AuthACK，最后 Activate。

- OnActive / OnClosed 用 Game 分配的、不复用的数值 receiver 建立和关闭 Sync/Room 生命周期。
- `OnActivated` 是可选回调，在 OnActive 成功之后调用一次，多带一份 Game 在 Bind 时自己认证得到的 Principal（含 Claims）的副本。它只是通知：没有返回值，不能拒绝绑定，自身的 panic 会被恢复并计数。生成的 Game Ingress 用它把会话激活告诉认证器（`SessionObserver`）。
- 旧连接的关闭、旧出站的失败不会解绑新连接。
- 不同 SessionID 可以属于同一个玩家。框架没有隐式的全局单点登录。

### 同一会话的新连接替换旧连接

同一 SessionID 的新连接会替换旧连接。新旧按连接被接受的先后判定，不按握手完成的先后。这样客户端放弃握手立即重连时，旧连接不会把新连接踢掉。

每条连接被接受时取得本进程内递增的**接受序号**（`ConnectionSession.Admission`）。客户端还可以在认证帧里带一个**连接代号**（`ConnectionSession.Generation`），用于接受序号没法比较的跨 Gate 情形。三种情形的判定如下。

嵌入 TCP，以及 Gate 本地的连接表：

- `TCPServer.registerSession` 在同一把锁里比较接受序号。
- 已登记的是更晚接受的连接时，迟到完成的旧登录在 ack 之后被拒绝登记并断开，新连接不受影响。
- 同一进程内接受先后是精确的，不看连接代号。

独立 Gate、同一 Gate 实例：

- Gate 把接受序号随 Bind 交给 Game（`ControlRequest.Admission`）。
- Game 的绑定表 `bindingTable.finish` 对同一 Gate 实例（`Binding.Gate` 含进程代际）的同一 SessionID 按序号判新旧。
- 已绑定的是更晚接受的连接时，迟到完成的旧 Bind 被拒，原因是 `superseded by a newer connection of the session`，不退役任何绑定。Gate 收到拒绝后不发 ack，关掉那条旧连接。
- 旧连接先完成时，新连接的 Bind 照常替换它。
- 判定和写入在同一把锁里。两次 Bind 无论怎样交错，留下的都是接受得更晚的那条。连接代号不参与。

独立 Gate、跨 Gate 实例，包括同一 SID 的 Gate 重启后的新代际：

- 各 Gate 的接受序号各自编号，没法比较。Game 改比 Bind 带来的客户端连接代号（`ControlRequest.Generation`，内部协议版本 3）。
- 下面三条同时成立时，迟到完成的 Bind 被拒，收尾方式和上一种情形相同：两边都带了代号；已绑定的那条代号更大；这次 Bind 到达 Game 早于已绑定的那条被确认，也就是两次握手在 Game 上重叠。
- 任一条不成立，就是后完成者胜出。被替换的那条由它所在的 Gate 关闭。

### 连接代号

连接代号由客户端生成，服务端只比大小。

代号放在认证帧里，不放在登录票据里。票据由登录服签发，同一会话重连通常复用同一张，表达不了“哪次连接更晚”。代号是每次连接的客户端事实。

认证帧的载荷写成信封 `0x00 'G' <8 字节大端代号> <票据原文>`（`wire.EncodeAuth`）。不带代号时，载荷就是票据原文。`TCPServer` 在鉴权前剥掉信封（`wire.DecodeAuth`），业务 `Authenticator` 和 Game 的二次鉴权只看到票据原文。以 0x00 开头却不是完整信封的首包按坏帧拒绝。

Go robot / loadtest、C# 和 C++ 运行库都在每次连接时自动带代号。C# 和 C++ 覆盖 Unity 的 native 与托管两条路线，以及经 C ABI 的 Unreal。字节布局和非 Go 客户端的生成方法见[客户端说明](../../client/README.md)的“鉴权首包的连接代号”一节。

代号要在客户端重启后仍然单调。各运行库都取 `max(上一个 + 1, 当前 Unix 纳秒)`：

| 客户端 | 取代号的位置 |
| --- | --- |
| Go | `robot/transport.AuthPacket` 每次调用取 `NextConnectionGeneration` |
| C# | `TcpSession.ConnectAsync` 取 `AuthPayload.NextConnectionGeneration` |
| C++ | `roost_connect` |
| TS（`@roost/client/gate`） | 每次握手取 `nextConnectionGeneration`（`Date.now()` 毫秒 × 10⁶，bigint） |

这样进程内严格递增，和时钟无关。重启后不需要持久状态也会更大，因为重启至少耗时毫秒级，新进程从当时的时钟起算。纯内存计数器不行：重启后从 1 开始，新连接会输给旧连接。

客户端重启前后时钟被往回拨时，新进程的代号可能小于旧进程。后果有界：它只在和旧进程仍在途的握手重叠时被当成旧的拒掉一次，新连接被关，客户端重连一次就恢复。已确认的旧绑定挡不住之后到达的 Bind。不会两条都断，也不会永久拒绝。

代号锁不死会话。“到达早于确认”这一条让代号只裁决在 Game 上重叠的握手。一条带超大代号的绑定确认之后，不管它来自客户端缺陷还是持票据者故意，之后到达的 Bind 无论代号多小都照常替换它。被它拒掉的只有确认时已经在途的那几次 Bind。比较只在同一 SessionID 内进行，碰不到别的会话。

### 转发结果

Gate Forward 只做一次传输尝试。预算包含 Gate 等待、NATS、Game 等待和业务 dispatcher。控制请求也有条目和字节上限、固定数量的 worker，排队会消耗原预算。

| 结果 | 含义 |
| --- | --- |
| `NotAdmitted` | 确认没有交给 dispatcher |
| `Completed` | 内部执行及本地出站已准入。它不是落库确认，也不是客户端业务处理确认 |
| `Unknown` | 交给 dispatcher 之后失败或超时，或者回执丢失。扣款、发奖这类写请求不能自动重放 |

## 4. Sync、Lockstep 与广播

### Sync 与 Lockstep 的出站

`wiring/gate.Transport` 把 Entity Sync 和 Lockstep 接到 Game 同一个有序出站口。数值 receiver 发送时冻结完整的 binding。

Sync 保持原来的 profile/AOI/epoch/版本，以及 handler 完成后的 on_change 加 20Hz 兜底。setter 只标脏。Push 成功只表示本地准入。异步下游失败时，关闭对应的完整旧 binding 和 Sync lifetime。

Lockstep 房间的接入、退出、输入、校验、Tick、追帧仍走业务唯一的 Room owner。迟到的断线用 `lockstep.Match.DetachSession(player, session)` 条件解绑。不能在 NATS callback 里直接改 Room 或 Entity。两种 Lockstep 发送接口最终都经 TCP。

PB、Sync、Lockstep 共用每个绑定的 OutSeq 和有界出站。Gate 检查序号是否连续，并复用唯一的 socket writer。按完整协议包发送，不按字节截断 Sync 帧。重复的包不重写。出现缺口或持续发送失败就关闭连接，重连后恢复全量或追帧。

Game→Gate 默认单向发布：新 Gate 在 Bind 时提议，新 Game 接受后按序 `PublishOnce`，不再逐包等 Gate 的准入回执。末尾几帧丢了、后面又没有新帧时，Gate 用续期带回的发布水位发现，超过 `outbound.max_age` 仍没补齐就关连接。Gate 或 Game 任一端是旧版时，这条绑定保持逐包回执，内部协议版本仍是 3，可以滚动升级。细节见[实现契约的单向下行](gateway-implementation.md#46-单向下行与丢尾检测)。

### 广播

`gateway.BroadcastSender` 支持三种目标：指定玩家、指定 Game 的在线连接、由 system 身份发起的 AllOnline。

- Game 只能广播自己拥有的连接。
- 通用广播只发 PB push，不把各客户端不同的 Sync delta 当通用广播。
- 每个 Gate 返回准入统计和 completed / not_admitted / unknown。
- 同一 BroadcastID 在有限窗口内返回首次结果，不重复投递。换了内容却复用 ID 会被拒绝。
- 统计按连接计，同一玩家的多个会话各算一次，不是精确的全局在线玩家数。

### 慢消费者的处理

三种接入对“这条连接收不下”的处理都是断开连接，客户端重连后恢复全量或追帧。

| 接入 | 收不下时 |
| --- | --- |
| 嵌入 TCP | 出站队列满，或在 `write_timeout` 内写不出：接入层当场关闭该连接（见下面“嵌入 TCP 的出站”）。全进程驻留预算 `player_access.tcp.outbound.resident_bytes` 耗尽时不关连接，见下面的例外 |
| 独立 Gate 的 Gate 侧 | 任何入队失败（每连接出站队列满，也包括 Gate 自己的 `outbound.resident_bytes` 耗尽）、帧超过 `outbound.max_age`、序号不连续、续期水位显示丢尾且超过 `outbound.max_age` 没补齐、写 socket 时一帧写到一半写期限到期：关闭该连接。outbound 订阅因 NATS pending 超限丢消息时只计 `outbound_slow_consumer`，不整体摘掉 Gate，丢了包的连接按前面的缺口或丢尾规则关闭。Lockstep 快照在慢链路上被断开就是最后一种，见 [Sync 指南](../core/sync.md)的“经嵌入 TCP 追帧：随链路放慢”一节 |
| Game Ingress（Game 侧可靠队列） | 异步发送失败、帧超过 `outbound.max_age`：退役绑定并通知 Gate 关闭连接。入队背压（这条绑定的队列满）只把错误交还推送方：Entity Sync 推送由推送方关闭该玩家的全部连接（`wiring/selfsync.PushPlayerFrame`，自身视图与 game-demo 场景共用）；PB 推送由业务按返回的错误处理 |

例外是 Game 进程的驻留预算耗尽。这时不是哪条连接慢，所以不断开任何人：

- 触发条件是 Game Ingress 的 `outbound.resident_bytes` 耗尽，对应 `nettransport.ErrResidentBudgetExhausted`。它同时满足 `ErrReliableBackpressure`。
- Entity Sync 推送交还 `entitysync.ErrRetryLater`。Manager 本轮从被拒的会话起停推，只作废没交付到的 subject 并保留其脏状态，下一轮从被拒的会话开始轮转。
- 停滞的绑定不会长期占住预算。每帧从入队起最多驻留 `outbound.max_age`，到期发不出去的绑定被关闭，释放预算。
- 持续耗尽只会在健康流量持续超过发送能力时出现，代价是同步延迟上升。细节和放大见[实现篇的 Sync](../internals/04-sync.md)“自身视图（SelfView）的生命周期”一节。
- 同一玩家只有部分连接因预算拒收时，仍按“收不下”断开。原因是收下这一帧的连接会把重试的同一 tick 当旧包丢掉。

嵌入 TCP 的全进程驻留预算（`player_access.tcp.outbound.resident_bytes`，`gateway.ErrResidentBudgetExhausted`）用同一个例外：`PushPlayerFrame` 把两个哨兵都交还 `ErrRetryLater`。区别是嵌入 TCP 没有 `max_age`，停读连接占着的预算要到每连接上限或 `write_timeout` 才归还，见下面“嵌入 TCP 的出站”。

### 激活回调里推送

Game Ingress 的绑定在激活回调（`OnActive`）执行期间已经可以按玩家推送。`PushPlayer`、`PushSyncPlayer`、`ActiveSessions`、`ConnectionActive`、`SessionCount`、`CloseSessions` 都把它算在内。

Gate 先物理写出 AuthACK、准备好接收出站，才发 Activate。所以激活回调里登记的同步如果在回调返回前推送，不会得到“玩家没有连接”。激活失败的绑定随即关闭，不再算在内。

### 按连接判断在线

关闭事件 `TCPSessionClosed` 带 `ConnectionID`，与 `Session.ConnectionID()` 相同：嵌入 TCP 是连接 nonce，独立 Gate 是 `Binding.ConnectionNonce`。订阅方用它分辨“关掉的是不是我登记的那一条”，不能只看玩家号或可复用的 SessionID。room 模块的断线订阅就是这样用的。

`PlayerRuntime.ConnectionActive(playerID, connectionID)` 回答这条连接现在是否还登记在本进程。两种部署都是先从查找表摘掉、再发布关闭事件，所以收到某条连接的关闭事件时，它一定答 false。

关闭事件可能丢：队列满时丢最旧的。按连接维护在线状态的订阅方要用 `ConnectionActive` 定期补扫，并在登记之后立刻问一次，补上“关闭先于登记”的情形。

`PlayerRuntime.SessionCount()` 统计连接，不是在线玩家数。同一 PlayerID 的两条连接可以算两条会话；标准 login 模块按承载服调用 `OnlinePlayerCount(sid)` 统计不同的已激活正 PlayerID，两条连接只占一人。未知不是实测零，不能退回连接数代替。

### 会话路由（可选）

会话路由让一条已绑定的连接和 Game 之外的受信进程（例如 FPS 权威世界）直接交换帧：Game 调 Gate 的 `InstallRoute` / `RevokeRoute` 发授权和撤销，owner 用 `DeliverRoute` 下发帧，客户端上行帧按授权转给 owner。它只能手工装配，在 Gate 设 `wiring/gate.Options.Routes`；`roost add gate` 生成的 Gate 不设它，也就没有会话路由。只支持原 TCP 和 WebSocket 连接。契约见[实现契约的会话路由](gateway-implementation.md#11-会话路由)，现成接线是 [wiring/fpsroute](../../wiring/fpsroute/README.md)。

### 嵌入 TCP 的出站

嵌入 Game 的 TCP 没有 Gate 那一跳，出站同样有界、异步。每个连接有一条出站队列和唯一的写协程（[tcp_session.go](../../infra/network/gateway/tcp_session.go) 的 `enqueue` / `writeLoop`）。PB 推送、Sync、Lockstep、读循环的回包和心跳 ACK 按入队顺序写出。

`TCPRuntime.Push*` 只入队：

- 返回 nil 表示该连接已准入，不表示已写出。
- 准入只取一把不跨 I/O 的队列锁，不等 socket。所以 `Push*` 不需要 `fctx.BlockingError` 守卫，业务 worker、场景 Sync Flush、Lockstep Tick 都可以直接调用。
- payload 入队时复制，调用返回后可以复用。

#### 等待写出的推送

唯一的例外是 `TCPRuntime.PushLockstepSessionWritten`（内部是 `tcpSession.pushWritten`）。它用同一条队列，但入队后等这一帧被写协程写出。它只给 Lockstep 可靠通道用，也就是 `lockstep.TCPSender` 的 `SendReliable`：追帧页、快照分块和恢复失败通知。这样追帧和快照会随链路速度放慢。

| 情况 | 结果 |
| --- | --- |
| 已写进 socket | 返回 nil |
| 写出失败或连接关闭 | 立即返回 `errConnectionBroken` |
| ctx 结束，这一帧还没被写协程取走 | 撤回这一帧：不写出、归还额度、推送序号不留空洞，返回 ctx 的错误，连接不关闭 |
| ctx 结束，这一帧已被取走 | 照常写完，返回 ctx 的错误，连接不关闭 |

它不走读循环回包的直写快路径：调用方截止早于 `write_timeout` 时，直写会写出半帧而关闭连接。实时帧（Tick 的当前帧广播、场景 Sync）不要用它，原因见 [Sync 指南](../core/sync.md)的“经嵌入 TCP 追帧：随链路放慢”一节。

#### 每连接上限

慢连接的策略和独立 Gate 一致：

- 一帧入队会让该连接的“排队 + 在途”超过 1024 帧，或超过 `max(2 MiB, 2 × (max_payload_bytes + 16))` 字节时，拒绝这一帧并当场关闭该连接，计 `player_tcp_outbound_overflow_total`。推送方得到 `errConnectionBroken` 并注销它。
- 一帧在 `write_timeout` 内写不出、写出半帧或 socket 失败，由写协程关闭连接，计 `player_tcp_write_error_total`。

“在途”是写协程已从队列整批取走、还没写完的帧。帧数和字节都在入队时计入、写出一帧后才扣减，所以这两个上限就是一条连接最多驻留的量：停读连接最多收下 1024 帧，第 1025 帧被拒。读循环直写快路径上的那一帧不经队列，不计入。

队列里剩下的帧随连接丢弃，客户端重连后恢复全量或追帧。因此逐会话串行推送的调用方不会被一个停读客户端每轮拖住 `write_timeout`（缺省 5s）。

每连接上限没有配置键。场景 Sync 和 Lockstep 每次每连接只推几帧，上千帧的突发不现实，所以帧数上限定为 1024。

#### 全进程驻留预算

每连接上限只防得住一个停读客户端。很多客户端同时停读时，比如恶意连接或网络抖动，每条都没到自己的上限，进程却已驻留“连接数 × 每连接上限”，缺省最坏约 20 GiB，要等 `write_timeout` 才逐个关掉。

`player_access.tcp.outbound.resident_bytes`（`TCPConfig.OutboundResidentBytes`）是一个 `TCPServer` 全部连接共用的上限，缺省 256 MiB。口径与独立 Gate 的 `outbound.resident_bytes` 相同：排队中的字节，加上写协程已取走还没写完的字节，每帧按 payload + 16 字节头计。

| 项 | 取值 |
| --- | --- |
| 缺省 | 256 MiB |
| 取值范围 | `[max_payload_bytes + 16, 1 TiB]` |
| 非法值 | 加载时按键名拒绝。生成 Mod 的 `configFromViper` 与 `NewTCPServer` 共用 `ValidateTCPConfig` |
| 代码构造的 `TCPConfig` 填 0 | 取缺省值 |

缺省 256 MiB 的来由：独立 Gate 缺省 128 MiB 对应 4096 个连接，嵌入接入的缺省 `max_connections` 是 10000，按比例约 312 MiB，取整到 256 MiB。正常负载下写协程很快把帧交给 socket，全进程驻留接近 0。10000 个连接各有约 26 KiB 同时在途才会用满。超出时 Sync 交还 `ErrRetryLater` 重试、不断开，代价是延迟。

计账在 [tcp_session.go](../../infra/network/gateway/tcp_session.go) 的 `outboundBudget`。`enqueue` 在队列锁内先查每连接上限，再对全进程预算做原子比较交换预留。放不下就当场拒绝，不等待，所以场景 Sync Flush、Lockstep Tick 和业务 worker 调 `Push*` 仍然不阻塞。每连接的 `queuedBytes` 和全进程计数在队列锁内同增同减。

预算拒绝时返回 `gateway.ErrResidentBudgetExhausted`（不带 `errConnectionBroken`），计 `player_tcp_outbound_budget_exhausted_total`，**不关闭连接**，因为不是这条连接慢。在 `PushPlayer*` 里，它和 ctx 结束、payload 超限一样算“入队前拒绝”，即使其他连接收下了也返回错误。上层这样处理：

| 上层 | 处理 |
| --- | --- |
| Entity Sync（`wiring/selfsync.PushPlayerFrame`，自身视图与 game-demo 场景） | 交还 `ErrRetryLater` 重试，与 Game Ingress 的 `nettransport.ErrResidentBudgetExhausted` 同一规则。infra 不能依赖 framework，所以是两个哨兵 |
| Lockstep 实时帧 | 对这个接收者丢失，按数据报丢失处理，由下一个广播包的冗余帧或客户端追帧补上 |
| Lockstep 追帧页 `PushLockstepSessionWritten` | 立即返回错误，计一次追帧失败 |
| PB 推送与业务异步 `Session.Reply` | 把错误交给业务 |

读循环自己的回包和心跳 ACK（`writeQueued`）计入驻留，但不会被拒。读循环等它写出才读下一个请求，每连接至多一帧。拒绝它只能结束读循环、断开一个正常读的客户端。因此驻留可能超出预算，至多 `max_connections × (max_payload_bytes + 16)`。读循环直写快路径上的那一帧不经队列，不计入。

预算这样归还：

- 写协程写出一帧，或 `pushWritten` 撤回还在排队的一帧时，各归还这一帧。
- 写协程退出时（`Close`、写失败、服务器停止），一次归还这条连接剩下的全部，包括队列里的帧和写失败那一批没写的帧，并置 `released`，之后的入队被拒。这是唯一的收尾点，每个字节恰好归还一次。
- 停读连接占着的预算，要等它撞上每连接上限被关，或者 `write_timeout` 写超时，才随写协程退出归还。在这之前，健康连接的推送可能被拒，Sync 延迟上升。

预算只保证内存上界，不区分谁占着。被停读连接占满时，健康连接的推送同样被拒。

#### 演练驻留预算

```sh
ROOST_TCP_BUDGET_DRILL=1 go test -run TestOutboundBudgetDrill -v ./infra/network/gateway/
```

演练在真实回环 TCP 上运行：健康客户端一直读，停读客户端握手后不读。用 `DRILL_*` 环境变量设置健康和停读连接数、帧大小、每秒轮数、时长、预算和 `write_timeout`。输出驻留峰值、预算拒绝、溢出关闭、写期限关闭，以及健康连接收到的帧。驻留峰值是在包内直接读预算得到的，生产环境没有驻留 Gauge。

#### 顺序

- 服务推送的 RS 序号由写协程在写出时分配，等于实际 socket 写顺序。
- 读循环的回包入队后，等它写出才读下一个请求，所以 handler 里先发的推送先于它的回包。队列空闲且没人在写时，回包直写，省掉一次协程切换。
- 不同生产者之间以入队先后为序。
- 业务可见的 `Session.Reply` 与推送一样只入队。
- 独立 Gate 不走这条队列。它的 AsyncTransport 已按绑定排队，`WritePacket` 同步直写，并把结果交回那条队列。

以上是本地提交与普通 TCP 的流顺序。若手工给公共 `TCPServer` 接入 Dual，`PushLockstepSessionWritten` 写快照/追帧时使用恢复 lane，普通回复和实时帧使用默认 lane。跨 lane 到达顺序不保证与写出顺序一致，不能用下行 RS Seq 表达跨 lane 状态依赖。这不是生成的嵌入 TCP 配置项，独立 Gate 的 `GameIngress.PushBound` 也不提供 Written 回执。具体契约见 [Dual 顺序与恢复](gateway-dual-transport.md#42-hybrid-的大块与小消息分流)。客户端上行的递增请求序号规则不变。

#### 协程与资源

每个已认证连接都有一个写协程。嵌入模式下每连接的 goroutine 是 2 个：读循环和写协程。

独立 Gate 模式下 TCP 服务端同样为每连接启动写协程。但 Gate 的推送走 `WritePacket` 直写、不进这条队列，写协程通常空闲。Gate 模式的心跳 ACK 和嵌入模式一样走 `writeQueued`：队列空闲时直写，否则排在队列后面等写出。

连接返回时的顺序是：从查找表移除会话，关闭会话，等写协程退出，再释放连接槽并发布关闭事件。所以 `Stop` 的排空也覆盖写协程。订阅方（`OnSessionClosed`）收到关闭时，这条连接排队和在途的字节已经还给全进程驻留预算。

#### 出站指标

| 指标 | 口径 |
| --- | --- |
| `player_tcp_outbound_budget_exhausted_total` | 因全进程驻留预算被拒的入队次数。不关连接。同一帧推给玩家的每条连接各计一次 |
| `player_tcp_outbound_overflow_total` | 因每连接上限被拒的入队次数，不是被关闭的连接数。队满那一帧关闭连接后，后续推送看到连接已关闭，不再计这一项；但并发推送方可能在关闭前同时撞到上限，各计一次 |
| `player_tcp_push_closed_total` | 推送路径（`PushPlayer` / `PushSession` 等）因 `errConnectionBroken` 注销并关闭连接的次数。溢出时计一次。写协程因写超时或 socket 失败自己关闭的连接，在读循环注销它之前如果还有推送到达，这些推送各计一次；没有推送到达则不计 |
| `player_tcp_write_error_total` | 写 socket 失败的次数，包括写协程、读循环直写、Gate 的 `WritePacket`。关闭连接时正在进行的那次写会被打断并计入，所以一个停读连接因溢出被关闭时，三项通常各至少加一。连接关闭后被拒绝的写不计入 |

## 5. 停机与指标

停止的顺序是：先关闭准入，再等已接纳的 dispatcher、回调和出站真正排空，然后注销发现、关闭 TCP。超时后保留实例和依赖，可以用新的 context 继续等待。取消等待不代表事务已经停止。

`gate.channel.result_total` 与 `gate.channel.failure_total` 使用有限的 role/phase/result 标签。Stats 返回当前绑定和驻留预算。不要把 PlayerID、SessionID、incarnation 或票据放进指标标签。

完整的配置、协议和契约见[设计与实施契约](gateway-implementation.md)。

## 6. WebSocket 接入

浏览器可以经 WebSocket 连玩家接入，嵌入 TCP 和独立 Gate 都能开。WebSocket 只是一层接入：握手、票据与连接代号、路由、出站预算、空闲与写超时都沿用 TCP 那一套，没有另做。

本节讲服务端。客户端一侧，C# `Roost.Client`（含 Unity WebGL）和 TS `@roost/client/gate`（浏览器）能经 WebSocket 连玩家接入，用法见[客户端手册](../../client/README.md)的“C# 经 WebSocket 连玩家接入（含 Unity WebGL）”和“TS 经 WebSocket 连玩家接入（网页）”两节。C++ `client/cpp` 可使用玩家 TCP 或显式配置的 Gate Dual，不提供玩家 WebSocket。

### 打开 WebSocket 监听

生成工程先声明 WebSocket 传输（要求工程已有玩家 TCP）：

```sh
roost add transport websocket
```

命令在 roost.yaml 的 `access.player.transports` 加上 `websocket`，但不改配置文件。写上 `addr` 才会开监听：

```yaml
player_access:
  tcp:                      # 独立 Gate 部署写在 player_access.gate 下
    websocket:
      addr: 0.0.0.0:7080
      allowed_origins: game.example.com
```

嵌入 TCP 读 `player_access.tcp.websocket.*`，独立 Gate 读 `player_access.gate.websocket.*`。生成的 Mod 把这些值原样透传进 `TCPConfig.WebSocket`。Game Ingress 不监听 WebSocket。

| 键（`websocket.` 之后） | `TCPConfig.WebSocket` 字段 | 缺省 | 说明 |
| --- | --- | --- | --- |
| `addr` | `Addr` | 空，不开 | 监听地址 `host:port`。部署模板按约定的 7080 发布 |
| `path` | `Path` | `/ws` | 接受升级的路径，精确匹配。必须以 `/` 开头，不带查询串、片段和空白 |
| `allowed_origins` | `AllowedOrigins` | 空，拒绝所有带 `Origin` 的请求 | 逗号分隔的浏览器页面来源，写法见“限制浏览器来源” |
| `trusted_proxies` | `TrustedProxies` | 空，不看转发头 | 逗号分隔的 CIDR 或单个地址，写法见“七层负载均衡后的客户端地址” |

另外两个值不单独配置：单条消息上限是一个最大帧（`max_payload_bytes + 16`），升级请求的期限取 TCP 配置的 `HandshakeTimeout`。

`AllowedOrigins` 和 `TrustedProxies` 是逗号分隔的字符串而不是切片，因为 `TCPConfig` 要保持可比较，生成工程的测试用 `!=` 比较整份配置。

TLS 由前置负载均衡终结（`wss`），进程里不配证书。

#### 配置检查

`ValidateTCPConfig` 经 `WebSocketConfig.Validate(section)` 按键检查：

- `addr` 非空时才检查 `path` 和 `allowed_origins`。
- `trusted_proxies` 只要写了就检查。一个相信所有人的列表应该在写下时就报错，而不是等到打开监听那天。

生成的配置类型（`tcpConfig`、`gateConfig`）带 `ValidateConfig`，它调用同一个 `WebSocketConfig.Validate`。所以 App 启动前、进程的 `--check-config`、`roost config check` 和 doctor 的 `config-check` 都按运行时的规则拒绝写错的值，并点名出错的键。

没有声明 websocket 的工程写了 `player_access.{tcp,gate}.websocket.*`，`roost config check` 和 doctor 的 `config-schema` 会报失败，并提示运行 `roost add transport websocket`。不声明 websocket 的工程，生成结果与没有这项功能时完全相同。

#### 部署模板与 doctor

生成的部署模板按约定的 7080 发布玩家 WebSocket 端口。发布在 Gate 上（声明了 Gate 时），否则在嵌入 TCP 所在的服务上：

- k8s：容器端口与 Service 端口 `player-ws`，NetworkPolicy 只放行带 `player-access` 标签的命名空间。
- 生产 compose 的 `ports`，docker 示例的 `-p`。

生成器不写 `addr`。开 WebSocket 时写 `0.0.0.0:7080`；换端口时要同步改部署模板。负载均衡和 TLS 终结按你自己的环境配置。

doctor 给 `websocket.addr` 打 `listen` 标签：嵌入 TCP 跟着 `player_access.tcp.enabled`，Gate 总是参与。它参与同一台机器上的端口冲突检查（`config-across-services`）。没写地址（空串）的监听键不参与。

生成工程的 `docs/ROOST_YAML.zh-CN.md` 和 `docs/PLAYER_ACCESS_TCP.zh-CN.md`（“WebSocket 接入”一节）只在声明了 websocket 时写这些内容。

#### 手工接线

手工接线时设置 `wiring/gate.Options.TCP.WebSocket`，或直接设置 `gateway.TCPConfig.WebSocket`。

`TCPConfig.WebSocket.Addr` 非空时，`TCPServer.Start` 另开一个 `wsconn.Listen`。升级好的连接进入与 TCP 连接同一个 `acceptLoop`：连接上限、按 IP 上限、握手槽、`serveConnection`、会话登记和 `Stop` 时的排空都不区分来源。

唯一按连接类型分支的地方是写一帧（`writeFrameBytes`）。TCP 用 writev；WebSocket 连接用 `WriteMessage` 把帧头和载荷写成一条消息。`net.Buffers` 在非 TCP 连接上会逐段 `Write`，一帧就会拆成两条消息。

实际监听地址由 `TCPServer.WebSocketAddr()` 和 `wiring/gate.GateMod.WebSocketAddr()` 报告。

### 限制浏览器来源（Origin）

不带 `Origin` 头的请求总是放行，例如原生客户端和工具。它们的身份仍由首帧票据认证。

带 `Origin` 的请求必须匹配 `allowed_origins` 的某一项，否则得到 403。

**白名单为空时，所有带 `Origin` 的请求都被拒绝，同源页面也一样。** 这是有意的失败即关闭：游戏页面通常与接入地址不同域，前置负载均衡还可能改写 `Host`，按 `Host` 判断同源靠不住。不开白名单，就不会有浏览器连上来。

每一项按 `path.Match` 不分大小写匹配：

| 写法 | 匹配对象 | 例子 |
| --- | --- | --- |
| 不含 `://` | Origin 的 `host[:port]` | `game.example.com`、`*.example.com`、`localhost:*` |
| 含 `://` | 连 scheme 一起匹配 | `https://*.cdn.example.com` |
| `*` | 任何来源 | 只用于开发 |

被拒的升级计入 `player_tcp_websocket_rejected_total`，见“指标与关闭码”。

### 七层负载均衡后的客户端地址

前面有七层负载均衡时，连接的 TCP 对端是负载均衡自己。`websocket.trusted_proxies` 列出负载均衡的地址（逗号分隔的 CIDR 或单个地址），握手时按下面的规则定出客户端地址。`Conn.RemoteAddr()` 返回这个地址，`max_connections_per_ip` 的计数和鉴权器收到的 `net.Addr` 都用它。

配置从 `TCPConfig.WebSocket.TrustedProxies` 传到 `wsconn.Config.TrustedProxies`。

1. 列表为空（缺省）：**完全不看请求头**，按 TCP 对端计数。否则任何客户端都能自己带一个头冒充别的地址、绕过限额。代价是经七层负载均衡时，全部 WebSocket 连接都算负载均衡一个 IP，要把上限按负载均衡的数量调大。
2. 直连对端不在列表里：不看请求头，用对端地址。
3. 直连对端在列表里：把 `X-Forwarded-For` 的各项（多行按出现顺序拼接）从右往左看，跳过在列表里的，第一个不在列表里的就是客户端地址。最左边一项是客户端自己能填的，不能取，所以负载均衡要追加这个头，而不是原样转发客户端带来的头。各项可以带端口（个别代理会带）。IPv4 映射的 IPv6 地址会还原成 IPv4。取出的地址端口为 0。
4. 对端可信，但头缺失或为空（`missing`）、剥到的某一项不是地址（`invalid`）、或者每一项都可信（`all_trusted`）：退回对端地址。这些连接仍按负载均衡的地址计数，方向上更严。同时计 `player_tcp_websocket_forwarded_fallback_total{reason}`，Debug 日志带对端地址。这个指标持续增长，多半是负载均衡没有加 `X-Forwarded-For`。
5. 只认 `X-Forwarded-For`。`Forwarded`（RFC 7239）和 `X-Real-IP` 不读。四层负载均衡的 PROXY protocol 不支持。

列表的检查规则：

- 全零前缀（`0.0.0.0/0`、`::/0`）等于让所有人伪造地址，会被拒绝。
- IPv4 映射的 IPv6 前缀会被拒绝，例如 `::ffff:0:0/96`（即全部 IPv4）。要写成 IPv4。
- 拒绝发生在 `ValidateTCPConfig` / `wsconn.Config.Validate`，生成工程的启动前检查、`roost config check` 和 doctor `config-check` 同样拒绝。

按 IP 上限拒绝的连接，Debug 日志里同时写客户端地址和 TCP 对端（`client`、`peer`），指标仍是 `player_tcp_connection_rejected_total{reason="per_ip"}`。

只有 WebSocket 接入读这个头。玩家 TCP 监听仍按 TCP 对端计数，在四层负载均衡后面同样是负载均衡的地址。relay 的 WebSocket 没有这一项，也没有按 IP 的连接限额，它靠令牌、每连接帧率和房间人数上限保护，见 [RELAY](relay.md) 的“限额与缺省值”一节。

### 客户端从哪里拿 WebSocket 地址

客户端在请求里说明要哪种连接方式，登录入口只给那种方式的地址。

[portal 模块](../../modules/portal/README.md)的 `/portal/servers`、`/portal/enter` 和 `/portal/login` 的 `enter` 接受可选的 `transport` 字段：

| 值 | `addr` 的形式 |
| --- | --- |
| `"tcp"`（缺省） | `host:port` |
| `"ws"` | 完整的 `ws://` 或 `wss://` URL。前面有终结 TLS 的负载均衡时是 `wss://负载均衡/路径` |

响应回显 `transport`，清单里每个服带 `transports`。推荐只在支持所请求方式的服里挑。指定的服没有 WebSocket 地址时答 `portal_transport_unavailable`，不回落到 TCP。进服票据与连接方式无关。

WebSocket 地址和 TCP 地址走同一条登记路径：

- account 的区服入口登记 `ServerPresence.WSAddr`，见[服务篇](../services/domain-services.md)的“关键业务边界”一节。
- game 一侧是 login 模块的 `login.presence.ws_addr`。不写、而本进程开着嵌入的 WebSocket 监听时，取 `ws://<login.presence.addr 的主机>:<websocket.addr 的端口><websocket.path>`。主机取给客户端的 advertise 地址，不取监听地址。
- 独立 Gate 部署时，game 看不到 Gate 的 WebSocket 配置，要自己写 `ws_addr`。
- 静态地址写在 account 配置的 `portal.websocket_servers`（服号 → URL）。

地址由 `service/account` 的 `CheckWebSocketAddr` 检查，配置和上报时都会检查：

- scheme 是 `ws` 或 `wss`。
- 有主机，并且浏览器能解析。数字主机按 WHATWG 规则判断，`192.0.2.300`、不带方括号的 IPv6 这类写法会被拒绝。
- 不带用户名、密码和片段。
- 至多 255 字节。

`roost add gate`、`make dev-run` 和 doctor 都不写、也不核对 WebSocket 地址。

### 帧格式与消息边界

客户端每条二进制消息装一个 RS v2 帧（`client/wire`）。

服务端按字节流读。一帧拆成几条消息、几帧合在一条消息里都能读，但浏览器 SDK 应该一帧一条。服务端写出的每一帧恰好是一条二进制消息。

单条消息的上限是一个最大帧（`max_payload_bytes + 16`）。库按流读，事先不知道消息长度：上限之内的字节照常处理，越过上限后下一次读失败，连接以 1009 关闭。超出部分最多先读出 1 个字节。

文本消息让连接以 1003 关闭。

不用 WebSocket ping，因为浏览器不能主动发 ping。保活用 RS 心跳（MsgID=0），和 TCP 相同。

### 读写期限与关闭

出站预算和慢连接断开依赖下面这些行为。

- `SetReadDeadline` / `SetWriteDeadline` 真的生效，到期的读写返回 `errors.Is(err, os.ErrDeadlineExceeded)` 的错误。握手期限、`idle_timeout`、`write_timeout` 和独立 Gate 的单帧发送预算照常起作用。
- 期限在一次读写进行中到期时，coder/websocket 会取消它并关闭整条连接，而 TCP 只打断这一次。这种错误同时包裹 `net.ErrClosed`。`writeFrame` 因此把它当成 `errConnectionBroken` 并关闭连接，结果与 TCP 上写出半帧相同。
- 期限在读写开始前就已过去时，立即拒绝、什么也不做、连接仍可用，和 TCP 相同。
- 换期限立即生效，旧期限不作用于之后的读写，和 TCP 相同。会话每帧写前设期限、写完不清；relay 的 `writeLoop` 每批写前设 `write_timeout`、写完不清。为此 `wsconn.Conn` 只在一次读写进行期间把期限交给库：开始时已过期就直接拒绝，否则设上、读写、再清掉。读写进行中换期限，照常立即作用于这次读写。
- `Close` 立即关闭底层 socket（`CloseNow`），打断阻塞的读写，不做关闭握手、不等对端。所以慢连接断开、顶号和停机不会被一个不读的浏览器拖住。浏览器看到的关闭码是 1006。

### 指标与关闭码

| 指标 | 含义 |
| --- | --- |
| `player_tcp_websocket_rejected_total{reason="origin"}` | Origin 不在白名单，升级被拒（403） |
| `player_tcp_websocket_rejected_total{reason="upgrade"}` | 其他不合法的升级请求 |
| `player_tcp_websocket_forwarded_fallback_total{reason}` | 对端是可信代理却取不出客户端地址，退回对端地址。`reason` 是 `missing`、`invalid` 或 `all_trusted` |
| `player_tcp_connection_rejected_total{reason="per_ip"}` | 按 IP 上限拒绝，TCP 和 WebSocket 共用 |

| 客户端看到的结果 | 原因 |
| --- | --- |
| HTTP 403 | Origin 不在白名单 |
| HTTP 404 | `wsconn.Listen` 起的服务上，路径不是 `Config.Path` |
| HTTP 503 | 监听已经 `Close`，新的升级请求被拒 |
| 关闭码 1003 | 客户端发了文本消息 |
| 关闭码 1009 | 单条消息超过上限 |
| 关闭码 1006 | 服务端关闭会话（不做关闭握手） |

### wsconn 适配器

[`infra/network/wsconn`](../../infra/network/wsconn/wsconn.go) 是 Gate、嵌入 TCP 和 relay 共用的 WebSocket 适配器，底层用 `github.com/coder/websocket`。

| API | 说明 |
| --- | --- |
| `wsconn.Listen(address, Config) (*Listener, error)` | 自己起一个 HTTP 服务，只在 `Config.Path` 上接受升级。精确匹配，别的路径 404 |
| `wsconn.NewListener(Config, addr) (*Listener, error)` | 不监听端口。`*Listener` 本身是 `http.Handler`，挂到调用方已有的 HTTP 服务上，路径由调用方的路由决定 |
| `(*Listener).Accept` | `*Listener` 是 `net.Listener`。`Accept` 交出升级好的 `*wsconn.Conn`（一个 `net.Conn`，内部是 `websocket.NetConn(ctx, conn, websocket.MessageBinary)`） |
| `(*Listener).Close` | 之后 `Accept` 返回包裹 `net.ErrClosed` 的错误，新的升级请求得到 503。已交出的连接由调用方关闭 |
| `(*Conn).RemoteAddr()` | 客户端地址。直连对端是可信代理时，是从 `X-Forwarded-For` 取出的地址（端口为 0）；否则是 TCP 对端 |
| `(*Conn).PeerAddr()` | 总是 TCP 对端 |
| `(*Conn).WriteMessage(parts ...[]byte)` | 把各段拼成恰好一条二进制消息。多段时先复制进一块缓冲，因为 NetConn 没有分段写同一条消息的入口 |

升级好、却在 `HandshakeTimeout` 内没人 `Accept` 的连接会被关闭。

`Config` 的字段：

| 字段 | 说明 |
| --- | --- |
| `Path` | `Listen` 接受升级的路径 |
| `AllowedOrigins` | 允许的浏览器页面来源 |
| `MaxMessageBytes` | 单条消息上限，必须为正 |
| `HandshakeTimeout` | 升级请求的读写期限，也是等 `Accept` 的期限，必须为正 |
| `Rejected` | 升级被拒时的回调，用于计数 |
| `TrustedProxies` | 可信的前置代理，见“七层负载均衡后的客户端地址” |
| `ForwardedFallback` | 可信代理没给出可用的 `X-Forwarded-For`、退回对端地址时的回调 |

### 客户端 SDK

支持玩家 WebSocket 的客户端需满足两层契约：按 WebSocket 的二进制消息收发，还要遵守玩家协议的握手和包序号规则。能连上一个 WebSocket 回显服务，并不代表能作为玩家客户端接入。

| 客户端 | WebSocket 支持 |
| --- | --- |
| Go `client` / Robot | 没有玩家 WebSocket 适配。Robot 的通用 `ws` 拨号器原样编码传入的包，不像 `player-tcp` 那样为玩家认证、通知和请求分配线序号；不能仅把传输类型改成 `ws` 来跑玩家场景。 |
| C# `Roost.Client` | `ConnectionOptions.WebSocketUrl`（`ws://` / `wss://`）走 WebSocket。连接是可替换的 `IGateTransport`，自带 `TcpGateTransport` 和 `WebSocketGateTransport`（`ClientWebSocket`） |
| Unity WebGL | 用浏览器 WebSocket：Unity 包（`client/unity`）的 `BrowserWebSocket` 加 `RoostWebSocket.jslib`，由 `RoostPlatform.Configure` 在 WebGL 播放器里选上。纯 .NET 的 `Roost.Client.dll` 不带这部分 |
| TS `@roost/client/gate` | 浏览器 `WebSocket`，见 [client/ts](../../client/ts/README.md)。地址只认调用方给的完整 `ws://` / `wss://` URL。传输是可替换的 `GateTransport` 接口，缺省 `BrowserWebSocketTransport` |
| C++ `client/cpp` | 没有玩家 WebSocket 适配；玩家 TCP 和 Gate Dual 是另外的入口。 |

C# 客户端不发 `Origin` 头。握手首包（连接代号信封）和心跳（MsgID=0）与 TCP 走同一套代码。

WebGL 上要开 `ConnectionOptions.PumpDriven`。这时超时、心跳和重连只由每帧的 `Pump` 驱动，不 `Pump` 的时间超过 `idle_timeout` 就会被空闲超时断开。

TS 客户端收到文本消息时当作协议错误断开。`Origin` 由浏览器自动带上，页面来源要写进 `allowed_origins`。回调在浏览器事件循环里直接分发，心跳、超时和重连由计时器驱动。

### 运行测试

WebSocket 与 TCP 共用的会话用例在 [tcp_transport_test.go](../../infra/network/gateway/tcp_transport_test.go) 里表驱动，同一组用例在 TCP 和 WebSocket 上各跑一遍。适配器自己的用例在 [wsconn_test.go](../../infra/network/wsconn/wsconn_test.go)：

```sh
GOWORK=off go test -count=1 ./infra/network/wsconn ./infra/network/gateway
```

用真实客户端进程经 WebSocket 连本节的监听（嵌入 TCP 和独立 Gate 各一项）：

```sh
bash scripts/test-client-dotnet.sh   # C#：TestTheCSharpClientWorksOverWebSocket*，需要 .NET 10 SDK
bash scripts/test-client-ts.sh       # TS：TestTheTSClientWorksOverWebSocket*，由 client/ts/test/gate-driver.mjs 驱动，需要 node 和 npm
```

两个脚本缺 dotnet 或 node / npm 时打印 SKIP 并以 0 退出，这不算通过。`test-client-dotnet.sh` 除了 WebSocket 用例还会跑 C# SDK 的其他自测。

## 生成工程与标准 C# 客户端联合链路

生成的 bootstrap 提供启动选项，缺省仍是本地 TCP。独立 Gate 模式下，Game 改用内部 Ingress，复用同一套业务协议注册和 Nest，不会同时注册本地 TCP Mod：

```go
options := gatewiring.DefaultOptions()
// 配置本环境的 namespace、鉴权器与业务就绪条件等，见上文 Gate 契约。
a, err := bootstrap.NewWithOptions(bootstrap.Options{GameIngress: &options})
if err == nil {
    err = a.Execute()
}
```

这个选项不负责启动独立 Gate 服务，也不提供 NATS、单实例身份能力和鉴权配置，这些要另外准备。

`GameIngress.RegisterDiscovery` 为 true 时，生成的 bootstrap 给承载玩家接入的服务换上不自动登记的 etcd Mod（`playerDiscovery`），发现候选只由 Game Ingress 登记。一个 Discovery 只能有一个登记者，两者都登记时进程启动即以 `etcd Discovery: service is already registered` 退出。

启用 `access.player.self_sync` 时，生成器把同一个 SelfSync 接到所选的 Ingress，组同步也共用它。没有这个开关的业务继续显式配置自己的 Sync Manager。

### 用临时 NATS 跑联合测试

```bash
bash scripts/test-gate-client.sh
```

需要 Go、.NET 10 和 nats-server。脚本创建一个只监听 loopback、随机端口的临时 NATS，退出时只关闭自己起的进程。

脚本用 CLI 生成 game-demo，C# 编译这个工程的业务 proto、MessageIds、DAO proto 和 Apply，然后走完整条链路：真实 TCP → Gate → NATS → 生成的 Game Ingress → PB 注册的处理器 → 生成的 Nest Sender → 两个实体的 DAO → strict 本地 WAL → on_change → Gate → C# GameClient。

测试检查这些内容：

- 无效票据被拒。
- Full、AddExp 的 PB 应答和 Delta。
- 服务端取消订阅后的 Remove。
- 手动重连后的 Full 等于已提交的状态。
- 一次事务包含 Player 和 World 两个实体，WAL 只追加一次。

Sync 的兜底间隔是一小时，所以更新不可能靠 20Hz 定时扫描混过去。缺省 TCP 和 Gate 两种启动选项分别测试。生成工程里的 Go 联合测试开了 race。

C# 入口在 `client/dotnet/Roost.Client.Demo`，用 SDK 回调，不另写网络解码器。Remove 的触发方式是：测试宿主收到客户端的观察屏障后调用 `Unsubscribe`，不往生产业务协议里加测试控制消息。因此这个入口依赖测试宿主，不能直接拿去连任意生产地址当通用机器人用。

同一个宿主也能测 native C++：

```bash
ROOST_GATE_CPP=1 ROOST_PROTOBUF_PREFIX=/path/to/protobuf bash scripts/test-gate-client.sh
```

C++ 使用生成的消息类型、通用 DAO 视图库和同样的 AddExp 路由（msgid 由 Go 生成后传入），检查内容与测试桩边界与 C# 相同。需要 CMake 和 C++ 工具链。

这条链路是同机跨语言测试。鉴权器用固定的测试票据和 Principal。业务处理器绑定 AddExp 协议和 Sender，但实体 getter 和投影器由宿主注入内存版本。WAL 是真实文件。

### 接真实账号与存储

```bash
bash scripts/test-gate-real.sh
```

先用隔离的集成环境启动 MongoDB 副本集、Redis 和 NATS，在当前 shell 里 source 这个环境的 `env.sh`。脚本要求设置 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR` 和 `ROOST_DATAENGINE_IT_NATS_URL`，不会启动或停止共享服务。需要 Go 和 .NET SDK。

它沿用上面的生成工程和 C# 客户端，换上真实的账号与存储：

- 用真实的 account Service、Redis Stores 和 NATS MessagePack RPC 完成 Login、CreateRole、SelectRole、ValidateSession，再把拿到的会话票据交给 Gate 和 Game 鉴权。
- 检查错误身份被拒、角色创建幂等、其他账号不能选这个角色。票据经子进程环境传递，不打印到日志。
- 上游身份签发器是每轮随机密钥的测试 HMAC verifier。
- 业务走 AddExp PB、Nest、两个生成的 DAO、strict 文件 WAL 和 on_change。投影用真实的 MongoStore（副本集 majority+journal）。

然后测试恢复：重建 account Service 检查 Redis 会话；关闭并重开 Mongo 客户端、WAL 和投影器，重复投影同一个事务，核对两个实体的数据、版本和 schema 不变；再用生成的 RestorePersisted 从 Mongo 冷水合一个新 DAO。

C++ 链路在同一个环境里这样跑，需要 CMake 和 C++ 工具链：

```bash
ROOST_GATE_REAL=1 ROOST_GATE_CPP=1 ROOST_PROTOBUF_PREFIX=<本机 protobuf 安装目录> \
  go test -count=1 -v -timeout 10m -run '^TestGateGeneratedBusinessConsumer$' ./codegen/internal/roost
```

### Robot 混合诊断

`scripts/perf/gate-mixed.sh` 接了真实的 account、Redis 和 NATS，跑普通 PB 请求、heartbeat、strict WAL/Mongo 和 PB EntitySync 的 Full/Delta/Remove。它测的是单账号共享 World 的热点，不是 MMO 容量工具。参数、失败样本和对照见[性能报告](../performance/README.md)。

1000 玩家、10000 Entity 的 Gate+AOI，1Hz/10Hz，以及少量 Saga 的资源干扰，由已有的 nest-game 和 Saga 基准分别统计。

## 限制

### 部署与绑定

- 生成的 Gate 配置开放地址、命名空间与可选 WebSocket/Dual 段；Dual 会话数与缓存预算可在 `player_access.gate.dual` 配置。原 TCP 和内部接入限额取 `DefaultOptions()`，要改这些限额或提供多套 Gate 接线需手工装配。
- 手工接线时若两端 `GateService` / `GameService` 不一致，启动不会报错，握手将被拒绝且客户端仅看到 EOF；不开 NATS ACL 时，内网链路防误投不防内网进程冒充。
- 跨 Gate 场景下，若旧连接的 Bind 在新绑定确认之后才到达 Game，或任一端握手未携带连接代号，仍按 Bind 完成先后替换（客户端重连一次即恢复）；转发结果返回 `Unknown` 时，扣款、发奖等写请求不可自动重放。

### 出站与 WebSocket

- 独立 Gate 的单向下行不逐包回执：NATS 上丢了末尾几帧时，最迟到下一次续期（默认 5s）再加 `outbound.max_age` 才发现并断开，期间客户端可能停在旧状态。
- Gate 侧自身 `outbound.resident_bytes` 耗尽时会直接关闭连接（不适用 Game 侧“交还重试、不断开”的例外）；嵌入 TCP 的全进程驻留预算无 `max_age` 且无生产 Gauge，监控依赖 `player_tcp_outbound_budget_exhausted_total`，默认 256 MiB 须按业务负载演练验证。
- `websocket.allowed_origins` 为空时拒绝全部带 `Origin` 的浏览器请求（含同源）；未配 `trusted_proxies` 时七层负载均衡后的全部连接按负载均衡单 IP 计限额；仅支持 `X-Forwarded-For`，不支持 `Forwarded`、`X-Real-IP` 及四层 PROXY protocol；进程内不终结 TLS，`wss` 由前置负载均衡负责。
- WebSocket 读写期限在操作进行中到期会关闭整条连接，且服务端主动关闭不做关闭握手，浏览器统一看到关闭码 1006；WebGL 开启 `PumpDriven` 或 TS 页面在后台被冻结超过 `idle_timeout` 时会断线重连。C++ 玩家客户端不支持 WebSocket，使用原 TCP 或独立的 KCP Dual 监听。

### 验证范围

- 生成的独立 Gate 脚本仅演练了单机单 Gate 登录；多 Gate 故障重启、真实跨机集群、SIGKILL / 断电 / Redis 重启、Unity 真机与高并发容量均须按目标部署单独验收。
