# Gate、Nest 与 Block AOI 性能验证

这份报告测的是一条完整的游戏链路：模拟客户端经 TCP 连 Gate，业务消息经 NATS 进入 Game 的 Nest 执行，实体 heartbeat 在 Game 内投递，实体变化再由 Sync 按 AOI 推回客户端。它回答这条链路在 1000 玩家、10000 实体下能不能稳定跑满 15 分钟，以及在什么配置下会失败。评估 Gate 加 AOI 场景的承载、或者要复跑这组负载时读它；复跑命令见“复跑”。

## 结果一览

常规档（1Hz 心跳、1% 实体变化）在 4 个快 worker、`GOMAXPROCS=4` 下完整跑满 15 分钟并通过。重档（10Hz、5%）在同样的并行度下 15 分钟失败，改成快 8、慢 8、`GOMAXPROCS=0` 后跑满过 15 分钟。复验时这个配置失败过两次，Nest 自动抓全栈的 STW 放大了 Gate 超时，移除自动抓栈后再次通过。后来一次 4 并行度的 30 分钟复测也通过了，但只有一个样本。所有数据来自一台 Apple M5，Gate、Game 和客户端在同一个 Go 进程里，结论不能直接外推到 Linux 服务器或跨机部署。

| 测量 | 测量日期 | 配置 | 结果 |
| --- | --- | --- | --- |
| Block AOI 改前，常规 1Hz / 1%，15 分钟 | 2026-10-09 | 快 worker 4，`GOMAXPROCS=4` | 完整 900 秒，计数和最终值正确；当时的计划时延口径有缺陷 |
| Block AOI 改前，重档 10Hz / 5%，15 分钟 | 2026-10-09 | 同上 | 两次分别在约 23 秒、35.432 秒失败 |
| Block AOI 改后，常规 1Hz / 1%，15 分钟 | 2026-10-09 | 快 worker 4，`GOMAXPROCS=4`，快等待 65536 | 全部通过 |
| Block AOI 改后，重档 10Hz / 5%，15 分钟 | 2026-10-09 | 同上 | 802.9190305 秒首错，失败 |
| 重档，15 分钟 | 2026-10-10 | 快 8、慢 8，`GOMAXPROCS=0`（本机实际 10） | 全部通过 |
| 重档复验，15 分钟 | 2026-10-12 | 同上 | 先后在约 6 分钟、12 分 25 秒失败；移除 Nest 自动抓全栈后完整通过 |
| 重档，30 分钟 | 2026-10-15 | short worker 4（即快 worker） | 跑满 1800 秒通过 |

各次测量的细节按时间顺序写在后面。

## 测试环境与负载

所有样本的共同条件：

- 机器：Apple M5，macOS arm64，Go1.27.0。
- 进程：Gate、Game 和测试客户端共享同一个 Go 进程。broker 是本机上独立的私有 NATS 进程，走真实 loopback TCP。2026-10-09 改后样本用的是 NATS 2.14.5。
- 规模：1000 玩家、10000 Entity，每玩家每秒 10 条业务消息，全部 Entity 挂 heartbeat。
- AOI：每个玩家最多看到 49 个实体加自己，实际可见集合约 26～50。Block AOI 改后和之后的样本 Sync 策略为 on_change。
- 变化：每轮按 `(实体序号+轮次)%100` 选变化的实体。玩家在地图前部，每次变化同时移动 AOI。

客户端会真实解码 Sync，测试结束时比较 AOI 最终可见集合和 DAO 值。

## 延迟怎么算

- Sync 交付延迟只统计已有订阅的 delta。新进入 AOI 时下发的全量可能带着很久以前的状态，它的年龄不是这次变化的交付延迟，所以不计入。全量和删除仍参与最终可见集合和数值校验。
- 计划输入指标从负载计划投递的时刻算起，handler 开始执行后的指标不能替代它。不同起点的长尾都保留。
- 业务、heartbeat 和 Gate 往返的分位数每 16 次完成采样一次。>50ms 条数和 max 覆盖全部完成事件。所以不能拿 Over50MS 除以直方图的 Samples 去算比例。
- 累计分配是客户端、Gate、Game 整个进程的累计值，不是常驻内存。

