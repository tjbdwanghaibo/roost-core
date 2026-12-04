# Skill 实现阅读手册

这篇带你从一份 JSON 技能定义出发，顺着真实调用链读到确定性的世界交互。要修改 `gameplay/skill` 包、接入新的 Host，或者定位技能相关的问题时读它。

先读 [Skill 的职责与例子](../gameplay/combat-and-space.md)。DAO、事务、Host 这些概念不熟的话，从[入门手册](../getting-started/quickstart.md)开始。

包里有大量 `wire_*`、`ir_*`、`program_*` 文件。不用一开始就逐个看，按下面的路线读就行。

## 1. 分层结构

Skill 是一个受限的、可验证的技能 DSL。它不直接执行 JSON，每次执行都要经过这几层：

```text
Skill JSON
  -> Parse（严格 Wire 定义）
  -> Compile（IR、静态证明、诊断）
  -> Lower（不可变 Program）
  -> Runtime（确定性调度）
  -> Host（唯一允许读写世界的接口）
```

外部系统按需求走对应的入口，不要绕过分层：

| 需求 | 入口 | 不要这样做 |
| --- | --- | --- |
| 接收技能 JSON | `Parse` | 直接反序列化到运行时 Program |
| 构建可执行技能 | `Compile` | 在 Runtime 内解释 JSON 或字符串键 |
| 执行主动技能 | `Runtime.Activate` | 直接调用 Host 写世界 |
| 执行被动技能 | `Runtime.ActivatePassive` | 把被动技能当主动技能施放 |
| 给 UI 或组合系统提供信息 | `Inspect*` | 访问 Program 私有执行字段 |
| 修改游戏世界 | `Host` 的查询和命令接口 | 在编译器或 Inspector 里修改世界 |

每层各管一件事。解析层保证输入是封闭的。编译器保证定义可执行而且有界。Runtime 只消费已经证明过的 Program，世界的权威性交给 Host。

## 2. 阅读路线

整条路线大约 3～5 小时，分三轮。

### 走一遍最小施放（30 分钟）

从 [simple_damage.json](../../gameplay/skill/testdata/simple_damage.json) 开始。这个技能只做一件事：输入目标，对目标造成物理伤害，然后结束。

按这个顺序跳转：

1. [parse.go](../../gameplay/skill/parse.go) 的 `Parse`：确认 schema、严格对象解码和顶层定义。
2. [lower.go](../../gameplay/skill/lower.go) 的 `Compile`：公开的编译入口。
3. [runtime.go](../../gameplay/skill/runtime.go) 的 `NewRuntime`、`Activate` 和 `startLocked`：Cast 是怎么创建的。
4. [executor.go](../../gameplay/skill/executor.go)：一个 Program operation 怎么执行。
5. [memory_host_effect.go](../../gameplay/skill/memory_host_effect.go)：以 `MemoryHost` 为例，看伤害怎么真正提交。
6. [acceptance_test.go](../../gameplay/skill/acceptance_test.go)：这个测试把 fixture 走完 Parse → Compile → Inspect → Activate → Advance → 终态检查。

读完这一轮，你应该能回答三个问题：

- 伤害量在什么时候从 JSON 变成强类型值？
- 为什么 Runtime 不需要再解析 `"physical"`？
- 为什么世界写入最终只发生在 Host？

### 看编译器怎么拒绝不安全的定义（60 分钟）

读 [compile.go](../../gameplay/skill/compile.go)。`compileToArtifactsInternal` 列出的 Pass 顺序就是编译语义的目录：

| 顺序 | Pass | 做什么 |
| --- | --- | --- |
| 1 | `normalize` | 把 Wire Definition 转成封闭 IR，并记录源路径 |
| 2 | `shape` | 校验 Flow、Effect、Select、Spawn 的基本结构 |
| 3 | `authority_capability` | 把属性、资源、状态、模板、标签等字符串解析成 `CompileEnvironment` 提供的权威 Handle，并验证能力目录 |
| 4 | `gameplay_tags`、`input_state`、`temporal` | 验证标签类别、施放输入、Persistent/Shared State 和时间快照 |
| 5 | `type_snapshot`、`effect_result_scope` | 检查值类型、单位和快照点，以及 Effect Result 的作用域和字段 |
| 6 | `graph`、`memory`、`lifetime_ownership` | 证明 phase 和 flow 可达、Memory 已初始化、生命周期和拥有关系有界 |
| 7 | `motion`、`event_proc`、`identity_random`、`budget` | 限制过程运动、被动递归、身份和随机位点，以及最坏执行预算 |
| 8 | `visual` | 验证表现资产只引用目录里允许的类别和主题 |
| 9 | `lower` | 只标记全部静态证明已完成。真正的 Program lowering 在公开的 `Compile` 里发生 |

