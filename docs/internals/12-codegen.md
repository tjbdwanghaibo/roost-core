# 12 Codegen 与工程工具

`codegen/` 提供 `roost` CLI、全套代码生成器、工程脚手架/模块安装器、客户端协议与配置导出同步工具以及配置/健康巡检能力；同属工程工具链的还有 `cmd/glsvet` 静态检查器、`demo/` 模板与 `robot/` 压测套件。日常命令用法见 [Codegen 使用指南](../services/codegen.md)。

## 1. 四阶段生成与装配管线

```mermaid
flowchart TB
  subgraph S1["阶段 1：CLI、工程清单与暂存提交"]
    CLI["codegen/cmd/roost → internal/roost/cli.go"] --> Manifest["manifest.go (roost.yaml)\nminimumVersions.Core = v1.63.0 · versions.core: latest"]
    Manifest --> Stage["generate.go / project.go\n暂存树执行 · 输入快照校验 · 原子批次提交"]
  end

  subgraph S2["阶段 2：语法级代码生成器（按依赖拓扑顺序执行）"]
    ModSvc["module-service & dao-entities\nDAO 声明伴生 → entity_declared.go"] --> DAO["internal/dao\nDAO 持久/PB 增量/entity_relations"]
    DAO --> Proto["internal/protocol & errcode & attribute\n协议/消息号/Controller 骨架/错误码"]
    DAO --> Ent["internal/entity\n实体/视图/事件/Lifecycle/SelfSync"]
    Ent --> Nest["internal/nest\nHandler 分发/归属拆分/remote_requests"]
    Proto --> Table["internal/tablegen & webroute & servicerpc\n配置表 JSON/CSV · HTTP 路由 · 领域 RPC"]
    Nest --> Reg["internal/registry\nAlways 运行：总装配与 companions 注册"]
  end

  subgraph S3["阶段 3：能力脚手架、Gate 与模块安装器"]
    Add["roost add *\ntimer / saga / effect / heartbeat / rpc / gate"]
    Mod["module_*.go & recipe*.go\nroost module list|plan|add|verify"]
    Gate["gate.go\naccess.player.gate 独立 Gate 与 Game Ingress"]
  end

  subgraph S4["阶段 4：客户端导出同步与静态巡检"]
    Client["client_export.go & client_config_export.go\nproto / C# / TS / 配置投影"] --> Sync["client_sync.go\nroost client sync 哈希核对与清理"]
    Check["generate --check · config check · project doctor\nkitconfig_gen.go 快照 · cmd/glsvet"]
  end

  S1 --> S2 --> S4
  S3 --> S1
```

**核心隔离边界**（根包 `TestCoreDependencyBoundary` 与 `TestSharedConfigRulesStayALeaf` 强制守卫）：
- `codegen/` **严禁** import 框架运行时包（`framework/*`、`wiring/*`、`service/*`、`gameplay/*`）；仅被特许 import 三个纯叶子包：`framework/configdata/rules`、`internal/configschema` 和 `internal/configfile`。
- 运行时 Mod 的配置声明通过 `wiring/internal/configschemagen` 离线快照到 [kitconfig_gen.go](../../codegen/internal/roost/kitconfig_gen.go)；少数框架常量副本（如 `frameworkErrcodeLast = 999`、`sdkGoogleProtobufVersion = "3.31.1"`、`sdkProtobufEsVersion = "2.17.0"`、`gatewiringDefaultNamespace`）由对应单测断言与源头逐字一致。

## 2. 阶段 1：工程清单、版本策略与暂存树提交

### `minimumVersions.Core` 与 `versions.core: latest` 策略

