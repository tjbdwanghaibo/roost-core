# 00 总览与端到端设计

本篇是 Roost 内核源码导读的总入口，面向准备修改核心代码、排查并发或持久化问题的工程师。接入与用法说明见 [架构与运行时总览](../core/overview.md)；全仓包路径索引见 [全包源码索引](../reference/packages.md)。

## 1. 核心三支柱与依赖边界

Roost 运行时由三大支柱组成：**Nest 调度**（执行顺序与实体锁）、**DataEngine**（WAL 与落库投影）、**Sync**（客户端状态与帧同步）。根包 [dependency_boundary_test.go](../../dependency_boundary_test.go) 在 CI 中强制校验包级依赖方向，防止循环依赖和越层耦合。

```mermaid
flowchart LR
  subgraph Nest["nest 调度支柱"]
    N1[framework/nest]
    N2[framework/entity]
    N3["gameplay/actionflow, heartbeat, timedomain\ninfra/base/lock"]
  end

  subgraph DE["dataengine 支柱"]
    D1[framework/dataengine 契约根包]
    D2[framework/dataengine/engine]
    D3[framework/nestwal]
    D4[framework/cache]
    D5[infra/storage/versionstore]
  end

  subgraph Sync["sync 支柱"]
    S1[framework/sync/entitysync]
    S2[framework/sync/syncbus]
    S3["framework/sync/lockstep, frame, nettransport, syncstream\ninfra/network/gateway"]
  end

  N1 -- "CommitRecord / 提交钩子契约" --> D1
  N2 -- "缓存读写" --> D4
  D1 -- "实体键" --> N2
  D2 -- "实现提交钩子 / 按键写回" --> N1
  D2 --> N2
  D3 -- "实现 pipelined 提交" --> N1
  D3 --> N2
  D4 -- "缓存失效广播" --> S2
  S1 -- "读取同步状态" --> N2
```

### 三支柱归属与跨块允许边（非测试代码）

`TestCorePillarDependencyDirection` 校验以下三支柱归属（写法同 `go list`）：

| 支柱 | 归属包 |
| --- | --- |
| **nest 调度** | `framework/nest/...`、`framework/entity/...`、`gameplay/actionflow/...`、`gameplay/heartbeat/...`、`gameplay/timedomain/...`、`infra/base/lock/...` |
| **dataengine** | `framework/dataengine/...`、`framework/nestwal/...`、`infra/storage/versionstore/...`、`framework/cache/...` |
| **sync** | `framework/sync/...`、`infra/network/gateway/...` |

块内可自由引用；**块与块之间只允许下表 9 条边**（与 `allowedCrossPillarImports` 逐行对应）：

| 方向 | 引用方 | 被引用方 | 原因 |
| --- | --- | --- | --- |
| nest → dataengine | `framework/nest` | `framework/dataengine` | 提交点依赖数据引擎契约（`CommitRecord` / `Durability` / 钩子接口），不碰实现包 |
| nest → dataengine | `framework/entity` | `framework/cache` | 实体状态层读写缓存 |
| dataengine → nest | `framework/dataengine` | `framework/entity` | 契约根包记录类型引用实体键 |
| dataengine → nest | `framework/dataengine/engine` | `framework/entity` | 引擎按实体键加载与写回 |
| dataengine → nest | `framework/dataengine/engine` | `framework/nest` | 引擎实现 Nest 提交钩子 |
| dataengine → nest | `framework/nestwal` | `framework/entity` | WAL 记录引用实体键 |
| dataengine → nest | `framework/nestwal` | `framework/nest` | WAL 实现 Nest pipelined 提交 |
| dataengine → sync | `framework/cache` | `framework/sync/syncbus/...` | 缓存失效经 SyncBus 广播 |
| sync → nest | `framework/sync/entitysync/...` | `framework/entity` | 实体同步读取 `SubjectSyncState`；不碰调度、锁与 actionflow |

**严格禁止的方向**：`sync → dataengine`、`nest → sync`、`nest → dataengine/engine | nestwal | versionstore`、`gateway → entity`。新增跨块边必须同时更新 `allowedCrossPillarImports` 与本节表格；若某条边不再被任何非测试文件使用，测试也会报错提示清理。

### 仓库级分层与驱动隔离

除三支柱外，`dependency_boundary_test.go` 还守卫三条仓库级边界：

1. **顶层分层**（`TestCoreDependencyBoundary`）：`infra/` 运行实现不得反向依赖 `framework/`、`gameplay/`、`service/`、`wiring/`；`framework/` 不得反向依赖 `gameplay/`、`service/`、`wiring/`；`core` 不得 import `wiring/`、`codegen/`、`demo/`、`modules/`、`scripts/`；`codegen/` 独立于运行时，仅允许引用 `demo/`、`modules/` 及三个叶子包（`framework/configdata/rules`、`internal/configschema`、`internal/configfile`，由 `TestSharedConfigRulesStayALeaf` 守卫）。
2. **驱动隔离**（`TestCoreContractsDoNotLinkDrivers`）：非测试契约代码不得直接 import `infra/storage/{mongo,redis}/driver` 或 `infra/network/{nats,etcd}/driver`，驱动仅在 `wiring/` 装配层链接。
3. **技能边界**（`TestCombatAndSkillDependencyBoundary`）：`gameplay/skill/combat` 仅用标准库；`gameplay/skill` 不直接依赖空间与心跳实现，统一经 `Host` / `Driver` 接口解耦。