### 单调时钟偏移

同进程的客户端、Game 和 Sync 测量统一用进程单调时钟原点的偏移。偏移值经真实 TCP 和 NATS 传过去，在对端还原。生产 Budget 的跨机墙钟协议没有改。

测出负延迟会单独计数，并让验收失败。结果附录记录测试末尾墙钟相对单调钟的漂移。

这个办法只适用于同进程夹具。跨进程测量要么独立校准时钟，要么用客户端往返指标。

早期样本的时间戳用 `UnixNano`，跨 TCP 后丢掉了单调时间分量，负数被夹成零且没有计数。“Block AOI 改前”的 15 分钟常规档就受此影响，见下文。

## 复跑

先启动一个私有 loopback NATS，然后运行：

```bash
ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:<端口> \
ROOST_PERF_LABEL=<新标签> \
ROOST_PERF_COUNT=1 ROOST_PERF_CPU=4 \
ROOST_NEST_GAME_SHORT_WORKERS=4 ROOST_NEST_GAME_SHORT_QUEUE=65536 \
ROOST_NEST_GAME_PLAYERS=1000 ROOST_NEST_GAME_ENTITIES=10000 ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 \
ROOST_NEST_GAME_GATE=1 ROOST_NEST_GAME_SYNC=1 \
ROOST_NEST_GAME_DURATION=15m ROOST_NEST_GAME_HZ=1 ROOST_NEST_GAME_DIRTY=1 \
ROOST_NEST_GAME_RACE=0 ROOST_NEST_GAME_PROFILE=0 \
bash scripts/perf/nest-game.sh
```

重档把 `ROOST_NEST_GAME_HZ` 和 `ROOST_NEST_GAME_DIRTY` 改成 `10` 和 `5`。复现 2026-10-10 的配置，再设 `ROOST_PERF_CPU=0`、`ROOST_NEST_GAME_SHORT_WORKERS=8`、`ROOST_NEST_GAME_IO_WORKERS=8`。

每轮用一个新的 `ROOST_PERF_LABEL`，结果目录已存在时脚本会拒绝运行。脚本结束时打印结果目录，里面有 `env.txt`、每个样本的 JSON 和日志。实际时长和参数以 `env.txt` 为准，不要从标签去猜。本报告的原始数据没有随仓库发布。

运行环境要允许 loopback 连接。沙箱拒绝 loopback 时连接阶段就会失败，这不算性能失败。

