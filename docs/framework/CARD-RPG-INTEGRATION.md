# 卡牌 RPG 框架学习与验收

本手册讲怎样用 core 的正式接口做“角色卡收集养成 + 三人编队回合制 PvE”。第一部分“学习”讲框架怎么用、为什么这样设计，按配置、抽卡、养成、开局、回合、领奖的顺序给出阅读路线和可编译的调用示例；第二部分“验收”讲怎样自己跑测试。准备用 core 做抽卡养成、回合制 PvE 一类游戏的后端工程师从这里开始读。

最快的上手方式：在仓库根目录生成一个保留下来的练习工程，再按第 3 节的顺序读。

```bash
ROOST_CARD_RPG_KEEP=1 bash scripts/test-card-rpg-generated.sh
```

卡池、概率、英雄数值、经济和关卡内容都由游戏自己定义。文中的业务夹具只是学习和验收用的样例：六种角色卡、三张初始上阵卡、三关（每关两波敌人）、五抽保底，以及等级、星级、装备三种成长。框架和生成器都不包含任何卡牌 RPG 规则，生成器也不生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。其他游戏类型的手册见 [SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)。

## 第一部分：学习

### 1. 适合谁、先读什么

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md) 和 [DataEngine](guide/03-dataengine.md)。第一次学的话，建议先读完 [SLG 手册](SLG-INTEGRATION.md)的第一部分，它把 Entity、DAO、Nest 和实体定时器的基本接法讲得最细。然后再读本篇。

本类型用**服务器权威回合**：服务器决定当前行动者、结算伤害、推进回合。客户端只提交本方动作，展示已提交的状态。回合制不需要 Lockstep 那样实时广播输入；需要帧同步的玩法看 [MOBA](MOBA-INTEGRATION.md)。

### 2. 状态归谁

样例工程的做法是“装模块，只写模块没覆盖的部分”：

- 建档交给 enter 模块。
- 金币交给 wallet 模块。
- 钻石和尘是 bag 模块里的道具。
- 体力交给 stamina 模块。
- 抽卡交给 gacha 模块。
- 首胜任务交给 task 模块。
- 卡牌实例、养成、回合战斗、首通和扫荡由业务手写。

每种状态的拥有者和接法见下表。

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 建档（初始卡组、初始资产） | **enter** 模块 | `EnterInit`；初始卡组与 100 金币 / 100 钻石 / 20 尘写在 Player 上的 `event.EnterFirst` 监听（`game/entities/player/card_rpg.go`） | 只装 enter，不装 login / portal；夹具用合成身份 |
| 金币 | **wallet** 模块 | `Wallet().Add`（养成扣费、领奖、扫荡）；抽卡由 gacha 扣 | wallet 只有一种货币 |
| 钻石、尘 | **bag** 模块的道具 2001 / 2002 | `Bag().Add` / `Remove`；两个道具号是工程道具表 `item.csv` 的行（见 3.1），bag 的规则入口 `items.go` 不改 | 次要货币做成 bag 道具 |
| 体力 | **stamina** 模块 | 开局、扫荡在同一事务里调 `Stamina().Spend`；视图取 `Current(now)` | 规则用模块缺省（上限 100、每 5 分钟 1 点），对所有玩家立刻生效 |
| 抽卡、保底、十连、请求回执 | **gacha** 模块（连带 wallet、bag） | 卡牌 handler 调 `Gacha().Draw(key, 卡池 2, n)`，同一笔事务把英雄道具换成卡牌实例、重复卡转碎片 | gacha 只扣金币、随机不可验证、回执窗口 64（第 5 节） |
| 首胜任务 | **task** 模块 | 领奖时 `Task().Report("card.won", 1, now)`；客户端经 `TaskClaim` 领 10 钻石 | 任务表行由脚本追加（101 号，永久） |
| 卡牌实例与碎片、编队、养成 / 开局账本、关卡进度、战绩 | Player DAO（`State` 业务 JSON，手写） | 生成的 Player DAO 字段，只在 Nest 事务里经 mutator 修改 | 一个模板一张卡；正式的卡牌实例、多套装备、分解政策要另建模 |
| 一场战斗：冻结的配置与编队、种子、动作日志、当前状态 | CardRun 实体的 DAO | `roost add entity CardRun` + `add dao`；与 Player 在同一原服，开局 / 领奖用多实体 Sender | 战斗日志整段存在 DAO 里，每局至多 120 次动作 |
| 回合期限（超时托管） | CardRun 的实体定时器 | `roost add timer --entity CardRun`；节点存在 DAO 里，驱动到期投递 Tick | 离线期间到期的节点只在加载后补一次，框架不追帧 |
| 配置（英雄、关卡数值；卡池价格与保底在 gacha 表） | configdata Store / Snapshot | 卡牌规则对象与工程生成的表登记在同一个 Registry → Load 时校验 → 请求开始时捕获一份快照，按值传给 Sender | 字段范围由业务 `Validate` 定义；校验失败不发布 |
| 战斗属性与战力 | 业务声明的 HeroStats | `roost add attribute HeroStats`，生成访问器、脏位、派生 `Power` 与快照 | 持久的养成事实仍在 Player DAO，属性只在开局时计算 |
| 伤害结算 | 纯函数 | [`combat.ResolveDamage`](../../gameplay/skill/combat/damage.go) 的定点护甲 / 暴击 / 护盾 / 血量管线 | 法力、治疗、毒伤、目标规则属于业务 |
| 客户端看到的资料与战斗 | 业务视图 `ProfileView` / `BattleView` | 已鉴权入口经 Nest 锁内读取，只返回允许的字段 | 原始 DAO `State` 含私有密钥与内部账本，不加 Sync 标记 |
| 登录与账号 | account / Player 静态 sid | 复用正式生命周期与登录鉴权 | 夹具直接用合成的已鉴权身份；账号链见[玩家接入](PLAYER-ACCESS.md)与 game-demo |

