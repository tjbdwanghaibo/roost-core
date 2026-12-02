# Roost 能力清单

这一页列出 roost-core 能做的事，给要用它写游戏服务端的工程师和 agent 查用。找到你要的能力，看“怎么接入”一列动手，再读“文档”一列里的详细说明。每条只写一两句，契约细节在文档里。

清单按 main 分支整理，也包括 [CHANGELOG](../../CHANGELOG.md) 里 `[Unreleased]` 下还没发版的部分。性能数字不在这里，见[性能报告](../performance/README.md)。第一次接触框架，先读[入门手册](../GETTING-STARTED.md)和[模块目录](README.md)。

## 怎么读这张清单

“状态”一列只用五个词：

| 状态 | 含义 |
| --- | --- |
| **正式** | 代码在 main，有契约文档和回归测试。生产、跨机、全平台方面的边界写在“主要边界”和文末的限制里 |
| **原型** | 代码在 main，但文档写明它还不是承诺的正式能力 |
| **参考实现（demo）** | 业务参考代码，放在 game-demo 模板（[demo](../../demo/README.md)）或 `scripts/testdata/<玩法>/` 夹具里，不属于框架 API。生成或拷贝之后归业务所有，里面的数值都是样例 |
| **现成模块** | 用 `roost module add` 安装的业务模块（[modules](../../modules/README.md)）。代码已经写好并验收过，安装后归工程所有，可以直接改 |
| **只有设计** | 只有方案，没有实现 |

“怎么接入”一列里：

- `roost …` 是生成器 CLI。`roost help <能力>` 有完整说明。
- `roost.yaml` 的键是生成工程的清单。
- 包路径相对仓库根，import 前缀是 `github.com/tjbdwanghaibo/roost-core/`。

## 进程与装配

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| App 与 Mod 生命周期 | 一个二进制声明多个服务类型，按 Mod 依赖排序启动，停机分三步：发起、等排空、释放 | `roost project new` 生成 bootstrap；`roost add service <name>`、`roost add mod <name> -service <svc>`（或 `roost.yaml` 的 `services.<svc>.mods`）；业务写在 `internal/service/<svc>/service.go` 的 `Init` / `Shutdown`；包 `framework/app` | 正式。依赖按 Mod 名声明，不按能力名；整个停机只有 `shutdown.total_timeout` 一个预算窗口 | [App 生命周期](guide/01-app-lifecycle.md)、[Wiring](guide/13-wiring.md) |
| 可用的 Wiring Mod | lock、ops、statslog、configdata、etcd、redis、mongo、nats、syncbus、remote_entity、remote_mirror、dataengine、manager、nest、heartbeat、saga、web | `roost add mod <name> -service <svc>`；加 nest 或 saga 时自动补齐 dataengine、mongo、nats；包 `wiring/<mod>` | 正式。remote_mirror 与 remote_entity 互斥 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)（Wiring Mod 自动装配）、[Wiring](guide/13-wiring.md) |
| 能力注册表 Registry | 进程内按名字取接口，本地实现和远端客户端满足同一接口 | `app.Lookup[T](registry, name)`；能力名定义在 `wiring/mods` | 正式。只从本实例的 Registry 取，不要拿别的 App 的全局对象代替 | [总览](guide/00-overview.md)（分层） |
| 停机先关外部输入 | 外部输入在它依赖的 Mod 停止之前就关闭准入并排空。之后到达的请求得到确定的“没执行、可重试” | 实现 `app.IngressCloser`，或在 `Service.Init` 里调 `app.AddIngress(registry, name, closer)`；总线、ops 管理端点、effect 和 saga 步骤消费者已经自动接上 | 正式。业务直接用 JetStream 订阅建的消费者不会自动登记 | [App 生命周期](guide/01-app-lifecycle.md)（停机第一步：关外部输入） |
| 单实例锁与 fail-stop | 同一个“服务类型 + sid”同一时刻只有一个进程。失去锁就停机，不带病服务 | 配置段 `singleton`（带 DataEngine 的服务要求 `singleton.enabled: true`）；存活查询用 `app.SingletonLiveness` | 正式。活性只回答是否持有进程锁，不反映业务是否健康；后端短暂断开能扛多久见文档 | [App 生命周期](guide/01-app-lifecycle.md)（运行与失败） |
| 进程配置：声明、检查、叠加 | 键、类型、默认值声明一次，启动、`--check-config`、doctor、生成器共用；可以拆成多个文件叠加 | Mod / Service 的 ConfigSchema 结构体和 tag；`roost config check --service <name>` 或 `--all`；入口文件里写 `config.includes` | 正式。未声明的键和非法值直接拒绝；include 只支持一层 | [配置](guide/07-config.md)、[命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)（配置格式和生产门禁） |
| 配置表与热更 | 强类型业务表，整份快照原子发布，每次加载和重载都检查表规则 | `roost add table <name>`（Go metadata + CSV）或 cfggen（YAML schema）；Mod `configdata`；ops 命令 `configdata.reload`、`configdata.rollback`、`configdata.status` | 正式。重载只读 JSON，改了 CSV 要先 `roost generate`；回滚只保留一级；排队中的消息沿用进入队列时那一版配置 | [配置](guide/07-config.md)（运行中重载）、[cfggen meta](../../codegen/docs/CFGGEN_META.zh-CN.md) |
| 代码热补丁 | 用 Go plugin 加载补丁包，替换登记过的补丁点，可以回退 | 包 `framework/hotcode`；运维命令 `hotcode.list`、`hotcode.revert`、`hotcode.load_plugin` | 正式。只在 darwin、linux、freebsd 上能加载插件，受目标平台和工具链约束 | [配置实现篇](impl/07-config.md)（hotcode） |
| 观测与运维面 | 健康 / 就绪探针、指标导出、管理命令入口、周期统计 | Mod `ops`（`/healthz`、`/readyz`、`/metrics`、`/admin/execute`）和 `statslog`；业务指标直接调 `infra/observe/metrics` 的包级函数 | 正式。指标 label 只放有界枚举；`/readyz` 在 Degraded 时仍算就绪 | [观测](guide/11-observability.md)、[指标清单](OBSERVABILITY.md) |
| GM / 运维命令 | 业务命令登记进 App 的 admin 命令表，经 ops 的 HTTP 端点执行，带 token 和审计日志 | 命令表 `app.ModAdmin`（包 `infra/observe/admin`）；配置 `ops.admin_enabled`；框架自带 `entity.kick`、`entity.unload`、`configdata.*`、`remote_entity.empty_claims` | 正式。没有人工审批流程；要改档就写业务自己的 GM handler | [观测](guide/11-observability.md)（管理与安全）、[demo 演练](../../demo/WALKTHROUGH.md)（GM 运维面） |
| 业务 HTTP 路由 | 类型化的 HTTP 路由，支持 JSON / raw、gzip、错误映射，用于支付回调、运营后台 | `roost add webroute <name>`，标记 `//roost:web`；Mod `web`；服务 `Init` 里调 `kitweb.RegisterRoutes(registry, &web.Service{})` | 正式。web Mod 不做鉴权；绑非回环地址要显式写 `web.allow_public_addr: true` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)（webroute） |
| 错误码 | 全工程唯一的错误码，生成时查重并导出 CSV | `roost add errcode <name>`；`errcode.Define(code, name, message)`；编号空间在 `roost.yaml` 的 `ids.errcode` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)（errcode） |
| 部署生成物 | Shell / systemd、Docker、Kubernetes 三套部署基线和 CI 工作流 | `roost project sync` 生成；`make cicd-check`、`make deploy-shell`、`make deploy-docker`、`make deploy-k8s` | 正式（生成的基线）。带 WAL 的服务用 StatefulSet 和独占卷 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)（生产部署生成物）、[CI/CD](../../codegen/docs/CI_CD_IMPLEMENTATION.zh-CN.md) |
| 本地开发依赖 | 一条命令起 Mongo 副本集、NATS、Redis，然后运行服务 | 生成工程的 `make dev-up`、`make run SERVICE=game` | 正式（开发用） | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)（启动和本地依赖） |

## 状态与事务

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| Entity / Component / DAO | Entity 是锁和生命周期的边界，Component 写玩法方法，DAO 是事务里可以回滚的状态 | `roost add entity <name>`、`roost add component <name> --entity <owner>`、`roost add dao <name> --entity <owner>`；标记 `//roost:entity`、`//roost:dao` | 正式。持久字段只能经生成的 setter 修改；每个生成字段都要写稳定的 `store` 键 | [Nest 与实体](guide/02-nest-entity.md)、[tag 手册](../../codegen/docs/TAGS.zh-CN.md) |
| DAO 字段意图 | 每个字段声明落不落库、同不同步，以及 map 用哪种实现 | 字段 tag `dao:"persist,sync"`、`nopersist`、`nosync`、`map=fast`、`map=sharded`；只在内存的 DAO 写 `//roost:dao nocoll` | 正式。嵌套 struct / map / list 的子字段变化按路径同步和落库 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)（DAO 生成器）、[递归增量持久化](DATAENGINE-INCREMENTAL-PERSISTENCE.md) |
| Nest handler 事务 | 一条消息在声明的实体锁下执行，失败按声明回滚，成功按持久级别提交 | `roost add handler <name> --entity <E> --component <C>`；标记 `//roost:nest rollback=… durability=…`；调用方用生成的 Sender | 正式。业务 worker 里不要同步等网络、磁盘、数据库或另一个 Nest 请求，也不要自己开 goroutine 访问实体 | [Nest 与实体](guide/02-nest-entity.md)（执行模型）、[执行模型](RUNTIME_EXECUTION_MODEL.md) |
| 持久级别 | memory / async / strict / pipelined 四档，决定回复前要等到哪一步 | `//roost:nest` 的 `durability=` | 正式。strict 等 WAL fsync，但不等 Mongo 投影；memory 不能改持久字段 | [Nest 与实体](guide/02-nest-entity.md)（提交与回复）、[Pipelined 提交](NEST_PIPELINED_COMMIT.md) |
| 回滚 | 失败的事务把 DAO 恢复到事务开始前 | `//roost:nest` 的 `rollback=state` 或 `undo`；状态都放在 DAO 里，组件不另存需要回滚的状态 | 正式。Skill Runtime 和 actionflow runner 不在回滚范围内 | [Nest 与实体](guide/02-nest-entity.md)（事务与回滚）、[事务与 WAL](NEST_TRANSACTION_WAL.md) |
| 回复错误判别 | 用一张表判断一次失败“是否可能已提交、能否重试” | 对生成 Sender 的返回值，按表用 `errors.Is` 判断 | 正式。结果未知时不要盲目重试，按业务幂等键核对 | [Nest 与实体](guide/02-nest-entity.md)（回复错误判别） |
| 提交后动作 | 只在事务提交后执行的回调，用于推送、通知、组同步的成员变化 | `if !nest.AfterCommit(fn) { fn() }` | 正式。回调里不能再派发 Nest 消息，也不做 I/O | [Nest 与实体](guide/02-nest-entity.md)（事务与回滚） |
| 多实体事务与锁序 | 一条消息锁多个实体，一起提交或一起回滚，用于转账、交易、组队领奖 | handler 开头写多个 Entity 参数，或用 `target=` / `targets=`；锁档用 marker 的 `category=`（`entity.EntityCategoryWorld`、`PlayerScoped`、`Player`、`Other`） | 正式。只能访问声明过的目标，按锁档和 ID 顺序取锁；handler 里发同步 Nest 请求会被拒绝 | [Nest 与实体](guide/02-nest-entity.md)（锁与实体）、[demo 演练](../../demo/WALKTHROUGH.md)（实体锁档与跨实体事务） |
| 查询后续行（Await） | handler 里发起外部查询，结果回来后在实体锁下继续。查询之后才知道的新目标会重新准入 | `framework/nest` 的 Await 和 `WithResumeTargets` | 正式 | [三池与 Await](NEST-AWAIT.md) |
| 三池调度 | short、long 两个业务池加一个 io 池，按实体 kind 把长短业务分开 | entity marker 的 `businessPool=short` 或 `long`；容量键 `nest.short.queue_capacity` | 正式。short 池里不要阻塞等待 | [三池与 Await](NEST-AWAIT.md)（三种执行资源） |
| 实体生命周期 | 登录加载、首次创建、销毁、删档 | `roost generate` 在每个实体包产出 `lifecycle_gen.go`（`<entity>.LifecycleFromRegistry`，提供 Get / Create / GetOrCreate / Destroy，实现在 core 的 `wiring/entitylifecycle`）；登录端点用 `roost add endpoint <name> --handler <domain> --lifecycle <Entity>` | 正式。删档后同一 ID 不能重建；直接调 Create 必须用新发的 ID | [Nest 与实体](guide/02-nest-entity.md)（锁与实体） |
| 冷加载 | 访问不在内存的实体时，由 io 池从库里加载；上线后新增的 DAO 按初值补空 | 自动；不要在 getter 里做 I/O | 正式。旧 schema 和更新的 schema 都会被拒绝加载 | [DataEngine](guide/03-dataengine.md)（冷加载与 schema） |
| 实体归属服务 | 声明某类实体只由一个服务写，别的服务经 RPC 写 | marker `//roost:entity service=<服务名>`，改完先 `roost project sync` 再 `roost generate` | 正式。不声明时，任何带 Nest 的服务都能写 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)（6.w 实体归属服务） |
| 伴生实体 | 把一块业务数据（背包、活动）拆成独立 Entity，又随主实体一起创建、加载、删除；handler 里按类型直取 | 优先在父 DAO 字段上写 `entity:"companion"` 或 `entity:"companion,remote=managed"`，`roost generate` 自动装配；手写实体用 marker `companionOf=<主实体>`；handler 里 `entity.GetCompanion[*<包>.<类型>]()` | 正式。伴生沿用主实体的 UniqueID、Kind 不同；Kind 记在 `db/companion_manifest.json`，要提交；声明的关系不能手工 Attach / Detach，也不能单独删档；`ownership=shared` 不参加 | [DAO 声明的伴生](DAO-ENTITY-RELATIONS.md)、[Entity 伴生](ENTITY-COMPANIONS.md) |
| 单实体运维 | 踢下线；把一个实体从内存卸载，之后按库里的数据重载 | ops 命令 `entity.kick`、`entity.unload` | 正式。只能踢线和重载，不能用来改档；运行中不要直接改权威集合 | [DataEngine](guide/03-dataengine.md)（单实体运维命令） |

