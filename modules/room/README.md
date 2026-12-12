# room

有限座位的持久业务房间。服务端开公开房或指定首位房主的邀请制房；成员能准备、查看、重连和离开，房主能邀请、踢人和关闭。匹配与广播可以独立组合，不依赖 team。

```sh
roost module add room
```

没有依赖。[matchroom](../matchroom/README.md) 和 [turn](../turn/README.md) 依赖它，装它们时会把它一起装上。[matchmaking](../matchmaking/README.md) 经 matchroom 用到它。

业务服务要有 `nest` Mod。模块带客户端协议和一个后台 manager，工程里还没有玩家 TCP 接入或 manager Mod 时，安装器会代办骨架。鉴权和启用监听仍然由你在工程里配置。

安装时分配实体号、组件号、消息号和错误码。模块自带两个实体：`Room` 是业务房间，`RoomInbox` 是按玩家号分开的邀请收件箱。实体包的 `lifecycle_gen.go` 由 `roost generate` 产出。

**开房资源保护（可选）**：为 Gate FPS 选择 [`reserved` 节点容量档](../../wiring/fpsroute/capacity.go) 后，开房要取得各 Gate 与 owner 的预算；新生成工程用 `room_node_capacity` 向房主区分“节点容量不足”和“业务房满员”。原项目不自动切换，不更改同步频率。

**FPS 业务房（可选）**：在 Game 注册 `roomrun.Config.FPS`，Gate 与后端登记相同协议组，客户端通过 `RoomAccess.RouteProfile` 协商。固定业务仍走 Game；开局、同连接切房主、原席重登和条件恢复见[接入与可执行验收](../../wiring/fpsroute/state_push_integration_test.go)。安装 room 本身不会自动运行 FPS owner，也不改造已有 Unity 客户端。

## 用法

### 开一间房

开房只有服务端入口，客户端开不了。在 Nest 事务之外调用：

```go
err := room.Open(ctx, registry, uniqueID, capacity)
```

`uniqueID` 是房间唯一号，由服务端分配，必须是正数，不能复用。`capacity` 是 1 到 64。

`Open` 先经生成的 lifecycle `GetOrCreate` 取到 Room 实体，再用 `RoomOpen` 写入容量。失败后用同一个号再调一次即可。同样的容量重复调用不会重置房间，换了容量会返回 `room_invalid`。已经关闭的房号不会再开，返回 `room_closed`。

旧 `Open` 默认公开，第一位成功加入的玩家成为房主。邀请制改调 `room.OpenInviteOnly(ctx, registry, uniqueID, capacity, hostID)`：第一次提交容量时即固定初始房主。仅这名玩家可用普通 `RoomJoin` 首入；重复开房不能更改模式或换掉指定人。没有客户端开房或修改初始房主的协议。

模块不分配房号。自己写分配器，或者装 [matchroom](../matchroom/README.md)，用它的 `_room_id_sequence`。

### 让玩家进出房间

操作者取自登录会话，连接取自服务端 Session；只有邀请或踢人的**目标**玩家号来自请求。

| 协议 | 请求字段 | 作用 |
| --- | --- | --- |
| `RoomJoin` | `RoomID` | 加入一间已开的房。同一玩家用同一条连接重发，不占第二席，也不换代际 |
| `RoomView` | `RoomID` | 成员用自己当前的连接读成员快照 |
| `RoomReconnect` | `RoomID`、`Epoch` | 换了连接之后接管自己的席位，见下一节 |
| `RoomLeave` | `RoomID`、`Epoch` | 退出自己的席位。已经不在座时重发也返回成功 |
| `RoomClose` | `RoomID`、`Epoch` | 当前房主用当前连接关闭房间，并清空成员 |
| `RoomInvite` | `RoomID, Epoch, TargetID` | 当前在线房主向另一名不在座的玩家签发邀请，不占座 |
| `RoomInvites` | 无 | 查询本人在本服收到的未过期邀请，不需要先知道房号 |
| `RoomAccept` | `RoomID, Token` | 用本人收件箱的邀请占座，成功后原子消耗邀请 |
| `RoomKick` | `RoomID, Epoch, TargetID, KickRef` | 房主按快照中的目标版本踢人，不能踢自己 |
| `RoomReady` | `RoomID, Epoch, Ready, Round` | 本人在当前等待轮次幂等设置准备位，不是翻转开关 |
| `RoomStart` | `RoomID, Epoch, Round, Mode` | 房主启动指定的**下一轮**；模式由服务端白名单决定 |
| `RoomAccess` | `RoomID, Epoch, Round, RouteProfile, ReplaceAdmission` | 当前在席连接领取本人在这一轮的 `Admission` JSON，不是全房广播。后两项只给会话路由玩法（例如 FPS）用：`RouteProfile` 是客户端协议清单里的组摘要，`ReplaceAdmission` 是恢复基线时要替换的上一次授权标识；其他玩法必须留空，否则请求被拒 |

