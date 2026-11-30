# 自走棋框架学习与验收

这篇手册讲怎样用 core 的正式接口搭一个自走棋后端：八人一局，共享卡池，准备和战斗两个阶段轮流推进，终局按排名领奖。第一部分讲框架怎么用、为什么这样设计，给出阅读顺序和能编译的调用示例。第二部分讲怎么跑验收。最后的“限制”一节列出夹具和框架的边界。

棋子、羁绊、经济和战斗规则都由游戏自己定义。文中的业务夹具只是学习样例：三种棋子各 32 张的共享卡池，三格商店，三格战场加六格备用席，一张、三张、九张分别对应一星、二星、三星，准备 10 秒，战斗 1 秒，至多 8 回合，确定性战斗最多 32 步。框架和生成器里没有任何自走棋规则，生成器也不会生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。

最短的上手方式是在仓库根目录运行 `ROOST_AUTO_CHESS_KEEP=1 bash scripts/test-auto-chess-generated.sh`。它生成一个练习工程，跑完全部场景，再把工程留下来供阅读，步骤见 3.1 节。

其他游戏类型的手册：[SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)、[卡牌 RPG](CARD-RPG-INTEGRATION.md)、[合成休闲](MERGE-CASUAL-INTEGRATION.md)、[放置模拟](IDLE-SIM-INTEGRATION.md)。

## 第一部分：学习

### 1. 适合谁、先读什么

这篇写给准备用 core 做自走棋或其他多人回合竞技游戏后端的工程师。

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md) 和 [DataEngine](guide/03-dataengine.md)。第一次学的话，建议先读完 [SLG 手册](SLG-INTEGRATION.md)的第一部分，那里把 Entity、DAO、Nest 和实体定时器的基本接法讲得最细。多实体领奖的写法和[卡牌 RPG](CARD-RPG-INTEGRATION.md) 的开局、领奖相同。

自走棋在这里用**一局一个权威实体**：八名玩家的商店、经济、阵容和共享卡池都放在同一个对局房间里，所有玩家的操作由这个房间的 Nest 锁串行裁决。战斗由服务器在阶段切换时用冻结的阵容算出结果。所以不需要给每张卡建 Remote 实体，也不需要 Lockstep 那样的实时输入广播。

夹具的组装方式是“先装模块，只手写模块没覆盖的部分”：

- 对局房间就是 **room** 模块的 `Room` 实体，容量 8。它负责席位、代际与连接、在线状态和断线接管。
- 排名奖励走 **wallet** 模块。
- 建档走 **enter** 模块。
- 共享卡池、商店、经济、合星、阶段推进、确定性战斗和排名是手写的玩法核心。shop 模块做的是“用金币买道具”，没有共享卡池。turn 模块是顺序回合，不适合八人同时准备。

### 2. 状态归属

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 共享卡池、八席的商店 / 经济 / 等级 / 阵容、阶段与回合、战斗快照、排名、领奖事实、每席命令回执 | `RoomDao` 末尾追加的 `ChessState`（业务 JSON）与 `ChessWakeTimer` | room 模块的 `Room` 已是 World 锁档 | 整局是一段业务 JSON，每席账本至多 128 条；席位的代际与连接不在 JSON 里，归 room 管 |
| 八个席位、代际与连接、在线、断线接管、名单准入 | **room** 模块的 `Room`（`RoomDao.Seats` / `Online`） | 开房在 `ChessInit` 里调 `Room().Open(8)`；玩家经 `RoomJoin` 入座，经 `RoomReconnect` 接管；断线订阅自动调 `RoomDisconnect`；名单准入是 `event.RoomJoining` 的监听（`game/entities/room/chess.go`）；命令先过 `Room().Authorize` | 在线状态不落库，重启后全员断线；房间不广播 |
| 阶段期限（准备超时、战斗结算） | Room 的实体定时器（类型号 `TimerChessPhase`）和 `ChessWakeTimer` | `roost add timer --entity Room`；节点存进 DAO，驱动在到期时投递 Tick | 每次到期只推进一个阶段；加载后到期节点只触发一次，框架不追帧 |
| 永久金币 | **wallet** 模块（`PlayerDao.Wallet`） | 领奖调 `Wallet().Add(奖励)`。“领过没有”由房间上的 `Claimed` 保证，所以用不留回执的 `Add` | 只承接领奖；跨 sid 发奖要另接 Remote / Saga |
| 建档 | **enter** 模块（`PlayerDao.Enter`） | 进入游戏时调 `EnterInit`；领奖时查 `Enter().Built()` | 只装 enter，不装 login / portal |
| 领奖 | Player + Room | 多实体 Sender `MultiSync_ChessClaim`：房间的 `Claimed` 和 wallet 金币在同一笔事务里 | 排名由服务器终态决定，客户端不能传胜者或奖励额 |
| 配置（棋子张数 / 价格 / 属性、阶段时长、回合上限） | configdata Store / Snapshot | 注册对象定义，Load 时校验，成局时捕获并整份写进对局 | 已开始的对局沿用成局时那一代配置 |
| 成局名单与随机种子 | 匹配 / 房间服务 | `Sync_ChessInit` 开房，并第一次固定八个完整 Player ID、服务器种子和配置 | 同一 Room ID 改名单会被拒，也不会重掷种子；已有人入座的普通房不能改造成对局房 |
| 客户端看到的对局 | 业务视图 `View` | 锁内读取，按观察者裁剪 | 只有本人能看到自己的经济、商店和备用席；视图里没有种子、卡池余量和对手账本 |
| 登录与账号 | account / Player 静态 sid | 复用正式的生命周期和登录鉴权 | 夹具直接用合成的已鉴权身份和固定连接串；账号链见[玩家接入](PLAYER-ACCESS.md)和 game-demo |

