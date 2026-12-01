# DataEngine 递归持久化准备成本

这份报告测的是 DAO 更新从 setter 到生成持久补丁这一段的成本，以及它对真实 WAL / Mongo 链路的影响。递归持久化按被修改的路径生成补丁，稀疏和嵌套修改的 BSON 载荷和准备耗时大幅下降，密集修改小幅下降，真实 Mongo 积压追平速度提升 4.73–31.20 倍。普通标量多 DAO 业务没有载荷收益：最初的递归实现让准备耗时增加 30.72%，加入完整字段轻量标记后比 v1.39.0 降低 12.59%；正式 Nest / WAL / Mongo 链路上没有观察到稳定的端到端 TPS 提升。

所有数据都在一台 Apple M5 本机上测得，Mongo 是本机单成员副本集。结果适合比较新旧实现的相对差异，不适合外推绝对容量。

## 测量时间与版本

数据于 2026-11-02 测得。基线为 v1.38.0 `c8e65071`，递归持久化实现为 v1.39.0 `19535956`。后几节的“当前”侧是在 v1.39.0 之后加入完整字段轻量标记和 `store` 短键的源码。

## 集合与嵌套修改的准备成本

环境：Apple M5 / darwin arm64 / Go 1.27.3 / 默认 GOMAXPROCS=10。测量前停掉独立 Mongo，测试期间不并行执行构建、索引或其他压测。电源和宿主后台负载没有额外控制，绝对容量不可外推。

同一份 benchmark 源码生成两个独立的消费工程，各自引用对应版本的 core 和 golden 生成物。前后交替 10 轮，每例每轮 200ms。

测量覆盖这些步骤：

- setter
- 事务和撤销记账
- PrepareMutation 的 BSON 冻结
- ValidateCommitRecord 准入校验
- Sync 确认清理

不包含真实 WAL I/O、fsync、Mongo、网络和 Nest 排队。

| 集合规模 / 修改 | 准备耗时：之前 → 之后 | BSON Set 载荷：之前 → 之后 |
| --- | --- | --- |
| 100 / map key + list index | 5.917 → 4.253 µs | 1222 → 38 B |
| 100 / 两处嵌套叶子 | 40.153 → 6.381 µs | 7689 → 51 B |
| 100 / map 与 list 全改 | 111.19 → 98.16 µs | 2.538 → 1.964 KiB |
| 1000 / map key + list index | 33.132 → 4.774 µs | 12922 → 38 B |
| 1000 / 两处嵌套叶子 | 385.555 → 6.598 µs | 76089 → 51 B |
| 1000 / map 与 list 全改 | 1.617 → 1.463 ms | 27.15 → 21.30 KiB |

表中耗时是 benchstat 中位数。BSON 只计 `Patch.SetBSON`，不含 Mutation 元数据、Unset、WAL 信封和网络头。

密集修改的载荷也变小了。原因是 map key 补丁回退为整体字段，少了重复的路径前缀，BSON 编码算法本身没有变。

分配方面，1000 元素稀疏场景的分配字节从 73.093 KiB 降到 7.709 KiB，嵌套场景从 699.10 KiB 降到 12.92 KiB。代价是稀疏场景的分配次数从 80 增加到 101：路径树有自己的元数据分配，当前实现选择用它换取更少的完整对象编码和总分配字节。密集场景仍要遍历所有被修改的元素，耗时不是常数。

原始样本：[before](benchmarks/persist-paths/before.txt)、[after](benchmarks/persist-paths/after.txt)、[benchstat](benchmarks/persist-paths/benchstat.txt)。基准源码是 `codegen/internal/dao/testdata/runtime/persist_paths_bench_test.go`，两侧用同一份。

## 复跑准备成本微基准

运行 [prepare.sh](benchmarks/persist-paths/prepare.sh)，传入三个参数：源码目录、一个全新的临时工程目录、当前的 benchmark 文件。旧版源码用 `git archive c8e65071` 导出。不要在带未提交修改的工作树里切换版本。

