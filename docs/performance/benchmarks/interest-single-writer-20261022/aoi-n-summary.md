# sync-aoi 小块场景逐轮数据

这页是 Interest 单写者重构前后，sync-aoi 小块场景的逐轮数据，每格是“第 1 轮 / 第 2 轮”。Nest ApplySync 改后延迟整体前移：4 / 8 视野 P50 低 5～6ms，新订阅全量 P99 低约 20ms，Flush 和政策阶段耗时不变。Nest ApplyAsync 的差异在轮间差以内。direct 驱动前后语义不同，不能直接对比，见“限制”一节。两轮均值和结论见 [Interest 单写者重构前后对比](../../INTEREST-SINGLE-WRITER-20261022.md)。

## 测试条件

测量时间与版本：2026-10-22，改前 `494134ae`（表中 `base`），改后 `11988df8`（表中 `after`）。两边的 sync-aoi 是同一份源码，都带 `6cffbc03` 的夹具修正。

| 项目 | 取值 |
| --- | --- |
| 机器 | Apple M5（10 核）、32 GB、macOS / arm64、go1.27.2 |
| 进程 | 每个 sync-aoi 进程 `GOMAXPROCS=4`，`GOWORK=off` |
| 公共参数 | `-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50` |
| 小块场景参数 | `-world=4000 -block=20 -enter-radius=30 -leave-radius=36 -move-amplitude=10 -entities=50000`，接在公共参数后面，`-entities` 以这里的 50000 为准 |
| 变量 | `-views-per-player` 4 / 8 × `-apply-mode` sync / async × `-nest` true / false |
| 测量长度 | 每次运行 200 个测量 tick |
| 轮数 | 每个配置 2 轮。轮内按轮转顺序跑，同一配置里 base / after 的先后按轮交替 |
| 宿主负载 | 运行开始时 1 分钟 loadavg 1.87～3.68 |

每次运行前，脚本等 10 秒没有外来 go 进程才开始。运行中每 2 秒检查一次，采到外来进程就作废重跑。这组运行没有作废的。

## 列的含义

| 列 | 含义 |
| --- | --- |
| 场景 | `n` 是小块场景 |
| 视野 | 每个玩家的额外视野数，`-views-per-player` |
| 驱动 | `nest` 走正式 Nest 调度和同步提交边界；`direct` 是 `-nest=false` |
| 模式 | `sync` 是 ApplySync，`async` 是 ApplyAsync |
| 代码 | `base` 是改前，`after` 是改后 |
| P50 / P99 | 改值到客户端的延迟，`state_change_to_client_ms`，单位 ms |
| 帧数 | 客户端收到的帧数 |
| Flush 均值 | `FlushDuration / FlushCalls`，单位 ms |
| 政策 | `PolicyDuration / FlushCalls`，即每次 Flush 的政策阶段均值，单位 ms |
| 政策 P95/tick | 政策阶段每 tick 耗时的 P95，单位 ms |
| 压测线程 P50/tick | 压测线程每 tick 花在 `interest.Move` + `Apply` 上的耗时 P50，单位 ms |
| 全量 P99 | 新订阅全量到客户端的 P99，`full_mutation_to_client_ms`，单位 ms |
| Flush 次数 | `FlushCalls` |
| 服务端 CPU s | 用 `ps` 采样的服务端进程累计 CPU 秒，含预热 |

## 逐轮结果

