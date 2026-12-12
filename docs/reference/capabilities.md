# Roost 能力清单

本文汇总本版 `roost-core` 源码提供的服务端、客户端与工具链能力，方便业务工程师和 Agent 快速查型与接入。发行状态及升级边界见 [CHANGELOG](../../CHANGELOG.md)，运行时约束与未实测项见 [已知限制与验证边界](known-limits.md)。性能基准见[性能报告](../performance/README.md)，入门引导见[快速上手](../getting-started/quickstart.md)与[文档索引](../README.md)。

## 阅读说明

- **状态标记**：
  - **核心可用**：位于核心代码库，具备明确契约文档与回归测试，具体环境边界见文末“环境支持与边界”。
  - **可选模块**：通过 `roost module add` 源码安装进工程（见 [modules](../../modules/README.md)），安装后归业务所有，可直接修改。
  - **参考示例**：位于 `game-demo` 模板（[demo](../../demo/README.md)）或玩法生成脚本中的业务样例，不属于框架 API。
  - **仅设计**：已有设计方案，尚未实现。
- **接入写法**：`roost …` 为生成器 CLI（可用 `roost help <主题>` 查看完整说明）；包路径相对仓库根，import 前缀为 `github.com/tjbdwanghaibo/roost-core/`。

## 1. 进程、配置与运维

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| App 与 Mod 生命周期 | 单二进制声明多服务，按依赖顺序启动，三阶段优雅停机 | `roost project new` / `add service` / `add mod`；包 `framework/app` | 依赖按 Mod 名声明；停机共享单一 `shutdown.total_timeout` 预算 | [App 生命周期](../core/app-lifecycle.md)、[Wiring](../services/wiring.md) |
| 内置 Wiring Mod | 提供 17 个装配单元（`lock`、`ops`、`statslog`、`configdata`、`etcd`、`redis`、`mongo`、`nats`、`syncbus`、`remote_entity`、`remote_mirror`、`dataengine`、`manager`、`nest`、`heartbeat`、`saga`、`web`） | `roost add mod <name> -service <svc>`；包 `wiring/<mod>` | 添加 `nest`/`saga` 时自动补齐存储与消息依赖；`remote_mirror` 与 `remote_entity` 互斥 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)、[Wiring](../services/wiring.md) |
| 能力注册表 Registry | 进程内按能力名获取接口，本地实现与远端客户端统一抽象 | `app.Lookup[T](registry, name)`；常量在 `wiring/mods` | 仅从当前 App 实例获取，不跨实例共享全局对象 | [总览](../core/overview.md) |
| 停机先关外部输入 | 在依赖 Mod 停机前先停接外部入口并排空，后续请求返回可重试拒绝 | 实现 `app.IngressCloser` 或调用 `app.AddIngress` | 业务手建的 JetStream 消费者需自行登记 | [App 生命周期](../core/app-lifecycle.md) |
| 单实例锁与 fail-stop | 保证同一“服务类型 + sid”仅一个活跃进程，失锁即主动停机 | 配置段 `singleton`；状态查询 `app.SingletonLiveness` | 带 DataEngine 的服务强制开启；活性仅反映持锁状态 | [App 生命周期](../core/app-lifecycle.md) |
| 声明式进程配置与叠加 | 键、类型与默认值统一声明，支持多文件叠加与生产门禁校验 | `ConfigSchema`、`config.includes`、`roost config check` | 未声明键与非法值启动即拒；`includes` 仅支持一层 | [配置指南](../core/config.md)、[命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| 配置表与原子热更 | 强类型业务表、列规则校验、快照原子发布与一键回滚 | `roost add table` 或 `cfggen`；Mod `configdata`；命令 `configdata.reload`/`rollback`/`status` | 热更仅读 JSON（改 CSV 须先 `roost generate`）；回滚仅保留一级 | [配置指南](../core/config.md)、[cfggen meta](../../codegen/docs/CFGGEN_META.zh-CN.md) |
| 代码热补丁 | 基于 Go plugin 动态加载补丁并支持回退 | 包 `framework/hotcode`；命令 `hotcode.list`/`revert`/`load_plugin` | 仅支持 darwin/linux/freebsd，受工具链与平台版本约束 | [配置实现篇](../internals/07-config.md) |
| 观测与运维端点 | 暴露 `/healthz`、`/readyz`、`/metrics`、`/statsz` 与 `/admin/*` | Mod `ops`、`statslog`；指标直接调用 `infra/observe/metrics` | Label 必须有界；`/readyz` 在 Degraded 时仍返 200 | [观测运维手册](../operations/observability-guide.md)、[指标清单](../operations/observability.md) |
| GM 与运维命令 | 经 ops HTTP 端点鉴权执行管理命令并落审计日志 | `app.ModAdmin`（`infra/observe/admin`）；内置 `entity.kick`/`unload`、`configdata.*`、`remote_entity.empty_claims` | 不含人工审批流；在线改档需由业务编写 GM handler | [观测运维手册](../operations/observability-guide.md) |
| 业务 HTTP 路由 | 类型化 HTTP 路由（JSON/raw、gzip、错误映射），用于回调与后台 | `roost add webroute`、`//roost:web`、Mod `web` | 不内置鉴权；绑定非回环地址需显式设置 `web.allow_public_addr: true` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| 全工程错误码 | 唯一编号分配、编译期查重与 CSV 导出 | `roost add errcode`、`errcode.Define`；范围见 `roost.yaml` 的 `ids.errcode` | 编号一经分配不回收 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| 部署与本地依赖基线 | 生成 Shell/systemd、Docker、K8s 部署基线、CI 工作流及本地中间件编排 | `roost project sync`；`make dev-up` / `deploy-shell` / `deploy-docker` / `deploy-k8s` | 带 WAL 服务需用 StatefulSet 与独占持久卷 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)、[CI/CD](../../codegen/docs/CI_CD_IMPLEMENTATION.zh-CN.md) |

## 2. 状态、实体与事务

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| Entity / Component / DAO | Entity 界定锁与生命周期，Component 承载玩法，DAO 管理可回滚持久状态 | `roost add entity`/`component`/`dao`；`//roost:entity`、`//roost:dao` | 持久字段须经生成的 setter 修改，并声明稳定 `store` 键 | [Nest 与实体](../core/nest-entity.md)、[tag 手册](../../codegen/docs/TAGS.zh-CN.md) |
| DAO 字段存储与同步意图 | 按字段声明持久化、客户端同步及 Map 实现，支持嵌套路径级增量 | tag `dao:"persist,sync"`、`nopersist`、`nosync`、`map=fast/sharded`；内存 DAO 写 `nocoll` | 嵌套字段按路径做 `$set`/`$unset` 与增量同步 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)、[增量持久化](../core/dataengine-incremental.md) |
| Nest 事务与锁调度 | 消息在声明的实体锁下串行执行，支持回滚与四档持久级别 | `roost add handler`、`//roost:nest rollback=… durability=…` | 业务 worker 禁止阻塞 I/O 或发同步 Nest 调用；`Skill`/`actionflow` 不随事务回滚 | [Nest 与实体](../core/nest-entity.md)、[执行模型](../core/runtime-model.md) |
| 四档持久级别 | `memory`/`async`/`strict`/`pipelined` 平衡延迟与落盘保证 | `//roost:nest durability=` | `strict` 等 WAL fsync（不等 Mongo 投影）；`memory` 不可改持久字段 | [Nest 与实体](../core/nest-entity.md)、[Pipelined 提交](../core/nest-pipelined-commit.md) |
| 回复错误判别与提交后回调 | 通过 `errors.Is` 判定失败可否重试；仅在提交成功后触发通知 | 生成 Sender 错误分类表；`if !nest.AfterCommit(fn) { fn() }` | 结果未知时须按业务幂等键核对；`AfterCommit` 内不做 I/O 与 Nest 派发 | [Nest 与实体](../core/nest-entity.md) |
| 多实体事务与锁序 | 单条消息按锁档与 ID 顺序锁定多实体，统一提交或回滚 | handler 声明多实体参数或 `target=`/`targets=`；锁档 `category=` | 仅允许访问已声明目标，避免死锁 | [Nest 与实体](../core/nest-entity.md) |
| 三池调度与 Await 续行 | 区分 `short`/`long`/`io` 三池；支持外部查询返回后在锁内续行 | `businessPool=short/long`；`framework/nest` 的 Await 与 `WithResumeTargets` | `short` 池禁止阻塞；续行新增目标会重新准入 | [三池与 Await](../core/nest-await.md) |
| 实体生命周期与冷加载 | 显式建/读/删边界与按需 io 池冷加载；支持按服务声明写归属 | 生成 `lifecycle_gen.go`（`wiring/entitylifecycle`）；`//roost:entity service=<svc>` | 删档后同 ID 不可重建；冷加载严格拒绝不匹配的 schema | [Nest 与实体](../core/nest-entity.md)、[DataEngine](../core/dataengine.md) |
| 伴生实体 | 将背包、活动等大块数据拆为独立 Entity，随主实体同生共死 | 父 DAO 字段写 `entity:"companion"` 或 `companionOf=<主实体>`；`entity.GetCompanion[T]()` | 沿用主实体 UniqueID；Kind 记于 `db/companion_manifest.json`；不支持 `ownership=shared` | [DAO 伴生关系](../core/dao-entity-relations.md)、[Entity 伴生](../core/entity-companions.md) |
| 单实体运维 | 在线踢下线或安全卸载实体以便从权威库重载 | ops 命令 `entity.kick`、`entity.unload` | 不用于直接改档；运行期禁止手改 Mongo 权威集合 | [DataEngine](../core/dataengine.md) |

