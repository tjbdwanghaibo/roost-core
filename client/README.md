# Roost 客户端协议与 C# SDK

这份手册讲游戏客户端怎么连 Roost 服务端：线上的 RS v2 封包、各语言的客户端 SDK、Unity 接入，以及 Lockstep、可编辑地形和开房间的客户端部分。写客户端联网代码、接 Unity 或网页、或者自己实现一套客户端时读它。最短的接入方式见下面的“连接并注册同步视图”。

Roost 客户端和服务端之间用一套自定义协议。协议负责分帧、路由编号和请求关联。业务载荷是什么由包头决定，可以是 PB、Sync 或 Lockstep。

这个目录按语言与用途拆分：

| 路径 | 职责 |
| --- | --- |
| `client/wire` | 公共 Go wire 编解码（RS v2、Auth 信封、Relay 帧） |
| `client/spec` | 跨语言金样（`packets.json`、`relay-packets.json`、`relay-short-v1.json`、地形与岸线金样） |
| `client/dotnet/Roost.Client` | `netstandard2.1` 运行库，TCP / WebSocket 为托管实现，可选 Gate Dual 调用原生插件；含 `GameClient`、`EntityViews`、Lockstep 与 `Terrain/` 可编辑地形客户端 |
| `client/dotnet/Roost.Client.Codecs` | Google.Protobuf 3.31.1 便利重载（与 `Roost.Client` 解耦） |
| `client/dotnet/Roost.Client.Relay` | C# 开房间 SDK（lobby + relay，见 [Roost.Client.Relay/README](dotnet/Roost.Client.Relay/README.md)） |
| `client/dotnet/Roost.Client.Demo` | Gate + 生成 game-demo 的端到端联调示例 |
| `client/dotnet/unity-webgl-smoke` | Unity WebGL 单线程冒烟工程（见 [unity-webgl-smoke/README](dotnet/unity-webgl-smoke/README.md)） |
| `client/unity` | Unity UPM 包源码、主线程 Driver 与 WebGL 桥接（见 [unity/README](unity/README.md)） |
| `client/ts` | 浏览器 TS SDK `@roost/client`（gate / protobuf / relay / web，见 [ts/README](ts/README.md)） |
| `client/relay` | Go 开房间 SDK（见 [relay/README](relay/README.md)） |
| `client/cpp` | C++17 / C ABI 共享网络核心，支持原 TCP 和 Gate Dual（TCP / KCP / Hybrid），含 `unreal/` UE External Module 接线（见 [cpp/README](cpp/README.md)） |
| `client/physics-viewer` | Unity 6 物理房间观察客户端（见 [physics-viewer/README](physics-viewer/README.md)） |

