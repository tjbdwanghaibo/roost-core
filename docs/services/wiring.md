# Wiring 装配

Wiring 把数据库、调度器、网络接入、同步总线和领域服务接进一个 `App`。你在配置里写连接参数，在代码里声明所需 Mod，App 按依赖拓扑排序、构造实例并按逆序关闭。

名词不熟先读[入门与术语](../getting-started/quickstart.md)，实现细节见[实现篇](../internals/13-wiring.md)，分包结构见[分类方案](../getting-started/architecture.md)。

## 1. 职责范围

Wiring 只做四件事：声明并读取配置（`ConfigSchema`）、查询与注册能力（`Registry`）、构造实例、把启停生命周期委托给底层能力。其余逻辑各自归位：

| 逻辑 | 归属 |
| --- | --- |
| 领域 Server 的周期清扫与重试 | `service/*` |
| 运维 HTTP 探针与管理命令 | `infra/observe/ops` |
| 统计采集、窗口聚合与周期落盘 | `framework/statslog` |
| Gate 的连接绑定、出站队列与 NATS 收发 | `infra/network/gateway`（见 [Gate 实现契约](../networking/gateway-implementation.md)） |

## 2. Wiring 包全景与 Mod 分类

### 2.1 基础设施与可观测性

| 包 | 提供的能力 | 依赖与生命周期要点 |
| --- | --- | --- |
| `wiring/mongo` | MongoDB 客户端（含库名前缀包装与连接工具） | 读取 `mongo.*`（支持 `*_env`），健康检查与有界关闭 |
| `wiring/redis` | Redis / Redis Cluster 客户端 | 读取 `redis.*`（支持 `*_env`），生产环境校验地址非空 |
| `wiring/nats` | Core NATS / JetStream 客户端与 `Bus` | 读取 `nats.*`（支持 `*_env`）；停机首步经 `CloseIngress` 统一撤回 RPC handler |
| `wiring/etcd` | etcd 客户端、服务发现（`IDiscovery`）与单实例锁存储 | 支持 `WithoutServiceRegistration()`，避免与 Gate/GameIngress 重复登记 |
| `wiring/web` | 业务 HTTP 路由监听（`mods.ModWeb` / `webroute.Registerer`） | 挂生命周期钩子与按路由模板聚合的指标（route / method / class），不泄露原始路径 |
| `wiring/configdata` | 策划配置表加载、快照发布与热更监听 | 数据全量校验通过后才切换快照，不暴露半加载状态 |
| `wiring/ops` | 健康探针（`/healthz`、`/readyz`）、pprof 与运维命令入口 | 独立于业务端口，按预算有界关闭 |
| `wiring/statslog` | 周期指标快照与统计日志落地 | 委托 `framework/statslog`，停机时刷盘排空 |

### 2.2 业务运行时、实体与同步

