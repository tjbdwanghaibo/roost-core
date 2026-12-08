# Roost 文档中心

按你的角色和当前任务，从下面直接切入对应文档。

## 按角色阅读路线

### 1. 新人上手与架构评估
先建立对框架边界与核心模型的直觉，再跑通第一个可运行工程：
1. [快速入门](getting-started/quickstart.md) — 零数据库跑通配置热更与技能示例，用“购买道具”看清 Nest、DataEngine 与 Sync 的协作方式。
2. [架构全景](getting-started/architecture.md) — 整体分层、进程部署拓扑、一次玩家请求的全链路时序以及仓内各目录职责边界。
3. [术语表](getting-started/glossary.md) — 一眼读懂 Entity、Nest 三池、WAL 异步落库、伴生实体、对等组、Mirror、Saga、Fence 等高频概念。
4. [核心机制导览](core/README.md) → [框架总览](core/overview.md) — 掌握确认点语义与核心模块阅读顺序。

### 2. 服务端业务开发
明确玩法建模方式，优先复用现成模块，再聚焦手写业务差异：
- **脚手架与生成流**：[代码生成器入门](../codegen/README.md) · [命令与标记参考](../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [标记与字段 tag 手册](../codegen/docs/TAGS.zh-CN.md) · [项目生成器手册](../codegen/docs/PROJECT_GENERATOR.zh-CN.md)
- **开箱业务模块**：[56 个业务模块与 3 套配方](../modules/README.md)（登录、钱包、背包、商店、邮件、聊天、联盟、房间、匹配、场景、换服等）
- **完整参考工程**：[game-demo 模板](../demo/README.md) · [功能逐项说明](../demo/WALKTHROUGH.md)
- **按玩法挑方案**：[玩法实战指南](genres/README.md)（SLG、MMORPG、MOBA、自走棋、卡牌、塔防、派对房、生存撤离、放置、合成等）
- **专项玩法能力**：[玩法能力](gameplay/README.md) · [游戏内技能系统手册](skill/README.md)

### 3. 客户端接入与网络调优
- **多语言 SDK 与协议**：[客户端协议与 SDK 手册](../client/README.md)（Go wire、C#/.NET、Unity 与 WebGL、TypeScript、C++ & Unreal）
- **网关与接入方式**：[网络与接入](networking/README.md)（嵌入 TCP、独立 Gate、WebSocket、可选的玩家 Gate Dual（TCP + KCP，Hybrid 可协商 RM01 换网续传）、Lobby / Relay、玩家协议与弱网体验优化）
- **状态同步契约**：[Sync、Lockstep 与客户端](core/sync.md) · [DAO 同步使用 Protobuf](core/dao-sync-protobuf.md)

### 4. 上线部署、压测与运维
- **上线前核对边界**：[已知限制与验证边界](reference/known-limits.md)（版本兼容、接入层与 Relay DL1、Lockstep、Saga、WorldTBS 与验证范围）
- **可观测与排障**：[运维与上线](operations/README.md)（ops 端点、Prometheus 指标清单、日志、健康检查与 GM 命令）
- **数据与区服运维**：[新部署的开服登记、人数与选服](operations/server-state-storage.md) · [玩家跨服迁移、合服与换服](operations/player-migration.md) · [业务 Schema 离线迁移](operations/schema-migration.md)
- **性能与压测**：[性能基准与复跑方法](performance/README.md) · [Robot 功能验收与压测](genres/robot.md)

### 5. 框架维护与源码贡献
- **内部架构与源码导读**：[内部实现导读](internals/README.md)（`00-overview` 至 `14-foundation`，聚焦模块分层、设计不变量、关键入口文件与回归命令）
- **按包查找归属与边界**：[全包源码索引](reference/packages.md) · [能力清单](reference/capabilities.md) · [已知限制与验证边界](reference/known-limits.md)

### 6. AI 辅助建服
- [Claude Code 一键安装入口](../claude-skill/README.md) — 在自己的业务项目里直接引入 `roost-genre`，无需本地克隆 `roost-core`。
- [roost-genre 建服工作流](agent-skills/roost-genre/SKILL.md) — 面向 AI 编程助手的标准建服规范，按玩法需求自动组合模板、模块、生成标记与验收脚本。

---

## 文档分区总览（`docs/`）

| 分区 | 定位 | 入口 |
| --- | --- | --- |
| `docs/getting-started/` | 快速入门、架构全景图、顶层目录职责与高频术语表 | [快速入门](getting-started/quickstart.md) · [架构全景](getting-started/architecture.md) · [术语表](getting-started/glossary.md) |
| `docs/core/` | 运行时内核：App、Nest、Entity、DataEngine、Sync、Remote/Mirror、Saga、配置与时间 | [核心机制](core/README.md) |
| `docs/networking/` | 接入层：玩家协议、Gate 与独立部署、WebSocket、Dual（TCP + KCP）、Lobby/Relay 与弱网调优 | [网络与接入](networking/README.md) |
| `docs/services/` | 13 个领域服务、Wiring 装配层、Codegen 契约与物理房间服务 | [领域服务与工具链](services/README.md) |
| `docs/gameplay/` | 可选玩法引擎：技能战斗、AI 决策、关卡组件、PhysX/Chunk、区域层、WorldTBS | [玩法能力](gameplay/README.md) |
| `docs/skill/` | 游戏内技能系统专项文档（DSL、施法与战斗、实现、测试、表现同步） | [技能系统手册](skill/README.md) |
| `docs/genres/` | 12 篇分玩法建模与架构指南 + Robot 压测手册 | [玩法实战指南](genres/README.md) |
| `docs/operations/` | 观测与运维、Prometheus 指标清单、合服/搬机/换服、Schema 迁移 | [运维与上线](operations/README.md) |
| `docs/performance/` | 各类链路性能基准报告、弱网测试数据与复跑脚本说明 | [性能文档](performance/README.md) |
| `docs/reference/` | 框架能力支持矩阵、已知限制与验证边界、全仓库 Go 包源码索引 | [能力清单](reference/capabilities.md) · [已知限制与验证边界](reference/known-limits.md) · [全包源码索引](reference/packages.md) |
| `docs/internals/` | 给框架贡献者看的 15 篇架构与源码导读、设计不变量与回归测试命令 | [内部实现导读](internals/README.md) |
| `docs/agent-skills/` | 面向 AI 助手的玩法建服 Skill 规范 | [roost-genre](agent-skills/roost-genre/SKILL.md) |

## 仓库协同目录索引

除 `docs/` 外，工程工具、模块源码、示例工程与客户端 SDK 的配套文档直接位于对应源码目录下：

| 目录 | 内容说明 | 文档入口 |
| --- | --- | --- |
| `codegen/` | `roost` CLI 脚手架与全部代码生成器文档 | [生成器入门](../codegen/README.md) |
| `modules/` | 56 个可按需安装的业务模块与 3 套配方，含各模块独立 README | [业务模块目录](../modules/README.md) |
| `demo/` | 完整游戏服务端模板 `game-demo` 与逐项设计拆解 | [game-demo 说明](../demo/README.md) · [功能拆解](../demo/WALKTHROUGH.md) |
| `wiring/` | App 装配层目录、Mod 接入与 13 个领域服务接线速查 | [Wiring 入口](../wiring/README.md) · [领域服务接入](../wiring/SERVICES.md) |
| `client/` | 线上协议规范及 Go / C# / Unity / TypeScript / C++ & Unreal 客户端 SDK | [客户端手册](../client/README.md) |
| `robot/` | 真实协议压测与自动化验收机器人源码 | [Robot 源码](../robot) · [使用指南](genres/robot.md) |
| `CHANGELOG.md` | 当前版本基线、近期变动与升级注意 | [Changelog](../CHANGELOG.md) |
