# Sync、Lockstep 与客户端

服务器上的数据变了，客户端要知道变了什么。有的对局还要把玩家输入按帧转发给所有人。Sync 提供这两类能力。

背包、位置这类数据用**状态同步**。按同一份输入推进同一场战斗用 **Lockstep**。两者解决的问题不同，不能互相替代。要给客户端推状态、设计视野，或者接帧同步对局时读这篇。

最短用法：让玩家收到自己 Player 的变化，在 `roost.yaml` 里打开 self_sync，再给要让客户端看到的 DAO 字段标 `sync`。完整步骤见下文“让玩家看到自己的状态：自身视图”。

```yaml
access:
    player:
        self_sync: true   # 默认关
```

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/04-sync.md)，其他子系统见[模块总目录](../README.md)。

## 1. 子系统分工

同步流、对局和空间区域分别叫 `StreamID`、`lockstep.Match`、`AreaID`。

`StreamID` 只在一条连接或一个同步上下文里有意义。Entity Sync 每个会话只有一条流，固定填 1。不要把它当成地图 ID 或副本 ID。

各个包的职责：

| 包（`framework/sync/` 下） | 负责什么 |
| --- | --- |
| `entitysync` | 维护 subject、session、subscription、profile，以及每个会话自己的帧 |
| `entitysync/policy` | 决定谁能看到谁，提供 Direct、Group、Interest、AOI 几种可见关系 |
| `frame` | 定义帧格式 |
| `nettransport` | 发送能力和背压 |
| `syncbus`、`syncbus/mirror` | 服务之间的数据复制 |
| `syncstream` | 带基线、增量和 journal 的同步流 |
| `lockstep` | 传输输入、帧和校验 |

`lockstep` 只负责把输入和帧送到位。不同客户端引擎算出来的结果是否一致，要业务自己保证。

### Block AOI 和手写 SpatialComponent

AOI 可以用 Block 做空间索引，空间组件手写 `SpatialComponent` 即可接入。Guard 回调和代码生成器都不用改。详见 [Interest 的空间索引与手写空间组件](../INTEREST-BLOCK-AOI.md)。

它的工作方式：

- 空间事实入队用一把独立的短锁。
- 每批先更新空间，再并行计算 observer。
- 同一个实体可以同时被多个块观察到，但它的实际位置只有一个。
- 内容要发布出去，必须同时满足两个条件：已经过了提交门，并且 policy 已经处理完相关的空间事实。

## 2. 状态同步流程

一个会话从打开到出帧，按这个顺序走：

1. 注册 subject。
2. `OpenSession` 打开会话。会话可以先处于 held 状态。
3. `Subscribe` 建立订阅。held 会话可以建立订阅，但不出帧。
4. `ReadySession`。会话从新 epoch 开始，第一帧是全量。
5. 之后由 Flush 或运行循环出帧。

对一个正在收帧的会话先 `HoldSession` 再 Ready，接收端的对象表会变成 Ready 时仍在的那些订阅。如果一个订阅都不剩，接收端收到一帧不含对象的 Full，旧对象同样被清空。细节见 [Entity Sync 生产契约](../ENTITY_SYNC.md)的“会话”一节。

多个来源可以订阅同一个 subject。每个来源各持一份引用，最后一个离开时才真正取消订阅。订阅关系记在 subject 上，对象的生命周期关系记在 session 上。

`PrepareViews` 汇总需要的 profile。先按优先级配置筛选，再按确定的顺序选视图。视图必须限制字段的可见范围，空视图和缓存复用都不能把权限放大。

快照预算只限制“尚未持有的对象”的冷创建。增量、remove 和已持有对象的全量不按冷创建计费。

### 按命名空间分开计上限

有时一类对象（例如地形块）需要自己的持有上限和快照预算，又不能挤占同一个 Manager 上的玩家、怪。这时在 `ManagerConfig.Namespaces` 里按 subject 的命名空间列出它，值是 `NamespaceLimits{MaxObjects, SnapshotBudget}`。

- 每一类各自计持有上限。没列出的那一类仍用 `Limits.MaxObjects`，不会因此放宽。
- 每一类各走一路快照预算，互不占额度。轮转和字节软上限在每一路内照旧生效。
- 不配置时，行为和没有这一项时完全相同。
- 某一类超出上限时，按后面“上限”一节说的超额降级处理：只暂缓这一类放不下的新对象，不关会话。持有量仍应靠这一类所用政策的 `MaxVisible` 压在上限以内。
- 每帧的对象数仍按 `Limits.MaxObjects` 切分，接收端的帧上限不用改。
- 客户端如果显式设了对象表容量，要不小于各类上限之和。

契约细节见 [Entity Sync 生产契约](../ENTITY_SYNC.md)的“按命名空间分开计”一节。

### 让玩家看到自己的状态：自身视图

最常见的需求是“客户端收到自己的金币、道具变化”。生成工程这样打开它：

1. 在 `roost.yaml` 的 `access.player` 上写 `self_sync: true`。默认是关的。
2. 生成器把 Nest Mod 换成 `NewModWithEntitySync`，并装上 `wiring/selfsync`。
3. Player 的标记缺省按 `sync=true` 处理。没写 `subjectPacker=` 时，生成器写一个默认 packer，它的视图 `self` 包含 DAO 的全部 sync 字段。
4. 业务只需要给要让客户端看到的字段标 `sync`。要裁剪字段或用别的视图时，自己写 packer，并在标记上写 `subjectPacker=`。

步骤、生成物和客户端解码见 [PLAYER-ACCESS](../PLAYER-ACCESS.md)的“玩家看自己的状态（self_sync）”一节。

运行时的行为：

- 鉴权 ACK 之后登记连接。下一个 tick 打开会话，把 player 绑定给自己（`policy.Direct`，视图 `self`）。
- 第一帧是全量，之后提交的变化发增量。
- 实体还不在内存时，等它出现再绑定。
- 断线重连、同一玩家的新连接都从全量开始。
- 全部连接断开后，关闭会话并注销 subject。

整个生命周期由 core 的 [`policy.SelfView`](../../../framework/sync/entitysync/policy/self_view.go) 负责。回调只记录事实，Flush 的政策阶段一次性对齐，所以登录、断线、顶号和 Flush 交错发生时，业务不用处理。多人视图（附近的人、队友）用后面的视野（Interest）。

#### 慢消费者会被断开

一帧被一条活着的连接拒收时，传输（`wiring/selfsync.PushPlayerFrame`）关闭这名玩家的全部连接，Manager 关闭会话。客户端重连后从全量开始。SelfView 不会在原连接上重开会话。

例外是整个进程的出站驻留预算耗尽。这时不是某个客户端慢：这一次没交付到的内容保留脏状态，下一次从被拒的会话开始重试，已交付的照常提交，连接和会话都不动。

自建 Manager、会话 ID 就是玩家 ID 的场景（例如 game-demo 的场景），也用 `PushPlayerFrame` 做 Transport。规则和理由见[实现篇](../impl/04-sync.md)的“自身视图（SelfView）的生命周期”一节，以及 [GATEWAY](../GATEWAY.md) 的“慢消费者：跟不上就断开”一节。

#### 框架强制的两条规则

- 一帧的上限取接入层的上限：嵌入 TCP 时是 `player_access.tcp.max_payload_bytes`，独立 Gate 时是 Game Ingress 的载荷上限。它在 Manager 创建前就定下，所以超过接入层上限的帧不会推出去。
- 一个 `SubjectSyncState` 只能登记在一个 Manager 上。第二个 Manager 登记时得到 `entitysync.ErrSubjectRegisteredElsewhere`，错误里会点名已经登记它的 Manager。所以工程里如果另有自建 Manager 登记 Player，就不能同时打开 self_sync。房间这类按组推送的实体，用下一节的 `sync_groups` 装到同一个 Manager 上。

### 按组同步房间和队伍

按组同步和自身视图走同一条连接。要把“房间状态推给房间里的人”，在 `access.player.sync_groups` 里列出实体包名，例如 `party_room`。这一项需要先打开 `self_sync`。

- `roost project sync` 在实体包里创建一次业务文件 `sync_group.go`（`SyncGroup`）。把里面的视图键改成你的 packer 认识的那个。
- bootstrap 把它交给 `PlayerSelfSync`。
- 业务在决定成员关系的 handler 里调用 `SyncGroup.Join(房间实体 ID, 玩家 ID)`、`Leave`、`Disband`。在 Nest 事务里调用时，动作推迟到提交之后执行；事务回滚就不发生。

框架和业务各管一部分：

| 框架负责 | 业务负责 |
| --- | --- |
| 成员断线后保留成员关系，重连的那个同步周期收到房间全量 | 决定谁是成员 |
| 顶号时随新 epoch 重发 | 宽限期满或成员离开时调用 `Leave` |
| 房间实体卸载、重载后重新登记 | 房间关闭时调用 `Disband`，之后再销毁实体 |
| `Disband` 后成员收到 remove | 进程重启后，在玩家重连的 handler 里再 `Join`（成员关系不持久） |

慢消费者和独立 Gate 的规则与自身视图相同：

- 停止读取的成员只会被断开自己的连接。同组正在读的成员照常收到每次变化。成员关系保留，重连后组视图随新 epoch 全量回来。
- 独立 Gate 下，这条连接的可靠队列满、组视图的一帧被拒收时，连接被关闭。重连后拿回拒收之后的最新值。

对应的测试是 `wiring/selfsync` 里的 `TestGroupsOverTCPCloseAStalledMemberOnlyAndTheReconnectGetsTheGroupFull` 和 `TestGroupsOverGateRecoverAfterEveryRefusedPush`。后者要 `-tags integration` 和私有 NATS。房间数、成员数的成本基准是 `policy.BenchmarkGroupViewFlush`。

两路同步共用同一条连接、同一个推送编号、同一个会话。一帧可能同时带玩家自己和房间两个对象。客户端按每个更新的命名空间（标记里的 `syncNamespace`）和视图键分流，只用一个 `entitysync.Decoder`。

不要为房间另建一个 Manager 交给 Nest。Nest 只有一个 EntitySync 观察者，这样做 Nest Mod 会在启动时报 `ErrEntitySyncObserverConflict`。没开 self_sync、自己开关会话的进程用 `policy.Group`。

契约和取舍见 [Entity Sync 生产契约](../ENTITY_SYNC.md)的“按组同步与 self_sync 共用连接”一节，完整用法见[派对房间手册](../PARTY-ROOM-INTEGRATION.md)的“房间内同步（SyncGroup）”一节。

### 视野：谁看见谁

`policy.Interest` 把玩家的视野归并成订阅。先看三种编号：

- **玩家 ID**：就是 Manager 的会话 ID。
- **实体 ID**：被看的目标。
- **视野 ID**（`policy.ViewID`，int64）：由业务分配和解释。联盟号、副本阵营、眼位、单位都可以，框架不解析，也不要求它是实体 ID。`0` 留给玩家主视野（`policy.MainView`），业务视野不能用 0。

#### 定义视野并挂给玩家

视野分两类。玩家和视野是多对多的关系。

| 视野 | 是什么 | 给的同步层级 | 入口 |
| --- | --- | --- | --- |
| 空间视野 | 一个视点 + `ObserverView{LOD, Radius}` + 可选的跟随实体 | 按视野当前的 LOD 层和距离档：`InterestConfig.BandLayer(level, band)`。缺省只看档：0 档 default、n 档 `bandN`，各层相同。额外块覆盖用 `BlockLayer`，零值跟随当前层的 0 档 | `DefineSpatialView(id, at, sight, follow)`、`MoveSpatialView`、`SetSpatialView`（服务端改视野，不限速）、`SetViewFollow` |
| 关系视野 | 一个显式的实体集合，例如联盟、队伍、好友、阵营全体单位 | 定义时给的一个层级 | `DefineRelationView(id, layer)`、`SetViewMembers` / `AddViewMembers` / `RemoveViewMembers` |

挂接和移除：

