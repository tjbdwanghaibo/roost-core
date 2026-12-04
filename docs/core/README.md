# 核心机制

本分区涵盖 Roost 运行时内核的全部设计与使用文档：进程生命周期、Nest 并发调度与实体锁域、DataEngine 持久化与 WAL、EntitySync 状态同步与帧同步、跨进程共享实体与长事务，以及配置、时间与公共基础设施。

## 推荐阅读路径

```mermaid
flowchart LR
    A["1. 全局直觉<br/>overview / runtime-model"] --> B["2. 调度与实体<br/>nest-entity / nest-await"]
    B --> C["3. 持久化与事务<br/>dataengine / nest-transaction-wal"]
    C --> D["4. 状态与帧同步<br/>sync / entity-sync"]
    D --> E["5. 跨服协作<br/>remote-mirror / saga"]
```

- **首次接入业务**：按 `overview` → `runtime-model` → `nest-entity` → `dataengine` → `sync` 顺序通读。
- **遇到复杂实体关系**：根据是否需要主从与生命周期绑定，选择 `dao-entity-relations`、`entity-companions` 或 `entity-peer-groups`。
- **热点性能优化或故障排查**：重点查阅 `nest-pipelined-commit`、`nest-await` 与 `nest-entity` 的回复错误判别表。

## 文档目录

### 执行模型与进程生命周期
| 文档 | 核心内容 |
| --- | --- |
| [框架总览](overview.md) | 核心模块职责划分、请求确认点语义与分层总览 |
| [业务执行模型](runtime-model.md) | 玩家请求从接入层到 Nest、Entity、Component 的执行约束与依赖边界 |
| [App 与生命周期](app-lifecycle.md) | 进程启停顺序、配置校验、etcd 单实例锁与优雅停机排空 |

### Nest 调度、锁域与实体关系
| 文档 | 核心内容 |
| --- | --- |
| [Nest 调度与实体](nest-entity.md) | 目标实体排序加锁、预加载与常驻策略、实体事件以及回复错误重试判别表 |
| [Nest 三池与异步续行](nest-await.md) | `short` / `long` / `io` 三池职责配置与 `nest.Await` 锁外慢查询续行 |
| [DAO 声明的伴生、managed 与 Mirror](dao-entity-relations.md) | 在父 DAO 上用 tag 声明伴生子实体与远端托管关系，由生成器接管生命周期 |
| [Entity 伴生](entity-companions.md) | 手工 `companionOf` 主从同锁域直取机制，以及运行期绑定与解绑语义 |
| [对等实体组](entity-peer-groups.md) | 无主从关系的本地多实体共享锁组，支持同事务互相修改与成员动态进出 |

### 持久化与事务一致性
| 文档 | 核心内容 |
| --- | --- |
| [DataEngine 持久化](dataengine.md) | 本地 WAL 写入、后台异步落库（Projector）、崩溃恢复与幂等投影 |
| [Nest 事务、WAL 与 Outbox](nest-transaction-wal.md) | 内存回滚策略、持久级别选型、Transactional Outbox 与 WAL 故障排查 |
| [Nest Pipelined 提交](nest-pipelined-commit.md) | `DurabilityPipelined` 锁外组提交原理，在热点实体高并发与强持久间取得平衡 |
| [递归增量持久化](dataengine-incremental.md) | DAO setter 脏路径追踪与 MongoDB 递归 `$set` / `$unset` 局部更新边界 |

### 状态同步、空间视野与帧同步
| 文档 | 核心内容 |
| --- | --- |
| [Sync、Lockstep 与客户端](sync.md) | 状态同步与帧同步的选型边界、视野模型与客户端接入总览 |
| [Entity Sync 生产契约](entity-sync.md) | 周期同步与 `ModeOnChange` 交付语义、容量背压与断线重连基线规则 |
| [DAO 同步使用 Protobuf](dao-sync-protobuf.md) | DAO 状态强类型 Protobuf 字段补丁编解码及发版兼容校验（`verify-dao-sync`） |
| [Interest 空间索引与 AOI](interest-block-aoi.md) | 空间索引选型、Block AOI 跨区可见性、手写空间组件与发布屏障 |

### 跨进程协作与基础工具
| 文档 | 核心内容 |
| --- | --- |
| [Remote Entity 与 Mirror](remote-mirror.md) | 跨服共享实体的权威写入模型与本地只读镜像（Mirror）使用指南 |
| [Remote Entity 生产协议](remote-entity.md) | 独占/共享准入、版本校验、Mongo 原子写入与 Outbox 发布的底层协议 |
| [Saga 长事务](saga.md) | 跨服务多步流程编排、持久化状态机与倒序补偿设计指南 |
| [Roost Saga 参考契约](saga-reference.md) | Saga 协调器、原生/Mongo 步骤契约、幂等收件箱与错误边界参考 |
| [配置与数据表](config.md) | YAML 进程配置与策划数据表快照热更、校验及回滚机制 |
| [时间与定时器](time-and-timers.md) | 业务时钟与系统时钟分离、实体持久定时器、心跳与场景变速域 |
| [其他包与公共基础设施](foundation.md) | 容器、索引、`safemap`、etcd/NATS 驱动与数据迁移注册表速查 |