```sh
bash docs/performance/benchmarks/persist-paths/prepare.sh "$PWD" /tmp/persist-after "$PWD/codegen/internal/dao/testdata/runtime/persist_paths_bench_test.go"
/tmp/persist-after/bench -test.run '^$' -test.bench '^BenchmarkPersistPaths$' -test.benchtime=200ms -test.count=1
# 对基线导出的源码重复构建，然后交替运行两侧各 10 次，分别保存输出。
benchstat before.txt after.txt
```

这组基线只回答普通 DAO 更新的准备成本和载荷。真实 Mongo 写入和 WAL 重开的行为见[实现说明](../framework/DATAENGINE-INCREMENTAL-PERSISTENCE.md)，它不是存储容量测试。

## 真实 Mongo 积压追平

`TestPersistPathsPressure` 使用 128 个 DAO，每个集合 1000 元素，每档 10000 次事务。流程如下：

1. 经 Nest 隔离事务生成最终 Mutation，校验后 async 写入文件 WAL。
2. 统一 Sync。
3. 用 8 个投影 worker 排空 WAL。
4. 核对全部文档内容、版本、投影失败数和 WAL 剩余。

它测的是积压追平，不包含 Nest 消息队列。prepare / append 延迟包含单写者等待，不能和上面的 CPU 微基准直接比较。

```sh
# 使用上节 prepare.sh 构建的当前消费测试二进制。
ROOST_PERSIST_PRESSURE=1 ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>' \
  /tmp/persist-after/bench -test.run '^TestPersistPathsPressure$' -test.v -test.timeout=8m
```

旧版对照要把当前的 `persist_pressure_test.go` 和 `persist_paths_test.go` 一起复制到临时消费工程，并去掉 daoruntime build tag。后者提供共同的捕获和校验函数。只运行压力用例，不要运行要求新行为的回归用例。两侧始终使用各自版本的生成 DAO 和 core。

### 结果

独立 MongoDB 8.0 单成员副本集和 WAL 都在本机 SSD 上，默认 GOMAXPROCS（10），不开 race 或 profile。每侧每轮 3 档，两侧两轮共 12 档、12 万条更新。每档逐一核对 128 份文档的完整内容和最终版本，全部零投影失败，WAL 剩余 0。

| 形状 | v1.38.0 追平速度，两轮（条/s） | v1.39.0 追平速度，两轮（条/s） | 准备＋追加总时间，旧 → 新（秒） |
| --- | --- | --- | --- |
| 稀疏 map key + list index | 7957 / 8078 | 40828 / 40665 | 14.76 / 14.73 → 12.67 / 12.60 |
| 两处嵌套叶子 | 1308 / 1287 | 41160 / 39824 | 27.88 / 28.45 → 12.68 / 12.86 |
| map 与 list 全改 | 953 / 987 | 4586 / 4582 | 32.32 / 34.49 → 33.35 / 33.93 |

按两轮平均，追平速度为稀疏 8017 → 40747 条/s（5.08 倍）、嵌套 1298 → 40492 条/s（31.20 倍）、密集 970 → 4584 条/s（4.73 倍）。提升来自更小的更新载荷，以及密集 map 更新改为完整字段赋值。密集修改的准备＋WAL 追加时间没有稳定改善。

准备阶段由单个调用方逐条等待 WAL 写入，包含默认 500µs 的批等待和宿主调度，所以它不是 setter 的纯 CPU 耗时。Mongo 服务端仍要处理实际文档，磁盘收益不能按网络字节的比例推算。

原始数值见 [pressure.json](benchmarks/persist-paths/pressure.json)，环境与源码摘要见 [pressure-environment.txt](benchmarks/persist-paths/pressure-environment.txt)。

## 正式 Nest 多实体链路：v1.38.0 与 v1.39.0