- **当前最低框架版本**：[manifest.go](../../codegen/internal/roost/manifest.go) 中 `minimumVersions.Core` 当前为 **`v1.63.0`**（独立 Gate 可选 `player_access.gate.dual`、锁步双通道显式 `NewTCPSenderWithFlush` 接线、WorldTBS 模块验证使用 `FreshBattleUnits`；`v1.62.0` 项目留版时继续使用同版 CLI）。
- **默认版本策略 `versions.core: latest`**：新建工程默认跟随最新稳定版 `roost-core`。若下限低于已发布的最新版，安装模块后再执行 `roost project sync` 会把 `go.mod` 中的 core 升到最新版，导致安装结果与 sync 结果不一致；因此发版后需同步抬高下限。
- **已退役版本键**：合仓后 `versions` 下的 `kit`、`codegen`、`skill`、`service` 均由 `rejectRetiredVersionKeys` 提前显式拒绝，所有子系统统一跟随 `versions.core`。
- **发版抬高最低版本的唯一正确操作顺序**（严格遵循 `manifest.go` 注释）：
  1. **发版打 tag 之前（pretag）**：**不得提前抬高** `minimumVersions.Core`（`project sync` 类测试会联网拉取最低版本，tag 未推送时 pretag 必然失败）；此时验收统一使用本地 `source-head replace`。
  2. **推送新版 tag 之后**：在确认目标版本 tag（例如 `v1.63.0`）已推送到远端仓库后，再发起**单独提交**抬高 `minimumVersions.Core` 并运行真正的远端 minimum 下载验证。

### 幂等写入、暂存树提交与 `--check`

1. **语法级解析与内容哈希幂等**：全部生成器基于 Go AST 语法级解析（不依赖待生成工程先通过编译），默认按内容哈希短路写入，未变更时不刷新 `mtime`；传 `-force` 强制重写（`tablegen` 保持无条件 `-force` 以规避 exists-refuses-overwrite）。生成器接收绝对路径参数，严禁 `os.Chdir` 切换进程工作目录。
2. **隔离暂存树事务提交**：[generate.go](../../codegen/internal/roost/generate.go) 的 `GenerateTransactional` 在同级暂存目录内串行跑完所选生成器与 `go mod tidy`，提交前调用 `verifyProjectInputs` 核对用户输入文件快照未在生成期间被并发修改，随后以可回滚批次提交（提交开始后不再被 `ctx` 中断，避免半写状态）；出错或重放日志时通过 `inProjectPaths` 将暂存树路径映射回真实工程路径。
3. **`roost generate --check` 漂移与配置核对**：`checkGenerated` 将工程输入复制到临时目录运行非 `-force` 全量生成管线，对比所有受管产物（含生成头 Go 文件、配置数据产物、协议产物以及 `client_export` 路径认领的 C#/TS/配置清单文件）的 SHA-256 快照；任何漂移立即返回非零退出码并列明过期文件，不改写工作树。

## 3. 阶段 2：核心代码生成器与关键契约

### DAO 与声明式伴生实体（`entity:"companion"`）

- **关系解析与校验**：[codegen/internal/dao/entity_relations.go](../../codegen/internal/dao/entity_relations.go) 解析 DAO 字段上的 `entity:"companion"` 与 `entity:"companion,remote=managed"` 标签，强制校验：必须引用同包导出 `*DAOType`、不得携带 `dao`/`store`/`bson`/`remoteview` 标签、主/伴生 DAO 均须落库且使用独立集合、禁止自引用/链式伴生/多主归属。
- **投影生成实体骨架**：[codegen/internal/roost/dao_entities.go](../../codegen/internal/roost/dao_entities.go) 的 `dao-entities` 步骤在 `dao`/`entity`/`nest`/`registry` 之前运行，将关系投影为 `game/entities/<pkg>/entity_declared.go`（同包手写 `business.go` 不受影响），并在 `db/companion_manifest.json` 持久化 Kind 分配号（**已移除声明的 Kind 号永久保留**，防止后续新类型误读旧实体数据）。它前面的 `entity-kinds` 步骤（[entity_kinds.go](../../codegen/internal/roost/entity_kinds.go)）把手写实体的 Kind、分类位、Remote 位登记进同一个文件并对照核对，值变了就停下。号的归属只看这个文件；实体的号在源码里只写一处，标记上的 `id=`；后面的 `entity` 步骤带着清单（`-kinds`）生成接线，在接线文件里按标记声明常量 `EntityKind<类型>`，没登记的实体、标记上的号与登记不同的实体都不生成。若主实体是 `RemotePolicyManaged`，伴生关系必须声明 `remote=managed`。
- **总装配层伴生注册**：[codegen/internal/registry/companions.go](../../codegen/internal/registry/companions.go) 在 `registry` 阶段汇总 `companionOf` 与 DAO 声明伴生，生成 `entity.RegisterCompanionKind` 及 `entity.RegisterDeclaredCompanion` 调用；生成期直接拒绝任意一端为 `ownership=shared` 的共享 Remote kind 或跨服务归属不兼容的配对。
- **DAO 切片安全与同步/持久约束**：字节切片字段提供整体读 `Get<Field>All()`，map 的切片值收发均做副本隔离，生成期直接拒绝未受支持的引用形状；默认 DAO 同步编码为 PB 递归增量，本地 DAO 缺省 `dbscope=sid`（支持 `dbscope=boot`）。