这些 Pass 不能随意调换顺序。后面的 Pass 假定前面的已经把名称、类型和作用域收窄了。比如 `motion` 依赖已解析的能力和类型信息，`budget` 依赖图和过程调用边界。

#### 引用在哪里能读

每个位置能读哪些引用，统一登记在 [eval_contexts.go](../../gameplay/skill/eval_contexts.go) 的求值上下文表里，不在各个 Pass 里各写一份。

这张表的一个维度是求值位置：施法流程、memory 默认值、cast_start / phase_start / spawn_start 采样、衍生物（Spawn）的每一步、衍生物回调、状态默认值等。另一个维度是引用：`$input.*`、`$memory.*`、`$local.*`、`$caster`、`$cast.*`、`$owner`、`$event.*` 等。

- `type_snapshot` 按这张表生成每个位点的作用域。
- Runtime 求值时查同一张表。表外的引用报 `ErrReferenceOutOfContext`。
- 每个格子只有“可用”和“不可用”两种。值会随衍生物移交或读写位置变化的格子一律不可用。
- 不可用的格子写明原因和“改用 …”，诊断会原样带出这段说明。

给定义加新的值位点或新的求值上下文时，先改这张表。`eval_context_test.go` 会要求每个格子都补正例和反例，引用表和快照点表都逐格检查。

写技能的人该怎么改写引用，见[施法语义](skill-casting-and-combat.md)里“引用在哪里能读（求值上下文）”一节。

#### 配合阅读

- `compile_*_test.go`：静态拒绝用例。
- [compile_environment.go](../../gameplay/skill/compile_environment.go)：默认目录和限制。
- [canonical_definition.go](../../gameplay/skill/canonical_definition.go)：源定义的稳定摘要。
- [diagnostic.go](../../gameplay/skill/diagnostic.go)：诊断代码和稳定排序约定。

练习：把 `simple_damage.json` 的 `damage_type` 改成不存在的键，再跑对应测试或验收测试。你会看到诊断产生在 authority/capability 这一层，而不是在运行时。

### 从 IR 到 Program（40 分钟）

Wire 层和 IR 层回答“用户写了什么”。Program 层回答“Runtime 只按索引就能执行什么”。

按这个顺序读：

1. `wire_*.go`：JSON 允许的封闭语法。重点看 `wire_definition.go`、`wire_flow.go`、`wire_effect.go`、`wire_input.go`。
2. `ir*.go` 和 `compile_normalize.go`：标准化之后的强类型中间表示。
3. [lower.go](../../gameplay/skill/lower.go)：把名称解析成 Handle、MemoryIndex、LocalIndex、OperationIndex，并收集 snapshots、random sites、event plans。
4. `program_*.go`：Program 内部的执行指令和索引布局。
5. [inspect.go](../../gameplay/skill/inspect.go)：外部消费者唯一应该使用的 Program 观察面。

关键不变量：Program 是编译结果，Runtime 不重新解析 DSL 字段，也不回头查源 JSON。所有可变状态都属于 cast、scheduler 或 Host。Program 本身是跨施放共享的只读计划。

## 3. Runtime：把 Program 变成确定性行为

Runtime 的核心类型在 [runtime.go](../../gameplay/skill/runtime.go)：

| 类型 | 内容 |
| --- | --- |
| `RuntimeOptions` | 匹配种子、任务和 trace 限制等运行时配置 |
| `CastInput` | 主动施放输入的统一载体 |
| `castInstance` | 每次施放自己的 phase、memory、可见 world revision 和状态 |
| `Runtime` | casts、cooldown、scheduler、被动事件账本和 trace 缓冲 |

一次主动施放的时间线：

```text
Activate
  -> Start / startLocked
  -> 输入标准化与 Cast Window 准备
  -> 进入当前 phase 的 enter flow
  -> executor 执行 operation，必要时向 scheduler 注册后续任务
  -> Advance(tick) 以稳定顺序消费到期任务
  -> Finish / Cancel / Release，清理 spawn 和 cast 状态
```

重点文件：

| 文件 | 内容 |
| --- | --- |
| `runtime_input.go` | 位置、目标、双点、拖拽、路径输入的运行时校验和归一化 |
| [runtime_cast_window.go](../../gameplay/skill/runtime_cast_window.go) | windup、commit、recovery、`Cancel` 和 `Release` |
| [scheduler.go](../../gameplay/skill/scheduler.go) | `Advance`、稳定排序和任务执行 |
| `runtime_dispatch.go`、`runtime_event.go` | phase 事件和 spawn 信号怎么进入 flow |
| [runtime_proc.go](../../gameplay/skill/runtime_proc.go) | `ActivatePassive`，以及递归和同根事件保护 |
| `runtime_state.go`、`runtime_ability.go`、`runtime_temporal.go` | 状态、能力控制、快照等专用操作的运行时桥接 |

