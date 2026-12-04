# 玩法能力

`gameplay/` 目录汇集了与具体题材解耦、可按需组合的通用玩法引擎组件，涵盖技能与战斗属性、配置驱动 AI 决策、通用关卡流程引擎、原生 PhysX 物理与 Chunk 同步、大地图区域摘要视图，以及大世界区域并行回合战斗内核。

这些组件均遵循显式接入原则：未启用时不产生额外线程、索引或同步开销。

## 能力选型速查

| 你想解决的玩法问题 | 选用组件 | 关键特征 |
| --- | --- | --- |
| 技能施放、Buff、属性分层计算与表现同步 | `gameplay/skill` + `attribute` | JSON 技能 DSL 编译为执行计划，由离散 tick 推进，与世界通过 `Host` 解耦 |
| 怪物/NPC 收到刺激时立刻选目标、切策略 | `gameplay/ai/decision` | 纯配置驱动决策内核，输出状态与有序意图，不直接持有实体锁 |
| 副本、闯关房间里的阶段切换、条件触发与一次性结算 | `gameplay/level`（ECA） | 事件-条件-动作组件，带持久化动作账本与幂等回执 |
| 跨拍持续执行巡逻、追击等长时行为 | `gameplay/ai`（行为树） | 跨拍维护 `Running/Success/Failure` 游标，与决策树和 ECA 职责正交 |
| 50Hz 服务端权威刚体物理与多刚体骨骼同步 | `gameplay/physics` + `chunksync` | 可选原生 PhysX 后端，结果随 Nest 事务提交，按区域基线/增量同步 |
| 大地图拉远镜头展示远处地标或区域人数统计 | `gameplay/regionsummary` | 复用普通地图现有 Interest 与 Sync，无需另建独立 AOI |
| SLG / 大世界多战线并发回合交锋、拦截与攻城 | `gameplay/worldtbs` | 按战线并行计算、按战区权威归并，支持确定性重放与按时刻封盘 |

## 文档目录

### 技能、AI 与关卡流程
| 文档 | 核心内容 |
| --- | --- |
| [游戏技能、战斗与空间](combat-and-space.md) | 技能编译与运行时接入、战斗属性与 Buff 组合、空间查询接口及技能同步 |
| [配置驱动的实体 AI 决策](ai-decisions.md) | 用 `gameplay/ai/decision` 在事件或心跳刺激下输出决策状态与意图序列 |
| [关卡组件 LevelComponent](level-component.md) | 通用关卡阶段机、触发规则、宿主事实注入与动作请求回执机制 |
| [AI 决策树与关卡 ECA 选型](ai-vs-level.md) | 对比 `ai/decision`、`ai` 行为树与 `level` ECA 在状态、时间与交付语义上的差异 |

### 物理、大地图与大世界战斗
| 文档 | 核心内容 |
| --- | --- |
| [Chunk 同步与原生 PhysX](chunk-physics.md) | 原生 PhysX 库构建、固定步长步进与 Nest 提交、Chunk 同步契约及 Unity 数值校验 |
| [普通地图的区域层](region-summary.md) | 在 `scenespace` 上挂载可选的公开地标详情与区域聚合计数视图 |
| [WorldTBS 区域并行回合战斗](world-tbs.md) | 三阶段（拦截/交锋/攻城）回合引擎架构、账本持久化、封盘调度与业务模块接入 |
| [WorldTBS 参考战斗回放](world-tbs-replay.md) | 三回合完整野战与攻城回放拆解，演示换目标、蓄力技能与迟到增援的结算规则 |

## 延伸专项文档

- **深入编写技能 DSL 与战斗表现同步**：见 [游戏内技能系统专项手册](../skill/README.md)。
- **多人物理房间托管部署**：见 [物理房间服务](../services/physics-room.md)。
- **固定网格无缝大世界与可编辑地形**：包级说明见 [gameplay/cellworld](../../gameplay/cellworld/README.md) 与 [gameplay/terrain](../../gameplay/terrain/README.md)。
