# AI 决策、行为树与关卡组件选型对比

Roost 在实体行为与玩法流程上提供三套边界清晰的工具：`gameplay/ai/decision`（配置驱动单步选策）、`ai.BehaviorStrategy / actionflow`（跨拍动作执行）与 `gameplay/level.LevelComponent`（权威关卡 ECA 流程）。本文先给出三者选型对比，再通过同一组输入的可复现对照测试，说明 `ai/decision` 与 `level` 的语义边界。

## 三者选型对比

| 维度 | 配置驱动 AI 决策（`gameplay/ai/decision`） | 行为树 / 动作流（`ai.BehaviorStrategy` / `actionflow`） | 关卡组件（`gameplay/level.LevelComponent`） |
| --- | --- | --- | --- |
| 解决的核心问题 | 单个实体收到事件或逻辑拍时“这一刻选什么策略” | 单个实体持续多拍的动作编排（追击、吟唱、打断与恢复） | 房间/副本的权威多阶段推进、波次、计时器与外部结算 |
| 执行模型 | 无副作用单步求值（`Step`），单活动阶段 | 跨拍保留运行中节点游标（Running / Success / Failure） | 实体拥有的事件—条件—动作（ECA）引擎，支持多并行阶段与重入代际 |
| 状态归属与事务 | 每个实体一份 `decision.State`，由宿主负责版本与事务持久化 | 控制器与行为树运行时状态（抢占、冻结与动作生命周期） | 挂在实体上的 `LevelDAO`，在 Nest `rollback=undo/state` 事务内原子演进 |
| 输入契约 | 宿主可信快照 `decision.Input{Now, Event, Fields}` | 控制器事件队列（事件型叶子通常下一拍消费）与 Tick | 带 `(Instance, Epoch, Source, Sequence)` 权威信封的 `level.Event` |
| 产物与回执 | 返回有序 `Intent` 建议；无内置回执 | 直接驱动动作节点与状态回调 | 在 DAO 登记唯一 ID 的 `Effect` 账本，由宿主执行并通过 `Complete(Receipt)` 回报 |
| 典型配合方式 | 消费关卡或场景事实，产出决策意图交给执行器 | 接收选策结果并负责多拍执行与打断 | 拥有“波次开始/清空/结算”权威事实，向 AI 提供只读环境信号 |

> 不要让 AI 与关卡各自维护一份刷怪或结算账本：由 `LevelComponent` 持有副本权威状态，由 `ai/decision` + 行为树负责单个怪物的反应与行动。

## 接入要点速览

- **AI 决策（`gameplay/ai/decision`）**：`decision.Decode` / `Compile` 加载 `roost.ai.decision/v1` → 为每实体创建 `Program.NewState()` → 调 `Step` 或经 [`DecisionStrategy`](../../gameplay/ai/decision_strategy.go) 挂接 `ai.Controller`。详见 [AI 决策手册](ai-decisions.md)。
- **关卡组件（`gameplay/level`）**：`level.DecodeDefinition` → `Compile` → `NewLevelComponent(dao, program)` → 在 Nest 事务中 `Initialize` / `Start` / `Handle` / `AdvanceTick`（或 `OnBeat`） → 事务 settled 后读 `PendingActions()` 幂等执行并回传 `Complete(Receipt)`。详见 [LevelComponent 手册](level-component.md)。

## 语义差异对照测试（`ai/decision` vs `level`）

[`decision_comparison_test.go`](../../gameplay/level/decision_comparison_test.go) 加载两份手写原生定义（[decision.json](../../gameplay/level/testdata/decision_comparison/decision.json) 与 [level.json](../../gameplay/level/testdata/decision_comparison/level.json)），分别驱动真实的 `Program.Step` 与 `LevelComponent`（含真实 `LevelDAO`、Nest handler 与 `RequestSettled`）：

```sh
go test -race -count=1 -run '^TestDecisionComparison$' -v ./gameplay/level
```

测试通过三个子用例明确两者的异同：