### 主动技能和被动技能

主动技能从 `Activate(program, CastInput)` 开始。

被动技能没有用户施放输入。它由事件驱动：调用 `ActivatePassive(program, EventContext)` 入队，再由 `Advance` 执行。

fixture 验收也按这个区分。被动 fixture 用 `ActivatePassive`，并给出事件根、owner、source、target，需要时再给 `Result: "kill"`。只有主动 fixture 才检查 Cast 的终态。新增被动 fixture 时最容易漏掉这一点。

## 4. Host：世界权威边界

`Host` 是 Runtime 和游戏世界之间的正式边界，不是只给测试用的替身接口。Runtime 通过它：

- 读取属性、位置和实体信息；
- 执行选择查询；
- 支付成本；
- 提交伤害、治疗、状态、生成、移动等 Effect；
- 推进和停止 Spawn；
- 读写持久或共享 State；
- 读取事件流和世界 revision。

先读 [host.go](../../gameplay/skill/host.go)，再读 `host_*.go` 里的命令和结果类型，最后读 `memory_host*.go`。`MemoryHost` 是可重复的参考实现和测试世界。

World revision 是关键防线。Runtime 的 query 和 command 会带上期望的 revision，Host 负责拒绝已经失效的读取或提交。所以不要缓存 Host 返回的可变对象，再在后面的 tick 里当它仍然有效。

### Host 能力表

**Host 能力表**是 Host 用 `HostCapabilityProvider` 声明的、它能读或支持的取值：属性、资源、衍生物 kind、motion 步骤、只交给 Host 的数值字段、资源和修正 operation、召唤物。编译环境的 `Host` 段和它对齐。

编译器、Runtime 和 Host 三处各管一件事：

- 编译器（`compile_host_capability.go`）从 IR 收集需求，只通过 `HostCapabilityTableOf` 读表，表外的需求报 `HOST_CAPABILITY_MISSING`。需求排序去重后写进 `Program.hostRequirements`。新增会向 Host 要新取值的 DSL 构造时，在这里加收集逻辑，并在 `hostCapabilityColumns` 加列。封闭集合只登记在那里。
- Runtime（`runtime_host_capability.go`）在 Program 第一次使用时，核对它的需求都在 Host 的表里。
- Host 对表外的属性和资源报错。`CheckHostCapabilities` 按声明逐项调用 Host。

能力表是 `skill.Host` 接口的一部分（`HostCapabilities()`），每个 Host 都必须声明。代码里没有“没实现就跳过”的分支。空表表示什么都不支持。

包装别的 Host 的类型要转发被包装者的表，不要自己另写一份。`RecordingHost` 和 `ReplayHost` 就是这样做的。

现有 Host 的声明：

| Host | 声明的能力 |
| --- | --- |
| `MemoryHost` | 全部能力。属性和资源两列取配置的 catalog |
| `combatcomponent.HostAdapter` | 战斗部分：可读属性、有映射的资源、资源 operation。接了 `StatusBridge` 再加修正 |
| 业务自己的部分 | 运动、衍生物、召唤物由业务声明，再用 `MergeHostCapabilities` 合并 |

改这部分代码时，下面这些测试会先失败：

| 测试 | 检查什么 |
| --- | --- |
| `TestNoHostCapabilitySkipBranch` | skill 源码里不再对 `HostCapabilityProvider` 做类型断言 |
| `TestRuntimeAsksHostOnlyForCompiledRequirements` | Runtime 发给 Host 的取值都在编译出的需求里。改 Runtime 向 Host 发的内容时它会先失败 |
| `TestCompilerConsultsTheTableForEveryRequirement` | 编译器对每项需求都查表 |
| `TestCompilerReadsHostCapabilitiesOnlyThroughTheTable` | 编译器只通过能力表读取 Host 能力 |
| `TestHostOnlySpawnNumericFieldsMatchRuntime` | 只交给 Host 的衍生物数值字段和 Runtime 一致 |

### 停止衍生物与重试

**警告：`StopSpawn` 必须幂等。** 停一个已经停掉的、或者 Host 不认识的衍生物，要成功返回，不能产生第二次副作用。`MemoryHost` 的做法是返回当前 revision，不发事件。只有衍生物在世界里确实还在运行时，才返回错误。