## 持久化

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| DataEngine 持久链路 | 唯一的正式持久链路：DAO 变更 → 提交记录 → WAL → 投影 → Mongo → outbox | Mod `dataengine`（`wiring/dataengine`）；业务不直接写库 | 正式。MongoDB 必须是副本集；最低版本和检查工具 `cmd/mongocheck` 见文档 | [DataEngine](guide/03-dataengine.md)（含“DataEngine 对 MongoDB 的最低要求”） |
| WAL 与崩溃恢复 | 提交先写本机 WAL，重启后从未确认处重放，重放是幂等的 | 自动；目录键 `dataengine.wal.dir`；只读分析工具 `cmd/walinspect` | 正式。一个 WAL 目录只能有一个持有者；不支持跨机热迁移 WAL | [DataEngine](guide/03-dataengine.md)（WAL 格式与恢复）、[事务与 WAL](NEST_TRANSACTION_WAL.md) |
| 投影 | WAL 记录按实体保序、并行写入 Mongo | 自动；配置段 `dataengine.projection` | 正式。要等数据落库，用明确的 Flush 或投影等待，strict 成功不代表已经落库；投影冲突会让进程 fail-stop | [DataEngine](guide/03-dataengine.md)（投影与幂等） |
| 增量持久化 | 只写变化的字段路径，嵌套 struct / map / list 逐路径 `$set` / `$unset` | 自动，由生成的 setter 驱动 | 正式。哪些情况会整体替换见文档 | [递归增量持久化](DATAENGINE-INCREMENTAL-PERSISTENCE.md) |
| effect（事务性 outbox） | 事务里发出的事件和实体修改写进同一条 WAL 记录，提交后可靠地送到消费者 | `roost add effect <topic> -consumer <service>`；handler 里调生成的 `Emit<Topic>(key, event)`；消费端用 `kitdataengine.SubscribeEffects` | 正式。reliable 至少投递一次，按 EffectID 至多生效一次；`-delivery best_effort` 至多投递一次；同一个 Key 有序 | [DataEngine](guide/03-dataengine.md)（投影与幂等）、[demo 演练](../../demo/WALKTHROUGH.md)（事件链：升级 → 奖励邮件） |
| 逻辑库名与分库 | DAO 写逻辑库名，物理库由部署映射；可以按 sid 分库 | `//roost:dao coll=<集合> db=<逻辑库> dbscope=sid` 或 `global`；配置 `dataengine.databases` 或 `kitdataengine.WithDatabaseResolver` | 正式。改映射等于搬数据，要先排空 WAL | [DataEngine](guide/03-dataengine.md)（投影与幂等）、[Player 迁移](PLAYER-MIGRATION.md)（改 DAO 库名映射） |
| store 键 | 字段在库里的稳定键，和 Go 字段名分开 | 字段 tag `store:"<键>"`，推荐用数字短键 | 正式。改键等于改数据格式，要提升 schema 并离线迁移 | [tag 手册](../../codegen/docs/TAGS.zh-CN.md)（DAO：持久、客户端同步与服务端视图） |
| schema 版本 | 运行时只认当前 schema，读到旧版或更新的版本都拒绝 | `//roost:dao … schema=<N>` | 正式。没有自动迁移，也没有在线双读 | [schema 变更手册](SCHEMA-MIGRATION.md)（现行规则） |
| schema 离线迁移示例 | 停写 → 备份 → 转换 → 校验 → 切换 → 回退的执行器和命令行 | game-demo 的 `db/migrations/` 和 `cmd/schemamigrate`；公共件 `infra/storage/migration` | 参考实现（demo）。`roost add migration` 骨架还没有实现 | [schema 变更手册](SCHEMA-MIGRATION.md)、[demo 演练](../../demo/WALKTHROUGH.md)（持久 schema） |
| 按 sid 搬机 | 把一个 game sid 连同数据搬到另一台机器的参考流程和检查工具 | 按流程文档操作；game-demo 的 `cmd/sidmove` | 参考实现（demo）。以已落库的数据为准；单个玩家改绑服务器用 rehome 模块，走断线重连，不做热迁移 | [Player 迁移](PLAYER-MIGRATION.md) |
| 合服（别名合服） | 把服 A 并入服 B：account 记录别名，数据按清单离线迁移 | `wiring/sidmerge`；`service/account` 的 `MergeServer`；game-demo 的 `cmd/sidmerge`、`cmd/accountctl merge-server` | 正式（工具与流程）。持久总线消息只列清单，不检查积压；saga 必须全部到终态 | [Player 迁移](PLAYER-MIGRATION.md)（合服：把服 A 并入服 B） |

## 同步

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| 自身视图 self_sync | 玩家收到自己 Player 的状态变化（金币、道具），首帧全量，之后增量 | `roost.yaml` 里写 `access.player.self_sync: true`（需要 tcp 传输），然后 `roost project sync`；字段写 `dao:"persist,sync"`；包 `wiring/selfsync` | 正式。跟不上就断开，重连后从全量开始；一个 Nest 只有一个 EntitySync 观察者 | [Sync](guide/04-sync.md)（玩家只看自己：自身视图）、[玩家接入](PLAYER-ACCESS.md)（玩家看自己的状态） |
| 组同步 sync_groups | 把房间、队伍的状态推给成员，和自身视图共用一条连接 | `roost.yaml` 的 `access.player.sync_groups: [<实体包名>]`（需要 self_sync）；handler 里调 `SyncGroup.Join`、`Leave`、`Disband` | 正式。成员关系不持久，进程重启后要在重连的 handler 里重新 Join | [Sync](guide/04-sync.md)（房间、队伍按组同步）、[Entity Sync](ENTITY_SYNC.md)（按组同步） |
| Interest 视野 | 把“谁看见谁”归并成订阅。空间视野是视点加半径，关系视野是联盟、队伍这类显式集合；玩家和视野多对多 | `framework/sync/entitysync/policy` 的 `Interest`：`DefineSpatialView`、`DefineRelationView`、`AttachView`；手写接线，没有生成器命令 | 正式。默认的同步应用模式下每个玩家最多 9 个视野，需要更多就改用异步应用；视野变化由业务在提交之后调用 | [Sync](guide/04-sync.md)（谁看见谁：视野） |
| AOI / Block AOI | AOI 按距离处理进入、离开和分档；Block AOI 按块处理多块可见，并行计算观察者 | `policy.AOI`；Block AOI 用手写的空间组件，不需要代码生成 | 正式。容量和性能的测量范围见文档 | [Block AOI](INTEREST-BLOCK-AOI.md)、[性能报告](../performance/GATE-AOI.md) |
| 同步视图与 LOD | 同一实体对不同观察者下发不同的字段集（本人 / 附近 / 队友 / 远处）；按距离档和拉远层切换视图 | 实体的 packer 按 DAO 字段名声明视图（`dataengine.NewSyncViewSet`）；`InterestConfig` 的 `ViewSets`、`BandLayer`；`AOIConfig.LODs`；优先级用 `entity.MergeSyncViewPriorities` | 正式。可见性由业务层声明，框架不认识具体字段；缺少声明的视图在构造时被拒绝 | [demo](../../demo/README.md)（同步视图：谁看见哪些字段）、[Sync](guide/04-sync.md)（谁看见谁：视野） |
| on_change 与 periodic | 提交后汇总变化立即发送，或按周期合并发送；可以设合批窗口；不同实体类型可以用不同节奏 | 配置 `sync.entity.mode`、`interval`、`on_change_batch_window`；`entitysync.ManagerConfig.TypeSchedules` | 正式。on_change 在提交后汇总发送，不是每个 setter 都发包；首次全量、恢复和 remove 走即时路径 | [Sync](guide/04-sync.md)（periodic 与 on_change）、[Entity Sync](ENTITY_SYNC.md)（按实体类型的同步节奏） |
| DAO 的 PB 增量同步 | DAO 的同步字段编码成 Protobuf，增量只带变化的部分；客户端按命名空间和视图键注册解码器 | 自动，生成器产出同步 PB 和 packer；客户端用 `EntityViews.RegisterDao`（C#）、`register_dao`（C++） | 正式。线格式是帧协议 2 / 信封 v3，和更早的客户端不兼容，服务端和客户端要一起升级 | [DAO 同步](DAO-SYNC-PROTOBUF.md)、[Entity Sync](ENTITY_SYNC.md)（线格式） |
| 按命名空间分开计 | 一类对象（比如地形块）有自己的持有上限和快照预算，不占玩家、怪物的额度 | `entitysync.ManagerConfig.Namespaces` | 正式 | [Entity Sync](ENTITY_SYNC.md)（按命名空间分开计） |
| 超额降级 | 会话持有的对象超过上限时，暂缓多出来的对象，不关闭会话 | 自动；上限 `Limits.MaxObjects` | 正式。超额部分不保证立即可见 | [Entity Sync](ENTITY_SYNC.md)（超额降级） |
| 背压与慢消费者 | 出站有界；一条连接收不下就断开，重连后全量或追帧 | 自动；嵌入 TCP 的配置段 `player_access.tcp` | 正式。Push 返回成功只表示本地已接纳 | [Sync](guide/04-sync.md)（背压与恢复）、[Gate](GATEWAY.md)（慢消费者） |
| Lockstep 帧同步 | 服务器收集输入、按帧广播、保留历史；落后的会话追帧或收快照恢复；检测 hash 分歧 | `framework/sync/lockstep` 的 `Match`（`MatchConfig.Recovery`）；经 player TCP 或独立 Gate 发送 | 正式。跨引擎确定性由业务自己保证；独立 Gate 下慢链路传大快照的问题见文末限制 | [Sync](guide/04-sync.md)（Lockstep）、[MOBA 手册](MOBA-INTEGRATION.md) |
| SyncBus 服务间广播 | 服务之间发布、订阅带版本的状态消息 | Mod `syncbus`（`wiring/syncbus`，依赖 nats）；配置段 `syncbus` | 正式。消息可能丢；要最终一致，业务自己做版本缺口检测和快照对账 | [Sync](guide/04-sync.md)（SyncBus 的定位与丢失兜底） |
| 在线广播（PB push） | 向指定玩家、某个 Game 的在线连接或全部在线连接推一条 PB 消息 | `infra/network/gateway` 的 `BroadcastSender`；嵌入 TCP 的 `PushPlayer` / `PushSession` | 正式。Game 只能广播给自己拥有的连接；统计按连接计，不是精确的在线人数 | [Gate](GATEWAY.md)（Sync、Lockstep 与广播） |
| Chunk 同步 | 按区域聚合的版本化基线和增量，用于物理对象这类高频状态 | `framework/sync/chunksync` | 正式（随可选的物理后端使用） | [Chunk 与物理](CHUNK-PHYSICS.md) |

