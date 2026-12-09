# client/relay：开房间场景的 Go SDK

`client/relay` 是开房间场景的 Go 客户端：房主的客户端就是 host，服务器只转发。它包含两部分：`Lobby` 负责 lobby 的 HTTP 调用（建房、加入、离开），`Client` 负责到 relay 的 TCP 连接（收发帧、换 host）。它面向原生程序和测试工具；写 Go 客户端、或给开房间玩法写自动化测试时读这篇。

服务端契约见 [LOBBY](../../docs/networking/lobby.md) 和 [RELAY](../../docs/networking/relay.md)。Go、C#、TS 三份开房间 SDK 的共同说明见 [client/README](../README.md) 的“开房间 SDK（lobby + relay）”一节。RS 与可选短头的编解码都复用 `client/wire`。普通房如需[定向短头 SH1](../../docs/networking/relay-routing-modes.md)，在开启 `relay.short_header` 的实例上建房，Go 客户端设 `Options.ShortHeader = true`。内部 Offer/Accept 不交给 `OnControl`；照旧使用 `SendRoom` / `SendGame`，成功的本地发送不代表游戏结果已经提交。

## 建房、连接、收发

```go
lobby := relay.NewLobby("https://lobby.example.com", relay.StaticGameToken(gt2), nil)
ticket, err := lobby.CreateRoom(ctx, relay.CreateRoomRequest{Game: "party", Mode: "duel"}) // 房主；成员用 JoinRoom
client := relay.NewClient(lobby, relay.Options{
	Game:      "party",
	Reconnect: relay.ReconnectPolicy{MaxAttempts: 5}, // 缺省 0：不自动重连
})
client.OnGame(func(f relay.Frame) { /* 房主：f.Slot 是成员槽位；成员：来自房主 */ })
client.OnRoom(func(f relay.Frame) { /* 聊天 / 表情 / 语音，f.Slot 是发送者 */ })
client.OnMemberJoined(func(m relay.Member) {})        // 只有房主收到
client.OnDisconnected(func(d relay.Disconnect) {})    // d.Reconnecting 为 false 是最后一条
welcome, err := client.Connect(ctx, ticket)            // 首帧发令牌，等 Welcome；relay 拒绝时 *ClosedError
client.SendGame(relay.All, 101, payload)               // 房主：全体成员或某个槽位；成员：只到房主
client.SendRoom(3, 7, chat)                            // 直达槽位 3（房主也可以）
client.Kick(3); client.Mute(3, true)                   // 只有房主；否则 ErrNotRoomHost
left, err := client.Leave(ctx)                         // 离开房间，见下一节；只断开用 Close
```

`Connect` 只认 TCP 地址。建房和加入时向 lobby 要 `transport: tcp`，这也是缺省值。ticket 的 `RelayAddr` 是 `ws://` 时，`Connect` 直接报错。

## DL1：显式选择、玩法确认与接管

旧房不传 `Delivery`，仍走原始 rt1/游戏通道。对 DL1 房，**在 Lobby 请求和 Client.Options 两处使用同一个策略**；收到错误或 `ErrDeliveryTicket` 不要改用旧票重试。见[联调契约](../../docs/networking/relay-delivery-wire.md)。

```go
policy := relay.DeliverySession // 或 relay.DeliveryRecoverable
c := relay.NewClient(lobby, relay.Options{Game: game, Delivery: policy,
    Reconnect: relay.ReconnectPolicy{MaxAttempts: 5}, AutoHostReady: true})
c.OnDelivery(func(d *relay.Delivery, m wire.DeliveryMessage) bool {
    switch m.Kind {
    case wire.DeliveryEvent:      return gameState.ApplyEvent(m)      // 玩法和 cursor 一起落地后才 true
    case wire.DeliveryLatest, wire.DeliveryDelta: return gameState.ApplyState(m)
    case wire.DeliveryCheckpoint: return gameState.RestoreCheckpoint(m)
    case wire.DeliveryIntent:     adjudicate(d, m) // m.Meta.From/Request，裁决时原样作 From/Ref
    case wire.DeliveryNeedFull:   publishAuthorizedFull(d, m)
    case wire.DeliveryReceipt:    observe(m.Meta.Code, m.Meta.Request, m.Meta.Cursor)
    case wire.DeliveryTransient:  showEffect(m)
    }
    return false // 通知无需 ACK；未完成的玩法帧绝不因到达而确认
})
ticket, err := lobby.CreateRoom(ctx, relay.CreateRoomRequest{Game:game, Mode:mode, Delivery:policy})
// 成员改用 lobby.JoinRoom(ctx, id, relay.JoinRoomRequest{Game:game, Delivery:policy})
if err != nil { return err }
if _, err := c.Connect(ctx, ticket); err != nil { return err }
d, err := c.Delivery() // 先取得当前连接和任期的能力，再开始可能很慢的工作
if err != nil { return err }
```