正式 Nest 多实体链路用 `scripts/test-dataengine-generated.sh` 测。配置：

- 1000 个 Entity，32 个调用方
- 每事务 2 个 Entity × 2 个 DAO
- short worker 8，等待容量 4096
- I/O worker 128，等待容量 256
- async / strict / pipelined 分档

它不覆盖客户端网络和 Saga。

```sh
# 每档独立库/WAL，输出文件须选尚未存在的位置；不固定 GOMAXPROCS。
ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>' \
ROOST_DATAENGINE_PERF=1 ROOST_PERF_SHAPE=pair ROOST_PERF_ENTITIES=1000 \
ROOST_PERF_WRITERS=32 ROOST_PERF_REQUESTS=100000 ROOST_PERF_RATE=1000 \
ROOST_PERF_POLICY=async ROOST_PERF_OUTPUT=/tmp/persist-nest-async.json \
  bash scripts/test-dataengine-generated.sh
# 将 policy/output 分别改为 strict、pipelined 再运行。
```

### 测试夹具的初始版本期望

这个压测原来按初始版本 1 检查最终内存版本，漏算了创建本身的那次持久提交。async / 1000 Entity / 10 万请求的一次运行因此在最终检查失败；最小复核在 v1.38.0 和当时的新版源码上都得到 `coins=11000 transfers=1000 version=1002; want ... version=1001`。修正只把 wallet、inventory、Mongo 三处期望统一为已有的 `seededVersion=2`，业务执行和校验强度都没变。

失败那次没有生成完整结果，不计入下面的样本。最小复核输出：[旧版](benchmarks/persist-paths/nest-baseline-red.txt)、[当前](benchmarks/persist-paths/nest-current-red.txt)。输出末尾的 PASS 来自脚本清理阶段，压力用例和脚本整体都以失败退出。

### 三种持久策略的对照

基线 v1.38.0 `c8e65071`，新版 v1.39.0 `19535956`。两边使用同一份已修正初始版本期望的 pressure_test.go（哈希一致），旧版的运行时和生成器不变。

每种策略按旧 → 新顺序各跑一组，每组 10 万请求，输入 1000 请求/s，持续约 100 秒。合计 6 组、60 万请求、240 万次 DAO 更新。初始化和最终核对不计入 TPS，每组总耗时约 140 秒。

环境：Apple M5，Go 1.27.3，默认 GOMAXPROCS（10），启动时为 AC 供电；独立 MongoDB 8.0.32 单成员副本集和文件 WAL。期间没有并行运行其他压测、构建或索引。没有采集连续的全机资源数据，宿主机后台负载的影响无法确定。

| 策略 | TPS 旧 → 新 | 请求 P99 旧 → 新 | 记录至 Mongo P99 旧 → 新 | 每请求总分配字节变化 |
| --- | ---: | ---: | ---: | ---: |
| async | 1000.00 → 999.95 | 12.67 → 15.42 ms | 59.94 → 60.54 ms | +7.9% |
| strict | 999.91 → 999.93 | 26.33 → 26.90 ms | 66.44 → 63.15 ms | +7.9% |
| pipelined | 999.89 → 999.82 | 16.53 → 16.52 ms | 64.68 → 64.52 ms | +5.6% |

六组最终的内存和 Mongo 中，每份 DAO 的数值、修改次数和版本全部匹配。每组含 2000 笔初始化，Committed 和 Projected 均为 102000，WALUnacked、AdmissionRejected、ProjectionFailures、FatalProjectionConflicts 全为 0。独立 Mongo 清理后只剩 admin / config / local，并正常关闭。

输入固定为 1000/s，TPS 持平只说明两边都接得住，吞吐上限是否相同没有测。普通标量多 DAO 业务没有集合载荷可以缩减，总体延迟没有改善。strict 和 pipelined 两边接近；async 新版的请求 P99 增加约 21.7%。每档只有一组配对样本，这个尾延迟差异不足以当作稳定的回归率，也无法归因到某个函数。

