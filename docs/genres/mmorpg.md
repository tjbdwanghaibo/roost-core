# MMORPG 实战指南

玩家进野外、组队打怪、进副本，再回到野外打团，服务器要持续回答三个问题：**角色现在在哪个世界？谁能裁决这次行动？结果应该发给谁、记到哪里？** 下文先区分普通分线地图与无缝大世界，再分别讨论战斗、副本和团战。交易、养成和跨服社交是并行的业务线，不代替这五项技术。

快速生成并保留一套可编译的 MMORPG 示例工程：

```bash
ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh
```

登录、通用资产与定时器的基础用法可先参考 [SLG 实战指南](slg.md)；完整的线上参考架构见 [game-demo](../../demo/README.md)。

## 1. 架构与领域建模

### 普通分线地图与无缝大世界：换线不等于跨格

| | 普通分线地图：同一主城的 1 线和 2 线 | 无缝大世界：同一野外地图相邻的两个区域 |
| --- | --- | --- |
| 玩家看到什么 | 同一地图模板有多个独立 `Scene`。两个玩家坐标相同，只要不在同一条线，就不应看见或打到对方。换线是退出一个场景、进入另一个。 | 玩家走过分区边界仍在同一个世界。边界两侧可能互相看见、攻击，不能用切图把另一侧的人清空。 |
| **Core 已实现** | [`scene`](../../modules/scene/README.md) 用相同 `Template`、不同 `Line` 和实例号开图。[`handlerSceneChange`](../../modules/scene/files/game/handler/scene_change.go.tmpl) 在事务内核对原图、准入目标图、更新成员与玩家位置。每图独立视野的 [MMO 切图示例](../../scripts/testdata/mmorpg/scene_runtime.go.txt)另演示已提交切图后的订阅重建，失败时不发布半张新图。 | [`cellworld`](../../gameplay/cellworld/README.md) 把长期 `Player` 留在 Base；角色在当前 Cell 上的 Real 是可写实例，邻格 Ghost 只读。跨格走[写权交接](../../gameplay/cellworld/ownership_node.go)，按授权代际识别旧写者；[交接测试](../../gameplay/cellworld/handoff_test.go)覆盖消息丢失、重复和越界后折返。 |
| **业务要定** | 队伍如何选到同一条线、满线时整队等待还是另开一线、战斗中能否换线、重连回哪条线。不同进程托管不同线时，不能照搬示例里的本地多实体事务。 | 如何划格、热点是否集中在一个格内、交接期间哪些操作要排队或拒绝。用玩家在边界折返、两侧互相施法、写权交接时断线的轨迹验收；分区本身不能消除一群人聚在同一点的负载。 |

两者可以并存，但不要混淆**玩家档的原服、地图实例、场景角色的当前写者**。公会等[跨服服务协作](../core/remote-mirror.md)与[玩家改绑 SID](../../modules/rehome/README.md)又是另外的问题。

### 战斗：服务器确认的是行动，不是客户端报来的伤害

- **Core 已实现。** [MMO 打怪示例 `MMORPGStrike`](../../scripts/testdata/mmorpg/gameplay.go.txt)验证同图、存活、输入序号、冷却，击杀后记录掉落归属并推进任务；它**没有检查射程**。另一条可复用路径是 [`combat` 的双人施法入口](../../modules/combat/files/game/handler/combat_cast.go.tmpl)：两人同意并通过同空间、距离等准入后，技能运行时处理施法、冷却与延迟效果。[模块回归](../../modules/combat/files/game/handler/combat_test.go.tmpl)覆盖相同请求重试不重复扣血、失败回滚和拒绝第三人。无缝地图可另看 [CellWorld 跨格攻击](../../gameplay/cellworld/combat.go)及[带号请求](../../gameplay/cellworld/ATTACK-REQUESTS.md)：取得受理回执不代表伤害已经结算。这几条路径不是一套已接通的完整战斗系统。
- **业务要定。** 哪一刻取位置和属性：读条开始、释放还是命中？例如目标在释放后跑出范围，已发出的技能是否仍命中？近战、飞行技能、持续范围伤害可有不同判定。按玩法补齐阵营、遮挡、打断、怪物仇恨与死亡归属，并让扣血、击杀、掉落分别有可核对的结果。客户端收到了目标的位置，不代表获得攻击权限。

### 技能系统：从按下施法到服务端确认命中

以一个延迟命中技能为例：玩家按下技能、人物开始抬手、目标扣血，是三个不同的时点。客户端可以先播抬手，但不能以“动画碰到了”为准扣血。**技能定义、玩家能否使用、谁有权写入目标血量**也要分开。

