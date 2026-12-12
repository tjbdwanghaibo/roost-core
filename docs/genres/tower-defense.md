# 合作塔防实战指南

四人共守一座基地：**准备时商量钱怎么花、塔放哪里；开波后由服务器决定哪只怪被击杀、哪只漏进基地。** 现有示例是“准备期建塔、战斗期自动守波”。另一类合作塔防允许玩家在怪物行进时放技能或改变布局；它复用同一个权威房间，但需要额外处理输入生效时机、在途怪物和四名玩家看到的结果。

快速生成并保留一套可编译的合作塔防示例工程：

```bash
ROOST_TOWER_DEFENSE_KEEP=1 bash scripts/test-tower-defense-generated.sh
```

完整参考应用见 [game-demo](../../demo/README.md)；如果希望对比“局内带出物资兑付”的双经济域房间模型，见 [合作生存撤离实战指南](survival-extraction.md)。

## 1. 架构与领域建模

### 模式一：准备期共建，开波后自动守（可运行示例）

| 玩家遇到的问题 | 示例中由谁裁决 | 哪些不是框架默认规则 |
| --- | --- | --- |
| 两人同时造最后一座塔，钱够谁用？ | [`room`](../../modules/room/README.md) 认席位和当前连接；[塔防命令](../../scripts/testdata/tower-defense/match.go.txt)在同一个房间内串行检查空格、共享余额和通路，再一起确认塔、扣款与回执。第二个请求若不再满足条件，不扣钱、不占格。 | **团队出钱，个人管塔**：只有塔主能升级或出售。按人限额、预算预留、投票拆塔要另订；串行处理本身不会阻止一个队员合法花光钱。 |
| 能不能把所有入口封死？ | [棋盘与寻路](../../scripts/testdata/tower-defense/state.go.txt)用固定邻格顺序搜索 5×5 棋盘。造塔会改变通路；入口 0 到基地 24 不可达就拒绝。 | 自由摆塔才需要这项检查。固定路线、预设塔位的地图只要保证塔位不侵占路线，无须每次建塔都重算怪物路径。 |
| 怪已经到了基地格，塔这一步还能救吗？ | 全员准备或准备期限到即开波。[`fightStep`](../../scripts/testdata/tower-defense/match.go.txt)先按地格顺序让塔攻击射程内沿路走得最远的活怪，同进度按怪物索引决胜；再让活怪前进，已站在终点的活怪才伤害基地。因此这一步先击杀，就不会再漏怪。 | 这套先后顺序是玩法规则，不是动画先播哪一个。开波后不收建塔、售塔或施法命令，也不是预先算完整波、只等客户端播完。 |
| 队友掉线，塔和收益怎么办？ | 玩家掉线不撤塔；房间在内存中继续按[实体定时器](../../scripts/testdata/tower-defense/timer_handlers.go.txt)推进，冷加载只补到期的一步。重连读房间当前波次、怪物进度和基地血量。终局在[领奖事务](../../scripts/testdata/tower-defense/handlers.go.txt)中给各席各领一次。 | 杀怪增加的是团队局内金；终局发的是按胜负确定的个人奖励，不是把剩余团队金均分。掉线补位、他人接管塔权也不是已有功能。 |

### 模式二：战斗中主动干预（接入方案）

**例：一只怪离基地只剩一步，队友按下减速。** 实时操作不一定需要战中改路。可以先保留自动守波的地图和波次，只加入这一种会改变战果的输入：

1. **定哪一步生效。** 客户端发目标与技能意图，不发“怪已减速”。房间核对席位、波次、行动序号、资源和冷却，分配生效步。可约定“收本步输入 → 应用减速 → 塔攻击 → 怪物移动与漏怪判定”；已提交的步不因晚包倒回去。若命令生效前目标已死，是否扣费要明确；重复包不能再次扣费或延长效果。
2. **让减速真的影响进度。** 当前示例每步沿路径前进一格，没有速度或技能状态。业务要保存怪物身份、移动进度及效果到期步，定义减速怎样改变下一次移动、两人同时施放时刷新还是叠加。可参考 Core 的[状态持续与刷新测试](../../gameplay/skill/status_test.go)，但让效果作用到本房间怪物、与扣费一起提交，是塔防宿主要做的工作。
3. **让四人看到同一个结果。** 命令回执告诉施法者是否受理；已提交的生效步、目标、效果与基地血量才是全队依据。客户端插值只管画面。现有 [`TowerView`](../../scripts/testdata/tower-defense/state.go.txt) 是按需读取的当前视图，不是实时广播。扩展可参考[房间同步组示例](../../scripts/testdata/party-room/sync_group.go.txt)：入房或重连先发完整状态，再接后续变化；缺步时按当前波次和步号重新对齐，不靠补播特效重算扣血。

