# 批量心跳的组大小与时间片对照

这份汇总在同一时段里比较了心跳的几种投递方式：单目标 `Dispatch`、四种批量作业参数组合，以及不挂心跳的基线，每组跑 3 次。批量作业的进程 CPU 大约是单目标 `Dispatch` 的一半；四种批量组合里，组 4 / 时间片 100µs 的普通业务消息 p99 最低（0.104 ms），进程 CPU 和组 4 / 200µs 差不多。这组参数就是 `framework/nest/try_batch.go` 现在的缺省值（`tryBatchGroup = 4`、`tryBatchSlice = 100 * time.Microsecond`）。

完整分析见报告 [NEST-BATCH-HEARTBEAT-20261021.md](../../../NEST-BATCH-HEARTBEAT-20261021.md)。

## 测量条件

测量时间与版本：2026-10-22 20:31～20:47，main `3d727c2f`。

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5（10 核），32 GB，macOS / arm64 |
| Go | `go1.27.2`，GOMAXPROCS=10 |
| 用例 | `gameplay/heartbeat/internal/bench` 的 `TestDeliveryRun` |
| 实体 | 50000 个，100% 移动（`HB_ACTIVE=1`） |
| 心跳周期 | 100ms（`HB_PERIOD` 缺省值） |
| 时间轮精度 | `HB_RES=10ms` |
| 分片 | 1 |
| 快池 worker | 8 |
| 每个批量作业的目标数 | 64（`HB_BATCH` 缺省值） |
| 业务消息 | 5000 条/s，随机打到全部实体，单目标 `Dispatch` |
| 预热 / 测量 | 3 s / 15 s |
| 轮次 | 3 轮，轮内轮转各组的顺序 |
| 开始时 1 分钟 loadavg | 3.38～6.78（宿主常驻 sysmond、WindowServer、CorpLink，空载约 3～4） |

每次运行前，门控脚本要等 30 秒内没有外来负载。运行中每 2 秒检查一次，发现外来负载就作废这次结果并重跑。外来负载包括别的 go 构建 / 测试 / 压测进程，以及用户目录、临时目录、brew 下 CPU 超过 20% 的可执行文件（见 `foreign-ext.sh`）。

## 各组含义

组大小（`tryBatchGroup`）和时间片（`tryBatchSlice`）是编译期常量，所以每种组合各编一个测试二进制。

| 组 | `HB_MODE` | 投递方式 | 组大小 | 时间片 |
| --- | --- | --- | ---: | ---: |
| none | `none` | 不挂心跳，只有业务消息（基线） | — | — |
| X | `x` | 每拍每个到期登记一条单目标 `nest.Dispatch` | — | — |
| Cg8s200 | `c` | `nest.DispatchTryBatch` 批量作业 | 8 | 200µs |
| Cg4s100 | `c` | `nest.DispatchTryBatch` 批量作业 | 4 | 100µs |
| Cg8s100 | `c` | `nest.DispatchTryBatch` 批量作业 | 8 | 100µs |
| Cg4s200 | `c` | `nest.DispatchTryBatch` 批量作业 | 4 | 200µs |

## 结果

每格是 3 次的中位数，方括号里是 [最小–最大]。