```mermaid
flowchart LR
    A[已鉴权请求] --> B[捕获配置快照]
    B --> C[生成 Sender]
    C --> D[Nest 锁 Player / CardRun]
    D --> E[业务规则改 DAO 与回合定时器]
    E --> F[WAL 提交（async）]
    F --> G[回复业务视图]
    F --> H[提交后报告新期限给驱动]
    H --> I[到期投递 Tick：超时托管一回合]
```

写 handler 时不用写 durability，用缺省的 `async` 就行。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔（缺省 10ms）里的修改。回复时也不保证 Mongo 已经投影，详见 [DataEngine](guide/03-dataengine.md)。

### 3. 生成并阅读练习工程

#### 3.1 生成工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_CARD_RPG_KEEP=1 bash scripts/test-card-rpg-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成工程在其中的 `project/`。脚本做的就是一个新工程的接入步骤：

1. 建工程：`roost project new card-rpg-practice -module example.com/card-rpg-practice -template game`。
2. 装模块：`roost module add enter wallet bag stamina gacha task`。模块清单写在脚本的数组里，经 `scripts/testdata/genre-common/modules.sh add` 安装，它会再核对每个模块都已登记。stamina 会连带装上 rules。Player 主 DAO、玩家 TCP 接入和自身同步由模块的 plan 代办，不用再 `add dao Player`。
3. 加实体、DAO、定时器和属性：`roost add entity CardRun`、`roost add dao CardRun --entity CardRun`、`roost add timer --entity CardRun`、`roost add attribute HeroStats`。
4. 改业务文件，只改下面几处：
   - 在 `db/def/player.go` 的 `PlayerDao` 末尾加 ``State string `store:"state" dao:"nosync"` ``，存卡牌存档。资产在模块状态里，不在这里。
   - 在 `db/def/card_run.go` 加 `State` 与 ``TurnTimer int64 `store:"turn_timer" dao:"nosync"` ``。
   - 把 `game/entities/card_run/entity.go` 注解里的 `category=entity.EntityCategoryOther` 改成 `EntityCategoryWorld`。Run 和 Player 一起锁，放在更低的锁档，锁序就固定了。
   - 在模块自带的表后面追加卡牌的行：`item.csv` 加 2001 钻石、2002 尘、2101～2106 六个英雄道具；`gacha_pool.csv` 加卡池 2（单抽 2 金币、`pity_after` 5、保底道具 2106）；`gacha_drop.csv` 加卡池 2 的六行（权重 27 / 27 / 26 / 7 / 7 / 6）；`task.csv` 加 101 号永久任务“首胜”（事件 `card.won`、奖道具 2001 × 10）。
   - 放入业务文件：业务包 `game/modules/cardrpg/`、属性声明 `game/modules/gameplay/attribute/hero_stats.go`、定时回调 `game/entities/card_run/timer_handlers.go`、建档监听 `game/entities/player/card_rpg.go` 和 handler `game/handler/card_rpg.go`。
5. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> card-rpg`。它安装业务 PB、已鉴权 TCP → Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
6. `roost generate`：生成组件、访问器、属性代码和 Sender。不要手改生成文件。加字段时 generate 会打印 `WARN: … new stored key "state" …`，这是 DAO 持久键变化的提示。加字段不需要迁移，老文档读成零值，见第 7 节。
7. 依次跑 build、vet、`id check`、`generate --check`，最后跑 `modules.sh verify`。它照跑已装模块自带的场景，要求每个模块（以及联动 `<a>+<b>`）的通过数等于本检出 `modules/<名>/module.yaml` 里的 `verify.pass`，且没有 skip。

钻石和尘在建档时由 `EnterFirst` 监听发放，两个道具号只登记在 `item.csv`。模块自带场景的测试会像正式启动一样装载工程的 `configs/data`（安装器写的 `roost_config_data_test.go`），所以 enter 自带的场景也认得这两个道具号，bag 的规则入口 `items.go` 不用改。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装配了 CardRun 的定时器驱动，`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线不用手写。

#### 3.2 阅读顺序

进入 `project/` 后按下表顺序读。括号里是仓库内的源文件。

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/cardrpg/catalog.go`（[catalog.go.txt](../../scripts/testdata/card-rpg/catalog.go.txt)） | 配置怎样经校验发布？一次操作 / 一场战斗怎样固定一代？ |
| 2 | `game/modules/gameplay/attribute/hero_stats.go`（[attributes.go.txt](../../scripts/testdata/card-rpg/attributes.go.txt)） | 属性声明里写什么？生成器管理哪些东西（访问器、脏位、派生 `Power`、快照）？ |
| 3 | `game/modules/cardrpg/profile.go`（[profile.go.txt](../../scripts/testdata/card-rpg/profile.go.txt)） | 卡牌存档里还剩什么（资产都在模块）？英雄道具怎样换成卡牌 / 碎片（`Collect`）？养成怎样只算出要动的模块资产（`Effects`）？ |
| 3A | `game/entities/player/card_rpg.go`（[enter_first.go.txt](../../scripts/testdata/card-rpg/enter_first.go.txt)） | 建档写什么、发什么，为什么只发一次（enter 的 `Initialized`）？ |
| 4 | `game/modules/cardrpg/battle.go`（[battle.go.txt](../../scripts/testdata/card-rpg/battle.go.txt)） | 谁决定当前行动者和目标？同一配置、初始状态、种子和日志能否重算出同一结果？ |
| 5 | `game/handler/card_rpg.go`（[handlers.go.txt](../../scripts/testdata/card-rpg/handlers.go.txt)） | Player、Run、定时器、模块组件（gacha / wallet / bag / stamina / task）的调用和领奖分别在哪个锁与提交边界里一起生效？ |
| 6 | `game/entities/card_run/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/card-rpg/timer_handlers.go.txt)） | 回合结束怎样替换定时器身份？离线很久为什么只补一回合？ |
| 7 | `game/handler/syncsender/` | 生成的 Sender 怎样把目标 ID 与业务参数交给 Nest；业务调用它，不手改 |
| 8 | [gameplay_test.go.txt](../../scripts/testdata/card-rpg/gameplay_test.go.txt)、[catalog_test.go.txt](../../scripts/testdata/card-rpg/catalog_test.go.txt) | 并发、拒绝、回滚、旧请求与隐私怎样实际验证 |
| 9 | [persistence/recovery_test.go](../../scripts/testdata/card-rpg/persistence/recovery_test.go) | 已确认但未投影的记录在 SIGKILL 后怎样恢复？领奖后再重启会不会再发奖？ |

