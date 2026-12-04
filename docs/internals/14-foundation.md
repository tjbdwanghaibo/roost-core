# 14 其他包、公共基础设施与命令行工具

本篇覆盖三大核心之外的基础数据结构与停机原语（`container`/`index`/`safemap`/`misc`/`internal/operation`/`migration`/`ownerroute`）、网络驱动隔离层（`etcd`/`nats` 与各自的 `driver`）、游戏 AI 引擎（`gameplay/ai`）以及仓库自带的四个运维/检查命令行工具（`cmd/glsvet`、`cmd/mongocheck`、`cmd/walinspect`、`cmd/worldtbs-replay`）。业务接入指南见 [公共基础设施指南](../core/foundation.md)。

## 1. 架构分层与边界

```mermaid
flowchart LR
  subgraph Data["数据结构、并发原语与迁移"]
    C["container / index / safemap / misc\n统一 Range 契约 (rangecontract)"]
    Op["internal/operation\nLifetime 准入排空 · Serial 串行停止"]
    Mig["infra/storage/migration\n按版本顺序迁移 Registry"]
  end

  subgraph Net["接口/驱动严格分离 (infra/network/*)"]
    EtcdIF["etcd (纯接口)"] -. 实现 .-> EtcdDrv["etcd/driver\nDiscovery · Election · LocalMirror · Watcher"]
    NatsIF["nats (纯接口)\n含 JetStreamLog"] -. 实现 .-> NatsDrv["nats/driver\nRPC · JetStream · ADR-50 原子批量日志"]
    Route["ownerroute\n按归属服本地/远端路由"]
  end

  subgraph AIAndTools["AI 引擎与离线/静态工具"]
    AI["gameplay/ai\nBlackboard · BehaviorTree · StagedStrategy · BeatController"]
    Cmd["cmd/* 命令行工具\nglsvet · mongocheck · walinspect · worldtbs-replay"]
  end
```

## 2. 关键设计不变量与核心契约

### 接口包与驱动包严格隔离

- `infra/network/etcd` 与 `infra/network/nats` **只定义接口与哨兵错误**，绝不 import `nats.go`、`clientv3` 或各自的 `driver` 子包，方法签名中不得泄露驱动类型。
- 驱动关闭后全部导出方法必须快速失败返回 `ErrClosed`（由 `nats/driver/closed_state_test.go` 与 `etcd/driver/stop_contract_test.go` 守卫）。

### 容器遍历契约与对象池限制

1. **统一 `Range` 契约**（由 [internal/rangecontract/rangecontract.go](../../internal/rangecontract/rangecontract.go) 统一验证）：
   - 回调内对同一容器执行 `Get`/`Set`/`Delete`/`Clear`/嵌套 `Range` 不死锁、不 panic；回调返回 `false` 立即跨桶/跨分片中止。
   - 交出的键在遍历期间必真实存在且至多出现一次；开始时存在且期间未被删的键必恰好出现一次。
   - `SmallSafeMap`、`ShardedSafeMap`、`BucketHolder`、`Bucket`、`KeyMap` 为快照遍历；`FastMap` 为活遍历（期间删除且尚未走到的键不交出）。
2. **`ObjectPool` 单栈限制**：[object_pool.go](../../infra/base/container/object_pool.go) 内嵌的 `sync.Pool` 并发安全，但内部工作表与空闲表无锁，**严禁跨 goroutine 共享**；从空闲表取出的对象不调用 `resetFunc`（由调用方清理），重复 `Put` 同一对象被忽略；`Release` 归还 `sync.Pool`，`Clear` 直接丢弃。

### 停机原语（`internal/operation`）

- **`Lifetime`**（[lifetime.go](../../internal/operation/lifetime.go)）：只负责停机前两步——`Stop` 幂等关闭准入（之后 `Begin` 返回 `false`），`Wait(ctx)` 等待全部已准入调用完成 `End`。`ctx` 超时仅返回错误，不改变准入状态也不替在途调用 `End`，允许换新 `ctx` 继续等待；资源释放（第三步）由调用方在 `Wait` 返回 `nil` 后执行。零值可用但一次性，重启须构造新实例。
- **`Serial`**（[serial.go](../../internal/operation/serial.go)）：串行化停止入口（`Close` / `StopWithContext`），同一时刻仅一个调用执行停机逻辑，并发后到者按各自 `ctx` 等待完成后复查状态，零值可用。

