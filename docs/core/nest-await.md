# Nest 三池与异步业务续行

Nest 将请求处理拆分为短业务池、长业务池和 I/O 池三个执行池：长业务不挤占短业务 worker，I/O 池严禁持有实体锁；而 `nest.Await` 允许无事务的 memory handler 先释放实体锁去执行慢查询，查完后再重新加锁将结果写回实体。

规划三池容量、为实体 Kind 选择执行池，或在 handler 中编写“先外部查询、再更新内存状态”的逻辑时，参考本文。

## 1. 三池职责与配置

| 配置项 | 执行池 | 典型职责 | 实体访问权限 |
| --- | --- | --- | --- |
| `nest.short` | 短业务池 | 常规低耗时业务 handler、同步增量冻结、事务回滚 | 允许 Guard 保护访问 |
| `nest.long` | 长业务池 | 耗时较长的业务 handler（如大背包重算、复杂结算） | 允许 Guard 保护访问 |
| `nest.io` | I/O 池 | 冷实体加载、Remote 写批次准备与收尾、`nest.Await` 慢查询 | 严禁获取 Guard 或调用 Cast |

每个池独立配置 `workers` 和 `queue_capacity`，缺省值（省略或写 `0`）如下：

| 执行池 | `workers` 缺省值 | `queue_capacity` 缺省值 |
| --- | --- | --- |
| `nest.short` | `GOMAXPROCS` | `65536` |
| `nest.long` | 与短业务池 `workers` 相同 | `4096` |
| `nest.io` | `max(256, 4 × 短业务池 workers)` | `64` |

I/O 池默认 worker 数较高，是因为 `strict` 写和 Remote 写从准备到持久确认全程占用一个 I/O worker。默认下限 `256` 高于 `remote_entity.max_concurrent_writes` 的默认值 `128`，从而确保高并发写触顶时先由 Remote 写准入返回“可重试”，而不是提前打满整个 I/O 池。

YAML 配置示例（以下数值仅作格式演示，需结合实际负载压测调优）：

```yaml
nest:
  short: {workers: 8, queue_capacity: 65536}
  long: {workers: 4, queue_capacity: 4096}
  io: {workers: 32, queue_capacity: 64}
```

手动构造引擎时，使用三参数选项 `NestOptionWithWorkerPools(short, long, io)`；若长业务池沿用缺省配置，中间参数传 `WorkerPoolConfig{}` 即可：

```go
NestOptionWithWorkerPools(short, WorkerPoolConfig{}, io)
```

## 2. 为实体 Kind 选定业务池

在初始化阶段注册实体 Kind 时指定 `BusinessPool`（缺省为 `entity.BusinessPoolShort`）：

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

使用规则：
- 必须先完成 Kind 注册再构造 Nest 引擎，引擎构造时会冻结每个 Kind 的池策略；策略一旦确定不可在运行期互换。
- 注册 Builder 时同样可携带 `BusinessPool`；生成实体可使用 `//roost:entity ... businessPool=long`（省略时保留已注册的 Kind 策略而不覆盖）。

### 跨池路由与同 ID 保序

一条消息只进入一个业务池：所有目标实体都属于短业务 Kind 时走短池，**只要任意一个目标属于长业务 Kind，整条消息就进入长池**。

三个池共享同一份实体 ID 依赖尾表（tail），同一实体上的顺序保证跨池依然严格成立。例如一条同时涉及 `Player + Troop` 的长消息正在长池执行时，随后发往同一个 `Troop` 的短消息会挂在依赖队列中等待前驱结束，既不会乱序超车，也不会占着短池 worker；其他无关实体照常并发执行。

## 3. 等待多实体请求彻底收尾

常规网络请求调用 `RequestMulti`，当调用方 context 取消或同步等待超时（`SyncWait`）到期时会提前返回。

但对于服务级执行器，有时必须等到多实体请求真正执行并提交完毕后才能释放关联资源。这类场景应调用 `(*NestMgr).RequestMultiSettled`：
- 与 `RequestMulti` 走完全相同的准入、锁序、Guard 与事务提交路径，所有目标仍在同一笔多实体事务内执行。
- 准入成功后，不会因调用方 context 取消或 `SyncWait` 到期而提前返回，返回值即本次执行的真实结论（调用方的 context 依然会传递给 handler）。
- 仅允许在 Nest 外部调用，严禁在持有实体锁的 handler 内调用。若停机等待期间超时，需保留底层 worker 及其依赖以便后续继续排空。

## 4. 使用 `nest.Await` 执行慢查询并续行