读的时候要分清几种身份：

- Player 和 Run 用框架的完整 EntityID。`Card.ID` 是玩家内的模板卡标识，不能当 Nest 目标。
- 抽卡的身份是 gacha 的请求键，由客户端生成，重试时原样重发。
- 管理（养成、编队、扫荡）和开局是两个独立的单调序号域。
- 回合序号只属于一个 Run。定时器节点 ID 又是 Run 内的另一个身份。

还有四个容易混的“版本”：配置内容 hash、业务 `State` 里的 `Schema`、DAO 的 `_schema` 和 core 版本，它们互不相关。

#### 3.3 用 Sender 调用

把下面的文件放进保留的生成工程（例如 `internal/cardflow/flow.go`）就能编译。`client` 是当前服务的 Nest 客户端，`catalog` 是进程启动时用 `cardrpg.OpenCatalog` 打开的配置。EntityID 都是完整 ID。

调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装填入，取的是这条消息冻结的业务时间 `fctx.NowMilli()`，所以 Sender 签名里没有它。业务时间的规则见[时间与定时器](guide/10-time.md)里“业务时间一律取自 ctx”一节。

```go
package cardflow

import (
	"context"

	"example.com/card-rpg-practice/game/modules/cardrpg"
	syncsender "example.com/card-rpg-practice/game/handler/syncsender"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// drawTrainAndStart 是已鉴权入口的调用顺序：十连、升级一张卡、开第一关。
// 抽卡请求键与两个序号由客户端生成，重试时原样重发；Rules 由服务器捕获，不来自请求。
func drawTrainAndStart(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID, candidateRunID int64, drawKey string, manageSeq, runSeq uint64) (int64, error) {
	rules, err := cardrpg.CaptureRules(catalog.Current()) // 一次操作只捕获一份快照
	if err != nil {
		return 0, err
	}
	s := syncsender.NewCardRpgSender(client)
	if _, err := s.Sync_CardDraw(ctx, playerEntityID, drawKey, 10); err != nil { // gacha 扣金币、抽样，道具换成卡牌
		return 0, err
	}
	level := cardrpg.Manage{Seq: manageSeq, Kind: "level", CardID: 1, Target: 2}
	if _, err := s.Sync_CardManage(ctx, playerEntityID, level, rules); err != nil {
		return 0, err
	}
	// 首次与重放都返回原 Run ID；此后查看、出手、领奖一律用返回值。
	return s.MultiSync_CardStart(ctx, playerEntityID, candidateRunID, runSeq, 1, rules)
}

// playAndClaim 让本方每回合自动出手、敌方回合走服务器内部入口，直到终态后领奖。
// 公网入口只接收本方的 Seq / Kind / Target；ActorID 由入口填已鉴权的 Player，敌方入口不暴露给客户端。
func playAndClaim(ctx context.Context, client nest.Client, playerEntityID, runID int64) (cardrpg.ProfileView, error) {
	s := syncsender.NewCardRpgSender(client)
	view, err := s.Sync_CardBattle(ctx, runID, playerEntityID)
	for err == nil && view.Status == "running" {
		if view.Actor < 3 {
			command := cardrpg.TurnCommand{Seq: view.NextSeq, ActorID: playerEntityID, Kind: "auto"}
			view, err = s.Sync_CardTurn(ctx, runID, playerEntityID, command)
		} else {
			view, err = s.Sync_CardEnemy(ctx, runID, view.NextSeq)
		}
	}
	if err != nil {
		return cardrpg.ProfileView{}, err
	}
	return s.MultiSync_CardClaim(ctx, playerEntityID, runID)
}
```

`candidateRunID` 要用 id-gen 发的新号，并先创建实体。直接 `Create` 不读存储，所以不能复用删过档或存了没加载的 ID。删档后该 ID 不能再用，见 [DataEngine](guide/03-dataengine.md) 的“冷加载与 schema”一节。夹具在测试里直接建实体，没有演示 id-gen 接线。重放时返回了原 Run，没用上的候选号就丢掉，不要复用。示例只演示调用方式，每次调用的错误要按业务逐个处理。

#### 3.4 每个场景学什么

