# 批大小与时间片对照

这份汇总比较批量心跳投递（`HB_MODE=c`，每批登记一次 `nest.DispatchTryBatch`）在不同批大小和时间片下的表现。进程 CPU 在这几组参数下基本不变，在 1.84～1.91 核之间。普通业务消息的 p99 随批变大、时间片变长而升高；批越小，驱动 CPU 越高。结果只适用于下面这个 100% 移动的夹具负载，而且测量时组大小是 8，和现在的缺省不同。

主报告是 [NEST-BATCH-HEARTBEAT-20261021](../../../NEST-BATCH-HEARTBEAT-20261021.md)，这组对照的读法和参数建议写在它的“批大小 / 时间片对照”一节。

## 测量时间与版本

数据在 2026-10-22 测得，被测代码是 main `b86c4fa4`。机器是 Apple M5（10 核），32 GB，macOS / arm64，`go1.27.2`，GOMAXPROCS=10。每次运行开始时的 1 分钟 loadavg 在 2.56～4.55 之间。

## 怎么测的

夹具是 [delivery_test.go](../../../../../gameplay/heartbeat/internal/bench/delivery_test.go) 里的 `TestDeliveryRun`。每次运行的负载相同：

| 参数 | 值 |
| --- | --- |
| 实体数 | 5 万 |
| 移动比例（`HB_ACTIVE`） | 1，即 100% 移动 |
| 心跳周期 | 100ms |
| 分辨率（`HB_RES`） | 10ms |
| 分片数 | 1 |
| 快池 worker | 8 |
| 普通业务消息 | 5000 条/s |
| 预热 + 测量 | 3s + 15s |

五个组只在批大小和时间片上不同。批大小用环境变量 `HB_BATCH` 设置。时间片是 `framework/nest/try_batch.go` 里的常量 `tryBatchSlice`，要改常量重新编译。

| 组 | 批大小（`HB_BATCH`） | 时间片（`tryBatchSlice`） | 组大小（`tryBatchGroup`） | 二进制 |
| --- | ---: | ---: | ---: | --- |
| b32 | 32 | 200µs | 8 | `bin-final.test` |
| b64 | 64 | 200µs | 8 | `bin-final.test` |
| b128 | 128 | 200µs | 8 | `bin-final.test` |
| s100 | 64 | 100µs | 8 | `bin-s100.test` |
| s400 | 64 | 400µs | 8 | `bin-s400.test` |

每组跑 3 次，共 3 轮，每轮里五个组的先后顺序轮转。每次运行前，脚本等到 30 秒内没有别的 go 构建、测试或压测进程才开始。运行中每 5 秒检查一次，发现外来进程就作废重跑。运行失败或没有写出结果，也作废重跑。

## 结果

每格是 3 次运行的中位数，方括号里是 [最小–最大]。

| 组 | 移动 | 次数 | 准入消息/s | 进程 CPU 核 | 驱动 CPU 核 | 业务 p50 ms | 业务 p99 ms | 业务 p99.9 ms | 迟到 p50 ms | 迟到 p99 ms | 间隔 p99 ms | 快池等待峰值 | 跳拍/s | 冲突转单目标/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| b64 | 100% | 3 | 7865 [7865–7870] | 1.88 [1.78–1.90] | 0.260 [0.248–0.262] | 0.023 [0.022–0.024] | 0.254 [0.253–0.269] | 0.66 [0.65–0.69] | 5.96 [5.60–6.28] | 8.90 [8.67–9.00] | 102.4 [102.3–102.6] | 67 [66–71] | 0 [0–0] | 4.0 [3.9–4.5] |
| b128 | 100% | 3 | 3970 [3970–3970] | 1.91 [1.80–1.92] | 0.183 [0.178–0.184] | 0.024 [0.023–0.024] | 0.282 [0.270–0.326] | 0.69 [0.61–1.09] | 5.95 [5.73–5.99] | 8.68 [8.64–8.91] | 102.5 [102.5–102.7] | 71 [44–79] | 0 [0–0] | 3.9 [3.7–5.1] |
| s100 | 100% | 3 | 7870 [7870–7875] | 1.86 [1.74–1.92] | 0.251 [0.225–0.253] | 0.022 [0.021–0.023] | 0.215 [0.191–0.219] | 0.53 [0.52–0.58] | 6.18 [6.11–6.52] | 9.21 [9.08–9.27] | 102.4 [102.3–102.4] | 74 [69–90] | 0 [0–0] | 2.8 [2.1–3.3] |
| s400 | 100% | 3 | 7870 [7870–7870] | 1.86 [1.83–1.91] | 0.270 [0.260–0.274] | 0.024 [0.023–0.024] | 0.328 [0.324–0.333] | 0.77 [0.69–0.79] | 5.92 [5.78–6.05] | 8.64 [8.55–8.71] | 102.2 [102.1–102.3] | 85 [75–93] | 0 [0–0] | 4.2 [3.7–4.9] |
| b32 | 100% | 3 | 15680 [15680–15690] | 1.84 [1.81–1.89] | 0.339 [0.331–0.352] | 0.021 [0.021–0.022] | 0.195 [0.191–0.207] | 0.46 [0.43–0.53] | 5.91 [4.54–6.19] | 8.73 [7.40–9.04] | 102.1 [102.1–102.2] | 140 [101–147] | 0 [0–0] | 2.1 [1.8–2.7] |

