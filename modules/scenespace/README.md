# scenespace

给普通地图加上空间和视野：地图配置、区域、交互对象，以及“谁看得见谁”的规则。适合已经有自己的会话、同步管理器和地形，只想复用场景空间这一层的工程。

```sh
roost module add scenespace
```

没有依赖。[scene](../scene/README.md) 模块依赖它，装 scene 时会把它一起装上。

装好后代码在 `game/modules/scene`（包名 `scene`），和完整 [scene](../scene/README.md) 模块共用同一个包，职责分工如下：

- **只装 `scenespace`**：只拿空间、视野、静态区域/物件和成员准入规则，可借用宿主已有的同步管理器，不引入 `Scene` 实体、Player 字段、协议、服务入口或默认地图。适合已有地图管理器与会话体系的工程。
- **直接装 [scene](../scene/README.md)**：在 `scenespace` 之上补齐 `Scene` 实体、多图与分线管理、`SceneChange`/`SceneInteract` 协议、公开字段白名单、时间域与默认 1 号图。大多数单进程多图工程直接装 `scene`。

## 在宿主里开一张图

每张图是一个 `Space`。它带一个 **Interest**，负责管理谁看得见谁。用 `NewHostedSpace` 开图时，Interest 借用宿主已有的 `entitysync.Manager`：

```go
space, err := scene.NewHostedSpace(policy.InterestConfig{
	Manager: manager, // 宿主已有的同步管理器
	AOI: policy.AOIConfig{Bounds: bounds, BlockSize: 50, EnterRadius: 90, LeaveRadius: 120},
}, playerKind, metadataView, profile)
```

| 参数 | 含义 |
| --- | --- |
| `cfg policy.InterestConfig` | 宿主原有的 AOI 参数。`Manager` 不能为空，为空时返回错误 |
| `playerKind entity.EntityKind` | 玩家的实体类型。这类实体按观察者登记，其余按被观察对象登记 |
| `metadata policy.ViewID` | 元数据关系视图号 |
| `profile entity.SyncProfile` | 元数据视图下发的可见字段 |

宿主模式沿用宿主原有的公开和私有字段划分。`Space` 不创建、启动或停止同步管理器，不接 Nest 观察者，也不负责会话和持久化。调用 `space.Close()` 只关这张图，借来的管理器继续可用。

## 登记、移动和离开

宿主按自己的顺序把 subject 注册到管理器。注册成功后，或者已经排队等旧代退役后，再交给 `Space`：

```go
err = space.EnterRegistered(id, at, policy.ObserverView{}) // id 是完整实体号
err = space.AttachMetadata(uniqueID)                        // 玩家的观察者号
err = space.QueueMove(value, newAt)
err = space.Forget(id)
```

`EnterRegistered` 只登记可见性，不会再注册 subject 或打开会话。同一个 id 可以离开后重新进入。`QueueMove` 要在实体锁内调用，移动在事务提交后生效。它返回的错误要由 handler 原样返回。地形落点和成员授权仍由宿主管理。

## 管理成员准入

成员账本放在 Scene 的事务 DAO 里。准入规则直接读写这份账本，不另存一份集合，也不创建会话。所有函数都要在 Scene 事务里、持有场景和成员的锁时调用。

| 函数 | 作用 |
| --- | --- |
| `AdmitMember(ledger MemberLedger, id int64, closed bool, capacity int, reclaim func()) Admission` | 准入一个成员。`closed` 为 true 时一律拒绝，账本里已有的成员也一样。没关时，已在账本里的成员直接返回 `Admitted`，账本不变。`capacity` 为 0 表示不限人数 |
| `DepartMember(ledger MemberLedger, id int64)` | 把成员从账本删掉 |
| `BeginClosing(ledger ClosingLedger, reclaim func()) []int64` | 先关准入，再返回剩余成员。重复调用返回的是当前还剩的成员 |
| `CloseIfEmpty(ledger ClosingLedger, reclaim func()) bool` | 账本为空时标记关闭并返回 true。不为空时返回 false，状态不变。没调过 `BeginClosing` 也可以直接用 |

`reclaim` 可以传 nil。传了的话，它在同一笔事务里执行，可以用来清掉已经不在内存里的成员（完整 scene 模块就是这样用的）。它不能因为某个玩家断线就把他释放掉，断线不等于离场。

`AdmitMember` 返回的 `Admission`：

| 值 | 含义 | 完整 scene 模块返回的错误码 |
| --- | --- | --- |
| `Admitted` | 已准入，或者本来就在 | 无 |
| `AdmissionClosed` | 调用者传了 `closed` 为 true，即图已关闭或正在关闭 | `scene_unavailable` |
| `AdmissionFull` | 满员 | `scene_full` |

账本要实现的接口：

| 接口 | 方法 |
| --- | --- |
| `MemberLedger` | `GetMembers(int64) (bool, bool)`、`MembersLen() int`、`SetMembers(int64, bool)`、`DelMembers(int64)` |
| `ClosingLedger` | `MemberLedger` 的全部方法，加上 `SetClosing(bool)`、`SetClosed(bool)`、`RangeMembers(func(int64, bool) bool)` |

Scene DAO 生成的 map 存取方法正好满足这些接口，改动会跟着 Nest 事务一起回滚。

## 按地图选 Interest 索引

开图前给 `scene.Config.AOIIndex` 赋值。用 `NewHostedSpace` 时，改的是宿主的 `policy.InterestConfig.AOI.IndexMode`。

