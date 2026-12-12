# 自走棋实战指南

八人共享卡池、各自经营；准备截止后，房间冻结阵容并配对，**服务器演算每场对战，客户端播放战报**。最后一刻的换位是否生效，由房间决定；一枚棋子何时出手、打中谁、谁先退场，由服务端战报决定；动画是否播完，不决定扣血、淘汰或领奖。

下面先讲推荐的战报方案，再对照可运行示例。示例已有共享卡池、阵容冻结、简化战斗、排名和领奖。简化战斗现在会同时产出战报；已结算对阵可交给[本地参考播放器](../../examples/genrecheck/README.md)逐步回放。正式客户端与按时钟限流的直播观战仍需接入。

快速生成并保留一套可编译的自走棋示例工程：

```bash
ROOST_AUTO_CHESS_KEEP=1 bash scripts/test-auto-chess-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果希望对照 4 人合作建塔的同类单房间权威模型，见 [合作塔防实战指南](tower-defense.md)。

## 1. 架构与领域建模

### 沿一轮看：准备、冻结、对战、结算

| 环节 | 谁决定、Core 里看哪里 | 业务边界 |
| --- | --- | --- |
| 刷店、买卖与布阵 | [`room`](../../modules/room/README.md)提供席位和重连身份；[自走棋商店](../../scripts/testdata/auto-chess/state.go.txt)在棋子刷进商店时从共享池预留，购买是从商店移入备用席，刷新先归还没买的牌。 | 同一张卡不能同时算在池、店和席上。按席位命令序号核对重试，按回合和期限拒绝迟到的换位。 |
| 截止、冻结与配对 | [示例 `startBattle`](../../scripts/testdata/auto-chess/match.go.txt)在全员就绪或准备超时时复制上阵位并生成配对；奇数存活席位有一席轮空。 | 每场只读这次冻结的双方站位、棋子和规则版本。八人最多四场；战斗复杂后可在冻结事务提交后分场演算，不占着房间锁算寻路、技能，也不要求拆成四个服务。 |
| 自动战斗 | 服务端从**同一次演算**产出有序事件与战果。Core 野战示例的 [`RoundTrace`](../../gameplay/worldtbs/examples/fieldbattle/trace.go)记录选定目标、攻击和效果，[`Session.Step`](../../gameplay/worldtbs/examples/fieldbattle/session.go)在本轮结果确认后才发布；可借鉴记录方式，不是自走棋现成的战报协议。 | 寻敌、走格、羁绊、技能和同一步事件顺序由玩法决定。客户端可以插值移动、播放特效，不重新选目标、不判伤害或胜负。 |
| 收回结果与推进 | [现有 `settle`](../../scripts/testdata/auto-chess/match.go.txt)在房间内统一扣玩家血、淘汰并回收卡；非终局进入下一轮并发局内金币。终局永久奖励另由 [`ChessClaim`](../../scripts/testdata/auto-chess/handlers.go.txt)记入 `wallet`。 | 分场执行时，用“对局＋回合＋对阵”标识战果。房间收齐本轮应有结果再结算；同一结果重投不能多扣一次血或多发一次钱。 |

### 客户端怎么播：拿已发生的事实，不拿种子重算

以下是建议的战报，不是当前 `ChessView` 的返回字段。

| 战报段落 | 服务端给什么 | 客户端做什么 |
| --- | --- | --- |
| 开场 | 对局、回合、对阵标识，战报版本、播放时间基准，以及允许公开的初始阵容、站位和棋子实例 ID。 | 建立棋盘；两枚同型同星的棋子也能区分。不下发商店、备用席、抽卡种子或整份 `ChessState`。 |
| 过程 | 每条事件带逻辑步和步内序号。例如：第 12 步弓手 A 发射，第 15 步命中 B，B 剩余 40 血。同一步还有治疗时，服务端记录先后与结果。 | 两步之间播放飞行动画；到命中事件按记录改血，不根据动画碰撞判伤害。分段传输时按事件序号去重、补缺。 |
| 收尾 | 胜方或平局、玩家受到的伤害、末事件号；房间另行公布本轮结算后的血量和排名。 | 慢播、快进、跳过或回看均不修改结算，也不阻塞下一轮。 |

#### 1. 战报分段：接收进度不等于播放进度

一场已确认的对阵生成一份不可变战报。下列字段名只用于说明设计，不是已发布的 Core 消息。`ReportID` 标识对局、回合、对阵和战报版本；若不同观众看到的事件不同，发布不同视图的报告标识，在各自可见流内连续编号。**席位 `Epoch` 标识谁有权操作，不是战报版本**：正常重连换了席位代际，同一场战报不变。

| 数据 | 约定 |
| --- | --- |
| 开场或检查点 | 开场棋盘的 `baseSeq=0`。中途检查点是**完整应用至 `baseSeq` 之后**的可见棋盘：含棋子位置、血量、存活状态，以及仍在播放的移动、施法或飞行效果及起止步。否则在飞行途中切入，会看见目标突然掉血却没有来弹。 |
| 事件分段 | 每段带 `ReportID`、首末事件号、逻辑步范围。事件按 `(逻辑步, 步内序号)` 排序，再给连续事件号 `1…N`。优先在步末切段，同时限制编码后字节数；单步过大可拆子段，标明步末，收齐前不呈现半步棋盘。段大小和检查点间隔按团战事件密度、首屏等待与重放开销实测，不规定一个固定帧数。 |
| 播放游标 | `receivedThrough` 是已连续收齐的最大事件号；`appliedThrough` 是**已实际应用到本地棋盘**的最大事件号。收到但尚未播放的数据可缓存，不能据此跳过动画、确认棋盘状态或触发结算。 |

**丢段例：** 客户端已应用到 120，下一段应为 121–140，却先收到 141–160。只暂存后一段并从 121 补取；121–140 重发两次也只应用一次。若同一报告、同一事件号出现不同内容，停止使用该基线，重新索取受权检查点，不择一份继续播。慢连接的待播缓存设上限，超过时改取检查点追平，而非无限排队。

服务器预先算完，不等于观众可以提前看到结尾。直播响应只给到该观众此刻允许看的**公开步**，快照、补段和结尾都受同一上限约束。公开步由服务器的播放时钟和观战策略决定，不由客户端自报时间决定；整场回看则须另有授权。战报只读，请求、补段和播放确认都不能调用扣血或领奖逻辑。

#### 2. 切盘观战：换的是播放订阅，不是房间席位

1. 玩家从 A 盘切 B 盘，请求带目标回合与对阵。服务端按已认证身份核对观看权限、是否还在保留期、允许播到哪一步；客户端为这次切盘递增 `watchGen`（观看请求序号），不调用 `RoomJoin` 或 `RoomReconnect`。
2. 回应携带 `watchGen`、目标 `ReportID`、播放时钟和可用检查点。客户端仅在**当前连接、最新 `watchGen`、目标报告**均匹配时安装。先在后台载入 B 盘基线，再从 `baseSeq+1` 快进至目标步，一次换上画面；追赶期间不重播过期音效。A 盘未完成的请求取消或丢弃。若 B 盘拒绝观看，不沿用 A 的权限。
3. 快速 A→B→A 时，仅核对盘号不够：第一次看 A 的慢响应也叫 A，必须丢弃旧 `watchGen`。切回允许复用同版本、同可见范围的缓存，但须重新核对公开步与权限。若允许房外观众观看，应使用单独的只读身份，不能借一名玩家的席位读其私有商店。

#### 3. 重连续播：先恢复房间，再决定播哪一段

换连接先走已有的 [`RoomReconnect`](../../modules/room/README.md#换连接后重连) 接管原席位，拿新 `Epoch`，再读 [`ChessView`](../../scripts/testdata/auto-chess/handlers.go.txt) 取得当前回合、阶段和操作期限。旧连接的包不能写入新播放会话。随后用 `ReportID` 和 `appliedThrough` 请求续播；**只有本地棋盘确实保留到该游标时才可增量恢复**。

| 重连时的状态 | 恢复动作 |
| --- | --- |
| 同一场、同版本、本地棋盘仍在 | 例如断线时已收到 160、只应用到 140，续播从 **141** 开始，不从 161 开始。校验缓存后可复用，缺什么补什么。 |
| 应用重启只剩游标、缺口已不保留或版本变化 | 不在空棋盘上套增量。取不晚于目标公开步的最近完整检查点，安装后从 `baseSeq+1` 补齐；没有检查点但开场与所需事件仍在，则从开场快进。版本不兼容时不尝试猜解。 |
| 已进下一轮、已终局或报告已过期 | 当前准备视图和倒计时优先；终局直接显示权威排名。旧轮若允许回看，另开只读播放上下文。缺少可恢复历史时明确提示“本场回放不可用”，不在客户端重演、不阻塞备战或领奖。 |

**验收这三条链路。** 用同一份服务端战报作对照，逐步比较棋子 ID、位置、血量和存活状态，而不是只看最后的赢家。至少覆盖：① 乱序、重复和缺段；② 快速 A→B→A 且 B 的响应最后到；③ 收到 160、播到 140 时断线，分别保留和清空本地棋盘；④ 跨轮重连、报告过期以及无权观看。任何路径都不应提前看到未公开的结尾、展示他人商店，或导致第二次扣血。[生产侧用例](../../scripts/testdata/auto-chess/report_test.go.txt)按冻结阵容核对逐步血量、赢家和结算血量；[参考播放器测试](../../examples/genrecheck/reportplayer/player.test.mjs)覆盖乱序、重发、断线和切换晚包。它们不是正式账号跨轮观战或公网弱网验收。

### 现有可运行示例：房间内的简化演算

示例每方取三个战场位，`Resolve` 每步汇总双方存活棋子的攻击，同时扣对方最前方单位的血，最多演算 32 步。`Fight.Report` 与赢家、伤害在同一次演算中产生，记录同时交战和结算的公开变化。`ChessView` 仍只返回公开棋盘与本人私有区，不夹带整份报告。[`ChessReport`](../../scripts/testdata/auto-chess/handlers.go.txt) 校验成员连接，只交付最近已结算且仍保留的对阵；进行中的战斗不提前揭晓。导出的报告可在[回放台](../../examples/genrecheck/README.md)按检查点续播。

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
- **战报交付与客户端联调**：席位状态和战报是两种数据。可从[玩家接入](../networking/player-access.md)接自己的会话；当前已有公开 JSON 战报、[分段与检查点](../../gameplay/battlereport/report.go)以及回环 HTTP 参考回放台；生产端仍需把同一分段服务接到已鉴权会话，落实观战权限、直播公开步、跨轮保留期和引擎动画。每局要结合对阵数、事件量和回看时长核算存储，不能把整段历史塞进每次房间视图。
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
