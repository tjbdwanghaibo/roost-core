# Nest 消息热路径优化

Nest 在执行 handler 之前，每条消息都要走一遍固定步骤：确认涉及哪些实体、排好先后、准备实体、取得执行权限、安装事务与观测上下文。handler 什么都不做，这些步骤也有成本。这篇文档记录为降低这部分开销做过的六项局部优化、改这段代码时必须守住的约束、怎么测量，以及两项没有做的优化。要改 `framework/nest` 的调度和执行代码，或想知道单条消息的框架开销从哪里来，读这篇。

三个执行池（短业务池、长业务池、I/O 池）和 Await 的职责见 [Nest 三池与 Await](NEST-AWAIT.md)。

## 跑热路径基准

```sh
GOWORK=off go test ./framework/nest -run '^$' -bench '^BenchmarkNestHotPath$' -benchmem -count=5
```

`BenchmarkNestHotPath` 走正式的 Client → 队列 → Guard → Handler 链路，实体来自内存里的 Mock Getter。子基准名的各段含义：

| 段 | 取值 | 含义 |
| --- | --- | --- |
| `cpu` | `false` / `true` | `false` 是空 handler；`true` 时 handler 做约 100μs 的 CPU 计算（启动时校准，不是 sleep） |
| `workers` | `1` / `8` | 短业务池的 worker 数 |
| `independent` | `false` / `true` | `false` 时所有在途消息打同一批 ID（热点）；`true` 时每条消息用独立实体 |
| 形状 | `single`、`multi2`、`multi4`、`groups1`、`groups8`、`groups32` | 单目标、2 或 4 个目标、1/8/32 组（每组 4 个实体） |
| `async` | `false` / `true` | `false` 用同步 Request；`true` 用异步 Dispatch |

异步模式的在途窗口固定为 64 条，计时包含最终排空。环境变量 `ROOST_NEST_BENCH_ITERATIONS` 可以直接指定 CPU 计算的迭代次数。

`BenchmarkNestHotPathCompletionPump` 是同一条链路加上完成泵。和 `BenchmarkNestHotPath` 对照，就是普通 handler 提交时“同实体有没有在途异步完成”这道检查的开销。

只跑调度微基准的一组固定项，可以用脚本：

```sh
scripts/perf/nest.sh
```

| 环境变量 | 默认值 | 作用 |
| --- | --- | --- |
| `ROOST_PERF_BENCH` | `Benchmark(SlowDispatchWatch\|TickCallbackSnapshot\|ClientRequestSingle\|ClientRequestMulti\|ClientRequestStageMetrics)$` | 要跑的基准 |
| `ROOST_PERF_COUNT` | `5` | 每项重复次数 |
| `ROOST_PERF_BENCHTIME` | `1s` | `-benchtime` |
| `ROOST_PERF_CPU` | `4` | `GOMAXPROCS` |
| `ROOST_PERF_LABEL` | 当前时间 | 输出文件名，只能含字母、数字、下划线和连字符 |
| `ROOST_PERF_OUTPUT` | 仓库内的默认目录 | 输出目录 |
| `ROOST_PERF_PROFILE` | `0` | 设为 `1` 时额外对 `BenchmarkClientRequestSingle` 采 CPU 和分配 profile |

脚本结束时打印结果文件的路径，并在旁边写一份记录 Go 版本、提交和参数的环境文件。

## 单条消息经过的代码

| 阶段 | 位置 | 做的事 |
| --- | --- | --- |
| 客户端入口 | [client.go](../../framework/nest/client.go) | 把调用方传入的 ID 标准化为完整 ID，结果用独立存储，和调用方切片隔离 |
| 调度队列 | [dispatch_queue.go](../../framework/nest/dispatch_queue.go) | `dispatchIDs` 展开多目标、排序、去重，按 ID 登记先后依赖 |
| I/O 准备 | [io_load.go](../../framework/nest/io_load.go) | 再次取调度目标并按路径标准化，加载冷实体 |
| 业务执行 | [nest_dispatch.go](../../framework/nest/nest_dispatch.go) | `dispatchMany` 标准化目标、取实体、Touch、取锁，安装上下文后调用 handler |
| 锁组校验 | [group_lock.go](../../framework/nest/group_lock.go) | 取锁前采集锁组快照，取锁后核对没有变化 |
| 当前消息登记 | [group_transition.go](../../framework/nest/group_transition.go) | `pushCurrentNestDispatchMsg` 按 goroutine 记录正在派发的消息 |
| handler 内 Cast | [cast.go](../../framework/nest/cast.go) | `CastMulti` 检查待访问目标是否在当前消息的声明内 |
| 指标 | [metrics.go](../../infra/observe/metrics/metrics.go) | `metricKey` 按名称和标签生成字符串 key |

