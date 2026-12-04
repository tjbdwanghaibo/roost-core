# Nest 调度与实体

同一个玩家可能并发发起购买、聊天、领奖等多个操作。Nest 负责安排这些请求在同一实体上的串行顺序，并在持有实体锁的事务边界内安全修改数据。业务开发者只需编写 handler 和 DAO 操作，无需自行建锁、起协程或手工落盘。

编写 handler、配置实体预加载与常驻策略、使用实体事件，或排查回复错误是否允许重试时，查阅本文。底层调度队列与实现走读见[Nest 实现篇](../internals/02-nest-entity.md)。

## 1. 执行模型与三池协作

Nest 接收带有目标实体 ID 声明的消息，依次完成队列准入、同 ID 保序排队、冷实体与 Remote 准备、实体加锁（Guard）、执行 handler 以及事务提交收尾。

为了隔离不同耗时的工作并避免阻塞业务线程，Nest 内部划分为三个执行池：

| 执行池 | 职责范围 | 实体锁权限 |
| --- | --- | --- |
| 短业务池（`nest.short`） | 持有实体锁执行常规低耗时 handler、冻结同步增量、失败回滚 | 允许 Guard 保护访问 |
| 长业务池（`nest.long`） | 职责同短业务池，专供耗时较长的实体 Kind 使用，避免拖慢短业务 | 允许 Guard 保护访问 |
| I/O 池（`nest.io`） | 冷实体加载、Remote 写批次准备与收尾、`nest.Await` 慢查询 | 禁止直接获取 Guard 或 Cast |

```mermaid
flowchart LR
    Sender([业务 Sender / Client]) --> Admit[队列准入与配置快照<br/>共享 ID tail 维护同实体顺序]
    Admit --> Ready{前驱完成且需要<br/>冷加载 / Remote 准备?}
    Ready -- 是 --> IOPool[I/O 池<br/>冷加载实体 / 准备 Remote 批次]
    Ready -- 否 --> Route
    IOPool --> Route{任一目标属于<br/>长业务 Kind?}
    Route -- 否 --> ShortPool[短业务池 worker]
    Route -- 是 --> LongPool[长业务池 worker]

    ShortPool --> Exec[按锁序获取 Guard -> 开启事务 -> 执行 handler]
    LongPool --> Exec

    Exec -->|调用 nest.Await| AwaitRelease[释放 Guard 与 tail<br/>切至 I/O 池执行慢查询]
    AwaitRelease -->|查询结束重新准入| Admit

    Exec -->|返回错误 / panic| Rollback[按策略回滚内存状态 -> 释放锁 -> 回复错误]
    Exec -->|执行成功| Commit{按持久策略提交}
    Commit -->|memory| MemDone[无 WAL -> 释放锁 -> 回复]
    Commit -->|async / strict| SyncCommit[写 WAL / 等待 fsync -> 释放锁 -> 投影与同步 -> 回复]
    Commit -->|pipelined| PipeCommit[锁内 Enqueue 拿 LSN -> 提前释放锁<br/>锁外或完成池等 fsync -> 投影/同步/回复]
```

每个实体 Kind 在初始化时确定其归属的 `BusinessPool`。只要一条消息声明的目标中**包含任意一个长业务 Kind**，整条消息就路由到长业务池。三个池共享同一份实体 ID tail 依赖表，等待前驱完成的任务停留在依赖结构中，不会空占业务 worker。详细的池容量配置与 `Await` 用法见[Nest 三池与异步业务续行](nest-await.md)。

在短业务池与长业务池的 worker 中，必须遵守三条执行纪律：
- **禁止同步等待**：不得阻塞等待网络、磁盘、数据库或另一个 Nest `Request`；需要外部查询时改用 `nest.Await` 切到 I/O 池。
- **禁止自开 goroutine 碰实体**：不能在 handler 内部另起协程并发读写 Entity、Component 或 DAO。
- **禁止在 getter 中隐式 I/O**：`LoadedEntitiesOnly` 仅读取已驻留内存的实体；冷目标必须走调度器的标准冷加载链路。

短业务池的全局共享等待容量缺省为 `65536`（可通过 `nest.short.queue_capacity` 或构造选项覆盖，填 `0` 取缺省），调度器只把前驱已满足的任务交给空闲 worker，不存在固定的 `ID -> worker` 绑定队列。单纯调大队列容量不会提升吞吐，调优时需同时观察最老等待时间与拒绝计数。延时投递任务另享独立的缺省容量预算 `10000`。

