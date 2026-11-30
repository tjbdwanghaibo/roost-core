# 其他包与公共基础设施：实现与维护

除了 Nest、DataEngine、Sync 这些核心链路，框架还有一批各管一件小事的包：游戏 AI、容器、索引、safemap、etcd 和 NATS 的接口与驱动、数据迁移注册表。这篇写给要改这些包的人：改动时要守住哪些契约，源码和测试在哪里，改完要跑什么。

只是想在项目里用这些包，先读[设计与使用](../guide/14-foundation.md)。

改完任何一个包，先跑这组单元测试：

```sh
GOWORK=off go test -race -count=1 ./gameplay/ai ./infra/base/container ./infra/base/index ./infra/base/misc ./infra/base/safemap \
  ./infra/network/etcd/... ./infra/network/nats/... ./infra/network/ownerroute ./infra/storage/migration ./internal/operation
```

## 包一览

| 包 | 目录 | 内容 |
| --- | --- | --- |
| ai | `gameplay/ai` | 黑板、行为树节点与 JSON 组装、策略、控制器和 AI 心跳 |
| container | `infra/base/container` | 桶、整数键 map、对象池、拓扑排序 |
| etcd | `infra/network/etcd` | 发现、选举、watch、本地镜像的接口 |
| etcd/driver | `infra/network/etcd/driver` | 上述接口的 etcd 实现 |
| index | `infra/base/index` | 泛型内存索引 |
| internal/operation | `internal/operation` | 停机用的准入与在途计数（`Lifetime`）、串行化停止入口（`Serial`） |
| internal/rangecontract | `internal/rangecontract` | 遍历回调契约的共用测试辅助 |
| migration | `infra/storage/migration` | 按版本登记并执行迁移步骤的 `Registry` |
| misc | `infra/base/misc` | 整数约束、hash 等叶子工具 |
| nats | `infra/network/nats` | 消息、RPC、JetStream 和 JetStream 日志的接口 |
| nats/driver | `infra/network/nats/driver` | 上述接口的 nats.go 实现 |
| ownerroute | `infra/network/ownerroute` | 按归属服把命令路由到本地或远端 |
| safemap | `infra/base/safemap` | 生成 DAO 集合和框架注册表用的并发 map |

## 必须守住的契约

### 接口包不依赖驱动

`infra/network/etcd` 和 `infra/network/nats` 只定义接口，不 import nats.go、etcd 客户端或各自的 `driver` 包。具体客户端只出现在 `driver` 子包里。新增接口时也不要在签名里带驱动库的类型。

### 遍历回调

框架交给业务的 Range（容器、map、实体管理器、生成 DAO 的 `RangeX`）都遵守同一套回调契约：

1. 回调里对同一容器调用 Get / Set / Delete / Clear / 嵌套 Range，不死锁，不 panic。
2. 回调返回 false 后 Range 立即返回，不再调用回调。跨桶、跨分片也一样。
3. 不交出不存在的条目。交出的键都在遍历期间真实存在过，同一个键至多交出一次。
4. 遍历开始时就在、期间没被删除的键恰好交出一次，值是它当时的值。
5. 遍历期间被删除、还没走到的键：快照实现可能仍交出删除前的值，活遍历实现不交出。回调里新增的键是否交出不承诺，和 Go map 一样。

`SmallSafeMap`、`ShardedSafeMap`、`BucketHolder`、`Bucket` 和 `KeyMap` 按快照遍历，`FastMap` 是活遍历。`internal/rangecontract` 的 `Check` 用同一组用例覆盖每种容器。新增容器时接上这组用例，参考 `infra/base/container/range_contract_test.go` 和 `infra/base/safemap/range_contract_test.go`。

### 对象池

`ObjectPool` 只能在一个调用栈里用，不能跨 goroutine 共享。它内嵌的 `sync.Pool` 是并发安全的，但工作表和空闲表是没有同步的切片。

- 从空闲表取回的对象原样交出，不调用 `resetFunc`。只有从 `sync.Pool` 取出的对象才会重置。
- 同一个对象重复 `Put` 会被忽略，不会让之后两次 `Get` 交出同一个对象。
- `Release` 把对象全部还给 `sync.Pool`；`Clear` 直接丢弃，用于不能再复用的对象。

### 停机

`internal/operation.Lifetime` 是仓内停机对象共用的准入与在途计数。它只做停机的前两步：