## 3. 持久化与数据运维

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| DataEngine 与 WAL 恢复 | 统一持久化管线（DAO → WAL → 并行投影 → Mongo → Outbox）与崩溃重放 | Mod `dataengine`；只读检查工具 `cmd/walinspect`、`cmd/mongocheck` | 依赖 MongoDB 副本集；单 WAL 目录仅允许单写者；不支持跨机热搬 WAL | [DataEngine](../core/dataengine.md)、[事务与 WAL](../core/nest-transaction-wal.md) |
| 事务性 Outbox（effect） | 事件与状态修改写入同一条 WAL 记录，支持可靠与尽力两种投递 | `roost add effect <topic> -consumer <svc>`；`Emit<Topic>`；`SubscribeEffects` | `reliable` 按 EffectID 至多生效一次；`best_effort` 至多投递一次；同 Key 保序 | [DataEngine](../core/dataengine.md) |
| 逻辑库名与按服分库 | DAO 声明逻辑库名，部署期映射物理库，支持 `dbscope=sid`/`global` | `//roost:dao db=<名> dbscope=sid`；配置 `dataengine.databases` | 修改映射等同搬库，必须先停写排空 WAL | [DataEngine](../core/dataengine.md)、[Player 迁移](../operations/player-migration.md#5-改-dao-库名映射) |
| Schema 版本与离线迁移 | 运行时严格校验 `schema=` 与 `store` 键；提供停写离线迁移参考流程 | `//roost:dao schema=<N>`；参考示例 `demo/db/migrations` 与 `cmd/schemamigrate`；`infra/storage/migration` | 无自动迁移、无在线双读；暂无迁移脚手架生成命令 | [Schema 变更手册](../operations/schema-migration.md) |
| 按 sid 搬机与别名合服 | 支持整服跨机搬迁检查工具、以及离线别名合服迁移与回退 | `wiring/sidmerge`、`service/account.MergeServer`；示例工具 `cmd/sidmove`/`cmd/sidmerge`/`cmd/accountctl` | 玩家 DAO 搬档以 Mongo 已落库数据为准；别名是 etcd 持久区服卡，不是 DAO。合服要求 Saga 全部到终态，持久总线需人工确认 | [Player 迁移与合服](../operations/player-migration.md) |

## 4. 状态同步与帧同步

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| 自身视图（`self_sync`） | 玩家自动接收自身 Player 状态首帧全量与后续 PB 增量 | `roost.yaml` 设 `access.player.self_sync: true`；包 `wiring/selfsync` | 慢消费者断开重连后重发全量；单 Nest 绑定单一 EntitySync 观察者 | [Sync 指南](../core/sync.md)、[玩家接入](../networking/player-access.md) |
| 组同步（`sync_groups`） | 将房间、队伍等组实体同步给成员，复用玩家连接 | `roost.yaml` 配 `sync_groups`；调用 `SyncGroup.Join`/`Leave`/`Disband` | 成员关系仅驻内存，重启后需重连时重新加入 | [Sync 指南](../core/sync.md)、[Entity Sync](../core/entity-sync.md) |
| Interest 视野与 AOI / Block AOI | 空间距离视野、关系视野（联盟/队伍）、多档 LOD 与按块并行 AOI | `framework/sync/entitysync/policy`（`Interest`、`AOI`） | 同步应用模式默认单玩家最多 9 个视野，更多视野切异步应用 | [Sync 指南](../core/sync.md)、[Block AOI](../core/interest-block-aoi.md) |
| 同步视图、调度与线格式 | 按观察者裁剪字段集，支持 `on_change`/`periodic` 与按类型节奏，PB 增量编码 | `dataengine.NewSyncViewSet`、`sync.entity.mode`、客户端 `EntityViews.RegisterDao`/`register_dao` | 帧协议 v2 / 信封 v3，服务端与客户端需同步升级 | [DAO 同步](../core/dao-sync-protobuf.md)、[Entity Sync](../core/entity-sync.md) |
| 命名空间配额与超额降级 | 按对象类别独立限额；会话超额时暂缓远端对象而不踢线 | `ManagerConfig.Namespaces`、`Limits.MaxObjects` | 无距离策略（Group/Direct）不会自动收紧视野 | [Entity Sync](../core/entity-sync.md) |
| Lockstep 帧同步 | 输入收集、冗余广播、历史追帧、分块快照恢复/后台下载与哈希失步裁决 | `framework/sync/lockstep.Match`；单流用五参 `NewTCPSender`，分离实时/恢复通道或 Dual 用六参 `NewTCPSenderWithFlush` | 跨引擎确定性由业务负责；双通道/Dual 须通过 `NewTCPSenderWithFlush` 接真实可靠写屏障；独立 Gate 下慢链路需调低 `UnpacedBytesPerTick` | [Sync 指南](../core/sync.md)、[MOBA 手册](../genres/moba.md) |
| SyncBus 与在线 PB 广播 | 服务间带版本状态广播，及按玩家/服/全服推 PB 消息 | Mod `syncbus`；`gateway.BroadcastSender` / `PushPlayer` | SyncBus 允许丢包，最终一致需业务对账；推送成功仅代表本地准入 | [Sync 指南](../core/sync.md)、[Gate 接入](../networking/gateway.md) |
| Chunk 同步 | 按区域聚合的版本化基线与增量同步，适配高频物理对象 | `framework/sync/chunksync` | 随可选 PhysX 物理后端配套使用 | [Chunk 与物理](../gameplay/chunk-physics.md) |

## 5. 跨进程与分布式协作

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| Remote 托管实体 | 多进程共享实体（公会、队伍）的唯一写负责机制与版本控制 | `category=entity.EntityCategoryRemote remote=managed`；Mod `remote_entity` | 独占模式无锁直写，共享模式每次写取分布式锁 | [Remote 与 Mirror](../core/remote-mirror.md)、[Remote 协议](../core/remote-entity.md) |
| Mirror 与 DAO `remoteview` | 非属主进程只读访问跨服快照；支持按 DAO 字段自动生成视图 | `//roost:mirror`、DAO 字段 `remoteview:"public,member"`；Mod `remote_mirror` | 快照不保证线性一致；`snapshots=none` 不可读；视图名不是权限系统 | [Remote 与 Mirror](../core/remote-mirror.md)、[tag 手册](../../codegen/docs/TAGS.zh-CN.md) |
| 路由 RPC 与普通 Bus RPC | 按实体 owner 自动寻址改投的路由 RPC，及通用跨进程 Bus RPC | `roost add rpc <name> -service <svc> [-entity-service]`；`//roost:rpc route` | 路由登记随已加载实体线性增长；属主进程永久下线时需拉起同 sid 恢复 | [领域服务](../services/domain-services.md)、[Remote 协议](../core/remote-entity.md) |
| Saga 长事务与按 sid 路由 | 跨实体/跨服务多步状态机与倒序补偿，支持按业务键查询及按 sid 精准投递 | `roost add saga <name> -service <svc> -steps a,b [-routed a]`；Mod `saga` | 依赖 JetStream；非跨服 ACID；单笔 Saga 仅支持一个路由 sid；业务键在保留期内唯一；无法证实仍在回执保护期内时停派进入 `ManualRequired` 等待人工对账（`Resume`/`Compensate` 返回 `ErrReceiptsExpired`） | [Saga 指南](../core/saga.md)、[Saga 契约](../core/saga-reference.md) |
| 服务发现 | 进程注册与节点候选发现，支撑 Gate、Relay 与托管服务 | Mod `etcd`（`wiring/etcd`） | 发现结果仅为候选地址，写权威仍由单实例锁仲裁 | [Gate 接入](../networking/gateway.md) |

## 6. 时间与行为调度

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| 业务时钟与业务日 | 业务时间与系统时间解耦（单消息冻结），按业务时区与重置点算业务日 | handler 参数 `nowUnix`/`nowUnixMilli`、`app.BusinessClock`/`BusinessCalendar`；配置 `time.*` | 生产环境 `time.logic_offset` 必须为 0；全集群时区与重置时刻须一致 | [时间与定时器](../core/time-and-timers.md) |
| 实体持久定时器 | 到期后在实体锁内触发，随实体落库重启不丢 | `roost add timer --entity <Entity>` | 离线不唤醒（上线补触发一次）；不支持 Remote 托管与 `nopersist` 实体 | [时间与定时器](../core/time-and-timers.md) |
| 实体心跳 | 在线实体的周期推进底座（移动、冷却、逻辑拍） | `roost add heartbeat --entity <Entity>`；Mod `heartbeat` | 仅提供 50ms～60s 十档，不持久、不追帧；Remote 共享模式不可挂载 | [时间与定时器](../core/time-and-timers.md) |
| 动作流（actionflow）与移动 | 实体动作组编排（抢占/冲突/冻结）与地图移动推进 | `roost add behavior --entity <Entity>`；包 `gameplay/actionflow`、`gameplay/movement` | 动作 runner 不随 Nest 事务回滚，应置于 handler 末尾发起 | [时间与定时器](../core/time-and-timers.md) |
| 场景时间域与通用 Scheduler | 单场景局部倍速/慢放/时停；以及无锁最小堆通用调度器 | `roost add timedomain --entity <Scene>`；包 `infra/base/timer` | 场景时间域不影响全局业务时间；Scheduler 不提供事务与持久化 | [时间与定时器](../core/time-and-timers.md) |

## 7. 接入层、传输与客户端 SDK

> 玩家可通过原生 TCP、WebSocket 或独立 Gate 的可选 Dual 入口接入；Dual 客户端可选 TCP-only、KCP/UDP-only 或 Hybrid，**本版不提供玩家 Gate QUIC**。浏览器与 Unity WebGL 使用 WebSocket。MOBA 原房间直连 KCP 与底层 `nettransport.QUICTransport` 独立保留，与玩家 Gate 不互通。

| 能力 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| 玩家协议与端点映射 | 与传输无关的协议注册表、Proto/PB 生成，以及协议到 Nest Sender 映射 | `roost add access player`、`add protocol`、`add endpoint` | 玩家身份仅取自已认证连接，业务时间不采信客户端入参 | [玩家接入](../networking/player-access.md)、[命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| 嵌入 TCP 与独立 Gate | Game 进程内嵌有界 TCP，或独立 Gate 经 NATS 转发 PB/Sync/Lockstep/广播 | `roost add transport tcp`、`roost add gate`；包 `wiring/gate` | 默认鉴权桩全拒绝；独立 Gate 信任边界为内网 + Gate 客户端鉴权 | [player TCP](../../codegen/docs/PLAYER_ACCESS_TCP.zh-CN.md)、[Gate 接入](../networking/gateway.md) |
| WebSocket 接入 | 在嵌入 TCP 或独立 Gate 上增开 WebSocket 监听，复用 RS v2 帧协议 | `roost add transport websocket`（需配置 `websocket.addr`）；支持 C#、Unity WebGL 与 TS `@roost/client/gate` | Origin 白名单为空时全拒；TLS 由前置 LB 终结；经代理透传源 IP 需配 `websocket.trusted_proxies`；C++ 客户端不支持 WebSocket | [Gate 接入](../networking/gateway.md)、[客户端手册](../../client/README.md) |
| Gate Dual（双链路传输） | 客户端固定 Gate 公钥；原生 KCP 确认与 RD05 紧凑编码（兼容 RD04）。Hybrid 可由可用的 TCP 接管；协商 RM01 后可换源续传，保留玩家登录与 Binding | 独立 Gate 配置 `player_access.gate.dual`。Go Robot、C++/C ABI 及使用同版本原生插件的 .NET、Unity 均可接入 | 无玩家 Gate QUIC 入口（房间 `nettransport.QUICTransport` 不与 Gate 互拨）；嵌入式模板 `player_access.tcp.dual` 为封闭保留空段；新路径须在恢复期限内回到仍持有 Session 的原 Gate 进程，不跨 Gate、重启或会话过期；无运行时 KCP 调参接口；真机切网需单独验证 | [设计、接入与实测](../networking/gateway-dual-transport.md)、[原生 KCP 与验收](../networking/kcp-native-room-lockstep.md) |
| 底层 KCP / UDP / QUIC 装配 | 生成 `framework/sync/nettransport` 低层传输装配函数 | `roost.yaml` 的 `features` 添加 `nettransport-kcp`/`udp`/`quic` 后 `project sync` | 仅提供低层通道装配，监听、握手鉴权与 Session 绑定需自写；`nettransport.QUICTransport` 仅用于底层/房间直连，不可与玩家 Gate 互拨；需要现成玩家弱网通道请用 Gate Dual | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)、[MOBA 手册](../genres/moba.md) |
| 开房间 SDK（Lobby + Relay） | 大厅建房/列房/入房、Relay 转发、心跳重连、普通房主制尽力恢复（可选 `client/relay/besteffort`）与可选 DL1 可靠交付（`service/relay/delivery`） | Go `client/relay`（TCP，含 `besteffort`）；C# `Roost.Client.Relay`（TCP/WS）；TS `@roost/client/relay` 与 `@roost/client/web`（WS） | 普通房进程崩溃即丢失、尽力恢复遇缺号即停；DL1 扩展房须 Relay/Lobby 与三端 SDK 同步升级，不解析业务载荷 | [客户端手册](../../client/README.md)、[Lobby](../networking/lobby.md)、[Relay](../networking/relay.md)、[尽力恢复](../networking/relay-hosted-recovery.md)、[DL1 交付](../networking/relay-delivery.md) |
| C# SDK 与 Unity 适配 | 请求关联、EntitySync、Lockstep、地形 SDK 与 Unity 主线程适配 | `client/dotnet/Roost.Client`、`client/unity` | 默认托管路线（TCP/WS，支持 WebGL `PumpDriven`）；开启 Dual 须搭配同版本原生插件 | [客户端手册](../../client/README.md)、[网络体验](../networking/network-experience.md) |
| C++17 客户端与 C ABI 2 | 原生网络核心与 C ABI，覆盖原生 TCP 与 Dual（TCP/UDP/Hybrid）、PB、EntitySync、Lockstep 与时间域 | `client/cpp`（支持 CMake 安装，附 Unity PInvoke 与 UE `RoostClient.Build.cs` 绑定） | 不支持 TLS 与 WebSocket；Dual 带 XChaCha20-Poly1305 认证加密；ABI 2 需库与绑定同步升级 | [Native 客户端手册](../../client/cpp/README.md) |
| TypeScript 客户端 SDK | 浏览器 WebSocket 接入：连接代号握手、重连、请求/推送、校时与 protobuf-es | `client/ts`（`@roost/client/gate`、`@roost/client/protobuf`）；`roost client sync --lang ts` | 暂不含自身视图同步、配置表读取、Lockstep 与小游戏传输；需 `protoc` 31.1、`protoc-gen-es` 2.17.0 与 Node 22+ | [client/ts](../../client/ts/README.md) |
| 配置表客户端导出 | 从同一份表定义导出 JSON、C# 读取代码、哈希校验与数据版本 | `roost.yaml` 配 `client_export.config`；`roost client sync --config-code-to … --config-data-to …` | 不支持 schema 包外具名类型；parser 字段在客户端为字符串；数据版本不作运行期强制拦截 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| Unity 物理观察客户端 | Unity 6 观察与对照工程：并排比对服务端 PhysX 与 Unity PhysicsScene，或经 Gate 连物理房间 | `client/physics-viewer`；脚本 `scripts/physics/create-viewer.sh`、`run-viewer-server.sh` | 仅作本机验证与集成参考（需 Unity 6000.3.12f1 及 CMake/Ninja） | [物理观察客户端](../../client/physics-viewer/README.md) |
| 校时、插值、预测与 Robot | 客户端时钟探测、有界插值与输入预测；以及走正式协议的机器人验收/压测框架 | 客户端 `NetworkClock`；服务端包 `robot` 与生成工程 `cmd/robot` | Robot 依赖业务 PB 生成表；默认离线验收使用开发鉴权与模拟提交器 | [网络体验](../networking/network-experience.md)、[Robot 指南](../genres/robot.md) |

## 8. 通用玩法包（`gameplay/`）

以下能力包位于 `gameplay/`，均在拥有实体的 Nest 锁内调用，不引入额外锁域：

| 玩法包 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| `gameplay/skill`（含 `combat`/`combatcomponent`/`skillsync`/`skillcompose`） | JSON 技能编译、确定性执行 Runtime、战斗结算、被动派发与技能状态同步 | `roost add skill <name>` | Runtime 不在 Nest 回滚域内；跨平台确定性由业务保证 | [战斗与空间](../gameplay/combat-and-space.md)、[技能手册](../skill/README.md) |
| `gameplay/attribute` | 整数属性 ID、分层容器、派生公式与快照 | `roost add attribute <Profile>`、`//roost:attribute` | 属性值限定为整数 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `gameplay/ai` | 感知实体的 AI 策略接口、行为树与黑板 | `roost add behavior --entity <Entity> --ai` | 无观察者自动暂停 AI 仅完成设计，尚未实现 | [时间与定时器](../core/time-and-timers.md) |
| `gameplay/ai/decision` | 配置驱动（`roost.ai.decision/v1`）的事件与节拍决策内核，一步输出新状态与有序意图 | 直接导入 `gameplay/ai/decision` 或配合 `ai.NewDecisionStrategy` | 纯决策计算，不直接操作实体；长时追击/动作管理仍由 `actionflow` 负责 | [配置驱动实体 AI](../gameplay/ai-decisions.md) |
| `gameplay/actionflow`、`movement`、`heartbeat`、`state`、`timedomain` | 实体动作编排、地图移动、周期心跳、按来源计数状态位与局部时间域 | `roost add heartbeat`/`behavior`/`timedomain`；`movement` 手写接线 | `state` 为状态位而非完整状态机；心跳最低 50ms 档 | [时间与定时器](../core/time-and-timers.md) |
| `gameplay/level` | 配置驱动多阶段关卡组件：事件/条件/动作、变量作用域与结算回执 | 手写装配；示例见 `scripts/testdata/level` | 有执行预算上限；示例动作为轻量占位，不含完整掉落规则 | [LevelComponent](../gameplay/level-component.md) |
| `gameplay/regionsummary` | 普通地图远景缩放区域层：发布公开地标明细或按区域计数聚合 | 挂接在普通地图 `scene.Config.RegionSummary` 上 | 默认关闭；复用已有 Interest 与同步管理器，不另建 AOI | [普通地图的区域层](../gameplay/region-summary.md) |
| `gameplay/cellworld` | **固定拓扑分区大世界（核心可用）**：Cell/Ghost 权威分工、跨格交接、共享写授权、连接接替（`AdmitSession` / `BaseStateOf`）与故障恢复 | 包 `gameplay/cellworld`、`roost module add cellworld` 或配方 `-recipe cellworld` | 一进程一 Cell，要求可信内网；已绑定过连接水位的玩家无连接 `Enter`/`EnsureEntered` 返回 `cellworld.ErrSessionRequired`，新场景帧仅投当前进场连接；无动态拆格、单进程多 Cell 或跨格原子战斗结算；千人/50ms 与跨机/Linux/Redis HA 待达标验证 | [CellWorld README](../../gameplay/cellworld/README.md)、[性能报告](../performance/cellworld.md) |
| `gameplay/worldtbs` | 大世界跨区域并行回合战斗结算引擎，支持野战、增援、撤退与 `SkillCombatV1` / `SkillCombatV2` 结算；不跨重启续战，由 `worldtbs.FreshBattleUnits` 从权威状态新建交战 | `roost module add worldtbs`（或 `worldtbs_owner`）或直接导入 `gameplay/worldtbs`；回放命令 `cmd/worldtbs-replay` | 纯结算引擎，不启动地图、不注册时钟、不落盘战斗恢复账本，独立于 `cellworld` 与房间 `turn` | [WorldTBS 手册](../gameplay/world-tbs.md)、[参考回放](../gameplay/world-tbs-replay.md) |
| `gameplay/worldtbs/skillbattle` | 进程内技能战役编排：衔接 `skillcast` 与 WorldTBS 结算，支持冻结齐射、v2 状态/连锁与显式 C3 内存候选入口 | 安装 `worldtbs` + `skillbook`（或 `worldtbs_owner` + `skillbook`）联动，或直接导入 | 中断交战即放弃、不从战斗日志恢复，由宿主按当前权威状态重新开战 | [WorldTBS 手册](../gameplay/world-tbs.md) |
| `gameplay/worldtbs/skillcast` | 确定性技能施法控制器与同步 charge 宿主，按逻辑回合推进技能 Runtime 并冻结待结算施法绑定 | 配合 `gameplay/worldtbs/skillbattle` 或直接导入 | 每逻辑回合推进一拍 Runtime，不内置重复定时器、退款或取消状态机 | [WorldTBS 手册](../gameplay/world-tbs.md) |
| `gameplay/terrain` | 2.5D 高度场可编辑地形纯逻辑底座（块坐标、地形包、整数定点查询、笔刷与行走判定） | 导入 `gameplay/terrain` 或装 `terrain` 模块 | 仅到底座；不支持洞穴与流体模拟 | [地形底座 README](../../gameplay/terrain/README.md) |
| `gameplay/physics`（+ `infra/physics/physx`） | 固定步长原生 PhysX 模拟、多刚体角色与提交交接 | 构建启用 `-tags physx` | 物理引擎为唯一权威，提交失败停止不回滚；不支持运行时增删刚体与整场回滚 | [Chunk 与物理](../gameplay/chunk-physics.md) |

## 9. 领域服务（`service/`）

前九个为**托管框架服务**（`account`、`activity`、`chat`、`global`、`mail`、`match`、`platform`、`rank`、`session`）：在 `roost.yaml` 中通过 `services.<name>.framework` 声明托管进程，业务服务通过 `uses` 声明依赖后运行 `roost project sync` 自动生成客户端。`-template game` 默认不托管，`-framework all` 或按模块安装按需拉起，`-template game-demo` 默认全托管。各服务协作者默认全部拒绝，需业务按需实现。

| 服务 | 作用 | 接入方式 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| `account` | 渠道鉴权、票据、建角、合服与换服；新区服持久目录、租约端点及实时/周期人数 | `uses: [account]` | 渠道验签与名字规则无默认实现；单账号每服限一角。新部署不导入旧区服键，人数未知不当零 | [领域服务](../services/domain-services.md) · [区服状态与验收](../operations/server-state-storage.md) |
| `activity` | 跨服活动组协调、阶段窗口、进度账本与确认投递 | `uses: [activity]` | 不可恢复投递需人工收口 | [领域服务](../services/domain-services.md)、[SLG 手册](../genres/slg.md) |
| `chat` | 频道消息发布、历史与系统公告 | `uses: [chat]` | 频道策略由协作者实现；系统消息需服务端签发令牌 | [通用服务](../../wiring/SERVICES.md) |
| `global` | 区服/角色到全局实例的静态路由绑定 | `uses: [global]` | 不迁移玩家数据；单玩家换服走 account + rehome | [领域服务](../services/domain-services.md) |
| `mail` | 邮箱信封、三段式幂等领奖及登录时拉取合并的广播邮件 | `uses: [mail]`、`mail.NewLazyBroadcast` | 广播默认拒绝；未过期全局邮件有条数上限 | [领域服务](../services/domain-services.md) |
| `match` | 分区排队、弹性人数原子成局与取消 | `uses: [match]` | 终态保留 `match.retention`（默认 10m）；单分区持续上限约 4500 人；无原生补位 | [领域服务](../services/domain-services.md) |
| `platform` | 渠道凭证换会话与支付回调恰好一次订单入库 | `uses: [platform]` | 渠道验签由业务提供；订单仅插入不覆盖 | [通用服务](../../wiring/SERVICES.md) |
| `rank` | 幂等榜单提交与分页排名查询 | `uses: [rank]` | 看板 ID 须为有界枚举 | [通用服务](../../wiring/SERVICES.md) |
| `session` | 副本/试炼单次运行记录，确保单活与资源恰好释放一次 | `uses: [session]`、实现 `Releaser` | 不模拟战斗逻辑，独立于网络连接与登录会话 | [领域服务](../services/domain-services.md) |
| `directory` | 全局两阶段唯一名字占名目录（预留 → 提交 → 释放） | 嵌入能力 `wiring/directory.NewMod` | 同 owner 重入幂等，不可当作互斥锁 | [领域服务](../services/domain-services.md) |
| `lobby` | 开房间大厅服：HTTP 建房/列房/入房、交付策略房（`session` / `recoverable`）配置与调度、选 Relay、签房间令牌 | `roost add lobby` 或 `project new -template lobby` | 玩家 HTTP 只管房间；大厅业务通过内部 RPC 调独立 Rank，无玩家榜单接口，无需 `game` 服务；选 Relay 依赖 etcd 秒级上报 | [Lobby 手册](../networking/lobby.md) |
| `relay` | 房主作 Host 的透明帧转发服：普通房主制尽力恢复（`client/relay/besteffort`）、可选普通房定向短头 SH1（`relay.short_header` 按连接协商）与可选 DL1 可靠交付扩展房（`service/relay/delivery`、JetStream `DLJ2` 账本镜像跨 Relay 接管） | `roost add relay` 或 `project new -template lobby` | 不解析业务载荷；普通房进程崩溃即丢失；SH1 默认关闭且不用于广播/控制/DL1；DL1 扩展房须服务端与三端 SDK 同版升级；无按 IP 限流 | [Relay 手册](../networking/relay.md)、[路由与短头](../networking/relay-routing-modes.md)、[尽力恢复](../networking/relay-hosted-recovery.md)、[DL1 交付](../networking/relay-delivery.md) |
| `service/dungeon` | 进程内、固定步长的 Jolt 权威战斗实例；可用骨骼动作离线驱动部位并据实测轨迹判定 | `service/dungeon.New`、`CreateDungeon`；原生启用 `-tags jolt` | 独立于 PhysX 和 `modules/dungeon`；不含生产房间发现、迁移与整场回滚 | [Jolt 接入与 Unity 验证](../services/jolt-dungeon.md) · [建场契约](../../service/dungeon/README.md) |
| `physicsroom` | 固定 owner 瞬态房间：PhysX 多刚体增量同步，或 owner 登记的玩法世界（如 Jolt）；共用认证席位、Rooms RPC 和 Game 回推 | `wiring/physicsroom.NewMod`/`NewClientMod`；原生标签按 owner 选择 `physx` 或 `jolt` | 非托管列表服务；无跨机接管，不自动接业务结算 | [物理房间手册](../services/physics-room.md#玩法房间与开局期限) · [Jolt 接入](../services/jolt-rooms.md) |
| `service/fpsroom` | 单区权威 FPS 房：60 Hz 单写者世界，即时命中最多回看 12 步，飞行弹体逐步扫掠，按席复制；`managed` 在一个进程内托管多局 | `fpsroom` 直连，或经 `wiring/fpsroute` 由 Gate 直达 owner | 可信网络、有序 TCP；不提供通用客户端预测或跨区无缝世界；无生成模板 | [FPS 房](../../service/fpsroom/README.md) |
| `wiring/fpsroute` | Game、Gate、FPS owner 之间的受信 NATS 适配：控制走 RPC，状态帧单向有序发布；可选 `reserved` 容量档在开房前预留 Gate 与 owner 预算 | 协议声明会话路由组后，Game 装配 `fpsroute`；正式 Gate 用 `access.gate.player_tcp` | 发现缺帧即关闭该流，要重新授权并收新基线；容量档不是 RSS 上限或公网容量保证 | [fpsroute](../../wiring/fpsroute/README.md) · [会话路由](../networking/gateway-implementation.md#11-会话路由) |

业务房与局内服务的组合：[`modules/room`](../../modules/room/README.md) 提供公开/邀请制等待房、踢人、准备与原房多局；[`wiring/roomrun`](../../wiring/roomrun/README.md) 把冻结的名单接到 Relay 托管房、固定 owner 的 PhysX 或 Jolt。后端确认结束后才回到等待，不提供自动胜负判定或跨机迁移。

## 10. 生成器与 CLI 命令（`codegen/cmd/roost`）

骨架文件只生成一次并归业务修改；带 `_gen` 后缀的文件由 `roost generate` 全权管理。

| 命令 | 作用 | 常用写法 | 关键边界 | 文档 |
| --- | --- | --- | --- | --- |
| `roost project new` | 创建完整工程（支持 `game`、`game-demo`、`lobby` 模板及 3 个配方） | `roost project new <name> -module <mod> [-template game\|game-demo\|lobby] [-framework all\|…] [-recipe casual\|turn-pvp\|cellworld]` | `-module` 必填；`-template lobby` 托管 `account`/`lobby`/`relay`/`rank`（无 game 服务） | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md) |
| `roost project sync` / `diff` / `upgrade` / `deps` | 同步受控文件、预览差异、升级模板与核对 core 依赖 | `roost project sync`、`diff`、`upgrade [--dry-run]`、`deps` | `sync` 失败自动回滚已写文件 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost project doctor` / `next` | 诊断配置/协作者/合服就绪度，或按真实文件推进下一步指引 | `roost project doctor [--workflow …]`、`roost project next` | 只读诊断，不自动修改业务代码 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md) |
| `roost generate` | 按依赖顺序运行全部代码生成器，把每个实体的 Kind（标记上的 `id=`）登记进 `db/companion_manifest.json`，并在实体的 `_gen_wire.go` 里按它声明常量 `EntityKind<类型>` | `roost generate [--check\|--changed\|--dry-run\|--force]` | `--check` 用于 CI 生成漂移检查；两个实体写了同一个号、标记上的号与登记的不同，都在生成时报错（不再延后到启动注册 panic） | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost add …` | 生成各类骨架：`service`、`mod`、`access`、`transport`（`tcp`/`websocket`）、`gate`、`lobby`、`relay`、`protocol`、`entity`、`component`、`dao`、`handler`、`endpoint`、`skill`、`table`、`webroute`、`errcode`、`saga`、`effect`、`rpc`、`timer`、`attribute`、`heartbeat`、`behavior`、`timedomain` | `roost add <kind> <name> [flags]` | 实体生命周期（`lifecycle_gen.go`）由 `roost generate` 自动产出，无独立 `add lifecycle` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost module …` | 列出、预览、安装并验证内置业务模块及模块间联动 | `roost module list\|plan\|add\|verify [name…] [--json]` | 无卸载命令，已分配号与存储键不回收；冲突落点拒绝覆盖 | [模块目录](../../modules/README.md) |
| `roost client sync` | 从服务端工程同步多语言协议代码（C#/TS）与客户端配置表数据/读取代码 | `roost client sync --from <server> [--lang csharp\|ts] [--to <dir>] [--config-code-to <dir> --config-data-to <dir>] [--dry-run]` | 声明多语言时须显式指定 `--lang` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost config` / `id` | 校验配置键与生产门禁、安全启停 player TCP；分配/校验编号与 EntityID 换算 | `roost config check --all [--production]`、`enable/disable player-tcp`、`roost id next\|check\|entity` | 退出码细分键错、跨 Mod 错与跨服务错 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost framework verify` / `verify-dao-sync` | 校验框架发布清单；检查新版 `dao_sync.proto` 对已发版本的线格式兼容性 | `roost framework verify`、`roost framework verify-dao-sync --previous <old.proto> --current <new.proto>` | 用于版本发布前拦截破坏客户端兼容性的 DAO 同步字段变更 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| `roost help` / `version` / `env doctor` / `format check` | 内置帮助、版本查询、工具链环境检测与代码格式检查 | `roost help <主题>`、`roost env doctor` | 另有独立生成器位于 `codegen/cmd/<生成器名>` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |

## 11. 内置配方与业务模块（3 个配方 + 56 个模块）

### 11.1 一键工程配方（`roost project new -recipe`）

配方在 `game` 模板底座上自动安装整组模块、模块联动与初始业务规则（定义见 [catalog.yaml](../../modules/recipes/catalog.yaml)）：

| 配方名 | 适用场景 | 预装模块组合 | 说明 |
| --- | --- | --- | --- |
| `casual` | 休闲养成类游戏 | `enter`、`wallet`、`checkin`、`task`、`stamina`、`shop`、`bag`、`mailbox`、`login`、`portal`、`servertime` | 开箱跑通 HTTP 登录、进服建角、签到/任务/体力/商店/背包/邮件闭环 |
| `turn-pvp` | 回合房间对战类游戏 | `enter`、`profile`、`room`、`turn`、`leaderboard`、`matchmaking`、`login`、`portal`、`servertime` | 开箱跑通登录、档案、匹配成局、席位房间、顺序回合超时与排行榜 |
| `cellworld` | 固定拓扑分区大世界最小底座 | `enter`、`login`、`portal`、`cellspace`（自动带入 `cellworld`） | 预配固定两格大世界的 Base/Cell 入场、跨格与重连链路（不含战斗与怪物） |

### 11.2 全部 56 个业务模块（`roost module add`）

所有模块均为源码安装（可选模块），安装后归工程所有。模块间存在协作关系时自动生成联动文件（`glue`）；完整安装计划可通过 `roost module plan <name>` 预览。

#### 登录、账号与运维基础（7 个）

| 模块 | 依赖 | 一句话说明 | 文档 |
| --- | --- | --- | --- |
| `account_auth` | — | 替换 account 默认拒绝桩：开发令牌登录、渠道入口、Redis 玩家号计数与名字规则（`-template lobby` 可单独装） | [README](../../modules/account_auth/README.md) |
| `enter` | — | 玩家首次建档与进入游戏、支持“先新建再进入”路径及进入前后钩子，自动开启玩家 TCP 与自身视图 | [README](../../modules/enter/README.md) |
| `gm` | — | 复用 ops admin 鉴权与审计的运维命令登记点，联动各业务模块注册安全 GM 命令 | [README](../../modules/gm/README.md) |
| `login` | `account_auth` | 玩家 TCP 握手票据校验（进服票据/会话令牌）、会话激活告知登记点与 `cmd/accountctl` 工具 | [README](../../modules/login/README.md) |
| `portal` | `account_auth` | 挂在 account 进程上的 HTTP 登录入口：登录、区服清单与推荐（TCP/WS，可按承载服在线或绑定服角色数选服）、换进服票据与游戏账号 token | [README](../../modules/portal/README.md) |
| `rules` | `enter` | 客户端规则快照统一推送与 `RulesGet` 补取，在单次 Player 读锁内打包各模块规则 | [README](../../modules/rules/README.md) |
| `servertime` | — | 向客户端提供业务时间、当前/前后业务日及每日重置时刻，并提供 `servertime.At`/`Now` 辅助 | [README](../../modules/servertime/README.md) |

#### 玩家资产、养成与经济（14 个）

| 模块 | 依赖 | 一句话说明 | 文档 |
| --- | --- | --- | --- |
| `attribute` | `profile` | 生成战斗属性 Profile 与分层容器（基础/装备/最终），与档案升级同事务成长 | [README](../../modules/attribute/README.md) |
| `bag` | — | 堆叠道具背包（最多 200 种）、道具配置表、丢弃协议与服务端发放 handler | [README](../../modules/bag/README.md) |
| `checkin` | `wallet` | 按业务日切分的每日签到、连签加成，同事务发金币并触发 `CheckinClaimed` 事件 | [README](../../modules/checkin/README.md) |
| `equipment` | `bag` | 配置表定义槽位、穿卸与背包原子扣回、同槽替换及可选属性联动 | [README](../../modules/equipment/README.md) |
| `gacha` | `wallet`、`bag` | CSV 权重与保底抽卡、单抽/十连同事务扣发，最近 64 次请求防重放 | [README](../../modules/gacha/README.md) |
| `idle` | `wallet` | 按结算间隔惰性发金币的离线收益，时间/金额双上限、保留零头、单调序号防重 | [README](../../modules/idle/README.md) |
| `itemuse` | `bag` | 按服务端道具用法表同事务扣耗并应用效果（支持开箱/经验书），单调序号去重 | [README](../../modules/itemuse/README.md) |
| `profile` | `enter` | 玩家名字、等级与经验（公开与私有状态分离），带升级钩子与 `ProfileLevelUp` 事件 | [README](../../modules/profile/README.md) |
| `purchase` | `wallet` | 充值发货：platform 记单、Redis 顺序待发队列与 Player 常量大小发货游标（渠道默认拒绝） | [README](../../modules/purchase/README.md) |
| `quota` | — | 同一 Player 事务内共享的日、周与终身消费额度账本 | [README](../../modules/quota/README.md) |
| `reward` | — | 纯服务端奖励组解析（固定项、独立概率、有/无放回加权抽取），返回合并清单但不直接发货 | [README](../../modules/reward/README.md) |
| `shop` | `wallet`、`bag`、`rules` | 金币购道具同事务扣发与限购（每日/终身），配置表商品目录与请求键防重发 | [README](../../modules/shop/README.md) |
| `stamina` | `wallet`、`rules` | 随业务时间惰性恢复的体力（无定时器）、消耗/发放入口及每日限次递增价买满 | [README](../../modules/stamina/README.md) |
| `wallet` | — | 玩家单货币余额、普通 `Add` 与 128 窗口幂等 `Apply`、消费协议及发放 handler | [README](../../modules/wallet/README.md) |

#### 成长、运营活动与社交（16 个）

| 模块 | 依赖 | 一句话说明 | 文档 |
| --- | --- | --- | --- |
| `activity` | — | 五阶段活动状态引擎（固定/日历循环、解锁与个人持久定时器），个人/全服/联盟共用 | [README](../../modules/activity/README.md) |
| `activity_alliance` | `activity`、`alliance` | 联盟活动权威宿主与恢复驱动，复用 `activity` 生命周期 | [README](../../modules/activity_alliance/README.md) |
| `activity_world` | `activity` | 全服/服务器组活动权威宿主与恢复驱动，复用 `activity` 生命周期 | [README](../../modules/activity_world/README.md) |
| `alliance` | `bag` | 独立联盟服务单写者、成员守卫、Mirror 读视图，及建盟/捐赠/领奖三条路由 Saga | [README](../../modules/alliance/README.md) |
| `cdkey` | `mailbox` | 配置表兑换码（一码一次/一人一次），基于 directory 占名与 mailbox 幂等发奖 | [README](../../modules/cdkey/README.md) |
| `chat` | — | 世界频道与私聊发送、在线推送、按序号翻历史与系统公告（基于托管 chat 服务） | [README](../../modules/chat/README.md) |
| `facebook` | — | 每名玩家伴生共享 Remote 邀请收件箱，支持跨 game 进程投递，换服无需搬迁 | [README](../../modules/facebook/README.md) |
| `friends` | — | 同服好友申请、同意、拒绝、双向删除与单向黑名单（双边操作为同事务，要求在线） | [README](../../modules/friends/README.md) |
| `gift` | `bag`、`mailbox`、`rehome` | 玩家间送礼 Saga：按发送者当前服扣物/退款，邮件幂等投递并按业务键查结果 | [README](../../modules/gift/README.md) |
| `leaderboard` | — | 基于托管 rank 服务的总分榜（前 N 名 + 个人排名），支持按周期配置与服务端提交 | [README](../../modules/leaderboard/README.md) |
| `mailbox` | `wallet` | 分页列邮件与三段式幂等领附件（内置金币，联动 `bag` 支持道具，`enter` 自动拉全服邮件） | [README](../../modules/mailbox/README.md) |
| `naming` | `profile` | 全服唯一改名状态机：结合 directory 两阶段占名、重试恢复与旧名安全释放 | [README](../../modules/naming/README.md) |
| `notice` | `chat` | 可信服务端公告与跑马灯入口，复用 chat 存储与在线推送，联动 `gm` 提供运维命令 | [README](../../modules/notice/README.md) |
| `quota_alliance` | `quota`、`alliance` | 联盟服务独立权威的全体成员共享消费额度，复用 `quota` 组件 | [README](../../modules/quota_alliance/README.md) |
| `task` | `wallet` | 事件推进的每日/每周/永久任务与前置链（任务 ID 1～4096），同事务发奖 | [README](../../modules/task/README.md) |
| `unlock` | — | 玩家功能首次解锁持久事实与配置开关检查，同事务触发首次解锁事件 | [README](../../modules/unlock/README.md) |

#### 房间、匹配与跨服迁移（6 个）

| 模块 | 依赖 | 一句话说明 | 文档 |
| --- | --- | --- | --- |
| `matchmaking` | `team`、`matchroom` | 本服单人/整队匹配、持久意图、取消竞态与查询恢复，成局移交固定名单匹配房 | [README](../../modules/matchmaking/README.md) |
| `matchroom` | `room` | 持久 MatchID 到 Room 的幂等移交，同事务校验固定匹配名单入房资格 | [README](../../modules/matchroom/README.md) |
| `rehome` | — | 单个玩家跨 sid 换服（断线重连）：account 状态机、会话断开、交出实体、搬档与到达 | [README](../../modules/rehome/README.md) |
| `room` | — | 1～64 席公开或邀请制业务房：踢人、准备、房主交接、重连代际；开局经 `wiring/roomrun` 接 Relay / PhysX / Jolt，结束后原房再玩。不含广播、回合逻辑与自动结算 | [README](../../modules/room/README.md) |
| `team` | `facebook` | 共享权威队伍：建队、跨服邀请、入队、离队与队长交接，队伍与玩家引用同事务更新 | [README](../../modules/team/README.md) |
| `turn` | `room` | 房间内顺序回合：行动者轮转、命令序号去重与基于持久定时器的回合超时推进 | [README](../../modules/turn/README.md) |

#### 场景、战斗、大世界与 AI（13 个）

| 模块 | 依赖 | 一句话说明 | 文档 |
| --- | --- | --- | --- |
| `actor` | — | 实体移动底座：共用心跳、坐标朝向、寻路跟随与定身/沉默门控（不依赖 `scene`） | [README](../../modules/actor/README.md) |
| `ai` | — | 可选双层 AI：Player 私有决策游标/策略选择与独立行为执行器，不接管怪物心跳 | [README](../../modules/ai/README.md) |
| `cellspace` | `cellworld` | 固定分区区域实体、玩家意图端点与唯一 Base 心跳宿主（配合 `cellworld` 配方使用） | [README](../../modules/cellspace/README.md) |
| `cellworld` | — | 固定拓扑 Cell 分区生命周期、共享写授权、出生目录、NATS 接入与 `CellPlayer` 状态映射 | [README](../../modules/cellworld/README.md) |
| `combat` | `actor`、`attribute`、`skillbook` | 双人 PVP 战斗：双方同意、技能 Runtime 与 CombatDAO、控制 Buff、冷却与整场事务边界 | [README](../../modules/combat/README.md) |
| `dungeon` | `profile` | 基于 `gameplay/level` 的持久副本：阶段事件推进、一次性经验奖励与有界通关账本 | [README](../../modules/dungeon/README.md) |
| `monster` | `actor`、`scene` | 场景怪物：复用 actor 移动、AI 巡逻追击、生命代际与同 ID 延迟重生 | [README](../../modules/monster/README.md) |
| `scene` | `actor`、`scenespace` | 场景实体、多图分线、原子切图、区域 AOI 同步与独立时间域 | [README](../../modules/scene/README.md) |
| `scenespace` | — | 普通场景空间与视野管理，借用宿主同步管理器而不额外安装实体或默认地图 | [README](../../modules/scenespace/README.md) |
| `skillbook` | — | 启动期编译 JSON 技能目录（编译失败拒绝启动），支持客户端查询技能 ID 与警告数 | [README](../../modules/skillbook/README.md) |
| `terrain` | `scene` | 可编辑地形块与建筑占地实体、多实体连续编辑账本及场景按命名空间同步 | [README](../../modules/terrain/README.md) |
| `worldtbs` | — | 单进程服务端战役宿主：复用 `gameplay/worldtbs` 跨区回合结算引擎与可释放内存状态，不跨重启恢复，支持联动 `skillbook` | [README](../../modules/worldtbs/README.md) |
| `worldtbs_owner` | `worldtbs` | 可选持久业务 owner 实体：基于真实 DAO 版本与代际拒旧、单 owner 原子提交单位状态与 `worldtbs charge` 及停机排空，不恢复战斗 | [README](../../modules/worldtbs_owner/README.md) |

## 12. 玩法参考工程与 `game-demo`

### 12.1 13 类玩法示例工程

每类玩法对应一个生成验证脚本：通过正式 `roost` CLI 生成骨架、安装配套业务模块并写入轻量玩法代码，默认在离线模拟提交器下运行全部断言与漂移检查；设置 `ROOST_<玩法>_REAL=1` 可连接真实中间件验证崩溃恢复。全量运行：`python3 scripts/test-genres-generated.py --out <目录>`。

| 玩法类型 | 验证核心链路 | 生成脚本 | 指南 |
| --- | --- | --- | --- |
| SLG | 建造/行军、取消退款、离线收益、抢地及跨服联盟活动 | [test-slg-generated.sh](../../scripts/test-slg-generated.sh) | [SLG 手册](../genres/slg.md) |
| MMORPG | 组队、托管交易、战斗与 Buff、同进程多图切图、双 sid 跨服赠礼 | [test-mmorpg-generated.sh](../../scripts/test-mmorpg-generated.sh)（另含 scenes / cross-sid） | [MMORPG 手册](../genres/mmorpg.md) |
| MOBA（帧同步） | 匹配成局、Lockstep 输入追帧、服务端参考模拟判胜负与多实体结算 | [test-moba-generated.sh](../../scripts/test-moba-generated.sh) | [MOBA 手册](../genres/moba.md) |
| 卡牌 RPG | 抽卡保底幂等序号账本、服务端权威回合、持久回合定时与领奖 | [test-card-rpg-generated.sh](../../scripts/test-card-rpg-generated.sh) | [卡牌 RPG 手册](../genres/card-rpg.md) |
| 合作塔防 | 四人共享房间实体：共享金币建塔、阻路校验、定时开波与团队领奖 | [test-tower-defense-generated.sh](../../scripts/test-tower-defense-generated.sh) | [塔防手册](../genres/tower-defense.md) |
| 合作生存撤离 | 入场扣费与撤离兑付多实体事务、共享采集制作、死亡掉落与物资守恒 | [test-survival-extraction-generated.sh](../../scripts/test-survival-extraction-generated.sh) | [生存撤离手册](../genres/survival-extraction.md) |
| 自走棋 | 单权威实体管八席卡池/商店/经济、阶段定时与按观察者裁剪视图 | [test-auto-chess-generated.sh](../../scripts/test-auto-chess-generated.sh) | [自走棋手册](../genres/auto-chess.md) |
| 放置模拟 | 多工坊生产队列、有界离线收益、唤醒定时与每日奖励回执 | [test-idle-sim-generated.sh](../../scripts/test-idle-sim-generated.sh) | [放置手册](../genres/idle-sim.md) |
| 合成休闲 | 离线命令批次重放、惰性体力、限时挑战与模拟签名广告回调账本 | [test-merge-casual-generated.sh](../../scripts/test-merge-casual-generated.sh) | [合成手册](../genres/merge-casual.md) |
| 实时派对房间 | 2～8 人短局成局、心跳回合、组同步、重连、补位与结算归还 | [test-party-room-generated.sh](../../scripts/test-party-room-generated.sh) | [派对房间手册](../genres/party-room.md) |
| 回合 PvP | 双人轮流行动、持久回合超时、终局拒绝与重连继续（复用 `turn`/`room`） | [test-turn-pvp-generated.sh](../../scripts/test-turn-pvp-generated.sh) | [三类离散玩法](../genres/session-genres.md) |
| 合作 Roguelike | 双人投票选路线、阶段屏障、固定种子与分别领奖（复用 `room`） | [test-coop-roguelike-generated.sh](../../scripts/test-coop-roguelike-generated.sh) | [三类离散玩法](../genres/session-genres.md) |
| 异步社交经营 | 种植、好友拜访协助、成熟与离线收获去重（复用 `friends`） | [test-social-sim-generated.sh](../../scripts/test-social-sim-generated.sh) | [三类离散玩法](../genres/session-genres.md) |

### 12.2 `game-demo` 完整参考工程

通过 `roost project new <name> -module <mod> -template game-demo` 生成（源码位于 [demo](../../demo/README.md)，完整导读见 [WALKTHROUGH](../../demo/WALKTHROUGH.md)），综合演示：

- **直接复用业务模块**：登录与入口（`login`、`portal`、`servertime`）、聊天（`chat`）、联盟服务（`alliance`）、升级奖励邮件联动（`mailbox` + `profile`）、技能目录（`skillbook`）、玩家换服（`rehome`）。
- **工程级参考示例**：背包/经验/装备栏/属性分层、副本 `session` 与匹配、送礼 Saga、地图 Scene/移动/怪物/刷怪/副本 2 倍速时间域、服务端权威同步与视图/Interest、Lockstep 实时战斗、World 单例与跨实体锁档、GM 运维面、Robot 压测、离线 Schema 迁移与 sid 搬机工具，以及默认关闭的可编辑地形与固定拓扑分区场景（配置段 `cellworld`）。

## 13. 按业务需求速查

| 业务需求 | 优先方案 | 参考入口 |
| --- | --- | --- |
| 货币、背包、档案、装备、抽卡、体力、商店、签到、任务、离线收益 | 直接 `roost module add` 对应模块，按业务调整配置与规则文件 | 配方 `casual`；各模块 README |
| 充值到账与支付回调 | `purchase` 模块 + `webroute` + `platform` 服务（自实现渠道验签） | [purchase](../../modules/purchase/README.md)；合成休闲示例 |
| 登录、区服列表、角色名唯一 | `login` + `portal` + `enter` + `naming`（底层 `account` + `directory`） | `game-demo` 登录章节；[portal](../../modules/portal/README.md) |
| 玩家间交易 / 跨服送礼 | 同服走多实体事务与锁序；跨服走 Saga + 原生步骤按 sid 路由 | MMORPG 示例；`gift` 模块 |
| 公会、联盟、全服/联盟活动 | `alliance` + `activity` / `activity_world` / `activity_alliance` | [alliance](../../modules/alliance/README.md)；SLG 示例 |
| 匹配、房间、回合对战、断线重连 | `matchmaking` + `room` + `turn` + 组同步 `sync_groups` | 配方 `turn-pvp`；派对房间示例 |
| 帧同步对战（MOBA/RTS 轻状态） | `framework/sync/lockstep` + Gate Dual（弱网）或嵌入 TCP | MOBA 示例；`game-demo` 战斗章节 |
| 场景同步、视野裁剪、远景地图 | Interest + AOI/Block AOI + 同步视图 + `gameplay/regionsummary` | `scene` 模块；[区域层](../gameplay/region-summary.md) |
| 技能、怪物 AI、关卡与大世界回合战 | `skill` + `combat` + `ai/decision` + `level` + `worldtbs` | `combat`/`dungeon`/`worldtbs` 模块 |
| 可编辑地形与建造 | `terrain` 模块（底层 `gameplay/terrain` + 多实体编辑账本） | `game-demo` 地形章节 |
| 开房间（客户端作房主） | `-template lobby`（`account`、`lobby`、`relay`、独立 `rank`）+ 开房间 SDK | [Lobby](../networking/lobby.md)、[Relay](../networking/relay.md) |
| 合服、搬机、换服与 Schema 升级 | 别名合服（`sidmerge`）、sid 搬机（`sidmove`）、单玩家 `rehome`、离线 `schemamigrate` | [Player 迁移](../operations/player-migration.md)、[Schema 变更](../operations/schema-migration.md) |

## 14. 不适合的需求与明确缺口

| 需求类型 | 当前结论 | 原因与替代建议 |
| --- | --- | --- |
| FPS / 高频动作射击 | 只有单区权威房，无生成模板 | 普通实体心跳最低 50ms，FPS 战斗不能写在实体上。框架另有[单区权威 FPS 房](../../service/fpsroom/README.md)：60 Hz 固定步，即时命中最多回看 12 个模拟步（射手、目标和动态掩体一起回看），[FPSR v1](../../gameplay/fpsrep/README.md) 分档增量复制，[经 Gate 接入](../../wiring/fpsroute/README.md)，只走可靠有序的 TCP 连接。不提供跨进程分区、视线遮挡剔除、客户端预测与回滚、房间持久化和公网容量承诺，需手工接线 |
| 无限动态分格无缝大世界 | 仅支持固定拓扑分区 | `cellworld` 为固定网格一进程一 Cell，无动态拆格与跨格原子战斗；千人/50ms 指标未达标 |
| 状态同步 MOBA / RTS | 暂缓 | 单玩家需挂接数十视野，必须改用异步应用并自行压测，暂无现成模板与容量数据 |
| 跨服瞬时 ACID 交易 | 不支持 | Saga 为多步持久化状态机与补偿，非跨服瞬时原子事务 |
| 在线 Schema 双读 / 自动迁移 | 不支持 | 运行时严格校验当前 `schema=`；须在停写窗口完成离线迁移 |
| 业务模块一键卸载 | 不支持 | 已分配编号与存储键不回收；需按 `roost.yaml` 中 `modules.<name>` 清单手工清理 |
| 高于 20Hz 心跳 / 离线定时准点唤醒 | 不支持 | 心跳 50ms～60s 十档不追帧；离线实体定时上线补触一次；Remote/内存实体禁用持久定时 |
| 按观察者隐身/阵营过滤、无观察者暂停 AI | 未实现 | 前者未实现，后者仅有设计方案 |
| 物理网格烘焙、运行时增删刚体、公开碰撞事件、跨机接管 | 不支持 | 物理房间仅支持预设几何与多刚体服务端权威插值，不支持整场物理回滚 |
| 运行期手改 Mongo 权威集合 | 禁止 | 已加载实体以内存为准；在线修改须写 GM handler，整档恢复走离线流程 |

## 15. 环境支持与边界

> 完整运行时约束、升级兼容边界与 v1.63.0 未实测项见 [已知限制与验证边界](known-limits.md)。

| 维度 | 当前已验证范围 | 生产上线前须自行验证的边界 |
| --- | --- | --- |
| 服务端运行平台 | macOS / Linux 开发与本机集群回归；Go plugin 热补丁支持 darwin/linux/freebsd | Windows 仅保证可编译与运行 CLI，不作为服务端运行平台；Linux 真机热补丁加载与生产容器环境需自测 |
| 跨机与高可用 | 本机多进程集群与 loopback 测试 | 跨机 HA、物理断电、网络分区、独立 Gate / Relay 多机部署与容量上限需在目标集群演练 |
| 传输与重连 | 原生 TCP、WebSocket（Chromium）、Gate Dual（macOS loopback/race 与隔离 Linux VM 弱网） | Safari/Firefox/移动浏览器 WS；移动端蜂窝网与公网 WAN 下的 Dual 容量；跨 Gate 重连须携带连接代号（框架 SDK 自动携带，自研客户端须按规范实现）；时钟回拨或极慢旧 Bind 可能导致重连一次恢复 |
| 引擎与客户端 SDK | Go/C#/C++/TS 单元与本机集成测试，Unity WebGL 开房间与物理观察客户端 | Unity/Godot/Unreal 全版本真机矩阵（含客户端导出配置表 C# 代码在目标 Unity 版本编译加载）；Unity WebGL 须每帧调用 `Poll`/`Pump` 保持心跳；Robot 压测玩家接入请用 TCP/Dual（`ws` 拨号未对玩家接入实测） |
| 玩法与业务模块 | `roost module verify`（模拟提交器）、`game-demo` 单机真实进程脚本（登录、合服、换服、分区） | `rehome` 换服的独立 Gate/Linux/跨机场景；`portal` 挂在 account 进程上的真实多进程与 WS 浏览器链路（生产需前置 TLS 与限流）；`cellworld` 的 Linux/跨机/Redis HA；`terrain` 的 Unity 客户端与跨机容量；生产必须替换默认开发凭据与渠道拒绝桩 |
| 路由 RPC 与 Sync 运维 | 单机集群长期运行契约验证 | 路由 RPC 的 Redis 登记不随空闲卸载而减少（按需规划容量）；Sync 经独立 Gate 传大快照时需按最慢链路设置 `UnpacedBytesPerTick`；`match` 单分区持续上限约 4500 人；`relay` 需在前置 LB 配置按 IP 限流 |
