# Saga JetStream 协调器性能

这份报告测的是 saga 正式实现（JetStream 协调器 + 正式参与方路径）在单机上的吞吐、延迟、准入和重放。按生产推荐配置，原生步骤正向 c128 达到 1047 / 1053 笔/s，所有档的正确性检查全部为 0。参与方步骤 handler 用 `strict` 提交时，生产缺省的 4 个 short worker 会被等 fsync 占满，吞吐只有约 250 笔/s，所以原生步骤推荐 `durability=pipelined` 加 Nest 异步完成。评估 saga 容量、选择参与方提交方式或复跑压测时读这篇。数据只来自一台 macOS 开发机，适用范围见“限制”一节。

压测入口是 [saga-js-scan.sh](../../scripts/perf/saga-js-scan.sh)，它逐档调用 `framework/saga` 的 `TestRealSagaJSScanLevel`（`-tags integration`）。样本在 [benchmarks/saga-jetstream-authority-20261029](benchmarks/saga-jetstream-authority-20261029/)。原始日志与 pprof 没有随仓库发布。

## 结论

最终一轮用生产推荐配置跑，所有判据都达标：

| 指标 | 判据 | 结果 |
| --- | --- | --- |
| 原生步骤正向 c128 | ≥ 900 笔/s | 1047 / 1053 笔/s |
| c1 端到端 P50 | ≤ 40ms | 23.6ms |
| c16 | ≥ 179 笔/s | 256 笔/s |
| 准入档积压峰值 | ≤ 1.3 × 高水位 | 5868 = 1.17 × 高水位 |
| 准入开关 | 关闭后能重开 | 关 6 次、重开 6 次 |
| 非期望终态、余额不符、发布结果未知 | 15 档全部为 0 | 全部为 0 |
| 停止加压后积压归零 | 30s 内 | ≤ 4.8s |

整轮约 8 分钟。

生产推荐配置是：只给 saga 原生步骤 handler 用 `durability=pipelined`，并打开 Nest 异步完成。其他 handler 保持原来的缺省 async。Nest 池的缺省不变，也没有 saga 专用池。框架怎么配见 [SAGA.md](../framework/SAGA.md) 的“原生步骤的提交方式”一节。

同一轮里，生产缺省的 4 个 short worker 下两种提交方式的差别：

| 提交方式 | 笔/s | short 池忙 | 别的实体每次多等 worker |
| --- | --- | --- | --- |
| strict | 254 | 100% | 约 100ms |
| pipelined + 异步完成 | 1047～1053 | 4% | 约 25µs |

## 测量时间与版本

最终一轮在 2026-10-29 跑，提交 `65cda8c9`（main）。环境记录在 `final/env.txt`：

- go1.27.3 darwin/arm64，nats-server v2.14.5，mongod v8.0.32。
- 本机 macOS（Apple Silicon，接交流电），GOMAXPROCS=4。

## 测试方法

| 项 | 设置 |
| --- | --- |
| NATS | 私有三节点 2.14.5，R3，文件存储 |
| Mongo | 私有 mongod 8.0 单节点副本集，`transactionLifetimeLimitSeconds=20`（SAGA.md 的部署要求） |
| 协调器 | P=16、G=4、R3，冷副本关 |
| 参与方 | 正式路径：Nest + nestwal WAL + DataEngine 投影 8 通道 + 实体内回执 + `SubscribeNativeStep` / `SubscribeMongoStep` |
| 负载 | 256 个账户随机转账，闭环并发 |
| 时长 | 每档 30s，稳态窗口 [5s, 30s) |
| 样本 | 以单样本为主 |

正确性是硬门槛。一档里非期望终态、余额不符、发布结果未知任一不为 0，或者积压 30s 内没有归零，这一档就算失败。余额同时核对 Nest 内存和 Mongo，逐账户比较。

测量时机器上还开着其他应用，负载（load1）在 2～7，swap 1.8～3.8 GB。每档的负载都记在 `runs.tsv` 里。

同一配置在不同时段能差约 25%。例如 strict 64 worker c128：定位时 1000～1290，最终轮 986。pipelined + 异步完成 4 worker：实验时 1350～1379，最终轮 1047～1053。所以跨时段的绝对数不直接比较，结论只用同一时段交替跑的对照。

## 最终一轮结果

提交 `65cda8c9`，样本在 `final/`。

