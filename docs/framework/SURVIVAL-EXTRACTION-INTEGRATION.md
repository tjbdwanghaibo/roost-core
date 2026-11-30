# 合作生存撤离框架学习与验收

这本手册讲怎样用 core 做合作生存、搜打撤一类游戏：四人付费入局，采集、制作，扛环境伤害，读条撤离，最后把带出的物资兑成永久资产。手册把这条业务路径的每一步对到 core 的正式接口上。准备用 core 做这类游戏时读它。

最短的上手方式是在仓库根目录跑一遍业务纵切，保留生成工程对照阅读：

```bash
ROOST_SURVIVAL_EXTRACTION_KEEP=1 bash scripts/test-survival-extraction-generated.sh
```

全文分两部分。**第一部分“学习”**按配置、成局、入场、局内命令、期限、兑付的顺序，讲框架怎么用、为什么这样设计，并给出可以编译的调用示例。**第二部分“验收”**说明测试脚本覆盖什么、怎么自己跑。

地图、物资、配方、伤害、价格都由游戏自己定义。下面用到的业务夹具只是学习和验收样例：

- 四个相邻区域：0 是安全撤离区，1、2、3 分别产木材、矿石、食物。
- 2 木材 + 1 食物制作一个药剂。
- 死亡掉落整个背包。
- 撤离读条完成后，材料按固定单价兑成永久金币，药剂按件放进背包。

框架和生成器都不包含任何生存撤离规则，生成器也不会生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。其他游戏类型的手册见 [SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)、[卡牌 RPG](CARD-RPG-INTEGRATION.md)、[合作塔防](TOWER-DEFENSE-INTEGRATION.md)。

## 第一部分：学习

### 1. 适合谁、先读什么

读者是后端工程师。这类游戏的共同点是：局内物资只有带出来才算数。

建议的阅读顺序：

1. [入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md)、[DataEngine](guide/03-dataengine.md)。
2. [SLG 手册](SLG-INTEGRATION.md)的第一部分。它把 Entity、DAO、Nest 和实体定时器的基本接法讲得最细。
3. 本篇。

[合作塔防](TOWER-DEFENSE-INTEGRATION.md)也是“多人共享一个房间实体”的写法，篇幅更短，可以放在本篇之前读。

本类型采用**服务器权威探险**。一个探险房间拥有这些状态：名单、公共资源点、每名玩家的位置 / 生命 / 背包、制作与撤离读条、死亡掉落和期限。玩家的命令都在这个房间的 Nest 锁内裁决。客户端不上报坐标、背包或伤害。

局内物品只在房间内改变归属。永久资产只在两个多实体事务里跨到 Player：入场扣费和撤离兑付。

夹具的组装方式是“装模块，只手写模块没覆盖的部分”：

- 探险房间就是 **room** 模块的 `Room` 实体，管席位、代际与连接、在线。
- 永久金币走 **wallet**。
- 带出的药剂按件进 **bag**。
- 建档和初始金币走 **enter**。
- 采集、制作、伤害、掉落、读条和兑付规则是手写的玩法核心。

### 2. 状态归属

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 永久金币 | wallet 模块（`PlayerDao.Wallet`） | 入场费 `Wallet().Add(-费)`，不足时答 `wallet_short`；兑付 `Wallet().Add(金额)`。只在持有 Player 锁的 Nest 事务里调 | “扣过 / 发过没有”由房间上的 `Joined` / `Claimed` 保证，所以用不留回执的 `Add`（见 [wallet README](../../modules/wallet/README.md)）。只有一种货币 |
| 带出的药剂（永久道具） | bag 模块（`PlayerDao.Bag`） | 兑付时 `Bag().Add(survival.MedkitItem, 件数)`。道具号 1001 是 bag 自带道具表 `configs/table/item.csv` 里的“药水” | 进程要装载 `configs/data`（道具表），否则答 `bag_item_invalid`。药水单种上限 99，满了整笔兑付被拒（`bag_stack_full`） |
| 建档、初始金币 | enter 模块（`PlayerDao.Enter`）+ `event.EnterFirst` 监听 | 进入游戏时调 `EnterInit`。初始 100 金币写在 `game/entities/player/survival.go` 的 `OnEnterFirst` 里，和建档是同一笔。入场 / 兑付时查 `Enter().Built()` | 只装 enter，不装 login / portal。夹具用合成的已鉴权身份 |
| 席位、代际与连接、在线、名单准入 | room 模块的 `Room`（`RoomDao.Seats` / `Online`） | 开房在撤离的 `SurvivalInit` 里调 `Room().Open(4)`。玩家经 `RoomJoin` 入座，经 `RoomReconnect` 换连接。名单准入是 `event.RoomJoining` 监听（`game/entities/room/survival.go`）。命令先过 `Room().Authorize` | 在线状态不落库，重启后全员断线。房间不广播 |
| 一次探险：名单、冻结配置、资源点、各席位置 / 生命 / 背包 / 制作 / 撤离 / 封存清单、死亡掉落、入场 / 领奖事实、期限、每席命令账本 | `RoomDao` 末尾追加的 `SurvivalState`（业务 JSON）和 `SurvivalWakeTimer` | room 模块的 `Room` 已经是 World 锁档。它和 Player 在同一原服，入场 / 兑付用多实体 Sender | 状态整段存成一个业务 JSON，每席账本至多 128 条。席位的代际与连接不在 JSON 里，归 room |
| 制作完成、撤离完成、环境伤害、探险结束这些期限 | Room 的实体定时器。只用一个节点，取最早的期限，类型号 `TimerSurvivalPhase` | `roost add timer --entity Room`。节点存进 DAO，驱动在到期时投递 Tick | 离线期间到期的，只在加载后触发一次，框架不追帧。一次触发里业务处理所有已到期事件，环境伤害只算一次 |
| 配置（探险时长、伤害间隔、制作 / 撤离时长、生命、背包容量、入场费、资源量、单价） | configdata Store / Snapshot | 注册对象定义，Load 时校验。成局时捕获一份快照，按值传给 Sender | 字段范围由业务的 `Validate` 定义。校验失败不发布 |
| 物资守恒 | 纯函数 | 加载时和每次修改后，`Validate` 计算整局的物资账 | 守恒公式属于业务 |
| 客户端看到的探险 | 业务视图 `View` | 已鉴权入口在 Nest 锁内读取，只返回允许的字段 | 不公开他人的背包、制作、撤离清单和账本。死亡掉落公开 |
| 登录与账号、成局 | account / Player 静态 sid、匹配服务 | 复用正式生命周期与登录鉴权 | 夹具直接用合成的已鉴权身份和固定名单。“一名玩家同时只在一局”这类唯一性由业务处理，框架提供参考实现 [service/match](../../service/match) |