| 场景 | 视野 | 驱动 | 模式 | 代码 | P50 | P99 | 帧数 | Flush 均值 | 政策 | 政策 P95/tick | 压测线程 P50/tick | 全量 P99 | Flush 次数 | 服务端 CPU s |
| --- | ---: | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| n | 4 | direct | async | base | 32.8 / 32.6 | 50.4 / 50.8 | 80240 / 80240 | 8.0 / 8.1 | 0.0 / 0.0 | 0.0 / 0.0 | 3.8 / 3.8 | 50.6 / 50.6 | 211 / 211 | 3.6 / 3.6 |
| n | 4 | direct | async | after | 32.8 / 32.9 | 51.1 / 51.2 | 80240 / 80240 | 8.1 / 8.1 | 0.0 / 0.0 | 0.0 / 0.0 | 1.3 / 1.3 | 51.6 / 50.9 | 211 / 211 | 3.8 / 3.7 |
| n | 4 | direct | sync | base | 32.8 / 32.9 | 50.4 / 50.7 | 80240 / 80240 | 8.1 / 8.1 | 0.0 / 0.0 | 0.0 / 0.0 | 3.6 / 3.8 | 50.6 / 50.8 | 211 / 211 | 3.6 / 3.6 |
| n | 4 | direct | sync | after | 32.1 / 31.9 | 51.4 / 50.8 | 80240 / 80240 | 6.8 / 6.7 | 0.0 / 0.0 | 0.0 / 0.0 | 4.7 / 4.6 | 51.4 / 51.1 | 211 / 211 | 3.4 / 3.3 |
| n | 4 | nest | async | base | 33.6 / 34.2 | 60.7 / 61.1 | 80149 / 80510 | 8.6 / 8.6 | 0.8 / 0.8 | 1.8 / 1.6 | 0.0 / 0.0 | 56.3 / 55.5 | 213 / 213 | 6.5 / 6.7 |
| n | 4 | nest | async | after | 34.1 / 34.2 | 60.6 / 61.3 | 80165 / 80181 | 8.8 / 8.7 | 0.8 / 0.8 | 1.6 / 1.6 | 0.0 / 0.0 | 58.2 / 52.5 | 213 / 213 | 6.6 / 6.7 |
| n | 4 | nest | sync | base | 35.3 / 35.4 | 61.1 / 61.3 | 80216 / 80205 | 10.4 / 10.3 | 3.4 / 3.4 | 5.8 / 5.5 | 0.0 / 0.0 | 58.3 / 54.1 | 213 / 213 | 5.8 / 5.9 |
| n | 4 | nest | sync | after | 29.4 / 29.6 | 56.4 / 56.4 | 79905 / 79940 | 10.0 / 10.2 | 3.3 / 3.4 | 5.8 / 6.2 | 0.0 / 0.0 | 36.1 / 35.0 | 213 / 213 | 5.7 / 5.8 |
| n | 8 | direct | async | base | 33.6 / 33.7 | 50.2 / 50.4 | 119597 / 119597 | 10.0 / 10.1 | 0.0 / 0.0 | 0.0 / 0.0 | 5.8 / 5.9 | 50.4 / 50.3 | 211 / 211 | 4.4 / 4.4 |
| n | 8 | direct | async | after | 33.9 / 33.9 | 50.9 / 51.1 | 119597 / 119597 | 10.0 / 9.9 | 0.0 / 0.0 | 0.0 / 0.0 | 1.9 / 1.8 | 50.7 / 50.8 | 211 / 211 | 4.5 / 4.4 |
| n | 8 | direct | sync | base | 33.2 / 33.6 | 50.4 / 50.4 | 119597 / 119597 | 9.6 / 10.1 | 0.0 / 0.0 | 0.0 / 0.0 | 5.3 / 5.6 | 50.3 / 50.4 | 211 / 211 | 4.1 / 4.3 |
| n | 8 | direct | sync | after | 32.4 / 32.6 | 51.4 / 51.3 | 119597 / 119597 | 7.2 / 7.3 | 0.0 / 0.0 | 0.0 / 0.0 | 5.5 / 5.8 | 51.8 / 51.1 | 211 / 211 | 3.7 / 3.8 |
| n | 8 | nest | async | base | 34.5 / 34.3 | 61.4 / 61.0 | 119752 / 119519 | 10.6 / 10.6 | 1.0 / 1.0 | 2.0 / 2.0 | 0.0 / 0.0 | 52.8 / 52.5 | 213 / 213 | 6.7 / 6.8 |
| n | 8 | nest | async | after | 34.6 / 34.5 | 61.7 / 61.4 | 119509 / 119478 | 10.5 / 10.5 | 1.0 / 1.0 | 1.9 / 1.8 | 0.0 / 0.0 | 52.5 / 53.0 | 213 / 213 | 6.8 / 6.6 |
| n | 8 | nest | sync | base | 35.4 / 35.8 | 61.9 / 61.9 | 119576 / 119530 | 11.1 / 11.2 | 3.7 / 3.6 | 5.9 / 6.1 | 0.0 / 0.0 | 52.4 / 53.5 | 213 / 213 | 5.5 / 5.6 |
| n | 8 | nest | sync | after | 29.8 / 30.2 | 57.3 / 57.3 | 119555 / 119612 | 11.4 / 11.5 | 4.0 / 3.9 | 6.4 / 6.5 | 0.0 / 0.0 | 32.6 / 32.9 | 213 / 213 | 5.7 / 5.7 |