## 跨进程

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| Remote 托管实体 | 多个进程共用的实体（公会、联盟、队伍）有唯一的写入负责人和版本 | marker 写 `category=entity.EntityCategoryRemote remote=managed`，嵌入 `*entity.RemoteEntityBase`，服务装 Mod `remote_entity` | 正式。独占 owner 写入不取写许可；共享模式每次写都取分布式锁；容量数字见[性能报告](../performance/README.md) | [Remote 与 Mirror](guide/05-remote-mirror.md)、[Remote 协议](REMOTE_ENTITY.md) |
| Mirror 只读快照 | 非 owner 进程读共享实体的快照；Player handler 可以带一个 Remote 引用做只读访问 | 标记 `//roost:mirror`；只读进程装 Mod `remote_mirror`；handler 请求里加带 `remote` tag 的 `RemoteViewRef` 字段 | 正式。读到的是快照，不保证线性一致；`snapshots=none` 的 kind 不能被 Mirror 读 | [Remote 与 Mirror](guide/05-remote-mirror.md)（普通 Entity 写入 + Remote View 读取） |
| DAO 字段视图（remoteview） | 从 DAO 字段生成只读的跨服视图，普通本地 Entity、伴生和 Remote 实体都能发布，别的进程经 Mirror 读 | DAO 字段 tag `remoteview:"public,member"`，`roost generate` 生成 Snapshot 类型与解码器，并按声明给服务推导 `remote_mirror` / `remote_entity` | 正式。只有相关字段变化才发布；本地实体经 WAL 和 outbox 发布，managed 随 Remote 提交发布；视图名不是权限系统 | [Remote 与 Mirror](guide/05-remote-mirror.md)（从 DAO 字段生成 Snapshot）、[tag 手册](../../codegen/docs/TAGS.zh-CN.md) |
| 路由 RPC 与实体归属 | 对已有实体的 RPC 自动发往它的 owner 进程，owner 变了就改投重试 | 方法标 `//roost:rpc route`；归属服务用 `wiring/remoteentity.WithRouteKinds(...)`，别的服务用 `WithForeignKinds(...)`；骨架 `roost add rpc <name> -service <svc> -entity-service` | 正式。同一实体的请求逐个处理；路由登记的边界见文末限制 | [Service](guide/09-services.md)（路由 RPC 与改投）、[Remote 协议](REMOTE_ENTITY.md)（路由登记） |
| 普通 Bus RPC | 工程自己的跨进程服务：接口手写，传输和装配两半由生成器产出 | `roost add rpc <name> -service <svc>`；调用方在 `roost.yaml` 写 `services.<caller>.uses_rpcs: [<name>]` 后 `roost project sync` | 正式。调用方不传期限时，接收端自己限时；回复用 `servicerpc.Classify` 分类 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)（6.x 本工程自己的跨进程服务）、[命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)（servicerpc） |
| Saga 长事务 | 跨实体、跨服务的多步流程，失败时按倒序补偿；可以按业务键查结果 | `roost add saga <name> -service <svc> -steps a,b -native a,b -entity <E> -component <C>`；服务 `Init` 里调 `StartSteps`；handler 里调 `EmitStart` | 正式。各步分别提交，不提供跨服务 ACID，也不是瞬时原子交易；依赖 NATS JetStream；补偿可能需要人工介入；业务键只在保留期内唯一 | [Saga](guide/06-saga.md)、[Saga 契约](SAGA.md) |
| Saga 步骤按 sid 确切路由 | 只能在某个 sid 上执行的步骤（改玩家实体的原生步骤）直接投给那个 sid 的进程。属主发现玩家不属于本服或正在换服时，把步骤退回协调器，退回不算重试 | `roost add saga <name> ... -routed <step>`；启动时设 `StartRequest.Route = saga.SidRoute(sid)`，并且必须带截止时间 `DeadlineAt`；步骤登记时加 `WithSidRoute()`，属主用 `WithAdmit` 核对，返回 `BounceStep` / `RejectStep` | 正式。一笔 saga 只有一个路由地址，两个不同服的玩家互相修改的 saga 表达不了；补偿方向没有截止时间，会一直等到属主收下；每个 sid 每条流多一组 durable；没有路由键的消息直接拒绝 | [Saga 契约](SAGA.md)（按 sid 确切路由） |
| effect 跨服务通知 | 一个服务在事务里发事件，另一个服务可靠消费（比如升级后发邮件） | 见“持久化”一节的 effect；用 `-consumer` 选消费服务 | 正式 | [DataEngine](guide/03-dataengine.md)（投影与幂等） |
| 服务发现 | 进程登记和查找，给 Gate / Game 和托管服务用 | Mod `etcd`（`wiring/etcd`） | 正式。发现结果只是候选，身份由单实例锁核对 | [Gate](GATEWAY.md)（正式接入方式） |

## 时间

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| 业务时钟 | 业务时间和系统时间分开；一条消息里业务时间只冻结一次；可以整体偏移，供测试用 | handler 约定参数 `nowUnix` / `nowUnixMilli`，由生成的分发包装填入，Sender 不带时间；Nest 之外用 `app.BusinessClock(registry)`；配置 `time.logic_offset` | 正式。生产环境偏移必须是 0；运行中业务时间不能倒退 | [时间](guide/10-time.md)（业务时间一律取自 ctx） |
| 业务日与时区 | “哪一天”按部署配置的业务时区和每日重置时刻计算 | `app.BusinessCalendar(registry)`，或 `clock.BusinessDay(t)`、`clock.NextDayStart(t)`；配置 `time.business_timezone`、`time.business_day_start` | 正式。这两个键各服务必须相同；每日重置推荐用惰性重置 | [时间](guide/10-time.md)（业务时区与业务日） |
| 实体持久定时器 | 到点时在实体自己的 Nest 锁里触发，随实体落库，重启不丢 | `roost add timer --entity <Entity>`；类型和回调写在 `game/entities/<entity>/<component>_handlers.go` | 正式。离线实体不会准点触发，加载后只补触发一次，需要补算的由业务按 `Fire` 处理；Remote 托管实体和 noPersist 实体不支持 | [时间](guide/10-time.md)（按实体的持久定时器） |
| 实体心跳 | 在线时周期推进（回复、冷却、逻辑帧），在实体自己的锁里执行 | `roost add heartbeat --entity <Entity>`；登记写在 `heartbeat_beats.go` | 正式。周期只有 50ms～60s 的十个档位；不持久、不追帧，回调按 `Beat.Elapsed` 推进 | [时间](guide/10-time.md)（实体心跳） |
| 行为与 actionflow | 控制实体行为的逻辑都经过“动作”，支持取代、冲突、冻结 | `roost add behavior --entity <Entity>`（实体还没有心跳宿主时一并加上） | 正式。runner 不随事务回滚，所以发起动作放在 handler 的最后一步 | [时间](guide/10-time.md)（行为控制） |
| AI | 策略驱动的 AI，挂在行为组件的心跳上 | `roost add behavior --entity <Entity> --ai` | 正式。没有观察者时暂停 AI 还只有设计 | [时间](guide/10-time.md)（行为控制） |
| 移动 | 位置、朝向、路径或跟随，由心跳推进，接入 AOI | 包 `gameplay/movement`（`MapBasic`、`Move`）；手写接线，参考 game-demo 的 `game/actor` | 正式 | [时间](guide/10-time.md)（移动与动作） |
| 场景时间域 | 一个场景内的倍速、慢放、时停 | `roost add timedomain --entity <Scene>` | 正式。只作用于单个场景，全局业务时间不变速 | [时间](guide/10-time.md)（场景时间域） |
| 通用 Scheduler | 由宿主驱动的定时调度器，同一期限的任务顺序确定 | 包 `infra/base/timer`；按实体定时用上面的实体定时器 | 正式。不提供独立事务，持久化由宿主负责 | [时间](guide/10-time.md)（Scheduler） |

## 接入与客户端

玩家怎么连进来、客户端用哪套 SDK，都在这一节。服务端先有协议边界，再选传输：嵌入 Game 的 TCP，或独立 Gate。两种手工接线都可以再开 WebSocket 或 Dual；生成器已为独立 Gate 提供 Dual 配置。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| 玩家协议边界 | 已认证玩家的协议注册表和类型化绑定，与传输无关 | `roost add access player --service <svc>` | 正式。access 名只支持 player | [玩家协议教程](PLAYER-ACCESS.md) |
| 协议与消息号 | 从 Go 定义生成 Proto、PB、消息号、绑定和 Robot 协议表 | `roost add protocol <name> --group <g> --handler <domain>`；标记 `//roost:protocol`、`//roost:msg` | 正式。支持请求 / 响应、客户端 push、服务端通知 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 7 节 |
| 端点（协议 → Nest） | 把协议请求映射到生成的 Nest Sender。手写入口和自动转交分开 | `roost add endpoint <name> --handler <group>`，可加 `--protocol`、`--nest-handler`、`--target`、`--lifecycle`。controller 分组文件 `game/controllers/<group>.go` 由协议存根和 endpoint 按需新建 | 正式。玩家身份只取自已认证的连接，业务时间不从请求里取 | [玩家协议教程](PLAYER-ACCESS.md)第 3 节 |
| 嵌入 player TCP | Game 进程内的有界 TCP 接入：帧协议、连接上限、防重放、有界出站 | `roost add transport tcp`；实现 `internal/access/player/tcp/auth.go` 后执行 `roost config enable player-tcp` | 正式。`auth.go` 默认拒绝，生产鉴权要自己实现 | [player TCP](../../codegen/docs/PLAYER_ACCESS_TCP.zh-CN.md) |
| 独立 Gate | 客户端连 Gate，Gate 经 NATS 转发到 Game。PB、Sync、Lockstep 和广播都经过它 | `roost add gate` 生成 Gate 服务、game 一侧的 Game Ingress 接线和配置，参数固定。手写接线时，Gate 进程装 `wiring/gate.NewGateMod(options)`，Game 装生成的 `player/tcp.NewIngressMod(options)` | 正式。信任边界是内网加 Gate 的客户端鉴权 | [Gate](GATEWAY.md)、[Gate 实现契约](GATEWAY-IMPLEMENTATION.md) |
| WebSocket 接入 | 玩家接入层（嵌入 TCP 或独立 Gate）另开一个 WebSocket 监听，每条二进制消息装一个 RS v2 帧。握手、票据、路由、出站预算和 TCP 相同 | 服务端：`roost add transport websocket`，配置里写了 `player_access.{tcp,gate}.websocket.addr` 才开监听；手工接线用 `gateway.TCPConfig.WebSocket`。客户端：C# `Roost.Client` 设 `ConnectionOptions.WebSocketUrl`；Unity WebGL 经 Unity 包的 `RoostPlatform.Configure` 打开 `PumpDriven`，并换成包里的浏览器桥接；浏览器用 TS `@roost/client/gate`。C++ 只连 TCP | 正式。Origin 白名单为空时同源也拒绝。TLS 由前置负载均衡终结。放在七层负载均衡后面时，写了 `websocket.trusted_proxies` 才按 `X-Forwarded-For` 里的客户端地址计数，不写就把负载均衡当成一个 IP 计数 | [Gate](GATEWAY.md)第 6 节、[客户端手册](../../client/README.md)“C# 经 WebSocket 连玩家接入” |
| Gate 双链路 | 同一个传输 Session 支持 TCP-only、KCP/UDP-only、Hybrid；Hybrid 小消息默认 UDP、≥16KiB 的写入优先 TCP，UDP 故障后原 TCP 续传，不触发业务断线 | `player_access.gate.dual`；native/C# 选择模式并固定服务端公钥；Robot `PlayerDualType` | 已实现并完成 macOS loopback 与 race 验证；不跨 Gate/进程恢复，移动端/Linux 真机与生产弱网容量未验收 | [双链路传输](GATE-DUAL-TRANSPORT.md) |
| KCP / UDP / QUIC | 生成这三种传输的装配函数 | `roost.yaml` 的 `features` 加 `nettransport-kcp`、`nettransport-udp`、`nettransport-quic`，再执行 `roost project sync` | 正式，只到通用装配函数；这些低层插件的监听、握手鉴权、Session 绑定由宿主自己写。上面的 Gate Dual 是另一条已接好玩家会话的正式入口 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 16 节、[MOBA 手册](MOBA-INTEGRATION.md) |
| 开房间 SDK（lobby + relay） | lobby 调用、relay 连接、心跳与重连、换 host（转交、候选、快照）。TS 另有 Web 端房主辅助 `WebHost` | Go `client/relay`，只连 TCP。C# `client/dotnet/Roost.Client.Relay`，TCP 或 WebSocket，Unity WebGL 上打开 `PumpDriven`。TS `@roost/client/relay` 与 `@roost/client/web`（`client/ts`，浏览器 WebSocket） | 正式 | [客户端手册](../../client/README.md)“开房间 SDK” |
| 配置表导出给客户端 | 同一份 `configs/schema` + `configs/table` 产出客户端的 JSON、C# 读取代码和数据版本号。C# 加载时核对哈希和表规则。支持字段 / 表按端分组、竖排键值表、index、`#` 注释行 | `roost.yaml` 写 `client_export.config`；只要配置、不要协议时加 `client_export.protocol: false`。客户端执行 `roost client sync --config-code-to … --config-data-to …` | 正式。schema 包以外的具名类型、底层不是标量的具名类型都不支持。parser 字段在客户端是字符串。数据版本只记录，运行时不核对 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 2.2 节 |
| TS 客户端 SDK（网页连 game） | 浏览器经 WebSocket 连玩家接入（嵌入 TCP 或独立 Gate）：带连接代号的握手、心跳、超时、自动重连、请求 / 应答、推送、校时。用 protobuf-es 收发业务 PB。服务端导出 TS 协议（`*_pb.ts`、消息号、错误码） | `client/ts` 的 `@roost/client/gate`、`@roost/client/protobuf`。不发布到 npm，用 `npm pack` 或 `file:` 引用。服务端在 `client_export.languages` 加 `ts`，需要 protoc 31.1 和 protoc-gen-es 2.17.0，开发机装 node 22 以上。客户端执行 `roost client sync --lang ts` | 正式。还没有自身视图同步、配置表的 TS 读取、Lockstep 和小游戏传输 | [client/ts](../../client/ts/README.md)、[客户端手册](../../client/README.md)“TS 经 WebSocket 连玩家接入” |
| C# 客户端 SDK 与 Unity 适配 | 连玩家接入走 TCP、WebSocket 或依赖原生插件的 Dual；请求关联、EntitySync 接收、Lockstep、地形 SDK。Unity 主线程适配，缺省走托管路线，原生路线可选 | `client/dotnet/Roost.Client`、`client/unity` | 正式 | [客户端](../../client/README.md)、[网络体验](NETWORK-EXPERIENCE.md) |
| C++ 客户端 | C++17 网络核心与 C ABI，覆盖 PB、EntitySync、Lockstep、场景时间域 | `client/cpp` | 原 TCP 与 Dual TCP/KCP/Hybrid；无 TLS/WebSocket。Dual 有认证加密，目标平台实际运行边界见手册 | [native 手册](../../client/cpp/README.md) |
| 校时、插值与预测 | Gate 校时、客户端有界插值与输入预测、阶段诊断 | 客户端 `NetworkClock` 等，按业务显式启用 | 正式 | [网络体验](NETWORK-EXPERIENCE.md) |
| Robot | 走正式协议的机器人，用于功能验收、重连重试断言和负载 | 包 `robot`；`roost generate` 产出 `loadtest/protocol/registry_gen.go`；生成工程的 `cmd/robot` | 正式。没有业务 PB 就没有业务 Robot。默认的玩法验收用替身鉴权和替身提交器 | [Robot](ROBOT.md) |

