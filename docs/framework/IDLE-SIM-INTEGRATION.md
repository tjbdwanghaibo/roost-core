# 放置模拟框架学习与验收

这篇手册用一个放置经营样例讲 core 怎么接：多工坊生产队列、离线收益箱，加上出售、订单和每日奖励。它解决的是放置类游戏最核心的问题：服务器怎样按自己的时钟，把一段在线或离线时间安全地结算成产出和收益。准备用 core 做放置、模拟经营或挂机类后端时读。第一部分“学习”讲接口怎么用、为什么这样设计；第二部分“验收”讲怎么跑测试脚本、它检查了什么。

想先看一个生成好的工程，在仓库根目录运行下面的命令，步骤见 3.1：

```bash
ROOST_IDLE_SIM_KEEP=1 bash scripts/test-idle-sim-generated.sh
```

样例按“装模块，只写模块没覆盖的部分”组织：

- 建档用 `enter` 模块。
- 金币用 `wallet` 模块。
- 宝石是 `bag` 模块里的一种道具。
- 每日奖励用 `checkin` 模块。
- 生产队列和收益积分没有现成模块，照 [idle 模块](../../modules/idle/README.md)的做法手写：游标只前移整周期，序号单调递增，时钟回拨就拒绝。

样例里的业务数值只用于学习和验收：三个工坊、三种配方，每个工坊四个在途任务和四格待领产物，30 秒离线收益窗口，收益倍率卡，经 checkin 领的每日奖励。配方、产能、离线窗口和经济数值都由游戏自己定义。框架和生成器不带任何放置经营规则，也不生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。

其他游戏类型的手册：[SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)、[卡牌 RPG](CARD-RPG-INTEGRATION.md)、[合成休闲](MERGE-CASUAL-INTEGRATION.md)。

## 第一部分：学习

### 1. 前置阅读

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md)、[DataEngine](guide/03-dataengine.md) 和[时间](guide/10-time.md)。第一次学的话，建议先读完 [SLG 手册](SLG-INTEGRATION.md)的第一部分。建造队列、离线收益和实体定时器的基本接法在那里讲得最细。

这类游戏的核心是**时间结算**：服务器只按自己的业务时钟，在有界的窗口内把一段时间一次积分成产出和收益。客户端不能上报工时、产出、余额或离线时长。

### 2. 状态归属

同一玩家的三个工坊、原料、仓库、金币、宝石、待领收益和操作回执，都属于按静态 sid 归属的 Player。“并行生产”的意思是每个工坊各有自己的时间预算。修改这些状态仍由 Player 的 Nest 锁串行处理。这个样例不需要跨服实体，也不需要分布式事务。

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 建档做过没有、初始金币与宝石 | enter 模块（Player DAO 的 `Enter`） | `roost module add enter`。建档经 `EnterInit`。初始金币（wallet）和初始宝石（bag）在 `event.EnterFirst` 的 Player 监听（`game/entities/player/idle_sim.go`）里发，和建档标记同一笔提交。放置建档要求 `Enter().Built()` | 只装 enter，不装 login / portal。Robot 用夹具鉴权 |
| 金币 | wallet 模块（Player DAO 的 `Wallet`） | 新命令的金币变化经 `Wallet().Add`，和放置存档同一笔提交 | “只做一次”由放置的 `Seq` 回执保证，不用 wallet 的去重窗口。放置自己的 100 万业务上限按读到的余额判断 |
| 宝石 | bag 模块（Player DAO 的 `Bag`，道具号 `GemItem = 1101`） | 脚本往 `configs/table/item.csv` 追加一行。初始 10 颗在 enter 建档那一笔经 `Bag().Add` 发，加速经 `Bag().Remove` 扣 | 次要货币做成道具。进程里要装着道具表，因为 `ItemRule` 读配置快照。正式进程启动时装载 `configs/data`。模块场景的测试由安装器写的 `roost_config_data_test.go` 按同样方式先装载，所以 enter 自带的场景照样能建档 |
| 每日奖励 | checkin 模块（Player DAO 的 `Checkin`） | `daily` 命令在同一笔事务里调 `Checkin().Claim(now)` | 业务日、连续天数加成（连续第 n 天发 10×min(n,7)）和“今天领过没有”都归 checkin |
| 工坊等级、生产队列（工时、投入、产出在入队时冻结）、待领产物 | Player DAO 末尾的 `IdleState`（手写） | 生成的 Player DAO 字段，只在 Nest 事务里经 mutator 修改 | 每个工坊四个在途、四格待领。整个 `IdleState` 是一段业务 JSON |
| 原料、仓库、收益箱、收入等级、倍率期限 | Player DAO 的 `IdleState` | 和队列同一笔事务 | 收益箱封顶 100，仓库 20 格，原料上限 100。仓库里的产品是放置自己的数据，不进 bag，容量照样手写校验 |
| 操作回执（永久命令序号） | Player DAO 的 `IdleState` | 和资产同一笔事务提交 | 账本最多 128 条，满了拒绝新写。回执不记金币快照 |
| 离线收益窗口（`Horizon`） | 业务时间计算 | 最后一条有效新命令之后 30 秒。读视图和定时器都不延长它 | 窗口之外的时间直接丢弃 |
| 在线时的生产唤醒 | Player 的实体定时器 + `IdleWakeTimer` | `roost add timer --entity Player`。节点存在 DAO 里，驱动在到期时投递 Tick | 窗口内每秒唤醒一次。加载后到期的节点只触发一次，框架不追帧 |
| 配置（配方、窗口、周期、上限） | configdata Store / Snapshot | 注册对象定义，Load 时校验，首次初始化时捕获并整份写进存档 | 已有存档沿用初始化时那一代配置 |
| 客户端看到的存档 | 业务视图 `View` / `Receipt` | 在锁内读取，队列深拷贝 | 回执账本另外经查询取得 |
| 登录与账号 | account / Player 静态 sid | 复用正式的生命周期和登录鉴权 | 夹具直接用合成的已鉴权身份。账号链见[玩家接入](PLAYER-ACCESS.md)和 game-demo |

