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

| 目录 | 接入什么 |
| --- | --- |
| [nest](nest) | Nest 调度 |
| [dataengine](dataengine) | DataEngine，以及业务 effect 的消费入口 `SubscribeEffects` |
| [remoteentity](remoteentity) | Remote 实体与 Mirror |
| [syncbus](syncbus) | 服务间状态总线 SyncBus |
| [saga](saga) | Saga 协调器，以及业务步骤运行时 `Steps` |
| [mongo](mongo)、[redis](redis)、[nats](nats)、[etcd](etcd) | 外部资源的连接 |
| [ops](ops) | 运维 HTTP，实现在 `infra/observe/ops` |
| [statslog](statslog) | 周期统计，实现在 `framework/statslog` |
| [entitytimer](entitytimer) | 按实体的持久定时器驱动 `framework/nest/entitytimer`，接到 Nest 和 App 业务时钟。工程里用 `roost add timer` 打开 |

账号、邮件、聊天、排行榜这些领域服务的接入方式见 [领域服务接入](SERVICES.md)。领域接口和运行实现在 `service/<领域>`，Wiring 提供本地 Mod、远端 ClientMod 和进程接线。

## 处理跨服务的副作用

一次修改要在别的服务上产生效果时，有两种写法：

- 用 [saga](saga) 的 `Steps`。业务按名字登记原生步骤或 Mongo 步骤的步骤体，收件箱、durable、停止和指标由框架组装。`Steps` 不是 Mod，服务在 `Init` 里 `Start`，在 `Shutdown` 里 `Drain`。写法见 [Saga 使用](../docs/framework/guide/06-saga.md) 的“业务怎样写步骤”一节。
- 用 [dataengine](dataengine) 的 `SubscribeEffects`。它是事务性 outbox 的消费端，业务只给处理函数。写法见 [DataEngine 使用](../docs/framework/guide/03-dataengine.md) 的“投影与幂等”一节。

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

[使用说明](../docs/framework/guide/13-wiring.md) · [实现说明](../docs/framework/impl/13-wiring.md) · [全包索引](../docs/framework/PACKAGES.md) · [目录方案](../docs/framework/PACKAGE-REORGANIZATION.md)

## 限制

- `StopWithContext` 超时返回时，后台任务可能还没退出。App 这时会停止关闭后续 Mod 并保留它们的资源。自己写的 Mod 也不要释放仍被回调使用的依赖。
- 旧 kit 入口和领域类型 alias 已经删除。引用旧路径的业务代码编译不过，重新生成工程后改用当前路径。
