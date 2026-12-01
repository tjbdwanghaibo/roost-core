# Interest 单写者重构前后对比

这份报告比较 Interest 改成单写者前后的性能：直接调用、视野操作和排队移动收进同一条日志，由政策阶段按序执行。结论是：业务线程上的 `Enter` / `Leave` / `SetObserverView` 不再等 AOI 批次，均值和 p99 降了一到两个数量级；Nest ApplySync 的改值到客户端延迟变好，ApplyAsync 持平；AOI 本身的计算量和 CPU 没变。ApplySync 16 视野仍然超周期，把结算计入预算之后，政策阶段回到预算附近，Flush 次数和帧数满额。要选 Interest 的应用模式、调 ApplySync 的视野上限，或者复跑这组对比时读这份报告。

测量时间与版本：2026-10-22，单机 macOS / arm64。改前 `494134ae`，改后 `11988df8`。第 7 节的预算对照是同日晚上在 `bb7a734f`、`be49684b` 和 `3d727c2f` 上测的。

随仓样本在 [benchmarks/interest-single-writer-20261022](benchmarks/interest-single-writer-20261022/)。

## 结论

| 预期 | 结果 |
| --- | --- |
| 1. 登记侧入口与基线同量级或更快，AOI 基准不变 | **成立**。政策阶段一直在跑时，业务线程上的一次直接调用：ApplySync 下 `Enter`+`Leave` 均值 23.4µs → 0.47µs、p99 55.9µs → 1.5µs、最大 4.1ms → 1.8ms；`SetObserverView` 最大 2.85ms → 17µs。AOI / Cluster 基准全部在 ±2% 内。视野登记表一类的小操作变慢了，每次多一条日志、多 2～3 次分配，例如 `SharedSpatialView/players=1` 226 → 451ns，绝对值是纳秒级 |
| 2. Nest 两种模式 P99 不高于改前；ApplySync 16 视野仍超周期 | **成立**。ApplySync 有改善，ApplyAsync 持平。原场景 Nest ApplySync 0 / 4 / 8 视野 P50 低 6～11ms、P99 低 4～8ms、新订阅全量 P99 低 19～32ms；ApplyAsync 各项在噪声内。16 视野 ApplySync（诊断构建）P99 126 → 128ms、政策阶段每 tick P95 29.7 → 38.1ms、帧数 197000 → 194991，仍超周期，而且比改前略差，见第 4 节 |
| 3. demo 登录风暴 handler P99 不再有 AOI 批次长度的尾巴 | **规模受限，没有可分辨的差异**，见第 6 节。80 个机器人同时登录，再多时 demo 的复制会话当时会因 `MaxObjects` 被关闭。进场景 handler 改后 3 次均值 0.10～0.32ms，改前 0.02～8.28ms：改前一次 8.28ms、最大 18.9ms，另两次与改后同量级。game 进程只有均值 / 最大，没有 handler 的 P99 直方图 |
| 业务 p99 / CPU | 服务端 CPU 秒数前后相同，±0.7s / 次，单次约 15s。`ErrInterestQueueFull` 为 0：夹具里任何 `QueueMove` 错误都会让运行失败，而所有运行都正常结束。队列峰值夹具不导出，没有数 |

## 读数前要知道的两点

**压测程序的 Nest 模式不再调 `Apply`。** 重构后 `Apply` 会在调用方线程执行已确认的排队移动。sync-aoi 的 Nest 模式原来每个 tick 末尾调一次 `interest.Apply()`，于是压测线程替政策阶段做了 AOI：Nest ApplySync 的政策阶段与 Flush 看上去变短（0 视野 Flush 11.0 → 7.0ms、政策 4.6 → 0.8ms），压测线程每 tick 多出 5～17ms。按这种方式跑出的第一遍对照作废，原文保留在 [aoi-o-harness-apply-summary.md](benchmarks/interest-single-writer-20261022/aoi-o-harness-apply-summary.md)。夹具修正是 `6cffbc03`，只改夹具：Nest 模式不调 `Apply`，业务路径本来也不调（`254d61cf`）。两边用同一份改过的压测程序重跑，本页的数都来自重跑。

**direct 基线的语义变了。** direct 模式下，直接调用不再在压测线程当场算 AOI，而是进日志，等压测线程调 `Apply()` 时（ApplySync）或由应用线程（ApplyAsync）执行。原场景 direct ApplySync 8 / 16 视野 P99 50.6 → 59.6ms、63.5 → 79.9ms，ApplyAsync 16 视野 61.0 → 72.3ms。压测线程每 tick 耗时在 ApplyAsync 下降了（16 视野 20.5 → 8.8ms，AOI 去了应用线程），ApplySync 下不变。**direct 不再是“AOI 全在压测线程”的下界，改后的 direct 行不能和改前或历史表的 direct 行直接比。**

## 1. 被测与方法

### 版本

