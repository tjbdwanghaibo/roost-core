# Wiring 装配

Wiring 把数据库、调度器、同步总线这些能力接进一个 App。你在配置里写连接和参数，在代码里声明要用的 Mod，App 负责排依赖顺序、构造实例、启动和关闭。

要给服务加一个能力、换一套部署的连接串和口令，或者写一个新的 Mod，读这一篇。数据怎么保存、消息怎么执行，回到对应的核心模块去看。

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/13-wiring.md)，全部模块见[模块总目录](../README.md)。

## 1. 职责范围

Wiring 的目标是让业务方便地接入能力：业务通过 Mod、配置和少量 option 使用能力，App 排序依赖并管理生命周期。

Wiring 只做四件事：读配置、查询和注册依赖、构造实例、把生命周期委托给能力本身。其余的事各有归属：

| 事情 | 归属 |
| --- | --- |
| 领域 Server 的 sweep / retry | service |
| 运维 HTTP | infra/observe/ops |
| 统计采集、窗口、文件和周期运行 | framework/statslog |
| Gate 的绑定、队列和 NATS 收发 | 见 [Gate 实施方案](../GATEWAY-IMPLEMENTATION.md) |

源码的分包方式见[分类方案](../PACKAGE-REORGANIZATION.md)。

## 2. 各类 Mod 提供什么

| Mod 类别 | 创建或连接的能力 | 依赖与关闭责任 |
| --- | --- | --- |
| mongo / redis / nats / etcd | 外部资源驱动 | 配置、连接、健康检查与有界关闭 |
| nest / lock / manager | 调度、锁和本地单例管理 | 服务完成后排空工作；不重复拥有 App 单实例锁 |
| dataengine | WAL、Projector、Repository；业务 effect 消费者用 `SubscribeEffects` | 恢复 gate、投影、outbox 和持久资源按依赖关闭；effect 订阅在服务 Shutdown 里 Drain |
| remoteentity | Remote 与 Mirror 运行能力 | 权威存储、缓存、总线与持久 fence |
| syncbus | 服务间状态总线 | 只读 `syncbus` 配置段，不回退旧的 room / sync 配置段；缺省前缀 `roost.sync`，流名由前缀推出 |
| saga | 协调器和步骤能力；业务步骤运行时 `Steps` 不是 Mod，在服务 Init 里 Start | 存储、消息与系统期限；`Steps` 在服务 Shutdown 里 Drain |
| configdata | 表加载、快照与监听 | 数据完整校验后才发布 |
| ops / statslog | 探针、管理与周期统计 | 生命周期与有界工作排空 |

### 2.1 连接与凭据的环境变量（`*_env`）

部署时，连接串、账号和口令通常放在环境变量里，比如 Kubernetes Secret。mongo、redis、etcd、nats 四个连接 Mod 的地址键和凭据键各有一个伴随键 `<键>_env`，值写**环境变量名**。配置文件里只写变量名，不写口令：

```yaml
mongo:
  uri: mongodb://127.0.0.1:27017/?replicaSet=rs0   # 本地缺省；部署时被 MONGO_URI 取代
  uri_env: MONGO_URI
  username_env: MONGO_USERNAME
  password_env: MONGO_PASSWORD
  auth_source: admin
redis:
  addr_env: REDIS_ADDR
  username_env: ""        # 叠加层写空串，清掉下层（例如容器配置）声明的凭据：无鉴权的部署
  password_env: ""
```

每个 Mod 支持的键和账号规则如下。账号规则在 Init 时检查，报错不带值。

