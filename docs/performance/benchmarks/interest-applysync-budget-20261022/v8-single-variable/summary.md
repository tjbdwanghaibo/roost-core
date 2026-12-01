# 8 视野 ApplySync 单变量复核

这里是 8 视野下三个版本轮转跑 3 轮的结果，用来判断 ApplySync 预算改动有没有拉高改值→客户端 P99。三点的 P99 区间互相重叠，3 轮里没有一致的先后。政策阶段每 tick P95、Flush 均值、帧数和 `budget_stop` 三点也都相同，所以只跑 2 轮时看到的“发版候选比 `be49684b` 高约 7ms”是轮间噪声。完整报告见 [INTEREST-SINGLE-WRITER](../../../INTEREST-SINGLE-WRITER-20261022.md) 的 7.1 节。

## 被测版本

| 配置名 | 提交 | 内容 |
| --- | --- | --- |
| `o-v8-sync-nest-be49` | `be49684b` | 只含预算改动：ApplySync 政策阶段的预算把结算也算进去 |
| `o-v8-sync-nest-c126` | `12669852` | 在 `be49684b` 上加纯前缀切开：Interest 执行器一步只在日志的前缀边界停 |
| `o-v8-sync-nest-after` | `3d727c2f` | 发版候选，包含 `12669852` 和之后的其他提交 |

`be49684b` 和 `12669852` 两份检出临时打上了 sync-aoi 的 Interest 指标导出（[metrics.go](../../../../../scripts/perf/sync-aoi/metrics.go)），三点的 `budget_stop` 用的是同一份导出代码。

## 测量条件

- 测量时间与版本：2026-10-22 21:23～21:28，上表三个提交。
- 机器：macOS / arm64 单机，服务端和客户端进程在同一台机器上。
- 负载参数：`-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50 -apply-mode=sync -nest=true -views-per-player=8`。其余取 sync-aoi 缺省，即 periodic 模式、200 个测量 tick。
- 每个进程 `GOMAXPROCS=4`，`GOWORK=off`。
- 三点轮转 3 轮，顺序依次是 be49 → c126 → after、c126 → after → be49、after → be49 → c126。
- 每次运行前等 10 秒没有外来进程，运行中采到外来进程就作废重跑。after 第 2 轮第一次运行时采到外来进程，已作废重跑。
- 运行开始时 1 分钟 loadavg 在 3.28～4.37 之间。

## 结果

每格三个值依次是第 1 / 2 / 3 轮，时间单位是 ms。

| 配置 | loadavg | 改值→客户端 P50 | P99 | 全量 P99 | 帧数 | Flush 次数 | Flush 均值 ms | 政策 P95/tick | 政策 max/tick | budget_stop | 服务端 CPU s | 客户端 CPU s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| o-v8-sync-nest-after | 3.84 / 3.77 / 3.34 | 36.2 / 36.0 / 36.1 | 73.9 / 68.2 / 67.5 | 42.8 / 42.8 / 40.5 | 199883 / 199692 / 199828 | 213 / 213 / 213 | 24.3 / 24.3 / 24.2 | 13.2 / 13.3 / 13.1 | 31.4 / 26.2 / 29.1 | 4 / 3 / 4 | 14.0 / 13.9 / 14.0 | 4.8 / 4.8 / 4.9 |
| o-v8-sync-nest-be49 | 3.51 / 3.47 / 3.28 | 36.5 / 36.3 / 36.0 | 68.5 / 71.8 / 80.5 | 41.0 / 46.0 / 46.9 | 199825 / 199898 / 199946 | 213 / 213 / 213 | 24.7 / 24.6 / 23.9 | 14.3 / 13.1 / 12.7 | 29.6 / 32.6 / 49.2 | 4 / 4 / 7 | 14.1 / 14.1 / 14.0 | 4.9 / 4.8 / 4.9 |
| o-v8-sync-nest-c126 | 4.37 / 3.66 / 3.68 | 35.8 / 35.9 / 36.3 | 77.0 / 75.3 / 73.2 | 40.3 / 43.1 / 41.7 | 199841 / 199796 / 199807 | 213 / 213 / 213 | 24.0 / 24.1 / 24.3 | 13.2 / 13.2 / 13.5 | 25.5 / 25.8 / 30.2 | 4 / 4 / 6 | 14.0 / 14.0 / 14.2 | 5.0 / 4.8 / 4.8 |

异常运行：无。没有运行在停止前出现 Flush 失败，客户端也没有报错。

各列的来源：

| 列 | 来源 |
| --- | --- |
| loadavg | 运行开始时的 1 分钟 loadavg |
| 改值→客户端 P50 / P99 | 客户端的 `state_change_to_client_ms` |
| 全量 P99 | 客户端的 `full_mutation_to_client_ms` |
| 帧数 | 客户端收到的帧数 |
| Flush 次数 / Flush 均值 ms | 服务端的 `FlushCalls`，以及 `FlushDuration` 除以 `FlushCalls` |
| 政策 P95/tick / 政策 max/tick | 服务端按 tick 统计的政策阶段耗时 |
| budget_stop | `entitysync.interest.budget_stop.total` |
| 服务端 CPU s / 客户端 CPU s | 运行期间用 `ps` 采样的进程累计 CPU 秒 |

## 文件

| 文件 | 内容 |
| --- | --- |
| `summary.md` | 本文 |
| `runs.jsonl` | 每次运行一行，由 [agg-runs.py](../agg-runs.py) 生成，比上表多 `policy_hist_p95`、`settle_hist_p95`、`log_backlog_end` 等字段 |
| `runs.log` | 门控运行器的记录：每次运行开始和结束时的 loadavg，以及作废记录 |

同一组样本里的其他文件见上级目录的 [README](../README.md)。

## 复跑

1. 在三个提交上各建一个 detached worktree，各自编译 sync-aoi：`GOWORK=off go build -o <bin> ./scripts/perf/sync-aoi`。
2. 写一份运行列表，每行是 `<运行名> <二进制> <参数...>`。运行名用 `o-v8-sync-nest-<点>-r<轮>`，参数用上面的负载参数。格式参考上级目录的 [item2.list](../item2.list)。
3. 用门控运行器 [run-list.sh](../run-list.sh) 按列表顺序跑：`run-list.sh <P> <列表文件> <输出目录>`。它用 `<P>/cdefault/foreign-ext.sh` 检查外来进程，这个脚本不在本目录，要自己准备：它打印的每一行都算外来负载，没有输出才算安静。等待时长由环境变量 `QUIET` 控制，缺省 10 秒。
4. 汇总：`python3 agg-runs.py <输出目录>`。它会写出 `runs.jsonl`，并打印上面那张表。

## 限制

- 只覆盖 8 视野、sync 应用模式、Nest 开启、periodic 模式这一组参数。16 和 0 视野的对照在完整报告里。
- 每个点只有 3 轮。8 视野 P99 的轮间差本身就有 7～12ms，这个样本量分辨不出几 ms 级的 P99 差异。
- 所有运行的退出码都是 1。这是夹具的 50ms 门槛在 periodic 模式下必然触发，不是运行失败。
- 每次运行的原始目录（`server.json`、`client.json`）没有随仓库发布，只保留了 `runs.jsonl` 和 `runs.log`。