每次运行一行的原始摘要在 [aoi-n-runs.jsonl](aoi-n-runs.jsonl)，运行记录（含每次开始时的 loadavg）在 [aoi-n-runs.log](aoi-n-runs.log)。

## 报了错误字段的运行

下面 16 次运行都是 Nest 驱动，各有 1 次 Flush 失败，`manager_last_error` 是停机时的 `sync admission ... context canceled`。改前改后两边都有，出现在同一批配置上。这 16 次的 `error` 和 `client_error` 都是 `None`。运行名的格式是 `<场景>-v<视野>-<sync/async>-<nest/direct>-<base/after>-r<轮>`。

| 运行 | `flush_failures` | `manager_last_error` |
| --- | ---: | --- |
| n-v4-async-nest-after-r1 | 1 | `sync admission session 104184: context canceled` |
| n-v4-async-nest-after-r2 | 1 | `sync admission session 104184: context canceled` |
| n-v4-async-nest-base-r1 | 1 | `sync admission session 104184: context canceled` |
| n-v4-async-nest-base-r2 | 1 | `sync admission session 104184: context canceled` |
| n-v4-sync-nest-after-r1 | 1 | `sync admission session 104184: context canceled` |
| n-v4-sync-nest-after-r2 | 1 | `sync admission session 104184: context canceled` |
| n-v4-sync-nest-base-r1 | 1 | `sync admission session 104184: context canceled` |
| n-v4-sync-nest-base-r2 | 1 | `sync admission session 104184: context canceled` |
| n-v8-async-nest-after-r1 | 1 | `sync admission session 1784: context canceled` |
| n-v8-async-nest-after-r2 | 1 | `sync admission session 1784: context canceled` |
| n-v8-async-nest-base-r1 | 1 | `sync admission session 1784: context canceled` |
| n-v8-async-nest-base-r2 | 1 | `sync admission session 1784: context canceled` |
| n-v8-sync-nest-after-r1 | 1 | `sync admission session 1784: context canceled` |
| n-v8-sync-nest-after-r2 | 1 | `sync admission session 1784: context canceled` |
| n-v8-sync-nest-base-r1 | 1 | `sync admission session 1784: context canceled` |
| n-v8-sync-nest-base-r2 | 1 | `sync admission session 1784: context canceled` |

运行记录里有的运行标成 `FAILED rc=1`。那是 sync-aoi 自带的 50ms 延迟门槛（`50ms latency gate failed; reports retained`），报告完整，按正常样本统计。

## 复跑

1. 在改前、改后两个提交上分别编译 `scripts/perf/sync-aoi`，两边都先打上 `6cffbc03` 的夹具修正。把二进制放到 `<目录>/bin/aoi-base` 和 `<目录>/bin/aoi-after`。
2. 把门控脚本 [foreign.sh](../nest-batch-heartbeat-20261021/scripts/foreign.sh) 拷到 `<目录>/foreign.sh`。[run-aoi.sh](run-aoi.sh) 用它检查外来 go 进程。
3. 跑小块场景，最后一个参数 `n` 选小块场景，`2` 是轮数：

   ```sh
   bash run-aoi.sh <目录> <输出> 2 n
   ```

4. 汇总。[agg-aoi.py](agg-aoi.py) 在 `<输出>` 下写 `aoi-runs.jsonl`，并把本页这种表格和错误字段列表打印到标准输出：

   ```sh
   python3 agg-aoi.py <输出>
   ```

原始的 server.json、client.json、日志和二进制没有随仓库发布。

## 限制

- 单机，每个配置只有 2 轮。P99 的轮间差在 1～9ms，比这小的差异不下结论。
- 测量期间宿主上还有别的程序在跑。门控只能发现外来 go 进程，看不到其他负载。
- direct 驱动前后语义不同，direct 行不能直接对比。改后直接调用不再在压测线程当场算 AOI，而是进日志：ApplySync 下在压测线程调 `Apply()` 时执行，ApplyAsync 下由应用线程执行。所以 direct async 的压测线程耗时下降，是 AOI 挪去了应用线程。
- Nest ApplySync 延迟前移的原因没有用逐帧追踪确认。推测是改前有一部分事实，或它们带来的订阅，要多等一次 Flush 才被捕获。
- 服务端 CPU 秒包含预热，只适合前后对比。
