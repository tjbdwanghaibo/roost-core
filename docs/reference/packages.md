# 全包源码索引

本文索引 `roost-core` 中全部包含 Go 源码的包目录（共 272 个，排除 `testdata/`、`docs/` 与隐藏目录），用于快速定位包职责和对应设计/实现文档。能力矩阵与运行时边界分别见 [能力清单](capabilities.md) 与 [已知限制与验证边界](known-limits.md)。

## 目录分工

| 顶层目录 | 职责范围 |
| --- | --- |
| `.`（根包） | 仓库级架构守卫与指标/链接/跨包契约测试 |
| `framework` | App 生命周期、Entity、Nest、DataEngine、Sync、Remote Entity、Saga 等服务端核心机制 |
| `infra` | 网络传输（TCP/WS/Dual/Bus/NATS/etcd）、存储驱动（Mongo/Redis）、基础数据结构与观测组件 |
| `gameplay` | 可选玩法底座：心跳、移动、状态、技能战斗、AI 决策、关卡、地形、物理、CellWorld、WorldTBS |
| `service` | 托管与嵌入领域服务实现（account、activity、chat、directory、global、lobby、mail、match、physicsroom、platform、rank、relay、session） |
| `wiring` | 配置声明、依赖装配与服务启动接线（各 Mod 实现） |
| `codegen`、`cmd` | `roost` 项目与代码生成器及运维/诊断命令行工具 |
| `client`、`robot` | Go 客户端协议/开房间 SDK 与机器人压测框架 |
| `internal` | 仓库内部共享的配置解析、并发控制与跨包契约测试辅助 |
| `demo`、`modules` | `game-demo` 工程模板源码与 `roost module add` 业务模块源码 |
| `examples`、`scripts` | 示例程序、弱网/性能基准与物理对照工具 |

领域逻辑实现位于 `service/` 下，`wiring/` 仅负责将其接入 App。完整分层边界见[架构与目录边界](../getting-started/architecture.md)；如需随时重扫本仓库当前包目录，可执行：

```sh
git ls-files '*.go' | grep -vE '(^|/)testdata/|(^|/)docs/' | xargs -n1 dirname | sort -u
```

## 根包与 framework

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [.](../..) | 仓库级指标名门禁、依赖边界与全局契约测试 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [framework/app](../../framework/app) | App 引导、Mod 依赖排序、停机排空与单实例锁 | [App 与生命周期](../internals/01-app-lifecycle.md) |
| [framework/app/buildinfo](../../framework/app/buildinfo) | 编译版本与构建元信息暴露 | [App 与生命周期](../internals/01-app-lifecycle.md) |
| [framework/cache](../../framework/cache) | 分层缓存、回源与写穿辅助 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [framework/configdata](../../framework/configdata) | 强类型业务配置快照加载、校验与原子热更 | [配置、数据表与热更](../internals/07-config.md) |
| [framework/configdata/rules](../../framework/configdata/rules) | 配置表列级声明式校验规则 | [配置、数据表与热更](../internals/07-config.md) |
| [framework/dataengine](../../framework/dataengine) | 实体持久化数据契约：Mutation、提交记录、Tracker 与存储键检查 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [framework/dataengine/engine](../../framework/dataengine/engine) | DataEngine 运行时：WAL 准入、并行 Mongo 投影、Outbox 与卸载/交出 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [framework/entity](../../framework/entity) | 实体基类、DAO、伴生实体、常驻实体与 Remote 快照容器 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [framework/hotcode](../../framework/hotcode) | 基于 Go plugin 的代码热补丁加载与回退管理 | [配置、数据表与热更](../internals/07-config.md) |
| [framework/hotcode/plugintest](../../framework/hotcode/plugintest) | Go plugin 热补丁跨平台行为测试（darwin/linux/freebsd） | [其他包与公共基础设施](../internals/14-foundation.md) |
| [framework/internal/entitypermit](../../framework/internal/entitypermit) | 框架内部原生实体写许可传递机制 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [framework/manager](../../framework/manager) | 进程内单例后台管理器生命周期引擎 | [App 与生命周期](../internals/01-app-lifecycle.md) |
| [framework/nest](../../framework/nest) | 实体锁调度、三池执行、事务回滚、Await 与 pipelined 提交 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [framework/nest/entitytimer](../../framework/nest/entitytimer) | 按实体驱动的持久化定时器投递与重投 | [时间与定时器](../internals/10-time.md) |
| [framework/nest/nesttest](../../framework/nest/nesttest) | 基于真实 Nest 运行时的测试辅助 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [framework/nestwal](../../framework/nestwal) | 组提交预写日志（WAL）、分段回收、恢复与只读检查 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [framework/remoteentity](../../framework/remoteentity) | 跨进程托管实体的所有权、写准入、CAS 提交、路由登记与 Mirror 同步 | [Remote Entity 与 Mirror](../internals/05-remote-mirror.md) |
| [framework/saga](../../framework/saga) | 基于 JetStream 的分区长事务协调器、步骤消费者与冷副本投影 | [Saga 长事务](../internals/06-saga.md) |
| [framework/statslog](../../framework/statslog) | 周期运行时与实体数量统计采样 | [观测、安全与运维](../internals/11-observability.md) |
| [framework/sync/chunksync](../../framework/sync/chunksync) | 按区域聚合的版本化基线与增量同步 | [Chunk 同步与原生 PhysX](../gameplay/chunk-physics.md) |
| [framework/sync/entitysync](../../framework/sync/entitysync) | 服务端权威实体状态同步管理器、帧打包、预算与超额降级 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/entitysync/policy](../../framework/sync/entitysync/policy) | 同步策略实现：SelfView、Group、Direct、Interest 与 AOI/Block AOI | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/frame](../../framework/sync/frame) | 实体同步帧与信封线格式编解码 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/lockstep](../../framework/sync/lockstep) | 帧同步对局编排、冗余广播、历史追帧、快照恢复与哈希裁决 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/nettransport](../../framework/sync/nettransport) | 低层网络传输抽象与 KCP/UDP/QUIC/AEAD 传输实现 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/syncbus](../../framework/sync/syncbus) | 服务间带版本状态广播总线接口 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/syncbus/driver](../../framework/sync/syncbus/driver) | SyncBus 的 NATS Core / JetStream 驱动实现 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/syncbus/mirror](../../framework/sync/syncbus/mirror) | 基于 SyncBus 的镜像状态同步辅助 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [framework/sync/syncstream](../../framework/sync/syncstream) | 有界文件日志流与同步流导出 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |

