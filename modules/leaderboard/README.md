# leaderboard

给游戏加一张排行榜：客户端读前 N 名和自己的名次，服务端别的功能把分数报上去。

榜的数据不在游戏服，在框架托管的 **rank 服务**里。rank 只给数字排名，不关心数字代表什么。这个模块是游戏服这一侧的约定：有哪张榜、多少分算合法、客户端怎么读、服务端怎么提交。缺省是一张全服总分榜，只有一个周期。

```sh
roost module add leaderboard
```

不依赖别的模块。业务服务要在 `roost.yaml` 里 `uses: [rank]`，工程还没有托管 rank 时，安装器会一起声明并接上。没有模块依赖它。装了 dungeon、task 或 activity 时会多出联动，见“和其他模块配合”。

## 用法

### 提交分数

玩家的总分由产生分数的功能自己保存。先在自己的 Nest 事务里把总分改好并提交，再在事务之外把当前总分报给榜：

```go
// 自己的 Nest 事务提交之后、在端点里（事务之外）：
if _, err := leaderboard.Submit(ctx, registry, playerID, total); err != nil {
    slog.Warn("score not on the board yet", "player_id", playerID, "total", total, "err", err)
}
```

提交时按下面几条做：

- `total` 是玩家当前总分的快照，不是这次加了多少。同一个总分提交多少次、先后顺序怎样，榜上都是同一个数。
- 总分为正时才提交。缺省下限是 1，0 分会被拒。
- 不要在 Nest handler 里调 `Submit`。它是跨进程调用，handler 里不等网络。
- 重放时发现分已经加过，照样提交当前总分。上一次可能正好没报上榜。
- `Submit` 返回错误时不要回滚，也不要让玩家的这次操作失败。记一条 Warn，继续。之后重试这次调用，或者等这名玩家下一次分数变动把它带上。
- 参数被拒时返回带码错误，见“错误码”。这时没有向 rank 发出调用，重试没有用，要改调用方。

没有让客户端提交分数的协议。

### 读榜

模块带两条只读协议。查的是谁取自已认证的会话。读哪张榜、哪个周期由服务端定，请求里没有榜名。

| 协议 | 作用 |
| --- | --- |
| `LeaderboardTop` | 读前 `Limit` 名，连同调用者自己的位置 |
| `LeaderboardMe` | 只读调用者自己的名次和分数。给只刷新“我在哪”的界面用，少读一页 |

`LeaderboardTopRequest`：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `Limit` | int32 | 要几行。不填或为负按 `leaderboard.default_top`，超过 `leaderboard.max_top` 按 `max_top` |

`LeaderboardTopResponse`：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `Code` | int32 | 0 表示成功 |
| `Reason` | string | 失败原因 |
| `Rows` | []LeaderboardRow | 按名次从高到低，至多 `Limit` 行 |
| `Total` | int64 | 读这一页时榜上的总人数 |
| `MyOnBoard` | bool | 调用者是否在榜上 |
| `MyRank` | int64 | 调用者的名次，没上榜为 0 |
| `MyScore` | int64 | 调用者的分数，没上榜为 0 |

`LeaderboardRow`：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `Rank` | int64 | 名次，从 1 起 |
| `PlayerID` | int64 | 玩家号 |
| `Score` | int64 | 该玩家在榜上的分数 |

`LeaderboardMeRequest` 没有字段。`LeaderboardMeResponse`：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `Code` | int32 | 0 表示成功 |
| `Reason` | string | 失败原因 |
| `OnBoard` | bool | 是否在榜上 |
| `Rank` | int64 | 名次，没上榜为 0 |
| `Score` | int64 | 分数，没上榜为 0 |

没上榜是正常的回答：`Code` 为 0，`OnBoard`（或 `MyOnBoard`）为 false。客户端先看这个标记，再用名次和分数。

排序规则：分高的在前。同分时，先达到这个分数的在前。时间取 rank 服务业务时钟的毫秒，同一毫秒内达到同分的两名玩家，玩家号小的在前。

每一行的名次和分数来自同一次读取。rank 服务读失败时，带码的错误原样给客户端，不带码的记日志、回内部错误。

端点 `HandleLeaderboardTop` 和 `HandleLeaderboardMe` 在 `game/controllers/leaderboard.go`。它们直接调 rank 服务，不经过 Nest，不取任何实体锁。

### 服务端函数

都在 `game/modules/leaderboard` 包里。

