# MOBA 框架学习与验收

本文写给准备用 core 开发 MOBA 等对局类游戏的服务端工程师。第一部分“学习”沿一场对局讲：输入由谁准入，怎样按帧排序，客户端怎样补缺帧，谁判胜负，怎样不重复结算。每一步都给出阅读顺序和能编译的调用示例。第二部分“验收”说明每个验收入口覆盖什么、不覆盖什么。

最快的上手方式是在仓库根目录生成练习工程，跑完全部场景并保留工程以便阅读（步骤见 §4.1）：

```bash
ROOST_MOBA_KEEP=1 bash scripts/test-moba-generated.sh
```

本篇只讲 Lockstep 对局、匹配和结算。登录、资产、持久化和服务接入的共同接法见 [SLG](SLG-INTEGRATION.md) 与 [MMORPG](MMORPG-INTEGRATION.md) 手册。

业务玩法不在公共框架里，生成器也不生成这些业务文件。下文的夹具只放在 [scripts/testdata/moba](../../scripts/testdata/moba/)，分两层：

- **单路双英雄入门**：Lockstep 输入、追帧和同进程多实体结算。
- **5v5 三路**：在入门之上加准备与 ban / pick、比赛目录与持久对局、提交后广播、battle host 代际与交接、Player 原服奖励回执。

英雄、兵线、塔、基地、技能、装备、野区、投降规则、伤害、帧数和账本上限都是样例，正式游戏自己定义。夹具不是现成的 5v5 产品，没有预设目标帧率、玩家规模、延迟预算或部署拓扑。完整的参考应用是 [game-demo](../../demo/README.md)。

练习工程按“装模块，只手写模块没覆盖的部分”来组织：

| 部分 | 来源 |
| --- | --- |
| 局外金币 | `wallet` 模块。结算和原服奖励给胜者的 +10 走 `Wallet().Add` |
| 战绩 `Wins` / `Losses`、原服奖励账本 `MobaRewards` | 手写，加在 `PlayerDao` 上 |
| Lockstep 对局 | 手写。夹具和 Lockstep 房间直接用 `framework/sync/lockstep`，不改用 `gameplay/skill` 的 `Stepper` |
| 参考模拟、宿主与恢复、对局目录、结算记录 | 手写 |
| 跨分区成局 | 手写，用 `service/match`。`matchmaking` 模块只做本 sid 内的匹配 |

## 第一部分：学习

### 1. 先读什么

基础阅读顺序：[入门](../GETTING-STARTED.md) → [Nest / Entity](guide/02-nest-entity.md) → [DataEngine](guide/03-dataengine.md) → [同步指南](guide/04-sync.md)的 Lockstep 一节 → 本文。

Lockstep 源码先读 [Match](../../framework/sync/lockstep/match.go)、[Sequencer](../../framework/sync/lockstep/sequencer.go)、[FrameAssembler](../../framework/sync/lockstep/assembler.go)，再按 §4.2 的顺序读业务夹具。

### 2. 对局里的状态归谁

一场对局里有两类状态，接法完全不同：

- **局内状态**：英雄血量、位置、兵线、塔。服务器参考模拟和客户端按同一输入序列各自计算。
- **局外事实**：奖励、战绩、本场结算身份。经 Nest 多实体事务写进 DAO，由 DataEngine 持久化。

最常见的错误是把两者混在一起，比如每帧把局内状态当资产写 DAO，或者让客户端上报胜负后直接发奖。

双英雄入门里，局内状态完全不落盘。5v5 例子为了崩溃后能续赛，把**输入帧日志**作为一条对局事实，提交到固定权威的 BattleRound 实体（§5.6）。日志旁边存的参考快照可以由日志重算。持久化的仍然是输入，不是客户端上报的状态。

| 状态 | 拥有者与框架能力 | 怎样使用 |
| --- | --- | --- |
| 排队票、成局成员 | `service/match` 的 Store（Enqueue / Cancel / Candidates / Commit / CommitAcross） | 已鉴权的主体排队。Commit 原子地把一个分区里的一组票变成一场比赛；放宽匹配时，CommitAcross 原子地跨同一逻辑队列的几个分区成局（§5.1） |
| 谁控制哪个 seat | `lockstep.Match` 的 Attach / Detach / AttachSpectator | 鉴权层把连接的 SessionID 绑定到 seat。重新 Attach 后，旧 SessionID 失去控制权 |
| 每帧的权威输入 | `lockstep.Sequencer`（Match 内部） | 按 seat 排序、窗口准入、有界重放去重；Tick 切出一帧 |
| 局内模拟状态 | 业务参考模拟（本例 `State.Apply`） | 只接受连续帧。用整数、固定 seat 顺序和逻辑帧，不读墙上时钟，不依赖 map 遍历顺序 |
| 客户端已收到哪些帧 | 客户端 `FrameAssembler` | 冗余包去重，按帧号补齐缺口。缺口补齐前不能向前模拟 |
| 本场结算事实、奖励与战绩 | 生成的 MatchResult / Player DAO + 多实体 Sender + Nest undo + DataEngine | 胜负与摘要只来自服务器参考模拟。结算身份、奖励、战绩在同一事务里写 |
| 5v5：Match ID → 对局实体 | 业务 BattleDirectory 实体（生成 DAO / Sender） | 开局先 Reserve 一个固定映射，重试和恢复都拿回原来的 Round ID（§5.5） |
| 5v5：成员、选角、宿主、已提交帧 | 业务 BattleRound 实体，只在固定权威进程加载 | 每个变化经 `Sync_MOBARound` 在实体锁内校验 HostSID / Epoch 后提交，缺省 async（§5.6、§5.7） |
| 5v5：房间与连接绑定 | battle host 上的业务 Room / Actor / HostEndpoint，内含一个 `lockstep.Match` | 单 goroutine，固定 32 条邮箱。Match 切帧后，等权威提交成功再广播 |
| 5v5：每名玩家的奖励回执 | 各自原服的 Player 实体（`MobaRewards` 字段） | 原服回查权威终态后调 `Sync_MOBAAward`，资产与回执在同一事务里写，再向权威确认 seat（§5.8） |

### 3. 场景与框架对照

| MOBA 场景 | 对应框架 | 如何接入 | 业务与保证边界 |
| --- | --- | --- | --- |
| 登录与选角 | account、玩家接入、静态 Player sid | 已鉴权会话绑定 Player，再由比赛成员表分配 seat | 不能信任客户端自报的 seat。账号 ID、裸 PlayerID、完整 EntityID、seat、传输 SessionID 是不同的身份 |
| 排队、取消、成局 | [service/match](../../service/match/store.go) Store + `FirstComeGrouping` | Enqueue → Candidates → Grouping → Commit。大队列按段位档或地区分区，放宽匹配用 CommitAcross。票集合就是成局的提交身份（§5.1） | 队伍角色、MMR、公平性、分区维度、何时放宽、目标 battle host 都由业务定义。匹配记录只保留 `match.retention`，长期路由由业务自己保存 |
| 准备、ban / pick（5v5） | 业务 BattleRound 状态机 | `pick` / `ready` / `ban` / `start` / `expire` 都是 `Sync_MOBARound` 的 Change，`Now` 由服务端注入 | 每队五人、队内英雄不重复、每队一名队长 ban 一个、改选角清 ready、过期取消，这些都是样例政策 |
| 开房与输入准入 | `lockstep.NewMatch`、`Match.HandleCommand` | Match 只在一个所有者 goroutine 上串行调用。`HandleCommand` 按 SessionID 找 seat，旁观者只能追帧 | 不要在 Nest worker 或 Entity 锁内驱动 Tick。房间队列、断线和关闭由宿主管理 |
| 移动、普攻与技能 | 业务输入 codec + 参考模拟 | 命令只带动作、目标类别和移动方向。语法在 `Submit` 校验，射程、冷却、消耗在 `Apply` 校验 | 框架只检查输入字节长度（`MaxInputBytes`），不知道英雄能否攻击。伤害与金币不能由客户端上报 |
| 兵线、塔与基地 | 业务 `State.Apply` | 用整数状态、固定 seat 次序和逻辑帧。塔未摧毁时基地不受击，基地归零才产生胜者 | NPC、技能、装备和防御机制不放进公共 Lockstep。本例同一帧内的先后顺序不是平衡方案 |
| 实时广播与短暂丢包 | `Match.Tick`、冗余广播（`RedundancyDepth`）、`FrameAssembler` | Tick 返回本帧输入，服务器与客户端按同一顺序模拟。冗余深度为 N 时，能补上至多 N-1 个连续丢包 | 客户端只能应用连续帧，不能跳过缺口自行向前模拟 |
| 断线、换连接与追帧 | Attach、可靠通道（`Reliable`）、`StartCatchup` / `OpCatchup` | 新连接 Attach 后，从客户端 `FrameAssembler.Next()` 开始请求历史。每个会话同时只有一页在途，追帧期间不收实时帧 | 历史已被裁掉时：没配快照来源，以 `ErrCatchupUnservable` 明确失败；配了 `SnapshotProvider`，改发服务器参考模拟的检查点快照（§6） |
| 观战与分歧检测 | `AttachSpectator`、`ReportHash`、`OnDesync` | 旁观者能收帧、追帧，没有输入权。关键帧 hash 报告用来发现状态分歧 | 多数一致的 hash 不能当反作弊证明。两席不一致判为 `NoMajority`，怎么处理由业务决定 |
| 逻辑检查点 | 业务 `Snapshot` / `Restore` | 保存整个参考模拟和版本号，恢复后继续推进得到相同摘要 | 双英雄入门不持久化活动对局，快照只证明能从检查点恢复，进程崩溃后不能续赛 |
| 活动对局持久与续赛（5v5） | BattleRound 的输入帧日志 + 文件 WAL（async）；`RecoverRoom` 用公开 API 重放 | 每帧提交成功才广播。恢复时加载同一个 Round，`resume` / `handoff` 推进 Epoch，按已提交帧重建 Match | 每帧重写整段日志并重算，没有 tick 预算保证。只恢复已回复（已写进 WAL 文件）的帧。整机掉电可能丢掉最后一个组提交间隔里已经广播的帧（§5.6、§11） |
| 跨 sid battle host（5v5） | 业务 Epoch + 服务总线 RPC；Player 静态 sid 不动 | 原服核对成员与 sid 后，转发到当前 HostSID。交接由管理入口提交 `handoff` | 代际隔离由业务实现，没有用 Remote lease，权威进程也没有自动 HA。FromSID 依赖受信任的总线 |
| 胜负与无结果收口 | 服务器参考模拟 + 业务终态 | 运行中调 `Result` 返回错误。摧毁基地产生胜者，到帧数上限无胜者 | 不能只凭客户端报胜。放弃、投降、作弊、重开的政策由业务定义 |
| 奖励、战绩与重放 | 生成 DAO / Entity / Sender、Nest undo、DataEngine | 双英雄：MatchResult 实体保存本场身份、摘要和终态，与双方奖励、战绩在同一事务里写。5v5：以 Round ID 为身份，各原服逐人写回执 | 本场身份在开局时分配并保留，换一个 ID 会绕开幂等记录。5v5 跨服奖励逐人完成，十人之间没有原子性 |
| 持久恢复 | 文件 WAL、Mongo、冷加载 | 同一结算 ID 在新进程冷加载后重试，不再发奖励，不再累计战绩 | 缺省 async 的边界是写进 WAL 文件：进程崩溃不丢，整机掉电可能丢最后一个组提交间隔。Mongo 里可见还要等投影。结果未知时按原身份重试，不换新身份 |
| 传输选择 | `nettransport` 的 KCP / QUIC / UDP，`lockstep.TCPSender` | 本例用真实 loopback KCP。嵌入 TCP 时用 `TCPSender`（§6） | 玩家接入层（player TCP、独立 Gate）只提供 TCP。KCP 的监听、握手鉴权和 Session 绑定由宿主自己写 |

