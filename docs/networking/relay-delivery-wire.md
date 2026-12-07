# Relay DL1 扩展：联调契约

对应[交付设计](relay-delivery.md)。以下是实现契约，部署、互通及未通过项以最终验收为准。不是 Gate、KCP 的扩展。

## 能力协商

Lobby 对具备能力的游戏开放 `delivery` 策略：空值为原协议，`session`（会话房）、`recoverable`（可接管房）。扩展房使用签名的 `rt2.` 令牌；票据带 `delivery`、`policy`（玩法规则名）、`generation`（十进制字符串，实例接管代次，从 1 起）、`incarnation`（不复用的房间身份）。扩展客户端发送的首帧仍为 token 帧，正文是 ASCII `DL1\n` 然后紧接原 `rt2.` 票据；空策略仍按原样发送 `rt1.`。两者不匹配必须在占用席位前拒绝。Welcome 帧保持原样；扩展房只用 DL1 操作提交权威玩法数据，不能借原游戏通道绕过。旧版房间不接受 DL1 命令。房间通道的社交帧不具备交付保证。

## 帧与字段

使用 RS v2 控制帧：上行 message_id=86，下行 message_id=71，外层 seq=0。扩展正文为 `version:u8=1 | kind:u8 | metaLen:u16be | meta:UTF-8 JSON 对象 | body:原始字节`。元数据至多 4096 字节，帧总长另受服务端上限约束；批量或更大基线不能绕开上限。元数据禁止重复键、未知字段、非法 UTF-8 和类型不符。字段缺席即零值；元数据无秘密身份凭证。JSON 成员顺序不参与请求身份比较。payload 不做 base64。

元数据 Go 名 / JSON 名：`Request/request`（字符串；同一发送者一次逻辑请求重试不变），`Stream/stream`、`Key/key`、`Group/group`、`Code/code`、`Ref/ref`（字符串）；`Msg/msg`、`Target/target`、`From/from`（uint32，JSON 数字），`Slots/slots`（uint32 数组）；`Epoch/epoch`、`Cursor/cursor`、`Version/version`、`Base/base`、`After/after`、`Generation/generation`（uint64，在线上为规范十进制字符串，不能经 JS Number 舍入）。`TTL/ttl` 是 uint32 毫秒。`Target=0` 广播，指定 Target 是单席，Group 是当前经授权的命名组，不同时指定。From 和服务端游标不得由普通发布者伪造。Epoch 绑定房主任期，连接和接管代次另外核对。客户端从票据和 Welcome 获得上下文。

