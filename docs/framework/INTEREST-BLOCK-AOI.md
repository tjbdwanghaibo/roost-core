# Interest 的空间索引与手写空间组件

Interest 决定每个玩家能看见哪些实体。这篇讲它的空间部分：怎样为一张图选空间索引，怎样让业务的位置变化经 Nest 正式提交进入 Interest，怎样让一个实体在多个块里被看见，以及 Interest 内部的锁、批次和发布屏障。

写移动、视野相关的业务代码，或者要给一张图选索引时读这篇。视野本身的用法见 [Sync 指南](guide/04-sync.md)的“谁看见谁”一节。

## 最短用法

在实体初始化时建一个空间组件，在 Nest handler 里用它移动：

```go
spatialComponent, err := policy.NewSpatialComponent(player, interest,
    func(at spatial.Point) {
        positionDAO.SetX(at.X)
        positionDAO.SetY(at.Y)
    })
// 初始化时处理 err。

// Nest handler 内：
return spatialComponent.Move(next)
```

不需要代码生成，也不需要改实体生成器。空间索引默认是 Block。

## 选择空间索引

`policy.AOIConfig.IndexMode` 在构造时选择索引，取值是 `policy.IndexBlock`、`policy.IndexCrossList` 或 `policy.IndexKDTree`。零值就是 Block，非法值让构造失败。`Interest.IndexMode()` 返回实际使用的模式。

两种常见的设置入口：

| 入口 | 写法 |
| --- | --- |
| 普通 `scene` 模块 | 每张图设置 `scene.Config.AOIIndex` |
| game-demo 配置 | `scene.aoi_index: block\|crosslist\|kdtree` |

索引在构造时固定，不会自动切换，也不能在运行中更换。它只决定 Interest 怎样找候选，不管地形、独立的 AI Sense 或 CellWorld 的所有权。

| 模式 | 做法 | 适合 |
| --- | --- | --- |
| Block | 固定块直接找目标与订阅者。密集块表按地图格数分配内存。 | 密集、视野和目标频繁移动的地图。这是默认值。 |
| CrossList | 同一节点分别挂在 X、Y 两条有序双向链上，用稀疏跳链找区间。短距离移动只做局部调整，取候选较少的轴去筛另一轴。 | 低密度地图值得比较，尤其是承受不了位置变化后整树重建的场景。 |
| KDTree | X、Y 轴交替的平衡树，按子树包围盒剪枝。目标有净移动、且下一次实际查询要用到这棵树时会重建；只有逐对更新时不重建目标树。 | 位置稳定、反复做局部查询、希望降低稀疏图保留内存的场景。 |

CrossList 和 KDTree 各自给目标点和观察者中心建索引，不分配整图的 `BlockIndex`。三种模式共用这些规则：

- 逻辑格编号、`MaxBlockCount` 和观察者块预算。
- `SetObservedBlocks`、边界镜像，以及圈外但同块移动触发的补位。
- 最终圆距、进出滞回、LOD、名额、排序和事务提交规则。

对象少不等于可以无限加大地图或半径，块预算仍然生效。

### 基准数据

下面的数字是同一套轨迹上的对比，用来帮你选模式，不是生产容量承诺。

环境：Apple M5 / darwin-arm64 / Go 1.27.3，`-cpu=4`。每轮 256 拍，取五轮中位数，单位 **µs/拍**。进入半径 256、离开半径 320，距离档边界 128，8 个视野。

- “固定”列只移动目标。
- “完整”列在同样的目标移动之后再移动 8 个观察者，触发 8 次完整范围查询。
- 建图、轨迹生成和校验不计时。每种模式的有序事件和可见集都另与全表枚举逐拍核对过。

| 世界（每拍移动目标） | 观察者 | Block | CrossList | KDTree |
|---|---|---:|---:|---:|
| 16,384 个，8,192²，格 128（2,048） | 固定 / 完整 | 399 / 882 | 1,796 / 4,518 | 330 / 6,196 |
| 4,096 个，65,536²，格 256（2,048） | 固定 / 完整 | 196 / 196 | 293 / 331 | 127 / 1,274 |
| 同上（32） | 固定 / 完整 | 6.98 / 16.35 | 9.66 / 21.05 | 2.38 / 1,085 |
| 256 个，8,192²，格 128（0） | 完整 | 48.74 | 20.30 | 21.54 |
| 同上（每 8 拍只动同一目标两次） | 完整 | 58.94 | 18.80 | 29.52 |