| Mod | 有 `_env` 的键 | 账号规则 |
| --- | --- | --- |
| mongo | `mongo.uri`、`mongo.username`、`mongo.password`。`mongo.auth_source` 不是密钥，没有 `_env` | 用户名与口令同时写或都不写。写了 `mongo.username` 时，`mongo.uri` 不能再带 `user:password@`：两处都有账号时驱动会静默用后者，所以这里直接拒绝。`mongo.auth_source` 只跟 `mongo.username` 用；URI 里的账号用 `?authSource=`。单独写的账号会并进 URI 的认证选项，保留 URI 的 `authMechanism`；不写 `auth_source` 时用 URI 的 `authSource` |
| redis | `redis.addr`、`redis.username`（ACL 用户）、`redis.password` | 写了用户名就要有口令；只有口令时用 default 用户。`redis.cluster_addrs` 没有 `_env`，因为服务 Mod 按它判断是不是 Cluster 并检查 hash tag，从变量读就要每个服务 Mod 都解析一遍 |
| etcd | `etcd.endpoints`（变量值用逗号分隔）、`etcd.username`、`etcd.password` | 用户名与口令同时写或都不写 |
| nats | `nats.url`、`nats.username`、`nats.password`。后两个经 nats.go 的 `UserInfo` 传入 | 用户名与口令同时写或都不写。写了用户名时，`nats.url` 不能再带 userinfo。不支持 token、nkey 和 creds 文件；token 可以写在 URL 的 userinfo 里 |

#### 取值规则

取值规则只在 `wiring/mods` 的 `EnvValues` 里实现一次。四个 Mod 和下面这些运维入口共用它：`wiring/nats.Connect` / `ServerURL`、`wiring/mongo.Connection`、单实例锁用的 `wiring/etcd.SingletonStore`、`wiring/sidmerge`。

| 情况 | 结果 |
| --- | --- |
| `<键>_env` 没写或为空串 | 取 `<键>` 本身的值 |
| `<键>_env` 写了变量名，变量有值 | 变量的值取代 `<键>`，两端空白会去掉，和配置里字符串的读法相同。**两者都写时变量优先**，不报冲突：配置里的 `<键>` 留作本地缺省 |
| 变量没设置、为空或只有空白 | Mod Init 拒绝启动。报错点名 `<键>_env`、变量名和 `<键>`，不带任何值；同一个 Mod 的缺失一次报全 |
| 变量名含字母、数字、下划线以外的字符，或以数字开头 | 配置检查就拒绝。报错只点名键，不回显写进去的内容，因为那里可能误填了口令本身 |

#### 配置检查不读环境变量

App 启动前的声明检查、`--check-config` 和 doctor 只检查 `_env` 里变量名的格式，不要求变量已设置。这些键都在 Mod 的 ConfigSchema 里声明，doctor 的 `config-schema` 认识它们。所以在镜像构建或 CI 里，没有部署密钥时检查照样能过。

变量有没有设置，在 Mod Init 时判断。App 启动时这一步仍然先于任何连接，缺变量会在连接之前失败。

生产环境要求必须有 Redis 地址，这条规则把 `redis.addr_env` 算作已写地址。

#### 日志和报错里不出现凭据

- Mongo 的 “connected” 日志只记脱敏后的 URI，口令换成 `***`。单独写的口令不进日志。
- NATS 的连接失败报错，以及 “connected” / “reconnected” 日志，会把地址里的 userinfo 整段盖掉。token 写在用户名位置，所以用户名也一并盖掉。
- Redis 和 etcd 只记地址。

### 2.2 Mongo 库名前缀（`mongo.database_prefix`）

同一台机器上几个工程共用一个 Mongo 时，用 `mongo.database_prefix` 让它们的库名不冲突。生成器生成的工程会把它写成工程名。

```yaml
mongo:
  database_prefix: planet
dataengine:
  database: game        # Mongo 里实际是 planet_game；按服分库的数据在 planet_game_<sid>
```

#### 前缀加在哪里

Mongo 驱动和 `infra/storage/mongo` 都不知道前缀。Mongo Mod 用 `wiring/mongo.WithDatabasePrefix` 把驱动客户端包一层，再交给其他 Mod：

- `Database(name)` 打开 `<前缀>_<name>`。
- `DatabaseForSid(base, sid)` 打开 `<前缀>_<base>_<sid>`。
- 系统库 `admin`、`local`、`config` 原样打开。

