# 施法语义与战斗内容电池

这篇讲技能 Runtime 里施法的几条固定规则，以及两个现成的战斗包。施法规则包括：施法互斥、全局冷却、随攻速缩放的施法时间、定义里各处能读哪些引用。战斗包是 `combat`（确定性的伤害、buff、属性数学）和 `combatcomponent`（把它接进 roost-core 实体）。

写技能定义、接 Host，或者排查“这个引用为什么编译不过”“回滚后技能为什么还在冷却”时查这篇。没读过 [Skill 的职责与例子](../gameplay/combat-and-space.md) 的话先读它；DAO、事务、Host 这些概念不熟，从[入门手册](../getting-started/quickstart.md)开始。

## 包与版本

包路径是 `github.com/tjbdwanghaibo/roost-core/gameplay/skill`，和 roost-core 用同一个 tag 发布。wire schema 是 `roost.skill/v2`。

`concurrent`、`global_cooldown_ticks` 和施法窗口的表达式字段都计入 gameplay digest，改它们会改变 digest。checkpoint、回放记录和 skillcompose 契约只接受当前版本，旧版本会得到明确的错误。升级时要：

1. 重新编译技能定义。
2. 排空或丢弃旧的 checkpoint。
3. 重算契约摘要。

各版本的变化见 [CHANGELOG](../../CHANGELOG.md)。

## 施法互斥与全局冷却

### 施法互斥

默认情况下，一个 caster 同一时间只能有一个施法窗口。窗口包括 windup、commit 和 recovery 三个阶段。窗口内再发起主动施法，会得到 `ErrCasterBusy`。

技能可以在激活声明里写 `"concurrent": true`，不参与互斥。proc 和被动触发的施法既不受互斥限制，也不受全局冷却限制。

### 全局冷却

在定义顶层写 `"global_cooldown_ticks": N`：

```json
{
  "cooldown_ticks": 40,
  "global_cooldown_ticks": 8,
  "activation": {"type": "active", "policy": {"mode": "tap"}, "concurrent": false}
}
```

全局冷却**从 commit tick 起算**，而不是 Activate 的时刻。施法提交时，caster 进入 N tick 的全局冷却。这期间任何技能的主动施法都返回 `ErrGlobalCooldownActive`。多次提交时取最晚的到期时间。

全局冷却是一条普通的冷却条目，程序 id 是保留的 `"$gcd"`。`StateSnapshot().Cooldowns`、增量 mutation 和 checkpoint 里都能直接看到它。客户端按普通冷却渲染即可。

### 施法失败后的状态

`Cancel`、`Interrupt`、`Release` 在已经改动 cast 之后出错时，cast 进入 failed 终态。例如 cancel 回调失败，或者 `Release` 重新进入窗口时付费失败。排程任务失败也一样。

进入 failed 终态时，Runtime 会：

- 撤掉这个 cast 的全部排程任务。
- 停掉它的衍生物（Spawn）。
- 释放 toggle、hold、charge 的 policy 槽位。
- 不再占用施法窗口。

错误照常返回给调用方。之后对这个 cast 再调这三个 API，返回 `ErrCastInputRejected`。

`Start` 如果在提交前就失败，返回 `(0, err)`，不留下任何排程工作。

## 停不下来的衍生物

衍生物指 minion、area、飞行物等由施法启动的对象。所有停止衍生物的地方都走同一个停止函数、同一套状态：

- 施法进入 failed 终态
- goto、`Cancel`、`Interrupt`、施法收尾
- 衍生物启动失败后的清理
- tick 驱动的到期和失效回收
- `RemoveProgram`
- `Shutdown`

### 宿主停止失败时

宿主的 `StopSpawn` 失败时，错误照常返回给这一次的调用方。如果调用方是 `Start`，它返回 `(cast ID, err)`，cast 留作 failed，ID 不会复用。

衍生物被标成 `stop_pending`。Runtime 不再推进它：不步进，不派发信号，不再跑回调。之后 Runtime 在后续 tick 按退避重试停止：

- 第一次重试在 `SpawnStopRetryBackoff` 个 tick 之后。
- 每失败一次，间隔翻倍，最多到 64 倍。
- 停止成功后，衍生物进入 `cancelled`。cast 不再被钉住，按 `CompletedCastLimit` 连同记录一起回收。

被拒绝的停止只在第一次请求时运行回调和区域离开信号。之后的重试只重发宿主停止，cancel 回调不会跑两遍。

几种特殊情况：

- 移交后的衍生物到期或失效，或者 lifecycle 实体消失时，宿主拒绝停止，衍生物同样转为 `stop_pending`。那一次的 `Advance` 返回错误。之后 Runtime 照常前进，不会卡住整个 Runtime 的 tick。
- `Shutdown` 和 `RemoveProgram` 停不下的衍生物也转为 `stop_pending`，并写进 checkpoint。这两个调用返回第一个错误。之后继续 `Advance`，或者 `Checkpoint` 后在新进程恢复再 `Advance`，Runtime 都会按原来的重试时刻接着停。
- 再调一次 `Shutdown` 或 `RemoveProgram`，会立即再请求一次停止。`Shutdown` 不在原地同步重试，因为 Runtime 按 tick 确定性推进，没有 ctx。
- 程序被移除后，它名下待停止的衍生物仍由 Runtime 重试。重试不执行程序代码。

