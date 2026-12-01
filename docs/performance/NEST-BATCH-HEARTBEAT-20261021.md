# Nest 批量心跳作业压测

本文测量心跳改用 Nest 批量作业投递（`heartbeat.delivery: batch`，底层是 `nest.DispatchTryBatch`）之后，进程 CPU 和普通业务消息延迟怎么变化。5 万实体、100ms 心跳、全部移动时，现行缺省参数（批 64、组 4、时间片 100µs）把进程 CPU 从逐个单目标 `Dispatch` 的 3.00 核降到 1.52 核，普通业务消息 p99 从 0.095ms 升到 0.104ms。数据来自一台 macOS / arm64 机器，心跳回调是几十纳秒的内存计算，Linux 和真实业务回调没有测。要改心跳投递方式或批量作业参数时先读本文。

缺省已经是批量投递，不用配置。要退回逐拍单目标投递，把配置 `heartbeat.delivery` 设为 `dispatch`。这一项启动时确定，运行期不切换。

随仓样本在 [benchmarks/nest-batch-heartbeat-20261021](benchmarks/nest-batch-heartbeat-20261021/)。“批量入队、逐个执行”（方案 D）的前置实验在本篇 [§6](#6-前置实验-d批量入队逐个执行)，随批量作业一起合入的“worker 同锁取下一项”的微基准也在那里。

## 结论

现行缺省是批量投递，参数是组 4、时间片 100µs、批 64（§3F）。依据是 §3G 的同时段 3 轮对照：组 4 / 100µs 的业务 p99 在批量组合里最低（0.104ms，组 4 / 200µs 是 0.149ms），进程 CPU 与组 4 / 200µs 相同（1.52 对 1.48 核，在噪声内）。和单目标 `Dispatch` 相比，批量投递省约一半进程 CPU，驱动 CPU 降约 81%，业务 p99 只高 9%。

早先在组 8 / 200µs 下做的对比（§3～§3D）结论更保守：进程 CPU 有明显下降，但只在一半测量时段里接近 Y；业务 p99 在宿主较稳定的时段里是 X 的约 3 倍（0.08 → 0.24ms）。跳拍、准入失败、快池拒绝全部为 0。普通短 handler 不退化，反而快约 10%。后来按 §3A、§3B 的方向调小组和时间片，§3G 里批量投递相对 X 的 p99 差距缩小到 +9%。

### 测试组

| 组 | 含义 |
| --- | --- |
| X0（改前） | 改前二进制 `07ea71b9`，每拍每个到期登记一条单目标 `nest.Dispatch` |
| X | 被测二进制，同样逐个单目标 `Dispatch`（`HB_MODE=x`） |
| Y | 成本参照：一批登记打成一条消息投给“承载实体”，承载 handler 直接对目标 `TryLock`。它绕过了目标实体的 Nest 语义，结果不能直接采用，原因见 [HB-STRUCTURES-20261021](HB-STRUCTURES-20261021.md) 的“Y 在 roost Nest 锁模型下能否成立”一节 |
| C | 批量作业（`HB_MODE=c`）：每 `HB_BATCH` 个到期登记交给一个 `DispatchTryBatch` |
| 无心跳 | 不挂心跳，只有业务消息（`HB_MODE=none`），作基线 |

### 组 8 / 200µs 下的判据结果

被测是 main `b86c4fa4`，参数是当时的组 8、时间片 200µs、批 64。

| 判据 | 状态 | 依据 |
| --- | --- | --- |
| 进程 CPU 明显接近 Y | 部分：时段 A 成立、时段 B 不够 | 100% 移动：时段 A（第 1～2 轮）X 3.42～3.48 / Y 0.33 / C 0.91 核，C 去掉了 X−Y 差距的 81%；时段 B（第 3 轮起，含补充轮）X 3.03 / Y 0.93 / C 1.76 核，只去掉 60%（§3、§3A） |
| 业务 p99 不差于 X | 不成立 | 时段 B 补充轮 100%：X 0.078 / C 0.235ms（3 轮都在 0.23～0.25）；时段 A 第 2 轮 C 0.113 < X 0.190；20% 移动 3 轮里 C 两次差于 X。差距随时间片变化（100µs 0.19、200µs 0.24～0.25、400µs 0.33ms），是批量作业占着 worker 的时间片决定的（§3B） |
| 跳拍 / 准入失败 / 快池拒绝 | 全部为 0 | 正式 28 次、补充 21 次、对照 15 次、profile 5 次 |
| 普通短 handler 不退化 | 成立 | 普通 Nest 微基准 base `07ea71b9` → main 几何平均 −9.9%（同锁取下一项等改动在内），没有一项变慢（§3C） |
| 语义 | 完成 | 23 条变异核对（§5） |

### 两个宿主时段

正式对比第 2 轮末尾（00:28 左右）之后，所有组的进程 CPU 分成了两档：

- “无心跳”基线 0.05 → 0.21～0.22 核。
- Y 100% 0.33 → 0.93～0.96 核。
- C 100% 0.91 → 1.76～1.81 核。
- X 100% 反而 3.42 → 3.03～3.06 核。

业务 p99 也整体变了（Y 0.026 → 0.09～0.13ms）。门控看不到非 go 负载，1 分钟 loadavg 在两个时段都是 2.6～5.7，没有对应的跳变。

轻负载组（none / Y / C）CPU 翻倍，重负载组（X）不升反降。这像是 Go 调度器空转的代价随宿主状态变了：macOS 上 `runqgrab` 的 `usleep` 在 §3D 的 profile 里占 X 的 52%、C 的 35%。原因尚未确认。所以下文的结论按同一时段内的相对位置给，两个时段分开列，不跨时段比。

## 1. 被测与环境

- 被测：分支 `perf/nest-batch-heartbeat`（基于 `07ea71b9`），改前对照二进制 `07ea71b9`（X0）。
- 测量时间与版本：§3～§3D 是 2026-10-22 在合入后的 main `b86c4fa4` 上测的（X / Y / C 与 final 微基准），X0 与 base 微基准仍是 `07ea71b9`，样本在 [rerun-20261022](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/)。§3G 是 2026-10-22 晚在 main `3d727c2f` 上测的。§3' 是 2026-10-21 的单次样本。
- 机器：Apple M5（10 核），32 GB，macOS / arm64，`go1.27.2`，GOMAXPROCS=10。
- 门控：同机还有别的构建和测试。`scripts/foreign.sh` 看到别的 go 构建、测试、压测进程或 `dsymutil`，就等待，或作废这次运行再重跑。它看不到非 go 负载。
- 夹具：[gameplay/heartbeat/internal/bench/delivery_test.go](../../gameplay/heartbeat/internal/bench/delivery_test.go)。口径与 [HB-STRUCTURES-20261021](HB-STRUCTURES-20261021.md) 的“负载与测量口径”一节相同：5 万实体、100ms 登记、10ms 分辨率、1 个驱动、5000 条/s 业务消息、快池 8 worker、队列 65536、3s 预热 + 15s 测量，handler 是 memory 元信息。
- `HB_MODE=c` 每 `HB_BATCH`（缺省 64）个到期登记一次 `DispatchTryBatch`。
- 新增两列输出。`c_converted_per_s` 是 Nest `DispatchLaneStats.TryBatchConverted` 在测量窗口内的增量 / 秒，也就是“冲突转单目标”的次数 / 秒。另一列是 `c_handed_back_total`。

## 2. 设计阶段的探索性测量

原型完成后跑过几次 1s 预热 + 3s 测量的探索性运行。当时宿主 loadavg 约 7.6，没有门控，数据不进结论，只用来改了两处设计：

1. 批量作业与普通作业共用一条就绪 FIFO 时，100% 移动下业务 p99 是 2.1ms。原因是驱动一格一次准入约 78 个批量作业，之后的业务消息要等整格。改为两条就绪链交替取之后，同条件下是 0.16ms。
2. 逐目标取放派发队列锁时，CPU profile 里 `Mutex.lockSlow` 累计约占 13%，全部在批量作业的执行循环里。改为 8 个一组认领后，同条件下进程 CPU 1.32 → 0.95 核（同时段 Y 0.45～0.54、X 3.58 核）。剩下的大头是 Go 调度器找活（`findRunnable` 65%，其中 macOS 上 `runqgrab` 的 `usleep` 53%），与 §6 方案 D 前置实验的观察相同。Linux 上没有测。

## 3. 正式对比（3 轮，中位数 [最小–最大]）

按 §4 的脚本跑：`run-formal.sh` 3 轮，轮内轮转顺序。每次运行前等 30 秒没有外来 go 进程，运行中采到就作废重跑，这一组作废过 1 次“无心跳”基线。第 1 轮 C 100% 那一次与一次短编译 / 基准重叠，门控没采到，已剔除，并在最后补跑一次（r4，[redo-c100.sh](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/redo-c100.sh)）。运行开始时 1 分钟 loadavg 2.89～5.70。

| 文件 | 内容 |
| --- | --- |
| [formal-raw.jsonl](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/formal-raw.jsonl) | 全部原始行 |
| [formal.jsonl](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/formal.jsonl) | 进表的行 |
| [formal-summary.md](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/formal-summary.md) | 汇总 |
| [formal-runs.log](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/formal-runs.log) | 运行记录，含每次的 loadavg |

| 组 | 移动 | 次数 | 进程 CPU 核 | 驱动 CPU 核 | 业务 p99 ms | 业务 p99.9 ms | 迟到 p50 / p99 ms | 间隔 p99 ms | 快池等待峰值 | 冲突转单目标/s |
| --- | ---: | ---: | --- | --- | --- | --- | --- | --- | --- | --- |
| 无心跳 | — | 3 | 0.05 [0.05–0.22] | 0 | 0.027 [0.026–0.097] | 0.04 [0.04–0.24] | — | — | 3 [1–17] | — |
| X0（改前） | 20% | 3 | 0.97 [0.94–1.74] | 0.167 [0.149–0.318] | 0.222 [0.091–0.671] | 0.59 [0.34–1.42] | 2.15 / 3.14 | 100.7 | 971 | — |
| X | 20% | 3 | 0.85 [0.82–1.67] | 0.153 [0.152–0.329] | 0.059 [0.056–0.235] | 0.19 [0.18–0.81] | 1.91 / 2.81 | 100.4 | 697 | — |
| Y | 20% | 3 | 0.25 [0.13–0.40] | 0.007 [0.003–0.014] | 0.095 [0.037–0.100] | 0.28 [0.12–0.36] | 1.14 / 1.77 | 100.5 | 15 | — |
| C | 20% | 3 | 0.33 [0.24–0.60] | 0.024 [0.015–0.050] | 0.099 [0.065–0.157] | 0.36 [0.11–0.37] | 1.29 / 2.58 | 100.9 | 33 | 0.5 [0.4–0.6] |
| X0（改前） | 100% | 3 | 4.35 [4.21–4.38] | 0.770 [0.702–0.800] | 0.375 [0.369–0.453] | 1.00 [0.85–1.75] | 6.29 / 10.70 | 101.2 | 1978 | — |
| X | 100% | 3 | 3.42 [3.06–3.48] | 0.757 [0.635–0.775] | 0.159 [0.090–0.190] | 0.75 [0.73–0.79] | 6.38 / 10.50 | 101.4 | 1350 | — |
| Y | 100% | 3 | 0.33 [0.33–0.96] | 0.015 [0.015–0.086] | 0.026 [0.026–0.133] | 0.04 [0.04–1.25] | 2.63 / 2.89 | 100.2 | 77 | — |
| C | 100% | 3 | 1.79 [0.91–1.81] | 0.246 [0.119–0.251] | 0.238 [0.113–0.272] | 0.55 [0.18–1.19] | 5.93 / 8.69 | 102.3 | 77 | 3.7 [1.3–3.9] |

跳拍、准入失败、业务失败、快池拒绝全部为 0。中位数跨了两个宿主时段（见“两个宿主时段”），下面按轮列出（进程 CPU 核 / 业务 p99 ms）：

| 移动 | 轮（时段） | X0 | X | Y | C |
| --- | --- | --- | --- | --- | --- |
| 20% | r1（A） | 0.94 / 0.091 | 0.82 / 0.059 | 0.13 / 0.037 | 0.33 / 0.099 |
| 20% | r2（A） | 0.97 / 0.222 | 0.85 / 0.056 | 0.25 / 0.100 | 0.24 / 0.065 |
| 20% | r3（B） | 1.74 / 0.671 | 1.67 / 0.235 | 0.40 / 0.095 | 0.60 / 0.157 |
| 100% | r1（A） | 4.35 / 0.369 | 3.48 / 0.159 | 0.33 / 0.026 | （剔除） |
| 100% | r2（A） | 4.38 / 0.375 | 3.42 / 0.190 | 0.33 / 0.026 | 0.91 / 0.113 |
| 100% | r3（B） | 4.21 / 0.453 | 3.06 / 0.090 | 0.96 / 0.133 | 1.79 / 0.272 |
| 100% | r4 补跑（B） | — | — | — | 1.81 / 0.238 |

### 3A. 同时段补充轮（100% 移动，3 轮轮转）

为了在同一宿主时段里确认相对位置，正式对比、微基准、profile 和对照组之后又跑了一组。脚本 [run-supp.sh](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/run-supp.sh)，汇总 [supp-summary.md](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/supp-summary.md)。loadavg 2.01～3.46，属于时段 B，3 轮之间很稳定。

| 组 | 进程 CPU 核 | 驱动 CPU 核 | 业务 p50 / p99 / p99.9 ms | 迟到 p99 ms | 快池等待峰值 | 冲突转单目标/s |
| --- | --- | --- | --- | --- | --- | --- |
| 无心跳 | 0.21 [0.21–0.21] | 0 | 0.029 / 0.071 / 0.15 | — | 3 | — |
| X | 3.03 [2.99–3.04] | 0.623 | 0.014 / 0.078 / 0.33 | 10.30 | 1058 | — |
| Y | 0.93 [0.93–0.94] | 0.075 | 0.027 / 0.089 / 0.97 | 6.33 | 75 | — |
| C（组 8、时间片 200µs、批 64，当时的实现） | 1.76 [1.74–1.78] | 0.243 | 0.022 / 0.235 [0.232–0.252] / 0.57 | 8.68 | 71 | 3.6 |
| C 时间片 100µs | 1.72 [1.70–1.77] | 0.220 | 0.021 / 0.189 [0.188–0.193] / 0.52 | 8.26 | 75 | 2.3 |
| C 组 4 | 1.67 [1.67–1.72] | 0.153 | 0.021 / 0.187 [0.178–0.188] / 0.41 | 8.78 | 75 | 3.2 |
| C 组 16 | 1.77 [1.64–1.79] | 0.299 | 0.023 / 0.316 [0.302–0.325] / 0.79 | 8.45 | 103 | 3.7 |

同一时段内，C 比 X 省 42% 进程 CPU（3.03 → 1.76 核），离 Y 还差 0.83 核（X 与 Y 差 2.10 核）。业务 p99 是 X 的 3 倍。驱动 CPU 只有 X 的 39%。

### 3B. 批大小 / 时间片对照（100% 移动，3 轮轮转，时段 B）

脚本 [run-sweep.sh](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/run-sweep.sh)，汇总 [sweep-summary.md](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/sweep-summary.md)，loadavg 2.56～4.55。批大小用 `HB_BATCH` 调。时间片是常量 `tryBatchSlice`（`framework/nest/try_batch.go`），组大小是常量 `tryBatchGroup`，这两项都是改常量后另编的二进制，没有入库。§3A 的组 4 / 组 16 也是这样编的。

| 配置 | 准入/s | 进程 CPU 核 | 驱动 CPU 核 | 业务 p99 / p99.9 ms | 迟到 p99 ms | 冲突转单目标/s |
| --- | --- | --- | --- | --- | --- | --- |
| 批 32 | 15680 | 1.84 [1.81–1.89] | 0.339 | 0.195 / 0.46 | 8.73 | 2.1 |
| 批 64（当时及现行缺省） | 7865 | 1.88 [1.78–1.90] | 0.260 | 0.254 / 0.66 | 8.90 | 4.0 |
| 批 128 | 3970 | 1.91 [1.80–1.92] | 0.183 | 0.282 / 0.69 | 8.68 | 3.9 |
| 时间片 100µs（批 64） | 7870 | 1.86 [1.74–1.92] | 0.251 | 0.215 / 0.53 | 9.21 | 2.8 |
| 时间片 400µs（批 64） | 7870 | 1.86 [1.83–1.91] | 0.270 | 0.328 / 0.77 | 8.64 | 4.2 |

进程 CPU 在这几个参数上几乎不动（1.84～1.91 核，在噪声内）。

业务 p99 跟着“一个 worker 一次被批量作业占住多久”走。时间片越长、批越大、组越大，p99 越高：时间片 100 / 200 / 400µs 对应 0.215 / 0.254 / 0.328ms，组 4 / 8 / 16 对应 0.187 / 0.235 / 0.316ms。批越小，准入次数越多，驱动 CPU 越高。

参数上的结论：

- 批大小 64 不用改。批 32 只在 p99 上好 0.06ms，驱动 CPU 却 +30%；批 128 两头都不好。
- 时间片改 100µs、组改 4，各能把 p99 降约 20%，CPU 不变或略降，但单独一项都到不了 X 的 0.08ms。两项合起来的结果见 §3G。

### 3C. 普通 Nest 微基准（base `07ea71b9` / final `b86c4fa4`，交替 10 遍，`-test.cpu=4,10`）

结果在 [micro-benchstat.txt](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/micro-benchstat.txt)，原始数据是同目录的 `micro-base.txt` / `micro-final.txt`。loadavg 3.13～7.20，没有作废。

| 基准 | 4 核 | 10 核 |
| --- | --- | --- |
| `DispatchCompare/noop` uniform / colliding_ids / hot_id | −18.2% / −18.6% / −11.3% | −10.3% / −10.9% / −11.4% |
| `DispatchCompareMicro` cpu_10us / cpu_50us | −2.1% / −1.3% | −4.3% / −1.6% |
| `DispatchCompareProducers` p1 / p16 | −17.0% / −18.3% | −18.6% / −15.1% |
| `ClientRequestSingle` | −2.7% | −1.6% |
| `NestHotPath` single async=false / true | −2.7% / −11.0% | −7.0% / −10.4% |
| 几何平均（sec/op） | −9.9%（completed/s +13.1%） | |

全部 p=0.000～0.009，没有一项变慢。这一组量的是 `07ea71b9` → main 的总变化。`take` 多出的一次“批量链是否为空”判断、worker 同锁取下一项、分片登记表都在里面，收益不能单独归给其中某一项。

### 3D. profile（100% 移动，与正式测量分开，各 10 秒）

用 `run-prof.sh` 采集，文本在 [rerun-20261022/prof](benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/prof/)。profile 运行本身的 CPU 是 X 3.09 / C 1.81 / Y 1.00 / X0 3.95 核（时段 B），不进正式表。

| 项 | X（单目标 `Dispatch`） | C（批量作业） |
| --- | --- | --- |
| 采样总量 | 38.2s / 13.2s = 2.89 核 | 22.9s / 13.2s = 1.73 核 |
| 调度器找活 `findRunnable`（其中 `runqgrab` 的 `usleep`） | 72%（52%） | 44%（35%） |
| worker 执行 `dispatchQueue.work` | 20%（`dispatchNest` 11.6%） | 48%（`runTryBatchLocked` 47%，逐目标执行 `tryBatchExec.run` 39%） |
| 逐目标开销里较大的几项 | — | `entity.NewGuardScope` 9.3%、`tryLockTryBatchTarget` 8.8%、`fctx.CurrentContext`（`InIOWorker` 的按 goroutine 查表）6.9%、`invokeTryBatchTransaction` 7.3% |
| mutex 等待（`-mutexprofilefraction 5`） | 4.2s，主要在 `Dispatch` 准入的 `q.mu` | 8.6s，93% 在 worker 的 `runTryBatchLocked`（按组认领 / 结束时取 `q.mu`） |

C 把调度器空转从 X 的大头降了下来，这是 CPU 收益的主要来源。C 剩下的成本一半在逐目标执行：实体锁、guard scope、fctx 查表、事务包装。另外 8 个 worker 按组争派发队列锁。

组越小，取锁越多。但组 4 比组 8 的 p99 好、CPU 略低（§3A），与锁争用的方向相反。所以 p99 主要由“一次占用 worker 多久”决定，不是由锁决定。

### 3E. 两种投递方式的取舍

这一节按组 8 / 200µs 时的数据比较两种投递方式。

- 单目标 `Dispatch`：业务 p99 最低，同时段约 0.08ms。代价是心跳多花约 1.3～2.5 核（5 万实体 100ms、100% 移动的规模）。
- 批量作业：进程 CPU 约 −40%（时段 B）～ −70%（时段 A）。普通业务消息 p99 从约 0.08ms 升到约 0.24ms，把时间片调到 100µs 或把组调到 4 后约 0.19ms（p99.9 0.33 → 0.4～0.5ms），都在亚毫秒。

macOS 的 `usleep` 计入 CPU，可能高估 X 的调度器成本，也就高估了 C 的收益。

### 3F. 缺省参数的调整

`heartbeat.delivery` 的缺省改成了 `batch`，同时调参压低普通业务消息的 p99。各项的变化和依据：

| 项 | 改前 | 改后 | 依据 |
| --- | --- | --- | --- |
| `heartbeat.delivery`（`wiring/heartbeat` 声明、生成配置） | `dispatch` | `batch` | 批量作业省约一半进程 CPU，p99 代价在亚毫秒（§3E、§3G） |
| `heartbeat.DefaultDelivery`（`Config.Delivery` 空值、`ParseDelivery("")`；手写接线的 game-demo 也随之走批量） | `DeliveryDispatch` | `DeliveryBatch` | 两处“缺省”保持一致 |
| `tryBatchGroup`（`framework/nest/try_batch.go`） | 8 | 4 | §3A 同时段 3 轮：组 4 / 8 / 16 业务 p99 0.187 / 0.235 / 0.316ms，进程 CPU 1.67 / 1.76 / 1.77 核，驱动 CPU 0.153 / 0.243 / 0.299 核 |
| `tryBatchSlice` | 200µs | 100µs | 100µs 单项 p99 −15%～−20%（§3A 0.189、§3B 0.215ms）；与组 4 合起来时，§3G 同时段 3 轮业务 p99 0.104 对 0.149ms，进程 CPU 1.52 对 1.48 核 |
| `beatBatchSize`（`gameplay/heartbeat`） | 64 | 64（不变） | §3B：批 32 驱动 CPU +30%，128 两头都不好 |

`framework/nest` 的 `TestTryBatchParametersAreTheMeasuredDefaults` 固定了组大小和时间片的现行值，改这两个常量要同步改这个测试。

#### 中途停下的一轮（不作结论）

在 §3G 之前开始过一组同时段对照（`cdefault-20261022/run-cdefault.sh`），只完成了第 1 轮的 4 次就停了。这一轮没有 X 与组 8 / 200µs 的同时段对照，不作结论，原样留在 [stopped-round1.jsonl](benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/stopped-round1.jsonl)。运行开始时 1 分钟 loadavg 3.9～4.9，门控作废并重跑过 2 次。

| 组（旧标签） | 进程 CPU 核 | 业务 p99 ms | 迟到 p99 ms | 跳拍 / 准入失败 |
| --- | --- | --- | --- | --- |
| 组 8、100µs（`Cs100`） | 1.35 | 0.124 | 7.32 | 0 / 0 |
| 组 4、200µs（`Cg4`） | 1.44 | 0.183 | 9.18 | 0 / 0 |
| 组 4、100µs（`Cs100g4`） | 1.52 | 0.103 | 6.64 | 0 / 0 |
| 无心跳 | 0.14 | 0.075 | — | — |

#### 复跑 §3G 的参数对照

条件：100% 移动，3 轮、轮内轮转、同一时段。门控同 §3，另加 `foreign-ext.sh` 的一条：用户目录、临时目录、brew 下 CPU>20% 的可执行文件也算外来负载。记录 loadavg、进程 CPU、业务 p99、迟到 p99、跳拍与准入失败。

组合有六个：X（单目标 `Dispatch` 对照）、组 4 / 200µs、组 8 / 200µs、组 4 / 100µs、组 8 / 100µs、无心跳。选法是在进程 CPU 不明显回升的前提下，取业务 p99 最低的组合。

`run-cdefault.sh` 按文件名取四个二进制：`bin-final.test` 是组 4 / 200µs（X 与无心跳也用它），`bin-g8.test` 是组 8 / 200µs，`bin-s100.test` 是组 4 / 100µs，`bin-s100g8.test` 是组 8 / 100µs。现行源码是组 4 / 100µs，所以先把时间片改回 200µs 再编：

```sh
S=<scratch>/cdefault; mkdir -p $S/meas
cp docs/performance/benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/{run-cdefault.sh,foreign-ext.sh} \
   docs/performance/benchmarks/nest-batch-heartbeat-20261021/scripts/agg.py $S/
F=framework/nest/try_batch.go
b() { GOWORK=off go test -c -o $S/$1 ./gameplay/heartbeat/internal/bench; }
sed -i '' 's/^const tryBatchSlice = 100 \* time.Microsecond/const tryBatchSlice = 200 * time.Microsecond/' $F; b bin-final.test   # 组 4、200µs
sed -i '' 's/^const tryBatchGroup = 4/const tryBatchGroup = 8/' $F; b bin-g8.test                                               # 组 8、200µs
sed -i '' 's/^const tryBatchSlice = 200 \* time.Microsecond/const tryBatchSlice = 100 * time.Microsecond/' $F; b bin-s100g8.test # 组 8、100µs
sed -i '' 's/^const tryBatchGroup = 8/const tryBatchGroup = 4/' $F; b bin-s100.test                                             # 组 4、100µs（现行缺省）
git checkout $F && git status --porcelain                              # 必须干净；编完再起压测，压测期间不要在本机编译
nohup caffeinate -i $S/run-cdefault.sh $S $S/meas 3 > $S/meas/nohup.out 2>&1 &
python3 $S/agg.py $S/meas/delivery.jsonl
```

### 3G. 组大小与时间片的同时段对照

- 测量时间与版本：2026-10-22 晚 20:31～20:47，同一时段；main `3d727c2f`，工作树干净。
- 二进制：按上面的命令先编好 4 个，再起压测，编译期间不测。四个是组 4 / 200µs（当时的缺省）、组 8 / 200µs、组 4 / 100µs、组 8 / 100µs。X 与“无心跳”用 `bin-final.test`（`HB_MODE=x` / `none`）。
- 运行：`run-cdefault.sh` 3 轮、轮内轮转，门控 `foreign-ext.sh`，作废并重跑过 2 次。
- 负载：100% 移动、5 万实体 100ms、5000 条/s 业务消息。
- 宿主：运行开始时 1 分钟 loadavg 3.38～6.78。宿主常驻 sysmond、WindowServer、CorpLink，空载约 3～4。
- 样本：汇总 [night-summary.md](benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/night-summary.md)，原始 [night-delivery.jsonl](benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/night-delivery.jsonl)，运行记录（含每次开始 / 结束的 loadavg）[night-runs.log](benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/night-runs.log)。

| 组 | 进程 CPU 核 | 驱动 CPU 核 | 业务 p50 / p99 / p99.9 ms | 迟到 p50 / p99 ms | 间隔 p99 ms | 快池等待峰值 | 冲突转单目标/s |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 无心跳 | 0.19 [0.18–0.20] | 0 | 0.026 / 0.098 [0.089–0.135] / 0.27 | — | — | 21 | — |
| X（单目标 `Dispatch`） | 3.00 [2.92–3.01] | 0.626 | 0.013 / 0.095 [0.094–0.103] / 0.53 | 7.37 / 10.90 | 101.5 | 2894 | — |
| 组 4 / 200µs | 1.48 [1.47–1.53] | 0.119 | 0.018 / 0.149 [0.149–0.152] / 0.22 | 5.65 / 7.14 | 101.5 | 78 | 2.6 |
| 组 8 / 200µs（最初的参数） | 1.52 [1.51–1.54] | 0.170 | 0.017 / 0.163 [0.159–0.264] / 0.28 | 4.77 / 7.04 | 101.3 | 64 | 3.7 |
| 组 4 / 100µs（现行缺省） | 1.52 [1.49–1.53] | 0.115 | 0.018 / **0.104 [0.103–0.134]** / 0.18 | 6.29 / 8.23 | 101.4 | 76 | 1.7 |
| 组 8 / 100µs | 1.41 [1.33–1.57] | 0.162 | 0.017 / 0.159 [0.132–0.165] / 0.82 | 5.73 / 8.13 | 102.0 | 156 | 2.3 |

按轮列出（进程 CPU 核 / 业务 p99 ms，括号内是该次开始时的 1 分钟 loadavg）：

| 组 | 第 1 轮 | 第 2 轮 | 第 3 轮 |
| --- | --- | --- | --- |
| X | 3.01 / 0.094（5.23） | 3.00 / 0.095（3.67） | 2.92 / 0.103（4.23） |
| 组 4 / 200µs | 1.53 / 0.152（4.12） | 1.48 / 0.149（4.54） | 1.47 / 0.149（4.43） |
| 组 8 / 200µs | 1.52 / 0.264（5.33） | 1.54 / 0.163（3.53） | 1.51 / 0.159（4.91） |
| 组 4 / 100µs | 1.53 / 0.134（3.90） | 1.52 / 0.104（4.05） | 1.49 / 0.103（3.38） |
| 组 8 / 100µs | 1.33 / 0.159（3.38） | 1.57 / 0.132（3.50） | 1.41 / 0.165（6.78） |
| 无心跳 | 0.18 / 0.089（3.85） | 0.19 / 0.098（4.20） | 0.20 / 0.135（5.58） |

18 次运行的跳拍、准入失败、业务失败、快池拒绝全部为 0。

结果：

1. 组 4 + 时间片 100µs 最好，现在是缺省。三轮里它的业务 p99 每轮都是批量组合里最低（0.134 / 0.104 / 0.103ms；组 4 / 200µs 是 0.152 / 0.149 / 0.149ms，中位数 −30%），p99.9 也最低（0.18ms）。进程 CPU 与组 4 / 200µs 相同：1.52 对 1.48 核，逐轮 1.53 / 1.52 / 1.49 对 1.53 / 1.48 / 1.47，差 0.04 核，在噪声内。驱动 CPU 0.115 对 0.119 核。代价是心跳迟到 p99 7.14 → 8.23ms（+1.1ms），因为时间片短，批量作业放回队列的次数多。间隔 p99 不变（101.4ms）。
2. 批量作业相对 X（同一时段）：进程 CPU 3.00 → 1.48 核（组 4 / 200µs，−51%）/ 1.52 核（组 4 / 100µs，−49%）。驱动 CPU 0.626 → 约 0.12 核（−81%）。业务 p99 0.095 → 0.149ms（组 4 / 200µs，+57%）/ 0.104ms（组 4 / 100µs，+9%）。业务 p99.9 批量反而更低（X 0.53ms，单次最高 7.18ms）。心跳迟到 p99 X 10.90ms，批量 7～8ms。组 4 / 100µs 的业务 p99 已接近“无心跳”基线（0.098ms，逐轮 0.089～0.135），剩下的差距在宿主噪声量级。
3. 组 8 / 100µs 的 p99（0.159）不比组 8 / 200µs（0.163）好多少，p99.9 反而最差（0.82）。两项里组 4 是主要的一项，和组 4 合起来时 100µs 才明显起作用。这与 §3A / §3B 的方向一致：组越小、时间片越短，p99 越低。§3F 中途停下的那一轮里，组 4 / 100µs 也是最低（0.103ms）。
4. 本时段 X 的进程 CPU（3.00 核）与 §3A 的时段 B（3.03 核）同档，“无心跳”0.19 核也同档，没有再出现 §3 的时段 A。

## 3'. 单次样本（每组 1 次，不作结论）

汇总 [paused-round1-summary.md](benchmarks/nest-batch-heartbeat-20261021/paused-round1-summary.md)，原始 [paused-round1.jsonl](benchmarks/nest-batch-heartbeat-20261021/paused-round1.jsonl)，运行记录 [paused-round1-runs.log](benchmarks/nest-batch-heartbeat-20261021/paused-round1-runs.log)。保留作对照。

| 组 | 移动 | 进程 CPU 核 | 驱动 CPU 核 | 业务 p99 ms | 迟到 p50 / p99 ms | 冲突转单目标/s | 跳拍 / 准入失败 / 快池拒绝 |
| --- | ---: | ---: | ---: | ---: | --- | ---: | --- |
| X0（改前） | 20% | 1.18 | 0.218 | 0.978 | 2.27 / 7.53 | — | 0 / 0 / 0 |
| X | 20% | 1.10 | 0.211 | 0.196 | 2.55 / 5.61 | — | 0 / 0 / 0 |
| Y | 20% | 0.31 | 0.010 | 0.122 | 1.12 / 1.81 | — | 0 / 0 / 0 |
| C | 20% | 0.45 | 0.037 | 0.100 | 1.92 / 2.99 | 0.1 | 0 / 0 / 0 |
| X0（改前） | 100% | 4.16 | 0.696 | 0.563 | 7.93 / 16.0 | — | 0 / 0 / 0 |
| X | 100% | 3.24 | 0.700 | 0.875 | 7.62 / 78.8 | — | 0 / 0 / 0 |
| Y | 100% | 0.44 | 0.031 | 0.178 | 4.37 / 7.01 | — | 0 / 0 / 0 |
| C | 100% | 1.33 | 0.162 | 0.172 | 5.89 / 7.61 | 3.7 | 0 / 0 / 0 |

X 100% 这一次的迟到 p99 78.8ms、间隔 p99 128ms 是长尾。方案 D 前置实验里 X 也出现过同类离群，原因尚未确认。这一轮的“无心跳”基线被门控作废（同时有外来 `go build ./...`），所以没有基线。

## 4. 复跑步骤

脚本在 [benchmarks/nest-batch-heartbeat-20261021/scripts](benchmarks/nest-batch-heartbeat-20261021/scripts/)。在一个独立目录 `$S` 里跑，门控会按路径排除这个目录下自己的二进制：

```sh
S=<scratch>/hbrun; mkdir -p $S && cp docs/performance/benchmarks/nest-batch-heartbeat-20261021/scripts/* $S/
# 改前对照（X0）与改后二进制
git worktree add --detach <scratch>/basewt 07ea71b9
(cd <scratch>/basewt && GOWORK=off go test -c -o $S/bin-base.test ./gameplay/heartbeat/internal/bench \
   && GOWORK=off go test -c -o $S/nest-base.test ./framework/nest)
GOWORK=off go test -c -o $S/bin-final.test ./gameplay/heartbeat/internal/bench
GOWORK=off go test -c -o $S/nest-final.test ./framework/nest
git worktree remove --force <scratch>/basewt
# 正式对比（3 轮 × 20%/100% × X0/X/Y/C + 每轮无心跳基线）→ 普通 Nest 微基准（base / final 交替 10 遍）→ profile（与正式测量分开）
mkdir -p $S/formal && nohup caffeinate -i $S/chain.sh $S > $S/chain.out 2>&1 &   # chain.sh 等 formal 完成再接 micro 与 prof
nohup caffeinate -i $S/run-formal.sh $S $S/formal 3 > $S/formal/nohup.out 2>&1 &
# 汇总
python3 $S/agg.py $S/formal/delivery.jsonl
"$(go env GOPATH)/bin/benchstat" $S/micro/base.txt $S/micro/final.txt
go tool pprof -top -cum $S/bin-final.test $S/prof/C.cpu
```

| 脚本 | 做什么 |
| --- | --- |
| `run-formal.sh` | 每次运行前等 30 秒没有外来 go 进程，运行中每 5 秒检查，采到就作废重跑；轮内轮转顺序。约 27 次 × 50 秒 |
| `run-micro.sh` | 与 §6 方案 D 前置实验同一组基准：`DispatchCompare` noop 三种 ID 分布、`DispatchCompareMicro` 10 / 50µs、`DispatchCompareProducers` 1 / 16、`ClientRequestSingle`、`NestHotPath` 单目标 8 worker。`-test.cpu=4,10`，base / final 交替 10 遍 |
| `run-prof.sh` | 100% 移动的 X、C、Y、X0 与 20% 移动的 C，各一次 10s CPU + mutex profile；计数写 `profile-runs.jsonl`，不进正式表 |

现行夹具已停用 `HB_MODE=y`，跑到 Y 组会直接失败。`run-formal.sh` 的 `COMBOS` 和 `run-prof.sh` 的循环里都还有 Y 这一项，而 `run-formal.sh` 把失败当作作废、无限重跑，所以复跑前先从这两个脚本里删掉 Y。

批大小用 `HB_BATCH` 调。组大小 `tryBatchGroup` 和时间片 `tryBatchSlice` 是常量，要改源码重编，做法见 §3F 的“复跑 §3G 的参数对照”。

## 5. 语义核对（变异测试）

批量作业是新功能，没有“修前”版本可以对照，所以用变异核对：把实现改成一个具体的错误版本，确认对应用例变红，再改回。脚本是 `scripts/mutate.py`，变异清单是 `scripts/muts-final.json`，用法是 `python3 mutate.py <变异清单> <输出文件>`。`mutate.py` 里的仓库路径 `root` 按原机器写死，复跑前改成自己的检出。在最终代码上一次重跑的原文在 [mutations.txt](benchmarks/nest-batch-heartbeat-20261021/mutations.txt)。

23 条里 22 条变红，N10 仍绿，原因见表。

| 编号 | 变异 | 用例 | 修前（变异后）失败文本 |
| --- | --- | --- | --- |
| N1 | 冲突时直接执行而不排队 | `TestTryBatchConflictRunsAfterAdmittedSameIDJob` | `beat on A ran before the admitted same-ID jobs: [beat:A beat:C]` |
| N2 | 执行期间不认领 | `TestTryBatchClaimQueuesLaterSameIDJobBehindTheBeat` | `while the beat runs: running=2 blocked-on-predecessor=0, want 1 and 1 ...` |
| N3 | 转单目标被准入拒绝当作转成功 | `TestTryBatchConversionRejectedIsHandedBack` | `timed out waiting for hand-back` |
| N4 | 各目标共用第一项 Params | `TestTryBatchKeepsPerTargetTransactionSemantics` | `values e1=12 e2=11 e3=11, want 12 10 11 (e2 rolled back alone)` |
| N5 | 不检查时间片 | `TestTryBatchYieldsWorkerAfterTimeSlice` | `ordinary message ran at position 20 behind the batch backlog ...` |
| N6 | 不检查 fence | `TestTryBatchRefusesTargetsAfterFence` | `timed out waiting for hand-back`（handler 照常执行） |
| N7 | 批量与普通作业同一条 FIFO | `TestTryBatchAlternatesWithOrdinaryJobs` | `ordinary message waited behind the batch backlog: [beat ×10 biz]` |
| N8 | 两类都有时总先取普通作业 | `TestTryBatchAlternatesWithOrdinaryJobs` | `batch job starved behind the ordinary backlog: [biz ×10 beat]` |
| N9 | 批量作业不计入 pending | `TestTryBatchDrainsOnShutdown` | `shutdown did not drain` |
| N10 | 去掉执行器的 `loadedGetter` | `TestTryBatchReadsOnlyLoadedTargets` | 仍绿：强制点是 `entity.LoadedEntitiesOnly` 对业务 worker 身份的判断，包装只是防御；用例按契约检查保留 |
| N11 | 慢池目标也进 short | `TestTryBatchHandBackReasonsAndPoolRouting` | `pools [long-entity on short ...], want [long-entity on long ...]` |
| N12 | Await 不拒绝批量作业 | `TestTryBatchHandBackReasonsAndPoolRouting` | `pools [... await=allowed ...], want [... await=rejected ...]` |
| H1 | Nest 冲突直接执行 | `TestConflictingBeatRunsRightAfterTheAdmittedMessage` | `events [beat]: the beat ran before the already admitted message` |
| H2 | 驱动不看在途标志 | 同上 | `stats {Delivered:3 Executed:1 ... DroppedDuplicate:2 ...}` |
| H3 | 交回只清在途不计跳拍 | `TestConflictingBeatIsSkippedOnlyWhenAdmissionRefuses` | `stats {... SkippedQueueFull:0 ...} inflight=false warns=0` |
| H4 | Remote 托管实体也走批量 | `TestRemoteHeartbeatFollowsOwnershipWithoutDoubleBeats` | `remote entity: invalid ownership transition: unknown -> draining` |
| H5 | “不在内存”按跳拍计 | `TestBeatOfAnUnloadedInstanceIsDroppedWithoutColdLoad` | `runs 0 stats {... SkippedRejected:1 ... DroppedNotLoaded:0 ...}` |
| S1 | `SetDelivery` 不检查已启动 | `TestDeliveryIsChosenOnceBeforeStart` | `SetDelivery changed the delivery of a running driver` |
| S2 | Init 不把 `heartbeat.delivery` 交给驱动 | `TestModReadsTheDeliveryOnce` | `heartbeat.delivery="batch": driver delivery "dispatch", want "batch"` |
| S3 | 批量方式下客户端不支持时静默退回单目标 | `TestDeliveryIsChosenOnceBeforeStart` | `Bind a client without try-batch support in batch delivery = <nil>` |
| F1 | `Refreeze` 不清 `Frozen` | `TestRefreezeStartsANewExecutionInTheSameContext` | `Frozen after Refreeze = 1, the previous execution's value` |
| F2 | 批量作业逐目标不 `Refreeze` | `TestEveryBeatFreezesItsOwnBusinessTime/batch` | `r0 and r1 share Beat.Now ...: each beat must freeze its own business time` |
| G1 | 去掉 `Reg.GoString`（慢派发 trace 按反射打印 `*Reg`） | `TestRegFormatsWithoutReadingMutableState`（`-race`） | `WARNING: DATA RACE` |

另有三条变异不在 `muts-final.json` 里，记在对应提交的说明里：“worker 同锁取下一项”的两条（持锁调用出队后动作导致死锁、出队后动作早于结束作业），以及分片登记表的一条（`Delete` 清空整片）。

## 6. 前置实验 D：批量入队、逐个执行

做选项 C（本文测量的批量心跳作业）之前，我们先试了做法 D：消息批量入队，但仍逐个执行。D 没有达标，没有合入 main。其中只有“worker 结束一项后在同一次持锁里取下一项”留了下来，随选项 C 一起合入。

D 的原型代码在分支 `perf/nest-dispatch-batch`，不在 main。原始报告、jsonl、profile、trace 和脚本保存在一个固定提交里：[样本与脚本](https://github.com/tjbdwanghaibo/roost-core/tree/603ec537068a672ba5806d058e154526dd38a3a4/docs/performance/benchmarks/nest-dispatch-batch-20261021)，[原报告](https://github.com/tjbdwanghaibo/roost-core/blob/603ec537068a672ba5806d058e154526dd38a3a4/docs/performance/NEST-DISPATCH-BATCH-20261021.md)。

### 做法

- `NestMgr.DispatchBatch` 批量准入。每项仍走单条的 `admitLocked`，64 项一块，一块持一次锁。解锁后每条通道 Signal min(新就绪数, worker 数) 次。
- 批量作业单独一条就绪链，与普通作业交替取。
- 普通作业在同一实体上等着一个还没开始的批量作业时，把那个批量作业“提升”，按普通作业的级别优先执行。
- worker 结束一项后在同一次持锁里取下一项，并按份额一次多取几项。

这些改动不改变语义。

### 结果

判据有三条：进程 CPU 接近 Y，业务 p99 不差于 X，语义不变。D 没有达到。

5 万实体、100ms 登记时的进程 CPU（核）：

| 移动 | X | D | Y |
| --- | ---: | ---: | ---: |
| 100% | 3.80 | 3.38 | 0.71 |
| 20% | 1.25 | 1.11 | 0.29 |

D 只省下 X 与 Y 差距的 11～17%。省下的主要是驱动 CPU（0.73 → 0.15 核），worker 侧几乎没省。

业务 p99 与 X 同量级。不做“提升”时是 2.2～2.6ms。

摘要见 [dispatch-d/delivery-summary.md](benchmarks/nest-batch-heartbeat-20261021/dispatch-d/delivery-summary.md)。

### 原因

下面的分析依据一次 CPU profile 和一次执行追踪。

D 确实把两项开销降了约 8 倍：派发队列锁争用，以及每条消息一次的 worker 停放 / 唤醒。阻塞事件从 X 的约 24.6 万次降到 D 的约 3.1 万次。

但 X 的大头不在这里，而在逐作业的 Nest 执行开销：

- 新建 fctx 上下文。
- Guard 作用域和“当前消息”两个按 goroutine 登记的全局 `sync.Map`。
- 事务。
- 指标标签拼接。

这些开销又引起 Go 调度器空转。macOS 上 `runqgrab` 的 `usleep(3)` 计入 CPU，约占 X 的 52%。Linux 上预计不会占这么多。

把那两个 `sync.Map` 换成分片表的实验，让 X 从 3.80 核降到 3.28 核（−14%）。这个改动后来随选项 C 合入，就是现在的分片登记表 `goroutine.LocalMap`。

### 留下来的改动

worker 结束一项后在同一次持锁里取下一项，对普通短 handler 是净收益：

| 指标 | 变化 |
| --- | --- |
| 纯 Nest 微基准几何平均 sec/op | −7.7% |
| 完成 p99 | −13.8% |
| 空 handler | −6%～−17% |
| 10µs 以上的 handler | 无可测影响 |
| 同步 Request | 无变化 |
| B/op、allocs/op | 不变 |

对比方式是改前 `be5a76f5` 与原型分支交替跑 6 遍。benchstat 输出见 [dispatch-d/micro-benchstat.txt](benchmarks/nest-batch-heartbeat-20261021/dispatch-d/micro-benchstat.txt)。

D 的其余部分都没有进 main：`DispatchBatch`、批量就绪链、提升、一次多取。之后做的是 [HB-STRUCTURES](HB-STRUCTURES-20261021.md) 第 6 节里的选项 C，也就是本文测量的批量心跳作业。

## 限制

### 测量环境与口径

- 结论只对本机（见第 1 节）和本夹具成立。
- 测量期间宿主出现过两个时段，进程 CPU 和业务 p99 整体跳变，原因尚未确认。比较数字时只比同一时段内的相对位置，不要跨时段比绝对值。
- 数据只在 macOS / arm64 上测过。macOS 上 `runqgrab` 的 `usleep` 计入 CPU，可能高估单目标 `Dispatch` 的调度器成本，也就高估了批量作业的 CPU 收益。Linux 上调度器空转的占比可能不同，在 Linux 上依据这些数字做决定或部署前，先按第 4 节的步骤在 Linux 上复测 X / C / Y。
- §2 的探索性测量没有门控，§3' 的 2026-10-21 样本每组只有 1 次，这两部分都不作结论。
- 选定现行参数的 §3G 是单时段、每组 3 次。

### 负载覆盖

- 心跳回调是几十纳秒的内存计算，handler 是 memory 元信息。真实移动回调（5～20µs、带事务）下 C 与 X 的差距会缩小，要按自己的回调成本复测再定。夹具的 `HB_CB_US` 开关可以用来近似。
- 热点实体（同一实体收到高频业务消息）下的冲突转单目标比例和业务延迟没有测，有这类负载时要单独压测，夹具的 `HB_HOT`、`HB_HOT_SHARE` 开关可以用来近似。已测的冲突转单目标频率是：2026-10-22 补测每秒 0.4～4.2 次，§3' 的 2026-10-21 样本每秒 0.1～3.7 次，负载是 5000 条/s 业务消息打到 5 万实体。

### 批量投递的代价与约束

- 批量作业剩余 CPU 的一半在逐目标执行（实体锁、guard scope、fctx 查表、事务包装），另有 worker 按组争派发队列锁，测量时这两处都没有做优化。
- 时间片 100µs 比 200µs 的心跳迟到 p99 高约 1.1ms（7.14 → 8.23ms），因为批量作业放回队列的次数更多。
- Remote 托管实体的拍照旧走单目标 `Dispatch`，享受不到批量作业的 CPU 收益。
- 批量投递要求 Bind 的客户端实现 `nest.TryBatchDispatcher`（`*nest.NestMgr` 实现了）。只实现 `nest.Client` 的包装要显式设 `DeliveryDispatch`，否则 Bind 会返回错误。
- 单目标 `Dispatch` 偶尔出现心跳迟到长尾（一次 78.8ms），原因尚未确认。

### 复跑

- 组大小 `tryBatchGroup` 和时间片 `tryBatchSlice` 是编译期常量，要对照别的值只能改源码重编，改完缺省还要同步 `TestTryBatchParametersAreTheMeasuredDefaults`。
- Y 组用现行夹具不能复跑：`HB_MODE=y` 已停用，它绕过了 Nest 的锁契约，表里的 Y 数据只作历史成本参照。`run-formal.sh` 和 `run-prof.sh` 里还带着 Y 组，`run-formal.sh` 会对它无限重跑，复跑前要先删掉。
- `scripts/muts-final.json` 按当时的代码写。现行代码里 N5、N10、H2、H3、H4、H5、S3 的原文片段已经对不上，`mutate.py` 会在第一条对不上的变异处断言失败，复跑前要按现行代码改清单。
