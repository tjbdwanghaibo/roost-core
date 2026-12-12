# navbake：服务器端分块导航重烘

`navbake` 把一份三角形几何（`roost.navsource` v1）交给独立的 Recast 子进程 `roost-navbake`，得到可查询的 [`navasset.Mesh`](../navasset/README.md)。几何改动后只重烘受影响的瓦片，其余瓦片原样复用。Go 进程不链接 C/C++，可以 `CGO_ENABLED=0` 构建。

本包只产出完整候选，不负责发布。要按帧固定快照、在后台重烘并用 CAS 换版，用 [navmanager](../navmanager/README.md)。

## Go API

```go
src, err := navbake.Read(r)                       // 读入并校验 roost.navsource v1
b := navbake.Backend{Executable: "/abs/path/roost-navbake"}
state, err := b.Full(ctx, src)                    // 全部瓦片烘焙一次
change, err := src.Change("wall-7", nil)          // 删除对象；传 &obj 则新增或替换
next, err := b.Update(ctx, state, change)         // 只重烘脏瓦片
mesh := next.Mesh()                               // 交给寻路的只读图
```

| 名字 | 说明 |
|---|---|
| `Read(io.Reader) (*Source, error)` | 读入整份几何并校验（规则见下）。`Source` 不可变 |
| `Source.IDs()` / `Source.Object(id)` | 排好序的对象 ID；对象的深拷贝，可改后用于 `Change` |
| `Source.Change(id, after *Object) (Change, error)` | 准备一次改动。`after == nil` 删除（对象必须存在）；否则 `after.ID` 必须等于 `id`，存在则替换、不存在则新增，`after` 按同样规则校验 |
| `Backend{Executable}` | `roost-navbake` 的**绝对路径**，直接执行，不经 shell |
| `Backend.Full(ctx, src) (*State, error)` | 全量烘焙 |
| `Backend.Update(ctx, base, changes...) (*State, error)` | 在 `base` 上应用一组改动并局部重烘 |
| `State.Mesh()` / `State.Source()` / `State.Stats()` / `State.View()` | 图、几何、本次统计、只读值头；底层数据共享且不可变 |
| `State.IsSuccessorOf(base) bool` | 候选是否由 `base` 直接 `Update` 而来 |
| `ErrSourceConflict` | 改动准备时看到的对象与 `base` 里的不一致 |

### Change 与 Update 的契约

- `Change` 记下准备时该对象的内容摘要。`Update` 时 `base` 里的对象必须仍是这一版（删除和替换要求对象仍在且未变，新增要求对象仍不存在），否则返回 `ErrSourceConflict`，不会套用到别人改过的几何上。
- 一次 `Update` 可带多个改动，ID 不能重复；所有改动必须来自同样的烘焙设置。替换成完全相同的内容会被跳过；全部跳过时返回错误，不产生新状态。
- 脏瓦片 = 每个改动的旧、新对象包围盒，向外扩 `(ceil(agentRadius/cellSize)+4) × cellSize` 后覆盖到的瓦片。其余瓦片的字节原样交给子进程，子进程若改了它们，整个候选作废。
- `base` 必须由同一个 `Executable` 路径产出，否则拒绝。换二进制或换设置要重新 `Full`。
- 成功的候选记住父状态，配合 `IsSuccessorOf` 防止把旧候选提交到别的版本上。

### Stats

`State.Stats()` 的 JSON 键：`tiles`、`dirtyTiles`、`reusedTiles`、`sourceTriangles`、`wallMs`（整次调用耗时），以及子进程的 `helperUserMs`、`helperSystemMs`、`helperWallMs`、`helperPeakRssBytes`（为 0 时省略；峰值内存只在 Linux、macOS 上统计，是子进程自己的峰值）。

## 子进程边界

每次 `Full` / `Update` 启动一个 `roost-navbake` 进程：stdin 写一个 `RNB1` 请求，stdout 读回一个 `RNO1` 结果。字节布局见 [tools/navrecast](../../tools/navrecast/README.md)。Go 侧的约束：