| 档 | 提交方式 | short worker | 笔/s | P50 / P99 ms | short 忙 | 每作业等 worker |
| --- | --- | --- | --- | --- | --- | --- |
| 原生正向 c1 | pipelined + 异步 | 4 | 41.2 | 23.6 / 35.5 | 0 | 3µs |
| 原生正向 c16 | pipelined + 异步 | 4 | 256.2 | 60.5 / 113.0 | 1% | 2µs |
| 原生正向 c64 | pipelined + 异步 | 4 | 697.8 | 90.4 / 142.9 | 2% | 7µs |
| 原生正向 c128 | pipelined + 异步 | 4 | **1047.5** | 118.7 / 208.9 | 4% | 24µs |
| 原生正向 c128（第二样本） | pipelined + 异步 | 4 | **1053.4** | 118.7 / 190.1 | 4% | 28µs |
| 原生全补偿 c16 | pipelined + 异步 | 4 | 174.2 | 89.4 / 149.5 | 1% | 2µs |
| 原生全补偿 c128 | pipelined + 异步 | 4 | 717.3 | 176.5 / 287.9 | 5% | 44µs |
| 原生正向 c128 对照 | strict | 4 | 254.5 | 480.3 / 879.3 | **100%** | **99.5ms** |
| 原生正向 c128 对照 | strict | 64 | 986.2 | 127.4 / 198.2 | 36% | 5µs |
| Mongo 步骤 c16 | — | — | 514.1 | 29.8 / 56.5 | — | — |
| Mongo 步骤 c128 | — | — | 1090.5 | 113.5 / 208.0 | — | — |
| 快照开 c64 | pipelined + 异步 | 4 | 679.3 | 92.6 / 152.8 | 2% | 7µs |
| 准入 c128（慢投影） | pipelined + 异步 | 4 | 413.5 | 61.9 / 4852.8 | 1% | 14µs |
| 重放 1 万 / 5 万条 | — | — | 启动 0.056s / 0.198s | — | — | — |

### 准入档

准入档让投影每条多等 10ms，使积压真正越过高水位 5000。30s 内的表现：

- 准入关闭 6 次、重开 6 次，关闭时间占 66%。
- 拒绝启动 1098 次，积压峰值 5868。
- 关闭期间有效终态 13.4 笔/s，只来自在途的 saga。
- 停止加压后 4.8s 积压归零。

P99 4.85s 来自被准入挡下、重试后成功的启动。判据“关闭时有效吞吐不为 0”成立。这个数值低是准入设计的结果，判据没有因此放宽。

## strict 提交的吞吐上限

第一轮用提交 `47a9e85f` 跑，参与方用 strict，short 池 8 个 worker，样本在 `initial/`。这一轮没有达标，c64～c128 封顶在约 500 笔/s，原因是 short 池而不是正式实现本身退化：

- 原生正向 c1 40.9、c16 253、c64 500、c128 491～505 笔/s。c64 和 c128 吞吐相同而延迟翻倍，服务速率恒定在约 500/s。
- 全补偿 c128 325。pipelined c128（未开异步完成）483。Mongo 步骤 c128 1059。
- 准入档积压峰值 112，准入从未关闭，这个判据当时没有被检验到。
- 正确性检查全部为 0。

### 和原型对照

同一台机器上交替跑原型和正式实现，样本在 `ab/`。原型是提交 `c565c81b` 的 `run-perf.sh one`，参与方投影 8 通道。

| 实现 | c16 | c128 |
| --- | --- | --- |
| 原型 | 246 | 1573 / 1659 |
| 正式 | 269 | 496 / 492 |

c16 两边相同，c128 差 3.2 倍。两边的负载都在 4～7，可以排除宿主负载的影响。

### 定位到 short 池

同一时段只改参与方 short worker 数跑 c128，样本在 `locate/`：

| short worker | 笔/s | WAL 记录 / fsync |
| --- | --- | --- |
| 4 | 251 | 4.00 |
| 8 | 484～490 | 7.94 |
| 16 | 852 | 13.77 |
| 32 | 987 | 15.90 |
| 64 | 979～1010 | 16.1 |
| 原型（64 worker） | 1329～1409 | 约 21 |

fsync 频率始终约 124 次/s。吞吐只取决于一次 fsync 带几条记录，而在 strict 下，这个数就等于正在等 fsync 的 worker 数。

原因是 strict 提交在 short worker 上、持锁等 group commit 的 fsync。这是 [NEST_TRANSACTION_WAL](../framework/NEST_TRANSACTION_WAL.md) 里写明的豁免。于是吞吐 ≈ worker 数 ÷ fsync 时长，本机一次 fsync 约 8ms。第一轮压测夹具只给了 8 个 worker，原型给了 64 个。生产缺省 `nest.short.workers=0` 表示取 GOMAXPROCS，在这台机器上只有 4 个。

### 64 worker 时的剖析

64 worker 时每笔约 134ms：

| 阶段 | 耗时 |
| --- | --- |
| StartSaga | 35ms |
| 每步 | 24.7ms，其中 WAL 等待 11.7ms、结果 PubAck 11.9ms |
| 其余 | 约 50ms |

CPU 只用了约 1.8 核，没有串行锁热点。协调器每轮每个分区发布一次：P=16 时每次 2.76 条事件；P=4 时每次 9.1 条，吞吐 1096 笔/s。