| kind | 方向与用途 |
|---|---|
| 1 Intent | 成员向房主提交待裁决意图。携 request、msg、body；重试同 ID。下发给房主时由 Relay 标记 from。 |
| 2 Event | 房主提交权威操作，或下行应收事件。request 是该操作自身 ID；裁决意图时 ref=原意图 ID、from=原意图席位（须匹配待决记录）。下行 cursor 是该席该流的连续序号。 |
| 3 Latest | 完整状态：msg、key（对象代次和属性组应编码在其中）、version、body。只覆盖同域较旧未写值。房主可带 `stream` + `after`：目标席位在该流上应用到第 `after` 条之后才下发，由该席的 Applied 放行。流序号是各席自己的（从获得读权时起算），所以 `after` 只能配单席 `target`；广播或组发布带 `after` 回 `rejected`，需要门控的广播改为逐席发布，或把依赖的数据放进事件正文。Delta、Transient 的 `after` 同此。成员上行状态不能带 `after`。 |
| 4 Delta | 相对状态：在 Latest 字段外带 base；不匹配时不能应用。 |
| 5 Transient | 到期提示：msg、ttl、body；不进严格日志。 |
| 6 Applied | 玩法应用后由该席按 stream、cursor 累计确认。账本跨房主任期和重连保留，所以换任期、重连之后把本地游标再确认一次是安全的，答复都不带 request：游标不超过已确认位置回 `applied(stream, 已确认位置)`，什么都不改；这条流的读权已被收回（移出组）或游标落在已结束的订阅义务之前，回 `reset(stream, group, 边界游标)`，和收回时发的那条相同，客户端把它当下界，不是失败；游标超过已下发的位置、或该席从没有过这条流，回 `rejected`，不能确认未获投递的未来。带旧任期的确认回 `stale`，按当前任期重发。回滚到旧存档的客户端从 Resume 的 `gap` 得知缺口，Applied 不报告缺口。恢复流 `authority` 没有 Applied。 |
| 7 Resume | 指定非空 stream、本地可信 cursor 接续历史。空 stream 且 cursor=0 是发现：只列该席有权读取的流，每条回 `Receipt(resume_required,stream)`。SDK 在进房/重连时发现，并从本地游标（未知流为 0）续读；无需等待下一条实时事件。发现通知 `resume_required` 只触发从本地续读（生产端发 cursor=0；SDK 不信提示里的更大值）。分页通知另用 `resume_page`，正数 cursor 是本页末序，仅当本地可信水位已到末序才自动取下一页；玩法未应用不能借翻页跳过。超窗明确回答，不伪造追平。 |
| 8 Group | 房主按 group、slots 提交目标成员集合；撤权优先于新的投递和重放。 |
| 9 Checkpoint | 房主提交不透明的完整玩法检查点、其关联权威 cursor；接管/换主恢复时下发。扩展房还没有检查点时，房主的主动转交（原协议 `Transfer`）在入口被拒：房主收到 `Receipt(need_checkpoint)`，仍是房主，房间不变。检查点被接受时没有正向回执；被拒时回 `rejected`（cursor 不等于当前权威尾部）、`capacity`、`too_big` 或 `stale`，都不带 request。同一连接按序处理：检查点之后发的帧（例如 Ping）得到了应答而期间没有这些回执，检查点就已被接受，可接管房此时也已写入持久存储。 |
| 10 Ready | 候选已恢复到指定权威 cursor、epoch，允许恢复写入。原 HostReady 不对扩展房授予提前写权。先向新房主交付 `HostChanged`，再重送此前已 admitted、待裁决的原 ID 意图。新房主当成员时还没确认的席位流事件在 Ready 时结束义务（内容已在它恢复的权威状态里）：每条这样的流给它一个 `Receipt(reset, stream, cursor)` 边界，之前排给它的旧事件不必再应用或确认，以后它再当成员时从边界之后接着收。 |
| 11 Query | 按 request 查询自己先前提交的结果。 |
| 12 Receipt | 仅下行。code 区分 admitted、committed、applied、rejected、unknown、gap、caught_up、need_full 等；可携 request/cursor/stream。`capacity` 表示额度或欠账到了上限：房主的严格事件因某个席位未确认的欠账被拒时，回执的 `target` 是那个席位、`stream` 是那条流；其余情况（成员用完自己的份额、整房历史或镜像预算已满）不带 `target`。一个发送调用返回不等于玩法已完成。`reset` 可撤销组状态；携非空 `stream,group` 及正 `cursor` 时，它是该席已结束订阅义务的边界，不是玩法 Applied。重获授权后从此边界或更大的本地已应用游标续读；普通 `gap` 绝不能冒充这种授权变更。 |
| 13 RejectIntent | 房主明确拒绝某成员的待裁决意图（from、ref 绑定原意图），返回稳定的终态。 |
| 14 NeedFull | 客户端缺少基线，请求该对象的授权完整状态；有权负责该状态的生产者处理，不发给无关席位。 |

### 上行准入

Relay 收到上行消息先按下面的规则判一遍元数据，不通过的不进账本。Go、TypeScript、C# 三个 SDK 在写出或入队之前按同一份规则先判：不通过的发布当场报错（Go 返回 `wire.ErrInvalidPacket`，TypeScript 抛 `RelayProtocolError`，C# 抛 `ArgumentException`），一个字节也不发。角色、任期、房间状态和业务登记的消息语义仍只由 Relay 判断，本地通过不等于 Relay 接受。

所有类型共用：

- `request`、`stream`、`key`、`group`、`ref` 各不超过 128 字节（按 UTF-8 字节数，不是字符数），不含控制字符（码点小于 0x20，或等于 0x7f）。
- `target` 和 `group` 不能同时给；`slots` 不超过 1024 个；`code` 只出现在下行，上行必须为空。
- `after` 只能和具名的 `stream`、单席 `target` 一起给。
- 流名 `authority` 是保留的，只能出现在 Checkpoint、Ready 和候选的 Resume 里。
- 正文不超过 384 KiB（完整信封含元数据也受同一上限约束）。只有 Intent、Event、Latest、Delta、Transient 和 Checkpoint 可以带正文，Checkpoint 必须带。
- `epoch`、`generation` 由 SDK 按当前句柄填写，不在下表里。

