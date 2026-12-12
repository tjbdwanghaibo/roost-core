# MOBA 实战指南

MOBA 分两层：**局外**决定谁和谁打一局、用什么阵容入场、结果如何记回原服；**局内**推进英雄、兵线、防御塔和胜负。两条局内路线共用局外流程，区别是客户端收到什么：**Lockstep** 下发输入帧，各端重演；**Dedicated Server（DS，专用权威对局服）**在本文特指服务器独立演算、按玩家权限下发状态的路线。Lockstep 也可以部署在专用进程上，“有没有单独开服务器”不是这两条路线的分界。

快速生成并保留现有的 **Lockstep** 示例工程（双英雄入门及三路 5v5；不是 DS 示例）：

```bash
ROOST_MOBA_KEEP=1 bash scripts/test-moba-generated.sh
```

登录、通用资产与基础持久化的接法可参考 [SLG](slg.md) 与 [MMORPG](mmorpg.md)；完整的服务参考工程见 [game-demo](../../demo/README.md)。

## 1. 局外：复用 Core，从组队到结算

局外不用因同步方式不同而重做。可以从 `roost module add matchmaking` 起步（带入 `team`、`matchroom` 和 `room`），然后把确定的对局交给所选宿主。**这是通用模块的接入路径**；下文 5v5 验证工程则直接组合 `service/match`、业务对局目录和 `wallet`，不是装一条命令就生成完整排位赛。

| 环节 | Core 的接入入口 | MOBA 项目要定的规则 |
| --- | --- | --- |
| 组队与排队 | [`team`](../../modules/team/README.md)维护队员和队长。[`matchmaking`](../../modules/matchmaking/README.md)支持单人或整队入队；`MatchEnqueue` 后用 `MatchStatus` 查结果，回包丢失沿用原序号。默认是一张票代表一队，配同服同人数的两队。 | 两支五人预组队，与“把单排、双排凑成两边各五人”不是同一策略。分路补位、混排公平性和段位放宽由业务定；可复用 [`Grouping`](../../service/match/grouping.go)选择候选票，再一次 `Commit` 或 `CommitAcross` 成局。 |
| 固定名单、入房、选角 | [`matchroom.Rooms.Open`](../../modules/matchroom/files/game/modules/matchroom/matchroom.go.tmpl)按 `MatchID` 固定 `RoomID` 和允许名单；开房不替玩家入房，玩家拿结果后发 `RoomJoin`。5v5 [对局目录](../../scripts/testdata/moba/directory.go.txt)固定 `MatchID → RoundID`；[选角状态机](../../scripts/testdata/moba/round.go.txt)示范禁用、选取、准备、超时及开局。 | `RoomID` 是业务房，`RoundID` 标识本次比赛，不要混用。确定阵营与席位、选角顺序、超时取消或补位规则；开局时向局内交付已确认的名单、阵营、英雄、规则版本、原服和对局身份，重试不能多开一局。 |
| 战绩、奖励与榜单 | 5v5 的[原服到账 handler](../../scripts/testdata/moba/round_handlers.go.txt)消费可信终态中的逐席 `Award`，核对玩家，以 `RoundID` 去重，在同一笔原服事务中记战绩、钱包和回执。需要排名时可接 [`leaderboard`](../../modules/leaderboard/README.md)：战绩提交后，再报当前总分供展示。 | 对局服认定胜负，原服认定是否已入账；客户端的“胜利”或校验和都不能直接发奖。掉线玩家也按原结果补发，不要求十份玩家档瞬间一起提交。赛季积分、MMR 公式、退款/无效局及补发调度不是榜单的职责。 |

## 2. 局内：同一场团战，两种同步方式

以草丛里的一名英雄向目标点施法为例：敌方能不能知道他的坐标？双方在同一步受到控制又发生位移时，谁裁决顺序？下面两条路径都应返回同一种可信比赛结果，但处理这些问题的方式不同。

### A. Lockstep：5v5 正式接入走 Gate Dual，各端按输入帧重演