## infra

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [infra/base/clock](../../infra/base/clock) | 业务时钟、逻辑偏移、业务时区与业务日计算 | [时间与定时器](../internals/10-time.md) |
| [infra/base/container](../../infra/base/container) | 常用基础集合与环形缓冲等数据结构 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/base/errcode](../../infra/base/errcode) | 全工程结构化错误码定义与查询 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/base/fctx](../../infra/base/fctx) | 携带请求、实体与追踪元数据的框架上下文 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [infra/base/featureflag](../../infra/base/featureflag) | 功能开关判断辅助 | [配置、数据表与热更](../internals/07-config.md) |
| [infra/base/fixedstep](../../infra/base/fixedstep) | 在调用者 owner 线程驱动的固定步长节拍时钟（不自建协程、不跳帧） | [时间与定时器](../core/time-and-timers.md) |
| [infra/base/goroutine](../../infra/base/goroutine) | 带 panic 恢复与生命周期追踪的协程包装 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [infra/base/index](../../infra/base/index) | 通用内存索引结构 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/base/lifecycle](../../infra/base/lifecycle) | 启动与停机生命周期钩子编排 | [App 与生命周期](../internals/01-app-lifecycle.md) |
| [infra/base/lock](../../infra/base/lock) | 分布式锁接口与键锁原语 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [infra/base/misc](../../infra/base/misc) | 哈希混合（SplitMix64）等基础工具函数 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/base/safemap](../../infra/base/safemap) | 并发安全分片 Map | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/base/security](../../infra/base/security) | HMAC 签名、令牌校验等安全基础原语 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/base/spatial](../../infra/base/spatial) | 2D/3D 点、矩形、网格与空间索引原语 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [infra/base/timer](../../infra/base/timer) | 由宿主驱动的无锁最小堆定时器调度器 | [时间与定时器](../internals/10-time.md) |
| [infra/base/worker](../../infra/base/worker) | 有界任务队列与工作池实现 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [infra/network/bus](../../infra/network/bus) | 服务间消息总线、去重收件箱、死信队列与 JetStream RPC | [Remote Entity 与 Mirror](../internals/05-remote-mirror.md) |
| [infra/network/bus/orderedpush](../../infra/network/bus/orderedpush) | Core NATS 有序单向推送流序号判定与丢尾检测纯逻辑原语 | [独立 Gate 单向下行与丢尾检测](../networking/gateway-implementation.md#46-单向下行与丢尾检测) |
| [infra/network/dualconn](../../infra/network/dualconn) | Gate Dual Wire v4 传输：TCP 与 KCP/UDP 共享会话、双通道（Realtime/Bulk）与无感接管 | [Gate Dual 传输设计与接入](../networking/gateway-dual-transport.md) |
| [infra/network/dualconn/internal/kcp](../../infra/network/dualconn/internal/kcp) | `dualconn` 专用的单 owner 有界 KCP 协议核心（基于 kcp-go v5.6.72 固定封装） | [KCP 核心边界](../../infra/network/dualconn/internal/kcp/README.md) |
| [infra/network/etcd](../../infra/network/etcd) | etcd 服务发现、租约与 KV 抽象接口 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/network/etcd/driver](../../infra/network/etcd/driver) | etcd 客户端、服务注册发现与分布式租约驱动 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/network/gateway](../../infra/network/gateway) | 玩家接入层核心：TCP/WS/Dual 监听、RS v2 帧协议、限流、出站预算与 Gate 转发 | [Gate 与 Game 接入](../networking/gateway.md) |
| [infra/network/httpclient](../../infra/network/httpclient) | 带超时与基础保护的外部 HTTP 客户端封装 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/network/httpserver](../../infra/network/httpserver) | 通用 HTTP 服务器生命周期与优雅停机封装 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/network/nats](../../infra/network/nats) | NATS Core 与 JetStream 客户端抽象接口 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/network/nats/driver](../../infra/network/nats/driver) | NATS 连接、RPC 与 JetStream 消费者驱动实现 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [infra/network/ownerroute](../../infra/network/ownerroute) | 基于实体所有权的跨进程请求寻址与重定向支持 | [Remote Entity 与 Mirror](../internals/05-remote-mirror.md) |
| [infra/network/playeraccess](../../infra/network/playeraccess) | 与传输无关的玩家协议注册表与类型化派发层 | [玩家协议教程](../networking/player-access.md) |
| [infra/network/servicerpc](../../infra/network/servicerpc) | 服务间 RPC 错误分类、超时控制与路由改投客户端 | [Service 领域能力](../internals/09-services.md) |
| [infra/network/webroute](../../infra/network/webroute) | 代码生成业务 HTTP 路由的运行时中间件与错误映射 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/network/wsconn](../../infra/network/wsconn) | Gate 与 Relay 共用的 WebSocket 升级、Origin 白名单与代理源 IP 解析 | [Gate 与 Game 接入](../networking/gateway.md) |
| [infra/observe/admin](../../infra/observe/admin) | 运维管理命令注册表、执行审计与结果分类 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/observe/failurelog](../../infra/observe/failurelog) | 基于 Redis 有界列表的失败记录持久化与裁剪 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/observe/health](../../infra/observe/health) | 并发健康检查注册表、超时控制与降级汇总 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/observe/log](../../infra/observe/log) | 结构化日志、文件分片轮转与上下文透传 | [观测、安全与运维](../internals/11-observability.md) |
| [infra/observe/metrics](../../infra/observe/metrics) | Counter/Gauge/Duration/Histogram 注册表、基数保护与 Prometheus 导出 | [指标清单](../operations/observability.md) |
| [infra/observe/ops](../../infra/observe/ops) | 运维 HTTP 服务端点（`/healthz`、`/readyz`、`/metrics`、`/statsz`、`/admin/*`） | [观测、安全与运维](../internals/11-observability.md) |
| [infra/observe/servicemetrics](../../infra/observe/servicemetrics) | 领域服务事件指标上报器默认实现 | [Service 领域能力](../internals/09-services.md) |
| [infra/physics/jolt](../../infra/physics/jolt) | 原生 Jolt C++/cgo 物理世界封装（需 `-tags jolt`） | [Jolt 权威副本](../services/jolt-dungeon.md) |
| [infra/physics/physx](../../infra/physics/physx) | 原生 PhysX C++/cgo 封装（需 `-tags physx`） | [Chunk 同步与原生 PhysX](../gameplay/chunk-physics.md) |
| [infra/storage/migration](../../infra/storage/migration) | 按版本链登记与执行离线数据迁移步骤的通用工具 | [业务 Schema 变更手册](../operations/schema-migration.md) |
| [infra/storage/mongo](../../infra/storage/mongo) | MongoDB 集合操作、批量写与事务抽象接口 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/mongo/driver](../../infra/storage/mongo/driver) | MongoDB 驱动封装与主从切换索引重试 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/mongo/mongotest](../../infra/storage/mongo/mongotest) | 内存模拟 MongoDB 过滤器与集合，供离线测试使用 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/redis](../../infra/storage/redis) | Redis 命令、脚本与键操作抽象接口 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/redis/driver](../../infra/storage/redis/driver) | Redis 单机/集群驱动实现 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/redis/redistest](../../infra/storage/redis/redistest) | 真实 Redis 测试键隔离与自动清理辅助 | [DataEngine 持久化](../internals/03-dataengine.md) |
| [infra/storage/versionstore](../../infra/storage/versionstore) | 基于 CAS 与写令牌的版本化 KV 存储抽象 | [DataEngine 持久化](../internals/03-dataengine.md) |

