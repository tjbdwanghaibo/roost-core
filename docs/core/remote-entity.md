# Remote Entity 生产协议

本文定义一笔 Managed Remote Entity 写入从准入、存储事务、WAL/Outbox 发布到多实例路由与所有权管理的完整生产协议，适用于自定义存储后端、排查写超时或版本冲突以及规划实体服务多实例部署。

概念入门与“写本地 Entity、读 Remote View”用法见 [Remote Entity 与 Mirror](remote-mirror.md)。

```mermaid
sequenceDiagram
    participant C as 调用方 / 路由 RPC
    participant O as Owner 进程 (RemoteEntityManager)
    participant W as 本机 WAL + Projector
    participant M as MongoDB (_meta / DAO / Outbox)
    participant B as Outbox 协调者 & Redis L2

    C->>O: 声明目标实体进入写准入
    O->>O: 1. 写门 + 所有权读锁 (共享模式另取分布式锁 + GrantWrite)
    O->>O: 2. 业务池执行 Handler，Entity 锁内冻结 RemoteCommit
    O->>W: 3. 写入 WAL (codec 7) 或 memory 档直写 Mongo
    W->>M: 4. 单 Mongo 事务：CAS _meta + 写 DAO + 权威快照 + Receipt/Outbox (Applied)
    M-->>B: 5. 唤醒 Outbox 协调者 (同实体保序发布)
    B->>B: 6. 发布 L2/SyncBus 快照并标记 Committed
    B-->>O: 7. 确认写者实例版本向量，释放写门与 Fence
```

所有 Remote 写入严格走同一条链路：**Nest 声明目标实体 → 按全局顺序取写门、所有权读锁与（共享模式）分布式锁 → Entity 锁内冻结 commit → 写 WAL 或同步执行 Mongo 事务 → 发布快照与 Outbox → ACK 脏位 → 释放 Fence**。

## 1. 一致性向量与 MongoDB 存储事务

每次提交同时携带并校验四个正交维度（幂等键为 `TransactionID`）：

| 维度 | 校验规则 |
| --- | --- |
| `StateVersion` | 严格等于 `BaseVersion + 1` |
| `MarkerEpoch` | 所有权代际，单调递增 |
| `RouteEpoch` | 路由代际，单调递增 |
| `LockFence` | 仅在**共享模式**参与权威校验（每次 `GrantWrite` 分配非零值）；独占写不取写许可，投影不校验它 |

### 单 Mongo 事务原子写入

`framework/remoteentity.MongoCommitter`（通过 `wiring/remoteentity.WithMongoStorage(loader)` 装配，内部组合成完整 `IRemoteEntityBackend`，缺项编译期即报错）在同一个 MongoDB 事务内原子完成四步：

1. 对 `_remote_entity_meta` 执行 CAS：校验 `_ver == BaseVersion`、`_owner_epoch`、`_owner_route`；共享模式额外校验 `_grant_fence` 与非空 `_grant_token`。
2. 写入全部 DAO 整文档更新或执行完整删档集合（`RemoteDataDelete` 由 codegen 生成）。
3. 写入权威快照（除非实体声明了 `snapshots=none`）。
4. 写入事务回执与状态为 `Applied` 的 Outbox 记录。

多实体写要求后端实现 `IRemoteAtomicBatchCommitter`，不支持时直接 fail-fast，绝不退化为逐实体提交。

### 绑定 DAO 库名映射与在 Remote Handler 中发 Effect

