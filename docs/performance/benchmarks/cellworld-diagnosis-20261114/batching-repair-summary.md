# Witness 合批修复前后对照

这组数据对比 CellWorld 在 `62f88d7a` 前后的复制开销。这个提交让 witness 按区块合批、对齐全量刷新相位，并且复制缺口只重置解不出的对象和观察者。修复后 4 个 Cell 每秒的全量条目从 193.7k～196.3k 降到 110.7k～112.6k，Cell 出站从 33.9～35.1 MB/s 降到 22.4～23.5 MB/s，同一版本两轮之间几乎不变。Base 回调占用和 Witness 延迟随宿主机负载大幅波动，这组数据不足以判断它们有没有改善。

## 测量方法

修前和修后在同一台机器上交替运行。顺序是修前 1%、修前 5%、修后 1%、修后 5%，这样跑两组。

测量时间与版本：2026-11-14，修前是 `e056d3c0`，修后是 `62f88d7a`。

| 条件 | 取值 |
|---|---|
| 机器 | macOS arm64 Apple M5（4P + 6E，10 核）/ 32GiB，Go 1.27.3 |
| 测试 | `TestCellWorldMeasure`（`gameplay/cellworld`），多进程，真实 `nats-server` 与 `redis-server` |
| 规模 | 1000 玩家 + 9000 NPC（每个 Cell 2250 NPC），4 个 Cell |
| 测量窗口 | 30s |
| 运动实体比例 | 1% 和 5%（`ROOST_CELLWORLD_PERF_ACTIVE`） |
| Nest 工作池 | short=8 queue=65536，io=8 queue=16 |
| GOMAXPROCS | 继承，没有另设 |
| 轮次 | 每个版本、每个比例各 2 轮 |
| 额外探针 | 两边都只加了 Base 接收回调占用探针 |
| 宿主机负载 | 另有压 CPU 的任务，load average 10～30 |

机器上其他常驻负载见本目录的 [README](README.md)。每轮前后的 `uptime` 和 swap 用量记录在原始日志里。

`62f88d7a` 改了两件事：

- Cell 按观察者所在的刷新区块（边长 2R）排序后合批。成员表全量刷新除了满一个周期，也在区块相位边界触发。同一区块的观察者同一拍刷新，强制全量的成员在一条消息里只编码一次。
- 复制缺口只拒绝解不出的对象与观察者。接收方用 `replicaReset` 只请求这些对象和观察者的基线，同一对象或观察者每个刷新窗口最多请求一次。一次丢包不再让整个 peer 退回全量。

两者都保留“整份视野自包含”和“全量间隔不超过 `ReplicaRefresh`”这两条契约。

## 结果

| run | load (start→end) | full/s | full % | Cell out MB/s | Base callback ms/s | Base CPU % | Cells CPU % | µs CPU / actor-tick (cells+base) | Witness p50/p99 ms |
|---|---|---|---|---|---|---|---|---|---|
| c-base-a1-1 | 10.58→14.30 | 194.6k | 89% | 34.2 | 489 | 110 | 444 | 27.7 (22.2+5.5) | 2.12/42.52 |
| c-base-a1-2 | 24.89→24.22 | 193.7k | 88% | 33.9 | 826 | 113 | 396 | 25.4 (19.8+5.6) | 21.66/187.34 |
| c-after-a1-1 | 13.09→18.20 | 110.7k | 81% | 22.4 | 551 | 99 | 371 | 23.5 (18.5+4.9) | 3.26/66.60 |
| c-after-a1-2 | 25.07→24.58 | 111.0k | 82% | 22.4 | 484 | 93 | 360 | 22.7 (18.0+4.6) | 3.12/200.54 |
| c-base-a5-1 | 14.30→15.60 | 196.3k | 86% | 35.1 | 765 | 136 | 394 | 26.5 (19.7+6.8) | 32.03/1376.26 |
| c-base-a5-2 | 24.22→25.07 | 195.4k | 86% | 35.0 | 992 | 143 | 400 | 27.2 (20.0+7.2) | 1270.38/1745.87 |
| c-after-a5-1 | 18.20→24.89 | 112.6k | 78% | 23.5 | 740 | 139 | 396 | 26.8 (19.8+6.9) | 9.04/97.93 |
| c-after-a5-2 | 24.58→29.94 | 112.2k | 79% | 22.8 | 925 | 115 | 324 | 22.0 (16.2+5.8) | 1093.25/3024.61 |