- 改前 `494134ae`，改后 `11988df8`（main）。改后包含不稳定用例的修复 `d3a4486d`：异步模式已执行、未结算的命令计入 Drain。
- 两边的 sync-aoi 是同一份源码，`494134ae..11988df8` 没有改 `scripts/perf/sync-aoi`，再加上 `6cffbc03` 的夹具修正。
- ApplySync 16 视野超过 `SyncApplyMaxExtraViews`（8）。两边都用只把它改成 16 的诊断构建，与历史表同一做法，诊断构建没有入库。

### 机器

Apple M5（10 核）、32 GB、macOS / arm64、go1.27.2。sync-aoi 每个进程 GOMAXPROCS 4。

### sync-aoi

- 原场景：`-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50`，`-views-per-player` 0 / 4 / 8 / 16 × `-apply-mode sync|async` × Nest / direct（`-nest=false`）。
- 小块场景：在原场景上另加 `-world=4000 -block=20 -enter-radius=30 -leave-radius=36 -move-amplitude=10 -entities=50000`，4 / 8 视野。
- 每次 200 个测量 tick，约 15 秒。每个配置 2 轮，轮内轮转，base / after 的先后按轮交替。
- 门控：每次运行前等 10 秒没有外来 go 进程。运行中每 2 秒检查一次，并采样服务端 / 客户端进程 CPU（`ps` 累计 CPU 时间，含预热）。采到外来进程就作废重跑，这组数据没有作废的运行。
- 脚本 [run-aoi.sh](benchmarks/interest-single-writer-20261022/run-aoi.sh)，汇总 [agg-aoi.py](benchmarks/interest-single-writer-20261022/agg-aoi.py)。

口径与第 4 节引用的“两种应用模式”历史对照表相同：

| 列 | 口径 |
| --- | --- |
| 改值→客户端 | `state_change_to_client_ms` |
| Flush 均值 | `FlushDuration / FlushCalls` |
| 政策阶段 | 每 tick 的 P95 |
| 压测线程每 tick P50 | `interest.Move` + `Apply` |

sync-aoi 进程以非零码退出，是它自己的 50ms 延迟门槛（`50ms latency gate failed; reports retained`）。报告完整，按正常样本处理。每次运行的 `manager_last_error` 都是停机时的 `sync admission ... context canceled`，两边相同。

### policy 基准

用 `go test -c` 编出两个测试二进制，`-bench . -benchmem -count=1`，base / after 交替 10 遍，脚本 [run-policy.sh](benchmarks/interest-single-writer-20261022/run-policy.sh)。

另加的两条基准写在压测专用文件 [extra_bench_test.go.txt](benchmarks/interest-single-writer-20261022/extra_bench_test.go.txt) 里。它只用两边都有的 API，编进两边的测试二进制，没有作为测试入库：

| 基准 | 做什么 |
| --- | --- |
| `BenchmarkXDirectCallUnderPolicy` | 1000 个玩家，后台一直“提交 200 条移动 + Flush”。业务 goroutine 上逐次计时一次 `SetObserverView` 或一对 `Enter` + `Leave`，报均值、p99、最大 |
| `BenchmarkXSyncFlushBacklog` | ApplySync 下积压 4096 条（4 × `BatchSize`）已确认移动，测第一次 Flush 的耗时，以及“第一次 Flush + `Drain`”的总耗时 |

### 宿主负载

运行开始时的 1 分钟 loadavg：sync-aoi 原场景 1.84～4.73，小块场景 1.87～3.68，policy 基准 1.78～4.00。同时段宿主上还有其他程序在跑，门控只看得见外来 go 进程。

单机、每个配置 2 轮，P99 的轮间差是 1～9ms，16 视野更大。小于这个量级的差异不下结论。

## 2. sync-aoi 原场景

两轮均值，改前 → 改后：