1. `Stop` 关闭准入，可重复调用。之后 `Begin` 返回 false。
2. `Wait(ctx)` 等已准入的调用全部 `End`。ctx 先结束时返回 ctx 的错误，准入保持关闭，计数不变；换一个新 ctx 再调用 `Wait` 会继续等同一批。

第三步“排空后释放资源”（关连接、交还依赖）由使用方在 `Wait` 返回 nil 之后自己做，`Lifetime` 不持有资源。

`Begin` 返回 true 的调用必须恰好 `End` 一次。ctx 取消只代表调用方不再等，不会替在途调用 `End`。`Lifetime` 零值可用，但只有一次生命：`Stop` 之后不能重新打开，需要停了再启动的对象每次启动用一个新的 `Lifetime`。

`internal/operation.Serial` 串行化一个停止入口（`Close` / `StopWithContext`）。同一时刻只有一个调用在做停止步骤；并发的后到者等它做完，再按对象状态判断，已关闭就返回 nil。后到者的等待受它自己的 ctx 约束，ctx 先结束就返回 ctx 的错误，对象状态不变，之后可以再调用。零值可用。

### JetStream 日志

`infra/network/nats` 的 `JetStreamLog` 把 JetStream 流当作权威事件日志，Saga 协调器用它。它提供：

- fenced 发布：单条或原子批量，首条带通配期望序号；
- 从流 leader 读最后一条、按序号有序读取与跟随、清理；
- 持久消费者的 ack floor、KV、对象存储、散播请求。

每次发布的结果分三类，调用方据此决定重发还是停下：

| 结果 | 含义 | 调用方怎么做 |
| --- | --- | --- |
| 返回 nil | 已持久。单条可能是 Duplicate，即之前那次已经落库 | 继续 |
| `errors.Is(err, ErrLogOutcomeUnknown)` | 没收到服务端答复（超时、断连、选主），可能已经落库 | 用同样的消息（同 MsgID）和同一个 fence 重发来判定 |
| 其余错误 | 这一次确定没有写入：服务端明确拒绝，或发送前就失败 | 按错误处理 |

服务端最低版本是 `MinLogServerVersion`（`"2.12.1"`），流要求 R3 文件存储。一次原子批量最多 `LogBatchMaxMessages`（1000）条，超过返回 `ErrLogBatchTooLarge`，不发送。

驱动侧的 `JetStreamLogClient` 和 `JetStreamClient` 共用一条连接，由 `Assemble` 装进 `Assembly.Log`。Wiring 的 `NatsMod` 把它发布为能力 `nats.log`（`mods.ModNatsLog`）。实现上有两点要知道：

- 原子批量的批头按 ADR-50 手写，因为 nats.go v1.53.1 没有原子批量的高层 API。
- `LastMsg` 走流 leader 回答的 `STREAM.MSG.GET`，不走 direct get。落后的副本可能回答旧消息。

### AI 心跳

`NewBeatController` 让 `Controller` 在实体心跳上用独立的登记驱动决策，登记名缺省是 `DefaultBeatName`（`"ai"`）。周期取策略的 `TickInterval`；策略不实现时取 `BeatConfig.Period`，缺省 `DefaultBeatPeriod`（500ms），且必须是 `heartbeat.Periods` 之一。`TickInterval` 返回 0、没有策略、或被冻结且不是定时冻结时停拍。`FreezeFor` 定时冻结期间照常跳，到期那一拍恢复。

心跳与定时冻结的完整契约在[时间与定时器的实现篇](10-time.md)讲行为控制的那一节。

## 修改并发、失败与恢复相关的代码

动手前，沿正式调用入口确认：谁拥有这个对象，锁或事务的作用域，准入点和释放点在哪里。

每种结果都要有明确的错误和收尾责任：明确拒绝、已经接纳、结果未知、持久确认、投影完成。

改公开类型、配置或线格式时，同时更新生成器、调用方和设计与使用篇。不要让同一个 tag 的实现和文档出现两套契约。

修并发问题时，用可控的 barrier 或时钟先构造出修复前的失败，不要靠 sleep 碰运气通过。停机测试要检查在途回调和依赖释放。持久化测试要检查恢复后的数据和重复输入。外部系统的真实故障单独测。

## 源码位置

<details>
<summary>展开源码文件与导出类型</summary>

### ai

