# 合作生存撤离实战指南

合作生存撤离（搜打撤：4 人付费入局、共享资源点采集、制作读条、扛环境伤害、死亡整包掉落与读条撤离兑付）后端的核心难点在于**双经济域的严格隔离与整局物资守恒**——局内物资只有在服务器确认撤离成功后，才能原子兑付为玩家的永久资产。本指南说明如何组合 `room`、`wallet`、`bag`、`enter` 模块落地完整探险循环。

快速生成并保留一套可编译的合作生存撤离示例工程：

```bash
ROOST_SURVIVAL_EXTRACTION_KEEP=1 bash scripts/test-survival-extraction-generated.sh
```

单房间席位与代际管理的基础模式与 [合作塔防实战指南](tower-defense.md) 一脉相承；完整参考工程见 [game-demo](../../demo/README.md)。

## 1. 架构与领域建模

生存撤离采用**服务器权威探险房间**模型：单局探险的公共资源点、各席坐标、血量、局内背包、制作/撤离读条与死亡掉落全部由 `room` 模块的 `Room` 实体独占管理；玩家永久金币与背包留在各自 `Player` 实体上，**仅在“付费入场”与“撤离兑付”两个多实体事务中跨越边界**。

```mermaid
flowchart LR
    C[已鉴权玩家请求\n+ Session ConnectionKey] --> S[生成 Sender]
    S --> Q{跨经济域?}
    Q -->|入场 / 兑付| M[Nest 同时锁 Room + Player\nWorld 锁档先于 Player]
    Q -->|局内移动 / 采集 / 制作 / 撤离| R[Nest 锁 Room\nroom 身份围栏 + 物资守恒校验]
    M --> P[Player Entity\nenter / wallet 金币 / bag 药水]
    M --> R
    R --> T[Room 单实体定时器\n取制作 / 撤离 / 伤害 / 结束最早期限]
    R --> W[WAL 提交 async → Mongo 投影]
    W --> V[业务只读视图 View\n隐藏他人背包与读条清单]
    V --> C
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 建档与初始资金 | `enter` 模块 + `event.EnterFirst` 监听 | 首次进入发初始金币；入场与兑付事务校验 `Enter().Built()` |
| 永久金币与带出药剂 | `wallet` + `bag` 模块（`PlayerDao`） | 入场扣金币、兑付发金币与药水（`MedkitItem=1001`）走 `Add`，靠房间 `Joined` / `Claimed` 防重 |
| 席位、代际、连接、名单准入 | `room` 模块 + `event.RoomJoining` 监听 | 探险房拦非名单成员（普通房放行）；在线状态不落库，重启后需 `RoomReconnect` |
| 探险局内全局状态与回执账本 | `RoomDao.SurvivalState` / `SurvivalWakeTimer`（`dao:"nosync"`） | 含冻结配置、资源点、各席背包/读条/封存清单、死亡掉落及各席命令回执 |
| 多类探险期限 | `Room` 单个实体定时器（`roost add timer --entity Room`） | 单节点始终追踪所有未结事件的最早期限，回调按固定顺序结算 |
| 局内单价与时长配置 | `configdata` Store / Snapshot | 开房时按值捕获 `Rules` 冻结进探险，热更不影响进行中的撤离单价 |

## 2. 模块复用与核心实现

标准起盘命令复用 4 个现成模块，业务层只需编写探险规则、物资守恒账与定时器结算：

```bash
roost project new survival-extraction-practice -module example.com/survival-extraction-practice -template game
roost module add room wallet bag enter
roost add timer --entity Room
```

关键工程配置：
- 在 `db/def/room.go` 的 `RoomDao` 末尾追加 ``SurvivalState string `store:"survival_state" dao:"nosync"` `` 与 ``SurvivalWakeTimer int64 `store:"survival_wake_timer" dao:"nosync"` ``。`Room` 实体本身已是 `EntityCategoryWorld`，多实体入场与兑付事务锁序固定。
- 在 `game/entities/room/survival.go` 监听 `event.RoomJoining` 拦截非名单玩家（放行普通房）；在 `game/entities/player/survival.go` 监听 `event.EnterFirst` 发放建档初始资金。
- 业务 handler 锁接口命名为 `ISurvivalRaidEntity` / `ISurvivalPlayerEntity`，视图与回执查询声明 `durability=memory`，写事务使用缺省 `async` + `rollback=undo`：

```go
//roost:nest rollback=undo
func handlerSurvivalEnter(p ISurvivalPlayerEntity, m ISurvivalRaidEntity, epoch uint64, connection string, nowUnixMilli int64) error

//roost:nest rollback=undo
func handlerSurvivalCommand(m ISurvivalRaidEntity, playerID int64, connection string, c survival.Command, nowUnixMilli int64) (survival.Receipt, error)