## gameplay

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [gameplay/actionflow](../../gameplay/actionflow) | 实体动作组编排、抢占取代、冻结与行为控制器 | [时间与定时器](../core/time-and-timers.md) |
| [gameplay/ai](../../gameplay/ai) | 实体 AI 策略接口、行为树节点与黑板 | [时间与定时器](../core/time-and-timers.md) |
| [gameplay/ai/decision](../../gameplay/ai/decision) | 配置驱动（`roost.ai.decision/v1`）的事件与节拍决策内核 | [配置驱动的实体 AI](../gameplay/ai-decisions.md) |
| [gameplay/attribute](../../gameplay/attribute) | 整数属性 ID、分层容器、派生公式与快照基座 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/battleasset](../../gameplay/battleasset) | 离线骨骼动作战斗球代理（v1）加载、校验与相对运动扫掠判定 | [离线骨骼提取工具](../../tools/battleasset/README.md) |
| [gameplay/cellworld](../../gameplay/cellworld) | 固定网格分区大世界：Cell/Ghost 权威、跨格交接、共享写授权与容错恢复 | [CellWorld](../../gameplay/cellworld/README.md) |
| [gameplay/fpsarena](../../gameplay/fpsarena) | 单区权威 FPS 战斗世界：BVH 几何查询、历史回溯 Trace、飞行弹体与可变掩体 | [大地图 FPS 权威评估](../performance/fps-authority-60-30.md) |
| [gameplay/fpsnpc](../../gameplay/fpsnpc) | 基于导航与场地状态的权威 FPS 场景 NPC 意图生成器 | [大地图 FPS 权威评估](../performance/fps-authority-60-30.md) |
| [gameplay/fpsrep](../../gameplay/fpsrep) | FPSR v1 可靠连接采样复制：64 m 空间 AOI、分档字段增量与 CRC-32C 链式校验 | [FPSR v1 复制协议](../../gameplay/fpsrep/README.md) |
| [gameplay/heartbeat](../../gameplay/heartbeat) | 按实体 50ms～60s 十档心跳驱动与批处理投递 | [时间与定时器](../internals/10-time.md) |
| [gameplay/heartbeat/internal/bench](../../gameplay/heartbeat/internal/bench) | 心跳时间轮与最小堆调度性能对照基准 | [时间与定时器](../internals/10-time.md) |
| [gameplay/level](../../gameplay/level) | 配置驱动的多阶段关卡组件：事件/条件/动作、变量作用域与结算回执 | [通用关卡组件](../gameplay/level-component.md) |
| [gameplay/movement](../../gameplay/movement) | 实体地图坐标、朝向、寻路路径与跟随移动推进 | [时间与定时器](../internals/10-time.md) |
| [gameplay/navasset](../../gameplay/navasset) | `roost.navmesh` v1 静态烘焙地面加载校验、三维 BVH、有向门寻路与逐 tick 行走判定 | [navasset README](../../gameplay/navasset/README.md) |
| [gameplay/navbake](../../gameplay/navbake) | 经 `roost-navbake` 外部进程执行分块地面导航烘焙、tile 缓存管理与增量更新 | [roost-navbake README](../../tools/navrecast/README.md) |
| [gameplay/navmanager](../../gameplay/navmanager) | 按帧固定不可变导航快照、有界异步寻路/重烘池与 CAS 冲突检测 | [navmanager README](../../gameplay/navmanager/README.md) |
| [gameplay/physics](../../gameplay/physics) | 固定步长物理世界封装、多刚体角色与状态提交交接 | [Chunk 同步与原生 PhysX](../gameplay/chunk-physics.md) |
| [gameplay/regionsummary](../../gameplay/regionsummary) | 普通地图远景缩放区域层：公开地标明细与区域计数聚合 | [普通地图的区域层](../gameplay/region-summary.md) |
| [gameplay/skill](../../gameplay/skill) | 技能 JSON 编译器、确定性执行运行时、被动派发与衍生物管理 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/combat](../../gameplay/skill/combat) | 战斗伤害与属性结算规则引擎 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/combatcomponent](../../gameplay/skill/combatcomponent) | 将技能运行时与战斗状态绑定到实体的组件封装 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/examples/combat](../../gameplay/skill/examples/combat) | 技能与战斗管线独立运行示例 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/examples/fireball](../../gameplay/skill/examples/fireball) | 火球技能编译与执行示例 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/examples/statusbridge](../../gameplay/skill/examples/statusbridge) | 技能状态、属性修正与确定性掷点桥接示例 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/integration/sync-e2e](../../gameplay/skill/integration/sync-e2e) | 技能执行与状态同步端到端集成测试 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [gameplay/skill/skillcompose](../../gameplay/skill/skillcompose) | 已编译技能 Program 的组合契约构造与校验 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/skill/skillsync](../../gameplay/skill/skillsync) | 技能表现状态帧同步打包与指标导出 | [游戏技能、战斗与空间](../internals/08-skill.md) |
| [gameplay/state](../../gameplay/state) | 按来源计数的实体状态位（定身、沉默、无敌等）与门控检查 | [时间与定时器](../internals/10-time.md) |
| [gameplay/terrain](../../gameplay/terrain) | 2.5D 高度场可编辑地形纯逻辑底座：块坐标、地形包、笔刷与行走判定 | [可编辑地形底座](../../gameplay/terrain/README.md) |
| [gameplay/timedomain](../../gameplay/timedomain) | 场景/房间级局部时间域（倍速、慢放、暂停） | [时间与定时器](../internals/10-time.md) |
| [gameplay/worldtbs](../../gameplay/worldtbs) | 大世界跨区域并行回合战斗结算引擎，支持 `SkillCombatV1` / `SkillCombatV2` 与从当前状态新建交战（不跨重启续战） | [WorldTBS 区域并行回合战斗](../gameplay/world-tbs.md) |
| [gameplay/worldtbs/examples/fieldbattle](../../gameplay/worldtbs/examples/fieldbattle) | WorldTBS 跨区野战、增援与撤退参考样例 | [WorldTBS 参考战斗回放](../gameplay/world-tbs-replay.md) |
| [gameplay/worldtbs/skillbattle](../../gameplay/worldtbs/skillbattle) | 进程内技能战役编排：衔接 `skillcast` 与 WorldTBS 结算，支持冻结齐射、中断放弃与显式 C3 内存候选模式 | [WorldTBS 区域并行回合战斗](../gameplay/world-tbs.md) |
| [gameplay/worldtbs/skillcast](../../gameplay/worldtbs/skillcast) | WorldTBS 确定性技能施法控制器与同步 charge 宿主，按逻辑回合推进技能 Runtime | [WorldTBS 区域并行回合战斗](../gameplay/world-tbs.md) |

