# Gate 输入丢拍计数

`scripts/perf/gate-mixed.sh` 用一个真实账号、一个 Player 打共享 World 热点，统计客户端按目标频率发输入时漏掉了多少拍、各因为什么。在 macOS 本机、100/s 目标下，漏掉的拍全部是 `slow_round_trip`：上一笔请求的往返超过了 10ms 间隔，往返的主体是锁内等 strict WAL 的 fsync。这是一个单请求在途的诊断，结果只说明丢拍从哪来，不能当作多玩家容量或时延结论。

依赖准备好之后，最短用法是 `bash scripts/perf/gate-mixed.sh`。环境变量和连跑五轮的命令见“复跑”一节。

测量时间：计数自检在 2026-11-14 测量；100/s 的五轮正式运行和两轮诊断在 2026-11-18 测量。

## 诊断怎么跑

客户端和服务端在同一个 Go 测试进程里。链路是真实的：账号、TCP Gate、NATS、WAL、Mongo 都用真的。脚本实际跑的是 `./codegen/internal/roost` 下的 `TestGateGeneratedBusinessConsumer`。

负载期间同时运行正式的 10Hz heartbeat，每 20 拍修改一次 World，即 5% 的心跳会写数据。

客户端按目标间隔算下一次发送时间。每次 `send()` 都要等上一笔 PB 应答，以及对应的 EntitySync 解码完成，才会返回。所以同一时刻只有一条请求在途。

醒来时如果已经晚过一个间隔，客户端跳过错过的输入槽位，不追发。这是 `Dropped` 唯一增加的地方。

负载结束后，测试再提交一笔双实体事务，用来核对持久化后的终值。因此报告里 `final_verification_requests=1`，并且必须满足：

```text
Scheduled = Completed - final_verification_requests + Dropped
```

不满足时测试失败，报 `pacing counters do not balance: scheduled=… completed=… dropped=…`。原因合计不等于 `Dropped` 时，测试报 `drop reasons do not balance`。

## 读丢拍原因

`drop_reasons` 把 `Dropped` 按原因拆开，合计等于 `Dropped`。每个未发槽位只记一个原因。

先看这一拍有没有等过定时器：

- 等过定时器、醒来已晚过一个间隔，记 `client_beat_lag`。
- 没等定时器，说明是上一笔 `send()` 本身把节拍拖过了间隔。这时按上一笔在途期间的服务端信号，从上到下取第一个命中的原因。

| 原因 | 含义 |
| --- | --- |
| `client_beat_lag` | 落后来自压测端的定时器或调度 |
| `deadline_expired` | Robot 请求超时。`send` 遇到超时会直接失败，所以通过的报告里这一项是 0 |
| `admission_reject` | Nest 三个池的准入拒绝有增量 |
| `heartbeat_skipped_beat` | heartbeat 跳拍有增量 |
| `slow_round_trip` | 以上信号都没有，只是往返慢 |

落后可能是连续几笔稍慢的往返累积出来的。这时原因记在把节拍推过间隔的那一笔上。这些原因都不是 Gate 或网络丢包。

## 读其他诊断字段

| 字段 | 含义 |
| --- | --- |
| `drop_detail` | 往返类丢拍里，应答段（PB 请求到应答）和 Sync 段（应答到 Delta 解码）哪段更长，分别记在 `round_trip_response_dominant` 和 `round_trip_sync_dominant`；上一笔在途期间 heartbeat 修改过 World 的次数记在 `round_trip_with_heartbeat_mutation` |
| `drop_events` | 前 256 次丢拍的现场 |
| `load_timers` | 负载区间内进程级计时指标的次数与均值，例如 `player_tcp_dispatch_duration`、`nest.handler.lock_hold`、`nestwal.fsync.duration`。其中 max 是进程启动以来的值 |

`signals` 是几组独立计数：

| 字段 | 含义 |
| --- | --- |
| `signals.client_pacing_missed` | 客户端未发的槽位数，和 `Dropped` 相同 |
| `signals.request_rejected` | 收到的业务拒绝。它包括业务本身的拒绝，不能全部解释为队列满 |
| `signals.nest_admission_rejected` | 负载开始后 Nest 三个通道的容量拒绝增量 |
| `signals.request_deadline` | Robot 已发请求的超时 |
| `signals.request_other_error` | Robot 已发请求的其他错误 |
| `signals.heartbeat` | 正式 Driver 的独立计数：上一拍在途、队列满、拒绝、重投和各种丢弃原因。停止阶段也保留原始字段，正常停止时的丢弃不算业务丢包 |

