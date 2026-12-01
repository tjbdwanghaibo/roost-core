# CellWorld 容量测量

这篇记录 CellWorld 在 4 个 Cell、1000 玩家加 9000 NPC（共 10000 个 Actor）下的延迟和资源测量，以及针对瓶颈做的几处优化。

结论：Witness P99 ≤ 50ms 的目标在这台开发机上没有稳定达到，千人 Robot 联合测量也没有通过。主要瓶颈在 Base 接收并解码全部 Cell 状态消息的那一段。优化之后，全量条目、Cell 出站字节和 Base 接收耗时都明显下降，但延迟随宿主机负载大幅波动，这些数字只能作同机前后对照，不能当作生产容量。

想在自己的机器上复测，直接跳到[复跑](#复跑)一节照抄命令。

## 测量时间与版本

所有数据都在同一台 macOS arm64 开发机上测得：10 核（4P + 6E），Go 1.27.3，GOMAXPROCS 没有强制限制。

| 测量组 | 代码版本 | 原始数据 |
| --- | --- | --- |
| 首轮容量与 Robot 联合测量 | 基线 `cd2493ec`，采样时是未提交的工作树，源码摘要见 `source-sha256.json` | [benchmarks/cellworld-production](benchmarks/cellworld-production/README.md) |
| 千人瓶颈排查（2026-11-14） | 基线 `067c14f7` | [benchmarks/cellworld-diagnosis-20261114](benchmarks/cellworld-diagnosis-20261114/README.md) |
| 合批、刷新相位与按缺口修复 | `62f88d7a` | 同上 |
| Base 按来源 Cell 分订阅（2026-11-14） | 修前 `1f618e1f` | [benchmarks/cellworld-d13c-20261114](benchmarks/cellworld-d13c-20261114/README.md) |

## 测量方法

### 核心多进程测量

`TestCellWorldMeasure` 起真实的多进程拓扑：

- 4 个 Cell、1000 玩家、每个 Cell 2250 NPC，共 10000 个 Actor。
- Actor 和 Region 都按 20Hz 推进。运动比例分 1% 和 5% 两档。
- Witness 上限 64，Base 再按 AOI 过滤一次。
- 真实 App 单实例，Redis 和 NATS 是私有实例。
- 持久提交与客户端传输用测试替身，但客户端确实经过 EntitySync 编解码。
- 玩家每 2 秒改一次方向。这比 Robot 每秒 10 条业务消息的负载轻。

### Robot 联合测量

Robot 测量走完整链路：正式生成工程、账号服务、玩家 TCP、PB 移动请求、Nest、EntitySync、文件 WAL 和私有 Mongo 副本集。

- 容量档预热后，客户端通过 `SceneView` 申请进入半径 150、离开半径 180。可见数量以客户端实际收到的为准。
- 每个玩家最多每秒 10 个请求，逐个等待响应。服务变慢时完成速率会跟着下降，所以目标输入率不等于完成 TPS。
- 静止玩家也会发送零速度意图。

### 延迟的口径

| 指标 | 量的是什么 |
| --- | --- |
| Robot `input_ack_p99_ms` | 请求的 ACK 延迟 |
| 核心测量的 Witness 延迟 | Cell 发送到 Base 接受 |

两者都不是完整的客户端状态交付延迟。要验证 50ms 状态同步，需要另做一次从提交时间戳到客户端应用的端到端测量。

### 采样

- 核心测量用有界水库，最多 200000 条样本，算 P50 和 P99。最大值覆盖整个测量窗口。
- Robot 延迟保留最近 100000 条。
- 失败的样本也会记录。
- 压测时不同时跑 race、编译或索引任务。

## 首轮容量结果

### 容量失败记录

下面四组是在同一台机器、不同宿主机负载下测的，不作严格的前后性能对比。

| 实现与负载 | Witness P50 / P99 / max | 观察 |
| --- | --- | --- |
| 每拍推进内容版本，100% 运动，60s | 1372.01 / 2102.17 / 2714.80ms | NATS 慢消费者；当时门禁缺失，进程退出成功不等于性能通过 |
| 每拍推进内容版本，5% 运动，30s | 45.41 / 318.17 / 364.88ms | 大量重复打包、NATS 丢包，失败 |
| 静止内容版本不变，续活尚未修复，5%，60s | 6.47 / 119.56 / 186.85ms | 镜像仅剩 5759，样本有功能缺陷，不能当优化收益 |
| 补齐镜像续活，5%，60s | 1568.57 / 3539.23 / 3683.54ms | 缺口 4136，重进入场 356，失败；本机同时有另一个生成器测试与桌面工作负载 |

第三组的功能缺陷是：静止对象的内容版本不变后，Base 镜像在第 22 拍被删掉了，而对象其实还活着。修复后，同版本续活不标脏；停止续活后按 TTL 删除；旧版本、删除和关闭都不能让镜像复活。

### 固定配置

固定配置是 1000 玩家 + 9000 NPC、4 个 Cell、60s：

| 变化比例 | Witness P50 / P99 / max | Base CPU | 四个 Cell CPU | Cell 出站总量 |
| --- | --- | --- | --- | --- |
| 1% | 8.64 / 207.12 / 333.21ms | 140.5% | 112.1%～121.1% | 34195 KB/s |
| 5% | 449.80 / 1304.70 / 1387.59ms | 167.6% | 116.8%～124.9% | 35043 KB/s |

CPU 以一个核心为 100%。

- 两档都没有达到 Witness P99 ≤ 50ms。丢弃、解码缺口、调度错误和授权冲突都是零，但这不改变容量没通过的结论。
- Cell 区域拍 P99 约 63～85ms，出站最大排队年龄约 122～235ms。
- 5% 档里 Base 接受延迟超过了 Cell 出站排队。这说明还要拆开看接收解码和 Base 处理，不能只归因于宿主机负载。
- 250ms 的自包含恢复帧、每个观察者的成员列表和重复的状态展开仍有成本。这组测量没有靠延长恢复周期来换指标。

### Witness 批次解码微基准

16 个观察者共享 64 个实体、成员集合不变，同机交替 10 轮。复用不可变成员列表后：

| 指标 | 修前 | 修后 | 变化 |
| --- | --- | --- | --- |
| 时间 | 87.21µs/op | 46.95µs/op | −46.16% |
| 内存 | 192.7KiB/op | 138.7KiB/op | −28.04% |
| 分配 | 219 allocs/op | 53 allocs/op | −75.80% |

这是内部解码的优化，整个服务器的 TPS 不会因此按同样比例提升。原始数据在 `witness-decode-before.txt`、`witness-decode-after.txt` 和 `witness-decode-benchstat.txt`。

### Robot 千人：单 IP 连接上限

第一次千人 Robot 用的是开发配置 `max_connections_per_ip: 128`。所有 Robot 都从同一台主机连入，所以另外 872 条连接被正常拒绝。

剩下 128 人在 60s 里完成请求 76796 次，1254.23 次/s，ACK P99 4.50ms。这组数据只代表 128 人，不是千人容量。

复跑时只在私有容量配置里把单 IP 上限设成 Robot 数。其他条件保持不变：

- 生产默认的连接上限和协议不变。实体数和 20Hz 不变。
- Witness / Ghost 保留原来的 400 / 500。服务必须覆盖 Base 允许的最大离开半径 300，不能按这次客户端申请的 180 缩小。把它试配成 180 会被启动校验拒绝。

这两轮不作吞吐的前后对照。

### Robot 千人：修正连接上限之后

修正单 IP 上限后的联合复跑仍然失败。1000 个发起者里：

| 结果 | 人数 |
| --- | --- |
| 完成 | 81 |
| 账号 RPC 超时 | 306 |
| 入场连接关闭 | 125 |
| 连接阶段关闭 | 33 |
| 30s 分散预热超时 | 455 |

预热期间 CellWorld 侧的情况：

- Cell 出站最大排队 0.98 / 1.35s。
- 租约过期 27 次，Base 重入 334 次，复制缺口 2 次。

存活客户端合计 688.89 请求/s、ACK P99 89.34ms。多数客户端已经失败退出，这两个数不代表千人稳态吞吐。存活客户端的请求虽然零错误，整轮仍算失败。

客户端测量窗口里的资源：

| 进程 | 平均 CPU | 峰值 RSS |
| --- | --- | --- |
| Base | 79.62% | 454.17MiB |
| 两个 Cell | 226.29% / 243.32% | 370.95 / 349.38MiB |

这时多数客户端已经退出，这些资源数字不能当千人运行成本。服务计数的差值包含入场和预热；CPU 和 RSS 的窗口按 Robot 的时间戳截取。本机同时还有生成器测试和桌面活动，所以这里给不出隔离主机上的硬件容量结论。

### Robot 冒烟

20 人 × 10s，普通故障场景（不是 10000 Actor 的容量档）：

- 1999 次请求，零错误，实际 194.84 次/s，ACK P99 10.48ms。
- 同步 273 帧 / 38668 字节，可见数量均值 24.78。

故障矩阵和实现边界见 [CellWorld 契约](../../gameplay/cellworld/README.md)。所有测量都在固定拓扑上做，没有靠加队列、放宽断言或减少实体来让目标负载通过。

## 千人瓶颈排查

核心测量用 30s 窗口、5% 运动，加了临时的分段探针。探针代码没有提交。

这一节的 Witness 延迟口径是：**从 Cell 发布（在 `publish` 里、编码之前打 SentAt）到 Base handler 开始**。它不含 Cell 区域拍和出站排队。

### 分段延迟

修复后，nice 0，GOMAXPROCS 缺省，一轮：

| 阶段 | p50 / p99 |
| --- | --- |
| Cell 区域拍（不在 Witness 口径内） | 4.8～6.3 / 10.3～10.8ms |
| Cell 出站排队 enqueue → take（不在口径内） | 1.9 / 16.3ms |
| Cell 编码（encodeReplica + msgpack） / Publish | 0.17 / 2.4ms；≈0 |
| Cell 发布 → Base 回调入口（含 NATS 与 Base 客户端待处理队列） | 1.2 / 27.0ms |
| Base 回调内解码（decodeMsg + decodeReplica） | 0.13 / 2.6ms |
| Base 回调入口 → handleBase 开始（Nest 排队） | 0.28 / 3.9ms |
| Witness（合计） | 1.8 / 28.8ms |

nats-server 自身 CPU 约 20～30%，服务端待发字节约 0。Cell 编码和 Publish 的耗时都很小。

**主导阶段是 Base 唯一的 NATS 订阅回调**。排查时的代码里它是 `node.go` 订阅处的 `Node.receive`；后面拆成按来源分订阅之后，回调换成了 `Node.receiveFrom`。

- 四个 Cell 的全部状态消息在一个 goroutine 里串行做 msgpack 解码和重建。数据量约 32～33MB/s，每拍成批到达。
- 回调的墙钟占用是 46～67%。同一个回调的 CPU 只占约 30%，其余是宿主机抢占。
- 占用超过约 65% 后排队不再收敛。同一代码、同一配置，Witness P99 有 29ms、47ms，也有 459ms、2037ms。P50 228ms 的那一轮重现了首轮 5% 档 P50 450ms 的失败形态。

### 成本来源

按影响从大到小：

1. 周期全量帧。在 `replication.go` 的 `encodeReplica` 里，观察者的成员表全量刷新时，`forceFull` 会把它的全部成员状态都发成全量。状态条目里全量占 85%：每个 Cell 30s 里约 130～164 万条全量，对 18～26 万条增量。1% 和 5% 两档的出站字节几乎相同，原因就在这里。

   做过一个实验开关：成员表全量刷新时不强制成员状态全量，各成员状态仍各自按 250ms 刷新全量。结果 Cell 出站从 8～10 降到 3.5～3.9MB/s，全量条目 −74%，Base 回调占用从 460 降到 292 / 237ms/s，Witness P99 14.4 / 9.8ms（GOMAXPROCS 缺省 / 4）。**这个开关违反了现行“整份视野自包含”的契约，会让 `TestPeriodicFullWitnessIsSelfContained` 失败，所以没有提交。**

2. Base 对每份视野重复展开。`decodeReplica` 给每个观察者重建 64 个 `EntityState`，`feedMirrors` 再逐个续活。千人档每秒约 128 万次。续活的锁争用已经修掉（见下一小节），重复展开本身还在。

3. 宿主机。五个 Go 进程各自 GOMAXPROCS=10，跑在 10 核（4P + 6E）上，测量期间 load average 12～19。
   - 测试负载约 5.5～6.5 核：4 个 Cell 共约 4.2 核，Base 1.1～1.7 核，nats-server 0.25 核。再加上常驻的约 1～1.5 核，已经接近饱和。
   - 从 zsh 后台启动的进程还会被 nice 5。
   - 按 CPU 时间算：Cell 约 21µs / Actor / 拍，其中约四分之一是 Go 调度器空转；Base 约 55～66µs / 份 Witness，约 1µs / 视野对象。

   本机能复现失败形态，但同一代码在本机时过时不过，**给不出千人 50ms 是否达标的结论**。

### 已修复的两处热点

两处修复都不改变行为：

| 位置 | 改动 | 效果 |
| --- | --- | --- |
| Base `feedMirrors` | 改用 `Mirrors.TouchMany` | feedMirrors CPU 10.08s → 1.35s / 30s；`BenchmarkMirrorRenewView` 6.65µs → 0.66µs |
| Cell `witnesses` | 改用 `BlockIndex.AppendRadius` 和复用缓冲 | `BenchmarkRegionWitnesses` 时间 −49%、字节 −77%、分配 −80%；区域拍 p50 10～13 → 5～6ms |

修复前区域拍 P99 超过 50ms 的样本在 63～85ms。修复后大多在 10～40ms，偶尔出现 60～140ms，都和宿主机 load 升高同时出现。

### 修复后的 Robot 联合复跑

用修复后的代码，私有环境，1000 人，20s 测量：

- 账号 RPC 超时和入场断连都没有复现，1000 人全部入场。787 人在 30s 分散预热里没走到目标。
- 同时采样：nats-server 没有服务端慢消费者，待发约 0，CPU 20～30%；Redis 平均 0.1ms；account CPU 11～16%。
- Base（game sid 1000，Gate 在同一进程）峰值收 45～60MB/s。客户端侧出现 330 次 `slow consumer, messages dropped`，是 CellWorld 订阅的待处理上限溢出。
- 随后出现 1200 次复制缺口，引发基线重置和全量风暴（Cell 全量条目占 95%），以及 447 次重入。
- Base 的 enter 钩子（聊天公告、邮箱 RPC、Nest 同步）约 450 次超过期限，`enter_game` P50 3.25s。

修正连接上限后那一轮里，Gate 有 125 次 `account gave no verdict`（ValidateSession 超时）。它和这一轮的问题同类，都是 Base 进程过载。那一轮 Robot 侧的 306 次 CreateRole 超时这一轮没有复现。这一轮账号服务、NATS、Redis 实测都正常，而那一轮同机还跑着生成器测试，**CreateRole 超时的原因尚未确认**。

### 合批、刷新相位与按缺口修复

在上面两处修复之上又做了两项改动。它们都保持“整份视野自包含”和“全量间隔不超过 `ReplicaRefresh`”：

- 合批与刷新相位：Cell 先按观察者所在的刷新区块（边长 2R）排序再合批。成员表全量刷新除了满一个周期会触发，在区块相位边界也会触发。这样同一区块的观察者在同一拍刷新，被强制全量的成员在一条消息里只编一次。
- 按缺口修复：遇到缺口时只拒绝解不出的对象和观察者。接收方用 `replicaReset` 只请求这些对象的基线，同一对象或观察者每个刷新窗口最多请求一次。一次丢包不再让整个 peer 退回全量。这项改动对应线上格式 v12。

确定性的单元回归：

- 丢一批 witness 后 10 拍内的全量条目：256 → 64（这一批的成员是 64）。
- 入场时间错开的 16 个同区块观察者，4 个刷新周期内的全量：1280 → 256。

同机交替各 2 轮，30s，4 Cell，1000 + 9000。宿主机另有压 CPU 的任务，load average 10～30：

| 档 | 版本 | 全量条目 / s（4 Cell） | 全量占比 | Cell 出站 MB/s | Base 回调占用 ms/s | CPU µs / Actor / 拍（Cell + Base） | Witness P50 / P99 ms（load） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1% | 修前 | 194.6k / 193.7k | 89% / 88% | 34.2 / 33.9 | 489 / 826 | 27.7 / 25.4 | 2.1 / 42.5（10.6）；21.7 / 187（24.9） |
| 1% | 修后 | 110.7k / 111.0k | 81% / 82% | 22.4 / 22.4 | 551 / 484 | 23.5 / 22.7 | 3.3 / 66.6（13.1）；3.1 / 201（25.1） |
| 5% | 修前 | 196.3k / 195.4k | 86% / 86% | 35.1 / 35.0 | 765 / 992 | 26.5 / 27.2 | 32 / 1376（14.3）；1270 / 1746（24.2） |
| 5% | 修后 | 112.6k / 112.2k | 78% / 79% | 23.5 / 22.8 | 740 / 925 | 26.8 / 22.0 | 9.0 / 98（18.2）；1093 / 3025（24.6） |

全量条目 −43%，Cell 出站 −34%，两轮之间几乎不变，这是这组数据里确定的结果。

Base 回调占用和 Witness 延迟仍然随宿主机负载大幅波动，同一版本就在 484～925ms/s 之间。它们不能用来判定是否达标，P99 只作参考。

全量占比仍在 80% 左右。原因是自包含要求每条带全量成员表的消息自带全部成员：一个对象落在几个区块的视野里，每个周期就会被强制全量几次；每条消息最多 16 个观察者。在当前契约下，这已经接近下限。要再往下降，只能放宽自包含（上面实验开关的做法），或者加大合批（`WitnessBatch`）。

### Base 按来源 Cell 分订阅

做完上面的修复，Base 仍然只有一个 NATS 订阅，在一个 goroutine 里解码全部 Cell 的消息。这一项把它拆开：

- 收件主题按来源区分：托管格的进程发到 `roost.cellworld.<world>.<to>.c.<from>`，只托管玩家的进程发到 `roost.cellworld.<world>.<to>.b`。线上格式是 v13。
- Base 对每个格各订一个来源主题。同一来源按订阅串行，保持顺序；不同来源并行解码和展开。
- 接收端的复制缓存按来源格分片，每片一把锁，总量上限不变。
- 每条消息自包含的契约不变。契约见 [CellWorld README](../../gameplay/cellworld/README.md) 的“内部复制与出站”一节。

`BenchmarkBaseReceiveSources` 用预编码的全量 witness，一轮等 Base 把全部视野解码、展开并投给 Nest 替身。同机交替 6 轮：

| 来源格数 | 修前 µs / 轮 | 修后 µs / 轮 | 修前 → 修后 witness/s |
| --- | --- | --- | --- |
| 1 | 126.8 ± 45% | 135.8 ± 46%（无显著差异，p=0.82） | 126k → 119k |
| 4 | 496.2 ± 26% | 235.1 ± 27%（−53%，p=0.002） | 129k → 272k |

修前一轮的时间随来源数线性增长，4 个来源约是 1 个来源的 3.9 倍；修后约 1.7 倍。没有降到 1 倍，是因为宿主机同时有别的负载，而 4 个来源只有在有空闲核时才真正并行。

单来源没有变化。同一来源发给同一 Base 的消息仍在一个回调里串行，所以单个热点格的展开上限不变。

`TestCellWorldMeasure`：1000 玩家 + 每格 2250 NPC，4 Cell，5% 运动，20s。同机交替各 3 轮，括号里是该轮开始时的 load average：

| 版本 | Witness P50 / P99 ms | Base CPU（单核 %） | 复制缺口 |
| --- | --- | --- | --- |
| 修前 `1f618e1f` | 14.2 / 347（12.3）；7.9 / 282（22.8）；5.5 / 504（22.2） | 132 / 140 / 121 | 0 |
| 修后 | 4.0 / 86（16.0）；4.0 / 69（21.0）；2.6 / 48（19.6） | 134 / 133 / 124 | 0 |

Base CPU 不变：总工作量没变，只是分到了几个 goroutine 上。Witness P99 在每一对相邻轮里都低了 4～10 倍。

这时宿主机 load average 12～23（测量本身约 6 核，另有别的任务），两边都受抢占影响。P99 只作同机对照，**不能据此判定千人 50ms 达标**。合批、按缺口修复和分订阅三项都做完之后的 Robot 千人测量，本文还没有数据。

## 复跑

最后一条 `go run ./cmd/loadtest` 在已生成工程的目录里执行，其余命令都在仓库根目录执行。

```sh
# 4 Cell 核心多进程测量；改 ACTIVE=1 或 PLAYERS=cell 复测低变化与热点
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
  ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
  GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
# 游戏尺度分区视野的成本对照：同机交替跑 demo 尺度（缺省）与游戏尺度（12800 的格、view_radius 6800、
# ghost_band 7000、hysteresis 200、主视野 128），比较 witness 可见数、每格 Real / Ghost 与 CPU；地形副本订阅的块数
# 看无缝演练（ROOST_SEAMLESS_TERRAIN=1）里 gm.scene.partition 的 terrain 栏
for scale in demo game demo game; do
  ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_SCALE=$scale ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
    ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
    GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
done
# 真实生成工程：先导出脚本要求的私有 Mongo / Redis / NATS 地址
ROOST_SEAMLESS_OUT=/absolute/evidence ROOST_SEAMLESS_ROBOTS=20 \
  ROOST_SEAMLESS_ROBOT_SECONDS=10 bash scripts/test-seamless-demo.sh
# 2 Cell 正式容量配置：9000 NPC，1000 玩家，30s 正常移动预热后 60s 测量
ROOST_SEAMLESS_OUT=/absolute/capacity ROOST_SEAMLESS_ROBOT_ONLY=1 \
  ROOST_SEAMLESS_CAPACITY=1 ROOST_SEAMLESS_ROBOTS=1000 \
  ROOST_SEAMLESS_ROBOT_SECONDS=60 ROOST_SEAMLESS_ROBOT_ACTIVE=5 \
  bash scripts/test-seamless-demo.sh
# 已运行的分区工程可直接从别的主机执行相同 Robot，填写真实 account 与 TCP 地址
GOWORK=off go run ./cmd/loadtest -scenario cellworld -count 1000 \
  -endpoint host:7000 -account-nats nats://host:4222 -nats-prefix project \
  -cellworld-duration 15m -cellworld-active 5 -ramp-step 20 -ramp-interval 100ms \
  -max-p95 1020 -report cellworld.json
```

几点说明：

- `scripts/test-seamless-demo.sh` 要求先导出私有依赖的地址：`ROOST_DATAENGINE_IT_MONGO_URI`（Mongo 副本集）、`ROOST_DATAENGINE_IT_NATS_URL` 和 `ROOST_DATAENGINE_IT_REDIS_ADDR`。`ROOST_SEAMLESS_OUT` 必须是绝对路径。
- `ROOST_SEAMLESS_CAPACITY=1` 需要同时设 `ROOST_SEAMLESS_ROBOT_ONLY=1`。
- `go run ./cmd/loadtest` 的 `-nats-prefix` 填服务配置里的 `nats.prefix`。
- 脚本可以在 macOS 和 Linux 上运行。
- 跨机测量时，先在服务器上部署相同版本的生成工程和配置，再从独立的机器运行 Robot。单机脚本不负责跨机部署。
- 测试依赖要用私有实例，日志和 profile 里不要带凭据。

## 限制

- 千人 / 万 Actor 的 Witness 延迟和联合稳态容量都没有通过测量。还要处理的是 CellWorld 接收解码与 Base 接受的积压，以及高密度入场时的预热退化。
- 所有数据来自一台同时有其他负载的开发机。延迟和 P99 随宿主机负载大幅波动，只能作同机对照，不能推出隔离主机或生产环境的容量。
- 核心测量的 Witness 延迟和 Robot 的 ACK 延迟都不是端到端的客户端状态交付延迟。要验证 50ms 状态同步，需要另做从提交时间戳到客户端应用的测量。
- 单个热点格的展开上限没有因为分订阅而改变：同一来源发给同一 Base 的消息仍在一个回调里串行。
- 全量条目占比在当前“整份视野自包含”契约下接近下限，继续降低需要放宽自包含或加大 `WitnessBatch`。
- 玩家 TCP 的 `max_connections_per_ip` 默认是 128。从同一台主机发起超过 128 个 Robot 时，要在私有配置里把它调大，否则多出的连接会被拒绝。
- Witness / Ghost 半径必须覆盖 Base 允许的最大离开半径。按客户端申请的较小半径去缩小它，会被启动校验拒绝。
- 修正连接上限后那一轮 Robot 千人测量中的 306 次 CreateRole 超时，原因尚未确认。
- 合批、按缺口修复和分订阅三项都做完之后，还没有 Robot 千人测量数据。
- Linux 实际运行、跨机链路、Redis HA、生产 HA 和持续容量，需要在目标部署环境里验证。Linux/amd64 上只交叉编译过 App、Mirror 和 CellWorld 的测试二进制，没有实际运行。