### 4. 跑通并阅读业务纵切

#### 4.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_MOBA_KEEP=1 bash scripts/test-moba-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印临时目录，生成工程在其中的 `project/` 下。运行失败时目录也会保留。

脚本的步骤就是一个新工程的接入方式。下面的 `roost` 是脚本从当前仓库编出的 CLI：

1. 运行 `roost project new moba-practice -module example.com/moba-practice -template game --skip-deps`，再运行 `go mod edit -replace github.com/tjbdwanghaibo/roost-core=<本仓库路径>`，让依赖指向本地仓库。脚本随后以 `-mod=mod` 运行；自己动手时执行一次 `GOWORK=off go mod tidy`。
2. 装模块：`roost module add wallet`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 来装。Player 实体和主 DAO 来自 game 模板，wallet 把 `Wallet` / `WalletLedger` 装在 `PlayerDao` 上，所以不需要 `add dao Player`。
3. 加实体和 DAO：`roost add entity MatchResult`、`roost add dao MatchResult --entity MatchResult`。5v5 再加 `roost add entity BattleRound`、`roost add dao BattleRound --entity BattleRound`、`roost add entity BattleDirectory`、`roost add dao BattleDirectory --entity BattleDirectory`。
4. 填 DAO 字段：
   - `db/def/player.go`：在 `PlayerDao` 末尾追加 `Wins` / `Losses`，5v5 再加奖励回执 `MobaRewards`。金币用 wallet 的 `Wallet`，不加 `Gold`。
   - `db/def/match_result.go`：`MatchKey` / `Digest` / `WinnerID` / `LoserID` / `Status`。
   - `db/def/battle_round.go` 与 `db/def/battle_directory.go`：各一个 `Payload`。
   - 骨架的逻辑库 `db=main` 不改。真实依赖模式下唯一的物理库由测试夹具的库映射给出。
5. 把 `game/entities/{match_result,battle_round,battle_directory}/entity.go` 注解里的 `category=entity.EntityCategoryOther` 改为 `category=entity.EntityCategoryWorld`。这些记录被多名玩家共同引用，锁序要低于 Player。
6. 放入业务代码：局内模拟与房间包 `game/modules/moba/`，结算 handler `game/handler/moba_settlement.go`，5v5 handler `game/handler/moba_round.go`。
7. 运行 `roost generate`，生成组件、访问器和 `MobaSettlementSender` / `MobaRoundSender`。之后脚本跑 `modules.sh verify`：wallet 自带场景的通过数必须等于 `modules/wallet/module.yaml` 里的 `verify.pass`，且没有 skip。

#### 4.2 阅读顺序

双英雄入门：

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1. 输入与模拟 | [simulation.go.txt](../../scripts/testdata/moba/simulation.go.txt) | 字节语法、存活、射程、冷却和资源分别在哪里校验？无输入的帧怎样推进？为什么整帧先校验再修改？ |
| 2. 匹配领域 | [matchmaking_test.go.txt](../../scripts/testdata/moba/matchmaking_test.go.txt) | 谁拥有票？取消怎样阻止入场？并发 Commit 为什么都成功却只有一场比赛？ |
| 3. 帧与恢复 | [simulation_test.go.txt](../../scripts/testdata/moba/simulation_test.go.txt) | 冗余去重、可靠追帧、旧连接、旁观者、历史过期和 hash 分歧怎样处理？ |
| 4. 真实 KCP | [network_test.go.txt](../../scripts/testdata/moba/network_test.go.txt) | 同一输入经过真实 socket 后，两个客户端与服务器参考状态能否收敛？ |
| 5. 结算事实 | [settlement.go.txt](../../scripts/testdata/moba/settlement.go.txt) | 谁能调用结算？本场身份、胜者与摘要怎样约束重放？ |
| 6. 并发与失败 | [settlement_test.go.txt](../../scripts/testdata/moba/settlement_test.go.txt) | 并发重试、换胜者、换摘要、事务拒绝回滚和无结果是否正确？ |

5v5 三路在双英雄之后读：

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 7. 三路规则 | [arena.go.txt](../../scripts/testdata/moba/arena.go.txt)、[arena_test.go.txt](../../scripts/testdata/moba/arena_test.go.txt) | 十个 seat 的固定次序、种子随帧推进、整帧先验在哪里？哪些是业务规则（换路、塔保护、野区、投降）？ |
| 8. 身份与路由 | [directory.go.txt](../../scripts/testdata/moba/directory.go.txt)、[round.go.txt](../../scripts/testdata/moba/round.go.txt) | Match ID、Round ID、PlayerID、静态 sid、seat、SessionID、HostSID / Epoch 各是什么？开局重试为什么仍指向同一局？加载时怎样重算日志核对快照？ |
| 9. 事务边界 | [round_handlers.go.txt](../../scripts/testdata/moba/round_handlers.go.txt)、[round_handlers_test.go.txt](../../scripts/testdata/moba/round_handlers_test.go.txt) | 帧、宿主代际与奖励回执在哪个实体锁、哪次提交里成为事实？ |
| 10. 宿主 | [room.go.txt](../../scripts/testdata/moba/room.go.txt) | 单所有者、有界邮箱、提交后广播、重连身份、排空怎样实现？恢复时怎样用公开 API 重建 Match？ |
| 11. 十个 KCP 客户端 | [arena_network_test.go.txt](../../scripts/testdata/moba/arena_network_test.go.txt) | 超过冗余深度的丢包怎样经可靠追帧回到同一摘要？ |
| 12. 真实进程 | [active/crash_test.go](../../scripts/testdata/moba/active/crash_test.go)、[active/routing_test.go](../../scripts/testdata/moba/active/routing_test.go) | SIGKILL 后从未投影的 WAL 恢复、旧宿主隔离、原服奖励半途崩溃怎样收口？ |

夹具里的样例规则如下，都是业务选择。

双英雄：

- 两个固定 seat，各有英雄、兵线、塔和基地。
- 攻击和技能只选敌方目标类别。
- 死亡后等 5 个逻辑帧复活。
- 5 金币可以买一次治疗。
- 塔未摧毁时基地不能受击。
- 600 帧无胜者即以无结果收口。
- 输入最多迟到 2 帧。

5v5：

- 每队五人，三路。只能在基地或河道换路。
- 每路的塔保护该路进攻基地。
- 击杀、补刀、推塔得局内金币与经验。最多买三次装备。
- 中路野怪给全队金币和限时增益。
- 同队四人在 30 帧内投降即判负。
- 600 帧无胜者即收口。
- 宿主只接受当前还没切出的帧，不收迟到输入。

#### 4.3 调用房间所有者与结算

下面的文件放进保留的生成工程（例如 `internal/mobaflow/flow.go`）可以直接编译。三个函数都只在房间所有者 goroutine 上调用。`client` 是当前服务的 Nest 客户端，EntityID 是完整 ID。

```go
package mobaflow

import (
	"context"
	"errors"

	syncsender "example.com/moba-practice/game/handler/syncsender"
	moba "example.com/moba-practice/game/modules/moba"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
)

// onCommand 处理一条已解码的客户端命令。session 是鉴权层绑定的传输会话，Match 据此找到 seat；
// 输入先过业务语法与迟到上限，追帧和 hash 报告直接交给 Match。
func onCommand(room *lockstep.Match, session nettransport.SessionID, c lockstep.Command) error {
	if c.Operation == lockstep.OpInput {
		return moba.Submit(room, uint64(session), c.Frame, c.Payload)
	}
	return room.HandleCommand(session, c)
}

// tick 切一帧并推进服务器参考模拟。Tick 的错误只说明部分接收者的发送或追帧失败：
// 这一帧已经切出并写进历史，参考模拟必须照样应用，否则服务器从这一帧起与客户端分歧。
func tick(ctx context.Context, room *lockstep.Match, reference *moba.State) error {
	frame, sendErr := room.Tick(ctx)
	if errors.Is(sendErr, lockstep.ErrMatchClosed) {
		return sendErr
	}
	if err := reference.Apply(frame); err != nil {
		return err
	}
	return sendErr // 交给宿主记录 / 告警
}

// settle 在参考模拟结束后结算。seatPlayers 是成局时按 seat 固定的两名玩家，resultID 是开局时分配的
// 本场结算 EntityID，matchKey 是成局的 Match ID；三者都来自服务端路由，不取客户端请求里的值。
func settle(ctx context.Context, client nest.Client, reference *moba.State, resultID int64, seatPlayers [2]int64, matchKey string) error {
	winner, digest, err := reference.Result() // 未结束返回错误；winner 为 0 表示无胜者
	if err != nil {
		return err
	}
	s := syncsender.NewMobaSettlementSender(client)
	if winner == 0 {
		// 无胜者也按固定 seat 次序传入两名玩家，只记录终态、不发获胜奖励。
		return s.MultiSync_MOBASettle(ctx, resultID, seatPlayers[0], seatPlayers[1], matchKey, digest, true)
	}
	return s.MultiSync_MOBASettle(ctx, resultID, seatPlayers[winner-1], seatPlayers[2-winner], matchKey, digest, false)
}
```

`Match` 不加锁。网络回调把命令投进有界的房间队列，由所有者 goroutine 依次调用 `onCommand` / `tick`。不要让网络回调和 Nest handler 并发访问同一个 Match，也不要持着玩家锁等待对局循环。

`settle` 是同步 Nest 请求，不能在 handler 内调用，否则框架返回 `ErrSyncInHandler`。

获胜奖励是 10 金币，记在 wallet 余额上（`Wallet().Add(10)`），和局内金币无关。正式的经济、排位积分和赛季要由业务建模。

#### 4.4 每个场景学什么

脚本缺省模式会运行下面全部场景，每个都必须实际执行并通过。验收入口和覆盖范围见 §10。

双英雄入门：

