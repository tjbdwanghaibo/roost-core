# team

给玩家组队：建队、邀请、入队、离队、解散。队伍是一个跨 game 进程共享的 Remote 实体 Team，成员表只有一份，放在 Team 上。玩家身上只记“我在哪支队伍”，这条引用和成员表在同一笔事务里提交。

```sh
roost module add team
```

依赖 [facebook](../facebook/README.md)，装 team 时会一起装上。邀请经被邀请人的 Facebook 收件箱投递，所以被邀请人连在哪个 game 上、在不在线都能收到。[matchmaking](../matchmaking/README.md) 依赖 team，用它做整队排队。

装之前要知道：

- 需要 `nest` 和 `remote_entity` 两个 Mod。缺 `remote_entity` 时安装器会自动补上并追加配置段；如果该服务或 `shared_mods` 原来只装了只读的 `remote_mirror`，安装器会将其升级替换为 `remote_entity`，同时为其他未装 `remote_entity` 的服务保留 `remote_mirror`。
- 需要玩家 TCP 接入，缺骨架时安装器会自动补上（鉴权和启用监听仍由工程配置）。
- 运行时需要 Mongo、Redis 和 NATS。服务配置里的 `sid` 必须是正数，否则进程起不来。
- 玩家侧的入口要求 Player 已经建好。新工程通常先装 [enter](../enter/README.md)，要鉴权再装 [login](../login/README.md)，通过 `EnterGame` 建好 Player 后再发组队请求。

只在一个进程里存在、不用落库的临时小队，用 [room](../room/README.md) 更轻。上百人的团体用 [alliance](../alliance/README.md)。

## 客户端的组队流程

1. 队长发 `TeamCreate` 建队。
2. 队长发 `TeamInvite`，带上对方的玩家号。
3. 被邀请人收到推送 `TeamInvited`。离线或没收到推送的，登录后发 `TeamInvites` 查。
4. 被邀请人发 `TeamAccept`，带上推送或查询里的 `TeamID`。

其他成员做操作之前，先发 `TeamInfo` 拿到当前名单。操作人和所在服的 sid 都取自认证会话和本服务配置，客户端指定不了。

## 客户端协议

定义在 `protocol/def/team.go`。前六个请求的应答都是 `TeamResponse{Code, Reason, Info}`，`Info` 是 `TeamView{TeamID, Leader, Revision, Members}`。

| 消息 | 请求 | 作用 |
| --- | --- | --- |
| `TeamCreate` | `TeamCreateRequest{}` | 自己当队长建一支队。已经在队伍里时返回现有队伍，不再建 |
| `TeamInvite` | `TeamInviteRequest{Invitee}` | 队长邀请一名玩家。`Invitee` 是玩家号 |
| `TeamAccept` | `TeamAcceptRequest{TeamID}` | 被邀请的人入队。`TeamID` 是队伍的完整实体号。已经是成员时返回现状 |
| `TeamLeave` | `TeamLeaveRequest{}` | 离队。队长离队时，队长交给玩家号最小的成员 |
| `TeamDisband` | `TeamDisbandRequest{}` | 队长解散队伍，清空成员和邀请 |
| `TeamInfo` | `TeamInfoRequest{}` | 读自己所在的队伍 |
| `TeamInvites` | `TeamInvitesRequest{}` | 查自己收到的有效队伍邀请，应答是 `TeamInvitesResponse{Code, Reason, Invites}` |
| `TeamInvited` | 服务端推送 | 收到一份邀请，内容是 `TeamInvitedPush{TeamID, Inviter, ExpireAtUnixMilli}` |

`TeamInvites` 的每一项和推送是同一个形状 `TeamInvitedPush`，客户端只处理一种。

### 邀请的投递和查询

邀请提交之后，服务端调 `facebook.Deliver` 把它记进被邀请人的 Facebook 收件箱，再告知全部 game 进程。被邀请人连着的那个进程推送 `TeamInvited`，别的进程什么都不做。

投递在邀请的事务之后。收件箱、广播或推送任何一步失败都只记 Debug 日志，邀请照样成立，队长收到的应答也不变。队长再发一次同样的邀请会重新投递，被邀请人可能收到重复推送，客户端按 `TeamID` 合并。

`TeamInvites` 先读本人的收件箱，收件箱里别的 game 投来的也在。然后逐条到 Team 上核对当前状态，过滤掉已过期、已接受、已解散、已满员和正在匹配中被冻结的邀请，队伍不存在的直接跳过。其余任何一条核对失败，整个请求返回错误码，不会返回不完整的列表。