一条命令的处理顺序：

```mermaid
flowchart LR
    A[已鉴权请求] --> B[生成 Sender]
    B --> C[Nest 锁 Player]
    C --> D[按旧窗口积分到 now]
    D --> E[执行命令、留回执、开新窗口]
    E --> F[替换生产唤醒定时器]
    F --> G[WAL 提交（async）]
    G --> H[回复回执]
    G --> I[提交后报告新期限给驱动]
    I --> J[到期投递 Tick：积分一次、排下一次]
```

业务写 handler 时不写 durability，用缺省的 `async`。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔（缺省 10ms）。回复时也不保证 Mongo 已经投影，见 [DataEngine](guide/03-dataengine.md)。

### 3. 生成工程并调用

#### 3.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_IDLE_SIM_KEEP=1 bash scripts/test-idle-sim-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成工程在其中的 `project/`。脚本做的就是一个新工程的接入步骤：

1. 建工程：`roost project new idle-sim-practice -module example.com/idle-sim-practice -template game`。
2. 装模块：`roost module add enter wallet bag checkin`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 来装。Player 的主 DAO 和玩家 TCP 接入由安装计划代办，不用再 `add dao Player`。然后运行 `roost add timer --entity Player`。
3. 写业务。只改这几处：
   - 在 `db/def/player.go` 的 `PlayerDao` 末尾（模块字段之后）加 ``IdleState string `store:"idle_state" dao:"nosync"` `` 和 ``IdleWakeTimer int64 `store:"idle_wake_timer" dao:"nosync"` ``。
   - 在 `configs/table/item.csv` 追加宝石一行 `1101,宝石,0`。
   - 放入业务包 `game/modules/idlesim/`、定时回调 `game/entities/player/timer_handlers.go`、建档监听 `game/entities/player/idle_sim.go` 和 handler `game/handler/idle_sim.go`。
4. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> idle-sim`。它会安装业务 PB、已鉴权 TCP 到 Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
5. 运行 `roost generate`，生成组件、访问器和 Sender。不要手改生成文件。

加字段后 generate 会打印 `WARN: … new stored key "idle_state" …`。这是 DAO 持久键变化的提示。加字段不需要迁移，老文档会读成零值，见第 7 节。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装配好 Player 的定时器驱动：绑定 Nest，启动和停止投递循环，业务时间用驱动缺省的 `fctx.Now`。`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线业务都不用手写。

测试里会看到 `TimerDriver.SetClock` / `Bind` / `DeliverDue` / `Start` / `Stop`。那是用例自己搭 Nest、控制投递时机用的替身接线，生产装配不要照抄。

#### 3.2 阅读顺序