## 2. 锁与实体生命周期

### 主从伴生与对等实体组

- **伴生实体（Companion）**：主实体与按同一 `UniqueID` 派生的伴生实体可以由框架提供同进程双向可写访问，业务无需接触底层锁。身份推导、强类型 getter、提交边界上的绑定与解绑详见[Entity 伴生](entity-companions.md)和[DAO 声明的伴生](dao-entity-relations.md)。
- **对等实体组（Peer Group）**：没有主从从属关系的本地实体可加入同一个对等组，在 Nest handler 中按成员 ID 互相修改，或通过 `JoinEntityGroup` / `LeaveEntityGroup` 变更成员关系，详见[对等实体组](entity-peer-groups.md)。

### 声明目标与锁序

消息声明的目标直接决定同 ID 保序关系和冷热加载策略。handler 内的 `Cast` 只能访问本执行段已经声明的目标，并受 category 与 ID 的全局锁序约束。若外部查询后才能确定新增目标，必须通过 `nest.Await` 搭配 `WithResumeTargets` 释放锁后重新准入，不能持锁补登目标。

`GuardScope` 独占当前作用域的锁账本并在退出时统一释放。需要特别注意：**Guard 锁账本仅按实体 ID 记录持有实例，不区分 `EntityManager`**，因此单个 handler 不得跨 `EntityManager` 持有相同 ID 的实体。另外，即便同协程可重入锁，也不能绕过跨实体的全局锁序要求。

### 加载、卸载与删除

- 实体冷加载完成后，任何修改仍须通过 Nest 入口执行。
- 卸载或重载会替换内存中的实体对象实例；依附在旧实例上的协作者（如 Sync 订阅）需重新绑定并重建全量基线。
- 删档请求一旦准入就必须负责到底，调用方取消等待不会撤回已经受理的删除。

### 在 handler 内新建实体

在 handler 里调用 `Create` 创建持久化实体时，框架不会先查数据库，因此传入的 ID 必须是全新分配的（来自 id-gen 或 `EntityManager` 的 ID 生成器）。**切勿复用曾删过档或库里已有记录但未加载的 ID**，否则首次提交在投影落库时会触发版本冲突并导致进程 fail-stop。对于 ID 可能已存在记录的场景（如登录、创角），应使用代码生成 lifecycle 提供的 `GetOrCreate`；若目标已删档，它会返回 `entity.ErrAuthorityEntityDeleted`（客户端错误码 `entity_deleted`）且拒绝重建。

新建持久化实体在提交时，框架会自动为其每个持久化 DAO 写出整份文档（本事务未修改的 DAO 写出零值或初值），即使新建后未改动任何字段也不例外，业务无需手工调用 `MarkPersist(dao, AllFields)`。

不同调用位置的提交归属如下：

| 调用位置 | 提交方式 |
| --- | --- |
| 持久事务 handler 内 | 由当前 handler 事务捕获；若回滚则不落库并撤销内存发布 |
| Nest 业务池之外 | DataEngine 补一笔 `strict` 事务并等待 WAL 刷盘后返回；因其阻塞等待 WAL，严禁在业务 worker 上调用 |
| `durability=memory` 快路径 handler | 不允许新建持久化实体，返回 `nest.ErrMemoryTransactionPersistentWrite` |

