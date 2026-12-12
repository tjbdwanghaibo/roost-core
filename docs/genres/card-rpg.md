# 卡牌 RPG 实战指南

本篇讲角色收集型卡牌 RPG：**收集养成 → 编队 → 闯关 → 奖励回流养成**。战斗分两种：全自动闯关把决策放在战前，开局后由服务器演算整场，客户端播战报；逐回合手动则把决策留在战中，服务器只裁决已经选定的动作。两种都由服务器认定胜负，都不靠客户端播完动画来发奖。

现有可运行示例是**单人三卡编队，对战每波三名敌方单位**，不是多人联机。示例保留逐回合下令和单步托管，并提供整局自动推进、终态战报读取及[公开战报参考回放台](../../examples/genrecheck/README.md)。生成并保留示例工程：

```bash
ROOST_CARD_RPG_KEEP=1 bash scripts/test-card-rpg-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果玩法需要实时帧同步竞技，请看 [MOBA 实战指南](moba.md)。

## 1. 架构与领域建模

### 共用主线：哪些变化留在玩家档，哪些只属于这一局？

| 环节 | Core 与示例的实现 | 业务要定的规则 |
| --- | --- | --- |
| 收集与养成 | [`gacha`](../../modules/gacha/README.md)处理抽取、保底和回执，配合 `wallet`、`bag` 扣费与发道具；示例的 [`Profile.Collect` / `Manage`](../../scripts/testdata/card-rpg/profile.go.txt)处理入卡库、重复转碎片、升级和编队。 | 抽中某个模板，不等于一定新增一张实例。示例一模板一卡；允许两张同名卡分开养成时，升级、装备与上阵要指向具体实例。 |
| 编队与入场 | [`CardStart`](../../scripts/testdata/card-rpg/handlers.go.txt)在同一事务核对关卡、扣体力、保存 `RunID`，把三张卡的开战属性和当期 `Rules` 固定在 `CardRun`。同一次开局重试返回原局，不再扣体力。 | 局外换装、升星或配置热更不改这局。若两种模式共存，在首次入场时也固定模式；不能靠重新提交开局请求从不利的手动局换成自动战果。 |
| 战后回流 | `CardClaim` 核对所有者和已记录终态，把战绩、星级、首通、资产和领奖标记一起提交；胜利才发放相应奖励。 | 客户端报“胜利”、跳过动画或回看，都不能改变收益。扫荡是凭既有通关记录直接结算的局外操作，不等于把一场自动战斗播快。 |

### 技能系统：手动和自动只换选招者，不换结算规则

用一个选择看边界：轮到治疗者，玩家可以治疗队友，也可以冒险打敌人；自动模式则由 AI 选招。无论谁选，**同一开战状态、同一技能、同一目标、同一随机状态，应产生同样的消耗、效果和行动顺序**。不要给 AI 另写一套简化伤害公式。

| 环节 | Roost Core 可以怎么接 | 卡牌业务要决定什么 |
| --- | --- | --- |
| 技能从哪里来 | 若需要配置化主动技、被动技，可用 `roost module add skillbook`。[技能目录](../../modules/skillbook/README.md)在启动时将内嵌 JSON 编译成只读 `Program`；[`LookupProgram` / `Resolver`](../../modules/skillbook/files/game/modules/skillbook/skillbook.go.tmpl)用于查找、恢复。 | 目录里有技能不等于每张卡都能用。由卡牌模板、实例等级、突破等确定可用技能和数值，开局冻结装配与规则版本。`skillbook` 不是玩家的已学技能表，也不会因数值表热更而替换已编译程序。 |
| 这一手是否合法 | 现有 [`Battle.automatic` 与 `step`](../../scripts/testdata/card-rpg/battle.go.txt)已让手动、AI 与托管共用校验：治疗须选存活友方且法力足够，爆发须选存活敌方。扩展配置化方案时，由 `CardRun` 提供宿主（Host，即唯一能修改本局状态的接口），调用 [`Runtime.Activate`](../../gameplay/skill/runtime.go)执行主动技。 | 校验当前行动者、技能是否装配、目标、资源和行动序号；相同指令重试不能再扣法力。技能按“角色行动”或“整轮结束”减少冷却，要明确，不要用客户端动画用时推进。 |
| 效果与连锁怎样排序 | 普攻与爆发可直接复用 [`ResolveDamage`](../../gameplay/skill/combat/damage.go)。配置化方案可用[被动触发](../../gameplay/skill/runtime_proc.go)和[状态/叠层机制](../skill/skill-casting-and-combat.md)，由宿主记录实际目标、护盾吸收、血量变化和死亡。 | 例如示例先结算行动者身上的毒，若因此倒下，这一手就不再执行。增加受击反击或击杀追击时，须定义触发先后、目标已死如何处理以及连锁上限。全自动战报和手动单步回应都从**已提交的同一份结果**生成，不让客户端重算。 |

**接入与验收边界。** 当前 `CardRun` 把普攻、爆发、治疗、防护等规则直接写在回合代码里，没有安装完整 Skill Runtime。如果改用 Runtime，需将[运行时检查点](../../gameplay/skill/runtime_checkpoint.go)、本局单位状态与行动回执一起保存和回滚，恢复时使用相同玩法摘要的技能程序。建议用同一个冻结局面分别让玩家和 AI 选择同一治疗，对比目标、法力、血量和事件顺序；再验证旧命令重放不重复治疗、中毒先致死时不触发本次技能。示例已有的护盾、法力、中毒和治疗用例见[卡牌业务回归](../../scripts/testdata/card-rpg/gameplay_test.go.txt)。

### 路线 A：战前编队，全自动闯关（可运行基线）

玩家点“挑战”后不再选技能或目标。服务器从同一份冻结阵容、规则和本局种子出发，由双方 AI 选行动，推进到胜、负或规定的终止条件。示例 [`AutoFinish`](../../scripts/testdata/card-rpg/battle.go.txt) 在已有 `CardRun` 上调用相同的选招与回合结算代码，直到终态或动作上限。刚开局调用就是整场自动；从中途调用则只接管剩余回合，不洗掉先前动作。若正式玩法不允许中途切换模式，应在开局记录并校验模式。

同一次演算产出**终态和可播战报**。例如治疗者出手时，记录实际目标、治疗量与结算后血量，客户端不再根据“谁血最少”重新选人。战报可按波次或回合分段交付：开场阵容、已确认的技能与效果事件、末尾战果。快进、跳过和重连只改变播放位置；若运行尚未结束，就查询同一局的进度，不另开一局。示例的 `auto` 是一次指令、只替当前角色选一招；`TurnLog` 保存命令和时刻，不是这样的客户端战报。整场自动使用单独的 [`CardAutoFinish` / `CardReport`](../../scripts/testdata/card-rpg/handlers.go.txt)：限定本局主人、结算后只读重试；领奖仍走 `CardClaim`。战报来自同一演算中的实际目标和状态变化，不交出 RNG 或私有账本。[复验入口](../../examples/genrecheck/README.md)用真实报告通过 HTTP 分页恢复，核对每一步及终态；未接正式引擎动画或线上观战。

### 路线 B：逐回合手动，服务器裁决到下一个决策点（已有示例）

玩家可能选择“治疗低血队友”，也可能选择“爆发抢先击败敌人”，这会改变后续行动。因此不能在开战时先算好整场再等玩家点按钮。客户端从 `BattleView` 读当前行动者、法力、血量、`NextSeq` 和期限，只上送本轮动作和目标。[`CardTurn` / `CardEnemy`](../../scripts/testdata/card-rpg/handlers.go.txt)区分本人指令和服务端敌方行动；服务器按阵营、存活、消耗、序号与期限裁决。客户端可以播放**已经确认**的这一步，下一次可选什么以新视图为准。

断线后读回同一 `RunID` 的权威视图。上一手回包丢失时，同序号同内容重试不会再施法或重置期限；同序号换目标应被拒绝。若已由[回合定时器](../../scripts/testdata/card-rpg/timer_handlers.go.txt)托管，就展示托管后的状态，而不是让玩家补选过期回合。实体离线后冷加载只补当前到期的一步，这和路线 A 主动算到终局不同。

**验收不要混用：** 两条路线都应验证同一次入场只扣一次体力、开战后升级不改变本局、重复领奖不增发。全自动另验断线或跳过播放后，取回的仍是同一战报和终态；手动另验治疗与攻击能走出不同结果、超时与玩家指令竞争同一行动时只能生效一个。可从[现有业务回归](../../scripts/testdata/card-rpg/gameplay_test.go.txt)查看快照隔离、动作重试、超时及领奖的覆盖；这些不是整场战报播放验收。

### 现有示例：单人逐回合 `CardRun`

`Player` 持有跨局资产、卡库和编队；独立的 `CardRun` 在同一原服推进这场战斗。下图为现有示例的装配，全自动路线不需要等待玩家逐回合的操作期限。

```mermaid
flowchart LR
    C[客户端请求] --> CFG[捕获配置快照 Rules\n单一 configdata.Store]
    CFG --> S[生成 Sender]
    S --> N[Nest 按锁档排序加锁]
    N --> P[Player Entity\nenter / wallet / bag / stamina / gacha / task\n+ 卡牌 State]
    N --> R[CardRun Entity / World 锁档\n冻结配置与属性 / 回合状态 / 动作日志]
    R --> T[CardRun 实体定时器\n回合超时托管]
    N --> W[WAL 提交 async → Mongo 投影]
    W --> V[业务只读投影\nProfileView / BattleView]
    V --> C
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 建档与初始资源 | `enter` 模块 + `event.EnterFirst` 监听 | 首次进入游戏发放初始卡组与货币，由 `Initialized` 保证只发一次 |
| 金币、次要货币、体力 | `wallet` + `bag`（道具表行）+ `stamina` | 养成扣费、领奖、开局/扫荡扣体力在同一事务内提交与回滚 |
| 抽卡、保底、请求防重 | `gacha` 模块（联动 `wallet`、`bag`） | `Gacha().Draw` 扣金币发英雄道具，同一事务转卡牌实例与碎片 |
| 首胜等常驻任务 | `task` 模块 | 领奖时上报 `card.won`，客户端通过 `TaskClaim` 领任务奖励 |
| 卡库、碎片、编队、养成与开局账本 | `PlayerDao.State`（`dao:"nosync"`） | 原始 JSON 含私有战斗密钥与内部账本，绝不直接同步给客户端 |
| 单局战斗状态与日志 | 独立 `CardRun` Entity（`EntityCategoryWorld`） | 含冻结的 `Rules`、配置 hash、初始编队属性、确定性种子与动作日志 |
| 战斗属性与派生战力 | `roost add attribute HeroStats` | 自动生成访问器、脏位、派生 `Power` 与独立快照，开局时一次性计算 |
| 回合超时托管 | `CardRun` 实体定时器（`roost add timer`） | 节点 ID 记在 `CardRun.TurnTimer`，回调核对节点 ID、序号与原期限 |