这些计数来自不同的层，可能相关，但不能相加。

**客户端落后仍可能是慢的服务端应答或 Sync 造成的。** 计数标明了来源，并不排除服务端瓶颈。判断时要同时看 PB / Sync 延迟、Nest 等待和投影诊断。

## 报告文件

| 文件 | 何时写 | `verified` |
| --- | --- | --- |
| `result.json` | 测试通过后 | `true` |
| `result.json.load-phase.json` | 负载结束、排空之前（`phase=before_drain`） | `false` |
| `result.json.failure.json` | 负载开始后测试失败（`phase=failed`） | `false` |

三份报告都保留丢拍原因。失败报告里的数据只能用来排查，不能当作通过的结果。

## 复跑

脚本不会启动或停止依赖。运行前准备隔离的 Mongo 副本集、Redis 和 NATS，并设置 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR`、`ROOST_DATAENGINE_IT_NATS_URL`。

在没有其他编译、race 测试或索引任务时运行，并记录机器的 load 与 swap。下面的命令连跑五轮：

```sh
export GOWORK=off GOFLAGS=-p=2
for round in 1 2 3 4 5; do
  ROOST_PERF_CPU=0 ROOST_PERF_LABEL="gate-drop-$round" \
  ROOST_GATE_LOAD_RATE=100 ROOST_GATE_LOAD_SECONDS=30 \
    bash scripts/perf/gate-mixed.sh
