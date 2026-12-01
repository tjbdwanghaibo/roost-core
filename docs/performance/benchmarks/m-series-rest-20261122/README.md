# M 系列剩余 12 项（压缩口径）

这份报告补测了 M 系列里此前没跑过的 12 项：M-3、M-4、M-6、M-7、M-8、M-10～M-14、M-16、M-17。明确不达标的是 M-12 同秒档错误率超限、M-14 game 尺度跟不上 20Hz、M-16 的 Sync 延迟。所有项都用压缩口径：每轮（含环境起停）约 10 分钟、每档 1 个样本、缩短时长、全部串行，所以数字只适合同机同时段对照，不能当容量保证。

下面每项写的都是实际跑的参数。要判断某个子系统在类似负载下的量级、或复现其中一项时读这份报告。M-16 后来的修复、最终对照和复跑命令见 [review/README.md](review/README.md)，本文保留当时的结果。

## 测量条件

测量时间与版本：2026-11-22，main `50896601`（v1.60.0 之后的一个文档提交），在干净的 detached worktree 里跑。修复后的复测基于 `0ced5d3e` 之后的代码。

- M-8 用了一个诊断构建：只把 `SyncApplyMaxExtraViews` 改为 16。这份 diff 没有随仓库发布。
- Go 1.27.3；macOS 26 arm64，Apple M5 10 核，32 GiB。
- 统一设置 `GOWORK=off GOFLAGS=-p=2 GOMAXPROCS=0`（进程内为 10）。nest-game 用 `ROOST_PERF_CPU=0`。
- 全部串行：同一时刻只跑一个测量，不并行编译。
- 同机常驻 CorpLink、Meshy.app 的 agent 进程、`~/.roost-it` 共享隔离环境（Mongo / NATS / Redis / toxiproxy），以及 brew 的 mongod / nats / redis / etcd 服务。测量期间没有停掉它们。
- **swap 全程已用 7.7～8.0 / 9.0 GiB。** 开跑前就是这样，`memory_pressure` 空闲 78～82%。
- `df -h /` 剩 297～299 GiB；go build cache 107 GiB，没有清。

每段开始前的负载（1 / 5 / 15 分钟）见下表。记录时刻紧接上一段结束，所以 1 分钟值含上一段的尾巴。

| 段 | 时刻 | loadavg | swap 已用 |
| --- | --- | --- | --- |
| M-3 batch / dispatch | 07:40 / 07:43 | 2.38 2.61 2.40 / 4.41 3.85 3.00 | 7966 M |
| M-4 periodic / on_change | 07:47 / 07:48 | 3.91 4.32 3.41 / 3.42 4.03 3.40 | 7950～7966 M |
| M-8 sync / async | 07:50 / 07:51 | 4.26 4.56 3.72 / 7.71 5.38 4.03 | 7950 M |
| M-14 demo / game | 07:51 / 07:53 | 4.31 4.80 3.89 / 10.03 6.32 4.53 | 7942～7950 M |
| M-7（120s 作废档 / 80s 有效档） | 07:54～08:00 | 3.97～9.45（1 分钟） | 7942 M |
| M-17 四档 | 08:02～08:08 | 5.47～8.85（1 分钟） | 7758～7942 M |
| M-6 | 08:11 | 3.59 5.14 5.36 | 7750 M |
| M-16（1000 人两档 / 400 人两档） | 08:16 / 08:21～08:25 | 5.54～5.89 / 2.27～4.55 | 7726～7734 M |
| M-10 | 08:30 | 3.37 4.66 4.87 | 7726 M |
| M-13 单机 / Cluster | 08:31 / 08:33 | 2.58 4.33 4.74 / 2.83 3.86 4.49 | 7718～7726 M |
| M-11 w16 / w1 | 08:34 / — | 3.37 3.76 4.39 | 7718 M |
| M-12 100 / 200（脚本在编译后另记 `host-before.txt`） | 08:39 / 08:42 | 7.12 7.55 6.07 / 2.96 5.71 5.58（编译后：4.65 / 1.91） | 7718 M |

原始输出没有随仓库发布。

## 结果总览

| 项 | 状态 | 一句话 |
| --- | --- | --- |
| M-3 | 已测（各 1 次 3 min） | batch / dispatch 投递业务延迟同量级；dispatch 分配多 18%、短池作业数 6.7 倍 |
| M-4 | 已测（各 1 次） | periodic / on_change 五个场景差异都在单样本噪声内 |
| M-6 | 已测（1 次 4 min） | 独立 Gate + self_sync 1000 人通过，计数 / 值核对一致 |
| M-7 | 修后两档各 120s 通过 | 20 / 100 轮每秒，驻留峰值 33.91 / 99.67 MiB，无预算拒绝；两档各 50 条写期限关闭，健康端保持 |
| M-8 | 已测（各 1 次 200 tick） | ApplySync 16 视野：200 tick 中 46 tick 有日志积压（p99 110 条），政策阶段 p95 31.7ms 超过半周期 |
| M-10 | 已测（1 次） | 256 kB/s 追平并回到实时；64 kB/s 被 Gate 以 `send_budget` 期限断开，`player_tcp_write_deadline_total{deadline="send_budget"}`=1 |
| M-11 | 已测（各 1 轮） | effect workers 16 / 1 吞吐差 ≤4%，retryable / unknown 都是 0 |
| M-12 | 同秒档错误率超限，未做爬坡 | 历史 96/100、182/200；新私有 200 档 148/200，52 个逾期操作读回均到预期协调器终态 |
| M-13 | 已测（count 3） | 账本满 1000 条：发布 / 撤回每次约 1.1～1.3ms（私有单机 / Cluster），重载 0.44～0.46ms；修复夹具后 publish 2000x × 3 两种环境均通过 |
| M-14 | 已定位 Cell 热点，未交付生产优化 | game 原算法跟不上 20Hz；候选加快 Cell 却让 Base witness p99 失守，受控对照后撤出默认路径 |
| M-16 | 功能与收尾通过，Sync 延迟未通过 | 1000 人 c4：全员终验正确；后续 AOI 优化的高位统计对照，收尾 25.07 / 23.88s，提交→客户端 p99 桶上界 10.50 / 10.55s，[分段与对照](review/README.md) |
| M-17 | 已测（各 120s） | strict 50 连接约 890 次/s；pipelined 同一实体 104 次/s、每次一条 fsync |

## 修复后的复测

以下是 `0ced5d3e` 之后同机、串行、用私有依赖的复测，后面各节保留修复前的结果。正式负载之间用同一把锁串行，不保证宿主空闲。除 M-13、微基准和最终 M-16 c4 的两次运行外，每档只跑一次，不作生产容量承诺。逐项数值、逐操作读回和四格采样见 [measurements.json](review/measurements.json)。