//roost:nest rollback=undo
func handlerSurvivalClaim(p ISurvivalPlayerEntity, m ISurvivalRaidEntity) (int64, error)
```

### 开局、入场扣费、采集与兑付调用链

开房号由服务端通过 `id-gen` 分配并走 lifecycle `GetOrCreate`；入场费与 `Joined` 事实必须在同一多实体事务提交，且入场本身也要过 `room` 身份围栏，防止旧连接替玩家扣费：

```go
// 成局服务开房：按值冻结当期单价与时长规则，同房号重试幂等、换名单拒绝
func openRaid(ctx context.Context, registry *app.Registry, client nest.Client, catalog *configdata.Store,
	raidUnique int64, players [survival.Seats]int64) (int64, error) {
	rules, err := survival.CaptureRules(catalog.Current())
	if err != nil {
		return 0, err
	}
	raidID, err := roomlogic.EntityID(raidUnique)
	if err != nil {
		return 0, err
	}
	rooms, err := roomentity.LifecycleFromRegistry(registry)
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, raidUnique); err != nil {
		return 0, err
	}
	return raidID, syncsender.NewSurvivalExtractionSender(client).Sync_SurvivalInit(ctx, raidID, players, rules)
}

// 已鉴权入口：玩家先经 RoomJoin / RoomReconnect 入座 → 付费入场 → 移动采集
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
	// MultiSync 同时锁 Room 与 Player：扣入场费并置 Joined，重放不重复扣费也不复活
	if err := s.MultiSync_SurvivalEnter(ctx, playerID, raidID, v.Self.Epoch, connection); err != nil {
		return survival.Receipt{}, err
	}
	move := survival.Command{Seq: v.Self.NextSeq, Epoch: v.Self.Epoch, Kind: "move", A: 1}
	if _, err := s.Sync_SurvivalCommand(ctx, raidID, playerID, connection, move); err != nil {
		return survival.Receipt{}, err
	}
	gather := survival.Command{Seq: move.Seq + 1, Epoch: move.Epoch, Kind: "gather", A: 0}
	return s.Sync_SurvivalCommand(ctx, raidID, playerID, connection, gather)
}

// 个人撤离完成（或死亡）后兑付：按封存清单与冻结单价入钱包、药剂按件入背包
func claim(ctx context.Context, client nest.Client, playerID, raidID int64) (int64, error) {
	return syncsender.NewSurvivalExtractionSender(client).MultiSync_SurvivalClaim(ctx, playerID, raidID)
}
```

### 命令协议与核心源码导航

| `Kind` | `A` | `B` | 规则要点 |
| --- | --- | --- | --- |
| `move` | 目标区域 `0..3` | `0` | 仅可相邻移动，带冷却；移动打断撤离读条 |
| `gather` | 资源索引 `0..2` | `0` | 须位于对应产区 `A+1`，背包满则拒绝 |
| `loot` | 死亡席位 `0..3` | 物资索引 `0..3` | 多人并发抢同一件掉落仅一人成功 |
| `craft` / `cancel_craft` | `0` | `0` | 制作预扣原料且继续占背包格位，取消幂等退料 |
| `extract` / `cancel_extract` / `heal` | `0` | `0` | 仅安全区可读条撤离，读条完成即封存清单可独立兑付 |

> **核心源码阅读顺序**：[rules.go](../../scripts/testdata/survival-extraction/rules.go.txt)（配置与单价冻结）→ [state.go](../../scripts/testdata/survival-extraction/state.go.txt)（物资守恒账与最早期限）→ [match.go](../../scripts/testdata/survival-extraction/match.go.txt)（局内命令与期限结算顺序）→ [handlers.go](../../scripts/testdata/survival-extraction/handlers.go.txt)（身份围栏、入场与兑付事务）→ [timer_handlers.go](../../scripts/testdata/survival-extraction/timer_handlers.go.txt)（单节点定时器回调）。

### 单定时器节点驱动多类期限

探险内同时存在 4 类期限（探险硬结束、下次环境伤害、各席制作完成、各席撤离完成），只用一个实体定时器节点始终指向其中最早时刻，避免多节点竞态：

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as Room DAO (SurvivalState)
    participant T as 单实体定时器节点
    C->>N: 移动 / 采集 / 制作 / 读条撤离 / 抢包
    N->>R: 过身份围栏 → 校验未越最早期限 → 局部副本演算与物资守恒校验
    N->>T: RemoveTimer 旧节点 → NewTimerAt 登记新最早期限
    N-->>C: 返回命令回执
    T->>N: 到期投递 Tick（核对节点 ID + 原期限）
    N->>R: 1.结算到期制作与撤离 → 2.判定硬结束 → 3.野外扣一次环境伤害
    N->>T: 若探险未结，登记下一最早期限
```

## 3. 一致性、容灾与扩展要点

