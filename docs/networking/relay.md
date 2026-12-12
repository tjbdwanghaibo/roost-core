# 转发服 relay

relay 是开房间玩法的转发服。房主的客户端就是 host，玩法逻辑跑在它上面；relay 只在房主和成员之间转发帧，并在房主离开时把房主身份交给另一个成员。写客户端 SDK、部署 relay、或者排查进房和换房主的问题时读这篇。大厅一侧（建房、join、发令牌）见 [LOBBY](lobby.md)。

FPS、派对、竞速等客户端房主制玩法，如果要用房主快照重连和换主、但不要求每条状态不丢，见[尽力恢复接入方案](relay-hosted-recovery.md)。

房主仍管房，但两名成员想交换轻量消息时，见[房主中转与成员定向中继：接法、流量与帧头](relay-routing-modes.md)。

## 最短接法

新工程用 `roost project new <name> -module <go-module> -template lobby`，生成的工程托管 account、lobby、relay 和独立的 rank 四个服务。只有 lobby 调用 rank；对玩法载荷，relay 仍然只做透明转发。已有工程用 `roost add relay`，工程里还没有托管 account 时会一并声明。

手写装配时只需要一行，NATS、etcd 和 Redis 的 Mod 照常作为共享 Mod：

```go
a.RegisterServer(relay.ServiceName, relay.NewServer(), relay.NewMod())
```

`relay` 段的基本接入配置如下；Redis 配置需与 Lobby 指向同一数据库或 Cluster：

```yaml
relay:
  listen: ":7100"
  advertise_addr: "10.0.0.5:7100"
  token_key_env: ROOST_RELAY_TOKEN_KEY
  subject: roost.party.lobby
  registry_prefix: /party/relays/
```

令牌密钥放在 `token_key_env` 指向的环境变量里，与 lobby 用同一个变量，至少 16 字节。完整配置见第 6.1 节，各项缺省值见第 4 节。

代码位置：

| 目录 | 内容 |
|---|---|
| `service/relay` | 转发核心 |
| `wiring/relay` | Mod 与 Server |
| `client/wire/relay.go` | 帧头编码，客户端 SDK 共用 |
| `service/relay/token` | relay 令牌，lobby 签发、relay 校验 |

## 1. 职责与边界

- relay 只转发，不做逻辑。它只读 `client/wire` 的帧头（通道、槽位），不解析数据帧的载荷。
- relay 不做帧同步、状态校验、反作弊和断线托管。
- 普通房与 DL1 会话房（`session`）只活在分配到的那个 relay 实例的内存里，不迁移；relay 进程崩溃或停机时房间丢失，客户端看到连接断开，lobby 的房间记录随 TTL 消失。需跨 Relay 进程接管与停机重连的 DL1 可接管房（`recoverable`）见 [Relay DL1 交付](relay-delivery.md)。
- 房主走了会换 host（第 4A 节）。relay 只管“谁是房主”，存房主推来的最新快照，换 host 时原样交出去。它不解析快照，也不保证玩法状态连续。
- 每条连接进房前都向 lobby 验权（第 3 节第 2 步）。被踢的名单以 lobby 为准。

## 2. 帧格式

relay 和 Gate 用同一个 16 字节包头 `RS | 版本 | flags | message_id | seq | 载荷长度`，见 [client/README](../../client/README.md)。区别在下面几个字段的含义：

| 字段 | relay 帧上的含义 |
|---|---|
| flags bits3..4 | 通道：`01` 游戏、`10` 房间、`11` 控制；`00` 只用于连接上的第一帧（令牌） |
| flags bits0..2 | 数据帧上归游戏（推送位、载荷类型），relay 原样带过；控制帧上必须为 0 |
| flags bits5..7 | 保留，必须为 0 |
| seq | 槽位：客户端发出的帧写**目标槽位**（0 = 全体），relay 转出的帧改写为**发送者槽位**；控制帧上是控制对象的槽位 |
| message_id | 数据帧上归游戏（可以为 0）；控制帧上是操作码（非 0） |

编解码要用 relay 专用的函数：

- Gate 的 `wire.Validate / Read / Write` 不认通道位，relay 帧发到 Gate 会被当成非法包拒绝。
- relay 连接用 `wire.ReadRelay / WriteRelay / EncodeRelay / DecodeRelay`。

金样文件是 `client/spec/relay-packets.json`，由 `client/wire` 的 `TestRelayProtocolGolden` 锁住，Go、C#、TS 三份 SDK 的测试都读这一份。Gate 帧的金样仍是 `client/spec/packets.json`。

WebSocket 接入（`relay.ws_listen`）的规则：

- relay 写给客户端的每条二进制消息恰好是一帧。
- 客户端发来的帧拆成几条消息，或者几帧合在一条消息里，relay 都能读。
- 帧格式、令牌、转发和限额与 TCP 完全相同。

### 2.1 转发规则

| 通道 | 发送者 | 目标（seq） | 收件人 |
|---|---|---|---|
| 游戏 | 成员 | 不看 | 只有房主，seq = 成员槽位 |
| 游戏 | 房主 | 某个槽位或 0 | 那个成员，或全体成员；seq = 房主槽位 |
| 房间 | 任何人 | 某个槽位或 0 | 那个人（房主也可以），或除自己以外的全体；seq = 发送者槽位 |

目标不在线的帧丢弃。被禁言账号的房间帧丢弃，游戏帧照常转发。

### 2.2 控制帧

