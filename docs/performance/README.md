# 性能基线与复跑指南

本页汇总 Roost 各核心链路的最终性能基线、分项报告索引与复跑命令。所有基线数据均采集自单机或隔离测试环境，用于横向对比与趋势判断，不作为生产环境的硬件容量保证；上线前请按“复跑压测”一节在目标机器上实测。

## 核心能力参考基线

以下为各关键链路在单机/参考环境下的最终有效基线（详细条件见对应分项报告）：

| 链路 | 负载与关键配置 | 参考基线 |
| --- | --- | --- |
| Nest 批量心跳 | 5 万实体 × 100ms 心跳全移动（批 64 / 组 4 / 时间片 100µs） | 进程 CPU 1.52 核（相对单目标 Dispatch 3.00 核省约一半）；普通业务 p99 0.104ms |
| DataEngine 并行落库 | 按实体分片投影（`ProjectionWorkers=8`） | 本机普通记录 24,717 条/s（3.6×）；云 Mongo（RTT 64ms）1,653 条/s（3.8×） |
| Saga JetStream 协调器 | `durability=pipelined` + 异步完成，并发 c128 | 本机原生正向 1,047～1,053 笔/s；c1 P50 23.6ms；short 池占用 4% |
| Robot / Gate 混合负载 | 1,000 玩家 + 10,000 Entity | Sync 提交到客户端 P99 ≤ 10ms |
| Remote Entity | 跨节点远端实体调用 | 80 TPS × 15 分钟持续稳定运行 |
| Rig 多刚体复制 | 20 角色 × 8 刚体 × 20 观察者，20Hz 持续平移 | 字段增量相比完整状态节省 53.0% 协议载荷带宽 |

## 分项报告索引

当前 `docs/performance/` 目录共包含 11 篇分项报告：

| 主题 | 报告 | 核心结论与适用范围 |
| --- | --- | --- |
| Nest 调度与热路径 | [Nest 调度与热路径对照](nest-dispatch.md) | 共享依赖调度 vs 按 ID 分片（4 worker、10～500µs handler），以及热路径与完成泵微基准；单机调度基准，不含业务持久化与网络。 |
| Gate + Nest + Block AOI | [Gate、Nest 与 Block AOI](gate-aoi.md) | 1,000 玩家 + 10,000 Entity 15–30 分钟长稳；常规 1Hz/1%（short 4）与重档 10Hz/5%（short 8）Sync 提交→客户端 P99 18.7～22.7ms。 |
| Gate TCP / Dual 弱网 | [Gate TCP 与 Dual 弱网对照](gate-dual-weaknet.md) | Wire v4 实时/恢复 lane 隔离（Linux 内核直连 netem）：4MiB 后台下载最大收帧间隔 122～134ms（TCP 227～447ms），普通丢包与断网接管完整数据。 |
| Relay 路由与 SH1 短头 | [Relay 百人房性能对照](relay-routing-short-header.md) | 百人普通房 64 B 定向中继较经房主转发在 30/80 ms RTT 下端到端 P95 减半、字节减半；启用 SH1 短头再省 15% 应用层字节（附 DL1 内层短编码实验对照）。 |
| CellWorld 固定分区 | [CellWorld 容量测量](cellworld.md) | 4 Cell、1,000 玩家 + 9,000 NPC（v13 按来源分订阅）：本机 Witness P50 2.6～4.0ms、P99 48～86ms，单机开发机未达千人 50ms 稳态验收。 |
| DAO 集合增量同步 | [DAO 递归增量同步微基准](dao-collection-sync.md) | 1,000 项集合各改 1 项时，路径追踪编码 PB 从 9,760B 降至 30B、耗时从 106.7µs 降至 0.55µs；密集全改与整字段基本持平。 |
| DataEngine 持久化路径 | [DataEngine 递归持久化与落库路径](dataengine-persist-paths.md) | 路径补丁使本机 Mongo 积压追平提速 4.7～31.2×，数字短键缩减完整 BSON 载荷 35.6%；普通小标量 Nest 端到端受持久等待主导。 |
| game-demo World 与 Saga | [game-demo：World 写入与 Saga 首次投递等待](demo-world-saga.md) | 100 人同秒/分批全通过（P95 29.41s / 24.45s），拆解首投等待分布与共享 World 5 个 `pipelined + async` handler 写语义。 |
| 普通怪巡逻决策 | [普通怪单次巡逻决定](monster-patrol.md) | 组件直接调用 `Decide` 比旧动作包装每次少 40 次分配（94 vs 134 allocs/op），单次耗时中位数 12.18µs vs 14.55µs。 |
| FPS 单区权威服与 60/30 Hz | [无刚体 Trace、按席 AOI 与真实 TCP 对照](fps-authority-60-30.md) | 80 席分散/同楼：分档增量 5.31/30.28 kB/s/席；另测单席 64 KiB/s 限带下的实际样本及时性。 |
| 多刚体角色复制带宽 | [多刚体角色的复制带宽](physics-rig.md) | 20 Rig × 8 刚体 × 20 观察者，RP4/RC2 字段增量将每客户端载荷从 24.47 KB/s 降至 11.50 KB/s（−53.0%）。 |
| WorldTBS 回合战斗 | [WorldTBS 性能](world-tbs.md) | 128 部队攻城与远区并发：`DirectSiegeCommit` 提升吞吐约 26%、远区 p95 降 32～37µs，附 GC 相位与分配预算说明。 |

## 复跑压测

### 最短冒烟（game-demo 2 人）

在仓库根目录执行，输出目录必须是尚不存在的绝对路径（脚本会启动私有 etcd、Mongo、Redis 与 NATS）：