| 场景（测试名前缀 `TestCardRPG`） | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| `CatalogReloadIsAtomicAndFrozenRulesRemainUsable` | 非法热更被拒，合法热更发布新一代 | configdata 校验失败不替换当前快照；已捕获的值和旧快照不被新发布改写 |
| `GeneratedAttributesDeriveAndSnapshotIsIndependent` | `Power = HP/10 + Attack*2 + Armor + Speed` | 生成器用业务的派生公式；属性快照与活对象独立 |
| `PrivateKeysNeverAppearInPublicProjection` | 视图裁掉战斗密钥、养成账本、种子、RNG、配置与日志 | 客户端视图由业务显式投影，不序列化整个 DAO State |
| `MalformedStateAndFrozenBattleTamperingFailClosed` | 加载时严格 JSON、重算整段日志 | 状态被改、冻结配置被改时拒绝解码，不带病运行 |
| `DrawConcurrentReplayPityAndConfigIdentity` | 八个相同抽卡请求并发 | 单实体 Nest 串行 + gacha 请求键：一次扣金币、一份十连结果，保底计数正确，十个道具恰好换成卡牌 / 碎片；同键换张数、非法键被拒；卡池涨价不重算旧回执 |
| `DrawRefusalAndUndoKeepFundsAndRandomStream` | 金币不足、handler 失败 | undo 回滚后金币、背包、保底、回执与卡牌都不变，没有半次十连；成功结果由 gacha 回执固定 |
| `GrowthFormationAndBattleLoadoutAreSeparateSnapshots` | 碎片升星、升级 / 装备扣费、换编队 | 开局把养成事实拷进战斗；局外再成长不改进行中的战斗 |
| `GrowthRejectsMissingCardsOldRequestsAndInvalidTeams` | 缺卡、越级、旧序号换内容、重复上阵 | 业务拒绝不写任何状态（卡牌存档与模块状态一起比）；相同旧请求只重放不再扣费 |
| `ConcurrentAdmissionHasOneRunAndOneEnergyCharge` | 同一开局序号八个并发、换候选 Run 重试、未领奖再开局、未解锁关卡 | 多实体 Sender：只建一局、只扣一次体力，重试返回原 Run ID、候选 Run 不被初始化 |
| `TurnAuthoritySequenceAndReplayDoNotRearmDeadline` | 只能控制本方当前角色，序号单调 | 客户端不能代敌方出手或注入超时；重放不重新掷随机、不重排期限 |
| `CombatUsesShieldsManaPoisonAndHealing` | 防御护盾、爆发耗法力并上毒、毒伤按回合结算、治疗 | 业务动作 + `combat.ResolveDamage` 的护盾 / 血量结算；推进后的日志能重算出同一状态 |
| `WinClaimSweepQuestAndConcurrentRewardReplay` | 打完两波获胜、八个并发领奖、首胜任务（task）、扫荡 | 多实体领奖事务：一份奖励（含首通）并上报一次 `card.won`，任务只领一次，扫荡扣体力只发普通奖励 |
| `RetreatHasNoRewardAndFirstClearOnlyPaysOnce` | 撤退、其他玩家领奖、同关再通 | 终态由服务器判定；撤退只收口不发胜利奖，非本人领奖被拒，首通奖励只发一次 |
| `TurnTimersIgnoreOldDeadlineAndOnlyCatchUpOnce` | 旧期限的 Tick、迟到很久的 Tick | 定时器 ID + 下一序号 + 原期限三重核对，旧事件不推进新回合；迟到很久的一次 Tick 只推进一回合。这里实体一直在内存里；离线重载见第二部分 |
| `UndoRestoresAdmissionTurnAndTimerAsOneFact` | 开局 / 出手后 handler 失败 | 体力（stamina）、准入账本、战斗状态、定时器节点一起回滚 |
| `LedgerBoundsAndOfflineEnergyKeepReplayEvidence` | 抽 65 次单抽；管理账本满 64 条；体力按时间补 | gacha 回执窗口只留最近 64 次、窗口内重放零写入、窗口外旧键当新请求；管理账本满了拒绝新写；stamina 保留零头、封顶，时钟回拨不恢复也不倒扣。开局账本的上限在代码里同样强制，但没有单独测满 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令：业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路；鉴权与提交器是替身（[Robot](ROBOT.md)） |

表里的数值是样例，不是公共框架规则。这些场景实际证明到哪一步，见第 11 节。

#### 3.5 场景的关键断言

抽卡跟 gacha 走，体力跟 stamina 走，所以下面这些场景的断言读的是模块状态：

