# Entity Sync 生产契约

Entity Sync 把服务端实体的状态推给客户端。它有两种模式：默认是周期同步；`ModeOnChange` 在锁内冻结内容，解锁并确认提交后唤醒发送，另有 50ms 兜底。

两种模式共用这篇文档里的交付契约。正式启动时注入 `NestOptionWithEntitySync`，生成 DAO 的变化由框架自动收集，业务不用自己发。接入新的同步实体、调整同步节奏和容量、实现客户端解码，或者排查客户端看不到对象时读这篇。

## 四层分工

Entity Sync 只有一套实现，分四层：

| 层 | 包 | 职责 |
| --- | --- | --- |
| 内容 | `framework/entity` | `SubjectSyncState`：版本、脏位、packer、CommitLSN、Namespace；`PrepareViews` 一次锁内捕获 |
| 机制 | `framework/sync/entitysync` | `Manager`：全部 subject 与会话，subject 自己持有订阅者表，每 tick 给每个会话一到多帧，门槛，held/ready，两种失败 |
| 组织 | `framework/sync/entitysync/policy` | 谁订谁：`Interest`（视野：空间视野按距离、关系视野按成员）、`Group`（成员全互见）、`Direct`（显式绑定）；生命周期实现 `SelfView`（玩家看自己）与 `GroupView`（成员看组实体，与自身视图共用会话）；各实例通过独立 `SubscriptionSource` 持有订阅 |
| 应用 | 业务启动与接入层 | `Transport` 适配、会话生命周期（进场 held → ready → 离场）、地图尺寸 / 半径 / 关系这类只有游戏知道的事 |

每层只知道下一层。entity 不知道 session，Manager 不知道为什么有人订阅，policy 不碰帧与传输，应用不写聚合规则。

## 写入实体

- 正式 Nest 接入会自动消费生成实体的 `TakeEntitySyncChanges()`。给客户端的脏位和服务间的脏位互相独立。
- 手写的同步字段用 `EntityBase.MarkSyncDirty` 标脏。它在正式事务作用域内暂存，事务成功准入后才生效。
- EntityBase 没有显式的 Publish。消息总线发布是另一项能力，属于 SyncBus。
- setter 只标脏，不会逐字段发送。on_change 在事务成功准入、Guard 仍持有 Entity 锁时冻结内容，等全部 Entity 解锁且提交确认后才发送。periodic 在周期 Flush 时捕获。
- packer 总在 Entity mutex 内执行（周期捕获或准入冻结），返回 `FrozenSyncPayload`。返回之后，业务不能再持有可变的 payload 引用。
- Entity 只保存内容，不保存 player、session、observer 或历史。订阅者表在 Manager 的 subject 对象里。

## 按实体类型设置同步节奏

`ManagerConfig.TypeSchedules` 按 `SubjectSyncState.SubjectKind()` 匹配，也就是正式实体的 EntityKind。它不看 namespace，也不看订阅来源，所以同一个 namespace 里的不同实体类型可以用不同节奏。配置在构造时复制，没列出的类型沿用 Manager 原来的行为。

下面的 Manager 已正确接入 Nest 提交观察者，玩家和怪即时发，地形块每秒一批：

```go
entitysync.ManagerConfig{
    Mode: entitysync.ModeOnChange, // Player / Monster 等未覆盖类型
    Interval: 50 * time.Millisecond, // Manager 到期检查及其他兜底的粒度
    TypeSchedules: map[uint32]entitysync.TypeSchedule{
        uint32(terrain_chunk.EntityKindTerrainChunk): {
            Mode: entitysync.ModePeriodic, Interval: time.Second,
        },
    },
    // Transport、DurableWatermark 等仍按原接入设置。
}
```

配置规则：

- 显式 periodic 要求 `Interval > 0`。
- 显式 on_change 要求 `Interval = 0`，而且 Manager 本身是 on_change。这样不会混用全局的发送预算时钟。
- 启动仍然要用正式的 `NestOptionWithEntitySync` 绑定生产者。只调用 `BindSyncProducer` 不算接入了提交。
- 服务通过 `wiring/nest.NestSyncObserverProvider` 在 Nest 构造前提供观察者，Scene 创建后再接上。它不能和 EntitySyncSetup / self_sync 或显式观察者同时配置，否则返回 `ErrEntitySyncObserverConflict`。

game-demo 的生产场景就是这样配的：Player、Monster 等类型 on_change，TerrainChunk 的脏增量每 1 秒发一批。

周期类型的行为：

- 提交时不冻结内容。从第一次变脏开始计时，之后的修改不会续期。到期之前，常规 Flush 不捕获也不发送 live 增量。
- 只有脏对象留在 pending 里，由现有的 Manager tick 检查，空闲实体不会被遍历。实际交付还受 tick 粒度、持久化门槛、预算和网络影响，它不是硬实时期限。
- 首次全量、恢复或换 profile 引起的全量，以及 remove，都不等这个周期。快照仍受原有的预算与提交 / 持久化门槛约束。
- 周期内的即时快照用 `SubjectSyncState.PrepareSnapshotViews`。它只交付给需要快照的订阅，不清除待发变化，也不确认 DAO 变化树。
- 窗口内只为这次 Flush 能拿到快照的订阅捕获：没被 Hold、没被超额暂缓、已被冷创建预算选中。如果需要快照的只剩 Hold 中的会话（入场后在等 Ready），就不捕获。否则每次 Flush 都会重新打包、推进版本，让老观察者到期时改收全量。
- 普通的显式 Flush 遵守类型周期。Drain / Stop 跳过周期等待，但持久水位、发送预算、重试和 context 规则照旧，也不承诺客户端一定收到。
- 失败不会重设本批的到期时间。正常捕获完成后，如果捕获期间又有新写入，脏数据保留，下一批窗口从结算时开始算。
- 每个对象第一次变脏的时间不同，检查自然会分散开。同一拍里大批变脏仍可能集中到期。
- 这里没有用时间轮：每次 Flush 都检查脏集合，事务观察者也可能发出合并唤醒，但周期对象不会因此被冻结或编码。要优化这部分扫描和唤醒，先测量。
- DAO 变化树的预算不变。积累 1 秒的变化可能触发整树回退。状态同步合并的是最终值，不会逐个操作地交付事件。

