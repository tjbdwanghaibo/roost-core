# matchmaking

让玩家在自己所在的 game 服排队匹配，单人排或者队长带着整支队伍排都行。模块通过托管的 match 服务配对，成局后用 matchroom 开一间固定名单的房间，再把房号写回每名成员的档。排队意图是落库的：断线、回包丢失、进程重启之后，客户端发一次查询就能把同一次排队接着做完。

```sh
roost module add matchmaking
```

依赖 team 和 matchroom。安装时会把它们连同它们依赖的 facebook、room 一起装上。安装器还会在 `roost.yaml` 里声明托管的 match 服务，并把 `match` 加进业务服务的 `uses`。没有别的模块依赖它。用 `-recipe turn-pvp` 或 `-template game-demo` 建的工程已经带着它。

业务服务要先有 `nest` Mod，没有的话安装器会给出要执行的命令。进程要有正数的 `sid`，否则模块启动时 `Start` 返回错误。玩家 TCP 接入没有的话，安装器会代为加上。

## 用法

### 排一次队

客户端先完成 `EnterGame`，然后：

1. 发 `MatchStatus{}`，拿到自己当前的 `Sequence`。
2. 发 `MatchEnqueue{Sequence: 当前值 + 1}`。应答里的 `Key` 标识这一次排队。
3. 每 500 毫秒左右发一次 `MatchStatus` 轮询。模块不推送匹配结果。
4. `Phase` 变成 `matched` 后，应答带着 `RoomID` 和 `MatchID`。用 room 的 `RoomJoin` 入房。模块只开房，不替玩家入房。
5. 房间关闭后发 `MatchClear{Key}` 清掉这次结果，之后才能排下一次。

`MatchEnqueue` 没收到应答时，用原来的 `Sequence` 重发，不要加一。

### 整队排队

先用 team 的 `TeamCreate`、`TeamInvite`、`TeamAccept` 组好队，再由队长发 `MatchEnqueue{Sequence, Team: true}`。队伍的名单从这一刻起冻结，到这次排队成局、取消或过期之后才解除。

全部成员必须驻留在本进程，队伍记录的 sid 也都是本服，否则返回 `matchmaking_busy`。发起人不在队伍里返回 `team_missing`，不是队长返回 `team_not_leader`。

每名成员都可以用 `MatchStatus` 查到同一个 `Key` 和结果，入房和清理各做各的。

### 取消排队

带着当前的 `Key` 发 `MatchCancel{Key}`。取消和成局谁先谁后，由 match 服务的原子 Cancel 和 Commit 决定，所以要看应答里的 `Phase`：

- `cancelled`：取消成功。
- `matched`：成局在先，按成局处理。
- `expired`：取消前票已经过期，或者从没绑上票的意图已经超过 60 秒。
- `cancelling`：还没有结论，继续用 `MatchStatus` 轮询。

### 清掉结束的排队

排队结束后状态会一直留着，直到客户端发 `MatchClear{Key}`。留着的时候不能再排队，也不能建队或入队。

`cancelled` 和 `expired` 可以直接清。`matched` 要等房间关闭之后才能清，也就是房主发了 `RoomClose`，或者最后一名成员离开。房间还开着时返回 `matchmaking_busy`。

每名成员各清各的。清掉之后 `Sequence` 保留，旧请求不能重新排上队。

### 断线和重试之后接着排

断线不会退出队伍，不会撤销排队，也不会丢掉已经成局的结果。重连之后发 `MatchStatus` 就行。入了房的成员用 room 的 `RoomReconnect` 回到房间。

