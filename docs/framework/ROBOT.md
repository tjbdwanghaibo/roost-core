# Robot：功能验收与压测

`robot/` 是框架自带的客户端机器人：它用正式协议连上服务器，按场景登录、发业务请求、等推送，再出一份报告。你可以用它做功能 smoke、容量测试和长稳测试，也可以用它验证按玩法生成的工程。写机器人、读压测报告、跑玩法验收之前读这篇。

## 最短用法

生成的 game-demo 自带压测入口 `cmd/loadtest`：

```sh
# 功能 smoke：20 个机器人，每秒加 2 个，结果写进 smoke.json
go run ./cmd/loadtest -count 20 -ramp-step 2 -ramp-interval 1s -report smoke.json

# 容量：每秒 10 个新场景，最多 100 个同时在途，跑 1 分钟
go run ./cmd/loadtest -executor arrival-rate -rate 10 -max-concurrent 100 -duration 1m -seed 42 -report capacity.json
```

账号、NATS 和服务器相关的参数和原来一样。默认的复合场景包含匹配等待、Saga 和战斗，它反映的是这一整段业务，不是普通 Nest 消息的负载。要测业务稳定态，写你自己的 scenario。

容量入口默认带门槛 `drop_rate=0`：压测端自己欠载时，这次运行判为不通过。

## 分层与接入

Robot 分五层：transport → session → action/scenario → runner → loadtest。`game-demo/cmd/loadtest` 是一个完整的应用入口。按玩法生成的工程保留自己的业务步骤、PB 和断言。

在你的工程里直接用 `robot/`。不要复制 demo 的连接实现，也不要把直接调用 Nest 的测试夹具当成客户端压测。

CLI、夹具和运行库要来自同一个版本。新的生成物不能搭配旧的运行库。

## Gate Dual 接入

新增 `transport.PlayerDualType` 与 `transport.DialPlayerDual`；Runner 用 `robot.RegisterPlayerDualDialer` 注册。`Config.Dual.ServerPublicKey` 固定服务端公钥，`Mode` 可选 `dualconn.TCP` / `UDP` / `Hybrid`，省略为 Hybrid。`Endpoint` 指向 Dual 端口；票据、AuthPacket、PB、场景与请求/推送映射沿用 `PlayerConn`。

Hybrid 从 UDP 接管到原 TCP 不触发 Robot 的业务重连。配置示例与真实 Gate 故障注入见 [双链路手册](GATE-DUAL-TRANSPORT.md)和 `scripts/test-gate-dual.sh`。当前不提供 Dual 的 `Traffic` socket 字节统计：RS 逻辑字节不等于 KCP、加密、探活和重传后的实际带宽，需另外采集 OS 网络指标。

## 生成协议表

工程里有业务协议时，`roost generate` 会同时生成 `loadtest/protocol/registry_gen.go`。用法：

1. 用 `protocol.NewRegistry(nil)` 建一张空表。
2. 在这张表上调用生成的 `RegisterDefaults`。表里是正式的 PB、消息 ID 和逐消息编解码器，不需要 JSON 兜底。
3. 用 `action.RegisterCall` 注册调用。它会复用表里已经注册好的编解码器，有显式 codec 就不再要求兜底 codec。

没有 PB 定义，就没有业务 Robot 协议表。工程能编译通过，不等于网络已经接好。不要为了“每类都有 Robot”发一个没有业务效果的 ping。先准备好玩法定义、鉴权身份和服务器端点，再补请求、响应和最终数据断言。

## 连接嵌入 TCP 和独立 Gate

`transport.PlayerTCPType`（值为 `player-tcp`）同时用于嵌入 TCP 和独立 Gate，走公共的 RS v2 协议。demo 的 playertcp 只是委托给它。

握手首包用 `transport.AuthPacket(token)` 构造。每次调用都会带一个新的连接代号（`NextConnectionGeneration`），每次连接、包括重连，都要重新调用。Game 在玩家换 Gate 时靠这个代号认出迟到的旧握手。所以 AuthProvider 不要缓存同一个包反复用。信封格式见 [client/README](../../client/README.md) 的“鉴权首包的连接代号”一节，Game 侧的处理见 [GATEWAY](GATEWAY.md) 的“绑定与请求结果”一节。

连接上的几条规则：

