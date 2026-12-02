# 性能基线与复跑

这一页是 Roost 性能报告的目录。每类负载只留最新的有效基线和必要的原始样本。想知道某条链路的延迟或吞吐，先在下表按问题找报告；想在自己机器上重测，看“复跑压测”一节。

最短的一次复跑是 game-demo 的 2 人功能冒烟。在仓库根目录执行，输出目录必须是一个还不存在的绝对路径，每次换一个新目录：

```bash
DEMO_ROBOT_OUT=/private/tmp/demo-robot-smoke-new bash scripts/perf/demo-robot.sh
```

脚本会在本机启动私有的 etcd、Mongo、Redis 和 NATS，缺工具时启动前就退出。需要准备的工具见[单档说明](../../scripts/testdata/demo-robot/README.md)。

## 按问题找报告

| 要了解什么 | 报告 | 测的是什么，结论 |
| --- | --- | --- |
| 普通怪默认决策与旧 AI 包装 | [巡逻决策对照](MONSTER-PATROL.md) | 同一实体、同一决策、同一 Nest 派发与回滚下，直接调用和经旧动作包装的开销对比。不含网络、数据库和整服容量。 |
| game-demo 共享 World 与 Saga 等待 | [本机百人同秒与分批](DEMO-WORLD-SAGA.md) | 分开统计状态等待失败、首投年龄、outbox 与处理耗时。不作容量承诺。 |
| DAO 递归持久化 | [更新准备、真实 Mongo 与 Nest 压测](DATAENGINE-PERSIST-PATHS.md) | 编码、积压追平和多实体请求分开出指标。 |
| DAO map/list 同步 | [集合同步微基准](DAO-COLLECTION-SYNC.md) | 稀疏和密集变化下的 PB 字节、CPU 与分配开销。不是网络容量。 |
| Robot 与真实账号 Gate 的持久热点 | [Robot / Gate 短测](ROBOT-GATE-20261101.md) | 20 请求/s 通过。100 请求/s 在修好夹具的批量投影后能排空，修复前的失败样本也保留在报告里。含 Sync 三类延迟和复跑命令。 |
| 客户端解码、Unity 与弱网 | [客户端验证](CLIENT-20261101.md) | native 与 Mono/IL2CPP 的可见集容量和 TCP 故障处理。不是 WAN 或设备容量。 |
| Gate TCP / Hybrid 的丢包、切换与大快照 | [Dual 弱网对照](GATE-DUAL-WEAKNET.md) | Wire v4 实时/恢复 lane 隔离、4MiB 快照与恢复后首帧、Dual 长尾分母及 TCP 拥塞采样；保留前序失败与休眠样本，不是生产网络验收。 |
| Nest 调度开销 | [dispatch](NEST-DISPATCH-BENCHMARK.md)、[完成顺序基准](benchmarks/nest-completion-order-all-20261029/README.md) | dispatch 报告对照 handler 耗时 10–500µs 的情况。 |
| 心跳、普通消息与 Entity 混合负载 | [心跳驱动](HB-DRIVEN-LOAD-20261021.md)、[批量投递](NEST-BATCH-HEARTBEAT-20261021.md)、[调度结构取舍](HB-STRUCTURES-20261021.md) | 调度结构取舍报告是现行心跳参数的依据。 |
| CellWorld 固定分区 | [CellWorld](CELLWORLD.md) | 写授权、故障恢复、生成工程与 Robot。核心 Witness 和客户端 ACK 分开统计。 |
| Gate + AOI 同步延迟 | [完整链路](GATE-AOI.md)、[Interest 单写应用](INTEREST-SINGLE-WRITER-20261022.md) | periodic、on_change、ApplySync、ApplyAsync 分开比较。 |
| DataEngine 投影能力 | [按实体并行投影](PROJECTOR-ENTITY-PARALLEL-20261027.md) | 普通记录、回执、effect 分开，本机 Mongo 与云 Mongo 分开。 |
| Saga 的 JetStream 实现 | [本机验收](SAGA-JETSTREAM-AUTHORITY-20261029.md)、[云 Mongo 复核](SAGA-CLOUD-C128-REPRO-20261029.md) | 本机原生正向 c128 约 1047–1053 笔/s。云 Mongo 下吞吐要和投影追平一起看，只报接纳 TPS 不够。 |
| Remote Entity | [80 TPS × 15 分钟](benchmarks/remote-80tps-20261029/README.md)、[故障矩阵](benchmarks/remote-matrix-20261029/README.md) | 故障矩阵验证正确性，不算吞吐。 |
| 物理房间与 Chunk | [长稳](benchmarks/physicsroom-soak-20261029/README.md)、[分配](benchmarks/physicsroom-alloc-20261029/README.md)、[3D 同步对照](benchmarks/chunk-physx-3d-20261025/README.md) | 没有在 Linux 上实跑过。 |
| 多刚体角色的复制带宽 | [Rig 字段增量对照](PHYSICS-RIG.md) | 20 个 8 刚体角色、20 个观察者，持续平移时字段增量比变化刚体发完整状态省 53.0%。纯协议载荷，不含网络封装和 CPU。 |