一条请求的处理过程：

```mermaid
flowchart LR
    A[已鉴权请求] --> B[生成 Sender]
    B --> C{入场 / 兑付?}
    C -- 是 --> D[Nest 同时锁 Player 与 Room]
    C -- 否 --> E[Nest 锁 Room]
    D --> F[局部副本上校验，扣费或兑付]
    E --> F2[局部副本上校验命令、改背包 / 资源 / 读条]
    F --> G[写回 DAO、替换探险定时器]
    F2 --> G
    G --> H[WAL 提交（async）]
    H --> I[回复回执]
    H --> J[提交后报告最早期限给驱动]
    J --> K[到期投递 Tick：完成到期事件、一次环境伤害]
```

业务写 handler 时不写 durability，用缺省的 `async`。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔，缺省 10ms。回复时也不保证 Mongo 已经投影，详见 [DataEngine](guide/03-dataengine.md)。

### 3. 跑通入场、采集、撤离与兑付

#### 3.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_SURVIVAL_EXTRACTION_KEEP=1 bash scripts/test-survival-extraction-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印临时目录，生成工程在其中的 `project/`。脚本做的就是一个新工程的接入步骤：

1. 建工程：`roost project new survival-extraction-practice -module example.com/survival-extraction-practice -template game`。
2. 装模块：`roost module add room wallet bag enter`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 来装，Player / Room 的主 DAO 和玩家 TCP 接入由安装计划代办。然后运行 `roost add timer --entity Room`。
3. 写业务。只改这几处：
   - 在 room 模块的 `db/def/room.go` 里，`RoomDao` 末尾加 ``SurvivalState string `store:"survival_state" dao:"nosync"` `` 和 ``SurvivalWakeTimer int64 `store:"survival_wake_timer" dao:"nosync"` ``。
   - 放入业务包 `game/modules/survival/`。
   - 放入定时回调 `game/entities/room/timer_handlers.go`，覆盖 `add timer` 生成的示例。
   - 放入名单监听 `game/entities/room/survival.go`、初始金币监听 `game/entities/player/survival.go` 和 handler `game/handler/survival_extraction.go`。

   Room 的实体注解已经是 `EntityCategoryWorld`（room 模块写的）。入场 / 兑付时 Room 和 Player 一起锁，锁序固定，不用再改。Player 也不用加金币和建档字段，wallet / bag / enter 的状态由安装器追加。
4. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> survival-extraction`。它会安装业务 PB、已鉴权 TCP → Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
5. 运行 `roost generate`，生成组件、访问器和 Sender。不要手改生成文件。加字段时 generate 会打印 DAO 持久键变化的 WARN。加字段不需要迁移，老文档读成零值，见第 8 节。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装配好 Room 的定时器驱动：绑定 Nest，Nest 可用后启动投递循环，停机时先停驱动。业务时间用驱动缺省的 `fctx.Now`。`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线业务都不用手写。

夹具的测试不起整个 App，所以在用例里手动调 `TimerDriver.SetClock` 和 `Bind`，顺序和 Mod 相同。场景用例用 `DeliverDue` 投递到期，崩溃恢复用例调 `Start` 启动投递循环。

#### 3.2 阅读顺序

进入 `project/` 后按下面的顺序读。括号里是仓库内的源文件。

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/survival/rules.go`（[rules.go.txt](../../scripts/testdata/survival-extraction/rules.go.txt)） | 配置怎样经校验发布？一次探险怎样固定一代？ |
| 2 | `game/modules/survival/state.go`（[state.go.txt](../../scripts/testdata/survival-extraction/state.go.txt)） | 探险状态存了什么、视图裁掉什么？物资守恒怎样算？下一期限怎样取？ |
| 3 | `game/modules/survival/match.go`（[match.go.txt](../../scripts/testdata/survival-extraction/match.go.txt)） | 入场、命令序号怎样核对？期限到达时按什么顺序处理制作、撤离、结束和环境伤害？ |
| 4 | `game/handler/survival_extraction.go`（[handlers.go.txt](../../scripts/testdata/survival-extraction/handlers.go.txt)） | 命令身份怎样交给 room（`survivalMember`）？入场费与入场事实、兑付（wallet + bag）与封存清单在哪个锁与提交边界里一起生效？ |
| 5 | `game/entities/room/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/survival-extraction/timer_handlers.go.txt)）、`game/entities/room/survival.go`（[room_roster.go.txt](../../scripts/testdata/survival-extraction/room_roster.go.txt)）、`game/entities/player/survival.go`（[first_enter.go.txt](../../scripts/testdata/survival-extraction/first_enter.go.txt)） | 回调怎样核对节点身份与期限？名单怎样拦在 room 的入座之前？初始金币在哪一笔里发？ |
| 6 | `game/handler/syncsender/` | 生成的 Sender 怎样把目标 ID 与业务参数交给 Nest。业务调用它，不手改 |
| 7 | [gameplay_test.go.txt](../../scripts/testdata/survival-extraction/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/survival-extraction/rules_test.go.txt) | 并发、拒绝、回滚、重连与守恒怎样实际验证 |
| 8 | [persistence/recovery_test.go](../../scripts/testdata/survival-extraction/persistence/recovery_test.go) | 制作与撤离都在途时被 SIGKILL 后，怎样从未投影的 WAL 恢复？兑付后再重启会不会再到账？ |