如果新建过程失败（如 builder、组件 `Init`、`OnInitFinish` 报错，或发布时撞上同 ID 返回 `entity.ErrEntityExists`），框架会自动撤销该新实体自身 DAO 在当前事务中登记的变更，业务捕获错误后仍可继续提交本次事务的其余改动。唯一例外是：若 builder 失败前已经修改了其他实体，或执行了 `Emit`、`AddReceipt` 等无法逐项撤销的持久操作，`Create` 返回的错误会携带 `nest.ErrFailedCreateLeftEffects`；此时无论业务是否吞掉错误，整笔事务都会在 handler 结束时强制回滚（对应 [§6](#6-判断回复错误是否已提交能否重试) 第 15 行）。

冷加载时如果某个新增的 DAO 尚无对应文档（常见于版本迭代加表），框架按初值补齐并随下一笔持久提交写出，详见[DataEngine](dataengine.md)的“冷加载与 schema”一节。

### 起服预加载

本地实体默认按需冷加载。如果某类实体需要在起服时全部载入内存（例如全服在线挂机的放置玩法、开服即可遍历的房间），在实体注解上声明 `preload=startup`，并可选指定 `preload_order=<N>`：

```go
//roost:entity id=12 name=Hero preload=startup preload_order=2
```

- **执行时机**：生成器为持有该实体的服务装配 `kitdataengine.NewLocalPreloadMod(...)`（Mod 名 `dataengine.preload`，依赖 DataEngine 与 Nest）。它在 DataEngine 回放完 WAL、Nest 启动之后、`Service.Init` 之前运行，确保 `Service.Init` 与首条业务请求都能直接看到已加载的实体。`ManagerMod` 排在预加载之后启动（此时 World 尚未在 `Service.Init` 中创建）。`dataengine.preload` 同时把自己发布到 Registry，供 rehome 等模块通过 `Kinds()` 判断哪些 kind 已由预加载完成核对。
- **枚举范围与顺序**：仅扫描本服主 DAO（`DaoBuilders[0]`）对应的物理库 `<库>_<sid>`，按 `_id` 升序每页拉取 1000 条未删除文档（`_deleted != true`），复走标准共享冷加载路径并在业务池发布（单批最多 16 并发）。`preload_order`（对应 `EntityBuilderParam.LoadPriority`，范围 `0~1000`，默认 `0`）越小越先加载，同优先级并发执行，上一批次全部结束后再开始下一批次。
- **预算控制**：在 `dataengine.preload.*` 下配置，初始化时读取一次：

| 配置键 | 缺省值 | 作用 |
| --- | --- | --- |
| `dataengine.preload.timeout` | `10m` | 预加载总超时，到期立即取消在途任务并使起服失败，防止 Mongo 故障导致无限卡死 |
| `dataengine.preload.max_entities` | 1,000,000 | 全部预加载 kind 合计的实体数上限，超限则起服失败并提示调大上限或取消预加载 |

超限时均返回 `engine.ErrLocalPreloadBudget`。枚举失败（数据库不可达或配置不合规）会直接阻断起服；单个实体加载失败仅记日志与指标并留待按需加载；枚举后已被删除的实体不计入失败。统计结果记录在 `LocalPreloadMod.Report`（包含 `Listed`/`Loaded`/`Deleted`/`Missing`/`Failed`/`Skipped`）与指标 `dataengine.local_preload_total{kind,result=ok|deleted|missing|error|skipped}`。

- **准入过滤**：若模块需要在加载前剔除本服库中的部分实体（例如 rehome 模块跳过换服残留的旧档），可在 `Provide` 阶段以 `wiringde.PreloadAdmitCapability(kind)` 发布 `wiringde.PreloadAdmitter`（`AdmitPreload(ctx, kind, ids) ([]int64, error)`）。被跳过的实体计入 `Skipped`、不占 `max_entities`；准入接口报错则起服失败；每个 kind 至多注册一个准入器。
- **仅列 ID 不加载**：若某模块不预加载实体却需在起服时扫描本服 ID，可调用 `wiring/dataengine` Mod 的 `ListLocalEntityIDs(ctx, kind, after, limit)`（不合规 kind 返回 `ErrLocalEntityKind`）。该方法会阻塞等待数据库响应，只能在 I/O 池或独立 goroutine 中调用。
- **准入前提**：预加载仅支持本地持久实体——不能带 `nopersist`、不能是 `ephemeral`/`runtime_rebuild`，全部 DAO 必须为 `dbscope=sid`（`global` 库跨服共用无法界定归属），也不能是 `remote=managed`（托管 Remote 实体应走按所有权枚举的 `NewRemotePreloadMod`，见[Remote Entity 与 Mirror](remote-mirror.md)）。若工程中有多个同时包含 Nest 与 DataEngine 的服务，注解必须显式指定 `service=`。

注意：仅声明 `preload=startup` 只决定起服加载，之后实体仍可能被运维命令 `entity.unload`、换服交出（`HandOffEntity`）或业务空闲淘汰卸载，卸载后不会自动重新预加载，仅在下次访问时按需加载。若需实体常驻内存不被卸载，请使用 `lifetime=resident`。

### 常驻实体

声明 `lifetime=resident` 等价于 `preload=startup` 叠加“禁止常规卸载”，适用于需要持续驻留内存的本地持久实体：

```go
//roost:entity id=12 name=Hero lifetime=resident preload_order=2
```

- **适用范围**：与 `remote=managed` 或 `noPersist=true` 互斥；所有 DAO 必须为 `dbscope=sid`（生成期与运行期 `ValidateEntityRegistry` 均会拒绝，返回 `entity.ErrResidentDaoScope`）。
- **禁止普通卸载**：所有将实例移出内存的路径最终都收敛到 `EntityManager.Destroy`。普通仅内存卸载（`deleteFromDB=false`，包括业务空闲卸载、`ManagerAccess.Unload` 与不带 `force` 的运维 `entity.unload`）遇到常驻实例时直接拒绝并返回 `entity.ErrEntityResident`，同时记 WARN 日志与 `entity.resident_unload_refused_total{kind}`。框架仅允许以下三种带内部许可 `entity.WithResidentRelease` 的特殊路径移出常驻实体（业务代码严禁直接调用该许可）：
  1. **运维强制刷新（`entity.unload {..., force: true}`，对应 `Runtime.RefreshEntity`）**：用于人工修正数据库后同步内存。它执行屏障、排空、卸载并立刻重载，响应 `reloaded: true`；若当时实体恰巧不在内存（例如预加载失败），`force: true` 也会将其载回（但已交出的实体返回 `ErrEntityHandedOff`）；若重载失败则记录 `dataengine.resident_reload_total{reason=refresh,result=error}`，待下次访问时冷加载。强制刷新期间若有 Sync 订阅者，会复用同一次共享冷加载。
  2. **换服交出（`HandOffEntity`）**：将写权移交目标服后，本服卸载该实体及屏障期间读回的只读实例；目标服在首次进入时加载并常驻，重启后由目标服预加载。若换服中止或玩家切回而触发 `Release`，框架立即把实体载回本服内存并记录 `dataengine.resident_reload_total{reason=handoff_release}`。
  3. **删档（`Destroy(..., deleteFromDB=true)`）**：不受常驻限制，删档准入后移出内存，墓碑不再被预加载。

框架没有提供“把常驻实体永久卸出内存”的运维入口；若业务不再需要常驻，应调整实体 `lifetime` 声明。

### DAO 存储范围（dbscope）与宿主一致性

| `dbscope` | 适用场景 |
| --- | --- |
| `sid`（默认） | 实体归属单个逻辑服，换服（rehome）和合服（sidmerge）按 `<物理库>_<sid>` 整库迁移 |
| `global` | 跨服共用数据，如按所有权路由的 Remote 托管实体（alliance、team）或跨服共享地形 |
| `boot` | 同一 DAO 在不同部署形态下归属不同。默认按 `sid` 分库，可在起服首次读写前调用生成的 `db.Set<Dao>DbScope(dataengine.DatabaseGlobal)` 切换为全局共用（运行期不可动态改，已提交记录在 WAL 中固定当时的范围） |

按服分库拼接 `_<sid>` 后的物理库名不能超过 63 字节，否则起服失败。此外，同一个本地实体的所有组件 DAO 必须与主 DAO 使用一致的 `dbscope`：手写组件 DAO 需采用带范围的构造函数（如 `NewCombatDaoIn`、`NewLevelDAOIn`）传入宿主主 DAO 的 `DbScope()`，否则起服校验 `entity.ValidateEntityRegistry` 会以 `entity.ErrMixedDaoScope` 拒绝启动。

## 3. 事务与回滚

凡是需要随业务失败而回滚的状态都必须放在 DAO 中。生成的 setter 会向当前事务登记 `PersistChange`，由快照（`state`）或逆操作（`undo`）统一回滚；组件不应另建私有的 undo 机制。`rollback=none` 不提供失败恢复，在事务外调用持久化 setter 会被拒绝，临时或只读数据应显式声明 `nopersist` 或 `nocoll`。

需要在事务提交成功后执行的外部副作用，应登记到 `nest.AfterCommit`：返回 `true` 表示已挂入当前事务（提交后执行、回滚则丢弃），返回 `false` 表示当前不在事务中或事务已结束，需由调用方立即执行。推荐写法：

```go
if !nest.AfterCommit(fn) {
    fn()
}
```

事务仅绑定在执行当前 handler 的请求上下文内，同步 `Request` 派生的被调 handler 或共享冷加载协程都看不到外层事务。

对于 `durability=memory` 且不含 effect 的事务，框架不写 WAL。若 handler 误改了本地持久化字段，提交点会明确拒绝（`nest.ErrMemoryTransactionPersistentWrite`）而不会静默丢弃改动。调用 `nest.Emit` 登记可靠 effect 或执行删档会自动提升所需持久级别；Remote 批次由其自身参与者归属，不按本地漏写处理。

## 4. 实体事件

**实体事件**用于在同一实体、同一笔事务内进行组件间的同步通知或前置拦截。组件完成动作（如升级、扣款）后调用宿主实体的 `Publish(ev any) error`，同一实体上其他组件或实体自身的监听方法当场同步执行，所有状态修改共享同一笔事务，同生共死。实现位于 [entity_event.go](../../framework/entity/entity_event.go)。

### 发布与监听

```go
if err := c.owner.Publish(event.ProfileLevelUp{From: from, To: to}); err != nil {
    return err // 必须原样外传，禁止吞错
}
```

- 事件结构体定义在生成工程的 `game/event/<模块>.go`（`game/` 的第七固定层，只允许依赖标准库与 `db`），字段仅放值类型，禁止携带实体指针或引用。
- 发布时当前 goroutine 的 Guard 必须持有该实体，否则返回 `entity.ErrEventNotGuarded`；若工厂未调用 `SetEventDispatch` 完成装配，返回 `entity.ErrEventDispatchMissing`。无监听者的事件直接返回 `nil`，但仍计入调用次数上限。
- 在实体或组件方法上标注 `//roost:listen [priority=N]`（签名固定为 `func(EventStruct) error`，方法名约定 `On<事件名>`，详见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)）。`roost generate` 生成 `<实体>_event_gen.go`，在 `init` 中按固定顺序调用 `entity.RegisterEventListener`：先按 `priority` 降序（范围 `-1000~1000`，默认 `0`），同优先级下实体自身监听优先于组件（组件按类型号升序），同接收者按方法名字典序。

