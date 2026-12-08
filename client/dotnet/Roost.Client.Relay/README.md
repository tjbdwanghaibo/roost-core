# Roost.Client.Relay

开房间场景的 C# 客户端 SDK。这类游戏里房主的客户端就是 host，服务器只负责转发。`LobbyClient` 调 lobby 的 HTTP 接口建房、加入、离开，`RelayClient` 经 TCP 或 WebSocket 连 relay 收发帧，并处理换 host。

用 Unity 或 .NET 做开房间玩法时读这篇。Go、C#、TS 三份 SDK 的共同做法见 [client/README](../../README.md) 的“开房间 SDK（lobby + relay）”一节。

程序集面向 `netstandard2.1`，开了可空引用，警告即错误。和 `Roost.Client` 一样不带第三方依赖，lobby 的 JSON 用内置的最小读写。

## 建房、连接和收发

```csharp
var lobby = new LobbyClient("https://lobby.example.com", gt2);
var ticket = await lobby.CreateRoomAsync(new CreateRoomRequest { Game = "party", Mode = "duel" }); // 成员用 JoinRoomAsync
var client = new RelayClient(lobby, new RelayClientOptions { Game = "party", ReconnectAttempts = 5 });
client.GameFrame += frame => { /* 房主：frame.Slot 是成员槽位；成员：来自房主 */ };
client.RoomFrame += frame => { };
client.MemberJoined += member => { };            // 只有房主收到
client.Disconnected += d => { };                 // d.Reconnecting 为 false 是最后一条
var welcome = await client.ConnectAsync(ticket); // relay 拒绝时 RelayClosedException
// 引擎主线程每帧：client.Pump();
client.SendGame(RelayCodec.All, 101, payload);   // 房主：全体或某个槽位；成员：只到房主
client.SendRoom(3, 7, chat);
client.Kick(3); client.Mute(3, true);            // 只有房主，否则 InvalidOperationException
var left = await client.LeaveAsync();            // relay 上发 Leave、再经 lobby 离开、Dispose；left.RoomGone：房间早就不在；只断开用 Dispose
```

### 普通房可选的定向短头（SH1）

`RelayClientOptions.ShortHeader` 缺省为 `false`。设为 `true` 且普通房的建房或加入票据带有 `short_header: true` 时，SDK 在 Welcome 后自动发送一次 RS Offer。`ConnectAsync` 不等待 Accept，等待期间仍可正常收发 RS。收到本连接的有效 Accept 后，非零目标的小 Game / Room 帧自动使用短头；广播、控制和超过短头上限（至多 65536 字节）的合法正文仍用 RS。玩法不需要更改 `SendGame` / `SendRoom`，也不要用 `SendControl` 发协商码。重连从 RS 重新开始。DL1 房间（包括它的 Room 社交通道）不协商 SH1。

## DL1：意图、权威操作与状态

普通房间不设 `Delivery`，沿用 rt1、`SendGame` 及原换主流程。扩展房的 `CreateRoomRequest.Delivery` 与 `JoinRoomRequest.Delivery` 填游戏在 Lobby 注册的 `DeliveryPolicy.Session` 或 `DeliveryPolicy.Recoverable`。不匹配即报错，不回落到旧通道。建房或加入得到的 `RoomTicket` 原样交给 `ConnectAsync`；SDK 发送 `DL1\n` + rt2 票据，继承票据的实例身份与接管代次。`SendRoom` 仍是没有交付保证的社交消息。