| 源码 | 导出类型 |
| --- | --- |
| [behavior_strategy.go](../../../gameplay/ai/behavior_strategy.go) | `ActionEnd`、`BehaviorContext`、`BehaviorStrategyOptions`、`BehaviorStrategy`（含分阶段：`NewStagedStrategy`、`SetStage`、`Stage`、`ErrStageUnknown`、`DefaultMaxEvents`）、`TaskflowAction` |
| [blackboard.go](../../../gameplay/ai/blackboard.go) | `Blackboard` |
| [beat.go](../../../gameplay/ai/beat.go) | `BeatConfig`（`NewBeatController`、`DefaultBeatName`、`DefaultBeatPeriod`：AI 独立心跳） |
| [controller.go](../../../gameplay/ai/controller.go) | `ControllerHooks`、`Controller`（含 `FreezeFor` / `FrozenUntil`） |
| [decision_strategy.go](../../../gameplay/ai/decision_strategy.go) | `DecisionHost`、`DecisionStrategy` |
| [nodes.go](../../../gameplay/ai/nodes.go) | `ParallelPolicy`、`Parallel`、`Repeat`、`UntilSuccess`、`Succeeder`、`Condition`、`Guard`、`Cooldown`、`TimeLimit`、`RandomSelector`、`EventReceived`、`SetStage`、`Traced` |
| [strategy.go](../../../gameplay/ai/strategy.go) | `Context`、`Strategy`、`StoppableStrategy`、`Event`、`EventStrategy` |
| [tree.go](../../../gameplay/ai/tree.go) | `Status`、`Node`、`FuncNode`、`Sequence`、`Selector`、`Inverter` |
| [tree_parser.go](../../../gameplay/ai/tree_parser.go) | `Registry`（含 `TraceNodes`）、`Stages`（`ParseTree`、`ParseStages`） |

### container

| 源码 | 导出类型 |
| --- | --- |
| [bucket.go](../../../infra/base/container/bucket.go) | `BucketHolder`、`Bucket` |
| [keymap.go](../../../infra/base/container/keymap.go) | `Key`、`KeyMap` |
| [object_pool.go](../../../infra/base/container/object_pool.go) | `ObjectPool` |
| [topologic_sort.go](../../../infra/base/container/topologic_sort.go) | `TopologicalSortCache` |

### etcd

| 源码 | 导出类型 |
| --- | --- |
| [client.go](../../../infra/network/etcd/client.go) | `IEtcd`、`KV`、`Cmp`、`CmpTarget`、`CmpOp`、`Op`、`OpType`、`TxnResponse` |
| [config.go](../../../infra/network/etcd/config.go) | `Config` |
| [discovery.go](../../../infra/network/etcd/discovery.go) | `IDiscovery`、`ServiceInfo`、`IServiceWatcher`、`IServiceWatcherStatus`、`ServiceEvent` |
| [election.go](../../../infra/network/etcd/election.go) | `IElection`、`IFencedElection`、`IElectionFactory` |
| [errors.go](../../../infra/network/etcd/errors.go) | 没有导出类型，只有函数或内部实现 |
| [local_mirror.go](../../../infra/network/etcd/local_mirror.go) | `PrefixSnapshot`、`IPrefixSnapshotReader`、`LocalMirrorConfig`、`LocalMirrorPublishOptions`、`LocalMirrorEntry`、`LocalMirrorStatus`、`LocalMirrorChangeType`、`LocalMirrorChange`、`LocalMirrorHandler`、`LocalMirrorSubscribeOptions`、`ILocalMirror`、`ILocalMirrorSubscriber` |
| [watch_callback.go](../../../infra/network/etcd/watch_callback.go) | 没有导出类型，只有函数或内部实现 |
| [watcher.go](../../../infra/network/etcd/watcher.go) | `IWatcher`、`IWatcherError`、`IWatcherReady`、`WatchHandler`、`IWatchSubscription`、`WatchEvent`、`EventType`、`WatchOption` |

### etcd/driver

| 源码 | 导出类型 |
| --- | --- |
| [assembly.go](../../../infra/network/etcd/driver/assembly.go) | `Assembly` |
| [client.go](../../../infra/network/etcd/driver/client.go) | `Client` |
| [discovery.go](../../../infra/network/etcd/driver/discovery.go) | `Discovery` |
| [election.go](../../../infra/network/etcd/driver/election.go) | `ElectionFactory` |
| [local_mirror.go](../../../infra/network/etcd/driver/local_mirror.go) | 没有导出类型，只有函数或内部实现 |
| [local_mirror_subscription.go](../../../infra/network/etcd/driver/local_mirror_subscription.go) | 没有导出类型，只有函数或内部实现 |
| [watcher.go](../../../infra/network/etcd/driver/watcher.go) | 没有导出类型，只有函数或内部实现 |

