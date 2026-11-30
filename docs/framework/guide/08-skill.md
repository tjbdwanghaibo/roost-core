# 游戏技能、战斗与空间

这里的技能（Skill）指游戏里的火球、治疗、召唤这类技能。框架把用 JSON 写的技能定义编译成执行计划，由 Runtime 按离散 tick 推进；游戏世界通过 Host 接口提供实体、目标、伤害这些实际能力。要给游戏加技能、把技能接到战斗属性和 buff 上，或者把施法状态同步给客户端时，读这一篇。

名词不熟的话先读[入门](../../GETTING-STARTED.md)。类型和实现细节在[实现篇](../impl/08-skill.md)。DSL 写法、效果和 Host 参数见[技能专项手册](../../skill/README.md)。

## 先跑火球示例

火球示例不依赖外部服务。它在独立模块 `gameplay/skill/examples` 里，要先进入这个目录：

```sh
cd gameplay/skill/examples
GOWORK=off go run ./fireball
```

输出以 `cast status: finished`、`target hp: 75`、`caster mana: 25` 开头，随后是冷却条目和 Host 事件。

跑通以后再读 Host。读代码时分清三样东西：

- **技能定义**：描述技能的 JSON。
- **执行计划**：技能定义编译后的结果。
- **施法**：Runtime 里一次正在进行的施放。

## 包的分工

| 包 | 职责 |
| --- | --- |
| `gameplay/skill` | 编译 DSL，在离散 tick 上推进 Runtime |
| Host（业务实现） | 提供实体、资源、目标、运动和效果的业务能力 |
| `gameplay/skill/combat` | 战斗计算 |
| `gameplay/skill/combatcomponent` | 把战斗状态接到实体和 DAO 上 |
| `gameplay/attribute` | 属性计算 |
| `infra/base/spatial` | 空间查询 |
| `gameplay/skill/skillsync` | 组织技能的状态流和表现流 |
| `gameplay/skill/skillcompose` | 为组合已编译的技能构造并校验组合契约 |

skill 不直接依赖哪一种地图实现。空间查询都经过 Host。

## 从技能定义到施法

一个技能从写好到生效，经过这几步：

1. 解析并验证 DSL。
2. lowering，生成编译后的执行计划。
3. 把计划注册到 Runtime，然后施放。
4. Runtime 按 tick 推进。
5. Host 执行效果，产生状态增量和表现增量。

编译期会尽早拒绝缺失的能力和非法的上下文。所以 Host 必须如实声明自己有哪些能力。如果你包装了一层 Host，包装层也要把可选接口转发下去。

## 实现 Host 回调

Host 回调要满足这几条：

- 结果确定。
- 不阻塞。
- 不做违规的重入。
- `StopSpawn` 幂等。Runtime 重试停止时，可能对同一个衍生物再停一次。

技能里用到随机数时，由业务提供可以复放的输入。

`combatcomponent.HostAdapter` 只实现 Host 里战斗效果的部分：伤害、治疗、护盾和资源命令，属性和资源读取，以及支付费用（`PayCosts`）。它要嵌进业务 Host 里使用，由业务 Host 把它认得的命令委托过去。选目标、运动、衍生物和召唤仍由业务 Host 自己实现。它没有 `MemoryHost` 的全部能力。

## 衍生物和召唤

**Spawn**（衍生物）是由 Runtime 驱动的飞行物、区域、光束、位移、环绕等。**Summon**（召唤）是由 Host 创建和管理的真实单位。minion 是一类衍生物，生命周期跟随召唤出的单位。

召唤单位自己的实体同步由业务负责。Spawn 状态流里的信息不足以代表这个单位的完整状态。

衍生物从召唤后的下一个 tick 开始推进，施法还没结束时也一样。

所有停止衍生物的入口走同一套处理。宿主拒绝停止时，Runtime 会在后续 tick 上有限次重试，并保留这条记录。待停止的条目超过 `MaxStopPendingSpawns`（默认 256）时，最早一条已重试耗尽的记录会被转成放弃状态。没有重试耗尽的记录时，转的是最早一条仍在重试的。放弃后 Runtime 不再负责停它。

## 处理 handler 失败

Skill Runtime 不在 Nest DAO 的回滚范围里。handler 失败时，cooldown、ammo、施法、proc 和 Spawn 的账本都不会自动回退。

战斗 DAO 不一样，它随实体事务一起恢复。写 handler 时要分清这两类状态。

## 推进技能和 Buff

Buff 到期和 Runtime 推进的规则写在与驱动无关的推进器里：

| 推进器 | 推进对象 |
| --- | --- |
| `skill.Stepper` | 技能 Runtime |
| `CombatComponent.DriveBuffs` | 战斗组件的 buff |

推进器通过 `skill.Driver` 接口通知驱动方，两者共用同一个 `skill.TickClock`。

心跳只是驱动方式之一。按你的场景选：

| 场景 | 做法 |
| --- | --- |
| Nest 快池上的实体 | 用心跳驱动：`CombatComponent.AttachBeat`、`combatcomponent.NewRuntimeBeat` |
| 房间自己的定步长循环 | 直接调用推进器 |

Runtime 不会替战斗组件推进 buff。两者各自由自己的驱动推进。

完整的 API 和示例代码见[时间与定时器](10-time.md)里“技能与 Buff：推进与驱动”一节。

## 同步状态与表现

`skillsync` 组织状态流和表现流。表现流和状态流一样，遵守可靠有序和基线恢复的契约。

隐私字段由业务的 projector 裁剪。

恢复时优先用 journal。Import 会产生新的 checkpoint 代际。空闲清理统一由 Coordinator 控制。

## 保存和恢复 Runtime

当前 Runtime checkpoint 的格式版本是 10（`RuntimeCheckpointVersion`）。旧格式的 checkpoint 会被拒绝。

技能相关的版本有三种，各自独立变化：

| 版本 | 当前值 |
| --- | --- |
| JSON wire schema | `roost.skill/v2` |
| 编译器语义版本 | `skillv2-compiler-2` |
| Go 模块版本 | roost-core 的 tag，技能包随它一起发布 |

## 限制

- 框架不能从同一份 DSL 自动证明跨平台的浮点、物理和宿主逻辑是确定的。需要确定性时，业务自己保证 Host 和随机输入可复放。
- handler 回滚不会撤销 Runtime 里的变化。施法、冷却、弹药等账本仍按已执行的状态保留。改 Runtime 的输入放在 handler 的最后一步。
- 衍生物进入放弃状态后，Host 侧的资源不一定已经消失。宿主要按场景生命周期自己清理。
- 关闭 observer 不会撤回已经发出、还在途中的 Publish。
- `HostAdapter` 只覆盖战斗效果。选目标、运动、衍生物和召唤要业务 Host 自己实现。