### 重试耗尽与放弃

失败的重试达到 `SpawnStopRetryLimit` 次后，Runtime 不再自动重试。它计一次 `skill.spawn.stop_retry_exhausted.total`，写一条 Warn 日志，记录保留在 `RetentionStats().StopRetryExhaustedSpawns`。`Shutdown` 和 `RemoveProgram` 仍会再停一次。

待停止的条目最多 `MaxStopPendingSpawns` 条。超过上限时，最早一条已告警（重试耗尽）的条目改为 `abandoned`。没有已告警的条目，就取最早一条仍在重试的。已放弃的条目：

- 记录保留，不再重试，不再推进。
- 不钉住 cast，不占待停止和 owned 的名额。
- `Shutdown` 和 `RemoveProgram` 不再停它。
- 计一次 `skill.spawn.abandoned.total`，写一条 Error 日志，日志里点名 spawn、cast 和 owner。
- 客户端看到一次 `spawn_update` / `spawn_upsert`，status 是 `abandoned`。不发 `spawn_remove`，因为宿主那边可能还在运行它。宿主侧的清理要靠比赛结束或程序移除。

已放弃的记录最多 `MaxAbandonedSpawns` 条。超出时只在 `Advance` 末尾删最早的几条，计 `skill.spawn.abandoned_pruned.total` 并写 Warn 日志，这时 state mutation 才发 `spawn_remove`。两次 `Advance` 之间记录数可能暂时超过上限。其他调用的中途不会删记录，所以 `Shutdown` 和 `RemoveProgram` 遍历时记录不会消失。

### 相关选项和指标

下面是 `RuntimeOptions` 里的字段，填 0 或负数时取默认值：

| 字段 | 默认值 | 作用 |
| --- | --- | --- |
| `SpawnStopRetryBackoff` | 4 | 第一次重试前等待的 tick 数。每失败一次翻倍，最多 64 倍 |
| `SpawnStopRetryLimit` | 10 | 同一次停止的失败重试次数上限 |
| `MaxStopPendingSpawns` | 256 | `stop_pending` 记录数上限，超出时最早的转为 `abandoned` |
| `MaxAbandonedSpawns` | 1024 | `abandoned` 记录数上限，只在 `Advance` 末尾删除超出的部分 |

| 指标 | 什么时候计 | 日志 |
| --- | --- | --- |
| `skill.spawn.stop_retry_exhausted.total` | 重试次数达到 `SpawnStopRetryLimit` | Warn |
| `skill.spawn.abandoned.total` | 待停止条目超限，一条转为 `abandoned` | Error，点名 spawn、cast、owner |
| `skill.spawn.abandoned_pruned.total` | `Advance` 末尾删除超限的 `abandoned` 记录 | Warn |

### checkpoint 与恢复

待停止和已放弃的状态都写进 checkpoint。衍生物记录只存一份，恢复时按 `status` 和 `handed_off` 重新分区。当前的格式版本见 `RuntimeCheckpointVersion`。恢复后按原来的时刻继续重试。

### 客户端看到什么

state mutation 的顺序是：

1. 进入待停止：`spawn_upsert`，`status: stop_pending`。
2. 停掉后：`spawn_upsert`，`status: cancelled`。
3. cast 回收时：`spawn_remove`。

表现层在进入待停止时多一条 `spawn_update`（`SpawnStatus: stop_pending`），停掉时发 `spawn_stop`。待停止期间，presentation reset 仍带着这个衍生物，因为宿主侧还在。

重试次数和重试时刻不进同步状态，不会每次重试都发 mutation。

`OwnedSpawns` 只列 Runtime 仍在推进的衍生物。要看待停止的衍生物，用 `StateSnapshot().Spawns` 或 `RetentionStats()`。

## 让施法时间随攻速缩放

`cast_window` 的 windup 和 recovery 可以写成表达式，在运行时求值：

```json
{
  "cast_window": {
    "windup_ticks_expression": {"op": "scale_bp", "args": [10,
      {"read_attribute": {"entity": "$caster", "attribute": "attack_haste_bp", "snapshot": "current"}}]},
    "windup_ticks_min": 2,
    "windup_ticks_max": 10,
    "commit_tick": 2,
    "recovery_ticks": 3
  }
}
```

规则：

