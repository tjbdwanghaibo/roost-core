# 合作塔防接入手册

这份手册讲怎样用 core 做一个合作塔防：四名玩家共用一份金币建塔，怪物沿路径进攻基地。它把这条业务路径上的每一步对应到 core 的正式接口，按配置、成局、建造、波次、领奖的顺序给出读法和能编译的调用示例。准备做塔防、合作 PvE 守关一类游戏时读：第一部分讲框架怎么用、为什么这样设计，第二部分讲怎样跑验收、验收覆盖到哪里。

最快看到一个能跑的工程，在仓库根目录运行：

```bash
ROOST_TOWER_DEFENSE_KEEP=1 bash scripts/test-tower-defense-generated.sh
```

## 第一部分：学习

### 1. 读者与前置阅读

这篇写给准备用 core 做塔防、合作 PvE 守关一类游戏的后端工程师。

地图、塔、怪物、经济和波次都由游戏自己定义。工程的组织方式是“装模块，只写模块没覆盖的部分”：席位与重连归 `room` 模块，玩家金币归 `wallet`，建档归 `enter`，塔防房并入 room 的 `Room` 实体。

文中的业务夹具只是学习和验收用的样例：5×5 地图，入口格 0，基地格 24，三波、每波三只怪物，可以建造、升级、出售，全员准备或期限到达就开波。框架和生成器都不含塔防规则，生成器也不生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。

其他游戏类型的手册：[SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)、[卡牌 RPG](CARD-RPG-INTEGRATION.md)、[合作生存撤离](SURVIVAL-EXTRACTION-INTEGRATION.md)。

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md) 和 [DataEngine](guide/03-dataengine.md)。第一次学的话，建议先读完 [SLG 手册](SLG-INTEGRATION.md)的第一部分再来。那里把 Entity、DAO、Nest 和实体定时器的基本接法讲得最细。

塔防用的是**服务器权威房间**。一个房间实体（room 模块的 `Room`）拥有地图、塔、路径、怪物、基地和共享金币。四名玩家的命令都在这个实体的 Nest 锁内裁决。

战斗由服务器按期限一步步推进。客户端只提交建造、升级、出售和准备，不上报命中、伤害或怪物坐标。需要帧同步的玩法看 [MOBA](MOBA-INTEGRATION.md)。

### 2. 状态归属

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 永久金币 | **wallet 模块**（Player DAO 的 `Wallet`） | `roost module add wallet`；领奖在同一笔事务里调 `Wallet().Add` | 局内金币和永久金币是两个经济域，只在领奖事务里跨过去。“领过没有”是长期事实，记在 Room；wallet 的去重窗口只防短期重发 |
| 建档做过没有 | **enter 模块**（Player DAO 的 `Enter`） | `roost module add enter`；建档经 `EnterInit`，领奖查 `Enter().Built()` | 只装 enter，不装 login / portal；Robot 用夹具鉴权 |
| 席位、代际与连接、在线、房主 | **room 模块**（`Room` 实体的 `Seats` / `EpochSeed` / `Online`） | `roost module add room`；入座 `RoomJoin`，换连接 `RoomReconnect`，断线 `RoomDisconnect`（断线订阅自动调） | 在线状态不落库，重启后全员断线，成员 `RoomReconnect` 后才上线；连接标识必须来自服务端 Session |
| 一个房间的塔防事实：名单、冻结的配置、地格与塔、路径、怪物、基地、共享金币、阶段与期限，以及每席的准备、领奖和命令账本 | `RoomDao` 末尾的塔防字段 `TowerState` / `TowerWakeTimer`（手写） | 在 room 模块的 `db/def/room.go` 里追加；和 Player 在同一原服，领奖用多实体 Sender | 状态整段存成一个业务 JSON，每席账本至多 128 条 |
| 名单准入 | Room 实体上的 `event.RoomJoining` 监听（手写，借鉴 matchroom） | `//roost:listen` 写在 `game/entities/room/tower.go` | 塔防房只放名单里的人，普通房放行 |
| 准备期限、战斗每一步的期限 | Room 的实体定时器（手写类型 `TimerTowerPhase`） | `roost add timer --entity Room`；节点存在 DAO 里，驱动到期投递 Tick | 离线时到期的节点只在加载后触发一次，框架不追帧；本例每次触发只算一步 |
| 配置（准备时长、步长、波数、怪物血量、基地血量、建造费用） | configdata Store / Snapshot | 注册对象定义 → Load 时校验 → 成局时捕获一份快照，按值传给 Sender | 字段范围由业务 `Validate` 定义；校验失败不发布 |
| 路径 | 纯函数 | 业务自己写确定性 BFS，和扣费、建塔在同一事务里 | 多路导航、动态改道属于业务 |
| 客户端看到的房间 | 业务视图 `View` | 已鉴权入口在 Nest 锁内读取，只返回允许的字段 | 原始 DAO State 含各席账本，不加 Sync 标记 |
| 登录与账号、成局 | account / Player 静态 sid、匹配服务 | 复用正式的生命周期和登录鉴权 | 夹具直接用合成的已鉴权身份和固定名单。“一名玩家同时只在一个房间”这类唯一性由业务处理，框架提供参考 [service/match](../../service/match) |