## 通用玩法包

这些包都在 `gameplay/` 下，由拥有它的实体在自己的 Nest 锁内调用。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| skill 与 combat | 技能 JSON 定义编译成执行计划，Runtime 按 tick 推进，经 Host 接业务。`combat` 算战斗，`combatcomponent` 把战斗状态接到实体 | `roost add skill <name>` 生成 `game/modules/skills/<name>.json` 和编译目录；包 `gameplay/skill`，含 `combat`、`combatcomponent`、`skillsync`、`skillcompose` | 正式。Runtime 不在 Nest 回滚域内；跨平台确定性由业务保证 | [技能](guide/08-skill.md)、[技能专项手册](../skill/README.md)、[包 README](../../gameplay/skill/README.md) |
| attribute | 属性 ID、分层容器、派生公式与快照 | `roost add attribute <Profile>`，标记 `//roost:attribute`；包 `gameplay/attribute` | 正式。属性必须是整数 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 10 节、[demo 走读](../../demo/WALKTHROUGH.md)“属性层合成” |
| ai | 感知实体的 AI 策略边界、行为树与黑板 | `roost add behavior --entity <Entity> --ai`；包 `gameplay/ai` | 正式 | [时间](guide/10-time.md) 4C 节 |
| actionflow | 动作与任务的运行契约：动作组、取代、延后变更 | `roost add behavior --entity <Entity>`；包 `gameplay/actionflow` | 正式。由拥有它的实体串行调用，不引入第二个锁域 | [时间](guide/10-time.md) 4C 节 |
| movement | 实体在地图上的位置与移动 | 包 `gameplay/movement`，手写接线 | 正式 | [时间](guide/10-time.md) 4B 节 |
| heartbeat | 按实体的心跳驱动，是移动、行为、周期效果的底层 | `roost add heartbeat --entity <Entity>`；包 `gameplay/heartbeat`；Mod `heartbeat` | 正式。Remote 托管的实体只在拥有方跳；共享模式下不允许挂载 | [时间](guide/10-time.md) 4A 节 |
| state | 实体的状态位（定身、缴械、无敌等），按来源计数，可以作门控 | `roost add behavior --entity <Entity> --state` 生成 `states.go` 里的目录声明；Set / Gate 接线由业务写；包 `gameplay/state` | 正式。它只是状态位，不是状态机 | [demo 走读](../../demo/WALKTHROUGH.md)“怪物巡逻、定身与状态门控” |
| timedomain | 场景 / 房间级的时间域 | `roost add timedomain --entity <Scene>`；包 `gameplay/timedomain` | 正式 | [时间](guide/10-time.md) 4D 节 |
| level | 配置驱动的关卡组件：多阶段、事件 / 条件 / 动作、变量作用域 | 包 `gameplay/level`，手写装配，没有 add 命令。可运行的消费者见 `scripts/testdata/level` 和 `scripts/test-level-generated.sh` | 正式。有预算上限，没有容量承诺。示例动作是能力替身，不提供完整闯关或永久奖励 | [LevelComponent](LEVEL-COMPONENT.md) |
| cellworld | 固定网格分区，Cell / Ghost 与 Base Player 分工；共享写授权、故障恢复、死亡结算、稳定出生槽 | 包 `gameplay/cellworld`；`roost module add cellworld` 装配 Runtime；game-demo 配置 `scene.partition.enabled: true` | 正式，固定拓扑。一个进程一个 Cell，要求可信内网。没有动态拆格、一进程多 Cell、跨多个 Cell 的原子战斗结算 | [包 README](../../gameplay/cellworld/README.md)、[正式模块](../../modules/cellworld/README.md)、[性能报告](../performance/CELLWORLD.md) |
| terrain | 可编辑地形的底座：2.5D 高度场的块坐标、地形包读写、视图与整数定点查询、笔刷、行走判定 | 包 `gameplay/terrain`，纯逻辑，不依赖 Nest / DataEngine。块实体、编辑事务、同步和建筑在 game-demo 里 | 正式，只到底座。不支持洞穴和流体模拟 | [包 README](../../gameplay/terrain/README.md) |
| physics | 固定步长的原生物理模拟，以及已提交结果的交接 | 包 `gameplay/physics`、`infra/physics/physx`；构建加 `-tags physx` | 正式，可选后端。模拟器是物理状态的唯一权威；提交失败后停止，不回滚。平台与容量边界见文档 | [Chunk 与物理](CHUNK-PHYSICS.md) |

## 领域服务

这些服务都在 `service/` 下，接线在 `wiring/<领域>`。

表里前九个是**托管框架服务**：account、activity、chat、global、mail、match、platform、rank、session。用法是：

- 在 `roost.yaml` 写 `services.<name>.framework: <服务>`，声明由哪个进程托管它。
- 业务服务写 `services.<svc>.uses: [<服务>]`。
- 执行 `roost project sync`，在 `internal/service/<svc>/framework_clients_gen.go` 里得到类型化访问器。

`roost project new -template game` 缺省一个都不托管。`roost module add` 装的模块用到哪个，就在那次安装里声明哪个，`roost module plan` 会列出来。想一开始就托管，用 `-framework all`（全部九个）或 `-framework rank,chat` 这样列出几个。`-template game-demo` 托管全部九个。

托管服务的协作者（身份校验、投递、频道策略等）在 `services/<name>/collaborators.go`。它们默认全部拒绝，要项目自己实现。

这些服务的存储多数在 Redis，不走玩家 DAO 的 WAL。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| account | 渠道身份验证、会话令牌、选角与建角计划、别名合服 | `uses: [account]`；包 `service/account` | 正式。身份验证、玩家号分配、名字校验没有默认实现。一个账号在一个区服只有一个角色。一套 account 可以服务多个游戏，账号号按游戏分开 | [Service](guide/09-services.md)“关键业务边界”、[demo 走读](../../demo/WALKTHROUGH.md)“account 这一侧与 accountctl” |
| activity | 跨服活动协调：活动组、窗口、进度账本、带确认的结果投递 | `uses: [activity]`；包 `service/activity` | 正式。无法恢复的投递走人工管理流程收口 | [Service](guide/09-services.md)“关键业务边界”、[SLG 手册](SLG-INTEGRATION.md) |
| chat | 频道消息的发布、历史与保留 | `uses: [chat]`；包 `service/chat` | 正式。频道策略是协作者；系统消息只能凭服务端签发的令牌发 | [通用服务](../../wiring/SERVICES.md)、[demo 走读](../../demo/WALKTHROUGH.md)“game → chat 聊天” |
| directory | 全局名字目录：预留 → 提交 → 释放的两阶段占名 | 嵌入能力，不在九个托管服务里：`wiring/directory.NewMod(normalize, reporter)`，用 `app.Lookup[directory.Directory]` 取 | 正式。同一 owner 重复预留是幂等的，所以它不能当互斥锁用 | [Service](guide/09-services.md)“关键业务边界” |
| global | 静态的角色 / 区服路由绑定 | `uses: [global]`；包 `service/global` | 正式。global 本身不迁移 Player；单个玩家改绑由 account/rehome 流程负责 | [Service](guide/09-services.md)第 1 节 |
| mail | 邮件信封、邮箱、三段式领取。全服 / 单服 / 公会广播邮件在登录时拉取合并 | `uses: [mail]`；广播用 `mail.NewLazyBroadcast`，登录端点调 `PullBroadcasts` | 正式。广播缺省拒绝，要配置投递策略。未过期的全局邮件有条数上界 | [Service](guide/09-services.md) 1B 节、[demo 走读](../../demo/WALKTHROUGH.md)“邮件列表与领附件” |
| match | 排队、分组、原子成局、取消；按分区分键；弹性人数成局 | `uses: [match]`；包 `service/match` | 正式。已结束的记录只保留 `match.retention`（缺省 10 分钟）。没有存储原生的补位 | [Service](guide/09-services.md)“关键业务边界” |
| platform | 渠道边缘：凭证换会话，支付回调换恰好一次的发货 | `uses: [platform]`；包 `service/platform` | 正式。验签由接入方提供，它是必要条件但不充分。订单是只插入的持久记录 | [通用服务](../../wiring/SERVICES.md) |
| rank | 榜单提交与分页查询，带幂等 | `uses: [rank]`；包 `service/rank` | 正式 | [通用服务](../../wiring/SERVICES.md)、[demo 走读](../../demo/WALKTHROUGH.md)“排行榜” |
| session | 一次运行（副本、试炼）的记录：幂等进入，每个 owner 只有一个活动运行，资源恰好释放一次 | `uses: [session]`；资源释放由业务实现 `Releaser` 协作者 | 正式。它和网络连接、登录令牌、Sync 会话是不同的身份；不模拟场景或战斗 | [Service](guide/09-services.md) 1A 节、[demo 走读](../../demo/WALKTHROUGH.md)“game → session 副本” |
| lobby | 开房间场景的大厅：凭游戏账号 token 建房 / 列房 / 加入 / 离开 / 改状态；Redis 房间目录；选 relay、签房间令牌；记被踢名单、答复 relay 的验权 | 托管服务 `framework: lobby`，用 `roost add lobby` 或 `project new -template lobby`；包 `service/lobby` | 正式。直接面向客户端（HTTP），业务服务不能 `uses` 它。不需要 game 服务 | [LOBBY](LOBBY.md) |
| relay | 由房主的客户端做 host 的转发：只读帧头，分游戏 / 房间两种通道，有限额，换 host 与快照转存，每条连接向 lobby 验权 | 托管服务 `framework: relay`，用 `roost add relay`；包 `service/relay` | 正式。不解析载荷，不托管玩法逻辑。进程崩溃时房间丢失 | [RELAY](RELAY.md) |
| physicsroom | 固定 owner 的瞬态物理房间：创建、加入、输入、把帧提交到 Nest；支持多刚体角色（`Level.Rigs`），关节变化随帧增量同步 | `wiring/physicsroom.NewMod` 或 `NewEntityHostMod`，Game 侧 `NewClientMod`；构建加 `-tags physx` | 正式，可选。不在九个托管服务里。物理没有跨机接管 | [物理房间](PHYSICS-ROOM-SERVICE.md) |

## 生成器命令

CLI 入口是 `codegen/cmd/roost`。

生成的文件有两种所有者：