### Entity、归属服务、预加载与 Nest / Remote 请求

- **组件包布局与窄视图**：生成工程采用 `game/entities/`、`game/components/`、`game/view/`、`game/modules/`、`game/controllers/`、`game/event/`、`game/managers/` 分层；`internal/entity` 同时生成实体事件登记（`<entity>_event_gen.go`）、`lifecycle_gen.go`、`self_sync_packer.go` 与 `view` 窄接口。
- **实体归属（`service=`）与预加载**：[codegen/internal/entityowner](../../codegen/internal/entityowner) 与 [codegen/internal/nest/owner.go](../../codegen/internal/nest/owner.go) 按 `//roost:entity service=<svc>` 拆分各服务的 handler 注册表，并为 Remote 托管 kind 生成 `WithForeignKinds`、`WithRouteKinds`、`WithPreloadKinds`、`snapshots=none` 或 `ownership=shared`（`DeclareRemoteSharedKind`）；本地实体标记 `preload=startup` / `lifetime=resident` 时由 bootstrap 装配 `LocalPreloadMod`。
- **Remote 请求生成**：[codegen/internal/nest/remote_requests.go](../../codegen/internal/nest/remote_requests.go) **按请求结构体声明**（而非按引用它的 handler）生成 `*_remote_nest_gen.go`，产出 `RemoteAccess()` 与强类型 `nest.RemoteKey[T]` 访问器，使共用请求包可供多个 handler 复用且不让 Sender 反向依赖 handler。
- **业务时间参数注入**：`internal/nest/parse.go` 将名为 `nowUnix`/`nowUnixMilli` 的 `int64` 参数标记为 `BusinessTime`（`WireIndex = -1`），由分发包装在执行期自动填充 `fctx.Now().Unix()` / `fctx.NowMilli()`，不占网络传参位。

### 协议、HTTP 路由、服务 RPC 与配置表

- **协议与 Robot 表**：`internal/protocol` 同步生成 `.proto`、`.pb.go`、消息号、`protocol_manifest.json`、`loadtest/protocol/registry_gen.go`；仅当启用 `access.player` 时生成绑定与 Controller 脚手架。
- **HTTP 路由（`internal/webroute`）**：支持 `//roost:web` 的 `headers=`、`compress=gzip`、`errors=`、`status=response` 选项，分别生成对应 `webroute.WriteCompressedResult*` / `SuccessStatus` 桥接代码。
- **领域 RPC（`internal/servicerpc`）**：支持 `//roost:rpc route` 路由 RPC 与 `roost add rpc -entity-service`；`internal/registry` 标记 `Always: true`，负责跨全树扫描 `//roost:register`（含本轮刚生成文件）输出最终装配表。
- **配置表（`internal/tablegen`）**：先由 `configs/schema/` 生成 CSV 模板，仅在 `configs/table/` 存在数据文件或旧清单仍持有 JSON 时运行 `config-data` 生成。

## 4. 阶段 3：能力脚手架、独立 Gate 与业务模块安装器

### 能力增量脚手架（`roost add *`）