### index

| 源码 | 导出类型 |
| --- | --- |
| [index.go](../../../infra/base/index/index.go) | `Index`、`OrderedIndex` |

### internal/operation

| 源码 | 导出类型 |
| --- | --- |
| [lifetime.go](../../../internal/operation/lifetime.go) | `Lifetime` |
| [serial.go](../../../internal/operation/serial.go) | `Serial` |

### internal/rangecontract

| 源码 | 导出类型 |
| --- | --- |
| [rangecontract.go](../../../internal/rangecontract/rangecontract.go) | `Ops`、`Subject` |

### migration

| 源码 | 导出类型 |
| --- | --- |
| [migration.go](../../../infra/storage/migration/migration.go) | `Versioned`、`Step`、`Registry` |

### misc

| 源码 | 导出类型 |
| --- | --- |
| [hash.go](../../../infra/base/misc/hash.go) | 没有导出类型，只有函数或内部实现 |
| [integer.go](../../../infra/base/misc/integer.go) | `Integer` |

### nats

| 源码 | 导出类型 |
| --- | --- |
| [client.go](../../../infra/network/nats/client.go) | `IClient`、`MsgHandler`、`Msg`、`ISubscription` |
| [config.go](../../../infra/network/nats/config.go) | `Config` |
| [errors.go](../../../infra/network/nats/errors.go) | 没有导出类型，只有函数或内部实现 |
| [jetstream.go](../../../infra/network/nats/jetstream.go) | `JetStreamStorage`、`JetStreamDeliverPolicy`、`IJetStream`、`JetStreamConfig`、`JetStreamPublishOptions`（含业务头 `Headers`）、`JetStreamPublishAck`、`JetStreamConsumerConfig`、`JetStreamHandler`、`JetStreamMsg`、`IJetStreamSubscription` |
| [jetstream_log.go](../../../infra/network/nats/jetstream_log.go) | `JetStreamLog`、`LogStreamConfig`、`LogStreamInfo`、`LogMsg`、`LogFence`、`LogPublishAck`、`LogFollow`、`LogKV`、`LogKVConfig`、`LogKVEntry`、`LogObjects`、`LogObjectConfig`、`LogObjectInfo`；哨兵错误 `ErrLog*`、`MinLogServerVersion`、`LogBatchMaxMessages` |
| [message.go](../../../infra/network/nats/message.go) | `NatsMsg`、`BroadcastType` |
| [raw.go](../../../infra/network/nats/raw.go) | `RawClient`、`PendingLimits`、`DrainSubscription`、`InboxClientFactory` |
| [rpc.go](../../../infra/network/nats/rpc.go) | `IRpc`、`RpcCallback`、`RetryPolicy` |
| [subject.go](../../../infra/network/nats/subject.go) | `SubjectBuilder` |

### nats/driver

| 源码 | 导出类型 |
| --- | --- |
| [assembly.go](../../../infra/network/nats/driver/assembly.go) | `Assembly` |
| [client.go](../../../infra/network/nats/driver/client.go) | `Client` |
| [jetstream.go](../../../infra/network/nats/driver/jetstream.go) | `JetStreamClient` |
| [jetstream_log.go](../../../infra/network/nats/driver/jetstream_log.go) | `JetStreamLogClient` |
| [options.go](../../../infra/network/nats/driver/options.go) | `ClientOptions` |
| [raw.go](../../../infra/network/nats/driver/raw.go) | 没有导出类型，只有函数或内部实现 |
| [raw_inbox.go](../../../infra/network/nats/driver/raw_inbox.go) | 没有导出类型，只有函数或内部实现 |
| [rpc.go](../../../infra/network/nats/driver/rpc.go) | `RPCClient` |
| [subscription.go](../../../infra/network/nats/driver/subscription.go) | 没有导出类型，只有函数或内部实现 |

### ownerroute

| 源码 | 导出类型 |
| --- | --- |
| [bus.go](../../../infra/network/ownerroute/bus.go) | `BusTransport` |
| [route.go](../../../infra/network/ownerroute/route.go) | `OwnerRoute`、`Resolver`、`Transport`、`Router` |

### safemap

| 源码 | 导出类型 |
| --- | --- |
| [fast.go](../../../infra/base/safemap/fast.go) | `FastMap` |
| [hash.go](../../../infra/base/safemap/hash.go) | `Integer` |
| [map.go](../../../infra/base/safemap/map.go) | `IMap`、`Entry`、`HashFunc`、`ComputeFunc` |
| [sharded.go](../../../infra/base/safemap/sharded.go) | `ShardedSafeMap` |
| [small.go](../../../infra/base/safemap/small.go) | `SmallSafeMap` |

