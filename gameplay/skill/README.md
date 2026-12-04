# skill

服务器权威的 2D 技能框架。你用 JSON 写技能，编译器检查通过后产出不可变的 **Program**，**Runtime** 按 tick 执行它，对游戏世界的所有读写都经过你实现的 **Host** 接口。全程是 int64 定点运算，同样的输入能逐位回放出同样的结果。

需要火球、光环、引导、蓄力、召唤物、被动触发这类技能，并且要求服务器说了算、战斗可回放时用它。它不依赖具体的游戏服务器、渲染器和传输层。

先跑一个现成的例子：

```bash
cd gameplay/skill/examples && go run ./fireball
```

包路径是 `github.com/tjbdwanghaibo/roost-core/gameplay/skill`，随 roost-core 一起发布。技能 JSON 的 schema 是 `roost.skill/v2`，编译器语义修订是 `skillv2-compiler-2`，这两个标识和 Go 导入路径各自独立变化。

第一次接入先读[稳定 Skill API 与最小接入](../../docs/skill/skill.md)。其余专题在 [Skill 专项手册](../../docs/skill/README.md)里按用途列出。

## 包

| 包 | 作用 |
| --- | --- |
| `skill` | 核心。严格解析 JSON、编译、不可变 Program、确定性 Runtime、`Host` 接口。带参考宿主 `MemoryHost`、checkpoint、回放、表现计划和表现事件 |
| [`combat`](combat) | 战斗数学，没有外部依赖，可以单独用。`AttributeSet` 聚合属性，`BuffContainer` 管叠层、驱散、免疫和韧性，`ResolveDamage` 是 twelve_stage_v1 十二段定点伤害管线，`ChanceRoll` 用 HMAC 把暴击、闪避概率掷成确定的结果。`MemoryHost` 直接跑这份代码 |
| [`combatcomponent`](combatcomponent) | 把 `combat` 接到 roost-core 的实体上。`CombatDao` 带脏跟踪和持久化，逆操作由它自己登记。`CombatComponent` 只通过 DAO 改状态，`ProjectAttributes` 用来装“属性写到哪个伤害字段”的投影。`HostAdapter` 实现 `skill.Host` 的战斗部分：伤害、治疗、护盾、资源命令，属性和资源读取，`PayCosts`。`StatusBridge` 把 status 和属性修饰命令落到 buff 容器 |
| [`skillcompose`](skillcompose) | 技能组合的契约和策略。只通过 Program 的 Inspector 读编译结果，检查候选技能有没有超出授予的能力、预算和因果连通性 |
| [`skillsync`](skillsync) | 客户端同步协议。manifest、state、presentation 三类强类型记录，服务端 `Coordinator`，客户端 `Applier`，底层是 `framework/sync/syncstream` |

[examples/](examples) 里有三个可运行的工程：`combat`、`fireball`、`statusbridge`。在 `examples` 目录下用 `go run ./<名字>` 运行。

要在自己的工程里用，新建一个空目录：

```bash
mkdir skill-demo && cd skill-demo
go mod init skill-demo
go get github.com/tjbdwanghaibo/roost-core@latest
```

## 只用 combat 算一次伤害

这一段不需要 Runtime，也不需要 JSON。

```go
package main

import (
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func main() {
	const attrArmor = combat.AttributeID(1)

	// 属性集：base + 修饰器，结果与授予顺序无关。
	attributes := combat.NewAttributeSet()
	attributes.SetBase(attrArmor, 30)

	// Combatant 是伤害管线读写的平铺定点数值块；用 Observe 把属性投影进去。
	target := &combat.Combatant{Alive: true, Health: 500, MaxHealth: 500}
	attributes.Observe(func(id combat.AttributeID) {
		if id == attrArmor {
			target.Armor = attributes.Current(attrArmor)
		}
	})

	// Buff 容器：叠层/驱散/免疫/韧性，LinkAttributes 让 buff 自动物化为属性修饰。
	buffs := combat.NewBuffContainer()
	buffs.LinkAttributes(attributes)
	buffs.Apply(combat.BuffSpec{
		ID: 7, Tags: []combat.Tag{"defense"}, DurationTicks: 100,
		Modifiers: []combat.Modifier{{Attribute: attrArmor, Flat: 20, RateBP: 1000}}, // +20 且 +10%
	}, 0, 99)

	// 一次伤害解析：随机性外置，闪避/暴击作为预掷事实传入（这里都为 false）。
	source := &combat.Combatant{Alive: true, Health: 400, MaxHealth: 400}
	outcome, ok := combat.ResolveDamage(source, target,
		combat.DamageInput{Amount: 200, Type: combat.DamageTypePhysical, CanCritical: true}, nil)

	fmt.Printf("ok=%v armor=%d result=%s dealt=%d targetHP=%d\n",
		ok, target.Armor, outcome.Result, outcome.HealthDamage, target.Health)
}
```