**推荐链路：原生客户端 ↔ Gate Dual ↔ Game 入口 ↔ 本局 Lockstep 宿主。** [Gate Dual](../networking/gateway-dual-transport.md)管玩家到 Gate 的连接，Game 按已认证席位把输入交给本局宿主；回推可接 [`wiring/gate.Transport`](../../wiring/gate/transport.go)。Gate 不裁决战局。经独立 Gate 时，Game 侧推送成功只是出站准入，不是十个客户端都已应用这一帧。正式 5v5 应按十席实际收到并按序应用的帧验收。

- **一帧怎么走。** 客户端只提交自己席位的操作；房间单一写者调用 [`Match.SubmitInput` / `Tick`](../../framework/sync/lockstep/match.go)组织输入帧。示例的 [`Arena.Apply`](../../scripts/testdata/moba/arena.go.txt)使用固定席位顺序、整数和已保存的随机种子演算；服务器也跑参考模拟，以它的终态结算。客户端通过 [`FrameAssembler`](../../framework/sync/lockstep/assembler.go)按序消费，不能跳过缺口继续算。
- **断线后补什么。** 短缺口补输入历史，长缺口从已提交检查点恢复，再续后续帧。现有[房间 KCP 直连回归](../../scripts/testdata/moba/arena_network_test.go.txt)比较追帧后的十份状态与服务器参考结果；[通用 Gate + Lockstep 回归](../../wiring/gate/lockstep_real_test.go)单独验证入口、补帧与连接替换。两份证据不能合称“MOBA 5v5 已经端到端跑过 Gate Dual”。
- **业务要守住什么。** 客户端与服务器须使用一致的技能版本、随机源、移动/碰撞和同帧裁决顺序。`Arena.Visible` 可以拒绝选中不可见敌人，但本例所有客户端都有重演世界所需的输入；只在画面上隐藏敌人，不是信息隔离。还要用真实对局时长验证回放、快照和每步耗时；600 帧测试局不是长局容量证明。

### B. Dedicated Server：复用 Core 已有权威服与状态同步能力

Core 已有局内宿主、输入接入、视野裁剪、状态同步与重连所需的基础能力。MOBA 下一步要验证的不是另建一套 DS，而是 **5v5 高强度团战时，每席要同步多少数据，操作到可见结果的尾延迟是否符合要求**。目前已有下述单机专项基线；不把样例采样频率、带宽或延迟当作正式服达标值。

| 步骤 | 可复用的 Core 实现 | MOBA 业务要补什么 |
| --- | --- | --- |
| 入场与模拟 | 可参照物理房间的[固定宿主客户端](../../service/physicsroom/client.go)：为一局选定 owner，后续请求不能随机发往其他实例。技能执行可复用 [`gameplay/skill`](../../gameplay/skill/runtime.go)。这些是接入参考，不要求 MOBA 安装物理引擎。 | 用已认证连接绑定 `RoundID`、席位和当前宿主代际。客户端提交移动、施法、购买等意图，不提交命中或胜负；服务端按本局时钟裁决射程、消耗、打断和命中，独立推进兵线、野怪、防御塔与基地。重试同一施法不能再扣资源或造成第二次伤害。 |
| 战争迷雾与状态下发 | [`policy.Interest`](../../framework/sync/entitysync/policy/view.go)可组合英雄、眼位、阵营的视野来源；[同步字段视图](../../framework/sync/entitysync/policy/profiles.go)限制可下发字段，[阵营共享视野测试](../../framework/sync/entitysync/policy/view_test.go)给出了可核对的例子。 | **先由服务器算可见集合，再编码发给每名玩家。** 眼位失效时移除其来源；若队友仍看得到，不应误删目标。敌人不可见时，不仅不能发坐标，也不能让施法事件、目标 ID 或全量快照泄露位置。草丛、真视、音效提示和延迟观战的规则由业务定义。 |
| 操作反馈与重连 | [`HoldSession` / `ReadySession`](../../framework/sync/entitysync/subscriptions.go)可暂停下发，在重建该连接的视野后恢复同步；[连接发送预算](../../framework/sync/entitysync/send_budget.go)可以安排状态优先级，不是命中回执。 | 本人可先播放抬手或预测移动，最终受控、位移、伤害服从权威结果。重连要先验证原席位和比赛代际，再发**该席当前有权看到**的基线，之后接增量；不能给重连玩家下发裁决服的全量世界。宿主退出后是作废还是从服务端检查点恢复，需另外实现和验收。 |