原因是 Runtime 会重试失败的停止。停止入口是统一的：施法失败或施法里的停止、衍生物启动失败的清理、tick 驱动的回收、`RemoveProgram`、`Shutdown`。不管从哪个入口进来，Host 停止失败时，Runtime 都把衍生物标成 `stop_pending`，之后的 tick 按退避重试同一个停止。Host 实际停掉了却报失败的，会再收到一次停止。

重试的规则：

- 回调和区域离开信号只在第一次停止请求时执行，重试只调 `StopSpawn`。
- `Shutdown` 和 `RemoveProgram` 对待停止的衍生物会立即再停一次。
- `Shutdown` 停不下的衍生物同样留成 `stop_pending`，并写进 checkpoint。Host 要准备好在 `Shutdown` 之后，也就是继续推进或恢复之后，再收到这些停止。
- 重试次数到 `SpawnStopRetryLimit` 后，Runtime 不再自动重试，计 `skill.spawn.stop_retry_exhausted.total` 并写一条 Warn 日志，记录保留。
- 待停止条目超过 `MaxStopPendingSpawns` 时，最早的已告警条目改为 `abandoned`。没有已告警的，就取最早仍在重试的那条。
- `abandoned` 的衍生物 Runtime 不再重试，也不再请求停止，`Shutdown` 和 `RemoveProgram` 也不再停它。这时计 `skill.spawn.abandoned.total` 并写 Error 日志。Host 要靠比赛结束或程序移除（`RemoveOwnedEntitiesForMatchEnd` / `ByProgram`，照常调用），或者自己的清理来收掉这类衍生物。
- `abandoned` 记录会一直保留。只有在 `Advance` 末尾超出 `MaxAbandonedSpawns` 时，才删掉最早的几条，计 `skill.spawn.abandoned_pruned.total`。

相关的 `RuntimeOptions`：

| 字段 | 默认值 | 含义 |
| --- | --- | --- |
| `SpawnStopRetryBackoff` | 4 tick | 停止失败后等多少 tick 再重试。每失败一次翻倍，最多到 64 倍 |
| `SpawnStopRetryLimit` | 10 | 同一次停止的失败重试次数上限 |
| `MaxStopPendingSpawns` | 256 | `stop_pending` 条目上限 |
| `MaxAbandonedSpawns` | 1024 | `abandoned` 记录上限，只在 `Advance` 末尾清理 |

更多细节看[施法语义](skill-casting-and-combat.md)里的“施法失败后的状态”与“停不下来的衍生物”，以及 `gameplay/skill/runtime_spawn_stop.go` 开头的状态迁移表和停止入口清单。

## 5. 高级能力的阅读地图

下表按功能给出最小的切入 fixture 和主要实现位置：

| 能力 | 先看 fixture | 主要代码 |
| --- | --- | --- |
| Cast policy/window | `toggle_aura`、`hold_beam`、`charge_projectile`、`ammo_burst`、`cast_window_interrupt` | `runtime_cast_policy.go`、`runtime_cast_window.go` |
| 输入约束 | `path_projectile`、`two_point_wall`、`portal_pair` | `wire_input.go`、`compile_input.go`、`runtime_input.go` |
| 运动/过程 | `carry_dash`、`tracking_boomerang`、`beam`、`projectile_area` | `spawn*.go`、`spawn_motion.go`、`compile_motion.go` |
| Area 成员事件 | `area_heal`、`area_membership`、`entity_scoped_aura` | `spawn_area.go`、`area_test.go` |
| 数值与快照 | `dynamic_numeric`、`attribute_scaling_snapshot` | `compile_quantity.go`、`compile_snapshot.go`、`runtime_eval.go` |
| 状态 | `status_modifier`、`status_cleanse`、`status_steal` | `compile_status.go`、`runtime_select.go`、`memory_host_status.go` |
| State/能力控制 | `persistent_mark`、`shared_state_combo`、`cooldown_refund`、`ability_disable` | `compile_state.go`、`runtime_state.go`、`runtime_ability.go` |
| Owned Entity | `owned_trap`、`owned_pet_command` | `compile_owned_entity.go`、`runtime_owned_entity.go`、`memory_host_owned_entity.go` |
| Temporal/Result | `temporal_rewind`、`effect_result_kill_branch` | `compile_temporal.go`、`runtime_temporal.go`、`runtime_effect_result.go` |
| Passive proc | `passive_counter`、`passive_proc_guard`、`ammo_on_kill` | `compile_proc.go`、`runtime_proc.go` |

全部 36 个 fixture 在 [testdata](../../gameplay/skill/testdata) 目录。

`acceptance_test.go` 会自动发现这个目录里的文件。新增的 JSON 如果没有明确的输入、推进 tick、release 或 passive 配置，测试会失败。所以 fixture 既是可运行的示例，也是一份变更清单。

## 6. Inspector 与 skillcompose：只读的上层消费