| 时点 | Core 的实现入口 | 野外、副本与团战要补的规则 |
| --- | --- | --- |
| 上线与装配 | [`skillbook`](../../modules/skillbook/README.md)把 `game/modules/skills/*.json` 编译成进程内只读目录。`roost module add skillbook` 只加目录；安装双人 [`combat`](../../modules/combat/README.md) 时会一并装入。 | 玩家已学技能、等级、职业限制和技能栏由业务保存。施法时由权威服查询已装配的技能，不接受客户端提交的伤害或技能定义。 |
| 请求与打断 | [施法窗口回归](../../gameplay/skill/cast_window_test.go)区分准备、提交、执行和恢复，并测试提交前取消的退款策略。服务端确认本次施法身份后，用[运行时](../../gameplay/skill/runtime.go)执行，并按[逻辑时钟](../../gameplay/skill/scheduler.go)推进。 | 声明哪些技能可移动施放，移动、眩晕或沉默分别阻止起手还是打断在途施法；以哪个时点扣资源、进冷却。请求重发不能产生第二发，客户端取消动画也不等于服务端已同意取消。 |
| 释放、命中与控制 | 自带的[延迟伤害技能](../../modules/combat/files/game/modules/skills/combat_bolt.json.tmpl)在施法开始取攻击属性，等待 4 个逻辑拍后作用于原目标；双人模块在施法准入时检查距离。这是延迟效果，不是有弹道碰撞的飞行物。[范围选目标回归](../../gameplay/skill/area_test.go)展示形状、过滤、稳定排序和目标数上限。 | 追踪弹、指向技和地面持续区不必用同一套命中规则。定义目标跑远、死亡、换线或跨格时怎么办；群疗只选合法队友，群伤只打合法敌人。命中由目标当前的权威实例确认，不能让两个 Cell 各扣一次。Boss 的打断免疫、驱散与控制叠加也由业务定义。 |
| 提交、恢复与表现 | [`combat` 组件](../../modules/combat/files/game/components/combat/combat.go.tmpl)给出了 Runtime 检查点、Host 和双方 DAO 一起确认的双人接法；[模块测试](../../modules/combat/files/game/handler/combat_test.go.tmpl)覆盖拒绝提交后恢复冷却、切图取消未完成施法及重载继续延迟技能。 | 多人战场不能直接套双人锁域。先定每个目标的写者与同拍顺序，区分给本人、受击者、队友和旁观者的[表现事件](../skill/visual-sync-production-guide.md)。重连恢复剩余读条、冷却和状态，不把历史命中再执行一次。 |

**本篇示例与验收。** `MMORPGStrike` 按“基础伤害 10 + 当前 Buff 加成”扣怪物血量，是简化打怪示例，不是上表的通用技能宿主。扩展前先选一个带读条的技能做贯穿验收：提交前被打断按约定退费；释放后目标移出射程按技能定义处理；中途跨格或断线，命中仍至多一次。再把同一测试扩成多人目标，核对实际受影响者和观看者，不能用双人 `combat` 测试代替团战验收。

### 副本：一张私有地图、一局进度、每人的领奖资格是三件事

- **Core 已实现。** [`dungeon`](../../modules/dungeon/README.md) 是**单人持久副本**：一局有独立实例标识；[副本组件](../../modules/dungeon/files/game/components/dungeonrun/dungeonrun.go.tmpl)只接可信战斗事实，校验实例、代际和来源序号，按关卡规则从清怪推进到 Boss；[领奖 handler](../../modules/dungeon/files/game/handler/dungeon.go.tmpl)把该局与玩家列为事务目标。[副本回归](../../modules/dungeon/files/game/controllers/dungeon_test.go.tmpl)覆盖重放击杀事件、并发领奖与冷恢复。MMO 示例的 `MMORPGCompleteInstance` 只检查传入的 Boss 已死且属于此场景，并写通关标记；它不是团队副本系统。
- **业务要定。** 做团队副本时，队伍名单不等于奖励名单。分配隔离的实例，定义开场、补位、掉线保留和重连准入；确定团灭回到哪个检查点、重开后旧 Boss 的击杀事件如何失效。结算要区分“本局通关一次”和“每个有资格的人各领一次”。例如一名队员在 Boss 倒地前断线，资格须由已记录的参战规则决定，而不能靠结算时谁在线。重启后是恢复进度还是结束本局，也要明确。