- 骨架文件归业务，只建一次。之后 `project sync` / `upgrade` 不会改写它。
- 带 `_gen` 的生成物由 `roost generate` 重写。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| `roost project new` | 创建完整工程 | `roost project new <name> -module <go-module>`，可加 `-services`、`-mods`、`-features`、`-template game`（可配 `-framework all` 或若干托管服务）或 `-template game-demo` | 正式。`-module` 必填。没有按玩法分的模板 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 3 节 |
| `roost project sync` / `diff` | 按 `roost.yaml` 同步受控文件；预览差异 | `roost project sync`、`roost project diff` | 正式。失败时回滚已写的文件 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 1.2 节 |
| `roost project doctor` | 诊断工程：配置键、跨服务一致性、漏接的消费者和协作者 | `roost project doctor`，可加 `--workflow first-business` 或 `--workflow player-tcp` | 正式 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 13 节 |
| `roost project next` | 按工程的真实文件算进度，只给当前一步 | `roost project next` | 正式。不替业务决定字段 | [新手练习册](../../codegen/docs/BEGINNER_WORKBOOK.zh-CN.md) |
| `roost project upgrade` / `deps` | 升级受控模板和 roost-core 依赖 | `roost project upgrade [--dry-run] [-core <version>]`、`roost project deps` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 1.3 节 |
| `roost generate` | 按依赖顺序跑全部生成器 | `roost generate`，可加 `--check`、`--changed`、`--dry-run`、`--force` | 正式。`--check` 用来做漂移检查 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 2 节 |
| `roost add service` | 新增一个业务服务 | `roost add service <name>` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 3 节 |
| `roost add mod` | 给服务装一个 Wiring Mod，自动补依赖 | `roost add mod <name> -service <svc>` | 正式 | 同上 |
| `roost add access` | 玩家协议边界 | `roost add access player --service <svc>` | 正式 | 同上 |
| `roost add transport` | 嵌入 player TCP；在它上面开 WebSocket 监听 | `roost add transport tcp`、`roost add transport websocket` | 正式。tcp 要求先有 access player，websocket 要求先有 tcp。写了 `websocket.addr` 才开监听 | 同上 |
| `roost add gate` | 独立 Gate 服务和 game 一侧的接线 | `roost add gate [<名字>]` | 正式。Gate 参数固定，只认 account 票据 | [Gate](GATEWAY.md)第 2 节 |
| `roost add lobby` / `relay` | 开房间用的托管大厅和转发服务 | `roost add lobby [<名字>]`、`roost add relay [<名字>]`；只做开房间的新工程用 `project new -template lobby` | 正式。工程还没有托管 account 时会一并声明 | [LOBBY](LOBBY.md)、[RELAY](RELAY.md) |
| `roost add protocol` | 协议定义骨架，并分配消息号 | `roost add protocol <name> --group <g> --handler <domain>` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 3 节 |
| `roost add entity` | Entity 骨架，并分配 kind | `roost add entity <name>` | 正式 | 同上 |
| `roost add component` | 组件包骨架（`game/components/<包>/`、`game/view/component_<包>.go`），并挂到 Entity | `roost add component <name> --entity <owner>` | 正式 | 同上 |
| `roost add handler` | Nest handler 骨架 | `roost add handler <name> --entity <E> --component <C>` | 正式 | 同上 |
| 实体 lifecycle（生成） | 实体的加载、创建、销毁边界 | `roost generate` 产出 `game/entities/<e>/lifecycle_gen.go`。没有单独的 `roost add lifecycle` 命令 | 正式 | 同上 |
| `roost add endpoint` | 协议到 Nest Sender 的映射 | `roost add endpoint <name> --handler <domain>` | 正式 | 同上 |
| `roost add skill` | 技能 JSON 骨架和编译目录 | `roost add skill <name>` | 正式 | 同上 |
| `roost add table` | 配置表 schema 骨架（`configs/schema/<name>.go`） | `roost add table <name>` | 正式 | 同上 |
| `roost add dao` | DAO 定义骨架，并接入 Entity | `roost add dao <name> --entity <owner>` | 正式。已存在时报错，不复用 | 同上 |
| `roost add webroute` | HTTP 路由骨架，并装 web Mod | `roost add webroute <name>` | 正式 | 同上 |
| `roost add errcode` | 错误码定义，并分配编号 | `roost add errcode <name>` | 正式 | 同上 |
| `roost add saga` | Saga 定义、步骤运行时和原生步骤的 handler 骨架。`-routed <step>` 把步骤声明为按 sid 确切路由 | `roost add saga <name> -service <svc> -steps a,b [-routed a]` | 正式。骨架默认拒绝 | 同上 |
| `roost add effect` | effect 载荷、发射辅助和消费者骨架 | `roost add effect <topic> -consumer <service>` | 正式。骨架默认返回错误，消息会重投，不会丢 | 同上 |
| `roost add rpc` | 工程自己的跨进程服务 | `roost add rpc <name> -service <svc>`；实体服务加 `-entity-service` | 正式 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 6.x 节 |
| `roost add timer` | 实体的持久定时器 | `roost add timer --entity <Entity>` | 正式。一个实体只有一个定时器组件 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)“roost add timer” |
| `roost add attribute` | 属性 profile 骨架，并开启 attribute feature | `roost add attribute <Profile>` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 10 节 |
| `roost add heartbeat` | 实体心跳宿主 | `roost add heartbeat --entity <Entity>` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)“roost add heartbeat / behavior / timedomain” |
| `roost add behavior` | 行为组件，可选带 AI 和状态目录 | `roost add behavior --entity <Entity> [--ai] [--state]` | 正式 | 同上 |
| `roost add timedomain` | 场景时间域 | `roost add timedomain --entity <Scene>` | 正式。要求实体有 DAO | 同上 |
| `roost id` | 分配和检查协议、Entity、Component、错误码的编号；EntityID 与玩家号互相换算 | `roost id next <kind>`、`roost id check`、`roost id entity <entity-id>` | 正式。编号范围在 `roost.yaml` 的 `ids` 里 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 7 节 |
| `roost config` | 检查服务配置；安全地启停 player TCP | `roost config check --service <name>` 或 `--all`，可加 `--production`、`--keys-only`、`--json`；`roost config enable player-tcp`、`roost config disable player-tcp` | 正式。退出码区分键错误、跨 Mod 错误、跨服务错误和没查全 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 14 节 |
| `roost help` 等 | 内置帮助、版本、环境检查、格式检查、发布清单校验 | `roost help <能力>`、`roost version`、`roost env doctor`、`roost format check`、`roost framework verify` | 正式 | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 0 节 |
| 独立生成器 | 单独运行某一个生成器：dao、entity、nest、protocol、cfggen、tablegen、attribute、webroute、errcode、servicerpc | `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/<名字>@latest …` | 正式。日常用 `roost generate` | [命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)第 15 节 |

### 业务模块命令

业务模块是写好的业务代码，安装后归工程所有。两个常用的例子：

- 付费到账装 [purchase 模块](../../modules/purchase/README.md)。平台待发队列加 Player 的连续游标，保证重放不会重复发货。渠道缺省拒绝。持久依赖和恢复边界见模块说明。
- 运维入口装 [gm 模块](../../modules/gm/README.md)。各功能模块按联动登记命令，复用 ops 的鉴权和 Nest 事务。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| `roost project new -recipe` | 在 game 底座上安装休闲或回合房间组合、login/portal/servertime 和业务规则 | `-recipe casual` / `-recipe turn-pvp` | 新工程支持从 HTTP 登录到进服票据、新建、进入。开发配置可以直接试用；生产的渠道验签、匹配和胜负由业务提供 | [模块目录](../../modules/README.md)“从配方创建工程” |
| `roost module list` | 列出内置业务模块；在工程里执行时标出已安装的 | `roost module list [--json]` | 正式。可用模块以它的输出为准 | [modules](../../modules/README.md) |
| `roost module plan` | 只预览，不改工程：依赖的安装顺序、会先执行的 `roost add`、追加的 DAO 字段、分配的号、要写入的文件 | `roost module plan <name…> [--json] [--service <svc>]` | 正式。`--json` 的结构和 `add` 相同 | 同上 |
| `roost module add` | 安装模块（连同依赖）并运行生成器。已安装的不再处理。这次装的模块和已装模块之间有联动文件（`glue <模块> with <另一个模块>`）时，一并写进工程。同时点名两个已装模块时，补写它们之间缺的联动 | `roost module add <name…> [--json] [--service <svc>]` | 正式。落点被业务文件占用时拒绝，不覆盖。失败时恢复模块写过的文件和 `roost.yaml`。没有卸载，分配过的号和存储键不回收 | 同上 |
| `roost module verify` | 跑已装模块自带的场景（通过数必须等于清单里的数，零跳过），再跑 build、vet、ID 检查和生成物漂移检查 | `roost module verify [name…] [--json]` | 正式。场景用替身提交器。应有的联动按已装模块推导，缺登记或缺文件都算失败；用别的版本装的模块缺联动只提示，场景数按装的时候记下的口径核对 | 同上 |

## 现成的业务参考

写业务之前，先看有没有现成的可以装或照着改。参考分三类：

- 业务模块：用 `roost module add` 装进工程，装完就是你的业务代码。
- 13 类玩法纵切：每类一个脚本，生成一个能跑的小工程。
- game-demo：一个完整的参考工程。

### 业务模块

安装用 `roost module add <name>`。模块的状态通常是一个嵌套结构体，追加在它所挂实体的主 DAO 末尾。模块也可以在 `daos` 里挂独立的 DAO，加载和事务走的仍是正式的聚合加载与事务。