1. **严格的物资守恒校验与防爆包**：每次状态解码与修改后由 `Validate` 核对全图守恒账：`资源点剩余 + 全部背包 + 全部死亡掉落 + 封存清单 + 在途制作占用 + 已消耗原料 == 初始资源 + 已入场初始物资`（药剂存量 + 已使用 == 制作完成数），杜绝刷物品或凭空消失。制作在途期间原料继续占住背包格位，防止玩家先腾空采满再取消制作/死亡退料撑爆背包。
2. **硬结束与离线伤害边界**：
   - 最早期限到达但 Tick 尚未提交时，新命令一律拒绝，防止玩家操作越过待结算的死亡或撤离。
   - 离线期间到期的定时器在冷加载后**仅补触发一次**（框架不追帧）。回调在这次触发里结算所有已到期的制作与撤离（先于结束判定），若已过硬结束时刻则在场玩家死亡（结束时刻永不因停机延长），未结束则野外玩家仅扣一次环境伤害，避免离线期间连续扣血或靠断线停表。
3. **单一 `configdata.Store` 避免顶掉道具表**：兑付时 `Bag().Add(MedkitItem, n)` 依赖进程已装载的 `configs/data` 道具表。自定义 `survival_rules` 必须注册到工程同一个 `configdata.Store` 中统一加载；若另开独立 Store 加载会把工程道具表顶掉，导致兑付报 `bag_item_invalid`。
4. **原子兑付、背包满回滚与隐私裁剪**：
   - 撤离完成后局内背包清空并写入不可变的 `Extracted` 封存清单。`MultiSync_SurvivalClaim` 同时锁 `Player` 与 `Room`，将材料按冻结单价兑成金币（`Wallet().Add`）、药剂按件入包（`Bag().Add`）并置 `Claimed`。若背包药水达到单种上限（道具表默认 99）报 `bag_stack_full`，整笔事务回滚（金币也不到账），玩家清理背包后可安全重试。
   - `SurvivalView` 仅向本人暴露自己的背包、制作/撤离进度与封存清单，对队友裁剪这些私有字段；死亡掉落公开可见。
5. **席位代际围栏与重启续局**：与塔防一致，新命令（含首次付费入场）经 `Room().Authorize` 强制在线，重放与查回执经 `Room().Member` 允许断线读取。进程重启后 `room` 在线状态清空，玩家需调用 `RoomReconnect` 换新代际后才可继续下达新命令，且重启前旧连接的历史回执可通过 `Sync_SurvivalReceipt` 按当前代际查询。
6. **房间号与测试时钟注意**：正式开房必须用 `id-gen` 分配唯一房号并经 lifecycle `GetOrCreate` 建出实体，切勿删档复用同号（会绕过入场/兑付账本）。另外，`Room` 的 `TimerDriver` 为包级驱动变量，若同一测试进程串联多套房间玩法测试，应按 `-run` 分开执行以免自定义测试时钟相互污染。

## 4. 框架边界（业务需自补项）

- **空间、战斗与反作弊**：示例仅以 4 个抽象相邻区域演示移动冷却与共享采集，开放世界地图、Block AOI 视野、物理移动/命中判定、PvP 与队友伤害、完整 Skill Host 需按项目玩法接入。
- **局外仓库与装备带入带出**：示例将基础材料兑成金币、仅药剂进背包；带入装备耐久/保险、局外逐件大仓库、自动结算与长期探险归档需业务自行建模。
- **成局唯一性与跨服扩展**：“玩家同时只能在一局”的约束、匹配与中途补位、真实客户端与公网鉴权、连接断开订阅注册、跨 SID 兑付（走 Remote / Saga）及权威高可用均需项目补齐。
- **存储规模与压测**：单局整段 JSON（上限 256 KiB）与每席 128 条回执上限适用于常规短局；更长对局或大背包体量需调整分片/归档策略，并在上线前做目标规模并发压测。

## 5. 运行端到端示例

默认离线模式（无外部依赖，验证配置冻结、物资守恒、并发付费入场与抢资源/抢包、制作取消与读条打断、原子兑付回滚、断线代际围栏、Robot TCP 闭环及 `room` / `wallet` / `bag` / `enter` 模块自检）：

```bash
bash scripts/test-survival-extraction-generated.sh
# 成功后保留生成的工程以便阅读
ROOST_SURVIVAL_EXTRACTION_KEEP=1 bash scripts/test-survival-extraction-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证制作与撤离读条双双在途时 SIGKILL 后从未投影 WAL 恢复、冷加载驱动自动补触发一次且野外仅扣一次血、全员断线重连换代际完成撤离，以及跨进程金币与药水兑付防重）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_SURVIVAL_EXTRACTION_REAL=1 bash scripts/test-survival-extraction-generated.sh
```
