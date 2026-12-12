# 领域服务与工具链

在核心运行时之外，Roost 提供三类开箱即用的工程支撑：13 个可内嵌也可独立拆服的**领域服务**（`service/`）、统一配置与依赖装配的 **Wiring 层**（`wiring/`），以及消除样板代码的 **Codegen 工具链**（`codegen/`）。物理权威多人房间作为典型领域服务，也在本分区给出完整部署与对接指南。

## 协作关系

```mermaid
flowchart LR
    Codegen["Codegen (roost CLI)<br/>扫描标记生成 DAO / 协议 / RPC / 装配胶水"]
    Wiring["Wiring (wiring/*)<br/>ConfigSchema · Mod / ClientMod · Registry"]
    Domain["Domain Services (service/*)<br/>account · mail · chat · rank · match · physicsroom ..."]
    App["业务进程 (App)<br/>本进程内嵌 owner 或跨进程调用 client"]

    Codegen -->|"生成工程骨架与接线"| Wiring
    Wiring -->|"装配进 App 生命周期"| App
    Wiring -->|"构造与生命周期委托"| Domain
```

- **选“内嵌”还是“独立进程”**：每个领域服务都区分持有数据的 **owner（Mod）** 和发起调用的 **client（ClientMod）**。前期可将多个领域服务与 Game 混布在同一进程中降低运维复杂度，后期无需修改业务调用代码即可拆分为独立服务进程。
- **理解 Wiring 与领域服务的边界**：领域模型、存储实现与业务状态机全部留在 `service/`；`wiring/` 只负责声明 YAML 配置项、向 `App` 注册能力并按依赖拓扑启停。

## 文档目录

| 文档 | 核心内容 |
| --- | --- |
| [Service 领域服务](domain-services.md) | 账号、邮件、聊天、排行、匹配、活动、平台、目录、会话等 13 个领域服务的 owner/client 模式与拆分部署 |
| [Wiring 装配](wiring.md) | 通过 `ConfigSchema` 声明配置、编排 Mod 依赖顺序、使用 `mongo.database_prefix` 及编写自定义 Mod |
| [Codegen 设计与契约](codegen.md) | `roost` 代码生成器的核心契约、生成物边界、最低框架版本校验以及 CI 上线前检查流 |
| [物理房间服务](physics-room.md) | 50Hz 原生 PhysX 多房间托管、关卡区域触发与重生流程、多刚体角色骨骼复制（RP4）及 Unity 对照；也可托管 owner 登记的非 PhysX 玩法房间与绝对开局期限 |
| [登录选服与 Jolt 房间接入](jolt-room-plan.md) | 客户端经 Portal 登录选服后，沿用 Gate / Game / 业务 Room 进入 Jolt 权威战斗房的三步链路 |
| [Jolt 权威副本与动作提取](jolt-dungeon.md) | 可选进程内 Jolt 固定步战斗实例（`service/dungeon`，`-tags jolt`）、离线骨骼球代理提取与 Unity 本机验证；联机可[复用现有 Rooms owner 与 Game 接入](jolt-rooms.md)，与 PhysX 保留各自的物理和帧格式 |

## 13 个内置领域服务速览

| 分类 | 领域包（`service/`） | 职责 |
| --- | --- | --- |
| 账号与路由 | `account`、`directory`、`global` | 账号鉴权、区服登记与唯一命名/全局路由目录 |
| 社交与运营 | `mail`、`chat`、`rank`、`activity`、`platform` | 邮件投递、世界/私聊频道、排行榜、周期活动与渠道充值验签 |
| 匹配与局内 | `match`、`session`、`physicsroom` | 跨服匹配队列、有期限副本会话（Run）与 50Hz 原生 PhysX 物理房 |
| 开房间联机 | `lobby`、`relay` | 无玩法服务器模式下的房间大厅发现与高速帧转发 |

## 延伸参考

- **CLI 命令与标记语法速查**：[生成器入门](../../codegen/README.md) · [命令与标记参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [标记与字段 tag 手册](../../codegen/docs/TAGS.zh-CN.md) · [项目生成器手册](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)
- **装配目录总览**：[wiring/README.md](../../wiring/README.md)
- **可安装业务源码模块**：如果需要在领域服务之上直接复用成套玩家侧玩法代码（如商城、邮箱领取、联盟、匹配房间），直接查阅 [业务模块目录](../../modules/README.md)。
