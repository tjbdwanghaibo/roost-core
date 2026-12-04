# CellWorld 分区容量测量

本报告记录 CellWorld 在 4 个 Cell、1,000 玩家 + 9,000 NPC（共 10,000 Actor）拓扑下的核心多进程性能、分段延迟拆解和 Robot 端到端现状。

## 核心结论

- **当前实现**（线上格式 v13：按观察者刷新区块合批对齐相位、按缺口请求基线、Base 按来源 Cell 分订阅并行解码）：在 macOS 10 核开发机 5% 运动下，Witness 延迟 P50 为 **2.6～4.0ms**、P99 为 **48～86ms**（受宿主机负载波动影响），复制缺口为 0；全量条目约 111k～112k 条/s，Cell 总出站约 22.4～23.5 MB/s。
- **尚未达标项**：在这台 10 核开发机上，千人 10,000 Actor 尚未稳定通过 Witness P99 ≤ 50ms 验收，千人 Robot 联合稳态压测也尚未在隔离多核主机上完成验证。
- **主要开销来源**：在“整份视野自包含”的契约下，周期全量刷新条目仍占约 78%～82%；同一来源 Cell 发给同一 Base 的消息仍在单回调串行，单个热点格的展开上限未变。

## 测量拓扑与口径

测试环境为单台 macOS arm64 开发机（10 核 4P+6E，Go 1.27.3，`GOMAXPROCS` 不限）。

### 两种测量模式

| 模式 | 入口 | 覆盖范围 |
| --- | --- | --- |
| 核心多进程测量 | `TestCellWorldMeasure` | 4 Cell、1,000 玩家 + 每格 2,250 NPC（共 10,000 Actor），20Hz 推进，Witness 上限 64，Base 再按 AOI 过滤；私有 Redis 与 NATS，持久提交与客户端传输为测试替身，客户端走真实 EntitySync 编解码。 |
| Robot 联合测量 | `scripts/test-seamless-demo.sh` | 正式生成工程、账号服务、玩家 TCP、PB 移动、Nest、EntitySync、文件 WAL 与私有 Mongo 副本集；客户端通过 `SceneView` 申请进入半径 150 / 离开半径 180，每玩家上限 10 req/s（同步等待响应）。 |

### 延迟口径

- **核心测量 Witness 延迟**：从 Cell `publish`（编码前打 `SentAt`）到 Base handler 开始（含 NATS 传输、Base 解码与 Nest 排队），不含 Cell 区域拍与出站排队。
- **Robot `input_ack_p99_ms`**：请求 ACK 延迟。
- 两者都不是完整的“提交时间戳 → 客户端状态应用”端到端交付延迟；验证 50ms 客户端状态同步需单独端到端采样。核心测量使用 200,000 容量有界水库统计 P50/P99，最大值覆盖全窗口。

## 当前实现测量结果

### 核心多进程（4 Cell、1,000 玩家 + 9,000 NPC）

**5% 运动、20s、3 轮（Base 按来源 Cell 分订阅，v13）：**

| 轮次 | 启动时 load average | Witness P50 / P99（ms） | Base CPU（单核 %） | 复制缺口 |
| --- | ---: | --- | ---: | ---: |
| 轮 1 | 16.0 | 4.0 / 86 | 134% | 0 |
| 轮 2 | 21.0 | 4.0 / 69 | 133% | 0 |
| 轮 3 | 19.6 | 2.6 / 48 | 124% | 0 |

**流量与全量占比（30s、合批刷新相位 + 按缺口修复，两轮实测）：**

| 运动比例 | 全量条目 / s（4 Cell） | 全量占比 | Cell 出站（MB/s） | CPU µs / Actor / 拍（Cell + Base） |
| --- | --- | --- | --- | --- |
| 1% | 110.7k / 111.0k | 81% / 82% | 22.4 / 22.4 | 23.5 / 22.7 |
| 5% | 112.6k / 112.2k | 78% / 79% | 23.5 / 22.8 | 26.8 / 22.0 |

1% 和 5% 两档的出站字节接近，原因是 250ms 周期自包含全量刷新主导了总条目数。

### 内部微基准

- **Base 多来源并行解码（`BenchmarkBaseReceiveSources`）**：预编码全量 witness，单来源 135.8 µs/轮（119k witness/s），4 来源并行降至 **235.1 µs/轮（272k witness/s）**（仅随来源数增长 1.7×，而非串行时的 3.9×）。
- **Witness 批次解码**：16 观察者共享 64 实体且成员集合不变，复用不可变成员列表后为 **46.95 µs/op**、**138.7 KiB/op**、**53 allocs/op**。

### 分段耗时与开销拆解

典型 30s、5% 运动轮次下，各段参考耗时（p50 / p99）：