一条命令从进来到回复的路径：

```mermaid
flowchart LR
    A[已鉴权请求] --> B[生成 Sender]
    B --> C[Nest 锁 Room]
    C --> D[room 核对代际 / 连接 / 在线，再核对 Seq / 回合 / 期限]
    D --> E[改商店 / 经济 / 阵容，八人都准备则冻结战斗]
    E --> F[替换阶段定时器]
    F --> G[WAL 提交（async）]
    G --> H[回复回执]
    G --> I[提交后报告新期限给驱动]
    I --> J[到期投递 Tick：推进一个阶段]
```

业务 handler 不写 durability，用缺省的 `async`。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已经回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔，缺省是 10ms。回复时 Mongo 也不一定已经投影。细节见 [DataEngine](guide/03-dataengine.md)。

### 3. 生成工程与调用

#### 3.1 生成练习工程

在仓库根目录、用 go.mod 声明的工具链运行：

```bash
ROOST_AUTO_CHESS_KEEP=1 bash scripts/test-auto-chess-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成工程在其中的 `project/`。脚本做的就是一个新工程的接入步骤：

1. 建工程：`roost project new auto-chess-practice -module example.com/auto-chess-practice -template game`。
2. 装模块：`roost module add room wallet enter`。脚本通过公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) 的 `add` 来装。Player 和 Room 的主 DAO、玩家 TCP 接入都由安装计划代办。然后运行 `roost add timer --entity Room`。
3. 写业务。只改下面几处：
   - 在 room 模块的 `db/def/room.go` 里，`RoomDao` 末尾加 ``ChessState string `store:"chess_state" dao:"nosync"` `` 和 ``ChessWakeTimer int64 `store:"chess_wake_timer" dao:"nosync"` ``。
   - 放入业务包 `game/modules/autochess/`。
   - 放入定时回调 `game/entities/room/timer_handlers.go`，覆盖 `add timer` 生成的示例。
   - 放入名单监听 `game/entities/room/chess.go` 和 handler `game/handler/auto_chess.go`。

   Room 的实体注解已经是 `EntityCategoryWorld`（room 模块写的）。领奖时 Room 和 Player 一起锁，锁序固定，不用再改。Player 上也不用再加金币和建档字段，wallet 和 enter 的状态由安装器追加。
4. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> auto-chess`。它会安装业务 PB、已鉴权 TCP 到 Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
5. 运行 `roost generate`，生成组件、访问器和 Sender。不要手改生成文件。加字段时 generate 会打印 `WARN: … new stored key …`，这是 DAO 持久键变化的提示。加字段不需要迁移，老文档读出来是零值。持久键的规则见第 7 节。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装配好 Room 的定时器驱动：绑定 Nest，启动和停止投递循环，业务时间用驱动缺省的 `fctx.Now`。`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线业务不用手写。

测试里出现的 `TimerDriver.SetClock`、`Bind`、`DeliverDue`、`Start` 是用例自己搭 Nest、控制投递时机用的替身接线。生产装配不需要照抄。

#### 3.2 阅读顺序

进入 `project/` 后按下面的顺序读。括号里是仓库内的源文件。

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/autochess/rules.go`（[rules.go.txt](../../scripts/testdata/auto-chess/rules.go.txt)） | 配置怎样经校验发布？对局为什么在成局时冻结一代？ |
| 2 | `game/modules/autochess/state.go`（[state.go.txt](../../scripts/testdata/auto-chess/state.go.txt)） | 一局里有什么？卡池张数守恒怎样校验？视图怎样按观察者裁剪？商店抽卡怎样由种子 + 序号决定？ |
| 3 | `game/modules/autochess/match.go`（[match.go.txt](../../scripts/testdata/auto-chess/match.go.txt)） | 命令怎样核对序号 / 回合 / 期限（代际与连接已由 handler 交给 room）？八人准备后怎样冻结战斗？战斗、淘汰、收入与终局怎样结算？ |
| 4 | `game/handler/auto_chess.go`（[handlers.go.txt](../../scripts/testdata/auto-chess/handlers.go.txt)） | 成局（开房）、命令身份（`chessMember` 交给 room）、查回执、领奖（wallet）分别在哪个锁与提交边界里生效？阶段定时器在哪里替换？ |
| 5 | `game/entities/room/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/auto-chess/timer_handlers.go.txt)）、`game/entities/room/chess.go`（[room_roster.go.txt](../../scripts/testdata/auto-chess/room_roster.go.txt)） | 到期回调怎样核对身份？离线很久为什么只推进一个阶段？名单怎样拦在 room 的入座之前？ |
| 6 | `game/handler/syncsender/` | 生成的 Sender 怎样把 Match ID、Player ID 与业务参数交给 Nest；业务调用它，不手改 |
| 7 | [gameplay_test.go.txt](../../scripts/testdata/auto-chess/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/auto-chess/rules_test.go.txt) | 并发、拒绝、回滚、阶段推进与隐私怎样实际验证 |
| 8 | [persistence/recovery_test.go](../../scripts/testdata/auto-chess/persistence/recovery_test.go) | 已确认但未投影的记录在 SIGKILL 后怎样恢复？冷加载后驱动怎样续完整局？ |

读代码时会遇到几种身份，要分开理解：

| 身份 | 含义 |
| --- | --- |
| Room ID、Player ID | 框架的完整 EntityID |
| `Seq` | 某一席在本局内永久递增的命令序号 |
| `Epoch` | room 分配的席位代际。每次 `RoomReconnect` 接管加一，只增不减 |
| 连接标识 | 服务端 Session 给这条物理连接的标识 |
| `Round` | 命令所属的回合 |
| `Draw` | 对局的商店抽卡序号 |
| 定时器节点 ID | 房间内另一套独立的身份 |

另外有四个容易混的版本概念：配置内容 hash、业务 `State` 里的 `Schema`、DAO 的 `_schema`、core 版本。这是四个不同的概念，不要混用。

#### 3.3 用 Sender 调用

下面的文件放进保留的生成工程（例如 `internal/chessflow/flow.go`）就能编译。

- `client` 是当前服务的 Nest 客户端。
- `catalog` 是进程启动时用 `autochess.OpenCatalog` 打开的配置。
- 调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装从本条消息冻结的业务时间 `fctx.NowMilli()` 填入，Sender 的签名里没有它。业务时间的规则见[时间与定时器](guide/10-time.md)里讲业务时间取自 ctx 的一节。
- 所有 EntityID 都是完整 ID。

```go
package chessflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	roomentity "example.com/auto-chess-practice/game/entities/room"
	syncsender "example.com/auto-chess-practice/game/handler/syncsender"
	"example.com/auto-chess-practice/game/modules/autochess"
	roomlogic "example.com/auto-chess-practice/game/modules/room"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// startMatch 是匹配服务成局后的调用：名单、种子、配置与时间都来自服务器。matchUnique 是服务端分配、不复用的房号；
