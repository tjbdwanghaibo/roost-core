# 回合 PvP、合作 Roguelike 与异步社交经营

这里有三条可运行的玩法样例：双人回合 PvP、双人合作 Roguelike、好友互访的社交经营。它们演示怎样在 `game` 模板上先装业务模块，再只手写模块没覆盖的部分。想做同类玩法、想看房间命令和两 Player 事务怎么写，或者要跑这三条脚本时读这篇。它们是入门规则，不是成品游戏。业务夹具放在 `scripts/testdata/` 下，框架里没有对应的玩法包。完整应用参考 `demo/`。

## 生成并运行

在 roost-core 根目录执行。CLI 和 runtime 都用这个检出：

```bash
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/myduel bash scripts/test-turn-pvp-generated.sh
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/mycoop bash scripts/test-coop-roguelike-generated.sh
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/myfarm bash scripts/test-social-sim-generated.sh
```

每条脚本会打印一个临时目录，生成的工程在它的 `project/` 下。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_GENRE_KEEP=1` | 成功后也保留工程。不设时成功即删除，失败时保留工程和日志 |
| `ROOST_GENRE_MODULE` | 生成工程的 Go 模块名，导入路径自动跟着换 |
| `ROOST_GENRE_OUTPUT` | 指定输出目录，保留生成工程和完整日志 |

## 脚本的步骤

公共流程在 `scripts/testdata/genre-common/run.sh`，按顺序执行：

1. `project new -template game` 生成工程。
2. `roost module add <清单>` 装模块（经 `genre-common/modules.sh add`）。依赖由安装器连带装上。
3. 在模块的主 DAO 末尾追加玩法字段。
4. 拷入玩法夹具。
5. `roost generate`。
6. 跑玩法场景。社交经营要求 9 条通过，回合 PvP 和合作 Roguelike 各 10 条，出现 SKIP 就失败。
7. build、vet、`id check`、`generate --check`。
8. `roost module verify`（经 `genre-common/modules.sh verify`）。每个已装模块的通过数必须等于本检出 `modules/<名>/module.yaml` 里的 `verify.pass`，且 0 skip。结果写进 `module-verify.json`。

模块清单写在各玩法脚本的 `genre_modules` 数组里：

| 玩法 | `genre_modules` | 连带装上 | `module verify` 通过数 |
| --- | --- | --- | --- |
| `turn-pvp` | `turn wallet` | room | room 34、turn 25、wallet 17 |
| `coop-roguelike` | `room wallet` | — | room 34、wallet 17 |
| `social-sim` | `friends wallet` | — | friends 18、wallet 17 |

Player 的主 DAO 和玩家 TCP 接入由模块的 `plan` 代办。脚本不再 `add entity GameRoom`、`add dao` 或 `add timer`。回合期限用 turn 的 `TurnDeadline`，金币用 wallet 的 `PlayerDao.Wallet`。

## 模块提供的和手写的

| 玩法 | 装的模块 | 手写的夹具 |
| --- | --- | --- |
| 回合 PvP | room：两人席位、代际、连接与在线。turn：轮到谁、每人连续命令号与最后一条重放、回合期限与超时推进。wallet：命中奖励 | `RoomDao.PvpState`：生命、胜负、带内容的攻击回执。turn 只为“无载荷的结束回合”判重。名单准入：监听 `event.RoomJoining`，借鉴 matchroom 的固定名单。对 turn 组件的两处扩展（turn README 里“超时要做别的事改 OnDeadline”）：超时扣行动方 1 点生命，分出胜负即结束 |
| 合作 Roguelike | room：同上。wallet：通关金币 | `RoomDao.CoopState`：同时投票、路线种子、三关推进、领奖事实 `Claimed`。去重借鉴 turn 的“每人连续命令号 + 最后一条可重放”，因为 turn README 写明它不适合所有人同时提交的回合。另有名单准入、只读成员视图 PB 和整局 Robot |
| 社交经营 | friends：访客必须是主人的好友。wallet：收获金币 | 主人的 `PlayerDao.SocialFarm`：种植、成熟时刻、帮助缩短一次、收获。借鉴 friends 的两 Player 事务，不需要房间 |

## 生成工程里的文件

| 文件 | 内容 |
| --- | --- |
| `game/modules/scenariorules/rules.go` | 纯玩法状态机。包名避开 rules 模块 |
| `game/handler/scenario.go` | 玩法 handler。房间玩法是 `[Room, Player]` 多实体命令，参数是手写的窄接口，嵌 `view.RoomHolder`，回合 PvP 再嵌 `view.TurnHolder`。经营是主人一人（种植、收获）或 `[主人, 访客]`（帮助） |
| `game/entities/room/scenario.go` | 房间玩法的名单准入监听。玩法状态为空的普通房放行，room、turn 自带的场景不受影响 |
| `game/components/turn/pvp.go` | 回合 PvP 对 turn 组件的扩展。`run.sh` 在同包 `turn.go` 的 `OnDeadline` 和 `advance` 里各插一行调用它 |
| `db/def/room.go`、`db/def/player.go` | 模块的主 DAO，末尾追加玩法字段 `PvpState`、`CoopState` 或 `SocialFarm`。都是严格 JSON，`nosync` |
| `game/handler/scenario_test.go` | 公共 4 条场景和夹具外壳 |
| `game/handler/scenario_room_test.go` | 房间玩法共用的入座、接管、重连 |
| `game/handler/scenario_genre_test.go` | 各玩法的夹具差异 |
| `game/handler/genre_test.go` | 玩法专属场景 |
| `protocol/def/scenario.go`、`loadtest/protocol/registry_gen.go` | 业务 PB 和自动生成的公共 Robot 编解码注册。请求带 `Epoch`，reconnect 的应答带新 `Epoch` |
| `game/modules/scenarionet/dispatch.go`、`command.go` | 已鉴权 TCP 请求到生成 Sender 的边界，见下面“接入层”一节 |
| `loadtest/scenario.go`、`cmd/robot/main.go` | 公共 Robot 的步骤、幂等重试、换连接接管和断言 |

## 共同契约

### 命令与事务

房间玩法的命令目标是 room 模块的 `Room`（World 锁档），玩家是 Player。命令由生成的 `MultiSync_ScenarioCommand(ctx, roomID, playerID, epoch, connection, cmd)` 声明两个实体。

所有状态修改都经 DAO setter。提交被拒时，玩法字段、模块状态（席位、回合、期限节点）和钱包一起回滚。

经营的种植和收获只锁主人，因为农场和钱包在同一个 Player 上。帮助锁 `[主人, 访客]`。

`nowUnixMilli` 由生成的分发包装取服务端业务时间，不接受客户端时间。

### 身份与席位

身份检查全部交给 room，写法照塔防的 `towerMember`：

- 新命令经 `Room().Authorize(playerID, epoch, connection)`，一次核对代际、连接和在线。回合 PvP 走 turn 的 `CheckEnd`，内部是同一个入口。
- 合作的最后一条回执重放不要求在线，只核对 `Member` 的代际和席位认下的那条连接。进程重启后全员断线，原连接、原代际的重试仍拿到原回执。新命令要先 `RoomReconnect` 换代际。
- 回合 PvP 的重放沿用 turn 的语义，也要求在线。
- 经营没有席位。访客资格在同一把锁内按主人的好友名单判断。

### 开房与入座

`ScenarioOpen` 是宿主入口。开房和写名单在同一笔事务里，名单来自已鉴权的成局结果。之后成员经 room 的 `RoomJoin` 入座，名单监听放行。回合 PvP 再由房主经 turn 的 `TurnStart` 开局。

客户端不能提交 `members`，也不能选择任意 `player` 实体。接入层从会话解析身份和连接标识。

经营的好友关系由 friends 的申请和同意建立。双边动作要求两人都在本进程在线。夹具以服务端身份调 Sender 建立好友关系。

### 接入层

请求的 `RoomID` 是命令目标的唯一号：房间玩法是房间号，经营是农场主人的玩家号。接入层把它换成 Entity ID，房间经 `room.EntityID` 换算。客户端不能把别的种类的 Entity ID 交给 Sender。

房间玩法的连接标识取自服务端 Session（`room.ConnectionKey`），不从 PB 里取。

### 回执与重试

每名成员只保留最后一条命令回执，里面有命令全部内容和结果，不含代际。

| 重试情况 | 结果 |
| --- | --- |
| 相同 Seq、相同内容 | 返回原结果，不重复支付 |
| 相同 Seq、内容不同 | 拒绝 |
| 跳序 | 拒绝 |
| 过旧的 Seq | 拒绝 |
| 旧 Revision | 拒绝 |

这是有界去重，不是永久回执账本。旧请求结果未知时，先查询当前权威状态，不要换新 Seq 盲目重试。

“领过没有”（合作的 `Claimed`）是玩法自己的长期事实。金币经 wallet 的 `Add` 发放，wallet 不留回执，只发一次由玩法事实保证。

## 各玩法规则与场景

| 玩法 | 规则 | 场景（玩法专属 + 公共 4 条 + TCP Robot） |
| --- | --- | --- |
| `turn-pvp` | 双人轮流攻击，每次命中 1 金币。每回合 30 秒。超时只消耗当前回合，扣当前行动方 1 点生命，交给对方，不追跑错过的回合。生命归零即终局 | 行动顺序、超时单拍、Room 定时器自动超时、终局拒绝行动、重连读权威回合；公共 4 条；TCP Robot 到终局 |
| `coop-roguelike` | 双人投票选路线，双方投齐才推进。分歧由固定种子决定。三阶段后各领 10 金币 | 队伍阶段屏障、奖励只到账一次、Room 与 Player 一起回滚、重连不重抽；公共 4 条；TCP 首动作 + 整局 Robot |
| `social-sim` | 主人种植，好友访客帮助一次缩短 10 秒，成熟后主人收获 5 金币。长时间离线也只收本次种植 | 访客权限、离线收获去重、帮助期限只缩短一次、收获回滚；公共 4 条；TCP Robot 到收获 |

公共 4 条在 `genre-common/gameplay_test.go.txt`：

1. 相同重试返回原结果，改内容冲突。
2. 提交被拒后整笔回滚，之后同一命令真正生效一次。
3. 过期版本被拒。
4. 非成员被拒。

被拒时的断言比较命令目标和两名成员的完整持久文档（BSON 解码后比较），不只比玩法 JSON 和金币。

### 场景断言

| 场景 | 断言 |
| --- | --- |
| 公共 `RetryAndConflict` / `StaleRevision` / `CommitRejectionRollsBack` | 被拒后 Room 和两名 Player 的完整持久文档不变，包括模块的席位、回合、期限节点和钱包。`CommitRejection` 另要求放开后同一命令真正生效一次：Revision=1，回执就是这条命令 |
| 公共 `Membership` | 存在但不在名单（room 的席位）或不是好友（经营的好友名单）的玩家，经正式 handler 发命令被拒，什么都不写 |
| 回合 PvP `StaleRevision` | 期望版本用 turn 的回合号：Revision = 已消耗回合数，回合号 = Revision+1。旧回合被 turn 拒绝 |
| 回合 PvP `TurnOrder` | 生命 2/2，两人钱包各 1（命中奖励） |
| 回合 PvP `TimeoutConsumesOneTurn` | 客户端不能上报超时，`timeout` 命令被拒。服务端投递一次 Room 定时器 Tick（turn 的 `TurnDeadline`）消费当前回合，行动方扣 1 点生命。再投一次不再消费 |
| 回合 PvP `TerminalCannotAttack` | 终局、胜者 0，Revision=5，turn 的期限为 0（turn 随对局一起结束） |
| 回合 PvP `ReconnectReadsAuthoritativeTurn` | 行动方断线（`RoomDisconnect`）后行动被拒。换连接 `RoomReconnect` 拿到新代际，旧代际的命令被拒。turn 的 `TurnView` 读到权威回合（轮到自己、回合 2），新代际行动成功 |
| 回合 PvP `TurnTimesOutByTheRoomTimer` | 经真实驱动循环，期限是 turn 的 `TurnDeadline`。行动会换掉期限节点，旧期限不再触发；终局后节点为 0 |
| 公共 PB（三类 Robot 的请求） | `RoomID` 是唯一号（房间号 / 农场主人玩家号），接入层换成 Entity ID。请求带 `Epoch`，reconnect 的应答带新 `Epoch` |
| 回合 PvP Robot（第 9 条） | 每条新 TCP 连接先接管席位（`reconnect` → `RoomReconnect`），每次命中 Reward=1。终局 Revision=5，两人钱包 3/2。局外人的接管和命令都被拒 |
| 合作 `RewardExactlyOnce` / `RewardRollsBackBothEntities` | 检查 wallet 余额，`Claimed` 仍在 Room 上 |
| 合作 `SeedSurvivesReload` | 本地解码状态预演一步与服务端一致。队友换连接 `RoomReconnect` 之后，新代际的投票也与预演一致，种子和阶段不变 |
| 合作 Robot（第 9、10 条） | 每条新连接先带席位当前代际接管（`loadtest.Coop` 有 `epochs` 参数，`cmd/robot` 有 `-epoch` / `-peer-epoch`）。领奖后换连接重新接管再重投 |
| 经营 `VisitorPermissions` | 访客是主人的好友（friends），局外人不是好友 |
| 经营 `OfflineHarvestOnce` / `HarvestRollback` | 检查 wallet 余额。收获的农场和钱包都在主人这一个 Player 上，同一笔事务回滚 |

## 回合超时

回合超时由 turn 的持久定时器自动推进：

1. `module add turn` 时，安装器给 Room 补一套实体定时器，并在 `timers.room.types` 里为 `TurnDeadline` 分配类型号。
2. `TurnStart` 登记第一个期限。
3. 到期后，生成的 `room.TimerDriver` 投递 Tick。turn 的 `OnDeadline` 在 Room 的 Nest 锁和事务内计一次超时，推进一回合，并从触发时刻续期。
4. 本玩法插入的 `pvpTimeout` 在同一笔事务里扣行动方生命。

期限内有人行动时，`End` 会换掉期限节点，旧节点不会消费新回合。分出胜负时 `advance` 结束 turn，不再续期。

离线语义沿用框架：房间不在内存期间到期的，加载后只补触发一次，只消费一个回合。

测试里只拨 `clock.SetSource`，驱动缺省读 fctx 业务时钟。不要调驱动的 `SetClock`：它撤不掉，会串到同一进程后面的场景。这样写，玩法场景和 turn、room 自带的场景可以放在同一次 `go test` 里跑。

## 用 TCP Robot 跑

每类玩法都有 `TestScenarioRobotTCPRetryAndReconnect`，链路是真实 loopback TCP → 生成 PB → 正式 Nest/DAO：

- 房间玩法先接管席位，再发首个动作，同连接重复，换连接重新接管后再重复，Revision=1。经营直接发首个动作。
- 回合 PvP 继续到终局（Revision=5），社交经营继续到帮助和收获（Revision=3）。重试不重复发奖励。
- 合作的完整三关由第 10 条覆盖。

生成的工程可以用真实票据运行 Robot：

```sh
# ROOST_ROBOT_TICKET 由自己的登录流程注入；不要提交票据。
# 回合 PvP / 社交经营：每个身份使用自己的步骤文件，Request 含 RoomID/Seq/Revision/Kind/Epoch。
# 房间玩法新连接的第一步是 {"Request":{"RoomID":<房间>,"Kind":"reconnect","Epoch":<RoomJoin 拿到的代际>}}，
# 之后 Epoch 填 0 即沿用接管得到的新代际。RoomID 都是唯一号：房间号 / 经营的农场主人玩家号。
go run ./cmd/robot -endpoint 127.0.0.1:7000 -steps steps.json
# 合作 Roguelike：完整双客户端流程，两人须已 RoomJoin 入座；另需 ROOST_ROBOT_PEER_TICKET。
go run ./cmd/robot -endpoint 127.0.0.1:7000 -room <已分配的新房间ID> -epoch <本人代际> -peer-epoch <队友代际>
```

`loadtest.Commands` 的 Step 有这些字段：

| 字段 | 含义 |
| --- | --- |
| `Request` | 发出的 `ScenarioCommandRequest` |
| `WantCode` | 期望的业务码，0 表示期望成功 |
| `Revision` | 成功响应时期望的 Revision |
| `Reward` | 成功响应时期望的奖励 |
| `Reconnect` | 动作前重建 TCP 连接 |

`loadtest.KindReconnect` 是 Robot 换连接后接管席位的请求，服务端转给 room 的 `RoomReconnect`。真实客户端直接发 room 模块自带的 `RoomReconnect` 协议。首动作验证也写成 `Commands` 的步骤。

嵌入 TCP 和 Gate 使用同一个 `player-tcp` transport。

### 合作的整局 Robot

合作 Roguelike 另有这些部件：

- `CoopView` PB 和成员授权的 Nest 视图查询。room 的 `View` 核对连接，金币取 wallet 余额。
- `scenarionet.CoopDispatch` 和 `loadtest.Coop`。
- `cmd/robot` 默认运行双客户端三关加领奖的闭环，需要 `ROOST_ROBOT_PEER_TICKET` 和两人的席位代际。

这是客户端经 PB 查询权威视图，不是 EntitySync。它仍使用替身鉴权和提交器，宿主负责分配新房间和真实票据。详细流程和报告口径见 [Robot](ROBOT.md) 的“完整业务样板”一节。

## 接真实存储运行

默认档不连接外部服务。三个玩法各有一个显式的真实档，接真实存储做崩溃恢复。默认档也会把真实恢复夹具装进工程并编译、vet。

### 回合 PvP 真实档

需要 Mongo 副本集、Redis 和 NATS，用 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`、`ROOST_DATAENGINE_IT_REDIS_ADDR` 指定。本机还要有 `etcd`、`jq`、`curl`、`mongosh`、`redis-cli`、`nats`。

