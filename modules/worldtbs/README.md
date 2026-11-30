# worldtbs

给业务服务装一个小型战役宿主 `game/modules/worldcampaign`。业务告诉它一条活动战线上谁打谁，它在每个逻辑回合把这些常驻命令封成一张单，交给 core 的回合引擎 `gameplay/worldtbs` 结算。适合单进程业务服务器上持续的野战：两支军队在不同区接敌后互攻，下一轮第三阵营赶来增援，原来的玩家不用再点一次攻击。

```sh
roost module add worldtbs
```

在含业务服务的生成工程根目录执行。CLI 和工程依赖的 core 都要是带 worldtbs 的版本。

没有依赖，也没有别的模块依赖它。和 `cellworld`、`turn`、`combat` 互不相干，装上它不会改变这几个模块的行为。

装上之后工程里只多出 `game/modules/worldcampaign` 的宿主代码和测试。它不投放怪物或城市，不加协议、Player 状态和管理器，不注册时钟，也不扫全图。什么时候开战、谁在战线上，都由你的业务代码决定。

## 最短用法

```go
// 省略了错误处理。troops 是业务提供的权威部队快照 []worldtbs.Unit
store, err := worldtbs.NewMemoryStore(troops)
campaign, err := worldcampaign.New(worldtbs.Config{ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 4, MaxAttempts: 1}, store)
defer campaign.Close()

front := worldcampaign.Front{11: 22, 22: 11} // 11 和 22 互攻
plan, err := campaign.Seal("ford.1", 1, front) // plan 为 nil 表示没有可打的线，这时不要提交
run, err := campaign.Submit(ctx, *plan)
rows, err := run.Wait(ctx)
```

## 创建战役

战役宿主由服务端显式创建、复用和关闭。安装模块不会启动任何战役。

1. 准备账本。内存账本用 `worldtbs.NewMemoryStore(units)`，传入权威部队快照。本地文件账本用 `worldtbs.OpenFileStore(dir, seeds)`：第一次打开时传入部队快照播种，以后重开已有账本一律传 `nil`，不要重新播种。
2. 用 `worldcampaign.New(cfg, store)` 创建宿主。一份账本只配一个宿主，同一账本反复使用同一个宿主。
3. 停服时先 `campaign.Close()`，再关闭文件账本（`FileStore.Close()`）。

### 引擎配置

`worldtbs.Config` 的字段：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `ZoneWorkers` | 1 到 1024，必填 | 战区 worker 数 |
| `ComputeWorkers` | 1 到 1024，必填 | 计算 worker 数 |
| `MaxActive` | 1 到 8192，必填 | 同时在跑的单数上限 |
| `MaxAttempts` | 1 到 1024，必填 | 每次计算的尝试次数上限 |
| `Compute` | 可选 | 伤害计算函数。不填就用 core 自带的 `worldtbs.DefaultCompute` |
| `RuleID` | 用自定义 `Compute` 时必填 | 规则版本号。不填 `Compute` 时只能留空或填 `worldtbs.DefaultRuleID`（`"worldtbs.v1"`） |
| `DirectSiegeCommit` | 默认关闭 | 只影响攻城（Siege）阶段的构图。本宿主只派野战（Clash）线，可以不填 |

自定义 `Compute` 必须是可信、确定、可重放的纯函数，同样的输入每次都给出同样的结果。`Seal` 会把 `RuleID` 写进单据。规则输出一旦会变，就换一个新的 `RuleID`，并保留旧实现，直到用旧版本封出的待恢复回合全部完成。

## 下达常驻命令

`Front` 是一条活动战线的常驻命令表，类型是 `map[worldtbs.UnitID]worldtbs.UnitID`。键是仍在场的部队，值是它当前的攻击目标，`0` 表示在场但不出手。留在表里的命令跨回合一直有效。

```go
front := worldcampaign.Front{11: 22, 22: 11} // 11 和 22 互攻
front[33] = 22       // 33 增援，攻击 22
front[11] = 44       // 11 换目标
front.Withdraw(22)   // 22 撤退
```

`Withdraw` 会删掉撤退者自己的命令，并把所有指向它的攻击改成 `0`。之后这支部队重新入场，旧的攻击命令也不会恢复。

一个活动集只留一份当前命令。改令和封盘由这条战线的所有者串行执行。鉴权、归属、距离、接敌判定和军令先后都由业务负责。

