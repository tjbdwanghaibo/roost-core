# navasset：Go 查询静态烘焙地面

`Load(io.Reader)` 完整校验 `roost.navmesh` v1 JSON 后返回只读 `*Mesh`。失败只返回错误，不返回部分地图。`Mesh.Info()` 返回值快照。`Mesh.Route(start, goal Vec3, verticalTolerance float64)` 按世界坐标（米、Y 向上）查询；可以在多个 goroutine 上共享同一个 `Mesh`，每次成功返回的切片均归调用方所有。包只依赖 Go 标准库。

### 输入边界

- 必须恰好一个 JSON 根对象。字段名区分大小写，必填、不重复，不接受未知字段、尾随值、`null` 代数值/数组或非有限数。无门户的地图也应写 `"portals":[]`。
- 顶层为 `format:"roost.navmesh"`、`version:1`、`units:"m"`、`up:"Y"`、`agentTypeId`（有符号 int32）、`unityVersion`（非空、最多 128 字节）、`agentRadius`、`agentHeight`（均为 `(0,1000]` 米），以及 `areas`、`polygons`、`portals`。
- 文件至多 64 MiB（包括尾随空白），最多 200,000 个面、600,000 条**有向**门、总计 1,000,000 个顶点。面积类型 `areas:[{id,cost}]`：ID 唯一且在 0–31，代价在 `[0.000001,1000000]`。坐标分量绝对值不超过 100,000 米。
- `polygons:[{id,area,vertices:[{x,y,z},…]}]` 至少一个面。ID 是唯一非负 int32，不要求连续；area 必须存在。每面 3–32 个按边界顺序排列的顶点，顺逆时针皆可。XZ 投影须凸、非退化且不自交。不重复闭合顶点；顶点间距、顶点均值到每条支撑边的内侧距离都须大于 0.00001 米。允许同向的共线分段边。
- `portals:[{from,to,left:{x,y,z},right:{x,y,z}}]` **只认导出的有向邻接**；双向门写两条。不得自环、引用未知面或重复同一 `(from,to)`。邻近、重叠、共顶点甚至共整条边都不会生成隐式连接。跨同一对面的多个独立开口不在 v1 范围内。

### 什么样的门可以通过校验？

门的两个端点都必须落在**源面的同一条有限边**，也必须落在**目标面的同一条有限边**，按 XZ 点到线段距离各允许 2 mm 的舍入误差。门 XZ 长度须大于 4 mm。两侧边的内法线须基本相反（单位向量点积 ≤ −0.999），两侧内部不能在门的同侧。可以是长边的一部分；同一长边分段通往多个不同邻居是合法的。不把多条折边或多个窗口臆合为一扇门。

在**两个端点分别**沿双方的边线性插值得到源、目标 Y。两面高度差最多 0.60 m；导出门端点的 Y 应在二者之间，上下各留 0.02 m 舍入余量。0.60 m 是本格式读取策略的保守上限，**不是**从 `agentHeight` 猜出的攀爬高度；原始邻接仍必须来自对应 agent 的实际烘焙。资产无法表达 OffMeshConnection、跳跃或超出此界的台阶时应由导出器拒绝，不用接近测试补边。落差 4 m 的上下楼板绝不能因俯视图重叠而接通。

### 路径输出如何使用？

起终点分别在原 XZ 找高度最接近且竖直偏差不超过 `verticalTolerance` 的地面，**不做水平吸附**。若两个不同高度的最近面等距，则 `errors.Is(err, ErrAmbiguous)`。数值判定的 XZ 边界余量为 `1e-9` m，Y 容差/等距余量为 `1e-7` m。同高公共边上的多个面都可充当端点候选，不会因此给中途走廊增加连接。其余错误为 `ErrOutsideMesh`（无投影）、`ErrNoPath`（均有投影但有向不可达）、`ErrInvalidQuery`（非有限值、负容差、坐标越界等）。不返回未走完的路径。

