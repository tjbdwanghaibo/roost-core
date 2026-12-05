# DL1 会话房：真实 TCP 交付回归与本机基准

在仓库根目录运行本包。测试自行在 `127.0.0.1:0` 监听并填满一个 `service/relay.NewServer`；人数**含房主**，100 人对应 99 个广播收件人。只需回环 TCP，不启动外部服务，不读写已有弱网实验。普通模式与 `session` 各自使用 `rt1.` 和 `DL1\n` + `rt2.` 握手；票据由生产 `token.Sign` 签发，验签、房间路由、在线/保留席位、发送队列及写线程均取生产实现。外部 Lobby 验权 RPC 是本地回调，并非 Lobby 部署验收。固定线客户端独立实现 DL1 元数据，不使用服务端账本作为预言机。

```sh
go test -mod=readonly -count=1 -v ./internal/relaydeliverytest
go test -mod=readonly -race -count=1 ./internal/relaydeliverytest
go test -mod=readonly -run '^$' -bench '^BenchmarkRelayDeliveryTCP$' -benchtime=3x -count=1 ./internal/relaydeliverytest
```

需要审计每一席实际读到的顺序时，可在第一个命令前设 `RELAY_DELIVERY_SEAT_LEDGER=1`。`timeline` 按到达顺序：负数为已核对并应用的第几笔操作，正数为该席显示的位置版本（例如 `4 -1` 是先显示版本 4，再应用操作 1）。基准默认不打印逐席轨迹。

## 已实跑的本机样本

2026-12-04，Apple M5、darwin/arm64、Go 1.27.3。一次编译的同一非竞态测试二进制（SHA-256 `4770ecf5bfdd6eaa89e92fb8fb3a93777e4a200cbdb71b4e81535b869bdd781d`）运行 30/30 组合与 30/30 基准（每项 3 次）。[逐席原始输出](testdata/tcp-session/ledgers.txt) 保留 1114 条时间线（含受控慢席对照），另有[完整基准](testdata/tcp-session/benchmark.txt)、[独立 race 结果](testdata/tcp-session/race.txt)、[本包及直接相关生产源码摘要](testdata/tcp-session/source-sha256.txt)。

100 人混合轨迹中，两条路径每轮同样应用 198 笔事件；旧协议显示 1188 个位置，DL1 三轮平均显示 995.3 个、服务器实际替换 192.7 个。**版本数减少不等于字节数减少**：此小报文轨迹的每轮平均下行 RS 总量为旧协议 180576 B、DL1 277918 B。受控慢席的 DL1 记录正是 `[1 4 -1 8 -2 12]`，并非据入站操作推算。普通快席的调度、合并率和延迟随本机负载而变；这些是一次明确条件下的样本，不是性能门槛。

**通过条件**