| 阶段 | p50 / p99 | 说明 |
| --- | --- | --- |
| Cell 区域拍（口径外） | 4.8～6.3 / 10.3～10.8 ms | 含 `BlockIndex.AppendRadius` 索引与复用缓冲 |
| Cell 出站排队（口径外） | 1.9 / 16.3 ms | `enqueue → take` |
| Cell 编码 + Publish | 0.17 / 2.4 ms；≈0 | `encodeReplica + msgpack`；nats-server CPU 约 20～30% |
| Cell 发布 → Base 回调入口 | 1.2 / 27.0 ms | 含 NATS 与客户端待处理队列 |
| Base 回调内解码 | 0.13 / 2.6 ms | `decodeMsg + decodeReplica` |
| Base 回调 → `handleBase` 开始 | 0.28 / 3.9 ms | Nest 排队 |

剩余主要成本集中在两处：

1. **周期自包含全量帧**：契约要求整份视野自包含（每条带全量成员表的消息携带全部成员状态，单批最多 16 观察者），当前 78%～82% 全量占比已接近契约下限；进一步压低需增大 `WitnessBatch` 或放宽自包含语义。
2. **Base 逐观察者展开**：千人 20Hz 下每秒仍需展开约 128 万个视野对象（约 55～66 µs/份 Witness）。

### Robot 端到端现状

- **20 人 × 10s 冒烟**：1,999 次请求零错误，实际 194.84 请求/s，ACK P99 **10.48ms**，同步 273 帧 / 38,668 字节，平均可见 24.78 个对象。
- **千人联合压测**：开发默认 `max_connections_per_ip` 为 128，同机发起千人 Robot 必须在私有容量配置中调大上限。本机 10 核环境下 5 个 Go 进程总需约 5.5～6.5 核且与桌面负载争抢，千人合批 + 分订阅版本尚无隔离主机下的通过数据。

CellWorld 契约、线上格式 v13 与故障矩阵见 [CellWorld README](../../gameplay/cellworld/README.md)。

## 复跑命令

除最后一条 `go run ./cmd/loadtest` 需在生成的工程目录执行外，其余命令均在仓库根目录运行：

```sh
# 1. 4 Cell 核心多进程测量（改 ACTIVE=1 或 PLAYERS=cell 测低变化/热点）
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
  ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
  GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v

# 2. demo 尺度与游戏尺度（12800 格、view_radius 6800、ghost_band 7000、主视野 128）交替对照
for scale in demo game demo game; do
  ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_SCALE=$scale \
    ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
    ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
    GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
done

# 3. 真实生成工程 Robot 冒烟（需先导出隔离的 Mongo / Redis / NATS 地址）
ROOST_SEAMLESS_OUT=/tmp/cellworld-smoke ROOST_SEAMLESS_ROBOTS=20 \
  ROOST_SEAMLESS_ROBOT_SECONDS=10 bash scripts/test-seamless-demo.sh

# 4. 2 Cell 容量配置（9,000 NPC + 1,000 玩家，30s 预热后 60s 测量）
ROOST_SEAMLESS_OUT=/tmp/cellworld-capacity ROOST_SEAMLESS_ROBOT_ONLY=1 \
  ROOST_SEAMLESS_CAPACITY=1 ROOST_SEAMLESS_ROBOTS=1000 \
  ROOST_SEAMLESS_ROBOT_SECONDS=60 ROOST_SEAMLESS_ROBOT_ACTIVE=5 \
  bash scripts/test-seamless-demo.sh

# 5. 对已部署分区工程跨机运行 Robot（在生成工程根目录执行）
GOWORK=off go run ./cmd/loadtest -scenario cellworld -count 1000 \
  -endpoint host:7000 -account-nats nats://host:4222 -nats-prefix project \
  -cellworld-duration 15m -cellworld-active 5 -ramp-step 20 -ramp-interval 100ms \
  -max-p95 1020 -report cellworld.json
```

依赖环境变量说明：

- `scripts/test-seamless-demo.sh` 需预先导出 `ROOST_DATAENGINE_IT_MONGO_URI`（Mongo 副本集）、`ROOST_DATAENGINE_IT_NATS_URL` 和 `ROOST_DATAENGINE_IT_REDIS_ADDR`，且 `ROOST_SEAMLESS_OUT` 必须为尚不存在的绝对路径。
- `ROOST_SEAMLESS_CAPACITY=1` 须配合 `ROOST_SEAMLESS_ROBOT_ONLY=1` 使用。
- Witness / Ghost 半径配置必须覆盖 Base 允许的最大离开半径（300），否则启动校验拒绝。

## 限制

- 所有数据来自带后台负载的 10 核 macOS 开发机，P99 随宿主机负载大幅波动，不能推导 Linux 独占服务器或跨机部署容量。
- 单个热点格发往同一 Base 的消息仍在单回调串行，分订阅只提高多来源并行度，不提高单热点格上限。
- Linux/amd64 跨机运行、Redis HA 与长时间千人稳态需在目标硬件上复测验证。
