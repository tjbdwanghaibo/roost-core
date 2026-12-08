# SLG 实战指南

SLG 后端的核心挑战是三件事：长周期定时队列（建造、研究、行军、离线收益）、多人高频争抢同一世界对象（抢地与驻守），以及跨服联盟协作与赛季活动结算。本指南给出基于 Roost 的领域拆分、事务与容灾方案，以及可直接运行的工程入口。

快速生成并保留一套可编译的 SLG 示例工程：

```bash
ROOST_SLG_KEEP=1 bash scripts/test-slg-generated.sh
```

建筑数值、兵种克制、战斗公式与赛季规则由游戏项目自行定义。如果你希望先看包含登录、副本、联盟与压测机器人的完整参考工程，见 [game-demo](../../demo/README.md)。

## 1. 架构与领域建模

在 SLG 中，**Player 固定绑定在所属逻辑服（SID）**，不随联盟或国战动态迁服；世界地块独立建为低锁档 Entity；跨服联盟与活动协调则拆到 Remote 托管实体与独立服务中，避免单服事务横跨网络。

```mermaid
flowchart LR
    C[客户端请求] --> S[生成 Sender]
    S --> N[Nest 按锁档排序加锁]
    N --> P[Player Entity\n城建 / 研究 / 钱包 / 永久回执]
    N --> T[Tile Entity / World 锁档\n归属 / 坐标权威]
    P --> E[EntityTimer 驱动\n建造 / 研究 / 行军 / 离线补算]
    P --> W[WAL 提交 → Mongo 投影]
    W --> I[Interest / Block AOI\n关系视野 + Profile 白名单]
    I --> C
    P <--> A[AllianceAuthority / Remote\n成员 / 贡献意图 / 冻结]
    A --> ACT[Activity 协调器\n阶段屏障 / 奖励义务派发]
    ACT -.->|pipelined 到账| P
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 玩家金币 | `wallet` 模块（`PlayerDao.Wallet`） | 建造、研究、抢地扣费与取消退款走 `Wallet().Add`，由业务事实防重 |
| 建造 / 研究 / 行军队列与期限 | `Player` + 持久实体定时器（`roost add timer`） | 扣费、待建节点与定时器期限在同一事务提交，无独立内存调度器 |
| 跨服活动永久到账回执 | `PlayerDao.SLGReceipts`（`dao:"nosync"`） | 长期幂等记录活动身份 → 金额，不依赖 `wallet` 短期 128 条回执窗口 |
| 大地图地块归属 | 独立 `Tile` Entity（`EntityCategoryWorld`） | 锁档低于 `Player`（`EntityCategoryPlayer`），多人并发抢同一地块绝不死锁 |
| 跨服联盟权威 | `AllianceAuthority`（`remote=managed`、`dbscope=global`） | 靠 Remote owner / lease / fence 控制唯一写者；各 game 侧只读 Mirror |
| 战争迷雾与联盟视野 | `policy.Interest` + Block AOI + Profile 白名单 | 空间与关系来源按对象归并，最后一个来源撤销才退订；AOI 仅作派生索引 |
| 赛季活动进度与派奖协调 | `service/activity` 协调器 + 原服义务账本 | 协调器管阶段与投递令牌；原服持久化义务清单，再异步安全到账 |

## 2. 模块复用与核心实现

建议按“优先复用标准模块，只手写核心玩法逻辑”的方式组装工程：

```bash
roost project new slg-practice -module example.com/slg-practice -template game
roost module add wallet
roost add timer --entity Player
roost add entity Tile -category world && roost add dao Tile --entity Tile
# 需要跨服联盟权威时再添加 Remote 托管实体
roost add mod remote_entity -service game
roost add entity AllianceAuthority -remote managed && roost add dao AllianceAuthority --entity AllianceAuthority
```

关键工程配置：
- `db/def/player.go` 在 `PlayerDao` 末尾追加建造/研究/行军队列字段及永久到账回执 ``SLGReceipts string `store:"slg_receipts" dao:"nosync"` ``（金币归 `wallet`，不另建字段）。
- `Tile` 建的时候用 `-category world` 放进 `entity.EntityCategoryWorld`，使抢地多实体事务固定先锁 `Tile` 再锁 `Player`（锁档顺序见 [category_order.go](../../framework/entity/category_order.go)）。
- `AllianceAuthority` 建的时候用 `-remote managed`：`game/entities/alliance_authority/entity.go` 声明 `category=entity.EntityCategoryRemote remote=managed` 并嵌入 `*entity.RemoteEntityBase`，随后 `roost add dao` 给它写的 `db/def/alliance_authority.go` 不带 `dbscope=sid`，各服共用一个库（Remote 实体不能挂本地实体定时器）。分类和托管方式写进 EntityID，登记后不能改，所以在 `roost add entity` 时定。

### 建造、研究与抢地事务

Handler 通过 `//roost:nest rollback=undo` 声明自动回滚边界，单实体处理队列、多实体一次性锁定玩家与地块：