## 2. 模块复用与核心实现

标准起盘命令直接装入 6 个现成外围模块，只手写卡牌养成、编队与回合战斗核心：

```bash
roost project new card-rpg-practice -module example.com/card-rpg-practice -template game
roost module add enter wallet bag stamina gacha task
roost add entity CardRun -category world && roost add dao CardRun --entity CardRun
roost add timer --entity CardRun
roost add attribute HeroStats
```

关键工程配置：
- `db/def/player.go` 末尾追加 ``State string `store:"state" dao:"nosync"` `` 存卡牌存档；`db/def/card_run.go` 追加 `State` 与 ``TurnTimer int64 `store:"turn_timer" dao:"nosync"` ``。
- `CardRun` 建的时候用 `-category world` 放进 `entity.EntityCategoryWorld`，使开局与领奖的多实体事务始终先锁 `CardRun` 再锁 `Player`。分类写进 EntityID，登记后不能改，所以在 `roost add entity` 时定。
- 在 `configs/table/` 的模块表后追加业务数据行：`item.csv` 追加钻石（2001）、尘（2002）与英雄道具（2101～2106），`gacha_pool.csv` / `gacha_drop.csv` 配置卡池与保底，`task.csv` 配置首胜永久任务（101，`card.won`）。
- **锁目标接口命名**：Nest 生成器根据参数类型名包含 `Entity` 自动推断锁目标；卡牌 handler 使用生成的 `view.PlayerEntity` 与自定义的 `ICardRunEntity`（若不按此命名需显式写 `targets=...`，否则 `roost generate` 会报 `found no entity parameter`）。

