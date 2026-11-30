# Remote Entity 与 Mirror：实现与维护

一个公会可能被多个游戏进程使用。Remote 让共享实体的写入有明确的负责人，Mirror 让其他进程读取它的快照。

这一篇写给要改这部分代码的人。第一次接入请先读[设计与使用](../guide/05-remote-mirror.md)，线上协议的完整说明在 [REMOTE_ENTITY](../REMOTE_ENTITY.md)。

准备改代码时，先读第 2 节的契约和第 3 节的检查项，再按需展开第 4 节的源码目录。第 5 节的测试目录用来找已有用例，不用从头读完。

## 1. 代码范围

Remote 与 Mirror 的实现分布在三个包里：

- `framework/remoteentity`：写准入、所有权、outbox 发布、快照与 interest。
- `infra/network/ownerroute`：按 owner 把命令路由到本地或远端。
- `infra/network/bus`：进程间的消息、RPC 与可靠投递。

## 2. 必须保持的契约

1. 同一实体的 outbox 保序，跨实体的独立事务有界并行。写者自己的提交立即发布。别的进程写的提交要过宽限期，或者同一实体上已有要发布的后继，才由本进程代发。改扫描或标记逻辑时，不能让非写者在宽限期内代发，否则写者的 tracker 没人通知。规则细节见 REMOTE_ENTITY 的“outbox 发布归属”一节。
2. L2 是快照水位的权威，Mongo 是数据的权威。
3. interest 的非零代际、完整身份与撤销水位要一起校验。
4. 超时或断线不等于没有提交。写额度必须按真实完成释放。
5. 实体归属守卫（`Config.ForeignKinds`）在写额度、wrapper 和任何所有权读写之前判定。它覆盖写准入，以及 `beginOwnershipTransition` 里的全部所有权操作。读所有权和读快照不经过它。新增会认领或修改所有权的入口，必须同样先过 `rejectForeignKind`。见 REMOTE_ENTITY 的“实体归属守卫”一节。
6. 路由登记（[route.go](../../../framework/remoteentity/route.go)、[route_store.go](../../../framework/remoteentity/route_store.go)）只是提示，写准入不读它。具体要求：
   - 登记、删除，以及续期时“不存在”分支的重新登记，都在实体写门下做，与所有权转换串行。
   - 登记、续期、删除三个 Lua 脚本都按值比较：登记比代际，续期不重建键，删除只删自己的值。
   - Redis 失败只记指标，不影响写准入。
   - 前置检查（`ServeRoutedRequest`）在没有所有权记录时答“不存在”，不认领。
   - 预加载在写门下向权威复核 owner，之后只加载、不写。
   - 新增登记点必须持写门，新增删除点用 `dropRoute`。

   见 REMOTE_ENTITY 的“路由登记”一节。

   6A. 删空认领（[empty_claim.go](../../../framework/remoteentity/empty_claim.go)）只能由 owner 进程删自己的认领：
   - 判定和删除都经 `beginOwnershipTransition`，持写门与所有权写锁。写门覆盖在途提交直到持久结论，所以持门就说明本进程没有在途提交。
   - 删除是比较删除（`DeleteEmptyClaimExpected`），条件是判定时那一代的 owner、非共享、`_owner_epoch`、`_owner_route`，以及 `_ver` 为 0、非墓碑。不能拆成先读、再按 `_id` 删。也不能去掉 owner 条件：删掉之后别的 sid 重新认领，代际值同样是 1/1。
   - 内存里没有实例时，“空”必须由 loader 答 `ErrAuthorityEntityNotFound` 来确认，不能只看 `_ver`。
   - 删掉之后清所有权缓存、对齐记录（`clearAligned`）和路由登记。
   - `empty_claim_total{event="left"}` 只在 `AuthorityState.Claimed`（这次插入成功）且实体最终没有提交时计数。新增释放写门的终态路径（`Close`、finalizer 的已提交 / 被拒绝分支）时，要一并调用 `noteEmptyClaimsLeft`。

   见 REMOTE_ENTITY 的“路由登记”一节里的“删空认领”。
7. 独占写准入（见 REMOTE_ENTITY 的“独占写准入”一节）：
   - 独占实体不取写许可。只在加载、取得归属、退出共享之后读一次权威做对齐。
   - **稳定持有**（`heldExclusively`）指缓存的租约是本 sid 独占，而且当前托管的实例就是在这份租约下对齐过的那份。稳定持有时写入不做 I/O。
   - `GetRemoteOwnership` 用同一判据回答缓存，另外要求能取到所有权读锁、实例状态可写。
   - 新增会改所有权或换实例的入口，必须推进 `MarkerEpoch` 或换实例指针，否则对齐记录不会失效。
   - 新增“加载”入口有两种做法：不记对齐，交给写准入；或者按 `routedOwnership` 的做法，在版本一致时调 `markAligned`。
   - 投影元数据 CAS 的独占条件只有 `_ver` 与代际。改 `authorityCommitFilter` 时，不能把共享条件（`_grant_fence` / `_grant_token`）加回独占，也不能从共享里去掉。
   - 确认写者要用到 wrapper 的 `writingTx`：定稿时记下，`releaseRemoteEntries` 清除。新增释放写门的路径必须一并清除它。

## 2A. 有界发布调度

### 一页怎么发

[outbox_publish.go](../../../framework/remoteentity/outbox_publish.go) 的 `publishOutboxPage` 只由持有 `outboxSerial` 的唯一协调者调用。每页最多 256 项。

建页时，按事务涉及的全部实体和重复的 `TransactionID` 记录前序依赖。只有等待数归零的项才交给 worker，所以等在热点链上的事务不占 worker。

每次尝试结束都会释放它的后继，不管成功还是失败。失败项保留持久的 Applied 状态，留给恢复。取消之后不再派发新任务。

### 并发额度与在途登记

并发额度是 `remoteState.outboxSlots`，容量等于 worker 数，首次发布时建立。全部在途发布共用这份额度，包括转到后台的。

每笔发布由 `startOutboxPublication` 起一个 goroutine：

1. 登记 `outboxInflight`（事务）和 `outboxBusy`（实体到在途次数的计数），并为这个 goroutine 另登记一份 `retryWG`。
2. 结束时如果失败，把 tracker 置为 Indeterminate。
3. 撤销登记，交还额度，再把结果交给页（`finish`）。

建页时，已经在途的事务，以及涉及在途实体的事务，会多计一个永远不会到来的前序。它们本页不派发，同一实体的后继也经依赖一起留下。

