# Remote Entity 生产协议

Remote Entity 是有权威写入和版本的共享实体，比如一个被多个游戏进程使用的公会。它的写仍然走 Nest 事务和 DataEngine 的持久链路。这篇讲一笔 Remote 写从准入到发布的完整协议：校验哪些版本、在 Mongo 里写什么、outbox 由谁发布、独占和共享两种模式怎么准入。实现自定义存储后端、排查 Remote 写的超时或冲突、规划实体服务的多实例部署时读它。

所有 Remote 写只走一条链路：

1. Nest 声明目标实体。
2. 按全局顺序依次取得 write gate、ownership read lock 和分布式 lock。
3. 在 Entity mutex 内冻结 commit。
4. 写 WAL，或同步执行 Mongo transaction。
5. 发布 snapshot 和 outbox。
6. ACK dirty。
7. 释放 fence。

## 一致性向量

每次提交同时校验四个维度，它们各管一件事，不能混用：

| 维度 | 规则 |
| --- | --- |
| `StateVersion` | 必须严格等于 `base+1` |
| `MarkerEpoch` | ownership 代际，只能前进 |
| `RouteEpoch` | route 代际，只能前进 |
| `LockFence` | 只在共享模式参与权威校验。每次写许可分配一个，shared write 必须带非零值 |

`TransactionID` 是幂等键。