- 握手、通知、请求共用一个递增的线序列。
- 推送用 FlagPush 区分，不会被序号相同的请求吞掉。
- 请求完整写出后，等应答超时就释放关联，之后迟到的响应直接丢弃。
- 发送阶段超时会关闭连接，避免半帧被复用，也避免阻塞的写在后台越积越多。
- 序列用尽，或者关联表达到 4096 条，连接会关闭，关联表不会无限增长。

## 选择测试口径

| 用途 | 配置与断言 | 注意 |
| --- | --- | --- |
| 功能 smoke | pool 执行器；固定人数与种子，完成登录、业务、Sync/Lockstep、重连和最终数据检查 | 请求成功但没有数据断言，说明不了业务正确 |
| 容量 | arrival-rate 执行器；固定场景到达率、显式 MaxConcurrent，逐档上升 | Rate 是每秒新机器人数，也就是每秒整段场景数，和消息 TPS、Nest TPS、Remote TPS 都不是一回事 |
| 长稳 | looping 或分阶段负载；限时，记录资源、水位、错误和退出 | 短测替代不了长稳；反复读取同一个幂等回执不算持续的业务写入 |

容量和长稳测试结束时也要断言最终数据状态。

## 控制场景的执行

looping 执行器每一轮都会重建 Context 和会话，从头执行整段场景，并不会保持同一次登录。要验证长连接稳定态，在一个场景里 connect 一次，再用 Loop 驱动业务步骤。

Runner 的启动和停止：

- arrival-rate 在启动机器人前先占并发名额，按绝对时间记录欠载。
- 某个机器人分配身份失败时，Runner 先取消已经在跑的机器人，再等它们退出。
- 停止时会取消在途请求，等机器人清理完。Stop 会等 Run 真正结束。
- 被取消的场景单独计数，结果未知的不会算成功。
- 一个 Runner 只能运行一次，重新运行要新建实例。

## 读报告

loadtest Manager 的 JSON 和 Markdown 报告会带上下面所有字段。生成工程的 `cmd/robot` 也会输出请求和流量字段。

### 机器人与场景计数

| 字段 | 含义 |
| --- | --- |
| `scheduled` | 应投递的机器人数 |
| `started` | 实际启动的机器人数 |
| `dropped_capacity` | 因达到本机并发上限没有启动 |
| `dropped_schedule` | 调度错过的时间槽 |
| `launch_failed` | 身份分配失败 |
| `success` / `failure` / `canceled` | 场景执行结果 |
| `online` / `peak_online` | 机器人实例数 |
| `error_rate` | 失败率，分母是已完成的场景 |
| `drop_rate` | 丢弃率，分母是 `scheduled` |

计数之间的关系：

- 排空后 `scheduled` = `started` + 三项未启动计数。
- 过期的时间槽不会集中补发成一波突发负载。
- looping 会重复执行场景，所以 `success`、`failure`、`canceled` 之和不能和 `started` 比。
- 取消、丢拍和失败要分开看。

### 门槛指标

| 指标 | 含义 |
| --- | --- |
| `error_rate` | 同上表 |
| `drop_rate` | 同上表 |
| `p50` / `p90` / `p95` / `p99` | 成功场景的整场景耗时分位数 |
| `p50_excluding:<组>` … `p99_excluding:<组>` | 成功场景耗时减去它在该组步骤上花的时间，组的定义见下文“步骤组” |

门槛的判定规则：

- 零样本的门槛判为失败。
- `_excluding` 一次只除去一个组。场景里没有这个组的步骤时，它等于整场景耗时。Runner 不提供组报告时按零样本判失败。
- `_excluding` 适合“这一类操作只看成败、不卡延迟”的情况。组内步骤失败照样让场景失败、计入 `error_rate`，组自己花的时间只在 `groups` 里报告。
- `quantiles_ms` 保留小数毫秒，门槛比较前不会截断成整数毫秒。
- 场景耗时包含等待和多个请求，不能把场景 p99 说成网络包延迟或 Sync 延迟。逐消息的 `robot.session.call` 统计需要监控系统采集。

### 运行环境和 Robot 进程资源

`config` / `environment` 记录 executor、rate、并发、seed、ramp/stages、Go 版本、GOMAXPROCS 和构建版本，不包含票据和 transport headers。用本地 replace 运行时，另外保留检出的源码，光留一个版本标签不够。

`robot_resources` 只是 Robot 进程自己的资源：CPU 时间和单核百分比、进程生命期内的 RSS 高水位、每秒采样一次的堆和 goroutine 峰值。