读代码时，下面几种身份要分开：

| 身份 | 含义 |
| --- | --- |
| Player / Room 的 EntityID | 框架的完整 EntityID |
| 某席的 `Joined` | “这名玩家进过这一局”的事实，由固定的 Room ID + Player ID 确定 |
| 命令序号 | 每一席自己的单调序号域 |
| Epoch | room 分配的席位代际，只增不减 |
| 连接标识 | 服务端 Session 给的这条物理连接 |
| 定时器节点 ID | 房间内的独立身份 |

另外，配置内容 hash、业务 State 里的 `Schema`、DAO 的 `_schema` 和 core 版本是四个不同的概念。

#### 3.3 用 Sender 调用

把下面的文件放进保留的生成工程（例如 `internal/raidflow/flow.go`），可以直接编译。

- `client` 是当前服务的 Nest 客户端。
- `catalog` 是进程启动时由 `survival.OpenCatalog` 打开的配置。
- 调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装填入，取自本条消息冻结的业务时间 `fctx.NowMilli()`，Sender 签名里没有它。详见[时间与定时器](guide/10-time.md)里“业务时间一律取自 ctx”一节。
- EntityID 都是完整 ID。

```go
package raidflow

import (
	"context"

	roomentity "example.com/survival-extraction-practice/game/entities/room"
	syncsender "example.com/survival-extraction-practice/game/handler/syncsender"
	roomlogic "example.com/survival-extraction-practice/game/modules/room"
	survival "example.com/survival-extraction-practice/game/modules/survival"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// openRaid 由成局服务在名单确定后调用：配置、名单与时间来自服务器。raidUnique 是服务端分配、不复用的房号；
// 开房与名单同一笔事务（SurvivalInit 里调 Room().Open），同号重试不重新开局，名单不同则拒绝。
// 玩家建档与初始 100 金币走 enter 模块（进入游戏时的 EnterInit + EnterFirst 监听），这里不再另建。
func openRaid(ctx context.Context, registry *app.Registry, client nest.Client, catalog *configdata.Store,
	raidUnique int64, players [survival.Seats]int64) (int64, error) {
	rules, err := survival.CaptureRules(catalog.Current()) // 一次探险只捕获一份快照
	if err != nil {
		return 0, err
	}
	raidID, err := roomlogic.EntityID(raidUnique)
	if err != nil {
		return 0, err
	}
	rooms, err := roomentity.LifecycleFromRegistry(registry) // 与 room.Open 相同：先经 lifecycle 取到或建出实体
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, raidUnique); err != nil {
		return 0, err
	}
	return raidID, syncsender.NewSurvivalExtractionSender(client).Sync_SurvivalInit(ctx, raidID, players, rules)
}

// enterAndGather 是已鉴权入口：玩家先经 room 的 RoomJoin（或换连接后的 RoomReconnect）入座，再付费入场（重试只查
// 原事实、不重复扣费），然后走到木材区采集一件。playerID 与连接标识都来自服务端 Session；超时重试时原样重发同一条
// 命令，不分配新序号。
func enterAndGather(ctx context.Context, client nest.Client, session gateway.Session, raidID int64) (survival.Receipt, error) {
	playerID := session.Principal().PlayerID
	connection, err := roomlogic.ConnectionKey(session)
	if err != nil {
		return survival.Receipt{}, err
	}
	s := syncsender.NewSurvivalExtractionSender(client)
	v, err := s.Sync_SurvivalView(ctx, raidID, playerID, connection)
	if err != nil {
		return survival.Receipt{}, err
	}
	if err := s.MultiSync_SurvivalEnter(ctx, playerID, raidID, v.Self.Epoch, connection); err != nil {
		return survival.Receipt{}, err
	}
	move := survival.Command{Seq: v.Self.NextSeq, Epoch: v.Self.Epoch, Kind: "move", A: 1}
	if _, err := s.Sync_SurvivalCommand(ctx, raidID, playerID, connection, move); err != nil {
		return survival.Receipt{}, err
	}
	gather := survival.Command{Seq: move.Seq + 1, Epoch: move.Epoch, Kind: "gather", A: 0} // A 是资源索引：0 木材
	return s.Sync_SurvivalCommand(ctx, raidID, playerID, connection, gather)
}

// claim 在本人撤离完成（或死亡）后调用；金额只按服务器封存的清单与冻结单价计算（药剂同一笔按件进背包），重试返回同一金额。
func claim(ctx context.Context, client nest.Client, playerID, raidID int64) (int64, error) {
	return syncsender.NewSurvivalExtractionSender(client).MultiSync_SurvivalClaim(ctx, playerID, raidID)
}
```

`raidUnique` 要用 id-gen 发的新号，再经生成的 lifecycle `GetOrCreate` 取到或建出实体，和 `room.Open` 的做法相同。直接 `Create` 不读存储，所以不能复用删过档或者存了但没加载的 ID。删档后该 ID 不可再用，框架只在 `GetOrCreate` 上守这一点，见 [DataEngine](guide/03-dataengine.md) 的“冷加载与 schema”一节。

归档旧探险时要保留入场与兑付身份。不能删掉 Raid 再用同一 ID 重开，那样会绕过账本。

夹具在测试里直接建实体，没有演示 id-gen、lifecycle 和匹配的接线。示例只演示调用方式，每次调用的错误都要按业务逐次处理。

命令的字段含义：

| `Kind` | A | B | 规则 |
| --- | --- | --- | --- |
| `move` | 目标区域 | 0 | 只能到相邻区域，两次移动至少隔 100ms |
| `gather` | 资源索引 0～2 | 0 | 玩家必须站在区域 A+1 |
| `loot` | 死亡玩家的席位 0～3 | 物资索引 0～3（木材、矿石、食物、药剂） | |
| `craft`、`cancel_craft`、`heal`、`extract`、`cancel_extract` | 0 | 0 | |