| 操作码 | 方向 | seq | 载荷 |
|---|---|---|---|
| 1 `Welcome` | relay → 刚进房的连接 | 自己的槽位 | `[角色 1B：1 房主 / 2 成员][房主槽位 4B 大端][epoch 8B 大端]`，固定 13 字节 |
| 2 `MemberJoined` | relay → 房主 | 成员槽位 | `[原因 1B][账号]`；原因 0 = 新加入，3 = 同一账号重连顶掉旧连接（槽位不变） |
| 3 `MemberLeft` | relay → 房主 | 成员槽位 | `[原因 1B][账号]` |
| 4 `Closed` | relay → 某条连接，随后断开 | 0 | `[原因 1B]`；发送队列满被断开的连接收不到 |
| 5 `Muted` | relay → 被禁言 / 解除的成员 | 自己的槽位 | `[1 禁言 / 0 解除]`；被禁言的账号重连后在 Welcome 之后再收到一次 |
| 16 `Kick` | 房主 → relay | 要踢的槽位（在线或有座位但离线的都行） | 无；该账号在房间存续期间不能再进 |
| 17 `Mute` | 房主 → relay | 要禁言的槽位 | `[1 禁言 / 0 解除]` |
| 32 `Ping` | 客户端 → relay | 0 | 不透明，至多 16 字节；重置空闲计时 |
| 33 `Pong` | relay → 客户端 | 0 | 原样带回 Ping 的载荷 |

- 成员发 `Kick` / `Mute` 不生效。
- 不认识的操作码丢弃，留给协议扩展。64～127 是换 host 与前台上报（第 2.3 节）。
- `Welcome` 里的房主槽位是当前房主的槽位。换过 host 之后它不一定是 1；正在选新房主时为 0。
- `Welcome` 里的 epoch 是 relay 此刻的 host_epoch。选人阶段进房的连接拿到的是已经加过 1 的新一轮，和 `HostChanging` 的约定相同。这样换过 host 之后才进房、或者重连回来的客户端，不用等下一次换 host 就知道房间的 epoch。三份 SDK 收到 `Welcome` 时都按它更新 `Role` 的 epoch。

`Closed` 和 `MemberLeft` 的原因码：

| 码 | 名字 | 含义 |
|---|---|---|
| 1 | `disconnected` | 连接断开 |
| 2 | `kicked` | 被房主踢出 |
| 3 | `replaced` | 同一账号的新连接顶掉了这一条 |
| 4 | `room_closed` | 房主走了且选不出新房主 |
| 5 | `frame_too_big` | 单帧超过上限 |
| 6 | `rate_limited` | 每秒帧数超过上限 |
| 7 | `slow_consumer` | 发送队列满。被断开的连接收不到 `Closed`，只出现在 `MemberLeft` 和房间报告里 |
| 8 | `idle_timeout` | 连接上太久没有任何帧，或房间里只剩房主太久 |
| 9 | `protocol` | 帧头非法、首帧不是令牌、控制帧格式错误 |
| 10 | `token_rejected` | 令牌验签失败、过期或不是发给本实例的 |
| 11 | `room_not_found` | 令牌对应的房间不存在：房主还没到，或房间已关闭 |
| 12 | `room_full` | 在线人数已达令牌里的上限 |
| 13 | `shutdown` | relay 停机 |
| 14 | `left` | 经 lobby 的 leave 或 `Leave` 控制帧离开 |
| 15 | `lobby_rejected` | lobby 验权不让进 |
| 16 | `lobby_unavailable` | 向 lobby 验权失败或超时 |

### 2.3 换 host 的控制帧

整数都是大端。`epoch` 是 8 字节的 host_epoch：建房时为 0，每次换 host 加 1。64～79 由 relay 发出，80～95 由客户端发出。金样在 `client/spec/relay-packets.json` 里从 `relay_you_are_member` 开始的条目；前台上报是 `relay_presence` 和 `relay_member_presence`。

| 操作码 | 方向 | seq | 载荷 |
|---|---|---|---|
| 64 `YouAreMember` | relay → 被换下的旧房主、超时的候选 | 自己的槽位 | `[epoch 8B]` |
| 65 `YouAreHost` | relay → 新房主候选 | 自己的槽位 | 见下 |
| 66 `HostChanging` | relay → 发给房主的游戏帧被丢掉的成员 | 0 | `[epoch 8B]`；每次换 host 每个成员最多一条。宽限期内是当前 epoch，选人阶段是新 epoch |
| 67 `HostChanged` | relay → 房间里在线的每个人（含新房主） | 新房主槽位 | `[epoch 8B][新房主账号 UTF-8]` |
| 68 `HostResumed` | relay → 成员：房主在宽限期内回来了 | 房主槽位 | `[epoch 8B]` |
| 69 `Rejected` | relay → 发快照 / 转交的连接，连接保留 | 0 | `[被拒的操作码 1B][原因 1B][seq 8B]`；seq 是被拒快照的 seq，转交为 0。原因见下表 |
| 70 `MemberPresence` | relay → 当前房主 | 上报的成员的槽位 | `[1 前台 / 0 后台]`，即成员 `Presence` 的载荷 |
| 73 `ShortAccept` | relay → 发过 `ShortOffer` 的连接 | 0 | `[01]`；接受普通房定向短头。这一帧在发送队列里是切换边界，之后 relay 发给这条连接的定向数据帧可以用短头 |
| 80 `Transfer` | 房主 → relay | 目标槽位 | `[epoch 8B][交接数据]`：epoch 是房主发起转交时的任期，不等于此刻的 epoch 时拒收（`Rejected{stale_epoch}`，见第 4A 节）；交接数据不透明，不超过 `snapshot_max_bytes` |
| 81 `Leave` | 任何人 → relay | 0 | 无；relay 回 `Closed{left}` 后断开 |
| 82 `Successors` | 房主 → relay | 0 | 槽位列表，每个 4B，至多 256 个 |
| 83 `Snapshot` | 房主 → relay | 0 | `[seq 8B][快照字节]`；快照字节不超过 `snapshot_max_bytes` |
| 84 `HostReady` | 新房主候选 → relay | 0 | `[epoch 8B]`，等于 `YouAreHost` 里的 epoch |
| 85 `Presence` | 任何成员 → relay | 0 | `[1 前台 / 0 后台]`；别的长度或取值按协议错误断开（与 `Mute` 一致） |
| 88 `ShortOffer` | 客户端 → relay，收到 `Welcome` 之后 | 0 | `[01]`；请求普通房定向短头，只在票据带 `short_header: true`、客户端也开了开关时发 |