// 开房与名单同一笔事务（ChessInit 里调 Room().Open(8)），同号重试不重掷种子；改名单被拒。
// 玩家建档走 enter 模块（进入游戏时的 EnterInit），领奖前必须建成。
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
	rooms, err := roomentity.LifecycleFromRegistry(registry) // 与 room.Open 相同：先经 lifecycle 取到或建出实体
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, matchUnique); err != nil {
		return 0, err
	}
	return matchID, syncsender.NewAutoChessSender(client).Sync_ChessInit(ctx, matchID, seats, rules, hex.EncodeToString(raw))
}

// buyAndReady 是已鉴权入口的调用顺序：玩家先经 room 的 RoomJoin（或换连接后的 RoomReconnect）入座，再读本人视图、
// 买商店第一格、宣布准备。每条命令带视图里的 Epoch / 下一个 Seq / 当前回合；Player ID 与连接标识都取自服务端 Session。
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
		command := autochess.Command{Seq: v.Self.NextSeq, Epoch: v.Self.Epoch, Round: v.Round, Kind: kind}
		if _, err := s.Sync_ChessCommand(ctx, matchID, playerID, connection, command); err != nil {
			return err
		}
	}
	return nil
}

// claim 在终局后领奖：奖励由服务器排名推导，经 wallet 到账，重试返回同一额度、不重复发放。
func claim(ctx context.Context, client nest.Client, matchID, playerEntityID int64) (int64, error) {
	return syncsender.NewAutoChessSender(client).MultiSync_ChessClaim(ctx, playerEntityID, matchID)
}
```

命令的 `Kind` 取值：

| `Kind` | 含义 | 参数 |
| --- | --- | --- |
| `buy` | 买商店里的一格 | `A` 是商店格 |
| `sell` | 出售一个单位 | `A` 是 0～8 的单位格 |
| `move` | 交换两格 | `A` / `B` 是两个格子，0～2 是战场 |
| `refresh` | 刷新商店 | 无，`A` / `B` 填 0 |
| `xp` | 买经验 | 无，`A` / `B` 填 0 |
| `lock` | 切换锁店 | 无，`A` / `B` 填 0 |
| `ready` | 宣布准备 | 无，`A` / `B` 填 0 |

公网入口只接收命令本身。Room ID 由房间路由给出。Player ID、连接标识、配置、种子、服务器时间、胜者和奖励都由服务器填。

断线和接管由 room 模块处理。连接关闭时，断线订阅自动调 `RoomDisconnect`。换了连接的玩家带上次的代际发 `RoomReconnect`（这是客户端协议）。旧连接迟到的断线事件踢不掉新连接。

示例只演示调用方式。真实代码里每次调用的错误都要按业务逐个处理。接网络协议时，把 `autochess.ErrRule` 映射成业务错误码。存储或内部故障按 [Nest / Entity](guide/02-nest-entity.md) 里“回复错误判别”一节处理。

`matchUnique` 要用 id-gen 发的新号，再经生成的 lifecycle `GetOrCreate` 取到或建出实体，这和 `room.Open` 的做法相同。直接 `Create` 不读存储，所以不能用它复用删过档或存了还没加载的 ID。删档后这个 ID 就不能再用，见 [DataEngine](guide/03-dataengine.md) 里“冷加载与 schema”一节。对局归档要和领奖防重一起设计。不要删掉房间再用同一个 ID 重建，room 已关闭的房号也永远不会再开。

#### 3.4 测试场景与对应契约

测试名都以 `TestAutoChess` 开头。

| 场景 | 业务操作 | 对应的框架契约 |
| --- | --- | --- |
| `MergeSellAndPoolConservation` | 九张同种连锁合成三星、出售三星 | 合星与出售都按真实张数守恒，九张全部回池 |
| `CombatReplayOddByeAndElimination` | 七人存活（一人轮空）、三星对战 | 战斗是纯函数，能从冻结阵容重算出同一结果；奇数席一人轮空、淘汰定名次 |
| `StrictDecodeAndBoundedRecovery` | 状态被改、凭空多出卡、伪造战斗伤害、离线一小时 | 严格解码拒绝不守恒与伪造结果；一次推进只走一个阶段，不快进整局 |
| `CatalogReloadDoesNotRepriceFrozenMatch` | 合法与非法热更 | 合法热更不改已开始对局的配置；非法热更整次被拒、当前快照不变 |
| `SharedPoolConcurrentPurchaseAndRetry` | 八席同时买、每条命令四个并发 | 一局一个锁 + 每席序号：每席只买到一次、一份回执，卡池守恒 |
| `ReadyRaceFreezesOneBattle` | 八席各三个并发准备 | 只冻结一场战斗、只挂一个定时器；准备后用这一席当前代际发的新命令被拒；下一阶段只结算一次 |
| `DeadlineRejectsLateInputAndDisconnectCannotStall` | room 的 `RoomDisconnect` 标断线、期限后到达的准备 | 标断线返回 changed=true，其他席的视图里 `Connected=false`；断线席位的新命令由 room 的 `Authorize` 拒绝（`room_stale_epoch`），状态和定时器不变；期限到了的命令被拒，阶段照常推进 |
| `ReconnectFencesAndPrivateView` | `RoomReconnect(旧代际, 新连接)` 接管、旧代际断线事件、旧连接查回执、局外人查看与入座 | 接管后旧代际的命令被拒；旧代际的断线返回 changed=false、不报错，新连接仍在线；新连接可按新代际和原序号查旧回执；旧连接拿新代际查回执被拒（`room_stale_epoch`）；局外人查看被拒，局外人 `RoomJoin` 被名单监听拒绝（`room_not_member`）；视图不含种子、不与存档共享内存 |
| `FormationLevelShopLockAndConfigFrozen` | 上阵数受等级限制、锁店、升级、成局重试带新配置 | 进入战斗时阵容被冻结；锁店跨回合保留；同 Match 重复成局不改配置、不重掷 |
| `UndoRestoresPoolRandomReceiptAndTimer` | 刷新商店后 handler 失败 | 卡池、费用、抽卡序号、回执与定时器节点一起回滚，重试照常生效 |
| `TerminalRanksAndConcurrentRewards` | 打到终局、同分按席序、领奖中途失败、八人各四个并发领奖 | 多实体领奖事务：失败时房间与 wallet 一起回滚；每人只得一份按排名的奖励，wallet 的 `Wallet.Coins == (9 - 名次) × 10`；终局后不再挂定时器 |
| `LedgerFullKeepsOriginalReceipt` | 一席账本填满 128 条 | 满了拒绝新命令而不淘汰旧回执，旧命令重放仍得原回执 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令：每条新连接先接管席位（`reconnect` → room 的 `RoomReconnect`），业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路；TCP 重连并接管之后，旧代际的原样重放被拒，客户端改用 `ChessReceipt` 按新代际查旧回执；鉴权与提交器是替身（见 [Robot](ROBOT.md)） |

几点说明：

- 全部 Nest 场景都用 enter 的 `Sync_EnterInit` 建档，成局后八席各自经 room 的 `RoomJoin` 入座，代际由 room 分配，每席不同。
- 前四条规则场景直接调 `Apply(玩家, 命令, 在线, 时刻)`。“在线”是 room 报告的在线状态，规则场景传 true。业务状态里没有每席的 `Epoch` 或 `Connected`。
- 基础用例由用例自己调驱动的 `DeliverDue` 推进阶段。实体一直在内存里，不启动投递循环。
- 表里的数值都是样例，不是框架的公共规则。
- 怎样自己跑这些场景见第 10 节，没有覆盖的部分见最后的“限制”一节。

### 4. 成局时冻结配置与随机种子

`OpenCatalog` 用 `configdata.MustRegisterObject` 登记 `chess_rules`（文件 `chess.json`）。`Validate` 失败时整次加载或重载被拒，旧快照继续服务。发布规则见[配置与数据表](guide/07-config.md)。

成局时先取 `catalog.Current()`，再调 `CaptureRules`，把整份 `Rules` 写进对局。这样八名玩家在一局里看到的是同一代价格和属性，热更只影响新开的对局。

商店抽卡由服务器种子和对局的 `Draw` 序号派生，所以 handler 失败回滚后重试，结果还是同一个。种子由服务器的安全随机源生成，测试里固定种子是为了便于复现。种子不进视图。

公网请求**不携带** Rules 或种子。

### 5. 阶段、期限与断线

每次写对局时，handler 的 `saveChess` 会替换阶段定时器：`RemoveTimer` 删旧节点，`NewTimerAt` 登记新期限，节点 ID 记进 `ChessWakeTimer`。终局后不再挂定时器。

阶段这样推进：

- 准备阶段里，八名存活玩家都准备了，就在这条命令的事务里直接冻结四场战斗。
- 没有全部准备，就等准备期限到了由定时器冻结，用玩家当时的阵容托管。
- 战斗期限到了，结算伤害、淘汰、收入和刷新，进入下一回合。
- 达到回合上限或只剩一人时，排名收口。

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant M as Room DAO（ChessState）
    participant T as 实体定时器
    C->>N: Room ID + Player ID + 连接 + 命令
    N->>M: room 核对代际 / 连接 / 在线，再核对序号、回合、期限
    N->>M: 改商店 / 经济 / 阵容；八人都准备则冻结战斗
    N->>T: 删除旧节点，登记新期限
    N->>N: WAL 提交（async）
    N-->>C: 回执
    T->>N: 到期投递 Tick（当前节点 ID / 期限）
    N->>M: 推进一个阶段，登记下一期限
```