## 2. 三条端到端主链路

```mermaid
flowchart LR
  Conn[认证连接 / 协议路由] --> Sender[生成 Sender]
  Sender --> Nest[Nest 准入 → EntityGuard → Handler]
  Nest --> DAO[DAO 事务变更]
  DAO --> WAL[WAL 接纳与持久确认]
  WAL --> Proj[Projector 并行投影 → Mongo]
  Nest --> Freeze[Guard 内冻结同步视图]
  Freeze -. 持久确认后交付 .-> Sync[EntitySync 下发客户端]
  Proj --> Outbox[持久 Outbox]
  Outbox --> Remote[Remote / Mirror / Effect 消费]
```

箭头表示因果与确认依赖，节点间为流水线异步推进而非全链路阻塞：

| 链路 | 关键路径 | 完成判定 |
| --- | --- | --- |
| **写入与落库** | 认证连接 → Sender → Nest 准入/锁/Handler → DAO 变更 → WAL → Projector → Mongo | `strict` 成功仅代表 WAL 已持久确认，Mongo 投影异步推进；需强落库时显式调用 `Flush` 或等待投影屏障 |
| **客户端同步** | Nest Guard 内冻结视图 → 等待对应持久水位确认 → `EntitySync` 编码下发 | 锁内只冻结不发送；外发必须在提交确认之后，防止客户端看到回滚态 |
| **跨进程效果** | Projector 事务内暂存 Outbox → OutboxWorker 认领发布 → Remote / Saga / 业务消费 | Outbox 暂存与业务写在同一 Mongo 事务内原子提交，投递按 ID 幂等去重 |

## 3. 修改核心代码的通用检查清单

1. **四元边界**：动并发或状态机前，沿正式入口确认状态拥有者、锁与事务作用域、准入点、释放点。
2. **五态结果**：对「明确拒绝 / 已接纳 / 结果未知 / 持久确认 / 投影完成」五种结局，分别明确返回错误码、是否触发 fence 与收尾责任；错误、持久确认、业务回执和客户端可见性必须独立建模。
3. **契约同步**：改动公开类型、配置 schema 或线格式时，在同一次提交里同步更新生成器（`codegen/`）、调用方与 `docs/core/`，不留双套契约。
4. **确定性测试**：并发修复必须先用可控 barrier 或时钟复现失败，禁用 `time.Sleep` 碰运气；停机测试验证在途回调与依赖释放；持久测试覆盖恢复与重复输入。性能结论以 [性能报告](../performance/README.md) 为准，无新测量不改容量承诺。

## 4. 子系统导读索引

| 编号 | 导读 | 覆盖核心包 |
| --- | --- | --- |
| 01 | [App 与生命周期](01-app-lifecycle.md) | `framework/app`、`framework/manager`、`infra/base/lifecycle`、`internal/stopcontract` |
| 02 | [Nest 调度与实体](02-nest-entity.md) | `framework/nest`、`framework/entity`、`gameplay/actionflow`、`infra/base/{fctx,lock,worker,goroutine}` |
| 03 | [DataEngine 持久化](03-dataengine.md) | `framework/dataengine`、`dataengine/engine`、`nestwal`、`cache`、`infra/storage/{mongo,redis,versionstore}` |
| 04 | [Sync、Lockstep 与客户端](04-sync.md) | `framework/sync/*`、`infra/network/{gateway,dualconn,wsconn}`、`client/wire` |
| 05 | [Remote Entity 与 Mirror](05-remote-mirror.md) | `framework/remoteentity`、`infra/network/{ownerroute,bus}` |
| 06 | [Saga 长事务](06-saga.md) | `framework/saga`、`wiring/saga` |
| 07 | [配置、数据表与热更](07-config.md) | `framework/configdata`、`hotcode`、`infra/base/featureflag`、`internal/{configschema,configfile}` |
| 08–14 | [技能](08-skill.md) / [服务](09-services.md) / [时间](10-time.md) / [观测](11-observability.md) / [Codegen](12-codegen.md) / [Wiring](13-wiring.md) / [公共设施](14-foundation.md) | 领域玩法、运维观测、工具链与基础设施 |

## 5. 验证与回归测试入口

改动跨包 import、层级边界或文档链接后，必跑根包守卫：

```bash
# 依赖方向、三支柱边界、驱动隔离与叶子包守卫
GOWORK=off go test -count=1 -run 'TestCoreDependencyBoundary|TestCorePillarDependencyDirection|TestCoreContractsDoNotLinkDrivers|TestSharedConfigRulesStayALeaf' .

# 全仓 Markdown 相对链接可达性检查
GOWORK=off go test -count=1 -run TestTrackedMarkdownRelativeLinksResolve .

# 涉及并发改动时对目标包加跑竞态检测
GOWORK=off go test -race -count=1 ./framework/...
```

> 依赖真实 Mongo、NATS、Redis 的集成测试需要 `-tags integration` 与对应环境脚本；未启用环境时的 `SKIP` 不代表通过。
