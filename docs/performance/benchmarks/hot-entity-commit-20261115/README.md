# 热点单例实体的写吞吐与 M-15 登录潮

本文记录热点单例实体上同步请求的微基准，以及 M-15 千人登录演练里相关的几项排查。给热点写选持久级别，或排查登录潮里的进入失败时读。

同一个实体上的同步请求，strict 和只声明 pipelined 都是约每次 fsync 一条，约 120 次 / 秒。handler 再声明 `completion=async` 后约 3000 次 / 秒，回复仍在持久之后。nestwal 把 fsync 和写入解耦之后，async 持久的热点实体快了 46%，旁边有 strict 负载时快了 135%。

M-15 登录潮里也是同一个结论：World 的登录计数改回同步等待时，strict 下有 540～653 个玩家进入失败，声明异步完成后为 0。M-15 分散到达的失败来自机器人到达控制在回传延迟下来回摆，改成分段走以后三轮都是 0 失败。

所有数据都在一台同时有别的负载的 macOS 机器上测得，单轮结果不作容量结论。持久级别怎么选、契约是什么，见 [Nest Pipelined 提交](../../../framework/NEST_PIPELINED_COMMIT.md) 的“选择持久级别”一节。

## 测量环境

| 项 | 值 |
| --- | --- |
| 测量时间 | 2026-11-15 |
| 机器 | macOS arm64，10 核，APFS |
| 负载 | 同一时段机器上还有其他构建和测试在跑。每轮都记了 `sysctl vm.loadavg` 的一分钟值，列在下面各表里 |

M-15 的原始输出（机器人报告、各进程日志、前后指标）没有随仓库发布，本目录只放摘要。

## 单个实体上的同步请求

基准是 `framework/nestwal/hot_entity_bench_test.go` 里的 `BenchmarkHotEntityRequest`：

- 真实 Nest（8 个 short worker）、正式的 `engine.Projector`、真实 WAL（默认组提交参数、真实 fsync）。
- 32 个闭环客户端同时 `Request` 同一个实体。
- `async_under_strict_load` 另有 4 个客户端在别的实体上持续做 strict 提交。

前后对照只比 nestwal 的 fsync 与写入解耦这一项。两侧各 `go test -c`。before 只把 `framework/nestwal` 的 `wal.go`，以及依赖它内部字段的两个测试文件，换回基线。两侧都已支持异步完成声明。两侧交替运行 6 轮，用 `benchstat` 比较。

| 变体 | before ops/s | after ops/s | 变化 | after p50 / p99 |
| --- | --- | --- | --- | --- |
| strict | 120.7 | 118.5 | ~（p=0.24） | 270ms / 288ms |
| pipelined | 119.2 | 118.2 | ~（p=0.70） | 271ms / 285ms |
| pipelined + `completion=async` | 3.11k | 2.92k | ~（p=0.31） | 11.6ms / 18.1ms |
| async | 221.7 | 323.9 | +46%（p=0.002） | 97ms / 122ms |
| async，另有 strict 负载 | 121.2 | 284.4 | +135%（p=0.002） | 113ms / 129ms |

原始数据：[hot-entity-before.txt](hot-entity-before.txt)、[hot-entity-after.txt](hot-entity-after.txt)、[hot-entity-benchstat.txt](hot-entity-benchstat.txt)。负载记录在 [hot-entity-load.txt](hot-entity-load.txt)，在 3.5～4.3 之间。

### 怎么读

异步完成的效果看 pipelined 一行和 pipelined + `completion=async` 一行。同一实体从约 120 次 / 秒到约 3000 次 / 秒，约 25 倍。每条回复仍在持久之后。不声明异步完成的业务 handler 停在 pipelined 一行。

strict 和只声明 pipelined 的两行前后不变。同 ID 的准入链要等回复，每次 fsync 只过一条，这是契约本身的代价。

