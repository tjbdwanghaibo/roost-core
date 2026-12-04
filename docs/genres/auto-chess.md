# 自走棋实战指南

自走棋（八人同局、共享卡池、准备与战斗双阶段交替推进、终局按排名领奖）后端的核心难点在于：**八名玩家高频并发争抢同一份共享卡池，且每位玩家只能看到自己的商店与备用席**。本指南说明如何复用 `room`、`wallet`、`enter` 三个标准模块，以“一局一个权威房间实体”落地共享卡池守恒、按观察者裁剪视图、阶段定时器推进与终局多实体领奖。

快速生成并保留一套可编译的自走棋示例工程：

```bash
ROOST_AUTO_CHESS_KEEP=1 bash scripts/test-auto-chess-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果希望对照 4 人合作建塔的同类单房间权威模型，见 [合作塔防实战指南](tower-defense.md)。

## 1. 架构与领域建模

自走棋采用**一局一个权威 `Room` 实体**：八名玩家的商店、经济、经验等级、阵容、共享卡池与每席命令回执全部收口在 `room` 模块的 `Room` 实体内，由 Nest 单实体锁串行裁决；战斗在阶段切换时由服务端基于冻结阵容做纯函数演算，无需给每张棋子建独立实体，也无需帧同步广播。永久金币与建档状态留在各玩家自己的 `Player` 实体上，仅在终局领奖时通过多实体事务完成跨实体发奖。

```mermaid
flowchart LR
    C[已鉴权玩家请求\n+ Session ConnectionKey] --> S[生成 Sender]
    S --> N[Nest 按锁档排序加锁]
    N --> R[Room Entity / World 锁档\nroom 席位与代际 / 共享卡池 / 八席阵容与商店]
    R --> E[核对代际与 Seq\n买卖合星 / 全部 ready 则冻结战斗]
    E --> T[Room 实体定时器\n准备超时 / 战斗结算]
    N -->|终局 MultiSync_ChessClaim| P[Player Entity\nenter 建档 + wallet 永久金币]
    R --> W[WAL 提交 async → Mongo 投影]
    W --> V[按观察者裁剪视图 View\n隐藏种子、卡池余量与对手私有区]
    V --> C
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 共享卡池、八席经济/商店/阵容、阶段与战斗快照 | `RoomDao.ChessState` / `ChessWakeTimer`（`dao:"nosync"`） | 复用 `room` 的 `Room`（已为 `EntityCategoryWorld`），与 `Player` 锁序固定 |
| 八个席位、代际（Epoch）、连接与在线 | `room` 模块（`RoomDao.Seats` / `Online`） | `ChessInit` 同事务调 `Room().Open(8)`；`RoomJoin` 入座，`RoomReconnect` 接管；在线不落盘 |
| 名单准入拦截 | `Room` 上 `//roost:listen` 监听 `event.RoomJoining` | 仅拦截 `ChessState` 非空的对局房，对普通房直接放行以兼容 `room` 模块自检 |
| 准备与战斗阶段期限 | `Room` 实体定时器（`roost add timer --entity Room`） | 每次写状态替换节点 ID；加载后到期节点仅触发一次、只推进一个阶段 |
| 永久金币与建档状态 | `wallet` + `enter` 模块（`PlayerDao`） | 领奖检查 `Enter().Built()`，通过 `Wallet().Add` 与房间 `Claimed` 同事务提交 |
| 棋子数值与阶段时长配置 | `configdata` Store / Snapshot | 成局时按值捕获 `Rules` 冻结进对局，热更只影响新开对局 |

## 2. 模块复用与核心实现

标准起盘命令直接装入房间、钱包与建档模块，并为 `Room` 启用实体定时器（`shop` 面向个人金币买道具、`turn` 面向顺序回合，因此共享卡池与同时准备逻辑在业务包中手写）：

```bash
roost project new auto-chess-practice -module example.com/auto-chess-practice -template game
roost module add room wallet enter
roost add timer --entity Room
```

关键工程配置：
- 在 `db/def/room.go` 的 `RoomDao` 末尾追加 ``ChessState string `store:"chess_state" dao:"nosync"` `` 与 ``ChessWakeTimer int64 `store:"chess_wake_timer" dao:"nosync"` ``。
- 在 `game/entities/room/chess.go` 监听 `event.RoomJoining` 拦住局外人（返回 `room_not_member`），注意只对 `ChessState` 非空的房间生效，放行普通房间。
- 业务 handler 锁接口 `IChessMatchEntity` / `IChessPlayerEntity` 含 `Entity` 后缀供 Nest 生成器识别锁目标；写接口用缺省 `async` + `rollback=undo`，视图与回执查询用 `durability=memory`。

```go
//roost:nest rollback=undo
func handlerChessInit(m IChessMatchEntity, ids [chess.Seats]int64, r chess.Rules, seed string, nowUnixMilli int64) error

//roost:nest rollback=undo
func handlerChessCommand(m IChessMatchEntity, playerID int64, connection string, c chess.Command, nowUnixMilli int64) (chess.Receipt, error)

//roost:nest rollback=undo
func handlerChessClaim(p IChessPlayerEntity, m IChessMatchEntity) (int64, error)
```