客户端不提供坐标、背包、伤害、时间和兑付金额。

#### 3.4 测试场景

测试名的前缀都是 `TestSurvivalExtraction`。表里的数值是样例，不是公共框架规则。这些场景实际证明到哪一步，见第 11 节。

| 场景 | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| `DeathRefundsUnfinishedCraftAndConservesItems` | 在野外扛到 1 血时开始制作，下一次环境伤害致死 | 未完工的制作先退料，再整包掉落。凭空多出一件掉落时，加载被守恒校验拒绝 |
| `OfflineDamageIsBoundedAndRaidEndFixed` | 期限过去 30 秒只扣一次血。结束时刻不因此延后，到点时在场玩家死亡 | “一次触发只算一次伤害、结束时刻不延长”是业务选择。这是纯状态测试，框架的加载后补触发见第二部分 |
| `StrictDecodeLedgerAndMissingAdmission` | 尾随数据、超大状态被拒。某席账本直接填满 128 条后，新命令被拒，旧回执仍可重放。没入场的席位不能操作，结束时记为 missed | 加载时严格解码并校验不变量。准入事实是持久业务状态 |
| `ConfigurationSnapshotPreservesPricesAndDuration` | 合法热更发布新一代，已开探险的单价与时长不变。非法热更被拒 | configdata 校验失败不替换当前快照。已捕获的值不被新发布改写 |
| `AdmissionAtomicAndIdempotent` | 入场写入后 handler 失败；旧连接替这一席入场；四人各四次并发入场 | 多实体事务：wallet 扣费与 `Joined` 一起提交或一起回滚，每人只扣一次。入场也过 room 的身份围栏，旧连接入场被拒（`room_stale_epoch`），不扣费 |
| `SharedNodeCompetitionAndRetry` | 四人在同一资源点，各把同一采集命令并发发三次；资源耗尽；站错区域 | 单实体 Nest 串行 + 业务序号：每条命令只采一次，资源点不被多扣。业务拒绝不写状态 |
| `CraftCapacityCancellationAndHealing` | 制作预扣原料并占住 3 格；背包满后采集被拒；取消时退料，重发取消不重复退；期限到达完成制作；治疗只用一个药剂 | 期限由驱动 `DeliverDue` 投递。回执重放不重复改背包 |
| `DeathDropsAndConcurrentLoot` | 野外连扛六次伤害死亡，整包掉落；三人并发抢同一件食物；死者兑付为 0，金币与背包都不变 | 竞争同一件物品只有一人成功。死亡不复活，不重复掉落 |
| `ChannelCancellationAndAtomicClaim` | 移动打断撤离读条；读条中不能制作；读条完成前兑付被拒；完成后封存清单；兑付写入后失败回滚；八次并发兑付。另一人做好药剂再撤离，兑付 0 金币 + 1 件药水，写入后失败回滚，四次并发只入包一次 | 多实体兑付：wallet 金币、bag 药剂与房间的 `Claimed` 一起提交，只到账一次。金币溢出由 wallet 检查 |
| `ReconnectPrivateInventoryAndDeadline` | room 用 `RoomDisconnect` 标断线后不能操作，队友视图里 `Connected=false`。`RoomReconnect` 换连接拿新代际；旧代际迟到的断线返回 changed=false、不报错，不影响新连接；旧代际的命令被拒；新连接按序号查旧回执；旧连接拿新代际查回执被拒（`room_stale_epoch`）。局外人查看被拒，`RoomJoin` 被名单监听拒绝（`room_not_member`）。队友视图不含他人背包。期限到达后新命令被拒，定时器完成制作 | 席位代际与连接归 room，命令身份经 `Authorize` / `Member` 核对。准入以期限为界 |
| `ExpiryCannotReopenOrReenter` | 业务时钟越过结束时刻一小时后投递一次。实体一直在内存里，不是进程重启。已开始且在结束前完成的撤离保留，其他人死亡。之后重复入场不复活、不再扣费 | 终态由服务器判定。一次触发处理到结束为止的全部到期事件 |
| `UndoRestoresMaterialsJobAndTimer` | 制作写入后 handler 失败 | undo 回滚后，背包、制作任务和定时器节点一起恢复，重试同一命令成功 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令。每条新连接先接管席位（`reconnect` → room 的 `RoomReconnect`）。覆盖业务闭环、结算重试、TCP 重连与拒绝路径。TCP 重连并接管之后，旧代际的原样重放被拒，客户端改用 `SurvivalReceipt` 按新代际查旧回执 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路。鉴权与提交器是替身，见 [Robot](ROBOT.md) |

兑付单价 `Rules.Prices` 只有木材、矿石、食物三项，药剂不兑金币。规则场景（前四个）调用 `Apply` 时，“room 报告的在线状态”这个参数传 true。

### 4. 按值捕获配置

`OpenCatalog` 用 `configdata.MustRegisterObject` 登记 `survival_rules`，文件是 `survival.json`。`Validate` 失败时整次加载或重载被拒，旧快照继续服务，见[业务表发布](guide/07-config.md)的“发布是整体的”一节。

成局入口先取 `catalog.Current()`，再用 `CaptureRules` 得到 `Rules` 值，交给 `Sync_SurvivalInit`。整份 `Rules` 写进探险状态。之后的入场费、时长、伤害间隔和兑付单价都用开局那一代，热更只影响新开的探险。公网请求**不携带** Rules。

一个进程只有一份“当前配置”。`configdata.Store` 装载成功，就成为进程的当前配置。兑付时 bag 的 `Bag().Add` 经 `generated.ItemByID` 读的就是它。

夹具为了能独立演示，在 `OpenCatalog` 里另开了一个只含 `survival_rules` 的 Store。它一装载，就把工程的道具表顶掉了，所以用例先捕获规则，再装载 `configs/data`。正式工程要把 `survival_rules` 登记进工程自己的 Registry，和道具表等生成的表一起装载，不要另开 Store。