| 命令 / 能力 | 核心源码入口 | 生成与校验要点 |
| --- | --- | --- |
| `roost add timer` | [add_timer.go](../../codegen/internal/roost/add_timer.go) | 在 `roost.yaml` 写入 `timers`，生成无时间参 `Tick()` handler 与 `wiring/entitytimer` 接线 |
| `roost add heartbeat / behavior / timedomain` | [add_heartbeat.go](../../codegen/internal/roost/add_heartbeat.go)、[add_heartbeat_render.go](../../codegen/internal/roost/add_heartbeat_render.go) | 写入 `heartbeats`/`time_domains`，按需装配 catalog Mod 与组件初始化钩子 |
| `roost add saga -native` / `add effect` | [add_saga.go](../../codegen/internal/roost/add_saga.go)、[add_saga_receipts.go](../../codegen/internal/roost/add_saga_receipts.go)、[add_effect.go](../../codegen/internal/roost/add_effect.go) | 自动在实体 DAO 注入 `StepReceipts`，生成路由步骤与 effect 消费者脚手架 |
| `roost add rpc` / `webroute` / `entity` / `skill` | [add_rpc.go](../../codegen/internal/roost/add_rpc.go)、[add_rpc_entity.go](../../codegen/internal/roost/add_rpc_entity.go)、[add_webroute.go](../../codegen/internal/roost/add_webroute.go)、[add_entity.go](../../codegen/internal/roost/add_entity.go)、[add_skill.go](../../codegen/internal/roost/add_skill.go) | 维护 `roost.yaml` ID 空间与对应 handler / controller / schema 模板 |

### 独立 Gate 装配（`codegen/internal/roost/gate.go`）

- 在 `roost.yaml` 声明 `access.player.gate: <gate_svc>` 后，[gate.go](../../codegen/internal/roost/gate.go) 在 `validatePlayerGate` 强制核验：Gate 必须是独立业务服务（不能是玩家服务自身或框架托管服务）、工程已启用 `tcp` 传输与托管 `account` 服务、Gate 必须装 `etcd`/`nats` 且**禁止**装 `nest`/`dataengine`、并在 `uses` 中列出 `account`。
- **双向生成**：
  - **Gate 服务**：装配 `etcd.WithoutServiceRegistration`（避免与 Gate 自身候选登记冲突）、开启 App 单实例锁、装入生成的 `accessplayertcp.NewGateMod()`，生成 `player_access.gate.{namespace,addr,advertise_addr,dual}`，声明 WebSocket 传输时另有 `websocket` 段。`dual.addr` 非空才增开玩家 TCP/KCP 监听；它不是嵌入 TCP 或 MOBA 房间 KCP 的配置。部署模板将原客户端 7000 端口迁移至 Gate。
  - **玩家服务**：bootstrap 切为 Game Ingress（复用 `NewAuthenticator()` 与 `player_access.gate.{namespace,advertise_addr}`），并强制关闭嵌入 TCP（`player_access.tcp.enabled`）。

### 业务模块安装与校验（`codegen/internal/roost/module_*.go`）

- **完整命令集**：`roost module list|plan|add|verify`（入口 [module.go](../../codegen/internal/roost/module.go)）读取内置模块目录 [module_spec.go](../../codegen/internal/roost/module_spec.go)，以声明式清单管理每个业务模块的文件所有权、主 DAO 字段、分配号、依赖服务、定时器和配置段。
- **事务式安装与校验**：[module_install.go](../../codegen/internal/roost/module_install.go) 串联 [module_config.go](../../codegen/internal/roost/module_config.go)（模块配置声明与 `wiring/modulehost` 接线）、[module_managers.go](../../codegen/internal/roost/module_managers.go)（后台 manager 登记）、[module_runtime.go](../../codegen/internal/roost/module_runtime.go)、[module_service.go](../../codegen/internal/roost/module_service.go)、[module_saga.go](../../codegen/internal/roost/module_saga.go)、[module_sync.go](../../codegen/internal/roost/module_sync.go) 与 [module_timer.go](../../codegen/internal/roost/module_timer.go)，借助 `GenerateOptions.syncProject = true` 在同一次暂存树提交中刷新工程装配并记录到 `roost.yaml` 的 `modules` 节；`roost module verify` 对已装模块执行编译、配置与归属完整性校验。
- **开箱配方（`recipe*.go`）**：[recipe.go](../../codegen/internal/roost/recipe.go) 与 [recipe_login.go](../../codegen/internal/roost/recipe_login.go) 将多个模块按预设顺序组合安装（例如登录配方），内层复用 `deferDependencies` 由外层统一解析依赖。