- 表达式和字面量只能二选一。同时写 `windup_ticks` 和表达式是编译错误。
- 表达式必须声明 `*_min` / `*_max` 边界，运行时结果会被**钳制**进边界。所以编译期按最坏情形做的检查始终成立，包括预算证明和 commit 先于 execute 的不变量 `commit_tick <= windup_ticks_min`。
- windup 表达式在窗口准备时采样一次。recovery 表达式在恢复阶段开始时采样一次，能看到执行后的状态。
- 表达式的量纲必须是 ticks。`scale_bp` 的第二个参数必须是 basis_points 量纲。

### 在 Host 里提供攻速属性

属性目录条目的类型和量纲用导出常量写。扩展编译环境后要重封 digest：

```go
environment := skill.DefaultCompileEnvironment()
environment.Gameplay.Attributes.Entries = append(environment.Gameplay.Attributes.Entries,
    skill.AttributeCatalogEntry{
        Handle: 40, Key: "attack_haste_bp",
        ValueType: skill.ValueKindInt, Quantity: skill.QuantityBasisPoints,
        Readable: true, Snapshots: []string{"current"}, ModifierOperations: []string{"add"},
        Minimum: 0, Maximum: 20000, Rounding: "toward_zero",
    })
environment.Digest = skill.AuthorityDigest(environment) // 重封，否则 ENVIRONMENT_INVALID
```

Host 的 `Read` 返回值用 `skill.AttributeRuntimeValue(catalog, handle, value)` 或 `skill.ResourceRuntimeValue(value)` 构造，量纲自动取自目录。

## 引用在哪里能读（求值上下文）

一个值写在定义的哪个位置，决定它在哪个**求值上下文**里求值，也决定它能读哪些引用。完整的表在 [`skill/eval_contexts.go`](../../gameplay/skill/eval_contexts.go)，每格一句语义。编译诊断会原样带出这句话，点名上下文和表项；有替代写法时会写“改用 …”。

写技能时记住这五行就够：

| 写在哪里 | 上下文 | 能读 | 不能读 |
| --- | --- | --- | --- |
| phase 流程与 effect result 分支、costs / sustain costs、windup / recovery 表达式、召唤效果（`summon`）的 `position` / 属性覆盖 / 参数、衍生物 numeric track 的初值 | `cast_flow` | `$input.*`、`$memory.*`、`$local.*`、`$caster`、`$primary_target`、`$ability.self`、`$cast.*`；快照 `cast_start` / `phase_start` | `$owner`、`$lifecycle_entity`、`$spawn`、`$event.*`；`spawn_start` |
| memory 默认值 | `memory_default` | `$input.*`、`$caster`、`$primary_target`、`$ability.self`、`$cast.*`（都是 Activate 时的值）；`cast_start` | 别的 `$memory`、`$local`；`phase_start` |
| 衍生物**每一步重新求值**的字段：area 选择、follow / tracking / carry 目标、path 点、orbit 锚点、parabola 目的地、没有绑定到衍生物数值属性的数值字段 | `spawn_step` | `$caster`、`$caster.position`、`$cast.mode` | 其余施法引用与衍生物引用；全部缓存快照 |
| 衍生物的 `on.*` 回调 | `spawn_callback` | `$owner`、`$owner.position`、`$lifecycle_entity`、`$spawn`、`$event.*`、回调自己的 `$local.*`；`spawn_start` | 施法的一切（`$input`、`$memory`、`$caster`、`$primary_target`、`$ability.self`、`$cast.*`）；`cast_start` / `phase_start` |
| 持久状态默认值 | `state_default` | 字面量、`$caster`、`$caster.position`、`$cast.mode` | 其余引用；全部缓存快照 |

为什么衍生物字段和状态默认值能读的这么少：

- 衍生物字段在启动那一步用施法求值，之后每一步用移交后的衍生物求值。所以只能读两边都求得出、而且值一样的引用。
- 状态默认值在读写这条状态的地方求值，可能是施法流程、衍生物字段或衍生物回调。所以只能读在这些地方都一样的引用。

### 衍生物字段与状态默认值里不能读施法引用

下面这些写法的值会随衍生物移交或读写位置悄悄变掉，所以编译期会拒绝：引用报 `INPUT_UNAVAILABLE`，快照报 `ATTRIBUTE_SNAPSHOT_INVALID`。按右列改写：

