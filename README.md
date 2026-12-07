# Roost

Roost 是用 Go 编写的游戏服务器框架。业务代码只需用 Entity、Component 和 DAO 描述玩家、怪物、房间、联盟等游戏对象，在 Nest handler 里编写规则；并发加锁、本地 WAL 持久化、异步落库、状态同步、跨服协作与样板代码由框架和生成器统一处理。

## 核心能力

| 层次 | 模块 | 解决的问题 |
| --- | --- | --- |
| 运行时调度 | **Nest & Entity** | 按目标实体自动排序加锁，区分 `short` / `long` / `io` 三池，支持伴生实体、对等实体组与 `Await` 异步续行 |
| 持久化与事务 | **DataEngine & WAL** | 生成的 DAO 自动追踪脏路径，提交时写本地 WAL 并异步落库至 MongoDB，支持递归 `$set/$unset` 增量更新与 Transactional Outbox |
| 同步与实时对局 | **Sync & Lockstep** | 实体状态按 Protobuf 字段补丁增量下发，支持 Interest / Block AOI 视野裁剪、帧同步 Lockstep 与 PhysX Chunk 多刚体复制 |
| 跨服与分布协作 | **Remote / Mirror / Saga** | 共享实体的跨进程权威写入与只读镜像，以及基于持久化状态机与倒序补偿的跨服务长事务 |
| 接入与领域服务 | **Gate & Services** | 嵌入 TCP / 独立 Gate、WebSocket；独立 Gate 可选 [KCP Hybrid](docs/networking/gateway-dual-transport.md)（备用 TCP 可接管、协商 RM01 后可换网续传，不提供玩家 Gate QUIC，房间 `nettransport.QUICTransport` 独立保留）；内置账号、邮件、聊天、排行、匹配、物理房间、大厅与转发等 13 个领域服务，Relay 支持普通房主制[尽力恢复](docs/networking/relay-hosted-recovery.md)与可选 [DL1 可靠交付](docs/networking/relay-delivery.md) |
| 业务复用与工程化 | **Codegen & Modules** | `roost` CLI 生成实体、DAO、协议与配置表代码；内置 56 个可按需安装的业务模块与 3 套玩法配方 |

```mermaid
flowchart LR
    Client["客户端<br/>C# / Unity / TS / C++ / Robot"]
    Gate["接入层<br/>Gate (TCP / WS / Dual) 或嵌入 TCP"]
    Ctrl["Controller<br/>鉴权 · 协议解包 · Sender 调用"]
    Nest["Nest 调度器<br/>short / long / io 三池 · 实体锁域"]
    Entity["Entity / Component / DAO<br/>业务规则 · 内存回滚 · 脏路径记录"]
    DE["DataEngine<br/>本地 WAL · 异步落库 (MongoDB) · Outbox"]
    Sync["Sync<br/>EntitySync (PB 增量) · Interest / AOI · Lockstep"]
    Cluster["分布式扩展<br/>Remote / Mirror · Saga · 领域服务"]

    Client <--> Gate
    Gate <--> Ctrl
    Ctrl --> Nest
    Nest --> Entity
    Entity --> DE
    Entity --> Sync
    Sync --> Gate
    Nest <--> Cluster
```

## 快速开始

运行环境要求 **Go 1.27+**（支持 macOS 和 Linux）。

```sh
# 安装 roost 命令行工具
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest

# 创建基于 game 模板的新工程
roost project new planet -module github.com/your-account/planet -template game
cd planet

# 启动本机依赖并编译运行全部服务
make dev-up
make dev-run
```

建好工程后，可通过 `roost project next` 获取当前阶段的下一步建议，用 `roost module add wallet` 等命令按需安装业务模块。运行 `roost help` 可查看全部命令，`roost help <主题>` 查看最小示例。

推荐的初次上手路径：

1. [快速入门](docs/getting-started/quickstart.md)：零外部依赖跑通配置热更与技能示例，通过“购买道具”建立核心心智模型。
2. [架构全景](docs/getting-started/architecture.md)：掌握进程拓扑、请求全链路与仓库各目录边界。
3. [代码生成器指南](codegen/README.md)与[示例工程 game-demo](demo/README.md)：查看包含登录、移动、战斗、副本、联盟与压测的完整可运行工程。

## 写业务前必知的三条原则