新版 async 还出现 5 次 handler 持锁超过 100ms 的警告，发生器最大迟到 112.85ms，旧版为 22.68ms。[原始警告](benchmarks/persist-paths/nest-compare-warnings.txt)全部保留。它们只反映这次运行的长尾，原因没有确认。警告条数不等于超过 50ms 的请求数，最大迟到也不是所有请求的最大延迟。其他各档的发生器迟到、采样积压峰值和排空时间在 JSON 里。

每请求分配包括框架和异步投影过程，不等于 setter 自身的分配。

原始结果：旧版 [async](benchmarks/persist-paths/nest-before-async.json) / [strict](benchmarks/persist-paths/nest-before-strict.json) / [pipelined](benchmarks/persist-paths/nest-before-pipelined.json)，新版 [async](benchmarks/persist-paths/nest-async.json) / [strict](benchmarks/persist-paths/nest-strict.json) / [pipelined](benchmarks/persist-paths/nest-pipelined.json)。另有[环境与夹具哈希](benchmarks/persist-paths/nest-compare-environment.txt)和[运行顺序](benchmarks/persist-paths/nest-compare-runs.txt)。

## 小字段的准备成本：v1.38.0 与 v1.39.0

为了排除 WAL 和 Mongo 的等待，单独测 `BenchmarkPersistScalarDAOs`：四份生成 DAO，每份修改 Level、Exp 两个标量。流程经过隔离事务、BSON 冻结和准入校验，以内存提交器结束，并清理 Sync 变化。

两侧使用同一份 benchmark，每侧 10 轮，每轮 300ms。先把两侧都编译好再交替执行，期间 Mongo 已关闭。

| 指标（每事务） | v1.38.0 | v1.39.0 | 变化 |
| --- | ---: | ---: | ---: |
| 准备耗时 | 7.049 µs | 9.213 µs | +30.72%（+2.164 µs） |
| 分配字节 | 11.61 KiB | 14.68 KiB | +26.44% |
| 分配次数 | 221 | 261 | +18.10% |
| BSON Set 载荷 | 116 B | 116 B | 不变 |

v1.39.0 的小字段准备路径有额外成本。这部分成本包含新的持久路径跟踪和 Patch 准入校验两项，没有拆分各自的占比。微基准的 +30.7% 只是准备阶段的变化，完整业务请求的变化要看上一节的端到端数据。

原始样本：[before](benchmarks/persist-paths/scalar-before.txt)、[after](benchmarks/persist-paths/scalar-after.txt)、[benchstat](benchmarks/persist-paths/scalar-benchstat.txt)。复跑时用前面的 prepare.sh 和当前 benchmark 文件构建两侧，把过滤器改为 `-test.bench '^BenchmarkPersistScalarDAOs$' -test.benchtime=300ms`，交替各运行十次。

## 完整字段轻量标记与短键

v1.39.0 之后，完整字段改用位掩码做轻量标记，避免路径树分配；递归路径仍然保留，准入冲突检查也还在。这一节把它和 v1.39.0 对比。

对照基线是干净导出的 v1.39.0 `19535956`，当前侧使用新的生成物和 core。同机 Go 1.27.3，默认 GOMAXPROCS=10。构建、race 和 Mongo 验证完成后关闭隔离 Mongo，再交替运行两侧各十轮，每例 200ms，期间没有构建或索引。宿主后台负载没有控制，测量前的验证阶段观察到 Spotlight 活动，绝对耗时不外推。

