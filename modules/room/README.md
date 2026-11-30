# room

有限座位的持久房间。服务端开房，玩家加入、查看、重连、离开，房主可以关闭。它只管四件事：谁坐在哪个座位，谁是房主，每个座位现在认哪条连接，这个座位在不在线。匹配、回合规则和广播由上层模块来加。

```sh
roost module add room
```

没有依赖。matchroom 和 turn 依赖它，装它们时会把它一起装上。matchmaking 经 matchroom 用到它。

业务服务要有 `nest` Mod。模块带客户端协议和一个后台 manager，工程里还没有玩家 TCP 接入或 manager Mod 时，安装器会代办骨架。鉴权和启用监听仍然由你在工程里配置。

安装时分配实体号、组件号、消息号和错误码。模块自带 `Room` 实体，实体包的 `lifecycle_gen.go` 由 `roost generate` 产出。

## 用法

### 开一间房

开房只有服务端入口，客户端开不了。在 Nest 事务之外调用：

```go
err := room.Open(ctx, registry, uniqueID, capacity)
```

`uniqueID` 是房间唯一号，由服务端分配，必须是正数，不能复用。`capacity` 是 1 到 64。

`Open` 先经生成的 lifecycle `GetOrCreate` 取到 Room 实体，再用 `RoomOpen` 写入容量。失败后用同一个号再调一次即可。同样的容量重复调用不会重置房间，换了容量会返回 `room_invalid`。已经关闭的房号不会再开，返回 `room_closed`。

第一位成功加入的玩家成为房主。

模块不分配房号。自己写分配器，或者装 [matchroom](../matchroom/README.md)，用它的 `_room_id_sequence`。

### 让玩家进出房间

客户端用下面五条协议操作自己的席位。操作者取自登录会话，连接取自服务端 Session，请求里不带玩家号和连接标识。

| 协议 | 请求字段 | 作用 |
| --- | --- | --- |
| `RoomJoin` | `RoomID` | 加入一间已开的房。同一玩家用同一条连接重发，不占第二席，也不换代际 |
| `RoomView` | `RoomID` | 成员用自己当前的连接读成员快照 |
| `RoomReconnect` | `RoomID`、`Epoch` | 换了连接之后接管自己的席位，见下一节 |
| `RoomLeave` | `RoomID`、`Epoch` | 退出自己的席位。已经不在座时重发也返回成功 |
| `RoomClose` | `RoomID`、`Epoch` | 当前房主用当前连接关闭房间，并清空成员 |

所有应答都有 `Code` 和 `Reason`。`RoomJoin`、`RoomReconnect`、`RoomView` 的应答还带 `Info`：

| `RoomInfo` 字段 | 内容 |
| --- | --- |
| `RoomID` | 房间唯一号 |
| `Capacity` | 容量 |
| `HostID` | 房主的玩家号 |
| `Epoch` | 请求者自己的代际。别人的代际不给 |
| `Seats` | 按座位号排序的席位，每个是 `RoomSeat{PlayerID, Slot, Connected}` |

座位号 `Slot` 从 1 起算，新成员拿最小的空号。

房主退出后，由座位号最小的成员接任。最后一人离开，房间关闭。

每次席位变更是 Room 上的一笔事务。提交失败时座位、房主和代际一起回滚，不会提前回复成功。

### 换连接后重连

每个席位有一个**代际**（`Epoch`）和一个**连接标识**。代际在 `RoomJoin` 成功时分配，来自房间里只增不减的计数，离开后再入也不会拿到旧值。连接标识是服务端给每条物理连接的随机值，席位记着最后一次认下的那一条。

客户端要保存 `RoomID` 和最近一次拿到的 `Epoch`。连接断了、换了新连接之后：

1. 发 `RoomReconnect{RoomID, Epoch}`，`Epoch` 填上次保存的值。
2. 代际对得上，席位改认新连接，并分配一个新代际。应答里的 `Info.Epoch` 是新值，客户端换成它。
3. 代际对不上，返回 `room_stale_epoch`，席位不变。

同一个代际的并发重连至多一条成功。同一条连接在线时重发 `RoomReconnect`，返回原来的结果，不再换代际。

