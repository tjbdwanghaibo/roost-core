# M 系列复测：最终数据

这里是 M 系列复测的最终数据，重点是 M-16 的修复前后对照。修复后，c4 配置在收尾阶段能收齐全部终值，c0 配置的同步 p99 从秒级降到 30ms 以内。c4 预热后的稳态同步 p99 仍在 0.5～1s，这个问题还没有解决。

想看 M-16 修了什么、修复前后差多少，或者要在本机复跑这组对照时读这篇。

## 文件

| 文件 | 内容 |
|---|---|
| [final-ab-20261123.json](final-ab-20261123.json) | M-16 最终对照：main 与修复后代码各跑一组，用同一份夹具 |
| [measurements.json](measurements.json) | M-7、M-12、M-13、M-14、M-16 修复分支复测的汇总数值 |
| [m14-baseline-cell-1-0.pprof](m14-baseline-cell-1-0.pprof) | M-14 game 尺度 Cell 子进程的 CPU profile |

## M-16 怎么测的

测量时间与版本：2026-11-23 11:19 开始，对比 main `0ced5d3e` 和修复后代码（即合入 main 的那一版）。

- 环境：本机没有其他重负载（Unity 已关闭）。开跑前 1 分钟负载 3.9，跑测时 5～7，主要来自压测本身。
- 夹具：两边都用修复后的夹具，交替串行执行。
- 参数：1000 玩家、10000 实体、集中布局、独立 Gate、每人每秒 10 条业务、1Hz 心跳、1% 改值、short/io 8/8、queue 65536。
- 时长：预热 30s 后计时 30s，收尾上限 60s。

c0 和 c4 指每个玩家在距离视野之外，额外覆盖右侧 0 个或 4 个块，由 `ROOST_NEST_GAME_OBSERVED_BLOCKS` 控制。c4 下每人应见约 880～940 个对象，超过会话对象上限 100，会触发超额暂缓。

## M-16 结果

| 档 | main `0ced5d3e` | 修复后 |
|---|---|---|
| c4 #1 | 60s 内终值未收齐：最后 267 人落后，单次 flush 平均 133ms | 收尾 7.2s，全员终验通过；同步 p99 ≤480ms，全部超 50ms |
| c4 #2 | 60s 内终值未收齐：最后 205 人落后 | 收尾 6.8s，全员终验通过；同步 p99 ≤1000ms，全部超 50ms |
| c0 | 同步 p99 ≤3.92s，69% 超 50ms；业务 p99 顶到 100ms 桶，Gate 往返 p99 99ms | 同步 p99 ≤30ms，61 条超 50ms，通过；业务 p99 17ms，Gate 往返 p99 13ms |

同步 p99 取 10ms 宽桶的上界。所有出了报告的档，数量、成员和 DAO 终值都通过核对。修复后 c4 的业务、心跳和 Gate 往返 p99 都在 23ms 以内。

## 修了什么

### c4 收敛

c4 在 main 上收不齐终值，原因是**队首阻塞**：一个满会话的冷创建请求全部因容量被暂缓时，预算一直停在这个会话上，其他会话轮不到。

修法是在这种情况下轮转到下一个会话，见 `framework/sync/entitysync/snapshot_budget.go` 的 `rotateCapacityOnlyPlans`。

### c0 时延

集中布局下，AOI 重评不再对全部候选排序和去重，只取最近的 K+1 个，见 `framework/sync/entitysync/policy/aoi.go` 的 `nearestPrefix`。

这一项和 c4 的修复是一起测的，c0 的改善没有拆开归因到其中某一项。

### 开局瞬态

不预热时，c4 在发压前 15s 会出现秒级积压，随后回落。为了把这段单独计，夹具加了 `ROOST_NEST_GAME_WARMUP`：预热期照常发压，但不计时延；数量与终值仍然全程核对。

## 复跑

先用 `wiring/scripts/integration/dataengine-env.sh up` 起好集成环境。它生成的 `env.sh` 放在 `$ROOST_IT_HOME/roost-dataengine-it/` 下（`ROOST_IT_HOME` 缺省是 `/tmp`）。下面的命令用的是 `ROOST_IT_HOME=~/.roost-it`，换成你自己的目录即可。独立 Gate 模式需要这个环境里的 NATS。

c4 档：

```sh
source ~/.roost-it/roost-dataengine-it/env.sh
ROOST_PERF_LABEL=m16-c4-w30 ROOST_PERF_COUNT=1 ROOST_PERF_CPU=0 \
ROOST_NEST_GAME_GATE=1 ROOST_NEST_GAME_SYNC=1 ROOST_NEST_GAME_DIRTY=1 ROOST_NEST_GAME_HZ=1 \
ROOST_NEST_GAME_LAYOUT=concentrated ROOST_NEST_GAME_OBSERVED_BLOCKS=4 \
ROOST_NEST_GAME_PLAYERS=1000 ROOST_NEST_GAME_ENTITIES=10000 ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 \
ROOST_NEST_GAME_SHORT_WORKERS=8 ROOST_NEST_GAME_IO_WORKERS=8 ROOST_NEST_GAME_SHORT_QUEUE=65536 \
ROOST_NEST_GAME_DURATION=30s ROOST_NEST_GAME_SETTLE=60s ROOST_NEST_GAME_WARMUP=30s \
bash scripts/perf/nest-game.sh
```

c0 档把 `ROOST_NEST_GAME_OBSERVED_BLOCKS` 改成 0。脚本结束时会打印结果目录。

跑之前先确认本机没有其他重负载。

## 限制

- 样本很少：每边只跑了一次，c4 跑了两次，都在同一台机器上。这些数字只适合比较修复前后，不能当容量结论。
- 原始 JSON 和日志，以及分段采样、候选补丁、事实级时间线和逐档原始包等中间诊断数据，都没有随仓库发布。汇总数据见 `final-ab-20261123.json`。
- c4 稳态同步时延没有达标。预热后 p99 仍在 0.5～1s，超过夹具对这一配置的 100ms 门槛。其他配置的门槛仍是 50ms，见 `codegen/internal/entity/testdata/nestgame/sync_delivery_test.go` 的 `syncP99LimitMS`。
- c4 的慢不在业务和网络，而在同步这条链：发布屏障的等待，以及政策阶段每轮能处理的事实数。异步应用、单遍扫描等改法都还没有进生产代码，这一项目前没有修。