## service

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [service/account](../../service/account) | 渠道鉴权、会话与进服票据、选角建角、别名合服与单玩家换服状态机 | [Service 领域能力](../internals/09-services.md) |
| [service/activity](../../service/activity) | 跨服活动组协调、阶段窗口、进度账本与确认投递 | [Service 领域能力](../internals/09-services.md) |
| [service/chat](../../service/chat) | 世界/私聊等频道消息发布、历史存储与系统公告 | [Service 领域能力](../internals/09-services.md) |
| [service/directory](../../service/directory) | 两阶段全局唯一名字预留、提交与释放目录 | [Service 领域能力](../internals/09-services.md) |
| [service/dungeon](../../service/dungeon) | 可选进程内固定步长 Jolt 权威战斗实例管理（`-tags jolt`） | [Jolt 权威副本](../services/jolt-dungeon.md) · [建场契约](../../service/dungeon/README.md) |
| [service/fpsroom](../../service/fpsroom) | 60 Hz 单区权威 FPS 房间宿主与 30 Hz 分档复制发布循环 | [service/fpsroom README](../../service/fpsroom/README.md) |
| [service/fpsroom/managed](../../service/fpsroom/managed) | 托管多局 FPS 权威世界与有界席位/输入/输出生命周期管理 | [service/fpsroom README](../../service/fpsroom/README.md) |
| [service/global](../../service/global) | 区服与全局实例的静态路由绑定与迁移协调 | [Service 领域能力](../internals/09-services.md) |
| [service/lobby](../../service/lobby) | 开房间大厅服务：HTTP 建房/列房/入房、Relay 分配与房间令牌签发 | [大厅服 Lobby](../networking/lobby.md) |
| [service/mail](../../service/mail) | 邮箱信封、三段式幂等领取与全服/分服广播邮件 | [Service 领域能力](../internals/09-services.md) |
| [service/match](../../service/match) | 按分区分键排队、弹性人数原子成局与取消 | [Service 领域能力](../internals/09-services.md) |
| [service/physicsroom](../../service/physicsroom) | 固定 owner 的瞬态物理房间服务与多刚体增量帧同步 | [物理房间手册](../services/physics-room.md) |
| [service/platform](../../service/platform) | 渠道凭证换会话与支付回调恰好一次订单落库 | [Service 领域能力](../internals/09-services.md) |
| [service/rank](../../service/rank) | 幂等排行榜分数提交、分页与个人排名查询 | [Service 领域能力](../internals/09-services.md) |
| [service/relay](../../service/relay) | 房主作 Host 的透明帧转发服：普通房限额与换主快照转存，及可选 DL1 交付扩展房与 JetStream 跨 Relay 接管 | [转发服 Relay](../networking/relay.md) |
| [service/relay/delivery](../../service/relay/delivery) | DL1 可靠交付扩展房账本状态机、成员份额流控、`After` 校验与 `DLJ2` 镜像编解码 | [Relay 消息交付设计](../networking/relay-delivery.md) |
| [service/relay/token](../../service/relay/token) | Lobby 签发、Relay 校验的短期房间连接凭证编解码 | [转发服 Relay](../networking/relay.md) |
| [service/relayload](../../service/relayload) | Relay 按租约隔离的 Redis 房间负载样本存储与读取 | [区服状态运维手册](../operations/server-state-storage.md) |
| [service/session](../../service/session) | 副本/对局运行实例管理：单活约束与资源恰好释放一次 | [Service 领域能力](../internals/09-services.md) |

