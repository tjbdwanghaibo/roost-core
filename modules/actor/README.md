# actor

给 `Player` 一个**身体**（`actor.Body`）：记录玩家在哪个空间、什么坐标、朝向哪里，能沿路径走、跟随另一个实体、被定身或沉默。它不管地图长什么样，玩家所在的空间（场景或房间）由上层代码传进来。做场景、怪物、战斗这类需要位置的玩法时用它。

```sh
roost module add actor
```

不依赖别的模块。工程里要有 `nest` 和 `heartbeat` 两个 Mod，缺 `heartbeat` 时安装会替你加上。[scene](../scene/README.md)、[monster](../monster/README.md)、[combat](../combat/README.md) 依赖它，装这些模块时会把它一起装上，所以一般不用单独装。

装好之后玩家还不在任何空间里，`ActorMove` 会答 `actor_not_placed`。要么装 scene，由它负责进出场景；要么在自己的房间代码里放置玩家：

```go
// handler 的目标参数声明成 view.IActorEntity，此时 Player 已被锁住
err := target.Actor().Body().Enter(actor.Environment{ID: roomID, Space: actor.Nowhere{}}, at, facing)
```

之后客户端发 `ActorMove{X, Y}` 就能走动。

## 用法

模块里有两个都叫 `actor` 的包。`game/modules/actor` 放身体本身（`actor.Body`、`actor.Environment`、`actor.New`、常量）。`game/components/actor` 放挂在 Player 上的组件和登记函数（`OnActor`、`OnActorSyncFields`），同时引用两者时给它起个别名，比如 `gameactor`。

在已经锁住 Player 的 handler 里，通过 `target.Actor()` 拿到组件。handler 的目标参数声明成 `view.IActorEntity`，同一笔里还要用别的组件时声明成 `view.PlayerEntity`。

| 方法 | 作用 |
| --- | --- |
| `Walk(path []spatial.Point, speed float64) error` | 沿路径走。被拒绝时返回带业务码的错误 |
| `Follow(target int64, speed float64, keep int64) error` | 跟随实体 `target`，走到与它相距 `keep` 以内时结束。被拒绝时返回带业务码的错误 |
| `Stop()` | 停下 |
| `Position() spatial.Point` | 当前坐标 |
| `Body() *actor.Body` | 取身体，用于放置、状态门控等底层操作 |
| `MoveRefusal(err error) error` | 把 `Body.Walk` / `Body.Follow` 的拒绝换成带业务码的错误 |
| `SavedPosition() (int64, spatial.Point, movement.Facing)` | 上次存档的空间号、坐标和朝向 |

这些方法都只能在 Player 被 Nest 锁住期间调用。

### 把玩家放进空间

调用 `Body().Enter(env, at, facing)`。`env` 是一个 `actor.Environment`：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `ID` | `int64` | 空间号，必须大于 0 |
| `Space` | `movement.Space` | 空间索引，必填。没有视野（AOI）的房间填 `actor.Nowhere{}`，它什么都不做 |
| `Ground` | `spatial.Terrain` | 可选。填了就校验落点和每一步是否越界、被阻挡 |
| `Surface` | `movement.Surface` | 可选。填了就校验落点有没有可站立的表面 |
| `Time` | `*timedomain.Domain` | 可选。这个空间有独立时间流速时填 |

重复进入同一个空间会保留现有站位。从别的空间切过来时会先离开旧空间，存档和新位置在同一笔事务里，失败不会留下半次切换。

`Ground`、`Surface` 和 `Time` 的实现必须支持无锁读取已提交的状态。`Space` 只在事务提交之后收到进入、离开和位移。

离开用 `Body().Leave()`，它会存档位置并停下移动。

进程重启或玩家重新加载之后，当前站位是空的。按存档位置把玩家放回去：

```go
sceneID, at, facing := target.Actor().SavedPosition()
```

### 在 handler 里驱动移动

```go
m := target.Actor()
if err := m.Walk(path, speed); err != nil {
	return nil, err // 原样返回，端点会把业务码填进应答
}
pos := m.Position()
```

组件的 `Walk` 和 `Follow` 已经把正常拒绝换成了业务码，原错误仍在链上，`errors.Is(err, actor.ErrCannotMove)` 照样成立。

直接调 `Body().Walk` 或 `Body().Follow` 时拿到的是不带码的哨兵错误。要答复客户端，在同一把实体锁内、紧接着失败的那次调用用 `MoveRefusal(err)` 转换。别的错误它会原样返回。

