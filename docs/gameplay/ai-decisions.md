# 配置驱动的实体 AI 决策（`gameplay/ai/decision`）

`gameplay/ai/decision` 是面向单实体的配置驱动决策内核：在收到外部事件或经过一个逻辑拍时，基于当前状态与可信字段快照完成单步求值，返回新的决策状态与有序意图（`Intent`），自身不直接操作实体。

适合“怪物受刺激时立即按规则选策/切阶段”的场景；跨拍持续动作执行（追击、吟唱、打断）由既有行为树承担，副本多阶段权威流程与回执账本由 `LevelComponent` 承担。三者的详细选型与对比见 [AI 决策、行为树与关卡组件选型](ai-vs-level.md)。

## 快速示例（独立单步求值）

支持业务代码构造或严格的原生 JSON 配置（schema 固定为 `roost.ai.decision/v1`）。配置仅能引用在 `Registry` 中显式注册的事件、字段和意图名，不执行任意脚本：

```go
reg := decision.Registry{
    Events:  []string{"notice"},
    Fields:  []string{"strength"},
    Intents: []string{"select_alert"},
}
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
    Now:    10,
    Event:  "notice",
    Fields: map[string]int64{"strength": 4},
})
if err != nil { return err }
// intents = [{NodeID: 2, Name: "select_alert", Arg: 7}]，尚未发起实际动作
return host.CommitDecision(next, intents) // 状态与意图须在同一事务中原子提交
```

## 输入与求值语义

`decision.Input` 包含三个字段：

| 字段 | 说明 |
| --- | --- |
| `Now` | 宿主提供的单调逻辑时刻（同一时刻可连续投递多个事件） |
| `Event` | 空字符串表示显式逻辑拍（触发 tick 根与到期延迟 emit）；非空表示立即派发该事件，不顺带 tick |
| `Fields` | 条件求值读取的字段表，须来自宿主可信快照 |

核心求值规则：

- 状态内仅有一个当前活动阶段，同阶段内按定义顺序派发事件监听。
- 组合节点先求值子节点，再按序执行自身附带动作；`all` / `any` 均短路求值。
- 监听上的 `Once` 表示收到一次对应事件即关闭监听，无论过滤条件是否命中（如需“命中后才关闭”，请改用显式状态迁移）。

## 接入现有 AI 控制器

通过 `ai.NewDecisionStrategy(name, program, ai.DecisionHost{...})` 将选策内核接入 `ai.Controller`。`DecisionHost` 四个回调均必填：

| 回调 | 职责 |
| --- | --- |
| `Load` | 读取该实体的带版本决策状态（快照恢复后须先调用 `ValidateState` 校验定义身份） |
| `Input` | 将可信的 `ai.Event` 或 tick 映射为 `decision.Input` |
| `Commit` | 按期望版本在同一事务内持久化新状态与有序意图 |
| `OnError` | 将提交或求值错误回传外层 handler |

### 与执行策略协作

- 选策策略（`DecisionStrategy`）与跨拍执行策略（如 `BehaviorStrategy` / `actionflow`）应各自独立注册，切勿交替写入同一个 `Controller` 槽，也不应每拍重建执行器。
- 宿主须在“已提交的选策意图”与“实际动作执行”之间维护代际或请求身份，避免旧动作回执误推新一次决策；跨进程或不可逆副作用应使用持久待办加幂等接收方。
- 可执行宿主示例与模块安装见 [可选 `ai` 模块](../../modules/ai/README.md)。

## 限制

- `decision.Input` 不携带来源序号或 epoch；`Now` 与状态版本号均不能替代网络消息防重，可能重投的输入须由业务自带幂等键。
- `Intent` 仅为待执行的建议，不含内置回执机制；仅在内存记录或注册回调不算落库，宿主须在状态与意图共同提交成功后再触发动作执行。
- `Controller.OnEvent` 返回仅表示事件已移交策略，不代表外层事务已提交；事务拒绝须经 `OnError` 处理。
