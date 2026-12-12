# @roost/client：浏览器 TS SDK

`@roost/client` 是 Roost 的浏览器客户端 SDK。网页游戏用它连玩家接入（Gate 或 game 的玩家入口），收发 protobuf 业务消息，也可以用 lobby + relay 开房间、在页面里当房主。写网页客户端、接入 Gate 或做房间玩法时读这篇。

C#、Go、TS 三份 SDK 的共同说明见 [client/README](../README.md)，帧格式与 [client/wire](../wire/) 相同。

## 安装

SDK 不发到 npm。在仓库里打包，再放进游戏工程：

```sh
cd client/ts && npm ci && npm run build && npm pack
```

得到的 `roost-client-<版本>.tgz` 放进游戏工程。也可以直接引用目录：`"@roost/client": "file:../roost-core/client/ts"`。

用 protobuf 子路径的工程还要另装 `@bufbuild/protobuf@2.17.0`。版本必须精确一致，和导出的 `*_pb.ts` 对上，`roost client sync --lang ts` 的报告会提示这一点。

构建和测试要 node 22 以上，因为 `@bufbuild/protoc-gen-es` 2.17.0 要求 node 22。运行时没有这个要求。

## 子路径

一个包，按子路径导入：

| 子路径 | 做什么 | 运行时依赖 |
|---|---|---|
| `@roost/client/gate` | 连玩家接入（Gate / game 的玩家入口）：RS v2 帧、带连接代号的握手、心跳、超时、自动重连、请求 / 应答、推送、校时 | 无 |
| `@roost/client/protobuf` | 用 protobuf-es 生成的 schema 收发业务消息（`roost generate` 的 `client_export` 声明 `ts` 时导出 `*_pb.ts`） | `@bufbuild/protobuf` 2.17.0（peer，精确版本） |
| `@roost/client/relay` | 开房间：lobby 的 HTTP 调用（`LobbyClient`）、relay 的 WebSocket 连接（`RelayClient`，含换 host） | 无 |
| `@roost/client/web` | Web 端房主辅助（`WebHost`、Worker 里的规则循环） | 无 |
| `@roost/client` | 根路径：导出 gate、relay、web 的全部内容 | 无 |

根路径不导出 protobuf。这样只用 relay 的工程不用装 `@bufbuild/protobuf`。

## 连玩家接入（gate 子路径）

```ts
import { ConnectionState, GameClient } from "@roost/client/gate";
import { request, subscribe } from "@roost/client/protobuf";
import { MessageIds } from "./protocol/message_ids.js";          // roost client sync --lang ts 拷来的
import { ErrorCodes } from "./protocol/error_codes.js";
import { PingRequestSchema, PingResponseSchema, ScoreNoticeSchema } from "./protocol/protocol_pb.js";

const client = new GameClient({
  webSocketUrl: entry.addr,                 // 完整的 ws:// / wss:// 地址，来自 portal 进服响应（"transport":"ws"）
  autoReconnect: true,                      // 缺省 false
});
client.on("stateChanged", (state) => show(ConnectionState[state]));
client.on("reconnected", (r) => r.error ? warn(r.error) : resync());   // 重连不重发业务请求
client.on("error", (e) => console.error(e));                           // 回调里抛出的错误
subscribe(client, MessageIds.PushScore, ScoreNoticeSchema, (notice) => show(notice.score));  // 每个推送号一个订阅者

await client.connection.connect(async (signal) => (await portal.enter(signal)).ticket);   // 每次握手（含自动重连）取一次票
request(client, MessageIds.RequestPing, MessageIds.ResponsePing, PingRequestSchema, { nonce: 1n }, PingResponseSchema,
  (response) => { if (response.code === ErrorCodes.HelloBusy) retryLater(); },
  (error) => warn(error));                 // GateTimeoutError / GateClosedError / GateAbortedError / GateProtocolError
client.dispose();
```

### Connection 和 GameClient

SDK 分两层。**`Connection`** 管连接，**`GameClient`** 在它上面做业务入口：

| | 方法 | 状态 | 事件 |
|---|---|---|---|
| `Connection` | `connect(ticket \| 取票函数, signal?)`、`requestAsync`、`beginRequest`、`notify`、`probeClockAsync`、`disconnect`、`dispose` | `state`、`lastError`、`connectionVersion`、`heartbeatRoundTrips` | `stateChanged`、`reconnected`、`push`、`error` |
| `GameClient` | `subscribe`、`request`、`probeClock` | | `error`、`stateChanged`、`reconnected`、`unhandledPush` |

只要原始字节时，直接用 `Connection`，或者给 `GameClient` 的 `subscribe` / `request` 自己传解析函数。

### 回调顺序

浏览器是单线程事件循环。帧一到，就在 WebSocket 的 `message` 事件里同步分发，不需要 C# 那样的 `Pump`。

同一条 WebSocket 消息里有应答也有推送时：

- 回调形式（`GameClient.request`、protobuf 的 `request`）严格按线上顺序调用。
- Promise 形式（`requestAsync`）的后续是微任务，要等这条消息的推送都交出去之后才运行。顺序要紧的业务用回调形式。
- 在推送回调里调 `disconnect()`，这条消息剩下的帧会被丢弃。

### 选项

| 选项 | 缺省 | 说明 |
|---|---|---|
| `webSocketUrl` | 必填 | `ws://` 或 `wss://` 开头的完整地址 |
| `autoReconnect` | `false` | 连接意外断开后自动重连 |
| `connectTimeoutMs` | 10000 | 取票加握手的总时间 |
| `requestTimeoutMs` | 10000 | 请求等应答的时间。超时只取消等待，不能据此推断服务端没执行 |
| `heartbeatIntervalMs` | 15000 | 心跳间隔，从上一次应答算起。0 关闭心跳 |
| `heartbeatTimeoutMs` | 5000 | 心跳这么久没应答就当断线 |
| `maxPendingRequests` | 64 | 在途请求上限，超出直接失败 |
| `maxPayloadBytes` | 1 MiB | 单包载荷上限，收发两向都管，与 Gate 的 `max_payload_bytes` 一致 |
| `reconnectInitialDelayMs` | 1000 | 重连退避的起点 |
| `reconnectMaxDelayMs` | 30000 | 重连退避的上限 |
| `maxReconnectAttempts` | 8 | 一轮自动重连最多尝试几次 |
| `transportFactory` | `() => new BrowserWebSocketTransport()` | 每次连接新建一个传输 |

### 握手

第一帧是认证信封：`0x00 'G'` + 8 字节连接代号 + 票据。

