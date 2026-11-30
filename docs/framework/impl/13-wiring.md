# Wiring 装配：实现与维护

Wiring 把数据库、调度器、同步总线这些能力接进一个 App，代码在 `wiring/` 目录。这一页写给要改装配代码的人：哪些契约不能破，改一个 Mod 时怎么核对，每个接线包对应哪个运行实现，改完跑哪些测试。

第一次接入请先读[设计与使用](../guide/13-wiring.md)。下面的测试清单用来找已有用例，不需要从头读完。

改完装配代码，最少跑这三条：

```sh
GOWORK=off go test ./wiring/... ./service/... ./infra/observe/ops ./framework/statslog
GOWORK=off go test -race ./wiring/ops ./wiring/statslog ./infra/observe/ops ./framework/statslog
GOWORK=off go test -race ./wiring/selfsync ./wiring/nest ./framework/sync/entitysync/policy
```

## 1. 代码位置

每个接线包只负责把运行实现装进 App。运行逻辑本身在右边那一列的包里，只有一份。

| 接线入口 | 唯一运行实现 | 主要接线责任 |
| --- | --- | --- |
| [领域服务](../../../wiring/SERVICES.md) | [service](../../../service) | 本地 Mod、远端 ClientMod、进程初始化和启停委托 |
| [nest](../../../wiring/nest) | [framework/nest](../../../framework/nest) | EntityAccess、执行器、配置与生命周期 |
| [selfsync](../../../wiring/selfsync) | [framework/sync/entitysync/policy.SelfView](../../../framework/sync/entitysync/policy/self_view.go) | 玩家看自己的状态。把 PushSyncPlayer 包成 Transport；把嵌入 TCP 的握手钩子和 Game Ingress 回调转成连接激活与关闭；经 `EntitySyncSetup.Attach` 装到 Nest Mod 的 Manager |
| [dataengine](../../../wiring/dataengine) | [framework/dataengine](../../../framework/dataengine) | WAL、恢复、投影、持久依赖。业务 effect 消费者 `SubscribeEffects` 在 [effects.go](../../../wiring/dataengine/effects.go)：按 `dataengine.effects.*` 和 `dataengine.database` 组装 Mongo effect inbox 与 durable，毒消息直接 Term |
| [saga](../../../wiring/saga) | [framework/saga](../../../framework/saga) | 协调器装配：JetStream 分区事件日志，`DependsOn` NATS，可选依赖 DataEngine。`saga.coordinators` 按 sid 静态分区，Writer 为 `<sid>-<单实例锁 incarnation>`。配置规则由 `ValidateConfig` 和跨 Mod 的 `CheckConfigAcrossMods` 检查。业务步骤运行时 `Steps` 在 [steps.go](../../../wiring/saga/steps.go)：按名字登记原生步骤体和 Mongo 步骤体，组装 Mongo 收件箱、准入信号和 durable，启动时只读探测 Mongo 的 `transactionLifetimeLimitSeconds`，并提供 Drain / Stop 与指标 |
| [remoteentity](../../../wiring/remoteentity) | [framework/remoteentity](../../../framework/remoteentity) | 权威存储、总线、Mirror |
| [ops](../../../wiring/ops) | [infra/observe/ops](../../../infra/observe/ops) | 管理命令、探针、统计查找与身份 |
| [statslog](../../../wiring/statslog) | [framework/statslog](../../../framework/statslog) | 配置、指标、Nest/Entity 的采样依赖 |
| [web](../../../wiring/web) | [infra/network/webroute](../../../infra/network/webroute)、[httpserver](../../../infra/network/httpserver) | 业务 HTTP 路由（`roost add webroute`）的监听，见下文“web Mod” |
| [mods](../../../wiring/mods) | 各具体模块 | Mod/capability 名称与共享配置声明 |
| [modulehost](../../../wiring/modulehost) | 业务模块的服务级入口（`modules/<name>` 清单的 `runtime`） | 让写了 `runtime.framework` 的模块入口跑在托管框架服务的进程里，并承载模块的配置声明，见下文“modulehost Mod” |

几个运行实现的归属：

- 领域 Server 和它的 run 归 `service`。
- Ops 的 HTTP handler、监听和 drain 归 `infra/observe/ops` 的 runtime Server。Wiring 用同一个 Handler，不复制路由。
- StatsLog 的 provider、采集窗口、周期和文件归 `framework/statslog` 的 runtime Logger。采样时才去查询已装配的 Nest/Entity，这样 Provide 的先后次序不会让统计永久漏掉某个模块。

Wiring Server 在 App 初始化阶段取得依赖、构造 runtime，然后把 Serve 和 Shutdown 委托给它。

### web Mod