```bash
ROOST_TURN_PVP_REAL=1 GOWORK=off GOFLAGS=-p=2 bash scripts/test-turn-pvp-generated.sh
```

默认的 10 条场景照跑。真实档再跑两部分。

第一部分是 `TestTurnPVPRealTimerRecovery`，测 Room 上 turn 的 `TurnDeadline`。seed 和 recover 两个阶段各用一个独立进程，开 race，不允许 SKIP：

- seed：经正式 Sender 开房并写名单，两人 `RoomJoin`，房主 `TurnStart`，玩家 0 攻击一次，得到 turn 回执、命中奖励和新期限节点，然后刷盘退出。
- recover：冷加载同一个真实 Mongo 和文件 WAL，核对 Room 与两名 Player 的完整持久文档以及驱动的到期索引。在线状态不落库，所以原连接、原代际的重放被拒（turn 的重放要求在线）。两人换连接 `RoomReconnect` 后，重放拿到原结果。业务钟跨过两小时，驱动循环只补消费一个回合，行动方生命 3→1。原回执可重放，旧页面被拒。继续到终局后期限节点为 0。

这个用例名以 `TestTurn` 开头，但 turn 的 `module verify` 只运行、只统计 turn 装进工程的测试文件里的用例，不会把它缺省档的 SKIP 算进 turn 的通过数。所以它不带构建标签：缺省档只编译和 vet，真实档按名字运行。