到期回调会核对节点 ID 和原期限，所以旧的计时事件不会推进新阶段。

**框架不追帧**：实体不在内存期间到期的节点，加载后只触发一次（见[时间与定时器](guide/10-time.md)里“按实体的持久定时器”一节）。本例据此只推进一个阶段，下一个期限从实际触发时间起算。离线一小时后加载，也不会在一次加载里把整局打完。

断线和接管的行为：

- 掉线的席位不能再发新命令，`Room().Authorize` 返回 `room_stale_epoch`。掉线由 room 的 `RoomDisconnect` 标记，连接关闭时由断线订阅自动调用。
- 掉线不阻塞阶段，期限到了照常推进。期限之后到达的命令被拒。
- 接管用 room 的 `RoomReconnect(旧代际, 新连接)`，通过 CAS 拿到新代际。之后旧代际的命令被拒，旧代际迟到的断线事件返回 `false`，不影响新连接。
- 新连接可以用当前代际按原序号查旧回执：`Sync_ChessReceipt(match, player, connection, epoch, seq)`。
- 代际由 room 在 Nest 事务里分配，连接标识来自服务端 Session。客户端传一个数字不能算接管。
- 已有回执的重放和查回执只经 `Room().Member` 和连接核对，不要求在线。所以进程重启后虽然全员断线，原连接、原代际的重试仍能拿到原回执。新命令要先 `RoomReconnect`。
- 结果未知时，保留原来的 Room ID、Player ID、Epoch、Seq 去查询或原样重发。不要换一个序号再买一次。