保留内存在初次建图、排空事件并 GC 之后测量，只算 AOI 世界本身，不是整个服务的内存：

| 场景 | Block | CrossList | KDTree |
| --- | ---: | ---: | ---: |
| 4,096 个对象的稀疏地图 | 4.48 MiB | 0.72 MiB | 0.65 MiB |
| 256 个完全静止的对象 | 390 KiB | 62 KiB | 56 KiB |

读这些数字时注意：

- 耗时受机器共享负载影响，接近的数值不代表稳定的名次。按线上实体和观察者的真实移动比例来选。
- 基准走公开的 `AOI` API，不包含实体锁、Interest 批处理聚合、编码、传输和客户端帧时间。
- 多数对象静止时，KDTree 的查询也不一定最快。上表最后两行就是例子。

### 自己跑基准

在仓库根目录运行：

```sh
go test ./framework/sync/entitysync/policy -run '^TestAOIModes' -count=1
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkAOIModesTick$' -benchmem -benchtime=256x -count=5 -cpu=4
```

把基准换成 `^BenchmarkAOIModesBuild$`、`-benchtime=8x`，可以对照建图时的分配和保留堆。

## 1. 位置变化的正式链路

```text
Nest handler（持 Entity Guard）
  → 手写 SpatialComponent.Move / MoveWithObservedBlocks
  → 校验并准入不可变空间事实 → 写业务 DAO setter
  → Nest 原有 Admit / Confirm / Release
  → 读取已确认事实：ApplySync（缺省）在 Sync Manager 政策阶段里；ApplyAsync 在 Interest 应用线程里
  → 更新选定的空间索引 → 并行计算 Observer（AOI 事件留在缓冲里）
  → Sync Manager 政策阶段结算：归并全部订阅来源、说给 Manager
  → 释放事实的内容发布屏障 → 同一 Flush 捕获、编码发送
```

这条链路复用 Nest 和 Guard 的正式提交门。它不在 Guard 上挂业务回调，也不修改生成器。

### 两种应用模式

`InterestConfig.ApplyMode` 选择排队事实怎样应用，由业务按游戏类型选，零值是 ApplySync。怎么选见 [Sync 指南](guide/04-sync.md)的“谁看见谁”一节。

| 模式 | 做法 | 视野数 |
| --- | --- | --- |
| `ApplySync` | Flush 的政策阶段在 `mu` 内取一批（不超过 `BatchSize`），做写阶段和并行重评，随即结算。 | 每个玩家不超过主视野 + 8 |
| `ApplyAsync` | 每个 Interest 一个应用线程，第一条事实排队时启动，分批应用。Flush 的政策阶段只做结算；撞上正在算的一批时，最多等这一批。 | 缺省上限 64 |

两种模式都在结算之后才释放已应用事实的发布屏障。所以实体内容和它带来的进出视野总在同一帧发出。两种模式的分工、一致点、唤醒与背压，见 [Sync 实现篇](impl/04-sync.md)中 Interest 视野的那一节。

### handler 的约定

- setter 仍然只标脏。组件在业务线程上写位置，handler 必须把错误传回去。
- 先做事实准入。队列满或坐标越界时，不会调用位置 writer。
- writer 只写可回滚的 DAO。它不能做 I/O、派发消息，也不能在异步线程里改实体。
- DAO 回滚沿用 Nest。空间事实是否生效，由 `SyncConditionFor` 给出的提交或拒绝结论决定。

## 2. 接入空间组件

`positionDAO` 和 `player` 是业务已有的对象，X、Y 用业务里生成或手写的 setter。组件可以作为手写实体或业务组件的普通字段保存，不需要新增生成标记。

```go
spatialComponent, err := policy.NewSpatialComponent(player, interest,
    func(at spatial.Point) {
        positionDAO.SetX(at.X)
        positionDAO.SetY(at.Y)
    })
// 初始化时处理 err。跟随 player 的空间视野（玩家主视野、召唤物或单位的视野）随事实一起移动，组件不区分观察者。

// Nest handler 内：
return spatialComponent.Move(next)

// 位置与被观察覆盖必须一起变化时，只登记一个空间事实：
return spatialComponent.MoveWithObservedBlocks(next, observedBlocks)

// 只改覆盖、不移动位置：
return spatialComponent.SetObservedBlocks(observedBlocks)
```

