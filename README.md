# Roost

Roost 是用 Go 写的游戏服务器框架。你用 Entity 描述玩家、怪物、公会这些游戏对象，用 handler 写业务逻辑；调度、存档、把状态同步给客户端，由框架完成。

| 模块 | 做什么 |
| --- | --- |
| Entity | 游戏对象，由组件（逻辑）和 DAO（数据）组成 |
| Nest | 调度 handler。handler 运行时已经锁住它要用的 Entity，业务代码不用自己加锁 |
| DataEngine | 存档。handler 里只管改字段，提交、写 WAL、落库由它完成 |
| Sync | 同步。把 Entity 的变化按会话和可见范围发给客户端 |

在这四块之上，还有跨进程实体（Remote）、跨服务事务（Saga）、独立网关（Gate），账号、邮件、聊天、排行榜、匹配等现成服务，以及 55 个可以按需安装的业务模块。

## 快速开始

需要 Go 1.27 或更新的版本，支持 macOS 和 Linux。

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest

roost project new planet -module github.com/your-account/planet -template game
cd planet
make dev-up      # 用 compose 起本机依赖
make dev-run     # 编译并启动全部服务
```

之后每一步该做什么，问 `roost project next`。想加功能时先看有没有现成模块，例如 `roost module add wallet`。`roost help` 列出全部命令，`roost help <主题>` 给出用法和最小示例。

第一次用，建议按这个顺序读：

1. [入门](docs/GETTING-STARTED.md)：用一次“购买道具”讲清 Entity、Nest、DataEngine 和 Sync，并跑一个不需要数据库的例子。
2. [生成器](codegen/README.md)：建工程、加实体和协议、生成代码。
3. [示例工程 game-demo](demo/README.md)：一个能登录、移动、战斗的完整工程。

## 文档

| 想做的事 | 看哪里 |
| --- | --- |
| 理解某个模块怎么工作 | [框架手册](docs/framework/README.md) |
| 找某个包在哪、管什么 | [包索引](docs/framework/PACKAGES.md) |
| 挑现成的业务模块 | [模块目录](modules/README.md) |
| 写技能和战斗 | [Skill 手册](docs/skill/README.md) |
| 看性能数据、自己复跑 | [性能文档](docs/performance/README.md) |
| 让 AI 助手按玩法生成整套服务端 | [roost-genre](docs/agent-skills/roost-genre/SKILL.md) |
| 查版本变化和升级要求 | [CHANGELOG](CHANGELOG.md) |

## 仓库结构

| 目录 | 内容 |
| --- | --- |
| `framework/` | 运行时核心：App 生命周期、Nest、Entity、DataEngine、Sync、Remote、WAL、Saga |
| `infra/` | 基础设施：网络（含网关）、存储、定时器、观测 |
| `gameplay/` | 可选的玩法能力：行为流、AI、属性、技能、分区大世界、回合战斗等 |
| `service/` | 现成服务：账号、邮件、聊天、排行榜、匹配、副本会话等 |
| `wiring/` | 把上面这些接进进程：配置、依赖注入、生命周期 |
| `modules/` | 业务模块，用 `roost module add` 装进你的工程 |
| `codegen/`、`demo/` | 命令行工具 `roost` 和示例工程模板 |
| `client/`、`robot/` | 客户端协议与 SDK、压测机器人 |

导入时直接写具体的包，例如 `framework/nest`、`service/account`。

## 写业务前要知道的三件事

**业务逻辑都放在 handler 里。** Nest 在调用 handler 之前锁好它声明的 Entity，所以 handler 里可以放心读写，不要另起 goroutine 去改 Entity。数据库查询、HTTP 调用这类慢操作放在 handler 之前的 I/O 阶段，或者用 Await，不要在持有 Entity 锁的时候做。

**改字段不等于已经存盘。** setter 只是把字段标成“改过”。handler 返回后，框架把这次的改动打包提交，提交成功再通知 Sync 下发。handler 失败时这些改动撤不撤销，取决于它声明的回滚方式。

**“已写入 WAL”“事务完成”“数据库里查得到”是三个时刻。** 多数情况下不用关心。但如果调用方收到“结果未知”的错误，不能直接重试，否则可能执行两次，处理办法见[回复错误判别](docs/framework/guide/02-nest-entity.md#6-回复错误判别是否可能已提交能否重试)。

## 参与开发

```sh
GOWORK=off go generate ./...
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test -timeout 30m ./...
```

`codegen/internal/roost` 这一个包要跑 5 到 10 分钟，所以超时要放宽。改了并发相关的代码，给受影响的包加 `-race` 再跑一遍；改了生成器，要真的生成一个工程并编译。需要 MongoDB、Redis、NATS 的集成测试默认跳过，跳过不算通过。