| 场景 | 业务建模 | 学到的框架契约 |
| --- | --- | --- |
| 匹配排队、取消与成局（`TestMOBAMatchmakingAdmissionCancellationAndCommit`） | 排队请求 ID 幂等；只有票主能取消；票 1 秒过期 | 重复排队不出第二张票；已取消或已过期的票不能入局；两个并发 Commit 都成功但指向同一 Match ID，成局后队列清空 |
| 输入身份、重放与窗口（`TestMOBAInputIdentityReplayAndWindow`） | 3 字节命令；最多迟到 2 帧 | 未绑定会话、超前帧（`ErrFrameTooEarly`）、坏字节被拒；同一输入重传不重复执行；重新 Attach 后旧会话失去控制权 |
| 冗余修复丢包（`TestMOBADeterministicDuelHealsLostBroadcasts`） | 两名英雄对打 80 帧，含死亡复活 | 丢掉 2 个广播、每包收两次，客户端靠冗余去重补齐，摘要与服务器一致；输入逆序到达仍按 seat 排序 |
| 断线追帧与旁观者（`TestMOBACatchupAndSpectatorCannotControlHeroes`） | 玩家在第 4 帧后断开，换连接重连 | 从 `Next()` 追帧后回到实时，与服务器同摘要；旁观者提交输入被拒 |
| 历史过期与分歧（`TestMOBAHistoryExpiryAndDesyncAreExplicit`） | 历史只保留 `MinHistoryRetainFrames` | 起点已被裁掉的追帧返回 `ErrCatchupUnservable`；两席 hash 不同判为 `NoMajority` |
| 推塔、基地与服务器结果（`TestMOBALaneTowersBaseAndServerResult`） | 单英雄推塔、拆基地 | 未结束不能结算；基地归零产生胜者和 64 位十六进制摘要；结束后不再接受帧 |
| 技能、商店与检查点（`TestMOBASkillCooldownShopAndCheckpoint`） | 技能冷却 3 帧、5 金币治疗 | 冷却内的第二次施法无效；快照恢复后继续推进，与原状态同摘要；后一个坏输入不让前半帧生效；未知版本的快照被拒 |
| 真实 KCP 收敛与 Robot 结算（`TestMOBAKCPRobotMatchSettlementAndClientResult`） | 两个客户端经 loopback KCP，客户端 1 刻意丢掉一段超过冗余深度的广播 | 输入经可靠通道、广播经 datagram、追帧经可靠通道；一次追帧后两个客户端与服务器参考摘要相同；随后经 Nest 幂等结算，向客户端发 PB 资产结果 |
| 并发结算重放与身份冲突（`TestMOBASettlementConcurrentReplayAndIdentity`） | 8 个并发的同身份结算 | 只发一次奖励、只记一次战绩；换胜者、换比赛 ID、换摘要都被拒 |
| 结算拒绝回滚（`TestMOBASettlementRollbackAndRetry`） | handler 改完状态后返回错误 | 结算身份、奖励与战绩全部回滚；同一身份随后可以重试成功 |
| 无胜者终态（`TestMOBANoWinnerSettlementNeverPays`） | 对局取消 | 终态保留（`Status=2`），重放不变，不发获胜奖励 |
| 完整服务器结果链（`TestMOBAServerReferenceSettlesTheFinishedRound`） | 排队成局 → 会话输入 → Match → 参考胜负 → 结算 | 结算用成局的 Match ID 作本场身份，重复结算只付一次 |

5v5 三路：

| 场景 | 业务建模 | 学到的框架契约 |
| --- | --- | --- |
| 十人成局与准备（`TestMOBAFivePlayerTeamsDraftAndMatchIdentity`） | 十张票成局；ban / pick / ready / 准备期限 | 同一票集合立即重放返回同一 Match ID；未全员 ready 不能开局、非队长不能 ban、禁用英雄不能选、队内不重复、对方可镜像；到期 `expire` 取消，且可生成无奖励终态；开局后选角不可改 |
| 三路目标、经济与复活（`TestMOBAArenaTargetingThreeLanesEconomyAndRespawn`） | 塔保护基地、跨路无效、野区团队增益、装备、击杀与复活 | 无效技能不消耗资源；一路塔倒不解除另两路的保护；推基地产生胜者。这些全是业务规则，框架只排序输入 |
| 日志重算与配置固定（`TestMOBAArenaReplayVersionSeedAndFogBoundary`） | 80 帧十人输入写进 Round | `DecodeRound` 重算日志：改快照、改规则版本、改种子都被拒；坏输入不会只生效半帧；`Visible` 只是展示规则 |
| 投降与到时（`TestMOBAArenaSurrenderAndTimeLimit`） | 同队四票投降；600 帧无胜者 | 终态后不再接受帧；到时 `Winner=0` |
| 十个 KCP 客户端（`TestMOBAFiveVFiveKCPClientsConvergeAfterCatchup`） | 十个客户端经 loopback KCP 打 120 帧，客户端 1 丢掉第 3～8 帧的广播 | 在第 9 帧发一次 `OpCatchup`，从 Match 历史（缺省保留窗口）经可靠通道补齐，十个客户端与服务器参考同摘要 |
| 断线超过历史窗口后经快照恢复（`TestMOBAFiveVFiveKCPClientsRecoverFromSnapshotAfterLongDisconnect`） | 窗口 64 帧；席位 2、8（各属一队）在第 40 帧后断线并关掉 KCP 会话，4 个窗口后换新会话重连，照常从第 41 帧请求追帧；服务端循环每 16 帧发布一份 Arena 检查点（`ArenaCheckpoints`） | Match 只配快照来源，`Recovery` 零值即 auto：越界时改发快照，两个等快照的会话共用一次取快照，各自 `RestoreArena` 并核对状态 hash，从检查点帧 +1 续帧到头部；局末十人与服务器参考同摘要。去掉快照来源时，同一请求报 `catch-up range trimmed from history` |
| 持久对局 Room 经已提交检查点快照恢复（`TestMOBAFiveVFiveRoomKCPClientsRecoverFromCommittedSnapshot`） | 十个 KCP 客户端经 `HostEndpoint` 接入 `RecoverRoomWithSnapshots` 建的 Room；席位 2、8 在第 40 帧后断线，4 个窗口后换新会话重连，照常从第 41 帧请求追帧（`catchup` 操作） | Room 的 Match 配已提交门 `MatchConfig.CommittedFrame`，以及提交后才发布的 Arena 检查点：越界时改发快照，两人共用一次取快照，从检查点帧 +1 续帧；可靠通道上每个包发送时都不超过已提交帧；局末十人与权威记录同摘要。用 `RecoverRoom`（不配快照）时，同一请求报 `no reliable sender for catch-up` |
| 提交后广播、结果未知停房间（`TestMOBAActiveRoundCommitBeforeBroadcastAndUnknownStopsRoom`） | 权威提交成功后回复丢失 | 广播只在权威提交后发出；提交结果未知时房间停止，不发这一帧，之后的 Tick 被拒；`resume` 后旧会话和已提交帧的输入被拒，`replay` 从帧 1 补齐，帧号接着往下走 |
| 交接隔离旧宿主（`TestMOBARoundHandoffFencesOldHostAndKeepsPlayerSID`） | 2000 → 2001 交接 | 旧宿主的下一次提交在权威实体锁内被拒，不广播；过期的交接请求被拒；错的 sid 不能绑定；同一已提交帧重放不重复追加，改过内容的同号帧被拒；成员与 sid 不变 |
| 原服奖励部分投递（`TestMOBAFiveVFiveAwardPartialDeliveryReplayAndIdentity`） | 先发三人，再整队重发两遍并确认 | 资产与回执只计一次；换胜者、发给别的 Player 都被拒 |
| 到账回复在记录持久之后（`TestMOBAAwardRepliesOnlyAfterItsRecordIsDurable`） | 提交器替身按 WAL 语义建模：async 只写进页缓存，pipelined 等用例 fsync 才完成票据；到账回复后才 ackSeat | `MOBAAward` 声明 `durability=pipelined`：持久之前不回复，ackSeat 时到账记录已经持久；退回 async 时报 `award replied while its WAL record (durability=async) was not durable` |
| 帧与快照一起回滚（`TestMOBARoundUndoRollsBackFrameAndCheckpoint`） | handler 写完帧后返回错误 | Nest undo 把整个 Round 载荷还原，随后同一帧可以重新提交 |
| 有界邮箱与排空（`TestMOBARoomMailboxBoundAndDrain`） | 一次提交卡住时涌入 40 个请求 | 超过 32 条立即 `ErrBusy`；`Stop` 等不到在途提交时返回 ctx 错误，不释放房间；排空后排队请求全部拒绝 |
| 比赛目录只分配一局（`TestMOBAMatchDirectoryConcurrentReservationKeepsOneRound`） | 8 个并发开局回调，各带一个候选 ID | 只登记一个 Round ID，其余拿回同一个；同一比赛换绑定、同一 Round 用于另一场、拿 Player ID 冒充 Round 都被拒 |
| 超过 64 帧的断线补齐与延迟观战（`TestMOBADurableReplayAndDelayedObserverBeyond64Frames`） | 100 帧后换连接；迟到的旧连接关闭 | 新绑定替换旧绑定，旧连接迟到的断开不会拆掉新绑定；`replay` 从持久日志每页至多 64 帧补齐到同摘要；观战需要 ACL，按延迟分页 |
| 奖励账本满后拒绝（`TestMOBARewardLedgerRefusesOverflowWithoutEvictingReceipts`） | 一名玩家已有 64 场回执 | 第 65 场被拒且资产不变，旧回执仍可重放，不会静默淘汰 |
| 追帧与快照不发未提交帧（`TestMOBARoomCatchupNeverSendsUncommittedFrames`） | 30 帧后换连接，从第 25 帧追帧；第 31 帧的提交卡住，最后以结果未知结束；`resume` 重建后再打 80 帧，丢了本地状态的客户端从第 1 帧请求 | 卡住期间追帧页只到第 30 帧（已提交门），房间停止后任何通道上都没出现第 31 帧；重建的房间里，越界请求经已提交检查点快照恢复，续帧到头部，与权威同摘要；全程每个包发送时都不超过已提交帧 |

#### 4.5 调用 5v5 持久对局

下面的文件放进保留的生成工程（例如 `internal/mobaround/round.go`）可以直接编译。各函数在哪里调用：

- `openRound`：固定权威进程。
- `hostRound` / `tick`：battle host。
- `deliverAward`：Player 原服。

跨进程时，`persist` 和 `ackSeat` 由宿主或原服经服务 RPC 转给权威进程。真实进程的例子见 [active/routing_test.go](../../scripts/testdata/moba/active/routing_test.go)。