组件要求当前 Guard 确实持有 owner 实例，并且存在 SyncMutation。没有配置 `NestOptionWithEntitySync`，或者绕过了正式执行作用域时，方法返回 `ErrSpatialScope`。

组件自己不保存另一份位置。它也不拦截直接写 DAO 的代码，所以业务的移动入口要统一走组件。

### 低层接口

业务已有自己的组件时，可以直接用 Interest 上的方法：

| 方法 | 作用 |
| --- | --- |
| `Interest.QueueMove(e, at)` | 登记一次移动，保留原有覆盖。 |
| `Interest.QueueSpatial(e, at, blocks)` | 在同一个事实里移动并替换覆盖。空的 `blocks` 表示清空覆盖。 |
| `Interest.QueueObservedBlocks(e, blocks)` | 只替换覆盖，不移动位置。 |
| `Interest.BlockAt(at)` | 返回本 Interest 的块编号，越界返回 -1。块编号不能跨 Interest 混用。 |
| `Interest.ObservedBlocks(id)` | 返回覆盖的副本。 |

位置是 DAO 驱动的事实，要走提交门。视野配置（定义、成员、挂接）是直接调用，不排队。

## 3. Interest 的锁与事实队列

Interest 按视野归并来源：每个空间视野的距离与块覆盖、每个关系视野，以及 self。它不另设入口服务、ID 调度器或常驻的 AOI 线程池。

### 两把锁

| 锁 | 谁持有 | 保护什么 |
| --- | --- | --- |
| `registry.mu`（登记侧） | 全部写入口：`Queue*`、Enter / Leave / Show / Hide / Move、视野操作、`SetObserverView` | 视野登记表、已登记目标与代际号、主视野限速、有序日志和事实预算 |
| `mu`（应用侧） | 应用方：ApplySync 在政策阶段里，ApplyAsync 在应用线程里，另有显式 `Apply` 与诊断读 | 按日志顺序执行条目、批次应用、结算与订阅归并 |

写入口只取 `registry.mu`，追加一条日志，不取 AOI 的计算锁。`BandLayer` 这类业务回调仍然串行调用，业务代码不需要改成并发安全。

锁序只允许 `mu → registry.mu`，不能反过来。应用方和诊断读需要登记侧的日志与计数时，只通过 `takeLog`、`requeue`、`releaseFacts`、`backlog`、`drainSnapshot` 在 `registry.mu` 内取快照。释放锁之后只用快照，不再回读 registry 的字段。

Leave、Hide 和再次放置会给目标换代际号。被它们越过的未确认位置事实，确认之后作废。已经就绪的事实在日志里排在前面，会先应用。

### 事实队列与批次

| 配置 | 缺省 | 含义 |
| --- | --- | --- |
| `InterestConfig.MaxQueuedFacts` | 65536 | 事实总数上限。已抽取、已应用但未结算的事实仍占这份预算。 |
| `InterestConfig.BatchSize` | 1024 | 每轮取用就绪事实的软上限。 |
| `InterestConfig.Workers` | GOMAXPROCS | 一批内并行计算 observer 的任务数上限。 |
| `InterestConfig.ApplyMode` | `ApplySync` | 事实的应用模式。 |
| `InterestConfig.BlockLayer` | 跟随视野当前 LOD 层的 0 档 | 块覆盖给的层级。 |
| `InterestConfig.MaxViewsPerPlayer` | ApplySync 为 9，ApplyAsync 为 64 | 一个玩家同时挂接的视野数，含主视野与关系视野。ApplySync 下显式配置超过 9 会拒绝构造。 |
| `InterestConfig.MaxPlayerBlocks` | `DefaultMaxObserverBlocks × DefaultMaxViewsPerPlayer` | 一个玩家全部空间视野合计订阅的块数，启动期核算。 |
| `AOIConfig.MaxObservedBlocks` | 1024 | 单个实体额外覆盖的块数。 |

队列不能用隐藏的第二条队列绕过容量。Flush 停摆（两种模式都会），或应用线程落后（ApplyAsync）时，`Queue*` 返回 `ErrInterestQueueFull`。

`BatchSize` 到了上限之后，会在第一个前缀边界停下，也就是已取用的 Nest 提交全部结束之后。同一提交的多条事实不会被切开，所以一步可能多出交错进来的条目。部分就绪的提交整笔等待。

