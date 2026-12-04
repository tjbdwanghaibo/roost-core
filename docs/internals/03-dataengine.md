# 03 DataEngine 持久化

DataEngine 把 Nest 事务变更先顺序写入分段 WAL，再异步并行投影到 MongoDB，并驱动事务内暂存的 Outbox Effect 投递与实体冷加载恢复。接入与日常使用见 [DataEngine 使用指南](../core/dataengine.md)、[递归增量持久化](../core/dataengine-incremental.md) 和 [Nest 事务、WAL 与 Outbox](../core/nest-transaction-wal.md)。

## 1. 内部架构与写/读主链路

```mermaid
flowchart LR
  Nest[Nest 事务提交] --> WAL["nestwal 单写者分段日志\n(codec v7, fsync 确认)"]
  WAL --> Proj["Projector (ReplayPass)\n并查集按冲突键分片并行投影"]
  Proj --> BgCK[replayCheckpointWriter\n后台合并 WAL.Ack]
  Proj --> Store["MongoStore\nDatabaseMap 逻辑→物理库映射\nPut($literal) / Patch($set,$unset) / 事务标记"]
  Store --> Mongo[(MongoDB 副本集)]
  Store -- "同事务暂存 Effect\n+ OnEffectsStaged 唤醒" --> Outbox[OutboxWorker\n常数往返 Claim / AckMany]
  Outbox --> JS[NATS JetStream 效果流]
  JS --> Cons["wiring/dataengine.SubscribeEffects\nKeyedDispatcher 同 Key 有序并发\n+ Mongo Inbox 去重"]

  Cold[冷加载 LoadEntity] --> SF[EntityRepository SingleFlight\n等投影完成 → 一致性读 → 校验 → 水合 → 业务池发布]
  SF --> Store
```

## 2. 关键设计不变量与恢复/并发约束

### WAL 解码、持久水位与致命投影冲突

- **单一解码版本**：[framework/nestwal/codec.go](../../framework/nestwal/codec.go) 固定 `codecVersion = 7`，旧格式在解析记录体前直接拒绝，绝不推进 checkpoint。
- **两级确认语义**：WAL 确认成功只表示本地日志已持久，Mongo 投影仍异步进行；提交结果未知必须立即 **fence**。
- **粘滞致命投影冲突**：权威版本 CAS 冲突等致命错误置位粘滞 fatal 终态。每轮 `ReplayPass` 拿回放锁后必须复查 fatal；发生 fatal 当轮仍等已发并行通道返回并只确认连续成功前缀，此后所有回放与 `Flush` 直接返回原 fatal。临时网络错误可重试，ctx 取消不升级为 fatal。

### 并行投影、快路与 `effect_order`

[projector_parallel.go](../../framework/dataengine/engine/projector_parallel.go) 默认开 32 条通道（配置 1–64），在 `Store` 实现 `ParallelProjectionStore` 时启用：

| 机制 | 必须守住的规则 |
| --- | --- |
| **并查集冲突键** | 按文档 `_id`、回执 `Namespace/ID`、effect ID、事务 ID 合并连通分量，同一分量只进同一通道按 WAL 顺序执行；`Key.ID == 0` 独占全局串行屏障 |
| **`effect_order`** | 默认 `entity`（不同实体的 effect 并行投影，同实体仍按 WAL 序）；设为 `wal` 时增加全局 `effectOrderKey` 令全部带 effect 记录串行 |
| **Remote 并发类** | Store 未声明 Remote 适配器支持并发时，全部 Remote 记录共享单一冲突键 |
| **单 mutation 快路** | 快路不写事务标记只靠 `_last_tx` 判重，**仅当本窗口内其全部键都不再出现时才允许走快路**；其余进 `ProjectBatch` 写事务标记 |
| **失败截断与确认** | 任一通道失败即停止补发新单元；窗口结束只对**连续成功前缀**执行 `WAL.Ack`，后缀已成功记录靠事务标记幂等重放，不重复暂存 effect |

### Checkpoint 合并与后台写者