| 视野 | 驱动 | 模式 | P50 ms | P99 ms | 帧数（应发 ≤200000） | Flush 均值 ms | 政策阶段 P95/tick ms | 压测线程 P50/tick ms | 新订阅全量 P99 ms | 服务端 CPU s |
| ---: | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | Nest | ApplySync | 35.6 → 29.6 | 62.3 → 57.4 | 90634 → 90540 | 10.8 → 10.7 | 6.9 → 7.2 | 0 → 0 | 55.5 → 36.8 | 4.8 → 4.8 |
| 0 | Nest | ApplyAsync | 34.1 → 34.3 | 61.4 → 61.0 | 90900 → 91100 | 9.1 → 9.2 | 3.5 → 3.7 | 0 → 0 | 56.2 → 57.3 | 5.2 → 5.2 |
| 0 | direct | ApplySync | 31.7 → 32.0 | 50.8 → 51.2 | 91625 → 91625 | 7.3 → 6.1 | 0 → 0 | 6.1 → 6.0 | 50.6 → 51.1 | 3.5 → 3.2 |
| 0 | direct | ApplyAsync | 31.7 → 32.1 | 50.4 → 50.6 | 91625 → 91625 | 7.4 → 7.4 | 0 → 0 | 6.3 → 2.7 | 50.2 → 50.6 | 3.6 → 3.7 |
| 4 | Nest | ApplySync | 39.7 → 30.8 | 65.8 → 58.2 | 190220 → 189988 | 15.9 → 15.9 | 8.5 → 8.7 | 0 → 0 | 67.5 → 37.3 | 8.7 → 8.7 |
| 4 | Nest | ApplyAsync | 36.5 → 36.6 | 63.9 → 64.3 | 190147 → 190169 | 13.0 → 12.8 | 4.3 → 4.2 | 0 → 0 | 61.6 → 62.4 | 9.6 → 9.5 |
| 4 | direct | ApplySync | 32.2 → 35.2 | 49.6 → 50.5 | 190716 → 190716 | 9.5 → 8.5 | 0 → 0 | 8.5 → 7.9 | 49.5 → 50.5 | 6.8 → 6.5 |
| 4 | direct | ApplyAsync | 32.2 → 32.5 | 49.6 → 50.0 | 190716 → 190716 | 9.4 → 9.5 | 0 → 0 | 8.7 → 3.3 | 49.5 → 49.9 | 7.2 → 7.2 |
| 8 | Nest | ApplySync | 46.7 → 35.8 | 76.6 → 72.0 | 200000 → 199674 | 23.6 → 23.8 | 12.5 → 12.8 | 0 → 0 | 74.5 → 42.5 | 13.8 → 13.9 |
| 8 | Nest | ApplyAsync | 40.9 → 41.4 | 72.1 → 70.2 | 199968 → 199958 | 18.6 → 18.8 | 6.1 → 6.1 | 0 → 0 | 68.1 → 65.8 | 14.6 → 14.8 |
| 8 | direct | ApplySync | 34.6 → 41.4 | 50.6 → 59.6 | 200000 → 200000 | 12.9 → 12.3 | 0 → 0 | 12.6 → 12.0 | 50.4 → 59.4 | 11.4 → 11.2 |
| 8 | direct | ApplyAsync | 34.6 → 35.2 | 51.1 → 53.0 | 200000 → 200000 | 13.0 → 12.8 | 0 → 0 | 12.7 → 5.0 | 51.2 → 53.0 | 11.3 → 11.4 |
| 16 | Nest | ApplySync（诊断构建） | 59.5 → 47.3 | 126.4 → 128.1 | 197000 → 194991 | 39.6 → 41.4 | 29.7 → 38.1 | 0 → 0 | 87.6 → 48.1 | 22.4 → 23.1 |
| 16 | Nest | ApplyAsync | 51.1 → 51.2 | 120.2 → 113.6 | 198500 → 198000 | 31.4 → 31.2 | 18.5 → 16.4 | 0 → 0 | 76.4 → 73.4 | 24.0 → 24.0 |
| 16 | direct | ApplySync（诊断构建） | 36.6 → 43.5 | 63.5 → 79.9 | 200000 → 200000 | 19.6 → 19.8 | 0 → 0 | 20.4 → 20.3 | 62.7 → 79.3 | 18.2 → 18.0 |
| 16 | direct | ApplyAsync | 36.6 → 40.7 | 61.0 → 72.3 | 200000 → 200000 | 19.8 → 20.2 | 0 → 0 | 20.5 → 8.8 | 62.0 → 70.9 | 18.1 → 18.2 |

逐轮数值见 [aoi-o-summary.md](benchmarks/interest-single-writer-20261022/aoi-o-summary.md)，每次运行一行的原始摘要见 [aoi-o-runs.jsonl](benchmarks/interest-single-writer-20261022/aoi-o-runs.jsonl)。

### 怎么读

- **Nest ApplySync 变好。** Flush 与政策阶段的耗时不变，AOI 计算量没变。但改值到客户端的整条分布前移，P50 低 6～12ms，新订阅全量 P99 低 19～40ms。两轮方向一致，小块场景也一样（第 3 节）。原因尚未确认。推测是改前有一部分事实，或它们带来的订阅，要多等一次 Flush 才被捕获；重构后直接调用、视野操作与排队事实在同一次政策阶段按序执行并结算。没有做逐帧追踪来证明。
- **Nest ApplyAsync 持平。** 所有差异都在两轮的轮间差以内。
- **业务线程不再等 AOI 批次。** Nest 模式下压测线程本来就不调 Interest，这一项看第 5 节的基准。

## 3. sync-aoi 小块场景

两轮均值，改前 → 改后：

