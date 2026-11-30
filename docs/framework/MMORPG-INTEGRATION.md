# MMORPG 框架学习与验收

这篇写给准备用 core 开发 MMORPG 的服务端工程师，讲同屏交互、场景切换、队伍、交易、战斗计时和跨服协作在框架上怎么接、怎么验收。开始写 MMORPG 玩法之前读它。登录、资产、持久化、Remote 和计时的通用接法和 SLG 一样，见 [SLG 手册](SLG-INTEGRATION.md)。

最快的上手方式是先把业务纵切跑一遍，保留生成的工程对照着读：

```bash
ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh
```

全文分两部分。第一部分“学习”从一条玩法追到它的状态归属、锁、持久化和客户端可见性，并给出可编译的调用示例。第二部分“验收”讲每个脚本检查什么，以及双 sid 演练怎么起栈。

业务玩法不在公共框架里，生成器也不生成这些业务文件。下文的夹具只放在 [scripts/testdata/mmorpg](../../scripts/testdata/mmorpg/)。人数、伤害、期限和奖励都是样例数值，正式游戏要自己定义。完整的参考应用是 [game-demo](../../demo/README.md)。

## 第一部分：学习

### 1. 先读什么

基础阅读顺序：[入门](../GETTING-STARTED.md) → [Nest / Entity](guide/02-nest-entity.md) → [DataEngine](guide/03-dataengine.md) → [同步](guide/04-sync.md) → 本文对应的场景。

本文的 MMORPG 纵切让 **Player 固定绑定 game sid**，跨服玩法靠 Remote 和 Saga 协作。

