# terrain

让玩家在场景里改地形：用笔刷抬高、压低地面或刷材质，在地上放置和拆除建筑。编辑会落库，并同步给附近的人。适合一张或几张不大的地图、只在一个进程里运行的建造玩法。

```sh
roost module add terrain
```

依赖 scene，scene 又依赖 actor 和 scenespace，装 terrain 时会一起装上。服务还要带 nest Mod。没有别的模块依赖 terrain。

算法本身（地形包读写、视图、笔刷、行走判定）在框架的 `gameplay/terrain`，见 [gameplay/terrain](../../gameplay/terrain/README.md)。本模块提供持久实体、编辑事务和与场景的接线。

## 快速上手

模块启动时会生成一张缺省地图，开成 **2 号**场景，不需要任何配置。客户端按下面的顺序发请求：

```text
SceneChange   {FromID: 0, ToID: 2}
TerrainBrush  {SceneID: 2, Sequence: 1, Op: "raise", X: <x>, Y: <y>, Radius: 300, Strength: 5}
TerrainBuild  {SceneID: 2, Sequence: 2, X: <整米的 x>, Y: <整米的 y>}
```

`SceneChange` 的应答里有玩家的站位 `X` / `Y`。编辑点要在站位 16m 以内。出生点在 (6000, 6000)，笔刷范围不能盖到它。坐标单位都是厘米。

## 地形是怎么表示的

地形是 2.5D 高度场：

- 一张图切成 64m × 64m 的**块**，每块 64 × 64 个采样点，间隔 1m。
- 每个采样点有一个高度原始值和一个材质号。高度原始值 1 代表 10cm。
- 底图来自一个只读的**地形包**（Pack）。玩家的编辑存成每块一个持久实体，叠在底图上。
- 坐标单位是厘米。
- 每座建筑占 2 × 2 个采样点，由**锚点**定位：锚点是这四个点里 x、y 都最小的那个。一个锚点对应一个固定的建筑槽，拆除后槽和版本号都保留。

## 客户端协议

定义在 `protocol/def/terrain.go`：

| 协议 | 请求 | 应答 | 作用 |
| --- | --- | --- | --- |
| `TerrainBrush` | `TerrainBrushRequest{SceneID, Sequence, Op, X, Y, Radius, Strength, Material}` | `TerrainBrushResponse{Code, Reason, Result}` | 笔刷。`Op` 取 `raise`（抬高）、`lower`（压低）、`paint`（刷材质） |
| `TerrainBuild` | `TerrainBuildRequest{SceneID, Sequence, X, Y}` | `TerrainBuildResponse{Code, Reason, Result}` | 在锚点 `X` / `Y` 放一座建筑 |
| `TerrainRemove` | `TerrainRemoveRequest{SceneID, Sequence, X, Y}` | `TerrainRemoveResponse{Code, Reason, Result}` | 拆掉锚点 `X` / `Y` 上自己的建筑 |
| `TerrainQuery` | `TerrainQueryRequest{SceneID, X, Y}` | `TerrainQueryResponse{LastSequence, Code, Reason, Chunk}` | 读一块的当前数据和自己最后一个成功的编辑序号。这里的 `X` / `Y` 是块坐标 |

`TerrainQuery` 返回的 `Chunk` 是 `TerrainChunkInfo{SceneID, X, Y, BaseRevision, Version, Heights, Materials}`。

三条编辑协议的 `Result` 都是 `TerrainEditResult`：

| 字段 | 含义 |
| --- | --- |
| `Sequence` | 这次编辑的序号 |
| `Duplicate` | 为真表示这是重发，没有再执行一次 |
| `Changed` | 改动的采样点数 |
| `BuildingID` | 涉及的建筑号 |
| `Standing` | 建筑现在是否立着 |
| `ProjectionPending` | 为真表示这张图有一次提交后的本地投影失败，正在等服务端恢复 |

请求被拒时，应答只有 `Code` 和 `Reason`，不带 `Result` 或 `Chunk`。连接保留，被拒的命令不消耗序号。

