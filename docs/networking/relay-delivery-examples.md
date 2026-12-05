# DL1 玩法示例：球的位置可以覆盖，射门不能

目标读者是使用 Lobby + Relay 的房主制游戏，不是 Gate 客户端。本文给出一条可以在三个 SDK 上重复的**输入与预期**，不是线上测量结果。先看[协议字段与帧方向](relay-delivery-wire.md)及[设计与恢复边界](relay-delivery.md)。一个 codec 通过金样，只能证明它读写这组字节；一次 `send` 成功，也不能证明某个席位已执行射门。

## 一次射门从哪里开始、在哪里才算完成

假设 `party` 的注册策略允许三个业务号：101 = 成员射门意图（Intent），202 = 房主裁决的射门（Event），203 = 球姿态（Latest）。这些是**本例配置**，不是 SDK 内置消息号。房主 H；成员 A（发起射门、快席）、B（慢席）。`play` 为公开操作流。三人都要验权；客户端不能借改 `target`/`group` 发布权威事件。以下画的是**联调应验证的成功路径**：前提是部署的 Relay 能接管意图、记录裁决并履行逐席回放义务。下文的 SDK 测试不证明这一前提；以[集成验收](relay-delivery-acceptance.md)为准。不同 socket 的回调先后没有全局时钟含义。

```mermaid
sequenceDiagram
    participant A as 成员 A / 快席
    participant L as Lobby
    participant R as Relay
    participant H as 房主 H
    participant B as 成员 B / 慢席
    H->>L: POST /rooms (delivery=session，游戏账号令牌)
    L-->>H: room、relay_addr、rt2 票、incarnation、generation
    H->>R: token 帧 DL1 换行 + rt2 票
    R->>L: 验权并核对房间身份、路由代次
    R-->>H: Welcome（席位、房主、任期）
    Note over A,B: A、B 各自 join 领票，完成同样的握手，不共用票据
    A->>R: Intent(request=i1, msg=101, body=按键意图)
    R-->>A: Receipt(admitted,i1)，尚未生效
    R->>H: Intent(from=A席, request=i1)
    H->>H: 房主判定，记下触球瞬间；稳定的裁决 ID e1
    Note over H: 采样与发送分离；事件是覆盖边界
    H->>R: Latest(ball:7:1/pose, v4, P4)
    H->>R: Event(play, e1, ref=i1, from=A席, msg=202, 触球点=P4)
    H->>R: Latest(ball:7:1/pose, v8, P8)
    R-->>H: Receipt(committed,e1)，不是全员 Applied
    R-->>A: 应收 Event(play, 该席 cursor=1) 与状态
    A->>A: 应用射门一次，原子保存玩法状态和 play=1
    A->>R: Applied(play,1)
    Note over R,B: B 恢复读取；可少收中间位置，不能跳过应收的射门
    R-->>B: Event(play, 该席 cursor=1) 与状态
    B->>B: 应用射门并保存 play=1
    B->>R: Applied(play,1)
```

- 扩展房上行是 RS 控制 `86`、下行 `71`，外层 `seq=0`；Stream 的 `cursor` 才是每席该流的连续序号。初始空流才从示例中的 1 开始。广播不回显给房主；房主据 `committed` 对齐自己的裁决，不把本地预测再算一遍。若拒绝意图，则按 `from/ref` 明确拒绝，并以原意图 ID 查询终态，不凭空产出一次射门。
- 本例把触球点放入 **Event 正文**。执行或回放 `e1` 时读它，不读“此刻屏幕上球的位置”；B 即使漏了 P4，结果也一致。正文必须够玩法独立执行（例如确定性的方向、冲量和 tick）。只有显式实现了版本留存、缺段补取和先应用依赖，才可改成引用状态版本。`after` 表示操作依赖水位，不是自动替你留住某个被覆盖的位置版本；它是某一个席位在该流上的序号，只能配具名流和单席 `target`，广播或组发布带 `after` 会被拒绝。
- 连接消失后：A 重新向 Lobby 请求同一策略的票，不复用旧票/旧连接句柄。从**和本地玩法一起恢复**的游标 `Resume(play,n)`。收到 `n+2` 先补 `n+1`；`<=n` 不重复生效，必要时重报连续 ACK。`gap` 是需要处置的缺口，不是追平。应用成功后、ACK 前崩溃，重放不能再加一次分。游标落盘与变更不是一笔时，必须另以稳定的业务 ID 幂等。
- 失去 Host 权限就停旧 writer。候选恢复经检查点与连续权威尾部后才能回 DL1 `Ready`；`HostChanged` 才授予新任期写权。旧 `Snapshot.seq`、TCP ACK 和旧版 `HostReady` 都不是恢复水位。`session` 不承诺 Relay 整进程丢失后原房继续；`recoverable` 另需真实的持久存储与单写者接管，不能由这条成功路径证明。