| `Body` 返回的错误 | `MoveRefusal` 换成 |
| --- | --- |
| `actor.ErrCannotMove`，且不在任何空间里 | `actor_not_placed` |
| `movement.ErrNotInScene` | `actor_not_placed` |
| `actor.ErrCannotMove`，在空间里但被定身 | `actor_rooted` |
| 包着 `actor.ErrPathTooLong` 的错误 | `actor_path_too_long` |

### 从锁外发起移动

不在该玩家事务里的地方，用生成的同步 Sender。它在包 `game/handler/syncsender` 里，下面引入为 `syncsender`：

```go
resp, err := syncsender.NewActorMoveSender(client).Sync_ActorMove(ctx, playerEntityID, &pb.ActorMoveRequest{X: x, Y: y})
```

`playerEntityID` 是完整实体号。它走的是和客户端协议相同的 handler，速度同样是服务端固定值。

### 定身和沉默

改 `Body().States`，状态号是 `actor.Rooted` 和 `actor.Silenced`：

```go
err := body.States.Add(actor.Rooted, state.Source{Kind: 1, ID: 1})
// 解除时用同一个来源
err = body.States.Remove(actor.Rooted, state.Source{Kind: 1, ID: 1})
```

`state.Source` 标明状态是谁加的，`Kind` 和 `ID` 由你自己定义，比如 buff 的种类和实例号。同一个来源重复加不叠加。

被定身时 `CanMove()` 返回 false，`Walk` 和 `Follow` 被拒绝，已经在走的路径暂停，解除后继续。被沉默时 `CanCast()` 返回 false。`CanCast` 只是给战斗用的门控，actor 自己不实现技能。

### 读位置

持锁时用 `body.Position()` 读坐标，用 `body.Map.SceneID()` 读空间号。

### 在进出空间或每拍之后做事

在 `init` 里登记一组回调：

```go
func init() {
	gameactor.OnActor("myfeature", func(owner view.PlayerEntity) actor.Hooks {
		return actor.Hooks{
			Enter:     func(body *actor.Body) error { return nil },
			Leave:     func(body *actor.Body) error { return nil },
			AfterTick: func(body *actor.Body, beat heartbeat.Beat) error { return nil },
		}
	})
}
```

三个回调都可以留空。回调在当前实体的锁和事务内执行，返回错误会撤销本次变更。回调里不能发 RPC、取别的实体锁或开 goroutine。

`OnActor` 只能在 `init` 里调用。多组回调按名字排序依次执行，重名会 panic。

登记了 `AfterTick` 之后，玩家只要在空间里，移动心跳就一直跑，停下也不会停拍。

### 让别的玩家看到某个字段

在 `init` 里给一个非本人的同步视图登记字段白名单：

```go
func init() {
	gameactor.OnActorSyncFields("myfeature", nearbyProfile, "Actor")
}
```

签名是 `OnActorSyncFields(name string, profile entity.SyncProfile, fields ...string)`。`nearbyProfile` 是你自己定义的视图，字段是 `PlayerDao` 的顶层字段名。不能登记本人视图，不能用 `*`，重名会 panic。

装了 scene 时用它提供的 `OnSceneFields`，不用直接调这个函数。

`NewActorPlayerSyncPacker` 是 `Player` 唯一的同步打包工厂。本人视图包含 `PlayerDao` 全部可同步字段，其他视图只含登记过的字段。

### 给别的实体造一个身体

怪物这类实体用 `actor.New(owner, actor.Config{...})` 造自己的 `Body`，实体销毁时调 `body.Close()`。

| `Config` 字段 | 类型 | 说明 |
| --- | --- | --- |
| `Fields` | `movement.Fields` | 位置存在哪 |
| `Save` | `func(int64, spatial.Point, movement.Facing) error` | 存档回调。给了才会周期存档和离开时存档 |
| `Hooks` | `actor.Hooks` | 进入、离开、每拍之后的回调 |
| `MaxPathPoints` | `int` | 路径点上限。0 用默认的 256，最多 4096 |
| `Surface` | `func() movement.Surface` | 可选的动态地面，每拍读一次。为 nil 时用 `Environment.Surface` |

`Body` 不认识工程的错误码，拒绝是 `actor.ErrCannotMove` 和 `actor.ErrPathTooLong` 两个哨兵错误。要答复客户端的一侧自己用 `errors.Is` 换成业务码，做法参考组件的 `MoveRefusal`。

`game/modules/actor/body.go` 是 `Player` 和怪物共用的实现，尽量不要改。要加行为优先用上面的回调。