- 配置是 `web.*`。生产环境绑非回环地址时，要同时写 `web.allow_public_addr`。
- 超时与请求体上限交给 httpserver，不写时就是 `httpserver.DefaultConfig`。
- Init 建 Engine，并装上路由指标中间件 `observeRoutes`。它按路由模板记 `web.request.total` 和 `web.request.duration`。
- Start 只做 bind。路由只能在 `Service.Init` 里经 `RegisterRoutes` 登记。
- `service.started` 时冻结路由表并开始 Serve，`service.stopping` 时 `Shutdown`。
- 这个 Mod 不做鉴权。

### modulehost Mod

模块入口：

- 生成的 bootstrap 把它加在 owner Mod 之后。
- 全部 Mod 启动之后、`Service.Init` 之前，按给定顺序调用各模块入口。停机时反序。
- 部分启动失败和停机失败的收尾方式，与业务服务的 `modules_gen.go` 相同。
- 第一个使用者是登录入口 portal，它跑在 account 的进程里。

模块配置（清单里的 `config:`）：

- `ConfigOf` 把模块包里带 `config` tag 的结构体并进本 Mod 的 `ConfigSchema`。
- 启动前和 `--check-config` 时按它检查键，再执行结构体的 `ValidateConfig`（`CheckConfigAcrossMods`）。
- Init 时装载一次，经 `Value[T]` 交给模块。
- 业务服务上的模块如果没有托管服务，bootstrap 会给业务服务加一个只带配置的 Mod。它的 owner 为空，不调用入口。

## 2. 必须保持的契约

1. 资源的所有权跟着创建关系走，只有一个拥有者。借用者不重复关闭。
2. 依赖写 Mod 名，从 Registry 按 capability 接口查询。
3. StopBudget 与 StopWithContext 的真实完成条件一致。
4. 连接 Mod 的 `*_env` 键只在一处解析，见 2.1。
5. ManagerMod 排在它托管的工作所依赖的基础 Mod 之后启动、之前停止，见 2.2。

### 2.1 连接 Mod 的 `*_env`

用户侧的写法见[设计与使用](../guide/13-wiring.md)里“连接与凭据的环境变量”一节。实现上要守住这几条：

- 取值规则只在 [wiring/mods/env.go](../../../wiring/mods/env.go) 的 `EnvValues` 一处。
- 每个连接配置结构体只写一个取值方法 `endpoint(env)`，列出本 Mod 成对的键。
- `ValidateConfig` 用 `mods.CheckEnvNames()` 调这个方法。它只查变量名，配置检查不读环境变量。
- 读取入口用 `mods.ReadEnv()` 调同一个方法。所以键清单只写一遍。
- 读这些键的入口都经各自 Mod 的这个方法，见下表。不要在工具里再声明一份 `mongo.uri` 或 `nats.url`。
- DataEngine、Remote、saga 不读 `mongo.*`，它们用 Mongo Mod 发布的 `IMongo`。
- 错误和日志里不带变量值、URI 原文和口令。Mongo 日志经 `redactedURI`，NATS 地址经 `natsdriver.RedactedURLs`。

| Mod | 读连接键的入口 |
| --- | --- |
| mongo | `Init`、`Connection`（sidmerge 用） |
| redis | `redisConfig` |
| etcd | `Init`、单实例锁的 `SingletonStore`（[wiring/etcd/singleton.go](../../../wiring/etcd/singleton.go)，同一个 `config.endpoint`） |
| nats | `Init`、`Connect`、`ServerURL`（sidmerge 用） |

### 2.2 ManagerMod 的启停顺序

ManagerMod（[wiring/manager](../../../wiring/manager/manager_mod.go)）托管后台工作：模块的恢复扫描、CellWorld 的 Node、换服的后台步骤。停机排空这些工作时，它们调用的依赖必须都还在。

所以 ManagerMod 用 `OptionalDependsOn` 排在下面这些 Mod 之后启动、之前停止。服务没装的 Mod 不算缺失。

`mods.ModConfigData`、`ModMongo`、`ModRedis`、`ModNats`、`ModEtcd`、`ModDataEngine`、`ModDataEnginePreload`、`ModNest`、`ModRemoteEntity`、`ModRemoteEntityPreload`、`ModRemoteMirror`、`ModSyncBus`、`ModSaga`、`ModHeartbeat`、`ModLock`

这个顺序不依赖登记顺序。生成的 bootstrap 把 ManagerMod 登记在 Nest 之前，靠 `OptionalDependsOn` 才排到 Nest 之后。

实体定时器不在上面的列表里。定时器的 handler 可以用 manager 发布的能力。

排空超期时，ManagerMod 返回期限错误。App 随后不再停止排在它之前启动的 Mod，也不释放单实例锁。