| 写法 | 若允许，运行时实际会得到的值 | 改成 |
| --- | --- | --- |
| 衍生物字段里的 `$primary_target`（例如 area 的 `from`） | 启动那一步是施法目标，之后每一步是衍生物的 lifecycle 实体 | 召唤效果的 `position` 在施法流程里求一次，用 `$input.target.position` 把 lifecycle 实体放到目标处，再在回调里以 `$lifecycle_entity` / `$event.target` 为准（例如 `on.tick` 里 `select` from `$lifecycle_entity` 代替 area 选择）。每一步跟随一个移动中的施法目标没有等价写法：移交后的衍生物不持有施法目标 |
| 衍生物字段里的 `$cast.charge_bp` / `$cast.release_reason` / `$cast.pulse_index` / `$cast.stock` / `$cast.max_stock` | 启动那一步是施法的值，之后是零值 | 衍生物 `numeric_tracks` 的初值（衍生物启动时用施法求一次，例如 `{"op":"scale_bp","args":[10,"$cast.charge_bp"]}`） |
| 衍生物字段里的 `$cast.elapsed_ticks` | 之后每一步是当前 tick | 衍生物自己的计时：numeric track 加回调里 `modify_spawn` 的 `over_ticks`，或回调里的 `$event.tick` / `$event.membership_ticks` |
| 衍生物字段里的 `$ability.self` | 之后 handle 为 0 | 在施法流程里读写技能状态 |
| 衍生物字段里的 `cast_start` / `phase_start` 读取 | 之后退化为 `current` | numeric track 的初值；要衍生物启动时的值，在回调里用 `spawn_start`；否则直接写 `current` |
| 状态默认值里的 `$primary_target`、`$ability.self`、`$cast.*`（`$cast.mode` 除外）、`cast_start` / `phase_start` 读取 | 在施法里读写时是施法的值，在衍生物回调 / 衍生物字段里读写时是 lifecycle 实体 / handle 0 / 零值 / `current` | 默认值用字面量或 `$caster`，在施法流程里用 `modify_state` 把同一个表达式的值写入（表达式类型就是状态类型，总能写进去）；快照也可以直接改成 `current` |
| memory 默认值里的 `phase_start` 读取 | Activate 时的值：memory 初始化早于第一个 phase，也早于 costs 与 windup，与 `cast_start` 读到的是同一个值 | `cast_start`（同一个值）；要 phase 开始时的值，就在 phase 流程里读 `phase_start` |

### costs / windup 的 phase_start、回调里的技能过滤与 $caster

下面三处的行为是固定的，写技能时按这个理解。

**costs / windup 里的 `phase_start`**。`phase_start` 是“最近一次进入的 phase 开始时”的值。costs 和 windup 表达式在进入第一个 phase 之前求值：非 charge 模式在 Activate 时，`refund_before_commit` 的 costs 在 commit 那一刻。那时还没有 phase 开始的值，所以读到的是求值那一刻的值，等同 `current`。

charge 模式的 costs 和 windup 在 release 时求值，那时已经在 phase 里，读到的是当前 phase 开始时的值。sustain costs 每个 pulse 求值一次，读到的也是当前 phase 开始时的值。要“施法开始时”的值，写 `cast_start`。

**衍生物回调里的 `self_ability` / `not_self_ability` 过滤**。移交后的衍生物没有技能句柄，回调里的技能选择拿 handle 0 比较。结果是 `self_ability` 永远不匹配，`not_self_ability` 匹配全部技能。要按“本技能”筛选，在施法流程里做。

**衍生物回调里的 `$caster`**。Runtime 其实求得出它，值等于衍生物的 owner，也就是同一个施法者。但编译期按表拒绝，统一写 `$owner`。`$caster.position` 同理写成 `$owner.position`。

### 衍生物、运动与 temporal 的固定行为

**area 的 `$event.enter_count` 恒为 1**。成员离开区域时，它的成员状态随即删除，这样轮换进出的成员不会无限占内存。再次进入时从 1 重新计数。所以在 enter、tick、leave 回调里读到的都是 1，它不是累计进入次数。要累计某个实体的进入次数，在回调里用持久状态自己记。

**`max_reflects: N` 实际反弹 N−1 次**。N 是碰撞预算，不是反弹次数。每次碰撞消耗 1。预算没用完时，翻转方向、发 transition、继续飞。第 N 次碰撞同样翻转方向、发 transition，然后在同一 tick 结束运动。所以 `max_reflects: 1` 是“碰到就结束”，想弹 k 次再结束就写 `k+1`。`max_pierces: N` 同理：穿过前 N−1 个，第 N 次碰撞时结束。

**Host 拿到的 numeric 快照与运动实际取值不同源**。`SpawnStepCommand.Numeric` 里，被 numeric track 绑定到衍生物数值属性的字段，报告的是衍生物当前值。没有绑定的字段，报告的是衍生物启动时求一次的值。而运动每一步按 `spawn_step` 上下文重新求值表达式。所以速度这类字段写成随时间变化的表达式时，Host 在快照里看到的速度可能和实际位移用的速度不同。

parabola 的 speed、tracking 的转向速率、boomerang 的回程速度、碰撞力，在快照里的基值恒为 0，由 Host 自己管理。Host 需要“这一步实际用的值”时，让技能用 numeric track 绑定该字段，或者从运动步骤命令本身取位置和位移。不要依赖未绑定字段的快照。

**restore 的 `on_blocked` 与 profile 策略冲突时必然失败**。参考宿主 `MemoryHost` 的 temporal restore 里，`on_blocked` 为空时用快照 profile 的 `BlockedPositionPolicy`。写了 `on_blocked` 而且和 profile 不同，恢复返回预期失败 `policy_rejected`，走 `result.failure`，不会用 `on_blocked` 覆盖 profile。