进入 `project/` 后按下面的顺序读。括号里是仓库内的源文件。

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/idlesim/rules.go`（[rules.go.txt](../../scripts/testdata/idle-sim/rules.go.txt)） | 配置怎样经校验发布？存档为什么在初始化时冻结一代？ |
| 2 | `game/modules/idlesim/state.go`（[state.go.txt](../../scripts/testdata/idle-sim/state.go.txt)） | 存档里有什么？`LastAt` 与 `Horizon` 各表示什么？视图为什么要深拷贝队列？ |
| 3 | `game/modules/idlesim/production.go`（[production.go.txt](../../scripts/testdata/idle-sim/production.go.txt)） | `Advance` 怎样把一段时间一次积分（倍率分段、余数、封顶、缓冲满暂停）？`Apply` 怎样先结算再改？ |
| 4 | `game/handler/idle_sim.go`（[handlers.go.txt](../../scripts/testdata/idle-sim/handlers.go.txt)） | 命令、查回执分别在哪个锁与提交边界里生效？`Apply` 交出的 `Effect` 怎样在同一笔里交给 wallet / bag / checkin？唤醒定时器在哪里替换？ |
| 4A | `game/entities/player/idle_sim.go`（[first_enter.go.txt](../../scripts/testdata/idle-sim/first_enter.go.txt)） | 初始金币与宝石为什么写在 `event.EnterFirst` 监听里、放置存档为什么不在这里建？ |
| 5 | `game/entities/player/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/idle-sim/timer_handlers.go.txt)） | 唤醒回调怎样核对身份？离线很久为什么只积分一次？ |
| 5A | enter / wallet / bag / checkin 模块的 README（[enter](../../modules/enter/README.md)、[wallet](../../modules/wallet/README.md)、[bag](../../modules/bag/README.md)、[checkin](../../modules/checkin/README.md)），借鉴的 [idle](../../modules/idle/README.md) | 模块管到哪、不管什么；`roost module verify` 跑的是哪些场景 |
| 6 | `game/handler/syncsender/` | 生成的 Sender 怎样把 Player ID 与业务参数交给 Nest；业务调用它，不手改 |
| 7 | [gameplay_test.go.txt](../../scripts/testdata/idle-sim/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/idle-sim/rules_test.go.txt) | 并发、拒绝、回滚、时间跳跃与上限怎样实际验证 |
| 8 | [persistence/recovery_test.go](../../scripts/testdata/idle-sim/persistence/recovery_test.go) | 已确认但未投影的记录在 SIGKILL 后怎样恢复？离线一小时为什么只结算到原窗口？ |

几种身份要分开：

- Player 用框架的完整 EntityID。
- 命令的 `Seq` 是 Player 内永久递增的操作序号。
- 生产任务的 `JobID` 就是它入队那条命令的 `Seq`。
- 定时器节点 ID 是 Player 内另一套独立的身份。

还有四个容易混的概念：配置内容 hash、业务 `State` 里的 `Schema`、DAO 的 `_schema`、core 版本。它们是四个不同的概念。

#### 3.3 用 Sender 调用

下面的文件放进保留的生成工程（例如 `internal/idleflow/flow.go`）就能编译。调用前提：

- `client` 是当前服务的 Nest 客户端。
- `catalog` 是进程启动时用 `idlesim.OpenCatalog` 打开的配置。
- 玩家已经经 enter 建过档。生产里走 `EnterGame`，夹具里走 `Sync_EnterInit`。没建档时 `Sync_IdleInit` 会被拒。
- 调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装填入本条消息冻结的业务时间（`fctx.NowMilli()`，见[时间](guide/10-time.md)里“业务时间一律取自 ctx”一节）。Sender 签名里没有这个参数。
- Player ID 是完整 EntityID。

```go
package idleflow

import (
	"context"

	syncsender "example.com/idle-sim-practice/game/handler/syncsender"
	"example.com/idle-sim-practice/game/modules/idlesim"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// initAndQueue 是已鉴权入口的调用顺序：建放置存档（初始金币与宝石已在 enter 建档时发过；已有存档时原样返回）、在 1 号工坊排一个 1 号配方。
// Rules 由服务器捕获，不来自请求；已有存档会忽略它，沿用初始化那一代。
func initAndQueue(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID int64) (idlesim.Receipt, error) {
	rules, err := idlesim.CaptureRules(catalog.Current())
	if err != nil {
		return idlesim.Receipt{}, err
	}
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleInit(ctx, playerEntityID, rules)
	if err != nil {
		return idlesim.Receipt{}, err
	}
	queue := idlesim.Command{Seq: view.NextSeq, Kind: "queue", Station: 1, Recipe: 1}
	return s.Sync_IdleCommand(ctx, playerEntityID, queue)
}

// collectAndClaim 收取 0 号工坊的产物、再领取收益箱；每条命令用视图里的下一个序号。
func collectAndClaim(ctx context.Context, client nest.Client, playerEntityID int64) (idlesim.View, error) {
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleView(ctx, playerEntityID)
	if err != nil {
		return idlesim.View{}, err
	}
	for _, kind := range []string{"collect", "claim"} {
		command := idlesim.Command{Seq: view.NextSeq, Kind: kind, Station: 0}
		if _, err := s.Sync_IdleCommand(ctx, playerEntityID, command); err != nil {
			return idlesim.View{}, err
		}
		if view, err = s.Sync_IdleView(ctx, playerEntityID); err != nil {
			return idlesim.View{}, err
		}
	}
	return view, nil
}

// resolveUnknown 在一次提交结果未知后按原序号判断它是否已执行：已执行就拿原回执，没执行就原样重发。
func resolveUnknown(ctx context.Context, client nest.Client, playerEntityID int64,
	sent idlesim.Command) (idlesim.Receipt, error) {
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleView(ctx, playerEntityID)
	if err != nil {
		return idlesim.Receipt{}, err
	}
	if sent.Seq < view.NextSeq {
		return s.Sync_IdleReceipt(ctx, playerEntityID, sent.Seq)
	}
	return s.Sync_IdleCommand(ctx, playerEntityID, sent)
}
```