### M-7 复测

正式 120s 两档都通过。配置是 1000 条健康连接 + 50 条停读连接，20 / 100 轮每秒。

- 驻留峰值 35,552,352 / 104,514,704 字节，预算 268,435,456 字节。
- 两档都没有预算拒绝和溢出关闭。50 条停读连接都按 5s 写期限关闭。
- 发压截止时已读业务帧 2,399,912 / 11,999,909。没有延长窗口等客户端排空。
- 健康端每 30s 发一次心跳，不计 ACK。认证后先等所有会话登记，再取基线。

### M-12 复测

用全新私有实例跑原来的 200 同秒配置，错误率上限 0。结果 148/200 个场景在预算内成功（26% 失败，0 取消/丢弃）。

- 新加的诊断只在计时和指标采样之后，按实际操作 ID 读回。34 笔 `alliance_found` 已 `completed`。18 笔 `gift_item` 故意把第二次赠礼发给不存在的收件人，已 `compensated`。
- 这只说明 52 个逾期操作最终到了预期的协调器终态，没有做独立的账本核对，它们仍算失败。
- 首投 `gift_item.deliver` / `alliance_found.found` 从追加到回调超过 4.096s 的分别是 40/430、12/185。回调到 worker 都是 0。
- 延迟只定位到回调之前，还不能确定是哪一种上游排队。没有改并发、超时或业务协议。
- 历史 100 / 200 两档没有收集逐笔终态，那 4 / 18 笔的终态未知，也没有用新样本补判。爬坡没有测。

### M-13 复测

修复后的基准每次用到期的最老一条换入一封新邮件，账本一直保持满 1000 条。只修了基准时钟，邮件服务没改。

| 环境 | `publish 2000x × 3`（ns/op） |
| --- | --- |
| 单机 | 1,092,395 / 1,104,753 / 1,092,784 |
| 3 主 3 从 Cluster | 1,235,244 / 1,224,241 / 1,155,923 |

### M-14 复测

只对 game 尺度的 Cell `(1,0)` 子进程采样。[profile](review/m14-baseline-cell-1-0.pprof) 在 24.25s 内采得 33.99 CPU 秒。region beat 累计 13.61s，其中 witness 13.60s（半径候选 5.49s，截断全排 4.43s）。

[候选补丁](review/README.md) 保持未截断时按 ID、截断时按距离/ID 排序，wire 字节也相同。同一 274 观察者单核下，game / demo 每拍中位分别从 98.85 / 5.30ms 降到 5.93 / 1.79ms，分配略增。

进程级复测的配置是 2×2、2250 NPC/格、1000 玩家、5% 活跃、60s：

| 版本 | 四格区拍 p50 | 四格区拍 p99 | Base 接受视野 | Base witness p99 |
| --- | --- | --- | --- | --- |
| 候选 | 9.90–12.17ms | 38.76–56.82ms | 1,050,644 份 | **196.84ms，FAIL** |
| 对照：保留相同 EntitySync 等依赖，只切回旧 witness | 114.73–140.22ms | 235.10–306.03ms | 360,675 份 | **24.74ms，PASS** |
| 早先整版基线 | 151.07–189.94ms | — | — | 33.72ms |

三个窗口各跑一轮。对照的 Base p99 通过，但它的区拍 p99 仍远超周期，区拍并没有达标。

候选补丁没有启用，默认仍是旧选择算法，只保留为独立正确性参照和可重复的微基准。高视野产出下 Base 接收、解码、分派和 Sync 的开销还没有定位。

### M-16 复测

配置：1000 玩家、10000 实体、4 个额外覆盖块、消息每人每秒 10、心跳 1Hz、dirty 1%、集中布局、30s 发压、原 60s 收尾上限。

修前：52s 时仍有 241 人落后、差 4152 个对象，随后 Gate 读超时。中间一版改动的样本在 32–52s 之间帧数不变，191 人差 2015 个对象，最终逾期。

三会话小例子复现了原因：满会话的整批请求因容量被暂缓，没发出帧，却反复抢到捕获名额。修法是只在整路预选全部因容量被暂缓时轮换会话。暂缓不计作 Push，不越过字节门或还能尝试的请求，其他环节没有调整。

| 运行 | 全员终验 | Flush 次数 / 均值 | 错误 | 消息、心跳完成 | 提交→客户端延迟 | 判定 |
| --- | --- | --- | --- | --- | --- | --- |
| 修后第一轮 | **31.079s** 通过 | 185 次 / 167.78ms | 无 Gate 读错误 | 各 300000/300000，约 9998.5/s；变化 199.97/s | 74912 个样本中 71762 个超过 50ms，69821 个到直方图上沿 100ms，最大 22100.954ms | **整档 FAIL** |
| 同一二进制 + 全新私有 NATS 再跑 | 28.407s 通过 | 183 次 / 155.81ms | 无网络错误 | 业务与心跳计数均正确 | 82904/86662 个样本超过 50ms，p99 封顶，最大 20797.819ms | 整档 FAIL |

终验内容：每人 100 个对象，成员在 `Seen∪self` 内，逐对象 DAO 正确；不指定是哪 100 个。第二轮是在所有包的回归退出后跑的。

两轮都说明完整性和收尾通过、时延不通过。直方图上沿是 100ms，所以 p99 只能报告 ≥100ms，没有精确值。几处改动各自的端到端收益没有拆开。

## 其他 M 项的现状

下面这些项在修复后没有复测，其中仍有没解决的问题。

- M-1/2 看到的调度和每拍分配成本，没有新的错误基线。
- M-3/4/6 只有特定负载下的方式对照。M-5 已找到原因。
- M-8 的 16 额外视野是超出支持档的诊断，生产上限不因此提高。
- M-9 的超限重复请求和槽复用后来已有修复，旧数据不再作为改动依据。
- M-10 慢链路触发预算期限是现有契约。
- M-11 没有证据表明调低并发能解决吞吐随段下降。
- M-15 的登录争用已修；千人同点时 Base 饱和还要另查。
- M-17 同实体确认速率不以放松持久语义换吞吐。
- M-18 的 policy / 编码测量不等于经 Gate 的容量。

## M-3：nest-game 心跳投递 batch / dispatch

每种跑 1 次，每次 3 分钟：

