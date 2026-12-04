# scene

给游戏加上“地图”：多张图和分线、进出与切换、按视野（AOI）同步公开字段、静态区域和交互物件，以及每张图自己的时间流速。玩家要先进入一个场景，才会被附近的人看到。需要“同一张图上的人互相可见”时用它。

```sh
roost module add scene
```

依赖 [actor](../actor/README.md) 和 [scenespace](../scenespace/README.md)，装 scene 时会一起装上。还需要 `nest` 和 `heartbeat` 两个 Mod。安装器会顺带接好玩家 TCP 接入、`access.player.self_sync` 和实体生命周期。[monster](../monster/README.md) 和 [terrain](../terrain/README.md) 依赖 scene。

怎么在几个空间模块之间选：

| 模块 | 职责与适用场景 |
| --- | --- |
| `scene`（本模块） | 单进程完整地图方案：含 `Scene` 实体、分线、进出与交互协议、公开字段同步、独立时间域和服务启动默认图。大多数单进程多图玩法直接装它 |
| [scenespace](../scenespace/README.md) | 纯空间与视野层（只装 `game/modules/scene` 包），可借用宿主已有的同步管理器。工程已有自建地图与会话管理、只想复用空间规则时单装它 |
| [cellworld](../cellworld/README.md) / [cellspace](../cellspace/README.md) | 跨进程固定分区大世界。一张无缝大图要拆给多个进程按格托管时用它们 |

玩家怎么走由 actor 模块负责（`ActorMove` / `ActorStop`）。scene 给 actor 提供环境：在哪张图上走，谁能看见。

空间、区域和视野规则来自 [scenespace](../scenespace/README.md)，生成的 Go 包仍是 `game/modules/scene`。

## 让玩家进入场景

服务启动时会自动打开 1 号场景，用的是 `DefaultConfig()`。客户端发一条请求就能进场：

```go
SceneChangeRequest{FromID: 0, ToID: 1}
```

进场之后，用 actor 的移动协议走动。附近玩家的公开字段会通过框架的实体同步（entitysync）按视野下发。

## 客户端协议

| 协议 | 请求 | 应答 | 作用 |
| --- | --- | --- | --- |
| `SceneChange` | `SceneChangeRequest{FromID, ToID}` | `SceneChangeResponse{Code, Reason, SceneID, X, Y}` | 进入、离开或切换场景 |
| `SceneInteract` | `SceneInteractRequest{SceneID, ObjectID, Sequence}` | `SceneInteractResponse{Code, Reason, Sequence, Text}` | 和场景里的一个静态交互对象交互一次 |

定义在 `protocol/def/scene_change.go` 和 `protocol/def/scene_interact.go`。

### 进出与切换

`SceneChange` 的两个字段这样填：

| 情形 | `FromID` | `ToID` |
| --- | --- | --- |
| 第一次进场 | `0` | 目标场景号 |
| 切换到另一张图 | 上一次应答里的 `SceneID` | 目标场景号 |
| 离场 | 当前场景号 | `0` |
| 重连 | 当前场景号 | 和 `FromID` 相同 |

重连会保留站位，并重新订阅视野。场景号是服务端开图时给的编号，客户端只能进已经开放的场景。

请求被拒时，应答只带 `Code` 和 `Reason`。玩家留在原处，连接保留。

### 和物件交互

`Sequence` 是这名玩家自己的连续序号，从 1 开始，每次加 1。被拒的请求不消耗序号。

重发最后一次的同一请求，会拿到上次的应答，事件不会再发布一次。跳号、旧号，或者同一个序号换了场景或对象，都会被拒绝。

### 推送

scene 没有专门的推送协议。附近玩家的数据走实体同步。场景的时间域放在全场关系视图里，下发给这张图的所有成员，不需要靠近某一点。

## 开更多地图和分线

在服务端启动后的可信代码里拿到场景管理器 `Manager`，调用 `Open`：

