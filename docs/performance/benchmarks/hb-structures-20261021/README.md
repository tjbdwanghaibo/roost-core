# 心跳调度结构与投递方式基准样本

这个目录放的是心跳调度结构和投递方式两组对比的原始样本和汇总表。调度结构上，按档分环（`tier`）收集最快、常驻内存最少。投递方式上，5 万实体、100ms 周期、10ms 分辨率、1 个驱动、100% 移动时，进程 CPU 是单目标 Dispatch（X）4.25 核、DispatchBroadcast（Z）1.90 核、按组批量（Y）0.77 核。结论、分析和适用范围见报告 [HB-STRUCTURES-20261021](../../HB-STRUCTURES-20261021.md)，这里只说明每个文件是什么、怎么复跑。

被测原型在 [gameplay/heartbeat/internal/bench](../../../../gameplay/heartbeat/internal/bench/)。

## 测量时间与环境

数据测于 2026-10-21，基于提交 `75006a01`。机器是 Apple M5（10 核）、32 GB，macOS / arm64，`go1.27.2`，GOMAXPROCS=10。

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| `sched-benchstat.txt` | 对比一：10 遍干净样本合并后的 benchstat（ns/op、B/op、allocs/op、每格 p50 / p99 / max、liveB/reg、既有项目的 map 预分配） |
| `sched-passes.log` | 对比一每遍的起止、loadavg 与干净 / 作废判定（采到外来 go 构建 / 测试进程即作废） |
| `phase-distribution.md` | 每格到期数量分布（`HB_DIST_OUT`） |
| `delivery.jsonl` | 对比二：48 次运行的原始结果（每行一次，含配置） |
| `delivery-summary.md` | 按组汇总（中位数 [最小–最大]），由 `scripts/agg-delivery.py` 生成 |
| `delivery-runs.log` | 对比二每次运行的时刻、参数与 loadavg |
| `pprof-cpu-{x,y,z}-cum.txt`、`pprof-mutex-{x,y,z}.txt` | 100% 移动、10ms、1 个驱动的 CPU（按累计排序）与 mutex profile 摘要；与正式测量分开运行，计数见 `profile-runs.jsonl` |
| `scripts/` | 门控（等机器安静、运行中采样外来进程）、运行与汇总脚本 |

## 复跑

先编译测试二进制：

```sh
GOWORK=off go test -c -o bench.test ./gameplay/heartbeat/internal/bench
```

`scripts/` 里的脚本按固定目录布局找文件：`bench.test` 放在 `scripts/` 的上一级目录，输出写在那一级的 `sched/` 和 `delivery/` 下。`foreign.sh` 按路径 `hbbench/bench.test` 把自己排除在外来进程之外，所以这个上一级目录要叫 `hbbench`。

| 脚本 | 作用 |
| --- | --- |
| `run-sched.sh` | 对比一：每遍跑一次全部子基准，遍与遍之间等机器安静，直到有 10 遍干净样本（最多 16 遍） |
| `run-delivery2.sh` | 对比二：16 组参数 × 3 轮，轮内按轮号轮转顺序；有外来进程的那次丢弃并重跑 |
| `wait-quiet.sh` | 等到连续 30 秒没有别的 go 构建 / 测试进程，最多等 20 分钟 |
| `sampler.sh` | 运行中每 5 秒记录一次外来进程 |
| `foreign.sh` | 打印 CPU 超过 5% 的外来进程（go 构建 / 测试 / 压测，以及 `mongod`、`nats-server`、`redis-server`），没有输出表示机器安静 |
| `agg-delivery.py` | 把 `delivery.jsonl` 按组汇总成中位数与 [最小, 最大] |
| `sched-table.py` | 把 benchstat 输出整理成以结构为列的表 |

对比一跑完后，在 `sched/` 下合并样本：`"$(go env GOPATH)/bin/benchstat" pass-*.txt`。

相位分布表单独生成：

```sh
HB_DIST_OUT=dist.md GOWORK=off go test -count=1 -run TestPhaseDistribution ./gameplay/heartbeat/internal/bench
```

## 限制

- 门控只能看到 `foreign.sh` 匹配的那些进程。系统常驻负载（比如周期性冲高的 `sysmond`）看不到，loadavg 记在 `sched-passes.log` 和 `delivery-runs.log` 里，读数时可以对照。
- 正式测量的原始逐遍输出和等待记录没有随仓库发布，目录里只有上表列出的文件。
