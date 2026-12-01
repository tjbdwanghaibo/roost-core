# EntityTimer 到期预算验证

这里测的是 `entitytimer` 的 Driver 在加上单轮投递预算之后，一轮处理 128 个到期实例要花多少。结果是加预算后反而略快：中位耗时从 13.85µs 降到 13.01µs，内存分配从 10 次降到 2 次。这个数字只反映 Driver 自身的开销，不包括 Nest handler、持久化和真实等待。

持久定时器仍然通过 Nest Dispatch 投递。它和 heartbeat 怎么分工、预算怎么配，见[时间手册](../../../framework/guide/10-time.md)的“和 heartbeat 怎么分工”和“投递预算”两节。

## 测量时间与环境

| 项 | 值 |
| --- | --- |
| 测量时间 | 2026-11-09 |
| 机器 | macOS ARM64 / Apple M5 |
| GOMAXPROCS | 未覆盖（基准后缀 10） |
| 改前 | 基线 `f5736ea2` |
| 改后 | 与本目录数据一同提交的代码 |

## 预算改变了哪些行为

改前的 Driver 有三个问题，[改前的测试输出](red.txt)记录了失败：

- 一轮投了 300 条，而预算是最多 128 条。
- 队列满之后，同一轮仍继续尝试 5 次。
- 已取消的调用仍会预占并被投递。

改后的行为：

- 大批到期按 128 / 128 / 44 分批排空。
- 队列满后本轮停止，恢复后任务不丢。
- kick 绕不过系统冷却。
- 失效条目也占预算。
- 失败不会覆盖较新的报告。
- 队列满以外的准入失败（例如引擎停止中）同样结束本轮。改前这种情况一轮会尝试 5 次。
- 新增积压指标 `entitytimer.overdue_ms`。

改后的测试输出见 [两套链路 race](green.txt)、[补充回归](green-final.txt) 和[生成工程端到端](generated.txt)。

## 怎么测的

`BenchmarkDriverDueBatch` 每次处理 128 个到期实例。假客户端只返回准入成功，不运行 Nest handler。每轮把测试时间推进 10s，让这些实例再次到期。测量不包含真实等待，也不包含持久化。

改前和改后交替运行，各 10 轮，每轮一条命令：

```sh
go test -run '^$' -bench '^BenchmarkDriverDueBatch$' -benchmem -benchtime=100ms -count=1 ./framework/nest/entitytimer
```

改前的一侧通过 Go overlay 读取基线的 `driver.go`。为了让同一个测试时钟夹具能编译，overlay 额外加了一个 `systemNow func() time.Time` 字段。旧驱动不读这个字段，旧的生产函数体没有改动。

## 结果

128 个实例一轮：

| 指标 | 改前 | 改后 | 变化 |
| --- | --- | --- | --- |
| sec/op | 13.85µ ± 19% | 13.01µ ± 3% | -6.02% (p=0.000 n=10) |
| B/op | 7680.0 ± 0% | 175.0 ± 0% | -97.72% (p=0.000 n=10) |
| allocs/op | 10.000 ± 0% | 2.000 ± 0% | -80.00% (p=0.000 n=10) |

改后省掉了整批列表的分配，这部分节省抵消了逐条加短锁的成本。

样本见[改前](before.txt)、[改后](after.txt) 和 [benchstat](benchstat.txt)。

## 复跑

基准命令见“怎么测的”一节。改前一侧需要按上面的说明自己准备 overlay。

行为测试：

```sh
go test -race -count=1 ./framework/nest/entitytimer ./wiring/entitytimer ./gameplay/heartbeat ./wiring/heartbeat
go test -count=1 -run '^TestEntityTimerGeneratedProjectEndToEnd$' ./codegen/internal/roost
```

准入失败结束本轮和积压指标由 `TestAdmissionFailureEndsTheRoundAndOverdueIsReported` 覆盖，在 `./framework/nest/entitytimer` 里。

## 限制

- 这是单个 Driver 的微基准，测不出 Nest 端到端 TPS 或生产容量。只在 macOS 上跑过，没有 Linux 数据，也没有长稳运行。
- 默认的 128 / 10ms 只是单个 Driver 的保护性预算，不是测出来的容量。
- 大量不同 Driver 同时到期、单个实体有很多任务、handler 运行时间长，这几种情况要在业务里自己做容量验证。