独占写不取写许可。它提交里的 `LockFence` 是实例版本向量沿用下来的值，投影不校验它，见[独占写准入](#独占写准入)。

## 存储事务

`framework/remoteentity` 的 `MongoCommitter` 在同一个 Mongo transaction 里完成下面四件事。接线入口是 `wiring/remoteentity` 的 `WithMongoStorage`。

1. 对 entity meta 做 CAS：`_ver == BaseVersion`，所有权代际 `_owner_epoch`、`_owner_route` 一致。共享模式另外校验 `_grant_fence` 和 `_grant_token`，见[独占写准入](#独占写准入)。
2. 写全部 DAO full document mutation 或 delete target。
3. 写权威 snapshot。
4. 写 transaction receipt 和待发布的 outbox。

多实体写要求后端实现 `IRemoteAtomicBatchCommitter`。不支持时直接 fail-fast，不会退化成逐个实体提交。

删除 commit 必须带完整的 `RemoteDataDelete` 集合。这个集合由 codegen 自动生成。

### 在 Remote handler 里发 effect 或启动 saga

Remote 实体的 handler 里可以调 `nest.Emit` 或 `saga.EmitStart`。Emit 会把 memory 升到 strict，effect 和 Remote 写进同一条 WAL 提交记录：

- 投影时两者一起进 Mongo，和 DataEngine 投影是同一个事务。
- outbox 在投影之后各发布一次。
- handler 失败时两者都不提交，也不发 effect。

原生 saga 步骤仍然不能写 Remote 实体，见 [SAGA](SAGA.md) 的“原生步骤执行契约”一节。这里说的是 Remote handler 启动 saga 或发 effect。

### 装配存储后端

框架只接受完整的 `IRemoteEntityBackend`，通过 `IRemoteEntityManager.SetBackend` 一次注入。load、原子 batch commit、snapshot loader、outbox 缺任何一项，编译期就会报错。

组合方式是 `remoteentity.NewBackend(loader, remoteentity.NewMongoCommitter(...))`。业务只实现 `LoadRemoteEntity`。在 Wiring 里由 `WithMongoStorage(loader)` 装配，没有 `NewMongoBackend` 这个函数。

### 绑定 DAO 库名映射表

DAO 的库名映射表只交给 DataEngine 一次，放在 `engine.MongoStoreConfig.Databases`：

- 用 wiring 时，由 DataEngine Mod 冻结后传入。
- 自建装配时，用 `dataengine.NewDatabaseMap` 合成。

`engine.Assemble` 或 `MongoStore.SetRemoteProjection` 接上 Remote 投影时，会把同一张表自动绑给 `Backend` 和 `MongoCommitter`。这两者都实现了 `dataengine.DatabaseMapBinder`。如果 Remote 存储已经绑了另一张表，接线报错，不会覆盖。

没有绑表时，两边都拒绝读写带库名的 DAO 文档，返回 `dataengine.ErrDatabaseMapNotBound`。

如果 Remote 要在接上投影之前就写 DAO 文档，比如启动时先恢复上一轮没完成的提交，先调 `Backend.BindDatabaseMap` 绑同一张表。

## WAL 与 outbox

Nest WAL 用 codec 7 持久化完整的 RemoteCommit，包括 mutation、delete、snapshot 和 invalidation。

Async handler 在 WAL admission 之后就返回。write gate 由 finalizer 持有，直到 backend status 确认才释放。

坏事务只检查一次，然后退避重新排队，不会独占 worker。

一笔提交的状态这样推进：

1. Mongo transaction 先把事务标记为 `Applied`。
2. 唯一的 `RecoverOutbox` 协调者负责快照和复制发布，成功后标记 `Committed`。

投影只做持久提交并唤醒 outbox。finalizer 只做确认和释放，自己不发布。

`ApplyRemoteCommits` 成功只说明回执已经持久。需要等发布确认的调用者要等 `FlushRemoteTransaction`。

memory、strict、pipelined 的回复和写额度释放，都不会因为事务已经 `Applied` 而提前。

### outbox 发布归属

每个进程的协调者都会扫描共享 outbox 里全部 `Applied` 的提交。但等待发布结论的 tracker 只在写者进程里，包括 strict 写的确认和延迟收尾的等待。

所以如果别的进程替写者发布了，写者没人通知。它的 strict 写会等到 Nest 请求期限（3 s）超时，转成延迟收尾。收尾期间一直持有写门，等到 `finalize_projection_timeout`（30 s）才回源释放。这段时间里同一实体上的写全都在写门上超时。

为了避免这种情况，发布按下面的规则分工。事务记录带写者 sid，即 `_remote_entity_transactions.writer_sid`，取 `MongoCommitter` 的 sid。

| 情形 | 谁发布 | 什么时候 | `remote_entity.outbox.takeover_total` 的 `reason` |
| --- | --- | --- | --- |
| 本进程写的提交 | 本进程 | 扫到就发布 | — |
| 没有写者 sid 或没有写入时刻的提交 | 扫到它的进程 | 扫到就发布 | — |
| 别的进程写的提交 | 扫到它的进程 | 写入后超过 `remote_entity.outbox_takeover_grace` 仍是 `Applied` | `grace` |
| 同一页里，同一实体排在它后面的提交本轮已经要发布 | 扫到它的进程 | 立即，并且先于后继发布 | `successor` |
| 同 sid 重启后发现旧进程留下的提交 | 新进程 | 启动恢复时立即发布 | — |

“没有写者 sid”指自定义 outbox 没有填 `RemoteCommitStatus.WriterSID`。写入时刻是记录里的 `created_at`，用的是写者的时钟。

#### 宽限期

`remote_entity.outbox_takeover_grace` 的零值和下限都是 `finalize_projection_timeout`。配得比它小，wiring 会报错。

写者活着但发布慢、被别的进程代发时，它的 tracker 仍然没人通知，只能等延迟收尾到期回源。宽限期不短于收尾期限，所以代发发生时，写者的收尾期限也已经基本到期了。收尾期限是从 strict 等待超时之后才开始算的。这样写者不会因为被代发再多挂一个收尾期限。

写者自己去标记时，如果发现记录已经是 `Committed`（读页之后被别人代发了），`MarkRemoteCommitPublished` 照样当作成功，tracker 正常结束。

#### 同实体后继

同一实体的提交在写门和写锁下串行，写者在发布前一直持有它们。如果一个提交后面已经有了同一实体的另一个提交，说明前面的写者已经失去这个实体，比如崩溃后被接管了。

这时前面那个留存提交会立即代发，而且先发。接管者的写不用陪着等宽限期，同一实体的发布顺序也保持住了。

这条规则只在一页之内判断。跨页时，后面的提交照常先发。这和发布失败时一样：同一实体的顺序只在一页内尽力保持。

#### 写者崩溃后的接管

写者崩溃后，可能再也没有本地写去唤醒别的协调者。所以每次扫描都会为留存提交里最早的到期时刻安排一次唤醒（`armOutboxTakeover`），到期后扫到它的进程代发。

发布按事务 `_id` 幂等：

- `MarkRemoteCommitPublished` 只把 `Applied` 改成 `Committed`。
- 重复发布同一份快照，由版本和水位去重。
- 两个进程同时到期代发，第二个标记时读到 `Committed`，视为成功。

代价是写者崩溃留下的提交要晚一个宽限期才发布。这段时间里订阅方收不到推送，回源读到的仍是新版本。

接管还有一个前提：崩溃之后，至少还有一个别的进程扫描过一次 outbox。触发扫描的只有三种事：本进程的写（投影后唤醒）、启动恢复、上面的到期唤醒。没有周期轮询。如果别的进程都不写，留存提交会一直等到同 sid 重启，或者下一次别处的写。那时通常已经过了宽限期，会立即代发。

#### 同 sid 重启

同 sid 的新进程把旧进程留下的提交当作自己的。启动恢复（`Assembly.Start` → `RecoverOutbox`）会立即发布，不等宽限期。单实例锁保证这时旧进程已经不在了。

崩溃重启的短暂重叠里，新旧两边都可能发布。按上面的幂等规则，结果不受影响。

#### 写者的 tracker 怎么结束

写者的 tracker 停在 `Applied` 时，框架不另外去读权威。tracker 只靠写者自己的发布推进，由延迟收尾的期限兜底。

因为宽限期有下限，代发之后写者最多再等：

- strict 写：一次 strict 等待的剩余时间。strict 的收尾期限从等待超时后才开始算。
- async 写：一次收尾重试间隔。async 的收尾期限早于代发到期，之后按 `finalize_retry_interval` 退避回源，最长 5 s。

延迟收尾因为期限到期才回源的次数计在 `remote_entity.finalize_projection_timeout_total`。正常情况下它应该是 0。

#### 时钟同步

宽限期是拿写者写入的 `created_at`（写者的时钟）和代发方的本地时钟比较的。所以实际起作用的宽限期是 `宽限期 − Δ`，Δ 是代发方时钟比写者快的量，慢时为负。

时钟偏差只影响时延和同一实体的可用性，不影响正确性。每笔提交仍然只会从 `Applied` 改成 `Committed` 一次，重复投递按版本去重，写者的 tracker 仍在上一小节的上界内结束。

| 偏差方向 | 影响 |
| --- | --- |
| 代发方快 Δ | 活着的写者的保护窗口缩小 Δ。只要 `宽限期 − Δ` 仍大于写者发布的正常耗时（含协调者排队），就没有影响。作为量级参考，两实例 64 并发跨实例 `Join` 整次写的 p99 约 0.6 s。Δ 接近或超过宽限期时，别的进程会在写者的协调者读到提交之前代发：写者的 strict 写超时、答“结果未知”，延迟收尾持写门到收尾期限，同一实体这段时间的写在写门上超时，`finalize_projection_timeout_total` 和 `remote_entity_write_gate_timeout_total` 增长。写者崩溃后的接管提前 Δ |
| 代发方慢 Δ | 崩溃接管晚 Δ，变成 `宽限期 + Δ`。活着但卡住的写者被代发也晚 Δ。写者自己的延迟收尾在收尾期限后按退避回源，并唤醒自己的协调者，不依赖代发 |
| 写者之间有偏差 | outbox 按 `created_at` 排序。同一实体上先后两笔提交的写者时钟差超过两笔的间隔时，前一笔会排到后一笔后面，同实体后继规则认不出它。它照常等宽限期，晚于后一笔发布，然后被版本比较丢弃，和跨页的情形一样 |

各进程要用 NTP 或 chrony 校时，偏差保持在 1 s 以内，并对偏差告警。缺省宽限期 30 s，这样留下的余量远大于写者的发布耗时。

写者崩溃时，接管时延就是 `宽限期 − Δ`。Δ 大于等于宽限期时，下一次扫描就会代发，每笔仍只发布一次。

### 持久拒绝（Rejected）的来源与收尾

事务的 Rejected 在生产中只有一个来源：Durability 0（memory）。

- `Commit` 直接写权威时被明确拒绝，比如写前校验失败、fenced、版本冲突。这时在业务池里同步回滚、隔离，`Close` 释放后只做内存卸载。
- 结果未知时由 finalizer 回源。读不到结论，就用 `RejectUnresolvedRemoteCommits` 以同一个事务 `_id` 写下持久拒绝。如果撞键，就按已有记录的真实状态收尾。拿到 Rejected 后依次回滚、隔离、释放 gate、只做内存卸载，再把 false 交给提交后的工作。
- WAL 准入前的 `Abort` 只在本进程的 tracker 里记 Rejected，不写持久记录。

Durability 1、2、3（async、strict、随 strict 路径提交的 pipelined）的 WAL 投影不会产生 Rejected。投影器写权威时遇到 fence 或版本冲突，报 `ErrProjectionConflict` 并 fatal，进程级 fail-stop，记录不 ack。

所以：

- strict 和 pipelined 的 `Commit` 失败一律带 `entity.ErrRemotePersistenceIndeterminate`，对应 [Nest 与实体](guide/02-nest-entity.md) 里“回复错误判别”表的第 2 行。
- 框架自带的 remoteentity 只在 memory 下回复 `nest.ErrRemotePartRejected`。
- finalizer 对 WAL 事务读不到结论时，只隔离重试，不写拒绝。

### outbox 发布并发

启动恢复、显式恢复、重试和停止屏障共用同一个协调者。一页之内按完整事务有界并行：

- 涉及同一个 Entity 的事务按扫描顺序尝试。
- 发布失败的事务仍保留 `Applied`。
- 带游标的正式 Backend 可以越过失败页继续扫描，不删除失败记录。
- 停止时必须等已派发的发布全部结束，包括转到后台的。

| 配置键 | 默认 | 范围 | 说明 |
| --- | --- | --- | --- |
| `remote_entity.outbox_publish_workers` | 32 | 1～64，0 取 32 | 协调者内独立事务的发布并发。strict 写要等发布完成才答复，所以这个值直接影响 strict 写的吞吐。设 1 用于串行诊断。它不随 Nest io 池的 worker 数放大 |

#### 慢发布转到后台

一笔慢发布不会挡住后面的提交，比如一次几秒的 Mongo 标记，或一次慢的快照写。

后台发布循环在一页里已经没有可派发的事务、而在途的发布 100 ms 内一个都没结束时，会把在途的转到后台继续，自己去读下一页。如果一直等整页结束，单实例 128 并发下，全部写额度（`max_concurrent_writes`）都会停在等确认上，到 Nest 请求期限时同时超时。

转到后台的发布：

- 仍然占并发额度。`outbox_publish_workers` 由全部在途发布共用。
- 下一页会跳过它们。涉及同一实体的后继要等它结束，结束时会唤醒发布循环，所以同一实体的发布顺序不变。
- 失败时照常把 tracker 置为 Indeterminate，发布循环按失败退避后重试。
- 停机时要等它们结束。

显式 `RecoverOutbox`（启动恢复）仍然等本次派发的全部结束。

转到后台的发布数计在 `remote_entity.outbox.detached_total`。正常负载下应该很少。持续增长说明 Mongo 标记或快照发布在变慢。

#### 快照 publish 分片

`RemoteSnapshotCache` 有 64 把 publish 分片锁，同一个 key 的 L1 写和它的 L2 调用在锁内串行。分片按整个 key 打散，用的是 `entity.EntityIDStripe`。

实体 ID 的低 10 位是 kind 和 category。如果只取低位分片，同一个 kind 的全部快照发布会挤在一把锁上，outbox 的并发发布就退化成 1。快照客户端的兴趣条带锁也用同样的打散方式。

#### 记录回收与确认

未发布的记录不设 TTL，只有完成发布的记录才进入过期回收。发布和 ACK 都是幂等的。

实体侧的 `AcknowledgeRemoteCommit` 必须并发安全，因为 outbox 和 Committed 回执的本地确认可能交错。生成的实体通过 `Tracker.AdvanceVersion` 的原子 CAS 满足这一点。

各阶段的耗时指标见[可观测性](OBSERVABILITY.md)。

## 独占写准入

独占写准入建立在一个前提上：**一个实体同一时刻只有一个 owner**。

这由 App 层统一的单实例锁和 fail-stop 保证，见 [App 生命周期](impl/01-app-lifecycle.md)。失去归属的进程先停，新 owner 才接手。框架不考虑新旧两个进程同时以 owner 身份写的脑裂情况。

基于这个前提，所有权记录里只有一个 owner sid、不是共享的实体（独占实体），不再每次请求都向 Mongo 确认归属。共享模式仍然每次写都取写许可，见后面的“共享模式”一节。

### 稳定持有时不碰权威

满足下面两个条件时，实体处于稳定持有状态（`heldExclusively`）：

- 所有权缓存显示本 sid 独占。
- 当前托管的实例，就是在这份租约下对齐过的那一份。

稳定持有时，写准入不做任何 Mongo 读写。写准入指 Nest 每个以这个实体为声明目标的请求，读和写都一样。具体来说：

- 不取写许可。共享模式每次 `GrantWrite` 是在 `_remote_entity_meta` 上做一次多数派 `findAndModify`。
- 不按 `marker_cache_ttl` 重读所有权记录。

本进程是唯一的写者，内存就是最新的。所以缓存在这里不按 TTL 过期。

独占实体的所有权只由 owner 进程自己改：认领、转移、进出共享都要求 `expected.OwnerSid == localSid`，并且持写门和所有权写锁串行执行。本进程的改动同步写进缓存，结果未知时把缓存置为未知。

### 对齐时刻

本地实例可能落后于权威的入口只有三类。每类入口之后的第一次准入（或预加载、路由前置检查时）会向权威对齐一次版本。对齐用 `ReadAuthorityState`，在 `_remote_entity_meta` 上做一次只读的 `FindOne`。首写认领例外，直接用认领带回的状态，不另读。

| 入口 | 包括 | 为什么会失配 |
| --- | --- | --- |
| 1. 加载 | 冷加载；仅内存卸载后再访问（淘汰、持久拒绝后的重载、落后副本换代） | 实例是新指针，对齐记录对不上 |
| 2. 取得归属 | 首写认领；转入（别的 owner 转来，`MarkerEpoch` 前进）；崩溃接管（同 sid 重启，新进程里没有对齐记录）；起服预加载（`PreloadOwnedEntities`）和路由前置检查（`ServeRoutedRequest`）里的冷加载 | 租约变了 |
| 3. 从共享退回独占 | `LeaveRemoteSharedMode` 推进 `MarkerEpoch` | 对齐记录对不上 |

所有权的任何变更都会推进 `MarkerEpoch`。所以“租约变了”和“实例换了”这两条覆盖了全部入口。

对齐时，如果实例版本落后于权威，或者停在 `Fenced`，按[多写者](#多写者本地副本与权威)一节先卸载，再从权威加载。版本一致就记下对齐（`markAligned`），之后回到稳定持有。

预加载和路由前置检查读到的权威版本如果和加载的实例一致，并且状态可写，会直接记下对齐。之后的第一次请求不再读权威。

### 首写认领

首写认领用 `WriteAuthority.ClaimAuthorityState`。如果 kind 声明了 `ownership=shared`，插入的就是共享记录，见[共享 kind](#共享-kindownershipshared)。

1. 准入只在所有权缓存是“没有记录”时认领。缓存过期时，这次准入刚刚读过权威。
2. 直接插入第一代记录（版本 0）。插入成功时，这份记录就是对齐需要的权威状态。
3. 插入失败时读回一次。失败可能是撞上已有记录（并发认领赢了，或记录早就存在），也可能是结果未知。读回后：
   - owner 是别人，照旧按 fence 拒绝或改投。
   - owner 是本 sid，用读到的版本对齐。如果比本地实例新，同样先卸载重载再执行。

认领前不先读一次，认领后也不再读权威。

`ClaimOwnership` 是只返回所有权的形式。Redis marker 等非持久装配只有它，不做版本对齐。

### 不认领不存在的实体

认领之前，如果本进程内存里没有这个实体的实例，先冷加载一次（`confirmExistsBeforeClaim`）。这次加载本来在认领之后也要做，所以总次数不变。

- loader 答“不存在”：不认领，原样返回，Nest 答 `entity_not_found`。同时把所有权缓存置为未知，下一次准入重读权威。
- 内存里已经有实例（业务在 Nest 之外用 `GetOrCreate` 新建的）：直接认领，不多一次 I/O。

依据是：没有所有权记录的实体，在权威里不可能有提交，因为提交在同一个 Mongo 事务里校验所有权记录。内存里也没有，就只能答不存在。这时先认领只会留下一条空认领，别的进程之后既认领不了，也切不了共享。

### 只读请求

handler 不改持久字段时，生成的 `HasRemoteCommitLocked` 答 false，批次里没有 Remote 提交。不写 WAL，不投影，不发 Mongo 命令。

读一个没有所有权记录、内存和权威里都不存在的实体，答 `entity_not_found`，不认领。读一个没有所有权记录、但本进程内存里有实例的实体，仍然会首写认领，和写相同，因为读和写走同一个准入。

只读请求仍然走写准入：

- 占一个 `max_concurrent_writes` 名额。
- 过实体写门。
- 时长就是 handler 本身。稳定持有时准入不做 I/O。

框架没有单独的只读声明。写门让读请求排在同一实体上结论未定的写之后，所以读不到可能被回滚或结果未知的修改。绕开写门的只读声明会改变这条语义，而且要同时改 codegen、Nest 和 Remote 三层。

### 所有权查询

`Manager.GetRemoteOwnership` 在本进程对实体是稳定独占持有时，直接答本进程缓存的租约，不读 `_remote_entity_meta`。其他情况照旧读一次权威。

判据和写准入相同，见 `ownership.go` 的 `heldOwnership`。三个条件都成立才答缓存：

- 不阻塞地取到了所有权读锁。认领、转移、进出共享全程持所有权写锁，变更在途时答权威。
- `heldExclusively` 成立。
- 托管实例的所有权状态可写：`LocalOwned`，或者预加载、前置检查对齐后还没写过的 `Unknown`。

以下情况答权威：

- owner 是别的 sid。
- 共享模式。
- 只认领、还没对齐。
- 实例没托管，或已经淘汰。
- 实例处于 `Draining`、`Fenced`、`Recovering`、`Quarantined`，分别对应转出中、已转出、结果未知、持久拒绝待重载。
- 非持久权威，即 Redis marker 装配。

查询只看已有的 wrapper，不为查询新建 wrapper，也不加载实例。

转出之后，旧 owner 的缓存已经是新 owner（结果未知时置为未知），查询读权威答新 owner。新 owner 对齐之后，由它自己的缓存作答。

前提被打破、还没有写发现时，它答的是本进程的看法，也就是本 sid。判断错了也不会写坏数据：之后的写会在投影元数据 CAS 上被拒（见下一节），实例隔离卸载，此后的查询回到读权威，业务按改投收敛。

调用方：

- 联盟服务（alliance 模块）里的三个判断：
  - `claimable`：Join、批准入会时，判断守卫能否和联盟在本实例的一个事务里写。
  - `owned`：Leave、踢人、守卫和宣战核对。
  - `moved`：写被 fence 之后判断是否改投。fence 来自对齐读或认领时，缓存已经按权威刷新；来自投影拒绝或实例状态时，实例已经不可写。两种情况都会回到读权威。
- 运维迁移 `alliance.transfer` 的前置核对。`TransferRemoteOwnership` 自己会在所有权写锁下重读权威。
- owner 进程上 `RouteLookup.LookupOwner` 的回退。
- `RPCWriteAnswer` 的改投判定，和 `moved` 相同。

`ServeRoutedRequest` 有自己的“持有登记”快路径，只读进程用 `MongoOwnershipReader`，这两者都不经过它。

同一实例上已有玩家的 Join 和 Leave，每次因此少一次 `_remote_entity_meta` 点读，见[联盟基准](../performance/benchmarks/alliance-warscan-20261106/README.md)里“所有权查询答缓存”一节。

### 前提被打破时的兜底

独占提交在投影元数据 CAS 上只校验 `_ver == BaseVersion`、`_owner_epoch`、`_owner_route`，见 `authorityCommitFilter`。共享提交另外校验 `_grant_fence` 和非空的 `_grant_token`。同一个 epoch 只对应一种模式，过滤条件按权威记录的 `_owner_shared` 选择。这些校验和提交在同一个 Mongo 事务里，不增加往返。

前提被打破时，比如同 sid 的两个进程重叠、都以为自己是 owner，后到的那笔会因为版本或代际不符被拒，权威不会被覆盖。`MongoCommitter` 记一条 ERROR，并累加 `remote_entity.commit_conflict_total`。

之后按 Durability 处理：

| Durability | 结果 |
| --- | --- |
| 0（memory） | 明确拒绝（`ErrRemoteVersionConflict`），按[持久拒绝](#持久拒绝rejected的来源与收尾)回滚、隔离、只做内存卸载。下一次访问重新对齐，读到别的 owner 时答 `ErrRemoteFenced` |
| 1、2、3（WAL） | 投影器报 `ErrProjectionConflict` 并 fatal，进程 fail-stop：DataEngine `OnFatal` → App 的 RuntimeFailure |

WAL 级不另加实体级恢复。WAL 里这笔已经持久，不能丢，也不能改写到新版本上。进程停下，由运维和 App 单实例裁决谁是 owner。这正是前提要求的“失去归属的进程先停”。

### 确认时认写者

独占写不带每次递增的 fence，同一实体上各次独占写的 `LockFence` 相同。别的进程的提交，可能恰好和一份空闲副本的 `(BaseVersion, LockFence)` 一致。

所以 `acknowledgeRemoteCommit` 另外要求：实例的 wrapper 此刻正由这笔事务持有写门。这个持有关系在定稿时记下，写门释放时清除。写门释放后的重复确认，只在版本向量已经等于这笔的结果时放行，保证幂等。

其他情况不推进，计 `remote_entity.foreign_ack_skipped_total`。

### 共享模式

共享模式每次写都取分布式锁和写许可（`GrantWrite`），提交时校验 `_grant_fence` 和 `_grant_token`。`GrantWrite` 只接受共享实体。

### 指标

| 指标 | 含义 |
| --- | --- |
| `remote_entity.exclusive_admission_total{path=held\|aligned}` | 独占准入次数。`held` 是稳定持有，`aligned` 是对齐了一次。正常时几乎全是 `held` |
| `remote_entity.commit_conflict_total` | 投影元数据 CAS 冲突次数，应为 0 |

## 多写者：本地副本与权威

共享模式下，多个进程都能写同一实体，每个写者进程的内存里各有一份实例。独占模式下，所有权转走又转回、或退出共享回到独占，也会让本进程的实例错过别的进程的提交。

内存实例只在本进程写入时随确认推进，别的进程的提交不会改它。框架用下面两条规则处理。

### 写准入时对齐权威

共享模式在取得分布式锁和写许可之后、独占模式在[对齐时刻](#对齐时刻)读到权威版本之后，会检查本地实例。实例版本落后于权威，或者停在 `Fenced`（转出时置入，状态表里不会自己恢复）时，先换掉它再执行 handler。

换的方式是先经 `Backend.UnloadRemoteEntity` 把实例仅内存卸载，再加载。正式 loader 用的是 `ManagerAccess.Unload`，卸载原因是 `DestroyReasonMemoryUnload`，不删持久数据。内存未命中时，才会经 loader 从权威重建。

卸载经 ctx 里的本地执行入口执行，也就是 Nest I/O 准备阶段注入的业务池续行。等实体锁受 OpTimeout 约束。卸载没完成，或者重载撞上卸载收尾的窗口，返回可重试的 `entity.ErrRemoteEntityReloading`，它包裹了 `ErrRemoteFenced`。

Sync 的处理和持久拒绝后的卸载相同：旧的同步状态关闭，订阅保持，重载后发全量。等待框架卸载的持久拒绝实例，仍走拒绝收尾那条路径。

### outbox 确认只落到写者实例

每个进程的 outbox 协调者会扫描共享 outbox 里全部未发布的事务，过了宽限期还会代发别的进程的提交，见 [outbox 发布归属](#outbox-发布归属)。

确认指推进版本向量，以及生成实体的 `AcknowledgeRemoteCommit`。确认只在本地实例就是这笔提交的写者时执行，判据是：

- 它的版本向量在确认前是 `(BaseVersion, LockFence)`，重复确认时是 `(NextVersion, LockFence)`。
- 它的 wrapper 正由这笔事务持有写门。写门释放后只放行已经等于这笔结果的重复确认，见[确认时认写者](#确认时认写者)。

否则不动这份实例，计 `remote_entity.foreign_ack_skipped_total`，由下一次写准入从权威重载。发布和版本通知照常进行。

如果代发把没有那笔修改的实例推进到新版本，下一笔整文档写就会覆盖掉别的进程的修改。这条规则就是为了防止这种情况。

## 共享 kind（ownership=shared）

有些实体没有天然的 owner，多个进程都要写它。典型的是伴生实体，比如 facebook 收件箱：每名玩家一个，任何 game 都要往里投。

不做 kind 级声明时，共享是运行期的所有权状态，只能由 owner 认领之后调用 `EnterRemoteSharedMode` 切过去。业务因此要“认领 → 切共享”两步。两个进程并发首写时，输的一方被 fence。赢的一方如果在两步之间崩溃，别的进程会一直写不进来，没有时限。

把 kind 声明为共享之后，这类实体生来就是共享的。

### 声明共享 kind

在实体注解上写 `//roost:entity … remote=managed ownership=shared`。

- `ownership` 缺省是 `exclusive`。`shared` 只能写在 `remote=managed` 上，其余写法在生成期报错。
- 生成的 `register<Entity>Entity` 在登记 builder 的同一个 once 里调用 `entity.DeclareRemoteSharedKind(kind)`。
- 运行期用 `entity.RemoteKindShared(kind)` 判断。它只在登记过该 kind 的进程里成立。认领只发生在会构建实例的进程里，这些进程都登记了它。
- 没有声明的 kind 行为不变：首写认领仍是独占，切共享仍由 owner 调 `EnterRemoteSharedMode`。

### 首写与并发首写

写准入的首写认领和 `ClaimRemoteOwnership` 共用 `claimOwnership`。持久权威上调用的是 `ClaimAuthorityState(ctx, id, owner, shared=true)`：一条 `InsertOne` 写出 `_owner_shared=true`、两个代际都是 1 的第一代记录，中间没有独占状态。记录里的 owner 字段只是第一个认领者。共享模式下写准入不看它，`GrantWrite` 不检查 owner。之后准入照常走共享路径：分布式锁加写许可。

- 并发首写：插入撞上已有记录时读回。读回的是共享记录，就照样作为认领结果（`acceptsClaimedLease`），不 fence。两个进程同时第一次写都会成功。后到一方的本地实例落后时，按[多写者](#多写者本地副本与权威)的规则从权威重载。
- 读回的是别人的独占记录时仍然 fence。这类记录来自声明之前留下的数据，或别的程序写的数据。
- 实体不存在时不认领，规则和[不认领不存在的实体](#不认领不存在的实体)相同。内存里没有实例、冷加载答不存在时，请求答 `entity_not_found`。业务先 `GetOrCreate` 进内存再写，第一次写时认领。
- 认领之后崩溃：留下一条共享的空认领（`_ver` 0）。别的进程照常写，同 sid 重启后也照常读写。它不需要删除，`DeleteEmptyClaimExpected` 只删非共享的记录。它也不计入 `empty_claim_total{left}`。

### 共享 kind 上的所有权操作

| 操作 | 行为 |
| --- | --- |
| 首写认领、`ClaimRemoteOwnership` | 一条插入写出共享记录，见上一小节 |
| `LeaveRemoteSharedMode` | 直接返回 `ErrRemoteOwnerTransition`，不取锁、不改记录。退回独占就又变成只有 owner 能写、别的进程被 fence |
| `TransferRemoteOwnership` | 不变：只有记录上的 owner 能转，转完仍是共享 |
| `ListOwnedRemoteEntities` | 不列出共享实体，缩容和迁移不会枚举到它 |
| 非持久所有权存储上的认领 | 返回 `ErrRemoteWriteCapabilityDisabled` |

非持久所有权存储指自行 `SetOwnershipStore` 的装配，比如 Redis marker。它没有一条原子写出共享记录的认领。正式装配都用 Mongo 持久权威。

### 现有用法与代价

- facebook 模块的 Facebook：每名玩家的收件箱。`Ensure` 只把它装进内存，第一次投递时认领。
- team 模块的 Team：建队时先取号、`Create`，再调 `ClaimRemoteOwnership`。一条插入就是共享记录，不再调 `EnterRemoteSharedMode`。认领答出非共享记录时，建队报错。

共享 kind 的每次读写都走共享准入：分布式锁加一次 `GrantWrite`。它没有独占实体稳定持有时的快路径。只给“多个进程都要写、没有天然 owner”的实体用。

## 实体归属守卫

独占模式下，没有所有权记录的实体由**第一个写它的进程**认领（写准入里的 `ClaimAuthorityState`）。“写它”指以它为声明目标进入写准入，只读请求也算。前提是实体存在：本进程内存里有实例，或者权威里读得到。不存在时不认领，见[不认领不存在的实体](#不认领不存在的实体)。

有的实体归某个服务写，例如联盟服务独占全部 Alliance。别的服务的进程如果先写到一个新实体，就会把它认领走。守卫用来防止这种情况。

### 声明归属别的服务的 kind

`coreremote.Config.ForeignKinds []entity.EntityKind` 列出声明归属于别的服务的 kind。wiring 经 `wiring/remoteentity.WithForeignKinds(kinds...)` 传入。生成工程由实体注解 `service=<name>` 推出这份列表。

Mod Init 时校验一次：每个 kind 都必须是已注册的 Remote 托管 kind。它没有 YAML 键，也不需要在两处声明。

### 拒绝点

- `PrepareRemoteWriteBatch` 在写额度、wrapper 和任何所有权读写之前检查整批。批里有一个 foreign kind，整批拒绝。
- `ClaimRemoteOwnership`、`EnterRemoteSharedMode`、`LeaveRemoteSharedMode`、`TransferRemoteOwnership` 在 `beginOwnershipTransition` 里同样先拒绝。

被拒绝时返回 `entity.ErrRemoteKindNotOwned`。它包裹 `ErrRemoteWriteCapabilityDisabled`，不可重试，并计入 `remote_entity.foreign_kind_rejected_total`。权威里不会留下这个进程的所有权记录。

### 不受影响的部分

- `GetRemoteOwnership` 和快照读照常工作。RPC 服务端改投时要读 owner。
- 没有列入的 kind 行为和没有守卫时完全相同。`ForeignKinds` 为空时就是全部 kind。Player 的静态 sid 归属、共享模式、SLG 联盟夹具都不变。
- 守卫只管本进程，不校验别的进程的配置。归属服务自己仍按首写认领和持久 fence 决定哪个实例是 owner。多实例路由与改投见 [guide/09 的“路由 RPC 与改投”一节](guide/09-services.md)。

## 路由登记

实体服务有多个实例时，owner 在 Redis 里登记一份带过期时间的“实体 ID → owner sid + 所有权代际”。调用方的路由 RPC 按它找 owner，见 [guide/09 的“路由 RPC 与改投”一节](guide/09-services.md)。

登记只是路由提示。写准入永远只看所有权记录和版本、代际，不读登记。独占稳定持有时，写准入看的是本进程对所有权记录的缓存，见[稳定持有时不碰权威](#稳定持有时不碰权威)。

实现在 `framework/remoteentity`：`route_store.go` 放键、值、三个脚本和查找；`route.go` 放 Manager 上的登记、续期、前置检查和预加载。

### 选择登记的 kind

登记的 kind 由 `coreremote.Config.RouteKinds` 决定。wiring 经 `wiring/remoteentity.WithRouteKinds(kinds...)` 传入。生成工程里，它是声明了 `service=<本服务>` 的 Remote 托管 kind。

Mod Init 校验一次：必须是已注册的 Remote 托管 kind，并且不在 `WithForeignKinds` 里。它没有 YAML 键。不传时不登记，行为和没有这项功能时完全相同。

### 键与值

- 键：`<remote_entity.snapshot_l2_key_prefix>:remote_entity:route:<完整 Entity ID>`。前缀为空时没有前缀和冒号，规则和 L2 快照键相同。键不带 hash tag，Redis Cluster 下按键分散。
- 值：`<owner sid>:<MarkerEpoch>`。MarkerEpoch 在每次所有权变更时加一，同 sid 崩溃重启时不变。

三个脚本都按值比较：

| 脚本 | 条件 | 动作 |
| --- | --- | --- |
| 登记 | 键不存在，或已存的代际不比本次新 | `SET … PX`。代际按十进制字符串比较，不经 Lua number。迟到的旧 owner 盖不掉新 owner |
| 续期 | 值完全相同 | `PEXPIRE`。否则答“不同”或“不存在”，不重建键 |
| 删除 | 值完全相同 | `DEL` |

### 登记、续期与删除

登记时机：

- 独占写准入成功时，包括冷加载后的第一次写和首写认领。
- `ClaimRemoteOwnership` 之后。
- 路由 RPC 前置检查冷加载之后（`Manager.ServeRoutedRequest`）。
- 起服预加载之后。

同一个值只写一次 Redis，之后由续期维持。登记失败只记指标和日志，不影响这次写。实体仍记在本进程的登记表里，续期得到“不存在”时会重新登记。

删除时机：

- `TransferRemoteOwnership` 进入 Draining 之后。转移被证明没有发生时不补登，下一次写准入或前置检查会重新登记。
- 写准入发现所有权已经是别人的（fence）。
- 正常停机。`Assembly.Stop` 先停续期循环，再按值批量删除。删除失败只记日志，等 TTL 过期。

kill -9 不会删除登记，靠 TTL 过期。Remote 实体没有空闲卸载。仅内存卸载后重载（持久拒绝、落后副本）不改所有权，登记保留。

续期：

- 每 `RouteRenewInterval` 一轮，对本进程登记表里的实体按 `RouteRenewBatch` 一批，用 pipeline 执行续期脚本，TTL 是 `RouteTTL`。
- 答“不同”的不再续。
- 答“不存在”的，先在实体写门下向权威确认所有权仍是本 sid 且独占，再登记。
- 整批失败（Redis 不可用）只计数，下一轮再试。
- 续期循环挂在 Manager 生命周期上：`Assembly.Start` 启动，`Assembly.Stop` 停止。

| `coreremote.Config` 字段 | 缺省值 | 含义 |
| --- | --- | --- |
| `RouteTTL` | 30s | 登记的 TTL |
| `RouteRenewInterval` | 10s | 续期间隔 |
| `RouteRenewBatch` | 1000 | 每批续期的键数 |

这三个字段不是 YAML 键，测试用它们缩短时间。

所有登记和删除都在实体的写门下做，续期的“不存在”分支也先取写门。因此它们和所有权转换串行：转移持有写门直到结束，不会出现“转移刚删掉登记、并发的登记把旧代际写回、续期再续下去”。

### 查找 owner

`coreremote.RouteLookup.LookupOwner` 的查找顺序：

1. Redis 有登记就用它。
2. 没有登记、读不了或值坏了，就读持久所有权记录。
3. 都没有时答“不存在”。

Redis 不可用时，每次查找多一次 Mongo 点读，写准入不受影响。

owner 进程经写 Manager 的 `GetRemoteOwnership` 读所有权。本进程稳定独占持有的实体直接答缓存，见[所有权查询](#所有权查询)。只读进程（Mirror Mod）经 `coreremote.MongoOwnershipReader` 读同一个 `_remote_entity_meta`。

### 路由前置检查

`Manager.ServeRoutedRequest(ctx, id)` 判断一个路由请求该不该由本实例处理：

| 情况 | 结果 |
| --- | --- |
| 本进程持有这个实体的登记 | 直接返回本 sid，不做 I/O |
| 没有所有权记录 | 答不存在，**不认领** |
| owner 是别人 | 返回那个 owner |
| owner 是本 sid（独占） | 冷加载，然后登记 |
| owner 是本 sid，冷加载得到权威确认的“不存在” | 这是空认领：返回本 sid，不登记 |
| owner 是本 sid，实体删过档 | 返回满足 `ErrAuthorityEntityDeleted` 的错误 |

除持有登记那一行外，读所有权记录都在实体写门下进行。wiring 的 `RPCRouteCheck` 把结果映射成 RPC 答复，删过档答 `errcode.ErrEntityDeleted`。

### 空认领

首写认领发生在写准入里、事务提交之前。认领它的事务被业务拒绝而回滚，或者在提交前崩溃，认领都不会撤销。结果是一个所有权记录属于本 sid、权威里却没有聚合的实体。例如 game-demo 里建盟被拒时发出的联盟号。

框架对它的统一语义是**空认领**：本实例拥有、业务上还不存在的实体。

- 前置检查答“由本实例服务”，不加载、不登记，请求交给业务。
- 创建类请求（`GetOrCreate`）在写准入里照常首写。同 ID 再建时，所有权本来就是本 sid。
- 其余请求由 Nest 冷加载，答 `entity_not_found`。Remote 声明目标在写准入里的冷加载，和本地声明目标走同一条 `entityStateError` 规则。
- 起服预加载把它计入 `PreloadReport.Empty`，不算失败，不记 ERROR，不登记。

空认领只来自内存里已有实例时的认领：新建后事务被拒绝、提交前崩溃、对这样的实例做只读请求。对内存和权威里都不存在的实体发请求，不会认领。

删过档的实体（`_deleted` 墓碑）不是空认领。那个 ID 不能再用，预加载把它计入 `PreloadReport.Deleted`。

回滚时不撤销认领。提交前崩溃同样会留下空认领，而撤销本身又是一次新的所有权 CAS，结果未知时照样留下。所以撤销只能算可选的清理。

空认领不会被自动清除。它占一条 `_remote_entity_meta`，会被按 owner 枚举列出，也会随 `TransferRemoteOwnership` 转走，转过去仍是空认领。清理用下一小节的运维命令。

### 删除空认领

框架提供统一的运维命令，业务不用自己写。只有 owner 进程能删自己的空认领。

命令 `remote_entity.empty_claims {kinds?, after?, limit?, delete?, reason?}` 由 `RemoteEntityMod` 挂到 App 的 admin 注册表，经 ops 的 `/admin/execute` 调用。鉴权与审计和 `entity.unload` 相同。

| 参数 | 说明 |
| --- | --- |
| `kinds` | 要查的 kind，写 EntityKind 数值。不写时是本进程注册的全部 Remote 托管 kind，`WithForeignKinds` 里的除外。写了归属别的服务的 kind 会报参数错 |
| `after` | 分页起点，按 ID 升序从它之后取 |
| `limit` | 一页的候选数，缺省 100，上限 1000 |
| `delete` | 不写时只列候选，什么也不改。`true` 对这一页的每个候选执行 `Manager.DeleteEmptyClaim` |
| `reason` | 只写进日志 |

候选是本 sid 独占、权威记录 `_ver` 为 0、而且不是墓碑的实体。列不出候选时命令失败。

| 回答字段 | 说明 |
| --- | --- |
| `candidates` | 这一页的候选 ID |
| `next` | 下一页的 `after`，0 表示到底 |
| `deleted` | 删掉的个数（只在 `delete=true` 时有，下同） |
| `not_empty` | 不是空认领的个数：有过提交、内存实例有版本，或冷加载读到了聚合或墓碑 |
| `not_owned` | 不归本 sid 独占的个数：没有所有权记录、owner 是别的 sid，或处于共享模式 |
| `changed` | 判定之后、删除之前权威记录变了的个数 |
| `failed` | 出错的个数。单个候选失败只计数、记日志，继续下一个 |
| `deleted_ids` | 删掉的 ID |

命令只作用于收到它的进程。别的 sid 持有的空认领，发给那个 sid。owner 已经死掉、不再拉起的 sid 上的空认领不在这里处理，这和转不走它的实体是同一个边界。

#### 判定

`Manager.DeleteEmptyClaim`（`framework/remoteentity/empty_claim.go`）和认领、转移走同一入口 `beginOwnershipTransition`。它持有实体写门和所有权写锁，与本进程的写准入、所有权变更串行。

写门覆盖一笔写从准入到拿到持久结论的全过程。WAL 级写由 finalizer 持有写门直到投影确认。Durability 0 结果未知时，写门持有到写下结论。所以持有写门时，本进程没有这个实体的在途提交。

以下条件全部成立才删除：

- 权威记录是本 sid、独占、`_ver` 为 0、不是墓碑。
- 内存里如果有实例，它的版本为 0。业务 `GetOrCreate` 新建、事务被拒绝后留在内存里的空实例也算空认领。
- 内存里没有实例时经 loader 冷加载，必须答 `entity.ErrAuthorityEntityNotFound`。DataEngine 聚合仓库读库之前会等这个实体的在途投影，同 sid 重启后还在重放的 WAL 记录也被覆盖。读到聚合答 `not_empty`。loader 什么也没答时报错，不删。

#### 所有权代际守护

删除是一次比较删除：`EmptyClaimStore.DeleteEmptyClaimExpected`，底层是 `DeleteOne`。条件是判定时那一代的 `_owner_sid`、`_owner_shared=false`、`_owner_epoch`、`_owner_route`，加上 `_ver` 为 0、`_deleted` 不为 true。

判定之后、删除之前发生以下任一情况，比较删除都不命中，答 `changed`：

- 有提交落进来，例如重放的投影。
- 所有权被别的进程改了，即单实例前提被打破时的重叠。
- 同一个 owner 进入了更新的代际。
- 记录被删掉后，别的 sid 用同样的代际值（1/1）重新认领。条件里带 owner 正是为了这种情况。

同一进程里到达的写，比如同 ID 的首写认领，排在写门后面，删完之后才重新认领。

比较删除出错、结果未知时，在独立的有界 ctx 上重读权威。记录已经不在，按已删收尾。记录仍在，就把缓存同步到权威，返回错误，可以重试。

#### 删除之后

- 本进程的所有权缓存置为“没有记录”，清掉对齐记录，按值删除路由登记，计入 `remote_entity.empty_claim_total{event="deleted"}`。
- 内存里的空实例留在原处，版本 0，和业务刚新建时一样。
- 之后同 ID 的写准入重新首写认领，第一代记录的代际从 1 重新开始。被删的那一代下没有任何提交，也就没有带它的回执、快照、outbox 记录或副本，路由登记也已按值删掉，所以代际值重来不会和任何记录冲突。
- 路由前置检查答“不存在”：没有记录，不认领。

#### 累积计数

`remote_entity.empty_claim_total{event="left"}` 统计新留下的空认领。写准入新插入了第一代记录（`AuthorityState.Claimed`），而这个实体最终没有提交落进权威时加一。情况包括：

- 批次没有提交：业务拒绝、Abort、Durability 0 被明确拒绝。
- 提交了，但这个实体没有修改，即只读请求。
- 准入本身在认领之后失败，例如对齐时版本冲突。

只有插入成功才计数。插入结果未知、读回才知道是自己的记录时不计。实体不存在、冷加载不到时不认领，也不计。提交前崩溃留下的空认领不计入。要看现存的空认领，用不带 `delete` 的命令列出。指标说明见 [OBSERVABILITY](OBSERVABILITY.md)。

### 起服预加载

`Manager.PreloadOwnedEntities(ctx, kinds)` 在起服时加载本 sid 独占的实体：

- 经 `{_owner_sid: 1}` 索引按 owner 枚举 `_remote_entity_meta`（`MongoCommitter.ListOwnedRemoteEntities`）。索引由 `EnsureRemoteStorage` 建立。kind 用 `_id` 对 1024 取模过滤，不改元数据文档格式。
- 只取本 sid 独占的实体。每个实体在写门下向权威复核，只加载、不写，然后登记。并发 16。
- 枚举失败返回错误，启动失败。
- 单个实体加载失败时计数并跳过，留给按需冷加载。
- 空认领和删过档的实体是确定状态，分别计入 `Empty` 和 `Deleted`，不算失败。

wiring 的 `RemotePreloadMod` 在 `remote_entity`、`nest`（以及可选的 `dataengine`）之后同步跑完预加载。kind 用 `WithPreloadKinds` 声明。声明了 kind 却没装这个 Mod 时，配置检查报错。

### 按 owner 枚举

`Manager.ListOwnedRemoteEntities(ctx, kinds, after, limit)`（接口 `entity.RemoteOwnedEntityLister`）和预加载用同一个查询。它按 ID 升序分页列出本 sid 独占的实体，一页最多 `OwnedListPageLimit`（1000）个。

- 结果是查询时刻的快照。每个实体仍要经 `TransferRemoteOwnership` 等入口裁决。
- 运维迁移“本实例持有的 N 个实体”用它，例如 game-demo 的 `alliance.transfer {count}`。
- 代价和本实例持有数成正比，不随集群实体总数增长。
- 它要做 I/O，只能在 I/O 段调用。

### 路由指标

| 指标 | 标签取值 |
| --- | --- |
| `remote_entity.route_register_total` | `result=ok\|stale\|error` |
| `remote_entity.route_renew_total` | `result=renewed\|replaced\|missing\|error` |
| `remote_entity.route_delete_total` | `result` |
| `remote_entity.route_lookup_total` | `source=redis\|authority\|not_found\|error` |
| `remote_entity.route_lookup_fallback_total` | `reason=redis_missing\|redis_error` |
| `remote_entity.preload_total` | `result=ok\|skipped\|empty\|deleted\|error` |
| `remote_entity.empty_claim_total` | `event=left\|deleted` |

## 读取

业务读取 `RemoteSnapshotEnvelope`，不读取远端的 live Entity。

- L1 和 L2 以 tenant/entity/kind/scope/policy 作为完整 key。
- payload 是 `FrozenRemoteSnapshotPayload`。L1 命中时不复制 backing bytes，解码时显式取 copy。
- 相同 epoch/version、checksum 却不同的快照被拒绝。
- checksum（CRC64）在 Mongo 里只存 8 字节 Binary 一种形态。BSON 数字、null、undefined 形态不读取，解码时报 `remote checksum has unexpected BSON type`。

| 读取一致性 | 行为 |
| --- | --- |
| Cached | 允许当前缓存版本 |
| Monotonic | 要求不低于调用方的 minVersion。缓存不满足时不等待推送，按 `(key, After)` 合并回源一次 |
| Linearizable | 直接读权威存储 |

Interest 使用 TTL 软状态。本机在半个 TTL 之前不重复发布 renewal，避免每次 L1 读都产生网络消息。

## 启动约束

RemoteEntityMod 缺少下面任一能力时启动失败：

- Redis versioned lock，用于共享模式的竞争协调。
- 跨服 SyncBus。
- `IRemoteAtomicBatchCommitter`。
- `IRemoteSnapshotLoader`。
- `IRemoteCommitOutbox`。

所有权的权威是 Mongo 里的 ownership 记录，以及共享模式的 grant 与 fence。正式装配不用 Redis marker，见 [Remote 实现篇](impl/05-remote-mirror.md)。

这些依赖在 Start 之后封存，运行期不能替换，以免产生 data race。

### 哪些入口可以写 Remote 托管实体

Broadcast 和匿名 callback 不能写 remote-managed 实体，因为它们没有明确的原子事务与回滚边界。跨实体写用声明目标的 Multi handler。

**handler 里只能持久写本消息声明的 Remote 托管实体。** Remote 写的所有权保护（写门、所有权读锁、分布式锁或授权、fence）在派发之前按消息目标取得。提交时，由这条消息的 Remote 批次认领实体的 DAO。

| handler 里的操作 | 结果 |
| --- | --- |
| `Cast` 到未声明的 Remote 托管实体 | 返回 `entity.ErrRemoteWriteCapabilityDisabled`（`refuseUndeclaredRemoteTargets`） |
| 新建（`Create`、生成 lifecycle 的 `GetOrCreate`）或以其他方式把不在本消息批次里的 Remote 托管实体纳入持久事务 | 返回 `nest.ErrDurableRemoteWriteUnsupported`，新建的发布被撤销。业务吞掉错误时整条事务也回滚，批次中止 |

判据是本消息的批次是否包含这个实体：nest 的 `remoteBatchCovers`，和 Remote 删除准入的 `CurrentRemoteWriteBatchContains` 是同一处。消息因为别的声明目标带着批次时，未声明的新实体同样会被拒绝。

Remote 托管实体只能这样写：

- 由以它为声明目标的消息写。写准入为它取得所有权，批次认领它的 DAO。
- 在 Nest 之外新建，例如生成 lifecycle 的 `GetOrCreate`，不经准入门。之后由第一条声明它的消息的批次写齐每个 DAO。

框架不在 handler 中途为新实体取分布式所有权，因为那会遇到和动态 Remote Cast 一样的锁序与截止时间问题。

## 运行测试

outbox 归属、慢发布、独占准入和所有权查询的单元测试都在 `framework/remoteentity` 下：

```sh
GOWORK=off go test ./framework/remoteentity -run 'TestOutbox|TestExclusive|TestOwnershipQuery|TestRequestOnAnEntityThatDoesNotExistClaimsNothing|TestReadsBeforeWritesOnSharedAndExclusiveEntities' -count=1
```

生成工程的端到端用 `scripts/test-remote-generated.sh`，需要隔离环境的 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR` 和 `ROOST_DATAENGINE_IT_NATS_URL`。它覆盖：

- Remote handler 里发 effect：`TestGeneratedRemoteHandlerEmitsEffectsWithTheRemoteWrite`。
- 两个真实进程交替写同一个共享实体：`TestGeneratedRemoteSharedEntityTwoWriterProcesses`。

outbox 代发的真实进程演练需要隔离环境和 toxiproxy，约 2 分钟：

```sh
ROOST_OUTBOX_DRILL=1 go test -tags integration -run '^TestRealOutbox' -v ./framework/remoteentity
```

`scripts/test-remote-matrix.sh` 的 `outbox-takeover` 格跑的也是这组用例。

## 限制

### outbox 发布

- 写者崩溃后，它留下的 outbox 提交要晚一个 `outbox_takeover_grace` 才发布，期间订阅方收不到推送。需要更快接管时不要靠调小宽限期，宽限期越小越容易被时钟偏差吃掉。
- outbox 代发没有周期轮询。写者崩溃后如果别的进程都不写，留存提交要等同 sid 重启或下一次别处的写才发布。
- 各进程的时钟偏差会让实际宽限期变成 `宽限期 − Δ`。偏差接近宽限期时，活着的写者会被抢先代发，strict 写答“结果未知”，同实体的写在写门上超时。要用 NTP 或 chrony 把偏差控制在 1 s 以内并告警。
- 同一实体的发布顺序只在一页内尽力保持。跨页、或写者之间时钟差超过两笔间隔时，后一笔可能先发，前一笔晚到后被版本比较丢弃。

### 独占写与所有权

- 独占写依赖“同一时刻只有一个 owner”。前提被打破时，Durability 0 的写被拒并卸载，WAL 级的写让进程 fail-stop，要由运维和单实例锁裁决 owner 后再启动。
- 前提被打破、还没有写发现时，`GetRemoteOwnership` 和本地内存读答的都是本进程的看法。以第一次写被拒为准，业务按改投收敛。
- 只读请求也走写准入：会排在同一实体的在途写之后，占 `max_concurrent_writes` 名额，写额度被占满时读同样答 overloaded。
- 自定义 loader 没实现 `IRemoteEntityUnloader` 时换不掉落后的实例。落后时报 `ErrRemoteVersionConflict`，`Fenced` 时报 `ErrRemoteFenced`。
- 在 handler 之外调 `Destroy(deletePersisted=true)` 删档时，`EntityManager.Destroy` 持实体锁准备批次并带 `entity.WithRemoteWriteTargetHeld`，实例落后时不卸载、按版本冲突拒绝。等下一次 Nest 写准入换掉实例后再删。
- 不经写准入、直接读本进程内存里的 Remote 实例，可能读到旧数据。跨进程读取请用快照。

### 共享 kind 与归属守卫

- 共享 kind 的每次读写都要取分布式锁并调用一次 `GrantWrite`，没有独占稳定持有的快路径。只给多个进程都要写、没有天然 owner 的实体声明 `ownership=shared`。
- 共享 kind 不能退回独占，`LeaveRemoteSharedMode` 直接返回 `ErrRemoteOwnerTransition`。需要独占语义的实体不要声明为共享。
- 共享 kind 依赖 Mongo 持久所有权权威。自行 `SetOwnershipStore` 装配 Redis marker 等非持久存储时，认领共享 kind 返回 `ErrRemoteWriteCapabilityDisabled`。
- 实体归属守卫只检查本进程的 `ForeignKinds`，不校验别的进程的配置。某个进程漏配时，它仍可能先认领归属别的服务的新实体。

### 路由登记与空认领

- 空认领不会被自动清除，会一直占一条 `_remote_entity_meta` 并随转移转走。需要清理时在 owner 进程上执行 `remote_entity.empty_claims`。
- owner 死掉且同 sid 不再拉起时，路由登记会过期，但查找回退到的所有权记录仍指向它，请求会一直答“可重试”。它名下的实体转不走，空认领也删不掉。要恢复服务，就用同 sid 重新拉起它。
- 路由登记表只增不减，因为 Remote 实体不会空闲卸载。续期流量随已加载的登记 kind 实体数增长，约为“实体数 / 10s”。
- Redis 不可用时，每次路由查找多一次 Mongo 点读。写准入不受影响。

### 写入入口

- 多实体写的后端必须实现 `IRemoteAtomicBatchCommitter`，否则直接 fail-fast，不会退化成逐实体提交。
- 原生 saga 步骤不能写 Remote 实体。Remote handler 可以用 `saga.EmitStart` 启动 saga，但 saga 的原生步骤本身仍然不能写 Remote。
- handler 里不能新建 Remote 托管实体并在同一事务里写它，会返回 `nest.ErrDurableRemoteWriteUnsupported`。在 Nest 之外 `GetOrCreate` 新建，再发一条以它为声明目标的消息去写。
- Broadcast 和匿名 callback 不能写 Remote 托管实体。跨实体写改用声明目标的 Multi handler。