### 用什么房间复测

在已有的 Lobby/Relay 配置中增补以下条目。`modes.ball` 选择会话房，因此例中三端都显式请求 `session`；`ball_v1` 是服务端配置的业务白名单，而不是客户端声明。发现、账户、验权与实际监听仍按[大厅](lobby.md)和[转发服](relay.md)配置，浏览器还需要可达的 WS 地址及允许的 Origin。

```yaml
lobby:
  games:
    party:
      max_members: 8
      modes:
        ball: {delivery: session, policy: ball_v1}
relay:
  delivery_policies:
    ball_v1:
      "101": [intent]
      "202": [event]
      "203": [latest]
```

不要让客户端自行降级：若房间或 Relay 未启用该能力，应让调用明确失败，而不是退回 `SendGame`/`sendGame` 伪造同等保证。检查 [Lobby 配置](../../wiring/lobby/lobby_mod.go) 与 [Relay 白名单解析](../../wiring/relay/delivery_config.go) 是否与运行版本相符。用普通 `party` 房或只回 Welcome 的 mock 验不出上述权限与恢复行为。

## 固定输入：区分采样时钟、发送时钟和应用时钟

只用同一个对象键 `ball:7:1/pose`（实体 7，代次 1，完整姿态），广播给建房后就已在场的相同一组授权成员。以 Pn 表示带 `version=n` 的完整、可独立应用的位置，不是相对位移。手动推进发送时钟，传输不故障，接收席位中途不变。

| 主机采样顺序 | 尚未交给传输的内容 | 明确推进发送时钟后，传输应依次看到 |
|---|---|---|
| P1、P2、P3、P4、e1、P5、P6、P7、P8 | `{末位置 P4}`、`e1(触球点 P4)`、`{末位置 P8}` | `P4, e1, P8` |
| P9、P10、e2、P11、P12，随后停止运动 | `{末位置 P10}`、`e2(触球点 P10)`、`{末位置 P12}` | `P10, e2, P12`，停止变化也要排出末值 |

这些是测试输入与推导的帧，不是捕获样本或性能数据。P4 已交给 writer 之后再产生 P5，不能撤回 P4。`Event`、`Delta`、显式依赖变化、对象销毁/重建、受众或权限变化、重连/换任期都是边界；不能用队末一个全局 `lastPose` 穿过它们。SDK 不读业务正文：玩法须把对象代次编码进 `key`，销毁等严格操作用 Event；改组通过同一队列的 SetGroup 形成屏障。队列应限定于这个连接、房间实例、生产者与任期，且只在同一 `stream/msg/key/target/group` 及依赖区间内替换未发送的较旧 `Latest`。发出的是完整值；`Delta(10→11)` 与 `Delta(11→12)` 不允许套用这一规则。

## 三种 SDK 怎么接这条时间线

以下是工作树中的 **DL1 连接与发送 API**（不表示已发布，也不是整套部署的验证报告）。为便于跨语言复测，本节用一维测试场地：姿态正文为 4 字节有符号大端毫米数；射门正文为 16 字节：`触球姿态版本:u64be | 触球点毫米:i32be | 初速度毫米/秒:i32be`。版本不是坐标。正式玩法可以换成自己的序列化，Relay 不解析正文。ID `i1/e1` 只用于全新房间的单次测试；生产代码从自己的请求账本取稳定唯一 ID，不能把示例常量用到每场的每一球。

### Go / TCP：房主从入场到裁决

SDK：[连接及 Lobby](../../client/relay/client.go)、[任期绑定的 Delivery](../../client/relay/delivery.go)。`apply`、`observe`、`decide` 是**玩法给的函数**，不是 SDK API；安装 handler 后再连接。`decide` 独立验证意图、读当时的触球点，把意图 ID、发起席位、裁决 ID 与不可变正文联同这个 `d` 交给房主的有界待发队列，不要每次重试都重新采样当前的位置。