- `Executable` 必须是绝对路径，`ctx` 不能为 nil。`ctx` 取消或超时会杀掉子进程并返回 `ctx.Err()`。
- stdout 上限为瓦片 64 MiB + 图 64 MiB（另加少量头部），stderr 只保留 8 KiB，超出即失败。非零退出时错误里带 stderr 内容。
- 返回的图先套用本份几何的 32 项 area 代价，再交给 `navasset.Load` 完整校验；agent 类型、半径、高度必须和请求一致。任何一步失败都丢弃整个候选。
- 瓦片缓存只保存在内存的 `State` 里，不从磁盘、网络或用户读入。

## `roost.navsource` v1 输入格式

UTF-8 JSON，恰好一个对象，不接受未知字段和尾随内容；整个文件至多 32 MiB。坐标和体素、agent 尺寸先截成 float32 再校验。Unity 编辑器导出见 [tools/unitynav](../../tools/unitynav/README.md)。

| 字段 | 类型 | 约束 |
|---|---|---|
| `format` | 字符串 | `"roost.navsource"` |
| `version` | 整数 | `1` |
| `agentTypeId` | 整数 | int32 范围内 |
| `boundsMin`、`boundsMax` | `{x,y,z}`（米，Y 向上） | 有限，各分量绝对值 ≤ 100,000；每个轴上 max > min。整个版本序列使用同一包围盒 |
| `cellSize` | 数（米） | `[0.01, 4]` |
| `cellHeight` | 数（米） | `[0.005, 4]` |
| `tileSize` | 整数（格） | `[16, 256]` |
| `agentRadius` | 数（米） | > 0，且 `ceil(agentRadius / cellSize)` ≤ 64 |
| `agentHeight` | 数（米） | > 0，且 `ceil(agentHeight / cellHeight)` ≤ 255 |
| `agentClimb` | 数（米） | `[0, agentHeight)`，不能等于高度 |
| `agentSlope` | 数（度） | `[0, 90)` |
| `areaCosts` | 数组，可省略 | 省略时全为 1；给出时恰好 32 项，每项 `[1, 1000000]`，下标即 area ID |
| `objects` | 数组 | 1 – 16,384 个对象 |

另有整体约束：`ceil((boundsMax.y - boundsMin.y) / cellHeight)` ≤ 8190；瓦片数 `ceil(宽X / (tileSize × cellSize)) × ceil(宽Z / (tileSize × cellSize))` ≤ 4096；所有对象合计不超过 250,000 个三角形。

每个对象：

| 字段 | 约束 |
|---|---|
| `id` | 非空白，至多 256 字节，在文件内唯一 |
| `area` | `0–31`。`1` 是不可行走（同位置盖住普通地面），`0` 是普通地面 |
| `vertices` | `[{x,y,z},…]`，3 – 750,000 个；每个顶点有限且落在包围盒内（含边界） |
| `indices` | 非空、长度是 3 的倍数，至多 250,000 个三角形；每项是 `vertices` 的有效下标 |

三角形按右手叉积定朝向，Y 分量为正、坡度不超过 `agentSlope` 的才可能成为地面；过陡或朝下的面仍作为实体障碍参与体素化。零面积三角形在 Go 侧读入时不检查，由 helper 拒绝（`Full` / `Update` 失败）。

## 构建 helper

`roost-navbake` 的源码、CMake 构建和协议自测在 [tools/navrecast](../../tools/navrecast/README.md)。构建不联网，产物放在仓库外的工作目录，以绝对路径交给 `Backend.Executable`。

## 测试

```sh
# 默认测试：不需要 helper，覆盖读入校验、改动冲突、脏瓦片范围、相对路径和已取消的 ctx
go test -count=1 ./gameplay/navbake

# 真实 Recast：先构建 helper，再用 navintegration 标签
ROOST_NAVBAKE=/absolute/path/to/roost-navbake go test -race -count=1 -tags=navintegration ./gameplay/navbake ./gameplay/navmanager
```

`navintegration` 测试用 `tools/unitynav/verification~/samples/rebake-geometry.navsource.json` 做全量烘焙、两个并发局部重烘和 CAS 冲突。没设 `ROOST_NAVBAKE` 时测试直接失败，不会跳过。

命令行工具 `navtool edit` 用同一套 API 在一份几何上做一次删除或替换并打印前后路线，用法见 [navasset README 的 navtool 一节](../navasset/README.md)。