### 执行顺序、错误处理与防循环上限

- **深度优先立即执行**：监听内再次 `Publish` 时，内层事件的全部监听当场跑完，控制权才返回外层，外层后续监听看到的是内层整条链执行后的状态。
- **错误传递**：监听按序执行，遇首个错误即中止并返回 `*entity.EventError`（含事件链 `Chain`、出错监听 `Listener` 及支持 `errors.Is` 的 `Unwrap`；多层嵌套只包裹一次）。由于事务没有保存点，监听和发布方**必须将内层 `Publish` 的错误原样或以 `%w` 包装返回给 Nest**，吞错会遗留出错前的半截修改。
- **拦截类事件**：对于 `TeamJoining`、`RoomJoining`、`RehomeApplying`、`MatchmakingStarting`、`ProfileRenaming` 等拦截事件，监听**只能做校验并返回错误，绝对不能修改状态**——因为发布方可能把拒绝错误转为普通业务回包返回客户端而不触发事务回滚。
- **防循环上限**：运行时强制执行三道上限，超限返回携带完整事件链的 `entity.ErrEventLimit` 并回滚整笔事务（仅可在 `init` 阶段用 `entity.SetEventLimits` 调整）：
  - 嵌套深度：`8`（`entity.DefaultEventMaxDepth`）
  - 同一事件同时在调用栈中的重入次数：`3`（`entity.DefaultEventMaxSameEvent`，允许如“升级发奖触发二次升级”这类有限数据收敛重入）
  - 单次最外层发布内的总发布次数：`256`（`entity.DefaultEventMaxPerRoot`）

  代码生成器还会做静态环检测并输出 `hint: event cycle ...`，但静态分析仅覆盖监听方法及同接收者直接调用路径，最终兜底依靠运行时上限。
