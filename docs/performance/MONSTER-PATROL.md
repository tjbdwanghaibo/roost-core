# 普通怪单次巡逻决定：直接调用与旧动作包装

这份基准比较普通怪做一次巡逻决定的两种写法：直接调用组件的 `Decide`，或者经过旧的 `monster.Decide(owner, now, fn)` 包装。直接调用每次少 40 次分配，时间中位数是 12.18 µs 对 14.55 µs。结论只适用于单只怪的单次决定开销，不能用来估算整服容量。

普通怪默认走直接调用。旧包装作为兼容入口仍然保留。

## 测了什么

基准是 `BenchmarkOrdinaryPatrolDecision`，在装了正式 `monster` 模块的生成工程里运行。它有两个子基准：

| 子基准 | 路径 |
|---|---|
| `direct` | 直接调用组件 `Decide` |
| `legacy-runner` | 先经 `monster.Decide(owner, now, fn)` 创建控制器和瞬时动作，再调用同一个 `Decide` |

两组用同一个普通怪夹具，都跑在 Nest 上，每次发起同一种巡逻。巡逻起步后，基准故意让事务失败，把移动路线和巡逻游标撤回。这样下一次仍要做一遍完整的决定。

计时包括 Nest 派发和回滚。数据库、网络、重生和真实时间推进都不在计时里。

## 结果

测量环境：已包含共享路点实现的生成工程，本机 darwin/arm64，Go 1.27.3，每组跑五轮。

| 路径 | ns/op（五轮） | 中位 B/op | 每次分配次数（各轮） |
|---|---|---:|---:|
| 组件直接决定 | 10215、14905、11794、12213、12177 | 6740 | 94 |
| 旧 AI / actionflow 包装 | 15146、14232、14621、14071、14552 | 10415 | 134 |

时间中位数分别是 12.18 µs 和 14.55 µs。测量时同一台机器上还在跑生成、演练等其他任务，所以这个耗时比不作为性能门禁。

更稳定的差异是分配：直接调用每次少 40 次分配。

## 复跑

1. 用本检出的 CLI 生成一个 `-template game` 工程。
2. 在工程里执行 `roost module add monster`。
3. 在生成工程里运行：

```sh
go test -run '^$' -bench '^BenchmarkOrdinaryPatrolDecision$' -benchmem -benchtime=300ms -count=5 ./game/modules/monster/service
```

## 相关的正确性用例

基准依赖“事务失败后决定能完整撤回”。下面两个用例和基准在同一个包里，覆盖这类行为：

| 用例 | 检查什么 |
|---|---|
| `TestMonsterFailedDecisionRollsBackCursorAndMovement` | 决定之后事务失败，路线、目标和游标都会回滚 |
| `TestMonsterOldLifeDamageAndCommandsAreRejected` | 上一条命的迟到命令不能推进新的一条命 |

在生成工程里运行 `roost module verify monster` 会跑这个模块自带的 `TestMonster*` 场景用例，包括上面两个。模块用法见 [monster 模块说明](../../modules/monster/README.md)。

## 限制

- 数字只反映单只怪、单次巡逻决定的开销。它不是生产吞吐，也不是心跳节拍的截止时间或整张地图的 CPU 占用。
- 测量时同机有其他任务，两组的耗时比只能参考。要比较两种写法，看分配次数更可靠。
