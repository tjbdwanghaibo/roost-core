# 关卡组件 LevelComponent

`gameplay/level` 是一个挂在实体上的通用关卡组件，用配置描述关卡的阶段和规则。UGC 闯关、合作 PvE 这类玩法可以共用它，不用各写一套阶段流程。想给房间或副本加“阶段、计时、触发条件、结算请求”时读这篇。

组件只管流程。区域判定、物理重生、刷怪和永久奖励由宿主提供，组件通过“事实”和“动作请求”与宿主交互。仓库里的物理房间就是一个真实宿主，见[物理房间](PHYSICS-ROOM-SERVICE.md)的“关卡流程”一节。

## 最短用法

可运行的消费者在 [scripts/testdata/level](../../scripts/testdata/level)。跑一遍：

```bash
bash scripts/test-level-generated.sh
go test -race -count=1 ./gameplay/level
```

脚本会建一个独立模块，用正式的 entity、nest 生成器生成实体装配和 Sender，再实际调用 Nest。它只复制业务输入文件，生成结果不是手写的。不需要数据库。

实体上挂一个 DAO 和一个组件：

```go
state *LevelDao              `dao:"level_state"`
flow  *level.LevelComponent  `comp:"CompTypeLevel"`
```

## 组件提供什么

| 功能 | 组件里的实现 | 宿主怎么用 |
| --- | --- | --- |
| Level 生命周期 | `Waiting → Preparing → Running → Finishing → Closing → Closed` | 初始化、开始，结算动作完成后关闭 |
| 多个活动 Stage | `Definition.Initial`、`start/end` 和阶段 generation | 并行目标、阶段切换、波次重入 |
| 事件／条件／动作触发器 | `Compile` 校验后按阶段和事件建索引 | 可信宿主投递事实，不执行用户脚本 |
| 全局／阶段／触发器变量 | 强类型 `Value`，作用域为 `global/stage/trigger` | 保存计数、标志与配置参数 |
| 动作扩展 | `Registry` 类型表、`request`、`Complete` | 接物理、刷怪、奖励等适配器 |
| 心跳与定时器 | `AdvanceTick` 或 `OnBeat`、`NextWakeup` | 由现有物理循环、heartbeat 或 entitytimer 驱动 |
| 运行数据 | `LevelDAO` + Nest 回滚／持久提交 | 瞬态 Room 或持久关卡实体 |

## 把组件挂到实体上

实体嵌入 `EntityBase`、`ComponentManager`、`DaoManager`，再按上面的 tag 挂 DAO 和组件。

生成器要求业务的 wrapper 提供 `NewLevelDao()` 和 `LevelDaoCollection`。wrapper 嵌入 `*level.LevelDAO`，持久 ID 由生成器设置。

组件 factory 从 owner 取出已创建的 DAO，用 `level.NewLevelComponent(dao, program)` 装配。`program` 是 `Compile` 的结果，是定义的深拷贝，可以让多个实体共享。不要每处理一个事件就重新编译。

### 选择瞬态或持久

| 模式 | DAO | 其他配置 |
| --- | --- | --- |
| 瞬态房间 | `NewTransientLevelDAO(id)` | 实体 `noPersist=true`，Nest `rollback=undo durability=memory` |
| 持久关卡 | `NewLevelDAO(id, logicalDB)` | 接入正式持久事务和 DAO descriptor |

逻辑库映射遵循 DataEngine 的约定。

所有写 handler 都要声明 `rollback=undo` 或 `rollback=state`。不声明回滚的 handler 没有组件需要的事务，调用会被拒绝。持久 DAO 不能放进 memory 写事务。

生成的消费者演示的是瞬态路径。

### 线程模型

所有读写都由所属实体的 Guard 串行化。组件方法不是并发容器，也不会自己启动 goroutine。

`PendingActions`、`Snapshot`、`Project` 返回副本，但读取本身也需要实体所有权。不要在网络线程直接访问 DAO 或组件。

## 驱动一局关卡

1. 可信宿主加载定义：`DecodeDefinition` → `Compile(def, registry)`。定义 hash 会固定到实例上。
2. 在 Nest handler 里调用 `Initialize(instance, epoch, now)`，然后 `Start(now)`。实例标识和 epoch 由服务器给出。同一个 DAO 只初始化一次。
3. 模拟循环或定时器先按业务约定推进时间，再投递 `Handle(event, now)`。`Handle` 内部不会隐式 Advance。一个 tick 里“超时”和“抵达”谁先处理，由宿主固定顺序。
4. 等写请求的 `RequestSettled` 确认成功后，再通过受 Guard 保护的查询取 `PendingActions` 副本，在事务外执行宿主能力。提交结果未知时，不要直接执行 handler 返回里的动作。
5. 用同一个动作 ID 重试外部能力，并通过 Nest handler 调用 `Complete(receipt, now)` 交回回执。
6. 没有待办动作后才能 `Close(now)`。