一个未确认的事务不会饿死无关实体：应用方会越过待确认的前缀，检查后面其他 ID 的事实。同一 ID 的后续事实不会越过它的前驱。

抽取时在同一个短锁内固定框架原子提交门的结果。这样业务刚补齐后半段并提交时，政策不会只处理已经抽出的前半段。

一批处理完还有就绪工作时：

| 模式 | 剩余工作 |
| --- | --- |
| ApplySync | 留给下一次政策阶段，并调 `Manager.WakeSync`。on_change 下会尽快再来一轮。 |
| ApplyAsync | 应用线程立即继续。队里有未确认事实时，按 1ms 起、最长 8ms 退避轮询提交门，因为 periodic 下提交确认没有通知。应用完一批调 `Manager.WakeSync`，on_change 下尽快结算。 |

积压和耗时看这几个指标：

| 指标 | 含义 |
| --- | --- |
| `entitysync_interest_fact_backlog` | 排队、应用中、已应用未结算的事实数 |
| `entitysync_interest_apply_duration` | 应用方每一步的耗时 |
| `entitysync_interest_settle_delay` | 一批从应用完成到被结算的等待 |

### 直接操作与排队操作

直接的 Enter / Watch / Show / Move / MoveView / Hide / Leave / Unwatch / `SetObserverView` 和批次由同一把协调锁串行。业务持有 Entity 锁时，用 `Queue*`、`SpatialComponent` 或视野操作，不要同步等待直接生命周期操作或 AOI 计算。

## 4. 块与观察者

物理成员索引复用 `infra/base/spatial.BlockIndex`。它已有每块一把 RWMutex，跨块 Move 按块编号顺序加锁。同包的 `aoiBlock` 另外保存 observer 的反向索引和额外被观察实体的 ID，不复制 Entity 或 DAO。

每个实体唯一的已应用位置保存在 AOI 的 subject 位置表里。物理归属块按这个位置算出，也是唯一的。

### 观察者与视野

**observer** 是一个空间视野，玩家主视野和业务的空间视野都算。它用 Interest 分配的内部编号；subject 按实体 ID 编号，两张表互不相通。

- observer 登记时带上它跟随的实体 `self`，不跟随时为 0。`evaluatePair`、`evaluateObserver` 的入场候选和 `evaluateObserved` 的覆盖块都按 `self` 排除自己。
- 每个 observer 按自己的 `ObserverView`（LOD 层级和视野大小）推出进入、离开半径和分档。`resubscribe` 的方框、进入 / 保持 / 分档判断和候选筛选都读它。`self` 变化时连同覆盖可见集一起重评。
- 单个 observer 的块预算在构造时按 `AOIConfig.MaxLeaveRadius` 计算（`worstObserverBlocks`）。所有视野都先经 `normalizeView` 夹取和量化，所以运行中不会超过启动时检查过的块数。
- 一个玩家的全部空间视野合计按 `worstObserverBlocks × MaxViewsPerPlayer` 对 `InterestConfig.MaxPlayerBlocks` 核算。
- AOI 事件按视野的挂接玩家扇出。共享视野的一次可见性变化，等于挂接人数次贡献变化。

### 层级与视图

AOI 只产生档号。订阅用的层级由 Interest 在扇出时决定：按视野此刻的 LOD 层调用 `BandLayer(level, band)`。

视野换层时，AOI 完整重评，只对换了档的目标产生 `BandChanged`。档号没变的目标在新层可能对应另一个视图，所以 `SetObserverView`、`SetSpatialView` 和重新 `Enter` / `Watch` 之后，Interest 会先排空 AOI 事件，再按当前可见集给每个挂接玩家重给一遍贡献。层级没变的贡献当场忽略；同一目标的多个来源照常合并。

两层在共同档位和块覆盖上映射相同时（例如缺省的 `DefaultBandProfile`，只看档），`sameLevelLayers` 让换层直接跳过重给，发出的帧和不重给时逐字节相同。

块预算和 `MaxVisible` 都不分层：

- 块预算按 `MaxLeaveRadius` 覆盖每一层的最大离开半径。
- `MaxVisible` 对每个观察者封顶，不随层变。没有“每层单独的 `MaxVisible`”。拉远层要看更多目标时，按拉远的需要设 `MaxVisible`，近景也受同一个值限制。

### 一批的三个阶段

政策的每一批分三段：**串行短写入 → 并行 Observer 计算 → 串行订阅归并**。

