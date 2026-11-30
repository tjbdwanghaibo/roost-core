# turn

在一间房里让玩家按固定顺序轮流行动。开局时把在座的人按座位排成名单，之后依次轮到每个人。轮到的人自己结束回合，或者到了期限由持久定时器替他跳过。

它只回答两件事：现在轮到谁，这条命令算不算数。出牌、伤害、胜负这些玩法动作由你自己加。适合两人以上、一人一回合的回合制对局。

```sh
roost module add turn
```

turn 依赖 room 模块和 nest Mod，装 turn 时会把 room 一起装上。组件挂在 room 的 Room 实体上。Room 还没有持久定时器时，安装器会补一套；已经有了就复用。配方 `turn-pvp` 用它做双人回合对战，别的模块不依赖它。

## 打一局

1. 服务端用 room 的 `game/modules/room.Open` 开房。
2. 每个玩家发 `RoomJoin` 入座，记下应答里自己的 `Epoch`。
3. 房主发 `TurnStart`，带上每回合时长和总回合数。
4. 当前行动者发 `TurnEnd` 结束自己的回合，下一个人接着行动。
5. 任何成员随时发 `TurnView` 查看局面。

模块不推送“轮到谁了”。客户端靠 `TurnView` 和每条应答里的 `Info` 获知局面。

## 客户端协议

协议定义在 `protocol/def/turn.go`。操作人和连接身份都取自登录会话，请求里不带玩家号。`Epoch` 是玩家在 room 里拿到的席位代际。

| 协议 | 请求 | 作用 |
| --- | --- | --- |
| `TurnStart` | `TurnStartRequest{RoomID, Epoch, TurnMillis, MaxTurns}` | 房主开局。用相同规则重发只返回当前局面，不会重新开局 |
| `TurnEnd` | `TurnEndRequest{RoomID, Epoch, Round, Sequence}` | 当前行动者结束回合。回合交给下一个人，期限从这一刻重新计时 |
| `TurnView` | `TurnViewRequest{RoomID, Epoch}` | 读当前局面 |

三条应答的形状相同：`{Code, Reason, Info}`，`Info` 的类型是 `TurnInfo`。

| `TurnInfo` 字段 | 含义 |
| --- | --- |
| `Status` | 0 等待开局，1 进行中，2 已结束 |
| `Round` | 当前回合号，从 1 开始 |
| `ActorID` | 当前行动者的玩家号。不在进行中时为 0 |
| `Deadline` | 本回合期限，服务器业务时间的 Unix 毫秒。客户端倒计时不决定是否到期 |
| `MaxTurns` | 总回合数 |
| `TurnMillis` | 每回合时长，毫秒 |
| `Timeouts` | 累计超时次数 |
| `Sequence` | 请求者自己最后一条成功命令的序号 |
| `Players` | 开局时的固定名单 |

### 命令序号

`TurnEnd` 的 `Sequence` 是每个玩家自己的成功命令号。第一条是 1，之后每次加 1。下一条该用的号是 `Info.Sequence + 1`。`Round` 要等于当前回合号。

没收到应答时，原样重发同一条命令。如果它其实已经成功，服务端认出这是最后一条成功命令的重发，返回当前局面，不会再推进一回合。

## 在服务端调用

组件是 Room 上的 `turn.Component`，类型号 `turn.CompTypeTurn`，代码在 `game/components/turn/turn.go`，对外接口是 `view.Turn`。在 Room 的 Nest handler 里把目标参数声明成 `view.ITurnEntity`，通过 `Turn()` 拿到组件。同一笔里还要用别的组件时，声明成 `view.RoomEntity`。所有方法只能在 Nest 锁住 Room 时调用。

| 方法 | 作用 |
| --- | --- |
| `Start(playerID, epoch, connection, turnMillis, maxTurns) (TurnSnapshot, error)` | 开局 |
| `CheckEnd(playerID, epoch, connection, round, sequence) (replay bool, err error)` | 只检查，不推进。`replay` 为真表示这是最后一条成功命令的重发 |
| `End(playerID, epoch, connection, round, sequence) (TurnSnapshot, error)` | 先调 `CheckEnd`，再记下序号、换定时器、推进一回合 |
| `View(playerID, epoch, connection) (TurnSnapshot, error)` | 读当前局面 |

四个方法都先经过 room 的 `Room().Authorize(playerID, epoch, connection)`，核对成员资格、连接身份和在线状态。它的错误原样返回，比如 `room_stale_epoch`。

模块自带三个 Nest handler，在 `game/handler/` 下：