模块库分两条线。场景线有 actor、scene、monster、attribute、equipment、combat、dungeon、terrain。运营社交线有 naming、cdkey、notice、gacha、friends、idle。下表列出常用的模块，完整列表看 `roost module list` 的输出。模块库里没有的需求，照着已装模块的文件手写。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| 技能目录 skillbook | 启动时编译 JSON 技能定义，编译失败就起不了服。客户端可以查询技能 ID 和编译 warning 数 | `roost module add skillbook`。工程里改 `game/modules/skills/*.json` 和 `game/modules/skillbook/skillbook_rules.go` | 现成模块，game-demo 用的是同一份实现。只有目录：没有技能执行 Host、热更新和客户端技能逻辑 | [modules](../../modules/README.md) |
| 活动生命周期 | 一套活动状态与阶段引擎，个人、全服、联盟三种 Entity 共用。支持五个阶段、循环、解锁和自定义流程 | `roost module add activity`。全服和联盟的宿主另装 `activity_world` / `activity_alliance` | 现成模块。配置为空时没有活动。精简组合与边界见模块文档 | [activity](../../modules/activity/README.md) |
| 联盟 alliance | 一个独立服务独占联盟与成员守卫。写走路由 RPC，读走 Mirror，跨域操作走 Saga，玩家换服后惰性校正 | `roost module add alliance` | 现成模块。普通联盟操作不走 Saga。没有容量数据，没有跨机验证 | [alliance](../../modules/alliance/README.md) |
| 组队 team | 建队、邀请、入队、离队、队长交接。Remote 上的权威数据和本地 Player 上的引用在同一个事务里改 | `roost module add team`，会连带装 facebook。带七个 PB 请求、邀请推送和权威核对。安装时代为配好 Remote | 现成模块。邀请数量有上限。邀请经被邀请人的 facebook 投递，facebook 是每名玩家一个的伴生共享 Remote 实体，所以被邀请人在任何 game 上或离线都能收到。队伍解散后，成员身上的引用惰性核对。可以和 matchmaking 组合，demo 通过登记点保留分区场景里的队伍视野 | [team](../../modules/team/README.md) |
| 本服匹配与房间移交 | 单人或整队匹配，可以取消、可以补查，成局后移交给一个固定名单的房间 | `roost module add matchmaking`，自动装 matchroom、team、room | 现成模块。缺省是两支同人数的队伍。匹配历史消失时保留屏障。没有跨服房间 | [matchmaking](../../modules/matchmaking/README.md) |
| 基础房间 room | 服务端开房，1～64 席。进出、房主交接、重连代际、关闭 | `roost module add room`。用 `game/modules/room.Open` / `Disconnect` 和生成的 Nest Sender | 现成模块。自带持久实体，客户端读 PB 快照。自带断线订阅：manager `NewRoomPresence`，连接登记随提交生效，按席位代际单调。不含广播、匹配移交和回合超时 | [room](../../modules/room/README.md) |
| 顺序回合 turn | 固定名单、当前行动者、命令序号与重放、持久的回合超时 | `roost module add turn`，自动装 room。协议是 `TurnStart / TurnEnd / TurnView` | 现成模块。超时不追帧。没有默认的胜负与伤害，没有自动广播，没有跨机的房间接管 | [turn](../../modules/turn/README.md) |
| 货币 wallet | 余额。两个入口：`Add` 不留回执，由调用方自己记着做没做过；`Apply` 带业务键，同一个键在去重窗口内只生效一次。带客户端消费协议和服务端发放 handler | `roost module add wallet`。别的业务在自己的组件里调 `Wallet().Add(delta)` 或 `Wallet().Apply(key, delta)` | 现成模块。只有一种货币。去重窗口只留最近 128 次带业务键的加减，用来挡短期重发，不是永久账本。周期性的发放用 `Add` | [modules](../../modules/README.md) |
| 每日签到 checkin | 按业务日切分，业务日由业务时区和每日重置时刻决定。连续签到有加成。奖励经货币模块在同一笔事务里发放。签到成功后发布实体事件 `event.CheckinClaimed`，别的功能用 `//roost:listen` 监听，在同一笔事务里顺带做事 | `roost module add checkin`，依赖 wallet，会一起装 | 现成模块。奖励规则是样例，在组件里改。监听者返回错误会让这次签到整笔回滚。跨天后如果没有新的写入，客户端看到的仍是上一次的记录，要按 `LastDay` 比对 | 同上 |
| 聊天 chat | 世界频道与一对一私聊：发送、推给在线玩家、按序号翻历史。系统公告入口 `AnnounceWorld` 给服务端别的功能用。消息存在托管的 chat 服务里，频道政策和消息体校验在工程这一侧 | `roost module add chat`。业务服务要 `uses: [chat]`，`-template game` 已经带了。安装时会替换 chat 服务的拒绝桩，并要求打开玩家 TCP 接入。game-demo 用的就是它 | 现成模块。在线名单按进程计，多个 game 进程之间不互相扇出。没有群组频道。世界和私聊不经过 Nest。scene 的附近联动在 Nest 里读收件人快照，锁外推送，不改聊天实体 | 同上 |
| 进入游戏 enter | 登录后的第一条请求：加载或创建 Player，跑“首次初始化”。做没做过记在档里，建档后崩溃，下次进入会补上。新玩家的初始发放写在一个业务文件里。两个登记点：进入前的 `OnEntering` 可以否决登录，换服模块用它挡住正在换服或已经换走的玩家；进入后的 `OnEntered` 在 `game/modules/login` 包里，给别的功能顺带做事，比如聊天上线、拉全服邮件。另有一条“先新建、再进入”的路，只对登记为“先新建”的会话生效，login 联动登记的是用进服票据握手的会话：`EnterCreate{name}` 在一笔事务里起名、初始发放、建成；名字规则有登记点，profile 联动接上档案的名字规则，装了 naming 时全服唯一；`EnterGame` 不代建，没建成时答 `enter_need_create`；会话激活后推 `EnterStatus` 告知 | `roost module add enter`，安装时一并打开玩家 TCP 接入和模块自身的视图。自己的功能要在进入时做事，就在自己包的 `init` 里调 `gamelogin.OnEntered(名字, 钩子)` | 现成模块。不含鉴权：`auth.go` 缺省拒绝，谁是哪个玩家由它决定。端点里“建档 → 初始化 → 钩子”这条串接没有离线测试。进入钩子在事务之外，失败只记日志 | 同上 |
| 换服 rehome | 把一名玩家从本服改绑到另一个 game sid。有申请协议和服务端入口。源服断开会话、交出实体，之后拒绝写入；玩家第一次进入目标服时到达。三个登记点：换服前检查、离开时、到达后 | `roost module add rehome`。业务服务要 `uses: [account]`，`-template game` 已经带了。装了 enter 时，进入前检查和到达由联动接上。GM 或别的功能先 `controllers.FromRegistry(registry)`，再调 `RehomeMove(ctx, 玩家号, 目标 sid, 备注)`。saga 步骤核对属主用 `rehome.Binding` | 现成模块，game-demo 用的就是它。缺省规则：可以换到任何别的开放的服，冷却 7 天，不收费，在规则文件里改。`scripts/test-demo-rehome.sh` 在 macOS 单机跑真实进程。独立 Gate、Linux、跨机没有验证。没装 enter 的工程要自己在加载 Player 之前调 `Driver.Admit`，进入之后调 `Driver.Arrive` | 同上 |
| 客户端规则 rules | 进入和重连时统一推送规则，`RulesGet` 补取。模块的 PB 规则在 Player 锁内读取 | `roost module add rules`。shop 和 stamina 会自动依赖它 | 现成模块。规则热更后没有广播。补取失败时不返回半份 | [规则模块](../../modules/rules/README.md) |
| 任务 task | 由事件推进。每日、每周、永久任务和前置链。配置表定义任务，奖励可以是金币或道具 | `roost module add task`。在事务内调 `Task().Report(event, count, nowUnixMilli)`，也可以继续用 `Advance` | 现成模块。任务 ID 只能是 1～4096，固定，不复用。首次上报由事务内的联动负责。排行提交是独立的尽力通知，重放也会计数，不要拿它做恰好一次的结算 | [任务模块](../../modules/task/README.md) |
| 体力 stamina | 随业务时间惰性恢复到上限，不用定时器。组件上有消耗、发放、查询的入口。有花金币补满的协议，每个业务日限次数，价格逐次上涨。带服务端发放 handler。规则是一个业务文件 | `roost module add stamina`，依赖 wallet 和 rules。别的功能在自己的事务里调 `Stamina().Spend(n, nowUnixMilli)` | 现成模块。只在写入时同步，客户端要按上限、恢复周期和服务器业务时间自己推算当前值。发放超过硬顶时静默截断，看返回的 `Granted`。调高上限会让已满的玩家立刻补到新上限。补满协议不带请求键 | 同上 |
| 登录鉴权 login | 玩家 TCP 握手时把票据交给 account 校验。票据有两种：进服票据 `enter:<票据>`，account 按账号和服解析出玩家号，没有映射就新建一个，不带名字；或者角色会话令牌。会话里记着承载服、原服、绑定代数、换服状态和握手方式。会话激活后有告知登记点。带开发令牌登录和 Redis 玩家号计数器。装了 enter 时：进入前拒绝不归本服的角色，用进服票据握手的会话先新建再进入，握手后推 `EnterStatus` | `roost module add login`，它会接管鉴权桩和 account 的 collaborators。开发配置加 `login.dev_token: dev-…`。渠道验签写在 `login_channels.go`。登记区服用模块带的 `cmd/accountctl upsert-server`，查看用 `list-servers` | 现成模块，game-demo 用的就是它。demo 只覆盖了渠道入口 `login_channels.go`，并经 `registerCommand` 给 `accountctl` 多登记了四个命令。渠道验签要自己写。握手成不成功只由 account 决定，告知只是告知。独立 Gate 部署只在单机跑过真实进程，game-demo 里可以用 `scripts/test-demo-login.sh` 的最后一段重跑。客户端的登录入口是下一行的 portal | [modules/login](../../modules/login/README.md) |
| 登录入口 portal | 客户端经 HTTP 登录、选服、换进服票据。`POST /portal/login` 发账号票据。`/portal/servers` 凭票返回区服清单、地址与负载、本账号在各服有没有角色、推荐的服。`/portal/enter` 返回握手票据 `enter:<进服票据>`、承载服和它的地址。三个端点都可以带 `transport`（缺省 `tcp`，或 `ws`），只拿那种连接方式的地址。WebSocket 地址是 `ws://` / `wss://` 的 URL，给浏览器和 Unity WebGL 用。清单标出每个服支持的方式，推荐也按方式过滤；指定的服不支持所要的方式时答 `portal_transport_unavailable`。入口挂在托管 account 服务的进程上，不持有任何密钥，票据全部由 account 签发与校验。它不建角，也不选角。区服目录和推荐规则在工程的一个业务文件里，目录可以是静态配置，也可以是进程内带过期的注册表 | `roost module add login portal`。portal 会连带装 account_auth，不再连带 login。不带 game 的 `-template lobby` 工程只装 `portal`，用 `/portal/login` 带上 `game` 拿 gt2，web Mod 由安装器配在 account 服务上。区服地址有三种来源：account 服务配置里的 `portal.servers`（TCP 地址）和 `portal.websocket_servers`（WebSocket URL）；game 用 `login.presence.addr` / `ws_addr` 上报；或者在 `portal_rules.go` 里接动态目录 | 现成模块，game-demo 用的就是它，开发配置里带了 `portal.servers`。没有限流。明文 HTTP，对外要放在终止 TLS 的代理后面。清单的开销随区服数增长，没有缓存。WebSocket 地址没有经过真实进程和浏览器验证。独立 Gate 部署要手写 `login.presence.ws_addr`，doctor 不核对它。`portal.servers` 不在 App 的配置声明里。入口在 account 进程上监听的部署没有跑过真实进程演练 | [modules/portal](../../modules/portal/README.md) |
| 服务器时间 servertime | 客户端拿到业务时间、当前 / 前一个 / 下一个业务日、本业务日的起点和下一次每日重置。装了 enter 时，进入游戏会主动推一次。别的功能可以调 `servertime.At` | `roost module add servertime`。客户端用单调时钟加偏移自己走，到重置时刻、从后台回来、每过半小时再问一次 | 现成模块。只有离线测试。时间被拨动时没有广播，偏移和日历只在启动时读 | [modules](../../modules/README.md) |
| 商店 shop | 用金币买道具，扣钱、发货、记限购在一笔事务里。支持每业务日限购和终身限购。请求键防重发。商品目录是配置表，进入时由 rules 统一下发 | `roost module add shop`，依赖 wallet、bag、rules | 现成模块。样例目录装上就在卖，要换成你自己的。请求键只在最近 64 次成功购买里去重，更早的键重发会再买一次。没有“期望价格”校验，没有多货币、打折、全服库存。目录热更时，每次购买读的是它自己那次请求的配置快照 | 同上 |
| 玩家档案 profile | 名字、等级、经验。带改名协议。服务端发经验的 handler 按每级固定经验计算，可以连升多级；`CheckAddExp` 只检查不执行。给服务端读的名片 `ProfileCard`，匹配和榜单显示用。升级奖励是一个业务文件，升级后在 Player 上发布实体事件 `event.ProfileLevelUp` | `roost module add profile`。别的业务调 `Profile().AddExp(n)`。升级奖励写在 `game/components/profile/levelup.go`，和升级在同一笔事务里；要通知事务之外的功能，就在这里发 effect。别的功能在自己的组件上用 `//roost:listen` 监听升级事件 | 现成模块，game-demo 的档案用的就是它。名字不查重，要全服唯一用 directory 服务；也不查敏感词。每级经验缺省 100，是样例值，配置键 `profile.exp_per_level`。没有等级上限。状态分两个同步字段：名字和等级别人可见，经验只给本人 | 同上 |
| 玩家背包 bag | 道具号到数量的堆叠背包，可以增、减、查。自带道具表，定义有哪些道具、每种的单种上限，热更可改。带丢弃协议和服务端发放 handler | `roost module add bag`。别的业务在自己的组件里调 `Bag().Add / Remove / Has`。加道具就改 `configs/table/item.csv`，再跑 `roost generate` | 现成模块，game-demo 的背包用的就是它。没有格子、装备、过期。最多 200 种道具，单种硬上限 999999。进程里没装载配置时一律拒绝放入。每次变化都同步整份背包，不是按键增量 | 同上 |
| 排行榜 leaderboard | 缺省一张全服总分榜。`LeaderboardTop` 一条请求返回前 N 名和自己的名次，`LeaderboardMe` 只查自己。提交分数的函数给服务端别的功能调：`Submit`，分周期的榜用 `SubmitSeason`。榜名、范围、周期、分数范围写在一个业务文件里 | `roost module add leaderboard`。业务服务要 `uses: [rank]`，`-template game` 已经带了。持有总分的功能在事务之外调 `leaderboard.Submit` | 现成模块，game-demo 的通关榜用的就是它。分数只升不降。两条读榜协议固定读当前这一张榜，要多张榜或读历史周期得自己写。提交和改总分的事务不是原子的，失败了靠重试或下一次提交补上 | 同上 |
| 邮件 mailbox | 分页列出自己的邮件、领取附件，每封最多到账一次。附件种类是登记点：金币内置；装了 bag 时可以发、领道具附件；装了 enter 时，进入游戏自动拉全服邮件 | `roost module add mailbox`，会连同 wallet 一起装。业务服务要 `uses: [mail]`，`-template game` 已经带了。发件方调 `mailbox.SendTo(ctx, mailer, mailbox.Letter{..., Attachment: mailbox.Coins(n) 或 mailbox.Item(道具号, n), RequestID: ...})`。自己的奖励种类在 `init` 里登记校验和发放方式 | 现成模块。一封邮件只有一份附件。没登记发放方式的种类领不了，一直保持未领。背包满时，道具邮件仍显示可领，领取时答背包的错误码。发件只有 `SendTo`，一次一个收件人、一份附件。没有已读和删除协议 | 同上 |

### 13 类玩法纵切

每类玩法一个脚本。脚本用正式 CLI 生成骨架，先用模块装好能装的部分（脚本里的 `genre_modules`），再拷入 `scripts/testdata/<玩法>/` 下的业务夹具，只补模块没覆盖的部分。然后跑场景断言、build、vet、ID 检查和生成漂移检查。

缺省模式离线运行，用替身提交器。设 `ROOST_<玩法>_REAL=1` 才会连真实依赖并测崩溃恢复，例如 `ROOST_SLG_REAL=1`。

一次跑全部 13 类：

```sh
python3 scripts/test-genres-generated.py --out <新目录>
```

怎么选玩法、逐步命令是什么，见 [roost-genre skill](../agent-skills/roost-genre/SKILL.md) 的“玩法选型”一节。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 文档 |
| --- | --- | --- | --- | --- |
| SLG | 建造 → 行军、取消退款、离线收益、两名玩家抢地；跨服联盟活动的联合链路 | [test-slg-generated.sh](../../scripts/test-slg-generated.sh) | 参考实现（demo）。没有跨机、容量和真实客户端的验证 | [SLG 手册](SLG-INTEGRATION.md) |
| MMORPG | 组队、托管交易、战斗与 Buff、同进程多地图切换与重连、双 sid 跨服赠礼 | [test-mmorpg-generated.sh](../../scripts/test-mmorpg-generated.sh)、[test-mmorpg-scenes.sh](../../scripts/test-mmorpg-scenes.sh)、[test-mmorpg-cross-sid.sh](../../scripts/test-mmorpg-cross-sid.sh) | 参考实现（demo）。这条纵切不含 Player 跨 sid 的无缝迁移。断线改绑 sid 用 rehome 模块 | [MMORPG 手册](MMORPG-INTEGRATION.md) |
| MOBA（帧同步） | 匹配成局、Lockstep 输入与追帧、服务器参考模拟判胜负、多实体结算、持久对局 | [test-moba-generated.sh](../../scripts/test-moba-generated.sh) | 参考实现（demo）。跨引擎的确定性由业务保证 | [MOBA 手册](MOBA-INTEGRATION.md) |
| 卡牌 RPG | 抽卡保底与养成用幂等的序号账本、服务器权威回合、持久回合定时器、领奖 | [test-card-rpg-generated.sh](../../scripts/test-card-rpg-generated.sh) | 参考实现（demo） | [卡牌 RPG 手册](CARD-RPG-INTEGRATION.md) |
| 合作塔防 | 四人共享一个房间实体：共享金币建塔、阻路校验、按期开波、团队领奖 | [test-tower-defense-generated.sh](../../scripts/test-tower-defense-generated.sh) | 参考实现（demo）。每次触发只算一步，框架不追帧 | [塔防手册](TOWER-DEFENSE-INTEGRATION.md) |
| 合作生存撤离 | 入场扣费和撤离兑付是两个多实体事务；共享采集、制作、死亡掉落、物资守恒 | [test-survival-extraction-generated.sh](../../scripts/test-survival-extraction-generated.sh) | 参考实现（demo） | [生存撤离手册](SURVIVAL-EXTRACTION-INTEGRATION.md) |
| 自走棋 | 一局一个权威实体，管八席的卡池、商店和经济；阶段定时器、按排名领奖、按观察者裁剪的视图 | [test-auto-chess-generated.sh](../../scripts/test-auto-chess-generated.sh) | 参考实现（demo） | [自走棋手册](AUTO-CHESS-INTEGRATION.md) |
| 放置模拟 | 多工坊生产队列、有界窗口的离线收益、唤醒定时器、订单与每日奖励回执 | [test-idle-sim-generated.sh](../../scripts/test-idle-sim-generated.sh) | 参考实现（demo） | [放置手册](IDLE-SIM-INTEGRATION.md) |
| 合成休闲 | 服务器重放离线命令批次、惰性恢复体力、限时挑战、模拟的签名广告回调与到账账本 | [test-merge-casual-generated.sh](../../scripts/test-merge-casual-generated.sh) | 参考实现（demo）。广告平台是模拟的 | [合成手册](MERGE-CASUAL-INTEGRATION.md) |
| 实时派对房间 | 2～8 人短局：成局、进房、心跳推进回合、组同步、重连、补位、结算归还 | [test-party-room-generated.sh](../../scripts/test-party-room-generated.sh) | 参考实现（demo）。框架没有的部分列在手册第 8 节“框架没有什么” | [派对房间手册](PARTY-ROOM-INTEGRATION.md) |
| 回合 PvP | 双人轮流行动、回合超时、终局后拒绝、重连继续 | [test-turn-pvp-generated.sh](../../scripts/test-turn-pvp-generated.sh) | 参考实现（demo），装 `turn wallet`，room 随 turn 装上。回合超时由 turn 模块的持久定时器 `TurnDeadline` 自动推进。`ROOST_TURN_PVP_REAL=1` 测跨进程的持久节点恢复和回执 | [三类离散玩法](SESSION-GENRES.md) |
| 合作 Roguelike | 双人投票选路线、阶段屏障、固定种子、分别领奖 | [test-coop-roguelike-generated.sh](../../scripts/test-coop-roguelike-generated.sh) | 参考实现（demo），装 `room wallet`。离散的房间流程，不含实时战斗。REAL 模式测半票和领奖在只有 WAL 时的崩溃恢复 | [三类离散玩法](SESSION-GENRES.md) |
| 异步社交经营 | 主人种植、受邀访客帮助一次、成熟收获、离线收获去重 | [test-social-sim-generated.sh](../../scripts/test-social-sim-generated.sh) | 参考实现（demo），装 `friends wallet`，主人的好友名单决定谁能来访。两个实体的事务在同一进程内。REAL 模式测生长和收获在只有 WAL 时的崩溃恢复，不含真实网络上的联合链路 | [三类离散玩法](SESSION-GENRES.md) |