| 每事务指标 | v1.39.0 | 轻量标记 | 变化 |
| --- | ---: | ---: | ---: |
| 四 DAO / 每 DAO 两个标量：准备耗时 | 9.117 µs | 7.969 µs | -12.59% |
| 同上：分配字节 | 14.68 KiB | 11.74 KiB | -20.05% |
| 同上：分配次数 | 261 | 221 | -15.33% |
| 同上：BSON Set 载荷 | 116 B | 116 B | 不变 |
| 1000 元素稀疏修改 | 4.651 µs | 4.369 µs | 无显著差异（p=0.105） |
| 1000 元素嵌套修改 | 6.187 µs | 6.185 µs | 无显著差异（p=0.565） |
| 1000 元素密集修改 | 1.369 ms | 1.371 ms | 无显著差异（p=0.579） |

集合载荷保持 38B / 51B / 21811B。三种集合场景的分配字节分别增加约 0.20% / 0.12% / 0.20%。不同批次测得的绝对耗时不直接比较，所以这里不判断耗时是否完全回到 v1.38.0。

### 短键编码

`BenchmarkStorageKeyEncoding` 单独测短键。它使用字段和值完全相同的两个生成 DAO，只有 BSON 键不同。每个 DAO 有一个标量、三个 map 元素、两个 list 元素，每个嵌套对象含两个 int32。各十轮，每例 300ms，只测完整 BSON 编码。

| 指标 | 可读键 | 数字短键 |
| --- | ---: | ---: |
| BSON 完整文档 | 267 B | 172 B（-35.58%） |
| 编码耗时中位数 | 1.125 µs | 1.129 µs |
| 分配字节 | 945 B | 833 B |
| 分配次数 | 17 | 17 |

短键降低了载荷和输出缓冲分配，编码耗时没有收益。载荷缩减的比例取决于字段名在文档里的占比，这组数据是 35.6%，别的数据会不同。压缩后的 Mongo 磁盘占用和真实网络带宽没有测。PB 同步本来就用字段号，不会因为 BSON 短键再变小。

这组短键样本采集时，存储键还用 `bson` tag 声明。现在声明统一为必填的 `store` tag，迁移时保留了所有物理键和持久编码，没有重新编号。这组旧样本不包含 `store` 校验和告警，改用 `store` tag 之后的结果见下一节。

### 原始记录与复跑

原始记录：[前](benchmarks/persist-paths/lightweight-before.txt)、[后](benchmarks/persist-paths/lightweight-after.txt)、[benchstat](benchmarks/persist-paths/lightweight-benchstat.txt)、[短键](benchmarks/persist-paths/storage-keys.txt)、[短键统计](benchmarks/persist-paths/storage-keys-benchstat.txt)、[环境/源码摘要](benchmarks/persist-paths/lightweight-environment.txt)。

用 prepare.sh 分别构建干净的 v1.39.0 和当前源码两个目录，两侧都用当前的 persist_paths_bench_test.go，然后交替运行：

```sh
# 两个独立二进制交替各十轮；禁止在测量期间构建/运行 race。
/path/to/bench -test.run '^$' -test.bench 'BenchmarkPersistScalarDAOs|BenchmarkPersistPaths/n1000/' -test.benchtime=200ms -test.count=1
# 仅当前侧包含短键夹具。
/path/to/current/bench -test.run '^$' -test.bench '^BenchmarkStorageKeyEncoding$' -test.benchtime=300ms -test.count=10
```

## 改用 store tag 之后的复测

改为必填 `store` tag 之后，重新构建 v1.39.0 `19535956` 和当前源码的两个独立消费工程，使用同一份 `persist_paths_bench_test.go`。

环境：Apple M5 / macOS arm64 / Go 1.27.3 / AC 供电，GOMAXPROCS 不设定（运行输出为 10）。两侧各十轮，每例 300ms。奇数轮旧 → 新，偶数轮新 → 旧，每轮另测当前生成物的长键和短键。隔离 Mongo 已关闭，没有并行执行构建、race 或索引。宿主后台活动没有控制。

