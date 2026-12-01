# CellWorld 千人容量排查数据

这个目录是 CellWorld 千人档（1000 玩家 + 9000 NPC）容量排查的原始数据。里面有多进程核心测量、两个微基准、一次 1000 Robot 复跑，以及 witness 合批修复前后的同机对照。分析和结论写在 [CELLWORLD.md](../../CELLWORLD.md) 的“千人瓶颈排查”一节，这里只说明每个文件是什么、怎么测的。

## 测量时间与环境

数据测于 2026-11-14，基线提交 `067c14f7`（feat/v147），排查分支 `tmp/cellworld-perf`。合批修复对照用的是另外两个提交，见下文。

| 项 | 值 |
| --- | --- |
| 机器 | macOS arm64，Apple M5（4P + 6E，10 核），32GiB |
| Go | 1.27.3 |
| 常驻负载 | WindowServer、sysmond、CorpLink 合计约 1～1.5 核 |
| swap | 已用 6.5GiB / 8GiB |

`bench-host.txt` 是测量时的一次 `uptime` 和 swap 快照。

## 核心测量

`core-runs.log` 是 `TestCellWorldMeasure` 12 轮的原始输出，每轮前后附 `uptime`。每轮 1000 玩家 + 9000 NPC，4 个 Cell，30s 测量窗口。

轮名由几个标记拼成：

| 标记 | 含义 |
| --- | --- |
| `r1`～`r4` | 由 zsh 后台启动（BG_NICE，nice 5）。其余轮都是 nice 0 |
| `a1` / `a5` | 运动实体占 1% / 5% |
| `before` | 基线 `067c14f7` |
| `fix` | `tmp/cellworld-perf` 分支上的两处修复 |
| `g4`（`r6` 写作 `gmp4`） | GOMAXPROCS=4 |
| `g10` | GOMAXPROCS 缺省 |
| `nofull` | 实验开关：观察者成员全量刷新时，不强制成员状态全量。没有提交 |

运行时带了临时分段探针，输出在日志的 `base probes` 和 `cell … probes` 行：

- Cell 侧：排队、编码、发布。
- Base 侧：回调入口滞后、解码、投递、回调空隙、Nest 排队。

探针和 `nofull` 开关只存在于排查用的工作树里，仓库代码里没有。

## 微基准

| 文件 | 内容 |
| --- | --- |
| `region-witnesses-before.txt`、`region-witnesses-after.txt`、`region-witnesses-benchstat.txt` | `BenchmarkRegionWitnesses` 修复前后在同一台机器上交替跑 6 轮，以及 benchstat 对比 |
| `mirror-renew-view.txt` | `BenchmarkMirrorRenewView` 逐个 Touch 与 TouchMany 的对照，6 轮 |

## Robot 复跑

用 `scripts/test-seamless-demo.sh` 的容量档复跑 1000 Robot，测量 20s。环境是私有的 mirror-local 环境，端口偏移 26000。代码是 `tmp/cellworld-perf` 分支修复后的版本。

复跑期间每 0.5s 采一次 nats-server 的 `/varz`、`/connz?sort=pending`，以及 Redis 的 `--latency-history`。

| 文件 | 内容 |
| --- | --- |
| `robot-rerun.json` | Robot 输出的请求统计 |
| `robot-rerun-summary.txt` | game sid 1000（Base + Gate）的 WARN / ERROR 归类、Redis `--latency-history` 尾部、Robot 失败分类 |
| `robot-rerun-nats-monitor.txt` | nats-server `/varz` 与 `/connz?sort=pending` 采样 |

## Witness 合批修复前后对照

被对照的修复是 `62f88d7a`：witness 按区块合批、对齐刷新相位、按缺口修复。修复前 `before` 是 `e056d3c0`，修复后 `after` 是 `62f88d7a`。

| 文件 | 内容 |
| --- | --- |
| `core-runs-batching-repair.log` | 修复前后同机交替，1% 和 5% 两档各 2 轮 |
| `batching-repair-summary.md` | 上面 8 轮的汇总表 |
| `batching-repair-red-green.txt` | 三条回归测试在 `e056d3c0` 上的失败输出，以及修复后的通过输出 |

两边都只加了 Base 接收回调占用探针。测量期间宿主机另有压 CPU 的任务，load average 10～30，每轮的值见日志里的 `uptime`。

三条回归测试是 `gameplay/cellworld/replication_test.go` 里的 `TestReplicaLossResetsOnlyWhatItCovers`、`TestNearbyObserversRefreshTogether` 和 `TestWitnessesGroupObserversByArea`。

## 自己复现

核心测量需要本机有 `nats-server` 和 `redis-server` 可执行文件，找不到时测试会跳过。玩家数和每 Cell NPC 数的缺省值就是千人档（1000 玩家，每 Cell 2250 NPC）：

```sh
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_SECONDS=30 ROOST_CELLWORLD_PERF_ACTIVE=5 \
  go test -run '^TestCellWorldMeasure$' -count 1 -v ./gameplay/cellworld/
```

`ROOST_CELLWORLD_PERF_ACTIVE` 设 1 或 5 分别对应 `a1` 和 `a5` 档。

微基准和回归测试：

```sh
go test -run '^$' -bench BenchmarkRegionWitnesses -count 6 ./gameplay/cellworld/
go test -run '^$' -bench BenchmarkMirrorRenewView -count 6 ./framework/sync/entitysync/policy/
go test -run 'TestReplicaLossResetsOnlyWhatItCovers|TestNearbyObserversRefreshTogether|TestWitnessesGroupObserversByArea' -count 1 ./gameplay/cellworld/
```

## 限制

- 分段探针和 `nofull` 开关不在仓库里。用仓库代码复跑，日志里不会有 `base probes`、`cell … probes` 行，也跑不出 `nofull` 轮。
- 各进程的 pprof（CPU / allocs，Cell 与 Base）和完整日志没有随仓库发布。
- Robot 复跑用的是私有的 mirror-local 环境。`scripts/test-seamless-demo.sh` 不做 nats-server 和 Redis 的 0.5s 采样，要自己另外采。
- 宿主机有常驻负载，合批对照期间 load average 到 10～30。这些数字只适合同机前后对照，不能当作隔离主机上的硬件容量。