**如何选和验收。** 能保证跨端确定性、允许客户端重演全局时，先看 Lockstep。若迷雾里的敌方行动必须对客户端保密，优先选 DS。用同一场草丛团战做两个不同的断言：Lockstep 在丢帧、重连后各端与参考模拟结果一致；DS 的敌方连接在正常更新和重连基线里都没有拿到未授权信息，且施法重试不重复结算。两者都要测团战峰值的步耗时和操作延迟，但不能用一条路线的测试证明另一条；**本仓的 MOBA 5v5 脚本没有端到端验证上述 DS 方案**。

**独立 DS 基线（不是上面的 Lockstep 脚本）。** [`mobads`](../../examples/genrecheck/mobads/README.md)用同一台机器上 10 条独立 TCP 连接，分别跑普通对线和十人团战。服务端按阵营视野裁剪后编码，十个客户端各自应用同步帧。每场每席 500 次操作：统计输入发出到对应位移或伤害实际应用的 P95/P99、每秒下行和最大单次发送；首帧、重连全量与其后增量单列。[逐席原始结果](../../examples/genrecheck/mobads/result.json)与[复跑命令](../../examples/genrecheck/README.md)可核对。这组原始结果是直连参考。另有[同机独立 Gate DS 复测](../../examples/genrecheck/mobads/GATE.md)：账户服务发本次角色票，十席经 Gate Dual Hybrid → NATS → Game；同一轮也重测直连。每席 500 次操作，经 Gate 的对线 P95 为 21.05–21.11 ms，团战 P95 为 20.96–21.06 ms；重连全量单列，十席回到原状态，没有重复结算。它验证 DS 链路，不代表 Lockstep 已经走过同一入口，也不能用短局回环数据证明线上容量达标。

## 3. 现有 Lockstep 示例：架构与领域建模

以下是既有双英雄和 5v5 工程的实现细节；下图画的是直连测试，不是上文推荐的 Gate Dual 部署图。两条路线都不应每帧把英雄血量、位置写进永久 `Player` 档，也不能让客户端直接决定胜负。

```mermaid
flowchart LR
    M[service/match\n分区匹配 Commit / CommitAcross] --> D[BattleDirectory\nMatchID → 永久 RoundID]
    D --> R[权威 BattleRound\n选角 / 宿主 Epoch / 已提交帧日志]
    P1[原服 Player SID 1000..N] -->|校验成员与静态 SID| H[Battle Host Room\n单 goroutine + lockstep.Match]
    H -->|先提交再广播| R
    H <-->|房间 KCP\n三帧广播 / 可靠输入与恢复| C[10 名客户端\nFrameAssembler + 确定性模拟]
    R -->|终态 Award 清单| P1
    P1 -->|pipelined 写钱包与回执| W[(WAL / Mongo)]
```

**测试边界：现有 Lockstep 5v5 夹具直连房间 KCP，不经 Gate Dual。** [5v5 网络夹具](../../scripts/testdata/moba/arena_network_test.go.txt)用 `nettransport.ListenKCP` / `DialKCP` 建连，再把连接绑定到 `KCPTransport` 的房间 Session。输入走可靠通道，实时广播走不可靠数据报；启用恢复时，追帧页和快照也走可靠通道。[房间宿主](../../scripts/testdata/moba/room.go.txt)设置 `RedundancyDepth: 3`：一次广播最多包含当前帧和前两帧，不是给同一网络包发三个副本。独立可选的 [Gate KCP Hybrid / RM01](../networking/gateway-dual-transport.md) 只用于玩家到 Gate，不替换此处的房间监听，也不为 5v5 提供换网续传。

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 排队票与成局成员 | `service/match`（`Enqueue` / `Commit` / `CommitAcross`） | 票集合即成局幂等身份；大队列按段位/地区拆 `Partition`，放宽匹配用 `CommitAcross` |
| 比赛永久路由 | `BattleDirectory` Entity（`EntityCategoryWorld`） | `match.retention`（默认 10 分钟）过期后匹配记录会清理，开局先 Reserve 永久 `RoundID` |
| 选角、宿主代际、已提交输入帧 | `BattleRound` Entity（`EntityCategoryWorld`，固定权威进程） | 仅在权威进程加载；持久化的是输入帧与参考快照，而非客户端状态 |
| 局内房间与连接绑定 | Battle Host 上的 `Room` + `lockstep.Match` | 单所有者 goroutine + 有界邮箱（32 条），不加实体锁运行帧循环 |
| 局内模拟与客户端补帧 | 业务参考模拟 `State.Apply` + 客户端 `FrameAssembler` | 纯整数、固定 seat 顺序、不读墙钟；缺口补齐前绝不向前模拟 |
| 局外金币、战绩与奖励回执 | `Player`（`wallet` 模块 + `Wins` / `Losses` + `MobaRewards`） | 双英雄同服结算用 `MatchResult` + 多实体事务；5v5 跨服按 `RoundID` 逐人 `pipelined` 到账 |