| 场景 | 断言 |
| --- | --- |
| `DrawConcurrentReplayPityAndConfigIdentity` | gacha 请求键 `draw-1` 并发重放只扣一次 20 金币（`Wallet.Coins == 80`，回执 `Cost 20 / Balance 80`、gacha 回执 1 条）。保底道具只有英雄 6（`pity_item_id 2106`），连续 5 抽没有它就算违规，`Misses` 等于末尾的连续未中数。十个英雄道具恰好换成新卡或碎片，背包不留英雄道具，尘 = 20 + 碎片数。非法请求键答 `gacha_key_invalid`，零写入；同键换张数答 `gacha_key_conflict`。卡池热更涨价到 99 后重放，得到原回执、零写入 |
| `DrawRefusalAndUndoKeepFundsAndRandomStream` | 回滚后金币、背包、保底、gacha 回执与卡牌存档整份不变。同键重试是一次新的抽样，因为 gacha 失败的尝试没有持久结果。成功后同键重放得到同一回执、零写入。卡池涨价到 100 后十连答 `wallet_short`，整份不变 |
| `GrowthRejectsMissingCardsOldRequestsAndInvalidTeams` | 被拒后卡牌存档与模块状态整份不变；重放不再扣 `Wallet.Coins`，并且恰好扣过一次 5 |
| `ConcurrentAdmissionHasOneRunAndOneEnergyCharge` | 视图体力 98（stamina 缺省上限 100，只扣一次 2） |
| `WinClaimSweepQuestAndConcurrentRewardReplay` | 首胜是 task 的 101 号永久任务：领奖上报 `card.won`，`TaskClaim` 一次得 10 钻石（bag），第二次答 `task_claimed`。扫荡后体力 94。金币 / 尘读 wallet / bag（114 / 23 不变） |
| `RetreatHasNoRewardAndFirstClearOnlyPaysOnce` | `Wallet.Coins` 100 → 111 |
| `UndoRestoresAdmissionTurnAndTimerAsOneFact` | 卡牌存档与模块状态（含 stamina 存值与恢复起点）整份不变 |
| `LedgerBoundsAndOfflineEnergyKeepReplayEvidence` | 65 次单抽都成功，gacha 回执恒为 64 条。窗口内的 `draw-2`、`draw-65` 重放零写入，窗口外的 `draw-1` 当新请求再扣 1 金币。stamina 按 5 分钟一点恢复：1.5 个周期读到 99，2 个周期封顶 100，时钟回拨读到 98，不恢复也不报错。养成账本满 64 条后拒绝新写，状态不变 |
| `PrivateKeysNeverAppearInPublicProjection` | 一次编队后，视图里没有战斗密钥、`BattleKey`、`Operations`、`ConfigHash`。抽卡回执在 gacha 里，不在卡牌存档 |
| `RobotBusiness` | gacha 回执 2 条，`Wallet.Coins == 78`（100 − 20 − 2）；领奖后金币 86（78 + 8）；越权命令后整份资产不变 |
| 全部 Nest 场景 | 建档走 enter 的 `Sync_EnterInit`；初始卡组与资产由 `OnCardEnterFirst` 写，战斗密钥用 `crypto/rand` 生成 |
| `TestCardRPGRealCrashRecovery` | 屏障记下模块状态（bag 钻石 / 尘、wallet、stamina 存值）与抽卡回执。重启后卡池热更涨价到 99，重放 `draw-1` 等于屏障里的回执，金币不变。领奖后金币 +8、尘 +1，gacha 回执仍是 1 条；未投影的 WAL 记录仍是 7 条 |

### 4. 按值捕获配置

`OpenCatalog` 先用 `generated.RegisterGeneratedConfigData` 登记工程生成的表（道具、卡池、掉落、任务），再用 `configdata.MustRegisterObject` 登记 `card_rules`（`cards.json`），从同一个目录装载。两者必须在同一个 Store 里：configdata 的装载会发布成进程的缺省配置，卡牌规则另开一个 Store 装载，会把 gacha、bag、task 读的表换掉。

`Validate` 失败时，整次加载或重载被拒，旧快照继续服务，见[配置与数据表](guide/07-config.md)的“发布是整体的”一节。

入口捕获 `catalog.Current()`，再用 `CaptureRules` 得到 `Rules` 值交给 Sender。`Rules` 里的切片都是定长数组，按值复制，所以一次操作只看到一代配置。开局时整份 `Rules` 和 hash 写进 Run，之后的出手、超时、领奖都用开局那一代。热更只影响新操作。

框架另有请求级的一致性：异步消息在准入时捕获当前运行期配置，同步调用继承请求的代际，见[配置与数据表](guide/07-config.md)的“一次请求只看到一个版本”一节。本夹具不依赖它，而是显式传值，并把 hash 记进回执，以后可以核对“这次扣款按的是哪一代价格”。公网请求**不携带** `Rules`。

### 5. 抽卡与养成的幂等身份

#### 抽卡

`Sync_CardDraw(player, key, count)` 的 handler 先调 gacha 的 `Gacha().Draw(key, 卡池 2, count)`。gacha 在这一步扣金币、按卡池权重与保底抽样、发英雄道具、写 gacha 回执。handler 接着在同一笔事务里把英雄道具从背包取出，换成卡牌实例（`Profile.Collect`）。重复卡转成该卡的碎片，并经 bag 发 1 尘。任何一步被拒，整笔回滚。

相同 `key`、相同张数，在 gacha 的回执窗口内返回原回执（`Replayed`）。这时什么都不写，卡牌这边也不再转换，即使卡池之后涨价或下架。换了张数答 `gacha_key_conflict`。

gacha 的随机用服务器的 `math/rand/v2`。**失败的尝试没有持久结果，重试会重新抽样；成功的结果由回执固定。**

回执只留最近 64 次。窗口外的旧键会被当成新请求，再扣一次钱，所以客户端不要重放旧键。卡池参数（价格、`pity_after`、保底道具、权重）在 gacha 的两张表里，不在卡牌的 `Rules` 里。

战斗随机仍由 Player 的私有密钥按“领域:序号:槽位”派生（`BattleSeed`）。密钥由建档的 `EnterFirst` 监听用 `crypto/rand` 生成，不进视图，也不打日志。

#### 养成

`Sync_CardManage` 用一个永久的顺序账本承载升级、升星、装备、编队和扫荡。`Profile.Manage` 只判卡牌自己的条件、改卡牌状态，并算出要动的模块资产（`Effects{Gold, Dust, Energy}`）。handler 再去调 stamina、wallet、bag。资产不够时，模块答 `stamina_short`、`wallet_short` 或 `bag_short`，整笔回滚。任务操作由 task 模块负责，见第 7 节。

旧序号只能原样重放，效果为零；换了内容会被拒。要重试，就重发同一序号和同一内容，不要为了“再试一次”分配新序号。

养成账本是 Player 上的持久业务事实，和扣款在同一事务，所以长期有效。它不是服务的短期去重环。账本至多 64 条，满了就拒绝新写，不淘汰旧回执，因为淘汰会让旧请求被当成新请求重复扣款。正式服需要归档或分片方案，不能靠清回执或换身份绕过。