请求里只有操作、坐标和序号。操作人取自登录会话，块的实体号和建筑属主由服务端推导，客户端也不能直接上传地形数组。地形块和建筑的内容走场景的实体同步下发，没有单独的推送协议。

### 编辑序号

每名玩家有一个连续的编辑序号，所有地图共用一个。

- 新命令的 `Sequence` 必须是上一个成功序号加 1。新玩家从 1 开始。
- 同一个序号、同样的内容再发一次，服务端不写任何东西，返回上次的应答并把 `Duplicate` 置真。
- 同一个序号换了内容、跳号、旧号，都答 `terrain_sequence`。
- 断线重连后不确定发到哪了，先发 `TerrainQuery` 取 `LastSequence`，再从它的下一个接着发。

## 在服务端调用地形

运行期对象 `Runtime` 在 `game/modules/terrain/service/runtime.go`，用 `service.FromRegistry(registry)` 取得，能力名是 `gameplay.terrain`。

| 方法 | 作用 |
| --- | --- |
| `Open(ctx, id int64, path string) (*logic.World, error)` | 用一个地形包开一张地形图，同时在 scene 里开出同号场景。只给可信的服务端代码用 |
| `Execute(ctx, playerID, command) (logic.Result, error)` | 执行一条编辑命令。客户端协议走的就是它 |
| `Query(ctx, playerID, sceneID, key)` | 读一块。要求这名玩家在这张图里 |
| `Refresh(ctx, id) error` | 投影失败后，从 DAO 重新恢复本进程的视图、占地和建筑显示。不产生新的编辑序号 |
| `World(id)` | 取一张已经开着的图 |
| `Stop(ctx)` | 停机入口 |

包级函数有 `Start(registry)`（模块的运行期入口，由生成的接线自动调用）和 `DefaultPack()`（生成缺省地形包）。

常见用法：

- 判断一个点能不能站、有没有被建筑占：`world, err := runtime.World(sceneID)`，然后 `world.Blocked(point)`。这是已提交的投影，只能当候选。真正修改时仍要在事务里查块的 `Lots`。
- 代玩家执行一次编辑（GM、剧情）：`runtime.Execute(ctx, playerID, logic.Command{…})`。序号规则和客户端一样。
- 读一块的当前数据：`runtime.Query(ctx, playerID, sceneID, key)`。

### 规则与类型

都在 `game/modules/terrain/rules.go`：

| 名字 | 说明 |
| --- | --- |
| `Command{SceneID, Sequence, Op, X, Y, Radius, Strength, Material}` | 编辑命令，是 `view.TerrainCommand` 的别名 |
| `Result`、`ChunkState`、`SiteState` | 分别是 `view.TerrainResult`、`view.TerrainChunkState`、`view.TerrainSiteState` 的别名 |
| `ValidateCommand`、`CommandDigest`、`CommandPoint`、`CommandBrush`、`CommandFootprint` | 命令的校验、摘要、作用点、对应的框架笔刷、建筑占地 |
| `ChunkUnique`、`SiteUnique` | 由场景号和坐标算出块和建筑的持久实体号 |

`World`（`game/modules/terrain/world.go`）是一张图的只读底图加上提交后的投影。它提供 `Blocked(at)`、`Occupied(key, index)`、`Failures()`。它本身作为场景的 `Ground`，它的 `Walker` 作为场景的 `Surface`。

## 组件与实体

| 组件 | 挂在 | 包 | handler 参数 | 方法 |
| --- | --- | --- | --- | --- |
| `Terrain()` | Player | `game/components/terrain` | `view.ITerrainEntity`，同时要用 actor 时写 `view.PlayerEntity` | `Check(command, sceneID)` 锁内判重与授权，`Record(command, result, delta)` 记账，`BuildingCount()`，`Sequence()`。接口是 `view.Terrain` |
| `TerrainChunkData()` | TerrainChunk | `game/components/terrainchunkdata` | `view.ITerrainChunkDataEntity` | `Initialize` 开图，`Validate` 按地图身份核对，`Apply` 应用笔刷，`SetLots` 改占地，`State` 取快照，`Lot`。接口是 `view.TerrainChunkData`。存档校验在组件的 `OnInitFinish` 里 |
| `TerrainSite()` | TerrainBuilding | `game/components/terrainsite` | `view.ITerrainSiteEntity` | `Validate`、`Set`、`Snapshot`、`SceneID`。接口是 `view.TerrainSite` |