| 函数 | 作用 |
| --- | --- |
| `Submit(ctx, registry, playerID, total) (Standing, error)` | 把玩家当前总分的快照提交到当前周期的榜，返回提交之后他的位置 |
| `SubmitSeason(ctx, registry, season, playerID, total) (Standing, error)` | 同上，周期由调用方指定。给总分按周期分开存的功能用 |
| `Client(registry) (svcrank.Rank, error)` | 取 rank 服务的客户端 |
| `CurrentBoard() svcrank.Board` | 当前周期的榜，读榜的端点和 `Submit` 都用它 |
| `CurrentSeason() int64` | 当前周期号，缺省读配置的 `leaderboard.season` |
| `Board(season int64) svcrank.Board` | 某个周期的榜在 rank 服务里的身份，缺省全服一张（`svcrank.ScopeGlobal`） |
| `ValidateScore(total int64) error` | 检查总分是否在 `[min_score, max_score]` 之内 |
| `TopLimit(requested int32) int` | 把客户端要的条数收进 `[1, max_top]` |
| `PlayerScore(playerID, total int64) svcrank.Score` | 把玩家号和总分组成交给 rank 的一条分数 |
| `StandingOf(entry svcrank.Entry, found bool) Standing` | 把 rank 的回答换成 `Standing` |
| `CurrentConfig() Config` | 读当前配置 |
| `UseConfig(value Config)` | 换上一份配置。进程启动时调一次，测试里也可以用 |

`Standing{OnBoard, Rank, Score}` 是一名玩家在榜上的位置。`OnBoard` 为 false 时，`Rank` 和 `Score` 都是 0。

`CurrentSeason` 和 `Board` 在 `leaderboard_board.go`，这个文件归工程所有，可以改。其余函数在 `leaderboard.go` 和 `leaderboard_config.go`。

### 在提交成功时做点别的

在 `init` 里登记一个钩子：

```go
func init() {
	leaderboard.OnSubmitted("myfeature", func(ctx context.Context, registry *app.Registry, s leaderboard.Submission) error {
		// 在事务之外执行。可以再发一条 Nest 消息，不能直接操作实体
		return nil
	})
}
```

`Submission{Board, PlayerID, Total, Standing}` 带着这次提交的榜、玩家号、总分和提交后的位置。

钩子只在 `init` 里登记。每次 `Submit` 或 `SubmitSeason` 得到 rank 的成功答复之后，钩子按名字顺序执行。钩子返回错误只记一条 Warn，不影响提交结果。名字为空、钩子为 nil、名字重复会 panic。

它的含义是“rank 答复了这次提交成功”。重复提交同一个快照也会触发，所以只能当通知用。

### 改成别的榜

数值改配置，改完重启进程：

| 需求 | 做法 |
| --- | --- |
| 换成别的榜，比如通关次数榜 | 改 `leaderboard.board_id` 和分数范围。上线后改 `board_id` 等于换一张空榜 |
| 一屏更长 | 改 `leaderboard.max_top`，不超过 200 |
| 手动换周期 | 改 `leaderboard.season`。读和写都落到新的空榜上，旧榜原样留在 rank 里 |

榜的范围和周期的算法改 `game/modules/leaderboard/leaderboard_board.go`：

| 需求 | 做法 |
| --- | --- |
| 分区榜 | 把 `Board` 里的 `Scope` 改成 `svcrank.ScopeServer`，`ScopeID` 填区号 |
| 按日历自动换周期，比如赛季、周榜 | 改 `CurrentSeason()` 的函数体 |

按业务日每 7 天一个周期的写法（`clock` 是 `infra/base/clock`）：

```go
return int64(clock.BusinessDay(clock.Now()))/7 + 1
```

按周期分榜时，持有总分的功能也要按周期分开存总分，并改用 `SubmitSeason`。先取一次周期号，事务里按它记总分，事务外按同一个周期号提交。如果事务里取一次、提交时再取一次，跨周期边界的那次提交会把上一期的总分报进新榜，而榜只升不降。

改了缺省值或这两个函数，同时改 `leaderboard_board_test.go`，它把缺省的数钉住。

`leaderboard.go` 里 `SubmitSeason` 用 `UpdateMax`、请求号留空，这个写法不要改。带请求号时，rank 对分数没变的提交也要写一次。重放很多时，同一名玩家的这些写会互相冲突，连输 8 次就返回 `svcrank.ErrConflict`。

## 配置

没有配置表。配置在业务服务配置（`configs/service/config.<服务>.yaml`）的 `leaderboard:` 段，安装器会把缺省值写进去。声明在 `game/modules/leaderboard/leaderboard_config.go`。

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `leaderboard.board_id` | `total` | 榜在 rank 服务里的名字，是存储键的一部分。只能用小写字母、数字、`_`、`-`，1 到 64 字节 |
| `leaderboard.season` | 1 | 当前周期号，必须为正 |
| `leaderboard.min_score` | 1 | 能上榜的最小总分，含 |
| `leaderboard.max_score` | 1000000000000 | 能上榜的最大总分，含。用来挡住算错的值 |
| `leaderboard.default_top` | 10 | 查前 N 名不填条数时给几条，至少 1 |
| `leaderboard.max_top` | 50 | 查前 N 名的条数上限，1 到 200 |