| 每事务场景 | v1.39.0 | 当前 store / 轻量标记 | 结论 |
| --- | ---: | ---: | --- |
| 四 DAO，各两个标量 | 9.133 µs | 7.964 µs | 耗时 -12.79% |
| 同上分配字节 | 14.68 KiB | 11.74 KiB | -20.05% |
| 同上分配次数 | 261 | 221 | -15.33% |
| 1000 元素稀疏修改 | 4.416 µs | 4.559 µs | 无显著差异，p=0.271 |
| 1000 元素嵌套修改 | 6.169 µs | 6.225 µs | 无显著差异，p=0.271 |
| 1000 元素密集修改 | 1.360 ms | 1.358 ms | 无显著差异，p=0.971 |

稀疏和嵌套场景的分配字节分别增加 0.20% / 0.12%，密集场景的分配没有显著差异，集合场景的分配次数也没有显著变化。各场景物理键不变，BSON 载荷仍是标量 116B、稀疏 38B、嵌套 51B、密集 21811B。标量的收益来自完整字段轻量标记。`store` 缺失校验和变化告警在生成阶段执行，运行期每次写入不做这项检查。

当前生成物长键与数字短键的完整编码对照：

| 指标 | 长键 | 短键 |
| --- | ---: | ---: |
| 完整 BSON | 267 B | 172 B（-35.58%） |
| 编码耗时中位数 | 1.135 µs | 1.115 µs |
| 分配字节 | 945 B | 833 B（-11.85%） |
| 分配次数 | 17 | 17 |

两者编码时间接近，约 0.02µs 的样本差异不算显著的性能提升。短键的收益主要是减少载荷和输出缓冲分配。这项测的是完整编码，增量 Patch、Mongo 网络带宽和磁盘占用都没有测。

这组复测只覆盖正式 setter → 隔离事务 → BSON 冻结 → 准入检查（内存提交器），没有 WAL / Mongo I/O，也没有重测 Nest 端到端 TPS / P99。

原始结果：[旧版](benchmarks/persist-paths/store-recheck-before.txt)、[当前](benchmarks/persist-paths/store-recheck-after.txt)、[对照统计](benchmarks/persist-paths/store-recheck-benchstat.txt)、[短键](benchmarks/persist-paths/store-recheck-keys.txt)、[短键统计](benchmarks/persist-paths/store-recheck-keys-benchstat.txt)、[环境与源码摘要](benchmarks/persist-paths/store-recheck-environment.json)。

复跑沿用前面的 prepare.sh 和相同的过滤器，benchtime 改为 300ms，按上面的顺序交替十轮。基线导出 v1.39.0，当前侧用你的工作树。不同批次的样本不要混在一起计算。

## 轻量标记与短键的端到端 TPS

这一节在正式 Nest / WAL / Mongo 链路上测轻量标记和短键的效果。测量时间为 2026-11-02 约 13:51–14:36。

对照三组：

| 组 | 源码 |
| --- | --- |
| before | v1.39.0 `19535956` |
| after | 当前源码，保持原来的长键 |
| short | 当前源码，只把 Wallet / Inventory 的业务存储键改为数字短键 |

三组使用同一个正式 pressure 测量器。短键组只调整定义 tag 和 Mongo 校验结构里的 BSON tag，handler、值类型、更新字段、事务和校验门限都不变。短键映射和生成步骤固定在[复跑脚本](../../scripts/perf/compare-dataengine-keys.py)里。

### 环境与负载

环境：Apple M5 / macOS arm64 / Go 1.27.3，GOMAXPROCS 不设定（实际 10），AC 供电；独立 MongoDB 8.0.32 单成员副本集和本机文件 WAL。构建和压测顺序执行，没有并跑 race、profile 或索引。没有采集连续的宿主资源指标，后台活动对波动的影响无法确定。

负载：

- 固定 1000 Entity、32 个调用方，每请求 2 Entity × 2 DAO。
- 业务 worker 8 / queue 4096，I/O worker 128 / queue 256。
- 每份 DAO 修改两个 int64 标量，没有额外的大 payload。
- 输入 1000 / 3000 / 6000 请求/s，每档计划 15 秒。