- `corridor` 是依次经过的原始面 ID；`portals[i]` 是从 `corridor[i]` 到 `corridor[i+1]` 的原生门线，保留方向与左右端点。仅同面时 `portals` 为 `[]`。
- `waypoints` 从投影后的起点起，到投影后的终点止。每次跨面都走门中点，按两侧的真实边分别插值；台阶保留出门、进门的高度，容差内的水平错缝也只在门处过渡。**跨门的这一小段是烘焙邻接允许的过渡，不是角色跳跃轨迹或连续地形高度。**
- 面内在 XZ 走直段；凸性保证不离开面。平面按平面高程；非共面凸多边形用所有顶点的算术均值作扇心，与每条边组成三角形，分片线性地定义 Y，并在折面穿越扇线处插入 waypoint。v1 没有 Unity detail mesh，非共面处这是**本资产定义的插值**，不是逐点重现 Unity 的高度采样。
- A* 离散边权 = 源中心到出门点的三维距离 × 源区域 cost + 门缝/台阶距离 × 两侧平均 cost + 入门点到目标面中心的三维距离 × 目标区域 cost。启发式用至终点的 XZ 直距 × 全图最小 cost；实际行走不绕行面中心。已在同一个凸面上的两端直接走该面。此结果是**合法走廊与门中点路线，不是漏斗、几何最短路或 Unity 寻路器逐点等价结果**。

载入时建立静态三维 BVH（包围盒层次索引）、有向邻接及弱连通岛。查询时只为命中的候选、A* 触及的结点和结果分配空间，既不复制全图，也不建立每步全图阻塞表；无向都不连通的岛可立即拒绝。极端情况下包围盒大量重叠或 A* 需展开整个岛，**没有实时帧预算保证**。半径/高度是烘焙元数据，本包不重新做碰撞、动态阻挡、运行时重烘或房间循环接入。

### 可取消的查询

`Mesh.RouteContext(ctx, start, goal, verticalTolerance)` 与 `Route` 结果相同，`Route` 就是用 `context.Background()` 调它。投影、A* 搜索和路径还原中途检查 `ctx`，取消或超时时返回的错误包着 `ctx.Err()`（用 `errors.Is(err, context.Canceled)` 等判断），不带路径；`ctx` 为 nil 返回 `ErrInvalidQuery`。工作池里的寻路（如 navmanager 的 `TryRoute`）走这个入口。

### 绘制用的导出

`Mesh.Atlas()` 返回 `AtlasSurface{Faces, Edges}`，供调试视图或客户端画出地图，**不是**寻路或碰撞查询。

- `Faces[i]` 是一个面的顶点坐标平铺成 `[x0,y0,z0, x1,y1,z1, …]`，保持原始边界顺序和每个顶点的高度。
- `Edges[j]` 是 `[ax,ay,az, bx,by,bz]` 一段线，表示**从该面出发走不过去**的边界：没有出门的边整条画出，有门的边只画门以外的部分。门是有向的，别的面有门进来不会打开这一侧。
- 不焊接重合边，也不在靠近的瓦片之间补连接。返回的切片归调用方所有，修改它们不影响 `Mesh`。nil `*Mesh` 返回两个空切片。

### 每 tick 的本地地表判定

`Mesh.WalkPoint(p Vec3, heightTolerance float64) bool` 校验物理脚点；`Mesh.WalkSegment(from, to Vec3, heightTolerance float64) bool` 校验整条 XZ 直线的连续可通行性。两者都用 BVH 在**原 XZ** 按最近脚高选层；负容差、非有限输入、越界、投影失败和高度歧义均返回 `false`。同高候选必须在该点有真实门相接；取其中最小面 ID 为确定归属，避免停在断边或单向门上、下一 tick 再起步就绕过方向限制。