### 慢发布转后台

后台模式只出现在 `runOutboxRepublish` 经 `recoverOutbox(ctx, true)` 调用时。如果页里已经没有可派发的事务，在途的发布在 `outboxStragglerWait`（100 ms）内又没有任何一项结束，页就置 `detached` 后返回。之后结束的发布自己收尾：

- 失败记入 `outboxDetachedErr`。
- 调 `scheduleOutboxRepublish`，让留下的后继和重试有人去扫。
- 发布循环下一轮先取走 `outboxDetachedErr`，有错误就按失败退避。

后台模式下每笔发布的 ctx 取 `finalizeCtx` 加上 `OpTimeout`，不随页返回而取消。显式调用 `RecoverOutbox` 时，仍等本页派发的发布全部结束，用的是调用方的 ctx。转到后台的发布数计入 `remote_entity.outbox.detached_total`。

### 发布归属

发布之前，同一文件里的 `selectOutboxPage` 决定每笔提交由谁发布（规则见 REMOTE_ENTITY 的“outbox 发布归属”一节）：

1. `RemoteCommitStatus.WriterSID` 等于本进程 sid、为 0，或没有 `CreatedAt` 的，立即发布。
2. 别的进程写的，按 `CreatedAt + outboxTakeoverGrace()` 判断是否到期。
3. 再从后往前，把“同一实体上排在要发布的提交前面”的留存提交改为立即发布。这一步可以连锁。

留下的提交里最早的到期时刻由 `RecoverOutbox` 收集。返回时（包括出错返回）交给 `armOutboxTakeover`，安排一次 `scheduleOutboxRepublish`。这个计时器是 `remoteState.takeoverTimer`，只保留最早的一个，`StopFinalizer` 时停掉。

不分页的自定义存储在一页里有留存提交时，结束本轮扫描，不反复读同一页。

写者 sid 由 [mongo_committer.go](../../../framework/remoteentity/mongo_committer.go) 的 `ApplyRemoteCommitsInTransaction` 写进事务记录（`writer_sid`），由 `remoteStatusFromMongoTransaction` 读回。

### 参数与观察点

| 项 | 值或位置 | 说明 |
| --- | --- | --- |
| 每页项数 | 256 | `publishOutboxPage` 一页的上限 |
| `Config.OutboxPublishWorkers` | 缺省 32，上限 64 | 并发额度容量，全部在途发布共用 |
| `outboxStragglerWait` | 100 ms | 后台模式判定转后台的等待时间 |
| `Config.OutboxTakeoverGrace` | 零值与下限取 `FinalizeProjectionTimeout` | 代发别的进程提交前的宽限期，由 `outboxTakeoverGrace()` 计算 |
| `remote_entity.outbox.detached_total` | 计数器 | 转到后台的发布数 |
| `remoteState.stragglerWait` | 测试缝 | 覆盖 `outboxStragglerWait` |
| `remoteState.outboxNow` | 测试缝 | 发布归属判定用的时钟，只给测试用 |

### 恢复扫描与单事务发布

[transaction_manager.go](../../../framework/remoteentity/transaction_manager.go) 里，`RecoverOutbox`（`recoverOutbox`）和 `runOutboxRepublish` 负责恢复扫描，`publishAppliedRemoteTransaction` 负责发布单个事务。

finalizer 的等待、投影确认和写许可释放要另外追踪。发布调度完成了，不能当作提交已经确认。

## 2B. Rejected 收尾

Rejected 的写入点在 [batch.go](../../../framework/remoteentity/batch.go) 和 [transaction_manager.go](../../../framework/remoteentity/transaction_manager.go)：

| 写入点 | 行为 |
| --- | --- |
| Durability 0 的 `ApplyRemoteCommits` | 把 fenced、版本冲突、拒绝记为 Rejected |
| `remoteWriteBatch.Commit` | 只在 Durability 0 且错误不带未知哨兵时同步回滚（`rejected`）；其余失败一律标 `indeterminate`，交给 finalizer |
| `Abort`（WAL 准入前） | 只在 tracker 里记 Rejected |
| `rejectUnresolvedMemoryTransaction` | 只对 Durability 0 调 `RejectUnresolvedRemoteCommits`，写下持久拒绝 |

Durability 0 的两种拒绝来源共用两条收尾路径。一种是 `ApplyRemoteCommits` 记下的拒绝，另一种是 `rejectUnresolvedMemoryTransaction` 为回源读不到的事务写下的持久拒绝。

- `processDeferredRemoteClose` 的 Rejected 分支：`settleRejectedRemoteEntries` → `finishRejectedRemoteClose` → `deliverRemoteOutcome(false)`。
- `Close` 的明确拒绝分支：`unloadRejectedEntities`。

`waitedCommitError` 让等待投影器结论的 strict / pipelined 失败一律带上 `ErrRemotePersistenceIndeterminate`。

WAL 级没有拒绝写入点。MongoStore 投影遇到权威 CAS 冲突时，包成 `ErrProjectionConflict` 并 fatal。投影器在同一个 Mongo 事务成功之后再调 `ApplyRemoteCommits`，只做幂等读回。

## 2C. 多写者本地副本

### 写准入的路径

[batch.go](../../../framework/remoteentity/batch.go) 的 `beginWrite` 按下面的顺序处理：

1. 先查稳定持有（[wrapper.go](../../../framework/remoteentity/wrapper.go) 的 `heldExclusively`）。命中就经 `admitExclusive` 直接准入，不做 I/O。
2. 否则由 `confirmWriteOwnership` 刷新所有权。持久权威下缓存过期时用 `ReadAuthorityState`，同一次读取顺带给出版本。
3. 必要时认领（`claimOwnership`）。持久权威下是 `ClaimAuthorityState`：直接插入第一代记录，撞上已有记录才读回，带回认领之后的版本和所有权。
4. 独占走 `alignExclusive` → `admitExclusive(align=true)`。`alignExclusive` 复用刚读到的或认领带回的状态，都没有时才再读一次。共享走 `lockSharedWrite`，即分布式锁加 `GrantWrite`。

认领有两条要守住的规则：

- kind 声明了 `ownership=shared`（`entity.RemoteKindShared`）时，插入的就是共享记录。读回别人先插入的共享记录，也作为认领结果（`acceptsClaimedLease`），随后走共享路径。`ClaimRemoteOwnership` 用的是同一个 `claimOwnership`，不能另写一条独占插入。
- 认领之前，`confirmExistsBeforeClaim` 在本进程内存里没有实例时，先用 `loadWriteTarget` 冷加载。答不出实例就不认领，原样返回并调 `invalidateMarker`。不能把认领挪回存在确认之前，否则读一个还没建的实体就会留下本 sid 的空认领，别的进程再也认领不了、也切不了共享。