- **合并确认条件**：对实现 `BatchProjectionStore` 且写有事务标记的记录，`ReplayPass` 按「达到 `CheckpointRecords`（默认 256）」「间隔 `CheckpointInterval`（默认 20ms）」「本轮结束」三者之一合并 `WAL.Ack`；单 mutation 快路与非批 Store 仍逐单元立即确认。
- **后台写者边界**（[projector_checkpoint.go](../../framework/dataengine/engine/projector_checkpoint.go)）：`replayCheckpointWriter` **仅存活于单次 `ReplayPass` 内**（受 `replayGate` 单写保护），合并最大进度下标调用同一条 `WAL.Ack` 链（`syncActive → storeCheckpoint → 内存确认 → 回收段`）。`acknowledge` 只能在 `WAL.Ack` 成功后调用；快路单元、并行窗口前、含快路的窗口后及退出 `defer` 都必须同步 `checkpoint(true)` 等待写者落盘。

### 投影写法、冷加载补空与新建写齐

- **`$replaceWith` 必须包 `$literal`**：[mongo_store.go](../../framework/dataengine/engine/mongo_store.go) 单条 Put 使用 `[{$replaceWith: {$literal: doc}}]`，防止业务数据中以 `$` 开头的字符串（如 `"$name"`、`"$$ROOT"`）被 Mongo 当聚合表达式求值或报错。[mongotest.go](../../infra/storage/mongo/mongotest/mongotest.go) 同样按服务端求值语义模拟，禁止退化为字面量直存。
- **冷加载四步严序**：[entity_repository.go](../../framework/dataengine/engine/entity_repository.go) 对同一 ID 合并为 SingleFlight，先等待在途投影，再严格依次执行：`readAggregate`（一次一致性读，驱动重试前清空累积态）→ `checkAggregateSchemas`（全量校验通过前绝不发布半个实体）→ `hydrateAggregate`（解码前先用 `StoredKeySet.WarnUnknown` 对库中未知键打 Warn 计指标但不读入，整文档写回会清除未知键）→ `entity.RunLocal` 回业务池发布。

| `readAggregate` 读到的文档组合 | 分类结果与处理 |
| --- | --- |
| 全部缺失（且 Remote 元数据无墓碑） | `ErrEntityAggregateNotFound` |
| 无活文档，有 DAO 墓碑或 Remote 元数据墓碑 | `ErrEntityAggregateDeleted`（不匹配 not found，防止删档复活） |
| 活文档与墓碑混存，或活文档伴随 Remote 元数据墓碑 | `ErrEntityAggregateCorrupt` |
| 至少一个活文档，其余 DAO 缺失 | 缺的 DAO 按 builder 初值补空（版本 0，记 `dao_filled` 与 WARN），读路径不写库，随**下一笔持久提交**写出 |

- **新建实体必落库**：事务内新建经 `CaptureCreatedEntity` 绑定聚合写齐全部 DAO；事务外直接 `EntityManager.Create` 持久 kind（如登录建号、`EnsureWorld`）由 [entity_create.go](../../framework/dataengine/engine/entity_create.go) 注册的 `entityCreateAdmitter` 自动补一笔 `strict` 独立事务（业务 worker 调用直接报阻塞错误，结果未知触发 fail-stop）。

### 逻辑库名映射（`DatabaseMap`）

WAL 中只记录逻辑库名（Remote 提交 digest 覆盖库名，严禁入 WAL 前改写物理名）。启动时 [wiring/dataengine/databases.go](../../wiring/dataengine/databases.go) 冻结 `DatabaseMap`：配置与回调冲突即拒绝启动，回调仅在 Init 执行一次。

- **双强制点**：DataEngine `MongoStore.physicalDatabase` 与 Remote `MongoCommitter.dataDB`（经 `MongoStore.SetRemoteProjection` 绑定一次）在带库名访问却未绑定映射表时一律返回 `ErrDatabaseMapNotBound`，严禁回退按逻辑名直接开库。
- **启动核对**：`Assembly.Start` 在打开 WAL 后、启动投影回放前，核对 WAL 目录下的 `databases.json`；存在未确认记录且任意逻辑库映射变更时返回 `ErrDatabaseMappingChanged` 拒绝启动。

### 实体卸载、交出与常驻屏障

三类实体下线操作建立在**同一套屏障与锁序**上（DataEngine 通过 `ManagerAccess.WithLocked` 持有实体锁，不直接 import `infra/base/lock`）：

