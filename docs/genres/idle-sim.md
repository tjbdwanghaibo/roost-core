# 放置模拟实战指南

放置模拟经营（多工坊并行生产队列、有界离线收益箱、倍率卡、出售、订单与每日签到）后端最核心的问题是：**如何仅凭服务端业务时钟，在有界离线窗口内安全、确定性地把在线或离线时段一次性积分成产出与收益**。本指南说明如何复用 `enter`、`wallet`、`bag`、`checkin` 四个标准模块，结合业务时间积分与实体定时器落地完整链路。

快速生成并保留一套可编译的放置模拟示例工程：

```bash
ROOST_IDLE_SIM_KEEP=1 bash scripts/test-idle-sim-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果玩法更侧重离线批命令重放与棋盘合成，可对照阅读 [合成休闲实战指南](merge-casual.md)。

## 1. 架构与领域建模

同一玩家的多条工坊队列、原料、仓库、收益箱、金币、宝石与操作回执全部归属按静态 SID 路由的 `Player` 实体。所谓“多工坊并行生产”，是指每个工坊各自消耗同一段业务时间预算，但状态写入仍由 `Player` 的 Nest 单实体锁串行裁决，无需跨服实体或分布式事务。

```mermaid
flowchart LR
    C[客户端命令\nSeq / Kind / 参数] --> S[生成 Sender]
    S --> N[Nest 锁 Player]
    N --> A[按旧离线窗口 Horizon 积分到 now\n结算工坊队列与收益箱]
    A --> E[执行命令并产出 Effect\n金币 wallet / 宝石 bag / 签到 checkin]
    E --> H[留回执并开启新窗口 Horizon\n替换唤醒定时器 IdleWakeTimer]
    H --> W[WAL 提交 async → Mongo 投影]
    W --> R[返回回执 Receipt / 深拷贝视图 View]
    R --> C
    H -. 到期投递 Tick：仅积分不续窗 .-> N
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 建档标记与初始资源 | `enter` 模块 + `event.EnterFirst` 监听 | 初始金币（`wallet`）与初始宝石（`bag`）在首次建档事件同事务发放；建放置存档要求 `Enter().Built()` |
| 金币 | `wallet` 模块（`PlayerDao.Wallet`） | 经 `Wallet().Add` 与存档同事务提交；长期防重由放置 `Seq` 账本保证，金币业务上限读余额判断 |
| 宝石（次要货币） | `bag` 模块（道具表 `GemItem = 1101`） | 加速/倍率卡经 `Bag().Remove` 扣减；进程启动须装载道具表（`configs/data`）供 `ItemRule` 读取 |
| 每日签到奖励 | `checkin` 模块（`PlayerDao.Checkin`） | `daily` 命令同事务调 `Checkin().Claim(now)`，按业务日与连签天数发放，断签归零不补发 |
| 工坊队列、原料、仓库与收益箱 | `PlayerDao.IdleState`（`dao:"nosync"`） | 原始 JSON 含命令回执账本；产品仓库独立管理容量，不混入 `bag` |
| 在线生产唤醒 | `Player` 实体定时器 + `IdleWakeTimer` | `roost add timer --entity Player`；窗口内按设定周期唤醒，加载后不追帧 |
| 配方与经济配置 | `configdata` Store / Snapshot | 放置存档首次初始化时按值捕获并冻结 `Rules`；已有存档不受热更影响 |

## 2. 模块复用与核心实现

标准起盘命令直接装入建档、钱包、背包与签到模块，并启用 `Player` 实体定时器（生产队列与收益积分借鉴 [idle 模块](../../modules/idle/README.md) 的整周期单调游标思路手写）：

```bash
roost project new idle-sim-practice -module example.com/idle-sim-practice -template game
roost module add enter wallet bag checkin
roost add timer --entity Player
```

