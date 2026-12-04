# Skill API 与最小接入

这篇讲游戏内技能系统 `gameplay/skill` 的接入方法：怎么写一个技能定义，怎么把它编译成可执行的计划，怎么接上你自己的游戏世界。接入新技能或排查技能问题时查这篇。

技能系统的职责和例子见 [Skill 的职责与例子](../gameplay/combat-and-space.md)。DAO、事务、Host 这些概念不熟的话，先读[入门手册](../getting-started/quickstart.md)。

## 包和版本标识

业务代码只依赖一个包：

```go
import "github.com/tjbdwanghaibo/roost-core/gameplay/skill"
```

旧的 `/skillv2` Go 包和兼容别名都已经不存在。Go 包路径和技能定义的协议版本是分开管理的：

| 标识 | 当前值 | 用途 |
| --- | --- | --- |
| Go import | `github.com/tjbdwanghaibo/roost-core/gameplay/skill` | 业务编译期依赖，保持稳定 |
| JSON schema | `roost.skill/v2` | 技能定义的 wire 格式，每个定义都必须写 |
| compiler semantics | `skillv2-compiler-2` | 用于 gameplay digest、checkpoint、回放和契约校验 |
| module | `github.com/tjbdwanghaibo/roost-core` | Go module，随 v1.x tag 发布 |

不要从 import path 推断 schema，也不要自己改写 compiler semantics。

## 写一个技能定义

下面是一个需要短暂准备的火球：提交后消耗法力，对目标造成伤害，然后结束施法。

- `activation` 描述技能怎么开始。
- `input_schema` 说明输入是一个实体目标。
- `phases` 描述执行步骤。

**tick** 是离散的逻辑步，不等于毫秒。实际频率由游戏的推进方式决定。

这段 JSON 和[火球示例](../../gameplay/skill/examples/fireball/main.go)里的一样，仓库测试会用真实的 `Parse` 和 `Compile` 检查它。可以先照着跑通，再逐项改参数。

```json
{
  "schema": "roost.skill/v2",
  "id": "skill.demo.fireball",
  "name": "Fireball",
  "description": "Windup, commit, then burn the target.",
  "activation": {
    "type": "active",
    "policy": {"mode": "tap"},
    "cast_window": {
      "windup_ticks": 3,
      "commit_tick": 2,
      "recovery_ticks": 2,
      "movement": "locked",
      "turning": "allowed",
      "interrupt_tags": [],
      "refund_before_commit": true
    }
  },
  "input_schema": {"type": "entity"},
  "cooldown_ticks": 20,
  "global_cooldown_ticks": 8,
  "costs": [{"resource": "mana", "amount": 5}],
  "memory": {},
  "initial_phase": "cast",
  "phases": [{
    "id": "cast",
    "timeout_ticks": 0,
    "on": {"enter": {"flow": "sequence", "steps": [
      {"flow": "effect", "effect": {
        "type": "damage", "target": "$input.target",
        "amount": 25, "damage_type": "magic", "element": "fire"
      }},
      {"flow": "finish", "reason": "done"}
    ]}}
  }]
}
```

## 解析、编译、施放

```go
definition, err := skill.Parse(rawJSON)
if err != nil {
    return err
}

environment := skill.DefaultCompileEnvironment()
program, diagnostics := skill.Compile(definition, environment)
for _, diagnostic := range diagnostics {
    if diagnostic.Severity == skill.DiagnosticError {
        return fmt.Errorf("compile %s: %s", diagnostic.Path, diagnostic.Message)
    }
}
if program == nil {
    return errors.New("skill compile failed")
}

host := newGameHost(environment) // 生产项目实现 skill.Host
runtime := skill.NewRuntime(host, skill.RuntimeOptions{MatchSeed: matchSeed})
_, err = runtime.Activate(program, skill.CastInput{Caster: caster, Target: target})
```

`newGameHost` 代表你自己的 Host 构造函数。能直接运行的完整版本在 [examples/fireball](../../gameplay/skill/examples/fireball/main.go)，它用内置的 `MemoryHost` 当世界。

## 四个核心对象

| 对象 | 是什么 |
| --- | --- |
| `Definition` | 严格解析后的 wire 定义，不是运行时对象 |
| `CompileEnvironment` | 属性、资源、状态、伤害、Visual 等权威目录，以及容量上限 |
| `Program` | 经过静态证明和 lowering 的不可变执行计划，可以缓存，用 digest 标识 |
| `Runtime` | 确定性调度器，持有 cast、cooldown、spawn、state、checkpoint 和事件游标 |

## 实现 Host

生产游戏要自己实现 `skill.Host`。世界查询、效果提交、revision 和权限判断全部经过这个接口。

Runtime 调用 Host 时持有自己的锁，所以 Host 要满足：

1. 不重入同一个 Runtime。
2. 不做无界 I/O，不等 channel，不拿可能长时间阻塞的跨实体锁。
3. revision 和请求相同时，返回相同的结果。
4. 查询和提交都做 authority 和 revision 校验。
5. 可预期的玩法失败编码成类型化结果返回，基础设施故障作为 error 返回。

完整的接口约束写在 `gameplay/skill/host.go` 的注释里，架构和同步流程见 [Skill 的职责与例子](../gameplay/combat-and-space.md)。

## Host 能力表

**Host 能力表**记录“这个项目的 Host 能读什么、支持什么”。编译器、Runtime 和 Host 共用这一张表。它随 `CompileEnvironment` 下发，并算进 authority digest。

表有八列。前两列直接取自 Gameplay catalog，后六列写在 `environment.Host`（类型 `skill.HostCapabilityCatalog`）里。`skill.HostCapabilityTableOf(environment)` 把两部分拼成完整的表。