UI、提示词生成和技能组合层不应该了解 Runtime 的私有 operation。它们通过只读视图消费 Program：`Inspect`、`InspectMetrics`、`InspectInputLayout`、`InspectSelections`、`InspectEffectResults` 等。

[skillcompose](../../gameplay/skill/skillcompose) 是这样做的：

1. `profile_extract.go` 从 Inspector 提取 `SkillProfile`。
2. `contract_builder.go` 把多个 profile 和 caller policy 收紧成 composition contract。
3. `validator.go` 核对已授予的功能和预算，并检查操作摘要里是否存在有效果的出口。摘要不含控制流边，证明不了运行时的因果可达。
4. `prompt_view.go` 只派生提示词需要的稳定投影。

读 `skillcompose` 时，如果发现需要访问 Program 的未公开字段，先新增一个稳定的 Inspector 视图，不要打破包边界。

## 7. Trace、回放和文档示例

### Trace

[trace.go](../../gameplay/skill/trace.go) 维护一个有界的、被动的 `TraceEvent` 缓冲。

执行路径只记录事件。调用方在安全的外部时机调用 `FlushTrace`，这时才把缓冲发给 `TraceSink`。sink 失败不会反过来影响游戏逻辑，也不会丢掉还没发送成功的事件。

### Record / Replay

[replay.go](../../gameplay/skill/replay.go) 提供测试和排障用的适配器：

| 类型或方法 | 作用 |
| --- | --- |
| `RecordingHost` | 保存 Host 调用的顺序、请求调试键、类型化结果、错误和 revision |
| `ReplayHost` | 只在下一次调用的种类和请求都一致时返回录制的结果 |
| `AssertComplete` | 找出没被消费的记录 |

它用于确定性测试。回放不匹配时返回 `ErrReplayMismatch`。接口里不能返回错误的方法会直接 panic，所以测试要在外层捕获，并报告上下文。

### 文档里的 JSON 示例

[使用手册](skill.md)里的 fenced JSON 示例由 `documentation_test.go` 的 `TestUserGuideExamplesCompile` 解析并编译。改手册里的 DSL 示例时一定要跑这个测试，避免文档和实际的 wire contract 不一致。

## 8. 新功能的开发顺序

以新增一种 Effect 为例。按下面的顺序实现，返工最少：

1. 明确能力目录和 Host 的命令、结果。先确认它是世界写入、查询，还是纯 Program 元数据。
2. 在 Wire 层加严格解码，同时拒绝未知字段。
3. 在 IR 和 normalize 里显式建模。不要用 `map[string]any` 逃过类型检查。
4. 在合适的 compile pass 里验证 capability、类型、作用域、生命周期和预算。
5. 在 lowering 里把名称降成 Handle、索引或具体的 Program operation。
6. 在 executor/runtime 里调用 Host，处理成功、预期失败和 Host 契约失败三种情况。
7. 通过 Inspector 公开上层确实需要读取的稳定事实。
8. 补测试：解析拒绝测试、编译诊断测试、Runtime 成功和失败测试，以及一个有独立行为的 fixture。
9. 如果使用手册里有这种能力的示例，添加或更新能编译的 JSON 示例。

不要只加 Wire JSON 分支，那样 DSL 会“能解析，但证明不了、执行不了”。也不要只给 `MemoryHost` 加行为，那样会造出一个没有语言入口的世界命令。

## 9. 运行测试

在仓库根目录执行：

```sh
# 先验证所有 fixture 的 Parse -> Compile -> Inspect -> Run 路径。
go test ./gameplay/skill -run TestAllFixturesParseCompileInspectAndRun -count=1

# 再做包级回归和静态检查。
go test ./gameplay/skill ./gameplay/skill/skillcompose -count=1
go vet ./gameplay/skill ./gameplay/skill/skillcompose

# 改动 Runtime、Scheduler、Trace 或 Host 并发边界时必须执行。
go test -race ./gameplay/skill ./gameplay/skill/skillcompose -count=1

# 修改 parser 或 Wire decode 时执行短时 fuzz。
go test -run='^$' -fuzz=FuzzParseGeneratedNeverPanics -fuzztime=10s ./gameplay/skill

# 扩大到 gameplay 子树，并检查补丁里的空白错误。
go test ./gameplay/... -count=1
git diff --check
```

测试失败时，先按层定位，通常不需要在整条链路上盲目打断点：

| 现象 | 先看 |
| --- | --- |
| `Parse` 失败 | Wire 层 |
| 出现 Diagnostic | 对应的 compile pass |
| Program inspection 不符合预期 | lowering |
| cast 状态不对 | Runtime / Scheduler |
| 世界结果不对 | Host 的 command/result 和 revision |