Generated TCP 持久写入有一套可重复的夹具，见[运行说明](../../scripts/testdata/generated-tcp/README.md)。它用 CLI 生成工程，经 Robot、嵌入 TCP 写入真实 WAL 和 Mongo。支持三种持久策略、self_sync、同实体与开环。它的 10 秒功能冒烟数字只用来确认链路能跑通，不作容量基线。

## 复跑压测

| 负载 | 入口 | 怎么用 |
| --- | --- | --- |
| game-demo Robot | [`scripts/perf/demo-robot.sh`](../../scripts/perf/demo-robot.sh)，[单档说明](../../scripts/testdata/demo-robot/README.md) | 默认 2 人功能冒烟。正式档位见下表。统计的是整个场景，不是消息 TPS。 |
| Nest 混合负载 | [`scripts/perf/nest-game.sh`](../../scripts/perf/nest-game.sh) | 参数按对应报告选。消息频率、实体变化率、worker 数或持久策略不同，就是不同的档，不要混在一起。 |
| Saga | [`scripts/perf/saga-js-scan.sh`](../../scripts/perf/saga-js-scan.sh) | 分开 strict 和 pipelined、准入、并发和参与方投影。统计终态、积压和追平时间。 |
| Sync + AOI | [`scripts/perf/sync-aoi.sh`](../../scripts/perf/sync-aoi.sh) | 默认 `ROOST_PERF_CPU=0`，由 Go 自动选并发度。设成正整数可以固定核数，和历史数据对照。报告里记录实际的 `server_gomaxprocs`。 |
| Remote、物理与微基准 | 各报告里记录的命令 | 用报告记录的命令和环境，代码版本要对得上。复现不出来就重新建基线，不沿用旧结论。 |

game-demo Robot 的正式档位是人数和进场方式的组合，一次跑一档：

| `DEMO_ROBOT_COUNT` | `DEMO_ROBOT_MODE` | 进场方式 |
| --- | --- | --- |
| `2`（默认） | `burst`（默认） | 功能冒烟 |
| `100` 或 `200` | `burst` | 全部同批进场 |
| `100` 或 `200` | `ramp20` | 每秒 20 人 |
| `100` 或 `200` | `ramp10` | 每秒 10 人 |

每档都用新的私有依赖和新生成的工程。

真实资源要用隔离的库、命名空间和环境锁。不要对生产资源或别的任务在用的共享资源注入故障。

## 读数和报数

- 业务消息、Entity 修改、Heartbeat、Remote 事务和 Saga 各自统计。Saga TPS 不能代替普通游戏服务器的吞吐。
- Sync 按 P99 ≤ 50ms 评估，同时记录最大值和超过 50ms 的样本数。
- on_change 在 handler 提交后统一处理变化，setter 只标脏。20Hz 的周期兜底不是 on_change 的硬上限。
- 延迟要写清起点和终点。起点是请求提交、handler 改值、持久提交或计划时间之一。终点是 socket 写出、客户端收到或完成解码之一。
- 压测发生器迟到、客户端排队和解码时间，不能算进服务器执行时间。
- 要把差异归因到某个改动，就在同一台机器、同一组参数下前后交替测。
- 报告要保留失败、尾延迟、宿主噪声，以及没跑、中断、只编译的状态。不同主机和旧实现的数字只作背景。
- 当前基线的精简样本放在 `benchmarks/` 下。完整日志、profile 和二进制不随仓库发布。

## 历史报告

被新基线替代的版本压测、旧的 Mongo/Redis Saga 路线、原型试验和已结束的诊断，都不在这个目录里了。

产生同口径的新基线时，更新本页，被替代的正文和样本留在 Git 历史里。只有仍在解释现行取舍或未解决问题的对照才继续留在目录中。

## 限制

- 表里的基线都是历史测量，不能当成当前版本的容量保证。重测请按“复跑压测”一节在你的环境里跑。
- “最新基线”指同一负载、同一实现路线上最近的一次测量。各报告测的代码版本不同，整个框架并没有在同一版本上统一重测过。
- 全新克隆只有 `benchmarks/` 下的精简样本，没有完整日志和 profile。需要深入分析时自己复跑。
