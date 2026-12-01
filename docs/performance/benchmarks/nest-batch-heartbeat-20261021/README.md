# Nest 批量心跳作业：随仓样本

这个目录放的是 Nest 批量心跳作业压测的样本：原始 jsonl、汇总表、运行记录、压测脚本和变异核对的输出。批量作业就是心跳投递 `heartbeat.delivery: batch`，在夹具里对应 `HB_MODE=c`。结论、数据表和各组的含义都在报告 [NEST-BATCH-HEARTBEAT-20261021](../../NEST-BATCH-HEARTBEAT-20261021.md) 里，这里只说明每个文件是什么、怎么复跑。

在同一时段、100% 移动下，批量作业把进程 CPU 从单目标 `Dispatch`（X 组）的 3.00 核降到 1.48～1.52 核，代价是同一快池上普通业务消息的 p99 变高。用现在的缺省参数（组 4 / 时间片 100µs），业务 p99 从 0.095ms 升到 0.104ms。

夹具在 [gameplay/heartbeat/internal/bench](../../../../gameplay/heartbeat/internal/bench/)。

## 测量时间与版本

| 数据 | 时间 | 被测版本 |
| --- | --- | --- |
| `paused-round1*` | 2026-10-21 | 分支 `perf/nest-batch-heartbeat`（基于 `07ea71b9`） |
| `rerun-20261022/` | 2026-10-22 | main `b86c4fa4`；X0 和改前微基准是 `07ea71b9` |
| `cdefault-20261022/night-*` | 2026-10-22 晚 | main `3d727c2f` |

机器是 Apple M5（10 核），32 GB，macOS / arm64，`go1.27.2`，GOMAXPROCS=10。

## 目录内容

| 文件 | 内容 |
| --- | --- |
| `mutations.txt` | 23 条变异核对在最终代码上重跑一次的失败文本 |
| `paused-round1.jsonl` | 2026-10-21 压测暂停前采到的第 1 轮，每组只跑 1 次，不作结论 |
| `paused-round1-runs.log` | 上面这一轮的运行记录 |
| `paused-round1-summary.md` | 上面这一轮用 `scripts/agg.py` 做的汇总 |
| `scripts/` | 正式对比、微基准和 profile 的脚本，见下一节 |
| `cdefault-20261022/` | 批量作业组大小和时间片的同时段对照，见“参数对照” |
| `rerun-20261022/` | 正式对比、补充轮、批大小 / 时间片对照、普通 Nest 微基准和 profile，见“正式对比与对照” |
| `dispatch-d/` | 前置实验“批量入队、逐个执行”的样本：`delivery-summary.md` 是投递压测摘要，`micro-benchstat.txt` 是 Nest 微基准的 benchstat（改前 `be5a76f5` 与原型分支交替 6 遍） |

原始输出和测试二进制没有随仓库发布。

## 脚本

| 脚本 | 用途 |
| --- | --- |
| `scripts/foreign.sh` | 门控：列出本机上别的 go 构建、测试、压测进程，排除本目录下自己的二进制 |
| `scripts/run-formal.sh` | 正式对比 |
| `scripts/run-micro.sh` | 普通 Nest 微基准 |
| `scripts/run-prof.sh` | profile |
| `scripts/chain.sh` | 把上面几步串起来跑 |
| `scripts/agg.py` | 汇总 jsonl |
| `scripts/mutate.py` | 跑变异核对 |
| `scripts/muts-final.json` | 最终一次变异核对用的变异清单 |
| `scripts/muts-all.json`、`muts-more.json`、`muts-switch.json`、`muts-freeze.json` | 分批做变异核对时的清单 |

复跑步骤在报告的复跑步骤一节。

`mutate.py` 里的仓库路径（`root`）是按原测量机器写死的。复跑前改成你自己的检出目录。

## 正式对比与对照

`rerun-20261022/` 是 2026-10-22 在 main `b86c4fa4` 上补测的数据。

| 文件 | 内容 |
| --- | --- |
| `formal-raw.jsonl` | 正式对比的全部行 |
| `formal.jsonl` | 进入正式表的行：剔除了与一次本机短编译重叠、门控没采到的 C 100% 第 1 轮，加上补跑的第 4 轮 |
| `formal-summary.md` | 正式对比汇总 |
| `formal-runs.log` | 正式对比运行记录 |
| `redo-c100.sh` | 补跑 C 100% 的脚本 |
| `supp*`（`supp.jsonl`、`supp-summary.md`、`supp-runs.log`） | 同一时段的补充轮 |
| `run-supp.sh` | 补充轮脚本 |
| `sweep*`（`sweep.jsonl`、`sweep-summary.md`、`sweep-runs.log`） | 批大小 / 时间片对照 |
| `run-sweep.sh` | 批大小 / 时间片对照脚本 |
| `micro-base.txt`、`micro-final.txt`、`micro-benchstat.txt` | 普通 Nest 微基准：改前、改后和 benchstat 对比 |
| `micro-runs.log` | 微基准运行记录 |
| `prof/` | profile 文本，每份是 `pprof -top` 的前 60 行；另有 profile 运行的计数 `profile-runs.jsonl` 和运行记录 `runs.log` |

时间片 100µs / 400µs、组大小 4 / 16 的测试二进制，是从只改了 `tryBatchSlice` / `tryBatchGroup` 两个常量的源码编出来的。这份源码没有入库。两个常量在 `framework/nest/try_batch.go`。

## 参数对照

`cdefault-20261022/` 是 2026-10-22 对批量作业参数的同时段对照，都是 100% 移动、轮内轮转。

| 文件 | 内容 |
| --- | --- |
| `run-cdefault.sh` | 对照脚本。六组：X、组 4 / 200µs、组 8 / 200µs、组 4 / 100µs、组 8 / 100µs、无心跳 |
| `foreign-ext.sh` | 门控，在 `scripts/foreign.sh` 的基础上加一条：用户目录、临时目录、brew 下 CPU 超过 20% 的可执行文件也算外来负载 |
| `stopped-round1.jsonl` | 上午中途停下前完成的 4 次。用的是旧标签：`Cs100` 是组 8 / 100µs，`Cg4` 是组 4 / 200µs，`Cs100g4` 是组 4 / 100µs |
| `stopped-round1-runs.log` | 上面 4 次的运行记录 |
| `night-delivery.jsonl` | 当晚 3 轮的原始数据 |
| `night-summary.md` | 当晚 3 轮的汇总 |
| `night-runs.log` | 当晚 3 轮的运行记录，含每次开始和结束时的 loadavg |

上午停下的那一轮只有第 1 轮，没有 X 与组 8 / 200µs 的同时段对照，不作结论。

复跑命令在报告“缺省参数的调整”一节。

`run-cdefault.sh` 把 `bin-final.test` 当作组 4 / 200µs，这是测量时的缺省。现在 `framework/nest/try_batch.go` 的缺省是组 4 / 100µs，复跑时每个二进制都要按它代表的组合改常量重编。

## 限制

- 只在 macOS / arm64 上测过，Linux 没有复测。macOS 上 `runqgrab` 的 `usleep` 计入 CPU，可能高估调度器成本。
- `scripts/foreign.sh` 只看得到 go 构建、测试、压测进程，看不到非 go 负载。`foreign-ext.sh` 只多看用户目录、临时目录和 brew 下的进程。
- 2026-10-22 的正式对比跨了两个宿主时段，同一组的进程 CPU 和业务 p99 在两个时段明显不同，原因没有确认。只在同一时段内比较各组。
- 夹具里的心跳回调是几十纳秒的内存计算。真实移动回调（5～20µs、带事务）和热点实体的情况没有测。