### 6. 开局、回合与持久回合定时器

#### 开局

`MultiSync_CardStart(player, run, seq, stage, rules, now)` 同时锁 Player 和 Run，在一个事务里完成这些事：

- 检查关卡已解锁，并且同一个 Player 至多有一局未领奖。
- 经 stamina 扣体力（`Stamina().Spend`），惰性恢复由模块结算。
- 用生成的属性算出三张卡的初始战斗属性，建战斗。
- 登记第一回合的期限。

Player 上记下“开局序号 → Run ID → 关卡 → 配置 hash”。同一序号重放，直接返回原 Run ID。

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as CardRun DAO
    participant T as 实体定时器
    C->>N: Run ID + Player ID + 序号 / 动作
    N->>R: 校验归属、当前行动者、资源、目标与期限
    N->>R: 确定性推进，记命令、服务器时间和状态
    N->>T: 删除旧节点，登记下一回合期限
    N->>N: WAL 提交（async）
    N-->>C: 提交后的 BattleView
    T->>N: 到期投递 Tick（当前节点 ID / 序号）
    N->>R: 托管行动一回合，登记下一回合
```

#### 回合

行动顺序按速度降序，同速按座位。客户端的动作只对本方当前角色有效。敌方回合由服务器内部入口 `Sync_CardEnemy` 推进，超时由定时器推进，二者都不暴露给客户端。

回合序号从 1 开始单调递增。相同序号、相同命令的重放不再消耗法力、不再掷随机、不重排期限。服务器时间不属于命令身份，所以晚到的重试仍能取回已执行的结果。

#### 回合定时器

只有实际推进时才替换回合定时器。`saveCardBattle` 先 `RemoveTimer` 删旧节点，再 `NewTimerAt` 登记新期限，把节点 ID 记进 `TurnTimer`。回调会核对节点 ID、下一命令序号和原期限，旧的计时事件推进不了新回合。

**框架不追帧**：实体不在内存期间到期的节点，加载后只触发一次，见[时间与定时器](guide/10-time.md)的“按实体的持久定时器”一节。本例据此托管一回合，再从实际触发时间排下一回合。离线一小时后加载，也不会在一次加载里补完所有回合。驱动不会唤醒不在内存的实体，离线的战斗要等下次加载才处理。

#### 伤害与技能

普通攻击和爆发复用 `combat.ResolveDamage`；法力、治疗、毒伤和目标限制留在业务里。这里**没有**用 Skill Runtime：它不在 Nest DAO 的回滚域内，handler 失败时不会回退它的冷却和施法账本，见[技能与战斗](guide/08-skill.md)的“事务与战斗边界”一节。回合状态全部在 DAO 里，所以能随事务回滚和恢复。

### 7. 领奖、重连视图与存储格式

#### 领奖

`MultiSync_CardClaim(player, run)` 回查权威终态。客户端不能传胜者、星级或奖励。

胜利时，经 wallet 发普通奖励（首次通关额外发首通奖励），经 bag 发 1 尘，向 task 上报一次 `card.won`，并更新最佳星级。首胜任务由客户端用 `TaskClaim` 领取，永久任务终身只能领一次。撤退或失败只收口，不发奖。

“领过没有”记在 Run 和开局账本里的 `Claimed` 上，所以金币用不留回执的 `Wallet().Add`。资产、任务进度、准入记录，和 Run 的 `Claimed`、清掉 `ActiveRun` 一起提交。并发重试和冷加载后的重试都只得一份奖励。这是同一原服内的多实体原子提交，不是跨 sid 的多人原子奖励。

#### 重连视图

重连时调用锁内的 `Sync_CardProfile` / `Sync_CardBattle` 取当前视图。

- `ProfileView` 的金币、钻石、尘、体力取自模块状态。体力是这条消息业务时间那一刻的值。视图裁掉私有密钥和内部账本；模块状态本身经 self_sync 下发给本人。
- `BattleView` 裁掉初始种子、内部随机状态、整份配置和操作日志。

不要给 `State` 加 Sync 标记，也不要直接下发整个实体。需要推送时，按[玩家接入](PLAYER-ACCESS.md)里“玩家看自己的状态（self_sync）”一节写业务视图。

#### 存储格式

存储格式分两层：

- **DAO 持久键**：`State` / `TurnTimer` 的 `store` 键就是 Mongo 里的键。以后改 Go 字段名，要保留原 `store` 键。改了 `store` 键或删了字段，库里的旧键不再加载，下一次整文档写回时就丢了，而 `roost generate` 和加载时只打 WARN。要改就先离线迁移，见 [schema 变更手册](SCHEMA-MIGRATION.md)的“现行规则”一节。
- **业务 JSON**：`State` 里的 `Schema=1` 是业务格式版本。加载时拒绝未知字段、未知版本，以及和日志对不上的战斗快照。改业务格式同样要离线迁移并配套代码。只改 DAO 字段的 `_schema`，不会迁移 JSON 内容。

### 8. 扩展到更多卡牌 RPG 玩法

| 方向 | 从哪个源码 / 文档学 | 框架接法 | 业务仍需定义 |
| --- | --- | --- | --- |
| 充值与钻石到账 | [purchase 模块](../../modules/purchase/README.md)、[platform](../../service/platform/) | 待发序号与 Player 奖励同事务，终态后清理 | 产品、支付签名、退款与审计 |
| 邮件与补偿 | [MailboxClaim](../../modules/mailbox/files/game/controllers/mailbox.go.tmpl)、[MailboxClaimReward](../../modules/mailbox/files/game/handler/mailbox_claim_reward.go.tmpl)（mailbox 业务模块） | 服务预留、玩家侧幂等奖励、服务提交多阶段 | 邮件有效期与补发规则 |
| 活动与排行 | [活动接线](../../demo/internal/service/game/activity.go.tmpl)、[服务篇](guide/09-services.md) | 活动贡献只在首次真实付款时提交；排行写累计快照、只增不减 | 活动窗口、奖励档位；尽力贡献失败后不会自动补报 |
| 跨服协作 | [Saga](guide/06-saga.md)、[gift_item saga](../../modules/gift/README.md) | 原生步骤 / effect，失败补偿，结果未知按身份查询 | 原生步骤单进程容量有限（见 Saga 指南的“接入与运维”一节），量大按 sid 分片 |
| 技能与 Buff | [技能 / 战斗](guide/08-skill.md) | 完整 Skill Host 按其独立的事务 / 持久化契约接入 | 技能、Buff、英雄内容与平衡 |
| 推送与客户端 | [Sync](guide/04-sync.md)、[玩家接入](PLAYER-ACCESS.md) | 业务视图经 self_sync 推送 | 客户端协议与表现 |

本夹具没有实现表里的这些路线。

### 9. 常见接入问题

- 锁目标没被识别。不写 `target` / `targets` 时，Nest 生成器把类型名含 `Entity` 的参数推断为锁目标（`codegen/internal/nest/parse.go` 的 `isEntityCategory`）。一个都没找到时，generate 报 `//roost:nest found no entity parameter` 并点名 handler。写法二选一：参数类型名含 `Entity`（本夹具用 `view.PlayerEntity` / `ICardRunEntity`），或者写 `targets=player,card_run`。详见 [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。
- 定时器回调只改本实体。回调里只经组件 API 操作本 Run 的期限，不另建调度器，也不直接改节点 map。需要 Player 一起变化的事，交给多实体 handler，见 [SLG 手册](SLG-INTEGRATION.md)的“定时器回调能做什么”一节。
- handler 里不发同步 Nest 请求。已知的参与者一次性传给多实体 Sender。handler 内发同步请求会被框架拒绝，返回 `ErrSyncInHandler`。