第二部分是 `scripts/test-turn-pvp-real.sh`，它生成正式的 `-recipe turn-pvp` 工程：

- 链路：真实 portal/account 登录，`MatchEnqueue`/`MatchStatus` 成局，`RoomJoin`，`TurnStart`/`TurnEnd`/`TurnView` 经独立 Gate → NATS → Game Ingress → Nest/DAO。
- 第 2 回合收到确认后 SIGKILL game，离线跨过多个期限，再用同一份 WAL 和 Mongo 重启。
- 新连接带旧 Epoch 被拒，`RoomReconnect` 增加 Epoch，持久序号可重放。超时只补一次，之后完成对局并关闭房间。
- `TestTurnRecipeRealLifecycle` 的 seed 和 recover 各执行一次。

纵切和配方用同一套 Room / Turn 模型。配方只有顺序回合，纵切在上面加了伤害、胜负和命中奖励。

| 环境变量 | 默认值 | 作用 |
| --- | --- | --- |
| `ROOST_TURN_PVP_PORT_SHIFT` | `35000` | 端口偏移，用来隔离端口 |
| `ROOST_TURN_PVP_ETCD_PORT` | `57779` | 脚本自起的 etcd 端口 |
| `ROOST_TURN_PVP_OUT` | 仓库内按工程名自动建的目录 | 日志输出目录 |