### `JetStreamLog` 权威事件日志契约

[infra/network/nats/jetstream_log.go](../../infra/network/nats/jetstream_log.go) 与 [driver/jetstream_log.go](../../infra/network/nats/driver/jetstream_log.go) 支撑 Saga 协调器的分区权威日志：
- **服务端与批量上限**：要求 nats-server ≥ `MinLogServerVersion`（`"2.12.1"`）与 R3 文件存储（否则 `EnsureLogStream` 返回 `ErrLogUnsupportedServer`）；单次原子批量上限 `LogBatchMaxMessages`（`1000` 条，超限返回 `ErrLogBatchTooLarge` 不发送）。
- **三类发布语义**：返回 `nil` 表示已持久（含重复 MsgID 命中去重）；`errors.Is(err, ErrLogOutcomeUnknown)` 表示未收到答复（超时/断连/选主），调用方必须用**同 MsgID + 同 fence**重发判定；其余错误代表明确未写入。
- **驱动实现细节**：因 `nats.go` 尚无原子批量高层 API，驱动按 ADR-50 手写原子批头；`LastMsg` 强制走流 leader 应答的 `STREAM.MSG.GET`，禁用 direct get 防止落后副本返回旧消息。`JetStreamLogClient` 与 `JetStreamClient` 共用连接，经 `NatsMod` 发布为 `mods.ModNatsLog`。

### `gameplay/ai` 与 `infra/storage/migration`

- **AI 引擎**：`gameplay/ai` 提供线程安全 `Blackboard`、行为树节点、JSON 装配（`ParseTree` / `ParseStages`）、`DecisionStrategy` 与分阶段 `BehaviorStrategy`；`NewBeatController` 经独立实体心跳驱动决策与 `FreezeFor` 定时冻结（详见 [10 时间与定时器](10-time.md)）。
- **数据迁移注册表**：[migration.go](../../infra/storage/migration/migration.go) 的 `Registry` 仅负责按版本序登记并执行迁移步骤（`Run` / `RunFrom`），DAO 不会自动触发迁移，时机与落库由调用方掌控。

## 3. 仓库自带命令行工具（`cmd/*`）

| 命令 | 源码入口 | 核心职责与运行约束 |
| --- | --- | --- |
| **`glsvet`** | [cmd/glsvet/main.go](../../cmd/glsvet/main.go)、[business_waits.go](../../cmd/glsvet/business_waits.go)、[clockhints.go](../../cmd/glsvet/clockhints.go)、[componentfields.go](../../cmd/glsvet/componentfields.go)、[stophints.go](../../cmd/glsvet/stophints.go) | 强制校验 Nest handler 并发边界（禁止 handler 内裸 `go` 或非 `worker.Pool` 的 `.Go` 异步包装，追踪同文件辅助调用）；附带三类不失败提示（`-stophints` 停机通道读未 `select ctx`、`-clockhints` 业务目录直读 `time.Now`/时钟、组件非 DAO/非 `//roost:cache` 字段写入）。退出码：`0` 通过、`1` 存在违例、`2` 参数/解析失败 |
| **`mongocheck`** | [cmd/mongocheck/main.go](../../cmd/mongocheck/main.go)、[check.go](../../cmd/mongocheck/check.go) | 面向运维的 MongoDB 部署只读体检，核对是否满足 DataEngine 最低要求（版本、副本集、`transactionLifetimeLimitSeconds` 等）。连接串**仅从环境变量**（默认 `ROOST_MONGO_URI`，`-uri-env` 可改）读取，输出脱敏且仅发 `hello`/`buildInfo`/`getParameter`/`serverStatus`。退出码：`0` 无 FAIL、`1` 有 FAIL、`2` 用法或连接失败 |
| **`walinspect`** | [cmd/walinspect/main.go](../../cmd/walinspect/main.go) | 离线检查停机状态的 Nest WAL 目录（调用 `nestwal.Inspect`），可选生成完整隔离副本、文件哈希与 JSON 报告；**绝不跳过损坏记录或推进 checkpoint** |
| **`worldtbs-replay`** | [cmd/worldtbs-replay/main.go](../../cmd/worldtbs-replay/main.go) | 在真实 WorldTBS 引擎上离线复放战场基准用例（仅读取本地 ≤1MiB 可信 JSON 夹具或内置参考场景，不连运行中服务，支持二次复跑校验确定性后输出 JSON） |

