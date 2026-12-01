# 联盟 `Join` 分散到 16 个联盟时的吞吐

总线改成按顺序键派发之后（见 [rpc-dispatch-20261104](../rpc-dispatch-20261104/README.md)），一个 alliance 实例上 16 个联盟各一个并发的 `Join` 仍然只有 16～18 次/秒。这次测量逐个排查候选，找到两处跨联盟的串行点：实体锁错位和投影器的 effect 顺序类。两处都去掉后，16 个联盟的 `Join` 从 21～26 次/秒提到 90～130 次/秒；单并发延迟不变。

结论适用于“一个 alliance 实例、16 个联盟各一个并发、strict Remote 写”这种负载。数据来自一台有后台负载的 macOS 开发机，延迟只作量级参考。

## 两处串行点

### 实体锁错位

这是一个缺陷，已经修复。

`EntityManager.build` 在规范 ID 之前就按 `param.Id` 向 `LockManager` 取锁。生成的 lifecycle `Create` / `GetOrCreate` 只给唯一号，这时 `param.Id` 还是 0。结果是**运行期新建的实体全部共用 ID 0 的一把锁**。`LockId` 校验两边都是 0，没有拦住。

用例里的 16 个联盟和全部守卫都是运行期新建的。它们的 Nest 消息、`EnsureGuard` 的新建，都在抢这一把锁。

回归测试是 `TestEntityManagerCreateByUniqueIDGetsItsOwnLock`。修复前它报 `entity 103439 holds the lock of id 0`。

### 投影器的 effect 顺序类

这是一条契约。现在的缺省已经改为按实体有序，见下文“effect 缺省按实体有序之后”。

每条入会和退出记录都带“成员变化”effect。原来带 effect 的记录之间按 WAL 顺序投影，由 `projector_parallel.go` 里的 `effectOrderKey` 实现。每条记录单独一个 Mongo 事务，约 16～18 ms。

记录之间还有一次 checkpoint fsync。`checkpoint_interval` 缺省 20 ms，不比单条投影时间长；本机 macOS 上一次 fsync 约 10～12 ms。

strict Remote 写要等投影和发布都完成才答复。所以 RPC 吞吐就等于这条串行通道的吞吐。

### 两处的关系

只修实体锁，吞吐不变，因为仍被 effect 顺序类卡住。两处都去掉时（测量时 effect 顺序类只在实验里去掉），16 个联盟的 `Join` 从 21～26 次/秒提到 90～130 次/秒。

## 测量环境与方法

测量时间与版本：2026-11-05，基线是 main `ea31ec7c`。

| 项目 | 取值 |
| --- | --- |
| 机器 | macOS，Apple M5，10 核 |
| Go | 1.27.3 |
| 依赖 | `scripts/mirror-local.sh` 起的私有依赖，偏移 34000：Mongo 三节点副本集、NATS 三节点 JetStream、Redis 单机；另外自起 etcd |
| 被测进程 | 生成的 game-demo 二进制，起**一个** alliance 实例（3000，`alliance.max_members` 500） |
| 调用方 | 生成的路由 `BusClient`，带路由缓存 |
| 样本 | 本机有后台负载，单样本，延迟只作量级 |

探针用例和 `TestAllianceE2ERPCConcurrency` 用同一套 harness，按下面的顺序跑：

1. 16 并发建 16 个联盟。
2. 用 `Info` 预热。
3. 单并发：新玩家 `Join`，`Leave`，同一批玩家再 `Join`（守卫已存在）。
4. 16 并发，每个联盟一个 worker，各跑 16 次：新玩家 `Join`，`Leave`，守卫已存在的玩家 `Join`（入另一个联盟）。

每段前后抓 `/metrics` 全文。16 并发段中还抓 goroutine 聚合、CPU / block / mutex profile（8s）和执行 trace（3s）。为此在生成工程里临时加了 `net/http/pprof`，用环境变量开关，探针之外不存在。

比较的检出如下：

| 检出 | 含义 |
| --- | --- |
| 修前 | main `ea31ec7c` |
| 锁修复 | 同一基线，加上 `framework/entity` 的实体锁修复 |
| 实验：去 effect 顺序类 | 基线把 `projectionConflictKeys` 里的 `effectOrderKey` 去掉，只用于测量，没有提交 |
| `ckpt500` | 配置 `dataengine.projection.checkpoint_interval: 500ms` |

## 结果

每格是“次/秒 · p50”。所有检出 failed=0。