## 3. 改一个 Mod 时的核对步骤

沿 NewMod → ConfigSchema/Init → Provide → Start → StopWithContext 逐段读。

- 配置结构只声明本 Mod 读取的键。
- Provide 负责发布接口。不要为了取一个接口再创建第二个后台实例。
- DependsOn 写生产者 Mod 的名字。可选依赖只在实际装配了那个 Mod 时才参与排序。

逐个检查启动失败分支：

- 连接已经建好，下一项校验失败。
- Provide 失败。
- Start 失败。
- Service 启动失败。

停机时：

- 排空超时，要保留仍在用的对象。成功 Stop 之后才释放。
- 超时后要保留依赖，并允许调用方用新的 context 继续等真实排空。
- 同一个借用来的 Redis/NATS 客户端，不由每个服务各关一次。

Service 和基础设施 Mod 遵守同一套生命周期规则。

## 4. 改并发、失败与恢复逻辑

动手前，沿正式调用入口确认这几件事：谁是拥有者，锁或事务的作用域，准入点在哪里，释放点在哪里。

下面五种结果要分别给出错误和收尾责任：明确拒绝、已经接纳、结果未知、持久确认、投影完成。

改公开类型、配置或线格式时，同时更新生成器、调用方和使用篇。否则同一个 tag 的实现和文档会各说一套。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败。不要靠 sleep 碰运气让测试通过。停机测试要检查在途回调和依赖的释放。持久化测试要检查恢复后的数据和重复输入。

## 5. saga 步骤与 effect 消费者

`wiring/saga.Steps` 和 `wiring/dataengine.SubscribeEffects` 不是 App Mod。

原因是步骤体和 effect handler 常常要用服务 Init 里才发布的能力，比如玩家驻留表、mail 客户端。而 Mod 在服务 Init 之前就启动了。

所以服务在 Init 里 Start 或订阅，在 Shutdown 里 Drain。两者都不增加配置键，只经各自 Mod 的声明读配置。

## 6. 实体同步钩子 `EntitySyncSetup`

`wiring/nest.EntitySyncSetup` 有两个可选钩子：

| 钩子 | 调用时机 | 失败或约束 |
| --- | --- | --- |
| `Attach(manager) (detach, error)` | Init 里 Manager 创建之后调用一次 | 失败则关闭 Manager，Init 失败。返回的 detach 在 Mod 停止、Manager 关闭之后调用 |
| `EntityLoaded` | DataEngine 发布从权威加载的实体之后调用，排在 Mod 自己的 Rebind 之后 | 跑在业务池上，不能阻塞 |

`wiring/selfsync` 是唯一的使用者：Attach 装上 `policy.SelfView`，EntityLoaded 把玩家实体的加载转成 `SelfView.EntityLoaded`。同一个 `SelfSync` 只能装到一个 Mod，第二次 Attach 会报错。

## 7. 单实例锁的 etcd 后端

单实例锁的后端是 `kitetcd.SingletonStore`，在 [wiring/etcd/singleton.go](../../../wiring/etcd/singleton.go)。

它的 opener 在任何 Mod Init 之前运行，从同一份配置的 `etcd.*` 自己建两个独立的 clientv3 客户端：一个做锁操作，一个做 Live 的 Get。它不复用 etcd Mod 的连接。

配置要求：

- 必须显式写 `etcd.endpoints` 或 `etcd.endpoints_env`。
- `singleton.ttl` 必须是整秒。

四种写入：

| 写入 | 做法 |
| --- | --- |
| 抢锁 | `Grant(ttl)`，再一个事务 `If(CreateRevision==0) Then(Put 挂租约) Else(Get)`。没写成就撤销新租约。如果 Else 读到的正是自己的值（回复丢失后重做），就认领那个值挂着的租约 |
| 续锁（同值、同 ttl、本进程持有租约） | 先 `KeepAliveOnce`。它失败就不算续上：租约不存在时返回 applied=false 和当前值，其他错误原样返回。成功后再核对 `Value==expected && Lease==持有的租约` |
| 换值或换 ttl | 申请新租约，`If(Value==expected)` 写入，之后撤销旧租约 |
| ttl=0（业务时间高水位） | 不挂租约 |

其他操作：

- `CompareAndDelete` 按值删除，并尽力撤销租约。
- `Get` 把多个读放进一个事务。超过 128 个时分批，128 是 etcd `--max-txn-ops` 的缺省值。
- `Close` 不撤销租约。停机不完整时，键会留到 ttl 之后过期。

续锁的核对要两个 Cmp，而 `infra/network/etcd.IEtcd.Txn` 只收一个，所以这里直接用 clientv3。

