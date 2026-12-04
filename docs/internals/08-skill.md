# 08 游戏技能、战斗与空间

本篇覆盖技能编译与执行引擎（`gameplay/skill` 及其子包 `combat`、`combatcomponent`、`skillcompose`、`skillsync`）、分层属性容器（`gameplay/attribute`）以及网格寻路与分块空间索引（`infra/base/spatial`）。日常接入与玩法设计见 [战斗与空间使用指南](../gameplay/combat-and-space.md) 和 [技能系统指南](../skill/skill.md)。

## 1. 内部架构与边界划分

```mermaid
flowchart LR
  DSL["Skill JSON / Wire Definition\n(parse.go / wire_*.go)"] --> Compile["编译与校验管线\nnormalize → typecheck/budget/graph/capability → lower"]
  Compile --> Prog["不可变 Program\n(确定性 Digest + 独立 Gameplay / Visual 视图)"]

  Prog --> RT["skill.Runtime\n(scheduler / executor / spawn / proc)"]
  RT <-- "窄类型 Query / EffectCommand\n+ HostCapabilityTable" --> Host["HostAdapter\n(combatcomponent)"]
  Host --> Combat["combat.AttributeSet / BuffContainer\n+ CombatDao (随 Nest 事务回滚)"]
  Combat -. "BindStates\n(state_bridge.go)" .-> State["gameplay/state 派生状态"]

  Clock["TickClock + Stepper / BuffStepper\n(与驱动解耦的逐 tick 推进)"] --> RT
  Clock --> Combat
  Beat["心跳 / Lockstep 驱动\n(beat.go / runtime_beat.go)"] --> Clock

  RT --> Sync["skillsync\nProjector → Coordinator → Outbox → Applier"]
  Sync -. "隐私与视野过滤\n(visibility.go)" .-> Client[客户端表现与状态同步]
```

**强制依赖边界**（由根包 `dependency_boundary_test.go` 校验）：
- `gameplay/skill` 非测试代码只依赖标准库、`gameplay/skill/combat` 与 `metrics`，**严禁** import `framework/nest`、`gameplay/heartbeat`、`gameplay/timedomain` 或 `infra/base/fctx`。
- `combatcomponent` 仅允许 [beat.go](../../gameplay/skill/combatcomponent/beat.go) 与 [runtime_beat.go](../../gameplay/skill/combatcomponent/runtime_beat.go) 两个适配文件 import `heartbeat` 与 `timedomain`，确保技能与 Buff 推进规则可同时复用在心跳实体与 Lockstep 定步长房间中。

## 2. 关键设计不变量与核心契约

### 编译器与不可变 `Program`

1. **前置解析限额与严格语法**：[parse.go](../../gameplay/skill/parse.go) 在进入语义解码前用 `ParseLimits` 拒绝超限/非规范 JSON 与嵌套重复键，不保留可变的 Wire 数据。
2. **权威身份与玩法/表现解耦**：[compile_authority.go](../../gameplay/skill/compile_authority.go) 与 [program_identity.go](../../gameplay/skill/program_identity.go) 为 `Program` 计算确定性索引与摘要。修改 `VisualCatalog` **不得改变** `GameplayAuthorityDigest`，运行期启动与恢复校验 `AuthorityIdentity` 精确匹配，不匹配时无副作用拒绝。
3. **Host 能力静态与运行期双重守门**：`CompileEnvironment` 声明目标世界的 `HostCapabilityTable`，编译期即拒绝缺失能力；运行期 `Runtime` 同样拒绝超出 Host 能力表的 `Program`。任何自定义 Host 或包装器（如 `RecordingHost`）必须如实转发可选接口并可通过 `CheckHostCapabilities` 探针检查，禁止“声明支持但未转发”。

### 运行时执行域、回滚边界与 Checkpoint

1. **双回滚域分离**：技能 `Runtime` 本身**不在** Nest 的事务回滚域内；经由 `HostAdapter` 落入 `CombatDao` 的属性、资源、Buff 变更随 Nest DAO 事务回滚（[component.go](../../gameplay/skill/combatcomponent/component.go) 强制要求任何修改必须在事务内完成，否则在改动状态前 panic）。因此心跳驱动推进 `Runtime` 时，单步错误走 `OnError` 上报而拍本身返回 `nil`，避免回滚 DAO 导致 `Runtime` 与 `CombatDao` 撕裂。
2. **Spawn 与 Summon 生命周期分离**：
   - **Spawn**（[spawn.go](../../gameplay/skill/spawn.go)）：由技能 `Runtime` 托管的投射物/区域/运动体，经过 `MotionPipeline` 固定阶段顺序逐 tick 推进，支持 `Cast` 交接与延迟停止重试（`StopPending` 跨 Checkpoint 保留，超限时才在 `Advance` 末尾废弃清理）。
   - **Summon / OwnedEntity**（[host_owned_entity.go](../../gameplay/skill/host_owned_entity.go)）：由 Host 世界权威管理的召唤实体，通过 `OwnedEntityRuntimeHost` 执行原子替换策略与归属查询，不得与 Spawn 混用。