### 示例工程的组装入口

标准起盘命令：复用 `wallet` 承载局外金币，核心 Lockstep 房间、确定性参考模拟、对局目录与跨分区匹配由业务层组装：

```bash
roost project new moba-practice -module example.com/moba-practice -out moba-practice -template game
cd moba-practice
roost module add wallet
roost add entity MatchResult -category world && roost add dao MatchResult     --entity MatchResult
# 5v5 持久对局与跨宿主路由再添加目录与对局实体
roost add entity BattleDirectory -category world && roost add dao BattleDirectory --entity BattleDirectory
roost add entity BattleRound -category world && roost add dao BattleRound     --entity BattleRound
```

`MatchResult`、`BattleDirectory`、`BattleRound` 建的时候都用 `-category world` 放进 `entity.EntityCategoryWorld`，锁档低于 `Player`，多实体结算时无死锁风险。分类写进 EntityID，登记后不能改，所以在 `roost add entity` 时定。

### 跨分区放宽匹配（`CommitAcross`）

若业务按段位档拆分 `Queue.Partition`（每分区一个 Redis 键），主分区凑不齐且等待超时后，**不要对两个分区分别 `Commit`**（任何一边失败会留下半局），而应使用一次多键原子的 `CommitAcross`：

```go
// 主分区人满走 Commit；等待超时放宽时，连同相邻分区一次 CommitAcross 原子成局
func FormRelaxed(ctx context.Context, matcher svcmatch.Matchmaker, home, neighbour svcmatch.Queue, relax bool) (svcmatch.Match, bool, error) {
	own, err := matcher.Candidates(ctx, home, home.GroupSize)
	if err != nil {
		return svcmatch.Match{}, false, err
	}
	if len(own) == home.GroupSize {
		ids := make([]string, 0, len(own))
		for _, t := range own {
			ids = append(ids, t.ID)
		}
		m, err := matcher.Commit(ctx, home, ids)
		return m, err == nil, ignoreMatchRace(err)
	}
	if !relax {
		return svcmatch.Match{}, false, nil
	}
	extra, err := matcher.Candidates(ctx, neighbour, home.GroupSize-len(own))
	if err != nil || len(own)+len(extra) < home.GroupSize {
		return svcmatch.Match{}, false, err
	}
	refs := make(svcmatch.TicketRefs, 0, home.GroupSize)
	for _, t := range append(own, extra...) {
		refs = append(refs, svcmatch.TicketRef{Queue: t.Queue, TicketID: t.ID})
	}
	m, err := matcher.CommitAcross(ctx, refs)
	return m, err == nil, ignoreMatchRace(err)
}
```

### 房间所有者循环与同服结算

`lockstep.Match` 无内部锁，必须由房间所有者 goroutine 串行调用，且**绝不在 Nest handler 或持实体锁期间驱动 Tick**：