### 5. 入场、命令身份与物资守恒

#### 入场

`MultiSync_SurvivalEnter(player, raid, epoch, connection)` 同时锁 Player 和 Room，按下面的顺序执行：

1. 经 room 核对身份，规则见下面的身份核对表。
2. Player 必须已经建档（`Enter().Built()`）。
3. 这一席已经 `Joined` 时直接返回，不再扣费，也不复活。
4. 否则经 wallet 扣 5 永久金币（`Wallet().Add(-5)`），余额不足答 `wallet_short`。
5. 置 `Joined`，发初始物资：2 木材 + 1 食物。

这些修改在一个事务里提交。入场也受期限约束。探险结束时还没入场的席位记为 missed，入座了但没付费的也算。

#### 局内命令

`Sync_SurvivalCommand(raid, player, connection, command)` 执行一条局内命令。每席的命令序号从 1 开始单调递增。序号相同、各字段也相同的命令是重放，返回原回执。同一序号换了内容，或者跳了序号，都会被拒。

收到结果未知时，按原序号重发同一条命令，或者用 `Sync_SurvivalReceipt` 查回执。不要为了“再试一次”分配新序号。

每席账本最多 128 条。满了以后拒绝新命令，不淘汰旧回执。后台期限和兑付不受账本影响。

#### 身份核对

命令带 Epoch 和连接标识。Epoch 是这一席在 room 里的当前代际。

| 请求 | 经 room 核对什么 | 要求在线 |
| --- | --- | --- |
| 新命令，包括首次付费入场 | `Room().Authorize`：代际和连接都对 | 是 |
| 已有回执的重放、已入场后的重试、查回执 | `Room().Member` 核对代际，再核对席位认下的连接 | 否 |

旧代际或旧连接的请求一律答 `room_stale_epoch`。重放不要求在线，所以进程重启、全员断线后，用原连接和原代际重试仍能拿到原回执。

#### 写 handler 的方式

所有业务写 handler 都是 `rollback=undo`，durability 用缺省的 async。视图和回执查询是 `durability=memory`。

规则先在解码出的局部副本上执行，校验通过才写回 DAO。写入之后才发生的拒绝，由 Nest undo 撤回 DAO 和定时器。

#### 物资守恒

`Validate` 计算整局的物资账。下面几项之和要等于初始资源加上已入场玩家的初始物资：

- 资源点剩余
- 所有背包
- 所有死亡掉落
- 封存清单
- 在途制作占用的原料
- 已完成制作消耗的原料

药剂存量加已使用数，要等于完成制作数。只检查余额非负，发现不了“凭空多出一件”。

制作在途时，原料仍占背包 3 格。玩家不能靠预扣原料腾出空位、采满之后再让取消或死亡退料把背包撑爆。

完成撤离时，局内背包清空，物资写进不可变的 `Extracted` 清单。兑付不删除清单，所以重试返回同一金额和同样件数的药剂。

### 6. 期限与持久探险定时器

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as Room DAO（SurvivalState）
    participant T as 实体定时器
    C->>N: Room ID + Player ID + 连接 + 命令
    N->>R: room 核对代际 / 连接 / 在线，校验序号 / 期限，局部计算
    N->>R: 写回状态与回执
    N->>T: 删除旧节点，登记最早期限
    N->>N: WAL 提交（async）
    N-->>C: 回执
    T->>N: 到期投递 Tick（当前节点 ID / 期限）
    N->>R: 完成到期制作与撤离、结束或一次环境伤害，登记下一最早期限
