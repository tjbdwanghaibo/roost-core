# 可选的 Relay 房间时钟 FC1：同房按消息选路

FC1 让 Relay 以 **30 或 60 Hz 给一组离散输入封帧**，不等所有玩家到齐。它不推进业务物理、不判定命中，也不承诺客户端每秒准时应用 60 个状态。默认关闭；不把普通 `Room` 的全局 30 条/秒限额调高，也不升级存量房。无跨消息通道的总顺序。

| 房型 | 离散输入 | 可覆盖的完整姿态 | 权威事件、恢复 |
|---|---|---|---|
| 既有普通 / 既有 DL1 | 不启用 FC1；旧 rt1 / rt2 握手不变 | 沿原路 | 沿原契约 |
| 普通 + FC1 | 显式 Submit，所有订阅席（含作者）按同一 Cut 执行 | 仅 `latest` 白名单使用普通 Room 的独立快通道；广播不回显给作者，静音和定向仍有效。Relay 不识别对象键，也不替业务去重/永久保留“最新值” | 未登记的 Game/Room 用旧路；由房主或可信服务裁决。普通房没有 DL1 的可靠提交和恢复保证 |
| DL1 `session` + FC1 | 同样按 `(slot,seq)` 封帧；FC 策略只许登记 inputs | 走既有 DL1 Latest / Delta；遵守对象键、受众、版本、依赖基线等规则 | Intent、Event、Applied、Resume、准候选 Ready 仍由 DL1 负责。FC 的 Cut、Key、接收进度**一概不是**业务提交或应用确认 |

`recoverable` DL1 仍可独立使用，但**不接受 FC1 组合**：FC 的拍、短环和校准都是内存数据，不能替代持久写者栅栏、新代选主和权威检查点；明确拒绝比允许旧写者继续发帧安全。也不要把既有托管房或仅实现 rt1/rt2 的客户端静默接入。这里没有新增 C# / Unity / C++ 的 FC1 API。未选 FC1 的房间不创建它的 timer、输入环和 Key 缓存。

## 服务端规则 → 建房 → 入场

以下将同一个游戏的 `duel` 玩法设为普通 60 Hz，`round` 设为 DL1 session + 30 Hz；未列的玩法仍走原规则。既有 `battle` 的 DL1 消息规则按[DL1 接入文档](relay-delivery.md)配置，不能与 `round_inputs` 的输入号重叠。例中数值是业务号，不是保留控制码。

```yaml
relay:
  frame_policies:
    duel60: {hz: 60, inputs: [1001], latest: [1002]}
    round_inputs: {hz: 30, inputs: [1001]}
  delivery_policies:
    battle:
      '2000': [intent]
      '2001': [latest, delta]
      '2002': [event]
lobby:
  games:
    party:
      max_members: 4
      modes:
        duel: {frame_policy: duel60}
        round: {delivery: session, policy: battle, frame_policy: round_inputs}
```

1. Relay 校验策略（30/60 Hz、至少一个输入、总计最多 256 个互异的非零消息号），按规范排序计算 SHA-256。广播的启动 ID、策略名、Hz 和摘要用于选址与复核。联合房还要有明确的可兼容组合和匹配的 DL1 策略摘要；两张独立能力广告不能拼成一张联合票。
2. Lobby 的创建和加入都须声明 `frame_policy`，联合房再带 `delivery:"session"`。例如普通房请求 `{"game":"party","mode":"duel","frame_policy":"duel60"}`。频率、白名单、额度不由客户端 `attrs` 决定。错配不发一张降级票；重签要复核当前广告/目录，不能只靠房号。Ticket 顶层 `frame_policy`、`frame_hz`、`frame_digest` 供 SDK 核对；旧票没有这些字段。
3. 普通 FC 握手是 `FC1\n` + `rt3.…`；联合握手是 `FC1\nDL1\n` + `rt3.…`（`\n` 为换行字节）；不要自己拼票。服务端核验 HMAC、进程能力、目录和当前席位，不接受仅换前缀。Go 与 TS 均要在连接选项显式 opt-in；回调在 Connect 前注册，握手后自动请求冷同步。Go 见[接入示例](../../client/relay/README.md)，Web/TS 见[SDK 文档](../../client/ts/README.md)。

## 同房一次交互

A 拖动物件，只把 `对象、ownerEpoch、version、完整姿态` 发给需要的其他人；该包可独立解码，不需要在本机等待回显。B 按下开关则提交 `msgID=1001` 和离散输入正文。同一人同一拍两次按键是两个动作，不能覆盖。Relay 截止时按席位和席内序号排序，不齐也封；迟到进入下一尚未封的拍。接收 Cut 只表示“这个输入进入这拍”。若动作依赖拖动的位置，携带当时的完整接触点或可恢复的对象版本，不能假设 Latest 与 Cut 同序。

