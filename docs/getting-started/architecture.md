# 架构全景

本文从三个维度呈现 Roost 的整体架构：**分层与进程拓扑**、**一次玩家请求的端到端时序**，以及**仓库顶层目录的职责与依赖边界**。

## 1. 整体分层与进程拓扑

Roost 将游戏服务端划分为五个清晰层次，支持从单进程开发平滑演进到多服多进程集群部署：

- **接入层（Gate / Access）**：负责长连接维护、RS v2 分帧、票据鉴权与连接绑定。项目初期可直接在 Game 进程中启用嵌入 TCP / WebSocket；在线规模扩大或需要弱网优化时，可零业务改动切换为独立 Gate 进程，并按需开启 TCP + KCP/UDP Dual 混合传输。
- **逻辑业务层（Game / 分区节点）**：按逻辑服号（SID）静态承载 `Player` 实体（每个 SID 同一时刻仅有一个主实例，由 etcd 单实例锁保证）。内部以 **Nest + Entity + DataEngine + Sync** 驱动全部玩法逻辑；需要大世界无缝分区时，扩展为 `Base + Cell` 节点协作。
- **领域服务层（Domain Services）**：账号、邮件、聊天、排行榜、匹配、活动、联盟、物理房间、大厅与转发等通用服务。所有领域服务均提供“本进程内嵌（Mod）”与“独立进程远端调用（ClientMod）”两种装配形态。
- **装配与工程层（Wiring & Codegen）**：`wiring/` 负责配置 Schema 校验、Registry 依赖注册与启停编排；`codegen/` 负责把业务声明编译成零样板代码的 DAO、Sender、协议路由与同步补丁。
- **基础设施层（Infra & Storage）**：本地 WAL 保障事务持久边界，MongoDB 承载权威落库，Redis 承担路由与排行缓存，NATS / JetStream 负责内部转发、SyncBus 与 Saga 日志，etcd 承担单实例锁与服务发现。

```mermaid
flowchart TB
    subgraph Clients["客户端与压测端"]
        C1["Unity / C# (TCP / WS / Dual)"]
        C2["Web / TS (WebSocket)"]
        C3["C++ Native / Robot 压测端"]
    end

    subgraph Ingress["接入层（嵌入 Game 或独立部署）"]
        Gate["Gate 节点<br/>TCP / WebSocket / Dual (TCP+KCP)<br/>鉴权 · Session Binding · 协议分发"]
    end

    subgraph Logic["逻辑业务进程（按 SID 单实例承载）"]
        Ctrl["Controller 端点<br/>身份校验 · 调用生成 Sender"]
        Nest["Nest 调度器<br/>short / long / io 三池 · 实体锁域 · Await"]
        Ent["Entity / Component / DAO<br/>本地实体 · 伴生实体 · 对等组"]
        Sync["EntitySync / Interest AOI / Lockstep"]
        DE["DataEngine<br/>本地 WAL · 异步 Projector · Outbox"]
        Ctrl --> Nest --> Ent
        Ent --> DE
        Ent --> Sync
    end

    subgraph Cluster["跨服与独立领域服务（可内嵌或独立进程）"]
        Svc["领域服务<br/>account · mail · chat · rank · match<br/>activity · platform · physicsroom · lobby/relay"]
        Rem["Remote Entity & Mirror<br/>权威共享实体 · 只读镜像"]
        Saga["Saga 协调器<br/>分区事件日志 · 倒序补偿"]
    end

    subgraph Storage["基础设施与外部存储"]
        WAL[("本地 WAL 文件")]
        Mongo[("MongoDB<br/>权威业务库 / Saga / Remote")]
        Redis[("Redis<br/>在线路由 / 排行 / 队列")]
        NATS[("NATS / JetStream<br/>Gate 转发 / SyncBus / Outbox")]
        Etcd[("etcd<br/>单实例锁 / 服务发现")]
    end

    Clients <-->|"RS v2 协议帧"| Gate
    Gate <-->|"本机直连 或 Core NATS"| Ctrl
    Sync -->|"PB 增量 / 帧广播"| Gate
    Nest <--> Svc
    Nest <--> Rem
    Nest <--> Saga

    DE --> WAL
    DE -->|"异步投影 $set/$unset"| Mongo
    DE -->|"Outbox 事件"| NATS
    Svc --> Mongo
    Svc --> Redis
    Rem --> Mongo
    Rem --> NATS
    Saga --> NATS
    Saga --> Mongo
    Logic -.->|"单实例锁"| Etcd
```

## 2. 一次玩家请求的完整链路

下面以玩家发起一次带持久写入的业务请求（例如购买道具或穿戴装备）为例，展示从网络入站到数据库投影及客户端同步的完整时序：