一条命令的处理流程：

```mermaid
flowchart LR
    A[已鉴权请求 + 连接标识] --> B[生成 Sender]
    B --> C[Nest 锁 Room]
    C --> C2[room 核对席位代际与连接]
    C2 --> D[局部副本上校验命令、扣共享金币、重算路径]
    D --> E[写回 DAO、替换房间定时器]
    E --> F[WAL 提交（async）]
    F --> G[回复命令回执]
    F --> H[提交后报告新期限给驱动]
    H --> I[到期投递 Tick：开波或战斗一步]
```

业务写的 handler 不写 durability，用缺省的 `async`。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔，缺省是 10ms。回复时也不保证 Mongo 已经投影，见 [DataEngine](guide/03-dataengine.md)。

### 3. 生成工程并调用

#### 3.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_TOWER_DEFENSE_KEEP=1 bash scripts/test-tower-defense-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成的工程在其中的 `project/` 下。脚本做的事就是一个新工程的接入步骤：

1. 建工程：`roost project new tower-defense-practice -module example.com/tower-defense-practice -template game`。
2. 装模块：`roost module add room wallet enter`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) 的 `add` 来装。Player、Room 的主 DAO 和玩家 TCP 接入由安装计划代办。然后运行 `roost add timer --entity Room`。
3. 在 room 模块的 `db/def/room.go` 里，给 `RoomDao` 末尾加两个字段：``TowerState string `store:"tower_state" dao:"nosync"` `` 和 ``TowerWakeTimer int64 `store:"tower_wake_timer" dao:"nosync"` ``。
4. 放入业务文件：业务包 `game/modules/towerdefense/`，定时回调 `game/entities/room/timer_handlers.go`（覆盖 `add timer` 生成的示例），名单监听 `game/entities/room/tower.go`，以及 handler `game/handler/tower_defense.go`。
5. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> tower-defense`。它会安装业务 PB、已鉴权 TCP → Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
6. 运行 `roost generate`，生成组件、访问器和 Sender。不要手改生成文件。加字段时 generate 会打印 DAO 持久键变化的 WARN。加字段不需要迁移，老文档会读成零值，见第 7 节。

业务只改第 3、4 步这几处。Room 的实体注解已经是 `EntityCategoryWorld`，这是 room 模块写好的。领奖时 Room 和 Player 一起锁，锁序是固定的，不用再改。Player 也不用再加金币和建档字段，wallet 和 enter 的状态由安装器追加。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装配好 Room 的定时器驱动：绑定 Nest，Nest 可用后启动投递循环，停机时先停驱动。业务时间用驱动缺省的 `fctx.Now`。`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线业务都不用手写。

夹具的测试不起整个 App，所以在用例里手动调 `TimerDriver.SetClock`、`Bind`、`Start`，顺序和 Mod 相同。

#### 3.2 阅读顺序

进入 `project/` 后按下面的顺序读。括号里是仓库内对应的源文件。

| 顺序 | 文件 | 读它回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/towerdefense/rules.go`（[rules.go.txt](../../scripts/testdata/tower-defense/rules.go.txt)） | 配置怎样经校验发布？一个房间怎样固定一代配置？ |
| 2 | `game/modules/towerdefense/state.go`（[state.go.txt](../../scripts/testdata/tower-defense/state.go.txt)） | 房间状态存了什么，视图裁掉了什么？BFS 怎样保证入口到基地始终可达？加载时校验哪些不变量？ |
| 3 | `game/modules/towerdefense/match.go`（[match.go.txt](../../scripts/testdata/tower-defense/match.go.txt)） | 命令的序号和波次怎样核对？断线的席位为什么只能重放？准备屏障、开波和一步战斗怎样确定性推进？ |
| 4 | `game/handler/tower_defense.go`（[handlers.go.txt](../../scripts/testdata/tower-defense/handlers.go.txt)） | 开房和名单为什么是一笔事务？命令怎样先过 room 的代际与连接围栏？共享金币、塔、路径、回执和定时器在哪个锁和提交边界里一起生效？领奖怎样经 wallet 和 Room 的 Claimed 原子提交？ |
| 5 | `game/entities/room/tower.go`（[room_roster.go.txt](../../scripts/testdata/tower-defense/room_roster.go.txt)） | 名单准入怎样挂在 room 的 `RoomJoining` 事件上？普通房为什么放行？ |
| 6 | `game/entities/room/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/tower-defense/timer_handlers.go.txt)） | 回调怎样核对节点身份和期限？为什么每次只算一步？ |
| 7 | room、wallet、enter 模块的 README（[room](../../modules/room/README.md)、[wallet](../../modules/wallet/README.md)、[enter](../../modules/enter/README.md)） | 模块管到哪、不管什么；`roost module verify` 跑哪些场景 |
| 8 | `game/handler/syncsender/` | 生成的 Sender 怎样把目标 ID 和业务参数交给 Nest。业务调用它，不手改 |
| 9 | [gameplay_test.go.txt](../../scripts/testdata/tower-defense/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/tower-defense/rules_test.go.txt) | 并发、拒绝、回滚、重连和胜负怎样实际验证 |
| 10 | [persistence/recovery_test.go](../../scripts/testdata/tower-defense/persistence/recovery_test.go) | 波次进行中被 SIGKILL 后怎样从未投影的 WAL 恢复？领奖后再重启会不会再发一次奖？ |

