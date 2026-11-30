# Roost 文档

这里是 Roost 文档的入口。Roost 是用 Go 写的游戏服务器框架。这一页告诉你第一次来先读什么，以及要做某件事时该翻哪份文档。

## 从这里开始

想先把一个工程跑起来，执行下面几条命令。需要 Go 1.27 或更新的版本，支持 macOS 和 Linux。

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest

roost project new planet -module github.com/your-account/planet -template game
cd planet
make dev-up      # 用 compose 起本机依赖
make dev-run     # 编译并启动全部服务
```

之后每一步该做什么，问 `roost project next`。

第一次接触 Roost，建议按这个顺序读：

1. [入门](GETTING-STARTED.md)：用一次“购买道具”讲清 Nest、DataEngine 和 Sync 三块核心，并运行一个不需要数据库的示例。
2. [生成器](../codegen/README.md)：建工程、加实体和协议、生成代码。
3. [示例工程 game-demo](../demo/README.md)：一个能登录、移动、战斗的完整工程。

## 按要做的事找文档

| 想做的事 | 看哪里 |
| --- | --- |
| 理解某个模块怎么工作、查它的契约 | [框架手册](framework/README.md)。核心是 Nest、DataEngine、Sync，其次是 Service、Codegen、Wiring，再往后是其他包和专项契约 |
| 查框架有没有某项能力、怎么接入 | [能力清单](framework/CAPABILITIES.md) |
| 找某个包在哪、管什么 | [包索引](framework/PACKAGES.md) |
| 建工程、写生成标记 | [生成器入门](../codegen/README.md) · [命令与标记参考](../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [标记与字段 tag 手册](../codegen/docs/TAGS.zh-CN.md) · [项目生成器](../codegen/docs/PROJECT_GENERATOR.zh-CN.md) |
| 跑完整的示例工程 | [game-demo 模板](../demo/README.md) · [功能逐项说明](../demo/WALKTHROUGH.md) |
| 挑现成的业务模块 | [模块目录](../modules/README.md) |
| 写技能、接战斗 | [Skill 手册](skill/README.md) |
| 接客户端 | [客户端协议与 SDK](../client/README.md) |
| 收到回复错误，判断能不能重试 | [Nest 调度与实体](framework/guide/02-nest-entity.md)里的“回复错误判别”一节 |
| 看性能数据、自己复跑 | [性能文档](performance/README.md) |
| 让 AI 助手按玩法生成整套服务端 | [roost-genre](agent-skills/roost-genre/SKILL.md) |
| 查版本变化 | [CHANGELOG](../CHANGELOG.md)。`[Unreleased]` 段是还没发版的变化，它下面第一段是最新发布版本 |

## 专题

这几篇各讲一件跨模块的事，框架手册里也能找到。

| 想了解的事 | 看哪里 |
| --- | --- |
| 客户端怎样接入：嵌入 Game 的 TCP 和独立 Gate | [Gate 与 Game 接入](framework/GATEWAY.md)讲用法和协议契约，[Gate 实现契约](framework/GATEWAY-IMPLEMENTATION.md)讲绑定、通道、发送、资源与停机 |
| 仓库的目录怎么分、每个目录管什么 | [包目录与职责边界](framework/PACKAGE-REORGANIZATION.md) |
| handler 跑在哪个池、怎样做异步等待 | [Nest 三池与 Await](framework/NEST-AWAIT.md)：short、long、io 三个池，匿名异步恢复，以及池命名迁移表 |

## 文档放在哪

| 位置 | 内容 |
| --- | --- |
| `docs/GETTING-STARTED.md` | 入门 |
| `docs/framework/` | 框架手册。`guide/` 讲设计与使用，`impl/` 讲实现与源码，其余文件是专题和专项契约 |
| `docs/skill/` | 游戏内技能系统 |
| `docs/performance/` | 性能基线和复跑方法 |
| `docs/agent-skills/roost-genre/` | 给 AI 助手用的建服流程 |
| `codegen/README.md`、`codegen/docs/` | 命令行工具 `roost` 和各生成器的说明 |
| `demo/` | 示例工程 game-demo 的模板和说明 |
| `modules/` | 业务模块，每个模块目录下有自己的 README |
| `client/` | 客户端协议与 SDK |

## 限制

- main 分支上的文档可能讲到还没发版的能力。你用的是某个发布版时，先看 [CHANGELOG](../CHANGELOG.md) 的 `[Unreleased]` 段，确认要用的能力不在里面。
- 文档里有两种 skill。[Skill 手册](skill/README.md)讲游戏内的技能系统，[roost-genre](agent-skills/roost-genre/SKILL.md) 是给 AI 助手用的建服流程。要找的内容对不上时，换另一份看。
