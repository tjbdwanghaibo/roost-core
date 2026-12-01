# sync-aoi 原场景逐轮数据

这一页是 Interest 单写者重构前后，`scripts/perf/sync-aoi` 原场景每个配置两轮的原始汇总，每格写成“第 1 轮 / 第 2 轮”。0 / 4 / 8 视野下 Nest ApplySync 改后 P50、P99 和新订阅全量 P99 都更低，Nest ApplyAsync 两边差异在轮间差以内，16 视野 ApplySync 改后仍然超出同步周期。两轮均值和完整解读在 [Interest 单写者重构前后对比](../../INTEREST-SINGLE-WRITER-20261022.md)。

## 测量条件

数据在 2026-10-22 测得。改前是 `494134ae`，改后是 `11988df8`。

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5（10 核）、32 GB、macOS / arm64、go1.27.2 |
| 进程 | sync-aoi 每个进程 `GOMAXPROCS=4` |
| 公共参数 | `-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50` |
| 变量 | `-views-per-player` 0 / 4 / 8 / 16 × `-apply-mode sync\|async` × Nest / direct（`-nest=false`） |
| 每次运行 | 200 个测量 tick，不含预热 |
| 轮数 | 每个配置 2 轮。轮内按轮转顺序跑，每个配置里 base / after 的先后按轮交替 |
| 门控 | 每次运行前等 10 秒没有外来 go 进程。运行中每 2 秒检查一次并采样服务端和客户端 CPU，采到外来进程就作废重跑 |
| 宿主负载 | 运行开始时 1 分钟 loadavg 1.84～4.73 |

两边的 sync-aoi 是同一份源码，都带 `6cffbc03` 的夹具修正：Nest 模式不再在每个 tick 末尾调 `interest.Apply()`。

ApplySync 16 视野超过了 `SyncApplyMaxExtraViews` 的缺省值 8。这一组两边都用只把它改成 16 的诊断构建，这个构建没有入库。

sync-aoi 以非零码退出，是它自带的 50ms 延迟门槛（`50ms latency gate failed; reports retained`）。报告是完整的，按正常样本处理。

## 列说明

表格由 [agg-aoi.py](agg-aoi.py) 从每次运行的 server.json / client.json 汇总。时间单位都是毫秒。

| 列 | 含义 |
| --- | --- |
| 场景 | `o` 是原场景 |
| 视野 | `-views-per-player`，每个玩家额外的空间视野数 |
| 驱动 | `nest` 走正式 Nest 分发和同步提交边界；`direct` 是 `-nest=false` |
| 模式 | `-apply-mode`：`sync` 是 ApplySync，`async` 是 ApplyAsync |
| 代码 | `base` 是改前，`after` 是改后 |
| P50 / P99 | 改值到客户端的延迟，取 client.json 的 `state_change_to_client_ms` |
| 帧数 | 客户端收到的帧数 |
| Flush 均值 | `FlushDuration / FlushCalls` |
| 政策 | 每次 Flush 的政策阶段均值，`PolicyDuration / FlushCalls` |
| 政策 P95/tick | 政策阶段每 tick 耗时的 P95（`same_basis.policy_phase_per_tick_ms`） |
| 压测线程 P50/tick | 压测线程每 tick 花在 `interest.Move` 和 `Apply` 上的时间的 P50（`same_basis.driver_interest_per_tick_ms`） |
| 全量 P99 | 新订阅全量到客户端的 P99，取 `full_mutation_to_client_ms` |
| Flush 次数 | `FlushCalls` |
| 服务端 CPU s | 用 `ps` 采样的服务端进程累计 CPU 秒，含预热 |

## 怎么读这张表

- Nest ApplySync 0 / 4 / 8 视野：Flush 均值和政策阶段耗时前后不变，改后 P50、P99 和全量 P99 都更低，两轮方向一致。原因还没有确认。
- Nest ApplyAsync：所有差异都在两轮的轮间差以内。
- direct：改后的 direct 模式里，直接调用先进日志，ApplySync 下在压测线程调 `Apply()` 时执行，ApplyAsync 下由应用线程执行。所以 ApplyAsync 的压测线程 P50/tick 明显下降，ApplySync 的不变。改后的 direct 行和改前、和更早的历史 direct 数据不能直接比。
- 16 视野 ApplySync：政策阶段和 Flush 贴着 50ms 周期，帧数和 Flush 次数不满额，改前改后都超周期。

## 数据

每格是“第 1 轮 / 第 2 轮”。

