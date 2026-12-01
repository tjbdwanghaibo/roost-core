# Remote 负载回归：80TPS × 15 分钟

这次测的是 Remote Entity 在 1 万实体、80 TPS、strict 策略下连续跑 15 分钟的表现。正确性全部通过，各延迟分位都低于之前两次同参数测量，没有回退。数据是单样本，只能说明 v1.31.0 的 Remote 相关改动在这一档负载下没有带来可见的退化。

## 测了什么

v1.31.0 里有几项 Remote 相关改动，故障矩阵没有在负载下压过：

- DataEngine 投影器改为按实体并行。
- DataEngine 删除了 lease fence 机制。
- Nest 改为按 handler 异步完成，并保证同一实体的提交顺序。

这一档负载看的是这些改动在 1 万实体下的表现。

## 测量时间与版本

2026-10-29 在 main `7838ffe5` 上测量。这个提交的 Remote 链路与 v1.31.0 相同。整轮从 20:52 跑到 21:08，约 16 分钟。

## 测量条件

- 环境：共享隔离环境，干净 worktree，`GOFLAGS=-p=1`。
- 样本：单样本。
- Go 与提交：见 `env-head.txt`。

参数如下。表里的简写对应脚本读取的环境变量。

| 简写 | 环境变量 | 值 |
| --- | --- | --- |
| `ROOST_REMOTE_CPU` | `ROOST_REMOTE_CPU`（设为 `GOMAXPROCS`） | 4 |
| `RATE` | `ROOST_REMOTE_RATE` | 80 |
| `POLICY` | `ROOST_REMOTE_POLICY` | strict |
| `SESSIONS` | `ROOST_REMOTE_SESSIONS` | 1000 |
| `ENTITIES` | `ROOST_REMOTE_ENTITIES` | 10000 |
| `WORKERS` | `ROOST_REMOTE_WORKERS` | 8 |
| `FAST_QUEUE` | `ROOST_REMOTE_FAST_QUEUE` | 4096 |
| `IO_WORKERS` | `ROOST_REMOTE_IO_WORKERS` | 1024 |
| `SLOW_QUEUE` | `ROOST_REMOTE_SLOW_QUEUE` | 16 |
| `WRITE_LIMIT` | `ROOST_REMOTE_WRITE_LIMIT` | 256 |
| `WAL_LIMIT` | `ROOST_REMOTE_WAL_LIMIT` | 512 |
| `PROJECTION_WORKERS` | `ROOST_REMOTE_PROJECTION_WORKERS` | 8 |
| `STAGE_METRICS` | `ROOST_REMOTE_STAGE_METRICS` | 1 |
| `DURATION` | `ROOST_REMOTE_DURATION` | 15m |
| `TIMEOUT` | `ROOST_REMOTE_TIMEOUT` | 1h |

这组参数与 2026-10-22 那次测量相同，见 [NIGHT-20261022](https://github.com/tjbdwanghaibo/roost-core/blob/505a14edb9cffcf60d601785f824abcbc0ab02e9/docs/performance/NIGHT-20261022.md) 第 8 节“Remote 80TPS × 15 分钟”。

## 结果

| 指标 | 本次（`7838ffe5`） | 10-22 发版候选 | 10-21 HEAD `af904c76` |
| --- | --- | --- | --- |
| 成功 / 实际 TPS | 72000 / 79.993 | 72000 / 79.976 | 72000 / 79.987 |
| Errors / Dropped / 未应用 / 不确定 | 0 / 0 / 0 / 0 | 0 / 0 / 0 / 0 | 0 |
| 全量核验 | 通过（`result.json.verified`） | 通过 | 通过 |
| 混合 p50 / p95 / p99 / max ms | 118 / 169 / 196 / 462 | 164 / 237 / 287 / 1293 | 160 / 231 / 263 / 1280 |
| 服务端 p50 / p95 / p99 / max ms | 117 / 168 / 195 / 461 | 163 / 236 / 286 / 1292 | 159 / 230 / 262 / 1277 |
| 压测端 AdmitLag / ClientQueue p99 ms | 2 / 0 | 2 / 0 | 2 / 0 |

后两列是之前两次同参数测量。

- 正确性：72000 笔全部成功，没有错误、丢弃、未应用或不确定的请求，全量核验通过。
- 延迟：各分位都低于 10-22，p99 是 196ms 对 287ms。

## 样本文件

本目录保留两份样本：

- `result.json`：本次结果，含 68 项指标终值。
- `env-head.txt`：Go 版本、提交和测试夹具的校验和。

完整日志和 `run.log.gz` 没有随仓库发布。

## 复跑

先按 [集成环境说明](../../../../wiring/scripts/integration/README.md) 启动隔离环境，并 source 它生成的 `env.sh`。然后在仓库根目录用干净 worktree 运行 [`scripts/perf/remote.sh`](../../../../scripts/perf/remote.sh)：

```bash
GOFLAGS=-p=1 \
ROOST_REMOTE_CPU=4 ROOST_REMOTE_RATE=80 ROOST_REMOTE_POLICY=strict \
ROOST_REMOTE_SESSIONS=1000 ROOST_REMOTE_ENTITIES=10000 ROOST_REMOTE_WORKERS=8 \
ROOST_REMOTE_FAST_QUEUE=4096 ROOST_REMOTE_IO_WORKERS=1024 ROOST_REMOTE_SLOW_QUEUE=16 \
ROOST_REMOTE_WRITE_LIMIT=256 ROOST_REMOTE_WAL_LIMIT=512 ROOST_REMOTE_PROJECTION_WORKERS=8 \
ROOST_REMOTE_STAGE_METRICS=1 ROOST_REMOTE_DURATION=15m ROOST_REMOTE_TIMEOUT=1h \
bash scripts/perf/remote.sh
```

脚本退出码：

| 退出码 | 含义 |
| --- | --- |
| 0 | 全量核验通过，负载没有错误 |
| 3 | 全量核验通过，但负载有错误 |
| 1 | 没有生成 `result.json.verified`，或者负载没有错误但测试另有失败 |
| 2 | 没有开始测量：输出标签不合法或输出目录已存在、另一次 Remote 测量正占用隔离环境，或 `ROOST_REMOTE_POLICY` 不是 `async`、`strict`、`pipelined` 之一 |

## 限制

- 这是单样本。和前两列的对比跨了日期，宿主和共享 Mongo 的状态都不同，所以延迟差值不能归因到某个提交。
- 结果只对应上面这组参数。换策略、实体数、速率或 worker 数，需要重新测。