```go
package ball

import (
    "context"
    "encoding/binary"
    "github.com/tjbdwanghaibo/roost-core/client/relay"
    "github.com/tjbdwanghaibo/roost-core/client/wire"
)

func openHost(ctx context.Context, l *relay.Lobby,
    decide func(*relay.Delivery, wire.DeliveryMessage),
    apply func(wire.DeliveryMessage) bool, observe func(wire.DeliveryMessage),
) (*relay.Client, error) {
    t, err := l.CreateRoom(ctx, relay.CreateRoomRequest{
        Game:"party", Mode:"ball", Delivery:relay.DeliverySession,
    })
    if err != nil { return nil, err }
    c := relay.NewClient(l, relay.Options{Game:"party", Delivery:relay.DeliverySession})
    c.OnDelivery(func(d *relay.Delivery, m wire.DeliveryMessage) bool {
        switch m.Kind {
        case wire.DeliveryIntent: decide(d, m)
        case wire.DeliveryEvent, wire.DeliveryLatest, wire.DeliveryDelta,
             wire.DeliveryCheckpoint: return apply(m) // 成功应用后才 true
        default: observe(m) // Receipt、NeedFull 等；通知不是玩法应用
        }
        return false
    })
    if _, err = c.Connect(ctx, t); err != nil { c.Close(); return nil, err }
    return c, nil
}

// 可复测的玩法轨迹：新房里，已收到并验证同一成员的两个意图 i1、i2。
// 每步是一次仿真采样；只在两个指定时刻推进**发送**时钟。出错即停，不重发整条轨迹。
func ballTrace(q *relay.DeliveryOutbox, from uint32) error {
    for v := uint64(1); v <= 12; v++ {
        var pose [4]byte
        binary.BigEndian.PutUint32(pose[:], uint32(v*100)) // 测试场地：Pn = n × 100 mm
        if err := q.PublishLatest(wire.DeliveryMeta{Stream:"play", Msg:203,
            Key:"ball:7:1/pose", Version:v}, pose[:]); err != nil { return err }
        if v == 4 || v == 10 {
            id, ref := "e1", "i1"; if v == 10 { id, ref = "e2", "i2" }
            var shot [16]byte
            binary.BigEndian.PutUint64(shot[:8], v)
            copy(shot[8:12], pose[:]); binary.BigEndian.PutUint32(shot[12:], 750)
            if err := q.CommitEvent(wire.DeliveryMeta{Request:id, Msg:202, Stream:"play",
                Ref:ref, From:from}, shot[:]); err != nil { return err }
        }
        if v == 8 || v == 12 { if err := q.Flush(); err != nil { return err } }
    }
    return nil
}
```

`Welcome` 后，从 `c.Delivery()` 取一次 `d`，用 `q, err := relay.NewDeliveryOutbox(d, relay.OutboxOptions{MaxFrames:16, MaxBytes:16384, MaxRequests:8})` 创建[单任期队列](../../client/relay/delivery_outbox.go)，检查错误后将 `q` 交给仿真和收据处理。上例只用手动 `Flush()`；停更后也要排出末值的游戏可以给 `OutboxOptions.Interval` 正时长，定期检查 `q.Failure()`。同个生产者的发布和 Event 走同一队列，不能另一条 goroutine 直接 `d.CommitEvent` 抢到尚未 flush 的状态之前。

`PublishLatest` / `CommitEvent` 在此处返回 `nil` 只表示**队列接纳**，`Flush` 成功只是写 transport。收到**本房本席该 ID 的已验证终态**时调用 `q.Settle(id)` 释放请求额度；不在 `admitted`、写成功或超时时释放。`q.Pending()` 返回待发帧数、记账字节和未终结请求数。句柄在本地必定发不出去的发布（信封过大、角色不允许、句柄已过期）在入队时就返回错误，不进队列。写失败会冻结头部与后缀，而且对这条句柄是终局：连接随即关闭，原句柄不会再写成功，`Retry()` 只在原句柄上重试，不会把队列带到新连接或新任期。出口是：记下 `id := q.FailedRequest()`（非空说明队头是可能已写出的严格操作），重连并重新验权后在同一房间、同一认证身份下用新句柄 `d.Query(id)` 查原 ID，按核实结果 `q.Settle(id)`；然后 `q.Close()`，在新句柄上新建 Outbox，由业务账本把还没有终态的操作按原 ID、原正文重新入队。`q.Close()` 不撤销已提交的结果。业务另存 ID 和正文以便跨连接对账。