脚本只清理自己生成的工程、数据和进程。`ROOST_GENRE_MODULE` 可以换成自定义 module。

完整 demo 也有对应的脚本：`scripts/test-demo-turn.sh` 跑 demo Makefile 里的三个 dev-smoke 场景，再经独立 Gate 跑 turn Robot。

### 合作与经营的 WAL-only 真实档

这两档只连 Mongo 副本集，用 `ROOST_DATAENGINE_IT_MONGO_URI` 指定：

```sh
GOWORK=off GOFLAGS=-p=2 ROOST_COOP_ROGUELIKE_REAL=1 bash scripts/test-coop-roguelike-generated.sh
GOWORK=off GOFLAGS=-p=2 ROOST_SOCIAL_SIM_REAL=1 bash scripts/test-social-sim-generated.sh
```

默认场景照跑（合作 10 条、经营 9 条）。之后各自再跑 1 个真实测试，含 2 个崩溃子场景，开 race，不允许 SKIP。`ROOST_GENRE_MODULE` 和 `ROOST_GENRE_OUTPUT` 同样可用。

共用的 `genre-common/persistence/runtime_test.go.txt` 只负责装配正式 Runtime、Nest、生成 DAO、Sender、文件 WAL、Mongo，以及崩溃屏障。实体集合、开局、状态和命令都来自玩法的夹具钩子。合作用 room 的 Room 加两名 Player；经营用两名 Player，命令目标是主人。