### 6. 领奖与幂等身份

`MultiSync_ChessClaim(player, match)` 同时锁 Player 和 Room。它回查终态和该席排名，把 `(9 - 名次) × 10` 金币经 wallet 的 `Add` 发到账上，和房间的 `Claimed` 在同一笔事务里提交。并发重试和冷加载后的重试都只得一份。“领过没有”只看 `Claimed`，所以这里用不留回执的 `Add`。

领奖的前提和边界：

- Player 必须已经经 enter 的 `EnterInit` 正式建档，也就是 `Enter().Built()` 为真。只用 `Create` 建出内存实例，记录不一定已持久化。
- 领奖不要求在线，也不过 room 的身份围栏，玩家身份取自会话。
- 这是同一原服内的多实体原子提交。Player 在别的 sid 时，要经 Remote / Saga 回原服发奖。Saga 原生步骤的单进程容量有限，见 [Saga 指南](guide/06-saga.md)里“接入与运维”一节。

每席账本是对局里的持久业务事实，和资产同一笔事务。它不是服务用的短期去重环。每席至多 128 条，满了就拒绝该席的新命令，不淘汰旧回执。定时器仍会推进，终局后仍能领奖。

### 7. 重连视图与存储格式

重连时调用锁内的 `Sync_ChessView(ctx, match, player, connection)` 取当前视图。它先经 room 的 `View` 核对成员和连接，断线时也能读。

