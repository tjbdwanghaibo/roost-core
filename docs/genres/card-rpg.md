# 卡牌 RPG 实战指南

卡牌 RPG（角色收集养成 + 编队回合制 PvE）后端的核心需求是：高度可复用的商业化外围系统（建档、货币、背包、体力、抽卡保底、任务）、一次配置热更不破坏进行中战斗的快照冻结，以及服务器权威回合战斗与离线安全托管。本指南说明如何组合 Roost 现成业务模块与独立战斗实体落地整套链路。

快速生成并保留一套可编译的卡牌 RPG 示例工程：

```bash
ROOST_CARD_RPG_KEEP=1 bash scripts/test-card-rpg-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果玩法需要实时帧同步竞技，请看 [MOBA 实战指南](moba.md)。

## 1. 架构与领域建模

卡牌 RPG 采用**服务器权威回合制**：`Player` 持有跨局的资产、卡库、编队与账本；每场 PvE 战斗拆为同一原服上的独立 `CardRun` 实体（锁档低于 `Player`），开局时把养成属性与当期配置冻结进 `CardRun`，战斗期间局外再升级/换装不影响进行中的对局。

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

### 抽卡、养成与开局调用链路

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

// 回合推进与多实体领奖：公网入口仅收本方动作，敌方回合由内部入口推进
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

### 回合推进与托管流程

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

- **伤害结算为何不接 Skill Runtime**：普攻与爆发直接复用纯函数 [`combat.ResolveDamage`](../../gameplay/skill/combat/damage.go)（定点护甲/暴击/护盾/血量管线），其余回合状态全部留在 `CardRun` DAO 内，从而天然纳入 Nest undo 回滚域。`gameplay/skill` 的 Runtime 状态不在 DAO 回滚范围内，handler 失败不会自动回退其冷却与账本（详见 [战斗与空间](../gameplay/combat-and-space.md)）。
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

## 5. 运行端到端示例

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
