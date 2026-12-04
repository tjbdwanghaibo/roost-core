# task

给玩家加每日、每周和永久任务。任务进度只由服务端推进：别的功能在一件事第一次生效时上报一个事件，task 把它记到匹配并且已经解锁的任务上。客户端只能领奖，奖励和“领过了”在同一笔事务里写下。

```sh
roost module add task
```

依赖 [wallet](../wallet/README.md)，装 task 时会把它一起装上，同时装上“消费计数”联动。还要求工程有 nest Mod 和配置表功能，实体名是 `Player`，目录是 `-template game` 生成的形状。没有别的模块依赖 task。

[checkin](../checkin/README.md)、[shop](../shop/README.md)、[stamina](../stamina/README.md)、[profile](../profile/README.md)、[dungeon](../dungeon/README.md)、[bag](../bag/README.md)、[leaderboard](../leaderboard/README.md) 中任意一个也装着时，对应的联动文件会自动写入，见[和其他模块配合](#和其他模块配合)。

## 加一个任务

任务都写在配置表 `configs/table/task.csv` 里。加一行，再运行 `roost generate`：

```csv
id,event,period,target,previous,reward_kind,reward_id,reward_count,disabled,object_kind,object_id,mode
4,battle.won,daily,5,0,coins,0,50,false,,0,
```

这一行表示：每天赢 5 场战斗，奖 50 金币。运行期沿用 configdata 的请求快照和热更，改表后不用改代码。代码里也没有指向表中某一行的常量。

### 配置表的列

表结构在 `configs/schema/task.go`（`Task{ID, Event, Period, Target, Previous, RewardKind, RewardID, RewardCount, Disabled, ObjectKind, ObjectID, Mode}`）。

| 列 | 含义 |
| --- | --- |
| `id` | 任务号，只接受 1～4096（`TaskMaxID`） |
| `event` | 推进它的事件名，不能为空 |
| `period` | `daily`、`weekly` 或 `permanent` |
| `target` | 目标次数，必须为正 |
| `previous` | 前置任务号，0 表示没有 |
| `reward_kind` | 奖励种类。内置 `coins`；装了 bag 时多一个 `item` |
| `reward_id` | `coins` 必须为 0；`item` 是道具号 |
| `reward_count` | 奖励数量，必须为正 |
| `disabled` | 停用 |
| `object_kind` | 可省。空表示不限定对象。限定对象时只能填联动支持的种类，见“购物任务” |
| `object_id` | 可省。不限定对象时为 0，限定对象时必须为正 |
| `mode` | 可省或留空，表示累计任务。唯一的非空值是 `held`，见“持有任务” |

周期名和上限是 `game/components/task/catalog.go` 里的常量：`TaskPeriodDaily`、`TaskPeriodWeekly`、`TaskPeriodPermanent` 和 `TaskMaxID = 4096`。

### 缺省的三行

| id | event | 周期 | 目标 | 奖励 |
| --- | --- | --- | --- | --- |
| 1 | `checkin.claimed` | 每日 | 签到 1 次 | 20 金币 |
| 2 | `wallet.spent` | 每日 | 消费 3 次 | 30 金币 |
| 3 | `dungeon.claimed` | 每日 | 副本领奖 10 次 | 100 金币 |

### 哪些行不可用

下面这些行既不能推进，也不能领奖：ID 不在 1～4096、目标不为正、事件名为空、周期不认识、奖励种类没登记（例如没装 bag 却配了 `item`）、奖励校验不过。前置任务成环、不存在、停用、不可用，或者周期既不同于本任务也不是永久时，这个任务也整体不可用。

不可用的行，`Advance` 和 `Claim` 答 `task_unknown`，`Report` 直接跳过。工程自带的 `TestTaskCatalogEntriesAreUsable` 会检查你的表：每一行没停用的任务都必须可用，停用的行跳过。

## 让自己的功能推进任务

在自己的、已经锁住 Player 的 Nest handler 里，事情第一次生效之后调 `Report`：

```go
if err := target.Task().Report("battle.won", 1, nowUnixMilli); err != nil {
	return err
}
```

然后在任务表里加一行 `event` 为 `battle.won` 的任务。事件名没有登记表，任务表 `event` 列里写的字符串就是事件名。

handler 的目标参数写生成的 `view.ITaskEntity`。同一笔里还要用别的组件时，写 `view.PlayerEntity`。`nowUnixMilli` 是 Nest 给这条消息冻结的业务时间，不采信客户端时间。

`Report` 返回的错误要原样返回给 Nest。吞掉错误会提交半笔业务。`Report` 不判重，调一次记一次，所以只在事实第一次生效时调。

### 不想直接依赖 task

如果你的功能已经发布一个“首次生效”的实体事件，可以照 `with/shop` 的写法，在 task 的组件包里放一个单独的联动文件。组件上写一个 `//roost:listen` 的 `On<事件名>(ev event.<事件名>) error`，在里面调 `c.Report`。

### 从玩家事务之外推进

房间结算给每名玩家记一场、GM 这类不在该玩家事务里的调用方，用生成的 Sender：

```go
err := sender.NewTaskReportSender(client).Sync_TaskReport(ctx, playerEntityID, event, n)
```

按任务号推进用 `sender.NewTaskAdvanceSender(client).Sync_TaskAdvance(ctx, playerEntityID, taskID, n)`。这两个入口只给服务端用，客户端调不到。它们不带去重，消息重发会多记，调用方要自己保证只发一次。

## 组件方法

任务是挂在 Player 上的组件 `task.Component`。逻辑、类型号 `task.CompTypeTask` 和工厂登记在 `game/components/task/task.go`，对外接口在 `game/view/component_task.go`。在 handler 里经 `Task()` 拿到它。

| 方法 | 作用 |
| --- | --- |
| `Report(event string, n, nowUnixMilli int64) error` | 所有不限定对象、`Event` 等于 `event`、当时已解锁的任务各加 `n`，封顶在目标。没有匹配的任务时什么都不写。事务内联动用这个 |
| `Advance(taskID, n, nowUnixMilli int64) (int64, error)` | 按任务号推进，返回推进后的进度。任务未解锁，或者任务限定了对象，答 `task_incomplete`，拒绝前不写 |
| `Claim(taskID, nowUnixMilli int64) (TaskClaimResult, error)` | 发奖并记下“领过了”。`TaskClaim` 协议用的就是它 |

`n` 不为正时，`Report` 和 `Advance` 都答 `task_count_invalid`。`TaskClaimResult` 是 `view.TaskClaimResult{Reward, RewardKind, RewardID, Balance}`。

### Nest handler

都在 `game/handler/` 下，用 `rollback=undo`，持久级别取缺省的 async。

| handler | 文件 | 调用方式 |
| --- | --- | --- |
| `handlerTaskClaim` | `task_claim.go` | `TaskClaim` 协议 |
| `handlerTaskReport` | `task_report.go` | 只给服务端，`Sync_TaskReport` |
| `handlerTaskAdvance` | `task_advance.go` | 只给服务端，`Sync_TaskAdvance` |

## 领奖

客户端发 `TaskClaim` 领一个已完成任务的奖励。协议定义在 `protocol/def/task_claim.go`，目标取登录会话的玩家，请求里不用带玩家号。

| 消息 | 字段 |
| --- | --- |
| `TaskClaimRequest` | `TaskID`：任务表里的任务号 |
| `TaskClaimResponse` | `Code`、`Reason`、`TaskID`、`Reward`、`Balance`、`RewardKind`、`RewardID` |

`Reward` 是这次到账的数量。`RewardKind` 和 `RewardID` 说明是哪种资产：`coins` 时 `RewardID` 为 0，`item` 时是道具号。`Balance` 是领完之后的金币余额，道具奖励不改变它。

每日和每周任务在一个周期里能领一次，永久任务终身一次。同一周期再领答 `task_claimed`。奖励方拒绝时什么都不改，例如背包满了，腾出位置后可以再领。

奖励按领取时的配置读，完成时不冻结。改了目标会影响还没领的任务，已经领过的不会重开。

## 周期与清零

| 周期 | 怎么切分 |
| --- | --- |
| `daily` | 按 `clock.BusinessDay`，也就是部署配置的业务时区和每日重置时刻 |
| `weekly` | 先取业务日，再算这一天所在周的周一。周一的业务日起点换周 |
| `permanent` | 永不清零 |

清零是惰性的。周期换了之后，要等这个周期里第一次有效推进，或者第一次成功领取持有任务，才把旧的进度和领奖记录清掉。领奖被拒不会顺便清零。

过期没领的每日、每周任务不能补领，答 `task_incomplete`。时钟回拨不清零，也不会让已经领过的任务重新可领。

## 前置任务

`previous` 指向的任务必须在它自己的当前周期里已经领奖，本任务才解锁。前置只能是同周期的任务或者永久任务。

事件不追溯。一次 `Report` 只推进当时已经解锁的任务，解锁之前发生的事件不会补记到后续任务上。同一个事件也不会在同一次上报里既完成前置、又推进后继。

## 购物任务

装了 shop 时，`shop.bought` 行可以限定对象。一行只有一种匹配方式：

| `event` | `object_kind` | `object_id` 示例 | 一次购买对这一行的作用 |
| --- | --- | ---: | --- |
| `shop.bought` | 空 | 0 | 不管买的是什么，加 `ShopBought.Count` 份 |
| `shop.bought` | `goods` | 42 | 只有 `GoodsID == 42` 时加 `Count` 份 |
| `shop.bought` | `item` | 1001 | 只有 `ItemID == 1001` 时加 `Gained` 个。不同商品可以发同一种道具 |

举个例子：一份商品含 4 个道具，一次买 3 份。不限定对象的行和匹配商品的行各加 3，匹配道具的行加 12。

对象号只是计数的筛选条件。对同一对象的两笔新购买会分别计入。只有第一次生效的 `ShopBought` 才计数，被拒绝的购买和回执重放都不计，提交失败时一起回滚。

`item` 只统计从商店获得的道具，不统计其他来源的入账，也不按购买后的库存快照 `Held` 累加。

限定对象的行必须用联动支持的种类和正的对象号。种类拼错、只填了一半、对应联动没装的行不可用，不会降级成不限定对象的任务。

## 持有任务

持有任务在领奖时核对玩家当前背包，不累计进度，也不消耗道具。装了 bag 就能用，不要求装 shop。

```csv
id,event,period,target,previous,reward_kind,reward_id,reward_count,disabled,object_kind,object_id,mode
10,bag.held,daily,3,0,coins,0,20,false,item,1001,held
```

玩家领奖时，task 在同一个 Player 的 Nest 事务里读 `Bag.Count(1001)`，当前至少有 3 个才发奖。购买、邮件、GM 发放等任何来源的道具都算。拥有 3 个后丢掉 1 个就不能领，补回 1 个又能领。领过之后本周期不能再领。这里的 `event` 只是配置标记，不能当作库存事件上报。

持有行不进事件索引，不写 `Progress`。`Report`、`Advance` 和客户端发来的数字都不能代替当前背包。

一行持有任务必须满足：`event` 是 `bag.held`，`object_kind` 是 `item`，`object_id` 为正，`bag.ItemRule` 认这个道具，目标在 `1..bag.MaxStack` 之间。只热更道具表时也会重新判定：道具下架时这一行不可用，重新上架又可以用。单个道具的入账上限后来调低，不会抹掉玩家已有的合法库存，领奖仍按实际 `Count`。

首次领取不需要先有本周期的任务事件。库存足够、前置已解锁时，可以直接领本周期的奖励。成功了才切到新周期并写 `Claimed`。库存不足、奖励被拒或者提交失败时，不清旧记录，也不记已领，之后可以重试。时钟早于存档所属周期时，持有任务不会重新开放。

## 在客户端显示进度

进度没有单独的推送，经 `PlayerDao.Task` 的自身视图同步，只有玩家本人可见。

跨日、跨周后如果还没有新的推进，同步下来的仍是旧周期的记录。客户端要拿 `Day`、`Weekly.Day` 和当前业务日比对，不一致就把累计进度和领奖标记按过期处理。装了 [servertime](../servertime/README.md) 时，当前业务日用它下发的 `Day`。

持有任务的数量另读背包：取 `PlayerDao.Bag.Items[object_id]`（没有条目按 0），显示 `min(当前量, target) / target`。“已领”仍读对应周期的 `Claimed`，解锁仍看前置在本周期有没有领奖。当前库存不是周期计数，跨日时不要把它显示成 0。客户端没有背包视图时，不要从任务进度猜库存，等收到权威状态或者领奖应答再更新。

## 加一种奖励资产

在 `init` 里登记：

```go
RegisterTaskReward("<种类>", TaskRewardHandler{Validate: …, Grant: …})
```

照 `with/bag` 的 `task_bag.go` 写。登记点在 `game/components/task/rewards.go`。

| 回调 | 什么时候调 | 要求 |
| --- | --- | --- |
| `Validate func(TaskReward) error` | 建任务目录时，校验一行奖励是否合法 | 不合法就返回错误，这一行会不可用 |
| `Grant func(view.PlayerEntity, TaskReward) error` | 领奖的同一笔事务里，Player 锁内 | 只改同一个 Player，不做 I/O |

`TaskReward` 是 `{Kind, ID, Count}`。种类为空、回调缺一个或者重名时，`RegisterTaskReward` 会 panic。内置的 `coins` 经 `Wallet().Add` 发放，`RewardID` 必须为 0。

改模块代码时，不要改 `game/components/task/task.go` 里周期和解锁的判断、`TaskState` 的 store 键、错误码码值。也不要给业务代码留“测试时替换任务表”的开关，测试经真实的配置装载换表。

## 数据

状态定义在 `db/def/task.go`，落库并同步，玩家本人可见。

| 字段 | 内容 |
| --- | --- |
| `PlayerDao.Task`（`TaskState{Day, Progress, Claimed, Weekly, Permanent}`） | 每日记录。`Day` 是所属业务日（YYYYMMDD） |
| `TaskState.Weekly`（`TaskPeriodState{Day, Progress, Claimed}`） | 每周记录。`Day` 是那一周的周一（YYYYMMDD） |
| `TaskState.Permanent`（`TaskPeriodState{Day, Progress, Claimed}`） | 永久记录。`Day` 恒为 0 |

任务号只接受 1～4096，所以每个周期的进度和领奖记录各自至多 4096 条，表反复增删也不会无限增长。进度封顶在目标值。永久任务停用或者从表里删掉后，领奖记录保留，同一个 ID 重新出现也不会再发一次奖。

别的模块要读进度，就读 `PlayerDao.Task`，并按[周期与清零](#周期与清零)的规则判断周期。

## 错误码

定义在 `internal/errors/task.go`。

| 码 | 含义 |
| --- | --- |
| `task_unknown` | 任务号不存在、已停用，或者这一行不可用 |
| `task_incomplete` | 本周期没做完、未解锁，或者周期已过 |
| `task_claimed` | 本周期已经领过。永久任务是终身领过 |
| `task_count_invalid` | 推进次数不为正 |

发奖被拒时，应答里是奖励方的码。金币是 `wallet_overflow`。道具是 bag 的 `bag_item_invalid`（道具不在道具表里）、`bag_stack_full`（超过单种上限）或 `bag_kinds_full`（种类已满）。

## 日志

领奖成功时，`game/controllers/task.go` 用 `slog.InfoContext` 记一条，带任务号、奖励种类、道具号、数量和余额。`Report` 不记日志。这条日志在提交返回后才写，幂等确认可能让它重复出现。

## 和其他模块配合

task 的 `with/` 下有八组联动，都是另一个模块也装着时才写入的文件：

| 联动 | 怎么接 | 事件与次数 | 不计数的情况 |
| --- | --- | --- | --- |
| `with/wallet` | `//roost:listen` 的 `OnWalletSpent`（`event.WalletSpent`） | `wallet.spent`，每笔成功扣款 1 次 | `Apply` 命中回执、发放 |
| `with/checkin` | `//roost:listen` 的 `OnCheckinClaimed`（`event.CheckinClaimed`） | `checkin.claimed`，每次成功签到 1 次 | 当日重复签到被拒 |
| `with/shop` | `//roost:listen` 的 `OnShopBought`（`event.ShopBought`） | `shop.bought`：不限定对象或指定商品按份数，指定道具按实际发货量 | 购买回执重放。扣款另记一次 `wallet.spent` |
| `with/stamina` | `//roost:listen` 的 `OnStaminaSpent`（`event.StaminaSpent`） | `stamina.spent`，实际消耗的点数 | 无，每次成功 `Spend` 都计 |
| `with/profile` | `//roost:listen priority=10` 的 `OnProfileLevelUp`（`event.ProfileLevelUp`） | `profile.level_up`，提升的等级数（`To-From`），连升多级按差值计 | 无 |
| `with/dungeon` | `//roost:listen` 的 `OnDungeonClaimed`（`event.DungeonClaimed`） | `dungeon.claimed`，副本首次领奖 1 次 | 已经领过的副本 |
| `with/bag` | 登记 `item` 奖励和持有任务的库存读取 | 不产生事件。库存判定、奖励和领奖在同一笔事务里 | — |
| `with/leaderboard` | 登记 `leaderboard.OnSubmitted`，在事务之外 | `leaderboard.submitted`，rank 成功答复 1 次 | 无，同分重放也计数 |

前七组都和原业务在同一笔 Player 事务里，提交失败一起回滚。profile 的升级事件有多个监听方，task 用 `priority=10` 排在活动、属性、升级邮件之后。其余事件只有 task 一个模块监听，用缺省优先级。

排行榜联动不在事务里。排行提交发生在 Player 事务之外，钩子经独立的 `Sync_TaskReport` 尽力推进。推进失败不会撤销排行提交，只由 leaderboard 的钩子执行器记一条 Warn。任务表里没有未停用的 `leaderboard.submitted` 任务时，钩子直接返回，不发 Nest 请求。缺省的表里就没有这种任务。

[scene](../scene/README.md) 模块的实体事件 `event.SceneRegion`（进入或离开区域）可以用来推进任务，但模块库里没有现成的监听，需要自己写。

## 测试

```sh
roost module verify task
```

模块自带的用例使用真实的 Nest 引擎、生成的 DAO 和 Sender、真实的配置装载；存储层使用内存提交器，排行榜联动里的 Rank 使用内存模拟，不经过真实的 TCP、WAL、MongoDB、NATS，也不跨进程。

用例装载的是自带的样例任务表（`game/handler/task_test.go` 的 `taskSampleRows`，和缺省的三行相同），写到临时目录里装载，不读工程的 `configs/table/task.csv`。`with/bag` 和 `with/shop` 的用例还自带两件道具（1001、1002）和两件商品（1 号、1001 号），覆盖工程表的同号行，工程别的表原样带上。所以修改工程任务表、道具表、商品表不会破坏自带用例。

工程自己的表由 `roost generate` 时的表校验、`TestTaskCatalogEntriesAreUsable`（任务）和 bag 的 `TestBagAcceptsTheItemsOfTheProjectItemTable`（道具）检查。

## 限制

- 客户端不能推进任务，任务完成后也不会自动发奖，须由客户端发 `TaskClaim` 领取。
- 不带接取/放弃、可见性条件、多目标组合、积分活跃度宝箱和完成推送；成就点数、多级成就、全服进度或跨服务恰好一次任务请另行实现。
- `Report`、`Advance` 和服务端 Sender（`Sync_TaskReport`、`Sync_TaskAdvance`）都不判重，调用方须确保只在事实首次生效时上报；事务内事件监听返回的错误必须原样交还 Nest，避免提交半笔业务。
- 排行榜联动在事务外尽力推进，同分重放也会计数，不能用来发要求恰好一次的结算奖励（结算奖励请使用结算模块自己的首次提交事件，如 `dungeon.claimed`）。
- 跨日、跨周后在下次有效推进前仍保留旧周期记录，客户端需用 `Day`、`Weekly.Day` 与当前业务日比对；过期未领的每日、每周任务不能补领。
- 奖励按领取时的配置表读取，热更目标或奖励会影响未领任务。
- 任务号范围固定为 `1`～`4096`。任务号、周期、前置关系和对象语义上线后不要修改或复用，下线请改 `disabled`、变更规则请用新号。
- 不可用的配置行在装载时不报错（`Report` 跳过，`Advance`/`Claim` 答 `task_unknown`），改表后请跑 `TestTaskCatalogEntriesAreUsable` 检查。
- `RegisterTaskReward` 只能在 `init` 中调用，空名、缺回调或重名会 panic。
- 持有任务只在领奖那一刻核对背包库存，不记录历史达标；购物任务的 `item` 行只统计商店购入，不统计邮件或 GM 发放。
- 领奖日志在提交返回后写入，幂等重放可能重复，不能用作资产流水；所有入口仅在持有该 Player 的进程内有效。