这套代码里有好几种身份，要分开理解：

| 身份 | 含义 |
| --- | --- |
| Player / Room 的 EntityID | 框架的完整 EntityID。本夹具的玩家号就是 Player 的 EntityID，room 的席位也以它为键 |
| 地格号 0～24 | 房间内的坐标 |
| 命令序号 | 每席一个单调递增的序号域 |
| Epoch | room 给这一席分配的代际。房间级的 `EpochSeed` 只增不减 |
| 连接标识 | 服务端 Session 的 `ConnectionID` |
| 定时器节点 ID | 房间内独立的一种身份 |

还有四个容易混的“版本”：配置内容 hash、业务 State 里的 `Schema`、DAO 的 `_schema` 和 core 版本，它们是四个不同的概念。

#### 3.3 用 Sender 调用

下面的文件放进保留的生成工程（例如 `internal/towerflow/flow.go`）就能直接编译。

- `client` 是当前服务的 Nest 客户端。
- `catalog` 是进程启动时 `towerdefense.OpenCatalog` 打开的配置。
- 调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装填，取本条消息冻结的业务时间 `fctx.NowMilli()`，Sender 签名里没有这个参数。详见[时间与定时器](guide/10-time.md)的“业务时间一律取自 ctx”一节。
- EntityID 都是完整 ID。

```go
package towerflow

import (
	"context"

	syncsender "example.com/tower-defense-practice/game/handler/syncsender"
	roomentity "example.com/tower-defense-practice/game/entities/room"
	roomlogic "example.com/tower-defense-practice/game/modules/room"
	tower "example.com/tower-defense-practice/game/modules/towerdefense"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// openRoom 由成局服务在名单确定后调用：配置由服务器捕获，名单与时间来自服务器，不来自客户端。
// roomUnique 是服务端分配、不复用的房号；开房与名单同一笔事务（TowerInit 里调 Room().Open），同号重试不重新开局，名单不同则拒绝。
// 玩家建档走 enter 模块（进入游戏时的 EnterInit），这里不再另建。
func openRoom(ctx context.Context, registry *app.Registry, client nest.Client, catalog *configdata.Store,
	roomUnique int64, players [tower.Seats]int64) (int64, error) {
	rules, err := tower.CaptureRules(catalog.Current()) // 一个房间只捕获一份快照
	if err != nil {
		return 0, err
	}
	roomID, err := roomlogic.EntityID(roomUnique)
	if err != nil {
		return 0, err
	}
	rooms, err := roomentity.LifecycleFromRegistry(registry) // 与 room.Open 相同：先经 lifecycle 取到或建出实体
	if err != nil {
		return 0, err
	}
	if _, _, err = rooms.GetOrCreate(ctx, roomUnique); err != nil {
		return 0, err
	}
	return roomID, syncsender.NewTowerDefenseSender(client).Sync_TowerInit(ctx, roomID, players, rules)
}

// buildAndReady 是已鉴权入口：玩家先经 room 的 RoomJoin（或换连接后的 RoomReconnect）入座，再读视图取本席的代际、
// 下一序号和当前波次，然后建塔、准备。playerID 与连接标识都来自服务端 Session；公网请求只带地格。
// 超时重试时原样重发同一条命令，不分配新序号。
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

// claim 在房间终态后由每名玩家各自调用；奖励由服务器按团队终态推导，重试只返回同一金额。
func claim(ctx context.Context, client nest.Client, playerID, roomID int64) (int64, error) {
	return syncsender.NewTowerDefenseSender(client).MultiSync_TowerClaim(ctx, playerID, roomID)
}
```

`roomUnique` 要用 id-gen 发的新号，再经生成的 lifecycle `GetOrCreate` 取到或建出实体，和 `room.Open` 的做法相同。直接 `Create` 不读存储，所以不能用它复用删过档或存了还没加载的 ID。删档后这个 ID 不能再用，框架只在 `GetOrCreate` 上守这条规则，见 [DataEngine](guide/03-dataengine.md) 的“冷加载与 schema”一节。

每次调用返回的错误都要按业务逐个处理，示例只演示调用方式。

命令字段：

| Kind | A | B |
| --- | --- | --- |
| `build` | 地格 | 必须为 0 |
| `upgrade` | 地格 | 期望的当前塔等级 |
| `sell` | 地格 | 期望的当前塔等级 |
| `ready` | 0 | 0 |

客户端不提供费用、伤害、怪物坐标、基地血量、时间、胜负和奖励。

#### 3.4 测试场景