```sh
ROOST_PERF_LABEL=m3-hbdel-$d ROOST_PERF_COUNT=1 ROOST_PERF_CPU=0 ROOST_NEST_GAME_HEARTBEAT_DRIVER=heartbeat \
  ROOST_NEST_GAME_HEARTBEAT_DELIVERY=$d ROOST_NEST_GAME_DIRTY=5 ROOST_NEST_GAME_DURATION=3m ROOST_NEST_GAME_ENTITIES=10000 \
  ROOST_NEST_GAME_EMBEDDED=1 ROOST_NEST_GAME_HZ=10 ROOST_NEST_GAME_IO_WORKERS=8 ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 \
  ROOST_NEST_GAME_PLAYERS=1000 ROOST_NEST_GAME_SHORT_QUEUE=65536 ROOST_NEST_GAME_SHORT_WORKERS=8 ROOST_NEST_GAME_SYNC=1 \
  bash scripts/perf/nest-game.sh        # d = batch，然后 dispatch
```

| 指标 | batch | dispatch |
| --- | --- | --- |
| 业务消息完成 / 计划 | 1,800,000 / 1,800,000，拒绝 0 | 同左 |
| 业务完成 p50 / p99 / max（ms） | 5.67 / 12.09 / 44.7 | 5.50 / 11.83 / 19.5 |
| 服务端 p99 / max（ms） | 2.13 / 31.0 | 1.18 / 9.1 |
| 心跳完成 / 计划，每 Unit 拍数 | 17,998,033，1799～1800（应 1800），跳拍 0 | 17,995,048，1799～1800，跳拍 0 |
| 心跳改值完成 p99 / max（ms） | 0.14 / 8.1 | 0.08 / 8.0 |
| 分配 / 次数 / GC 次数 / GC 停顿 | 75.6 GB / 0.98e9 / 473 / 109ms | 89.6 GB / 1.36e9 / 557 / 127ms |
| 短池开始的作业数 / 峰值等待 | 2,969,763 / 206 | 19,795,048 / 1261 |
| 嵌入 TCP 回路 p99 | 2.61ms | 1.51ms |

两种投递都零跳拍、零拒绝，业务 p99 同量级（12.1 对 11.8ms）。dispatch 每拍一个作业，短池作业数是 batch 的 6.7 倍，分配多 18%，分配次数多 38%。

batch 这一次的服务端尾部（max 31ms）高于 dispatch（9.1ms）。但两次开跑时负载不同（2.4 对 4.4），又是单样本，尾部差异不下结论。

报告里没有 CPU 占用数据。Linux 下的表现和历史上见过的 0.2s 停顿这次没有涉及，仍未解决。

## M-4：Sync 类型调度 periodic / on_change

每种跑 1 次，每次约 50s，夹具默认 200 tick、20Hz：

```sh
ROOST_PERF_LABEL=m4-sched-$s ROOST_PERF_COUNT=1 ROOST_SYNC_SCHEDULE=$s bash scripts/perf/sync-business.sh
```

| 场景 | 调度 | 计划→客户端 p50 / p99 / max（ms） | 服务端完成 p99 | flush p99 | tick 工作 p99 | 帧数 |
| --- | --- | --- | --- | --- | --- | --- |
| solo | periodic / on_change | 2.31/2.90/4.10 ／ 2.07/2.78/3.11 | 1.05 ／ 0.99 | 0.27 ／ 0.20 | 1.03 ／ 0.96 | 200 |
| hotspot32_sparse | periodic / on_change | 2.96/4.42/5.25 ／ 3.09/4.28/5.12 | 2.92 ／ 2.47 | 1.60 ／ 1.74 | 2.97 ／ 2.70 | 6400 |
| hotspot96_sparse | periodic / on_change | 6.34/9.92/12.53 ／ 6.38/10.52/12.57 | 9.01 ／ 8.80 | 8.31 ／ 7.81 | 9.66 ／ 9.46 | 19200 |
| hotspot96_busy | periodic / on_change | 12.57/16.70/19.98 ／ 12.79/17.00/20.76 | 14.63 ／ 15.11 | 7.15 ／ 7.24 | 14.86 ／ 15.68 | 19200 |
| spread128_busy | periodic / on_change | 12.07/14.75/17.27 ／ 12.56/15.07/16.41 | 12.81 ／ 13.36 | 4.20 ／ 3.64 | 13.23 ／ 13.70 | 25600 |

两种调度的帧数相同，`deadline_misses` 都是 0，同步字节也相同。

生产用的 on_change 接线和历史的 periodic 在五个场景里差异都在单样本噪声内，最大 p99 差 0.6ms，这次没有看到退步。只有 1 个样本，更细的差异判断不了。

## M-6：独立 Gate + self_sync 重档

跑 1 次，4 分钟：

```sh
ROOST_PERF_LABEL=m6-gate-selfsync ROOST_PERF_COUNT=1 ROOST_PERF_CPU=0 ROOST_NEST_GAME_GATE=1 ROOST_NEST_GAME_SELF_SYNC=1 ROOST_NEST_GAME_PLAYERS=1000 ROOST_NEST_GAME_ENTITIES=10000 ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 ROOST_NEST_GAME_SHORT_WORKERS=8 ROOST_NEST_GAME_IO_WORKERS=8 ROOST_NEST_GAME_SHORT_QUEUE=65536 ROOST_NEST_GAME_DURATION=4m bash scripts/perf/nest-game.sh
```

NATS 用 `~/.roost-it` 共享隔离环境。夹具每次用唯一的 Gate 命名空间 `roost.gate.load.n<纳秒>`。

```
heartbeat_driver=ticker messages=9999.9/s heartbeat=9999.9/s changes=200.0/s p99=20.060/10.690ms server_p99=11.800/0.830ms counts=true values=true latency=true
--- PASS: TestNestGameLoad (240.42s)
```

- 业务 2,400,000 / 2,400,000，拒绝 0。业务完成 p50 / p99 / max 6.69 / 20.06 / 433.8ms，服务端 p99 11.8ms。Gate 往返（采样 150,000）p50 / p99 / max 1.91 / 16.95 / 279.7ms。
- self_sync（`self:on_change`）：帧 27,400，值核对通过。计划→客户端 p50 / p99 / max 8.01 / 27.92 / 388.5ms，提交→客户端 p99 7.8ms；在线 1000。
- 短池峰值等待 657，最长等 worker 65.4ms。GC 1559 次，停顿合计 269ms。

独立 Gate 叠加 self_sync，在 1000 人、1 万实体、每人 10 条/秒下，4 分钟内计数与值一致，没有拒绝。尾部偶发 0.3～0.4s 的 max，原因没有拆。只跑了一次 4 分钟，15 分钟稳态没有测。

## M-7：出站驻留预算，健康 1000 + 停读 50

rate 20 与 100 各跑 1 次：

```sh
ROOST_TCP_BUDGET_DRILL=1 DRILL_HEALTHY=1000 DRILL_STALLED=50 DRILL_FRAME_BYTES=4096 DRILL_RATE=$r DRILL_SECONDS=80 DRILL_OUT=... go test -run TestOutboundBudgetDrill -count=1 -timeout 10m -v ./infra/network/gateway/
```