| 组 | 移动 | 次数 | 准入消息/s | 进程 CPU 核 | 驱动 CPU 核 | 业务 p50 ms | 业务 p99 ms | 业务 p99.9 ms | 迟到 p50 ms | 迟到 p99 ms | 间隔 p99 ms | 快池等待峰值 | 跳拍/s | 冲突转单目标/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| none | — | 3 | 0 [0–0] | 0.19 [0.18–0.20] | 0.000 [0.000–0.000] | 0.026 [0.025–0.028] | 0.098 [0.089–0.135] | 0.27 [0.21–0.42] | 0.00 [0.00–0.00] | 0.00 [0.00–0.00] | 0.0 [0.0–0.0] | 21 [4–43] | 0 [0–0] | 0.0 [0.0–0.0] |
| X | 100% | 3 | 499999 [499996–500337] | 3.00 [2.92–3.01] | 0.626 [0.620–0.628] | 0.013 [0.013–0.014] | 0.095 [0.094–0.103] | 0.53 [0.50–7.18] | 7.37 [7.12–7.85] | 10.90 [10.50–11.90] | 101.5 [101.4–102.0] | 2894 [1630–5872] | 0 [0–0] | 0.0 [0.0–0.0] |
| Cg8s200 | 100% | 3 | 7870 [7865–7870] | 1.52 [1.51–1.54] | 0.170 [0.169–0.205] | 0.017 [0.017–0.017] | 0.163 [0.159–0.264] | 0.28 [0.27–0.89] | 4.77 [4.71–5.35] | 7.04 [6.44–8.37] | 101.3 [101.3–103.0] | 64 [64–150] | 0 [0–0] | 3.7 [2.7–3.7] |
| Cg4s100 | 100% | 3 | 7870 [7870–7870] | 1.52 [1.49–1.53] | 0.115 [0.115–0.127] | 0.018 [0.017–0.018] | 0.104 [0.103–0.134] | 0.18 [0.18–0.83] | 6.29 [5.78–6.69] | 8.23 [7.91–8.76] | 101.4 [101.4–102.3] | 76 [74–184] | 0 [0–0] | 1.7 [1.3–2.1] |
| Cg8s100 | 100% | 3 | 7870 [7870–7870] | 1.41 [1.33–1.57] | 0.162 [0.161–0.163] | 0.017 [0.016–0.017] | 0.159 [0.132–0.165] | 0.82 [0.32–1.23] | 5.73 [5.31–6.25] | 8.13 [8.06–8.17] | 102.0 [101.4–102.1] | 156 [71–191] | 0 [0–0] | 2.3 [2.1–2.7] |
| Cg4s200 | 100% | 3 | 7870 [7870–7870] | 1.48 [1.47–1.53] | 0.119 [0.117–0.122] | 0.018 [0.017–0.018] | 0.149 [0.149–0.152] | 0.22 [0.20–0.27] | 5.65 [5.41–6.44] | 7.14 [7.03–8.02] | 101.5 [101.5–101.5] | 78 [71–113] | 0 [0–0] | 2.6 [2.5–3.0] |

全部运行里，跳拍、准入失败、业务失败、快池拒绝都是 0。汇总脚本检查的字段是 `hb_queue_full_total`、`hb_admit_err_total`、`biz_fail_total`、`short_rejected`、`hb_skipped_total`、`c_handed_back_total`。

### 列的含义

| 列 | JSON 字段 | 含义 |
| --- | --- | --- |
| 准入消息/s | `hb_admissions_per_s` | 心跳每秒提交给 Nest 的作业数。X 每个到期登记一条，批量组每个批量作业一条 |
| 进程 CPU 核 | `cpu_cores_process` | 测量窗口内整个进程的 CPU 时间除以墙钟时间 |
| 驱动 CPU 核 | `driver_cores` | 心跳驱动循环推进时间轮、提交作业所花的时间，除以墙钟时间 |
| 业务 p50 / p99 / p99.9 ms | `biz_latency_ms` | 业务消息从发出到 handler 开始执行的延迟 |
| 迟到 p50 / p99 ms | `lateness_ms` | 心跳实际执行时间比计划时间晚多少 |
| 间隔 p99 ms | `interval_ms.p99` | 同一登记相邻两拍的间隔 |
| 快池等待峰值 | `queue_peak_admission` | 快池等待队列长度的峰值，由 Nest 自己记录，覆盖整个运行（含预热） |
| 跳拍/s | `hb_skipped_per_s` | 每秒跳过的拍数 |
| 冲突转单目标/s | `c_converted_per_s` | 批量作业里遇到同 ID 冲突、在 Nest 里当场转成单目标作业的次数 |

## 怎么读这些数字

- 进程 CPU：四个批量组是 1.41～1.52 核，X 是 3.00 核。驱动 CPU 从 X 的 0.626 核降到 0.115～0.170 核。
- 业务 p99：Cg4s100 是 0.104 ms，和 X 的 0.095 ms、无心跳基线的 0.098 ms 接近。其余三个批量组是 0.149～0.163 ms。
- 业务 p99.9：Cg4s100 最低，是 0.18 ms。Cg8s100 最高，是 0.82 ms。X 的中位数是 0.53 ms，但有一次到了 7.18 ms。
- 组大小是主要因素，时间片缩到 100µs 只在组 4 时明显起作用：组 8 下 100µs 和 200µs 的 p99 是 0.159 对 0.163 ms，组 4 下是 0.104 对 0.149 ms。
- 时间片缩短的代价是心跳迟到略升：组 4 下迟到 p99 从 7.14 ms（200µs）升到 8.23 ms（100µs）。X 是 10.90 ms。
- 间隔 p99：有心跳的各组都在 101.3～102.0 ms，没有跳拍。
- 快池等待峰值：X 是 2894，批量组是 64～156。

