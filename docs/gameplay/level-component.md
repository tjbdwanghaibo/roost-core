# 关卡组件（`gameplay/level`）

`gameplay/level` 是挂接在 Nest 实体上的通用关卡流程组件（事件—条件—动作，ECA），用声明式配置描述多阶段生命周期、计时器、变量与外部动作请求，适用于 UGC 闯关、合作 PvE 波次与物理房间关卡。

组件只负责权威流程状态；区域判定、刷怪、物理传送与永久发奖由业务宿主通过“可信事实”和“动作执行器”接入。仓库中 [物理房间服务](../services/physics-room.md) 是一个完整宿主实例。与 AI 决策及行为树的职责划分见 [AI 决策、行为树与关卡组件选型](ai-vs-level.md)。

## 快速验证

仓库内置了完整的生成式消费者示例（[scripts/testdata/level](../../scripts/testdata/level)），无数据库依赖：

```bash
bash scripts/test-level-generated.sh
go test -race -count=1 ./gameplay/level
```

## 核心能力与装配

| 能力 | 实现 | 宿主用法 |
| --- | --- | --- |
| 生命周期 | `Waiting → Preparing → Running → Finishing → Closing → Closed` | 初始化、启动，待全部动作结算后关闭 |
| 多并行 Stage | `Definition.Initial`、`start`/`end` 与阶段 `generation` | 并行目标、阶段切换与安全重入 |
| ECA 触发器 | 编译期全量校验，按阶段与事件建索引 | 可信宿主投递事实，不执行用户脚本 |
| 强类型变量 | `int64` / `bool` / `string`（≤ 1024 B），作用域 `global`/`stage`/`trigger` | 计数、状态标志与公开投影 |
| 外部动作账本 | `Registry` 能力表、`request` 登记、`Complete` 回执 | 接物理、刷怪、结算等适配器 |
| 时钟驱动 | `AdvanceTick` / `OnBeat` / `NextWakeup` | 接物理主循环、heartbeat 或 entitytimer |
| 持久化支持 | `LevelDAO` + Nest 事务回滚与持久提交 | 同时支持瞬态房间与持久关卡实体 |

### 挂载到实体

实体嵌入 `EntityBase`、`ComponentManager`、`DaoManager`，挂接业务 DAO wrapper（嵌入 `*level.LevelDAO`，提供 `NewLevelDao()` 与 `LevelDaoCollection`）和组件：

```go
state *LevelDao             `dao:"level_state"`
flow  *level.LevelComponent `comp:"CompTypeLevel"`
```

组件 factory 从 owner 取出已创建的 DAO 并调 `level.NewLevelComponent(dao, program)`。`program` 为 `Compile` 返回的不可变深拷贝，可供多实体共享，切勿每事件重编译。

### 瞬态与持久模式

| 模式 | DAO 构造 | Nest 与实体要求 |
| --- | --- | --- |
| 瞬态房间 | `NewTransientLevelDAO(id)` | 实体 `noPersist=true`，handler 声明 `rollback=undo durability=memory` |
| 持久关卡 | `NewLevelDAO(id, logicalDB)` | 接入 DataEngine 持久事务与 DAO descriptor，不可走 `durability=memory` |

所有写 handler 均须声明 `rollback=undo` 或 `rollback=state`。组件不是并发安全容器，也不自建 goroutine，所有读写（含 `PendingActions`、`Snapshot`、`Project`）必须受所属实体的 Guard 保护。

## 驱动一局关卡

1. **加载编译**：`DecodeDefinition` → `Compile(def, registry)`（定义 hash 绑定到实例）。
2. **初始化与启动**：在 Nest 写 handler 内调用 `Initialize(instance, epoch, now)` 和 `Start(now)`（同一 DAO 仅初始化一次）。
3. **推进时间与投递事件**：按宿主固定顺序调用 `AdvanceTick(t)` / `OnBeat` 和 `Handle(event, now)`（`Handle` 不会隐式推进时间）。任何状态变化后都应读取 `NextWakeup` 更新下次唤醒时间。
4. **消费待办动作**：等待写请求的 `RequestSettled` 确认后，在事务外通过 Guard 查询 `PendingActions()` 副本并按 `Effect.ID`（`instance:epoch:sequence`）幂等执行宿主能力。提交结果未知时禁止执行 handler 返回的未确认动作。
5. **回传回执与关停**：经 Nest handler 调用 `Complete(receipt, now)` 回报终态；无未决动作后调用 `Close(now)`。

## 声明式定义与执行语义

- **基础字段**：`Version = 1`，`Name`、`Revision`、`TimeDomain`（`tick` 或 `millisecond`）必填。`DecodeDefinition` 拒绝未知 JSON 字段；`Compile` 在加载期拒绝未知事件/能力/变量、非法阶段引用与参数类型不匹配。
- **表达式与条件**：支持 `Literal`、`Variable`、`EventField`；条件支持 `eq`/`ne`（整数额外支持 `lt`/`le`/`gt`/`ge`）。
- **动作清单**：

| 动作 | 行为 |
| --- | --- |
| `set` / `add` | 写 `global`/`stage`/`trigger` 变量；`add` 仅限整数且溢出直接拒绝整次操作 |
| `start` / `end` | 启动或结束阶段（启动已活动阶段报错；结束未活动阶段为空操作） |
| `timer` / `cancel_timer` | 阶段内命名一次性计时器（`Delay > 0`，同名重置）；取消同时清除已入队未派发的到期事件 |
| `request` | 登记注册表内能力请求（参数须精确匹配），仅入账不执行 |
| `finish` | 写终局结果、清场所有活动阶段并进入 `Finishing` |