测试名的前缀都是 `TestTowerDefense`。

| 场景 | 业务选择 | 对应的框架契约 |
| --- | --- | --- |
| `RouteAlwaysConnectsEntranceAndBase` | 任一格单独建塔都有绕路；入口两侧都被堵时无路 | 纯业务 BFS，邻接顺序固定，同一棋盘得出同一路径 |
| `BattleDeterminismAndOneStepOfflineCatchup` | 同一状态的两份副本逐步推进，结果相同，参考布防获胜；期限过去一小时后，只开波或只算一步 | 推进是确定性纯函数。“每次触发只算一步”是业务选择，不在 Nest 里。框架在加载后补触发的行为见第二部分 |
| `StrictBoundsAndFrozenConfiguration` | 尾随数据、超大状态、非法路径、外人拥有的塔都被拒；某席账本直接填满 128 条后，新命令被拒，旧回执仍可重放 | 加载时严格解码并校验不变量。状态被改坏时拒绝加载，不带病运行 |
| `CatalogReloadOnlyAffectsNewRooms` | 合法热更发布新一代，已开房间的规则不变；非法热更被拒 | configdata 校验失败不替换当前快照；已捕获的值不会被新发布改写 |
| `ConcurrentCellReservationAndRetry` | 四人并发在同一格建塔 | 单实体 Nest 串行加业务序号：只有一人成功，共享金币只扣一次；重发同一命令返回原回执，不再扣费 |
| `BlockingRouteAndForeignSaleRollback` | 堵死入口、在入口建塔、卖别人的塔、按旧等级升级，都被拒；升级后出售退一半，重发出售不重复退款 | 业务拒绝不写任何状态，DAO 和定时器 ID 都不变；扣费、建塔、路径在同一事务里 |
| `ReadyDisconnectAndOldConnection` | 已准备的席位不能改塔。room 的 `RoomDisconnect` 把席位标成断线（返回 changed=true），之后它不能下新命令，视图里 `Connected=false`。`RoomReconnect(旧代际, 新连接)` 拿到新代际后，旧代际迟到的断线返回 changed=false，不报错，新连接仍在线；旧代际的命令被拒。新连接按新代际能查旧回执，旧连接拿着新代际查不到（`room_stale_epoch`）。期限到达后迟到的准备被拒，没有全员准备也按期开波 | 席位代际和连接归 room 模块，塔防命令先过 room 的代际与连接围栏。准入以期限为界，期限之后的输入要等定时器提交后再说 |
| `UndoRestoresSharedGoldRouteAndTimer` | 建塔写入后 handler 失败 | undo 回滚后，塔、共享金币、路径和定时器节点一起恢复；重试同一命令成功 |
| `CooperativeVictoryAndAtomicRewards` | 四人建塔、全员准备，三波九只怪全部击杀，基地满血；领奖写入后失败回滚；四人各并发领奖四次 | 驱动 `DeliverDue` 按期推进。多实体领奖事务里，wallet 的 `Wallet.Coins` 和 Room 的 Claimed 一起提交或一起回滚，每人只得一份（70） |
| `DefeatNoRewardAndViewCopy` | 不建塔，六只怪逃逸，基地归零失败；失败时领奖为 0；局外人查看被拒，经 room 的 `RoomJoin` 入座被名单监听拒绝（`room_not_member`，先于满员检查）；改视图里的路径不影响权威状态 | 终态由服务器判定；名单准入挂在 room 的拦截事件上；视图是副本，不引用权威切片 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令。每条新 TCP 连接先带当前代际接管席位（经 Play 转到 room 的 `RoomReconnect`）。覆盖业务闭环、结算重试、拒绝路径，以及 TCP 重连并接管之后旧代际的原样重放被拒；客户端改用 `TowerReceipt` 按新代际查旧回执 | 网络接入、连接标识（`room.ConnectionKey`）、正式的 Sender / Nest 和 DAO 走的是同一条链路；鉴权和提交器是替身，见 [Robot](ROBOT.md) |

表里的数值都是样例，不是框架规则。这些场景实际证明到哪一步，见第 11 节。

### 4. 按值捕获配置

`OpenCatalog` 用 `configdata.MustRegisterObject` 登记 `tower_rules`（文件 `tower.json`）。`Validate` 失败时整次加载或重载被拒，旧快照继续服务，见[配置与数据表](guide/07-config.md)的“发布是整体的”一节。

成局入口拿 `catalog.Current()` 调 `CaptureRules`，得到一个 `Rules` 值，交给 `Sync_TowerInit`。整份 `Rules` 写进房间状态。之后的建造费用、波数、怪物血量和步长都用开局时那一代，热更只影响新房间。

公网请求**不携带** Rules。

### 5. 命令身份、共享金币与阻路校验

#### 身份围栏

命令入口是 `Sync_TowerCommand(room, player, connection, command)`，`now` 由分发包装填。handler 先过身份围栏 `towerMember`，它分两支：

