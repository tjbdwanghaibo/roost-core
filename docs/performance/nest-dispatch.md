# Nest 调度与热路径性能基线

本报告覆盖 Nest 调度器的热路径设计与微基准结果：包括正式共享依赖调度（按实体 ID 前驱链）与测试对照组（按 `ID % worker` 分片）的吞吐与延迟对比、热点调用链路基准（`BenchmarkNestHotPath` / `BenchmarkNestHotPathCompletionPump`），以及本地复跑命令。

所有数据均为单机调度微基准，不包含实体数据库持久、网络传输和客户端解码。

## 核心结论

- **空 handler（极轻回调）**：4 worker 下 ID 分片吞吐是共享调度的 **2.43～6.33×**，共享队列锁与依赖登记是主要开销点。
- **有计算量的 handler**：均匀 ID 下，10µs 时分片仅快约 **6%**，20～200µs 时两者相差 **0～3%**，业务计算占比越高差距越小。
- **分片碰撞与慢任务混合**：当不同实体 ID 落入同一分片，或存在 1% 慢任务（200ms）混杂时，Nest 共享调度可将空闲 worker 调度给其他实体，吞吐是分片方案的 **2.9～4.7×**。
- **单热点 ID**：两者均必须串行，吞吐基本一致。
- **批量心跳路径**：在 5 万实体、100ms 心跳全移动的混合负载下，默认批量心跳（批 64 / 组 4 / 时间片 100µs）进程 CPU 为 **1.52 核**（相对单目标 Dispatch 的 3.00 核省约一半），普通业务 p99 维持 **0.104ms**。

## 当前热路径设计要点

Nest 正式队列（[`framework/nest/dispatch_queue.go`](../../framework/nest/dispatch_queue.go)）采用共享依赖调度以保证多实体原子操作、慢准备（IO 池）、内部续行和有序生命周期契约：

- **三通道聚合布局**：`short`、`io`、`long` 三条执行通道的配置、就绪链表、等待链表与计数聚合在 `lanes [dispatchLaneCount]dispatchLane`（184 字节/lane），队列统一维护跨通道的实体 ID 前驱依赖与生命周期。
- **紧凑 `dispatchJob` 布局**：指针与切片前置、布尔标志置尾，单目标实体 ID 直接内联在 `inlineID [1]int64` 中，避免额外切片分配；入队/就绪时间戳存储为相对队列 `clockOrigin` 的单调 `time.Duration` 而非完整 `time.Time`。64 位平台上单 job 占 **120 字节**，单请求调度基准分配为 **177 B/op、4 allocs/op**。
- **批量心跳旁路（`DispatchTryBatch`）**：通过 `tryBatch` 字段复用同一队列，跳过逐实体前驱链登记，按批与时间片让渡 worker，避免高频心跳挤占普通业务尾延迟。
- **完成泵快路径**：启用异步完成泵（`NestOptionWithPipelinedAsyncCompletion`）后，普通 handler 提交前仅检查同实体是否存在在途异步完成，无在途时走快路径。

> 对照用的按 ID 分片调度仅实现在测试文件 [`framework/nest/dispatch_compare_bench_test.go`](../../framework/nest/dispatch_compare_bench_test.go) 中，只接受单个正整数 ID，不具备多 ID 原子执行、慢准备、续行和停机重试能力，不能直接替换生产 Nest。

## 共享调度 vs 按 ID 分片

### 测量口径

- **并发与窗口**：4 个 worker（`GOMAXPROCS=4`）、主矩阵 4 个生产者，固定在途窗口 64 条（完成一条补一条），等待队列容量 65,536（远未触及上限）。
- **公平执行包装**：两边均创建 `fctx` 快 worker 上下文，走相同的 `SafeFunc` 与 `Msg.OnRelease`；任何准入拒绝、未完成或排空失败直接判样本无效。
- **CPU 工作量校准**：每进程单线程校准一次固定整数运算次数（取 5 次中位数），不用“忙等到墙钟截止”以防混入抢占噪声；报告中同步记录实际 `handler` 平均耗时。
- **ID 分布**：
  - `uniform`：1～10,000 均匀分布，四个分片负载平衡；
  - `colliding_ids`：`(序号 % 10000) × worker数 + 1`，不同实体人为全部落入同一分片；
  - `hot_id`：全部为 `ID=1`，双方必须串行。