## 4. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **容器、索引与并发 Map** | [infra/base/container/bucket.go](../../infra/base/container/bucket.go)、[object_pool.go](../../infra/base/container/object_pool.go)、[infra/base/index/index.go](../../infra/base/index/index.go)、[infra/base/safemap/map.go](../../infra/base/safemap/map.go)、[sharded.go](../../infra/base/safemap/sharded.go)、[fast.go](../../infra/base/safemap/fast.go) | 分桶/对象池/拓扑排序、泛型内存索引、并发 Map 与遍历契约 |
| **停机原语、路由与迁移** | [internal/operation/lifetime.go](../../internal/operation/lifetime.go)、[serial.go](../../internal/operation/serial.go)、[internal/rangecontract/rangecontract.go](../../internal/rangecontract/rangecontract.go)、[infra/network/ownerroute/route.go](../../infra/network/ownerroute/route.go)、[infra/storage/migration/migration.go](../../infra/storage/migration/migration.go) | 停机准入排空、串行关闭、Range 共用测试套件、归属服路由、版本迁移 |
| **etcd 与 NATS 驱动** | [infra/network/etcd/client.go](../../infra/network/etcd/client.go)、[local_mirror.go](../../infra/network/etcd/local_mirror.go)、[etcd/driver/assembly.go](../../infra/network/etcd/driver/assembly.go)、[infra/network/nats/jetstream_log.go](../../infra/network/nats/jetstream_log.go)、[nats/driver/jetstream_log.go](../../infra/network/nats/driver/jetstream_log.go)、[nats/driver/rpc.go](../../infra/network/nats/driver/rpc.go) | 发现/选主/本地镜像、NATS RPC/JetStream 与 ADR-50 原子批量日志驱动 |
| **游戏 AI 与工具入口** | [gameplay/ai/controller.go](../../gameplay/ai/controller.go)、[behavior_strategy.go](../../gameplay/ai/behavior_strategy.go)、[tree_parser.go](../../gameplay/ai/tree_parser.go)、[beat.go](../../gameplay/ai/beat.go)、[cmd/glsvet](../../cmd/glsvet)、[cmd/mongocheck](../../cmd/mongocheck)、[cmd/walinspect](../../cmd/walinspect)、[cmd/worldtbs-replay](../../cmd/worldtbs-replay) | 黑板/行为树/分阶段策略/AI 心跳、静态检查与离线运维/复放 CLI |

## 5. 验证与回归测试入口

```bash
# 全量公共基础包、AI 与命令行工具竞态回归
GOWORK=off go test -race -count=1 \
  ./gameplay/ai ./infra/base/container ./infra/base/index ./infra/base/misc ./infra/base/safemap \
  ./infra/network/etcd/... ./infra/network/nats/... ./infra/network/ownerroute \
  ./infra/storage/migration ./internal/operation \
  ./cmd/glsvet ./cmd/mongocheck ./cmd/walinspect ./cmd/worldtbs-replay

# 真实 etcd 集群故障切换集成测试（需 PATH 含 etcd；集群用例仅支持 darwin/linux）
GOWORK=off go test -tags integration -race -count=1 ./infra/network/etcd/driver

# 真实 NATS 驱动集成测试（需私有 NATS，可先用 scripts/mirror-local.sh 启动）
ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:4222 \
  GOWORK=off go test -tags integration -race -count=1 -run '^TestReal' ./infra/network/nats/driver

# 真实三节点 NATS JetStreamLog 原子批量与 leader 失活集成测试
ROOST_NATS_CLUSTER_ROOT=/tmp/roost-log-nats bash scripts/nats-cluster.sh test
```