### 10. 练习

试着加“限定卡池保底继承到下一期”或“扫荡券代替体力”。

先写清楚拥有者、幂等身份（属于哪个序号域）、事务参与者、配置代际和恢复语义，再选用 Nest、定时器或 Saga。不要另造一套和框架平行的持久或并发状态机。

## 第二部分：验收

### 11. 运行业务纵切测试

```bash
bash scripts/test-card-rpg-generated.sh
```

脚本按 3.1 的步骤生成一个工程，用 replace 指回当前仓库，然后依次做这些事：

1. 跑 3.4 列出的 17 个顶层场景，带 `-race`，其中 1 个是业务 Robot。17 个必须全部实际通过，有一个 skip 也算失败。
2. 对工程执行 `go build`、`go vet`、`roost id check` 和 `roost generate --check`。
3. 对已装的每个模块跑 `module verify`。每个模块的通过数必须等于它 `module.yaml` 里的 `verify.pass`，并且没有 skip。
4. 把真实依赖用例复制进工程，只用 `go vet` 编译，不运行。这样生成器签名一变，这些用例就会编译失败。

成功后临时工程会被删除。失败时保留，设置 `ROOST_CARD_RPG_KEEP=1` 也会保留。

`scripts/pretag.sh` 每次发版都会跑缺省模式。根包的 `TestGeneratedScriptsAreInPretag` 检查脚本没有从 pretag 里漏掉。真实依赖模式（第 12 节）没有挂在 `dataengine-env.sh test` 上。改了 `game` 模板、`add dao`、`add entity`、`add timer`、`add attribute`、多实体 Sender 或 Nest 生成时，手动跑一次。

业务 Robot 用例是 `TestCardRPGRobotBusiness`，由 3.1 的 Robot 一步用 `scripts/testdata/robot-common/install.py` 装进工程。它走真实 TCP / PB，经正式的 Sender 和 Nest 到 DAO，断言业务闭环、结算重试、TCP 重连和拒绝路径。安装时还会生成 `cmd/robot` 和 `loadtest/README.md`。用例里的鉴权和持久化是替身，代替不了上线验收。各类玩法的 Robot 通过情况和网络验收的边界见 [Robot](ROBOT.md) 的玩法验收一节。

这组测试覆盖：

- 公共 CLI 生成的 Player / CardRun DAO、实体定时器、属性代码、多实体 Sender 和 Nest，在 16 个业务组合下的事务、undo 回滚、锁顺序、业务幂等和期限核对。
- 卡牌 handler 与 enter、wallet、bag、stamina、gacha、task 六个模块的组件在同一笔事务里提交和回滚。
- 配置原子发布和按值冻结。
- 视图字段裁剪。

夹具里的数值只是样例。

### 12. 真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备一个独立的 Mongo 副本集，把地址设到 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享业务库。用共享隔离环境时，遵守那里的持锁和命名规则。然后运行：

```bash
ROOST_CARD_RPG_REAL=1 bash scripts/test-card-rpg-generated.sh
```

脚本跑完第 11 节的内容后，再追加 `TestCardRPGRealCrashRecovery`。它登记在根包的 `integration_coverage_test.go` 里，每次运行用一个唯一的 DAO 库和 WAL 目录。用例分四步：