- `TestTCPMatrix`：2、8、20、60、100 人 × 操作为主（12 Event）、状态为主（同一个对象键的 12 Latest）、混合（12 Latest，位置 4 和 8 之后各一笔 Event）× 原协议/DL1。相同输入的二进制业务正文相同；每席使用独立读端和账本，逐字节核对业务 ID、顺序、内容；DL1 另查连续游标、任期、代次、状态版本，以及房主每笔 `committed`。中间完整值只允许在相邻 Event 之间跳版本；最后一次应用和末值必须在成员不发任何催包的情况下到达。末尾用 Ping/Pong 界定观察区间，检查没有多余游戏帧。
- `TestTCPSlowSeat`：只给一个已接入的真实 TCP 连接加一次可控写暂停，明确等写线程拿走版本 1 再发其余轨迹。快席已完整应用才能放开慢席。受控慢席 DL1 的实际顺序必须为 **1、4、Event 1、8、Event 2、12**（数字为位置版本）；原协议慢席须收到全部 12 个位置和两笔操作。不用发送计数、sleep 或自写替代队列来证明覆盖。
- `TestTCPResumeFromAppliedBook`：成员已应用第 1 笔、尚未 ACK 就断线，确认房主收到离席通知后产生第 2、3 笔。快席继续；成员重新验权回到原槽位，从本地游标续读，核对 `caught_up`，再验证第 4 笔实时操作。重复回放与重复应用分开。
- `TestTCPResumeDiscoversUnseenOfflineStream` 与 `TestGoSDKDiscoversUnseenOfflineStream`：离线后才产生一个全新的严格流，旧流也有新操作；房主提交后不再发包。固定线客户端上行空流 `Resume`，仅对 `resume_required` 返回的名称按本地游标续读（未知为 0）；另一次由真正的 Go SDK 从原槽位存档连接，**应用从不调 Resume，也不告知 SDK 新流名**。逐流检查业务账本，不能以收到 `caught_up` 代替应用。
- `TestGoSDKCatchUpSurvivesHostChange`：真实 Go SDK 当成员，离线积下 20 笔、回房分页追赶到一半时房主把权威转交给第三席。换主期间按旧任期发出的确认和翻页请求都被拒收；新任期确认后 SDK 自己重新发现并续读，补齐历史，再收到新房主提交的第 21 笔。应用不调 Resume、不重连。新房主（固定线）就任时读到自己席位流欠账的 `reset` 边界。
- `TestGoSDKLargeLatestPassesDefaultRelay`：缺省配置的 Relay（单帧 64 KiB），真实 Go SDK 不改缺省值发 96 KiB 的 Latest：分片通过、房主收到完整内容，成员连接保留。
- `TestGoSDKCandidateRestoresPagedAuthorityTail`：真实 Go SDK 当候选，检查点之后的权威尾部 900 条（缺省一页 128 帧，服务端分页）。SDK 不发任何恢复流 Resume，900 条各应用一次，在追平边界 Ready，成为房主后的第一笔提交拿到 `committed`。SDK 上行由旁录的原始字节核对。
- `TestGoSDKCandidateRetriesDeclinedAuthorityEvent`：尾部 300 条，玩法对第 150 条返回 false。SDK 自动从权威游标 149 重取一次，再失败就停，边界到了也不 Ready；玩法恢复后显式 `Resume("authority")`，补齐并成为房主。恢复流上每条 Resume 的游标都是 149，重放与在途帧交错时没有重复应用。
- `TestGoSDKCandidateReadiesAfterRelayAnswersGap`：检查点在第 5 条，候选加载检查点之前就 Resume 恢复流（游标 0）。Relay 回 `gap(5)`、不重放、已排出的边界照旧有效；SDK 在这条 gap 之后仍能 `Ready(15)` 并成为房主。
- `TestTCPProtocolIsolation`：握手能力标识与票据版本不匹配、客户端与房间模式不匹配，均不得顶掉已有效入席的相同账号；有权的正常路径实际收到业务帧。旧房间不接受 DL1 上行，扩展房间不走旧游戏通道。

**基准口径**：每次迭代新建一房，使用未包裹的 TCP 客户端/服务端，执行并校验完整轨迹。`ns/op` 含建房、全部席位握手、收尾；`delivery-us/trace` 是驱动开始本轮广播至所有在线收件人核对终值和事件完成，含房主处理栅栏，不含建连和最终成员 ACK 栅栏。`event-p{50,95,99}-us` 与 `state-p{50,95,99}-us` 为同一进程的单调时钟，从房主发出该条业务帧前，到收件人读出、验证及应用，跨席/迭代合并；被合法覆盖的旧值不伪造采样。不是服务端确切落日志时刻到游戏画面呈现时延。`RS-up-B/trace`、`RS-down-B/trace` 是上下行实际成功读写的 RS 帧字节（含 DL1 信封、提交/应用回执与累计 ACK，排除建连和测试专用 Ping/Pong）；`RS-game-fanout-B/trace` 仅计成员实际收到的 Event/Latest 或等价原协议玩法帧。它们不是含 IP/TCP 头的抓包字节。每个 DL1 房间另把**含握手、栅栏**的全程客户端下行字节与生产 `Server.DeliveryStats().FanoutBytes` 对账。生产 `Replaced` 必须等于应扇出的版本数减实际显示数，不能把拒绝或退席算作优化。`queue-peak-B` / `writing-peak-B` 为本次迭代集合中，服务端记录的单席待写 / 已交写线程字节峰值（含建连，两个峰值不可直接相加）。此处不能推断广域网弱网表现、多机可接管性、CPU/内存上限或上线 SLA。