所有应答都有 `Code` 和 `Reason`。`RoomJoin`、`RoomAccept`、`RoomReconnect`、`RoomView` 成功时还带 `Info`：

| `RoomInfo` 字段 | 内容 |
| --- | --- |
| `RoomID` | 房间唯一号 |
| `Capacity` | 容量 |
| `HostID` | 房主的玩家号 |
| `Epoch` | 请求者自己的代际。别人的代际不给 |
| `Seats` | 按座位号排序，展示 `PlayerID, Slot, Connected, Ready`；只在房主快照中附其他席位的 `KickRef` |
| `InviteOnly` | 是否邀请制 |
| `Round, RunState, RunMode` | 当前业务轮次、状态和模式。快照没有后端计划、路由或凭证 |

座位号 `Slot` 从 1 起算，新成员拿最小的空号。

房主退出后，由座位号最小的成员接任。最后一人离开，房间关闭。

每次席位变更是 Room 上的一笔事务。提交失败时座位、房主和代际一起回滚，不会提前回复成功。

### 邀请、踢人和准备

房主发 `RoomInvite` 后，目标玩家（可以当时离线）登录**同一业务服**，发 `RoomInvites{}`，按返回的 `RoomID, From, Token, Expires` 展示，再选一条发送 `RoomAccept`。邀请记录存在按玩家号分开的 `RoomInbox` DAO，随服落库，可查询；不是进程内通知、跨服投递或推送。每名收件人最多 128 间房的未过期记录，每间房只保留最后签发的一条，24 小时有效。过期不再列出，下次投递时清理。不挤掉未过期记录，箱满会告知房主。

邀请不是席位：普通 Join 不会自动接受。接受时房间和收件箱在同一 Nest 事务内核对目标、当前 token、有效期、房主任期、被踢围栏、`RoomJoining` 和容量；失败不消耗邀请，提交失败不占座。关房、房主换任、被踢会使原邀请失效；收件箱列出的是未过期的**通知**，最终以房间校验为准。接受回包丢失时，用同连接 `RoomJoin` 恢复已占席位。

踢人立即释放目标席位；即使在公开房，被踢者也不能普通 Join。房主须重新邀请，本人成功接受才解除限制。`KickRef` 绑定目标当前席位代际与轮次；目标重连、重新入座或房间进入下一轮后，拿旧快照发来的 kick 都会被拒。提交后只撤掉实际移除的旧代际的 Presence 登记。

`RoomReady.Round` 填最新 `RoomView.Round`，首次为 0。只有等待阶段（`RunState=0`）准许新增或释放席位、踢、邀请、接受、修改准备及关房。`1/2/3`（启动中/局内/结束中）仍可查看、同连接重取席位、断线和重连。新席位默认未准备；掉线和换连接都清除准备。开局要求房主在内的每个席位都在线且准备。

### 房主开局，成员入场，原房再玩