`d.SubmitIntent(request, msg, body)`、`d.CommitEvent(meta, body)`、`d.PublishLatest(meta, body)`、`d.PublishDelta(meta, body)`、`d.EmitTransient(meta, body)`；`meta` 为 `wire.DeliveryMeta`，广播不用填 `Target`，单席和 `Group` 二选一。状态（Latest / Delta / Transient）的 `After` 是某一个席位在该流上的序号，只能和具名 `Stream`、单席 `Target` 一起用；广播或组发布带 `After` 本地返回 `wire.ErrInvalidPacket`（Relay 对这样的发布答 `rejected`）。其余发送方字段同样按 Relay 的[上行准入](../../docs/networking/relay-delivery-wire.md#上行准入)在本地先判（`wire.DeliveryAdmissible`）：缺 `Msg`、事件缺 `Stream`、Delta 的 `Base` 为 0、名字超过 128 字节或带控制字符、用保留流 `authority` 发布、带了这类消息不该带的字段，都返回 `wire.ErrInvalidPacket`，不写 socket，`DeliveryOutbox` 也不接纳。`d.SetGroup(name, slots)`、`d.Checkpoint(authorityCursor, state)`、`d.RejectIntent(from, ref)`、`d.Query(request)`、`d.NeedFull(meta)` 都返回 `error`。直接方法不排队。写成功只说明此次写 socket 成功：意图看 `admitted`，权威操作看 `committed` 或业务拒绝；回包丢失按同一 ID 查询/重试。不要用新 ID 假装旧操作失败。

* 严格事件使用**该席该流**游标，连续且回调返回 `true` 才自动累计 Applied；重复只重发 ACK，缺口只发 `Resume`。`d.Applied(stream)` / `d.Resume(stream)` 只能重发自己的玩法游标，不接受任意数值。`gap` 是超窗/不能补齐，不是追平。阻塞或排队不算已经应用；返回 false 后可显式 `Resume` 再试。`Latest`/`Delta` 只在基线、版本、显式前置游标有效时交付；无基线的 Delta 触发 NeedFull，要求生产者提供当前有权看到的完整值。
* 入席与重连都先用空 stream、cursor 0 发现遗漏的新流，收到 `resume_required` 再按本地游标续。换主后成员收到 `HostChanged` 时，SDK 在调用 `OnHostChanged` 之前按同样的步骤重新发现、对每条已知流续读，并重发 relay 还没确认的累计 Applied（换主期间按旧任期发出的请求会被 relay 拒收）；应用不用为此自己调 `Resume`。相同房间实例和席位的游标可延续；`DeliveryProgress()` 拷贝它们，`RestoreDeliveryProgress(progress)` 在未连时恢复。跨进程请将玩法状态、房间实例、席位、游标**一起**恢复；SDK 无法替业务补做落盘或跨系统幂等。旧句柄不能跨连接、房间或任期使用。
* 候选收到 YouAreHost 不会自动发旧 HostReady。业务必须加载 DL1 检查点、应用其权威尾流；`caught_up` 的任期、流和边界与实际恢复一致后才能 `d.Ready(cursor)`，或由 `AutoHostReady` 代发。发出后仍要等 `HostChanged` 才可提交；旧 `Snapshot`/带数据的 `Transfer` 不是 DL1 检查点。恢复流（`stream` 为 `authority`）上序号不连续时 SDK 自己从已连续应用到的权威游标 `Resume`；回调对某条权威事件返回 false 时，SDK 至多因为后面的事件接不上而重取一次，同一处再失败就不再自动重试；玩法能应用了再调 `d.Resume("authority")`，同样从那个权威游标续读，新的 `caught_up` 到达之前不能 `Ready`。Relay 只认最近一次 `caught_up` 上的 `Ready`：边界被重新给出时，此前那次 `Ready` 可能已得到 `not_ready`，`AutoHostReady` 会在新边界上再发一次，自己调 `Ready` 的玩法也要在每次收到恢复流的 `caught_up` 时再调。恢复流上的 `gap` 回执只说明那条 `Resume` 的游标不在检查点和尾部之间，Relay 没有重放，已经给出的边界不变。玩法拒绝检查点（回调返回 false）之后没有重取入口，只能等 Relay 换候选。游戏通道在扩展房禁用；房间社交通道仍不保证交付。
* 有几种拒绝不带 request，直接作为 `Receipt` 交到 `OnDelivery`，连接、角色和句柄都不变：`need_checkpoint`（扩展房还没有检查点就 `Transfer`，房主仍是房主，先 `d.Checkpoint` 再转；扩展房的 `Transfer` 不带交接数据，这种拒绝不走 `OnRejected`）；`stale` / `not_ready`（分片上传的 Latest/Checkpoint 在传的过程中遇到换主、房主掉线或自己被移出组而作废，按当前任期重新发布；`not_ready` 表示房间还没回到稳定阶段，等 `HostChanged` 之后再发）。换主进行中 Relay 的回执已经带新任期，成员在收到 `HostChanged` 之前不认这个任期，这段时间的回执不会交到回调：成员给房主的上行状态在 `OnHostChanged` 之后按新任期重发一次。
* 上行按编码后的 DL1 信封是否超过 `Options.DeliveryFrameBytes` 决定怎么发。它缺省 64 KiB，要与 Relay 的 `max_payload_bytes` 一致（Relay 收到超过自己上限的帧会断开连接），且不超过 `MaxPayloadBytes`。超过它的 Latest/Checkpoint 使用受限的分块信封，完整数据校验通过后才有一次回调；`DeliveryBaselineMaxBytes` 为完整基线信封上限，缺省是 Relay 重组基线的预算 `SnapshotMaxBytes + 8192`（不超过 384 KiB 的协议上限，缺省配置下为 264 KiB），超过它的基线本地返回 `wire.ErrPacketTooBig`。其余 kind 超单帧直接返回 `wire.ErrPacketTooBig`，不写 socket。

验收：仓库根目录 `go test -race ./client/relay -run '^TestDL1' -count=5`；不依赖服务端实现的独立 socket 路径可在 `client/relay` 目录执行 `go test -race client.go host.go lobby.go delivery.go delivery_receive.go golden_test.go delivery_test.go delivery_recovery_test.go -count=5`。旧金样仍是原文件；测试用受控帧边界而非 sleep 判断是否 ACK/Ready。

## 离开房间

`Leave(ctx)` 分三步：

1. 在 relay 上发 `Leave`。房主离开时 relay 不等宽限期，立即换 host。
2. 经 lobby 让出席位。
3. `Close`。

它返回 `(LeaveResult, error)`：

| lobby 的答复 | error | `LeaveResult.RoomGone` |
| --- | --- | --- |
| 正常让出席位 | nil | false |
| `room_not_found`：房间已关或过了寿命 | nil | true |
| 其他错误 | 照常返回 | false |

`room_not_found` 最常见的情况是自己是房间里最后一个人：relay 收到 `Leave` 随即关房，lobby 的离开请求晚到一步。`RoomGone` 让你分得出“房间早就不在”和“正常离开”，三份 SDK 的行为一致。直接调 `Lobby.LeaveRoom` 时，这种情况仍然拿到 `ErrRoomNotFound`。

只想断开连接、不让出席位，用 `Close`。

## 换 host

房主掉线或离开时，relay 从成员里选一个新房主；房主也可以用 `Transfer` 主动转交给指定槽位。SDK 负责推快照、收交接数据和跟踪角色，游戏负责接手状态。

```go
client := relay.NewClient(lobby, relay.Options{
	Game:          "party",
	SnapshotState: func() []byte { return game.HostOnlyState() }, // 当房主时 SDK 每 3s 推一次（压缩后）
})
client.OnYouAreHost(func(e relay.YouAreHost) {             // relay 选自己当新房主
	game.TakeOver(e.Source, e.State, e.Members)             // State 已解压；交接数据或快照，或没有（StateNone）
	_ = client.HostReady(e.Epoch)                           // 准备好再回；Options.AutoHostReady 让 SDK 回调后自动回
})
client.OnHostChanging(func(epoch uint64) {})               // 发给房主的帧被丢了；SDK 不重发，游戏决定
client.OnHostChanged(func(e relay.HostEvent) {})           // 全体：新房主就绪（e.HostSlot、e.Account）
client.OnHostResumed(func(e relay.HostEvent) {})           // 成员：房主在宽限期内回来了
client.OnYouAreMember(func(epoch uint64) {})               // 被换下的旧房主、超时的候选
client.OnRejected(func(r relay.Rejected) {})               // 快照 / 转交被拒（连接保留）
client.Transfer(3, handoff)                                // 房主：主动转交给槽位 3
client.SetSuccessors([]uint32{3, 2})                       // 房主：候选顺序
client.Snapshot(state)                                     // 房主：随时手动推一份
role := client.Role()                                      // Slot、Host、Candidate、HostSlot、Epoch
client.SetForeground(false)                                // 成员：告诉房主自己切到后台（换 host、重连后 SDK 自动重发）
client.OnMemberPresence(func(m relay.MemberPresence) {})   // 房主：成员的前台状态；要不要据此 SetSuccessors 由游戏决定
```

### 角色

`Role()` 只按 relay 发来的控制帧更新：

| 控制帧 | 角色变化 |
| --- | --- |
| Welcome | 角色、房主槽位与 epoch |
| `YouAreHost` | 候选 |
| `HostChanged` | 槽位是自己就成为房主，否则是成员 |
| `YouAreMember` | 成员；房主槽位为 0，表示还在选人 |
| `HostResumed` | 更新房主槽位 |
| `HostChanging` | 不改角色 |

Welcome 带着房间此刻的 epoch。选人阶段进房的，拿到的是新的一轮。所以换过 host 之后才进房、或者重连回来的客户端，`Epoch` 也是房间的真实值。`Welcome()` 的返回值同样随换 host 更新。

`IsHost()`、踢人、禁言、`Transfer`、`SetSuccessors`、`Snapshot` 都以已就绪的房主为准。候选要先回 `HostReady`、再收到 `HostChanged`，才算已就绪。

### 推快照

设了 `SnapshotState` 时，客户端当房主期间每 `SnapshotInterval`（缺省 3s）推一次快照。这个回调在心跳 goroutine 上调用，和其他回调并发。你也可以随时调 `Snapshot(state)` 手动推一份。

每份快照先经 `Compressor` 压缩，seq 由 SDK 递增。以下情况不发：

| 情况 | 返回 |
| --- | --- |
| 离上一份不到 `SnapshotMinInterval`（缺省 1s） | `ErrSnapshotTooSoon` |
| 压缩后超过 `SnapshotMaxBytes`（缺省 256 KiB） | `ErrStateTooBig` |
| 压缩期间换了连接或房主任期，例如转出去又转回来、断线重连 | `ErrSnapshotStale`，不占 seq |
| 比它晚发起的一份已经发出 | `ErrSnapshotStale`，不占 seq |

定时快照在向游戏要状态之前就记下任期，规则见 [RELAY](../../docs/networking/relay.md)“换 host”一节里的“快照”。

`Snapshot` 可以从几个 goroutine 并发调用，也可以和定时快照重叠。以发起顺序为准，后发起的胜出。

新房主的 seq 从 `YouAreHost` 里的 seq 往上接，并且不低于 `epoch<<32`。原因是主动转交的 `YouAreHost` 不带 seq，而 relay 可能还存着旧房主更大的 seq。

`SnapshotMaxBytes` 要和 relay 的配置一致。

### 主动转交

`Transfer(slot, handoff)` 把房主交给指定槽位。交接数据和快照一样会压缩。新房主收到的 `YouAreHost.State` 是解压后的；解压失败时 `StateErr` 非空。

`Transfer` 绑定调用时的连接与房主任期：

- 压缩期间换了连接或任期，例如转出去又转回来、断线重连，就不发，返回 `ErrTransferStale`。
- 发出的帧带着这一任期的 epoch。到达 relay 前任期又变了，relay 回 `Rejected{StaleEpoch}`，经 `OnRejected` 交给你，房间不变。
- 扩展房（DL1）里新房主只能从检查点恢复：还没有检查点时 relay 拒绝转交，经 `OnDelivery` 给房主一条不带 request 的 `Receipt`，`code` 为 `need_checkpoint`；先 `d.Checkpoint(cursor, state)` 再转。

### 压缩方式

`Options.Compressor` 决定快照和交接数据怎么压：

| 取值 | 标识 | 说明 |
| --- | --- | --- |
| `relay.Deflate` | 1 | 缺省。RFC 1951 原始 deflate，与 C# `DeflateStream` 互通 |
| `relay.NoCompression` | 0 | 不压缩 |
| 游戏自己实现的 `Compressor` | 2～255 | 例如 zstd、LZ4，接法见下一节 |

`Deflate` 的压缩器与解压器用 `sync.Pool` 在多次调用之间复用，压出的字节和每次新建时相同。

非空的快照与交接数据在线上是 `[Compressor.ID() 1B][压缩后的字节]`，格式见 [RELAY](../../docs/networking/relay.md)“状态字节的压缩方式”一节，relay 不解析。收到时按标识选解压方式：自己配置的 `Compressor`，或者内置的 `NoCompression`（0）、`Deflate`（1）。内置的两种谁都解得开。

游戏自带的压缩方式，房间里每个客户端都要配上。否则新房主的 `StateErr` 是 `relay.ErrUnknownCompression`，用 `errors.Is` 判断。标识对、内容坏，得到的是解压错误。

`SnapshotMaxBytes` 算上标识这 1 个字节。

### 接入自己的 zstd 或 LZ4

SDK 不带第三方依赖。要用 zstd 或 LZ4，游戏自带库，实现 `Compressor` 的三个方法，`ID` 取 2～255，并且房间里每个客户端都配上。

下面的代码原样在 `host_test.go` 里编译，`zstdCodec` 是代表库的接口桩：

```go
// zstdCodec 代表游戏自带的 zstd 库（例如 klauspost/compress/zstd 的 Encoder 与 Decoder）；SDK 不带它。
type zstdCodec interface {
	EncodeAll(src, dst []byte) []byte
	DecodeAll(src, dst []byte) ([]byte, error)
}

// zstdCompressor 把它接成 relay.Compressor。ID 取 2：0、1 归内置的 NoCompression 与 Deflate，LZ4 照样接、取 3。
type zstdCompressor struct{ codec zstdCodec }

func (zstdCompressor) ID() byte { return 2 }

func (z zstdCompressor) Compress(data []byte) ([]byte, error) {
	return z.codec.EncodeAll(data, nil), nil
}

// Decompress 要守住解压上限（防解压炸弹）：库自己能限就在库里限（klauspost 的 zstd.WithDecoderMaxMemory），这里再核一次。
func (z zstdCompressor) Decompress(data []byte, limit int) ([]byte, error) {
	out, err := z.codec.DecodeAll(data, nil)
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, fmt.Errorf("zstd: state exceeds %d bytes", limit)
	}
	return out, nil
}

client := relay.NewClient(lobby, relay.Options{Game: "party", Compressor: zstdCompressor{codec}})
```

快照每秒至多一份，通常几十到几百 KB。deflate 和 zstd 在真实状态上的耗时与大小差距没有测过，先量自己的状态再决定换不换。

### 前台上报

成员调 `SetForeground(bool)` 发 `Presence`。relay 只把它转给当前房主，房主在 `OnMemberPresence` 里收到 `MemberPresence{Slot, Foreground}`。

SDK 会记下这个状态，在收到 `HostChanged` 和每次连上时自动重发，包括自动重连和 `Rejoin`。从没调过就不发。没有连接时返回 `ErrNotConnected`，状态仍然记下。

Go SDK 不自动排候选顺序。房主收到上报后要不要调 `SetSuccessors`，比如把前台的排前面，由游戏决定。

### 普通房主制尽力恢复（`client/relay/besteffort`）

对于不启用 DL1 的普通房主制玩法，可选子包 `client/relay/besteffort` 提供并发安全的有界内存缓存 `besteffort.Tail`：

- `NewTail(scope, maxCount, maxBytes)` 按 `(Timeline, Epoch)` 绑定产生检查点的房主任期与玩法历史，并对条数与正文字节设双重上限；
- 成员仅在确认来自当前房主且属于本流时调用 `Observe(scope, revision, body)` 记下关键结果；
- 成为候选加载房主快照后，调用 `After(saved.Scope, saved.LastResult)` 取出检查点之后**本地连续可用**的前缀重放，遇缺号或异 `Scope` 即停，不跨洞补齐也不等待未知结果。

它不定义新线协议、不发包、不订阅 SDK 回调，也不替代 DL1 强交付或跨 Relay 进程恢复。完整接入约定见 [普通房主制 Relay 尽力恢复](../../docs/networking/relay-hosted-recovery.md)。

## 设置项

`Options` 的零值字段取缺省值。

| 字段 | 缺省 | 说明 |
| --- | --- | --- |
| `Game` | 无 | 房间的游戏，必填；`Rejoin` 调 lobby 的 join 时用 |
| `Password` | 空 | 房间密码，`Rejoin` 时带上；席位已被让出的人重新加入要它 |
| `Dial` | `net.Dialer` | 建 TCP 连接的函数，可以换成走代理的拨号 |
| `ConnectTimeout` | 10s | 一次连接（拨号、发令牌、等 Welcome）的期限 |
| `WriteTimeout` | 10s | 一次写 socket 的期限，写不出去就断开 |
| `Reconnect.MaxAttempts` | 0 | 自动重连的次数；0 不自动重连 |
| `Reconnect.MinBackoff` | 500ms | 两次重连尝试之间的起始退避，之后翻倍 |
| `Reconnect.MaxBackoff` | 5s | 重连退避的上限 |
| `PingInterval` | 10s | 成员的心跳间隔 |
| `HostPingInterval` | 600ms | 房主与候选的心跳间隔。要短于 relay `host_idle_timeout`（缺省 2s）的三分之一，否则房主没有别的帧要发时会被 relay 当成断线 |
| `ReadTimeout` | 30s | 这么久一帧都没收到就当断线。不大于 `PingInterval` 时改用 `PingInterval` 的 3 倍 |
| `MaxPayloadBytes` | 1 MiB（`wire.DefaultMaxPayload`） | 收帧的载荷上限，要不小于 relay 的 `max_payload_bytes` |
| `DeliveryFrameBytes` | 64 KiB | DL1 上行单帧的载荷上限，要与 relay 的 `max_payload_bytes` 一致，且不超过 `MaxPayloadBytes`；超过它的 Latest/Checkpoint 分片，其余 kind 本地报错 |
| `DeliveryBaselineMaxBytes` | `SnapshotMaxBytes` + 8192，至多 384 KiB | DL1 一条完整 Latest/Checkpoint 信封的上限（收发都用），就是 relay 重组基线的预算；`SnapshotMaxBytes` 与 relay 一致时不用单独配 |
| `SnapshotState` | nil | 设了之后当房主时定时推快照；返回 nil 时这一轮不推 |
| `SnapshotInterval` | 3s | 定时快照的间隔 |
| `SnapshotMinInterval` | 1s | 两份快照的最小间隔 |
| `SnapshotMaxBytes` | 256 KiB | 压缩后快照与交接数据的上限，含 1 字节压缩标识；要与 relay 一致 |
| `Compressor` | `relay.Deflate` | 快照与交接数据的压缩方式 |
| `AutoHostReady` | false | 为 true 时 `OnYouAreHost` 回调返回后 SDK 自动回 `HostReady` |

实际的收帧上限取 `MaxPayloadBytes` 和 `SnapshotMaxBytes + 8 + 16 KiB` 中的大值，保证装得下带满快照的 `YouAreHost`。

## 心跳与断线

成员按 `PingInterval` 发心跳，房主与候选按 `HostPingInterval` 发。角色一变，立即按新间隔发。

Ping 的载荷是 8 字节单调时钟纳秒，Pong 原样带回，SDK 据此算 `RTT()`。`ReadTimeout` 内一帧都没收到，就当断线。

## 重连

`Rejoin(ctx)` 和自动重连都先调 lobby 的 join 拿新令牌，再连 relay。join 是幂等的。开局后掉线的成员席位还在，join 照样放行，回到原槽位。

自动重连在以下情况下触发：

- `Disconnected`：读写出错或超时，没收到 Closed。
- relay 以 `idle_timeout` 断开。
- **仅 DL1 可接管房（`DeliveryRecoverable`）**：收到 `RelayReasonShutdown`（relay 停机）时也会按退避重连，经 lobby 重新取票连到接管该房间的 relay；普通房与 DL1 会话房（`DeliverySession`）收到 `RelayReasonShutdown` 不重连。

每次尝试的结果这样处理：

| 尝试中遇到 | 处理 |
| --- | --- |
| lobby 答 4xx，包括被踢 `ErrKicked` | 停止重连 |
| DL1 重连票据与原房间身份不符（`ErrDeliveryTicket`） | 停止重连 |
| relay 答终止性的 Closed，包括 `lobby_rejected` | 停止重连 |
| relay 答 `token_rejected` | 换新令牌再试 |
| relay 答 `lobby_unavailable`，即 relay 向 lobby 验权失败 | 按退避再试 |

`OnDisconnected` 收到 `d.Reconnecting` 为 false 的通知是最后一条。

## 被踢

被踢记在 lobby。被踢的账号再 join，lobby 答 403 `kicked`，用 `errors.Is(err, relay.ErrKicked)` 判断。拿还没过期的旧令牌直连 relay，会收到 `Closed{kicked}`，因为 relay 本地也记着。

房主也能踢有座位但已离线的槽位。这时房主会收到这个槽位的第二条 `MemberLeft`，原因是 kicked。SDK 不维护离线座位表；游戏自己维护的话，收到 kicked 就删掉这个座位。

## 错误

lobby 答非 200 时返回 `*LobbyError{Status, Code, Message}`。用 `errors.Is` 按错误名判断，例如 `errors.Is(err, relay.ErrRoomFull)`。`Temporary()` 在 5xx 时为 true。

本文提到的错误：

| 错误 | 什么时候出现 |
| --- | --- |
| `*LobbyError` | lobby 答非 200 |
| `ErrRoomFull` | lobby：房间满员 |
| `ErrKicked` | lobby：被房主踢过的账号再 join |
| `ErrRoomNotFound` | lobby：房间不存在或已关；`Leave` 把它转成 `RoomGone` |
| `*ClosedError` | relay 拒绝连接 |
| `ErrNotRoomHost` | 不是已就绪的房主却踢人、禁言、`Transfer`、`SetSuccessors`、`Snapshot` |
| `ErrNotConnected` | 没有连接时调 `SetForeground` 等 |
| `ErrSnapshotTooSoon` | 快照间隔小于 `SnapshotMinInterval` |
| `ErrStateTooBig` | 压缩后的快照或交接数据超过 `SnapshotMaxBytes` |
| `ErrSnapshotStale` | 快照过时，没有发出 |
| `ErrTransferStale` | 转交过时，没有发出 |
| `ErrUnknownCompression` | `YouAreHost.StateErr`：不认识的压缩方式标识 |

## 线程模型

方法可以从任意 goroutine 调用。回调都在连接的读 goroutine 上依次调用。定时快照的 `SnapshotState` 是例外，它在心跳 goroutine 上调用。

可以在回调里调 Send、Kick、Close，但不能在回调里等 `Done()`。

## 可选 FC1 时钟：普通房或 DL1 session 联合房

建房、加入和 `Options.FramePolicy` 都填服务端登记的策略名，如 `duel_60`。请求只声明名字；票据平铺返回 `frame_policy`、`frame_hz`、`frame_digest`。若游戏发布时已知策略，`Options.FrameHz` / `FrameDigest` 可以额外固定这两项；同一房间重连总是固定它们。SDK 不解析游戏消息白名单，不把通道权限从名字或摘要推导出来。FC1 只接受 `rt3`，不降级为 rt1 或 rt2，也不协商 SH1。

**联合房必须同时声明两项。** 在 `CreateRoomRequest`、`JoinRoomRequest` 和 `Options` 中都设置 `FramePolicy: "duel_60", Delivery: relay.DeliverySession`。SDK 写出的首帧是 `FC1\nDL1\n` 加原票（普通 FC1 只有 `FC1\n`）。重连重新向 Lobby 用同一组合取票：房号、incarnation、session 的 generation 1 以及策略名、摘要、频率必须匹配。SDK 核对公开字段；启动身份、签名、两套服务端策略的绑定由 Relay 和 Lobby 核验。`DeliveryRecoverable` 不能与 FC1 组合；没有 FC1 的 rt2 房不变。

联合房只把输入交给 `SubmitFrameInput`：不能用裸 `SendGame` 或 `SendRoom` 发状态和事件。先取 `d, err := c.Delivery()` 并检查错误，全量/差量和权威事件仍通过 `d.PublishLatest`、`d.PublishDelta`、`d.CommitEvent` 等 DL1 接口传递。收到严格事件时，只有应用成功并从 `OnDelivery` 返回 `true`，才会推进该流的应用游标并发送 ACK。FC1 的 Begin、Cut、Checkpoint 既不能推进也不能重置这个游标，不能满足 DL1 的候选 Ready。重连后重新获取 `Delivery` 句柄；同一房间 incarnation、同一席位的已应用进度仍用于 DL1 Resume。

```go
c := relay.NewClient(lobby, relay.Options{Game: game, FramePolicy: "duel_60", MaxPayloadBytes: 64 << 10})
c.OnFrameBegin(onBegin)           // FrameBegin{Timeline, BaseFrame, Hz, NextOwnSeq, LastRequest}
c.OnFrameCut(onCut)               // FrameCut{Timeline, Frame, Inputs: []FrameInput{Slot, Seq, MsgID, Body}}
c.OnFrameCheckpoint(onCheckpoint) // FrameCheckpoint{Timeline, Frame, Body, ReceivedThrough}
c.OnRejected(onRejected)          // Rejected{Op, Code, Seq}，89 输入、90 全量、91 同步
welcome, err := c.Connect(ctx, ticket)
```

- **开始与重连。** 请先注册回调。`Connect` / `Rejoin` 在 Welcome 后自动发一次冷启动 `Sync(0,0)`；合法 Begin 或针对这次 Sync 的明确拒绝才证明对端支持 FC1。回调在连接安装后由读循环依次调用，可能与 `Connect` 的返回并发；自动重连的 `OnReconnected` 在新连接的首个时钟回调之前。新连接不沿用旧时间线、已收帧或序号；新 Begin 以 relay 给出的 `NextOwnSeq` 为准。同步被拒不等于连接断开，也不等于已经有可模拟的世界。
- **输入。** `seq, err := c.SubmitFrameInput(msgID, body)` 在 socket 写顺序中分配 `uint32` 序号；要防止异步工作跨时间线提交，可用 `c.SendFrameInput(timeline, seq, msgID, body)` 显式绑定。只有服务器将输入列入 Cut 才说明它被封帧；本地写成功不是接纳。超出 TCP 额度、过了时间线或序号、未知消息等会返回本地错误、断线或由服务器回 `OnRejected`；不自动重发。普通房的 Latest 走原 `SendRoom`，不把它当成 Cut 内的输入。
- **接收顺序。** Begin 表示新边界，并不表示应用已有 `BaseFrame` 的状态。随后可有该边界的全量，以及从 `BaseFrame+1` 开始无孔的 Cut（含空帧）。每条 Cut 中按 `(Slot, Seq)` 升序应用；时间线错、漏帧、乱序或畸形包通过 `OnDisconnected` 报协议错误。回调可 `Send`，不要阻塞读循环。`FrameProgress()` 返回的是接收水位，**不是**游戏应用水位。
- **校准与重放。** 当前房主可 `c.SendFrameCheckpoint(timeline, K, bytes)` 发布 K 帧末尾的完整业务状态。直播时 K 可能落后于 `ReceivedThrough`：应用保留近期输入，先将世界恢复至 K，再重放 K+1…`ReceivedThrough`；不可把 K 的状态直接当作当前世界。SDK 不替应用解释快照、应用输入或确认模拟成功。缺状态/尾部时暂停模拟，用 `c.SyncFrames(timeline, appliedCursor)` 请求恢复（只传与已保存世界一致的游标），也可 `SyncFrames(0,0)` 冷启动。若历史不足，Begin 后的 `Rejected{Op:91, Code:StaleSeq}` 表示等候全量；收到新 Begin + Checkpoint 和连续尾部再继续。房主可在等待时发布自己确实持有的边界全量。
- **宽度和限制。** 时间线、帧号、游标都是 `uint64`（TS 为 `bigint`），不要经 JS `number`、浮点 JSON 中转。槽、输入序号、消息号均为 `uint32`。输入正文最多 1 KiB，全量正文最多 64 KiB，且连同 16 字节 FC 头不得超过 `MaxPayloadBytes`；将它设置为实际 relay 的单包上限。`SnapshotMaxBytes` 也是发送全量的上限。

## 扩展控制帧

`OnControl(op, fn)` 接收任意控制帧操作码。内置处理过的操作码处理完也会交给它。不认识、也没注册回调的控制帧会被丢弃。发控制帧用 `SendControl`。

## 测试

```sh
go test -race ./client/relay
```

房间目录用 `ROOST_REDIS_TEST_ADDR` 或 `ROOST_DATAENGINE_IT_REDIS_ADDR` 指向的 Redis。都没设时用内存目录，日志里会写明。

`peer_test.go` 在测试进程里起真实的 `service/relay` 和 `service/lobby`。account、NATS、etcd 换成进程内的等价物，relay 向 lobby 的验权直接调 `lobby.HandleRelayVerifyData`。换 host 的用例在 `host_test.go`。

同一个测试二进制以 `ROOST_RELAYPEER_SERVE=1` 运行时不跑用例，只当对端进程，C# 和 TS 的测试用它。往 `POST <lobby_url>/harness/admission` 发 `{"mode":"ok|reject|down"}` 可以切换验权结果，用来测重连遇到 `lobby_rejected` 和 `lobby_unavailable` 的情况。

## 限制

- Go SDK 只连 TCP，不支持 WebSocket。ticket 的 `RelayAddr` 是 `ws://` 时 `Connect` 直接报错；建房、加入时要 `transport: tcp`。
- 回调慢会拖住收帧，进而被 relay 当慢连接断开。回调里的重活交给别的 goroutine。
- 换 host 期间（宽限期或选人期间）发给房主的游戏帧会被 relay 丢弃，SDK 不缓存、不重发。`OnHostChanging` 会通知你，每次换 host 至多一次；要不要等 `HostChanged` 后重发由游戏决定。
- SDK 不维护离线座位表。游戏自己维护的话，收到原因为 kicked 的 `MemberLeft` 要删掉座位。
- SDK 不自动排候选顺序。要按前台状态排，房主自己调 `SetSuccessors`。
- 自带的压缩方式要房间里每个客户端都配上，否则新房主拿到 `ErrUnknownCompression`，接手时没有状态。
- deflate 和 zstd 在真实状态上的差距没有测过。换压缩方式前先量自己的状态。