`Station` 和 `Recipe` 从 0 开始。视图里的 `Gold` / `Gems` 是同一把锁内读到的 wallet 余额和 bag 宝石数。

`Kind` 支持的命令：

| `Kind` | 用到的字段 | 说明 |
| --- | --- | --- |
| `queue` | `Station`、`Recipe` | 入队，立即预扣原料 |
| `cancel` | `Station`、`JobID` | `JobID` 是原入队命令的 `Seq`。只退尚未开工的任务 |
| `collect` | `Station` | 把工坊待领格里的产物收进仓库。产物先进待领格，`collect` 之后才入仓 |
| `sell` | `Recipe`、`Count` | 出售仓库里实际有的物品 |
| `buy` | `Count` | 用金币买原料 |
| `upgrade` | `Station` | 升级工坊 |
| `income_upgrade` | | 升级收入等级 |
| `boost` | | 买倍率卡 |
| `claim` | | 领取收益箱 |
| `daily` | | 经 checkin 领每日奖励 |
| `order` | | 交订单，消耗仓库里实际有的物品 |
| `settle` | | 只结算时间、留回执。和其他新命令一样会开新窗口 |

`playerEntityID` 来自已鉴权会话，不来自请求体。公网入口只接收命令本身。Player ID、服务器时间和 Rules 都由服务器填，客户端不能指定工时、产出、余额或离线时长。

示例只演示调用方式。实际接入时每次调用的错误都要按业务处理：接网络协议时把 `idlesim.ErrRule` 映射成业务错误码；存储或内部故障按 [Nest / Entity](guide/02-nest-entity.md) 里“回复错误判别”一节处理。

#### 3.4 测试场景

测试名前缀都是 `TestIdleSim`：

| 场景 | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| `CatalogRejectsBadReloadAndKeepsFrozenRecipe` | 非法热更被拒，合法热更发布新一代 | configdata 校验失败不替换当前快照；已捕获的值不被新发布改写 |
| `SegmentedTimeMatchesSingleIntegration` | 一次积分 25 秒与每秒积分一次 | 积分结果与唤醒频率无关（同一份摘要）；收益箱封顶时丢弃余数；视图不与存档共享队列 |
| `InvalidSnapshotsIdentitiesAndOverflowFailClosed` | 存档被改、序号为 0 / 跳号、越界工坊 / 配方、未知命令、领取会让金币超过业务上限 | 拒绝解码或拒绝命令，状态不变、不交出 `Effect`；窗口期限溢出被拒 |
| `ParallelQueuesReserveAndFinishIndependently` | 三个工坊同时生产 | 入队即预扣原料；各工坊独立消耗时间预算；队列满（4 个）被拒、队列非空不能升级 |
| `CancellationRefundsOnlyUnstartedJobsOnce` | 取消已开工 / 未开工任务、重放取消 | 只退未开工任务，重放三次只退一次；已开工、错工坊、不存在的任务被拒 |
| `WarehouseCapacityOrdersAndSalesAreAtomic` | 仓库只有 3 格 | 仓库放不下时整次收取被拒、待领产物保留；订单与出售重放不重复结算 |
| `UpgradeAndBoostSettleOldRatesBeforeChangingThem` | 升级收入等级（wallet 扣金币）、买倍率卡（bag 扣宝石）、升级工坊 | 先按旧倍率结算再改倍率，倍率到期后不再生效；工坊升级只影响以后入队的任务；初始化重试带新配置不改已有存档、不再发宝石 |
| `ConcurrentAdmissionAndClaimsRetainOriginalReceipt` | 同一入队 / 领取 / 每日奖励各八个并发 | 单实体 Nest 串行 + 业务序号：一次预扣、一份收益、一次 checkin 签到；重放不重排唤醒、不再调模块；按原序号查回执 |
| `DriverCatchupCannotExtendOfflineHorizon` | 业务时间跳过一年 | 驱动只投递一次（用例调用驱动的 `DeliverDue`，不启动投递循环，实体一直在内存）；积分截到原窗口，窗口过后不再排唤醒，反复结算拿不回被丢弃的时间 |
| `DailyBoundaryAndMissedDaysDoNotMultiplyRewards` | 业务日（缺省 UTC 零点）前后、缺席十天 | checkin 按业务日切分：日界前后是两天，同日再领 `checkin_done`；连续第 2 天 20、断签后从第 1 天重计 10，漏掉的天不补不倍增；原序号跨日重放仍是原回执；时钟回退被拒 |
| `UndoRestoresQueueEconomyAndWakeDeadline` | 入队 / 买倍率后 handler 失败 | 原料、队列、bag 里的宝石与唤醒定时器节点一起回滚，重试照常生效 |
| `FullBufferPausesAndLedgerNeverEvicts` | 待领格满、命令账本填满 128 条 | 待领格满时后续任务暂停、那段时间不补；收取后继续；账本满了拒绝新命令、旧回执可重放 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令：业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路；鉴权与提交器是替身（[Robot](ROBOT.md)） |