全部块写入完成之后才开始读阶段，这样逐块读取时不会因为同一实体迁移而漏读或重复。写入是串行的，并行只用在较重的候选和距离计算上。所以空间写入的吞吐不会随 worker 数线性增长。

每个 observer 独占自己的可见集和事件缓冲。`Workers` 零值取 GOMAXPROCS，一批内最多启动这么多短计算任务，数量还受 dirty observer 数限制。不会为每个块建 goroutine，也不会把 AOI 计算放进 Nest 的 io 池。这批任务完成后才开始下一批写入。

### 什么时候完整重评

读阶段对每个 dirty observer 的结果，都等于一次完整重评（`evaluateObserver`）：重评全部可见成员，再从订阅块里按距离由近到远补入候选。但只在必要时真的做完整遍历：

| 情况 | 做法 |
| --- | --- |
| observer 自己移动、改视野、换 `self`、新登记（`dirtySpatial`） | 完整遍历。 |
| 只有订阅块里的目标动了（`dirtyMoved`） | 写阶段把目标 ID 记到 `interestObserver.moved`。`evaluateMoved` 只评估这些目标，前提是能证明结果与完整重评逐项相同。 |

`evaluateMoved` 可用的条件是两条同时成立：

- 上次评估之后，这个 observer 没有被串行的逐对评估改过（`settled`）。
- 这一批处理之后可见集仍然是满的，并且最远成员不比 `refusedMin` 远。`refusedMin` 是因容量被拒绝或淘汰、但在进入半径内的目标的距离平方下界。没有未入选目标时，这一条总成立。

成员离开腾出了位置、成员移远超过下界，或者之前走过串行路径时，回到完整遍历补位。

这对多视野负载影响很大。每个玩家挂 16 个额外空间视野时，1000 个玩家共约 1.7 万个 observer。如果每次目标移动都让旧、新块上的全部 observer 完整重评，每批 1% 的目标移动会波及约 97% 的 observer，每个都要遍历约 12 块、300 个候选并排序，政策阶段一次约 80 ms，超过 50 ms 的同步周期。按上表区分之后，在把这个场景缩小到 1/4 的 `BenchmarkAOIBatchDenseViews` 里，4250 个 dirty observer 中只有约 121 个需要完整遍历。

`TestAOIMovedOnlyEvaluationMatchesFullRecompute` 和 `TestAOISelectiveRecomputeMatchesFullRecompute` 以强制完整重评为参照核对结果，覆盖容量饱和、同距并列和批间串行操作。

### 串行路径

不在批次内的调用（例如 `MoveSubject`）只做逐对评估，不补位。单区域 AOI 的 `MaxVisible` 在这条路径上只在未入选目标进入或移动时淘汰严格更远的成员（`evictFarther`，同距保留在位者）。入选目标远离时，不会让别的目标补上来。

批次路径则对被波及的 observer 按完整重评补位。因此容量饱和时，两条路径得到的可见集可能不同。

### 距离、覆盖与名额

- 读锁只用来短暂复制候选。精确距离、排序和订阅都在块锁外完成。
- 观察覆盖按 observer 自己的离开半径实际求交，不写死九宫格。
- 同块移动仍然检查距离、滞回和档位。
- 空间 `MaxVisible` 对每个 observer（也就是每个空间视野）的跨块集合应用一次，不按玩家并集计算。距离并列与滞回规则不变。

### AOICluster

AOICluster 复用同一套 AOI 块。跨区域成员和边界镜像由 Cluster 的协调锁串行处理。镜像方框按观察者自己的离开半径计算，`SetObserverView` 改视野时会重建镜像。Cluster 没有做成并行的区域写入系统，正式 Interest 的入队也不经过这把锁。

AOICluster 的 `MaxVisible` 在所有区域的候选里统一选最近的 N 个，同距按实体 ID 升序。每次操作之后，每个观察者的入选集合都等于这个排序的前 N 个。

因此目标或观察者移动时，即使仍在同一距离档、区域没有产生 Enter / Leave / BandChanged，也会重新选择（见 [aoi_cluster.go](../../framework/sync/entitysync/policy/aoi_cluster.go) 的 `collectAfterMove`）：