| 列 | 诊断里的名字 | 来源 | 可选取值 |
| --- | --- | --- | --- |
| 可读属性 | `attribute` | catalog 里 `Readable` 的属性 | 由 catalog 定义 |
| 资源 | `resource` | catalog 里的全部资源 | 由 catalog 定义 |
| 衍生物 kind | `spawn_kind` | `SpawnKinds` | `dash`、`orbit`、`projectile`、`area`、`beam`、`minion` |
| motion 步骤 | `motion_step` | `MotionSteps` | `frame`、`steering`、`offsets`、`collision`、`carry`、`completion` |
| 只交给 Host 的衍生物数值字段 | `spawn_numeric_field` | `SpawnNumericFields` | `turn_rate_mdeg_per_tick`、`return_speed_bp`、`collision_force` |
| 资源 operation | `resource_operation` | `ResourceOperations` | `set`、`add`、`spend`、`sub` |
| 属性修正 operation | `modifier_operation` | `ModifierOperations` | `add`、`mul_bp` |
| 召唤物 | `summon` | `Summon`（布尔值） | Host 需要实现 `OwnedEntityRuntimeHost` |

手写环境的 Host 段时，`Revision` 不能为空。声明了 `minion` 衍生物就必须同时声明召唤物。

默认环境 `DefaultCompileEnvironment()` 声明了全部能力，`MemoryHost` 也全部实现。只用这两者的项目不需要改代码。

### 编译报 HOST_CAPABILITY_MISSING

技能定义用到表外的取值时，编译报 `HOST_CAPABILITY_MISSING`，消息会点名缺的那一项，例如：

```text
environment host capability table lacks motion_step "collision"
environment host capability table lacks summon
```

这说明这个项目的 Host 不支持这项能力，定义本身没写错。处理办法是换一种写法，或者让 Host 实现它，再在环境里声明。

运动衍生物总是需要 `frame`、`steering`、`offsets`、`completion` 四个步骤，因为 Runtime 每一步都会发。`collision` 和 `carry` 只有定义里写了才需要。

### 让 Host 声明能力

`skill.Host` 接口包含 `HostCapabilities() skill.HostCapabilityTable`，漏写会编译不过。每个 Host 都声明自己的表。包装别的 Host 的类型，转发被包装者的表。

业务至少要写两处代码。下面的 `h.combat` 代表你持有的 `combatcomponent.HostAdapter`：

```go
// 1) Host 声明能力：战斗部分交给 HostAdapter，自己负责的部分（运动、衍生物、召唤物）列出来合并。
func (h *GameHost) HostCapabilities() skill.HostCapabilityTable {
	own := skill.HostCapabilityTable{HostCapabilityCatalog: skill.HostCapabilityCatalog{
		Revision: "game-host-1", SpawnKinds: []string{"projectile", "area"},
		MotionSteps: []string{"frame", "steering", "offsets", "completion", "collision"},
	}}
	return skill.MergeHostCapabilities(h.combat.HostCapabilities(), own)
}

// 2) 装配时：环境的 Host 段取自 Host 的表，重算摘要后再编译。
environment.Host = host.HostCapabilities().HostCapabilityCatalog
environment.Digest = skill.AuthorityDigest(environment)
```

如果环境的 Host 段是手写的，启动时调用 `skill.HostSupportsEnvironment(host, environment)` 核对一次，有缺项就拒绝启动。

对表外的属性 handle 或资源名，Host 要返回错误，不能当成 0。

### Runtime 的准入检查

Program 第一次在某个 Runtime 上启动、注册、入队被动，或者从 checkpoint 恢复时，Runtime 会核对它需要的能力都在 Host 的表里。缺项时返回 `skill.ErrHostCapabilityMissing`，它同时也是 `ErrHostContractViolation`。所以缺能力会在准入时暴露，不会等到施法中途、扣费之后才失败。

### 在测试里核对 Host

在测试里加一行：

```go
err := skill.CheckHostCapabilities(host, environment.Gameplay, skill.HostCapabilityProbe{Entity: probe})
```

它按 Host 声明的表逐项调用 Host，确认声明和行为一致，返回的错误列出全部不一致项。`probe` 是一个存活的实体，带着声明的全部属性和资源，值为零即可。`HostCapabilityProbe` 还有一个 `SpawnID` 字段，是探针衍生物的 ID，不能和世界里已有的衍生物冲突，为 0 时用 `1<<40`。

## 数据与升级

- 技能 JSON 进入目录之前必须经过 `Parse` 和 `Compile`。运行时不解释未经验证的 JSON。
- 不要自己跨版本序列化 `Program`。持久化的是源定义、环境 identity 和 gameplay digest。
- 从 checkpoint 恢复时，Program resolver、Host authority、world revision 和 checksum 都必须匹配。
- 客户端同步用 `skillsync` 的 manifest、state、presentation 三条流，不直接发送 Runtime 的私有结构。

## 下一步

| 角色 | 读什么 |
| --- | --- |
| 技能作者 | [README 里的完整火球示例](../../gameplay/skill/README.md) |
| Host 开发 | [施法语义与战斗接入](skill-casting-and-combat.md) |
| 同步开发 | [Visual 与数据同步生产指南](visual-sync-production-guide.md) |
| 框架维护 | [实现学习手册](skill-implementation-guide.md) |

## 限制

- `MemoryHost` 只适合示例、编译验收和确定性参考测试。生产游戏要实现自己的 `Host`。
- Host 声明的能力表在 Host 的生命周期内不能变化。Runtime 会缓存已通过准入的 Program。
- `CheckHostCapabilities` 会真的调用 Host：读属性和资源、付零费、施加中性修正、步进并停止一个探针衍生物。只在测试世界上跑，不要对线上世界跑。