## wiring

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [wiring](../../wiring) | Wiring 层跨 Mod 配置与装配守卫测试 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [wiring/account](../../wiring/account) | Account 托管服务 Mod、客户端访问器与合服防误启守卫（`ServingGuardMod`） | [Service 领域能力](../internals/09-services.md) |
| [wiring/activity](../../wiring/activity) | Activity 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/chat](../../wiring/chat) | Chat 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/configdata](../../wiring/configdata) | 配置表加载、重载与管理命令接入 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/dataengine](../../wiring/dataengine) | DataEngine、逻辑库名映射、Reliable/BestEffort Effect 消费装配 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/directory](../../wiring/directory) | 全局名字目录嵌入 Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/entitylifecycle](../../wiring/entitylifecycle) | 实体 Get/Create/GetOrCreate/Destroy 显式生命周期运行时边界 | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/entitytimer](../../wiring/entitytimer) | 实体持久定时器驱动接入 App Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/etcd](../../wiring/etcd) | etcd 客户端、服务注册发现与单实例锁后端 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/examples/split](../../wiring/examples/split) | 多进程拆分部署的 Wiring 接线示例 | [Service 领域能力](../internals/09-services.md) |
| [wiring/fpsroute](../../wiring/fpsroute) | 将 FPS 托管权威世界与 Gate 会话路由及 NATS 有序推送接线装配 | [wiring/fpsroute README](../../wiring/fpsroute/README.md) |
| [wiring/fpsroute/routetest](../../wiring/fpsroute/routetest) | 带逐角色 ACL 的私有回环 `nats-server` 集成测试辅助（仅测试用） | [wiring/fpsroute README](../../wiring/fpsroute/README.md) |
| [wiring/gate](../../wiring/gate) | 独立 Gate 服务 Mod（TCP/WS/Dual）与 Game Ingress 传输装配 | [Gate 与 Game 接入](../networking/gateway.md) |
| [wiring/global](../../wiring/global) | Global 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/heartbeat](../../wiring/heartbeat) | 实体心跳驱动接入 App Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/integration](../../wiring/integration) | 基于真实依赖的跨服务 Wiring 集成测试 | [Service 领域能力](../internals/09-services.md) |
| [wiring/integration/relaydeliveryrecovery](../../wiring/integration/relaydeliveryrecovery) | DL1 可接管房在隔离 JetStream/Redis/etcd 环境下杀死 Relay 进程后的跨进程同房接管演练 | [DL1 接管演练 README](../../wiring/integration/relaydeliveryrecovery/README.md) |
| [wiring/integration/relayloadinterop](../../wiring/integration/relayloadinterop) | 双 Relay 与 Lobby 的真实回环负载样本、租约隔离与故障验收套件 | [Relay 负载验收 README](../../wiring/integration/relayloadinterop/README.md) |
| [wiring/internal/configschemagen](../../wiring/internal/configschemagen) | 将 App 与各 Mod 的配置声明导出为生成器校验元数据 | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/lobby](../../wiring/lobby) | Lobby 大厅服接入 App Mod | [大厅服 Lobby](../networking/lobby.md) |
| [wiring/lock](../../wiring/lock) | 分布式锁服务 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/mail](../../wiring/mail) | Mail 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/manager](../../wiring/manager) | 进程内单例 Manager 引擎接入 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/match](../../wiring/match) | Match 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/mods](../../wiring/mods) | Registry 能力常量名与 Mod 标识统一定义 | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/modulehost](../../wiring/modulehost) | 已安装业务模块的按依赖顺序启停宿主 | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/mongo](../../wiring/mongo) | MongoDB 连接与副本集健康检查 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/nats](../../wiring/nats) | NATS / JetStream 连接与总线客户端 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/nest](../../wiring/nest) | Nest 调度引擎、三池配置与停机接入 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/ops](../../wiring/ops) | 运维 HTTP 端点、探针与管理命令鉴权配置 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/physicsroom](../../wiring/physicsroom) | 物理房间服务端与 Game 侧客户端装配 Mod | [物理房间手册](../services/physics-room.md) |
| [wiring/physicsroom/cmd/physicsroom-local](../../wiring/physicsroom/cmd/physicsroom-local) | 物理房间本机三进程标准启动入口 | [物理房间手册](../services/physics-room.md) |
| [wiring/platform](../../wiring/platform) | Platform 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/rank](../../wiring/rank) | Rank 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/redis](../../wiring/redis) | Redis 连接与健康检查 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/relay](../../wiring/relay) | Relay 转发服接入 App Mod | [转发服 Relay](../networking/relay.md) |
| [wiring/remoteentity](../../wiring/remoteentity) | Remote Entity 与 Mirror 装配、路由种类与归属守卫 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/roomrun](../../wiring/roomrun) | 将业务 Room 生命周期与 Lobby/Relay、PhysX/Jolt 及 FPS 后端绑定运行的装配层 | [wiring/roomrun README](../../wiring/roomrun/README.md) |
| [wiring/saga](../../wiring/saga) | Saga 协调器、步骤运行时与 Mongo 事务期限探针 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/selfsync](../../wiring/selfsync) | 玩家自身视图同步、连接推送拒收处理与滞留监测 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/session](../../wiring/session) | Session 托管服务与客户端 Wiring Mod | [Service 领域能力](../internals/09-services.md) |
| [wiring/sidmerge](../../wiring/sidmerge) | 合服（别名合服）前置检查、按 sid 分库数据搬迁与回退核心逻辑 | [静态 Player 迁移与合服](../operations/player-migration.md) |
| [wiring/statslog](../../wiring/statslog) | 周期运行时与实体统计日志 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/syncbus](../../wiring/syncbus) | SyncBus 服务间状态广播 Mod | [Wiring 装配](../internals/13-wiring.md) |
| [wiring/web](../../wiring/web) | 业务 HTTP 路由服务器与请求指标中间件 Mod | [Wiring 装配](../internals/13-wiring.md) |