1. 成员先读 `RoomView`，对当前 `Round` 发 `RoomReady`。房主也要准备；所有已占席位都在线且已准备，人数达到所选玩法的 `MinPlayers` 即可，**不用坐满**。房主发 `RoomStart{RoomID, Epoch, Round: 当前轮+1, Mode}`。首次目标轮为 1；不知道是否成功时重试**原轮次、原模式**，不要递增。
2. `RunState` 为 `0 等待 → 1 启动中 → 2 局内 → 3 收尾中 → 0 等待`。冻结名单和计划先严格提交，再在锁外开后端。`1/2/3` 不允许换人，允许断线和换连接接管原席位。每个玩家在 `2` 向同一 Game 请求 `RoomAccess`。Relay 客户端使用自己收到的票直连 Relay，初始房主先连；物理客户端收到席位说明后沿同一 Gate/Game 连接发该玩法的输入。线上没有授予玩家自行选择 owner、刚体或其他人身份的接口。
3. 终局由可信玩法宿主处理，不开放玩家 `Finish` 协议。`info, err := room.RecoverRun(ctx, registry, roomID, round)` 可读回 Running 局的服务端身份；宿主用 `room.FinishRun(ctx, registry, roomID, round, info.Key)` 收尾。先拒绝新入场，确认实际后端已结束后，才回同一个业务房，保留房主、席号和成员，清空全员准备。**结束一局不是 `RoomClose`**。下一局必须重新准备，旧轮次、回执或票都不属于新局。
4. 关于掉回包：`RecoverRun` 在 `Starting` 用原计划重试，在 `Ending` 重试原局收尾；在 `Running` 读取代际，不会重新建世界。需要放弃 `Starting` 时，用返回的原局 `Key` 调 `FinishRun`。不能因为网络超时就清空房间。业务应保存待恢复的 `(roomID, round)` 并在结算、业务重试任务或运维入口调用；这里**没有自动结算、过期解锁或全服扫描器**。

**部署接线：** `roost module add room` 安装等待房和协议，不猜测玩法资产、真实账号或后端地址。要启用 `RoomStart`，在本业务 Game 先用 `cfg.Build(bus, managedLobby, accountResolver)` 构造后端目录，再用 `backends.Register(registry)` 发布；两步都检查错误，并启用 Room Presence；Relay 部署托管私房，物理部署登记玩法和 slot→body 映射。Game 接线、配置示例和恢复约束见 [三后端适配与部署](../../wiring/roomrun/README.md)。旧物理输入没有局号，**从一局物理玩法换到下一局必须换 Game 连接并 `RoomReconnect`，不用重新占座**，可在新连接上为新一局准备。Relay 只需按新局领新票，不需要为换 Relay 局重登 Game。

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

`apperrors` 是工程的 `internal/errors` 包。需要区分“执行新命令”和“重放已有回执”的玩法，可以把认证分成这两支：新命令走 `Authorize`，回执重放与查询走 `Member` 加连接比对。

### 限制谁能入房

缺省公开房在等待阶段允许已认证且未被踢的玩家加入未满的房。要增加名单、等级这类条件，在挂在 Room 上的组件或 Room 实体上监听 `event.RoomJoining{PlayerID}`：

```go
//roost:listen
func (c *Component) OnRoomJoining(ev event.RoomJoining) error {
	// 返回错误就拒绝入房，什么都不会写
	return nil
}
```

每次新增席位（普通 `Join` 或 `Accept`）都在同一事务里发布此事件，时机是基础准入校验之后、占座之前。重读现有席位不重复触发。监听只做检查，不改状态，不做 I/O。有多个监听时用 `//roost:listen priority=N` 排先后，数大的先执行。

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

`RoomSnapshot` 是脱离实体的值，还包含 `InviteOnly, Round, RunState, RunMode`；成员与房主能看到的内容与上面的 `RoomInfo` 对应。连接标识不在快照里。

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
| `RoomReady` | `NewRoomReadySender(client).Sync_RoomReady(ctx, id, playerID, epoch, connection, round, ready)` | `error` |
| `RoomInvite` | `NewRoomSeatsSender(client).MultiSync_RoomInvite(ctx, id, inboxID, hostID, epoch, connection)` | `error` |
| `RoomInvites` | `NewRoomSeatsSender(client).Sync_RoomInvites(ctx, inboxID)` | `([]pb.RoomInvitation, error)` |
| `RoomAccept` | `NewRoomSeatsSender(client).MultiSync_RoomAccept(ctx, id, inboxID, playerID, connection, token)` | `(view.RoomSnapshot, error)` |
| `RoomKick` | `NewRoomSeatsSender(client).Sync_RoomKick(ctx, id, hostID, epoch, connection, targetID, kickRef)` | `error` |