```go
package mobaround

import (
	"context"

	syncsender "example.com/moba-practice/game/handler/syncsender"
	moba "example.com/moba-practice/game/modules/moba"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
)

// openRound 在成局后调用（固定权威进程的 Nest 客户端）。directoryID 是本匹配命名空间固定的 BattleDirectory，
// matchID 是 Commit 返回的 Match ID，candidate 是 id-gen 新发的 BattleRound EntityID，initial 的 Op 为 "init"，
// 带服务端成员表（完整 Player EntityID 与静态 sid）、初始 HostSID、非零种子和准备期限。
// 返回的 roundID 是这场比赛永久的身份：别的回调先登记过时返回旧 ID，candidate 作废、不再复用。
// roundID 对应的实体要按工程的实体生命周期先创建（或冷加载）；init 对同一份成员 / 种子 / 期限重放返回原记录。
func openRound(ctx context.Context, authority nest.Client, directoryID int64, matchID string, candidate int64, initial moba.Change) (int64, moba.Round, error) {
	s := syncsender.NewMobaRoundSender(authority)
	roundID, err := s.Sync_MOBAReserveRound(ctx, directoryID, matchID, candidate, moba.RoundBinding(initial))
	if err != nil {
		return 0, moba.Round{}, err
	}
	record, err := s.Sync_MOBARound(ctx, roundID, initial)
	return roundID, record, err
}

// hostRound 在 battle host 上开房或恢复：record 是向权威查询到的 Round（HostSID 是本宿主，Epoch 已由
// handoff / resume 推进），persist 把 Change 交给权威进程的 Sync_MOBARound（跨进程时经服务 RPC），
// wire 是发往客户端的 datagram 通道。Room 用公开 API 重放已提交帧重建 Match，重建期间不对外广播。
func hostRound(record moba.Round, persist moba.PersistRound, wire nettransport.DatagramSender) (*moba.Actor, error) {
	room, err := moba.RecoverRoom(record, persist, wire)
	if err != nil {
		return nil, err
	}
	return moba.NewActor(room), nil
}

// tick 由宿主的帧定时器调用：Match 切帧、权威提交成功后才发出暂存的广播。
// 错误分两类：广播发送失败时帧已提交、房间继续，客户端用 "replay" 从持久日志补齐；提交失败或结果未知时
// 房间已关闭（之后的调用都被拒绝），宿主回查权威 Round，再 resume / handoff 后重建，不另开一局。
func tick(ctx context.Context, actor *moba.Actor, epoch uint64) (moba.RoomReply, error) {
	return actor.Call(ctx, moba.RoomRequest{Op: "tick", Epoch: epoch})
}

// deliverAward 在 Player 原服执行。award 必须来自回查权威终态（Round.Awards），不取客户端带来的值。
// 先在本服 Player 的事务里同时写资产与回执，再向权威确认 seat；MOBAAward 是 durability=pipelined，回复时这笔到账已经
// fsync，确认之后不会因整机掉电丢到账。两步之间崩溃时用同一个 award 重投，
// 回执保证只计一次。十名玩家逐人完成，不是一次跨服原子提交。
func deliverAward(ctx context.Context, origin nest.Client, seat int, award moba.Award, ackSeat func(ctx context.Context, seat int, digest string) error) error {
	if err := syncsender.NewMobaRoundSender(origin).Sync_MOBAAward(ctx, award.Member.PlayerID, award); err != nil {
		return err
	}
	return ackSeat(ctx, seat, award.Digest)
}
```

三个 Sender 调用都是同步 Nest 请求，不能在 handler 内调用。`Actor.Call` 也不能在 Nest handler 或实体锁内等待，因为房间提交时要回到权威进程的 Nest。

`ackSeat` 对应权威上的 `Change{Op: "ack", HostSID, Epoch, Seat, Digest}`，要带上当前的 HostSID / Epoch。

Round 只在一个权威进程加载，所有宿主经 RPC 调它。**不要在多个进程里各自打开同一个 Round ID 的本地 WAL。**

#### 4.6 局外金币、战绩与上限

局外金币放在 wallet 模块里，`PlayerDao` 上没有单独的 `Gold` 字段。各处怎样读写：

| 位置 | 金币怎样变化 | 怎样防重复 |
| --- | --- | --- |
| 双英雄结算 `MOBASettle` | 胜者 `Wallet().Add(10)`；无胜者不调 wallet | MatchResult 的终态（`Status`） |
| 5v5 原服奖励 `MOBAAward` | 胜方 `Wallet().Add(10)`，负方和平局不变 | `MobaRewards` 里的永久回执 |
| 事务被拒绝 | wallet 余额随整笔 Nest undo 回滚 | — |
| `MOBAProfile` | 返回给客户端的 PB `Gold` 来自 `Wallet().Balance()` | — |

上限：

| 数据 | 上限 | 超出时 |
| --- | --- | --- |
| 金币余额 | wallet 的溢出检查 | wallet 拒绝，整笔回滚 |
| `Wins` / `Losses` | 各 1000000 | 结算或奖励被拒 |
| `MobaRewards` | 64 局 | 新的奖励被拒，资产不变，旧回执不淘汰 |

### 5. 一场对局怎样连接这些模块

```mermaid
flowchart LR
    A[已鉴权的排队请求] --> B[match Commit 原子形成成员表]
    B --> C[业务分配 seat 与结算 EntityID]
    C --> D[单所有者 Match]
    D --> E[连续输入帧]
    E --> F[服务器参考 State.Apply]
    E --> G[冗余广播 / 可靠追帧]
    G --> H[客户端 FrameAssembler 与相同模拟]
    F --> I[服务器胜负与摘要]
    I --> J[多实体 Nest 结算]
    J --> K[WAL / Mongo 的身份与奖励事实]
```

#### 5.1 成局

`Commit` 把一组等待中的票原子地变成一场比赛。检查和写入是同一次比较并设置，失败不留副作用。

**票集合就是提交身份。** 提交一组票时，结果取决于这组票和已有比赛的关系：

| 提交的票 | 结果 |
| --- | --- |
| 与已成局的票集合完全相同（票序可以不同），在保留期内 | 返回原 Match，不创建第二局 |
| 与已成局的票集合完全相同，已超过保留期 | 报 `ErrTicketMissing`，不会成第二局，但拿不回原 Match |
| 与已匹配的票只部分重叠 | 拒绝（`ErrConflict` / `ErrTicketMissing`） |
| 含已取消、已过期或不存在的票 | 拒绝（`ErrConflict` / `ErrTicketMissing`） |

所以两个并发的匹配器可能都收到成功回复。要核对返回的 Match ID，不要按成功回复的次数计算开局数。

保留期由 `match.retention` 配置，缺省 10 分钟。比赛和它的票从成局起至少保留这么久，之后一起移除。匹配器要在保留期内完成重试。开局后自己保存 Match ID 路由，不要指望之后再从匹配服务读成员表。完整规则见 [store.go](../../service/match/store.go) 里 `Commit` 的注释。

##### 大队列分区与放宽匹配

一个分区（`Queue.Partition`）的全部状态是一个整体读写的值。排位这类大队列应按段位档、地区或 sid 组拆成多个分区。每个分区一个 Redis 键，Enqueue / Cancel / Commit / Sweep 只碰自己的分区。常规成局在分区内完成。

主分区凑不齐一局、最老的票又等得够久时，业务会从相邻段位档补人。这一局的票来自同一逻辑队列的两个分区。同一逻辑队列指 Mode、GroupSize 与弹性规则都相同、只差 Partition 的队列。

这时用 `CommitAcross` 一次提交：

- 它在一个多键比较并设置里校验所有票仍在各自的分区等待。
- 它在每个涉及的分区写入同一场比赛，所有分区同时生效或都不生效。
- 重放规则与 `Commit` 相同。
- 比赛在每个涉及的分区各存一份，`Match.TicketPartitions` 记录每张票的分区。用任一涉及分区的 Queue 都能通过 `Match` 读到它。

不要对两个分区各 Commit 一半。任何一边失败都会留下半局。何时放宽、补哪个分区是业务政策，`CommitAcross` 的完整规则见 [store.go](../../service/match/store.go) 的注释。

下面的文件放进生成工程（例如 `internal/mobamatch/relax.go`）可以直接编译：

```go
package mobamatch

import (
	"context"
	"errors"

	svcmatch "github.com/tjbdwanghaibo/roost-core/service/match"
)

// Gold 与 Platinum 是同一逻辑队列（5v5 排位，10 人一局）按段位档拆出的两个分区。
var (
	Gold     = svcmatch.Queue{Mode: "ranked5v5", GroupSize: 10, Partition: "gold"}
	Platinum = svcmatch.Queue{Mode: "ranked5v5", GroupSize: 10, Partition: "platinum"}
)

// FormRelaxed 从主分区取票成局；主分区不够一局且 relax 为真（业务按最老票的等待时间决定）时，
// 从相邻分区补齐，一次 CommitAcross 原子地跨两个分区成局。formed 为假表示这一轮没有成局：
// 人不够，或某张票刚被取消 / 被别的匹配器拿走（整组没生效，下一轮重新读候选）。
func FormRelaxed(ctx context.Context, matcher svcmatch.Matchmaker, home, neighbour svcmatch.Queue, relax bool) (svcmatch.Match, bool, error) {
	own, err := matcher.Candidates(ctx, home, home.GroupSize)
	if err != nil {
		return svcmatch.Match{}, false, err
	}
	if len(own) == home.GroupSize {
		ids := make([]string, 0, len(own))
		for _, ticket := range own {
			ids = append(ids, ticket.ID)
		}
		return settled(matcher.Commit(ctx, home, ids))
	}
	if !relax {
		return svcmatch.Match{}, false, nil
	}
	extra, err := matcher.Candidates(ctx, neighbour, home.GroupSize-len(own))
	if err != nil {
		return svcmatch.Match{}, false, err
	}
	if len(own)+len(extra) < home.GroupSize {
		return svcmatch.Match{}, false, nil
	}
	refs := make(svcmatch.TicketRefs, 0, home.GroupSize)
	for _, ticket := range append(own, extra...) {
		refs = append(refs, svcmatch.TicketRef{Queue: ticket.Queue, TicketID: ticket.ID})
	}
	return settled(matcher.CommitAcross(ctx, refs))
}

// settled 把“这组票已经不能成局”的拒绝变成本轮未成局；其余错误交给调用方记录。
func settled(formed svcmatch.Match, err error) (svcmatch.Match, bool, error) {
	if errors.Is(err, svcmatch.ErrConflict) || errors.Is(err, svcmatch.ErrTicketMissing) {
		return svcmatch.Match{}, false, nil
	}
	return formed, err == nil, err
}
```

##### 从成员表到房间

成局之后，业务还要做两件事：

1. 把成员表映射为稳定的 seat。
2. 保存 Match ID → 房间宿主 → 结算 EntityID 的路由。

game-demo 的匹配只为本 game 进程实际服务的玩家组局，见 [matchmaker](../../demo/internal/service/game/matchmaker.go.tmpl) 的 `ownedCandidates`。这样房间不会落在另一个进程上，输入也就不会一直返回 `battle_not_found`。

全服跨 sid 匹配需要独立的 battle host 和跨 sid 的输入路由，框架没有默认实现。5v5 夹具给出了一种业务做法，见 §5.5～§5.8。在这种做法里，Player 的静态 sid 归属不变。

#### 5.2 输入与帧

本例命令固定 3 字节，不含 seat、伤害或奖励字段。一条输入按这个顺序处理：

1. 服务按会话确定控制权。
2. 业务的 `Submit` 校验字节语法和迟到上限。
3. 输入经 `Match.HandleCommand` 进入排序器。超前超过 `SubmitWindow` 的帧由框架拒绝。

