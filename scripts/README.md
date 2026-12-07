# scripts

仓库级的脚本：发版和发版前的门禁、按玩法生成工程做验收、起真实进程的演练、性能测量，以及文档链接检查。每个工具在仓库里只有一份，都从仓库根目录运行。

改了生成器或框架，想确认某类游戏还能正常生成和运行，最快的办法是跑一条玩法纵切。它离线运行，不需要数据库：

```sh
./scripts/test-slg-generated.sh
```

脚本用当前检出的 CLI 从 `game` 模板生成一个临时工程，拷入 `scripts/testdata/slg/` 的业务文件，跑 `-race` 场景，再对整个工程做 build / vet、`roost id check` 和 `roost generate --check`。成功后删掉临时工程，失败时保留。

## 目录里有什么

| 路径 | 做什么 |
| --- | --- |
| `release.sh` | 一条命令发版 |
| `pretag.sh` | 打 tag 之前的门禁，`release.sh` 会调用它，也可以单独跑 |
| `pretag-scope.py` | 按上一个发布 tag 以来的改动，算出 `pretag.sh` 这次要跑哪些测试 |
| `test-<玩法>-generated.sh` | 玩法纵切：生成工程、拷入业务夹具、跑场景 |
| 其余 `test-*-generated.sh` | 生成器专项验收：Gate、Sync 双模式、心跳、Level、业务模块、DataEngine、Remote |
| `test-demo-*.sh`、`test-alliance-e2e.sh` 等 | 起真实进程的演练 |
| `testdata/` | 上面这些脚本拷进生成工程的业务文件和夹具 |
| `perf/` | 性能测量 |
| `nats-cluster.sh` | 私有三节点 JetStream 集群 |
| `mirror-local.sh` | 在本机起一套私有依赖（NATS JetStream 三节点、Mongo 三节点副本集、Redis、toxiproxy），给真实进程演练用 |
| `remote-fault.sh` | 在隔离集成环境里停、起节点，给 Remote 故障用例调用 |
| `gapmap.sh`、`gapmap/` | 覆盖率采样 |
| `check-doc-anchors.py` | 核对 Markdown 相对链接和锚点 |
| `client/` | Unity 包构建、客户端容量和弱网测量 |
| `physics/` | 原生物理服务和查看器的验收 |
| `qa/` | 专项质量验收夹具（含 [`qa/lockstep100/`](qa/lockstep100/README.md)：固定百席 Lockstep 玩家 Gate KCP Hybrid 验收夹具与离线逐席裁定器） |

另外两处 `scripts/` 属于各自的层，不和这里重复：

- `wiring/scripts/integration/`：框架服务和 Wiring 的集成环境。用 brew 装的 Redis、Mongo 副本集、NATS 起环境，入口是 `dataengine-env.sh`。根目录和端口偏移用 `ROOST_IT_HOME`、`ROOST_IT_PORT_OFFSET` 配置，长期使用的环境不要放在 /tmp。详见[该目录的 README](../wiring/scripts/integration/README.md)。
- `codegen/scripts/`：生成器自己的运行时校验（`*-runtime.sh` 把生成物编译进真实运行时跑一遍）、`source-head-check.sh`（本地版的 framework-compat）和 `install-windows.ps1`。

下文里说的“隔离环境”，指 `dataengine-env.sh` 或 `mirror-local.sh up` 起的那套依赖。用它之前先 source 它的 `env.sh`，脚本从 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR`、`ROOST_DATAENGINE_IT_NATS_URL` 读地址。

## 发版

### 用 release.sh 发一个版本

```sh
scripts/release.sh v1.2.3 --dry-run   # 只预览，报告所有前置检查失败，不写文件
scripts/release.sh v1.2.3
```

`release.sh` 按顺序做这些事：

1. 前置检查。
2. 改 `codegen/ci/framework-release.yaml`，把 CHANGELOG 的 `[Unreleased]` 归档到新版本。功能版还会把上一个版本加进 upgrade-compat 矩阵。
3. 提交。
4. 跑 `pretag.sh`。
5. push main 并核对。
6. 打 tag、push 并核对。
7. 用这个 tag 生成 game-demo，build 和 vet。

| 参数 | 作用 |
| --- | --- |
| `--dry-run` | 预览改动，报告全部前置检查失败，不写任何东西 |
| `--min-core` | 同时更新生成工程要求的最低 core 版本和 compat 的 minimum lane |
| `--upgrade-compat` / `--no-upgrade-compat` | 强制追加或不追加 upgrade-compat 矩阵。不给时功能版追加、补丁版不追加 |

纯文本处理的部分在 `release-lib.sh`，自检是 `release_test.sh`。根包的 `TestReleaseScriptSelfTest` 每次都跑这个自检。

### 单独跑 pretag.sh

```sh
./scripts/pretag.sh v1.11.0
```

它在 tag 推上远端之前拦住不能用的版本。tag 一旦推上去，模块代理就会缓存它，事后在 CI 里发现问题已经来不及。检查项：

- 版本号是语义化版本，主版本和 `go.mod` 的模块路径一致（v2 及以上要求路径带 `/vN`）。
- tag 在本地和 origin 都不存在。
- `go.mod` 里没有 replace，工作树干净。
- `go generate ./...` 不改动工作树。
- `codegen/ci/framework-release.yaml` 的 `release:` 等于要打的 tag。
- 在 `GOWORK=off` 下 build、vet 通过，`go mod tidy` 后 `go.mod` / `go.sum` 没有变化。
- `go test` 通过（单个测试二进制超时 60 分钟）。
- 生成工程脚本并行跑缺省的离线模式。所有 `*_REAL` 开关会被清掉，不会碰共享服务。
- C# 和 TS 客户端 SDK 的测试通过。

测试范围由 `pretag-scope.py` 按上一个发布 tag 以来的改动决定：受影响的 Go 包和依赖它们的包、相关的生成工程脚本、相关的客户端 SDK。根包总是跑。下面几种情况整跑：设了 `ROOST_PRETAG_FULL=1`，改了 `go.mod`、`go.sum`、`release.sh`、`pretag.sh` 或 `pretag-scope.py`，改动的包超过 40 个或文件超过 300 个，找不到上一个 tag。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_PRETAG_FULL=1` | 不按改动缩小范围，整跑 |
| `ROOST_PRETAG_GENRE_JOBS` | 生成工程脚本的并发数，缺省 4 |