done
```

| 环境变量 | 默认值 | 作用 |
| --- | --- | --- |
| `ROOST_PERF_LABEL` | `gate-mixed-<时间戳>` | 输出目录名，只能含字母、数字、`_`、`-`；目录已存在时脚本退出 |
| `ROOST_PERF_CPU` | `0` | 传给 `GOMAXPROCS` |
| `ROOST_GATE_LOAD_RATE` | `100` | 目标输入频率（次/秒） |
| `ROOST_GATE_LOAD_SECONDS` | `30` | 负载时长（秒） |

每轮的 `result.json`、`environment.txt` 和 `test.log` 写在 `artifacts/perf/gate/<ROOST_PERF_LABEL>/`。脚本结束时会校验 `verified`、原因合计和上面的平衡式，并打印每类 Sync 事件的 p99 / max、各原因计数和独立信号。

## 结果

### 计数自检：1000/s、3 秒

这两次运行故意把目标设得高于单在途请求能维持的速率，用来制造大量漏发槽位，检查计数和数据一致性。它们不是容量或时延测量。

条件：独立 offset 18000 的完整 mirror 环境，`GOMAXPROCS=0`，1000/s 目标，3 秒。测量时机器上同时有编译在跑。当时丢拍还没有按原因拆分，表里“客户端未发”就是 `Dropped`。

| 运行 | Scheduled | Completed（含核对） | 客户端未发 | Nest 拒绝 / 请求拒绝 / 超时 | Heartbeat 投递 / 执行 |
| --- | ---: | ---: | ---: | --- | --- |
| 1 | 2998 | 294 | 2705 | 0 / 0 / 0 | 30 / 30 |
| 2 | 2993 | 317 | 2677 | 0 / 0 / 0 | 30 / 30 |

两次脚本都退出 0。Sync Full / Delta / Remove、重连，以及最终的 Mongo / WAL 数据核对都通过。

### 100/s、30 秒

条件：macOS 26 arm64（Apple M5，10 核）本机，私有依赖。机器不空闲：桌面应用常驻，swap 已用约 6.7G / 8G。用上面“复跑”一节的命令串行跑五轮（1～5）。之后用同样的参数加 `load_timers` 再跑两轮诊断（6、7），拆分往返的组成。“负载”列是每轮前后的系统 load。

| 轮 | 负载（前→后） | Scheduled | 丢拍 | 原因 | PB p50 / p99 / max（ms） | 丢拍前一笔应答中位（ms） |
| --- | --- | ---: | ---: | --- | --- | ---: |
| 1 | 6.54→5.67 | 3000 | 48 | slow_round_trip 48 | 7.80 / 18.48 / 25.15 | 15.31 |
| 2 | 6.41→5.30 | 3000 | 58 | slow_round_trip 58 | 8.51 / 18.48 / 29.83 | 17.65 |
| 3 | 5.30→6.48 | 3000 | 49 | slow_round_trip 49 | 7.80 / 18.48 / 23.95 | 15.72 |
| 4 | 6.48→6.10 | 3000 | 73 | slow_round_trip 73 | 8.51 / 18.48 / 63.99 | 17.53 |
| 5 | 6.10→5.84 | 3000 | 88 | slow_round_trip 88 | 8.51 / 18.48 / 21.22 | 16.61 |
| 6（诊断） | 4.69→5.36 | 2999 | 283 | slow_round_trip 283 | 8.51 / 21.95 / 30.41 | 17.48 |
| 7（诊断） | 5.36→4.11 | 3000 | 297 | slow_round_trip 297 | 9.27 / 21.95 / 28.44 | 17.75 |

七轮共 896 个未发槽位，全部是 `slow_round_trip`。`client_beat_lag`、`admission_reject`、`deadline_expired`、`heartbeat_skipped_beat` 都是 0。heartbeat 300 拍全部投递并执行，没有跳拍。Nest 准入拒绝、请求拒绝、超时和错误都是 0。

全部丢拍都是应答段占大头。Sync 段最长一次 13.2ms，其余不超过 7ms。上一笔在途期间 heartbeat 修改过 World 的只有每轮 1～9 次，不是主因。

诊断轮 6 / 7 的往返组成（负载区间均值）：

| 层 | 指标 | 轮 6 / 轮 7 |
| --- | --- | --- |
| Gate 分发 | `player_tcp_dispatch_duration` | 9.98 / 10.25ms |
| 其中 `handlerAddExp` 锁持有 | `nest.handler.lock_hold` | 8.94 / 9.39ms |
| 其中 WAL fsync | `nestwal.fsync.duration` | 5.66 / 5.82ms（max 18.2 / 18.8ms） |

两轮的 fsync 次数是 2731 / 2718，约等于提交数。每笔 strict 提交做一次 fsync，单条在途时没有组提交可以合并。

作为对照，我们在同一数据卷上单独测了“追加 300 字节 + `File.Sync`”，2000 次跑两遍，没有其他负载进程。darwin 上 `File.Sync` 走 `F_FULLFSYNC`。结果 p50 3.74ms，p99 4.6～4.8ms，max 9.7～11.0ms，2000 次里超过 10ms 的有 0～1 次。负载中的 WAL fsync 均值约是它的 1.5 倍，尾部到 18ms。探针代码和原始数据没有随仓库发布。

以上各轮的原始 `result.json` 和日志也没有随仓库发布。

### 结论

在这个环境下，丢拍全部来自上一笔 PB 往返超过 10ms 间隔。往返的主体是 `handlerAddExp` 在锁内等 strict WAL 的 `F_FULLFSYNC`，均值约 5.7ms，约占锁持有时间的 60%。其余是 Gate、NATS、Nest 和 Sync。

往返均值约 8～10ms，贴着 10ms 间隔。尾部 p99 在 18～22ms，每次越过间隔就丢一拍。所以同样的参数下，丢拍数在 48～297 之间，对环境很敏感。

锁内等持久是 strict 的契约。单个热点实体每次 fsync 只能提交一条，这是 strict 的固有代价，见 [Nest 流水线提交](../../../framework/NEST_PIPELINED_COMMIT.md)。需要吞吐的热点写应该选 pipelined 加异步完成。

## 限制

- 这是单账号、单请求在途的有目标频率循环。目标间隔和往返均值相当时，它本身就维持不了指定的实际输入速率。不要用它的结果推算多玩家容量。
- 100/s 的数据只在 macOS 本机、`F_FULLFSYNC` 下测过。Linux 上 fsync 一般远快于 `F_FULLFSYNC`，还没有测。
- 负载中 fsync 比独立探针慢约 1.5 倍、尾部到 18ms，来源没有逐项拆分。可能是同盘 Mongo 副本集的 journal、投影写入或其他进程争用。
- 诊断轮 6 / 7 的丢拍是前五轮的 3～6 倍，PB p50 / p99 也偏高。原因没有核对，可能是当时环境里有别的磁盘活动。
- 1000/s 计数自检运行时机器上同时在编译，那两次的数字只用来核对计数平衡。