| 视野 | 驱动 | 模式 | P50 ms | P99 ms | 帧数 | Flush 均值 ms | 政策阶段 P95/tick ms | 压测线程 P50/tick ms | 新订阅全量 P99 ms | 服务端 CPU s |
| ---: | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 4 | Nest | ApplySync | 35.3 → 29.5 | 61.2 → 56.4 | 80210 → 79922 | 10.3 → 10.1 | 5.6 → 6.0 | 0 → 0 | 56.2 → 35.6 | 5.8 → 5.7 |
| 4 | Nest | ApplyAsync | 33.9 → 34.1 | 60.9 → 60.9 | 80330 → 80173 | 8.6 → 8.7 | 1.7 → 1.6 | 0 → 0 | 55.9 → 55.4 | 6.6 → 6.6 |
| 4 | direct | ApplySync | 32.8 → 32.0 | 50.6 → 51.1 | 80240 → 80240 | 8.1 → 6.7 | 0 → 0 | 3.7 → 4.6 | 50.7 → 51.3 | 3.6 → 3.3 |
| 4 | direct | ApplyAsync | 32.7 → 32.9 | 50.6 → 51.1 | 80240 → 80240 | 8.0 → 8.1 | 0 → 0 | 3.8 → 1.3 | 50.6 → 51.2 | 3.6 → 3.8 |
| 8 | Nest | ApplySync | 35.6 → 30.0 | 61.9 → 57.3 | 119553 → 119584 | 11.1 → 11.4 | 6.0 → 6.5 | 0 → 0 | 53.0 → 32.7 | 5.6 → 5.7 |
| 8 | Nest | ApplyAsync | 34.4 → 34.5 | 61.2 → 61.5 | 119636 → 119494 | 10.6 → 10.5 | 2.0 → 1.8 | 0 → 0 | 52.6 → 52.8 | 6.7 → 6.7 |
| 8 | direct | ApplySync | 33.4 → 32.5 | 50.4 → 51.3 | 119597 → 119597 | 9.8 → 7.3 | 0 → 0 | 5.5 → 5.6 | 50.4 → 51.4 | 4.2 → 3.8 |
| 8 | direct | ApplyAsync | 33.7 → 33.9 | 50.3 → 51.0 | 119597 → 119597 | 10.0 → 9.9 | 0 → 0 | 5.9 → 1.9 | 50.4 → 50.7 | 4.4 → 4.5 |

逐轮数值见 [aoi-n-summary.md](benchmarks/interest-single-writer-20261022/aoi-n-summary.md)。

## 4. 16 视野与历史数字

历史表是早先“两种应用模式”对照的数字：2026-10-21 在 `b6ef5573` 上测，同一夹具口径、原场景。那时 sync-aoi 的 Nest 模式也调 `Apply`，但那时的 `Apply` 不执行排队事实，所以口径相同。

| 16 视野 | 历史（b6ef5573，2 样本） | 今天改前（494134ae） | 今天改后（11988df8） |
| --- | --- | --- | --- |
| Nest ApplySync（诊断构建）P99 ms | 150.1 / 144.3 | 122.2 / 130.6 | 132.5 / 123.6 |
| 同上 Flush 均值 ms | 47.3 / 45.7 | 39.4 / 39.9 | 42.2 / 40.6 |
| 同上 政策阶段 P95/tick ms | 38.8 / 39.0 | 31.1 / 28.2 | 38.3 / 38.0 |
| 同上 帧数 / Flush 次数 | 190000 / 195170；203～208 次 | 198000 / 196000；211 / 209 次 | 193000 / 196982；206 / 210 次 |
| Nest ApplyAsync P99 ms | 129.6 / 137.6 | 128.5 / 111.9 | 116.6 / 110.5 |
| 同上 Flush 均值 ms | 35.1 / 35.6 | 31.3 / 31.4 | 31.5 / 30.9 |
| direct P99 ms | 68.5 / 90.0 | 61.0～64.0 | 70.0～82.6（语义变化，不可直接比） |

- **ApplySync 16 视野仍超周期。** Flush 约 40ms、政策阶段 P95 约 38ms，贴着 50ms 周期，帧数与 Flush 次数不满。8 视野的阈值依据仍然成立。ApplyAsync 16 视野前后持平。
- **改后 ApplySync 16 视野比改前略差**：政策阶段 P95 +8ms、Flush +1.8ms，两轮都少 1～3 次 Flush。原因是改后的政策阶段按预算排空。预算是同步周期的一半（25ms），在 `11988df8` 上只在两步之间检查（`settleQueued`，`framework/sync/entitysync/policy/interest_queue.go`）。检查之后还有一步与结算，所以 16 视野时一次政策阶段可以到 38ms。改前每次政策阶段最多一批。16 视野超出 ApplySync 的上限（9），属于诊断构建，不影响缺省配置。第 7 节把结算也计入了预算，并重测了这一项。
- 今天两边都比历史数低约 10～20ms（Flush 与 P99）。历史数是另一时段、另一份代码，`b6ef5573` 之后还有别的改动，只看趋势。

## 5. policy 基准

benchstat 输出见 [policy-benchstat.txt](benchmarks/interest-single-writer-20261022/policy-benchstat.txt)，原始输出是 `policy-base.txt` / `policy-after.txt`。base / after 交替 10 遍。