高压时调用方等回复后再继续，实际完成时间会拉长，发生器迟到单独计量。每档的初始化和最终核对不计入 TPS。每档结束都会 Flush，落库 TPS 包含排空时间，统计的是持久投影吞吐，WAL 暂存不算。

共 39 组：27 组阶梯、3 组反序的 pipelined 高压复测、9 组 30 秒固定负载。合计 216 万次业务事务、864 万次 DAO 更新，另有每组 2000 笔初始化事务。每组都逐份核对内存和 Mongo 的值、修改次数和版本；Committed = Projected = requests + 2000，最终 WALUnacked、AdmissionRejected、ProjectionFailures、FatalProjectionConflicts 均为 0。测试数据库全部清理，专用 Mongo 正常关闭。

### 30 秒固定负载

执行顺序为短键 → 当前长键 → 旧版。每项数值按“旧版 / 当前长键 / 当前短键”排列。

| 策略 / 输入 | 完成 TPS | 请求 P99（ms） | 记录至 Mongo P99（ms） | 发生器迟到 P99（ms） |
| --- | --- | --- | --- | --- |
| async / 2000 | 1999.49 / 1999.60 / 1999.86 | 22.49 / 20.44 / 22.99 | 52.78 / 51.47 / 60.17 | 30.15 / 10.98 / 20.95 |
| strict / 1000 | 999.82 / 999.70 / 999.34 | 31.44 / 48.03 / 32.05 | 66.09 / 87.93 / 69.42 | 48.41 / **1097.03** / 35.82 |
| pipelined / 3000 | 2999.06 / 2998.73 / 2999.33 | 15.49 / 15.67 / 15.42 | 68.43 / 67.03 / 66.64 | 5.80 / 5.46 / 5.49 |

各档排空耗时 17.13–48.27ms，计入排空后的 TPS 分别约为 1998 / 999 / 2997。

30 秒样本支持 async 2000 和 pipelined 3000 的短时承载判断。strict 1000 的当前长键出现约 1.10 秒的发生器 P99 迟到，平均 TPS 跟上了，但不能据此说它稳定。请求 P99 不含发生器等待，从计划时刻到回复的完整 P99 在原始 JSON 里。

每请求总分配（含异步投影），旧版 → 当前长键 → 短键：

| 策略 | 每请求总分配（B） |
| --- | --- |
| async | 94082 → 90237 → 82684 |
| strict | 127937 → 115717 → 119177 |
| pipelined | 160650 → 146132 → 141798 |

它和前面微基准的统计范围不同，差值不能全部归因于 setter 或键长度。首轮 async 1000 档里，当前长键的分配反而高于旧版，原始样本保留了这一点。

### 饱和吞吐

| 策略 / 输入 | 旧版完成 TPS | 当前长键完成 TPS | 当前短键完成 TPS |
| --- | ---: | ---: | ---: |
| async / 3000 | 2347.00 | 2405.24 | 2433.02 |
| async / 6000 | 2522.67 | 2543.46 | 2580.64 |
| strict / 3000 | 1157.73 | 1200.91 | 1215.38 |
| strict / 6000 | 1173.34 | 1174.79 | 1141.32 |
| pipelined / 6000 首轮 | 4274.71 | 4555.60 | 3822.48 |
| pipelined / 6000 反序复测 | 5060.71 | 5064.12 | 4914.97 |

表中部分值经过四舍五入，精确值在 JSON 里。

在这套 32 调用方的配置下，观察到的饱和完成区间约为 async 2350–2580、strict 1140–1220、pipelined 3820–5060 TPS。高压输入没有被及时消化，所以它不支持持续输入 6000 TPS。调用方并发上限、持久策略、WAL / Mongo 和本机环境都会限制这个结果，它不是框架的绝对上限。