- `AttachView(playerID, id)` 把视野挂给玩家，`DetachView` 解除。
- `RemoveView(id)` 移除视野，并自动从所有玩家身上解除。之后同一个 ID 可以重新定义。

几种典型用法：

- 联盟：一个联盟一份关系视野，挂给全体成员。成员加入、退出只改这一份集合和挂接。
- 副本阵营：阵营里每个单位一个跟随它的空间视野，挂给阵营里的每个玩家。任何一个单位看得见，全阵营都看得见。
- RTS、召唤物：一个玩家挂多个空间视野。

读取用 `ViewPlayers`、`ViewMembers`、`ViewVisible`。`Seen(playerID)` 返回玩家经任一视野持有的全部目标，供诊断用。

#### 多个视野的合并

`(玩家, 目标)` 只要还有任一挂接的视野持有，就保持订阅。最后一个视野释放时才退订。几个视野之间不会互相退订：主视野走开了，眼位还看着，就不退订。

#### 同步层级

一个层级就是一个 `SyncProfile`，字段沿用现有的视图白名单。用 `dataengine.NewSyncViewSet` 按 DAO 字段名列出：

```go
var playerViews, _ = dataengine.NewSyncViewSet(db.PlayerDaoSyncFields(),
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "near"}, Fields: []string{"Name", "Level", "PosX", "PosY", "HP"}},
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "far", LOD: 1}, Fields: []string{"Name", "PosX", "PosY"}, Priority: 1},
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "alliance"}, Fields: []string{"Name", "AllianceRank", "Power"}},
)
```

同一个目标被几个视野看见时：

- 层级之间是包含关系（一个的字段是另一个的子集）：只订阅数据多的那个，身份就是它自己。
- 不是包含关系：各层级的数据都同步。订阅的是它们的并集 `entity.UnionSyncProfiles(...)`，`Key` 是各层级身份排序后用 `+` 连起来，例如 `alliance+far@1`。`SyncViewSet.Lookup` 把并集解析成字段的并集，所以 `NewMaskedSyncPacker` 和按 `Lookup` 打包的 packer 都不用改。

包含关系按 `InterestConfig.ViewSets` 里每个实体类型的字段判断。不配 `ViewSets` 时框架不知道字段，不同层级一律取并集身份。业务视图的 Key 不能含 `+` 和 `@`。

#### 决定谁拿哪个视图

谁拿哪个视图是业务配置。

> **注意**：不配 `BandLayer` 时，主视野的 0 档就是缺省视图，而缺省视图通常是全部同步字段。附近的人会收到别人的私有字段。

业务要按“他人可见”声明一个视图给主视野，按关系声明关系视野的层级。本人经 self 看自己时仍用缺省视图（`SelfLayer`）。

配了 `ViewSets` 之后：

- Interest 在构造时核对每类实体都声明了每个用到的层级。不会用到某层级的类型也要声明，例如怪的“队友”层级，字段可以和“他人”相同。
- 层级按字段的包含关系合并。本人在队伍里仍是缺省视图；队友站在身边时，不会在两个层级之间来回切换。
- Manager 的 `ProfilePriorities` 用 `entity.MergeSyncViewPriorities` 从同一批视图集得到。

game-demo 的做法见 [demo/README](../../../demo/README.md) 的“同步视图”一节：Player / Monster / Building 的“字段 × 视图”表，主视野用 `near`，队伍用 `team`。

#### 主视野

玩家 `Enter` 或 `Watch` 时自带一个空间视野，也就是镜头。它只挂给玩家自己，计入挂接数。下表的入口都作用于主视野：

| 登记 | 看 | 被看 | 移动 | 退出 |
| --- | --- | --- | --- | --- |
| `Enter(playerID, entityID, at, view)` 玩家 | 主视野跟随 `entityID`；经 self 看见自己 | 是 | `Move(entityID, to)`，跟随它的视野一起移动；只动视点用 `MoveView(playerID, to)` | `Leave(playerID, entityID)` |
| `Watch(playerID, at, view)` 观战 / GM | 主视野不跟随实体，没有 self | 否 | `MoveView(playerID, to)` | `Unwatch(playerID)` |
| `Show(entityID, at)` 怪物、掉落 | 否 | 是 | `Move(entityID, to)` | `Hide(entityID)` |

使用时注意：

- 已经用 `Enter` 登记的玩家不能直接改成 `Watch`，会返回 `ErrInterestConfig`。先 `Leave`。
- 同一玩家再次 `Enter`（重连）时，按这次的位置和视野重新登记。要保留原来的视野，就传 `ObserverView(playerID)` 的结果，demo 就是这样做的。
- `Leave` 解除玩家的全部挂接，撤掉主视野和 self，并把实体从所有关系视野的成员里去掉。业务视野本身保留，玩家重新进场后由业务重新挂接。
- `Hide` 也会把实体从关系视野的成员里去掉。以它为 self 的玩家（`Enter` 时的自身实体）在 Hide 期间看不见自己。它再次 `Show` 或 `Move` 进空间索引时，self 自动恢复，客户端收到一次全量。所以自身实体被 Hide 并注销、之后重新登记再 Show（例如 Base 上自己的 mirror 过期后又回来），业务不用另调 `Resubscribe`。

#### 跟随实体

空间视野跟随一个实体时，视点取实体的位置并随它移动。移动来自 `Move`，或者事务里的 `QueueMove` / `QueueSpatial`。

- 视野看不见它自己跟随的那个实体。
- `SetViewFollow(id, 0)` 取消跟随，视点停在当前位置。
- 换成跟随另一个实体时，视点跳到那个实体的位置。
- 实体 ID 的数值恰好等于某个玩家 ID 时，这个单位照常可见。

#### 视野操作和位置的调用时机

视野操作不进 Nest，也不排队。定义、修改、成员变更、挂接都是直接调用：参数当场校验并写进登记表，不等空间计算，可以在业务线程里调用。

视野操作不走提交门。事务里决定的视野变化（入盟、放眼、组队），由业务在**提交之后**调用。

位置不一样。位置是 DAO 驱动的事实，`QueueMove(e, at)` / `QueueSpatial(e, at, blocks)` 仍走提交门：提交确认后才移动目标，并带上跟随它的视野；回滚就不移动。

#### 调用顺序和生效时间

Interest 只有一个写者。全部写入口都只登记，按调用顺序生效。写入口包括 `Enter` / `Watch` / `Leave` / `Unwatch` / `Show` / `Hide` / `Move` / `MoveView` / `SetObserverView` / `Resubscribe`、各个视野操作、`QueueMove` / `QueueSpatial` / `QueueObservedBlocks`。

每次调用只取一把登记侧的短锁：校验参数、改登记事实、追加一条有序日志，错误当场返回。调用**不做 AOI 计算，也不等 AOI 批次**，所以可以在 Nest 快池的 handler 和提交后回调里直接调用。

日志由唯一的应用方按调用顺序执行。同步模式下应用方是 Manager Flush 的政策阶段，异步模式下是 Interest 的应用线程。因此“先调用的先生效”对全部入口成立：

- 一条已提交、还没应用的移动之后，跟着 `Leave` → `Enter`、`Hide` → `Show` 或再次 `Enter`，结果和“先应用移动、再做之后的操作”相同。
- 一条还没确认的移动，如果被同一目标之后的撤除或再次放置越过，它确认后作废（目标的代际号已经换了），不会把目标或跟随视野拖回去。

效果在下一次结算时可见。同步模式是下一次 Flush，异步模式是应用线程走到之后的那次 Flush。

政策阶段里被拒的订阅交给 `InterestConfig.OnRefusal`。它在政策阶段调用，只能记日志。被拒的 pair 按原因等待：

- 超过每 subject 订阅者上限（`ManagerConfig.MaxSubscribersPerSubject`，缺省 1024，典型场景是大联盟互见）：进入该实体的等空位队列。没有空位时，每次结算只查一次空位，不再重新提交。有观察者离开（remove 交付）后，下一次 Flush 按入队先后订阅上。只在进入队列时报告一次。
- 其他原因：进入重试表，每次结算都重新提交。

玩家看自己（self）是钉住的订阅，不受订阅者上限限制。

其他几个入口：

- `Apply()` 在调用方线程上排空日志并结算，给测试、工具和离线驱动用。它会等正在进行的一步，**不要在快池上调用**。
- `Visible` / `Seen` / `ViewVisible` / `ObservedBlocks` 是诊断读。它们同样取应用侧锁，先执行已登记的条目。

`Leave` 之后，同一次结算里又被持有的 pair 会重新提交给 Manager，客户端收到一次全量。这种情况发生在断线重连、顶号时：业务在中间关闭又重开了会话，或者注销又重新登记了目标。

#### 上限

| 配置 | 计量范围 | 缺省 | 超出时 |
| --- | --- | --- | --- |
| `MaxVisible`（`AOIConfig`） | 每个空间视野 | 0，不限 | 比当前最远目标更近的新目标挤掉最远的，更远的被忽略 |
| `MaxObserverBlocks` | 每个空间视野 | 1024 | 启动期拒绝构造（`ErrInterestBudget`） |
| `MaxViewsPerPlayer` | 每个玩家挂接的视野，含主视野和关系视野 | ApplySync 9，ApplyAsync 64；ApplySync 下显式配置超过 9 拒绝构造（`ErrInterestConfig`） | `AttachView` / `Enter` / `Watch` 返回 `ErrViewLimit`，计 `entitysync_interest_view_limit_rejected_total{reason="views_per_player"}` |
| `MaxPlayersPerView` | 每个视野挂接的玩家 | 4096 | `AttachView` 返回 `ErrViewLimit`，计 `reason="players_per_view"` |
| `MaxSpatialViews` | 一个 Interest 经 `DefineSpatialView` 定义的空间视野总数，挂没挂接都算，不含主视野 | 8192 | `DefineSpatialView` 返回 `ErrSpatialViewLimit`，计 `reason="spatial_views"`；`RemoveView` 归还名额 |
| `MaxPlayerBlocks` | 一个玩家全部空间视野合计的块数，启动期按 `worstObserverBlocks × MaxViewsPerPlayer` 核算 | `1024 × 64` | 启动期拒绝构造（`ErrInterestBudget`） |
| Manager 的 `Limits.MaxObjects` | 一个会话持有的目标 | 100；某个命名空间可以单独计，见“按命名空间分开计上限” | 超额降级，见下文 |

`MaxSpatialViews` 单独限制总数，是因为每个空间视野都是 AOI 观察者。定义了却没挂接的视野（忘了 `RemoveView` 的眼位、单位视野）照样参与每次移动的计算，而 `MaxViewsPerPlayer` 只数挂接。缺省值 8192 对应的实测是：1000 玩家各 8 个空间视野时，ApplySync 的 Flush 约占半个同步周期。视野更多的玩法（RTS，用 ApplyAsync）按自己的密度压测后再调大。

会话持有的目标超过 `Limits.MaxObjects` 时，框架**不关会话**，而是减少同步对象：

1. Manager 暂缓放不下的新对象，按 Profile 优先级、实体 ID 排序，钉住的 self 永远排在前面。然后通知 Interest。
2. Interest 收紧这名玩家空间视野的可见上限，从最远的目标开始退订，腾出的位置换成最近的暂缓对象。最终可见集是最近的 N 个。
3. 拥挤散去后，按冷却时间逐档放宽回 `MaxVisible`。冷却从 1 秒起，失败一次加倍，最多 32 秒。

降级期间 `CheckHealth` 报降级，计 `entitysync_over_limit_*` 和 `entitysync_interest_over_limit_total`。细节见 [Entity Sync 生产契约](../ENTITY_SYNC.md)的“超额降级”一节。

超额降级只是兜底。你仍然要设 `MaxVisible`，并让“各空间视野的 `MaxVisible` 之和 + 关系视野和自身可能带来的目标数”不大于 `MaxObjects`。一个玩家挂很多视野时，一并调大 `MaxObjects`。game-demo 的主视野取 64，自身、场景实体、队友另占 3（见 demo 的 `sceneReservedObjects`）。

### 选择排队事实的应用模式