DataEngine、Remote、saga 和业务代码都用这个客户端，所以前缀只加一次。

#### 配置和代码里怎么写库名

`dataengine.database`、`dataengine.databases`、`saga.database`、`remote_entity.mongo.database` 和业务代码里都写不带前缀的库名。前缀为空时，这些名字就是 Mongo 里的库名。运行期的缺省是空前缀。

#### 映射库名和实际库名

库名映射表 `DatabaseMap` 由 `wiring/dataengine.NewDatabaseMap(configured, prefix, sid, resolver)` 构造，它给出两种库名：

| 方法 | 返回 | 给谁用 |
| --- | --- | --- |
| `Physical(logical)` | 映射库名，不带前缀 | 经过前缀客户端打开库的代码 |
| `Effective(logical)` / `Effectives()` | Mongo 里实际打开的库名，已加前缀，规则同 `mods.PrefixedDatabase` | 不经过前缀客户端的代码，以及要和别处记下的库名作比较的地方 |

用实际库名的地方：

- `DAODatabaseFile` 返回实际库名，按服分库时再接 `_<sid>`。`schemamigrate` 和 `sidmove players` 不传 `-db` 时用它选库。
- 合服（`wiring/sidmerge`）打开的库和共置判断。

显式传 `-db` 时，写的就是完整的实际库名，工具不再加前缀。

#### 校验

- 前缀只能用字母、数字、`_` 和 `-`，不能是系统库名，最多 40 字节。
- DataEngine 按加了前缀之后的名字核对 Mongo 的 63 字节库名上限，`--check-config` 和 Init 都会查。

**警告：改前缀等于换库。** 先停写、排空 WAL、迁移数据，再改前缀。WAL 目录里的 `databases.json` 只记映射库名，不记前缀。所以有未投影记录时改前缀，重启不会拒绝，积压的记录会投影进新前缀的库。前缀应在项目开始时定下，之后不要改。

## 3. 接入顺序

1. 声明共享基础设施 Mod 和服务专属 Mod。依赖顺序由 App 的依赖图排，不用靠业务按某种顺序添加。
2. 服务在 Init 里从 Registry 取接口。
3. Start / Serve 完成后，才开放业务准入。

业务要读的配置键，在业务自己的 ConfigSchema 里声明，不要加到 Mod 的手写白名单里。

## 4. 生命周期

- 谁创建资源，谁负责关闭。从 Registry 借来的能力不要再关一次。
- 需要固定停机时长的 Mod 实现 `app.ModStopBudgetProvider`，用 `StopBudget()` 声明预算，比如 DataEngine 声明 `dataengine.shutdown_timeout`，用来排空 WAL 与投影。App 在 `shutdown.total_timeout` 里先给未声明的 Mod 留出固定保底，再把声明的预算分出去；预算之和超过上限时按比例缩放并告警。部署给进程的停机时间要算上这些预算。
- 配置校验失败和连接失败要在启动时报清楚。缺依赖时直接失败，不要用零值降级掩盖。

## 5. 扩展新的 Mod

1. 先确定 core 接口和唯一的状态机。
2. 再定义配置结构、约束和 capability。
3. 最后写 Mod 的创建、注册、Start 和 Stop。

为它补上生命周期、配置、依赖和失败清理的测试，并用一个真实生成的工程确认能声明、能消费这个能力。

只有本项目用的业务规则留在应用里。不要为了装配方便，另写一套持久化或并发协议。

## 限制

- `StopWithContext` 超时返回时，工作不一定已经排空。仍被回调使用的连接不能释放，要等回调结束。
- 改 `mongo.database_prefix` 时，重启不会检查 WAL 里有没有未投影记录。先停写、排空 WAL、迁移数据，再改。
- `redis.cluster_addrs` 不能从环境变量读，要直接写在配置里。
- NATS 不支持 token、nkey 和 creds 文件鉴权。token 只能写在 `nats.url` 的 userinfo 里。
- 配置检查不会发现环境变量没设置。缺变量要到 Mod Init 时才报错。