fsync 与写入解耦以后，async 记录不再排在 strict 的 fsync 后面。但 macOS 上 `F_FULLFSYNC` 进行中，同一文件的 `write` 仍在内核里等，所以 async 仍比没有 fsync 时慢。平台说明见 [Nest Pipelined 提交](../../../framework/NEST_PIPELINED_COMMIT.md) 的“限制”一节。

### 回归测试

| 测试 | 位置 | 守住什么 |
| --- | --- | --- |
| `TestDeclaredAsyncCompletionLetsTheNextRequestOnTheEntityStart` | `framework/nest` | 声明异步完成后，同一实体的第二条请求不等第一条持久就开始 |
| `TestAsyncAppendDoesNotWaitForAnOngoingSegmentSync` | `framework/nestwal` | async 写入不等进行中的段 fsync |
| `TestSyncOnlyCoversWritesFinishedBeforeItStarted` | `framework/nestwal` | 一次 fsync 只覆盖它开始前已写完的记录 |

修复前的失败输出和变异结果见下面“目录里的文件”一节。

## M-15 登录潮：同步等待的登录计数

条件：

- 场景 `s11-cellworld-robot`：1000 人，爬坡每 100ms 20 人，进入点分散 1400。
- 用 `ROOST_SEAMLESS_PROJECT_HOOK` 在生成的工程里把 EnterGame 的 World 登录计数改回同步等待（`Sync_RecordEnter`，修复前的写法）。
- handler 分两组：保持 strict 作对照，或改成 `durability=pipelined` 加 `AsyncCompletion`。
- 只改生成的工程，demo 源码不变。

| 指标 | strict A | strict B | 异步完成 A | 异步完成 B |
| --- | --- | --- | --- | --- |
| 负载（开始 → 结束） | 12.5 → 19.5 | 19.5 → 21.2 | 12.4 → 17.4 | 17.4 → 21.3 |
| World `handlerRecordEnter` 平均锁持有 | 13.3ms（1276 次，含重试） | 12.2ms（1143 次） | 0.021ms（1000 次） | 0.029ms（1000 次） |
| 进入路径有失败的玩家（`enter-timing.py`） | 653 | 540 | 0 | 0 |
| Base 请求超时（`player_tcp_dispatch_timeout_total`） | 1555 | 1032 | 0 | 0 |
| 握手 → 进入完成（成功者）p50 / p99 | 2.05s / 3.14s | 2.12s / 3.01s | 0.14s / 0.92s | 0.19s / 0.87s |
| 机器人失败 | 40 | 29 | 0 | 7 |

两组用的是同一份 demo、同一个同步等待写法，只差 handler 声明。

strict 时 World 每次 fsync 记一个人，排队把后来的玩家推过 3 秒期限。这和[登录潮记录](../login-burst-20261115/README.md)里 World 逐次等 fsync 的基线是同一个特征。声明 `completion=async` 后，锁持有降到几十微秒，进入路径不再有失败，计数在回复前仍已持久。

strict 两轮的机器人失败数不大，是因为 EnterGame 在期限已过时答 `login_timeout`，机器人退避重试，把大部分玩家补了进来。失败里多数是“预热期没看见自己”，也就是重试进来太晚。异步完成 B 的 7 个失败是分散到达时来回摆。这两轮跑在下一节的到达控制修改之前。

demo 本身仍用 `Send_RecordEnter`：登录不看计数结果，不必等。只有要等持久结果的热点写才需要 `completion=async`。

钩子脚本是 [hook-sync-strict.txt](hook-sync-strict.txt) 和 [hook-sync-async.txt](hook-sync-async.txt)，作为 `ROOST_SEAMLESS_PROJECT_HOOK` 传入。每轮摘要用 [m15-summarize.py](m15-summarize.py) 生成。

## M-15 分散到达：机器人到达控制

条件：`s11-cellworld-robot` 默认参数，进入点分散 1400，预热 30 秒，判定框 ±20，阈值和爬坡不变。修复前另有三轮，失败数是 240 / 21 / 417。

