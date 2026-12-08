# MMORPG 实战指南

MMORPG 后端的难点在于高并发同屏交互、多实体强一致交易、同进程无缝切图与视野隔离，以及多逻辑服（SID）之间的公会与赠礼协作。本指南说明如何用 Roost 划分实体边界、复用基础业务模块，并处理切图、重连与跨服协作。

快速生成并保留一套可编译的 MMORPG 示例工程：

```bash
ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh
```

登录、通用资产与定时器的基础用法可先参考 [SLG 实战指南](slg.md)；完整的线上参考架构见 [game-demo](../../demo/README.md)。

## 1. 架构与领域建模

本方案采用 **Player 静态绑定所属逻辑服（SID）** 的架构：同服内切图、组队、面对面交易、野外打怪都在同一 Game 进程通过多实体 Nest 事务完成；跨服公会走独立的 Remote 实体服务（Mirror 只读展示），跨服赠礼与资产流转走 Saga + 邮件服务。

> 注意区分三类完全不同的流程：**同进程切图**（改玩家归属与 AOI 订阅）、**跨服服务协作**（Remote / Saga）、**按 SID 整服搬迁或单人改绑**（[搬服](../operations/player-migration.md) / [rehome 模块](../../modules/rehome/README.md)，后者需要玩家断线重连，并非无缝切服）。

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

### 两阶段同进程切图与视野同步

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