| 变量 | 作用 | 夹具默认值 | 本报告用值 |
| --- | --- | --- | --- |
| `ROOST_DATAENGINE_IT_NATS_URL` | 私有 NATS 地址，`ROOST_NEST_GAME_GATE=1` 时必填 | 无 | 私有 loopback broker |
| `ROOST_PERF_LABEL` | 结果目录标签 | `game-<时间>` | 每轮一个新标签 |
| `ROOST_PERF_COUNT` | 样本数 | 3 | 1 |
| `ROOST_PERF_CPU` | 设给测试进程的 `GOMAXPROCS` | 4 | 4；2026-10-10、2026-10-12 的重档为 0 |
| `ROOST_NEST_GAME_SHORT_WORKERS` | 快池（现名 short 池）worker 数 | 4 | 4 或 8 |
| `ROOST_NEST_GAME_SHORT_QUEUE` | 快池共享等待容量 | 65536 | Block AOI 改后起为 65536 |
| `ROOST_NEST_GAME_IO_WORKERS` | 慢池（现名 io 池）worker 数 | 32 | 2026-10-10、2026-10-12 为 8 |
| `ROOST_NEST_GAME_PLAYERS` | 玩家数 | 1000 | 1000 |
| `ROOST_NEST_GAME_ENTITIES` | Entity 数 | 10000 | 10000 |
| `ROOST_NEST_GAME_MESSAGES_PER_PLAYER` | 每玩家每秒业务消息数 | 10 | 10 |
| `ROOST_NEST_GAME_GATE` | 1 = 业务经 TCP → Gate → NATS → Game 进入 Nest | 关 | 1 |
| `ROOST_NEST_GAME_SYNC` | 1 = 叠加场景 Sync | 关 | 1 |
| `ROOST_NEST_GAME_DURATION` | 负载时长，整秒，最长 1h | 1m | 15m，另有 15s、60s、4m、1h 的样本；2026-10-15 为 30m |
| `ROOST_NEST_GAME_HZ` | 每个实体的 heartbeat 频率 | 1 | 1 或 10 |
| `ROOST_NEST_GAME_DIRTY` | 每轮变化实体的百分比 | 1 | 1 或 5 |
| `ROOST_NEST_GAME_RACE` | 1 = 用 `-race` 编译 | 0 | 0 |
| `ROOST_NEST_GAME_PROFILE` | 1 = 采 CPU、heap、mutex、block profile | 0 | 正式测量为 0 |

测量当时这几个变量叫 `ROOST_NEST_GAME_WORKERS`、`ROOST_NEST_GAME_QUEUE` 和 `ROOST_NEST_GAME_SLOW_WORKERS`，后来 Nest 执行池改名，变量也随之改成上表的名字。旧名字现在不再生效。

profile 采样本身会影响调度。诊断 profile 要单独跑，不要和正式延迟测量混在一起。

## Gate Stop 重试

测试期间修了 Gate Stop 的一个问题：Stop 超时后重试，每次都会留下一个新的等待者。

现在每个停止阶段由一个排空完成信号包装。原有 WaitGroup 的准入和完成责任不变，准入、排空、依赖释放的顺序也不变。关闭该阶段全部准入后，第一次等待建立唯一的 waiter，之后的 Stop 超时重试都复用它。每次调用的 context 只控制本次等待，不会取消业务，也不会提前释放依赖。

`TestGateStopRetriesShareOneDrainWaiter` 用 synctest 让 20 次取消重试的协程都确定进入等待，检查同一阶段只有一个 waiter：

```bash
GOWORK=off go test ./infra/network/gateway -run '^TestGateStopRetriesShareOneDrainWaiter$' -count=3
```

真实 NATS 下的 dispatcher 阻塞、首次 Stop 超时、解除阻塞、Stop 重试整条链路，用集成测试加 race 跑。先设好私有 NATS 地址 `ROOST_DATAENGINE_IT_NATS_URL`：

```bash
GOWORK=off go test -race -tags=integration ./infra/network/gateway ./wiring/gate
```

## Block AOI 改前

测量时间：2026-10-09。条件：`GOMAXPROCS=4`，其余见“测试环境与负载”。