权威决定开关归属或发奖：普通房由应用定义幂等与可靠边界；严格房由房主处理 Intent 并提交有稳定 ID 的 Event，接收者真正应用后才确认。**正文编码与通道无关**：一份相对 v102 的 v103 差量不能跳过 v102 后独立用作 Latest；应改为全量或使用已确认的基线和相应的 DL1 Delta 契约。完整姿态不必为了使用同一房间时钟而改成差量或进入 Cut。[同完整载荷实测](../performance/relay-absolute-pose.md)刻意两边都不用差量，不能据此声称所有姿态都要封帧。

## 首入、掉线和校准

- 服务器维护非零 `timeline`。`Begin(timeline,baseFrame,hz,nextOwnSeq)` 给出接收边界，不等于玩家已经拥有该拍的游戏状态。`Cut` 含空拍，必须连续；`Key` 是稳定房主提供的 **K 拍末尾**的完整不透明状态，不是服务端验证过的物理真相。自动分配到本地输入序号不等于已接受；看 Cut 或明确的 Rejected。
- 正常播放按 Cut 应用。房主可低频发布 `Key(K)`。若直播已到 M，先恢复 **K**，再重放 **K+1…M**；不要把旧 Key 当作 M 的位置直接覆盖画面，也不要二次发奖。游戏需维护可重算的应用状态/输入尾部。两秒一份是历史实验的选择，不是自动的业务快照周期。
- 重连重新订阅，不沿用旧连接的接收水位冒充游戏已应用。可请求冷同步 `0/0`，或提供业务**确实保存的**时间线/游标。有可重放 Key 时先 Begin、Key，再按序发尾部；没有可靠基线/尾部时暂停，等新 Key 或显式重试。旧 timeline 不得写新 Key 或提交旧输入。联合房的候选必须先用 DL1 权威检查点和尾部完成 Ready。新房主随后以新时间线发布 FC 玩法全量，各席才恢复 FC 输入；不能用旧 Key 代替这两个步骤。换权限后应用重建新时间线基准；不要混用 `timeline`、DL1 `generation/epoch`、严格流 `cursor`、对象 `version`。
- 热历史仅 **120 个 Cut**（30 Hz 约 4 s；60 Hz 约 2 s），不是离线日志。输入正文 ≤1 KiB、每席每拍最多 8 条、全房最多 128 条；单 Cut、扇出、连接/全房队列、重放及 Key 另有限额，先触及者为准。Key 正文最多 64 KiB 并受服务快照/封包和扇出预算限制。慢消费者会断开或须重新取基线，而不是阻塞整房等 ACK。全房下行队列共用一份额度（8 MiB / 32768 帧，Cut 与普通帧都占）。额度占满时，碰上额度的连接先让同房里还没写出的积压比自己多的最大持有者让位：普通会话直接按慢消费者断开并丢掉积压，DL1 `session` 会话停掉 FC 流，已接纳的 DL 工作排空后再按慢消费者断开。腾出额度后这一帧照常入队；没有人比它积压得多时，才断开它自己。让位者已交给 writer、正在写的那一批仍占额度，直到它的 socket 关闭、写入返回才归还。房主广播频率高、正文大时，按每连接 `send_queue_bytes` 与全房额度一起估算。大量并发房与 WAN 下的持续频率未由功能验收证明。

## 线上格式（RS 控制通道、外层 slot=0，整数大端）

| 方向 / op | 正文 |
|---|---|
| 客→服 89，Input | timeline:u64, ownSeq:u32, msg:u32, body |
| 客→服 90，Checkpoint | timeline:u64, K:u64, full body |
| 客→服 91，Sync | timeline:u64, appliedCursor:u64；0/0 请求冷启动 |
| 服→客 74，Begin | timeline:u64, baseFrame:u64, hz:u8, nextOwnSeq:u32 |
| 服→客 75，Cut | timeline:u64, frame:u64, n:u16；n 份 (slot:u32, seq:u32, msg:u32, bytes:u16, body) |
| 服→客 76，Key | timeline:u64, K:u64, full body |

**复跑验收：**仓库根目录执行 `bash internal/relayclockcheck/run.sh`（需要 Go、Node ≥22 和 `client/ts` 的锁定依赖已就绪）。测试用真实 Lobby HTTP、真实 Relay WebSocket、三个 TS SDK 席位和内存目录；签票、进房和收帧不走模拟 socket。普通 60 Hz 用例断开并重签；联合 30 Hz 用例故意挂起事件应用、切断成员并离线提交，再转交房主，检查严格尾部/Ready 与新时钟基准。它不是 Redis/etcd/NATS 部署或多人容量验证。

拒绝沿用 op 69；协议边界或网络故障也可能断连接。不要把排序服务的 60 Hz 当作游戏服务器模拟频率的实测值。