### 本地副本落后时重新加载

独占和共享两条对齐路径都调 `loadWriteTarget`：

- `staleWriteTarget` 判定本地实例版本落后于许可版本，或者状态是 `Fenced`。因持久拒绝而等待卸载的实例除外，它们走 2B 的路径。
- `unloadStaleWriteTarget` 经 `runLocalStep`（ctx 的本地执行入口）调用 `Backend.UnloadRemoteEntity`。成功后 `detachEntity`，再用 `loadEntity` 从 loader 加载。
- ctx 带有 `entity.WithRemoteWriteTargetHeld` 时不卸载。这用于 [entity_delete.go](../../../framework/dataengine/engine/entity_delete.go) 的独立删档。

资源的持有顺序是：写门 → 所有权读锁 → 分布式锁 → 实体锁（在卸载内）。这和带 Remote 目标的消息一致（I/O 阶段先写门、后 Guard），也和所有权转换一致（先写门，后实体锁）。

### 对齐记录

独占准入成功后，`admitExclusive` 记下对齐（`markAligned`）。

[route.go](../../../framework/remoteentity/route.go) 的 `routedOwnership` 用于路由前置检查、起服预加载和续期重登。它用 `ReadAuthorityState` 读所有权，实例版本与权威一致、状态可写时，同样记下对齐。

`detachEntity` 会清掉指向被卸载实例的对齐记录。

### 所有权查询

[ownership.go](../../../framework/remoteentity/ownership.go) 的 `GetRemoteOwnership` 复用同一判据，先问 `heldOwnership`。下面几项全部满足才答缓存的租约，否则用 `MongoCommitter.GetOwnership` 读一次权威：

1. 只取已有的 wrapper，查不到不新建。取的时候在 `Manager.mu` 读锁下 `retain`，持有引用期间不会被 `pruneWrappersLocked` 淘汰，也读不到已被替换的旧 wrapper。
2. `ownershipMu.TryRLock` 成功。认领、转移、进出共享都持这把写锁，取不到就直接答权威，不等待。
3. `heldExclusively(true)` 成立。
4. 托管实例的状态是 `LocalOwned` 或 `Unknown`。

转移时，`transitionLiveOwnership` 先把实例转到 `Draining`，`applyOwnership` 再写入新 owner，结果未知时调 `invalidateMarker`。所以变更在途和变更之后，查询都落在“答权威”一侧。

新增改所有权的入口，必须持所有权写锁，或者在改权威之前把实例转出可写状态，否则查询可能答出过时的本 sid。见 REMOTE_ENTITY 的“独占写准入”一节里关于所有权查询的部分。

### 提交确认与元数据 CAS

[transaction_manager.go](../../../framework/remoteentity/transaction_manager.go) 的 `acknowledgeRemoteCommit` 在 `remoteReceiptObsolete` 之后，用 `remoteCommitHeldBy` 核对实例就是这笔提交的写者，不是就跳过确认。核对条件：

- LockFence 相同。
- StateVersion 是 BaseVersion 或 NextVersion。
- wrapper 的 `writingTx` 就是这笔事务。写门释放之后，只放行向量已经等于这笔结果的重复确认。

投影元数据 CAS 在 [mongo_committer.go](../../../framework/remoteentity/mongo_committer.go) 的 `authorityCommitFilter`（独占、共享两种条件）和 `applyCommitMetadata` 里。不命中时，`reportCommitConflict` 读回权威，记 ERROR 并计入 `remote_entity.commit_conflict_total`。

### 相关回归用例

[write_admission_test.go](../../../framework/remoteentity/write_admission_test.go) 里：

- `TestSharedModeWriterReloadsALocalCopyLeftBehindByAnotherProcess`
- `TestPublishingAnotherProcessesCommitDoesNotAdvanceTheLocalCopy`
- `TestOwnerRoutedWriterReloadsALocalCopyLeftBehindWhileItWasNotTheOnlyWriter`
- `TestOwnershipTransferredBackWithoutWritesLeavesTheOwnerWritable`
- `TestStaleWriteTargetHeldByTheCallerIsRefusedNotUnloaded`
- `TestSharedModeWritersAlternateThroughNest`：两个进程共用 Mongo 权威替身和 Redis 版本锁替身，使用正式的 `ManagerAccess` loader。

独占写准入一组：`TestExclusive*`、`TestRoutedColdLoadAlignsSoTheFirstRequestReadsNoAuthority`、`TestPublishingAnotherIncarnationsCommitDoesNotAdvanceAnIdleCopy`，背景见 REMOTE_ENTITY 的“独占写准入”一节。

## 3. 修改并发、失败与恢复逻辑前的检查

改之前，沿正式调用入口确认这几样：谁拥有对象，锁和事务的作用域，准入点，释放点。

明确拒绝、已经接纳、结果未知、持久确认、投影完成这五种结果，要分别给出错误和收尾责任。

改了公开类型、配置或线格式，要同时更新生成器、调用方和使用篇，让同一个版本的实现和文档只有一套契约。

修并发问题时，用可控的 barrier 或时钟构造修复前的失败，不要靠 sleep 碰运气通过。停机测试要检查在途回调和依赖释放。持久化测试要检查恢复后的数据和重复输入。外部系统真实故障的验证结果单独列出。

## 4. 源码文件与类型

<details>
<summary>需要定位代码时，展开源码文件与类型目录</summary>

### bus

| 源码 | 导出类型 |
| --- | --- |
| [admin.go](../../../infra/network/bus/admin.go) | `DeadLetterCommand` |
| [bus.go](../../../infra/network/bus/bus.go) | `IBus`、`Config`、`Bus`、`RPCQueueLeaver` |
| [codec.go](../../../infra/network/bus/codec.go) | `Codec` |
| [handler.go](../../../infra/network/bus/handler.go) | `MsgContext`、`RpcContext`、`HandlerFunc`、`RpcHandlerFunc` |
| [jetstream_rpc.go](../../../infra/network/bus/jetstream_rpc.go) | `JetStreamRPCConfig` |
| [msgpack_codec.go](../../../infra/network/bus/msgpack_codec.go) | `MessagePackCodec` |
| [reliable.go](../../../infra/network/bus/reliable.go) | `ReliableConfig`、`ReliableStore`、`DeadLetterBucket`、`ReliableDeadLetterStore`、`ReliableDeadLetterEntryDeleter`、`ReliableConsumer`、`RedisReliableStore`、`DeadLetterQuery`、`DeadLetterEntry` |
| [rpc_dispatch.go](../../../infra/network/bus/rpc_dispatch.go) | 无导出类型；导出函数 `WithOrderKey`、`OrderKeyFromContext` |
| [rpc_error.go](../../../infra/network/bus/rpc_error.go) | 无导出类型 |
| [rpc_withdraw.go](../../../infra/network/bus/rpc_withdraw.go) | `RPCWithdrawer` |

