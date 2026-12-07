# 固定百席 Lockstep 正式传输夹具

这是玩家 Gate 的 KCP Hybrid（含备用 TCP）验收，不是远程压测入口，也不测试房间层 QUIC。每次只跑一场，父子进程使用同一 Linux 测试二进制和固定输入轨迹。所有 100 席都进分母，不重试、不挑选、不剔除回退席。

**普通本机入口（不开场）：** 在仓库根目录运行 `go test ./scripts/qa/lockstep100` 检查内存中的 Match、轨迹和应用逻辑；Linux 上未设置现场环境变量时，父子两个现场测试均跳过。离线裁定回归：`python3 -B -m unittest discover -s scripts/qa/lockstep100/verdict`。这两项都不是正式场成绩。

## 只在项目专用来宾中开场

外部操作者/专用 runner 管理一次性网络、实际形状和外部取数；Go 测试不创建 namespace，不设置路由/转发，不改 qdisc，不调用旧 `netem.sh`。必须先有 `/etc/roost-dual-weaknet-profile`（root 所有、不可由组/其他人写）和本次自有的网络对。遇到同名已有资源停下，不接管。

| 角色 | namespace | 唯一非 loopback 接口 | IPv4 |
|---|---|---|---|
| Gate / 单房 Match / 父测试 | `roost-ls100-s` | `rdwn-host` | `10.237.83.1/30` |
| 全体玩家 / 子测试 | `roost-ls100-c` | `rdwn-client` | `10.237.83.2/30` |

两端均无 IPv4/IPv6 default route。Go 在开始前检查具名 namespace inode、veth 类型、地址和两端相互的 ifindex/iflink、同一次启动及同一 time namespace。双向 loss5 **登录前就生效**；只读确认两侧 root netem 的 loss 5%、delay 20±5ms、rate 20 Mbit/s、limit 1000（“±5 ms”指设置的 jitter，不是范围保证）。外部 runner 另验证/保留实际配置。不要用普通宿主网络作替代。

父测试启动选择器：`-test.run=^TestLockstep100Fixture$ -test.count=1`，专用 runner 先进入上表中的服务端 namespace。接口：

- `ROOST_LOCKSTEP100_MODE=kcp`：唯一接受的现场模式；未设置则跳过，其他值直接报错。
- `ROOST_LOCKSTEP100_OUT=/绝对路径/新场目录/raw.json`，必须尚不存在，不覆盖旧证据。
- `ROOST_LOCKSTEP100_SOURCE_SHA256`：外部 runner 已冻结的真实源集 SHA-256。缺失不伪造，单靠原始文件不能确认来源。可执行文件摘要由两个实际进程分别读取 `/proc/self/exe` 计算。

父测试只启动一个 `ip netns exec roost-ls100-c <同一exe> -test.run=^TestLockstep100FixtureChild$ …`。子测试不接受单独运行、远端地址、端口、任意规模或时长。一次性 AF_UNIX socketpair 的对方 PID/UID、父可执行文件、网络/时间 namespace 都经过核对。Gate 在本次服务端 veth 地址上以端口 0 创建有界监听，私有控制通道只分发已绑定的正式 Dual 端口、固定服务端公钥和每席一次性票据。无端口探测，无跨机控制面。普通 TCP 监听也是 veth 本地；直接以普通 TCP 握手不能通过 KCP 的 BeforeACK 核验，不能冒充 Hybrid 的备用 TCP。票据消费、Gate Principal、Admission、认证 generation 和 Match attach 必须相符。原始报告不含票据、密钥或消息正文。

## 一场做什么

服务端：`gateway.NewTCPServer` + `TCPRuntime`；真实 `ConnectionSession.Admission()` → 实际 `Principal.SessionID`，实时与可靠 sender 都走该 runtime。客户端：每席一条 `PlayerDualType` Hybrid，真实 AuthPacket、接收循环、自己的 LockstepBot apply。没有握手重试。只有 100 个不同席的客户端 reader 全部 armed、实际 Gate 已 attach 且认证 lifetime 对上，才共同开钟。未开场仍保留逐席握手、早退和原因，`ready_ns`/`deadline_ns` 不会补造。

- 输入轨迹为编入这个测试二进制的 SHA 锁定 `testdata/trace.bin`，真实单 Match 共 320 Tick；第一帧目标 `ready+25ms`，周期 50ms。40 帧预热；41..200 共160帧是评分区，201..320 继续 Tick。
- 同一批玩家、同一连接还按 20Hz 正常发 200 笔业务输入/席（2s 预热 + 8s；各席相位错开 0.5ms）。ID 100 → 101，9 字节 protobuf fixed64 序号。服务器从已认证席位接纳并实际回包；此回包不等于帧已应用。权威帧仍使用冻结输入，不被这条额外真实上行改写。
- 含等号的业务截止点 `ready+16s`。之后额外观察至 `ready+18s`，两端分别完成尾部路径/网络取样后经私有屏障开始有意关闭。真实取样耗时、每席发起关闭、reader 结束和 Gate stop 都另记。不能把关闭后的证据算进截止前。