轮名的含义：`base` 是修前，`after` 是修后；`a1` 和 `a5` 是 1% 和 5% 运动实体；末尾的 `-1`、`-2` 是第几轮。

各列怎样从原始日志算出：

| 列 | 含义 |
|---|---|
| load (start→end) | 这一轮开始前和结束后 `uptime` 的 1 分钟 load average |
| full/s | 4 个 Cell 的 `replica full` 之和除以 30s 窗口 |
| full % | 全量条目占全量加增量（`replica full` + `delta`）的比例 |
| Cell out MB/s | 4 个 Cell 的出站 `out … KB/s` 之和，换算成 MB/s |
| Base callback ms/s | Base 接收回调每秒累计占用的毫秒数，取 `base probes` 行的 `sum/s` |
| Base CPU % | Base 进程（测试父进程，含 Sync 镜像和客户端解码）的 CPU，单核为 100% |
| Cells CPU % | 4 个 Cell 进程的 CPU 之和，单核为 100% |
| µs CPU / actor-tick (cells+base) | CPU 时间除以 4 个 Cell 每秒的 `actor beats` 之和；括号里分别是 Cell 和 Base 的份额 |
| Witness p50/p99 ms | 测试统计的 witness 延迟分位数 |

全量条目和 Cell 出站在两轮之间几乎不变，是这组数据里确定的结果。Base 回调占用在同一版本内从 484 到 925 ms/s 不等，Witness P99 也随 load average 起落，这两列只作参考。

## 复跑

测试会自己在私有端口启动 `nats-server` 和 `redis-server`，PATH 里要能找到这两个程序。玩家数缺省 1000，每个 Cell 的 NPC 缺省 2250，和这组测量一致。

分别在 `e056d3c0` 和 `62f88d7a` 的检出目录里运行，交替执行两个版本：

```sh
for active in 1 5; do
  ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_ACTIVE=$active ROOST_CELLWORLD_PERF_SECONDS=30 \
    GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
done
```

本目录里的相关文件：

| 文件 | 内容 |
|---|---|
| `core-runs-batching-repair.log` | 8 轮的测量输出，以及每轮前后的 `uptime` 和 swap |
| `batching-repair-red-green.txt` | 三条新回归测试在 `e056d3c0` 上的失败输出和在 `62f88d7a` 上的通过输出 |

## 限制

- 测量时宿主机 load average 在 10～30 之间，两个版本都受抢占影响。Base 回调占用和 Witness 延迟不能用来判断千人场景是否达标。
- Base 回调占用来自临时探针，仓库里的测试不输出 `base probes` 行，复跑得不到这一列。
- 测试自带 witness P99 ≤ 50ms 的断言。宿主机过载时两个版本都会报 `witness p99 … exceeds 50ms`。这组 8 轮里只有 `c-base-a1-1` 的 P99 在 50ms 以内。
- 修复后全量占比仍在 80% 左右。每条带全量成员表的消息要自带全部成员，一个对象落在几个区块的视野里，每个周期就会被强制全量几次。每条消息最多合并 16 个观察者（`WitnessBatch`），这已经接近当前契约下的下限。要继续降低，只能放宽自包含，或者加大 `WitnessBatch`。背景见 [CellWorld 性能说明](../../CELLWORLD.md)。
- 这是单机多进程测量，客户端传输和持久提交是测试替身，结果只适用于同机修前修后对照。