## 5. 阶段 4：客户端导出同步与配置/健康检查

### 客户端协议与配置导出同步（`client_*.go`）

1. **协议导出（[client_export.go](../../codegen/internal/roost/client_export.go)）**：声明 `client_export` 时，`roost generate` 将受管产物整份写入导出目录（默认 `shared/protocol`）：`proto/{protocol,dao_sync}.proto`、C#（`Protocol.cs`/`DaoSync.cs`/`DaoSyncApply.cs`/`MessageIds.cs`/`ErrorCodes.cs`）、TS（`protocol_pb.ts`/`dao_sync_pb.ts`/`message_ids.ts`/`error_codes.ts`）与带各文件哈希的 `manifest.json`（`kind: "roost-client-export"`）。显式设 `protocol: false` 时跳过协议导出而不查找 `protoc`；`client_export.protoc` 为 C#/TS 共用（拒绝旧写法 `csharp.protoc`），并严格校对 `protoc` 与 `protoc-gen-es`（`2.17.0`）版本匹配客户端 SDK。
2. **配置表客户端导出（[client_config_export.go](../../codegen/internal/roost/client_config_export.go)、[client_config_csharp.go](../../codegen/internal/roost/client_config_csharp.go)）**：声明 `client_export.config` 时导出仅含客户端字段的 `data/*.json`、无反射且不依赖 `UnityEngine` 的 `netstandard2.1` C# 读取代码（`csharp/*.cs`）及 `manifest.json`（`kind: "roost-config-export"`），无需 `protoc`。
3. **客户端仓库同步（[client_sync.go](../../codegen/internal/roost/client_sync.go)）**：`roost client sync --from <server> [--lang csharp|ts] [--to <dir>] [--config-code-to <dir> --config-data-to <dir>] [--dry-run]` 先核对服务端导出目录全部文件哈希（拒收手改或残缺导出），再在目标目录删除上次同步清单登记过但本轮不再产出的旧文件，**拒绝覆盖**非上次同步写入的同名手写文件；全部预检通过后一次性写出并输出差异报告（当前 `--lang ts` 暂不同步配置导出）。

### 配置核对（`config check`）与工程巡检（`doctor`）

- **`roost config check`**（[config_check.go](../../codegen/internal/roost/config_check.go)、[config_across_services.go](../../codegen/internal/roost/config_across_services.go)）：整合 [kitconfig_gen.go](../../codegen/internal/roost/kitconfig_gen.go) 键校验、编译后进程 `--check-config`（执行 `ValidateConfig` 与 `CheckConfigAcrossMods`）以及 `--all` 跨服务共享键/端口冲突检查，采用严格分级退出码：`0` 全部通过、`1` 命令/清单错误、`2` 键或生产禁值错误、`3` 跨 Mod 规则错误、`4` 跨服务不一致、`5` 未跑全（如编译未过）。
- **`roost project doctor`**（[doctor.go](../../codegen/internal/roost/doctor.go)）：组合运行配置 schema 巡检（`config_schema_doctor.go`）、逻辑偏移巡检（`logic_offset_doctor.go`）、合服就绪巡检（`merge_readiness_doctor.go`）、Saga/Effect 巡检（`saga_effect_doctor.go`）与单实例锁巡检（`singleton_doctor.go`）。