生成的消费者用 memory 同步 Sender 加后续只读查询演示第 4 步。持久模式要显式遵循 settled 结果和未知提交的恢复契约。

跨 sid 的奖励走 Remote／Saga 和永久去重账本。本地组件不是分布式事务。

## 写关卡定义

定义的 `Version` 为 1，`Name`、`Revision` 和 `TimeDomain` 必填。

`TimeDomain` 取 `tick` 或 `millisecond`。Delay、Cooldown 和 Now 用同一个单位。Unity 的时间不能当作服务器可信时间。

`DecodeDefinition` 拒绝未知 JSON 字段和尾随内容。`Compile` 拒绝未知事件、未知能力、未知变量、错误的阶段引用、类型不匹配，以及动作上与该动作无关的字段。

`Registry` 只保存能力的类型和版本。**往注册表里登记一个能力，意味着宿主已经提供了真实的执行器。** 只登记名字不会让这个能力自己实现。

### 表达式和条件

表达式只能从 Literal、Variable、EventField 三者中选一个。值只能是 int64、bool，或最长 1024 字节的 string。

条件支持 `eq`、`ne`。整数另外支持 `lt`、`le`、`gt`、`ge`。组件不运行任意 Lua 或 Go 代码，也不做网络查询。

公开变量通过 `Project()` 投影，没写过值的显示声明里的默认值。私有变量只留在服务端。

### 动作

| 动作 | 用法与结果 |
| --- | --- |
| `set/add` | 指定 Scope、Name、Value；add 只接受整数，溢出时整次操作被拒绝 |
| `start/end` | Name 为目标阶段；启动已活动的阶段报错，结束不存在的阶段什么也不做 |
| `timer` | 当前阶段内命名的一次性计时器，Delay > 0；同名会重设 |
| `cancel_timer` | 取消当前阶段的同名计时器，包括本次已入队但还没派发的到期事件 |
| `request` | Name 为注册过的能力，Args 的类型和字段必须精确匹配；只记录请求，不执行 |
| `finish` | Result 为终局标识；清理所有活动阶段，进入 Finishing |

### 内建事件

| 事件 | 字段 |
| --- | --- |
| `level.start` | 无 |
| `stage.start` | 无 |
| `stage.end` | 无 |
| `timer` | `name` |
| `action.done` | `id`、`name`、`success` |

外部调用 `Handle` 不能伪造内建事件。`Start` 在准备时间到达时启动 Initial 阶段，然后分派 `level.start`。

## 规则的执行顺序

广播事件按阶段名排序，各阶段内的触发器按定义顺序执行。后面的条件能读到前面动作写入的变量。

阶段的 start、end 和 finish 走队列。当前事件的规则全部处理完，才变更生命周期，避免递归调用。步数预算把队列和触发器执行都算在内。

同一次处理里有多个 finish 时，第一个生效。

正常 end 先发 `stage.end`，再清理阶段。finish 是终局清场，不再给各阶段发 `stage.end`。所以结算请求要显式写在 finish 前面，并设 `LevelLifetime=true`。

## 阶段结束和重入

阶段结束时，它的变量、触发次数和计时器都会清除，阶段生命周期内的 pending 请求会被取消。

重入同名阶段会得到新的 generation。旧的定时器、定向事件和动作回执推不动新阶段。

`LevelLifetime` 请求可以在原阶段结束后完成，但旧的 `action.done` 不会投递给新阶段。

已经在外部执行的动作不会因为取消而自动撤销。宿主要检查代际是否仍然有效，或者用业务补偿处理。

## 示例：两种玩法用同一个组件

完整 JSON 在 [obstacle.json](../../gameplay/level/testdata/obstacle.json) 和 [waves.json](../../gameplay/level/testdata/waves.json)。类型注册表和执行断言在 [scenarios_test.go](../../gameplay/level/scenarios_test.go)。

### UGC 闯关

宿主判定事实 `region.enter(actor, region, checkpoint_ready)`。checkpoint 阶段请求 checkpoint 能力，收到成功回执后切到 finish 阶段。合格的 finish 事实生成 settle 请求并进入终局。

提前进入终点或资格不符，都不会完成关卡。`checkpoint_ready` 要由服务器根据参与者事实计算，不要直接相信客户端给的布尔值。

这个示例只演示一条阶段流程，不是完整的多人检查点系统。

### 合作 PvE 波次

`stage.start` 请求 `spawn_wave` 并设置超时。`enemy.dead` 累加本阶段的 kills。第一波完成后重入 wave 阶段，阶段计数清零，全局的 wave 保留。第二波完成后生成 settle 请求。