| 场景 | 视野 | 驱动 | 模式 | 代码 | P50 | P99 | 帧数 | Flush 均值 | 政策 | 政策 P95/tick | 压测线程 P50/tick | 全量 P99 | Flush 次数 | 服务端 CPU s |
| --- | ---: | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| o | 0 | direct | async | base | 31.7 / 31.8 | 50.5 / 50.2 | 91625 / 91625 | 7.3 / 7.5 | 0.0 / 0.0 | 0.0 / 0.0 | 6.1 / 6.5 | 50.3 / 50.1 | 211 / 211 | 3.5 / 3.7 |
| o | 0 | direct | async | after | 32.2 / 32.1 | 50.6 / 50.7 | 91625 / 91625 | 7.4 / 7.4 | 0.0 / 0.0 | 0.0 / 0.0 | 2.6 / 2.7 | 50.5 / 50.6 | 211 / 211 | 3.6 / 3.7 |
| o | 0 | direct | sync | base | 31.7 / 31.8 | 50.9 / 50.7 | 91625 / 91625 | 7.3 / 7.3 | 0.0 / 0.0 | 0.0 / 0.0 | 6.0 / 6.3 | 50.8 / 50.5 | 211 / 211 | 3.5 / 3.5 |
| o | 0 | direct | sync | after | 31.9 / 32.1 | 51.2 / 51.3 | 91625 / 91625 | 6.1 / 6.2 | 0.0 / 0.0 | 0.0 / 0.0 | 5.9 / 6.1 | 51.1 / 51.2 | 211 / 211 | 3.2 / 3.2 |
| o | 0 | nest | async | base | 34.2 / 34.0 | 61.4 / 61.4 | 91175 / 90625 | 9.1 / 9.1 | 2.1 / 2.0 | 3.4 / 3.5 | 0.0 / 0.0 | 55.3 / 57.1 | 213 / 213 | 5.2 / 5.2 |
| o | 0 | nest | async | after | 34.0 / 34.5 | 60.8 / 61.3 | 91144 / 91055 | 9.0 / 9.4 | 2.0 / 2.1 | 3.5 / 3.9 | 0.0 / 0.0 | 57.6 / 56.9 | 213 / 213 | 5.1 / 5.2 |
| o | 0 | nest | sync | base | 35.4 / 35.9 | 62.2 / 62.5 | 90633 / 90636 | 10.5 / 11.1 | 4.4 / 4.6 | 6.8 / 7.0 | 0.0 / 0.0 | 54.3 / 56.8 | 213 / 213 | 4.7 / 4.9 |
| o | 0 | nest | sync | after | 29.5 / 29.7 | 57.2 / 57.6 | 90539 / 90541 | 10.4 / 11.0 | 4.3 / 4.7 | 7.1 / 7.3 | 0.0 / 0.0 | 33.5 / 40.2 | 213 / 213 | 4.6 / 4.9 |
| o | 4 | direct | async | base | 32.3 / 32.1 | 49.5 / 49.7 | 190716 / 190716 | 9.4 / 9.5 | 0.0 / 0.0 | 0.0 / 0.0 | 8.8 / 8.5 | 49.4 / 49.7 | 211 / 211 | 7.2 / 7.3 |
| o | 4 | direct | async | after | 32.5 / 32.5 | 50.1 / 49.9 | 190716 / 190716 | 9.5 / 9.5 | 0.0 / 0.0 | 0.0 / 0.0 | 3.3 / 3.3 | 50.0 / 49.9 | 211 / 211 | 7.2 / 7.2 |
| o | 4 | direct | sync | base | 32.1 / 32.3 | 49.5 / 49.6 | 190716 / 190716 | 9.4 / 9.5 | 0.0 / 0.0 | 0.0 / 0.0 | 8.5 / 8.6 | 49.4 / 49.5 | 211 / 211 | 6.4 / 7.3 |
| o | 4 | direct | sync | after | 35.3 / 35.1 | 50.4 / 50.6 | 190716 / 190716 | 8.5 / 8.5 | 0.0 / 0.0 | 0.0 / 0.0 | 7.9 / 7.9 | 50.4 / 50.5 | 211 / 211 | 6.3 / 6.7 |
| o | 4 | nest | async | base | 36.4 / 36.6 | 64.1 / 63.6 | 190191 / 190103 | 12.8 / 13.2 | 3.0 / 3.1 | 4.2 / 4.4 | 0.0 / 0.0 | 61.4 / 61.8 | 213 / 213 | 9.6 / 9.7 |
| o | 4 | nest | async | after | 36.5 / 36.7 | 63.7 / 64.8 | 190150 / 190188 | 12.8 / 12.9 | 2.9 / 2.9 | 4.1 / 4.4 | 0.0 / 0.0 | 61.6 / 63.1 | 213 / 213 | 9.5 / 9.5 |
| o | 4 | nest | sync | base | 39.7 / 39.7 | 65.6 / 66.0 | 190219 / 190222 | 15.9 / 15.9 | 6.8 / 6.8 | 8.6 / 8.4 | 0.0 / 0.0 | 67.5 / 67.6 | 213 / 213 | 8.8 / 8.7 |
| o | 4 | nest | sync | after | 30.8 / 30.8 | 58.3 / 58.1 | 189961 / 190015 | 15.8 / 16.0 | 6.9 / 6.9 | 8.7 / 8.6 | 0.0 / 0.0 | 36.1 / 38.5 | 213 / 213 | 8.7 / 8.7 |
| o | 8 | direct | async | base | 34.6 / 34.5 | 49.9 / 52.3 | 200000 / 200000 | 12.9 / 13.0 | 0.0 / 0.0 | 0.0 / 0.0 | 12.7 / 12.6 | 49.7 / 52.7 | 211 / 211 | 11.3 / 11.3 |
| o | 8 | direct | async | after | 35.1 / 35.3 | 53.3 / 52.7 | 200000 / 200000 | 12.8 / 12.9 | 0.0 / 0.0 | 0.0 / 0.0 | 5.0 / 5.0 | 53.2 / 52.9 | 211 / 211 | 11.4 / 11.5 |
| o | 8 | direct | sync | base | 34.6 / 34.6 | 50.1 / 51.1 | 200000 / 200000 | 12.8 / 13.1 | 0.0 / 0.0 | 0.0 / 0.0 | 12.6 / 12.7 | 49.9 / 50.9 | 211 / 211 | 11.2 / 11.5 |
| o | 8 | direct | sync | after | 41.4 / 41.4 | 60.2 / 59.1 | 200000 / 200000 | 12.5 / 12.1 | 0.0 / 0.0 | 0.0 / 0.0 | 12.0 / 12.1 | 60.6 / 58.2 | 211 / 211 | 11.2 / 11.1 |
| o | 8 | nest | async | base | 41.5 / 40.3 | 71.2 / 73.0 | 199938 / 199997 | 19.0 / 18.2 | 4.7 / 4.5 | 6.1 / 6.1 | 0.0 / 0.0 | 70.5 / 65.7 | 213 / 213 | 14.9 / 14.3 |
| o | 8 | nest | async | after | 41.7 / 41.2 | 70.3 / 70.1 | 199947 / 199970 | 18.7 / 18.8 | 4.7 / 4.7 | 6.0 / 6.1 | 0.0 / 0.0 | 68.5 / 63.0 | 213 / 213 | 14.8 / 14.8 |
| o | 8 | nest | sync | base | 46.4 / 47.1 | 78.2 / 74.9 | 200000 / 199999 | 23.6 / 23.7 | 10.2 / 10.3 | 12.5 / 12.5 | 0.0 / 0.0 | 75.2 / 73.8 | 213 / 213 | 13.9 / 13.7 |
| o | 8 | nest | sync | after | 35.9 / 35.8 | 70.6 / 73.5 | 199642 / 199705 | 23.8 / 23.8 | 10.6 / 10.8 | 12.8 / 12.8 | 0.0 / 0.0 | 43.2 / 41.9 | 213 / 213 | 13.9 / 13.8 |
| o | 16 | direct | async | base | 36.6 / 36.7 | 60.9 / 61.0 | 200000 / 200000 | 20.0 / 19.5 | 0.0 / 0.0 | 0.0 / 0.0 | 20.6 / 20.5 | 61.5 / 62.5 | 211 / 211 | 18.1 / 18.1 |
| o | 16 | direct | async | after | 40.7 / 40.7 | 70.0 / 74.6 | 200000 / 200000 | 19.6 / 20.9 | 0.0 / 0.0 | 0.0 / 0.0 | 8.6 / 9.1 | 68.7 / 73.0 | 211 / 211 | 18.1 / 18.3 |
| o | 16 | direct | sync | base | 36.7 / 36.5 | 64.0 / 63.1 | 200000 / 200000 | 19.6 / 19.6 | 0.0 / 0.0 | 0.0 / 0.0 | 20.4 / 20.4 | 63.2 / 62.2 | 211 / 211 | 18.2 / 18.2 |
| o | 16 | direct | sync | after | 43.5 / 43.5 | 82.6 / 77.2 | 200000 / 200000 | 19.5 / 20.2 | 0.0 / 0.0 | 0.0 / 0.0 | 20.3 / 20.3 | 82.6 / 76.1 | 211 / 211 | 17.8 / 18.2 |
| o | 16 | nest | async | base | 50.9 / 51.4 | 128.5 / 111.9 | 197999 / 199000 | 31.3 / 31.4 | 9.4 / 9.0 | 21.5 / 15.4 | 0.0 / 0.0 | 74.8 / 77.9 | 211 / 213 | 23.8 / 24.2 |
| o | 16 | nest | async | after | 51.3 / 51.0 | 116.6 / 110.5 | 198000 / 198000 | 31.5 / 30.9 | 9.2 / 8.9 | 15.1 / 17.6 | 0.0 / 0.0 | 77.2 / 69.6 | 211 / 211 | 24.3 / 23.8 |
| o | 16 | nest | sync | base | 59.3 / 59.6 | 122.2 / 130.6 | 198000 / 196000 | 39.4 / 39.9 | 18.2 / 18.3 | 31.1 / 28.2 | 0.0 / 0.0 | 87.4 / 87.8 | 211 / 209 | 22.8 / 22.1 |
| o | 16 | nest | sync | after | 47.9 / 46.7 | 132.5 / 123.6 | 193000 / 196982 | 42.2 / 40.6 | 19.8 / 19.4 | 38.3 / 38.0 | 0.0 / 0.0 | 46.4 / 49.8 | 206 / 210 | 23.6 / 22.6 |