| 基准 | 改前 | 改后 | 变化 |
| --- | --- | --- | --- |
| `XDirectCallUnderPolicy` sync / `SetObserverView` 均值 · p99 · 最大 | 128ns · 125ns · 2.85ms | 41ns · 42ns · 17µs | −68% · −66% · −99% |
| 同上 sync / `Enter`+`Leave` | 23.4µs · 55.9µs · 4.15ms | 0.47µs · 1.5µs · 1.77ms | −98% · −97% · −57% |
| 同上 async / `SetObserverView` | 355ns · 166ns · 7.94ms | 42ns · 208ns · 71µs | −88% · +25% · −99% |
| 同上 async / `Enter`+`Leave` | 29.0µs · 76.1µs · 10.3ms | 0.48µs · 1.7µs · 1.25ms | −98% · −98% · −88% |
| `XSyncFlushBacklog`（4096 条积压）第一次 Flush | 13.8ms（只应用一批 1024） | 47.2ms（一次排空） | +242% |
| 同上 第一次 Flush + `Drain` 总耗时 | 160.8ms | 47.2ms | −71% |
| AOI / Cluster（16 项） | — | — | 全部在 ±2% 内 |
| `RelationViewMemberChange` players=1 | 433 / 512ns | 630 / 712ns | +39～45%；players≥64 时 +0.5～4.7% |
| `RelationViewAttach` members=32 | 2.89µs | 3.27µs | +13%；members≥1024 持平 |
| `SpatialViewsPerPlayer` views=1 / 16 / 64 | 2.08 / 35.4 / 107µs | 2.36 / 38.0 / 113µs | +14% / +7% / +6% |
| `SharedSpatialView` players=1 / 64 / 1024 | 226ns / 2.73µs / 45.0µs | 451ns / 3.04µs / 46.1µs | +100% / +11% / +2% |

### 怎么读

- **登记侧入口的目标达成了。** 直接调用不再取应用侧锁，均值与 p99 降了一到两个数量级，最大值也从一个 AOI 批次的 ms 级降了下来。
- **`Enter`+`Leave` 改后最大仍有 0.5～2.5ms。** 两种模式的 20 个样本全部在 0.5ms 以上。这不是等应用侧锁：同一负载下 `SetObserverView` 的最大值只有 17～71µs。可能是 GC，或登记侧短锁在日志扩容时的停顿，尚未确认。
- **ApplySync 积压时第一次 Flush 变长，但排空总耗时短得多。** 改后一次 Flush 排空积压，受“周期一半”的预算约束，本基准的周期是 Manager 缺省值。改前一次 Flush 只应用一批，剩下的要等后续 Flush，本基准里 `Drain` 在批之间等周期。也就是说 Flush 变长了，但不再丢吞吐。
- **视野登记表一类的小操作变慢。** 每次操作现在多一条日志条目，`B/op` +38～960%、`allocs/op` +2～3。只有 1 个挂接玩家时相对变化大，绝对值是几百纳秒；挂接玩家多时被扇出成本淹没。

## 6. demo 登录风暴

样本在 [storm/](benchmarks/interest-single-writer-20261022/storm/)。

### 怎么测的

- 改前 / 改后各生成一个 game-demo 工程：`roost project new … -template game-demo --skip-deps`，`replace` 分别指回 `494134ae` 和改后的检出。
- 依赖用私有隔离环境 `wiring/scripts/integration/dataengine-env.sh`，端口偏移 26000，共十个进程。
- demo 的 loadtest 没有 `scene_view` 动作。两边的生成工程里打了同一处补丁 [patch-loadtest.py](benchmarks/interest-single-writer-20261022/storm/patch-loadtest.py)，没有并入 demo 模板。
- 场景是 [storm.yaml](benchmarks/interest-single-writer-20261022/storm/storm.yaml)：`connect` → `enter_game` → `scene_watch` → `scene_ready` → `scene_view` → 等 4 秒，让压测端指标能被抓到。
- 每次运行重启十个进程，指标从零开始。80 个机器人同时开始，每次换一批新玩家 ID。3 轮，先后交替，loadavg 1.6～2.2。

### 结果

| 指标 | 改前（r1 / r2 / r3） | 改后（r1 / r2 / r3） |
| --- | --- | --- |
| 机器人成功 | 80 / 80 / 80 | 80 / 80 / 80 |
| `handlerEnterScene`（进场景，Nest）均值 ms | 8.28 / 0.39 / 0.02 | 0.20 / 0.10 / 0.32 |
| 同上 最大 ms | 18.88 / 12.10 / 0.32 | 8.78 / 6.09 / 11.92 |
| `handlerRecordEnter` 均值 / 最大 ms | 8.79 / 18.86 · 7.72 / 14.87 · 8.52 / 20.09 | 8.54 / 18.75 · 8.24 / 18.49 · 8.09 / 13.26 |
| 玩家 TCP 分发 均值 / 最大 ms（全部消息） | 106.5 / 658 · 89.4 / 561 · 97.9 / 630 | 100.3 / 634 · 98.4 / 615 · 92.0 / 593 |
| 压测端 `scene_view` 往返 p99（2 的幂桶上界）ms | 8 / 2 / 1 | 1 / 1 / 1 |
| 压测端 `enter_game` 往返 p50 / p99（桶上界）ms | 512 / 1024（三次相同） | 512 / 1024（三次相同） |

