# Nest 三池与异步业务续行

Nest 把业务放进三个执行池：短业务池、长业务池和 I/O 池。长业务不占短业务的 worker。I/O 池里不能取实体锁。`nest.Await` 让一个 handler 先释放实体锁去做慢查询，查完再重新拿到实体，把结果写回去。

需要给池定容量、给实体类型选池，或者在 handler 里写“先查外部、再改实体”的逻辑时，读这一篇。

最短用法：在 handler 里 `return nest.Await(work, resume)`。`work` 在 I/O 池里跑，`resume` 拿到重新加锁的实体和查询结果。完整例子见“在一个 handler 里查询并应用结果”。

## 配置三个执行池

| 配置 | 用途 | 实体访问 |
| --- | --- | --- |
| `nest.short` | 短业务 | Guard 保护 |
| `nest.long` | 长业务 | Guard 保护 |
| `nest.io` | I/O、冷加载、Remote 准备与收尾 | 禁止直接取得 Guard/Cast |

每个池分别配置 `workers` 和 `queue_capacity`。写 0 或不写时取缺省值：

| 池 | `workers` 缺省 | `queue_capacity` 缺省 |
| --- | --- | --- |
| `nest.short` | `GOMAXPROCS` | 65536 |
| `nest.long` | 等于短池 worker 数 | 4096 |
| `nest.io` | max(256, 4×短池 worker 数) | 64 |

I/O 池的 worker 缺省值偏大，是因为 strict 写和 Remote 写从准备到持久确认都占着一个 I/O worker。这个缺省值不低于 `remote_entity.max_concurrent_writes` 的缺省值 128。这样并发写多到上限时，先触顶的是 Remote 的写准入，它会回答“可重试”，而不是 I/O 池先被占满。

下面的数值只用来演示写法，不是容量建议：

```yaml
nest:
  short: {workers: 8, queue_capacity: 65536}
  long: {workers: 4, queue_capacity: 4096}
  io: {workers: 32, queue_capacity: 64}
```

直接构造引擎时，用 `NestOptionWithWorkerPools(short, long, io)` 配置三池。不想单独配长池，就把中间那个参数写成 `WorkerPoolConfig{}`，它会取长池缺省值：

```go
NestOptionWithWorkerPools(short, WorkerPoolConfig{}, io)
```

## 给实体类型选业务池

在初始化时注册 Kind，并写明它走哪个业务池：

```go
entity.MustRegisterEntityKindDefs(
    entity.EntityKindDef{
        Kind: PlayerKind, Category: PlayerCategory,
        BusinessPool: entity.BusinessPoolLong,
    },
    entity.EntityKindDef{
        Kind: TroopKind, Category: TroopCategory,
        BusinessPool: entity.BusinessPoolShort,
    },
)
```

规则：

- 先注册 Kind，再构造 Nest。引擎构造时会把每个 Kind 的策略固定下来。
- 不写时默认是短业务。
- 已经定下的策略不能改：短业务不能改成长业务，反过来也不行。
- 注册 Builder 时也可以带上 `BusinessPool`。
- 生成的实体用 `//roost:entity ... businessPool=long` 标记。省略这个参数时，不会覆盖已经注册的 Kind 策略。

### 一条消息走哪个池

一条消息只进一个业务池。目标全是短业务 Kind 时，走短池。只要有一个目标是长业务 Kind，整条消息就走长池。

三个池共用一张 ID tails 表，所以同一实体上的顺序跨池也成立。比如一条 Player+Troop 的长消息正在执行，后来一条只发给同一个 Troop 的短消息会在依赖队列里等。它不占短池 worker。不相关的实体照常执行。

## 等多实体请求真正结束

普通网络请求用 `RequestMulti`。它有等待期限，调用 context 取消或 SyncWait 到期时会提前返回。

服务级执行器有时必须等到多实体请求真正结束，才能释放自己的资源。这时用 `(*NestMgr).RequestMultiSettled`：

- 它和 `RequestMulti` 走同一套准入、排序、Guard 和提交路径，全部目标仍在同一笔多实体事务里执行。
- 准入成功后，它不会因为调用 context 取消或 SyncWait 到期而提前返回。返回值就是这次执行的真实结果。
- 调用 context 仍然会传给 handler。
- 只能在 Nest 外调用。不要在持有实体锁的 handler 里等它。
- 停机等待超时时，要保留 worker 和它依赖的东西，让后面的排空能继续。

## 在一个 handler 里查询并应用结果

下面的 Player 和排行榜类型是业务自己定义的，`nest.Await` 是框架入口：