超时进入失败终局。旧波次的回执影响不了新波次。

victory 规则写在 next 规则前面。这样同一个事件里 wave 被更新后，不会被误判为胜利。

两个示例里的 checkpoint、spawn_wave、settle 都是测试替身，永久奖励并没有真正到账。

### 物理房间作为宿主

[物理房间](PHYSICS-ROOM-SERVICE.md)是真实的宿主。它的关卡文件（`physics.Level` schema 2）同时带世界和流程：世界是形状、关节和移动平台，流程是 `Flow` 字段，内容就是本组件的 `Definition`。一份文件一个版本。

房间登记了 4 个事件和 3 个动作：

| 类型 | 名字 |
| --- | --- |
| 事件 | `region.enter`、`region.leave`、`member.join`、`member.leave` |
| 动作 | `physics_teleport`、`physics_checkpoint`、`physics_respawn` |

时间域用物理 Tick。流程组件是瞬态的，并打开了 `ForgetSettledActions()`。

## 推进时间

Tick 关卡在服务器模拟循环里通过 Nest 调用 `AdvanceTick`。

毫秒关卡可以把 `OnBeat` 注册到 `heartbeat.Host`，或者取 `NextWakeup` 重新安排一个 entitytimer。组件不会自己注册、启动或停止宿主时钟。

没有期限或还没到期时，Advance 不写 DAO，也不增加 Revision。

到期的计时器按 Due 排序，同一时刻按阶段和名称稳定排序。时间晚到时，每个已经到期的单次计时器只触发一次，新设的期限从本次 Now 算起。离线期间不会循环追帧。

宿主处理完任何状态变更后都要更新下次唤醒时间，不只在 Tick 之后更新。

## 投递外部事件

外部事件带 `Instance`、`Epoch`、`Source`、`Sequence`。发给特定阶段的事件还要带 `Generation`。

同一来源的事件必须有序，允许跳号：

| 情况 | 结果 |
| --- | --- |
| 序列号相同、内容相同 | 无操作 |
| 序列号相同、内容不同 | `ErrConflict` |
| 序列号比已见过的小 | `ErrStale` |

组件只保存每个来源的最新水位，不是能查询全部历史的命令账本。

事件的目标、actor 和 source 都由经过认证的宿主确定。

## 执行动作并交回回执

外部动作的 ID 格式为 `instance:epoch:sequence`，同一实例内不会复用。

回执的成功和失败都是终态。完全相同的重复回执是无操作，结论矛盾的回执返回 `ErrConflict`。

执行器超时且结果未知时，不要伪造失败回执。应该查账，或者用同一个 ID 重试。

业务想重新尝试一个已经明确失败的动作，要由配置生成一个新请求。

## 状态、恢复和持久化

State 包含定义 hash、变量、阶段代际、计时器、来源水位和动作账本。

hash 覆盖归一化后的定义和能力版本，恢复时必须匹配。组件不做自动配置迁移。语义变了的能力不要沿用原来的版本号。

DAO 把状态编码成有界的 JSON 字节，再封装进 BSON，完整保留 uint64 身份。写入采用整状态 mutation。

物理世界这类原生状态不在 LevelDAO 里，不会随 LevelDAO 一起恢复。

持久模式的崩溃恢复有一个真实 Mongo + WAL 的集成测试，见“运行测试”一节。

## 给客户端的视图

`Project()` 只包含公开阶段、结果和 Public 变量。隐藏变量、来源水位、动作参数和动作账本都不在里面。

不要把 `Snapshot` 发给客户端。

参与者的私有视图、鉴权、增量／ACK 和重连基线由宿主接入 Sync。`Project` 只是一个视图，不是新的网络协议。

## 预算

| 项目 | `Limits` 字段 | 默认 | 硬上限 |
| --- | --- | --- | --- |
| 每次操作的步数 | `Steps` | 512 | 4096 |
| 活动计时器 | `Timers` | 128 | 128 |
| 动作账本项 | `Effects` | 1024 | 4096 |
| 来源 | `Sources` | 64 | 64 |

预算写在定义的 `Limits` 里。四项全部留空时用默认值。只要填了，就要四项都填，每项取 1 到硬上限之间的值，否则 `Compile` 返回 `ErrDefinition`。

定义和状态的上限：

| 项目 | 上限 |
| --- | --- |
| 阶段 | 32 |
| 每阶段触发器 | 64 |
| 变量声明 | 128 |
| 展开后的变量槽 | 8192 |
| 状态编码 | 2 MiB |

动作账本缺省不淘汰，以保证 ID 不复用。账本满了会拒绝新请求。长期运行的玩法要分实例，并自己设计归档和永久去重。

