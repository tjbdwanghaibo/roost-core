# 普通地图的区域层

区域层让玩家把镜头拉远时，仍能看到远处几片区域里的公开对象：要么逐个看到公开地标，要么每片区域只看到一个数。它由 `gameplay/regionsummary` 实现，挂在普通地图已有的 Interest 和同步管理器上，不另开一套 AOI。做大地图缩放、战略视图这类功能时读这篇。

区域层默认关闭。`scene.Config.RegionSummary` 为 `nil` 时，地图不会多出任何视图、对象、索引或订阅。

## 最短用法

下面的代码假设工程已经装了 `scene` 模块，`publicLandmarkID` 是业务登记过的公开地标：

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
// 已有认证、业务准入和地图授权之后；observer 是玩家唯一号，不是完整实体 ID。
space := area.Space()
if err := space.SetRegionMode(observer, regionsummary.Detail); err != nil { return err }
// 拉远：撤区域详情来源，挂同一片区域的计数来源；不放大原来的 AOI 半径。
if err := space.SetRegionMode(observer, regionsummary.Count); err != nil { return err }
// 回详情用 Detail；关闭区域层回普通近景用 Off。
return space.SetRegionMode(observer, regionsummary.Off)
```

调用链是 `scene/service.Manager.Open → Scene → NewSpace`。`actor.Body` 通过 `movement.MapBasic` 走原有的提交后进场、移动和离场，`Space` 用同一个 Interest 和 Manager 把这些变化投影到区域层。

## 配置区域

`regionsummary.Config` 在开图时冻结，之后不能改。

| 字段 | 含义 |
| --- | --- |
| `View` | 计数层的视图号。非零，本图专用 |
| `DetailView` | 详情层的视图号。非零，本图专用，和 `View` 不同 |
| `DetailProfile` | 详情层下发的字段档位。不能是 default、self 或组合键 |
| `Areas` | 1–64 个区域。每个是图内的半开矩形，互不相交。区域之间的空隙不计数 |
| `Public` | 判断一个对象能不能进入区域层。必填。用固定的业务规则，不要查实时 DAO 或做 AOI 判断 |

每个 `Area` 有一个 `SubjectID`，它就是客户端看到的区域标记号。它必须大于 0，各区域之间不能重复，还要在整个 Manager 里预留，分线也算在内。不要拿某个入选对象的 ID 当它。客户端用同一份“标记号 → 矩形”的静态表来摆图标。

`DetailProfile` 下发什么，由每种入选对象的 packer 决定。packer 要对这个档位执行真正的字段白名单，Player 可以用 `OnSceneFields`。

配置不合法时开图失败，不会留下预留的视图或标记。

## 切换模式

`Space.SetRegionMode(observer, mode)` 选择一个观察者看到哪一层：

| 模式 | 看到的内容 |
| --- | --- |
| `regionsummary.Off` | 两层都不挂。只剩近景、自身、队伍这些原有来源 |
| `regionsummary.Detail` | 区域内每个入选对象，按 `DetailProfile` 下发 |
| `regionsummary.Count` | 同一批对象，每个非空区域一个数 |

同一片远区只能二选一：选 `Detail` 就撤掉计数，选 `Count` 就撤掉详情。近景、自身和队伍来源不受切换影响。地图没有配置区域层时，`Off` 直接返回成功，其他模式返回错误。

授权规则：

- 由业务授权决定能不能打开，不按客户端的 LOD 级别授权。
- 观察者没有主视野时拒绝。
- 目标视图已满时拒绝，观察者保持原来的模式。
- 观察者离图时自动解除。再进图要重新授权。

## 在普通查询里排除区域层

`Space.Nearby` 用于附近聊天和 AI 候选。它会排除**仅**由区域层带来的对象。一个地标如果同时被近景、自身或队伍来源持有，仍会出现在结果里。

开了区域层的地图，`Nearby` 走 `OrdinarySeen`。它和本图的模式切换、Close 串行执行：

- 宿主显式 Close 之后，返回空。
- 宿主破坏了所有权约定，投影因此失败关闭时，退回整张 Interest 的 `Seen`。附近聊天和 AI 候选不会因此整图变空。破坏约定包括提前移除专用视图、用同号重新定义专用视图、提前关闭 Interest。

如果你直接调用通用的 `Interest.SeenWithoutViews`，要自己保证查询期间被排除的视图不会被移除或同号重定义。

## 关闭地图

`Space.Close` 已经按下面的顺序关闭。如果你直接用 `regionsummary.New` 把区域层挂到自己的 Interest 上，要自己按这个顺序关：

1. 先关区域层投影。
2. 再关 Interest。
3. 等旧的 Remove 和退役完成，才能复用标记号。

## 客户端解码

客户端沿用 entitysync 的解码器。区域层没有新的帧格式，也不带 UI。

| 项 | 内容 |
| --- | --- |
| 命名空间 | `region_count` |
| 档位 | `default` |
| codec | 1 |
| payload | 标准 protobuf `UInt64Value` |
| Full / Delta | 都是绝对数，直接替换旧值 |
| Remove | 区域里最后一个对象离开时发送，客户端删掉图标 |
| 新会话 | Full 清掉旧镜像 |

摘要线上只有数量。对象 ID、位置和私有字段都不会发出去。对象在同一区域内移动不会标脏。

## 设置同步预算

区域层沿用 entitysync 的容量、快照和拆帧预算。想给它单独一份预算，配置 `ManagerConfig.Namespaces["region_count"]`。

## 数据量对比

下面是 `gameplay/regionsummary` 测试里一个固定样例的结果：1 个观察者、1 个近处对象，两片区域各有 32 个远处公开地标，另有 1 个不允许入选的对象。详情载荷是一个标量。字节数是完整的 entitysync 帧，不含 TCP、TLS 和 Gate。订阅数用 `Manager.AuditStats` 和解码器的实际镜像核对过。

| 同一远区的表示 | 首屏字节 | 帧 | 实际订阅数 |
| --- | ---: | ---: | ---: |
| 地图未配置 | 39 | 1 | 1 |
| 地图已配置、观察者未打开 | 39 | 1 | 1 |
| 专用 Detail | 2,955 | 1 | 65 |
| 专用 Count | 109 | 1 | 3 |

前两行的帧逐字节相同，说明只配置不打开没有额外开销。后两行是信息量不同的两种表示，`Count` 丢掉了个体信息，不是无损压缩。

同一个会话里，带自身、近景和队伍重叠的场景从 Detail 切到 Count 用了 112 字节。只靠详情层看到的远处个体消失，切回 Detail 后没有残留标记。区域内移动、不允许入选的对象移动、满额拒绝都不产生额外帧。

## 运行测试

框架包的测试：

```sh
go test -p=2 -race -count=3 -v ./gameplay/regionsummary
```

生成的工程里，用 `roost project new … -template game` 建工程，`roost module add scenespace` 装模块，然后运行：

```sh
go test -p=2 -race -count=3 -run '^TestSceneSpace' ./game/modules/scene
```

这组测试用真实的 `Enter`、`QueueMove`、`Forget`、`SetRegionMode` 和解码器。其中一项覆盖这种情况：移动的提交后发布晚于 `Forget` 到达时，已经离开的对象不会被重新计进区域层。这两个回调属于不同实体，彼此不保证顺序。

## 限制

- 入选对象的身份、详情和数量会对地图上所有获准的观察者公开。需要战争迷雾、动态阵营，或者只允许知道总数时，不要用区域层。
- 切换模式只省掉区域层自己的订阅。主 AOI 或其他来源仍持有的详情对象，切到 Count 也不会减少。
- 区域层不放大原有的 AOI 半径，也不替代任何对象的视图。
- 容量、快照和拆帧预算照常生效。多个区域之间、多帧之间的显示不保证原子。
- 区域配置在开图时冻结，改区域要重新开图。
- 启用区域层不影响 hosted game-demo、Cell/Ghost、地形和物理。
- 上面的数据量来自一个小的固定样例。没有做过千人负载、TCP/Gate 链路和引擎 UI 的测量，不要据此推算线上容量。
