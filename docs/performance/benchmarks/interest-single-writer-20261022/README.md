# Interest 单写者重构前后对比样本

这个目录放的是 Interest 单写者重构前后对比的样本和复跑脚本。分析和结论在报告 [INTEREST-SINGLE-WRITER-20261022](../../INTEREST-SINGLE-WRITER-20261022.md) 里。简单说：业务线程上的直接调用明显变快。sync-aoi 下 Nest ApplySync 在 0 / 4 / 8 视野的延迟下降，ApplyAsync 持平。ApplySync 16 视野仍然超过 50ms 同步周期。

## 测量时间与版本

数据在 2026-10-22 测得。改前是 `494134ae`，改后是 `11988df8`。

- 两边的 sync-aoi 都带上了 `6cffbc03` 的夹具修正。
- ApplySync 16 视野超过了 `SyncApplyMaxExtraViews`（8）。两边都用只把这个值改成 16 的诊断构建，这个构建没有入库。
- 机器是 Apple M5（10 核）、32 GB、macOS / arm64、go1.27.2。sync-aoi 每个进程 GOMAXPROCS 4。

原始的 server.json / client.json、日志和二进制没有随仓库发布。

## 文件

| 文件 | 内容 |
| --- | --- |
| `aoi-o-runs.jsonl` / `aoi-o-summary.md` / `aoi-o-runs.log` | sync-aoi 原场景。jsonl 每次运行一行，字段见下一节；summary 是逐轮汇总；log 是运行记录，含 loadavg |
| `aoi-n-*` | 小块场景，文件组成同上 |
| `aoi-o-harness-apply-*` | 作废的第一遍对照。当时 sync-aoi 的 Nest 模式每个 tick 仍调用 `Apply`，改后的数被压测线程做的 AOI 扭曲了。保留下来作为夹具问题的证据 |
| `policy-base.txt` / `policy-after.txt` / `policy-benchstat.txt` / `policy-runs.log` | policy 包基准，改前 / 改后交替 10 遍的输出、benchstat 对比和运行记录 |
| `extra_bench_test.go.txt` | 另加的两条压测专用基准 `BenchmarkXDirectCallUnderPolicy` 和 `BenchmarkXSyncFlushBacklog`。扩展名改成 `.txt`，免得进构建 |
| `run-aoi.sh` / `run-policy.sh` / `agg-aoi.py` | 门控运行脚本和汇总脚本，用法见“复跑” |
| `storm/` | demo 登录风暴的样本：脚本、场景 `storm.yaml`、loadtest 补丁、运行记录，以及改前 / 改后各 3 轮的报告 |

## sync-aoi 运行记录的字段

运行名的格式是 `<场景>-v<视野>-<sync/async>-<nest/direct>-<base/after>-r<轮>`，例如 `o-v0-async-direct-after-r1`。场景 `o` 是原场景，`n` 是小块场景。

| 字段 | 含义 |
| --- | --- |
| `run` | 运行名 |
| `chg_p50` / `chg_p95` / `chg_p99` / `chg_max` | 改值到客户端的延迟（`state_change_to_client_ms`），毫秒 |
| `delta_p99` / `full_p99` | 增量 / 新订阅全量到客户端的 P99（`delta_mutation_to_client_ms` / `full_mutation_to_client_ms`），毫秒 |
| `frames` | 客户端收到的帧数 |
| `vis` | 结束时可见集合大小的均值 |
| `flushes` | Flush 次数（`FlushCalls`） |
| `flush_ms` / `policy_ms` / `pack_ms` | 每次 Flush 的平均耗时：总计（`FlushDuration / FlushCalls`）、政策阶段、其余部分，毫秒 |
| `pol_tick_p50` / `pol_tick_p95` / `pol_tick_max` | 政策阶段每 tick 耗时，毫秒 |
| `drv_tick_p50` / `drv_tick_p95` | 压测线程每 tick 耗时（`interest.Move` + `Apply`），毫秒 |
| `flush_failures` | Flush 失败数（`FlushFailures`） |
| `flush_failures_before_stop` | server.json 里的同名字段，停机前的 Flush 失败数 |
| `manager_last_error` | 同步管理器最后一次错误 |
| `client_error` | 客户端错误 |
| `server_cpu_s` / `client_cpu_s` | 用 `ps` 采样的服务端 / 客户端累计 CPU 秒 |
| `elapsed_s` | 运行时长，秒 |
| `slow_ticks` / `work_over_50ms_ticks` | 慢 tick 数，服务端工作超过 50ms 的 tick 数 |

## 复跑

### sync-aoi

```sh
run-aoi.sh <目录> <输出> <轮数> o|n
python3 agg-aoi.py <输出>
```

- 轮数默认 2，场景默认 `o`。
- 二进制放在 `<目录>/bin/aoi-{base,after}[-d16]`。带 `-d16` 的是 ApplySync 16 视野用的诊断构建。
- 门控脚本是 [foreign.sh](../nest-batch-heartbeat-20261021/scripts/foreign.sh)，要先拷到 `<目录>/foreign.sh`，`run-aoi.sh` 从那里调用它。每次运行前等 10 秒没有外来 go 进程，运行中发现外来进程就作废重跑。
- `agg-aoi.py` 把每次运行写成 `<输出>/aoi-runs.jsonl`，并把改前 / 改后对照表打印到标准输出。
- sync-aoi 超过自己的 50ms 延迟门槛时以非零码退出（`50ms latency gate failed; reports retained`），`run-aoi.sh` 会把这次运行记成 FAILED。报告是完整的，按正常样本汇总。
- `manager_last_error` 非空时都是停机时的 `sync admission ... context canceled`，改前改后相同。

### policy 包基准

```sh
run-policy.sh <目录> <输出> [遍数]
```

- 遍数默认 10，改前 / 改后交替运行，门控同 `run-aoi.sh`。
- 测试二进制放在 `<目录>/bin/policy-{base,after}.test`。
- 两条额外基准要先把 `extra_bench_test.go.txt` 改回 `.go`，拷进 `framework/sync/entitysync/policy/`，改前和改后各编一次测试二进制。

## 限制

- ApplySync 16 视野的数据来自没有入库的诊断构建。默认构建下 ApplySync 最多只允许主视野加 8 个额外视野。
- `aoi-o-harness-apply-*` 的数据已作废，不要拿它和其他样本比较。
- 改后的 direct 模式不再在压测线程当场算 AOI，direct 行的改前和改后不能直接比。
- 单机、每个配置 2 轮，P99 的轮间差是 1～9ms，16 视野更大。小于这个量级的差异不下结论。
