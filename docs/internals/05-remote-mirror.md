# 05 Remote Entity 与 Mirror

Remote Entity 负责跨进程共享实体的权威写入、所有权流转与原子落库，Mirror 负责将已提交快照经 L2 缓存与 JetStream 同步到只读节点。接入与线上协议详解见 [Remote Entity 与 Mirror 使用指南](../core/remote-mirror.md) 和 [Remote Entity 协议参考](../core/remote-entity.md)。

## 1. 内部架构与写入/复制链路

```mermaid
flowchart TB
  Req[Nest 声明 Remote 目标写入] --> Guard[实体归属守卫 ForeignKinds]
  Guard --> CheckFast{heldExclusively?\n独占稳定持有}
  CheckFast -- 是 (零 I/O) --> Admit[写门内准入 writeBatch]
  CheckFast -- 否 --> Auth[刷新/认领权威 ReadAuthorityState / ClaimAuthorityState]
  Auth -- 独占 --> Align[对齐本地副本版本] --> Admit
  Auth -- 共享 --> DLock[Redis 版本化分布式锁 + GrantWrite] --> Align

  Admit --> Commit["Mongo 事务提交 (MongoCommitter)\n权威元数据 CAS + 数据写 + Outbox 记录"]
  Commit --> Final[Finalizer / Tracker 终态跟踪]
  Commit --> Outbox["有界并行 Outbox 发布 (outboxSerial)\n写者立发 / 非写者等宽限期"]
  Outbox --> L2["Redis Snapshot L2 (水位权威 + 墓碑)"]
  Outbox --> JS["NATS JetStream 实时推送"]
  L2 --> Mirror["只读节点 SnapshotClient (L1 + Interest)"]
  JS --> Mirror
```

跨进程命令转发由 `infra/network/ownerroute` 按 owner 路由到本地执行或经 `infra/network/bus` 发往目标进程。

## 2. 关键设计不变量与并发/锁序约束

### 实体归属守卫、写准入路径与锁序

1. **最前置归属守卫**：`Config.ForeignKinds` 判定（`rejectForeignKind`）必须位于写额度、wrapper 创建及一切所有权读写之前，覆盖全部写准入和 `beginOwnershipTransition` 操作（读所有权与读快照不经此检查）。
2. **固定资源锁序**：跨路径严格遵守 **`写门 → 所有权读锁 (ownershipMu) → 分布式锁 → 实体锁`**。当本地副本版本落后或处于 `Fenced` 时（[batch.go](../../framework/remoteentity/batch.go) `loadWriteTarget`），经 `runLocalStep` 卸载旧实例再冷加载（带 `WithRemoteWriteTargetHeld` 的独立删档跳过卸载）。
3. **写准入路径与对齐规则**：

| 准入场景 | 核心路径与 I/O 行为 | 必须守住的边界 |
| --- | --- | --- |
| **独占稳定持有** | `heldExclusively` 命中 → `admitExclusive`（**零 I/O**） | 仅当缓存租约为本 sid 独占**且**当前托管实例正是该租约下对齐过的实例指针；改所有权或换实例必须推进 `MarkerEpoch` 或换指针 |
| **独占刷新对齐** | `ReadAuthorityState` → `alignExclusive` → `markAligned` | 独占不取分布式锁与写许可；元数据 CAS 仅校验 `_ver` 与代际，不含 `_grant_*` |
| **首次认领** | 先 `confirmExistsBeforeClaim` 冷加载 → `ClaimAuthorityState` | **存在确认必先于认领**，不存在时调 `invalidateMarker` 直接返回，禁止残留空认领；`ownership=shared` 直接插共享记录 |
| **共享写入** | `lockSharedWrite`（版本化 Redis 锁 + `GrantWrite`）→ `loadWriteTarget` | 共享元数据 CAS 必带 `_grant_fence` / `_grant_token`，不得与独占混用 |
| **所有权查询** | [ownership.go](../../framework/remoteentity/ownership.go) `GetRemoteOwnership` | 仅在 `retain` + `ownershipMu.TryRLock` + `heldExclusively` + 实例可写时答缓存，否则直读权威；转移中先置 `Draining` |