| 包 | 提供的能力 | 依赖与生命周期要点 |
| --- | --- | --- |
| `wiring/nest` | Nest 调度器（short / long / io 池）与实体运行时（`entity.runtime`） | 可选依赖 `dataengine` 与 `remoteentity`；服务停止后排空业务池 |
| `wiring/lock` | 全局锁管理器（`LockMod`） | 初始化进程内锁管理器；不替代 App 单实例锁 |
| `wiring/manager` | 进程内业务单例管理器引擎（`ManagerMod`） | 委托 `framework/manager.Engine` 按依赖正序启动、逆序停止并支持启动失败回滚 |
| `wiring/dataengine` | WAL、Projector、Repository 与 `SubscribeEffects` | 启动时按 `startup_timeout` 排空未投影 WAL；声明 `StopBudget` 保障停机刷盘；effect 订阅在服务 `Shutdown` 中排空 |
| `wiring/remoteentity` | 独占写 `RemoteEntityMod`、只读 `RemoteMirrorMod` 与 `RemotePreloadMod` | 串联权威存储、Redis 路由提示与持久 fence；提供 `RPCRouteCheck` / `RPCWriteAnswer` 辅助 |
| `wiring/syncbus` | 服务间状态同步总线 | 仅读 `syncbus` 配置段（缺省前缀 `roost.sync`），流名由前缀推导 |
| `wiring/saga` | Saga 协调器与步骤能力 | `Steps` 步骤运行时不是 Mod，须在服务 `Init` 启动并在 `Shutdown` 排空 |
| `wiring/entitylifecycle` | 实体显式建 / 读 / 删边界（`Lifecycle[T]`） | 供登录建角、单例初始化、运维删档等 Nest handler 之外的入口使用；不加实体锁、不开事务 |
| `wiring/entitytimer` | 按实体的持久定时器驱动装配（`entitytimer.Mod`） | 依赖 `nest`，注入 Nest 客户端与进程业务时钟；Stop 先于 Nest 停止 |
| `wiring/heartbeat` | 按实体的心跳驱动装配（`heartbeat.Mod`） | 依赖 `nest`，登记 `mods.ModHeartbeat`；读取 `heartbeat.delivery`（默认 `batch`）；Stop 先于 Nest 停止 |
| `wiring/selfsync` | 玩家自身视图与按组推送（`Groups`）接线 | 把 `entitysync` 与嵌入 TCP 或 GameIngress 连接起来，自动对齐帧上限，处理慢消费断开与预算重试 |
| `wiring/modulehost` | 业务模块宿主与模块配置声明（`rulesConfig`） | 把已装模块带 `config` tag 的配置结构体与 `ValidateConfig` 纳入 App 统一配置检查，在启动前拦截非法配置 |

### 2.3 玩家接入、合服与领域服务

| 包 | 提供的能力 | 依赖与生命周期要点 |
| --- | --- | --- |
| `wiring/gate` | 独立 Gate Mod（`NewGateMod`）、Game Ingress Mod（`NewGameIngressMod`）、`AccountAuthenticator`、`Transport` 与 `AsyncQueueFactory` | 依赖 `nats` 与 App singleton，支持发现、TCP/WebSocket/Dual 监听及 Sync/Lockstep 出站接线 |
| `wiring/sidmerge` | 别名合服的离线检查清单（`checklist`）、数据迁移（`migrate`）、WAL 检查与回退（`revert`） | 统一使用实际库名（含 `mongo.database_prefix`），供 `cmd/sidmerge` 与 doctor 的 `merge-readiness` 复用 |
| `wiring/lobby` | 大厅服 Mod 与 HTTP `Server` | 依赖 `redis`、`nats`、`etcd`、`account` ClientMod；Mod 不起协程，监听与事件订阅在 `Server.Serve` |
| `wiring/relay` | 转发服 Mod 与 TCP/WebSocket `Server` | 依赖 `nats`、`etcd`；`Server.Serve` 维护客户端监听、心跳与 etcd 租约广播，停机先撤命令再关房 |
| `wiring/physicsroom` | 物理房间 `NewMod`、`NewEntityHostMod`、`NewClientMod`、`PlayerIngress` 与 `Server` | 固定 owner SID 路由；提供 `NestCommit` 与瞬态 `EntityHost`，停机先排空房间再关闭 Host / Nest |
| `wiring/account` | 账号 owner Mod、ClientMod 与 `Server` | 新部署 owner 依赖 `redis`、`etcd`、`nats`：身份/角色及统计在 Redis，区服卡和租约端点在 etcd，实时在线经总线问 Game。CLI 与 owner 复用[存储配置](../operations/server-state-storage.md)，不读旧区服键 |
| 其余 9 个领域服务包 | `wiring/{activity,chat,directory,global,mail,match,platform,rank,session}` | 分别提供本地 owner Mod、远端 ClientMod 与独立进程 `Server`（`directory` 仅嵌入） |

### 2.4 内部构建工具与公共约定