输出：

```text
ok=true armor=55 result=hit dealt=129 targetHP=371
```

护甲是 (30+20)×1.10 = 55。物理减伤系数是 10000/(10000+100×55)，所以 200 点打出 129 点。每一步都是整数运算，可以手算核对。

## 从 JSON 跑一次完整施法

下面是一个带施法窗口、冷却、全局冷却和法力消耗的火球，从 JSON 一路跑到伤害落地。

```go
package main

import (
	"fmt"

	skill "github.com/tjbdwanghaibo/roost-core/gameplay/skill"
)

const fireballJSON = `{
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
}`

func main() {
	// 1. Parse：严格 wire 解析（未知字段、重复键、尾随数据都会被拒绝）。
	definition, err := skill.Parse([]byte(fireballJSON))
	if err != nil {
		panic(err)
	}

	// 2. Compile：编译环境提供属性/资源/状态等权威目录，产出不可变 Program。
	environment := skill.DefaultCompileEnvironment()
	program, diagnostics := skill.Compile(definition, environment)
	for _, diagnostic := range diagnostics {
		fmt.Println("diagnostic:", diagnostic)
	}
	if program == nil {
		panic("compile failed")
	}

	// 3. Host + Runtime：MemoryHost 是内置参考世界；生产环境换成自己的 Host 实现。
	host := skill.NewMemoryHost(skill.AuthorityIdentity{
		Revision: environment.Revision, Digest: environment.Digest,
	})
	host.ConfigureGameplayCatalog(environment.Gameplay)
	host.UpsertEntity(skill.MemoryEntity{ID: 1, Alive: true, Health: 100, MaxHealth: 100,
		Resources: map[string]int64{"mana": 30}})
	host.UpsertEntity(skill.MemoryEntity{ID: 2, Alive: true, Health: 100, MaxHealth: 100})

	var seed [32]byte // 生产环境使用对局级随机种子
	runtime := skill.NewRuntime(host, skill.RuntimeOptions{MatchSeed: seed})

	// 4. Activate 进入 windup；Advance 推进确定性时间线（tick 为绝对时刻）。
	castID, err := runtime.Activate(program, skill.CastInput{Caster: 1, Target: 2})
	if err != nil {
		panic(err)
	}

	// windup 3 tick（commit 在 tick 2）+ recovery 2 tick => tick 5 施法完整结束。
	if err := runtime.Advance(5); err != nil {
		panic(err)
	}

	cast, _ := runtime.InspectCast(castID)
	fmt.Println("cast status:", cast.Status)                     // finished
	fmt.Println("target hp:", host.HealthForTest(2))             // 75
	fmt.Println("caster mana:", host.ResourceForTest(1, "mana")) // 25

	// 冷却与全局冷却（"$gcd"，从 commit tick 起算）都是普通冷却条目。
	for _, cooldown := range runtime.StateSnapshot().Cooldowns {
		fmt.Printf("cooldown %s: remaining %d ticks\n", cooldown.ProgramID, cooldown.Remaining)
	}

	// Host 事件流：伤害解析等世界事实。
	for _, event := range host.Events(0) {
		fmt.Printf("event tick=%d kind=%s entity=%d\n", event.Tick, event.Kind, event.Entity)
	}
}
```

输出：

