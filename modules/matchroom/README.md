# matchroom

把一次成局交给一间固定名单的房间。匹配逻辑得出“这一局是这些人”之后调它：它按成局身份（**MatchID**）持久地保留一个房号，开出一间容量等于人数的 `room`，并把名单写进房间。此后只有名单里的人进得了这间房。同一个 MatchID 不论移交多少次，得到的都是同一间房。

```sh
roost module add matchroom
```

依赖 room，安装时会一起装上。matchmaking 依赖本模块，要现成的匹配就直接装 matchmaking。

业务服务要有 `nest` 和 `mongo` 两个 Mod，进程要有正数的 `sid`。缺任何一样，`matchroom.FromRegistry` 会返回错误。

## 用法

### 开一间匹配房

拿到可信的成局身份和核实过的玩家号之后，在 Nest 事务之外调用：

```go
rooms, err := matchroom.FromRegistry(registry)                     // 取 *matchroom.Rooms
roomID, err := rooms.Open(ctx, matchID, []int64{playerA, playerB}) // 返回房间唯一号
```

`Open` 会等待 Mongo 和 Nest，所以不要在 handler 里调。它依次做这几件事：

1. 读 `_match_rooms` 里这个 MatchID 的映射。已经有就直接用。
2. 没有映射时，从 `_room_id_sequence` 原子取一个房号，再插入映射。并发插入时，输的一方改读赢家写下的那一行。
3. 经 room 的 lifecycle `GetOrCreate` 取到 Room 实体，再用 `MatchroomOpen` 把容量和名单在一笔事务里写进去。

返回成功时，名单与容量已经提交到 Room。把返回的房号发给成员，由他们自己入房。

参数要满足下面的规则，否则 `Open` 直接返回错误，不取房号。

| 参数 | 规则 |
| --- | --- |
| `matchID` | 非空，至多 128 字节 |
| `members` | 2 到 64 人（room 的 `MaxSeats`）。玩家号必须是正数，不能重复。传入顺序不影响结果，名单按玩家号排序后保存 |

### 失败后重试

`Open` 失败后，用同样的参数再调一次即可。

房号保留成功而 Room 还没初始化，是可以恢复的中间态。再调一次 `Open` 会用同一个房号把开房补齐。计数器或映射写成功并不说明房已经开好，只有 `Open` 返回成功才算。

同一局重复移交不会重置席位和代际。房间已经关闭时，`Open` 只确认这是原来那一局并返回原房号，不会重开。

### 让成员入房

模块没有客户端协议，也不替成员入房。成员用 room 的 `RoomJoin` 加入，之后的查看、重连、离开也都走 room 的协议，见 [room](../room/README.md)。

名单之外的玩家发 `RoomJoin` 会被拒绝，错误码是 room 的 `room_not_member`。这个检查在 Room 的入房事务里，被拒的请求不占座。

名单不可变。成员离开或断线后，资格不会让给别人。名单里的人掉线后仍然可以入房和重连。

### 入房时加别的限制

在你自己的 Room 组件上监听 `event.RoomJoining`，返回错误就拒绝入房。不要去改 `game/components/matchroom/matchroom.go` 里的名单检查。

### 房间关闭后再做事

清匹配状态、结算这类要等房间关了才能做的事，在 Room 的 handler 里用 `Closed` 核对：

```go
closed := target.Matchroom().Closed(matchID)
```

handler 的目标参数声明成 `view.IMatchroomEntity`。只有这间房记录的 MatchID 等于传入的 `matchID`，并且房间已经关闭，才返回 `true`。

## 对外接口

### 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `game/modules/matchroom/matchroom.go` | 服务端入口 `FromRegistry`、`Rooms.Open`，类型 `Binding` |
| `game/handler/matchroom_open.go` | Nest handler `MatchroomOpen` |
| `game/components/matchroom/matchroom.go` | Room 上的 Matchroom 组件、类型号 `matchroom.CompTypeMatchroom`、工厂登记、`OnRoomJoining` 监听 |
| `game/view/component_matchroom.go` | 组件对外接口 `view.Matchroom` 和 `view.MatchroomHolder` |
| `db/def/matchroom.go` | 状态类型 `MatchroomState` |

### 服务端入口

都在 Nest 事务之外调用。

| 入口 | 作用 |
| --- | --- |
| `matchroom.FromRegistry(registry *app.Registry) (*Rooms, error)` | 取 `*Rooms`。registry 里缺 Nest、Mongo、Room 的 lifecycle，或者 `sid` 不是正数时返回错误 |
| `(*Rooms).Open(ctx context.Context, matchID string, members []int64) (int64, error)` | 移交一局，返回房间唯一号。可以用同样的参数重试 |
| `Binding{MatchID, RoomID, SID, Members}` | 持久映射的一行 |

### Nest handler

| handler | 参数 | 事务声明 | 说明 |
| --- | --- | --- | --- |
| `MatchroomOpen` | `matchID string, members []int64` | `rollback=undo`，持久级别取缺省的 async | 目标参数是生成的 `view.IMatchroomEntity`。`Open` 经生成的 Sender 调它 |

`Rooms.Open` 内部是这样调它的，第二个参数是 Room 的完整 Entity ID：

```go
err := syncsender.NewMatchroomOpenSender(client).Sync_MatchroomOpen(ctx, roomEntityID, matchID, members)
```

直接调这个 Sender 不会写房号映射。正常开房请用 `Rooms.Open`。

### 组件方法

