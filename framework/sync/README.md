# framework/sync

roost 的同步块，做两件事：把服务端的实体状态发给客户端，在服务之间传状态。它和 Nest 调度、DataEngine 一起是 core 的三块基础。

这个目录自己没有 Go 文件，你 import 的是它下面的包。所以不存在叫 `sync` 的包，不会和标准库冲突。

## 开启实体同步

用 `wiring/nest` 的 `NewModWithEntitySync` 装配 Nest Mod，然后在部署配置里选同步模式：

```yaml
sync:
  entity:
    mode: on_change
    interval: 50ms
```

| 键 | 默认值 | 作用 |
| --- | --- | --- |
| `sync.entity.mode` | `periodic` | `periodic` 按周期合并发送，`on_change` 在提交后唤醒发送 |
| `sync.entity.interval` | `50ms` | 周期检查的间隔。on_change 下它是兜底周期，也是快照预算的窗口 |
| `sync.entity.on_change_batch_window` | `0` | on_change 首次唤醒后的固定合批窗口，`0` 表示立即处理。只有 on_change 能设非零值 |
| `sync.entity.max_frozen_bytes` | 64MiB | on_change 保留的冻结内容字节上限 |

这四个键对应 `entitysync.ManagerConfig` 的 `Mode`、`Interval`、`OnChangeBatchWindow`、`MaxFrozenBytes`。配置文件里写了就覆盖 `EntitySyncSetup.Config` 的同名字段。`interval` 和 `max_frozen_bytes` 写 0 不覆盖，`on_change_batch_window` 写 0 也会覆盖。`EntitySyncSetup.Configure` 最后执行，可以再改。

登记实体、打开会话、订阅的写法见 [Entity Sync](../../docs/framework/ENTITY_SYNC.md)，整块的设计和用法见 [Sync 指南](../../docs/framework/guide/04-sync.md)。

## 选包

| 方向 | 包 | 用途 |
| --- | --- | --- |
| 服务 → 客户端 | `entitysync` | 实体复制的机制。一个进程一个 `Manager`，管全部 subject 和会话。subject 自己持有订阅者，Manager 按会话组帧、逐帧准入，分 prepare 和 commit 两个阶段。支持 held / ready 会话和持久化门槛 |
| | `entitysync/policy` | 决定谁订阅谁。`Interest` 按视野，分空间视野和关系视野，玩家与视野多对多。`Group` 全员互见，`Direct` 显式绑定。政策只调 `Subscribe` / `Unsubscribe` |
| | `frame` | 帧格式：`Frame` 的 `Encode` / `Decode`、对象和组件 delta、`Limits`。不知道会话和传输 |
| | `nettransport` | 传输：UDP / KCP / QUIC、AEAD、`SessionID`、`AsyncTransport`。`AsyncTransport` 给 entitysync 用，每个会话一条有界的可靠队列，只有这一条通道。不可靠 datagram 直接走协议传输的 `DatagramSender`，lockstep 就是这么用的。不知道帧里有什么 |
| | `lockstep` | 帧同步，转发的是输入帧。它和状态同步是并列的两种模型，共用 `nettransport` |
| 服务 ↔ 服务 | `syncbus` | 总线契约：`ISyncBus`、`Subscription`、`DeliveryIDs`、`PatchSyncer`。`Subscription.Unsubscribe(ctx)` 会等在途回调排空 |
| | `syncbus/driver` | 两种实现：NATS 至多一次，JetStream 持久并确认。`wiring/syncbus` 的 `SyncBusMod` 按配置键 `syncbus.transport` 二选一，默认 `nats` |
| | `syncbus/mirror` | 总线上的副本复制器，消息是 `Envelope`，分 upsert 和 delete。`cache.ReplicaSyncer` 和 `remoteentity` 的快照发布用它 |
| 通用 | `syncstream` | 有序状态流：序号、有界重放历史、确认，以及何时退回全量快照。同包的 `Publisher` 经 `syncbus` 发布，`gameplay/skill` 用它 |
| | `chunksync` | 把已提交的区域对象状态编码成基线和增量。调用方交入不可变的已提交快照，`gameplay/physics` 用它 |

**subject** 指一个实体的同步状态（`entity.SubjectSyncState`），**会话**指一个接收端，**政策**指 `policy` 包里那些决定订阅关系的类型。

块内的依赖只有一个方向：

```
policy → entitysync → frame
                    → nettransport ← lockstep
syncbus/mirror → syncbus ← syncbus/driver
syncstream → syncbus
```

`chunksync` 不依赖块内的其他包。`entitysync` 还依赖块外的 `framework/entity`，`policy` 还依赖 `infra/base/spatial`。