```go
//roost:nest target=PlayerKind durability=memory
func ClaimRankReward(player *Player, seasonID int64) error {
    playerID := player.GUId()
    board := boardFor(seasonID)
    return nest.Await(
        func(ctx context.Context) (RankResult, error) {
            return queryRank(ctx, board, playerID)
        },
        func(player *Player, result RankResult, err error) error {
            if err != nil { return err }
            if player.HasClaimed(seasonID) { return ErrAlreadyClaimed }
            player.AddReward(rewardFor(result))
            player.MarkClaimed(seasonID)
            return nil
        },
    )
}
```

执行过程：

1. 当前执行段做完清理，释放实体锁和 tail。
2. 框架在 I/O 池里运行查询闭包。
3. 查询结束后，恢复段作为一条普通消息重新准入。框架重新加载实体、加锁，再调用恢复回调。恢复段走正式的加载、加锁、同步和错误收尾路径，没有另一套实体生命周期。
4. 恢复段完成后，原请求才收到最终回复。

写的时候注意：

- 一定要写成 `return nest.Await(...)`。一个执行段只能有一个 Await。
- 查询闭包只能用复制出来的值，比如上例的 `playerID` 和 `board`。不要捕获原来的 Player 或 DAO 指针。
- 恢复回调拿到的是重新加载、已经加锁的实体。

### 持久性

Await 只能用在明确注册为 memory 的无事务 handler 里：

- 生成标记写 `durability=memory`，并且不写 rollback。
- 手写注册用 `HandlerMeta{Durability: DurabilityMemory}`。

带回滚事务或 Remote 写批次的执行段调用 Await 会被拒绝。框架不会悄悄降低已有的持久化策略。恢复段也不会创建业务事务。

上例的奖励是临时内存值。不能用 Await 写要求事务的持久 DAO setter。要持久发奖，仍然走已有的持久事务业务入口，memory 不会自动落库。状态变更、防重复领取、重试和任务的持久恢复都由业务负责。

### 恢复回调的签名

签名是 `func(实体参数..., work结果, error) error`。

实体参数默认按当前消息声明的目标顺序排列。多组目标会按顺序展开。实体数量不限。

Go 没法给任意长度的实体参数列表写静态泛型签名。所以框架在准入慢操作前检查回调的形状，恢复时再核对实际的实体类型。

### 错误和停机

| 情况 | 结果 |
| --- | --- |
| 查询返回错误 | 错误传给默认目标的恢复回调 |
| 查询 panic | 转成错误，按查询错误处理 |
| 恢复回调 panic | 走普通 Nest 的异常路径 |
| 实体不存在、上下文取消、回投失败等无法执行恢复的错误 | 直接结束原请求，不调用恢复回调 |
| 恢复段的目标里有 Remote 实体 | 以 `ErrAwaitContext` 结束原请求，不调用恢复回调 |
| 恢复目标个数和回调的实体参数个数不一致 | 以 `ErrAwaitSignature` 结束原请求，不调用恢复回调 |
| 停机 | 不再准入新的恢复段，但会等已经开始的 work 真正结束；超时不等于已经释放 |

调用 Await 本身可能返回这些错误：

| 错误 | 含义 |
| --- | --- |
| `ErrAwaitContext` | 不在 memory 业务 handler 里，或者执行段带回滚事务、Remote 写批次，或者是广播、批量作业（DispatchTryBatch） |
| `ErrAwaitSignature` | 恢复回调的签名不合法 |
| `ErrAwaitPending` | 当前执行段已经有一个 Await |
| `ErrQueueFull` | I/O 池的 worker 加等待容量已被占满（Await 会先在 I/O 池预留一个名额） |
| `ErrNestStopped` | Nest 未启动或正在停机 |

## 查询之后才知道其他目标

有时要查完才知道还要改哪些实体。用 `nest.WithResumeTargets` 按查询结果给出恢复段的目标：

```go
return nest.Await(work,
    func(player *Player, troop *Troop, result Lookup, err error) error {
        if err != nil { return err }
        return apply(player, troop, result)
    },
    nest.WithResumeTargets(func(result Lookup) []int64 {
        return []int64{playerID, result.TroopID}
    }),
)
```

- 返回的顺序就是恢复回调里实体参数的顺序。
- 目标解析函数里不能做 I/O，也不能访问实体。
- work 失败时拿不到可靠的新目标，框架直接结束原请求，不调用恢复回调。
- work 成功后，框架一次性登记全部新目标的 tail，再加载实体、取得 Guard、调用回调。走长池还是短池，也按新目标重新决定。