查询不预留席位。`TeamAccept` 时会再核对一次 Team 的当前状态。

## 在服务端用队伍

### 读一名玩家的队伍号

在事务之外，用生成的 Sender：

```go
teamID, err := sender.NewPlayerTeamSender(client).Sync_PlayerTeam(ctx, playerEntityID)
```

返回 0 表示不在队伍里。

### 在自己的事务里读整队名单

handler 的目标参数写成 `view.TeamEntity`，然后调：

```go
snapshot := target.TeamRoster().Info()
```

返回的 `view.TeamSnapshot{TeamID, Leader, Revision, Members, SIDs}` 是锁内读出的值拷贝。`SIDs` 记着每名成员所在服的 sid。

### 冻结名单

排队、进副本这类需要名单在一段时间内不变的场景，在同一笔事务里调 `HoldMatch(key)`，结束后用同一个 `key` 调 `ReleaseMatch(key)`。冻结期间，邀请、入队、离队和解散都返回 `team_blocked`。`ReleaseMatch` 只解开同一个 `key` 的冻结，迟到的收尾解不开下一轮的名单。

### Player 上的 Team 组件

逻辑、类型号 `team.CompTypeTeam` 和工厂登记在 `game/components/team/team.go`，对外接口是 `view.Team`。handler 收生成的 `view.ITeamEntity`，经 `Team()` 拿到它。

| 方法 | 作用 |
| --- | --- |
| `TeamID() int64` | 本人的队伍号，0 表示没有 |
| `Create(target TeamEntity, sid int32) (TeamSnapshot, error)` | 建队 |
| `Accept(target TeamEntity, sid int32, now int64) (TeamSnapshot, error)` | 入队 |
| `Invite(target TeamEntity, invitee, now int64) (TeamInvitation, error)` | 邀请 |
| `Leave(target TeamEntity, disband bool) error` | 离队，`disband` 为真时解散 |
| `Info(target TeamEntity) (TeamSnapshot, error)` | 读队伍，同时核对本人的引用 |

除 `TeamID()` 以外，这些方法都同时修改 Team 和 Player。调用它们的事务要同时声明这两个实体。

### Team 上的 TeamRoster 组件

成员表组件在 `game/components/teamroster/teamroster.go`，类型号 `teamroster.CompTypeTeamRoster` 和工厂登记也在那里。Team 实体（`game/entities/team/entity.go`）直接挂这个组件。handler 收 `view.TeamEntity`，经 `TeamRoster()` 拿到它。别的模块常用的是这几个：

| 方法 | 作用 |
| --- | --- |
| `Info() TeamSnapshot` | 当前名单的值拷贝 |
| `IsMember(id int64) bool` | 是不是成员 |
| `HoldMatch(key string) error` | 冻结名单 |
| `ReleaseMatch(key string) error` | 用同一个 `key` 解除冻结 |

`view.TeamRoster` 上还有 `InviteExpiry`、`PendingInvitation`、`Found`、`Invite`、`Accept`、`Leave`、`Disband`，由 Team 组件和自带的 handler 使用。

### Nest handler

在 `game/handler/` 下。除 `handlerPlayerTeam` 和 `handlerTeamInvitation` 以外，都是 `[Team, Player]` 两个实体的事务，`rollback=undo`，持久级别用缺省的 async。`nowUnixMilli` 是业务时间，由生成的代码在执行时填入，Sender 调用时不用传。

| handler | 参数 | 生成的 Sender 调用 |
| --- | --- | --- |
| `handlerPlayerTeam` | `view.ITeamEntity` | `NewPlayerTeamSender(client).Sync_PlayerTeam(ctx, playerEntityID)` |
| `handlerTeamCreate` | `view.TeamEntity`, `view.ITeamEntity`, `sid` | `NewTeamCreateSender(client).MultiSync_TeamCreate(ctx, teamEntityID, playerEntityID, sid)` |
| `handlerTeamInvite` | `view.TeamEntity`, `view.ITeamEntity`, `invitee`, `nowUnixMilli` | `NewTeamInviteSender(client).MultiSync_TeamInvite(ctx, teamEntityID, playerEntityID, invitee)` |
| `handlerTeamAccept` | `view.TeamEntity`, `view.ITeamEntity`, `sid`, `nowUnixMilli` | `NewTeamAcceptSender(client).MultiSync_TeamAccept(ctx, teamEntityID, playerEntityID, sid)` |
| `handlerTeamLeave` | `view.TeamEntity`, `view.ITeamEntity`, `disband` | `NewTeamLeaveSender(client).MultiSync_TeamLeave(ctx, teamEntityID, playerEntityID, disband)` |
| `handlerTeamInfo` | `view.TeamEntity`, `view.ITeamEntity` | `NewTeamInfoSender(client).MultiSync_TeamInfo(ctx, teamEntityID, playerEntityID)` |
| `handlerTeamInvitation` | `view.TeamEntity`, `invitee`, `nowUnixMilli` | `NewTeamInvitationSender(client).Sync_TeamInvitation(ctx, teamEntityID, invitee)` |