```text
cast status: finished
target hp: 75
caster mana: 25
cooldown $gcd: remaining 5 ticks
cooldown skill.demo.fireball: remaining 17 ticks
event tick=2 kind=tick_advanced entity=0
event tick=2 kind=costs_paid entity=1
event tick=3 kind=tick_advanced entity=0
event tick=3 kind=damage_resolved entity=2
event tick=5 kind=tick_advanced entity=0
```

从输出能读出施法窗口的时间点：

- 法力在 commit 时支付，这里是 tick 2。
- 伤害在 windup 结束时执行，这里是 tick 3。
- 全局冷却从 commit 起算，所以 tick 5 时还剩 8−3=5。

施法被拒绝或取消时：

| 情况 | 结果 |
| --- | --- |
| commit 之前调 `Cancel`，且定义里 `refund_before_commit` 为 true | 退还消耗 |
| 施法者还在 windup、commit 或 recovery 里，又 `Activate` 另一个技能 | `ErrCasterBusy`。那个技能声明了 `"concurrent": true` 时不受这条限制 |
| 施法者还在全局冷却里 | `ErrGlobalCooldownActive` |

整条链路只有一个方向：

```text
Skill JSON → Parse（严格 wire）→ Compile（IR + 静态证明）→ Program（不可变）
           → Runtime（确定性调度）→ Host（唯一允许读写世界的接口）
```

Runtime 不会回头解析 JSON。Host 之外没有别的世界写入路径。UI 和组合系统通过 `Inspect*` 只读视图读 Program。

## 写技能定义

JSON 的解析是封闭的，写了未知字段就是解析错误。所以 `wire_*.go` 这组文件就是完整的语法定义。[testdata/](testdata) 里每个 JSON 都是能独立编译运行的样例，覆盖弹道、光环、引导、蓄力、召唤物、被动触发、时间回溯等写法。施法语义的细节见[施法语义与战斗内容电池](../../docs/skill/skill-casting-and-combat.md)。

### 顶层字段

定义在 [wire_definition.go](wire_definition.go) 和 [parse.go](parse.go)。