| 检出 | 新玩家 `Join` ×16 | `Leave` ×16 | 守卫已存在 `Join` ×16 | 新玩家 `Join` ×1 | 守卫已存在 `Join` ×1 |
| --- | --- | --- | --- | --- | --- |
| 修前 1 | 26.3 · 588 ms | 25.5 · 628 ms | 21.5 · 728 ms | 13.0 · 74 ms | 16.1 · 60 ms |
| 修前 2 | 22.1 · 702 ms | 20.8 · 717 ms | 24.1 · 653 ms | 12.3 · 77 ms | 17.1 · 57 ms |
| 修前 3 | 20.6 · 747 ms | 23.8 · 658 ms | 24.9 · 640 ms | 13.1 · 77 ms | 14.4 · 69 ms |
| 锁修复 1（负载高，单并发也慢） | 11.9 · 1.36 s | 13.3 · 1.19 s | 15.3 · 967 ms | 8.2 · 117 ms | 12.2 · 81 ms |
| 锁修复 2 | 22.0 · 701 ms | 23.2 · 675 ms | 21.3 · 743 ms | 10.8 · 90 ms | 14.1 · 70 ms |
| 实验：去 effect 顺序类 | 54.7 · 273 ms | 62.2 · 234 ms | 63.3 · 233 ms | 13.0 · 76 ms | 16.1 · 60 ms |
| 实验 + 锁修复 | **90.0** · 170 ms | **130.3** · 113 ms | **110.0** · 123 ms | 12.7 · 77 ms | 16.2 · 61 ms |
| 修前 + ckpt500 | 40.9 · 379 ms | 42.4 · 369 ms | 40.9 · 376 ms | 10.8 · 93 ms | 14.2 · 71 ms |
| 锁修复 + ckpt500 | 39.2 · 378 ms | 43.9 · 343 ms | 35.8 · 420 ms | 12.0 · 80 ms | 14.8 · 67 ms |
| 实验 + ckpt500 | 52.1 · 288 ms | 69.6 · 223 ms | 69.0 · 220 ms | 11.1 · 85 ms | 16.2 · 60 ms |

单并发的数字各检出之间基本不变。这符合预期：一条请求的延迟由它自己的往返决定。

## 各阶段耗时

下表是 16 并发“守卫已存在 `Join`”一段前后 `/metrics` 的差值，共 256 次。

| 阶段 | 修前 2 | 实验 | 实验 + 锁修复 |
| --- | --- | --- | --- |
| Nest 派发总耗时（`nest_dispatch_cost`，均值） | 646 ms | 225 ms | 136 ms |
| 其中等 strict 确认（`remote_entity_remote_confirm_wait`） | 590 ms | 85 ms | 83 ms |
| Remote 写准备（`remote_prepare_latency`，两次 `GrantWrite` 与加载） | 32 ms | 34 ms | 33 ms |
| handler 持锁（`nest_handler_lock_hold`） | 14.8 ms | 14.6 ms | 18.9 ms |
| WAL 批次 / 追加 | 256 / 256 | 256 / 256 | 64 / 256 |
| WAL fsync（均值） | 10.4 ms | 9.8 ms | 10.0 ms |
| Remote 发布单个事务 / 其中写“已发布” | 17.8 / 17.4 ms | 18.9 / 18.1 ms | 15.5 / 14.1 ms |
| 写门等待（`remote_write_gate_wait`，512 次） | 约 0 | 约 0 | 约 0 |

执行 trace 的 3s 窗口里，投影器 goroutine 的时间分布：

- 修前：Mongo 网络等待约 1.16s，checkpoint fsync（`nestwal.storeCheckpoint`）约 0.88s。
- ckpt500：网络约 2.18s，fsync 约 0.25s。一轮结束时的确认仍然存在。

CPU 约 0.12 核（8.14s 采样 980ms），瓶颈不在计算。

## 逐个排查的候选

| 候选 | 是否串行点 | 依据 |
| --- | --- | --- |
| 总线 | 否 | 按顺序键派发后已修，16 个 handler 同时在跑 |
| Nest io / 业务池 | 否 | 四次 goroutine 快照里 43～48 个派发 worker 空闲。16 个入会 handler 里 14～16 个停在 `remoteWriteBatch.Commit → waitTrackedRemoteTransaction`（等 strict 确认），没有在池里排队 |
| Remote 写额度 / 写门 | 否 | 写门等待约 0，没有写准入拒绝 |
| 守卫新建与认领 | 不是主因，但暴露了实体锁错位 | 16 并发时新玩家和守卫已存在的玩家吞吐相当 |
| strict Remote 写的 Mongo 往返 | 是，经投影器串行起作用 | 确认等待占派发时间的 91% |
| 列表 / 全量查询 | 没有出现 | CPU / 网络等待 profile 和 goroutine 快照里都没有 |

各项的细节：