### 路由提示与删空认领

- **路由只是提示**：[route.go](../../framework/remoteentity/route.go) 路由登记、续期重登与删除均在**实体写门下**与所有权转换串行执行；三个 Redis Lua 脚本全部按值/代际比较（登记比代际、续期不重建键、删除只删己值）；Redis 不可用只计指标不影响写准入。`ServeRoutedRequest` 无所有权记录时直接答不存在，不认领。
- **条件比较删空认领**（[empty_claim.go](../../framework/remoteentity/empty_claim.go)）：仅 owner 在 `beginOwnershipTransition`（持写门 + 所有权写锁）下执行 `DeleteEmptyClaimExpected`，原子校验 owner、非共享、`_owner_epoch`、`_owner_route`、`_ver == 0` 且非墓碑，**严禁拆为先读后按 `_id` 删除或省略 owner 条件**；内存无实例时必须由 loader 返回 `ErrAuthorityEntityNotFound` 确认真为空。删后清除缓存、对齐记录与路由。

### Outbox 有界发布与归属宽限

[outbox_publish.go](../../framework/remoteentity/outbox_publish.go) 由唯一协调者（持 `outboxSerial`）推进，全进程在途发布共享 `outboxSlots`：

| 机制 / 参数 | 默认值或规则 | 核心不变量 |
| --- | --- | --- |
| **页内依赖并行** | 每页 ≤ 256 项，`OutboxPublishWorkers` 缺省 32（上限 64） | 按涉及实体与重复 `TransactionID` 建依赖图，入度为 0 才派发；前序无论成败释放后继，消费方凭版本丢旧 |
| **发布归属宽限** | `selectOutboxPage` + `OutboxTakeoverGrace`（下限 `FinalizeProjectionTimeout`） | 本进程提交立即发；他进程提交必须等宽限期到期或同实体有待发后继才连锁代发，**禁止宽限期内代发**以免原写者 tracker 丢通知 |
| **慢发布转后台** | `outboxStragglerWait` = 100ms（仅后台扫描模式） | 无新可派发项且在途项超 100ms 无完成即标 `detached` 返回，慢项携带 `finalizeCtx + OpTimeout` 自行收尾并重触发扫描 |

### 终态收尾、Rejected 边界与 Snapshot L2 权威性

| 持久化层级 | 失败/冲突时的收尾规则 | 写者确认与边界 |
| --- | --- | --- |
| **Durability 0** | `ApplyRemoteCommits`、同步 `Commit`（无未知哨兵）、WAL 前 `Abort` 与 `rejectUnresolvedMemoryTransaction` 写入 Rejected 并卸载回滚本地副本 | 超时/断线不等于未提交，写额度按真实终态释放 |
| **WAL 级（async / strict / pipelined）** | **绝不产生 Rejected**；权威 CAS 冲突在 MongoStore 投影中包成 `ErrProjectionConflict` 触发 fatal | `acknowledgeRemoteCommit` 须校验 `LockFence`、`StateVersion` 与 wrapper 的 `writingTx`（释放写门清除），防他进程提交推进空闲副本 |