```go
//roost:nest rollback=undo
func handlerSLGStart(target ISLGEntity, level int64, destination int64) (int64, error)

//roost:nest rollback=undo
func handlerSLGClaimTile(target ISLGEntity, tile ISLGTileEntity) (bool, error)
```

业务入口通过生成的 Sender 驱动 Nest 事务（EntityID 必须使用 `entity.BuildEntityID` 构造的完整 ID，切勿混用账号 ID、裸 PlayerID 与定时器节点 ID）：

```go
// 业务层调用示例：建造、并行研究、取消与多实体抢地
func buildResearchAndClaim(ctx context.Context, client nest.Client, playerEntityID, tileEntityID int64) (bool, error) {
	s := syncsender.NewSlgTasksSender(client)
	// 扣费、记录 pending 队列与登记建造定时器在同一事务提交，返回定时器节点 ID
	timerID, err := s.Sync_SLGStart(ctx, playerEntityID, 1, 501)
	if err != nil {
		return false, err
	}
	// 研究队列是同一 Player 上的另一条独立定时器节点，互不覆盖
	if _, err := s.Sync_SLGResearch(ctx, playerEntityID, 1); err != nil {
		return false, err
	}
	// 取消未完工建造并退款；重复取消幂等，不会重复退款
	if _, err := s.Sync_SLGCancel(ctx, playerEntityID, timerID); err != nil {
		return false, err
	}
	// 玩家与 Tile 同事务：只有抢到归属的一方扣费，原拥有者重放不再扣费
	return s.MultiSync_SLGClaimTile(ctx, playerEntityID, tileEntityID)
}
```

建造到期后，实体定时器驱动会投递 Tick 消息并在同一个 `Player` 锁边界内执行回调：升级建筑、清掉 pending，并调用 `NewTimer` 登记下一段行军。回调期间所有 `NewTimer` / `RemoveTimer` / `Timer` 共享当前 Tick 的调度视图，最外层收尾后才统一向驱动上报新的最早期限，新登记的行军不会被旧期限覆盖（详见 [业务时间与实体定时器](../core/time-and-timers.md)）。

### 跨服联盟活动与原服到账

跨服活动把链路拆成“联盟权威记意图 → 补报协调器 → 阶段冻结 → 原服签收义务 → 原服玩家到账”五段，全程不在实体锁内做网络 I/O：

```mermaid
sequenceDiagram
    participant H as 各原服 Game
    participant A as AllianceAuthority (Remote)
    participant V as 本服 Interest 视野
    participant C as Activity 协调器
    participant R as 原服义务账本
    participant P as 原服 Player (pipelined)
    H->>A: 上报已鉴权战果（角色 + 静态 SID + 战果 ID）
    A->>A: CAS 校验成员并落盘贡献意图
    A->>V: 按已提交权限刷新 alliance 关系视野
    A->>C: ApplyProgress（带窗口与战果身份去重）
    H->>C: 冻结后各服 NotifyPhase，完成后拉取 OwedDispatches
    H->>R: 写不可变原服奖励清单，成功后 AckDispatch
    R->>P: 补发循环调用 Sync_AllianceCredit（pipelined）
```

原服到账 handler（`game/handler/alliance_rewards.go`）必须声明 `durability=pipelined`，保证 fsync 落盘后再回复调用方去标记义务完成：

```go
//roost:nest rollback=undo durability=pipelined
func handlerAllianceCredit(p view.PlayerEntity, sid int32, key activity.Key, amount int64) (int64, error) {
	// 1. 核对玩家原服 SID 与永久回执 SLGReceipts[key]
	// 2. 已存在且金额一致：幂等返回当前余额；金额不一致或错服：直接拒绝
	// 3. 首次到账：在同一事务内 Wallet().Add(amount) 并写入永久回执
}
```

联盟权威读写接口使用 `IAllianceAuthorityEntity`（只读查询声明 `durability=memory`，条件写用业务版本号），完整跨服活动调用骨架如下：