和原型还差约 20～28%。其中约 10% 来自 P=16，这是设计上的选择。其余在三次同步 R3 PubAck 和正式参与方的开销上，没有再细分。

定位之后，压测夹具改成和原型一致（提交 `a314b54a`），准入档加了慢投影和“关闭再重开”的判据。

## pipelined + 异步完成

提交 `f1bfc6ed` 上同一时段交替跑，样本在 `pipeasync/`：

| 配置 | 笔/s | short 忙 | 等 worker | 每次 fsync |
| --- | --- | --- | --- | --- |
| strict，4 worker | 242 | 100% | 105ms | 3.99 条 |
| pipelined + 异步完成，4 / 8 worker | 4 worker 1379 / 1350，8 worker 1379 | 4～8% | 35～72µs | 22 条 |
| strict，64 worker | 1290 | 49% | 6µs | 21.18 条 |

据这组数据，不需要 saga 专用池。专用池只能隔离 worker 数，隔离不了同一实体的锁，还要给 Nest 引入按 handler 分通道的新概念。

## 复跑

整轮（每档 30s，缺省计划 16 档，整轮 ≤ 30 分钟）：

```sh
ROOST_PERF_LABEL=<唯一名> scripts/perf/saga-js-scan.sh
```

只确认脚本能端到端跑通（一档 native-forward c2，3s）：

```sh
ROOST_PERF_LABEL=<唯一名> scripts/perf/saga-js-scan.sh smoke
```

要点：

- `ROOST_PERF_LABEL` 必填，是结果目录名，不能和已有结果重名。脚本结束时会打印结果目录。
- 脚本自己起私有三节点 NATS 和私有 mongod，结束（包括失败）时停掉并删掉数据目录。端口被占用时，用 `ROOST_SCAN_NATS_PORT_BASE`（缺省 29622）和 `ROOST_SCAN_MONGO_PORT`（缺省 29817）换。
- 每档开跑前等 loadavg < 8，最多等 60s。
- 现在的脚本和最终一轮有两处不同。一是缺省计划多一档 `native-forward:128@noadmission`（关准入的诊断档）。二是原生参与方的档（`native-forward`、`native-compensate`、`snapshot`，含 `@strict<N>`）现在按推荐配置开准入（`saga.admission` 缺省高水位 5000、低水位 2500），最终一轮只有 `admission` 档开准入。最终一轮这些档的积压峰值都在 350 以内，远低于高水位。
- 要和本文逐档对照，用 `ROOST_SCAN_PLAN` 指定最终一轮的 15 档：

```sh
ROOST_PERF_LABEL=<唯一名> ROOST_SCAN_PLAN="native-forward:1 native-forward:16 native-forward:64 native-forward:128 native-compensate:16 native-compensate:128 native-forward:128@strict4 native-forward:128@strict64 mongo-forward:16 mongo-forward:128 admission:128 snapshot:64 replay:10000 replay:50000 native-forward:128" scripts/perf/saga-js-scan.sh
```

档位后缀决定参与方的提交方式和 short 池：

| 写法 | 提交方式 | short 池 |
| --- | --- | --- |
| 不带后缀的原生档 | pipelined + 异步完成 | 生产缺省 GOMAXPROCS = 4 |
| `@strict<N>` | strict（`ROOST_SAGA_PT_STRICT=1`） | N 个 worker |
| `@noadmission` | pipelined + 异步完成，关准入 | 生产缺省 GOMAXPROCS = 4 |
| `mongo-forward`、`replay` | 没有 Nest 参与方，后缀不适用 | — |

`framework/saga` 真实用例的参与方缺省就是 pipelined + 异步完成。设 `ROOST_SAGA_PT_STRICT=1` 会让整批真实用例（包括 kill -9 子进程）改用 strict。`TestRealJetStreamParticipantKill9Strict` 固定用 strict，覆盖 strict 路径的真实崩溃重启。

## 限制

- 只在 macOS 单机上测过。Linux、跨机部署和云 Mongo 都没有测。
- 以单样本为主，不同时段之间波动约 25%。最终一轮 c128 的两个样本相差 0.6%。
- 测量机同时运行其他应用，负载 2～7。绝对数值只适合和同一时段的对照比较。
- 和原型剩下约 20～28% 的差距，除 P=16 的约 10% 外没有再拆分。
- 测量时，异步完成是 Nest 引擎级开关：saga 进程里用户自己声明 pipelined 的 handler 也会在完成池上跑 AfterCommit。现在的 Nest 已改为按 handler 生效，只有被点名的原生步骤和自己声明 `AsyncCompletion` 的 handler 走完成池，见 [SAGA.md](../framework/SAGA.md) 的“异步完成按 handler 生效”。