## 6. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **CLI 与工程编排** | [codegen/cmd/roost/main.go](../../codegen/cmd/roost/main.go)、[internal/roost/cli.go](../../codegen/internal/roost/cli.go)、[manifest.go](../../codegen/internal/roost/manifest.go)、[generate.go](../../codegen/internal/roost/generate.go)、[project.go](../../codegen/internal/roost/project.go) | 命令路由、`roost.yaml` 模型与版本门禁、暂存树事务提交、`--check` 漂移检测 |
| **核心代码生成器** | [internal/dao/entity_relations.go](../../codegen/internal/dao/entity_relations.go)、[internal/roost/dao_entities.go](../../codegen/internal/roost/dao_entities.go)、[internal/registry/companions.go](../../codegen/internal/registry/companions.go)、[internal/entity/run.go](../../codegen/internal/entity/run.go)、[internal/nest/remote_requests.go](../../codegen/internal/nest/remote_requests.go)、[internal/protocol](../../codegen/internal/protocol)、[internal/tablegen](../../codegen/internal/tablegen)、[internal/webroute](../../codegen/internal/webroute)、[internal/servicerpc](../../codegen/internal/servicerpc) | DAO 伴生投影与注册、实体/视图/生命周期、Handler 与 Remote 请求、协议/配置表/HTTP/RPC 生成 |
| **Gate、模块与配方** | [internal/roost/gate.go](../../codegen/internal/roost/gate.go)、[module.go](../../codegen/internal/roost/module.go)、[module_install.go](../../codegen/internal/roost/module_install.go)、[module_spec.go](../../codegen/internal/roost/module_spec.go)、[recipe.go](../../codegen/internal/roost/recipe.go)、[add.go](../../codegen/internal/roost/add.go) | 独立 Gate 双向装配、业务模块安装/校验、登录等组合配方、增量脚手架 |
| **客户端导出与巡检** | [internal/roost/client_export.go](../../codegen/internal/roost/client_export.go)、[client_config_export.go](../../codegen/internal/roost/client_config_export.go)、[client_sync.go](../../codegen/internal/roost/client_sync.go)、[config_check.go](../../codegen/internal/roost/config_check.go)、[doctor.go](../../codegen/internal/roost/doctor.go)、[kitconfig_gen.go](../../codegen/internal/roost/kitconfig_gen.go) | 协议/配置客户端导出与同步、配置分级检查、工程巡检与 Wiring 声明快照 |
| **模板、压测与静态检查** | [demo/](../../demo)、[robot/](../../robot)、[cmd/glsvet/main.go](../../cmd/glsvet/main.go) | 示范工程模板、机器人压测框架、Nest 并发/时钟/组件字段静态检查 |

## 7. 验证与回归测试入口

```bash
# 全量 codegen、glsvet 与 robot 单元测试（含各生成器 golden 测试与跨包契约）
GOWORK=off go test -count=1 ./codegen/... ./cmd/glsvet/... ./robot/...

# 修改任何 Wiring / App 配置声明后，同步刷新并核对 kitconfig_gen.go 快照
GOWORK=off go run ./wiring/internal/configschemagen -out codegen/internal/roost/kitconfig_gen.go
GOWORK=off go test -count=1 -run TestKitConfigSchemasMatchKitDeclarations ./codegen/internal/roost

# 核心依赖边界与 SDK 版本常量一致性核验
GOWORK=off go test -count=1 -run 'TestCoreDependencyBoundary|TestSharedConfigRulesStayALeaf' .
GOWORK=off go test -count=1 -run 'TestSDKGoogleProtobufVersionMatchesCodecs|TestSDKProtobufEsVersionMatchesClientTS' ./codegen/internal/roost

# 定向核验重点特性（DAO 伴生、Gate、模块、客户端导出同步、Remote 请求）
GOWORK=off go test -count=1 ./codegen/internal/dao ./codegen/internal/registry ./codegen/internal/nest
GOWORK=off go test -count=1 -run 'Test.*(Companion|Gate|Module|ClientExport|ClientSync|Check)' ./codegen/internal/roost
```

> 改动生成器模板或黄金测试后，须在生成的真实工程上执行 `roost generate --check`、`roost config check --all`、`roost project doctor` 并编译通过，确认无漂移。
