# Gate TCP 与 Dual 弱网对照

**当前 Wire v4 已隔离实时消息与快照的传输顺序。** 4MiB、双向 1% 丢包下，Go/native Hybrid 后台下载时目标玩家最大收帧间隔为 **122～134ms**；同轮 TCP 为 **227～447ms**。强制恢复没有因此变快：安装基线并收到首个实时帧仍需 **12.45～15.13s**，本轮比 TCP 的 **9.09～11.20s** 更慢。回执畅通和模拟恢复分别统计，不混为同一个优化结果。

本文当前 Dual 指 Wire v4 的 Hybrid：小消息默认 UDP/KCP，大块及显式恢复 lane 优先已有 TCP，UDP 故障后 TCP 接管同一 Session。KCP 仍为 `NoDelay(1,10,2,0)`，保留拥塞控制与原预算。下文 Wire v3 结果标为前序对照，不能当作当前协议说明。正式协议见 [Dual 传输](../framework/GATE-DUAL-TRANSPORT.md)，复跑见 [弱网环境](../../scripts/client/weaknet/README.md)。

## 测量口径

运行起于 2026-12-01，基于 main `8344c2d9` 加当前工作树。Mac 为 Apple M5、10 核、32GiB、AC 供电，Go 1.27.3；专用 Colima Linux arm64 VM 为 4 vCPU、4GiB。未固定 GOMAXPROCS。生产源码、Go 二进制与 native 插件在矩阵开始前冻结；测试串行运行，不并跑编译、race 或索引。环境文件保留源码和二进制 SHA-256。

每行 20 名玩家，每人每秒 20 条输入，错开投递；3s 预热、12s 计量、8s 收包，每行应产生 4800 条输入。发生器不等待上次响应；队列拒绝、写失败、未生成、未确认分别计数。Mac 主矩阵两轮交换 TCP/Hybrid 顺序。netem 没有固定随机种子，两种承载使用相同丢包分布，没有重放同一组丢包位置。

TCP 对照使用原 Gate TCP 监听，Hybrid 使用带认证加密的 Dual 监听，不是 Dual TCP-only。测试票据由本次服务端验证，省略 Account、PlayerIngress 和内部 NATS/RPC。

| 场景 | 正式链路 | 业务负载 |
| --- | --- | --- |
| Lockstep | Gate → Match/TCPSender → FrameAssembler/SnapshotReceiver | 20Hz；到达后的下一帧接纳，每玩家每帧取首笔；快照按 16KiB 分块、每拍 64KiB 节流，校验 SHA-256/状态哈希 |
| Room | Gate → Room API → PhysX → Nest EntityHost → Relay → AOI/RP4/RC2 | 物理 50Hz、复制 20Hz；20 受控球、50 胶囊、1 大球和静态几何，共 256 刚体；AOI 半径 12、边缘 2 |

弱网作用于 Linux namespace 两端 veth 的真实 IP 包，关闭 TSO/GSO/GRO。除 baseline 外，每方向延迟 20ms、正态抖动 5ms、限速 20Mbit，另加 0%/1%/5% 丢包。UDP 中断 4s、全链路中断 1.5s 由独立规则注入，实际持续时间见 faults.log。Mac 服务端通过 VM 转发；Linux 直接链路另列，不能当作仅改变一项因素的实验。

- **输入 ACK**：客户端入队至业务 handler 的接纳回执被读出，包含双向传输。另保留从计划时刻起算的分布。
- **输入 Applied**：正式解码后看见该输入。Room 可合并输入、Lockstep 每帧择一，未逐笔观察到不等于传输丢包；CSV 保留分母。
- **连续收帧间隔**：两次递增帧号完成解码的间隔，正常周期 50ms，包含领域节奏和快照恢复；不是显示器实测停帧。窗口末尾无帧时间另外记录。
- **快照完成**：玩家 1 请求至完整解码并校验。Lockstep 为 1MiB/4MiB；Room 是合法关卡的 30,033B RoomLevel PB 内容快照，不能称为 1MiB 状态快照。

native 矩阵通过真实 C ABI 的 `roost_request`、工作线程和 `roost_poll`，复用同一开放输入发生器与领域解码器；包含 payload 复制和 1ms 事件轮询。沿用 SDK 默认 128 pending、256 events、5s 请求期限；仅应用心跳关闭以匹配 Go 对照。native 的写完成是 API 准入，不是线上发送完成。它没有冒充 Unity 渲染、手机或 UE 真机验证，也没有把 Go KCP 的内部计数套给 native。

## Wire v4：实时消息与恢复 lane 隔离

旧实现的序号原本就是“每 Session、每方向一份”，不是全服共用。前序块缺失时等待符合当时的有序契约。当前改为同一 Session 内两条独立有序 lane：实时消息使用默认 lane；完整快照、随后的追帧与恢复失败通知使用恢复 lane。跨 lane 没有顺序保证，消息内部的块仍须全部到齐才交付，不会把两个 RS 帧的字节交错。

这项能力主要保护**已有有效基线**的模拟：后台下载检查点时，正常帧继续到达。缺基线时仍须等待快照与追帧，业务应冻结或拒绝依赖状态的操作。测试持续发输入只用于测量网络回执，不代表游戏恢复前允许操作；聊天、探活等独立消息则可以继续通过。同一物理 TCP 流仍有队头阻塞，因此 TCP-only 或接管到 TCP 后不能承诺完全隔离。

### 4MiB 同负载结果

Go/native 分别对强制恢复和后台下载运行两轮 TCP/Hybrid，共 16 行、76,800 条回执、16 份快照，全部完整，零提前断线。每行仍为 20 玩家 × 20Hz，双向 1% 丢包、20ms±5ms、20Mbit/s；3s 预热、12s 输入、8s 收包，玩家 1 在第 7s 请求快照。没有扩大缓存、写窗口、请求期限或关闭拥塞控制。

下列为目标玩家两轮范围。输入 ACK 从客户端入队起算；收帧间隔来自正式领域解码，不是渲染 FPS。

| 客户端 | 用途 | 承载 | 快照完成 s | 最大收帧间隔 ms | 输入 ACK P99 ms |
| --- | --- | --- | --- | --- | --- |
| Go | 后台下载 | Hybrid | 9.96–12.28 | **122.0–133.2** | **114.5–165.4** |
| Go | 后台下载 | TCP | 10.61–12.32 | 404.5–447.3 | 759.9–908.3 |
| native | 后台下载 | Hybrid | 11.03–15.27 | **125.4–134.3** | **118.2–130.2** |
| native | 后台下载 | TCP | 8.45–9.31 | 227.3–260.7 | 608.9–1262.1 |
| Go | 强制恢复 | Hybrid | 12.03–12.38 | 11975.9–12330.9 | 107.2–129.9 |
| Go | 强制恢复 | TCP | 9.62–10.93 | 9613.3–10915.4 | 675.9–681.5 |
| native | 强制恢复 | Hybrid | 12.93–14.70 | 12909.8–14661.6 | 126.5–126.9 |
| native | 强制恢复 | TCP | 8.99–11.07 | 8954.3–11068.5 | 551.9–890.4 |

强制恢复另记录从请求到“安装完整基线、追帧后收到首个实时帧”的时间：