编译期只检查取值是否合法。token 可以经持久状态跨施法传递，profile 在编译期不一定可知。所以 `on_blocked` 实际只是“与 profile 一致”的断言：一般不写，要写就写成和 profile 相同的值。自己实现 temporal 的 Host 应该保持同样的行为。

**`spawn_start` 读取的实体按启动时的事件求值**。衍生物回调里 `read_attribute` 写 `snapshot: "spawn_start"` 时，整个读取在衍生物启动那一刻求值，包括 `entity`。那时的 `$event` 是启动事件，`$event.target` 是 lifecycle 实体，而不是每次回调的事件。

所以 `{"entity":"$event.target","snapshot":"spawn_start"}` 读到的是 lifecycle 实体启动时的值，不是本次回调目标的值。这和 `cast_start` “整个读取在采样点求值”的规则一致。要按回调目标读，用 `snapshot: "current"`。

### minion 衍生物字段与 result 分支启动衍生物

**minion 衍生物不写 `duration_ticks`**。minion 衍生物（`kind: "minion"`）的寿命就是召唤效果的 `duration_ticks`，编译期要求它为正。衍生物自己的 `duration_ticks` 不会被读取。在 minion 上写非 0 的 `duration_ticks` 会报 `MOTION_INVALID`。`area`、`interval_ticks`、`emit_leave_on_stop` 同样会被拒绝，因为 minion 不做成员检测。删掉这几个字段即可，行为不变。

**result 分支里可以启动不带回调的衍生物**。effect result 分支和 status 实例选择的消费流程不能挂起，也就是不能用 `wait` 和带 `interval_ticks` 的 `repeat`。它们也不能启动带 `on` 回调的衍生物。召唤效果加上不带 `on` 的衍生物可以编译，执行时照常启动。诊断文案是 “cannot suspend (wait, repeat with interval_ticks) or start a spawn with on callbacks”。

## combat：零依赖的战斗数学

`combat` 包是可复用的确定性战斗数学，没有外部依赖：