```go
// onCommand 仅在房间所有者 goroutine 调用；输入先过业务语法与迟到上限
func onCommand(room *lockstep.Match, session nettransport.SessionID, c lockstep.Command) error {
	if c.Operation == lockstep.OpInput {
		return moba.Submit(room, uint64(session), c.Frame, c.Payload)
	}
	return room.HandleCommand(session, c)
}

// tick 切一帧并推进服务器参考模拟
// 注意：除 ErrMatchClosed 外，Tick 返回的错误只代表部分接收者发送/追帧失败，帧已切出，参考模拟必须照样应用
func tick(ctx context.Context, room *lockstep.Match, reference *moba.State) error {
	frame, sendErr := room.Tick(ctx)
	if errors.Is(sendErr, lockstep.ErrMatchClosed) {
		return sendErr
	}
	if err := reference.Apply(frame); err != nil {
		return err
	}
	return sendErr
}
// settle 在参考模拟结束后结算：resultID 与 matchKey 来自开局时保存的服务端路由，绝不取客户端上报值
func settle(ctx context.Context, client nest.Client, reference *moba.State, resultID int64, seatPlayers [2]int64, matchKey string) error {
	winner, digest, err := reference.Result() // 未结束返回错误；winner == 0 表示无胜者
	if err != nil {
		return err
	}
	s := syncsender.NewMobaSettlementSender(client)
	if winner == 0 {
		return s.MultiSync_MOBASettle(ctx, resultID, seatPlayers[0], seatPlayers[1], matchKey, digest, true)
	}
	return s.MultiSync_MOBASettle(ctx, resultID, seatPlayers[winner-1], seatPlayers[2-winner], matchKey, digest, false)
}
```

> `settle` 是同步 Nest 请求，不能在 handler 内部调用（否则返回 `ErrSyncInHandler`）。局外胜者奖励通过 `Wallet().Add(10)` 发放，由 `MatchResult` 终态防重。

### 5v5 持久对局与跨服原服奖励

在需要崩溃续赛和独立 battle host 的 5v5 架构中，核心是“**先提交权威再广播**”与“**原服 `pipelined` 逐人发奖**”：

```mermaid
sequenceDiagram
    participant Host as Battle Host (Room / Epoch N)
    participant Auth as 权威 BattleRound (WAL async)
    participant Cli as 客户端 (KCP / Reliable)
    participant Orig as 原服 Player (WAL pipelined)
    Host->>Host: Match.Tick 切帧，广播包暂存
    Host->>Auth: Sync_MOBARound(Op="frame", HostSID, Epoch)
    alt 权威提交成功
        Auth-->>Host: 返回已提交帧与参考状态，更新 CommittedFrame
        Host-->>Cli: 发出暂存的实时帧广播
    else 提交失败或结果未知
        Host->>Host: 立即关闭房间、丢弃广播，回查权威并 resume / handoff
    end
    Note over Auth,Orig: 对局结束产生权威 Award 清单后
    Orig->>Orig: Sync_MOBAAward（pipelined）：fsync 写入 Wallet + MobaRewards 回执
    Orig->>Auth: Sync_MOBARound(Op="ack", Seat, Digest)
```

1. **目录防重开局**：成局后先调 `Sync_MOBAReserveRound(directoryID, matchID, candidateID, binding)`，已登记的比赛直接返回原 `roundID` 并作废本次候选号；绑定参数（成员/种子/版本）变化则拒绝。
2. **宿主代际隔离**：宿主重启调用 `resume`、切换宿主调用 `handoff`，均在 `BattleRound` 实体锁内将 `Epoch + 1`。旧宿主后续提交直接被权威拒绝且不发广播。
3. **原服 `pipelined` 到账**：`handlerMOBAAward(player IMobaPlayerEntity, award moba.Award)` 声明 `durability=pipelined`，保证奖励与 `MobaRewards` 永久回执落盘（fsync）后才回复调用方去确认 seat；若中途崩溃，补发调度按同一 `award` 重投即可，由 `MobaRewards` 幂等去重（不用 `wallet.Apply` 的短期 128 条窗口）。若工程设置了非空 `nest.pipelined.allowlist`，须把 `MOBAAward` 加入其中。

5v5 持久对局跨进程协作的核心调用骨架（`openRound` 跑在权威进程，`hostRound`/`tick` 跑在 battle host，`deliverAward` 跑在 Player 原服）：