即时快照有代价。如果它捕获了待发变化并成功提交，内容版本会前进，下一次普通周期捕获就改发全量。这样旧订阅和新订阅都能收到正确状态，快照之前的列表操作不会被当成新增量再应用一遍。新玩家频繁进入编辑热点时，全量会变多，需要单独测量，带宽不一定在所有场景都下降。

## 一次 Flush 的过程

### 捕获

`Manager.Flush` 是一次交付调度。它为每个 pending 的 subject（脏、订阅有变、已退役）调用 `PrepareViews`，复用仍然有效的冻结内容，或者在 Entity 锁内重新捕获。

给在线订阅者的 delta 和给新订阅者的快照是同一个版本、同一个 CommitLSN。同一次捕获里，每个不同的 profile 只 pack 一次。

### on_change 的冻结

- 每个 subject 只有一个冻结槽，新的冻结整份替换旧的。
- 冻下的内容就是此刻做一次普通捕获会得到的内容：增量从当前版本起算，带上全部未确认的变化。
- 已有冻结，或者同一个 subject 有捕获在途时，新的冻结也不会升成全量。
- 在途的捕获提交后版本前进，这份冻结增量的基线就过时了。Flush 校验基线后不再复用它，而是在 Entity 锁内按新基线重新捕获，只带确认之后的变化，列表操作不会重放。
- 在途的捕获被作废时，冻结内容原样可用。在途的捕获已经交付到与冻结相同的内容代际时，过时的冻结随提交归还字节。

所以，已有基线的观察者只在状态本身要求时才收全量：`fullDirty`、换 profile、恢复。提交和交付的先后时序不会让它收全量。代价是交付在途时提交的变化要多做一次锁内捕获。

### 编码缓存

同一个 tick 里，`(subject, profile, full/delta)` 组件只编码一次，各会话的外层帧仍各自编码。编码缓存不跨 tick、不跨重试、不跨版本复用。

on_change 可以跨调度保存有界的冻结内容。复用前会校验内容代际、基线和 Profile。它和组件编码缓存是两回事。

### 持久化门槛

持久化门槛按 `CommitLSN` 挡住**整个 subject**。任一捕获高于 `DurableWatermark()`，这个 subject 本 tick 就不发，脏位和待发快照都保留，下一个 tick 重试。

### 组帧与推送

捕获按会话聚合成帧：

| 情况 | 帧里的操作 |
| --- | --- |
| 快照，对象新出现 | ObjectCreate |
| 快照，会话已持有该对象 | ObjectUpdate，带 Full |
| delta | ObjectUpdate |
| 离开 | ObjectRemove |

每个会话在**副本**上编码，逐帧调用 `Transport.Push`。每成功一帧，就采纳这一帧对应的时钟和 ObjectRef 表。全部帧成功后再结算订阅：转为在线 @version，或删除。

同一个 tick 里先处理 remove，再分配新对象。这样满容量时，合法的替换不会因为 subject ID 的顺序被误拒。

### 推送失败

| 情况 | 处理 |
| --- | --- |
| 调用方的 context 取消 | 这次 Flush 中止，保留重试，不算会话故障 |
| 传输返回 `ErrRetryLater`（此刻接不下，比如进程驻留预算耗尽） | 从被拒的会话起，这次 Flush 不再推送。被拒的会话和它之后没尝试的会话，这次内容里的 subject 作废并重新 pending；其他 subject 照常提交，没有会话受罚。下一次 Flush 从被拒的会话开始轮转 |
| 其他错误 | 对该会话调用 `loseSession`：关闭会话，遍历 subject 删掉它的订阅，再通过 `SessionLost` 回调通知政策 |

`ErrRetryLater` 时，已准入的帧不能撤销。本 tick 有帧准入的会话保留自己的时钟。如果一个会话收到过被作废的 subject 而且仍在订阅，下次改发全量来恢复基线。

### 结算

所有会话处理完之后整批 `Commit`。普通捕获的脏位按代际清除，即时的独立快照保留脏位。已退役且没有订阅者的 subject 会被遗忘。

## 订阅

`Manager.Subscribe(session, subject, profile)` 和 `Unsubscribe` 操作的是默认来源。要叠加多个政策时，每个独立的所有者持有一个 `manager.NewSubscriptionSource()`，用它的 Subscribe / Unsubscribe。

- 同一来源重复订阅是幂等的，换 profile 会替换这个来源原来的 profile。不同来源各自独立释放。
- 生效的 profile 只选一个：先按 `ProfilePriorities` 排名（没配置时取 LOD），再按 LOD、Key、SchemaVersion 升序。
- 只有生效 profile 变了才发全量。低优先级来源的变化不出帧。
- profile 只表达业务已经授权的视图，不能代替权限判断。

最后一个来源离开时，如果会话已持有这个对象，或者首次 create 还在途，Manager 保留一条 remove 意图。从没收到过、也不在途的直接删除。

`Unregister` 表示实体退役。它释放所有来源，最后一个 remove 发出后才遗忘这个 subject。撤订阅不等网络通知成功。

LOD、权限和阵营视图都用有限个 `SyncProfile` 表达。不要把 subscriber ID 放进 Entity 的 packer。

Push 期间如果换了 profile、撤了订阅或者实体退役，旧的捕获只结算 revision 仍然匹配的订阅，不会覆盖新的意图。

## 会话

| 调用 | 作用 |
| --- | --- |
| `OpenSession(id)` | 打开会话。打开之后才能订阅 |
| `OpenHeldSession(id)` | 打开一个 **held** 会话：可以订阅，但不出帧 |
| `ReadySession(id)` | 结束 held。之后的第一帧是新 epoch 的 FrameFull |
| `HoldSession(id)` | 让一个正在收帧的会话重新开始，用于重连、客户端重置 |
| `CloseSession(id)` | 丢掉会话状态，从每个 subject 删除它的订阅，不欠任何帧 |

客户端在登录应答之后才装解码器时，用 held 会话消除首帧竞态。demo 里 `enter_game` 开 held 会话，客户端发 `scene_ready` 后才 Ready。

Hold → Ready 之后，接收端的对象表等于 Ready 时仍然存在的订阅：

- 新 epoch 的全量让上一个 epoch 的对象全部作废。所以 held 期间，或者 Ready 之后、新全量之前撤掉的订阅，不欠 remove。
- 撤到一个订阅都不剩时，这个 lifetime 里交付过帧的会话会收到一个不含对象的全量（`session.owesEmptyFull`），接收端照样清空。从没收过帧的会话不发。
- 接收端收到全量时要先清空旧对象。`entitysync.Decoder` 和 `frame.Receiver` 都按这个约定处理。