常和这一块一起出现、但放在块外的有三处：`framework/entity/subject_sync.go` 是同步的内容层，归实体。`infra/base/spatial` 是几何基建。`framework/remoteentity` 是跨服实体协议。

## 读实体复制的源码

按这个顺序读 `entitysync`：

1. `manager.go`：配置、登记和生命周期。
2. `subscriptions.go`：会话和订阅。
3. `flush.go`：捕获、准入、重试和提交。
4. `session.go`：引用分配和编码。

`subject.go` 保存订阅意图，`session.go` 保存客户端已经收到的状态。这两件事分开记。

## 选同步模式

| 模式 | 什么时候发 |
| --- | --- |
| `ModePeriodic`，默认 | 每个 `Interval` 检查一次脏数据，合并发送 |
| `ModeOnChange` | handler 在锁内冻结内容，解锁并且提交确认之后唤醒同步循环 |

两种模式共用同一条交付流水线。Nest option、wiring 配置、生成 DAO 的变化收集、`Interest` 的事实队列都接在这条流水线上。

停机时，等生产者停下来再调 `Drain(ctx)`，它会排空已经登记的同步工作。

视图（profile）用生成 DAO 的字段名定义白名单。一个会话经多个来源订阅同一个对象时，Manager 按来源选一个视图发送：`ProfilePriorities` 里数值小的优先，没配置的按 LOD 排序。同一次捕获共享打包，保留版本链。

## 撤回和重新登记 subject

### 回滚事务里新建的实体

事务里新建的实体被回滚或拒绝时，Nest 通过可选接口 `entity.SyncSubjectRetractor` 调 `Manager.RetractSyncSubject` 撤回它。效果和 `Unregister` 相同，只撤同一个状态对象的登记：

- 还没持有对象的订阅直接移除。
- 已经持有对象的会话先收到 ObjectRemove。
- 退役完成之前，同 ID 再 `Register` 会返回 `ErrSubjectRetiring`。

已退役 subject 的状态在捕获期间关闭，不算 Flush 失败。

### 退役完成后登记同一个 ID

玩家离开后在同一个 tick 内重连，就会遇到“旧 subject 还在退役，新状态要登记”。这时用 `RegisterAfterRetirement(state, done)`：

- subject 不在退役中：等同 `Register`，返回 `queued=false`，`done` 不会被调用。
- subject 在退役中：返回 `queued=true`。登记排在最后一个 remove 交付的同一步，或者最后一个订阅者会话关闭的同一步。
- `done` 恰好报告一次：`nil` 表示已登记，另外两种结果是 `ErrRegistrationCancelled` 和 `ErrManagerClosed`。
- 每个 subject 最多排一个。后到的替换先到的，再次 `Unregister` 会取消排队。
- 退役期间对它的订阅仍然被拒绝，客户端总是先收到 remove 再收到 create。

`done` 在 Manager 的调用路径上执行，不持锁。不要在里面阻塞，也不要在里面调 `Flush`。

### 恢复被卸载实体的订阅者

实体被仅内存卸载时，状态立即关闭，subject 保持登记。仅内存卸载走 `entity.ManagerAccess.Unload`，来源有两种：Remote 持久拒绝后的实例，以及 DataEngine 的运维命令 `entity.unload`。

`NewModWithEntitySync` 会自动接好 `ManagerAccess.ConfigureUnloadResync`，之后的流程是：

1. `Manager.SubjectAwaitsReload` 报告“状态已关闭，且仍有非 leaving 的订阅者”。没有订阅者就不重载。
2. 框架在 Nest 业务池之外从权威重载实体，然后 `Rebind`。订阅者收到同一个对象的权威全量。
3. 权威里没有它、有界重试用尽或重载队列已满时，`RetractUnloadedSubject` 退回 remove。它只在 subject 仍停在关闭状态时生效，语义同 `Unregister`。
4. 退役完成前实体又被加载时，`Rebind` / `Register` 会排到退役完成后登记，并返回 nil。机制和 `RegisterAfterRetirement` 相同。

第 4 步的排队位和业务的 `RegisterAfterRetirement` 共用。卸载退役中业务来登记，同样返回 `queued=true`，`done` 恰好报告一次，后到的替换先到的。

重载的并发数、每个实体的尝试次数和队列长度用 `nest.unload_resync.workers`、`attempts`、`queue_capacity` 配置，默认 4、5、4096。

### 让政策重新提交被撤销的订阅

第 3 步退回 remove 时，订阅也被撤销了。来源登记了重新提交回调的订阅可以恢复。登记方式是 `NewSubscriptionSourceWithResubmit`，或者 `NewSubscriptionSourceWithHooks` 的 `Resubmit`。`policy.Interest`、`Group`、`Direct` 都登记了。

