# 技能、战斗与空间接入

Roost 技能系统将 JSON 技能定义编译为确定性执行计划，由 `gameplay/skill` Runtime 按离散 Tick 推进，通过业务实现的 `Host` 接口完成实体读写、选目标、伤害、召唤与表现事件输出。

- 技能实现细节见 [Skill 内部机制](../internals/08-skill.md)
- DSL 语法、效果清单与 Host 参数见 [技能专项手册](../skill/README.md)
- 推进器与驱动 API 示例见 [时间与定时器](../core/time-and-timers.md)

## 运行火球示例

火球示例位于独立 Go 模块 `gameplay/skill/examples`，无外部依赖：

```sh
cd gameplay/skill/examples
GOWORK=off go run ./fireball
```

输出以 `cast status: finished`、`target hp: 75`、`caster mana: 25` 开头，随后打印冷却条目与 Host 事件。理解代码时区分三个对象：

- **技能定义**：描述技能语义的 JSON（`roost.skill/v2`）。
- **执行计划**：经解析、校验与 lowering 得到的不可变编译产物。
- **施法实例**：Runtime 中一次运行中的施放状态。

## 包职责分工

| 包 | 职责 |
| --- | --- |
| `gameplay/skill` | DSL 解析、校验、编译（lowering）与离散 Tick Runtime 推进 |
| 业务 `Host` 实现 | 提供实体、资源、目标筛选、空间查询、运动与效果执行能力 |
| `gameplay/skill/combat` | 纯战斗公式与数值计算 |
| `gameplay/skill/combatcomponent` | 将战斗状态接入 Entity / DAO，并提供 `HostAdapter` |
| `gameplay/attribute` | 通用属性聚合与计算 |
| `infra/base/spatial` | 空间索引与查询基础库（Skill 不直接绑定特定地图，查询经由 Host） |
| `gameplay/skill/skillsync` | 组织技能的状态流与表现流 |
| `gameplay/skill/skillcompose` | 构造并校验组合技能契约 |

## 编译与 Host 实现契约

技能从定义到生效依次经过：DSL 解析校验 → lowering 编译 → 注册至 Runtime → 施放 → 按 Tick 推进 → Host 执行效果并输出状态/表现增量。

编译期会立即拒绝缺失能力或非法上下文，因此 Host 必须如实声明所支持的能力；若对 Host 做了装饰包装，包装层必须透传全部可选能力接口。

业务 Host 回调必须满足四条规则：

1. **确定性**：同输入产出同结果，技能随机数由业务提供可复放输入。
2. **非阻塞**：不在回调中执行网络或磁盘阻塞 I/O。
3. **无违规重入**：不从效果回调非法重入当前 Runtime 推进。
4. **`StopSpawn` 幂等**：Runtime 重试停止衍生物时可能重复调用。

### 使用 `combatcomponent.HostAdapter`

`combatcomponent.HostAdapter` 仅覆盖战斗数值相关能力：伤害、治疗、护盾、资源变更、属性/资源读取与扣费（`PayCosts`）。接入时将其嵌入业务 Host 并委托对应命令；目标筛选、空间移动、衍生物与召唤仍由业务 Host 实现。

## 衍生物（Spawn）与召唤（Summon）

- **Spawn**：由 Skill Runtime 驱动的飞行物、区域、光束、位移、环绕等，从创建后的下一个 Tick 开始推进（不受原施法是否已结束影响）。
- **Summon**：由业务 Host 创建并管理的真实游戏单位，其自身实体同步由业务负责，Spawn 状态流仅表达衍生物本身。`minion` 类型衍生物的生命周期跟随被召唤单位。
- **停止重试与放弃**：所有停止衍生物的入口走统一重试流程。当宿主拒绝停止时，Runtime 在后续 Tick 有限次重试；待停止队列超过 `MaxStopPendingSpawns`（默认 256）时，优先将最早耗尽重试（否则最早仍在重试）的条目转为放弃状态，之后 Runtime 不再负责停止，由宿主按场景生命周期回收资源。

## 驱动方式与事务边界

### 推进器与驱动解耦

Runtime 推进与 Buff 过期彼此独立，共用同一 `skill.TickClock`，通过 `skill.Driver` 接入驱动方：

| 推进对象 | 推进器 | Nest 实体（心跳驱动） | 房间定步长循环 |
| --- | --- | --- | --- |
| 技能 Runtime | `skill.Stepper` | `combatcomponent.NewRuntimeBeat` | 每拍直接调用推进器 |
| 战斗组件 Buff | `CombatComponent.DriveBuffs` | `CombatComponent.AttachBeat` | 每拍直接调用推进器 |

> Skill Runtime 不会代为推进 `CombatComponent` 的 Buff，两者须各自挂接驱动。

### Nest 事务回滚边界

Skill Runtime **不在** Nest DAO 的自动回滚范围内：当 handler 失败回滚时，战斗 DAO 会随实体事务恢复，但 Runtime 中的冷却、弹药、施法、proc 与 Spawn 账本仍保留已执行状态。编写 handler 时，应将变更 Runtime 的调用放在前置业务校验通过之后的最后步骤。

## 同步、表现与 Checkpoint 版本

- **`skillsync`**：统一管理状态流与表现流，均遵循可靠有序与基线恢复契约；隐私字段由业务 projector 裁剪，恢复优先回放 journal，Import 会生成新 checkpoint 代际，空闲回收由 Coordinator 控制。关闭 observer 不会撤回已发出且在途的 Publish。
- **版本标识**：三类版本彼此独立，不兼容旧格式 checkpoint（直接拒绝）：

| 版本项 | 当前值 |
| --- | --- |
| JSON Wire Schema | `roost.skill/v2` |
| 编译器语义版本 | `skillv2-compiler-2` |
| Runtime Checkpoint 版本（`RuntimeCheckpointVersion`） | `10` |

## 限制

- 框架不自动证明跨平台的浮点、物理与业务 Host 逻辑逐位一致；需要严格回放确定性时，须由业务保证 Host 与随机源可复放。
- 除上述事务边界与 `HostAdapter` 范围外，已放弃的 Spawn 不会自动销毁宿主侧资源，须随场景清理逻辑一并回收。