这个规模下 AOI 批次很小，数据不足以下结论。改前只有第 1 次出现进场景 handler 均值 8ms，与改前“直接调用可能等一个 AOI 批次”一致；另两次与改后同量级。

登录往返主要花在账号登录与建角色链路上，TCP 分发均值约 100ms，两边相同。game 进程的 `nest_dispatch_cost` 只有计数 / 总和 / 最大，没有直方图，拿不到服务端 P99。压测端直方图是 2 的幂桶，只能看量级。

### 规模上限来自 demo 的配置

- 100 个机器人时，100 个复制会话全部因 `frame: object limit exceeded` 被关闭。
- 200 个机器人时，128 个会话被关闭，另有 72 个在 `connect` 失败。失败的 72 个是单 IP 连接上限 128 挡掉的，当次 game 指标 `player_tcp_connection_rejected_total{reason="per_ip"}` 为 72。
- 原因是所有玩家挤在同一出生点，加上附近的怪，超过了 Manager 的 `Limits.MaxObjects`（缺省 100），而 demo 的空间视野当时没有设 `MaxVisible`。Manager 这次没有改，两边都会这样。

现在的 demo 已经给主视野设了 `MaxVisible` 64，开地形的普通场景是 128。会话持有的对象超过 `MaxObjects` 时，Manager 也改成超额降级，不再关会话。按现在的代码复跑，这一节的规模上限不会再以同样方式出现。

## 7. ApplySync 预算计入结算

第 4 节里，16 视野 ApplySync 的政策阶段 P95 到了 38ms，因为预算只在两步之间检查，检查后还有一整步与结算。`be49684b`（改前 `bb7a734f`）让预算把结算也算进去：按单位耗时估计下一步，预计执行下一步加结算会超出预算就停。预算停下时记 `entitysync.interest.budget_stop.total`。

测之前预期的代价是：预算停下时 AOI 可见性滞后一两个周期，改值→客户端 P99 可能不降反升。实测结果见 7.1 的“与预期对照”。

### 每次运行记录的指标

- 每次运行开始时的 `sysctl -n vm.loadavg`。
- 改值→客户端 P50 / P99、帧数、Flush 均值与次数、政策阶段每 tick P95。
- `entitysync.interest.log_backlog`（运行末的值）和 `entitysync.interest.budget_stop.total`。
- `entitysync.interest.policy_duration` / `settle_duration` 的 P95。

### 复跑命令

同机同时段，改前 / 改后交替各 2 轮。门控同第 1 节：每次运行前等 10 秒没有外来 go 进程，运行中采到就作废重跑。

```sh
# 两份检出：$WT/base 是 bb7a734f，$WT/after 是 be49684b（各自 git worktree add --detach）
for w in base after; do
  (cd "$WT/$w" && GOWORK=off go build -o "$BIN/aoi-$w" ./scripts/perf/sync-aoi)
  # 16 视野诊断构建：只把 SyncApplyMaxExtraViews 改成 16，不入库
  (cd "$WT/$w" && sed -i '' 's/SyncApplyMaxExtraViews     = 8/SyncApplyMaxExtraViews     = 16/' framework/sync/entitysync/policy/interest.go \
     && GOWORK=off go build -o "$BIN/aoi-$w-d16" ./scripts/perf/sync-aoi && git checkout framework/sync/entitysync/policy/interest.go)
done
ARGS="-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50 -apply-mode=sync -nest=true"
export GOMAXPROCS=4 GOWORK=off
for r in 1 2; do
  order="base after"; [ $r -eq 2 ] && order="after base"
  for v in 16 0 8; do for w in $order; do
    bin="$BIN/aoi-$w"; [ $v = 16 ] && bin="$BIN/aoi-$w-d16"
    echo "$w v$v r$r loadavg=$(sysctl -n vm.loadavg)" >> "$OUT/run.log"
    "$bin" $ARGS -views-per-player=$v -output="$OUT/runs/o-v$v-sync-nest-$w-r$r" > "$OUT/runs/o-v$v-$w-r$r.log" 2>&1
  done; done
done
```

汇总沿用 [agg-aoi.py](benchmarks/interest-single-writer-20261022/agg-aoi.py)，口径相同。实际运行用的三点运行器、运行列表和汇总脚本在 [benchmarks/interest-applysync-budget-20261022](benchmarks/interest-applysync-budget-20261022/)：`run-list.sh`、`item2.list`、`agg-runs.py`。

### 7.1 结果

**被测版本**：

- 改前 `bb7a734f`。
- 只含预算的 `be49684b`。
- 改后取当时的 main `3d727c2f`。它在 `be49684b` 之上还有纯前缀切开 `12669852`、另一处修复 `b7b52486`、`MaxSpatialViews` `da937be2` 与注释改写。

三点各自在 detached worktree 里编译。16 视野三点都用只把 `SyncApplyMaxExtraViews` 改成 16 的诊断构建，不入库。