### 团战：战场裁决、受影响目标和观看者要分开

设两队在桥头争夺目标点，一人放范围技能，桥外还有围观者。服务器先确定谁有参战资格，再选这次技能的合法目标，最后决定每个连接收到哪些变化。**队伍名单、命中名单、AOI 订阅名单不能互相替代。**

| 环节 | Core 可复用什么 | 业务还要做什么 |
| --- | --- | --- |
| 参战与胜负 | [`team`](../../modules/team/README.md)维护跨 Game 的组队关系；它解决队伍成员身份，不裁决战场胜负。 | 明确战场的权威归属，登记本场阵营和有效参战者；定义中途退队、复活、占点和结束条件。不能把双人 `combat` 会话两两拼起来：它明确拒绝第三人，而同一目标可能同时受治疗和伤害。 |
| 范围与结算 | [技能选目标回归](../../gameplay/skill/area_test.go)演示宿主按形状、过滤、排序和上限选目标；[跨格伤害回归](../../gameplay/cellworld/combat_test.go)演示同一个命中标识跨边界不会重复扣血。后者是单目标路径，不是全场事务。 | 指定同拍治疗与伤害、死亡与控制的裁决顺序，范围技能最多影响谁；跨格时由合法写者结算，迟到结果不能再次发奖。技能测试中的内存宿主不等于已接好真实战场。 |
| 同屏与负载 | [关系视野](../../framework/sync/entitysync/policy/view.go)可与空间视野一起使用；[EntitySync 发送预算](../../framework/sync/entitysync/send_budget.go)按连接安排状态发送优先级，是软预算，不是关键事件准时送达的保证。 | 参战者需要自己的控制状态和关键战果，队友可能需要远处队员血量，围观者不必收每次 Buff 变化。先确定必达结果与可合并的状态，再用**人群聚集、连续群攻、慢连接和掉线重连**压测，观察战斗步耗时、每连接下行、关键结果延迟、漏判和重复结算。不能拿在线人数或空地图移动压测当团战容量。 |

**已落地的多人基线。** [团战回环用例](../../examples/genrecheck/mmofight/loopback_test.go)实际连接 6 名玩家和 1 名限权旁观者，使用 `skill.Parse/Compile/Runtime`、参考 `MemoryHost` 和空间块索引。红方一次范围攻击实际命中蓝方 3、4，旁观者只看见 3 的血量，远席不收战斗增量；重连快照仍受同样的权限限制。[逐席原始实测](../../examples/genrecheck/mmofight/testdata/loopback-darwin-arm64.json)分列吞吐、峰值、输入到血量应用的延迟和重连基线。这是单房固定站位的 TCP 回环场景，不是团队副本、跨格战斗、Gate 链路或线上容量验收。[复跑命令](../../examples/genrecheck/README.md)。

### 现有可运行示例：同进程多图

以下图表描述本篇原有示例：同服切图、打怪与交易在同一 Game 进程内用 Nest 多实体事务处理；跨服公会和赠礼另列接法。它不表示 `cellworld`、双人 `combat`、单人 `dungeon` 或完整团战已被装入这个工程。

