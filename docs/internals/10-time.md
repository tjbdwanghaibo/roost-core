# 10 时间与定时器

Roost 将**业务时间**（玩法、活动、定时与变速）与**系统时间**（连接超时、锁租约、卡住兜底）彻底隔离。本篇按五条主线导读源码：**业务时钟与场景时间域 → 持久实体定时器 → 分层时间轮心跳与批量投递 → 行为流、状态位与技能/Buff 步进器 → AI 决策**。日常接入见 [时间与定时器使用指南](../core/time-and-timers.md)。

## 1. 整体分层与依赖方向

```mermaid
flowchart TB
  Clock["infra/base/clock\n业务时钟 + 业务日历"] --> Fctx["infra/base/fctx\n单次消息冻结业务时间 + Frozen 派生缓存"]
  Clock --> TD["gameplay/timedomain\n场景变速/时停域 (锁内写 DAO · AfterCommit CAS 发布)"]
  Fctx --> TD

  Timer["infra/base/timer\n四态最小堆 Scheduler"] --> ET["framework/nest/entitytimer\n持久实体定时器 (期限只存 DAO · 有界投递)"]
  Fctx --> ET

  HB["gameplay/heartbeat\n10ms 分层时间轮 · 批量/单拍投递 · 代际投递槽"] --> AF["gameplay/actionflow & movement\nBeatRunner · 动作冲突/冻结 · Behavior"]
  HB --> SkillAdapt["combatcomponent 心跳适配\nbeat.go / runtime_beat.go"]
  HB --> AIBeat["gameplay/ai/beat.go\nAI 独立心跳 & FreezeFor"]
  TD -. WithTimeDomain .-> HB

  State["gameplay/state\nStateDao · 按差通知 · Gate 冻结门控"] --> AF
  SkillAdapt --> Stepper["skill.TickClock / Stepper & buff_stepper\n电平式 Driver · 逐 tick 确定性推进"]
  SkillAdapt -. state_bridge .-> State
```

> 依赖门禁（`dependency_boundary_test.go`）：`gameplay/skill` 与 `combatcomponent/buff_stepper.go` 不得 import `heartbeat`、`timedomain` 或 `fctx`，保证推进规则可同时跑在心跳实体与 Lockstep 定步长循环上。

## 2. 业务时钟、日历与场景时间域

### 业务日历与 `fctx` 冻结时间

- **配置唯一入口**：`framework/app/config_schema.go` 声明 `time.business_timezone`（默认 `UTC`）与 `time.business_day_start`（默认 `00:00`），两者带 `shared` 约束要求跨服务一致，启动校验后冻结（运行期不可改）。生成的 `main.go` 内嵌 `time/tzdata`，脱离宿主 zoneinfo 也能加载 IANA 时区。
- **夏令时单调算法**：[infra/base/clock/calendar.go](../../infra/base/clock/calendar.go) 的 `bounds` 以当地日期构造重置时刻并前后微调至满足 `DayStart(t) ≤ t < NextDayStart(t)`。**严禁**改成“减去重置时刻取日期”或“起点 + 24h”，夏令时 23h/25h 日会错一小时。
- **单次消息唯一冻结点**：[infra/base/fctx/context.go](../../infra/base/fctx/context.go) 的 `fctx.NewContext` 冻结 `Now` 与 `NowMilli`，`ContextSnapshot` 不携带 `Now`（换池续行重新冻结）；`fctx.Frozen(key, compute)` 缓存当次执行派生值且不跨快照传递。Nest 代码生成器将 `nowUnix`/`nowUnixMilli`（`int64`）识别为执行期注入参数而非线上传参，`cmd/glsvet` 的 `-clockhints` 对 handler 内直读 `clock.Now` 打印提示。
- **同源缺省时钟**：`entitytimer`、`heartbeat`、`actionflow`、`ai.Controller` 与 `timer.Scheduler` 缺省均读 `fctx.Now`；`wiring/heartbeat` 与 `wiring/entitytimer` 不调用 `SetClock`（仅测试使用 `SetClock` 或 `clock.SetSource`）。

### 场景时间域（`gameplay/timedomain`）

- **映射公式**：[timedomain.go](../../gameplay/timedomain/timedomain.go) 按墙钟纳秒计算 `D = AnchorDomainNano + floor((B - AnchorBusinessNano) * Rate)`，早于锚点停在锚点不外推，零值为恒等映射。
- **变速与单调发布**：`SetRate` 在所属实体锁内校验倍率落在 `[0, 100]`（可收窄），新锚点取 `max(当前映射, high)` 保证连续且不回退，写入 DAO（随事务回滚并同步客户端），递增 `seq` 后经 `nest.AfterCommit` 以 CAS 发布（丢弃乱序旧 `seq`）。
- **一致性读取**：`Read` 走 `fctx.Frozen` 保证同一条消息内域时间与倍率同源一致，并用原子 `high` 托底确保所有读者单调不减。`entitytimer` 不接入时间域，卸载重载后 `Domain` 为新实例。