组件的类型号和工厂登记都在各自的组件包里。实体包 `game/entities/terrain_chunk` 和 `game/entities/terrain_building` 只放实体本身、同步脏位的宿主方法 `PublishSyncDirty`（`view.TerrainChunkDataHolder` / `view.TerrainSiteHolder`）和同步打包器。

模块没有给别的功能留“编辑之后”的钩子。

## Nest handler

都在 `game/handler/terrain.go`，都是 `rollback=undo`，持久级别用缺省的 async。统一经 `sender.NewTerrainSender(client)` 调用。

| handler | 参与者 | 作用 |
| --- | --- | --- |
| `handlerTerrainBrush` | 笔刷涉及的块 + Player | 笔刷 |
| `handlerTerrainBuild` | 涉及的块 + 建筑 + Player | 放置和拆除共用 |
| `handlerTerrainQuery` | 一块 + Player | 读一块 |
| `handlerTerrainLoad` | 一张图的所有块 | 开图时装载 |
| `handlerTerrainSite` | 一座建筑 | 读建筑快照 |

## 编辑怎样提交

每次编辑都在锁内重新核对玩家当前所在的场景和距离，操作点离玩家不能超过 16m（`EditReach`）。拆除还要核对建筑属主。重发的命令同样要过这一步。

一次笔刷涉及的所有块和 Player，或一次建筑操作涉及的块、建筑和 Player，在同一笔 Nest 事务里。提交被拒时它们一起回滚。判断重叠只查锁内 DAO 里的 `Lots`，不查缓存。

提交之后才更新本进程的行走视图、占地和建筑显示。如果这一步失败，持久的编辑不会回滚：服务端记一条 Error，之后的应答里 `ProjectionPending` 为真，直到可信的服务端调 `Refresh` 恢复。

## 数据

| DAO | 位置 | 字段 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `TerrainChunkDao` | `db/def/terrain_chunk.go`，集合 `terrain_chunk` | `SceneID`、`X`、`Y`、`BaseRevision`、`Version`、`Heights`、`Materials` | 是 | 是，给视野内的人 |
| | | `Lots`：采样点到占着它的建筑号。占地以它为准 | 是 | 否 |
| `TerrainBuildingDao` | `db/def/terrain_building.go`，集合 `terrain_building` | `SceneID`、`GX`、`GY`、`OwnerID`、`Standing`、`Version` | 是 | 是 |
| `PlayerDao.TerrainLedger` | `db/def/terrain.go`，`TerrainLedgerState{Sequence, Digest, Reply, Buildings}` | 编辑序号、最后一条命令的摘要和应答、站立的建筑数 | 是 | 否 |

`terrain_chunk` 和 `terrain_building` 按服分库（`dbscope=sid`），物理库名是 `<库>_<sid>`。地图只在一个进程里，归本服所有。

## 缺省地图与规则常量

没有配置表，也没有配置键。启动时生成一份缺省地形包放在临时文件里，用它打开 2 号场景：

| 项目 | 值 |
| --- | --- |
| 大小 | 2 × 2 块，即 128m × 128m |
| `BaseRevision` | 1 |
| 地面 | 高度 10m 的平地 |
| 水位 | 0 |
| 出生点 | (6000, 6000) |

scene 自带的 1 号平面场景保留不动。

业务规则写在 `game/modules/terrain/rules.go` 顶部的常量和 `ValidateCommand` 里：