| 类型 / 函数 | 作用 |
| --- | --- |
| `AttributeSet` | base 加修饰器。flat 求和，rateBP 加性求和。`Grant` / `Revoke` 完全可逆，结果与授予顺序无关 |
| `BuffContainer` | 叠层策略有 refresh、extend、ignore、independent，independent 每次应用都是独立计时的新实例。支持驱散标签、免疫标签、韧性减时（`SetTenacityBP`）、`MaxDurationTicks` 时长上限（在韧性缩放之后钳制）。`LinkAttributes` 让 buff 修饰器自动物化为属性授予 |
| `ResolveDamage` | twelve_stage_v1 十二段伤害管线：命中回避 → 抗性穿透 → 元素 / 增伤 / 减伤 BP → 暴击 → 上下限 → 护盾吸收 → 死亡防护钩子 → 吸血。随机性外置，闪避、暴击等以预掷事实传入。所有 BP 段夹取非负 |
| `ChanceRoll` / `RollValue` | 确定性掷点，产生伤害管线要的预掷事实，见[确定性掷点](#确定性掷点暴击闪避概率--事实) |

skill 的 `MemoryHost` 直接运行在这份代码上，参考实现和生产实现共享同一份数学。

属性修饰的聚合用精确的整数桶，撤销可逆，与施加顺序无关。Current 进入定点公式时会钳位。

buff 的持续时间写 0 表示永久。对永久实例做 refresh，不会变成 1 tick。重新施加永久规格时，清除旧的到期时间，层数按新上限钳位。

### buff 和 skill status 的分工

skill 的 status 是技能程序看得到的世界目录语义，是选择器过滤和 combat hook 的载体，由 Host 拥有。`combat.BuffContainer` 是宿主实体上的属性和时效容器。

典型的宿主用 status 承载技能系统语义，用 BuffContainer 承载数值聚合，两者在 Host 的 `Apply(StatusCommand)` 实现里桥接。`combatcomponent.StatusBridge` 就是现成的桥，见下一节。

### 从 AttributeSet 投影到 Combatant

伤害管线读的是 `Combatant` 的平铺字段，而 buff 和属性修饰只改 `AttributeSet`，两者之间要有一个投影。自己持有 `AttributeSet` 和 `Combatant` 的宿主可以用 `Observe` 回调投影。用 `combatcomponent` 的宿主用组件的投影入口，见[属性投影](#属性投影)。

## 用 StatusBridge 把 status 命令落到 combat 容器

`combatcomponent.StatusBridge` 把 skill 的 status 域效果命令落到 combat 容器上，包括 `StatusCommand`、`RemoveStatusCommand`、`DispelStatusCommand`、`AttributeModifierCommand`。有了它，status 和 buff 不需要各自实现一套状态系统。

映射规则：

- catalog 里的 `StatusCatalogEntry` 驱动映射。`MaxStacks`、`RefreshPolicy`（refresh / extend / ignore / replace）、`DispelCategory`（作为驱散 Tag）、`TenacityPolicy: scale_duration`、`MaximumDurationTicks`、`AttributeModifiers` 全部翻译成 `combat.BuffSpec`。
- 免疫标签是世界事实，用 `HasGameplayTag` 回调判定。回调为 nil 时关闭这项检查。
- `AttributeModifierCommand` 用保留的 BuffID（`AttributeModifierBuffID`）加 `BuffIndependent` 策略应用。每条命令独立计时，和 MemoryHost 的逐条 modifier 实例语义一致。
- 事件词表和 MemoryHost 相同：`status_applied`、`status_immune`、`status_removed`、`status_dispelled`、`attribute_modifier_applied`。proc 过滤器在两边行为一致。
- 桥的时长以 `StatusBridge.CurrentTick` 为起点，接法见[推进 buff 到期](#推进-buff-到期)。

### 接进 HostAdapter

把桥挂到 `HostAdapter.Status` 字段后，`HostAdapter.Apply` 会自动把 status 域命令转给桥。`ResourceCommand` 也由 adapter 落到映射的属性上，语义和 MemoryHost 相同：spend 原子校验，no-op 不推进 revision。

### 实例句柄操作

`ModifyStatusInstanceCommand` 也由桥处理，包括偷取、转移、复制，以及层数和时长编辑。授权矩阵和操作门控照搬 MemoryHost：SourceOwnership、Dispellable、Copyable / Transferable / Stealable、DurationOperations 白名单、MaximumDurationTicks 钳制。

**实例寻址契约：`StatusInstanceRef` 的 opaque id 就是 `combat.BuffInstanceID`。** 宿主在 `Select` 返回 status 实例时，用 `skill.NewStatusInstanceID(uint64(instance.Instance))` 发放句柄。

护盾类 status 的盾值搬移不在桥内处理。护盾池在 `Combatant.Shield`，由宿主的 damage / shield 面管理。

### mul_bp 的叠加方式和 MemoryHost 不同

`mul_bp` 修饰在桥和 AttributeSet 里按**基点增量加性叠加**：两个 ×1.2 等于 +40%。这样顺序无关，事务回滚可以精确逆转。MemoryHost 用的是乘性链，两个 ×1.2 等于 +44%。一个游戏只选一种宿主语义，并保持一致。

## Runtime 不在事务里

`skill.Runtime` 的状态**不进** Nest 事务。这是“事务内会改的状态一律进 DAO”这条规则的明确例外。Runtime 是自带锁、调度器和投递缓冲的独立执行引擎。逐笔事务做 checkpoint，或者把它拆成 DAO 字段，代价都远大于收益。

**警告：** 在 nest handler 里推进 Runtime（`Start`、`Activate`、`Advance`、`Cancel`、`Release`、`ActivatePassive` 等）之后，如果 handler 失败或提交被拒，DAO 会回滚，Runtime 不会回退：

| 回退 | 不回退 |
| --- | --- |
| 经 `HostAdapter` / `StatusBridge` 改的战斗 DAO：法力等资源（`PayCosts`）、血量、护盾、属性修饰、buff | 冷却与全局冷却（commit 时写入）、ammo 库存与充能排程、cast 状态与排程任务、owned 衍生物、ability 状态覆盖、proc 账本与同根事件计数、state mutation 流与 presentation 缓冲、Runtime 观察到的 revision；业务 `RevisionSource.CommitEffect` 推进的 revision 与追加的事件 |

典型后果是“法力已回滚，技能已进冷却”。框架不做补偿，业务按这个前提设计：

1. **先校验，后推进。** 会让 handler 返回 error 的业务检查全部放在调用 Runtime 之前，比如目标归属、背包、等级、业务冷却。调用 Runtime 之后，handler 不再因业务原因失败。
2. **扣费交给 Runtime 的提交路径。** 技能的 costs 由 Runtime 在 commit 时经 `Host.PayCosts` 原子支付，顺序是“支付 → ammo 扣减 → 冷却”（`runtime_cast_window.go` 的 `commitCast`）。支付失败时 cast 不提交，冷却和 ammo 不动；启动阶段失败的 cast 直接删除。不要在 Runtime 之外先手工扣法力再施法。
3. **失败用 Runtime 自己的终态表达。** Host 命令的“预期失败”（目标无效、被免疫等）返回带失败结果的 `EffectResult`，走定义里的 `result.failure` 分支。Host 返回 error 时，Runtime 把 cast 记为 `CastFailed`（`failCastLocked`），冷却按已提交处理。这两种情况下，DAO 和 Runtime 对“这次施法发生过、结果如何”的看法一致，不需要靠 handler 失败来表达。
4. **提交被拒或结果未知**（WAL 或 Remote 拒绝）只能由业务处理。必须严格一致的玩法有两种做法：
   - 提交确认后再推进 Runtime。handler 外的 `HostAdapter` 每条命令走 `RunDetachedTransaction`，命令之间不原子。
   - 失败时用 `Checkpoint` / `RestoreRuntime` 恢复。这是全量序列化，成本高，而且投递缓冲不进 checkpoint。

   业务的 `RevisionSource` 如果把事件写进需要和 DAO 一致的流，应该在提交确认后再发布。

### glsvet 的组件字段提示

glsvet 的组件字段写提示只看组件方法里的 undo 登记和组件自身字段的写。Runtime 不是组件，不会命中这条提示，不需要豁免。

`CombatComponent` 的字段只有 DAO 句柄和投影函数（`ProjectAttributes` 装上的行为），两者都不会触发提示。自己写组件时，事务会改的状态放进 DAO，确实是缓存的字段标 `//roost:cache`。

## 确定性掷点（暴击/闪避概率 → 事实）

伤害管线只接受预掷事实（`Dodge`、`ForceCritical` 等）。`combat.ChanceRoll` 和 `combat.RollValue` 是产生这些事实的标准方式：

```go
// 同一 key + purpose + 坐标永远得到同一结果——副本与回放位一致。
crit := combat.ChanceRoll(matchSeed, "crit", critChanceBP,
    uint64(event.RootEventID), uint64(event.EventID), uint64(event.EffectIndex), uint64(target))
```

坐标推荐取效果命令 Event 上的 `RootEventID`、`EventID`、`EffectIndex`，再加上目标实体。这样每个伤害实例独立掷点，而且可以复现。不同的 purpose（"crit"、"dodge"）在同一坐标下相互独立。

`ChanceRoll` 只返回一个确定性的布尔值，不会替 Host 把结果注入本次伤害。`HostAdapter` 也不提供每次伤害的概率注入器。注入方式见[限制](#限制)里关于 Dodge / ForceCritical 的那一条。

## combatcomponent：接入 roost-core

`combatcomponent` 把 combat 电池接入 roost-core 的实体模型：

| 类型 | 作用 |
| --- | --- |
| `CombatDao` | 持有全部战斗状态。实现 `entity.DaoInterface`、`dataengine.Tracker` 契约、`entity.PersistedDaoLoader`（BSON 加 schema 版本）和 nest 状态回滚接口。undo 策略下由 DAO 自己按字段掩码（vitals / attributes / buffs）登记逆操作并标脏，和生成 DAO 的 setter 同形 |
| `CombatComponent` | 只持有 DAO，全部 mutator 经 DAO 改状态，自己不登记 undo，回滚统一走 DAO。handler 失败或提交被拒后，两种回滚策略下实体字节一致 |
| `HostAdapter` | 业务 Host 可以委托的战斗面，见下文 |

Nest 回滚只撤回 DAO，`skill.Runtime` 自己的状态不回退，见[Runtime 不在事务里](#runtime-不在事务里)。

### HostAdapter 负责什么

`HostAdapter` 自己不实现完整的 `skill.Host`。它的 `Apply` / `Read` 返回 handled，供业务路由。它负责：

- damage、heal、shield 命令
- attribute 和 resource 读取
- 原子的 `PayCosts`

事件词表和 MemoryHost 一致（`damage_resolved`、`combat_hook_*`、`shield_absorbed` 等），proc 过滤器在两种宿主上行为相同。`Select`、`StepSpawn`、空间查询、召唤物仍由业务 Host 实现。

`HostAdapter.HostCapabilities()` 声明它负责的那部分 Host 能力表：Catalog 里可读的属性、`ResourceAttribute` 映射到的资源、四种资源 operation；接了 `Status` 之后再加上 add 和 mul_bp 修正。业务把自己负责的部分（衍生物 kind、motion 步骤、召唤物）用 `skill.MergeHostCapabilities` 合进来一起声明。

读取 Catalog 外或不可读的属性，返回 `skill.ErrHostCapabilityMissing`。

资源和属性的读取口径不同：

- `ResourceRead`、`PayCosts`、`ResourceCommand` 都把映射属性的 base 当作可支付的资源池。
- `AttributeRead` 读的是包含 buff 的 Current。
- 所以资源修饰不会凭空制造可消费的余额。

### 属性投影

组件提供投影入口，投影逻辑由业务写。

**警告：** 没有投影时，经 `StatusBridge` / `ApplyBuff` 加的护甲等修饰只对 `HostAdapter.Read`（属性读取）可见。伤害管线读的 `Combatant.Armor` 不变，buff 对伤害没有效果。

业务写一个函数说明“哪个属性写到哪个伤害字段”，构造组件后装一次：

```go
const (
    attrArmor      combat.AttributeID = 1
    attrMagicResist combat.AttributeID = 2
    attrDamageTaken combat.AttributeID = 3 // 基点，10000 = 100%
)

func projectCombat(attribute func(combat.AttributeID) int64, c *combat.Combatant) {
    c.Armor = attribute(attrArmor)
    c.MagicResistance = attribute(attrMagicResist)
    c.DamageTakenBP = attribute(attrDamageTaken)
}

// 实体工厂里：
component := combatcomponent.NewCombatComponent(dao)
component.ProjectAttributes(projectCombat)
```

**什么时候投影。** 装上时投影一次。实体建好时投影一次，包括新建和从存储加载（`OnInitFinish`）。之后每个改属性来源的 mutator 末尾，在同一事务里再投影一次。这些 mutator 是 `InitCombatant`、`SetAttributeBase` / `SetAttributeBounds`、`ApplyBuff`、`RemoveBuff`、`SetBuffStacks`、`AdoptBuff`、`DispelBuffs`、`TickBuffs`，以及经它们落地的 `StatusBridge` 命令和资源命令。所以伤害读到的字段总是当前属性的结果。

**回滚。** 投影写的是 DAO 的 vitals（`FieldVitals`），和源字段在同一笔逆操作或快照里。handler 失败或提交被拒时，投影结果随 DAO 回到事务开始时的值，业务不需要写回滚代码。加载和构造时不在事务里，投影直接写内存，不产生持久写。投影结果与现值相同时什么都不做。

**投影函数的约束。** 它必须是纯函数：只读传入的属性，只写由属性决定的字段，比如 Armor、MagicResistance、Penetration、各个 `*BP`、`MaxHealth`。不要改 `Health`、`Shield`、`Alive` 这类战斗过程状态。被投影的字段以投影为准，`InitCombatant` 里给的值会被覆盖。

完整的可运行示例在 `gameplay/skill/examples/statusbridge`：破甲 status 让护甲从 40 降到 20，伤害随之变化，驱散后恢复。

### 推进 buff 到期

buff 到期的规则写在 `CombatComponent.DriveBuffs` 里，和具体的驱动方式无关：

- 有限时 buff 或 `Periodic` 时叫醒驱动。
- 每一步先 `TickBuffs(这一步的 tick)`，再 `OnStep`。
- buff 清空后让驱动睡眠。
- 加载后的第一步清掉停服期间到期的记录。

驱动经 `skill.Driver` 接口接进来。按实体所在的位置选一种：

| 场景 | 接法 |
| --- | --- |
| 快池上的实体 | 用心跳驱动 `CombatComponent.AttachBeat(BeatConfig{Host, Clock, ...})`。有工作时挂心跳，每拍一步，清空后停 |
| 房间自己的定步长循环 | 直接 `DriveBuffs`，每帧调 `StepBuffsToTick(帧 tick)` |

`StatusBridge.CurrentTick` 的类型为 `func() skill.Tick`，而 `CombatComponent.CurrentTick()` 返回 `int64`，接线时用显式转换包装：

```go
bridge.CurrentTick = func() skill.Tick { return skill.Tick(comp.CurrentTick()) }
```

这样状态时长与驱动的到期判定共用同一个 `skill.TickClock`。

`TickBuffs(now)` 仍是推进一步的原语，但驱动不直接调它。`Runtime.Advance` 不会扫描其他 DAO。Runtime 自己由 `skill.Stepper` 推进，心跳驱动是 `combatcomponent.NewRuntimeBeat`。

过期产生的持久脏位和 Sync 脏位跟随这一步的事务提交。

## 限制

- handler 失败或提交被拒后，DAO 会回滚，冷却、cast、衍生物等 Runtime 状态保持不变。业务按 [Runtime 不在事务里](#runtime-不在事务里) 一节的四条规则设计。
- 投递缓冲（trace、表现和状态变更队列）不进 checkpoint。用 `Checkpoint` / `RestoreRuntime` 回退 Runtime 时，这些队列在恢复后重新建立，不带原来的内容。
- 已放弃的衍生物可能还在宿主侧运行。Runtime 不再停它，也不发 `spawn_remove`，宿主要在比赛结束或程序移除时自己清理。
- 衍生物不能每一步跟随移动中的施法目标。移交后的衍生物不持有施法目标，没有等价写法。
- `mul_bp` 在桥和 MemoryHost 上算法不同：桥是加性叠加，MemoryHost 是乘性链。一个游戏只用一种宿主。
- StatusBridge 不搬移护盾值。偷取、转移、复制护盾类 status 时，盾值要由宿主的 damage / shield 面自己处理。
- Combatant 的 Dodge / ForceCritical 是持久 vitals，写一次会影响后续全部伤害。业务要按每个伤害坐标重新计算：在本次结算结束后恢复临时事实，或者用本次调用专属的 `combat.Hooks` 实现暴击覆盖。恢复 ForceCritical 时要读结算后的 vitals，避免覆盖吸血等变化，statusbridge 示例就是这么做的。
- state 回滚只覆盖已声明、并被 Nest 捕获的实体。伤害来源（包括吸血）、目标、copy / transfer 的目的实体，都要通过 RequestMulti 的目标或 Cast 动态纳入事务。Resolver 只返回已经持锁的对象，不是随意获取跨实体对象的入口。绕开这条约束拿到的 DAO，框架不保证 state 回滚。