当 handler 需要先查外部服务再将结果写回内存实体时，通过 `return nest.Await(work, resume)` 拆分执行段：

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
            if err != nil {
                return err
            }
            if player.HasClaimed(seasonID) {
                return ErrAlreadyClaimed
            }
            player.AddReward(rewardFor(result))
            player.MarkClaimed(seasonID)
            return nil
        },
    )
}
```

执行流程分为四步：
1. 当前执行段结束清理，释放实体锁与 ID tail。
2. 框架在 I/O 池中调度 `work` 闭包（闭包只能捕获值拷贝，如 `playerID`、`board`，**严禁捕获原实体或 DAO 指针**）。
3. `work` 返回后，框架将恢复段作为一条普通消息重新准入、重新加载实体并获取 Guard 锁，随后执行 `resume` 回调（走标准实体生命周期与同步收尾）。
4. 恢复段完成后，原请求收到最终回复。

编码时必须直接写成 `return nest.Await(...)`，且单个执行段内最多调用一次 `Await`。

### 持久性边界

`Await` **仅限明确声明为无事务的 `memory` handler** 使用：
- 生成标记写法：`durability=memory`（且不声明 `rollback`）。
- 手动注册写法：`HandlerMeta{Durability: DurabilityMemory}`。

任何带回滚事务或 Remote 写批次的执行段调用 `Await` 都会直接被拒，恢复段也不会隐式开启持久化事务。上例中的状态变更属于纯内存修改，不能调用要求事务的持久化 DAO setter；如果业务需要持久发奖或崩溃可恢复，应走标准持久事务入口，并由业务层自行处理幂等防重与重试。

### 恢复回调签名与动态目标

恢复回调的签名固定为 `func(实体参数..., work结果, error) error`。默认情况下，实体参数按原消息声明的目标顺序排列（多组目标依次展开，数量不限）。由于 Go 无法为任意长度参数列表表达静态泛型约束，框架会在准入慢操作前校验回调形状，并在恢复时再次校验实际实体类型。

如果必须在查询之后才能确定恢复段要修改哪些实体，可通过 `nest.WithResumeTargets` 动态指定：

```go
return nest.Await(work,
    func(player *Player, troop *Troop, result Lookup, err error) error {
        if err != nil {
            return err
        }
        return apply(player, troop, result)
    },
    nest.WithResumeTargets(func(result Lookup) []int64 {
        return []int64{playerID, result.TroopID}
    }),
)
```

- `WithResumeTargets` 返回的 ID 顺序直接对应恢复回调的实体参数顺序。
- 目标解析函数内禁止执行 I/O 或访问实体。
- 如果 `work` 返回错误，框架无法获得可靠的新目标，将直接结束原请求而不调用恢复回调。
- `work` 成功后，框架一次性为所有新目标登记 ID tail、加载实体并加锁，并按新目标集合重新判断走短业务池还是长业务池。

### 失败与停机语义

| 运行情形 | 框架处理 |
| --- | --- |
| `work` 返回错误（使用默认目标） | 将该错误传入恢复回调 |
| `work` 发生 panic | 捕获并转为错误，按 `work` 失败处理 |
| 恢复回调发生 panic | 沿 Nest 标准异常路径收尾 |
| 实体不存在、上下文取消或恢复段回投失败 | 直接结束原请求，不调用恢复回调 |
| 恢复目标包含 Remote 实体 | 以 `ErrAwaitContext` 结束原请求，不调用恢复回调 |
| 恢复目标数量或类型与回调签名不符 | 以 `ErrAwaitSignature` 结束原请求，不调用恢复回调 |
| 引擎停机 | 停止准入新的恢复段，但会等待已经启动的 `work` 真正结束；等待超时不代表底层资源已释放 |

调用 `nest.Await` 本身同步返回的错误哨兵：

| 错误哨兵 | 触发条件 |
| --- | --- |
| `ErrAwaitContext` | 不在无事务 `memory` 业务 handler 中，或执行段含回滚事务、Remote 写批次，或是广播/批量作业（`DispatchTryBatch`） |
| `ErrAwaitSignature` | `work` 为 nil 或恢复回调签名不合法 |
| `ErrAwaitPending` | 当前执行段已经登记过一次 `Await` |
| `ErrQueueFull` | I/O 池的 worker 与等待容量已满（`Await` 会预先在 I/O 池预留一个名额） |
| `ErrNestStopped` | Nest 未启动或正在停机 |

## 5. 执行池纪律与静态检查

| 约束规则 | 运行时违规后果 |
| --- | --- |
| 禁止在短/长业务池内阻塞等待池任务（如同步 `Request`、`RunLocal`） | 投递前直接拒绝，返回 `fctx.ErrBlockingInBusinessWorker` |
| 禁止在 I/O 池内创建 `GuardScope` 或调用 `RequireEntity`、`TryRequireEntity`、`Cast` | 前三者 panic，`Cast` 返回错误，均指向 `fctx.ErrGuardInIOWorker` |
| `Cast` 仅允许访问当前执行段已声明的目标 | 返回 `ErrCastUndeclaredTarget` |

框架内部遵循锁序与提交协议的受控等待不受第一条限制，但业务代码不得仿效。遇到 `ErrCastUndeclaredTarget` 时，应将目标提前加入消息声明，或改用 `WithResumeTargets` 重新准入，不要尝试在持锁期间补登依赖。

可使用静态检查工具 `glsvet` 扫描 handler、恢复回调及动态目标解析函数中的显式阻塞调用（如 `Request`、`RunLocal`、`Wait`、`Sleep`），`glsvet` 会自动放行 `Await` 的 I/O `work` 闭包：

```sh
go run github.com/tjbdwanghaibo/roost-core/cmd/glsvet ./...
```

仓库中提供了完整的端到端示例 [awaitflow/player.go](../../codegen/internal/entity/testdata/awaitflow/player.go) 与消费端测试 [awaitflow/await_test.go](../../codegen/internal/entity/testdata/awaitflow/await_test.go)（验证了真实 `EntityManager` 下的代码生成与状态续行可见性）。可在根目录一键复跑：

```sh
sh codegen/scripts/awaitflow-runtime.sh
```

## 已知边界

- **CPU 隔离与单实体串行**：增加 worker 数不会凭空增加 CPU 核心，CPU 密集型长业务依然会消耗宿主机算力；同时三池无法消除单个热点实体的串行排队，若一个 handler 持锁耗时 200ms，依赖该实体的后续请求仍需顺延等待。
- **进程崩溃不恢复 `Await`**：`Await` 的闭包状态仅保存在内存中，进程意外重启后不会自动续跑，需要跨宕机恢复的业务任务必须自行持久化任务记录并实现补偿重试。
- **静态与运行期拦截边界**：运行时仅拦截框架自有入口的阻塞调用，无法阻止业务代码直接操作裸 Go channel 或第三方阻塞库；`glsvet` 亦只做语法级扫描，无法穷举跨包动态调用图，需要配合代码评审把关。