- **L2 水位权威 + Interest 完整校验**：L2 Redis 是快照与删除墓碑水位的权威，Mongo 是数据权威；墓碑版本号严格阻止迟到副本复活旧数据。Interest 必须联合校验非零代际、完整 scope 身份与撤销水位。不分页的自定义 Outbox 存储满页含宽限期留存项时会暂停本轮扫描，需连续推进须实现 `IRemoteCommitOutboxPager`。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **写准入、所有权与分布式锁** | [framework/remoteentity/batch.go](../../framework/remoteentity/batch.go)、[wrapper.go](../../framework/remoteentity/wrapper.go)、[ownership.go](../../framework/remoteentity/ownership.go)、[marker.go](../../framework/remoteentity/marker.go)、[versioned_lock.go](../../framework/remoteentity/versioned_lock.go)、[versioned_lock_lua.go](../../framework/remoteentity/versioned_lock_lua.go) | `beginWrite` 独占/共享准入、稳定持有判断、副本落后重载、版本化 Redis 锁与租约续期 |
| **权威提交、Outbox 与终态跟踪** | [framework/remoteentity/mongo_authority.go](../../framework/remoteentity/mongo_authority.go)、[mongo_committer.go](../../framework/remoteentity/mongo_committer.go)、[outbox_publish.go](../../framework/remoteentity/outbox_publish.go)、[transaction_manager.go](../../framework/remoteentity/transaction_manager.go)、[transaction_tracking.go](../../framework/remoteentity/transaction_tracking.go) | Mongo 元数据 CAS、页内并行 Outbox 调度与宽限接管、Finalizer 与 Rejected 收尾 |
| **路由登记与空认领运维** | [framework/remoteentity/route.go](../../framework/remoteentity/route.go)、[route_store.go](../../framework/remoteentity/route_store.go)、[empty_claim.go](../../framework/remoteentity/empty_claim.go)、[admin.go](../../framework/remoteentity/admin.go)、[assemble.go](../../framework/remoteentity/assemble.go) | Redis 路由 Lua 提示、起服预加载、`DeleteEmptyClaimExpected` 与装配校验 |
| **Mirror 快照与 Interest** | [framework/remoteentity/snapshot_client.go](../../framework/remoteentity/snapshot_client.go)、[snapshot_l2.go](../../framework/remoteentity/snapshot_l2.go)、[syncer.go](../../framework/remoteentity/syncer.go)、[interest.go](../../framework/remoteentity/interest.go)、[interest_refresh.go](../../framework/remoteentity/interest_refresh.go) | L1/L2 水位与墓碑一致性、JetStream 实时推送、同 sid 重启兴趣刷新 |
| **跨进程寻址与总线** | [infra/network/ownerroute/route.go](../../infra/network/ownerroute/route.go)、[bus.go](../../infra/network/ownerroute/bus.go)、[infra/network/bus/bus.go](../../infra/network/bus/bus.go)、[jetstream_rpc.go](../../infra/network/bus/jetstream_rpc.go)、[reliable.go](../../infra/network/bus/reliable.go)、[rpc_dispatch.go](../../infra/network/bus/rpc_dispatch.go) | 按 owner 路由转发、NATS/JetStream RPC、可靠消费死信与按顺序键派发 |

## 4. 验证与回归测试入口

```bash
# 离线单测 + 竞态检测
GOWORK=off go test -race -count=1 ./framework/remoteentity/... ./infra/network/ownerroute/... ./infra/network/bus/...

# 高风险专题定向复测（独占/共享准入、Outbox 接管、Rejected/Indeterminate、L2 墓碑、路由与空认领）
GOWORK=off go test -race -count=1 -run 'Test.*Exclusive|Test.*Shared|Test.*Outbox|Test.*Rejected|Test.*SnapshotL2|Test.*Route|Test.*EmptyClaim' ./framework/remoteentity/

# 真实 Mongo 副本集 + NATS JetStream + Redis 集成套件
bash wiring/scripts/integration/dataengine-env.sh test

# Remote 故障矩阵（进程 kill/分区、Redis Cluster 切主、Outbox 接管；需先 source 隔离环境 env.sh）
bash scripts/test-remote-matrix.sh

# 私有依赖进程上的 MirrorLocal 全套验证（含 Redis Cluster 迁移与 L2 墓碑等待）
bash scripts/mirror-local.sh test-core
```

> 不带 `-tags integration` 时集成文件不参与编译；环境脚本说明见 [集成测试环境 README](../../wiring/scripts/integration/README.md)。