### 成局、买卡准备与领奖调用链

房号须由 `id-gen` 分配并走 lifecycle `GetOrCreate`（避免直接 `Create` 误复用删过档的 ID）；`nowUnixMilli` 由生成包装从 `fctx.NowMilli()` 自动注入；玩家身份、连接标识、配置快照与随机种子均由服务端提供，绝不信任客户端上送字段。

```go
// 成局开房：开房、写入八人名单、冻结 Rules 与安全随机种子在同一事务内完成
func startMatch(ctx context.Context, registry *app.Registry, client nest.Client, catalog *configdata.Store,
	matchUnique int64, seats [autochess.Seats]int64) (int64, error) {
	rules, err := autochess.CaptureRules(catalog.Current())
	if err != nil {
		return 0, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return 0, err
	}
	matchID, err := roomlogic.EntityID(matchUnique)
	if err != nil {
		return 0, err
	}
	rooms, err := roomentity.LifecycleFromRegistry(registry)
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, matchUnique); err != nil {
		return 0, err
	}
	return matchID, syncsender.NewAutoChessSender(client).Sync_ChessInit(ctx, matchID, seats, rules, hex.EncodeToString(raw))
}

// 买卡并准备：先经 room.RoomJoin（或换连接后 RoomReconnect）入座，再按本人视图提交命令
func buyAndReady(ctx context.Context, client nest.Client, session gateway.Session, matchID int64) error {
	playerID := session.Principal().PlayerID
	connection, err := roomlogic.ConnectionKey(session)
	if err != nil {
		return err
	}
	s := syncsender.NewAutoChessSender(client)
	for _, kind := range []string{"buy", "ready"} {
		v, err := s.Sync_ChessView(ctx, matchID, playerID, connection)
		if err != nil {
			return err
		}
		cmd := autochess.Command{Seq: v.Self.NextSeq, Epoch: v.Self.Epoch, Round: v.Round, Kind: kind}
		if _, err := s.Sync_ChessCommand(ctx, matchID, playerID, connection, cmd); err != nil {
			return err
		}
	}
	return nil
}

// 终局多实体领奖：按服务端排名推导金额 (9 - 名次) × 10，写入 wallet 并标记 Claimed
func claim(ctx context.Context, client nest.Client, matchID, playerEntityID int64) (int64, error) {
	return syncsender.NewAutoChessSender(client).MultiSync_ChessClaim(ctx, playerEntityID, matchID)
}
```

### `Command` 字段协议与核心源码导航

`autochess.Command` 包含 `Seq`、`Epoch`、`Round`、`Kind`、`A`、`B` 六个字段，各 `Kind` 参数约束严格按 `match.go` 校验：

| `Kind` | `A` | `B` | 说明 |
| --- | --- | --- | --- |
| `buy` | 商店格 `0..2` | `0` | 扣金币买入商店棋子放入备用席空位（`3..8`），自动触发三合一连锁合星 |
| `sell` | 单位格 `0..8` | `0` | 出售棋子，按真实张数（1 / 3 / 9 张）退回共享卡池并返还金币 |
| `move` | 源格 `0..8` | 目标格 `0..8`（`A != B`） | 交换两格位置；`0..2` 为战场格，上阵数量不得超过当前等级 `Level` |
| `refresh` | `0` | `0` | 扣 2 金币，以对局种子 + 抽卡序号 `Draw` 确定性刷新商店 |
| `xp` | `0` | `0` | 扣 4 金币加 2 经验，满 4 经验升一级（上限 3 级） |
| `lock` | `0` | `0` | 切换锁店状态，保留商店跨回合不刷新 |
| `ready` | `0` | `0` | 宣布准备；全部存活席位就绪时直接在当前事务冻结战斗 |

> **核心源码阅读顺序**：[rules.go](../../scripts/testdata/auto-chess/rules.go.txt)（配置冻结）→ [state.go](../../scripts/testdata/auto-chess/state.go.txt)（卡池张数守恒与视角裁剪）→ [match.go](../../scripts/testdata/auto-chess/match.go.txt)（命令校验、合星与确定性战斗结算）→ [handlers.go](../../scripts/testdata/auto-chess/handlers.go.txt)（`chessMember` 身份围栏、阶段定时器替换与多实体领奖）→ [room_roster.go](../../scripts/testdata/auto-chess/room_roster.go.txt) & [timer_handlers.go](../../scripts/testdata/auto-chess/timer_handlers.go.txt)（名单监听与定时器回调）。

### 共享卡池、视角裁剪与阶段推进