| 常量 / 规则 | 值 | 含义 |
| --- | --- | --- |
| `MaxMaps` | 4 | 一个进程最多开几张地形图 |
| `MaxBuildings` | 32 | 每名玩家最多几座站立的建筑 |
| `EditReach` | 1600 | 编辑点离玩家的最远距离（16m） |
| `MaxRadius` | 400 | 笔刷半径上限（4m），下限是 1 |
| `MaxSceneID` | 2²⁰−1 | 场景号上限，下限是 2 |
| 抬高 / 压低 | `Strength` 1～20，`Material` 必须为 0 | 一次最多改 2m |
| 刷材质 | `Material` 0～4，`Strength` 必须为 0 | |
| 高度原始值 | 0～200 | 抬高到 200 为止，压低到 0 为止 |
| 建筑 | 锚点在整米坐标上，`Radius`、`Strength`、`Material` 都为 0 | |

一张图最多 2 × 2 块，这个限制写在 `world.go` 里。一次笔刷最多涉及 4 块。

## 错误码

定义在 `internal/errors/terrain.go`。`game/modules/terrain/rules.go` 里的 `ErrInvalid`、`ErrDenied`、`ErrSequence`、`ErrOccupied`、`ErrSite`、`ErrFull` 就是这几个值，服务端调用方用 `errors.Is` 判别。每种正常拒绝一个码，端点把它填进应答，不记 Error 日志。

| 码 | 什么时候出现 | 客户端怎么办 |
| --- | --- | --- |
| `terrain_invalid` | 请求本身不合规：未知操作，坐标或块坐标出界，半径、强度、材质超出范围，建筑锚点不在整米上 | 改请求，不要原样重发 |
| `terrain_denied` | 玩家不在这张地形图里（或那个场景不是地形图），操作点离得太远，要拆的建筑不是自己的或已经不在 | 走近、进对场景，或换目标 |
| `terrain_sequence` | 序号不是上一个成功序号加 1，或同一个序号换了内容 | 用 `TerrainQuery` 取 `LastSequence`，从下一个接着发 |
| `terrain_occupied` | 笔刷盖到了建筑脚下，或新建筑和已有的重叠 | 换位置 |
| `terrain_site` | 出生点受保护（不能刷、不能建），或要建的四个点在水下、高差超过 50cm | 换位置 |
| `terrain_full` | 这名玩家站立的建筑数到了上限 | 先拆掉一座 |

不是玩家造成的失败不带业务码。端点答框架的内部码，并记一条 Error：

- `ErrBase`：持久地形的 `BaseRevision` 和地形包版本不符。
- `ErrState`：持久数据或服务端传入的参与者和这张图对不上。
- 提交失败。

## 日志

记录在 `game/controllers/terrain.go` 和 `game/modules/terrain/service/runtime.go`：

| 事件 | 级别 |
| --- | --- |
| 建造、拆除确认，带序号、建筑号和 duplicate | Info（有 ctx 时用 `slog.InfoContext`） |
| 开图、关图、`Refresh` 完成 | Debug |
| 端点异常、提交后投影失败 | Error |
| 正常的规则拒绝、笔刷成功 | 不记 |

成功日志在提交返回之后才写。重发的确认会再记一次，所以不能拿它当资产流水。

## 按需求改

用自己的地形包：在可信的服务端代码里调 `runtime.Open(ctx, sceneID, packPath)`。每张图最多 2 × 2 块。要更大，先改 `world.go` 里 `OpenWorld` 和 `Occupied` 对 2 × 2 的假设。

调编辑距离、笔刷半径、建筑上限、地图数：改 `game/modules/terrain/rules.go` 顶部的常量和 `ValidateCommand`。

把拒绝分得更细，比如“太远”单独一个码：

1. 在工程里运行 `roost add errcode` 加一个自己的码。
2. 在 `rules.go` 加一个 `Err…` 指向它。
3. 把对应的那处 `return` 换成新的错误。

已有六个码的含义不要改。

多种建筑、朝向、建造消耗：在 `TerrainBuildingDao` 里加字段，新字段用新的 store 键。在 `handlerTerrainBuild` 的事务里扣资源，同一个 Player 上的 wallet、bag 可以直接调。

**下面这些不要改**：`ChunkUnique` / `SiteUnique` 的编号方式（它们决定持久实体号）；两个 DAO 已有的 store 键和集合名；“先查锁内的 `Lots` 再写，提交后才发布视图”的次序。

