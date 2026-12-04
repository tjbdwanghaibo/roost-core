# 普通地图的区域层（RegionSummary）

`gameplay/regionsummary` 为普通地图提供远景/战略视图投影：当玩家拉远镜头时，按需看到远处若干区域里的公开对象详情（`Detail`）或每片区域的对象总数（`Count`）。区域层直接挂接在地图原有的 `Interest` 与 `entitysync` 管理器上，不新增独立 AOI，也不放大主视野半径。

默认关闭；当 `scene.Config.RegionSummary == nil` 时，地图不产生任何额外视图、索引或订阅。

## 快速配置与切换

以下示例基于已安装 `scene` 模块的工程（`publicLandmarkID` 为业务公开地标）：

```go
cfg := scene.DefaultConfig() // 半开世界 [0,1000) × [0,1000)
cfg.RegionSummary = &regionsummary.Config{
    View: 20, DetailView: 21, DetailProfile: scene.Public,
    Public: func(id int64) bool { return id == publicLandmarkID },
    Areas: []regionsummary.Area{
        {SubjectID: 8001, Bounds: spatial.Rect{Max: spatial.Point{X: 500, Y: 1000}}},
        {SubjectID: 8002, Bounds: spatial.Rect{Min: spatial.Point{X: 500}, Max: spatial.Point{X: 1000, Y: 1000}}},
    },
}
area, err := sceneManager.Open(2, cfg)
if err != nil { return err }

// 完成认证与地图授权后调用；observer 为玩家唯一号（非完整实体 ID）
space := area.Space()
if err := space.SetRegionMode(observer, regionsummary.Detail); err != nil { return err } // 远区个体详情
if err := space.SetRegionMode(observer, regionsummary.Count); err != nil { return err }  // 远区按块计数
return space.SetRegionMode(observer, regionsummary.Off)                                  // 关闭区域层，回归普通近景
```

`actor.Body` 沿用原有的提交后进场、移动与离场路径，`Space` 将变化自动投影到区域层。

## 配置字段与约束

`regionsummary.Config` 在开图时冻结，运行期不可修改（改区域需重新开图）；配置非法时开图直接失败，不残留视图或标记：

| 字段 | 约束与说明 |
| --- | --- |
| `View` | 计数层专用视图号，非零且本图唯一 |
| `DetailView` | 详情层专用视图号，非零、本图唯一且与 `View` 不同 |
| `DetailProfile` | 详情层下发字段档位；不可为 `default`、`self` 或组合键；对应对象 packer 须按白名单裁剪字段 |
| `Areas` | 1～64 个互不相交的图内半开矩形；空隙区域不计数 |
| `Public` | 必填过滤函数；使用确定性业务规则判断对象是否入选，禁止读取实时 DAO 或做 AOI 查询 |

每个 `Area.SubjectID`（> 0）是客户端用于定位图标的虚拟区域标记号，必须在整个 Manager（含分线）范围内全局预留，不可与任何真实实体 ID 复用。

## 模式切换、附近查询与关闭顺序

### `SetRegionMode(observer, mode)`

| 模式 | 效果 |
| --- | --- |
| `regionsummary.Off` | 卸载计数层与详情层，仅保留近景、自身、队伍等原有视野来源 |
| `regionsummary.Detail` | 挂载详情层并卸载计数层，按 `DetailProfile` 下发入选对象 |
| `regionsummary.Count` | 挂载计数层并卸载详情层，每个非空区域下发一个计数对象 |

- 业务层负责权限判定（不依赖客户端上报的 LOD 级别）。
- 观察者无主视野或目标视图已满时切换被拒绝，并保持原模式；观察者离图自动解除，重进须重新授权。
- 未配置区域层的地图调用 `Off` 返回成功，调用其他模式返回错误。

### `Space.Nearby` 排除区域层

用于附近聊天与 AI 目标筛选的 `Space.Nearby` 自动走 `OrdinarySeen`，排除**仅**由区域层引入的对象（同时被近景、自身或队伍持有的对象仍保留）。若宿主破坏所有权约定（如提前移除/重定义专用视图或提前关闭 Interest）导致投影失败关闭，自动回退至整张 Interest 的 `Seen`，避免附近查询变空。直接调用 `Interest.SeenWithoutViews` 时，调用方需自行保证查询期间视图不被移除或重定义。

### 关闭顺序

`Space.Close` 已内置正确顺序；直接通过 `regionsummary.New` 接入自有 Interest 时须遵循：

1. 先关闭区域层投影；
2. 再关闭 Interest；
3. 待 Remove 与退役完成后再复用区域标记号。

## 客户端解码与同步预算

复用现有 `entitysync` 解码器，无新增帧格式：

| 协议项 | 约定 |
| --- | --- |
| 命名空间 / 档位 / codec | `region_count` / `default` / `1` |
| payload | 标准 Protobuf `UInt64Value`（Full 与 Delta 均为绝对总数，直接覆盖） |
| Remove | 区域内最后一个入选对象离开时下发，客户端移除图标 |
| 新会话 | Full 清空旧镜像 |

摘要仅传数量，不含个体 ID、坐标或私有字段；对象在同一区域内移动不会标脏。同步预算沿用 `entitysync`，可通过 `ManagerConfig.Namespaces["region_count"]` 单独配置。

## 固定样例数据量对照

基于 `gameplay/regionsummary` 单元测试样例（1 观察者、1 近景对象、两片区域各 32 个远区公开地标、1 个非公开对象，详情载荷为单标量；统计完整 `entitysync` 帧字节，不含 TCP/TLS/Gate）：

| 远区表示 | 首屏字节 | 帧数 | 实际订阅数 |
| --- | ---: | ---: | ---: |
| 地图未配置 | 39 | 1 | 1 |
| 已配置、观察者未打开 | 39 | 1 | 1 |
| `Detail` 模式 | 2,955 | 1 | 65 |
| `Count` 模式 | 109 | 1 | 3 |

未打开时与未配置逐字节一致（零额外开销）。`Detail` 切 `Count` 的增量切换开销为 112 字节；区域内移动、非公开对象移动与满额拒绝均不产生额外帧。

## 运行测试

```sh
# 框架包测试
go test -p=2 -race -count=3 -v ./gameplay/regionsummary

# 生成工程集成测试（先 roost project new ... -template game && roost module add scenespace）
go test -p=2 -race -count=3 -run '^TestSceneSpace' ./game/modules/scene
```

测试覆盖真实 `Enter`、`QueueMove`、`Forget`、`SetRegionMode` 与解码器，包含移动提交晚于 `Forget` 到达时不复活离场对象等并发边界。

## 限制

- 入选对象信息对所有获准观察者公开，不适用于需要战争迷雾、动态阵营可见性或仅允许按阵营保密计数的玩法。
- 切换至 `Count` 仅减少区域层订阅，仍处于主 AOI 或队伍视野内的对象不受影响；多区域与多帧下发在 `entitysync` 预算控制下不保证跨帧原子可见。
- 上述字节数来自单观察者小样例，未做千人并发或 Gate 整链路容量测量。