```mermaid
flowchart TB
    C[玩家 TCP 连接] --> G[Gateway / 接入层]
    G --> N[Nest 多实体排序加锁]
    subgraph 同服 Game 进程 (固定 SID)
        N --> P[Player Entity\nwallet / bag / task / 冷却 / 定时器]
        N --> S[Scene Entity / World 锁档\n人数 / 切图版本 / 副本终态]
        N --> T[Trade Entity / World 锁档\n双向资产托管 / 报价期限]
        N --> M[Monster Entity / World 锁档\n血量 / 击杀与拾取归属]
        P --> AOI[单 Manager + 每图独立 Interest\nBandLayer + Profile 白名单]
    end
    AOI --> C
    P <-->|路由 RPC / 只读 Mirror| AL[Alliance 服务 / Remote]
    P <-->|跨服 Saga + 邮件补偿| OTHER[目标 SID Game / Mail]
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 金币、材料、击杀任务 | `wallet` / `bag` / `task` 模块（嵌套在 `PlayerDao`） | 交易扣款、掉落入包、击杀推进都在事务内调组件方法 |
| 角色血量、冷却、输入序号、Buff / 复活期限 | `Player` + 持久实体定时器（`roost add timer`） | 刷新 Buff 撤销旧节点，死亡复活靠单节点防重复登记 |
| 地图归属、切图版本、副本通关事实 | `Scene` Entity（`EntityCategoryWorld`） | 若场景仅承载配置地形可标 `noPersist=true lifetime=runtime_rebuild`；含持久副本事实时落盘 |
| 面对面托管交易 | 独立 `Trade` Entity（`EntityCategoryWorld`） | 托管卖家物品与买家金币，三实体同事务提交，交易实体 ID 作幂等身份 |
| 野外怪物与掉落归属 | 独立 `Monster` Entity（`EntityCategoryWorld`） | 血量归零、掉落归属与任务上报在同一次多实体事务内完成 |
| 同屏可见性与隐私裁剪 | `entitysync.Manager` + 每图 `policy.Interest` | 自己看完整视图，空间来源用 `near` Profile，绝不下发他人金币与背包 |

## 2. 模块复用与核心实现

标准起盘命令如下，直接复用经济与任务模块，把同屏、交易和战斗留给业务层：

```bash
roost project new mmorpg-practice -module example.com/mmorpg-practice -template game
roost module add wallet bag task
roost add timer --entity Player
roost add entity Scene -category world && roost add dao Scene   --entity Scene
roost add entity Trade -category world && roost add dao Trade   --entity Trade
roost add entity Monster -category world && roost add dao Monster --entity Monster
```

接入关键点：
- `Scene`、`Trade`、`Monster` 建的时候用 `-category world` 放进 `entity.EntityCategoryWorld`（分类写进 EntityID，登记后不能改），保证其锁档低于 `Player`，多人同时抢怪、交易或切图时按固定顺序加锁，不会交叉死锁。
- `bag` 与 `task` 强依赖配置表（`configs/table/item.csv`、`task.csv`），在模块自带表后追加业务行（例如材料道具 `3001` 与击杀任务 `201,mmo.kill,...`），且启动进程前必须装载工程 `configs/data`，否则加物品或领任务会被拒绝。
- **模块 vs 手写分工**：`wallet`（金币）、`bag`（材料与掉落）、`task`（击杀任务与发奖）直接复用；两人同事务队伍、持久化副本 `Scene`、带掉落归属的 `Monster`、三实体托管 `Trade` 及冷却/Buff 战斗规则由业务手写（默认 `monster` 模块不持久化、`team` 模块走 Remote，按项目复杂度自行取舍）。

### 核心玩法 handler 与三实体托管交易

关键玩法均通过 `//roost:nest rollback=undo` 绑定精确的多实体锁边界：

```go
// 三实体面对面交易：托管资产与确认/取消/到期结算
//roost:nest rollback=undo
func handlerMMORPGOffer(trade IMMOTradeEntity, seller IMMOEntity, buyer IMMOEntity, price int64, count int64, nowUnixMilli int64) error

//roost:nest rollback=undo
func handlerMMORPGResolveTrade(trade IMMOTradeEntity, seller IMMOEntity, buyer IMMOEntity, actorID int64, action int64, nowUnixMilli int64) error

// 权威战斗与掉落：单调输入序号 + 冷却 + 同图校验；击杀后同事务上报 task 进度
//roost:nest rollback=undo
func handlerMMORPGStrike(target IMMOEntity, mob IMMONpcEntity, seq int64, nowUnixMilli int64) error

//roost:nest rollback=undo
func handlerMMORPGLoot(target IMMOEntity, mob IMMONpcEntity) error
```

面对面交易没有通用模块，推荐用独立 `Trade` 实体承载托管状态，通过多实体 Sender 一次性锁定 `[Trade, Seller, Buyer]`：

```go
// 开单托管：同一事务里扣除卖家物品（Bag().Remove）与买家金币（Wallet().Add(-price)）
// handler 的 nowUnixMilli 由生成包装自动从 fctx 注入，调用方不传客户端时间
func openTrade(ctx context.Context, client nest.Client, tradeID, sellerID, buyerID int64) error {
	return syncsender.NewMmoGameplaySender(client).
		MultiSync_MMORPGOffer(ctx, tradeID, sellerID, buyerID, 10, 1)
}

// 双方确认（action=1）、取消或到期结算：同一实体锁裁决并发竞争
func confirmTrade(ctx context.Context, client nest.Client, tradeID, sellerID, buyerID, actorID int64) error {
	return syncsender.NewMmoGameplaySender(client).
		MultiSync_MMORPGResolveTrade(ctx, tradeID, sellerID, buyerID, actorID, 1)
}
```