- **内建事件**：`level.start`、`stage.start`、`stage.end`、`timer(name)`、`action.done(id, name, success)`；外部 `Handle` 禁止伪造内建事件。
- **执行顺序与重入**：
  - 广播事件按阶段名排序、阶段内按触发器顺序执行；阶段 `start`/`end`/`finish` 入队延迟到当前事件规则完成后执行，避免递归。
  - 正常 `end` 先派发 `stage.end` 再清理阶段变量、触发次数、计时器并取消非 `LevelLifetime` 的 pending 动作；`finish` 直接清场不发 `stage.end`，因此结算请求应写在 `finish` 之前并标记 `LevelLifetime = true`。
  - 重入同名阶段会递增 `generation`，旧定时器、定向事件与旧回执无法驱动新阶段。

### 事件去重与回执语义

外部事件携带 `(Instance, Epoch, Source, Sequence)`（定向阶段另带 `Generation`），同一 `Source` 允许跳号但必须单调不退：

| 条件 | 结果 |
| --- | --- |
| 同序号、同内容 / 重复相同终态回执 | 幂等空操作 |
| 同序号、异内容 / 矛盾终态回执 | `ErrConflict` |
| 序号小于已见水位 / 过期实例或代际 / 动作已取消或已淘汰 | `ErrStale` |

> 执行器超时且结果未知时，应查账或复用原动作 ID 重试，不要伪造失败回执；想重做已明确失败的动作，应由配置产生新请求。

## 内置示例与真实宿主

- **UGC 闯关（[obstacle.json](../../gameplay/level/testdata/obstacle.json)）**与 **合作 PvE 波次（[waves.json](../../gameplay/level/testdata/waves.json)）**：演示检查点切阶段、波次重入清零阶段计数、防旧波次回执及终局结算，断言见 [scenarios_test.go](../../gameplay/level/scenarios_test.go)。
- **物理房间宿主**：`physics.Level`（schema 3）通过 `Flow` 字段直接内嵌本组件 `Definition`，以物理 Tick 为时间域，注册 `region.enter/leave`、`member.join/leave` 4 个事件与 `physics_teleport`/`physics_checkpoint`/`physics_respawn` 3 个动作，瞬态运行并启用 `ForgetSettledActions()`。

## 投影、预算与长时实例

### 客户端投影

`Project()` 仅输出公开阶段、终局结果与 `Public` 变量，屏蔽私有变量、来源水位与动作账本（严禁将完整 `Snapshot` 发给客户端）。增量同步与鉴权由宿主接入 Sync。

### 执行与存储预算

| 项目 | `Limits` 字段 | 默认值 | 硬上限 |
| --- | --- | ---: | ---: |
| 单次操作步数 | `Steps` | 512 | 4,096 |
| 活动计时器 | `Timers` | 128 | 128 |
| 动作账本项 | `Effects` | 1,024 | 4,096 |
| 事件来源数 | `Sources` | 64 | 64 |

`Limits` 四项要么全留空使用默认值，要么全部显式填写在 `[1, 硬上限]` 内。定义与状态另受硬上限约束：最多 32 阶段、每阶段 64 触发器、128 变量声明、8,192 展开变量槽、状态编码上限 2 MiB。

### 高频动作与 `ForgetSettledActions()`

默认账本永久保留已结算动作以支持重复回执幂等；若单实例动作频繁且运行时间长，可在首次变更前调用 `ForgetSettledActions()`：

- 动作变为 `done` 或 `cancelled` 后，在派发完 `action.done` 的同一次变更末尾移出账本（随事务一起回滚），`Effects` 仅限制并发未决动作数，且 `NextEffect` 持续递增不复用 ID。
- **代价**：晚到的重复回执无论结论是否一致都会返回 `ErrStale`。仅在宿主能保证至多回报一次并将 `ErrStale` 视为已结算时启用（如物理房间）。

### 错误码速查

`ErrDefinition`（非法定义或能力不匹配）、`ErrState`（非法状态或生命周期转换）、`ErrStale`（过期实例/代际/序号或已移除动作）、`ErrConflict`（同序号或同动作结论矛盾）、`ErrBudget`（超出步数或存储预算）。

## 运行测试

```bash
# 包级单元与竞态测试
go test -race -count=1 ./gameplay/level

# 生成式消费者集成测试
bash scripts/test-level-generated.sh

# 真实 Mongo 副本集 + 文件 WAL 崩溃恢复集成测试（需导出隔离 ROOST_DATAENGINE_IT_MONGO_URI）
GOWORK=off go test -race -tags=integration \
  -run '^TestRealMongoLevelComponentRecoversFromACrashFromTheWAL$' -count=1 ./gameplay/level
```

## 限制

- `Registry` 仅声明能力类型与版本，不自动提供实现；外部动作取消后不会自动撤销，需宿主按代际拦截或业务补偿。
- 每次有效写入采用“深拷贝草稿执行 → 整状态 JSON/BSON 替换”以保证原子性，不适合承载高频细粒度底层事件（如逐帧物理接触），须先由宿主汇聚为业务事实。
- 持久恢复强校验定义与能力版本 hash，不支持自动配置迁移；原生状态（如 PhysX 世界）不在 `LevelDAO` 内，不随关卡状态自动恢复。
- 跨服/跨 SID 永久奖励不靠本地组件保证原子性，须走 Remote / Saga 与永久去重账本；`Project()` 仅是数据结构，不是独立网络同步协议。