| 请求 | 核对方式 | 要求在线 |
| --- | --- | --- |
| 新命令 | room 的 `Room().Authorize(player, Epoch, connection)`：代际是这一席当前的，`connection` 是这一席认下的那条连接，这条连接现在在线 | 是 |
| 已有回执的重放（`Seq` 落在本席已有回执之内）、`TowerReceipt` 查回执 | 塔防自己核对：`Room().Member(player, Epoch)` 的代际，加上席位认下的连接 | 否 |

重放这一支不要求在线，是因为重启后全员断线时，原连接、原代际的重试仍要能拿到原回执。`Authorize` 要求在线，所以这一支不用它。

旧代际、旧连接、新命令时已断线，一律返回 `room_stale_epoch`。旧连接的输入不会落到新会话上。

#### 序号与重放

每席的命令序号从 1 开始单调递增。

- 序号相同、各字段也相同的命令是重放，返回原回执，不再扣费、不再建塔。断线的席位也可以重放。
- 换了内容或跳了序号的命令被拒。
- 新命令的 Round 还要和当前波次相符。

收到结果未知时，按原序号重发同一条命令，或者用 `Sync_TowerReceipt` 查回执。不要为了“再试一次”分配新序号，否则会再建一座塔。

#### 建造、升级、出售

这三种命令都在房间状态的局部副本上计算：校验地格、所有者、期望等级和共享金币。建塔后重算 BFS，入口到基地不可达就整体拒绝。只有成功时才写回 DAO、替换定时器、追加回执。

不能先扣款再异步算路线。战斗阶段禁止建造和出售，所以怪物行进途中路线不会变。

#### 命令账本

每席账本至多 128 条。满了就拒绝新命令，不淘汰旧回执。淘汰会让旧请求被当成新请求，重复扣费。后台的波次推进和领奖不受账本影响。

### 6. 波次推进与持久房间定时器

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant R as Room DAO（room 席位 + 塔防字段）
    participant T as 实体定时器
    C->>N: Room ID + Player ID + 连接标识 + 命令
    N->>R: room 核对席位代际与连接；校验序号 / 在线 / 波次 / 期限，局部计算
    N->>R: 写回状态与回执
    N->>T: 删除旧节点，登记新期限（准备期限或下一步）
    N->>N: WAL 提交（async）
    N-->>C: 回执
    T->>N: 到期投递 Tick（当前节点 ID / 期限）
    N->>R: 开波或战斗一步，登记下一期限