## 每轮封盘

可信时钟通知这条战线到期时，调用：

```go
plan, err := campaign.Seal(id, round, front)
```

| 参数 | 含义 |
| --- | --- |
| `id string` | 业务为这次封盘分配的稳定单号，不能重复。1 到 128 字节，只能用字母、数字、`-`、`_` 和 `.`；`.` 不能在开头结尾，也不能连用 |
| `round uint64` | 逻辑轮次，从 1 开始。必须大于战线上每个参战部队已结算到的轮次 |
| `front Front` | 当前常驻命令，最多 `worldtbs.MaxMembers`（8192）个成员 |

封盘时宿主只从账本读取每个部队的当前区、迁移代数（Epoch）、已结算轮次和存活状态。每个有效的出手者只派一条 `Clash` 野战线。伤害、反击、归并和提交都由 core 完成。

下面这些命令不会生成攻击线：目标是 `0`、目标已经撤出 `front`、出手方或目标已经阵亡。

返回值的处理：

| 返回 | 含义 | 你要做的 |
| --- | --- | --- |
| `plan != nil` | 封好的单 | 保存原单以备重放，然后提交 |
| `nil, nil` | 这条战线已经没有有效的线 | 撤掉这条战线的唤醒。宿主不会派空单，也不会自己续排 |
| `err != nil` | 单号不合规、轮次无效、成员超限、成员没有权威快照，或者有部队已经结算过这一轮 | 记录并处理这条战线。不要把它当成空战线，也不要因此停掉别的战役 |

有单的情况下，下次什么时候唤醒由业务决定。下一轮直接用同一个 `front` 再封一次。

## 提交和等待结果

直接提交：

```go
run, err := campaign.Submit(ctx, *plan)
rows, err := run.Wait(ctx)
```

`Submit` 的 `ctx` 只管受理。单子一旦被受理，调用方放弃等待也不会取消结算。

也可以放进活动日程，由外部时钟到点派发：

```go
agenda, err := worldtbs.NewAgenda(capacity)
err = agenda.Schedule(due, *plan)

batch, err := agenda.Dispatch(ctx, campaign.Engine, now, limit)
```

`Dispatch` 派发到期时间不晚于 `now` 的单，每次最多 `limit` 张（1 到 4096），不等结算完成。宿主不会启动轮询协程，`now` 由你的时钟传入。

`Dispatch` 返回的批次要先检查批次级的 `err`，再逐张处理 `DispatchResult{ID, Run, Err}`：

- `Err != nil`：记录这一张被拒绝，继续处理下一张。
- 其余的：分别对 `Run` 调 `Wait`。

一张单因为路由过期被拒，不能连带丢掉同批其他单的结果。在业务自己定的并发上限内消费回执，不要在全图范围统一等待。

## 处理失败和恢复

- `Wait` 超时只是你不等了，命令并没有撤销。
- 计算或提交出错，不能当成零伤害的成功处理。
- `store.Results(plan.ID)` 返回已经发布的单元回执，以及整单是否完成。返回 `false` 时，可能已经有一部分单元发布了。

文件账本重开后，用 `store.PendingPlans()` 取出未完成的原单，交给配置了相同 `RuleID` 的宿主重新 `Submit`。不要按最新的位置和命令重新拼一张单，也不要改 `RuleID` 来绕过拒绝。同一张单重复提交不会多扣血，也不会多出事实。

游戏奖励、通知这些外部副作用不在账本里，要用稳定的业务键自己做幂等。

## 参考：宿主 API

`worldcampaign` 包（安装后在 `game/modules/worldcampaign`）：

| 名称 | 签名 | 作用 |
| --- | --- | --- |
| `New` | `New(cfg worldtbs.Config, store worldtbs.SnapshotStore) (*Campaign, error)` | 创建宿主 |
| `Campaign.Seal` | `Seal(id string, round uint64, front Front) (*worldtbs.Plan, error)` | 把常驻命令封成一张单 |
| `Campaign.Submit` | `Submit(ctx context.Context, p worldtbs.Plan) (*worldtbs.Run, error)` | 提交或重放一张单，来自内嵌的 `*worldtbs.Engine` |
| `Campaign.Close` | `Close()` | 关闭引擎，来自内嵌的 `*worldtbs.Engine` |
| `Campaign.Engine` | `*worldtbs.Engine` | 传给 `Agenda.Dispatch` |
| `Front` | `map[worldtbs.UnitID]worldtbs.UnitID` | 常驻命令表 |
| `Front.Withdraw` | `Withdraw(id worldtbs.UnitID)` | 撤退并取消指向它的攻击 |