### ownerroute

| 源码 | 导出类型 |
| --- | --- |
| [bus.go](../../../infra/network/ownerroute/bus.go) | `BusTransport` |
| [route.go](../../../infra/network/ownerroute/route.go) | `OwnerRoute`、`Resolver`、`Transport`、`Router` |

### remoteentity

| 源码 | 导出类型 |
| --- | --- |
| [admin.go](../../../framework/remoteentity/admin.go) | `RegisterAdminCommands`、`EmptyClaimsCommand`（运维命令 `remote_entity.empty_claims`） |
| [assemble.go](../../../framework/remoteentity/assemble.go) | `AssemblyDeps`、`MongoBackendConfig`、`Assembly` |
| [assembly.go](../../../framework/remoteentity/assembly.go) | `Stats` |
| [backend.go](../../../framework/remoteentity/backend.go) | `StorageBackend`、`Backend` |
| [batch.go](../../../framework/remoteentity/batch.go) | 无导出类型 |
| [commit_encoding.go](../../../framework/remoteentity/commit_encoding.go) | 无导出类型 |
| [companion.go](../../../framework/remoteentity/companion.go) | 无导出类型 |
| [config.go](../../../framework/remoteentity/config.go) | `Config` |
| [doc.go](../../../framework/remoteentity/doc.go) | 无导出类型 |
| [empty_claim.go](../../../framework/remoteentity/empty_claim.go) | `EmptyClaimOutcome`、`ErrEmptyClaimUnsupported`；删空认领挂在 `Manager` 上：`ListEmptyClaims`、`DeleteEmptyClaim` |
| [interest.go](../../../framework/remoteentity/interest.go) | `InterestReplicaStore` |
| [interest_publish.go](../../../framework/remoteentity/interest_publish.go) | 无导出类型 |
| [interest_refresh.go](../../../framework/remoteentity/interest_refresh.go) | `InterestRefreshStore` |
| [local_runtime.go](../../../framework/remoteentity/local_runtime.go) | 无导出类型 |
| [manager.go](../../../framework/remoteentity/manager.go) | `Manager` |
| [marker.go](../../../framework/remoteentity/marker.go) | 无导出类型 |
| [mongo_authority.go](../../../framework/remoteentity/mongo_authority.go) | `WriteAuthority`、`AuthorityState`、`WriteGrant`、`WriteAuthorityProvider`、`OwnedEntityLister`、`EmptyClaimStore`、`MongoOwnershipReader` |
| [mongo_committer.go](../../../framework/remoteentity/mongo_committer.go) | `MongoCommitter`、`AtomicCommitStore` |
| [mongo_payload.go](../../../framework/remoteentity/mongo_payload.go) | 无导出类型 |
| [outbox_publish.go](../../../framework/remoteentity/outbox_publish.go) | 无导出类型 |
| [ownership.go](../../../framework/remoteentity/ownership.go) | 无导出类型 |
| [route.go](../../../framework/remoteentity/route.go) | `PreloadReport`；路由登记、续期、前置检查与预加载挂在 `Manager` 上 |
| [route_store.go](../../../framework/remoteentity/route_store.go) | `RouteStore`、`RouteEntry`、`RouteRenewResult`、`OwnershipReader`、`RouteLookup` |
| [snapshot_client.go](../../../framework/remoteentity/snapshot_client.go) | `SnapshotClient`、`SnapshotClientDeps`、`SnapshotClientStats` |
| [snapshot_l2.go](../../../framework/remoteentity/snapshot_l2.go) | `SnapshotL2TombstoneWaitStats` |
| [syncer.go](../../../framework/remoteentity/syncer.go) | `SnapshotReplicaStore` |
| [transaction_manager.go](../../../framework/remoteentity/transaction_manager.go) | 无导出类型 |
| [transaction_tracking.go](../../../framework/remoteentity/transaction_tracking.go) | 无导出类型 |
| [versioned_lock.go](../../../framework/remoteentity/versioned_lock.go) | `ProcessIncarnation` |
| [versioned_lock_lua.go](../../../framework/remoteentity/versioned_lock_lua.go) | 无导出类型 |
| [wrapper.go](../../../framework/remoteentity/wrapper.go) | 无导出类型 |

</details>

## 5. 回归测试

改哪块代码，先跑对应的测试文件。下面按包列出主要的测试文件，每个文件只列几个有代表性的测试名，完整用例看文件本身。

按主题筛选时用 `-run`，常用的有 `Test.*Outbox`、`Test.*Interest`、`Test.*Snapshot`、`Test.*Indeterminate`。

名字以 `TestReal`、`TestMirrorLocal` 开头的测试需要真实的 Mongo、NATS 或 Redis，文件带 `integration` 构建标签。怎么跑见下一节。

<details>
<summary>展开测试目录</summary>

### bus