发版机器要装 .NET 10 SDK。`pretag.sh` 设了 `ROOST_REQUIRE_DOTNET=1`，缺 dotnet 时直接失败。

生成工程脚本的完整清单只写在 `pretag.sh` 的 `genre_scripts` 里。新加一个生成工程脚本，要把它加进这个清单，根包的 `TestGeneratedScriptsAreInPretag` 会检查。

## 用玩法纵切验收生成工程

每个玩法脚本做的事情一样：用当前 CLI 从 `game` 模板生成隔离工程，用 `roost add dao`、`add entity`、`add timer` 这类命令加上需要的部分，只拷入 `scripts/testdata/<玩法>/` 的业务文件，跑 `-race` 场景，最后对消费者工程做 build / vet、`roost id check` 和 `roost generate --check`。

缺省模式不需要外部依赖，提交器用替身。`pretag.sh` 每次发版都跑缺省模式。

| 脚本 | 覆盖的玩法场景 | 真实模式开关 | 手册 |
| --- | --- | --- | --- |
| `test-slg-generated.sh` | 建造与行军、重放与取消退款、失败回滚、离线收益、地块竞争、研究与建造并行、联盟活动 | `ROOST_SLG_REAL=1` | [SLG](../docs/genres/slg.md) |
| `test-mmorpg-generated.sh` | 组队与解散、并发转账、托管交易、战斗冷却与掉落任务、副本、Buff、死亡与复活、带版本的切图 | `ROOST_MMORPG_REAL=1` | [MMORPG](../docs/genres/mmorpg.md) |
| `test-mmorpg-scenes.sh` | 生成 game-demo 后放入多地图接法：一个 Manager，每张地图一个 Interest。在 demo 玩家 TCP 和 `frame.Receiver` 上检查切图删除与全量、准入失败后 held 重试、旧 epoch、重连、字段隐私 | 无 | [MMORPG](../docs/genres/mmorpg.md) |
| `test-moba-generated.sh` | 匹配排队、会话输入、断线追帧与观战、原房间直连的 loopback KCP 丢包（不经过玩家 Gate）、5v5 ban/pick、检查点快照恢复、结算重放 | `ROOST_MOBA_REAL=1` | [MOBA](../docs/genres/moba.md) |
| `test-card-rpg-generated.sh` | 配置热更、属性生成、抽卡并发重放与保底、养成与编队、回合、领奖与扫荡 | `ROOST_CARD_RPG_REAL=1` | [卡牌 RPG](../docs/genres/card-rpg.md) |
| `test-tower-defense-generated.sh` | BFS 绕路与封堵、同格并发建造、出售退款、准备与掉线、四人胜利与并发领奖 | `ROOST_TOWER_DEFENSE_REAL=1` | [塔防](../docs/genres/tower-defense.md) |
| `test-survival-extraction-generated.sh` | 物资守恒、共享资源点采集、制作、死亡掉落与拾取、撤离与兑付、重连 | `ROOST_SURVIVAL_EXTRACTION_REAL=1` | [生存撤离](../docs/genres/survival-extraction.md) |
| `test-merge-casual-generated.sh` | 棋盘、仓库与生产器、订单与出售撤销、离线批次原子性、设备接管、限时挑战、广告验签 | `ROOST_MERGE_CASUAL_REAL=1` | [合成休闲](../docs/genres/merge-casual.md) |
| `test-idle-sim-generated.sh` | 三工坊并行、取消退款、仓库与订单、倍率与升级、固定离线窗口、每日奖励 | `ROOST_IDLE_SIM_REAL=1` | [放置模拟](../docs/genres/idle-sim.md) |
| `test-auto-chess-generated.sh` | 合星与卡池守恒、战斗、八席并发购买、期限与掉线、终局排名与领奖 | `ROOST_AUTO_CHESS_REAL=1` | [自走棋](../docs/genres/auto-chess.md) |
| `test-party-room-generated.sh` | 成局开房、房间码、房主转移、心跳推进回合并把记分板推给全体、输入去重、重连宽限、领奖与关房 | `ROOST_PARTY_ROOM_REAL=1` | [派对房间](../docs/genres/party-room.md) |
| `test-turn-pvp-generated.sh` | 装 turn 和 wallet 模块，手写生命、胜负、攻击回执和超时处理 | `ROOST_TURN_PVP_REAL=1` | [会话类玩法](../docs/genres/session-genres.md) |
| `test-coop-roguelike-generated.sh` | 装 room 和 wallet 模块，手写同时投票、路线种子、三关推进和领奖 | `ROOST_COOP_ROGUELIKE_REAL=1` | [会话类玩法](../docs/genres/session-genres.md) |
| `test-social-sim-generated.sh` | 装 friends 和 wallet 模块，手写种植、帮助缩短成熟时间和收获 | `ROOST_SOCIAL_SIM_REAL=1` | [会话类玩法](../docs/genres/session-genres.md) |