## 3. 持久实体定时器（`timer` & `entitytimer`）

### `infra/base/timer` 四态调度器

[scheduler.go](../../infra/base/timer/scheduler.go) 以 `byID` 维护全部活节点，显式区分四种状态：

| 状态 | 含义与位置 | 在 `byID` 中 |
| --- | --- | --- |
| `stateHeap` | 在最小堆 `index` 位置等待到期 | 是 |
| `stateFiring` | 已出堆，出堆通知或回调执行中（含重入帧） | 是 |
| `stateQueued` | Tick 内新建/改期或触发中显式改期，待最外层 `settle` 入堆 | 是 |
| `stateDetached` | 已取消、已结束、回调 panic 丢弃或克隆副本 | 否 |

- **先落定再回调**：`NewTimer*`/`ChangeTimer`/`RemoveTimer` 在调用当下变更节点；回调返回后仅对仍处于 `stateFiring` 的节点应用返回值（显式改期优先于返回值）。最外层 `settle` 先把全部 `stateQueued` 入堆再按入队序发持久化 `upsert`。
- **钩子视图标志**：`emitLeave` 依据 `announced` 与 `persisted` 发出变更，保证每个分配 ID 必经一次 `upsert`（推进持久 seed 防 ID 复用），且绝不向钩子发送其未持有节点的删除。
- **读写一致视图**：`Lookup` / `LiveNodes` 读 `byID`（按 `(End, Priority, ID)` 排序）与写操作共享活集；`Nodes()` 仅是堆中 typed 节点的持久化快照，Tick 内不可用来查询回调刚写入的新节点。

### `framework/nest/entitytimer` 按实体持久驱动

- **期限只存 DAO**：[host.go](../../framework/nest/entitytimer/host.go) 每次最外层调用经 `Store` 临时构造 `Scheduler`，回调内通过 `Host.active` 复用当次调度器，使回调中的取消/改期和 `Timer`/`Timers` 读视图与本轮 Tick 保持一致。
- **提交后更新与序号防乱序**：最外层 `settle` 将最早期限经 `nest.AfterCommit` 报告给 [driver.go](../../framework/nest/entitytimer/driver.go)；驱动只接受更大 `seq` 的报告，`OnDestroy` 后永久丢弃该实例报告，避免回滚脏数据或乱序回调污染索引。
- **有界投递与离线语义**：`DeliverDue` 单轮最多检查 `BatchLimit`（默认 128）项，逐个预占并转为“待报告”（默认 `Redeliver = 10s`）；准入失败立即结束本轮并按系统单调时钟退让 1s；核对 `IsRemoved` 或实例已替换时丢弃，不冷加载未在内存的实体。加载时记录 `loadedAt`，离线错过多个周期按 `Fire.Overdue = true` 只触发一次并从 `now` 续期，精度统一截断至毫秒。

## 4. 分层时间轮心跳与批量投递（`gameplay/heartbeat`）

- **10ms 分层时间轮与单驱动循环**：[tier.go](../../gameplay/heartbeat/tier.go) 按 10 个固定档位 `Periods` 建环（10ms 分辨率），登记按 `misc.Hash64(entityID) % 6000 % 格数` 相位打散、O(1) 摘挂。[driver.go](../../gameplay/heartbeat/driver.go) 单 goroutine 每 10ms 仅推一格，停顿后顺延不补拍（业务累计必须基于 `Beat.Elapsed`，严禁数回调次数）。
- **投递模式与批量交回**：[delivery.go](../../gameplay/heartbeat/delivery.go) 由配置 `heartbeat.delivery` 在首次 `Start` 前一次性确定（默认 `batch` 每 64 拍打包一个 Nest 批量作业；可选 `dispatch` 单拍投递）。`batch` 下同实体有未完成消息时由 Nest 当场转单目标（不跳拍），Remote 托管实体固定走单目标 `Dispatch`；准入后发现无法执行的拍经 `handBack` 队列在下一格开头统一按代际结算。
- **原子投递槽与卡住兜底**：每个 `*Reg` 维护原子字 `delivery`（`0` 空闲 / `gen<<1` 已投出 / `gen<<1|1` 执行中），确保每一代投递至多被认领执行或拒收结算一次，彻底杜绝超时重投或旧交回误清下一拍在途标记。在途超过 `StallAfter`（默认 10s，连续卡住翻倍至 80s，按单调时钟）才按同代重投。
- **事务内启停、撤销与 Remote 共享禁挂**：`Start`/`Stop`/`SetPeriod` 在事务内走 `DeferRollback` + `AfterCommit`（按 `seq` 生效）；`Reg.Close` 属于生命周期操作，立即移出环并释放登记名，**不随事务回滚**。心跳注册 `heartbeat.beat.{memory,async,strict}` 三个 undo handler，拒绝 `pipelined`。Remote 处于 `Sharing`/`Shared` 共享模式时禁止挂载：`Register`/`Start` 返 `ErrHeartbeatRemoteShared`，运行期切入共享则在 `runBeat` 锁内自动 `change(false)` 停拍并限频 Warn。