## `lockstep100/v1` 原始证据

`clock.start_ns` 是握手前，`clock.ready_ns` 才是 tick/输入的原点。所有业务时标都在同一 Linux boot/time-namespace 的 CLOCK_MONOTONIC，不用 wall clock 计算单程延迟。`authority`、`seats[].applied` 分别来自真实服务端提交观察与真实客户端应用回调；snapshot 单列，不补作 applied。客户端 `product_stats` 为 reader 停止后产品自身计数。各席 `client.offered/sent/acks`、`server.input_received/input_accepted` 保留业务序号与观察时间；可重算预热/计量窗口、同一请求的延迟和缺失分母。`sent` 是本地写调用成功，不是 IP 层或对方已交付。未成功的握手、上下行不完整、无回执或迟到事件不得删除。

- `transport`/`negotiated` 来自两端的正式会话观察，不是 CLI。只有同一认证代次并已入房、客户端和 Gate 的实际会话都报告 Hybrid 且启用紧凑 KCP，才标记为 `kcp` / `RD05`。路径样本仍保留 v1 的 `quic:false` 兼容字段；单靠这个字段不是 KCP 证据。`Active=1` TCP、`2` UDP；`Mode=3` Hybrid。备用 TCP 读写字节不等于主承载切换。
- 两端分别在截止前约 50ms、截止时及尾段结束读取每席 `Active/Switches`，每个 `*_path` 留 `before_ns` 和 `ns`。`fallback` 表示从建连到双方**最后的有意收尾前样本**中见过 TCP 主承载或累计切换；不靠关闭回调认定。`fallback_by_deadline` 只有截止前有正证据才是 true；两个截止后样本的累计计数和承载都排除接管才是 false；发生在跨界观察间隙的第一次切换为 null。正常回退仍在整场策略的 100 席内，这本身不是丢帧或失败；纯原生组另报。
- `seats[].app.up/down.{bytes,messages}` 为真实客户端应用边界：成功写入/收到的数据包载荷，排除 auth、传输 ACK 与头部；房总数只在 100 个 reader 都有观测时给出。`server.logical_written_bytes` 是正式 Gate 开启有界写诊断后累计的逻辑写出，包括 wire 头/控制，不是物理网络流量。`current_tcp_*` 是该次观察的当前连接诊断计数，非所有历史 socket，更非 IP 总量。
- `network_raw.up/down.{pre,ready,deadline,tail}`：每方向本地只读 `tc -s -j qdisc` 和命名空间 IPv4 内核计数，记录读取前/后单调时间；不是原子双向快照。外层在整次调用前后另取数，保留原始 raw，再写带实际配置与方向计数的 `measured.json`。不要把 root qdisc/L2 字节当成 IP 字节，不把全场含登录/关闭的流量说成场内计量窗，不把总 IP/100 说成逐席测量值。丢包率以真实计数为准，不假定恰好 5%。

### 单场 KCP 的执行与复核

在干净的 Git 提交构建 `./scripts/qa/lockstep100` 的普通 Linux/arm64 Go 测试程序（不加研究标签），命名为 `release100.test`。`build.json` 的 `source_sha256` 采用 `git ls-tree -rz --full-tree HEAD` 原始输出的 SHA-256（须保留 NUL 分隔符），`binary_sha256` 取实际可执行字节，另列 Git 提交与构建工具链。将它们与本目录的 `run_kcp_linux.py` 放进专用来宾内一个全新的私有目录，先校验传入文件摘要；不要从共享工作树边改边测。

专用来宾的 `python3 run_kcp_linux.py --preflight` 会创建、检查并回收隔离网络，**不是本机静态检查**。`python3 run_kcp_linux.py --run` 在全新的 `results/kcp/` 产出一场 KCP 证据。运行器不接受目标地址、传输、席位数或带宽参数。夹具退出成功只表示执行完成。

将该场 `measured.json` 交给离线裁定器：`python3 verdict/verdict.py --single results/kcp/measured.json`。通过要求每一席在截止点前按序、无重复地应用正确的连续 F1..200；评分窗口 F41..200 的分母固定为 16,000，不用快照填缺帧。旧版已保存的 KCP 或玩家 QUIC 单场仍可用 `--single` 独立读取；同源历史双场仍可用 `python3 verdict/verdict.py OLD_KCP.json OLD_QUIC.json` 比较。它只读已有证据，不开第二场，也不把历史结果当作本版成绩。裁定退出 0/1/2 分别为通过、已见失败、证据不足；参见[字段与口径](verdict/README.md)。

`raw.json` 本身不是性能结论或通过证据；与外部网络记录和离线审计结果一起看。所有未测项与非零退出都保留。