### 10～500µs 短 handler 对比（macOS）

环境：Apple M5 / macOS arm64 / Go 1.27.0，`GOMAXPROCS=4`，4 worker / 4 生产者 / 64 在途，每组 3 次中位数，`benchtime=1s`（500µs 均匀档另以 5 次、`benchtime=2s` 复测校准），全部零拒绝。

**均匀 ID：**

| 名义 handler µs | Nest 完成/s | ID 分片 完成/s | 分片 / Nest | Nest 总 P99 ms | ID 分片 总 P99 ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| 10 | 336,284 | 356,191 | 1.059× | 0.200 | 0.182 |
| 20 | 175,484 | 181,222 | 1.033× | 0.356 | 0.362 |
| 50 | 71,936 | 73,229 | 1.018× | 0.848 | 0.897 |
| 100 | 36,695 | 36,663 | 0.999× | 1.612 | 1.784 |
| 200 | 18,085 | 18,464 | 1.021× | 3.270 | 3.506 |
| 500（5 次复测） | 7,208 | 7,325 | 1.016× | 8.380 | 8.795 |

**不同 ID 全部落入同一分片（碰撞场景）：**

| 名义 handler µs | Nest 完成/s | ID 分片 完成/s | 分片 / Nest | Nest 总 P99 ms | ID 分片 总 P99 ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| 10 | 331,731 | 70,995 | 0.214× | 0.205 | 0.932 |
| 20 | 177,169 | 38,038 | 0.215× | 0.346 | 1.718 |
| 50 | 72,712 | 16,023 | 0.220× | 0.830 | 4.037 |
| 100 | 36,694 | 8,856 | 0.241× | 1.603 | 7.387 |
| 200 | 18,421 | 4,617 | 0.251× | 3.195 | 14.140 |
| 500 | 7,383 | 1,868 | 0.253× | 8.195 | 34.630 |

**同一热点 ID（`ID=1`）：**

| 名义 handler µs | Nest 完成/s | ID 分片 完成/s | 分片 / Nest | Nest 总 P99 ms | ID 分片 总 P99 ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| 10 | 69,987 | 70,541 | 1.008× | 0.955 | 0.934 |
| 50 | 16,024 | 16,550 | 1.033× | 4.041 | 4.035 |
| 100 | 8,883 | 8,883 | 1.000× | 7.325 | 7.344 |
| 500 | 1,878 | 1,906 | 1.015× | 34.590 | 35.050 |

> 在同机紧凑 `dispatchJob` 布局下，Nest 均匀 ID 的单请求吞吐可达约 1,423,089 次/s（noop），10µs / 100µs / 500µs 分别为 338,561 / 36,659 / 7,391 次/s，分配稳定在 177～179 B/op。

### 主矩阵与慢任务混合（Windows）

环境：Windows/amd64、AMD Ryzen 7 5800H、Go 1.27.0，`GOMAXPROCS=4`，每组 3 次中位数，`benchtime=2s`，全部零拒绝。`wait_*` 用 `Sleep` 模拟快 worker 被阻塞占用，`cpu_mixed_1pct` 为每第 100 条执行 200ms 计算、其余 1ms。