`handlerTeamInvitation` 只读 Team，`durability=memory`，供 `TeamInvites` 逐条核对邀请。

### Controller 和建队的两个阶段

`game/controllers/team.go` 里有七个 `HandleTeam…` 端点，对应七个请求。

建队分两步。第一步在事务之外：从 Mongo 的 `_team_id_sequence` 集合取一个号，创建空的 Remote 实体，再调 `ClaimRemoteOwnership` 认领。Team 声明为共享 kind，认领插入的那一条就是共享记录，没有建队进程独占的中间状态。第二步才进 `[Team, Player]` 事务写成员表和玩家引用。

认领答回来的如果不是共享记录，说明本进程没有把 Team 登记为共享 kind，建队直接报错。

## 事件

定义在 `game/event/team.go`，在 Player 上发布。在自己的组件或 Player 的方法上标 `//roost:listen [priority=N]` 监听，`roost generate` 会按优先级排好调用顺序。

| 事件 | 什么时候发布 | 监听能做什么 |
| --- | --- | --- |
| `event.TeamJoining{TeamID}` | 建队、入队之前，先于任何写入 | 只做检查。返回错误就拒绝这次建队或入队，整笔事务什么都没写。不改状态，不做 I/O |
| `event.TeamChanged` | 队伍关系变化（建队、入队、离队、解散）或本人核对一次时 | 只改同一个 Player，不做 I/O。返回错误时整笔事务回滚 |

`TeamJoining` 由 `game/components/team/team.go` 的 `checkJoin` 发布。现有的监听是 matchmaking（priority 20）和 team 的 rehome 联动（priority 10）。

`TeamChanged` 由 `game/components/team/changed.go` 发布。字段是变化前后两份 `view.TeamSnapshot` 的值拷贝：`TeamID`、`Leader`、`Revision`、`Members`、`SIDs`，以及对应的 `Before…` 字段，外加 `Refresh`。`team.ChangedSnapshots(ev)` 能把它还原成两份快照。`Refresh` 为真表示只是本人核对了一次，比如发了 `TeamInfo`，名单没有变，不要向全队重发通知。

监听里要发通知，用提交后的机制发。

## 改规则

没有配置表。规则是 `game/components/teamroster/teamroster.go` 顶部的三个常量，装进工程后归工程所有，直接改：

| 常量 | 缺省值 | 含义 |
| --- | --- | --- |
| `MaxMembers` | `8` | 一支队的人数上限 |
| `MaxInvites` | `64` | 一支队同时有效的邀请上限 |
| `InviteMillis` | `60000` | 邀请的有效期，毫秒 |

邀请不占座位，接受时才检查容量。过期的邀请在下一次邀请时清掉，恰好到期那一刻就算过期。

## 扩展

- 加入队条件，比如等级、冷却、正在副本里不能入队：在自己的组件上监听 `event.TeamJoining`，只读。
- 名单变了要更新别的东西，比如队友视野分组、缓存：在自己的组件或 Player 上监听 `event.TeamChanged`。
- 加踢人或转让队长：照 `teamroster.go` 里 `Leave` 的写法加方法，记得推进 `Revision`、检查 `MatchKey`，再加协议和 `[Team, Player]` 的 handler。被踢的人身上的引用同样只能惰性清除。

下面这些不要改：

- `TeamDao` 的 store 键和集合名。
- Team 的实体类别 `EntityCategoryRemote`。它保证 Team 的锁序排在 Player 之前。
- 实体标记上的 `ownership=shared`。去掉后建队认领出的是建队进程独占的队伍，别的 game 写它会被 fence，建队会直接报错。
- 建队的次序：先取号、建空实体并认领，再进事务。

## 数据

定义在 `db/def/team.go`。

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `TeamDao.Leader` | 队长的玩家号，0 表示队伍已解散或已空 | 是 | 否 |
| `TeamDao.Members` | 玩家号到所在服 sid | 是 | 否 |
| `TeamDao.Invites` | 玩家号到邀请的过期时刻 | 是 | 否 |
| `TeamDao.MatchKey` | 冻结名单的键，空表示没有冻结 | 是 | 否 |
| `TeamDao.Revision` | 版本，每次名单变化加 1 | 是 | 否 |
| `PlayerDao.Team`（`TeamState{TeamID}`） | 本人所在队伍的完整实体号 | 是 | 否 |