## 10. Visual 与 Sync 的阅读路线

读完 Runtime 主链后，按这个顺序继续：

1. `wire_visual.go`、`compile_visual.go`、`program_visual.go`：Visual 从严格 wire 到 canonical manifest。
2. `presentation.go`、`presentation_assets.go`：静态 mount、动态生命周期事件，以及客户端资源解析的边界。
3. `runtime_sync.go`、`runtime_mutation.go`、`runtime_value_json.go`：权威全量状态、规范 mutation reducer 和游标过期。
4. `skillsync/skillsync.go`：三类业务 record 怎么进入通用 Packet。
5. `skillsync/visibility.go`、`coordinator.go`、`outbox.go`：observer 过滤、source cursor、durable pending 和自动恢复。
6. `skillsync/applier.go`、`schema.go`：Epoch、schema、sequence、manifest 校验和事务应用。
7. `presentation_recovery.go`、`presentation_asset_cache.go`：持续表现的恢复、可信目录，以及 preload、fallback、ref-count、unload。
8. `framework/sync/syncstream` 的 journal 部分：Epoch、WAL/checkpoint、ACK 裁剪、replay/full fallback 和生命周期。
9. `framework/sync/syncstream` 的发布部分：确认发布、gzip、分片、SHA-256、有界重组和背压。

做下面四个小实验，检验自己是否真的理解了实现：

1. 在 `runtime_sync_test.go` 里从旧 snapshot 折叠全部 `StateMutation`，比较两份规范 JSON。
2. 在 `skillsync_test.go` 里让事务 Consumer 第一次 Commit 失败。确认 Epoch 和 sequence 都不推进，第二次重试只生效一次。
3. 在 `syncstream_test.go` 里 ACK 并裁剪所有 retained packet，重启 journal 后继续 Append。确认 Sequence 和 BaseSequence 没有回退。
4. 运行 `gameplay/skill/integration/sync-e2e`，沿调用栈观察确认失败、磁盘恢复、分片重组、Applier 和 ACK 清理。同步流、Skill 和传输三层边界是否真正契合，最后就看这个测试。

## 11. 从写入到恢复的完整闭环

这一节讲 Visual 与 Sync 怎么做到进程可重启、容量有上限、访问默认拒绝。建议按下面的因果顺序读，而不是按文件名的字母顺序。

### 11.1 写时提交 authoritative mutation

先读 `runtime_mutation.go` 的 `beginStateMutationLocked` 和 `commitStateMutationsLocked`，再搜索所有调用点。每个公开的写入口都遵守同一个临界区模板：

```go
runtime.mutex.Lock()
defer runtime.mutex.Unlock()
runtime.beginStateMutationLocked()
defer runtime.commitStateMutationsLocked()
```

所以写方法返回时，canonical `StateMutation` 已经产生。`StateDeltas` 和 `StateSnapshot` 只是读取，不会在 flush 或读取路径上扫描整个 Runtime。

直接修改外部扩展状态的 Host 必须调用 `CaptureExternalState`，建立明确的提交边界。

学习时跑一下 `TestStateMutationsAreCommittedBeforeWriteReturns`。再试试在一次写入之后连续读两次 delta，确认第二次读取不会产生隐式的新 mutation。

### 11.2 Runtime checkpoint 与恢复

入口是 `runtime_checkpoint.go`：

- `Runtime.Checkpoint()` 在 Runtime 锁内生成稳定排序的权威镜像。
- `RuntimeCheckpoint` 带格式版本、payload 和 SHA-256。
- `RestoreRuntime` 严格拒绝未知字段、尾随数据、超大 payload 和 checksum 错误。
- Host 的 `CurrentRevision` 和 `AuthorityIdentity` 必须和镜像完全一致。
- `ProgramResolver` 返回的 Program 必须同时匹配 id、gameplay digest、compiler semantics 和 authority。
- 会恢复的内容：cast/spawn、frame、scheduler heap、随机调用计数、cooldown、ammo、policy、proc ledger、ability overlay，以及所有递增 ID。
- 不进入镜像的内容：trace、presentation queue、state delivery queue。它们属于观察和投递状态。恢复后，消费者先取 full state 和 presentation snapshot。

恢复按这个顺序做：

1. 恢复同一修订的世界 Host（数据库或世界快照）。
2. 装载所有被引用的 immutable Program。
3. 调用 `RestoreRuntime`。
4. 成功后才开放流量。

任何一步不匹配都要失败，不能“尽量恢复”。

读一下 `TestRuntimeCheckpointRestoresActiveTimelineDeterministically`。它在施法窗口中途保存，恢复后分别推进到 commit、execute、recovery，逐点比较权威 Host 的状态。