`InterestConfig.ApplyMode` 由业务按游戏类型选。两种模式下，`QueueMove` / `QueueSpatial` / `QueueObservedBlocks` 都只在业务线程（Nest worker）上入队，不做 AOI 计算。区别只在于已确认的事实在哪里、什么时候应用到 AOI。

| | ApplySync（缺省） | ApplyAsync |
| --- | --- | --- |
| 在哪里应用 | Manager Flush 的政策阶段，一批接一批（每批不超过 `BatchSize`），随即结算。执行加结算不超过同步周期的一半：按最近一步、一次结算的每单位成本估计，预计下一步加结算会超出就停，每次至少前进一个单位。没有额外线程 | 每个 Interest 一个应用线程，连续分批应用；Flush 的政策阶段只结算 |
| 结果何时可见 | 提交或调用后的下一次 Flush。**重负载下积压超过预算时顺延，AOI 的变化晚一两个周期可见**。全服的同步节奏不受影响，on_change 下会立即再来一轮 | 应用线程走到之后的那次 Flush。提交后立即 Flush 不一定看得到；测试和停机用 `Manager.Drain` |
| 每玩家视野上限 | 主视野 + 8 个额外视野（`SyncApplyMaxViewsPerPlayer` = 9，关系视野也计入）。`MaxViewsPerPlayer` 显式超过它就拒绝构造，报错提示改用 ApplyAsync | 不受这条限制，`MaxViewsPerPlayer` 缺省 64 |
| 代价 | AOI 计算在 Flush 的关键路径上，视野越多 Flush 越长 | periodic 下尾延迟约多一个同步周期，截止前到达的事实要等下一周期结算；多一个常驻线程 |
| 适合 | 每玩家额外视野不超过 8：MMO、卡牌、休闲 / 放置、塔防、自走棋 | 每玩家额外视野多于 8：RTS（每个单位一个视野）、状态同步 MOBA 的阵营视野、大量召唤物 / 眼位 / 侦察单位 |

按游戏类型选：

