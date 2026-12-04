# ai

一个两层 AI 的服务端样例。**选择器**根据输入决定实体现在该执行哪个策略，并把结果和决策状态一起写进存档。**执行器**按这个结果跨拍推进对应的行为，换了选择才中断旧的。实体的行为要随条件切换，而且“选了什么”要在回滚和重启后保持一致时，照这个样例接。

```sh
roost module add ai
```

没有模块依赖，也没有别的模块依赖它。工程里要有 Nest 和带 DAO 的 Player。

代码装在 `game/modules/decisionai`。模块不注册心跳，不新增组件，不占用 Monster 的 AI，没有客户端协议，也不会自动启动。它可以和 monster 模块同时安装。你在自己的 handler 里显式调用它。

## 用法

样例场景是一个值守点，在 `watch`（观察）和 `assist`（协助）之间二选一。

先选。在锁住这个 Player、回滚方式是 undo（`rollback=undo`）的 Nest handler 里：

```go
selector, err := decisionai.NewSelector(p)
if err != nil {
	return err
}
if err := selector.Tick(decisionai.Frame{Sequence: seq, Tick: tick, NeedsHelp: needsHelp}); err != nil {
	return err
}
return selector.PublishChoice(func(c decisionai.Choice) { latest.Store(&c) })
```

`p` 是 handler 锁住的 `*player.Player`。`latest` 是你自己的 `atomic.Pointer[decisionai.Choice]`，事务提交成功后它才会收到这次的选择。

再执行。执行器每个实体建一次，之后在同样条件的 handler 里应用选择并推进：

```go
if err := executor.Apply(choice); err != nil {
	return err
}
return executor.Tick(now)
```

完整的可运行例子是安装后的 `game/modules/decisionai/decision_test.go`，先看 `TestDecisionAIRunningAndInterrupt`。同目录的 `fixture_test.go` 里有 Nest handler、Player 和提交器的接线。

### 样例规则

`SampleProgram()` 里的规则只有一个阶段：

| 输入 | 选出的策略 |
| --- | --- |
| `Tick`，`Frame.NeedsHelp` 为 `false` | `watch` |
| `Tick`，`Frame.NeedsHelp` 为 `true` | `assist` |
| `Event`，事件是 `ai.Event{Kind: decisionai.CallForHelp}` | `assist`，当场选出，不顺带跑一次 Tick |

`Vocabulary()` 登记了规则能用的名字：字段 `needs_help`，事件 `help`，意图 `watch` 和 `assist`。

### 选出策略

`Tick` 和 `Event` 都要在锁住这个 Player 的 undo handler 里调用，传入的必须是 handler 锁住的那个 Player 实例。条件不满足时返回 `ErrGuard`。把它们返回的错误原样返回给 Nest，让整笔事务回滚。

每个被接受的输入必须正好选出一个策略。规则算出零个、多个、未知名字或带参数的意图时，这次输入报错，什么都不写。模块不会替你取第一个或最后一个。

事件只认 `CallForHelp`，并且 `Data` 必须是 `nil`。

选择成功后，`Version`、`StateJSON`、`Desired` 由一次 setter 整体写入 `PlayerDao.AiDecision`。事务被拒绝时三者一起回滚。

`PublishChoice` 放在 handler 的最后调用。事务提交成功后 `sink` 才会收到 `Choice`，回滚就收不到。`sink` 执行时实体已经解锁，只把值存起来，不要在里面碰 Player，也不要执行动作。用线程安全的容器或调用方的局部变量接收，再交给之后持锁的调用。

Selector 自己不保存已提交的状态，可以留着复用，也可以每次从 DAO 重建。

### 给输入编序号

- `Frame.Sequence` 从 1 开始连续递增。每个输入占一个序号，事件也算。
- `Frame.Tick` 是逻辑时间，不能为负，也不能倒退。它可以和序号不同：同一拍里先 `Tick` 再投一个事件，是两个序号、同一个 `Tick`。
- 一笔事务里可以连续投多个输入。
- 重试必须复用原来的序号。已经提交过的序号再来一次，返回 `ErrReplay`，不重算，也不重新发布。不确定上一次有没有成功时，调 `PublishChoice` 读最新已提交的选择。
- 跳号返回 `ErrSequence`。

