# roost-navbake：服务器端分块地面导航烘焙

一次进程处理一份请求。C++17 helper 把三角形体素化、用真正的 Recast 构建脏瓦片，再把新旧瓦片装入**同一张临时 Detour 网格**，导出真实有向连接。Go 主进程不链接 C/C++，可 `CGO_ENABLED=0`，不依赖 Unity Editor、渲染器或运行中的游戏服务。不是 Unity `NavMeshData` 文件读取器，也不是完整运行时 TileCache。

## 构建／验证

仓库根目录执行；`w` 取已存在的可写工作目录绝对路径。需要 CMake ≥3.16、带浮点 `std::to_chars` 的 C++17 标准库、little-endian IEEE-754 平台。全部依赖在本目录，**构建不联网**。

```sh
cmake -S tools/navrecast -B "$w/build"
cmake --build "$w/build" --target roost-navbake --parallel
# Unix 单配置生成器的可执行文件："$w/build/roost-navbake"
python3 tools/navrecast/protocol_test.py "$w/build/roost-navbake"
```

配置时找到 Python 3 也可 `(cd "$w/build" && ctest --output-on-failure)`。测试不写地图或启动服务：双层地板、接层坡道、薄立墙、低矮净空、共面禁行条、跨瓦片分段门、坏缓存、已知空瓦片、局部烘焙与全量输出逐字节相等。上游版本、提交、精简范围、校验值和许可证见 [UPSTREAM.md](UPSTREAM.md)。

## RNB1 → RNO1（内部管道，不是上传 API）

所有标量小端；坐标单位米、Y 向上。stdin 恰好一个请求、随后 EOF；成功将一个完整结果写 stdout，失败非零退出并在 stderr 说明原因。调用方发现失败、取消、截断、超限或资产未通过 `navasset.Load` 时，丢弃整个候选，不替换现有版本。

| 输入顺序 | 内容 |
|---|---|
| 帧头 | 4 个 ASCII 字节 `RNB1`；`u32 nx,nz,tileSize`；`i32 agentTypeId` |
| 12 个 f32 | `minX,minY,minZ,maxX,maxY,maxZ,cellSize,cellHeight,radius,height,climb,slopeDegrees` |
| 三角形 | `u32 count`；每项 `u32 area` + `f32 xyz` × 3；右手叉积的 Y 分量为正才可能是上表面 |
| 瓦片 | `u32 tileCount`，等于 `nx*nz`；按 `i=z*nx+x`（先 x 后 z）。每项 `i32 len`：−1 烘焙，0 复用已知空，正数紧随 `len` 个原始 Detour 字节 |

输出：4 字节 `RNO1`，`u32 tileCount`，每片 `u32 len` + `len` 字节（空片为 0）；然后 `u32 jsonLen` + 一个 UTF-8 `roost.navmesh` v1 文档。`unityVersion` 是现有资产格式的必填字段，此处填写 `Recast v1.6.0`，不代表该版本的 Unity。保留有地面的区域 ID（包括 `0`），`1` 保留给 Not Walkable，不产生可行走面。helper 给实际出现的每个区域写 `cost:1`。**自定义成本只改 JSON 的 `areas[i].cost`**：Go 依据 `areas[i].id` 查这份几何源对应的 32 项价格表，保留其余字段，交给 `navasset.Load` 再发布；不要改 tile bytes 或用区域序号猜 ID。`0` 是普通地面 ID，不是零代价。

**信任边界：**正长度 tile 只能取自服务器内存中、**同一可执行构建**对同一网格／agent／配置产生的不可变缓存。不要从用户、网络、存档、Unity 文件或任意磁盘块接收 Detour blob；更换二进制或配置必须全量重建，别仅凭路径相同就混用缓存。helper 对计数、总长、精确分段布局、瓦片位置／尺寸、顶点／邻居／detail 索引、有限值及外边界方向先做检查，再调用 `addTile`；这不是第三方 Detour 反序列化安全承诺。Detour 会写回临时 link 链表，因此只挂载**私有副本**，未修改的原始字节原封返回。Go 应保留超时、输入／输出大小和并发限制，所有权随快照一起更新。

## 几何与接缝契约

- 三角形均须在固定构建包围盒内，不允许 NaN、无穷、越界或零面积。`nx,nz` 覆盖整个 XZ（末片可不满）。三角形必须包括脏瓦片核心外 **`(ceil(radius/cellSize)+3)*cellSize`** 的栅格边框；也可传整个源，helper 会按包含边框的矩形分派。物体移动／增删时，旧、新范围都要标脏，两侧接缝都要考虑。不会根据缺失输入猜回几何。
- 按上表面法向和最大坡度标记区域；过陡、朝下的面仍栅格化为实体障碍，**不是从三角汤删除**。区域 1 在同一体素顶面覆盖普通地面；其余重叠顶面按区域 ID 优先级。然后过滤台沿和净空、按半径侵蚀，watershed 分区、轮廓简化（误差 1 体素，实墙边最长 12 体素）、每面最多 6 顶点。无低矮障碍“提升为可走”的过滤器，以免复活禁行面；无任意最小岛面积裁剪。不是体积 CSG、精细碰撞或任意旋转重力导航，完全没有可行走面的地图不能表达为 v1。
- 穿过接缝只看实际 `dtLink`。内边保留原源面顶点顺序，外边将 `bmin/bmax` 的 0–255 量化段与**已连接目标面**的真实反向有限边求交，不会因靠近、俯视重叠或共边而补连接。两端 Y 在双方真实边高之间，宽度必须 >4 mm；实际阶差 >0.60 m、重复有向窗口、歧义／超出 Detour 能证明完整性的接缝拒绝导出。配置里的 climb 可以大于 0.60 m，此限制针对 v1 门。Recast 的台阶／普通坡道是地面；不提供跳跃、梯子、off-mesh 连接或 detail 高度场。高度采用 [navasset 的粗多边形插值](../../gameplay/navasset/README.md)。
- 复用只省体素化与多边形构建；每次仍重接全图、全量序列化和验证，ID 只在本次输出有效。不承诺所有场景的固定耗时或每帧实时预算。

## 原生防护上限（上层可更严）

坐标绝对值 ≤100,000 m，`4..512` cells/tile，最多 16,384 tiles、1,000,000 输入三角形。`cellSize` 0.005–100 m，`cellHeight` 0.001–100 m，半径／高度 `(0,1000]` m、爬升 `[0,height)`、坡度 `[0,90)` 度。竖向范围 ≤8190 个体素；agent 高、爬升 ≤255 个竖向体素，半径 ≤127 个水平体素。高度／半径向上、爬升向下取整；每列最多 63 个有效叠层。

候选三角形和其覆盖瓦片的组合总计 ≤800 万；保守栅格矩形工作量每瓦片 ≤800 万、每请求 ≤2 亿；每瓦片 ≤100 万 compact spans、轮廓三角形上界 ≤10,000。32 位 Detour 引用按 `nextPow2(nx*nz)` 分配瓦片位，至少保留 10 个 salt 位，超出单瓦片面数预算即报错。Detour 单外边最多命中 4 个邻面；若达到 4 且附近还有可能的第 5 个门，或 link 池耗尽，保守拒绝而非静默截断。缓存每片 ≤8 MiB、总计 ≤64 MiB。JSON ≤64 MiB、总面 ≤200,000、顶点引用 ≤1,000,000、有向门 ≤600,000。资产不满足 [v1 几何约束](../../gameplay/navasset/README.md) 时不得发布。