- **DAO 库名映射**：只向 DataEngine 注入一次（`MongoStoreConfig.Databases`）。`engine.Assemble` 或 `MongoStore.SetRemoteProjection` 会自动把同一张表绑定给实现了 `dataengine.DatabaseMapBinder` 的 `Backend` 与 `MongoCommitter`（已绑不同表会报错拒绝覆盖；未绑表读写带库名 DAO 返回 `dataengine.ErrDatabaseMapNotBound`）。若 Remote 需在接入投影前先恢复写 DAO，提前调用 `Backend.BindDatabaseMap` 绑定同一张表。
- **Remote handler 内 `nest.Emit` / `saga.EmitStart`**：允许在 Remote handler 中发送 effect 或启动 Saga（`memory` 档自动升为 `strict`），effect 与 Remote 写同进一条 WAL 记录与同一个 Mongo 投影事务，失败同回滚。注意：**Saga 原生步骤本身仍不能写 Remote 实体**（见 [Saga 契约参考](saga-reference.md)）。

## 2. WAL、Outbox 发布归属与慢发布隔离

Nest WAL 以 codec 7 持久化完整 `RemoteCommit`（含 mutation、delete、snapshot 与 invalidation）。`async` handler 在 WAL 准入后即可返回，写门仍由 finalizer 持有直到后端状态确认。

提交状态分两阶段推进：Mongo 事务先置为 **`Applied`** → 唯一的 `RecoverOutbox` 协调者完成快照与复制发布后置为 **`Committed`**。`ApplyRemoteCommits` 成功仅表示回执已持久，需要等待发布完成须调 `FlushRemoteTransaction`；`memory`、`strict`、`pipelined` 的回复与写额度释放都不会提前在 `Applied` 时放行。

### Outbox 发布归属与宽限期代发

每个进程都会扫描共享 Outbox 中的 `Applied` 记录，但等待确认的 tracker 仅存在于原写者进程内存。为避免其他进程抢先代发导致活着的写者等不到通知而卡住写门，事务记录写入 `writer_sid` 与 `created_at`，按以下规则分工：

| 情形 | 由谁发布 | 时机 | `remote_entity.outbox.takeover_total` 标签 |
| --- | --- | --- | --- |
| 本进程写入，或无 `writer_sid` / `created_at` | 扫到的进程 | 立即发布 | — |
| 同 `sid` 重启后发现旧进程遗留提交 | 新进程 | 启动恢复时立即发布 | — |
| 他进程写入，且同一页存在同实体的后续提交待发 | 扫到的进程 | 立即先于后继发布（原写者必然已失权） | `reason="successor"` |
| 他进程写入，且超过 `remote_entity.outbox_takeover_grace` 仍为 `Applied` | 扫到的进程 | 超过宽限期后代发（扫描时按最早到期时刻 `armOutboxTakeover` 预约唤醒） | `reason="grace"` |

关键边界与运维要求：

- **宽限期下限**：`remote_entity.outbox_takeover_grace` 默认且不得小于 `finalize_projection_timeout`（30s），防止写者被代发后额外空等一个完整收尾周期。
- **无周期轮询**：触发扫描仅靠本进程写入唤醒、启动恢复或到期预约唤醒；写者崩溃后如果集群完全没有其他进程扫描过 Outbox，遗留提交要等到同 `sid` 重启或下一次别处写入时发布。同实体保序也只在一页内尽力保障，跨页或跨节点时钟乱序时旧提交晚到会被版本水位丢弃。
- **时钟同步要求**：宽限期拿写者的 `created_at` 与代发方本地时钟比较，实际保护窗口为 `宽限期 − Δ`（Δ 为代发方快于写者的时钟差）。Δ 逼近宽限期会导致活着的写者被抢先代发、strict 写超时答“结果未知”并拉高 `finalize_projection_timeout_total` 与 `write_gate_timeout_total`。**各节点必须部署 NTP / chrony，将时钟偏差控制在 1 秒以内并配置告警。**

### 持久拒绝（Rejected）与并发发布