跨键规则：`min_score` 不能大于 `max_score`，`default_top` 不能大于 `max_top`。

`go run ./cmd/<服务> --check-config` 和 `roost config check` 会按声明和跨键规则检查。进程启动时装载一次，之后用 `CurrentConfig()` 读。

## 数据

模块不往任何实体上加字段。玩家的总分由产生分数的功能保存在它自己的状态里，榜只是那个数的投影。

榜上只有玩家号和分数。

## 错误码

模块没有自己的错误码。提交的参数被拒时，返回 rank 服务的带码错误：

| 错误 | 码 | 什么时候返回 |
| --- | --- | --- |
| `svcrank.ErrScoreInvalid` | 540104 | 总分不在 `[min_score, max_score]` 之内 |
| `svcrank.ErrOwnerInvalid` | 540102 | 玩家号不为正 |
| `svcrank.ErrBoardInvalid` | 540101 | 周期不为正，或榜不合法 |

## 和其他模块配合

本模块自己不带联动文件。下面三个模块装了 leaderboard 之后会多出联动：

- 装了 [dungeon](../dungeon/README.md)：领奖提交之后，把赛季通关数用 `SubmitSeason` 投影到榜。失败时应答里的 `BoardPending` 为 true，可以重试或用恢复入口补上。
- 装了 [task](../task/README.md)：登记 `OnSubmitted`，排行成功提交时推进任务。这是尽力通知，重放会重复计数。
- 装了 [activity](../activity/README.md)：按活动实例的身份隔离出活动榜。结算前由业务冻结结果。

## 限制

- 分数只升不降。提交用的是 rank 的 `UpdateMax`，新的总分不比已存的高就不写。会下降的分数（比如天梯分）不能用这个入口。
- 一个错的大数提交上去之后压不下来。知道自己的分数到不了缺省上限时，把 `leaderboard.max_score` 调低，挡得更早。
- 只能提交总分快照，没有“加 delta”的入口，也不带幂等键。增量要先在自己的状态里累加成总分。
- 提交和改总分的事务不是原子的，榜在另一个进程里。`Submit` 失败时榜上暂时落后，靠重试或这名玩家下一次分数变动补上。
- 只有一张榜可读。两条协议固定读 `CurrentBoard()`，`SubmitSeason` 只能选周期，不能选榜。多张榜、读历史周期的榜要自己写端点。
- 不会自动换周期，也没有清榜的入口。周期号一变，读写都落到一张新的空榜上，旧榜原样留在 rank 里。
- 不发周期奖励。要发奖，由工程在换周期之前自己读榜发放。
- 总分如果是终身累计，玩家在新周期的第一次提交就是他的终身总分。要让新周期从 0 起算，由持有总分的功能按周期分开存。
- 榜的范围和按日历换周期的算法是 Go 代码，改配置改不了。要改 `leaderboard_board.go` 后重新发版。
- 榜上不存名字、头像这类显示资料。客户端按玩家号另取。
- 只能读榜头，没有翻页协议。一次至多读 `leaderboard.max_top` 行，rank 服务自己的页上限是 200。
- `LeaderboardTop` 里调用者不在这一页时，“我的位置”是紧接着的第二次读取，和榜头可以相差一瞬。第二次读失败时整条请求按失败回答。
- `OnSubmitted` 是尽力通知。失败只记日志，重放会重复触发，不能用它发需要恰好一次的奖励。
- 取不到 rank 的客户端时，进程启动检查失败，起不来。先确认业务服务 `uses: [rank]`。
- 读榜和提交都是跨进程调用，受 rank 服务可用性影响。
- 分数会升会降的天梯、多张并存的榜、要翻整张榜、榜上要带展示快照，这几种情形不适合直接用这个模块，要自己直接调 rank 服务的接口。“总分在自己的事务里、榜是事务外的快照投影”这套提交约定可以照搬。

## 测试

```sh
roost module verify leaderboard
```

模块自带的用例是离线的。端点的用例跑在真实的 rank 存储实现 `svcrank.RedisStore` 上，它背后的 Redis 换成了测试里的内存存储。`game/modules/leaderboard` 的用例用只记录调用的替身。真实的 Redis 和 Lua 脚本、并发下的写冲突、跨进程调用、真实 TCP 都没有经过。

用例在模块声明的缺省配置上跑，不读工程的 yaml。工程只改配置、不改代码时，钉住缺省值的用例照样通过，也不会提醒你配置已经不同。要钉住自己的配置值，在用例里用 `UseConfig` 换上它，用例结束时换回原来的值。
