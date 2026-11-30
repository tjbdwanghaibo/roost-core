# terrain

`gameplay/terrain` 是可编辑地形的底座。它管一张 2.5D 高度场地图怎么分块、怎么存成文件、怎么在内存里查高度和材质、怎么用笔刷改、怎么判断能不能走。

这个包只有纯逻辑和文件 I/O，不依赖 Nest、DataEngine 和 entitysync。被玩家改过的块怎么做成实体、怎么持久化、怎么同步给客户端，由你的工程接入。game-demo 模板里有一份完整的接法，见 [demo](../../demo/README.md)。

打开一个地形包，装入要用的块，然后查询：

```go
pack, err := terrain.OpenPack("world.pack")
if err != nil {
	return err
}
view := terrain.NewView(pack)
meta := view.Meta()
for key := range terrain.ChunksIn(rect) { // rect 是你要用的范围，spatial.Rect
	if meta.Contains(key) {
		if err := view.LoadBase(key); err != nil {
			return err
		}
	}
}
ground, err := view.Probe(x, y) // 高度、材质、是不是水
```

## 坐标与块

| 项 | 约定 |
| --- | --- |
| 世界单位 | 整数，1 单位 = 1 厘米，和 cellworld 一致 |
| 块 | 64m × 64m（`ChunkSize` = 6400 单位），每块 64 × 64 = 4096 个采样点（`ChunkPoints`） |
| 采样 | 间隔 1m（`SampleSpacing` = 100 单位） |
| 共享边 | 世界采样点 (gx, gy) 只属于块 (⌊gx/64⌋, ⌊gy/64⌋)。块的右边与上边那一排采样点归右、上邻块，不重复存 |
| 块内下标 | 行优先，`下标 = j·64 + i`，i 沿 X、j 沿 Y。`Heights` 和 `Materials` 都按这个顺序 |
| 高度 | `uint16` 原始值，1 = 10cm（`HeightStep`）。世界高度 = `HeightBase + 原始值 × 10`，单位厘米 |
| 地图范围 | 从世界原点开始：`[0, ChunksX·6400) × [0, ChunksY·6400)`，每边最多 1024 块（`MaxChunksPerSide`） |
| 块 ID | `ChunkKey.ID()`：高 32 位 X、低 32 位 Y，各按 uint32 位模式。地图内的 ID 小于 2^63，可以放进 int64 拼实体 ID |

块大小、采样间隔和高度步长是常量，不是配置。它们决定 DAO 的形状和客户端算法，服务端、客户端与地形包必须完全一致。包头里记着这些值，读包时逐项核对，不一致就按 `ErrPackVersion` 拒绝。

换算函数：

| 函数 | 作用 |
| --- | --- |
| `ChunkOf(x, y)` | 包含世界坐标 (x, y) 的块。向负无穷取整。远在地图外的坐标饱和到 int32，不会回绕进地图 |
| `PointIndex(x, y)` | 所在 1m 格左下角的采样点：所属块和块内下标 |
| `ChunkKey.Origin()`、`ChunkKey.Bounds()` | 块的最小角，块覆盖的半开矩形 |
| `ChunksIn(rect)` | 与矩形相交的全部块，不管在不在地图内。用 `Meta.Contains` 过滤 |
| `KeyFromID(id)` | 从 `ChunkKey.ID()` 还原块坐标 |

和 cellworld 一起用时，格的尺寸也按厘米写。48 块的格是 `cell_size` 307200，500m 的 Ghost 带是 `ghost_band` 50000。格边长必须是 6400 的整数倍，网格原点也要落在 6400 的整数倍上，这样块不会跨格。

## 制作地形包

**原始地形包**（base pack）是一个只读文件，存整张地图没被玩家改过的样子。用 `WritePackFile` 写：

```go
meta := terrain.Meta{BaseRevision: 1, ChunksX: 16, ChunksY: 16, WaterLevel: math.MinInt32}
err := terrain.WritePackFile("world.pack", meta, terrain.Flat(meta, 100, terrain.GenGrass))
```

`Meta` 是地图参数，记在包头里：

