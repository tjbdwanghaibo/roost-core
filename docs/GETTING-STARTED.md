# 第一次认识和使用 Roost

这份文档写给第一次接触 Roost 的开发者。它用一次“购买道具”讲清一条游戏请求怎样被调度、保存和同步，带你跑一个不需要数据库的示例，然后告诉你下一步读什么。

你需要能读 Go 的结构体、接口、函数、错误返回和 goroutine。分布式事务、WAL 和框架里的各种类型可以以后再学。遇到不认识的词，查文末的[名词表](#名词表)。

Roost 支持 macOS 和 Linux。

## 跑一个不需要数据库的示例

先安装 Git 和 Go 1.27 或更新的版本，用 `go version` 确认。第一次执行可能需要下载 Go 依赖。

```sh
git clone https://github.com/tjbdwanghaibo/roost-core.git
cd roost-core
git checkout "$(git describe --tags --abbrev=0)"   # 切到最新发布 tag；想跟 main 就跳过这一行
cd examples/configgen
GOWORK=off go run .
```

这个示例演示配置表的加载、类型化读取和热更，不需要启动 Mongo、Redis 或 NATS。它把示例数据复制到临时目录，不会改动仓库里的原始数据。

你会看到类似这样的输出：

```text
monster#1=wolf ...
dangling ref rejected: ...
current snapshot still version=1
reloaded: monster#1=dire wolf version=3 ...
```

示例先读出 wolf，再故意提交一次错误的引用，框架拒绝它并保留旧数据，最后成功更新为 dire wolf 后退出。中间会出现一条 `config reload failed` 警告，这是示例在演示错误保护，属于正常输出。

跑不起来时按下表排查。不需要删数据库，也不需要改框架代码。

| 现象 | 怎么办 |
| --- | --- |
| 找不到 `go` 命令 | 检查 Go 安装 |
| 下载依赖失败 | 检查网络和模块源 |
| 找不到配置文件 | 确认当前目录是 `examples/configgen` |

源码在 [examples/configgen/main.go](../examples/configgen/main.go)。

### 再跑一个技能示例

[技能火球](../gameplay/skill/examples/fireball/main.go)是另一个不依赖外部服务的示例。它在独立模块 `gameplay/skill/examples` 里，要先进入这个目录再运行：

```sh
cd ../../gameplay/skill/examples   # 接上面的 examples/configgen；从克隆根目录则 cd gameplay/skill/examples
GOWORK=off go run ./fireball
```

输出以 `cast status: finished`、`target hp: 75`、`caster mana: 25` 开头，随后是冷却和逐 tick 的事件。

## Roost 解决什么问题

假设玩家有 100 金币，要买一件价格为 20 的道具。服务器需要做三件事：

- 确认这次修改不会和其他请求冲突。
- 把 80 金币和新道具可靠地保存下来。
- 让客户端看到新背包。

Roost 把这三件事交给三个核心模块：

| 模块 | 做什么 | 在购买道具中的作用 |
| --- | --- | --- |
| Nest | 安排哪些业务可以执行，并保护正在修改的对象 | 避免购买和其他请求同时改同一个玩家 |
| DataEngine | 保存修改，处理进程重启后的恢复 | 保存金币和背包的这一次修改 |
| Sync | 把允许公开的状态变化发送给接收者 | 告诉客户端金币变成 80，并更新背包 |

业务规则由你来写。价格对不对、道具能不能买、背包满了怎么办，框架不会替你决定。

## 一条购买请求怎样走完

1. 接入层收到请求，确认连接身份并解码。玩家身份来自认证结果，不要相信请求体里的玩家编号。
2. 请求通过生成的调用入口交给 Nest 调度。
3. handler 在受保护的实体上检查金币和背包，再通过 DAO 修改数据。
4. 框架按持久策略记录修改。明确失败和“结果未知”是两种情况，处理方式不同。
5. 达到对应的确认边界后，框架回复调用方，Sync 按可见范围发送状态。

这是流程说明，没有可以直接复制的代码。真实工程里，DAO、handler 参数和生成命令由你的业务定义决定，结构由项目生成器给出。

### 成功回复说明什么

回复调用方、数据库落库、客户端应用，是三个不同的时刻，不一定同时完成。

使用 `strict` 持久策略时，成功回复说明这次修改的 WAL 已经完成所需的同步。这时 Mongo 可能还没有投影完，客户端也可能还没有收到。

请求超时的时候，第一次购买可能已经成功。需要读到新值或者遇到超时时怎么处理，见[限制](#限制)。

## 建立自己的游戏工程

安装命令行工具 `roost`，建一个工程，然后让它告诉你下一步：

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-account/planet -template game
cd planet
roost project next
```

`roost project next` 按工程的真实进度，每次只给一个动作和原因。

建议先完成一条最小链路：连接认证，一个只读请求，一个受事务保护的修改，客户端看到状态。

生成工程之后，要改行为就改手写的业务定义，再重新生成。把生成器的版本号固定并记录下来，让同一个项目的所有开发机用同一个版本。

相关文档：

| 想做的事 | 看哪里 |
| --- | --- |
| 理解生成器的设计 | [Codegen 的设计与使用](framework/guide/12-codegen.md) |
| 照着命令建工程、写第一条业务 | [codegen 入口](../codegen/README.md)的“快速上手”一节 |
| 完全第一次用，一步一步走 | [小白逐步操作手册](../codegen/docs/BEGINNER_WORKBOOK.zh-CN.md) |
| 查 `roost project` 的参数、`roost.yaml` 和部署模板 | [项目生成器手册](../codegen/docs/PROJECT_GENERATOR.zh-CN.md) |
| 看一个完整的工程模板 | [game-demo](../demo/README.md) |

## 加一只巡逻怪

在普通地图上做一只巡逻怪，装 monster 模块就够了：

```sh
roost module add monster
```

它会一并装上移动（actor）和场景（scene）。实体 `Monster` 表示这只怪是谁，组件 `MonsterActor` 决定它下一步做什么，Nest 保证这次决定要么成功要么回滚。改巡逻或感知规则时，不用新建 AI Controller。

给玩家写普通的移动 handler 时，在持有实体锁的情况下调用 `target.Actor().Walk(path, speed)`。它拒绝移动时返回的错误原样返回即可，不用自己翻译。

`actor.Body` 是玩家和怪物共用的移动实现，它不是一个新的实体。

详见 [monster](../modules/monster/README.md) 和 [actor](../modules/actor/README.md)。

## 试一个分区大世界

只有地图真的要分区时，才需要读这一节。想单独试一下，用 cellworld 配方建一个新工程：

```sh
roost project new explorer -module example.com/explorer -template game -recipe cellworld
```

它在纯 game 工程里接好 `CellPlayer` 的身份、心跳和恢复，不需要从 demo 里搬代码。详见[最小两格配方](../modules/cellspace/README.md)。

分区之后要记住谁有写权。玩家跨 Cell 时，持久的 Player 留在 Base，不会搬到另一个进程。Base 转发意图，当前格的分区化身写实时位置，邻格的 Ghost 只读。从进图到故障重连各阶段谁说了算，见 [cellworld](../modules/cellworld/README.md) 里的责任表。

## 下一步读什么

| 你的问题 | 接着读 |
| --- | --- |
| 玩家消息如何排队、怎样改 DAO | [Nest](framework/guide/02-nest-entity.md) |
| 重启后数据怎么恢复、成功回复代表什么 | [DataEngine](framework/guide/03-dataengine.md) |
| 怎样同步背包、位置或对局输入 | [Sync 与 Lockstep](framework/guide/04-sync.md) |
| 多个服务器要读写同一个共享实体 | [Remote 与 Mirror](framework/guide/05-remote-mirror.md) |
| 一个业务要跨多个服务分步骤完成 | [Saga](framework/guide/06-saga.md) |
| 接账号、邮件、聊天、排行 | [Service](framework/guide/09-services.md) |
| 把数据库、总线等能力装进进程 | [Wiring](framework/guide/13-wiring.md) |
| 写技能效果或接战斗世界 | [游戏 Skill](framework/guide/08-skill.md) |
| 进程怎样启动和停机 | [App 与生命周期](framework/guide/01-app-lifecycle.md) |
| 改进程配置或数据表 | [配置与数据表](framework/guide/07-config.md) |
| 看指标、日志和健康检查 | [观测、安全与运维](framework/guide/11-observability.md) |
| 查框架有没有某项能力、怎么接入 | [能力清单](framework/CAPABILITIES.md) |
| 挑现成的业务模块 | [模块目录](../modules/README.md) |
| 查版本变化 | [CHANGELOG](../CHANGELOG.md) |
| 浏览全部框架文档 | [框架模块目录](framework/README.md) · [文档首页](README.md) |

CHANGELOG 最上面的已归档段是最新发布版本，`[Unreleased]` 是 main 上还没发版的变化。

框架手册的每个模块分两篇。设计篇讲职责、用法和限制，实现篇列出契约、源码位置和回归测试入口。读的时候先看契约和流程说明，带着一个具体问题再去翻源码。例如想知道持久字段的写入为什么被拒绝，就查 DataEngine 和 Nest 对应的实现入口，不用从测试文件的第一行读起。

## 名词表

| 名词 | 含义 | 要注意 |
| --- | --- | --- |
| Entity（实体） | 一个需要被管理的游戏对象，例如玩家或公会 | 不是所有游戏数据都要做成实体 |
| Component（组件） | 组织实体某一部分行为，例如背包操作 | 需要事务回滚的数据放在 DAO 里，不要在组件字段里另存一份 |
| DAO（数据对象） | 需要保存的数据，生成代码帮你记录修改 | 持久字段只通过生成的 setter 修改 |
| handler（处理函数） | 处理一条消息的业务函数 | 在业务池（short / long）的 handler 里不要等待数据库或另一个同步请求 |
| 事务 | 把一次业务修改作为一个整体处理 | 不会自动包含 HTTP 请求或外部系统的副作用 |
| 回滚 | 失败时撤销本次事务负责的修改 | 只恢复选定策略和回滚范围内的状态 |
| WAL（预写日志） | 先记录修改，之后再写入数据库，便于恢复 | 日志确认时，数据库和客户端可能还没有更新 |
| fsync | 请求操作系统把相关文件数据同步到存储设备 | 具体的耐久性还取决于设备和部署环境 |
| 投影 | 把已记录的修改应用到 Mongo 等正式存储 | 和图形学里的相机投影无关 |
| 幂等 | 同一业务请求重复到达时，不重复产生效果 | 一般依赖稳定的请求 ID 和业务设计，只靠传输层做不到 |
| 结果未知 | 请求可能已经生效，但当前没有拿到确定答复 | 不能直接再扣一次金币 |
| fence | 拦住后续不安全的写入，等待恢复或处理 | 和普通的业务“条件不满足”错误是两回事 |
| Mod | 把一个能力接入进程的装配模块 | 例如建立数据库连接、注册接口、负责关闭 |
| Registry | 当前 App 中可用能力的登记表 | 属于当前 App，不是跨进程的全局变量 |
| profile | 某类接收者允许看到的数据视图 | 发给客户端的是这个视图，不是整个服务端对象 |
| Host | 技能运行器访问游戏世界的接口，例如查目标、扣资源 | 示例里的 Host 不能当作你的生产世界实现 |
| outbox | 与业务结果一起持久记录的待发送消息 | 写进 outbox 只说明消息已记录，接收者不一定处理了 |
| TTL | 一份记录或缓存允许保留的时间 | 刷新、续期和清理的时机要看具体模块 |
| TPS | 每秒完成的事务数 | 和每秒普通消息数是两种指标 |
| P99 | 一组样本中约 99% 的延迟不超过的值 | 不是最大延迟，剩下的 1% 可能更慢 |
| HA / 长稳 | 故障切换能力 / 长时间持续运行验证 | 单机测试代替不了跨机器的故障验收 |
| epoch / 基线 | 一轮状态同步的身份 / 增量应用的起点 | 断线或缺包后，不能在错误的基线上继续叠加 |

实现文档里的类型名主要用来找源码，不用一开始全部记住。

## 限制

- `strict` 的成功回复只说明 WAL 已同步，Mongo 可能还没有投影完。后续操作必须读到数据库里的新值时，用明确的投影等待能力，不要用固定的 `sleep` 去猜。
- 请求超时的时候，第一次可能已经成功。保留原来的请求 ID，按对应服务的查询或幂等协议确认，不要换一个 ID 再买一次。处理办法见 [Nest](framework/guide/02-nest-entity.md) 里的“回复错误判别”一节。
- 业务池（short / long）的 handler 运行时持有实体锁。在这里等待数据库或另一个同步请求会占住 worker，需要查询时用 Await，查询会交给 I/O 池执行，见 [三池与 Await](framework/NEST-AWAIT.md)。
- 上面两个示例不需要数据库，完整的游戏服需要。运行 game-demo 里的服务之前，按模板配置外部资源。
- 在仓库根目录执行 `go run ./gameplay/skill/examples/fireball` 会报 `main module ... does not contain package`。先进入 `gameplay/skill/examples` 再运行。
- 带 `Code generated` 标记的文件通常不是修改业务的入口。改手写的业务定义，再重新生成。
- 分区大世界里，Base 转发出去的移动意图要由当前格执行。不要把一条跨进程意图当作已经执行成功的本地移动。
- 实现篇的源码表告诉你代码在哪，测试表告诉你有哪些回归入口。表里不记录这些测试在哪个平台跑过，要确认某项行为，运行对应的测试。