3. **Checkpoint 版本严格匹配与所有权隔离**：[runtime_checkpoint.go](../../gameplay/skill/runtime_checkpoint.go) 产出的字节序列完全确定性，恢复时仅接受当前 `RuntimeCheckpointVersion`，旧版本直接返回 `ErrCheckpointUnsupported`；已完成施法淘汰顺序由独立完成序列表决定，仍被活跃 Spawn 或引用锚定的已完成施法不提前驱逐。[runtime_checkpoint_ownership.go](../../gameplay/skill/runtime_checkpoint_ownership.go) 提供 `detachedCheckpointPayload`，确保每次从载荷重建的 `Runtime` 都获得独立的 `StateMutationBaseline` 副本，避免跨分支共享可变状态。
4. **进程内强类型控制候选（`RuntimeControlCandidate`）**：[runtime_control_candidate.go](../../gameplay/skill/runtime_control_candidate.go) 提供 `CaptureControlCandidate` 与 `RestoreControlCandidate`，作为面向纯控制场景（如 WorldTBS `skillcast`/`skillbattle` 内存候选边界）的不可变进程内快照。该边界刻意限定在仅含单实体输入与 `cast_execute` 任务的窄契约内：不接受 `PassiveRouter`、`TraceSink`、Spawn、持久化状态、局部变量或非标准任务，越界直接返回 `ErrControlCandidateUnsupported`，不静默降级或丢弃字段；与字节 `Checkpoint` 不同，它不受 64 MiB 序列化体积与 JSON 解析预算限制，但仍遵守 `CheckpointMaxRecords` 与运行期容量限制，且仅用于进程内候选隔离而非持久化格式。
5. **队列与留存有界**：外部事件队列、被动触发候选队列、Trace 缓冲、已完成施法留存与 `VisualPlanCache` 均有硬上限，满载时明确拒绝或按策略淘汰，不无限增长。

### 表现同步与组合校验

- **有序下发与隐私过滤**：[presentation.go](../../gameplay/skill/presentation.go) 的表现事件按提交顺序产出；[skillsync](../../gameplay/skill/skillsync/skillsync.go) 通过 `Projector`、`VisibilityPolicy`（[visibility.go](../../gameplay/skill/skillsync/visibility.go)）做字段级与实体级隐私裁剪，经 `Outbox` / `FileOutboxStore` 持久化中继，消费侧 `Applier` 按事务语义应用并支持 `SchemaRegistry` 迁移。
- **技能组合约束（`skillcompose`）**：[contract.go](../../gameplay/skill/skillcompose/contract.go) 与 [validator.go](../../gameplay/skill/skillcompose/validator.go) 确保调用方策略只能收紧不能放宽，且所有派生特征均能追溯到已授权源技能的因果图。

### 分层属性与网格空间