- 票据是 1～8182 字节的 UTF-8，不能以 NUL 开头。
- 连接代号取 `max(上次 + 1, Date.now() × 10⁶)`，类型是 bigint。同一个 `Connection` 的每次握手严格递增，Gate 靠它丢弃旧连接迟到的握手。
- 握手应答必须是空的成功控制帧，否则连接失败。

### 心跳

缺省每 15s 发一次心跳，从上一次应答算起。心跳独占一个槽位，不占请求名额。`heartbeatTimeoutMs`（缺省 5s）内没有应答就当断线。

不发心跳的连接会被服务端的 `idle_timeout`（缺省 90s）断开。

### 中途断开连接

`connect()` 还没完成时调 `disconnect()` 或 `dispose()`，`connect()` 当场以 `GateClosedError` 结束，不等连接超时。在同步派发的 `Connecting` 状态监听器里调用也一样。

- 正在取票时，取票函数收到的 `signal` 会被中止。
- 还没开始取票的，不再调用取票函数。
- 调用方传入的 `signal` 已经中止时，同样不调用取票函数。

C# 的 `Connection` 行为相同：已取消就不调用取票函数。

### 重连

`autoReconnect` 开着时，连接意外断开后按退避重试：

- 从 `reconnectInitialDelayMs`（1s）开始，每次翻倍，到 `reconnectMaxDelayMs`（30s）封顶，再乘 0.5～1 的随机抖动。
- 最多重试 `maxReconnectAttempts`（8）次。
- 每次都重新取票，换新的连接代号。
- 每次尝试发一个 `reconnected` 事件，带 `attempt`、`connectionVersion`、`error`、`willRetry`。

没完成的请求在断开时以 `GateClosedError` 失败，不会自动重发。

### 校时

`probeClockAsync` / `GameClient.probeClock` 发 `RCN1` 探测，得到 `ClockSample`：本地发出和收到的时刻，服务端收到和发出的时刻。

`NetworkClock` 与 C# 用同一套算法：取往返时间最短的样本，提供 `ready`、`roundTrip`、`uncertainty`。

### 传输

gate 子路径只走 WebSocket。地址必须是 `ws://` 或 `wss://` 开头的完整 URL。

页面来源要写进 Gate 的 `allowed_origins`。这一项为空时，所有浏览器都会被拒绝。配置方法见 [GATEWAY](../../docs/networking/gateway.md) 的“WebSocket 接入”一节里限制浏览器来源的部分。

传输层是 `GateTransport` 接口（`connect` / `send` / `close` / `onData` / `onClose`），缺省实现是 `BrowserWebSocketTransport`。微信、抖音小游戏的传输以后按这个接口加，上层代码不用变。

## 收发 protobuf 消息（protobuf 子路径）

| 函数 | 用途 |
|---|---|
| `request(client, 请求号, 应答号, 请求 schema, 请求消息, 应答 schema, received, failed, signal?)` | 回调形式的请求 |
| `requestAsync(connection, …)` | Promise 形式的请求 |
| `subscribe(client, 推送号, schema, received)` | 订阅推送 |
| `notify(connection, 消息号, schema, 消息)` | 发不需要应答的消息 |

- schema 是 protobuf-es 生成的 `XxxSchema`。
- 请求消息可以是普通对象（`MessageInitShape`）。
- 64 位整数是 `bigint`。以 int64 为键的 map，键是字符串。

### 导出协议文件

服务端工程用 `roost generate` 导出：在 `client_export.languages` 里写 `ts`，详见 `roost help client`。

游戏工程再把导出的文件拷进来：

```sh
roost client sync --from <服务端> --lang ts --to <目录>
```

| 文件 | 内容 |
|---|---|
| `protocol_pb.ts` | 协议消息的 schema |
| `dao_sync_pb.ts` | DAO 同步消息的 schema |
| `message_ids.ts` | `MessageIds` 常量对象 |
| `error_codes.ts` | `ErrorCodes` 常量对象，以及 `errorCodeName` / `errorCodeMessage` |

## 开房间（relay 子路径）

relay 子路径有两部分：`LobbyClient` 用 `fetch` 调 lobby 的 HTTP 接口，`RelayClient` 管 relay 的 WebSocket 连接和换 host。Web 端房主辅助 `WebHost` 在 `@roost/client/web`，见下一节。

relay 的协议和行为见 [RELAY](../../docs/networking/relay.md)，三份 SDK 的共同说明见 [client/README](../README.md) 的“开房间 SDK（lobby + relay）”一节。

```ts
import { ALL, LobbyClient, RelayClient } from "@roost/client/relay";

const lobby = new LobbyClient("https://lobby.example.com", gt2);               // 跨域要 lobby.cors_origins 放行页面 Origin
const ticket = await lobby.createRoom({ game: "party", mode: "duel" });        // transport 缺省 ws；成员用 joinRoom
const client = new RelayClient(lobby, {
  game: "party",
  reconnect: { maxAttempts: 5 },
  snapshot: { take: () => rules.snapshot(), intervalMs: 3000 },               // 当房主时定时推快照（可选）
});
client.onGame((f) => {});            // 房主：f.slot 是成员槽位；成员：来自房主
client.onMemberJoined((m) => {});    // 只有房主收到
client.onYouAreHost((t) => { rules.restore(t.state); client.hostReady(); });  // 或开 autoHostReady
client.onHostChanged((h) => {});     // h.self：自己是不是新房主
client.onDisconnected((d) => {});    // d.reconnecting 为 false 是最后一条
const welcome = await client.connect(ticket); // relay 拒绝时 RelayClosedError
client.sendGame(ALL, 101, payload);
client.setSuccessors([3, 2]);        // 房主：候选顺序（显式声明后 WebHost 不再自动排）
client.setForeground(false);         // 成员：告诉房主自己切到后台（换 host、重连后 SDK 自动重发）
client.onMemberPresence((p) => {});  // 房主：p.slot、p.foreground
await client.transfer(3, handoff);   // 房主：主动转交，交接数据压缩后随帧带走
await client.pushSnapshot();         // 房主：手动推一份快照（关键时刻）
const { roomGone } = await client.leave(); // 经 lobby 离开、close；房间已关（lobby 答 room_not_found）也算离开成功，roomGone 为 true
```

### RelayClient 选项