优化只动这两个包：`framework/nest`（消息、目标解析、调度、业务执行和上下文）和 `infra/observe/metrics`（公共指标实现）。Nest 依赖公共观测包，观测包不能反向依赖 Nest。业务 API、网络协议、WAL 与持久格式、代码生成接口都没有变化，业务工程不需要重新生成。

### 优化前的分配分布

优化前用 `BenchmarkClientRequestMulti`（四个已加载实体、Mock Getter、空 handler、单业务 worker、同步 Request、关闭阶段指标）采了一次分配 profile。环境是 Windows/amd64、AMD Ryzen 7 5800H、Go 1.27.0、`GOMAXPROCS=4`。当时每次请求约 25938 ns、2253 B、47 次分配。主要来源：

| 调用链 | 约占分配字节 |
| --- | ---: |
| `metricKey`（累计） | 13.3% |
| `ensureNestContext`（累计） | 10.25% |
| `captureDispatchGroupSnapshots`（自身） | 6.93% |
| `normalizeFullIDs` | 1.42% |

这些是采样估计，包含初始化的影响。累计值之间有重叠，不能相加，也不能当成 CPU 占比或预期提速。

自己采一次：

```sh
GOWORK=off GOMAXPROCS=4 go test ./framework/nest -run '^$' -bench '^BenchmarkClientRequestMulti$' -benchtime=2s -benchmem -memprofile multi.mem -o nest.test
go tool pprof -top -alloc_space nest.test multi.mem
```

带 profile 时测得的时间只能做诊断参考。正式的时间对照要去掉 profile 单独跑。

## 已经做的优化

| 优化 | 位置 | 做法 |
| --- | --- | --- |
| 分组展开预分配 | `multiGroupDispatch` | 展开各组之前先累加总长度，一次分配容量 |
| 快照选项直传 | `ensureNestContext` | 直接把 `fctx.WithSnapshot(msg.Context)` 传给 `fctx.NewContext`，不再为每条消息构造可增长切片 |
| 同消息省登记 | `pushCurrentNestDispatchMsg` | 同一 goroutine 上已登记同一条消息时，不再重复登记 |
| 锁列表与 Touch 列表共用存储 | `dispatchMany` | 一次分配 `2*len(es)`，切成容量互不重叠的两段 |
| 锁组快照用栈上数组 | `group_lock.go`、`peer_group_dispatch.go` | 用 `[4]dispatchGroupSnapshot` 做初始存储，超过 4 个实体时按需扩容 |
| 前驱边去重 | `dispatchQueue.admitLocked` | 同一前驱只登记一条边，计数同步只加一 |

### 分组展开预分配

`multiGroupDispatch` 把分组目标展开成一个 ID 列表交给 `dispatchMany`，组边界通过 `HandlerOptionWithGroup` 传给 handler。展开前先算总长度，用 `make([]int64, 0, total)` 一次分配。

展开结果保留组内顺序、重复项和组边界。代码不假设外部 Msg 的各组共享一段连续数组，也不复用某一组的存储，避免一组的 append 覆盖另一组。

### 上下文安装

`ensureNestContext` 为消息建立 fctx 请求上下文。消息带快照时直接传 Snapshot 选项，避免临时切片和快照闭包逃逸到堆上。

`pushCurrentNestDispatchMsg` 把消息登记到 `currentNestDispatchMsgs`。这是一张按 goroutine ID 分片的读写锁表，handler 里的框架入口靠它找到所属消息的提交事实和 Remote 批次。如果当前 goroutine 已经登记了同一条消息，函数直接返回空的恢复函数。省掉的只有身份的重复登记：Guard、事务和 fctx 仍各自建立作用域。外层持有这份登记，内层退出（包括 panic）不会删掉它。嵌套的是另一条消息时，照常登记，退出时恢复上一层。

### 多实体临时存储

`dispatchMany` 里有两份实体列表：锁列表会排序，Touch 列表要保留归还次数。两者共用一次 `make([]entity.IThreadSafeEntity, 2*len(es))`，用完整切片表达式切成 `storage[:0:len(es)]` 和 `storage[len(es):len(es):len(storage)]`。容量边界不重叠，一边 append 不会写到另一边。业务可变的实体列表和这两份列表分开，业务改参数切片不影响引用归还。

锁组快照只在本次同步取锁、校验期间使用。常见的 1～4 个实体用栈上数组，更大的集合按需扩容。每次重试重新采集状态。快照不交给 release 闭包，也不跟随 Remote 续行。这里没有引入对象池。

### 前驱边去重

消息按 ID 登记先后：新消息对它声明的每个 ID 的当前尾作业建一条依赖边。如果消息 P 和 N 都声明了 A 和 B，过去会在 P 到 N 之间登记两条边，N 的前驱计数加二，完成时再减二。这在逻辑上是对的，只是多做了共享队列锁内的 append 和完成时的遍历。