`inboxID` 是目标玩家 `RoomInbox` 的完整 Entity ID，不是房号；控制器预检房主之后，才经 lifecycle 确保收件箱存在。查询和接受使用已认证玩家自己的箱。

handler 在 `game/handler/room_*.go`。`RoomView` 声明成 `//roost:nest durability=memory`：它在 Room 锁内只读，不取持久状态的回滚快照，不写 WAL。只有纯只读的查询才这样声明，会改状态的 handler 不要用 `durability=memory`。`RoomInvites` 和发邀请的房主预检也只读。席位写操作用 `rollback=undo`；`RoomDisconnect` 同时清在线与准备，原席位未准备时没有持久事实要提交。

读成员快照要传那名成员当前的连接标识。

`game/modules/room` 里的服务端函数：

| 函数 | 作用 |
| --- | --- |
| `room.Open(ctx, registry, uniqueID, capacity) error` | 开一间公开空房 |
| `room.OpenInviteOnly(ctx, registry, uniqueID, capacity, hostID) error` | 开一间指定首位房主的邀请制空房 |
| `room.Disconnect(ctx, nestClient, roomID, playerID, epoch) (bool, error)` | 把席位标成断线 |
| `room.EntityID(roomID) (int64, error)` | 把房间唯一号换成 Room 的完整 Entity ID |
| `room.ConnectionKey(session) (string, error)` | 从服务端 Session 的 `ConnectionID()` 取连接标识 |
| `room.PresenceFromRegistry(registry) *Presence` | 取正在运行的断线订阅，诊断和测试用。没有登记时返回 nil |

## 自动标记断线

模块的 manager `NewRoomPresence`（`game/managers/room_presence.go`）在进程里维护一张登记表：哪名玩家的哪条连接坐在哪间房，代际是多少。实现是 `game/modules/room/room_presence.go` 的 `Presence`。

登记跟着事务提交走。`RoomJoin`、`RoomAccept`、`RoomReconnect`、`RoomKick`、`RoomLeave`、`RoomClose` 的 handler 在组件成功后经 `nest.AfterCommit` 更新登记，回滚则不动。回包迟到，或者同步等待被取消（`ErrNestCanceled`，事务照样提交），登记都不会丢。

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

模块自带实体 `Room`（`game/entities/room/entity.go`，类别是 World）和 `RoomDao`（`db/def/room.go`，集合 `room`），以及实体 `RoomInbox`（`game/entities/room_inbox/entity.go`，类别是 World）和 `RoomInboxDao`（`db/def/room_inbox.go`，集合 `room_inbox`，按服分库）。下表是 `RoomDao` 的字段。

| 字段 | 内容 | 落库 |
| --- | --- | --- |
| `Capacity` | 容量。0 表示还没初始化 | 是 |
| `Closed` | 是否已关闭 | 是 |
| `HostID` | 房主的玩家号 | 是 |
| `EpochSeed` | 代际计数，只增不减 | 是 |
| `Seats` | 玩家号到 `RoomSeat{Slot, Epoch, Connection, Ready}` | 是 |
| `InitialHost, HostTerm, Kicked` | 邀请制初始房主、房主任期和踢出后的准入围栏 | 是 |
| `Online` | 玩家号到在线的连接 | 否 |
| `RunState, Round, RunMode` | 阶段、已接受的绝对轮次、玩法键 | 是 |
| `RunPlan, RunRoute, RunNonce` | 只供可信服务端恢复与结算；不进成员快照 | 是 |

`RoomInboxDao` 只有一个字段 `Offers`：房号到最后一份邀请 `RoomInboxOffer{From, Term, Issued, Token, Expires}`，落库、不同步。

房间状态不走同步，所有字段都是 `nosync`。成员用 `RoomView` 读快照，`Connected` 由 `Online` 算出。连接标识不会出现在任何对外的快照里。