所有 Nest 场景的夹具都按同样的顺序准备玩家：

1. 在建档之前先调一次 `Sync_IdleInit`。它必须被拒，而且什么都不写。
2. 经 enter 的 `Sync_EnterInit` 建档。`EnterFirst` 监听经 wallet 发 100 金币，经 bag 发 10 颗宝石。
3. 再调 `Sync_IdleInit` 建放置存档。

对每条被拒的命令，用例都检查存档、定时器、wallet 余额、bag 宝石和 checkin 次数全都不变。

表里的数值只是样例，不是框架规则。这些场景怎么跑见第 10 节，没覆盖什么见文末的限制。

### 4. 时间结算规则

两个时刻：

- `LastAt` 是已经处理到的服务器时刻。
- `Horizon` 是允许累计收益的截止时刻，等于最后一条有效新命令的时刻加离线窗口（样例 30 秒）。

只有有效的新命令才会开新窗口。定时器唤醒只积分，不续窗口；同序号重放也不续。玩家发新命令时，服务器先按旧窗口积分到当前时刻，再执行命令，然后为以后开一个新窗口。`LastAt` 即使超出窗口也推进到本次时刻，所以反复 `settle` 拿不回被丢弃的时间。

每次积分的工作量这样算。令 `a = LastAt`、`b = min(now, Horizon)`。当 `b > a` 时，本段工作量是普通时长 `b - a`，加上倍率覆盖的那一段 `max(0, min(b, BoostUntil) - a)`。

每个工坊独立使用这份预算，从队首起依次消耗。一次积分里每个工坊最多处理四个在途任务，所以离线一年也不会跑一年的逐秒循环。

收入的规则：

- 收入按 `旧余数 + 工作量 × 收入等级` 除以 `IncomePeriod` 计算。商进收益箱，余数留给下一段。
- 升级收入等级前先按旧等级结算，所以整段离线期不会按新等级算。
- 收益箱满时，溢出和余数都丢弃。领取之后从下一段真实时间重新累计。
- 如果领取会让 wallet 余额超过业务上限（100 万），领取被拒，收益箱保留。

生产的规则：

- 工坊升级只缩短以后入队任务的工时。已入队的任务保留自己的工时。
- 倍率只改变时间预算，不改投入和产出。
- 待领格满时，后续任务暂停，那段时间不补。收取之后也不会突然补出那段产品。

### 5. 唤醒定时器与每日奖励

#### 5.1 唤醒定时器

handler 每次写存档都经 `saveIdle` 替换唤醒定时器：`RemoveTimer` 删掉旧节点，`NewTimerAt` 挂新期限，节点 ID 记进 `IdleWakeTimer`。新期限是 `min(Horizon, LastAt + TickMillis)`，样例里 `TickMillis` 是 1 秒。窗口结束后不再挂定时器。

回调先核对节点 ID 和原期限，然后调用一次 `Advance(now)`，再挂下一个期限。

**框架不追帧**。实体不在内存期间到期的节点，加载后只触发一次（见[时间](guide/10-time.md)里“按实体的持久定时器”一节）。不管离线多久，都只投递这一次。要补算多少，由业务的 `Advance` 一次算完。样例截到窗口为止。

定时器到期是作为 Nest 消息投递的。只有在线时需要准点效果（比如“每秒看到收益涨”），才需要走这条路。产品不需要的话，可以完全不挂定时器，只在下一条命令到来时惰性积分。积分按区间计算，结果不依赖唤醒频率。`SegmentedTimeMatchesSingleIntegration` 用一组样例核对了“一次积分 25 秒”和“每秒积分一次”的摘要相同。

每秒一次唤醒是教学选择。它意味着窗口内每个在线玩家每秒一次 WAL 提交（缺省 async）。正式服按需要的刷新精度选周期，或者改成只在最近一个任务完成的时刻唤醒。

驱动的索引在提交之后（AfterCommit）才更新。测试读到新状态后，还要有界地等待索引变化，不能当成同步返回。

#### 5.2 每日奖励

每日奖励交给 checkin 模块。`daily` 命令在同一笔事务里调 `Checkin().Claim(now)`。

- 日界按部署配置的业务时区和重置时刻（`clock.BusinessDay`，缺省 UTC 零点）。见[时间](guide/10-time.md)里“业务时区与业务日”一节。
- “今天领过没有”记在 checkin 的 `LastDay`。同日再领答 `checkin_done`。
- 奖励按连续天数加成：连续第 n 天发 10×min(n,7)。长期缺席后从第 1 天重计，漏掉的天不补。