- 可选 [Gate Dual 传输](../docs/networking/gateway-dual-transport.md)：TCP-only、KCP/UDP-only、Hybrid。C# 设 `ConnectionOptions.DualMode` 与 `DualServerPublicKey`，需同版本 native 插件；默认仍是纯托管 TCP。这个入口不拨 [MOBA 的原房间 KCP](../docs/genres/moba.md) 端口。原生 KCP 的确认、重传与分玩法验收见 [KCP 手册](../docs/networking/kcp-native-room-lockstep.md)。
- **玩家换网**：Hybrid 可在 UDP 失效时沿仍可用的 TCP 续传；协商了 RM01 时，换网后也可通过新路径接回原 Gate。恢复成功沿用原请求与视图；原 Gate 重启或会话过期则须重连。C# 宿主可用 `Connection.NotifyNetworkChanged()` 通知路由变化；返回 `true` 表示已受理，不是恢复成功。
- 普通 Relay 房可为频繁的定向小消息选用[短头 v1（SH1）](../docs/networking/relay-routing-modes.md)。Go/C#/TS 都需显式开启，并等同一连接收到 Accept。旧连接、控制和广播仍是 RS v2；这不是玩家 Gate 的协议升级。
- 浏览器网页经 WebSocket 连玩家接入和开房间，见[TS 经 WebSocket 连玩家接入](#ts-经-websocket-连玩家接入网页)。

Lockstep 已经接好：输入、Hash 和 Catchup 命令，C7 v1 广播和 C# 的有序消费，C9 v2 恢复失败通知，CA 01 快照恢复。

## 用 GameClient 接入

新业务用 `GameClient`。已有的低层消费者可以继续用 `TcpSession`。`GameClient` 复用同一套 RS 编解码和 TCP 会话，没有另起网络协议。

Unity 缺省也走托管路线：`GameClient` + `RoostClientDriver`，直接编译服务端导出目录里的 `csharp/`（见下文“前后端公共协议目录”），不需要 C++ 构建环境。原生 `RoostNativeDriver` 是可选路线，见 [Unity 手册](unity/README.md)。

### .NET 选择玩家 Gate 入口

| 要连接的监听 | `ConnectionOptions` 的选择 | 随应用交付 |
| --- | --- | --- |
| 原 TCP / WebSocket | 保持 `DualMode.Disabled`（默认）；填 `Host` / `Port` 或完整 `WebSocketUrl` | 不需要原生插件；Unity WebGL 用浏览器 WebSocket |
| 可选 KCP Hybrid | `Host` / `Port` 指向独立 Gate 的 Dual 监听，设 `DualMode.Hybrid`、`DualServerPublicKey`（部署时固定的 32 字节 X25519 公钥，编码为 64 个十六进制字符） | 同版本 `roost_client` 原生插件；WebGL 不支持 Dual |

Hybrid 平常用 KCP/UDP 收发小消息，UDP 失效时可由备用 TCP 接管；双方协商 RM01 后，还能在换网时接回同一存活会话。`DualMode.Tcp` / `Udp` 只用 Dual 端口的一条链路，没有备用链路。Dual 不能与 `WebSocketUrl`、`TransportFactory` 或 `PumpDriven` 并用。网络变化可调用 `game.Connection.NotifyNetworkChanged()`；返回 true 只表示通知已受理。当前不提供玩家 Gate QUIC。旧 ABI 2 插件可能缺少新增导出，须按目标平台一起更新 SDK 与[原生插件](cpp/README.md#最短用法)。

### 连接并注册同步视图

`Roost.Client` 本体没有第三方依赖。可选的 `Roost.Client.Codecs` 只依赖 Google.Protobuf 3.31.1，为生成的 PB 类型提供便利重载。

DAO 默认按 **PB 字段补丁**同步，持久化仍是 BSON，协议见 [DAO 同步协议](../docs/core/dao-sync-protobuf.md)。

```csharp
using Roost.Client;
using Roost.Client.Codecs;
using Roost.Dao.Sync; // 由 db/dao_sync.proto 生成

var client = new GameClient(new ConnectionOptions {
    Host = host, Port = port, AutoReconnect = false
});
client.Error += ShowNetworkError;
client.Reconnected += result => ShowReconnectResult(result);
client.StateChanged += state => ShowConnectionState(state);
client.Entities.RegisterDao("player", SyncPlayerDao.Parser,
    (patch, previous) => patch.Apply(previous));
client.EntitiesChanged += frame => RefreshVisibleEntities(client.Entities.Current);
await client.Connection.ConnectAsync(GetFreshTicketAsync);
// 引擎主线程每帧：client.Pump(); Unity 也可交给 RoostClientDriver.Attach(client)。
```

首次连接失败时，`ConnectAsync` 抛异常交给业务处理。

### 发请求和订阅推送

业务请求用本项目生成的类型和编号：

```csharp
client.Request(requestId, responseId, request, Reply.Parser, reply => ..., error => ...);
```

推送用 `client.Subscribe(pushId, Push.Parser, push => ...)`。它返回一个 `IDisposable`，页面退出时释放。

无依赖的重载也接受方法组或泛型，可以直接传 `Reply.Parser.ParseFrom`。不要复制服务端的 PB 定义，也不要手写第二份类型。

### 组件

- `Connection`：票据鉴权、默认 15 秒心跳、请求预算和断线状态。自动重连默认关闭，用 `ConnectionOptions.AutoReconnect` 打开。打开后按有界指数退避重连，每次重新取票，每次成功或失败都给出一个 `ReconnectResult`。它不会自动重发业务请求。
- `MaxPendingRequests`：限制普通请求、通知和显式校时探测的在途数。监控心跳另有最多一个内部槽位，业务不能借用，所以业务占满容量时心跳照常进行。心跳和业务共享发送锁与线上序列，发送阻塞或真正无应答由 `HeartbeatTimeout` 兜底。
- `GameClient`：在创建它的线程上调用 `Subscribe`、`Request` 和 `Pump`。PB 解析、推送和完成回调都在 `Pump` 里执行。取消、超时、网络错误和解析错误走失败回调，业务错误码仍由应答 PB 表示。还没被消费的完成回调也占容量，容量满时新请求被同步拒绝。
- `EntityViews`：处理 Full 清场、Delta 的 create/update/remove、对象代际、subject 版本、命名空间和 profile 路由。出现缺口或解析、应用失败时关闭连接，经正常鉴权流程恢复，不会跳过出错的增量。默认容量 10000 个对象。
- `RoostClientDriver`：在 Unity 主线程 `Attach` 之后，每帧先轮询 WebGL 浏览器桥接，再 `Pump`。非 WebGL 平台上轮询什么也不做。销毁时 `Dispose`。WebGL 上的连接选项经 `RoostPlatform.Configure` 设置，见下文“C# 经 WebSocket 连玩家接入”。它和低层 `RoostConnection` 属于不同层级，同一条连接只选一个消费者。
- `RoostSceneTime`：场景时间域 `SceneTimeDomain` 的 Unity 适配。业务把场景同步下来的锚点和倍率交给 `Apply`，再设 `ServerBusinessNanos`，即估计的服务端业务时间：校时探针拿到的服务端 UTC 加上 servertime 下发的逻辑偏移。之后每帧读 `NowNanos` 和 `DeltaSeconds`。它们在 2 倍速副本里是业务时间的 2 倍，时停时为 0，并且单调不减。

完整可编译的用法在 `client/dotnet/Roost.Client.Tests/GameClientTests.cs`。其中真实的 TCP 对端收发官方生成的 `StringValue` PB。

### 校时、插值和诊断

校时、表现插值、输入预测和阶段诊断见[网络体验接入](../docs/networking/network-experience.md)。这些能力要业务显式打开。打开后 EntitySync 仍然立即应用权威增量。

```csharp
var clock = new NetworkClock();
// client 是已连接的 GameClient；在创建它的线程调用，并持续 Pump。
client.ProbeClock(sample => clock.Observe(sample), error => Console.WriteLine(error));
// 换服/重连先 clock.Reset()。只在 clock.Ready 后使用 clock.Now(ClockSample.LocalNow)。
client.Entities.Trace = new ClientTrace(1024);
```

### 响应 EntitySync 变化

`EntityChanged` 在 `Pump` 线程上逐个通知同步组件的视图变化。整帧的解码、版本校验和视图更新全部成功后才发通知，这时 `Entities.Current` 已经是整帧应用后的状态。重复帧和过期帧不通知，失败的帧不会发出部分通知。

```csharp
client.EntityChanged += change => {
    var identity = change.Identity;
    switch (change.Kind) {
        case EntityChangeKind.Full:
            // 初次出现或重新提供完整视图。Current.Value 是解析后的 PB 状态。
            ShowOrReplace(identity.Update.SubjectId, change.Current!.Value);
            break;
        case EntityChangeKind.Delta:
            // Previous/Current 是前后完整状态；字段补丁在 Current.Update.Payload。
            Refresh(identity.Update.SubjectId, change.Previous!.Value, change.Current!.Value);
            break;
        case EntityChangeKind.Remove:
            Hide(identity.Update.SubjectId, identity.ComponentType);
            break;
    }
};
client.EntitiesReset += () => ClearVisibleEntities();
```

`ShowOrReplace`、`Refresh`、`Hide` 和 `ClearVisibleEntities` 是业务自己的 UI 方法。

视图的身份除了 SubjectId，还有 Namespace、Profile、ObjectId、Generation 和 ComponentType。有多种视图时，不要只按 SubjectId 把它们混在一起。

各类通知的含义：

- `Full` 和 `Delta` 指的是 **SubjectUpdate** 的载荷类型，和外层 frame 的类型无关。外层是 Delta 的帧里也可能新建对象并带着 Full。
- `Remove` 的 `Current` 为 null，`Previous` 保留旧视图。`RemovalReason` 是 `Server` 或 `SnapshotReplacement`：前者表示对象或组件被移除，后者表示恢复时的全量里不再包含这个旧视图或旧代际。`Remove` 只表示客户端不再看得到它，服务器上的业务实体不一定被销毁了。
- `EntitiesReset` 表示因连接切换、断线或同步错误而清场，只在确实清掉了视图时通知。它不会被伪装成服务器发来的 Remove。`Dispose` 静默清理，不发这个通知。
- `EntitiesChanged` 仍按整帧通知，在逐视图通知之后执行，空帧也会收到。按需要选一种粒度，避免重复刷新。
- 业务回调抛出的异常交给 `Error`。它不会破坏已确认的同步基线，也不会挡住其他订阅者。`Error` 自己抛的异常会被隔离。协议错误或解码错误仍然会断开流并清场。
- 回调里只读前后视图。不要直接修改 PB 对象，也不要在通知期间调用 `Entities.Reset` 或 `Entities.Receive`。连接生命周期由 `GameClient` 管理。

## 包头：RS v2

包头固定 16 字节，整数都是大端。`payload_length` 只算载荷，不含包头。

| 偏移 | 大小 | 字段 | 语义 |
| --- | ---: | --- | --- |
| 0 | 2 | magic | ASCII `RS` |
| 2 | 1 | version | `2`，旧版本直接拒绝 |
| 3 | 1 | flags | bit0=服务器推送，bits1..2=载荷类型 |
| 4 | 4 | message_id | 业务路由编号，0仅用于鉴权控制 |
| 8 | 4 | sequence | 请求关联；请求与服务器推送各有独立序列 |
| 12 | 4 | payload_length | 在分配内存前检查配置上限 |
| 16 | N | payload | 业务载荷或鉴权票据 |

| 类型字段 `(flags >> 1) & 3` | 类型 | 当前行为 |
| ---: | --- | --- |
| 0 | PB | 普通请求/响应、PB推送 |
| 1 | Sync | 原始Sync frame推送，直接解码，无PB bytes外壳 |
| 2 | Lockstep | 显式注册的输入/Hash/Catchup Notify；广播/历史页推送 |
| 3 | 保留 | 拒绝 |

flags 的 bits3..7 必须为 0。常见取值：

| 帧 | flags |
| --- | ---: |
| PB 请求/响应 | 0 |
| PB 推送 | 1 |
| Sync 推送 | 3 |
| Lockstep 上行 Notify | 4 |
| Lockstep 下行 push | 5 |

载荷类型决定用哪个解码器，`message_id` 决定走哪条业务路由，两者分开判断。不要只看 seq 或编号去猜类型。

ID=0 的控制帧 flags 必须为 0。首包的 payload 是票据原始的 UTF-8 字节，或者下面的连接代号信封。鉴权成功的 ACK 用相同的 seq，payload 为空。控制帧不经过 PB 解码。

### 经 WebSocket 传帧

玩家接入或 relay 开了 WebSocket 监听时，浏览器可以经 WebSocket 连接。每条二进制消息装一个 RS v2 帧，服务端发来的每条消息也恰好是一帧。握手、票据和心跳都和 TCP 一样，服务端说明见 [Gateway 手册](../docs/networking/gateway.md)的“WebSocket 接入”一节。

C# `Roost.Client` 用 `ConnectionOptions.WebSocketUrl` 连 WebSocket，见下文[C# 经 WebSocket 连玩家接入](#c-经-websocket-连玩家接入含-unity-webgl)。

### 序列号和请求类型

正式生成的 player TCP 要求客户端首包和之后每个包的 seq 都非零，并且在单个连接上按线上发送顺序递增，允许 uint32 回绕。C# 在发送锁内分配 seq。

服务器推送的 seq 属于另一个独立空间。即使和某个请求的 seq 相同，也不能拿它去匹配待应答的请求。

正式 TCP 接收 PB 业务请求和显式注册的 Lockstep Notify。客户端发来的 Sync 请求在 Dispatch 前就被拒绝。载荷类型不符的帧在 decoder 和 handler 之前被拒绝。各种载荷类型共用同一个 `message_id` 注册表。

原始 Sync 推送的载荷是帧协议 2 和 subject 信封 v3，格式见 [EntitySync 手册](../docs/core/entity-sync.md)的线格式一节。外层包头不受影响。

### 在各语言里解码

Go 的封包实现是 `client/wire`。robot 的 TCP 和 WebSocket，以及正式生成的 player TCP、探针和 loadtest 都用它。

Go 客户端解码 Entity Sync 自身视图（`access.player.self_sync`）的写法见 `wiring/selfsync/example_client_test.go`，它随测试一起运行。要点是每个连接一个 `entitysync.Decoder`：增量信封的身份从基线继承，所以必须按连接有状态地解码。取出载荷后交给 DAO 的 `ApplySync`。

C# 用 `SubjectUpdate.Decode(data, baseline)` 或 `EntityViews`。C++ 用 `roost::sync_receiver`。

## 鉴权首包的连接代号

同一个 SessionID 的两条连接可能落在不同的 Gate 上。典型情形是客户端放弃了一次握手，立即连到另一个 Gate 重连。首包 payload 可以写成带**连接代号**的信封，让服务端认出那个迟到完成的旧握手。服务端的处理规则见 [Gateway 手册](../docs/networking/gateway.md)“绑定与请求结果”一节里的“连接代号”。

| 偏移 | 大小 | 字段 | 语义 |
| --- | ---: | --- | --- |
| 0 | 1 | marker | `0x00` |
| 1 | 1 | tag | ASCII `G` |
| 2 | 8 | generation | 连接代号，uint64大端，非0 |
| 10 | N | ticket | 票据原文，非空 |

### 带与不带信封

- 不带代号时，payload 就是票据原文。跨 Gate 时后完成的握手胜出。
- 因此票据原文不能以 `0x00` 开头。以 `0x00` 开头却不是完整信封的首包按坏帧拒绝，包括 tag 不是 `G`、代号为 0、没有票据三种情况。
- 服务端在鉴权前剥掉信封，业务 authenticator 只看到票据原文。

### 生成代号

- **每次连接都取一个新代号，重连也一样。** 同一客户端越晚发起的连接，代号越大。
- **客户端重启之后，代号仍要比重启前大。** 推荐用 `max(上一个 + 1, 当前UTC Unix纳秒)`，上一个只存在内存里。这样进程内严格递增，不受时钟回拨影响；重启后从当时的时钟起算，自然大于旧进程发过的代号。
- 不要用从 1 开始的纯内存计数器，否则重启后的新连接会输给旧连接。
- 时钟精度只有毫秒的平台，用 `Unix毫秒 × 1000000`。
- 如果时钟在重启前后被往回拨，新连接的代号可能偏小。后果只是和旧进程仍在途的握手重叠时被拒一次，重连就恢复。服务端只在重叠的握手之间比较代号，一个异常大的代号挡不住之后的正常重连。

### 各运行库的实现

| 运行库 | 怎么写入信封 |
| --- | --- |
| Go | `wire.EncodeAuth(ticket, generation)`。robot 的 `transport.AuthPacket(token)` 每次调用自动取 `transport.NextConnectionGeneration()` |
| C#（`client/dotnet`） | `TcpSession.ConnectAsync` 每次连接取 `AuthPayload.NextConnectionGeneration()` 写成信封 |
| C++（`client/cpp`） | `roost_connect` 每次连接取进程内的新代号写成信封 |

C# 运行库的细节：

- 信封和传输无关。经 TCP、WebSocket 或自定义 `IGateTransport` 连接时都会写，它就是第一帧的载荷，传输层不看帧的内容。
- `Connection` 和 `GameClient` 的首次连接与自动重连，以及 Unity 托管适配 `RoostConnection` 和 `RoostClientDriver`，都经过 `TcpSession.ConnectAsync`。调用方 API 不需要改，也没有新的配置项。
- 代号在发起连接时取，进程内所有连接共用一个递增序列。
- `AuthPayload.Encode` 和 `AuthPayload.Decode` 是公开的，自建工具可以用它们核对字节。
- 票据上限是 8182 字节。服务端首包上限 `MaxHandshakeBytes` 缺省 8 KiB，其中 10 字节给了信封。
- 以 `0x00` 开头的票据在连接前抛 `ArgumentException`。

C++ 运行库的细节：

- 进程里所有 `roost_client` 共用一个递增序列。
- 原 TCP 的 `roost_connect` 和 KCP Dual 的 `roost_connect_dual` 使用同一套 native 认证信封逻辑。C++、Unity 原生路线与 C ABI 宿主重新拨号时都取新代号；Hybrid 会话内的接管并不是重新登录。
- C ABI 的 `roost_abi_version()` 是 2。信封由原生库写入，宿主不需要重复包裹票据；使用新增的 Dual/换网入口时须配套更新原生库和绑定。
- 票据为空或以 `0x00` 开头时原样发出，由服务端拒绝，返回 `CLOSED`。
- 这里的连接代号和事件里按 `roost_client` 计数的连接 `generation` 是两回事。

Unity 有两条路线，都已经带上代号：

- 缺省的托管路线：`GameClient` + `RoostClientDriver`，普通 TCP 或 WebSocket 不用插件；非 WebGL 也可使用配套原生插件连可选的 KCP Dual 端口。
- 可选的原生路线：`RoostNativeDriver` + `NativeGameClient`，用 C++ 核心连原 TCP 或 KCP Dual，不支持 WebSocket。

改了运行库要重新执行 `scripts/client/build-unity.py` 打包，新的 `Roost.Client.dll` 才会生效，原生路线还要带上新的 native 插件。Unreal 用同一个 C++ 库。

### 跨语言金样

`client/spec/packets.json` 里的 `auth_generation` 是信封的金样：票据是 `ticket`，代号最高位为 1，用来检验是否按无符号 64 位大端写出。Go（`TestClientProtocolGolden*`）、C#（`Roost.Client.Tests`）和 C++（`native_client`）都用同一票据和代号编码，并和金样逐字节比对。

### 与不带代号的客户端混用

只要同一会话的两次握手里有一次没带代号，服务端就退回“后完成者胜出”的规则。

不使用这三套运行库的自建客户端，要自己按上面的布局和生成规则实现。自建的接入服务如果直接把首包载荷当票据读，要先拆信封：Go 用 `wire.DecodeAuth`，C# 用 `AuthPayload.Decode`。

## 服务端与代码生成

### 升级已有工程

已有工程升级 core 之后，执行 `roost project sync` 重新生成托管的 player TCP 和探针。

RS v2 和 RS v1、旧的 12 字节 robot 帧都不兼容，所有客户端要一起升级，只改版本字节是不够的。

`robot/transport.EncodePackets` 返回 `([]byte, error)`，调用方要处理非法 flags 和超限错误。

### 推送 PB 和 Sync

PB 推送仍走 `PushPlayer` / `PushSession`，由生成的 ProtocolRegistry encoder 编码。

Sync 推送用显式的 `PushSyncPlayer(ctx, playerID, msgID, frameBytes)` 或 `PushSyncSession`，不经过 PB encoder。业务自己的 PB 推送不会自动变成 Sync。

demo 的 `sceneLane` 发的是原始 Sync。`EntitySyncPush` 结构还留着，只作为协议编号和生成 schema 的产物，正式的 scene 路径不再序列化它。

### 前后端公共协议目录（client_export）

客户端（Unity 或网页）和服务端放在两个仓库时，客户端不引用服务端的路径，而是同步服务端导出的 C# 或 TS 代码。

在服务端的 `roost.yaml` 里声明。这个功能默认不开，没声明的工程生成结果不变：

```yaml
client_export:
  dir: shared/protocol        # 相对工程根，缺省 shared/protocol，产物提交进仓库
  languages: [csharp, ts]     # 可写 csharp、ts 或两者
  protoc: tools/protoc-31.1/bin/protoc   # 可选，写在顶层；写成 csharp.protoc 会报错
  csharp:
    namespace: Game.Protocol  # 可选
  ts:
    protoc_gen_es: web/node_modules/.bin/protoc-gen-es   # 可选，否则 ROOST_PROTOC_GEN_ES、PATH
```

之后每次 `roost generate` 都整份写出这个目录。同样的输入，输出逐字节相同。

| 文件 | 生成方式 | 何时生成 |
| --- | --- | --- |
| `proto/protocol.proto`、`proto/dao_sync.proto` | 副本 | 总是 |
| `csharp/Protocol.cs`、`csharp/DaoSync.cs` | protoc | 声明 `csharp` |
| `csharp/DaoSyncApply.cs`、`csharp/MessageIds.cs`、`csharp/ErrorCodes.cs` | Go，不依赖 protoc | 声明 `csharp` |
| `ts/protocol_pb.ts`、`ts/dao_sync_pb.ts` | protoc + protoc-gen-es，64 位整数是 bigint | 声明 `ts` |
| `ts/message_ids.ts`、`ts/error_codes.ts` | Go | 声明 `ts` |
| `manifest.json` | Go | 总是 |

`manifest.json` 记录 core、生成器、protoc、Google.Protobuf、protoc-gen-es 和 protobuf-es 的版本，`protocol/def` 和同步字段的哈希，每个导出文件的哈希，以及消息号和错误码清单。

两种检查：

- `roost generate --check` 覆盖这个目录。
- `roost project doctor` 的 `client-export:fresh` 不跑 protoc，只核对目录是否落后于 `protocol/def`、同步字段和错误码。

#### 工具版本

导出 C# 或 TS 都要求 `protoc --version` 和 `Roost.Client.Codecs` 锁定的 Google.Protobuf 同版本：3.31.1 对应 protoc 31.1。版本不对或找不到时，`roost generate` 报错，并写明需要的版本和下载地址。生成器不会替你下载 protoc。

protoc 的查找顺序：

1. `client_export.protoc`，相对路径按工程根解析。
2. 环境变量 `ROOST_PROTOC`。
3. PATH。

声明了 `ts` 时，protoc-gen-es 的版本必须等于 TS SDK 锁定的 `@bufbuild/protobuf`（2.17.0），在跑任何生成器之前核对。查找顺序是 `client_export.ts.protoc_gen_es`、`ROOST_PROTOC_GEN_ES`、PATH。它是 npm 包 `@bufbuild/protoc-gen-es`，需要 node 22 以上，所以声明 `ts` 的服务端开发机要装 node。

#### 命名空间

| 内容 | 缺省命名空间 | 配了 `csharp.namespace` 时 |
| --- | --- | --- |
| 协议 | `Roost.Protocol` | `<namespace>` |
| DAO 同步 | `Roost.Dao.Sync` | `<namespace>.DaoSync` |
| 消息号、错误码 | `Roost.Generated`（与 `-csharp` 相同） | `<namespace>` |

#### 错误码

`ErrorCodes.cs` 列出工程里全部 `errcode.Define`。名字转成 PascalCase 常量，说明写在 summary 里。另有按码查名字和说明的 `ErrorCodes.Name(code)` 与 `ErrorCodes.Message(code)`。框架段（1–999）的码不在其中。

常量名如果撞上类里已有的名字，会加后缀 `_`，比如 `name` 变成 `Name_`。会撞的名字有：类名 `ErrorCodes`，方法 `Name` 和 `Message`，以及从 object 继承的 `Equals`、`GetHashCode`、`ToString`、`GetType`、`ReferenceEquals`、`MemberwiseClone`。

#### 同步到客户端仓库

```sh
roost client sync --from <服务端工程> [--lang csharp|ts] [--to <客户端目录>] [--config-code-to <代码目录> --config-data-to <数据目录>] [--dry-run]
```

| 参数 | 含义 |
| --- | --- |
| `--from` | 服务端工程根，也就是带 `client_export` 的 `roost.yaml` 所在目录（必填） |
| `--to` | 接收协议导出文件和 `manifest.json` 的客户端目录 |
| `--lang` | `csharp` 或 `ts`。服务端只声明一种语言时可以省略，两种都声明时必须写 |
| `--config-code-to` | 接收配置表 C# 读取代码和 `config-manifest.json` 的目录（`client_export.config`）；必须与 `--config-data-to` 成对提供 |
| `--config-data-to` | 接收配置表 JSON 数据文件的目录（`client_export.config`）；必须与 `--config-code-to` 成对提供 |
| `--dry-run` | 只报告会发生什么，不写文件 |

`--to` 与 `--config-code-to`/`--config-data-to` 至少提供一组，也可以同时提供。配置表目前只导出 C# 读取代码，因此 `--lang ts` 不能与 `--config-code-to`/`--config-data-to` 同时使用。

这条命令做的事：

1. 先核对服务端导出目录的哈希。
2. 协议部分把 `csharp/` 或 `ts/` 平铺拷进 `--to`，另存一份 `manifest.json`；配置部分把 `csharp/` 和 `data/` 分别拷进 `--config-code-to` 与 `--config-data-to`，并在代码目录另存 `config-manifest.json`。
3. 对比上次同步的清单，报告新增、变化和删除的消息号、错误码或配置表与数据版本。
4. 删掉上次同步写过、这次没有的文件。

目录里的同名文件如果不是上次同步写的，命令拒绝覆盖。`--lang ts` 的报告会提示客户端工程装同版本的 `@bufbuild/protobuf`。命令不生成 Unity 的 `.meta`，Unity 导入时会自己生成。

#### 编译导出的代码

- 导出的 `csharp/` 放进 netstandard2.1 工程，和 `Roost.Client`、`Roost.Client.Codecs`（Google.Protobuf 3.31.1）一起编译。
- 导出的 `ts/` 放进网页工程，和 `@roost/client`、`@bufbuild/protobuf@2.17.0` 一起编译。

### 不用导出目录时单独生成消息号

新工程请用上面的导出目录。这条路径没有版本和哈希核对。

路径要显式指定，现有的默认产物不变。把 `<core-version>` 换成选定的版本：

```sh
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/protocol@<core-version> \
  -def ./protocol/def -csharp ./client/generated/MessageIds.cs
protoc -I ./protocol/proto --csharp_out=./client/generated ./protocol/proto/protocol.proto
```

- `-csharp` 输出 `Roost.Generated.MessageIds`。请求和应答的编号与 Go 绑定一致，目前两者同 ID。推送另外列出。
- PB 的 C# 类型由这份 proto 和 Google.Protobuf 运行库生成，protoc 必须和 Google.Protobuf 同版本。本库自身不依赖 Google.Protobuf。
- 生成器拒绝覆盖手写的 C# 文件，加 `-force` 也一样。定义为空时，只退役带生成标记的文件。

## C# TCP 使用

### 构建和打包

```sh
dotnet build client/dotnet/Roost.Client/Roost.Client.csproj -c Release
dotnet pack client/dotnet/Roost.Client/Roost.Client.csproj -c Release
```

运行库只依赖标准库。它用显式票据鉴权，有请求超时，待请求和推送队列都有上限。

### 用 TcpSession 收发

下面的 PB 字节对应 `int64 field1=42`。实际业务用生成 PB 类型的 `ToByteArray()` 和 `Parser.ParseFrom(...)` 替换：

```csharp
using var session = await Roost.Client.TcpSession.ConnectAsync(
    "127.0.0.1", 7000, shortLivedTicket, TimeSpan.FromSeconds(5));
var response = await session.RequestAsync(10001, 10001,
    new byte[] { 0x08, 0x2a }, TimeSpan.FromSeconds(5));

// 与连接同生命周期保存，不能每个包都new；主线程每帧有界消费。
var syncReceiver = new Roost.Client.SyncReceiver();
if (session.TryDequeuePush(out var push))
{
    if (push.Kind == Roost.Client.PayloadKind.Sync)
    {
        syncReceiver.Receive(push.Payload.Span, frame =>
        {
            // Full先清空旧流的对象/引用，再应用create；后续Delta继续补齐可见对象。
            // Component.Data由对应namespace/profile/encoding的业务packer解码。
            // 必须在回调内完成应用，失败抛异常；不要只入队就返回成功。
        });
    }
    else if (push.Kind == Roost.Client.PayloadKind.Protobuf)
    {
        // 根据push.MessageId调用该消息的生成PB Parser。
    }
}
```

### 容量和超时

| 项 | 默认值 |
| --- | ---: |
| 单包上限 | 1 MiB |
| 在途请求，包括正在等发送锁的 | 64 |
| 待消费推送 | 256 |

按业务容量调大或调小。注意队列计数乘以单包上限就是可能占用的内存。

超时必须为正，并且不超过 `int.MaxValue` 毫秒。超时和取消的行为：

- 等发送锁时取消，不会关闭健康的连接。
- 写的过程中取消或失败，可能留下半个包，连接会被关闭。
- 发送成功之后超时，只是停止等待。服务器上的业务可能已经执行了，不会自动重放。
- 晚到的应答被丢弃。没注册的推送保留原始字节。

`NotifyAsync` 发送不需要应答的 PB 或 Lockstep 消息，和 `RequestAsync` 共用容量、发送锁和序列。它完成只表示字节已经写出，服务器上的业务可能还没执行，也可能失败。

### 连接关闭

推送队列满时，连接被关闭，所有等待者失败，已经没法继续用的增量被清空。不会静默丢掉一个 delta 再接着应用后面的。

`Completion` 表示接收循环结束，关闭原因从 `CloseReason` 读。直接用 `TcpSession` 时，关闭后要创建新实例。

上层的 `Connection` 提供心跳、可选的自动重连和重新取票。`GameClient` 和 `EntityViews` 管理连接代际和对象视图。业务订阅能否恢复，还取决于服务端的登录和进房流程。

### 处理 Sync 推送

`SyncFrame.Decode` 和 `SubjectUpdate.Decode` 解码现有的 Go 格式，校验长度、操作和身份。`SubjectId` 是 `long`，StreamId、版本和掩码是 `ulong`，不要转成 float 或 double。

底层 `SyncReceiver` 按单连接、单流核对 epoch、tick、baseTick 和 schema：

- 首帧必须是 Full。
- 重复帧和旧代际的帧不再应用。
- 出现缺口或业务回调失败后，拒绝后续增量。
- 只有成功应用才推进基线。

它的内存状态大小固定，不缓存历史帧，也不缓存业务实体。Go 里对应的是 `framework/sync/frame` 的 `Receiver`。同一连接要串行消费。

直接用底层 Receiver 时，组件状态由业务自己维护。上层 `EntityViews` 会校验 generation 和 subject 版本，按注册的 codec 应用数据。它不提供预测回滚，也不会自动解析任意 packer 的数据。

### 从缺口中恢复

捕获到缺口或应用错误后：

1. 关闭旧的 `TcpSession`。
2. 清理业务状态。
3. 经正常的票据鉴权重连，恢复订阅。
4. 在新连接上重新创建接收器或调用 Reset。不要把旧连接排队的包送给新基线。

已有鉴权控制链的业务，也可以调用服务端 `entitysync.Manager` 的 `HoldSession` / `ReadySession` 拿到新 epoch。本库没有让客户端随时请求全量的公开协议。

Full 可能只是恢复的第一包，后续连续的 Delta 和 create 会补齐其余对象。不要等一个包含全部可见对象的 Full。

Unity 的 `RoostConnection` 已经接上缺口关闭和 `Disconnected` 通知。`Attach` 之前必须先装好 `PacketReceived`。Sync 回调抛异常时连接会关闭，不会只打印日志后继续应用增量。

### GameClient 回调与销毁边界

构造、订阅、`Request`、`Pump` 和 `Dispose` 都在同一个消费线程上调用。

回调里可以 `Dispose` 客户端：

- 已经进入的回调正常返回。
- 当前事件剩下的订阅者，以及这次 `Pump` 后面的业务通知，立即停止。
- 已排队的完成项被清空，在途请求的结果不再投递。
- `Dispose` 不会撤销服务端已经执行的业务。
- 业务解析器返回或抛错之后，也会重新检查是否已销毁。已销毁就不再通知成功、失败或 `Error` 观察者。

所有业务多播通知都逐个订阅者派发，每次调用前检查生命周期。单个观察者抛出的异常交给 `Error`，不会挡住其他观察者，除非客户端已经销毁。`ResetEntities`、业务解析器这类会调用外部代码的地方也是生命周期边界，返回之后不再继续处理已销毁的客户端。

修改 SDK 时，新增事件要复用 `Notify` 逐个派发，不要一次 `Invoke` 整个多播委托。这是 SDK 的实现规则，`GameClient` 仍然只在一个消费线程上使用。

SDK 自测命令见下文“本地验证与金样”。

## C# 经 WebSocket 连玩家接入（含 Unity WebGL）

C# `Roost.Client` 可以经 WebSocket 连玩家接入，Unity WebGL 游戏靠它联机。浏览器网页用 TS 的 `@roost/client/gate`，见[下一节](#ts-经-websocket-连玩家接入网页)。C++ 客户端支持原 TCP 和 Gate Dual，不支持 WebSocket。

WebSocket 只是接入层。握手首包、连接代号、路由、请求关联、推送和心跳都和 TCP 共用同一套代码。心跳仍是 MsgID=0 的帧，不用 WebSocket ping。

### 打开服务端的 WebSocket 监听

服务端先声明 WebSocket 传输，再写监听地址：

```sh
roost add transport websocket
```

然后在配置里写 `player_access.tcp.websocket.addr`（独立 Gate 写 `player_access.gate.websocket.addr`），约定端口是 7080。浏览器页面的来源要写进 `allowed_origins`。各键的含义和缺省值见 [GATEWAY](../docs/networking/gateway.md) 的“WebSocket 接入”一节。

### 用 WebSocket 连接

在 `ConnectionOptions` 里设 `WebSocketUrl`，其余用法和 TCP 相同：

```csharp
var client = new GameClient(new ConnectionOptions {
    WebSocketUrl = "wss://game.example.com/ws", AutoReconnect = true,
});
await client.Connection.ConnectAsync(GetFreshTicketAsync);   // 与 TCP 相同的票据与重连
```

| 选项或成员 | 说明 |
| --- | --- |
| `ConnectionOptions.WebSocketUrl` | 完整的 `ws://` 或 `wss://` 地址，通常由 portal 的进服应答给出，见“拿到 WebSocket 地址”。路径要和服务端的 `websocket.path` 一致，缺省 `/ws`。设了它就走 WebSocket，`Host` 和 `Port` 不再使用 |
| `ConnectionOptions.TransportFactory` | 每次连接和每次重连各调用一次，返回一个新传输。为 null 时按 `WebSocketUrl` 选自带的传输 |
| `ConnectionOptions.PumpDriven` | 单线程调度，WebGL 必须打开，见“在 Unity WebGL 上运行” |
| `Connection.HeartbeatRoundTrips` | 收到应答的心跳次数，用于诊断 |
| `TcpSession.ConnectAsync(transport, address, ticket, timeout)` | 低层用户直接用某个传输建会话 |

### 替换传输

连接被抽象成可替换的传输 `IGateTransport`（`client/dotnet/Roost.Client/GateTransport.cs`），形状和开房间 SDK 的 `IRelayTransport` 一样：

| 方法 | 约定 |
| --- | --- |
| `ConnectAsync(address)` | 一个实例只连一次。重连时 SDK 向工厂要新实例 |
| `SendAsync(frame)` | 发一整帧。SDK 串行调用，不会并发 |
| `ReceiveAsync` | 交出收到的字节，返回 0 表示关闭。不要求和帧对齐：SDK 按包头拼帧，一条消息里几帧、一帧拆成几条消息都可以 |
| `Dispose` | 立即关闭 |

SDK 自带两种传输：

- `TcpGateTransport`：缺省传输。
- `WebSocketGateTransport`：基于 `System.Net.WebSockets.ClientWebSocket`，给编辑器、桌面和纯 C# 程序用。每帧一条二进制消息。收到文本消息按协议错误断开。它不发 `Origin` 头。

### 在 Unity WebGL 上运行

浏览器里没有套接字。线程池、计时器和 `ConfigureAwait(false)` 之后的续行也不会运行。所以 WebGL 上有两样东西要换。Unity 包（`client/unity`，见 [unity/README](unity/README.md)）的 `RoostPlatform.Configure` 会在 WebGL 上替你换好，在其他平台上原样返回选项，行为不变。

第一样是调度，要设 `ConnectionOptions.PumpDriven = true`。它缺省是 false，语义和开房间 SDK 的 `RelayClientOptions.PumpDriven` 相同。打开后 SDK 不用线程池和计时器：

- 所有等待都回到调用者的上下文。
- 连接、请求和心跳的超时，心跳间隔，重连退避，都登记成由 `Pump` 按单调时钟触发的计时。
- `GameClient.Pump` 开头会调 `Connection.Pump`，这部分不计入 budget。
- 到期项会投到主线程的 `SynchronizationContext` 再执行，不在 `Pump` 里同步跑，所以比到期时刻晚大约一帧。

打开 `PumpDriven` 后有几条要求：

- `ConnectAsync` 和 `Pump` 要在有 `SynchronizationContext` 的线程上调用，也就是 Unity 主线程。否则 `ConnectAsync` 抛 `InvalidOperationException`。
- 传输的 `ConnectAsync` 和 `ReceiveAsync` 要在同一线程上完成。
- 传输的 `SendAsync` 要同步完成。Unity 的 Mono 运行库里，发送锁的异步等待要用线程池，WebGL 上不会运行。

第二样是传输，要换成浏览器 WebSocket 实现的 `IGateTransport`。Unity 包里有两部分：

- `Runtime/BrowserWebSocket.cs`：C# 一侧。同一个类也是开房间 SDK 的 `IRelayTransport`。
- `Runtime/WebGL/RoostWebSocket.jslib`：JS 一侧。收到的二进制消息排成字节队列，由 C# 每帧轮询，不从 JS 回调 C#。

`Roost.Client.dll` 本身不依赖 Unity，不带这两部分。用 `scripts/client/build-unity.py` 打的游戏包里已经有它们，包括 `--managed-only` 打的包，不用再拷代码。

所有平台用同一份代码：

```csharp
// 主线程（MonoBehaviour.Start），所有平台同一份代码：WebGL 上 Configure 设 PumpDriven = true、TransportFactory = 浏览器桥接
var client = new GameClient(RoostPlatform.Configure(new ConnectionOptions {
    WebSocketUrl = "wss://game.example.com/ws", AutoReconnect = true,
}));
// 注册 Subscribe / EntityViews 等回调之后：
driver.Attach(client);   // RoostClientDriver：每帧先轮询浏览器桥接（RoostPlatform.Poll；其他平台什么也不做），再 Pump
await client.Connection.ConnectAsync(GetFreshTicketAsync);
```

WebGL 上没设 `WebSocketUrl` 时，`Configure` 抛 `ArgumentException`，因为浏览器里没有 TCP。不用 `RoostClientDriver`、自己每帧调 `client.Pump()` 的，要在它之前调 `RoostPlatform.Poll()`。

### 拿到 WebSocket 地址

登录时，在 portal 的进服请求里带 `"transport":"ws"`。进服请求指 `/portal/enter`，或 `/portal/login` 里的 `enter`。portal 会返回这种接入方式的完整地址 `ws(s)://host:port/path`，把它原样填进 `WebSocketUrl`。不带 `transport` 时返回 TCP 地址。

SDK 只认调用方给的完整 URL，不会从 TCP 地址推出 WebSocket 地址。

WebGL 上不能用 `HttpClient`。登录请求要用 `UnityWebRequest`，续行放在主线程。Unity 包的 `UnityWebRequestLobbyHttp` 就是这样写的，可以照着写。

### 保持 Pump

加载场景卡住主线程，或者切到后台时浏览器停了 Unity 的循环，`Pump` 就不会被调用。这期间 SDK 不发心跳、不判超时、不重连，请求超时也只在 `Pump` 时检查。

服务端在 `idle_timeout`（缺省 90s）内收不到任何帧，就会断开连接。恢复 `Pump` 后，SDK 按 `AutoReconnect` 重连：取新票据，拿到新的连接代号，`EntitiesReset` 之后重新收 Full。

### 运行测试

```sh
bash scripts/test-client-dotnet.sh                            # C# SDK 自测，以及 C# 进程经 WebSocket 连真实 Go 玩家接入（嵌入 TCP 和独立 Gate 各一项），需要 .NET 10 SDK
node client/dotnet/unity-webgl-smoke/check-jslib-frames.mjs   # jslib 的 JS 逻辑
```

`test-client-dotnet.sh` 缺 dotnet 时打印 SKIP 并以 0 退出，这不算通过。设 `ROOST_REQUIRE_DOTNET=1` 时缺 dotnet 以 1 退出。

.NET 自测里有一个假的 WebSocket 玩家接入，用来核对消息边界：每条消息恰好一帧，握手应答拆成两条，应答和推送合成一条。WebGL 桥接 `BrowserWebSocket` 的正式源码也链接进了 .NET 自测，用假的浏览器一侧喂拆开、合并和接近 1 MiB 的帧，并核对取消后浏览器句柄的打开和关闭次数相等。连真实 Go 玩家接入的用例会在缺省调度和 `PumpDriven` 单线程调度下各跑一遍；单线程环境里，线程池或计时器上的续行、在别的线程上调传输，都算违规。

Unity 一侧的冒烟工程在 `client/dotnet/unity-webgl-smoke`，用法见它的 [README](dotnet/unity-webgl-smoke/README.md)。其中 GateSmoke 只检查三件事：经 WebSocket 连进玩家接入，握手成功，只靠 `Pump` 驱动的心跳让连接保持超过 `idle_timeout`。WebSocket 之上的逻辑由 .NET 用例覆盖。

## TS 经 WebSocket 连玩家接入（网页）

`client/ts` 是一个包 `@roost/client`。原来的 `@roost/relay-client` 已经并入这个包，改从 `@roost/client/relay` 导入，旧包名不再可用。

| 子路径 | 用途 |
| --- | --- |
| `@roost/client/gate` | 经 WebSocket 连玩家接入：直连 game 的 `player_access.tcp.websocket`，或者连独立 Gate |
| `@roost/client/protobuf` | 用 protobuf-es 收发业务 PB |

握手首包、连接代号、请求关联、推送、心跳（MsgID=0）和校时的规则都和 C# 相同，用 [packets.json](spec/packets.json) 金样核对。回调在浏览器事件循环里直接分发，没有 `Pump`。

地址只认调用方给的完整 `ws://` 或 `wss://` URL。portal 的 enter 请求带 `"transport":"ws"` 时，返回的就是这种 URL。页面来源要写进 `allowed_origins`。

用法、选项和重连语义见 [ts/README](ts/README.md)。

### 运行测试

```sh
bash scripts/test-client-ts.sh   # node 用例，以及 node 进程经 WebSocket 连真实 Go 玩家接入（嵌入 TCP 和独立 Gate 各一项），需要 node 和 npm
```

缺 node 或 npm 时脚本打印 SKIP 并以 0 退出，这不算通过。设 `ROOST_REQUIRE_NODE=1` 时缺 node 以 1 退出。

node 用例覆盖金样，对假玩家接入的连接、握手、心跳、超时、重连、请求、推送、校时，假计时器和 protobuf 子路径。连真实玩家接入的用例还覆盖迟到应答的丢弃，以及计时器冻结（像后台页面）被断开后的重连。

浏览器冒烟页是 `client/ts/demo/gate-smoke.html`，只检查连接、握手和心跳保持超过 `idle_timeout`。启动方法见 [ts/README](ts/README.md) 的“浏览器冒烟”一节。

## Lockstep接入

服务端沿用原有的 Sequencer、Match、History、RedundantEncoder 和 DesyncDetector。TCP 是可靠的回退通道，有队头阻塞。

### 用 TCP 发帧

`lockstep.NewTCPSenderWithFlush` 创建服务端的 TCP 发送器。它要两个 push 函数（不能接反）和一个可靠屏障：

- 实时帧用 `push`，只进连接的出站队列，不等 socket 写出。停读的连接队列满了就会被关闭，不拖住同一 Tick 的其他接收者。
- 追帧页、快照分块和恢复失败通知用 `pushWritten`，入队后等写出。所以追帧和快照会随链路速度放慢，`CatchupSendTimeout` 在这里生效。
- 第三个函数 `flushWritten` 是快照尾块之后的屏障，接 `TCPRuntime.FlushLockstepSessionWritten`。Dual 上两条通道互不等待，它保证实时帧不越过快照尾块；纯 TCP / WebSocket 立即返回。

`maxPayload` 要等于生成的 TCP 和 C# 单包上限。每包预算按玩家数、`MaxInputBytes`、`RedundancyDepth` 和 `CatchupBatchFrames` 计算，历史页也不能超过这个上限。

### 接收客户端命令

生成的 `access/player.NewMod` 可以接收 `ProtocolRegistrar`。它在已有 PB 注册之后、Seal 之前执行，注册冲突或失败会中止启动。业务在自己的 app 装配里用 `player.NewMod(registerMatch)`；原来的无参调用保持 PB 行为。

注册函数通过 `RegisterPayloadNotify(...wire.PayloadLockstep, lockstep.DecodeCommand, handler)` 接线。handler 只把认证过的 PlayerID、`Session.Principal().SessionID` 和 Command 交给业务的 Nest Sender，不要在网络 handler 里并发操作 Match。示意：

```go
func registerMatch(protocols *playeraccess.ProtocolRegistry, registry *app.Registry) error {
    return playeraccess.RegisterPayloadNotify(protocols, commandMessageID,
        wire.PayloadLockstep, lockstep.DecodeCommand,
        func(ctx *playeraccess.Context, command lockstep.Command) error {
            // matchSender使用既有Nest handler；按会话当前match归属找到比赛。
            return matchSender.Submit(ctx.Context(), ctx.PlayerID, ctx.Session.Principal().SessionID, command)
        })
}
// 初始化时：player.NewMod(registerMatch)。matchSender由业务启动装配注入。
// 比赛单所有者中：match.HandleCommand(authenticatedNumericSessionID, command)。
// MatchConfig.Datagrams和Reliable均可使用（实时只准入、追帧等写出，两个push不能接反）：
// lockstep.NewTCPSenderWithFlush(frameMessageID,maxPayload,concurrentSafeResolve,
//     tcpRuntime.PushLockstepSession,tcpRuntime.PushLockstepSessionWritten,
//     tcpRuntime.FlushLockstepSessionWritten)
```

### 管理座位与会话

- 座位由服务器 Attach 时赋予，Command 里不传 player。
- 会话映射要用唯一的连接生命周期 ID。旧连接重绑后要从 Match 移除。
- 旧连接的 close 事件不能 Detach 新连接，业务要核对绑定关系。
- 旁观者只允许 Catchup。Hash 必须对应已经切出的帧。
- Match 的 Attach、Detach、HandleCommand、Tick、ReportHash 和 Close 都在比赛的单所有者里串行执行。
- 可靠页的 resolver 要并发安全，不能访问没有锁的 Match map。
- 每个 Tick 都要检查返回的错误。发送错误不会撤回已经切出的权威帧。

### 命令格式

Command 的格式是 `C8 01` + operation（1 字节）+ frame（uvarint32，非零），之后按操作带尾部：

| 操作 | operation | 尾部 |
| --- | --- | --- |
| Input | 1 | length + bytes，最多 1024 字节，Match 通常配置得更小 |
| Hash | 2 | uvarint64 |
| Catchup | 3 | 无 |

未知操作、零帧、溢出、截断、尾字节和多余字段都会被拒绝。

Notify 不返回服务器的成功 ACK。业务需要让客户端看到拒绝结果时，另外定义 PB 业务响应。SDK 不会自动重传输入，原 Sequencer 只在有界的 ReplayHorizon 内去重。

### 服务端下发的包

| 包 | 用途 | 上限与规则 |
| --- | --- | --- |
| `C7` v1 | 广播与历史页 | 最多 64 帧，每帧 256 个输入，每个输入 1024 字节。帧号严格递增，载荷会被复制 |
| `C9` v2 | 恢复失败通知，格式 `C9 02 reason from start` | 见“处理缺帧与恢复失败” |
| `CA 01` | 快照分块 | 见“快照恢复” |

### 在 C# 客户端消费帧

```csharp
var match = new Roost.Client.LockstepClient(session, commandMessageId, frameMessageId,
    TimeSpan.FromSeconds(5));
await match.SubmitInputAsync(1, encodedInput);
// 在引擎主线程串行消费，上一HandlePushAsync未完成前不要取下一Lockstep包：
if (session.TryDequeuePush(out var packet) && packet.Kind == Roost.Client.PayloadKind.Lockstep)
    await match.HandlePushAsync(packet, frame => deterministicGame.Step(frame));
// 固定关键帧后，报告真实游戏状态摘要；InputHasher仅作输入链诊断。
await match.ReportHashAsync(lastAppliedFrame, deterministicGame.StateHash);
```

同一连接上的推送是混合的，先按 Kind 和 MessageId 分流，其他类型的包不能丢。

`LockstepAssembler` 按包做事务式组装。乱序缓冲缺省最多 256 帧。坏包或溢出时不提交任何部分结果。这和 Go 原来的 Assembler 不同，后者可能同时返回已释放的帧和 error。

`LockstepClient` 把坏包、容量溢出和模拟回调失败都当作终止。应用要新建比赛实例并恢复，不要重复执行可能已经部分执行过的模拟。

### 处理缺帧与恢复失败

出现缺口时，SDK 从 `Next` 自动请求历史。缺口一直没补上时，缺省每收到 64 个包重发一次请求（构造参数 `retryPackets`）。如果一直没有新包，调用方要用自己的有界计时器调用 `RequestCatchupAsync((uint)match.Next)`。SDK 不内置无包计时重试和比赛超时。已有的追帧请求允许向后修正起点。

服务端历史缺省只保留最近 3600 帧。服务端无法完成恢复时，经同一路由推送恢复失败通知。这时 `HandlePushAsync` 抛 `LockstepCatchupUnservableException`，把它记为 `Failure`，实例终止。异常带 `RequestedFrom` 和 `HistoryStart`，`Reason` 的取值如下：

| `Reason` | 含义 |
| --- | --- |
| `HistoryTrimmed` | 起点已经被裁出服务端的保留窗口 |
| `SnapshotUnavailable` | 服务端快照来源连续失败达到上限 |
| `SnapshotTooLarge` | 快照超过服务端配置的上限 |
| `RecoveryExpired` | 恢复期间钉住的历史超过服务端上限，链路太慢追不上 |

收到后由业务决定踢出、回大厅或开新局。不能跳过缺帧继续模拟，SDK 也不会自动重新同步。

### 快照恢复

服务端配置了快照来源（Go `lockstep.SnapshotProvider`）时，以下情况会改发全量快照：缺的帧超出历史窗口，或者超过阈值，或者对局设为总是快照。

客户端仍然只发 `OpCatchup(from)`。服务端经同一路由下发 `CA 01` 分块，首块带帧号、总长、可选的状态 hash 和 SHA-256 摘要。之后从快照帧 +1 续发普通的 C7 历史页，再回到实时广播。

C# 里给 `LockstepClient` 传 `restore`：

```csharp
var match = new Roost.Client.LockstepClient(session, commandMessageId, frameMessageId,
    TimeSpan.FromSeconds(5),
    // 在调用方（引擎主线程）同步执行：用快照替换模拟状态，返回恢复后的状态hash（与ReportHash同一算法）。
    restore: snapshot => deterministicGame.Restore(snapshot.Frame, snapshot.Data.Span));
```

分块在 `HandlePushAsync` 里按 `transfer` 和 `offset` 重组：

- 新编号且偏移为 0 的分块，取代未完成的旧传输。
- 同编号且偏移小于已收字节数的，是重发，丢弃。
- 偏移跳跃、越过总长、首块总长超过 `maxSnapshotBytes`，都是坏包。`maxSnapshotBytes` 缺省 4 MiB，最大 64 MiB。
- 传输期间（`SnapshotInProgress`）收到的 C7 整包丢弃，不模拟，也不因缺口重发追帧请求。

收齐后先核对 SHA-256，再调 `restore`。快照带状态 hash 时，和 `restore` 的返回值比较。成功后实例从快照帧 +1 继续（`Next`），乱序缓冲清空，`SnapshotsRestored` 加 1。

失败一律终止，记为 `Failure`，不自动重试：

| 情况 | 异常 |
| --- | --- |
| 分块坏包 | `InvalidDataException` |
| 摘要不符 | `LockstepSnapshotCorruptException` |
| 状态 hash 不符 | `LockstepSnapshotMismatchException`，带 `Frame`、`Expected`、`Actual` |
| `restore` 抛出异常 | 原样记录 |
| 没有传 `restore` 却收到快照 | `LockstepSnapshotUnsupportedException` |

状态 hash 不符说明客户端的版本、规则或确定性和服务器参考不一致。业务可以在新建实例前自己调 `ReportHashAsync(Frame, Actual)` 留下记录。

只用 `LockstepAssembler` 的调用方：

- `Receive` 返回 `LockstepDelivery`，包含 `Frames` 和可选的 `Snapshot`。
- 拿到快照并恢复后，必须调用 `ResumeAfterSnapshot(snapshot.Frame)`。在此之前 `Receive` 抛 `InvalidOperationException`。
- `Ingest` 只追帧，遇到快照分块抛 `LockstepSnapshotUnsupportedException`。
- 恢复后可以用 `LockstepInputHasher.Reset(value)` 续接输入链诊断。

Unity 适配层不变。`RoostConnection` 只转发 `Packet`，`restore` 和模拟一样在 `PacketReceived` 处理者所在的主线程执行。

SHA-256 用的是 `SHA256.Create().ComputeHash`，netstandard2.1 和 Unity/Mono 都有，没有用 .NET 5+ 的 `SHA256.HashData`。

### 重连后恢复

重连就是新实例。`LockstepClient` 绑定一个 `TcpSession`，重新登录后要新建实例，组装器从帧 1 开始。

缺的帧仍在服务端窗口内时（auto 模式缺省阈值为 0），服务端从帧 1 追帧。业务要先把模拟状态重置到开局再消费。超出窗口才走快照。

生成工程的 C# 端到端用例 `TestClientSDKAgainstGeneratedPlayerTCP` 里的 `GeneratedLockstepSnapshot` 走的是超出窗口的路径：断线 200 帧后重新登录，新实例经 40 KiB 的多块快照恢复，续帧到最新，链值和服务器参考一致。自己跑：

```sh
GOWORK=off go test -count=1 -timeout 10m -run '^TestClientSDKAgainstGeneratedPlayerTCP$' ./codegen/internal/roost
```

### Go 客户端

Go 客户端在 `framework/sync/lockstep` 和 `robot` 里，对应的接口如下：

| 接口 | 说明 |
| --- | --- |
| `FrameAssembler.Receive(packet)` | 返回 `Delivery{Frames, Snapshot}` |
| `FrameAssembler.ResumeAfterSnapshot(snapshot.Frame)` | 恢复并核对状态 hash 后调用。之前再投包返回 `ErrSnapshotNotApplied` |
| `NewFrameAssemblerLimits` | 设客户端的快照上限 |
| `FrameAssembler.Ingest` | 遇到快照分块返回 `ErrSnapshotUnsupported` |
| `robot.LockstepBotConfig.Restore` / `MaxSnapshotBytes` / `ReportSnapshotMismatch` | bot 的快照恢复配置 |
| `Stats().SnapshotsRestored` | 已恢复的快照数 |
| `FrameHasher.Reset` | 恢复后续接输入链 |

没设 `Simulate` 和 `Hash` 的纯线协议 bot，不设 `Restore` 也能用快照里的 StateHash 续接输入链。

失败语义和 C# 相同，一律终止：坏分块返回 `ErrFrameCorrupt`，摘要不符返回 `ErrSnapshotCorrupt`，hash 不符返回 `*SnapshotMismatchError`。

服务端配置、快照来源的写法和限速链路实测，见[同步指南](../docs/core/sync.md)的“落后的会话怎样回来：追帧、快照或自动”一节。

### 隔离比赛

一个实例对应一场比赛，从帧 1 开始。C7 不含 match 或 epoch，应用要在握手、订阅或路由的生命周期上隔离比赛。跨比赛复用同一路由、而且还有旧包在途时，只新建 Assembler 不够。

## 地形（可编辑地形客户端）

可编辑地形的 C# 客户端在 `Roost.Client.Terrain` 命名空间，源码在 `dotnet/Roost.Client/Terrain/`。它编进 `Roost.Client.dll`，随 Unity 包一起发布。代码是纯 C#，目标 `netstandard2.1`，只用到 BCL 的 `DeflateStream` 和 `SHA256`。

规则与服务端 [gameplay/terrain](../gameplay/terrain/README.md) 相同，查询结果与 Go 逐位一致。

世界单位是厘米：

| 量 | 值 |
| --- | --- |
| 块边长 | 6400（64m） |
| 采样间隔 | 100（1m） |
| 每块采样点 | 64 × 64 |
| 高度原始值 | 1 = 10cm |

### API 一览

| 部分 | 入口 | 要点 |
| --- | --- | --- |
| 原始地形包 | `TerrainPack.Open(ReadOnlyMemory<byte>)`、`TerrainPack.Open(Stream, leaveOpen)`；`ReadChunk(key)`、`ChunkSha256(key)`、`Meta`、`Dispose` | 格式版本 2：包头之后是索引表和区域水位表。版本 1 的包抛 `TerrainPackVersionException`。字节版本直接用 Addressables / UnityWebRequest 读到的整份字节，不复制。Stream 版本要可随机读的 FileStream。打开时校验包头与索引的整体 SHA-256，`ReadChunk` 每次先校验该块的 SHA-256 再解压 |
| 地形视图 | `new TerrainView(pack)`；写入口 `LoadBase(key)`、`SetOverlay(key, baseRevision, version, heights, materials)`、`Unload(key)`；读取 `TryGetVersion`、`GetChunk`、`Count` | `SetOverlay` 的高度和材质传 `ushort` / `byte` span，也可以直接传生成 DAO 的两个 `RepeatedField<uint>`。高度 > 65535 或材质 > 255 时抛 `TerrainInvalidChunkException`，不截断。`GetChunk` 只读、不复制 |
| 查询 | `Height`、`Material`、`IsWater`、`WaterDepth`、`Probe`；`TryProbe(x, y, out ground, out missing)` | 前五个遇到缺块或地图外时抛异常。每帧热路径用 `TryProbe`，它返回 `Ok` / `OutOfMap` / `NotLoaded`，不抛异常 |
| 水位 | `TerrainMeta.WaterLevelOf`、`TerrainView.WaterLevelOf`；`TerrainGround.WaterLevel`、`TerrainGround.Depth`；`TerrainMeta.WaterRegions` | 水位线按块取：块所在区域有水位就用区域水位，否则用全局水位。服务端判水、游泳用的是同一份数据（包格式版本 2 的区域水位）。水深（`WaterDepth`、`TerrainGround.Depth`）是 `long`：水位线与地面高度是两个 `int`，在合法的地图参数下差值可能超出 `int`，这与 Go 的 int64 一致。`WaterRegions` 是只读视图，不能转回数组改写，区域水位只随原始地形包换版 |
| mesh 钩子 | 事件 `ChunkChanged`；`TryBuildHeightGrid(key, Span<int>, out missing)`；纯函数 `TerrainMesh.TryBuildHeightGrid(meta, key, self, right, top, topRight, destination, out missing)` | `ChunkChanged` 分 `Loaded` / `Updated` / `Unloaded`，带前后版本和 `MeshesToRebuild`。两个 `TryBuildHeightGrid` 输出 65 × 65 个顶点的世界高度（厘米） |
| 岸线 | 纯函数 `TerrainShoreBuilder.Build(key, grid, level, neighbourLevels, options)`、`TryBuild(view, key, options, …)`，结果是 `TerrainShore` | 字段见下文“岸线和块重建” |
| 块重建与 LOD | `TerrainChunkBuilder.TryCapture(view, key, lod, 四邻 lod, shore, out input, out missing)` → 任意线程 `Build(input)` → `TerrainChunkBuild` | `TryCapture` 只取引用的不可变快照 |
| 重建调度 | `new TerrainRebuildScheduler(view, executor, options)`；执行器接口 `ITerrainBuildExecutor`，自带 `ThreadPoolTerrainBuildExecutor`；确认来源 `new TerrainChunkSync(scheduler)` | 方法和事件见下文“岸线和块重建” |

### 错误

每个异常类型与 Go `gameplay/terrain` 的一个哨兵错误一一对应。SDK 不会用默认数据代替缺失或损坏的块。

| 异常 | 什么时候抛 |
| --- | --- |
| `TerrainBadPackException` | 包头或索引表不合法，整个包不可用 |
| `TerrainPackVersionException` | 包的格式版本或几何常量与 SDK 不一致，例如版本 1 的包 |
| `TerrainCorruptChunkException` | 单块数据损坏。带块坐标，只影响这一块 |
| `TerrainOutOfMapException` | 坐标或块在地图外 |
| `TerrainNotLoadedException` | 查询需要的块没装入。带缺的那一块 |
| `TerrainInvalidChunkException` | 块数据形状不对、取值越界，或覆盖块 Version < 1 |
| `TerrainStaleOverlayException` | 覆盖块的版本比视图里已有的旧，没有装入 |
| `TerrainBaseRevisionException` | 覆盖块的 `BaseRevision` 与包头不同，没有装入 |

### 用 EntitySync 显示改过的块

改过的块是 `TerrainChunk` 实体，用 entitysync 同步。客户端用项目生成的 `dao_sync.proto` 和 `dao_sync_apply.cs` 注册 DAO，做法见上文“响应 EntitySync 变化”。收到 Full 或 Delta 后，`change.Current.Value` 已经是生成的 Apply 合并好的完整 `SyncTerrainChunkDao`，取其中四个字段交给视图：

```csharp
// Unity 主线程：启动时打开包、按视距 LoadBase 原始块（读包 + 解压，成批时放到后台线程）。
var pack = TerrainPack.Open(packBytes);
var terrain = new TerrainView(pack);
terrain.ChunkChanged += change => { foreach (var key in change.MeshesToRebuild) dirtyMeshes.Add(key); };

client.EntityChanged += change => {
    if (change.Kind == EntityChangeKind.Remove || !(change.Current!.Value is SyncTerrainChunkDao dao)) return;
    var key = ChunkKeyOfEntity(change.Identity.Update.SubjectId);   // 实体 ID → 块坐标是游戏工程的约定
    long version = dao.Version?.Value ?? 0;
    if (version == 0) return;                                        // 实体已建、还没提交过改动：按原始块看待
    terrain.SetOverlay(key, dao.BaseRevision?.Value ?? 0, version, dao.Heights.Value, dao.Materials.Value);
};

// 每帧：重建脏块的 mesh（缺邻块时等它装入，ChunkChanged 会再把这一块列进来）。
var heights = new int[TerrainMesh.VertexCount];
foreach (var key in dirtyMeshes)
    if (terrain.TryBuildHeightGrid(key, heights, out _)) RebuildUnityMesh(key, heights);  // 业务渲染代码
dirtyMeshes.Clear();
```

接入了块重建调度时，覆盖块改由 `TerrainChunkSync` 写进视图，示例里直接调 `SetOverlay` 的写法要换掉，见下文“岸线和块重建”。

`ChunkKeyOfEntity` 由游戏工程提供。SDK 只提供与 Go 相同的 `ChunkKey.Id` 和 `ChunkKey.FromId`。game-demo 的约定是实体唯一号等于 `ChunkKey.Id + 1`（`game/entities/terrain_chunk.KeyOf`），实体 ID 的位布局见 `framework/entity`。`Remove` 的 `change.Identity` 也带着这个 ID。

覆盖块的版本规则：

- 版本比视图里已有的覆盖块旧，抛 `TerrainStaleOverlayException`。迟到的旧全量不会把地形改回去。
- 版本相同则替换。同版本同数据（重连、重新进入视野时的重复全量）不发 `ChunkChanged`。
- `BaseRevision` 与包头不同，抛 `TerrainBaseRevisionException`。这说明客户端的原始地形资源过期了，要更新资源。

块离开地形 Interest 时会收到 `Remove`。示例在这时保留已装的覆盖块，因为这一块最新的已知数据比原始块更接近服务端。协议不依赖客户端缓存，块再次进入视野时，服务端会重发全量。

### 对象数上限

开了地形的场景里，对象分两类计数：

| 类别 | 普通场景 | 分区场景 |
| --- | --- | --- |
| 地形块 | 64 | 64 |
| 玩家 / 怪 / 场景 / 建筑 | 164 | 100 |
| 会话的对象引用表合计 | 164 + 64 = 228 | 100 + 64 = 164 |

普通场景的 164 是主视野“最近 128 个”，加自身、场景、队友 3 个，再加 33。建筑不另计。

服务端每帧的对象数按第二类的上限切，普通场景每帧至多 164 个。客户端按下面设置：

- `SyncFrame.Decode` 按 `maxObjects × 2` 拒绝。缺省值 100 对应上限 200，收得下。也可以传服务端的上限 164。**不需要传 228。**
- `EntityViews` 如果显式设容量，不能小于 228。缺省是 10000。

玩家和怪的帧与不开地形时逐字节相同。

### 显示建筑

建筑是普通的同步实体，命名空间 `building`。`change.Current.Value` 是生成的 Apply 合并好的 `SyncBuildingDao`。按 `ConfigId` 查游戏的配置表 `building`，用其中的预制体 `Model` 和占地宽高实例化。

| 字段 | 含义 |
| --- | --- |
| `ConfigId` | 配置表 `building` 的行 |
| `Params` | 修改参数值，下标是配置表 `building_param` 的槽。比槽少时缺的取缺省值，比槽多时多出的忽略 |
| `Gx` / `Gy` | 锚点节点，即占地左下角。世界坐标 = 节点 × 100 厘米 |
| `Facing` | 0～3。为 1、3 时宽高互换 |
| `Foundation` | 整平地基的世界高度。`int.MinValue` 表示没整平，按地面放 |
| `State` | 为 0 时不画。这是拆除之后、remove 之前的那一帧 |

`Remove` 表示建筑离开视野或被拆。建筑与玩家、怪进出同一个场景主视野，按占地中心的距离计算，客户端不用为它另设视野。占地只由配置的宽高和朝向决定，参数不改变占地。

### 构建 mesh

`destination[j·65 + i]` 是世界采样点 (key.X·64 + i, key.Y·64 + j) 的世界高度：

- 最右一列和最上一行取右邻块、上邻块的第 0 列和第 0 行，与邻块共享边。
- 在地图右边、上边，复制本块最后一列、最后一行。
- 邻块没装时返回 false。

每个顶点等于 `Height` 在该点的值，相邻块的接缝逐个相同。一块变了，左、下、左下三个邻块的接缝也跟着变，所以 `MeshesToRebuild` 最多 4 块。

Unity 是 Y 轴向上：世界 X → Unity x，世界 Y → Unity z，高度 → Unity y。厘米换米除以 100。

### 发送编辑请求

编辑请求是协议 `TerrainEdit`（msgid 10038）。C# 侧没有现成的封装，接入时按生成的协议类型写。

一笔编辑的身份是（玩家 ID, `Seq`）：

1. 会话开始时先发 `Seq = 0` 的查询，从答复的 `LastSeq + 1` 开始编号。重装、换设备、不知道上一次用到哪里时也一样。不先查就从 1 重新计数的话，窗口内的旧号会被当成重复，新编辑不执行。
2. 每笔新编辑取上一次 + 1。可以跳号，取值 1～2^63−1。
3. 结果未知（超时、断线）时，用**同一个** `Seq` 重发。已经生效的答 `Duplicate`。

答复总带 `LastSeq`。`Chunks[].Outcome` 是执行它的那一个格的结论，没有部分成功。

| 错误 | 码 | 含义与处理 |
| --- | --- | --- |
| `terrain_seq` | 100059 | `Seq ≤ LastSeq`：号太旧，当时是否生效已无法确认，这次没做。看同步流里的地形，不要换新号把同一笔再发一遍。`Seq > LastSeq`：跳得太远，从 `LastSeq + 1` 续号再发 |
| `terrain_pending` | 100068 | 分区场景：结论未知。用同一个 `Seq` 重发 |
| `terrain_cross_cell` | 100070 | 分区场景：笔刷覆盖的块归两个格（地图进程）。整笔没做，不扣配额、不占序号。把笔刷挪进一个格里，可以接着用同一个 `Seq` |
| `building_cross_cell` | 100069 | 分区场景：建筑占地跨两个格，同样整笔拒绝 |

### 岸线和块重建

岸线是双线性高度 = 水位 − 0.5cm 的等高线。在整数厘米点上它与 `IsWater` 逐点等价，视觉与权威判定只在 `MaxDeviation` 以内不同。鞍点按 asymptotic decider 判定（整数精确），恰好相等按不连通。

`TerrainShore` 的字段：

| 字段 | 含义 |
| --- | --- |
| `Chains` | 岸线折线，水在左手边。跨块的端点逐位相同 |
| `Cells` + `Polygons` | 格分类，以及 Shore 格的逆时针水面多边形 |
| `Seams` | 水位不同的块边或地图边上本块一侧的水，画侧壁用 |
| `AboveWater` | 65 × 65 个顶点的 H − L，泡沫和湿润带按它插值 |
| `MaxDeviation` | 折线与权威水域边界的实际最大距离。缺省参数下 ≤ 1cm |
| `ContainsWater` | 只是视觉分类。判定要用查询 |

`TerrainChunkBuild` 的字段：

| 字段 | 含义 |
| --- | --- |
| `Heights` | 65 × 65 个顶点的世界高度（厘米） |
| `GradientX` / `GradientY` | 顶点坡度，`NormalAt` 由它算法线 |
| `Indices` | LOD 三角形下标，由 `TerrainLod` 生成。级别 0～5，块边步长取两侧较大者，没有 T 接缝 |
| `Shore` | 这一块的 `TerrainShore` |
| `SeamMatches(other)` | 与相邻块的另一份结果能否同时显示而不出现接缝 |

`TerrainChunkBuilder.Dependencies` 列出一块重建要读的块，`Dependents` 列出某块采样变了之后要重建的块。一块重建要读本块和除左下之外的 7 个邻块，左下邻块的采样用不到。

`TerrainRebuildScheduler` 的接口：

| 接口 | 用途 |
| --- | --- |
| `Want(key, lod)` / `Drop` | 加入、移出显示集合 |
| `Confirm` / `Unconfirm` | 标记块已确认、取消确认 |
| `BeginSession` | 重连 |
| `SwitchTerrain` | 换包、换水位 |
| `Pump()` | 每帧调用 |
| 事件 `Published` | 一批整组替换，带 `Builds` 和 `Retired` |
| 事件 `Error` | 错误通知 |
| `TryGetShown(key, out build, out current)` | 取正在显示的结果 |

接 `TerrainRebuildScheduler` 时：

- 显示集合（`Want`）要比装入集合内收一圈，因为坡度要读除左下之外的 7 个邻块（连同本块共 8 块）。
- 显示半径约 100m。一块就绪要求本块及除左下之外的 7 个邻块（共 8 块）都已确认，服务端按块中心 ≤ 200m 下发。
- `Published` 的一批要在同一帧里整组替换网格。
- `TryGetShown` 返回 `current = false` 表示正在显示的网格已过期：新结果还没到，或在等邻块。可以暂留显示，不能当权威数据。

确认来源用 `TerrainChunkSync`。服务端地形视野里每一块都是一个 `TerrainChunk` 对象，没改过的块是 Version 0 的就绪标记。覆盖块只经 `TerrainChunkSync` 写进视图，事件这样接：

| 客户端事件 | 调用 |
| --- | --- |
| `EntityChanged` 的 Full / Delta | `sync.Apply(key, BaseRevision, Version, Heights, Materials)`。Version 0 时高度与材质传 null |
| `EntityChanged` 的 Remove | `sync.Remove(key)` |
| `EntitiesReset`（重连、重新登录） | `sync.BeginSession()` |
| 换基础包或水位 | `sync.SwitchTerrain(nextView)` |

接了 `TerrainChunkSync` 之后，不要再直接调调度器的 `BeginSession` / `SwitchTerrain`。

地形块用缺省视图。服务端视图键是 `""`，线上的 profile 归一成 `"default"`，所以注册这样写：

```csharp
RegisterDao("terrain", SyncTerrainChunkDao.Parser, (patch, previous) => patch.Apply(previous), profile: "default")
```

它与 player / monster / building 要注册的 `near` / `team` 视图无关。

调度器发布前会逐项核对最新任务、会话和地形代际、LOD，以及每个依赖块被读到的采样，旧结果不会覆盖新地形。与正在显示的邻块公共边对不上的结果，会暂存到邻块一起完成。待重建的任务按块去重，在途数 ≤ `MaxInFlight`。

### 线程

- 查询和 `TryBuildHeightGrid` 不取锁，任意线程可以并发调用，同一块内不会读到两个版本。
- 写入口由一把锁串行。`LoadBase` 的读包与解压在锁外。
- `ChunkChanged` 在写入口的调用线程上触发，触发时新数据已经可查。订阅者抛出的异常交给 `Error`。
- `TerrainPack.ReadChunk` 可以并发。Stream 来源的定位和读取在锁内完成。

### 运行地形测试

```sh
dotnet run --project client/dotnet/Roost.Client.Terrain.Tests -- client/spec
```

`scripts/test-client-dotnet.sh` 和 pretag 也会跑它。测试覆盖：

- Go 写出的 [terrain-golden.pack](spec/terrain-golden.pack) 的整包与逐块校验和、区域水位表，以及 [terrain-queries.json](spec/terrain-queries.json) 里每个位置的高度、材质、水、所在块的水位线和水深。
- 坏包头、坏索引、截断、坏块。
- 覆盖块规则与通知，网格顶点与接缝。
- Go 生成 DAO 写出的 `TerrainChunk` 全量和各种增量，经 C# 生成的 Apply 合并后与 Go 的合并结果相等，查询与 Go `View` 逐点相等。材质在 DAO 里是 `[]uint16` / `repeated uint32`，取值 0～255。
- `Building` 的放置全量、只带参数的增量、换成无槽配置、拆除，经 C# 合并后与 Go 全量逐字节相等，摆放字段一致。
- 岸线判定规则（等于水位、整边等高、三种鞍点、线性格、侧壁）和圆形池塘。
- Go 生成的 [terrain-shore.pack](spec/terrain-shore.pack) / [terrain-shore.json](spec/terrain-shore.json)：C# 权威查询与 Go 相同，全图视觉分类只在误差带内不同，跨块岸线端点逐位相接。
- LOD 的全部级别组合，块重建的依赖读取表。
- 调度器：用手动推进的执行器覆盖邻块晚到、未确认、公共边成批发布、乱序、卸载重装、重连、换水位、LOD 和随机步骤。
- `TestChunkSyncFromFrames`：用 Go entitysync Manager 下发的真实帧（`Fixtures/terrain-confirm-frames.json`）走完 `EntityViews` → 生成的 Apply → `TerrainChunkSync` 整条接线。

更新金样和夹具：

| 文件 | 生成方式 |
| --- | --- |
| `terrain-shore.pack` / `terrain-shore.json` | `go test ./gameplay/terrain -run TestClientShoreGolden`，加 `-update` 重写 |
| `dotnet/Roost.Client.Terrain.Tests/Fixtures/` 下的同步夹具 | `sh client/dotnet/Roost.Client.Terrain.Tests/Fixtures/regen.sh`。它用正式 DAO 生成器从 demo 的 `TerrainChunkDao` 与 `BuildingDao` 定义生成。缺省只核对，`-update` 覆盖。`scripts/test-client-dotnet.sh` 的完整模式会核对夹具与当前生成器一致 |

## 开房间 SDK（lobby + relay）

开房间场景里，房主的客户端就是 host，服务器只转发。Roost 为它提供三份客户端 SDK。服务端契约见 [LOBBY](../docs/networking/lobby.md) 和 [RELAY](../docs/networking/relay.md)。

普通房主制玩法若希望基于房主快照与候选本地关键结果尽量续局（含 Go 可选包 `client/relay/besteffort`），见 [普通房主制 Relay 尽力恢复](../docs/networking/relay-hosted-recovery.md)；需要显式事件/状态交付、慢席追赶或跨 Relay 进程接管时，见 [Relay DL1 可靠交付](../docs/networking/relay-delivery.md)。

| SDK | 位置 | 接入 relay | 通知线程 |
|---|---|---|---|
| Go | [client/relay](relay/README.md) | TCP | 连接的读 goroutine 上依次调用 |
| C# | [dotnet/Roost.Client.Relay](dotnet/Roost.Client.Relay/README.md)（netstandard2.1，无第三方依赖） | TCP 或 WebSocket，由 `RelayClientOptions.Transport` 选择。传输是公开接口 `IRelayTransport`，自带 TCP 与 `ClientWebSocket` 两种。Unity WebGL 见下文“在 Unity WebGL 上用 C# SDK” | `Pump` 的调用线程（Unity 主线程）。`PumpDriven` 时心跳、超时、重连退避也在 `Pump` 里 |
| TS | [ts](ts/README.md)（`@roost/client/relay` 与 `/web`，浏览器；node 测试用 `ws` 包） | WebSocket，每条二进制消息一帧，接收时按字节流解 | 事件循环 |

下面各节是三份 SDK 共同的做法。

### 调用 lobby

lobby 负责建房、列房、加入、离开、改状态。请求带 `Authorization: Bearer gt2…`，可以带 `transport`（tcp / ws）选择传输。

lobby 的错误名映射成各语言自己的错误类型：

| 语言 | 错误类型 |
| --- | --- |
| Go | `*LobbyError`，可以用 `errors.Is(err, relay.ErrRoomFull)` 判断 |
| C# | `LobbyException.Code` |
| TS | `LobbyError.code` |

高层的离开（Go `Client.Leave`、C# `LeaveAsync`、TS `leave()`）遇到 `room_not_found` 算离开成功。这表示房间已关或过了寿命，最常见的情况是自己是最后一个人，relay 收到 `Leave` 帧后随即关了房，见 LOBBY 的“加入、离开与房主”一节。

这时结果里多一个“房间已不在”的标志：Go `LeaveResult.RoomGone`、C# `RelayLeaveResult.RoomGone`、TS `{ roomGone }`。正常让出席位时它为 false。直接调 lobby 客户端的 leave 仍会拿到 `room_not_found` 错误。

### relay 帧

relay 直接使用 RS v2 帧。通道在 flags 的 bits3..4。seq 是槽位：上行时是目标（0 = 全体），下行时是发送者。编码与 [relay-packets.json](spec/relay-packets.json) 逐字节相同。Go 用 `client/wire`，C# 和 TS 各自实现，并用这份金样核对。

连接后的流程：

1. 首帧发令牌。
2. 等 Welcome。它有 13 字节：角色、房主槽位、房间此刻的 epoch。旧的 5 字节 Welcome 不再接受。
3. 收发游戏通道和房间通道。

房主会收到成员上下线通知，可以踢人、禁言。

### 心跳与断线重连

| 角色 | 缺省 Ping 间隔 | relay 对应的超时 |
| --- | --- | --- |
| 成员 | 10s | `idle_timeout`，缺省 30s |
| 房主与候选 | 600ms | `host_idle_timeout`，缺省 2s |

Pong 用来测 RTT。客户端 30s 内一帧都没收到就当断线。

断线后的重连步骤：先调 lobby 的 join 拿新令牌，再连 relay。join 对已在房间里的人是幂等的，开局后掉线也能回原座。

自动重连缺省关闭。打开后：

- 连接自己断掉，或 relay 判 `idle_timeout` 时，按退避重连。
- relay 停机（`Closed{shutdown}`）按房间类型区分：**普通房与 DL1 `session` 房**随该 relay 结束，不重连；**DL1 `recoverable` 可接管房**收到 `shutdown` 会按退避重连，经 lobby 重新取票连到接管的 relay 续局（Go、C#、TS 三端一致）。
- 被踢、房间关闭、被顶号、经 lobby 离开，都不重连。
- 重连过程中 lobby 答 4xx、relay 答 `lobby_rejected`，或 DL1 重连票据与原房间身份不符时停止重连；relay 答 `lobby_unavailable` 或 `token_rejected` 时按退避再试。

### 被踢

踢人记在 lobby。被踢的账号再 join 会答 403 `kicked`。拿没过期的旧令牌直连 relay，会收到 `Closed{kicked}`。

房主也能踢已离线的座位。这时会收到这个槽位的第二条 `MemberLeft{kicked}`。

### 换 host

换 host 的协议见 RELAY 的“换 host 的控制帧”和“换 host”两节。

| 回调或方法 | 说明 |
| --- | --- |
| `OnYouAreHost` | 自己成了房主。带成员名单、交接数据或快照，状态字节已解压 |
| `HostReady(epoch)` | 游戏接手后调用，可以设成自动回 |
| `OnHostChanging` | 换 host 进行中。发给房主的帧会被丢，SDK 不重发，由游戏决定 |
| `OnHostChanged`、`OnHostResumed`、`OnYouAreMember`、`OnRejected` | 换 host 的其他通知 |
| `Transfer` | 房主主动转交 |
| `SetSuccessors` | 房主设候选顺序 |
| `Snapshot` | 房主推快照 |
| `Role` | SDK 记的当前角色：槽位、房主 / 候选、房主槽位、epoch |

快照的规则：

- seq 由 SDK 递增。新房主从 `YouAreHost` 的 seq 往上接，并且不低于 `epoch<<32`。
- 设了状态回调时，当房主期间每 3s 自动推一次，最小间隔 1s。

`Role` 里的 epoch 在进房时从 Welcome 取，之后随换 host 更新。

离开时各 SDK 的做法不同。Go 和 C# 的 `Leave` 先在 relay 上发 Leave，再经 lobby 离开。TS 的 `leave()` 只经 lobby，由 lobby 再让 relay 断开他。TS 要先在 relay 上离开，用 `sendLeave()`。

### 压缩快照和交接数据

快照和交接数据缺省用 RFC 1951 原始 deflate 压缩：Go 用 `compress/flate`，C# 用 `DeflateStream`，TS 用 `deflate-raw`。线上格式是 `[压缩方式 1B][压缩后的字节]`：

| 压缩方式 | 含义 |
| --- | --- |
| 0 | 不压缩 |
| 1 | deflate，所有 SDK 都解得开 |
| 2～255 | 留给游戏自带的压缩方式。新房主不认识时，会拿到明确的“不认识的压缩方式”错误 |

SDK 不带 zstd 或 LZ4。要用的话，自带库实现压缩接口，房间里每个客户端都要配上。各 SDK 的 README 有示例。收帧上限要放大到 `snapshot_max_bytes + 16 KiB` 以上。

### 上报前台状态

成员调 `SetForeground(bool)` 发 `Presence`。relay 只把它转给当前房主，房主在 `OnMemberPresence` 里收到。SDK 收到 `HostChanged` 时和每次连上后会自动重发。

TS 的 `WebHost` 按页面可见性自动上报。游戏没显式声明候选顺序时，房主会自动把前台成员排在前面。Go 和 C# 不自动排，由游戏决定。

### 自定义控制帧

不认识的控制帧操作码会被丢弃，连接不断开。用 `OnControl(op, …)` 给任意操作码注册回调，用 `SendControl` 发控制帧。

### 用 WebSocket 连 relay

TS 只用 WebSocket，C# 可选，Go 不支持。发送时一帧一条二进制消息。接收时按字节流拼帧，不假设一条消息一帧。向 lobby 要哪种传输由选项决定，重连沿用同一种。

### 在 Unity WebGL 上用 C# SDK

WebGL 上没有套接字，线程池和计时器也不运行。实测 `Task.Run`、`Task.Delay`、`SemaphoreSlim.WaitAsync(超时)`、`CancelAfter`，以及 `ConfigureAwait(false)` 之后的续行都不会执行。C# SDK 这样处理：

- `RelayClientOptions.PumpDriven = true`，WebGL 上必须打开。缺省关闭，其他平台行为不变。打开后读循环在主线程上启动，所有等待回到调用者的上下文，心跳、读超时、连接超时、重连退避都由 `Pump` 按时钟检查。
- `LobbyClient` 的 HTTP 抽成接口 `ILobbyHttp`。缺省实现是 `HttpClient`，WebGL 上用 `UnityWebRequest` 实现，并以 `pumpDriven: true` 构造 `LobbyClient`。
- 传输用浏览器 WebSocket 实现 `IRelayTransport`，即 Unity 包里的 `BrowserWebSocket`。

在 WebGL 上，`RoostPlatform.Configure(RelayClientOptions)` 和 `RoostPlatform.CreateLobby` 会把这三样一起换好。游戏每帧调用：

```csharp
RoostPlatform.Poll(); relay.Pump();
```

游戏不调 `Pump`（加载场景、切到后台）时不会发心跳。详见 [C# README](dotnet/Roost.Client.Relay/README.md)。

### 运行开房间测试

房间目录用 `ROOST_REDIS_TEST_ADDR` 指向的 Redis，没设时取 `ROOST_DATAENGINE_IT_REDIS_ADDR`。两个都没设时，对端用内存房间目录。

```sh
go test -race ./client/relay
dotnet run --project client/dotnet/Roost.Client.Relay.Tests      # 跑完 dotnet build-server shutdown
(cd client/ts && npm ci && npm test)
```

C# 和 TS 的用例把 `client/relay` 的测试二进制当对端进程：用 `go test -c` 编出来，以 `ROOST_RELAYPEER_SERVE=1` 运行。进程里是真实的 `service/relay` 和 `service/lobby`，只把 account、NATS、etcd 换成进程内的等价物，relay 向 lobby 的验权直接调 lobby。细节见 `client/relay/peer_test.go`。

要测重连遇到 `lobby_rejected` / `lobby_unavailable` 的情况，用 `POST <lobby_url>/harness/admission {"mode":"ok|reject|down"}` 切换验权结果。

## Unity 接入与其他引擎

按 [Unity 构建入口](unity/README.md) 生成完整的 UPM 包，再从输出目录导入 `package.json`。注意：

- 不要直接导入未构建的 `client/unity`。
- 不要再单独放 `Roost.Client.dll` / `Roost.Client.Relay.dll`，包里都有。
- Unity 项目要选支持 .NET Standard 2.1 的兼容级别。
- C# 业务 PB 类型和 Google.Protobuf 依赖由游戏工程管理。

包里有纯 C# 适配，也有复用 native 网络线程的 `RoostNativeDriver`。同一连接只选一种路径。

### 低层适配 RoostConnection

`Roost.Unity.RoostConnection` 在 Unity 主线程上 Attach 会话。`Update` 每帧最多拉取配置数量的推送，然后触发 `PacketReceived` / `Disconnected`。网络线程不访问 Unity 对象。

- Detach 或销毁时关闭自己的会话。替换会话时清掉旧连接的队列。
- PB、Sync、Lockstep 的解码和游戏对象的修改，由主线程上的事件处理者完成。
- Lockstep 异步消费必须串行 await，不能直接挂并发的 async void 事件处理。

### 其他引擎

目前没有 Godot 或 Unreal 插件。

- Godot .NET 可以复用纯 C# 库，主线程适配要自己补。Lockstep 也复用纯 C# 库。
- Godot GDExtension 和 Unreal 优先用共享的 C++ 实现（见下文“Native C++ 共享网络核心”），用同一份金样核对。
- 引擎跑在浏览器里时只有 C# 路线：Unity WebGL，经上文的 WebSocket 传输和 `PumpDriven`。不用引擎的网页用 TS SDK。

## 本地验证与金样

```sh
go test -race ./client/wire ./framework/sync/frame ./robot/... ./codegen/internal/protocol -count=1
dotnet run --project client/dotnet/Roost.Client.Tests -- client/spec/packets.json
go test ./codegen/internal/roost -run '^TestClientSDKAgainstGeneratedPlayerTCP$' -count=1 -v
# 或者一条命令跑上面两条 C# 验证（缺 dotnet 时打印 SKIP 并以 0 退出）：
./scripts/test-client-dotnet.sh
```

改协议、Sync 或 Lockstep 时要跑 `scripts/test-client-dotnet.sh`。它缺 dotnet 时打印 SKIP，这不算 C# 通过。设 `ROOST_REQUIRE_DOTNET=1` 时缺 dotnet 以 1 退出。pretag 只跑其中的金样与自测，CI 的 `client-dotnet` job 跑这个脚本的全部内容，缺 dotnet 即失败。

### 测试程序的参数

`Roost.Client.Tests` 只接受五种参数形式，其他参数会打印用法并以 2 退出：

| 参数 | 用途 |
| --- | --- |
| `<packets.json>` | 金样与自测 |
| `<packets.json> <host> <port>` | 金样与自测之后连指定地址上的生成工程 TCP 服务，供生成工程测试驱动 |
| `<packets.json> cross-gate <gateAPort> <gateBPort> <requestId> <responseId>` | 跨 Gate 放弃握手，只供 gateway 包的用例驱动 |
| `<packets.json> websocket <ws-url> <requestId> <responseId> <pushId>` | 经 WebSocket 连玩家接入，只供 gateway 包的用例驱动，见上文“C# 经 WebSocket 连玩家接入” |
| `<packets.json> websocket-gate <ws-url> <requestId> <responseId>` | 经 WebSocket 连 Gate，只供 gateway 包的用例驱动 |

### 跨 Gate 放弃握手

`scripts/test-client-dotnet.sh` 在金样与自测之后，会跑 `infra/network/gateway` 的 `TestAcrossGatesTheCSharpClientThatAbandonsAHandshakeKeepsItsNewerConnection`。它在同一进程里起两个独立的 Gate 和一个 Game（用进程内 NATS 替身），用真实的 C# 进程依次完成下面的步骤，步骤之间用标准输入输出做屏障：

1. 在 Gate A 上发起握手，旧 Bind 停在 Game 的鉴权里。
2. 放弃这次握手，转连 Gate B，完成握手并答完一个请求。
3. 放行旧 Bind 后，断言新绑定仍在、新连接仍能应答。

运行库不带连接代号时，这条用例会失败。

### 生成工程测试

生成工程测试需要 .NET 10 SDK。测试程序的目标是 net10.0，运行库仍是 netstandard2.1。缺 SDK 时测试明确 skip，这不算 C# 通过。

测试在私有生成工程里执行：

- 真实 TCP 鉴权 → 生成 PB 编解码 → 并发请求 → raw Sync 推送。
- Match → TCPSender → C# 输入、Hash、主动制造缺口 → 可靠追帧。
- 现有的 TCP / Scene race 场景。

重新生成后，托管目录必须字节不变。

### 协议金样

`client/spec/packets.json` 由 Go 正式的 wire、frame、entitysync 和 lockstep 编码器生成。C# 消费它并验证：

- 64 位身份。
- frame / SubjectUpdate。
- Command / C7。
- 与 robot 一致的输入链 hash。
- C9 v2 的各种原因。
- CA 01 两块重组，包括 SHA-256 和最高位为 1 的 uvarint64 状态 hash。
- 重新封包。

只有协议有意变化时，才执行下面的命令并检查差异。普通回归不能自动更新期望。

```sh
go test ./client/wire -run TestClientProtocolGolden -update
```

### Lockstep 的 TCP 发送

TCP 发送会检查 fctx 当前的执行位置。在业务 worker 上调用时，它在解析地址、建 socket 之前返回 `ErrBlockingInBusinessWorker`。

`Match.Tick` 含同步网络 I/O，必须由 Entity 锁之外的比赛单一所有者驱动：

- 不能放进 Nest 的快 handler 里等 socket。
- 不能临时换一个 goroutine 绕过标记，却并发访问 Match。

Nest 这边只负责把命令转交给已配置的比赛所有者，或调用它。

### Gate + 生成 game-demo 联合验证

```sh
bash scripts/test-gate-client.sh
```

脚本自动创建独立的本机 NATS，生成并启动验证宿主，编译 `Roost.Client.Demo`，然后验证业务 PB 请求 / 应答、真实 DAO PB 全量 / 增量、删除通知与重连。消息 ID 同样来自生成器，C# 不手写编号。

它是可运行的接入参考和联合测试。存储投影、账号票据和生产部署的边界，见 [GATEWAY](../docs/networking/gateway.md) 的“生成工程与标准 C# 客户端联合链路”一节。

## Native C++ 共享网络核心

[client/cpp](cpp/README.md) 提供 C++17 核心、C ABI、Unity 托管绑定和 UE 外部库接线。它支持业务 PB、EntitySync Full / Delta / Remove、Lockstep 追帧与快照恢复、场景时间域、通知与取消，以及可选的重连。

网络线程独占 socket，消费线程派发业务回调。网络 ABI 2 要求库和绑定一起更新。具体能力、可选的 Protobuf 依赖和各平台的状态见 native 手册。


## 限制

### 同步与连接

- `EntityViews` 默认容量 10000 个对象，这个值没有按具体项目验证过。按项目实际负载验证，需要时用 `GameClient` 构造参数 `maxEntities` 调整。
- 托管路线（C# `TcpSession`）没有做过 Unity Player 和 WAN 的容量压测。native 路线验证过的解码容量不能套用到托管路线。
- `framework/sync/nettransport` 的 UDP/KCP/QUIC channel 管理不在这套 RS v2 封包的范围内，各传输的公网 TLS 也没有统一。要用这些传输时，自己确认帧格式和加密方案。

### WebSocket 与网页

- WebGL 页面停止 `Pump`（加载卡住主线程、切到后台）超过服务端 `idle_timeout`（缺省 90s）会被断开。恢复后只能靠 `AutoReconnect` 用新票据重连，并重新收 Full。
- 在 Unity WebGL 上用开房间 SDK 时，游戏不调 `Pump` 就不发心跳：成员超过 relay 的 `idle_timeout`（30s）、房主超过 `host_idle_timeout`（2s）会被断开，恢复 `Pump` 后靠重连回来。
- Go robot 的 `ws` 拨号器只对测试里的 WebSocket 回显端点跑过，没有对 game 或 Gate 的 WebSocket 接入跑过。用 robot 压测 WebSocket 接入前，先自己确认能连通。
- TS SDK 还没有自身视图同步（Sync 推送交给 `unhandledPush`）、配置表读取、Lockstep 和小游戏传输。需要这些的项目暂时用 C# 客户端或自己补。

### 平台与引擎

- C++ 客户端不支持 WebSocket；连接玩家 Gate 可用原 TCP 或 Dual（TCP / KCP / Hybrid）。
- C++ 客户端没有地形实现，Unreal 和 GDExtension 接可编辑地形要自己写。
- `RoostSceneTime`、`RoostConnection` 的缺口关闭和 `GameClient` 的销毁边界只在 .NET 测试里跑过，没在 Unity Editor 或 Player（含 IL2CPP）里实跑。上线前在目标平台上自己验一遍。
- `RoostClientDriver` 只在 Unity WebGL 构建里经 WebSocket 跑过。经 TCP 连服、桌面和移动 Player 没有跑过，用这些路线时要自己验证。
- C# 快照恢复只在本机 .NET 10 测试中运行过，没有在 Unity 编辑器或 IL2CPP 平台上实测，在这些平台上线前要自己验证。
- 地形 SDK 没有在 Unity Editor、IL2CPP 或移动设备上运行过。上线前要在目标平台自己验证。
- Unity WebGL 经 WebSocket 联机只在 Chromium 内核浏览器和 Unity 编辑器里跑过。Safari、Firefox 和移动浏览器没有测过，上线前要自己在目标浏览器上跑一遍 GateSmoke。
- TS SDK 只在 Chromium 内核浏览器里跑过冒烟。Safari、Firefox、手机浏览器和微信、抖音小游戏没有测过。
- 本机 .NET 测试只覆盖托管代码，引擎里的行为要在目标引擎上另行验收。C# 测试也覆盖不到 C++ 实现，C++ 要单独验证。

### Lockstep

- Lockstep 走 TCP 有队头阻塞，框架不提供 UDP 级的延迟保证。对延迟敏感的玩法要按 TCP 的表现评估。
- Lockstep 命令走 Notify，服务器不回成功 ACK。需要客户端看到拒绝结果时，业务自己定义 PB 响应。
- SDK 不自动重传输入，也不内置无包计时重试和比赛超时。长时间收不到包时，由调用方用自己的计时器调 `RequestCatchupAsync`。
- 服务端历史缺省只保留最近 3600 帧。没有配置快照来源时，超出窗口的会话收到恢复失败通知后只能踢出或开新局。
- 没有传 `restore` 时重连不提供游戏快照，也不会自动跳帧。业务要先做好恢复或重放准备再消费。
- `FrameHasher` 证明不了游戏状态一致。定点计算、随机种子、配置一致性和作弊裁决仍由业务实现。

### 地形

- Android 的 StreamingAssets 在 apk 里，不能用 FileStream 打开地形包。要先读成字节，再调 `TerrainPack.Open(ReadOnlyMemory<byte>)`。
- 渲染网格的三角形在 1m 格内是平面，而 `Height` 是双线性插值，格内的点可能差几厘米。落地、站立高度这类要与服务端一致的判定用查询，不要用渲染网格。
- `TerrainShore.ContainsWater` 只是视觉分类，判水要用查询。
- 按视距 `Unload` 再 `LoadBase` 得到的是原始块。直到这一块重新进入地形 Interest、收到全量为止，显示上会先是原始地形，再跳到改过的样子。要避免的话，业务自己保留“块 → 最后一份覆盖块”的缓存，在 `LoadBase` 之后补 `SetOverlay`。
- C# 侧没有 `TerrainEdit` 的现成封装，要按生成的协议类型自己写请求。