所有运行的跳拍、准入失败、业务失败和快池拒绝都是 0。

表头和原始数据字段的对应关系：

| 表头 | `sweep.jsonl` 字段 |
| --- | --- |
| 准入消息/s | `hb_admissions_per_s` |
| 进程 CPU 核 | `cpu_cores_process` |
| 驱动 CPU 核 | `driver_cores` |
| 业务 p50 / p99 / p99.9 ms | `biz_latency_ms.p50` / `.p99` / `.p999` |
| 迟到 p50 / p99 ms | `lateness_ms.p50` / `.p99` |
| 间隔 p99 ms | `interval_ms.p99` |
| 快池等待峰值 | `queue_peak_admission` |
| 跳拍/s | `hb_skipped_per_s` |
| 冲突转单目标/s | `c_converted_per_s` |

“冲突转单目标/s”是 Nest `DispatchLaneStats.TryBatchConverted` 在测量窗口内的增量除以秒数。

## 原始数据

| 文件 | 内容 |
| --- | --- |
| [sweep.jsonl](sweep.jsonl) | 15 次运行的原始结果，每行一次 |
| [sweep-runs.log](sweep-runs.log) | 运行记录，含每次开始时的 loadavg |
| [run-sweep.sh](run-sweep.sh) | 跑这组对照的脚本 |
| [agg.py](../scripts/agg.py) | 把 jsonl 汇总成上面那张表 |
| [foreign.sh](../scripts/foreign.sh) | 检查外来 go 进程的门控脚本 |

二进制没有随仓库发布。

## 复跑

在一个独立目录 `$S` 里跑。`foreign.sh` 会排除这个目录下的二进制和名字形如 `bin-*.test` 的进程。下面的命令在仓库根目录执行，`sed -i ''` 是 macOS 写法：

```sh
S=<scratch>/hbrun; mkdir -p $S/sweep
cp docs/performance/benchmarks/nest-batch-heartbeat-20261021/scripts/* $S/
cp docs/performance/benchmarks/nest-batch-heartbeat-20261021/rerun-20261022/run-sweep.sh $S/
git worktree add --detach <scratch>/sweepwt b86c4fa4
cd <scratch>/sweepwt
F=framework/nest/try_batch.go
b() { GOWORK=off go test -c -o $S/$1 ./gameplay/heartbeat/internal/bench; }
b bin-final.test
sed -i '' 's/^const tryBatchSlice = 200 \* time.Microsecond/const tryBatchSlice = 100 * time.Microsecond/' $F; b bin-s100.test
sed -i '' 's/^const tryBatchSlice = 100 \* time.Microsecond/const tryBatchSlice = 400 * time.Microsecond/' $F; b bin-s400.test
cd - && git worktree remove --force <scratch>/sweepwt
nohup caffeinate -i $S/run-sweep.sh $S $S/sweep 3 > $S/sweep/nohup.out 2>&1 &
# 跑完后汇总
python3 $S/agg.py $S/sweep/delivery.jsonl
```

`run-sweep.sh` 的参数是 `<S> <OUT> [ROUNDS]`，轮数缺省为 3。运行记录写到 `$OUT/run.log`，结果追加到 `$OUT/delivery.jsonl`。原来那次 15 次运行从第一次开始到全部结束约 12 分钟。

## 限制

- 表里没有一行对应现在的缺省。测量时 `tryBatchGroup` 是 8、`tryBatchSlice` 是 200µs；现在 `framework/nest/try_batch.go` 里分别是 4 和 100µs。组大小和“组 4 + 时间片 100µs”的对照见主报告。
- 进程 CPU 在各组之间的差距在噪声内。每组只有 3 次运行，这份数据分不出参数对进程 CPU 的影响。
- 只测了 100% 移动。夹具里的心跳回调很轻，真实移动回调（带事务）下没有测。
- 只在 macOS 上测过。macOS 上 Go 调度器的 `usleep` 计入 CPU，Linux 上的结果可能不同。
- 门控只看得到 go 构建、测试、压测进程，以及 `dsymutil` 和 `benchstat`。同机的非 go 负载看不到，会混进结果。
- 时间片 100µs 和 400µs 的二进制是改常量另编的，源码改动没有入库，复跑时要按上面的命令自己编。