- **资产守恒与竞态裁决**：单方确认不成交，双方均确认后才把托管资产划给对方；确认与取消并发到达时，受 `Trade` 锁串行化保护，终态必然是“成交”或“全额退款”之一。
- **幂等身份**：`tradeID` 绑定报价参数与状态，重放开单或重复确认/取消均不会重复扣款或二次退款。

### 两阶段同进程切图与视野同步（不是无缝世界跨格）

切图最容易犯的错是“改了 `SceneID` 就当完成”，或者把两个独立 `Manager` 的流混给同一个客户端。正确做法是**先持久提交地图归属，再协调 AOI 订阅**：

```mermaid
sequenceDiagram
    participant C as 客户端 (Decoder)
    participant B as 业务入口
    participant N as Nest / DAO
    participant S as 单 Manager + 两图 Interest
    B->>N: MultiSync 校验版本与容量，原子更新 Player 与两张 Scene 人数
    N-->>B: 提交成功
    B->>S: 按已提交归属执行 Reconcile
    S->>S: HoldSession → 移出旧图 Interest → 加入新图 Interest
    alt 索引或准入失败
        S-->>B: 保持 held，稍后按权威归属重试
    else 成功
        S->>S: ReadySession（递增 epoch）
        S-->>C: 下发新 epoch 的 Full 快照（客户端清空旧图对象）
    end
```

客户端通过 `entitysync.Decoder` 接收增量/全量补丁：遇到新 epoch 的 Full 必须先清空本地旧对象集合再重建，旧 epoch 的迟到帧自动丢弃。

### 典型场景接法与源码索引

| 业务场景 | 推荐框架能力 | 核心源码入口 |
| --- | --- | --- |
| 登录建角与错服拦截 | account + `EnterGame` 核对绑定 SID | [EnterGame](../../demo/game/controllers/player_enter_game.go.tmpl) |
| 移动与地形校验 | `Map` 组件校验地形后写 DAO 再发布 | [MovePlayer](../../demo/game/handler/move_player.go.tmpl) |
| 同进程切图与多图视野 | 多实体切图事务 + 单 Manager / 多 Interest | [tasks](../../scripts/testdata/mmorpg/tasks.go.txt)、[scene_runtime](../../scripts/testdata/mmorpg/scene_runtime.go.txt) |
| 组队、交易、打怪与副本 | 多实体 Nest + `wallet`/`bag`/`task` | [gameplay](../../scripts/testdata/mmorpg/gameplay.go.txt) |
| Buff 刷新与延迟复活 | `Player` 持久实体定时器 | [timer_handlers](../../scripts/testdata/mmorpg/timer_handlers.go.txt) |
| 装备穿戴与属性刷新 | 背包扣件、换装、归还旧件与重算同事务 | [EquipItem](../../modules/equipment/files/game/handler/equipment_equip.go.tmpl) |
| 跨服公会与赠礼补偿 | Remote / Mirror + Saga 原生步骤 | [alliance 模块](../../modules/alliance/README.md)、[gift 模块](../../modules/gift/README.md) |

### 跨服公会与跨服赠礼

- **跨服公会（Remote + Mirror）**：将公会实体放进独立的 `alliance` 服务，game 进程只挂载只读 Mirror 展示信息。纯公会操作（入会/退会）走路由 RPC；同时动玩家资产的操作（建会扣费、捐献、领奖）走 Saga（Player 侧原生步骤 + 公会侧 Mongo/RPC 步骤，复用命令的 `IdempotencyKey`）。详见 [game-demo 走读](../../demo/WALKTHROUGH.md) 与 [Remote 指南](../core/remote-mirror.md)。
- **跨服赠礼（Saga + 邮件）**：通过 `roost module add gift` 接入（或使用 `roost add saga ... -native` 自定义），本服原生步骤先扣物品并记意图 → 目标服邮件步骤投递 → 失败自动补偿原服，结果未知先按身份查询，绝不盲目重扣。跨 SID 路由步骤使用 `kitsaga.WithSidRoute` 与 `saga.BounceStep`，原生步骤按 SID 分片时需配 `WithAdmit` 准入，详见 [Saga 指南](../core/saga.md) 与 [Saga 参考](../core/saga-reference.md)。

## 3. 一致性、容灾与扩展要点