关键工程配置：
- 在 `db/def/player.go` 的 `PlayerDao` 末尾追加 ``IdleState string `store:"idle_state" dao:"nosync"` `` 与 ``IdleWakeTimer int64 `store:"idle_wake_timer" dao:"nosync"` ``。
- 在 `configs/table/item.csv` 追加宝石行 `1101,宝石,0`，使 `bag` 模块能校验次要货币道具。
- 业务 handler 锁接口 `IIdlePlayerEntity` 嵌入生成的 `view.PlayerEntity` 与 `*playerentity.TimerComponent`。写命令采用缺省 `async` + `rollback=undo`，视图与回执查询采用 `durability=memory`。

```go
//roost:nest rollback=undo
func handlerIdleInit(p IIdlePlayerEntity, nowUnixMilli int64, rules idle.Rules) (idle.View, error)

//roost:nest rollback=undo
func handlerIdleCommand(p IIdlePlayerEntity, c idle.Command, nowUnixMilli int64) (idle.Receipt, error)
```

### 初始化、入队与结果未知恢复

`nowUnixMilli` 由生成代码从 `fctx.NowMilli()` 自动填入；`playerEntityID` 来自已鉴权会话，`Rules` 由服务端捕获。客户端绝不上报工时、产出、余额或离线时长。

```go
// 已鉴权入口：初始化放置存档（已有则原样返回），在 1 号工坊排入 1 号配方
func initAndQueue(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID int64) (idlesim.Receipt, error) {
	rules, err := idlesim.CaptureRules(catalog.Current())
	if err != nil {
		return idlesim.Receipt{}, err
	}
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleInit(ctx, playerEntityID, rules)
	if err != nil {
		return idlesim.Receipt{}, err
	}
	cmd := idlesim.Command{Seq: view.NextSeq, Kind: "queue", Station: 1, Recipe: 1}
	return s.Sync_IdleCommand(ctx, playerEntityID, cmd)
}

// 收取 0 号工坊待领产物并领取收益箱：每步按最新视图递增 Seq
func collectAndClaim(ctx context.Context, client nest.Client, playerEntityID int64) (idlesim.View, error) {
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleView(ctx, playerEntityID)
	if err != nil {
		return idlesim.View{}, err
	}
	for _, kind := range []string{"collect", "claim"} {
		cmd := idlesim.Command{Seq: view.NextSeq, Kind: kind, Station: 0}
		if _, err := s.Sync_IdleCommand(ctx, playerEntityID, cmd); err != nil {
			return idlesim.View{}, err
		}
		if view, err = s.Sync_IdleView(ctx, playerEntityID); err != nil {
			return idlesim.View{}, err
		}
	}
	return view, nil
}

// 提交结果未知时：先查当前视图，已执行则按原 Seq 查回执，未执行则原样重发不换号
func resolveUnknown(ctx context.Context, client nest.Client, playerEntityID int64,
	sent idlesim.Command) (idlesim.Receipt, error) {
	s := syncsender.NewIdleSimSender(client)
	view, err := s.Sync_IdleView(ctx, playerEntityID)
	if err != nil {
		return idlesim.Receipt{}, err
	}
	if sent.Seq < view.NextSeq {
		return s.Sync_IdleReceipt(ctx, playerEntityID, sent.Seq)
	}
	return s.Sync_IdleCommand(ctx, playerEntityID, sent)
}
```

### 支持的命令与核心源码导航

| `Kind` | 关键参数 | 说明 |
| --- | --- | --- |
| `queue` / `cancel` | `Station`、`Recipe` / `JobID` | `queue` 入队立即预扣原料并冻结工时；`cancel` 仅退未开工任务（`JobID` 即入队 `Seq`） |
| `collect` / `sell` / `buy` | `Station` / `Recipe`、`Count` | 待领产物需 `collect` 入仓后才能 `sell` 或交付订单；`buy` 用金币购原料 |
| `upgrade` / `income_upgrade` / `boost` | `Station` | 升级或买倍率卡前先按旧倍率结算时间；工坊升级仅影响后续入队任务 |
| `claim` / `daily` / `order` / `settle` | 无 | 领取收益箱、经 `checkin` 签领每日奖励、交订单、或显式结算并开启新窗口 |