- 短于一秒的峰值可能采不到。
- macOS 和 Linux 有 CPU 和 RSS，其他平台标为 unavailable。
- 它不是服务器监控。服务端的 CPU、内存、磁盘和网络要由部署侧的监控单独采集。

### 请求与流量

公共 Runner 自己持有 `session.Recorder` 和 TCP `Traffic`。同一次运行里所有机器人和重连都累计在一起，新的 Runner 从零开始。可以直接用 `MessageReport()` 和 `TrafficReport()` 读取。自定义 Runner 没实现报告接口时，报告里省略这些字段，不会用零值顶替。

`requests.messages` 按请求消息 ID 统计：

| 字段 | 含义 |
| --- | --- |
| `started` | 实际进入 Call 的次数，不是计划发送的次数 |
| `sent` | 发送阶段确认完整写出的次数；写出了不代表服务端已经执行 |
| `completed` | 已出结果的次数 |
| `ok` | 协议成功 |
| `rejected` | 业务拒绝 |
| `timeout` | 超时 |
| `canceled` | 取消 |
| `errors` | 其他错误，包括响应校验错误 |
| `inflight` | 在途 |

排空后 `started` = `completed`，`completed` = `ok` + `rejected` + `timeout` + `canceled` + `errors`。

区分业务成功和业务拒绝：

- `Call` 的 ok 只说明协议成功。业务请求用 `CallChecked`，传一个校验函数。
- 校验函数返回 `session.ErrRejected` 时计入 rejected，返回其他错误计入 errors。生成的玩法已经接好这种校验。
- rejected 只是对业务回执的分类。结果未知的提交不能当成确定没执行，也不能凭它盲目重试。

延迟分位数：

- 每个消息 ID 的 p50/p95/p99 覆盖所有已完成的结果，从进入 Call 一直算到响应解码和业务校验结束。它不是服务器排队耗时，也不是 Sync 端到端延迟。
- 用固定的指数桶取上界，相邻桶相差约 9%，上界裁到实测 max。max 保留实际值。
- 最多 256 个常规消息系列，更多的 ID 汇总到 overflow。
- 最多保留 32 条最慢样本，每条只有消息 ID、结果和耗时，不存身份、票据或载荷。

`request_ok_per_second` = ok 总数 / 整次运行的秒数。分母包含登录、重连和场景里的其他等待，所以它不是只采活跃阶段的峰值 TPS，也不是资产写入成功的 TPS。

流量统计：

- `traffic.socket_read_bytes` / `traffic.socket_written_bytes` 在 TCP socket 每次实际读写返回时累计，包含 RS 包头、握手、迟到的应答和部分写入，不含 TCP/IP 头和重传。
- `measured_connections` 是接入了计数的连接数。
- 默认 TCP 和 player-tcp 有计数。WS、直接用 KCP 或自定义传输没有接，它们的 0 不代表没有流量。

### 步骤耗时

`steps` 是逐步计时，用来看整场景的时间花在了哪一步。

- YAML 场景的每个顶层步骤自动计时。根节点不是 sequence 时，整棵树算一步。
- 步骤名是两位序号加子树摘要，例如 `08 retry(wait 250ms,mailbox_list)`，所以按名字排序就是场景顺序。
- 代码搭的场景用 `scenario.Step(name, node)` 自己命名。
- 嵌套的 Step 各记一份，内层的 wait 和 retry 同时计入外层。
- 最多 256 个步骤名，更多的汇总到 `(overflow)`。
- 步骤耗时 = 请求往返 + 场景等待 + 机器人本地处理，不是服务端排队时间。

每个步骤的字段：

| 字段 | 含义 |
| --- | --- |
| `samples` / `ok` / `failed` | 执行次数、成功次数、失败次数 |
| `mean_ms` / `p50_ms` / `p95_ms` / `max_ms` | 耗时，含失败样本，桶精度同上 |
| `wait_mean_ms` | 场景 `wait` 节点睡掉的时间。动作内部的等待（如 `wait_push` 的超时）不算在这里，只算在步骤耗时里 |
| `retry_attempts_avg` / `retry_attempts_max` | 步骤内 Retry 实际执行子节点的次数，一次成功为 1，没有 Retry 为 0 |
| `group` | 步骤所属的组 |

### 步骤组

`groups` 按步骤组汇总，配合 `_excluding` 门槛使用。