```

#### 一个节点管所有期限

探险只用一个定时器节点。期限取下面几个时刻中最早的一个：探险结束、下次环境伤害、四席的制作完成和撤离完成。

最早期限已到、Tick 还没提交时，新命令一律被拒。等定时器提交后重发原命令即可，已成功的回执查询不受影响。这样玩家命令就越不过待处理的死亡或撤离。

#### 回调的处理顺序

回调先核对节点 ID 与 `SurvivalWakeTimer` 一致，`Param1` 与原期限一致，然后按固定顺序处理：

1. 完成已经到期的制作和撤离。开始制作和开始撤离时都要求完成时刻早于探险结束。同一名玩家不能同时制作和撤离。
2. 到达探险结束时刻时，仍在场的玩家死亡，未入场的席位记为 missed。第 1 步里已经到期的撤离保留成功。
3. 还没结束、环境期限已到时，野外（区域 1～3）每人扣 1 血，只扣一次。下次环境期限从当前时间起算。

所有席位都终结后本局结束，不再登记定时器。个人撤离完成就可以兑付，不必等队友。

#### 离线期间到期的处理

**框架不追帧**：实体不在内存期间到期的节点，加载后只触发一次，见[按实体的持久定时器](guide/10-time.md)一节。

本例据此在一次触发里处理所有已到期的制作、撤离和探险结束。环境伤害只算一次，不按离线时长逐次补扣。结束时刻永不延长，停机再久也不能靠离线续命。这是“硬结束 + 离线伤害暂停”的业务选择。

玩法有别的需求时：

- 需要准点推进：让实体常驻内存，由驱动按期投递 Nest 消息。
- 需要按墙钟补算离线伤害：在回调里自己做有界补算。`Fire` 带原定期限（`Deadline`）、触发时刻（`Now`）和 `Overdue` 标志。

驱动不唤醒不在内存的实体。离线的探险要等下次加载才推进。

#### 回调里能做什么

回调只经组件 API 操作本探险的期限。不要另建调度器，也不要直接改节点 map。需要 Player 一起变化的事，交给多实体 handler，见 [SLG 手册](SLG-INTEGRATION.md)的“在定时器回调里改状态”一节。

回调在 Nest 锁和事务内执行。校验失败时 panic，Nest 回滚这次 Tick。驱动收不到新期限报告会重投。`entitytimer.redelivered_total` 持续增长，说明 Tick 一直在报错或回滚。

### 7. 重连与视图

#### 断线与重连

席位的代际和连接归 room 模块管：

- 连接断了，断线订阅自动调 `RoomDisconnect` 把席位标成断线。业务也可以主动调。
- 换了连接的玩家带上次确认的代际发 `RoomReconnect`。它用 CAS 拿新代际，同一代际的并发重连最多一条成功。
- 旧代际迟到的断线返回 `false`，不影响新连接。
- 旧代际或旧连接发来的命令被拒，答 `room_stale_epoch`。
- 新连接用 `Sync_SurvivalReceipt(raid, player, connection, epoch, seq)` 查旧序号的回执，Epoch 填当前值。

room 的在线状态不落库。进程重启后全员断线，玩家要先 `RoomReconnect` 才能下新命令，第 12 节的第二个进程就是这样续局的。

掉线的玩家照样按期限承受环境伤害和探险结束，不能靠断线停表。

#### 视图

`Sync_SurvivalView(raid, player, connection)` 先经 room 的 `View` 核对成员和连接，断线时也能读。它返回：

- 阶段、期限、资源点、死亡掉落
- 各席的公开状态：ID、状态、位置、生命、room 报告的在线
- 本席的当前代际、自己的背包、封存清单、制作和撤离的完成时刻、下一序号
- 配置的 hash

视图里没有他人的背包、制作、清单和账本，也没有配置内容本身。

不要给 `State` 加 Sync 标记，也不要直接下发整个实体。需要推送时，按 [self_sync](PLAYER-ACCESS.md) 写业务视图，见那篇的“玩家看自己的状态（self_sync）”一节。

### 8. 兑付与存储格式

#### 兑付

`MultiSync_SurvivalClaim(player, raid)` 同时锁 Player 和 Room，只在本人已撤离或已死亡时可用：

- 撤离者：清单里三种材料按冻结单价兑成金币（`Wallet().Add`）。药剂按件放进背包（`Bag().Add(survival.MedkitItem, n)`，道具 1001 药水）。
- 死亡者：兑付为 0。

wallet、bag 和这一席的 `Claimed` 一起提交。并发重试、冷加载后的重试都只到账一份。“领过没有”只看 `Claimed`，所以 wallet 和 bag 都用不留回执的 `Add`。

背包里药水已到单种上限（道具表里是 99）时，`Bag().Add` 答 `bag_stack_full`。整笔兑付回滚，金币也不到账。玩家整理背包后重试即可。

兑付不要求在线，也不过 room 的身份围栏。玩家身份取自会话，和塔防领奖相同。

这是同一原服内的多实体原子提交，不是跨 sid 的分布式事务。Player 在别的 sid 时，走 Remote / Saga 原服协作，见 [Saga](guide/06-saga.md)。原生步骤的单进程容量有限，见 Saga 指南的“接入与运维”一节。

#### 存储格式

存储格式分两层：

| 层 | 内容 | 改动规则 |
| --- | --- | --- |
| DAO 持久键 | `survival_state`、`survival_wake_timer`，以及模块的 `wallet`、`bag`、`enter`、`seats` 等 `store` 键，它们就是 Mongo 里的键 | 改 Go 字段名时保留原 `store` 键。改 `store` 键或删字段时，库里的旧键不再加载，下一次整文档写回就丢了，`roost generate` 和加载时只打 WARN。要改就先离线迁移，见 [schema 变更](SCHEMA-MIGRATION.md) |
| 业务 JSON | `SurvivalState` 里的 `Schema=1` 是业务格式版本。加载时拒绝未知字段、尾随数据、超过 256 KiB 的状态和违反守恒的物资账 | 改业务格式同样要离线迁移，并配套改代码。只改 DAO 的 `_schema` 不会迁移 JSON 内容 |

### 9. 常见接入问题

- 锁目标没被识别。不写 `target` / `targets` 时，Nest 生成器把类型名含 `Entity` 的参数推断为锁目标，所以本夹具的锁接口叫 `ISurvivalRaidEntity` / `ISurvivalPlayerEntity`。名字里没有 `Entity`、又没写 `target(s)` 时，`roost generate` 报 `//roost:nest found no entity parameter` 并点名 handler，见 [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。
- 多实体锁档。入场和兑付同时锁 Player 和 Room。实体分类的取值就是锁序等级，定义在 `framework/entity/category_order.go`。房间是多名玩家争用的场景对象，room 模块的 `Room` 已经放在 `EntityCategoryWorld`，总比 Player 先取锁，锁序固定。自己另建房间实体时，要自己改锁档。
- 名单监听要放行普通房。`OnSurvivalJoining` 只拦 `SurvivalState` 非空的房。room 模块自带的场景用的都是普通房，要是把普通房也拦住，这些场景在 `module verify` 里会失败。
- 连接标识必须来自服务端 Session，用 `room.ConnectionKey(session)` 取。从客户端 PB 里取，或者拿玩家号代替，旧连接就能操作新席位，见 [room 模块 README](../../modules/room/README.md) 的“在玩法命令里核对身份”一节。
- 兑付需要道具表。药剂进 bag 要求进程已装载 `configs/data`，也就是 bag 自带的道具表。没装载，或者被另开的 Store 顶掉（第 4 节）时，`Bag().Add` 答 `bag_item_invalid`，整笔兑付回滚。
- handler 里不要发同步 Nest 请求。已知的参与者一次传给多实体 Sender。handler 内的同步请求会被框架拒绝，报 `ErrSyncInHandler`。
- 实体创建和业务初始化要分开。启用 DataEngine 后，普通持久实体在事务外 `Create` 会补一次 strict 提交，在 Nest 内则随本事务提交。没有 DataEngine 的离线夹具只建在内存里。初始金币由 enter 的首次初始化事务发（`EnterFirst` 监听），首次入场则是房间上的 `Joined` 事实。Remote 新建实体的规则见 [DataEngine](guide/03-dataengine.md)。
- 测试里的定时器时钟是全局的。Room 的定时器驱动 `TimerDriver` 是 `game/entities/room` 包级变量，夹具调它的 `SetClock`，而 `SetClock(nil)` 撤不掉已设的时钟。同一测试进程里先跑本玩法、再跑别的 Room 定时器场景（例如再装 turn），后者会读到这只时钟。脚本和 `module verify` 按 `-run` 分开跑，不受影响。