## 业务池和 I/O 池里的规则

| 规则 | 违反时 |
| --- | --- |
| 长短业务池里不能阻塞等待池任务。同步 Request、RunLocal 等入口在投递前就会拒绝 | 返回 `fctx.ErrBlockingInBusinessWorker` |
| I/O 池里不能创建 GuardScope，不能调用 RequireEntity、TryRequireEntity 和 Cast | 前三者 panic，Cast 返回错误，都是 `fctx.ErrGuardInIOWorker` |
| Cast 只能访问本执行段已经声明的目标 | 返回 `ErrCastUndeclaredTarget` |

框架内部按 Guard 锁序和提交协议做的受控等待不受第一条影响，但这不表示业务可以随意等待。

旧代码里动态 Cast 未声明的 ID 会报 `ErrCastUndeclaredTarget`。改法有两种：把目标加到原消息里，或者用 `WithResumeTargets` 重新准入。不要在持有原锁时补登 tail。

### 用 glsvet 检查显式等待

glsvet 会检查 handler 和恢复回调里的 Request、RunLocal、Wait、Sleep 等显式等待，发现时提示改用 `return nest.Await(work, resume)`。它跳过 Await 的 I/O work，但会检查动态目标解析函数。

```sh
go run github.com/tjbdwanghaibo/roost-core/cmd/glsvet ./...
```

## 运行示例和测试

仓库里的 [Player 示例](../../codegen/internal/entity/testdata/awaitflow/player.go) 同时用了 entity 和 nest 两个正式生成器。[消费端测试](../../codegen/internal/entity/testdata/awaitflow/await_test.go) 通过生成的 `Sync_ClaimReward` 调用，用的是真实的 EntityManager 和 ManagerAccess，没有 mock Getter。测试还会检查：第二次领取能看到第一次恢复后的状态。

testdata 不在 `go test ./...` 里。在仓库根目录运行 [`codegen/scripts/awaitflow-runtime.sh`](../../codegen/scripts/awaitflow-runtime.sh)：

```sh
sh codegen/scripts/awaitflow-runtime.sh
```

它用当前生成器重新生成示例，生成结果和提交的文件不一致就失败，然后跑 `go test -race` 和 glsvet。CI 的 generated-code job 每次都会跑它。

等价的手动步骤：

```sh
go run ./codegen/cmd/entity -dir ./codegen/internal/entity/testdata/awaitflow
go run ./codegen/cmd/nest -dir ./codegen/internal/entity/testdata/awaitflow
go test -race ./codegen/internal/entity/testdata/awaitflow/... -count=1
go run ./cmd/glsvet ./codegen/internal/entity/testdata/awaitflow/...
```

## 从旧的池命名迁移

旧名字没有别名。迁移时要一起改 Go 调用、YAML 和环境配置、监控查询，并重新生成 Sender。业务 Kind 的 `BusinessPoolShort` / `BusinessPoolLong` 不变。

| 旧入口 | 现在的入口 |
| --- | --- |
| `nest.fast` / `nest.slow` | `nest.short` / `nest.io`；`nest.long` 不变 |
| `NestOptionWithBusinessPools` / 二参数 `NestOptionWithWorkerPools` | 三参数 `NestOptionWithWorkerPools(short, long, io)` |
| `SendOptionSlow` | `SendOptionIO`：只强制 I/O 准备，handler 按 Kind 进入 short/long |
| `FastPool` / `SlowPool`、Stats 的 `Fast` / `Slow` | `ShortPool` / `IOPool`、`Short` / `IO` |
| `WithFastWorker` / `InFastWorker` | `WithShortWorker` / `InShortWorker` |
| `ErrBlockingInFastWorker` | `ErrBlockingInBusinessWorker`，覆盖 short 与 long |
| `FastContinuations`、`nest.dispatch.fast_continuations` | `ShortContinuations`、`nest.dispatch.short_continuations` |
| `nest.dispatch.slow_reroute.total` | `nest.dispatch.io_reroute.total` |
| 文件 `slow_load.go` | `io_load.go` |

其他命名约定：

- 池标签和 statslog JSON 用 short、long、io。statslog 和健康检查都包含 long 池的队列、续行和等待计数。
- slow handler、slow lock hold 这类名字表示耗时诊断，含义没变。
- 内部续行叫 BusinessContinuation，因为它按 Kind 回到 short 或 long，不固定是短池。
- handler 名带 `_cost` 后缀时，生成的 Sender 会带 `SendOptionIO()`，含义仍是强制 I/O 准备。
- 压测负载夹具用 `ROOST_NEST_GAME_SHORT_WORKERS`、`ROOST_NEST_GAME_IO_WORKERS`、`ROOST_NEST_GAME_SHORT_QUEUE`。
- 旧的性能报告和原始样本保留当时的名字，复跑时按上表换算。