- [bus_lifecycle_test.go](../../../infra/network/bus/bus_lifecycle_test.go)：`TestBusStopBeforeStartIsSafeAndFinal`、`TestBusStartFailureCleansPartialSubscriptions`、`TestBusRejectsRestartAfterStop`、`TestHandleRpcReturnsSubscribeError`、`TestHandleRejectsNilAndDuplicateRegistration`
- [guards_test.go](../../../infra/network/bus/guards_test.go)：`TestDecodeRPCResponseRefusesEveryMalformedEnvelope`、`TestBusRefusesHandlerRegistrationAfterStop`、`TestBusCallsWithoutTransportNameTheMissingPiece`、`TestBusDeadLetterOperationsRefuseWithoutACapableStore`、`TestDeadLetterRequeueIDIsStableAndDistinct`
- [jetstream_contract_test.go](../../../infra/network/bus/jetstream_contract_test.go)：`TestJetStreamRPCRequestWithoutReplySubjectIsNotExecuted`、`TestLightweightCallReportsJetStreamCapture`、`TestJetStreamRPCInProgressHeartbeatStopsAtTheRequestDeadline`、`TestJetStreamStopWaitsForInFlightHandlerAndDeliversItsResponse`、`TestJetStreamStopHandsInterruptedRequestBackToBroker`
- [jetstream_rpc_test.go](../../../infra/network/bus/jetstream_rpc_test.go)：`TestJetStreamRPCPublishesRequestAndDeliversResponse`、`TestJetStreamRPCRecordsTimeoutAndClearsPendingGauge`、`TestJetStreamRPCPendingGaugeIsPerMethod`、`TestJetStreamRPCHandleRpcPublishesResponseAfterHandler`、`TestBusCallStaysLightweightWhenJetStreamRPCEnabled`
- [msgpack_codec_test.go](../../../infra/network/bus/msgpack_codec_test.go)：`TestCodecWriterByteAndStringUseTheSameHardLimit`、`TestMessagePackCustomTypesAndNilValues`、`TestMessagePackCurrentFormatAndOwnership`、`TestMessagePackRefusesOldTruncatedAndOversizedDeclarations`、`TestMessagePackCodecConcurrentUse`
- [msgpack_real_test.go](../../../infra/network/bus/msgpack_real_test.go)：`TestRealMessagePackCoreRPCErrorAndAsyncBus`
- [reliable_redis_test.go](../../../infra/network/bus/reliable_redis_test.go)：`TestRedisReliableStoreDeadLettersKeepNewestMaxEntries`、`TestRedisReliableStorePurgeDeadLettersDeletesOnlyQueryRange`、`TestRedisReliableStorePurgeWholeBucketReturnsEntryCount`
- [reliable_test.go](../../../infra/network/bus/reliable_test.go)：`TestReliableBroadcastDedupIsPerConsumer`、`TestReliableDispatchDropGoesToDeadLetter`、`TestBusDeadLetterListAndRequeue`、`TestBusDeadLetterRequeueLimitKeepsUnselectedEntries`、`TestBusDeadLetterRequeueUsesStableIDWhenDeleteFails`
- [rpc_contract_test.go](../../../infra/network/bus/rpc_contract_test.go)：`TestRefusedRPCIsAnsweredAtOnceWhenTheDispatcherIsNotRunning`、`TestRefusedRPCIsAnsweredAtOnceWhenTheQueueIsFull`、`TestRPCBudgetJetStreamResponsesUseTheClientEnvelope`、`TestRPCBudgetJetStreamExpiredAndMalformedDoNotCallBusiness`、`TestRPCBudgetReliableCallerReceivesMissingHandlerRefusal`
- [stop_test.go](../../../infra/network/bus/stop_test.go)：`TestJetStreamRPCStopContract`、`TestBusStopRetryWaitsForTheRetainedDrain`、`TestBusStopInsideHandlerAfterBudgetedStopReturns`

### ownerroute

- [route_test.go](../../../infra/network/ownerroute/route_test.go)：`TestRouterExecutesLocalCommand`、`TestRouterSendsRemoteCommand`、`TestRouterRefusesInvalidKeysAndOwnerlessRoutes`、`TestTransportAndRouterRefuseMissingParts`

### remoteentity