1. **AOI 可见不等于战斗或交易授权**：AOI 只是同步裁剪索引，攻击、拾取、交易 handler 必须自行校验同地图、存活状态、输入单调序号、技能冷却与距离。
2. **持久提交与网络交付解耦**：切图事务已提交但 `Reconcile` 失败时，不要回滚数据库，让会话保持 `held` 并按权威归属重试即可；同理，WAL 提交成功（默认 `async`）也不等于 Mongo 立即可见，需要读 Mongo 时应走 DataEngine 的 Flush / 投影屏障。
3. **Buff / 复活定时器与断线恢复**：在 `Player` DAO 上记录当前激活的定时器节点 ID，刷新 Buff 时先 `RemoveTimer` 再建新节点，防止旧期限误清掉新 Buff。离线实体不会准点唤醒，冷加载后驱动投递循环对过期节点只补触发一次。
4. **正确理解 Skill Runtime 与大世界分区**：`gameplay/skill` 的 Runtime 状态不会自动进入 Nest undo 边界，接入持久战斗时需由业务管理状态快照与回滚。若需要多进程无边界地图分区，可评估 [CellWorld](../../gameplay/cellworld/README.md)（固定 Cell + Ghost 跨格，Player 留在 Base），但默认同进程场景不会自动启用它。
5. **队伍解散与过期切图防串号**：解散队伍必须携带预期 `partyID`，防止旧队伍迟到请求拆散新队伍；切图携带自增版本号，防止旧请求把已返回的玩家拉回旧图。

## 4. 框架边界（业务需自补项）

- **跨服玩家迁移与无缝战场**：默认 Player 静态绑定 SID，框架不提供 Player 无缝跨服动态迁移，也不提供跨服副本/战场的自动 HA。使用 `rehome` 改绑玩家时需断线重连，且交易/战斗的清理钩子需业务自行注册。
- **跨服世界 Boss 与活动结算**：可复用 `service/activity` 协调器与 [SLG 手册](slg.md) 的“窗口 + 持久贡献意图 + 原服义务账本”模式，但 Boss 伤害权威、退队分奖规则、以及原服补发调度器需业务自行实现。
- **同屏复杂权限与反作弊**：`Scene.SetTeam` 仅提供队伍关系来源，退队、隐身/反隐、不同副本同坐标隔离、移动速度与射程反作弊需由业务驱动与校验；跨服撤权传播协议与已下发信息的撤回框架不提供。
- **经济与社交深度规则**：队伍邀请与队长转让、交易物品唯一实例与绑定属性、修改报价使确认失效、掉落分配与副本重置周期均由游戏自行建模。
- **规模与实机验证**：本机功能与多图 TCP 测试无法替代目标同屏密度、带宽、分位时延、客户端引擎联调及跨机故障演练。

## 5. 运行端到端示例

### 1) 核心业务与持久化恢复

```bash
# 默认离线模式：验证 14 个场景（组队、托管交易、战斗掉落任务、Buff/复活、切图、Robot TCP）与模块自检
bash scripts/test-mmorpg-generated.sh

# 真实 WAL / Mongo 恢复模式（需隔离 Mongo 副本集，覆盖正常停机与 SIGKILL 崩溃恢复及驱动自动投递）
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_MMORPG_REAL=1 bash scripts/test-mmorpg-generated.sh
```

### 2) 多地图 TCP 视野隔离与切图重连

```bash
# 无外部依赖：验证同坐标跨图隔离、切图 Full/旧 epoch 丢弃、准入失败 held 重试与隐私字段裁剪
bash scripts/test-mmorpg-scenes.sh
```

### 3) 双 SID 跨服赠礼与独立公会服务（真实多进程）

双 SID 跨服赠礼需要先按 [demo README](../../demo/README.md) 启动隔离依赖及两个 `game-demo` 实例（`sh deploy/dev/run.sh start` 起 sid 1000，`sh deploy/dev/second-game.sh start` 起 sid 1001 并用 `cmd/accountctl upsert-server -sid 1001` 注册），然后运行：

```bash
export ROOST_MMORPG_DEMO_ROOT=/path/to/generated/game-demo
export ROOST_MMORPG_PREFIX=<工程名_snake>
export ROOST_MMORPG_DATABASE=<工程名_snake>_game
export ROOST_MMORPG_ENDPOINTS='1000=127.0.0.1:7000,1001=127.0.0.1:7001'
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
export ROOST_DATAENGINE_IT_NATS_URL="nats://..."
bash scripts/test-mmorpg-cross-sid.sh   # 仅对隔离环境运行，会写入测试账号与 Player 库
```

需要验证独立 `alliance` 服务在真实依赖与故障注入下的端到端链路，可在隔离环境手动执行 `scripts/test-alliance-e2e.sh`（依赖私有 Mongo / Redis / NATS / etcd / toxiproxy）。