```

#### 开波与战斗规则

全员准备时立即开波。有人没准备或掉线，就在准备期限到达时用现有防御开波。

战斗中的每一步：

1. 塔按地格升序攻击射程内最靠近基地的怪物。位置相同时按怪物序号。伤害是 `2 × 等级`。
2. 之后存活的怪物前进一格。走到基地的怪物让基地掉 2 点血。

一波打完发 6 点局内补给，回到准备阶段。基地归零即失败。打完全部波次、基地还活着即胜利。

波次推进不看在线。全员断线时，包括重启后成员还没 `RoomReconnect` 的时候，已有防御照样按期限打。

#### 替换定时器

每次状态推进都替换房间定时器。`saveTower` 先 `RemoveTimer` 旧节点，再 `NewTimerAt` 登记新期限，把节点 ID 记进 `TowerWakeTimer`。

回调核对节点 ID 和 `TowerWakeTimer` 是否一致，以及 `Param1` 是否等于原期限。这样旧的计时事件不会推进新阶段。

#### 离线到期

**框架不追帧**：实体不在内存期间到期的节点，加载后只触发一次，见[时间与定时器](guide/10-time.md)的“按实体的持久定时器”一节。

本例据此每次触发只开波或只算一步，下一期限从实际触发时间起算。停机一小时，不会在一次加载里补算一小时的伤害。

- 需要准点推进的玩法，让实体常驻内存，由驱动按期投递 Nest 消息。
- 需要按墙钟补算离线损失的业务，自己在回调里做有界补算。`Fire` 带着原定期限、触发时刻和 `Overdue` 标志。不要循环补跑丢失的所有 tick。

驱动不唤醒不在内存的实体，离线的房间直到下次加载才推进。

#### 回调能做什么

回调只经组件 API 操作本房间的期限，不另建调度器，也不直接改节点 map。需要 Player 一起变化的事交给多实体 handler，见 [SLG 手册](SLG-INTEGRATION.md)第 6 节“在定时器回调里改状态”。

回调在 Nest 锁和事务内执行。校验失败时 panic，Nest 回滚这次 Tick。驱动收不到新期限的报告，会重投。`entitytimer.redelivered_total` 持续增长，说明 Tick 在报错或回滚。

### 7. 重连、视图、领奖与存储格式

#### 重连

重连全部归 room 模块：

- 入座用 `RoomJoin`。
- 换连接后带上次确认的代际调 `RoomReconnect`，它用 CAS 分配新代际。
- 连接关闭时，断线订阅自动调 `RoomDisconnect`。这要求登记 manager `NewRoomPresence`，见 [room README](../../modules/room/README.md)。

旧代际迟到的断线不影响新连接，旧代际的命令被拒。

在线状态不落库。进程重启后全员断线，成员 `RoomReconnect` 后才重新在线。冷加载后 room 的席位和代际都还在，同一连接、同一代际的命令重放仍得原回执。

新连接用 `Sync_TowerReceipt(room, player, connection, epoch, seq)` 查旧序号的回执，Epoch 填当前值。不能把旧命令换个新序号重做。

#### 视图

`View` 只返回地图、塔、路径副本、怪物、各席的公开状态，以及本席的 Epoch 和下一序号。它不含各席账本，也不含整份配置，只带配置 hash。

不要给 `State` 加 Sync 标记，也不要直接下发整个实体。需要推送时，按[处理玩家协议](PLAYER-ACCESS.md)里“玩家看自己的状态（self_sync）”一节写业务视图。

#### 领奖

`MultiSync_TowerClaim(player, room)` 同时锁 Player 和 Room，回查权威终态和 enter 的建档。胜利每人 70，失败为 0。

wallet 的 `Add` 不留回执，“只发一次”由 `Claimed` 保证，这是 wallet README 里的写法。`Add` 和 Room 上这一席的 `Claimed` 一起提交，所以并发重试和冷加载后的重试都只得一份。

这是同一原服内的多实体原子提交。Player 在别的 sid 时，走 Remote / Saga 的原服协作，见 [Saga](guide/06-saga.md)。

#### 存储格式

存储格式分两层：

- **DAO 持久键**：`tower_state`、`tower_wake_timer`，以及模块的 `wallet`、`enter` 和 room 的数字键。这些 `store` 键就是 Mongo 里的键。以后改 Go 字段名时要保留原来的 `store` 键。要改 `store` 键或删字段，先做离线迁移，见[业务 schema 变更](SCHEMA-MIGRATION.md)的“运行时怎样对待 schema”一节。
- **业务 JSON**：`TowerState` 里的 `Schema=1` 是业务格式版本。加载时拒绝未知字段、尾随数据、超过 256 KiB 的状态，以及和 BFS 结果不一致的路径。改业务格式同样要离线迁移，并配套改代码。

### 8. 常见接入问题

- 锁目标没被识别。没写 `target` / `targets` 时，Nest 生成器把类型名含 `Entity` 的参数推断为锁目标，所以本夹具的锁接口叫 `ITowerRoomEntity` / `ITowerPlayerEntity`。名字不含 `Entity` 又没写 `target(s)` 时，`roost generate` 报 `//roost:nest found no entity parameter` 并点名 handler，见 [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。
- 多实体的锁序。领奖同时锁 Player 和 Room。实体分类的取值就是锁序等级，定义在 `framework/entity/category_order.go`。Room 是多名玩家争用的场景对象，room 模块把它放在 `EntityCategoryWorld`，总比 Player 先取锁，锁序固定。
- 改了 room 模块的文件。塔防在 `db/def/room.go` 里追加字段，在 Room 实体上加监听和定时器。room 自带的 34 条场景（`roost module verify room`）照样要跑，名单监听对普通房放行就是为了不改变它们的语义。不要改 `game/components/room/room.go` 里代际与连接的 CAS 检查，见 room README。
- 连接标识的来源。命令、视图、回执都带连接标识，必须由接入层从服务端 Session 取（`room.ConnectionKey`）。不能从客户端 PB 里取，也不能用玩家号或账号的 SessionID 代替。
- handler 里发同步 Nest 请求。handler 内的同步请求会被框架拒绝（`ErrSyncInHandler`）。已知的参与者要一次传给多实体 Sender。
- 期限之后的命令。期限已到但 Tick 还没提交时，新命令被拒。等定时器提交后读新视图再发，不要靠重复请求越过期限。

### 9. 练习

试着加“投票拆塔”或“Boss 波次掉落局外材料”。

先写清楚这几件事：状态的拥有者、幂等身份（用哪个序号域）、事务参与者、配置代际和恢复语义。然后再选 Nest、定时器还是 Saga。不要另造一套和框架平行的持久或并发状态机。

## 第二部分：验收

### 10. 运行验收脚本

```bash
bash scripts/test-tower-defense-generated.sh
```

脚本依次做这些事：

1. 按 3.1 的步骤生成工程。在 `generate` 之前，先用 `replace` 把 core 依赖指回当前检出。
2. 带 `-race` 跑 3.4 列出的 11 条顶层场景：4 条规则、6 条 Nest、1 条业务 Robot。11 条都必须实际通过，出现 skip 也算失败。
3. 对生成工程执行 build、vet、`roost id check` 和 `roost generate --check`。
4. 经 `genre-common/modules.sh verify` 跑 `roost module verify --json`，照跑 room、wallet、enter 三个模块自带的场景。每个模块的通过数必须等于当前检出 `modules/<名>/module.yaml` 里的 `verify.pass`，并且没有 skip。结果写在输出目录的 `module-verify.json`。
5. 把真实依赖用例复制进工程，只编译（`go vet`），不运行。

成功后脚本删除临时工程。失败，或设置了 `ROOST_TOWER_DEFENSE_KEEP=1` 时，工程会保留下来。