- **Rejected 仅来自 Durability 0（`memory`）**：直写权威被明确拒绝，或结果未知后由 finalizer 调用 `RejectUnresolvedRemoteCommits` 按同一事务 `_id` 落盘拒绝记录。拿到 Rejected 后依次回滚、隔离、释放写门并仅从内存卸载，回复 `nest.ErrRemotePartRejected`。
- **Durability 1/2/3（WAL 档）无 Rejected**：投影冲突直接报 `ErrProjectionConflict` 并触发进程级 fail-stop，因此 `strict`/`pipelined` 失败一律包裹 `entity.ErrRemotePersistenceIndeterminate`，finalizer 读不到结论时只隔离重试而不写拒绝。
- **发布并发与慢发布转后台**：`remote_entity.outbox_publish_workers` 默认 `32`（范围 1–64，直接影响 `strict` 写吞吐）。一页内无新任务可派且在途发布持续 100ms 无完成时，协调者会将慢发布转入后台（计 `remote_entity.outbox.detached_total`）并继续扫描下一页（同实体后继仍等它完成，停机时须全数排空），防止单笔慢发布拖垮整页并发额度。
- **快照发布分片**：`RemoteSnapshotCache` 采用 64 把按 `entity.EntityIDStripe` 整 key 哈希的分片锁（避开实体 ID 低 10 位 kind/category 导致的同 kind 热点冲突）。未发布记录不设 TTL，仅 `Committed` 记录进入过期回收。

## 3. 独占写准入、版本对齐与多写者重载

独占写准入建立在 **“同一实体同一时刻仅有一个 Owner”** 的前提上（由 App 单实例锁与 fail-stop 保障，详见[App 生命周期](../internals/01-app-lifecycle.md)）。

### 稳定持有零权威读与三类对齐时刻

当所有权缓存表明本 `sid` 独占、且当前内存实例已在该租约下对齐（`heldExclusively`）时，写准入**零 Mongo 读写**（不调用 `GrantWrite`，也不按 `marker_cache_ttl` 刷新）。本地实例可能落后权威的入口仅有三类，每类之后的首次准入执行一次只读 `ReadAuthorityState` 对齐版本：

1. **加载**：冷加载或仅内存卸载后重新加载（实例指针已换）；
2. **取得归属**：首写认领（直接用插入带回的状态，不多读一次）、所有权转入、同 `sid` 崩溃重启、起服预加载或路由前置检查冷加载（租约代际已变）；
3. **从共享退回独占**：`LeaveRemoteSharedMode` 推进了 `MarkerEpoch`。

其他关键规则：

- **不认领不存在的实体**：无所有权记录且内存无实例时，先冷加载确认存在；不存在直接答 `entity_not_found`，不插入空认领。
- **只读请求同样过写门**：handler 不改持久字段时不写 WAL 也不发 Mongo 命令，但仍经过写门并占 `max_concurrent_writes` 名额，防止读到在途未决或待回滚写入（写额度满时读同样报 overloaded）。
- **所有权查询缓存快路径**：`Manager.GetRemoteOwnership` 在稳定独占持有且非阻塞取到所有权读锁、实例状态可写时直接返回本地缓存（省去一次 `_remote_entity_meta` 点读），其余状态（共享、转出中、Fenced、非持久存储等）回读权威。
- **单实例前提被破坏时的兜底**：Mongo 投影 CAS 冲突记录 ERROR 并计 `remote_entity.commit_conflict_total`；`memory` 档按持久拒绝回滚卸载，WAL 档直接 fail-stop 交由运维与单实例锁裁决。
- **确认时认写者**：独占写 `LockFence` 不递增，因此 `acknowledgeRemoteCommit` 要求该 wrapper 此刻正由本事务持有写门（释放后仅对结果已匹配的版本幂等放行），非写者跳过确认并计 `remote_entity.foreign_ack_skipped_total`。

### 多写者本地副本重载

共享模式取到写许可或独占模式对齐时，若本地实例版本落后于权威或停在 `Fenced`，框架经业务池续行调用 `Backend.UnloadRemoteEntity`（正式 loader 使用 `ManagerAccess.Unload`，不删持久数据）仅从内存卸载后，再从权威重建最新版本执行 handler（卸载收尾窗口返回可重试的 `entity.ErrRemoteEntityReloading`；自定义 loader 未实现 `IRemoteEntityUnloader` 时返回 `ErrRemoteVersionConflict` / `ErrRemoteFenced`）。在 handler 外调用 `EntityManager.Destroy(deletePersisted=true)` 时因持锁不卸载，落后会按版本冲突拒绝，需待下次写准入重载后再删。直接旁路读内存里的 Remote 实例可能读到旧值，跨进程读取一律走快照。