崩溃和恢复的过程：

1. 子进程关闭后台投影。所有命令以缺省 async 回复：写进 WAL 文件即回复，fsync 由组提交完成。SIGKILL 只杀进程，不丢页缓存里的 WAL。
2. 子进程确认 WAL 至少刷过一次盘（Syncs>0）、Appended=Admitted、Acknowledged=0。父子进程都核对本玩法的真实业务集合为空。
3. 子进程通过独立管道报告完整持久文档，然后由父进程 SIGKILL。
4. 恢复进程读取原 WAL，核对完整持久文档（BSON 解码后比较）。先用原连接、原代际重放最后回执（不要求在线），再换连接重连（合作）继续业务。
5. 正常排空后再开第三个进程核对终态，同样先重放、再重连重试。

整个过程没有改变持久策略，也没有靠延时去猜未投影的窗口。

| 真实测试 | 崩溃点 | 恢复断言 |
| --- | --- | --- |
| `TestCoopRoguelikeRealCrashRecovery` | 第二关只有一人投票（9 条 WAL 记录）；三关完成后第一人已领奖（13 条） | 固定路线种子、阶段、半票、席位代际和回执不变。冷加载后全员断线，原连接重放得原回执，`RoomReconnect` 后继续到双方各 10 金币。同请求重试只返回原结果，新序号重复领奖被拒。第三个进程保持终态 |
| `TestSocialSimRealCrashRecovery` | 加好友、种植、好友帮助后尚未成熟（6 条）；主人收获已确认（7 条） | 好友关系和 ReadyAt 不变，离线两小时后加载不自动发收益。只有主人显式收获一次得 5 金币，帮助不会再次提前，访客不能领。第三个进程保持 Harvests=1、钱包 5/0 |