组件挂在 Room 上，通过 `Matchroom()` 拿到。只能在持有 Room 锁的 handler 里调用。

| 方法 | 作用 |
| --- | --- |
| `Open(matchID string, members []int64) error` | 把房间开成这一局的匹配房，容量等于人数。同一局重复调用不重置席位与代际 |
| `Closed(matchID string) bool` | 这一局的房关了没有。给可信的服务端流程核对用 |

### 事件

模块自己不发布事件。它的组件监听 room 的拦截事件 `event.RoomJoining`，监听方法是 `OnRoomJoining`，标了 `//roost:listen`。房间有 MatchID 时，名单之外的玩家入房被拒。没有 MatchID 的普通房不受影响。

### 协议和配置

没有客户端协议，没有配置表和配置键。

## 数据

| 位置 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `RoomDao.Matchroom`（`MatchroomState{MatchID, Members}`） | 这间房属于哪一局，以及准入名单 | 是 | 否 |
| Mongo 集合 `_match_rooms` | MatchID 到房号的映射。`_id` 是 MatchID，另存 RoomID、SID 和排好序的完整名单 | 是 | 否 |
| Mongo 集合 `_room_id_sequence` | 房号计数器，文档 `_id: "room"` | 是 | 否 |

两个集合和 Room 放在同一个物理库里。房号允许跳号，不复用。

## 错误

模块没有自己的错误码。组件拒绝时用 room 的错误码：

| 码 | 什么时候出现 |
| --- | --- |
| `room_invalid` | `matchID` 或名单不合规。同一间房换了 MatchID 或名单。房间是已经开过的普通房 |
| `room_not_member` | 名单之外的玩家入房 |
| `room_closed` | 房间已经关闭，但既没有记录成局身份，也从没开过 |

`FromRegistry` 和 `Rooms.Open` 自己的拒绝是不带业务码的普通错误：

| 错误文本 | 含义 |
| --- | --- |
| `matchroom: invalid handoff` | `matchID` 为空或超过 128 字节，或者人数不在 2 到 64 之间 |
| `matchroom: invalid roster` | 名单里有重复或非正数的玩家号 |
| `matchroom: conflicting handoff` | 这个 MatchID 已经有映射，但它记的 sid 或名单和这次不一样 |
| `matchroom: room counter exhausted` | 房号计数器超出了可用范围 |
| `matchroom: registry required` | 传给 `FromRegistry` 的 registry 是 nil |
| `matchroom: nest unavailable` | 没有 `nest` Mod |
| `matchroom: mongo unavailable` | 没有 `mongo` Mod |
| `matchroom: positive sid required` | 进程的 `sid` 不是正数 |

## 日志

日志在 `game/modules/matchroom/matchroom.go` 里。

| 级别 | 消息 | 字段 |
| --- | --- | --- |
| Debug | `matchroom: handoff confirmed` | `match_id`、`room_id`、`members`、`sid` |
| Warn | `matchroom: conflicting handoff` | `match_id`、`room_id`、`sid` |

确认日志在提交返回之后才写。同一局重复移交会重复记这一条，不要拿它当流水。

## 和其他模块配合

- room：本模块开的就是 room 的房间。席位、房主、断线保座、重连用的 `Epoch` 和连接校验都是 room 的行为，本模块没有另做一套。
- matchmaking：成局后调 `Open`。清匹配结果前，它用自己的 handler `MatchRoomClosed` 经 `Closed` 核对房间已关。见 [matchmaking](../matchmaking/README.md)。

本模块没有 `with/` 联动。

## 限制

- 模块只做移交。匹配、通知成员、替成员入房都要你自己做，或者装 matchmaking。
- 名单开房后不能改，也不能补位。需要中途加人或观战席的房间，请自己写，可以借鉴这里“外部身份到本地资源号”的持久映射写法：唯一键插入定胜负，取号和初始化分开，各自可以重试。
- 只在拥有这间 Room 的那个 game 进程里有效，不能跨进程接管或迁移。同一个 MatchID 在另一个 `sid` 上再来，或者带着不同的名单再来，会被拒绝并返回 `matchroom: conflicting handoff`。
- 已经开过的普通房不能改造成匹配房。要匹配房就从 `Open` 开始。
- `_match_rooms` 没有 TTL，映射不会自动清理。清理前先确认没有还会重放这个 MatchID 的业务。
- 工程里别的代码如果直接调 `room.Open` 自己分配房号，要用同一个 `_room_id_sequence`，或者用确定不会重叠的号段，否则会撞号。
- 房间不限制一名玩家只能在一间房里。同一名玩家出现在两局的名单里时，两间房他都进得去，要限制就在匹配那一侧保证。
- 房间不广播。成员上下线、进出要让别人知道，由你的玩法在提交成功后自己推。
- 掉线后席位一直保留，没有保留时长，也不会自动踢人。要超时踢人或托管，由你的玩法自己加。
- 在线状态不落库。进程重启或房间重新装载后，所有席位都是断线，成员要用 `RoomReconnect` 重新上线。
- 自动标记断线只覆盖本进程的连接，并且要求 `Managers()` 里登记了 room 的 `NewRoomPresence()`。连接不在这个 game 进程上，或者没有登记时，由业务自己调 `room.Disconnect`。
- 自带用例里的 Mongo 是内存替身 mongotest，没有覆盖真实 Mongo 的故障恢复，也没有覆盖跨进程的情形。上线前请在自己的环境里验证。

## 测试

```sh
roost module verify matchroom
```
