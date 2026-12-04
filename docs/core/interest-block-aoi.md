# Interest 的空间索引与手写空间组件

Interest 负责计算每个玩家能看见哪些实体。本文聚焦其中的空间部分：如何为地图选择合适的空间索引、如何通过手写 `SpatialComponent` 让移动经 Nest 正式提交进入 Interest、如何支持实体跨多块被观察，以及内部的锁模型、分批计算与内容发布屏障。

视野概念、多视野合并与 LOD 配置见 [Sync、Lockstep 与客户端](sync.md#视野空间视野与关系视野policyinterest)。

## 1. 最短用法

无需代码生成，也无需修改实体生成器：在实体初始化时创建 `SpatialComponent`，在 Nest handler 中调用它完成移动（默认采用 Block 索引）：

```go
spatialComponent, err := policy.NewSpatialComponent(player, interest,
    func(at spatial.Point) {
        positionDAO.SetX(at.X)
        positionDAO.SetY(at.Y)
    })
// 初始化时处理 err

// Nest handler 内：
return spatialComponent.Move(next)
```

## 2. 空间索引选型与基准

通过 `policy.AOIConfig.IndexMode`（`policy.IndexBlock` / `policy.IndexCrossList` / `policy.IndexKDTree`，零值即 Block）在构造期固定索引模式，运行期不可切换。常见入口：`scene.Config.AOIIndex` 或 game-demo 的 `scene.aoi_index: block|crosslist|kdtree`。

| 索引模式 | 内部结构与更新方式 | 适用地图特征 |
| --- | --- | --- |
| **Block**（默认） | 固定网格分块表，直接定位目标与订阅者；按地图格数预分配块表内存 | 对象密集、观察者与目标高频移动的常规地图 |
| **CrossList** | 节点同时挂在 X/Y 两条有序双向链（带稀疏跳链）；短距离移动局部调整，选候选较少的轴过滤另一轴 | 低密度大地图，且无法接受目标移动后整树重建的场景 |
| **KDTree** | X/Y 轴交替平衡树，按子树包围盒剪枝；目标发生净移动后在下次范围查询时重建（纯逐对更新不重建） | 位置高度稳定、需要反复局部查询并压缩稀疏地图常驻内存的场景 |

三种索引共享同一套逻辑格编号、`MaxBlockCount`、观察者块预算、`SetObservedBlocks`、边界镜像、圆距滞回、LOD 与提交规则；**对象稀疏并不意味着可以无限放大地图或视野半径**，块预算在构造期同样强制校验（超限返回 `ErrInterestBudget`）。

### 同轨迹对比基准

测试环境：Apple M5 / darwin-arm64 / Go 1.27.3 / `-cpu=4`，每轮 256 拍取 5 轮中位数（单位 **µs/拍**；进入半径 256、离开 320、分档 128、8 视野；“固定”仅移目标，“完整”同步移动 8 个观察者触发全范围查询）：

| 世界规模（每拍移动目标数） | 观察者 | Block | CrossList | KDTree |
| --- | --- | ---: | ---: | ---: |
| 16,384 对象，8,192²，格 128（2,048） | 固定 / 完整 | 399 / 882 | 1,796 / 4,518 | 330 / 6,196 |
| 4,096 对象，65,536²，格 256（2,048） | 固定 / 完整 | 196 / 196 | 293 / 331 | 127 / 1,274 |
| 同上（32） | 固定 / 完整 | 6.98 / 16.35 | 9.66 / 21.05 | 2.38 / 1,085 |
| 256 对象，8,192²，格 128（0） | 完整 | 48.74 | 20.30 | 21.54 |
| 同上（每 8 拍动同一目标两次） | 完整 | 58.94 | 18.80 | 29.52 |

常驻堆内存（仅 AOI 世界自身，GC 后采样）：

| 场景 | Block | CrossList | KDTree |
| --- | ---: | ---: | ---: |
| 4,096 对象稀疏图 | 4.48 MiB | 0.72 MiB | 0.65 MiB |
| 256 静止对象 | 390 KiB | 62 KiB | 56 KiB |

观察者与目标同时移动时，KDTree 因查询触发整树重建开销明显高于另两种；多数对象静止时 KDTree 也不一定比 CrossList 更快，应按线上真实移动比例实测选择。自行复现基准：

```sh
go test ./framework/sync/entitysync/policy -run '^TestAOIModes' -count=1
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkAOIModesTick$' -benchmem -benchtime=256x -count=5 -cpu=4
# 建图内存对比：把 -bench 换成 '^BenchmarkAOIModesBuild$' 并用 -benchtime=8x
```

## 3. 位置变化链路与空间组件接入

位置变更完全复用 Nest 与 Entity Guard 的正式提交门，不在 Guard 上挂业务回调：

```mermaid
flowchart TB
    H[Nest Handler 持 Entity Guard] --> S[SpatialComponent.Move / MoveWithObservedBlocks]
    S --> Q[校验并准入不可变空间事实<br/>挂上内容发布屏障 HoldSyncPublication]
    Q --> W[调用位置 writer 写业务 DAO setter]
    W --> N[Nest Admit / Confirm / Release]
    N --> A[读取已确认事实<br/>ApplySync: Flush 政策阶段 / ApplyAsync: 独立应用线程]
    A --> U[三段批处理：串行短写入 → 并行 Observer 重算 → 串行订阅归并]
    U --> R[释放内容发布屏障 → 同一 Flush 捕获并推送新位置与进出视野]
```

### 接入 `SpatialComponent` 与低层接口

- 组件要求当前 Guard 持有 owner 且存在 `SyncMutation`（未装 `NestOptionWithEntitySync` 或绕过正式作用域时返回 `ErrSpatialScope`）。
- 组件先做事实准入（队列满或越界时直接报错，不调用位置 writer）；writer 只能修改可回滚 DAO，禁止做 I/O、派发消息或异步写实体。
- 组件不拦截直接写 DAO 的绕路调用，业务所有移动入口必须统一走组件；组件自身不额外缓存位置。

常用入口：

| 入口 | 作用 |
| --- | --- |
| `spatialComponent.Move(next)` | 移动位置，保留原有观察块覆盖 |
| `spatialComponent.MoveWithObservedBlocks(next, blocks)` | 同一事实中同步更新位置与额外观察块 |
| `spatialComponent.SetObservedBlocks(blocks)` | 仅替换观察块覆盖，不移动位置 |
| `Interest.QueueMove` / `QueueSpatial` / `QueueObservedBlocks` | 业务已有自定义组件时的低层入队接口 |
| `Interest.BlockAt(at)` / `ObservedBlocks(id)` | 查询本 Interest 块号（越界返回 `-1`，勿跨 Interest 混用）或覆盖副本 |

## 4. 锁模型、事实队列与批次执行

### 两把锁与固定锁序

| 锁 | 持有者 | 保护范围 |
| --- | --- | --- |
| `registry.mu`（登记侧） | 所有写入口（`Queue*`、`Enter`/`Leave`/`Show`/`Hide`/`Move`、视野操作、`SetObserverView`） | 视野登记表、目标代际号、视野限速、有序操作日志与事实预算 |
| `mu`（应用侧） | 唯一应用方（`ApplySync` 在政策阶段、`ApplyAsync` 在应用线程），以及显式 `Apply()` 与诊断读 | 顺序执行日志、分批 AOI 更新、结算与订阅归并 |

**锁序严格单向：`mu → registry.mu`**，绝不反向。写入口仅拿短锁 `registry.mu` 追加日志，不做 AOI 计算，因此可在业务线程中直接调用；业务回调（如 `BandLayer`）始终串行执行，无需并发安全。`Leave` / `Hide` / 重新放置会递增目标代际号，使被其越过的未确认位置事实在确认后自动作废。业务持 Entity 锁时请走 `Queue*`、`SpatialComponent` 或视野操作，勿同步等待直接生命周期方法或 AOI 计算。

### 队列预算与模式配置

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `InterestConfig.MaxQueuedFacts` | `65536` | 事实总数上限（含排队、应用中、已应用未结算）；仅作突发缓冲，满时返回 `ErrInterestQueueFull` |
| `InterestConfig.BatchSize` | `1024` | 每轮抽取就绪事实软上限；按 Nest 事务前缀边界截断，不拆散同一提交 |
| `InterestConfig.Workers` | `GOMAXPROCS` | 单批并行计算 observer 的任务数上限 |
| `InterestConfig.ApplyMode` | `ApplySync` | `ApplySync` 或 `ApplyAsync`（选型见 [Sync 指南](sync.md#选择排队事实的应用模式applysync-vs-applyasync)） |
| `InterestConfig.BlockLayer` | 跟随当前 LOD 层 0 档 | 额外观察块命中时使用的同步层级 |
| `InterestConfig.MaxViewsPerPlayer` | `ApplySync`: `9`；`ApplyAsync`: `64` | 单玩家总挂接视野数（含主视野与关系视野） |
| `InterestConfig.MaxPlayerBlocks` | `1024 × 64` | 单玩家全部空间视野块数总上限（启动期核算） |
| `AOIConfig.MaxObservedBlocks` | `1024` | 单实体可声明的额外覆盖块上限 |

未确认事务不会饿死无关实体：应用方会跳过未就绪前缀去处理后续其他 ID 的已确认事实，同一 ID 严格保序。批次结束后若仍有就绪工作：`ApplySync` 调 `Manager.WakeSync` 交下轮政策阶段；`ApplyAsync` 继续处理，队列含未确认事实时按 1ms–8ms 退避轮询提交门，完成后同样 `WakeSync`。观测指标：`entitysync_interest_fact_backlog`、`entitysync_interest_apply_duration`、`entitysync_interest_settle_delay`。

## 5. 块索引、选择性重评与多块覆盖

### 三段批处理与 `evaluateMoved` 优化

物理位置索引复用 `infra/base/spatial.BlockIndex`（每块一把 RWMutex，跨块移动按块号升序加锁），同包 `aoiBlock` 维护 observer 反向索引与额外被观察实体 ID。每一批固定分三段：**串行短写入 → 并行 Observer 重算 → 串行订阅归并**（空间写入本身串行，因此写入吞吐不随 `Workers` 线性扩展）。

每个空间视野（主视野或业务空间视野）对应一个独立 observer，持有独立的 `ObserverView{LOD, Radius}` 与 `self` 排除规则；单 observer 块预算按 `MaxLeaveRadius` 在启动期核算，`MaxVisible` 对每个 observer 的跨块集合统一封顶、不按 LOD 分层。换层时若相邻两层映射相同（如默认 `DefaultBandProfile`），`sameLevelLayers` 会跳过冗余重给。

读阶段确保每个 dirty observer 的结果严格等价于完整重评（`evaluateObserver`），但采用选择性重评避免无谓遍历：

- **必须完整遍历（`dirtySpatial`）**：observer 自身移动、换视野/LOD、改 `self` 或新登记。
- **增量重评（`evaluateMoved`）**：仅有订阅块内的目标移动（`dirtyMoved`），且同时满足“上次评估后未被串行逐对路径改动（`settled`）”以及“本批后可见集仍满且最远成员不比 `refusedMin` 远”。否则退回完整遍历补位。

在 1000 玩家 × 16 额外视野场景下，无区分的全量重评单次政策阶段可达 ~80ms（超过 50ms 周期）；启用 `evaluateMoved` 后，1/4 规模基准 `BenchmarkAOIBatchDenseViews` 中 4250 个 dirty observer 仅约 121 个需要完整遍历。

> **串行路径与 `AOICluster` 的容量差异**：
> - 单区域 AOI 不在批次内的直接调用（如 `MoveSubject`）仅做逐对淘汰（`evictFarther`）而不补位，容量饱和时可见集可能与批次路径略有差异。
> - `AOICluster` 的 `MaxVisible` 跨所有区域统一取最近 N 个（同距按实体 ID 升序），同距离档移动也会通过 `crossesCapacityLocked` 边界检查触发重排；容量层本身没有滞回，候选数超过 N 时临界抖动会使 Enter 数略增（基准中 +15.6%），建议仅将 `MaxVisible` 作为人群聚集时的带宽保护阀。

### 多块覆盖（`BeObservedEntity`）

单个实体有唯一真实位置与物理归属块 `ownerBlock`，同时可通过 `observedBlocks` 额外声明在若干块中可见；满足 `observer.watchBlocks ∩ observedBlocks ≠ ∅` 即可见（不再受普通进入半径限制），多块同时命中仍只产出一份订阅。

- 覆盖集合在准入前完成复制、排序、去重与校验，含非法块或超 `MaxObservedBlocks`（1024）整批拒绝不截断；更新仅改差集。
- 块覆盖作为每个空间视野的独立来源合并，**不占用普通空间视野的 `MaxVisible`**，额外覆盖会直接放大扇出，负载评估须单独计入；但仍受会话 `Limits.MaxObjects` 约束，超额时由主视野按距离从最远成员让位（见 [Entity Sync 生产契约](entity-sync.md#5-容量与超额降级)）。
- `Hide` / `Leave` 会清空该角色的覆盖与排队事实。

## 6. 内容发布屏障

实体内容在解锁并确认提交后，位置或观察块事实可能仍在政策队列中尚未应用。为防止新内容提前发给旧订阅者，每条事实在准入时会对目标调用 `SubjectSyncState.HoldSyncPublication`：

- 有未完成事实时，`PrepareViews` 返回 `ErrSyncCommitPending`，脏数据安全留到后续轮次（不算失败）；
- 事实应用并归并完成、回滚丢弃、角色撤销或 Interest 关闭时幂等释放屏障；
- 屏障**不参与 `SyncConditionFor`，也不阻止 Guard 内冻结**，避免形成“事实等待自己完成”的死锁。

## 7. 源码、测试与压测参考

核心源码位于 `framework/sync/entitysync/policy/`（`spatial_component.go`、`interest_queue.go`、`aoi_block.go`、`aoi.go`、`interest.go`、`view.go`）及 `framework/entity/`（`sync_commit.go`、`subject_sync.go`）。

```sh
GOWORK=off go test -race ./framework/entity ./framework/sync/entitysync/... ./framework/nest ./wiring/nest
ROOST_NEST_GAME_RACE=1 bash scripts/perf/nest-game.sh --check-spatial
```

`scripts/perf/nest-game.sh` 在 `ROOST_NEST_GAME_SYNC=1` 下支持两项压测开关：

- `ROOST_NEST_GAME_LAYOUT=concentrated`（默认 `spread`）：把观察者集中到约单个块内；
- `ROOST_NEST_GAME_OBSERVED_BLOCKS=N`（`0..64`，默认 `0`）：每次改值通过 `QueueSpatial` 额外覆盖 `N` 个块压测扇出。

**当前已验证的容量参考**（详见[Gate、Nest 与 Block AOI 性能验证](../performance/gate-aoi.md)）：同进程压测下，1000 玩家、10000 实体、每玩家 10 msg/s 且 1Hz/1% 改值可稳定通过 15 分钟测试；提升至 10Hz/5% 改值时约在 803s 触发 Gate 准入耗尽与 Nest 队列满载失败。独立客户端进程、边界密集移动及重档 `observedBlocks` 扇出尚未完成全套压测，上线前需按目标玩法实测。