## 4. 共享 Kind（`ownership=shared`）与归属守卫

### 声明天生共享的 Kind

在实体注解中写 `//roost:entity … remote=managed ownership=shared`（生成注册代码自动调用 `entity.DeclareRemoteSharedKind(kind)`）：

- 首次写入通过 `ClaimAuthorityState(..., shared=true)` 一次原子 `InsertOne` 写入 `_owner_shared=true`（代际 1/1），两个进程并发首写均成功，无需先独占再切共享；认领后崩溃留下的共享空记录不影响他人写入。
- **不可退回独占**：`LeaveRemoteSharedMode` 直接返回 `ErrRemoteOwnerTransition`；`ListOwnedRemoteEntities` 不枚举共享实体；要求使用 Mongo 持久权威（自行装配 Redis marker 等非持久所有权存储时认领返回 `ErrRemoteWriteCapabilityDisabled`）。
- 每次读写均走分布式锁 + `GrantWrite`，无独占快路径（典型用例：facebook 收件箱、team 队伍）。

### 实体归属守卫（`ForeignKinds`）

为了防止非归属服务误向新实体发起首写认领，在非归属服务传入 `wiring/remoteentity.WithForeignKinds(kinds...)`（生成工程由 `service=<name>` 自动推导）：

- `PrepareRemoteWriteBatch` 及所有权转换入口在读写任何记录前直接返回不可重试的 `entity.ErrRemoteKindNotOwned`（计 `remote_entity.foreign_kind_rejected_total`）；
- 不影响 `GetRemoteOwnership` 和快照读；守卫仅检查本进程，各服务配置须完整覆盖。

## 5. 多实例路由登记、空认领与预加载

当归属服务运行多个实例时，通过 `wiring/remoteentity.WithRouteKinds(kinds...)` 在 Redis 维护路由提示（键 `<l2_prefix>:remote_entity:route:<EntityID>`，值 `<owner_sid>:<MarkerEpoch>`，默认 TTL 30s、每 10s 批量续期 1000 个）。三个 Lua 脚本均按值比较：登记拒绝比现有代际更旧的写入，续期与删除仅在值完全一致时生效，全部在实体写门下与所有权变更串行。

- **查找顺序（`RouteLookup.LookupOwner`）**：先查 Redis，未命中或 Redis 异常回退查 Mongo `_remote_entity_meta`（Redis 不可用不影响写准入正确性）。由于 Remote 实体不空闲卸载，登记表随已加载实体数增长，续期流量约“实体数 / 10s”。若某 Owner 永久下线且同 `sid` 不再拉起，虽 Redis TTL 过期，但 Mongo 元数据仍指向该 `sid`，需以同 `sid` 拉起恢复或转移。
- **路由前置检查（`Manager.ServeRoutedRequest`）**：本进程已登记直接零 I/O 返回本 `sid`；无记录答不存在且**不认领**；Owner 为他人返回新 Owner；Owner 为本 `sid` 则冷加载并登记（若为删档返回 `ErrAuthorityEntityDeleted`，若为空认领返回本 `sid` 且不登记）。
- **起服预加载与按 Owner 枚举**：`WithPreloadKinds` + `RemotePreloadMod` 在启动期通过 `{_owner_sid: 1}` 索引并发（16）加载本 `sid` 独占实体并登记路由；`Manager.ListOwnedRemoteEntities(ctx, kinds, after, limit)` 按 ID 升序分页（每页上限 1000）供运维迁移使用（只能在 I/O 段调用）。

### 空认领与清理命令