## 运行中的错误记录

所有 Nest 运行都记了 1 次 `flush_failures`，`manager_last_error` 是停机时的 `sync admission session ...: context canceled`，改前改后相同。停止前的 Flush 失败数（`flush_failures_before_stop`）全部是 0，这些运行都按正常样本计入。

逐次记录如下，原样保留：

- o-v0-async-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-async-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-async-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-async-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-sync-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-sync-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-sync-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v0-sync-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 32504: context canceled', 'client_error': None}
- o-v16-async-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-async-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-async-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-async-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-sync-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-sync-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-sync-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v16-sync-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-async-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-async-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-async-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-async-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-sync-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-sync-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-sync-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v4-sync-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-async-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-async-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-async-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-async-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-sync-nest-after-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-sync-nest-after-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-sync-nest-base-r1 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}
- o-v8-sync-nest-base-r2 {'error': None, 'flush_failures': 1, 'manager_last_error': 'sync admission session 1784: context canceled', 'client_error': None}

每次运行一行的完整字段在 [aoi-o-runs.jsonl](aoi-o-runs.jsonl)，运行记录和每次开始时的 loadavg 在 [aoi-o-runs.log](aoi-o-runs.log)。原始 server.json、client.json、日志和二进制没有随仓库发布。

## 复跑