| 情况 | 做法 |
| --- | --- |
| 目标移动 | 看得见它的观察者都登记在旧、新位置块的反向索引里（含边界镜像），不扫描全部观察者。没收到区域事件的观察者先做 O(候选数) 的边界检查 `crossesCapacityLocked`：入选目标排到了某个被抑制的候选之后，或被抑制的目标排到了某个入选目标之前，才完整排序重排。收到区域事件的照常重排。 |
| 观察者移动 | 它到所有目标的距离都变了，只完整重排它自己。 |
| `AddSubject` / `AddObserver` 用已存在的 ID | 按移动处理，规则同上。 |

没设容量时不做这项工作。

代价：`BenchmarkClusterFlushRandomWalkCapped`（1000 目标、100 观察者、每个观察者约 45 个候选、上限 16、每步全部目标移动）里，同档也重选让每步从 5.8ms 增到 10.7ms，分配从 13.1k 增到 14.5k。对每个看得见目标的观察者都完整重排则要 62ms。不设容量的 `BenchmarkClusterFlushRandomWalk` 没有差异。

Cluster 的容量规则和单区域 AOI 的 `MaxVisible` 规则不同，不能互相推断。

## 5. 让实体在多个块里被看见

一个实体只有一个真实位置，但可以额外声明在别的块里被看见，这叫 **BeObservedEntity**。

| 数据 | 含义 |
| --- | --- |
| ownerBlock | 实际位置对应的唯一物理归属块 |
| observedBlocks | 业务额外声明的被观察块集合；可为空，不移动实体 |
| observer.watchBlocks | 观察者覆盖的块集合 |

可见条件是 `watchBlocks ∩ observedBlocks ≠ ∅`，不再按实体到观察者的普通进入半径过滤。

- 实体真实位于 A，而覆盖 B、C 时，观察 B 或 C 的人都能看见它。
- 同时观察 B 和 C，也只有一个对象、一份订阅。
- 移除 B 但仍命中 C，不退订。

### 覆盖怎样参与订阅

块覆盖是每个空间视野的一个固定来源，命中的各个块不各算一个来源。Interest 把距离、关系视野和 self 的结果收齐之后才向 Manager 发布，所以来源切换不会先 remove 再 create。

层级取 `InterestConfig.BlockLayer`。零值跟随空间视野当前 LOD 层的 0 档，即 `BandLayer(level, 0)`，换层时一起重给。视图仍经过现有的白名单和优先级校验，覆盖增多不会扩大权限。

块来源不占普通空间视野的 `MaxVisible`，所以总可见数可以超过 49 个加自己。它仍受会话传输、快照预算和背压约束。

会话持有的对象超过会话上限 `Limits.MaxObjects`（缺省 100）时，Manager 暂缓只经块覆盖看见的对象，并通知 Interest。Interest 收紧这名玩家空间视野的上限，从最远的成员开始让出，一直减到真正腾出位置为止，也就是离开的成员不再被别的来源持有。最终可见数由会话上限截住，多出的部分由主视野按距离让出。规则见 [Entity Sync 生产契约](ENTITY_SYNC.md)的“超额降级”一节。

### 覆盖集合的规则

- 覆盖集合先复制、排序、去重并完整校验。非法块或超过 `AOIConfig.MaxObservedBlocks`（缺省 1024）时整体拒绝，不截断。
- 更新只改新旧差集，没变的覆盖保持不动。写阶段结束之前，observer 读不到部分结果。
- Hide / Leave 清掉被撤销角色的覆盖和排队事实。同一 ID 重建时，不会继承被撤销的旧事实。

## 6. 提交门与内容发布屏障

只靠“已解锁且提交已确认”保证不了 AOI 事实已经应用。分批处理或并发入队时，实体内容可能已经可以发送，而位置或覆盖还在政策队列里。这时新内容会发给旧的订阅者。

内容发布屏障解决这个问题：

- 每条事实准入时调用 `SubjectSyncState.HoldSyncPublication`。
- 事实应用并完成来源归并、被回滚或拒绝而丢弃、角色被撤销、或 Interest 关闭时，屏障释放。释放是幂等的。多个 Interest、多条事实各持一份。
- 有事实没完成时，`PrepareViews` 返回已有的 `ErrSyncCommitPending`。脏数据保留到后续轮次，这不算发送失败。

**屏障不参与 `SyncConditionFor`，也不阻止 Guard 内冻结。** 否则会出现“事实在等自己完成”的循环。Confirm / Release、Remote 部分拒绝等原有提交语义不变。Guard 上没有挂 AOI 业务回调，WAL 确认线程也不取块锁。