放置的命令回执仍记着这条 `daily`。原序号跨日重放时返回原回执，不再调 checkin。

### 6. 幂等与结果未知

每个玩家有一个有序的命令流：

- 新 `Seq` 必须是上一个加 1。
- 同 `Seq`、同样的完整命令重放，返回原回执，不再调模块。
- 同 `Seq` 换了内容，或者跳号，都被拒绝。

回执里的原料和收益箱是该操作当时的值。回执不记金币，金币在 wallet 里，当前余额读 `View`。

结果未知时，用 `Sync_IdleReceipt(ctx, player, originalSeq)` 按原序号查询（见 3.3 的 `resolveUnknown`），不要换个序号再扣一次。

账本是 Player 上的持久业务数据，和资产同一笔事务提交，所以长期有效。它不是服务层的短期去重环。也正因为这样，金币走 wallet 的 `Add`（不留回执），不用 `Apply(业务键)`：wallet 的去重窗口只有 128 次，长期“只做一次”要靠这份账本保证，见 [wallet 模块](../../modules/wallet/README.md)。

账本最多 128 条，满了拒绝新写，不淘汰旧回执。淘汰会让旧请求被当成新请求，重复结算。

### 7. 重连视图与存储格式

#### 7.1 重连视图

重连时调用锁内的 `Sync_IdleView` 取当前视图。它深拷贝队列，调用方改不到存档。读视图不推进时间。

不要给 `IdleState` 加 Sync 标记，也不要直接下发整个实体。wallet、bag、checkin 的状态各自标了 sync，经各自的视图下发。需要推送时，按[玩家接入](PLAYER-ACCESS.md)里“玩家看自己的状态（self_sync）”一节写业务视图。

#### 7.2 存储格式

存储格式分两层。

**DAO 持久键**：`IdleState` / `IdleWakeTimer` 的 `store` 键（`idle_state` / `idle_wake_timer`）就是 Mongo 里的键。`roost add timer` 加的节点和种子字段也一样。以后改 Go 字段名时要保留原来的 `store` 键。改了 `store` 键或删了字段，库里的旧键就不再加载，下一次整文档写回时丢失，而 `roost generate` 和加载时只打 WARN。真要改，先离线迁移，见 [schema 变更](SCHEMA-MIGRATION.md)里“现行规则：运行时只认当前 schema”一节。

**业务 JSON**：`IdleState` 里的 `Schema=1` 是业务格式版本。加载时会拒绝未知字段、未知版本、越界数值、配置 hash 不符和身份错乱的任务。改业务格式同样要离线迁移并配套改代码。只改 DAO 的 `_schema` 并不会迁移 JSON 内容。

### 8. 常见错误

- 按离线秒数循环追 tick。离线一年就要循环三千万次。应该只在加载后的那一次触发里按区间积分。
- 让唤醒或读视图延长离线窗口。那样玩家不上线也能一直累积收益。窗口只由有效新命令开启。
- 在定时器回调里操作别的东西。回调只经组件 API 操作本 Player 的期限，不另建调度器，不直接改节点 map。见 [SLG 手册](SLG-INTEGRATION.md)里“定时器回调能做什么”一节。
- 在 handler 里发同步 Nest 请求。框架会拒绝（`ErrSyncInHandler`）。需要别的实体一起变化时，用多实体 Sender。

### 9. 练习

试着加一个功能：“工序依赖：二号配方要用一号配方的产物做原料”，或者“雇员加速某个工坊”。

动手前先写清楚：状态归谁，幂等身份用哪个序号域，事务里有哪些参与者，配置是哪一代，时间积分怎么分段。然后再选 Nest、定时器还是 Saga。不要另造一套和框架平行的持久或并发状态机。

## 第二部分：验收

### 10. 跑业务纵切

在仓库根目录运行：

```bash
bash scripts/test-idle-sim-generated.sh
```

脚本按 3.1 的步骤在临时目录里生成工程，并用 replace 让工程依赖当前检出的仓库。之后依次做这些事：

1. 跑 3.4 列出的 13 条顶层场景，带 race 检测，其中 1 条是业务 Robot。13 条必须全部实际通过，有一条被跳过也算失败。
2. 对生成工程执行 build 和 vet，再跑 `roost id check` 与 `roost generate --check`。
3. 跑已装模块自带的场景（`roost module verify`），由 `genre-common/modules.sh verify` 核对。每个模块的通过数必须等于当前检出里该模块 `module.yaml` 的 `verify.pass`，并且没有跳过。本类是 enter 29、wallet 17、bag 20、checkin 8。核对完后每个模块打印一行 `module verify: <名> n/n skipped=0`。
4. 把第 11 节的真实依赖用例复制进工程，只编译（`go vet`），不运行。生成器的签名一变，这一步就会编译失败。