```csharp
client.OnDelivery((handle, message) => {                 // 只由 Pump 在游戏线程调用
    switch (message.Kind) {
        case DeliveryKind.Event:
            // 以业务 ID 幂等；持久玩法把效果与这个游标一起提交。失败或只放进工作队列要返回 false。
            return game.ApplyEvent(message.Meta.Stream, message.Meta.Cursor, message.Meta.Request, message.Body);
        case DeliveryKind.Latest: case DeliveryKind.Delta:
            return game.ApplyState(message);             // true 才更新本地已应用版本
        case DeliveryKind.Checkpoint:
            return game.RestoreCheckpoint(message);
        case DeliveryKind.Receipt:
            game.ShowResult(message.Meta);               // committed/admitted/gap/...；非应用确认
            break;
    }
    return false;
});
await client.ConnectAsync(ticket);
var delivery = client.GetDelivery();                    // 在开始异步操作前捕获；连接、角色或任期改变后失效
// 成员：一次逻辑操作的 request 在重试、查询时不变
bool wrote = delivery.SubmitIntent(requestId, 101, bytes);
// 房主可 CommitEvent、RejectIntent、SetGroup、Checkpoint；状态与提示用 PublishLatest / PublishDelta / EmitTransient。
```

`true` 的发送结果只表示本地写出；按稳定 ID 调 `Query` 查询权威结果。业务回调返回 `false`、抛错或缺席都不会推进游标；尚未应用的事件准备好后用 `handle.Resume(stream)` 从本地前缀重投。重复事件只重发已有 ACK；缺口只发 Resume，不应用后续游标。适配器若异步执行玩法，不能把“异步任务已启动”当成功，须在返回 true 前保证效果已完成且可幂等重查。