## 和其他模块配合

- 用 scene：`Manager.Open` 开带 `Ground` / `Surface` 的图。块和建筑通过 `Space().Enter` / `Leave` 进出视野。停机时用 `Manager.Drain` 只排空自己的图。
- 装了 monster：terrain 停机时，scene 按图排空，先清走这张图上的怪物，别的地图不受影响。排空中途失败时，数据和资源都保留，可以重试。这部分只有测试场景，没有额外的代码文件。

## 测试

```sh
roost module verify terrain
```

模块自带的场景使用真实的 Nest 多实体事务、生成的 DAO 和 Sender、真实的地形包读写。提交器和同步传输用内存替身，所以这些测试不覆盖跨进程的耐久性、客户端渲染和容量性能。和 monster 一起装时，联动场景会单独列出来。

## 限制

- 一个进程最多 4 张地形图，每张图最多 2 × 2 块。要更多或更大，按“按需求改”一节改常量和 `world.go`。
- 场景号必须在 2 到 2²⁰−1 之间。一个编号始终代表同一个编辑空间，关图、重启后不要把它配给另一张地图。
- 地图只在一个进程里有效，不支持跨进程或分区地图的编辑。需要大世界或分区场景的可编辑地形，本模块不适用；game-demo 里有另一套带分区的实现可以参考。
- 地形块和建筑走 scene 的视野，“每个观察者视野里最多 128 个实体”的上限同样算上它们。
- 建筑固定占 2 × 2 个采样点，没有旋转、类型和参数。多种建筑要自己加字段。
- 只保留最后一条命令的回执。更早的成功命令重发会被拒绝，不会重做，也拿不回当时的应答。
- 跨块的提交在存储上是原子的，但视图逐块发布，跨块边界的读取可能看到前后两个时刻的数据。
- 投影失败后 `Refresh` 不会自动重试。看到投影失败的 Error 日志或 `ProjectionPending` 后，要由你的服务端代码调用它。
- 一个旧的 `Refresh` 晚完成，不会清掉它之后发生的新故障；那次新故障要再调一次 `Refresh`。
- 一种拒绝只有一个码，不再细分。`terrain_denied`、`terrain_site`、`terrain_invalid` 都不说明是哪一种原因，`Reason` 是固定文本、不带坐标或数值。要细分，按“按需求改”一节加码。
- `Open` 超过地图数上限时返回的也是 `ErrFull`，和 `terrain_full` 同值。它只在服务端出现，不会发给客户端。
- 换底图要先迁移。已有编辑的 `BaseRevision` 和新地形包不符时开图失败，旧数据保留（`ErrBase`）。同一个 `BaseRevision` 的包内容不能变。没有自动丢弃编辑，也没有热换包。
- 地形包加载失败会让服务启动中止。
- 客户端拿不到权威的占地表，因为 `Lots` 不下发。
- 不做物理、洞穴和流体、建筑配置表、任意形状的地基整平、区域配额、编辑频率限制、大地图的流式装卸。体素或可挖洞的地形、建造很重的玩法（多类型、升级、连接规则）不适合直接用本模块。
- 模块的运行期入口在框架 Mod 启动之后、业务 `Service.Init` 之前运行，不能依赖业务 Init 才发布的能力。停机时业务先停，模块按依赖反序停。
- 自动接线只在生成的 bootstrap 里生效。手动构造服务时要用 `NewWithModules()`。
- 服务生命周期只支持一次 Init、串行 Shutdown，不支持停了再启动。
- 玩家换服后，他的块和建筑留在原服的库里。建筑仍然属于他、立在原地图上，只有回到原服才能拆。
- 换服时 `TerrainLedger` 随 Player 一起搬：序号接着用，站立建筑数仍然算上原服那几座，上限按玩家算，不分服。
- 合服时，如果两个服的普通场景是同一张图，`sidmerge migrate` 会碰到 `_id` 相同、内容不同的块和建筑，整体停止并逐条报告冲突。先决定其中一个服的图怎么处理（丢弃、换图号或另开一张图），再重跑。