## codegen 与 cmd

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [cmd/glsvet](../../cmd/glsvet) | 面向 Roost 工程的静态规则检查器（锁域、时间、并发等） | [Codegen 与工程工具](../internals/12-codegen.md) |
| [cmd/fpsarena](../../cmd/fpsarena) | 独立回环 FPS 权威房演示与四种复制策略对比基准命令 | [大地图 FPS 权威评估](../performance/fps-authority-60-30.md) |
| [cmd/mongocheck](../../cmd/mongocheck) | MongoDB 副本集版本与部署前提预检工具 | [DataEngine 手册](../core/dataengine.md) |
| [cmd/navtool](../../cmd/navtool) | 离线导航包校验、走廊查询与调用 `roost-navbake` 局部重烘验证命令行 | [navasset README](../../gameplay/navasset/README.md) |
| [cmd/walinspect](../../cmd/walinspect) | 停机 WAL 只读巡检、排空确认与隔离副本导出工具 | [DataEngine 手册](../core/dataengine.md) |
| [cmd/worldtbs-replay](../../cmd/worldtbs-replay) | WorldTBS 跨区野战参考样例回放命令行 | [WorldTBS 参考战斗回放](../gameplay/world-tbs-replay.md) |
| [codegen/cmd/attribute](../../codegen/cmd/attribute) | 独立属性 profile 代码生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/cfggen](../../codegen/cmd/cfggen) | 独立 YAML schema 配置表绑定生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/dao](../../codegen/cmd/dao) | 独立 DAO 持久、回滚与同步增量代码生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/entity](../../codegen/cmd/entity) | 独立 Entity、伴生关系与生命周期代码生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/errcode](../../codegen/cmd/errcode) | 独立错误码查重与 CSV 导出命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/nest](../../codegen/cmd/nest) | 独立 Nest handler 分发包装与 Sender 生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/project](../../codegen/cmd/project) | 独立工程脚手架生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/protocol](../../codegen/cmd/protocol) | 独立 Protobuf、消息号与客户端协议导出命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/roost](../../codegen/cmd/roost) | `roost` 统一 CLI 入口（project、add、generate、module、config、client 等） | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/servicerpc](../../codegen/cmd/servicerpc) | 独立跨进程服务 RPC 传输与客户端生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/tablegen](../../codegen/cmd/tablegen) | 独立 Go metadata + CSV 配置表代码与 JSON 生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/cmd/webroute](../../codegen/cmd/webroute) | 独立业务 HTTP 路由绑定生成命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/attribute](../../codegen/internal/attribute) | 属性生成器核心实现 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/cfggen](../../codegen/internal/cfggen) | YAML 配置表绑定生成器核心实现 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/dao](../../codegen/internal/dao) | DAO 解析、store 键基线告警、BSON 与同步 PB 生成器核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/entity](../../codegen/internal/entity) | Entity、伴生清单、同步视图与生命周期生成器核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/entityowner](../../codegen/internal/entityowner) | 解析 `//roost:entity service=` 实体归属服务声明 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/errcode](../../codegen/internal/errcode) | 错误码解析、编号范围校验与导出核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/genutil](../../codegen/internal/genutil) | 各生成器共用的源码读写与格式化辅助 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/marker](../../codegen/internal/marker) | `//roost:*` 源码注释标记统一词法与语法解析 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/nest](../../codegen/internal/nest) | Nest handler、锁档与类型化 Sender 生成器核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/project](../../codegen/internal/project) | Go module 元数据发现与工程路径定位 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/protocol](../../codegen/internal/protocol) | 协议解析、Proto 渲染与多语言客户端代码导出核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/registry](../../codegen/internal/registry) | 跨生成器共享的包与符号注册索引 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/roost](../../codegen/internal/roost) | `roost` CLI 全量命令实现：工程管理、配方、模块安装器、诊断、配置检查与兼容性门禁 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/roost/cmd/attributeruntime](../../codegen/internal/roost/cmd/attributeruntime) | 输出工程属性运行时模板文件的内部辅助命令 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/servicerpc](../../codegen/internal/servicerpc) | 服务 RPC 服务端分发、路由包装与客户端生成核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/tablegen](../../codegen/internal/tablegen) | CSV/JSON 配置表与客户端 C# 配置读取器生成核心 | [Codegen 与工程工具](../internals/12-codegen.md) |
| [codegen/internal/webroute](../../codegen/internal/webroute) | `//roost:web` HTTP 路由解析与注册代码生成核心 | [Codegen 与工程工具](../internals/12-codegen.md) |