| 具名负载 | 实际结果 |
| --- | --- |
| gate-nest-onehour-20261009 | 最初无 AOI/Sync 的 1h Gate/Nest 负载，约200s后连接关闭/超时；确认失败后定向停止，原日志与 Go stack 保留，无最终 JSON，不是完整1h通过 |
| gate-nest-diagnostic-20261009 | 4m，240万消息+240万 heartbeat，计数/DAO值一致；Gate往返P99=7.6ms、max=168.253ms、>50ms=3889；当时有并发功能检查，是诊断样本，不是干净的正式性能 |
| gate-nest-sync-refmap-20261009 | 60s，1Hz/1%；60万消息+60万heartbeat，计数/最终AOI值一致；消息完成P99=97.09ms，Sync提交→客户端P99=15.34ms、max=106.856ms、>50ms=591；整体门槛失败。此前误将 ObjectRef 当 EntityID 的测试客户端已修复 |
| gate-sync-profile-20261009 | 15s，1Hz/1%；15万消息+15万heartbeat，约9998/s各；消息完成P99=14.37ms、heartbeat=10.75ms，Sync提交→客户端P99=7.46ms；计数/最终值/该轮门槛通过，有CPU/heap profile，不是长稳 |
| gate-sync-heavy-20261009 | 60s，10Hz/5%；先出现 Nest queue full，随后绑定退出/EOF，最终校验失败，无有效的最终完整 JSON |
| gate-sync-heavy-profile-20261009 | 15s，10Hz/5%；重现连接退出和最终校验失败，有 CPU/heap profile |
| gate-sync-lock-profile-20261009 | 15s，同样10Hz/5%；15万消息+150万heartbeat，约9996 msg/s、99962 heartbeat/s、5498变化/s；消息完成P99=36.07ms、heartbeat=20.31ms，Sync提交→客户端P99=22.11ms，计划输入→客户端P99=41.06ms/max=67.72ms/>50ms=1791；计数/最终值/该轮门槛通过，含CPU/heap/mutex/block采样，不作正式长稳或前后对比 |

### 15 分钟样本

| 具名负载 | 实际结果 |
| --- | --- |
| gate-sync-resume-heavy-15m-20261009 | 沙箱不允许 loopback，连接阶段失败，没有形成性能样本 |
| gate-sync-resume-heavy-15m-native-20261009 | 宿主权限、10Hz/5%、目标15分钟；19:08:32启动，19:08:55首次 Nest queue full，随后 Gate forward Unknown/dispatch failed 关闭绑定。确认失败后发 SIGQUIT 保留栈并停止；没有完整15分钟或最终 JSON |
| gate-sync-resume-regular-15m-20261009 | 1Hz/1%，完整900秒；900万业务+900万heartbeat全部完成、零拒绝、数据一致，200实体变化/s。原夹具报告Sync提交→客户端P99=7.61ms/max=197.227ms/>50ms=581、Gate往返P99=9.23ms/max=302.747ms/>50ms=14259 |

常规档的计划输入相关 P50/P95 出现了 0。原因是 `UnixNano` 跨 TCP 后丢了单调时间分量，负数被夹成零且没有计数。所以这个样本只确认完成数、最终值和存活时长，延迟数字不作验收依据。修正口径后的完整 15 分钟常规档见“Block AOI 改后”。

这个常规档的堆采样峰值是 180.1MB，goroutine 采样始终是 5454。

NATS 监控每 5 秒采一次 varz/connz。这次采集晚于重档首错，又跨过后续的常规档，只能按时间分段分析，不能当作首错时刻的精确证据。

### 修正计时后的重档

| 具名负载 | 实际结果 |
| --- | --- |
| gate-sync-heavy-firstfailure-20261009 | 单调计时修正后10Hz/5%完整60秒通过，60万业务+600万heartbeat，约5499.6次变化/s；业务P99=20.06ms，HB=15.17ms，Sync提交→客户端P99=17.33ms/max=27.632ms；负延迟及Sync>50ms均0，末尾墙钟相对单调钟漂移+0.799417ms。只是短预检 |
| gate-sync-heavy-monotonic-15m-20261009 | 同参数目标15分钟，35.432秒首次HB准入拒绝，失败 |

monotonic-15m 首错现场：快池 WaitingForWorker=4096、BlockedOnPredecessor=0、OldestWaiting=44.505ms、MaxWorkerWait=78.666ms。计划输入滞后 40.672ms，due 与已计划 HB 相差约 4042。

当时的即时栈里，四个快 worker 分别在指标标签处理、两个 Nest current-dispatch `sync.Map` 路径和 `Interest.queueFact` 锁路径上。栈只是瞬间位置，不能证明是某一把锁独占造成了整个停顿。

