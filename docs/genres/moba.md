# MOBA 实战指南

MOBA 等强竞技对局后端的核心设计原则是**彻底分离局内实时循环与局外持久资产**：局内采用单所有者 Lockstep 帧同步与服务器参考模拟裁决胜负，局外通过 Nest 多实体事务把战绩与奖励回写到玩家所在原服。本指南涵盖从匹配成局、帧同步与快照追帧，到 5v5 持久对局交接与跨服奖励到账的完整落地方式。

快速生成并保留一套可编译的 MOBA 示例工程（包含双英雄入门与 5v5 三路完整链路）：

```bash
ROOST_MOBA_KEEP=1 bash scripts/test-moba-generated.sh
```

登录、通用资产与基础持久化的接法可参考 [SLG](slg.md) 与 [MMORPG](mmorpg.md)；完整的服务参考工程见 [game-demo](../../demo/README.md)。

## 1. 架构与领域建模

对局系统切忌两件事：**每帧把英雄血量/位置写进玩家 DAO**，以及**轻信客户端上报的胜负或 hash 直接发奖**。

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

**5v5 局内走房间 KCP，不经 Gate Dual。** [5v5 网络夹具](../../scripts/testdata/moba/arena_network_test.go.txt)用 `nettransport.ListenKCP` / `DialKCP` 建连，再把连接绑定到 `KCPTransport` 的房间 Session。输入走可靠通道，实时广播走不可靠数据报；启用恢复时，追帧页和快照也走可靠通道。[房间宿主](../../scripts/testdata/moba/room.go.txt)设置 `RedundancyDepth: 3`：一次广播最多包含当前帧和前两帧，不是给同一网络包发三个副本。独立可选的 [Gate KCP Hybrid / RM01](../networking/gateway-dual-transport.md) 只用于玩家到 Gate，不替换此处的房间监听，也不为 5v5 提供换网续传。

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 排队票与成局成员 | `service/match`（`Enqueue` / `Commit` / `CommitAcross`） | 票集合即成局幂等身份；大队列按段位/地区拆 `Partition`，放宽匹配用 `CommitAcross` |
| 比赛永久路由 | `BattleDirectory` Entity（`EntityCategoryWorld`） | `match.retention`（默认 10 分钟）过期后匹配记录会清理，开局先 Reserve 永久 `RoundID` |
| 选角、宿主代际、已提交输入帧 | `BattleRound` Entity（`EntityCategoryWorld`，固定权威进程） | 仅在权威进程加载；持久化的是输入帧与参考快照，而非客户端状态 |
| 局内房间与连接绑定 | Battle Host 上的 `Room` + `lockstep.Match` | 单所有者 goroutine + 有界邮箱（32 条），不加实体锁运行帧循环 |
| 局内模拟与客户端补帧 | 业务参考模拟 `State.Apply` + 客户端 `FrameAssembler` | 纯整数、固定 seat 顺序、不读墙钟；缺口补齐前绝不向前模拟 |
| 局外金币、战绩与奖励回执 | `Player`（`wallet` 模块 + `Wins` / `Losses` + `MobaRewards`） | 双英雄同服结算用 `MatchResult` + 多实体事务；5v5 跨服按 `RoundID` 逐人 `pipelined` 到账 |

## 2. 模块复用与核心实现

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

排位队列应按段位档拆分 `Queue.Partition`（每分区一个 Redis 键）。主分区凑不齐且等待超时后，**不要对两个分区分别 `Commit`**（任何一边失败会留下半局），而应使用一次多键原子的 `CommitAcross`：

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

## 3. 一致性、容灾与扩展要点

1. **输入去重窗与迟到上限**：`lockstep.Sequencer` 仅在 `ReplayHorizon`（64 帧）内记住已处理帧号，超窗重传会被当新输入。业务层必须限制允许迟到的帧数（例如 2 帧或 5v5 只收当前未切帧），并让 `State.Apply` 先校验整帧合法性再改状态，防止后一个坏输入污染前半帧。
2. **长断线恢复：历史窗口、快照与已提交门**：
   - `HistoryRetainFrames` 默认 3600 帧（60Hz 下 60 秒）。客户端起点早于历史窗口时，未配 `SnapshotProvider` 返回 `ErrCatchupUnservable`；配置 `SnapshotProvider` 后（`Recovery` 零值即 auto），Match 自动下发服务器参考模拟检查点快照，客户端恢复后从检查点帧 +1 续帧（多会话并发请求共享一次快照生成）。
   - 若 Room 实行“先提交再广播”，必须配置 `MatchConfig.CommittedFrame`（**已提交门**），把追帧页与快照上界卡在权威已提交帧，避免后台追帧 goroutine 把刚切出尚未提交的帧提前发出；宿主应每 Tick 同步提交，确保落后切帧不超过 `RedundancyDepth - 1`。
3. **整机掉电丢 WAL 尾部处理**：`BattleRound` 帧提交用 `async` 时，进程崩溃不丢已广播帧，但整机掉电可能丢最后一个组提交间隔内已广播的帧，导致客户端领先权威 1 帧。恢复后宿主 `resume` 换代，客户端通过 `FrameAssembler.ResumeAfterSnapshot` 按新权威快照重置帧号即可无缝接回。
4. **传输背压选型（KCP / 嵌入 TCP / 独立 Gate）**：
   - **房间传输**：5v5 选择旧 `nettransport.KCPTransport`。框架另保留房间 `nettransport.QUICTransport`；它不是玩家 QUIC 入口，5v5 不使用它。KCP / QUIC 房间可靠通道都能随链路施加背压；示例固定密钥和回环绑定仅供测试，生产鉴权、分发密钥与绑定 Session 由房间宿主负责。
   - **其他 Lockstep 接线**：嵌入 TCP 的 `lockstep.TCPSender` 可按写入进展发送恢复数据；独立 Gate 经 NATS 的通道只做准入，快照按 `UnpacedBytesPerTick` 固定节流，不提供端到端写回执。两者都不是本例的房间链路，详见[同步指南](../core/sync.md)。
5. **反作弊与战争迷雾边界**：`ReportHash` 的多数一致与 `NoMajority` 仅用于发现状态分歧，不能当作反作弊证明。全输入帧同步会把所有输入下发给客户端，客户端修改内存即可透视迷雾；强信息隐藏需求必须改用服务端权威状态同步。

## 4. 框架边界（业务需自补项）

- **匹配与对局政策**：MMR 算法、位置/角色匹配、放宽阈值、ban/pick、重开与投降规则、跨 SID 全服路由目录归档。
- **长局帧日志存储**：示例中 `BattleRound` 每帧重写整段输入日志并从第 1 帧重算（上限 600 帧），无固定 tick 预算保证。正式长局需改为分段日志 + 周期检查点 + 批量提交。
- **权威进程高可用与常驻补发**：业务 `Epoch` 仅隔离 battle host，`BattleRound` 本身是单写 WAL，框架不内置权威自动选主/HA，也不提供扫描未确认 seat 的常驻奖励补发服务。
- **战斗内容与生产网络**：英雄/技能/装备配置、碰撞与目标选择、生产级 KCP 鉴权与加密、真实总线 ACL（保护 `FromSID`）、目标 5v5 并发规模下的 tick 耗时与弱网长稳压测。

## 5. 运行端到端示例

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