| 客户端 | 承载 | 请求至首个实时帧 s | 快照完成后额外等待 ms |
| --- | --- | --- | --- |
| Go | Hybrid | 12.45–12.70 | 318.2–418.4 |
| Go | TCP | 9.77–10.98 | 51.6–142.6 |
| native | Hybrid | 13.27–15.13 | 332.3–426.0 |
| native | TCP | 9.09–11.20 | 108.6–130.1 |

`requested_to_live_ms` 才包含参考解码器恢复后的首个实时帧；`requested_to_complete_ms` 只到快照校验完成。两者都没有测真实引擎的渲染或恢复操作许可。恢复 lane 中的追帧仍经原背压与 TCP 交付，不能只看更快的 ACK 宣称恢复提速。相比前序 Wire v3，后台 Hybrid 收帧长尾已明显下降；随机丢包位置不同、重复次数有限，差额不构成统计意义上的固定收益保证。

### 恢复为什么仍要十余秒

另开诊断与抓包，避免污染正式延迟结果。256 个 16KiB 快照块的阶段分解如下；每格时间仅在各自进程时钟内计算，不跨进程相减：

| 用途 / 承载 | 本地写累计 s | 写之间等待 s | 客户端完整快照 s |
| --- | --- | --- | --- |
| 强制恢复 / TCP | 11.027 | 2.182 | 13.669 |
| 强制恢复 / Hybrid | 0.001 | 9.961 | 10.120 |
| 后台下载 / TCP | 9.267 | 2.379 | 12.683 |
| 后台下载 / Hybrid | 0.001 | 13.821 | 13.997 |

Hybrid 的“本地写”只是有界 Session 准入；块间包含连续确认背压和 Tick 调度，不能全部算 RTT。两种承载的大快照实际都主要走 TCP。服务器侧 `ss` 在存在待发送数据时观测到拥塞窗口仅 **1～33 MSS**、RTT **44～64ms**、RTO **245～265ms**；接收通告窗口仍有 **87KiB～863KiB**，不是接收方零窗口。强制恢复 TCP 诊断中累计重传 60,653B，待发送数据一度超过 176KiB。

这组证据表明，等待主要位于弱网 TCP 交付、应用确认背压与分拍发送链路，不能归因于解析快照要十秒。20Mbit/s 是限速上限，丢包和抖动下单连接 TCP 吞吐未达到这个上限；原有 64KiB/拍还把无等待发送速率限制在 1.25MiB/s。通道隔离并未提高这条大块链路的吞吐，本轮也没有证明扩大窗口能改善恢复，故未以调大缓存替代根因处理。**十余秒的强制恢复体验仍是待优化项**；减少基线内容、压缩或调整有界分块调度需分别验证，不能通过越过基线依赖来解决。

[诊断阶段与 TCP 采样证据](benchmarks/gate-dual-lanes-20261202/recovery-diagnostic.json)保留原始文件哈希、采样分母和范围。原始抓包、socket 采样及逐块日志在 `artifacts/gate-weaknet/lanes-diagnostic-20261202/`。诊断四行均无 trace 丢弃，不与正式矩阵合并计算分位数。

### 本轮完整矩阵与边界

Wire v4 共 40 行：Go/native 大快照各 8 行，普通 Lockstep/Room 的 1%/5% 丢包各 8 行，Go UDP 中断 4s/双链路中断 1.5s 共 8 行。**192,000/192,000 回执、16/16 快照、8/8 强制恢复后的首个实时帧完整，零提前断线**；所有行保留，没有放宽窗口、超时或筛掉退化样本。二进制哈希始终一致；测量区间 11:05:55～11:24:23，无宿主休眠事件，测试专用 VM 已停止。

