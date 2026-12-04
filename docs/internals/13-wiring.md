# 13 Wiring 装配

`wiring/` 负责把基础设施驱动、核心运行时内核、玩家接入层、业务模块宿主与全部领域服务装入 `framework/app.App`。Wiring 本身**只做配置校验、依赖注入、能力发布与启停委托**，所有核心运行逻辑均归属对应 `framework/*`、`infra/*`、`gameplay/*` 或 `service/*` 包。接入指南见 [Wiring 使用指南](../services/wiring.md)。

## 1. Wiring 五层装配模型与全目录映射

```mermaid
flowchart TB
  L0["L0 共享契约与工具\nwiring/mods · internal/configschemagen"]
  L1["L1 连接与基础设施 Mod\nmongo · redis · nats · etcd(+SingletonStore) · lock · configdata · ops · statslog · web"]
  L2["L2 核心运行时与实体调度 Mod\ndataengine · nest(+EntitySyncSetup) · remoteentity · syncbus · selfsync · saga · entitytimer · heartbeat · entitylifecycle"]
  L3["L3 接入、领域服务与物理/转发 Mod\ngate · account · activity · chat · directory · global · lobby · mail · match · physicsroom · platform · rank · relay · session"]
  L4["L4 宿主与后台工作编排\nmodulehost · manager (OptionalDependsOn 排在基础 Mod 之后启动/之前停止) · sidmerge(离线合服)"]

  L0 --> L1 --> L2 --> L3 --> L4
```

### 全量 Wiring 包与运行实现映射

| 分层 | Wiring 包 | 对应唯一运行实现 / 核心职责 |
| --- | --- | --- |
| **共享与快照** | [mods](../../wiring/mods)、[internal/configschemagen](../../wiring/internal/configschemagen) | Mod/capability 常量、`*_env` 统一解析（[env.go](../../wiring/mods/env.go)）；`configschemagen` 将全部 Mod 配置声明离线快照至 `codegen/internal/roost/kitconfig_gen.go` |
| **连接与基础** | [mongo](../../wiring/mongo)、[redis](../../wiring/redis)、[nats](../../wiring/nats)、[etcd](../../wiring/etcd)、[lock](../../wiring/lock)、[configdata](../../wiring/configdata)、[ops](../../wiring/ops)、[statslog](../../wiring/statslog)、[web](../../wiring/web) | 存储/消息客户端与 `etcd/singleton.go` 单实例锁、全局 `LockManager`、`configdata` 热更及运维命令、`/readyz` 探针服务、采样日志、业务 HTTP 路由引擎 |
| **内核与调度** | [dataengine](../../wiring/dataengine)、[nest](../../wiring/nest)、[remoteentity](../../wiring/remoteentity)、[syncbus](../../wiring/syncbus)、[selfsync](../../wiring/selfsync)、[saga](../../wiring/saga)、[entitylifecycle](../../wiring/entitylifecycle)、[entitytimer](../../wiring/entitytimer)、[heartbeat](../../wiring/heartbeat) | WAL/恢复/预加载与 `SubscribeEffects`、Nest 引擎与 `EntitySyncSetup`、Remote 路由/Mirror、SyncBus、`SelfView` 玩家同步、Saga 协调器与 `Steps`、实体显式建删边界、持久定时器与心跳驱动装配 |
| **接入与宿主** | [gate](../../wiring/gate)、[modulehost](../../wiring/modulehost)、[manager](../../wiring/manager)、[sidmerge](../../wiring/sidmerge) | 独立 Gate / Game Ingress 与发现注册、托管框架服务上的业务模块入口与配置宿主、后台工作 `ManagerMod`、停服窗口离线合服迁移工具 |
| **领域服务（13 个）** | [account](../../wiring/account)、[activity](../../wiring/activity)、[chat](../../wiring/chat)、[directory](../../wiring/directory)、[global](../../wiring/global)、[lobby](../../wiring/lobby)、[mail](../../wiring/mail)、[match](../../wiring/match)、[physicsroom](../../wiring/physicsroom)、[platform](../../wiring/platform)、[rank](../../wiring/rank)、[relay](../../wiring/relay)、[session](../../wiring/session) | 对应 `service/*` 的本地 `Mod`、远端 `ClientMod`、`*_rpc_assembly_gen.go` 与独立 `Server` 委托（`physicsroom` 另提供 `EntityHostMod` 挂载房间 Entity；`lobby`/`relay` 对接 NATS 房间事件与 etcd 实例租约） |

