# AI 决策树与关卡 ECA

单个 AI 要决定“看到信号后做什么”，用 `gameplay/ai/decision`。副本要知道“刷怪请求是否已提交、这份回执能否推进关卡”，用 `gameplay/level`。两者都用事件、条件、阶段描述规则，但状态、时间和交付保证各不相同。这篇讲怎么选、怎么接，以及同一组输入下两边的行为哪里一样、哪里不一样。

`level` 是实体拥有的事件—条件—动作（**ECA**）组件，不是每拍遍历的行为树。如果你需要动作跨拍返回 Running/Success/Failure，用 [AI 行为树](../../gameplay/ai/behavior_strategy.go)。

## 选哪一个

| | AI 决策：决定提出哪些意图 | 关卡：推进哪个权威关卡实例 |
|---|---|---|
| 状态归谁 | 每个实体一份 `decision.State`，由宿主保存 | 关卡实体的 DAO，在 Nest 事务里变更 |
| 输入 | 宿主给的事实，`decision.Input` | 带实例、epoch、来源序号的可信事件 `level.Event` |
| 产物 | `Intent`，只是建议 | `Effect`，已提交、等待外部执行结果 |
| 结果回报 | 没有内置回执，由宿主转成新的输入 | `Complete(Receipt{…}, now)` |

两边可以配合：让关卡拥有“本波是否已清空”这类事实，AI 消费宿主给的事实来选择下一动作。不要让两边各建一份刷怪或结算账本。

## 接入 AI 决策

1. 加载原生 `roost.ai.decision/v1` 定义：`decision.Compile(d, reg)` 或 `decision.Decode(raw, reg)`。
2. 用 `Program.NewState()` 给每个实体建一份独立状态。从快照恢复后调用 `ValidateState`。
3. 每次求值调用 `next, intents, err := p.Step(s, decision.Input{Now: t, Event: kind, Fields: facts})`。

`t` 是逻辑拍。事件会立即派发。只有 `Event == ""` 时才跑 tick 根，并处理到期的延迟。状态里只有一个当前阶段，事件按定义里的监听顺序派发。

`Intent{NodeID, Name, Arg}` 是建议。它不是回执，也不是执行票据。

用 [DecisionStrategy / DecisionHost](../../gameplay/ai/decision_strategy.go) 接 `ai.Controller` 时，宿主的 `Load`、`Input`、`Commit`、`OnError` 负责权威输入、状态版本和事务。提交时要把下一状态和全部意图原子地记下来，提交成功后才执行意图。

**警告**：版本比较不能代替输入去重。可能重投的输入，业务要自己带幂等键。

接口定义见 [decision 类型](../../gameplay/ai/decision/types.go) 和 [Step 实现](../../gameplay/ai/decision/step.go)。

## 接入关卡

1. 加载定义：`level.DecodeDefinition(raw)`，再 `level.Compile(d, reg)`，再 `NewLevelComponent(dao, program)`。
2. 在 Nest 事务里调用 `Initialize(instance, epoch, now)` 和 `Start(now)`。定义版本、注册表和持久快照必须互相匹配。
3. 用 `Handle(Event{Instance, Epoch, Source, Sequence, Kind, Fields, …}, now)` 处理可信事实。
4. 定时工作只在到期时推进：调用 `AdvanceTick(t)`，或在毫秒时间域里用 `OnBeat`。

`Phase` 是关卡的生命周期。`Active` 里可以同时有多个阶段。同名阶段重新进入时会换一个 generation，用来区分不同轮次。

规则里的 `request` 会在 DAO 里产生一个 `Effect`，它在实例内有唯一身份。执行流程：

1. 事务 settled 后读 `PendingActions()`。
2. 宿主按 `Effect.ID` 幂等执行。
3. 调用 `Complete(Receipt{Instance, Epoch, ID, Success}, now)` 回报结果。

同一阶段、同一代内可以派发内置事件 `action.done`。没有执行适配器时，pending 动作本身不会刷怪，也不会发奖。

接口定义见 [level 定义](../../gameplay/level/definition.go)、[编译](../../gameplay/level/compile.go)、[收件、回执与执行队列](../../gameplay/level/component.go) 和 [时钟](../../gameplay/level/time.go)。持久和瞬态 DAO、阶段结束时的清理、终局关闭和公开投影的接线，见 [LevelComponent 手册](LEVEL-COMPONENT.md)。

## 运行对照测试

[对照测试](../../gameplay/level/decision_comparison_test.go) 分别加载两份手写的原生定义：[decision.json](../../gameplay/level/testdata/decision_comparison/decision.json) 和 [level.json](../../gameplay/level/testdata/decision_comparison/level.json)。它不做两种格式之间的转译。

decision 一侧运行真实的 `Program.Step`。level 一侧复用 [newHarness](../../gameplay/level/component_test.go)，里面是真实的 `LevelComponent`、瞬态 `LevelDAO`、Nest handler 和 `RequestSettled`，关卡规则没有用脚本模拟。

```sh
go test -race -count=1 -run '^TestDecisionComparison$' -v ./gameplay/level
```

测试有三个子场景：`shared_trace`、`once_is_not_max_fires`、`replay_and_receipt`。下面三节逐个说明。

### 相同输入下的轨迹

`shared_trace` 只比较两边真正相同的观察量：