小包和故障对比表集中放在[最终设计说明的 Benchmark 部分](../framework/GATE-DUAL-TRANSPORT.md#benchmarktcp-与-dual-hybrid)，不与前序矩阵合并。Dual 普通丢包仍有长尾：Go Room / 5% 的最大 ACK 为 674.4ms，高于同轮 TCP 的 532.3ms。Go UDP 中断后最大收帧间隔约 803～825ms；双链路中断后约 2.46～2.53s。native 本轮未重跑故障延迟矩阵，功能接管有独立回归，不能把 Go 故障数字套给 native。

[逐行结果](benchmarks/gate-dual-lanes-20261202/results.csv)、[环境与源码](benchmarks/gate-dual-lanes-20261202/results-environment.json)、[冻结二进制](benchmarks/gate-dual-lanes-20261202/frozen-binaries.json)、[完整性核对](benchmarks/gate-dual-lanes-20261202/verification.json)、[长尾分母](benchmarks/gate-dual-lanes-20261202/ordinary-tails.json)、[休眠核对](benchmarks/gate-dual-lanes-20261202/sleep-validity.json)、[相关回归](benchmarks/gate-dual-lanes-20261202/related-tests.txt)、[复跑命令](benchmarks/gate-dual-lanes-20261202/commands.json)。CBM 已于测量结束后刷新，原始逐请求与抓包文件保留在被忽略的 artifacts 中。

## 前序 Wire v3：恢复暂停与后台下载

此前约 10s 的暂停主要是完整恢复的业务语义：`Match.Tick` 对恢复中的玩家停止实时广播；`FrameAssembler` 在 CA 分块重组期间丢弃实时 C7 帧，完整快照安装后才从快照帧继续追帧。其他玩家正常广播。它不是“整个连接十秒不能收包”，也不是 SHA-256 校验耗了十秒。

单独诊断的 256 个 16KiB 分块显示：TCP 本地 socket 写入累计等待 **6.485s**，块间另有 **2.467s**；Hybrid 本地准入累计约 **1.25ms**，块间等待 **10.486s**，包含 `PaceWrites` 的连续确认背压与 Tick 调度，不能全部叫 RTT。这两条诊断的客户端快照完成分别为 TCP **9.419s**、Hybrid **10.797s**。[阶段证据](benchmarks/gate-snapshot-download-20261202/before-snapshot-stages.json)与性能矩阵分开。20Mbit/s 是限速上限，不是丢包/抖动下单条 TCP 的有效吞吐；64KiB/拍、20Hz 本身也把无等待的发送上限限制在 1.25MiB/s。不能用 `4MiB ÷ 20Mbit/s` 当作必达耗时。

本次增加正式的 `SnapshotConfig.DownloadSender`、`StartSnapshotDownload` / `SpectatorSnapshotDownload`：已有有效状态时，经独立消息路由下载完整检查点，实时帧继续，客户端独立重组/校验，完成后交给缓存或下载回调，不回退当前模拟。复用原有的分块、背压、发送期限和失败次数；每会话最多一个下载或恢复，真正恢复优先取消下载。接线见 [Sync 手册](../framework/guide/04-sync.md#正常运行时下载检查点)。Wire v3、KCP 参数、内部 NATS 和普通同步路径没有变化。

这**不等于无缝安装新状态**：缺基线、已失步时仍走强制恢复；已有状态的客户端若要安装旧帧检查点，需要另行在影子状态中重放到当前帧后原子切换。下载过程与正在运行的模拟分开，不能直接用下载结果覆盖新状态，也不能把后台下载的低停顿写成强制恢复变快。

### 同负载对照

12 条：Go 强制恢复/后台下载各两轮 TCP、Hybrid，native 后台下载两轮 TCP、Hybrid；仍为 20 玩家 × 20Hz、双向 1% 丢包、20ms±5ms、20Mbit/s、3s 预热＋12s 输入＋8s 收包，玩家 1 在第 7s 请求 4MiB。两轮交换承载顺序，独立随机丢包。所有 **57,600 条业务回执和 12 份快照完整**，零提前断线，无放宽超时、窗口或门禁。

下列为目标玩家的两轮范围；收帧间隔含正式解码，不是渲染 FPS。

| 客户端 | 用途 | 承载 | 快照完成 s | 最大收帧间隔 ms | 输入 ACK P99 ms |
| --- | --- | --- | --- | --- | --- |
| go | 后台下载 | hybrid | 10.1–10.3 | 284.2–441.7 | 353.0–377.4 |
| go | 后台下载 | tcp | 9.9–13.1 | 416.1–545.3 | 872.5–912.1 |
| go | 强制恢复 | hybrid | 12.0–13.5 | 11940.0–13429.1 | 491.5–511.5 |
| go | 强制恢复 | tcp | 8.2–13.0 | 8224.3–12904.4 | 791.0–1141.2 |
| native | 后台下载 | hybrid | 9.8–10.5 | 192.5–475.0 | 319.3–450.5 |
| native | 后台下载 | tcp | 9.6–13.5 | 333.2–368.9 | 705.9–805.6 |

后台下载中，正常帧不再等待整份快照；两种承载仍共享各自的有序 Session，TCP 缺段和 Dual 前序块缺口仍可能拖延后续帧，因此数百毫秒长尾没有消失。强制恢复本轮仍有 8～13s 级暂停，保留原行，不宣称其恢复速度得到提升。不同轮次的丢包轨迹与宿主负载会影响绝对值，不把旧矩阵与本轮的差额全部归因于代码。

[逐行数据](benchmarks/gate-snapshot-download-20261202/results.csv)、[环境与源码摘要](benchmarks/gate-snapshot-download-20261202/results-environment.json)、[冻结二进制](benchmarks/gate-snapshot-download-20261202/frozen-binaries.json)、[相关 race 回归](benchmarks/gate-snapshot-download-20261202/related-race-tests.txt)。原始数据在 `artifacts/gate-weaknet/snapshot-matrix-20261202/`，复跑用 `compare.py --profiles snapshot4m,download4m`；native 此次的领域解码仍由同一 Go observer 执行，测的是正式 C ABI 网络链路，没有冒充 Unity/native 渲染验证。正式矩阵未开诊断、未并跑编译/索引，源码与二进制冻结；本轮无宿主休眠，专用 VM 已停止。

### Dual 还有哪些长尾

有。普通丢包、强制快照、后台下载、链路中断必须分开看。下表来自前述 Linux 内核 52 条有效样本里的普通 **5% 丢包**档，两轮按同 SDK/场景合并，P99.9 是全部 9600 条已完整收到的回执的最近秩分位数，不是行级分位数的平均。

| 客户端 | 场景 | ACK P99.9 ms | 最大 ms | 超过 200ms / 9600 | 超过 500ms |
| --- | --- | --- | --- | --- | --- |
| go | lockstep | 367.7 | 484.9 | 342 / 9600 | 0 |
| go | room | 306.8 | 383.7 | 266 / 9600 | 0 |
| native | lockstep | 356.5 | 441.3 | 358 / 9600 | 0 |
| native | room | 357.3 | 434.9 | 257 / 9600 | 0 |

普通 1%/5% 档合计 76,800 条 Dual 回执中，零条超过 500ms，全部确认；这是该次有限样本的观察，不是延迟硬上限。1% 档也有极少数 200ms 以上样本。[完整长尾分母](benchmarks/gate-snapshot-download-20261202/ordinary-dual-tails.json)同时保留 P99、P99.9、max 与 >200/500/1000ms 数量。其余长尾：UDP 故障检测与 TCP 接管约 0.8s；全断 1.5s 后会叠加重传恢复；大块下载仍有共享序号的队头阻塞，见本轮表格。这次没有通过调大缓存、自动重做业务或关闭拥塞控制掩盖它们。

## TCP 下行停滞：根因与修正

确认停滞发生在 **Colima / Lima user-v2 的用户态 TCP 转发路径**。修正的是测试环境：默认改为 Linux VM 内核直连，Room 也构建并使用 Linux PhysX 服务端；没有给 Roost 增加业务重试、放宽 SDK 超时，或升级宿主共享的 Colima/Lima。下列函数级原因仍是源码与现象相符的推断，没有声称完成上游补丁 A/B。

### 包级证据

在 Mac 服务端、Linux 客户端、Room / TCP / 双向 5% 丢包下，对 VM eth0（下行 netem 之前）和客户端 veth（之后）同时抓包：

- 玩家 3 的 TCP 字节范围 `[1575284056,1575284132)` 共 76B，在 VM eth0 出现一次，客户端未收到。之前一次 1192B 缺口曾被正常补齐，随后这个尾段丢失。
- 客户端继续发送请求，300 个携带相同 ACK 前沿的包到达转发侧；接收窗口最小仍有 67,200B，并非零窗口。转发侧继续发出 299 个纯 ACK，确认上行数据，却在随后至少 **30.301s** 没有再发下行数据或重传该缺口。
- 服务端处理了全部 300 笔输入（含预热），300 条业务回复均完成本地 socket 写入；客户端本轮计量的 240 条回执全部未收到。trace 无覆盖/丢弃。Mac 的 socket 对端是回环转发器，所以本地写成功不等于 Linux 客户端收到。
- 两侧 tcpdump 均报告 0 kernel drops；首次采集未开 immediate mode，停止时 captured 少于 received-by-filter，存在抓包缓冲尾部差额，不能声称完整捕获了每一个包。长时间区间内的 ACK 与无重传证据仍保留。后续采集改用 immediate mode。没有取得 macOS BPF 权限，因此不把 VM eth0 抓包描述成 Mac 抓包。

去掉 Roost 后，纯 Python TCP 程序也能复现：20 连接、20Hz 请求和独立推送、双向 5% 丢包，持续推送 25s、观察 35s。Mac 转发路径的一条连接在 17.043s～25.515s 停读 **8.472s**，推送停止后恢复；同负载 Linux 内核路径最长已观察间隔 **1.040s**。两组最终都收到 6000/6000 回执。这证明异常不依赖 Roost 的 framing、Nest 或业务回调，但两组 OS/网络路径均不同，不能冒充仅替换 gVisor 补丁的单变量试验。

### 为什么持续写入反而没有触发重传

本机 Colima 0.10.3、Lima 2.3.0，`limactl` 的构建依赖包含 `gvisor-tap-vsock v0.9.0` 和 `gvisor 9680d69bf798`，专用 VM 配置为 `user-v2`。该版本的 [`sendData` / `postXmit`](https://raw.githubusercontent.com/google/gvisor/9680d69bf798/pkg/tcpip/transport/tcp/snd.go) 在仍有未确认数据时可重新安排 PTO，即使当前调用没有真正发出新数据。持续的应用写入可能不断推迟探测时机；尾段被丢后又没有后续数据，通常也不会形成可用于快速重传的重复 ACK 序列（持续上行数据捎带相同 ACK 不等同于纯重复 ACK）。

上游 [PTO 修正讨论 #15972](https://github.com/gvisor/gvisor/pull/15972) 描述了同类定时器被持续写入推迟的问题。**这一机制与本次“持续写入时停滞、停止推送后恢复”相符；未在本机打上游补丁复测，具体定时器调用仍属高置信候选。** 可以确认的是被测用户态 TCP 路径故障，不能据此宣称所有 macOS TCP 或所有 Colima 配置都有此问题。

小型证据：[TCP 序号、抓包统计与纯 TCP 对照](benchmarks/gate-dual-kernel-20261202/packet-evidence.json)。完整 pcap、socket 探针和逐请求日志保留在 `artifacts/gate-weaknet/`；复跑入口是 `scripts/client/weaknet/compare.py --diagnostic --capture` 与 `tcp-progress.py`。

Linux 修正抓包接口后另跑一条 Room / TCP / loss5 诊断，4800/4800 回执完整，两侧分别捕获 29,869 包、0 kernel drops；见[Linux 采集自检](benchmarks/gate-dual-kernel-20261202/linux-capture-check.json)。本地 veth 的 egress 抓取点可能在 qdisc 丢包之后，因此这两份 pcap 只验证实际接口的采集与 TCP 推进，不冒充丢包前后对照。Mac 路径使用 eth0 ingress 的前述序号证据不受此限制。

## 前序 Wire v3：12-02 Linux 内核直连复核

服务端和客户端都在同一专用 Linux arm64 VM，客户端在 netns 内，双向 veth netem 参数与旧矩阵相同；数据链路不经过 Lima usernet。Linux 服务端启用 PhysX，两个场景均走正式领域链路。Go 36 条（两场景的 1%/5% 丢包、UDP 中断 4s、全断 1.5s，另有 Lockstep 4MiB），native 16 条（两场景的 1%/5%）；每格两轮并交换承载顺序。每行仍是 20 玩家 × 20Hz，3s 预热、12s 计量、8s 收包，不改变 KCP 参数、SDK 窗口和期限。

宿主在 09:15:15～09:56:12（UTC+8）期间发生合盖休眠/多次 DarkWake。保留全部原始行，4 条编排区间与休眠重叠的 Go 行标为 `latency_eligible=false`，按原配置、顺序和二进制补跑同格；不是删除失败样本。这 4 行功能上也完成全部 ACK。共存档 56 行，其中 52 行可用于延迟比较；补测期间未再发生休眠。休眠与替换关系见[有效性记录](benchmarks/gate-dual-kernel-20261202/sleep-validity.json)。

| 客户端 | 承载 | 有效行 | ACK / 计划 | 缺 ACK | 提前结束连接 |
| --- | --- | --- | --- | --- | --- |
| Go | TCP | 18 | 86400 / 86400 | 0 | 0 |
| Go | Hybrid | 18 | 86400 / 86400 | 0 | 0 |
| native | TCP | 8 | 38400 / 38400 | 0 | 0 |
| native | Hybrid | 8 | 38400 / 38400 | 0 | 0 |

普通输入接纳回执 P99，单位 ms；范围为两次行级 P99，不是置信区间。每格每种承载 9600 条计划输入，均完整确认。

| 客户端 | 场景 | 双向丢包 | TCP P99 | Hybrid P99 |
| --- | --- | --- | --- | --- |
| go | lockstep | 1% | 143.9–145.1 | 124.8–125.2 |
| go | lockstep | 5% | 304.5–414.7 | 225.0–280.5 |
| go | room | 1% | 142.9–143.8 | 119.6–122.8 |
| go | room | 5% | 291.4–338.9 | 230.0–237.0 |
| native | lockstep | 1% | 145.3–152.3 | 126.3–128.5 |
| native | lockstep | 5% | 339.8–352.9 | 232.1–302.3 |
| native | room | 1% | 146.0–147.2 | 126.4–131.3 |
| native | room | 5% | 330.7–359.2 | 223.2–257.2 |

4MiB 档只有玩家 1 请求一次完整快照，包含正式状态和固定种子非零填充；不是每帧或每人发送 4MiB。双向 1% 丢包、20Mbit/s，按正式 16KiB 分块/每拍 64KiB 上限发送。

| 承载 | 快照完成时间 ms | 目标玩家输入 ACK P99 ms | 最大连续收帧间隔 ms |
| --- | --- | --- | --- |
| tcp | 10789.5–11565.5 | 664.3–928.8 | 10748.0–11535.3 |
| hybrid | 9963.7–10040.4 | 253.2–274.4 | 9939.3–9999.7 |

Hybrid 确实降低了目标玩家的普通输入回执阻塞；快照下载、安装与后续帧恢复仍需约 10s，不能说画面没有停顿，也不能把 ACK 延迟当作画面恢复时间。本轮 Linux/Mac 服务端的 OS、PhysX 库和 CPU 分配不同，旧新绝对值不能用于宣称框架优化倍数。

故障档仅 Go；下表是每轮所有连接中最大的**解码收帧间隔**，单位 ms，不是渲染 FPS。UDP 中断不影响 TCP 对照，因此该格主要验证 Hybrid 能否保住同一业务连接。

| 场景 | 故障 | TCP 最大间隔 | Hybrid 最大间隔 | Hybrid 接管 / 连接 |
| --- | --- | --- | --- | --- |
| lockstep | UDP 中断 4s | 68.2–73.5 | 827.1–839.1 | 40 / 40 |
| lockstep | 全断 1.5s | 2316.6–4117.1 | 2436.0–2548.5 | 40 / 40 |
| room | UDP 中断 4s | 70.4–82.3 | 795.6–812.3 | 40 / 40 |
| room | 全断 1.5s | 2309.5–2370.0 | 2362.5–2600.0 | 40 / 40 |

两种故障档分别有 80/80 条 Hybrid 连接完成接管，无业务断线、无缺回执。UDP 单独失效后约 0.8s 的收帧空档与默认 750ms 切换阈值一致；不能称无停帧。全断后会叠加重传与恢复等待，Room 的 Hybrid 最大间隔本轮不总优于 TCP。native 此轮只覆盖普通 1%/5% 丢包，未把 Go 的故障/4MiB 结果宣称为 native 同等覆盖。

数据：[56 条逐行 CSV](benchmarks/gate-dual-kernel-20261202/results.csv)、[52 条有效样本分组](benchmarks/gate-dual-kernel-20261202/summary.json)、[环境与源码哈希](benchmarks/gate-dual-kernel-20261202/results-environment.json)、[冻结二进制](benchmarks/gate-dual-kernel-20261202/frozen-binaries.json)。原始数据在 `artifacts/gate-weaknet/kernel-matrix-20261202/{go,native}` 和 `kernel-awake-recheck-20261202`。正式矩阵没有开启诊断/抓包；定位探针、smoke 和抓包均不混入延迟分布。

构建与相关验证：Go 1.27.3，PhysX 4.1 源码为 NVIDIA 上游提交 [a2c0428acab643e60618c681b501e86f7fd558cc](https://github.com/NVIDIAGameWorks/PhysX/commit/a2c0428acab643e60618c681b501e86f7fd558cc)（非 Roost 提交），Linux GCC 13.3/CMake 3.28.3；Linux PhysX 包测试和两场景 × 两承载 smoke 均通过。服务端、两个客户端、native 插件及 PhysX `.so` 在矩阵及补测前后哈希一致。本次只修改弱网工具和文档，生产传输源码保持前轮实现。

## 历史证据：12-02 Mac 转发路径复核

在上一轮相同源码和二进制上补跑 36 条：Go 两场景 1%/5% 丢包及 Lockstep 4MiB 共 20 条，native 两场景 1%/5% 共 16 条。每格两轮，第二轮交换 TCP/Hybrid 顺序；20 玩家 × 20Hz、3s 预热＋12s 计量＋8s 收包、双向 20ms±5ms / 20Mbit/s 均不变，4MiB 档为双向 1% 丢包。Mac 仍为 AC 供电，未改变 GOMAXPROCS、KCP 参数、超时或 SDK 默认窗口。两轮使用相同分布的独立随机丢包，不是相同丢包轨迹。

| SDK | 承载 | 行数 | 失败/未完成 | 计划输入 | ACK | 缺 ACK | 提前结束连接 | 接管连接数 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Go | tcp | 10 | 2 | 48000 | 47518 | 482 | 0 | 0 |
| Go | hybrid | 10 | 0 | 48000 | 48000 | 0 | 0 | 0 |
| native | tcp | 8 | 3 | 38400 | 38209 | 191 | 3 | 0 |
| native | hybrid | 8 | 0 | 38400 | 38400 | 0 | 0 | 0 |

本轮 1% 丢包下，两种客户端的 Hybrid 输入回执 P99 均低于 TCP；5% 下 Lockstep 接近，Room 的 Hybrid 回执 P99 更高，但收帧间隔 P99 更低。Hybrid 全部 86,400 条回执完整，TCP 缺 673 条（Go 482、native 191）；P99 仅描述已收到样本，不能忽略这些缺失。三条 native 测试连接由 `ROOST_TIMEOUT_UNKNOWN` 引发测试端结束，未把它登记成 SDK 主动发出的 CLOSED。所有 Hybrid 行的接管数为 0：普通小包继续用 KCP，快照大块仍按原策略走 TCP。

普通输入 ACK P99 如下，单位 ms；范围为两次行级 P99，不是置信区间。每个 SDK/场景/丢包/承载单元计划 9600 条输入；不合并 SDK 分位数。

| SDK | 场景 | 丢包 | TCP ACK P99 | Hybrid ACK P99 | TCP 缺 ACK | Hybrid 缺 ACK |
| --- | --- | --- | --- | --- | --- | --- |
| Go | lockstep | loss1 | 148.4–154.2 | 126.2–128.7 | 0 | 0 |
| Go | lockstep | loss5 | 250.4–265.2 | 253.5–254.3 | 0 | 0 |
| Go | room | loss1 | 144.6–149.0 | 127.4–132.4 | 0 | 0 |
| Go | room | loss5 | 240.1–259.2 | 305.7–329.7 | 482 | 0 |
| native | lockstep | loss1 | 146.0–149.1 | 128.5–129.3 | 0 | 0 |
| native | lockstep | loss5 | 221.9–248.3 | 238.9–250.9 | 16 | 0 |
| native | room | loss1 | 145.0–148.6 | 128.9–131.7 | 0 | 0 |
| native | room | loss5 | 229.7–250.8 | 271.6–303.8 | 175 | 0 |

连续解码收帧间隔，单位 ms，正常周期 50ms。SDK 请求失败后测试端主动结束的连接保留在失败分母；已有间隔的 P99/max 不包含终止后再也没有帧的时间，窗口末尾无帧时长另存 CSV，不能用较小分位数掩盖提前结束。

| SDK | 场景 | 丢包 | TCP 帧间隔 P99 | Hybrid 帧间隔 P99 | TCP 最大间隔 | Hybrid 最大间隔 |
| --- | --- | --- | --- | --- | --- | --- |
| Go | lockstep | loss1 | 106.4–108.5 | 105.6–110.2 | 153.9–229.5 | 136.4–160.3 |
| Go | lockstep | loss5 | 155.3–158.0 | 125.3–127.7 | 238.5–319.9 | 291.3–370.2 |
| Go | room | loss1 | 108.3–111.6 | 109.7–113.6 | 200.9–212.0 | 140.1–218.8 |
| Go | room | loss5 | 155.5–155.9 | 127.2–128.7 | 252.9–328.4 | 312.8–456.5 |
| native | lockstep | loss1 | 109.2–115.0 | 109.5–111.2 | 160.3–165.7 | 212.8–224.0 |
| native | lockstep | loss5 | 153.4–155.2 | 126.9–129.4 | 263.5–319.0 | 290.0–389.0 |
| native | room | loss1 | 109.2–110.9 | 109.7–110.3 | 159.4–190.6 | 136.5–192.3 |
| native | room | loss5 | 153.3–154.3 | 129.8–130.8 | 259.9–268.5 | 291.5–348.9 |

4MiB 复核仅 Go、仅玩家 1 请求；下列回执分位数仍是普通输入的接纳回执，区别于快照安装及画面恢复。

| 承载 | 快照完成 s | 目标输入 ACK P99 ms | 目标 ACK / 480 |
| --- | --- | --- | --- |
| tcp | 7.114–7.358 | 2288.8–2937.2 | 480 |
| hybrid | 7.339–8.571 | 205.1–328.4 | 480 |

该对照验证当前完整实现的差异，没有拆开量化 KCP、TCP 大块分流和确认节流的独立收益。native 仍用 5s 请求期限，REQUEST_FAILED 后基准结束该连接；Go 没有同一 SDK 请求层，两个 SDK 的失败数量不能直接当作传输可靠性的排名。

完整数据：[36 条 CSV](benchmarks/gate-dual-weaknet-20261202/results.csv)、[环境与哈希](benchmarks/gate-dual-weaknet-20261202/results-environment.json)、[失败详情与宿主核对](benchmarks/gate-dual-weaknet-20261202/diagnostics.json)。原始逐输入、帧与故障日志在 `artifacts/gate-weaknet/{go,native}-recheck-20261202/`；本次没有修改生产或测试执行逻辑，也没有用成功重跑替换前一轮失败。

12-02 复测区间为 2026-12-02 08:04:44.367856～2026-12-02 08:20:03.095789（UTC+8）；宿主日志未出现休眠/唤醒事件，最终源码与二进制哈希复核一致。弱网 namespace 已清理，专用 VM 已停止。

### 673 条缺回执的逐笔核对与下行停滞诊断

这里的 ACK 是**业务输入接纳回执**，不是 TCP/KCP 的传输确认。673 是“计划输入数减已收到回执数”，不能全部称为“已发送请求的回复丢失”。按玩家与业务序号关联服务端日志后，分解如下；不跨进程相减时钟。

| 客户端 | 缺回执 | 服务端 handler 已接纳、客户端未收到回复 | 未成功提交到服务端 handler |
| --- | --- | --- | --- |
| Go TCP | 482 | 482 | 0 |
| native TCP | 191 | 150 | 41：1 条提交失败、40 条未开始写 |
| 合计 | 673 | 632 | 41 |

全部来自 TCP 对照组。Go 的三个受影响连接分别缺 2、240、240 条，均保持到约 23s 采样截止；后两个连接连预热输入回执也没有收到。native 的三个受影响连接分别缺 33、16、142 条：首笔请求等待 5s 后报告 `ROOST_TIMEOUT_UNKNOWN`，**测试适配器**结束该连接，截断后续收包；其中一个连接结束时还有 41 条输入未成功提交。不是 191 条各自发生了超时，也不是 SDK 在每次请求超时时自动关闭连接。原始 673 分母与失败行保留，逐连接证据见 [缺回执核对](benchmarks/gate-dual-weaknet-20261202/missing-receipts.json)。

原 Go 两条异常用例的 Linux `ss` 采样各有一个 socket 接收字节数停滞约 23s、Recv-Q 为 0，而请求仍能到达服务端。原矩阵没有启用连接级诊断，不能仅凭端口推断具体 Player；为定位，另用相同二进制补跑两条 Go Room / TCP / loss5，启用诊断，把收包期从 8s 延长到 45s。总观察约 60s，其他业务与网络参数不变，**不并入正式性能分布，也不覆盖原失败**。

两条诊断分别缺 747、715 条，各影响 4 个连接，证据一致：

- 每个受影响连接的 300 条输入（含预热）都到达服务端，300 条回复都完成本地 `net.Conn` 写入；每条 25B、无写失败，受影响连接各自的回复最大写耗时为 0.039～0.756ms。所有未收到的回复均能匹配实际写出记录。
- 客户端持续等待读取，连接保留到计划结束；最后一个接收字节之后停滞 49.7～60.0s。按客户端地址匹配的 `ss` 记录同样不再增加接收字节、Recv-Q 为 0，不能归因为业务回调没有消费已接收数据。
- 服务端最后一份活动连接采样中，发送队列均为空、没有正在进行的写入；写出字节仍增加。服务端对端地址为 Mac 本地回环，而客户端位于 Linux namespace，路径包含 Colima 用户态 TCP 转发。
- 服务端 trace 无覆盖或丢弃，客户端诊断样本无丢弃。小型证据与原始文件哈希见 [下行停滞诊断](benchmarks/gate-dual-weaknet-20261202/receipt-stall-diagnostic.json)，完整日志在 `artifacts/gate-weaknet/receipt-diagnostic-20261202/`。

以上是抓包前的历史诊断，原始缺失样本保留。后续包级证据与无框架探针已将停滞定位到 Colima / Lima 用户态转发路径，见本文“TCP 下行停滞：根因与修正”；新的 Linux 内核直连矩阵用于当前协议比较，旧 Mac 路径的缺回执数量不用于 TCP/KCP 可靠性排名。

底层重传不会保证业务请求在 5s 截止前完成，也不会在测试关闭连接之后继续交付原连接的业务回执。业务回执按各自请求序号完成，后一个业务回执不代替前一个；不得为了消除缺回执统计而自动重做可能已经执行的业务。两条诊断完成后已清理弱网 namespace 并停止专用 VM，没有修改生产代码、超时配置或测试执行逻辑。

## 12-01 完整矩阵与分母

三组独立统计，不混合 Go/native 或 Mac/Linux 的延迟分布；每一条失败、未完成均保留。P99 只描述已收到样本，必须结合缺 ACK 数量阅读。

| 集合 | 承载 | 行数 | 失败/未完成 | 计划输入 | 实际产生 | ACK | 缺 ACK | 提前结束连接 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Go Mac 主矩阵 | tcp | 30 | 3 | 144000 | 144000 | 143467 | 533 | 0 |
| Go Mac 主矩阵 | hybrid | 30 | 0 | 144000 | 144000 | 144000 | 0 | 0 |
| Go Linux 直接链路 | tcp | 8 | 0 | 38400 | 38400 | 38400 | 0 | 0 |
| Go Linux 直接链路 | hybrid | 8 | 0 | 38400 | 38400 | 38400 | 0 | 0 |
| Native Linux 客户端 → Mac Gate | tcp | 8 | 2 | 38400 | 38400 | 37822 | 578 | 3 |
| Native Linux 客户端 → Mac Gate | hybrid | 8 | 0 | 38400 | 38400 | 38400 | 0 | 0 |

Mac 主矩阵 TCP 的三条 5% 丢包行分别缺 42、244、247 条，共 533；其他主矩阵行完整。缺 ACK 指到收包截止尚未收到，不代表永久丢失。没有删除失败行或用成功补跑覆盖旧结果。

## 12-01 Go 普通输入

单位 ms，范围为两次行级 P99，不是置信区间。每种承载每格计划 9600 条输入。

| 场景 | 网络 | TCP ACK P99 | Hybrid ACK P99 | TCP 缺 ACK | Hybrid 缺 ACK |
| --- | --- | --- | --- | --- | --- |
| lockstep | baseline | 1.32–1.52 | 1.63–1.78 | 0 | 0 |
| lockstep | rtt40 | 63.94–64.32 | 66.13–66.95 | 0 | 0 |
| lockstep | loss1 | 147.68–151.45 | 125.82–135.21 | 0 | 0 |
| lockstep | loss5 | 214.43–231.03 | 220.99–298.36 | 286 | 0 |
| room | baseline | 1.30–1.38 | 0.55–1.50 | 0 | 0 |
| room | rtt40 | 62.95–63.95 | 65.47–65.72 | 0 | 0 |
| room | loss1 | 145.82–146.38 | 123.77–126.06 | 0 | 0 |
| room | loss5 | 275.06–308.86 | 216.49–245.98 | 247 | 0 |

本轮无注入和无损 RTT40 的主要改善来自发送推进；KCP 的重传/拥塞算法没有修改。1% 档 Hybrid P99 较低；Lockstep 5% 档不总是更低，而且 TCP 有缺失样本，不能只按成功样本的 P99 排名。此前同场景 Go Hybrid baseline 为 Lockstep 23.2–27.3ms、Room 21.2–24.7ms；原始数据保留，历史对比不等于相同随机丢包轨迹下的严格单变量实验。

双向 qdisc 的整次运行计数（含预热/收包，不是仅 12s 计量窗）显示：普通四档 Hybrid 相比前一轮包数约增加 0.9%–5.2%、字节约增加 0.1%–4.0%。即时发送降低等待，也减少合并机会；这些随机网络对照不足以将全部增量归因于 Flush，更不能用包数换算应用净带宽。逐行字节、包、drop 和 TCP 重传见 CSV。

## 4MiB 场景与 12-01 快照数据

### 4MiB 具体测的是什么

这是一次 Lockstep 状态恢复快照，不是每帧 4MiB，也不是 20 人各下载 4MiB。20 名玩家持续各发 20 条输入/秒；客户端启动约第 7 秒，玩家 1 主动请求一份 4MiB 快照，其他 19 人不请求。快照由当前帧号、各玩家已应用输入序号和固定种子非零填充组成，不压缩；目的是模拟大状态体积，未模拟真实业务序列化的 CPU 成本。它走正式 SnapshotProvider / 分块 / 接收重组与哈希校验路径；可类比重连或晚加入时补状态，但本用例没有真的断线重连。

网络为每方向 20ms±5ms、1% 随机丢包、20Mbit/s。快照按 16KiB 分块、每拍最多 64KiB 推进；输入始终继续投递。

表中显著改善的是**目标玩家普通输入的接纳回执 P99**，不是 4MiB 下载耗时或画面停顿：

- 原 TCP 中，大快照分块与小回复使用同一 socket 字节流；写完成只表示本地写入完成，前面的积压和缺失 TCP 段会拖住后续回复。
- Hybrid 中，大块优先 TCP、小回复默认 KCP；同时 `pushWritten` 在写锁外调用 `PaceWrites`，等待本次捕获的序号前沿未确认编码量降到 65,664B，再继续推进快照。后来的普通回复仍可准入，减少大数据预先占满传输路径。
- 两条链路共享 Session 顺序，前序缺块仍会阻塞后序交付。小消息不会无条件越过大块；这里比较的是两套完整实现，尚未用消融实验量化“分流”和“确认节流”各自的贡献，不能归因为 UDP 天生快十倍。

源码入口：[正式快照构造](../../scripts/client/weaknet-bench/lockstep.go)、[可靠推送的节流调用](../../infra/network/gateway/tcp_session.go)、[按确认前沿等待](../../infra/network/dualconn/conn.go)。下面先列 12-01 完整矩阵的数据，12-02 固定二进制复核另列。

Mac 两轮，目标玩家每格 480 条输入、其余玩家 9120 条，均完整确认；全部快照完整解码和校验。

| 快照 | 承载 | 完成 s | 目标 ACK P99 ms | 其余玩家 ACK P99 ms |
| --- | --- | --- | --- | --- |
| Lockstep 1MiB | tcp | 2.183–2.828 | 1199.3–1879.7 | 147.5–148.7 |
| Lockstep 1MiB | hybrid | 1.783–1.859 | 132.2–152.4 | 128.7–130.3 |
| Lockstep 4MiB | tcp | 8.170–8.807 | 3040.3–3482.5 | 146.4–148.8 |
| Lockstep 4MiB | hybrid | 9.243–9.464 | 280.5–439.5 | 128.2–130.0 |
| Room 30,033B | tcp | 0.108–0.116 | 115.5–150.3 | 148.3–149.8 |
| Room 30,033B | hybrid | 0.084–0.117 | 118.8–121.9 | 123.1–129.3 |

4MiB 的 Hybrid 完成时间略长于本轮 TCP，但目标玩家输入 P99 明显较低；不能把“减少输入阻塞”写成“快照吞吐总是更快”。共用序号的有序流仍会被缺口阻塞。Lockstep 安装快照期间暂停连续帧应用，约 9s 的大快照时间仍反映为目标玩家收帧间隔；部分快照在 12s 输入期结束后、8s 收包期内完成。

## 12-01 故障与连续帧

Mac 每格 40 个连接次、9600 条输入，均确认且零提前断线。UDP-only 故障不影响 TCP 对照；全断对两种承载均生效。

| 故障 | 场景 | 承载 | ACK P99 ms | 最大收帧间隔 ms | 切换数 |
| --- | --- | --- | --- | --- | --- |
| udp_outage4 | lockstep | tcp | 63.86–64.09 | 67.0–69.7 | 0 |
| udp_outage4 | lockstep | hybrid | 718.31–725.62 | 778.8–810.1 | 40 |
| udp_outage4 | room | tcp | 63.93–64.12 | 70.3–73.1 | 0 |
| udp_outage4 | room | hybrid | 722.02–729.26 | 764.4–798.6 | 40 |
| all_outage1p5 | lockstep | tcp | 8980.39–9233.37 | 1980.0–2082.3 | 0 |
| all_outage1p5 | lockstep | hybrid | 2161.16–2472.04 | 3446.0–3523.3 | 40 |
| all_outage1p5 | room | tcp | 8712.89–8779.94 | 1976.8–2020.5 | 0 |
| all_outage1p5 | room | hybrid | 2136.01–3332.59 | 2219.1–3571.7 | 40 |

Hybrid 的 UDP 独立中断 80/80、全断 80/80 会话完成接管。UDP-only 约 0.8s 间隔仍受默认 750ms 检测约束；本次没有缩短检测期限。全断下 Dual 回执积压较短，但最大连续收帧间隔仍可长于 TCP，二者不可互换。

## 12-01 Linux 直接链路

Go 服务端/客户端均在专用 VM，仅 Lockstep，每档一轮；不经过 Mac 用户态转发。

| 网络 | TCP ACK P99 ms | Hybrid ACK P99 ms | 缺 ACK TCP/Hybrid | 快照完成 s TCP/Hybrid |
| --- | --- | --- | --- | --- |
| baseline | 0.71 | 0.84 | 0 / 0 | — / — |
| rtt40 | 63.52 | 66.34 | 0 / 0 | — / — |
| loss1 | 144.27 | 134.84 | 0 / 0 | — / — |
| loss5 | 259.87 | 274.32 | 0 / 0 | — / — |
| udp_outage4 | 62.76 | 762.93 | 0 / 0 | — / — |
| all_outage1p5 | 3427.90 | 2289.58 | 0 / 0 | — / — |
| snapshot | 410.91 | 247.95 | 0 / 0 | 4.49 / 4.71 |
| snapshot4m | 541.46 | 221.15 | 0 / 0 | 10.89 / 11.78 |

## 12-01 Native 实际弱网

Linux C++ 插件与 Mac Go Gate，每档一轮；仅普通四档，没有据此声称 native 的大快照/故障性能已完成同等矩阵验收。透明接管功能由跨语言脚本另外验证。

| 场景 | 网络 | TCP ACK P99 ms | Hybrid ACK P99 ms | TCP 缺 ACK | Hybrid 缺 ACK |
| --- | --- | --- | --- | --- | --- |
| lockstep | baseline | 3.82 | 4.06 | 0 | 0 |
| lockstep | rtt40 | 64.32 | 68.44 | 0 | 0 |
| lockstep | loss1 | 147.57 | 127.00 | 0 | 0 |
| lockstep | loss5 | 291.81 | 287.58 | 338 | 0 |
| room | baseline | 3.78 | 3.86 | 0 | 0 |
| room | rtt40 | 64.50 | 67.15 | 0 | 0 |
| room | loss1 | 147.32 | 124.98 | 0 | 0 |
| room | loss5 | 228.44 | 276.08 | 240 | 0 |

如出现 SDK 请求期限或事件失败，按真实失败保留，不能通过扩大 SDK pending/超时来使表格通过。本基准适配器将 ROOST_REQUEST_FAILED 记为终止错误并销毁该测试连接；表中 native 的“提前结束连接”包含这种测量策略，不等于 SDK 发出了 ROOST_CLOSED。后续未完成输入仍保留在分母，不能当作全部被网络永久丢弃。native 的 1ms 事件读取和 Go observer 成本包含在 ACK 指标中；它与 Go Robot 使用不同客户端栈，不混合分位数。

本轮 native 两条 TCP 5% 用例分别缺 338（Lockstep）、240（Room）条回执；三个请求返回 `ROOST_TIMEOUT_UNKNOWN`（status=2），测试适配器随后结束对应连接，没有记录 `ROOST_CLOSED` 为起因。其余 14 行完整，包括全部 8 条 Hybrid。逐连接状态见 [失败与环境核对](benchmarks/gate-dual-weaknet-20261201/immediate-diagnostics.json)。

## Native 空闲唤醒前后对照

另做 old/new/old/new 串行测试，每次 120 条、128B，随机空闲后调用真实 C ABI。对端是本机 TCP RS 回显 peer，同进程单调时钟记录；它隔离命令入队至网络线程推进的成本，不是 Gate/netem 或游戏吞吐。480 条计量请求全部正确，完整样本见 [唤醒数据](benchmarks/gate-dual-weaknet-20261201/native-idle-wakeup.json)。

| 指标 ms | 修前 1 | 修后 1 | 修前 2 | 修后 2 |
| --- | --- | --- | --- | --- |
| 入队→peer P50 | 6.422 | 0.157 | 5.846 | 0.137 |
| 入队→peer P99 | 15.058 | 0.568 | 15.058 | 0.799 |
| 入队→回执 P99 | 15.216 | 1.082 | 15.244 | 0.930 |
| API 调用本身 P99 | 0.014 | 0.083 | 0.026 | 0.104 |

回执读出包含 Python 0.1ms 轮询。主动通知增加一次轻量系统调用，因此 API 自身 P99 从约 0.014–0.026ms 升至 0.083–0.104ms，但入队到 peer P99 从约 15ms 降至 0.57–0.80ms。测试不以微秒阈值判正确性，避免把宿主抖动变成门禁。

## 实现与回归证据

1. **Go 新数据一次 Flush。** 裸 KCP 的 `Send` 只入队，`Update` 受内部 `ts_flush` 限制；唤醒 goroutine 不等于发包。初始化时先空 `Update` 建立时钟/cwnd，每次 pump 新成功入队的数据只调用一次原始 Full Flush；没有新数据仍正常 `Update`。不在同批次先 Update 再 Flush，不额外复制 Input 自带的 flush，避免放大 early retransmit。确定性回归验证首包、非 tick 时刻、真实 ACK/拥塞窗口和消息边界；刻意改回双 Flush 的负控会出现重复 PUSH。
2. **固定上游核心，仅公开 Flush。** `internal/kcp` 的六个核心文件与 kcp-go v5.6.72 字节一致，带 LICENSE、来源和 SHA-256；本地只增加公开 Flush 的包装及原 MTU 上限常量。未改重传、拥塞算法，没有假 ACK、unsafe 或私有字段反射。升级外部 module 不会自动升级这份核心，必须按 [来源说明](../../infra/network/dualconn/internal/kcp/README.md) 一起核对。不是实验算法 fork，也没有直接替换为会改变消息分段/生命周期的 UDPSession。
3. **Native 命令主动唤醒。** request/cancel/stop 在准入后通知网络线程，合并通知接入原 select；只有网络线程拥有业务 socket。POSIX 用非阻塞 socketpair，Windows 用 loopback socket pair。唤醒对象跨单次连接存活，停止 join 后才 reset/destroy，保留 10ms 定时兜底。DNS 等同步阶段不因此可中断。原始 `roost_transport_*` 的调用方没有这条高层命令队列，不能把这项收益套给全部绑定。
4. **取消队首不阻塞有效尾项。** 已取消/过期请求发出失败事件后直接继续处理队列，仍检查 stop/心跳/期限。修前 192 个取消请求逐个进入空闲等待，尾部有效请求出现 `TIMEOUT_UNSENT`；修后全部取消回调及尾部回执正确完成。红绿日志保留在 `artifacts/gate-weaknet/immediate-wake-20261201/canceled-queue-{before,after}.log`。

此前已修复的协议与恢复边界继续生效：认证 UDP 累计控制不占 KCP 可靠队列；Gate 整帧准入和 TCP 合并写；回复完成后归还 request payload；快照等待有界发送前沿；TCP soft rescue 只补未确认前沿、硬关闭才禁用 bulk TCP；备用 TCP 保留一条未应答探活；接管更新真实期限和关闭原因；native 已可读缓存不额外等 socket。详细契约统一在协议文档，历史失败不在这里重复展开。

`scripts/test-gate-dual.sh` 在最终源码通过：native ctest 8/8、三语言三模式透明承载 9 组、高层 PB/Lockstep/重连 6 组、Robot 4 组，零 SKIP；Go dualconn race、Gateway 定向 race、定向 vet，以及 native benchmark adapter 的整包 race 通过。日志位于 `artifacts/gate-weaknet/immediate-wake-20261201/acceptance-final.log`、`native-adapter-race-final.log` 和 `vet.log`。Windows 唤醒分支经过代码检查，没有 Windows 运行证据；Mac/Linux 插件均实际执行。

## KCP 使用方案与后续边界

[kcp-go 的 Session](https://github.com/xtaci/kcp-go/blob/v5.6.72/sess.go) 在关闭 write delay 时及时 flush；[KCP 官方流控说明](https://github.com/skywind3000/kcp/wiki/Flow-Control-for-Users) 强调 Send 是排队、需要控制 WaitSnd；[最佳实践](https://github.com/skywind3000/kcp/wiki/KCP-Best-Practice) 提到大数据走独立 TCP、按需调度等组合。当前实现采用“及时发送、有界积压、大块分流”，并保留 Session 顺序与续传。

下一步才是按容量做 Check/共享定时调度、批量 UDP syscall，或在带宽、过载、公平性验证后试验 `nc=1`、FEC。Mirror kcp2k 的配置经验基于其对应版本，不能直接推出当前 Go/native 核心应关闭拥塞控制。FEC 增加冗余和修复包形成时间，不是零成本降低 20Hz 稀疏消息延迟。来源和具体取舍见 [KCP 配置与执行边界](../framework/GATE-DUAL-TRANSPORT.md#有界缓存与执行方式)。

20 连接的短时 netem 不是裸机 WAN、移动弱网长稳或生产容量验收。TCP 仍为默认承载；本轮不扩展为纯 UDP bulk 优化，也不宣称解决有序流的全部队头阻塞。Wire v3 需要 Gate 与客户端一起更新。

## 可复核数据

- [本轮全部 92 行](benchmarks/gate-dual-weaknet-20261201/immediate-results.csv)：Go Mac 60、Go Linux 16、native 16；失败与缺失分母均保留。
- [环境、源码和二进制哈希](benchmarks/gate-dual-weaknet-20261201/immediate-results-environment.json)；本机原始输入/回执时间、qdisc、故障和服务器日志分别在 `artifacts/gate-weaknet/{compare,linux,native}-immediate-20261201/`，编排命令在 `immediate-wake-20261201/matrix-commands.json`。
- [native 唤醒 A/B 全样本](benchmarks/gate-dual-weaknet-20261201/native-idle-wakeup.json)；Go 首包和双 Flush 负控证据在 `artifacts/gate-weaknet/small-packet-production-20261201/`。
- [上一轮 v3 82 行](benchmarks/gate-dual-weaknet-20261201/final-results.csv)、[其环境](benchmarks/gate-dual-weaknet-20261201/final-results-environment.json)、[五条休眠影响标记](benchmarks/gate-dual-weaknet-20261201/host-sleep.json)保留修前小包表现与异常；不重复计入本轮。
- [v1](benchmarks/gate-dual-weaknet-20261201/results.csv)、[v2](benchmarks/gate-dual-weaknet-20261201/after-results.csv)、[v3 诊断](benchmarks/gate-dual-weaknet-20261201/v3-diagnostics.json)保留恢复/快照的修前失败。此前 [52 行小包实验](benchmarks/gate-dual-weaknet-20261201/kcp-small-packet.json) 使用更宽的事件 Flush 条件，只作为机制候选，不是当前生产实现的实测预测；[108 行大块候选](benchmarks/gate-dual-weaknet-20261201/kcp-candidates.json) 中未采用的算法改动也保留。

本轮串行计量为 2026-12-01 23:18:48～23:57:41（UTC+8）。`pmset` 日志未发现这段时间的系统休眠/唤醒；逐行墙钟约 24.2～28.2s。源码和二进制最终哈希复核一致；文档在测量期间继续整理，不属于被测代码变更。详见 [环境核对](benchmarks/gate-dual-weaknet-20261201/immediate-diagnostics.json)。

弱网 namespace 已清理，专用 `roost-dual-weaknet` VM 已停止；没有操作其他 VM。

CBM 已完整刷新，generation 为 `2026-12-01T15:59:31Z`；本轮相关路径做过覆盖检查。`stream_transport.cpp` 的条件编译/decltype、C ABI 声明宏、测试默认参数存在局部解析缺口，已直接读取相应范围补证；没有把无记录缺口视为穷尽证明。