**若还允许战中造塔**，在自由摆塔地图上，入口仍能到基地不代表半路上的每只怪都能到。提交建造前，按怪物当前所在位置检查剩余通路，定义占用格和转弯途中能否落塔；通过后一起更新塔、共享金币和路径版本。旧路径上的 `Step` 是索引，不是坐标，不能直接套到新路径上，否则怪会瞬移。固定路线加主动技能的版本不必承担这套改道逻辑。

**分开验收：** [示例规则测试](../../scripts/testdata/tower-defense/rules_test.go.txt)覆盖堵路、相同状态守波结果一致和冷加载单步推进；[房间业务用例](../../scripts/testdata/tower-defense/gameplay_test.go.txt)覆盖抢格重试、拒绝卖队友的塔、回滚及并发领奖。实时版应另外测：减速恰好赶上或错过移动那一步、两人同时减速、重连后四端怪物与基地状态一致；若支持战中改路，再测一座塔切断在途怪物到基地的最后一条路时是否整笔拒绝。现有示例不是这些实时链路的验收。

### 现有示例的实体与调用关系

合作塔防采用**单房间服务器权威架构**：地图地格、防御塔、BFS 路径、怪物、基地血量、共享金币以及各席命令回执全部收口在 `room` 模块的 `Room` 实体内，由 Nest 单实体锁串行裁决；永久金币与建档状态留在各玩家自己的 `Player` 实体上，仅在终局领奖时通过多实体事务完成跨实体发奖。

```mermaid
flowchart LR
    C[已鉴权玩家请求\n+ Session ConnectionKey] --> S[生成 Sender]
    S --> N[Nest 按锁档排序加锁]
    N --> R[Room Entity / World 锁档\nroom 席位与代际 / TowerState / 路径与波次]
    R --> F[局部副本校验\n扣共享金币 + BFS 路径可达性]
    F --> T[Room 实体定时器\n准备到期开波 / 战斗步进]
    N -->|终局 MultiSync_TowerClaim| P[Player Entity\nenter 建档 + wallet 永久金币]
    R --> W[WAL 提交 async → Mongo 投影]
    W --> V[业务只读视图 View\n裁剪命令账本]
    V --> C
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 永久金币与建档状态 | `wallet` + `enter` 模块（`PlayerDao`） | 局内共享金币与永久金币隔离，仅在终局领奖时 `Wallet().Add` 跨过去 |
| 席位、代际（Epoch）、连接与在线 | `room` 模块（`RoomDao.Seats` / `EpochSeed` / `Online`） | `RoomJoin` 入座、`RoomReconnect` CAS 换代际、`RoomDisconnect` 断线；在线状态不落库 |
| 塔防棋盘、共享金币、波次、各席账本 | `RoomDao.TowerState` / `TowerWakeTimer`（`dao:"nosync"`） | 复用 `room` 模块的 `Room`（已属 `EntityCategoryWorld`），与 `Player` 锁序固定 |
| 名单准入拦截 | Room 上 `//roost:listen` 监听 `event.RoomJoining` | 塔防房仅放行名单成员（`room_not_member`），普通房放行以兼容 `room` 模块自检 |
| 准备期限与战斗步进 | `Room` 实体定时器（`roost add timer --entity Room`） | 每次推进替换节点 ID，回调核对节点 ID 与原期限 |
| 关卡与建造数值配置 | `configdata` Store / Snapshot | 开房时按值捕获 `Rules` 快照冻结进房间，热更仅影响新开房间 |

## 2. 模块复用与核心实现

标准起盘命令直接复用房间、钱包与建档模块，只手写塔防规则、BFS 路径、定时器回调与领奖逻辑：

```bash
roost project new tower-defense-practice -module example.com/tower-defense-practice -template game
roost module add room wallet enter
roost add timer --entity Room
```

关键工程配置：
- 在 `db/def/room.go` 的 `RoomDao` 末尾追加 ``TowerState string `store:"tower_state" dao:"nosync"` `` 与 ``TowerWakeTimer int64 `store:"tower_wake_timer" dao:"nosync"` ``，无需修改 `Room` 实体分类（`room` 模块已声明为 `EntityCategoryWorld`）。
- 在 `game/entities/room/tower.go` 用 `//roost:listen` 监听 `event.RoomJoining` 实现名单拦截，且对非塔防普通房直接放行（避免破坏 `roost module verify room` 自检）。
- 业务 handler 锁接口命名为 `ITowerRoomEntity` / `ITowerPlayerEntity`（含 `Entity` 后缀供 Nest 生成器自动识别），其中视图与回执查询声明 `durability=memory`，写接口用缺省 `async` + `rollback=undo`。

