# Gate、Nest 与 Block AOI 性能基线

本报告记录完整游戏同步链路（`模拟客户端 → TCP → Gate → NATS → Game Nest → Block AOI / EntitySync → 客户端解码`）在 1,000 玩家、10,000 实体规模下的 15–30 分钟长稳测量结果与复跑方法。

## 核心结论

测试环境：Apple M5 / macOS arm64，Go 1.27，私有本机 NATS（loopback TCP），Gate、Game 与模拟客户端同进程运行；每玩家 10 条/秒业务消息，全部 10,000 实体挂 heartbeat，Block AOI（每玩家可见约 26～50 个对象，含自身），`on_change` Sync 策略。

| 档位 | 时长与并行度配置 | 业务 / HB 拒绝 | 业务计划→完成 P99 | Sync 提交→客户端 P99 | Gate 往返 P99 | 堆峰值 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 常规档（1Hz 心跳 / 1% 变化） | 15 分钟，`short=4`，`GOMAXPROCS=4` | 0 / 0 | 17.50 ms | 20.06 ms | 13.78 ms | 195.66 MB |
| 重档（10Hz 心跳 / 5% 变化） | 15 分钟，`short=8`，`io=8`，`GOMAXPROCS=0`（实为 10） | 0 / 0 | 18.63 ms | 18.66～22.73 ms | 13.37 ms | 216.38 MB |
| 重档长稳（10Hz 心跳 / 5% 变化） | 30 分钟，`short=4` | 0 / 0 | 18.64 ms | 通过（>50ms 占 0.236%） | — | — |

所有通过档位均满足零拒绝、零负延迟、最终 DAO 数值与 AOI 可见集全量一致，以及 Sync 提交→客户端 P99 ≤ 50ms 门槛。

## 测量详情

### 常规档（1Hz / 1%，15 分钟，4 并行度）

配置：`GOMAXPROCS=4`，`short` worker = 4，共享等待容量 65,536，900 秒输入窗口（总耗时 902.88s）。

| 指标 | 实测值 |
| --- | --- |
| 业务完成 | 9,000,000（9,999.98 / s），拒绝 0 |
| Heartbeat 完成 | 9,000,000（9,999.98 / s），拒绝 0 |
| Entity 修改 | 180,000（200 / s） |
| 业务计划 → 完成 P99 | 17.50 ms（修改实体 17.17 ms） |
| HB 计划 → 完成 P99 | 12.18 ms（修改实体 12.19 ms） |
| Sync 提交 → 客户端 P99 / max / >50ms | 20.06 ms / 148.64 ms / 4,096 条（共 4,237,853 条已有订阅 delta） |
| Sync 计划输入 → 客户端 P99 / max / >50ms | 35.59 ms / 219.78 ms / 24,985 条 |
| Gate 往返 P99 / max / >50ms | 13.78 ms / 167.12 ms / 23,046 条 |
| Nest `short` 队列等待峰值 / goroutine | 845 / 5,454～5,458 |
| 15 分钟进程累计分配 / GC 次数 | 736.50 GB / 8,725 次 |

### 重档（10Hz / 5%，15 分钟，`short=8 / io=8`）

配置：`GOMAXPROCS=0`（本机实际 10），`short` worker = 8、`io` worker = 8，快等待 65,536、慢等待 64，900 秒输入窗口（总耗时 902.90s）。

| 指标 | 实测值 |
| --- | --- |
| 业务完成 | 9,000,000（9,999.96 / s），拒绝 0 |
| Heartbeat 完成 | 90,000,000（99,999.57 / s），拒绝 0 |
| Entity 修改 | 4,950,000（5,499.98 / s） |
| 业务计划 → 完成 P99 / max | 18.63 ms / 205.48 ms |
| HB 计划 → 完成 P99 / max | 12.92 ms / 109.67 ms |
| Sync 提交 → 客户端 P99 / max / >50ms | 22.73 ms / 157.54 ms / 43,407 条（占 40,233,643 条 delta 的 0.108%；独立复验为 18.66 ms） |
| Sync 计划输入 → 客户端 P99 / max / >50ms | 33.53 ms / 248.19 ms / 163,253 条 |
| Gate 往返 P99 / max / >50ms | 13.37 ms / 164.53 ms / 16,183 条 |
| Nest `short` 等待峰值 / 最大 worker 等待 | 6,332 / 60.28 ms |
| 堆峰值 / goroutine / 累计分配 | 216.38 MB / 5,434～5,444 / 1.515 TB |