成功后临时工程会被删除。失败时，或者设置了 `ROOST_IDLE_SIM_KEEP=1`，工程会保留下来。

缺省模式在发版前的 `scripts/pretag.sh` 里跑。第 11 节的真实依赖模式不在 `dataengine-env.sh test` 里。改了 `game` 模板、`add dao`、`add timer` 或 Nest 的生成代码之后，自己手动跑一次。

#### 10.1 业务 Robot

业务 Robot 用例 `TestIdleSimRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装，也就是 3.1 里装 Robot 的那一步。安装时还会生成 `cmd/robot` 与 `loadtest/README.md`。

这条用例走真实 TCP 和 PB，经正式 Sender、Nest 一直到 DAO。它断言业务闭环、结算重试、TCP 重连和各条拒绝路径。

Robot 里的鉴权与持久化是替身，不能代替上线验收。Robot 的网络验收边界见 [Robot](ROBOT.md)。

#### 10.2 缺省模式的覆盖范围

这一步检查公共 CLI 生成的 Player DAO、实体定时器、Sender 与 Nest，加上 enter、wallet、bag、checkin 四个模块，在 12 个业务组合下的行为：

- 事务：放置存档与模块状态在同一笔里提交或回滚。
- undo 回滚、业务幂等与时间积分。
- 配置原子发布与存档冻结。
- 视图深拷贝。

夹具里的数值只是样例。缺省模式没有覆盖的部分列在文末的限制里。

### 11. 跑真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备一套独立的 Mongo 副本集，并把地址设到 `ROOST_DATAENGINE_IT_MONGO_URI`。

**不要指向生产库或共享的业务库。** 在共享的隔离环境里，遵守那份说明里的持锁与命名规则。

然后运行：

```bash
ROOST_IDLE_SIM_REAL=1 bash scripts/test-idle-sim-generated.sh
```

脚本跑完第 10 节的全部步骤后，追加运行 `TestIdleSimRealCrashRecovery`。用例使用本次运行唯一的 DAO 库与 WAL 目录。它分六步：

1. 子进程装好放置规则与宝石道具表，经文件 WAL 提交一串命令（业务命令缺省 async）：enter 建档、放置初始化、两个工坊各排一个任务、买倍率卡、5 秒后结算。这时一个任务已完成待领，另一个做了一半。后台投影是关的，WAL 里恰好有 7 条已确认、未投影的记录：Player 新建 1 条，enter 建档 1 条，5 条业务命令。Player 那一条的来历是：在 Nest 之外用 `Create` 新建持久实体时，会各补一条 strict 隔离事务。断言通过后，父进程 SIGKILL 自己启动的这个子进程。
2. 父进程用同一份 WAL 和 Mongo 冷加载，业务时间推进一小时。它核对完整的存档摘要、视图与定时器 ID，重放全部命令，得到的回执与原来相同。它还核对冷加载已把存量唤醒期限报告给驱动索引（`DueOf`）。
3. 启动驱动自己的投递循环 `Driver.Start`，这和进程装配用的是同一个入口。用例不调用 `DeliverDue`，也不手发 Tick。循环投递一次加载后的补触发，积分截到原窗口为止。窗口不延长，也不再排唤醒。结果是两个任务都完成，收益箱 4，余数 5000，原料与 bag 里的宝石不变，`entitytimer.delivered_total` 的增量恰为 1。
4. 收取第一个工坊。这条玩家命令把窗口重新推到 now + 30 秒，下一秒的刷新期限进入索引，循环此时没有再投递。业务时间直接推进到这个期限，循环至多 `MaxWait` 后重读业务时钟，按时投递一次。这一次恰好积分一秒：余数 5000 → 6000，收益箱仍是 4，窗口不变。之后再排下一秒，投递计数到 2。业务时钟在两次推进之间是冻结的，期限之前的条目不会到期。
5. 依次收取第二个工坊、领取收益、领每日奖励（checkin）、交订单。领取和订单各重放三次，结果不变。最终 wallet 金币 134（100 + 收益 4 + checkin 第 1 天 10 + 订单 20），宝石 8，checkin 一次。这期间循环没有再投递：总计数 2，`redelivered_total` 增量 0。收尾时先停循环再关 Nest，`close` 和 `t.Cleanup` 里还会再停一次。
6. 正常关闭后，再起第三个进程冷加载。它核对存档摘要、视图与定时器，再重放全部命令，存档不变。

成功后用例删除本次的库。失败时保留生成工程、WAL 和库名，方便排查。

#### 11.1 每秒刷新和补触发是同一个定时器

本例里“在线时每秒看到收益涨”的准点刷新（第 5 节）没有另一套唤醒。它就是 Player 上的这一个实体定时器节点，期限取 `min(Horizon, LastAt + TickMillis)`，到期由同一个驱动把生成的 Tick 作为 Nest 消息投递。

所以每一次每秒刷新都计入同一个 `delivered_total`，计数没有别的来源。冷加载后窗口已经过去，没有期限。要等玩家命令重新打开窗口，才会排下一秒。用例据此断言恰好的投递次数。

如果第 3 步漏了 `Start`，用例会在补触发处等满 10 秒后失败，报 `driver loop did not deliver the overdue production catch-up …`。

#### 11.2 真实依赖模式的覆盖范围

这个用例检查的是下面几点，没覆盖的部分见文末的限制：

- 已回复的提交在进程被 SIGKILL 后，能从未投影的 WAL 恢复。业务命令是 async，写进 WAL 文件就回复。恢复的内容包括队列、投入、倍率、窗口、收益与唤醒定时器，以及同一个 Player 上 wallet、bag、checkin 的模块状态。
- 冷加载会把存量期限报告进驱动索引。
- 冷加载后，驱动投递循环自动补触发一次，只积分到原窗口，并按时投递下一秒的刷新。
- 跨进程重放不会重复扣费或结算。

### 12. 判断问题归属

遇到问题时，先分清是游戏自己要写的部分，还是框架的缺陷。下表后四行都指合法调用接口时出现的现象：

| 现象 | 归属 |
| --- | --- |
| 配方、产能与经济没有默认实现 | 游戏自己写，不算框架缺陷 |
| 丢了期限 | 在公共实现里修 |
| 重复扣费或重复结算 | 在公共实现里修 |
| 时间被重复计算 | 在公共实现里修 |
| 生成物编译失败 | 在公共实现里修 |

本机功能、跨机故障和长稳要分开验收。没有实际跑过的项，就当作还没验收。

## 限制

### 持久化与存储格式

- 业务命令缺省 `async`：整机掉电或内核崩溃可能丢掉最后一个组提交间隔（缺省 10ms）内已回复的修改，回复时 Mongo 也未必已投影。
- 改 DAO 字段的 `store` 键或删字段后，库里的旧键不再加载，下一次整文档写回时丢失，generate 和加载只打 WARN；要改先离线迁移。
- 改 `IdleState` 的业务 JSON 格式要离线迁移并配套改代码；只改 DAO 的 `_schema` 不会迁移 JSON 内容。

### 定时器与时间结算

- 实体不在内存期间到期的定时器节点，加载后只触发一次，框架不追帧；离线期间该补多少，要由业务的 `Advance` 按区间一次算完。
- 样例每秒唤醒一次，窗口内每个在线玩家每秒产生一次 WAL 提交；正式服要按需要的刷新精度选周期，或只在最近一个任务完成时唤醒。
- 定时器驱动的索引在提交之后才更新；测试读到新状态后要有界等待索引变化，不能当成同步完成。

### 幂等账本

- 命令账本最多 128 条，满了拒绝新命令；正式服需要自己做归档或分片，不能靠删历史绕过，否则旧请求会被重复结算。
- wallet 的去重窗口只有 128 次；需要长期“只做一次”的金币变化，要像样例一样由自己的账本保证，再用 `Add`。

### 测试覆盖

- 缺省模式的提交器是替身，不经过文件 WAL 的 fsync，也不写 Mongo；要验证持久化，跑第 11 节的真实依赖模式。
- 缺省模式的定时器由用例直接调用 `DeliverDue` 驱动，实体一直在内存里，没有经过驱动投递循环和加载后的补触发；这两点由第 11 节覆盖。
- 真实依赖模式只覆盖已回复的提交，不覆盖提交在途或结果未知时的崩溃、磁盘断电、WAL 损坏或丢盘；这些情况要另外设计演练。
- 真实依赖模式用冻结的业务时钟，没有测投递循环在系统时钟下长时间计时；准入失败重试与 Redeliver 见 entitytimer 包测试与 `TestEntityTimerGeneratedProjectEndToEnd`。
- 两种模式都只在一台机器上、同一时刻只有一个进程持有 Player，没有 Redis / NATS，鉴权是合成身份；多进程并行、跨机和真实鉴权要在你自己的部署里另做验收。
- 样例夹具没有联调公网 TCP 协议和真实客户端；Robot 场景走 loopback TCP，鉴权和提交器都是替身。
- 代码里有原料 100、工坊等级 5 级、收入等级 5 级的上限，测试没有把它们填满；改这些规则时自己补用例。

### 容量与业务范围

- 夹具的存储是教学规模：回执账本 128 条，每工坊四个在途与四格待领，整份存档每次整体编码提交，窗口内每秒一次唤醒提交。它没有吞吐或延迟承诺，两种模式也都不测容量与长稳，不能用功能回归推算在线容量；上线前自己压测。
- 夹具没有实现工序依赖、运输、雇员、自动循环生产、经营活动日历、配置迁移、真实客户端 / 鉴权 / 支付 / 广告、跨服市场；需要时由游戏自己写，这不算框架缺陷。