## 5. 行为流、状态位与技能/Buff 步进器

### `actionflow`、`movement` 与 `state`

- **动作驱动与冲突判定**：`Move` 被动受控于 `actionflow`，所有行为改变均经 `ActionRunner` 在实体锁内做纯内存计算与入队。`BeatRunner` 为每个动作组维护一个心跳登记。[action_runner.go](../../gameplay/actionflow/action_runner.go) 的 `applyStart` 按固定顺序判定：组冻结 → 跨组 `Conflict` → 同组 `Replacer` → `preempt` 抢占（离位时自动恢复被抢占组）→ `start`（允许 `Action.Start` 当场返回 `done` 完成）。组冻结采用引用计数（`freezes`），`FreezeCancel` 经延后 `opInterrupt` 取消当前动作。
- **`Behavior` 与任务心跳**：[behavior.go](../../gameplay/actionflow/behavior.go) 串联 `ActionRunner` 与 `MissionRunner`，按 `MissionRunner.Deferring()` 标记动作归属任务；任务心跳随任务状态自动对齐并在挂接 `TimeDomain` 时统一改用域时间。
- **状态位与门控（`gameplay/state`）**：[dao.go](../../gameplay/state/dao.go) 写入口 `change` 使用不可变来源切片，同时兼容 `rollback=undo` 与 `rollback=state`（`CaptureRollback` 用 4 槽环记录嵌套事务）；[set.go](../../gameplay/state/set.go) 按差通知观察者（最多 64 轮防循环，`Refresh` 补发回滚差值）；[gate.go](../../gameplay/state/gate.go) 每条规则至多持一次冻结，防止重复叠加。`combatcomponent/state_bridge.go` 的提供函数每次动态读取当前 `dao.buffs` 容器（禁止缓存，避免回滚换容器后失效）。

### 技能与 Buff 步进器（`skill.Stepper` & `buff_stepper`）

- **绝对 Tick 换算**：[tick_clock.go](../../gameplay/skill/tick_clock.go) 按 `floor((t.UnixNano - Origin) / Length)` 换算（负数同样向下取整，`Length ∈ [1ms, 1s]`），零值 `Origin` 使 tick 可直接持久化。
- **电平式 `Driver` 接口**：`Stepper` 与 `buff_stepper` 每次推进或输入后依据是否仍有工作（`Pending` / `BuffsPending`）反复调用 `Wake()` / `Sleep()`，驱动端自行去重。采用电平而非边沿触发，可避免事务回滚或 Remote 共享停拍后永久失去唤醒。
- **逐 Tick 确定性推进**：[stepper.go](../../gameplay/skill/stepper.go) 的 `advanceTo` 在 `Runtime` 空闲时不推进（驱动步），忙碌时逐 tick `Advance` 并在中途变空闲时停在空闲点（受按倍率缩放的 `MaxCatchUp` 步数上限保护，超限时一次跳帧并记 `Jumps`）。这使得在未跳帧区间内，无论采用心跳驱动还是 Lockstep 定步长，Host 观测到的推进序列逐 tick 严格一致。`CloseBuffDriver` 与 `RuntimeBeat.Close` 立即撤销登记，不随事务回滚。

## 6. AI 决策与独立心跳（`gameplay/ai`）

- **独立心跳驱动**：[gameplay/ai/beat.go](../../gameplay/ai/beat.go) 的 `NewBeatController` 在实体心跳上注册独立拍（默认名 `"ai"`，默认周期 `500ms`），每拍后按策略的 `TickInterval` 动态对齐档位；策略未设、返回 0 或处于普通冻结时自动停拍。
- **定时冻结与分阶段树**：`FreezeFor` 定时冻结期间心跳照常运行但不执行决策，到期首拍自动恢复并决策；事件在下一拍可见、冻结期间丢弃；树内 `SetStage` 在本拍结束后生效并打断旧树，策略外切换立即生效。挂接 `TimeDomain` 时 `Beat.Now` 与 `FreezeFor` 期限共用域时间。