首次迟到的输入会被折进下一个未切的帧。框架在 `ReplayHorizon`（64 帧）内记住“哪名玩家的哪个原始帧号已经处理过”，窗口内的重传不再执行。更早的重传与首次到达无法区分，见 [sequencer.go](../../framework/sync/lockstep/sequencer.go) 里 `ReplayHorizon` 的注释。

所以这不是永久的去重账本。本例只允许迟到 2 帧，超过直接拒绝，避免很久以前的一次攻击被当作新指令执行。输入重放和结算重放用的是不同的身份和窗口，不要当成一个机制。

#### 5.3 服务器参考与客户端

`State.Apply` 先校验整帧的 seat 顺序和语法，再修改状态。这样后一个坏输入不会让前半帧留下状态。

英雄交互按已排序的 seat 顺序执行。摘要只由整数、数组和逻辑 Tick 构成。模拟不读墙上时钟，不遍历无序 map，也不用外部随机源。

客户端用相同的输入序列重算。逻辑快照包含血量、金币、位置、兵线、塔、基地、复活期限和冷却期限。

#### 5.4 结算

`handlerMOBASettle` 声明为 `rollback=undo`，用缺省的 async 持久化。它在一个事务里提交这些内容：

- 本场的身份、摘要和终态。
- 双方奖励：胜者 `Wallet().Add(10)`。wallet 不留回执，“这一场发过没有”由 MatchResult 的 `Status` 保证。余额溢出由 wallet 拒绝，整笔回滚。
- 双方战绩。

重放规则：

- MatchResult 已有终态时，完全相同的重放直接成功。
- 换胜者、比赛 ID 或摘要的请求被拒绝。
- 无胜者的终态会保留，但不发获胜奖励。

结算 EntityID 要在开局时分配，并随本场路由一起保存。重试和恢复都路由到同一个 ID。调用方式见 §4.3。

下面四节讲 5v5 夹具在双英雄之上增加的部分：

```mermaid
flowchart LR
    A[match Commit 返回 Match ID] --> B[Directory Reserve 固定 Round ID]
    B --> C[权威 Round：成员 / 种子 / 准备]
    C --> D[原服核对成员与静态 sid]
    D --> E[battle host 单所有者 Room]
    E --> F[Match 切帧，广播先暂存]
    F --> G[权威提交帧与参考快照（async）]
    G --> H[提交后发出广播]
    G --> I[服务器终态]
    I --> J[各原服写资产与回执]
    J --> K[Round 逐 seat 确认]
```

#### 5.5 比赛目录

`Commit` 的重放只在 `match.retention` 内有效（§5.1），对局却要活得更久。所以开局后要有一份业务自己保存的路由。夹具用一个固定的 BattleDirectory 实体保存它。

开局回调按这个顺序做：

1. 用 id-gen 申请一个候选 Round ID。
2. 调用 `Sync_MOBAReserveRound(directoryID, matchID, candidate, binding)`。
3. 对返回的 Round ID 做 `init`。初始化中断时，按目录返回的原 ID 补做。不要清掉映射另开一局。

目录的规则：

- 同一 Match ID 已登记时返回旧 Round ID。这次的候选号作废，永不复用。
- `binding` 是成员表、种子、准备期限和规则版本的摘要。同一场比赛换了其中任何一项都会被拒绝。
- 一个 Round ID 不能挂到另一场比赛上。
- 样例目录最多 64 局，满了拒绝新登记，不会静默淘汰旧记录。正式游戏要按赛季或分片设计归档。

#### 5.6 持久对局：先提交、再广播

`Match.Tick` 切帧时就会调用 datagram 发送，它本身不保证“这一帧已经持久”。所以 Room 给 Match 的 datagram 通道是一个有界的暂存区，只容纳十名玩家的一份广播。Tick 之后，Room 在实体锁外调用权威的 `Sync_MOBARound(Op: "frame")`：

1. 权威 handler 声明为 `rollback=undo`，用缺省 async。它在 Round 实体锁内核对 HostSID / Epoch、帧号连续性和输入语法，按服务器参考重算，然后把帧和参考快照一起提交。同号同内容的帧重放直接成功，同号不同内容被拒绝。
2. 提交成功后，Room 才发出暂存的广播。缺省 async 下，提交成功表示已写进 WAL 文件，fsync 由组提交稍后完成。进程崩溃不会丢已广播的帧。整机掉电可能丢最后一个组提交间隔里已广播的帧，恢复后从已持久的头部继续。发送失败不撤销已提交的帧，客户端按同一局补齐。
3. 提交返回任何错误，包括结果未知，Room 都会关闭并丢弃暂存的广播。宿主回查 Round，执行 `resume` 或 `handoff` 后重建。它不会继续切帧，也不会换身份。

宿主只接受当前未切的帧（`frame == NextFrame()`）。它不保存未来的输入，也不把迟到的输入折进新帧，所以重建时只需把已提交的帧原样重放。

原服把输入转进邮箱，只表示“已暂存”。这条输入是否执行，以权威已提交的帧为准。

Round 加载时用初始种子重算整段日志，并核对快照摘要。规则版本、种子或快照被改过都会拒绝加载。