| 操作 | 必须守住的严格步骤顺序 | 核心不变量 |
| --- | --- | --- |
| **运维卸载** (`UnloadEntity`) | 1. 业务池持实体锁 → `heldMu` 登记卸载屏障 → 2. `WaitEntityProjection` → 3. 业务池 `Unload` → 4. `defer` 撤屏障 | 锁序必为 `实体锁 → heldMu`；屏障在 `reserve` 临界区拦截新写返回 `ErrEntityUnloading`，保证卸载后内存与库一致；失败不包 ctx 错以免审计误判 unknown |
| **交出实体** (`HandOffEntity`) | 1. 立卸载屏障 → 2. 等投影排空 → 3. **等 Checkpoint 覆盖已投影记录** → 4. 业务池卸载 → 5. `heldMu` 登记交出屏障后再撤卸载屏障 | 交出后允许外部写者推进文档，第 3 步必须等快路记录被 WAL.Ack 覆盖，否则重放必 fatal；`Release` 须先等冷加载 flight、卸载期间只读副本，再按令牌撤屏障；Remote 托管实体直接拒绝 |
| **常驻实体** (`lifetime=resident`) | 仅 `unloadResident`、`deferEntityDelete`、`RefreshEntity` 三处携带 `WithResidentRelease` 许可可移出内存 | 其余非删档移出均返回 `ErrEntityResident`；注册期强制所有 DAO 为 `dbscope=sid`；`RefreshEntity` 与 `Release` 卸载后立即重新冷加载 |

### Outbox 交付与 Effect 消费语义

- **唤醒 + 常数往返批处理**：投影事务提交后经 `OnEffectsStaged` 触发容量为 1 的 `OutboxWorker.Kick`（合并唤醒，轮询只做兜底）。[outbox_store.go](../../framework/dataengine/engine/outbox_store.go) `Claim` 固定 3 次往返（查候选 → 条件 `UpdateMany` 写随机 `lease_claim` → 按标记读回），批尾经 `AckMany` 一次 `BulkWrite` 按租约核删。
- **消费侧按 Key 并发与背压**：[wiring/dataengine/effects.go](../../wiring/dataengine/effects.go) 通过 `worker.KeyedDispatcher` 实现**同 `Key` 严格有序、不同 `Key` 并发**（`Order=none` 或空 Key 不排队）；采用 `DeferSettle` 推迟结算；在途未结算数达 `MaxAckPending`（默认 256）时在准入处阻塞背压（不 nak，防乱序）；排队期间每 `AckWait/2` 发心跳，handler 开始执行后不再续期，防卡死 handler 无限续命。

| Effect 持久性 | 写入与投递链路 | 发送时机与语义 |
| --- | --- | --- |
| **`EffectReliable`**（默认） | CommitRecord → 投影事务暂存 Outbox → JetStream → Mongo Inbox 按 EffectID 去重 | 至少一次；同实体按 WAL 序，跨实体不承诺全局序（除非 `effect_order=wal`） |
| **`EffectBestEffort`** | 不进 CommitRecord 与 Mongo → 内存队列（默认 8192）→ core NATS 独立主题 `<prefix>_best_effort.<topic>` | 至多一次；仅在事务真实到达持久点后发送（`async` 自动升级 `strict`，Remote 等权威确认），队列满/停机/崩溃可能丢失 |