建房与成员加入分别用各自账号的 `relay.NewLobby(url, relay.StaticGameToken(gt2), nil)`；成员用 `JoinRoom`、`Connect` 后的 `d.SubmitIntent(id, 101, body)`。成员也可建自己的 Outbox；不能替房主发布权威结果。

### C# / Unity：成员明确应用后再确认

SDK：[LobbyClient](../../client/dotnet/Roost.Client.Relay/LobbyClient.cs)、[RelayClient 与 Pump](../../client/dotnet/Roost.Client.Relay/RelayClient.cs)、[DeliveryHandle](../../client/dotnet/Roost.Client.Relay/RelayDelivery.cs)。下例放在业务类中（`using System; using System.Threading.Tasks; using Roost.Client.Relay;`）；`applyShotAndCursor` 必须在同一事务中按业务 ID 去重、改变玩法并记录这个流的游标。没有执行或事务失败就返回 `false`。迟到的旧句柄不能拿来确认新连接。

```csharp
static async Task<RelayClient> JoinBall(LobbyClient lobby, string roomId,
    Func<DeliveryMessage, bool> applyShotAndCursor,
    Func<DeliveryMessage, bool> applyPose, Action<DeliveryMessage> observe)
{
    var t = await lobby.JoinRoomAsync(roomId, new JoinRoomRequest {
        Game = "party", Transport = RelayTransport.Tcp, Delivery = DeliveryPolicy.Session });
    var c = new RelayClient(lobby, new RelayClientOptions { Game = "party", Transport = RelayTransport.Tcp });
    c.OnDelivery((d, m) => {
        if (m.Kind == DeliveryKind.Event && m.Meta.Stream == "play" && m.Meta.Msg == 202)
            return m.Body.Length == 16 && applyShotAndCursor(m);
        if (m.Kind == DeliveryKind.Latest && m.Meta.Msg == 203)
            return m.Body.Length == 4 && applyPose(m);
        observe(m); return false;
    });
    try { await c.ConnectAsync(t); return c; }
    catch { c.Dispose(); throw; }
}
```

调用方持有连接，在游戏循环中调 `c.Pump()`。使用[可选 Outbox](../../client/dotnet/Roost.Client.Relay/DeliveryOutbox.cs)时，进房后持有 `var q = new DeliveryOutbox(c.GetDelivery(), new DeliveryOutboxOptions { MaxFrames = 16, MaxBytes = 16384, MaxRequests = 8 });`。每次点击只调用 `q.SubmitIntent(intentId, 101, inputBytes)`；每个独立的发送节拍调用 `q.Flush()`。前者 `false` 是未接纳，后者 `false` 要检查 `q.Failure` 和 `q.FailedRequest` 并暂停，两者都不能显示为“射门已生效”。`q.Settle(intentId)` 只在核实该意图的终态后使用。Unity WebGL/PumpDriven 使用手动节拍，不启用后台 Timer；`q.Dispose()` 不等于撤销已经写出的意图。