### 保留生成的工程

脚本成功后删除临时工程，失败时保留并打印路径。想在成功时也保留，设 `ROOST_<玩法>_KEEP=1`，例如 `ROOST_SLG_KEEP=1`、`ROOST_MOBA_KEEP=1`。`test-mmorpg-scenes.sh` 用 `ROOST_MMORPG_KEEP=1`。turn-pvp、coop-roguelike、social-sim 三个用 `ROOST_GENRE_KEEP=1`。

### 跑真实模式

真实模式追加真实文件 WAL 和 Mongo 上的用例。多数玩法是崩溃恢复：在 strict WAL 还没投影时 SIGKILL 子进程，冷加载后由驱动投递循环补触发到期的定时器，再用第三个进程冷加载重试，确认不重复扣料、不重复发奖。

```sh
source <隔离环境>/env.sh
ROOST_CARD_RPG_REAL=1 ./scripts/test-card-rpg-generated.sh
```

- 需要 Mongo 副本集 `ROOST_DATAENGINE_IT_MONGO_URI`。每次用一个唯一的库，成功后删除。失败时有的脚本会保留库并打印库名，查完手动删除。
- `ROOST_SLG_REAL=1` 还需要 Redis 和 NATS，跑联盟活动的整条链路。它写共享的隔离环境，但脚本自己不拿锁，运行前要先持有隔离环境的 `remote-acceptance.lock`。
- `ROOST_MOBA_REAL=1` 之外再设 `ROOST_MOBA_ROUTING=1` 并给 `ROOST_DATAENGINE_IT_NATS_URL`，追加同机五进程的宿主交接和原服奖励崩溃重投。
- `ROOST_TURN_PVP_REAL=1` 还会跑 `test-turn-pvp-real.sh`：真实登录、双人匹配、Room、Turn、独立 Gate 和 SIGKILL 重启。它需要 Mongo、Redis、NATS 三个地址，etcd 由脚本自己起。

改了 `game` 模板、`add dao` / `add entity` / `add timer` / `add heartbeat` / `add attribute`、多实体 Sender、Entity Sync 或 Nest 的生成代码时，手动跑一遍相关玩法的真实模式。

## 其他生成器验收

| 脚本 | 验证什么 | 依赖 |
| --- | --- | --- |
| `test-gate-generated.sh` | `game` 模板装 login、enter、portal 后 `roost add gate`，缺省名 `gate` 和自定义名 `edge` 各做一遍。之后 build / vet、`roost project doctor`（含 `gate:*` 检查和 `--check-config`）、`roost generate --check` 都通过，再跑一次 `roost add gate` 和 `roost project sync` 不改工程 | 离线，约 30 秒。`ROOST_GATE_KEEP=1` 保留工程 |
| `test-sync-modes-generated.sh` | DAO / Entity 生成器 → Nest → periodic 和 on_change 两种 Sync 模式 | 离线 |
| `test-level-generated.sh` | 通用 LevelComponent：组件工厂、DAO、Sender、事务回滚、计时终局、提交后动作回执。见 [Level 手册](../docs/gameplay/level-component.md) | 离线 |
| `test-heartbeat-generated.sh` | `roost add behavior --ai --state`、`add heartbeat`、`add timedomain` 之后 build / vet / `-race` 测试通过，并跑一条心跳推进动作的端到端用例 | 离线。`ROOST_HEARTBEAT_KEEP=1` 保留工程 |
| `test-modules-generated.sh` | 业务模块安装：新工程、自定义 module 名、带依赖安装、重复安装无变化、增量安装、全部模块换顺序一次装完 | 离线。`ROOST_MODULES_KEEP=1` 保留工程 |
| `test-worldtbs-owner-generated.sh` | `game` 模板安装 `worldtbs_owner` 与 `skillbook`，校验模块 verify、`-race` 测试、build/vet、`roost id check` 与 `roost generate --check`；设 `ROOST_WORLDTBS_REAL=1` 追加 8 条隔离 Mongo + 文件 WAL 真实持久验收；设 `ROOST_WORLDTBS_MEMORY_CANDIDATES=1` 追加 `-tags=worldtbsmemorycandidate` 内存候选回归 | 必填新输出目录 `ROOST_WORLDTBS_OUTPUT`（保留生成工程与证据）；默认离线，开启 `ROOST_WORLDTBS_REAL=1` 需 `ROOST_DATAENGINE_IT_MONGO_URI` |
| `test-dataengine-generated.sh` | DataEngine 持久化：三次独立进程共用一个测试库和 WAL，覆盖三种持久化策略、共享实体的四文档交易、错误和 panic 回滚、ack 丢失重放、末文档冲突原子回滚 | `ROOST_DATAENGINE_IT_MONGO_URI`。只删本次生成的 `roost_generated_it_*` 库 |
| `test-remote-generated.sh` | Remote 链路，见下一节 | 隔离环境的 Mongo、Redis、NATS |
| `test-demo-generated.sh` | 用 `project new -template game-demo --skip-deps` 生成工程并 replace 指回本仓，跑只在生成的 game-demo 里才有的真实依赖用例，再跑 `codegen/internal/roost` 的 `TestGateGeneratedBusinessConsumer`。各用例的门变量（如 `ROOST_REVIEW_REDIS`、`ROOST_PURCHASE_REDIS_ADDR`）写在脚本开头 | 隔离环境的 Mongo、Redis、NATS |