- **`gameplay/attribute`**：[container.go](../../gameplay/attribute/container.go) 维护多层隔离属性，零值 `Selector` 表示基础层；`Snapshot` 在容器锁内深拷贝返回，防止外部读取撕裂或反向污染。
- **`infra/base/spatial`**：[block_index.go](../../infra/base/spatial/block_index.go) 与 [pathfind.go](../../infra/base/spatial/pathfind.go) 提供与业务解耦的定长块空间索引和网格 A* 寻路，供移动与区域查询复用。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **技能解析与编译** | [gameplay/skill/parse.go](../../gameplay/skill/parse.go)、[compile.go](../../gameplay/skill/compile.go)、[compile_environment.go](../../gameplay/skill/compile_environment.go)、[lower.go](../../gameplay/skill/lower.go)、[program.go](../../gameplay/skill/program.go) | JSON/Wire 解析限额、环境目录与能力校验、IR 规范化/类型与预算检查、降级生成不可变 `Program` |
| **技能运行时与推进** | [gameplay/skill/runtime.go](../../gameplay/skill/runtime.go)、[executor.go](../../gameplay/skill/executor.go)、[scheduler.go](../../gameplay/skill/scheduler.go)、[spawn.go](../../gameplay/skill/spawn.go)、[runtime_checkpoint.go](../../gameplay/skill/runtime_checkpoint.go)、[runtime_checkpoint_ownership.go](../../gameplay/skill/runtime_checkpoint_ownership.go)、[runtime_control_candidate.go](../../gameplay/skill/runtime_control_candidate.go)、[stepper.go](../../gameplay/skill/stepper.go)、[tick_clock.go](../../gameplay/skill/tick_clock.go) | 施法窗口与策略、任务调度、Spawn 运动管线与停止重试、Checkpoint 序列化与基线深拷贝隔离、进程内强类型控制候选、逐 tick 推进器（驱动契约详看 [10 时间与定时器](10-time.md)） |
| **WorldTBS 技能控制与战役桥接** | [gameplay/worldtbs/skillcast/controller.go](../../gameplay/worldtbs/skillcast/controller.go)、[candidate.go](../../gameplay/worldtbs/skillcast/candidate.go)、[definition.go](../../gameplay/worldtbs/skillcast/definition.go)、[host.go](../../gameplay/worldtbs/skillcast/host.go)、[gameplay/worldtbs/skillbattle/campaign.go](../../gameplay/worldtbs/skillbattle/campaign.go)、[control_boundary.go](../../gameplay/worldtbs/skillbattle/control_boundary.go)、[effects_profile.go](../../gameplay/worldtbs/skillbattle/effects_profile.go) | 面向 WorldTBS 逻辑回合的收费前摇控制桥接、`worldtbs_charge` 受控 Host、强类型内存候选边界（`NewWithMemoryCandidates`）、v2 冻结 `CastEffects` 载荷校验与单 owner 业务提交（使用说明见 [WorldTBS 引擎文档](../gameplay/world-tbs.md)） |
| **Host 契约与回放** | [gameplay/skill/host.go](../../gameplay/skill/host.go)、[host_capability_check.go](../../gameplay/skill/host_capability_check.go)、[memory_host.go](../../gameplay/skill/memory_host.go)、[replay.go](../../gameplay/skill/replay.go) | Host 查询/选目标/效果命令接口、能力探针、内存参考 Host、录制与回放验证 |
| **战斗数值与实体组件** | [gameplay/skill/combat/attributes.go](../../gameplay/skill/combat/attributes.go)、[buffs.go](../../gameplay/skill/combat/buffs.go)、[damage.go](../../gameplay/skill/combat/damage.go)、[gameplay/skill/combatcomponent/component.go](../../gameplay/skill/combatcomponent/component.go)、[adapter.go](../../gameplay/skill/combatcomponent/adapter.go)、[status_bridge.go](../../gameplay/skill/combatcomponent/status_bridge.go)、[state_bridge.go](../../gameplay/skill/combatcomponent/state_bridge.go) | 伤害/护盾/治疗结算、Buff 叠加驱散、`CombatDao` 事务回滚、Host 适配、Buff 到 `gameplay/state` 桥接 |
| **驱动适配（心跳）** | [gameplay/skill/combatcomponent/buff_stepper.go](../../gameplay/skill/combatcomponent/buff_stepper.go)、[beat.go](../../gameplay/skill/combatcomponent/beat.go)、[runtime_beat.go](../../gameplay/skill/combatcomponent/runtime_beat.go) | 与驱动无关的 Buff 推进、`RuntimeBeat` 与 `BuffBeat` 心跳适配 |
| **表现同步与技能组合** | [gameplay/skill/presentation.go](../../gameplay/skill/presentation.go)、[skillsync/coordinator.go](../../gameplay/skill/skillsync/coordinator.go)、[skillsync/outbox.go](../../gameplay/skill/skillsync/outbox.go)、[skillsync/applier.go](../../gameplay/skill/skillsync/applier.go)、[skillcompose/validator.go](../../gameplay/skill/skillcompose/validator.go) | 表现事件/视觉缓存、Outbox 同步协调与消费端应用、技能合成契约校验 |
| **属性容器与空间索引** | [gameplay/attribute/container.go](../../gameplay/attribute/container.go)、[infra/base/spatial/block_index.go](../../infra/base/spatial/block_index.go)、[pathfind.go](../../infra/base/spatial/pathfind.go)、[terrain.go](../../infra/base/spatial/terrain.go) | 多层属性快照、分块空间索引、网格地形与寻路 |

## 4. 验证与回归测试入口

```bash
# 全量单测 + 竞态检测（包含编译期变异属性测试与增量提交快照比对）
GOWORK=off go test -race -count=1 ./gameplay/skill/... ./gameplay/attribute/... ./infra/base/spatial/...

# 按关注点快速定向回归（含控制候选、Checkpoint 所有权与 CastDiff）
GOWORK=off go test -count=1 -run 'Test.*(Host|Spawn|Checkpoint|Combat|ControlCandidate|CastDiff)' ./gameplay/skill/...

# WorldTBS 技能控制桥接与战役契约回归（含内存候选边界对照）
GOWORK=off go test -race -count=1 ./gameplay/worldtbs/skillcast/... ./gameplay/worldtbs/skillbattle/...

# 依赖边界守卫（确保 skill 不引入 Nest/心跳，combatcomponent 仅适配文件依赖心跳）
GOWORK=off go test -count=1 -run 'TestCombatAndSkillDependencyBoundary|TestCombatComponentHeartbeatStaysInTheAdapters' .

# 独立模块：skillsync 端到端崩溃恢复测试（有独立 go.mod，主目录命令不会运行它）
(cd gameplay/skill/integration/sync-e2e && GOWORK=off go test -count=1 ./...)

# 可选协议浸泡测试（默认跳过，建议同时加大 -timeout）
(cd gameplay/skill/integration/sync-e2e && ROOST_SYNC_SOAK=1 ROOST_SYNC_SOAK_DURATION=5m GOWORK=off go test -timeout 10m -run TestProtocolSoak .)
```