单个来源适合服务器的事件流。不要按每个客户端连接无界地创建来源。

### 动作频繁的长时间实例

缺省的账本会保留已完成的动作。所以 1024 是一个实例一生的动作总数，每次写操作复制的状态也随之变大。

宿主在组件收到第一次变更之前调用 `ForgetSettledActions()` 后，行为变为：

- 动作一有回执（done）或被取消（cancelled），就在同一次变更结束时离开账本。这时 `action.done` 已经分派。
- 账本上限只限制同时未完成的动作数，状态大小不再随运行时间增长。
- `NextEffect` 照常递增，ID 不复用。
- 淘汰发生在事务的草稿上，随事务一起回滚。

代价在晚到的重复回执上：

| 重复回执 | 缺省 | 打开后 |
| --- | --- | --- |
| 结论相同 | 幂等成功 | `ErrStale` |
| 结论不同 | `ErrConflict` | `ErrStale` |

所以只在宿主自己能保证“每个动作至多给一次结论，并把 `ErrStale` 当作已经结算”时打开。物理房间打开了它，因为重生就是一个动作。别的宿主不调用，就保持缺省行为。

### 写操作的成本

每次有效的写操作先复制状态，在草稿上完整执行成功后才替换 DAO。即使 handler 吞掉了组件返回的错误，也不会留下半个事件的结果。

复制和整状态序列化适合有界的流程。不要为每个物理接触点都建持久流程事件，先由宿主把它们汇聚成语义事实。

## 错误

| 错误 | 含义 |
| --- | --- |
| `ErrDefinition` | 定义非法，或用到了不支持的能力、事件、时间域 |
| `ErrState` | 状态非法或生命周期转换不允许 |
| `ErrStale` | 实例、阶段代际或来源序列已过期，或回执对应的动作已取消、已不在账本里 |
| `ErrConflict` | 同一序列或同一动作的重试内容矛盾 |
| `ErrBudget` | 超出执行或存储预算 |

## 运行测试

```bash
go test -race -count=1 ./gameplay/level
bash scripts/test-level-generated.sh
```

包级测试覆盖配置、两种示例玩法、两种回滚模式、提交拒绝、版本恢复、定时器取消和重设、心跳迟到、重入和旧代际拒绝、事件重试和回执、公开投影与预算。

生成消费者覆盖真实工厂、DAO 装配、生成的 Sender、Nest 回滚、到期终局、动作回执和关闭。

### 真实 Mongo + WAL 崩溃恢复测试

[crash_recovery_integration_test.go](../../gameplay/level/crash_recovery_integration_test.go) 的 `TestRealMongoLevelComponentRecoversFromACrashFromTheWAL` 在真实 Mongo 副本集和文件 WAL 上验证持久模式的崩溃恢复：

- 写进程推进到第二波，把投影拦住，再提交一笔只在 WAL 里的击杀，然后被 SIGKILL。
- 恢复进程用同一个 WAL 目录启动，回放进 Mongo。冷加载出的阶段 generation、变量、待办动作和计时器，与崩溃前最后一笔提交后完全一致。
- 之后继续交回执，推进到终局并关闭。

它需要 `-tags integration` 和隔离环境的 `ROOST_DATAENGINE_IT_MONGO_URI`，没设这个变量时会跳过。先 source 隔离环境的 env.sh，再运行：

```bash
GOWORK=off go test -race -tags=integration -run '^TestRealMongoLevelComponentRecoversFromACrashFromTheWAL$' -count=1 ./gameplay/level
```

## 限制

- 组件没有专用的检查点或排名状态机。区域资格、物理重生、刷怪和永久奖励要由宿主实现。
- 注册表只声明能力的类型和版本。只登记名字不会实现能力，宿主必须提供真实的执行器。
- 外部动作被取消后不会自动撤销。宿主要检查代际，或用业务补偿。
- 动作账本缺省不淘汰，满额后拒绝新请求。长时间、动作频繁的实例要分实例或打开 `ForgetSettledActions()`。
- 恢复时定义 hash 必须匹配，没有自动配置迁移。能力语义变了要换新的能力版本，不要沿用旧版本号。
- 物理世界等原生状态不在 LevelDAO 里，崩溃后不会随关卡状态一起恢复。
- 复制加整状态序列化的写法没有大规模吞吐承诺。高频细粒度事件要先由宿主汇聚。
- `Project` 不是网络协议。私有视图、鉴权、增量和重连要由宿主接入 Sync。
- 跨 sid 奖励不能靠本组件保证一致，要走 Remote／Saga 和永久去重账本。
- Unity 里的实际试玩、弱网、多人完整玩法和容量，需要接入方自己验收。