## client 与 robot

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [client/dotnet/Roost.Client.Terrain.Tests/Fixtures](../../client/dotnet/Roost.Client.Terrain.Tests/Fixtures) | 生成供 C# 地形单元测试校验的交叉比对测试样本 | [可编辑地形底座](../../gameplay/terrain/README.md) |
| [client/relay](../../client/relay) | 开房间场景 Go 客户端 SDK（Lobby HTTP 与 Relay TCP，支持普通房与可选 DL1 可靠交付） | [开房间 Go SDK](../../client/relay/README.md) |
| [client/relay/besteffort](../../client/relay/besteffort) | 普通房主制 Relay 可选客户端辅助：按玩法历史与来源任期缓存连续关键结果以支撑换主尽力恢复 | [普通房主制尽力恢复](../networking/relay-hosted-recovery.md) |
| [client/wire](../../client/wire) | 客户端 RS v2 线协议帧与连接代号信封 Go 实现 | [Sync、Lockstep 与客户端](../internals/04-sync.md) |
| [client/wire/sessroute](../../client/wire/sessroute) | Gate 会话路由公共声明、PB 编解码、载荷预算与多组目录校验 | [Gate 会话路由 SDK](../../client/wire/sessroute/README.md) |
| [client/wire/sessroute/cmd/routegate](../../client/wire/sessroute/cmd/routegate) | 经真实 Gate TCP 收发会话路由与 FPS 输入/帧的交互式验收命令行 | [Gate 会话路由 SDK](../../client/wire/sessroute/README.md) |
| [client/wire/sessroute/gateclient](../../client/wire/sessroute/gateclient) | 基于 RS v2 TCP 的 Gate 会话路由与 FPS 句柄客户端 SDK | [Gate 会话路由 SDK](../../client/wire/sessroute/README.md) |
| [robot](../../robot) | 机器人验收与压测框架顶层装配与拨号注册 | [Robot 指南](../genres/robot.md) |
| [robot/action](../../robot/action) | 机器人可组合阻塞动作原语 | [Robot 指南](../genres/robot.md) |
| [robot/loadtest](../../robot/loadtest) | 负载测试任务管理、历史记录与分位阈值裁决 | [Robot 指南](../genres/robot.md) |
| [robot/protocol](../../robot/protocol) | 机器人消息号与编解码注册表 | [Robot 指南](../genres/robot.md) |
| [robot/runner](../../robot/runner) | k6 风格分阶段并发机器人调度器 | [Robot 指南](../genres/robot.md) |
| [robot/scenario](../../robot/scenario) | 机器人阻塞式行为树剧本编排 | [Robot 指南](../genres/robot.md) |
| [robot/session](../../robot/session) | 机器人单连接会话、请求关联、超时与指标记录 | [Robot 指南](../genres/robot.md) |
| [robot/transport](../../robot/transport) | 机器人 TCP、WebSocket 与 Dual 传输拨号器 | [Robot 指南](../genres/robot.md) |

## internal

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [internal/companioncontract](../../internal/companioncontract) | 伴生实体创建、加载、删除与事务契约测试套件 | [Entity 伴生](../core/entity-companions.md) |
| [internal/configfile](../../internal/configfile) | 服务配置文件读取与 `config.includes` 叠加层解析 | [配置、数据表与热更](../internals/07-config.md) |
| [internal/configschema](../../internal/configschema) | 配置键结构声明、类型校验与生产门禁规则引擎 | [配置、数据表与热更](../internals/07-config.md) |
| [internal/fpsarenacheck](../../internal/fpsarenacheck) | 80 席真实回环 TCP 下 FPS 复制字节、频率及时性与单席限带验收套件 | [大地图 FPS 权威评估](../performance/fps-authority-60-30.md) |
| [internal/hoptrace](../../internal/hoptrace) | Saga 原生步骤关键路径逐跳耗时追踪辅助 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [internal/nativelockcontract](../../internal/nativelockcontract) | 原生实体与锁组公开 API 并发安全契约测试 | [Nest 调度与实体](../internals/02-nest-entity.md) |
| [internal/operation](../../internal/operation) | 可取消且支持停机排空等待的在途调用追踪 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [internal/peergroupcontract](../../internal/peergroupcontract) | 对等实体组事务与并发契约测试套件 | [对等实体组](../core/entity-peer-groups.md) |
| [internal/rangecontract](../../internal/rangecontract) | 容器遍历回调语义的通用契约测试辅助 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [internal/relaydeliverytest](../../internal/relaydeliverytest) | DL1 会话房真实回环 TCP 交付回归、逐席时间线审计与本机基准测试套件 | [DL1 真实 TCP 回归 README](../../internal/relaydeliverytest/README.md) |
| [internal/relayheaderstudy](../../internal/relayheaderstudy) | 普通 Relay SH1 外层短头离线编码对照与单帧编解码微基准 | [离线编码对照 README](../../internal/relayheaderstudy/README.md) |
| [internal/serverstateinterop](../../internal/serverstateinterop) | 新部署区服状态（etcd 区服卡/端点 + Redis 统计 + Portal）生成工程回环验收 | [回环验收 README](../../internal/serverstateinterop/README.md) |
| [internal/stopcontract](../../internal/stopcontract) | 可停机组件（Ingress/Mod）通用停机契约测试骨架 | [App 与生命周期](../internals/01-app-lifecycle.md) |

## demo、modules、examples 与 scripts