若新建实体已在内存中、写准入插入了第一代所有权记录（`_ver=0`）但事务随后因业务拒绝回滚或崩溃，就会留下**空认领**（计 `remote_entity.empty_claim_total{event="left"}`）。空认领不会被自动删除，也不会阻碍同 ID 再次 `GetOrCreate`，其他请求则答 `entity_not_found`。

通过 ops `/admin/execute` 在 Owner 进程执行内置运维命令清理：

```json
{"name": "remote_entity.empty_claims", "payload": {"kinds": [12], "limit": 100, "delete": true, "reason": "cleanup"}}
```

不传 `delete: true` 时仅分页列出候选；传入后对每个候选在写门与所有权写锁下复核（`_ver=0`、非墓碑、内存实例为版本 0 或冷加载确认不存在），再以 `_owner_sid`/`_owner_shared=false`/`_owner_epoch`/`_owner_route`/`_ver=0` 做条件 `DeleteOne`，安全清理且同步删除路由登记。

## 6. 读取一致性、启动约束与写入入口边界

### 快照读取

业务读 `RemoteSnapshotEnvelope`（载荷 `FrozenRemoteSnapshotPayload`，L1 命中零拷贝、解码时拷贝）。同一 `(epoch, version)` 若 CRC64 checksum（Mongo 中固定存为 8 字节 Binary）不同会直接拒绝。`Cached` / `Monotonic` / `Linearizable` 三档策略与兴趣软状态（半个 TTL 内不重复发 renewal）按 [Remote Entity 与 Mirror](remote-mirror.md#3-快照发布与三级数据视图) 执行。

### 启动强制依赖

`RemoteEntityMod` 启动前必须具备五项能力，缺一即启动失败，且 Start 后封存不可热替换：Redis versioned lock、跨服 SyncBus、`IRemoteAtomicBatchCommitter`、`IRemoteSnapshotLoader`、`IRemoteCommitOutbox`。正式部署统一以 Mongo 为所有权权威，不用 Redis marker。

### 写入入口边界

- **禁止 Broadcast 与匿名 callback**：无原子事务边界，跨实体写请使用声明目标的 Multi handler。
- **handler 内只能持久写本消息声明的 Remote 托管实体**：`Cast` 到未声明 Remote 实体返回 `entity.ErrRemoteWriteCapabilityDisabled`；在 handler 内 `Create` / `GetOrCreate` 未声明的 Remote 实体并纳入持久事务会返回 `nest.ErrDurableRemoteWriteUnsupported` 并整条回滚。新建 Remote 实体应在 Nest 之外（如 lifecycle `GetOrCreate`）创建，再发一条声明它为目标的消息写入。

## 7. 关键指标与验证命令

核心指标：`remote_entity.exclusive_admission_total{path=held|aligned}`、`remote_entity.commit_conflict_total`、`remote_entity.foreign_ack_skipped_total`、`remote_entity.foreign_kind_rejected_total`、`remote_entity.outbox.takeover_total{reason}`、`remote_entity.outbox.detached_total`、`remote_entity.finalize_projection_timeout_total`、`remote_entity.route_*_total`、`remote_entity.preload_total`、`remote_entity.empty_claim_total`（完整清单见[可观测性](../operations/observability.md)）。

```sh
# 核心单元测试（Outbox 归属、独占准入、所有权查询、读写交错）
GOWORK=off go test ./framework/remoteentity \
  -run 'TestOutbox|TestExclusive|TestOwnershipQuery|TestRequestOnAnEntityThatDoesNotExistClaimsNothing|TestReadsBeforeWritesOnSharedAndExclusiveEntities' -count=1

# 生成工程端到端（需设置 ROOST_DATAENGINE_IT_MONGO_URI / REDIS_ADDR / NATS_URL）
sh scripts/test-remote-generated.sh

# 真实进程 Outbox 代发演练（需隔离环境 + toxiproxy）
ROOST_OUTBOX_DRILL=1 go test -tags integration -run '^TestRealOutbox' -v ./framework/remoteentity
```