`DRILL_SECONDS=120` 两档当时都失败，结果作废：`healthy player 1 lost its connection during the drill`。原因在夹具：健康客户端只读不发，120 秒超过了 TCP 缺省 `IdleTimeout` 90s，被服务端按空闲关掉。健康帧数 1,799,676 ≈ 1000×20×90，正好停在 90 秒。这和预算无关，所以改用 80s 重跑。后来夹具给健康端加了心跳，120s 的结果见上面的 [M-7 复测](#m-7-复测)。

80s 有效档：

| rate（轮/秒） | 健康帧收到 / 应收 | 驻留峰值 | 预算拒绝 | 溢出关闭 | 写期限关闭 | 推给已关 / 不存在 |
| --- | --- | --- | --- | --- | --- | --- |
| 20 | 1,599,091 / 1,600,000 | 36,954,544 B（35.2 MiB，预算 256 MiB 的 14%） | 0 | 0 | 50（`write_timeout` 5s） | 63,450 |
| 100 | 7,999,547 / 8,000,000 | 105,415,232 B（100.5 MiB，39%） | 0 | 0 | 50 | 366,837 |

每帧 4 KiB、50 条停读连接时，缺省 256 MiB 预算在 20 / 100 轮每秒下都没被占满。停读连接全部在 5s 写期限到期后关闭。健康连接收帧缺口 < 0.06%，推测是结束时还在途，没有核对。

100 轮/秒时峰值已到预算的 39%。更大的帧、更多停读连接或更长的写期限下预算是否够用，没有测。

## M-8：Interest ApplySync 16 视野诊断构建

这是诊断构建：只把 `framework/sync/entitysync/policy/interest.go` 的 `SyncApplyMaxExtraViews` 从 8 改为 16。sync / async 各跑 1 次，用同一份诊断源码，每次 200 个测量 tick，约 10s：

```sh
ROOST_PERF_LABEL=m8-v16-$apply ROOST_PERF_COUNT=1 bash scripts/perf/sync-aoi.sh -players=1000 -entities=10000 -hz=20 -dirty=1 -visible=50 -views-per-player=16 -apply-mode=$apply
```

两次都以 `50ms latency gate failed; reports retained` 退出 1。这是夹具的 50ms 门槛，16 视野本来就超（历史 P99 126ms），报告照常保留。

| 指标 | ApplySync | ApplyAsync |
| --- | --- | --- |
| 帧数（满额 199,000） | 196,386 | 199,000 |
| 改值→客户端 p50 / p99 / max（ms） | 51.8 / 120.7 / 150.4 | 52.8 / 116.5 / 156.2 |
| 计划→客户端 p99（ms） | 124.4 | 123.5 |
| `log_backlog_per_tick`（server.json） | 200 个样本中 46 个非零；p50 0、p95 71、p99 110、max 120 条，均值 10.3 | 不适用（只有同步模式有这项） |
| 政策阶段 `policy_duration` p50 / p95 / p99（ms） | 19.5 / 31.7 / 59.4 | 7.0 / 15.5 / 23.7 |
| `budget_stop.total` | 44 | — |
| `settle_delay` p99（ms） | 24.3 | 79.9 |
| 服务端每 tick 工作 p99 | 1.78ms | 2.21ms |

`server.json` 原文：

```
log_backlog_per_tick {"entries": {"max": 120, "mean": 10.275, "min": 0, "p50": 0, "p95": 71, "p99": 110}, "nonzero_ticks": 46, "samples": 200}
```

16 视野 ApplySync 运行中确实有日志积压：约四分之一的 tick 非零，最多 120 条，运行末为 0。政策阶段 p95 31.7ms 已超过 20Hz 的半周期 25ms，帧数少约 1.3%（196,386 / 199,000）。

ApplyAsync 帧数满额、政策阶段短，但从事实到结算的延迟更长（settle_delay p99 79.9ms）。

结果和 2026-10-22 测得的 16 视野 ApplySync 同一量级：当时 P99 126～128ms，政策阶段 p95 29.7～38.1ms，帧 194,991～197,000。16 视野仍超周期，所以缺省上限保持 8。

## M-10：独立 Gate 追帧慢链路

跑 1 次。NATS / toxiproxy 用共享隔离环境，用例自己建、自己删代理。单位是十进制 kB/s。

```sh
LS_DRILL_FRAMES=3000 LS_DRILL_RATES=256,64 go test -tags integration -run TestRealGateLockstepCatchupOverASlowLinkDrill -count=1 -timeout 20m -v ./wiring/gate/
```

```
rate 256 KB/s: backlog 3000 frames, client read 1386849 B over 3308 frames (419 B/frame); server catch-up done 3.235s (client had 791122 B); client at head 5.268s; expected backlog/(rate-live) 5.167s; ratio 1.02; Tick errors 0 (last <nil>); closed by Gate false; live after head true; client next 3309 head 3308
metric player_tcp_write_deadline_total: [] -> []
rate 64 KB/s: backlog 3000 frames, client read 160805 B over 3069 frames (52 B/frame); server catch-up done 2.302s (client had 133983 B); client at head 0s; expected backlog/(rate-live) 2.518s; ratio 0.00; Tick errors 0 (last <nil>); closed by Gate true; live after head false; client next 385 head 3069
metric player_tcp_write_deadline_total: [] -> [map[deadline:send_budget]=1]
catch-up over the Gate did not return to live: closed true, at head after 0s, live afterwards false
--- PASS: TestRealGateLockstepCatchupOverASlowLinkDrill/rate256KBps (10.80s)
--- FAIL: TestRealGateLockstepCatchupOverASlowLinkDrill/rate64KBps (2.82s)
```

256 kB/s 下，3000 帧积压用 5.27s 追到最新帧（预期 5.17s，比值 1.02），随后回到实时，没有写期限关闭。

64 kB/s 下，服务端约 2.3s 就把追帧写完，客户端那时只收到 134 KB。Gate 写 socket 时**单帧发送预算**（`send_budget`，缺省 ≤ `outbound.send_timeout` 250ms）到期，连接被断开，客户端停在第 385 帧。这次断开计在 `deadline="send_budget"` 下，而不是 `write_timeout`。

这是独立 Gate 现有的行为：Gate 没有写出回执，发送节奏不随链路放慢。64 kB/s 档的 FAIL 是测量结果。这个用例是演练，不进回归。

## M-11：effect 消费者对联盟 Join RPC 的影响

在私有 mirror-local（偏移 30000，用完 clean）上跑，每种 1 轮：

```sh
ALLIANCE_E2E_PERF=1 ALLIANCE_E2E_RETRY=1 ALLIANCE_E2E_EFFECT_WORKERS=$w ALLIANCE_E2E_RUN='^TestAllianceE2EJoinRetryableSources$' bash scripts/test-alliance-e2e.sh
```

每次脚本内部分 3 段，每段约 15s：256 并发新玩家 Join，写额度 512，有限重试。

```
PERF retry-sources remote_entity.max_concurrent_writes=512 effect_consumer.workers=16 retry=true
PERF retry-sources round=1 conc=256 seconds=15.4 ok=11625 (754.8/s) rejected=0 retryable=0 unknown=0
PERF retry-sources round=2 conc=256 seconds=15.5 ok=9013 (581.3/s) rejected=0 retryable=0 unknown=0
PERF retry-sources round=3 conc=256 seconds=15.6 ok=7526 (483.5/s) rejected=0 retryable=0 unknown=0
PERF retry-sources remote_entity.max_concurrent_writes=512 effect_consumer.workers=1 retry=true
PERF retry-sources round=1 conc=256 seconds=15.2 ok=11057 (725.7/s) rejected=0 retryable=0 unknown=0
PERF retry-sources round=2 conc=256 seconds=15.6 ok=8989 (577.7/s) rejected=0 retryable=0 unknown=0
PERF retry-sources round=3 conc=256 seconds=15.5 ok=7432 (479.3/s) rejected=0 retryable=0 unknown=0
```

每段的 `logical` 与 ok 相等，`retry_exhausted=0`。

effect workers 16 与 1 的 Join 吞吐差 1～4%（755 / 726、581 / 578、484 / 479），在单样本噪声内。两种设置都没有 retryable / unknown，和此前“额度 512 三轮为 0”的结果一致。本机这个负载下没有看到 effect 消费者抢 RPC 容量。目标硬件上没有测。

两种设置下吞吐都随段递减，约 −36%。原因没有拆。推测和联盟成员 / 文档随加入增长有关，尚未确认。

## M-12：game-demo 100 / 200 人同秒

只做同秒两档，没有做爬坡。每档用全新的私有 mirror（`demo-robot.sh` 自己起、自己清）和全新生成的工程（唯一工程前缀 `dmr<6 位十六进制>`），单 IP 上限 512：

```sh
DEMO_ROBOT_MIRROR_OFFSET=21000 DEMO_ROBOT_COUNT=$n DEMO_ROBOT_MODE=burst DEMO_ROBOT_OUT=<新目录> bash scripts/perf/demo-robot.sh   # n = 100，然后 200
```

第一次用缺省偏移 37000 时两档都没起来：私有 Mongo 端口 64119 正被共享环境 mongod 副本间连接的本地临时端口占着（`port 64119 unavailable`）。改用偏移 21000 后 100 人档正常。200 人档紧接着起时，上一档私有 Mongo 的端口 48118 还没释放，隔 30 秒重跑就正常了。这几次失败没有计入结果。

| 档 | 成功 / 人数 | 整场景 p50 / p95 | 除 saga 组 p95（门槛 16s） | saga 组 p95 | 失败步骤 | 日志：gift / alliance saga still，saga 仍未知 / 等待 | `nest: sync timeout`（含 World 热点三类） | 起跑前负载 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 100 同秒 | **96 / 100** | 21.5s / 25.3s | 6.48s（通过） | 21.3s | 4 个，都在第 20 步 `gift_status` 轮询 | 4 / 0，8 | **0** | 4.65 |
| 200 同秒 | **182 / 200** | 39.0s / 44.5s | 8.85s（通过） | 38.8s | 18 个：第 20 步 `gift_status` 14、第 34 步 `alliance_op_status` 4 | 14 / 4，22 | **0** | 1.91 |

`summary.json` 原文：

```
100: final_error "threshold violated: error_rate = 0.04 > max 0 (100 samples)"  stats success 96 failure 4  logged_occurrences {"gift_saga_still": 4, "alliance_saga_still": 0, "saga_unknown_or_waiting": 8, "nest_sync_timeout": 0, ...}
200: final_error "threshold violated: error_rate = 0.09 > max 0 (200 samples)"  stats success 182 failure 18  logged_occurrences {"gift_saga_still": 14, "alliance_saga_still": 4, "saga_unknown_or_waiting": 22, "nest_sync_timeout": 0, "world_stats_sync_timeout": 0, "world_record_enter_sync_timeout": 0, "player_world_add_exp_sync_timeout": 0}
```

200 人档平均最慢的几步（ms）：

| 步骤 | 平均 | p95 | 失败 |
| --- | --- | --- | --- |
| 第 30 步 alliance_op_status | 9066 | 12913 | — |
| 第 34 步 alliance_op_status | 8584 | 11847 | 4 |
| 第 20 步 gift_status | 7315 | 14075 | 14 |
| 第 15 步 gift_status | 3461 | 7700 | — |

其后才是 mailbox_list 1813、battle 1339。

结果：

- 这是 World 上的写改为 `pipelined completion=async` 之后第一次重测 200 人同秒档。World 热点上的 `nest: sync timeout` 为 0（改前基线 105 次），成功从 86 / 200 升到 182 / 200。失败整体移到了 saga 状态轮询（赠礼 14、联盟 4），没有出现在 add_exp，和改前诊断的预测一致。
- 100 人档 96 / 100，4 个失败都是赠礼 saga 状态轮询用尽次数。改前同口径是 100 / 100。这次是单样本，差异原因尚未确认。
- 两档的门槛失败都只来自错误率，也就是 saga 组的失败。除去 saga 组，场景 p95 都在 16s 门槛内；saga 组 p95 是 21s / 39s。200 人同秒档能否通过，取决于 saga 并发怎么定。
- 日志次数是出现次数，不是未完成的 saga 数，说明见 [demo-robot 的 README](../../../../scripts/testdata/demo-robot/README.md)。
- 这次没有开 `DEMO_ROBOT_TRACE_GIFTS`，失败的赠礼 / 联盟 saga 最终状态没有核对。
- 每档都是新环境，不存在“上一轮的 saga 积压被继承”的条件，所以这次验证不了那条推断。

## M-13：全服邮件账本在上界附近的成本

```sh
REDIS_ADDR=<addr> go test -tags integration ./service/mail -run '^$' -bench BroadcastLedgerAtCapacity -benchtime 2000x -count 3
```

在三处 Redis 上跑：共享隔离环境单机 17379、私有 mirror-local（偏移 30000）单机 46379、同一 mirror 的 3 主 3 从 Cluster 47400～47405（AOF 开）。

当时 publish 子项在 2000x 下失败：`mail: broadcast ledger is full: 1000 unexpired broadcasts, limit 1000`。原因在基准本身。预填的第 k 封在 base+k+1 过期，第 i 次发布的新邮件在 now+1001 过期，从第 1000 次起就回收不出位置，所以 publish 子项最多只能跑 1000 次。这和 1x 功能探针通过并不矛盾。这次 publish 改用 `-benchtime 1000x`，其他子项用 2000x，基准代码没改。这是夹具缺陷，邮件服务本身没问题；修复后的 2000x 结果见上面的 [M-13 复测](#m-13-复测)。

| 子项（ns/op，3 次） | 共享单机 17379 | 私有单机 46379 | 私有 Cluster |
| --- | --- | --- | --- |
| publish（1000x） | 2.73M / 2.75M / 2.80M | 1.08M / 1.08M / 1.09M | 1.25M / 1.26M / 1.22M |
| revoke | 2.96M / 3.23M / 3.37M | 1.17M / 1.19M / 1.19M | 1.31M / 1.35M / 1.31M |
| snapshot-hinted | 30.4k / 22.6k / 23.5k | 18.7k / 16.8k / 17.0k | 26.6k / 22.1k / 21.1k |
| snapshot-reload | 733k / 720k / 749k | 438k / 436k / 438k | 475k / 453k / 462k |

每次发布 / 撤回约分配 1.4～1.6 MB、2100 次，因为要整份读写 JSON。重载约 320 KB、2035 次。

- 账本满 1000 条时，同一套私有环境里 Cluster 比单机慢约 6～15%（发布 1.24 对 1.08ms）。
- 读路径的常见情况（版本没变）每次约 17～27µs。
- 共享单机 17379 慢 2～3 倍。这个实例同时承载其他数据，原因没有单独查，所以不拿它比较单机与 Cluster。
- 按这个结果推算，单个 mail 进程上发布 / 撤回的串行上界约 800～900 次/秒。没有测并发。

## M-14：CellWorld demo / game 尺度

每种跑 1 次：

```sh
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_SCALE=$scale ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
```

配置是 4 Cell，每格约 2500 Real，1000 玩家，20Hz。两次都 PASS。

用例检查三件事：witness 有样本、witness p99 ≤ 50ms、Base 没有新增 replica gap。它**不检查 region beat ≤ 50ms**，所以测试通过时每格未必达到 20Hz。

| 指标 | demo（cell 7500 / ghost 900 / view 800 / 主视野 64） | game（cell 12800 / ghost 7000 / view 6800 / 主视野 128） |
| --- | --- | --- |
| witness 可见数 p50 / p99 | 64 / 64 | 128 / 128 |
| Base CPU | 122.7% 一核 | 104.3% |
| witness 延迟 p50 / p99 / max | 1.45 / 8.13 / 18.4ms | 4.50 / 19.67 / 98.6ms |
| 每格 Ghost 数 | 601～679 | 3435～3606 |
| 每格 CPU | 108～113% | 158～163% |
| 每格 region beat p50 / p99 | 3.9～5.6 / 6.4～12.0ms | **95.9～115.8 / 126～140ms** |
| ghost 延迟 p50 / p99 | 0.16～0.18 / 4.0～6.7ms | **61.8～70.5 / 149～164ms** |
| handoff p50 / p99 | 1.8～3.1 / 9.3～16.7ms | **192.6～215.2 / 332～384ms** |
| 重传 / outbox 丢弃 / 冲突 | 0 / 0 / 0 | 204～236 / 0 / 0 |
| 合并（coalesced） | 0 | 76k～118k |
| 出站每格 | 约 4000 msg/s、5.6～6.6 MB/s | 628～886 msg/s、15.3～18.0 MB/s |

game 尺度一格的原始输出：

```
cell (1,0): reals 2545 ghosts 3510 | CPU 160.2% of one core | region beat p50 115.82ms p99 140.42ms max 227.16ms | out 628 msg/s 18012 KB/s, in 1243 msg/s 2727 KB/s | ghost latency p50 70.45ms p99 158.99ms (n=39591) | handoffs 199 (p50 193.65ms p99 331.57ms), rejected 0 aborted 0 retransmits 226 | outbox drops 0 dispatch errors 0 conflicts 0
```

demo 尺度下各项都远低于 50ms 周期。

game 尺度（ghost_band 7000、view 6800）每格 Ghost 约是 demo 的 5.5 倍。**每格 region beat 中位数 96～116ms，是 20Hz 周期 50ms 的两倍多。** ghost / handoff 延迟随之升到 0.15～0.38s，出现 200 多次重传和大量状态合并。没有丢弃和冲突，计数仍正确。

也就是说，本机这个负载下（每格约 2500 Real + 3500 Ghost、5% 移动），game 尺度的 4 Cell 跟不上 20Hz。这次没开 profile，没有拆出 region beat 的哪一段随 Ghost 数变慢，根因尚未确认；后来的 profile 见上面的 [M-14 复测](#m-14-复测)。game 尺度开跑时 1 分钟负载 10.0（上一段 demo 的尾巴加上本身），也会放大结果。

## M-16：Block AOI 集中布局 observed 0 / 4

这一节记录 M-16 早期的几次运行。1000 人集中布局一开始跑不起来，原因在压测夹具的读期限；修好夹具后，1000 人 c0 和 400 人 c4 都能跑完并通过终值核对，只是延迟超过门槛。1000 人 c4 在负载结束后收敛极慢，栈采样和代码阅读指向大量超额暂缓的订阅拖慢了每次 flush。框架修复后的结果见上文的 [M-16 复测](#m-16-复测)。

每档跑 1 次。原始数据没有随仓库发布。

### 首次运行：1000 人开场失败

参数：1000 人、集中布局、独立 Gate + 场景 Sync，c0 / c4 两档，时长 4min（计划口径是 10min）。两档都在开场约 8 秒失败：

```
first gate client failure at 2026-11-22T08:16:09.331174+08:00: read tcp 127.0.0.1:49321->127.0.0.1:49320: i/o timeout
load_test.go:613: Sync mismatch: client=0 want count=50 got=0 missing=[2824(subscribed=true) 3848(subscribed=true) ...]
load_test.go:613: Sync diagnostic frames=0 updates=0 first-client=map[]
--- FAIL: TestNestGameLoad (7.91s)
```

缩小范围的两次对照，都是 30s：

- 同参数改成 spread 布局，通过。
- 集中布局改成 400 人，通过。

所以失败只出现在“1000 人 + 集中布局 + Gate”这个组合。

当时的夹具 `tcp_clients_test.go` 在握手时给连接设 5 秒期限（`SetDeadline`），之后只在发请求时刷新，读协程沿用同一个期限。第一个客户端正好在监听启动后约 5 秒失败（08:16:04 → 08:16:09.33），之前一帧都没收到。推断是 1000 人集中布局下开场（全部连上加首轮全量）超过 5 秒，第一条连接的读期限先到，读协程退出。这次没有拆开场各段耗时，这个推断在下面修夹具后得到确认。

### 400 人两档

改用 400 人重跑两档，其余参数不变，时长 4min：

| 档 | 结果 | 关键数字 |
| --- | --- | --- |
| c0（observed 0） | PASS | 业务 960,000 / 960,000，业务 p99 12.08ms、服务端 p99 2.00ms；Gate 往返 p99 3.56ms；Sync 帧 428,330，VisibleMax 50，值核对通过；改值→客户端 p99 23.5ms |
| c4（observed 4） | FAIL（负载跑满 4 分钟后收尾核对失败） | `Sync mismatch: client=0 want count=376 got=100`，缺的对象都是 `subscribed=true`；运行期间每约 10 秒一条 `entitysync: a session is over its object limit ... limit=100 held=100 deferred=1`（共 21 条）；Sync 帧 1,024,788 |

c4 的原始输出：

```
first gate client failure at 2026-11-22T08:29:52.94208+08:00: read tcp 127.0.0.1:53558->127.0.0.1:53550: i/o timeout
sync_load_test.go:421: Sync mismatch: client=0 want count=376 got=100 missing=[43784(subscribed=true) 44808(subscribed=true) ...]
WARN entitysync: a session is over its object limit; the extra objects are not synced to it until there is room (the session stays open). ... session=71 namespace=* limit=100 held=100 deferred=1 evicted=0 pinned_blocked=0
```

c4 失败的原因在核对口径，不在 Sync：

- 集中布局下，每次改值额外覆盖 4 个块。夹具的期望集合取 `Interest.Seen`，包含距离、块覆盖和 self 全部来源，共 376 个。
- 会话对象上限是 100。框架的既定行为是超出的对象暂缓、会话不关，所以客户端最多持有 100 个，按 376 个核对必然不等。
- 块覆盖来源不占 `MaxVisible`。把主视野收紧到 0，也腾不出 276 个位置。
- 负载结束约 5 秒后客户端读期限到期（同上一节的夹具问题），收尾核对时读协程已经退出。

observed 4 下是否还有 `fa936c0d` 修过的那种“缺 1 个对象”的值不收敛，这次判定不了，因为期望集合本身超出了会话上限。1000 人档要先解决 5 秒读期限。

### 修夹具

夹具改了三处，都在 `codegen/internal/entity/testdata/nestgame`，只影响压测，不改框架：

1. 读写期限分开（`tcp_clients_test.go`）。握手后清掉整体期限。读协程每次读之前自己续 60s（`loadReadIdle`），写只在发请求时设 5s。改之前读沿用写侧刷新的期限，1000 条连接逐个建好要超过 5s，第一条在负载开始前就读超时。这就是“开场约 8 秒失败”的原因，修后确认。
2. 终值核对按会话上限（当时在 `sync_load_test.go` 的 `clientMismatch`，现在是 `settle_test.go` 的 `checkClient`）。应见集合不超过会话对象上限（`frame.DefaultLimits().MaxObjects`，为 100）时，仍要求两边集合与值完全一致。超过时，要求客户端恰好持有 100 个、每个都在应见集合里、值与 DAO 一致。暂缓哪几个由框架决定，不核对。
3. 收敛上限可配。环境变量 `ROOST_NEST_GAME_SETTLE`，缺省 10s，即原来的硬编码值。报告里新增 `SyncReport.SettleMS`。

### 修夹具后重跑

负载 1～3.8，每档 1 次：

| 档 | 时长 | 结果 | 关键数字 |
| --- | --- | --- | --- |
| 1000 人 c0 | 30s | 功能通过；只因延迟门槛判失败 | 业务 300,000 / 300,000、拒绝 0；Gate 往返 p99 9.48ms；VisibleMax 50；提交→客户端 p99 51.83ms（门槛 50ms） |
| 400 人 c4 | 60s | 终值核对通过；只因延迟门槛判失败 | 业务 240,000 / 240,000、拒绝 0；每个客户端恰好 100 个对象，收敛 0.32s；提交→客户端 p99 93.07ms |
| 1000 人 c4 | 30s，收敛上限 10s～300s | **负载结束后收敛极慢，被客户端 60s 读静默中止** | 见下一节 |

1000 人 c4 收尾时的报错是收尾 Flush 跑到一半 ctx 到期。它不是阻塞在 `PushBound`，独立 Gate 出站也没有卡住。

### 1000 人 c4 收敛慢的原因

卡住时用 `-test.timeout` 触发 panic 抓了 goroutine 栈：

- 没有任何 goroutine 停在 `PushBound`。
- Manager 的 flush 在 `deferUnselectedSnapshotsLocked` 上处于 runnable，正在跑 CPU。
- 测试主协程在核对循环里逐个算 `Interest.Seen`。

所以不是死锁。

夹具每 10s 打一行 `Sync settling`，记录 Manager 健康计数、累计帧数、未收敛客户端数与缺口：

| 负载结束后 | 未收敛客户端 | 缺对象总数 | 累计帧 | 订阅总数 | 超额暂缓（over_limit_waiting） | pending |
| --- | --- | --- | --- | --- | --- | --- |
| 10s | 398 | 7553 | 18,428 | 963,030 | 168,195 | 1257 |
| 34s | 280 | 2154 | 18,527 | 962,886 | 279,210 | 1252 |
| 52s | 151 | 1145 | 18,740 | 961,649 | 360,255 | 1043 |
| ~60s（某客户端 60s 没收到包，读期限到期中止） | 56 | 192 | 18,804 | 961,649 | 422,078 | 1043 |

表里的数字说明系统在收敛，只是极慢：1000 个会话合计每秒只出约 6 帧。

成因如下：

- 集中布局下 4 个覆盖块盖住几乎整个对象群。每个会话应见约 940 个，会话上限是 100，约 96 万个订阅里大部分转成了超额暂缓。
- 块覆盖没有距离，Interest 不收紧它。这是 `interest_over_limit.go` 的既定行为：无距离来源本身超过会话上限时，剩下的留在 Manager 的暂缓里。
- 暂缓的订阅不参与捕获，但每次 flush 仍按 subject 逐个扫描全部订阅者（`deferUnselectedSnapshotsLocked` 等）。flush 成本随暂缓数增长，帧率塌下去，轮不到的会话一分钟收不到包。

这个归因来自栈采样和代码阅读，没有开 CPU profile 量化各段占比。

这不是正确性问题：没有死锁，没有错值，最终会补齐。它是无距离来源超过会话上限时的成本问题。这个配置本身违反了 Warn 日志里“政策上限要在会话上限之内”的要求，框架按设计降级，但降级的代价随暂缓订阅数线性增长，没有上界。`capture`、`collectProfilesLocked`、`deferUnselectedSnapshotsLocked` 在测量时就已经跳过暂缓的订阅，只是仍要逐个遍历到它们，见 [Sync 实现说明](../../../framework/impl/04-sync.md) 里“暂缓的订阅”一节。这次测量没有改 flush 的扫描方式。

## M-17：生成工程持久写入四档

这一项测生成工程在四种持久写入配置下的吞吐和往返延迟。本机 strict 50 个玩家约 890 次/s；pipelined 在同一实体上退化到每次 fsync 一条、104 次/s。数字来自单进程夹具，只能用于同机对照。

### 测法

每档跑 1 次，时长 120s（计划口径是 5min），50 连接。Mongo 用共享隔离环境，脚本要求 `ROOST_DATAENGINE_IT_MONGO_URI` 指向一个隔离的 Mongo 副本集，每档用一个唯一库 `roost_generated_tcp_*`，测试正常结束时会删掉这个库。

```sh
ROOST_GENERATED_TCP_SECONDS=120 ROOST_GENERATED_TCP_OUTPUT=<新目录> DURABILITY=strict SELF_SYNC=0 bash scripts/perf/generated-tcp.sh
#   strict + SELF_SYNC=1；DURABILITY=pipelined OPEN_LOOP_RATE=1500；DURABILITY=pipelined ENTITY_MODE=shared
```

四档对应的环境变量：

| 档 | 环境变量 |
| --- | --- |
| strict，50 个玩家 | `DURABILITY=strict SELF_SYNC=0` |
| strict + self_sync | `DURABILITY=strict SELF_SYNC=1` |
| pipelined 开环 1500/s | `DURABILITY=pipelined OPEN_LOOP_RATE=1500` |
| pipelined，同一玩家 50 会话 | `DURABILITY=pipelined ENTITY_MODE=shared` |

每档的输出目录里有 `report.json`、`test.log`、`env.txt`。

### 结果

| 档 | 确认 / 提供 | 吞吐 | AddGold 往返 p50 / p95 / p99 / max（ms） | WAL 记录 / fsync（每次 fsync 的记录数） | 其他 |
| --- | --- | --- | --- | --- | --- |
| strict，50 个玩家 | 106,944 / 106,944 | 890.8 次/s | 61.7 / 73.4 / 80.0 / 115.2 | 106,944 / 16,622（6.4） | 冷读 Gold 一致，WAL 未确认 0 |
| strict + self_sync | 107,491 / 107,491 | 895.3 次/s | 61.7 / 73.4 / 80.0 / 101.1 | 107,491 / 17,248（6.2） | self_sync 包 107,541 |
| pipelined 开环 1500/s | 116,914 / 180,000（丢 63,086，35%） | 973.2 次/s | 52.0 / 67.3 / 73.4 / 98.5 | 116,914 / 15,612（7.5） | 到达→答复 p50 142.9ms、p99 202.4ms；客户端队列 p50 94.9ms |
| pipelined，同一玩家 50 会话 | 12,540 / 12,540 | 104.1 次/s | 488.5 / 532.4 / 580.3 / 595.0 | 12,540 / 12,540（1.0） | — |

四档都 PASS：错误 0，冷读一致，投影追平 30～55ms。

### 读法

- 本机（macOS `F_FULLFSYNC`）strict 50 个玩家约 890 次/s，每次 fsync 合并约 6 条，往返 p50 约 62ms。self_sync 不改变吞吐和延迟。
- pipelined 开环 1500/s 超过了本机这条链路的处理能力。只接下约 973 次/s，35% 的到达因队列满或错过时隙被丢，到达→答复 p99 0.2s。夹具对丢弃明确计数，不重试。
- 同一实体上 pipelined 每次 fsync 只有 1 条，吞吐 104 次/s，往返 p50 0.49s。同一实体的后继要等前一条（含持久）结束。这和 M-15（见 [登录突发测量](../login-burst-20261115/README.md)）记录的“pipelined 第一阶段仍按实体排队”是同一机制，不是新问题。

## 限制

### 测量口径

- 本报告每档基本只有 1 个样本，又跑在有常驻进程和 swap 占用的开发机上。数字只能做同机同时段对照，不能当容量保证。
- M-17 的数字来自单进程夹具（客户端与服务模块同进程），不能直接换算成独立 Gate、跨机或目标部署的容量。

### Sync 与 Interest

- ApplySync 下每个玩家主视野之外最多 8 个额外视野（常量 `SyncApplyMaxExtraViews`），配置更多会在构造时返回 `ErrInterestConfig`。诊断构建提到 16 时政策阶段 p95 已超过半周期，需要更多视野时改用 `policy.ApplyAsync`。
- M-16 c4（1000 人、集中布局、4 个额外覆盖块）全员终验能通过，但提交→客户端延迟绝大部分超过 50ms，这一档的 Sync 时延还不达标。
- 块覆盖这类无距离来源超过会话对象上限（缺省 100）时，超出的对象只会暂缓，客户端最多持有 100 个，会话不关。把政策上限配在会话上限之内。
- 暂缓的订阅不参与捕获，但 flush 仍按 subject 遍历全部订阅者，暂缓订阅越多每次 flush 越慢。[M-16](#m-16block-aoi-集中布局-observed-0--4) 一节里 1000 人 c4 的收敛数据测于框架修复之前，修复后的结果见 [M-16 复测](#m-16-复测)。

### 其他容量与时延

- CellWorld game 尺度（每格约 2500 Real + 3500 Ghost）在这台机器上 region beat 跟不上 20Hz。要上这个尺度，先按自己的负载实测。
- 独立 Gate 没有写出回执，慢链路上追帧会被单帧发送预算（`send_budget`）断开。64 kB/s 时客户端停在追帧中途，断开计入 `player_tcp_write_deadline_total{deadline="send_budget"}`。
- demo-robot 200 人同秒档错误率仍超限，失败集中在 saga 状态轮询。能否通过取决于 saga 并发的设置。
- pipelined 在同一实体上仍按实体排队，每次 fsync 只有一条记录。同一玩家多会话并发写时吞吐只有约 104 次/s。

### 压测夹具

- `TestCellWorldMeasure` 不检查 region beat ≤ 50ms，用例 PASS 时每格未必达到 20Hz，要看输出里的 region beat。
- nest-game 压测的终值核对在应见集合超过会话上限时，只核对“恰好 100 个、都在应见集合里、值与 DAO 一致”，不核对框架暂缓了哪几个。
- `scripts/perf/generated-tcp.sh` 开环压测超过链路处理能力时，夹具会丢弃到达的请求并计数，不重试。看吞吐时要同时看“确认 / 提供”。
- 用 `scripts/perf/demo-robot.sh` 时，缺省偏移 37000 的私有 Mongo 端口可能被本机临时端口占用；连跑两档时上一档的端口可能还没释放。换偏移或隔 30 秒再跑。