| 包路径 | 职责说明 | 相关文档 |
| --- | --- | --- |
| [demo](../../demo) | 嵌入并导出 `roost project new -template game-demo` 完整参考工程模板 | [game-demo 说明](../../demo/README.md) |
| [examples/configgen](../../examples/configgen) | YAML meta 定义到强类型配置加载的完整示例 | [配置、数据表与热更](../internals/07-config.md) |
| [examples/configgen/cfg](../../examples/configgen/cfg) | `configgen` 示例生成的强类型配置包 | [配置、数据表与热更](../internals/07-config.md) |
| [examples/lubanreal](../../examples/lubanreal) | 外部 Luban 工具链配置表接入示例 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [examples/lubanreal/gen](../../examples/lubanreal/gen) | Luban 示例生成的 Go 数据结构 | [其他包与公共基础设施](../internals/14-foundation.md) |
| [examples/robotdemo](../../examples/robotdemo) | 机器人框架回环 TCP 端到端演示程序 | [Robot 指南](../genres/robot.md) |
| [modules](../../modules) | 嵌入并导出 `roost module add` 全部 56 个业务模块与 3 个配方模板 | [业务模块目录](../../modules/README.md) |
| [scripts/client/weaknet-bench](../../scripts/client/weaknet-bench) | 经真实 Gate 对照 TCP 与 Dual（Go 及 C ABI native）弱网延迟与恢复的基准程序 | [Gate TCP 与 Dual 弱网对照](../performance/gate-dual-weaknet.md) |
| [scripts/fpsgatebench](../../scripts/fpsgatebench) | Crosscourt 双房共享节点（Owner/Gate/Game/NATS/100 玩家 + 100 NPC）本机回环压测工具 | [Crosscourt 压测 README](../../scripts/fpsgatebench/README.md) |
| [scripts/jolt/dragon-drill](../../scripts/jolt/dragon-drill) | 固定步长 Jolt 龙尾扫尾与挡柱保护双场离线对照宿主 | [龙尾对照 README](../../scripts/jolt/dragon-drill/README.md) |
| [scripts/jolt/dungeon-host](../../scripts/jolt/dungeon-host) | 供同机 Unity 客户端联机验证的单房五席 Go/Jolt 权威宿主 | [权威宿主 README](../../scripts/jolt/dungeon-host/README.md) |
| [scripts/jolt/dungeon-host/encounter](../../scripts/jolt/dungeon-host/encounter) | `dungeon-host` 权威战斗房间状态机、席位管理与扫尾/攻击结算核心 | [权威宿主 README](../../scripts/jolt/dungeon-host/README.md) |
| [scripts/perf/mongo-ceiling](../../scripts/perf/mongo-ceiling) | 测量本机到 Mongo 副本集的往返与单文档事务吞吐上限 | [性能报告](../performance/README.md) |
| [scripts/perf/nest-msg](../../scripts/perf/nest-msg) | 经生产 Nest API 测量消息吞吐与延迟的性能脚本 | [性能报告](../performance/README.md) |
| [scripts/perf/sync-aoi](../../scripts/perf/sync-aoi) | Interest / AOI / Block AOI 同步吞吐与延迟压测工具 | [Gate 与 AOI 性能报告](../performance/gate-aoi.md) |
| [scripts/perf/tailtrace](../../scripts/perf/tailtrace) | 解析 Nest 负载长尾采样产物（`sample-N.tail/`）的诊断工具 | [性能报告](../performance/README.md) |
| [scripts/perf/tailtrace/burst](../../scripts/perf/tailtrace/burst) | 突发负载长尾追踪采集子工具 | [性能报告](../performance/README.md) |
| [scripts/perf/worldtbs/ab](../../scripts/perf/worldtbs/ab) | WorldTBS 并行结算 A/B 性能对照基准 | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/effects](../../scripts/perf/worldtbs/effects) | WorldTBS v2 确定性状态/效果结算基准程序（`-tags worldtbsperf`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/internal/effectsbench](../../scripts/perf/worldtbs/internal/effectsbench) | WorldTBS v2 性能基准共用的确定性公开 API 夹具与拓扑构造（`-tags worldtbsperf`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/lifecycle](../../scripts/perf/worldtbs/lifecycle) | WorldTBS v2 无指令状态自然过期生命周期闭环诊断工具（`-tags worldtbsperf`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/owner](../../scripts/perf/worldtbs/owner) | 基于生成工程的 `worldtbs_owner` 持久 owner 准入边界与闭环性能测试套件（`-tags worldtbsownerperf`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/owner_diagnostics/control_probe](../../scripts/perf/worldtbs/owner_diagnostics/control_probe) | `skillcast.Controller` 公开 API 控制面开销与内存诊断探针 | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/owner_longrun](../../scripts/perf/worldtbs/owner_longrun) | `worldtbs_owner` 长稳运行与内存容量观测套件（`-tags worldtbsownerperf,worldtbsownerlongrun`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/owner_open](../../scripts/perf/worldtbs/owner_open) | `worldtbs_owner` 开环到达调度与吞吐/尾延迟基准套件（`-tags worldtbsownerperf`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/owner_recycle](../../scripts/perf/worldtbs/owner_recycle) | `worldtbs_owner` 重复关停与实例回收隔离验证套件（`-tags worldtbsownerperf,worldtbsownerlongrun,worldtbsownerrecycle`） | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/soak](../../scripts/perf/worldtbs/soak) | WorldTBS 长时间稳定性压测工具 | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/perf/worldtbs/sweep](../../scripts/perf/worldtbs/sweep) | WorldTBS 并发度与战线规模参数扫描工具 | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) |
| [scripts/physics/comparison-host](../../scripts/physics/comparison-host) | 原生 PhysX 与 Unity PhysicsScene 数值对照验收服务端 | [物理房间手册](../services/physics-room.md) |
| [scripts/physics/level-drill](../../scripts/physics/level-drill) | 经真实 Gate 登录物理房间的三进程联机演练客户端 | [物理房间手册](../services/physics-room.md) |
| [scripts/qa/lockstep100](../../scripts/qa/lockstep100) | 固定百席 Lockstep 玩家 Gate KCP Hybrid 验收夹具与离线逐席裁定回归 | [百席 Lockstep 夹具 README](../../scripts/qa/lockstep100/README.md) |

## 说明

- 本索引按包含 `.go` 文件的目录列出，涵盖示例、工具、平台条件编译及带 build tag 的目录，因此与仓库根目录执行 `go list ./...` 的数量不同。
- `examples`、`gameplay/skill/examples`、`gameplay/skill/integration/sync-e2e` 与 `scripts/perf/tailtrace` 带有独立的 `go.mod`，本索引一并收录。