| 字段 | 含义 |
| --- | --- |
| `BaseRevision` | 原始地形的版本，美术每次重新出图加一 |
| `ChunksX`、`ChunksY` | 地图每边的块数，范围 1 到 1024 |
| `HeightBase` | 高度原始值 0 对应的世界高度，厘米 |
| `WaterLevel` | 全局水位线，世界高度，厘米。不要水时设 `math.MinInt32` |
| `WaterRegions` | 区域水位，见[水](#水) |

第三个参数是 `ChunkSource`，逐块给出数据。包里自带三种：

| 来源 | 用途 |
| --- | --- |
| `RAWImport{…}.Source(meta)` | 读美术导出的 RAW16 高度图和 RAW8 材质图。大小端、Y 翻转、按 `MaxHeight` 换算都可选。图不必是块的整数倍，图外的采样点复制图边 |
| `Generated(meta, seed)` | 只用整数运算的确定性程序化地形，同一参数在任何机器上逐位相同。给测试、压测和客户端对照数据用 |
| `Flat(meta, raw, material)` | 一张平地，每个点同一高度和材质。给演示和手工试玩用 |

`WritePackFile` 先写同目录的临时文件，fsync 后改名，失败时原文件不变。要写到别处用 `WritePack(io.WriterAt, meta, src)`。写包按批（256 块）并行取块和压缩，所以 `ChunkSource` 必须能并发调用。输出逐字节确定，与并行度无关。

本包没有命令行工具，游戏工具链直接调这些函数。game-demo 模板的 `cmd/terrainpack` 是一个现成的例子，缺省写平地。起伏的 `Generated` 地形在 45° 行走规则下大半的边走不通，不适合演示。

## 读地形包

| 入口 | 行为 |
| --- | --- |
| `OpenPack(path)` | 只读包头与索引表并整体校验。10km × 10km 的地图（157 × 157 块）约 1MB |
| `Pack.ReadChunk(key)` | 一次 `ReadAt`，校验这块的 SHA-256，解码，返回新分配的 `Chunk` |
| `Pack.ChunkSum(key)` | 索引表里这块存储字节的 SHA-256，不读块数据。客户端可以用它核对自己的资源 |
| `Pack.Meta()` | 包头里的地图参数，返回副本 |
| `Pack.Close()` | 关闭文件。之后的 `ReadChunk` 返回 `os.ErrClosed` |

`OpenPack` 在包头或索引表坏了时返回 `ErrBadPack`，在格式版本或几何常量不符时返回 `ErrPackVersion`。

`ReadChunk` 可以被任意多个 goroutine 并发调用。它做文件 I/O，不要在 Nest short 池里调用。

坏了的块返回 `ErrCorruptChunk`，错误里带块坐标，其他块照常可读。本包不会用默认数据顶替坏块。每次读块都校验 SHA-256，因为块数据里翻转一个比特时 DEFLATE 解码仍可能“成功”，只有 SHA-256 能发现。

### 包格式

单文件，格式版本 2，整数全部小端。逐字节布局在 [pack.go](pack.go) 的头注释里。

```
包头 128 字节：magic "RTERRAIN"、格式版本 2、BaseRevision、ChunksX / ChunksY、
              每块采样数 64、采样间隔 100、高度步长 10、HeightBase、WaterLevel（全局水位）、codec 1、
              索引偏移与项长、区域水位个数、metaSHA256 = SHA-256(包头前 96 字节 ‖ 索引表 ‖ 区域表)
索引表       ChunksX·ChunksY 项（行优先），每项 offset uint64、length uint32、SHA-256（块存储字节）
区域表       每项 minX、minY、maxX、maxY（块坐标，半开）、level（世界高度厘米；MinInt32 = 没有水）
块数据       每块独立压缩，按索引顺序排列
```

### 块编码

codec 1 的明文是 4096 个高度的 zigzag uvarint，后面接 4096 字节材质。存储用 raw DEFLATE（RFC 1951，无 zlib 头，BestCompression）。

高度存的是与预测值之差。预测值是平面预测：左邻 + 下邻 − 左下邻。第一行只用左邻，行首只用下邻，第一个点预测为 0。

同一批 8 个程序化地形块（含 ±20cm 逐点抖动）上，几种编码每块的平均字节：

| 编码 | 字节 / 块 |
| --- | ---: |
| 原始小端 + DEFLATE | 6554 |
| 只用左邻差分 + DEFLATE best | 4078 |
| 只用下邻差分 + DEFLATE best | 4010 |
| 平面预测 + DEFLATE best（采用） | 2733 |
| 平面预测 + DEFLATE default | 2817 |

编码只影响包大小和读块耗时，不影响查询结果。

## 装块与查询

**地形视图** `View` 是一张地图在本进程里已经装入的块。每个块坐标至多一份数据：从包里读出的**原始块**，或者上层给的**覆盖块**，也就是被玩家改过的块。覆盖块优先。

| 入口 | 行为 |
| --- | --- |
| `NewView(pack)` | 建空视图。`pack` 要比视图活得久 |
| `LoadBase(key)` | 从包读原始块装入。这块已经装着时什么都不做，不会用原始块盖掉覆盖块 |
| `SetOverlay(key, Overlay{BaseRevision, Version, Heights, Materials})` | 装入或更新覆盖块，替换原始块或更旧的覆盖块。入参会被复制。版本相同则替换 |
| `Unload(key)` | 卸下一块 |
| `Version(key)`、`Chunk(key)`、`Len()` | 查装载状态与版本，0 是原始块。`Chunk` 返回副本 |
| `Height`、`Material`、`IsWater`、`WaterDepth`、`Probe` | 查询，见[查询算法](#查询算法) |
| `WaterLevelOf(key)` | 块的水位线，O(1) |
| `Meta()` | 地图参数的副本，改它不影响查询。有区域水位时每次调用分配一份区域表，循环里先取一次。自己持有 `Meta` 又要向外给时用 `Meta.Clone()` |

`SetOverlay` 拒绝这些输入：地图外（`ErrOutOfMap`）、形状不对或 `Version < 1`（`ErrInvalidChunk`）、`BaseRevision` 与包头不同（`ErrBaseRevision`）、比已装的覆盖块旧（`ErrStaleOverlay`）。

视图不会自动淘汰块。装哪些、卸哪些由你按格或视野决定。

并发规则：

- 查询不取锁，只做原子读和内存计算。任意 goroutine 可以并发调用，也可以在 Nest short 池里调用。
- 写入口只有 `LoadBase`、`SetOverlay`、`Unload`，由一把互斥锁串行，各自原子地换掉一个槽位。
- 块数据装入后不可变。一次查询对每个用到的块只读一次槽位，所以同一块内不会混用两个版本。`Probe` 的高度与材质出自本块的同一版本。
- 跨块的查询各块分别取读到时的版本。一次改多块的编辑由上层逐块 `SetOverlay`，在视图里不是原子的。
- 同一块的装、卸次序由上层保证，例如格进程按块串行处理。视图只保证每次调用本身原子。
- `LoadBase` 做文件 I/O，不要在 short 池里调用。

块表是按块序号排开的原子指针数组。10km × 10km 的地图约 200KB，地图上限时 8MB。

## 查询算法

查询全部是整数运算。客户端要按同一公式算，结果逐位相同。

记 S = `SampleSpacing` = 100，gx = x / S，fx = x % S，y 同理。四个采样点的原始值是 h00 = (gx, gy)、h10 = (gx+1, gy)、h01 = (gx, gy+1)、h11 = (gx+1, gy+1)：

```
num    = (h00·(S−fx) + h10·fx)·(S−fy) + (h01·(S−fx) + h11·fx)·fy        // 0 ≤ num ≤ 65535·S²，用 64 位整数
Height = HeightBase + (num·HeightStep + S²/2) / S²                        // 整数除法，四舍五入到厘米
```

邻点的取法：

- 权重为 0 的邻点不读。fx = 0 时不取 gx+1 列，fy = 0 时不取 gy+1 行。采样点正上方的位置只需要本块。
- gx+1 越出地图右边界时用 gx 列，上边界同理。地图边上的查询不需要地图外的数据。
- 其余情况下邻点可能在右、上、右上邻块。邻块没装入时返回 `ErrNotLoaded`，错误里带块坐标。
- 地图外返回 `ErrOutOfMap`。

`Material(x, y)` 是采样点 (gx, gy) 的材质，也就是所在 1m 格的左下角，总在本块。

### 水

每一块恰好有一条水位线，`Meta.WaterLevelOf(块)`。块在某片**区域水位**（`Meta.WaterRegions`）里时取区域的 `Level`，否则取全局 `WaterLevel`。区域按块对齐，互不重叠，至多 1024 片（`MaxWaterRegions`）。`Level` 为 `math.MinInt32` 表示这片区域没有水。

| 查询 | 结果 |
| --- | --- |
| `IsWater(x, y)` | `Height(x, y)` 小于包含 (x, y) 的块的水位线。等于不算水 |
| `WaterDepth(x, y)` | 水位线 − 地面。是水时为正，否则为 0 |
| `Probe(x, y)` | `Ground{Height, Material, Water, WaterLevel}`，`Ground.Depth()` 是水深 |

水深是 int64，客户端用 `long`。水位线与地面高度都是 int32，但两者之差可以超出 int32，最大 2³² − 1。

是不是水不单独存。挖到水位线以下就是水，填到水位线及以上就是陆地，不需要跨块计算，客户端按同一规则算。

## 用笔刷改地形

`Brush` 描述一次编辑。计算只用整数，同一输入在任何平台得到同一输出，客户端可以同算做预测。

| 字段 | 含义 |
| --- | --- |
| `Op` | `BrushRaise` 抬高、`BrushLower` 降低、`BrushFlatten` 整平、`BrushPaint` 改材质 |
| `X`、`Y` | 中心，世界坐标，必须在地图内 |
| `Radius` | 半径，厘米，范围 `[1, MaxBrushRadius]`。`MaxBrushRadius` 是 16384，约 164m |
| `Falloff` | 衰减曲线：`FalloffConstant`、`FalloffLinear`、`FalloffSmooth`。改材质不看它 |
| `Strength` | 抬高、降低在中心处的高度原始值增量，大于 0 |
| `Target` | 整平的目标高度原始值，必须在 `[Bedrock, Ceiling]` 内 |
| `Material` | 改材质写入的材质编号 |

`Limits{Bedrock, Ceiling}` 是编辑后的高度原始值范围，`FullRange` 是不限制。

| 方法 | 作用 |
| --- | --- |
| `Validate(meta, limits)` | 只检查笔刷本身的参数 |
| `Chunks(meta)` | 覆盖到的块，按 (Y, X) 排序。一次编辑要锁的就是这些块 |
| `Apply(meta, limits, chunks)` | 在覆盖到的每块编辑前的数据上计算，返回每块改了值的点。不改入参 |
| `Footprint(meta)` | 每块被覆盖的采样点数，只看几何，不读块数据 |
| `View.BrushChanges(b, limits)` | 把笔刷用在视图当前数据上会改变值的高度点数与材质点数。只读，可并发 |

玩家能用的半径、频率、配额、权限、建筑占位这些游戏规则不在 `Validate` 里，由上层在调用前检查。game-demo 的玩家半径上限是 1600。

### 算法

覆盖的点是与中心的距离平方 `d² ≤ R²` 的采样点 `(gx·100, gy·100)`。每个采样点只属于一块，共享边归右、上的块。

权重 `w` 的范围是 `[0, 65536]`（`WeightScale`）：

| 衰减 | 权重 |
| --- | --- |
| `FalloffConstant` | `d ≤ R` 时为 65536 |
| `FalloffLinear` | `d = ISqrt(d²)`，向下取整的整数平方根。`d < R` 时 `w = ⌊65536·(R − d)/R⌋` |
| `FalloffSmooth` | `d² < R²` 时 `t = ⌊65536·(R² − d²)/R²⌋`，`w = ⌊t²/65536⌋` |

其余情况权重为 0。记 `cur` 为编辑前的高度：

| 操作 | 新值 |
| --- | --- |
| 抬高 | `δ = ⌊(Strength·w + 32768)/65536⌋`，新高度 `max(cur, min(cur + δ, Ceiling))` |
| 降低 | `δ` 同上，新高度 `min(cur, max(cur − δ, Bedrock))` |
| 整平 | `diff = Target − cur`，`step = sign(diff)·⌊(\|diff\|·w + 32768)/65536⌋`，新高度 `cur + step` |
| 改材质 | 覆盖的点材质改成 `Material`，不看衰减，不动高度 |

抬高和降低不会把已经在限外的点再往外推。整平不会越过 `Target`。常数衰减的整平把整片压到 `Target`，同一笔做两次，第二次没有变化。

### 结果与点数

`Apply` 返回 `[]ChunkChange`，每块一项，没有变化的块不出现。`ChunkChange.Points` 是 `PointChange{Index, Height, Material}`，按下标升序，只含值真的变了的点。`ChunkChange.HeightChanges(before)` 是这块改了高度的点数，上层可以按它决定逐点写还是整字段写。

`View.BrushChanges` 的口径与 `Apply` 相同：每个采样点只算一次，高度、材质各自计数，一个点两者都变算 2。覆盖到没装的块时返回 `ErrNotLoaded`。结果是读到时的快照，适合在事务之前估算改动量，例如每玩家的改动点数配额。

一次笔刷只改一个字段，所以 `Footprint` 是这块改动点数的上限。没装这些块的进程可以按它预扣配额，例如分区场景里转发编辑的进程。

## 行走与寻路

`Walker` 把行走规则用在一个视图上。移动和寻路共用一套判定，全是整数，只读视图，不取锁，可以在 Nest short 池里调用。

| 字段 | 含义 |
| --- | --- |
| `View` | 地形视图 |
| `Rules` | 行走规则，见下表 |
| `Bounds` | 非空时只在其中走。空表示整张地图 |
| `Occupied` | 占位钩子，例如建筑。返回 true 的采样点不可进入。只能读内存，不能阻塞 |

行走规则 `WalkRules` 和缺省值 `DefaultWalkRules`：

| 字段 | 缺省 | 含义 |
| --- | ---: | --- |
| `MaxSlope` | 1000 | 可走坡度的上限，千分比。1000 是 45° |
| `MaxStep` | 50 | 台阶上限，厘米。比坡度上限陡但高差不超过它的一步仍可走 |
| `MaxDrop` | 300 | 比坡度上限陡的下行允许的最大落差，厘米 |
| `WadeDepth` | 50 | 涉水深度，厘米。更深的是游泳节点 |
| `SwimSpeed` | 600 | 游泳速度相对行走速度的千分比。0 表示不能游泳 |
| `UphillCost` | 2000 | 寻路的上坡代价。2000 表示爬 1 米折合多走 2 米平路 |
| `DownhillCost` | 0 | 寻路的下坡代价 |
| `SearchWeight` | 1500 | 寻路估价的放大倍数，千分比。0 或 1000 是最优路线 |

零值不是可用的规则，用 `WalkRules.Validate` 检查。判定只看高度差，与 `HeightBase` 的正负无关。

### 节点与一步的判定

**节点**是 1m 采样点 `(gx, gy)`。世界坐标属于最近的采样点，`Walker.Cell` 四舍五入得到它。节点的地面高度就是采样点高度，只读本块，没有插值。

普通节点的站立高度是地面。水深超过 `WadeDepth` 的是**游泳节点**，站立高度取水面，速度是 `SwimSpeed`。水深用节点所属块的水位线算，与 `View.WaterDepth` 同一来源。`SwimSpeed` 为 0 时深水不可进入，已经站在里面的可以走出来。

相邻一步 `a → b` 按八邻域判定。`run` 是水平距离，正交 100 厘米，对角 141 厘米。`dh` 是站立高度差：

- 上行：`dh·1000 ≤ MaxSlope·run`，或者 `dh ≤ MaxStep`。
- 下行：`|dh|·1000 ≤ MaxSlope·run`，或者 `|dh| ≤ max(MaxStep, MaxDrop)`。
- 对角：两条正交拐角路线也都要走得通，不切角。

这些节点不可进入：地图外、`Bounds` 外、块没装入、`Occupied` 为真。

### 方法

| 方法 | 作用 |
| --- | --- |
| `Cell(p)` | `p` 所属的节点。在地图和 `Bounds` 里时夹到可用节点范围 |
| `Step(from, to)` | 能否从节点 `from` 走进节点 `to`，以及在 `to` 里的速度千分比。`from == to` 表示站着，只要求节点有定义。不分配 |
| `Standable(p)` | 能否站在这里。用于瞬移落点、出生点、寻路终点 |
| `StandZ(p)` | 站立高度。游泳节点是水面，否则是 `View.Height` 的插值高度 |
| `Swimming(p)` | `p` 所属的节点是不是游泳节点 |
| `FindPath(from, to, maxVisited)` | 寻路，返回 `Route` |

`Cell` 和 `Step` 实现了 `movement.Surface`，移动逐节点问 `Step`。服务端位置只有 X 和 Y，高度由 `StandZ` 推出，客户端同算。

### 寻路

`FindPath` 在节点图上做八方向 A*，边的规则与 `Step` 相同。

边的代价是 `(run·1000 + 上升·UphillCost + 下降·DownhillCost)·1000 / 目标节点速度‰`。估价是八方向距离 × `SearchWeight`。`SearchWeight` 为 1000 时结果最优，缺省 1500 时路线代价至多是最优的 1.5 倍。估价不含爬升，起伏地面上最优搜索要展开的节点很多：200m 的路线约 1.4 万个，放大 1.5 倍后约 700 个。

同代价按“估价小、先发现”的次序展开，同一视图状态下结果确定。搜索期间每块只读一次槽位，并发的提交不会让一次搜索读到同一块的两个版本。

`maxVisited` 是展开节点数的上限，小于等于 0 时用 `DefaultMaxVisited`，即 4096。

| 错误 | 情况 |
| --- | --- |
| `spatial.ErrPathBudgetExhausted` | 展开超过上限。可能有路 |
| `spatial.ErrNoPath` | 走不到，或者终点不可站 |
| `ErrOutOfMap` | 起点或终点在地图外或 `Bounds` 外 |
| `ErrNotLoaded` | 起点或终点的块没装入 |

`Route.Points` 依次是起点、起点所在节点、途经节点、终点所在节点、终点，相邻重复的去掉。这样每段只跨一个节点边界，移动逐节点检查时判定的正是寻路用过的相邻节点。代价是开头可能先折回起点节点的中心，不超过约 0.7m。

`Route.Chunks` 是判定读过的块与版本。`Route.Fresh(view)` 报告这些块是否仍是同一版本，改块、卸块都会让路线失效。

## 接入块实体

本包只接收改过的块的数据。实体、持久化和同步在你的工程里做，按下面的方式接：

1. DAO 与 `Chunk`、`Overlay` 一一对应：`Heights []uint16`（4096 个）、`Materials`（4096 个）、`BaseRevision`、`Version`。
2. 第一次改一块时，用 `Pack.ReadChunk(key)` 或 `View.Chunk(key)` 取原始数据作初值建实体。这两个都返回调用方独占的新切片，可以直接交给 DAO。
3. 编辑时先锁住 `Brush.Chunks(meta)` 的全部块，再用块的当前数据调 `Apply`，把每块的 `PointChange` 写进 DAO。改过的块取 DAO，没改过的取原始块。
4. 每次提交后把 DAO 的当前值 `SetOverlay` 给视图。视图会复制，不与 DAO 共享内存。版本必须单调，视图拒绝回退。
5. 格进程启动时，对本格加 Ghost 带用 `ChunksIn` 列出块。有持久记录的 `SetOverlay`，其余 `LoadBase`。`LoadBase` 有 I/O，放在 io 池、long 池或启动阶段。

本包和地形包里材质是每点 1 字节。game-demo 的 DAO 为了让材质也按下标增量同步，用 `[]uint16`，在实体组件边界换算，值域 0 到 255，越界的记录按损坏拒绝。

10km × 10km 的地图上装满一个 48 × 48 块的格，单线程约 120ms，8 路并行约 29ms，堆约 27MB。

## 在进程之间复制块

一块只归包含它的格的进程写，这个进程是**拥有者**。别的进程要看这块时放一份只读**副本**，由 `Replicator` 维护。典型用途是邻格的 Ghost 带，以及把玩家附近的块同步给本进程的客户端。

一个进程一个 `Replicator`：

| 入口 | 作用 |
| --- | --- |
| `NewReplicator(cfg)` | 校验配置并构造 |
| `AddChannel(ch, store)` | 登记副本的一路，在 `Run` 之前调 |
| `Run(ctx)` | 处理收件、推送、续期与过期，直到 `ctx` 结束。只能调一次 |
| `Want(ch, keys)` | 换掉一路想要的块，整份替换 |
| `Changed(key)` | 拥有者报告一块刚提交。只登记和叫醒，可以在 Nest 的提交后回调里调 |
| `Deliver(from, body)` | 把传输收到的一条消息交进来。队列满时丢弃并返回 false |
| `Stats()` | 累计计数的快照 |

`ReplicatorConfig`：

| 字段 | 缺省 | 含义 |
| --- | --- | --- |
| `Self` | | 本进程的 sid |
| `Meta` | | 本进程打开的地形包的包头 |
| `Send` | | 非阻塞地把一段字节发给某个 sid，返回 false 表示丢了 |
| `OwnerOf` | | 写这块的进程 sid。必须能并发调用，不阻塞 |
| `Source`、`Owns` | | 拥有者一侧：本进程的视图，以及块是否归本进程写。本进程不写任何块时 `Source` 为 nil |
| `Lots` | nil | 拥有者一侧可选的占位记录 |
| `Renew` | 1s | 订阅的重发间隔，也是补齐的上限 |
| `Lease` | 3 × `Renew` | 拥有者保留一份订阅的时间，必须长于 `Renew` |
| `Tick` | `Renew` / 10 | `Run` 检查重发与过期的粒度，至少 1ms |
| `Inbox` | 4096 | 收件队列容量，满了丢弃 |
| `MaxMessage` | 64KB | 一条块消息的大致字节上限，超过就分成几条 |
| `Now` | `time.Now` | 时钟 |
| `Applied` | nil | 一块的新状态应用到存放处之后的回调，只用于测量 |

`Replicator` 与传输无关。`Send` 只要求至多一次，消息可以丢失、重复、乱序。game-demo 用 cellworld 的扩展消息（`Node.SendExt`）。

副本的存放处实现 `ReplicaStore`：

| 方法 | 含义 |
| --- | --- |
| `Held(key)` | 本地持有的版本。0 是原始块，≥ 1 是覆盖块版本，−1 表示这块现在显示不了 |
| `Apply(key, o)` | 应用拥有者的当前状态。`o.Version == 0` 表示拥有者那里是原始块。比本地旧的版本返回 `ErrStaleOverlay` |
| `Forget(key)` | 这块不再被订阅，可以丢掉数据 |

### 订阅与推送

副本按拥有者分组，把想要的块连同本地持有的版本发给拥有者，每 `Renew` 重发一次。拥有者记下订阅，只答版本不同的块：覆盖块发整块，原始块发一个“原始块”标记。推送丢了，或者任一边重启了，至多一个 `Renew` 后对齐。本进程自己写的块不订阅。

拥有者在块提交之后调 `Changed(key)`，`Run` 的 goroutine 把这块的当前状态发给订阅了它的副本。发出之前又提交了几次时只发最新一份。每条状态都是整块，用 raw DEFLATE 压缩。半径 5m 的一次编辑约 2.9 到 3.7KB，按每块、每个订阅进程计。

副本只认比本地新的版本，所以丢中间版本没关系。一块的状态只接受 `OwnerOf(块)` 发来的，拥有者也只答自己 `Owns` 的块。

拥有者只应该推送已经持久的版本：改块事务用 strict 持久，提交后回调在 WAL 落盘之后才执行。这样同一 `BaseRevision` 内一个版本只对应一份内容。

### 订阅上限

一份订阅是一条消息，整份替换拥有者记下的那一份。一路对同一个拥有者至多订 `MaxSubscriptionChunks` 块，即 32768 块，按拥有者分别算。这是接收端的解码上限，对一个 48 × 48 块的格有 10 倍余量。重复的、地图外的、没有拥有者的、本进程自己写的块不计。

超过时 `Want` 返回 `ErrSubscriptionTooLarge`，这一次 `Want` 整份不生效，之前接受的订阅照常续期。缩小范围后再调。

### 地形换版

每条消息带发件进程地形包的 `BaseRevision`，与本进程不同的整条丢弃。版本只在同一 `BaseRevision` 内比较。

换版时拥有者把旧记录重置为 Version 0。换版前的推送带旧 `BaseRevision`，到了换版后的进程一律丢弃，不会把已经丢弃的覆盖块装回来。

### 拥有者装不进的块

拥有者自己的视图装不进某一块时，按“原始块”答复与推送。原始块坏了、持久记录装不进来都属于这种情况。副本拿到这个答复后，续期时不再要这块。副本自己装不装进视图由存放处决定。game-demo 的 Ghost 带不把它装进视图，只给客户端一个就绪标记。

### 占位记录

拥有者可以给每块附一份不透明的**占位记录**，由 `ReplicatorConfig.Lots` 给出：一个修订号加至多 1024 个 int64。game-demo 用它放块上的建筑占地，让邻格 Ghost 带的行走判定看见邻格的建筑。

存放处同时实现 `ReplicaLotStore`（`HeldLots`、`ApplyLots`）时，这一路的订阅会附上持有的占位修订号，拥有者的答复与推送带上当前记录。占位与块数据各有版本，只差占位时答复不带块数据。占位修订号只进不退，`ApplyLots` 对旧的修订号返回 `ErrStaleOverlay`。不实现它的那一路不带占位记录。

### 并发

- 订阅表和想要的块只在 `Run` 的 goroutine 上读写。
- `Want`、`Changed`、`Deliver` 不等 `Run`，任何 goroutine 可调。
- `Want` 在调用方的 goroutine 上按拥有者分组、排序、查上限，所以 `OwnerOf` 要能并发调用。
- `ReplicaStore` 的方法都在 `Run` 的 goroutine 上调用，解压和读包在这里做。

### 计数

`Stats()` 返回 `ReplicaStats`。排查时常看这几项：

| 计数 | 含义 |
| --- | --- |
| `Stale`、`LotsStale` | 比本地旧或相同而忽略的块状态、占位记录 |
| `BaseRevisionDrops` | 对方的地形包版本与本进程不同而丢弃 |
| `WrongOwner` | 发件的不是这块的拥有者 |
| `Unloaded` | 拥有者自己这块没装入，按原始块答 |
| `Ahead` | 副本持有的版本比拥有者的新 |
| `WantsRejected` | `Want` 因超过订阅上限被整份拒绝的次数 |
| `InboxDrops`、`SendDrops` | 收件队列满，发送被拒 |

## 错误

| 错误 | 含义 |
| --- | --- |
| `ErrOutOfMap` | 坐标或块不在地图范围内 |
| `ErrInvalidChunk` | 块数据形状不对，或覆盖块的 `Version` 小于 1 |
| `ErrInvalidMeta` | 地图参数不合法 |
| `ErrBadPack` | 包头或索引表坏了，整个包不可用 |
| `ErrPackVersion` | 包的格式版本或几何常量与本程序不一致 |
| `ErrCorruptChunk` | 单块数据损坏，只影响这一块 |
| `ErrNotLoaded` | 查询需要的块不在视图里 |
| `ErrStaleOverlay` | 覆盖块的版本比已有的旧，或占位记录的修订号不比已有的新 |
| `ErrBaseRevision` | 覆盖块基于另一版原始地形 |
| `ErrInvalidBrush` | 笔刷参数不合法 |
| `ErrWalkRules` | 行走规则的参数不合法 |
| `ErrReplicatorConfig` | `ReplicatorConfig` 不合法 |
| `ErrSubscriptionTooLarge` | `Want` 里归同一个拥有者的块超过上限 |

## 客户端对照数据

客户端要逐位复现查询和笔刷。仓库里有三个对照文件，客户端实现读它们逐项核对：

| 文件 | 内容 |
| --- | --- |
| [terrain-golden.pack](../../client/spec/terrain-golden.pack) | 3 × 2 块的地形包：程序化地形，加一块 0 / 65535 棋盘格与斜坡的边界情形块。有两片区域水位：块 (1,1) 高出全局 3m，块 (0,1) 没有水 |
| [terrain-queries.json](../../client/spec/terrain-queries.json) | 包与每块解码后的 SHA-256，以及 246 个位置的期望高度、材质、水、所在块的水位线。位置覆盖块边界、四块交点、地图边缘、地图外 |
| [terrain-brush.json](../../client/spec/terrain-brush.json) | `ISqrt` 表、三种衰减的权重表，以及 17 个笔刷在 `terrain-golden.pack` 原始块上的结果 |

`terrain-brush.json` 的 17 个笔刷覆盖四种操作 × 三种衰减、块边界、四块交点、夹到基岩与上限、整平幂等、地图边缘。每例给出覆盖的块、每块改了的点数与 SHA-256。SHA-256 的输入是逐点 `index u16 LE, height u16 LE, material u8`，按下标升序。点数不超过 40 时列出全部点。

客户端先读包，逐块核对，全部装入后逐点核对。C# 实现在 `client/dotnet/Roost.Client/Terrain/`，用法见 [client](../../client/README.md)。

改了格式或算法后重新生成：

```sh
go test ./gameplay/terrain -run TestClientTerrainGolden -update
go test ./gameplay/terrain -run TestClientBrushGolden -update
```

第二条只重写 `terrain-brush.json`，不重写包。`TestClientTerrainGolden` 不要求提交的包与重新压缩的结果逐字节相同，只要求它能解出同样的数据，所以 Go 版本升级不会让它失败。

## 测试

```sh
go test ./gameplay/terrain
```

规模测量和副本测量要用环境变量打开：

```sh
ROOST_TERRAIN_SCALE=1 GOWORK=off go test -count=1 -timeout 0 -run TestScale10k -v ./gameplay/terrain
ROOST_TERRAIN_REPLICA_PERF=1 go test -run TestReplicaMeasure -v ./gameplay/terrain
```

`ROOST_TERRAIN_SCALE=1` 也会打开块编码对比 `TestScaleCodecChoice`。经真实 cellworld Node 的副本用例在 `gameplay/cellworld/ext_test.go`。

## 限制

- 只有 2.5D 高度场。洞穴、隧道、悬空做不了。
- 水位线每块一条。没有按连通区域算的盆地水位，也没有灌水与流体。
- 区域边界两侧水位不同时，水面在块边上有台阶。把区域边界放在高于两侧水位的岸上。
- 行走按 1m 节点判定。一个采样间距内的陡崖与 1m 宽的坡判定相同。没有角色体积，没有跳跃与攀爬。
- 路线不缓存，不平滑，拐点在节点上。`Route.Fresh` 只判断路线读过的块有没有变，不判断有没有出现更短的路。占位钩子的变化不在块版本里，要由上层另行让路线失效。
- 一次改多块的编辑在视图里不是原子的。跨块边界的查询可能短暂读到一块新、一块旧。
- 地形包要整份放在本地文件里。没有从对象存储按范围读的实现。
- 地形包格式版本 1 的包会按 `ErrPackVersion` 拒绝。用现在的写包函数重新生成。
- 原始地形换版后，基于旧 `BaseRevision` 的覆盖块会被 `ErrBaseRevision` 拒绝。旧编辑怎么处理由上层决定。game-demo 的做法是丢弃：启动时把本格基于旧版本的记录经正式事务重置为 Version 0，改用原始块。
- 各进程的地形包版本不同时，两边之间不复制块。换版要整组进程换包重启。
- 一路副本对同一个拥有者至多订 32768 块，没有分片订阅。超过时缩小视野或 Ghost 带。
- 拥有者的数据倒退时，例如从备份恢复数据库，副本持有的更新版本不会被拉回，计数 `Ahead` 会增长。这时要重启副本进程。
- 副本消息带格式版本，当前是 2。版本不同的消息按坏消息丢弃，升级要先停掉旧进程。
- 文中的包大小、读块和装块耗时来自程序化地形，读块时文件在页缓存里。真实高度图的压缩率、冷盘读的耗时，以及 Linux 和其他 CPU 上的数字要自己量。
- 客户端实现只有 C#。C++ 客户端没有地形实现。