```go
// 补报一条已持久记录的贡献意图：窗口、玩家与战果身份不变，协调器按身份去重
func reportContribution(ctx context.Context, c activity.Coordinator, key activity.Key, player, battleID string) error {
	_, err := c.ApplyProgress(ctx, key, player, battleID, activity.ProgressDelta{Score: 10, Progress: 1})
	return err
}

// 原服补发循环调用：key 与 amount 取自持久义务账本，homeSID 取自本进程配置，绝不来自客户端
func creditObligation(ctx context.Context, client nest.Client, playerEntityID int64, homeSID int32, key activity.Key, amount int64) (int64, error) {
	return syncsender.NewAllianceRewardsSender(client).Sync_AllianceCredit(ctx, playerEntityID, homeSID, key, amount)
}

// Remote 写准入后的业务条件写：expected 为业务版本，不代替 Remote 自身的 lease/fence 校验
func casAlliance(ctx context.Context, client nest.Client, allianceEntityID int64, expected uint64, next string) (string, error) {
	return syncsender.NewAllianceAuthoritySender(client).Sync_AllianceRemoteCAS(ctx, allianceEntityID, expected, next)
}
```

> **锁目标命名约定**：不显式写 `target=` 时，Nest 生成器按参数类型名包含 `Entity` 自动推断锁目标（如 `view.PlayerEntity`、`IAllianceAuthorityEntity`）。若 `roost generate` 报错未识别目标，应调整业务接口命名或注解，不要手改生成的 Sender。

### 核心示例源码导航

保留生成工程后，按以下顺序阅读最容易抓住主干：

| 顺序 | 源码位置 | 关注重点 |
| --- | --- | --- |
| 1 | `game/handler/slg_tasks.go`（[源](../../scripts/testdata/slg/tasks.go.txt)） | 单/多实体 handler 签名、`Wallet().Add` 扣费、抢地事务 |
| 2 | `game/entities/player/timer_handlers.go`（[源](../../scripts/testdata/slg/timer_handlers.go.txt)） | 建造完工接行军、研究独立到期、离线收益封顶补算 |
| 3 | `game/modules/alliance/alliance.go`（[源](../../scripts/testdata/slg/alliance/alliance.go)） | 贡献意图 CAS、补报协调器、阶段冻结与原服义务清单 |
| 4 | `game/handler/alliance_rewards.go`（[源](../../scripts/testdata/slg/alliance_rewards.go.txt)） | `durability=pipelined` 原服到账与 `SLGReceipts` 永久回执 |
| 5 | `game/handler/alliance_authority.go`（[源](../../scripts/testdata/slg/alliance_authority.go.txt)） | Remote 托管联盟权威读写与版本 CAS |
| 6 | `game/modules/alliance/rpc_budget.go`（[源](../../scripts/testdata/slg/alliance/rpc_budget.go)） | 普通 Bus RPC 接收端独立超时预算 `receiverBudget` |

### 其他常见 SLG 玩法参考接法

| SLG 子系统 | 推荐参考路径 | 关键接法 |
| --- | --- | --- |
| 登录与选服绑定 | [玩家接入](../networking/player-access.md)、`demo` `EnterGame` | 账号层校验角色归属 SID，错服返回目标 SID |
| 联盟只读展示与跨服写 | [Remote 与 Mirror](../core/remote-mirror.md)、`modules/alliance` | 写走 owner 路由 RPC 或 Saga，展示读本服 Mirror |
| 玩家间赠礼与补偿 | [Saga 指南](../core/saga.md)、[gift 模块](../../modules/gift/README.md) | 跨服务拆原生步骤 + 补偿，不在持锁期间发 RPC |
| 邮件发奖与充值 | [mailbox](../../modules/mailbox/README.md)、[purchase](../../modules/purchase/README.md) | 预留 → 玩家侧幂等发奖 → 提交三阶段 |
| 技能与战斗计算 | [战斗与空间](../gameplay/combat-and-space.md)、`gameplay/skill/examples/fireball` | 纯计算管线可独立复用；持久战斗状态需自行接入 Nest 回滚 |
| 运维与合服搬迁 | [按 SID 搬服](../operations/player-migration.md)、[Schema 迁移](../operations/schema-migration.md) | 先排空并核对 WAL / 投影，再切机器或改持久键 |

## 3. 一致性、容灾与扩展要点