序号由服务端分配。`Frame` 里的事实由持锁的一方在服务端采样。

### 换成自己的规则

规则可以用 Go 构造，也可以从 JSON 编译。定义的写法见 [AI 决策定义的说明](../../docs/gameplay/ai-decisions.md)。

```go
prog, err := decision.Decode(raw, decisionai.Vocabulary())
if err != nil {
	return err
}
selector, err := decisionai.NewSelectorWithProgram(p, prog)
```

自己的规则仍然要用模块的词表，并且每个输入正好选出一个策略。编译好的 `Program` 是只读的，可以在实体间共享。Selector 和 Executor 每个实体各用各的。

要换词表、换输入来源，或者一次输出不止一个意图，就自己写一个 `ai.DecisionHost`，`selector.go` 可以当参考。

改规则之前，先看[限制](#限制)里关于旧存档的一条。

### 执行选中的策略

先准备工厂和执行器。`WorkFactories` 给 `watch` 和 `assist` 各建一个工厂，每次切换都会新建一棵行为树（`ai.BehaviorStrategy`）和一个等待动作结束的叶子（`ai.TaskflowAction`）。

```go
factories, err := decisionai.WorkFactories(decisionai.WorkHooks{Start: start, Abort: abort, Result: result})
if err != nil {
	return err
}
executor, err := decisionai.NewExecutor(p, ai.ControllerHooks{OnError: report}, factories)
```

`start`、`abort`、`result` 是你的业务函数，签名见[接口](#接口)里的 `WorkHooks`。`OnError` 必填。

执行器只建一次，不要每拍重建，也不要把两个策略先后塞进同一个 Controller。`NewExecutor`、`Apply`、`Tick`、`Close` 和选择器一样，要在锁住这个 Player 的 undo handler 里调用。

`Apply` 的结果取决于传入的选择：

| 情况 | 结果 |
| --- | --- |
| 名字和正在运行的相同 | 只更新版本。行为树不重建，正在等待的叶子继续等 |
| 名字不同 | 正在运行的旧叶子被中断（调用 `Abort`），换上新策略，之后的 `Tick` 里调用 `Start` |
| 旧策略拒绝被替换、工厂报错、新策略 `Init` 失败 | 返回错误。旧实例继续运行，`Active()` 不变。问题解决后可以再应用同一个选择 |
| 不是这个 Player 实例最新提交的选择 | 返回 `ErrStaleChoice` |

每次 `Apply` 都要检查返回值。`Active()` 返回最后一次成功应用的选择。还没有成功应用过任何选择时，`Tick` 什么都不做。

叶子可以跨多拍等待。动作以 `actionflow.ActionStatusSuccess` 结束并且没有错误，叶子才算成功。

工厂和策略的 `Init` 里不要启动动作，因为这时切换还可能失败。

卸载实体时调用 `Close`。它会中断正在运行的叶子。之后 `Apply` 和 `Tick` 返回 `ai.ErrControllerClosed`。

### 回执动作结果

`Start` 收到的 `*Lease` 代表这一次执行实例。启动动作时把它和动作 ID 一起记下。动作结束时，在锁住同一个 Player 的 handler 里用这个 lease 回执：

```go
delivered := lease.ActionEnd(id, kind, reason)
```

- 实例已经被换掉或执行器已经 `Close` 时，返回 `false`，结果不会投给新实例。新实例复用了同一个数字 ID 也一样。
- 用启动时记下的 lease。不要在回执到达时去取“当前的” lease。
- 同一个实例里，每个动作的 ID 要互不相同。
- 动作可能在 `Start` 里就同步结束。你的回执代码要能处理这种情况，不能假设结束一定发生在 `Start` 返回之后。
- 在策略回调里（`Tick` 期间或 `ActionEnd` 投递期间）调用 `Apply`、`Tick`、`Close`，会返回 `ai.ErrReentrantSwitch`。等回调返回后再调用。

### 接上真实动作

`WorkHooks` 只是业务钩子，动作本身由你提供。要用框架的动作组件：

1. 给 Player 加行为组件。已经加过就复用，不要重复添加。

   ```sh
   roost add behavior --entity Player --ai
   ```

2. 在实体包外的业务 handler 或装配包里取 `player.BehaviorOf(target).Behavior()`，通过 `ai.ControllerHooks.Context` 放进 `ai.Context.ActionList`。
3. 在 `Start` 里用登记好的 kind 和参数调用 `CreateAction`，返回动作 ID。在 `Abort` 里只对自己启动的 ID 调用 `EndAction`。
4. 动作结束的通知按启动时记下的 lease 转给 `ActionEnd`。行为组件的观察者如果正在服务别的策略，不要覆盖它。

模块不带时钟。在你已有的拍里调用 `Tick`，不要另开一个周期器重复驱动执行器。实体已经有 `--ai` 心跳时，选定一个驱动源，原有策略仍归原来的 Controller 管。模块不改生成的 `onBehaviorReady` 和 `ExampleStrategy`，冻结和动作回执的行为照旧。

### 重启后恢复

存档里只有决策状态和期望策略。Player 重新加载后：

1. 在 handler 里建 Selector，调用 `PublishChoice` 拿回最新已提交的选择。已经提交过的输入不用重投。
2. 重建执行器，`Apply` 这个选择，从头启动对应的动作。

进程在选择提交之后、发布之前中断，也按这两步处理。

## 接口

都在包 `game/modules/decisionai` 里。

### 选择器

| 名字 | 作用 |
| --- | --- |
| `Watch = "watch"`、`Assist = "assist"` | 两个策略的名字 |
| `CallForHelp uint16 = 1` | 求助事件的 `Kind`。只在服务端本地使用，不带数据 |
| `Vocabulary() decision.Registry` | 样例的词表 |
| `SampleProgram() (*decision.Program, error)` | 编译样例规则 |
| `NewSelector(p *player.Player) (*Selector, error)` | 用样例规则建选择器 |
| `NewSelectorWithProgram(p *player.Player, prog *decision.Program) (*Selector, error)` | 用自己编译的规则建选择器 |
| `(*Selector).Tick(f Frame) error` | 投一拍 |
| `(*Selector).Event(f Frame, ev ai.Event) error` | 投一个事件 |
| `(*Selector).PublishChoice(sink func(Choice)) error` | 事务提交后把当前选择交给 `sink`。还没有任何选择时返回错误 |
| `Choice.Name() string` | 选中的策略名 |
| `Choice.Version() int64` | 这次选择对应的输入序号 |

`Frame` 的字段：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `Sequence` | `int64` | 输入序号，从 1 开始连续递增 |
| `Tick` | `int64` | 逻辑时间 |
| `NeedsHelp` | `bool` | 样例规则读的事实，对应字段 `needs_help` |

### 执行器

| 名字 | 作用 |
| --- | --- |
| `WorkFactories(h WorkHooks) (map[string]Factory, error)` | 给两个策略各建一个工厂。三个钩子都必填 |
| `NewExecutor(p *player.Player, hooks ai.ControllerHooks, factories map[string]Factory) (*Executor, error)` | 建执行器。`hooks.OnError` 必填。`hooks.Context` 不填时用只带 `Owner` 和 `Now` 的缺省值 |
| `(*Executor).Apply(c Choice) error` | 应用一个已提交的选择 |
| `(*Executor).Tick(now time.Time) error` | 推进当前策略一拍 |
| `(*Executor).Active() Choice` | 最后一次成功应用的选择 |
| `(*Executor).Close() error` | 中断当前叶子并关闭执行器 |
| `(*Lease).ActionEnd(id int64, kind actionflow.ActionKind, why actionflow.ActionReason) bool` | 把动作结果投给启动它的那个执行实例 |
| `type Factory func(*Lease) (ai.Strategy, error)` | 自己写工厂时用。每次返回一个新的策略，`Name()` 要等于策略名 |

`WorkHooks` 的字段：

| 字段 | 什么时候调用 |
| --- | --- |
| `Start func(name string, l *Lease, ctx *ai.Context) (int64, error)` | 叶子启动。返回动作 ID |
| `Abort func(name string, l *Lease, id int64)` | 策略被换掉或执行器 `Close` 时，动作还在进行 |
| `Result func(name string, status ai.Status)` | 行为树一次求值完成，结果是成功或失败 |

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.AiDecision`（`AiDecisionState{Version, StateJSON, Desired}`，store 键 `ai_decision`） | 决策状态和期望策略 | 是 | 否 |

- `Version`：最后一次提交的输入序号。
- `StateJSON`：决策状态的 JSON。
- `Desired`：期望的策略名，`watch` 或 `assist`。

## 错误

| 错误 | 含义 |
| --- | --- |
| `decisionai.ErrGuard` | 没有锁住这个 Player 实例，或者不在 undo 事务里 |
| `decisionai.ErrReplay` | 这个序号已经提交过，或者本事务里已经用过 |
| `decisionai.ErrSequence` | 序号跳号、小于 1，或者 `Frame.Tick` 为负 |
| `decisionai.ErrStaleChoice` | 传给 `Apply` 的不是这个 Player 实例最新提交的选择 |
| `ai.ErrReentrantSwitch` | 在策略回调里调用了 `Apply`、`Tick` 或 `Close` |
| `ai.ErrStrategyRejected` | 当前策略拒绝被替换 |
| `ai.ErrStrategyInit` | 新策略 `Init` 失败。存档和规则对不上时，建 Selector 也返回它 |
| `ai.ErrControllerClosed` | 执行器已经 `Close` |

## 测试

```sh
roost module verify ai
```

也可以直接运行包内用例：

```sh
go test -count=1 -v ./game/modules/decisionai -run '^TestDecisionAI'
```

用例在进程内运行，使用真实 Nest 引擎（`nest.RollbackUndo` + `nest.DurabilityStrict`）、生成的 DAO 编解码和可模拟拒绝提交的内存提交器，不连数据库，也不覆盖真实动作组件、跨进程动作恢复、网络与压测。接上真实动作后需在业务工程中补充集成测试。

## 限制

- 选择结果是可覆盖的期望状态：`watch → assist → watch` 连续提交但执行器尚未收到通知时，最终只会执行最新的 `watch`。邮件、扣费、施放队列等必须逐条送达的操作，要在同一笔事务里写入带稳定键的业务待办并由消费方幂等处理，不要在 `DecisionHost.Commit` 中先执行动作再写档。
- `Desired` 仅表示期望策略，实际在跑的策略以 `Active()` 为准。
- 判重仅依赖序号而不比对内容，相同消息换新序号会被当作新输入。序号、事实和时钟必须由服务端生成，不要透传客户端输入。
- 运行中的行为树、动作和 `Lease` 仅存在于进程内存中，重启只恢复期望策略与决策游标，动作需重新启动。不可逆动作需要自行维护持久化标识、去重与故障恢复，本模块不保证崩溃前后恰好执行一次。
- 规则变更后旧存档会被拒绝而不会重置为初始状态，存档中出现多余或重复字段也会被拒绝。升级规则需要显式迁移存档，或改用新状态字段启动。
- 样例词表固定（1 个字段、1 个无数据事件、2 个意图），需要扩展时需自建 `ai.DecisionHost`。
- 规则只支持 `roost.ai.decision/v1` 定义格式，无法直接导入其他行为树或事件体系的配置。
- 决策状态 JSON 上限为 1 MiB，超出时当次输入失败。
- 选择器和执行器的回调内不能执行网络或磁盘 I/O。