- **冻结与链接**：监听表在首次 `Publish` 时冻结，之后再注册或调整上限会直接 panic（测试监听也必须在 `init` 中登记）。此外，仅靠 `init` 注册而无代码引用的包不会被 Go 链接进二进制，需由服务入口做空白导入（如 scene 服务空白导入 `game/components/scene`）。
- **不可回滚 handler 与 panic**：在 `memory` 快路径或 `rollback=none` handler 中发布事件时，监听报错照常外传，但已执行的修改不会撤销；若监听发生 panic，事件层不 recover，沿 Nest 路径先回滚事务再继续上抛，事件栈由 `defer` 清理。

### 与其他通信机制的分工

| 协作需求 | 选用机制 | 核心语义 |
| --- | --- | --- |
| 同一实体、同一事务内的组件联动或前置拦截 | 实体事件 `Publish` | 同步、深度优先、报错整笔回滚；不异步、不跨实体 |
| 修改同进程或同服的另一个实体 | 生成的 Nest Sender（`Send_`/`Sync_`/`MultiSync_`）或多实体 handler | 目标在自身锁与事务边界内执行；需原子更新则写多实体 handler |
| 跨进程且要求可靠投递的后续动作 | `nest.Emit`（outbox / best-effort effect） | 随本事务提交后异步投递，消费端另起独立事务 |