因此“暂停发布 → 读权限 → Apply → Ready”这种流程也可以用 Hold 实现。代价是 Ready 后全部对象按全量重发。

会话 id 由政策定义，只要求稳定、唯一。demo 用 player id，接入层把帧扇出到这个玩家的全部连接。`Transport` 可以选择实现 `SessionLifecycle`，跟随会话的开关。

旧的 Push 只能采纳到仍然匹配的会话状态。Hold 或重开之后，旧帧不会覆盖新状态，旧错误也不能关闭新会话。Transport 必须把已经开始的 Push 固定在原连接上，已准入的字节不能撤回。

Manager 为每个会话 lifetime 维护一份 subject 反向索引，Hold / Ready / Close 只遍历相关的 subject。政策另外持有可见关系，两者的生命周期和职责不同。

## Namespace

`EntitySyncBuilderParam.Namespace` 随这个 subject 的每个组件下发，在 codegen 标记里写作 `syncNamespace=`。它是客户端唯一的分流键。帧头的 StreamID 恒为常量，房间和区域是政策，不是标签。

`syncNamespace=` 写成首字母大写的裸标识符（像 Go 常量那样）会被 codegen 拒绝。写成带引号的名字、小写名字，或带包名的常量。

服务间的同步总线是另一条轴：契约在 `framework/sync/syncbus`，实现在 `framework/sync/syncbus/driver`，Wiring 里是 `SyncBusMod`。

## 选择订阅政策

政策都在 `framework/sync/entitysync/policy`：

| 政策 | 谁订谁 |
| --- | --- |
| `Interest` | 按视野：空间视野按距离，关系视野按成员 |
| `Group` | subject 集合与成员集合全互见，会话由调用方开关 |
| `Direct` | 显式 `Bind / Unbind` 的一对 |
| `SelfView` | 玩家看自己（`access.player.self_sync`） |
| `GroupView` | 成员看组实体，和自身视图共用会话 |

`SelfView` 和 `GroupView` 是建在前三种机制上的生命周期实现。会话由调用方自己开关时用 `Group`；会话归自身视图（`access.player.self_sync`）时用 `GroupView`，见下一节。

### Interest

**视野**建在 `AOI` 上，AOI 是格索引加半径滞回和距离档（band）。视野分两种：

- 空间视野：玩家的主视野和业务的空间视野。一个空间视野就是 AOI 的一个观察者。
- 关系视野：一个显式的实体集合。

玩家和视野是多对多的。Interest 按 (玩家, 目标) 合并成一份订阅：第一个持有的视野订阅，最后一个释放的视野退订。几个视野给的层级有包含关系时取数据多的，没有包含关系时取并集。

`InterestConfig.BandLayer(level, band)` 把 (LOD 层, 距离档) 映射成 profile。视野换层时，按新层的映射重给整个可见集。不配置时只看档。用法见 [guide/04-sync](guide/04-sync.md) 的“谁看见谁：视野”一节。

全部写入口只登记一条有序日志，不做 AOI 计算，也不等批次。日志按调用顺序执行，然后把结果告诉 Manager。执行的地方由 `InterestConfig.ApplyMode` 决定：`ApplySync` 在 Manager 的政策阶段，`ApplyAsync` 在 Interest 的应用线程。

被 Manager 拒绝的 subscribe 会一直等，直到被接受或者这对 (玩家, 目标) 被释放。拒绝不是对这一对的最终裁决：

- 被每 subject 订阅者上限拒绝（`ErrSubscriberLimit`）的 pair 进入这个 subject 的等空位队列。每次结算，对每个有人排队的 subject 只查一次槽快照（`Manager.SubscriberSlotsSince`）。
- 同一会话已经被别的来源占了槽的，直接合并，不消耗空位。
- 其余的在有空位时，按入队先后重新订阅至多“空位数”个。先来先得，新来的不插队。remove 在第 k 次 Flush 交付、空位出现，第 k+1 次 Flush 就能订阅上。
- 其他原因（会话没开、subject 没登记等）进入重试表，每次结算重试一次，每个政策阶段至多 4096 个。
- 一次结算里，每个 pair 至多被说一次。

拒绝的报告方式：

- 政策阶段的拒绝交给 `InterestConfig.OnRefusal`。等空位的 pair 只在进入队列时报告一次。
- 测试和工具可以调用 `Apply()`，在调用方线程排空并结算，返回 `Refusal` 列表。`Refusal.Retry` 供调用方区分日志级别。
- 等空位和重试停滞的告警，每个 Interest 每 10 秒汇总一条。

`Interest.Close` 释放本实例持有的订阅，不影响其他政策。

### Group

`Group` 让一组 subject 和一组成员全互见，两边各有上限。

- `AddSubject` 失败会回滚本组的订阅，可以重试。Manager 上的注册保留。
- `RemoveSubject` 和 `Close` 只释放本组的来源，不会让实体退役。实体销毁由应用调用 `Manager.Unregister`，成员的会话也由应用开关。
- 同一 ID 的会话重开后再 `Join`，会重新提交已有的订阅，不增加成员数。

它不叫 Room，因为 `lockstep.Match` 才是对局的执行对象，这里只是一个集合。

### Direct

`Direct` 用 `Bind / Unbind` 管理一对绑定。每个 Direct 实例是独立的来源，重复 Bind 不会累加。

## 把组实体推给成员（Groups）

房间、队伍、副本这类实体，要把同步视图推给组里的成员时，正式入口是 `wiring/selfsync.Groups`，生命周期在 `policy.GroupView`。生成工程在 roost.yaml 的 `access.player` 下写 `sync_groups`，它需要同时打开 self_sync：

```yaml
access:
  player:
    self_sync: true
    sync_groups: [party_room]
```

### 为什么不用 Group 或自建 Manager

同一个进程打开 self_sync 之后，另外两种做法都有问题：

