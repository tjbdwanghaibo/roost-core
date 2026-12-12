# unitynav：Unity 编辑器导航导出包

`com.roost.navmesh-export` 是只在 Unity 编辑器里运行的 UPM 包，要求 Unity 6000.3 或更新（`package.json` 的 `unity` 字段；验证用 6000.3.12f1）。它把场景导出成两种 JSON，交给服务器上的 Go 代码使用：

| 导出 | 格式 | Go 侧读取 | 用途 |
|---|---|---|---|
| 已烘焙的 NavMesh | `roost.navmesh` v1 | [`navasset.Load`](../../gameplay/navasset/README.md) | 静态地面寻路和每 tick 地表判定 |
| 选定的建造几何 | `roost.navsource` v1 | [`navbake.Read`](../../gameplay/navbake/README.md) | 服务器用 Recast 全量或局部重烘 |

包里没有运行时脚本，不依赖 AI Navigation 包或第三方 JSON 库。两种导出都**只写新文件**：目标已存在、是目录或所在目录不存在都直接报错；先写同目录临时文件再改名，失败不会留下半个文件。

## 安装

在 Unity 工程的 `Packages/manifest.json` 里加本地包依赖（路径换成你检出的仓库位置）：

```json
"com.roost.navmesh-export": "file:/path/to/roost-core/tools/unitynav"
```

也可以在 Package Manager 里选 “Install package from disk...”，指向本目录的 `package.json`。包依赖内置模块 `com.unity.modules.ai`、`com.unity.modules.physics`、`com.unity.modules.jsonserialize`。`verification~/` 以 `~` 结尾，Unity 不导入；里面是 Go 测试用的样例文件。

## 菜单入口

| 菜单 | 做什么 |
|---|---|
| `Tools/Roost/Export baked NavMesh...` | 选一个 agent 类型，把当前已加载、已注册的默认 NavMesh 世界导出成 `roost.navmesh`。先烘焙好且只烘焙这一个 agent 类型，并移除 OffMeshLink / NavMeshLink |
| `Tools/Roost/Export selected build geometry...` | 把当前选中的场景 GameObject（不含子物体）导出成 `roost.navsource`。窗口里选 agent 类型、几何模式（渲染网格或物理碰撞体）、固定世界包围盒，可覆盖体素与瓦片尺寸；“Copy selected GameObject IDs for batch list” 把选中物体的 GlobalObjectId 复制到剪贴板，供批处理清单使用 |

建造几何只认显式列出的物体：渲染模式读一个 MeshFilter + 一个启用、未静态合批的 MeshRenderer；碰撞体模式读一个启用的非 Trigger BoxCollider 或非凸 MeshCollider。网格须开 Read/Write。遇到 NavMeshModifier、NavMeshObstacle、NavMeshLink、Terrain、NavMeshSurface 等无法如实表达的组件直接报错，不猜测。顶点必须在包围盒向内缩一格（XZ 一个 `cellSize`、Y 一个 `cellHeight`）的范围内。

## 批处理入口

两个入口都只能在 `-batchmode` 下用 `-executeMethod` 调用，参数全部走环境变量。打开场景前若已有未保存的场景就拒绝，不保存、也不重烘场景。成功时日志里打一行 `ROOST_NAV_EXPORTED <路径>` 或 `ROOST_NAV_SOURCE_EXPORTED <路径>`。

### `Roost.Navigation.EditorTools.RoostNavBatch.ExportScene`

导出场景里已烘焙的 NavMesh（同菜单第一项）。

| 变量 | 必填 | 含义 |
|---|---|---|
| `ROOST_NAV_SCENE` | 是 | 工程内场景资产路径，`Assets/` 开头、`.unity` 结尾 |
| `ROOST_NAV_OUT` | 是 | 输出文件绝对路径，必须是新文件，所在目录须已存在 |
| `ROOST_NAV_AGENT` | 否 | agentTypeId，整数，默认 `0` |

### `Roost.Navigation.EditorTools.RoostNavSources.ExportScene`

导出清单里列出的建造几何（同菜单第二项）。

| 变量 | 必填 | 含义 |
|---|---|---|
| `ROOST_NAV_SCENE` | 是 | `Assets/` 下已保存的场景资产 |
| `ROOST_NAV_SOURCE_LIST` | 是 | 清单文件绝对路径（UTF-8 TSV，见下） |
| `ROOST_NAV_SOURCE_MODE` | 是 | `meshes`（渲染网格）或 `colliders`（物理碰撞体） |
| `ROOST_NAV_OUT` | 是 | 输出文件绝对路径，必须是新文件，所在目录须已存在 |
| `ROOST_NAV_BOUNDS_MIN`、`ROOST_NAV_BOUNDS_MAX` | 是 | 固定世界包围盒，`x,y,z`（米） |
| `ROOST_NAV_AGENT` | 否 | agentTypeId，默认 `0` |
| `ROOST_NAV_CELL_SIZE` | 否 | XZ 体素边长（米）。默认取 agent 设置里的覆盖值，否则 `agentRadius / 3` |
| `ROOST_NAV_CELL_HEIGHT` | 否 | Y 体素高（米），默认 `cellSize / 2` |
| `ROOST_NAV_TILE_SIZE` | 否 | 瓦片边长（格数）。默认取 agent 设置里的覆盖值，否则 `256` |

清单每行一个物体，列用 Tab 分隔：第 1 列是该场景内的 GlobalObjectId（用窗口里的复制按钮取得）；第 2 列可选，area `0–31`，留空用物体自身的导航 area；第 3 列可选，稳定的对象 ID，不填就用 GlobalObjectId。不递归收集子物体，也不按范围收集。

导出的 agent 尺寸来自 Unity 的 agent 设置，`agentClimb` 必须小于 `agentHeight`，坡度在 `[0, 90)` 度；32 项 area 代价取 `NavMesh.GetAreaCost`，须不小于 1。体素、瓦片、代价上限等其余约束由 Go 侧 `navbake.Read` 统一检查，超出时读入失败，见 [navbake 输入格式](../../gameplay/navbake/README.md)。

## 限制

- 导出的 NavMesh 只含地面多边形和双向门。OffMeshLink、NavMeshLink、不是 Y 轴朝上的表面、单向邻接、重叠或交叉的地面都会让导出失败，而不是被近似。
- 建造几何不是 NavMeshSurface 的回放：不带场景级 Modifier Volume、Link、Layer Mask 或 Surface 设置。
- 本目录的 C# 代码没有自动化测试；Go 侧格式与读取由 `gameplay/navasset`、`gameplay/navbake` 的测试和 `verification~/samples` 样例覆盖。