重档首错前 25.015 秒的 NATS 采样约为 73479 条/s、24.25MB/s 消息数据，采样连接 pending=0、slow consumer=0。这不含全部 TCP/IP 开销，5 秒采样也可能漏掉间隙里的峰值。mutex profile 显示共享 NATS 连接的 publish 和出站路径有锁竞争，这是性能候选，但没有 broker 带宽饱和的证据。

### 改前结论

- 常规 1Hz/1%：900 万业务加 900 万 HB，零拒绝，最终 DAO 和 AOI 正确。
- 重档 10Hz/5%：修正计时后 60 秒通过，但两次目标 15 分钟的样本分别在约 23 秒和 35.432 秒失败。重档在这个配置下不稳定。
- Gate Stop 修复不是吞吐优化，计时修复也没有改变负载或生产时钟协议。

## Block AOI 改后 15 分钟

测量时间：2026-10-09。条件：两轮在 21:06～21:37 串行运行，没有同时跑 race、profile 或索引。`GOMAXPROCS=4`，Nest 快 worker=4，共享等待容量 65536。每秒 10000 条业务消息，普通 AOI 可见 26～50（含自己），on_change。

负载通过 `QueueMove` 进入 Interest 的事实管线，正式空间组件也走这条管线。这次没有把客户端拆成独立进程，也没有压额外 observedBlocks 扇出。

| 指标 | 常规1Hz / 1% | 重档10Hz / 5% |
| --- | --- | --- |
| 目标负载时长 / 测试总耗时 | 900s / 902.88s | 900s / 902.84s |
| 业务完成 | 9000000，9999.98/s | 首错时8020156；无最终完成统计 |
| HB完成 | 9000000，9999.98/s | 首错时80284275；无最终完成统计 |
| Entity修改 | 180000，200/s | 目标5500/s，失败后不能作为达成吞吐 |
| 业务计划→完成P99 | 17.50ms | 无最终JSON，不报告全程P99 |
| HB计划→完成P99 | 12.18ms | 同上 |
| 修改实体业务 / HB完成P99 | 17.17 / 12.19ms | 同上 |
| Sync提交→客户端P99 / max / >50ms | 20.06 / 148.643ms / 4096条 | 同上 |
| Sync计划输入→客户端P99 / max / >50ms | 35.59 / 219.778ms / 24985条 | 同上 |
| Gate往返P99 / max / >50ms | 13.78 / 167.119ms / 23046条 | 同上 |
| Nest快队列峰值 / 拒绝 | 845 / 0 | 第二次首错达65536，并出现拒绝 |
| 计数 / 最终DAO与AOI / 延迟 | 全部通过，负延迟0 | 失败，EOF及客户端最终值不一致 |
| 进程堆采样峰值 / goroutine范围 | 195.66MB / 5454～5458 | 无最终采样报告 |

常规档已有订阅的 Sync delta 共 4237853 条。常规档累计分配 736.50GB，GC 8725 次。P99 虽然通过，分配成本仍值得分析。

### 重档的失败顺序

1. **802.9190305s**：业务入口返回 `gateway: admission capacity exhausted`。Nest QueueLen=7050、WaitingForWorker=6920、BlockedOnPredecessor=130、Running=2、历史 PeakWaiting=12665、Rejected=0；OldestWaiting=101.344ms，MaxWorkerWait=128.939ms。此刻 Nest 还没满，不能归结为 65536 的容量不足。
2. **805.464563875s**：heartbeat 第一次返回 `nest: dispatch queue full`。WaitingForWorker=9996、BlockedOnPredecessor=55540、Running=4，合计 65536；最老等待 684.944ms，最大 worker 等待 280.306ms。随后出现业务 worker 拒绝、连接退出和订阅重试。
3. 15 分钟结束时出现 EOF，最终值不一致。例如 client=0、subject=2824 期望 X/HP=404/50，收到 404/4。