## 限制

- 默认场景的提交器是可注入拒绝的内存替身，只有 DAO、undo、Nest、生成 Sender 和模块组件是正式实现。默认不连 Mongo、Redis、NATS，不能拿这些场景证明 WAL 持久或进程崩溃恢复，要用上面的真实档。
- 自动用例实跑的是嵌入 TCP。Gate 路由只有回合 PvP 的配方在真实档里跑过独立 Gate。
- Robot 的固定重试是幂等功能验证，不能用它报告正常写入 TPS。
- 合作和经营的真实档直接调用正式 Sender，不经过 TCP/PB、真实登录、Gate、NATS、跨服访问者授权或客户端引擎。脚本先跑的 TCP Robot 用的是替身提交器，两者不是同一条网络加存储的联合链路。
- 回合 PvP 真实档是 macOS 单机功能验收，不涉及跨机接管、断电或容量。
- 回执只保留每人最后一条，不是永久账本。回复未知时先查权威状态。真实档不覆盖回复未知、断电、跨机和容量。
- 房间玩法没有接 EntitySync，room 不广播状态变化。客户端必须展示变化类型，不能用本地改值代替服务器同步。完整参考 `game-demo` 已把 Gate/Game 启动选择、标准 C# 客户端的业务 PB、Nest 修改 DAO、PB EntitySync 全量/增量/删除与重连接成同机可运行链路，见 [Gateway](GATEWAY.md) 的“生成工程与标准 C# 客户端联合链路”一节。
- 三条玩法样例本身都还没接 Gate、真实账号和状态同步，也没有在 Unity Editor 或 IL2CPP 上跑过。多人容量和跨机恢复不在这些样例的范围内。
- Roguelike 是离散房间流程，不含实时动作战斗、技能或物理。路线种子常量只为可复现样例，生产里要由服务器在创建时注入并持久保存。
- 社交经营只演示本进程内的两 Player 事务，不包含跨服访问者授权、Remote 或 Saga。friends 的双边动作要求两人都在本进程在线。
- 社交经营没有自动 timer。成熟按持久的 ReadyAt 在收获时判定。