| 常量 | 值 | 适合 |
| --- | --- | --- |
| `policy.IndexBlock` | `block` | 高密度、移动频繁的大图。零值也是它 |
| `policy.IndexCrossList` | `crosslist` | 对象不多但会移动的图 |
| `policy.IndexKDTree` | `kdtree` | 对象很少移动、查询频繁的图 |

这只是起点，没有固定的人数分界。不认识的名字会让开图失败。不同地图可以同时用不同的索引。开图后用 `space.Interest.IndexMode()` 查实际用的是哪一种。

换索引不改变可见结果。圆形视野、进入和离开的滞回、LOD、可见名额、显式覆盖块和事务提交时机，三种索引都一样。

## 用 NewSpace 开独立地图

完整 scene 模块用的是 `NewSpace`。它和宿主模式共用同一份 `Space` 实现，区别是它自己定好了公开视图，还会为怪物的 `Sense` 建一份已提交位置的索引。

```go
space, err := scene.NewSpace(manager, scene.DefaultConfig(), playerKind)
```

`NewSpace` 按 `Config` 配好 Interest：离开半径是 `Sight + BlockSize`，每个观察者最多看见 128 个对象，玩家看不见自己（本人的数据走自身同步）。

`Config` 在开图时固定：

| 字段 | 默认值 | 约束 |
| --- | --- | --- |
| `Template` | `plain` | 不能为空 |
| `Line` | `1` | 大于 0。同一 Template 的不同分线是不同的 Scene 实体 |
| `Bounds` | (0,0) 到 (1000,1000) | 要包含 `Spawn` |
| `Spawn` | (50,50) | 有 `Ground` 时不能落在阻挡上 |
| `BlockSize` | `32` | |
| `AOIIndex` | 零值，即 `block` | 见上一节 |
| `Sight` | `64` | 视野半径，也是 `Sense` 的最大半径 |
| `Capacity` | `1000` | 1 到 10000 |
| `Ground` | nil | `spatial.Terrain`，可以由 terrain 提供，要支持并发读 |
| `Surface` | nil | `movement.Surface`，`Placement` 用它检查能否站立 |
| `Regions` | 空 | 最多 64 个。ID 大于 0 且不重复，范围不能为空 |
| `Objects` | 空 | 最多 256 个。ID 大于 0 且不重复，`Radius` 在 1 到 `Sight` 之间，位置在 `Bounds` 内，`Text` 不超过 512 字节 |
| `RegionSummary` | nil | 设置后，这张图会发布粗粒度的区域人数 |

## Space 方法

| 方法 | 作用 |
| --- | --- |
| `Enter(value entity.IThreadSafeEntity, at spatial.Point) error` | 把实体注册到管理器再登记视野。玩家会同时挂上元数据视图 |
| `EnterRegistered(id int64, at spatial.Point, view policy.ObserverView) error` | 只登记视野，subject 要已经注册好 |
| `AttachMetadata(observer int64) error` | 让观察者收到这张图的元数据视图 |
| `BindMetadata(state *entity.SubjectSyncState) error` | 注册场景时间域，放进全图的关系视图。成员不用靠近某一点就能收到时停和倍速 |
| `BindRegisteredMetadata(id int64) error` | 同上，subject 已经注册好时用 |
| `QueueMove(value entity.IThreadSafeEntity, at spatial.Point) error` | 在实体锁内排队一次移动，事务提交后生效 |
| `Leave(value entity.IThreadSafeEntity) error` / `Forget(id int64) error` | 撤出视野和位置索引 |
| `SetRegionMode(observer int64, mode regionsummary.Mode) error` | 切换观察者的区域层：`Off`、`Detail` 或 `Count`。没配 `RegionSummary` 的图只接受 `Off` |
| `Sense(at spatial.Point, radius int64) []SensedActor` | 查附近已提交位置的玩家，按 ID 排序。`radius` 要在 1 到 `Sight` 之间 |
| `Nearby(playerID int64) []int64` | 该玩家当前视野里的对象，按 ID 排序 |
| `Sight() int64` | 视野半径 |
| `InBounds(at spatial.Point) bool` / `Blocked(at spatial.Point) bool` | 查边界和阻挡 |
| `Placement(preferred spatial.Point) (spatial.Point, error)` | 先试存档点，不能站再试出生点 |
| `RegionsAt(at spatial.Point) []int64` | 这个点所在的区域 |
| `Object(id int64) (Object, bool)` | 按 ID 取交互对象 |
| `Close()` | 关闭这张图的 Interest 和区域层 |

## 测试

```sh
roost module verify scenespace
```

这些用例只测空间本身。移动的提交与回滚、多地图和关图在 `roost module verify scene` 里测。

## 限制

- 同一批成员的视野只能由 `Space` 登记，不要再在宿主里手动重复登记。
- 宿主模式下关闭 `Space` 不会关闭借来的同步管理器，管理器启停由宿主负责；同时宿主模式不建 AI 感知位置索引，`Sense` 始终返回空，需要怪物感知时应使用 `NewSpace` 或由宿主自建索引。
- `AdmitMember`、`DepartMember`、`BeginClosing`、`CloseIfEmpty` 只改成员账本，撤离实体和释放视野等提交后副作用需由宿主自行执行；断线不会自动离开账本，玩家真正离场时宿主必须调用 `DepartMember`。
- `AOIIndex` 在开图时固定，运行期不会自动切换，换索引需要重新开图；且 `AOIIndex` 只影响 Interest，不影响 `NewSpace` 为 `Sense` 建的固定 Block 索引，估算内存时需把两者都算进去。
- `Nearby` 和 `Sense` 返回的是已提交位置快照，修改目标前必须在包含目标的 Nest 事务里重新核对场景和距离。