```go
//roost:nest rollback=undo
func handlerTowerInit(m ITowerRoomEntity, ids [tower.Seats]int64, r tower.Rules, nowUnixMilli int64) error

//roost:nest rollback=undo
func handlerTowerCommand(m ITowerRoomEntity, playerID int64, connection string, c tower.Command, nowUnixMilli int64) (tower.Receipt, error)

//roost:nest rollback=undo
func handlerTowerClaim(p ITowerPlayerEntity, m ITowerRoomEntity) (int64, error)
```

### 开房、建塔准备与领奖调用链

房间号由服务端通过 `id-gen` 分配并走 lifecycle `GetOrCreate`（避免直接 `Create` 误复用删过档的 ID），业务时间由生成包装自动从 `fctx.NowMilli()` 注入：

```go
// 开房：在 Sync_TowerInit 同一事务中调 Room().Open 与写入名单、冻结配置
func openRoom(ctx context.Context, registry *app.Registry, client nest.Client, catalog *configdata.Store,
	roomUnique int64, players [tower.Seats]int64) (int64, error) {
	rules, err := tower.CaptureRules(catalog.Current())
	if err != nil {
		return 0, err
	}
	roomID, err := roomlogic.EntityID(roomUnique)
	if err != nil {
		return 0, err
	}
	rooms, err := roomentity.LifecycleFromRegistry(registry)
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, roomUnique); err != nil {
		return 0, err
	}
	return roomID, syncsender.NewTowerDefenseSender(client).Sync_TowerInit(ctx, roomID, players, rules)
}

// 建塔与准备：playerID 与 connection 必须取自服务端 Session，公网请求仅传地格
func buildAndReady(ctx context.Context, client nest.Client, session gateway.Session, roomID int64, cell int) (tower.Receipt, error) {
	playerID := session.Principal().PlayerID
	connection, err := roomlogic.ConnectionKey(session)
	if err != nil {
		return tower.Receipt{}, err
	}
	s := syncsender.NewTowerDefenseSender(client)
	v, err := s.Sync_TowerView(ctx, roomID, playerID, connection)
	if err != nil {
		return tower.Receipt{}, err
	}
	build := tower.Command{Seq: v.Self.NextSeq, Epoch: v.Self.Epoch, Round: v.Round, Kind: "build", A: cell}
	if _, err := s.Sync_TowerCommand(ctx, roomID, playerID, connection, build); err != nil {
		return tower.Receipt{}, err
	}
	ready := tower.Command{Seq: build.Seq + 1, Epoch: v.Self.Epoch, Round: v.Round, Kind: "ready"}
	return s.Sync_TowerCommand(ctx, roomID, playerID, connection, ready)
}

// 终局领奖：服务器按团队终态推导金额（胜 70 / 负 0），重试只返回同一金额
func claim(ctx context.Context, client nest.Client, playerID, roomID int64) (int64, error) {
	return syncsender.NewTowerDefenseSender(client).MultiSync_TowerClaim(ctx, playerID, roomID)
}
```

### 命令协议与核心源码导航

客户端命令仅携带动作类型与定位参数，费用、伤害、坐标、胜负与奖励一律由服务器推导：

| `Kind` | `A` | `B` | 说明 |
| --- | --- | --- | --- |
| `build` | 空地格 `1..23` | `0` | 入口 0、基地 24 禁建；试放后确认通路尚在，再扣共享金币 |
| `upgrade` / `sell` | 地格号 | 期望当前塔等级 | 仅塔主可操作，防止按旧等级误升或重复出售 |
| `ready` | `0` | `0` | 已准备席位锁定不能再改塔；全员准备立即开波 |

> **核心源码阅读顺序**：[rules.go](../../scripts/testdata/tower-defense/rules.go.txt)（配置快照）→ [state.go](../../scripts/testdata/tower-defense/state.go.txt)（棋盘、BFS 与视图裁剪）→ [match.go](../../scripts/testdata/tower-defense/match.go.txt)（命令序号与波次步进）→ [handlers.go](../../scripts/testdata/tower-defense/handlers.go.txt)（身份围栏与多实体领奖）→ [room_roster.go](../../scripts/testdata/tower-defense/room_roster.go.txt) & [timer_handlers.go](../../scripts/testdata/tower-defense/timer_handlers.go.txt)（名单监听与定时器回调）。

### 战斗步进与实体定时器循环

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as Room DAO (Seats + TowerState)
    participant T as 实体定时器
    C->>N: Sync_TowerCommand(roomID, playerID, conn, cmd)
    N->>R: 过身份围栏 → 局部副本扣共享金 + BFS 校验
    N->>R: 写回状态与回执（全员 ready 则立即开波）
    N->>T: RemoveTimer 旧节点 → NewTimerAt 登记新期限
    N-->>C: 返回回执
    T->>N: 到期投递 Tick（核对节点 ID + 原期限）
    N->>R: 塔按固定序攻击 → 活怪前进 / 撞基地 → 登记下一步期限
