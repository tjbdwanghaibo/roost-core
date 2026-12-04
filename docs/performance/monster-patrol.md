# 普通怪单次巡逻决定微基准

本基准比较普通怪发起一次巡逻决定的两种写法：直接调用组件的 `Decide`，以及通过兼容包装 `monster.Decide(owner, now, fn)` 调用。普通怪默认走直接调用，旧包装仅作为兼容入口保留。

## 结论与实测数据

环境：含共享路点实现的生成工程，macOS arm64，Go 1.27.3，每组 5 轮（`benchtime=300ms`）：

| 路径 | 5 轮耗时（ns/op） | 中位耗时 | 中位分配（B/op） | 分配次数（allocs/op） |
| --- | --- | ---: | ---: | ---: |
| 组件直接决定（`direct`） | 10,215 / 14,905 / 11,794 / 12,213 / 12,177 | 12.18 µs | 6,740 | 94 |
| 旧动作包装（`legacy-runner`） | 15,146 / 14,232 / 14,621 / 14,071 / 14,552 | 14.55 µs | 10,415 | 134 |

- **主要收益**：直接调用免除了控制器与瞬时动作包装的构造，每次决定少 **40 次堆分配**（−29.9%）、少约 **3.68 KB** 分配；耗时中位数为 12.18 µs vs 14.55 µs。
- 基准 `BenchmarkOrdinaryPatrolDecision` 在同一普通怪夹具上经 Nest 派发并故意回滚事务（撤回移动路线与巡逻游标），以便每轮重复执行完整决定；计时包含 Nest 派发与回滚，不含数据库、网络与真实时间推进。

## 复跑命令

1. 使用当前检出的 CLI 生成 `-template game` 工程并安装模块：

```sh
roost module add monster
```

2. 在生成的工程目录运行基准与回归验证：

```sh
# 性能微基准
go test -run '^$' -bench '^BenchmarkOrdinaryPatrolDecision$' -benchmem -benchtime=300ms -count=5 ./game/modules/monster/service

# 模块行为回归（含失败回滚游标与跨命迟到命令拒绝）
roost module verify monster
```

相关回归用例位于同一测试包内：`TestMonsterFailedDecisionRollsBackCursorAndMovement` 与 `TestMonsterOldLifeDamageAndCommandsAreRejected`。模块用法见 [monster 模块说明](../../modules/monster/README.md)。

## 限制

- 数据仅反映单只怪单次巡逻决定的本地开销，不能用于估算心跳节拍上限或整服容量。
- 采样期间同机存在其他开发任务，两种写法的差异请以稳定的分配次数（94 vs 134 allocs/op）作为主要判断依据。