| 部分 | 内容 |
| --- | --- |
| 公开部分 | 各席的血量、名次、准备状态、room 报告的在线状态、战场三格 |
| 本人部分 | 公开部分之外，再加当前代际、经济、等级、商店、备用席、下一个序号 |
| 不包含 | 种子、卡池余量、对手的商店 / 备用席 / 账本 |

不要给 `State` 加 Sync 标记，也不要直接下发整个实体。需要推送时，按[玩家接入](PLAYER-ACCESS.md)里讲 self_sync 的一节写业务视图。

存储格式分两层。

第一层是 **DAO 持久键**。`chess_state`、`chess_wake_timer`，以及模块的 `wallet`、`enter`、`seats` 等 `store` 键，就是 Mongo 文档里的键。`roost add timer` 加的节点字段和种子字段也一样。以后改 Go 字段名时要保留原来的 `store` 键。改了 `store` 键或删了字段，库里的旧键不再加载，下一次整文档写回时就丢了，而 `roost generate` 和加载时只打 WARN。要改就先做离线迁移，见 [schema 变更手册](SCHEMA-MIGRATION.md)。

第二层是**业务 JSON**。`ChessState` 里的 `Schema=1` 是业务格式版本。加载时会拒绝未知字段、未知版本、卡池张数不守恒和重算不一致的战斗结果。改业务格式同样要离线迁移，并配套改代码。只改 DAO 的 `_schema` 不会迁移 JSON 内容。

### 8. 接入注意事项