```mermaid
sequenceDiagram
    autonumber
    participant Client as 客户端
    participant Gate as Gate / Access
    participant Ctrl as Controller
    participant Nest as Nest (io / short 池)
    participant Ent as Entity & DAO
    participant WAL as DataEngine WAL
    participant Sync as EntitySync
    participant Proj as 后台 Projector & MongoDB

    Client->>Gate: 发送 RS v2 请求帧 (PB 载荷)
    Gate->>Gate: 校验连接绑定，附加已认证 PlayerID
    Gate->>Ctrl: 路由分发至对应协议端点
    Ctrl->>Nest: 调用生成的 Nest Sender（声明目标 EntityID）

    opt 目标实体尚未加载进内存
        Nest->>Proj: [io 池] 从 MongoDB 冷加载实体快照
        Proj-->>Nest: 返回实体数据并完成内存装配
    end

    Nest->>Ent: [short/long 池] 按固定顺序获取实体锁，开启事务
    Ent->>Ent: 执行业务 Handler，调用 DAO setter 记录脏路径与同步标记
    Ent-->>Nest: Handler 正常返回，冻结同步载荷

    alt durability = strict
        Nest->>WAL: 锁内写入 WAL 并等待 fsync
        WAL-->>Nest: 落盘确认
        Nest->>Ent: 释放实体锁
    else durability = pipelined
        Nest->>WAL: 写入 WAL 队列并分配 LSN
        Nest->>Ent: 立即释放实体锁（提升热点并发）
        WAL-->>Nest: 锁外组提交 fsync 完成
    else durability = async
        Nest->>WAL: 写入 WAL 缓冲队列
        Nest->>Ent: 释放实体锁
    end

    Nest-->>Ctrl: 返回业务响应（触发 AfterCommit）
    Ctrl-->>Gate: 编码响应 PB
    Gate-->>Client: 下发业务应答

    Nest->>Sync: 提交达成后唤醒 EntitySync（锁外执行）
    Sync->>Gate: 推送强类型 PB 增量补丁（受 Interest / self_sync 控制）
    Gate-->>Client: 下发实体状态更新

    WAL->>Proj: 后台异步批量读取已提交 WAL
    Proj->>Proj: 生成 BSON $set/$unset 写入 MongoDB，并投递 Outbox 事件
```

### 各阶段确认点语义

理解 Roost 事务一致性的关键，在于严格区分以下五个确认时刻：

| 确认时刻 | 含义 | 不能由此推导的结论 |
| --- | --- | --- |
| **队列准入** | Nest 已接收请求并排入目标实体顺序链 | 不能说明 handler 已经执行 |
| **不可回滚边界** | 修改已提交至 WAL 队列，不允许再撤销或盲目重跑 | 不代表已完成 fsync 或已写入 MongoDB |
| **WAL Durable** | 磁盘 fsync 已覆盖本次记录（`strict` / `pipelined` 应答门槛） | MongoDB 可能尚未投影，客户端可能尚未收到 Sync |
| **Mongo Projected** | 后台 Projector 已将 `$set/$unset` 落入权威数据库 | 外部 Outbox 消费者不一定已处理完毕 |
| **Transport Accepted** | 本地连接发送缓冲已接纳响应或同步帧 | 客户端不一定已解码并应用到本地视图 |