- `GrantWrite` 是每个实体自己的 CAS（`_remote_entity_meta` 按 `_id`），不是全局额度。准备阶段两个实体各一次，让单条 `Join` 多约 30 ms。这是单联盟热点延迟的一部分，不会让不同联盟互相串行。
- 守卫新建：16 并发时新玩家对守卫已存在的玩家，修前吞吐是 20.6～26.3 对 21.5～24.9。单并发时新玩家多 10～17 ms，来自守卫冷加载未命中、新建和首写认领。修前快照里，两个不同玩家（6107010、6109010）的 `EnsureGuard` 等在同一个 `ReentrantMutex` 上；实验检出里 16 个 handler 有 8 个停在这里。
- strict Remote 写：每条记录的 Mongo 事务在投影器的一条通道里逐个提交，strict 写要等它。
- 查询：`Join` 期间的 Mongo `Find` 只有三类：Remote 提交 outbox 的待发布分页（每页 ≤256，按状态索引）、DataEngine effect outbox 的认领、新玩家守卫的按 ID 冷加载。没有按 kind 扫描、`ListOwnedRemoteEntities` 或“全部联盟”之类的查询。Redis 上只有路由登记与续期。

## effect 缺省按实体有序之后

根据上面的结果，effect 的缺省顺序改成了**按实体有序**。原来的全局 WAL 顺序保留为配置 `dataengine.projection.effect_order: wal`，缺省关闭。契约和仓库内消费者的核对见 [DataEngine 实现篇](../../../framework/impl/03-dataengine.md)的“effect 顺序范围”一节。

这次对照的条件：

- 同一台机器、同样的配置、同一个探针用例。这组对照不开 pprof 采样。
- 私有 `scripts/mirror-local.sh`，偏移 36000。
- 修前是 main `a2762377`，已含实体锁修复。修后是同一基线加上这个改动；生成的 alliance 配置不写 `effect_order`，也就是取缺省 `entity`。
- 修前和修后交替跑。本机负载高，修后第 1 轮开始时 load average 约 45。

每格是“次/秒 · p50”。

| 检出 | 新玩家 `Join` ×16 | `Leave` ×16 | 守卫已存在 `Join` ×16 | 新玩家 `Join` ×1 | 守卫已存在 `Join` ×1 |
| --- | --- | --- | --- | --- | --- |
| 修前 1 | 23.0 · 691 ms | 24.4 · 647 ms | 25.3 · 634 ms | 10.9 · 92 ms | 12.5 · 72 ms |
| 修前 2 | 25.0 · 630 ms | 25.9 · 614 ms | 26.0 · 598 ms | 13.0 · 77 ms | 12.0 · 66 ms |
| 修前 3 | 25.7 · 622 ms | 27.1 · 583 ms | 26.7 · 589 ms | 12.1 · 81 ms | 16.0 · 62 ms |
| 修后 1 | **108.4** · 134 ms | **125.4** · 101 ms | **137.7** · 100 ms | 14.1 · 71 ms | 16.6 · 59 ms |
| 修后 2 | **92.5** · 154 ms | **100.9** · 128 ms | **128.0** · 113 ms | 11.8 · 80 ms | 15.4 · 64 ms |
| 修后 3 | **94.0** · 156 ms | **103.8** · 134 ms | **118.5** · 125 ms | 12.3 · 80 ms | 16.3 · 59 ms |
| 修后 + `effect_order: wal` | 22.8 · 688 ms | 24.6 · 654 ms | 25.9 · 609 ms | 11.6 · 83 ms | 14.8 · 67 ms |

全部 failed=0，进程日志里 0 条 ERROR。

- 16 并发吞吐提高约 4～5 倍。
- 单并发不变，一条请求的延迟由它自己的往返决定。
- 打开 `wal` 后回到修前的数字。说明这个配置项端到端生效，原来的行为仍然可用。

## 复跑

正式入口是 `TestAllianceE2ERPCConcurrency`：

```sh
ROOST_MIRROR_LOCAL_HOME=<私有目录> ROOST_MIRROR_LOCAL_OFFSET=<偏移> scripts/mirror-local.sh up
source <私有目录>/roost-dataengine-it/env.sh
ALLIANCE_E2E_PERF=1 ALLIANCE_E2E_RUN='^TestAllianceE2ERPCConcurrency$' scripts/test-alliance-e2e.sh
scripts/mirror-local.sh clean
```

本文用到的探针脚本和用例，以及原始数据，没有随仓库发布。

把并发逐级加到 16 / 64 / 128 / 256，并据此调整几个并发缺省值的测量，见 [alliance-join-1000-20261105](../alliance-join-1000-20261105/README.md)。

## 限制

- 数据来自一台有后台负载的开发机，每个检出只有单样本，延迟只能作量级参考。“锁修复 1”一行负载尤其高，单并发也变慢了。
- 改为按实体有序后，`Leave` 的 p99 约 310～410 ms，比 p50 高得多。原因没有单独定位：本机负载高，每轮 256 次只是一份样本。一个可能的来源是并行窗口按静态通道分配，一个慢单元会拖住它所在的通道和本窗口的确认，这一点没有验证。
- `effect_order: entity` 下，不相干实体的带 effect 记录会并行投影，effect 进 outbox 的先后可能和 WAL 不同。依赖“不同实体的 effect 按 WAL 顺序”的进程要配置 `dataengine.projection.effect_order: wal`，代价是吞吐回到上面“修后 + `effect_order: wal`”一行的水平。