给步骤分组：

- YAML 场景在顶层步骤上写 `group: <组名>`。只能写在顶层步骤上，写在别处会报错。组名会去掉首尾空白并转成小写。
- 代码搭的场景用 `scenario.StepInGroup(group, name, node)`。
- `Runner.GroupReport(include...)` 可以直接读取。点了名但没出现的组也会返回，组内时间为 0，除去组后的时间等于整场景。

每个组的字段：

| 字段 | 含义 |
| --- | --- |
| `scenarios` | 成功场景数，也就是分位数的样本数 |
| `steps` / `steps_failed` | 该组步骤的执行次数和失败次数，包含失败的场景 |
| `group_ms` | 每个成功场景在该组步骤上的时间合计 |
| `excluding_ms` | 场景时间减去组内时间 |

`group_ms` 和 `excluding_ms` 都有 `mean_ms` / `p50_ms` / `p90_ms` / `p95_ms` / `p99_ms` / `max_ms`。

统计口径：

- 只算成功场景，和整场景的 `quantiles_ms` 用同一个耗时值。
- 每个成功场景对每个已知的组都记一个样本，没跑这个组的记 0。
- 同组嵌套只按最外层算一次。
- `Parallel` 里并行的同组步骤各记各的，所以组时间可能超过墙钟时间，`excluding_ms` 最小截到 0。
- 分位数用和 `steps` 相同的约 9% 指数桶取上界，整场景的 `quantiles_ms` 用 obs 直方图，同一批数据两者可能差一个桶。
- 最多 32 个组，更多的汇总到 `(overflow)`。

game-demo 把 saga 状态轮询的步骤标成 `saga` 组。`-max-p95`（缺省 16s）判的是 `p95_excluding:saga`；传 `-p95-exclude-group ''` 改回判整场景的 `p95`。

返回的历史报告会深拷贝可变字段，调用方整理表格时不会改到保留下来的报告。拒绝、取消和超时不会混进成功吞吐。

## 观测 Sync 延迟

`SyncProbe` 统计 Full、Delta、Remove 三类同步的端到端延迟，并保留最慢的 32 个样本。

接入步骤：

1. 每次运行新建一个 `robot.NewSyncProbe(maxPending)`，用 `runner.WithSyncProbe(probe)` 装配。不要跨 Runner 复用。
2. 业务代码从 `robot.Context.Config.SyncProbe` 拿到同一个实例。直接驱动 Session 的夹具也可以单独使用它。
3. 发请求前调用 `Expect(SyncKey, time.Now(), timeout)`。
4. 成功应用同步、核对完业务状态后调用 `Observe(key, appliedAt)`。
5. 断线时调用 `CancelConnection`。

关联号和连接号的要求：

- 关联号由场景分配。
- Connection 在整次运行里唯一，重连时换新代号。不要用每个机器人自己的 1、2，那样会和别的机器人撞号。
- 多个 setter 或 handler 的改动可能合成一帧，版本号有跳跃不代表丢包。
- 起点和终点必须在同一个时钟域。

报告按 full / delta / remove 分别给出 expected、received、timed_out、canceled、pending 和 P50/P95/P99/max。

- 分位数是固定直方图桶的上界，粒度约 9%，最高不超过实测 max。它不是保留全部样本后的精确排序。
- 空样本不算通过。
- 控制面的 JSON / Markdown 报告保存独立副本。
- 待确认的条目有上限，超过的计入 capacity_rejected。重复或迟到的计入 unmatched。

服务端的队列情况要由场景读取 Nest Stats，请求 RT 替代不了。

## 跑 13 类玩法验收

```sh
python3 scripts/test-genres-generated.py --out /tmp/roost-genres-acceptance
```

输出目录必须是新的。脚本对每类玩法：

1. 生成一个独立工程，执行离线玩法断言。
2. 换成自定义 module，重新生成，做 build、vet、ID 和漂移检查。
3. 重新执行原先通过的场景，开 race，不允许意外 skip。

工程、原始日志和 JSON 汇总都保留在输出目录。某一类失败时继续跑下一类，最后以非零退出。脚本不会隐式打开 REAL 模式，也不会打印服务凭据。

### 各玩法的业务步骤