</details>

## 示例与工具源码

下面这些目录是示例和工具，不算生产模块。示例展示具体怎么接线，性能脚本提供专用负载。

- [cmd/mongocheck/main.go](../../../cmd/mongocheck/main.go)、[check.go](../../../cmd/mongocheck/check.go)：Mongo 部署的只读检查。判定规则见 [DataEngine 设计篇](../guide/03-dataengine.md)的“DataEngine 对 MongoDB 的最低要求”一节。
- [cmd/walinspect/main.go](../../../cmd/walinspect/main.go)
- [examples/configgen/cfg/cfg_gen.go](../../../examples/configgen/cfg/cfg_gen.go)
- [examples/configgen/main.go](../../../examples/configgen/main.go)
- [examples/lubanreal/gen/Item.go](../../../examples/lubanreal/gen/Item.go)
- [examples/lubanreal/gen/Tables.go](../../../examples/lubanreal/gen/Tables.go)
- [examples/lubanreal/gen/TbItem.go](../../../examples/lubanreal/gen/TbItem.go)
- [examples/lubanreal/main.go](../../../examples/lubanreal/main.go)
- [examples/robotdemo/main.go](../../../examples/robotdemo/main.go)
- [scripts/perf/nest-msg/main.go](../../../scripts/perf/nest-msg/main.go)
- [scripts/perf/sync-aoi/async.go](../../../scripts/perf/sync-aoi/async.go)
- [scripts/perf/sync-aoi/client.go](../../../scripts/perf/sync-aoi/client.go)
- [scripts/perf/sync-aoi/main.go](../../../scripts/perf/sync-aoi/main.go)
- [scripts/perf/sync-aoi/nest.go](../../../scripts/perf/sync-aoi/nest.go)
- [scripts/perf/sync-aoi/trace.go](../../../scripts/perf/sync-aoi/trace.go)

## 跑测试

单元测试用文首那条命令。按行为筛选时常用这几个方向：`Test.*Range`、`Test.*Close`、`Test.*Cancel`、`Test.*Replay`。

真实 etcd 和 NATS 的用例带 `integration` 构建标签，默认不编译。缺少环境时它们会 SKIP，SKIP 不算通过。

| 用例 | 需要的环境 | 怎么跑 |
| --- | --- | --- |
| etcd/driver 的 `real_etcd_integration_test.go`、`cluster_failover_integration_test.go` | `PATH` 上有 `etcd` 可执行文件；集群故障用例只在 darwin 和 linux 上编译 | `GOWORK=off go test -tags integration -race -count=1 ./infra/network/etcd/driver` |
| nats/driver 的 `real_nats_integration_test.go` | 私有 NATS，地址放在 `ROOST_DATAENGINE_IT_NATS_URL`，可以用 `scripts/mirror-local.sh` 起 | `GOWORK=off go test -tags integration -race -count=1 -run '^TestReal' ./infra/network/nats/driver` |
| nats/driver 的 `jetstream_log_real_integration_test.go` | 私有三节点集群，`ROOST_NATS_CLUSTER_URL` 与 `ROOST_NATS_CLUSTER_ROOT` | `scripts/nats-cluster.sh test`，它会起集群、设好环境再跑 |

<details>
<summary>展开测试文件与主要用例</summary>

### ai

- [beat_test.go](../../../gameplay/ai/beat_test.go)：`TestTheAIBeatsAtTheStrategysIntervalAndStopsWhenIdleOrFrozen`、`TestFreezeForRecoversOnTheFirstBeatAfterItEnds`、`TestTheAIDecidesOnItsOwnHeartbeat`
- [stage_test.go](../../../gameplay/ai/stage_test.go)：`TestEventsReachTheTreeOnTheNextTickAndAreDroppedWhileFrozen`、`TestStagedStrategySwitchesAfterTheTickAndInterruptsTheOldTree`、`TestParseStagesBuildsStagedTreesWithEventAndSetStageLeaves`、`TestTraceReportsEveryNodeWhenTheRegistryTracesNodes`
- [behavior_test.go](../../../gameplay/ai/behavior_test.go)：`TestNodesGuardCooldownRepeatParallel`、`TestBehaviorStrategyDrivesTreeThroughController`、`TestTaskflowActionInterruptHook`、`TestParseTreeAssemblesAndRuns`、`TestBehaviorStrategyDeterministicDecisions`，其余见文件
- [controller_test.go](../../../gameplay/ai/controller_test.go)：`TestControllerFailedInitKeepsPreviousStrategy`、`TestBehaviorTreeReadyDoesNotAdvanceSequence`、`TestBlackboardConcurrentAccessKeepsEveryWorkersWrite`、`TestTaskflowActionLaunchedInsideARunnerCallbackStillCompletes`、`TestAFrozenControllerStillDeliversTheCompletionATreeIsWaitingFor`，其余见文件
- [decision_strategy_test.go](../../../gameplay/ai/decision_strategy_test.go)：`TestDecisionStrategyCommitsBothOrNeither`、`TestDecisionStrategyRejectsInvalidHostAndAmbiguousSnapshots`
- [decision_vs_behavior_test.go](../../../gameplay/ai/decision_vs_behavior_test.go)：`TestDecisionAndBehaviorObserveTheSameInputAtDifferentBoundaries`