1. **分清 `async` 与 `pipelined` 的持久时机**：普通建造/抢地用缺省 `async`（写进 WAL 文件即回复，进程崩溃不丢，整机掉电最多丢一个组提交间隔）；像 `AllianceCredit` 这种“回复后外部立刻标记义务完成”的接口必须声明 `durability=pipelined`（等 fsync 落盘才回复）。两者回复时都不保证 Mongo 已投影，不可假设刚回复即可从 Mongo 读到。如果工程配置了非空 `nest.pipelined.allowlist`，记得把对应 handler 列入。
2. **长期幂等靠业务持久事实，不靠短期去重窗**：`wallet.Apply` 只保留最近 128 条带键回执，超窗重投会重复发钱。跨服活动到账必须在 `Player` 上写永久回执并使用 `Wallet().Add`；协调器 `ApplyProgress` 的去重仅在 `ReservationTTL`（默认 30 分钟）内有效，补报截止必须与协调器配置对齐，超时意图转人工对账。
3. **离线定时器不追帧**：离线实体不会被准点唤醒，冷加载后到期节点只补触发一次。离线资源产出必须在回调里基于 `Fire.Deadline` / `Fire.Now` / `Fire.Interval` 自己做封顶补算（例如单次最多补 10 期、库存设上限）。回调内严禁直接修改底层节点 map 或发同步 Nest 请求（handler 内调 Nest 会触发 `ErrSyncInHandler` / `ErrAsyncInHandler`）。
4. **Remote 实体装配与交接**：自建装配时，Remote 存储与 DataEngine 投影必须绑定同一张逻辑库名映射，否则返回 `dataengine.ErrDatabaseMapNotBound`。从共享模式交接所有权时，需先 `LeaveRemoteSharedMode` 再 `TransferRemoteOwnership`，否则共享模式下的旧节点仍可写入；交接后旧 owner 的写入会被 fence 拒绝（`entity.ErrRemoteFenced`），而交接前已准入的请求仍可能完成，接收方须靠永久回执防重。
5. **战争迷雾视野是交集，不是并集**：空间 AOI 来源与关系来源叠加后得到的是**并集**。要实现“在范围内且（同盟或侦察有效）”，应先在业务层算出授权集合，再经 `DefineRelationView` / `AttachView` / `SetViewMembers` 发布，敏感字段必须通过 Profile 白名单提前过滤（已发给客户端的信息无法撤回）。权限读取失败时保持 `HoldSession` 暂停发布；常规高频刷新不必每次 Hold，避免触发全量重发。
6. **普通 Bus RPC 不传播调用方 Deadline**：普通 `dispatchRpc` 使用接收端基础 context，只在 Bus 停止时取消。跨服投递的接收端应自行设置处理预算（如 `receiverBudget`），超预算后即使执行成功也不回复成功，交由调用方按原身份重试；需要自动传播 deadline 时选用 JetStream RPC。
7. **长行军与到达事件**：不要每帧把行军坐标写库。将起点、终点与起止时间戳一次性落盘，客户端与读接口按 `now` 线性插值；到达事件交给实体定时器或持久待办触发。

## 4. 框架边界（业务需自补项）

以下能力框架不提供默认实现，项目上线前需按自身规则设计与补齐：

- **SLG 玩法与经济数值**：建筑队列规则、加速策略、兵种行军、战斗公式、迷雾/侦察判定、赛季切换与榜单归档。
- **跨服协作配套服务**：活动贡献意图的持久化与补报组件、常驻的原服奖励补发调度器、义务账本归档，以及服务间鉴权（`FromSid` 仅作总线路由声明，生产需配凭据与 subject ACL）。
- **跨服撤权与高可用策略**：每服 Interest 只管本服会话，跨服撤权传播延迟与通知协议由业务定义；Remote 自动选主后的业务续跑、Player 随联盟跨服迁移均未内置。
- **账本容量治理**：示例中的战果/回执上限（如 128 条）仅作教学约束，正式服需按赛季周期设计分片或归档，不可靠淘汰旧键绕过幂等。
- **生产级验证**：上线前需按目标服规模补齐真实客户端压测、跨机网络分区与支付到发货的端到端演练。

## 5. 运行端到端示例

默认模式（无外部依赖，验证代码生成、建造/研究/抢地多实体事务、锁顺序、`pipelined` 提交语义、Robot 网络闭环及 `wallet` 模块自检）：

```bash
bash scripts/test-slg-generated.sh
# 成功后保留生成的工程以便阅读
ROOST_SLG_KEEP=1 bash scripts/test-slg-generated.sh
```

真实依赖模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集、Redis 与 NATS，串行跑通跨服联盟活动协调器、SIGKILL 后从 WAL 恢复原服到账、Remote 托管实体交接与 RPC 接收端预算）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
export ROOST_DATAENGINE_IT_REDIS_ADDR="127.0.0.1:6379"
export ROOST_DATAENGINE_IT_NATS_URL="nats://127.0.0.1:4222"
ROOST_SLG_REAL=1 bash scripts/test-slg-generated.sh
```

延伸检查空间视野接法可运行 `ROOST_NEST_GAME_RACE=1 bash scripts/perf/nest-game.sh --check-spatial`；通用 DataEngine / Remote 真实集成脚本见 `scripts/test-dataengine-generated.sh` 与 `scripts/test-remote-generated.sh`。