```go
// service 是 game/modules/scene/service，gamescene 是 game/modules/scene
manager, err := service.FromRegistry(registry)
if err != nil {
	return err
}
cfg := gamescene.DefaultConfig()
cfg.Line = 2
_, err = manager.Open(2, cfg)
```

分线就是同一个 `Template`、不同 `Line`、不同编号的几张图。客户端走哪条线，由工程自己的逻辑决定，再发 `SceneChange`。

### Manager 方法

`Manager` 定义在 `game/modules/scene/service/runtime.go`，在 Registry 里的能力名是 `gameplay.scene`。

| 方法 | 作用 |
| --- | --- |
| `Open(uniqueID int64, config gamescene.Config) (*sceneentity.Scene, error)` | 开一张图。只给可信服务端用 |
| `Close(ctx context.Context, uniqueID int64) error` | 关一张空图。还有成员时拒绝 |
| `Drain(ctx context.Context, id int64) error` | 先关准入，再通知登记过的模块清走自己的成员，然后撤离玩家，最后关图。只动这一张图，失败可以重试 |
| `Stop(ctx context.Context) error` | 停机入口，由模块的 `runtime` 接线自动调用。先禁止再开图，再逐图 `Drain` |
| `IDs(from, to int64) ([]int64, int64, error)` | 把场景号换成实体号，给要把 Scene 放进自己事务的调用方声明参与者。`to` 没开或正在关返回 `scene_unavailable`，`from` 没开返回 `scene_stale` |
| `RegisterDrainer(kind entity.EntityKind, run func(context.Context, *sceneentity.Scene) error) (func(), error)` | 登记关图前怎么清走某一类实体，见“在场景里放自己的实体” |

### 场景配置

`Config` 定义在 `game/modules/scene/scene.go`，开图时冻结。

| 字段 | 含义 | `DefaultConfig()` |
| --- | --- | --- |
| `Template` | 地图模板名 | `plain` |
| `Line` | 分线号，必须大于 0 | `1` |
| `Bounds` | 地图范围 | [0,1000)×[0,1000) |
| `Spawn` | 出生点，必须在范围内 | (50,50) |
| `BlockSize` | 视野索引的块大小 | `32` |
| `AOIIndex` | 视野索引方式，零值是按块 | 零值 |
| `Sight` | 视距 | `64` |
| `Capacity` | 容量，1 到 10000 | `1000` |
| `Ground` | 地形，可选 | 无 |
| `Surface` | 移动表面，可选 | 无 |
| `Regions` | 静态矩形区域，至多 64 个 | 无 |
| `Objects` | 静态交互对象，至多 256 个 | 无 |
| `RegionSummary` | 按区域公开的粗粒度人数，为 nil 时不发布 | nil |

模块没有配置表，也没有配置键。

`Ground` 和 `Surface` 由提供方实现，terrain 模块就是这样接进来的。实现必须支持并发读取已提交的状态。

### 场景时间

每张图有自己的时间域，只有一个倍率，范围 0 到 4。只给可信管理逻辑改：

```go
err := sender.NewSceneTimeSender(client).Sync_SceneTime(ctx, sceneEntityID, rate)
```

时间域按图独立，不影响全局业务时间。

## 区域和交互对象

在 `Config.Regions` 里配静态矩形，可以做副本入口、安全区这类触发。在 `Config.Objects` 里配位置、半径和文本，就是可交互的静态物件。对象的半径不能超过视距，文本不超过 512 字节。

玩家进出区域、和对象交互时，模块在 Player 上发布实体事件：

| 事件 | 字段 | 什么时候发布 |
| --- | --- | --- |
| `event.SceneRegion` | `ID, Entered` | 玩家进入或离开一个静态区域。每个区域一次，先发离开，后发进入 |
| `event.SceneInteract` | `SceneID, ObjectID, X, Y, Radius, Text` | `SceneInteract` 的场景、距离和序号都通过之后，发布一次 |

