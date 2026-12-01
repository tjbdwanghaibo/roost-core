# CellWorld 生产化测量原始数据

这个目录保存 CellWorld 一组容量测量、故障演练和微基准的小型原始文件。四 Cell 核心容量测量在 1% 和 5% 两档运动比例下都没有达到 Witness P99 ≤ 50ms 的指标。修正单 IP 配额后的千人 Robot 联合压测只有 81 人完成、919 人失败。测量口径、完整数字和失败分析见 [CellWorld 容量与验收](../../CELLWORLD.md)。

## 测量时间与版本

数据在 2026-11-13 采集。源码是基线 `cd2493ec` 加上未提交的修改，具体源码以 `source-sha256.json` 里记录的 SHA-256 为准。

| 项目 | 值 |
| --- | --- |
| 系统 | macOS arm64 |
| 机器 | Apple M5 10 核，32GiB，接电 |
| Go | 1.27.3 |
| GOMAXPROCS | 10（环境默认） |

## 文件说明

故障演练和冒烟：

| 文件 | 内容 |
| --- | --- |
| `fault-drill.log` | 15 步故障演练。使用真实账号、TCP、Nest 和私有 Mongo、Redis、NATS，包括进程重启。 |
| `robot-smoke.json` | 20 人、10s 的普通分区场景，Robot 正式报告。 |
| `robot-smoke-cellworld.json` | 同一次冒烟的请求 ACK 与 Sync 统计。 |
| `behavior-evidence.json` | 续活修复前的失败输出、修复后的组合回归、完整 CellWorld race，以及全新 `realm` 工程的验证结果。只收小型日志。 |

容量：

| 文件 | 内容 |
| --- | --- |
| `core-capacity-1pct.log` | 四 Cell 核心容量，1% 运动比例，未达到 50ms 指标。 |
| `core-capacity-5pct.log` | 四 Cell 核心容量，5% 运动比例，未达到 50ms 指标。 |
| `core-capacity.json` | 上面两档的汇总数据。 |
| `robot-admission-failed.json` | 第一次同机千人 Robot。单 IP 配额不足，实际只接入 128 人，整轮失败。 |
| `robot-capacity.json` | 修正配额后的完整联合结果：81 个完成，919 个失败。包含失败分类、资源和服务计数。 |

微基准：

| 文件 | 内容 |
| --- | --- |
| `witness-decode-before.txt` | Witness 内部解码微基准，修改前。同机交替跑 10 轮。 |
| `witness-decode-after.txt` | 同一微基准，修改后。 |
| `witness-decode-benchstat.txt` | 前后两组的 benchstat 对比。 |

源码记录：

| 文件 | 内容 |
| --- | --- |
| `source-sha256.json` | 采样时 122 个修改过的代码、模板、脚本和配置文件的最终 SHA-256。 |
| `index-coverage.json` | 代码索引（CBM）对这 122 个路径的解析覆盖记录。5 个模板文件有局部解析缺口，这些范围已直接读源码核对。 |

原始大日志、临时数据库和二进制没有随仓库发布。

## 复跑

四 Cell 核心容量测量，把 `ROOST_CELLWORLD_PERF_ACTIVE` 改成 1 或 5 对应两档：

```sh
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
  ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
  GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
```

故障演练和 20 人冒烟。脚本要求先导出私有 Mongo 副本集、NATS、Redis 的地址：`ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`、`ROOST_DATAENGINE_IT_REDIS_ADDR`。

```sh
ROOST_SEAMLESS_OUT=/absolute/evidence ROOST_SEAMLESS_ROBOTS=20 \
  ROOST_SEAMLESS_ROBOT_SECONDS=10 bash scripts/test-seamless-demo.sh
```

千人 Robot 容量配置。这一档跳过故障演练，用 2 个 Cell、9000 个 NPC，30s 分散预热后测 60s：

```sh
ROOST_SEAMLESS_OUT=/absolute/capacity ROOST_SEAMLESS_ROBOT_ONLY=1 \
  ROOST_SEAMLESS_CAPACITY=1 ROOST_SEAMLESS_ROBOTS=1000 \
  ROOST_SEAMLESS_ROBOT_SECONDS=60 ROOST_SEAMLESS_ROBOT_ACTIVE=5 \
  bash scripts/test-seamless-demo.sh
```

Witness 解码微基准是 `gameplay/cellworld` 里的 `BenchmarkWitnessDecode`，前后各跑 10 轮再用 benchstat 对比。

## 限制

- 这组数据以四个条件为契约前提：Lua / Redis 记录不丢失、单实例租约、安全时钟窗口、固定拓扑。
- 故障演练在单机上跑，没有覆盖 Redis HA 和跨机部署。
- 20 人冒烟是普通分区场景，不能用来推断 10000 Actor 的容量。
- `robot-capacity.json` 里 919 个客户端失败，存活客户端的吞吐和资源数据不能当作千人稳态通过。
- 同机跑千人 Robot 会被单 IP 配额 `max_connections_per_ip` 拦住，开发配置是 128。容量模式（`ROOST_SEAMLESS_CAPACITY=1`）下，`scripts/test-seamless-demo.sh` 会把它调到 Robot 数（不低于 128）。
- 微基准只测内部解码，结果不代表整个服务器的 TPS。