| 选项 | 缺省 | 说明 |
|---|---|---|
| `game` | 必填 | 房间的游戏，重连调 lobby 的 join 时用 |
| `password` | 无 | 房间密码，重连时带上。席位已被让出（预留过期）的人重新加入要它 |
| `webSocket` | `new globalThis.WebSocket(url)` | 建 WebSocket 的函数。node 里传 ws 包：`url => new WebSocket(url)` |
| `connectTimeoutMs` | 10s | 一次连接（握手、发令牌、等 `Welcome`）的期限 |
| `pingIntervalMs` | 10s | 成员的心跳间隔 |
| `hostPingIntervalMs` | 600ms | 当房主（含等 `HostReady` 的候选）时，这么久没发过任何帧就补一个 Ping |
| `readTimeoutMs` | 30s | 这么久一帧都没收到就当断线，要大于 `pingIntervalMs` |
| `maxPayloadBytes` | 1 MiB | 收帧的载荷上限，要不小于 relay 的 `max_payload_bytes` |
| `snapshotMaxBytes` | 256 KiB | 要等于 relay 的 `snapshot_max_bytes` |
| `snapshot.take` | 无 | 当房主时取当前状态（压缩前） |
| `snapshot.intervalMs` | 3s | 定时推快照的间隔，0 只手动推 |
| `snapshotMinIntervalMs` | 1s | 两份快照的最小间隔，同 relay 的 `snapshot_min_interval` |
| `autoHostReady` | `false` | `onYouAreHost` 回调返回后自动回 `HostReady` |
| `compressor` | `defaultCompressor()` | 快照与交接数据的压缩方式 |
| `reconnect.maxAttempts` | 0 | 断线后自动重连的次数，0 不重连 |
| `reconnect.minBackoffMs` / `reconnect.maxBackoffMs` | 500ms / 5s | 重连退避的范围 |
| `shortHeader` | `false` | 普通房可选的定向短头，见下面的“普通房可选的定向短头（SH1）” |

### 帧

- 每条 WebSocket 二进制消息发一帧。
- 收的时候按字节流解（`FrameReader`）：一条消息里有几帧、一帧拆在几条消息里，都能读。
- 编码与 [relay-packets.json](../spec/relay-packets.json) 逐字节相同，包括换 host 用的帧。
- ticket 里的地址不是 `ws://` / `wss://` 时，`connect` 报错。

收帧上限是 `max(maxPayloadBytes, snapshotMaxBytes + 64 KiB)`。`YouAreHost` 带着满额快照和成员名单，可以比 relay 的 `max_payload_bytes` 大，所以 `snapshotMaxBytes` 要等于 relay 的 `snapshot_max_bytes`（缺省 256 KiB）。

### 普通房可选的定向短头（SH1）

`shortHeader` 缺省为 `false`。服务端实例开了 `relay.short_header: true` 时，lobby 给普通房的建房或加入票据加上 `short_header: true`，`LobbyClient` 把它转成票据的 `shortHeader`。

```ts
const client = new RelayClient(lobby, { game: "party", shortHeader: true });
await client.connect(await lobby.joinRoom(roomId, { game: "party" }));
client.sendRoom(buddySlot, 7, ping); // 协商成功后，非零目标的小帧自动用短头
```

- 开关为 `true`、票据也带提示时，SDK 在收到 `Welcome` 后自动发一次 RS `Offer`（操作码 88）。两者缺一就不发。
- `connect` 不等 `Accept`，等的时候照常用 RS 收发。
- 收到本连接上有效的 `Accept`（操作码 73）后，非零目标的 Game / Room 帧自动用短头；广播（`ALL`）、控制帧和正文超过 65536 字节的帧仍用 RS。没请求就收到 `Accept`，或 `Accept` 格式不对，按协议错误断开这条连接。
- 玩法照常调 `sendGame` / `sendRoom`，不用改。`send` 拒绝发两个协商码，返回 `false`。
- 重连从 RS 重新开始，按新票据的提示再协商一次。
- DL1 房间和 FC1 房间不协商短头，票据里也没有这个提示。