## 2. 依赖注入与生命周期核心不变量

### 通用 Mod 契约

1. **单一所有权与不重复关闭**：资源关闭权严格归属创建者 Mod，通过 `Registry` 借用 `IMongo` / `IRedis` / `INats` 的下游 Mod 与服务绝不重复关闭客户端。
2. **依赖写 Mod 名，能力按接口查**：`DependsOn` 与 `OptionalDependsOn` 声明生产者 `app.ModName`（可选依赖仅在该 Mod 实际装配时参与排序）；运行时依赖从 `app.Registry` 按 capability 查询，禁止为了取接口二次创建后台实例。
3. **停机排空与超时保留**：`StopBudget` 必须与 `StopWithContext` 真实排空边界一致；排空超期时保留仍在被在途调用使用的底层依赖并允许调用方换新 `ctx` 继续等待，成功排空后才释放资源。
4. **服务期装配（非 App Mod）**：`wiring/saga.Steps`（[steps.go](../../wiring/saga/steps.go)）与 `wiring/dataengine.SubscribeEffects`（[effects.go](../../wiring/dataengine/effects.go)）**不是** App Mod——步骤体与 effect handler 往往需要消费 `Service.Init` 才发布的能力（如玩家驻留表、mail 客户端），而 Mod 在 `Service.Init` 之前已启动；两者在 `Service.Init` 启动/订阅、在 `Shutdown` 排空，且复用各自 Mod 的配置声明。

### 连接 Mod 的 `*_env` 唯一解析规则

- 取值与优先级规则只存在于 [wiring/mods/env.go](../../wiring/mods/env.go) 的 `EnvValues`。
- 每个连接配置结构体（`mongo`、`redis`、`etcd`、`nats`）只写一个 `endpoint(env)` 方法列出成对键；`ValidateConfig` 传 `mods.CheckEnvNames()` 只校验变量名（配置检查不读环境变量），启动与 `sidmerge` 等离线读取统一传 `mods.ReadEnv()`。
- 下游 Mod（`dataengine`/`remoteentity`/`saga`）绝不直读 `mongo.*`；日志与错误信息严禁输出口令或 URI 原文（经 `redactedURI` / `natsdriver.RedactedURLs` 脱敏）。

### 关键 Wiring 专项契约

- **`ManagerMod` 启停屏障**（[wiring/manager/manager_mod.go](../../wiring/manager/manager_mod.go)）：通过 `OptionalDependsOn` 声明全部 15 个基础 Mod（`configdata`、`mongo`、`redis`、`nats`、`etcd`、`dataengine`、`dataengine_preload`、`nest`、`remoteentity`、`remoteentity_preload`、`remotemirror`、`syncbus`、`saga`、`heartbeat`、`lock`），确保托管的后台扫描与换服任务**晚于基础依赖启动、早于基础依赖停止**（不受 bootstrap 登记顺序影响；实体定时器不在列表中以允许定时器 handler 使用 manager 能力）。排空超期时返回期限错误，App 不再停止上游 Mod 也不释放单实例锁。
- **`web` 与 `modulehost` Mod**：
  - [wiring/web/mod.go](../../wiring/web/mod.go)：`Init` 建 `httpserver.Engine` 并挂路由模板指标 `observeRoutes`，`Start` 只 bind 端口，路由须在 `Service.Init` 内经 `RegisterRoutes` 注册，`service.started` 冻结路由并 `Serve`；生产环境绑非回环地址须显式写 `web.allow_public_addr`；本 Mod 不做鉴权。
  - [wiring/modulehost/mod.go](../../wiring/modulehost/mod.go)：挂载在 owner Mod 之后，在全部 Mod 启动后、`Service.Init` 之前按序启动模块入口（停机反序）；[config.go](../../wiring/modulehost/config.go) 的 `ConfigOf` 将模块配置并入 Mod `ConfigSchema` 参与 `--check-config` 与 `CheckConfigAcrossMods` 校验。
