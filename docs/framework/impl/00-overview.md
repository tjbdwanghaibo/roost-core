# 总览与端到端设计：实现与维护

这一页是实现篇的入口，给准备修改 Roost 核心代码的人看。它讲 Nest 调度、DataEngine、Sync 三大块之间允许的依赖，一次请求从连接到落库、再到客户端的路径，以及改并发、失败、恢复相关代码时要检查什么。

只想用框架、还没接入过的话，先读[设计与使用](../guide/00-overview.md)。各模块的源码定位在对应分区的实现篇里，见第 4 节。

## 1. 三大块的依赖边界

Roost 是游戏服务器的基础设施：你写玩法规则，它负责安排执行、保存数据、把变化告诉客户端。这三件事分别由 Nest 调度、DataEngine、Sync 三块承担。

每块包含的包如下。模式写法和 `go list` 一样：`x` 只指包 x，`x/...` 指 x 及其子包。

| 块 | 包 |
| --- | --- |
| nest 调度 | `framework/nest/...`、`framework/entity/...`、`gameplay/actionflow/...`、`gameplay/heartbeat/...`、`gameplay/timedomain/...`、`infra/base/lock/...` |
| dataengine | `framework/dataengine/...`、`framework/nestwal/...`、`infra/storage/versionstore/...`、`framework/cache/...` |
| sync | `framework/sync/...`、`infra/network/gateway/...` |

块内的包可以随意互相引用。块与块之间只允许下表这些 import（非测试代码）：

| 引用方 | 被引用方 | 理由 |
| --- | --- | --- |
| `framework/nest` | `framework/dataengine` | 提交点交给数据引擎契约（CommitRecord / Durability / 提交钩子接口） |
| `framework/entity` | `framework/cache` | 实体状态层读写缓存 |
| `framework/dataengine` | `framework/entity` | 契约根包的记录类型引用实体键 |
| `framework/dataengine/engine` | `framework/entity` | 引擎按实体键写回 |
| `framework/dataengine/engine` | `framework/nest` | 引擎实现 nest 的提交钩子 |
| `framework/nestwal` | `framework/entity` | WAL 记录引用实体键 |
| `framework/nestwal` | `framework/nest` | WAL 实现 nest 的 pipelined 提交 |
| `framework/cache` | `framework/sync/syncbus/...` | 缓存失效经 syncbus 广播 |
| `framework/sync/entitysync/...` | `framework/entity` | 实体同步读实体的同步数据 |

按方向归纳：

- nest → dataengine：nest 只认契约根包 `framework/dataengine`，entity 用 cache。不碰 engine、nestwal、versionstore 这些实现。
- dataengine → nest：engine 和 nestwal 实现 nest 的提交钩子，契约根包引用 entity 的键。
- dataengine → sync：只有 cache 经 `framework/sync/syncbus` 广播失效。
- sync → nest：只有 entitysync 读 entity 的同步数据。sync 不碰调度（nest、lock、actionflow）。
- sync → dataengine、nest → sync：没有。

根包的 `TestCorePillarDependencyDirection` 检查这条规则。新增一条跨块 import 时它会失败。确实需要的话，在根包 `dependency_boundary_test.go` 的 `allowedCrossPillarImports` 里加一行并写明理由，同时更新本节的表。表里某行不再被任何文件用到时，它也会失败，提醒你删掉这一行。

其他跨层约束由同一文件里的 `TestCoreDependencyBoundary` 检查。

## 2. 必须保持的契约

1. 三大块共用同一条正式事务链路。不要绕开它直接写持久字段。
2. 错误、持久确认、业务回执和客户端可见性是四件事，分别建模。
3. 跨层约束交给根包的依赖守卫检查，见第 1 节。

## 2A. 三条端到端路径

~~~mermaid
flowchart LR
  TCP[认证连接与协议路由] --> Sender[生成 Sender]
  Sender --> Nest[Nest 准入/实体锁/handler]
  Nest --> DAO[DAO 事务变化]
  DAO --> WAL[WAL 接纳与持久确认]
  WAL --> Projector[Projector 与 Mongo]
  Nest --> Freeze[Guard 内冻结视图]
  Freeze --> Sync[确认后 Sync 交付]
  Projector --> Outbox[持久 Outbox]
  Outbox --> Remote[Remote/Mirror 消费]