## 5. 提交策略、热点异步完成与观测

| 持久策略 | 语义保证 |
| --- | --- |
| `memory` | 仅内存完成，无磁盘持久化承诺；禁止修改本地持久化字段 |
| `async` | WAL 写入完成即允许回复；不等单次 fsync，也不等 Mongo 投影 |
| `strict` | 在锁内等待 WAL fsync 完成后回复；仍不等 Mongo 投影 |
| `pipelined` | 锁内 `Enqueue` 准入后即释放实体锁、不可再回滚；回复、`AfterCommit` 与 Sync 外发等待票据持久确认 |

遇到明确拒绝时按策略回滚；遇到 `ErrCommitIndeterminate`（结果未知）则触发引擎安全熔断（fence，即禁止新写入以防脑裂），绝不能当作未执行自动重试。

### 热点单实体的异步完成

当大量并发写集中打向同一个热点实体（如全服唯一的 World 或热点联盟）时，仅声明 `durability=pipelined` 仍受限于同实体排队链路，大约每次 fsync 只能推进一条请求。此时可显式开启异步完成：

```go
//roost:nest durability=pipelined completion=async
```

开启后，同实体的下一条请求在上一条入队后即可开始执行，回复仍严格在持久确认之后按 LSN 顺序发出（单机实测同一实体吞吐可从约 120 ops/s 提升至约 2900 ops/s）。启用前务必确认该 handler 的 `AfterCommit` 钩子运行在完成池 goroutine 上：没有请求上下文、不持实体锁，且禁止同步等待同一实体的 Nest 请求。框架默认不开启该选项，原因及完整机制见[Nest Pipelined 提交](nest-pipelined-commit.md)。对于只需计数、不关心结果的写操作，直接使用异步投递 `Send_` 是更简单的选择。

### 接入服务自建的同步 Manager

如果业务服务需要自建同步 Manager 且只能在 `Service.Init` 阶段实例化，可让服务实现 `wiring/nest.NestSyncObserverProvider` 接口：

```go
NestSyncObserver() entity.SyncCommitObserver
```

Nest Mod 会在 `Provide` 阶段取出并绑定该观察者，服务稍后再将其桥接到真实 Manager。该观察者必须完整转发 `CaptureSync`、`WakeSync` 以及（支持时的）`RetractSyncSubject`。此方式与 `EntitySyncSetup`/`self_sync` 或显式 `NestOptionWithEntitySync` 互斥，冲突时返回 `ErrEntitySyncObserverConflict`（参考 game-demo 的 `scene_sync_observer.go`）。

### 调用方排查要点

业务层应始终使用生成的 Sender / `nest.Client`；`RunLocal` 和隔离事务仅面向底层基础设施。异步消息在准入时捕获配置代际快照，同步调用链沿用当前请求代际。排查慢请求时，建议拆分观测短/长业务队列、I/O 队列、冷加载耗时、handler 执行耗时、WAL 持久等待以及 Remote 确认延迟。此外，`actionflow` 的 runner 回调期间产生的状态改动会先进入延后队列并在最外层返回前统一处理，避免迭代中改容器，其驱动由实体心跳 `actionflow.BeatRunner` 负责（见[时间与定时器](time-and-timers.md)）。

## 6. 判断回复错误：是否已提交、能否重试

`Nest.Request*` 和强类型 Sender 返回的错误保留完整原因链，单个错误可能同时匹配多个哨兵（例如嵌套独立事务已提交且外层又撞上锁超时，会同时匹配 `ErrNestedTransactionCommitted` 与 `ErrLockTimeout`）。

**正确判别方式**：全部使用 `errors.Is`，按下表**从第 1 行到第 15 行依次匹配，取首个命中的行**，切勿通过字符串匹配判断。

- 命中第 1～5 行任一行，**绝不整笔重试**，即便错误链上同时存在 `ErrLockTimeout`。
- 命中第 6、7 行，代表框架未重排且内存修改未撤销，也不要盲目重试。

`nest.` 哨兵定义在 [nest.go](../../framework/nest/nest.go)，`entity.` 哨兵定义在 [remote_protocol.go](../../framework/entity/remote_protocol.go)、[remote_manager.go](../../framework/entity/remote_manager.go) 与 [entity_manager.go](../../framework/entity/entity_manager.go)。第 2、4、12、14 行的真实回归覆盖见 [reply_sentinel_table_test.go](../../framework/remoteentity/reply_sentinel_table_test.go)。