- 自建 Manager：Nest 只有一个 EntitySync 观察者位置。业务再通过 `NestOptionWithEntitySync` 塞进一个自建 Manager，会被 Nest Mod 自己的选项静默覆盖，收不到提交捕获和回滚撤回，periodic 模式下还不报错。现在 `wiring/nest.Mod.Provide` 会拒绝这种装配（`ErrEntitySyncObserverConflict`）。另外，两个 Manager 推同一条连接需要两个推送编号、两套 epoch，客户端也要维护两个 `entitysync.Decoder`。
- 把 `Group` 挂到 self_sync 的 Manager 上（`Mod.EntitySync()`）：在 Manager 和线格式层面可以共存：同一会话、同一帧里两个对象，客户端按每个更新的命名空间和视图键分流。但会话归 `SelfView` 管：登录后第一个政策阶段之前 `Join` 会被拒（`session is not open`）；断线重连时会话关闭，组订阅随之删除，而 `Group` 仍记着成员，重连后房间会静默断供，第一帧只有 `player/self`，之后不再推送。业务拿不到“会话何时重开”的时机，没法补 `Join`。

### 工作方式

`GroupView` 和 `SelfView` 写法相同，装在同一个 Manager 上，政策阶段排在 `SelfView` 之后。

- 成员关系是事实。`Join / Leave / Disband / EntityLoaded` 只在锁下记录事实，不调用 Manager，不等待，可以在快池里调用。
- 政策阶段按净事实一次做完。组实体在内存里就 `Register`：重复登记是空操作，重新加载的新状态会接上并强制全量。会话已开的成员 `SubscribeStamped`。会话没开的（离线、断线宽限期内、会话还没打开）留在 waiting 里，每个政策阶段复查。
- 框架丢掉订阅时，通过 `SubscriptionSourceHooks.Released` 删除簿记（按戳比较，和 `Direct` 一样）。成员仍在组里，就在会话重开的那个阶段重新订阅。卸载撤销后的重新登记通过 `Resubmit` 交还。所以断线重连、顶号（Hold/Ready）、组实体卸载再加载，都不需要业务再调用什么。
- `GroupView` 拥有组实体的登记。`Disband` 退订全部成员并 `Unregister`，同一 ID 再成组时走 remove-before-create。

`wiring/selfsync.Groups` 只负责装配和提交边界：

- `Config.Groups` 交给 `selfsync.New`，Nest Mod Init 时随自身视图一起装上。
- 组实体加载时，按 kind 转交 `EntityLoaded`。
- `Join / Leave / Disband` 在 Nest 事务里调用时，推迟到提交之后执行（`nest.AfterCommit`），事务回滚就什么都不发生。在事务外调用会立即记下。
- 组 ID 是组实体的 ID，成员是玩家 ID，也就是自身视图的会话 ID。玩家实体 ID 用 `entity.GetUniqueIDFromEntityID` 换成玩家 ID。

### 客户端怎么区分两路

两路走同一条玩家连接、同一个推送编号（`msgid.MsgSelfSync`）、同一个会话、同一个 epoch。一帧里可以同时有玩家自己和房间两个对象。

客户端按每个更新自带的 `Namespace`（实体标记的 `syncNamespace`）和 `Profile.Key` 分流：

| 视图 | 命名空间 | 视图键 |
| --- | --- | --- |
| 自身视图 | Player 的命名空间 | `self` |
| 组视图 | 组实体的命名空间 | `GroupsConfig.Profile.Key` |

客户端只需要一个 `entitysync.Decoder`。重连后的全量会同时带回两路。

`GroupsConfig.Profile.Key` 必填，因为组视图的字段权限由 packer 按视图键决定。

## 线格式（帧协议 2 / 信封 v3）

一帧就是一个 `framework/sync/frame.Frame`：

- `Epoch/Tick` 是这个会话的时钟。
- `StreamID` 恒为流常量 1。
- `SchemaVersion` 来自 `ManagerConfig.FrameSchemaVersion`。
- 每个对象一个组件，数据是 `EncodeSubjectUpdate` 编出的 subject 信封（`WireVersion` 3）。
- 全部走可靠通道，实体同步不用 datagram 分片。

Epoch 在一个 Manager 内单调递增，跨会话 ID 共享。每次 `OpenSession` 和 `HoldSession` 都取下一个值，所以客户端不能假设首帧 epoch 是 1。同一个会话 ID 关掉又打开，新 lifetime 的帧落到同一个接收端时，新全量的 epoch 总比接收端已收过的大，会被接受，不会被当成旧包丢掉。

这一条是 Manager 自身的防御。框架自带的政策（自身视图、game-demo 场景）不会在原连接上重开：推送在活着的连接上被拒时，传输会关闭这个玩家的连接，见 [impl/04-sync](impl/04-sync.md) 的“自身视图的生命周期”一节。

### 帧（`frame.ProtocolVersion` 2）

魔数 `RF`、协议版本、帧类型各占 1～2 字节。其余整数一律是最短 uvarint，非最短编码当作损坏拒绝。

| 部分 | 字段 |
| --- | --- |
| 帧头 | StreamID、Epoch、Tick、增量帧的 `Tick−BaseTick`、SchemaVersion、对象数 |
| 对象 | 操作（1 字节）、Ref.ID、Ref.Generation、Archetype（**只有 create 带**）、组件数（remove 没有） |
| 组件 | 操作、TypeID；set 再带 SchemaVersion、长度与数据 |

帧头的上限是 `frame.MaxHeaderBytes`，每个对象头和组件头的上限是 `MaxObjectHeaderBytes` / `MaxComponentHeaderBytes`。Manager 分帧时按这些上限预留空间，实际的帧只会更短。

### subject 信封（`entitysync.WireVersion` 3）

首字节是标志位：全量、带 mask、带 reason。

| 类型 | 字段 |
| --- | --- |
| 全量 | subject ID、Kind、Version、BaseVersion、[Mask]、[Reason]、Codec、LOD、Profile.SchemaVersion、命名空间、视图键（`default` 写成空串）、载荷 |
| 增量 | BaseVersion、`Version−BaseVersion`（≥1）、[Mask]、[Reason]、载荷 |

增量里没有 subject ID、Kind、命名空间、视图键、Codec、LOD 和视图 schema。接收端从同一个 ObjectRef（会话内的短 ID）、同一个组件类型上次收到的全量继承这些值。

增量能省掉身份信息，依据是：

- 同一个会话里，ObjectRef 和 subject 一一对应。换 subject 必然先 remove 再 create，而 create 一定是全量。
- BaseVersion 仍然逐个对象核对。接收端持有的版本不等于 BaseVersion 就拒绝，所以丢帧、乱序、重放都过不了校验。
- 一个视图（命名空间 + 视图键）的 packer 必须始终用同一个 Codec，增量才能沿用全量的 Codec。