| kind | 必须满足 | 还可以带 |
|---|---|---|
| Intent | `request`、`msg` 非零 | — |
| Event | `request`、`stream`、`msg` 非零；`ref` 和 `from` 要么都给要么都不给 | `target` 或 `group` |
| Latest | `key`、`version`、`msg` 非零 | `stream`、`target` 或 `group`、`after` |
| Delta | 同 Latest，另加 `base` 非零且小于 `version` | 同 Latest |
| Transient | `msg` 非零；`ttl` 在 1～60000 毫秒之间 | `stream`、`target` 或 `group`、`after` |
| Applied | `stream` 非空 | `cursor` |
| Resume | `stream` 非空；或 `stream` 为空且 `cursor` 为 0（发现） | `cursor` |
| Group | `group` 非空 | `slots` |
| Checkpoint | 正文非空；`stream` 为空或 `authority` | `cursor` |
| Ready | `stream` 为空或 `authority` | `cursor` |
| Query | `request` 非空 | — |
| RejectIntent | `from`、`ref` 非零 | — |
| NeedFull | `key`、`msg` 非零 | `stream`、`group`、`target`、`from`、`version` |

表里没列的字段必须为零（空串、0、空数组）。例如 Latest 带 `request`、Event 带 `version` 都不受理。Receipt 只有下行。

跨语言样例是 `client/spec/relay-delivery-admission.json`：每行一条上行消息和 Relay 是否受理，由 `client/wire` 的 `TestDeliveryAdmissionGolden` 锁住；Relay 的测试逐行核对它与服务端结论一致，三份 SDK 的测试都读这一份。

### 普通席位的离席、重连与积压

普通事件游标属于 `(room, incarnation, slot, stream)`。主动 `Leave` 已在 Relay 生效后，同账号再获准进入仍存续的房间，`Welcome` 给出**新 slot**。新席不继承旧席的未确认事件或组成员资格；每条普通流从游标 0 起，首条应收事件的 `cursor` 为 1，其他在席成员的流不重置。相反，临时断线但席位仍保留时，重连回原 slot，从该席的本地已应用游标续读。这与候选的 `authority` 恢复流无关。

- **严格事件欠账满：** 某受众席位的未确认欠账阻止了下一笔严格事件时，房主收到 `capacity(target, stream)`；该笔提交对整个受众均未生效，旧欠账不被覆盖，也不因此关闭该席连接。
- **单连接发送队列满：** 同域且前置游标相同的较新 `Latest` 可覆盖仍在等待发送的旧值，不越过严格消息或控制帧；已交给写线程的不能撤回。若腾出可丢数据的空间后仍放不下不可丢项，Relay 结束该连接，原因是 `slow_consumer`，不等于主动 `Leave`。当前实现先停止入队并清掉待写积压；在途批次若写完，写线程尽力发送 `Closed(slow_consumer)` 后再关 socket。写失败或超时时，对端可能只观察到断线，不能依赖一定收到终帧。

### 候选恢复流

换主或接管时，Relay 只向当前候选下发恢复流，全部使用保留流名 `authority`（席位流不能用这个名字）：

1. `Checkpoint(stream=authority, cursor=检查点的权威游标)`；
2. 检查点之后的权威事件，`stream=authority`，`code` 里是原业务流名，`cursor` 是连续的权威序号，其余字段与提交时相同；
3. `Receipt(caught_up, stream=authority, cursor=权威尾部)`，即追平边界。

尾部由服务端分页：一页不超过候选连接发送队列的八分之一（帧数和字节），上一页写出后才排下一页，所以能恢复的尾部长度不受发送队列容量限制，候选不需要翻页，恢复流上也没有 `resume_page`。追平边界只跟在最后一页后面。`Ready` 的 cursor 必须等于最近一次追平边界的 cursor，其余一律 `not_ready`；读到某一页的页尾不是边界。

候选在恢复流上发现缺口（序号不连续、玩法没能应用某一条）时，发 `Resume(stream=authority, cursor=已连续应用到的权威游标)`。答复只有三种：