`MatchStatus` 不只是读。每次调用都会把停在半路的步骤接着做，具体做什么见[事务和恢复](#事务和恢复)。

应答是 `matchmaking_unknown` 时，说明票已经绑定，但 match 服务里查不到这张票或它的成局记录。这种情况下排队意图和名单冻结都会保留，要由运营核对之后处理，见[限制](#限制)。

### 在服务端替玩家操作

四个协议各有一个对应的服务端入口。它们会等待 match 服务和 Nest，要在 Nest 事务之外调用。

```go
runtime, err := matchmaking.FromRegistry(registry) // 包 game/modules/matchmaking
snapshot, err := runtime.Enqueue(ctx, playerID, sequence, false)
snapshot, err = runtime.Cancel(ctx, playerID, snapshot.Key)
```

`playerID` 是玩家号，不是完整的 Entity ID。

### 读一名玩家的匹配状态

在 Nest 事务之外，用 `State`。它只读，不推进：

```go
snapshot, err := runtime.State(ctx, playerID)
```

已经持有 Player 锁时直接读 DAO。空串表示没有排队：

```go
phase := p.Dao().GetMatchmaking().GetPhase()
```

### 加排队前的检查

在你自己的组件或 Player 上监听 `event.MatchmakingStarting`，返回错误就拒绝排队：

```go
//roost:listen
func (c *Component) OnMatchmakingStarting(ev event.MatchmakingStarting) error {
	// 只做检查，不改状态
	return nil
}
```

事件在记排队意图的那笔事务里发布，先于任何写入。整队排队时，每名成员各在自己的 Player 上收到一次。任何一个监听拒绝，整组什么都不写。

### 改配对规则

配对策略是装进工程的业务代码，直接改：

| 想改什么 | 改哪里 |
| --- | --- |
| 按人数以外的条件分池 | `game/modules/matchmaking/runtime.go` 的 `queue` |
| 一局几支队伍、谁和谁配 | `game/modules/matchmaking/matcher.go` 的 `Step`、`form`、`eligible` |
| 成局后通知成员、初始化玩法 | `matcher.go` 的 `accept`，在结果写进成员之后做 |

`queue` 里 match 服务的 `GroupSize` 数的是队伍数，不是玩家数。

`accept` 可能被重复调用，加进去的逻辑要按 `MatchID` 幂等。

不要改 `game/components/matchmaking/matchmaking.go` 里 `UpdateMatching` 的阶段转换，也不要改 `game/handler/match_*.go` 的事务边界。恢复逻辑依赖它们。

## 配对规则

一张 match 票代表一支完整的队伍，单排是一人队伍。同一个 sid、同样人数的两支队伍成一局。2 人队不会被拆开，也不会和 1 人队拼局。

| 项 | 值 |
| --- | --- |
| 队列模式 | `module-duel` |
| `GroupSize` | 2，两支队伍 |
| 分区 | `sid-<sid>-size-<人数>` |
| 队伍人数 | 1 到 8，共 8 个池 |
| 一间匹配房的人数 | 至多 16 |
| 配对周期 | 每 500 毫秒把 8 个池各扫一遍，单轮上限 5 秒 |
| 每池每轮读的票数 | 至多 64 张，从最早的开始 |

只有已经绑定到全部成员的票才会被选中。match 服务里没有绑定回玩家档的孤票不会被选中，最后由 match 的票据过期清理。

## 事务和恢复

排队的每一步都先落库再做下一步，中断在哪一步都能接着做。

- 记意图：单排是 Player 上的一笔事务。整队是 `[Team, []Player]` 一笔事务，队伍的名单冻结和全部成员的排队意图一起提交或回滚。
- 推进阶段：每一步都是全体成员一笔事务。
- match 服务和开房不在这些事务里，靠落库的阶段加重试对齐。

`MatchStatus`、`MatchEnqueue`、`MatchCancel` 都会触发恢复：

| 停在哪里 | 接着做什么 |
| --- | --- |
| `preparing` | 转成 `dispatching`，向 match 发 Enqueue，把票绑到全部成员。这个转换只会成功一次，所以 Enqueue 只发一次 |
| `dispatching`，票没绑上 | Enqueue 没发出去，或者回包丢了。只在 match 的候选里找这张票补绑，不重发 |
| `queued` | 查票的状态。已经成局就补开房、补写结果 |
| `cancelling` | 向 match 发 Cancel。成局在先时按成局处理 |
| match 已 Commit，开房或写结果失败 | 用同一个 `MatchID` 补齐，不会开第二间房。房间已经关闭时只确认原来的移交，不会重新打开 |
| 没绑过票，离记意图已满 60 秒 | 记成 `expired` |
| 票已绑定，match 里查不到票或成局记录 | 返回 `matchmaking_unknown`，状态不变 |
| `matched`、`cancelled`、`expired` | 整队排队时解除队伍的名单冻结 |

## 对外接口

### 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `protocol/def/matchmaking.go` | 四个客户端协议 |
| `game/controllers/matchmaking.go` | 协议处理 |
| `game/modules/matchmaking/runtime.go` | `Runtime`、`Start`、`FromRegistry`、队列定义 `queue`、恢复逻辑 `resume` |
| `game/modules/matchmaking/matcher.go` | 配对：`Step`、`form`、`eligible`、`accept` |
| `game/handler/match_*.go` | 七个 Nest handler |
| `game/components/matchmaking/matchmaking.go` | Player 上的 Matchmaking 组件、类型号 `matchmaking.CompTypeMatchmaking`、工厂登记、`BeginMatching`、`UpdateMatching`、`OnTeamJoining` 监听 |
| `game/view/component_matchmaking.go` | `view.Matchmaking`、`view.MatchmakingHolder`、`view.MatchSnapshot` 和阶段常量 |
| `game/event/matchmaking.go` | 事件 `MatchmakingStarting` |
| `db/def/matchmaking.go` | 状态类型 `MatchmakingState` |
| `internal/errors/matchmaking.go` | 错误码 |

### 客户端协议

玩家身份取自登录会话，请求里不用带玩家号。四个请求共用一个应答。

| 协议 | 请求字段 | 作用 |
| --- | --- | --- |
| `MatchEnqueue` | `Sequence`、`Team` | 开始排队。`Sequence` 必须是 `MatchStatus` 返回的当前值加一，重发同一次排队仍用原值。`Team=true` 表示队长带整队排队 |
| `MatchCancel` | `Key` | 取消当前这次排队。应答的 `Phase` 可能是 `matched` |
| `MatchStatus` | 无 | 查询并推进 |
| `MatchClear` | `Key` | 清掉已经结束的那次排队 |

应答 `MatchmakingResponse`：

| 字段 | 内容 |
| --- | --- |
| `Code`、`Reason` | 错误码和原因。`Code` 为 0 表示成功 |
| `Sequence` | 这名玩家当前的序号。只增不清零 |
| `Key` | 这次排队的键，格式是 `"<队长玩家号>:<Sequence>"`。单排时队长就是自己 |
| `Phase` | 阶段，见下表 |
| `RoomID`、`MatchID` | 成局后的房号和成局身份 |
| `Members` | 自己这一方的成员玩家号，升序 |

`Phase` 的取值：

| 值 | 含义 |
| --- | --- |
| 空串 | 没有排队 |
| `preparing` | 意图已经记下，还没向 match 服务排队 |
| `dispatching` | 已经选定向 match 发这一次排队，票还没绑定 |
| `queued` | 票已绑定，等待配对 |
| `cancelling` | 已经请求取消，等 match 服务给出结论 |
| `matched` | 已成局，`RoomID` 和 `MatchID` 已经写入 |
| `cancelled` | 取消成功 |
| `expired` | match 的票过期了，或者没绑过票的意图超过了 60 秒 |

后三个是结束状态，`view.MatchSnapshot` 的 `Terminal()` 对它们返回 `true`。

### 服务端入口

都在包 `game/modules/matchmaking` 里，都在 Nest 事务之外调用。`MatchSnapshot` 是 `view.MatchSnapshot`，组件包里有同名别名。

| 入口 | 作用 |
| --- | --- |
| `FromRegistry(registry *app.Registry) (*Runtime, error)` | 取模块启动时发布的运行时。能力名是 `matchmaking.runtime`，常量 `Capability` |
| `(*Runtime).Enqueue(ctx, playerID, sequence int64, asTeam bool) (MatchSnapshot, error)` | 对应 `MatchEnqueue` |
| `(*Runtime).Cancel(ctx, playerID int64, key string) (MatchSnapshot, error)` | 对应 `MatchCancel` |
| `(*Runtime).Status(ctx, playerID int64) (MatchSnapshot, error)` | 对应 `MatchStatus`，查询并推进 |
| `(*Runtime).Clear(ctx, playerID int64, key string) (MatchSnapshot, error)` | 对应 `MatchClear` |
| `(*Runtime).State(ctx, playerID int64) (MatchSnapshot, error)` | 只读这名玩家当前的匹配快照，不推进 |
| `(*Runtime).Step(ctx) error` | 做一轮配对。`Start` 每 500 毫秒调一次 |
| `Start(registry *app.Registry) (func(context.Context) error, error)` | 模块的启动入口，装配时自动调用。发布运行时并启动配对循环，返回停止函数 |
| `NewRuntime(client, match, rooms, sid, resident) (*Runtime, error)` | 自己装配依赖，或者在离线测试里注入替身 |

`NewRuntime` 的参数依次是 `nest.Client`、`match.Matchmaker`、带 `Open(context.Context, string, []int64) (int64, error)` 方法的开房对象、`sid int32`、判断玩家是否驻留在本进程的 `func(int64) bool`。

### Nest handler

由 `Runtime` 经生成的 Sender 调用，不对客户端开放。

| handler | 目标实体 | 其余参数 | 作用 | Sender 方法 |
| --- | --- | --- | --- | --- |
| `MatchBegin` | Player | `sequence int64, sid int32` | 单人记排队意图 | `Sync_MatchBegin` |
| `MatchTeamBegin` | Team 和全部成员 | `leader, sequence int64, sid int32` | 队伍和全部成员在同一笔事务里记意图，并冻结名单 | `MultiGroupSync_MatchTeamBegin` |
| `MatchUpdate` | 全部成员 | `change matchmaking.MatchUpdate` | 全部成员在同一笔事务里推进阶段 | `MultiGroupSync_MatchUpdate` |
| `MatchClear` | Player | `key string` | 清掉这名玩家已结束的排队 | `Sync_MatchClear` |
| `MatchRelease` | Team 和全部成员 | `key string` | 解除队伍的名单冻结 | `MultiGroupSync_MatchRelease` |
| `MatchState` | Player | 无 | 只读：返回匹配快照 | `Sync_MatchState` |
| `MatchRoomClosed` | Room | `matchID string` | 只读：这一局的匹配房关了没有 | `Sync_MatchRoomClosed` |

Player 参数的类型是生成的 `view.IMatchmakingEntity`，Team 是 `view.TeamEntity`，Room 是 `view.IMatchroomEntity`。

五个写入的 handler 都声明 `rollback=undo`，持久级别取缺省的 async。两个只读的 handler 声明 `durability=memory`：不开事务，不取回滚快照，不写 WAL。在里面改持久字段会 panic。客户端每次轮询都会走 `MatchState`。

### 组件

组件挂在 Player 上，通过 `Matchmaking()` 拿到，只能在持有 Player 锁的 handler 里调用。

| 方法或函数 | 作用 |
| --- | --- |
| `Snapshot() MatchSnapshot` | 读当前匹配状态的一份拷贝 |
| `Clear(key string) error` | 清掉已结束的排队，保留 `Sequence`。`key` 不是当前的或者排队还没结束时返回 `matchmaking_stale` |
| `matchmaking.Of(holder) (*Component, error)` | 从 `view.MatchmakingHolder` 取回组件 |
| `matchmaking.Group(members) ([]*Component, error)` | 把一组玩家换成组件，顺序不变 |
| `matchmaking.BeginMatching(group []*Component, leader, sequence, teamID int64, sid int32, now int64) (MatchSnapshot, error)` | 给整组记排队意图。同一个 `Key` 重复调用返回已有的状态 |
| `matchmaking.UpdateMatching(group []*Component, u MatchUpdate) (MatchSnapshot, error)` | 给整组推进阶段 |

`MatchUpdate` 的字段是 `Key`、`Action`、`TicketID`、`MatchID`、`RoomID`、`Now`。它只能由可信的服务端构造。`Action` 的取值：

| `Action` | 效果 |
| --- | --- |
| `dispatch` | `preparing` 转 `dispatching` |
| `bind` | 记下 `TicketID`。只接受 `dispatching`、`queued`、`cancelling`。原来是 `cancelling` 的保持不变，其余转 `queued` |
| `cancel` | `preparing` 直接转 `cancelled`，其余转 `cancelling`。已经结束的原样返回 |
| `cancelled`、`expired` | 转成同名的结束状态 |
| `abandon` | 没绑过票并且已过 `Deadline` 时转 `expired` |
| `matched` | 写入 `MatchID` 和 `RoomID`，转 `matched`。要求票已经绑定 |

### 事件

| 事件 | 方向 | 说明 |
| --- | --- | --- |
| `event.MatchmakingStarting{Leader, TeamID, Sequence}` | 模块发布 | 开始排队前的拦截事件。`Leader` 是发起人的玩家号，`TeamID` 是队伍实体号，单排为 0 |
| `event.TeamJoining` | 模块监听 | 监听方法 `OnTeamJoining`，priority 20。`Phase` 非空的玩家不能建队或入队，返回 `matchmaking_busy`。结束了但还没清的排队也算 |

### 配置

模块没有配置表，也没有自己的配置键。配对策略写在代码里，见[配对规则](#配对规则)。

托管的 match 服务有两个键会影响排队的表现：

| 键 | 缺省 | 影响 |
| --- | --- | --- |
| `match.ticket_ttl` | `5m` | 票等这么久还没成局就过期，下一次查询时 `Phase` 变成 `expired` |
| `match.retention` | `10m` | 已结束的票和成局记录保留多久。结果还没写回玩家的档就过了这个时间，再查会得到 `matchmaking_unknown` |

## 数据

| 位置 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Matchmaking`（`MatchmakingState`） | 当前的排队意图和最后一次结果 | 是 | 否 |
| `TeamDao.MatchKey` | 队伍名单冻结时记下的排队键。字段属于 team 模块 | 是 | 否 |

`MatchmakingState` 的字段：

| 字段 | 内容 |
| --- | --- |
| `Sequence` | 排队序号。只增不清零 |
| `Key` | 这次排队的键 |
| `Leader` | 发起人的玩家号 |
| `TeamID` | 队伍实体号，单排为 0 |
| `Members` | 成员玩家号，升序 |
| `SID` | 记意图时所在的服 |
| `Phase` | 阶段 |
| `TicketID` | match 服务里的票号 |
| `MatchID`、`RoomID` | 成局身份和房号 |
| `Deadline` | 没绑上票时的过期时刻，Unix 毫秒。记意图时取当时加 60 秒 |

每名玩家只保留当前意图和最后一次结果，不积累历史。成局身份到房号的映射在 matchroom 的 Mongo 集合里，见 [matchroom](../matchroom/README.md)。

## 错误码

| 码 | 什么时候出现 |
| --- | --- |
| `matchmaking_invalid` | 请求或成局结果不合规：序号、sid、名单不对 |
| `matchmaking_busy` | 玩家或队伍已经有排队或换服意图。玩家的队伍引用和这次排队对不上，比如人在队伍里却发单排。队员不驻留在本进程，或者队伍记录的 sid 不是本服。匹配房还开着，所以清不掉 |
| `matchmaking_stale` | `Sequence` 或 `Key` 不是当前的，或者阶段已经变了 |
| `matchmaking_unknown` | 票已经绑定，但 match 服务里查不到它或它的成局记录 |

整队排队还会原样带回 team 模块的码，比如 `team_missing` 和 `team_not_leader`。

## 日志

| 级别 | 消息 | 字段 | 位置 |
| --- | --- | --- | --- |
| Info | `matchmaking: intent accepted` | `player_id`、`request_key`、`sequence`、`team_id`、`members` | `game/modules/matchmaking/runtime.go` |
| Info | `matchmaking: phase confirmed` | `player_id`、`request_key`、`phase`、`action`、`match_id`、`room_id` | 同上。阶段变了才记，每名成员一条 |
| Warn | `matchmaking pass failed` | `sid`、`err` | 同上。一轮配对出错 |
| Warn | `matchmaking: result unknown` | `player_id`、`request_key`、`phase` | `game/controllers/matchmaking.go` |
| Error | `matchmaking request failed` | `player_id`、`err` | 同上。内部错误 |

成功日志在提交返回之后才写。重试会让同一条确认重复出现，不要拿它当流水。

## 和其他模块配合

- team：整队排队用它的队伍和名单冻结。见 [team](../team/README.md)。
- matchroom 和 room：成局后调 matchroom 的 `Open` 开房。成员入房、重连、离开都走 room 的协议。见 [matchroom](../matchroom/README.md) 和 [room](../room/README.md)。
- 装了 rehome：有匹配状态时拒绝换服，`Phase` 非空就算，结果未知时也一样。档里有换服意图时拒绝排队。两条检查都在各自的 Player 事务里，都返回 `matchmaking_busy`。联动代码在 `game/components/matchmaking/matchmaking_rehome.go`。队伍和换服之间的限制由 team 与 rehome 的联动负责。见 [rehome](../rehome/README.md)。

## 测试

```sh
roost module verify matchmaking
```

用例使用真实的 Nest 引擎和 match 服务的 `MemoryStore`。Remote 和 WAL 的提交是替身，开房用测试夹具里的单间房。

## 限制

- 配对规则是固定的：同服、同人数的两支队伍成一局。没有 MMR，没有按等级或分数配对，没有跨池扩圈，没有补位。需要这些就改 `matcher.go` 和 `queue`。
- 只在单个 game 进程里配对和开房，不跨服，也没有跨服的房间路由。跨服匹配、带分数的匹配、一局多于两支队伍且人数不等的玩法，请自己写。可以借鉴 `runtime.go` 里 `resume` 的做法：意图落库，每一步幂等，查询就是恢复，再用 `Sequence` 挡住旧请求重放。
- 不推送匹配结果，客户端要自己轮询 `MatchStatus`。
- 不决定胜负，不发奖励，不替玩家入房。
- 队伍至多 8 人。每个池每轮只看最早的 64 张票，排在后面的要等前面的成局、取消或过期。模块没有吞吐承诺，也没有容量数据，上线前请自己压测。
- 排队结束后不发 `MatchClear`，这名玩家就一直不能再排队，不能建队或入队，装了 rehome 时也不能换服。客户端要在每次结束后清理。
- “发出了取消”不等于“取消成功”。以应答的 `Phase` 为准，成局在先时结果是 `matched`。
- 60 秒的过期只对从未绑定过票的意图生效。已经绑定票的排队要等 match 服务给出结论。
- match 服务里已结束的记录缺省只保留 10 分钟（`match.retention`）。票已经绑定、结果还没写回玩家的档就过了保留期，再查会得到 `matchmaking_unknown`，排队意图和名单冻结都保留，不会自动解除。查询和恢复要在保留期内完成。
- `matchmaking_unknown` 既不是取消也不是超时。要由运营按存储和业务记录核对之后处理，不要删数据强行重排。
- 协议在 Mod 的 Provide 阶段注册，运行时到模块启动时才发布。这之间到达的请求会直接失败，不会排上队，客户端重试即可。
- 写入走缺省的 async 持久级别。进程崩溃不会丢已经回复的阶段推进，但整机掉电时，最后一个组提交间隔里已经回复的推进可能丢失。玩家的档会退回更早的阶段，而 match 服务可能已经收到了这次排队。这种情形没有测试覆盖，恢复后是否仍然只开一间房请自己验证。
- 匹配房的持久映射不会自动清理。清理策略要和业务的留存策略一起定。
- 模块装进工程后是你的业务代码，升级 core 不会改写它。排队中不能建队和入队靠的是 `game/components/matchmaking/matchmaking.go` 里的 `OnTeamJoining` 监听，早先安装的工程里如果没有，要自己补上。
- `-template game-demo` 里的 `duel` 和 `ranked` 锁步对战用的是另一套匹配，不走本模块。
- 自带用例是离线的，没有经过真实的 Redis、Mongo、NATS 和 TCP。上线前请在自己的环境里验证真实依赖下的恢复。