```go
//roost:nest rollback=undo
func handlerCardDraw(player view.PlayerEntity, key string, count int) (cardrpg.DrawReceipt, error)

//roost:nest rollback=undo
func handlerCardStart(player view.PlayerEntity, run ICardRunEntity, seq uint64, stage int, rules cardrpg.Rules, nowUnixMilli int64) (int64, error)

//roost:nest rollback=undo
func handlerCardClaim(player view.PlayerEntity, run ICardRunEntity, nowUnixMilli int64) (cardrpg.ProfileView, error)
```

### 共用的抽卡与开局，以及示例中的逐回合调用

`nowUnixMilli` 由生成代码从 `fctx.NowMilli()` 自动注入，调用方无需传业务时间；配置规则由服务端捕获快照按值传入，绝不取自公网请求：

```go
// 已鉴权入口：十连抽 → 升级卡牌 → 多实体事务开局
func drawTrainAndStart(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID, candidateRunID int64, drawKey string, manageSeq, runSeq uint64) (int64, error) {
	rules, err := cardrpg.CaptureRules(catalog.Current()) // 一次操作只捕获一代配置
	if err != nil {
		return 0, err
	}
	s := syncsender.NewCardRpgSender(client)
	if _, err := s.Sync_CardDraw(ctx, playerEntityID, drawKey, 10); err != nil {
		return 0, err
	}
	level := cardrpg.Manage{Seq: manageSeq, Kind: "level", CardID: 1, Target: 2}
	if _, err := s.Sync_CardManage(ctx, playerEntityID, level, rules); err != nil {
		return 0, err
	}
	// 首次与同一 runSeq 重放均返回原 Run ID；此后出手、查视图、领奖一律用此返回值
	return s.MultiSync_CardStart(ctx, playerEntityID, candidateRunID, runSeq, 1, rules)
}

// 示例逐手提交：这里每次选择 auto，只托管当前一手，不是整场预演或客户端战报协议。
// 公网入口仅收本方动作，敌方回合由内部入口推进，终态再走多实体领奖。
func playAndClaim(ctx context.Context, client nest.Client, playerEntityID, runID int64) (cardrpg.ProfileView, error) {
	s := syncsender.NewCardRpgSender(client)
	view, err := s.Sync_CardBattle(ctx, runID, playerEntityID)
	for err == nil && view.Status == "running" {
		if view.Actor < 3 {
			cmd := cardrpg.TurnCommand{Seq: view.NextSeq, ActorID: playerEntityID, Kind: "auto"}
			view, err = s.Sync_CardTurn(ctx, runID, playerEntityID, cmd)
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

### 核心示例源码导航

| 顺序 | 源码位置 | 关注重点 |
| --- | --- | --- |
| 1 | `game/modules/cardrpg/catalog.go`（[源](../../scripts/testdata/card-rpg/catalog.go.txt)） | 单一 Store 注册生成表 + `card_rules`，按值捕获快照 |
| 2 | `game/modules/gameplay/attribute/hero_stats.go`（[源](../../scripts/testdata/card-rpg/attributes.go.txt)） | `roost add attribute` 声明属性与派生战力 `Power` |
| 3 | `game/modules/cardrpg/profile.go` & `battle.go`（[profile](../../scripts/testdata/card-rpg/profile.go.txt) / [battle](../../scripts/testdata/card-rpg/battle.go.txt)） | 卡牌转换、养成账本、确定性回合演算 |
| 4 | `game/entities/player/card_rpg.go`（[源](../../scripts/testdata/card-rpg/enter_first.go.txt)） | `event.EnterFirst` 建档初始化初始卡组与私有战斗密钥 |
| 5 | `game/handler/card_rpg.go` & `timer_handlers.go`（[handlers](../../scripts/testdata/card-rpg/handlers.go.txt) / [timer](../../scripts/testdata/card-rpg/timer_handlers.go.txt)） | `view.PlayerEntity` / `ICardRunEntity` 事务与回合定时器替换 |

### 手动路线的回合推进与超时托管

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as CardRun DAO
    participant T as 实体定时器
    C->>N: Sync_CardTurn(runID, playerID, TurnCommand{Seq, Kind})
    N->>R: 校验归属、当前行动者、法力与单调序号
    N->>R: 调用 combat.ResolveDamage 确定性结算，记日志
    N->>T: RemoveTimer 旧节点 → NewTimerAt 登记下回合期限
    N->>N: WAL 提交（async）
    N-->>C: 返回裁剪后的 BattleView
    T->>N: 到期投递 Tick（核对节点 ID + NextSeq + 原期限）
    N->>R: 自动托管一回合，排下一回合期限
```