```go
// 1. 权威进程：开局先在 BattleDirectory 固定 RoundID，再初始化 BattleRound
func openRound(ctx context.Context, authority nest.Client, directoryID int64, matchID string, candidate int64, initial moba.Change) (int64, moba.Round, error) {
	s := syncsender.NewMobaRoundSender(authority)
	roundID, err := s.Sync_MOBAReserveRound(ctx, directoryID, matchID, candidate, moba.RoundBinding(initial))
	if err != nil {
		return 0, moba.Round{}, err
	}
	record, err := s.Sync_MOBARound(ctx, roundID, initial)
	return roundID, record, err
}

// 2. Battle Host：用已提交帧重建 Room（不对外广播），再经单所有者 Actor 驱动 Tick
func hostRound(record moba.Round, persist moba.PersistRound, wire nettransport.DatagramSender) (*moba.Actor, error) {
	room, err := moba.RecoverRoom(record, persist, wire) // 需要快照追帧时改用 RecoverRoomWithSnapshots
	if err != nil {
		return nil, err
	}
	return moba.NewActor(room), nil
}

// 3. Player 原服：回查权威终态 Award，先 pipelined 落盘资产与回执，再向权威确认 seat
func deliverAward(ctx context.Context, origin nest.Client, seat int, award moba.Award, ackSeat func(ctx context.Context, seat int, digest string) error) error {
	if err := syncsender.NewMobaRoundSender(origin).Sync_MOBAAward(ctx, award.Member.PlayerID, award); err != nil {
		return err
	}
	return ackSeat(ctx, seat, award.Digest)
}
```

### 追帧、快照与持久补帧选型对照

| 断线恢复策略 | 适用场景 | 行为与约束 |
| --- | --- | --- |
| 5v5 三帧广播（`RedundancyDepth: 3`） | 最多连续漏收前两帧，又收到覆盖缺口的后续广播 | 客户端 `FrameAssembler` 按帧号去重、按序模拟；缺口超出广播窗口再追帧 |
| 可靠追帧页（`OpCatchup`） | 断线仍在 `HistoryRetainFrames` 窗口内 | 经可靠通道分页下发（每页最多 64 帧），受 `CommittedFrame` 上界约束 |
| 检查点快照（`SnapshotProvider`） | 断线超窗或客户端丢失本地状态 | `Recovery` 零值即 auto，越界自动发快照，多会话共用一次取快照，从检查点帧 +1 续帧 |
| 业务持久日志分页（`replay`） | 审计回放、延迟观战或无快照能力客户端 | 从权威日志每页至多 64 帧重算，长局客户端重算成本高 |

> **关键源码阅读顺序**：[simulation.go](../../scripts/testdata/moba/simulation.go.txt)（双英雄模拟）→ [settlement.go](../../scripts/testdata/moba/settlement.go.txt)（多实体结算）→ [directory.go](../../scripts/testdata/moba/directory.go.txt) & [round.go](../../scripts/testdata/moba/round.go.txt)（5v5 路由与帧日志）→ [room.go](../../scripts/testdata/moba/room.go.txt)（先提交后广播宿主）→ [round_handlers.go](../../scripts/testdata/moba/round_handlers.go.txt)（事务与 `pipelined` 领奖）。

### Lockstep 示例的一致性、容灾与扩展要点

1. **输入去重窗与迟到上限**：`lockstep.Sequencer` 仅在 `ReplayHorizon`（64 帧）内记住已处理帧号，超窗重传会被当新输入。业务层必须限制允许迟到的帧数（例如 2 帧或 5v5 只收当前未切帧），并让 `State.Apply` 先校验整帧合法性再改状态，防止后一个坏输入污染前半帧。
2. **长断线恢复：历史窗口、快照与已提交门**：
   - `HistoryRetainFrames` 默认 3600 帧（60Hz 下 60 秒）。客户端起点早于历史窗口时，未配 `SnapshotProvider` 返回 `ErrCatchupUnservable`；配置 `SnapshotProvider` 后（`Recovery` 零值即 auto），Match 自动下发服务器参考模拟检查点快照，客户端恢复后从检查点帧 +1 续帧（多会话并发请求共享一次快照生成）。
   - 若 Room 实行“先提交再广播”，必须配置 `MatchConfig.CommittedFrame`（**已提交门**），把追帧页与快照上界卡在权威已提交帧，避免后台追帧 goroutine 把刚切出尚未提交的帧提前发出；宿主应每 Tick 同步提交，确保落后切帧不超过 `RedundancyDepth - 1`。
