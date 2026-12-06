# 固定百席 Lockstep 正式传输夹具

这是一项测试，不是客户端程序或远程压测入口。正常 `go test` 跳过两个现场测试；无研究标签，不调用历史 benchmark。两臂运行**同一份 Linux 测试可执行文件**；只有传输配置选 `kcp` / `quic`。每臂一场，不重试、挑选或剔除回退席。内存单测不是正式场结果。

## 只在项目专用来宾中开场

外部操作者/专用 runner 管理一次性网络、实际形状和外部取数；Go 测试不创建 namespace，不设置路由/转发，不改 qdisc，不调用旧 `netem.sh`。必须先有 `/etc/roost-dual-weaknet-profile`（root 所有、不可由组/其他人写）和本次自有的网络对。遇到同名已有资源停下，不接管。

| 角色 | namespace | 唯一非 loopback 接口 | IPv4 |
|---|---|---|---|
| Gate / 单房 Match / 父测试 | `roost-ls100-s` | `rdwn-host` | `10.237.83.1/30` |
| 全体玩家 / 子测试 | `roost-ls100-c` | `rdwn-client` | `10.237.83.2/30` |

两端均无 IPv4/IPv6 default route。Go 在开始前检查具名 namespace inode、veth 类型、地址和两端相互的 ifindex/iflink、同一次启动及同一 time namespace。双向 loss5 **登录前就生效**；只读确认两侧 root netem 的 loss 5%、delay 20±5ms、rate 20 Mbit/s、limit 1000（“±5 ms”指设置的 jitter，不是范围保证）。外部 runner 另验证/保留实际配置。不要用普通宿主网络作替代。

父测试启动选择器：`-test.run=^TestLockstep100Fixture$ -test.count=1`，专用 runner 先进入上表中的服务端 namespace。接口：

- `ROOST_LOCKSTEP100_MODE=kcp` 或 `quic`。
- `ROOST_LOCKSTEP100_OUT=/绝对路径/新场目录/raw.json`，必须尚不存在。两次保存到不同目录。
- `ROOST_LOCKSTEP100_SOURCE_SHA256`：外部 runner 已冻结的真实源集 SHA-256。缺失不伪造，单靠原始文件不能确认来源。可执行文件摘要由两个实际进程分别读取 `/proc/self/exe` 计算。

父测试只启动一个 `ip netns exec roost-ls100-c <同一exe> -test.run=^TestLockstep100FixtureChild$ …`。子测试不接受单独运行、远端地址、端口、任意规模或时长。一次性 AF_UNIX socketpair 的对方 PID/UID、父可执行文件、网络/时间 namespace 都经过核对。Gate 在本次服务端 veth 地址上以端口 0 创建有界监听，私有控制通道只分发已绑定的正式 Dual/QUIC 端口与公钥/私有 CA、一次性每席票据。无端口探测，无跨机控制面。普通 TCP 监听也是 veth 本地，普通 TCP 不能通过所选传输的 BeforeACK 核验。票据消费、Gate Principal、Admission、认证 generation 和 Match attach 必须相符；TLS 正常验证证书链、名称、TLS1.3 和实际 ALPN。原始报告不含票据、证书私钥或消息正文。

## 一场做什么

服务端：`gateway.NewTCPServer` + `TCPRuntime`；真实 `ConnectionSession.Admission()` → 实际 `Principal.SessionID`，实时与可靠 sender 都走该 runtime。客户端：每席一条 `PlayerDualType`/`PlayerQUICType` Hybrid，真实 AuthPacket、接收循环、自己的 LockstepBot apply。没有握手重试。只有 100 个不同席的客户端 reader 全部 armed、实际 Gate 已 attach 且认证 lifetime 对上，才共同开钟。未开场仍保留逐席握手、早退和原因，`ready_ns`/`deadline_ns` 不会补造。

- 输入轨迹为编入这个测试二进制的 SHA 锁定 `testdata/trace.bin`，真实单 Match 共 320 Tick；第一帧目标 `ready+25ms`，周期 50ms。40 帧预热；41..200 共160帧是评分区，201..320 继续 Tick。
- 同一批玩家、同一连接还按 20Hz 正常发 200 笔业务输入/席（2s 预热 + 8s；各席相位错开 0.5ms）。ID 100 → 101，9 字节 protobuf fixed64 序号。服务器从已认证席位接纳并实际回包；此回包不等于帧已应用。权威帧仍使用冻结输入，不被这条额外真实上行改写。
- 含等号的业务截止点 `ready+16s`。之后额外观察至 `ready+18s`，两端分别完成尾部路径/网络取样后经私有屏障开始有意关闭。真实取样耗时、每席发起关闭、reader 结束和 Gate stop 都另记。不能把关闭后的证据算进截止前。