- `wiring/mods`：集中定义全部 `app.ModName` 能力常量、公共环境变量解析器 `EnvValues` 与库名前缀工具 `PrefixedDatabase`。
- `wiring/internal/configschemagen`：配置声明快照工具。由于生成器（`codegen/`）不能反向导入运行时包（`wiring/`），该工具把 `app` 与所有 wiring Mod 的 `ConfigSchema` 静态导出为 `codegen/internal/roost/kitconfig_gen.go`，供生成器渲染配置和 doctor 做 `config-schema` 检查。修改任何 Mod 的配置结构体后，需运行：

```sh
go run ./wiring/internal/configschemagen -out codegen/internal/roost/kitconfig_gen.go
go run ./wiring/internal/configschemagen -out codegen/internal/roost/kitconfig_gen.go -check
```

## 3. 连接与凭据的环境变量（`*_env`）

部署时，连接串、账号和口令通常通过环境变量（如 Kubernetes Secret）注入。`mongo`、`redis`、`etcd`、`nats` 四个连接 Mod 的地址键与凭据键各提供伴随键 `<键>_env`，配置文件里只写环境变量名，不写口令明文：

```yaml
mongo:
  uri: mongodb://127.0.0.1:27017/?replicaSet=rs0   # 本地缺省；部署时被 MONGO_URI 取代
  uri_env: MONGO_URI
  username_env: MONGO_USERNAME
  password_env: MONGO_PASSWORD
  auth_source: admin
redis:
  addr_env: REDIS_ADDR
  username_env: ""        # 叠加层写空串，清掉下层声明的凭据（无鉴权部署）
  password_env: ""
```

各 Mod 支持的 `_env` 键与账号校验规则（在 Init 时检查，报错不回显密钥值）：

| Mod | 有 `_env` 的键 | 账号规则 |
| --- | --- | --- |
| mongo | `mongo.uri`、`mongo.username`、`mongo.password`（`auth_source` 无 `_env`） | 用户名与口令同时写或都不写。写了 `mongo.username` 时，`mongo.uri` 不能再带 `user:password@`。`auth_source` 仅与 `mongo.username` 配合使用，合并进 URI 认证选项并保留原有的 `authMechanism` |
| redis | `redis.addr`、`redis.username`（ACL 用户）、`redis.password` | 写了用户名就必须有口令；仅写口令时用 default 用户。`redis.cluster_addrs` 无 `_env`，须直接写在配置中以便各服务 Mod 判定 Cluster 与 hash tag |
| etcd | `etcd.endpoints`（变量值逗号分隔）、`etcd.username`、`etcd.password` | 用户名与口令同时写或都不写 |
| nats | `nats.url`、`nats.username`、`nats.password`（经 `UserInfo` 传入） | 用户名与口令同时写或都不写；写了用户名时 `nats.url` 不能再带 userinfo。不支持 token、nkey 或 creds 文件，token 可写在 URL 的 userinfo 中 |

### 取值、校验与脱敏规则

取值逻辑统一在 `wiring/mods` 的 `EnvValues` 中实现，四个连接 Mod 及 `wiring/nats.Connect`、`wiring/mongo.Connection`、`wiring/etcd.SingletonStore`、`wiring/sidmerge` 共用同一实现：

| 情况 | 行为 |
| --- | --- |
| `<键>_env` 没写或为空串 | 使用 `<键>` 本身的值 |
| `<键>_env` 写了变量名且变量有值 | 变量值（去首尾空白）覆盖 `<键>`；两者同时存在时变量优先，不报冲突 |
| 变量未设置、为空或纯空白 | Mod Init 拒绝启动，报错点名 `<键>_env`、变量名与 `<键>`（不含值），同一 Mod 缺失一次报全 |
| 变量名含非法字符或数字开头 | 配置检查阶段直接拒绝，只报键名，不回显误填内容 |

- **配置检查不读取环境变量值**：启动前声明检查、`--check-config` 和 doctor 仅校验 `_env` 变量名格式，允许在无部署密钥的 CI/镜像构建阶段通过；变量是否缺失在 Mod Init（建立连接前）拦截。生产环境的 Redis 非空规则将 `redis.addr_env` 视为已配置。
- **日志脱敏**：Mongo 日志将 URI 口令替换为 `***` 且不打印独立口令；NATS 连接报错与日志会整段掩盖 URL 的 userinfo；Redis 与 etcd 仅记录地址。