| handler | 声明 | 说明 |
| --- | --- | --- |
| `handlerTurnStart` | `//roost:nest rollback=undo` | 写事务，提交后才回复 |
| `handlerTurnEnd` | `//roost:nest rollback=undo` | 写事务，提交后才回复 |
| `handlerTurnView` | `//roost:nest durability=memory` | 在 Room 锁内只读，不取持久状态的回滚快照，不写 WAL |

两个写事务的持久级别是缺省的 async。裸 `//roost:nest` 的缺省是 state / async，和 `durability=memory` 不是一回事。只有纯只读的查询才声明 `durability=memory`，推进回合、写序号的 handler 要保持写事务声明。

客户端协议由 `game/controllers/turn.go` 的 `HandleTurnStart`、`HandleTurnEnd`、`HandleTurnView` 接进来，再经生成的 Sender 调到 handler。在事务之外读局面也用 Sender：

```go
snapshot, err := syncsender.NewTurnViewSender(client).Sync_TurnView(ctx, roomEntityID, playerID, epoch, connection)
```

结束回合的 Sender 是 `syncsender.NewTurnEndSender(client).Sync_TurnEnd(ctx, roomEntityID, playerID, epoch, connection, round, sequence)`。

## 接上游戏动作

模块没有“回合开始”“回合结束”“对局结束”这类钩子。要让玩家在回合里出牌或攻击，自己加一条协议和一个 Room 的 Nest handler，在同一笔事务里按这个顺序写：

```go
replayed, err := target.Turn().CheckEnd(playerID, epoch, connection, round, sequence)
if err != nil {
	return err
}
if replayed {
	return nil // 这条动作已经成功过，不能再执行一次
}
// 校验并修改本局的玩法状态。失败直接返回，随事务回滚。
_, err = target.Turn().End(playerID, epoch, connection, round, sequence)
return err
```

几点要注意：

- 玩法状态放在 Room 上你自己的 DAO 字段里。玩法结果、命令序号、下一回合和定时器在同一笔事务里提交。
- 奖励要发给别的实体时，把那个实体显式声明进事务。不要在快池的 worker 里同步等另一个 Nest 请求。
- 要推送时，从已经提交的结果接一个提交后的动作。不要在锁内做网络 I/O。

## 回合超时

开局时和每次主动结束回合时，组件在 Room 的实体定时器上建一个 `TurnDeadline` 节点。到期时，定时器回调在 Room 的 Nest 事务里调组件的 `OnDeadline`。它把超时次数加一、推进一回合、续上下一个期限，三件事在同一笔事务里提交。提交被拒时一起回滚，下次触发仍处理原来那一回合。

`OnDeadline` 只在节点号和期限都对得上时才处理。玩家主动结束回合时已经换了新节点，所以旧节点迟到的投递不会吃掉新回合。

超时的回调代码在 `game/entities/room/turn_timers.go`：

| 名字 | 作用 |
| --- | --- |
| `TurnDeadline` | 定时器类型号常量 |
| `registerTurnTimers(handlers)` | 登记回调。安装器把它加进 Room 的定时器登记函数 |
| `ArmTurnDeadline(at time.Time) int64` | 在 `at` 建一个期限节点，返回节点号，0 表示没建成 |
| `CancelTurnDeadline(id int64)` | 删掉期限节点。节点已经不在时什么也不做 |

后两个是 `view.TurnHolder` 要求 Room 实现的宿主方法。

## 对局何时结束

- 打满 `MaxTurns` 回合。
- 房间被关闭。
- 名单里仍在座的人不足两人。

后两种情况要到下一次推进时才会发现，最晚等到当前期限到达。结束后 `Status` 为 2，`ActorID` 为 0，不再有期限。

## 改规则

| 想做的事 | 改哪里 |
| --- | --- |
| 收窄每回合时长或总回合数 | `game/components/turn/turn.go` 里 `Start` 的范围判断 |
| 超时时做别的事，比如扣分、托管 | 同一文件的 `OnDeadline`，仍在同一笔事务里执行 |

缺省范围是每回合 1000 到 3600000 毫秒（1 秒到 1 小时），总回合数 1 到 10000。没有配置表。

**不要改**这三样：`TurnDeadline` 的类型号，`TurnState` 的 store 键，`OnDeadline` 里“节点号和期限都对得上才处理”的判断。类型号和持久节点、store 键和已落库的数据都是对应好的契约。最后那个判断防止旧的定时器投递消费新回合。

## 定时器怎么装上的

清单里写了 `timer_types: [TurnDeadline]`。安装时：

