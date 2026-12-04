# Skill 阅读与测试指南

这是一份给 `gameplay/skill` 开发者的速查清单：源码按什么顺序读，改完跑哪些测试，新增 Fixture 要补什么。接入 Skill 或定位问题时翻这一篇。

Skill 是做什么的、怎么用，先读 [Skill 的职责与例子](../gameplay/combat-and-space.md)。DAO、事务、Host 这些名词不熟，从[入门手册](../getting-started/quickstart.md)开始。想逐层弄懂实现，读[实现学习手册](skill-implementation-guide.md)。

日常最常用的是这条完整验收：

```bash
go test ./gameplay/skill ./gameplay/skill/skillcompose -count=1
```

下文的命令都在仓库根目录执行。

## 按顺序读源码

下表的文件都在 `gameplay/skill` 下，建议按顺序读。

| 顺序 | 文件 | 看什么 |
| --- | --- | --- |
| 1 | `wire_*.go`、`parse*.go` | `roost.skill/v2` 的 JSON 边界。解析很严格：重复键、未知字段、尾随数据都会被拒绝。 |
| 2 | `compile_normalize.go`、`ir*.go` | Wire 数据怎样变成封闭、强类型的 IR。JSON 字段的含义以这里为准，不要从 Runtime 反推。 |
| 3 | `compile.go`、`compile_*.go` | 编译期的静态证明，按固定的 Pass 顺序执行，见下文。 |
| 4 | `lower.go`、`program_*.go`、`inspect.go` | Program 是不可变的执行计划，运行时只消费它。 |
| 5 | `runtime*.go`、`executor.go`、`scheduler.go` | Cast Window、Flow Turn、事件队列和确定性调度。 |
| 6 | `spawn*.go`、`memory_host*.go` | 和世界的交互：Spawn、Motion、Numeric、Area、State、Owned Entity、Temporal Snapshot。 |
| 7 | `skillcompose/` | 只读取 Program 的 Inspector 视图，从不执行 Runtime。 |

`compile.go` 里的 Pass 依次是：`normalize`、`shape`、`authority_capability`、`gameplay_tags`、`input_state`、`temporal`、`type_snapshot`、`effect_result_scope`、`graph`、`memory`、`lifetime_ownership`、`motion`、`event_proc`、`identity_random`、`budget`、`visual`、`lower`。读 Type、Graph、Memory、Lifetime、Motion、Budget、Visual 这些证明时，按这个顺序看最省事。

## 跑测试

### 聚焦测试

先只跑和改动相关的测试，例如：

```bash
go test ./gameplay/skill -run 'Test(Parse|UserGuide|Trace|Recording)' -count=1
go test ./gameplay/skill/skillcompose -count=1
```

### 提交前的完整检查

聚焦测试通过后，跑完整的 Skill 验收、静态检查和并发检查：

```bash
go test ./gameplay/skill ./gameplay/skill/skillcompose -count=1
go vet ./gameplay/skill ./gameplay/skill/skillcompose
go test -race ./gameplay/skill ./gameplay/skill/skillcompose -count=1
go test -run='^$' -fuzz=FuzzParseGeneratedNeverPanics -fuzztime=10s ./gameplay/skill
go test ./gameplay/skill/combat ./gameplay/skill/combatcomponent ./gameplay/skill/skillsync -count=1
git diff --check
```

| 命令 | 检查什么 |
| --- | --- |
| `go test ./gameplay/skill ./gameplay/skill/skillcompose` | 完整验收，包括所有 Fixture |
| `go vet` | 静态检查 |
| `go test -race` | 数据竞争 |
| `-fuzz=FuzzParseGeneratedNeverPanics` | 随机输入下解析器不会 panic |
| `go test ./gameplay/skill/combat ...` | 相关子包：战斗计算（`combat`）、接入实体的适配层（`combatcomponent`）和 Skill 同步（`skillsync`） |
| `git diff --check` | 行尾空格和冲突标记 |

## 新增 Fixture

`gameplay/skill/testdata/*.json` 里的每个文件都是一份独立的 `roost.skill/v2` 定义，JSON 根直接就是技能，不包外层。验收测试 `TestAllFixturesParseCompileInspectAndRun` 会自动发现这些文件。主动技能依次执行 Parse、Compile、Inspect、Activate、Advance，再检查施法终态。被动技能（配置里 `passive: true`）改用 `ActivatePassive` 激活，不检查施法终态。两种最后都要验证 Runtime 的 checkpoint 能往返。

新增一个 Fixture 时，同时做这几件事：

- 让它验证一个真实、可观察的能力，不要复制基础伤害样例。
- 在 `acceptance_test.go` 的 Fixture 配置表里登记它：输入（`input`）、推进的 Tick（`advanceTicks`）和期望的终态（`expectedCast`）。需要时还有 `release`、`passive`、`passiveResult`。
- 写专门的单元测试，覆盖边界和失败路径。

[Skill 使用手册](skill.md)里新增的完整 JSON 示例也要能用。`TestUserGuideExamplesCompile` 会把手册里每个 `json` 代码块解析并编译一遍。

## 限制

- `testdata` 里的 `.json` 没有在 `acceptance_test.go` 里登记配置，验收测试会直接失败。加文件时记得同时登记。
- 验收测试只检查施法终态和 checkpoint 往返，被动 Fixture 只检查 checkpoint 往返。伤害数值、状态这类具体效果都不检查。能力本身的断言要写在专门的单元测试里。
- 使用手册里一个 `json` 代码块都没有时，`TestUserGuideExamplesCompile` 会失败。删示例时至少留一个完整示例。
- 上面的 fuzz 只跑 10 秒，只能算冒烟检查。需要更充分的覆盖时，把 `-fuzztime` 调长。