框架还提供 rehome 模块，可以把单个玩家改绑到别的 sid 并搬档。改绑期间玩家要断线重连，本纵切不把它当作无缝跨服，见 [§6](#6-跨服协作)。

下面三件事是不同的流程，不要混用：

- 同进程内切换地图。
- 跨服的服务协作。
- 按 sid 把整组玩家换到另一台机器。

### 2. 状态归谁

| 状态 | 拥有者与框架能力 | 怎样使用 |
| --- | --- | --- |
| 角色资产、血量、任务、地图归属 | Player Entity 的 DAO；组件提供业务方法；Nest 串行修改。纵切里金币、材料、击杀任务由业务模块 wallet / bag / task 的组件管理，状态是 Player 主 DAO 的嵌套字段（[§4.5](#45-用了哪些业务模块)） | 在 handler 内用生成的 mutator 或组件方法写入，网络端点不能直接改 DAO |
| 交易托管、怪物归属、副本事实 | 独立的 Trade / Monster / Scene Entity，需要时有自己的 DAO | 已知的参与者一次传给多实体 Sender，由 Nest 排序取锁、同一事务提交 |
| 谁能看到谁 | `policy.Interest` 的地图 AOI、关系来源与同步 Profile | 由权威位置更新索引。它是派生索引，不能反过来覆盖 DAO |
| 客户端已经看到什么 | `entitysync.Manager` 的会话、epoch、基线与 ObjectRef；客户端用 `entitysync.Decoder` | 收到 Full 先清掉旧视图，再连续应用 Delta。旧 epoch 忽略，出现缺口就重建全量 |

夹具里的 Scene 记录人数和副本完成事实，所以要持久化。game-demo 的地形 Scene 可以从配置重建，标记为 `noPersist=true lifetime=runtime_rebuild`（见[模板](../../demo/game/entities/scene/entity.go.tmpl)）。两者是不同的业务模型，注解不能照搬。

### 3. 业务场景对应的框架能力

| 业务场景 | 对应能力 | 接入方式与源码入口 | 业务负责什么 |
| --- | --- | --- | --- |
| 登录、建角与首登 | account、玩家接入、Entity lifecycle | [EnterGame 模板](../../demo/game/controllers/player_enter_game.go.tmpl)：先核对角色绑定的 sid，错服时回 `player_elsewhere` 和 owner sid；再经 lifecycle `GetOrCreate` 装载，不经 Sender | 渠道认证、区服和角色政策；PlayerID 取自已鉴权的会话 |
| 移动、寻路与地图归属 | Scene runtime、Map 组件、Nest | [MovePlayer](../../demo/game/handler/move_player.go.tmpl)、[Map 组件](../../demo/game/components/mapview/mapview.go.tmpl)：验证地形后写 DAO，再发布脏状态 | 移动速度、射程、视线与反作弊；AOI 距离不等于攻击授权 |
| 同进程切图 | 多实体 Nest + DAO undo | [持久切图](../../scripts/testdata/mmorpg/tasks.go.txt)：版本、原地图、新地图的人数与归属一起修改 | 副本准入、容量、出生点、识别过期请求 |
| 切图后的视图切换 | 一个 Manager、每张地图一个 Interest、held / ready | [多地图接法](../../scripts/testdata/mmorpg/scene_runtime.go.txt)：按已提交的归属重建索引，失败时保持 held，成功 Ready 后发新的 Full | 重试驱动与生命周期；持久提交和网络交付不在同一个事务里 |
| 同屏观察与隐私 | Interest `BandLayer` + Player 同步 Profile | 自己看完整视图，空间来源用 `near`；[TCP 客户端场景](../../scripts/testdata/mmorpg/scene_runtime_test.go.txt)核对金币、经验、背包不外泄 | 队伍、敌我、隐身、观战等权限及对应的字段集合 |
| 组队、退出与解散 | 多 Player Sender；demo Scene 的 `SetTeam` 关系来源 | `MMORPGParty`（[tasks](../../scripts/testdata/mmorpg/tasks.go.txt)）、`MMORPGDisband`（[gameplay](../../scripts/testdata/mmorpg/gameplay.go.txt)） | 邀请、队长、人数、跨地图的信息权限；样例是两人队伍，解散时带上预期的队伍 ID |
| 面对面交易 | 独立 Trade DAO + 三实体 Nest；资产经 wallet / bag 组件。没有交易模块，托管借鉴 friends 模块“两个 Player 同一事务”的写法 | `MMORPGOffer` 用卖家的 `Bag().Remove`、买家的 `Wallet().Add(-价)` 托管双方资产，`MMORPGResolveTrade` 处理确认、取消和到期；交易实体 ID 是幂等身份 | 物品唯一性、容量、报价、确认规则、掉线政策；样例在掉线时选择取消 |
| 权威战斗与冷却 | 多实体 Nest、本条消息冻结的业务时间（handler 的 `nowUnixMilli` 从 fctx 填）、单调输入序号 | `MMORPGStrike` 校验存活、同地图、顺序和冷却，再改怪物血量与击杀归属 | 战斗公式、命中、距离和预测；样例不是完整的即时战斗系统 |
| Buff、死亡与复活 | 持久实体定时器（`roost add timer`，`entitytimer.Host` / `Driver`） | `MMORPGBuff` / `MMORPGRevive` 与[到期回调](../../scripts/testdata/mmorpg/timer_handlers.go.txt)；回调只改自己已锁的实体 | 叠加、驱散、刷新、死亡损失、复活点；离线时到期的，加载后补触发一次 |
| 掉落、任务与副本结算 | Player / Monster / Scene 同事务的业务事实；task 模块（击杀任务）、bag 模块（掉落进背包） | `MMORPGLoot`（`Bag().Add`，拾取事实记在 Monster）、`MMORPGQuest`（`Task().Claim`，奖励经 wallet 发）、`MMORPGCompleteInstance`：奖励和领取事实一起写，Boss 死亡后才能完成副本 | 掉落分配、任务条件、进度锁定、重置和奖励政策 |
| 背包、装备与属性 | Player 组件、嵌套 DAO、Nest rollback | [EquipItem](../../modules/equipment/files/game/handler/equipment_equip.go.tmpl)：从背包扣新装备、换装、归还旧装备、刷新属性在同一事务里 | 格数、绑定、强化与数值；派生属性不能变成另一份权威数据 |
| 技能与配置 | `gameplay/skill`、configdata、不可变的 Program | [技能指南](guide/08-skill.md)、[配置指南](guide/07-config.md)；Parse → Compile → Host → Runtime | Host 的权威副作用、配置版本、跨 tick 状态与恢复；Skill Runtime 不会自动进入 Nest undo |
| 匹配、聊天与战斗房间 | match / chat / session、Lockstep | game-demo 的正式机器人（`cmd/loadtest`）执行聊天、组队匹配、房间战斗和状态同步 | MMORPG 世界状态同步不必用 Lockstep，按具体玩法选择 |
| 公会与跨服读取 | 实体服务（Remote 托管 `service=`、路由 RPC）、Mirror、Saga | demo 的 alliance 服务与 game 侧公会，见 [WALKTHROUGH](../../demo/WALKTHROUGH.md) 的“跨服务：公会 = alliance 服务”一节；[Remote 指南](guide/05-remote-mirror.md)；真实进程端到端脚本 `scripts/test-alliance-e2e.sh` 依赖私有组件，要手动跑 | 公会权限、命名、成员与跨服观察政策；Mirror 是快照，不给写权 |
| 跨 sid 赠礼与补偿 | Saga 原生步骤、事务性 effect、邮件 | `roost module add gift`；[gift 模块](../../modules/gift/README.md)；[§13](#13-跑双-sid-跨服赠礼) 的双 sid 脚本 | 收件人路由、补偿、人工收口与重试期限；Saga 不是跨服瞬时原子交易 |
| 邮件、支付、活动与排行 | mail / platform / activity / rank、持久业务账本 | demo 的真实端点与 `scripts/test-demo-generated.sh` | 订单与领奖身份、赛季、补发政策；服务里有限的去重环代替不了长期资产账本 |
| 重启、搬服和观测 | 文件 WAL、Mongo、readiness、排空、schema、静态 sid 单实例 | [搬服](PLAYER-MIGRATION.md)、[schema](SCHEMA-MIGRATION.md)、[观测](OBSERVABILITY.md) | 部署容量、恢复目标、监控接收与运维；不要删 WAL 来绕过恢复错误 |

### 4. 跑通业务纵切

#### 4.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成的工程在其中的 `project/` 下。脚本的步骤就是一个新工程的接入方式：

1. 建工程：`roost project new mmorpg-practice -module example.com/mmorpg-practice -template game`。
2. 装模块：`roost module add wallet bag task`。脚本经 `scripts/testdata/genre-common/modules.sh add` 安装，装完核对都已登记。Player 主 DAO 由 game 模板提供，不用再 `add dao Player`。
3. 加定时器和实体：`roost add timer --entity Player`；再对 Scene、Trade、Monster 各执行一次 `roost add entity <名>` 和 `roost add dao <名> --entity <名>`。
4. 写业务。只改下面几处：
   - 在 `db/def/*.go` 里填 DAO 字段。Player 只加玩法字段，金币、材料、任务在模块状态里。骨架的逻辑库 `db=main` 不用改，真实依赖模式下的物理库由测试夹具的库映射给出。
   - 把 `game/entities/scene|trade|monster/entity.go` 注解里的 `category=entity.EntityCategoryOther` 改成 `category=entity.EntityCategoryWorld`。这些是多名玩家争用的世界对象，锁序要低于 Player。
   - 在模块自带的表后面追加两行：`configs/table/item.csv` 加材料道具 `3001,MMO 材料,1000`（单种上限 1000），`configs/table/task.csv` 加击杀任务 `201,mmo.kill,permanent,1,0,coins,0,5,false,,0,`。
   - 写到期回调 `game/entities/player/timer_handlers.go` 和 handler `game/handler/mmo_*.go`。
5. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> mmorpg`。它安装业务 PB、已鉴权 TCP 到 Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义的 module 路径由安装器从 go.mod 读出。
6. 运行 `roost generate`，生成组件、访问器和 Sender。

#### 4.2 按顺序读夹具

1. 脚本里的 DAO 字段：先弄清玩家、交易和怪物各自拥有哪些事实。
2. `handlerMMORPGOffer`：扣除托管资产和记录交易身份在同一个 Nest 边界里。
3. `handlerMMORPGResolveTrade`：分别推演单方确认、双方确认、取消、到期和重复请求。
4. 竞争用例：确认和取消竞争时，终态只能是交换完成或全额退款。要看终态和资产守恒，不能只看两个请求的返回值。
5. `handlerMMORPGStrike` → `Loot` → `Quest`：确认重放不会再次命中或领奖。
6. Buff 刷新与到期、死亡与复活的用例：理解 DAO 里的期限和驱动索引之间的关系。

业务入口：[handler](../../scripts/testdata/mmorpg/gameplay.go.txt)、[行为测试](../../scripts/testdata/mmorpg/gameplay_test.go.txt)、[基础事务场景](../../scripts/testdata/mmorpg/tasks_test.go.txt)。

#### 4.3 用多实体 Sender 调用

把下面的文件放进保留下来的生成工程（例如 `internal/mmoflow/trade.go`）就能编译。`client` 是当前服务的 Nest 客户端，各 EntityID 都是完整 ID：

```go
package mmoflow

import (
	"context"

	syncsender "example.com/mmorpg-practice/game/handler/syncsender"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// openTrade 托管卖方 1 件物品与买方 10 金币。交易实体 ID 是幂等身份：同一参数重复开单不重复托管。
// 报价期限从本条消息冻结的业务时间算：handler 的 nowUnixMilli 由生成的分发包装从 fctx 填，调用方不传时间。
func openTrade(ctx context.Context, client nest.Client, tradeID, sellerID, buyerID int64) error {
	s := syncsender.NewMmoGameplaySender(client)
	return s.MultiSync_MMORPGOffer(ctx, tradeID, sellerID, buyerID, 10, 1)
}

// confirmTrade 记 actorID 一方确认一次（action 1）；卖家、买家各调用一次才成交。
// actorID 由已鉴权会话转换，不信任客户端自报；handler 持实体锁时不等待另一方，也不做远端 I/O。
func confirmTrade(ctx context.Context, client nest.Client, tradeID, sellerID, buyerID, actorID int64) error {
	s := syncsender.NewMmoGameplaySender(client)
	return s.MultiSync_MMORPGResolveTrade(ctx, tradeID, sellerID, buyerID, actorID, 1)
}
```

金币和道具上限、5 秒报价期限、转账的单调序号都只是本例的业务选择，不要直接拿去当正式的经济协议。

#### 4.4 各场景学什么

| 场景 | 测试 | 业务建模 | 学到的框架契约 |
| --- | --- | --- | --- |
| 两人组队、解散 | `TestMMORPGPartyReplay`、`TestMMORPGPartyDisbandRejectsTheOldParty` | 两个 Player 用同一个 party ID；解散时带上预期的队伍 ID | 多实体 Sender 锁定两个玩家，重放不改成员事实；旧队伍迟到的解散请求拆不掉新队伍 |
| 并发转账重放、拒绝后重试 | `TestMMORPGTradeConcurrentReplay`、`TestMMORPGTradeRollback` | 单笔转账，发送方的单调序号绑定收款人和金额 | 8 个并发的同身份请求只转一次；注入拒绝后，资产和幂等事实一起回滚，同一序号可以重试 |
| 托管交易 | `TestMMORPGTradeBothConfirmAndReplay`、`TestMMORPGTradeCancelAndExpiryRefundEscrow`、`TestMMORPGTradeConfirmRacesWithCancel` | Trade 实体托管卖方的物品和买方的金币，报价期限 5 秒 | 单方确认不成交，双方确认只交换一次；取消和到期全额退款；确认与取消并发时，终态只能是成交或全额退款 |
| 战斗、掉落、任务、副本 | `TestMMORPGCombatCooldownReplayLootAndQuest`、`TestMMORPGCombatRefusesOtherScenesAndLivingBossCompletion` | 输入序号和冷却记在 Player，血量和掉落归属记在 Monster | 重放的输入不重复造成伤害，冷却不能绕过，别人不能拾取，领奖重放不重复发；跨图攻击和 Boss 未死时的完成请求被拒，状态不变 |
| Buff | `TestMMORPGBuffRefreshAndDeadline`、`TestMMORPGBuffFailureRollsBackAndOfflineExpiry` | DAO 记录当前 Buff 的定时器节点 ID | 刷新时撤销旧节点，旧期限不会清掉新 Buff；事务被拒时 Buff 和期限一起回滚；DAO 序列化重建后按 Tick 到期 |
| 死亡与复活 | `TestMMORPGDeathAndDelayedRevive` | 复活期限是一个定时器节点 | 重复的复活请求不会登记第二个节点；期限前不复活，到期后才能再战斗 |
| 切图、返回与旧请求 | `TestMMORPGTransferRollbackReplayAndStaleRequest` | Player 的归属和版本与两个 Scene 的人数在同一事务里；示例容量 100 | 失败时不会切一半，成功后重放不重复计人数，返回后旧版本的切图请求被拒 |
| 公共 Robot 网络闭环 | `TestMMORPGRobotBusiness` | 经 loopback TCP / PB 发送本玩法的业务命令：业务闭环、结算重试、TCP 重连和拒绝路径 | 网络接入、正式 Sender / Nest 和 DAO 是同一条链路；鉴权和提交器是替身（见 [Robot](ROBOT.md)） |

这些测试分别检查到哪一步，见 [§10](#10-跑业务纵切)。

#### 4.5 用了哪些业务模块

纵切里玩家经济换成了业务模块，世界玩法仍然手写：

| 夹具里的块 | 实现 | 说明 |
| --- | --- | --- |
| 金币（转账、托管、任务奖励） | **wallet** | handler 收 `view.PlayerEntity`（夹具的 `IMMOEntity` 嵌入了它），调 `Wallet().Add`。“这一笔做过没有”记在玩法自己的事实上（转账的 `TradeSeq`、Trade 的 `Status`），所以不用 `Apply`。1,000,000 的持有上限是玩法规则，读 `Balance()` 判断；wallet 本身只防 int64 溢出 |
| 材料 `Items` | **bag** 道具 3001 | 托管用 `Bag().Remove`，成交、退还和拾取用 `Bag().Add`。单种上限 1000 写在道具表里，托管时仍按 `mmoItemLimit` 预留买家的容量 |
| 击杀任务 `QuestKills` / `QuestClaimed` | **task** 永久任务 201 | 怪物血量归零的那一笔调 `Task().Report("mmo.kill", 1, now)`；`MMORPGQuest` 调 `Task().Claim(201, now)`，5 金币奖励由 task 的 `coins` 奖励经 wallet 发放。已领过时 task 回 `task_claimed`，夹具当作重放成功 |
| 两人队伍 `PartyID` | 手写 | team 模块是 Remote 实体，真实依赖模式下要多起 Redis / NATS；夹具只需要两人同事务的样例 |
| Scene（人数、切图版本、`InstanceComplete`） | 手写 | 与 scene 模块同名，副本完成也没有放进模块 |
| Monster 血量、掉落归属 | 手写 | monster 模块不持久化，也没有掉落（见其 README） |
| 攻击、冷却、Buff / 复活定时器 | 手写 | combat 模块只支持两名玩家 |
| Trade 托管 | 借鉴 friends | 没有交易模块。照 friends 的写法：两个 Player 在同一笔事务里，先检查全部容量与余额，再写两边 |

bag 按道具表放行 3001，task 按任务表推进和发奖，没有装载配置表（`configs/data`）时两者都会拒绝。所以生成工程和测试都要装载工程的配置表：离线场景的 fixture 装一次，真实依赖用例的每个进程也各装一次，包括被 SIGKILL 的写入子进程和第三个核对进程。

下面这些场景的断言读的是模块状态：

| 场景 | 断言 |
| --- | --- |
| `TradeConcurrentReplay`、`TradeRollback`、`RobotBusiness` | wallet 的 `Wallet.Coins` 分别为 40 / 60、50 / 50、43 / 57 / 48。转账两边各调一次 `Wallet().Add`。余额不足时 wallet 回 `wallet_short`，断言只看“被拒、没有写入” |
| `TradeBothConfirmAndReplay`、`TradeCancelAndExpiryRefundEscrow`、`TradeConfirmRacesWithCancel` | 托管、成交、退款与资产守恒都看 bag 里道具 3001 的数量和 wallet 余额 |
| `CombatCooldownReplayLootAndQuest`、`RobotBusiness` | task 永久任务 201 的进度为 1；拾取后 bag 的 3001 为 4；领奖后 wallet 为 55，重放后不变；领取事实已记（`Claimed[201]`）。没击杀就领奖时被拒，错误是 task 的 `task_incomplete` |
| `TestMMORPGRealPersistenceAcrossProcesses`、`TestMMORPGRealCrashRecovery` | 种子数据经 `Wallet().Add` / `Bag().Add` 写入，视图读模块状态。DAO 的持久字节里包含 wallet / bag / task 状态，崩溃屏障和三个进程间的逐字节比对照常进行；未投影的 WAL 记录是 16 条；写入子进程还断言领取事实已记 |

### 5. 接入地图切换与断线重连

同进程切图分两个阶段：先由 Nest 提交业务归属这一持久状态，再更新旧场景和新场景的 AOI 订阅。订阅或准入失败时，按持久归属重试或重建全量。事务还可能回滚时，不要向客户端宣告切图成功。

```mermaid
sequenceDiagram
    participant C as 客户端
    participant B as 业务端点
    participant N as Nest / DAO
    participant S as Manager + 两张地图 Interest
    B->>N: 校验版本、准入，提交新地图归属
    N-->>B: 事务结果
    B->>S: 按权威归属 Reconcile
    S->>S: Hold，移出旧图兴趣，加入新图兴趣
    alt 索引或准入失败
        S-->>B: 保持 held，稍后按权威归属重试
    else 成功
        S->>S: Ready
        S-->>C: 更高 epoch 的 Full
    end
```

关键接法在[多地图接法](../../scripts/testdata/mmorpg/scene_runtime.go.txt)的 `mmoScenes.Reconcile` 里：

- 位置从 Nest 只读请求取得，用的是已提交的归属。
- 一个连接的流和 epoch 由同一个 Manager 管理，每张地图各有一个 Interest。
- 不要把两个独立 Manager 的默认流拼到同一个客户端 Receiver 上。
- 应用 Full 时必须清除旧对象，不能只把新对象追加上去。

`SetTeam` 只是关系订阅的来源，不是完整的队伍服务。队伍解散后更新关系来源、更多的可见性策略，都要和正式的队伍服务联动。Block AOI 的其他装配方式和容量边界见 [Block AOI](INTEREST-BLOCK-AOI.md)。

### 6. 跨服协作

每个角色从 account 取得 `ServerID`。[EnterGame](../../demo/game/controllers/player_enter_game.go.tmpl) 在装载前核对认证会话里的绑定，错服时返回 `player_elsewhere` 和 owner sid。

Player 不会因为一次跨服交互就搬到别的 game 进程。本服业务通过 Saga 请求对方，或通过邮件服务完成交互：

```text
sid A 的玩家 → 本地 Nest 扣物品 / 记意图 → Saga / outbox
              → sid B 收件人的邮件步骤 → 完成
              → 失败时补偿原玩家；结果未知先查询 / 恢复，不盲目再扣
```

另外两种换服方式要分清：

- [搬服](PLAYER-MIGRATION.md)是按 sid 排空后换机器，玩家的绑定不变。
- [rehome 模块](../../modules/rehome/README.md)把单个玩家改绑到别的 sid，有权威交接、断线和恢复流程。它不是无缝迁移，也不会自动接上本纵切的交易、房间或战斗流程。只改 SceneID，或者看到 Remote Guild 有 lease，都不能说明支持这种迁移。

#### 6.1 写跨服 Saga

生成器入口：

```bash
roost add saga <name> -service <service> -steps <s1,s2,...> [-native <step,...> -entity <Entity> -component <Component>]
roost add effect <topic> -consumer <service>
```

细节见 `roost help saga`、`roost help effect` 和 [Saga 指南](guide/06-saga.md)。写步骤时注意：

- 每一步只执行本步骤声明的实体事务，持锁期间不同步访问另一个服务。
- 原生步骤按 sid 分片时，加 `WithAdmit` 准入，让命令只在拥有该实体的进程上执行。参考 demo 的赠礼 saga。

Saga 的容量数据见 [Saga](SAGA.md) 里“跨服交易”的使用约束。

#### 6.2 用 Remote / Mirror 做公会

公会这类跨服实体用 Remote / Mirror。读镜像不等于拥有写权，写操作走正式的 owner / lease / fence 路径。

game-demo 把公会放在独立的 alliance 服务里，game 只装只读的 Mirror：

- 只改公会的操作（入会、退会）是一次路由 RPC。
- 同时改玩家背包的操作（建盟扣费、捐献、领奖）是 Saga：Player 一侧是原生步骤，公会一侧是 Mongo 步骤，调 RPC 时请求号取命令的 `IdempotencyKey`。

#### 6.3 跨服世界 Boss 与限时副本

MMORPG 往跨服世界 Boss、限时副本方向深化时，会同时用到跨服、视野和活动三条线。先用跨服赠礼（[§13](#13-跑双-sid-跨服赠礼)）和多地图消费者（[§5](#5-接入地图切换与断线重连)、[§12](#12-跑多地图-tcp-纵切与单场景回归)）弄懂契约，再定义 Boss 和副本的权威归属与活动事实。本地切图不等于跨服，基础交易通过也不等于多人活动做完了。

| 方向 | 框架已有 | 业务要做 | 框架现在没有 |
| --- | --- | --- | --- |
| 跨服组队 / 副本 / 世界 Boss | Player 静态归属与错服拒绝；Saga / effect 做原服资产协作；共享实体可以用 Remote 的 owner / lease / fence（[Remote 指南](guide/05-remote-mirror.md)） | Boss / 副本的权威放在哪个服务；匹配成员、实际参战与领奖身份怎样绑定；超时后按哪个身份查询；部分玩家已到账时怎样恢复 | Player 跨 sid 动态迁移；副本 / 战场的自动 HA |
| 同屏 / 副本隔离 / 队伍与隐身 | 每张地图一个 Interest、同一连接一个 Manager；来源归并（demo 的 `Scene.SetTeam` 只提供队伍关系来源）、Profile 字段白名单、Hold / Ready 与重连 Full | 同坐标不同副本的玩家不能互相看见；退队、隐身 / 反隐时撤掉哪个来源；切图失败时按持久事实重试 `Reconcile`；AOI 可见不等于可以攻击，战斗 handler 仍要核对同图、存活、距离与技能条件 | 跨服撤权的传播协议；收回已下发的信息 |
| 世界 Boss / 限时副本 / 节日活动 | [activity 协调器](../../service/activity/)与 demo `ActivityRunner` 的 `OpenActivity → NotifyPhaseDue → Contribute → AttemptDispatch → settle → AckDispatch` | 合格参与和有效贡献由服务器确认（伤害、治疗、任务），不接受客户端上报的伤害总数；死亡、离线、重复命中是否计分；截止时已准入的操作归哪个窗口；奖励与领奖的防重身份 | 贡献意图 / 补报的通用组件；义务账本与 Player DAO 之间的跨存储原子事务 |

活动层可以参考 [SLG 手册](SLG-INTEGRATION.md)第 7 节“跨服联盟活动”的可运行链路：固定窗口、持久的贡献意图、退盟后拒绝新命令、结算前的冻结屏障、原服奖励的义务回执与 ACK、Player 永久到账和 SIGKILL 恢复。MMO 仍要把 Boss 伤害权威、队伍与副本视野、Player 资产接到自己的链路上。退盟规则不能直接当作退队分奖规则。

### 7. 常见误解

| 常见误解 | 正确接法 |
| --- | --- |
| 改了 SceneID 就完成切图 | 持久事实、兴趣订阅、客户端基线都要更新；派生步骤失败后按权威数据重试 |
| AOI 看得见就能攻击或交易 | AOI 是交付策略，handler 仍要验证权限、距离、存活、同图与状态 |
| 收到一次确认就能交换资产 | 两个确认绑定同一个报价身份，终态保留下来作为去重依据；取消和确认竞争的是同一个事务事实 |
| 提交成功就等于 Mongo 已落库 | 缺省的 async 只保证写进 WAL 文件，fsync 由组提交稍后完成；strict 才等 fsync。两者都不等 Mongo。需要 Mongo 可见时，用 DataEngine 的 Flush / 投影等待契约 |
| 连接关闭或 ctx 超时就等于请求撤销 | 已准入的事务可能仍会完成。先识别出结果未知，再按业务身份查询或恢复 |
| Skill Runtime 放进组件就会自动回滚 | Host 副作用与 Runtime 状态需要由业务设计一致的持久边界；本例的 DAO 战斗没有接持久技能 Host |
| 多个 map server 分区就能做无缝大世界 | 框架有固定 Cell 分区、Ghost 与角色跨格和交互（Player 留在 Base），见 [CellWorld](../../gameplay/cellworld/README.md)。本 MMORPG 纵切仍是同进程地图，不会自动装入 CellWorld |
| 框架有 Lockstep，所以 MMO 必须帧同步 | 开放世界可以做服务器权威的状态同步；竞技副本可以单独选 Lockstep |
| 真实 TCP 场景通过就说明容量合格 | 功能和容量要分开看；玩家密度、带宽、分位时延、跨机故障和长稳都需要目标负载下的测量 |

[SLG 手册](SLG-INTEGRATION.md)第 9 节“通用接入原则”同样适用于 MMORPG，例如定时器只经组件 API、长期幂等靠实体上的持久事实、累计榜只增不减。

### 8. 练习

依次增加：三人队伍与队长转让、修改报价使双方确认失效、物品实例与绑定交易、掉落分配、多个副本的重置、权威射程与技能 Host。每次先写出业务规则和失败语义，再映射到现有的框架接口。业务还没定义的玩法不算框架缺陷。

## 第二部分：验收

### 9. 验收入口

| 入口 | 依赖 | 详见 |
| --- | --- | --- |
| `scripts/test-mmorpg-generated.sh` | 无外部依赖，提交器是替身 | [§10](#10-跑业务纵切) |
| 同一脚本加 `ROOST_MMORPG_REAL=1`：正常停机两进程恢复与 SIGKILL 崩溃恢复 | 隔离的 Mongo 副本集 | [§11](#11-跑真实-wal--mongo-恢复) |
| `scripts/test-mmorpg-scenes.sh` 与 demo 单场景回归 | 无外部依赖 | [§12](#12-跑多地图-tcp-纵切与单场景回归) |
| `scripts/test-mmorpg-cross-sid.sh` | 已启动的双 sid game-demo，以及隔离的 Mongo / NATS / Redis / etcd | [§13](#13-跑双-sid-跨服赠礼) |

`scripts/test-mmorpg-generated.sh` 的缺省模式和 `scripts/test-mmorpg-scenes.sh` 在发版检查 `scripts/pretag.sh` 的生成工程脚本清单里，改动影响到生成工程时会跑。缺省模式还会把真实依赖用例复制进工程，只做 `go vet` 编译检查，不运行。

真实依赖模式和 `scripts/test-mmorpg-cross-sid.sh` 不在发版检查里，也不在 `wiring/scripts/integration/dataengine-env.sh test` 里。改了相关生成器或 demo 场景接入时，手动跑它们。

### 10. 跑业务纵切

```bash
bash scripts/test-mmorpg-generated.sh
```

脚本按 [§4.1](#41-生成练习工程) 的步骤生成工程，replace 指回当前仓库，然后依次：

1. 跑 14 条顶层 race 场景（[§4.4](#44-各场景学什么)），其中 1 条是业务 Robot。必须全部实际通过，不能有 skip。
2. 执行 build / vet、`roost id check` 和 `roost generate --check`。
3. 用 `modules.sh verify` 跑已装模块自带的场景：wallet、bag、task，以及联动 task+bag、task+wallet。每项的通过数必须等于检出里 `modules/<名>/module.yaml` 的 `verify.pass`，0 skip。结果写在 `module-verify.json`。

成功后删除临时工程。失败或设了 `ROOST_MMORPG_KEEP=1` 时保留。

业务 Robot 用例 `TestMMORPGRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装，就是 [§4.1](#41-生成练习工程) 里的 Robot 一步。它走真实 TCP / PB → 正式 Sender / Nest → DAO 的业务闭环，断言结算重试、TCP 重连和拒绝路径，同时生成 `cmd/robot` 和 `loadtest/README.md`。它的鉴权和持久化是替身，不能替代上线验收。网络验收的边界见 [Robot](ROBOT.md)。

这组场景检查的是：生成代码、多实体取锁、DAO undo、定时器期限和业务幂等在 13 个业务组合下的交错行为。它在单进程里跑，提交器是替身，不含文件 WAL 和 Mongo。

Buff 的“离线到期”在这里是用 DAO 序列化 / 水合重建实体后手动投递 Tick 模拟的，不是真实重载，也不是驱动在加载后自动投递。真实重载和驱动投递在 [§11](#11-跑真实-wal--mongo-恢复) 里测。

### 11. 跑真实 WAL / Mongo 恢复

```bash
# ROOST_DATAENGINE_IT_MONGO_URI 指向隔离 Mongo 副本集（见 wiring/scripts/integration/README.md）。
ROOST_MMORPG_REAL=1 bash scripts/test-mmorpg-generated.sh
```

这一步追加两个[恢复夹具](../../scripts/testdata/mmorpg/persistence/)。两者共用本次运行的唯一 DAO 库，各用自己的文件 WAL 根。

定时器到期都由 Player 驱动自己的投递循环投递。循环用 `Driver.Start` 启动，和进程装配走同一个入口。用例不手发 `Sync_TickPlayerTimer`，也不调用 `DeliverDue`。

业务时钟在两次推进之间是冻结的，循环按 MaxWait 重读时钟，所以投递次数是确定的。用例读 `entitytimer.delivered_total` / `redelivered_total` 的增量来核对。关 Nest 前先停循环，`t.Cleanup` 里也会停。

#### 11.1 正常停机两进程

用例是 `TestMMORPGRealPersistenceAcrossProcesses`（[persistence_test.go](../../scripts/testdata/mmorpg/persistence/persistence_test.go)），先后运行两个独立的 `go test` 进程。

第一个进程完成战斗、领奖、登记 Buff，停在交易单方确认之后，然后正常停机。

第二个进程紧接着冷加载，业务时刻是第一个进程最后一条命令的时刻：T0 + 1 秒，仍在交易期限内。它依次：

1. 核对单方确认已恢复，完成交易。
2. 重放击杀、掉落和任务领奖，不重复发放。
3. 核对冷加载已把 Buff 期限报告进驱动索引（`DueOf`）。这个 Buff 是第二击之后上的，期限是 T0 + 3 秒。
4. 业务时间推进一小时（玩家离线），启动投递循环。循环补触发一次已过期的 Buff：Buff 清除，投递计数增量 1、重投 0，之后索引里不再有这个玩家。

恢复的数据来自正常停机时已投影到 Mongo 的文档。

#### 11.2 SIGKILL 崩溃恢复

用例是 `TestMMORPGRealCrashRecovery`（[recovery_test.go](../../scripts/testdata/mmorpg/persistence/recovery_test.go)）。

崩溃点选在野外战斗进行中：

- 买家在交易窗口开着时被怪物击倒，复活在计时。
- 卖家击杀怪物、拾取、领了任务奖，刚上了 Buff，Buff 在计时。
- 双方的托管交易已挂单，卖家已确认。卖家的 1 件物品和买家的 10 金币托管在 Trade 实体里。

这是 MMORPG 最典型的在途组合：两种 Player 定时器节点同时在计时，托管资产不在任何一方背包里，战斗奖励已经发出。

用例分六步：

1. 子进程经文件 WAL 提交。种子和业务命令缺省是 async。子进程关掉后台投影，断言恰有 16 条未投影记录：4 个实体新建、3 条种子、9 条业务命令。在 Nest 之外用 `Create` 新建持久实体时，每个实体各补一条 strict 隔离事务。然后写出屏障（四个实体的 DAO 持久字节和两个定时器节点 ID），被父进程 SIGKILL。
2. 父进程用同一个 WAL 和本次唯一库，在崩溃时刻（T0 + 1 秒，交易期限内）冷加载。四个实体逐字节一致。Buff 和复活两个期限都在驱动索引里，都是 T0 + 3 秒：复活在 T0 登记，Buff 在第二击之后的 T0 + 1 秒上。用原参数重试战斗、拾取、领奖、挂单、卖家确认和复活，状态不变。然后业务时间推进一小时（玩家离线）。
3. 启动投递循环。两个过期玩家各补触发一次：Buff 清除，买家复活满血。计数增量 2。
4. 交易已过 5 秒期限。服务内部按到期清理（actorID 0）退还托管资产，重试两次不会重复退。买家迟到的确认被拒。
5. 卖家重新上 Buff，新期限（当前业务时间 + 2 秒）进入索引，期限之前不投递。业务时间推进到期限，循环按时投递一次：计数 3、重投 0。
6. 先停循环再关 Nest。第三个进程冷加载，核对四个实体的字节不变、两个玩家都没有期限。再重放战斗、领奖、到期清理，以及原来的卖家确认和复活（都被拒），状态仍然不变。

两个用例都必须实际通过，不能有 skip。成功后只删除本次的唯一库。失败时保留库并打印库名；设了 `ROOST_MMORPG_KEEP=1` 时保留临时工程。

这两个用例检查的是：交易、托管、领奖事实和 Buff / 复活定时器节点，在正常停机后（从 Mongo 恢复）和 SIGKILL 后（从未投影的 WAL 恢复）都不丢不重；冷加载会把存量期限报告进驱动索引；驱动投递循环在冷加载后自动给每个过期实体补触发一次，并按时投递下一个期限；跨进程重试不会重复发奖或重复退款。

### 12. 跑多地图 TCP 纵切与单场景回归

```bash
bash scripts/test-mmorpg-scenes.sh
```

脚本用当前生成器生成一个新的 game-demo（`--skip-deps`，replace 指回当前仓库），放入[多地图接法](../../scripts/testdata/mmorpg/scene_runtime.go.txt)和[测试](../../scripts/testdata/mmorpg/scene_runtime_test.go.txt)。

客户端用 demo 的玩家 TCP 接入和框架的 `entitysync.Decoder`。载荷是 DAO 同步 PB 补丁。客户端按对象保留快照，用生成的 `db.UnmarshalSyncPlayerDao` / `db.ApplySyncPlayerDao` 合并后读 `Values()`。

用例 `TestMMORPGTwoScenesTCPTransferRetryAndReconnect` 检查：

- 相同坐标在不同地图之间互相隔离。
- 切图后旧图删除，目标图下发全量。
- 业务准入失败后保持 held 并重试。
- 旧 epoch 的帧不会被应用。
- 断线后按权威归属重连恢复。
- 空间视图不泄露私有字段。

之后对生成的工程做 build / vet。

demo 已有的单场景回归还覆盖这些情况：观察另一玩家的变化、离场删除、停读的连接被关闭而健康连接继续消费、重连后全量恢复、旧 session 迟到的断开不会删除重连后的新成员、卸载重载后观察者恢复。在新生成的 game-demo 里运行：

```bash
go test -race -count=1 ./internal/service/game ./game/scene/... ./cmd/loadtest
```

这些场景走真实的 loopback TCP，但鉴权是测试替身，而且是单进程。

### 13. 跑双 sid 跨服赠礼

`scripts/test-mmorpg-cross-sid.sh` 对**已经启动**的 game-demo 运行。它自己不起停服务，也不改角色的 sid。按下面的步骤准备。依赖要隔离，工程名要唯一，端口按本机空闲情况选。

1. 在本仓库根目录生成工程，让 core 依赖指向本地仓库，这样验的是这份检出。用发布版时，按生成器给出的最低 core 取依赖即可。

   ```bash
   GOWORK=off go run ./codegen/cmd/roost project new <唯一名> -module example.com/<唯一名> -out <目录> -template game-demo --skip-deps
   cd <目录>
   go mod edit -replace github.com/tjbdwanghaibo/roost-core=<本仓库路径>
   GOWORK=off go mod tidy
   ```

   然后把 `configs/service/config.*.yaml` 里的 Mongo / NATS / Redis / etcd 地址改成隔离环境，做法见 [demo README](../../demo/README.md) 的“本地实跑”一节。需要时改 ops 端口避免冲突。

2. 运行 `sh deploy/dev/run.sh start`。它起 account 等九个托管服务、alliance 服务和 sid 1000 的 game，共十一个进程，并把 sid 1000 注册进 account。game 的公会走 alliance 服务；要第二个 alliance 实例时用 `sh deploy/dev/second-alliance.sh start`。

3. 起第二个 game，优先用生成器提供的 `sh deploy/dev/second-game.sh start`。它从 `config.game.yaml` 派生出 `config.game2.yaml`，改四处，然后等新进程的 `/readyz`：

   | 项 | 第二个 game 的值 |
   | --- | --- |
   | sid | 1001 |
   | ops 端口 | `9200 + game 的端口块号`，game-demo 是 9200 |
   | 玩家 TCP 端口 | 7001 |
   | `etcd.advertise_addr` 的端口 | `8900 + 端口块号`，game-demo 是 8900 |

   端口块见[项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)。三个端口可以用 `SECOND_OPS_PORT`、`SECOND_CLIENT_PORT`、`SECOND_ADVERTISE_PORT` 覆盖。

   WAL 目录不用改。生成的开发配置不写 `dataengine.wal.dir`，运行期按服务和 sid 取 `data/wal/game/1001`，和 sid 1000 的 `data/wal/game/1000` 分开。如果配置里手写了 `…/wal/dataengine`，脚本会把它改成 `…/wal/dataengine-1001`。

   `etcd.advertise_addr` 会写进服务注册，同一台机器上的每个进程各用一个。生成的配置里 game、activity、match 的值已各不相同，两个服务写同一个时 `roost config check --all` 会拒绝。服务间请求仍按 NATS 主题 `<prefix>.svc.<type>.<sid>` 寻址。

   `second-game.sh` **不会**把 sid 1001 注册进 account，要手动注册。Redis 参数和 `run.sh` 一样从 `config.account.yaml` 读：`redis.addr`、`redis.password`、`redis.db`、`account.key_prefix`。用 Redis Cluster 时改传 `-redis-cluster <cluster_addrs>`。

   ```bash
   go run ./cmd/accountctl -redis <redis.addr> -redis-password <redis.password> -redis-db <redis.db> \
     -prefix <account.key_prefix> upsert-server -sid 1001
   ```

然后运行脚本：

```bash
export ROOST_MMORPG_DEMO_ROOT=/path/to/generated/game-demo
export ROOST_MMORPG_PREFIX=<nats.prefix，生成配置里是工程名>
export ROOST_MMORPG_DATABASE=<Player DAO 的物理库名，不带 _<sid>；生成配置下是 <工程名>_game>
export ROOST_MMORPG_ENDPOINTS='1000=127.0.0.1:7000,1001=127.0.0.1:7001'   # 两个 game 的玩家 TCP 端口
# 另设隔离环境的 ROOST_DATAENGINE_IT_MONGO_URI、ROOST_DATAENGINE_IT_NATS_URL。
bash scripts/test-mmorpg-cross-sid.sh
```

`project new` 给的名字会转成 snake 形式作工程名，比如 `learn-demo` 变成 `learn_demo`，生成配置里就是 `nats.prefix: learn_demo`。Player DAO 写逻辑库 `db=main`，按 sid 分库；生成配置把 `main` 映射到 `game`，再加库名前缀 `learn_demo`，所以两个服的玩家分别在 `learn_demo_game_1000` 和 `learn_demo_game_1001`，`ROOST_MMORPG_DATABASE` 写 `learn_demo_game`。

脚本只创建本次的测试账号（[驱动](../../scripts/testdata/mmorpg/crosssid/main.go.txt)），经真实 account 登录、建角、选角和玩家 TCP 检查：

- 真实会话连到错误的 sid，在 EnterGame 被拒。
- sid 1000 → 1001 和 1001 → 1000 各发 2 笔赠礼，Saga 全部 completed。
- 收件人领取邮件后，对已领的每封邮件再发一次 `MailboxClaim`，背包不会增加。
- 发给不存在的收件人的 1 笔 Saga 是 compensated。
- 最后 Mongo 里四人的背包是 `8 / 2 / 8 / 2`。

赠礼状态经发送方自己的 TCP 会话查 `GiftStatus` 得到，脚本不读 Mongo 里的 saga 库。最后的背包核对按 `<ROOST_MMORPG_DATABASE>_<sid>` 读 Player 文档。工程改过命名时，先改脚本参数。

Remote fencing 不在这个脚本里。Remote / Mirror 的真实入口是 `scripts/test-remote-generated.sh`，两者要分别执行，不能互相替代。原生 saga 步骤在真实 Nest 调度下的正向、补偿和重复投递，由 `framework/saga` 的 integration 测试 `TestRealJetStreamNativeStepsEndToEnd` 覆盖，参与方 kill -9 由 `TestRealJetStreamParticipantKill9` 覆盖；生成工程一侧由 `TestGeneratedSagaNativeStepsAndEffectConsumer`（`scripts/test-demo-generated.sh`）覆盖。按 sid 路由的 saga 步骤用的是 `kitsaga.WithSidRoute` 和 `saga.BounceStep`。

### 14. 验收覆盖的范围

上面几节提供的验收是：

- 业务纵切：13 个业务组合，缺省用替身提交器。
- 真实 WAL / Mongo 的两进程停机恢复和 SIGKILL 崩溃恢复，定时器经驱动投递循环投递。
- 多地图 TCP 纵切。
- 对已启动的双 sid demo 运行的跨服赠礼脚本。

装备、聊天、邮件、支付、匹配、排行和 Lockstep 从 game-demo 学。

## 限制

### 归属与跨服

- 本方案按静态归属：Player 固定在一个 sid。框架没有 Player 跨 sid 动态迁移、副本 / 战场的自动 HA、跨服撤权的传播协议，也收不回已下发给客户端的信息；涉及这些的玩法要在业务层设计。
- rehome 改绑单个玩家时玩家要断线重连，也不会自动接上交易、房间或战斗流程；需要这些流程跟着走时，业务自己登记检查和离开钩子，细节见 rehome 模块 README。
- Saga 不是跨服瞬时原子交易：结果未知时先查询或恢复，不要盲目重扣，补偿和人工收口由业务设计。
- 框架没有贡献意图 / 补报的通用组件，也没有义务账本与 Player DAO 之间的跨存储原子事务；活动结算的防重和补发由业务用持久事实实现。
- 跨服世界 Boss、副本权限视野和活动结算串起来的联合链路没有现成实现和验收，中途掉线、窗口关闭与战斗完成竞争、原服派奖中断与补发都要业务自己设计并测试。

### 视野、战斗与地图

- 持久提交和网络交付不在同一个事务里：切图提交后订阅或准入失败时，这名玩家的视图会停在 held，要按持久归属重试 `Reconcile`。
- demo 的 `SetTeam` 只是关系订阅来源，不是完整的队伍服务；退队、隐身等可见性变化要由正式的队伍服务驱动。
- DAO 里的人数守恒说明不了客户端看到的 AOI 视图对不对；客户端视图要用 [§12](#12-跑多地图-tcp-纵切与单场景回归) 那样的 TCP 客户端场景验收。
- CellWorld 没有动态拆格和任意跨 Cell 的原子战斗，千人 / 50ms 的目标容量也没有达到；本纵切的同进程地图不会自动用上 CellWorld。
- Skill Runtime 不会自动进入 Nest undo，本例的 DAO 战斗也没有接持久技能 Host；要回滚技能状态，业务需要自己设计持久边界。

### 业务样例

- 夹具里的队伍规模、人数、伤害、冷却、奖励、上限、5 秒报价期限和转账序号都是样例数值，不是框架规则，也不能直接当作正式的经济协议。
- 队伍邀请 / 队长、交易物品实例、掉落分配、战斗射程 / 预测、持久技能 Host 等没有默认实现，要由业务自己写。

### 验收覆盖

- 业务纵切（[§10](#10-跑业务纵切)）在单进程里用替身提交器跑，不含文件 WAL 和 Mongo，Buff 离线到期也是手动投递 Tick 模拟的；要验证真实持久化和驱动投递，跑 `ROOST_MMORPG_REAL=1` 模式。
- 业务 Robot 和多地图 TCP 场景的鉴权是测试替身，而且是单进程；真实渠道认证要另做验收。
- 真实 TCP 场景只说明功能可用。真实客户端引擎（如 Unity 实机）、目标密度下的容量与长稳、跨机器故障，这几份验收都没有覆盖，上线前要在目标负载下各自测量。
- 恢复用例（[§11](#11-跑真实-wal--mongo-恢复)）不覆盖提交在途或结果未知时的崩溃、断电和 WAL 损坏，也不覆盖多进程、跨机和 Redis / NATS；这些场景要自己做故障演练。
- 恢复用例冻结了业务时钟，不覆盖循环在系统时钟下的长时间计时、准入失败重试和 Redeliver；这些由 entitytimer 包的测试和 `TestEntityTimerGeneratedProjectEndToEnd` 覆盖。
- 跨服赠礼脚本（[§13](#13-跑双-sid-跨服赠礼)）在同一台机器上跑两个进程，不覆盖跨机网络和故障注入。
- **跨服赠礼脚本会创建账号并写 Player 库，只能对隔离环境运行，不要指向生产库。**