1. 子进程经文件 WAL 提交一串业务命令：建档（enter 的 `EnterInit`）、十连（gacha）、升级、开局和第一回合。业务命令缺省是 async。后台投影是关着的。用例断言 WAL 里有未投影的记录，然后父进程 SIGKILL 这个子进程。未投影记录里，Player 和 Run 的新建各有一条：在 Nest 之外用 `Create` 新建持久实体时，会各补一条 strict 隔离事务。其余是业务命令。用例只断言记录数非零。
2. 父进程用同一份 WAL 和 Mongo 冷加载 Player 和 Run，核对模块资产（金币、钻石、尘、体力存值）、战斗摘要和定时器 ID。接着热更卡池让它涨价，再用新一代卡牌配置重放旧的抽卡和升级。抽卡结果等于屏障记下的回执，结果和扣费都不变。
3. 业务时间推进一小时。用例先断言冷加载已经把存量回合的期限报告给驱动索引（`DueOf`），然后启动驱动自己的投递循环 `Driver.Start`，和进程装配用的是同一个入口。用例不调用 `DeliverDue`，也不手发 Tick。循环补触发一次，托管一个回合。下一回合从实际触发时间起算，新期限再次进入索引。投递计数恰好是 1，没有重投。再把业务时间推进到这个新期限，循环按时投递下一回合，从期限时刻起算，计数变成 2。之后用开局那一代配置打完、获胜，领奖三次只得一份。
4. 正常关闭后，第三个进程再冷加载一次，核对领奖终态、资产和没有待执行的定时器，然后重试领奖和抽卡，结果不变。

补触发靠的是投递循环：去掉第 3 步的 `Start`，用例会在补触发处超时失败（`driver loop did not run turn 2`）。

成功后删除本次的库。失败时保留生成工程、WAL 和库名，方便诊断。

这个用例覆盖：

- 已回复的提交在进程被 SIGKILL 后，可以从未投影的 WAL 恢复。业务命令是 async，写进 WAL 文件就回复。
- 恢复后的定时器节点由驱动的投递循环在加载后自动补触发一次，框架不追帧。下一个期限由循环按时投递。
- 跨进程重试不会重复扣费或发奖。

## 限制

卡池、数值和经济没有默认实现，这本身不算框架缺陷。如果合法调用接口时出现丢期限、重复扣费或发奖、状态越权，或者生成物编译失败，就要在公共实现里修。

### 持久化与恢复

- 缺省的 `async` 提交在整机掉电或内核崩溃时，可能丢掉最后一个组提交间隔（缺省 10ms）里已回复的修改；回复时 Mongo 也未必已投影。
- 实体不在内存期间到期的回合定时器，加载后只触发一次，驱动也不会唤醒离线实体；离线战斗要等下次加载才推进一回合。
- 改 DAO 的 `store` 键或删字段后，旧键不再加载，下次整文档写回时丢失，generate 和加载只打 WARN；要改先离线迁移。
- 领奖是同一原服内的多实体原子提交，不能用来做跨 sid 的多人原子奖励。

### 抽卡与账本

- gacha 回执只留最近 64 次，窗口外的旧键会当新请求再扣一次钱；客户端不要重放旧键。
- gacha 的随机不可验证，失败的抽卡重试会重新抽样，只有成功的结果由回执固定。
- 养成账本和开局账本各至多 64 条，满了拒绝新写；正式服要自己做归档或分片，不能靠清回执或换身份绕过。

### 存储规模

当前存储是教学规模：

| 项 | 上限 |
| --- | --- |
| 每局动作 | 120 次 |
| 养成账本 | 64 条 |
| 开局账本 | 64 条 |
| gacha 回执窗口 | 64 次 |

- 每局的动作日志整段存在 CardRun 的 DAO 里，和状态一起整体提交、加载时重算；正式长局要改成分段日志加检查点。
- 卡牌 RPG 样例没有做容量和长稳测试，也没有吞吐或延迟承诺；上线前用 Robot 压测自己的负载。

### 样例没有实现的内容

下面这些都要由游戏自己补：

- 一个模板一张卡之外的正式卡牌实例，以及多套装备和分解政策。
- 卡池和概率的发布。
- 经济。
- 英雄和技能内容。
- 完整的 Skill Host。本例只用纯函数 `combat.ResolveDamage`，Skill Runtime 不在 DAO 的回滚范围里。
- 充值、邮件、活动、排行与卡牌的接线。
- PvP 和跨服。
- 客户端协议和公网认证。夹具对 `ProfileView` / `BattleView` 只测了字段裁剪和 handler 的归属校验，没有和公网 TCP 协议或客户端引擎联调。
- Run ID 的分配。夹具在测试里直接建 Run 实体，没有演示 id-gen 接线；正式工程要用 id-gen 发新号，不能复用删过档或存了没加载的 ID。

### 测试覆盖

- 卡牌 RPG 纵切的缺省模式用替身提交器，不含文件 WAL fsync 和 Mongo；要验证真实持久化，用 `ROOST_CARD_RPG_REAL=1` 跑第 12 节。
- 缺省模式下定时器由用例手动投递生成的 Tick Sender，实体一直在内存里，没有经过加载后的补触发；补触发只在第 12 节的真实模式里覆盖。
- 卡牌 RPG 纵切是单进程，不连 Redis / NATS，鉴权是合成身份；多进程、跨机和公网认证要在上线前自己验收。
- 开局账本满 64 条由代码强制，但测试没有把它填满；业务要依赖这个上限时，自己补满载用例。
- 崩溃恢复用例只覆盖已回复的提交；提交在途或结果未知时崩溃、磁盘断电、WAL 损坏或丢盘都没有覆盖，上线前要按自己的存储方案验收。
- 崩溃恢复用例冻结了业务时钟，由循环按 `MaxWait` 重读；投递循环在系统时钟下的长时间计时、准入失败重试和 Redeliver 由 entitytimer 包自己的测试覆盖，不在这个用例里。