## 4. Mongo 库名前缀（`mongo.database_prefix`）

多工程共用同一套 Mongo 实例时，通过 `mongo.database_prefix` 隔离库名（生成器默认写成工程名）：

```yaml
mongo:
  database_prefix: planet
dataengine:
  database: game        # Mongo 实际库名为 planet_game；按服分库为 planet_game_<sid>
```

Mongo Mod 通过 `wiring/mongo.WithDatabasePrefix` 包装底层驱动客户端，再提供给 DataEngine、Remote、Saga 与业务代码：

- `Database(name)` 打开 `<前缀>_<name>`，`DatabaseForSid(base, sid)` 打开 `<前缀>_<base>_<sid>`，系统库 `admin` / `local` / `config` 原样打开。
- `dataengine.database`、`dataengine.databases`、`saga.database`、`remote_entity.mongo.database` 与业务代码中均写**不带前缀的逻辑库名**；运行期缺省前缀为空。
- `wiring/dataengine.NewDatabaseMap` 同时给出 `Physical(logical)`（不带前缀，供经前缀客户端打开的代码使用）和 `Effective(logical)`（已加前缀的实际库名，供 `schemamigrate`、`sidmove players` 和 `wiring/sidmerge` 等直接操作 Mongo 或比对库名的工具使用；命令行显式传 `-db` 时直接按实际库名处理）。
- 前缀仅允许字母、数字、`_`、`-`，最长 40 字节，不能为系统库名；DataEngine 在 `--check-config` 与 Init 时按加前缀后的完整库名校验 Mongo 63 字节上限。

**改前缀等于换库**：WAL 目录里的 `databases.json` 只记录映射库名而不记录前缀。若在存在未投影 WAL 时修改前缀，重启不会拒绝，积压记录会被投影进新前缀库。前缀应在立项时固定；必须变更时须先停写、排空 WAL 并完成数据迁移。

## 5. 接入顺序与生命周期

1. 声明共享基础设施 Mod 与服务专属 Mod；启动与停止顺序由 App 依赖图决定，无需手工排列注册顺序。
2. 业务服务在 `Init` 中经 `Registry` 获取接口，业务自有配置在自身的 `ConfigSchema` 中声明（或通过 `wiring/modulehost` 接入模块配置）。
3. `Start` / `Serve` 完成后再开放外部准入。
4. **所有权原则**：谁创建资源，谁负责关闭；从 `Registry` 借来的能力不得重复关闭。
5. **停机预算**：需要固定排空窗口的 Mod 实现 `app.ModStopBudgetProvider`（如 DataEngine 声明 `dataengine.shutdown_timeout`）。App 在 `shutdown.total_timeout` 中先为未声明的 Mod 保留保底时间，再分配声明预算；总预算超限时按比例缩放并告警。
6. **失败快速暴露**：配置校验失败、缺依赖或连接失败均在启动期直接报错，不以零值降级掩盖。

## 6. 扩展新的 Mod

1. 先确定 core 层的接口与单一状态机。
2. 定义配置结构体（含 `config` tag 与跨键 `ValidateConfig`）与能力名常量。
3. 实现 Mod 的 `Init`、`Provide`、`Start`、`Stop`（或 `StopWithContext`），仅本项目专用的业务规则留在应用内。
4. 若新增了内置 wiring Mod 的配置声明，运行 `wiring/internal/configschemagen` 同步生成快照，并补充生命周期、配置校验、依赖与失败清理测试。

## 限制

- `StopWithContext` 超时返回时，在途工作不一定已排空；仍被异步回调引用的连接和底层资源必须保留到回调退出，不能提前释放。
- 环境变量值是否缺失要到 Mod Init 时才会发现，CI 阶段的 `--check-config` 与 doctor 只能校验 `_env` 变量名格式。
- `redis.cluster_addrs` 不支持环境变量覆盖，NATS 不支持 token / nkey / creds 文件鉴权。