现在 `admitLocked` 全程持有队列锁。同一前驱在本次准入里如果已经登记过当前作业，它的最后一个后继必然就是当前作业。所以只要看 `prev.successors` 的最后一项，就能判断要不要再加边，不需要 map 或额外的去重数组。边的登记和计数在同一处更新。准入先看有没有前驱，再判断容量，接受后一起登记边和计数。

## 测得的效果

以下样本在 Apple M5、macOS/arm64、Go 1.27.0、`GOMAXPROCS=0`（实际 10）上采得，每组 5 个样本，实体来自内存 Getter。

| 场景 | 优化 | 结果 |
| --- | --- | --- |
| 四实体、异步、热点 | 多实体临时存储 | 在上下文优化的基础上再少 192 B/op、2 allocs/op |
| 8 worker、32 组、异步、热点 | 前驱边去重 | 25374 → 22901 B/op，53 → 45 allocs/op，中位时间 28013 → 25705 ns/op |
| 独立实体、异步、32 组 | 前驱边去重 | 时间有约 2.2% 的波动，分配基本不变 |

单 worker 双实体曾出现一次慢样本，交替运行新旧二进制复核时没有复现稳定退化。

## 改热路径代码时要守住的约束

性能收益只能来自减少重复计算和临时分配。下面这些契约都不能为了性能放松：短业务池、长业务池与 I/O 池的职责，多实体顺序，Guard，事务，Remote，Await，关闭排空。不能靠减少持久保证、删掉并发检查或改变业务顺序换性能。也不要新增调度层或迁移公开符号。

### 目标的两种视图

一条消息的目标有两种用法，复用时必须分开保存：

| 视图 | 用途 | 必须保留的内容 |
| --- | --- | --- |
| 业务目标 | 向 handler 传递实体和分组 | 原始顺序、重复项、组边界 |
| 调度目标 | 建立 tail 依赖、检查声明范围 | 标准化后的去重集合，可排序 |

例如业务目标 `[A, B, A]` 的调度集合可以是 `[A, B]`，但传给 handler 的第三个实体不能因此消失。分组也一样：`[[A, B], [A]]` 不能丢掉第二组。

- 调用方传入的切片要先隔离。消息准入之后，调用方再改切片不能改变目标。
- 公开入口和直接构造 Msg 的路径都要校验目标。内部函数只有在明确拿到已准备好的视图时，才能跳过重复标准化。
- 非法 ID 不能因为缓存而变成有效输入，返回错误的阶段也不能变。
- 内部续行沿用原来的准入资格。Await 恢复是一次新的准入，不继承旧 tail。
- 克隆、准入失败、重入队、对象复用时，要明确视图是重建还是失效。不能只按 Msg 指针做全局缓存。
- 可变缓存不能同时存在两处。
- `CastMulti` 的声明检查和 Guard 的权限检查是两道独立检查，都要保留。
- 要优化 `CastMulti` 的声明检查时，小集合保留线性检查，较大的有序集合可以对照二分查找。不要默认新建 map 就更快。

### 上下文

“消息指针相同”不足以说明上下文相同。要省掉某次安装，必须同时确认执行池身份、Guard、事务、快照和慢执行器的有效范围都一致。嵌套的是不同消息时，退出要完整恢复上一层。返回、panic、Remote 续行和池间切换都不能泄漏上下文。用于业务池阻塞检查和实体访问保护的状态不能去掉。

### 临时存储

- 锁组快照承担并发状态检查，不能删。
- 业务可变的实体列表不能和解锁、释放引用用的列表混用。
- 跨 Remote、异步提交或续行使用的存储，在真正到达终态之前不能归还或覆盖。worker 返回不代表消息已经完成。
- 改存储方式要用逃逸分析和 benchmem 判断实际收益，不要预先引入全局对象池。

### 依赖边和队列

- 前驱计数和边登记必须一起改。只改一边，后继会提前执行或永远不就绪。
- 前驱去重这类改动，优先比较少量前驱的线性去重和原实现，不要默认每次建 map。
- `waiting` 和 `continuations` 两条队列都要保留。内部续行不能当成普通新消息排到自己的 tail 后面。
- 客户端调用的 `admit` 已经把准入错误归一化为 `ErrQueueFull` 或 `ErrNestStopped`，并保留 worker 层的原因链，调用方用 `errors.Is` 就能认出。调用方直接返回这个错误，不要再包一层。
- 完成泵的 `stop` 只在第一次调用时关闭队列，每次调用都在自己的 ctx 内等待排空。ctx 先结束时返回错误；用新 ctx 重试会继续等同一批完成，排空之后才返回 nil。

### 指标