## 7. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **业务时钟与时间域** | [infra/base/clock/clock.go](../../infra/base/clock/clock.go)、[calendar.go](../../infra/base/clock/calendar.go)、[infra/base/fctx/context.go](../../infra/base/fctx/context.go)、[gameplay/timedomain/timedomain.go](../../gameplay/timedomain/timedomain.go) | 逻辑时钟偏移、夏令时日历、消息冻结时间与派生缓存、场景变速域 |
| **持久定时器** | [infra/base/timer/scheduler.go](../../infra/base/timer/scheduler.go)、[framework/nest/entitytimer/host.go](../../framework/nest/entitytimer/host.go)、[driver.go](../../framework/nest/entitytimer/driver.go)、[wiring/entitytimer/entitytimer.go](../../wiring/entitytimer/entitytimer.go) | 四态最小堆与钩子通知、DAO 定时器宿主、有界投递与离线触发、Mod 接线 |
| **分层时间轮心跳** | [gameplay/heartbeat/tier.go](../../gameplay/heartbeat/tier.go)、[driver.go](../../gameplay/heartbeat/driver.go)、[delivery.go](../../gameplay/heartbeat/delivery.go)、[host.go](../../gameplay/heartbeat/host.go)、[observe.go](../../gameplay/heartbeat/observe.go)、[wiring/heartbeat/heartbeat.go](../../wiring/heartbeat/heartbeat.go) | 10ms 分档环、单驱动循环、批量/单拍投递与代际槽、事务启停与共享禁挂 |
| **行为流、移动与状态** | [gameplay/actionflow/action_runner.go](../../gameplay/actionflow/action_runner.go)、[heartbeat.go](../../gameplay/actionflow/heartbeat.go)、[behavior.go](../../gameplay/actionflow/behavior.go)、[gameplay/movement/move.go](../../gameplay/movement/move.go)、[gameplay/state/dao.go](../../gameplay/state/dao.go)、[set.go](../../gameplay/state/set.go)、[gate.go](../../gameplay/state/gate.go) | 动作冲突/抢占/冻结、任务心跳、移动步进、状态回滚/按差通知与冻结门控 |
| **技能/Buff 推进与 AI** | [gameplay/skill/tick_clock.go](../../gameplay/skill/tick_clock.go)、[stepper.go](../../gameplay/skill/stepper.go)、[gameplay/skill/combatcomponent/buff_stepper.go](../../gameplay/skill/combatcomponent/buff_stepper.go)、[beat.go](../../gameplay/skill/combatcomponent/beat.go)、[runtime_beat.go](../../gameplay/skill/combatcomponent/runtime_beat.go)、[gameplay/ai/beat.go](../../gameplay/ai/beat.go)、[controller.go](../../gameplay/ai/controller.go) | 绝对 tick 换算、逐 tick 步进器、电平驱动适配、AI 独立心跳与定时冻结 |

## 8. 验证与回归测试入口

```bash
# 全套时间、定时器、心跳、时间域、行为流、移动、状态与 AI 竞态回归
GOWORK=off go test -race -count=1 \
  ./infra/base/clock ./infra/base/fctx ./infra/base/timer \
  ./framework/nest/entitytimer ./wiring/entitytimer \
  ./gameplay/heartbeat ./wiring/heartbeat ./gameplay/timedomain \
  ./gameplay/actionflow ./gameplay/movement ./gameplay/state ./gameplay/ai

# 技能与 Buff 步进器（含抖动不变性、电平通知、dispatch/batch 双模式与时间域联动）
GOWORK=off go test -race -count=1 \
  -run 'Test(TickClock|Stepper|RuntimeBeat|TimedBuffs|Buff|HandlerTicks|SetBuffDueTick|CloseBuffDriver|ARolledBackBuff)' \
  ./gameplay/skill ./gameplay/skill/combatcomponent

# 业务日历与 glsvet 时钟提示回归
GOWORK=off go test -count=1 ./cmd/glsvet ./framework/app -run 'Test.*(Clock|BusinessTimezone|Calendar)'
```

> 修改 `infra/base/timer` 状态流转时，务必确认组合矩阵测试 `TestOperationsOnEveryNodeStateDuringTick` 与 `TestHookOperationsOnEveryNodeStateItCanSee` 全部通过；修改 `gameplay/heartbeat` 投递逻辑时，`forEachDelivery` 会自动在 `dispatch` 与 `batch` 下双跑全部契约用例。
