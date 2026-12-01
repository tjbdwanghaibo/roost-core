# 同实体普通事务排在异步完成之后：正确性与开销

Nest 要求同一实体上每笔事务对外可见的效果（回复、AfterCommit）按提交顺序发生。这条规则也约束排在异步完成事务（saga 原生步骤）后面的 strict、async、memory 事务。

这里放的是这条规则的测试变异结果和两组开销测量。快路径基准上看不到可测的开销。saga 端到端吞吐和之前的测量在同一噪声范围内。

规则本身和相关不变量见 [Nest Pipelined 提交](../../../framework/NEST_PIPELINED_COMMIT.md)里的“异步完成”一节。

## 测量时间与环境

2026-10-29 在基线 `13390a8c` 上测量。

| 项 | 值 |
| --- | --- |
| 机器 | macOS / Apple M5 |
| Go | 1.27.3 |
| GOMAXPROCS | 默认（10）；saga 端到端对照为 4 |
| 后台负载 | 机器有常驻后台负载，loadavg 约 2.5～6 |

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| `red.txt` | 两种变异下测试失败的原文：普通事务不上完成链、不等待；批量作业不转单目标 |
| `red-await-after-hooks.txt` | 变异“等待登记在 AfterCommit 之后”时测试失败的原文 |
| `before.txt` / `after.txt` | 修改前、修改后的基准原始输出 |
| `benchstat.txt` | 上面两份的 benchstat 对比 |
| `saga-js-scan-summary.tsv` | saga 端到端对照的结果汇总 |
| `saga-js-scan-env.txt` | saga 端到端对照的运行环境 |

## 测试覆盖了什么

在仓库根目录跑这组测试：

```sh
GOWORK=off go test -race -count=3 ./framework/nest/...
```

下面几个用例专门守这条顺序规则。把规则从代码里拿掉，它们会按下表变红。

| 变异 | 变红的用例与现象 |
| --- | --- |
| 普通事务不上完成链、不等待：`runTransaction` 里跳过 `orderBehindAsyncCompletions`，等价于修改前的代码 | `TestOrdinaryCommitsWaitForEarlierAsyncCompletion` 的 async、strict、memory 三个子用例都在“T1 票据未持久时 T2 已回复”处失败 |
| 同上 | `TestAsyncCompletionLeavesNonPipelinedHandlersUnchanged` 的 strict、async 在第三种引擎上出现 `repliedBeforeEarlierAsync:true` |
| 批量作业不转单目标 | `TestTryBatchTargetBehindAsyncCompletionIsConverted` 的 X 目标在 T1 完成前跑了 AfterCommit |
| 等待登记在 AfterCommit 之后 | `TestOrdinaryCommitsWaitForEarlierAsyncCompletion` 的 async、strict 子用例：回复仍被挡住，但 AfterCommit 先于 T1 执行 |

失败原文分别在 `red.txt` 和 `red-await-after-hooks.txt`。修改后这些用例全部通过。

## 快路径开销

### 测什么

`BenchmarkNestHotPathCompletionPump` 的引擎带完成泵，点名的是另一个 handler。被测的 memory handler 每次提交都要检查“声明的实体有没有在途异步完成”。检查结果都是 0，走的是快路径。

`BenchmarkNestHotPath` 的引擎没有完成泵，用作对照。

`BenchmarkNestHotPathCompletionPump` 只用已有的公开选项，所以修改前的二进制也包含它。

### 怎么复跑

修改前、修改后各编译一次：

```sh
GOWORK=off go test -c -o <bin> ./framework/nest/
```

每个二进制各跑一遍下面两条，`-count 6`，再用 benchstat 对比：

```sh
<bin> -test.run '^$' -test.bench 'BenchmarkNestHotPathCompletionPump/' -test.count 6 -test.benchmem
<bin> -test.run '^$' -test.bench 'BenchmarkNestHotPath$/cpu=false/workers=(1|8)/independent=true/(single|multi4)/' -test.count 6 -test.benchmem
benchstat before.txt after.txt
```

### 结果

完整对比在 `benchstat.txt`。

- allocs/op 和 B/op 全部不变。
- sec/op 共 16 项，变化在 −6.3%～+1.7% 之间，正负都有。geomean −0.36%。

这个幅度在噪声范围内。结论是这道检查在快路径上没有可测的开销，这组数据也不足以说明变快了。

## saga 端到端对照

### 怎么复跑

```sh
ROOST_PERF_LABEL=<唯一名> \
ROOST_SCAN_PLAN="native-forward:128 native-forward:128@strict4 native-forward:128" \
  scripts/perf/saga-js-scan.sh
```

脚本会起私有的三节点 NATS 和私有 mongod，GOMAXPROCS=4，每档跑 30s。`ROOST_PERF_LABEL` 是必填项，用作结果目录名。脚本的结果目录不随仓库发布，这里只放了汇总 `saga-js-scan-summary.tsv` 和环境 `saga-js-scan-env.txt`。

### 结果

| 档位 | 吞吐 |
| --- | --- |
| pipelined + 异步完成（第一档） | 1011.4 saga/s |
| strict4 | 250.2 saga/s |
| pipelined + 异步完成（第三档） | 996.3 saga/s |

pipelined + 异步完成约为 strict4 的 4.0×。正确性门槛全部为 0：非期望终态、余额不符、发布未知。

之前用同一计划测过：pipelined 1022–1053、strict4 254–262、3.9–4.1×。这次开跑时 loadavg 为 5.6，差别在噪声范围内。

## 限制

- saga 端到端对照测不到这条规则的慢路径。压测参与方的实体上只有原生步骤，没有普通事务，所以“普通事务等待在途异步完成”这条路径在这组负载里不会出现。
- 快路径基准只覆盖“同实体没有在途异步完成”的情况。普通事务真的排在异步完成后面时要多等多久，这里没有测。
- 测量机器有常驻后台负载，loadavg 在 2.5～6 之间。单项 sec/op 几个百分点的差别不要当作结论。
