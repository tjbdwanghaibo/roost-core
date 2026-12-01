# CellWorld Base 按来源 Cell 分订阅

这个目录放 Base 按来源 Cell 分订阅前后的对照数据。改动之后，Base 对每个 Cell 各订一个收件主题，不同来源的消息并行解码。

结论：4 个来源格时，Base 收完一轮 witness 的时间从 496.2µs 降到 235.1µs（−52.62%，p=0.002），单个来源格没有变化。千人 Robot 场景下，改动后失败人数、吞吐和移动 p99 都有改善，但千人仍然不达标，瓶颈在 Base 的登录和进入路径。数据是在一台同时跑着别的任务的开发机上测的，只适合做前后对照。

汇总表格和对结果的解释在 [CellWorld 容量与验收](../../CELLWORLD.md) 的“Base 按来源 Cell 分订阅”一节。

## 测量环境与版本

| 项 | 值 |
| --- | --- |
| 机器 | macOS arm64，Apple M5（4P + 6E，10 核），32GiB |
| Go | 1.27 |
| 宿主机负载（核心测量） | 另有别的任务压 CPU，每轮开始时 load average 12～23（见 `core-runs.log` 每轮第一行）；swap 已用约 4.9GiB / 6GiB |
| 宿主机负载（Robot 对照） | load 约 3.5～4.1 |
| 核心测量与基准 | 2026-11-14。基线 `1f618e1f`（main），改动在分支 `tmp/v148-cellworld-c`，之后已合入 main |
| Robot 对照 | 2026-11-15。先跑含本改动的 feat/v148，再在同一台机器上跑 main `603dd139`（v1.47.0 加上把生成物最低 core 抬到 v1.47.0 的提交，不含本改动） |

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| `red-green.txt` | 新用例在基线上的失败输出、改动后通过的输出，以及 6 个变异各自变红的输出 |
| `base-receive-before.txt` | `BenchmarkBaseReceiveSources` 在基线上的输出 |
| `base-receive-after.txt` | `BenchmarkBaseReceiveSources` 在改动后的输出 |
| `base-receive-benchstat.txt` | 上面两份的 benchstat 对比 |
| `core-runs.log` | `TestCellWorldMeasure` 基线与改动后各 3 轮的测量输出行 |

完整日志和测试二进制没有随仓库发布。

## 测了什么

`BenchmarkBaseReceiveSources` 只测 Base 的收件路径。它用预编码的全量 witness，每个来源格发一批 16 名观察者 × 64 个对象，分 1 个和 4 个来源格两档。基线与改动后两个测试二进制在同一台机器上交替跑 6 轮，每轮 2s。

`TestCellWorldMeasure` 是多进程的核心测量：1000 玩家，每格 2250 NPC，4 Cell，5% 运动，20s 窗口。基线与改动后同机交替各跑 3 轮，`core-runs.log` 只保留测量输出行。这个测量自带 witness P99 ≤ 50ms 的断言。

Robot 对照用的是 `scripts/test-seamless-demo.sh` 的 ROBOT_ONLY + CAPACITY 模式（其他基准里叫 `s11-cellworld-robot` 段）：1000 人，60 秒，active 5%，预热 30 秒，所有玩家从同一个出生点进入。

## 怎么复跑

Base 收件基准：

```sh
GOWORK=off go test ./gameplay/cellworld -run '^$' -bench '^BenchmarkBaseReceiveSources$' -benchtime 2s -count 6
```

基线 `1f618e1f` 本身没有这个基准和它用的测试替身。要做前后对照，先把它们补进基线检出，两边各用 `go test -c` 编一个测试二进制，同机交替跑，再用 benchstat 比较。

核心测量（`ROOST_CELLWORLD_PERF_ACTIVE` 不设时是 100%，这里要显式设成 5）：

```sh
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
  ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=20 \
  GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
```

Robot 千人对照。脚本要求先导出私有 Mongo / Redis / NATS 地址（`ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`、`ROOST_DATAENGINE_IT_REDIS_ADDR`）：

```sh
ROOST_SEAMLESS_OUT=/absolute/capacity ROOST_SEAMLESS_ROBOT_ONLY=1 \
  ROOST_SEAMLESS_CAPACITY=1 ROOST_SEAMLESS_ROBOTS=1000 \
  ROOST_SEAMLESS_ROBOT_SECONDS=60 ROOST_SEAMLESS_ROBOT_ACTIVE=5 \
  bash scripts/test-seamless-demo.sh
```

这组 Robot 数据测量时，千人都从同一个出生点进入，相当于 `ROOST_SEAMLESS_SPAWN_SPREAD=0`（脚本的缺省值）。其他基准里的 `s11-cellworld-robot` 段后来改成缺省分散到 1400，条件不同，数字不能直接和这里比。前后对照时，两边要取同一个值。

## Robot 千人对照结果

两次都按阈值判为失败（error_rate 门槛 0）。Robot 的原始输出没有随仓库发布。

| 指标 | main `603dd139`（无本改动） | feat/v148（有本改动） |
| --- | --- | --- |
| Robot 成功 / 失败 | 629 / 371 | 690 / 310 |
| 失败原因 | 全部“预热期未到分散目标” | 同左 |
| 移动请求完成 / 错误 / p99 | 564,906 / 0 / 21.95 ms | 619,376 / 0 / 18.48 ms |
| 每秒完成请求 | 5,795 | 6,348 |
| Base（game-1000）“未进入复制场景” | 398 | 333 |
| Base 进入钩子失败（rehome / alliance `sync canceled`、mail / chat NATS 请求超时等） | 2,079 | 1,756 |
| NATS slow consumer | 0 | 0 |

失败的机器人集中在后上线的那一批（ID 尾部），它们的目标点在地图上均匀分布。它们没走到目标，是因为 1000 人约 5 秒的登录潮里，Base 的进入流程超时了：进入钩子和世界频道公告超时，没进入复制场景。进不了场景就不会移动。所以瓶颈在 Base 的登录和进入路径，不在 Witness 接收。

同机对照下，改动有改善，没有退步：失败 371 → 310，吞吐 +9.5%，移动 p99 22 → 18 ms。

## 限制

- 核心测量和基准测量时宿主机另有负载，绝对数字和空闲机器上的结果不可比，只能拿来做同机前后对照。
- 宿主机过载时，`TestCellWorldMeasure` 的 P99 ≤ 50ms 断言两边都会报红。改动后的 3 轮里有 1 轮通过。
- 单个来源格的收件时间没有变化。同一来源的消息仍在一个订阅里串行，单个热点格的上限不变。
- 千人 Robot 仍不达标，所以 50ms 端到端目标在千人档还判断不了。下一步要查的是 Base 登录潮下的进入路径：进入钩子的 Nest sync 和 NATS 请求在 5 秒爬坡里排队。