1. **所有实体读写都放在 Nest handler 内完成。** Nest 在进入 handler 前已按固定顺序锁住声明的目标实体，业务代码无需手动加锁，也不要另起 goroutine 读写 Entity 或 DAO。外部数据库查询、HTTP 请求等慢操作应放在 I/O 阶段或通过 `nest.Await` 释放实体锁后执行，避免占用业务 worker。详见 [Nest 调度与实体](docs/core/nest-entity.md) 与 [Nest 三池与 Await](docs/core/nest-await.md)。
2. **调用 setter 不等于已经落盘。** DAO setter 仅记录脏字段与同步增量；handler 正常返回后，框架统一打包提交并在提交达成后推送 Sync。若 handler 返回错误，内存改动是否撤销取决于声明的回滚策略。
3. **区分“写入 WAL”“事务完成”与“数据库可见”三个时刻。** 正常路径下业务不用操心底层细节；但调用方收到“提交结果未知”或超时错误时，**不要盲目重试**（可能导致重复扣费或重复发奖），应先按错误判别表确认事务是否可能已提交，并结合业务幂等键核对，见 [判断回复错误：是否已提交、能否重试](docs/core/nest-entity.md#6-判断回复错误是否已提交能否重试)。

## 文档中心

| 你想做什么 | 入口 |
| --- | --- |
| 按角色浏览全部文档 | [文档中心首页](docs/README.md) |
| 理解运行时架构与请求链路 | [架构全景](docs/getting-started/architecture.md) · [核心机制](docs/core/README.md) |
| 速查高频概念与术语 | [术语表](docs/getting-started/glossary.md) |
| 按玩法类型参考建模与架构 | [玩法实战指南](docs/genres/README.md) |
| 挑选可安装的现成业务模块 | [业务模块目录](modules/README.md) |
| 接入客户端协议与多语言 SDK | [客户端手册](client/README.md) · [网络与接入](docs/networking/README.md) |
| 编写技能、战斗、物理或大世界逻辑 | [玩法能力](docs/gameplay/README.md) · [技能系统手册](docs/skill/README.md) |
| 查阅性能基线与复跑压测 | [性能文档](docs/performance/README.md) |
| 查找源码包职责、能力与已知限制 | [全包源码索引](docs/reference/packages.md) · [能力清单](docs/reference/capabilities.md) · [已知限制与验证边界](docs/reference/known-limits.md) |
| 使用 AI 助手按玩法生成整套服务端 | [Claude Code 安装入口](claude-skill/README.md) · [roost-genre 工作流](docs/agent-skills/roost-genre/SKILL.md) |
| 查看版本基线、近期变动与升级注意 | [Changelog](CHANGELOG.md) |

## 仓库结构

| 目录 | 职责 |
| --- | --- |
| `framework/` | 运行时内核：App 生命周期、Nest、Entity、DataEngine、WAL、Sync、Remote Entity、Saga、配置表 |
| `infra/` | 基础设施：网络（Gate、Dual、WebSocket、NATS、etcd、HTTP）、存储（Mongo/Redis/VersionStore）、时钟、观测、原生 PhysX 绑定 |
| `gameplay/` | 可选玩法库：技能与战斗、属性、AI 决策、关卡组件、心跳、移动、区域摘要、可编辑地形、CellWorld 分区、WorldTBS |
| `service/` | 独立领域服务实现：account、activity、chat、directory、global、lobby、mail、match、physicsroom、platform、rank、relay、session |
| `wiring/` | App 装配层：声明配置 Schema、依赖注册、Mod/ClientMod 生命周期接线 |
| `modules/` | 56 个可安装业务模块与 3 套配方（`casual`、`cellworld`、`turn-pvp`） |
| `codegen/`、`demo/` | `roost` 代码生成器与完整示例工程 `game-demo` 模板 |
| `client/`、`robot/` | 多语言客户端协议与 SDK（Go / C# / Unity / TypeScript / C++ & Unreal）及压测机器人 |

导入框架包时直接使用具体路径，例如 `github.com/tjbdwanghaibo/roost-core/framework/nest` 或 `github.com/tjbdwanghaibo/roost-core/service/account`。

## 开发与测试

在仓库根目录执行以下命令进行构建与验证：

```sh
GOWORK=off go generate ./...
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test -timeout 30m ./...
```

- `codegen/internal/roost` 包含完整的端到端工程生成与编译校验，耗时约 5～10 分钟，需设置足够超时。
- 修改并发调度、实体锁、同步或网络传输相关代码后，应对受影响包追加 `-race` 回归。
- 修改生成器或模板后，应实际生成一个目标工程并验证编译与测试。
- 依赖 MongoDB、Redis、NATS 或 etcd 的集成测试在未配置外部环境时会跳过；跳过不代表通过，上线前需在完整依赖环境下执行验证。