### container

- [container_test.go](../../../infra/base/container/container_test.go)：`TestBucketHolder`、`TestKeyMap`、`TestTopologicalSort`、`TestObjectPoolReusesFreelistObjectsWithoutReset`、`TestObjectPoolPutMovesObjectBetweenLists`，其余见文件
- [range_contract_test.go](../../../infra/base/container/range_contract_test.go)：`TestContainerRangeContract`

### etcd/driver

- [assembly_test.go](../../../infra/network/etcd/driver/assembly_test.go)：`TestAssembleBuildsDiscoveryAndElectionsOnOneConnection`
- [cluster_failover_integration_test.go](../../../infra/network/etcd/driver/cluster_failover_integration_test.go)：`TestRealEtcdThreeNodeLeaderLossPreservesWatchDiscoveryAndElection`
- [discovery_shutdown_test.go](../../../infra/network/etcd/driver/discovery_shutdown_test.go)：`TestDiscoverySuppressesLeaseLostWarningAfterDeregister`、`TestDiscoveryWarnsWhenLeaseLostUnexpectedly`、`TestDiscoveryReregistersAfterUnexpectedLeaseLoss`、`TestDiscoveryDoesNotReregisterAfterDeregister`、`TestDiscoveryRejectsDuplicateRegisterWithoutLeakingFirstRegistration`，其余见文件
- [election_test.go](../../../infra/network/etcd/driver/election_test.go)：`TestElectionFirstCampaignKeepsPreCampaignLeaderChannel`、`TestElectionLeaderPreservesBackendError`、`TestElectionCampaignContextCancellationAfterElectionDoesNotLoseLeadership`、`TestElectionFenceTracksLeadershipTerm`、`TestElectionResignClearsLifecycleBeforeReturning`，其余见文件
- [local_mirror_test.go](../../../infra/network/etcd/driver/local_mirror_test.go)：`TestLocalMirrorAppliesWatchEventsAndReturnsIndependentValues`、`TestLocalMirrorWaitsForServerWatchReadiness`、`TestLocalMirrorResnapshotsAfterWatchCloses`、`TestLocalMirrorPublishesAndUsesRevisionCAS`、`TestLocalMirrorUsesNativeEtcdPrefixSemantics`，其余见文件
- [real_etcd_integration_test.go](../../../infra/network/etcd/driver/real_etcd_integration_test.go)：`TestRealEtcdGetOfAMissingKeyIsNotFound`、`TestRealEtcdCloseAfterLeaseVanishedIsClean`、`TestRealEtcdFailedCampaignRevokesItsLease`、`TestRealEtcdCanceledWinningCampaignLeavesNoPhantomLeader`、`TestRealEtcdCanceledWaitingCampaignRevokesItsLease`，其余见文件
- [stop_contract_test.go](../../../infra/network/etcd/driver/stop_contract_test.go)：`TestDiscoveryDeregisterStopContract`、`TestAssemblyCloseStopContract`、`TestClientCloseErrorIsReportedOnceThenNil`、`TestClientConcurrentCloseAllReturnNil`、`TestClientCallsAfterCloseFailFastWithErrClosed`，其余见文件
- [watcher_test.go](../../../infra/network/etcd/driver/watcher_test.go)：`TestWatcherReadyWaitsForServerResponse`、`TestWatcherReadyReportsCompactedStartRevision`、`TestWatcherReadyReportsUnexpectedChannelClose`、`TestServiceWatcherReportsUnexpectedChannelClosure`、`TestServiceWatcherCloseIsNotReportedAsFailure`

### etcd