## 7. 源码与测试

源码都在既有包内：

| 文件 | 内容 |
| --- | --- |
| `policy/spatial_component.go` | 手写接入组件 |
| `policy/interest_queue.go` | 事实、预算与提交 |
| `policy/aoi_block.go` | 扩展覆盖与批次 |
| `policy/aoi.go` | 空间与 observer |
| `policy/interest.go`、`policy/view.go` | 视野登记表与按视野的最终归并 |
| `entity/sync_commit.go`、`entity/subject_sync.go` | 内容发布屏障 |

跑相关测试：

```sh
GOWORK=off go test -race ./framework/entity ./framework/sync/entitysync/... ./framework/nest ./wiring/nest
# 正式生成DAO/Entity + Nest handler/Guard/undo + 手写Spatial组件；无NATS、无压测
ROOST_NEST_GAME_RACE=1 bash scripts/perf/nest-game.sh --check-spatial
```

第一条命令同时跑 AOICluster 和 Sync、Nest 的既有回归。`TestQueuedSpatialFactBlocksContentUntilPolicyApplied` 检查发布屏障：空间事实没处理时 `PrepareViews` 返回 `ErrSyncCommitPending`，处理后正常发布。

### 压测开关

`scripts/perf/nest-game.sh` 有两项 Block AOI 相关的开关，只在 `ROOST_NEST_GAME_SYNC=1` 时生效：

| 开关 | 作用 |
| --- | --- |
| `ROOST_NEST_GAME_LAYOUT=concentrated` | 观察者集中在约一个块内。缺省是 `spread`。 |
| `ROOST_NEST_GAME_OBSERVED_BLOCKS=N` | 玩家 Unit 每次改值经 `QueueSpatial` 额外覆盖 N 个块，压覆盖扇出。N 取 0 到 64，缺省 0。核对时改用 `Interest.Seen` 的全部来源。 |

结果里带首错定位：各层的第一个错误带墙钟时刻。值不收敛时，日志列出缺少或多出的对象，以及它们是否已在 Manager 订阅。

做压测比较时，固定队列容量、输入和布局。记录事实排队时间、块锁等待、observer 计算、Nest 最老等待、handler / HB 和 Sync 到客户端的 P99、拒绝、内存和 NATS 出站。门槛是 P99 ≤ 50ms，同时记录最大值和超过 50ms 的次数。

## 限制

- 重档容量没有在当前实现上证明过。1000 玩家、10000 实体、每玩家每秒 10 条消息时，1Hz/1% 改值的 15 分钟负载通过；10Hz/5% 在 802.919 秒先出现 Gate 准入耗尽，805.465 秒 Nest 队列满，最终 EOF、值不一致，失败。数据见 [Gate、Nest 与 Block AOI 性能验证](../performance/GATE-AOI.md)。
- 上面那组负载的客户端与 Game 在同一进程，移动用的是 `QueueMove`，没有压额外 observedBlocks 的扇出。独立客户端进程、边界密集移动和重档下的覆盖扇出都还没压测。
- `MaxQueuedFacts` 和 Nest 短池等待的缺省容量都是 65536。它们只是突发缓冲，调大队列不会提高吞吐。
- 空间写入是串行的，吞吐不会随 `Workers` 线性增长。
- 块来源不占 `MaxVisible`，额外覆盖会增加扇出。负载评估时要单独统计这部分。
- 单区域 AOI 的串行路径不补位，批次路径补位。容量饱和时两条路径的可见集可能不同。
- AOICluster 的容量层没有滞回。两个目标在第 N 名附近来回交换时，每次移动都会产生 Leave / Enter；在上面的 Cluster 基准里，97 步的 Enter 数从 25012 增到 28918（+15.6%）。抖动和重排代价只在候选数超过 N 时出现。把容量当作人群聚集时的带宽保护阀，N 取正常场景达不到、聚集时能限住带宽的值；或者不设 `MaxVisible`。
- 地图对象少时，也不能无限加大地图或视野半径。单个观察者的块预算和一个玩家的合计块预算都在启动期核算，超出即拒绝构造（`ErrInterestBudget`）。
- KDTree 在目标有净移动后的下一次查询会重建。上面基准的前三行里，观察者也移动时（“完整”列）它的开销远高于另外两种。
- 组件不拦截直接写 DAO 的位置修改。绕过组件写位置时，Interest 看不到这次移动。
