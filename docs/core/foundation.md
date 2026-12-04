# 基础设施包与命令行诊断工具

除 Nest、DataEngine、Sync 等核心链路外，Roost 提供了一组高内聚的基础设施工具包（数据结构、时钟、网络与存储适配）和四个独立命令行诊断/运维工具。各包相互解耦，按需引入即可。

名词不熟可先读[入门与术语](../getting-started/quickstart.md)，实现与契约细节见[基础包实现](../internals/14-foundation.md)，全仓手册导航见[文档总目录](../README.md)。

## 1. 基础设施包选型与使用场景

### 核心基础包速查

| 包 | 路径 | 适用场景 | 关键约束与注意事项 |
| --- | --- | --- | --- |
| `container` | `infra/base/container` | 对象池（`object_pool`）、分桶容器（`bucket`）、键映射（`keymap`）、DAG 拓扑排序（`topologic_sort`，用于 Mod 依赖编排） | 对象归还池后不得再保留可变引用；遍历期间是否允许增删须逐个核对 API 契约 |
| `safemap` | `infra/base/safemap` | 高并发分片读写缓存与进程内查找表（含 `sharded` / `small` / `fast` 实现） | `Range` 复制快照后在锁外回调，回调内可重入读写同一 map；`Read` 在分片读锁内执行，禁止写同一 map；`Compute` 在分片写锁内执行，回调内禁止再访问同一 map |
| `index` | `infra/base/index` | 实体属性或标签的进程内泛型多维内存索引 | 纯内存视图，非数据库索引亦非持久化权威数据，生命周期与清理完全由宿主管理 |
| `clock` | `infra/base/clock` | 业务时钟（带偏移）、单调系统时钟与按 IANA 业务时区计算的业务日历（`Calendar` / `Day`） | 业务规则期限一律走业务时钟，网络/租约/停机走系统时钟；Nest 消息内读 `fctx.Now()`，详见[时间与定时器](time-and-timers.md) |
| `etcd` | `infra/network/etcd` 及 `driver` | 服务发现、主节点选举、配置 watch 与单实例锁后端 | 发现某服务实例不代表持有实体写权限；连接生命周期、断线重订阅与排空停机由 `wiring/etcd` Mod 托管 |
| `nats` | `infra/network/nats` 及 `driver` | 进程间消息、RPC 传输及 JetStream 持久化消费流 | JetStream 消费者支持同步结算与 `DeferSettle` 后台结算，见下方[JetStream 消息结算](#jetstream-消息结算) |
| `ownerroute` | `infra/network/ownerroute` | 将请求定向路由到实体当前可能的归属进程 | 路由表只做性能优化提示，不能替代写入前的持久化 fence/租约校验 |
| `migration` | `infra/storage/migration` | 按版本号显式登记并串联持久化 schema 迁移步骤 | 迁移执行与落库由调用方编排；`EntityRepository` 不会在加载时隐式迁移 DAO schema |

### 其他常用工具包

| 包 | 路径 | 职责与要点 |
| --- | --- | --- |
| `misc` | `infra/base/misc` | 整数泛型约束、hash 等无依赖叶子工具，调用前注意整型范围与溢出约束 |
| `security` | `infra/base/security` | 令牌校验、签名与限流原语；业务鉴权策略、密钥轮换与网络隔离由宿主负责 |
| `mongo`、`redis` | `infra/storage/mongo`、`infra/storage/redis` 及各自 `driver` | 存储抽象契约与具体驱动分包（core 契约不反依赖驱动）；写入结果未知时保留“未知”语义，不强行折算为成功或失败 |
| `bus`、`servicerpc` | `infra/network/bus`、`infra/network/servicerpc` | 服务间消息总线与 RPC 运行时；传输成功、业务成功、幂等和亲和性四者相互独立，需分别设计 |
| `httpclient`、`httpserver`、`webroute` | `infra/network/httpclient`、`httpserver`、`webroute` | HTTP 出入站与代码生成路由支撑，详见下方[HTTP 路由行为](#http-路由行为) |
| `ai` | `gameplay/ai` | 黑板、行为树、分阶段策略、配置驱动选策（`gameplay/ai/decision`）与控制器，由实体心跳或宿主推进 |
| `internal/operation`、`internal/stopcontract`、`internal/rangecontract` | `internal/...` | 内部准入排空、三步停机协议与集合遍历契约测试骨架；**属非稳定内部包，业务代码禁止导入** |

### JetStream 消息结算

JetStream 消费者需要正确区分 ACK、NAK、Term、最大投递次数与订阅排空，不同业务对同一错误类型的重试语义各不相同，由业务 handler 决定：

- **默认同步结算**：handler 返回时由框架根据返回值自动结算。
- **延迟后台结算**：调用 `JetStreamMsg.DeferSettle()` 获取 `settle` 回调并交给后台协程处理，随后 handler 返回 `nil`；若 `DeferSettle()` 返回 `nil`，说明当前消息不允许推迟，应按同步逻辑处理并返回结果。
- 推迟结算期间消息仍处于未确认状态，计入消费者 `MaxAckPending` 并在超过 `AckWait` 后触发 broker 重投。订阅的 `Closed` 通道会等待所有已推迟消息完成结算后才关闭，后台路径必须保证在任何分支下都调用 `settle`。

### HTTP 路由行为

业务 HTTP 路由通过 `wiring/web` 的 `web.*` 配置超时、请求体上限与认证：

| 场景 | 框架行为 |
| --- | --- |
| handler 返回错误（未配置自定义错误映射） | `webroute` 按 `errcode` 映射为 HTTP `400` 或 `500`，内部错误细节不外泄给客户端 |
| handler 发生 panic | `httpserver` 捕获恢复并返回 `500`；若响应体已开始写出则直接中断连接 |
| 路由声明 `compress=gzip` 且响应成功 | 经 `httpserver.JSONCompressed` 按请求头 `Accept-Encoding` 协商压缩；仅对不小于 `1 KiB` 的响应启用 gzip 并自动附加 `Vary` 头 |

## 2. 独立命令行诊断与运维工具

仓库在 `cmd/` 下提供了四个独立的命令行工具，覆盖静态代码检查、数据库上线前校验、停机 WAL 取证和离线确定性回放。它们均可用 `go run` 直接执行，也可交叉编译为静态二进制拷到无 Go 环境的生产机上运行。

### 2.1 `cmd/glsvet`：并发边界与工程规范静态检查

`glsvet` 面向代码提交前和 CI 门禁，专门拦截普通 `go vet` 看不到的 Roost 运行时契约违例：

- **强制检查（发现即报违例，退出码 `1`）**：
  - Nest handler 内禁止裸 `go` 语句或非 `roost-core/worker.Pool` 的异步包装（顺着同文件具名函数调用链追踪）。
  - 禁止在任意 `go func() { ... }()` 内调用 goroutine-local 的框架 API（`RecordUndo`、`RecordUndoToken`、`CurrentRollbackTx`、`CurrentContext`、`CurrentGuardScope`、`GetEntityGuard`）。
  - 禁止忽略准入调用返回值（`Dispatch`、`TryDispatch`、`Publish`、`PublishRequest`、`Submit`、`TrySubmit`、`TryGo`）。
- **复审提示（仅打印 `hint:`，不计入违例、不影响退出码）**：
  - `-clockhints`（默认开启）：检查业务包（相对 `go.mod` 路径包含 `-businessdirs` 指定目录名，默认 `game`）中直接读取 `time.Now`/`Since`/`Until`、`time.Local`/`LoadLocation`，以及 Nest handler 内绕过 `fctx.Now()` 读取业务时钟的代码；确需读取实时/系统时钟处可用 `//glsvet:system-clock <理由>` 或 `//glsvet:live-business-clock <理由>` 豁免。
  - `-stophints`（默认开启）：检查带 `ctx` 参数的停止/关闭类函数（`stop`/`close`/`shutdown`/`deregister`/`drain` 前缀）中未监听 `ctx.Done()` 的裸通道等待。
  - 组件状态写提示：检查实体组件方法内直接写入非 DAO、非函数、未标 `//roost:cache` 的字段，以及组件自行登记 undo 的写法。

常用参数：`[-tests]`（同时检查 `_test.go`）、`[-stophints=true|false]`、`[-clockhints=true|false]`、`[-businessdirs=game]`。
退出码：`0` 无违例（允许有 hint）；`1` 存在违例；`2` 参数非法、目录不存在或文件解析失败。

```sh
# 扫描当前仓库全部业务与框架包（CI 门禁常用）
go run github.com/tjbdwanghaibo/roost-core/cmd/glsvet ./...

# 包含测试文件，并将 game 与 logic 目录纳入业务时钟提示范围
go run github.com/tjbdwanghaibo/roost-core/cmd/glsvet -tests -businessdirs=game,logic ./game/...
```

### 2.2 `cmd/mongocheck`：MongoDB 部署前置只读校验

在生产或 staging 环境部署 DataEngine 前，用 `mongocheck` 一键核对目标 MongoDB 是否满足 [DataEngine 的 MongoDB 部署要求](dataengine.md#准备-mongodb)。工具仅发送 `buildInfo`、`hello`、`getParameter`、`serverStatus` 四个只读命令，不修改任何数据。

逐项核对的 6 项指标与判定标准：
1. **`server-version`**：代码硬底 4.4（事务内隐式建集合），低于 4.4 为 `FAIL`，4.4 为 `WARN`，5.0 及以上为 `PASS`。
2. **`feature-compatibility-version`**：核对 FCV 不低于 5.0 且与二进制主次版本一致。
3. **`topology`**：要求副本集（单节点副本集即可）；单机 standalone 报 `FAIL`，分片 `mongos` 报 `WARN`。
4. **`logical-sessions`**：核对 `hello` 返回 `logicalSessionTimeoutMinutes`，缺失报 `FAIL`。
5. **`transaction-lifetime-limit`**：要求 `transactionLifetimeLimitSeconds == 20`（与 `dataengine.startup_timeout` 默认 60s 配套，保证进程被 `kill -9` 后残留事务在 30s 内回收）；大于 20 报 `FAIL`，小于 20 报 `WARN`。
6. **`storage-engine`**：要求持久化的 `wiredTiger` 存储引擎，非持久化引擎报 `FAIL`。

安全约束与退出码：连接串**只能通过环境变量传入**（默认 `ROOST_MONGO_URI`，可用 `-uri-env` 改名），拒绝命令行参数以防泄露进 `ps` 或 shell 历史；所有输出和报错均自动脱敏，不含连接串、主机名和凭据。退出码：`0` 无 `FAIL`（允许 `WARN`）；`1` 至少一项 `FAIL`；`2` 参数错误或无法连上主节点。

```sh
# 开发/跳板机直接校验
ROOST_MONGO_URI='mongodb://user:pass@mongo1:27017/?replicaSet=rs0' \
  go run github.com/tjbdwanghaibo/roost-core/cmd/mongocheck -timeout 20s

# 交叉编译为静态二进制拷至目标机运行
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o mongocheck ./cmd/mongocheck
PROD_MONGO_URI='mongodb://...' ./mongocheck -uri-env PROD_MONGO_URI
```

### 2.3 `cmd/walinspect`：停机 WAL 检查与隔离取证

当进程异常宕机、重启排空报错或需要排查持久化落盘现场时，使用 `walinspect` 对**已停机**的 Nest WAL 目录进行只读体检，并将结构化 JSON 报告输出到标准输出。

核心行为：严格只读，绝不跳过损坏记录，也绝不推进 checkpoint。传入 `-snapshot` 时，会在指定的新目录创建完整隔离副本（包含原始 WAL 文件拷贝、校验哈希与检查报告），方便保留故障现场同时安全推进生产恢复。

参数：
- `-dir`（必填）：已停机的 WAL 目录路径。
- `-snapshot`（可选）：新建的隔离取证副本输出目录。
- `-max-record-bytes`（可选）：单条记录字节上限，`0` 表示使用 WAL 默认限制。

```sh
# 只读体检停机 WAL 目录
go run github.com/tjbdwanghaibo/roost-core/cmd/walinspect -dir /var/lib/roost/game-1/wal

# 体检并留存完整隔离取证快照
go run github.com/tjbdwanghaibo/roost-core/cmd/walinspect \
  -dir /var/lib/roost/game-1/wal \
  -snapshot /var/backups/wal-incident-01
```

### 2.4 `cmd/worldtbs-replay`：WorldTBS 野外战斗确定性回放

`worldtbs-replay` 直接在真实 WorldTBS 引擎上离线运行野外战斗参考场景，完全不连接线上服务，用于回归验证大地图回合/异步调度的多核确定性（详参[WorldTBS 确定性回放](../gameplay/world-tbs-replay.md)）。

工具读取本地可信 fixture JSON（限制 1 MiB 以内且严格拒绝未知字段），支持在两种不同 worker 并发度下各自从干净状态完整跑一遍，并要求两份完整输出 JSON 逐字节一致；校验通过后向 stderr 输出 SHA-256 摘要，向 stdout 写出格式化轨迹 JSON。

参数：
- `-input`：fixture JSON 文件路径；传 `-` 从 stdin 读取；省略则运行内置参考场景。
- `-workers`：单池 zone/compute worker 数（`1..32`，默认 `1`）。
- `-compare-workers`：对比运行的 worker 数（`0` 关闭，`1..32` 开启双跑逐字节比对）。
- `-print-input`：仅将版本化内置 fixture 以 JSON 导出到 stdout，不执行引擎（不可与 `-compare-workers` 同用）。

```sh
# 用内置场景对比 1 worker 与 8 worker 的执行轨迹是否逐字节一致
go run github.com/tjbdwanghaibo/roost-core/cmd/worldtbs-replay \
  -workers 1 -compare-workers 8 > /tmp/trace.json

# 导出内置 fixture 模板，修改后作为自定义输入回放
go run github.com/tjbdwanghaibo/roost-core/cmd/worldtbs-replay -print-input > /tmp/case.json
go run github.com/tjbdwanghaibo/roost-core/cmd/worldtbs-replay -input /tmp/case.json -workers 4
```

## 3. 代码归属与其他主题索引

新增代码时按依赖半径选择放置位置：仅服务单个核心模块的实现留在对应模块目录内；被多个模块复用的通用数据结构、并发原语、日志和协议抽象才放入 `infra/`。公开工具 API 允许独立演进，不必为了凑内部调用方而强行在框架里制造引用。

其他主题包已归入各自专题文档：

| 包 | 对应手册 |
| --- | --- |
| `actionflow`、`event`、`fctx`、`lock`、`worker`、`goroutine` | [Nest 调度与实体](nest-entity.md) |
| `cache`、`versionstore` | [DataEngine 持久化](dataengine.md) |
| `app`、`lifecycle`、`manager` | [App 与生命周期](app-lifecycle.md) |
| `clock`、`timer`、`heartbeat`、`timedomain` | [时间与定时器](time-and-timers.md) |
| `metrics`、`health`、`log`、`failurelog`、`admin` | [观测、安全与运维](../operations/observability-guide.md) |
| `attribute`、`spatial`、`skill` | [游戏技能、战斗与空间](../gameplay/combat-and-space.md) |

查阅全仓每个 Go 包的源码统计与文档归属，见[全包源码索引](../reference/packages.md)（该索引基于 Git 跟踪的全部 Go 源码提取，含示例、命令与脚本包，不含 `docs` 和 `testdata`，因此总包数会大于 `go test ./...`）。C#/Unity 客户端文档见[客户端 README](../../client/README.md)。

## 4. 修改基础包与接入建议

修改基础包或接入非核心工具包前，重点确认四点：对象所有权归谁、回调执行期是否持锁及能否重入、对象是否会被池化复用、关闭路径能否响应 context 取消。改动网络/存储适配时必须同时覆盖取消路径与结果未知（unknown outcome）路径；改动容器时覆盖遍历期增删与提前返回。

需要注意：仓库中部分公开工具包未被框架主链路直接调用，接入业务前应结合目标场景自行压测验证；单个容器的微基准吞吐不可直接外推为整服容量，容量评估以整服端到端压测为准。