- [assembly_test.go](../../../framework/remoteentity/assembly_test.go)：`TestAssembleRefusesEachMissingDependency`、`TestPrepareRemoteWriteBatchRefusesWithoutManagerBackendOrFinalizeSlot`、`TestAssemblyRefusesMissingDurableAuthority`、`TestAssembleRejectsTheSnapshotConfigNewSnapshotClientRejects`、`TestValidateRemoteManagedDaoScopes`
- [batch_test.go](../../../framework/remoteentity/batch_test.go)：`TestRemoteWriteBatchUsesExplicitDeleteIntentBeforeEntityRemoval`、`TestRemoteWriteBatchUsesOnlyTransactionLocalChanges`、`TestRemoteWriteBatchMemoryCommitPublishesImmutableSnapshot`、`TestRemoteWriteBatchAsyncRetainsGateUntilWALApply`、`TestTransferRemoteOwnershipFencesPreviousOwner`
- [cluster_fault_integration_test.go](../../../framework/remoteentity/cluster_fault_integration_test.go)：`TestRealRemoteRedisClusterFailover`、`TestRealRemoteRedisClusterUnreplicatedFence`
- [cluster_slot_migration_integration_test.go](../../../framework/remoteentity/cluster_slot_migration_integration_test.go)：`TestMirrorLocalClusterSlotMigrationSnapshotReadWriteAndTombstone`
- [deferred_outcome_test.go](../../../framework/remoteentity/deferred_outcome_test.go)：`TestStrictTimeoutOutcomeCommittedRunsPostCommitOnce`、`TestUnresolvedMemoryOutcomeRejectedDiscardsAfterUnload`、`TestDefinitelyRejectedMemoryOutcomeDiscardsAfterUnload`、`TestShutdownWithoutOutcomeKeepsPostCommitPending`、`TestOutcomeIsNotRunWhenShortPoolRefuses`
- [durable_rejection_test.go](../../../framework/remoteentity/durable_rejection_test.go)：`TestMemoryNeverCommittedTransientErrorGetsDurableRejection`、`TestMemoryLateCommitBeatsFinalizerRejection`、`TestWALDurabilityUnknownIsNotRejectedByFinalizer`、`TestMongoRejectUnresolvedDefersToExistingTransaction`、`TestWALRemoteAuthorityConflictNeverProducesRejected`
- [finalizer_test.go](../../../framework/remoteentity/finalizer_test.go)：`TestFinalizerRejectionRollbackRunsOnNestShortWorker`、`TestDeferredCloseIsRefusedOnceTheFinalizerHasStopped`、`TestDeferredCloseAcceptedBeforeTheStopIsStillDrained`、`TestFinalizerQueriesDurableStatusWhenTrackerWasEvicted`、`TestOutboxMidThawDoesNotAdmitASecondPublisher`
- [interest_handler_error_jetstream_integration_test.go](../../../framework/remoteentity/interest_handler_error_jetstream_integration_test.go)：`TestRealJetStreamInterestHandlerErrorIsAcknowledged`
- [interest_refresh_test.go](../../../framework/remoteentity/interest_refresh_test.go)：`TestOwnerRestartWithTheSameSidGetsInterestBackWithoutWaitingForRenewal`、`TestInterestRefreshRenewsOnlyLiveInterests`、`TestInterestRefreshRequestsCoalesceAndAreValidated`、`TestInterestRefreshGapWaitEndsOnStop`、`TestInterestRefreshNeedsPushAndToleratesOldConsumers`
- [interest_test.go](../../../framework/remoteentity/interest_test.go)：`TestRemoteInterestRegistryIsScopedAndExpires`、`TestLocalInterestCapacityPrunesExpiredAndCoalescesConcurrentRenewal`、`TestRemoteInterestRegistryHasHardCapacityLimits`、`TestRemoteSnapshotReplicaKeyIncludesFullScope`、`TestStaleInterestReleaseDoesNotCancelANewerRenewal`
- [lock_takeover_integration_test.go](../../../framework/remoteentity/lock_takeover_integration_test.go)：`TestMirrorLocalSameSidRestartTakesOverTheOldIncarnationsLock`
- [lock_takeover_test.go](../../../framework/remoteentity/lock_takeover_test.go)：`TestSameSidRestartTakesOverThePreviousIncarnationsSharedLock`、`TestLockTakeoverOnlyAppliesToThePreviousIncarnationOfTheSameSingletonHolder`、`TestAssembleRejectsAMalformedIncarnation`
- [manager_test.go](../../../framework/remoteentity/manager_test.go)：`TestManagerCoalescesConcurrentWrapperCreation`、`TestWrapperCapacityEvictsIdleEntry`、`TestManagerRefusesALockFactoryWithoutFences`
- [marker_key_prefix_integration_test.go](../../../framework/remoteentity/marker_key_prefix_integration_test.go)：`TestRealRedisMarkerKeyPrefixIsolatesDeployments`
- [mirror_local_bench_integration_test.go](../../../framework/remoteentity/mirror_local_bench_integration_test.go)：只有基准 `BenchmarkMirrorLocalRead`、`BenchmarkMirrorLocalPush`
- [mirror_step4_jetstream_integration_test.go](../../../framework/remoteentity/mirror_step4_jetstream_integration_test.go)：`TestRealJetStreamLiveDurableNameShape`、`TestRealJetStreamLiveSubscriptionConfirmsAndResumes`、`TestRealJetStreamLiveSnapshotPushReachesTheReader`
- [mongo_authority_test.go](../../../framework/remoteentity/mongo_authority_test.go)：`TestMongoAuthorityFencesUncommittedWriterAndReplaysCommittedTransaction`、`TestMongoAuthoritySharedTransitionsAndOverflow`、`TestMongoAuthorityRejectsUnsupportedMetadata`、`TestMongoAuthorityLostGrantReplyDoesNotAllocateTwice`、`TestExclusiveCommitNeedsNoGrantButChecksVersionAndEpoch`
- [route_test.go](../../../framework/remoteentity/route_test.go)：`TestRouteIsRegisteredOnWriteAndDeletedWhenOwnershipMovesAway`、`TestRouteRenewalReRegistersMissingKeysOnlyWhileStillTheOwner`、`TestRedisOutageKeepsWriteAdmissionAndFallsBackToTheOwnershipRecord`、`TestServeRoutedRequestNeverClaimsAMissingEntity`、`TestPreloadLoadsOnlyEntitiesThisSidOwns`、`TestListOwnedRemoteEntitiesListsThisSidsExclusiveEntities`，以及 `TestEmptyClaimIsAnOwnedEntityThatDoesNotExist`。最后这个测的是空认领：预加载计入 Empty，前置检查由本实例服务，可以用同一个 ID 再建；删过档的计入 Deleted。
- [empty_claim_test.go](../../../framework/remoteentity/empty_claim_test.go)：删空认领。`TestDeleteEmptyClaimRemovesOnlyANeverCommittedClaim`、`TestDeleteEmptyClaimAfterRestartConfirmsTheAggregateIsAbsent`、`TestDeleteEmptyClaimIsGuardedByTheOwnershipGeneration`、`TestDeleteEmptyClaimSerializesWithAConcurrentWriteToTheSameEntity`、`TestEmptyClaimsAdminCommandListsThenDeletes`
- [route_redis_integration_test.go](../../../framework/remoteentity/route_redis_integration_test.go)：`TestRealRouteScriptsCompareByValue`（单机 Redis，设置了 `ROOST_MIRROR_LOCAL_REDIS_CLUSTER` 时也跑 Cluster）、`TestRealRouteRegistrationExpiresWithoutRenewal`、`TestRealListOwnedRemoteEntitiesFiltersByOwnerAndKind`、`TestRealDeleteEmptyClaimIsGuardedByTheOwnershipGeneration`、`TestRealRouteFollowsOwnershipAcrossTransferAndKill`
- [outbox_crash_integration_test.go](../../../framework/remoteentity/outbox_crash_integration_test.go)：`TestRemoteOutboxCrashHelper`、`TestRealRemoteOutboxRecoversAfterCommitBeforePublicationCrash`
- [outbox_test.go](../../../framework/remoteentity/outbox_test.go)：`TestOutboxFailedFirstPageDoesNotStarveLaterTransaction`、`TestOutboxIndependentTransactionsPublishWhileOverlappingTransactionWaits`、`TestOutboxWorkerLimitAndCancellationRetainUnpublishedTransactions`、`TestExplicitOutboxRecoveryIsDrainedBeforeStop`、`TestPublicationFailureDoesNotBlockLaterProjection`，发布归属看 `TestOutboxWriterPublishesItsOwnCommitBeforeOtherCoordinators`
- [owner_startup_election_integration_test.go](../../../framework/remoteentity/owner_startup_election_integration_test.go)：`TestMirrorLocalOwnerStorageInitSurvivesAMongoElection`
- [ownership_redis_integration_test.go](../../../framework/remoteentity/ownership_redis_integration_test.go)：`TestRealRemoteOwnershipClaimAndTransfer`
- [ownership_test.go](../../../framework/remoteentity/ownership_test.go)：`TestConcurrentOwnershipClaimElectsExactlyOneOwner`、`TestOwnershipModeTransitionsAdvanceMarkerEpoch`、`TestEnterSharedPromiseLostReplyFollowsAuthorityIntoSharedMode`、`TestEnterSharedPromiseLostReplyFreezesUntilAuthorityAnswers`、`TestLeaveSharedPromiseLostReplyFollowsAuthorityIntoLocalOwned`、`TestExclusiveOwnerAnswersOwnershipQueriesFromItsCache`、`TestOwnershipQueryReadsTheAuthorityUnlessHeldExclusively`，实体归属守卫看 `TestForeignKindIsRejectedBeforeOwnershipClaim`
- [pipelined_contract_test.go](../../../framework/remoteentity/pipelined_contract_test.go)：`TestPipelinedRemoteBatchLocalRecordIsFsyncedBeforeVisible`、`TestPipelinedRemoteOutcomeMatchesStrict`
- [process_lock_integration_test.go](../../../framework/remoteentity/process_lock_integration_test.go)：`TestRemoteLeaseProcessHelper`、`TestRealRemoteProcessKillRecoversLease`、`TestRealRemoteProcessPartitionFencesOldOwner`、`TestRealRemoteColdAdmissionDeadlineUnderLatency`、`TestRealRemoteDurableAuthorityProcessPartition`
- [redis_acquire_unknown_integration_test.go](../../../framework/remoteentity/redis_acquire_unknown_integration_test.go)：`TestRealVersionedLockReacquiresAfterAcquireReplyLost`、`TestRealVersionedLockReacquiresAcrossUnknownChain`、`TestRealVersionedLockLateAcquireScript`
- [redis_lock_integration_test.go](../../../framework/remoteentity/redis_lock_integration_test.go)：`TestRealVersionedLockExactCounters`、`TestRealVersionedLockCounterFailureDoesNotLeaveOwner`、`TestRealVersionedLockRenewExpiryAndHandoff`
- [redis_touch_generation_integration_test.go](../../../framework/remoteentity/redis_touch_generation_integration_test.go)：`TestRealVersionedLockNextWriterLocksWhileOldRenewalReplyIsLate`、`TestRealVersionedLockRenewalGoroutineObservesExpiryThenNextWriterLocks`
- [redis_unlock_outage_integration_test.go](../../../framework/remoteentity/redis_unlock_outage_integration_test.go)：`TestRealVersionedLockReacquiresAfterUnlockOutage`、`TestRealVersionedLockUnknownReleaseDefersToOtherHolder`
- [rejected_write_test.go](../../../framework/remoteentity/rejected_write_test.go)：`TestRejectedMemoryWriteIsNotCarriedByNextWrite`、`TestRejectedMemoryWriteAfterQuarantineIsNotCarriedByNextWrite`、`TestDefinitelyRejectedMemoryWriteIsNotCarriedByNextWrite`、`TestRejectedMemoryWriteReloadsFromAuthority`、`TestDefinitelyRejectedMemoryWriteReloadsFromAuthority`
- [replay_test.go](../../../framework/remoteentity/replay_test.go)：`TestCommittedReplayPreservesNewerLiveFenceAndDirtyState`、`TestMemoryLostCommitReplyKeepsFinalizerOwnership`、`TestBackendForwardsConcurrentCommitCapability`、`TestAdmittedTransactionStatusRefreshesDurableRejection`、`TestCommittedTrackerSurvivesFailedReplayPublication`
- [reply_sentinel_table_test.go](../../../framework/remoteentity/reply_sentinel_table_test.go)：`TestRemoteUnknownOutcomeRepliesHitDecisionTableRow2`、`TestRemoteFinalizeRejectionReplyHitsDecisionTableRow12`、`TestRemoteRejectedAfterLocalCommitReplyHitsDecisionTableRow4`、`TestRemoteWALCommitFailureNeverRepliesRemotePartRejected`、`TestRemoteStrictTrackerEvictedAfterCommitReplyHitsDecisionTableRow2`
- [snapshot_client_test.go](../../../framework/remoteentity/snapshot_client_test.go)：`TestSnapshotClientHasNoWriteCapability`、`TestSnapshotClientReadsWhatTheOwnerPublishesInTheSameProcess`、`TestSnapshotClientLinearizableNeedsADeclaredLoader`、`TestSnapshotClientStartFailureLeavesNoSubscription`、`TestSnapshotClientStopContract`
- [snapshot_l2_consistency_test.go](../../../framework/remoteentity/snapshot_l2_consistency_test.go)：`TestDeleteWatermarkHoldsInL2AgainstAnInflightLoadOnAnotherNode`、`TestDeleteWatermarkHoldsInL2AgainstALateReplicaOnAnotherNode`、`TestDeleteWatermarkControls`、`TestLateReplicaOnColdNodeDoesNotPinL1BelowSharedL2`、`TestAuthoritativeLoadThatLosesTheL2RaceReturnsTheNewerSnapshot`
- [snapshot_l2_key_prefix_integration_test.go](../../../framework/remoteentity/snapshot_l2_key_prefix_integration_test.go)：`TestRealSnapshotL2KeyPrefixOnRedis`、`TestRealSnapshotL2KeyPrefixOnRedisCluster`
- [snapshot_l2_test.go](../../../framework/remoteentity/snapshot_l2_test.go)：`TestRemoteSnapshotL2RejectsDelayedPublisher`、`TestRemoteSnapshotL2RejectsSameVersionDifferentContent`、`TestL2RejectsSameVersionWithADifferentSchemaOrCodec`、`TestL2ComparesVersionsExactlyBeyondFloatPrecision`、`TestRemoteSnapshotL2DeleteAtVersionKeepsNewerSnapshot`
- [snapshot_l2_tombstone_integration_test.go](../../../framework/remoteentity/snapshot_l2_tombstone_integration_test.go)：`TestRealSnapshotL2StaleWriteIsReportedAndNotPinnedInL1`、`TestRealSnapshotL2TombstoneFencesEveryWriter`
- [snapshot_l2_tombstone_wait_integration_test.go](../../../framework/remoteentity/snapshot_l2_tombstone_wait_integration_test.go)：`TestMirrorLocalTombstoneSurvivesAFailoverOnlyWithWait`、`TestMirrorLocalTombstoneWaitOnClusterGoesToTheKeysPrimary`
- [snapshot_l2_watermark_bench_integration_test.go](../../../framework/remoteentity/snapshot_l2_watermark_bench_integration_test.go)：只有基准 `BenchmarkRealB2PublishWarm`、`BenchmarkRealB2ReplicaCold`、`BenchmarkRealB2CachedHit`、`BenchmarkRealB2CachedReconfirm`
- [snapshot_l2_watermark_matrix_integration_test.go](../../../framework/remoteentity/snapshot_l2_watermark_matrix_integration_test.go)：`TestRealB2WatermarkMatrixStandalone`、`TestRealB2WatermarkMatrixCluster`
- [snapshot_replay_jetstream_integration_test.go](../../../framework/remoteentity/snapshot_replay_jetstream_integration_test.go)：`TestRealJetStreamReplayAfterL2ExpiryDoesNotResurrect`
- [snapshot_replica_test.go](../../../framework/remoteentity/snapshot_replica_test.go)：`TestApplyReplicaRefusesPayloadIdentityThatContradictsTheEnvelope`、`TestReadRemoteSnapshotMonotonicMissLoadsAuthorityOnce`、`TestReadRemoteSnapshotMonotonicBelowMinimumLoadsAuthorityOnce`、`TestSnapshotReplicaAuthoritativeRepairAdmission`、`TestApplyReplicaPromiseDelayedDeleteKeepsNewerSnapshot`
- [transaction_tracking_test.go](../../../framework/remoteentity/transaction_tracking_test.go)：`TestFlushRemoteAllKeepsTrackersAcrossConcurrentEviction`、`TestInvalidRemoteApplyDoesNotConsumeTrackerCapacity`、`TestRemoteTrackerEvictionUsesFirstCompletionAndKeepsPending`、`TestRemoteTrackerTTLPrunesOnlyExpiredCompletions`、`TestInvalidRemoteApplyPreservesExistingCompletion`
- [unresolved_rejection_race_integration_test.go](../../../framework/remoteentity/unresolved_rejection_race_integration_test.go)：`TestRealMongoRejectionWaitsForInFlightCommitThenReportsApplied`、`TestRealMongoRejectionWinsAfterInFlightCommitAborts`、`TestRealMongoRejectionFirstAbortsTheInFlightCommit`
- [versioned_lock_generation_test.go](../../../framework/remoteentity/versioned_lock_generation_test.go)：`TestVersionedLockNewGenerationRenewsWhileOldTouchGoroutineExits`、`TestVersionedLockTouchRestartStressNoLostRenewal`、`TestDelayedUnlockCannotClearReacquiredGeneration`
- [versioned_lock_test.go](../../../framework/remoteentity/versioned_lock_test.go)：`TestVersionedLockReacquiresAfterAcquireReplyLost`、`TestVersionedLockLostAcquireDefersToOtherHolder`、`TestVersionedLockUnsentAcquireKeepsUnknownReleaseReclaimable`、`TestVersionedLockReacquiresAcrossUnknownChain`、`TestVersionedLockLateAcquireScriptCannotTakeNewGeneration`
- [write_admission_test.go](../../../framework/remoteentity/write_admission_test.go)：`TestColdRemoteAdmissionHonorsCallerCancellation`、`TestRemoteBatchSharesOneBoundedAdmissionDeadline`、`TestAuthorityLockUsesDurableVersionAndCleansFailedAdmission`、`TestAuthorityLockRetriesKnownLeaseExpiryBeforeBusinessAdmission`、`TestRemoteWriteBudgetIsIndependentAndNonBlocking`。另外两个测的是认领边界：`TestRequestOnAnEntityThatDoesNotExistClaimsNothing` 确认读写不存在的实体不会认领；`TestReadsBeforeWritesOnSharedAndExclusiveEntities` 确认共享实体先读之后两个进程都能写，别的进程读独占实体会被 fence。