| 游戏类型 | 每玩家视野（主视野之外） | 选 |
| --- | --- | --- |
| MMO / MMORPG | 队伍、公会、联盟关系视野，少量召唤物 | ApplySync |
| MOBA（状态同步） | 阵营视野：每个友方单位（英雄、小兵、防御塔、眼位）一个跟随它的空间视野，全部挂给阵营里的每个玩家，挂接数几十个 | ApplyAsync（以后若提供“一个视野多个视点”，阵营视野可以合成一个，再回到 ApplySync）；帧同步的 MOBA 走 [Lockstep](#6-lockstep)，不经 Interest |
| 卡牌、休闲、放置、塔防、自走棋 | 很少或没有 | ApplySync |
| SLG | 联盟关系视野 + 行军队列 / 侦察单位 | 合计不超过 8 用 ApplySync，否则 ApplyAsync |
| RTS | 每个单位一个视野 | ApplyAsync |
| 大量召唤物 / 眼位 / 侦察单位的玩法 | 十几个以上 | ApplyAsync |

MOBA 阵营共享视野的写法（见测试 `TestCampViewsShareEveryUnitsSightWithTheWholeCamp`）是每个单位一个空间视野、挂给全阵营。一个玩家的挂接数等于阵营单位数，远超 ApplySync 的 9。同一个 Interest 的空间视野总数还受 `MaxSpatialViews`（缺省 8192）约束。确定性玩法（帧同步、回放逐帧一致）不适合用心跳移动加状态同步，见 [Time 手册](10-time.md)的“逐拍移动适合谁”。

选的时候先数一个玩家同时挂接的视野，包括主视野、队伍 / 公会 / 联盟等关系视野、召唤物 / 眼位 / 单位的空间视野。加起来不超过 9，用缺省的 ApplySync，提交后的下一次 Flush 一定可见，也没有额外线程。可能超过 9，用 ApplyAsync，并按自己的密度压测。

两种模式的语义逐项相同：

- 只有提交后的事实生效。回滚或被拒的事实永远不会被看见。
- 全部入口按调用顺序生效。
- 内容和它带来的进出视野在同一帧。发布屏障在结算之后才释放。
- `Manager.Drain` 等到在途条目全部应用并结算。
- `Interest.Close` 释放全部屏障。ApplyAsync 下先停应用线程。

直接调用（`Enter` / `Move` / `SetObserverView` 等，不经提交门）和排队事实进同一条日志，由所选模式的应用方执行。视野上限同样按模式检查。

队列满时 `Queue*` 返回 `ErrInterestQueueFull`。队列上限是 `MaxQueuedFacts`（零值 65536），已应用但还没结算的事实也计入。

观测指标：

| 指标 | 看什么 |
| --- | --- |
| `entitysync_interest_fact_backlog` | 排队、应用中和已应用未结算的事实数 |
| `entitysync_interest_apply_duration` | 应用方每一步的耗时 |
| `entitysync_interest_settle_delay` | 一批事实从应用完成到被结算的等待 |
| `entitysync.interest.policy_duration` | 政策阶段的整次耗时（两种模式都计） |
| `entitysync.interest.settle_duration` | 政策阶段里结算的耗时（两种模式都计） |
| `entitysync.interest.log_backlog` | ApplySync：每次政策阶段结束时日志里剩下的条目数 |
| `entitysync.interest.budget_stop.total` | ApplySync：因预算停下、留下可执行条目的次数 |

前三个看积压和延迟，后四个看 ApplySync 的预算。`log_backlog` 持续不为 0、`budget_stop` 和 Flush 次数同阶，说明每个周期都排不完，可见性在滞后。这时考虑减少视野，或者改用 ApplyAsync。

实现见[实现篇](../impl/04-sync.md)的 Interest 视野一节。

#### 容量参考

下面的数字来自本机两进程 loopback 的压测：1000 玩家、1 万实体、20 Hz、`-mode=periodic`。P99 指改值到客户端收到的延迟。periodic 的周期等待本身最多 50 ms，所以看的是不同配置之间的差异。

| 每玩家额外视野 | ApplySync Flush 均值 | ApplyAsync Flush 均值 | P99 ApplySync | P99 ApplyAsync | P99 direct |
| --- | --- | --- | --- | --- | --- |
| 4 | 15 ms | 10 ms | 65 ms | 59 ms | 49～52 ms |
| 8 | 25～27 ms | 17 ms | 80～88 ms | 73～82 ms | 56～61 ms |
| 16 | 46～47 ms | 35 ms | 144～150 ms | 130～138 ms | 69～90 ms |

- ApplySync 在 8 个额外视野时 Flush 约占半个周期，帧数满；16 个时贴着 50 ms 周期开始丢 tick。这就是上限取主视野 + 8 的原因。16 视野的 ApplySync 数字只在放宽上限的诊断构建里测过。
- 这个夹具的改值均匀分布在周期里，ApplySync 的延迟并不比 ApplyAsync 低。它的好处是提交后下一次 Flush 一定可见，并且没有额外线程。
- 小块小视野（4000×4000、块 20、视野 30、5 万实体、每 tick 500 次移动）：+4、+8 视野两种模式 P99 都在 53～56 ms，Flush 不超过 7 ms。
- 共享关系视野：联盟 1000 人、每人可见约 1042，P99 Nest 模式 66 ms，direct 50 ms，和单视野同一量级。

### 设置视野参数，响应客户端缩放

每个空间视野有自己的 `ObserverView{LOD, Radius}`，零值是缺省视野。

- `AOIConfig.LODs` 是 LOD 层级表，下标就是层级号，每层一组距离分档，规则和 `Bands` 相同。不配时只有层级 0，分档取 `Bands`。两者不能同时配。
- 每层每档订阅哪个视图由 `InterestConfig.BandLayer(level, band)` 决定。`level` 是视野当前的层（`ObserverView.LOD`），`band` 是目标在该层分档里的档号（`0..len(该层分档)`）。所以拉远的层可以整体换一套视图，见下面的战略视图例子。不配时用 `DefaultBandProfile`，只看档，各层相同。同一个 `(level, band)` 必须总是返回同一个视图。
- 视野大小（`Radius`，也就是进入半径）的允许范围是 `[MinViewRadius, MaxLeaveRadius − 滞回量]`，从 `MinViewRadius` 起按 `ViewRadiusStep` 向下取整。离开半径 = 视野大小 + 滞回量，滞回量取缺省视野的 `LeaveRadius − EnterRadius`。零值时最小取 `EnterRadius`、最大取 `LeaveRadius`、步长 1，也就是只允许缺省视野。`EnterRadius` 必须落在量化网格上。
- 层和视野大小互相独立。块预算按 `MaxLeaveRadius` 算，`MaxVisible` 按每个空间视野算，对每一层都一样，没有“每层单独的 `MaxVisible`”。拉远的层通常配大半径，看见的目标更多：`MaxVisible` 按拉远时要看到的数量取（它同时也是近景的上限），`MaxObjects` 按“上限”一节的规则留够。单个目标的成本靠拉远视图的字段少来降低。

启动期检查：

- 单个视野的块预算（`MaxObserverBlocks`）按 `MaxLeaveRadius` 计算，超出就拒绝构造（`ErrInterestBudget`）。
- 每层的分档必须递增、为正、不超过 `MaxLeaveRadius`。
- 配了 `ViewSets` 时，`BandLayer` 对每一层每一档给出的视图，以及显式配置的 `BlockLayer`、`SelfLayer`，都要在每个实体类型的 ViewSet 里声明。缺一个就拒绝构造，报错指出层和档，例如 `spatial LOD 1 band 2 layer: ... unknown sync view`。

运行期的视野一律先归一，不会越过启动期检查过的范围。

#### 处理客户端的 AOI / LOD 请求

客户端的 AOI / LOD 请求只改玩家的主视野。接入层收到 `(lodLevel, viewRadius)` 后调用 `Interest.SetObserverView(playerID, ObserverView{LOD, Radius})`，和移动请求一样直接进政策，随后 `Apply`。

- 层级必须是配置里有的，否则返回 `ErrObserverView`。视野大小由服务端夹取并量化，防止改过的客户端拉大视野，多看单位、放大订阅和带宽。
- 量化后和当前视野相同的请求什么也不做，也不占限速。同一玩家距上次生效不足 `InterestConfig.ViewChangeInterval`（缺省 1 秒，负数拒绝构造）的请求返回 `ErrObserverViewRate`。两种拒绝都计 `entitysync_interest_view_rejected_total{reason="rate"|"lod"}`。
- 生效后完整重评。视野变大，新进入的目标订阅并下发全量；视野变小，超出离开半径的目标退订。换层级时（半径不变也一样），按新层的分档和 `BandLayer(新层, 档)` 重新给出整个可见集：视图变了的目标重发新视图的全量，没变的不出帧。
- 同一个目标还被别的视野看见时，照常按“同步层级”一节的规则合并：包含关系取数据多的，不包含取并集。
- 返回值是此后生效的视野，被拒时是当前视野。接入层把它回给客户端。

业务的空间视野用 `SetSpatialView` 换层，规则相同。

#### 例子：拉远时换成战略视图

层 0 是近景，按距离分近、远两档。层 1 是拉远，半径放大，只要位置、阵营、图标。

```go
var unitViews, _ = dataengine.NewSyncViewSet(db.UnitDaoSyncFields(),
	entity.NamedSyncView{Profile: entity.SyncProfile{}, Fields: []string{"*"}}, // 经 self 看自己（SelfLayer 缺省）
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "near"}, Fields: []string{"Name", "PosX", "PosY", "HP", "Faction", "Icon"}},
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "far", LOD: 1}, Fields: []string{"Name", "PosX", "PosY", "Faction", "Icon"}, Priority: 1},
	entity.NamedSyncView{Profile: entity.SyncProfile{Key: "strategic", LOD: 2}, Fields: []string{"PosX", "PosY", "Faction", "Icon"}, Priority: 2},
)

interest, err := policy.NewInterest(policy.InterestConfig{
	Manager: manager,
	AOI: policy.AOIConfig{
		Bounds: worldBounds, BlockSize: 256, EnterRadius: 200, LeaveRadius: 240,
		MaxLeaveRadius: 1240, ViewRadiusStep: 200, // 拉远时客户端请求 Radius 1000
		LODs:           [][]int64{{80}, {}},      // 层 0：80 以内近景、外面远景；层 1：一档
		MaxVisible:     96,                       // 按拉远时要看到的数量取，近景也受它限
	},
	BandLayer: func(level, band int) entity.SyncProfile {
		switch {
		case level == 1:
			return entity.SyncProfile{Key: "strategic", LOD: 2} // 拉远：每一档都是战略视图
		case band == 0:
			return entity.SyncProfile{Key: "near"}
		}
		return entity.SyncProfile{Key: "far", LOD: 1}
	},
	ViewSets: map[string]*entity.SyncViewSet{"unit": unitViews}, // 每层每档的视图都要在这里声明
})

// 客户端拉远 / 拉近（两次请求之间受 ViewChangeInterval 限速）：
_, err = interest.SetObserverView(playerID, policy.ObserverView{LOD: 1, Radius: 1000})
_, err = interest.SetObserverView(playerID, policy.ObserverView{})
```

拉远后，最近一圈的目标也换成 `strategic`；拉回层 0 后恢复 `near` / `far`。块预算在启动期按最大的离开半径（`MaxLeaveRadius`）核算，`MaxVisible` 对任何层、任何半径都封顶，拉远不会越过它们。对应的测试在 [view_test.go](../../../framework/sync/entitysync/policy/view_test.go)：`TestZoomingOutSwapsTheWholeView`、`TestZoomedOutViewMergesWithOtherSources`、`TestUndeclaredLevelViewIsRefusedAtConstruction`。

#### game-demo 和 SLG 夹具的接法

game-demo 的链路是：`scene_view` 请求（消息 10025，`SceneViewRequest{LodLevel, ViewRadius}`）→ `HandleSceneView` → `Scene.SetView` → `SetObserverView` + `Apply`。错误码如下：

| 情况 | 错误码 |
| --- | --- |
| 未配置的层级 | `scene_view_lod`（100022） |
| 请求过于频繁 | `scene_view_rate`（100023） |
| 玩家不在场景 | `scene_position`（100013） |

demo 的队伍是每队一个关系视野（`Scene.SetTeam`）。

SLG 夹具（`scripts/testdata/slg/alliance`）里，联盟是一个共享关系视野，成员是联盟共有的据点；侦察是玩家私有的关系视野。两者各自持有同一个据点，最后一个释放时才退订。

## 3. periodic 与 on_change

Entity Sync 有两种发送节奏，它们共用订阅、版本和线协议。

**periodic** 每隔 Interval 检查一次，把这段时间里的变化合并发送。

**on_change** 在正式 handler 的提交边界汇总变化。setter 只标脏。handler 持 Guard 时冻结需要发送的视图，解锁并满足持久确认后再唤醒发送循环。多次唤醒可以合并成一次，所以待处理集合（pending）才是事实来源，不要依赖每次通知都恰好被收到。

配置了 DurableWatermark 时，冻结状态的 CommitLSN 超出水位就先不发。

客户端看到变化的时刻晚于 MarkDirty：中间隔着 handler 提交、持久确认和下一次 Flush。on_change 也不是每调一次 setter 就发一个包。

同一个服务里，不同实体类型可以用不同的同步节奏。game-demo 就是这样配的：Player 和 Monster 一变化就同步，TerrainChunk 每 1 秒合并一次脏增量。配置写法、首次全量不等周期的例外、接线要求，见 [Entity Sync 生产契约](../ENTITY_SYNC.md) 的“按实体类型设置同步节奏”一节。

### 设置合批窗口

想把短时间内多次已提交的更新集中处理，可以设置合批窗口：

```yaml
sync:
  entity:
    mode: on_change
    interval: 50ms
    on_change_batch_window: 5ms
```

代码里对应 `entitysync.ManagerConfig.OnChangeBatchWindow`。

窗口从发送循环收到第一次唤醒时开始计时，之后的通知不会延长它。缺省是 0，收到唤醒立即处理。周期检查到点时会提前 Flush，所以持续写入也不会一直等下去。

窗口只决定发送循环什么时候处理。端到端延迟还包括 Flush 执行、队列、提交确认、网络和重试。上面的 5ms 只是一个示例取值。

配置规则：

| 情况 | 结果 |
| --- | --- |
| 窗口为负值 | 拒绝启动 |
| periodic 模式配了非零窗口 | 拒绝启动 |
| 配置文件显式写 `on_change_batch_window: 0` | 覆盖代码里的非零窗口，关闭合批 |
| `EntitySyncSetup.Configure` 里修改 | 它最后执行，拥有最终覆盖权 |

启动日志会打印实际生效的窗口。

窗口对其他操作的影响：

- 手动 `Flush`、`Drain`，以及 `Stop` 里的最后一次 Flush，都不等窗口。
- 周期 Interval 仍然是兜底，也仍是原来的快照预算窗口。合批窗口不会提高冷创建额度。
- 窗口只改变发送循环的时机。handler 的捕获次数、提交水位和可靠增量规则都不变。
- 冻结数据可能保留得更久。请按实际内容测量峰值内存和延迟。
- 单独执行 Flush 不会取消循环里已经安排的计时器，之后可能多一次空 Flush。

## 4. 背压与恢复

状态全量、增量和 remove 都走可靠有序通道。

Push 返回 nil 只表示传输层接纳了这一帧。返回 ErrRetryLater 时，状态保持为脏，等下一轮重试。

### 出站队列和慢客户端

两种玩家接入方式的出站都是有界异步的：

- 嵌入 TCP 时，`PushSync*` / `PushLockstep*` 只把数据放进该连接的出站队列。
- 独立 Gate 时，数据走 Game 的有序出站口。

读得太慢的客户端会被关闭。它不会拖住同一次 Flush / Tick 里排在它后面的会话。

出站驻留预算按整个进程计算，独立 Gate 下的 Game Ingress 和嵌入 TCP 各有一份。预算耗尽时推送会被拒，但连接不关。Sync 下一轮会从被拒的会话开始，重试没交付的内容。细节见 [GATEWAY](../GATEWAY.md) 的“嵌入 TCP 的出站”一节。

### 编码失败时断开玩家

Manager 编码失败时会关掉玩家的同步会话，例如持有对象超过 `MaxObjects`，或单个实体超过帧上限。这时没有连接拒收任何东西，框架同样会断开该玩家（`selfsync.DisconnectLostPlayer`），并计 `player.sync.session_lost_disconnect.total{reason}`。客户端重连后从全量开始。

### 基线和会话

遇到基线缺口、epoch 切换或未知对象，客户端必须请求或等待全量恢复，不能在错误的基线上继续应用 delta。

会话被替换后，旧的异步回调必须按代际核对，丢弃过期的那些。

### 排查停机排空（Drain）卡住

`Manager.Drain(ctx)` 循环执行 Flush，直到没有待处理条目。被预算或水位暂缓的条目等下一个周期再试。传输失败时直接返回错误。

有些条目会被永久暂缓或拒绝：持久水位不再前进、提交确认一直不到、政策事实一直应用不了。这时 Drain 会一直等到 ctx 结束，不会放弃这些条目。

ctx 结束时，Drain 返回 `*entitysync.DrainStalledError`：

- `errors.Is(err, context.DeadlineExceeded)` 和 `errors.Is(err, context.Canceled)` 照常成立。用 `errors.As` 取出错误看条目。
- 同时计 `entitysync_drain_timeout_total`，并把剩余条目数写入 `entitysync_drain_remaining_entries`。成功排空时这个值写 0。

`DrainStalledError` 的字段：

| 字段 | 含义 |
| --- | --- |
| `Stalls` | 卡住的条目，最多 `DrainStallLimit`（8）项 |
| `Total` | 全部未排空的条目数 |
| `Elapsed` | Drain 已经运行的时长 |
| `Cause` | 原因，即 ctx 错误或带着 ctx 错误的 Flush 错误 |

每一项 `DrainStall` 记录来源（`Source`）、subject 与会话、最后一次暂缓或拒绝的原因（`Reason`）、补充说明（`Detail`）、已连续等待的时长（`Waited`）和最后一次错误（`Err`）。

| `Source` | 含义 |
| --- | --- |
| `subject` | 待捕获的 subject |
| `snapshot` | 等冷创建预算的快照 |
| `session` | 欠接收端一个空 Full 的会话，`Reason` 为 `empty_full` |
| `policy` / `interest` | 政策阶段的待处理事实 |

常见的 `Reason` 有 `commit_pending`、`durability_wait`、`prepare_failed`、`snapshot_budget`、`subscribe_refused`、`subscriber_room`、`policy_pending` 等。

自定义政策用 `Manager.RegisterPolicy(entitysync.PolicyHooks{Apply, Pending, Stalls})` 登记。`Stalls` 可以不提供，这时超时错误只报告“该政策仍有待处理事实”。

Interest 政策下，哪些条目会阻挡 Drain：

- 被拒的订阅连续被拒 10 次后就不再阻挡 Drain，并计 `entitysync_interest_retry_stalled_total`。所以出现在列表里的 `subscribe_refused` 都还没到这个上限。
- 超过订阅者上限、在等空位的 pair，只有在该实体有空位，或同一会话能复用其他来源的槽时才阻挡 Drain（`subscriber_room`）。它会在下一次政策阶段重试。
- 两种条件都不满足时不阻挡。它在等外部事件，和超额暂缓的处理一样。

## 5. 服务间总线与流

### 主题前缀与流名

| 配置键 | 缺省 | 说明 |
| --- | --- | --- |
| `syncbus.prefix` | `roost.sync` | 主题前缀，与驱动缺省、生成的配置一致 |
| `syncbus.stream` | 由前缀推出 | JetStream 流名。显式写了就用它 |

没写 `syncbus.stream` 时，流名由前缀推出：`roost.sync` 得到 `ROOST_SYNC`，`zz.sync` 得到 `ZZ_SYNC`。共用一个 NATS 的不同前缀各有各的流。

没有按旧前缀映射的特例。要沿用已有的流和上面的 durable 游标，只能显式写 `syncbus.stream`。新流与已有流的 subjects 重叠时，启动会明确失败，不会悄悄换流。

### 投递语义

JetStream SyncBus 默认最多投递 5 次。超过次数就不再重投，消息可能丢失。

topic 创建或退役期间，冲突的订阅会被拒绝。旧 consumer 和在途回调排空后才能重新订阅。

没有 handler 准入时不 ACK。业务错误和坏信封按各自的规则结算。

流容量、保留期限和投递次数上限都可能终止投递。终止后的恢复靠快照或业务对账。

### 处理 SyncBus 丢消息

SyncBus 默认当作**可丢广播**来用：

- 普通 NATS 驱动最多投递一次。
- JetStream 驱动在 MaxDeliver、MaxAge、MaxBytes 之内补投，超出就终止。终止只计数（`nats.jetstream.terminal.total{reason="max_deliver"}`，见[指标清单](../OBSERVABILITY.md)）并记日志，框架不会自动修复订阅方。

丢了也无妨、或者下一条会覆盖的数据，可以直接用 SyncBus，例如在线提示、可以重算的缓存失效通知。

**需要最终一致的状态，业务必须自己做“丢失检测 → 拉快照对账”的闭环。** 只测重试成功是不够的。框架内部也按这个规则用 SyncBus：Remote 快照推送拿不到可确认的订阅时，退化为按需读取；`PatchSyncer` 只承载瞬时补丁，不保存状态。

完整的可运行示例是 [syncbus/example_test.go](../../../framework/sync/syncbus/example_test.go) 里的 `Example_reconcileAfterLoss`，会随 `go test ./framework/sync/syncbus` 执行并核对输出。写法分四步：

1. **每个 key 用连续序号做版本。** 权威方每改一次这个 key，`SyncMsg.Version` 加 1。增量和快照共用这一个序列。`MessageID` 是投递身份，不能拿来判断丢失。
2. **检测序号缺口。** 订阅方为每个 key 记一个 `applied`，表示已经整体正确的版本。`Version <= applied` 是旧消息或重投，丢弃。`Version == applied+1` 才应用增量。`Version > applied+1` 是缺口，停止应用这个 key 的增量，改去拉快照。
3. **周期对账，发现末尾丢失。** 缺口只有在后面还有消息时才看得见。最后一条丢了，或者订阅方停机期间消息超出了保留期，都要靠周期对账发现。对账时机包括：定时、启动或重新订阅之后、收到投递终止告警之后。对账时向权威方取各 key 的版本摘要，本地落后的逐个拉快照。
4. **拉快照整体替换。** 快照来自权威方，可以是 RPC、权威存储或 Remote 快照读，由业务决定。用快照整体替换这个 key，并把 `applied` 设为快照版本。快照版本可能已经超过触发它的那条消息，之后到达的旧增量会按第 2 步丢弃。拉取失败时保持旧版本，等下一次触发，不能把“没拉到”当成已经一致。

```go
// 订阅回调的核心判断（完整代码见 example_test.go）。
switch current := r.applied[msg.Key]; {
case msg.Version <= current:
    return nil // 旧消息或重投
case msg.Version > current+1:
    return r.resync(ctx, msg.Key) // 序号缺口：拉快照整体替换
}
r.values[msg.Key] += delta.Add
r.applied[msg.Key] = msg.Version
```

如果每条消息携带的是整体状态而不是增量，缺口不会导致算错。这时只需要“版本更大才覆盖”，再加上第 3 步的周期对账。

对账周期、版本摘要的分页与限流、权威方的快照负载，都由业务按数据量决定。

### syncstream 与 journal

syncstream 接收端的分片碎片有 TTL（`AssemblyTTL`），但过期项只在新的多片输入到来时才清扫，没有独立的定时器。

FileJournal 被直接并发 Append 时可以合批。但单个 History.Record 的写锁是串行的，不能因此认为每条业务记录的 fsync 次数会减少。

关闭时，订阅停止、回调排空和 journal 生命周期要一起收尾。

## 6. Lockstep

Lockstep 按帧汇集玩家输入再广播，各端用同样的输入推进同一场模拟。框架负责输入、帧、追帧和校验，游戏模拟由业务自己写。

客户端的 Command 有三种：Input、Hash、Catchup。Match 按当前 session 映射席位，不信任客户端自报的 seat。Match 汇集输入，广播 C7 帧，也提供历史追帧。

历史和 hash 报告默认按保留窗口滚动裁剪，见下一节。落后的会话按 `MatchConfig.Recovery` 追帧或收全量快照，见[落后的会话怎样回来](#落后的会话怎样回来追帧快照或自动)。

输入校验、hash 判定、重连恢复和游戏模拟是分开的四件事。两人对局 hash 不一致时判定结果是 NoMajority，这只说明没有多数，框架判断不出谁作弊。

### 设置历史保留窗口

`MatchConfig.HistoryRetainFrames` 决定保留多少帧，含最新帧。默认开启自动裁剪：

| 配置 | 行为 |
| --- | --- |
| 0（默认） | `DefaultHistoryRetainFrames` = 3600 帧：60Hz 下 60 秒、30Hz 下 120 秒。以 10 席、每帧每席 8 字节估算约 1.5MB / 局，与对局长度无关 |
| 正数 | 自定义窗口，按“允许断线秒数 × 逻辑帧率”换算。必须不小于 `MinHistoryRetainFrames`（= `ReplayHorizon` = 64），否则 `NewMatch` 返回 `ErrMatchConfigInvalid`。落后 64 帧以内的客户端在 Sequencer 看来仍在局内，它的追帧必须能服务；这个下限也覆盖一整页追帧和最大冗余深度 |
| `lockstep.RetainFullHistory`（-1） | 关闭自动裁剪：历史和 hash 报告随对局长度增长，宿主自己调用 `TrimHistory` / `TrimHashReports`。只在需要整局回放、又不另行持久化时这样配 |

裁剪在每次 `Tick` 末尾执行。先发本次的追帧页，页面在发出前已编码成独立字节；再裁掉窗口之前的帧。hash 报告按 64 帧步长跟随同一窗口裁剪，所以报告表最多比窗口多一个步长。

宿主仍可调用 `TrimHistory` / `TrimHashReports` 裁得更多，例如 hash 判定窗口比断线窗口短的时候。裁掉的帧找不回来。

`History.ReadRange` 和 `Replay` 返回只读视图，只在下一次 Append 或裁剪之前有效。要长期保存回放，自己复制并持久化。

### 落后的会话怎样回来：追帧、快照或自动

客户端发现缺帧、冗余又补不上时，只发一种请求：`OpCatchup(from)`。走追帧还是走全量快照，由服务端按 `MatchConfig.Recovery` 判定。客户端从收到的第一条下行消息得知结果：C7 历史页、CA 快照分块，或 C9 失败通知。

| `Recovery` | 行为 |
| --- | --- |
| 零值 `RecoveryUnset` | 没配 `Snapshots.Provider` 时等于 `RecoveryCatchup`；配了时等于 `RecoveryAuto` |
| `RecoveryCatchup` | 只追帧。起点早于保留窗口即失败，客户端终止（见[越界的处理](#越界的处理按恢复方式区分)） |
| `RecoveryAuto` | 缺的帧都还在窗口内、且缺口不超过 `Snapshots.AutoCatchupMaxFrames` 时追帧；越界或超阈值发快照 |
| `RecoverySnapshot` | 每个恢复请求都先发快照，再从快照帧之后追帧 |

#### 判定规则

记号：`start` 是仍保留的最早帧；缺口 = 最新帧 + 1 − `from`；`from` 为 0 按 1 处理。请求到达时这样判定：

| 模式 | 窗口内，阈值为 0 或缺口不超过阈值 | 窗口内，缺口超过阈值 | 起点已被裁掉 |
| --- | --- | --- | --- |
| catchup | 追帧 | 追帧（catchup 不看阈值） | 失败通知 |
| auto | 追帧 | 快照；取不到快照时回退追帧，不通知客户端 | 快照 |
| snapshot | 快照 | 快照 | 快照 |

请求之后的几种情况：

- 追帧途中游标被窗口越过：catchup 发失败通知；auto / snapshot 转入取快照，不通知客户端。
- 恢复中的会话再发 `OpCatchup`：起点不早于游标，视为客户端重试，照原样继续。snapshot 模式也不会为重试重发快照。快照在取或在传时，任何请求都是空操作。只有更早的起点才重新判定。
- 旁观者和座位用同一套判定。

宿主可以调 `Match.StartSnapshot(player)` / `SpectatorSnapshot(session)`，不论模式都走快照。例如 `OnDesync` 判出离群者后，用服务器参考状态把它拉回；要不要这样处置离群者由业务决定。没配 Provider 时这两个方法返回 `ErrSnapshotNotConfigured`。

客户端没有“请求快照”的上行命令。让客户端能强制快照，等于给恶意客户端一个廉价的放大手段。

#### 快照配置

配置写在 `MatchConfig.Snapshots`，`NewMatch` 时校验一次，违反返回 `ErrMatchConfigInvalid`。snapshot / auto 模式还要求配置了 `Reliable`。

| 字段 | 缺省 | 说明 |
| --- | --- | --- |
| `Provider` | — | 业务快照来源；nil 时其余字段不生效 |
| `AutoCatchupMaxFrames` | 0 | auto 的缺口阈值。0 只按窗口判断，窗口内与 catchup 行为相同。模拟重的游戏按“客户端愿意花在重算上的秒数 × 逻辑帧率”配，例如 60Hz、最多重算 10 秒取 600 |
| `MaxBytes` | 4 MiB（`DefaultMaxSnapshotBytes`） | 快照上限，不能超过硬上限 64 MiB（`MaxSnapshotBytes`）。超过是确定失败，不重试 |
| `ChunkBytes` | 16 KiB | 一个分块的数据字节。加上分块头（`MaxSnapshotChunkHeaderBytes`）不能超过可靠通道声明的单条上限（`nettransport.ReliablePayloadLimiter`，TCPSender、KCP、QUIC、`gate.Transport` 都实现） |
| `BytesPerTick` | 64 KiB | 用于发送随链路放慢的可靠通道，即实现 `nettransport.ReliablePacer` 且返回 true 的通道：`TCPSender`、KCP、QUIC。表示每会话每 Tick 最多发起的快照字节。这是上限，真实速度由链路决定 |
| `UnpacedBytesPerTick` | 16 KiB | 用于只做准入的可靠通道，即独立 Gate 的 `gate.Transport`。表示每会话每 Tick 的快照字节，它就是发送速率，见[经独立 Gate 追帧和传快照](#经独立-gate-追帧和传快照) |
| `FetchTimeout` | 2s | 限一次 Provider 调用 |
| `PinFrames` | = `HistoryRetainFrames` | 恢复期间历史最多比窗口多留的帧数，最坏情况下历史是两倍窗口 |

每批分块至少发一块，所以每 Tick 实际发起的字节是预算向上取整到整块。缺省值下两者都是 16 KiB 的整数倍。把预算调到小于 `ChunkBytes` 时，要同时调小 `ChunkBytes`，否则速率不会低于“一块 / Tick”。

#### 编写快照来源

接口是 `SnapshotProvider.Snapshot(ctx, SnapshotRequest) (Snapshot, error)`。普通函数可以用 `SnapshotProviderFunc` 适配。

返回值的要求：

- `Snapshot.Frame` 必须落在 `[MinFrame, MaxFrame]`。`MinFrame` = 发起时仍保留的最早帧 − 1。`MaxFrame` = 已切出的最新帧；配了已提交门时不超过已提交帧，见下文。
- `Frame` 的含义是“依次应用帧 1..Frame 之后的状态”，0 表示开局初始状态。
- `Data` 不能为空，交出后不能再修改。多个恢复中的会话共享同一份，框架不复制。
- `StateHash` / `HasStateHash` 是 `Frame` 处的业务状态 hash，算法与关键帧 `ReportHash` 相同。推荐必填：客户端恢复后核对它，这是“这份快照在客户端上能用”的唯一端到端证据。客户端用默认输入链 hash（`robot.FrameHasher`、C# `LockstepInputHasher`）时，它必须就是 `Frame` 处的输入链值。
- 此刻没有合适的快照时返回 `ErrSnapshotUnavailable`。

调用线程：

- Match 在自己起的 goroutine 上调用 Provider。这个 goroutine 不是调用 `Tick` 的协程，也不是 Nest worker。`Tick` 只非阻塞地收结果，从不等 Provider。
- 实现可以阻塞，但必须响应 ctx（`FetchTimeout`）。不响应时，Match 到期按超时计失败，不再等它，下一 Tick 可能再发起一次。“同一局至多一次在途”只对响应 ctx 的实现成立。
- 实现必须并发安全，不能直接读房间 owner 独占的模拟状态。
- Provider 里的 panic 会被 recover，按取快照失败处理并记 ERROR 日志。

推荐用检查点的写法：房间 owner 每切一帧照常推进服务器参考模拟，每 K 帧把参考状态编码成不可变的 `Snapshot`，经 `atomic.Pointer` 发布。Provider 只读最新发布的一份，不在请求范围内就返回 `ErrSnapshotUnavailable`。

完整可运行的样例是 [example_snapshot_test.go](../../../framework/sync/lockstep/example_snapshot_test.go) 的 `Example_snapshotRecovery`，随 `go test ./...` 运行并核对输出。样例里的检查点缓存是业务代码，框架不导出。

另一种写法是 Provider 把请求投进 owner 的邮箱，在 ctx 内等回复。owner 的 `Tick` 从不等 Provider，所以不会互等。业务形态的样例是 MOBA 夹具的 `ArenaCheckpoints`，见 [MOBA 手册](../MOBA-INTEGRATION.md)的“重连、宿主代际与交接”一节。

窗口下限：配了快照后，窗口不再决定“断线多久还能回来”，但仍要覆盖 `max(AutoCatchupMaxFrames, K + 取快照延迟对应的帧数 + 余量)`。窗口短于检查点间隔时，最新检查点可能已早于 `MinFrame`，取快照会一直返回 `ErrSnapshotUnavailable`。K 由业务决定，所以 `NewMatch` 不检查这一项。缺省窗口仍是 3600 帧，不会因为配了快照而缩短。

#### 配置已提交门

`MatchConfig.CommittedFrame func() FrameID` 给“先切帧、后提交、提交后才广播”的宿主用。这类宿主暂存实时广播，权威提交成功后才发。追帧页和快照分块却由 Match 的后台 goroutine 直接经可靠通道发出，`Tick` 刚切出的帧在提交前就已在历史里。没有这道门，这些帧会被提前发出去。

配置后：

- 追帧页只覆盖 `<= min(最新帧, CommittedFrame())` 的帧。游标已越过它的会话，本 Tick 不发页，保留恢复状态。
- 取快照的 `MaxFrame` 取同一个值。
- 空闲的恢复会话一旦落进本 Tick 冗余包的覆盖范围，就切回实时。之后它收的是宿主提交后才发的广播。
- 回调在调用 `Tick` 的协程上调用，只在有恢复中的会话时调用，不能阻塞。
- 宿主的提交落后切帧超过 `RedundancyDepth - 1` 帧时，恢复中的会话会一直经可靠通道逐页跟随，不切回实时。
- 检查点也只能在提交成功后发布。

nil（缺省）表示切出即提交。样例是 MOBA 夹具的 `RecoverRoomWithSnapshots`，见 [MOBA 手册](../MOBA-INTEGRATION.md)的“重连、宿主代际与交接”一节。

#### 下发、续帧与钉住

取快照：

- 一局同一时刻至多一次取快照在途，同时等快照的会话共用这一次的结果。
- 每 Tick 至多发起一次。
- 没有会话再等时，取消在途的取快照。

下发：

- 快照以 `CA 01` 分块经可靠通道下发，与 C7 / C9 同一路由。首块带帧号、总长、可选的状态 hash 和 SHA-256 摘要。
- 每会话同一时刻一批在途，一批发到本 Tick 的字节预算为止，整批受 `CatchupSendTimeout` 约束。
- 游标只前进到已确认写出处。发送失败计一次，下一 Tick 从已确认偏移重发，客户端丢弃重复的分块。
- 传完后，从快照帧 +1 起发普通 C7 历史页，追到头再接回实时广播。
- 恢复期间会话不收实时广播。实时广播在 `Tick` 里先于恢复发出，一个慢会话只拖慢它自己的恢复。

钉住：恢复期间历史按会话钉住，不被自动裁剪。

- 等快照时，钉住进入快照阶段时的窗口起点。
- 拿到快照后，钉快照帧 +1。
- 续帧时钉游标。
- 回到实时即释放。

钉住最多比窗口多留 `PinFrames` 帧。超过的会话放弃恢复，收到 `recovery_expired`。所以一次快照恢复（取快照 + 传输 + 续帧）要在约 `PinFrames / 逻辑帧率` 秒内完成；缺省 3600 帧，30Hz 下约 120 秒。宿主手动调用 `TrimHistory` 不受钉住约束。

失败计数与追帧共用 `CatchupMaxFailures`，缺省 8。取快照失败、分块发送失败、续帧页发送失败都计入，有进展即清零。

#### 失败与客户端表现

失败通知是 C9 v2：`C9 02 reason from start`。

| 情况 | 服务端 | 客户端 |
| --- | --- | --- |
| catchup 模式越界 | 请求时返回 `*CatchupUnservableError`，通知 reason 1 `history_trimmed`（见[越界的处理](#越界的处理按恢复方式区分)） | 终止本场 |
| 取快照连续失败达到 `CatchupMaxFailures`（`ErrSnapshotUnavailable`、其他错误、超时、panic、帧号越界或空数据 `ErrSnapshotInvalid`） | `Tick` 错误，通知 reason 2 `snapshot_unavailable` | 终止本场 |
| 快照超过 `MaxBytes` | 确定失败、不重试：`Tick` 错误带 `ErrSnapshotTooLarge`，立即通知 reason 3 `snapshot_too_large` | 终止本场 |
| 钉住超过 `PinFrames` | `Tick` 错误，通知 reason 4 `recovery_expired` | 终止本场 |
| 分块或续帧页连续发送失败达到 `CatchupMaxFailures` | 放弃这次恢复，不发通知（链路本来就坏了），会话回到实时广播 | 缺口仍在，按重试规则再请求；服务端重新判定，快照换新的传输编号从头发 |
| 会话被 Detach（断线、换连接） | 恢复状态随会话清掉，计 `failed{detached}`，每会话一次 | 重连后再请求，快照从头重传，不续传 |

所有失败原因下 `errors.Is(err, lockstep.ErrCatchupUnservable)` 都成立，用 `*CatchupUnservableError.Reason` 区分原因。客户端“终止、交业务处理”的判断点不变。

#### 在客户端恢复快照

Go：

- `FrameAssembler.Receive(packet)` 是支持快照的主入口。它处理 C7 / C9 / CA，返回 `Delivery{Frames, Snapshot}`。
- 拿到 `Snapshot` 时，快照已重组，SHA-256 已核对，`Data` 是调用方独占的副本。业务恢复状态并核对状态 hash，再调 `ResumeAfterSnapshot(snapshot.Frame)`。之后下一帧期待 `Frame + 1`，乱序缓冲整个清空：里面都是恢复前的实时帧，服务端之后会重发。
- 调 `ResumeAfterSnapshot` 之前再投包，返回 `ErrSnapshotNotApplied`。
- 传输进行中（`SnapshotInProgress()` 为真）收到的 C7 帧会被丢弃。
- `Ingest` 只服务只会追帧的调用方，遇到快照分块返回 `ErrSnapshotUnsupported`。
- 客户端愿意接受的快照上限用 `NewFrameAssemblerLimits(maxBuffer, maxSnapshotBytes)` 设，缺省 4 MiB。首块声明的总长超过它即判为坏包，不分配内存。

`robot.LockstepBot`：

- `LockstepBotConfig.Restore` 用快照替换模拟状态，返回恢复后的状态 hash，算法与 `Hash` 相同。bot 核对后从快照帧 +1 续帧，并以它重置输入链。
- `MaxSnapshotBytes` 是 bot 的快照上限。
- `ReportSnapshotMismatch`（缺省 false）为 true 时，状态 hash 不符的 bot 在终止前发一次 `ReportHash(快照帧, 算出的 hash)` 留证。
- `Stats().SnapshotsRestored` 计成功恢复的次数。
- 没设 `Simulate` / `Hash` 的纯线协议 bot，不设 `Restore` 也能用快照的 `StateHash` 续输入链。其余 bot 没设 `Restore` 时，收到快照即终止。

C#：`LockstepClient(..., restore, maxSnapshotBytes)`，`restore` 在调用方（引擎主线程）同步执行。见 [client README](../../../client/README.md) 的“快照恢复”一节。

校验失败一律终止，不自动重试：

| 情况 | Go | C# |
| --- | --- | --- |
| 坏分块 | `ErrFrameCorrupt` | `InvalidDataException` |
| 摘要不符 | `ErrSnapshotCorrupt` | `LockstepSnapshotCorruptException` |
| 状态 hash 不符 | `*SnapshotMismatchError`（`errors.Is ErrSnapshotMismatch`） | `LockstepSnapshotMismatchException` |
| 没有恢复手段 | `ErrSnapshotUnsupported` | `LockstepSnapshotUnsupportedException` |

恢复回调出错同样终止。同一份快照重来，结果也相同。hash 不符说明客户端的版本、规则或确定性与服务器参考不一致，由业务提示更新或踢出。

重连就是新实例。C# `LockstepClient` 绑定一个 `TcpSession`，重新登录后要新建，组装器从第 1 帧开始；Go 新建的 `FrameAssembler` 也一样。缺的帧仍在窗口内时（auto 缺省阈值 0），服务端从第 1 帧追帧，业务要先把模拟状态重置到开局。只有越界才走快照。

#### 正常运行时下载检查点

`StartSnapshot` 是强制恢复：该玩家暂停实时帧，装入完整快照，再追到当前帧。不能为了下载一份检查点、保存录像基线或预取状态就调用它，否则下载多久，模拟就暂停多久。

这类不需要替换当前模拟的请求使用 `StartSnapshotDownload(player)`，旁观者用 `SpectatorSnapshotDownload(session)`。配置 `SnapshotConfig.DownloadSender`，让 CA 分块/C9 失败通知走**与实时/恢复不同的消息号**（两边都是 `TCPSender` 时 `NewMatch` 核对，同号拒绝）；连接仍可复用原 Gate TCP 或 Dual Session。发送器必须实现 `ReliablePacer` 并返回 true，沿用 `BytesPerTick`、分块大小、大小上限、失败次数和发送期限。默认不开启；只准入的独立 Gate transport 不能冒充有链路背压的下载发送器。

```go
// 同一 Runtime、同一 Session，不同消息号；resolve 须并发安全。
downloadSender, err := lockstep.NewTCPSender(downloadMessageID, 0, resolve,
    runtime.PushLockstepSession, runtime.PushLockstepSessionWritten, runtime.FlushLockstepSessionWritten)
if err != nil {
    return err
}
config.Snapshots.DownloadSender = downloadSender
// 构建 Match 后，在 Match 的单所有者调度中调用：
err = match.StartSnapshotDownload(playerID)
```

此入口只导出已校验的完整检查点，不钉住恢复历史，不在完成后回退游标或发送追帧页。实时帧、普通回复照常发送；每会话至多一个下载或恢复。返回 nil 代表接受，重复下载/已有恢复返回 `ErrSnapshotDownloadBusy`。`SnapshotDownloading` 只反映服务端发送生命周期，不代表客户端已经收齐。真正的 `StartCatchup` / `StartSnapshot` 优先取消后台下载；已写出的分块不能撤回，客户端须给独立下载设置接收期限。

Go 客户端把下载路由交给独立的 `SnapshotReceiver`，不要交给正在运行的 `FrameAssembler`：

```go
// 每条会话一个下载消费者，与实时帧消费者分开；串行调用 handleDownload。
receiver := lockstep.NewSnapshotReceiver(4 << 20)
handleDownload := func(payload []byte) error {
    if lockstep.IsCatchupNotice(payload) {
        notice, err := lockstep.DecodeCatchupUnservable(payload)
        if err != nil {
            return err
        }
        return notice
    }
    image, err := receiver.Accept(payload)
    if err != nil {
        return err
    }
    if image != nil {
        onCheckpointDownloaded(image) // 完整检查点已通过 SHA-256 校验；交给缓存，不安装到当前模拟。
    }
    return nil
}
// 路由层将 handleDownload 的错误交给下载失败回调，实时帧仍由原消费者处理。
```

C# 与 native 可各用第二个 `LockstepAssembler` / `lockstep_assembler` 消费下载消息，在完整结果交出后只重置**下载实例**的 pending 状态；不能把下载路由传给正在驱动游戏的 `LockstepClient`，也不触发它的 restore 回调。CA 线格式没有变化，下载/恢复的语义由明确的消息路由区分。

这不是后台无缝替换正在运行的状态：如果要把旧帧检查点安装到当前模拟，还需要业务在影子状态中重放到当前帧后原子切换，不能直接拿旧快照覆盖新状态。缺基线、已失步的客户端仍必须走恢复；它没有可靠状态可继续模拟。Dual 的 Written 路径与实时消息已分成独立有序通道；同通道重传、共享带宽和纯 TCP 的物理队头阻塞仍在。恢复中的客户端应等待基线和追帧完成后再允许局内操作，不能把输入 ACK 当成恢复完成。实测延迟见[弱网报告](../../performance/GATE-DUAL-WEAKNET.md)。

#### 观测快照恢复

指标有 `lockstep.snapshot.total{reason}`、`lockstep.snapshot.bytes.total{transfer}`、`lockstep.snapshot.failed.total{reason,transfer}`。transfer 区分强制恢复（`recovery`）和后台下载（`download`），恢复失败的告警只看 `recovery`。口径见 [OBSERVABILITY](../OBSERVABILITY.md)。

恢复进行中（等快照、传快照、快照之后续帧）的会话被 Detach，计 `failed{reason="detached"}`。独立 Gate 下“断开—重连—从头重传”的循环，表现为 `failed{detached}` 与 `snapshot.total{out_of_window}` 同步增长。这两个指标都不分会话。

### 按帧率和断线时长核对窗口与预算

下面两张表由缺省值和上文公式推算，用来在接入时核对配置。标了“实测”的格有实际测量。

记号：帧率 R（每秒 `Tick` 次数，一次 `Tick` 切一帧）、断线时长 D、快照大小 S、玩家下行可用带宽 B（扣掉同一连接上 Sync / PB 的占用）。

#### 只追帧

适用于 `RecoveryCatchup`，或 auto 下缺口在阈值内。断线回来时缺的帧必须都还在窗口里，所以窗口至少 `D × R`，再加上重连握手和追帧期间新切的帧，这里取 10 秒余量。内存按上文“10 席约 1.5MB / 3600 帧”等比例换算，约 0.42 KB / 帧，席位越多越大。

| R \ D | 10 秒 | 30 秒 | 60 秒 |
| --- | --- | --- | --- |
| 30Hz | 300 帧，缺省 3600 够 | 900 帧，缺省够 | 1800 帧，缺省够（缺省窗口在 30Hz 下覆盖 120 秒） |
| 60Hz | 600 帧，缺省够 | 1800 帧，缺省够 | 3600 帧，**缺省不够**：缺省窗口在 60Hz 下正好 60 秒，没有余量；配 `HistoryRetainFrames` ≥ 4200（70 秒，约 1.8MB / 局）或配快照 |

追帧本身很便宜。积压是 `D × R` 帧的输入，10 席每帧几十到一百多字节。回到头部的时间约为“积压 /（链路速率 − 每秒新帧字节）”，嵌入 TCP 上实测比值 1.02～1.03。60Hz、断线 60 秒、10 席，在 256 KB/s 下约 1～2 秒追上。

#### 快照恢复

适用于 auto 越界或 snapshot 模式。一次恢复（取快照 + 传输 + 快照帧之后续帧）必须在 `PinFrames / R` 秒内完成。缺省 `PinFrames` = 窗口 3600，即 30Hz 下 120 秒、60Hz 下 60 秒。超过时收到 `recovery_expired`，客户端终止。

传输速率：

- 随链路放慢的通道（嵌入 TCP、KCP、QUIC）取 `min(BytesPerTick × R, B)`。缺省 64 KiB × R，即 30Hz 约 1.9 MiB/s、60Hz 约 3.75 MiB/s，所以实际由链路决定。
- 独立 Gate 固定为 `UnpacedBytesPerTick × R`。缺省 16 KiB × R，即 30Hz 约 480 KiB/s、60Hz 约 960 KiB/s。高于链路时，多出的部分要靠沿途缓冲吸收；吸收不了，连接会被 Gate 断开，重连后从头重传。

| 链路 B | S = 1 MiB | S = 4 MiB | S = 16 MiB |
| --- | --- | --- | --- |
| 随链路放慢，256 KB/s | 约 4 秒，30 / 60Hz 都在钉住期限内（实测恢复） | 约 16 秒，都在期限内（实测恢复） | 约 66 秒：30Hz 在 120 秒内；**60Hz 超过 60 秒**，要把 `PinFrames` 调到 ≥ 4800（80 秒）或缩小快照 |
| 随链路放慢，64 KB/s | 约 16 秒（实测恢复） | 约 66 秒（30Hz 实测恢复，服务端 39.8 秒写完、客户端 69 秒回到头部）；**60Hz 超过 60 秒** | 约 4.4 分钟，缺省都超期；这档链路不适合十几 MiB 的快照 |
| 独立 Gate，256 KB/s（30Hz 缺省发送约 480 KiB/s，高于链路） | 实测恢复（缓冲吸收了约 0.5 MB 超出部分） | **实测每次被断开、从头重传** | 不可行；按下面的规则调低预算 |
| 独立 Gate，64 KB/s | **实测每次被断开** | 不可行 | 不可行 |

独立 Gate 的取值规则：

1. 让 `UnpacedBytesPerTick × R` 不高于 B 的一半。
2. 传输时长约 `S / (UnpacedBytesPerTick × R)`，要短于 `PinFrames / R`。

例如 30Hz、B = 256 KB/s 时，`UnpacedBytesPerTick` 取 4 KiB，约 120 KiB/s，`ChunkBytes` 同时调到 4 KiB 以下；4 MiB 快照约 34 秒，在 120 秒内。60Hz 同带宽取 2 KiB，4 MiB 也约 34 秒，在 60 秒内。

快照传完后要续的帧数，约等于“取快照 + 传输”的秒数 × R。按上面追帧的算法，这部分很快就能追上。

配了快照之后，窗口还要覆盖 `max(AutoCatchupMaxFrames, 检查点间隔 K + 取快照延迟对应的帧数 + 余量)`，见上文“窗口下限”。这一项与断线时长无关，`NewMatch` 不检查。

### 越界的处理：按恢复方式区分

起点早于保留窗口的追帧，靠追帧补不齐。

auto / snapshot 模式（配了快照来源）下，它改走快照。`StartCatchup` / `SpectatorCatchup` / `HandleCommand(OpCatchup)` 返回 nil，只有快照路线最终失败（上表 reason 2～4）时才通知客户端终止。

catchup 模式是没配快照来源时的缺省。这时框架给出可判别的失败，不做全量重同步。客户端表现为“恢复失败”，由业务决定踢出还是重开。

服务端：

- `StartCatchup` / `SpectatorCatchup` / `HandleCommand(OpCatchup)` 立即返回 `*CatchupUnservableError`，`errors.Is(err, lockstep.ErrCatchupUnservable)` 成立。字段：`Reason` 为 `RecoveryHistoryTrimmed`，`From` 是客户端缺的第一帧，`Start` 是仍保留的最早帧。
- 起点 0 按帧 1 处理，同样核对。
- 已在追帧的会话，如果页面一直发不出去、游标被窗口越过，下一次 `Tick` 的错误里带同一个错误。
- 两种情况都计 `lockstep.catchup.unservable.total`。这个指标只在 catchup 模式计。

通知：

- 下一次 `Tick` 经可靠通道给该会话发恢复失败通知，与追帧页同一路由。格式是 C9 v2，reason 1：`C9 02 01 from start`，用 `EncodeCatchupUnservable` 编码；其他原因用 `EncodeRecoveryFailure`。
- 经 TCP Notify 发出的 Catchup 命令没有应答，客户端靠这条通知得知结果。
- 通知发送失败只记进 `Tick` 的错误。

Go 客户端：

- `FrameAssembler.Receive` / `Ingest` 收到通知，返回带 `Reason` 的 `*CatchupUnservableError`。
- `robot.LockstepBot` 随即终止，返回 `ErrLockstepBotTerminal`，错误链上带 `ErrCatchupUnservable`，不再请求追帧。
- sink 直接把服务端的这个错误交回时，bot 同样终止。

C# SDK：

- `LockstepAssembler` 抛 `LockstepCatchupUnservableException`，带 `Reason`、`RequestedFrom` / `HistoryStart`。
- `LockstepClient.HandlePushAsync` 把它记为 `Failure` 后重新抛出，之后的推送一律拒绝。
- 业务据此踢出、回大厅或开新局。不能跳过缺帧继续模拟。

catchup 模式下，保留窗口越短越省内存，慢追帧也越容易失效。根据断线时长的分布和 `lockstep.catchup.unservable.total`，决定是调大窗口，还是配快照来源改用 auto。长局内存和追帧开销的测量见[优化说明](../SYNC-OPTIMIZATION.md)。

### 经嵌入 TCP 追帧

追帧页由 Match 在后台逐页发送：`launchSend` 每页起一个 goroutine，每会话同时最多一页在途。`CatchupSendTimeout`（默认 2s）经 ctx 限制一页的发送时长。超时和其他发送失败一起计入 `CatchupMaxFailures`，默认连续 8 次就放弃。

这套限速依赖可靠通道在链路慢时让发送变慢。KCP / QUIC 的窗口满了，发送就会阻塞。

#### TCPSender 的两条通道

`lockstep.TCPSender` 的两条通道走同一条连接的出站队列，区别在于是否等写出：

- 实时通道 `SendDatagram` 发 Tick 给每个接收者的当前帧，接 `TCPRuntime.PushLockstepSession`。它只做出站准入，几乎立即返回。Tick 逐个接收者串行发送，等写出会让一个停读连接拖住同一 Tick 的所有人。停读连接只会因为自己的出站上限被关闭，见 [GATEWAY](../GATEWAY.md) 的“嵌入 TCP 的出站”一节。
- 可靠通道 `SendReliable` 发追帧页和追帧失败通知，接 `TCPRuntime.PushLockstepSessionWritten`。它入队并等写出。慢链路上一页要等写协程把它写进 socket 才返回，下一页随后才发，追帧速度降到链路速度。这个连接里属于追帧的积压只有在途那一页，加上至多一页已被写协程取走、等待超时后仍在写的页，所以不会因为追帧超过出站上限而被断开。
- 快照分块和恢复失败通知走同一条可靠通道，规则相同：每块入队并等写出，一批（`BytesPerTick`，缺省 64 KiB）在途，快照速度降到链路速度。`TCPSender` 实现了 `nettransport.ReliablePacer`。限速实测中，256 KB/s 和 64 KB/s 下 1 MiB、4 MiB 快照都能恢复，连接不断，客户端传输耗时与“大小 / 速率”之比为 1.00～1.04。64 KB/s 下个别批次超过 `CatchupSendTimeout`，从已确认偏移重发，不影响结果。

#### 发送失败和预算耗尽

- 嵌入 TCP 的全进程出站驻留预算 `player_access.tcp.outbound.resident_bytes` 耗尽时，两条通道的这一帧都当场被拒，错误是 `gateway.ErrResidentBudgetExhausted`。连接不关闭，也不等预算。实时帧对这个接收者按数据报丢失处理：`Tick` 返回带这个错误的结果，由下一个广播包的冗余帧或客户端追帧补上。追帧页计一次追帧失败。
- 一页在 `CatchupSendTimeout` 内没写出：还在排队的页撤回、不再写出，已在写的照常写完。计一次失败，下一 Tick 从同一游标重发，客户端按帧 ID 去重。
- 连续 `CatchupMaxFailures` 次失败后放弃这次追帧，`Tick` 返回 “abandoned after N failures”，错误链上带 `context.DeadlineExceeded`。会话恢复实时广播。之后它的实时帧仍只入队；链路依旧跟不上时，由出站上限或 `write_timeout` 关闭连接，客户端重连后再追帧。

“写出”指写进本机 socket 发送缓冲。服务端认为恢复结束时，慢链路上的客户端可能还差 1 MB 以上没收到：本机发送缓冲自动增长的上限是 4 MiB，再加上沿途缓冲。例如 4 MiB 快照、64 KB/s 链路，服务端 39.8 秒结束，客户端 69.0 秒才回到头部。之后的实时帧排在这些字节后面，慢链路玩家恢复后头几秒的实时延迟等于缓冲排空的时间。不会断连，也不会丢帧。这个结论由计时和缓冲上限推断，没有单独测量缓冲占用。

#### 阻塞边界

- 等写出只发生在 `launchSend` 起的 goroutine 上，不在调用 `Tick` 的协程，也不在 Nest 快池或业务 worker 上。`TCPSender` 发送前有 `fctx.BlockingError` 守卫：比赛驱动放进业务 worker，会在任何副作用之前被拒绝。
- 每页各自一个 goroutine，各自用一条连接的写协程，一个慢连接的等待不占其他会话的追帧。
- `Tick` 对本次发起的所有页最多共等 `CatchupSendWait`（默认 5ms，共用一个计时器）。没写完的页交给后续 `Tick` 收取，不再等。所以一个停读的追帧会话，最多让发起它那一页的 `Tick` 晚 `CatchupSendWait`。
- 实时广播在 `Tick` 里先于追帧发出，不受影响。

这些行为的回归用例在 [tcp_test.go](../../../framework/sync/lockstep/tcp_test.go)，用真实回环 TCP 跑，随包测试一起运行：

```sh
go test ./framework/sync/lockstep/
```

#### 接线

`lockstep.NewTCPSender(messageID, maxPayload, resolve, push, pushWritten, flushWritten)` 的 `push`、`pushWritten` 分别是实时和追帧的发送函数，`flushWritten` 是快照尾块之后的可靠屏障。生产接 `runtime.PushLockstepSession`、`runtime.PushLockstepSessionWritten` 和 `runtime.FlushLockstepSessionWritten`，生成工程用 `Runtime.TCPRuntime`。三个都不能为 nil；没有 TCPRuntime 的接入两条通道本来同序，`flushWritten` 传返回 nil 的空函数。

Dual 承载上实时帧与追帧走两条互不等待的 lane，快照尾块之后的实时帧可能先到；客户端在快照收齐前丢弃实时帧，丢掉的就补不回来。所以 Match 发完最后一个快照分块后经 `FlushReliable` 等恢复 lane 被对端确认，再转回实时帧。纯 TCP / WebSocket 同一条流，屏障立即返回。

**警告**：两个参数接反了，要么实时广播被停读连接拖住，要么追帧失去链路背压。

生成的 game-demo 战斗房间（`demo/internal/service/game/battle.go.tmpl`）也经 `TCPSender` 发送：

- `battleLinks` 在嵌入 TCP 下把追帧接到 `Runtime.TCPRuntime.PushLockstepSessionWritten`。
- 实时帧经 `battleLiveLane` 只做准入，单个接收者发送失败只记 Debug，由冗余帧或追帧补上。
- 10102 推送的是 Lockstep 包本身：flags=5，不带 PB 包装和 battle id，按接入层 SessionID 寻址。
- 座位在第一条 `BattleInput` 到达的连接上加入；换连接就换一个新的 Lockstep 会话 ID。没说过话的座位不收帧，晚加入的座位靠追帧补齐。
- 对应的回归用例 `TestABattleCatchUpOverEmbeddedTCPFollowsTheLinkInsteadOfOverflowingIt` 在生成工程的 `internal/service/game` 里。

### 经独立 Gate 追帧和传快照

独立 Gate（`wiring/gate.Transport`）上，追帧和快照都只做准入，不随链路放慢。

#### 追帧

两条通道都经 `GameIngress.PushBound` 进 Game 侧有界队列，再经 NATS 交给 Gate 侧队列和 `WritePacket`。`SendReliable` 返回 nil 只表示 Game 本地准入成功，追帧不随链路放慢。

慢链路上：

- Game 侧队列满时，准入返回 `ErrReliableBackpressure`，计一次追帧失败，每 Tick 一次。
- Gate 侧队列满，或积压超过 `outbound.max_age`（默认 250ms）时，Gate 关闭连接。

要做到等写出，需要 Gate 在写出 socket 后回执给 Game，这是协议改动，目前没有做。

game-demo 换成独立 Gate 部署（`accessplayertcp.NewIngressMod`）时没有 `TCPRuntime`，`battleLinks` 让追帧页也只做准入。

#### 快照

`gate.Transport` 不实现 `ReliablePacer`。快照按 `UnpacedBytesPerTick` 固定节流，缺省 16 KiB，30Hz 下约 480 KiB/s（约 492 KB/s），这个预算就是发送速率。

30Hz、缺省参数下的实测：1 MiB / 256 KB/s 能恢复；1 MiB / 64 KB/s 和 4 MiB / 256 KB/s，每次连接都在同一位置被 Gate 断开，重连后从头再传，重试几次都没恢复。

是否断开取决于三者：快照大小、每 Tick 预算（乘帧率即发送速率）和链路速度，不只看速率。发送快于链路的部分，先堆在 Gate 侧 socket 缓冲和沿途缓冲里。堆得下就能传完，例如 1 MiB / 256 KB/s 超出约 0.5 MB；堆不下就断开，例如 4 MiB / 256 KB/s 超出约 2 MB。缓冲能吸收多少随环境变化，这是两档对比得出的推断，没有单独测量。

断开的原因是 Gate 写 socket 时写期限到期。日志是 `player tcp: connection cannot take the frame: writev ...: i/o timeout`，`gate.channel.failure_total{phase="socket",role="gate"}` 每次 +1。这和 `outbound.max_age` 250ms 的积压规则无关。

写期限取 `write_timeout`（缺省 5s）和这一帧剩余发送预算中较早的一个。缺省配置下，Gate 的 `WritePacket` 总带着不超过 `outbound.send_timeout`（250ms）的单帧预算，比 `write_timeout` 早。所以写出部分字节后被断开，用尽的是单帧预算；一个字节都没写出的那一帧只被拒绝，不断开。关闭时计 `player_tcp_write_deadline_total{deadline="send_budget"|"write_timeout"}`，错误文本写明是哪一个期限。

每次重连都从头重传。Gate 断开后，Game 侧 `DetachSession` 清掉恢复状态，新连接是新会话、新传输编号，快照不续传。每次重传多发 0.8～1.6 MB。每次断开计 `lockstep.snapshot.failed.total{reason="detached"}`，每次重连 `lockstep.snapshot.total{reason="out_of_window"}` +1，从这两个指标可以看到这个循环。

#### 配置快照预算

1. 先估最大快照大小 S，和要支持的最低下行带宽 B（扣掉同一连接上 Sync / PB 的占用）。
2. 让 `UnpacedBytesPerTick × 逻辑帧率` 不高于 B，再留余量，例如取一半。
3. 预算小于 16 KiB 时，把 `ChunkBytes` 一起调小，因为每批至少发一块。
4. 传输时长约 `S / (UnpacedBytesPerTick × 帧率)`，要短于 `PinFrames / 帧率`。传输期间这名玩家不收实时帧。

1 MiB 级快照在链路略低于预算时，实测能靠缓冲传完；大快照不能指望缓冲。调大 Gate 的 `write_timeout` 或出站预算没有测过，不作为建议。做不到时，改用嵌入 TCP / KCP / QUIC，它们随链路放慢。

## 7. 公共客户端协议

RS v2 的包头是 16 字节，依次是 RS、版本、Flags、MsgID、Seq 和 PayloadSize。Flags 各位的含义：

| Flags 位 | 含义 |
| --- | --- |
| bit0 | push |
| bits1..2 | 载荷类型：PB=0、Sync=1、Lockstep=2；值 3 拒绝 |
| 其余位 | 保留，置位即拒绝 |

Lockstep 上行 flags=4，推送 flags=5。MsgID 0 是心跳，不能携带业务类型标记。

C# 客户端提供 TCP、Sync receiver、Lockstep codec 和 assembler，Unity 另有主线程适配源码。Go wire 和生成的 TCP 共用同一套包头校验。业务载荷类型必须与注册的路由一致。

## 限制

### 状态同步

- `StreamID` 只标识连接内的同步流，不要拿它当地图或副本 ID。
- 跟不上的客户端会被断开：一帧被活着的连接拒收时，这名玩家的全部连接被关闭，客户端需要重连并从全量开始。
- 一个 `SubjectSyncState` 只能登记在一个 Manager 上，第二次登记返回 `entitysync.ErrSubjectRegisteredElsewhere`；工程里另有自建 Manager 登记 Player 时，不要同时打开 self_sync。
- Nest 只接受一个 EntitySync 观察者，为房间另建 Manager 交给 Nest 会在启动时报 `ErrEntitySyncObserverConflict`；房间请用 `sync_groups` 装到同一个 Manager 上。
- 按组同步的成员关系不持久，进程重启后要在玩家重连的 handler 里重新 `Join`。
- 编码失败导致会话被关的原因如果一直存在（例如对象数持续超过 `MaxObjects`），玩家会反复断开重连，框架不做额外的防风暴，需要业务修正数据规模。
- on_change 合批窗口会让冻结数据保留更久，峰值内存和延迟需要按实际内容测量。

### 视野（Interest）

- 不配 `BandLayer` 时主视野用缺省视图，附近的人会收到别人的全部同步字段；请为主视野声明一个“他人可见”的视图。
- 会话持有的目标超过 `Limits.MaxObjects` 时只会降级、少看最远的几个目标；如果各视野的 `MaxVisible` 之和超过 `MaxObjects`，玩家会在边界上反复少看几个，请一并调大 `MaxObjects`。
- ApplySync 在重负载下积压超出预算时，AOI 变化会晚一两个周期可见；`log_backlog` 持续不为 0 时减少视野或改用 ApplyAsync。
- ApplyAsync 在 periodic 下比 direct 多约一个同步周期的尾延迟，因为截止前几毫秒才应用完的事实要等下一周期结算；每玩家要挂十几个空间视野的玩法请先按自己的密度压测。
- 已用 `Enter` 登记的玩家不能直接改成 `Watch`，会返回 `ErrInterestConfig`，请先 `Leave`。
- `Apply()` 会等待正在进行的一步，不要在 Nest 快池上调用。

### 停机与服务间总线

- 有条目被永久暂缓或拒绝时，`Manager.Drain` 会一直等到 ctx 结束，不会自动放弃；请给 ctx 设超时，根据 `DrainStalledError` 修复水位或订阅关系，或者决定直接继续停机。
- SyncBus 是可丢广播，框架不会在订阅方检测到缺口或投递终止时自动对账；需要最终一致的状态，业务要自己实现“序号缺口检测 + 周期对账 + 拉快照替换”。
- JetStream SyncBus 默认最多投递 5 次，流容量和保留期限也会终止投递；终止只计数和记日志，丢失要靠快照或业务对账恢复。

### Lockstep

- Lockstep 不保证不同客户端引擎的计算结果一致，跨引擎确定性要业务自己保证。
- 两人对局 hash 不一致时判定为 NoMajority，判定里列出所有席位，框架识别不出谁作弊；怎么处置由业务决定。
- 历史被裁掉的帧找不回来；`History.ReadRange` 和 `Replay` 返回的视图在下一次 Append 或裁剪后失效，要保存回放就自己复制并持久化。
- 60Hz 下缺省窗口正好 60 秒，没有余量；要支持 60 秒断线，把 `HistoryRetainFrames` 配到不小于 4200，或配快照来源。
- catchup 模式下起点早于窗口的追帧会失败、客户端终止本场，框架不做全量重同步；需要断线久了还能回来，就配快照来源改用 auto。
- 窗口短于检查点间隔时取快照会一直失败，`NewMatch` 不检查这一项；窗口要覆盖 `max(AutoCatchupMaxFrames, K + 取快照延迟对应的帧数 + 余量)`。
- 快照恢复必须在约 `PinFrames / 逻辑帧率` 秒内完成，否则收到 `recovery_expired`；60Hz 下大快照配慢链路容易超期，要调大 `PinFrames` 或缩小快照。
- 快照不续传：会话断开或换连接后，快照从头重传。
- 慢链路上服务端认为恢复结束时，客户端可能还有 1 MB 以上没收到，恢复后头几秒的实时延迟等于缓冲排空的时间。
- 独立 Gate 上追帧和快照都不随链路放慢，快照发送速率高于链路太多时连接会被 Gate 反复断开、从头重传；按上文规则调低 `UnpacedBytesPerTick`，或改用嵌入 TCP / KCP / QUIC。
- `MatchConfig.Reliable` 接的自定义 `nettransport.ReliableSender` 如果只做准入，追帧不会随链路放慢，`CatchupSendTimeout` 和 `CatchupMaxFailures` 只能挡住准入失败。

### 客户端

- C# 和 Unity 适配只有源码级测试，在 Unity、Godot、Unreal 实机上要自己验收；没有原生 C++ 客户端。