- [watch_callback_test.go](../../../infra/network/etcd/watch_callback_test.go)：`TestWatchCallbackDeliversInOrderAndReportsHandlerError`、`TestWatchCallbackRecoversPanicAndExplicitCloseIsClean`、`TestWatchCallbackReportsWatcherAndContextTermination`、`TestSubscribeAndWatchCallbackRefuseMissingParts`
- [watch_lifetime_test.go](../../../infra/network/etcd/watch_lifetime_test.go)：`TestEtcdLifetimeConcurrentCloseWaitsForHandlerAndWatcherAndPreservesError`、`TestEtcdLifetimeParentCancellationStartsCleanupBeforeHandlerReturns`、`TestEtcdLifetimeCallbackCloseBudgetIncludesOwnedWatcher`、`TestEtcdLifetimeCallbackErrorAndExplicitCloseOwnership`

### index

- [index_test.go](../../../infra/base/index/index_test.go)：`TestIndexQuery`、`TestOrderedIndexDefaultOrdersIntegersNumerically`、`TestOrderedIndexCustomLessWins`、`TestUpsertAcceptsAValueThatIsNotEqualToItself`、`TestDefaultOrderHandlesKeysOfDifferentDynamicTypes`，其余见文件

### internal/operation

- [lifetime_test.go](../../../internal/operation/lifetime_test.go)：`TestLifetimeStopDrainsOnlyAdmittedCalls`、`TestLifetimeWaitIsBoundedRetryableAndReportsTheRealDrain`、`TestLifetimeZeroValueWaitWithoutCallsReturnsNil`
- [serial_test.go](../../../internal/operation/serial_test.go)：`TestSerialLaterCallerWaitsWithinItsOwnContext`

### migration

- [migration_test.go](../../../infra/storage/migration/migration_test.go)：`TestRegistryRun`、`TestRegistriesRefuseNilReceiversAndNilData`、`TestRegistryRefusesEachInvalidStepAndRequest`

### misc

- [misc_test.go](../../../infra/base/misc/misc_test.go)：`TestHash64IsDeterministicAndSpreads`

### nats/driver

- [client_test.go](../../../infra/network/nats/driver/client_test.go)：`TestNatsClientNilBoundaryFailsClosed`、`TestInvokeNatsHandlerContainsAndReportsPanic`、`TestSubscriptionValidationRejectsANilHandler`、`TestClientTranslatesEachTransportErrorToItsSentinel`、`TestClientRefusesInvalidSubjectsQueuesAndHandlers`，其余见文件
- [closed_state_test.go](../../../infra/network/nats/driver/closed_state_test.go)：`TestEveryExportedDriverMethodHasAClosedStateCheck`、`TestEveryExportedDriverMethodReportsErrClosedAfterClose`、`TestACallAdmittedBeforeCloseFinishingAfterItReportsErrClosed`、`TestInFlightCallAsyncExpiresAsErrClosedAfterClientClose`、`TestCallsRacingCloseEitherCompleteOrReportErrClosed`，其余见文件
- [jetstream_test.go](../../../infra/network/nats/driver/jetstream_test.go)：`TestJetStreamTerminalClassification`、`TestInvokeJetStreamHandlerContainsPanic`、`TestJetStreamStreamConfigMapping`、`TestJetStreamConsumerConfigMappingDefaults`、`TestJetStreamNakBackoffIsBounded`，其余见文件。其中推迟结算的用例覆盖：推迟后 ack、Drain 等推迟的结算、handler 错误或 panic 优先、订阅结束后拒绝推迟、Stop 取消后台工作但 `Closed` 仍等结算
- [jetstream_log_test.go](../../../infra/network/nats/driver/jetstream_log_test.go)：`TestBuildLogMessagesRejectsBeforeSending`、`TestBuildLogMessagesPutsTheFenceOnTheFirstAndCommitOnTheLast`、`TestLogAPIErrorClassification`、`TestParseBatchAck`、`TestLogFollowStopWaitsForTheCallbackWithinItsContext`，其余见文件
- [jetstream_log_real_integration_test.go](../../../infra/network/nats/driver/jetstream_log_real_integration_test.go)：`TestRealLogWildcardFenceSerializesOneWriter`、`TestRealLogConcurrentWritersExactlyOneWins`、`TestRealLogAtomicBatchSemantics`、`TestRealLogAtomicBatchLimits`、`TestRealLogLeaderKillKeepsAckedWritesAndResolvesUnknowns`，其余见文件
- [options_test.go](../../../infra/network/nats/driver/options_test.go)：`TestHandleNatsDisconnectLogsExpectedCloseAsInfo`、`TestHandleNatsDisconnectLogsUnexpectedErrorAsError`、`TestIgnoreDiscoveredServersIsAnOptInThatReachesTheConnection`
- [real_nats_integration_test.go](../../../infra/network/nats/driver/real_nats_integration_test.go)：`TestRealRawRequestAndSubscriptionDrain`、`TestRealRawSlowConsumerAndCloseWaitForActualCallback`、`TestRealRawCancellationDoesNotReplayAnAdmittedRequest`、`TestRealScopedInboxReusesSubscriptionAndCancelsOnlyItsWaiter`、`TestRealNatsEveryExportedMethodAnswersFromTheDriverStateAfterAnUndrainedClose`，其余见文件。其中：
  - `TestRealJetStreamDeferredSettleKeepsTheDurableFlowingAndAcksAfterDrain`：推迟结算时，同一 durable 的后续消息照常进回调；Drain 之后的 settle 仍会 ack，消息不重投。
  - `TestRealJetStreamSubscribeUpdatesAnExistingDurableInPlace`：已存在的 durable，可变字段原地更新；不可变字段冲突时，错误里点名流、durable 和处置命令。