### 11.3 VisualPlanCache 的两级引用

`presentation_asset_cache.go` 有两层生命周期：

- plan entry 引用一组 asset key。
- 全局 asset entry 持有 preload 状态和引用数。

不同 Program 用相同的 asset key 时只加载一次，最后一个 plan 释放时才 unload。相同 key 如果对应不同的 descriptor 或 fallback，会返回 `ErrVisualAssetCollision`，避免错误的内容被缓存命中。

缓存命中时，会在释放全局锁之前预留 plan 引用。这样就不会出现“Acquire 正要返回，旧 lease 同时把资源 unload 了”的窗口。不同的 primary key 如果最后落到同一个 fallback key，也会通过 alias 引用同一个全局 fallback entry，不会重复加载或提前卸载。

`InvalidateCatalog` 先对整批目标做 preflight，再统一变更。只要有一个 plan 正在引用、加载没完成，或者目录 digest 冲突，整次失效都不产生部分结果。

重点测试：共享资产的最后一个引用释放、并发加载、目录原子失效、digest collision。

### 11.4 Visibility 的封闭字段集合

`skillsync/visibility.go` 的 `VisibilityField` 是可同步字段的封闭枚举。构造快照时逐组拷贝，而不是先浅拷贝再删字段。所以顶层新增的 Runtime 字段默认不可见。

嵌套结构不是逐字段的白名单。新增嵌套字段时，必须同步审查投影。

开启 `DefaultDenyFields` 后，调用方必须通过 `FieldVisible(observer, field, handle)` 显式放行。

嵌套的 `RuntimeValue` 用 `RedactRuntimeValue` 递归处理 entity、entity list、hit、ability、status、effect-result 等引用。不可见的标量变成同类型的 missing，列表会过滤掉不可见的成员。

- 空间信息可以单独用 `RedactSpatial` 清除 motion、position/path/direction。
- opaque token 用 `RedactOpaque` 控制。
- 可见性 evaluator 返回错误时，Coordinator fail-closed，并记录这次失败。

### 11.5 Outbox、observer 与 schema 的有界生命周期

`skillsync/outbox.go` 同时限制这些量：全局 packet 数、JSON 字节数、每个 observer/stream/epoch 的数量、最老 pending 的存活时间。重启装载时也会执行这些限制，不能靠重启绕过。

写入和 ACK 的规则：

- `PutBatch` 先去重并整体预检，持久化全部成功后才更新内存。
- ACK 批量删除失败时，内存保持不变。
- 发布筛选只保留 `MaxPublishBatch` 个候选，并给选中的 packet 设置进程内的 publishing 占用，避免并发重试重复发布。
- ACK 使用 observer/stream/epoch 索引，只扫描该 stream 的有界 pending，不扫描全局队列。
- 非事务 store 发生部分删除失败时，Coordinator 会立即用 retained History 补回缺失的记录。

`file_outbox.go` 的记录带版本和 checksum，文件名由 packet identity 派生。启动时会同时验证 JSON 结构、checksum、文件名身份和 Packet 的基本不变量。旧格式的 record 文件或只含 packet 的文件会直接导致启动失败，没有双读迁移逻辑。

生产监控至少要对 `PendingBytes` 和 `OldestPendingAge` 设告警。

Coordinator 的 observer/key 锁用引用计数，最后一个调用者退出时回收。`CloseObserver` 按这个顺序关闭：

1. 把 observer 标为 closed。
2. 按稳定顺序取得它所有 view 的锁。
3. 先清理 durable outbox。
4. 成功后再清理 History 和 cursor。

关闭后再发布会返回 `ErrObserverClosed`。只有显式调用 `OpenObserver` 才能重新接入，这样迟到的 goroutine 不会复活旧 session。

`skillsync.SchemaRegistry` 是一张有向迁移图：

| 方法 | 作用 |
| --- | --- |
| `Register` | 添加单步迁移 |
| `MigrationPath` | 选择确定性的最短迁移链 |
| `Seal` | 启动完成后冻结配置 |

Applier 可以直接把 registry 当作 `SchemaMigrator` 用。每一步迁移函数收到的 Packet 带着当前的 source version。nil payload、缺失路径、重复边、sealed 之后再修改，都会明确失败。

Schema 切换仍然要由 full packet 建立新链。迁移器不改变网络序列语义。

## 12. 测试流程

### 12.1 开发内环

```sh
# 修改 checkpoint/runtime
go test ./gameplay/skill -run 'TestRuntimeCheckpoint|TestStateMutations' -count=1

# 修改 visibility/outbox/schema/coordinator
go test ./gameplay/skill/skillsync -run 'Test(RuntimeVisibility|Outbox|FileOutbox|SchemaRegistry|CoordinatorReclaims)' -count=1

# 包级回归
go test ./gameplay/skill ./gameplay/skill/skillcompose ./gameplay/skill/skillsync -count=1
go vet ./gameplay/skill ./gameplay/skill/skillcompose ./gameplay/skill/skillsync
```

