# 配置驱动的实体 AI 决策

`gameplay/ai/decision` 是一个由配置驱动的决策内核。它在收到事件或经过一拍时，算出实体新的决策状态和一串有序的意图，但自己不操作实体。想让怪物“受到刺激时立即选目标”，又不想把这件事塞进行为树游标，就读这篇。

同一个实体常常同时要做三件事：受到刺激时立即选一个目标，花几拍追上目标，在副本里只结算一次。这三件事各用各的入口，不要共用一个树游标：

| 要解决的问题 | 推荐入口 | 能依赖的结果 |
| --- | --- | --- |
| 当前收到的事件或经过的逻辑拍，应选什么策略？ | `gameplay/ai/decision`、`ai.NewDecisionStrategy` | 一步返回新的决策状态和有序意图；不会自己操作实体。 |
| 追击、等待动作完成、条件失效时打断，下拍从哪里继续？ | 既有 `ai.BehaviorStrategy` / `actionflow` | 行为树保留运行中节点；控制器管理抢占、冻结和既有动作生命周期。事件型行为叶子下一拍才取事件。 |
| 房间哪一阶段生效、哪一波已开始、外部结算是否已确认？ | `gameplay/level.LevelComponent` | 关卡实例、代际、来源序号、定时器、待办及完成回执。它不保存每个怪物的临时选策状态。 |

## 单独跑一步

配置可以由业务代码直接构造，也可以写成严格的原生 JSON。原生模式名是 `roost.ai.decision/v1`。下面的例子不接数据库，也不接 ActionFlow，只看第一步产生了什么：

```go
reg := decision.Registry{Events: []string{"notice"}, Fields: []string{"strength"}, Intents: []string{"select_alert"}}
p, err := decision.Decode([]byte(`{
  "schema":"roost.ai.decision/v1", "name":"watcher", "start":"idle",
  "stages":[{"name":"idle", "events":[{
    "id":1, "event":"notice", "enabled":true,
    "filter":{"field":"strength","op":"ge","value":3},
    "body":[{"kind":"do","actions":[{"id":2,"kind":"emit","name":"select_alert","arg":7}]}]
  }]}]
}`), reg)
if err != nil { return err }
next, intents, err := p.Step(p.NewState(), decision.Input{
    Now: 10, Event: "notice", Fields: map[string]int64{"strength": 4},
})
if err != nil { return err }
// 结果是 {NodeID: 2, Name: "select_alert", Arg: 7}，还没有发起动作。
return host.CommitDecision(next, intents) // 业务接口示意：状态和意图必须一起接受或一起拒绝。
```

## 准备输入

`decision.Input` 有三个字段：

| 字段 | 含义 |
| --- | --- |
| `Now` | 同一宿主提供的单调逻辑时刻。同一时刻可以先后投递多个不同事件。 |
| `Event` | 为空表示真正的一拍。非空表示立即投递这个事件，不会顺带 tick。 |
| `Fields` | 条件判断用的字段值，必须来自宿主的可信快照。 |

配置只能引用 `Registry` 里登记的事件、字段和意图名，词表里没有“调用任意函数”这种东西。

## 理解执行顺序

组合节点先检查子节点，再按顺序运行自己附带的动作。`all` 和 `any` 都会短路。

监听上的 `Once` 表示收到一次这类事件后就关闭这个监听。

## 接回现有控制器

`ai.NewDecisionStrategy(name, program, ai.DecisionHost{...})` 创建一个**选策**策略。`DecisionHost` 的四个回调都必须提供：

| 回调 | 作用 |
| --- | --- |
| `Load` | 返回这个宿主自己的带版本状态。 |
| `Input` | 把可信的 `ai.Event` 或 tick 映射成原生输入。 |
| `Commit` | 按期望版本，在同一事务内保存新状态和有序的动作意图。 |
| `OnError` | 把拒绝交还给外层 handler。 |

恢复状态时先校验定义身份。不要把旧树的状态挂到规则已经改过的新树上。

## 把选择交给执行策略

需要跨拍或允许中断的工作，交给独立的执行策略。不要每拍重建执行器。

业务要在“已承诺的选择”和“实际执行”之间建立身份或代际关联，这样旧回执就不会误推进新的一次执行。

意图如果要跨进程，或者会产生不可撤销的副作用，用宿主的持久待办和幂等的接收方。

## 相关文档

- [可选 `ai` 模块](../../modules/ai/README.md)：安装方法和可执行的宿主示例。没有采用决策树的怪物不用换掉现有策略。
- [决策树和 LevelComponent 的对比](AI-DECISION-VS-LEVEL.md)：同一组输入下两者的轨迹，以及反例。

## 限制

- `Now` 不能当网络请求的防重键。消息会重试的宿主要自己提供稳定的输入序号或幂等键。
- `Once` 收到一次事件就用掉，不管过滤是否命中。想要“命中成功才用掉”，不要用 `Once`。
- `Controller.OnEvent` 只说明事件已交给策略，**事务这时还不一定提交了**。拒绝通过 `OnError` 回到外层 handler。
- 选策器和执行器不要轮流写进同一个 `Controller` 槽，两者各用各的策略。
- `Step` 的结果只写到内存，或者只注册一个回调，都不算已落库。状态和意图要由宿主一起写进持久存储。