发送方自己负责的字段按 Relay 的[上行准入](../../../docs/networking/relay-delivery-wire.md#上行准入)在本地先判，规则与 Go、TypeScript 两端相同；填错时抛 `ArgumentException`，不发出，`DeliveryOutbox` 也不接纳。例如：Intent、Event、Query 没有 request，发布没有 msg，Event 没有 stream 或 `from` 与 `intentRef` 只填了一个，Latest、Delta 没有 key 或 version，Delta 的 base 为 0 或不小于 version，`after` 没有同时配单席 `target` 和具名流（广播或组的状态不能带 `after`，各席的流序号互不相同），Transient 的 ttl 为 0 或超过 60000 毫秒，组没有名字，`RejectIntent` 缺席位或意图 ID，名字超过 128 字节或带控制字符，同时给 `target` 和组，用保留流 `authority` 发布，检查点没有正文。正文超过 384 KiB 属于大小类失败，抛 `InvalidDataException`。

已经收到、还没 `Pump` 到的帧不会因为后面跟着换主或断线而丢：它们仍按到达顺序交给回调，排在 `HostChanged`、`Disconnected` 通知之前，`committed` 这类回执照常送达，事件应用后照常记进度。这时回调拿到的 handle 已经失效，写不出去；应用后的确认由 SDK 经当前连接发出，没有连接时留到重连后补。只有 `Dispose`、换了席位或恢复了另一份存档之后，旧连接上剩下的帧才丢弃。过期候选的检查点与权威尾段不再交付。

入席和重连都发现当前有权读取的流，遇 `resume_required` 从该流**本地**已应用游标（未知为 0）追赶。房主换了（`HostChanged`）之后也重新发现一遍。relay 点名一条流时，SDK 除了续读，还把这条流本地游标的确认在新连接或新任期上补发一次（上一次发的可能没被收下）。同一游标的自动续读只发一次；`handle.Resume(stream)` 是显式请求，每次都发。重连不继承状态基线；Delta 缺已应用基线时请求 `NeedFull`，带上那份状态的受众。自己调 `NeedFull` 时把收到的 `Target` / `Group` 填进同名参数：同一个 msg、key 既发给组又发给单席时，relay 靠它分清补哪一份。保存玩法时配套 `CaptureDeliveryProgress()`，恢复同一份玩法时在连接前 `RestoreDeliveryProgress(...)`；自行隔离不同账号的存档。进程内重连只续同一实例、同一席位的进度；游标不是玩法存档。

候选通过检查点和连续权威尾段恢复，只有对应 `caught_up` 与已应用进度相同，`Ready(cursor)` 才能发出（`AutoHostReady` 也必须等同一证明）。收到 `HostChanged` 才能发布权威操作。`HostReady`、裸 DL1 控制帧或旧游戏通道不能绕过该条件。权威尾段分页下发时，SDK 在整页应用完之后从自己的恢复游标要下一页（`resume_page`）；`caught_up` 的边界比已应用进度靠前时，从恢复游标再要一次，这条回执不交给回调，也不算恢复证明。relay 只认最近一次边界上的 `Ready`：候选自己对恢复流 `Resume` 之后，要等 relay 重新给出边界才能再 `Ready`（之前那次可能被答 `not_ready`），每次证实的边界都可以再发一次；relay 对越界的 Resume 只答 `gap`，原边界照旧有效。

`DeliveryFrameBytes` 缺省 64 KiB（与 Relay 的配置一致，同时受 `MaxPayloadBytes` 限制）。超单帧只有 Latest/Checkpoint 支持有序 SHA-256 分片，硬限 384 KiB，组装限时 5 秒；失败不发部分内容给玩法。其余消息不能借分片超限，发送时抛 `InvalidDataException`。`DeliveryOutbox` 入队时按同一规则检查，发不出去的大小当场抛出，不进队列。详见 [DL1 线规](../../../docs/networking/relay-delivery-wire.md)。

## 线程和 Pump

网络在后台线程收发。所有通知只由 `Pump` 在调用它的线程上派发，这一点和 `GameClient` 相同。回调里抛出的异常交给 `Error` 事件。

`Send*` 可以从任意线程调用。没有连接或写失败时返回 false。

没派发的通知积压超过 `MaxPendingEvents`（缺省 65536）时，SDK 断开连接。`Dispose` 之后不再有通知。

Unity WebGL 上改用单线程调度 `PumpDriven`，见下面的“Unity WebGL”。

## 处理 lobby 错误

lobby 返回的错误抛 `LobbyException`，带 `Status`、`ErrorName`、`Code`、`IsTemporary` 四个属性。被踢的账号再 join 会拿到 403，`Code == LobbyErrorCode.Kicked`。

## 离开房间

`LeaveAsync` 依次在 relay 上发 `Leave`、经 lobby 离开、`Dispose`，返回 `RelayLeaveResult`。只想断开不离开房间，直接调 `Dispose`。

lobby 答 `RoomNotFound` 时，`LeaveAsync` 也算离开成功，不抛异常，`RoomGone` 为 true。这表示房间已经关了或过了寿命，最常见的情况是自己是最后一个人，relay 收到 `Leave` 后随即关了房。正常让出席位时 `RoomGone` 为 false。其余 lobby 错误照常抛出。三份 SDK 在这一点上一致。

直接调 `LobbyClient.LeaveRoomAsync` 时，`RoomNotFound` 仍会抛出。

## 心跳和重连

这部分与 [Go 版](../../relay/README.md) 相同：

| 项目 | 选项 | 缺省 |
| --- | --- | --- |
| 成员 Ping 间隔 | `PingInterval` | 10s |
| 房主与候选 Ping 间隔 | `HostPingInterval` | 600ms |
| 读超时（一帧都没收到就当断线） | `ReadTimeout` | 30s |
| 自动重连次数 | `ReconnectAttempts` | 0（不自动重连） |

断线重连和 `RejoinAsync` 都先调 lobby 的 join 拿新令牌，再连 relay，所以开局后掉线也能回到原座。重连时 lobby 答 `LobbyRejected` 就停止，答 `LobbyUnavailable` 按退避再试。拿到的票据不是原房间实例的延续（实例变了、接管代次变小、任期倒退）时也立即停止。

relay 停机（`Closed{Shutdown}`）时，可接管房（`DeliveryPolicy.Recoverable`）按 `ReconnectAttempts` 重连，由 lobby 指到接手的 relay；普通房和会话房不重连。

读超时由心跳任务检查，不依赖 `ReadAsync` 的取消，因为在 Unity Mono 上取消不一定生效。

扩展点是 `OnControl` 和 `SendControl`。`OnControl` 给某个控制帧操作码注册回调，这个操作码的每一帧都经 `Pump` 交给它，内置处理过的操作码先做内置处理。SDK 不认识、也没注册回调的操作码直接丢弃。`SendControl` 发控制帧。

## 换 host

```csharp
var options = new RelayClientOptions { Game = "party", SnapshotState = () => game.HostOnlyState() }; // 当房主时每 3s 推一次
client.OnYouAreHost(e => { game.TakeOver(e.Source, e.State, e.Members); client.HostReady(e.Epoch); }); // 或 AutoHostReady = true
client.OnHostChanging(epoch => { });             // 发给房主的帧被丢了；SDK 不重发，游戏决定
client.OnHostChanged(e => { });                  // 全体：新房主就绪
client.OnHostResumed(e => { });                  // 成员：房主在宽限期内回来了
client.OnYouAreMember(epoch => { });             // 被换下的旧房主、超时的候选
client.OnRejected(r => { });                     // 快照 / 转交被拒
client.Transfer(3, handoff); client.SetSuccessors(new uint[] { 3, 2 }); client.Snapshot(state); // 只有房主
var role = client.Role;                          // Slot、IsHost、IsCandidate、HostSlot、Epoch
client.SetForeground(false);                     // 成员：切到后台（Unity 在 OnApplicationPause 里调）；换 host、重连后 SDK 自动重发
client.OnMemberPresence(p => { });               // 房主：成员的前台状态；要不要据此 SetSuccessors 由游戏决定
```

所有换 host 回调都经 `Pump` 派发。

下面这些规则与 [Go 版](../../relay/README.md) 相同：

- 角色：Welcome 带着房间此刻的 epoch，所以 `Role.Epoch` 一进房就是对的。
- 快照 seq：新房主接着上一份的 seq 往上编，且不低于 `epoch << 32`。
- 压缩：缺省 `RelayCompressors.Deflate`，与 Go 的 `relay.Deflate` 互通。实现 `IRelayCompressor` 可以换成 LZ4 或 zstd，见下面的“接入自己的 zstd 或 LZ4”。
- 压缩方式标识：线上格式是 `[Id 1B][压缩后的字节]`。内置的 None 和 Deflate 谁都解得开。标识不认识时，`RelayYouAreHost.StateError` 是 `RelayUnknownCompressionException`；标识对但内容坏了，是 `InvalidDataException`。
- 前台上报：`SetForeground` 发出前台状态，房主经 `OnMemberPresence` 收到。收到 HostChanged 和每次连上之后，SDK 自动重发。C# SDK 不自动排候选顺序。
- 收帧上限：`MaxPayloadBytes` 要不小于 relay 的 `max_payload_bytes`。实际的收帧上限还要装得下 YouAreHost（见 `SnapshotMaxBytes`），取两者的大值。
- 踢离线座位：房主可以踢已离线的座位，这时会收到这个槽位的第二条 `MemberLeft{Kicked}`。

和 Go 版的差别：

- 定时快照在 `Pump` 里调 `SnapshotState` 向游戏要状态。
- 开了 `AutoHostReady` 时，SDK 在 `OnYouAreHost` 回调返回之后回 HostReady，这一步也在 `Pump` 里。
- `SetForeground` 没有连接时返回 false，但状态仍会记下，连上后发出。

### Snapshot 和 Transfer 的结果

`Snapshot` 返回 `RelaySnapshotResult`：

| 结果 | 含义 |
| --- | --- |
| `Sent` | 已发出 |
| `TooSoon` | 离上一份不到 `SnapshotMinInterval`，没有发出 |
| `NotConnected` | 没有连接，或写失败 |
| `Stale` | 这一份已过时，没有发出，也不占 seq。原因是压缩期间换了连接或房主任期，或者比它晚发起的一份已经先发出了 |

`Transfer` 返回 `RelayTransferResult`：

| 结果 | 含义 |
| --- | --- |
| `Sent` | 已发出 |
| `NotConnected` | 没有连接，或写失败 |
| `Stale` | 压缩交接数据期间换了连接或房主任期，没有发出 |

两者在调用者不是房主时抛 `InvalidOperationException`，压缩后超过 `SnapshotMaxBytes` 时抛 `ArgumentException`。DL1 房换主靠检查点，`Transfer` 的 handoff 必须为空，否则抛 `InvalidOperationException`；先 `Checkpoint` 再转交。

定时快照在向游戏要状态之前就记下当时的任期。可以从多个线程并发调 `Snapshot`，以发起顺序为准，后发起的胜出。快照规则的完整说明见 [RELAY](../../../docs/networking/relay.md)“换 host”一节里的“快照”。

`Transfer` 发出的帧带着这一任期的 epoch。帧发出后、到达 relay 前任期又变了的话，relay 回 `Rejected{StaleEpoch}`，经 `OnRejected` 通知。

## 接入自己的 zstd 或 LZ4

SDK 不带第三方压缩库。要用 zstd 或 LZ4，由游戏自带库，实现 `IRelayCompressor`，`Id` 取 2～255。房间里每个客户端都要配上同一个压缩器。

下面的代码也是 `Roost.Client.Relay.Tests` 里的一个用例。`IZstdCodec` 是代表库的接口桩：

```csharp
/// <summary>代表游戏自带的 zstd 库（例如 ZstdSharp 的 Compressor / Decompressor）；SDK 不带它。</summary>
public interface IZstdCodec
{
    byte[] Wrap(ReadOnlySpan<byte> data);
    /// <summary>解压，至多解出 maxOutput 字节（库自己能限就在库里限）。</summary>
    byte[] Unwrap(ReadOnlySpan<byte> data, int maxOutput);
}

/// <summary>把它接成 IRelayCompressor。Id 取 2：0、1 归内置的 None 与 Deflate，LZ4 照样接、取 3。</summary>
public sealed class ZstdRelayCompressor : IRelayCompressor
{
    private readonly IZstdCodec codec;
    public ZstdRelayCompressor(IZstdCodec codec) { this.codec = codec; }
    public byte Id => 2;
    public byte[] Compress(ReadOnlySpan<byte> data) => codec.Wrap(data);
    public byte[] Decompress(ReadOnlySpan<byte> data, int limit)
    {
        var output = codec.Unwrap(data, limit + 1);
        if (output.Length > limit) throw new InvalidDataException($"Inflated relay state exceeds {limit} bytes.");
        return output;
    }
}

var client = new RelayClient(lobby, new RelayClientOptions { Game = "party", Compressor = new ZstdRelayCompressor(codec) });
```

deflate 和 zstd 在真实状态上的耗时与大小差多少，我们没有测过。要不要换，先拿自己的状态量一下再决定。

## 选择传输：TCP 或 WebSocket

连接抽象成公开接口 `IRelayTransport`：

| 成员 | 作用 |
| --- | --- |
| `ConnectAsync` | 连到 relay |
| `Send` | 发一整帧 |
| `ReceiveAsync` | 收字节 |
| `Dispose` | 关闭连接 |

详细约定见接口的注释。

`RelayClientOptions.Transport` 决定向 lobby 要哪种地址，缺省 `Tcp`。断线重连沿用同一种。传给 `ConnectAsync` 的票据也要用同一个 `Transport` 向 lobby 要，即 `CreateRoomRequest` 或 `JoinRoomRequest` 的 `Transport`。地址对不上时抛 `ArgumentException`。

```csharp
var ticket = await lobby.CreateRoomAsync(new CreateRoomRequest { Game = "party", Mode = "duel", Transport = RelayTransport.Ws });
var client = new RelayClient(lobby, new RelayClientOptions { Game = "party", Transport = RelayTransport.Ws });
await client.ConnectAsync(ticket);               // 经 ws:// / wss:// 连 relay；重连也向 lobby 要 ws
```

SDK 自带两种实现：

| 实现 | 说明 |
| --- | --- |
| `TcpRelayTransport` | 缺省 |
| `WebSocketRelayTransport` | 基于 `System.Net.WebSockets.ClientWebSocket`，给 Unity 编辑器和非 WebGL 平台用，不增加依赖 |

`WebSocketRelayTransport` 的行为：

- 发送时一帧一条二进制消息。`ClientWebSocket` 只能一条一条发，所以 `Send` 先把帧放进队列，由一个发送任务按顺序发出。
- 单条消息超过 `WriteTimeout` 没发完，或队列积压超过 `WebSocketRelayTransport.MaxPendingBytes`（16 MiB），就断开连接。
- 接收时按字节流拼帧，不假设一条消息就是一帧，与 TS 版相同。relay 一侧也按字节流读，几帧拼在一条消息里照样能读。

要用自己的实现，设置 `TransportFactory`。每次连接和每次重连都会新建一个实例。

## Unity WebGL

浏览器里没有套接字，`ClientWebSocket`、`TcpClient` 和 `HttpClient` 自带的网络都用不了，这是 Unity 文档说明的平台限制。线程池和计时器也不运行：`Task.Run`、`Task.Delay`、`SemaphoreSlim.WaitAsync(超时)`、`CancelAfter`，以及 `ConfigureAwait(false)` 之后的续行都不会执行。

所以 WebGL 上有三样东西要换。替换实现随 Unity 包（`client/unity`）提供，由 `scripts/client/build-unity.py` 打包。游戏调 `RoostPlatform` 就行，不用自己拷代码：

```csharp
// 所有平台同一份代码：WebGL 上 RoostPlatform 换成浏览器 WebSocket、Ws、PumpDriven 与 UnityWebRequest；其他平台原样
var options = RoostPlatform.Configure(new RelayClientOptions { Game = "party", Transport = RelayTransport.Ws, ReconnectAttempts = 5 });
var lobby = RoostPlatform.CreateLobby(lobbyUrl, gt2);
var client = new RelayClient(lobby, options);   // 建房 / 加入请求的 Transport 填 options.Transport
// MonoBehaviour.Update：先收字节，再 Pump（心跳、超时、重连退避都在这里）
RoostPlatform.Poll();
client.Pump();
```

`RoostPlatform` 替你换掉的三样：

1. 调度：`RelayClientOptions.PumpDriven = true`。WebGL 上必须打开。缺省为 false，其他平台的行为不变。
   打开后 SDK 不用线程池和计时器。读循环在调用 `ConnectAsync` 或 `RejoinAsync` 的线程上启动，也就是主线程。所有等待都回到调用者的上下文。心跳、读超时、连接超时、重连退避都由 `Pump` 按时钟检查。`Pump` 开头先做一轮检查，这一轮不计入 `budget`。
   这时只能在主线程上调 `RelayClient` 的方法。`LobbyClient` 也要以 `pumpDriven: true` 构造，否则 `RelayClient` 构造时抛 `ArgumentException`。
2. lobby 的 HTTP：`ILobbyHttp`。`LobbyClient` 发请求的方式抽成了这个接口：`SendAsync(method, url, bearer, jsonBody, cancellation)` 返回状态码和正文。4xx 和 5xx 照常返回，只有网络错误抛异常。缺省实现是 `HttpClientLobbyHttp`。WebGL 上用 `UnityWebRequest` 实现，即 Unity 包里的 `UnityWebRequestLobbyHttp`。
3. 传输：用浏览器 WebSocket 实现的 `IRelayTransport`。C# 一侧是 Unity 包里的 `BrowserWebSocket`，与连玩家接入共用。JS 一侧是 `Runtime/WebGL/RoostWebSocket.jslib`：收到的二进制消息排进字节队列，C# 每帧轮询，不从 JS 回调 C#。

本程序集不依赖 Unity，所以不带这几样实现。

### 不 Pump 会怎样

加载场景时主线程卡住，或者切到后台时浏览器停了 Unity 的循环，`Pump` 就不会被调用。这期间 SDK 不发心跳、不判超时、不重连。

- 成员超过 relay 的 `idle_timeout`（缺省 30s）没有发出帧，会被 relay 断开，原因是 `Closed{idle_timeout}`。
- 房主受 `host_idle_timeout`（缺省 2s）约束。主线程卡住超过 2s 就被断开，进入宽限期（缺省 5s）。宽限期内恢复 `Pump` 并重连回来，仍然是房主，成员会收到 `OnHostResumed`。否则 relay 换 host。

恢复 `Pump` 之后，先收到 `Disconnected{Reconnecting}`，再按 `ReconnectAttempts` 重连回来。`ReconnectAttempts` 为 0 时只收到最后一条 `Disconnected`，需要自己调 `RejoinAsync`。`ConnectAsync` 的连接超时同样只在 `Pump` 时检查。

在 Unity 上的运行结果见 [unity-webgl-smoke](../unity-webgl-smoke/README.md)。

## 测试

```sh
source ~/.roost-it/roost-dataengine-it/env.sh
dotnet run --project client/dotnet/Roost.Client.Relay.Tests
dotnet build-server shutdown
```

需要本机有 Go 工具链。测试程序会自己执行 `go test -c ./client/relay`，再以 `ROOST_RELAYPEER_SERVE=1` 把这个二进制起成对端进程。对端里跑的是真实的 relay 和 lobby。

测试分几部分：

- 编解码：核对 [relay-packets.json](../../spec/relay-packets.json) 的金样和拒绝规则。
- WebSocket 拼帧：经 `TransportFactory` 接一个假的消息型连接，核对接收按字节流拼帧（两帧一条消息、一帧拆两条、包头被切开），发送一条消息一帧。
- 本地模拟 relay：用本地 `TcpListener` 扮演 relay，核对不认识的操作码和换 host 的各条规则，发经 SDK 的公开方法，收经分发路径。
- 真实对端：TCP 和 WebSocket 各起一个对端，各跑一遍全部用例。覆盖 lobby 错误，建房、加入、游戏通道往返、房间通道直达、禁言、踢人、离开、改状态，最后一人离开，断线重连，以及换 host（转交、断线后候选拿快照、宽限期内回来、候选顺序、快照节奏、定时快照、房主心跳、重连遇到 lobby 拒绝或不可用、开局后重连与踢离线座位）。WebSocket 一轮另外核对向 lobby 要 ws 再连上，以及令牌与 Ping 拼在一条消息里 relay 照样能读。另有一个 `ROOST_RELAYPEER_WS=0` 的对端，核对 lobby 对 ws 请求答 `no_relay`。
- 单线程（`SingleThread.cs`）：对端的 relay `idle_timeout` 改成 2s（经 `ROOST_RELAYPEER_IDLE_MS`）。测试用一个专用线程，加一个只在这个线程上执行的 `SynchronizationContext`，TCP 连接和 lobby HTTP 像浏览器桥接一样只在轮询里完成。续行从别的线程投回来，或 SDK 在别的线程上调传输和 HTTP，都记为违规。先关着 `PumpDriven` 确认探测器抓得到违规，再开着 `PumpDriven` 跑建房、加入、收发、心跳撑过 idle、断网重连、不 Pump 被断开后恢复重连、转交房主、连接超时、离开，要求全程零违规。

可用的环境变量：

| 变量 | 作用 |
| --- | --- |
| `ROOST_RELAY_TESTS_ONLY=<名字片段>` | 只跑名字含这个片段的真实对端用例。名字形如 `[ws] room lifecycle`、`[single-thread]` |
| `ROOST_RELAY_SINGLE_THREAD_OFF=1` | 单线程用例关着 `PumpDriven` 跑，用来确认它们会失败 |

Unity 上怎么跑见 [unity-webgl-smoke](../unity-webgl-smoke/README.md)。

## 限制

- 换 host 期间（`OnHostChanging` 之后）发给房主的帧会被丢弃，SDK 不重发。要不要补发由游戏决定。
- C# SDK 不会按前台状态自动排候选顺序。需要的话，游戏根据 `OnMemberPresence` 自己调 `SetSuccessors`。
- 开了 `PumpDriven` 后，不调 `Pump` 就没有心跳、超时检查和重连。按 relay 的缺省值，成员 30s、房主 2s 不 Pump 就会被 relay 断开，恢复 `Pump` 后靠重连回来。
- 开了 `PumpDriven` 后，只能在主线程上调 `RelayClient` 的方法。
- 自带的 zstd 或 LZ4 库在 Unity 上能不能用，要游戏自己在 Unity 里验证。
- Unity 编辑器（Mono）上 TCP 和 WebSocket 都实际跑通过。桌面播放器上没有运行过。