- 不要每张卡建一个实体。共享卡池的一致性靠“一局一个锁”最简单。拆成许多实体后，买卡要跨实体事务，锁序和死锁都得自己处理。
- 名单监听要放行普通房。`OnChessJoining` 只拦 `ChessState` 非空的房。如果把普通房也拦住，room 模块自带的 34 条场景（用的都是普通房）在 `module verify` 里会失败。
- 连接标识必须来自服务端 Session，用 `room.ConnectionKey(session)` 取。如果从客户端 PB 里取，或者用玩家号代替，旧连接就能操作新席位。room 的 [README](../../modules/room/README.md) 讲了连接标识的规则。
- 定时器回调只改本实体。回调里只经组件 API 操作本房间的期限，不另建调度器，也不直接改节点 map。需要 Player 一起变化的事交给多实体 handler，见 [SLG 手册](SLG-INTEGRATION.md)里“定时器回调能做什么”一节。
- handler 里不要发同步 Nest 请求。已知的参与者一次传给多实体 Sender。handler 内的同步请求会被框架拒绝，返回 `ErrSyncInHandler`。
- 锁目标要能被识别。不写 `target` / `targets` 时，Nest 生成器把类型名含 `Entity` 的参数推断为锁目标，本例是 `IChessMatchEntity` 和 `IChessPlayerEntity`。找不到时 `roost generate` 会报错并点名是哪个 handler，见 [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。

### 9. 练习

试着加“羁绊：同种三个上阵时攻击加成”或“选秀回合”。先写清楚这几件事：状态的拥有者，幂等身份用哪个序号域，事务有哪些参与者，配置用哪一代，阶段推进在恢复时怎么处理。然后再选 Nest、定时器或 Saga。不要另造一套和框架平行的持久或并发状态机。

## 第二部分：验收

### 10. 跑业务纵切

在仓库根目录运行：

```bash
bash scripts/test-auto-chess-generated.sh
```

脚本按 3.1 节的步骤生成工程，并把 replace 指回当前仓库。之后依次做这些检查：

1. 跑 3.4 节的 13 条顶层场景，带 `-race`，其中 1 条是业务 Robot。13 条必须全部实际通过，出现 skip 也算失败。
2. 对生成工程执行 `go build`、`go vet`、`roost id check` 和 `roost generate --check`。
3. 经 `genre-common/modules.sh verify` 跑已装模块自带的场景，底层是 `roost module verify --json`。每个模块的通过数要等于本检出 `modules/<名>/module.yaml` 里的 `verify.pass`，且没有 skip。
4. 把真实依赖用例复制进工程，只做 `go vet`，不运行。生成器签名一变，这一步就会编译失败。

成功后脚本删除临时工程。失败时，或者设置了 `ROOST_AUTO_CHESS_KEEP=1`，工程会保留下来。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_AUTO_CHESS_KEEP=1` | 成功后也保留生成工程 |
| `ROOST_AUTO_CHESS_REAL=1` | 追加第 11 节的真实 WAL / Mongo 崩溃恢复用例 |
| `ROOST_DATAENGINE_IT_MONGO_URI` | 真实依赖模式下隔离 Mongo 副本集的地址，不设置时脚本直接报错 |

`scripts/pretag.sh` 每次发版都会跑缺省模式。真实依赖模式不挂在 `dataengine-env.sh test` 上。改了 `game` 模板、`add dao` / `add entity` / `add timer`、多实体 Sender 或 Nest 生成时，请手动跑一次。

业务 Robot 用例是 `TestAutoChessRobotBusiness`，由 `scripts/testdata/robot-common/install.py` 安装，对应 3.1 节里接入 Robot 的那一步。它走真实 TCP / PB → 正式 Sender / Nest → DAO 的业务闭环，断言结算重试、TCP 重连和拒绝路径，同时生成 `cmd/robot` 与 `loadtest/README.md`。这条用例里鉴权与持久化都是替身。十三类玩法的 Robot 结果和网络验收边界见 [Robot](ROBOT.md) 的“13 类玩法验收”一节。

这组场景覆盖：

- 公共 CLI 与模块安装器生成的 Player / Room DAO，包括 room、wallet、enter 的状态和自走棋追加的字段。
- Room 实体定时器、多实体 Sender 与 Nest 在 12 个业务组合下的事务、undo 回滚、锁顺序、业务幂等、room 身份围栏与期限核对。
- 配置原子发布与对局冻结。
- 视图按观察者裁剪。

夹具里的数值都是样例。

### 11. 跑真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备独立的 Mongo 副本集，把地址设到 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享业务库。在共享的隔离环境里，遵守那份说明里的持锁与命名规则。然后运行：

```bash
ROOST_AUTO_CHESS_REAL=1 bash scripts/test-auto-chess-generated.sh
```

它在第 10 节的检查之后追加 `TestAutoChessRealCrashRecovery`。用例使用本次运行专用的 DAO 库与 WAL 目录，分四步：

1. 子进程经文件 WAL 提交，业务命令用缺省的 async。提交的内容是：八名玩家建档（enter），开房与名单，八人各经 room 入座，每人买卡、上阵、准备。第八人准备时冻结四场战斗。后台投影是关着的。用例断言 WAL 里恰好有 50 条已确认、未投影的记录：9 个实体新建、8 次建档、1 次开房与名单、8 次入座、24 条命令。在 Nest 之外用 `Create` 新建持久实体时，每个实体会补一条 strict 隔离事务，这就是那 9 条。随后父进程 SIGKILL 自己启动的这个子进程。
2. 父进程用同一份 WAL 和 Mongo 冷加载，业务时间推进一小时。它核对整局状态（卡池、冻结的战斗、回执）与定时器 ID。room 的席位与代际都还在，在线状态为空，也就是全员断线。用原连接、原代际重放全部 24 条玩家命令，得到原来的回执。重放不要求玩家在线。它还核对冷加载已把存量期限报告给驱动索引（`DueOf`）。
3. 启动驱动自己的投递循环 `Driver.Start`。用例不调用 `DeliverDue`，也不手发 Tick。对离线了一小时的战斗阶段，循环只补触发一次，进入第 2 回合准备，期限从当前业务时间起算，entitytimer 的 `delivered_total` 增加 1。之后用例每次把业务时间推到新期限，循环按时投递一次、推进一个阶段，计数逐次加 1，直到终局不再挂定时器。终局时投递总数应为 1 + 2×(终局回合 − 1)。样例打满 8 回合，总数是 15。第 1 回合从准备到战斗由写进程里第八人准备触发，不经定时器，所以不在计数里。全程 `redelivered_total` 增量为 0。Room 驱动只投递阶段节点，重放的玩家命令命中原回执、不重排定时器，所以计数只有这一个来源。停掉循环后，八人各领奖三次，金币按名次各只发一份。
4. 正常关闭后再起第三个进程冷加载，核对整局状态与八人金币。再重放全部命令与领奖，结果不变。

成功后删除本次的库。失败时保留生成工程、WAL 和库名，供你诊断，查完需要手动删除。

这个用例覆盖：

- 业务命令用 async，写进 WAL 文件就回复。已回复的提交在进程被 SIGKILL 后，能从未投影的 WAL 恢复，整局不会重新初始化。恢复的内容包括共享卡池、随机进度、冻结的战斗、回执、room 席位与代际、阶段定时器。
- 在线状态按 room 的契约清空。全员断线不妨碍阶段推进到终局。
- 冷加载把存量期限报告进驱动索引。
- 加载后投递循环只补一个阶段，之后每个期限投递一次、推进一个阶段，直到终局，没有重投。
- 跨进程重试不会重复购买或重复发奖。

### 12. 判断问题归谁

棋子、羁绊、经济与战斗规则由游戏自己实现，框架缺少默认实现不算框架缺陷。只要接口调用合法，却出现下面任何一种情况，就应在公共实现里修复：丢期限、卡池不守恒、重复扣费或重复发奖、状态越权、生成物编译失败。

本机功能、跨机故障和长稳要分开下结论。没有实际跑过的部分，按未验收处理。

## 限制

### 运行与恢复

- room 的在线状态不落库，进程重启后全员断线：原连接、原代际的重放仍得原回执，新命令要先 `RoomReconnect`。
- room 不广播：需要给客户端推送时，按 self_sync 自己写业务视图。
- 实体不在内存期间到期的阶段节点，加载后只触发一次，一次只推进一个阶段：框架不追帧，长时间离线的对局要靠后续到期逐步推进。
- 缺省 `async` 下整机掉电或内核崩溃可能丢最后一个组提交间隔（缺省 10ms）的已回复修改，回复时 Mongo 也不一定已投影。
- 改 `store` 键或删 DAO 字段后，库里的旧键不再加载，下一次整文档写回即丢失，生成和加载时只打 WARN：要改先做离线迁移。
- 删过档的 Room ID 不能再用，room 已关闭的房号也永不再开：每局要用 id-gen 发的新号。

### 业务夹具的边界

- 夹具里每席命令账本至多 128 条，满了拒绝该席的新命令、不淘汰旧回执：定时器照常推进，终局后仍能领奖，按自己的玩法定好上限。
- `MultiSync_ChessClaim` 只在同一原服内原子：Player 在别的 sid 时要经 Remote / Saga 回原服发奖，夹具没有实现跨 sid 发奖。
- 当前存储是教学规模：每席账本 128 条、至多 8 回合、整局状态每次整体编码提交、加载时重算战斗结果，没有生产吞吐或延迟承诺，容量与长稳也没有验收。
- 夹具没有演示 id-gen、lifecycle 与匹配服务的接线，也没有联调客户端引擎：这些要按[玩家接入](PLAYER-ACCESS.md)和 game-demo 自己补。
- 以下功能夹具没有实现，也没有验收，缺少它们不算框架缺陷，需要时自己补：真实匹配 / 取消 / 候补、入场扣费、经真实 TCP / Gate 的断线订阅、公网客户端与观战协议、装备 / 羁绊 / 选秀、自动奖励投递、赛季 MMR、长期归档、权威宿主 HA。

### 测试没有覆盖的部分

- 第 10 节的场景用的是替身提交器，不经过文件 WAL 的 fsync，也不连 Mongo；持久化行为要看第 11 节的真实依赖模式。
- 第 10 节里定时器由用例调用 `DeliverDue` 驱动，实体一直在内存，没有覆盖投递循环和加载后补触发；这两点由第 11 节覆盖。
- 两种模式里的八个“玩家”都是同一进程里的并发调用，不是八个网络客户端；两种模式都没有 Redis / NATS，也没有覆盖多进程部署或跨机（第 11 节的几个进程是先后启动的，同一时刻只有一个在写）。
- 夹具的鉴权是合成的已鉴权身份，连接标识是固定串，断线由用例直接调 `RoomDisconnect`，没有经过断线订阅；上线前要用真实账号链和 Gate 重新验收。
- 第 11 节只覆盖已确认提交后的崩溃；提交在途或结果未知时的崩溃、磁盘断电、WAL 损坏或丢盘都没有覆盖。
- 第 11 节冻结了业务时钟，由循环按 MaxWait 重读，没有覆盖系统时钟下的长时间计时；准入失败重试与 Redeliver 由 entitytimer 包自己的测试覆盖。
- Room 的定时器驱动是包级的，测试里调 `room.TimerDriver.SetClock` 后用 `SetClock(nil)` 撤不掉：同一测试进程里先跑本玩法再跑别的 Room 定时器场景（例如再装 turn）会读到这只时钟，按 `-run` 分开跑即可。