| 玩法 | 目录名 | 实际业务步骤 |
| --- | --- | --- |
| SLG | `slg` | 建造、研究、服务器完成建造和行军、重试不重复扣费 |
| MOBA | `moba` | KCP 帧同步对局到基地摧毁，服务器结算，客户端核对结算结果，见下文 |
| MMORPG | `mmorpg` | 双方转账、战斗击杀、拾取和任务奖励只结算一次 |
| 卡牌 RPG | `card-rpg` | 抽卡、开战、服务器敌方回合、胜利领奖及重连重试 |
| 塔防 | `tower-defense` | 四人建塔和准备、服务器推进三波、全员领奖及重试 |
| 生存撤离 | `survival-extraction` | 移动采集、返回撤离、服务器封存清单、兑付及重试 |
| 合成 | `merge-casual` | 移动、合成、出售及重试；这是经济循环，没有整局胜负 |
| 放置 | `idle-sim` | 双工坊生产、服务器推进时间、收取、订单结算及重试 |
| 自走棋 | `auto-chess` | 买卖、服务器推进终局、八席按排名领奖及重试 |
| 派对房间 | `party-room` | 抢星、期限结算、双方领奖及重试 |
| 回合 PvP | `turn-pvp` | 双人交替攻击至终态、终态和非成员请求被拒、重连重试 |
| 合作 Roguelike | `coop-roguelike` | 两人投票打完三关、各自领奖、重试和重复领奖被拒，见下文 |
| 异步社交经营 | `social-sim` | 种植、好友帮助、提前或越权收获被拒、到期收获及重试 |

客户端动作都经过 TCP。可信的定时推进和敌方行动由服务器测试驱动，不提供让客户端直接结算的接口。鉴权和提交器仍是测试替身。

回合 PvP、合作 Roguelike、异步社交经营这三类生成自己的 `cmd/robot`、业务 PB 和正式的 TCP → Sender 接线。另外九类的接法见下一节，MOBA 见“MOBA”一节。

测试里的几条约定：

- 网络回包替代不了实体锁。测试读取 DAO 也通过 Nest 本地执行并取锁，由公共快照 helper 复制数据，解析和断言留在测试 goroutine 里。
- 业务时钟用原子值推进。
- 玩家身份只取鉴权 Session，不接受客户端指定操作者。业务时间、卡池规则和奖励都不由请求控制。
- TCP 重连测试沿用原有的业务 epoch。真实登录会让 epoch 变化，这时先恢复视图再构造命令。

### 给九类状态玩法接 Robot

SLG、MMORPG、卡牌 RPG、塔防、生存撤离、合成、放置、自走棋、派对房间这九类使用 `loadtest.Commands`。手工生成时，要在正式 `roost generate` 之前先装 Robot 文件：

```sh
python3 scripts/testdata/robot-common/install.py <repo> <project> <genre>
```

`<genre>` 用上表的目录名。仓库里各玩法的生成脚本已经包含这一步。

生成的 `cmd/robot` 这样跑：

```sh
# 票据放在环境变量 ROOST_ROBOT_TICKET
go run ./cmd/robot -steps <file> -endpoint <addr>
```

- `-steps` 必须传实际的业务步骤。配置文件是 JSON，线上的业务载荷仍是生成的 PB。具体字段见工程里的 `loadtest/README.md`、PB 定义和网络测试。
- 宿主要自己装配 Dispatcher、真实鉴权和实体初始化。生成的骨架不会自动变成一个可玩的服务器。

### MOBA

MOBA 生成 `loadtest.NewBattleBot` 和 `BattleSink`，内部复用公共的 `robot.LockstepBot`。Lockstep 是帧协议，不走业务 PB，也不经过 `session.Call`。

端到端用例 `TestMOBAKCPRobotMatchSettlementAndClientResult` 跑的流程：

1. 两名客户端走真实 KCP，连续丢弃六帧广播，再靠可靠通道追帧。
2. 攻塔输入只读客户端自己的模拟状态，一直跑到基地被摧毁。两个客户端的模拟摘要和服务器的参考模拟一致。
3. 服务器根据终态调用正式的 Nest 幂等结算两次。
4. 服务器经可靠通道用 RS/PB 给每个客户端发 `BattleResult`，里面是这名客户端自己的金币和胜负次数。
5. 客户端确认胜者只得到一次 10 金币和一胜，败者只多一负。

输入按外部节拍发送。追历史帧时不补发过期的输入。服务端的初始化、结算和奖励都由可信端完成，没有让客户端自报胜负或奖励的 API。