### 10. 练习

试着加下面任一功能：

- 局外仓库：撤离时把木材、矿石也按件存进背包（bag 道具表加行），不再兑成金币。
- 队友复活。

先写清拥有者、幂等身份（哪个序号域、哪个准入事实）、事务参与者、配置代际和恢复语义，再决定用 Nest、定时器还是 Saga。不要另造一套和框架平行的持久或并发状态机。

## 第二部分：验收

### 11. 跑业务纵切

```bash
bash scripts/test-survival-extraction-generated.sh
```

脚本按 3.1 的步骤生成工程，并依次做下面几件事：

1. 跑 `roost generate` 之前，先用 `replace` 把 core 依赖指回当前检出。
2. 用 `-race` 跑 3.4 的 13 个顶层场景：4 个规则场景、8 个 Nest 场景、1 个业务 Robot 场景。脚本核对场景全部实际通过、没有 skip，防止 `-run` 写错时 `go test` 仍报 ok。
3. 对生成工程执行 build、vet、`roost id check` 和 `roost generate --check`。
4. 经 `genre-common/modules.sh verify` 跑已装模块自带的场景（`roost module verify --json`）。每个模块的通过数要等于本检出 `modules/<名>/module.yaml` 里的 `verify.pass`，且没有 skip。
5. 把第 12 节的真实依赖用例复制进工程，只编译（`go vet`）不运行。生成器签名一变，这一步就会失败。

相关环境变量：

| 变量 | 作用 |
| --- | --- |
| `ROOST_SURVIVAL_EXTRACTION_KEEP=1` | 成功后也保留临时工程。不设时成功即删除，失败总是保留 |
| `ROOST_GENRE_OUTPUT` | 指定输出目录，代替临时目录。设了之后不自动删除 |
| `ROOST_SURVIVAL_EXTRACTION_REAL=1` | 追加第 12 节的真实 WAL / Mongo 崩溃恢复用例 |
| `ROOST_DATAENGINE_IT_MONGO_URI` | 真实依赖模式必填：隔离 Mongo 副本集的地址 |

`scripts/pretag.sh` 会跑缺省模式。真实依赖模式没有挂在 `dataengine-env.sh test` 里。改 `game` 模板、`add dao` / `add entity` / `add timer`、多实体 Sender 或 Nest 生成时，要手动跑一次。