> 同机 4 并行度（`short=4`）在 10Hz/5% 重档下已无冗余余量，早先 15 分钟压测曾触发过准入饱和，升级至当前运行时后的 30 分钟单轮复测（1,800s）零拒绝通过（业务 P99 18.64ms）；生产若承受 10Hz/5% 级别高频心跳，建议至少配置 8 个 `short` worker 并预留 CPU 余量。

## 延迟口径

- **Sync 交付延迟**：仅统计**已有订阅的 delta**。对象新进入 AOI 时下发的全量可能携带更早的状态，不计入本次变化延迟，但参与最终可见集合与数值一致性校验。
- **单调时钟偏移**：同进程夹具统一使用相对进程单调时钟原点的偏移（经真实 TCP 与 NATS 传递并在对端还原），任何负延迟直接判验收失败。跨进程或跨机压测需改用客户端往返或独立校时。
- **分位数采样口径**：业务、HB 与 Gate 往返的分位数每 16 次完成采样 1 次，而 `>50ms` 计数和 `max` 覆盖全部完成事件，不可用 `Over50MS / Samples` 直接计算占比。
- **累计分配**：为客户端 + Gate + Game 整个测试进程的总分配字节，而非常驻堆内存。

## 复跑命令

先启动本机私有 loopback NATS，再在仓库根目录执行：

```bash
# 常规档：1Hz 心跳 / 1% 变化，15 分钟
ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:<端口> \
ROOST_PERF_LABEL=gate-aoi-regular \
ROOST_PERF_COUNT=1 ROOST_PERF_CPU=4 \
ROOST_NEST_GAME_SHORT_WORKERS=4 ROOST_NEST_GAME_SHORT_QUEUE=65536 \
ROOST_NEST_GAME_PLAYERS=1000 ROOST_NEST_GAME_ENTITIES=10000 ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 \
ROOST_NEST_GAME_GATE=1 ROOST_NEST_GAME_SYNC=1 \
ROOST_NEST_GAME_DURATION=15m ROOST_NEST_GAME_HZ=1 ROOST_NEST_GAME_DIRTY=1 \
ROOST_NEST_GAME_RACE=0 ROOST_NEST_GAME_PROFILE=0 \
bash scripts/perf/nest-game.sh
```

重档（10Hz / 5%）将 `ROOST_NEST_GAME_HZ=10`、`ROOST_NEST_GAME_DIRTY=5`，并按需设置 `ROOST_PERF_CPU=0`、`ROOST_NEST_GAME_SHORT_WORKERS=8`、`ROOST_NEST_GAME_IO_WORKERS=8`。每轮需使用全新 `ROOST_PERF_LABEL`（目录已存在时脚本拒绝运行），输出包含 `env.txt`、样本 JSON 与日志。

常用环境变量：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `ROOST_DATAENGINE_IT_NATS_URL` | 必填（`GATE=1` 时） | 私有 loopback NATS 地址 |
| `ROOST_PERF_CPU` | `4` | 测试进程 `GOMAXPROCS`（`0` 表示由 Go 自动决定） |
| `ROOST_NEST_GAME_SHORT_WORKERS` / `IO_WORKERS` | `4` / `32` | Nest `short` / `io` 池 worker 数 |
| `ROOST_NEST_GAME_SHORT_QUEUE` | `65536` | `short` 池共享等待容量 |
| `ROOST_NEST_GAME_PLAYERS` / `ENTITIES` | `1000` / `10000` | 模拟玩家与实体数量 |
| `ROOST_NEST_GAME_MESSAGES_PER_PLAYER` | `10` | 每玩家每秒业务消息数 |
| `ROOST_NEST_GAME_GATE` / `SYNC` | `0` / `0` | 启用 TCP → Gate → NATS 链路 / 叠加场景 Sync |
| `ROOST_NEST_GAME_DURATION` | `1m` | 压测时长（整秒，最长 `1h`） |
| `ROOST_NEST_GAME_HZ` / `DIRTY` | `1` / `1` | 实体心跳频率（Hz）与每轮变化百分比 |
| `ROOST_NEST_GAME_RACE` / `PROFILE` | `0` / `0` | 正式延迟测量须保持 `0`；诊断 profile 需单独采样 |

## 限制

- Gate、Game 与模拟客户端共享同一个 Go 进程（仅 NATS 为独立进程），且测于单台 Apple M5 开发机，不能代表独立服务器 CPU 占用、Linux 实机或跨机部署上限。
- 场景未包含 Remote 慢准备（`io` 池零负载）、Account RPC + Mongo 持久化、Saga 叠加或额外 `observedBlocks` 高扇出；上述组合需在目标拓扑单独验收。
- 共享 NATS 连接的出站与 publish 路径在高吞吐下存在一定锁竞争，跨进程压测时需同步关注 NATS 连接并发策略。