### 合作 Roguelike 整局

合作 Roguelike 的整局用例用两个 TCP Robot 依次完成：

1. 三次双人投票，打完三关。
2. 各自领奖。
3. 用相同的请求重试。
4. 重新鉴权连接后再重试。
5. 用新请求重复领奖，被拒绝。

客户端通过 `CoopView` PB 查询核对 Stage=3、Revision=8、双方各增加 10 金币。这个视图由正式 Nest 同时读取 Room 和 Player，先检查成员身份，只公开本人余额和下一个命令序号，不会泄漏随机种子或其他成员的回执。用例还用一个**存在但不在名单里**的玩家验证查询和领奖都会被拒绝。

生成的合作工程，`cmd/robot` 默认跑整局：

```sh
# 两份票据来自业务登录，房间已由宿主分配，双方都已 RoomJoin 入座。
# -epoch / -peer-epoch 是两人 RoomJoin 拿到的当前席位代际，必填。
# 环境变量：ROOST_ROBOT_TICKET、ROOST_ROBOT_PEER_TICKET
go run ./cmd/robot -endpoint 127.0.0.1:7000 -room <新房间ID> -epoch <代际> -peer-epoch <对方代际> -timeout 30s
```

- 宿主装配 `scenarionet.CoopDispatch`，账号和房间路由要自己提供。
- 每次运行用新的房间和对应的身份。不要拿已经结算的存档反复刷吞吐。
- `loadtest.Coop` 的一个场景对应两个客户端，场景数不等于客户端人数。
- 两端关闭连接后退出。目前没有销毁房间的协议。

### game-demo 的 turn 场景

game-demo 的 `turn` 场景使用正式的 account 登录，经 matchmaking/matchroom 开房。两个机器人各控制一条真实连接，完成四个回合，每一步都用相同序号重试，中途断线重登并由 Room Epoch 接管，最后重放终态回执。

`make dev-smoke` 依次跑 demo、alliance_offline_join 和 turn，每个场景 2 个机器人。`scripts/test-demo-turn.sh` 实跑这个目标，并追加一轮独立 Gate 的 turn。

正式配方的 SIGKILL 恢复，以及 Room 上 turn 的 `TurnDeadline` 持久定时器恢复，见 [SESSION-GENRES](SESSION-GENRES.md) 的“回合 PvP 真实档”一节。

## 跑真实 Gate 混合负载

`scripts/perf/gate-mixed.sh` 跑的链路是：真实 account/Redis/NATS → TCP Gate → PB/Nest → strict WAL/Mongo → PB EntitySync，上面叠加正式的 10Hz heartbeat，其中 5% 的心跳会修改数据。

| 环境变量 | 作用 | 默认 |
| --- | --- | --- |
| `ROOST_DATAENGINE_IT_MONGO_URI` | 隔离的 Mongo 副本集地址 | 必填 |
| `ROOST_DATAENGINE_IT_REDIS_ADDR` | 隔离的 Redis 地址 | 必填 |
| `ROOST_DATAENGINE_IT_NATS_URL` | 隔离的 NATS 地址 | 必填 |
| `ROOST_GATE_LOAD_SECONDS` | 运行时长，秒，范围 3..120 | 30 |
| `ROOST_GATE_LOAD_RATE` | 每秒请求数，范围 1..10000，可以改成别的档位做对照 | 100 |
| `ROOST_PERF_CPU` | GOMAXPROCS；0 表示不限定 | 0 |
| `ROOST_PERF_LABEL` | 输出目录名，只能用字母、数字、`_` 和 `-`；目录已存在时脚本退出 | 按时间生成 |

脚本使用你已经启动的服务，不会启动或停止任何共享服务。

目前只有一个账号和一个共享 World，所以这是持久化热点诊断，不是 MMO 容量测试。

报告内容：

- Sync 三类延迟、请求和字节、Nest 排队累计和最大值、WAL 和投影的排空、进程资源。
- 丢拍不会被隐去，`drop_reasons` 按原因分开，各项之和等于 Dropped。
- `drop_events` 保留前 256 次丢拍的现场。
- `load_timers` 给出负载区间内 Nest、WAL fsync 和 Gate 分发的计时均值。
- 最后额外一笔排空事务不计入测量 TPS。
- `verified` 只表示数据一致性断言通过，替代不了负载和 P99 门槛。

`drop_reasons` 的取值：