| 字段 | 说明 |
| --- | --- |
| `schema` | 必须是 `"roost.skill/v2"` |
| `id` / `name` / `description` | 技能身份与元信息 |
| `presentation` | 可选。视觉表现声明：图标、visual ref，见 `wire_visual.go` |
| `gameplay_tags` | 玩法标签，必须在编译环境的标签目录里 |
| `activation` | `"active"` 或被动类型。`"active"` 的 `policy` 取 `tap` / `toggle` / `hold` / `charge` / `ammo`，可以带 `cast_window` 和 `concurrent`。被动类型是 `passive_on_hit` / `passive_on_damaged` / `passive_on_kill` / `passive_on_status` / `passive_on_resource`，带 `event_filter` 和 `proc_policy` |
| `input_schema` | `none` / `direction` / `position` / `entity` / `direction_position` / `entity_position` / `two_point` / `drag` / `path` |
| `cooldown_ticks` | 技能自身冷却 |
| `global_cooldown_ticks` | 全局冷却，从 commit tick 起算。它是保留程序 id `"$gcd"` 下的一条普通冷却条目 |
| `costs` | `[{"resource": ..., "amount": ...}]`。`amount` 可以是表达式。在 commit 时原子支付 |
| `memory` | 施法内可变变量的声明：类型和默认值 |
| `persistent_state` | 跨施法持久状态的声明 |
| `initial_phase` / `phases` | 相位机。每个 phase 的 `on` 可以给 `enter` / `cancel` / `direction_changed` / `target_changed` / `release` / `pulse` 事件挂 flow。`recast`、`timeout` 事件和 `timeout_ticks` 见[限制](#限制) |

### cast_window 字段

定义在 [wire_cast_window.go](wire_cast_window.go)。

| 字段 | 说明 |
| --- | --- |
| `windup_ticks` | 前摇长度。和表达式写法互斥 |
| `windup_ticks_expression` + `windup_ticks_min` / `windup_ticks_max` | 运行时求值的前摇，比如按攻速缩放。结果会被钳进 `[min, max]`。用表达式时必须声明上下界 |
| `commit_tick` | 提交时刻：支付消耗、进入冷却和全局冷却的时间点。必须 ≤ `windup_ticks`，用表达式时必须 ≤ `windup_ticks_min` |
| `recovery_ticks`，或 `recovery_ticks_expression` + `recovery_ticks_min` / `recovery_ticks_max` | 后摇。表达式在后摇开始时求值，能看到效果执行之后的状态 |
| `movement` / `turning` | 窗口期内的移动和转向策略，如 `locked`、`allowed` |
| `interrupt_tags` | 带这些标签的事件会打断施法 |
| `refund_before_commit` | commit 之前被取消或打断时退还消耗 |

窗口表达式的结果总是被钳进声明的上下界。编译器按上下界算最坏时长，并用 `commit_tick <= windup_ticks_min` 保证先提交后执行，所以表达式算出什么都不会破坏编译期的结论。

### 表达式和量纲

- 表达式只有一组固定的算子。算术：`add` / `sub` / `mul` / `div` / `min` / `max` / `clamp` / `scale_bp`。比较：`eq` / `ne` / `lt` / `lte` / `gt` / `gte`。布尔：`and` / `or` / `not`。可选值守卫：`exists`。实现在 [compile_typecheck.go](compile_typecheck.go)。
- 每个数值都有**量纲**：ticks、world distance、basis points、combat amount、资源量等，见 [quantity.go](quantity.go)。量纲对不上是编译错误。比如 windup 表达式必须算出 ticks，`scale_bp` 的第二个参数必须是 basis points。
- 可以引用 `$caster`、`$input.target`、`$memory.<name>`、`$local.<result>.<field>` 等。`read_attribute` 读宿主属性目录里的条目，可以用 `snapshot` 指定采样点。
- 要给属性或资源目录加条目（比如加一个 `attack_haste_bp` 用来按攻速缩放前摇），做法见[施法语义与战斗内容电池](../../docs/skill/skill-casting-and-combat.md)的“在 Host 里提供攻速属性”一节。改完目录要重算摘要：`environment.Digest = skill.AuthorityDigest(environment)`。

## 看懂编译检查

[compile.go](compile.go) 按固定顺序跑 17 个编译阶段，随后 `Compile` 完成 lowering。后面的阶段依赖前面的阶段已经确定了名称、类型和作用域，顺序不能换。诊断会带上源路径，比如 `$.phases[0]...`。

| 阶段 | 检查什么 |
| --- | --- |
| `normalize` | 把 wire 定义转成封闭 IR，记录源路径 |
| `shape` | Flow / Effect / Select / Spawn 的结构合法。只接受 Runtime 和 Host 实际会执行的取值；不会传给 Host 的字段、两个参考 Host 都拒绝的操作和时长在这里拒绝 |
| `authority_capability` | 环境目录里的 handle 和 key 各自唯一。属性、资源、状态、伤害类型、元素等字符串（包括 effect、filter、cost 里的引用）都要能解析到 `CompileEnvironment` 的权威 Handle，不在目录里就拒绝 |
| `gameplay_tags` / `input_state` / `temporal` | 标签类别、施放输入、Persistent / Shared State 和时间快照合法 |
| `type_snapshot` / `effect_result_scope` | 值类型、量纲、快照采样点正确。可选值必须有 `exists` 守卫。effect result 只能在它的作用域里读 |
| `graph` | phase / flow 图可达，没有非法跳转 |
| `memory` | 每个 memory 在读之前一定已经初始化 |
| `lifetime_ownership` | 生命周期和拥有关系有界，不会留下没人管的召唤物或过程 |
| `motion` | 运动参数在能力目录允许的范围内 |
| `event_proc` | 被动触发的递归深度和同根事件保护有界 |
| `identity_random` | 每个随机点静态编号，身份稳定 |
| `budget` | 最坏情形下的执行预算（操作数、任务数）有上界 |
| `visual` | 表现资产只引用目录允许的类别、主题和元素 |
| `lower` | 确认前面的检查全部完成，可以进入 lowering |

编译出的 `Program` 是只按索引执行的不可变计划，名称已经换成 Handle、MemoryIndex、OperationIndex。同一份定义加同一个环境，得到同一个 gameplay digest。checkpoint、同步协议和组合契约都用这个 digest 校验身份。

## 实现 Host

Runtime 和 Host 的分工：

| 归谁 | 管什么 |
| --- | --- |
| Runtime | cast 生命周期（windup、commit、recovery、打断、退款），互斥和全局冷却，冷却、弹药、蓄力、引导、光环策略，调度器，memory 和 persistent state，随机，proc 账本，checkpoint |
| Host | 实体、属性、位置、空间查询，伤害、治疗、状态的落地，衍生物每一步的世界事实 |

你的应用拥有玩法目录（catalog）并实现 `skill.Host`。`Host` 的实现要遵守六条约定，全文在 [host.go](host.go) 的接口注释里：

1. 所有 Host 方法都在 Runtime 持锁时调用，调用严格串行。Host 不用自己做并发防护。
2. **Host 方法里不能回调 Runtime**（`Activate`、`Advance`、`Cancel`、`StateDeltas` 等）。Runtime 的锁不可重入，回调就是死锁。世界对技能效果的反应放进 `Events`，Runtime 会在确定的时点来取。
3. **Host 方法不能阻塞**在 channel、别人持有的锁或无界 I/O 上。一次阻塞会卡住这个 Runtime 上的所有施法者。
4. 返回结果必须只由“给定 revision 下的世界状态”决定。墙钟、map 遍历顺序、goroutine 时序都不能影响结果。回放和 checkpoint 恢复会重发同样的调用，必须得到同样的回答。
5. `StopSpawn` 必须幂等。结果未知时 Runtime 会重试同一个停止请求。
6. `HostCapabilities` 要如实声明。包装别的 Host 时，除了转发能力表，还要转发它实际支持的所有可选接口。

查询和命令都带着期望的 world revision。Host 发现 revision 对不上时返回 `ErrRevisionUnavailable`，拒绝这次读写。

Program 需要的能力不在 Host 声明的表里时，Runtime 在扣任何费用之前返回 `ErrHostCapabilityMissing`。

## 接进 roost 实体

`combatcomponent` 把战斗状态做成实体组件：带脏跟踪、可持久化，handler 回滚后字节一致。`HostAdapter` 和 `MemoryHost` 跑的是同一份十二段伤害管线：

```text
target_validity → immunity → avoidance → damage_type → penetration → element
→ modifiers → critical → caps → shield → health → aftermath
```

两种宿主发出的事件词表也相同（`damage_resolved`、`combat_hook_*`、`shield_absorbed` 等），proc 过滤器的行为一致。

你的业务 Host 持有一个 `HostAdapter`，把战斗命令和读取委托给它。`HostAdapter.Apply` 和 `Read` 多返回一个 handled 布尔值，为 false 表示这不是战斗命令或战斗读取，要由业务 Host 自己处理。`Select`、运动、衍生物和召唤留在业务 Host 里实现。能力表用 `skill.MergeHostCapabilities` 把 `HostAdapter.HostCapabilities()` 和你自己负责的部分合起来声明。给 `HostAdapter.Status` 挂上 `StatusBridge` 后，status 域命令（Status / Remove / Dispel / AttributeModifier）会按 status 目录落到 buff 容器。

在 Nest handler 里推进 Runtime 时按这个顺序写：

1. 先做完所有可能让 handler 返回错误的业务校验。
2. 再推进 Runtime。扣费交给 Runtime 的 commit 路径，它会调 `Host.PayCosts`。不要在 Runtime 之外先手工扣资源。
3. 失败用 Runtime 自己的终态表达：定义里的预期失败结果分支，或 `CastFailed`。推进 Runtime 之后不要再让 handler 失败。

原因见[限制](#限制)的第 4 条。完整的规则在[施法语义与战斗内容电池](../../docs/skill/skill-casting-and-combat.md)的“Runtime 不在事务里”、“确定性掷点（暴击/闪避概率 → 事实）”和“推进 buff 到期”三节。

## 同步给客户端

`skillsync` 定义三条流：

| Topic | 内容 | 可靠性 | 恢复 |
| --- | --- | --- | --- |
| `roost.skill.manifest` | Program 的 `PresentationPlan`（视觉表和挂载计划）。按 PresentationDigest，每个身份发一次 | 必须可靠 | 重发 Full |
| `roost.skill.state` | `RuntimeStateSnapshot` 全量，或 `StateMutation` 增量 | 必须可靠 | 历史连续就 replay，否则发 Full |
| `roost.skill.presentation` | cast / effect 的播放指令 | 可靠、有序，缺口需要恢复 | 短历史 replay，过期后 reset |

客户端按 Program 身份取一次 `PresentationPlan`，对局中消费增量的 `PresentationEvent`。

玩法修改先由 Host 成功提交，然后才产生 effect 表现事件。cast 表现只在 commit 之后产生。所以客户端不会看到一个被服务器拒绝的效果。

服务端的 `Coordinator` 负责可见性过滤和 durable outbox。可见性按封闭的字段集过滤，可以选择默认拒绝。客户端的 `Applier` 校验 epoch、schema、sequence 和 manifest，然后事务性地应用。

全局冷却也走这条通道。它是 `"$gcd"` 下的普通冷却条目，客户端按普通冷却渲染就行。多次提交时取最晚的到期时间。

完整的发布和恢复流程见[游戏技能、战斗与空间](../../docs/gameplay/combat-and-space.md)和 [Visual 与数据同步生产指南](../../docs/skill/visual-sync-production-guide.md)。

## 回放和恢复

确定性靠下面几件事保证：

- 全部是 int64 定点运算，没有 float。热路径用 128 位中间积的无分配定点算术（[fixed_math.go](fixed_math.go)），结果和 big.Int 参考实现逐位一致。三角函数是定点 CORDIC：[spawn_motion.go](spawn_motion.go) 的 `motionSinCos`，输入毫度角，输出百万单位向量。
- 随机是 HMAC 派生的纯函数，没有全局 RNG 状态。施法密钥由 `HMAC(matchSeed, digest, caster, castSequence)` 派生，再按编译期编号的 random site 和调用序号求值，见 [runtime_random.go](runtime_random.go)。
- 随机选目标时，Runtime 给每个候选算 `HMAC(castKey, randomSite, invocation, stableID)` 分数，按分数排序取样。`stableID` 来自候选自身，比如实体 ID。所以 Host 用什么顺序返回候选都不影响选中谁。
- 调度顺序稳定。`Advance` 按（到期 tick，稳定序）消费任务，并行 flow 的分支按声明顺序提交。

要保存和恢复 Runtime，用 checkpoint：

- `Runtime.Checkpoint()` 产出带版本号和 SHA-256 校验的镜像。
- `RestoreRuntime` 会校验 Host 的 revision 和 authority、Program 的 digest，全部匹配才恢复。实现在 [runtime_checkpoint.go](runtime_checkpoint.go)。

## 读源码

源码阅读路线见 [Skill 当前实现学习手册](../../docs/skill/skill-implementation-guide.md)。想直接看某个机制，从这些文件进去：

| 想看什么 | 文件 | 要点 |
| --- | --- | --- |
| 状态增量是怎么产生的 | [runtime_mutation.go](runtime_mutation.go) | 每个公开写入口都包在 `beginStateMutationLocked` / `commitStateMutationsLocked` 之间。写路径直接登记脏对象，提交时只对脏集合生成 `StateMutation`。测试里打开 `stateMutationVerifyIncremental` 后，每次增量提交都和全量快照 diff 比对，不一致就 panic |
| 随机选择 | [runtime_random.go](runtime_random.go)、[runtime_select.go](runtime_select.go) | 按候选的 HMAC 分数排序 |
| 全局冷却 | [runtime_cast_window.go](runtime_cast_window.go) | `globalCooldownProgramID`，即 `"$gcd"` |
| 窗口表达式的钳制 | [wire_cast_window.go](wire_cast_window.go)、[runtime_cast_window.go](runtime_cast_window.go) | 运行时结果钳进 `min` / `max` |
| 伤害管线和两种宿主 | [combat/damage.go](combat/damage.go)、[memory_host_combat.go](memory_host_combat.go)、[combatcomponent/adapter.go](combatcomponent/adapter.go) | 管线只实现一次，两种宿主共用 |

## 依赖方向

依赖方向是固定的。任何指向具体游戏、渲染器或网络实现的反向依赖都算越界。

```text
framework/sync/syncstream        （通用可靠流：Observer/Packet/序号/ACK/恢复；Packet ↔ NATS/JetStream 编码）
        ^
        |
gameplay/skill/skillsync
        ^
        |
gameplay/skill  ←  gameplay/skill/combat（零依赖，可单独使用）
        ^
        |
     game host（实现 skill.Host；combatcomponent 提供 roost-core 实体侧的现成接法）
```

`combatcomponent` 依赖 roost-core 的 `entity`、`nest`、`dataengine`。`combat` 不依赖别的包。`skill` 会用 metrics 等基础设施，但不依赖具体的游戏和网络实现。

## 测试

```bash
go test ./gameplay/skill -run TestAllFixturesParseCompileInspectAndRun -count=1
go test ./gameplay/skill/... -count=1
```

第一条把 `testdata/` 里的样例全部解析、编译并运行一遍。第二条跑整个包。日常怎么选测试见 [Skill 阅读与测试指南](../../docs/skill/skill-testing-guide.md)。

## 限制

1. 位置只有 2D 定点世界坐标，没有高度、重力和体积碰撞。你的世界有高度时，由 Host 在回答 Runtime 的查询之前投影到 2D 平面，或者在 `Select` / `Apply` 里自己处理。
2. 没有 navmesh，也没有寻路。运动沿作者写好的路径和开阔空间的转向进行，绕障由 Host 负责。Runtime 通过 `InputPositionResolver` 问“这个位置是否被阻挡”，通过 `Select` 问世界事实。
3. 没有客户端预测，也没有 rollback netcode。客户端渲染 `PresentationEvent`、应用 `StateMutation`，不提前模拟。感知延迟要靠传输层和渲染层来掩盖。
4. Runtime 不在 Nest 事务里。handler 失败或提交被拒时，回滚的只有 combat DAO。Runtime 的冷却、ammo、cast、proc 账本、state mutation 流和 revision 都不回退，典型后果是法力回滚了、技能却已经进冷却。按[接进 roost 实体](#接进-roost-实体)里的顺序写 handler。
5. `Runtime.Advance` 不推进 buff。buff 到期由战斗组件自己的驱动推进：挂心跳用 `CombatComponent.AttachBeat`，自己有定步长循环的用 `CombatComponent.DriveBuffs`。
6. `ChanceRoll` 只返回掷点结果，不会替你写进 Host。`Combatant` 的 `Dodge`、`ForceCritical` 是持久字段，写一次会影响之后的所有伤害。`HostAdapter` 也不提供每次伤害的掷点注入。每次伤害重新掷点，结算后把临时写入的事实恢复，或者用这一次调用专属的 `combat.Hooks`。
7. 资源读取、`PayCosts` 和资源命令用的是映射属性的 base，这是可消费的资源池。属性读取读的是包含 buff 的当前值。给资源加修饰不会增加可支付的余额。
8. `HostAdapter` 只实现 `skill.Host` 的战斗部分。`Select`、运动、衍生物和召唤要由业务 Host 实现。
9. `mul_bp` 修饰在 `StatusBridge` 里是加性叠加，在 `MemoryHost` 里是乘性链。两个 ×1.2，前者是 +40%，后者是 +44%。一个游戏只选一种宿主语义并保持一致。
10. `MemoryHost` 是参考宿主。伤害管线的数值结论可以直接沿用。涉及属性聚合、状态目录和宿主能力的行为，要用你的生产 `HostAdapter` 加业务包装再验一遍。
11. phase 的 `recast` 和 `timeout` 事件能解析，但 Runtime 不会派发它们，编译期会拒绝。`timeout_ticks` 不会被执行，写了非零值会得到一条 warning。phase 只能通过 finish 或 goto 结束。
12. checkpoint 只接受当前格式版本（`RuntimeCheckpointVersion`），旧版本会拒绝恢复。升级时先停旧进程，再启动新进程。历次格式和命名变化记在 [CHANGELOG](../../CHANGELOG.md) 里。

## License

见 [LICENSE](../../LICENSE)。