改指标路径要先看公共观测包已有的接口，优先复用，不要为 Nest 另建一套指标系统或全局句柄缓存。任何预绑定句柄都要遵守原有的标签编码、series 上限、并发更新、重置和生命周期。动态 handler 或动态标签不能形成无界缓存。重新注册、禁用指标、热更或重置之后，不能继续更新失效的对象。

## 验证一次改动

一次只改一项，单独对照，避免几处变化互相掩盖。没有可重复收益、或者显著增加复杂度的改动应撤回。

先跑 Nest 包的测试、race 和静态检查：

```sh
GOWORK=off go test ./framework/nest -count=1 -timeout=180s
GOWORK=off go test -race ./framework/nest -count=3 -timeout=180s
GOWORK=off go vet ./framework/nest
```

改到指标时，同时跑观测包的测试。涉及真实实体管理、Remote 或事务生命周期时，要加正式链路的回归，不能只靠 Mock Getter。

### 行为回归要覆盖的情形

| 范围 | 要覆盖 |
| --- | --- |
| 目标解析 | 单实体、双实体、四实体、多组、重复 ID、乱序 ID、空目标、非法 ID；输入切片隔离和组 append 隔离 |
| 顺序与权限 | 同 ID 串行、独立 ID 并行、多个 ID 共享同一前驱、跨长短业务池；Cast 声明和 Guard 检查 |
| 生命周期 | 准入失败、取消、超时后的晚完成、panic、克隆、Remote 续行、Await 恢复、关闭排空 |
| 上下文 | 同消息嵌套、不同消息嵌套、异常恢复、池间切换；业务池禁止等待仍有效 |
| 指标 | 开启/关闭、并发更新、series 饱和、标签转义、注册变化、重置与释放 |

已有的相关回归包括 `TestCurrentDispatchMessageNestedScopes`（消息身份嵌套与 panic 恢复）和 `TestQueueSharedPredecessorsJoinAndSplit`（共享前驱的合流与分流）。

### 性能对照

对照矩阵至少要有：

- 空 handler 和 100μs handler。100μs 要说清是 CPU 工作还是等待，不要用 sleep 冒充 CPU 业务。
- 单目标、双目标、多目标，以及 1/8/32 组。
- 单 worker 和多 worker。
- 同 ID 热点和独立实体。
- 同步 Request 和异步 Dispatch 分开测。Request 的回复 channel 和计时器开销不是所有消息的共同成本。

`BenchmarkNestHotPath` 已经覆盖这个矩阵。

测量方法：

- 同一台机器、同一个 Go 版本、同样的参数。正式的时间测量不带 race 和 profile。
- 每组至少 5 次独立测量，保留全部样本，用 benchstat 之类的工具比较，不挑最好的一次。
- 记录 ns/op、B/op、allocs/op。并发压力另外记录成功完成的吞吐、失败和拒绝数、排队、端到端 p99 和 max、积压以及最终排空。
- 常见的单实体和单组场景不能出现未经说明的稳定退化。分组存储的优化曾经让单组变慢，所以单组结果要单独看，不能拿多组的收益代替。

调度方式本身的对照（共享队列和按 ID 分片）见 [Nest 共享调度与按 ID 分片的对照基准](../performance/NEST-DISPATCH-BENCHMARK.md)。

### 回退

这些优化都没有改公开格式，回退就是撤销对应的提交，不需要数据迁移。不要用生产配置开关长期维护两套内部状态机，对照实现可以留在基准里。如果出现顺序、Guard、释放责任或上下文隔离的退化，先回退，不要用扩大队列、增加 worker 或放宽测试来掩盖。

## 限制

- 指标预绑定没有做。`metricKey` 仍在每次更新时按名称和标签构造字符串，优化后的分配采样里仍能看到这部分。公共 Registry 目前没有绑定句柄的接口，要做需要把 Reset、series 限额和动态标签一起设计。
- 目标视图缓存没有做。目标仍在客户端入口、调度队列、I/O 准备和业务执行几处分别标准化。`CastMulti` 每次调用都用 `dispatchIDs` 重新生成声明集合，再用线性查找逐个检查。原因是直接构造的 Msg、Clone、重排、广播和续行的校验阶段各不相同，而 `normalizeFullIDs` 只占约 1.42% 的分配字节，目前保留显式校验。
- 共享队列锁是不是瓶颈没有评估过。要换锁或改无锁队列，先采 CPU、mutex 和 block profile，内存 profile 回答不了这个问题。
- 基准用内存 Getter 和简单 handler，不代表网络、数据库或真实游戏业务的吞吐。游戏混合负载下的效果没有测过，网络长尾和跨机方面原有的限制仍然存在。
- 有些场景没有提速：独立实体、异步、32 组时只有约 2.2% 的时间波动，分配基本不变。
- Windows 不是框架支持的平台。优化前那次分配 profile 是在 Windows 上采的，只能作本机参考，性能结论以 macOS 或 Linux 上的测量为准。