- 同 ID 重新登记后，Manager 在下一次 Flush 的政策阶段把这些订阅交还给政策，类型是 `RetractedSubscription`。
- 政策按自己的判定重新提交。仍持有的 pair 恢复可见，订阅者先收到 remove，再收到新对象的 create。缺席期间已经释放的 pair 不恢复。各来源互相独立。
- 重新登记之后、重新提交交付之前，新 subject 又被撤销时，还没交付的记录回到撤销表，下一次登记再交还。交付中、政策还没订阅上的记录同样处理。同一来源、会话、subject 只留一条。

### 清理被框架丢掉的订阅

会话关闭（`CloseSession` 或传输失败）和业务 `Unregister` 会丢掉来源的订阅。用 `NewSubscriptionSourceWithHooks` 登记 `Released` 回调，Manager 会在下一次政策阶段通知政策，类型是 `ReleasedSubscription`。同一阶段里，释放通知先于重新提交。上一小节的卸载撤销不算释放。

通知带着释放时刻的戳 `ReleasedSubscription.Stamp`。政策只删除 `SubscriptionSource.SubscribeStamped` 返回的戳比它小的簿记，那些是通知所指的那一次会话打开、那一次登记里做的订阅。通知途中在重开的会话或重新登记的实体上做的订阅戳更大，要保留，即使它随后被卸载撤销、正在等重新提交。

`policy.Direct` 就是这样删除绑定的，所以绑定表的大小等于活跃绑定数。

## 打开和恢复会话

传输实现了 `SessionLifecycle` 时，`OpenSession` 在 `SessionOpened` 成功之后才发布会话。它可能返回两种可以重试的错误，两种情况下都没有创建会话：

| 错误 | 含义 |
| --- | --- |
| `ErrSessionClosing` | 同 ID 的旧发送还没退出 |
| `ErrSessionOpening` | 同 ID 的另一次打开还没确认 |

用 `SessionOpenRetryable(err)` 判断这两种错误。`OpenSession` 自己不等待，重试的退避由你安排在 Nest 业务池之外。demo 的 scene 从 25ms 起翻倍，上限 1s，最多 8 次。

Hold、Ready、Close 按会话实际的订阅处理，包括待全量和待 remove 的关系，不会逐会话扫描全服实体。编码引用表以成功交付为准。关闭后用同一个 ID 重开是新的 lifetime，不继承旧订阅。

## 用快照预算限制冷创建

`ManagerConfig.SnapshotBudget` 默认关闭。它只限制客户端还没持有的对象的创建，下面叫冷创建：

- 现有对象的全量视图替换和补发不占额度。它们仍受帧硬上限、冻结内存和传输背压约束。
- Hold / Ready 清空引用之后重新创建对象，仍然要额度。
- 恢复类别指同一个会话 lifetime 里的 Hold / Ready。Close 再 Open 算新入场。

额度的窗口：

- periodic 每次 Flush 重新计算预算。
- on_change 在同一个 `Interval` 窗口内共享额度。额度用完后，剩下的快照需求等下一个窗口。业务变化、退订的 remove 和新订阅仍然可以即时触发。同一窗口内不重复冷捕获，已有对象的更新不受影响。
- 窗口按固定的 `Interval` 边界轮转。晚醒不推迟后面的边界，空闲窗口不积攒额度。

计费按实际尝试，不按计划预留：

- 开始 Push 的会话按这一批的冷创建计费，被 `ErrRetryLater` 拒收也算。
- 编码失败、提前取消、已失效和没轮到的会话不扣费。
- 成功的帧前缀单独结算，不因为后面的帧失败而倒退。

发送顺序：

- 有冷创建计费的会话按计划顺序先 Push。轮转游标只推进到按计划顺序实际尝试过的前缀，不越过没尝试的会话。
- 这一批只有增量或删除的会话排在后面，按会话 ID 升序尝试。上一轮被 `ErrRetryLater` 拒收时，这部分从被拒的会话开始轮转。
- 传输返回 `ErrRetryLater` 时，这一轮从被拒的会话起不再推送。被拒和其后没尝试的会话内容里的 subject 作废捕获，保留脏状态。已经交付给每个拿到它内容的会话的 subject 照常提交。

设了字节预算（`MaxBytes`）时：

- 字节预算挡住第一个候选后，后面的小包不能插队。会话内按快照意图的入队顺序排，合法的大对象可以独占下一次额度。
- 准入前按上次捕获的大小预判，大小未知时按最小大小。预判放不下的候选和它后面的候选都不捕获，所以被挡的对象不会在每个等待窗口重复打包。
- 准入仍按当轮最新冻结内容的实际编码计算，periodic 和 on_change 相同。