用到的 core 接口（`gameplay/worldtbs`）：

| 名称 | 签名 |
| --- | --- |
| `NewMemoryStore` | `NewMemoryStore(units []Unit) (*MemoryStore, error)` |
| `OpenFileStore` | `OpenFileStore(dir string, seeds []Unit) (*FileStore, error)` |
| 账本读取 | `Lookup(UnitID) (Unit, bool)`、`Results(planID string) ([]Outcome, bool)`、`PendingPlans() []Plan` |
| `FileStore.Close` | `Close() error` |
| `NewAgenda` | `NewAgenda(capacity int) (*Agenda, error)` |
| `Agenda.Schedule` | `Schedule(due int64, p Plan) error` |
| `Agenda.Dispatch` | `Dispatch(ctx context.Context, e *Engine, now int64, limit int) ([]DispatchResult, error)` |
| `Run.Wait` | `Wait(ctx context.Context) ([]Outcome, error)` |

引擎本身怎么分区并行、怎么归并伤害和反击，见 [WorldTBS 框架文档](../../docs/framework/WORLD-TBS.md)。

## 示例用例

`game/modules/worldcampaign/campaign_test.go` 里有四个用例，测试名都以 `TestWorldCampaign` 开头，可以照着写：

| 用例 | 演示的场景 |
| --- | --- |
| `StandingOrdersAndRelief` | 外部逻辑时刻 10 和 20 各派一轮，提前一刻不会派。同一对部队 HP 从 30/30 变成 26/25，再变成 22/17。第二轮多出第三阵营造成的 3 点伤害回执 |
| `WithdrawRetargetAndDeath` | 第一轮 3 号阵亡。第二轮 4 号撤退、1 号改令，只剩 1→5 一条线。阵亡和撤退的部队不再结算，5 号剩 8 HP。失去最后一条有效线后，`Seal` 返回 `nil, nil` |
| `StaleRouteDoesNotHideResults` | 1 号迁区后 Epoch 从 1 变成 2。同一逻辑时刻派 3 张单，按旧归属封的那张被拒，另外两张分别留下 17 和 16 HP。用旧轮次封盘也会被拒 |
| `RecoverPartialFileLedger` | 文件账本第一次真实提交后注入故障，已发布的 1/2 回执仍然能读。关闭重开后，用默认规则的宿主提交这张原单会被拒绝，换回原 `RuleID` 的宿主重放到 2/2（17/15 HP）。再重放一次不会多扣血，也不会多出事实 |

## 测试

```sh
roost module verify worldtbs --json
go test -count=1 -v ./game/modules/worldcampaign -run '^TestWorldCampaign'
```

## 限制

- 宿主只处理业务已经选出的一个小型活动集。它不会自动发现或合并全图的交战，也不会跨服抢占或认领部队。互相影响的线要由你放进同一个 `Front`。
- 一个部队所在的单还没结算完时，另一张包含它的单会被拒绝。重叠战线要由业务自己调停。
- `Front` 和还没提交的日程只在内存里，进程重启就没了。要在受理前也能容灾，在业务层自己保存常驻命令、封盘输入和持久时钟。
- 文件账本是本地恢复的参考实现，只能单进程独占打开，不能当生产用的分布式数据库。
- 账本不淘汰历史。播种的部队数、受理的单数或编码后的历史超过上限（`MaxStoreUnits`、`MaxStorePlans`、`MaxStoreBytes` = 512 MiB）时返回 `worldtbs.ErrStoreFull`，长期运行要自己规划账本的轮换。
- `Front`、战力、阵营、路由、逻辑时间和 `Plan` 都不能做成客户端可写的参数，否则客户端可以直接改战果。命令要由服务端校验后再写进 `Front`。
- 引擎只比对单据和宿主的 `RuleID`，看不出 `Compute` 的输出变没变。改了输出就换 `RuleID`，旧实现保留到用旧版本封出的待恢复单全部完成。
- 模块不带客户端协议，没有集群容灾，也不做性能承诺。要让客户端下令或看战报，自己加协议。引擎的压测数据见 [WorldTBS 性能文档](../../docs/performance/WORLD-TBS.md)。