- 安装器在 Room 实体的范围内分配一个类型号，写进 `roost.yaml` 的 `timers.room.types`，并在已安装记录里记下归属。
- 已有的显式 int32 常量、iota、直接登记的常量实参和分配记录都算占用。删掉源码不会回收记录里的号。
- 定时器登记表没法静态解析，或者被交给外部代码时，安装会失败。先把登记整理好再装。
- 模板里的定时器组件名是占位的，安装时换成工程实际的组件名，不一定叫 Timer。
- 定时器组件构造时只登记回调，不读还没构造好的 Turn 组件。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `RoomDao.Turn`（`TurnState{Status, Round, Active, MaxTurns, TurnMillis, Deadline, TimerID, Players, Timeouts}`） | 本局的回合状态 | 是 | 否 |
| `TurnState.Players` 的每一项（`TurnPlayer{PlayerID, Sequence, LastRound}`） | 名单里每个玩家最后一条成功命令的序号和回合 | 是 | 否 |

此外还有 Room 实体定时器里的一个持久节点。客户端只能通过协议应答里的 `Info` 看到局面。

## 错误码

| 码 | 含义 |
| --- | --- |
| `turn_invalid` | 规则超出范围、重发时换了规则，或者在座不足两人 |
| `turn_not_running` | 对局不在进行中 |
| `turn_not_actor` | 不是当前行动者、回合号不对，或者不在名单里 |
| `turn_sequence` | 序号跳号、用了旧号，或者同一个序号配了不同回合 |
| `turn_expired` | 已经到期，等定时器推进 |

成员和连接校验的错误来自 room，比如 `room_stale_epoch`、`room_not_host`。只有房主能开局，别人开局会得到 `room_not_host`。

## 日志

开局成功时，以及 `TurnEnd` 的应答显示对局已结束时，各记一条，用 `slog.InfoContext`，代码在 `game/controllers/turn.go`。每回合推进和超时回调不记，所以因超时结束的对局没有结束日志。日志只在提交返回后写，重发的确认会重复记，不能当资产流水用。

## 借鉴到别的回合模型

有些玩法不适合直接用它：实时或帧同步、所有人同时提交的回合（比如自走棋的准备阶段）、名单会变的回合制、需要观战推送的对局。这时可以借鉴它的三个做法：

- 每人一个连续的命令号，最后一条可以安全重发。
- 定时器投递同时核对节点号和期限，旧投递不会消费新回合。
- 先 `CheckEnd`，再改玩法状态，最后 `End`，三步在一笔事务里。

## 测试

```sh
roost module verify turn
```

在装好模块的工程里运行。用例使用真实的 Nest 引擎和生成的代码，存储用内存替身，不经过真实的 TCP、Gate、MongoDB 和 WAL。定时器用生成的 Tick handler 和可控的测试时钟驱动，不靠 sleep。

## 限制

- 没有任何默认玩法。伤害、出牌、移动、奖励、胜负都要自己写。
- 没有自动广播。轮到谁要靠客户端查 `TurnView`，或者由工程自己在提交后推送。
- 不支持同时行动、抢答和多阶段回合。
- `MaxTurns` 数的是总回合，每个玩家行动一次算一回合。两人、`MaxTurns=2` 时各行动一次就结束。
- 名单在开局时定下，之后不变。中途加入的人只能 `TurnView`，不能行动。离开的人在后续推进时被跳过，同一个人重新加入还在名单里。
- 一个房间只能开一局。结束后不能在同一个房间号上再开，要开新房。
- 每个玩家只记最后一条成功命令。更早的命令、跳号、同序号配不同回合都会被拒绝。
- 模块只为“不带内容的结束回合”判重。你给命令加了动作内容时，要自己把动作内容或它的摘要和序号绑在一起记下。
- 重发也要过成员和连接校验。旧连接即使带着正确的序号也会被拒绝，要先 `RoomReconnect` 再重发。
- 断线不踢人，也不代打。断线的行动者只会等到期限被跳过。
- 行动和查看都要求本人在线。进程重启或房间重新装载后全部席位都是断线，成员要在新连接上发 `RoomReconnect` 才能继续。
- room 只自动标记和房间在同一个进程里的连接断线。房间和连接不在同一个 game 进程，或者 `Managers()` 里没有 `NewRoomPresence()` 时，要自己调 `room.Disconnect`。
- 超时不追帧。定时器迟到或房间离线很久，也只推进一回合，新期限从实际触发的时刻算起。
- 期限不会主动加载已经卸载的房间。房间下次正常加载时补触发一次。
- 恰好在期限那一刻到达的 `TurnEnd` 会得到 `turn_expired`。客户端应等定时器推进后再看局面。
- 房间关闭或人数不足要到下一次推进才结束对局，最晚等一个期限。
- 房间在哪个进程，回合就在哪个进程。没有跨机接管。