短头协商的两帧本身总是 RS 格式，规则和短头的编码见[定向短头 SH1](relay-routing-modes.md#在普通房启用短头-v1sh1)，金样是 `client/spec/relay-short-v1.json`。同一区间里，DL1 用 71、72、86、87，见 [DL1 线上格式](relay-delivery-wire.md)；房间时钟 FC1 用 74～76、89～91，见 [FC1](relay-optional-frame-sync.md#线上格式rs-控制通道外层-slot0整数大端)。

`Rejected` 的原因码：

| 码 | 名字 | 含义 |
|---|---|---|
| 1 | `too_big` | 快照或交接数据超过 `snapshot_max_bytes` |
| 2 | `too_soon` | 离上一份快照不到 `snapshot_min_interval` |
| 3 | `stale_seq` | 快照 seq 不大于 relay 存着的那一份 |
| 4 | `bad_target` | 转交的目标不在线，或是房主自己 |
| 5 | `not_host` | 发送者此刻不是房主 |
| 6 | `stale_epoch` | 转交带的 epoch 不是此刻的房主任期 |

`YouAreHost` 的载荷：

```
[epoch 8B][来源 1B：0 无 / 1 交接数据 / 2 快照][快照 seq 8B][快照年龄毫秒 4B][成员数 2B]
成员数 × { [槽位 4B][在线 1B：1 / 0][账号长度 2B][账号 UTF-8] }
[状态字节：剩下的全部]
```

- 成员名单是房间里有座位的账号，按槽位排列。离线的和旧房主都在里面，被踢的不在。
- 快照 seq 不管来源，都是 relay 存着的最新一份快照的 seq。还没有快照时为 0，见第 4A 节的“快照”。
- 快照年龄是 relay 收到快照到发出这一帧的毫秒数，和时钟无关。它只在来源为快照时给，新房主据此知道快照落后了多少；其余来源为 0。
- 这一帧可以大于 `max_payload_bytes`，最大约为 `snapshot_max_bytes` 加成员名单。客户端读 relay 帧的上限要按它放大。

#### 状态字节的压缩方式

这是三份 SDK 之间的约定，relay 不解析。

`Snapshot` 的快照字节和 `Transfer` 的交接数据（也就是 `YouAreHost` 的状态字节）非空时是 `[压缩方式 1B][压缩后的字节]`。空的就是空，不带标识，收到时当空状态。

| 标识 | 压缩方式 |
|---|---|
| 0 | 不压缩 |
| 1 | RFC 1951 原始 deflate，三份 SDK 的缺省 |
| 2～255 | 归游戏自带的压缩方式。SDK README 的示例里 zstd 用 2、LZ4 用 3 |

收到时按标识选解压方式：游戏自己配的压缩方式，或者内置的 0 / 1。出错时有两种情况，都当没有状态交给游戏：

- 标识不认识：新房主拿到明确的“不认识的压缩方式”错误。Go 是 `ErrUnknownCompression`，C# 是 `RelayUnknownCompressionException`，TS 是 `UnknownCompressionError`。
- 标识认识、内容坏了：解压错误。

`snapshot_max_bytes` 按带标识的字节算。

#### 前台上报

成员发 `Presence` 告诉房主自己在前台还是后台。

- relay 只检查格式，改写成 `MemberPresence{成员槽位}` 转给当前已就绪的房主，不记状态。
- 宽限期和选人阶段没有房主，这时的 `Presence` 丢弃。发送者就是房主时也丢弃。
- 这一帧计入每连接帧率限额 `frames_per_second`，不另设限流。
- SDK 记下自己的状态，在收到 `HostChanged`、以及每次连上（含自动重连）之后自动重发，新房主不用问。从没设过时不发。
- 成员可以谎报，后果只是影响候选顺序。

房主一侧：

- TS 的 `WebHost` 在游戏没有显式调用 `setSuccessors` 时，自动把前台成员按槽位升序排在前面，再声明 `Successors`。游戏声明过的以游戏为准。页面隐藏、让出房主时也按这个顺序。
- Go 和 C# 只提供 `SetForeground` 与 `OnMemberPresence`，不自动排。

## 3. 连接与进房

一条连接从接入到进房，依次经过下面几步。

1. 出示令牌。接入后 `relay.auth_timeout` 内要送来第一帧：`message_id=0`、`flags=0`，载荷是 lobby 签的 `rt1` 令牌原文。不支持 Gate 的连接代号信封。验签失败、过期、实例名不是本实例时，收到 `Closed{token_rejected}`。
2. 向 lobby 验权。每条连接都做，重连也一样。
   - 先按本地状态挡掉显然进不来的：房间不在而令牌不是 host、关过的房间号，收到 `Closed{room_not_found}`；本地记着被踢，收到 `Closed{kicked}`。
   - 然后经 NATS request 问 lobby（第 5 节）。请求带上房间、账号、本实例名，以及“这条连接要建房”（房间不在、令牌是 host）。lobby 只核对能不能进房，不核对角色。
   - lobby 拒绝：`Closed{lobby_rejected}`。
   - lobby 出错、`relay.admit_timeout`（缺省 2s）内没有应答、没有 lobby 在订阅：`Closed{lobby_unavailable}`。这是失败即关闭：lobby 不可用时新连接和重连都进不来，已连上的不受影响。
3. 建房。房间不存在时，只有 host 令牌能建房。这条连接是房主，占槽位 1。房间人数上限取这张令牌里的值，含房主。令牌过期前房主没到，房间就不存在，什么也不用清理。
4. 定角色。房间存在时，角色按房间状态定：只有 relay 记着的当前房主连接是房主，令牌里的角色字段不看。换 host 之后，旧房主拿着没过期的 host 令牌重连，也只是成员。宽限期内房主用同一账号回来，仍是房主（第 4A 节）。
5. 顶号。同一账号已在线时，新连接顶掉旧连接，旧的收到 `Closed{replaced}`。槽位与角色不变，房主收到 `MemberJoined{replaced}`。在线名单没变，所以 lobby 收不到进出报告。正在等 `HostReady` 的候选被顶号时，`YouAreHost` 重新发给新连接，重新计时。
6. 分槽位。**槽位属于账号**，房间存续期间不变。
   - 成员下线后座位留着，同一账号回来拿回原来的槽位。
   - 新账号取下一个没用过的槽位，所以槽位小的就是进房早的。换 host 兜底选人靠这一点。房主声明的候选顺序也不会因为槽位复用指错人。
   - 在线人数已到上限时收到 `Closed{room_full}`。在线人数含房主，宽限期内含断线的房主。
7. 被踢。被踢的连接收到 `Closed{kicked}` 后断开，座位删掉。
   - 报告里 `room.member_left` 的原因是 `kicked`。lobby 据此把账号记进被踢名单，这份名单是权威的，之后 join 和验权都拒绝它。
   - relay 本地也记一份，房间存续期间有效。同一个 relay 上被踢的人再连，直接收到 `Closed{kicked}`，不用等 lobby。relay 重启后本地记录没了，由 lobby 的名单挡住，收到 `Closed{lobby_rejected}`。
   - 有座位但不在线的槽位也能踢。已开始的房间里，掉线的人一直占着 lobby 的席位，要房主踢掉才空出来。处理和踢在线的人一样：记下账号、删座位、报 `member_left{kicked}`，房主收到 `MemberLeft{kicked}` 作为确认。槽位上没有座位（没人用过、已经踢过）时什么也不做。
   - 被踢的人不会再当候选。座位删了，它就不在 `YouAreHost` 的成员名单里。槽位不复用、账号进不来，这个槽位不会再有在线连接；房主声明的 `Successors` 里留着它也会被跳过。
8. 关房。
   - 房主走了而没有在线成员：立即关房，`Closed{room_closed}`。
   - 换 host 时候选都不行（都超时或断开）：关房，在线的人收到 `Closed{room_closed}`。
   - 只剩房主超过 `relay.empty_room_timeout`：关房，`Closed{idle_timeout}`。
   - 关过的房间号在 `relay.closed_room_retention` 内不能重建，挡住还没过期的 host 令牌。

## 4. 限额与缺省值

| 配置 | 缺省 | 超限 | 取值理由 |
|---|---|---|---|
| `max_payload_bytes` | 64 KiB | 断开（`frame_too_big`） | 房主一次广播的全量状态够用；更大的数据由游戏分片 |
| `frames_per_second` | 200 | 断开（`rate_limited`） | 60Hz 游戏帧 + 房间帧 + 心跳的数倍；所有通道合计，突发量是一秒的额度 |
| `room_frames_per_second` | 30 | 丢这一帧，连接保留 | 聊天、表情、语音包（20ms 一包 = 50/s 时需调高）；语音不能挤掉游戏通道 |
| `room_bytes_per_second` | 64 KiB | 丢这一帧，连接保留 | 语音 16～64 kbps 的数倍；不能小于 `max_payload_bytes` |
| `delivery_room_bytes_per_second` | 8 MiB/s，每房 | DL1 新发布超额回 `busy`（稍后重试），不进入提交；单笔发布的扇出报价超过一秒额度时回 `too_big`（重试也不会成功）；不影响其他房 | 按收件人数与 RS 字节预算，严格操作预留离线义务；已经提交的回放不重复扣费。不是全进程或物理网卡限速 |
| `send_queue_frames` | 1024 | 断开这一条（`slow_consumer`） | 排队 + 正在写的帧；放帧的一方从不等待 |
| `send_queue_bytes` | 4 MiB | 同上 | 至少两个满帧 |
| `idle_timeout` | 30s | 断开（`idle_timeout`） | 客户端约 10s 发一次 Ping |
| `auth_timeout` | 5s | 断开（`idle_timeout`） | |
| `write_timeout` | 10s | 断开这一条 | 一次写 socket 的期限 |
| `empty_room_timeout` | 10m | 关房 | 房主等人进房的上限；DL1 可接管房没有候选可选时，等后来席位的上限也是它 |
| `closed_room_retention` | 2m | — | 不短于 lobby 的令牌有效期（缺省 30s） |
| `heartbeat_interval` | 5s | — | 明显短于 `lobby.room_ttl`（推荐 room_ttl/3） |
| `host_idle_timeout` | 2s | 房主连接断开（`idle_timeout`），进宽限期 | 房主约每 0.6s 发一帧；一直在广播时不用另发 Ping |
| `host_grace` | 5s | 期满换 host | |
| `host_ready_timeout` | 10s | 换下一个候选 | |
| `snapshot_min_interval` | 1s | 拒收（`Rejected{too_soon}`） | SDK 缺省每 3s 推一次 |
| `snapshot_max_bytes` | 256 KiB，至多 16 MiB | 不到两倍：拒收（`Rejected{too_big}`），连接保留；超过两倍：断开（`frame_too_big`） | 按压缩后字节算；转交的交接数据同一上限 |
| `admit_timeout` | 2s | 拒绝这条连接（`lobby_unavailable`） | 一次 Redis 读加两次 NATS 往返的数倍 |

几个限额之间的关系：

- `send_queue_bytes` 至少要放得下一份带满快照的 `YouAreHost` 和一个满帧，即 `snapshot_max_bytes + max_payload_bytes + 16 KiB` 余量。否则候选会被当成慢连接断开。
- 配了 DL1 策略的实例，发送队列按类别保留额度（控制帧与完整值各八分之一，严格操作四分之一），一类消息用不到整条队列。启动时另外核对：队列的四分之三（帧数和字节）放得下一份最大的检查点（`min(384 KiB, snapshot_max_bytes + 8 KiB)`，按 `max_payload_bytes` 分片）加一页恢复尾部（队列的八分之一，至少一个满帧）；队列的八分之五放得下一份同样大小的 Latest 完整值。不满足时拒绝启动。
- 快照与转交帧不受 `max_payload_bytes` 限制。relay 读帧时先看帧头，这两种帧的载荷上限是 `snapshot_max_bytes + 8`，8 字节是快照的 seq 或转交的 epoch。超过它但不到两倍的，载荷直接丢掉、不进内存，回 `Rejected{too_big}`。
- 所以 WebSocket 单条消息的上限取 `max(max_payload_bytes, 2 × snapshot_max_bytes + 8) + 16`。

### 内存预算

- 每条连接最多驻留 `send_queue_bytes`。多个收件人共用同一份编码好的帧。
- 每个房间另存最新一份快照。快照缓存的上限约为“房间数 × `snapshot_max_bytes`”，缺省值下 1000 个房间约 250 MiB。
- 换 host 期间再加一份交接数据。

### 超时的实现方式

空闲超时和令牌首帧超时用每条连接一个计时器检查最后一帧的时间，不用读期限。WebSocket 接入在读期限到期时会直接关掉整条连接，relay 就来不及发 `Closed`。用计时器后，TCP 与 WebSocket 都先收到 `Closed{idle_timeout}` 再断开。

写期限照常使用：`writeLoop` 每批写前设 `now + write_timeout`，写完不清。WebSocket 上，共用的 `wsconn` 只在一次读写进行期间把期限交给底层库，所以旧期限不会作用于之后的写。Gate 的 WebSocket 会话也是这样，见 [GATEWAY](gateway.md) 的“WebSocket 接入”一节。

## 4A. 换 host

每个房间有三种状态：

| 状态 | 含义 |
|---|---|
| **有房主** | 正常转发 |
| **宽限期** | 房主断线，等它回来 |
| **选人** | 等候选回 `HostReady` |

房间的全部处理都在房间锁内执行，包括连接进出、控制帧和两个计时器。所以下面的切换步骤是单线程的，步骤之间插不进别的事件。

### 触发

| 触发 | 宽限期 | 交给新房主的状态 |
|---|---|---|
| 房主发 `Transfer{slot, epoch, 交接数据}` | 不等；epoch 必须是此刻的房主任期，否则 `Rejected{stale_epoch}`；目标必须在线、不是自己，否则 `Rejected{bad_target}` | 交接数据（来源 1） |
| 房主发 `Leave`，或 lobby 发来 leave 命令 | 不等 | relay 存的最新快照（来源 2），没有就空（来源 0） |
| 房主断线：读写出错、`host_idle_timeout` 内没有任何帧、超限被断开 | 等 `host_grace`；没有在线成员就直接关房 | 同上 |

### 宽限期

- 宽限期内房主用同一账号重连回来（先向 lobby join 拿新令牌），仍是房主。收到 `Welcome{host}` 之后，relay 把此刻在线的成员逐个用 `MemberJoined` 再告诉它一遍；成员收到 `HostResumed`。浏览器刷新页面走的就是这条路。
- 这时 epoch 不变。lobby 看到的是房主下线又上线（member_left / member_joined），不是 host_changed。
- 宽限期内 lobby 发来这个房主的 leave 命令：不再等，立即换 host。
- 宽限期内成员发给房主的游戏帧丢弃，发送者收到 `HostChanging`。

### 主动转交绑定任期

主动转交绑定发起时的连接与房主任期，三份 SDK 和 relay 的规则一致。SDK 在发帧之前压缩交接数据，这期间房主可能转出去又转回来（A→B→A，epoch 0→2），也可能断线重连。

- SDK 发起时记下连接与 `epoch`，压缩完再核对，变了就不发。Go 返回 `ErrTransferStale`，C# 返回 `RelayTransferResult.Stale`，TS 的 `transfer` 返回 `false`。
- 核对通过后，帧带着这个 `epoch` 发出。核对之后、帧到达之前任期仍可能变化，所以 relay 应用时再核对一次：不等于此刻的 epoch 就回 `Rejected{stale_epoch}`，房间不变。
- 宽限期内重连回来 epoch 不变。旧连接上准备的转交由 SDK 的连接核对挡下；旧连接已断，帧也到不了 relay。

### 切换步骤

1. 进入选人状态，epoch 加 1。
2. 主动转交时旧房主的连接还在：它降为成员，收到 `YouAreMember{epoch}`。之后它发的游戏帧按成员帧处理（选人期间丢弃，之后转给新房主），踢人、禁言、快照、转交都不再生效。
3. 选人期间成员发给房主的游戏帧丢弃，发送者收到一次 `HostChanging{epoch}`。relay 不缓存，要不要重发由游戏决定。房间通道照常转发。
4. 选人：
   - 主动转交时选目标。
   - 否则按房主最近一次 `Successors` 声明的顺序，取第一个在线、这一轮没试过的成员。
   - 没有声明或候选都不在，取在线成员里槽位最小的，也就是最早进房的。
   - 旧房主不当这一轮的候选。
   - 给选中的人发 `YouAreHost{epoch, 成员名单, 交接数据或快照}`。选人期间成员进出的 `MemberJoined` / `MemberLeft` 发给这个候选。
5. 候选要在 `host_ready_timeout` 内回 `HostReady{epoch}`。超时的候选收到 `YouAreMember{epoch}`，换下一个；断开的换下一个；都不行就关房（DL1 可接管房先等后来的席位，见[候选恢复流](relay-delivery-wire.md#候选恢复流)）。迟到的、epoch 不对的、不是当前候选发的 `HostReady` 忽略。
6. 收到 `HostReady`：它成为新房主，房间里在线的每个人收到 `HostChanged{epoch, 槽位, 账号}`，转发恢复。候选顺序清空，由新房主重新声明。
7. 向 lobby 报告 `room.host_changed`（第 5 节），lobby 按 epoch 做 CAS。

### 快照

- relay 只认当前房主发的快照，否则回 `Rejected{not_host}`。每个房间只存最新一份，relay 不压缩、不解压、不解析。
- seq 在房间内必须递增，跨房主也一样，否则回 `Rejected{stale_seq}`。新房主从 `YouAreHost` 里的快照 seq 往上接。不管来源是交接数据还是快照，这个 seq 都是 relay 存着的最新那份的 seq。三份 SDK 另外取 `max(本地, YouAreHost 的 seq, epoch<<32) + 1`，两条规则同时满足。
- 同一个房主的两份快照之间不少于 `snapshot_min_interval`，否则回 `Rejected{too_soon}`。换了房主重新算。
- 快照在换 host 之后仍保留，直到新房主推来更新的一份。新房主刚接手就又走了，下一个候选拿到的仍是最近的那份。

relay 只按 seq 判断新旧，分不出“新任期里发来的旧状态”。所以 SDK 保证每一份快照属于准备它时的连接与房主任期，三份 SDK 一致：

- 开始准备（取状态、压缩）之前记下当前连接与 `epoch`，分配 seq 之前核对。期间换过（例如 A→B→A，epoch 0→2，或者断线重连）就丢弃这一份：不发、不占 seq。Go 返回 `ErrSnapshotStale`，C# 返回 `RelaySnapshotResult.Stale`，TS 的 `pushSnapshot` 返回 `undefined`。
- 核对通过、seq 已分配之后才换任期的那一份，会因为 seq 不递增被 relay 拒收，因为新任期的 seq 不低于 `epoch<<32`。
- 游戏自己传入状态时（`Snapshot(state)` / `pushSnapshot(data)`），SDK 只能绑定调用时的任期。状态要在调用时刻取。

同一任期里可以并发推快照：游戏从几处同时调，或手动推与定时推重叠。TS 的定时推送在 `take` 慢于 `intervalMs` 时也会叠上来。这时以**发起顺序**为准，后发起的胜出，三份 SDK 一致：

- 每份在开始准备时取一个递增的发起号，分配 seq 时在同一把锁里核对。已经有比它晚发起的一份分配过 seq，这一份就丢弃：不发、不占 seq，报告方式与换任期相同（Go `ErrSnapshotStale`、C# `Stale`、TS `undefined`）。
- 这样先发起、但取状态或压缩更慢的那份，不会拿到更大的 seq 去盖掉后发起的较新状态。
- 晚发起的一份因最小间隔等原因没发出时不算，较早那份照常可发。

### 停顿与丢失的估算

断线的情况，按缺省值：

- 停顿：发现断线约 2s（`host_idle_timeout`）+ 宽限期 5s + 新房主回 `HostReady` 的时间。
- 丢失：只能以 Relay 实际收到的最近快照为准。按 3s 间隔且每份都及时收到时，回退通常在一个间隔左右；快照未发、被拒、延迟或根本没有时，不存在 3s 的硬上限。

## 4B. 游戏层发送准则

先问一句：**如果收件人只看到最后一条，玩法结果还对吗？** 以下是游戏在调用 SDK **之前**做的取舍，不改变[转发规则](#21-转发规则)。如果需要由 Relay 为不同收件人合并队列、补齐操作或跨进程接管房间，需为玩法显式启用 [DL1 交付策略](relay-delivery.md)。[接入示例](relay-delivery-examples.md)与[验收边界](relay-delivery-acceptance.md)单列；本节仍适用于原协议。

| 要表达什么 | 谁发、何时发 | 能否只留最新一条 |
|---|---|---|
| 成员意图：「我按了一次铃」 | 成员按下时通过游戏通道发给房主。房主按发送者槽位判断这次操作是否有效，不采信成员自报的结果。 | 看输入含义：只关心当前值的摇杆方向可以覆盖；两次按键要保留两次，不能合成一个「已按下」。 |
| 完整状态：「这个光标现在在哪」 | 房主在游戏的发送时刻发当前完整位置；位置没变就不必每个渲染帧都发。 | 可以，前提是**同一对象、同一收件范围**，新值可独立使用，且玩法不需要中间轨迹。只覆盖尚未交给 SDK 的旧值。 |
| 一次性事件：「这次铃响了」 | 房主每接受一次操作，就把这一次结果发给需要听见的成员。 | 不可以。位置能用末值重建，两次铃声却不能用一个「正在响」还原。即使玩法自行合批，也要保留每次事件及其顺序。 |

### 发送前合并示例

下面用 [TS SDK](../../client/ts/README.md)；`101`～`103` 是本例自选的游戏消息号，字节内容由游戏编码。成员填 `ALL` **不是广播**。房主就绪后，全员都要听见的铃声用 `ALL` 广播给在线成员（不含房主自己）；只给一个成员补状态，就传它的槽位。

```ts
import { ALL, type RelayClient } from "@roost/client/relay";

// 成员每按一次调用一次；房主每确认一次调用一次。
export const pressBell = (member: RelayClient, intent: Uint8Array) => member.sendGame(ALL, 101, intent);
export const ringBell = (host: RelayClient, event: Uint8Array) => host.sendGame(ALL, 103, event);

// 一个光标、一组收件人用一个发送器。广播用 cursorOutput(host)，定向用 cursorOutput(host, slot)。
export function cursorOutput(host: RelayClient, target = ALL) {
  let latest: Uint8Array | undefined;
  return {
    moved(fullPosition: Uint8Array) { latest = fullPosition; },
    flush() { // 在游戏选定的发送时刻调用
      if (!latest) return true;
      if (!host.sendGame(target, 102, latest)) return false;
      latest = undefined;
      return true;
    },
  };
}
```

例如两次 `flush()` 之间同一个光标移动 12 次，两次按铃都被房主接受：房主只交给 SDK **1 份**末位置，但要发 **2 次**铃响。这里数的是发送调用，不是网络包数。TCP 和 WebSocket 在同一条连接上按序传输；游戏通道不是 UDP，也没有让新帧越过已发送旧帧的「不可靠模式」。发送成功不等于收件人执行成功。

### 增量基线与重连

增量不能照搬完整位置的合并方法。**基线**是收件人已经应用的那份状态。比如成员已有游戏版本 10，`10 → 11` 只改横坐标，`11 → 12` 只改纵坐标：跳过第一条，坐标就会拼错。要省成一次发送，房主可以直接发完整版本 12；只有能针对该成员的基线重新算出 `10 → 12` 时，才发合并后的增量。这些版本属于游戏，不是 relay 帧头的 `seq`（槽位），也不是 `host_epoch`（房主任期）。

| 时序 | 游戏该怎么做 |
|---|---|
| 成员断线 → 重新进房 → `Welcome` | 按新连接的角色和 epoch 行事。即使槽位和 epoch 都没变，也不能假定成员收到了离线期间的更新；等房主就绪，先向该槽位定向补当前全量，再从这份基线继续。 |
| 房主掉线 → 宽限期 → `HostResumed` | 原房主回来，epoch **不变**。宽限期发给房主的游戏帧已被丢弃；不要盲目补发按铃意图。先用当前权威状态对齐；是否补办一笔未确定的操作，要由游戏核对。 |
| 开始选人 → 候选接手状态并回 `HostReady` → `HostChanged` | 进入选人时 epoch **加一**，不是收到候选通知就能广播。新房主就绪后，以自己实际恢复的状态发新的全量；成员丢弃旧任期的基线及待发增量，再接新增量。 |

断线或换主时也要丢弃上例的旧发送器。`HostChanging` 是给发送者的丢帧提示，不是逐帧回执；relay 和 SDK 不会为断线或换主后的恢复而缓存、去重或重放这些游戏帧。换主用的 `Snapshot` 是交给候选房主的恢复资料，不会自动补给普通成员。控制帧和时序分别见[换 host 的控制帧](#23-换-host-的控制帧)与[换 host](#4a-换-host)。

## 5. 与 lobby 的契约

两边要写同一个 subject 和 registry 前缀：

| relay | lobby |
|---|---|
| `relay.subject` | `lobby.subject` |
| `relay.registry_prefix` | `lobby.relay_registry_prefix` |

通信通道：

| 方向 | 通道 | 内容 |
|---|---|---|
| relay → lobby | NATS `<subject>.events` | 房间报告（JSON）。`service/relay.Report` 的字段名与 `service/lobby.RoomEvent` 一致 |
| lobby → relay | NATS `<subject>.relay.<instance>` | 命令 `{"type":"leave","room","account"}`：把账号移出房间；活跃房的房主离开时按第 4A 节换主，不等于房主主动解散 |
| lobby → relay（request） | NATS `<subject>.relay.<instance>` | 命令 `{"type":"end_managed","room","account":"","boot_id"}`：结束一局托管房（见下面“托管房”）。`boot_id` 是本进程时，断开这一局的所有连接，把命令原样回到回信主题；对不上不回 |
| relay → lobby | etcd `<registry_prefix><instance>` | `{"instance","tcp_addr","ws_addr"}`；开启普通房短头时另有 `short_header: true` 和 `boot_id`，仅作能力提示；登记了交付策略、房间时钟策略或开了托管房时另有对应字段，见 [Lobby 手册 §5.1](lobby.md)。挂在 relay 自己的租约上（`relay.registry_ttl`） |
| relay → lobby | Redis 房间数样本 | 定期刷新当前实例 `Stats().Rooms`；只匹配 etcd 当前实例名与租约，过期或旧代的样本不参与负载排名 |
| relay → lobby | NATS request `<subject>.verify` | 验权（第 3 节第 2 步）：请求 `{"room","account","relay","create"}`，答复 `{"ok":true}` 或 `{"ok":false,"reason":...}`；lobby 用队列组 `lobby` 订阅，一个实例答复 |

### 房间报告

报告类型：

| 类型 | 何时发 |
|---|---|
| `room.heartbeat` | 建房时立即一条，之后每 `heartbeat_interval` 一条 |
| `room.member_joined` | 成员上线；宽限期内房主回来也报这条 |
| `room.member_left` | 成员下线；房主断线进宽限期也报这条，account 是房主 |
| `room.host_changed` | 新房主回了 `HostReady`，`account`、`slot` 是新房主 |
| `room.closed` | 房间关闭 |

字段约定：

- 每条带 `seq`，同一房间严格递增，从 1 开始。
- 每条带全量快照：`online`（在线账号，按槽位排列，含房主）、`host`、`epoch`。
- `host` / `epoch` 是**最近一个已就绪的房主**。选人期间仍是旧房主与旧 epoch，新房主回 `HostReady` 之后才变。所以 lobby 只按 epoch 做 CAS，就不会被半途的状态带偏。
- lobby 只用序号更大的报告改写在线名单，所以丢一条、乱序都不要紧。
- `reason` 是原因码的名字。lobby 读 `member_left` 上的 `kicked`（把账号记进被踢名单）和 `left`（主动离开，已开始的房间也不再留席位，见 [LOBBY](lobby.md) 的“加入、离开与房主”一节）。其余按掉线处理，只用于日志和排查。
- `slot` lobby 不读。
- 发送是尽力而为的（`PublishOnce`），发不出去只记日志。

### etcd 广播

Serve 开始后申请租约并登记地址和能力，租约丢了重新申请，正常停机时撤销。房间数另按秒采样，写入带 TTL 的 Redis 键；即使房间数不变也刷新有效期。房间增减不重写 etcd。租约消失后，残留的 Redis 样本不能让下线实例重新成为候选。若 Redis 在运行中不可用，负载变为未知，并不撤销 Relay 的 etcd 广告。但标准装配冷启动时 Redis Mod 会先检查连接；这不是对 Redis 整体停机时仍可启动或建房的承诺。选址与缺测规则见 [Lobby 手册 §5.1](lobby.md)。

### 实例名

实例名 `relay.instance` 不写时取 `<server_type>-<sid>`。只允许字母、数字、`_`、`-`，1～64 个字符。它是令牌里的 relay 实例，也是 etcd 键与命令主题的最后一段。

### 托管房

托管房是可信服务端经 lobby 的 Go 入口开的固定名单房间，谁能开、名单和结束规则见 [Lobby 手册 §7](lobby.md#7-托管房可信服务开的固定名单房间)。relay 一侧：

- `relay.managed_rooms: true` 时才在广播里写 `managed_boot`，lobby 只把托管房分给这样的实例。缺省关闭，普通房和 DL1 不受影响。
- 令牌是普通 `rt1`，房间号形如 `m1-<64 个十六进制字符>-<结束秒>`。验权请求另带本进程的 `boot_id`。
- 房间按房间号里的结束秒关闭：到点直接关掉所有连接的 socket，即使一直有流量。为了不被慢连接拖住，不保证客户端先收到 `Closed`；房间报告的原因是 `room_closed`。过了结束秒也不能再建这个房间。
- 收到 `end_managed` 时，先记住这个房间号直到结束秒，再断开这一局的所有连接，然后回执。所以回执到达时转发已经停止，已经验权通过、还没进房的房主也建不了房。
- relay 进程崩溃时托管房随之丢失，不迁移。

## 6. 接线与配置

装配就是“最短接法”里的那一行 `a.RegisterServer(relay.ServiceName, relay.NewServer(), relay.NewMod())`。各部分的职责：

- `relay.NewMod()` 依赖 NATS（`nats.raw`）、etcd（实例发现）和 Redis（房间数样本）。Init 读 `relay.*` 与令牌密钥；密钥放在 `relay.token_key_env` 指向的环境变量里，由 `token.KeyFromEnv` 读取。Provide 建好 relay，登记能力 `relay`（`*service/relay.Server`）。Mod 不起 goroutine。
- `service/relay.NewServer(config, reporter, admission)`：`admission`（`service/relay.Admission`）必填。wiring 接的是 NATS request（`<subject>.verify`），单测接模拟实现。
- `relay.NewServer()` 是 app.Service：
  - Init 开 TCP 监听；配了 `relay.ws_listen` 再开 WebSocket 监听，共用接入层 `infra/network/wsconn`。然后订阅命令主题，失败就起不来。
  - Serve 接受连接、定时心跳、维护 etcd 广播并刷新 Redis 房间数样本。
  - Shutdown 先停命令订阅，再关监听与全部房间（每条连接收到 `Closed{shutdown}`），最后撤销 etcd 租约。
- etcd Mod 的自动登记（`etcd.advertise_addr`）与 relay 的广播是两个键，互不影响。
- `service/relay.Server.Serve` 接受任意 `net.Listener`，可以对多个 listener 各调用一次。同一个房间里的连接可以来自不同的 listener，TCP 与 WebSocket 混在一起也行。

### 6.1 配置

```yaml
relay:
  listen: ":7100"
  advertise_addr: "10.0.0.5:7100"        # 客户端连 TCP 的地址，生产不要写回环
  token_key_env: ROOST_RELAY_TOKEN_KEY   # 与 lobby 同一个变量
  subject: roost.party.lobby             # 与 lobby.subject 相同
  registry_prefix: /party/relays/        # 与 lobby.relay_registry_prefix 相同
  # instance、registry_ttl 与第 4 节的限额都有缺省值
  # short_header: true                    # 可选：普通房定向短头；客户端也需 opt-in 并在本连接完成协商
  # managed_rooms: true                   # 可选：接受可信服务经 lobby 开的托管房，缺省关闭（第 5 节“托管房”）
  # frame_policies:                       # 可选：房间时钟 FC1 策略，不写不启用；lobby 按玩法用 frame_policy 选用
  #   duel60: {hz: 60, inputs: [1001], latest: [1002]}
  ws_listen: ":7101"                      # 可选：浏览器客户端
  ws_path: /relay                         # 缺省 /relay
  ws_advertise_addr: wss://relay1.example.com/relay   # 开了 ws_listen 就必填，经 etcd 广播为 ws_addr
  ws_allowed_origins: ["https://play.example.com"]    # 不带 Origin 的原生客户端总是放行；空表示拒绝所有浏览器页面
  # 换 host 与验权（缺省值见第 4 节）
  host_idle_timeout: 2s
  host_grace: 5s
  host_ready_timeout: 10s
  snapshot_min_interval: 1s
  snapshot_max_bytes: 262144
  admit_timeout: 2s
```

WebSocket 的几项规则：

- 单条消息上限取客户端可能发来的最大一帧，即 `service/relay.Config.MaxFrameBytes`，算法见第 4 节。
- 升级请求的期限取 `auth_timeout`。
- TLS（wss）由前置负载均衡终结。

`frame_policies` 的每一条：

| 键 | 说明 |
|---|---|
| `hz` | 必填，30 或 60 |
| `inputs` | 必填，至少一个。封帧的离散输入消息号，非零 uint32 十进制 |
| `latest` | 可选。走快通道、可覆盖的完整状态消息号，不能和 `inputs` 重叠 |

策略名只许小写字母、数字、`_`、`-`，1～64 个字符。`inputs` 与 `latest` 合计最多 256 个、互不重复。写错了进程起不来，`--check-config` 也查得出。用法见 [FC1](relay-optional-frame-sync.md)。

## 限制

- relay 不设按 IP 的连接限额，也不解析 `X-Forwarded-For`（WebSocket 监听不开放 `TrustedProxies`），防护依赖 lobby 签发令牌、每连接帧率与房间人数上限。
- 语音与游戏帧均走 TCP / WebSocket，暂无 UDP 通道，单个丢包会阻塞同连接后续帧。
- 换 host 不保证玩法状态完全连续（断线会丢失最后一份快照之后的变更），不支持投票选主、按延迟选主或多 host；relay 选人时不自动感知前后台状态，前台优先须由房主通过 `Successors` 显式声明。
- lobby 不可用时采取失败即关闭策略，新连接与重连均返回 `Closed{lobby_unavailable}`，已连接会话不受影响。
- 房间内的账号→槽位映射在存续期间只增不减（被踢除外）；普通房与 DL1 会话房（`session`）在 relay 进程重启或停机时会丢失全部已报告过的房间（停机 `Closed{shutdown}` 不触发自动重连，旧令牌重连将收到 `lobby_rejected` 或 `room_not_found`，SDK 不再重连，仅尚未被报告过的刚建房间不受影响）。需跨 Relay 进程接管与停机重连的 DL1 可接管房（`recoverable`）见 [Relay DL1 交付](relay-delivery.md)。