### 根因

机器人每 100ms 按回传的位置连续调速度，速度 = 2/秒 × 位移。负载下回传位置延迟 0.6 秒以上，来自同步帧间隔和 Base 转发，意图生效还有抖动。在这样的延迟下这个比例控制不稳定，会在目标附近持续来回摆。预热结束那一刻正好在框外，就判失败。

先给失败加了诊断 `spreadTrace`（判定不变），看到的是：

- 没到达、但能看见自己的机器人，几乎全部“进过框又出去”。spread-b 的 25 个失败进框 1～11 次，异步完成 B 的 7 个进框 5～8 次。
- 离散仿真里（回传延迟 d 拍，意图再过 1 拍生效），增益 2/秒在约 0.6～0.7 秒延迟时开始失稳。
- spread-c（负载 18 → 28）的 850 个失败里，477 个从没进过框。同步帧停更约 2.7 秒，能看见自己的拍数约七成，日志积压 33.8 万。这是整机过载下 Base 同步跟不上，和到达控制无关。这一轮不作容量结论。

### 修改

改的是 demo `cmd/loadtest/cellworld.go` 里的 `spreadSteer`，判定、阈值、爬坡都不变。新的走法是：走一段，停下，等回传位置停稳，再按停稳的位置走下一段。

- 一段按墙钟计时。离目标近时放慢，每段至少走 1 秒。
- 停稳的条件：回传位置落在这一段预期终点附近，或者已经离开出发点并且 1 秒不变。

回归测试 `TestSpreadSteerSettlesUnderPositionEchoDelay` 按 10ms 积分模拟回传延迟 100～1000ms、意图生效抖动 0～600ms、拍子迟到 0～200ms，要求最后 5 秒回传位置一直在框里。旧控制、只按拍数计时的第一版，以及四个变异中的三个，在这个测试下都会失败，输出见 [mutations-spread2.txt](mutations-spread2.txt)。

### 结果

| 轮次 | 到达控制 | 负载（开始 → 结束） | 机器人失败 |
| --- | --- | --- | --- |
| spread-a / b / c | 旧（比例控制） | 2.6→16.6 / 16.6→18.1 / 18.1→28.4 | 0 / 25 / 850 |
| steer-a / b / c | 分段（按拍计时） | 21.2→22.9 / 22.9→19.1 / 19.1→24.8 | 0 / 0 / 13 |
| steer2-a / b / c | 分段（按墙钟计时，最终版） | 3.8→19.7 / 18.1→14.8 / 14.8→16.1 | 0 / 0 / 0 |

steer-c 剩下的 13 个失败：负载下机器人的拍子丢了约一成，按拍数计的一段实际走得更久，越过目标上百，停下后又要等 5 秒超时才重走。按墙钟计时的最终版针对的就是这一点。最终版三轮全部通过。负载不低，但三轮的中位数也不作容量结论。

### 同一出生点

`ROOST_SEAMLESS_SPAWN_SPREAD=0`，用最终版到达控制：

| 轮次 | 负载 | 机器人失败 | Base 兴趣积压（结束时） | 预算停下 | 同步会话丢失 |
| --- | --- | --- | --- | --- | --- |
| same-a | 15.5 → 16.3 | 0 | 0 | 149 | 23 |
| same-b | 15.1 → 19.5 | 0 | 0 | 151 | 13 |

此前同一出生点跑过 5 轮，其中 3 轮（`lb-fix3`、`lb-fix4`、`lb-r2-nospread`）在预热期出现 Base 兴趣饱和，积压 37～50 万，会话丢失 222～755。另外 2 轮没有。这次两轮都没有出现，但 2 轮不足以说明饱和和旧到达控制有关，触发条件见最后一节。

全部 17 轮的逐轮摘要（负载、进入时序、失败分类、Base 指标）在 [m15-runs.txt](m15-runs.txt)。其中 steer2 第一次排队时和机器上另一套演练撞了端口（account 绑定失败，全员 no responders），已作废重跑，不计入。

