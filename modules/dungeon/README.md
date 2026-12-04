# dungeon

单人持久副本。一局副本是服务端创建的一个 `Dungeon` 实体，进度只由可信的服务端代码推进，客户端只能查看进度、在通关后领一次奖。奖励是经验。你的战斗服务负责上报“谁被击败了”，玩家通关后领且只领一次奖，这种副本就用它。

```sh
roost module add dungeon
```

依赖 [profile](../profile/README.md)，经验由它发放。profile 又依赖 [enter](../enter/README.md)，三个会一起装上。没有别的模块依赖 dungeon。装了 [leaderboard](../leaderboard/README.md) 或 [task](../task/README.md) 时会多出联动，见[和其他模块配合](#和其他模块配合)。

## 用法

### 开局、上报战斗、领奖

服务端代码用生成的 `controllers.FromRegistry(registry)` 拿到 `Controller`，然后调三个方法：

```go
controller, err := controllers.FromRegistry(registry)
run, err := controller.DungeonOpen(ctx, uniqueID, playerID, season)
run, err = controller.Defeated(ctx, uniqueID, run.Instance, run.Epoch, "battle", 1, "minion")
result, err := controller.DungeonClaim(ctx, uniqueID, playerID)
```

每次调用都要检查错误。这三个方法在 `game/controllers/dungeon.go`。

| 方法 | 作用 |
| --- | --- |
| `DungeonOpen(ctx, uniqueID, playerID, season int64) (logic.Snapshot, error)` | 开一局。同一个 ID、同一个所有者、同一个赛季再调一次只读，返回当前进度 |
| `Defeated(ctx, uniqueID int64, instance string, epoch uint64, source string, sequence uint64, enemy string) (logic.Snapshot, error)` | 上报一条战斗事实：`enemy` 被击败了 |
| `DungeonClaim(ctx, uniqueID, playerID int64) (logic.ClaimResult, error)` | 领奖。客户端的 `DungeonClaim` 协议调的就是它 |

参数的规则：

- `uniqueID` 必须由工程的全局 ID 分配器给出，永不复用。同一个 ID 换了所有者或赛季，`DungeonOpen` 返回 `dungeon_invalid`。
- `instance` 和 `epoch` 用 `DungeonOpen` 返回的值。对不上的事件会被拒绝。
- `source` 是事件来源的名字。每个来源的 `sequence` 单调递增。同一个序号重发同样的内容不会再写，重发不同的内容会被拒绝，比已记录序号更旧的事件也会被拒绝。
- `enemy` 只认关卡规则里出现过的敌人种类，缺省是 `"minion"` 和 `"boss"`。别的名字返回 `dungeon_invalid`，不写任何状态，也不占用事件序号。

`logic.Snapshot` 是 `view.DungeonSnapshot` 的别名，字段如下：

| 字段 | 内容 |
| --- | --- |
| `Instance` | 关卡实例名，`dungeon-<实体号>` |
| `Epoch` | 关卡代数，固定是 1 |
| `Revision` | 关卡状态的修订号 |
| `Phase` | 关卡状态机的阶段，出结果后是 `finishing` |
| `Stage` | 当前关卡阶段。缺省规则里的阶段是 `waves` 和 `boss`，计时用的 `deadline` 阶段不算 |
| `Kills` | 关卡变量 `kills`。缺省规则里是 `waves` 阶段击败的 `minion` 数 |
| `Result` | 结果，`success` 或 `failed`，还没出结果时为空 |
| `ResolvedAtUnix` | 第一次出结果的时刻，单位秒，还没出结果时为 0 |

### 让客户端查看进度和领奖

模块带两条请求 / 应答协议，定义在 `protocol/def/dungeon.go`。玩家身份取自已认证的会话，请求里不用带玩家号。

| 协议 | 请求 | 应答 | 说明 |
| --- | --- | --- | --- |
| `DungeonView` | `DungeonViewRequest{RunID}` | `DungeonViewResponse{Code, Reason, Info}` | 只有这局的所有者能看。查看时会顺带结算超时 |
| `DungeonClaim` | `DungeonClaimRequest{RunID}` | `DungeonClaimResponse{Code, Reason, Claimed, ExpGranted, LevelsGained, Season, Clears, TotalClears, BoardPending}` | 通关后领奖 |

`Info` 的类型是 `DungeonInfo{RunID, Instance, Epoch, Phase, Stage, Kills, Result, ResolvedAtUnix}`，含义同上面的 `Snapshot`。

`DungeonClaimResponse` 的字段：

| 字段 | 内容 |
| --- | --- |
| `Claimed` | 这一次是否真的发了奖。重复领取时为 false |
| `ExpGranted` | 这一次发的经验 |
| `LevelsGained` | 这一次升了几级 |
| `Season` | 这局所属的赛季 |
| `Clears` | 本赛季通关数 |
| `TotalClears` | 总通关数 |
| `BoardPending` | 装了 leaderboard 时有意义：奖励已经到账，但排行榜还没更新 |

客户端没有提交战斗事件或胜利的协议。

### 读某个赛季的通关数

别的服务端代码用生成的 Sender 读 Player 上的计数：

```go
counts, err := sender.NewDungeonCountsSender(client).Sync_DungeonCounts(ctx, playerEntityID, season)
```

`sender` 是 `game/handler/syncsender` 包，`client` 是 Nest 客户端，在 `controllers` 包里可以用 `controller.NestClient()`。`playerEntityID` 是完整的实体号，算法见下面“Nest handler”一节。返回的 `logic.ClaimResult` 里只填了 `Season`、`Clears` 和 `TotalClears`。这次调用只读，不改任何状态。

### 首次领奖时顺带做点别的

副本第一次领奖成功时，组件会在 Player 上发布事件 `event.DungeonClaimed{RunID, Season, NowUnixMilli}`，定义在 `game/event/dungeon.go`。重复领取不发布。在你自己的组件或 Player 实体上写一个监听：

```go
//roost:listen
func (c *Component) OnDungeonClaimed(ev event.DungeonClaimed) error {
	// 和领奖在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时，奖励、账本和通关数会一起回滚。推进任务、成就这类需求用监听来做，不用改 `game/components/dungeon/dungeon.go` 里的判断顺序。

### 改关卡规则

规则都在 `game/modules/dungeon/rules.go`，这个文件归你的工程，可以直接改。

`Program()` 用框架的 `gameplay/level` 定义关卡，用到事件、条件、动作和计时器。缺省关卡是这样的：

- `waves` 阶段累计击败两只 `minion`，然后切到 `boss` 阶段。
- `boss` 阶段里 `boss` 被击败，结果定为 `success`。
- 并行的 `deadline` 阶段在开局 30 分钟后把结果定为 `failed`。

模块没有周期任务。超时由下一次查看或下一条战斗事件顺带结算。

同一个文件里的常量：

| 常量 | 缺省值 | 含义 |
| --- | --- | --- |
| `ClearExp` | 100 | 每局通关发的经验 |
| `ClaimWindowSeconds` | 4 小时 | 通关后可以领奖的时间 |
| `LedgerPruneGraceSeconds` | 10 分钟 | 领奖窗口关闭后，账本记录再保留多久才能清理 |
| `MaxClaims` | 128 | 领奖账本的条数上限 |
| `MaxSeasons` | 8 | 赛季计数的赛季数上限 |
| `EventEnemyDefeated` | `"enemy.defeated"` | 战斗事实的事件名 |
| `FieldEnemy` | `"enemy"` | 事件里表示敌人种类的字段名 |

加一种敌人只改这个文件。在关卡定义里加一条用 `enemyIs("新名字")` 的触发器，写明它被击败时做什么。`KnownEnemy(name)` 从定义里读出关卡认识的敌人，所以 `Defeated` 随即接受这个名字，别的文件不用动。

改 `Program()` 的定义之前，先看“限制”里关于已有存档的那一条。

### 换一种奖励

在 `game/components/dungeon/dungeon.go` 的 `Component.Claim` 里，把 `Profile().AddExp` 换成同一个 Player 上别的组件的入口。保持原来的顺序：先检查能不能发，再写，账本和奖励在同一笔事务里。

## 事务和重试

`DungeonOpen`、`Defeated`、`DungeonView` 和领奖都是 `rollback=undo` 的 Nest 事务，持久级别是缺省的 async。

领奖同时锁住 `Dungeon` 和 `Player` 两个实体。一笔事务里做这些事：记账本，发经验，本赛季通关数和总通关数各加 1，发布 `event.DungeonClaimed` 并执行监听的写入。提交失败时整体回滚。

领奖依据的是 `Dungeon` 实体里保存的关卡结果，请求里不带结果、奖励、赛季和结算时间。领奖窗口内重复领取，返回当前计数，什么都不写。

## 服务端接口

### Nest handler

handler 在 `game/handler/dungeon.go` 和 `game/handler/dungeon_counts.go`，都不直接对客户端开放。服务端代码通过 `game/handler/syncsender` 里生成的 Sender 调用。

| handler | 锁住的实体 | Sender 方法 | 说明 |
| --- | --- | --- | --- |
| `handlerDungeonOpen` | Dungeon | `NewDungeonSender(client).Sync_DungeonOpen(ctx, runEntityID, playerID, season)` | 开局 |
| `handlerDungeonDefeated` | Dungeon | `NewDungeonSender(client).Sync_DungeonDefeated(ctx, runEntityID, instance, epoch, source, sequence, enemy)` | 推进一条战斗事实 |
| `handlerDungeonView` | Dungeon | `NewDungeonSender(client).Sync_DungeonView(ctx, runEntityID, playerID)` | 查看进度，顺带结算超时 |
| `handlerDungeonClaim` | Dungeon 和 Player | `NewDungeonSender(client).MultiSync_DungeonClaim(ctx, runEntityID, playerEntityID)` | 领奖 |
| `handlerDungeonCounts` | Player | `NewDungeonCountsSender(client).Sync_DungeonCounts(ctx, playerEntityID, season)` | 只读通关计数，声明了 `durability=memory` |

`runEntityID` 和 `playerEntityID` 是完整的实体号，用 `entity.BuildEntityID` 从 `uniqueID`、玩家号加上各自的实体种类算出。`Controller` 的三个方法已经替你做了这一步。`DungeonOpen` 还会先创建 `Dungeon` 实体，所以开局请用它，不要直接调 `Sync_DungeonOpen`。

### Player 上的组件 Dungeon

通过 `Dungeon()` 取得，对外接口是 `view.Dungeon`。handler 的目标参数写生成的 `view.IDungeonEntity`。逻辑、类型号 `dungeon.CompTypeDungeon` 和工厂登记都在 `game/components/dungeon/dungeon.go`。

| 方法 | 作用 |
| --- | --- |
| `PlayerID() int64` | 这名玩家的玩家号 |
| `Counts(season int64) DungeonClaimResult` | 读某个赛季的通关数和总通关数 |
| `Claim(runID, season, amount, resolvedAt, now int64) (DungeonClaimResult, error)` | 记账、发经验、加计数、发布事件。拒绝和重复都不写 |

### Dungeon 实体上的组件 DungeonRun

通过 `DungeonRun()` 取得，对外接口是 `view.DungeonRun`。handler 的目标参数写生成的 `view.IDungeonRunEntity`。组件在 `game/entities/dungeon/entity.go` 里用 `comp:"dungeonrun.CompTypeDungeonRun"` 挂上，逻辑、类型号和工厂登记在 `game/components/dungeonrun/dungeonrun.go`。

| 方法 | 作用 |
| --- | --- |
| `Open(playerID, season, now int64) (DungeonSnapshot, error)` | 开局 |
| `Defeated(instance string, epoch uint64, source string, sequence uint64, enemy string, now int64) (DungeonSnapshot, error)` | 推进一条战斗事实 |
| `View(playerID, now int64) (DungeonSnapshot, error)` | 所有者查看进度 |
| `Reward(playerID int64) (season, amount, resolvedAt int64, err error)` | 给领奖事务提供依据：赛季、奖励数额、结算时刻 |

组件在 `OnInitFinish` 里校验两份 DAO 的存档。

## 数据

| 位置 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `DungeonDao`（`db/def/dungeon.go`） | `OwnerID`、`Season`、`ExpReward`、`ResolvedAtUnix` | 是 | 否 |
| `DungeonLevelDAO`（`db/dungeon_level.go`） | 关卡状态机。它是 `level.LevelDAO` 的别名 | 是 | 否 |
| `PlayerDao.Dungeon`（类型 `PlayerDungeonState`） | `Claims`：已领的局和它的结算时刻。`Clears`：每个赛季的通关数。`TotalClears`：总通关数 | 是 | 否 |

前两个 DAO 属于 `Dungeon` 实体。客户端从 `DungeonClaim` 的应答里看到通关数。

模块没有配置表，也没有配置键。

## 错误码

定义在 `internal/errors/dungeon.go`。

| 码 | 含义 |
| --- | --- |
| `dungeon_invalid` | 参数无效，或者同一个 ID 的内容冲突 |
| `dungeon_owner` | 不是这局的所有者 |
| `dungeon_unfinished` | 还没成功通关 |
| `dungeon_window` | 领奖窗口已关闭 |
| `dungeon_full` | 领奖账本或赛季计数到了上限 |

事件串局、旧序号、同序号内容冲突由 `gameplay/level` 自己的错误拒绝，比如 `level.ErrStale` 和 `level.ErrConflict`。经验溢出时返回的是 profile 的错误码。

## 日志

日志都在 `game/controllers/dungeon.go` 里写。

| 时机 | 级别 | 消息 |
| --- | --- | --- |
| 开局确认 | Info | `dungeon: open confirmed` |
| 领奖确认 | Info | `dungeon: claim confirmed` |
| 战斗事件返回了最终结果 | Debug | `dungeon: terminal result confirmed` |
| 查看或领奖端点遇到内部错误 | Error | `dungeon: view failed`、`dungeon: claim failed` |
| 排行榜投影失败 | Warn | `dungeon: committed clear not yet projected` |

日志里带局号、实例和代数、经验、赛季。战斗事件的接口没有玩家号，所以那条 Debug 日志里也没有。

## 和其他模块配合

- 装了 [leaderboard](../leaderboard/README.md)：领奖提交之后，把这名玩家该赛季的通关数用 `leaderboard.SubmitSeason` 投影到排行榜，只升不降。投影失败时应答里的 `BoardPending` 为 true。领奖窗口内再领一次会重试投影。窗口之外用 `controller.RefreshLeaderboard(ctx, playerID, season)`，它从 Player 保存的计数恢复排行榜，不会再发奖。
- 装了 [task](../task/README.md)：副本首次领奖时，任务事件 `dungeon.claimed` 记 1 次，和领奖在同一笔事务里。重复领取不计。

## 测试

```sh
roost module verify dungeon
```

自带用例在进程内运行，使用真实 Nest、生成的 Sender 与 controller 以及两个 DAO 的持久形态，提交器和排行榜传输采用内存实现，不经过真实 MongoDB、WAL、Redis 和 NATS，也不覆盖跨进程部署和崩溃后恢复。

## 限制

- `Defeated` 信任调用方，不校验战斗是否真实发生，击杀事实需由战斗服务保证。
- 不含战斗、怪物、掉落表、多人副本、扫荡与体力消耗；实时多人副本或客户端判定的单机关卡不适合直接使用。
- 不做跨服路由与跨服战斗仲裁，领奖时 `Dungeon` 和 `Player` 必须由同一个 game 进程持有。
- 副本实体不会自动销毁，关卡状态不会清除，ID 不可复用；领奖窗口及保留期结束后需由工程自行归档和清理。
- 通关奖励默认固定为 100 经验（开局写入 `DungeonDao.ExpReward`），不含按关卡或评分的奖励表；自定义规则见[改关卡规则](#改关卡规则)和[换一种奖励](#换一种奖励)。
- 领奖窗口（4 小时，含边界）以首次通关时服务端保存的 `ResolvedAtUnix` 为准，超时返回 `dungeon_window`（已领过的局超时后再查同样返回该码）。
- 单局最多 4 个事件来源（每个来源仅记最近序号和摘要），第 5 个来源会被拒绝，来源名应固定为少量常量；账本满 128 条（仅清理窗口关闭且过 10 分钟宽限的旧记录）或赛季满 8 季时返回 `dungeon_full`，不会淘汰有效记录，跨季归档需由工程自行设计。
- 冷加载时关卡定义的 hash 与旧存档不一致会拒绝恢复，修改已上线的 `Program()` 必须保留旧定义或显式迁移；两份 DAO 残缺或身份不符时不能继续领奖。
- `event.DungeonClaimed` 监听只能修改同一个 Player，出错必须把错误返回给 Nest，吞掉错误会导致半笔提交。
- 排行榜投影在领奖事务之外执行，失败时仅置 `BoardPending` 并记一条 Warn，没有后台自动重试，需再次领奖或调 `RefreshLeaderboard` 恢复；默认使用 leaderboard 缺省榜，若该榜还有其他积分来源需自行统一规则。
- 成功日志在提交返回后写入，重复确认会重复记录，不可当作资产流水。
- 玩家 TCP 接入由连带安装的 [enter](../enter/README.md) 代办，接通真实客户端还需配置认证器并执行 `roost config enable player-tcp`。
- `game-demo` 中的副本仍是独立实现，未切换到本模块，不能将其作为本模块的用法参考。