### Codec 不一致时改发全量

增量沿用基线全量的 Codec，所以 Manager 按（会话, subject）记下会话持有的基线 Codec。基线 Codec 是最近一次交付并结算的全量载荷的 Codec。增量不改它，空载荷的增量也不改，这一点和 `Decoder` 相同。

一份非空的非全量更新，Codec 和这个基线不同时：

- 不发这份增量。这个会话的订阅转回待快照，基线作废，subject 排进下一次 Flush。
- 会话收到当前状态的全量（`Reason = Resync`，带新 Codec），之后的增量按新 Codec 解。
- 同一份增量照常发给基线已经是新 Codec 的会话。

代价是这个会话晚一个 Flush 看到这次变化，并且多收一份全量。每次发生都计入 `entitysync_codec_resyncs_total{namespace}` 和 `ManagerStats.CodecResyncs`，并打一条限频 Warn，见 [OBSERVABILITY](OBSERVABILITY.md)。

Manager 不在 packer 注册或打包时拒绝换 Codec。Codec 只有打包之后才知道；换 Codec（比如载荷格式升级）本身是合法的；拒绝打包会让这个 subject 的同步停住。按会话判断，也只让真正持有旧 Codec 基线的会话多收一次全量。

这个计数正常是 0。仓库里的 packer（生成的 DAO packer、self_sync、demo）同一视图都只用一个 Codec。

### 客户端解码

增量信封不能单独解码，必须用有状态的 `entitysync.Decoder`，每个连接一个。

- `Decode(frameBytes)` 先过 `frame.Receiver` 的流校验（epoch、tick、基线），再按对象表解每个信封。
- 返回 `ReceivedFrame`：对象的 `SubjectID`、每个组件的 `SubjectSyncUpdate` 和线上字节数。
- 旧 epoch 或已收过的 tick 返回 `ErrStaleFrame`，跳过即可。其他错误之后，Decoder 只接受新的全量。
- 全量帧会先清空旧对象。

其他语言的客户端：

| 语言 | 入口 |
| --- | --- |
| C# | `SubjectUpdate.Decode(data, baseline)`，`EntityViews` 自动传上一次的更新 |
| C++ | `roost::sync_receiver`，按它的对象表传基线 |

### DAO 补丁的大小

DAO 同步 PB 的增量补丁不带 `entity_id`（生成的 `MarshalSyncDelta` / `MarshalSyncChanges`），只有全量带。`ApplySync*` 在增量上接受缺省的 0，带了不同的 ID 照旧拒绝，见 [DAO-SYNC-PROTOBUF](DAO-SYNC-PROTOBUF.md)。

一步移动的典型字节数，以 game-demo 主视野里玩家或怪走一步、只改 `pos_x` 为例：

| 部分 | 字节 |
| --- | --- |
| 帧头 | 10 |
| 对象头 | 4 |
| 组件头 | 4 |
| 信封 | 4 |
| DAO 补丁 | 8 |
| 合计 | 30 |

同一帧里每多一个对象，多 20 字节。

## 组帧与快照预算

组帧的最小单元是**完整的 EntitySync 更新包**，一个外层帧可以装多个完整的实体包。

- 对象数或字节上限不够时，下一个实体包整体放进下一帧，不会截断 payload。
- 单个包超过硬上限时明确失败。
- Transport 可以实现 `FrameSizeLimiter` 声明最大帧大小。AsyncTransport 适配器会自动转发单消息限制。自定义包装要扣掉自己的头部开销，并转发这个能力。

`ManagerConfig.SnapshotBudget` 限制每次 Flush 的快照，默认关闭：

| 字段 | 含义 |
| --- | --- |
| `MaxObjects` | 每次 Flush 的全量对象数 |
| `MaxBytes` | 每次 Flush 的实体包字节数 |
| `PerSessionObjects` | 每个会话每次 Flush 的全量对象数 |

- 它只延后还没建立或需要恢复基线的快照。增量（包括 full-dirty 更新）和 remove 不限流。
- 没发出的快照不结算订阅，下次捕获最新内容。会话和实体都会轮转。
- 字节预算不计外层帧头。单个实体超过软预算时，允许独占一次额度来保证进度。硬上限始终有效。
- 数量额度在捕获前筛选，字节额度在捕获后按实际包长检查。
- 它是快照的调度与准入预算，不是严格的 CPU 时间上限。
- 配置了 `ManagerConfig.Namespaces` 时，它只管没列出的命名空间，见下面“按命名空间分开计”。

## 异步传输的背压

`nettransport.AsyncTransportConfig` 里有两项总量限制，默认都关闭：

| 配置 | 含义 |
| --- | --- |
| `MaxResidentReliableBytes` | 全部会话排队与在途字节的总和 |
| `MaxReliableAge` | 从入队开始计算的总年龄 |

超出字节上限被拒，属于会话背压。超时会终止这个会话的发送、清理剩余队列，并通过 `OnError` 通知业务。异步失败要接到业务的会话关闭 / 重建流程上。不能丢掉旧增量后直接发送新增量。

## 按命名空间分开计（Namespaces）

地形这类对象多、全量大的命名空间，可以单独计上限和快照预算，不影响玩家和怪。`ManagerConfig.Namespaces map[string]NamespaceLimits` 给列出的同步命名空间单独计两样东西，没列出的命名空间沿用 `Limits.MaxObjects` 和 Manager 级的 `SnapshotBudget`。

| 字段 | 含义 |
| --- | --- |
| `NamespaceLimits.MaxObjects` | 一个会话可以同时持有的该命名空间对象数，必须为正 |
| `NamespaceLimits.SnapshotBudget` | 该命名空间单独的冷创建预算。零值表示不限快照，不继承 Manager 级预算 |

对象上限：

- 每一类各自计数。没列出的那一类仍是 `Limits.MaxObjects`，不会因为多列了一类而放宽。
- 会话的对象引用表合起来可以持有 `Limits.MaxObjects + Σ MaxObjects` 个，总数不超过 65535。

快照预算：