## login.notices 溢出计数

登录模块的 `login_active.go` 在两种情况下丢弃会话激活告知，并记 `login.notice_dropped_total`：

| `reason` | 什么时候记 |
| --- | --- |
| `busy` | 告知溢出，在途超过 256 条 |
| `stopping` | 停止之后到达 |

修复前回归测试的失败输出在 [red-login-notice-dropped.txt](red-login-notice-dropped.txt)。

## account CreateRole 超时排查

lb-fix2 那一轮有 30 个机器人在 account CreateRole 上超时。CreateRole 经 NATS，期限 3 秒。这只出现在 chat 写锁修复之前。要确认的推测是：chat 世界频道抢 compare-and-set，拖慢了共用的 Redis。

### 单独探针

探针 [redis-storm-probe.go.txt](redis-storm-probe.go.txt) 复制进 `service/chat/` 后对私有 redis-server 跑，结果在 [redis-storm-probe.txt](redis-storm-probe.txt)。世界频道状态约 70KB。

- 同一时刻到达的公告各用一个 Store 抢写（修复前的写法）：同一 Redis 上无关的小 GET p50 24ms、p99 46ms、最大 57ms，Redis 约占满一个核。
- 排队写（修复后的写法）：p99 0.6ms。
- 公告按 5ms 间隔到达时，两种写法都没有可见影响。

### 在 M-15 里复现

脚本是 [run-repro.sh.txt](run-repro.sh.txt) 和 [hook-announce.py](hook-announce.py)。脚本里的路径是当时的临时目录，复跑要先改。它临时去掉 `service/chat/store.go` 的进程内写锁，让每次登录同步发一条公告，跑完还原。[redis-sampler.py](redis-sampler.py) 每 50ms PING 一次，每秒取一次 INFO。

| 轮次 | 负载 | 公告失败 | CreateRole 超时 | Redis PING（风暴期间） | Redis CPU |
| --- | --- | --- | --- | --- | --- |
| repro-a | 24.8 → 19.0 | 765 | 0 | p50 24～27ms，最大 145ms | ≤ 0.27 核 |
| repro-b | 10.4 → 21.9 | 669 | 53（机器人 821～914，同一秒内） | 同上量级，最大约 180ms | ≤ 0.30 核 |

在抢写风暴的条件下，两轮里有一轮复现了超时，超时的都是最后到达的约 100 个机器人。没有风暴的各轮都没有出现，包括本目录的 10 轮和登录潮记录里 lb-fix2 之外的 11 轮。所以超时和风暴相关。风暴的条件已经被两处修复去掉：chat 的进程内写锁，以及公告每秒至多一条。

“Redis 被拖慢到 3 秒”这个推测不成立。风暴期间 Redis 自身 CPU 不到三成个核，PING 最长约 0.18 秒。同一个机器人在前一步 Login 上没有超时，而 Login 同样经 NATS、读写 Redis。机器当时负载约 20（10 核），PING 延迟里有多少是调度延迟，分不清。

还没排除的去处有三个：

- account 的 Redis 连接池。`redis.pool_size` 不配置时为 10，CreateRole 一次约十几次 Redis 往返。单次往返慢到几十毫秒时，吞吐会降到登录到达率以下。
- NATS 在风暴里的排队。
- 整机 CPU 争用。

## 复跑

微基准：

```bash
go test -run '^$' -bench BenchmarkHotEntityRequest -count 6 ./framework/nestwal/
```

要做前后对照，就像上面那样两侧各 `go test -c`，交替运行 `-test.bench BenchmarkHotEntityRequest`，再用 `benchstat` 比较。