### 12.2 恢复与故障注入

逐项执行，同时看日志和指标：

1. 在 preparing、committed、spawn running 三类时点做 checkpoint，恢复后推进相同的 tick，比较 StateSnapshot、Host 结果和后续的 checkpoint payload。
2. 分别修改 checkpoint version、payload、checksum、Host revision、authority 和 Program digest。每一项都必须在返回 Runtime 之前失败。
3. 截断、篡改、重命名 `.packet` 文件。Outbox 启动必须失败，不能忽略坏文件。
4. 注入 batch delete 或 store write 失败。确认 pending 和 ACK 指标、内存集合都没有部分提交。
5. 填满 packet、字节或单 stream 任一上限，下一次 Put 必须返回 `ErrOutboxCapacityExceeded`。构造过龄的记录，必须返回 `ErrOutboxPendingTooOld`。
6. 构造 1→2→4 和 1→3→5→4 两条路径，确认 registry 总是选前者。删除边、返回 nil、seal 之后注册，都必须失败。
7. 并发 publish、close、reopen。同一个 closed observer 不能被迟到的发布复活，最后 view lock 数为 0。
8. 两个 plan 共享 asset，逐个释放，只有最后一次释放会 unload。目录失效时任一目标忙，整批都不变。
9. 用嵌套的 effect-result 和 entity-list 覆盖 visibility。确认没有显式列出的新字段默认不出现在 observer 的 snapshot 和 delta 里。

### 12.3 发布前的完整检查

在仓库根目录执行：

```sh
go test ./... -count=1
go vet ./...
go test -race ./... -count=1
go test ./gameplay/skill -run TestAllFixturesParseCompileInspectAndRun -count=1
go test -run='^$' -fuzz=FuzzParseGeneratedNeverPanics -fuzztime=30s ./gameplay/skill
```

`sync-e2e` 是独立的 Go 模块，要进入它的目录跑。协议浸泡测试 `TestProtocolSoak` 默认跳过，设 `ROOST_SYNC_SOAK=1` 才会跑：

```sh
cd gameplay/skill/integration/sync-e2e
go test ./... -count=1
ROOST_SYNC_SOAK=1 ROOST_SYNC_SOAK_DURATION=30m go test ./... -run TestProtocolSoak -count=1 -timeout 35m
```

另外，还要在和生产一致的 broker、文件系统和数据库上跑一遍：真实的确认发布、进程 kill -9、WAL 恢复、Outbox 重放、客户端 ACK、历史裁剪、Runtime checkpoint 恢复。普通的内存总线测试替代不了这一步。

通过的标准：

- 没有数据缺口；
- 没有重复的业务提交；
- 没有 observer 串流；
- 没有无限增长；
- 所有失败都对应到已配置的告警。

完整的生产接入、发布和故障注入流程见 [Skill Visual 与数据同步生产指南](visual-sync-production-guide.md)。

## 限制

- Runtime checkpoint 只接受当前格式版本（`RuntimeCheckpointVersion`），旧版本会被拒绝。升级时先停旧进程，再起新进程。
- `MemoryHost` 是参考实现和测试世界，不能替代生产服务器的 Host。
- `RecordingHost` / `ReplayHost` 只用于确定性测试和排障，不是生产世界模型。
- 进入 `abandoned` 的衍生物 Runtime 不再负责停止，Host 那边可能还在运行它。要靠比赛结束、程序移除或你自己的清理收掉。
- Visibility 只对顶层字段做封闭白名单。嵌套结构新增字段时，要自己审查投影，否则可能把字段发给不该看到的 observer。
- skillcompose 的 SHA-256 digest 只校验内容自洽，不是带密钥的签名。合同要由可信服务保存和提供。客户端提交的 Grants、Budgets 即使摘要匹配，也不能当作授权。
- skillcompose 的 Constraints / Obligations / Packages 目前只校验格式。对应的业务策略要另外执行。
- `GraphFromProfile` 只是操作数组的摘要。有效果出口的检查替代不了正式编译和控制流分析。
- `RegisterProgram` / `PublishManifest` / `ExportMetrics`、`DefaultCatalog`、`Metrics.Bounded` 是保留的公开扩展 API，仓库里没有调用不代表废弃。manifest 的注册和发送由接入方负责。
- `Critical=false` 不代表允许丢包。presentation 仍然走严格的 sequence 链、ACK 和 outbox 重发。丢包后要 replay 或 reset。