### 改移动速度

客户端只能指定目标，速度是服务端固定值 60，写在 `game/handler/actor_move.go` 里。改这个数字就行。

### 写测试替身

自己实现 `view.Actor` 的替身时，`Walk`、`Follow`、`Stop`、`Position` 四个方法也要实现。

## 客户端协议

| 协议 | 请求 | 应答 | 作用 |
| --- | --- | --- | --- |
| `ActorMove` | `ActorMoveRequest{X, Y}` | `ActorMoveResponse{Code, Reason, X, Y}` | 走向目标坐标。应答带当前坐标 |
| `ActorStop` | `ActorStopRequest{}` | `ActorStopResponse{Code, Reason, X, Y}` | 停止移动。应答带当前坐标 |

移动的是发请求的玩家自己。被拒绝时 `Code` 是下面“错误码”里的业务码，连接保留。

端点是 `HandleActorMove` 和 `HandleActorStop`。对应的 Nest handler 是 `handlerActorMove` 和 `handlerActorStop`，都是 `rollback=undo durability=async`。

模块没有“进入空间”的协议。把玩家放进空间由 scene 或你自己的房间代码负责。

## Body

所有方法都必须在所属实体的锁内调用。

| 方法 | 作用 |
| --- | --- |
| `Enter(env Environment, at spatial.Point, facing movement.Facing) error` | 放进一个空间 |
| `Leave() error` | 离开当前空间并存档位置。不在空间里时什么都不做 |
| `Walk(path []spatial.Point, speed float64) error` | 沿路径走。不能移动时返回 `actor.ErrCannotMove`，路径点超限时返回包着 `actor.ErrPathTooLong` 的错误 |
| `Follow(target int64, speed float64, keep int64) error` | 跟随。不能移动时返回 `actor.ErrCannotMove` |
| `Stop()` | 停下 |
| `CanMove() bool` | 在空间里且没被定身 |
| `CanCast() bool` | 在空间里且没被沉默 |
| `Position() spatial.Point` | 当前坐标 |
| `Environment() Environment` | 当前空间的接线 |
| `Tick(beat heartbeat.Beat) error` | 移动拍，由心跳驱动 |
| `MoveHeartbeat() *heartbeat.Reg` | 移动心跳的登记，供诊断时查看。启停仍然走 `Walk` / `Follow` / `Stop` |
| `Close()` | 实体销毁时调用，清理移动和心跳 |

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `Owner` | `entity.IThreadSafeEntity` | 所属实体 |
| `States` | `*state.Set` | 状态集合 |
| `Map` | `*movement.MapBasic` | 空间归属和位置 |
| `Move` | `*movement.Move` | 路径和跟随 |
| `Host` | `*heartbeat.Host` | 心跳宿主，别的玩法可以在上面登记自己的心跳 |

`Body` 组合的是框架的 `movement.MapBasic`、`movement.Move`、`state.Set` 和 `heartbeat.Host`。`Player` 上另有两个手写方法 `MapBasic()` 和 `MoveComponent()`，返回 `Body` 的 `Map` 和 `Move`。