## `lockstep100/v1` 原始证据

`clock.start_ns` 是握手前，`clock.ready_ns` 才是 tick/输入的原点。所有业务时标都在同一 Linux boot/time-namespace 的 CLOCK_MONOTONIC，不用 wall clock 计算单程延迟。`authority`、`seats[].applied` 分别来自真实服务端提交观察与真实客户端应用回调；snapshot 单列，不补作 applied。客户端 `product_stats` 为 reader 停止后产品自身计数。各席 `client.offered/sent/acks`、`server.input_received/input_accepted` 保留业务序号与观察时间；可重算预热/计量窗口、同一请求的延迟和缺失分母。`sent` 是本地写调用成功，不是 IP 层或对方已交付。未成功的握手、上下行不完整、无回执或迟到事件不得删除。

- `transport`/`negotiated` 来自两端的正式会话观察，不是 CLI。原生紧凑 KCP = 已协商 RD05；QUIC Hybrid 单列实际 TLS ALPN。`Active=1` TCP、`2` UDP；`Mode=3` Hybrid。备用 TCP 读写字节不等于主承载切换。
- 两端分别在截止前约 50ms、截止时及尾段结束读取每席 `Active/Switches`，每个 `*_path` 留 `before_ns` 和 `ns`。`fallback` 表示从建连到双方**最后的有意收尾前样本**中见过 TCP 主承载或累计切换；不靠关闭回调认定。`fallback_by_deadline` 只有截止前有正证据才是 true；两个截止后样本的累计计数和承载都排除接管才是 false；发生在跨界观察间隙的第一次切换为 null。整场策略比较可以包括正常回退，这本身不是丢帧或失败；纯原生组另报。
- `seats[].app.up/down.{bytes,messages}` 为真实客户端应用边界：成功写入/收到的数据包载荷，排除 auth、传输 ACK 与头部；房总数只在 100 个 reader 都有观测时给出。`server.logical_written_bytes` 是正式 Gate 开启有界写诊断后累计的逻辑写出，包括 wire 头/控制，不是物理网络流量。`current_tcp_*` 是该次观察的当前连接诊断计数，非所有历史 socket，更非 IP 总量。
- `network_raw.up/down.{pre,ready,deadline,tail}`：每方向本地只读 `tc -s -j qdisc` 和命名空间 IPv4 内核计数，记录读取前/后单调时间；不是原子双向快照。外层在整次调用前后另取数，保留原始 raw，再写带实际配置与方向计数的 `measured.json`。不要把 root qdisc/L2 字节当成 IP 字节，不把全场含登录/关闭的流量说成场内计量窗，不把总 IP/100 说成逐席测量值。丢包率以真实计数为准，不假定恰好 5%。

### 固定两场的执行与复核

在干净的同一 Git 提交构建 `./scripts/qa/lockstep100` 的普通 Linux/arm64 Go 测试程序（不加研究标签），命名为 `release100.test`。`build.json` 的 `source_sha256` 采用 `git ls-tree -rz --full-tree HEAD` 原始输出的 SHA-256（须保留 NUL 分隔符），`binary_sha256` 取实际可执行字节，另列 Git 提交与构建工具链。将它们与本目录的 `run_pair_linux.py` 放进专用来宾内一个全新的私有目录，先校验传入文件摘要；不要从共享工作树边改边测。

`python3 run_pair_linux.py --preflight` 只检查实际双向内核配置并回收本次命名空间；`python3 run_pair_linux.py --run` 在该私有目录顺序新跑一场 KCP、一场 QUIC。它不接受目标地址、席位数或带宽参数，也不用旧夹具的清理入口。保存两份原始证据后，用 `python3 verdict/verdict.py results/kcp/measured.json results/quic/measured.json` 独立复判。退出 0/1/2 分别为通过、已见失败、证据不足；参见[字段与口径](verdict/README.md)。

`raw.json` 本身不是性能结论或通过证据；与外部网络记录和离线审计结果一起看。所有未测项与非零退出都保留。