每帧都重写整段日志并从第 1 帧重算，开销随局长增长。样例上限是 600 帧（`MaxFrames`）。这套做法**没有 tick 预算保证**，见文末的[限制](#限制)。

#### 5.7 重连、宿主代际与交接

##### 追帧窗口与快照

Room 里的 Match 把 `HistoryRetainFrames` 设为 `lockstep.MinHistoryRetainFrames`（64），框架追帧只覆盖最近 64 帧。这是夹具的选择，框架的缺省窗口是 3600 帧（§6）。

更早的帧怎么补，取决于建房间的方式：

| 建房间的方式 | 窗口内的缺口（最近 64 帧） | 越过窗口的缺口 |
| --- | --- | --- |
| `RecoverRoomWithSnapshots(record, persist, wire, moba.RoomSnapshots{Reliable, Checkpoints})` | 框架追帧页 | 快照，客户端从检查点帧 +1 续帧 |
| `RecoverRoom(record, persist, wire)`，没有可靠通道 | `catchup` 返回 `lockstep.ErrCatchupUnavailable`，客户端改用业务的 `replay` 从持久日志分页补 | 业务的 `replay` 从持久日志分页补 |

`replay` 每页至多 `lockstep.MaxBroadcastFrames`（64）帧，客户端仍经 `FrameAssembler` 连续应用。

越过窗口时走快照而不是持久补帧，原因有三个：

- 持久补帧要客户端从已有的帧一直重算到头部，丢了本地状态的客户端只能从第 1 帧开始。
- 夹具的日志每帧整段重写，上限 600 帧。
- 快照按状态大小一次到位。

`replay` 留给这几种情况：用 `RecoverRoom` 的宿主；没有快照能力的客户端，它们收到快照分块就终止，业务让它们改用 `replay` 从第 1 帧重算；审计、回放和延迟观战。

快照恢复的通用机制见[同步指南](guide/04-sync.md)的“落后的会话怎样回来：追帧、快照或自动”一节：Match 配了 `SnapshotProvider` 后，越界的请求改发服务器参考模拟的检查点。

Room 接入快照时有一个难点。Room 的广播要等权威提交成功后才发（§5.6），而追帧页和快照分块由 Match 的后台 goroutine 直接经可靠通道发出。Match 历史的头部又总有一帧刚切出、还没提交。不加约束就会发出尚未提交的帧。

所以 Room 的 Match 配了**已提交门** `MatchConfig.CommittedFrame`，它返回已提交的帧数：

- 追帧页只读到已提交的帧。
- 取快照的上界也是它。
- 检查点只取权威提交返回的参考状态（`saved.Reference`）。Room 每 16 帧发布一份，重建后先发布已提交的头部。

客户端的 `OpCatchup(from)` 经 `HostEndpoint` 的 `catchup` 操作交给 Match。

`HostEndpoint` 用十个固定的绑定槽。新的 SessionID 绑定会替换旧的。旧连接的输入会被拒绝，旧连接迟到的 disconnect 也不会拆掉新绑定。

##### 宿主代际与交接

宿主代际是业务自己的 Epoch。管理入口用当前的 HostSID / Epoch 提交下面两种操作之一，Epoch 加 1：

| 操作 | 用途 |
| --- | --- |
| `handoff` | 换一个宿主 |
| `resume` | 同一个宿主重启 |

之后，旧宿主的提交会在权威实体锁内被拒绝，它暂存的广播也不会发出。新宿主查询 Round，用 `RecoverRoomWithSnapshots`（或不开快照恢复的 `RecoverRoom`）按已提交的帧重建 Match，再按新 Epoch 重新绑定。

宿主 SID 相同，不等于是同一次进程生命周期。重启后必须 `resume`。交接结果未知时，先查询原记录再处理。

权威进程用自己的单写 WAL，所有宿主都经 RPC 请求它。业务 Epoch 只隔离 battle host，不提供权威进程的选主、lease 或自动 HA。需要权威 HA 时，要用 Remote 或其他权威方案另行设计。

`ObserverFrames` 只给通过业务 ACL 的调用者返回延迟的历史。`Visible` 只是展示规则。全输入帧同步没法对修改过的客户端隐藏敌方信息。

#### 5.8 原服奖励：逐人回执

5v5 以 Round ID 作为结算身份。权威终态为每名成员生成一份 `Award`。Player 所在的原服按这个顺序发奖：

1. 回查权威终态，取得 Award，核对这名玩家是本服成员。
2. 调用 `Sync_MOBAAward`。它在 Player 事务里同时写资产、战绩和回执。资产用 wallet 的 `Add`，不用 `Apply`：wallet 的回执窗口只有最近 128 次，“这一局发过没有”由 `MobaRewards` 永久回执保证。
3. 向权威确认这个 seat。

同一回执重放会返回成功，但不再计奖。同一局换了胜者、摘要或玩家会被拒绝。

原服可能在到账之后、确认之前崩溃。恢复后用同一个 Award 重投。所以跨服奖励逐人完成，**不承诺十名玩家同时到账**。

`MOBAAward` 声明了 `durability=pipelined`，回复在落盘之后：到账记录入队后先放开 Player 锁，fsync 之后才回复。所以向权威确认 seat 时，这笔到账已经持久，整机掉电也不会出现“seat 已确认、到账却丢了”。代价是回复要多等一次组提交 fsync。

使用这套做法有三个前提：

- 提交器要支持 pipelined（`Enqueue` / `DurableLSN`）。正式 DataEngine 的 Projector 支持。
- 工程如果写了非空的 `nest.pipelined.allowlist`，要把 `MOBAAward` 列进去。生成工程缺省是 `allowlist: []`，即全部允许。
- 要有业务调度者扫描未确认的 seat 并继续投递。夹具由测试驱动投递，没有常驻的调度服务。

每名 Player 的样例账本最多保存 64 场回执，满了拒绝新奖，保留旧记录。局内金币和局外奖励是分开的。

### 6. 网络、恢复和反作弊边界

#### 历史窗口

`HistoryRetainFrames` 缺省保留 3600 帧，60Hz 下是 60 秒。按“允许断线秒数 × 逻辑帧率”自行配置，见[同步指南](guide/04-sync.md)的“长局如何控制内存：历史保留窗口”一节。

起点早于窗口时，按 `MatchConfig.Recovery` 处理，见同步指南的“越界的处理：按恢复方式区分”一节：

| 配置 | 越界时的结果 |
| --- | --- |
| 没配快照来源（catchup） | 返回 `ErrCatchupUnservable`，并经可靠通道通知客户端终止本场 |
| 配了 `SnapshotProvider`（Recovery 零值即 auto） | 改发服务器参考模拟的检查点快照，客户端恢复后从检查点帧 +1 续帧 |

夹具里的几种配置：

| 夹具 | 窗口 | 越界时 |
| --- | --- | --- |
| 双英雄、十客户端追帧场景 | 缺省 3600 帧 | 对局上限 600 帧小于窗口，客户端能从帧 1 追帧 |
| 十客户端快照场景 | 64 帧，配 Arena 检查点 | 经快照回来 |
| 5v5 Room，用 `RecoverRoomWithSnapshots` 建 | 64 帧 | 经已提交检查点的快照恢复 |
| 5v5 Room，用 `RecoverRoom` 建 | 64 帧 | 更早的帧由业务持久日志补（§5.7） |

更长的对局有三种做法：调大窗口，配快照来源，或由业务设计检查点和输入日志。已经裁掉的帧本身补不回来。

#### 活动对局恢复

双英雄入门只覆盖逻辑快照和恢复后的连续性。

5v5 夹具先把输入帧日志和参考快照提交（async）到固定权威的 Round，再广播。恢复的是已回复的帧，也就是已写进 WAL 文件的帧。真实进程的 SIGKILL 演练见 §11。宿主没提交成功的输入要由客户端重发。

框架本身没有活动对局持久化的默认实现。

#### 分歧检测

`ReportHash` 用来发现同一帧上的分歧。`NoMajority` 明确表示没有多数。

hash 相同不能证明客户端没有作弊。参考模拟、服务器准入、权限、配置版本、随机种子和输入审计，要按实际的对局方案确定。

#### 传输与追帧背压

追帧的限速依赖可靠通道在链路慢时让发送变慢：

- KCP / QUIC 的窗口满了就阻塞。
- 嵌入 TCP 用 `lockstep.TCPSender`，可靠通道等写出，实时通道只做准入。生成的 game-demo 战斗房间也经 `TCPSender` 发送。用法见[同步指南](guide/04-sync.md)的“经嵌入 TCP 追帧：随链路放慢”一节。
- 独立 Gate 的两条通道都只做准入，追帧不随链路放慢。

快照分块走同一条可靠通道。在嵌入 TCP、KCP、QUIC 上，它随链路放慢，限速链路上 4 MiB 的快照也能传完。独立 Gate 按 `UnpacedBytesPerTick` 固定节流，快照大、链路慢时会被 Gate 断开，并在每次重连后从头重传。配置建议也在上面那一节。

#### KCP 的支持范围

`nettransport` 提供 KCP 传输：`ListenKCP`、`DialKCP`、`KCPTransport`。`roost project new ... -features nettransport-kcp` 只生成装配函数，详见 `roost help replication`。监听、握手鉴权、密钥和 Session 绑定由宿主自己写。

玩家接入层（player TCP、独立 Gate）只走 TCP，Gate 不提供 UDP / KCP，见 [Gate 与 Game 接入](GATEWAY.md)的“Sync、Lockstep 与广播”一节。

本例的 KCP 会话用固定的测试密钥和固定的绑定，没有真实账号鉴权。

#### 容量与平台

本机的 KCP / TCP 回归没有覆盖 5v5 目标负载、真实客户端引擎、移动网络或跨数据中心。Tick 预算、分位延迟、密集技能、断线长稳和回放存储都要另外测量。

### 7. 常见误解

| 常见误解 | 正确接法 |
| --- | --- |
| 两个匹配器都收到 Commit 成功，就开了两局 | 同一票集合幂等返回同一 Match；按 Match ID 去重，不按回复次数计数。重放只在 `match.retention` 内返回原 Match，超期报 `ErrTicketMissing`（不会成第二局） |
| 放宽匹配就是对两个分区各 Commit 一半 | 两次 Commit 之间任何一边失败都会留下半局；一局票来自几个分区时用一次 `CommitAcross`，所有分区同时生效或都不生效（§5.1） |
| 客户端报的胜负 / hash 一致就能发奖 | 胜负与摘要只取服务器参考模拟；hash 只用于发现分歧 |
| Lockstep 的输入去重能防长期重放 | 只在 `ReplayHorizon` 内有效；业务自己限制迟到帧数，资产重放靠结算实体上的持久事实 |
| `Tick` 报错就是这一帧没切出 | 只有 `ErrMatchClosed` 不切帧；其他错误是发送 / 追帧失败，帧已在历史里，参考模拟照样应用 |
| 断线多久都能追帧 | 只能追保留窗口内的帧；越界时没配快照来源就明确失败，配了快照来源（服务器参考模拟的检查点）才经快照回来 |
| 每帧把局内状态写进 DAO 才安全 | 局内状态由输入序列确定；持久的是结算事实。需要崩溃续赛时另行设计快照与输入日志 |
| 结算每次重试都可以换一个新的结算 ID | 结算 ID 开局时分配并保留；换 ID 就绕开了幂等记录 |
| 用了 KCP 就有了玩家接入与鉴权 | KCP 只是传输；监听、握手鉴权和 Session 绑定由宿主实现，接入层只提供 TCP |
| `Match.Tick` 切出帧就可以广播，帧已经持久 | Tick 只切帧；需要崩溃续赛时先提交到权威、成功后再发（§5.6），提交结果未知就停房间 |
| 匹配服务里能一直查到这场比赛 | 匹配记录只保留 `match.retention`；开局后的 Match ID → Round ID 路由由业务目录保存（§5.5） |
| 宿主 SID 相同就是同一个宿主 | 重启要 `resume` 推进 Epoch，旧代际的提交才会被拒；交接用 `handoff` |
| 业务 Epoch 等于权威高可用 | Epoch 只隔离 battle host；权威 Round 是单写 WAL，不做选主或自动接管 |
| 跨服奖励能十人一起原子到账 | 各原服逐人提交资产与回执、再确认 seat；崩溃后用同一 Award 重投 |

### 8. 练习与后续扩展

从双英雄到 5v5 夹具，已经覆盖了准备 / 选角、多英雄三路、持久对局、宿主交接和原服奖励。接下来可以做：

- 队伍组成与 MMR。
- 正式的英雄 / 装备配置与技能 Host。
- 目标选择与碰撞。
- 真正需要隐藏信息时，改用服务端状态同步。
- 长局的分段日志与检查点。
- 常驻的奖励投递调度。
- 权威进程的 HA 方案。

每做一项，先写清业务规则和失败语义，再映射到现有接口。

如果在合法调用下看到输入越权、缺帧仍被应用、无界队列、重复结算或生成代码不能编译，那是框架或 demo 的问题，请带上复现步骤报告。

## 第二部分：验收

### 9. 选择验收入口

| 入口 | 外部依赖 | 跑什么 | 详见 |
| --- | --- | --- | --- |
| `bash scripts/test-moba-generated.sh` | 无。提交器是替身，网络用 loopback KCP | 生成工程，跑全部业务场景 | §10 |
| `ROOST_MOBA_REAL=1 bash scripts/test-moba-generated.sh` | 隔离 Mongo 副本集 | 在上一项之后追加真实 WAL / Mongo 的多进程恢复演练 | §11 |
| `ROOST_MOBA_REAL=1 ROOST_MOBA_ROUTING=1 bash scripts/test-moba-generated.sh` | 隔离 Mongo 副本集和隔离 NATS | 再追加经真实 NATS 的宿主交接（含快照在途时交接）与原服奖励崩溃重投演练 | §11 |
| `GOWORK=off go test -race -count=1 ./framework/sync/lockstep ./framework/sync/nettransport` | 无 | 框架自带的 Lockstep / KCP / TCP 网络测试 | §12 |

`ROOST_MOBA_ROUTING=1` 必须和 `ROOST_MOBA_REAL=1` 一起用。只设前者时，脚本报 `ROOST_MOBA_ROUTING=1 requires ROOST_MOBA_REAL=1` 并以退出码 2 结束。

带真实依赖的两种模式不在任何默认测试命令里，要手动跑。改了 `game` 模板、`add dao` / `add entity`、多实体 Sender 的生成或 Lockstep 之后，把它们也跑一遍。

### 10. 跑业务纵切

```bash
bash scripts/test-moba-generated.sh
```

脚本依次做这些事：

1. 按 §4.1 的步骤生成工程，`replace` 指回当前仓库。
2. 用 `-race` 跑所有 `TestMOBA` 开头的场景，场景清单见 §4.4。必须正好 29 条全部通过，没有 skip。数目不对时报 `expected 29 passing TestMOBA scenarios, got N`，加了新场景要同步改脚本。
3. 对生成工程 build、vet，执行 `roost id check` 和 `roost generate --check`。
4. 经 `modules.sh verify` 跑 `roost module verify`，末尾打印 `module verify: wallet 17/17 skipped=0`。
5. 把 §11 的真实依赖用例复制进工程，只做 `go vet`，不运行。生成器的签名变了，这一步会报编译错误。

脚本开头打印工程和日志所在的目录。成功后删除临时工程，失败时保留。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_MOBA_KEEP=1` | 成功后也保留临时工程 |
| `ROOST_GENRE_OUTPUT=<目录>` | 把工程和日志放到这个目录，跑完不删 |
| `ROOST_MOBA_REAL=1` | 追加真实 WAL / Mongo 演练，见 §11 |
| `ROOST_MOBA_ROUTING=1` | 追加真实 NATS 演练，见 §11 |

#### 双英雄入门覆盖的行为

- 生成的 DAO / Entity / 多实体 Sender 与 Nest 在结算并发重放、身份冲突、拒绝回滚、无胜者终态下的事务行为。
- 框架 `Match` / `Sequencer` / `FrameAssembler` 在会话身份、输入重放与窗口、冗余去重、断线追帧、旁观者、历史过期、`NoMajority` 下的行为。
- `service/match` 内存存储的排队、取消、过期与并发 Commit 幂等。
- 一条真实 loopback KCP 链路上的丢包、追帧与三方摘要收敛。

`TestMOBAKCPRobotMatchSettlementAndClientResult`（[network_test.go.txt](../../scripts/testdata/moba/network_test.go.txt)）把整条链路串起来。Robot 场景由 `robot.go.txt` 装进 `loadtest/battle.go`。公共 `robot.LockstepBot` 经 KCP 输入、广播与可靠追帧，一直打到基地摧毁。之后核对模拟摘要，经可信 Nest 幂等结算，再向客户端发送 PB 资产结果。这里的鉴权与持久化是替身，不能代替上线验收。各类玩法 Robot 场景的网络验收边界见 [Robot](ROBOT.md)。

#### 5v5 三路覆盖的行为

- 十人成局与准备状态机。
- 三路规则。用日志重算时，被改过的快照、规则版本或种子会被拒绝。
- `TestMOBAFiveVFiveKCPClientsConvergeAfterCatchup`：十个 KCP 客户端做一次可靠追帧后，与服务器参考同摘要。缺口是第 3～8 帧，Match 用缺省历史窗口。
- `TestMOBAFiveVFiveKCPClientsRecoverFromSnapshotAfterLongDisconnect`：十个 KCP 客户端中两人（各属一队）在第 40 帧后断线，超过 4 个历史窗口（窗口 64 帧）后换新会话重连，照常从缺的第一帧请求追帧。Match 的快照来源是服务器参考模拟的 Arena 检查点 `ArenaCheckpoints`，它每 16 帧发布一次，实现 `SnapshotProvider`。`Recovery` 用零值，即 auto。两人共用一次取快照，各自 `RestoreArena`、核对状态 hash，从检查点帧 +1 续帧到头部。局末十人与服务器参考同摘要。
- 生成的 BattleRound / BattleDirectory / Player Sender 与 Nest 的行为：提交后才广播；提交结果未知时停房间；`resume` / `handoff` 的代际隔离；帧与快照的 undo；目录并发时只分配一局；奖励部分投递后重放；回执账本满后拒绝。
- 奖励到账的回复在记录持久之后才发出（pipelined）。替身按 WAL 语义建模，把奖励提交退回 async 时这条场景会失败。
- Room 的有界邮箱与排空。
- 超过 64 帧后从持久日志分页补齐。这条在进程内跑，补到第 100 帧。
- `TestMOBAFiveVFiveRoomKCPClientsRecoverFromCommittedSnapshot`：持久对局的 `Room` 接快照恢复。十个 KCP 客户端经 `HostEndpoint` 接 Room，两人断线超过 4 个窗口后，经提交后才发布的 Arena 检查点恢复，续帧到头部。局末十人与权威同摘要。可靠通道上每个包在发送时都不超过已提交帧。
- `TestMOBARoomCatchupNeverSendsUncommittedFrames`：追帧请求之后，下一帧的提交卡住，最后以结果未知结束。可靠通道只发到已提交帧，房间停止后任何通道上都没有出现那一帧。`resume` 重建的房间经快照恢复到同一摘要。

这两条 Room 快照场景用的是替身权威。KCP 那条直接在进程内调用 `Round.Update`，不经 Nest。Nest 那条用记录器代替网络。真实 WAL / Mongo 下的快照恢复在 §11。

已提交门要求宿主的提交落后切帧不超过 `RedundancyDepth - 1` 帧。Room 每个 Tick 同步提交，只落后一帧。

### 11. 用真实 WAL / Mongo / NATS 跑进程演练

#### 准备环境

| 环境变量 | 指向 | 哪种模式需要 |
| --- | --- | --- |
| `ROOST_DATAENGINE_IT_MONGO_URI` | 隔离的 Mongo 副本集 | `ROOST_MOBA_REAL=1` |
| `ROOST_DATAENGINE_IT_NATS_URL` | 隔离的 NATS | `ROOST_MOBA_ROUTING=1` |

怎样起这两个环境见 [集成环境说明](../../wiring/scripts/integration/README.md)。**不要指向生产库或共享业务库。**

```bash
ROOST_MOBA_REAL=1 bash scripts/test-moba-generated.sh
ROOST_MOBA_REAL=1 ROOST_MOBA_ROUTING=1 bash scripts/test-moba-generated.sh
```

运行规则：

- 每次运行用一个唯一的 DAO 库（名字以 `roost_moba_it_` 开头）和临时目录下的 WAL。路由演练的 NATS subject 也以这个库名为前缀。
- 每个阶段都必须实际通过，不能 skip。阶段成功后删除本次的库。失败时保留工程、子进程日志和库名，查完手动删库。
- 脚本只启停本次自己的子进程，不会停共享的 Mongo / NATS。
- 在共享的隔离环境上跑时，看到 `remote-acceptance.lock` 存在就先别跑，等别人的全局操作结束。锁规则见集成环境说明。

#### 演练一览

| 用例 | 模式 | 场景 |
| --- | --- | --- |
| `TestMOBARealSettlementAcrossProcesses` | REAL | 两个进程先后共用同一 WAL 与 Mongo，正常停机后冷加载，结算不丢不重 |
| `TestMOBARealClientAheadAfterTailLoss` | REAL | 模拟整机掉电丢掉 WAL 的异步尾部，客户端比持久状态领先一帧 |
| `TestMOBARealActiveRoundCrashRecovery` | REAL | 活动对局在 SIGKILL 后从未投影的 WAL 恢复并续赛 |
| `TestMOBARealActiveRoundSnapshotRecoveryAfterSIGKILL` | REAL | SIGKILL 冷加载后，起点在窗口外的客户端经已提交检查点快照恢复 |
| `TestMOBARealSnapshotDuringHostHandoff` | REAL + ROUTING | 旧宿主的快照还在发送时交接宿主 |
| `TestMOBARealCrossSIDHostRouting` | REAL + ROUTING | 五个进程经 NATS 互调，宿主交接与原服奖励崩溃后重投 |

#### 跨进程结算：`TestMOBARealSettlementAcrossProcesses`

源码在 [persistence_test.go](../../scripts/testdata/moba/persistence/persistence_test.go)。两个独立的 `go test` 进程先后运行，共用同一个文件 WAL 和真实 Mongo。

1. 第一个进程经多实体 Sender 结算一局，并重放一次，然后正常停机。
2. 第二个进程冷加载。在任何结算请求之前，先核对结算身份、摘要、终态、奖励与战绩都已恢复。
3. 再把同一结算重放两次，并尝试换胜者。

它检查双英雄的结算身份、奖励和战绩经文件 WAL / Mongo 两进程往返后不丢不重，恢复后的结算记录仍然约束重放。这是正常停机后的恢复，不包含崩溃注入，也不恢复进行中的对局。

#### 掉电丢尾：`TestMOBARealClientAheadAfterTailLoss`

源码在 [power_tail_test.go](../../scripts/testdata/moba/active/power_tail_test.go)。这条演练模拟整机掉电，不只是进程被杀。

1. 子进程提交两帧，向客户端发出两个帧包，只有第 1 帧做了 fsync。
2. 父进程 SIGKILL 子进程，再把 WAL 截到第 1 帧末尾，丢掉异步写的尾部。这时客户端已经收到第 2 帧，比持久状态领先一帧。
3. 父进程冷加载，`resume` 换代后参考帧是 1。
4. 旧的帧组装器丢弃新权威发来的包。按快照重置的组装器（`ResumeAfterSnapshot`）能接上，并与新权威同摘要。

#### 活动对局崩溃恢复：`TestMOBARealActiveRoundCrashRecovery`

源码在 [active/crash_test.go](../../scripts/testdata/moba/active/crash_test.go)。测试进程以子进程方式重新运行自己。

1. 子进程用文件 WAL（帧提交 async）和真实 Mongo，后台投影关闭（`ManualReplay`）。
2. 子进程依次提交目录登记、`init`、十人选角与 ready、`start`，以及 20 帧十人输入。
3. 子进程确认 WAL 里有未投影记录、已投影数为 0，写出就绪标记后阻塞。
4. 父进程 SIGKILL 它。不执行任何 cleanup 或 Shutdown，也不删改 WAL。
5. 父进程用同一 WAL 和 Mongo 冷加载。

冷加载后检查这些结果：

- 已回复（写进 WAL 文件）的对局记录没有投影进 Mongo，但仍能恢复。20 帧的参考摘要与崩溃前一致。
- 比赛目录对新的候选 ID 返回原来的 Round，不另开一局。
- `resume` 把 Epoch 从 1 推到 2，旧代际的帧被拒绝。
- `RecoverRoomWithSnapshots`（可靠通道、已提交门和检查点，见 §5.7）按已提交帧重建 Match。十个新会话续打第 21～40 帧。广播发出 200 个包，可靠通道 0 个，因为没有会话请求追帧。客户端摘要逐帧与服务器一致。
- 成员与静态 sid 不变。

SIGKILL 发生在所有提交都已回复之后，Room 和权威在同一进程。重启后的 Mongo 投影内容只经 Nest 读取核对。

#### 崩溃后快照恢复：`TestMOBARealActiveRoundSnapshotRecoveryAfterSIGKILL`

源码在 [active/snapshot_test.go](../../scripts/testdata/moba/active/snapshot_test.go)。

1. 子进程同样用文件 WAL（帧提交 async），关掉后台投影。建局后提交 100 帧十人输入。
2. 子进程确认已投影数为 0，未投影记录数正好是“建局留下的记录数 + 100”（每帧一条），然后写出就绪标记。父进程 SIGKILL 它。
3. 父进程用同一 WAL 和本次唯一的库冷加载，核对 100 帧与崩溃前的权威摘要。
4. `resume` 换到 Epoch 2，用 `RecoverRoomWithSnapshots` 重建 Room。重建后发布的检查点就是冷加载出的第 100 帧已提交状态，Match 窗口从第 37 帧开始。
5. 两个客户端的起点都早于窗口。席位 2 随宿主一起丢了本地状态，从第 1 帧请求。席位 8 停在第 20 帧，从第 21 帧请求。其余八人照常输入。

下行通道是一个在发送那一刻做核对的记录器（`committedLog`）。快照分块在后台发送 goroutine 上挡住 8 个 Tick，模拟慢链路，但不卡 Tick。分块发完时，头部已经走出冗余包的覆盖范围，续帧只能走已提交门下的追帧页。

检查的结果：

- 两人都正好恢复一次，快照帧是第 100 帧，恢复出的状态与 SIGKILL 前的权威摘要一致。
- 两人共用一次取快照（`Served() == 1`）。
- 两人从第 101 帧经追帧页续到头部后回到实时，再照常输入 3 帧。局末两人与权威记录同摘要。
- 全程可靠通道和广播上的每个包，发送时都不超过已提交帧。发出的最大帧就是最终的已提交帧。

lockstep 指标的增量与实际一致：

| 指标 | 本演练中的增量 |
| --- | --- |
| `lockstep.snapshot.total{reason=out_of_window}` | +2 |
| `lockstep.snapshot.bytes.total` | 等于两人收到的快照数据字节 |
| `lockstep.snapshot.failed.total` | +0 |
| `lockstep.catchup.unservable.total` | +0 |
| `lockstep.catchup.frames.total` | 等于可靠通道上发出的页帧数 |
| `lockstep.frame.total` | 重建时喂入的 100 帧加上新切的帧 |

这个用例还在日志里输出建局后 100 次逐帧 Sender 调用到回复的耗时，给出 nearest-rank 的 p50 / p99 / max。原始样本在就绪标记 `snapshot-ready` 的 `CommitMicros` 里。帧提交是 async，耗时不含 fsync 等待，但包括 Nest、DAO 编码与 WAL 写入，不含建局。功能测试时负载没有隔离，这组数字不能当容量结论。

#### 交接时快照在途：`TestMOBARealSnapshotDuringHostHandoff`

源码在 [active/process_snapshot_test.go](../../scripts/testdata/moba/active/process_snapshot_test.go)，需要 `ROOST_MOBA_ROUTING=1`。权威、旧宿主、新宿主各属一个进程，提交与管理走真实 NATS。

1. 权威在 100 帧已写进 WAL、尚未投影时被 SIGKILL，然后独立重启。
2. 旧宿主第 100 帧检查点的分块真正进入阻塞发送后，权威交接到 2001 / Epoch 2。
3. 旧宿主再提交被拒绝，旧快照的发送被取消并排空。
4. 新宿主从交接时的已提交头部重建。客户端从第 1 帧请求，经新检查点恢复。分块阻塞八拍后，用可靠追帧页补齐，最终与权威摘要一致。

测试逐包检查实时帧、快照和可靠页都不超过已确认帧。提交前留了 25ms 窗口，用来验证已提交门失效时测试能发现。

#### 跨 sid 宿主路由：`TestMOBARealCrossSIDHostRouting`

源码在 [active/routing_test.go](../../scripts/testdata/moba/active/routing_test.go)，需要 `ROOST_MOBA_ROUTING=1`。同一台机器上五个 OS 进程经真实 NATS 服务总线互调：

| 进程 | 角色 | 持久化 |
| --- | --- | --- |
| 父进程 | 固定权威（加载 Round）兼管理端 | 自己的 WAL |
| sid 1000、1001 | Player 原服 | 各自的 WAL |
| sid 2000、2001 | battle host | 不持久化，只经 RPC 请求权威 |

权威和两个原服共用本次唯一的 Mongo 库。

演练过程：

1. 原服回查权威，核对成员与静态 sid 后，把绑定和输入转给当前宿主。宿主 2000 经 RPC 提交第 1 帧。
2. 管理端 `handoff` 到 2001 后，旧宿主的下一次提交被拒绝。
3. 新宿主加载后用 `RecoverRoomWithSnapshots` 重建 Room，每次加载都新建检查点缓存。十人重新绑定。旧 session 的输入、来源 sid 不符的请求都被拒绝。
4. 同队四人投降，第 2 帧由服务器参考判出终态。
5. 原服 1000 提交两笔奖励，不确认就被 SIGKILL。它重启后从自己的 WAL / Mongo 冷加载，与原服 1001 各自整队重投两遍。
6. 结果：十名玩家各一份回执，胜方 10 金币、1 胜，负方 1 负，十个 seat 全部确认。

宿主的发送器是空操作，连接上下文是合成的，奖励投递由测试驱动。宿主是正常停止，交接由管理端提交。

#### 快照与已提交门相关的失败信息

下面是去掉对应接线时这些测试的报错。含 `catch-up range trimmed from history` 和 `lockstep match: no reliable sender for catch-up` 的两条是框架返回的错误（`lockstep.ErrCatchupUnservable`、`lockstep.ErrCatchupUnavailable`），你自己的房间漏了同样的接线也会拿到。其余三条是测试在发送那一刻做的核对，框架不会替你报，自己的房间要用同类检查才能发现。

| 情况 | 报错 |
| --- | --- |
| Match 没配快照来源，起点早于历史窗口（`TestMOBAFiveVFiveKCPClientsRecoverFromSnapshotAfterLongDisconnect`） | `catch-up range trimmed from history: from 41, history starts at 232` |
| Room 没有已提交门（`TestMOBAFiveVFiveRoomKCPClientsRecoverFromCommittedSnapshot`） | `session 202 was sent frame 298 on the reliable lane while 297 was committed` |
| Room 没有已提交门（`TestMOBARoomCatchupNeverSendsUncommittedFrames`） | `catch-up page carried frames [25 26 27 28 29 30 31], want 25..30` |
| 用 `RecoverRoom` 代替 `RecoverRoomWithSnapshots` 重建（`TestMOBARealActiveRoundSnapshotRecoveryAfterSIGKILL`） | `lockstep match: no reliable sender for catch-up` |
| 已提交门失效，`servableHead` 直接取最新帧（`TestMOBARealActiveRoundSnapshotRecoveryAfterSIGKILL`） | `session 502 was sent frame 109 while 108 was committed` |

### 12. 跑框架自带的网络测试

```bash
GOWORK=off go test -race -count=1 ./framework/sync/lockstep ./framework/sync/nettransport
```

| 测试 | 覆盖 |
| --- | --- |
| `TestLockstepEndToEndGate` | 两个真实客户端（`FrameAssembler` + hash）与一个 `robot.LockstepBot` 经 loopback KCP 连同一个 Match：满载输入、超过冗余深度的连续丢包后追帧、错误 hash 判罚、追帧阻塞不拖住 Tick |
| `TestKCPTransportOOBAndReliableLoopback` | KCP 的 datagram 与可靠两条通道 |
| [tcp_test.go](../../framework/sync/lockstep/tcp_test.go) 的 `TestACatchUpOverEmbeddedTCPFollowsTheLinkInsteadOfOverflowingIt` 等 | 嵌入 TCP 时追帧随链路放慢，以及停读的连接 |
| `snapshot_test.go` / `tcp_test.go` | 快照恢复的判定、分块，以及经嵌入 TCP 的恢复 |
| `Example_snapshotRecovery`（[example_snapshot_test.go](../../framework/sync/lockstep/example_snapshot_test.go)） | 服务器参考模拟发布检查点的接线样例 |

### 13. 需要业务自己补的部分

下面这些框架没有默认实现，夹具里也只有教学版：

- ban / pick 与准备政策。
- 队伍与 MMR。
- 正式的英雄、装备与技能 Host。
- 战争迷雾的信息隐藏。
- 长局的分段日志与归档。
- 常驻的奖励调度。
- 权威进程的 HA。

## 限制

### 匹配与路由

- 匹配服务只在 `match.retention`（缺省 10 分钟）内对同一票集合返回原 Match，超期报 `ErrTicketMissing`。匹配器要在保留期内重试完，开局后自己保存 Match ID 到 battle host 的路由。
- 全服跨 sid 匹配需要独立 battle host 和跨 sid 输入路由，框架没有默认实现。可参考 5v5 夹具的做法自己写。
- 样例比赛目录最多 64 局，每名 Player 的 `MobaRewards` 账本最多 64 场，满了拒绝新登记或新奖。正式游戏要按赛季或分片设计归档。

### 输入、追帧与传输

- Lockstep 输入去重只覆盖 `ReplayHorizon`（64 帧），更早的重传会被当作首次到达。业务要自己限制允许迟到的帧数。
- 已裁出历史窗口的帧补不回来。没配快照来源时，越界追帧以 `ErrCatchupUnservable` 终止本场。长时间断线要能回来，就给 Match 配 `SnapshotProvider`，或调大窗口、自己设计检查点与输入日志。
- 宿主提交落后切帧超过 `RedundancyDepth - 1` 帧时，恢复中的会话会一直经可靠通道逐页跟随，不切回实时广播。让宿主每个 Tick 同步提交，像 Room 那样只落后一帧。
- 独立 Gate 的两条通道都只做准入，追帧不随链路放慢。快照按 `UnpacedBytesPerTick` 固定节流，快照大、链路慢时会被 Gate 断开，并在每次重连后从头重传。要按同步指南调整配置，或改用嵌入 TCP / KCP / QUIC。
- 玩家接入层（player TCP、独立 Gate）只提供 TCP。用 KCP 时，监听、握手鉴权、密钥和 Session 绑定要由宿主自己写。本例的固定测试密钥不能直接用于正式环境。

### 反作弊与信息隐藏

- 多数一致或相同的 hash 只能发现状态分歧，不能证明没有作弊。参考模拟、服务器准入、权限、配置版本、随机种子和输入审计要按实际方案确定。
- 全输入帧同步会把所有输入发给客户端，`Visible` 只是展示规则，挡不住改过的客户端看到敌方信息。真正需要隐藏信息时改用服务端状态同步。

### 持久对局、宿主与奖励

- 框架本身没有活动对局持久化的默认实现。双英雄入门不持久化活动对局，进程崩溃后这局无法续赛。需要续赛时，参照 5v5 夹具的“先提交、再广播”自己实现。
- 5v5 持久对局每帧重写整段日志并从第 1 帧重算，开销随局长增长，没有 tick 预算保证。样例上限 600 帧，经 handler 跑过的最长对局是 100 帧，业务纵切也不测每帧提交的耗时。正式长局要自己设计分段日志、检查点、批量提交和恢复上限，并按自己的帧率和人数压测。
- 缺省 async 提交下，进程崩溃不丢已回复的帧，但整机掉电可能丢掉最后一个组提交间隔里已经广播的帧，客户端会比恢复后的权威记录领先。恢复后从已持久的头部继续，客户端要按新权威的快照重置帧组装器（`ResumeAfterSnapshot`）。
- 业务 Epoch 只隔离 battle host。权威 Round 是单写 WAL，没有选主、lease 或自动 HA，宿主或权威崩溃后的切换要业务自己做。需要权威高可用时要另行设计。
- `FromSID` 的可信依赖于内部总线与部署 ACL。不要把总线暴露给不受信任的进程。
- 5v5 的原服奖励逐人到账，十人之间没有原子性，不承诺同时到账。某一步结果未知时，用同一个 Award 重投，回执保证只计一次。要有常驻的业务调度者扫描未确认的 seat 继续投递，夹具里没有这个服务。

### 测试覆盖范围

- 夹具只是样例，没有预设目标帧率、玩家规模、延迟预算或部署拓扑。真实客户端引擎、公网网关接线、移动网络、5v5 目标负载与 tick 预算、分位延迟、密集技能、跨机故障、断线长稳和回放存储都没有测试覆盖，上线前要自己定指标并补这些验收。
- 业务纵切的提交器是替身，不含文件 WAL 与 Mongo。要覆盖持久化，用 `ROOST_MOBA_REAL=1` 跑进程演练。
- 业务纵切里除四条 KCP 场景外，网络由记录器代替，宿主与权威在同一进程直接调用 Sender、不经 RPC。跨进程行为看 `ROOST_MOBA_ROUTING=1` 的演练。
- 业务纵切里的匹配不经服务 RPC、Redis 存储与认证，KCP 会话是固定的测试绑定。账号鉴权要业务自己接上并测试。
- MOBA 演练里的 Arena 快照只有几 KB，一块传完。快照大的游戏要按自己的快照大小测分块在限速链路上的表现，可参考[限速链路演练](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/LOCKSTEP-SNAPSHOT-DRILL-20261020.md)。
- 崩溃演练都在所有提交已回复之后才 SIGKILL，不覆盖提交在途或结果未知时的崩溃、fsync 失效和 WAL 损坏。这些情况上线前要自己演练。
- 进程演练的下行是记录器，KCP 客户端传输只在业务纵切的替身权威场景里测过，两者没有拼成一条端到端链路。上线前用真实客户端跑一遍。
- 进程演练都在同一台机器上，连接上下文是合成的，不含 NATS / Mongo 故障和跨机网络。
