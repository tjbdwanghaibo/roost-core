# Sync、Lockstep 与客户端：实现与维护

这一篇写给要修改 Sync 代码的人。服务器的数据变了，客户端要知道哪些变化；对局还可能要把玩家输入按帧转发。Sync 负责这两件事。

第一次接入先读[设计与使用](../guide/04-sync.md)。准备改代码时，先看下面的契约和实现走读，再查后面的源码目录。测试清单用来找已有用例，不用从头读完。

## 1. 实现边界

本篇覆盖 `framework/sync`、`framework/sync/syncstream`、`infra/network/gateway` 和 `client/wire`。后面的文件索引和回归入口都从源码与测试声明提取，不含 testdata。

## 2. 必须保持的契约

1. 持久水位和 Guard 冻结一起约束状态什么时候对客户端可见。
2. 客户端状态出现缺口时，恢复全量，不在失效的 base 上继续应用增量。
   - Hold 换 epoch 后，新 epoch 的第一帧必须是 Full。有对象时由快照兼任；一个订阅都不剩时补一个空 Full。
   - 空 Full 由 `session.owesEmptyFull` 判定。`ReadySession` 和 `removeSubscriptionLocked` 把会话登记进 `Manager.resets`。Flush 在捕获之后调 `prepareResets`，复核“仍欠空 Full 且没有订阅”才发。
   - RetryLater 时重新登记。Drain 把它算作未排空，诊断项是 `session` / `empty_full`。
   - 不能改回“没有对象就不出帧”。否则 held 期间撤掉最后一个订阅后，接收端会永远留着旧对象。回归：`TestHoldThenReadyWithoutSubscriptionsClearsTheReceiver`、`TestEmptyFullAfterHoldIsRetriedUntilAdmitted`。