### game-demo 的功能

生成命令：

```sh
roost project new <name> -module <mod> -template game-demo
```

源码在 [demo](../../demo/README.md) 目录，按生成后的路径原样存放。下表大多是参考实现（demo）。标着“现成模块”的行，demo 用的是业务模块，其余代码归 demo 自己。CellWorld 的业务适配一部分在模块里，其余留在 demo。

每行的详细说明在 [WALKTHROUGH](../../demo/WALKTHROUGH.md) 里，“小节”一列是对应的小节名。标着“README”的在 [demo README](../../demo/README.md) 里。

| 能力 | 一句话说明 | 怎么接入 | 状态与主要边界 | 小节 |
| --- | --- | --- | --- | --- |
| 登录与凭据 | 登录入口（HTTP 三步）→ 进服票据握手 → 服务器告知 → 先新建（带角色名）→ 进入。用会话令牌握手的老路，仍由登录端点加载或创建 Player | login、portal、servertime 模块。demo 自己的部分是渠道入口 `services/account/login_channels.go`，以及 `game/controllers/player_enter_game.go` 与 `player_enter_create.go`（归属、驻留表、登录预算） | 参考实现（demo），登录链路本身是现成模块。demo 的渠道凭据不能用于生产。`scripts/test-demo-login.sh` 在单机跑真实进程，含独立 Gate；没有跨机验证。连错服有两个错误码：`EnterGame` / `EnterCreate` 答 `player_elsewhere`，会话激活后的告知推 `login_elsewhere` | 登录：入口 → 握手 → 先新建 → 进入 |
| 背包、经验与升级 | 一条玩家写请求从协议到 Nest 到 DAO 的完整链路 | `game/handler/`、`game/controllers/player*.go` | 参考实现（demo） | 链路 |
| 升级发奖励邮件 | effect 和状态变更在同一条 WAL 记录里，消费者调 mail | mailbox 与 profile 的联动：`MailboxProfileReward` 在升级事务里冻结奖励，模块消费后以 EffectID 发件 | 现成模块。缺省不发奖，连升多级的总奖励由工程定义 | 事件链：升级 → 奖励邮件 |
| 邮件列表与领附件 | 客户端这一半：列表、领取到背包 | 端点 + mail 访问器 | 参考实现（demo） | 邮件：列表与领附件 |
| 匹配组队 | game 调 match 成局 | `game/modules/matchmaking` | 参考实现（demo） | 跨服务：game → match 组队 |
| 聊天 | game 调 chat 发布、推送和读取。demo 用的就是 chat 业务模块，只在登录时加入在线名单并发公告 | `roost module add chat`，demo 生成时已经装了 | 现成模块 | 跨服务：game → chat 聊天 |
| 副本 | session 的一次运行：进入、通关、领奖 | `game/dungeon` | 参考实现（demo） | 跨服务：game → session 副本 |
| 送礼 saga | 先扣再送，失败补偿；原生步骤带准入 | `saga/gift_item/` | 参考实现（demo） | 跨域事务：送礼 saga |
| 公会 = alliance 服务 | 独立进程独占联盟实体，写走路由 RPC 或 saga，game 读 Mirror | `internal/rpc/alliance/`、`internal/service/alliance/`、`game/modules/alliance/` | alliance 模块，demo 只留了规则和 PlayerOwners 的启动适配。边界见 [alliance](../../modules/alliance/README.md) | 跨服务：公会 = alliance 服务 |
| 地图 Scene | Scene 是一个实体，子系统各自带锁 | `game/scene`、`internal/service/game/scene.go` | 参考实现（demo） | 地图 |
| 移动 | 客户端发目标，服务端在实体心跳里走 | `game/actor` | 参考实现（demo） | 移动 |
| 怪物 | 巡逻、定身与状态门控 | Monster 实体 + 行为组件 | 参考实现（demo） | 怪物 |
| 场景时间 | 副本 2 倍速 | 场景时间域 | 参考实现（demo） | 场景时间 |
| 服务端权威状态同步 | Player 是复制主体，场景是政策 | 自建 Manager + Nest 提交观察者 | 参考实现（demo） | 服务端权威状态同步 |
| 同步视图 | 本人、附近的人、队友各拿各的字段 | `game/entities/<kind>/sync_packer.go` | 参考实现（demo） | README：同步视图 |
| 兴趣 | 距离视野与关系视野 | 场景的 Interest | 参考实现（demo） | 兴趣 |
| 刷新 | 场景里该有多少东西活着 | spawner | 参考实现（demo） | 刷新 |
| 装备栏 | demo 里唯一的嵌套字段 | `PlayerDao` 的嵌套结构体 | 参考实现（demo） | 装备栏 |
| 属性 | 分层、合成，以及两种存储意图 | `game/modules/gameplay/attribute` | 参考实现（demo） | 属性 |
| 排行榜 | rank 服务，和领奖账本用同一个准入 | `game/ranking` | 参考实现（demo） | 排行榜 |
| 技能目录 | 启动时编译，客户端可查 | `roost module add skillbook`，demo 已经装了 | 现成模块，demo 只提供技能数据 | 技能目录 |
| lockstep 战斗 | 匹配之后的帧同步对战 | `game/battle` | 参考实现（demo） | 实时战斗 |
| GM 运维面 | 加道具、发补偿邮件、查 saga 等 admin 命令 | `internal/service/game/gm.go` | 参考实现（demo）。开发 token 在生产环境被拒 | GM 运维面 |
| World | 进程内单例实体的职责 | `EnsureWorld` | 参考实现（demo） | World 的职责 |
| 机器人压测 | 用真实凭据的机器人，同时也是回归测试 | `cmd/loadtest`、`make loadtest` | 参考实现（demo） | 机器人压测 |
| 实体锁档与跨实体事务 | 锁档怎么定，多实体事务怎么写 | 实体 marker 的 category | 参考实现（demo） | 实体锁档与跨实体事务 |
| schema 迁移与 sid 搬机 | 离线迁移示例和搬机检查工具 | `cmd/schemamigrate`、`cmd/sidmove` | 参考实现（demo） | 持久 schema；把一个 sid 搬到另一台机器 |
| 可编辑地形与建筑 | 地形包、玩家笔刷编辑与同步、高度场上的行走与寻路、水位；建筑是普通的同步实体 | `game/terrainmap/`、`game/entities/terrain_chunk/`、`game/entities/building/`、`cmd/terrainpack`，缺省关闭 | 参考实现（demo）。没有 Unity、跨机和容量的验证 | README：可编辑地形；水与建筑 |
| 分区场景 | 把 cellworld 接进场景，多个进程分格承载 | 配置 `scene.partition`，缺省关闭。演练脚本 `scripts/test-seamless-demo.sh` | 固定拓扑。容量没有达标，见下一节“无缝开放世界”一行 | README：分区场景 |

## 框架没有或不适合的需求

需求落在这张表里时，如实说明缺口，不要用现有零件拼一个“能跑”的假 demo。