用 `Stats()` 观察预算等待：

| 字段 | 含义 |
| --- | --- |
| `Pending` | 待处理的 subject 数，包含在等预算的 |
| `PendingSnapshots` | 待基线的订阅数，包含 held 会话的 |
| `WaitingSnapshotSubjects` | 在等预算的 subject 数 |
| `OldestSnapshotWait` | 等得最久的一个已经等了多久 |

`Stats()` 读增量计数和等待链表，不遍历订阅。需要逐项核对时用 `AuditStats()`，它会完整遍历。周期观测只要计数时用 `Counters()`。

## 记录阶段诊断

创建一个 `SyncTrace` 交给 `ManagerConfig.Trace`，就会开启有界的阶段记录。默认是 nil，不记录。

```go
trace, err := entitysync.NewSyncTrace(262144) // 容量 1 到 1048576
if err != nil {
	return err
}
config.Trace = trace // config 是 entitysync.ManagerConfig

// 定期取走记录，然后在锁外写文件
events, overwritten := trace.Drain()
```

`Drain()` 返回独立副本和这段时间被覆盖的条数。事件用 `SubjectID` / `Version` 关联内容，用 `Session` / `Lifetime` / `Epoch` / `Tick` 关联交付。字段为零表示那个阶段还没赋值。记录里没有 payload。传输装配方可以用 `Record` 补充发送阶段。

冷基线另有三个事件：

| `Stage` | 什么时候记 |
| --- | --- |
| `baseline_requested` | 会话需要一个它还没持有的对象的基线。`Snapshot` 字段为真表示请求来自 held 会话的恢复集合 |
| `baseline_cancelled` | 订阅的最后一个来源退订 |
| `session_reset` | `HoldSession` 重置了会话 |

AOI 压测工具自带这项记录：给 `./scripts/perf/sync-aoi.sh` 加 `-trace-capacity=262144`，每个样本目录会多出 `trace.jsonl`。再运行 `python3 scripts/perf/sync-trace.py <sample-N目录>` 做离线分析。

## 测试和基准

```sh
go test ./framework/sync/...
./scripts/perf/sync.sh
```

`syncbus/driver` 里连真实 NATS 的用例要设 `ROOST_DATAENGINE_IT_NATS_URL`，没设时跳过。

`sync.sh` 在仓库根目录运行，只跑 CPU 和内存微基准，不需要 broker 和网络客户端。它用环境变量调参：

| 变量 | 默认值 | 作用 |
| --- | --- | --- |
| `ROOST_PERF_BENCH` | `.` | 传给 `-bench` 的过滤表达式 |
| `ROOST_PERF_COUNT` | `5` | 传给 `-count` |
| `ROOST_PERF_BENCHTIME` | `1s` | 传给 `-benchtime` |
| `ROOST_PERF_CPU` | `1` | 传给 `-cpu` |
| `ROOST_PERF_LABEL` | 当前时间 | 结果文件名，只能用字母、数字、下划线和连字符 |
| `ROOST_PERF_OUTPUT` | 仓库内的默认目录 | 结果输出目录 |

## 限制

- `Interval` 默认的 50ms 是脏数据的合并检查周期，不含执行、网络和重试耗时。算端到端延迟时要把这些另外加上。
- 快照预算是软预算，不是任意滑动窗口上的严格带宽上限。它不能代替总带宽限制和队列背压。
- 20Hz 的恢复窗口不保证冷对象创建在 50ms 内到达客户端。排队和传输的耗时要单独计入。
- `Stats()` 和 `AuditStats()` 的各项计数分别读取。要精确比对两者，请在生命周期静止时做。
- `Drain(ctx)` 只排空 Manager 里登记的工作，不保证客户端已经收到字节。传输队列要由它的拥有者自己排空。
- `Manager.Subscribe` 和普通 `NewSubscriptionSource` 的订阅在卸载撤销后不会恢复。需要恢复的订阅请用登记了重新提交回调的来源。
- `SubscriptionSource.Holds` 只报告当前值，被撤销、正在等重新提交的新订阅此刻为假。判断释放通知是否过期请比较戳，不要用 `Holds`。
- `done`、`Resubmit`、`Released` 这些回调在 Flush 或 Manager 的调用路径上执行。不要在里面阻塞，也不要调 `Flush`，需要做重活时交给自己的 goroutine。
- 阶段诊断会影响性能，只在排查时打开。缺失或被覆盖的记录不能当成零等待。
- 阶段诊断记不到客户端的接收时间，这个要客户端自己记。`baseline_requested` 只表示请求，客户端可能还没收到。恢复集合里的实体后来离开可见范围，也不算接收成功。