### 延迟长尾与轮次波动

- 当前长键 strict 的 30 秒样本，发生器 P99 迟到约 1.10s，请求 P99 48.03ms。同一秒内出现多条约 132–134ms 的持锁警告，根因没有确认。首轮 strict 1000 的 P99 也是旧版 17.65ms、当前长键 40.70ms、短键 31.99ms，这些样本都保留了。
- pipelined 首轮的短键 3822.5 TPS，比当前长键低约 16.1%。反序复测时短键升到 4915.0，长键 5064.1，旧版也升到 5060.7。轮次之间波动明显，单看一轮无法判断是提升还是回归。
- 39 组共有 43 条 WARN 日志。测试通过只说明最终契约校验通过，这些延迟长尾没有修复，门限也没有改。

### 结论

这组数据没有证明稳定的端到端 TPS 提升。标量准备微基准的改善和短键的载荷缩减都成立，但在真实链路上收益更小，而且受持久等待和环境波动影响。短键建议按存储体积的需要采用，不要期望 Mongo 带宽和磁盘同比下降，也不要期望小事务 TPS 明显增长。strict 的长尾还需要单独定位。

### 原始记录与复跑

- [39 组完整结果](benchmarks/persist-paths/store-tps-results.json)：请求和落库 TPS、P95 / P99、排空、积压采样、发生器迟到、分配、最终统计。
- [环境和三侧生成源码摘要](benchmarks/persist-paths/store-tps-environment.json)、[完整 WARN 摘录](benchmarks/persist-paths/store-tps-warnings.txt)。
- 本机的大日志和二进制没有随仓库发布，复跑不依赖它们。

```sh
# baseline 使用干净导出的 v1.39.0；out 必须不存在，脚本拒绝覆盖样本。
export ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>'
python3 scripts/perf/compare-dataengine-keys.py --baseline /path/to/v1.39.0 \
  --out /tmp/store-tps-ladder --seconds 15
python3 scripts/perf/compare-dataengine-keys.py --baseline /path/to/v1.39.0 \
  --out /tmp/store-tps-pipeline-repeat --seconds 15 --rates 6000 --policies pipelined --reverse-order
# 三个固定档分别运行：async/2000、strict/1000、pipelined/3000。
python3 scripts/perf/compare-dataengine-keys.py --baseline /path/to/v1.39.0 \
  --out /tmp/store-tps-async --seconds 30 --rates 2000 --policies async --reverse-order
```

## 限制

- 所有数据来自一台 Apple M5（macOS / darwin arm64）和本机单成员 MongoDB 副本集。没有 Linux、多节点或远端 Mongo、跨机、客户端网络和 Saga 的数据，也不能代替生产长稳测试。
- 端到端每档最长约 100 秒，固定负载档 30 秒。它们不是吞吐上限，也不是长稳验证。
- 微基准不含 WAL I/O、fsync、Mongo 和网络，不能用来推导 Mongo TPS、磁盘写入量或生产 P99。
- “记录至 Mongo”的延迟不等于客户端收到 Sync 的延迟。
- 宿主后台负载和电源没有严格控制，绝对耗时不外推，只看同批次的相对差异。
- 递归路径让稀疏集合修改多了少量分配次数（1000 元素稀疏场景从 80 次到 101 次）。密集修改仍要遍历被修改元素，耗时随修改量增长。
- 普通标量多 DAO 业务没有载荷缩减。端到端尾延迟在不同轮次间波动明显，strict 长键样本有约 1.10s 的发生器 P99 迟到，根因未确认。
- 短键只减少 BSON 载荷，比例取决于字段名占比。压缩后的磁盘占用和网络带宽没有测；PB 同步已经用字段号，不受影响。
- 轻量标记版本只在“轻量标记与短键的端到端 TPS”一节测过端到端；v1.38.0 / v1.39.0 的 Nest P99 不代表轻量标记版本的结果。