| handler | ID 分布 | Nest 次/s | ID 分片 次/s | 分片 / Nest |
| --- | --- | ---: | ---: | ---: |
| noop | uniform | 742,393 | 4,698,013 | 6.33× |
| noop | colliding_ids | 775,101 | 1,882,628 | 2.43× |
| noop | hot_id | 671,843 | 1,667,869 | 2.48× |
| cpu_1ms | uniform | 3,920 | 3,670 | 0.94× |
| cpu_1ms | colliding_ids | 3,353 | 928 | 0.28× |
| cpu_1ms | hot_id | 924 | 930 | 1.01× |
| cpu_200ms | uniform | 18.24 | 17.44 | 0.96× |
| cpu_200ms | colliding_ids | 17.19 | 5.29 | 0.31× |
| cpu_200ms | hot_id | 5.28 | 5.24 | 0.99× |
| wait_1ms | uniform | 2,635 | 2,702 | 1.03× |
| wait_1ms | colliding_ids | 2,715 | 706 | 0.26× |
| wait_200ms | uniform | 19.47 | 19.46 | 1.00× |
| wait_200ms | colliding_ids | 19.47 | 4.99 | 0.26× |
| cpu_mixed_1pct | uniform | 1,253 | 433 | 0.35× |
| cpu_mixed_1pct | colliding_ids | 1,264 | 320 | 0.25× |
| cpu_mixed_1pct | hot_id | 336 | 337 | 1.00× |

均匀 ID 下的请求总耗时 P99（ms）：`cpu_1ms` 为 15.82 vs 18.54，`cpu_mixed_1pct` 为 200.5 vs 221.5（其中等待 P99 为 66.2 vs 220.5，分片方案慢任务拖累同分片队列更明显）。

**生产者数量对照（空 handler，4 worker，总窗口 64）：**

| 生产者数 | Nest 次/s | ID 分片 次/s |
| --- | ---: | ---: |
| 1 | 780,597 | 1,989,974 |
| 4 | 668,080 | 5,117,370 |
| 16 | 727,071 | 4,681,354 |

**锁诊断要点**：对 `noop/uniform` 采样 3s mutex profile，Nest 累计记录约 18.18s goroutine 等待（准入路径约 8.43s、worker 取任务与完成收尾解锁共约 9.72s）。在空 handler 下共享队列锁是主要争用点，同时 CPU profile 中还包含信号量唤醒、map 与 `fctx` 开销。

## 热点链路微基准

除了调度器对比外，[`framework/nest/hot_path_bench_test.go`](../../framework/nest/hot_path_bench_test.go) 提供正式 `Client → 队列 → Guard → Handler` 完整热路径基准（Mock Getter，固定在途窗口 64）：

| 基准名 | 覆盖维度 | 测什么 |
| --- | --- | --- |
| `BenchmarkNestHotPath` | `cpu={false,true}` × `workers={1,8}` × `independent={false,true}` × `shape={single,multi2,multi4,groups1,groups8,groups32}` × `async={false,true}` | 单实体、多实体原子锁与多组派发（`Request` / `Dispatch`、`Multi`、`MultiGroup`）在空载和含计算量下的吞吐与分配。 |
| `BenchmarkNestHotPathCompletionPump` | `workers={1,8}` × `shape={single,multi4}` × `async={false,true}` | 引擎启用异步完成泵（指向另一 handler）时，普通 handler 提交快路径的额外检查开销。 |

通过环境变量 `ROOST_NEST_BENCH_ITERATIONS` 可指定 `cpu=true` 档的整数运算迭代次数（默认取校准 1ms 工作量的 1/10）。

## 复跑命令

均在仓库根目录执行，不需要数据库或 NATS。

### 1. 热路径与基础微基准（`scripts/perf/nest.sh`）

```sh
# 跑默认基础调度微基准（SlowDispatchWatch / TickCallbackSnapshot / ClientRequest*）
ROOST_PERF_LABEL=nest-base bash scripts/perf/nest.sh

# 跑完整热路径基准与完成泵对照
ROOST_PERF_LABEL=nest-hotpath \
ROOST_PERF_BENCH='^BenchmarkNestHotPath' \
ROOST_PERF_COUNT=3 ROOST_PERF_BENCHTIME=1s \
bash scripts/perf/nest.sh

# 仅对比单实体/4实体下完成泵快路径开销
go test ./framework/nest -run '^$' \
  -bench '^BenchmarkNestHotPath(CompletionPump)?/(cpu=false/)?workers=8/independent=true/(single|multi4)/' \
  -benchmem -count=5 -benchtime=1s
```