```

## 3. 一致性、容灾与扩展要点

1. **席位身份围栏的双分支设计**：

   | 请求类型 | `room` 核对方式 | 是否要求在线 |
   | --- | --- | --- |
   | 新命令（建塔/升级/出售/准备） | `Room().Authorize(player, Epoch, connection)` | 是 |
   | 已有回执重放、`Sync_TowerReceipt` 查询 | `Room().Member(player, Epoch)` + 核对席位连接 | 否 |

   重放与查回执不要求在线，使进程重启后全员处于断线状态时原连接仍能安全取回历史回执，同时阻断旧连接/旧代际冒充操作（统一返回 `room_stale_epoch`）。`connection` 必须由接入层经 `room.ConnectionKey(session)` 提取，绝不能信任客户端上送字段。
2. **局部副本防堵路与防重放**：建造在局部副本上试放，用广度优先搜索（BFS）确认入口到基地仍可达才扣款；升级只校验塔主、等级与余额，出售按已付成本的一半返还并重算通路。失败则丢弃副本、零写入；写后故障则由 Nest `rollback=undo` 把共享金币、塔、路径与定时器节点一并回滚。每席按单调递增 `Seq` 记账（示例上限 128 条，满后拒新不淘汰旧），重试超时请求必须原样重发旧 `Seq` 或调 `Sync_TowerReceipt` 查询，绝不换新序号。
3. **重启断线与波次推进解耦**：`room` 模块的在线状态不落盘，进程崩溃恢复后全员断线，玩家需携带上次确认的代际调 `RoomReconnect` 重新上线；但房间波次推进不依赖玩家在线，已有防御仍按定时器照常作战。
4. **离线定时器不追帧**：实体不在内存期间到期的定时器在冷加载后仅触发一次。本方案据此每次触发只开波或推进战斗一步，下一期限从实际触发时间起算；若玩法要求准点推进，需保持活跃房间常驻内存，或由回调基于 `Fire` 信息自行做有界补算。
5. **终局多实体领奖防重**：`MultiSync_TowerClaim(player, room)` 同时锁定 `Player` 与 `Room`，校验权威终态与 `Enter().Built()`，在同一事务中调用 `Wallet().Add` 并置位房间上该席的 `Claimed` 标志。长期防重依赖 `Claimed` 而非 `wallet` 短期去重窗；若玩家归属不同 SID，需改为 Remote / Saga 原服协作。
6. **DAO 与业务 JSON 格式兼容**：`TowerState` / `TowerWakeTimer` 的 `store` 键映射到 Mongo 字段，重命名字段时必须保留原键；升级业务 JSON `Schema` 或修改 `store` 键前需执行离线迁移（见 [Schema 迁移](../operations/schema-migration.md)）。

## 4. 框架边界（业务需自补项）

- **成局与唯一性约束**：“一名玩家同时只能在一个房间”这类全局唯一性需由匹配/成局服务控制（参考 [service/match](../../service/match)），示例未包含匹配、中途补位与会话票签发。
- **合作交互与玩法深度**：防恶意消耗共享资金、投票拆塔、多路导航与动态改道、Boss 技能与状态效果、完整 Skill Host、实时战斗状态广播（当前采用按需读视图或按需接入 `self_sync`）。
- **运营与跨服扩展**：单房间状态整段 JSON（上限 256 KiB）与每席 128 条回执账本需按实际局时设计归档/清理；自动派奖、跨 SID 奖励、权威进程 HA 均需业务补齐。
- **公网联调与压测**：真实客户端引擎、公网鉴权、连接断开自动订阅注册（`NewRoomPresence`）及目标并发房间数下的吞吐/延迟压测需上线前独立完成。

## 5. 运行端到端示例（准备期建塔、自动守波）

默认离线模式（无外部依赖，验证配置热更、BFS 路径、并发抢格与回滚、断线重连与代际围栏、合作胜负与并发领奖、Robot TCP 闭环及 `room` / `wallet` / `enter` 模块自检）：

```bash
bash scripts/test-tower-defense-generated.sh
# 成功后保留生成的工程以便阅读
ROOST_TOWER_DEFENSE_KEEP=1 bash scripts/test-tower-defense-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证波次进行中 SIGKILL 后从未投影 WAL 恢复怪物血量/路径/席位代际、驱动循环冷加载自动补触发一次且不追帧，以及跨进程领奖防重）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_TOWER_DEFENSE_REAL=1 bash scripts/test-tower-defense-generated.sh
```