</details>

## 6. 运行测试

改完代码，先跑受影响的包。涉及并发的改动加 `-race`。行为变化跨包时跑全仓。

```sh
go test -count=1 ./framework/remoteentity/ ./infra/network/bus/ ./infra/network/ownerroute/
go test -race -count=1 ./framework/remoteentity/
go test ./...
```

需要真实依赖的测试带 `integration` 构建标签，要先起本机依赖。可以用下面这些入口：

| 入口 | 做什么 |
| --- | --- |
| `bash wiring/scripts/integration/dataengine-env.sh test` | 起共享隔离环境（Mongo 副本集、NATS JetStream、Redis），用 `-tags=integration` 跑包括 `./framework/remoteentity`、`./infra/network/bus` 在内的集成套件，再跑生成工程里的真实依赖用例 |
| `bash scripts/test-remote-matrix.sh` | 先 source 隔离环境的 `env.sh`。串行跑 Remote 的故障矩阵：进程杀死与分区、Redis Cluster 切主、outbox 接管、Mongo / NATS 故障下的各种持久化策略 |
| `scripts/mirror-local.sh test-core` | 在脚本自起的私有依赖进程上跑 remoteentity 的 `^TestMirrorLocal` 用例（用 `ROOST_MIRROR_LOCAL_CORE_RUN` 覆盖），再跑 versionstore 的 Redis Cluster 用例、game-demo 的真实依赖用例和 DataEngine 大积压恢复，结束后清理 |
| `scripts/mirror-local.sh bench <输出目录>` | 在私有依赖进程上跑 `BenchmarkMirrorLocal*`，结束后清理 |