- **现有示例如何回滚一次施法**：普攻与爆发在本地战斗数据上调用 [`combat.ResolveDamage`](../../gameplay/skill/combat/damage.go)（定点护甲/暴击/护盾/血量管线），再把本次行动后的状态写回 `CardRun` DAO，纳入 Nest 的事务回滚。`gameplay/skill` 的 Runtime 状态不在 DAO 回滚范围内，handler 失败不会自动回退其冷却与账本（详见 [战斗与空间](../gameplay/combat-and-space.md)）。
- **重连与隐私裁剪**：重连调用只读接口（`durability=memory`）获取 `ProfileView` / `BattleView`，显式裁剪战斗私钥、RNG 状态、完整配置与内部操作账本；不要给 `State` 加同步标记。

## 3. 一致性、容灾与扩展要点

1. **单一 `configdata.Store` 注册规则**：`OpenCatalog` 必须先注册工程生成的模块表（`generated.RegisterGeneratedConfigData`），再把自定义 `card_rules` 注册到**同一个 Store** 中统一加载。`configdata` 装载成功后会发布为进程默认配置，另开独立 Store 会把 `gacha` / `bag` / `task` 依赖的道具表与卡池表顶掉。配置 `Validate` 失败时整次热更被拒绝，已捕获的 `Rules` 快照不受影响。
2. **分清短期回执窗与永久顺序账本**：
   - **抽卡（`gacha`）**：`Gacha().Draw` 使用 `math/rand/v2`，失败尝试不落盘，重试会重新抽样；成功结果由回执固定。其回执窗口仅保留最近 **64 次**，超窗旧键会被当作新请求再次扣费，客户端不得重放过期键。
   - **养成与开局**：在 `Player` 上维护独立的永久单调序号账本，同序号同内容重放零副作用，换内容拒绝。账本满后（示例上限 64 条）拒绝新写而不淘汰旧记录，避免旧请求重复扣费。