事件定义在 `game/event/scene.go`。`SceneID` 是场景的实体号。

区域由服务端按玩家已验证的位置算出，和位置变化在同一笔 Nest 事务里发布。交互事件和交互请求在同一笔事务里发布。

在 Player 的组件或实体上写监听，生成器会登记并按优先级排序：

```go
//roost:listen
func (c *Component) OnSceneRegion(ev event.SceneRegion) error {
	// 只能改这个已经持锁的 Player，不能发 RPC，不能加载或锁别的实体
	return nil
}
```

需要指定顺序时写 `//roost:listen priority=N`。发奖、推进任务都可以在监听里做，和触发它的操作一起提交。

监听返回错误时，这一拍的位置、区域列表和监听的写入会一起撤销。交互则整笔撤销。

### 拒绝一次进入或交互

等级不够、任务没接这类情况，监听返回带业务码的错误，也就是工程 `internal/errors` 里用 `errcode.Define` 定义的值。端点会把这个码填进应答，连接保留。

**警告**：返回不带码的错误会被当成内部错误，这名玩家的连接会被关掉。

## 让附近的人看到更多字段

默认情况下，Player 的字段只有本人能看到。附近的人能看到哪些顶层字段，在 `init` 里用 `OnSceneFields` 登记：

```go
// scene 是 game/components/scene，不是 game/modules/scene
func init() {
	scene.OnSceneFields("profile", "Profile")
}
```

写在 `game/components/scene` 包里时直接调 `OnSceneFields`，`with/profile` 就是这样写的。

`OnSceneFields(name string, fields ...string)` 定义在 `game/components/scene/sync.go`。模块自己登记了 `Actor`，也就是位置和朝向。

登记的是整个顶层字段，嵌套在里面的内容都会公开。登记前检查里面有没有不该公开的数据。不要登记 `*`。

本人视图包含 Player 的全部可同步字段。附近视图只包含登记过的顶层字段，快照和增量用同一个掩码。

## 在别的模块里使用场景

### 取附近的玩家

附近聊天、AI 索敌都要这一步。在已经持有某个 actor 锁的 handler 里：

```go
space, ok := body.Environment().Space.(*gamescene.Space)
// ok 为 true 时
nearby := space.Sense(body.Position(), space.Sight())
```

拿到名单后，离开 Nest 再做网络推送。

`Sense` 的结果只是候选。要对目标做修改，比如伤害或交易，必须在包含目标的 Nest 事务里重新核对场景、距离和存活。谁在哪张图里，以 Scene 的成员账本和 actor 记录的所在场景为准，不看视野。

### 在场景里放自己的实体

怪物、地形块、建筑这类非玩家实体，开启同步后调用 `Enter` 进入视野，消失时调用 `Leave`：

```go
err := area.Space().Enter(value, at)
// ...
err = area.Space().Leave(value)
```

同时要向 `Manager.RegisterDrainer` 登记关图时怎么清走它们。回调在 Nest 和管理器的锁之外执行。它要按传入的 Scene 实例清理，失败时保留可以重试的状态。每种实体 kind 只能登记一个，不能给 Player 登记。monster 模块启动时登记了自己。

### 把 Scene 放进自己的事务

用 `Manager.IDs(0, sceneID)` 取实体号，在 handler 的参数里声明 `sceneentity.ISceneEntity`。

### 关掉自己开的图

调用 `Manager.Drain(ctx, id)`。terrain 停机时就是这样只排空自己的图。

### Space 方法

`Space` 定义在 `game/modules/scene/scene.go`，通过 `Scene.Space()` 取得。它只维护提交后的可见性。