单独跑 Redis Cluster 用例时设置 `ROOST_REMOTE_CLUSTER_IT=1`，L2 键前缀的 Cluster 用例也认 `ROOST_REVIEW_CLUSTER=<addrs>`。隔离环境的命令、根目录和端口见[集成测试环境脚本](../../../wiring/scripts/integration/README.md)。

改了生成器相关的代码，重新生成后确认没有漂移，再在正式的消费工程里跑一遍。

容量数字只有拿到新的测量结果才能改。性能结论见[性能报告](../../performance/README.md)。

## 限制

- outbox 只保证按依赖顺序尝试发布，前序发布失败时后继仍会被尝试，消费方要靠版本和水位丢弃陈旧状态。
- 不分页的自定义 outbox 存储每次都从头读，满页（256 项）里有宽限期内的留存提交时会结束本轮扫描，这一页之后的提交要等页里的提交发布腾出位置后才读得到。需要连续推进时，让存储实现 `entity.IRemoteCommitOutboxPager` 的游标分页。
- 不带 `-tags integration` 时，集成测试文件不参与编译，`go test` 输出的 ok 不包含它们。要验证真实依赖下的行为，用第 6 节“运行测试”的脚本入口。
- 带了标签但没 source 环境的 `env.sh`，或没设对应的准入变量时，集成测试会 SKIP 而不是失败。看到 SKIP 要起环境后重跑，不能当作通过。
- `TestMirrorLocal*` 和 `BenchmarkMirrorLocal*` 还要求 `ROOST_MIRROR_LOCAL=1`，在 `dataengine-env.sh test` 里会跳过。要跑它们，用 `scripts/mirror-local.sh test-core` 或 `bench`。