> **核心源码阅读顺序**：[rules.go](../../scripts/testdata/idle-sim/rules.go.txt)（配置冻结）→ [state.go](../../scripts/testdata/idle-sim/state.go.txt)（`LastAt`/`Horizon` 与视图深拷贝）→ [production.go](../../scripts/testdata/idle-sim/production.go.txt)（区间积分 `Advance` 与命令裁决 `Apply`）→ [handlers.go](../../scripts/testdata/idle-sim/handlers.go.txt)（`Effect` 与模块事务联动）→ [first_enter.go](../../scripts/testdata/idle-sim/first_enter.go.txt) & [timer_handlers.go](../../scripts/testdata/idle-sim/timer_handlers.go.txt)（建档初始资产与唤醒回调）。

### 有界时间积分公式与唤醒机制

```mermaid
sequenceDiagram
    participant C as 客户端命令
    participant N as Nest
    participant P as Player DAO
    participant T as 实体定时器
    C->>N: Sync_IdleCommand(Seq, Kind)
    N->>P: Advance(now)：在 [LastAt, min(now, Horizon)] 一次积分
    N->>P: 执行命令并联动 wallet / bag / checkin，开启新 Horizon
    N->>T: RemoveTimer 旧节点 → NewTimerAt(min(Horizon, now + Tick))
    N-->>C: 返回回执 Receipt
    T->>N: 到期投递 Tick（核对节点 ID 与原期限）
    N->>P: Advance(now)：仅积分不延长 Horizon，窗口内续排下一次
```

系统用两个服务端时间戳界定收益边界：`LastAt`（已结算到的时刻）和 `Horizon`（允许累计收益的截止时刻，等于最后一条**有效新命令**时刻加离线窗口时长）。

1. **区间一次积分**：令 `a = LastAt`，`b = min(now, Horizon)`。当 `b > a` 时，本段有效工作量为普通时长 `b - a` 加上倍率覆盖时段 `max(0, min(b, BoostUntil) - a)`。各工坊独立消耗该工作量预算；收益箱按 `(旧余数 + 工作量 × 收入等级) / IncomePeriod` 累加，商进收益箱、余数留给下一段。
2. **绝不逐秒追帧**：每个工坊队列长度有界（示例 4 个在途任务），一次 `Advance(now)` 即可把任意长离线时段积分到 `Horizon`；即使离线一年，也不会在加载时运行逐秒循环。`LastAt` 推进到 `now` 后，超过窗口被丢弃的时间无法靠重复 `settle` 找回。
3. **满载截断与停表**：收益箱满时丢弃溢出与余数；工坊待领格满时后续任务暂停、停滞时间不补；升级收入等级或购买倍率卡前，必须先按旧参数结算历史区间。
4. **唤醒定时器按需开启**：`saveIdle` 每次写入时替换唯一唤醒节点（`min(Horizon, LastAt + TickMillis)`），窗口过期后不再挂定时器。**读视图与定时器唤醒均不延长 `Horizon`**。由于区间积分结果与唤醒频率无关，如果产品不需要在线实时推送跳数，可完全省去高频定时器（或改为只在最近一个任务完成时刻唤醒），仅在下一条玩家命令到达时惰性积分以节省 WAL 写入开销。

### 生产落地避坑要点

| 常见误区 | 后果 | 正确做法 |
| --- | --- | --- |
| 按离线秒数循环追 tick | 离线数天即触发数百万次循环，拖垮实体 worker | 在冷加载后的单次 `Advance` 中按时间区间一次积分 |
| 定时器唤醒或读视图顺手续期 `Horizon` | 玩家不上线也会无限累计收益，离线窗口失效 | 只有有效新命令可开启新窗口，重放、读视图与唤醒均不续期 |
| 在定时器回调里直接改节点 map 或做 I/O | 破坏驱动索引一致性或阻塞实体锁 | 回调只经组件 API 操作本实体状态与期限 |
| 在 handler 内再发起同步 Nest 调用 | 框架拒绝并返回 `ErrSyncInHandler` | 多实体变更统一改为多实体 Sender 声明参与方 |