等待房本身没有 YAML 配置项；开局模式由部署注册的后端目录提供。两个等待房参数是代码常量：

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
| `room_not_host` | 房主专属操作被拒 |
| `room_invite_required` | 需要当前房主的新邀请，或邀请无效 |
| `room_inbox_full` | 收件人的本服邀请箱已满 |
| `room_not_waiting` | 房间名单已冻结，或准备请求不属于当前等待轮次 |
| `room_route_fence_pending` | 会话路由玩法的 `RoomAccess`：Gate 要先回收这条连接上被复用的旧短号，客户端回执还没到。保持连接继续读包，稍后用同一轮重发 `RoomAccess`，不要重开房 |
| `room_node_capacity` | 开局时选用了预留容量档，Gate 或 owner 节点的预算不够。和业务房满员（`room_full`）不是一回事；原计划保留，可以同轮重试或收尾 |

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

同时安装 matchroom 时，`with/matchroom` 添加实际名单拒绝邀请占座的验证用例。

## 测试

```sh
roost module verify room
```

模块自带的用例使用真实的 Nest 引擎、生成的 Sender 和 lifecycle，存储提交器和玩家接入层使用内存模拟，不经过 Mongo、Redis、真实 TCP/Gate 和进程重启。

在仓库根目录，可以从新生成的工程复跑开局纵切。需要本机 Go、protoc、Python 3、NATS、etcd、Redis、原生 PhysX 和 Jolt 原生桥，使用本轮专用的回环服务；预先认证的测试绑定不代表已验某个线上渠道。

```sh
ROOST_JOLT_ENV=/path/to/jolt/env.sh bash scripts/test-room-rounds.sh
```

同一业务房完成 Relay、PhysX、Jolt 各两局；核对双向 TCP 消息或双方原生刚体位移，每局保留原人原席、清准备，旧票或旧成员失效。业务存储提交器是夹具，不经过 Mongo，也不演练进程重启恢复。

要在真实的 account、match、Gate、NATS、Mongo 和文件 WAL 上验证名单入房、重连、关闭和进程重启恢复，可用回合 PvP 配方的脚本：

```sh
ROOST_TURN_PVP_REAL=1 bash scripts/test-turn-pvp-generated.sh
```

## 限制

- 不做匹配、通用邀请码、全服房间目录、观战席、掉线保留时长、房号分配和重启清理；这些由玩法或上层模块提供（匹配可装 [matchmaking](../matchmaking/README.md)）。
- 不限制一名玩家只能在一间房里；需要互斥请在同时锁住 Player 和 Room 的事务中加约束。
- 不广播也不装 EntitySync 订阅，成员变化和上下线需要玩法在提交成功后自行推送。
- 单房容量固定在 1 到 64 之间且只有一个房主，大规模场景请用 [scene](../scene/README.md) 这类带视野的模块。
- 连接标识至多 128 字节；代际计数达到 `MaxInt64` 后不再分配，入房与重连返回 `room_invalid`。
- `RoomClose` 关闭的房号不会重开；要原房再玩请结束当前**局**，不要关闭业务房。
- 工程已安装的旧模块不会因升级 core 自动改写。迁移请在副本合并模板，保留本工程已经分配的协议号、错误码、实体 Kind 和存储键，为新增项分配空号；以该工程生成的 SDK 为准，不把另一份新工程的号表覆盖进旧客户端。
- 在线状态不落库：进程重启、房间冷加载或同一进程内运维刷新/重载后，全部席位变为断线，成员须在新连接上携带原 `Epoch` 发 `RoomReconnect` 恢复（在原连接上重发会被拒绝）。
- 客户端丢掉本地保存的 `Epoch` 就无法接管旧席位，需要找回途径请另加受信入口。
- 连接标识必须由服务端接入层为每条物理连接生成唯一、不复用的值（直连 TCP 和 Gate 代理的 Session 已满足）；自定义接入适配器不要用账号 SessionID 代替，否则旧连接能操作新席位。
- `Managers()` 里未登记 `NewRoomPresence()` 时，连接断开不会自动标记断线，需业务自行调用 `room.Disconnect`；关闭事件丢失时，最多延后 30 秒由补扫发现，断线调用连续失败 3 次后放弃并记 Warn。
- 房间归属单个 game 进程，不能跨节点接管或迁移。
- 整机掉电时，最后一个组提交间隔内已回复客户端的席位变更可能丢失；单进程崩溃不会丢失已回复的变更。
