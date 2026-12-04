# 快速入门

这篇指南面向准备上手 Roost 的 Go 后端工程师。我们先不搭任何数据库，在本地直接跑通两个独立示例；再以“玩家购买道具”为线索，讲清 **Entity / Nest / DataEngine / Sync** 四个核心部件如何协作；最后演示如何用 `roost` CLI 初始化一个完整的游戏工程。

环境要求：**Git** 与 **Go 1.27+**（支持 macOS 和 Linux），运行 `go version` 确认版本。高频概念可随时查阅[术语表](glossary.md)。

## 1. 零数据库跑通两个示例

### 配置表热更与校验示例

`examples/configgen` 演示配置表的类型化读取、跨表引用校验以及失败自动保旧的热更流程，不依赖 MongoDB、Redis 或 NATS。示例会将数据复制到系统临时目录运行，不会改动仓库源码。

```sh
git clone https://github.com/tjbdwanghaibo/roost-core.git
cd roost-core
git checkout "$(git describe --tags --abbrev=0)"   # 切到最新发布版；如跟 main 分支可跳过
cd examples/configgen
GOWORK=off go run .
```

正常会看到类似输出：

```text
monster#1=wolf ...
dangling ref rejected: ...
current snapshot still version=1
reloaded: monster#1=dire wolf version=3 ...
```

流程先读取版本 1 的 `wolf`，接着故意写入一条悬空引用；框架拒绝了非法版本并维持旧快照生效，随后加载合法配置热更到版本 3 的 `dire wolf`。中间打印的 `config reload failed` 告警属于错误保护演示的预期输出。源码见 [examples/configgen/main.go](../../examples/configgen/main.go)。

### 技能编译与执行示例

技能运行器同样有零依赖示例，位于独立 Go module `gameplay/skill/examples` 中，需先进入该目录再运行：

```sh
cd ../../gameplay/skill/examples   # 从仓库根目录出发则直接 cd gameplay/skill/examples
GOWORK=off go run ./fireball
```

输出以 `cast status: finished`、`target hp: 75`、`caster mana: 25` 开头，紧接着是冷却与逐 tick 的技能事件流。源码见 [gameplay/skill/examples/fireball/main.go](../../gameplay/skill/examples/fireball/main.go)。

> 注意：不要在仓库根目录直接执行 `go run ./gameplay/skill/examples/fireball`，Go 会因该目录属于独立模块而报错；先 `cd` 进 `gameplay/skill/examples` 即可。

## 2. 心智模型：一次“购买道具”如何走完

假设玩家账户里有 100 金币，请求购买一件售价 20 金币的道具。在传统手写服务端里，你往往要同时操心并发锁、扣款落库异常回滚、客户端增量刷新三件事。Roost 把这三类基础设施统一收口到四个核心部件：

| 部件 | 职责 | 在“购买道具”里的角色 |
| --- | --- | --- |
| **Entity（含 Component 与 DAO）** | 承载有身份和生命周期的游戏对象 | `Player` 实体聚合金币与背包的 DAO 数据以及业务组件 |
| **Nest** | 并发调度与实体锁域管理 | 在进入购买 handler 前自动锁住该 `Player`，保证与聊天、邮件领奖等请求严格串行 |
| **DataEngine** | 事务提交、本地 WAL 与 MongoDB 异步落库 | 收集 DAO setter 的脏字段，按持久策略写 WAL 并由后台 Projector 投影到数据库 |
| **Sync** | 增量状态裁剪与网络推送 | 事务确认后，将允许客户端看到的金币与背包补丁打包成 Protobuf 发给对应会话 |

一条购买请求的完整执行路径如下：

1. **接入与鉴权**：Gate 或嵌入 TCP 接入层解帧，从已认证连接中读取玩家身份（永远以服务端会话身份为准，不信任客户端请求体里的 PlayerID）。
2. **派发与冷加载**：Controller 调用生成的 Nest Sender。若该 `Player` 不在内存中，Nest 先在 I/O 池完成冷加载，再切回业务池（`short` / `long`）持有实体锁执行 handler。
3. **业务校验与修改**：购买 handler 在锁内检查金币余额、背包上限与商品限购，然后通过生成的 DAO setter 扣减金币并增加道具。业务规则完全由你掌控，框架不替你做玩法判断。
4. **提交、回滚与 WAL**：handler 返回业务错误时，框架按声明的回滚策略自动撤销内存修改；正常返回时，框架将本次脏路径打包提交至 DataEngine。
5. **应答与状态同步**：达到所选持久级别的确认边界并释放实体锁后，框架向调用方回包，同时唤醒 EntitySync 向客户端推送增量状态。

### 写业务必须记住的三个边界