## 3. 并发、断线重连与防重机制

1. **单调序号防重与事务联动**：同一玩家的命令流要求 `Seq` 严格递增。同 `Seq` 同内容重放直接返回原回执且不触发 `wallet` / `bag` / `checkin` 写入、不延长 `Horizon`、不重排定时器；同 `Seq` 换内容或跳号一律拒绝。任一模块扣费/发奖失败时，Nest `rollback=undo` 把存档、模块余额、道具与定时器节点整体回滚。
2. **有界账本与 `wallet` 边界**：`wallet` 自带去重窗仅 128 次，因此金币走不留回执的 `Wallet().Add`，由 `IdleState` 上的永久命令账本保证长期幂等。账本满后（示例上限 128 条）拒绝新写而不淘汰旧记录，防止旧请求重放重复领奖。
3. **每日签到与业务日切分**：`checkin` 模块基于 `clock.BusinessDay`（按 `time.business_timezone` / `time.business_day_start` 切日，默认 UTC 零点，见 [时间与定时器](../core/time-and-timers.md)）判定是否已签与连续天数；原 `daily` 命令序号即使跨日重放，也仍命中放置账本返回原回执，不会二次签到。
4. **重连视图深拷贝与隐私边界**：断线重连调用 `Sync_IdleView`（`durability=memory`），对工坊队列深拷贝后返回，且不推进时间。`IdleState` 不加 `sync` 标记；`wallet` / `bag` / `checkin` 各自经 `self_sync` 同步（见 [玩家接入](../networking/player-access.md)）。
5. **定时器驱动索引的异步更新**：实体定时器在事务 `AfterCommit` 阶段才更新驱动内存索引；冷加载恢复时，框架对离线期间到期的节点仅补触发一次，由业务 `Advance` 一次截算至原窗口。
6. **存储键兼容与升级**：`IdleState`（`idle_state`）与 `IdleWakeTimer`（`idle_wake_timer`）对应 Mongo 持久键，修改 `store` 键或升级 `IdleState` 内 `Schema` 前需执行离线迁移（见 [Schema 迁移](../operations/schema-migration.md)）。

## 4. 框架边界（业务需自补项）

- **高频唤醒的写放大治理**：示例采用 1 秒唤醒演示在线实时结算，意味着每个活跃玩家每秒触发一次 `async` WAL 提交；生产环境应放宽刷新周期、改用任务到期点唤醒，或由客户端本地插值倒计时。
- **账本与存档规模治理**：示例命令账本上限 128 条且整份存档 JSON 整体编码提交；生产环境需设计账本归档/分片，按实际数据量拆分高频变动字段。
- **玩法深度与跨服能力**：工序链路依赖、运输与雇员系统、自动循环生产、经营活动日历、跨服交易市场与老存档配置迁移需业务自行实现。
- **公网联调与压测**：公网账号鉴权、TCP/WebSocket 协议对接、支付与广告回调以及目标在线人数下的吞吐压测需在上线前独立补齐。

## 5. 运行端到端示例

默认离线模式（无外部依赖，验证分段与单次积分等价、多工坊并发入队与取消退款、仓库满原子回滚、倍率与升级先结算旧区间、业务日切日签到、Robot TCP 闭环以及 `enter` / `wallet` / `bag` / `checkin` 模块自检）：

```bash
bash scripts/test-idle-sim-generated.sh
# 成功后保留生成工程以便阅读
ROOST_IDLE_SIM_KEEP=1 bash scripts/test-idle-sim-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证 SIGKILL 后从未投影 `async` WAL 恢复工坊队列/倍率/窗口/钱包/宝石/签到状态，冷加载后驱动自动补触发一次并严格截断在原离线窗口内，以及跨进程重放防重）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_IDLE_SIM_REAL=1 bash scripts/test-idle-sim-generated.sh
```