## 8. 回归测试

| 改动范围 | 测试 |
| --- | --- |
| ManagerMod 启停顺序 | `TestManagerModStartsAfterAndStopsBeforeTheInfrastructureItsManagersUse`（`wiring/manager`），经真实 App 按生成的登记顺序起停 |
| saga 步骤与 effect 消费（单元） | `wiring/saga/steps_test.go`、`wiring/dataengine/effects_test.go` |
| saga 步骤与 effect 消费（真实依赖，`-tags integration`） | `framework/saga` 的 `TestRealJetStreamNativeStepsEndToEnd`、`TestRealJetStreamParticipantKill9`；生成工程的 `TestGeneratedSagaNativeStepsAndEffectConsumer`（经正式 Mod、生成 DAO 回执、真实 Nest）；`wiring/dataengine` 的 `TestRealSubscribeEffectsDeliversEachEffectOnce` |
| selfsync | `wiring/selfsync/selfsync_test.go`：真实 gateway TCP 上的全量→增量、重连全量、首个全量排在 ACK 之后、第二条连接与旧连接关闭、Ingress 回调、只能装一次、未接推送能力时整轮重试。`example_client_test.go` 是 Go 客户端解码示例 |
| `*_env` 取值规则 | `wiring/mods/mods_test.go` 的 `TestEnvValuesRule` |
| 各连接 Mod 的 `*_env` | `wiring/mongo/config_test.go`、`wiring/redis/config_test.go`、`wiring/etcd/etcd_mod_test.go`、`wiring/nats/nats_mod_test.go`：变量取代配置值、变量没设置或为空时 Init 点名拒绝、账号规则、错误不带值 |
| 连接 Mod 的整体写法 | `wiring/config_schema_test.go` 的 `TestConnectionModsDeclareEnvironmentKeysAndResolveThemAtInit`：键都已声明、配置检查不要求变量、Init 拒绝或通过 |
| 驱动侧凭据处理 | `infra/storage/mongo/driver` 的 `TestApplyCredentialMergesIntoTheURIAuthOptions`；`infra/network/nats/driver` 的 `TestBuildNatsOptionsCarriesTheSeparateAccount`、`TestConnectErrorDoesNotCarryURLCredentials`、`TestRedactedURLsHidesTheWholeUserinfo` |
| 运维工具连接 | `wiring/sidmerge` 的 `TestSidesConnectLikeTheGameProcess` |
| 真实鉴权实例（`-tags integration`） | `wiring/{mongo,redis,nats,etcd}/credentials_integration_test.go`，见下文 |
| 单实例锁（不需要 etcd） | `wiring/etcd/singleton_test.go`：缺地址、`_env`、非整秒 ttl、Close 幂等 |
| 单实例锁（`-tags integration`） | `wiring/etcd/singleton_integration_test.go`，每个用例自己起单节点 etcd：抢锁 / 续锁 / 释放、回复丢失后认领、租约过期后续锁失败、续租失败不算续上、换值换 ttl、ttl=0、200 键 Get、etcd 冻结时遵守 ctx 截止时间、业务时间高水位 |
| 单实例锁真实进程演练 | `scripts/testdata/singleton-etcd-drill/singleton-etcd-drill.sh` |

真实鉴权实例上的端到端用例以 `ROOST_IT_AUTH_*` 环境变量准入，只由 [auth-credentials.sh](../../../wiring/scripts/integration/auth-credentials.sh) 运行。脚本自己起开了鉴权的私有实例，跑完清理。新增这类用例的包要写进脚本，根包的 `TestAuthCredentialsScriptNamesEverySuite` 会检查包清单。

## 9. 改配置声明之后

增加或改变配置声明后，执行 `go generate ./...`，再检查生成工程的配置检查和编译。

全部包的列表见[源码索引](../PACKAGES.md)。Gate 的接线见[实施方案](../GATEWAY-IMPLEMENTATION.md)。

## 限制

- 一个 sid 只能在一种服务类型里装 saga Mod。`saga.coordinators` 按 sid 静态分区，这条要靠部署保证。
- ManagerMod 排空超期时，App 不再停止排在它之前启动的 Mod，也不释放单实例锁。
- 单实例锁停机不完整时，`Close` 不撤销租约，锁键要等 ttl 过期后新进程才能拿到。
- 单实例锁不沿用 etcd Mod 的 `localhost:2379` 缺省。没写 `etcd.endpoints` 或 `etcd.endpoints_env` 时，打开单实例锁会直接报错。
- 同一个 `SelfSync` 只能装到一个 Mod。
- web Mod 不做鉴权。生产环境要把它放在鉴权代理之后，再写 `web.allow_public_addr`。