当时的夹具在 `awaitValues` 里 Fatal，发生在写最终 JSON 之前，所以这轮重档没有最终 JSON。不能用首错时的计数推算全程吞吐或 P99。

两轮共用同一个私有 broker，NATS 监控每 5 秒采样，重档的计数是累加值，算速率要取区间差。常规和重档监控到的最大 pending 分别是 7636 和 32308 字节，slow consumer 都是 0。重档首错前后的采样没有持续的 broker 积压，但这排除不了 5 秒间隙里的峰值，也排除不了客户端 NATS 连接上的锁竞争。

### 改后结论

修正单调计时后，常规档第一次完整跑满 15 分钟并通过。重档仍然失败。

首错从旧样本的约 35 秒推迟到约 803 秒，但这次同时改了 AOI 和队列容量，又没有同容量的旧代码对照，不能当作吞吐提升的因果证据。这批代码随后作为 v1.25.0 发布。

## 快 8、慢 8、默认 CPU 并行度的重档

测量时间与版本：2026-10-10，源码基线 f25527db，加上当时还没提交的 job 紧凑布局和单调偏移调整。夹具当时新增了慢 worker 数的配置项，默认值 32。

条件：快 worker=8、慢 worker=8、`GOMAXPROCS=0`，Go1.27 在本机 Apple M5 上实际采用 `GOMAXPROCS=10`。1000 玩家、10000 实体、每玩家每秒 10 条业务消息，所有实体 10Hz heartbeat，5% 修改，on_change，20Hz 兜底，AOI 约 49 加自己，快等待 65536，慢等待 64。15 分钟输入窗口，测试总耗时 902.90s，完成计时 900.003845s。没有同时跑 race、profile 或索引重建。

| 指标 | 实际结果 |
| --- | --- |
| 业务消息 | 9000000全部完成，9999.96/s，拒绝0 |
| Heartbeat | 90000000全部完成，99999.57/s，拒绝0 |
| Entity修改 | 4950000次，5499.98/s |
| 业务计划→完成P99 / max | 18.63 / 205.483ms |
| HB计划→完成P99 / max | 12.92 / 109.673ms |
| 修改实体业务 / HB完成P99 | 18.66 / 12.98ms |
| Sync提交→客户端P99 / max / >50ms | 22.73 / 157.542ms / 43407条 |
| Sync计划输入→客户端P99 / max / >50ms | 33.53 / 248.197ms / 163253条 |
| Gate往返P99 / max / >50ms | 13.37 / 164.529ms / 16183条 |
| 快池等待峰值 / 最大worker等待 | 6332 / 60.279ms |
| 最终计数、DAO值、AOI集合、延迟门槛 | 全部通过，负延迟0；末尾可见28～50 |
| 堆采样峰值 / goroutine范围 | 216.38MB / 5434～5444 |

已有订阅的 Sync delta 延迟样本共 40233643 条，提交→客户端 >50ms 约占 0.108%。长尾保留，验收按 P99≤50ms。

Slow Started=0：这个场景没有 Remote 慢准备，慢池的吞吐没有被压到。累计分配约 1.515TB，是客户端、Gate、Game 整个进程 15 分钟的累计值。

和旧的失败样本相比，这次同时改了快 worker 数、CPU 并行度和对象布局。只能确认这个配置跑通了，收益不能单独归给 worker 数，也不能说之前 Gate 首错的根因已经找到。

[随仓摘要](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/benchmarks/nest-heavy-fast8-slow8-auto-20261010.json)保留了全部最终指标和内存峰值，省略了每秒 Samples 数组。

## 同配置复验

测量时间：2026-10-12。快 8、慢 8、`GOMAXPROCS=0`（本机实际 10）的重档先后在约 6 分钟和 12 分 25 秒失败。诊断确认 Nest 自动抓全栈造成 330ms 的 STW，放大了 Gate 超时。