`TeamDao` 存在主库的 `team` 集合。客户端查自己的队伍用 `TeamInfo`，查邀请用 `TeamInvites`。

收到的邀请记在被邀请人的 Facebook 上，也就是 facebook 模块的 `FacebookDao.Invites`。这份记录只用来发现邀请，接受时以 Team 上的记录为准。

## 错误码

定义在 `internal/errors/team.go`。

| 码 | 含义 |
| --- | --- |
| `team_invalid` | 操作不合法，比如玩家号、队伍实体号、sid 或冻结键不对 |
| `team_missing` | 不在这支队伍里，或者队伍不存在 |
| `team_exists` | 已经在别的队伍里 |
| `team_not_leader` | 只有队长能做这个操作 |
| `team_not_invited` | 没被邀请，或者邀请已过期 |
| `team_full` | 队伍满员 |
| `team_invites_full` | 有效邀请数到了上限 |
| `team_blocked` | 被挡住了，比如队伍正在匹配中被冻结，或者和换服冲突 |

## 日志

日志写在 `game/controllers/team.go`。建队、邀请、加入、离开和解散成功后，用 `slog.InfoContext` 记一条。建队、邀请和加入返回快照，日志里带队长、版本和成员。内部错误记 Error，带 `player_id`。邀请的投递和推送失败只记 Debug。

离队的 Sender 不返回新队长，所以离队日志里没有新队长。成功日志在提交返回之后才写，重试同一个请求时可能记两次，不能当资产流水用。

## 和其他模块配合

- [facebook](../facebook/README.md)：team 依赖它。邀请提交后经 `facebook.Deliver` 投递；`init` 里用 `facebook.OnInvite(team.EntityKindTeam, …)` 登记推送 `TeamInvited` 的处理；`TeamInvites` 经 `facebook.Invites` 读收件箱。代码在 `game/controllers/team.go`。
- [rehome](../rehome/README.md)：两个都装着时，多一组事务内的互相检查。在队伍里时不能换服，team 组件监听 `event.RehomeApplying`（priority 10），返回 `team_blocked`。换服意图没清掉之前不能建队或入队，team 组件监听 `event.TeamJoining`（priority 10）。
- [matchmaking](../matchmaking/README.md)：依赖 team。它在 `[Team, []Player]` 事务里用 `HoldMatch` 冻结名单，记下每名成员的排队意图，确定结果后用同一个键 `ReleaseMatch`。它还监听 `event.TeamJoining`（priority 20），排队中的玩家不能建队或入队。
- game-demo 用 `event.TeamChanged` 更新分区场景的队伍视野缓存。这段代码在 demo 里，不在模块里。

## 测试

```sh
roost module verify team
```

模块自带的用例使用真实的 Nest 引擎和生成的 DAO、Sender，提交器、Remote 外部锁和权威回执使用内存实现。装了 rehome 时，同一条命令也会运行 `team+rehome` 联动用例。

在私有的 Mongo、Redis、NATS 上跑两个 game 进程、经真实 TCP 建队、跨进程邀请和接受的用例，入口是 `scripts/test-social-real.sh`。

## 限制

- 一名玩家同一时刻只能在一支队伍里；解散或队长离队不会在同一笔事务里改其他成员的档，其他成员的旧引用在下次 `TeamInfo` 或 `TeamLeave` 时惰性清除（装了 rehome 时，未清除的旧引用会挡住换服，先发一次 `TeamInfo` 即可）。
- 建队取号成功但事务失败、并发首次建队或最后一人离队，都会留下不可复用的空 Team 壳，不影响后续业务。
- 邀请投递在事务之外：收件箱写失败不影响 Team 上的有效邀请，但 `TeamInvites` 查不到，让队长重发即可；NATS 广播至多送达一次，漏推送靠 `TeamInvites` 补查；收件箱跨来源合计最多 64 条，满时新来源邀请记不进去。
- 不含成员变化推送、踢人、主动转让队长、申请入队、拒绝邀请和队伍聊天，有需要请按[扩展](#扩展)一节自行添加。
- Team 是共享 kind，每次读写都要拿分布式锁与写许可，吞吐低于独占实体；同一工程各二进制须对 `ownership=shared` 保持一致声明，避免混跑导致独占插入。
- 独立 Gate 部署、容量和持续压力需上线前自行压测。