协议细节、字节数对照见[定向短头 SH1](../../docs/networking/relay-routing-modes.md#在普通房启用短头-v1sh1)。

### 心跳

- 成员每 `pingIntervalMs`（缺省 10s）发一个 Ping。
- 房主在 `hostPingIntervalMs`（缺省 600ms）内没发过任何帧，就补一个 Ping。等 `HostReady` 的候选也一样。relay 的 `host_idle_timeout` 缺省 2s。
- `readTimeoutMs`（缺省 30s）内一帧都没收到，就当断线。

后台标签页的主线程计时器会被浏览器限流。这时用 `pulse()` 让外部驱动心跳，比如 Worker 发来的消息。

### 重连

`rejoin()` 和 `reconnect.maxAttempts` 触发的自动重连，都先调 lobby 的 join 拿新令牌。

| 断开原因 | 是否重连 |
|---|---|
| 连接自己断了 | 按退避重试 |
| relay 判空闲超时 | 按退避重试 |
| `token_rejected` | 按退避重试 |
| `lobby_unavailable`（relay 向 lobby 验权失败） | 按退避重试 |
| 被踢 | 不重连 |
| `lobby_rejected` | 不重连 |
| 房间关闭 | 不重连 |
| 被顶号 | 不重连 |
| 离开 | 不重连 |
| relay 停机（`Closed{shutdown}`） | 普通房与 DL1 `session` 房不重连；DL1 `recoverable` 可接管房按退避重试 |
| DL1 重连票据与原房间身份不符（`DeliveryTicketError`） | 不重连 |

被踢的人再 join，lobby 答 403 `kicked`。拿没过期的旧令牌直连 relay 时：

- 同一个 relay 上答 `Closed{kicked}`，依据是 relay 自己的踢出记录。
- relay 重启后答 `Closed{lobby_rejected}`。

两种都会终止自动重连。

### 换 host

relay 发来的换 host 帧和 SDK 的处理：

| relay 发来 | SDK 做什么 | 回调 |
|---|---|---|
| `YouAreHost` | 角色变 `candidate`，快照 seq 抬到 `max(本地, 帧里的 seq, epoch << 32)`；解压状态后调回调。游戏准备好后调 `hostReady()`；开了 `autoHostReady`（缺省关，与 Go 的 `AutoHostReady` 相同）时回调返回（Promise 完成）就自动回 `HostReady{epoch}`，回调抛错则不回。候选在 `host_ready_timeout` 内不回，relay 换下一个 | `onYouAreHost(takeover)`：`epoch`、`source`、`snapshotSeq`、`snapshotAgeMs`、`members`、`state`（解压后，来源为 None 或解压失败时 null）、`rawState` |
| `HostChanged` | 自己是新房主：角色变 `host`、开定时快照；不是：降为 `member`；候选顺序清空（`successorsDeclared` 复位）；设过前台状态的重发一次 `Presence` 给新房主 | `onHostChanged({epoch, slot, account, self})` |
| `MemberPresence` | 只有房主收到：成员的前台状态 | `onMemberPresence({slot, foreground})` |
| `YouAreMember` | 角色变 `member`、停定时快照 | `onYouAreMember(epoch)` |
| `HostChanging` | `hostChanging` 置位，游戏暂停发给房主的帧（SDK 不替它丢） | `onHostChanging(epoch)` |
| `HostResumed` | `hostChanging` 复位 | `onHostResumed({epoch, slot})` |
| `Rejected` | 连接保留 | `onRejected({op, code, seq})` |

发出的操作：

| 方法 | 作用 |
|---|---|
| `transfer(slot, handoff)` | 房主主动转交 |
| `setSuccessors(slots)` | 房主声明候选顺序 |
| `pushSnapshot(data?)` | 房主推一份快照 |
| `hostReady(epoch?)` | 候选回 `HostReady` |
| `sendLeave()` | 发 `Leave` 控制帧，relay 回 `Closed{left}` |
| `setForeground(foreground)` | 上报自己在不在前台 |

状态：

| 属性 | 含义 |
|---|---|
| `hostRole` | `member`、`candidate` 或 `host` |
| `epoch` | 当前房主任期 |
| `hostChanging` | 正在换 host |
| `snapshotSeq` | 快照 seq |
| `successors` | 候选顺序 |
| `successorsDeclared` | 游戏在这一任房主期间显式调过 `setSuccessors` |
| `onlineMembers` | 在线成员（当房主时） |

#### epoch

`Welcome` 带着房间此刻的 epoch，选人阶段进房的人拿到的是新的一轮。`Welcome` 固定 13 字节，帧格式见 [RELAY](../../docs/networking/relay.md) 的“控制帧”一节。

`connect` 和重连收到 `Welcome` 就更新 `epoch`。所以换过 host 之后才进房或重连回来的客户端，不用等下一次换 host 才知道当前任期。

#### 前台上报

`setForeground(foreground)` 发 `Presence`，relay 只转给当前房主，房主在 `onMemberPresence` 里收到。

- SDK 会记下这个状态。收到 `HostChanged`、每次连上（包括自动重连和 `rejoin`）都自动重发。
- 从没调过 `setForeground` 就不发。
- 没有连接时返回 false，但状态仍然记下。

`WebHost` 会按页面可见性自动调它，见下一节。

#### 快照 seq

快照 seq 每份加 1，在房间内跨房主递增。

收到 `YouAreHost` 时，seq 取 `max(本地, YouAreHost 的 seq, epoch << 32)`，下一份再加 1。Go 和 C# 的做法相同。relay 不管快照来自谁，都在 `YouAreHost` 里带上它存着的最新 seq；`epoch << 32` 保证新 seq 大于以前任何房主发过的。

刷新页面后，用 `raiseSnapshotSeq` 从存档的 seq 往上接。

#### 快照属于发起时的任期

`pushSnapshot` 在取状态（`snapshot.take()`）和压缩之前，记下当前连接与 `epoch`。异步过程结束、分配 seq 之前再核对一次。

期间换了连接或房主任期，比如转出去又转回来、断线重连，`pushSnapshot` 返回 `undefined`：不发、不占 seq、不触发 `onSnapshotSent`。Go 和 C# 相同，relay 一侧的规则见 [RELAY](../../docs/networking/relay.md) 的“换 host”一节。

几次推送可以并发。游戏连着调，或者 `take` 比 `intervalMs` 慢、定时推送叠上来，都会出现这种情况。以发起顺序为准，后发起的胜出：比它晚发起的一份已经发出时，这一份同样返回 `undefined`，不发、不占 seq。

#### 转交属于发起时的任期

`transfer` 在压缩交接数据之前记下当前连接与 `epoch`，压缩完核对。期间已经不是房主、换了连接或房主任期，就返回 `false`，不发出。Go 和 C# 相同。

发出的 `Transfer` 帧带着这个 `epoch`。到达 relay 之前任期又变了，relay 回 `Rejected{StaleEpoch}`（`onRejected`），房间不变。

#### 快照节奏

- `snapshot.intervalMs` 缺省 3s。
- 离上一份不到 `snapshotMinIntervalMs`（缺省 1s，同 relay 的 `snapshot_min_interval`）时，`pushSnapshot` 不发、不占 seq，抛 `SnapshotTooSoonError`。当上房主时重新计时。
- 手动推一份之后，定时推送从那一刻重新计时。

#### 踢人

房主可以踢有座位但不在线的槽位。relay 回 `MemberLeft{kicked}`，对已经离线的人这是第二条 `MemberLeft`。

SDK 只维护在线成员表，不维护离线座位，收到后照常交给 `onMemberLeft`。

#### 开局后掉线

lobby 给开局后掉线的成员保留席位，再 join 会回到原座，满员也放行。所以开局后的自动重连照常可用。开局后新来的人 join 会得到 `room_started`。

### 压缩快照和交接数据

快照与交接数据透明压缩后上线，收到 `YouAreHost` 时透明解压。

- `compressor` 缺省是 `defaultCompressor()`：RFC 1951 原始 deflate。浏览器用自带的 `CompressionStream('deflate-raw')`，没有时退到 `node:zlib`。它和 Go 的 `compress/flate`、C# 的 `DeflateStream` 字节互通。
- `noCompression` 不压缩。
- 实现 `Compressor` 接口可以换成 LZ4、zstd，见下文。
- 解压上限是 `MAX_STATE_BYTES`（16 MiB），用来防解压炸弹。
- 压缩后（含标识）超过 `snapshotMaxBytes` 的，本地就拒绝，不发给 relay。

#### 压缩方式标识

非空的快照与交接数据在线上是 `[compressor.id 1B][压缩后的字节]`，由 `packState` / `unpackState` 处理，relay 不解析。格式见 [RELAY](../../docs/networking/relay.md) 的“状态字节的压缩方式”一节。

收到时按标识选解压方式：

- 自己配置的 `compressor`。
- 内置的不压缩（0）和 raw deflate（1）。这两种任何客户端都解得开。

游戏自带的压缩方式，房间里每个客户端都要配上。否则新房主的 `takeover.stateError` 是 `UnknownCompressionError`，它的 `method` 是收到的标识。标识对、内容坏，得到的是解压错误。

sessionStorage 存档里存的也是带标识的字节。

#### 接入自己的 zstd / LZ4

SDK 不带第三方依赖，也不会为压缩库加 npm 依赖。游戏自带库，实现 `Compressor`（从 `@roost/client/relay` 导入），`id` 取 2～255。下面的 `ZstdCodec` 代表游戏自带的库：

```ts
/** 代表游戏自带的 zstd 库（例如某个 zstd 的 wasm 包）；SDK 不带它。 */
interface ZstdCodec {
  compress(data: Uint8Array): Uint8Array;
  /** 解压，至多解出 maxSize 字节（库自己能限就在库里限）。 */
  decompress(data: Uint8Array, maxSize: number): Uint8Array;
}

/** 把它接成 Compressor。id 取 2：0、1 归内置的不压缩与 raw deflate，LZ4 照样接、取 3。 */
function zstdCompressor(codec: ZstdCodec): Compressor {
  return {
    name: "zstd",
    id: 2,
    compress: async (data) => codec.compress(data),
    decompress: async (data, limit) => {
      const out = codec.decompress(data, limit + 1);
      if (out.length > limit) throw new Error(`relay: inflated state exceeds ${limit} bytes`);
      return out;
    },
  };
}

const client = new RelayClient(lobby, { game: "party", compressor: zstdCompressor(codec) });
```

deflate 和 zstd 在真实状态上的耗时与大小差距没有测过。要不要换，先量一下自己的状态再决定。

### 普通房的 FC1 帧时钟（显式启用）

房间玩法在服务端登记 `frame_policy`、30/60 Hz 和消息号。建房/加入和 `RelayClient` 两处都传同名 `framePolicy`。可以另在 `RelayClient` 传 `frameHz`、`frameDigest` 锁定预期的档位和摘要（64 个小写十六进制字符）。SDK 核对票据后才发送 `FC1\n` + `rt3.`；重连也会重新带策略向 Lobby 要票并校验原摘要和频率。普通 `rt1`、传统 DL1 `rt2` 不变，不从 FC1 回退。本例是只启用 FC1 的普通房；`sendRoom` / `sendGame` 的用法不适用于下文的联合房。

```ts
import { ALL, LobbyClient, RelayClient } from "@roost/client/relay";
const framePolicy = "arena60";                      // 例子：与服务端实际配置一致
const lobby = new LobbyClient(lobbyUrl, gameToken);
const relay = new RelayClient(lobby, {game, framePolicy});
relay.onClockBegin(b => gameState.begin(b));          // 接收起点，不是已恢复的世界
relay.onClockFrame(f => gameState.recordThenStep(f)); // 先留输入，再依次处理每一拍，空拍也算一拍
relay.onClockCheckpoint(k => gameState.correctThenReplay(k));
relay.onRejected(r => gameState.noteRefusal(r));      // 包含被拒操作码、原因和序号/游标
relay.onRoom(f => gameState.readPresentation(f));
relay.onGame(f => gameState.readOrdinaryEvent(f));
const ticket = await lobby.createRoom({game, mode, framePolicy}); // 加入：lobby.joinRoom(roomId,{game,framePolicy})
await relay.connect(ticket);                          // 各回调必须在此之前安装，同包的首帧不会等 await 返回
const seq = relay.submitFrameInput(inputId, inputBytes); // 返回席位序号或 undefined；写出不是准入/执行回执
relay.sendRoom(ALL, latestId, completePoseBytes);     // 登记的 latest：常规 Room，不占帧输入桶
relay.sendGame(targetSlot, eventId, eventBytes);      // 两份 FC1 清单以外的普通 Game 消息
```

- 每个新 socket 在 Welcome 后自动发一次冷同步 `0/0`。`Begin` 开一段新的接收边界；同一时间线的 `Cut` 从 `baseFrame + 1` 严格连续，已排序的输入在 `inputs` 中，以 `(slot, seq, msg, body)` 表示。`clockProgress.receivedThrough` 是接收水位，**不是已应用游标**。重放尾和直播无缝衔接，线上没有“重放结束”标志。所有回调同步按包序调用；若业务处理是异步的，把三种事件放进同一条有界业务队列，不要让异步 Key 和 Cut 各自前进。
- `onClockCheckpoint({timeline,frame:K,body,receivedThrough:H})` 给的是该时间线 **第 K 拍末尾** 的全量，不是第 H 拍的世界。业务解码并恢复 K，逐拍重放留存的 K+1…H（含空拍），全部成功才提交当前世界；少了一拍不能跳过。SDK 不代解释玩法、不自动标记 Applied/Ready。
- 房主只在自己实际应用到的 `(timeline,K)` 调 `publishClockCheckpoint(timeline,K,gameBytes)`。显式热同步 `requestClockSync(timeline,appliedFrame)` 只传业务确实持有的状态；没有就 `requestClockSync()`。`Begin + Rejected{ClockSync,StaleSeq}` 表示历史不足，`clockProgress.waitingForBaseline` 为 true，等待新的 Begin/Key，或稍后显式请求。如果初次订阅被限流，`onRejected` 也会收到通知，需要在稍后重试；不要逐拍轮询。

[可运行的计数器接入示例](demo/frame-clock-counter.mjs) 实现了上文 `gameState` 的核心逻辑，保留 120 拍、真正应用输入和校准后重放，不假定 SDK 理解姿态。构建 SDK 后，在可访问实际 Lobby 的页面或 Node 中：

```js
import { openCounterRoom } from "./demo/frame-clock-counter.mjs";
const room = await openCounterRoom({lobbyUrl,gameToken,game,mode,framePolicy:"arena60",inputId:101,latestId:201,eventId:301});
// 第二个账号传同样参数，另加 roomId: room.roomId。消息号要换成实际配置。
room.add(3); room.sendLatest(opaquePoseBytes); room.sendEvent(0,opaqueEventBytes);
// 等到 room.world() 显示输入已进入世界后，由房主 room.publish() 发校准；业务自己决定发送频率。
```

### 联合房：FC1 帧输入 + DL1 会话交付

在建房、加入和客户端三处同时指定 `delivery: "session"`（客户端放在 `delivery.policy`）和 `framePolicy`。首帧是 `FC1\nDL1\nrt3.…`，两个换行都是 LF。SDK 校验房间、交付策略、`incarnation`、`generation === 1n`，以及帧策略、频率、摘要；自动重连和手动 `rejoin()` 都带两种策略续票并锁定两套身份。相同房间不能换成仅 FC1、仅 DL1、普通房或另一实例，也不能用倒退的 Welcome 任期。**`recoverable` + FC1 不支持**：要跨 relay 接管请单用下节的 `recoverable`（`DL1\nrt2.…`）。

```ts
import { LobbyClient, RelayClient } from "@roost/client/relay";
const lobby = new LobbyClient(lobbyUrl, gameToken);
const req = {game, framePolicy: "arena60", delivery: "session" as const};
const relay: RelayClient = new RelayClient(lobby, {
  game, framePolicy: req.framePolicy, reconnect: {maxAttempts: 3},
  delivery: {
    policy: req.delivery,
    applyEvent: (m, signal) => ledger.applyEvent(m, signal), // 返回真正应用完成的 Promise，之后才 ACK
    applyState: (m, signal) => presentation.applyState(m, signal),
    restoreCheckpoint: (m, signal) => ledger.restore(m, signal),
    replayHostEvent: (m, signal) => ledger.replay(m, signal),
    onReceipt(m, signal) {
      if (!signal.aborted && relay.hostRole === "candidate" && m.meta.stream === "authority" && m.meta.code === "caught_up") {
        relay.delivery?.ready(m.meta.epoch ?? 0n, m.meta.cursor ?? 0n);
      }
    },
  },
});
relay.onClockBegin(b => frameWorld.begin(b));
relay.onClockFrame(f => frameWorld.recordThenStep(f));
relay.onClockCheckpoint(k => frameWorld.correctThenReplay(k)); // 在 K 校准，再重放 K+1…H
relay.onRejected(r => frameWorld.noteRefusal(r));
const ticket = await lobby.createRoom({...req, mode}); // 加入：lobby.joinRoom(roomId, req)
await relay.connect(ticket);
relay.submitFrameInput(inputId, inputBytes);           // 只有离散输入进 Cut
const d = relay.delivery!;                            // 本连接、本任期的句柄
if (relay.isHost) {
  d.commitEvent({request: stableRequestId, stream: "score", msg: eventId}, eventBytes);
  d.publishLatest({key: "pose", msg: latestId, version}, completePoseBytes);
}
```

联合房不给业务留裸 `sendGame` / `sendRoom`、原始交付或时钟控制帧、旧快照或 `hostReady()` 旁路。`Begin` 只重开 FC 接收边界；Key 可以早于已收到的 Cut，拒绝仍通过 `onRejected` 上报。二者都不推进 DL1 业务游标：候选必须等待 DL1 检查点和连续权威尾部恢复后，按 `caught_up` 发 `ready`；`HostChanged` 才授予发布权。反过来，业务 ACK / Ready 也不能充当帧世界的基线。

### 交付扩展 DL1（显式启用）

未启用 FC1 或 DL1 的普通房仍发原 `rt1.`，不启用下述逻辑。对注册了交付策略的游戏，在 Lobby **和** RelayClient 两端显式选同一个 `session` / `recoverable`。建房用 `createRoom({game, mode, delivery})`，加入用 `joinRoom(id, {game, delivery})`。票据包含 `delivery`、`incarnation`、`generation: bigint`。不带帧策略时，SDK 在开 WebSocket 前核对票据，首帧为 `DL1\n` 加 `rt2.` 原文；重连重新取票，不降级。

```ts
import { LobbyClient, RelayClient, type DeliveryOptions } from "@roost/client/relay";
const policy = "recoverable";
const lobby = new LobbyClient(lobbyURL, gt2);
const ticket = await lobby.joinRoom(roomId, {game, delivery: policy});
const hooks: DeliveryOptions = {
  policy,
  loadCursors: seat => saves.appliedWithGameState(seat.room, seat.incarnation, seat.slot), // Iterable<[string,bigint]>
  applyEvent: async (m, signal) => { await saves.applyEventAndCursor(m, signal); },
  applyState: async (m, signal) => { await gameState.applyFullOrDelta(m, signal); },
  restoreCheckpoint: async (m, signal) => { await authority.restore(m.body, signal); },
  replayHostEvent: async (m, signal) => { await authority.replay(m, signal); },
  onReceipt: m => {
    reportReceipt(m); // admitted / committed / applied / rejected / gap …：不能用本地 send 代替
    if (m.meta.code === "caught_up" && client.hostRole === "candidate") {
      client.delivery?.ready(m.meta.epoch ?? 0n, m.meta.cursor ?? 0n); // SDK 还会核对恢复流、连续尾部和边界
    }
  },
  onError: (error, message) => reportRecoveryError(error, message),
};
const client = new RelayClient(lobby, { game, delivery: hooks, reconnect: {maxAttempts: 5} });
await client.connect(ticket);
const d = client.delivery!; // 当前连接/任期的句柄；异步工作开始前取得，旧句柄不会把结果发给新任期
const queued = d.submitIntent(stableRequestId, messageId, bytes);
```

- `submitIntent`、`commitEvent`（`stream` 必填，类型上也是；裁决时给 `from` 与 `ref`）、`rejectIntent`、`query`：游戏提供稳定请求 ID。返回 `true` 只表示本地接受发送；结果未知时查原 ID，不换新 ID 重做。`onIntent` 接待裁决意图，`onReceipt` 接 Relay 回执。
- `publishLatest`、`publishDelta`、`emitTransient`、`setGroup`：受众用 `target` 或 `group`，不能并用。状态的 `after` 只能配具名的 `stream` 和单席 `target`，其余组合本地抛错。所有发布的字段都按 relay 的[上行准入](../../docs/networking/relay-delivery-wire.md#上行准入)在本地先判（导出为 `deliveryAdmissible`）：缺 `msg`、事件缺 `stream`、Delta 的 `base` 为 0、名字超过 128 字节或带控制字符、用保留流 `authority` 发布、带了这类消息不该带的字段，直接发送和 `DeliveryOutbox` 入队都抛 `RelayProtocolError`，不写 socket。`applyState` 收完整值或基线匹配的增量，缺基线时 SDK 请求 `needFull`，生产者在 `onNeedFull` 中用授权的完整值修复。`onTransient` 只处理可丢的提示。
- `applyEvent`、`applyState` 和两个恢复回调都必须**应用完成后**才返回或 resolve；抛错、reject 或返回 `false` 不算应用成功。连接/任期失效时 `signal` 会被中止。要跨进程恢复，存档必须原子地记录玩法状态和已应用游标；SDK 不替业务账本去重。每次连接都会发现离线新增的流，`resume_required` 只触发从本地游标（未知为 `0n`）追赶；收到回执不会抬高本地游标。
- `d.checkpoint(cursor, bytes)` 提交权威检查点，候选单独执行 `restoreCheckpoint` + `replayHostEvent`。`d.ready(epoch, cursor)` 只允许在对应的 `caught_up` 边界对齐后发送；`HostChanged` 才授写权。DL1 不走原 `HostReady`、`sendGame`、旧快照；`WebHost` 在此模式也不启动旧的 `RulesRunner` 或读取旧存档。
- `epoch/cursor/version/base/after/generation` 在 TS 中用 `bigint`，在线上用十进制字符串。上行单帧的上限是 `delivery.maxFrameBytes`（缺省 64 KiB，要等于 relay 的 `max_payload_bytes`，且不超过 `maxPayloadBytes`）；编码后超过它的完整 `Latest` / `Checkpoint` 自动用 SHA-256 分片（需要 Web Crypto），其他消息不能分片，本地抛错。整份基线至多 `min(384 KiB, snapshotMaxBytes + 8192)`，这是 relay 组装一份基线的上限，可用 `maxBaselineBytes` 再降低；检查点的玩法字节另外不超过 `snapshotMaxBytes`。缺片、超时、摘要错误都不会部分应用。严格事件不能分片绕限。
- 玩法处理跟不上、接收队列放不下时（1024 帧或 16 MiB，同键的 `Latest` 先合并），连接按断线结束并走重连，从本地已应用的游标续读；断开的原因是 `DeliveryBacklogError`。断线或换主之前已经收到的帧会先按到达顺序交给回调，再报告断开。重连拿到的票据与原房间身份不符时抛 `DeliveryTicketError`，不再重试。
- 候选恢复期间 relay 分页下发权威尾部，SDK 自己续读。`caught_up` 可能给出不止一次，每次都按上面的写法调 `ready`；`ready` 得到 `not_ready` 时等下一条 `caught_up`。
- 二进制入口：`encodeDelivery` / `decodeDelivery` 处理不带 RS 头的正文。可选的 `DeliveryOutbox` 从同一包导出，按发送时钟合并完整值；直接使用 `client.delivery` 无需创建 Outbox。协议和两份跨语言金样见[线路契约](../../docs/networking/relay-delivery-wire.md)。

## 在页面里当房主（`WebHost`）

玩法规则写成纯 TS 模块 **`HostRules`**（`restore` / `input` / `step` / `snapshot`），不碰网络和计时器。`WebHost` 把它接到 `RelayClient` 上：

```ts
// 主线程
const host = new WebHost({
  lobby, account, relay: { game: "party", reconnect: { maxAttempts: 5 } },
  runner: new WorkerRunner(new Worker(new URL("./rules.worker.js", import.meta.url), { type: "module" })),
  hiddenHandoffMs: isMobileUserAgent(navigator.userAgent) ? 0 : 5000,
});
host.onFrame((f) => render(f));      // 成员：房主的帧；房主：自己规则的输出（目标为全体或自己）
await host.resume() ?? await host.create({ game: "party", mode: "duel" });
host.input(1, payload);              // 房主交给规则，成员发给房主
// rules.worker.js
serveRules(new MyRules(), { stepMs: 50 });
```

### 在 Worker 里跑规则

`serveRules` 在 Worker 里跑规则循环，`WorkerRunner` 在主线程代理它。不用 Worker 时用 `LocalRunner`。

桌面浏览器对 Worker 的计时器基本不限流，但这不是规范保证，只是缓解。Worker 每一步的消息都会顺带调 `client.pulse()`，所以主线程计时器被限流时，房主心跳照常。

### 补帧

`FixedStepLoop` 按 `performance.now()` 的实际经过时间推进固定步长。一次最多补 `maxCatchUpSteps` 步，缺省是 1 秒的步数。多出来的时间直接丢掉，不追。

### 前台上报和候选顺序

每个页面创建时和每次 `visibilitychange` 时，都会调 `setForeground(可见)`。房主和成员都一样。

房主收到成员的上报、或成员进出时，如果游戏在这一任没有显式调过 `setSuccessors`，`WebHost` 会自动声明候选顺序：前台的按槽位升序排在前面，其余的按槽位升序排在后面。

- 顺序没变时不重发。
- 一份上报都没有时不发，这时和 relay 的兜底规则相同。
- 游戏显式声明过的，以游戏为准。

房主断线、来不及转交时，relay 按这个顺序选新房主。relay 自己选人时不看前台状态。

### 页面隐藏时让出房主

房主页面隐藏满 `hiddenHandoffMs`（缺省 5s，手机推荐 0）还没回来，`WebHost` 会把房主连同规则的当前状态 `transfer` 给候选里第一个在线的成员：

- 游戏显式声明了候选时，按声明的顺序。
- 没有声明时，按上面的前台优先顺序。
- 一份上报都没有时，选在线成员里槽位最小的。

没有可转交的成员就留在原地。回到前台不会自动抢回房主。

### 刷新页面

每推一份快照，`WebHost` 就把房间、账号、seq 和压缩后的快照存进 `sessionStorage`（`HostSessionStore`）。

刷新后，`resume()` 用存档里的房间向 lobby join，再连 relay：

- 在 `host_grace` 内回来，仍是房主。规则从存档恢复，seq 接着存档往上走。
- 宽限期过了，以成员身份回来，存档作废。

relay 不回传快照，所以刷新恢复只能靠本地存档。

### 转交

`handOff(target?)` 不给目标时按上面的规则选人，给了目标就转交给它，目标必须在线。交接数据是规则的当前状态。

### 回调槽位

`RelayClient` 的每个 `onXxx` 只有一个槽位，后注册的顶掉先注册的，Go 和 C# 相同。

`WebHost` 不占这些槽位。它走 SDK 的内部监听，在业务回调之前调用。所以业务可以在 `webHost.client` 上照常注册任何回调。

### 注入浏览器 API

`document`、`sessionStorage`、计时器、时钟、Worker 都可以注入，测试时换成假的。

## 运行测试

在仓库根目录运行。需要本机的 Go 工具链。

```sh
source ~/.roost-it/roost-dataengine-it/env.sh      # relay 真实对端的房间目录用 Redis；没有时用内存
./scripts/test-client-ts.sh                        # 仓库根目录：npm ci（需要时）、build、npm test、Go 集成两项
ROOST_TS_FULL=1 ROOST_PROTOC=<protoc 31.1> ./scripts/test-client-ts.sh   # 另跑真实工具链（protoc + protoc-gen-es + tsc）
```

脚本依次做这些事：

1. `package-lock.json` 变了或 `node_modules` 不在时执行 `npm ci`，需要网络。
2. `npm run build`，再 `npm test`。
3. 跑 Go 集成测试：TS 客户端经 WebSocket 连真实玩家接入。
4. 设了 `ROOST_TS_FULL=1` 时，用 protoc 31.1（`ROOST_PROTOC`）和 `node_modules` 里的 protoc-gen-es 重新生成 `test/gen/dao_sync_pb.ts`，与提交的版本逐字节比较，再跑 `roost generate` 的 ts 导出加 `tsc` 编译。

没有 node / npm 时，脚本打印 SKIP 并以 0 退出。设 `ROOST_REQUIRE_NODE=1` 时，缺 node 以 1 退出。

### npm test

`npm test` 先跑 `tsc`，再用 node 自带的 test runner 跑用例：

| 部分 | 内容 |
|---|---|
| gate | RS v2 金样（[packets.json](../spec/packets.json)，与 Go、C# 同一份，含认证信封和校时样本）与拒绝规则；对假玩家接入（`ws` 起的 WebSocket 服务）的连接、握手（连接代号递增）、心跳与心跳超时、连接 / 请求超时、请求名额、自动重连（退避、重新取票、`reconnected` 事件）、推送顺序与推送回调里断开、迟到应答丢弃、非空握手应答失败；假计时器下的心跳节奏与超时 |
| protobuf | 对 dao 生成器金样 proto 的收发。`test/gen/dao_sync_pb.ts` 由 protoc 31.1 + protoc-gen-es 2.17.0 生成，完整模式核对它没过期 |
| relay | 金样与拒绝规则、字节流解码、压缩往返与互通 |
| 换 host | 假 relay 下的 `YouAreHost` → `HostReady` → `HostChanged`、转交、候选、快照间隔与 seq 接续、房主心跳、收帧上限、`lobby_rejected` / `lobby_unavailable` / 403 `kicked` 的重连 |
| Web 辅助 | 补帧与上限、真实 `MessageChannel` 上的 Worker 代理、假 `document` 下的让出、假 `sessionStorage` 下的刷新恢复 |
| 与 Go 互通 | 测试临时编一个只用 `compress/flate` 的小程序，TS 压的 Go 解得开，Go 压的 TS 解得开 |
| 真实对端 | 见下 |

真实对端用例先 `go test -c ./client/relay`，再以 `ROOST_RELAYPEER_SERVE=1` 起 relay 和 lobby。`ROOST_RELAYPEER_BIN` 指向事先编好的对端时直接用它。用例经 `ws` 包连上去，覆盖 lobby 错误、房间生命周期、断线重连、心跳、主动转交、房主断线后按候选换 host 并交出快照、宽限期内刷新回来仍是房主、空闲房主 5s 内不被换掉、被踢与离开后的旧令牌、最后一人离开（房间已关时离开算成功）、开局后掉线重连回原座、踢离线座位，以及验权故障注入（`/harness/admission` 的 down 退避重试、reject 停止）。

设了 `ROOST_REDIS_TEST_ADDR` 或 `ROOST_DATAENGINE_IT_REDIS_ADDR` 时，对端的房间目录用 Redis，否则用内存。

### Go 集成测试

Go 集成测试在 `infra/network/gateway`，`ROOST_TS_GATE_DRIVER` 指向 `test/gate-driver.mjs`：

| 测试 | 连接方式 |
|---|---|
| `TestTheTSClientWorksOverWebSocket` | 直连真实玩家接入 |
| `TestTheTSClientWorksOverWebSocketThroughAStandaloneGate` | 经独立 Gate |

两项都检查请求 / 应答、推送、校时，以及页面冻结超过 `idle_timeout` 后自动重连、连接代号递增。

### 变异检查

`test/mutate.mjs` 和 `test/mutate-integration.sh` 做变异检查：故意改坏一处，用例必须变红。

## 浏览器演示（relay）

```sh
cd client/ts && npm ci && npm run build
source ~/.roost-it/roost-dataengine-it/env.sh
node demo/serve.mjs            # 起对端（真实 relay + lobby），发静态文件，/lobby 同源代理到对端的 lobby
# 浏览器开 http://127.0.0.1:8787/demo/ ，开两三个标签页
```

第一个页面点“建房”，其余页面填房间号点“加入”。“点一下”的计数由房主页 Worker 里的规则（`demo/rules.js`）维护并广播。

页面上显示：规则循环在不在跑、最近一次接手（epoch、来源、快照 seq）、最近一次快照、tick 和它多久前更新、广播者槽位。

可以试这些操作：

- 手动“转交”。
- 把房主页切到后台 5s，房主会让给候选。后台页仍报 visible 的环境，用“模拟隐藏”按钮。
- 刷新房主页。5s 内回来仍是房主，计数从 sessionStorage 恢复。
- 关掉房主页。5s 后成员当上新房主，计数从 relay 存的快照恢复。

## 浏览器冒烟（gate）

```sh
cd client/ts && npm ci && npm run build
node demo/serve-gate-smoke.mjs   # 起玩家接入对端（infra/network/gateway 的 TestServeAWebSocketPlayerAccessForTheBrowserSmoke），发静态文件
# 浏览器开 http://127.0.0.1:8791/ ，自动跳到 demo/gate-smoke.html?ws=<对端>&hold=<idle_timeout + 10s>
```

页面只做连接、握手，并靠心跳保持连接超过 `idle_timeout`。`idle_timeout` 缺省 90s，页面保持 100s。

日志以 `SMOKE` 开头，最后一行是 `SMOKE PASS held 100s on one connection, N heartbeat round trips` 或 `SMOKE FAIL …`。

保持期间页面要留在前台。后台标签页的计时器会被浏览器限流，心跳会停。

## 限制

- 只在 Chromium 内核的浏览器里跑过。Safari、Firefox、手机浏览器和小游戏都没测过，上线前要自己测。
- relay 和 web 子路径的自动用例只在 node 里跑，没在真实浏览器里跑过。gate 子路径跑过上面的浏览器冒烟。
- 后台标签页的计时器被浏览器限流或冻结时，gate 的心跳跟着停，超过 `idle_timeout` 连接就会被断开。回到前台后靠自动重连恢复，所以要开 `autoReconnect`。
- 还不支持自身视图同步。Sync 推送目前交给 `unhandledPush`，业务要自己处理。
- 还不支持配置表读取和 Lockstep。
- 小游戏（微信、抖音）的传输还没有。需要时按 `GateTransport` 接口自己实现。