旧连接此后发来的 `RoomView`、`RoomLeave`、`RoomClose` 都会得到 `room_stale_epoch`。在新连接上重复发 `RoomJoin` 也是 `room_stale_epoch`，接管席位只能用 `RoomReconnect`。

### 知道成员在不在线

`RoomSeat.Connected` 表示这个席位认下的那条连接在本进程里还没断。服务端在 Room 事务里用 `Room().Connected(playerID)` 读同一个值。

连接断开后，房间会自己把席位标成断线，座位和房主不变。这由模块的 manager `NewRoomPresence` 完成，安装时已经登记进 `Managers()`，细节见[自动标记断线](#自动标记断线)。

断线之后怎么办由你的玩法决定。要超时踢人或托管，用自己的定时器，读 `Room().Connected(playerID)` 判断，再执行和 `RoomLeave` 等价的服务端逻辑。

业务想主动把某个席位视作断线时调：

```go
changed, err := room.Disconnect(ctx, nestClient, roomID, playerID, epoch)
```

`epoch` 必须是那条连接最后一次成功 Join 或 Reconnect 拿到的值。迟到或重复的旧事件返回 `false`，不影响新连接。

### 在玩法命令里核对身份

挂在同一个 Room 上的玩法命令，在 handler 里先过身份围栏：

```go
if _, err := target.Room().Authorize(playerID, epoch, connection); err != nil {
	return err
}
```

`connection` 用 `room.ConnectionKey(session)` 从服务端 Session 取，不要从客户端请求里取。

`Authorize` 核对三样：`epoch` 是这名成员当前的代际，`connection` 是席位认下的那条连接，这条连接现在在线。三样都对才返回席位。它只读，被拒时不改任何东西。

| 情况 | 返回 |
| --- | --- |
| 房间还没开 | `room_unopened` |
| 房间已关闭 | `room_closed` |
| 玩家不在座 | `room_not_member` |
| 代际过期，连接不对或格式不合法，席位断线 | `room_stale_epoch` |

客户端收到 `room_stale_epoch` 后先 `RoomReconnect`，换上新代际再重试。进程重启后还没重连的成员也属于“席位断线”。

turn 的 `Start`、`End`、`CheckEnd`、`View` 用的就是它。塔防、撤离、自走棋、合作这类房间玩法的新命令也用它。

有一种情况不用 `Authorize`：重放一条已经有回执的命令，或者查回执。进程重启后全员断线，这时原连接、原代际的重试应该仍然拿到原回执。这一支用 `Room().Member(playerID, epoch)`，它只核对代际，不看连接和在线。然后自己比对连接：

```go
seat, err := target.Room().Member(playerID, epoch)
if err != nil {
	return err
}
if seat.GetConnection() != connection {
	return apperrors.ErrRoomStaleEpoch
}
```

`apperrors` 是工程的 `internal/errors` 包。塔防夹具 `scripts/testdata/tower-defense/handlers.go.txt` 里的 `towerMember` 就是这样分成两支的。

### 限制谁能入房

缺省情况下，任何已认证的玩家都能加入任何已开、未满的房。要加邀请码、名单、等级这类条件，在挂在 Room 上的组件或 Room 实体上监听 `event.RoomJoining{PlayerID}`：

```go
//roost:listen
func (c *Component) OnRoomJoining(ev event.RoomJoining) error {
	// 返回错误就拒绝入房，什么都不会写
	return nil
}
```

事件在 `Join` 的事务里发布，时机是检查房间已开之后、占座之前。监听只做检查，不改状态，不做 I/O。有多个监听时用 `//roost:listen priority=N` 排先后，数大的先执行。

模块库里只有 matchroom 监听这个事件，用来校验名单。

### 给房间加玩法状态

给 `Room` 加你自己的组件和状态，在自己的 handler 里和席位一起提交。写模块的话，像 matchroom、turn 那样在清单里声明 `entity: Room`。

handler 的目标参数写 `view.IRoomEntity`，直接用 `target.Room()`。组件方法只能在持有 Room 锁的事务里调用：

| `Room()` 的方法 | 作用 |
| --- | --- |
| `Open(capacity int32) error` | 初始化容量 |
| `Join(playerID int64, connection string) (RoomSnapshot, error)` | 入房 |
| `Reconnect(playerID int64, expectedEpoch uint64, connection string) (RoomSnapshot, error)` | 换连接接管席位 |
| `Member(playerID int64, epoch uint64) (*db.RoomSeat, error)` | 按代际取席位，不看连接和在线 |
| `Authorize(playerID int64, epoch uint64, connection string) (*db.RoomSeat, error)` | 身份围栏，核对代际、连接和在线 |
| `Connected(playerID int64) bool` | 这个席位现在在不在线 |
| `Disconnect(playerID int64, epoch uint64) bool` | 把席位标成断线。返回 `true` 表示这次改了 |
| `Leave(playerID int64, epoch uint64, connection string) error` | 离开 |
| `Close(playerID int64, epoch uint64, connection string) error` | 房主关闭房间 |
| `View(playerID int64, connection string) (RoomSnapshot, error)` | 检查成员和连接后返回快照 |
| `Snapshot(playerID int64) RoomSnapshot` | 不做成员检查的快照，`Epoch` 只填 `playerID` 自己的 |

`RoomSnapshot` 是脱离实体的值：`Capacity`、`HostID`、`Closed`、`Epoch`，以及 `Seats`（每个是 `RoomSeatSnapshot{PlayerID, Slot, Connected}`）。连接标识不在快照里。

对外接口是 `view.Room`。组件的逻辑、类型号 `room.CompTypeRoom` 和工厂登记在 `game/components/room/room.go`。不要改这个文件里代际与连接的检查。

你自己的 handler 如果在 Room 上另做入房或离开，没有经过模块的 handler，要在组件调用成功后补上连接登记，否则这些连接断了房间不会知道：

| 函数（`game/modules/room`） | 什么时候调 |
| --- | --- |
| `room.TrackCommitted(roomID, playerID, connection, epoch)` | 入房或重连成功之后 |
| `room.ForgetCommitted(roomID, playerID, epoch)` | 确实撤掉了这一代的席位之后。`epoch` 必须是那个席位的真实代际 |
| `room.ForgetRoomCommitted(roomID)` | 关房成功之后 |

这三个函数在事务提交之后才生效，回滚就什么都不改。

### 从事务之外调用房间

在 Nest 事务之外，用生成的 `syncsender`。`id` 是 Room 的完整 Entity ID，用 `room.EntityID(roomID)` 换算。

```go
id, err := room.EntityID(roomID)
if err != nil {
	return err
}
snapshot, err := syncsender.NewRoomViewSender(client).Sync_RoomView(ctx, id, playerID, connection)
```

| Nest handler | Sender 调用 | 返回 |
| --- | --- | --- |
| `RoomOpen` | `NewRoomOpenSender(client).Sync_RoomOpen(ctx, id, capacity)` | `error` |
| `RoomJoin` | `NewRoomJoinSender(client).Sync_RoomJoin(ctx, id, playerID, connection)` | `(view.RoomSnapshot, error)` |
| `RoomView` | `NewRoomViewSender(client).Sync_RoomView(ctx, id, playerID, connection)` | `(view.RoomSnapshot, error)` |
| `RoomReconnect` | `NewRoomReconnectSender(client).Sync_RoomReconnect(ctx, id, playerID, epoch, connection)` | `(view.RoomSnapshot, error)` |
| `RoomDisconnect` | `NewRoomDisconnectSender(client).Sync_RoomDisconnect(ctx, id, playerID, epoch)` | `(bool, error)` |
| `RoomLeave` | `NewRoomLeaveSender(client).Sync_RoomLeave(ctx, id, playerID, epoch, connection)` | `error` |
| `RoomClose` | `NewRoomCloseSender(client).Sync_RoomClose(ctx, id, playerID, epoch, connection)` | `error` |

handler 在 `game/handler/room_*.go`。`RoomView` 声明成 `//roost:nest durability=memory`：它在 Room 锁内只读，不取持久状态的回滚快照，不写 WAL。只有纯只读的查询才这样声明，会改状态的 handler 不要用 `durability=memory`。其余都是 `//roost:nest rollback=undo`，持久级别是缺省的 async。`RoomDisconnect` 只改不落库的在线标记，没有要提交的持久内容。

读成员快照要传那名成员当前的连接标识。

`game/modules/room` 里的服务端函数：

| 函数 | 作用 |
| --- | --- |
| `room.Open(ctx, registry, uniqueID, capacity) error` | 开一间空房 |
| `room.Disconnect(ctx, nestClient, roomID, playerID, epoch) (bool, error)` | 把席位标成断线 |
| `room.EntityID(roomID) (int64, error)` | 把房间唯一号换成 Room 的完整 Entity ID |
| `room.ConnectionKey(session) (string, error)` | 从服务端 Session 的 `ConnectionID()` 取连接标识 |
| `room.PresenceFromRegistry(registry) *Presence` | 取正在运行的断线订阅，诊断和测试用。没有登记时返回 nil |

## 自动标记断线

模块的 manager `NewRoomPresence`（`game/managers/room_presence.go`）在进程里维护一张登记表：哪名玩家的哪条连接坐在哪间房，代际是多少。实现是 `game/modules/room/room_presence.go` 的 `Presence`。

登记跟着事务提交走。`RoomJoin`、`RoomReconnect`、`RoomLeave`、`RoomClose` 的 handler 在组件成功后经 `nest.AfterCommit` 更新登记，回滚则不动。回包迟到，或者同步等待被取消（`ErrNestCanceled`，事务照样提交），登记都不会丢。

manager 订阅玩家接入层的连接关闭事件。登记过的连接关了，它在自己的后台协程里对那几间房调 `room.Disconnect`，带上登记时的代际。

有三种情况事件到不了，各有补法：

| 情况 | 补法 |
| --- | --- |
| 关闭事件丢了，比如接入层队列满 | 每 30 秒（`SweepInterval`）问一遍接入层，每条登记的连接还在不在 |
| 连接在 Join 提交之前就关了 | 登记时立刻问一次 |
| 进程重启 | 登记表只在内存里，重启后是空的。在线状态也不落库，全部席位本来就是断线 |

提交后的回调可能乱序，所以每个房间里每名玩家只记一条登记，并且只认更新的代际。旧代际迟到的登记不会覆盖新的。`RoomLeave` 只撤它离开的那一代和更旧的。撤掉的登记和关掉的房间会留 1 分钟的标记，用来挡迟到的旧登记。

断线调用失败时，留到下一轮补扫再试。连续 3 次失败就放弃这一条，记一条 Warn。

`Presence.Sweep()` 可以立刻补扫一遍，`Presence.Tracked()` 返回当前登记的连接与房间的对数，都是诊断用的。

一个进程只有一个正在运行的 `Presence`。启动时找不到 `nest` 客户端或玩家 TCP 接入，manager 会拒绝启动。

## 数据

模块自带实体 `Room`（`game/entities/room/entity.go`，类别是 World）和 `RoomDao`（`db/def/room.go`，集合 `room`）。

| 字段 | 内容 | 落库 |
| --- | --- | --- |
| `Capacity` | 容量。0 表示还没初始化 | 是 |
| `Closed` | 是否已关闭 | 是 |
| `HostID` | 房主的玩家号 | 是 |
| `EpochSeed` | 代际计数，只增不减 | 是 |
| `Seats` | 玩家号到 `RoomSeat{Slot, Epoch, Connection}` | 是 |
| `Online` | 玩家号到在线的连接 | 否 |

房间状态不走同步，所有字段都是 `nosync`。成员用 `RoomView` 读快照，`Connected` 由 `Online` 算出。连接标识不会出现在任何对外的快照里。

没有配置项。两个数是代码常量：

| 常量 | 值 | 位置 |
| --- | --- | --- |
| `MaxSeats` | 64 | `game/components/room/room.go` |
| `SweepInterval` | 30 秒 | `game/modules/room/room_presence.go` |

## 错误码

定义在 `internal/errors/room.go`。

| 码 | 含义 |
| --- | --- |
| `room_invalid` | 参数或操作不合法。比如房号或玩家号不是正数，容量不在 1 到 64，连接标识为空或过长，`RoomLeave` 的 `Epoch` 是 0，同一个房号换了容量再开 |
| `room_unopened` | 房间还没初始化 |
| `room_closed` | 房间已关闭 |
| `room_full` | 房间已满 |
| `room_not_member` | 玩家不在这间房里 |
| `room_stale_epoch` | 代际或连接对不上。`Authorize` 下也包括席位断线 |
| `room_not_host` | 不是房主却要关房 |

## 日志

| 级别 | 消息 | 字段 | 位置 |
| --- | --- | --- | --- |
| Info | `room: join completed` | `player_id`、`room_id`、`host_id` | `game/controllers/room.go` |
| Info | `room: reconnect completed` | `player_id`、`room_id` | `game/controllers/room.go` |
| Info | `room: leave completed` | `player_id`、`room_id` | `game/controllers/room.go` |
| Info | `room: close completed` | `player_id`、`room_id` | `game/controllers/room.go` |
| Info | `room: player disconnected` | `player_id`、`room_id`、`epoch` | `game/modules/room/room.go` |
| Debug | `room: open completed` | `room_id`、`capacity` | `game/modules/room/room.go` |
| Warn | `room presence: gave up marking a closed connection offline` | `room_id`、`player_id`、`epoch`、`err` | `game/modules/room/room_presence.go` |

成功日志在提交返回之后才写。同一个请求重发会重复记，不要拿它当流水。离开的日志里没有新房主。

请求因为内部错误失败时，控制器记一条 Error，消息是 `room join failed` 这一类。

## 和其他模块配合

- [matchroom](../matchroom/README.md)：监听 `event.RoomJoining`，只放名单里的玩家入房。
- [turn](../turn/README.md)：把回合玩法挂在 Room 上，用 `Authorize` 核对身份。
- [matchmaking](../matchmaking/README.md)：经 matchroom 开房，清匹配结果前核对房间已关。

本模块没有 `with/` 联动。

## 限制

- 模块不做匹配、邀请码、全服房间目录、观战席、踢人和掉线保留时长，不分配房号，重启后也不清理房间。这些由你的玩法来加，匹配可以装 matchmaking。
- 不限制一名玩家只能在一间房里。要限制就在你自己同时锁 Player 和 Room 的事务里加约束。
- 房间不广播，也不装 EntitySync 订阅。成员变化和上下线要让别人知道，由你的玩法在提交成功后自己推。
- 容量 1 到 64，一间房只有一个房主。大规模场景请用 scene 这类带视野的模块。
- 连接标识至多 128 字节。代际计数到 `MaxInt64` 之后不再分配，入房和重连返回 `room_invalid`。
- 已经关闭的房号不会再开。继续玩请开一间新房。
- 在线状态不落库。进程重启或房间冷加载后，全部席位都是断线，玩法看到的是全员断线。成员在新连接上发 `RoomReconnect`，带上次的 `Epoch`，才重新上线并能续局。
- 在同一个进程里用运维手段刷新，或者卸载再装载一间房，同样会清空在线状态。还连着的成员要换一条新连接再 `RoomReconnect`，在原连接上重发会被拒绝。
- 客户端丢了本地保存的 `Epoch` 就接管不了旧席位。需要这种恢复途径时，由业务另加受信的入口。
- 连接标识必须可信。直连 TCP 和 Gate 代理的 Session 都提供。自定义接入适配器要给每条物理连接一个唯一、不复用的标识，不要用账号的 SessionID 代替，否则旧连接能操作新席位。
- `Managers()` 里没有 `NewRoomPresence()` 时，连接登记什么都不做，连接断了房间不会知道。这时由业务自己调 `room.Disconnect`。
- 关闭事件丢失时，席位最多晚 30 秒才标成断线。断线调用连续失败 3 次后不再重试，只留一条 Warn。
- 一间房只属于一个 game 进程，不能跨节点接管或迁移。
- 整机掉电时，最后一小段已经回复客户端的席位变更可能丢失。进程崩溃不会丢已经回复的变更。
- 自带用例没有覆盖经真实 TCP 或 Gate 的断线，也没有覆盖真实进程被杀后的重启。上线前请在自己的环境里验证。

## 测试

```sh
roost module verify room
```

模块自带的用例使用真实的 Nest 引擎、生成的 Sender 和 lifecycle。提交器和接入层是替身，不经过 Mongo、Redis 和真实网络。

要在真实的 account、match、Gate、NATS、Mongo 和文件 WAL 上跑名单入房、重连、关闭和进程被杀后的恢复，用回合 PvP 配方的脚本：

```sh
ROOST_TURN_PVP_REAL=1 bash scripts/test-turn-pvp-generated.sh
```