3. Lockstep 的席位来自认证 session。
   - 历史默认按 `HistoryRetainFrames`（3600 帧）在 Tick 末尾自动裁剪。
   - 落后的会话按 `MatchConfig.Recovery` 恢复。catchup 是没配快照来源时的缺省：越界时以 `ErrCatchupUnservable` 失败，发 C9 v2 通知，客户端终止。
   - auto / snapshot 模式下越界改发业务快照（CA 01 分块），再续帧。只有快照路线最终失败才通知终止。
   - `Tick` 从不等快照来源。恢复中的会话会钉住历史，但有上限，见 [2D. Lockstep 快照恢复](#2d-lockstep-快照恢复)。
4. 有限投递、流保留和业务 ACK 都不等于 exactly-once。
5. `Manager.Drain` 不放弃任何条目。ctx 结束时返回 `*DrainStalledError`，里面带卡住条目的摘要；对它用 `errors.Is` 判断 ctx 错误的结果不变。

## 2A. 冻结、发送和客户端权限实现走读

### 捕获与冻结

[mode.go](../../../framework/sync/entitysync/mode.go) 的 CaptureSync 先取得当前 subject 和授权的 profiles，确认对象仍然有效，再调用 SubjectSyncState.FreezeSyncViews。被替换掉的旧 state 不能留下可发送的冻结物。

reserveFrozen 用 CAS 把字节计入总量，返回一个一次性的释放函数，避免重试或取消时重复释放。WakeSync 会合并通知；丢一个唤醒不会丢 pending 事实。

[sync_frozen.go](../../../framework/entity/sync_frozen.go) 的 FreezeSyncViews 按此刻的版本和累积脏位冻结，和一次普通捕获相同。已有冻结或在途 token 时也不升成 Full。

正确性靠 frozenSubjectSync.prepare 的三项校验：内容代际、CommitLSN、增量的基线版本。任一不符就释放冻结物，在 Entity 锁内重新捕获。基线校验不能去掉：去掉后，在途捕获提交时冻下的增量会把已交付的列表操作重放一次（`TestAFreezeDuringAnInFlightCaptureNeverReplaysTheCapturedOperations`）。

[subject_sync.go](../../../framework/entity/subject_sync.go) 的批次 Commit 在清脏位时，一并释放同代际的过时冻结。回归见 entitysync 的 `TestACommitDuringAnInFlightCaptureLeavesTheNextChangeADelta`、`TestAChangeCommittedDuringAnInFlightCaptureGoesOutAsADelta`、`TestTwoCommitsBeforeAFlushCoalesceIntoOneDelta`。

### 按实体类型调度

周期类型有自己的到期时间，保存在 `framework/sync/entitysync/type_schedule.go`。`mode.go` 对周期类型跳过提交冻结。`flush.go` 区分普通的周期捕获和即时快照。Drain/Stop 会强制处理还没到期的状态。

`framework/entity/subject_sync.go` 的 PrepareSnapshotViews 在内容提交时保留变化，并要求后续发 Full。这样新订阅不会消费老订阅还没发出的增量。契约和成本见 [ENTITY_SYNC](../ENTITY_SYNC.md) 的“按实体类型的同步节奏”一节。

### 发送与结算

[flush.go](../../../framework/sync/entitysync/flush.go) 依次做这些事：

1. 取 pending。
2. 准备 subject 视图。prepareSubscribersLocked 整理订阅者和要跳过的会话。
3. 按会话构建帧，逐帧交付（pushSessionFrames）。
4. 传输准入之后结算。

capturedAbove 检查 CommitLSN 水位。requireSnapshotsAfterRetry 处理部分会话已经接纳之后的恢复。

**基线必须在实际 Push 结果之后结算，不能先标 clean 再尝试发送。**

### 交付失败后的恢复

Transport 失败、内容批量预留失败和提交失败走同一个清理入口：

- 已经发出的帧时钟不回退。
- 捕获内容放弃后，已交付的存活订阅转为当前 Full 并重新排队，不再发送旧 baseVersion 的 Delta。
- 重新绑定或同 ID 的新连接以当前订阅身份为准，不恢复旧对象。
- 恢复成功后重新连续发送增量。

回归见 `settlement_recovery_test.go`。

### Lockstep 命令

[command.go](../../../framework/sync/lockstep/command.go) 的 HandleCommand 必须在 Match 的串行 handler 里运行。它先拒绝已关闭的对局和非法 command，再查 sessionOwners。旁观者只走 SpectatorCatchup；普通玩家分别走 StartCatchup、ReportHash、SubmitInput。

客户端没有 seat 字段可以覆盖服务端绑定。发送成功也不当作“模拟已执行”的业务 ACK。

### Lockstep Tick 与追帧

[match.go](../../../framework/sync/lockstep/match.go) 的 Tick 按这个顺序执行：

1. 切帧。
2. 追加历史。
3. 结算上次的追帧页。
4. 实时广播。
5. 发本次的追帧页。
6. retainWindow 裁剪历史。hash 报告按 64 帧步长裁剪。

裁剪必须在追帧页发出之后。追帧页发出前已经编码成独立字节；先裁剪会让“从最早帧追帧”在同一个 Tick 里被判越界。

下面是 catchup 模式的行为：

- startCatchup 把起点 0 当作帧 1 核对。越界时登记追帧状态，立即返回 `*CatchupUnservableError`。
- pumpCatchup 发现游标早于 `History.start()` 时，把状态标为 unservable，发 C9 通知。这是该会话最后一次可靠发送，结算后删除状态。
- 客户端侧，[assembler.go](../../../framework/sync/lockstep/assembler.go) 的 Receive / Ingest 按首字节 0xC9 识别通知，[robot/lockstep.go](../../../robot/lockstep.go) 和 C# LockstepClient 随即终止。

auto / snapshot 模式下，越界和“游标被窗口越过”都转入快照阶段，实现见 [2D. Lockstep 快照恢复](#2d-lockstep-快照恢复)。

### Drain 诊断

[drain.go](../../../framework/sync/entitysync/drain.go) 的 Drain 只在 ctx 结束时收集诊断，按这个顺序：

1. pending，按 ID 升序。附带 Flush 记录的 deferral：原因、首次暂缓时间、最后一次错误。
2. waitingSnapshots。
3. 政策阶段的释放和重新提交通知。
4. 各政策的 PolicyHooks.Stalls。

deferral 由 settleDeferrals 在 Flush 末尾维护：被暂缓的重新排队并保留首次时间；本轮处理过、没再暂缓的删除；forget/Close 时清空。

诊断只读，不改变排空判定和重试。指标没有标签。

### 包头校验

[packet.go](../../../client/wire/packet.go) 从 flags 解释 Kind。Header.Validate 拒绝保留组合、超长载荷和非法的心跳标记。

头解码不解释业务 payload。注册路由、Lockstep 和 Sync 的解码器各自再做校验。

## 2B. 空间组件与政策发布顺序

锁和作用域见 [Block AOI 实现说明](../INTEREST-BLOCK-AOI.md)。

`policy.SpatialComponent` 用手写的 writer 写 DAO，Queue* 复用 `SyncConditionFor`。登记侧的锁不包住 AOI 计算。每批先写空间，再并行跑 observer，最后归并所有来源，防止来源切换时重建基线。

`SubjectSyncState.HoldSyncPublication` 阻止内容越过还没应用的政策事实。它只约束 PrepareViews，不改变提交的确认条件，也不阻止锁内冻结。事实应用、丢弃、退出和关闭时都必须释放，不能只在成功路径上释放。

## 2C. 自身视图（SelfView）的生命周期

**自身视图**指“玩家看自己的状态”。[self_view.go](../../../framework/sync/entitysync/policy/self_view.go) 是它唯一的生命周期实现。传输接线在 [wiring/selfsync](../../../wiring/selfsync/selfsync.go)；生成器只写调用（`access.player.self_sync`）。

### 回调只记事实

`Activate`、`Deactivate`、`SessionLost`、`EntityLoaded` 只做三件事：在 `SelfView.mu` 下改连接集合和标志，把玩家放进 pending，然后返回。锁内不调用 Manager 或 Direct，也不等待。

所以这些回调可以在连接协程、Gate 控制协程、业务池里调用。`EntityLoaded` 来自 DataEngine 的加载回调。回调不开 goroutine，不起定时器，不读时钟。政策阶段只读一次 `time.Now`，用于滞留指标。

### 在政策阶段对齐

`apply` 由 `RegisterPolicy` 装在 Flush 开头，由 flushGate 串行执行。它按玩家此刻的**净事实**对齐：

- 有连接：确保会话已开。新连接到来时先 `HoldSession` 再 `ReadySession`，新 epoch 发全量。内存里有实体就 `Register`，然后 `Direct.Bind(player, subject, SelfProfile)`。
- 没有连接：`CloseSession`，再 `Unregister`。

登录、断线、顶号、关闭和 Flush 怎么交错，都只影响事实的最终值。旧连接的关闭不会拆掉新连接的视图（`TestSelfViewReplacedConnectionKeepsTheView`、`TestSelfViewLoginAndDisconnectRace`）。

### 等待实体

在线但实体不在内存里的玩家（首次登录新建、还没加载），以及登记或绑定被拒的玩家，留在 waiting。每个政策阶段复查一次，只做一次 `EntityManager.Get`，只读内存。

加载有 `EntityLoaded` 加速；新建靠复查（`TestSelfViewWaitsForTheEntityToAppear`）。拒绝原因只在变化时记日志。

### 框架撤销沿用 Direct

- 卸载后重载失败、退回 remove 时，Direct 保留绑定。实体再次加载并 `Register` 之后，由 Direct 重新提交（`TestSelfViewUnloadRetractionIsResubmitted`）。
- 会话被关闭或丢掉、subject 被注销（例如事务内新建后回滚）时，Direct 删除绑定，并通过同包的 `forgotten` 通知 SelfView 重新 Bind（`TestSelfViewRolledBackCreateIsBoundAgain`）。

### 推送被拒就断开连接

推送被拒时断开玩家的连接，不在原连接上重开会话。传输统一用 [`wiring/selfsync.PushPlayerFrame`](../../../wiring/selfsync/selfsync.go) 给推送结果分类：

| 推送结果 | 处理 |
| --- | --- |
| ctx 已结束 | 原样交还。Manager 按 `ErrRetryLater` 同样处理，不断开任何人。 |
| 接入层未就绪或已关闭（`gateway.ErrTransportUnavailable`、`nettransport.ErrTransportClosed`） | 交还 `entitysync.ErrRetryLater`。连接和会话都不动。 |
| 玩家**每条**连接都因整个进程的驻留字节预算耗尽而拒收（独立 Gate 下 Game Ingress 的 `nettransport.ErrResidentBudgetExhausted`、嵌入 TCP 的 `gateway.ErrResidentBudgetExhausted`） | 交还 `entitysync.ErrRetryLater`，计 `push_refused{outcome=retried}`。只作废没交付到的 subject，保留其脏状态，下一轮从被拒会话轮转（见下面“进程驻留预算耗尽”）。连接和会话都不动。 |
| 全部是 `gateway.ErrSessionNotFound`，且此刻也数不到连接 | 原样交还，Manager 关会话。之后来的连接是新激活或新登录，会自己打开会话。 |
| 其余拒收：可靠队列满、绑定失效、帧超限；或只有部分连接因预算拒收；或报“没有连接”却数得到连接 | 先 `PlayerRuntime.CloseSessions(player, ErrSyncPushRefused 包原错误)` 关闭该玩家的**全部**连接，计 `push_refused{outcome=closed}`，再交还错误让 Manager 关同步会话。 |

计数器是 `player.sync.push_refused.total`。接入层未就绪和玩家没有连接不计。

为什么要关掉全部连接：同步会话按玩家开，关掉之后留下的任何连接都会处在“连接活着、同步会话已死”的状态，没有东西会再打开它。只有部分连接因预算拒收时也要关：收下这一帧的连接已经应用了它，重试时同一 tick 的帧会被它当成旧包丢掉，之后的增量基线就对不上了。

`SessionLost` 之后，SelfView 只标记 `selfBinding.lost`，不重开，等 `Deactivate` 收尾并注销 subject。在那之前如果有新连接激活（`reset`），就清掉 `lost`，按正常激活打开新会话，新 epoch 发全量。

这样慢消费者的规则只在传输一处（`PushPlayerFrame` 和 `entitysync.AsyncTransport` 是同一条）。“连接活、同步会话死”不再是政策层需要恢复的状态，恢复只走客户端重连这一条正常路径。

回归：

- policy：`TestSelfViewWaitsForTheConnectionToCloseAfterALoss`、`TestSelfViewEveryIsolatedLossIsRecoveredByTheReconnect`、`TestSelfViewLossRacingANewConnection`。
- wiring/selfsync：`TestTransportClassifiesRefusedPushes`、`TestSelfSyncOverTCPClosesAStalledReaderAndTheReconnectGetsAFull`。
- 真实 Gate + Game Ingress + NATS：`TestSelfSyncOverGateRecoversAfterEveryRefusedPush`（12 次偶发背压，每次经断开重连恢复）、`TestSelfSyncOverGateRetriesTheTickWhenTheResidentBudgetIsExhausted`。这两条要加 `-tags integration`，并设置 `ROOST_DATAENGINE_IT_NATS_URL`。

### 关连接不阻塞

`PushPlayerFrame` 在 Manager 的 Flush 里调用：同步循环协程，或 `Drain` / `Stop` 的调用方。它不在 Nest 快池上运行。

- 嵌入 TCP：`closeSessions` 取读锁复制目标。`tcpSession.close` 先关 socket，打断正在进行的写，再取写锁记原因。
- Game Ingress：`CloseSessions` 只取 binding 表和 `game.mu` 的短锁，非阻塞地投递 Gate 关闭通知，`queue.Remove` 只取消队列。激活回调还在途时，收尾放到已有的 `retire` 收尾协程里。每个被关闭的绑定一个收尾协程，不是每帧一个。

关闭通知（嵌入 TCP 的 `Closed` 钩子、Ingress 的 `OnClosed`）异步送达，`Deactivate` 随后到。

### 进程驻留预算耗尽

传输对某个会话返回 `ErrRetryLater` 时，这一轮从这个会话起不再推送。之后按 subject 处理（[flush.go](../../../framework/sync/entitysync/flush.go) 的 `withholdUndelivered` / `abortWithheld`）：

- 被拒会话及其后没尝试的会话，本轮内容里出现的 subject 作废捕获，保留脏位（`markPending`，不唤醒）。
- 已经交付给每个拿到它内容的会话的 subject，照常提交。
- 收到了被作废 subject 内容的会话，下一轮改收全量。这包括被拒会话已准入的前几帧，以及之前完整交付、却共享这个 subject 的会话。`requireSnapshotsAfterRetry` 只处理被作废的 subject。
- 没收到的会话订阅不动，下一轮的增量仍从它们持有的基线算起。

下一轮里，没有冷创建计费的会话从被拒的会话开始按 ID 轮转（`Manager.retryFrom` / `rotateAfterRetry`）。冷创建计费的会话仍按计划排在前面。所以持续发不完时，每个会话大约每 ⌈N/k⌉ 轮轮到一次，k 是一轮放得下的帧数。

这一轮没有全部交付，所以 Flush 仍返回包了 `ErrRetryLater` 的错误。如果传输一开始就拒收、还没有会话被准入，就等于整轮作废：没有会话拿到内容，只有本轮没有接收者的捕获照常提交。

业务提交不受影响。on_change 的冻结内容受 `MaxFrozenBytes`（默认 64MiB）约束，超出时冻结被拒，脏位留给之后的捕获。

发送侧每帧从入队起最多驻留 `outbound.max_age`（默认 250ms）。发不出去的绑定到期时失败并被关闭，释放它占的预算，所以停滞的绑定不会长期占住预算。持续耗尽只会在健康流量持续超过发送能力时发生，表现是同步延迟上升：被拒的会话轮流等下一轮。

嵌入 TCP 的进程驻留预算（`player_access.tcp.outbound.resident_bytes`，`gateway.ErrResidentBudgetExhausted`）走同一条 `ErrRetryLater` 路径。

回归：`TestRetryLaterUnderAResidentBudgetStillCommitsEverySession`（20 个会话，一轮放得下 3 个全量）、`TestRetryLaterStartsTheNextTickAtTheRefusedSession`（12 个会话，每轮只接 3 帧，每个会话间隔不超过 ⌈N/k⌉ + 1 轮）。两条都按客户端基线逐帧核对增量。相关的还有 `TestPartialTickRetryRestoresAnApplicableSubjectBaseline`、`TestRetryLaterAbandonsTheTickWithoutBlamingAnySession`。

想自己测量重试放大，用这个演练入口（嵌入 TCP；`DRILL_*` 环境变量调玩家数、全量填充、频率和预算）：

```sh
ROOST_SELFSYNC_RETRY_DRILL=1 go test -run TestSelfSyncResidentBudgetRetryDrill -v ./wiring/selfsync/
```

### Game Ingress 激活回调期间就能推送

`OnActive` 里的 `Activate` 会唤醒同步，on_change 模式会立即 Flush。如果绑定要等回调返回才算可推送，首帧推送会得到 `ErrSessionNotFound`，会话被丢而连接还活着，删除重开之后就再也打不开。

所以 [`playerResources`](../../../infra/network/gateway/player_runtime.go) 把激活回调执行中的绑定（`activationDone` 非空、未失败）也算作可推送。Gate 先物理写出 AuthACK、准备好接收出站，才发 Activate（`Gate.AfterACK`）。这和按会话推送（`resourceForSession`）的口径一致。激活失败的绑定随即关闭。

回归：`TestAnIngressBindingIsPushableWhileItsActivationCallbackRuns`、`TestSelfSyncOverGateDeliversTheFirstFullWhenSyncRunsInsideActivation`。

### 首个全量在登录回包之后

嵌入 TCP 的激活在 `TCPHandshake.AfterACK` 里执行，这时 ACK 已同步写出、连接已登记；推送进同一条 FIFO 出站队列。独立 Gate 的顺序是 Bind → ACK → Activate。

`wiring/selfsync` 的 `TestSelfSyncFirstSnapshotFollowsTheLoginACK` 把一次 Flush 挤进握手回调里连跑 20 轮，客户端仍然先读到 ACK。

### 滞留指标

在线（至少一条连接）却没有打开会话的玩家记在 `unopened` 里，同时记下从何时起。每个政策阶段末尾，数出超过 `selfStrandedPeriods`=3 个同步周期的人数（`SelfView.Stranded`）。`wiring/selfsync` 在 SelfView 之后登记一个政策钩子，把它写成 Gauge `entitysync.self_view.stranded_players`。

正常为 0。持续不为 0，说明传输没有按约定关闭拒收的连接，或者会话打开一直被拒（Manager 的会话数上限）。

玩家实体的帧编码失败时，Manager 不经传输就丢掉会话，随后由 `DisconnectLostPlayer` 断开该玩家（见下面“编码失败丢会话即断开”），所以不计入滞留。

回归：`TestSelfViewCountsPlayersOnlineWithoutASession`、`TestSelfSyncReportsPlayersOnlineWithoutASession`（用 `testing/synctest` 控制时间）。

### epoch 单调递增

`OpenSession` 和 `HoldSession` 都取本 Manager 的下一个 epoch（`Manager.nextEpochLocked`）。这是一道防御：同一个接收端即使收到新 lifetime 的帧，也会接受其全量（entitysync 的 `TestAReopenedSessionStartsAboveEveryEpochItsReceiverHasSeen`）。

### game-demo 场景

场景用同一套规则。场景的 lane（`demo/internal/service/game/scene.go.tmpl` 的 `sceneLane.Push`）直接调 `PushPlayerFrame`。

`settle` 在丢会话之后不重开。玩家还连着，就只可能是之后的新登录，由它的 `Join` 打开会话。

唯一保留的重试是：`Join` 打开会话时上一个会话还在关闭（`SessionOpenRetryable`），按有界退避重试（`openLater` / `openLocked`，8 次）。失败计数是 `scene_session_open_failed_total{reason}`。

回归（生成的 game-demo）：`TestAConnectionThatRefusesAFrameIsDisconnectedAndTheRejoinRestoresTheView`、`TestASessionOpenRefusedWhileTheOldOneClosesIsRetried`。

### 一个内容状态只属于一个 Manager

SelfView 拥有其 Manager 里玩家实体这类 subject 的登记。脏通知器、冻结内容和在途捕获在 `SubjectSyncState` 上各只有一份。第二个 Manager 登记会换掉第一个的通知器，第一个 Manager 的订阅者从此收不到变化。

强制点在状态上：`SubjectSyncState.ClaimSyncOwner` / `ReleaseSyncOwner`（[subject_sync.go](../../../framework/entity/subject_sync.go)）记录一个主人。

| 位置 | 动作 |
| --- | --- |
| `Manager.register` | 在 `m.mu` 内、放进表之前认领。锁序是 m.mu → 状态锁，和 `forget` 相同。 |
| `rebind` | 在 `subj.mu` 内认领新状态，放开已关闭的旧状态。 |
| `forget`、`Close` | 在清通知器的同一处释放。 |

被拒时本 Manager 不变，返回 `ErrSubjectRegisteredElsewhere`。错误信息点名实体、kind、命名空间，以及持有它的 Manager（`ManagerConfig.Name`，`Manager.String`）。各处的 Manager 名：wiring/nest 缺省是 `nest`，自身视图是 `self_sync`，game-demo 场景是 `scene`。

同一个 Manager 重复登记仍是空操作。注销后要等退役完成才放开，也就是 remove 已交付或订阅者会话已关闭（`forget`）。退役期间旧 Manager 仍欠订阅者 remove、仍持有通知器；提前放开，它的 `forget` 会清掉新 Manager 的通知器。

SelfView 登记被拒时留在 waiting，按错误文本去重记一次 Warn（`refused`），并计入滞留指标。

`ConfigureUnloadResync` 的“已接线”拒绝同样会点名已接上的 Manager。所以 game-demo 打开 self_sync 时，启动在 `service game init` 失败，信息指向 `self_sync`。

回归：entitysync 的 `TestASubjectStateFeedsOneManager`。

### 帧上限取接入层上限

Manager 的 `Limits.MaxFrameBytes` 在 `NewManager` 时经 `FrameSizeLimiter` 定下，之后不变。所以接入层上限必须在 Nest Mod Init 之前交给 `wiring/selfsync`。

- `wiring/nest.EntitySyncSetup` 有 `ConfigSchema` 和 `LoadConfig` 两个字段。Nest Mod 把前者并入自己的声明，App 在任何 Mod Init 之前检查一次（`--check-config` 也在同一处）。后者在 `Configure` 和 `NewManager` 之前调用。
- selfsync 读 `player_access.tcp.max_payload_bytes` 时，用的声明和生成的 player TCP Mod 逐字相同；不同时 `configschema.Merge` 报冲突。codegen 的 `TestPlayerTCPDeclarationAgreesWithKit` 通过快照 `kitconfig_gen.go` 的 `selfsync` 组钉住这一点。
- 独立 Gate 部署下，生成的 `IngressMod.WithSelfSync` 在装配期调 `SelfSync.LimitFrameBytes(Config.MaxPayloadBytes)`。Manager 建好之后再调会返回错误，经 `IngressMod.Init` 报出。
- `SelfSync.FrameLimit` 取 `Config.MaxFrameBytes`、配置上限、Ingress 上限中非零者的最小值；都没有时取 gateway 的缺省值。

单个玩家实体超过上限时，在 Manager 内就编码失败，随即断开该玩家（见下一节），超限的帧不会交到接入层。

回归：

- wiring/selfsync：`TestSelfSyncFrameLimitFollowsTheTCPPayloadLimit`（真实 Nest Mod Init + 真实 TCP：连接被断开，计 `session_lost_disconnect{reason=too_large}`，不计推送拒收，重连收到新 epoch 的全量）、`TestSelfSyncFrameLimitTakesTheSmallestAccessLimit`。
- 生成工程：`TestSelfSyncFrameLimitFollowsTheAccessLimit`，覆盖 `New()` 的配置检查和嵌入 TCP、IngressMod 两种接线，由 codegen 的 `TestSelfSyncGeneratedProjectOverRealTCP` 运行。

### 编码失败丢会话即断开

Manager 自己关会话有两条路，都在 `framework/sync/entitysync/flush.go` 的 `pushSessionFrames` 里：编码失败（帧没交给传输）和推送拒收。两条都经 `loseSession` 回调 `ManagerConfig.SessionLost`，原因统一是 `*entitysync.SessionLoss{Reason, Err}`。`LossReason` 取分类，`Unwrap` 保留原错误。

| 分类 | 来源 |
| --- | --- |
| `too_large` | `encodeLoss` 归类：frame 包的哨兵错误 `ErrFrameTooLarge` / `ErrComponentTooLarge` |
| `encode_failed` | `encodeLoss` 归类：其余编码错误 |
| `push_refused` | 推送被传输拒收 |

持有对象超过上限不会丢会话，见 [2G. 超额降级](#2g-超额降级)。

断开在接入层做一次。`wiring/selfsync.DisconnectLostPlayer(players, playerID, cause)` 是 `PushPlayerFrame` 的另一半：

- `push_refused`：什么都不做。传输拒收时已经断开过，或者玩家本来就没有连接。
- 其余原因：`CloseSessions(player, ErrSyncSessionLost 包 cause)`。确实关掉了连接时，计 `player.sync.session_lost_disconnect.total{reason}`，并打一条进程级限频 Warn（10 秒一条，带 `player_id`、`reason`、`suppressed_since_last_warn`）。不是 Manager 给出的原因（业务自己调用）按 `unknown` 计，同样断开。

接线：

- 自身视图由 `EntitySyncSetup.Configure` 包在 `SessionLost` 里自动接上：先断开，再由 `SelfView.SessionLost` 记 `lost`，等 `Deactivate` 收尾。
- game-demo 场景的 `sessionLost` 先调它，再 `settleLater`。

不变量：会话 ID 就是玩家 ID 的 Manager 丢掉会话后，不留下“连接活、同步会话死”的连接。推送拒收由 `PushPlayerFrame` 断开，其他原因由 `DisconnectLostPlayer` 断开。`settle` 看到的活跃连接只可能是丢会话之后的新登录，或者接入层还没注销的旧连接；后者的关闭事件会再 settle 一次。

回归：

- wiring/selfsync：`TestALostSessionDisconnectsThePlayerUnlessThePushWasRefused`。它先用 `MaxObjects: 2` 订阅第三个对象：暂缓，不断开，什么都不发。再让一个实体超过 `MaxFrameBytes`：断开一次，`too_large` +1，`push_refused` 不变，重开会话收到新 epoch 的 Full。最后让推送被拒：只由推送规则断开一次。
- wiring/selfsync：`TestSelfSyncFrameLimitFollowsTheTCPPayloadLimit`（真实 TCP：读到连接关闭，`too_large` +1，重连收到新 epoch 全量）。
- entitysync：`TestOneFramePerSessionPerTickSplitOnlyAtTheObjectLimit`、`TestWholeEntityTooLargeIsExplicitAndNeverTruncated`、`TestAFailingSessionIsClosedAloneAndTheOthersStillReceive` 钉住三种分类。
- 生成工程：`TestACrowdOverflowingASessionShrinksTheViewInsteadOfDisconnecting`（见 [2G. 超额降级](#2g-超额降级)）。
- 测试里模拟推送拒收时要用 `SessionLoss`；裸错误会按 `unknown` 被断开。

### 自身订阅钉住

SelfView 的 Direct 用 `SubscriptionSource.SubscribePinned` 订阅玩家自己。会话超过对象上限时，自己的实体永远排在最前，必要时挤掉一个优先级最低的未钉住对象，见 [2G. 超额降级](#2g-超额降级)。

### 组视图（GroupView）与自身视图共用会话

[group_view.go](../../../framework/sync/entitysync/policy/group_view.go) 是“成员看组实体（房间、队伍）”的生命周期，写法和 SelfView 相同。GroupView 拥有组实体的登记。

`Join`、`Leave`、`Disband`、`EntityLoaded` 只在 `GroupView.mu` 下记事实，把组放进 pending；锁内不调用 Manager。

`apply` 在政策阶段对每个候选组（pending ∪ waiting）依次：

1. 处理 `Disband`：退订本组成员，`Unregister` 组实体。
2. 退订已离开的成员。
3. `Register` 内存里的组实体。每个候选阶段都调用：同一状态是空操作；被别处注销后是新登记；旧状态已关闭时接上新状态。遇到 `ErrSubjectRetiring` 时等退役完成。
4. 给每名未订阅的成员 `SubscribeStamped`。失败的组（最常见的是会话没开）留在 waiting，每个阶段复查。

`SubscriptionSourceHooks.Released` 按戳把被框架丢掉的订阅置回未订阅，比如会话关闭或丢失、subject 被注销。`Resubmit` 也同样置回。所以会话重开的那个阶段会重新订阅，随新 epoch 的全量重发。

政策钩子按登记顺序执行。`wiring/selfsync` 在 SelfView 之后登记组视图，所以 SelfView 打开会话的同一个阶段，成员就能订阅。

`wiring/selfsync.Groups` 的 `Join`、`Leave`、`Disband` 在 Nest 事务里经 `nest.AfterCommit` 推迟到提交之后；在事务外立即记下。组实体的加载由 `SelfSync.entityLoaded` 按 kind 转交。

回归：

- policy：`TestGroupViewFollowsTheSessionsOfTheSelfView`（断线重连后房间回到全量）、`TestGroupViewRoomIsResentWithTheSecondConnection`、`TestGroupViewWaitsForTheGroupEntity`、`TestGroupViewLeaveAndDisband`、`TestGroupViewDisbandThenRejoinBeforeTheStage`、`TestGroupViewRefusesBeyondTheMemberLimit`。
- wiring/selfsync：`TestGroupsShareTheSelfSyncConnection`（真实 TCP：同一连接、同一推送编号上 `player/self` 和 `room/room` 两路互不干扰，重连后两路都是全量）、`TestGroupsMembershipChangesFollowTheNestCommit`、`TestGroupsRefuseWrongIDsAndDuplicateKinds`。

### Nest 只有一个 EntitySync 观察者

Mod 自带 Manager（`NewModWithEntitySync`），业务选项里又有 `NestOptionWithEntitySync` 时，`wiring/nest.Mod.Provide` 返回 `ErrEntitySyncObserverConflict`，不会静默覆盖业务的那个。回归：`TestEntitySyncModRefusesASecondEntitySyncObserver`。

## 2D. Lockstep 快照恢复

落后太多的会话可以先收一份业务快照，再从快照之后续帧。用法见[使用篇](../guide/04-sync.md)里讲落后会话恢复的那一节。这里写的是改这部分代码时要守住的规则。

代码分在四个文件里：

| 文件 | 内容 |
| --- | --- |
| [snapshot.go](../../../framework/sync/lockstep/snapshot.go) | 配置、恢复方式判定、取快照、分块、钉住历史 |
| [snapshot_wire.go](../../../framework/sync/lockstep/snapshot_wire.go) | CA 01 编解码，客户端重组 `SnapshotReceiver` |
| [match.go](../../../framework/sync/lockstep/match.go) | `catchupState`，以及 `pumpCatchup` / `settleCatchup` 的接线 |
| [wire.go](../../../framework/sync/lockstep/wire.go) | C9 v2 |

### 配置解析

`NewMatch` 里的 `resolveRecovery` 把配置解析一次，之后不再改：

- `Recovery` 为零值时，没配 Provider 解析成 catchup，配了解析成 auto。所以之后 `m.recovery` 不会是 `RecoveryUnset`。
- snapshot 和 auto 要求 Provider 与 `Reliable` 都非 nil。
- `MaxBytes` 不能超过 `MaxSnapshotBytes`。
- 可靠通道实现了 `nettransport.ReliablePayloadLimiter` 时，检查 `ChunkBytes + MaxSnapshotChunkHeaderBytes` 不超过 `MaxReliableBytes`。
- 可靠通道实现了 `nettransport.ReliablePacer` 并返回 true 时，每 Tick 的预算取 `BytesPerTick`。否则取 `UnpacedBytesPerTick`，这时预算只用来做准入。

`m.snapshots` 只在配了 Provider 时非 nil。catchup 模式走的代码和没有快照功能时完全一样。没有恢复中的会话时，`retainWindow` 只多一次空 map 判断。

### 每个会话的恢复状态

每个会话有一个 `catchupState`，只在 Match 的串行 owner 里修改。它有四个阶段：

| 阶段 | 字段 | 下一 Tick 的 `pumpCatchup` 做什么 | 钉住点（`recoveryPin`） |
| --- | --- | --- | --- |
| 追帧 / 续帧 | `snapshot == nil`；`recovered` 表示快照之后的续帧 | 发下一页 C7；游标早于窗口时 catchup 置 `unservable`，auto / snapshot 调 `beginSnapshot(SnapshotOutOfWindow)` | `recovered` 时钉游标，普通追帧不钉 |
| 等快照 | `snapshot != nil && snapshot.image == nil` | 不发送，只标记需要取快照 | 进入快照阶段时的窗口起点 `snapshot.pin` |
| 传快照 | `snapshot.image != nil` | `launchChunks` 从 `snapshot.offset` 发一批 | `image.Frame + 1` |
| 失败待通知 | `unservable != nil` | 发 C9 v2（这次恢复的最后一次可靠发送），结算后删除状态 | 不钉 |

进入快照阶段只有 `beginSnapshot` 一个入口。它取消在途的追帧页（`state.drop()`），清掉 `recovered`，并计一次 `lockstep.snapshot.total{reason}`。调用它的地方有三处：

- `routeRecovery`：收到请求时判定。auto 超过阈值时置 `fallback = true`。
- `pumpCatchup`：游标被窗口越过。
- `startSnapshot`：宿主强制发快照。

重复请求是幂等的：

- 会话已经有 `snapshot` 时，`startCatchup` 直接返回 nil。
- `from >= state.next` 的重复请求，`routeRecovery` 原样继续，不重新判定。
- `unservable` 在途时返回同一个错误。

状态在这些地方结束：

- `failRecovery` 把状态改成失败待通知，同时取消在途发送、清掉快照阶段。
- `settleChunks` 传完快照后设 `state.next = image.Frame + 1`、`recovered = true`。快照帧已经是头部时直接删状态，回到实时。
- 续帧页追到头时，由 `settleCatchup` / `collectCatchups` 删状态。
- `Detach` / `DetachSession` / `DetachSpectator`，以及同一席位 `Attach` 到新会话，都经 `dropCatchup` 删状态并调 `releaseIdleFetch`。会话正处在快照恢复中（`snapshot != nil` 或 `recovered`，且不在待通知阶段）时，计一次 `failed{reason="detached"}`。三个阶段都计，座位和旁观者各计 1 次；普通追帧和失败通知在途时不计。
- `Match.Close` 不经 `dropCatchup`。它取消全部在途发送和取快照，不计数，因为对局结束不算恢复失败。

### 取快照

快照在 Match 自己起的 goroutine 上取，`Tick` 不等它。

- `launchFetch` 在 `pumpCatchup` 末尾发起。条件是本 Tick 有会话在等、`m.fetch == nil`、本 Tick 没有刚收到结果。每局同一时刻只有一次。
- 请求范围按发起时的窗口定：`MinFrame = history.start() - 1`，`MaxFrame = servableHead()`。`servableHead()` 就是 `history.Latest()`，配了已提交门时不超过已提交帧。`Reason` 取第一个等待会话的原因。
- ctx 是 `context.WithoutCancel(Tick ctx)` 加上 `FetchTimeout`。结果经容量为 1 的 channel 交回。
- `fetchSnapshot` 在调用它的 goroutine 里做完全部校验和 SHA-256，`Tick` 只收结果。Provider panic 会被 recover 成 `errSnapshotProviderPanic` 并记 ERROR。超过 `maxBytes` 是 `ErrSnapshotTooLarge`。空数据或帧号越界是 `ErrSnapshotInvalid`。
- `collectFetch` 用 `select default` 非阻塞收取。到了 `deadline` 还没结果，就按 `context.DeadlineExceeded` 结算，不再等那个 goroutine。下一 Tick 可以再发起一次。
- `releaseIdleFetch` 在没有会话再等快照时取消在途的取快照，并丢掉 `m.fetch`，几 MiB 的结果不会一直挂在 Match 上。它在三个地方调用：`pumpCatchup` 发现本 Tick 没人等、`pinnedTrim` 让会话过期之后、`dropCatchup`。

`applyFetch` 把一次结果分给此刻所有在等快照的会话。

成功时：

- 每个会话拿到同一个只读的 `snapshotImage`，各自分到新的 `transfer` 编号（`m.lastTransfer` 单调递增），偏移从 0 开始，失败计数清零。
- 快照帧 + 1 早于当前窗口起点时，按 `ErrSnapshotInvalid` 给该会话计一次失败。只有宿主 `TrimHistory` 越过钉住点时才会这样。

失败时，先按错误定标签计一次 `failed`：too_large、invalid，其余都是 unavailable。然后逐个会话处理：

- too_large：立即 `failRecovery(snapshot_too_large)`。
- `fallback` 为真且游标仍在窗口内：回退到追帧（`state.snapshot = nil`），不计会话失败。
- 其余：`snapshotAttemptFailed`，达到 `CatchupMaxFailures` 时 `failRecovery(snapshot_unavailable)`。

### 分块与重发

`launchChunks` 在后台 goroutine 上，从已确认的偏移起逐块 `SendReliable`，直到本批确认字节达到预算或传完。每批至少一块，所以实际每批字节是预算向上取整到整块。整批共用一个 ctx，受 `CatchupSendTimeout` 限制。它交回 `written`，即确认写出的数据字节；失败时是失败前已经成功的部分。

每块的字节由 `snapshotImage.chunk` 每次重新编码。首块（偏移 0）带头部。

`settleChunks` 结算一批：

- `offset += written`。
- 有进展时清零失败计数，并计 `lockstep.snapshot.bytes.total{transfer}`（`transferLabel`：下载记 download，其余记 recovery）。
- 有错误时计一次失败。达到 `CatchupMaxFailures` 时删状态、计 `failed{abandoned}`，不发通知；`Tick` 返回的错误带 “snapshot transfer abandoned … the client must reconnect”。没达到上限时，下一 Tick 从确认的偏移重发。

超时但其实已经写出的块会再发一次。客户端按“同编号、偏移小于已收”把它丢掉。

“确认写出”的含义取决于通道。嵌入 TCP 是 `PushLockstepSessionWritten` 返回 nil，也就是写进了本机 socket 发送缓冲。独立 Gate 是 Game 本地准入。两者都不代表客户端已经收到。

客户端 `SnapshotReceiver.Accept` 是重组规则唯一的实现。Go 客户端和服务端测试共用它，C# 的 `LockstepAssembler` 逐条对照实现。规则如下：

| 收到的块 | 处理 |
| --- | --- |
| 新编号，偏移 0 | 取代未完成的旧传输 |
| 新编号偏移非 0、偏移跳跃、越过 total、首块的 total 超过客户端上限 | 坏包，`ErrFrameCorrupt`，丢弃进行中的传输 |
| 同编号，偏移小于已收（包括已完成传输的重发） | 丢弃 |
| 到齐 | 核对 SHA-256；不符为 `ErrSnapshotCorrupt`，编号仍记着，之后的重发会被丢弃 |

### 钉住历史

有恢复中的会话并且配了快照时，`retainWindow` 调 `pinnedTrim(keep)`：

- 裁剪点 = min(正常裁剪点, 所有会话的 `recoveryPin`)，下限是 `keep - PinFrames`。
- 钉住点早于下限的会话 `failRecovery(recovery_expired)`，计 `failed{expired}`，并释放钉住。

宿主调 `TrimHistory` 会直接裁剪，不看钉住点。之后由 `applyFetch` 和续帧路径按上面的规则兜住。

### Go 客户端

`FrameAssembler.Receive` 按首字节分流 C9 / CA / C7。

- 交出快照后置 `hasUnapplied`。在调 `ResumeAfterSnapshot` 之前，`Receive` 和 `IngestFrames` 都返回 `ErrSnapshotNotApplied`。
- 快照传输进行中，`IngestFrames` 丢弃收到的帧，计入 `Duplicates`。
- `ResumeAfterSnapshot` 清空整个乱序缓冲。如果只清 `<= frame` 的帧，缓冲里的 `frame + 1` 永远不会被排空，`Gap()` 恒为真，bot 会周期性地重发追帧请求。C# 客户端做同样的处理。

`robot.LockstepBot` 的处理：

- 首字节是 0xCA 且 `Receive` 报错时，一律终止。C7 坏包仍按“请求追帧”处理。
- 快照没到齐也算缺口未合，`checkGap` 会看 `SnapshotInProgress`。
- 分块在推进时把重试计数清零。这样分块数多于 `CatchupRetryPackets` 时不会重复请求。
- 恢复时丢弃 pending 帧和 apply 游标，并 `FrameHasher.Reset(got)`。

### 错误与指标

取快照、分块、续帧、钉住的失败都进 `Tick` 返回的 joined error，每条按会话写明 `catchup session N`。auto 超过阈值回退追帧不算错误，不进这里。

C9 v2 通知里的原因由 `CatchupUnservableError.Reason` 决定。`Reason` 为 0 时按 history_trimmed 解释，`EncodeCatchupUnservable` 保留为 history_trimmed 的写法。

指标名是包常量 `MetricSnapshot` / `MetricSnapshotBytes` / `MetricSnapshotFailed`。改名会让 `TestMatchSnapshotMetricNames` 和根包的指标门禁失败。`failed` 的 reason 取值有 unavailable、too_large、invalid、abandoned、expired、detached；`bytes` 与 `failed` 都带 transfer 标签。取快照失败按每次 Provider 调用、每种在等的 transfer 各计一次。口径见 [OBSERVABILITY](../OBSERVABILITY.md)。

### 已提交门

配置 `MatchConfig.CommittedFrame` 之后，要保证一条不变量：可靠通道上发出的 C7 帧，以及快照首块里的快照帧，都不超过发起发送时 `CommittedFrame()` 的值。

强制点只有两处，都经过 `servableHead()`，即 `min(history.Latest(), committed())`，没配门时就是 `Latest()`：

- `pumpCatchup` 开头算一次 `head`。读页上界取 `min(catchupBatch, head - next + 1)`。`next > head` 且 `next <= Latest()` 的会话直接 `continue`，不删恢复状态，也不发页。
- `launchFetch(ctx, head)` 的 `MaxFrame = head`。

还有一处是为了让会话能回到实时。Room 这类每 Tick 同步提交的宿主，页面最多发到 `Latest() - 1`，游标停在 `Latest()`，`settleCatchup` 的“越过最新帧”条件永远不成立。所以配了门时，`collectCatchups` 也会检查空闲的会话：没有在途发送、不在快照阶段、不在失败通知阶段。它的游标落进本 Tick 冗余包的覆盖范围（`next + depth > Latest()`）时，就删状态、切回实时。之后它收到的是宿主提交后才发出的广播。

没配门时，这三处的行为和没有门一样，空闲会话照旧由 `pumpCatchup` 发页。

门只挡 Match 自己在后台发的东西。实时广播要由宿主的 Datagrams 挡到提交之后。

### 改动后要跑的测试

| 改了什么 | 要跑的测试 |
| --- | --- |
| 已提交门 | `TestMatchCommittedFrameGatesCatchupAndSnapshots`，以及 `scripts/test-moba-generated.sh`（MOBA 夹具 Room 的两条用例） |
| 恢复方式判定 | 先跑 `TestMatchRecoveryRouting`（三种模式 × 窗口内 / 超阈值 / 越界），再跑 catchup 模式原有的全部用例，它们必须不改就通过 |
| 取快照 | `TestMatchSnapshotProviderRunsOffTheTick`、`TestMatchSnapshotFailureSemantics`、`TestMatchSnapshotFetchIsCancelledWhenNobodyWaits` |
| 分块 | `TestMatchSnapshotChunkPacingAndResend`、`TestMatchSnapshotUnpacedLaneUsesTheFixedBudget`、`FuzzDecodeSnapshotChunk`、`FuzzSnapshotReassembly`，以及 `tcp_test.go` 里的真实回环用例 |
| 钉住 | `TestMatchSnapshotPinsHistoryWithinBound` 和长局用例 |
| 断开时的计数 | `TestMatchSnapshotRecoveryDetachIsCounted` |
| 指标名 | `TestMatchSnapshotMetricNames` |
| Go 客户端乱序缓冲 | `TestFrameAssemblerResumeDropsBufferedFramesPastTheSnapshot` |

涉及并发的改动加 `-race -count=2`。

## 2E. Interest 的视野

用法见[使用篇](../guide/04-sync.md)里讲视野的那一节。下面是实现要守住的规则。

### 三种编号

三种编号不能混用：

- `Interest.held` 的键是 `(玩家 ID, 实体 ID)`。`Refusal.Observer` 是玩家 ID，也就是会话 ID，`sessionOf` 是恒等换算。
- 业务视野按 `ViewID` 登记在 [view.go](../../../framework/sync/entitysync/policy/view.go) 的 `viewRegistry.views` 里。`ViewID` 由业务分配，0 保留给主视野。主视野按玩家登记在 `mains`。
- 每个视野另有一个内部编号 `view.handle`，从 1 开始递增，不复用。它是空间视野在 `AOI.observers` 里的观察者编号，也是 `InterestEvent.Observer` 的值，还用作 `hold.layers` 来源键 `contribution{view: handle, block}` 里的 `view`。`view == 0` 表示 self。

`AOI` / `AOICluster` 不知道玩家。对它们来说，观察者就是一个空间视野。自排除只比较 `interestObserver.self`，即视野跟随的实体。这个比较出现在三处：[aoi.go](../../../framework/sync/entitysync/policy/aoi.go) 的 `evaluatePair` 和 `evaluateObserver` 的候选筛选，以及 [aoi_block.go](../../../framework/sync/entitysync/policy/aoi_block.go) 的 `evaluateObserved`。

### 合并各来源的贡献

`contribute(pair, source, layer, enter)` 是 held 唯一的写入口。它设置 `hold.layers[source] = layer` 或删除这一项，并把 pair 记进 `touched`。

`applyLocked` 负责结算：

1. 先 `drainAOILocked`，把 AOI 事件按 `spatialPlayers[handle]` 扇出给已生效的挂接玩家。
2. 最后按 `touched` 有序结算。`layers` 为空时 `Unsubscribe`；否则首次 `Subscribe`，层级变了就重订。

要守住的不变量：AOI 事件排空之后，玩家 p 对空间视野 h 的贡献恰好等于 h 当前的 `visible` / `blockVisible`。挂接（`seedSpatialLocked(enter)`）和解除（`seedSpatialLocked(!enter)`）都先 `drainAOILocked`，再按当前可见集写入，所以解除时不会漏删，也不会多删。

### 登记侧：单写者

[view.go](../../../framework/sync/entitysync/policy/view.go) 的 `viewRegistry` 是登记侧，只有一把短锁 `registry.mu`。它保存：

- 视野定义、挂接、关系成员与 `memberOf` 反查。
- 主视野的视点、视野与跟随（`view.at` / `sight` / `follow`）。
- 已登记的目标与代际号（`subjects`、`nextGen`）。
- 主视野限速（`viewChanged`）。
- 有序日志 `log []logEntry`，每条是一个门控事实 `queuedInterestFact` 或一个命令 `*viewOp`。
- 门控事实的预算 `facts`。

所有写入口只取这把锁，不取 `Interest.mu`。每个写入口都是同样的步骤：当场校验，改登记事实，`record` 一条命令或用 `queueFact` 追加一条事实，然后 `pushedLocked`。`pushedLocked` 在异步模式下唤醒应用线程，在同步模式下调 `Manager.WakeSync`。

命令有这些：

- 关系变更在记录时按当时的玩家 × 成员展开成 `opRelation`。
- 空间变更记下完整的放置参数，即 `opSpatialPlace`。其中 `positioned` 区分“显式给了视点”和“留在当前位置”。
- 玩家与目标的命令是 `opEnter` / `opWatch` / `opShow` / `opMove` / `opLeave` / `opHide` / `opMoveView` / `opMainView` / `opResubscribe`。

锁序是 `Interest.mu → registry.mu`。

### 应用侧：按日志顺序执行

应用方由 [interest_queue.go](../../../framework/sync/entitysync/policy/interest_queue.go) 的 `runLogLocked` 执行日志，执行时持 `mu`。一步分三段，段与段之间是锁边界：

1. `takeLog`：在登记侧锁内一次读齐门控事实的提交条件，然后取出整个日志。
2. `executeLogLocked`：只持 `mu`，末尾经 `recordStepLocked` 记下待结算的状态。
3. `requeue`：在登记侧锁内把留下的条目放回新条目之前，同时带回新到的条目数、是否仍有事实、预算占用的值。

结算的 `releaseFacts`、Drain 的 `backlog` / `drainSnapshot` 也都在登记侧锁内取值。锁外不回读 registry 的字段。

执行段按顺序处理每一条：

- 命令：在 AOI 批次之外 `runOpLocked`。
- 已回滚或被拒的门控事实：直接完成。
- 未确认的门控事实：留在原位，挡住同一 `(目标, 代际)` 后面的事实。别的目标的事实可以越过它。
- 代际号不等于 `placed[目标]` 的事实：已被之后的撤除或再次放置越过，完成但不应用。
- 就绪的事实：进 AOI 批次。连续的事实由 `beginBatch` / `endBatch` 包住。

一步只在前缀边界停下。到了上限（取用了 `BatchSize` 个事实，或者 ApplySync 的单位上限）之后，切点落在第一个“已取用的提交全部结束”的位置，也就是 `reach`：已取用的提交在快照里最后一条事实的位置。切点之前的条目全部处理，之后的全部留下。这保证了：

- 就绪事实不会被它后面的命令越过，命令也不会被它后面的事实越过。
- 一个提交不会被切开。`waitingFacts` 让部分就绪的提交整笔留在原位，同一目标后续的提交也被一起挡住。

代价是一步可能多处理一些交错进来的条目，上界是本步取到的日志快照。

完成的事实进 `applied`。它们仍然持有发布屏障和预算，结算之后才 `releaseAppliedLocked`。

撤除命令（`leaveLocked` / `removeSubjectLocked`）把玩家或目标记进 `departedPlayers` / `departedSubjects`。同一次结算里它们的 pair 又被持有时，`settlePair` 先 `Unsubscribe` 再 `Subscribe`。这样会话重开、目标重新登记之后不会丢订阅。这两个集合在结算末尾清空。

跟随只在应用侧维护。`followers[实体] = {handle}` 由 `placeViewLocked` 维护。`placeSubjectLocked` 和事实的应用在移动目标之后调 `moveFollowersLocked`。

### 合并多个视野的层级

- `selectedProfile` 对各视野给出的层级去重。
- `layerCovers(a, b)`：在 `ViewSets` 的每个实体类型里都满足 `a.Fields ⊇ b.Fields`，才算 a 包含 b。结果缓存在 `covers` 里，因为 `ViewSets` 构造后不变。
- 被包含的层级去掉。字段相同的两个按 `Manager.CompareProfiles` 留一个。剩下的做 `entity.UnionSyncProfiles`。

并集的身份由 [sync_view.go](../../../framework/entity/sync_view.go) 定义：`Lookup` 解析成字段并集，优先级取最小值。[subject.go](../../../framework/sync/entitysync/subject.go) 里的 `Manager.profilePriority` 对并集取各层级里最优的那个，和 `Lookup` 是同一条规则，所以 `ValidateViewPriority` 能对得上。

Manager 的跨政策来源选择不受影响。Interest 与 Group / Direct / SelfView 同时持有一个 pair 时，仍按优先级取一个。

### 视野参数归一

- `AOIConfig.withViewDefaults` 补零值，`validate` 做检查。
- `normalizeView` 是运行期唯一的夹取和量化入口。`AddObserver` / `SetObserverView`、`Interest.Enter` / `Watch` / `SetObserverView`、`DefineSpatialView` / `SetSpatialView` 都经过它。
- `AOI.placeObserver` 是登记、移动、换视野的共同落点。

### 按缩放级别换层

层级由 `InterestConfig.BandLayer(level, band)` 给出。`level` 取视野此刻的 `ObserverView.LOD`，在扇出时（`routeSpatial`、`seedSpatialLocked`）现读。AOI 事件本身只带档号。

换层有两个入口：`opMainView`（来自 `SetObserverView`）和 `placeViewLocked`（来自 `SetSpatialView`，以及重新 `Enter` / `Watch`）。它们在 AOI 重评之后调 `relayerLocked`：先 `drainAOILocked`，再按当前的 `visible` / `blockVisible` 对每个挂接玩家 `seedSpatialLocked(enter)`。这样保持了上面“合并各来源的贡献”里的不变量。层级没变的贡献在 `contribute` 里会被忽略。

- `sameLevelLayers` 在两层的共同档位和块覆盖映射都相同时跳过换层。缺省的 `DefaultBandProfile` 只看档，所以缺省配置下发出的帧不变。
- `BlockLayer` 为零值时，经 `blockLayerFor` 跟随当前层的 0 档。
- 启动期 `validateConfiguredLayers` 对每一层的 `0..len(该层分档)` 逐档校验。

### 上限的检查点

| 上限 | 在哪里检查 | 怎么计 |
| --- | --- | --- |
| `MaxVisible` / `MaxObserverBlocks` | AOI | 按观察者计，一个观察者就是一个视野 |
| `MaxViewsPerPlayer` | `viewRegistry.mainView` 和 `AttachView` | 含主视野 |
| `MaxPlayersPerView` | `AttachView` | 每个视野的挂接玩家数 |
| `MaxSpatialViews` | `viewRegistry.define` | 只计空间视野：`spatialViews` 达到上限时拒绝，`RemoveView` 减一；主视野不经 `define`，不计 |

这些检查都在改事实之前拒绝，并计 `entitysync_interest_view_limit_rejected_total{reason}`。`MaxSpatialViews` 超限时 reason 是 `spatial_views`，返回 `ErrSpatialViewLimit`。它只在登记侧计数，不改变执行器的切点和预算。

`NewInterest` 按 `worstObserverBlocks × MaxViewsPerPlayer ≤ MaxPlayerBlocks` 核算块预算。

### 提交门只管门控事实

只有门控事实走提交门。`SetObserverView`、视野操作、玩家与目标命令都不持 `HoldSyncPublication`。`QueueMove` / `QueueSpatial` / `QueueObservedBlocks` 的提交门语义不变，登记时会记下目标当前的代际号。

登记过任何条目之后（`registry.active`），Manager 的政策阶段会：

- 由 `settleQueued` 结算并重试。
- 由 `queuedPending` 把日志里的条目和未结算的事实计入 Drain。
- 把政策阶段的拒绝交给 `InterestConfig.OnRefusal`。

`Apply()` 在调用方线程上执行 `drainLogLocked` + `applyLocked`。诊断读（`Visible` / `Seen` / `ViewVisible` / `ObservedBlocks`）也先 `drainLogLocked`。它们都要取 `mu`，所以不要在 Nest 快池上调用。

### 两种应用模式

两种模式只差在谁、在什么时候执行日志，由业务按游戏类型在 `InterestConfig.ApplyMode` 里选。两者共用 `runLogLocked` 和结算入口 `applyLocked`。

**ApplySync**（缺省）：

- `settleQueued` 在 `mu` 内经 `runSyncStepsLocked` 一步接一步调 `runLogLocked(unitLimit)`，随即结算。
- 执行加结算不超过 `syncBudget`，即同步周期的一半，至少 1 ms。
- 每一步之前，`planSyncStep` 按 `applyCosts` 算出下一步的单位上限。`applyCosts` 记的是最近一步每单位的执行耗时，以及最近一次结算每单位的结算耗时。一个单位是一条命令，或者取用的一条事实。
- 结算预留 = max(预算/10, 每单位结算耗时 × `unsettledUnits`)。
- 算出的上限小于 1 时停止，计 `entitysync.interest.budget_stop.total` 并 `wake`，on_change 下会尽快再来一轮。每次政策阶段的第一步至少执行一个单位。
- 单位上限和 `BatchSize` 用同一条切点规则，停在第一个前缀边界。命令也计入单位。
- 不启动应用线程。`queueFact` 在事实已确认时 `wake`。
- 提交或调用之后，下一次 Flush 就可见。积压超过预算时顺延到之后的 Flush。
- `viewsPerPlayerFor`：`MaxViewsPerPlayer` 为零值时取 `SyncApplyMaxViewsPerPlayer`（9）。显式配置超过它会拒绝构造，返回 `ErrInterestConfig`，提示改用 `ApplyAsync`。

**ApplyAsync**：

- 由 `runApplier` / `applyStep` 执行。第一次登记时经 `signalApplierLocked` 启动 goroutine，`applierStarted` 受 `registry.mu` 保护。之后每次登记都非阻塞地唤醒它。
- 一步在 `mu` 内执行 `runLogLocked`，有进展时 `wake`，on_change 下会尽快结算。
- `settleQueued` 不执行日志，只结算。
- periodic 模式下，提交确认没有通知。日志里有未确认的事实时，按 1～8 ms 退避轮询。
- 两步之间至少间隔 `applyGather`：periodic 取同步周期的 1/10，on_change 取 `OnChangeBatchWindow`。
- `Close` 先关登记侧，停掉应用线程并等它退出（这时不持 `mu`），再释放 `applied` 和日志中事实的屏障。

AOI 读阶段“只评估移动过的目标”的做法见 [Block AOI](../INTEREST-BLOCK-AOI.md)。

### 被上限拒绝的订阅怎样等待

`hold.wait` 记录没订阅上的 pair 处在哪种等待里：`waitNone`、`waitRetry` 或 `waitRoom`。只有从 `waitNone` 变成等待时才入队，所以每个 pair 在重试表或等空位队列里至多一项。`settlePair` → `settleUnsubscribedLocked` 不会去说正在等待的 pair，一次结算里每个 pair 至多说一次。

`applyLocked(allRetries)` 的顺序：

1. `takeRetriesLocked` 取出重试项。政策阶段至多取 `retryBudget`（4096）个，显式 `Apply` 全部取出。
2. 结算 `touched`。
3. 重说第 1 步取走的重试。`retryItem` 带着被拒时的 `*hold`；pair 释放后又被持有时，旧项作废。
4. `settleRoomLocked` 处理等空位的 pair。
5. `reportWaitsLocked` 报指标和汇总告警，然后释放发布屏障。

等空位的规则写在 [interest_queue.go](../../../framework/sync/entitysync/policy/interest_queue.go) 的“等空位”一节：

- 被 `ErrSubscriberLimit` 拒绝的 pair 进 `roomWait[subject]`，记录观察者 → 入队序号。它不写 `refused`，只在进入时报告一次 `Refusal`。
- subject 已经有人排队时，新被持有、且不含 self 的 pair 不先说，直接排到队尾，不插队。
- 等空位的 pair 后来含了 self（被钉住），就出队并立即说。
- 第 4 步先对每个排队的 subject 查一次 `Manager.SubscriberRoom`。这是只读调用，锁序 `in.mu → subj.mu`，与 `Subscribe` 相同。空位为 0 的 subject 跳过。
- 有空位的 subject 按升序处理，按入队序号取前“空位数”个重说。又被上限拒绝（空位被别的来源抢先）的留在原位，以 `Retry` 报告，并停止处理这个 subject。被别的原因拒绝的转入重试表。
- 稳态成本是 O(等待的 subject 数)，与被拒 pair 的数量无关。

钉住的订阅不受上限约束。Manager `subscribe` 的上限检查带 `!pinned`，Interest 的 self 和 SelfView 都是钉住的。所以每个 subject 的订阅数至多超出上限“钉住订阅的个数”。`SubscriberRoom` 按 `len(subj.subscribers)` 计算，钉住项和还欠 remove 的 leaving 项都占位。

Drain 与诊断：

- `queuedPending` 对重试项只看仍然有效（`retryLiveLocked`）且被拒次数不到 `retryStallAfter` 的项。
- 等空位的 pair 只在它的 subject 此刻有空位时阻挡 Drain，因为下一次政策阶段就会说它。没有空位时不阻挡，这和超额暂缓的处理一致。
- `drainStalls` 对有空位的 subject 列出 `subscriber_room`。

告警与指标：

- 等空位和重试停滞各自每 `waitWarnInterval`（10 秒，按 `in.now` 计）至多一条汇总 Warn。
- `entitysync_interest_retry_stalled_total` 仍按 pair 计。
- `entitysync_interest_room_waiting` / `entitysync_interest_room_waiting_subjects` 按 `limitedViews` 的做法跨 Interest 加总（`publishRoomWaitLocked`）。
- `entitysync_interest_room_refused_total` 每次进入等待计一次。

GroupView 用同样的思路，代码在 [group_view.go](../../../framework/sync/entitysync/policy/group_view.go) 的 `align`。成员上次被上限拒绝（`groupMember.waitsForRoom`）且组实体没有空位时，不再去说。每组每个阶段至多查一次空位，按成员 ID 顺序使用空位。告警每组每 10 秒一条。

### 回归用例

| 主题 | 用例 |
| --- | --- |
| 多视野基本行为 | [view_test.go](../../../framework/sync/entitysync/policy/view_test.go)：多空间视野不互相退订、共享关系视野扇出、阵营视野、层级取高或并集与实际打包字段、按视野的 `MaxVisible`、挂接上限、跟随可改可空、移除视野、ID / 种类 / Leave、块预算 |
| 关系、距离与 self | [policy_test.go](../../../framework/sync/entitysync/policy/policy_test.go)：`TestRelationMembershipSubscribesAndReleases`、`TestDistanceKeepsASubscriptionTheRelationDropped`、`TestDistanceBandsChangeTheSubscribedView`、`TestSelfVisibilityFollowsConfigAndLeave`、`TestTeamMembersSeeEachOtherAndLeaveCleansBothSides` |
| 观察者与编号 | `TestObserverAndSubjectIDSpacesStayApart`、`TestTwoObserversDoNotReleaseEachOthersSubscription`、`TestSetObserverView*`、`TestWatchSeesWithoutBeingSeen`、`TestQueuedMoveCarriesTheViewsThatFollowTheEntity` |
| 层级并集 | [aoi_test.go](../../../framework/sync/entitysync/policy/aoi_test.go) 的 `TestInterestUnionsTheLayersOfDifferentViews` 及其他 AOI 用例；`framework/entity` 的 `TestSyncLayerUnionResolvesFieldsAndPriority`；`entitysync` 的 `TestUnionProfilePriorityIsItsBestLayer` |
| 按缩放级别换层 | view_test.go 的 `TestZoomingOutSwapsTheWholeView`（两种模式）、`TestSpatialViewLevelChangeSwapsItsView`、`TestZoomedOutViewMergesWithOtherSources`、`TestBlockCoverageFollowsTheViewLevel`、`TestLevelSwitchWithoutLevelSpecificLayersSendsNothing`、`TestUndeclaredLevelViewIsRefusedAtConstruction` |
| 空间视野上限 | `TestSpatialViewsPerInterestAreLimited` |
| 两种模式共用的语义 | 用 `forEachApplyMode` 各跑一遍：回滚 / 拒绝不生效、同实体顺序与乱序确认、内容在结算前被屏障挡住、Leave / Hide 之后不卡 Flush、无法应用的事实只让一次 Flush 失败、Drain 与停滞诊断、Close 释放屏障等 |
| 单写者 | [interest_apply_test.go](../../../framework/sync/entitysync/policy/interest_apply_test.go)：`TestPlacementAfterAQueuedMoveIsNotDraggedBack`（Leave→Enter / Hide→Show / 再次 Enter）、`TestAnUnconfirmedMoveOvertakenByLeaveAndEnterIsDropped`（代际号）、`TestSyncApplyOneFlushDrainsTheCommittedBacklog`、`TestDirectCallsDoNotWaitForTheAOIBatch`（用 `BandLayer` 钉住政策阶段）、`TestLeaveAndEnterInOneSettleSubscribeTheReopenedSessionAgain`、`TestPolicyPhaseRefusalsReachOnRefusal` |
| 切点 | `TestACutStepKeepsLaterFactsOfATakenCommitBehindCommands`、`TestACommitWithAWaitingFactIsNotTakenInPart`、`TestUnitLimitStopsBeforeACommandToo` |
| 模式差异 | `TestApplyModeDecidesWhenACommittedMoveIsVisible`（同步模式 Flush 后可见且不起应用线程；异步模式 Flush 不应用、Drain 后可见）、`TestSyncApplyModeCapsViewsPerPlayer` |
| 只属于异步模式 | `TestFlushSettlesButDoesNotApplyQueuedFacts`、`TestAppliedButUnsettledFactsKeepTheQueueBudget`、`TestAppliedFactHoldsContentUntilSettled` |
| AOI 只评估移动过的目标 | `TestAOIBatchSubjectMovesDoNotRescanSettledObservers`、`TestAOIMovedOnlyEvaluationMatchesFullRecompute` |
| 等空位与重试 | [interest_test.go](../../../framework/sync/entitysync/policy/interest_test.go)：`TestOverCapPairsWaitForRoomInsteadOfBeingSaidEverySettle`、`TestOverCapPairSubscribesInTheSettleAfterRoomIsFreed`（Flush 与 on_change）、`TestANewPairDoesNotJumpTheRoomQueue`、`TestPinnedSelfIsNotRefusedBySubscriberLimit`、`TestSubscriberRoomWarnIsAggregated`、`TestOverCapWaitingHoldsDrainOnlyWhileThereIsRoom`；policy_test.go 的 `TestARetriedPairTouchedAgainIsSaidOncePerSettle`；`TestSelfViewIsNotRefusedBySubscriberLimit`、`TestGroupViewMembersWaitForSubscriberRoom` |
| Manager 侧空位 | [subscription_test.go](../../../framework/sync/entitysync/subscription_test.go) 的 `TestSubscriberLimitRefusesNewSessionsButNotPinnedSelf`、`TestSubscriberRoomCountsLeavingSubscriptions`；[type_schedule_test.go](../../../framework/sync/entitysync/type_schedule_test.go) 的 `TestTypeScheduleRemoveFreesSubscriberRoomWithoutWaitingForTheInterval`（周期类型的 remove 不等周期，空位时延同样是一次政策阶段） |

基准：`BenchmarkRelationViewMemberChange`、`BenchmarkRelationViewAttach`、`BenchmarkSpatialViewsPerPlayer`、`BenchmarkSharedSpatialView`。它们只量登记表和扇出，不含 Manager。压测脚本 `scripts/perf/sync-aoi` 用 `-views-per-player` / `-alliance-size` 打开多视野和共享关系视野。

## 2F. 远端只读对象（policy.Mirrors）

有些对象的权威不在本进程，本进程也没有它的 Nest 实体，但本进程的客户端要看见它。[mirror.go](../../../framework/sync/entitysync/policy/mirror.go) 里的 `policy.Mirrors[T]` 把这类对象接进同一个 Manager 与 Interest。

`gameplay/cellworld` 就是这样用的：分区 Scene 里，Base 进程的玩家要看见所在格（在另一个进程）的 Real / Ghost，还要看见别的 Base 上队友的快照。

### 版本

`MirrorVersion{Epoch, Seq}` 按字典序比较。`Apply` 只接受严格更新的版本，旧的和重复的都丢弃，与投递顺序无关。

`Mask` 是相对上一个被接受版本的字段掩码。调用方跳过了中间版本时必须给 0，表示全量。

Mirrors 用不绑实体的 `SubjectSyncState`。packer 在捕获路径上现取最新已接受的内容，所以 `Snapshot` / `Delta` 不能阻塞，也不能回调 Mirrors。

### 保留时间

`MirrorConfig.TTL` 是缺省的保留时间。`MirrorItem.Hold` 非零时只对这一份内容生效。同一对象的保留时间跟着最近一次被接受的那份走。cellworld 里，witness 每拍一份，按 TTL 1s 保留；队伍快照每秒一份，按 3s 保留。

`Expire` 按保留时间删除。删除后留墓碑 2 × max(TTL, 保留时间)，墓碑期内同版本或更旧的内容不会复活。

### 删除

`Remove` / `Expire` 依次执行 `Interest.Hide` → `Manager.Unregister` → 关闭状态 → 留墓碑。同一个 ID 再出现时，`Register` 排在退役之后，然后再 `Show`。

`Interest.Hide` 会把目标从所有关系视野的成员里去掉，这是 [interest.go](../../../framework/sync/entitysync/policy/interest.go) 里 `Hide` 的既有语义。所以 mirror 过期删除之后，即使同一对象后来又出现，它也不会自动回到之前的关系视野里。调用方要按自己的成员表重新 `SetMembers` 或把它加回去。cellworld 的组关系视野在 Base 心跳里每拍比较视野成员与成员表（`groupViewDrifted`）。

空间视野不受影响。对象再次 `Show` 进空间索引后，会按距离重新订阅。

### self 跟随自身实体

以某实体为 self 的玩家，在这个实体被 `Hide` 期间看不见自己。实体再次 `Show` 或 `Move` 进空间索引时，self 自动恢复。实现靠 `Interest.selfBy` 反查：`removeSubjectLocked` 收回，`placeSubjectLocked` 恢复。

### 回归用例

- [mirror_test.go](../../../framework/sync/entitysync/policy/mirror_test.go)：`TestMirrorJoinsTheSameSessionAsALocalEntity`、`TestMirrorDropsVersionsThatAreNotNewer`、`TestMirrorSendsDeltaForMaskAndFullForZeroMask`、`TestMirrorRemoveTombstonesAndRecreates`、`TestMirrorExpiresObjectsNotHeardFrom`、`TestMirrorPositionDrivesVisibility`、`TestMirrorConcurrentAppliesConvergeOnTheNewestVersion`、`TestMirrorCloseRemovesEverything`、`TestMirrorHoldOverridesTTLPerItem`。
- self 跟随：policy_test.go 的 `TestSelfFollowsItsEntityThroughHideAndShow`。
- 接入方的端到端：`gameplay/cellworld` 的 `group_test.go`、`world_test.go`，以及 `scripts/test-seamless-demo.sh`。

## 2G. 超额降级

一个会话持有的对象按类别计上限。超出时会话不关，Manager 减少同步给它的对象。对外契约见 [Entity Sync 生产契约](../ENTITY_SYNC.md) 的“超额降级”一节，设计说明写在 [over_limit.go](../../../framework/sync/entitysync/over_limit.go) 文件开头。改这部分代码时，下面几条要守住。

### 准入

准入点只有一处：`Flush` 在 `capture` 之后、`scheduleSends` / `scheduleSnapshots` 之前调 `admitWithinLimits`。

快路径 `batchOverLimit` 只做计数，不分配内存。它按会话、按类别数“已持有 − 本轮 remove + 本轮 create”。不超出时 `work` 原样往下走，所以未超额会话的帧逐字节不变。`TestUnderTheLimitFramesAreByteIdentical` 用全部帧的 SHA-256 钉住这一点。

超出时进 `degradeBatch`。`rankCreates` 按 `compareOverLimitRank` 排序：钉住的在前，`profilePriority` 小的在前，实体 ID 小的在前。前“空位”个保留。其余由 `deferCreate` 从本会话的批里摘掉：对象不进引用表，不发送，不计预算。

### 暂缓的订阅

`markOverLimitLocked` 依次做这些事：

- 置 `subscription.overLimit`。
- 从快照请求索引里摘除。`snapshotRequests.update` 的判断条件是 `kindSnapshot && !overLimit`。
- 清掉快照等待。
- 在 Manager 锁下登记进 `sessionLifetime.overLimit`。
- 计数，并排一条通知。

`capture`、`collectProfilesLocked`、`deferUnselectedSnapshotsLocked` 会跳过暂缓的订阅（看 `overLimit` / `waitsForRoom`）。它不在 pending 里，也不在快照索引里，所以 `Drain` 不等它。

订阅改成非 `kindSnapshot` 时（退订、离开、被撤销），`changeSubscriptionKindLocked` 清掉标记并减计数。`removeSubscriptionLocked` 删除索引项。

### 放回

`settleSubscriptions` 之后调 `releaseOverLimit(sid, sess)`。它按会话、按类别看准入后的持有数。低于上限时，按同一排序放回前“空位”个：清标记，`markPending`。

`HoldSession` 清空该会话的 `lifetime.overLimit`，全部放回。

所以放回一定发生在下一次 Flush 的准入之前。放回的对象和新来的对象按同一规则竞争。

### 钉住与挤掉

`SubscribePinned` 记录 `pinnedBy`。它是来源集合，各来源互不影响。钉住一个已在暂缓中的订阅，会立即放回。

准入时，钉住的新对象放不下，`evictForPinned` 从该会话同类的已持有对象里选优先级最低的未钉住者。结算时它以 `settlement.evict` 走 remove。`send_budget` 把它当 remove 处理：排在最前，不被预算挡住。被挤掉的订阅转为暂缓，通知里带 `Evicted`。

Manager 不会为未钉住的新对象挤掉已持有的对象。这件事由政策决定。

### 通知

`queueDeferralsLocked` 按来源合批。`deliverDeferrals` 在 `applyPolicies` 里调用，时机是释放通知和重新提交之后、各政策 `Apply` 之前。它调的是 `SubscriptionSourceHooks.Deferred`。

条目在交付时不复核，政策按自己的状态核对。Interest 会跳过已退订的 pair。`clearRetracted` 会一并清掉排队的通知。

`renotifyOverLimit` 在 `refreshSnapshotWindow` 之后调用，空 Flush 也会调。每过 `overLimitRenotifyInterval`（1 秒），它把暂缓超过这个间隔的订阅再通知一次。只通知一次是不够的：政策退订的可能是还没捕获的订阅，这在快照预算下很常见。那样想要的对象仍比放得下的多，流程会停住。

### 观测

| 位置 | 内容 |
| --- | --- |
| `noteOverLimit` | 计 `entitysync_over_limit_deferred_total{namespace,reason}`。`namespace` 取配置的类别名，类别 0 为 `*`。`reason` 是 `deferred`、`evicted` 或 `pinned_blocked` |
| `overLimitWarnGate` | 限频 Warn：10 秒一条，带被省略的次数 |
| `publishOverLimitGauge` | 每次 Flush 末尾按类别发 `entitysync_over_limit_waiting{namespace}` |
| `ManagerStats` / `AuditStats` | 两者对账；`AuditStats` 把 `waitsForRoom` 单独数 |
| `CheckHealth` | `OverLimitWaiting > 0` 时报降级 |

### Interest 一侧

实现在 [interest_over_limit.go](../../../framework/sync/entitysync/policy/interest_over_limit.go)。

来源用 `NewSubscriptionSourceWithHooks` 构造，`SubscriptionSourceHooks` 里登记 `Resubmit` 和 `Deferred`。

收紧由 `deferred` 完成。它用 `limitedViewForLocked` 为每条通知选一个视野，顺序是：只挂给本玩家的空间视野，然后是主视野，最后是共享空间视野。收紧共享空间视野时，挂接它的其他玩家也会一起少看。关系视野、块覆盖和 self 没有距离，不收紧；只来自它们的 pair 由主视野让位。

通知按视野合并计数后交给 `tightenLocked`。`tightenLocked` 从 `min(当前上限, 可见数)` 开始往下减，每一步经 `AOI.SetObserverLimit` 让 AOI 完整重评，从最远的成员开始离开。它一直减到每名玩家要的位置都真正腾出来，或上限到 0。离开的成员如果还经别的来源被这名玩家持有，就不算腾出位置。上限到 0 仍腾不够时，剩下的订阅留在 Manager 的超额暂缓里，等会话有空位再放回。

放宽在 `applyLocked` 开头的 `relaxLimitsLocked(now)` 里做：

1. 先用 `observerCrowded` 在当前上限内补位。
2. 冷却到期时，如果不拥挤，`liftLimitLocked` 撤掉上限。
3. 否则上调 `max(1, MaxVisible/8)`。`MaxVisible` 不限时按当前上限的 1/8 算。上调后达到 `MaxVisible` 就直接撤掉。

上调之后冷却期内又收到通知，冷却期加倍，从 `overLimitRelaxBase`（1 秒）到 `overLimitRelaxMax`（32 秒）为止。上调后安然度过冷却期，冷却期减半，但不低于 `overLimitRelaxBase`。

收紧、上调、撤掉和找不到可收紧的视野，分别以 `action` 为 `tighten`、`raise`、`lift`、`untightened` 计入 `entitysync_interest_over_limit_total{action}`。`entitysync_interest_limited_views` 是整个进程此刻收紧着的空间视野数，正常为 0。

视野撤出时调 `forgetLimitLocked`，`Close` 清空全部状态。

self 的 pair（`hold.pinned`）用 `SubscribePinned` 订阅。换档（reband）时保持钉住。

AOI 的 `visibleLimit` 先取观察者自己的上限（`SetObserverLimit` 设置的），没有时取 `MaxVisible`。`admitNearest`、`evaluateMoved`、`evaluatePair`、`evaluateObserver` 都按它计算。

### 不变量

- 任一时刻，客户端持有的对象 = 会话引用表 = 准入的 create 减 remove。
- 暂缓的订阅不在引用表里，不占预算，不让 Drain 等待。
- 准入后，同类持有数不超过上限。
- 钉住的订阅只在同类全是钉住对象时才暂缓（`pinned_blocked`）。

每个 subject 的订阅者上限是另一件事。它在 `subscribe` 准入时拒绝新会话，政策自己等空位，见 2E 的[被上限拒绝的订阅怎样等待](#被上限拒绝的订阅怎样等待)。钉住的订阅不受这个上限约束。

### 相关测试

- [over_limit_test.go](../../../framework/sync/entitysync/over_limit_test.go)：未超额时帧逐字节不变；暂缓与放回；钉住时挤掉优先级最低的对象；钉住一个暂缓中的订阅；Hold/Ready 后从零计；暂缓不占 Drain 与预算；RetryLater 重试的 tick；健康降级与指标；`-race` 下频繁变动时客户端表与服务端引用表一致；仍在暂缓时周期性再通知。
- [manager_test.go](../../../framework/sync/entitysync/manager_test.go) 的 `TestOneFramePerSessionPerTickSplitOnlyAtTheObjectLimit` 和 `TestNamespaceObjectLimitsAreCountedPerClass`：超出时暂缓，另一类不受影响。
- [interest_over_limit_test.go](../../../framework/sync/entitysync/policy/interest_over_limit_test.go)：两种应用模式下收缩到最近的 N 个，人群散去后恢复；`MaxVisible` 大于会话上限；self 不暂缓；Group 等空位；关系视野的 pair 由主视野让位。
- `wiring/selfsync` 的 `TestALostSessionDisconnectsThePlayerUnlessThePushWasRefused` 第 2a 步。
- 生成工程里的 `TestACrowdOverflowingASessionShrinksTheViewInsteadOfDisconnecting`、`TestTerrainDoesNotWidenThePlayerObjectLimit`、`TestTerrainChunksOverTheirLimitShrinkTheView`：真实 TCP 客户端解出的对象表与服务端持有集合一致，被丢的是最远的对象，连接不断开。

## 2H. 线格式与客户端解码

当前格式是帧协议 2、信封 v3。目标是让小改动的帧足够小：一步移动单帧 30 字节，同一帧每多一个对象 20 字节。格式定义见 [Entity Sync 生产契约](../ENTITY_SYNC.md) 的“线格式”一节。修改时保持下面几点。

### 帧

实现在 [codec.go](../../../framework/sync/frame/codec.go)。

- 整数都用最短 uvarint。非最短编码、超过声明上限、计数大于剩余字节，都当损坏拒绝。解码前不按计数分配内存。
- 增量帧写的是 `Tick−BaseTick`，所以 `BaseTick < Tick` 是格式本身的要求。
- Archetype 只出现在 create 上。`validateFrame` 拒绝带 archetype 的 update 和 remove。
- `frame.MaxHeaderBytes`、`MaxObjectHeaderBytes`、`MaxComponentHeaderBytes` 是各部分编码长度的上限。[session.go](../../../framework/sync/entitysync/session.go) 分帧时按上限预留，所以实际帧只会比预算短，不会超过 `MaxFrameBytes`。

### 信封

实现在 [wire.go](../../../framework/sync/entitysync/wire.go)。

增量只带标志、BaseVersion、`Version−BaseVersion`、可选的 mask / reason 和载荷。身份信息只在全量里：subject ID、Kind、命名空间、视图键、Codec、LOD、视图 schema。

这样做的依据是：会话持有一个 ObjectRef 期间，它只对应一个 subject。换 subject 必须先 remove 再 create，而 create 一定是全量。所以接收端可以从同一 ObjectRef、同一组件类型的上一份更新继承增量的身份。BaseVersion 仍然逐个核对。

增量沿用基线的 Codec，由服务端保证。[flush.go](../../../framework/sync/entitysync/flush.go) 的 `codecMismatchLocked` 在把增量分给 `kindLive` 订阅之前，比较载荷的 Codec 和 `subscription.codec`。`subscription.codec` 是会话持有的基线 Codec，只在结算全量时由 `settleSubscriptions` 更新。空载荷的增量不比较，也不改基线。

两者不同时，这份增量不发。订阅转回 `kindSnapshot`（`baseVersion = 0`），然后 `markPending` / `WakeSync`。下一次 Flush 补发全量（Reason = Resync），并计入 `entitysync_codec_resyncs_total{namespace}`。

改结算或分发路径时，保持“基线 Codec 只随全量变化”。这和 `Decoder` 的规则一致：空载荷增量不改基线 Codec。

### 客户端解码

Go 客户端用 `entitysync.Decoder`：

1. 先过 `frame.Receiver`，检查流、epoch、tick 和基线。
2. 再在复制出的对象表上解信封。
3. 整帧成功才替换对象表。失败时状态不变，之后只收全量。

`Decoder` 拒绝以下情况：

- create 一个仍在持有的 ref。
- 代际不符。
- ref 改换 subject。
- 没有基线的增量。
- 版本不连续，即 BaseVersion 不等于持有的 Version。

旧 epoch 或重复 tick 返回 `ErrStaleFrame`。

C# 的 `SubjectUpdate.Decode(data, baseline)` 和 C++ 的 `roost::sync_receiver` 用同一套规则。三种实现靠 `client/spec/packets.json` 里的 sync 金样对齐。

### 快照预算的估算

实现在 [snapshot_requests.go](../../../framework/sync/entitysync/snapshot_requests.go)。

没测过大小的候选，按本 lane 已测到的最小一份估算。还没有测到过时，按最小全量信封估算。不能退回到“只算最小信封”：增量变小后，最小信封远小于真实全量，同一窗口会多捕获一倍，再被字节预算挡回。`TestByteBlockedSnapshotsAreNotRecapturedEveryWindow` 覆盖这一点。

### DAO 补丁

增量用生成的 `MarshalSyncDelta` / `MarshalSyncChanges`，不带 `entity_id`。全量用 `MarshalSync`，见 [DAO 同步与 Protobuf](../DAO-SYNC-PROTOBUF.md)。

### 相关测试

- [codec_test.go](../../../framework/sync/frame/codec_test.go)：`TestFrameOverheadIsSmallAndBoundedByTheDeclaredMaxima`。
- [wire_test.go](../../../framework/sync/entitysync/wire_test.go)：
  - `TestAPositionDeltaCarriesLittleBesidesThePosition`：除位置补丁外，单帧开销不超过 24 字节，每多一个对象不超过 12 字节。
  - `TestSubjectEnvelopeRoundTripsAndADeltaInheritsItsIdentity`。
  - `TestDecoderRefusesWhatDoesNotContinueTheStream`：缺口、出错后只收全量、重放、伪造 ref 改换 subject、旧版本增量。
  - `TestADeltaInAnotherCodecThanTheBaselineGoesOutAsAFull`：自定义 packer 中途换 Codec。持有旧 Codec 基线的会话改收全量，已持有新 Codec 基线的会话照常收增量，空载荷增量不引起重同步。
- 生成工程里的 `TestScenePositionStepsCarryLittleBesidesThePosition`：走真实场景链路，玩家或怪走一步单帧不超过 32 字节，同一帧每多一个对象不超过 22 字节，补丁里只有位置字段。

改线格式会改变 `over_limit_test.go` 里“未超额逐字节不变”金样的哈希。更新哈希前，先确认帧的结构（对象、组件、信封字段）和改动前逐项相同。

## 3. 并发、失败与恢复的修改检查

修改前，沿正式调用入口确认拥有者、锁和事务的作用域、准入点和释放点。明确拒绝、已经接纳、结果未知、持久确认、投影完成，这几种情况要分别给出错误和收尾责任。

改公开类型、配置或线格式时，同时更新生成器、调用方和使用篇。否则同一个 tag 的实现和文档会有两套契约。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败。不要靠 sleep 让测试碰巧通过。

停机测试要检查在途回调和依赖的释放。持久化测试要检查恢复后的数据和重复输入。

## 4. 文件、类型与职责定位

<details>
<summary>需要定位代码时，展开源码文件与类型目录</summary>

下表列的是各包的主要文件，不是完整清单。

### client/wire

| 源码 | 导出类型（定位用） |
| --- | --- |
| [packet.go](../../../client/wire/packet.go) | `PayloadKind`、`Header`、`Packet` |

### gateway

| 源码 | 导出类型（定位用） |
| --- | --- |
| [gateway.go](../../../infra/network/gateway/gateway.go) | `Principal`、`Session`、`Request`、`Endpoint`、`EndpointFunc`、`Middleware` |
| [middleware.go](../../../infra/network/gateway/middleware.go) | 无导出类型；中间件函数 `RateLimit`、`Timeout`、`Recover`，错误 `ErrRateLimited`、`ErrEndpointPanic` |

### sync/entitysync

| 源码 | 导出类型（定位用） |
| --- | --- |
| [counters.go](../../../framework/sync/entitysync/counters.go) | `ManagerCounters` |
| [drain.go](../../../framework/sync/entitysync/drain.go) | `DrainStall`、`DrainStalledError` |
| [errors.go](../../../framework/sync/entitysync/errors.go) | `SessionLossReason`、`SessionLoss`；包级错误 `ErrManagerStopping`、`ErrSessionLimit` 等也在这里 |
| [flush.go](../../../framework/sync/entitysync/flush.go) | 无导出类型；`Manager.Flush` 在这里 |
| [manager.go](../../../framework/sync/entitysync/manager.go) | `ManagerConfig`、`Manager`、`ManagerStats` |
| [mode.go](../../../framework/sync/entitysync/mode.go) | `SyncMode` |
| [namespaces.go](../../../framework/sync/entitysync/namespaces.go) | `NamespaceLimits` |
| [over_limit.go](../../../framework/sync/entitysync/over_limit.go) | `DeferredSubscription`（超额降级，见 [2G](#2g-超额降级)） |
| [policy_queue.go](../../../framework/sync/entitysync/policy_queue.go) | `PolicyHooks`、`RetractedSubscription`、`SubscriptionSourceHooks`、`ReleasedSubscription`、`SubscriptionStamp` |
| [session.go](../../../framework/sync/entitysync/session.go) | 无导出类型 |
| [snapshot_budget.go](../../../framework/sync/entitysync/snapshot_budget.go) | `SnapshotBudget` |
| [snapshot_requests.go](../../../framework/sync/entitysync/snapshot_requests.go) | 无导出类型 |
| [subject.go](../../../framework/sync/entitysync/subject.go) | 无导出类型；`Manager.ValidateViewPriority`、`Manager.CompareProfiles` 在这里 |
| [subscriptions.go](../../../framework/sync/entitysync/subscriptions.go) | `SubscriptionSource` |
| [trace.go](../../../framework/sync/entitysync/trace.go) | `SyncTraceEvent`、`SyncTrace` |
| [transport.go](../../../framework/sync/entitysync/transport.go) | `SessionID`、`Transport`、`TransportFunc`、`SessionLifecycle`、`AsyncTransport`、`FrameSizeLimiter` |
| [wire.go](../../../framework/sync/entitysync/wire.go) | `WireVersion`、`EncodeSubjectUpdate`、`DecodeFrame`、`Decoder`、`ReceivedFrame`、`ReceivedObject`、`ReceivedComponent`、`ErrStaleFrame`（见 [2H](#2h-线格式与客户端解码)） |
| [workspace.go](../../../framework/sync/entitysync/workspace.go) | 无导出类型 |

### sync/entitysync/policy

| 源码 | 导出类型（定位用） |
| --- | --- |
| [aoi.go](../../../framework/sync/entitysync/policy/aoi.go) | `InterestEventKind`、`InterestEvent`、`AOIConfig`、`ObserverView`、`AOI` |
| [aoi_cluster.go](../../../framework/sync/entitysync/policy/aoi_cluster.go) | `AreaID`、`AOICluster` |
| [direct.go](../../../framework/sync/entitysync/policy/direct.go) | `Direct` |
| [self_view.go](../../../framework/sync/entitysync/policy/self_view.go) | `SelfProfile`、`SelfViewConfig`、`SelfView` |
| [group.go](../../../framework/sync/entitysync/policy/group.go) | `GroupConfig`、`Group` |
| [group_view.go](../../../framework/sync/entitysync/policy/group_view.go) | `GroupViewConfig`、`GroupView` |
| [interest.go](../../../framework/sync/entitysync/policy/interest.go) | `InterestConfig`、`Refusal`、`Interest` |
| [interest_queue.go](../../../framework/sync/entitysync/policy/interest_queue.go) | 无导出类型；`Interest.QueueMove`、`ErrInterestQueueFull`、`ErrObserverViewRate` 在这里 |
| [interest_over_limit.go](../../../framework/sync/entitysync/policy/interest_over_limit.go) | 无导出类型；超额降级的收紧与放宽（见 [2G](#2g-超额降级)） |
| [mirror.go](../../../framework/sync/entitysync/policy/mirror.go) | `MirrorVersion`、`MirrorConfig`、`MirrorItem`、`Mirrors`、`ErrMirrorConfig`、`ErrMirrorsClosed`（见 [2F](#2f-远端只读对象policymirrors)） |
| [profiles.go](../../../framework/sync/entitysync/policy/profiles.go) | 无导出类型 |
| [view.go](../../../framework/sync/entitysync/policy/view.go) | `ViewID`、`MainView`、视野错误 `ErrViewUnknown` / `ErrViewExists` / `ErrViewKind` / `ErrViewLimit` |

### sync/frame

| 源码 | 导出类型（定位用） |
| --- | --- |
| [codec.go](../../../framework/sync/frame/codec.go) | 无导出类型；`Encode`、`Decode` 和 `MaxHeaderBytes` 等长度上限常量在这里 |
| [frame_limits.go](../../../framework/sync/frame/frame_limits.go) | `Limits`、`ObjectRef`、`SnapshotMeta`、`Kind`、`ObjectOperation`、`ComponentOperation`、`ComponentDelta`、`ObjectDelta`、`Frame` |
| [receiver.go](../../../framework/sync/frame/receiver.go) | `Receiver` |

### sync/lockstep

| 源码 | 导出类型（定位用） |
| --- | --- |
| [assembler.go](../../../framework/sync/lockstep/assembler.go) | `FrameAssembler`、`Delivery`、`SnapshotMismatchError` |
| [command.go](../../../framework/sync/lockstep/command.go) | `Operation`、`Command` |
| [desync.go](../../../framework/sync/lockstep/desync.go) | `DesyncDetector`、`DesyncVerdict` |
| [history.go](../../../framework/sync/lockstep/history.go) | `History` |
| [match.go](../../../framework/sync/lockstep/match.go) | `MatchConfig`、`Match` |
| [sequencer.go](../../../framework/sync/lockstep/sequencer.go) | `PlayerID`、`FrameID`、`Input`、`Frame`、`SequencerConfig`、`Sequencer` |
| [snapshot.go](../../../framework/sync/lockstep/snapshot.go) | `RecoveryMode`、`SnapshotReason`、`SnapshotRequest`、`Snapshot`、`SnapshotProvider`、`SnapshotProviderFunc`、`SnapshotConfig` |
| [snapshot_wire.go](../../../framework/sync/lockstep/snapshot_wire.go) | `SnapshotChunk`、`ReceivedSnapshot`、`SnapshotReceiver` |
| [tcp.go](../../../framework/sync/lockstep/tcp.go) | `TCPSender` |
| [wire.go](../../../framework/sync/lockstep/wire.go) | `RedundantEncoder`、`CatchupUnservableError`、`RecoveryFailureReason` |

### sync/nettransport

| 源码 | 导出类型（定位用） |
| --- | --- |
| [channel.go](../../../framework/sync/nettransport/channel.go) | `SendError`、`ErrorHandler`、`AsyncTransportConfig`、`AsyncTransport`、`AsyncTransportStats` |
| [counters.go](../../../framework/sync/nettransport/counters.go) | `AsyncTransportCounters` |
| [kcp_transport.go](../../../framework/sync/nettransport/kcp_transport.go) | `KCPTransportConfig`、`KCPTransport`、`KCPTransportStats`、`KCPDatagramHandler` |
| [quic_transport.go](../../../framework/sync/nettransport/quic_transport.go) | `QUICTransportConfig`、`QUICTransport`、`QUICTransportStats` |
| [sender.go](../../../framework/sync/nettransport/sender.go) | `DatagramSender`、`DatagramPayloadLimiter`、`DatagramBatchSender`、`ReliableSender`、`ReliablePacer`、`ReliablePayloadLimiter`、`CompositeTransport` |
| [session.go](../../../framework/sync/nettransport/session.go) | `SessionID`、`SessionInfo` |
| [transport.go](../../../framework/sync/nettransport/transport.go) | `Transport`、`DatagramBatchTransport`、`SessionTransport`、`TransportFunc` |
| [udp_crypto.go](../../../framework/sync/nettransport/udp_crypto.go) | `AEADSessionProtector` |
| [udp_transport.go](../../../framework/sync/nettransport/udp_transport.go) | `UDPTransportConfig`、`UDPTransport`、`UDPTransportStats`、`UDPReceiveHandler` |

### sync/syncbus

示例在 `example_test.go`。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [delivery_id.go](../../../framework/sync/syncbus/delivery_id.go) | `DeliveryIDs` |
| [patch_syncer.go](../../../framework/sync/syncbus/patch_syncer.go) | `PatchSyncerConfig`、`PatchSyncer` |
| [subscription.go](../../../framework/sync/syncbus/subscription.go) | `Subscription` |
| [sync.go](../../../framework/sync/syncbus/sync.go) | `SyncMsg`、`Handler`、`IPublisher`、`IContextPublisher`、`ISubscriber`、`ILiveSubscriber`、`ISyncBus` |

### sync/syncbus/driver

| 源码 | 导出类型（定位用） |
| --- | --- |
| [jetstream.go](../../../framework/sync/syncbus/driver/jetstream.go) | `JetStreamSyncConfig` |
| [nats.go](../../../framework/sync/syncbus/driver/nats.go) | `Bus`：`ISyncBus` 加 `StopWithContext`。两种驱动都实现它，SyncBusMod 在编译期依赖它 |

### sync/syncbus/mirror

| 源码 | 导出类型（定位用） |
| --- | --- |
| [envelope.go](../../../framework/sync/syncbus/mirror/envelope.go) | `Op`、`Envelope`、`Store`、`Replicator` |

### syncstream

| 源码 | 导出类型（定位用） |
| --- | --- |
| [file_durability_unix.go](../../../framework/sync/syncstream/file_durability_unix.go) | 无导出类型 |
| [file_durability_windows.go](../../../framework/sync/syncstream/file_durability_windows.go) | 无导出类型 |
| [file_journal.go](../../../framework/sync/syncstream/file_journal.go) | `FileHistoryJournal` |
| [lifecycle_journal.go](../../../framework/sync/syncstream/lifecycle_journal.go) | `HistoryMutationKind`、`HistoryMutation`、`HistoryTarget`、`HistoryJournal` |
| [observability.go](../../../framework/sync/syncstream/observability.go) | `MetricSink`、`HealthOptions`、`HealthStatus` |
| [observability_impl.go](../../../framework/sync/syncstream/observability_impl.go) | `PublisherHealthOptions`、`PublisherHealthStatus` |
| [publisher.go](../../../framework/sync/syncstream/publisher.go) | `ErrorHandler`、`ConfirmedSyncPublisher`、`Publisher`、`PublisherOptions`、`Handler`、`SubscribeOptions`、`PublisherMetrics`、`PacketPublisher`、`BufferedPublisherOptions`、`BufferedPublisherMetrics`、`BufferedPublisher` |
| [syncstream.go](../../../framework/sync/syncstream/syncstream.go) | `Observer`、`Stream`、`Packet`、`Sink`、`BatchSink`、`HistoryOptions`、`History`、`ResyncReason`、`ResyncRequest`、`ResyncResult`、`SnapshotProvider`、`StreamStatus`、`HistoryMetrics`、`HistorySnapshot`、`HistoryStreamSnapshot`、`HistoryStore` |

</details>

## 5. 回归入口

改代码前，先在这里找到相关的已有用例。下面按包列出测试文件和其中的主要用例，每个文件只列一部分，完整列表看文件本身。

用 `-run` 按名字筛选，常用的方向有 `Test.*Lockstep`、`Test.*Watermark`、`Test.*Session`、`Test.*Retry`：

```sh
go test ./framework/sync/... -run 'Test.*Session'
```

结果以 `go test` 实际输出的 PASS、FAIL、SKIP 为准。被跳过的用例不算通过。

<details>
<summary>展开测试目录</summary>

### client/wire

| 文件 | 主要用例 |
| --- | --- |
| [golden_test.go](../../../client/wire/golden_test.go) | `TestClientProtocolGolden` |
| [packet_test.go](../../../client/wire/packet_test.go) | `TestPacketKindsAndGolden`、`TestPacketRefusesBadHeaderBeforeReadingPayload` |

### gateway

| 文件 | 主要用例 |
| --- | --- |
| [binding_test.go](../../../infra/network/gateway/binding_test.go) | `TestConcurrentBindSharesOneOwnerAndOneIdentity`、`TestBindingActivationReplacementAndOldCloseAreIsolated`、`TestBindingTerminalCapacityIsReservedBeforeAdmission`、`TestSessionReplacementDoesNotCrossPlayerIdentity`、`TestAnIngressBindingIsPushableWhileItsActivationCallbackRuns` |
| [gateway_test.go](../../../infra/network/gateway/gateway_test.go) | `TestChainOrderAndAuthentication`、`TestCompleteChannelEnvelopeMustFitActualLimits`、`TestGateStopRetriesShareOneDrainWaiter` |
| [middleware_test.go](../../../infra/network/gateway/middleware_test.go) | `TestRateLimitByPlayerAndMessage`、`TestRateLimitBackstopHoldsWithoutLimiter`、`TestTimeoutAndRecover`、`TestRecoverIsolatesReporterFailure`、`TestRecoverIsolatesDiagnosticFailure` 等 |
| [packet_test.go](../../../infra/network/gateway/packet_test.go) | `TestBindingPacketHasCompleteIdentityAndCurrentFormat`、`TestBudgetConsumesElapsedTimeAndDoesNotRestartAtReceiver`、`TestSubjectSourceAndAudienceAreExplicit` |
| [tcp_handshake_test.go](../../../infra/network/gateway/tcp_handshake_test.go) | `TestTCPBindFinishesBeforeACKAndActivationCanPushAfterACK`、`TestTCPRefusedOrPanickingBindNeverAcknowledgesAuthentication`、`TestTCPCloseInterruptsBlockedWriteAndPushSequencesFollowStream` |
| [tcp_test.go](../../../infra/network/gateway/tcp_test.go) | `TestTCPRuntimeBelongsToOneServerBeforeStart`、`TestTCPDefaultRequestBudgetsAreAppliedAtConstruction`、`TestHeartbeatKeepsAuthenticatedPushConnectionAlive`、`TestPerConnectionTokenBucketIncludesHeartbeats`、`TestFrameRoundTrip` 等 |

### sync/entitysync

| 文件 | 主要用例 |
| --- | --- |
| [batch_window_test.go](../../../framework/sync/entitysync/batch_window_test.go) | `TestOnChangeBatchWindowDoesNotSlide`、`TestOnChangeBatchWindowTickAndExplicitFlush`、`TestOnChangeZeroWindowAndConfiguration`、`TestOnChangeBatchWindowCancelAndRestart`、`TestOnChangeBatchWindowPreservesDelivery` 等 |
| [benchmark_test.go](../../../framework/sync/entitysync/benchmark_test.go) | 基准测试 |
| [manager_lifecycle_test.go](../../../framework/sync/entitysync/manager_lifecycle_test.go) | `TestAsyncTransportRetriesTheTickWhenTheResidentBudgetIsExhausted`、`TestAReopenedSessionStartsAboveEveryEpochItsReceiverHasSeen`、`TestInFlightDeliveryCannotOverwriteNewIntent`、`TestStopAndCloseRespectDeadlineWhileAnotherFlushIsInFlight`、`TestStopCancelsPushAndPreventsRestartUntilItReturns`、`TestCloseReleasesStateAfterFinalFlushError`、`TestModeConfigurationRequiresProducerAndKeepsDefault` 等 |
| [over_limit_test.go](../../../framework/sync/entitysync/over_limit_test.go) | [2G](#2g-超额降级) 的“相关测试”列出的超额降级用例 |
| [wire_test.go](../../../framework/sync/entitysync/wire_test.go) | `TestAPositionDeltaCarriesLittleBesidesThePosition`、`TestSubjectEnvelopeRoundTripsAndADeltaInheritsItsIdentity`、`TestDecoderRefusesWhatDoesNotContinueTheStream`、`TestADeltaInAnotherCodecThanTheBaselineGoesOutAsAFull`（见 [2H](#2h-线格式与客户端解码)） |
| [manager_test.go](../../../framework/sync/entitysync/manager_test.go) | `TestEachSessionGetsASnapshotThenDeltasAndOnePackServesThemAll`、`TestAFailingSessionIsClosedAloneAndTheOthersStillReceive`、`TestRetryLaterAbandonsTheTickWithoutBlamingAnySession`、`TestUnsubscribeAndUnregisterOweARemoveOnlyToWhoHoldsTheObject`、`TestCloseSessionForgetsItsSubscriptionsWithoutAFrame` 等。按命名空间的持有上限见 `TestNamespaceObjectLimitsAreCountedPerClass` 等 |
| [resubmit_test.go](../../../framework/sync/entitysync/resubmit_test.go) | `TestRetractedSubscriptionsWithoutAPolicyAreNotRestored`、`TestRetractedPolicySubscriptionsAreHandedBackOnceAfterReRegistration`、`TestReleasedOrUnregisteredRetractionsAreNotHandedBack`、`TestResubmitInterruptedByASecondRetractionIsHandedBackAgain`、`TestQueuedResubmitReturnsToTheRetractionTableOnce` 等 |
| [retirement_test.go](../../../framework/sync/entitysync/retirement_test.go) | `TestRetractSyncSubjectRemovesHeldObjectsBeforeRecreate`、`TestRetractSyncSubjectDoesNotRetireALaterRegistration`、`TestRegisterAfterRetirementCompletesOnceTheRemoveIsOut`、`TestRegisterAfterRetirementCompletesWhenTheLastSubscriberCloses`、`TestAQueuedRegistrationIsBoundedAndCancellable` 等 |
| [snapshot_budget_test.go](../../../framework/sync/entitysync/snapshot_budget_test.go) | `TestProfileDowngradeReplacesClientFields`、`TestWholeEntityPacketsSplitAndRetainIndependentFrameState`、`TestWholeEntityTooLargeIsExplicitAndNeverTruncated`、`TestWholeEntitySplitRetryContinuesFrameAndContentBaselines`、`TestSnapshotBudgetRotatesAndDoesNotDelayLiveUpdates` 等。按命名空间分路的预算见 `TestNamespaceSnapshotBudgetsAreSeparate` 等 |
| [snapshot_scheduling_test.go](../../../framework/sync/entitysync/snapshot_scheduling_test.go) | `TestLargeSnapshotFiniteBacklog`、`TestLargeSnapshotStarvedUnderChurn`、`TestLargeSnapshotSingleSession`、`TestByteBlockedWindowDoesNotRecaptureUntilNextWindow`、`TestByteBlockedSnapshotsAreNotRecapturedEveryWindow` 等 |
| [subscription_test.go](../../../framework/sync/entitysync/subscription_test.go) | `TestSubscriptionIndexTracksAllRemovalPaths`、`TestSessionRecoveryDoesNotLockUnsubscribedSubjects`、`TestSubscriptionIndexConcurrentLifecycle`、`TestFlushDoesNotSendOldSubscriptionToReopenedSession`、`TestPendingSnapshotStillRemovesAnAlreadyDeliveredObject`、`TestHoldThenReadyWithoutSubscriptionsClearsTheReceiver`、`TestEmptyFullAfterHoldIsRetriedUntilAdmitted` 等 |

### sync/entitysync/policy

| 文件 | 主要用例 |
| --- | --- |
| [aoi_test.go](../../../framework/sync/entitysync/policy/aoi_test.go) | `TestInterestEnterLeaveWithHysteresis`、`TestInterestBandsAndObserverMovement`、`TestInterestMaxVisibleEvictsFarthest`、`TestInterestObserverIsAlsoSubjectSymmetry`、`TestInterestDeterministicEventStream` 等 |
| [aoi_cluster_movement_test.go](../../../framework/sync/entitysync/policy/aoi_cluster_movement_test.go) | `TestClusterMaxVisibleReselectsOnSameBandMovement`、`TestClusterMovementCapacityMatchesDistanceOrder`、`TestClusterCapacityStaysNearestAmongCandidates`。覆盖同档移动后，Cluster 容量仍取候选内最近的 N 个 |
| [benchmark_test.go](../../../framework/sync/entitysync/policy/benchmark_test.go) | 基准测试 |
| [interest_test.go](../../../framework/sync/entitysync/policy/interest_test.go) | `TestObservedBlocksKeepOnePositionAndSubscription`、`TestSpatialAndBlockHandoverDoesNotRecreateBaseline`、`TestCoverageCommitRollbackRejectAndLifetime`、`TestCoverageLateObserverBudgetAndVisibilityLimit`、`TestFactAdmissionDoesNotWaitForPolicyLock` 等 |
| [policy_test.go](../../../framework/sync/entitysync/policy/policy_test.go) | `TestEnteringSubscribesToYourself`、`TestDistanceSubscribesReleasesAndDoesNotChurnOnTheBoundary`、`TestARelationKeepsASubscriptionDistanceDropped`、`TestLeavingReleasesBothDirections`、`TestARefusedSubscribeIsSaidAgainUntilItIsTaken` 等 |
| [view_test.go](../../../framework/sync/entitysync/policy/view_test.go) | `TestOnePlayersSpatialViewsDoNotReleaseEachOther`、`TestSharedRelationViewFansMemberChangesOut`、`TestCampViewsShareEveryUnitsSightWithTheWholeCamp`、`TestLayersOfSeveralViewsTakeTheRicherOrTheUnion`、`TestMaxVisibleCountsPerView` 等 |
| [self_view_test.go](../../../framework/sync/entitysync/policy/self_view_test.go) | `TestSelfViewSendsAFullSnapshotThenDeltas`、`TestSelfViewWaitsForTheEntityToAppear`、`TestSelfViewReconnectGetsAFullSnapshot`、`TestSelfViewReplacedConnectionKeepsTheView`、`TestSelfViewWaitsForTheConnectionToCloseAfterALoss`、`TestSelfViewEveryIsolatedLossIsRecoveredByTheReconnect`、`TestSelfViewLossRacingANewConnection`、`TestSelfViewCountsPlayersOnlineWithoutASession`、`TestSelfViewUnloadRetractionIsResubmitted`、`TestSelfViewRolledBackCreateIsBoundAgain`、`TestSelfViewCloseDuringFlush`、`TestSelfViewLoginAndDisconnectRace`、`TestNewSelfViewRefusesAnIncompleteConfig` |
| [group_view_test.go](../../../framework/sync/entitysync/policy/group_view_test.go) | `TestGroupViewFollowsTheSessionsOfTheSelfView`、`TestGroupViewRoomIsResentWithTheSecondConnection`、`TestGroupViewWaitsForTheGroupEntity`、`TestGroupViewLeaveAndDisband`、`TestGroupViewDisbandThenRejoinBeforeTheStage`、`TestGroupViewRefusesBeyondTheMemberLimit` |
| [interest_over_limit_test.go](../../../framework/sync/entitysync/policy/interest_over_limit_test.go) | [2G](#2g-超额降级) 的“相关测试”列出的 Interest 超额降级用例 |
| [mirror_test.go](../../../framework/sync/entitysync/policy/mirror_test.go) | [2F](#2f-远端只读对象policymirrors) 的“回归用例”列出的用例 |
| [resubmit_test.go](../../../framework/sync/entitysync/policy/resubmit_test.go) | `TestInterestResubmitsASubscriptionTheFrameworkRetracted`、`TestInterestDoesNotResubmitAPairItReleasedWhileTheSubjectWasAway`、`TestEachPolicyResubmitsItsOwnRetractedSubscription`、`TestGroupAndDirectResubmitAfterRetraction`、`TestGroupResubmitsAfterASecondRetractionBeforeDelivery` 等 |

### sync/frame

| 文件 | 主要用例 |
| --- | --- |
| [benchmark_test.go](../../../framework/sync/frame/benchmark_test.go) | 基准测试 |
| [codec_test.go](../../../framework/sync/frame/codec_test.go) | `TestEncodeFrameRefusesEachMalformedDelta`、`TestFrameCodecEnforcesLimitsAndRefusesCorruptBytes`、`TestEncodeFrameRefusesCountsAndSizesTheWireFormatCannotCarry`、`TestDecodeFrameRefusesHeaderCountsBeforeReadingOrAllocating`、`TestFrameOverheadIsSmallAndBoundedByTheDeclaredMaxima` |
| [receiver_test.go](../../../framework/sync/frame/receiver_test.go) | `TestReceiverGapRequiresFullAndIgnoresOldEpoch`、`TestReceiverApplicationFailureRequiresRecovery`、`TestReceiverPanicDoesNotLeaveUsableBaselineOrBusyReceiver`、`TestReceiverResetInsideCallbackCannotRestoreOldBaseline`、`TestReceiverRejectsStreamAndSchemaSwitchAndMalformedFrame` |

### sync/lockstep

| 文件 | 主要用例 |
| --- | --- |
| [command_test.go](../../../framework/sync/lockstep/command_test.go) | `TestCommandCodecAndOwnership`、`TestTCPSenderRejectsShortWorkerBeforeResolverOrSocket`、`TestMatchCommandUsesCurrentAuthenticatedBinding`、`TestTCPSenderBothLanesUseSameRouteAndBudget` |
| [tcp_test.go](../../../framework/sync/lockstep/tcp_test.go) | Match 经 TCPSender 接真实的嵌入式 TCP：`TestACatchUpOverEmbeddedTCPFollowsTheLinkInsteadOfOverflowingIt`、`TestACatchUpPageTheLinkCannotTakeTimesOutWithoutHoldingOtherSessions`、`TestALiveBroadcastOverEmbeddedTCPNeverWaitsForAStalledConnection`、`TestALiveBroadcastOverEmbeddedTCPDropsTheFrameWhenTheResidentBudgetIsExhausted`、`TestASnapshotOverEmbeddedTCPFollowsTheLinkAndKeepsOtherSessionsLive`、`TestRobotsRecoverFromASnapshotOverEmbeddedTCP`。快照用例跑回环直连和深缓冲中转两条链路，快照大小按链路上界推出，带一组只准入的对照，并把服务器写完和客户端收齐分开观察 |
| [snapshot_test.go](../../../framework/sync/lockstep/snapshot_test.go) | 快照恢复：`TestMatchCommittedFrameGatesCatchupAndSnapshots`（已提交门）、`TestMatchRecoveryRouting`、`TestMatchRecoveryConfigValidation`、`TestMatchSnapshotProviderRunsOffTheTick`、`TestMatchSnapshotFailureSemantics`、`TestMatchSnapshotChunkPacingAndResend`、`TestMatchSnapshotPinsHistoryWithinBound`、`TestMatchSnapshotUnpacedLaneUsesTheFixedBudget`、`TestFrameAssemblerResumeDropsBufferedFramesPastTheSnapshot`、`FuzzDecodeSnapshotChunk`、`FuzzSnapshotReassembly` 等 |
| [example_snapshot_test.go](../../../framework/sync/lockstep/example_snapshot_test.go) | `Example_snapshotRecovery`：服务器参考模拟发布检查点，断线超过窗口后经快照恢复，核对输出 |
| [e2e_gate_test.go](../../../framework/sync/lockstep/e2e_gate_test.go) | `TestLockstepEndToEndGate`、`TestE2EBotShutdownWaitsForInFlightOutput` |
| [history_long_test.go](../../../framework/sync/lockstep/history_long_test.go) | `TestMatchLongRunCatchupAfterRollingTrim`、`TestHistoryExtremeRangeAndTrim`、`TestHistoryLongRollingWindow`、`TestHistoryGradualShrinkReleasesBackingArray`、`TestMatchDefaultRetentionBoundsLongMatch`、`TestMatchAutoRetentionOvertakesStalledCatchup`、`TestMatchRetainFullHistoryKeepsEveryFrame`、`TestMatchHistoryRetainFramesValidation` |
| [lockstep_test.go](../../../framework/sync/lockstep/lockstep_test.go) | `TestSequencerOptimisticLockingAndLateFolding`、`TestSequencerDeterministicFrameBytes`、`TestRedundancySurvivesPacketLoss`、`TestBroadcastCodecRoundTripAndFailFast`、`TestHistoryCatchupPagingAndSequenceGuard` 等 |
| [match_test.go](../../../framework/sync/lockstep/match_test.go) | `TestMatchTickBroadcastsRedundantFrames`、`TestMatchCatchupPagesHistoryThenGoesLive`、`TestMatchCatchupRequiresReliableLane`、`TestMatchDesyncVerdictSetSemantics`、`TestMatchTickSurvivesDeadSession` 等 |
| [submit_input_test.go](../../../framework/sync/lockstep/submit_input_test.go) | `TestSubmitInputPromiseReplayAfterCutIsIdempotent`、`TestSubmitInputPromiseOutOfOrderFutureFramesAreKept`、`TestSubmitInputPromiseExplicitInputStillOverridesFoldedPlaceholder`、`TestSubmitInputPromiseIdentityMemoryIsBoundedBetweenTicks`、`TestSubmitInputPromiseOutOfHorizonSubmissionDoesNotEvictAnIdentity` 等 |

### sync/nettransport

| 文件 | 主要用例 |
| --- | --- |
| [channel_test.go](../../../framework/sync/nettransport/channel_test.go) | `TestAsyncTransportReliableBackpressureKeepsAdmittedOrder`、`TestAsyncTransportReliableFailureIsTerminalAndHandlerPanicIsContained`、`TestAsyncTransportPreventsSessionIDReuseWhileOldSendDrains`、`TestTransportRejectsTypedNilDependencies`、`TestAsyncTransportCascadesSessionLifecycle` |
| [governance_test.go](../../../framework/sync/nettransport/governance_test.go) | `TestConcurrentSessionsShareOneHardResidentBudget`、`TestGlobalResidentBudgetIncludesInFlightAndReleasesOnCancel`、`TestReliableAgeIncludesQueueWaitAndDoesNotSendExpiredSuffix`、`TestCloseDeadlineReleasesQueuedAndBusyBudget`、`TestRegisterSessionRefusesZeroDuplicateOverLimitAndClosed` 等 |
| [protocol_transport_test.go](../../../framework/sync/nettransport/protocol_transport_test.go) | `TestAEADSessionProtectorRejectsReplayAndTamper`、`TestAEADSessionProtectorNeverReusesNonceAfterSequenceExhaustion`、`TestUDPTransportEncryptedLoopback`、`TestQUICTransportDatagramAndReliableLoopback`、`TestKCPTransportOOBAndReliableLoopback` |

### sync/syncbus

| 文件 | 主要用例 |
| --- | --- |
| [example_test.go](../../../framework/sync/syncbus/example_test.go) | `Example_reconcileAfterLoss`：有限投递的兜底模板，序号缺口和周期对账都会触发快照替换，核对输出 |
| [patch_syncer_test.go](../../../framework/sync/syncbus/patch_syncer_test.go) | `TestPatchSyncerPublishesAndAppliesRemotePatch`、`TestPatchSyncerRejectsMismatchedKey`、`TestPatchSyncerSkipsEmptyPatch`、`TestPatchSyncerRefusesIncompleteConfigurationAndZeroKeys`、`TestPatchSyncerStopWaitsForInFlightApply` |
| [subscription_test.go](../../../framework/sync/syncbus/subscription_test.go) | `TestSubscriptionUnsubscribeStopContract`、`TestSubscriptionRefusesDeliveriesAfterUnsubscribe`、`TestSubscriptionSelfUnsubscribeWaitsOnlyForOthers`、`TestSubscriptionSelfUnsubscribeInReentrantDelivery`、`TestSubscriptionSelfUnsubscribeWithForeignContextTimesOut` 等 |

### sync/syncbus/driver

| 文件 | 主要用例 |
| --- | --- |
| [jetstream_contract_test.go](../../../framework/sync/syncbus/driver/jetstream_contract_test.go) | `TestDurableSyncNamePromiseDistinguishesPrefixes`、`TestDurableSyncNamePromiseKeepsTheDefaultPrefixNameStable`、`TestJetStreamSyncBusPromiseSameTopicSubscribersAllReceive`、`TestJetStreamSyncBusPromiseHandlerPanicIsIsolated`、`TestJetStreamSyncBusPromiseConcurrentFirstSubscribersShareOneConsumer` 等 |
| [jetstream_test.go](../../../framework/sync/syncbus/driver/jetstream_test.go) | `TestJetStreamSyncBusPublishesAndAcknowledgesHandlerError`、`TestJetStreamSyncBusSkipsSelfMessages`、`TestJetStreamSyncPublishHonorsCanceledContext`、`TestJetStreamSyncUnsubscribeRemovesTrackedSubscription`、`TestDurableSyncNameAvoidsSanitizationCollision` 等 |
| [lifecycle_test.go](../../../framework/sync/syncbus/driver/lifecycle_test.go) | `TestJetStreamSyncBusStopContract`、`TestUnsubscribeWaitsForInFlightHandler`、`TestUnsubscribeFromOwnHandlerDoesNotDeadlock`、`TestUnsubscribeStopContract`、`TestMirrorStopAndRestartWithOldDeliveryInFlight` |
| [retirement_real_promises_test.go](../../../framework/sync/syncbus/driver/retirement_real_promises_test.go) | `TestRealRR25BoundedRetirement`、`TestRealRR25UnacknowledgedConnectionRecovery`。需要真实 NATS，见 [6. 改动后的检查](#6-改动后的检查) |
| [retirement_window_test.go](../../../framework/sync/syncbus/driver/retirement_window_test.go) | `TestLastUnsubscribeWindowDoesNotAcknowledgeUndelivered`、`TestRecreateWaitsForPreviousConsumerClosed`、`TestStoppingWindowKeepsDeliveryLimitAndBackoff`、`TestRR25HandlerOutcomeIsNotAdmission`、`TestRR25SelfUnsubscribeAndResubscribeDoesNotWaitForItself` 等 |

### sync/syncbus/mirror

| 文件 | 主要用例 |
| --- | --- |
| [envelope_test.go](../../../framework/sync/syncbus/mirror/envelope_test.go) | `TestReplicatorPublishesAndAppliesEnvelope`、`TestReplicatorRejectsForgedInnerIdentity`、`TestReplicatorHonorsCanceledPublishContext`、`TestPublishedMessagesCarryDistinctDeliveryIDs`、`TestReplicatorRefusesEachMalformedInboundMessage` 等 |
| [stop_test.go](../../../framework/sync/syncbus/mirror/stop_test.go) | `TestReplicatorStopContract`、`TestReplicatorStopWithContextWaitsForAdmittedHandlers` |

### syncstream

| 文件 | 主要用例 |
| --- | --- |
| [adapter_test.go](../../../framework/sync/syncstream/adapter_test.go) | `TestPublisherAndSubscriberRoundTrip`、`TestSubscriberRejectsEnvelopeMismatch`、`TestEnqueueReportsPublishErrors`、`TestObserverAndPayloadGuards`、`TestBufferedPublisherSignalsBackpressureAndDrains` 等 |
| [history_contract_test.go](../../../framework/sync/syncstream/history_contract_test.go) | `TestHistoryPromiseRecreatedStreamDoesNotReuseSequences`、`TestHistoryPromiseRecreatedStreamSurvivesJournalReplay`、`TestHistoryOpensWhenTheFirstWALRecordIsTornBeforeAnyCheckpoint`、`TestHistoryReplayRestoresLastActivity`、`TestRecoverKeepsTheProvidersSchemaVersion` 等 |
| [journal_test.go](../../../framework/sync/syncstream/journal_test.go) | `TestFileHistoryJournalLoadFailsClosedOnEachIntegrityDefect`、`TestFileHistoryJournalRefusesRecordsAfterCloseAndFromOtherVersions`、`TestJournalPromiseIndeterminateSyncStopsTheJournal`、`TestJournalPromiseIndeterminatePublishStopsTheJournal`、`TestJournalPromisePreSideEffectFailureIsRetryable` 等 |
| [syncstream_test.go](../../../framework/sync/syncstream/syncstream_test.go) | `TestHistoryAppendReplayAndAck`、`TestHistoryDetectsGapSchemaMismatchAndClientAhead`、`TestFullPacketRepairsTruncatedHistory`、`TestObserverStreamsAreIsolated`、`TestRecoverAutomaticallyAppendsFullSnapshot` 等 |

</details>

## 6. 改动后的检查

改完先跑受影响的包：

```sh
go test ./framework/sync/... ./infra/network/gateway/... ./client/wire/...
```

按改动范围再加：

| 改动 | 还要跑 |
| --- | --- |
| 跨包行为变化 | 全仓测试 `go test ./...` |
| 并发相关 | 加 `-race` 重跑受影响的包 |
| 生成器相关 | 重新生成，确认没有漂移，再用正式消费的工程验证 |
| syncbus driver 的退役与重连 | 带 `integration` 构建标签、设置 `ROOST_DATAENGINE_IT_NATS_URL` 跑 `retirement_real_promises_test.go` |

真实 NATS 用例要一个专用的、开了 JetStream 的 NATS。跑法：

```sh
ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:4222 \
  go test -tags integration ./framework/sync/syncbus/driver -run 'TestRealRR25'
```

没有新的测量，不要改容量承诺。性能数据看[性能报告](../../performance/README.md)。

## 限制

### 推送与会话

- 进程驻留预算持续耗尽时，共享 subject 会被放大：只要有一个订阅者这一轮没轮到，这个 subject 的捕获就作废，已经收到它的会话下一轮改收全量。自身视图一人一个 subject，不受影响；AOI 里被很多人看到的对象会受影响。持续耗尽说明健康流量已经持续超过发送能力。
- 持续发不完时，被拒的会话轮流等下一轮，每个会话大约每 ⌈N/k⌉ 轮才轮到一次，表现为同步延迟上升。
- 嵌入 TCP 的驻留预算没有 `max_age`：停读的连接占着的预算，要等它撞上每连接上限或 `write_timeout` 写超时、写协程退出后才归还。相关说明见 [GATEWAY](../GATEWAY.md) 的“嵌入 TCP 的出站”一节。
- 丢会话的原因一直存在时（例如某个实体始终超过帧上限），客户端会反复被断开、重连，框架不做防风暴；用 `player.sync.session_lost_disconnect.total{reason}` 和限频 Warn 发现，再修业务数据或调大上限。

### Lockstep

- Lockstep 用 catchup 恢复（没配快照来源时的缺省）时，落后超过历史窗口的会话会收到 C9 通知并终止；需要这类会话续场，就配置快照来源，改用 auto 或 snapshot 模式。
- Lockstep 快照 Provider 不响应 ctx 时，超时后它的 goroutine 可能还在跑，而下一 Tick 可能再发起一次取快照；Provider 要遵守 ctx。
- 分块的“确认写出”只代表写进本机 socket 发送缓冲（嵌入 TCP）或被 Game 本地准入（独立 Gate），客户端不一定收到；超时后已写出的块会重发，客户端按同编号、偏移小于已收丢弃。
- 快照分块连续失败达到 `CatchupMaxFailures` 时会放弃传输、计 `failed{abandoned}`，不发 C9 通知；客户端只能重连。
- 宿主调 `TrimHistory` 不看钉住点；裁过钉住点后，取回的快照帧 + 1 早于窗口起点时会按 `ErrSnapshotInvalid` 给会话计一次失败。
- 已提交门只挡 Match 在后台发的追帧页和快照；实时广播要由宿主的 Datagrams 自己挡到提交之后。

### Interest 与订阅者上限

- Interest 的 `Apply()` 和诊断读（`Visible` / `Seen` / `ViewVisible` / `ObservedBlocks`）要取 `mu`，不要在 Nest 快池上调用。
- ApplySync 下 `MaxViewsPerPlayer` 最多 9（含主视野），显式配置更大会构造失败；需要更多视野时改用 `ApplyAsync`。
- ApplySync 下积压超过一次政策阶段的预算时，结果顺延到之后的 Flush 才可见。
- 钉住的订阅（Interest 的 self、SelfView）不受订阅者上限约束，每个 subject 的订阅数可能超出上限，至多多出钉住订阅的个数。
- pair 排队等空位后，如果会话经另一个非钉住来源订阅上了同一个 subject，要等这个 subject 再出现空位才会重说；现有接线下与 Interest 重叠的只有钉住来源，所以没有触发路径，也没有兜底轮询。

### 远端只读对象

- Mirrors 的调用方跳过中间版本（丢消息）时，`Mask` 必须给 0，否则增量会套在错误的基线上。
- Mirrors 的 `Snapshot` / `Delta` 在 Manager 捕获路径上调用，不能阻塞，也不能回调 Mirrors。
- mirror 过期删除后又出现时不会自动回到之前的关系视野，调用方要按自己的成员表重新 `SetMembers`；空间视野会按距离自动重新订阅。

### 超额降级

- 会话某一类对象超过持有上限时，多出来的新对象会暂缓、不发给客户端，连接不断开；Manager 只为钉住的订阅挤掉已持有对象，其余要等政策退订腾出空位。内置政策里只有 Interest 登记了 `SubscriptionSourceHooks.Deferred` 并会收紧视野，Direct、Group、GroupView 的暂缓订阅只能等会话有空位；自己写的政策想主动让位，要登记 `Deferred` 并在收到通知后退订。
- 同一类里已持有的全是钉住的对象时，新的钉住订阅也只能暂缓（`reason=pinned_blocked`），这说明该类的上限配得太小，需要调大。
- 只要有订阅在超额暂缓，`CheckHealth` 就报降级；`OverLimitWaiting` 持续不为 0，说明政策的可见上限和会话持有上限不匹配。
- `AOICluster` 没有接入超额降级的视野收紧，用它时超额的对象留在 Manager 的暂缓里，等会话有空位才放回。

### 线格式与客户端

- 自定义 packer 中途换 Codec 时，持有旧 Codec 基线的会话会改收一次全量（计入 `entitysync_codec_resyncs_total`），所以 Codec 应保持稳定。
- 增量信封不带身份，客户端必须按连接各用一个有状态的解码器（Go `entitysync.Decoder`、C# `SubjectUpdate.Decode(data, baseline)`、C++ `roost::sync_receiver`）；解码失败后状态不变，之后只收全量。

### 测试

- 不带 `integration` 构建标签、不设 `ROOST_DATAENGINE_IT_NATS_URL` 时，真实 NATS 的退役用例不会运行；改 syncbus driver 时要自己准备 NATS 跑一遍。