M-15 各轮用性能入口的 `s11-cellworld-robot` 段跑。`ROOST_SEAMLESS_PROJECT_HOOK` 和 `ROOST_SEAMLESS_SPAWN_SPREAD` 是 `scripts/test-seamless-demo.sh` 读取的环境变量。摘要用 `m15-summarize.py <ROOST_PERF_OUTPUT_ROOT> <run>...` 生成，它会调用 `../login-burst-20261115/enter-timing.py`。每轮目录旁要有一个 `<run>.load` 文件，记录这一轮开始和结束时的 `sysctl vm.loadavg`。

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| [hot-entity-before.txt](hot-entity-before.txt) | 微基准 before 一侧的输出 |
| [hot-entity-after.txt](hot-entity-after.txt) | 微基准 after 一侧的输出 |
| [hot-entity-benchstat.txt](hot-entity-benchstat.txt) | 两侧的 `benchstat` 比较 |
| [hot-entity-load.txt](hot-entity-load.txt) | 微基准各轮的负载 |
| [red-declared-async.txt](red-declared-async.txt) | 支持异步完成声明之前，`TestDeclaredAsyncCompletionLetsTheNextRequestOnTheEntityStart` 的两条子测试都超时：第一条未持久时第二条没开始 |
| [mutations-a.txt](mutations-a.txt) | 异步完成声明的变异：去掉声明解析、实例注册时不建完成泵，各自让回归测试失败 |
| [red-nestwal.txt](red-nestwal.txt) | fsync 与写入解耦之前，`TestAsyncAppendDoesNotWaitForAnOngoingSegmentSync` 和 `TestSyncOnlyCoversWritesFinishedBeforeItStarted` 失败 |
| [mutations-b.txt](mutations-b.txt) | nestwal 的变异：按 fsync 结束时的写入位置发布、strict 写完即回复，各自让回归测试失败 |
| [hook-sync-strict.txt](hook-sync-strict.txt) | M-15 钩子：同步等待登录计数，handler 保持 strict |
| [hook-sync-async.txt](hook-sync-async.txt) | M-15 钩子：同步等待登录计数，handler 声明异步完成 |
| [m15-summarize.py](m15-summarize.py) | M-15 每轮一行摘要 |
| [m15-runs.txt](m15-runs.txt) | 全部 17 轮的逐轮摘要 |
| [mutations-spread2.txt](mutations-spread2.txt) | 到达控制回归测试在旧控制、第一版和变异下的失败输出 |
| [red-login-notice-dropped.txt](red-login-notice-dropped.txt) | 加计数之前 `login.notice_dropped_total` 回归测试的失败输出 |
| [redis-storm-probe.go.txt](redis-storm-probe.go.txt) | Redis 抢写探针 |
| [redis-storm-probe.txt](redis-storm-probe.txt) | 探针结果 |
| [run-repro.sh.txt](run-repro.sh.txt) | CreateRole 超时的复现脚本 |
| [hook-announce.py](hook-announce.py) | 复现用的钩子：去掉 chat 写锁、每次登录同步公告 |
| [redis-sampler.py](redis-sampler.py) | 复现期间的 Redis 采样 |

## 限制

- 所有数据来自一台 10 核 macOS 机器，同一时段有其他负载。单轮结果不作容量结论。
- async 持久的提升是在 macOS 上测的。`F_FULLFSYNC` 进行中同一文件的 `write` 仍在内核里等。Linux 没有在本机测量，要在目标 Linux 上对照。
- strict 和只声明 pipelined 的热点实体只能每次 fsync 一条。需要吞吐的热点写选 pipelined 加 `completion=async`。只计数、不看结果的热点写用 `Send_` 投递，不在请求路径上等。
- 同一出生点下 Base 兴趣饱和的触发条件尚未确认。这次两轮没有出现，不足以说明它和旧到达控制有关。同一出生点千人的 Base 兴趣和同步容量没有在这里测。
- lb-fix2 里 CreateRole 超时的根因尚未确认。account 在这套演练里没有采指标的端点，要定位需要先给 account 加采样（RPC 处理时长、连接池等待），再复现。
- spread-c 那一轮整机过载，Base 同步跟不上，它的结果不反映到达控制的效果。