1. 准备一个工作目录 `<目录>`，把门控脚本 [foreign.sh](../nest-batch-heartbeat-20261021/scripts/foreign.sh) 拷进去。`<目录>` 和下面的 `<输出>` 都写绝对路径，run-aoi.sh 会先切到 `<目录>` 再按这两个路径找文件。
2. 分别检出 `494134ae` 和 `11988df8`。这两个提交都不含夹具修正，编译前先把 sync-aoi 换成 `6cffbc03` 的版本，两边就是同一份源码。然后编译，放到 `<目录>/bin/aoi-base` 和 `<目录>/bin/aoi-after`：

   ```sh
   git checkout 6cffbc03 -- scripts/perf/sync-aoi
   GOWORK=off go build -o <目录>/bin/aoi-base ./scripts/perf/sync-aoi
   ```

3. 16 视野 ApplySync 要诊断构建：把 `framework/sync/entitysync/policy/interest.go` 里的 `SyncApplyMaxExtraViews` 从 8 改成 16，编成 `<目录>/bin/aoi-base-d16` 和 `<目录>/bin/aoi-after-d16`，然后还原这个文件。
4. 跑原场景两轮，再汇总：

   ```sh
   bash run-aoi.sh <目录> <输出> 2 o
   python3 agg-aoi.py <输出> > aoi-o-summary.md
   ```

[run-aoi.sh](run-aoi.sh) 会自己设置 `GOMAXPROCS=4 GOWORK=off`，按上面的门控规则跑完所有配置。[agg-aoi.py](agg-aoi.py) 同时在 `<输出>/aoi-runs.jsonl` 写出每次运行一行的摘要。

## 限制

- 只在一台 macOS / arm64 机器上测，每个配置 2 轮。P99 的轮间差是 1～9ms，16 视野更大，小于这个量级的差异不下结论。
- 测量时宿主上还有别的程序在跑，门控只能看到外来 go 进程。
- 16 视野 ApplySync 是诊断构建，缺省配置下 ApplySync 每个玩家最多 8 个额外视野。
- 改后 direct 模式的语义变了，direct 行只能在改后内部比较。
- 服务端 CPU 秒含预热。
- 测量用的 sync-aoi 还不导出 Interest 的日志长度和队列峰值，这组数据里没有这两项。