**指标导出**：sync-aoi 加了一个只读导出 `scripts/perf/sync-aoi/metrics.go`，把 `entitysync.interest.*` / `entitysync_interest_*` 写进 server.json 的 `interest_metrics`。三点用同一份导出代码，改前和 `be49684b` 两份检出是临时打上的，不入库。改前的检出没有这些指标，表里记“—”。

**参数与门控**：参数同上面的复跑命令，`-apply-mode=sync -nest=true`，每进程 GOMAXPROCS 4，缺省 periodic，200 个测量 tick。16 / 0 / 8 视野，三点交替 2 轮：第 1 轮 base → be49 → after，第 2 轮反向。每次运行前等 10 秒无外来进程（`run-list.sh`），没有作废的运行。

**时间与负载**：20:47～20:56，运行开始时 1 分钟 loadavg 3.08～5.51。

**样本**：[benchmarks/interest-applysync-budget-20261022](benchmarks/interest-applysync-budget-20261022/)，包括 `summary.md`、每次一行的 `runs.jsonl` 和 `runs.log`。

所有运行都以 1 退出，这是夹具的 50ms 门槛，在 periodic 下是结构性的。停止前 Flush 失败 0 次。

| 视野 | 点 | loadavg（两轮） | 改值→客户端 P50 / P99 ms | 帧数 | Flush 次数 | Flush 均值 ms（其中政策） | 政策阶段 P95 / max 每 tick ms | `budget_stop` | `log_backlog`（运行末） | 服务端 CPU s |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 16 | 改前 | 4.82 / 3.98 | 49.5 / 143.7；49.0 / 132.6 | 193000 / 193793 | 206 / 206 | 44.9（21.8）/ 44.4（21.1） | 39.6 / 65.5；35.1 / 63.5 | — | — | 25.0 / 23.7 |
| 16 | `be49684b` | 4.67 / 4.08 | 53.4 / 130.3；50.9 / 135.3 | 200000 / 198993 | 213 / 212 | 45.2（21.2）/ 42.5（20.1） | 30.6 / 75.5；28.3 / 56.3 | 57 / 44 | 0 / 0 | 25.0 / 23.4 |
| 16 | 改后 HEAD | 5.51 / 4.60 | 52.3 / 135.1；50.3 / 137.7 | 201570 / 199993 | 213 / 213 | 43.7（20.8）/ 42.8（20.3） | 26.9 / 56.8；27.8 / 51.5 | 48 / 35 | 0 / 0 | 25.0 / 23.7 |
| 0 | 改前 | 4.33 / 3.70 | 29.7 / 56.4；29.1 / 55.3 | 90553 / 90558 | 213 / 213 | 9.9 / 9.1 | 5.6 / 7.7；4.9 / 6.4 | — | — | 3.8 / 3.9 |
| 0 | `be49684b` | 4.31 / 3.74 | 29.4 / 56.2；29.5 / 55.9 | 90559 / 90558 | 213 / 213 | 9.6 / 9.7 | 5.6 / 15.2；5.2 / 6.5 | 0 / 0 | 0 / 0 | 3.7 / 4.1 |
| 0 | 改后 HEAD | 4.35 / 4.03 | 28.6 / 55.6；29.7 / 56.7 | 90554 / 90548 | 213 / 213 | 8.7 / 10.1 | 5.0 / 9.9；5.9 / 11.3 | 0 / 0 | 0 / 0 | 3.4 / 4.1 |
| 8 | 改前 | 4.33 / 3.46 | 36.6 / 67.1；36.6 / 79.6 | 199856 / 199842 | 213 / 213 | 25.2 / 25.3 | 13.6 / 37.6；13.4 / 41.0 | — | — | 14.2 / 14.3 |
| 8 | `be49684b` | 4.04 / 3.08 | 36.7 / 66.5；36.7 / 66.4 | 199934 / 199989 | 213 / 213 | 24.8 / 24.9 | 13.6 / 27.7；13.4 / 30.0 | 4 / 6 | 0 / 0 | 14.0 / 14.2 |
| 8 | 改后 HEAD | 4.40 / 3.22 | 37.2 / 73.3；37.3 / 73.4 | 199914 / 199978 | 213 / 213 | 25.3 / 25.5 | 13.5 / 38.3；14.7 / 32.0 | 5 / 7 | 0 / 0 | 14.3 / 14.6 |

`entitysync.interest.policy_duration` / `settle_duration` 的 P95 用固定指数桶插值，含预热：

- 16 视野：`be49684b` 31.7 / 15.0、31.6 / 12.3ms，改后 31.5 / 11.6、31.7 / 11.0ms。
- 8 视野：两点都约 15.9 / 6～8ms。
- 0 视野：约 6～8 / 2.5～3.7ms。

直方图桶在 16～32ms 是一档，P95 落在 31.x 是插值的上沿，比夹具按样本算的每 tick P95 粗。以每 tick 的为准。