同一个凸面直接放行；跨面只能沿该线与**有向、有限门段**的实际交点按前进顺序通过。分片边界有舍入错位时，只可在两面真实 XZ 交集且在该门沿边宽度内的位置换面。不采样、不调用 `Route`，也不使用读取器的 2 mm 门匹配余量填补实缝。共享顶点允许连续通过多个同位置门，沿边走时使用门在线上的重叠区间。端点脚高容差用于容纳地面烘焙偏差与台阶，不沿线插值物理 Y；原地不跨面、脚高差也不可超过本格式 0.60 m 台阶上限。验证的是烘焙后该 agent 的静态地表，不是动态物体碰撞查询。

`go test ./gameplay/navasset -run '^$' -bench '^BenchmarkWalk200Actors' -benchmem` 测试 16,384 个面上一次 200 条局部直段查询（一半跨面），不含加载与房间循环。一般只访问端点附近的 BVH 叶和实际线段命中的门；超长线段、高重合度候选或拥挤顶点都可能增加开销，没有固定最坏帧耗时保证。

## 命令行：navtool

`go run ./cmd/navtool …` 或先 `go build ./cmd/navtool`。不启动网络服务。坐标是世界米制、Y 向上，写成 `X,Y,Z`；`-vertical` 是起终点投影的竖直容差（米，默认 `0.5`，不能为负）。选项写在文件参数之后。

| 子命令 | 用法 | 输出（stdout，缩进 JSON） |
|---|---|---|
| `inspect` | `navtool inspect MAP.nav.json` | `Mesh.Info()`：格式、版本、agent 参数、面积类型数、面数、有向门数 |
| `route` | `navtool route MAP.nav.json -from X,Y,Z -to X,Y,Z [-vertical 0.5]` | 成功为 `{"status":"complete","corridor":…,"portals":…,"waypoints":…}`；失败只有 `{"status":…}` |
| `edit` | `navtool edit MAP.navsource.json -helper /abs/roost-navbake (-remove OBJECT_ID \| -put OBJECT.json) -from X,Y,Z -to X,Y,Z [-vertical 0.5]` | 见下 |

`route` 的失败状态：`no_path`（两端都有投影但不可达）、`outside_mesh`（没有投影）、`ambiguous_height`（等距的不同高度）。

`edit` 读一份 [`roost.navsource`](../navbake/README.md) 几何，用 `-helper` 指定的 `roost-navbake` 全量烘焙一次，交给一个 navmanager；再做一次改动（`-remove` 删除一个对象，或 `-put` 读一个对象 JSON，按其 `id` 新增或替换），在后台局部重烘并发布新版本。`-remove` 和 `-put` 必须二选一。整次运行最多一分钟。输出的键：

| 键 | 含义 |
|---|---|
| `editedObject` | 被改的对象 ID |
| `before` | 改动前版本上的这条路线：`revision`、`status`（同 `route`）、`corridorLength`（经过的面数） |
| `after` | 新发布版本上的同一路线 |
| `oldTickAfterPublish` | 新版本发布后，仍拿着旧快照查同一路线（演示旧帧不受换版影响） |
| `oldResultAcceptedByNewTick` | 旧快照上的结果能否被新一帧接受；正常应为 `false` |
| `full`、`update` | 全量与局部烘焙的统计，键名见 [navbake 的 Stats](../navbake/README.md) |

退出码（三个子命令相同）：

| 码 | 含义 |
|---|---|
| `0` | 成功；`edit` 要求 `before`、`after`、`oldTickAfterPublish` 都是 `complete` |
| `1` | 参数、文件、格式错误，非法查询，或 `edit` 的烘焙 / 发布失败；原因写在 stderr，stdout 为空 |
| `3` | 没有路线或投影。`route` 打印失败状态；`edit` 照常打印完整报告，只要其中任一路线不是 `complete` 就返回 3 |

验证：`go test -race ./gameplay/navasset`。局部查询微基准可用 `go test ./gameplay/navasset -run '^$' -bench BenchmarkLocal -benchmem` 复跑；不是 Unity 或多人房间压测。