如果网络超时或底层异常导致调用方收到**提交结果未知（Indeterminate）**错误，框架会立即对所在 Nest 引擎触发 **Fence（熔断保护）** 阻断后续写入；调用方必须等恢复后按业务幂等键查询结果，严禁直接重试。详见 [Nest 调度与实体](../core/nest-entity.md#6-判断回复错误是否已提交能否重试)。

## 3. 顶层目录职责与依赖边界

整个仓库是一个统一的 Go module（`github.com/tjbdwanghaibo/roost-core`），所有核心包与工具共用同一发布版本。各顶层目录的分工如下：

| 顶层目录 | 核心职责 | 代表子包 / 内容 |
| --- | --- | --- |
| `framework/` | 游戏服务端核心运行时机制 | `app`、`entity`、`nest`、`nestwal`、`dataengine`、`cache`、`sync/*`、`remoteentity`、`saga`、`configdata`、`hotcode`、`statslog` |
| `infra/` | 与具体游戏玩法无关的底层基础设施 | `base/*`（时钟、容器、锁、worker、安全、错误码）、`network/*`（见下方细表）、`storage/*`（Mongo/Redis 驱动与版本存储）、`observe/*`（日志、指标、健康检查、ops）、`physics/physx` |
| `gameplay/` | 可选的通用玩法子系统，按需引入 | `skill`、`attribute`、`ai`、`level`、`actionflow`、`heartbeat`、`movement`、`state`、`timedomain`、`regionsummary`、`terrain`、`cellworld`、`physics`、`worldtbs` |
| `service/` | 独立领域服务的接口、模型、存储与运行实现 | `account`、`activity`、`chat`、`directory`、`global`、`lobby`、`mail`、`match`、`physicsroom`、`platform`、`rank`、`relay`、`session` |
| `wiring/` | 将框架能力与领域服务装配进 `app.App` 的接线层 | 配置 Schema 声明、本地 `Mod` / 远端 `ClientMod`、Registry 注册与启停委托（约 40 个接线子包） |
| `codegen/` | `roost` CLI 与全部代码生成器 | 项目脚手架、Entity/DAO/Handler/Protocol/ConfigTable/Sync 生成器与校验器 |
| `modules/` | 55 个可安装业务模块源码与 3 套玩法配方 | `roost module add` 写入业务工程后归业务所有，支持自由修改与模块间自动联动 |
| `demo/` | 完整游戏服务端模板 `game-demo` | 展示登录、场景、战斗、副本、邮件、联盟、可编辑地形、压测等端到端写法 |
| `client/` | 多语言客户端线上协议与 SDK | `wire`（Go）、`dotnet`（C#）、`unity`、`ts`（TypeScript）、`cpp`（native）、`relay`、`physics-viewer`、`spec` |
| `robot/` | 基于真实线上协议的压测与自动化验收客户端 | 场景编排、会话管理、压测执行器、TCP/Dual 拨号器与同步统计报告 |
| `internal/`、`examples/` | 仓库内部契约辅助包与零依赖独立示例 | `examples/configgen`、`examples/lubanreal`、`examples/robotdemo` 等 |

### 接入与网络层的代码分布（`infra/network/`）

寻找网关、长连接与传输协议实现时，关注以下核心包：

| 职责 | 所在包 | 说明 |
| --- | --- | --- |
| 网关与 Game 接入运行时 | `infra/network/gateway` | 嵌入 TCP 服务、独立 Gate 转发、Session Binding、广播与背压控制 |
| 双链路混合传输（Dual） | `infra/network/dualconn` | 单 Session 同时管理 TCP 与 KCP/UDP，实现大块 TCP 分流、双 lane 隔离与无感接管 |
| WebSocket 传输适配 | `infra/network/wsconn` | 为浏览器和 Unity WebGL 提供基于 RS v2 帧流的 WebSocket 连接封装 |
| 玩家接入公共抽象 | `infra/network/playeraccess` | 玩家会话认证上下文与访问抽象 |
| 内部消息与路由 | `infra/network/nats`、`bus`、`etcd`、`ownerroute`、`servicerpc` | NATS/etcd 接口与驱动、服务 RPC、实体归属路由与内部总线 |
| HTTP 与运维路由 | `infra/network/httpserver`、`httpclient`、`webroute` | HTTP 服务、CORS/浏览器主机校验与运维路由 |
| App 装配与代码生成 | `wiring/gate`、`codegen/` | Gate 进程装配 Mod、协议路由与端点生成 |

> 注意区分 **Game** 与 `gameplay/`：Game 是运行业务逻辑的服务进程名称，而 `gameplay/` 目录只存放可复用的玩法算法与引擎组件（如技能、AI、地形、分区大世界）。

### 清晰区分 `app.Service` 与 `service/` 目录

- **`framework/app.Service`** 是进程级别的生命周期接口（`Init` / `Start` / `Shutdown` 等），代表一个运行在 `App` 里的服务主体（例如你的 `game` 进程服务或某个独立服务进程）。
- **`service/<领域>`** 存放账号、邮件、聊天、排行等通用**领域服务**的业务接口、数据模型、存储驱动与运行循环，不包含 App 装配细节。
- 同样地，`service/session` 中的 `Run` 表示一次有期限的玩法实例（如一场副本或试炼），不要把它与底层网络 Socket、Gate Binding 或 EntitySync Session 混为一谈。

### 什么代码放 `wiring/`，什么代码留在所属模块？

判断一段新代码该放在哪里的黄金法则很简单：

- **放 `wiring/`**：只负责把已有能力接进 `App`——声明 `ConfigSchema`、从 `Registry` 查找/发布依赖、按配置构造实例、托管生命周期启停与排空，以及少量薄适配层。
- **留在所属模块（`framework/`、`infra/`、`gameplay/`、`service/`）**：所有核心算法、并发状态机、事务语义、协议编解码和存储实现，必须留在各自所属领域包中；`wiring/` 绝不持有第二套业务状态机。
- **单向依赖红线**：运行时层（`framework/`、`infra/`、`gameplay/`、`service/`）严禁反向 import `wiring/` 或 `codegen/`。仓库根目录的 `dependency_boundary_test.go` 在 CI 中持续守卫该边界。

更细粒度的包级索引与文件统计见 [全包源码索引](../reference/packages.md)，核心模块源码导读见 [内部实现导读](../internals/README.md)。