- 和 Manager 级预算、其他命名空间互不占额度。
- 每一路各自轮转会话与实体（游标、两类来源交替），各自计字节软上限和窗口。
- `ErrRetryLater` 中断准入时，每一路只给实际尝试过的会话计费，游标不会越过这一路计划里还没尝试的会话。

分类：

- 分类键是 subject 的 `Namespace`（codegen 的 `syncNamespace`），不是订阅来源。命名空间是对象自己的属性，一个对象经几个来源订阅，也只占一个引用、只属于一类。它同时也是客户端的分流键。
- 类别在登记时按状态的命名空间确定，`Rebind` 不会改变它。

超出一类的上限时，按下面[超额降级](#超额降级会话持有对象超过上限)处理：

- 只暂缓这一类放不下的新对象，不关会话。计数和告警会点名命名空间，没列出的那一类标签为 `*`。另一类照常。
- 这个命名空间所用 Interest 的 `AOIConfig.MaxVisible` 应不大于它的 `MaxObjects`，否则会一直在边界上暂缓、收紧。
- 同一 tick 先 remove 再 create，满额的类里换对象不算超限。Hold/Ready、关闭重开都从零计。退役时（remove-before-create）先归还名额。

帧与客户端：

- 每帧的对象数仍按 `Limits.MaxObjects` 切分，只有引用表的上限变成各类之和。
- 所以接收端照旧按 `Limits.MaxObjects` 配置，不需要知道总数：Go 是 `entitysync.Decoder` 的 `frame.Limits`，C# 是 `SyncFrame.Decode` 的 `maxObjects`。
- 客户端如果显式设置对象表容量（C# `EntityViews` 的 `maxObjects`，缺省 10000），不能小于各类之和。

不配置（nil）时，帧和没有这一项时逐字节相同。列出某个命名空间，也不会改变其他命名空间的任何字节。

实现在 `framework/sync/entitysync/namespaces.go`（类别与持有计数）和 `snapshot_budget.go`（`snapshotLane`，每一路一份额度、游标与待快照索引）。

game-demo 开了地形的场景是这样配的（`demo/internal/service/game/terrain_sync.go.tmpl` 的 `terrainNamespaceLimits`）：

- 玩家、怪、场景、建筑同在 `Limits.MaxObjects` 那一类，不限快照。普通场景这一类是 164，分区场景是 100。
- `terrain` 命名空间上限 64，每个会话每次 Flush 至多 4 个全量。

## 超额降级（会话持有对象超过上限）

一个会话能持有的对象数有上限：`Limits.MaxObjects`，或者某个命名空间单独配置的 `NamespaceLimits.MaxObjects`。超过上限时，Manager 不关会话，而是少同步一些对象给它。我们把这叫做**超额降级**。

Manager 一侧的实现在 `framework/sync/entitysync/over_limit.go`，Interest 一侧在 `framework/sync/entitysync/policy/interest_over_limit.go`。

### 新对象怎样准入

准入发生在捕获之后、发送预算和快照预算之前，也在组帧之前（`admitWithinLimits`）。Manager 按会话、按类别计算：

```
已持有 − 本轮 remove + 本轮新对象
```

不超上限时什么都不做，未超额会话的帧逐字节不变。

超出的那一类里，新对象按下面的顺序排队：

1. 钉住的订阅在前。
2. Profile 优先级小的在前。优先级取 `ProfilePriorities`，没配置的按 LOD 排。Interest 的距离档就是 LOD。
3. 实体 ID 小的在前。

排在前面、能放进空位的照常创建，其余本轮不创建。一个对象要么完整地在客户端上，要么完全不在，不会被截断。

没创建的订阅保持“待创建”，并标为**超额暂缓**。

几条细则：

- remove 先于 create 的规则照旧。同一 tick 里先腾出的位置算作空位。
- 只比较本轮捕获到的新对象。被快照预算、发送预算或持久化门槛挡下的对象不占位，之后到来时按当时的空位准入。

### 已持有的对象与钉住的订阅

已经持有的对象，Manager 不会主动挤掉。它不知道距离，挤掉还会在线上产生一次 remove / create 往返。新旧对象之间怎么取舍，由政策收到通知后自己退订。

唯一的例外是**钉住**的订阅，也就是用 `SubscriptionSource.SubscribePinned` 订阅的那些。`SelfView` 和 Interest 的 self（玩家看自己）都是钉住的。钉住的订阅放不下时：

- Manager 在同一类里挤掉优先级最低的未钉住对象：Profile 优先级最大的，同级时实体 ID 最大的。
- 同一帧里先 remove 再 create。
- 被挤掉的订阅转为暂缓，并带 `Evicted` 通知政策。

如果同一类里全是钉住的对象，钉住的订阅也只能暂缓，原因记为 `pinned_blocked`。这说明配置有错。

### 政策收到的通知

订阅来源通过 `SubscriptionSourceHooks.Deferred` 接收通知：

```go
Deferred func([]DeferredSubscription)
```

| 字段 | 含义 |
| --- | --- |
| `Session` | 被暂缓的会话 |
| `Subject` | 没有同步给它的实体 |
| `Namespace` | 计上限的那一类。`ManagerConfig.Namespaces` 里列出的命名空间名；没列出的那一类是空串 |
| `Evicted` | 为真时，这是已持有的对象为钉住的订阅让位，刚被移除 |

通知在下一次政策阶段按来源分批交付。时机是释放和重新提交之后、各政策 `Apply` 之前。

订阅进入暂缓时通知一次。之后只要还在暂缓，大约每 1 秒（`overLimitRenotifyInterval`）再通知一次。政策让出的位置可能被别的对象占了。政策退订的也可能是还没捕获的订阅，这在快照预算下很常见。只通知一次，系统会停在“想要的比放得下的多”上。

### 暂缓的订阅怎样恢复

暂缓中的订阅：

- 不参与捕获。
- 不进快照预算索引，`PendingSnapshots` 不计它。
- 不让 `Drain` 等待。

会话的这一类出现空位时，`releaseOverLimit` 按同样的顺序放回能放下的那几个，下一次 Flush 重新准入。“出现空位”指这个会话的帧准入后，持有数低于上限。

`HoldSession` 会把持有数从零算起，暂缓的订阅全部放回。会话 Ready 后按同样的顺序重新准入，钉住的排最前。

暂缓的订阅都是政策持有的订阅。所以即使政策不收紧，它们也不会无界增长。

### 各政策怎样应对

| 政策 | 超额时的行为 |
| --- | --- |
| `Interest`（有距离） | 收紧该玩家视野的可见上限，从最远的开始退订，最终可见集是按距离选出的最近 N 个。细节见下文 |
| `Group` / `Direct` / `GroupView`（无距离） | 不收紧，不登记回调。订阅暂缓，会话照旧；有空位时按 Profile 优先级、实体 ID 恢复 |
| `SelfView` 与 Interest 的 self | 钉住，永不暂缓 |
| `AOICluster` | 不接这条回馈 |

#### Interest 收紧

Interest 收到通知后收紧这名玩家某个空间视野的可见上限，从最远的成员开始退订。腾出来的位置由 Manager 换成最近的暂缓对象。

每条通知要求这名玩家在一个空间视野里腾出一个位置。选哪个视野，按这个顺序：

1. 这对 pair 所在、只挂给这名玩家的空间视野。
2. 玩家的主视野。
3. pair 所在的共享空间视野。收紧它会让挂接它的其他玩家一起少看。

关系视野、块覆盖和 self 没有距离，不收紧。只来自它们的 pair，由主视野让位。

离开视野的成员，只有在这名玩家已经没有别的来源持有它时，才算腾出了位置。别的来源包括块覆盖、关系视野、别的空间视野和 self。所以上限会从最远的成员开始一直往下减，直到要的位置都腾出来，或者上限减到 0。

上限减到 0 仍不够时，说明无距离的来源本身就超过了会话上限。剩下的订阅留在 Manager 的超额暂缓里，有空位时再恢复。

#### Interest 放宽

每次结算先在当前上限内补位。成员离开后腾出的名额立即给次近的目标。

收紧后冷却 1 秒。冷却到期时：

- 如果补位之后可见数仍低于上限，说明上限已经不起作用，就撤掉它，回到 `MaxVisible`。
- 否则上调一档。一档是 `MaxVisible` 的 1/8，至少 1。没有配 `MaxVisible` 时按当前上限的 1/8 算，至少 1。上调到 `MaxVisible` 就撤掉。

滞回规则：上调之后冷却期内又收到通知，冷却期加倍，最多 32 秒；上调之后安然度过冷却期，冷却期减半，不低于 1 秒。所以拥挤持续时，上限停在边界附近，试探越来越稀；拥挤散去后，上限直接撤掉。

试探失败只是 Manager 内部的一次暂缓：新进入的目标还没创建就被退订了，不会产生线上流量。

### 观测超额降级

| 名称 | 类型 | 含义 |
| --- | --- | --- |
| `entitysync_over_limit_deferred_total{namespace, reason}` | 指标 | `reason` 为 `deferred`（新对象暂缓）、`evicted`（为钉住的订阅让位）、`pinned_blocked`（钉住的也放不下）。没列出的那一类 `namespace` 为 `*` |
| `entitysync_over_limit_waiting{namespace}` | 指标 | 此刻处于暂缓的订阅数，进程内各 Manager 按 `namespace` 加总。没列出的那一类 `namespace` 为 `*` |
| `ManagerStats.OverLimitWaiting` | 统计 | 此刻处于暂缓的订阅数，各类之和 |
| `ManagerStats.OverLimitDeferred` | 统计 | 累计暂缓的新对象数 |
| `ManagerStats.OverLimitEvicted` | 统计 | 累计为钉住的订阅让位的已持有对象数 |
| `CheckHealth` | 健康检查 | `OverLimitWaiting > 0` 时降级，消息带 `over_limit_waiting=N` |
| `entitysync: a session is over its object limit …` | Warn 日志 | 每个 Manager 10 秒至多一条，带被省略的次数 |
| `entitysync_interest_over_limit_total{action}` | 指标 | Interest 的动作：`tighten`、`raise`、`lift`、`untightened`（找不到可收紧的视野） |
| `entitysync_interest_limited_views` | 指标 | 整个进程里此刻收紧着的空间视野数 |

`AuditStats` 会遍历订阅，重新数出 `OverLimitWaiting`，可以用来核对增量计数。

正常情况下这些值都是 0。持续不为 0，说明政策的上限和会话上限不匹配。政策的上限是各空间视野 `MaxVisible` 之和，加上关系视野和自身可能带来的目标数。

超额不会让会话丢失。`SessionLost` 的原因只有 `push_refused`、`too_large`、`encode_failed` 三种。编码时如果出现持有上限错误，只可能是内部不一致，归入 `encode_failed`。

## 容量与观测

### 容量配置

| 配置 | 缺省 | 含义 |
| --- | --- | --- |
| `ManagerConfig.MaxSubjects` | 65536 | Manager 可注册的 subject 数 |
| `ManagerConfig.MaxSessions` | 65536 | Manager 可同时打开的会话数 |
| `ManagerConfig.MaxSubscribersPerSubject` | 1024 | 一个 subject 的订阅者上限 |
| `Limits.MaxObjects` | 100 | 一个会话可持有的 subject 数。配置了 `Namespaces` 时，只管没列出的那一类 |
| `ManagerConfig.Namespaces[名].MaxObjects` | 无，必须为正 | 列出的命名空间各自的持有上限 |

`MaxSubscribersPerSubject` 的规则：

- 只拦新会话的订阅。同一会话已被别的来源订阅时不受限。
- 已退订、但 remove 还没交付的订阅者仍然占位。
- 钉住的订阅不受它限制，比如 Interest 的 self 和 `SelfView`。所以一个 subject 的订阅者最多会超出钉住订阅的个数。
- 被拒的次数计入 `ManagerStats.SubscriberLimitRefused` 和 `entitysync_subscriber_limit_refused_total`。

Interest 和 GroupView 按槽快照判断何时可以重试：新会话等空位，已有会话直接合并来源。最终都以 Manager 的订阅结果为准。

`Subscribe` 不会因为 `Limits.MaxObjects` 拒绝订阅。超出时按上一节的超额降级暂缓放不下的新对象，会话不关。持有量仍应由业务用政策的上限压在会话上限以内，比如 `AOIConfig.MaxVisible`。超额降级只是兜底。

### 会话丢失

`ManagerConfig.SessionLost` 收到的原因总是 `*SessionLoss`。`Err` 是原错误，`LossReason(cause)` 取出低基数的分类：

| 分类 | 含义 | 接入层怎么办 |
| --- | --- | --- |
| `push_refused` | 传输拒收了这一帧 | 不用再断。`PushPlayerFrame` 在拒收时已经断开了玩家，或者玩家本来就没有连接。`DisconnectLostPlayer` 遇到这个原因什么都不做 |
| `too_large` | 单个实体包超过 `MaxFrameBytes` / `MaxComponentBytes` | 用 `wiring/selfsync.DisconnectLostPlayer` 断开该玩家 |
| `encode_failed` | 其他编码错误 | 同上 |

后两种情况下帧没有交给传输，连接并没有拒收任何东西，只是同步会话已经没了。所以会话 ID 就是玩家 ID 的 Manager 要用 `DisconnectLostPlayer` 断开该玩家。自身视图会自动接上这一步，game-demo 场景也调用它。客户端重连后，从新 epoch 的全量开始。断开次数计入 `player.sync.session_lost_disconnect.total{reason}`。

`SessionLost` 回调在 Flush 的推送阶段调用，里面不能阻塞，也不能调用 Flush。

### 统计与健康检查

`Stats()` 读取增量维护的计数。`AuditStats()` 逐项遍历订阅，用于低频诊断。

`CheckHealth()` 的判定：

| 状态 | 条件 |
| --- | --- |
| Fail | Manager 已关闭，或 subject、会话数已满 |
| Degraded | subject 或会话数达到上限的 80%，或有超额暂缓 |
| OK | 其他情况 |

相关指标：`entitysync_frames_admitted_total`、`entitysync_sessions_lost_total`、`entitysync_durability_gate_deferred_total`、`entitysync_over_limit_*`。

## 停止与关闭

- `Start(ctx)` 的 context 取消时，周期 Push 随之取消。
- `Stop(ctx)` 取消周期循环，循环退出后用本次的 context 做最后一次 Flush。
- 停止还没完成时，`Start` 返回 `ErrManagerStopping`，不会启动第二个循环。
- 等待 Flush 的门闩可以取消。
- `Close(ctx)` 超时后保持 closing 状态：拒绝新注册、开会话和 `Start`，可以再次调用 `Close` 完成清理。
- Transport 必须响应 Push 的 context。不响应的传输无法被强制终止。

## Profile 配置

字段白名单、显式优先级和 Interest 的来源视图怎么配，见 [Sync 设计与使用](guide/04-sync.md) 的“谁看见谁：视野”一节。线格式不承诺兼容旧版本。Block 空间组织见 [Interest Block AOI](INTEREST-BLOCK-AOI.md)。

## 基准测试

基准测试在 `framework/sync/entitysync/benchmark_test.go` 和 `framework/sync/entitysync/policy/benchmark_test.go`，例如 `BenchmarkManagerFlush`、`BenchmarkAOIBatchRecompute`：

```sh
go test -run '^$' -bench . ./framework/sync/entitysync/...
```

## 限制

### 接入与同步节奏

- 周期类型的同步不是硬实时：实际交付还受 tick 粒度、持久化门槛、预算和网络影响，要求严格时限的实体类型不要配成周期。
- 周期内的即时快照会推进版本，让下一次周期捕获改发全量；新玩家频繁进入编辑热点时全量会变多，上线前单独测量带宽。
- 同一拍里大批对象变脏会集中到期，周期调度没有时间轮；扫描和唤醒成本要先测量再优化。
- 周期类型积累 1 秒的变化可能超出 DAO 变化树预算、触发整树回退；状态同步只交付最终值，需要逐个操作的事件请走别的通道。
- Drain / Stop 跳过周期等待，但不承诺客户端一定收到。
- 只调用 `BindSyncProducer` 不算接入提交，Manager 收不到提交捕获；正式启动必须用 `NestOptionWithEntitySync` 或 `NestSyncObserverProvider`。
- 一个 Nest 只有一个 EntitySync 观察者位置，和 EntitySyncSetup / self_sync 同时再给一个观察者会返回 `ErrEntitySyncObserverConflict`；要加政策就装到 Mod 自己的 Manager 上。

### 组视图（Groups）

- `Groups` 只能装在 self_sync 的 Manager 上；没打开 self_sync 的进程改用 `Group`，并自己开关会话。
- `Groups` 的离线成员每个政策阶段都要复查一次（一次 `SubscribeStamped` 失败返回），成本和有离线成员的组的成员数成正比。
- `Groups` 的成员关系不持久，进程重启后不会自动恢复；业务要在玩家重新连接时再 `Join`。

### 线格式与客户端

- 同一视图的 packer 换 Codec 时，持有旧 Codec 基线的会话会晚一个 Flush 看到变化并多收一次全量；`entitysync_codec_resyncs_total` 持续不为 0 时检查 packer。
- 客户端显式设置的对象表容量（C# `EntityViews` 的 `maxObjects`）小于各命名空间上限之和时，超出容量的 create 会让解码抛 `InvalidDataException`；配置了 `Namespaces` 就要相应调大。

### 容量与超额降级

- 超额降级只是兜底：各空间视野的 `MaxVisible` 之和加上关系视野和自身的目标数超过 `MaxObjects` 时，玩家会在边界上反复少看几个对象，请把政策上限压在会话上限以内，视野多时一并调大 `MaxObjects`。
- Manager 不会挤掉已持有的对象，所以 `Group`、`Direct`、`GroupView` 这类无距离政策超额后，新对象只能一直等到有空位才出现在客户端。
- `AOICluster` 不接超额回馈，超额时不会收紧，放不下的新对象只能等空位。
- 同一类里全是钉住的对象时，新的钉住订阅也会被暂缓（`pinned_blocked`），这是配置错误，需要调大该类的 `MaxObjects`。
- 钉住的订阅不受 `MaxSubscribersPerSubject` 限制，一个 subject 的订阅者数最多会超出钉住订阅的个数。

### 传输、会话丢失与停止

- 异步传输超出 `MaxReliableAge` 会终止该会话的发送；业务要把 `OnError` 接到会话关闭 / 重建流程，不能丢掉旧增量后直接发新增量。
- `too_large` 或 `encode_failed` 的原因一直存在时（例如某个实体始终超过帧上限），玩家会被反复断开、重连，框架不防风暴，请用 `player.sync.session_lost_disconnect.total` 和 Warn 日志发现它并修正数据。
- `Stop` 超时返回时后台传输未必已经退出；传输不响应 Push 的 context 时无法被强制终止。