### 1. `shared_trace`：常规单阶段轨迹一致

当两边都仅维持单一活动阶段、读取同一字段 `score`（阈值 ≥ 2）且不涉及重投或回执时，在相同逻辑拍序列下产生等价的阶段迁移与动作序列：

| 逻辑拍 | 输入（同 source 递增 seq 1–4） | 两侧活动阶段 | 两侧新增输出 |
| ---: | --- | --- | --- |
| 0 | 初始化 / 启动 | `watch` | 无 |
| 1 | `sight(score=1)` | `watch` | 无 |
| 2 | `sight(score=2)` | `alert` | 无（decision 单阶段切换；level 同事务排队 `end watch` + `start alert`） |
| 3 | `order(score=2)` | `alert` | `signal(7)` × 1 |
| 4 | `arm(score=0)` | `alert` | 无（设定截止时刻 6：decision 延迟 emit；level 设阶段定时器） |
| 5 | 显式 tick | `alert` | 无 |
| 6 | 显式 tick | `alert` | `flash(9)` × 1 |
| 9 | 显式 tick | `alert` | 无，不补发 |

### 2. `once_is_not_max_fires`：一次性监听 ≠ 最多触发一次

在 `watch` 阶段连续投递 `probe(score=1)`、`probe(score=2)`、`probe(score=3)`（过滤条件 `score >= 2`）：

| 拍 | 输入 | `decision`（`Once` 监听） | `level`（`MaxFires: 1`） |
| ---: | --- | --- | --- |
| 1 | `probe(score=1)` | 无输出；**监听已被关闭** | 无输出；触发计数仍为 0 |
| 2 | `probe(score=2)` | 无输出（监听已关） | 请求 `signal(7)`；计数变为 1 |
| 3 | `probe(score=3)` | 无输出 | 无新动作（已达上限 1） |

- `decision` 的 `Once` 在事件派发到监听时即关闭，不关心条件是否命中。
- `level` 的 `MaxFires` 仅在规则实际触发后计次。

### 3. `replay_and_receipt`：重投去重与执行回执

进入 `alert` 阶段后，逐步投递重复序号、冲突载荷、过期 epoch 与动作回执：

| 输入场景 | `decision` 行为 | `level` 行为 |
| --- | --- | --- |
| 同拍原样重投 `order(2)`（seq=2） | 再次返回 `signal(7)`（相同 `NodeID`） | 幂等返回 `nil`，快照、游标与动作 ID 不变 |
| 同 seq 改载荷 / 退回旧 seq / 旧 epoch | 均再次返回 `signal(7)`（`Input` 不含信封） | 分别返回 `ErrConflict` / `ErrStale` / `ErrStale`，快照不变 |
| 旧 epoch 回执 → 正确成功回执 | 无内置 `Complete` 接口 | 旧回执 `ErrStale`；正确回执置为 done、移除 pending，并派发 `action.done` 推进 `acks: 0 → 1` |
| 重复成功回执 / 冲突失败回执 | 同上 | 重复成功幂等返回 `nil`，冲突回执返回 `ErrConflict`，状态不变 |
| 新 seq=3、当前 epoch 的 `order(2)` | 再次返回 `signal(7)` | 视为新事实，生成新动作 ID，来源水位推进至 3 |

关键概念区分：

- `decision` 的 `NodeID` 是静态节点标识，不是请求 ID；`State.Pending` 是尚未到期的延迟 emit。
- `level` 的 pending 是已提交持久化、等待外部执行并回传 `Complete(Receipt)` 的权威动作账本。

## 限制

- `decision.Input` 不提供防重信封，重复输入会重复产出 `Intent`；且 `Intent` 不等于执行成功，宿主须自带幂等键并在拿到真实执行结果后回灌业务事件。
- 上述对照测试运行于进程内内存 Nest 事务，未涵盖跨进程网络、外部真实动作执行与崩溃恢复（`level` 的真实 Mongo + WAL 崩溃恢复测试见 [LevelComponent 手册](level-component.md#运行测试)）。