~~~

图里的箭头表示依赖。节点之间不是逐个阻塞执行的。

| 路径 | 经过 | 什么时候算完成 |
| --- | --- | --- |
| 写入与落库 | 认证连接 → 生成的 Sender → Nest 准入、实体锁、handler → DAO 事务变化 → WAL → Projector → Mongo | 普通 strict 成功只等 WAL 持久确认。Mongo 投影异步进行。 |
| 客户端同步 | Nest → Guard 内冻结视图 → Sync | 视图在锁内冻结，拿到相应的持久确认后才交付。 |
| 跨进程效果 | Projector → 持久 Outbox → Remote / Mirror 消费 | outbox 发布和数据库提交各自确认。 |

## 3. 修改并发、失败与恢复相关代码

动手前，沿正式调用入口把这几件事找清楚：

- 谁拥有这份状态。
- 锁和事务的作用范围。
- 请求在哪里被准入，在哪里释放。

下面五种结果各自要有明确的错误和收尾责任：明确拒绝、已经接纳、结果未知、持久确认、投影完成。

改公开类型、配置或线格式时，生成器、调用方和使用篇要在同一次改动里一起更新。否则同一个 tag 的实现和文档会出现两套契约。

写测试时：

- 修并发问题，用可控的 barrier 或时钟先构造出修复前的失败。不要靠 sleep 碰运气通过。
- 停机测试要检查在途回调是否完成、依赖是否释放。
- 持久测试要检查恢复后的数据，以及重复输入的处理。
- 外部系统的真实故障测试和本地测试分开。

## 4. 定位源码

各模块的文件、类型和职责在对应的实现篇里：

| 模块 | 实现篇 |
| --- | --- |
| App 与生命周期 | [01-app-lifecycle](01-app-lifecycle.md) |
| Nest 调度与实体 | [02-nest-entity](02-nest-entity.md) |
| DataEngine 持久化 | [03-dataengine](03-dataengine.md) |
| Sync、Lockstep 与客户端 | [04-sync](04-sync.md) |
| Remote Entity 与 Mirror | [05-remote-mirror](05-remote-mirror.md) |
| Saga 长事务 | [06-saga](06-saga.md) |
| 配置、数据表与热更 | [07-config](07-config.md) |
| 游戏技能、战斗与空间 | [08-skill](08-skill.md) |
| Service 领域能力 | [09-services](09-services.md) |
| 时间与定时器 | [10-time](10-time.md) |
| 观测、安全与运维 | [11-observability](11-observability.md) |
| Codegen 与工程工具 | [12-codegen](12-codegen.md) |
| Wiring 装配 | [13-wiring](13-wiring.md) |
| 其他包与公共基础设施 | [14-foundation](14-foundation.md) |

## 5. 运行回归测试

按改动范围选择：

| 改动 | 要跑的测试 |
| --- | --- |
| 只动一个包 | 受影响包的测试 |
| 跨包行为变化 | 全仓测试 |
| 涉及并发 | 加跑 `-race` |
| 改生成器 | 重新生成，确认产物没有漂移，并在正式消费工程里验证 |
| 改包之间的 import | 根包的 `TestCoreDependencyBoundary`、`TestCorePillarDependencyDirection` |
| 改文档链接 | 根包的 `TestTrackedMarkdownRelativeLinksResolve` |

根包的依赖守卫可以单独跑：

```bash
go test -count=1 -run 'TestCoreDependencyBoundary|TestCorePillarDependencyDirection' .
```

结果以 `go test` 实际输出的 PASS / FAIL / SKIP 为准。

## 6. 容量与性能

容量和性能结论以[性能报告](../../performance/README.md)为准。没有新的测量，不要改容量承诺。

## 限制

- strict 成功时数据只保证进了 WAL，Mongo 可能还没落库。需要等落库时，用明确的 Flush 或投影等待契约。
- 依赖真实 Mongo、NATS、Redis 等资源的测试，没有配置对应环境变量时会 SKIP。SKIP 不算通过。
- 三大块的依赖检查只看非测试代码。测试文件本来就要跨块装配，比如 nest 的测试用 nestwal，所以不受这条规则约束。
- 三大块的依赖检查只覆盖第 1 节表里列出的包。表外的包不受这条规则约束。