- **Mongo 部署前提检查**：`infra/storage/mongo/driver` 的 `ValidateDeployment` 启动时拒绝单机与不支持会话的服务端；版本、FCV、`transactionLifetimeLimitSeconds` 与存储引擎等巡检统一由只读工具 [cmd/mongocheck/check.go](../../cmd/mongocheck/check.go) 执行，连接串仅从环境变量读取且错误脱敏。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **数据契约与库映射** | [framework/dataengine/mutation_types.go](../../framework/dataengine/mutation_types.go)、[tracker.go](../../framework/dataengine/tracker.go)、[persist_paths.go](../../framework/dataengine/persist_paths.go)、[databases.go](../../framework/dataengine/databases.go)、[stored_keys.go](../../framework/dataengine/stored_keys.go) | CommitRecord/Mutation 契约、增量路径追踪、逻辑库名映射与未知键告警 |
| **分段 WAL 日志** | [framework/nestwal/wal.go](../../framework/nestwal/wal.go)、[codec.go](../../framework/nestwal/codec.go)、[checkpoint.go](../../framework/nestwal/checkpoint.go)、[databases.go](../../framework/nestwal/databases.go)、[inspect.go](../../framework/nestwal/inspect.go) | WAL 写入/fsync/组提交、codec v7 编解码、checkpoint 槽与段回收、离线巡检 |
| **引擎投影与后台 Checkpoint** | [framework/dataengine/engine/runtime.go](../../framework/dataengine/engine/runtime.go)、[assembly.go](../../framework/dataengine/engine/assembly.go)、[projector.go](../../framework/dataengine/engine/projector.go)、[projector_parallel.go](../../framework/dataengine/engine/projector_parallel.go)、[projector_checkpoint.go](../../framework/dataengine/engine/projector_checkpoint.go) | 回放主循环、并查集并行投影、合并/后台 checkpoint 写者、启动排空 |
| **Mongo 存储、冷加载与屏障** | [framework/dataengine/engine/mongo_store.go](../../framework/dataengine/engine/mongo_store.go)、[mongo_projection.go](../../framework/dataengine/engine/mongo_projection.go)、[entity_repository.go](../../framework/dataengine/engine/entity_repository.go)、[entity_create.go](../../framework/dataengine/engine/entity_create.go)、[entity_unload.go](../../framework/dataengine/engine/entity_unload.go)、[entity_handoff.go](../../framework/dataengine/engine/entity_handoff.go) | `$literal` Put/Patch 投影、冷加载补空/墓碑分类、事务外新建准入、卸载与交出屏障 |
| **Outbox 与 Effect 消费** | [framework/dataengine/engine/outbox_store.go](../../framework/dataengine/engine/outbox_store.go)、[outbox_worker.go](../../framework/dataengine/engine/outbox_worker.go)、[wiring/dataengine/effects.go](../../wiring/dataengine/effects.go)、[effects_best_effort.go](../../wiring/dataengine/effects_best_effort.go)、[databases.go](../../wiring/dataengine/databases.go) | 批量认领/确认、唤醒循环、按 Key 并发消费与 best_effort 发布 |
| **缓存与底层存储驱动** | [framework/cache/store.go](../../framework/cache/store.go)、[infra/storage/versionstore/versionstore.go](../../infra/storage/versionstore/versionstore.go)、[infra/storage/mongo/driver/client.go](../../infra/storage/mongo/driver/client.go)、[infra/storage/mongo/mongotest/mongotest.go](../../infra/storage/mongo/mongotest/mongotest.go)、[infra/storage/redis/cas.go](../../infra/storage/redis/cas.go) | 分层缓存、版本化 KV、Mongo/Redis 驱动与内存语义替身 |

## 4. 验证与回归测试入口

```bash
# 离线单测 + 竞态检测（使用 mongotest 替身与真实文件 WAL）
GOWORK=off go test -race -count=1 ./framework/dataengine/... ./framework/nestwal/... ./framework/cache/... ./infra/storage/versionstore/... ./wiring/dataengine/...

# 高风险专题定向回归（并行投影、后台 checkpoint、库名映射、卸载/交出、新建补空、$literal）
GOWORK=off go test -race -count=1 -run 'Test.*Parallel|Test.*BackgroundCheckpoint|Test.*DatabaseMap|Test.*EntityUnload|Test.*HandOff|Test.*ColdLoad|Test.*Dollar' ./framework/dataengine/engine/

# 逻辑库名静态守卫与 mongocheck 巡检工具
GOWORK=off go test -count=1 -run TestNoMongoDatabaseOpenedWithALogicalDAOName .
GOWORK=off go test -race -count=1 ./cmd/mongocheck/...

# 真实 MongoDB 副本集 + NATS JetStream + Redis 集成套件
bash wiring/scripts/integration/dataengine-env.sh test
```

> 改了 `store` 字段、清理旧键或数据库映射时，同步核对 [业务 Schema 迁移](../operations/schema-migration.md)。