- 游标在检查点游标与尾部之间（含两端）：Relay 撤掉还没写出的旧恢复帧，此前给出的追平边界作废，从该游标之后按同样的分页重放；重放到尾部时一定重新给出一条 `caught_up`（游标就等于尾部时立即给出）。重放结束前的 `Ready` 得到 `not_ready`。已经写出的旧帧撤不回，可能先于重放到达，其中可能有旧的 `caught_up`。
- 游标小于检查点游标或大于尾部：`Receipt(gap, stream=authority, cursor=检查点游标)`。服务端什么都不改：正在进行的分页继续并照常给出边界，已经给出的边界仍然有效，仍可在其上 `Ready`。恢复流不重发检查点，状态落在检查点之前的候选只能换一条连接重进，那算一次新的候选尝试。
- 发送方不是当前候选，或房间不在选人阶段：`rejected`。

一次候选恢复期间房间没有房主，权威尾部不变，所以这期间每一条 `caught_up` 的 cursor 都相同。客户端判断边界只用一条规则：收到 `caught_up`，且它的 cursor 等于本地已连续应用到的权威游标，边界成立，可以 `Ready`。发出 Resume、收到 `gap` 都不需要在本地作废什么；`Ready` 得到 `not_ready` 时，等下一条满足这条规则的 `caught_up` 再发一次。

恢复流没有 `Applied`。候选未在 `host_ready_timeout` 内 Ready 就换下一个候选，新候选从检查点重新开始。

没有候选可选时两类房间不同。会话房直接结束。可接管房留在选人阶段等后来的席位：接管后席位是陆续回来的，第一个候选掉线或没在期限内就绪不代表这一局结束。等待期间进房的连接立即成为候选（同一席位换了连接回来也算一次新的尝试），已经失败过、连接没换的席位不重试。等待的上限是 `empty_room_timeout`，从第一次无人可选起算，中途失败的候选不延长它；到期仍没有就绪的房主，房间显式结束并留下结束标记，之后不能再打开。等待期间房间照常向 Lobby 报心跳。

### 大基线分块

超单帧的 `Latest` 完整值或 `Checkpoint` 使用上行控制码 87 / 下行 72，外层 `seq=0`。每片正文为 `1:u8 | kind:u8 | 完整DL1正文长度:u32be | offset:u32be | 完整正文SHA-256:32B | 连续片段`，头部 42 字节。每连接每方向只组装一笔，首片 offset=0，同一笔的 kind、长度与摘要固定，片段不得为空；在 5 秒内严格顺序收齐。完整正文硬上限 384 KiB，也受本地检查点与连接预算的更小限制。只有收齐、摘要和内部 kind、代次均符合时才交玩法；断线、无效序列均不产生部分基线。普通事件不借分块绕过消息上限。

同一条连接上，Relay 下发一份基线的各片必须是相邻的 RS 帧，中间不插入其他消息。Go、TS 和 C# SDK 均只在收齐并校验通过后才可能把**这份基线**交给玩法。这不是全局回调屏障：不要求暂停已有业务回调、房间社交通知或独立控制通知。

上行组装期间房间那边发生变化（房主任期变了、房主掉线进入宽限期或正在换主、这条连接被移出某个组或失去角色）时，这笔基线作废：Relay 把剩余分片收完后不提交、不转发，回 `Receipt(stale)`，房间尚未回到稳定阶段时回 `not_ready`；连接保留，发布方按当前任期重新发布。别人的组变化不影响正在上传的连接。分片序列不合法、基线里的 epoch 不是首片到达时的任期、非房主上传 Checkpoint 仍按协议错误断开。

上行组装从首片到达起 5 秒内没收齐（弱网上行慢）时，这笔基线也只是作废：Relay 放掉已收的部分，回 `Receipt(timeout)`（不带 request），连接保留。回执在期限过后的下一帧到达时发出，不论那一帧是不是分片。这一笔剩下的片照序收下丢掉、不再缓冲，直到收完或下一笔从 offset=0 开始；丢弃期间跳片、总长对不上仍按协议错误断开。发布方可以重新发布，但链路在 5 秒内传不完的基线重发也过不了，应当缩小基线。每条连接仍然只有一笔组装缓冲，每一片照常计入上行限速。

Go wire 接口：`wire.DeliveryMeta`，`wire.DeliveryMessage{Kind uint8, Meta DeliveryMeta, Body []byte}`，`wire.EncodeDelivery(DeliveryMessage) ([]byte,error)`，`wire.DecodeDelivery([]byte) (DeliveryMessage,error)`；`wire.RelayOpDeliveryUp`、`wire.RelayOpDeliveryDown`。金样单独放在 `client/spec/relay-delivery.json`，不改旧金样。