- **`EntitySyncSetup` 与 `selfsync`**：`wiring/nest` 的 `EntitySyncSetup` 提供 `Attach(manager) (detach, error)`（失败即关 Manager 使 Init 失败，detach 在 Manager 关闭后调用）与 `EntityLoaded`（业务池非阻塞调用，排在 Mod 自身 Rebind 之后）。[wiring/selfsync/selfsync.go](../../wiring/selfsync/selfsync.go) 是唯一使用者且单个实例仅允许 `Attach` 一次。
- **单实例锁 etcd 后端**（[wiring/etcd/singleton.go](../../wiring/etcd/singleton.go)）：在任何 Mod `Init` 前自建两个独立 `clientv3` 连接（不复用 etcd Mod，也不继承 `localhost:2379` 缺省，须显式写 `etcd.endpoints[_env]` 与整秒 `singleton.ttl`）；抢锁用 `CreateRevision==0` 事务（回复丢失重做若读到己值则认领其租约）；续锁先 `KeepAliveOnce` 再用双 `Cmp`（`Value==expected && Lease==held`）核对；多键 `Get` 按 etcd `--max-txn-ops` 缺省 128 分批；`Close` 不主动撤租约，非正常停机需待 TTL 过期。
- **`entitylifecycle`、`entitytimer`、`heartbeat`、`gate`、`sidmerge`**：
  - [wiring/entitylifecycle/lifecycle.go](../../wiring/entitylifecycle/lifecycle.go)：提供 Nest handler 之外的显式建/读/删边界（不加实体锁、不开事务），由生成代码 `lifecycle_gen.go` 经 `entity.runtime` 获取实例级 `ManagerAccess`。
  - [wiring/entitytimer](../../wiring/entitytimer/entitytimer.go) / [wiring/heartbeat](../../wiring/heartbeat/heartbeat.go)：依赖 Nest Mod 并先于 Nest 停止；均不覆盖进程业务时钟；`heartbeat.delivery` 在 Init 读取校验一次，运行期不切换。
  - [wiring/gate](../../wiring/gate/mod.go)：`Options.Ready` 必须仅读内存准入态，严禁每包做 I/O 或取 Entity 锁；启用 `RegisterDiscovery` 时搭配 `etcd.WithoutServiceRegistration` 防双重登记。
  - [wiring/sidmerge](../../wiring/sidmerge/sidmerge.go)：仅在停服窗口运行，按与游戏进程同一套配置规则加载两侧数据库映射、WAL、Effect 控制库与 Saga 布局执行迁移或回退。

## 3. 验证与回归测试入口

```bash
# 全量 Wiring、领域服务、Ops 与 StatsLog 单测
GOWORK=off go test -count=1 ./wiring/... ./service/... ./infra/observe/ops ./framework/statslog

# 核心装配竞态回归（ManagerMod 顺序、selfsync、entitytimer、heartbeat、gate、ops、statslog）
GOWORK=off go test -race -count=1 \
  ./wiring/manager ./wiring/selfsync ./wiring/nest ./wiring/entitytimer ./wiring/heartbeat \
  ./wiring/gate ./wiring/ops ./wiring/statslog ./wiring/mods ./wiring/etcd

# 修改任何 Mod 配置声明后：重新生成配置快照与 RPC 装配，并校验零漂移
GOWORK=off go generate ./...
GOWORK=off go run ./wiring/internal/configschemagen -out codegen/internal/roost/kitconfig_gen.go -check
GOWORK=off go test -count=1 ./wiring -run TestConnectionModsDeclareEnvironmentKeysAndResolveThemAtInit

# 单实例锁本地真实 etcd 集成测试（需 PATH 中有 etcd 可执行文件）
GOWORK=off go test -tags integration -race -count=1 -run TestSingleton ./wiring/etcd

# 真实鉴权实例凭据端到端测试（由脚本自启私有实例并验证完整包清单）
bash wiring/scripts/integration/auth-credentials.sh
GOWORK=off go test -count=1 -run TestAuthCredentialsScriptNamesEverySuite .
```