#### 与预期对照

| 预期 | 结果 |
| --- | --- |
| 16 视野政策阶段 P95 落到预算（25ms）附近 | **基本成立**。每 tick P95 改前 35.1～39.6 → `be49684b` 28.3～30.6 → 改后 26.9～27.8ms。略高于 25ms，超出量在“第一步总要执行 + 停在前缀边界”的允许范围内。但 **max 仍有 51～57ms**（改前 63～66ms），单次超出没有消除 |
| 16 视野 Flush 均值落到预算附近 | **不成立**。Flush 均值 43～44ms，三点一样。Flush = 政策阶段（均值约 21ms，三点相近）+ 打包发送（约 22～23ms，不受预算管）。预算只约束政策阶段，这条预期的口径写错了 |
| 帧数与 Flush 次数接近满额 | **成立**。Flush 次数 206 → 212～213（满额 213），帧数 19.3 万 → 19.9～20.2 万 |
| `log_backlog` / `budget_stop` 不为 0 | `budget_stop` **成立**：16 视野每次 35～57，200 个测量 tick 加预热，约 1/5 的政策阶段因预算停下。`log_backlog` 是运行末的 Gauge，停止时日志已排空，读到 0。**运行中的积压没有采样，不能用这个值判断**，要看就得按 tick 采样，这次没有做 |
| 改值→客户端 P99 可能不降反升 | 16 视野 P99 改前 132.6～143.7、`be49684b` 130.3～135.3、改后 135.1～137.7ms。三点在轮间差内，没有可分辨的升降 |
| 0 / 8 视野不退化，`budget_stop` 为 0 或零星 | 0 视野三点无差异，`budget_stop` 为 0。8 视野 `budget_stop` 4～7，零星。改后 HEAD 的 P99 两轮都是 73.3 / 73.4ms，`be49684b` 两轮 66.5 / 66.4ms，改前 67.1 / 79.6ms。HEAD 比 `be49684b` 高约 7ms、两轮方向一致，但改前本身有 12ms 的轮间差，而且只有 2 轮。下面的 3 轮单变量复核里三点区间重叠，判定为噪声。政策阶段每 tick P95、Flush、帧数三点相同 |

#### 8 视野 P99 的单变量复核

同晚 21:23～21:28 加跑。`be49684b`、`12669852`（纯前缀切开，诊断导出同样临时打上）、HEAD 三点轮转 3 轮，参数相同，loadavg 3.28～4.37。样本在 [v8-single-variable/](benchmarks/interest-applysync-budget-20261022/v8-single-variable/)。

| 点 | 改值→客户端 P99 ms（3 轮） |
| --- | --- |
| `be49684b` | 68.5 / 71.8 / 80.5 |
| `12669852` | 77.0 / 75.3 / 73.2 |
| HEAD | 73.9 / 68.2 / 67.5 |

三点区间互相重叠。政策阶段每 tick P95（12.7～14.3ms）、Flush 均值（23.9～24.7ms）、帧数与 `budget_stop`（3～7）都相同。3 轮轮转里三点之间没有一致的先后，8 视野 P99 的轮间差本身就有 7～12ms，所以上表“HEAD 比 `be49684b` 高 7ms”是 2 轮的噪声。

#### 结论

预算把结算算进去之后，16 视野（诊断构建）的政策阶段回到预算附近，Flush 次数与帧数满额，延迟没有变差。8 视野以内（缺省上限）不退化。预期里“Flush 均值落到预算附近”的口径不对，因为打包不在预算内。`log_backlog` 运行末为 0，不能说明运行中的积压。

## 限制

- 只在 macOS / arm64 单机上测，每个配置 2 轮，风暴 3 轮。P99 的轮间差是 1～9ms，16 视野最大约 17ms。小于这个量级的差异不要拿来下结论。
- 16 视野的 ApplySync 数据都来自诊断构建。ApplySync 下每个玩家最多 9 个视野（`SyncApplyMaxViewsPerPlayer`，主视野加 `SyncApplyMaxExtraViews` 8 个），配置超过它时构造 Interest 会返回 `ErrInterestConfig`。
- 改后的 direct 模式不再是“AOI 全在压测线程”的下界，direct 行不能和改前或历史表直接比。
- 队列峰值没有数。sync-aoi 不导出 Interest 的日志长度 / 队列峰值。game 进程的 `entitysync_interest_fact_backlog` 是瞬时值，风暴期间没有连续采样。第 7 节的 `log_backlog` 只有运行末的值。
- ApplySync 的 P50 和新订阅全量为什么变好，原因尚未确认，见第 2 节。
- `Enter`+`Leave` 改后最大仍有 0.5～2.5ms，原因尚未确认，见第 5 节。
- 预算计入结算后，16 视野政策阶段每 tick 的 max 仍有 51～57ms，单次超出没有消除。
- 登录风暴只到 80 个机器人，这个规模下看不出差异。game 进程没有 handler 的 P99 直方图，压测端直方图是 2 的幂桶，只能看量级。