| # | 回复满足 `errors.Is(err, ...)` | 含义 | 是否可能已提交 | 能否重试 |
| --- | --- | --- | --- | --- |
| 1 | `nest.ErrCommitIndeterminate` | 消息自身事务或 handler 内嵌套独立事务提交结果未知，引擎已触发安全熔断（fence） | **可能** | 不可重试。等待实例从 WAL 恢复后按业务幂等键核对 |
| 2 | `entity.ErrRemotePersistenceIndeterminate`（或 `entity.ErrRemoteCommitTimeout`） | 本地已持久提交，但 Remote 结果未知。来源包括：Durability 0 远端回复丢失或未到达；`strict` 等待期间投影器报告未知；`strict` 等 Remote 确认超时（另带 `ErrRemoteCommitTimeout` 与 `context.DeadlineExceeded`）；等待结论的 tracker 被容量淘汰后重新登记报 `entity.ErrRemoteOverloaded`。判定以主哨兵为准，单列后者以兼容自定义 Remote 实现 | **可能** | 不可重试。由 Remote 后台收尾给出最终结论 |
| 3 | `nest.ErrAfterCommitFailed` | 消息自身事务已提交，但收尾阶段失败（release hook、`AfterCommit`、`Close` 或引用释放失败） | **已提交** | 不可重试 |
| 4 | `nest.ErrRemotePartRejected` | 带 Remote 批次的消息中，本地事务已提交，Remote 部分被明确拒绝。框架丢弃被拒 Remote 实体的改动（回滚、隔离并从权威重载），本地改动照常生效且不执行 `AfterCommit`；具体拒绝原因（如 `entity.ErrRemoteRejected`、`entity.ErrRemoteVersionConflict`）仍可用 `errors.Is` 检查。框架内置 `remoteentity` 仅在 `memory` 下触发本行（`async` 返回推测回执，`strict`/`pipelined` 的 WAL 级失败一律归入第 2 行） | **部分已提交**（本地部分） | 不可整笔重试。按业务仅补做 Remote 部分，或读回状态后再决定 |
| 5 | `nest.ErrNestedTransactionCommitted` | 消息自身事务未提交，但 handler 内或收尾阶段（Guard post-release、解锁后回调）启动的独立事务已提交或结果未知，消息未重排 | **部分已提交** | 不可整笔重试 |
| 6 | `nest.ErrNonRollbackNotRequeued` | 不可回滚的 handler（`memory` 或 `RollbackNone`）开始执行后遇到锁超时或组迁移类错误。未准入持久提交，但失败前的内存改动已生效且未撤销，框架不重排 | 无持久提交，但内存修改未回滚 | 框架不重试。仅在确认 handler 幂等或读回状态后由业务自行决定 |
| 7 | `nest.ErrCreatedEntityLockConflict`（且不带 `ErrLockTimeout`） | 不可回滚 handler 内新建实体时遇锁冲突，框架未重排且冲突前内存改动未撤销 | 同第 6 行 | 同第 6 行 |
| 8 | `nest.ErrCreatedEntityLockConflict` 与 `ErrLockTimeout` 并存 | 可回滚事务内新建实体锁冲突：已整笔回滚并自动重排至上限仍冲突（仅在不命中第 1～5 行时成立） | 否 | 可以重试 |
| 9 | `nest.ErrLockTimeout` / `ErrEntityLockGroupChanged` / `ErrEntityGroupTransitionPending` | 未提交（准入前失败或可回滚事务已回滚），框架已自动重排至上限 | 否 | 可以重试 |
| 10 | `nest.ErrNestedTransactionRollbackConflict` | `RunIsolatedTransaction` 拟修改的实体已被外层可回滚事务捕获快照；嵌套事务在写任何持久记录前被拒并已自身回滚 | 否（嵌套事务） | 原样重试仍会被拒，应将写入并入外层事务 |
| 11 | `nest.ErrNestedTransactionInRemoteMessage` | 在带 Remote 批次的消息中（批次挂载后的 I/O 准备、handler 内或收尾阶段）调用了 `RunIsolatedTransaction`，函数体未执行 | 否（嵌套事务） | 原样重试仍会被拒，应将写入并入消息自身事务 |
| 12 | `nest.ErrCommitRejected` | 事务在写任何持久记录前被明确拒绝：committer 或 `Enqueue` 拒绝、Remote 批次定稿拒绝、准备提交记录失败、引擎已 fence（同带 `ErrNestFenced`）、`memory` 事务误写持久字段（同带 `ErrMemoryTransactionPersistentWrite`）。可回滚事务已撤销，不可回滚事务的内存修改未撤销 | 否 | 视原因而定：携带 `ErrNestFenced` 时可待实例恢复后重试；其余按业务/配置错误处理；不可回滚 handler 参照第 6 行 |
| 13 | `entity.ErrEntityRemoved`（handler 内新建场景） | 同一 handler 内试图重新创建本 handler 稍早撤销的同一 ID。确定失败、未重排，可回滚事务已回滚 | 否 | 原样重试必然失败，避免在同一 handler 内重建刚撤销的 ID |
| 14 | `nest.ErrNestCanceled` / `nest.ErrNestTimeout` | 调用方自身等待先结束（ctx 取消/超时或同步等待超时）。仅说明未等到回复，请求可能未执行，也可能已提交 | **结果未知** | 持久 handler 按“可能已提交”处理，不可盲目重试，应按业务幂等键核对 |
| 15 | 不命中以上任何一行 | 未提交：包含准入失败、停机、I/O 准备失败、handler 返回的业务错误或 `ErrFailedCreateLeftEffects`（可回滚事务已撤销；不可回滚 handler 参照第 6 行） | 否 | 按业务错误处理 |