| 原因 | 含义 |
| --- | --- |
| `client_beat_lag` | 压测端的定时器醒晚了 |
| `deadline_expired` | 上一笔往返拖过间隔，且 Robot 请求超时。请求超时会直接让测试失败，所以通过的报告里这一项为 0 |
| `admission_reject` | 上一笔往返拖过间隔，且 Nest 准入拒绝 |
| `heartbeat_skipped_beat` | 上一笔往返拖过间隔，且 heartbeat 跳拍 |
| `slow_round_trip` | 上一笔往返拖过间隔，没有上述服务端信号 |

上一笔往返拖过间隔时，按表中从上到下的顺序取第一个出现的服务端信号。

客户端和服务端在同一个进程里，CPU 和 RSS 拆不出独立的服务器值，也不包含 Mongo、NATS、Redis 的进程资源。

这条链路里关闭后重复投影和 DAO 冷水合的检查，不等于进程被 SIGKILL 后的恢复。

## 其他基准与恢复测试

`scripts/perf/sync-business.sh` 是 Sync 业务基准。它按现行的 pusher 契约接线，在 Nest Guard 内调用 `QueueMove`，用生成的 `clientsync.DecodeFields` 解码 PB DAO。2 tick 的单人冒烟只能说明入口能跑，不构成容量结论。

MMORPG 的真实持久化恢复测试：

```sh
ROOST_MMORPG_REAL=1 ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh
```

`ROOST_MMORPG_REAL=1` 需要用 `ROOST_DATAENGINE_IT_MONGO_URI` 提供隔离的 Mongo 副本集。它用正式生成的消费工程，跑三个进程的持久化和恢复。SIGKILL 时留有未投影的 strict WAL，交易托管、战斗奖励、Buff 和复活定时器在冷加载后恢复，第三个进程重试时不会重复发奖励或退款。脚本失败时总会保留生成的工程，`ROOST_MMORPG_KEEP=1` 让它成功时也保留。

生成的 game-demo 的 C# / C++ 客户端和真实账号、Gate、存储的联合测试，见 [GATEWAY](GATEWAY.md) 的“真实账号、Gate 与存储联合验收”一节。

## 自己跑测试

```sh
go test -race ./robot/...
go vet ./robot/...
go test ./...
go test ./codegen/internal/roost -run '^TestDemoTemplateGeneratesABuildableWritePath$'
python3 scripts/test-genres-generated.py --out <新目录>
```

原始日志留在你指定的输出目录。

## 限制

- 13 类玩法用的鉴权和提交器是测试替身。各玩法的真实账号重登、Sync 和持久存储组合要分别验收，不能从通用 game-demo 的结果推导。
- 合作 Roguelike 和 MOBA 两个整局样板没有串上账号服务、动态匹配、完整的业务重登、EntitySync 或真实 WAL/Mongo。
- 合作 Roguelike 用 PB 查询视图核对结果，不能当成 EntitySync 推送的验收。
- MOBA 的 KCP 绑定用的是固定会话和测试密钥，不是正式账号登录。它的帧不走 `session.Call`，TCP 请求报告里看不到它的 KCP 流量。
- 响应 Code=0/1 只区分业务成功和拒绝。详细的错误分类和结果未知时的重试策略要业务自己补。
- 拒绝用例只用了不存在的玩家，没有覆盖所有成员越权组合。
- MMORPG 的真实恢复测试验证的是持久状态和驱动，不覆盖 Gate、账号、游戏三服务一起崩溃后的恢复。
- game-demo 的 turn 场景和回合 PvP 的恢复测试推不出跨机接管或容量结论。
- 内置资源采样只覆盖 Robot 进程，服务端资源要靠部署侧监控。
- 磁盘耗尽、依赖断连和主从切换、停机排空、权限隔离、备份恢复，以及原生客户端在各平台和引擎里的集成，要在目标 Linux 和部署规模上另行验证。本机的功能测试结果不能作为这些项的放行依据。
- 压测要上线前，还需要用接了真实账号、Gate、Nest、WAL/Mongo、Remote/Saga 的生成工程跑恢复和混合负载，分别记录 Sync 全量、增量、删除和 Lockstep。少量 Saga 业务不改变普通消息和 heartbeat 的验证权重。
- 升级时不保证兼容旧协议、旧 DAO 或旧 WAL。需要保留的数据要自己保护，框架不会自动清理用户数据库。