`scripts/perf/nest.sh` 支持的环境变量：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `ROOST_PERF_OUTPUT` | `artifacts/perf/nest` | 输出根目录 |
| `ROOST_PERF_LABEL` | `<时间戳>` | 结果文件前缀（仅允许字母、数字、下划线和连字符） |
| `ROOST_PERF_CPU` | `4` | `GOMAXPROCS` |
| `ROOST_PERF_COUNT` | `5` | 每组重复次数 |
| `ROOST_PERF_BENCHTIME` | `1s` | 每组 `benchtime` |
| `ROOST_PERF_BENCH` | `Benchmark(SlowDispatchWatch\|TickCallbackSnapshot\|ClientRequestSingle\|ClientRequestMulti\|ClientRequestStageMetrics)$` | 基准正则过滤 |
| `ROOST_PERF_PROFILE` | `0` | 设为 `1` 时对 `BenchmarkClientRequestSingle` 额外输出 CPU 与分配 profile |

### 2. 共享调度 vs 按 ID 分片（`scripts/perf/nest-dispatch.sh`）

```sh
# 主矩阵（默认 4 worker、benchtime=2s、重复 3 次）
ROOST_PERF_LABEL=dispatch-baseline ROOST_PERF_CPU=4 \
ROOST_PERF_COUNT=3 ROOST_PERF_BENCHTIME=2s bash scripts/perf/nest-dispatch.sh

# 10～500µs 短 handler 对照
ROOST_PERF_LABEL=dispatch-micro ROOST_PERF_CPU=4 \
ROOST_PERF_COUNT=3 ROOST_PERF_BENCHTIME=1s \
ROOST_PERF_BENCH='^BenchmarkDispatchCompareMicro$' bash scripts/perf/nest-dispatch.sh

# 放大空 handler 锁竞争（8 worker）
ROOST_PERF_LABEL=dispatch-8w ROOST_PERF_CPU=8 \
ROOST_PERF_BENCH='^BenchmarkDispatchCompareProducers$' bash scripts/perf/nest-dispatch.sh
```

`scripts/perf/nest-dispatch.sh` 额外支持 `ROOST_PERF_TIMEOUT`（默认 `30m`）和 `ROOST_PERF_PROFILE=1`（结束后另跑 5s noop/uniform 生成 `nest.{cpu,mutex,block}` 和 `id.{cpu,mutex,block}`，不要把开 profile 时的吞吐混入正式结果）。输出目录在 `artifacts/perf/nest/<label>/`，已存在时脚本拒绝覆盖。

查看 profile 示例：

```sh
go tool pprof -top artifacts/perf/nest/<label>/nest.test artifacts/perf/nest/<label>/nest.mutex
go tool pprof -top artifacts/perf/nest/<label>/nest.test artifacts/perf/nest/<label>/nest.cpu
```

Windows 可直接运行 Go 命令：

```powershell
go test ./framework/nest -run '^TestDispatchComparisonSingleIDContract$' -count=3
go test ./framework/nest -run '^$' -bench '^BenchmarkDispatchCompare(Producers)?$' -benchmem -benchtime=2s -count=3 -cpu=4 -timeout=20m
```

## 容量估算参考与边界

- **理论上限换算**：不计调度开销时，4 worker 处理 1ms handler 上限约 4,000 次/s，同 ID 串行上限约 1,000 次/s。若整链路输入为每秒 110,000 条 Nest 任务，4 worker 环境下每条任务的平均 worker 占用预算仅 **36.4µs**（尚未扣除进程内其他工作与锁开销）。排查整链路瓶颈时，应结合空 handler profile 与真实业务压测的 handler 耗时、GC 和前驱等待。
- **适用边界**：
  - 调度微基准均在 macOS（Apple M5）或 Windows（Ryzen 7 5800H）单机测得，跨平台结果不可直接换算，也不能代替 Linux 整服压力测试。
  - 空 handler 单次耗时可能落入同一时钟刻度被记为 0，仅参考吞吐而非细粒度延迟分位数；200ms 档样本量少，P99 接近最大值。
  - 更多队列与事务机制见 [Nest 实现手册](../internals/02-nest-entity.md)。