## 原始数据和脚本

| 文件 | 内容 |
| --- | --- |
| [night-delivery.jsonl](night-delivery.jsonl) | 18 次运行的原始输出，每行一次 |
| [night-runs.log](night-runs.log) | 运行记录，含每次开始和结束时的 loadavg，以及被门控作废的运行 |
| [run-cdefault.sh](run-cdefault.sh) | 按组轮转跑 N 轮的驱动脚本 |
| [foreign-ext.sh](foreign-ext.sh) | 门控脚本，打印外来负载进程 |
| [../scripts/agg.py](../scripts/agg.py) | 把 jsonl 汇总成上面的结果表 |

测试二进制没有随仓库发布。

## 复跑

在仓库根目录执行。`run-cdefault.sh` 需要 4 个测试二进制，文件名和参数的对应关系是：`bin-final.test` 组 4 / 200µs，`bin-g8.test` 组 8 / 200µs，`bin-s100.test` 组 4 / 100µs，`bin-s100g8.test` 组 8 / 100µs。X 和 none 用 `bin-final.test`。

现在源码里的缺省是组 4 / 100µs，所以先编 `bin-s100.test`，再改常量编另外三个：

```sh
S=<scratch>/cdefault; mkdir -p $S/meas
cp docs/performance/benchmarks/nest-batch-heartbeat-20261021/cdefault-20261022/{run-cdefault.sh,foreign-ext.sh} \
   docs/performance/benchmarks/nest-batch-heartbeat-20261021/scripts/agg.py $S/
F=framework/nest/try_batch.go
b() { GOWORK=off go test -c -o $S/$1 ./gameplay/heartbeat/internal/bench; }
b bin-s100.test                                                         # 组 4、100µs（缺省）
sed -i '' 's/^const tryBatchGroup = 4/const tryBatchGroup = 8/' $F; b bin-s100g8.test
sed -i '' 's/^const tryBatchSlice = 100 \* time.Microsecond/const tryBatchSlice = 200 * time.Microsecond/' $F; b bin-g8.test
sed -i '' 's/^const tryBatchGroup = 8/const tryBatchGroup = 4/' $F; b bin-final.test
git checkout $F && git status --porcelain                              # 必须干净
nohup caffeinate -i $S/run-cdefault.sh $S $S/meas 3 > $S/meas/nohup.out 2>&1 &
python3 $S/agg.py $S/meas/delivery.jsonl
```

`run-cdefault.sh` 的参数依次是工作目录、输出目录和轮数（缺省 3）。结果追加到输出目录的 `delivery.jsonl`，运行记录写到 `run.log`。

> **注意**：四个二进制都编完再起压测。压测期间不要在本机编译，否则门控会不断作废重跑。

命令里的 `sed -i ''`、`caffeinate`，以及脚本里读 loadavg 用的 `sysctl -n vm.loadavg`，都只按 macOS 写过。

## 限制

- 只有一个时段，每组 3 次。不同时段之间宿主噪声会让进程 CPU 和业务 p99 整体偏移，跨时段比较要谨慎。
- 心跳回调只做少量内存计算。真实移动回调（约 5～20µs，带事务）和热点实体下的表现，这组数据不能回答。用例另有 `HB_CB_US`、`HB_BIZ_US`、`HB_HOT`、`HB_HOT_SHARE` 开关可以近似这两种情况。其中 `HB_CB_US` 只是让回调忙等占住 worker，不写 DAO、不进 WAL。
- 只在 macOS / arm64 上测过，Linux 没有复测。macOS 上 Go 调度器空转的开销会计入进程 CPU，X 和批量组的 CPU 差距在 Linux 上可能不同。
- 门控只能发现规则覆盖的进程。系统常驻进程等其他负载看不到，只能从 loadavg 间接判断。
- 组大小和时间片是编译期常量，不能在运行时配置。想用别的值，要改 `framework/nest/try_batch.go` 后重新编译。