3. **整机掉电丢 WAL 尾部处理**：`BattleRound` 帧提交用 `async` 时，进程崩溃不丢已广播帧，但整机掉电可能丢最后一个组提交间隔内已广播的帧，导致客户端领先权威 1 帧。恢复后宿主 `resume` 换代，客户端通过 `FrameAssembler.ResumeAfterSnapshot` 按新权威快照重置帧号即可无缝接回。
4. **传输背压选型（KCP / 嵌入 TCP / 独立 Gate）**：
   - **直连测试传输**：5v5 回归夹具使用 `nettransport.KCPTransport`。框架另保留房间 `nettransport.QUICTransport`；它不是玩家 QUIC 入口，5v5 不使用它。KCP / QUIC 房间可靠通道都能随链路施加背压；示例固定密钥和回环绑定仅供测试，生产鉴权、分发密钥与绑定 Session 由房间宿主负责。
   - **其他 Lockstep 接线**：嵌入 TCP 的 `lockstep.TCPSender` 可按写入进展发送恢复数据；独立 Gate 经 NATS 的通道只做准入，快照按 `UnpacedBytesPerTick` 固定节流，不提供端到端写回执。两者都不是本例的房间链路，详见[同步指南](../core/sync.md)。
5. **反作弊与战争迷雾边界**：`ReportHash` 的多数一致与 `NoMajority` 仅用于发现状态分歧，不能当作反作弊证明。全输入帧同步会把所有输入下发给客户端，客户端修改内存即可透视迷雾；强信息隐藏需求必须改用服务端权威状态同步。

### 示例之外：业务需自补项

- **匹配与对局政策**：MMR 算法、位置/角色匹配、放宽阈值、正式排位的禁选顺序、重开与投降规则、跨 SID 全服路由目录归档。
- **长局帧日志存储**：示例中 `BattleRound` 每帧重写整段输入日志并从第 1 帧重算（上限 600 帧），无固定 tick 预算保证。正式长局需改为分段日志 + 周期检查点 + 批量提交。
- **权威进程高可用与常驻补发**：业务 `Epoch` 仅隔离 battle host，`BattleRound` 本身是单写 WAL，框架不内置权威自动选主/HA，也不提供扫描未确认 seat 的常驻奖励补发服务。
- **战斗内容与生产网络**：英雄/技能/装备配置、碰撞与目标选择、生产级 KCP 鉴权与加密、真实总线 ACL（保护 `FromSID`）、目标 5v5 并发规模下的 tick 耗时与弱网长稳压测。

### 运行端到端示例（仅 Lockstep 路线）

默认模式不连接 Mongo/NATS，也不需要 Gate Dual 配置。在仓库根目录运行；脚本生成工程，在回环房间 KCP 上验证 5v5 联网，并检查双英雄与 5v5 共 29 个 MOBA 场景通过，另做 `wallet` 模块自检：

```bash
bash scripts/test-moba-generated.sh
# 成功后保留生成的工程
ROOST_MOBA_KEEP=1 bash scripts/test-moba-generated.sh
```

真实多进程演练模式（需隔离 Mongo 副本集，增加 `ROOST_MOBA_ROUTING=1` 时还需隔离 NATS；覆盖跨进程结算、掉电丢尾重置、SIGKILL 后从 WAL 恢复续赛与快照、交接时快照在途取消、以及 5 进程跨 SID 路由与原服崩溃重投）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_MOBA_REAL=1 bash scripts/test-moba-generated.sh

export ROOST_DATAENGINE_IT_NATS_URL="nats://..."
ROOST_MOBA_REAL=1 ROOST_MOBA_ROUTING=1 bash scripts/test-moba-generated.sh
```

框架底层 Lockstep / KCP / 嵌入 TCP 追帧与快照回归测试：

```bash
GOWORK=off go test -race -count=1 ./framework/sync/lockstep ./framework/sync/nettransport
```