| 方法 | 作用 |
| --- | --- |
| `Sense(at spatial.Point, radius int64) []SensedActor` | 同场景、半径内已提交位置的玩家。半径不能超过视距。不读别的实体的 DAO，不取别的实体的锁 |
| `Nearby(playerID int64) []int64` | 这名玩家当前视野里的实体号 |
| `Enter(value entity.IThreadSafeEntity, at spatial.Point) error` | 把实体放进这张图的视野索引 |
| `Leave(value entity.IThreadSafeEntity) error` | 把实体移出视野索引 |
| `QueueMove(value entity.IThreadSafeEntity, at spatial.Point) error` | 移动实体在视野索引里的位置 |
| `Placement(preferred spatial.Point) (spatial.Point, error)` | 先试给定点，再试出生点，返回一个能站的位置 |
| `Sight() int64` | 这张图的视距 |
| `RegionsAt(at spatial.Point) []int64` | 某点所在的区域号，在 `regions.go` |
| `Object(id int64) (Object, bool)` | 按号取交互对象，在 `regions.go` |

### 成员账本

Scene 的成员账本是组件 `SceneMembers()`，在 `game/components/scenemembers`，view 接口是 `view.SceneMembers`。类型号 `scenemembers.CompTypeSceneMembers` 和工厂登记也在这个包里。Scene 上的字段写 `comp:"scenemembers.CompTypeSceneMembers"`。

| 方法 | 作用 |
| --- | --- |
| `Admit(id int64) error` | 加入成员。已关闭或正在关闭时返回 `scene_unavailable`，满员返回 `scene_full` |
| `Depart(id int64)` | 移除成员 |
| `Close() error` | 关闭已经排空的场景。还有成员时拒绝，空间在提交后关闭 |
| `BeginClosing() []int64` | 关闭准入，返回此刻的成员 |

`Admit` 和 `Depart` 必须和对应的 actor 同时持锁。

### Scene 实体

Scene 实体在 `game/entities/scene/entity.go`，只放运行期对象：

| 方法 | 内容 |
| --- | --- |
| `Environment()` | 交给 actor 的环境 |
| `TimeDomain()` | 时间域 |
| `Config()` | 开图配置的副本 |
| `Space()` | 空间 |

成员账本组件要用的宿主方法 `Capacity`、`MemberLoaded`、`ForgetMember`、`CloseSpace` 手写在 `game/entities/scene/scene.go`，对应 `view.SceneMembersHolder`。

`game/entities/scene/life.go` 是实体生命周期模板，完整模块和 game-demo 共用。实体壳传入自己的时间 DAO 适配和资源启停。只有完整模块会持有并关闭自己的 `Space`，demo 不随实体关闭空间或同步管理器。这个文件不分配实体号，也不启动服务。

### 写 handler 时的参数类型

| 要用的东西 | 参数类型 |
| --- | --- |
| Player 的 actor | `view.IActorEntity` |
| Player，还要写交互回执 | `view.PlayerEntity` |
| Scene 的成员账本 | `view.ISceneMembersEntity` |
| Scene 的空间、配置或时间域 | `sceneentity.ISceneEntity` |

空间、配置和时间域属于实体本身，不在组件的 view 接口里。

### 模块自带的 handler

都在 `game/handler/`。

| handler | 标注 | 用途 |
| --- | --- | --- |
| `handlerSceneChange` | `rollback=undo durability=async` | 进出与切换。Player 和至多两张 Scene 在同一笔事务里 |
| `handlerSceneInteract` | `rollback=undo` | 交互，持久级别取缺省的 async |
| `handlerSceneTime` | `rollback=undo durability=async` | 改场景时间倍率，只给可信管理逻辑 |
| `handlerSceneClose` | `rollback=undo durability=async` | `Manager` 内部使用 |
| `handlerSceneBeginClosing` | `rollback=undo durability=async` | `Manager` 内部使用 |
| `handlerSceneEvacuate` | `rollback=undo durability=async` | `Manager` 内部使用 |

不要改这几处：`game/modules/scene/scene.go` 里 `Space` 的提交后发布逻辑，`handlerSceneChange` 在锁内的复查，`SceneDao` 的字段。

## 切换和关图的规则

