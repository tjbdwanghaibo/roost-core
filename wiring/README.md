# Wiring

Wiring 把框架能力接进一个进程。Game 或其他服务通过 Mod、配置和少量 option 拿到 Nest、DataEngine、数据库连接、领域服务这些能力，不用自己构造和管理它们。

Wiring 只管依赖的查询与注册、实例构造、配置声明、生命周期委托和必要的适配。运行状态由各能力所属的模块持有。

## 最短用法

生成的工程已经在 bootstrap 里装好了需要的 Mod。手写进程时，把 Mod 传给 `RegisterServer`：

```go
app.New("roost-example", "0.0.1").
	RegisterServer("game", &GameService{}, mail.NewClientMod())
```

服务在 `Init` 里从 Registry 按接口取能力。App 负责按依赖排序 Mod，并管理它们的启停。完整的可编译示例在 [examples/split](examples/split)：同一段业务代码，一个进程自己持有 mail 服务，另一个进程只调用它。

## 选择要接入的能力

### 核心运行时与引擎

| 目录 | 接入什么 |
| --- | --- |
| [nest](nest) | Nest 调度与实体提交运行时，同时以 `entity.runtime` 发布 `ManagerAccess` |
| [dataengine](dataengine) | DataEngine、本地非托管实体起服预加载 `LocalPreloadMod`，以及业务 effect 消费入口 `SubscribeEffects` |
| [remoteentity](remoteentity) | Remote 托管实体路由与转发（`RemoteEntityMod`）、跨服镜像（`RemoteMirrorMod`）与起服预加载（`NewRemotePreloadMod`） |
| [syncbus](syncbus) | 服务间状态总线 SyncBus |
| [saga](saga) | Saga 协调器，以及业务步骤运行时 `Steps` |
| [lock](lock) | 进程内全局锁管理器（`LockMod`） |
| [manager](manager) | 按服务隔离的内存单例管理器生命周期（`ManagerMod`，依赖排序启动、逆序停机与部分启动回滚） |
| [configdata](configdata) | 游戏配置表运行时（`ConfigDataMod`），负责装载、原子热更、版本回滚、内容指纹与管理端接入 |
| [entitylifecycle](entitylifecycle) | 实体显式建 / 读 / 删边界（登录建档、确保单例、运维删档）；每个实体包由 `roost generate` 自动生成 `lifecycle_gen.go` 封装它 |
| [entitytimer](entitytimer) | 按实体的持久定时器驱动 `framework/nest/entitytimer`，接到 Nest 和 App 业务时钟。工程里用 `roost add timer` 打开 |
| [heartbeat](heartbeat) | 按实体的心跳驱动 `gameplay/heartbeat.Driver`，接到 Nest、只读实体查找与 App 业务时钟 |
| [modulehost](modulehost) | 业务模块宿主 Mod，承载已安装模块的生命周期与 `config:` 配置结构体声明、启动前校验与一次性装载 |
| [mods](mods) | 公共 Mod 能力名表、连接与凭据 `_env` 环境变量覆盖规则、共享配置解析辅助 |

### 外部基础设施连接

| 目录 | 接入什么 |
| --- | --- |
| [mongo](mongo) | MongoDB 连接池与数据库句柄 |
| [redis](redis) | Redis 客户端与 Lua 脚本能力 |
| [nats](nats) | NATS / JetStream 总线连接 |
| [etcd](etcd) | etcd 客户端、租约与单实例锁 / 服务发现 |

### 网络接入、同步与实时房间

| 目录 | 接入什么 |
| --- | --- |
| [gate](gate) | 独立玩家接入网关，封装 `AccountAuthenticator`（角色会话票据、进服票据、合服承载服与换服路由）及与 game 的入站/出站桥接 |
| [selfsync](selfsync) | 玩家自身状态同步（`SelfSync`）与按组实体同步（`Groups`），共用同一条玩家连接与增量/重连全量协议 |
| [web](web) | 业务 HTTP 路由监听 Mod，接入 `roost webroute` 生成的 `RegisterRoutes`，提供路由级指标与优雅停机 |
| [lobby](lobby) | 开房间大厅服的 Mod 与 `app.Service`（HTTP 建房/列房/入离房接口、etcd relay 发现、NATS 房间事件与命令） |
| [relay](relay) | 开房间转发服的 Mod 与 `app.Service`（TCP/WebSocket 监听、令牌验签与准入校验、帧转发、etcd 注册与 NATS 心跳上报） |
| [physicsroom](physicsroom) | 进程内权威瞬态物理房间的宿主 Mod、定向 owner 客户端与 `app.Service` |

### 观测与运维工具

| 目录 | 接入什么 |
| --- | --- |
| [ops](ops) | 运维 HTTP 端点，实现在 `infra/observe/ops` |
| [statslog](statslog) | 周期运行指标日志，实现在 `framework/statslog` |
| [sidmerge](sidmerge) | 合服清单检查、数据库/outbox/saga/WAL 迁移与停服回退工具 |

### 领域服务接入

`account`、`activity`、`chat`、`directory`、`global`、`lobby`、`mail`、`match`、`physicsroom`、`platform`、`rank`、`relay`、`session` 共 13 个领域服务的职责、装配参数、存储与跨进程方式见 [领域服务接入](SERVICES.md)。领域接口与实现位于 `service/<领域>`，Wiring 在 `wiring/<领域>` 提供本地 Mod、远端 ClientMod 与进程接线。

`examples/split` 提供同进程/拆进程装配示例；`wiring/integration` 提供跨服务的真实 Redis 集成测试。

## 处理跨服务的副作用

一次修改要在别的服务上产生效果时，有两种写法：

- 用 [saga](saga) 的 `Steps`。业务按名字登记原生步骤或 Mongo 步骤的步骤体，收件箱、durable、停止和指标由框架组装。`Steps` 不是 Mod，服务在 `Init` 里 `Start`，在 `Shutdown` 里 `Drain`。写法见 [Saga 使用](../docs/core/saga.md) 的“业务怎样写步骤”一节。
- 用 [dataengine](dataengine) 的 `SubscribeEffects`。它是事务性 outbox 的消费端，业务只给处理函数。写法见 [DataEngine 使用](../docs/core/dataengine.md) 的“投影与幂等”一节。

## 声明配置

Mod 和业务服务读配置只经过 `ConfigSchema` 声明和 `LoadConfig` 读取。把要读的键写成带 tag 的结构体：

```go
type shopConfig struct {
	MaxItems int `config:"shop.max_items" default:"100" min:"1" max:"10000" help:"每个玩家商店最多上架的物品数"`
}

func (*ShopMod) ConfigSchema() app.ConfigSchema { return app.SchemaOf(shopConfig{}) }
func (m *ShopMod) Init(cfg *viper.Viper) error  { return app.LoadConfig(cfg, &m.cfg) }
```

App 在任何 Mod `Init` 之前按这些声明检查一次配置，错误一次报全。

## 关闭资源

创建资源的一方负责关闭它。从 Registry 借来的接口不要再关一次。

## 更多文档

[使用说明](../docs/services/wiring.md) · [实现说明](../docs/internals/13-wiring.md) · [全包索引](../docs/reference/packages.md) · [目录方案](../docs/getting-started/architecture.md)

## 限制

- `StopWithContext` 超时返回时，后台任务可能还没退出。App 这时会停止关闭后续 Mod 并保留它们的资源。自己写的 Mod 也不要释放仍被回调使用的依赖。
- 旧 kit 入口和领域类型 alias 已经删除。引用旧路径的业务代码编译不过，重新生成工程后改用当前路径。