### 判别表补充细则

- **区分 Remote 明确拒绝与结果未知**：本地提交后，Remote `Commit` 返回错误若带 `entity.ErrRemotePersistenceIndeterminate` 归入第 2 行，不带则视为 Remote 未写入归入第 4 行。内置 `remoteentity` 在 Durability 0（`memory`）直写权威时，校验失败、fenced 或版本冲突不带该哨兵，发出后丢包或发布失败才带；在 `strict` 和回退到 `strict` 路径的 `pipelined` 下，由 WAL 投影器写权威，冲突属投影器致命错误，因此 `Commit` 失败一律带 `ErrRemotePersistenceIndeterminate`。自定义 Remote 实现务必遵循同一约定。
- **`ErrNestFenced` 的位置与原因**：实例已熔断导致未执行，或在交给 committer 前被拦下（同带 `ErrCommitRejected` 归第 12 行）时出现 `ErrNestFenced`，恢复后可重试（若链上同时有第 1～5 行哨兵，仍以先命中的行为准）。需注意：在未交给 committer 就被 fence 拦下时，熔断原因仅以文本写入错误，不放入 `errors.As` 链，防止上层因错误链上的旧 `ErrCommitIndeterminate` 误走结果未知分支。此外，熔断后的带 Remote 批次的 `memory` handler 同样会被拒并 Abort 批次。
- **独立事务错误的传递**：业务不得吞掉 `RunIsolatedTransaction` 或 `RunDetachedTransaction` 的错误，必须原样并入 handler 返回值以正确触发第 1 或第 5 行；如果嵌套独立事务结果未知、业务吞掉了错误且外层无持久化改动（如 `memory` handler），该次回复甚至会返回成功，调用方只能等到后续请求遇到 `ErrNestFenced` 才察觉异常。收尾阶段执行的独立事务若结果未知，也同理只能通过后续的 `ErrNestFenced` 暴露。另外，在 `PrepareRemoteWriteBatch` 期间批次尚未挂载，若此时开了独立事务提交成功、随后 Remote 未知或被拒，回复会同时带上第 2/4 行哨兵与 `ErrNestedTransactionCommitted`（外层文本 `nest: a nested isolated transaction also committed`），仍按先命中的第 2 或第 4 行处理。
- **`memory` 事务改写持久字段**：在 `rollback=none` 且无 Remote 批次时，持久 setter 会直接 panic；在 `rollback=state`/`undo` 或带 Remote 批次时，则在提交点整笔拒绝并返回 `ErrMemoryTransactionPersistentWrite` + `ErrCommitRejected`（包含 `AddMutation` 与 receipt，错误中点名 `collection/id` 和字段）。修复方式是将 durability 改为 `async`/`strict`，或把字段标为 `nopersist`。
- **手写 `HandlerMeta` 必填 `Durability`**：手写 `HandlerMeta` 时若 `Rollback` 非 `none` 却省略 `Durability`，注册会返回 `ErrDurabilityUnset`。`HandlerMeta{}` 保持 `rollback=none` 的 `memory` 快路径，`//roost:nest` 生成的 meta 始终显式声明 durability。