`scripts/pretag.sh` 每次发版都会跑缺省模式，根包的 `TestGeneratedScriptsAreInPretag` 检查它没有被漏掉。因为第 5 步会编译真实依赖用例，生成器签名一变，发版前就会暴露。

真实依赖模式（第 12 节）没有挂在 `dataengine-env.sh test` 里。改了 `game` 模板、`add dao` / `add entity` / `add timer`、多实体 Sender 或 Nest 生成时，手动跑一次。

#### 业务 Robot 用例

`TestTowerDefenseRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装，也就是 3.1 里接入 Robot 的那一步。安装时还会生成 `cmd/robot` 和 `loadtest/README.md`。

这条用例走真实 TCP / PB → 正式 Sender / Nest → DAO 的业务闭环，断言结算重试、TCP 重连和拒绝路径。它的鉴权和持久化都是替身，不能代替上线验收。各玩法的 Robot 网络验收边界见 [Robot](ROBOT.md)。

### 11. 缺省模式覆盖的范围

缺省模式检查的是这些：

- room、wallet、enter 模块装进玩法工程后，能和手写的塔防代码共存，模块自带的场景照样通过。
- 公共 CLI 生成的 Player / Room DAO、Room 实体定时器、多实体 Sender 与 Nest，在 10 个业务组合下的事务、undo 回滚、锁顺序、业务幂等和期限核对。
- 配置原子发布，成局时按值冻结。
- 视图只返回允许的字段，并校验归属。

Nest 用例里的波次推进由用例调驱动的 `DeliverDue` 投递，实体一直在内存里。

缺省模式没有覆盖的部分：

- 提交器是替身，没有文件 WAL fsync，也没有 Mongo。
- 没有走加载后补触发和驱动投递循环的计时。这部分在第 12 节的真实依赖模式里跑。
- 只有单进程，没有 Redis / NATS。
- 鉴权用合成身份。断线由用例直接调 `RoomDisconnect`，没有登记断线订阅 manager，也没有真实的连接关闭事件。
- 账本上限在纯状态测试里直接填满，没有经 Nest 真正跑满 128 条命令。

夹具里的数值都是样例。

### 12. 用真实 WAL 和 Mongo 跑崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备一套独立的 Mongo 副本集，并把地址设到 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享业务库。在共享的隔离环境里，遵守那份说明里的持锁和命名规则。然后运行：

```bash
ROOST_TOWER_DEFENSE_REAL=1 bash scripts/test-tower-defense-generated.sh
```

脚本在第 10 节的步骤之后追加 `TestTowerDefenseRealCrashRecovery`。这条用例已登记在根包的 `integration_coverage_test.go`。它每次使用唯一的 DAO 库名和 WAL 目录，分四步：

1. 子进程经文件 WAL 提交一局的前半段。业务命令用缺省的 async。四名玩家建档（enter），开房并写名单，四人经 room 入座，各建一座塔并准备，第四人准备时立即开第一波。接着把业务时间推到第一步的期限，用 `DeliverDue` 投递一次，打完第一波的第一步。
   这时后台投影是关的。用例断言 WAL 里有 23 条已确认、未投影的记录：5 个实体新建、4 次建档、1 次开房、4 次入座、8 条命令和 1 次 Tick。Nest 之外用 `Create` 新建持久实体时，每个实体各补一条 strict 隔离事务。用例还断言房间处于战斗阶段第 1 步，并且有待执行的定时器。然后父进程 SIGKILL 这个子进程。崩溃点在**波次进行中**：三只怪物各前进了一格，部分掉了血。
2. 父进程用同一份 WAL 和 Mongo 冷加载，业务时间比崩溃时晚一小时。整份房间状态和定时器 ID 都与崩溃前逐字节一致，包括塔、路径、每只怪物的血量与位置、基地、共享金币、各席回执和期限。room 的席位和代际都在，在线状态为空：在线状态不落库，所以全员处于断线。四人的 8 条命令用原连接标识、原代际原样重放，回执不变。
3. 用例断言冷加载已经把存量期限报告给驱动索引（`DueOf`），然后启动驱动自己的投递循环 `Driver.Start`。这和进程装配用的是同一个入口，用例不再调 `DeliverDue`。循环对加载后的过期期限补触发一次，只算第 2 步，下一个期限从实际触发时间起算，投递计数恰好为 1。之后用例把业务时间逐个推到期限本身，循环按时投递，每个期限计数加 1。三波打完获胜，击杀 9，逃逸 0，全程没有重投。
4. 停掉驱动后，四人各领奖三次，每人的 wallet 余额是 70。正常关闭后再起第三个进程冷加载，核对房间状态和四人金币与关闭前一致，再重放所有命令并重试领奖，结果不变。

成功后用例删除本次的库。失败时保留生成工程、WAL 和库名，方便诊断，查完要手动删除。

想确认补触发确实由投递循环完成，可以在真实依赖模式下把第 3 步的 `Start` 换掉再跑一次。用例会在等补触发的有界等待处失败，报 `bounded wait expired`，脚本退出码为 1。

这个模式检查的是：

- 已回复的提交在进程被 SIGKILL 后能从未投影的 WAL 恢复。业务命令是 async，写进 WAL 文件就回复。
- 进行中的波次完整恢复，包括怪物血量和位置、路径、定时器节点。
- 冷加载后，驱动投递循环自动补触发一次，不追帧，之后按时投递每个期限。
- 跨进程重试不会重复扣费或重复发奖。

它没有覆盖：

- 提交在途、结果未知时的崩溃，磁盘断电，WAL 损坏或丢盘。
- 循环在系统时钟下的长时间计时。用例冻结了业务时钟，循环最多等 `MaxWait` 就重读一次。
- 准入失败后的重试和 Redeliver。这两项由 entitytimer 包自己的测试覆盖。
- 多进程、跨机、Redis / NATS。
- 四个逻辑玩家不等于四台客户端，没有测容量和长时间稳定性。

### 13. 区分框架缺陷与业务缺口

地图、塔、怪物、经济和波次本来就没有默认实现，缺了它们不算框架缺陷。但如果合法调用接口时出现丢期限、重复扣费或发奖、状态越权，或者生成物编译失败，就是公共实现的问题，要在框架或生成器里修。

这套夹具没有实现、也没有验收下面这些功能。它们不在夹具范围内，缺了不算框架缺陷：

- 正式客户端和公网鉴权
- 匹配和中途补位
- 会话票签发服务
- 防止恶意消耗共享资金
- 投票拆塔
- 完整的 Skill Host 和状态效果
- 多路导航和动态改道
- Boss 内容
- 战斗广播
- 自动派奖
- 房间归档
- 跨 sid 奖励和权威 HA

本机功能、跨机故障和长时间稳定性要分开下结论。没有实际跑过的项，按未验收对待。

## 限制

### 持久化与存储

- 默认 `async` 提交时，整机掉电或内核崩溃可能丢掉最后一个组提交间隔（缺省 10ms）内已回复的修改。回复时 Mongo 也不一定已投影。
- 改了 DAO 的 `store` 键或删了字段，库里的旧键不再加载，下一次整文档写回时就丢失，`roost generate` 和加载时只打 WARN。要改先做离线迁移。
- 只改 DAO 的 `_schema` 不会迁移 `TowerState` 里的业务 JSON。改业务格式要自己离线迁移并配套代码。
- 塔防夹具的存储是教学规模：每席命令账本最多 128 条，满了新命令被拒；单个状态最多 256 KiB，每次整体提交、加载时整段校验。正式服要自己设计账本的归档或分片，状态规模更大的玩法要自己评估存储方式。
- 崩溃恢复用例只覆盖已回复的提交。提交在途时的崩溃、断电、WAL 损坏或丢盘没有覆盖，这类场景要另行演练。

### 定时器与在线状态

- 实体不在内存期间到期的定时器，加载后只触发一次，框架不追帧。驱动不唤醒不在内存的实体。需要准点推进就让房间常驻内存，需要补算离线损失就在回调里自己做有界补算。
- room 的在线状态不落库，进程重启后全员断线。成员要 `RoomReconnect` 才重新在线，波次在此期间照样推进。

### 领奖与唯一性

- wallet 的去重窗口只防短期重发。“领过没有”这类长期事实要记在业务实体上，本例记在 Room 的 `Claimed`。
- 领奖只是同一原服内的多实体原子提交，不能给跨 sid 的多人做原子奖励。Player 在别的 sid 时要走 Remote / Saga，本地 MultiSync 不会升级成分布式事务。Saga 原生步骤的单进程容量有限，见 [Saga](guide/06-saga.md) 指南。
- “一名玩家同时只在一个房间”这类唯一性框架不管，要由业务处理，可以参考 `service/match`。

### 夹具与验收范围

- 夹具在测试里直接建实体，没有演示 id-gen、lifecycle 和匹配的接线。直接 `Create` 不读存储，拦不住删过档或存了没加载的 ID，正式开房要用 id-gen 的新号并走 `GetOrCreate`。
- 缺省模式的提交器是替身，没有 WAL fsync、Mongo、Redis / NATS，也不走驱动投递循环的计时。要看持久化和补触发，用 `ROOST_TOWER_DEFENSE_REAL=1` 跑第 12 节。
- 夹具没有联调公网 TCP 协议和客户端引擎。Robot 场景走 loopback TCP，鉴权和持久化是替身，过了也不能代替上线验收；上线前要用真实登录和存储另做验收。
- 夹具的 500ms 步长只是样例，不是延迟或吞吐承诺。正式数值要自己压测确定。
- 四个逻辑玩家不等于四台客户端，容量、跨机和长时间稳定性都没有测过，上线前要单独压测和演练。
- 第 13 节列出的功能（匹配、会话票签发、公网鉴权、自动派奖、房间归档、跨 sid 奖励、权威 HA 等）这套夹具既没有实现也没有验收，接入时要自己设计并验收。