业务 Robot 用例 `TestSurvivalExtractionRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装，即 3.1 里的 Robot 一步。它走真实 TCP / PB → 正式 Sender / Nest → DAO 的业务闭环，覆盖结算重试、TCP 重连和拒绝路径，同时生成 `cmd/robot` 和 `loadtest/README.md`。其中鉴权和持久化是替身，不能代替上线验收。网络验收的范围见 [Robot](ROBOT.md)。

缺省模式覆盖的框架契约：

- 公共 CLI 和模块安装器生成的 Player / Room DAO，包括 room、wallet、bag、enter 的状态和撤离追加的字段。
- Room 实体定时器、多实体 Sender 和 Nest 在 12 个业务组合下的事务。
- undo 回滚：wallet、bag 和房间状态一起回滚。
- 锁顺序、业务幂等、room 身份围栏和期限核对。
- 配置原子发布和按值冻结。
- 物资守恒校验，视图字段和归属校验。

Nest 用例里的期限经驱动的 `DeliverDue` 投递，实体一直在内存。夹具里的数值都是样例。

### 12. 跑真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备独立的 Mongo 副本集，并设置 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享业务库。在共享隔离环境里，遵守那里的持锁和命名规则。然后运行：

```bash
ROOST_SURVIVAL_EXTRACTION_REAL=1 bash scripts/test-survival-extraction-generated.sh
```

它在第 11 节之后追加 `TestSurvivalExtractionRealCrashRecovery`，这个用例登记在根包的 `integration_coverage_test.go` 里。每次运行用唯一的 DAO 库和 WAL 目录。成功后删除这次的库；失败时保留生成工程、WAL 和库名供诊断，查完手动删除。

用例分四步：

1. 子进程经文件 WAL 提交一局的开头，业务命令用缺省的 async：
   - 四名玩家建档（enter，含初始金币）、开房与名单、四人经 room 入座、四人付费入场。
   - 6 条命令：玩家 0 开始制作；玩家 1 去木材区采集一件，回安全区开始撤离读条；玩家 2 走进野外。

   后台投影是关的。用例断言 WAL 里有 24 条已确认、未投影的记录：5 个实体新建 + 4 次建档 + 1 次开房与名单 + 4 次入座 + 4 次入场 + 6 条命令。在 Nest 之外 `Create` 持久实体时，每个各补一条 strict 隔离事务。确认制作和撤离都在途、有待执行的定时器之后，父进程 SIGKILL 它启动的子进程。

2. 父进程用同一 WAL 和 Mongo 冷加载，业务时间比开局晚 10 秒。此时撤离读条、制作和第一个环境期限都已过；如果一直在线，按 5 秒间隔玩家 2 会扣两次血。用例断言：
   - 整份探险状态和定时器 ID 与崩溃前逐字节一致。
   - room 的席位、代际和连接标识都在，在线状态为空，即全员断线。
   - 6 条命令用原连接、原代际原样重放，回执不变。重放不要求在线。

3. 用例先断言冷加载已经把存量的最早期限报告给驱动索引（`DueOf`），然后启动驱动自己的投递循环（`Driver.Start`，和进程装配是同一入口，用例不调 `DeliverDue`）。循环投递一次加载后的补触发，投递计数恰好是 1。这一次里：
   - 玩家 0 得到药剂。
   - 玩家 1 的清单封存为 3 木材 + 1 食物。
   - 玩家 2 只扣 1 血。
   - 结束时刻不变。全员断线不妨碍定时器推进。

   接着：重复入场不再扣费；玩家 1 先兑付，得 4。断线时玩家 0 的新命令被 room 拒绝（`room_stale_epoch`）。四人各换一条新连接，带上次的代际 `RoomReconnect` 拿到新代际。另外三人在安全区开始撤离，玩家 2 先走回安全区。业务时间推进到读条完成时刻，循环按时投递第 2 次，三人同时撤离，本局结束，全程没有重投。

4. 停掉驱动后四人各兑付三次。最终永久金币是 95 / 99 / 98 / 98：初始 100，扣入场费 5，加上各自清单里材料兑的 0 / 4 / 3 / 3。玩家 0 清单里的 1 个药剂进了背包（1001 药水 1 件），其余三人为 0。

   正常关闭后再起第三个进程冷加载，核对探险状态、四人金币和药水与关闭前一致。然后用换过的连接重试入场、重放命令、重试兑付，结果都不变。换连接之前的旧代际命令被代际围栏拒绝，改按当前代际查回执，回执不变。

这个用例覆盖：已回复的提交（async，写进 WAL 文件即回复）在 SIGKILL 后能从未投影的 WAL 恢复；在途的制作和撤离读条、背包、资源点、回执、room 席位与代际、定时器节点完整恢复；在线状态按 room 的契约清空，成员换连接重连后续局；驱动循环在冷加载后自动补触发一次、不追帧，之后按时投递下一期限；跨进程重试不会重复扣入场费，也不会重复兑付金币或药水。

### 13. 判断问题归属

地图、物资、配方、伤害和价格没有默认实现，这本身不算框架缺陷。在合法的接口调用下出现下面的情况，就要在公共实现里修：

- 丢期限
- 重复扣费或重复到账
- 物资凭空增减
- 状态越权
- 生成物编译失败

本机功能、跨机故障和长稳要分别下结论。缺少实际证据的项继续算作未验收。

## 限制

### 运行时与状态

- room 的在线状态不落库。进程重启后全员断线，玩家要先 `RoomReconnect` 换上新代际才能下新命令，客户端要处理这一步。
- room 模块不广播房间状态。客户端看到的探险要经已鉴权的视图入口（`SurvivalView`）读取。
- 离线期间到期的期限，实体加载后只补触发一次，框架不追帧，驱动也不唤醒不在内存的实体。业务要在这一次触发里处理所有已到期事件。需要准点推进就让实体常驻内存；需要补算离线伤害就在回调里自己做有界补算。
- 每席命令账本至多 128 条，满了拒绝新命令、不淘汰旧回执。需要更长的局要调整业务上限。
- 一局状态整段存成一个业务 JSON：单个状态最多 256 KiB 并整体提交，加载时整段校验。这是教学规模，没有生产吞吐或延迟承诺，规模更大时要自己评估存储设计。
- 缺省 `async` 下，整机掉电或内核崩溃可能丢最后一个组提交间隔（缺省 10ms）的已回复修改。回复时也不保证 Mongo 已投影。
- 兑付是同一原服内的多实体原子提交。Player 在别的 sid 时要自己接 Remote / Saga 原服协作。

### 接入与数据

- 进程没装载 `configs/data` 时，兑付药剂会答 `bag_item_invalid`。药水达到单种上限 99 时整笔兑付被拒（`bag_stack_full`），金币也不到账，处理后可以重试。
- 直接 `Create` 探险房间不读存储，拦不住删过档或存了但没加载的 ID。房号要用 id-gen 发新号，并经 lifecycle `GetOrCreate` 取到或建出实体。
- “一名玩家同时只在一局”这类唯一性框架不保证，要在成局服务里自己处理，可参考 `service/match`。
- 改 DAO 的 `store` 键或删字段时，库里的旧键不再加载，下一次整文档写回就丢失，生成和加载只打 WARN。要改先做离线迁移。
- 夹具用合成的已鉴权身份和固定名单，没有演示 id-gen、lifecycle 和匹配接线。接正式工程时要自己补上。

### 测试没有覆盖的部分

- 缺省模式的提交器是替身，不含文件 WAL fsync 和 Mongo。要验证持久化，跑第 12 节的真实依赖模式。
- 缺省模式是单进程，没有 Redis / NATS。鉴权是合成身份，连接标识是夹具给的固定串，断线由用例直接调 `RoomDisconnect`，没有经过断线订阅。
- 缺省模式没有覆盖加载后补触发和驱动投递循环的计时。`ExpiryCannotReopenOrReenter` 是业务时钟跳过结束时刻，不是进程重启。
- 账本上限只在纯状态测试里直接填满验证，没有经 Nest 实际跑满 128 条命令。
- 视图只验证了字段和归属校验，没有联调公网 TCP 协议或客户端引擎。
- 崩溃恢复用例没有覆盖：提交在途或结果未知时的崩溃、磁盘断电、WAL 损坏或丢盘。
- 崩溃恢复用例在探险结束前收局，恢复路径上的结束处理没有覆盖；结束处理只由 Nest 用例覆盖。
- 崩溃恢复用例冻结业务时钟，由循环按 `MaxWait` 重读，没有覆盖系统时钟下的长时间计时。准入失败重试和 Redeliver 只由 entitytimer 包的测试覆盖。
- 崩溃恢复用例没有覆盖多进程并发、跨机和 Redis / NATS。四个逻辑玩家是同进程 Sender 并发，不是四台客户端，容量和长稳都没有测。

### 上线前要补的功能

- 本例没有实现或验收下面这些，上线前要由业务补齐并自己验收：真实客户端与公网鉴权、经真实 TCP / Gate 的断线订阅、匹配与队友补位、开放世界地图与 AOI / 视野、命中 / 物理移动 / 反作弊、PvP 与队友伤害、完整 Skill Host、局外逐件仓库与装备携入携出、自动结算、长期归档、跨 sid 兑付与权威 HA。