3. **领奖原子性与幂等**：`MultiSync_CardClaim` 同时锁定 `Player` 与 `CardRun`，由服务器权威判定终态（客户端不传胜负或星级），在同一事务内完成钱包发奖（`Wallet().Add`）、发尘（`Bag().Add`）、上报 `card.won`（`Task().Report`）、清 `ActiveRun` 与标记 `Claimed`。以 `Claimed` 为永久防重事实，并发与重启重放均只发一次。
4. **离线回合定时器不追帧**：驱动不会唤醒不在内存中的 `CardRun`，实体离线期间到期的回合定时器在冷加载后**仅补触发一次**（托管一回合），随后从实际触发时刻排下一回合。离线一小时不会在加载瞬间连续结算完所有回合。
5. **Run ID 不可复用**：开局的 `candidateRunID` 应由 `id-gen` 分配并通过实体 lifecycle 创建；若因重放返回了既有 Run ID，本次未使用的候选号直接丢弃。直接 `Create` 不读存储，绝不能复用删过档或存盘未加载的 ID。
6. **DAO 持久键与业务 JSON 升级**：`State` / `TurnTimer` 的 `store` 标签对应 Mongo 字段名，重命名 Go 字段时必须保留原 `store` 键；修改 `store` 键或升级 `State` 内部 `Schema` 版本前须做离线数据迁移（详见 [Schema 迁移](../operations/schema-migration.md)）。

## 4. 框架边界（业务需自补项）

- **卡牌实例与养成深度**：示例采用“一模板一卡”，正式服的多实例卡牌、多套装备槽、分解/重置、跨期保底继承与卡池排期需业务自行建模。
- **长局日志与账本治理**：示例每局动作上限 120 次且整段存在 DAO 内，养成/开局账本上限 64 条；正式长局与长周期运营需改成分段日志 + 检查点，并设计账本分片或归档。
- **外围商业化与跨服**：充值发货（参考 [purchase](../../modules/purchase/README.md)）、邮件补偿（参考 [mailbox](../../modules/mailbox/README.md)）、赛季活动与排行、跨服 PvP（参考 [Saga](../core/saga.md)）、以及完整的 Skill Host 需按需接入。
- **公网协议与压测**：正式客户端协议、公网账号认证、`id-gen` 接线及目标负载下的吞吐/延迟压测需在上线前补齐。

## 5. 运行示例（逐回合、自动接管与终态战报）

默认离线模式（无外部依赖，验证配置热更、生成属性、6 大模块联动事务、并发抽卡/开局/领奖、undo 回滚、Robot TCP 闭环及全部模块自检）：

```bash
bash scripts/test-card-rpg-generated.sh
# 成功后保留生成的工程以便阅读
ROOST_CARD_RPG_KEEP=1 bash scripts/test-card-rpg-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证 SIGKILL 后从未投影 WAL 恢复、卡池热更涨价后重放旧抽卡回执不变、冷加载后驱动自动补触发托管回合，以及跨进程领奖防重）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_CARD_RPG_REAL=1 bash scripts/test-card-rpg-generated.sh
```