`SceneChange` 把 Player 和新旧两张 Scene 放在同一笔 undo 事务里。容量检查、成员变更、离开旧图的存档、进入新图，一起成功或一起撤销。客户端给的 `FromID` 只用来声明要锁谁。handler 在锁内重查玩家实际所在的场景，不一致就拒绝。

进出和位移在事务提交之后才影响旁观者。回滚的移动不会被别人看到。

进入视野的半径是 `Sight`，离开视野的半径是 `Sight + BlockSize`，中间留一圈滞回。

断线不改成员。仍然加载着但断线的角色继续占容量，方便重连。已卸载的角色留下的成员，会在 `Admit`、`Close`、`Stop` 持锁核实后清理。

`Close` 不会踢人。`Drain` 和 `Stop` 失败时，比如某个模块没清干净、撤离事务被拒，场景会保留下来，可以重试。

## 数据

| 字段 | 内容 | 落库 | 同步 |
| --- | --- | --- | --- |
| `SceneDao.Members`、`Closed`、`Closing` | 成员与关闭状态 | 否 | 否 |
| `SceneDao.AnchorBusiness`、`AnchorDomain`、`Rate` | 时间域 | 否 | 同步给全场 |
| `PlayerDao.SceneRuntime` | 当前所在的区域号列表 | 否 | 否 |
| `PlayerDao.SceneInteraction` | 交互序号和最后一次应答 | 是 | 否 |

`SceneDao` 在 `db/def/scene.go`，整个 DAO 不落库（`nocoll`）。场景从开图配置重建，成员和时间域不从数据库恢复。Player 的两个字段在 `db/def/scene_player.go`。

## 错误码

定义在 `internal/errors/scene.go`。都是玩家自己能触发的正常拒绝。`HandleSceneChange` 和 `HandleSceneInteract` 把码填进应答的 `Code` / `Reason`，不返回 error。

| 码 | 含义 |
| --- | --- |
| `scene_unavailable` | 要进入或要交互的场景没有开放、正在关闭或已经关闭 |
| `scene_full` | 目标场景满员。玩家留在原来的场景里 |
| `scene_stale` | `FromID` 不是玩家此刻实际所在的场景，包括 `FromID` 指的图已经关了。什么都没改，客户端对齐之后重发 |
| `scene_not_here` | 交互请求指的场景不是玩家此刻所在的场景。`SceneID` 填 0 也是这个码 |
| `scene_object_unknown` | 这张图上没有这个交互对象 |
| `scene_object_far` | 对象存在，但玩家已提交的位置不在它的交互半径内。走近再试，序号不变 |
| `scene_sequence` | 交互序号不是上一次成功的序号加 1（跳号、旧号、0），或者同一个序号换了场景或对象 |

框架码（比如还没进入游戏时的 `entity_not_found`）和事件监听返回的带码错误，同样答在应答里。

## 日志

玩家切图、撤离确认记 Info，用 `slog.InfoContext`，没有 ctx 时用 `Info`。开图、关闭、排空准入记 Debug。日志在 `game/controllers/scene.go` 和 `game/modules/scene/service/runtime.go`。

成功日志只在提交返回后写。幂等确认可能重复记录，不能当资产流水用。

时间倍率只提供 handler 和 Sender，日志由外部调用方自己记。

## 和其他模块配合

scene 自带的联动，装了对应模块时生效：

| 联动 | 效果 |
| --- | --- |
| `with/chat` | 给 chat 加本地频道 `nearby`，在 `ChatSend` 里写 `Kind="nearby"`、`Target=0`。服务端经 Nest 取发送者所在场景和视距内已提交站位的玩家快照，离开 Nest 后向本进程仍有连接的收件人推 `ChatMessage`，包括发送者自己 |
| `with/profile` | `OnSceneFields("profile", "Profile")`：附近可见名字和等级，经验等私有字段仍只有本人可见 |
| `with/attribute` | `OnSceneFields("attribute", "AttributeFinal")`：附近可见最终属性，`AttributeBase`、`AttributeGear` 仍是私有的 |
| `with/equipment` | `OnSceneFields("equipment", "Equipment")`：附近可见装备，背包仍是私有的 |