- 两边都只有一个活动阶段。
- `sight` 和 `order` 读同一个服务器字段 `score`，阈值是 ≥2。
- 本例中每次 `arm` 只投递一次，不跨阶段。
- 每一行用同一份预期：活动阶段，以及本步新增动作的有序列表。level 里旧的 pending 不重复计数。
- `signal(7)` 和 `flash(9)` 指动作名加全部载荷，不表示执行成功。载荷在 decision 里是 `Arg`，在 level 里是唯一的整数参数 `channel`。

| 逻辑拍 | 实际输入（事件依次为同一 source 的 seq 1–4） | 两侧活动阶段 | 两侧新增动作 |
|---:|---|---|---|
| 0 | 初始状态 / 启动关卡 | `watch` | 无 |
| 1 | `sight(score=1)` | `watch` | 无 |
| 2 | `sight(score=2)` | `alert` | 无 |
| 3 | `order(score=2)` | `alert` | `signal(7)` × 1，当步 |
| 4 | `arm(score=0)` | `alert` | 无；两侧读到的期限都是 6 |
| 5 | 显式 tick | `alert` | 无 |
| 6 | 显式 tick | `alert` | `flash(9)` × 1 |
| 9 | 显式 tick | `alert` | 无，不补发 |

结果相同，实现不同。拍 2，decision 请求一次单阶段切换，level 在同一事务里排队 `end watch` 和 `start alert`。拍 4，decision 延迟一个 emit，level 设一个阶段定时器，到期后通过 `timer` 规则请求动作。轨迹相同只限于这组输入。两边的计时器、阶段切换和持久化契约并不相同。

### 一次性监听和最多触发次数

decision 的 `Once` 监听和 level 的 `MaxFires: 1` 看起来都是“只触发一次”，但计数时机不同。

`once_is_not_max_fires` 在 `watch` 阶段连续投递三个新的 `probe`，分数依次为 1、2、3：

| 拍 | 输入 | decision | level |
|---:|---|---|---|
| 1 | `probe(score=1)` | 无输出。`Once` 监听已经关闭，另一个监听仍开着 | 无输出。`MaxFires: 1` 还没计次 |
| 2 | `probe(score=2)` | 无输出 | 请求 `signal(7)` |
| 3 | `probe(score=3)` | 无输出 | 无新动作 |

level 每步的 `Count` 依次是 0、1、1，唯一的 `LastAt` 是 2。

decision 的 `Once` 在监听被派发时就关闭，不管条件是否成立。level 的 `MaxFires` 只在规则真正触发时计次。为了排除“监听器本来就关着”，测试还换了一个新实例，从 `score=2` 开始：两边第一步都请求一次，之后都不再请求。

### 重复输入、意图和回执

`replay_and_receipt` 先在第 1 拍进入 `alert`，然后逐拍检查下面的边界。level 用默认的回执留存策略，没有开启 `ForgetSettledActions()`。

| 拍 / 输入 | decision 真实输出 | level 已提交状态 / 返回值 |
|---|---|---|
| 3：`order(2)`，seq=2；同拍原样重投 | 两次各得一个 `signal(7)`，同一个 `NodeID` | 首次建一个 pending。重投返回 nil；整份快照不变（包括游标、revision、动作 ID） |
| 4：seq=2 改为 `order(3)`；5：旧 seq=1；6：seq=3 但旧 epoch | 三步各得一个 `signal(7)`；`Input` 不含这些信封字段 | 分别 `ErrConflict`、`ErrStale`、`ErrStale`；均不改快照 |
| 7：旧 epoch 回执；8：正确 ID、epoch、成功回执 | 没有可调用的内置 `Complete`，测试不伪造 AI 输入 | 先 `ErrStale`，仍 pending；后置为 done，从 pending 消失，`action.done` 规则使全局 `acks` 由 0 变 1 |
| 9：原成功回执；10：同 ID 改报失败 | 同上 | 重复成功返回 nil，冲突回执 `ErrConflict`；快照和 `acks=1` 不变 |
| 11：新 seq=3、当前 epoch，`order(2)` | 同一节点又得一个 `signal(7)` | 这是新事实：新请求 ID，effect sequence 加 1，来源游标推进到 3 |

测试故意把过期信封里的事件载荷直接喂给决策内核，只是为了对比。宿主不应该接受过期输入。

读这张表要分清几个概念：

- `NodeID` 是配置里节点的身份，每次触发都一样。它不是请求 ID。
- decision 的 `State.Pending` 是还没到时间的 emit。level 的 pending 是已提交、等待外部执行结果的动作。
- 如果 AI 要等刷怪结果，宿主要按实例和请求身份核对执行回报，再把它作为允许的业务事件输入给 AI。看到 intent 不等于动作成功。

## 限制

- 重投的输入会再次产出 `Intent`。`decision.Input` 不含 epoch、source、sequence 这些信封字段，宿主要用业务幂等键自己去重，版本比较不够。
- `Intent` 没有回执。宿主看到 intent 就当成功会出错，要等执行回报，再作为新输入喂回去。
- 对照测试只用了两套 core 运行时和 level 的内存 Nest 事务。表里的“相同 / 不同”只对给定输入成立。
- 对照测试没有覆盖崩溃恢复（`integration` 标签的测试）、网络、跨服提交和外部动作执行。依赖这些行为时，要自己补测试。
- 没有旧副本资产的导入器。这套对照也不迁移旧存档。
- 这套对照不改变 level、现有行为树或 AI 的默认装配。