- [rpc_contract_test.go](../../../infra/network/nats/driver/rpc_contract_test.go)：`TestRPCBudgetAssemblyCloseBoundsCallbackDrain`、`TestRPCBudgetPendingTerminalRacesCompleteOnce`、`TestRPCBudgetAssemblyClosesCompletedPool`、`TestRPCBudgetStopRetainsFullQueueFallbackAndAllowsRetry`、`TestRPCBudgetCallbackCanCancelItsOwnStopWait`，其余见文件
- [rpc_test.go](../../../infra/network/nats/driver/rpc_test.go)：`TestRpcClientStopCancelsPendingCalls`、`TestRpcClientDispatchCallbackCompletesWhenPoolRejects`、`TestRpcClientCallAsyncAfterStopCancelsImmediately`、`TestRpcClientPendingHasSingleTerminalWinner`、`TestRpcClientCancelsOneHundredThousandPendingExactlyOnce`，其余见文件

### nats

- [nats_test.go](../../../infra/network/nats/nats_test.go)：`TestPermanentIsIdempotentAndNilSafe`、`TestDefaultRetryPolicyDoesNotRetryNonIdempotentRPC`

### ownerroute

- [route_test.go](../../../infra/network/ownerroute/route_test.go)：`TestRouterExecutesLocalCommand`、`TestRouterSendsRemoteCommand`、`TestRouterRefusesInvalidKeysAndOwnerlessRoutes`、`TestTransportAndRouterRefuseMissingParts`

### safemap

- [bench_test.go](../../../infra/base/safemap/bench_test.go)：基准测试
- [map_test.go](../../../infra/base/safemap/map_test.go)：`TestSmallSafeMapContract`、`TestSmallSafeMapBSONV2RoundTrip`、`TestShardedSafeMapContract`、`TestFastMapContract`、`TestFastMapGrowthAndTombstoneReuse`，其余见文件
- [range_contract_test.go](../../../infra/base/safemap/range_contract_test.go)：`TestSafemapRangeContract`

</details>

## 改完之后

- 跑受影响包的测试。
- 行为变化跨包时，跑全仓测试。
- 涉及并发的改动加 `-race`。
- 涉及生成器的改动，确认重新生成没有漂移，并在正式使用生成结果的工程里验证。
- 容量承诺只按新的测量结果改。性能结论看[性能报告](../../performance/README.md)。

## 限制

- `infra/storage/migration` 的 `Registry` 只负责登记步骤，并在调用 `Run` / `RunFrom` 时把数据逐步迁到目标版本。DAO 不会自动迁移，什么时候跑、怎么落库由调用方负责。
- `ObjectPool` 不能跨 goroutine 共享；从空闲表复用的对象不会重置，取出后要自己清理旧状态。
- `JetStreamLog` 要求 nats-server 不低于 2.12.1。版本更低或流的生效配置不符时，`EnsureLogStream` 返回 `ErrLogUnsupportedServer`。
- 真实 etcd 和 NATS 的用例缺环境时会 SKIP。只跑单元测试，覆盖不到真实集群下的选主、断连和 leader 丢失。
- 测试清单只说明有对应的回归入口。改动是否通过，以 `go test` 实际的 PASS、FAIL、SKIP 为准。