| 需求或类型 | 结论 | 原因与替代做法 | 文档 |
| --- | --- | --- | --- |
| 卸载业务模块 | 没有 | 分配过的号和存储键不回收。要去掉一个模块，按 `roost.yaml` 里 `modules.<name>` 记下的归属清单手工删 | [modules](../../modules/README.md) |
| FPS / 动作射击 | 不建议 | 心跳档位最短 50ms。没有延迟补偿和命中回溯，没有通用的客户端预测。玩家接入只有 TCP / WebSocket，都是可靠有序流 | [roost-genre skill](../agent-skills/roost-genre/SKILL.md)“不适合 / 暂缓的类型” |
| 无缝开放世界（多进程分区） | 固定分区可以做，容量没有达标 | cellworld 是固定网格，一个进程一个 Cell。没有动态拆格，没有一个进程多个 Cell，没有跨多个 Cell 的原子战斗结算。千人 / 50ms 的目标没有通过 | [roost-genre skill](../agent-skills/roost-genre/SKILL.md)“不适合 / 暂缓的类型”；[demo README](../../demo/README.md)“分区场景” |
| 状态同步的 MOBA / RTS | 暂缓 | 阵营或单位视野要挂接几十个，必须用异步应用并自己压测。没有现成纵切，也没有容量数据 | [roost-genre skill](../agent-skills/roost-genre/SKILL.md)“不适合 / 暂缓的类型”；[Sync](guide/04-sync.md)“谁看见谁：视野” |
| 单个玩家换服（改绑 sid） | 有，走断线重连，不是无缝迁移 | 由 `rehome` 模块、account 的换服接口和 DataEngine 的交出实体组成。只在 macOS 单机跑过真实进程，独立 Gate、Linux、跨机没有验证。两个服必须把同一个逻辑库映射到同一个 Mongo 和前缀，这是搬档的前提。game-demo 拦住了在对战座位上和正在匹配的玩家，但不拦旧的锁步匹配票据和副本 run；地形和建筑留在原服 | [玩家迁移](PLAYER-MIGRATION.md)第 7 节“单个玩家换服” |
| 玩家接入的 UDP / KCP / QUIC 监听 | 没有 | 生成器只生成装配函数。监听、握手鉴权、Session 绑定由宿主自己写 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)第 16 节“帧同步 Transport 预设”；[Gate](GATEWAY.md)第 4 节 |
| 高于 20Hz 的实体心跳、固定步长逻辑帧 | 没有 | 心跳只有 50ms～60s 十档，不追帧 | [时间](guide/10-time.md)“4A. 实体心跳”；[派对房间](PARTY-ROOM-INTEGRATION.md)第 8 节 |
| 离线实体的定时器准点触发 | 没有 | 没加载的实体到期不会被唤醒，加载后补触发一次。必须准点的事由业务发消息 | [时间](guide/10-time.md)“4. 按实体的持久定时器” |
| Remote 托管或 noPersist 实体的持久定时器 | 没有 | `roost add timer` 会拒绝 | [时间](guide/10-time.md)“4. 按实体的持久定时器” |
| DAO 自动 schema 迁移、在线双读、迁移骨架命令 | 没有 | 运行时只认当前 schema。离线迁移按手册做 | [schema 变更手册](SCHEMA-MIGRATION.md) |
| SyncBus 可靠投递与框架级对账 | 没有 | SyncBus 是可丢的广播。要最终一致，业务自己做对账 | — |
| 跨服瞬时原子交易 | 不支持 | Saga 是持久的步骤状态机加补偿，不是跨服务的 ACID | [Saga](guide/06-saga.md)“1. 模型” |
| 按观察者过滤可见性（隐身、相位、阵营保密） | 没有 | 未实现 | — |
| 没有观察者时暂停 AI | 只有设计 | 未实现 | — |
| 匹配的存储原生补位、房间跨机接管 | 没有 | 补位只有业务层的写法。房间没有跨机接管 | [派对房间](PARTY-ROOM-INTEGRATION.md)第 8 节 |
| 运行期直接改 Mongo 里的权威文档、框架级改档与整档恢复 | 不支持 | 加载着的实体以内存为准。在线改档写成业务的 GM handler，整档恢复走离线流程 | [DataEngine](guide/03-dataengine.md)“3. 投影与幂等” |
| 名字的敏感词过滤、改名收费和次数限制 | 要自己写 | naming 模块只做长度和字符检查、全服唯一的两阶段占名和改名状态机。敏感词、收费、限次归工程自己 | [naming 模块](../../modules/naming/README.md) |
| 物理：网格烘焙、运行期增删刚体、公开的碰撞事件、物理跨机接管、主动布娃娃控制、关节预测、整场物理回滚 | 没有 | UGC 物理只有有限的基础几何和轨迹描述；多刚体角色只做服务器权威插值 | [物理房间](PHYSICS-ROOM-SERVICE.md#多刚体角色) |
| 跨机 HA、断电、真实 Unity / Godot / Unreal 全矩阵 | 没有验收 | 现有测试只跑本机集群和 loopback，这些场景上线前要自己验证 | — |
| Windows 服务端 | 不保证 | Windows 不是框架保证的平台，只保证能编译、CLI 能用 | — |

## 按需求查能力

拿到一条需求，先在这张表里找对应的说法。“用到的能力”指上面各表里的行。“最接近的现成参考”是一个玩法夹具，或 game-demo 里的一块功能。

写着“需手写业务”的条目，框架只给事务、持久化和同步的底座，规则要你自己写。

| 需求说法 | 用到的能力 | 最接近的现成参考 |
| --- | --- | --- |
| 玩家货币 | 现成模块 wallet（`roost module add wallet`）：余额、幂等加减、消费协议 | 模块 wallet。多种货币或充值到账照着它扩 |
| 玩家背包 | 现成模块 bag（`roost module add bag`）：堆叠背包、道具表、丢弃协议、服务端发放 | 模块 bag。装备栏照 game-demo“装备栏”扩 |
| 名字、等级、经验 | 现成模块 profile（`roost module add profile`）：改名、发经验、升级钩子 | 模块 profile；game-demo“背包、经验与升级” |
| 幂等扣发（重试不重复扣费、不重复发奖） | 实体上的持久业务事实（序号账本、领奖事实），加上回复错误判别 | 卡牌 RPG、SLG 夹具；三类离散玩法的命令序号 |
| 抽卡保底 | 现成模块 gacha（`roost module add gacha`，连同 wallet、bag）：权重、保底、单抽与十连、请求键防重。规则不同时按它的 README 改 | [抽卡模块](../../modules/gacha/README.md)；卡牌 RPG 夹具 |
| 离线收益、建造 / 行军倒计时 | 实体持久定时器（离线只补一次），按区间惰性结算 | 放置模拟夹具；SLG 夹具的建造、行军与离线收益 |
| 每日签到 | 现成模块 checkin（`roost module add checkin`，连同 wallet） | 模块 checkin |
| 任务、成就与前置链 | 现成模块 task：事件推进、配置表、每日 / 每周 / 永久与资产奖励 | [任务模块](../../modules/task/README.md) |
| 体力恢复 | 现成模块 stamina（`roost module add stamina`，连同 wallet、rules 与 enter）：惰性恢复、消耗、金币补满 | 模块 stamina；合成休闲夹具的体力 |
| 商店、限购 | 现成模块 shop（`roost module add shop`，连同 wallet、bag、rules 与 enter）：金币买道具、每日 / 终身限购、请求键防重发。充值到账走 platform 服务 | 模块 shop。充值另装 purchase |
| 每日重置 | 业务日与时区，DAO 里存上次重置的业务日，惰性重置。需手写业务 | 模块 checkin、task 的日界写法；放置模拟夹具的每日奖励 |
| 玩家间交易、转账 | 多实体事务与锁序 | MMORPG 夹具的托管交易 |
| 跨服送礼、跨服交易 | Saga（原生步骤 + 补偿） | game-demo“送礼 saga”；MMORPG 的双 sid 赠礼脚本 |
| 组队副本 | match 成局，session 管一次运行，多实体事务领奖 | game-demo“匹配组队”“副本”；MMORPG 夹具的组队 |
| 匹配成局 | match（分区、弹性人数） | game-demo“匹配组队”；MOBA、派对房间夹具 |
| 房间内同步 | 组同步 sync_groups | 派对房间夹具 |
| 附近的人、视野 | Interest 视野 + AOI + 同步视图与 LOD | game-demo“兴趣”“同步视图” |
| 帧同步对战 | Lockstep | MOBA 夹具；game-demo“lockstep 战斗” |
| 回合制对战 | 房间实体 + 多实体事务 + 持久回合定时器 | 回合 PvP 夹具；卡牌 RPG 夹具的回合定时器 |
| 断线重连 | 自身视图重连时下发全量，组同步保留成员关系，Lockstep 追帧或从快照恢复。座位与连接代际的接管需手写业务 | 派对房间、自走棋、回合 PvP 夹具。同一 SessionID 新旧连接怎么判定，见 [Gate 与 Game 接入](GATEWAY.md)的“绑定与请求结果”一节 |
| 排行榜 | 现成模块 leaderboard（`roost module add leaderboard`）：总分榜前 N 名与自己的名次。多个榜、赛季奖励照 rank 服务手写 | 模块 leaderboard；game-demo“排行榜” |
| 邮件列表、领附件 | 现成模块 mailbox（`roost module add mailbox`，连同 wallet）：列表与领取。金币附件内置，装了 bag 就有道具附件，别的奖励种类要登记进去 | 模块 mailbox；game-demo“邮件” |
| 全服邮件、补偿邮件 | mail 服务的广播邮件；GM 命令发单人补偿 | game-demo“邮件”“GM 运维面” |
| 聊天 | 现成模块 chat（`roost module add chat`）：世界频道与私聊。群组频道需手写 | 模块 chat；game-demo“聊天”用的就是它 |
| 公会、联盟（跨进程 / 跨服） | alliance 模块：申请、审批、踢人、转让、末位退出解散都走 RPC，只有跨域扣费才走 Saga | alliance 模块与 game-demo“公会 = alliance 服务”；SLG 夹具的联盟活动联合链路 |
| 定时活动、跨服活动 | activity 模块共用一套阶段引擎：个人定时器、Remote 权威扫描。跨服汇聚可以接 service/activity | activity / activity_world / activity_alliance。具体的业务条件与奖励由工程定义 |
| 登录、账号、选服 | account 服务负责渠道身份到账号、账号与玩家号的映射，以及全部票据。现成模块 login（连同 account_auth）负责握手时把票据交给 account、开发令牌登录、用 `cmd/accountctl` 登记区服。现成模块 portal 是 account 进程上的 HTTP 入口：登录、区服清单与推荐、进服。角色名与玩家数据由游戏服建（enter 的 `EnterCreate`）。渠道验签需手写 | 模块 login、portal、enter；game-demo“登录与凭据”，它用的是另一条老路：account 的 `CreateRole` / `SelectRole` |
| 角色名、公会名全服唯一 | directory 服务的两阶段占名。敏感词需手写业务 | [Service 领域能力](guide/09-services.md)的“关键业务边界”一节 |
| 支付回调 | 业务 HTTP 路由 + platform 服务（把回调换成恰好一次发货）。渠道验签需手写 | 合成休闲夹具的签名广告回调（模拟） |
| GM 命令、热更配置 | GM / 运维命令（admin 命令表）；配置表与热更（`configdata.reload`） | game-demo“GM 运维面”；[配置与数据表](guide/07-config.md)的“运行中重载”一节 |
| 技能、Buff 与怪物 AI | skill 与 combat + 属性；行为与 actionflow + AI + 移动 + 实体心跳 | game-demo“技能目录”“怪物”“移动”；MMORPG 夹具的战斗与 Buff |
| 关卡、波次 | level 组件，或房间实体加定时器推进 | 合作塔防夹具；`scripts/testdata/level` |
| 可编辑地形、建造 | terrain 底座 + 多实体事务 + 按命名空间分开计的同步。模块装法见 [scene](../../modules/scene/README.md) 与 [terrain](../../modules/terrain/README.md) 的 README | game-demo“可编辑地形与建筑” |
| 合服、数据结构变更上线 | 合服（别名合服）；schema 版本 + 离线迁移 | [Player 跨机迁移](PLAYER-MIGRATION.md)的“合服”一节；game-demo“schema 迁移与 sid 搬机” |
| 压测 | Robot；`scripts/perf/` 下的同机对照脚本 | game-demo“机器人压测”；[Robot](ROBOT.md) |
| 好友、黑名单 | 现成模块 friends（`roost module add friends`）：同服申请、同意、删除、黑名单。双边动作要求双方都在本进程在线，没有离线申请，也没有跨服好友 | [好友模块](../../modules/friends/README.md) |
| 无缝大世界、FPS、状态同步的 MOBA / RTS | 无缝大世界用 cellworld 按固定分区做，容量没有达标；FPS 不建议；状态同步的 MOBA / RTS 暂缓 | 见[框架没有或不适合的需求](#框架没有或不适合的需求) |

## 限制

### 部署与平台

- 代码热补丁基于 Go plugin，在 darwin、linux、freebsd 以外的平台加载插件会直接报不支持；Linux 上的插件加载没有在真实机器上演练过，上线前先在目标环境验证。
- 跨机高可用和断电场景没有验收，现有测试只覆盖本机集群和 loopback；生成的部署基线也没有在这两类场景下演练过，生产部署前自己做这两类演练。
- 独立 Gate 和 relay 的多进程部署只在单机上跑过；跨机部署和容量要自己验证。
- Windows 只保证服务端能编译、CLI 能用，不保证能作为服务端运行平台。

### 路由 RPC

- 路由 RPC 的 Redis 路由登记只增不减：Remote 实体没有空闲卸载，每 10s 的续期量等于已加载的登记实体数，按玩家建的 Remote 实体长时间运行后会一直增长，容量规划时把它算进去。
- 路由 RPC 的 owner 进程死掉且同 sid 不再拉起时，登记过期后调用方仍会找到它，请求一直答 no responders（可重试），它名下的实体也转不走；要恢复就把这个 sid 重新拉起来。

### 同步与重连

- 独立 Gate 下 Lockstep 的追帧和快照不随链路放慢：快照按 `MatchConfig.Snapshots.UnpacedBytesPerTick`（缺省 16 KiB/Tick）固定节流。链路慢于这个速率又遇到大快照时，Gate 会断开连接，重连后从头重传，可能一直循环。把这个值设得低于最慢的目标链路。
- 跨 Gate 重连时，同一会话的两次握手只要有一次没带连接代号，就按 Bind 完成的先后替换，迟到的旧连接会顶掉新连接。框架自带的 Go、C#、C++ 与 TS 客户端运行库每次连接都自动带代号，自建客户端要照[客户端说明](../../client/README.md)自己带。
- 旧连接所在的 Gate 在发出 Bind 之前就慢了、旧 Bind 晚于新绑定确认才到达 Game 时，新连接会被断开一次，客户端重连一次即可恢复。
- 客户端重启前后系统时钟被往回拨时，新连接的 Bind 可能被拒一次，重连即可恢复。
- 两台设备用同一个 SessionID 交错登录时，留下的是被接受得更晚的那条连接，框架不另做裁决。

### 客户端

- 浏览器经 WebSocket 接入只在 Chromium 内核上跑过；Safari、Firefox 和移动浏览器上要自己验证。
- Unity WebGL 上客户端不调 `Pump` 就不发心跳，超过服务端的 `idle_timeout` 会被断开；用 `RoostClientDriver`，或自己每帧先调 `RoostPlatform.Poll()` 再调 `client.Pump()`。
- TS 客户端所在页面被浏览器冻结后，连接只能靠恢复后的自动重连回来。
- Go `robot` 的 `ws` 拨号器没有对玩家接入用过；Robot 压玩家接入请用 TCP。
- C# 开房间 SDK 只在 Unity WebGL 构建里跑过；桌面和移动 Player 上要自己验证。
- 导出给客户端的配置表 C# 代码没有在 Unity 里跑过；接入时先在目标 Unity 版本里编译和加载一遍。
- C# 客户端 SDK 没有在 Unity、Godot、Unreal 的全部版本和平台上验证过，真实引擎客户端的全矩阵也没有验收；上线前在目标引擎和平台上自己跑一遍。

### 服务与玩法包

- relay 没有按 IP 的连接限额，也不读 `X-Forwarded-For`，只靠 lobby 令牌、每连接帧率和房间人数上限保护；需要按来源限流时在前置负载均衡上做。
- 每个 match 分区的状态随“每秒成局人数 × `match.retention`”增长，单分区持续上限约 4500 人；超过时缩短 `match.retention` 或拆成更多分区。
- physicsroom 的容量数据只是测量值，不是上限结论；上线前按自己的负载压测。
- cellworld 千人同场时还达不到 50ms 的目标；它也没有在 Linux、跨机和 Redis HA 环境下验证过。
- terrain 只验证到纯逻辑底座；Unity 客户端、跨机部署和容量要自己验证。

### 业务模块与玩法验收

- `roost module verify` 的场景用替身提交器，通过只说明业务逻辑正确；真实依赖和崩溃恢复要另外验证。
- 13 类玩法脚本缺省离线运行、用替身提交器，只有设了 `ROOST_<玩法>_REAL=1` 才连真实依赖并测崩溃恢复；上线前要自己在真实依赖上验证。
- 业务模块没有卸载，分配过的号和存储键不回收；要去掉模块，按 `roost.yaml` 里 `modules.<name>` 的归属清单手工删。
- 换服（rehome）只在 macOS 单机跑过真实进程，独立 Gate、Linux 和跨机部署要自己验证。
- 登录（login）的独立 Gate 部署只在单机跑过真实进程，跨机部署要自己验证。
- 登录入口（portal）挂在 account 进程上监听的部署没有跑过真实进程，WebSocket 地址也没有经过真实进程和浏览器验证，上线前要自己验证。
- 登录入口 portal 是明文 HTTP、没有限流，对外要放在终止 TLS 的代理后面并自己加限流。
- game-demo 的渠道凭据和开发 token 只能在开发环境用，生产环境要换成自己的渠道验签。