- **卡池张数守恒与确定性抽卡**：棋子以真实张数 `Copies`（一星 1、二星 3、三星 9）记录，购买、合星、出售与淘汰均严格守恒，并在解码时校验总张数与重算战斗结果。商店抽卡由服务端 `Seed` 与单调 `Draw` 序号派生，因此 handler 失败经 `rollback=undo` 回滚后重试仍得到同一组商店结果。
- **按观察者裁剪的只读视图**：重连调 `Sync_ChessView(match, player, connection)`（断线也可读），白名单返回公开信息（各席血量、名次、准备、在线状态与战场 3 格）以及请求者本人的私有信息（`Epoch`、`NextSeq`、经济、等级、商店与备用席），严禁暴露 `Seed`、卡池余量与对手私有区，也不要给 `ChessState` 加 `sync` 标签。

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant M as Room DAO (Seats + ChessState)
    participant T as 实体定时器
    C->>N: Sync_ChessCommand(matchID, playerID, conn, cmd)
    N->>M: room 验代际/连接/在线 → 验 Seq/Round/期限 → 改商店与阵容
    N->>M: 全员 ready 则冻结本轮战斗
    N->>T: RemoveTimer 旧节点 → NewTimerAt 登记新期限
    N-->>C: 返回回执
    T->>N: 到期投递 Tick（核对节点 ID + 原期限）
    N->>M: 推进一个阶段（托管冻结战斗 或 结算伤害/淘汰/发薪），登记下一期限
```

## 3. 并发、断线重连与防重机制

1. **席位身份围栏与断线接管**：
   - 新命令走 `Room().Authorize(playerID, epoch, connection)`，一次核对代际、连接与在线状态；掉线席位新命令被拒（`room_stale_epoch`），但**不阻塞阶段推进**，到期后按当前阵容托管开战。
   - 已有回执重放与 `Sync_ChessReceipt` 只校验 `Room().Member(playerID, epoch)` 与席位连接，**不要求在线**。进程重启后 `room` 在线状态清空（全员断线），原连接、原代际重试仍能取回原回执；发送新命令须先带旧代际调用 `RoomReconnect` CAS 换取新代际，旧连接迟到的断线事件不会踢掉新连接。
   - `connection` 必须从服务端 Session 经 `room.ConnectionKey(session)` 提取，不可信任客户端自报值。
2. **每席单调账本与结果未知处理**：每席按 `Seq` 递增留存回执（示例上限 128 条，满后拒绝该席新命令而不淘汰旧回执，阶段定时器与终局领奖不受影响）。提交结果未知时，保持原 `Epoch` / `Seq` 重发或以新代际调 `Sync_ChessReceipt` 查回执，切勿换新 `Seq` 重复买卡。
3. **阶段定时器不追帧**：实体不在内存期间到期的定时器，冷加载后只触发一次、只推进一个阶段，下一期限从触发时刻起算，避免离线一小时在冷加载瞬间把整局全部算完。
4. **终局多实体领奖**：`MultiSync_ChessClaim(player, match)` 同时锁定 `Player` 与 `Room`，校验终态与 `Enter().Built()`，将排名金币经 `Wallet().Add` 入账并与房间 `Claimed` 同事务提交。领奖不要求在线；若玩家分布在不同 SID，需改走 Remote / Saga 原服协作。
5. **房号不可复用与存储键兼容**：已删档或 `room` 已关闭的房号永不再开，每局须用 `id-gen` 分配新号。`chess_state` / `chess_wake_timer` 等 `store` 键变更或业务 `Schema` 升级须先执行离线迁移（见 [Schema 迁移](../operations/schema-migration.md)）。

## 4. 框架边界（业务需自补项）

- **匹配、目录与跨服领奖**：示例未接匹配排队、候补取消、入场扣费、房间目录与跨 SID 领奖（跨服领奖参考 [Saga 指南](../core/saga.md)）。
- **状态推送与客户端联调**：`room` 模块本身不广播状态；需要主动推送时按 [玩家接入](../networking/player-access.md) 的 `self_sync` 或房间同步组自行实现，并补齐公网断线订阅注册与观战协议。
- **玩法深度与存储拆分**：羁绊加成、装备系统、选秀回合、赛季 MMR、自动派奖与长周期归档需业务自行扩展；示例每局整段 JSON 编码提交，上线前需按局时评估账本容量与存储拆分。
- **高可用与压测**：单房间归属开房进程，不自动跨机接管（崩溃后依托同一份 WAL / Mongo 冷加载续跑）；多进程部署、权威宿主 HA 与目标并发局数下的容量压测需在上线前补齐。

## 5. 运行端到端示例

默认离线模式（无外部依赖，验证共享卡池守恒与合星、确定性战斗与奇数轮空、配置热更冻结、八席并发买卡/准备、断线托管与重连接管、视图隐私裁剪、多实体领奖回滚、Robot TCP 闭环以及 `room` / `wallet` / `enter` 模块自检）：

```bash
bash scripts/test-auto-chess-generated.sh
# 成功后保留生成工程以便阅读
ROOST_AUTO_CHESS_KEEP=1 bash scripts/test-auto-chess-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证八人准备冻结战斗后 SIGKILL 从未投影 `async` WAL 恢复卡池/冻结战局/席位代际，冷加载后全员断线仍由驱动循环逐阶段推进至终局，以及跨进程领奖防重）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_AUTO_CHESS_REAL=1 bash scripts/test-auto-chess-generated.sh
```