保存/恢复使用 `CaptureDeliveryProgress()` / `RestoreDeliveryProgress(...)`，与同一份存档匹配；不要在回调内部抓尚未推进的 SDK 游标当作这次应用的落盘值，事务里用事件携带的 `m.Meta.Cursor`。这个连接示例是 .NET/Unity 原生 TCP，Unity WebGL 要走 WS/PumpDriven，见 [C# SDK 手册](../../client/dotnet/Roost.Client.Relay/README.md)。

### TypeScript / WebSocket：在传输前分开采样与发送

[公开导出](../../client/ts/src/relay/index.ts)来自 `@roost/client/relay`。`game` 是业务自己的存档、裁决与收据组件。`applyEvent` 的 Promise 必须在玩法和游标保存完成后才 resolve；失败则 reject。不要仅 `postMessage` 或启动异步任务后直接返回。

```ts
// 入场示意：lobby 是本账号的 LobbyClient。游戏实现 game.*，不用 SDK 的 ACK 冒充存档。
import { DeliveryOutbox, RelayClient } from "@roost/client/relay";
const t = await lobby.createRoom({game:"party", mode:"ball", transport:"ws", delivery:"session"});
const c = new RelayClient(lobby, {game:"party", delivery:{policy:"session",
    loadCursors: seat => game.loadStateAndCursors(seat),
    applyEvent: async (m, signal) => { await game.applyAndSave(m, signal); },
    applyState: async (m, signal) => { await game.applyPose(m, signal); },
    onIntent: (m, signal) => game.recordValidatedIntent(m, signal),
    onReceipt: m => game.observeReceipt(m)
}});
await c.connect(t);
const d = c.delivery; // 为这个连接/任期捕获，不留到下一个房间继续用
if (!d) throw new Error("未协商 DL1");
const q = new DeliveryOutbox(d, {maxFrames:16, maxBytes:16384, maxRequests:8});

// 新房复测：输入发生顺序由夹具控制；记录验证结果，不在 onIntent 再发一次 Event。
await game.waitForValidatedIntents("i1", "i2");
for (let n = 1; n <= 12; ++n) {
    const v = BigInt(n), pose = new Uint8Array(4);
    new DataView(pose.buffer).setInt32(0, n * 100);
    if (!q.publishLatest({msg:203, stream:"play", key:"ball:7:1/pose", version:v}, pose))
        throw new Error("姿态未入队：暂停生产并检查本地额度");
    if (n === 4 || n === 10) {
        const [id, ref] = n === 4 ? ["e1","i1"] : ["e2","i2"];
        const shot = new Uint8Array(16), view = new DataView(shot.buffer);
        view.setBigUint64(0, v); shot.set(pose, 8); view.setInt32(12, 750);
        if (!q.commitEvent({request:id, ref, from:game.validatedIntentSeat(ref), msg:202, stream:"play"}, shot))
            throw new Error("射门未入队：保留原业务 ID，不跳过此操作");
    }
    if ((n === 8 || n === 12) && !q.flush()) throw q.failure ?? new Error("Outbox 未写出");
}
```

[`DeliveryOutbox`](../../client/ts/src/relay/delivery-outbox.ts) 不会把 `e1` 前后的姿态覆盖在一起。上例用手动时钟，真正的浏览器游戏也可配置 `intervalMs`；标签页冻结会延迟回调，不承诺墙钟准时。`c.delivery` 的直接发送路径不经过 Outbox。将 `q` 留给同一房间/席位的收据处理，在核实对应的终态后才 `q.settle(id)`；用 `pendingFrames` / `pendingBytes` / `unsettledRequests` / `failure` / `failedRequest` 查看不同阶段，离开时 `q.close()`。`false` 或异常都不允许跳过一个 Event 后继续发送未来状态。

## 过载与应用确认：在哪里停，在哪里记数

| 观察点 | 正确处理 | 不能从这里得出 |
|---|---|---|
| 玩法采样 → 本地调度 | 维护有界待发帧数、字节和未终结请求数；替换前后按大小差计费。达到上限明确拒绝/暂停采样者，别挤走已接纳 Event。发送定时器独立于有无新样本；停更后仍服务最后一个 Latest。 | `queued` ≠ 写 transport；无法保留未承诺的新操作不是一次“成功发送”。 |
| 交给 TCP / WebSocket | 记录实际交给传输的完整 RS 帧数/字节、写失败与在写上界。结果未知的 Event 使用相同请求 ID 和完全相同内容查询或重试；不因换了任期就换业务 ID。 | socket 接受字节 ≠ `admitted`/`committed`；SDK 写计数 ≠ 含 TCP/TLS/WS 和重传的链路字节。 |
| Relay 入站 → 逐席出站 | 分开统计发端覆盖和慢席队列覆盖。快席不等 B；资源耗尽可追赶，或得到明确失败/离房，不能静默漏操作。 | 一次编码不等于广播只花一份流量；服务端合并只省相应的下行。 |
| 收件玩法 → ACK | 延迟 B 的**应用**，检查在游戏明确完成前没有对该序号 ACK。无 handler、抛错、排 UI 任务或网络回调返回都不是已应用。按席位/流记录 `event_applied(id, cursor)` 与 `applied_ack(cursor)`。 | 进回调 ≠ 进球；确认不能越过缺口、用另一席或另一流的游标。 |

Go `Pending()`、C# `PendingFrames/PendingBytes/UnsettledRequests` 和 TS 同名小驼峰属性只说明本地调度占用。三端的待发字节按 **DL1 头及入队时元数据 + 玩法正文**计，不含句柄写入的任期/接管代次、RS 外头或传输缓存；请求写出后，未终结请求数仍可非零。替换计数、逐席应用时延和真实链路字节要在相应层采集，并不由这些查询自动给出。特别是浏览器的 `WebSocket.send()` 可先把字节交给浏览器缓冲：Outbox 清空不代表网络写完，`maxBytes` 不是浏览器缓冲上限；需要测该层时在传输处单独观察 `bufferedAmount`。

测“上行省了多少”需用相同输入、策略、席位及传输，比对无合并与有合并**实际交给传输的字节**；要报告链路带宽另做双端抓取。若测时延，提交 → 游戏应用、新状态生成 → 显示、慢席恢复 → 追平分开记录，跨进程使用同步时钟或明确的相关性校正。测试日志仅记房间运行标识、席位、流、版本/游标、请求 ID 和大小，不记票据或私密游戏载荷。

## 复测清单（判据，不是通过报告）

1. 固定上表的时钟，连接写处解码 `86`，滤除 Ping、Applied 等控制，只比较测试 H 的 203/202。必须得到上述两段；12 次采样调用或只看 Relay 发送计数都不能证明发生了发端合并。
2. 对 A、B 各记游戏效果：两次射门 `e1, e2` 同流有序，触球点分别是 P4、P10；可有不同的中间位置序列，但版本不倒退，源停更后末值均为 P12。慢席分别测试「暂不读 socket」和「已收但玩法暂不返回成功」；后一种不等于 socket 拥塞。
3. 分别压条数、字节和待确认 ID 上限；另在使用可变 `byte[]`/`Uint8Array`/`[]byte` 的采样 API 后立即修改业务缓冲，核实早先接纳的正文没有被改写。缩小本地限额，令新 Event 放不下。调用者必须看得见拒绝或背压，已有请求和 `e1/e2` 次序不丢。阻塞 writer、重复推进发送时钟，在写数据仍计入上界；去掉阻塞后无新采样也能完成最后一次 flush。
4. 在应用 e1 前，以及应用并持久化 e1 后/ACK 前分别断线。前者重放 e1；后者允许重复下发但不重复生效。制造 play:2 先于 play:1，不能 ACK 2 或先执行 e2。未获 `committed` 的本地写入不当作成功结果。
5. 更换球代次或接收组、重连、换主后重放相同业务轨迹；不同代次不得覆盖，旧句柄和未完成旧任务不能向新会话写。撤权的席位不得在追赶时读回私密正文。另一条独立流不拿 `play` 的游标补洞。

从仓库根目录运行；看到具体测试名与断言完成才算执行，`SKIP`、空匹配、构建失败都不是通过：

```sh
# 兼容/封包：只验证编解码与完整 DL1 帧的大小上限。
go test -count=1 -v -run '^Test(DeliveryProtocolGolden|DeliveryOuterRelayBudget|RelayProtocolGolden)$' ./client/wire
# Relay 的两条独立连接：12 次更新、两次操作、一个被阻塞的写线程。此测试只量逐席出队。
go test -count=1 -v -run '^TestDL1FastAndBlockedSeatTwelveUpdatesTwoEvents$' ./service/relay
# Go SDK：真实发送句柄的写帧、顺序边界、时钟、满队列及结果未知；受控收端的应用 ACK。
go test -race -count=1 -v -run '^(TestDeliveryOutbox|TestDL1ApplyGapBaselineAndDiscovery)' ./client/relay
# TS SDK：用锁文件安装过 node_modules 后，编译测试并执行受控 WebSocket/发送队列两组用例。
(cd client/ts && ./node_modules/.bin/tsc -p tsconfig.test.json && \
  node --test dist-test/test/delivery-outbox.test.js dist-test/test/delivery-client.test.js)
# C#：离线金样、受控传输/Pump 应用与恢复；不把此开关下的执行称为跨语言真实 Relay 测试。
dotnet run --project client/dotnet/Roost.Client.Relay.Tests -- --offline-sdk "$PWD"
```

跨端运行时记录实际 SDK、包版本、房间策略、人数、收发角色，以及是脚本对端、真实本机 Relay，还是独立实例。集成验收和部署限制另见[验收与上线边界](relay-delivery-acceptance.md)。测试替身适合精确控制发送时钟和丢 ACK；**只有实际的游戏应用日志和恢复实验**能回答玩家是否重复加分、是否追到末状态。