`actor.Get(id)` 按实体号取本进程里已经加载的实体，跟随目标就是靠它找到的。它由运行期入口 `actor.Start(registry)` 接通。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Actor`（`ActorState{SceneID, X, Y, Facing}`） | 当前站位 | 否 | 是 |
| `PlayerDao.ActorSaved`（`ActorSavedState{SceneID, X, Y, Facing}`） | 存档位置 | 是 | 否 |

定身、沉默的状态集合是进程内的临时状态，不落库。

位置每 10 秒存档一次，离开空间时再存一次。每拍的位移只走 DAO 和同步，不写持久日志。

位置、路径、空间归属、心跳启停和当前环境都随 Nest 的 undo 回滚。提交被拒后，站位和存档位置恢复原状。

## 常量

模块没有配置表和配置键。常量在 `game/modules/actor/body.go`：

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `actor.MovePeriod` | `200ms` | 移动拍的周期 |
| `actor.SavePeriod` | `10s` | 周期存档的间隔 |
| `actor.MaxPathPoints` | `256` | 一条路径的默认点数上限 |
| `actor.MaxConfiguredPathPoints` | `4096` | `Config.MaxPathPoints` 能调到的最大值 |
| `actor.Rooted` | `1` | 定身的状态号 |
| `actor.Silenced` | `2` | 沉默的状态号 |

## 错误码

都是玩家自己能触发的正常拒绝。端点把码填进应答的 `Code` 和 `Reason`，不记 Error 日志。

| 码 | 变量 | 含义 |
| --- | --- | --- |
| `actor_not_placed` | `ErrActorNotPlaced` | 还没有被放进任何空间。先进场景或房间再移动 |
| `actor_rooted` | `ErrActorRooted` | 在空间里但被定身。状态解除之后再移动 |
| `actor_path_too_long` | `ErrActorPathTooLong` | 一次给的路径点超过上限，默认 256。`ActorMove` 每次只带 1 个点，触发不了，它是给服务端调用方和你自己的多点移动协议用的 |

别的失败不带码，比如跟随自己、提交被拒。端点答框架的内部码，并记一条 Error。

## 文件

| 文件 | 内容 |
| --- | --- |
| `protocol/def/actor_move.go`、`protocol/def/actor_stop.go` | 协议定义 |
| `game/controllers/actor.go` | 端点 |
| `game/handler/actor_move.go`、`game/handler/actor_stop.go` | Nest handler |
| `game/components/actor/actor.go` | 组件、类型号 `actor.CompTypeActor`、工厂登记 |
| `game/components/actor/hooks.go` | `OnActor` |
| `game/components/actor/sync.go` | `OnActorSyncFields`、`NewActorPlayerSyncPacker` |
| `game/modules/actor/body.go` | `Body`、`Environment`、`Config`、常量 |
| `game/modules/actor/runtime.go` | `actor.Start`、`actor.Get` |
| `game/entities/player/actor.go` | `Player` 的 `MapBasic()`、`MoveComponent()` |
| `game/view/component_actor.go` | `view.Actor` 接口 |
| `db/def/actor.go` | `ActorState`、`ActorSavedState` |
| `internal/errors/actor.go` | 错误码 |

## 和其他模块配合

actor 自己不带联动文件。下面三个模块依赖它：

- scene：用 `OnActor` 登记区域回调，用 `OnActorSyncFields` 登记附近玩家可见的字段。
- monster：用 `actor.New` 给怪物造 `Body`。
- combat：读位置，读 `CanCast`，把 buff 绑定到 `States` 上派生定身和沉默，并在 `Body.Host` 上登记战斗心跳。

## 限制

- actor 不管理地图、场景表和视野，也不负责把玩家放进空间。单独装它而没有代码调 `Body.Enter` 时，`ActorMove` 一直答 `actor_not_placed`。需要场景就装 scene。
- 不做寻路。路径点由客户端或上层代码给。
- 一条路径默认最多 256 个点，可信的构造方可以用 `Config.MaxPathPoints` 调到最多 4096。`ActorMove` 每次只带 1 个目标点，多点移动要自己写协议。
- 移动拍 200 毫秒一次。每拍推进的时间有上限，心跳慢了不会补跑落下的距离。
- 协议本身没有频率限制。需要限频请在自己的接入层或 handler 里加。
- 崩溃时最多丢失最近一次存档之后的位移。重新加载后当前站位是空的，要由业务按 `SavedPosition()` 重新放置。
- 定身和沉默不持久。进程重启后状态集合清空，要由施加方在恢复时重新加上，比如 combat 的 buff。
- 跟随读的是目标已发布的位置快照，不锁对方。目标必须已经加载在本进程。不能跟随另一个空间里的目标，也不能跟随自己。
- 只在单个 game 进程内有效，没有跨进程的移动或切图。组件方法只能改本进程持有的 Player。分区 Cell 上的 CellPlayer 是另一个写权边界，这组本地调用改不到它。
- 实体必须叫 `Player`。工程已经有自己的同步打包器时，安装会被拒绝。
- `actor.Start` 由生成的 bootstrap 自动接线，在框架 Mod 启动之后、业务 `Service.Init` 之前运行。手动构造服务时要用 `NewWithModules()`，否则 `actor.Get` 取不到实体，跟随找不到目标。
- 模块的运行期入口只支持启动一次、按顺序停机，不支持在同一进程里重启服务。`actor.Start` 已经接通时再调一次会返回错误。
- `OnActor` 和 `OnActorSyncFields` 只能在 `init` 里登记，运行中不能增减。
- 帧同步、物理驱动或需要服务端寻路的移动不适合直接用这个模块。

## 测试

```sh
roost module verify actor
```

模块自带的用例使用真实的 Nest 引擎、生成的 DAO 和框架的移动与心跳，提交器和空间是替身。不经过真实数据库和 TCP 客户端链路，也没有压力测试。