`wiring/scripts/integration/dataengine-env.sh test` 会依次调用 `test-dataengine-generated.sh`、`test-remote-generated.sh` 和 `test-demo-generated.sh`。`mirror-local.sh test-core` 会带上私有的 Redis Cluster 调用 `test-demo-generated.sh`。

### Remote 业务链路

```sh
source <隔离环境>/env.sh
./scripts/test-remote-generated.sh
```

正式 DAO / Entity 生成器构造两个实体、各两个 DAO，经 Nest 用三种持久化策略提交，校验 Mongo 里的数据、业务拒绝和 panic 回滚，以及真实 NATS 上的快照接收。不依赖 demo。

同一次运行还会跑 `reject_test.go` 和 `outcome_test.go`。它们用正式的 `ManagerAccess` 做 Remote loader 和 entitysync，覆盖 Durability 0 到 3 下持久拒绝后卸载、重载全量、重载后可写，以及 strict 确认截止、结果未知后停机、嵌套独立事务、在业务 worker 上删除。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_REMOTE_LOAD=1` | 只跑 `TestGeneratedRemoteNestFlow` 的负载模式 |
| `ROOST_REMOTE_FAULT` | 跑故障用例，同样只跑 `TestGeneratedRemoteNestFlow`。运行期间持有验收锁 |
| `ROOST_REMOTE_COUNT` | 传给 `-count`，缺省 1 |
| `ROOST_REMOTE_RUN` | 覆盖 `-run` |
| `ROOST_REMOTE_TIMEOUT` | 传给 `-timeout`，缺省 120s |
| `ROOST_REMOTE_CPU_PROFILE` | CPU profile 输出路径，要写绝对路径 |
| `ROOST_REMOTE_TRACE` | trace 输出路径，要写绝对路径。跟踪覆盖初始化、预热和计时阶段 |

脚本只清理自己的临时工程。测试只清理自己专属的数据库和 Redis key。

故障矩阵用 `scripts/test-remote-matrix.sh`，所有故障串行执行，每一格有独立的日志和结果。标签用 `ROOST_REMOTE_MATRIX_LABEL` 指定。

## 起真实进程的演练

这些脚本起真实的服务进程，不进 `pretag.sh`，也不挂在 `dataengine-env.sh test` 上。

### game-demo 登录链路

```sh
ROOST_MIRROR_LOCAL_HOME=<私有目录> ROOST_MIRROR_LOCAL_OFFSET=<偏移> scripts/mirror-local.sh up
source <私有目录>/roost-dataengine-it/env.sh
DEMO_LOGIN_OUT=/abs/dir scripts/test-demo-login.sh
```

PATH 里要有 etcd、jq、curl、mongosh、redis-cli 和 nats。脚本生成 game-demo，把开发配置改指私有依赖，端口整体平移。然后：

1. `make dev-run` 起 11 个服务，并自动登记 1000 服。
2. 用 curl 走登录入口三步：推荐服、地址、`enter:` 票据。新号的 role 为空，开发渠道能登录，错误凭据答 560102。
3. 机器人用 `-login portal` 跑缺省场景（含改名三步）和 `alliance_offline_join`（老号再登录）。
4. 机器人用缺省的总线登录跑同样两个场景。
5. 把 game 1000 换成 Game Ingress 接法，起独立 Gate，机器人经 Gate 跑两种登录。
6. 新建一个 casual + naming 工程：双 account、双 game sid、双 Gate，game 和 Gate 被 SIGKILL 后重连。

全程约 4 分钟。结束时停掉全部进程，删掉本工程的库、流和键。curl 应答、机器人报告和各进程日志留在 `DEMO_LOGIN_OUT`。

| 环境变量 | 作用 |
| --- | --- |
| `DEMO_LOGIN_OUT` | 必填，输出目录的绝对路径 |
| `DEMO_LOGIN_PORT_SHIFT` | 开发端口整体平移量，缺省 30000 |
| `DEMO_LOGIN_ETCD_PORT` | 自起 etcd 的端口，缺省 34479 |
| `DEMO_LOGIN_ROBOTS` | 机器人数量，缺省 2 |
| `DEMO_LOGIN_PROJECT` | 工程名，缺省每次随机 |
| `DEMO_LOGIN_GATE=0` | 跳过第 5 步 |
| `DEMO_LOGIN_GATE_SCENARIO` | 经 Gate 跑的场景，缺省 `demo` |
| `DEMO_LOGIN_MODULES=0` / `DEMO_LOGIN_MODULES_ONLY=1` | 不跑第 6 步 / 只跑第 6 步 |
| `DRILL_KEEP=1` | 结束时不清理。两个阶段用同一组端口，所以要同时设 `DEMO_LOGIN_MODULES=0` 或 `DEMO_LOGIN_MODULES_ONLY=1` |

公共部分在 `scripts/testdata/demo-drill/lib.sh`，Game Ingress 和 Gate 的接法在同目录的 `ingress.go.txt`、`gate.go.txt`。

### 两服合服

```sh
source <私有目录>/roost-dataengine-it/env.sh
DEMO_MERGE_OUT=/abs/dir scripts/test-demo-merge.sh
```

把服 1001 并入 1000，依赖和清理方式同登录演练。下面的 A 指原服 1001，B 指目标服 1000：

1. 两服建角、写数据，然后停掉两个 game。
2. `sidmove wal-drained`、`sidmerge migrate`（有冲突时以 B 为准处置后再查），重跑一次确认幂等，再 `accountctl merge-server`。误启动 1001 会被拒绝。
3. game 1000 冷加载 sidmerge 拷进 `<工程>_1000` 的 Player 文档并写入。背包延续原来的数量，B 里文档的 `_version` 高于 A 的归档。
4. 原服 1001 的角色走登录入口三步：清单把 1001 标为 `merged_into`，地址给 1000。1001 的进服票据在 1000 上握手。
5. game 1000 换成 Game Ingress，经独立 Gate 登录原服 1001 的角色。
6. `sidmerge revert` 和 `unmerge-server` 之后，角色回到 1001。

客户端代码是 `scripts/testdata/demo-drill/merge.go.txt`。端口平移量用 `DEMO_MERGE_PORT_SHIFT`（缺省 26000），etcd 端口用 `DEMO_MERGE_ETCD_PORT`（缺省 34579）。

### 联盟服务端到端

```sh
source <私有目录>/roost-dataengine-it/env.sh
scripts/test-alliance-e2e.sh
```

脚本生成 game-demo，把 `scripts/testdata/alliance-e2e/*_test.go.txt` 复制进工程的 `e2e/` 后运行。用例用生成的二进制起 alliance 两个实例、game 两个进程和九个托管服务，经路由 BusClient、玩家 TCP 和运维 `/admin` 命令驱动，用 kill -9、SIGSTOP 和断开 toxiproxy 的 Redis 代理造故障。全程约 7 分钟，包括生成和编译。

| 环境变量 | 作用 |
| --- | --- |
| `ALLIANCE_E2E_RUN` | 只跑某几条，例如 `'^TestAllianceE2EGamePlayers$'` |
| `ALLIANCE_E2E_LOGS` | 保留进程日志的目录 |
| `ALLIANCE_E2E_PERF=1` | 加跑短测：续期量、预加载 1k / 10k、路由 RPC 延迟、Mirror 回源 |
| `ALLIANCE_E2E_ETCD_PORT` | 自起 etcd 的端口，缺省 34379 |
| `ALLIANCE_E2E_PORT_BASE` | 进程端口的起点，缺省 35100，往上约占 300 个 |

### 跨服赠礼

`scripts/test-mmorpg-cross-sid.sh` 对已经启动的双 sid（1000 / 1001）game-demo 运行：真实账号错服拒绝、双向赠礼 Saga、已领邮件重领不加物品、无效收件人补偿。资源地址、前缀、库名和玩家 TCP 端点都从环境变量取。起栈步骤见 [MMORPG 手册](../docs/genres/mmorpg.md)。

### 其他演练入口

| 脚本 | 做什么 |
| --- | --- |
| `test-demo-turn.sh` | game-demo 的完整 dev-smoke，再经独立 Gate 跑双人回合 |
| `test-demo-rehome.sh` | account 加两个 game 的换服演练，在换服的六个阶段分别 SIGKILL 源服后核对结果 |
| `test-demo-ordinary-drain.sh` | 断线的常驻玩家在 SIGTERM 时存下最后位置，重连后读回 |
| `test-rehome-preload-cluster.sh` | Player 起服预加载时的准入检查，以及 account 跑在 Redis Cluster 上 |
| `test-operations-real.sh` | GM 和购买：真实运维 HTTP、NATS、玩家 TCP、Mongo、文件 WAL |
| `test-activity-real.sh` | 活动模块组合的真实进程验收 |
| `test-social-real.sh` | 复用联盟端到端的真实进程，跑社交用例 |
| `test-seamless-demo.sh`、`test-seamless-reconnect.py`、`test-cellspace.py` | 分区大世界（CellWorld）的多进程验收和 TCP 重连 |
| [`test-gate-dual.sh`](test-gate-dual.sh) | 玩家 Gate 对接 Go、C++、使用原生插件的 .NET 与 Unity 绑定；覆盖 Dual TCP / KCP / Hybrid 登录、TCP 接管与 Hybrid RM01 换网续传。此脚本不运行 Unity 移动真机 |
| `test-gate-real.sh` | 真实 account、Gate、生成的业务和 WAL / Mongo，用 C# 客户端连 |
| `test-gate-client.sh` | 用隔离 NATS 跑生成的 game-demo，接选定的 C# 或 C++ 客户端 |
| `test-client-dotnet.sh`、`test-client-ts.sh`、`test-client-cpp.sh` | C#、TS、C++ 客户端 SDK 的测试。前两个 `pretag.sh` 也会按改动范围跑 |
| `test-genres-generated.py` | 逐个生成所有玩法，再用当前检出验证一个自定义模块 |

每个脚本开头的注释写明了依赖和环境变量。

## 起私有 JetStream 集群

```sh
scripts/nats-cluster.sh test
```

`nats-cluster.sh` 在本机起三节点 JetStream 集群，R3、文件存储。需要 nats-server 2.12.1 或更新的版本。

| 子命令 | 作用 |
| --- | --- |
| `start` | 起三个节点，等到都健康，打印客户端地址 |
| `stop` | 用 SIGTERM 停三个节点 |
| `kill <n>` | kill -9 第 n 个节点（1 到 3） |
| `restart <n>` | 重新拉起第 n 个节点，数据目录保留 |
| `status` | 查看节点状态 |
| `env` | 打印用例需要的环境变量，用 `eval "$(scripts/nats-cluster.sh env)"` |
| `clean` | stop 之后删除数据目录 |
| `test` | 起集群，跑下面五组 `-race` 用例，成功后删除目录，失败时保留现场 |

`test` 依次跑：

- `infra/network/nats/driver` 的 `TestRealLog*`：JetStream 日志原语的语义和 leader kill -9。
- `framework/saga` 的 `TestReal*`：协调器和参与方，含两种 kill -9。设 `ROOST_SAGA_JS_RESTART_DELAY=60s` 模拟长停机。
- `wiring/relay` 的 `TestRealRelayDeliveryDeployment`：DL1 扩展房在真实三节点 JetStream 集群上的部署与装配验收。
- `service/relay` 的 `TestDeliveryRoomTakeoverOnJetStream`：可接管房换一台 Relay 接管，从 JetStream 房间镜像恢复检查点、权威尾部与席位。
- `wiring/sidmerge` 的 `TestSidMerge*`：合服检查读 Saga 分区日志（需要 Mongo 的部分在没有 `ROOST_DATAENGINE_IT_MONGO_URI` 时跳过）。

需要 Mongo 的用例在没有 `ROOST_DATAENGINE_IT_MONGO_URI` 时跳过。

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_NATS_CLUSTER_ROOT` | 数据、配置、日志和 pid 目录，缺省 `${TMPDIR:-/tmp}/roost-nats-cluster` |
| `ROOST_NATS_CLUSTER_PORT_BASE` | 第一个节点的客户端端口，缺省 29622。路由端口 +1000，监控端口 +3000，各占连续三个 |
| `ROOST_NATS_CLUSTER_COUNT` | `test` 传给 `-count`，缺省 1 |
| `NATS_SERVER_BIN` | nats-server 可执行文件，缺省用 PATH 里的 |

改了 JetStream 日志原语或 Saga 协调器、参与方之后手动跑。它不碰共享的隔离环境。

## 测性能

`perf/` 下的脚本按标签命名结果，标签只能用字母、数字、`_` 和 `-`。Remote、DataEngine、`nest-msg.sh`、`sync-business.sh` 和 `sync-aoi.sh` 各用一个按标签命名的目录，同名目录已经存在时拒绝运行，不会覆盖旧结果。`nest.sh` 和 `sync.sh` 把 `<标签>.txt` 等文件写进同一个输出目录，同名时会覆盖。其余专项压测入口（如 `demo-robot.sh`、`generated-tcp.sh`、`nest-dispatch.sh`、`nest-game.sh`、`projector-parallel.sh`、`saga-js-scan.sh`、`sync-recovery.sh`、`worldtbs/local.sh`）的复跑说明汇总在 [性能基线与复跑指南](../docs/performance/README.md)。

### Remote 负载

```sh
source <隔离环境>/env.sh
bash scripts/perf/remote.sh
```

缺省计时 15 分钟，整轮墙钟约 16 到 20 分钟。要跑 24 小时长稳，设 `ROOST_REMOTE_DURATION=24h`。负载走正式的生成业务和存储链路，运行期间独占隔离环境。

`remote.sh` 的退出码把一致性和负载错误分开：

| 退出码 | 含义 |
| --- | --- |
| 0 | 全量核验通过，负载没有错误 |
| 3 | 全量核验通过，但负载有错误。输出 `consistency verified; load errors=…` |
| 1 | 没有 `result.json.verified`，或者负载没有错误但测试另有失败 |
| 2 | 参数不合法、输出目录已存在，或者另一个 Remote 验收正持有隔离环境 |

找容量上限用阶梯脚本。每一档重新初始化、预热并全量核验，第一次失败就停下并保留退出码：

```sh
ROOST_REMOTE_CAPACITY_LABEL=<唯一标签> ROOST_REMOTE_RATES='80 120 160' ROOST_REMOTE_DURATION=120s \
  bash scripts/perf/remote-capacity.sh
```

`ROOST_REMOTE_RATES` 缺省 `80 120 160 200 240`，每档缺省 120 秒。找到大致区间后用更细的档位缩小，最高通过档要延长时间再验证。

对比 io 池的并发和等待位用：

```sh
ROOST_REMOTE_WORKER_LABEL=<唯一标签> bash scripts/perf/remote-workers.sh
```

它固定 short 池 8、投影 8、每档 120 秒，比较 io 池 64 / 128 / 256 / 1024 和等待位 16 / 64。`ROOST_REMOTE_WORKER_CASES='64:64:120 1024:16:120'` 指定档位，格式是 `io worker:等待位:输入TPS`。过载的档保留结果并继续下一档，环境或预热失败就停止。通过的标准是零错误、零丢弃且全量核验通过。

Remote 负载的参数：

| 环境变量 | 作用 | 缺省 |
| --- | --- | --- |
| `ROOST_REMOTE_DURATION` | 计时时长 | `remote.sh` 15m，阶梯和 worker 对比 120s |
| `ROOST_REMOTE_RATE` | 目标 TPS。设 60 可以验证 50 TPS 以上的目标 | 20 |
| `ROOST_REMOTE_POLICY` | 持久化策略：`async`、`strict`、`pipelined` | `strict` |
| `ROOST_REMOTE_ENTITIES` | Entity 数 | 10000 |
| `ROOST_REMOTE_SESSIONS` | 会话数 | 1000 |
| `ROOST_REMOTE_CPU` | GOMAXPROCS | 4 |
| `ROOST_REMOTE_WORKERS` | Nest short 池并发 | 64 |
| `ROOST_REMOTE_FAST_QUEUE` | short 池等待容量 | 4096 |
| `ROOST_REMOTE_IO_WORKERS` | Nest io 池并发 | 跟随 `ROOST_REMOTE_WORKERS` |
| `ROOST_REMOTE_SLOW_QUEUE` | io 池等待容量 | 64 |
| `ROOST_REMOTE_PROJECTION_WORKERS` | DataEngine 独立 Remote 投影并发。设 1 做串行对照 | 8 |
| `ROOST_REMOTE_WRITE_LIMIT` | 写入并发预算，正整数。调到 4096 这类大值时，`AsyncFinalizeCapacity` 要够用 | 不设时用正式默认值 128 |
| `ROOST_REMOTE_WAL_LIMIT` | WAL 记录数上限，正整数 | 不设时不限 |
| `ROOST_REMOTE_STAGE_METRICS=1` | 结果里加 Nest 阶段 metrics 和最多 32 个请求错误样本 | 关 |
| `ROOST_REMOTE_REQUEST_TIMEOUT` | 计时请求的超时，只用于区间核验的负对照 | 30s |
| `ROOST_REMOTE_HEAP_PROFILE_MINUTES` | 在这些分钟和结束时写 heap profile，例如 `5,10` | 关 |

Remote 负载不配置 long 池。变量名里的 FAST / SLOW 是旧池名，为了让复跑命令不变而保留，分别对应 short 池和 io 池。Nest 的三个池用 `NestOptionWithWorkerPools(short, long, io)` 配置，每个池的 QueueCap 是整池的等待容量，见 [Nest 三池](../docs/core/nest-await.md)。

### DataEngine 真实 Mongo 压测

```sh
source <隔离环境>/env.sh
bash scripts/perf/dataengine.sh
```

复用正式生成工程，缺省非 race，跑四种负载 × 三种策略 × 三轮。每轮逐文档校验并排空 WAL。

| 环境变量 | 作用 | 缺省 |
| --- | --- | --- |
| `ROOST_PERF_SHAPES` | 负载形状，可选 `single`、`dual`、`pair`、`hot`、`cold` | `single dual pair hot` |
| `ROOST_PERF_POLICIES` | 持久化策略 | `async strict pipelined` |
| `ROOST_PERF_REQUESTS` | 每个样本的请求数 | 1000 |
| `ROOST_PERF_WRITERS` | 并发数 | 32 |
| `ROOST_PERF_ENTITIES` | 实体数 | 128 |
| `ROOST_PERF_COUNT` | 轮数 | 3 |
| `ROOST_PERF_CPU` | GOMAXPROCS | 4 |
| `ROOST_PERF_RATE` | 每秒目标笔数，按节奏发送 | 不设时闭环突发 |
| `ROOST_PERF_LABEL` | 结果目录的标签 | 带时间戳 |

大积压恢复的用例在 `wiring/dataengine/backlog_integration_test.go`。设 `ROOST_DATAENGINE_IT_BACKLOG=1` 跑 100k WAL 单 DAO 恢复，再加 `ROOST_DATAENGINE_IT_BACKLOG_MULTI=1` 换成 10k Entity × 双 DAO。

### Nest 微基准和消息吞吐

```sh
bash scripts/perf/nest.sh
ROOST_PERF_BENCH=BenchmarkMixedShortIO bash scripts/perf/nest.sh
```

`nest.sh` 在 `framework/nest` 上跑 benchmark，不需要网络和数据库。`ROOST_PERF_BENCH` 选 benchmark，`ROOST_PERF_COUNT` 缺省 5，`ROOST_PERF_BENCHTIME` 缺省 1s，`ROOST_PERF_CPU` 缺省 4。`BenchmarkMixedShortIO` 是 short 池和 io 池的混合调度，其中 1% / 5% 的请求走 I/O 准备，用 500μs 等待模拟。

`nest-msg.sh` 测 Nest 消息吞吐。它编译 `scripts/perf/nest-msg`，每个样本起一个独立进程，参数原样传给这个程序。`ROOST_PERF_COUNT` 缺省 3。

### Sync

| 脚本 | 做什么 |
| --- | --- |
| `sync.sh` | `framework/sync/...` 的 CPU 和内存微基准，不需要 broker 和网络客户端。`ROOST_PERF_CPU` 缺省 1 |
| `sync-business.sh` | 从当前检出生成一个隔离 demo 测 Sync。`ROOST_SYNC_SCHEDULE=on_change` 测正式接线，缺省 `periodic` |
| `sync-aoi.sh` | 1000 / 10000 AOI 双进程负载，参数原样传给 `scripts/perf/sync-aoi` |

`sync-aoi.sh` 的常用参数：

| 参数 | 作用 |
| --- | --- |
| `-mode=periodic` / `-mode=on_change` | Sync 模式，缺省 `periodic` |
| `-nest` | 缺省 true，走正式 Nest 内存提交和 Interest 事实队列，业务输入每 50ms 一批。`-nest=false` 只用来和原来的独立 Sync 基线对比 |
| `-snapshot-objects`、`-snapshot-bytes`、`-snapshot-per-session` | 冷对象创建的预算，0 表示不限 |
| `-trace-capacity=262144` | 打开诊断，用固定内存的环形记录输出逐批的 `trace.jsonl` |

`ROOST_PERF_CPU` 缺省 0，由 Go 自己选择并发度。

### 诊断 Sync 长尾和恢复

先带 `-trace-capacity=262144` 跑一次 `sync-aoi.sh`，再对某个样本目录做离线分析：

```sh
python3 scripts/perf/sync-trace.py <sample-N目录>       # 输出 outlier-stages.json
python3 scripts/perf/sync-visibility.py <sample-N目录>  # 输出 visibility-latency.json
```

`sync-trace.py` 把 `client.json` 里最差的超标样本和 trace 关联起来。看结果时同时检查覆盖数和客户端省略的样本数。

`sync-visibility.py` 读客户端写的 `baseline-receipts.json`。每个连接最多记 4096 条 Create / Remove，汇总文件最多 1048576 条，省略数会单独报告。它区分新请求的首次可见、恢复初始集合的收到 / 取消 / 未完成，以及在途创建晚于取消到达的情况。

结果里的两个恢复字段：

| 字段 | 含义 |
| --- | --- |
| `recovery_admission_caught_up_ms` | 集中恢复后，服务端第一次采样到待快照订阅为零的时间。0 表示没观测到追平或没有发起恢复，按 `config` 区分 |
| `recovery_client_verified_ms` | 服务端待快照归零后，向恢复中的客户端发当前 Interest 集合检查点，客户端逐项核验完成的时间 |

## 采样覆盖率

```sh
scripts/gapmap.sh [--max N] [--group G] [pkg...]
```

按包回退断言，看测试是否真的会变红，结果写到 `gapmap-report.md`。它只出报告，不会因为发现问题而失败。`--max` 缺省 20。

`--group framework|infra|codegen|rest` 只取样一组，按目录前缀分，其余目录都归 rest。全量串行约 120 分钟，所以 `.github/workflows/nightly-gapmap.yml` 按四组并行，再用 `gapmap/merge.py` 把各组报告合成一份。缺组时 `merge.py` 会写明并以 1 退出。`gapmap/` 下另外两个部件是 `classscan.py` 和 `revertsample.py`。

## 检查文档链接

```sh
python3 scripts/check-doc-anchors.py            # 查 git 跟踪的全部 .md
python3 scripts/check-doc-anchors.py docs/core  # 只查指定路径
```

每个相对链接的目标文件必须存在。带 `#锚点` 且目标是 `.md` 时，锚点必须等于目标文件某个标题按 GitHub 规则生成的 slug。退出码 0 表示没有断链，1 表示有断链并逐条列出。

根包的 `TestTrackedMarkdownRelativeLinksResolve` 只查目标文件存在，不查锚点。改了[框架文档](../docs/README.md)之后手动跑这个脚本，要做到零断链。

## 限制

- `gapmap.sh` 会原地改源码，结束时用 `git checkout` 恢复跟踪文件，所以跟踪文件有未提交的修改时它拒绝运行，先提交或 stash。
- `remote.sh`、`test-remote-matrix.sh`、阶梯和 worker 对比脚本，以及带 `ROOST_REMOTE_FAULT` 的 `test-remote-generated.sh` 会独占隔离环境。别人持有 `remote-acceptance.lock` 时以退出码 2 拒绝，等对方跑完再来。
- SLG 真实模式也写共享的隔离环境，但不会自己拿锁。运行前先持有 `remote-acceptance.lock`，否则可能和别人的 Remote 验收互相干扰。
- `test-alliance-e2e.sh` 会断开 toxiproxy 的 Redis 代理，只能对 `mirror-local.sh up` 起的私有环境跑，不要指向共享的隔离环境。
- `mirror-local.sh` 拒绝把私有目录设成共享环境的目录，也拒绝端口偏移 0 和 1000。给它一个自己的目录和别的偏移。
- `nats-cluster.sh` 用私有端口，缺省从 29622 起。起之前确认这些端口没被占用，冲突时改 `ROOST_NATS_CLUSTER_PORT_BASE`。
- `test-mmorpg-cross-sid.sh` 不起停服务，也不改 Player 的 sid。双 sid 的 game-demo 要你先按 MMORPG 手册起好。
- 跑真实模式时，脚本只清理自己的临时工程和本次的唯一库，不会清理环境里的其他数据。
- 对比 Remote 容量时，要同时写明 short、io、投影三项并发，以及 CPU 和持久化策略，否则结果没法比较。
- 阶梯脚本的短测单点只说明那一档在那段时间里通过，要当上限用，先延长时间复验。
- `remote.sh` 会在结果目录的 `env.txt` 里记下 Remote 相关源码的摘要。Remote 协议改过之后，旧源码上跑出的长稳结果不能代替新的验收，要重跑。
- `dataengine.sh` 超载时只看 Request 返回的吞吐不够，要同时看排空时间和 WAL 积压。
- `BenchmarkMixedShortIO` 里 1% / 5% 是走 I/O 准备的请求比例，不能拿来推算 Entity 变化频率或真实数据库 TPS。
- Remote 的 CPU profile 和 trace 会影响计时，诊断结果要和不带 profile 的正式负载分开看。
- Sync 的诊断运行有额外的编码和文件输出，也会暂停输入发检查点，延迟数字不能和关闭诊断的门禁混用。
- `-snapshot-*` 预算只限制冷对象的创建，已有对象的 Full 更新不占额度，不能当作全部 Full 更新的带宽上限。
- `recovery_client_verified_ms` 是恢复完成时间的上界，不是第一次达到一致的精确时刻。
- 恢复诊断按单次 Hold / Ready 统计。多次重置或同一个 session ID 重开不会算作同一个恢复样本，取消也不算成功。