- **别在业务池做阻塞 I/O**：`short` / `long` 池里的 handler 持有实体锁，切忌在锁内同步查询数据库、调外部 HTTP 或发起另一个同步 Nest 请求；需要外部查询时使用 `nest.Await`，框架会先释放实体锁，将查询放到 `io` 池执行后再续行。见 [Nest 三池与 Await](../core/nest-await.md)。
- **setter 只记脏，不立刻落库**：调用 `dao.SetGold(80)` 并不会立刻发包或写 Mongo，也不会触发网络同步；所有副作用统一在 handler 提交成功后生效。需要随事务回滚的状态必须放在 DAO 中，不要在 Component 普通字段里另留副本。
- **区分 WAL 确认、数据库可见与超时**：
  - 即便采用强持久策略（`strict` / `pipelined`），回复成功也只意味着本地 WAL 已 fsync，此时后台 Projector 可能尚未把更新写进 MongoDB，客户端也可能还没收到 Sync 包。如果后续流程必须从数据库直接读到最新值，应显式等待投影完成，而非用 `time.Sleep` 猜测。
  - 请求超时或收到“结果未知”错误时，扣款可能已经提交成功，**严禁换新请求 ID 直接重买**；应保留原幂等键按错误表核对，见 [判断回复错误：是否已提交、能否重试](../core/nest-entity.md#6-判断回复错误是否已提交能否重试)。

## 3. 创建你的第一个游戏工程

安装 `roost` 命令行工具并初始化工程：

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-account/planet -template game
cd planet
roost project next
```

`roost project next` 会检查工程当前进度，每次给出最直接的下一步命令。启动本机依赖并编译运行全部服务只需：

```sh
make dev-up      # 通过 compose 拉起本机依赖（Mongo / Redis / NATS / etcd）
make dev-run     # 依次编译并启动托管服务与业务服务，等待 /readyz 就绪
```

日常开发流程建议遵循“**改手写定义 → 重新生成 → 跑验收**”：

- 带 `Code generated` 头的文件由生成器产出，不要手工修改；需要调整字段或协议时修改手写的业务定义并运行 `roost generate`。
- 团队协作时建议固定并记录 `roost` 生成器版本，避免成员间产物不一致。
- 常见通用系统（登录、钱包、背包、商店、邮件、聊天、房间、排行榜等）优先直接安装内置业务模块，再按需修改落入工程的业务规则代码：

```sh
roost module list          # 浏览全部 55 个可安装业务模块
roost module plan wallet   # 预览依赖、新增 DAO 字段与写入文件
roost module add wallet    # 安装模块并自动运行代码生成
roost module verify        # 运行模块场景测试与生成校验
```

## 4. 两个快速扩展场景

### 在普通地图加一只巡逻怪

不需要从零编写移动和场景代码，直接安装 `monster` 模块即可自动带入 `actor` 与 `scene` 依赖：

```sh
roost module add monster
```

`Monster` 实体由 `MonsterActor` 组件在 Nest 事务内直接决策巡逻或追击，失败自动回滚。为玩家编写普通移动 handler 时，在持锁状态下调用 `target.Actor().Walk(path, speed)` 并将拒绝错误原样返回即可。玩家和怪物共用 `actor.Body` 移动实现，详见 [monster 模块](../../modules/monster/README.md) 与 [actor 模块](../../modules/actor/README.md)。

### 体验分区无缝大世界（CellWorld）

当单进程地图承载不下在线规模、需要按空间分格时，可以直接用内置配方起一个包含 1 个 Base 与 2 个 Cell 的最小可运行工程：

```sh
roost project new explorer -module example.com/explorer -template game -recipe cellworld
```

在分区架构下，持久化的 `Player` 实体始终留在 Base 进程，Base 只转发移动与操作意图；玩家当前所在格的 `CellPlayer` 化身持有实时位置写权，邻格的 Ghost 副本只读。各阶段归属与故障恢复说明见 [cellspace 模块](../../modules/cellspace/README.md) 与 [cellworld 模块](../../modules/cellworld/README.md)。

## 5. 下一步阅读

| 目标 | 推荐文档 |
| --- | --- |
| 理解整体分层、进程拓扑与请求全链路 | [架构全景](architecture.md) |
| 速查核心概念与关键机制 | [术语表](glossary.md) |
| 一步步手写第一条业务与协议 | [codegen 入口](../../codegen/README.md) · [小白操作手册](../../codegen/docs/BEGINNER_WORKBOOK.zh-CN.md) |
| 浏览包含登录、战斗、联盟、压测的完整工程 | [game-demo 模板](../../demo/README.md) · [功能拆解](../../demo/WALKTHROUGH.md) |
| 深入学习 Nest、DataEngine、Sync、Remote、Saga | [核心机制导览](../core/README.md) |
| 按目标游戏类型参考服务端建模 | [玩法实战指南](../genres/README.md) |