移除自动抓栈后，同参数完整跑满 15 分钟并通过：Sync 提交→客户端 P99 为 18.66ms，消息和 HB 拒绝为零，outbound 失败为零，长尾仍在。之前失败的样本不会被这次通过覆盖，初始延迟的来源还没有唯一确定。完整报告见 [2026-10-12 复验报告](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/REVIEW-20261012.md)。

## 4 并行度重档 30 分钟

测量时间与版本：2026-10-15，v1.27 代码。

配置沿用“Block AOI 改后”的 4 并行度重档（快 worker 这时已改名为 short worker，`ROOST_NEST_GAME_SHORT_WORKERS=4`），只把时长改成 30 分钟。结果跑满 1800 秒通过，业务 P99 18.64ms，>50ms 占 0.236%，拒绝 0。

期间多项改动叠加，又只有一个样本，不能据此说明 2026-10-09 重档首错的根因。详见 [2026-10-15 性能四项](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/PERF-ROUND-20261015.md)的第 4 节“AOI 4 并行度重档复测”。

## 限制

### 适用范围

- 所有数据来自单台 Apple M5 / macOS arm64。Gate、Game 和模拟客户端在同一个 Go 进程里，只有 broker 是独立进程。数据不代表服务器单独占用的 CPU，也不代表 Linux 实机、跨机部署或独占服务器的容量上限。
- 负载经 `QueueMove` 走 Interest 事实管线，没有覆盖额外 observedBlocks 的高扇出，也不是手写 `SpatialComponent` 的专属压力测试。
- 场景里没有 Remote 慢准备，慢池吞吐没有验收。也没有和 Remote、Saga 混合。历史的 Remote、Saga 基线不能代替 Gate 的结果。

### 还没有测过的场景

- Gate 独立多进程下正式的 Account RPC 加 Mongo 持久化链路。
- Hash、旁观者、慢追帧等新通道的矩阵，每种资源上限的矩阵，不同 Game 故障的隔离矩阵。
- 同条件下 embedded 和 Gate 的成对对比、独立的吞吐上限、1000 连接广播突发叠加业务和 Sync、含少量 Saga 的正式混合负载。

### 没有定位清楚的问题

- 2026-10-09 的代码在 4 个快 worker、`GOMAXPROCS=4` 下重档 15 分钟失败，首错根因没有定位。2026-10-15 同并行度的 30 分钟复测通过，但期间多项改动叠加、只有一个样本，不能说明根因。下一步定位应围绕首错前 Game 和 Gate 的准入占用、Nest 调度停顿、分配和 GC，并把负载发生器和模拟客户端从 Game 执行里隔离出来。加大队列、加 worker、放宽期限只会让门槛被强行通过，正式准入上限要保留。
- 最初那次 1h Gate/Nest 负载约 200 秒后的连接退出，根因没有唯一确定。之后修过的控制容量、阻塞 Close、启动故障覆盖都是独立问题，不能据此认为它已经解决。
- 共享 NATS 连接的 publish 和出站路径有锁竞争，mutex profile 里能看到。它是性能候选，但还不能说是断线的唯一原因。是否值得合批、拆分连接职责或调整并发份额，要先比较实际收益。
- 2026-10-12 复验通过前的失败样本，初始延迟的来源还没有唯一确定。

### 测量上的注意事项

- 短样本（15 秒、60 秒）通过不能说明长测稳定。
- 业务、HB、Gate 的 Over50MS 不能除以直方图 Samples 算比例，见“延迟怎么算”。
- NATS 监控 5 秒采一次，排除不了间隙里的峰值。
- 单调时钟偏移的测法只适用于同进程夹具。
- 开启 `ROOST_NEST_GAME_PROFILE=1` 会影响调度，带 profile 的样本不能当正式延迟数据。
- 当时的夹具在最终对账失败时直接 Fatal，不写最终 JSON。失败样本只有首错现场，没有全程统计。