别的模块对 scene 的使用：

| 模块 | 怎么用 scene |
| --- | --- |
| combat（`combat/with/scene`） | `OnSceneFields("combat", "Combat")`，旁观者只看到公开的战斗投影 |
| monster | 依赖 scene。怪物用 `Space` 显示和感知，启动时 `RegisterDrainer`，关图时先清本图怪物 |
| terrain | 依赖 scene。用 `Open` 打开带 `Ground` / `Surface` 的图，地形块和建筑经 `Space().Enter` 进视野，停机用 `Drain` 只排空自己的图 |

## 可以借鉴的做法

- 成员账本和视野索引分开，视野只在提交后更新。
- 关图按“关准入、各模块清理、撤离玩家、关图”的顺序走，每一步按实例复核。
- 公开字段用白名单登记。

## 测试

```sh
roost module verify scene
```

用例在进程内运行，使用真实 Controller、生成的 Sender、Nest 多实体事务、DAO、movement、同步 AOI 和时间域，提交器和同步、网络传输使用内存实现，不经过真实存储和网络。

## 限制

- 场景仅在单个进程内有效，成员、视野和时间域都归本进程管理。跨进程切图、全服同图或无缝大世界请改用 [cellworld](../cellworld/README.md) / [cellspace](../cellspace/README.md)；帧同步或回合房间请改用 [room](../room/README.md) / [turn](../turn/README.md)。
- 进程重启后成员和时间域不会从数据库恢复，需要按原配置重新 `Open` 每张图。
- 单进程上限为 128 张图（`MaxScenes`），每张图容量 1 到 10000；每个观察者视野最多 128 个实体（`MaxVisible: 128`），满额时更近的实体会挤掉最远的，被挤掉的实体需下次移动才重新比较。
- 不同分线是独立的 Scene 实体，互不可见也不共享时间域；一次 `SceneChange` 至多涉及两张图。
- `SceneInteract` 只保留最后一份回执，更早序号重发会答 `scene_sequence`；交互序号只落库不下发且无查询协议，客户端丢失序号后需重新对齐。
- `scene_stale` 应答不带玩家当前场景号，客户端需按最近一次成功的 `SceneChange` 对齐（自身视图里的 `Actor.SceneID` 是完整实体号，不能直接当场景号传）。
- 提交被拒、事件监听返回不带业务码的错误、找不到落脚点或结果未知时，`HandleSceneChange` 和 `HandleSceneInteract` 会返回 Go error 并由接入层断开连接，客户端重连后发 `FromID == ToID` 对齐。
- 断线但仍在内存中的角色继续占容量，容量紧张的图需由业务安排卸载。
- 关图前，图内除玩家外的其他实体 kind 都必须登记 `RegisterDrainer`，否则 `Drain` 会拒绝关图。
- `Manager` 在 runtime 启动并开好 1 号图之后才发布，在此之前到达的协议请求会失败；运行期入口仅支持一次启动和串行停机，手动构造服务需使用 `NewWithModules()`，且不要在启动期依赖业务 Init 才发布的能力。
- 依赖 actor 提供的 `NewActorPlayerSyncPacker`，工程已有自定义同步打包器时安装会被拒绝。
- `with/chat` 提供的 `nearby` 频道仅为本进程即时推送，无历史记录、离线补发或跨进程广播，`ChatHistory` 会拒绝 `nearby`，推送失败不回滚状态。
- `Config` 中的区域与交互对象是只读静态配置，带状态的 NPC 或建筑应建独立实体再经 `Space().Enter` 放入。
- 客户端不能开图，且模块不包含移动、怪物、战斗和掉落，相关能力分别由 [actor](../actor/README.md)、[monster](../monster/README.md) 和 [combat](../combat/README.md) 提供。