```bash
DEMO_ROBOT_OUT=/tmp/demo-robot-smoke-new bash scripts/perf/demo-robot.sh
```

依赖工具准备见[单档说明](../../scripts/testdata/demo-robot/README.md)。

### 压测脚本总表

所有脚本路径均基于仓库根目录：

| 负载 | 脚本入口 | 复跑示例与说明 |
| --- | --- | --- |
| game-demo Robot | [`scripts/perf/demo-robot.sh`](../../scripts/perf/demo-robot.sh) | `DEMO_ROBOT_COUNT=100 DEMO_ROBOT_MODE=ramp20 DEMO_ROBOT_OUT=/tmp/demo-r20 bash scripts/perf/demo-robot.sh`；档位见下表。 |
| Nest 热点与基础微基准 | [`scripts/perf/nest.sh`](../../scripts/perf/nest.sh) | `ROOST_PERF_LABEL=nest-hot ROOST_PERF_BENCH='^BenchmarkNestHotPath' bash scripts/perf/nest.sh`；无外部依赖。 |
| Nest 共享调度 vs ID 分片 | [`scripts/perf/nest-dispatch.sh`](../../scripts/perf/nest-dispatch.sh) | `ROOST_PERF_LABEL=dispatch-base ROOST_PERF_CPU=4 bash scripts/perf/nest-dispatch.sh`；无外部依赖。 |
| Nest / Gate / AOI 混合长稳 | [`scripts/perf/nest-game.sh`](../../scripts/perf/nest-game.sh) | 需私有 NATS（`ROOST_NEST_GAME_GATE=1`）或嵌入 TCP（`ROOST_NEST_GAME_EMBEDDED=1`）；参数见 [gate-aoi.md](gate-aoi.md)。 |
| Saga JetStream 扫描 | [`scripts/perf/saga-js-scan.sh`](../../scripts/perf/saga-js-scan.sh) | `ROOST_PERF_LABEL=saga-smoke bash scripts/perf/saga-js-scan.sh smoke`（冒烟）或去掉 `smoke` 跑全矩阵。 |
| DataEngine 并行投影 | [`scripts/perf/projector-parallel.sh`](../../scripts/perf/projector-parallel.sh) | 需隔离 Mongo 副本集；`ROOST_PROJPAR_TARGET=local ROOST_PROJPAR_WORKERS=1,2,4,8 bash scripts/perf/projector-parallel.sh`。 |
| DataEngine 持久链路 | [`scripts/perf/dataengine.sh`](../../scripts/perf/dataengine.sh) | 单策略持久压测；长短键端到端对照使用 [`scripts/perf/compare-dataengine-keys.py`](../../scripts/perf/compare-dataengine-keys.py)。 |
| Generated TCP 持久写入 | [`scripts/perf/generated-tcp.sh`](../../scripts/perf/generated-tcp.sh) | 经嵌入 TCP 写入真实 WAL 与 Mongo，说明见[运行指南](../../scripts/testdata/generated-tcp/README.md)。 |
| Sync + AOI | [`scripts/perf/sync-aoi.sh`](../../scripts/perf/sync-aoi.sh) | 默认 `ROOST_PERF_CPU=0`（Go 自动选核）；另有 `sync.sh`（微基准）、`sync-business.sh`、`sync-recovery.sh`。 |
| Remote Entity | [`scripts/perf/remote.sh`](../../scripts/perf/remote.sh) | 默认 15 分钟正式生成链路；阶梯容量与慢池参数扫描见 `remote-capacity.sh`、`remote-workers.sh`。 |
| Gate Dual 弱网 | [`scripts/client/weaknet/compare.py`](../../scripts/client/weaknet/compare.py) | 基于 Linux netns + netem 的 TCP/Hybrid 矩阵，环境准备见[弱网说明](../../scripts/client/weaknet/README.md)。 |
| WorldTBS 回合战斗 | [`scripts/perf/worldtbs/local.sh`](../../scripts/perf/worldtbs/local.sh) | `sh scripts/perf/worldtbs/local.sh /tmp/wtbs-local 12`；自定义扫描见[工具说明](../../scripts/perf/worldtbs/README.md)。 |

### game-demo Robot 正式档位

每次运行单独起一套私有依赖与生成工程，一次跑一档：

| `DEMO_ROBOT_COUNT` | `DEMO_ROBOT_MODE` | 进场方式 |
| --- | --- | --- |
| `2`（默认） | `burst`（默认） | 功能冒烟 |
| `100` 或 `200` | `burst` | 全部同批进场 |
| `100` 或 `200` | `ramp20` | 每秒 20 人 |
| `100` 或 `200` | `ramp10` | 每秒 10 人 |

## 读数与复测原则

- **分口径统计**：业务消息、Entity 修改、Heartbeat、Remote 事务与 Saga 各自独立计量，不用 Saga TPS 代替普通业务吞吐。
- **起止点明确**：延迟必须注明起点（计划时刻、请求提交、handler 改值或持久提交）与终点（socket 写出、客户端收到或解码完成）。压测发生器迟到、客户端排队与解码时间不计入服务端执行时间。
- **Sync 评估口径**：按已有订阅的 delta 延迟评估，目标 P99 ≤ 50ms，同时记录最大值与超 50ms 样本数。`on_change` 在 handler 提交后统一推变，20Hz 周期兜底不是其上限。
- **前后交替对比**：评估某项改动收益时，在同一机器、同一参数下交替执行新旧二进制，压测期间不并行编译、跑 race 或采集 profile。
- **隔离测试资源**：所有真实 Mongo、Redis、NATS 与 etcd 压测必须使用独立库和命名空间，避免污染共享或生产环境。