## 调度队列与目标存储

这一节讲 Nest 内部怎么排队、怎么保存目标。改调度代码或排查排队问题时有用。

新增执行池时，DispatcherStats、statslog、健康检查和 metrics 四个出口要一起改，只改调度器会让新池的等待和续行在观测里显示为零。

### 三种队列

| 队列 | 放什么 |
| --- | --- |
| ready | ID 依赖已经满足、可以交给 worker 的普通请求 |
| waiting | 所有还没开始执行的普通请求，包括在等前驱的和在等 worker 的。它是双向链表，删除和读取 OldestWaiting 都是 O(1)，不负责 ID 顺序 |
| continuations | Remote 或 I/O 借业务 worker 执行本地逻辑和收尾 |

continuations 存在的原因：原请求仍占着 tail，续行如果再排到它后面就会自己等自己。内部信封完成后，通过 done 把原消息交回 I/O。续行和普通 ready 交替取用，运行时占业务 worker，停机时也参与排空。RunLocal 也走这个入口，但它访问实体仍要 Guard。业务不能把这个内部队列当成绕过 ID 顺序的入口。

Await 的恢复段和这些内部续行不一样：原执行段先释放 tail，再由 I/O 把恢复段当作普通消息准入。

### 目标切片的所有权

单目标用 `Tid` 标量，走快路径。`Tids` 和 `GroupTIds` 保存业务参数的顺序、重复成员和组边界。调度用的 ID 集合另外排序去重，不和业务切片共用底层数组。

`DispatchMulti` / `RequestMulti` 直接接管 `normalizeClientIDs` 新建的独立切片，不再复制第二次。

分组入口仍接受 `[][]int64`。内部标准化后，外层切片指向一块连续的 ID 数组。每组用三下标切片限定 cap，所以对某一组 append 不会覆盖下一组。调用方之后修改自己的源切片，不影响消息。

保留其中任意一组，就会保留整块数组。所以不要把内部目标切片当成长期的业务缓存。

执行时的展平、Guard 排序和加载标准化都还保留。没有提供“扁平 IDs＋组长度”的公开 API。要再减少这些复制，得单独验证参数顺序、重复实体引用和调用方修改隔离。

### 分配开销

每组 4 个 ID 时的微基准（Go 1.27.0，Windows/amd64，Ryzen 7 5800H，GOMAXPROCS=4，1s×3 取中位数）：

| 组数 | ns/op 前 → 后 | B/op 前 → 后 | allocs/op 前 → 后 |
| --- | ---: | ---: | ---: |
| 1 | 141.5 → 149.1 | 56 → 56 | 2 → 2 |
| 8 | 1023 → 878.5 | 448 → 448 | 9 → 2 |
| 32 | 3840 → 3692 | 1920 → 1920 | 33 → 2 |

多组时分配次数稳定降到 2 次，总字节不变。单组约慢 5.4%，因为要多遍历一次总长度，样本波动也明显。这个微基准说明不了调度或整服吞吐。

复跑：

```sh
go test ./framework/nest -run '^$' -bench '^BenchmarkClientGroupTargets$' -benchmem -benchtime=1s -count=3
```

## 限制

- 多开 worker 不会多出 CPU。CPU 密集的长业务照样消耗 CPU。
- 三池不消除实体本身的串行。一个 handler 持锁执行 200ms，依赖这些目标的后续消息就要等它结束。
- 绕过 Nest 直接操作外部锁，仍然可能等待。三池管不到这部分。
- Await 的闭包只在内存里。进程挂掉后不会恢复，要持久的任务由业务自己记录和重试。
- Await 不支持广播和批量作业（DispatchTryBatch），也不支持带回滚事务或 Remote 写批次的执行段。这些情况返回 `ErrAwaitContext`。
- 普通 Go channel 和第三方阻塞函数，运行时没法统一拦截。框架入口的检查不代表业务代码不会阻塞，这部分要靠代码审查。
- glsvet 只做语法层面的检查，没法证明任意调用图里没有等待。
- 三池和 Await 的性能收益没有测量过，不要据此预期容量提升。它们也不能消除所有死锁。真实排行榜网络、生产持久发奖、跨机和长时间运行的场景没有覆盖。
- 旧池名没有别名。Go 调用、YAML 和环境配置、监控查询和生成的 Sender 必须一起迁移。
