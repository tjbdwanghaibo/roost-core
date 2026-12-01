# Interest ApplySync 预算计入结算的对照样本

这个目录放的是一组对照运行：ApplySync 的政策阶段预算把结算也算进去之后，sync-aoi 在 16 / 0 / 8 视野下有什么变化。结果是 16 视野的政策阶段每 tick P95 从 35.1～39.6ms 降到 26.9～27.8ms，接近 25ms 预算，但单次最大值仍有 51～57ms；Flush 均值三点都在 43～44ms，因为打包发送那一半不受预算管。0 / 8 视野没有退化。

完整结果表和逐条分析在报告 [INTEREST-SINGLE-WRITER](../../INTEREST-SINGLE-WRITER-20261022.md) 的“ApplySync 预算计入结算”一节。

## 测量时间与版本

数据是 2026-10-22 晚在同一台机器、同一时段测的。三个被测点：

| 点 | 提交 | 说明 |
| --- | --- | --- |
| 改前 | `bb7a734f` | 预算只在两步之间检查 |
| 只含预算 | `be49684b` | 政策阶段预算把结算也算进去 |
| 改后 | `3d727c2f` | 在 `be49684b` 之上还有其他提交 |

16 视野的三个点都用诊断构建：只把 `SyncApplyMaxExtraViews` 改成 16，这个改动没有入库。

8 视野另做了一次单变量复核，被测点是 `be49684b`、`12669852` 和改后的发版候选。`12669852` 让 Interest 执行器一步只在日志的前缀边界停。

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| `summary.md` / `runs.jsonl` / `runs.log` | 16 / 0 / 8 视野三点交替 2 轮：每次一行（`agg-runs.py` 口径，含 loadavg、`budget_stop`、运行末 `log_backlog`、政策 / 结算直方图 P95）与运行记录 |
| `v8-single-variable/` | 8 视野 `be49684b` / `12669852` / 发版候选三点轮转 3 轮的单变量复核 |
| `item2.list` / `run-list.sh` / `agg-runs.py` | 运行列表（`<scratch>` 是占位）、门控运行器与汇总脚本 |

## 测量参数

每次运行的参数都写在 `item2.list` 里：

```sh
-players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50 -apply-mode=sync -nest=true -views-per-player=<16|0|8>
```

每个进程 `GOMAXPROCS=4`。两轮里三个点交替跑，第 2 轮顺序和第 1 轮相反。

## 复跑

1. 三个提交各自检出，在检出里编译 sync-aoi：`GOWORK=off go build -o <scratch>/bin/aoi-base ./scripts/perf/sync-aoi`。二进制名和 `item2.list` 对应：`aoi-base`、`aoi-be49`、`aoi-after`。
   这三个提交里的 sync-aoi 还不导出 Interest 指标。测量时三边都临时打上了同一份只读导出代码，它后来在 `5b4da857` 入库，即 `scripts/perf/sync-aoi/metrics.go` 和 `main.go` 里对应的一行。不打这份代码，`budget_stop`、`log_backlog` 和政策 / 结算直方图 P95 这几列取不到。
2. 16 视野要再编一份诊断构建，命名为 `aoi-<点>-d16`。编之前把 `framework/sync/entitysync/policy/interest.go` 里的 `SyncApplyMaxExtraViews     = 8` 改成 `16`，编完改回去。
3. 把 `item2.list` 里的 `<scratch>` 换成你的目录，然后用 `run-list.sh <P> <列表> <输出目录>` 按顺序跑。
4. 用 `python3 agg-runs.py <输出目录>` 汇总。它把每次运行写成 `<输出目录>/runs.jsonl` 的一行，再按运行名（去掉 `-r<轮>`）分组打印表格。

`run-list.sh` 每次运行前等 `QUIET` 秒（缺省 10）没有外来进程，运行中每 2 秒检查一次，采到外来进程就作废重跑。它调用 `<P>/cdefault/foreign-ext.sh` 判断外来进程，仓库里有一份在 [nest-batch-heartbeat-20261021/cdefault-20261022/foreign-ext.sh](../nest-batch-heartbeat-20261021/cdefault-20261022/foreign-ext.sh)。脚本用 `sysctl -n vm.loadavg` 取负载，按 macOS 写的。

## 限制

- 16 视野的数据来自没有入库的诊断构建。缺省构建里 `SyncApplyMaxExtraViews` 是 8，ApplySync 下配不出 16 视野。
- `log_backlog` 是运行末的 Gauge，停止时日志已排空，所以读到 0。运行中的积压没有按 tick 采样，不能用这一列判断。
- 所有运行都以 1 退出，原因是夹具的 50ms 门槛在 periodic 模式下结构性超出。停止前 Flush 失败为 0。
- 主对照只有 2 轮。8 视野的 P99 轮间差本身有 7～12ms，两轮之间看到的几 ms 差别要靠 `v8-single-variable/` 的 3 轮复核来判断，复核里三点区间互相重叠。
- 每次运行的原始输出目录没有随仓库发布，这里只有汇总后的 `runs.jsonl`、`runs.log` 和 `summary.md`。
