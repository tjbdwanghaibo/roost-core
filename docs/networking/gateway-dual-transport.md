# Gate Dual 传输设计与接入

**玩家 Gate 双栈已同源交付。** 本文以 `7fea2655` 冻结的 Gate、生成器和客户端为准：KCP 入口支持 RD05/RD04 及可协商的 Hybrid 换网恢复 RM01；同一 Gate 可另开 QUIC/TLS 入口。Go Robot 分别用 `player-dual` 和 `player-quic`，C++、.NET 和 Unity 的插件要求见第 7 节。这里说的是玩家 RS 接入，不是 `framework/sync/nettransport` 的 QUIC 构件；一个 Session 选一种入口，不在 KCP 和 QUIC 之间切换。

Dual 让一条 Client ↔ Gate 传输 Session 同时管理 TCP 和一条可靠 UDP 链路（KCP 或 QUIC）：小消息优先 UDP，大块与恢复数据优先 TCP；UDP 失效时由既有 TCP 续传全部未确认数据，保留原登录、Binding 与 Sync 订阅，不触发业务断线。实时消息与恢复消息各有一条独立有序通道（lane），只在本通道内等待缺块。共用的物理带宽和接管后的 TCP 拥塞仍会影响两者。

**选择 Dual 时默认使用 KCP**。Gate 配置 X25519 私钥，客户端固定其公钥，无需 TLS 证书。双方在 RH04 握手中协商紧凑编码 RD05，Hybrid 还可协商换网恢复 RM01。可选的 QUIC 入口使用 TLS 1.3、服务端证书与独立端口，需显式选择。两种入口复用 Gate 的业务鉴权、绑定和消息协议。

## 1. 设计目标与分层

Dual 把三个问题拆成三层：Session 解决“同一逻辑连接如何在两条链路间续传”，lane 解决“哪些消息必须互相等待”，TCP、KCP 或 QUIC 负责所在链路上的传输确认与丢包恢复。

```mermaid
flowchart TB
    B["业务载荷：PB / Entity Sync / Room Chunk / Lockstep"] --> S["Dual Session：身份 · 预算 · 期限 · 承载接管"]
    S --> R["实时 lane（Realtime）：独立序号与累计确认"]
    S --> Q["恢复 lane（Bulk）：独立序号与累计确认"]
    R --> U["UDP / KCP 或 QUIC：小消息优先"]
    R --> T["TCP：≥16KiB 消息或 UDP 故障接管"]
    Q --> T
    Q -. "TCP 不可用或 UDP-only" .-> K["独立 Bulk KCP 或 QUIC stream"]
```

业务层仍只看到一条连接：换 Link 不触发重连、不重走登录、不重建 Entity 或 Sync 订阅。服务内部继续经 Core NATS 通信；Dual 不提供跨 Gate 的会话迁移。

## 2. 监听入口与三种模式

原生 TCP、WebSocket、Dual/KCP 和 Dual/QUIC 分别监听。两种 Dual 入口都支持以下三种模式，由客户端声明、服务端校验：

| Dual 模式 | 建立的 Link | 数据承载 | 链路失效时 |
| --- | --- | --- | --- |
| TCP-only（1） | KCP 入口的加密 TCP，或 QUIC 入口的 TLS/TCP | 全部经 TCP | 无 UDP 备用链路 |
| UDP-only（2） | KCP/UDP 或 QUIC/UDP | 全部经所选 UDP 承载 | 无 TCP 备用链路 |
| Hybrid（3） | 同一入口的 TCP 与 UDP | 小消息优先 UDP，大块与恢复 lane 优先 TCP | UDP 故障可由既有 TCP 续传；TCP 不可用时可走健康的 UDP |

KCP Hybrid 经 TCP 建立共享会话身份，UDP 复用同一认证上下文；KCP UDP-only 通过无状态 Cookie 往返确认源地址。QUIC Hybrid 先认证 TLS/TCP，再绑定 QUIC/UDP；UDP 不通时可以留在已认证的 TCP 上，不会改拨 KCP。

**Dual TCP-only 与原生 TCP 入口不是同一种线协议。** Dual 端口始终包含握手、认证加密和会话封装，原生 TCP 客户端不能直连 Dual 端口。Dual 的 TCP 与 UDP 共用同一端口号，部署路由必须把二者送达同一个 Gate 进程。浏览器客户端无原生 UDP，继续使用 WebSocket。

## 3. Session、Link、lane 与序号

| 概念 | 职责 | 作用域 |
| --- | --- | --- |
| Session | 身份、缓存预算、超时、承载切换 | 一条客户端与 Gate 的逻辑连接 |
| Link | TCP socket 或已认证 UDP 路径 | 一个 Session 下的具体承载 |
| lane | 连续确认、乱序缓存、消息重组与交付顺序 | 一个 Session、一个方向中的一条通道 |
| epoch | 本次路径使用 UDP 主承载（1）或 TCP 接管（2） | 标识当前主承载 |
| path generation | KCP Hybrid 最近一次通过认证的新主路径，初始为 0 | 两端按代次更换记录密钥；同代的备用 TCP 共享该代次 |

每个 Session 的每个方向拥有**实时（Realtime）**与**恢复（Bulk）**两条可靠有序 lane，各自从 1 开始独立分配序号。同一 lane 跨 TCP 和 UDP 发出的数据共用该 lane 的序号，换 Link 不清零。

同一 lane 内严格保序（例如恢复 lane 缺失第 2 块时，第 3 块必须等待）；跨 lane 之间没有顺序依赖，实时 lane 可独立交付。RS 下行推送 Seq 按 Gate 写入次序分配，跨 lane 到达时不保证递增，业务状态依赖须继续使用领域帧号与版本号；客户端上行请求走实时 lane，Gate 对请求 Seq 的递增校验不变。

## 4. 可靠交付、流控与大/小消息分流

### 4.1 累计确认与对端未读背压

发送端缓存不可变的未确认块，接收端去重、暂存乱序块，并只对每条 lane 的连续前缀做累计确认；一条应用消息的所有分块收齐后才整体交付，不同 lane 的消息字节不会交错。控制 ACK 不进入 KCP 有序队列，丢包由后续控制消息或 Data 帧的累计确认补齐。

三种“完成”语义需严格区分：

- `WriteMessage` 返回 nil：数据已进入有界传输缓存，不代表对端收到；
- Dual 累计确认：对端传输层已收到连续前缀，不代表业务执行完成；
- 业务 PB 响应或领域确认：按对应业务协议解释。

每条消息头携带 `held` 字段，报告对端在该 lane 已确认但应用尚未读走的块数。发送方将“未确认 + 对端已确认未读 + 本次写入”统一计入协商的 `max_buffered_bytes` 与 4096 块上限，满载时在 `Write` 上阻塞等待写期限，避免写爆对端接收缓存。对端读走至少 1/4 缓存或 1024 块后主动补发确认；Go 发送方在任一写入受阻期间，按探活间隔向每条仍有对端占用的 lane 发 Ping 获取最新 `held`，防止已读空的恢复 lane 阻塞实时写入。

### 4.2 Hybrid 的大块与小消息分流

承载选择与通道顺序选择相互独立：消息长度决定默认 Link，写入 API 决定所属 lane。

| 写入方式 | 所属 lane | Hybrid 初始承载 |
| --- | --- | --- |
| `Write` / `WriteMessage`（总长 < 16KiB） | 实时（Realtime） | KCP/UDP 或 QUIC/UDP |
| `Write` / `WriteMessage`（总长 ≥ 16KiB） | 实时（Realtime） | TCP |
| `WriteBulkMessage` | 恢复（Bulk） | TCP（无论消息大小） |

普通大消息不会因体积自动改走恢复 lane，避免同一业务流内消息无意乱序。混用双 lane 时必须通过 `WriteMessage` / `WriteBulkMessage` 整帧写入完整应用消息，不能拆写包头与正文。

TCP-only 或 Hybrid 接管到 TCP 后，两条 lane 共用同一物理 TCP 流，逻辑 lane 无法消除内核 TCP 队头阻塞。UDP-only 或 TCP 不可用时，KCP 入口的两条 lane 使用独立 KCP 实例（Bulk KCP 按需创建），QUIC 入口使用同一 QUIC 连接的两条双向 stream；两条 lane 继续共用 Session 总预算。

## 5. 链路切换、关闭与快照恢复

### 5.1 故障接管与关闭语义

| 异常情形 | 处理方式 |
| --- | --- |
| UDP 停滞达到 `failover_timeout`，或在途 KCP 业务数据满足下文的提前接管条件，且既有 TCP 有活性 | 原 TCP 接管（epoch=2）并重发未确认数据。显式网络变化通知可触发下一次新路径验证 |
| TCP 大块确认软停滞、UDP 仍健康 | 将当时已排队未确认前沿经 KCP 补发一次，迟到 TCP 副本去重，后续大块仍可继续尝试 TCP |
| TCP 明确关闭或记录认证失败、UDP 仍健康 | 停用该 TCP，未确认与后续数据改走 KCP。新的 Hybrid 路径完成备用 TCP 认证后可以恢复大块分流 |
| 换网导致旧 UDP 和 TCP 都失效 | 已协商 RM01 的 KCP Hybrid 在有界窗口内验证新 UDP 或新 TCP。Gate 继续使用原 Session |
| UDP 发送临时错误（如 `ENOBUFS`）或 ICMP 读错 | 按普通丢包交由 KCP 重传，仅 socket 关闭视作 UDP 不可用 |
| 超过 `session_timeout`、协议错误、接收预算耗尽或 Gate 退出 | 结束逻辑连接，触发上层业务断线回调 |

默认 `failover_timeout` 为 **750ms**，主链探活间隔为 `min(100ms, failover_timeout/4)`。紧凑模式备用 TCP 的例行探活按故障期限发送，同时最多挂一条。默认 `session_timeout` 为 **10s**，也是检测到双链失效后保留 Session 等待恢复的窗口。跨新 Session 的业务重试仍需业务幂等键。

支持 RM01 的 KCP Hybrid 在**有 KCP 业务段在途且 UDP 持续静默**时可以提前接管。保护时间取 `3 × 平滑 RTT + 4 × RTT 偏差 + 20ms`，常规下限 200ms，无样本时用 250ms，均受配置的 `failover_timeout` 封顶。静默达到保护时间的一半时，客户端或 Gate 可在 UDP 和备用 TCP 上分别发探测。只有备用 TCP 回应本轮探测且 UDP 到期仍然静默，才提前转发到原 TCP。静默期间收到的新 UDP 记录会使旧探测凭据失效，空闲连接沿用例行探活。

若备用 TCP 已明确关闭且 UDP 上的业务段仍无进展，达到保护时间后客户端可提前开始认证新路径。两条链均仅表现为静默时，按配置期限判断。自动恢复在保护时间内等候新 UDP 的第一条认证挑战，收到挑战后可以在原握手的绝对期限内等到 Ready，适应新网络更长的往返时间。无响应则尝试新 TCP。系统主动通知换网时保留完整的 UDP 验证预算。

Go 端 `Conn.Close` 为优雅关闭：立即拒绝新的 `Read`/`Write`，在 `min(session_timeout, 2×failover_timeout)` 预算内尽量将已写入数据送到对端再发 Close 帧；对端收到 Close 或 TCP EOF 时会先交付已收齐的数据再返回 `io.EOF`。`Listener.Close` 与 native / C# 释放传输直接中止不等待排空。

### 5.2 KCP Hybrid 从 Wi-Fi 切到蜂窝网络

1. 客户端收到系统路由变化通知后，在新的源地址或默认路由上开 UDP socket，用原 Session 的恢复密钥证明身份。Gate 回送绑定新源地址和本次随机数的短时 Cookie，确认返回后才切换路径。任意新地址发来的普通数据包不能改写绑定。缺少平台通知时，旧双链均无进展也会触发客户端恢复拨号。
2. 新 UDP 验证成功，两端启用新一代记录密钥与 KCP 实例，再接入同代备用 TCP。若备用 TCP 在确认前暂时不可达，UDP 继续交付，客户端按 1、2、4、8 秒退避重拨，间隔上限 8 秒。若备用 TCP 已发 Confirm 却未收到 Ready，继续使用健康 UDP，下一次换路再建新代，避免同代重复接管。如果新 UDP 不通或其最终 Ready 丢失，客户端使用**更高一代**的新 TCP 接管。重复 UDP Confirm 只补发 Ready。
3. Gate 等到客户端在新 UDP 上发来第一条可认证的数据或控制记录，再提交新一代的 KCP 业务数据。这证明客户端已经安装 Ready，也给 Gate 机会先收下客户端的累计确认，避免旧大块抢占新 KCP 首个发送窗口。认证 ACK、Ping 和 Pong 可以先通过。
4. 两个方向、两条 lane 各自保留序号、累计确认、未读窗口和接收去重状态。已发送但未确认的块用原序号重新提交。Gate 继续用同一条上层连接，玩家的登录、Binding、订阅和正在等待的业务回执随之保留。换路期间可以短暂停帧，模拟仍受基线和输入依赖约束。

两种链路以及新源地址的恢复流量必须能到达**仍持有原 Session 的 Gate 进程**。按客户端源 IP 做粘性路由的多实例部署应为恢复提供可返回原进程的地址。旧端、单承载模式、主动退出、恢复超时和 Gate 重启按原连接生命周期处理。Go 端用 `Stats().KCPMigration` 判断是否协商了 RM01。

### 5.3 快照恢复、后台下载与屏障

**登录首包顺序。** Gate 将认证回执写入实时通道，等对端传输确认它已进入接收队列，再注册会话、允许并发推送并执行 `AfterACK`。这样，另一条 lane 上的 Lockstep 追帧和快照都只能在认证回执之后交付。所有 Dual 承载共用该一次性屏障，等待受握手超时和连接关闭约束。普通单流 TCP 和 WebSocket 由字节流顺序保证首包。

- **强制恢复**：缺基线或已失步的客户端必须依次完成“完整快照校验与安装 → 追帧 → 接收实时帧”。通道隔离保护心跳、恢复进度等独立消息不被大块拖慢，但不改变模拟状态依赖；恢复完成前业务应冻结或拒绝依赖局内状态的操作。
- **后台下载检查点**：已有有效基线的客户端可通过 `SnapshotConfig.DownloadSender` 与 `StartSnapshotDownload` / `SpectatorSnapshotDownload` 在后台下载完整检查点，同时继续接收实时帧，接线见 [Sync 手册](../core/sync.md#下发客户端恢复与后台检查点下载)。
- **嵌入接入的恢复 lane 与屏障**：嵌入模式的 `PushLockstepSessionWritten` 走恢复 lane，并在写锁外经 `PaceBulkWrites` 将恢复前沿未确认字节控制在 **65,664B**（4 × 16KiB 块加记录头）以内。由于双 lane 互不等待，Match 发完最后一个快照分块后会调用 `ReliableFlusher.FlushReliable`（对应 `Conn.FlushBulkWrites`），等对端确认全部分块后再切回实时帧，避免实时帧提前到达而被客户端丢弃。
- **独立 Gate 边界**：独立 Gate 的 NATS 内部出站通道不变，`wiring/gate.Transport` 沿用原有快照节流，不具备嵌入 Written 路径的端到端客户端确认分页与双 lane 屏障。

## 6. 预算、调度与安全

### 6.1 预算与执行模型

两条 lane 共用 Session 预算，不因分通道翻倍：

| 参数 | 默认值或规则 |
| --- | --- |
| 每方向缓存上限 | 4MiB，最多 4096 块 |
| 单块 payload 上限 | 16KiB |
| 每个 Dual 入口的驻留预算（`resident_bytes`） | 默认 256MiB，计入会话收发缓存和传输队列预留。KCP、quic-go 与内核还各自持有窗口和缓冲。 |
| TCP/Hybrid 每 Session 中转预留 | 181,104B（纯 UDP 不占此项；256MiB 仅按此项约容 1482 条，`max_sessions=4096` 需按实际内存调大） |
| 活跃 QUIC 的额外中转预留 | 两条 stream 合计 197,004 B，Hybrid 同时保留 TCP 队列，每条共 378,108 B。默认 256MiB 仅按固定预留最多容纳 709 条这类连接，业务缓存还会消耗同一预算。 |
| Bulk 发送为实时消息预留的容量 | `min(16KiB + 32B, max_buffered_bytes / 4)` |
| 单条 KCP UDP 记录上限 | 1200B（KCP MTU 1152B，加上认证与会话封装后不超过 1200B） |
| KCP 参数 | `NoDelay(1, 10, 2, 0)`，收发窗口 128/128，定时推进 10ms，原生 KCP 处理 ACK/UNA 与重传，保留拥塞控制，无主动冗余与 FEC |

Go 会话由单 run 协程驱动，写入唤醒并按需立即 Flush；native 网络线程独占 socket、KCP 与加密计数器，由事件/wake 与 10ms 定时器共同驱动，应用停读时不会空转忙等。Go 固定封装的 KCP 来源与升级说明见 [KCP 依赖说明](../../infra/network/dualconn/internal/kcp/README.md)，native 第三方依赖见 [third_party](../../client/cpp/third_party/README.md)。

### 6.2 安全与观测

以下密钥和记录规则仅针对 KCP 入口；QUIC 使用第 7.3 节的 TLS 身份验证。KCP 客户端固定信任服务端 X25519 公钥（不接受未认证应答下发的新公钥），服务端私钥由安全配置注入。握手用 BLAKE2b，数据记录用 XChaCha20-Poly1305 AEAD，UDP 经无状态 Cookie 防放大并先验签再入 KCP，1024 宽度的滑动窗口防重放，已绑定会话只接收绑定源地址的 UDP 包。握手限流按入口拆分（TCP 握手、UDP open、UDP confirm 各 1000 次/秒），UDP 垃圾包不会挤占 TCP/Hybrid 握手配额。传输加密不替代 Account 票据与业务 Binding，临时客户端密钥配静态服务端私钥不提供历史前向保密，密钥轮换需重新建连。

Go 的 `dualconn.Conn.Stats()` 与 Robot 的 `DualStats()` 可区分**入口**（`QUIC`）、**请求模式**（`Mode`）和**当前主承载**（`Active`）。例如 QUIC Hybrid 接管到 TCP 后，`QUIC` 仍为 true。`UnacknowledgedBytes`、`PeerUnreadBytes` 与 `OldestUnacknowledgedAge` 用来分辨未确认和对端未读积压；它们不是物理链路流量或业务延迟。

KCP 入口另看 `CompactKCP`（是否协商 RD05）、`KCPMigration`（是否协商 RM01）、`PathGeneration`，以及启用 `Diagnostics` 后的 `KCPSentSegments` / `KCPRetransmits`。`Migration` 记录客户端换网尝试、失败、最近触发原因、结果与拨号用时；两端的 `Migration.ReplayedBytes` 分别统计新代 KCP 路径上重新提交的业务字节。真实停帧应按客户端最后一帧到下一次可用模拟帧计时。

## 7. Gate 配置与客户端接入

### 7.1 Gate 配置

已有独立 Gate 的工程先用同版本生成器执行 `roost project sync`；从嵌入模式拆出独立 Gate 才需要 `roost add gate`。生成的独立 Gate 可同时开启 `player_access.gate.dual`（KCP）和 `player_access.gate.quic`（QUIC），如下例所示。不需要的入口省略或留空 `addr`，不必提供相应凭据。

```yaml
player_access:
  gate:
    dual:
      addr: "0.0.0.0:7400"
      private_key: "<从安全配置注入的 32-byte hex 私钥>"
      max_sessions: 4096
      max_sessions_per_ip: 128
      max_buffered_bytes: 4194304
      resident_bytes: 268435456
      handshake_timeout: 5s
      failover_timeout: 750ms
      session_timeout: 10s
    quic:
      addr: "0.0.0.0:7500"
      tls_cert_file: /run/tls/fullchain.pem
      tls_key_file: /run/tls/privkey.pem
```

生成的嵌入式接入不能照抄上面的 `dual` 段：已启用 `player_access.tcp` 时，可以配置 `player_access.tcp.quic` 增加 QUIC 入口；`player_access.tcp.dual` 是封闭的空保留段，不接受 `addr`、`private_key` 等子键，不能用来开启 KCP。

- `dualconn.GenerateKey()` 生成配套的私钥与公钥 hex；私钥仅存于 Gate，公钥与 Dual 监听地址通过部署配置分发给客户端（Account 发现不携带 Dual 字段）。
- `ValidateConfig` 与启动期共用 `gateway.ValidateTCPConfigSection`，校验字段格式、端口不与原生 TCP/WebSocket 冲突，以及 `max_buffered_bytes` 足以容纳最大合法 RS 帧（按 bulk 通道扣除实时预留后计算下限：`最大帧 + 分块头 + 16KiB + 32B`）。
- 在 Go 代码中自行装配 `gateway.TCPConfig` 可设置 `Dual` 和 `QUIC` 字段；这与生成服务接受哪些 YAML 键是两回事。独立 Gate 可分别读 `GateMod.DualAddr()` / `GateMod.QUICAddr()`。
- 上线前用生成服务的 `--check-config` 验证配置和 QUIC 证书/私钥可读、匹配。给每个启用的端口同时开放 TCP/UDP；负载均衡须让原链路和换源后的链路都回到持有 Session 的同一 Gate。部署配置分发各入口的地址与信任材料，不能从原 TCP 或 portal 的 WebSocket 地址推算。

### 7.2 客户端接入

同一个 Dual 端口支持 `TCP=1`、`UDP=2`、`Hybrid=3`；客户端默认仍连原生 TCP，需要弱网无感接管时选用 Hybrid。

- **.NET / Unity 托管路线**：设 `ConnectionOptions.Host`、`Port` 和 `DualMode`，由 `DualGateTransport` 调用配套的 `roost_client`。KCP 选 `DualProtocol.Kcp`（默认）并给 `DualServerPublicKey`；QUIC 选 `DualProtocol.Quic`，用 `QuicServerName`（默认验证 Host）与可选的 `QuicRootCertificatePem`，不使用 KCP 公钥。Dual 不能与 `WebSocketUrl`、`TransportFactory` 或 `PumpDriven` 并用。Unity 原生路线分别调 `NativeGameClient.ConnectDual` / `ConnectQuic`。
- **C++ / C ABI**：低层原 TCP 仍用 `client.connect(address, port, ticket)`；Dual 调用 `client.connect_dual(address, port, ticket, ROOST_DUAL_HYBRID, public_key)`（`client.active_link()` 查询主承载）；高层 `game_client` 通过 `connection_ticket.mode` / `server_key` 透传；C ABI 提供 `roost_connect_dual`、`roost_active_link` 与 `roost_transport_*`，须使用支持 Wire v4 的插件。
- **Go Robot**：配置 `transport.PlayerDualType` 与 `transport.PlayerDualConfig{ServerPublicKey, Mode}`，通过 `transport.DialPlayerDual` 或 `robot.RegisterPlayerDualDialer` 接入。

Go 用 `PlayerConn.NotifyNetworkChanged(ctx, nil)` 走新的默认路由，也可传入本机新源地址。C++ 用 `game_client::notify_network_changed()`，Unity 和托管 .NET 用 `NotifyNetworkChanged()`。Go 等待本次尝试完成，原生接口返回能否将通知交给网络线程。业务继续使用原连接收发。

Unity 的 Android/iOS 前台 Driver 默认识别 Wi-Fi 与蜂窝之间的切换，以及临时离线后重新上线。同类网络切换可由宿主的平台路由监听器补充。接线与开关见 [Unity 移动端接入](../../client/unity/README.md)。

### 7.3 可选 QUIC 与 TLS/TCP 入口

在独立 Gate 的 `player_access.gate.quic` 或嵌入 Game 的 `player_access.tcp.quic` 下配置 `addr`、`tls_cert_file` 和 `tls_key_file`。地址为空时关闭该入口。只有生成的独立 Gate 还可以同时配置 `player_access.gate.dual.addr` 提供 KCP，两个入口分别占用一个端口号；生成的嵌入 Game 不能通过 YAML 开启 KCP。每个 Hybrid 端口的 UDP 和 TCP 以及重新接入的流量都要路由到同一个 Gate 进程。

QUIC 在 UDP 数据报上用 TLS 1.3 建立密钥，备用 TCP 也使用 TLS 1.3。客户端验证证书与服务名，两条链路协商同一 ALPN `roost-dual-quic/1`。Hybrid 使用最初的 TLS 导出密钥和新握手的证明绑定两条物理连接，然后只向 Gate 暴露一个业务 Session。UDP 被阻断时可以从已认证的 TCP 启动，证书错误则终止握手。游戏票据仍负责业务身份认证。

两条双向 QUIC stream 分别承载实时和大块 lane。Hybrid 模式的大块优先备用 TCP。Go Robot 可用通用 `NotifyNetworkChanged` 或 `MigrateQUIC`；原生与 Unity 使用上节接口。新 UDP 路径验证成功便保留 QUIC 连接和 stream。Hybrid 也可凭新 TLS/TCP 的握手证明及递增代际挂回原 Session，续传未确认块。恢复依赖原 Gate 仍持有 Session，主动退出、超时和进程重启会结束该 Session。

Go Robot 选 `transport.PlayerQUICType`（`player-quic`），可通过 `transport.Config.TLSConfig` 指定 `ServerName` 和私有 `RootCAs`，默认使用系统信任根。IP 拨号但证书签给域名时，要验证证书上的域名；不能用跳过校验来解决名称不匹配。

**客户端升级边界：** 默认 `ROOST_WITH_QUIC=OFF` 的同版本插件保留原 TCP、KCP 和已协商的 RM01，不支持连接 QUIC 入口（包括其 TLS/TCP-only）。`ON` 才在同一插件增加 QUIC；`roost_has_quic()` / Unity `NativeClient.SupportsQuic` 检查的是已加载库的功能，不是服务端的配置。网络 ABI 仍为 2，但旧 ABI 2 插件可能没有新增导出，不能只升级 DLL 或 C# 绑定。WebGL 仍走 WebSocket；`--managed-only` 包本身没有 Dual 插件。见[插件构建与交叉编译](../../client/cpp/README.md#构建-quic-插件)及 [Unity 包与平台](../../client/unity/README.md#构建可导入包)。

### 7.4 两层 ACK 与流量

| 层级 | 确认对象 | 用途 |
| --- | --- | --- |
| KCP 或 QUIC | KCP 的段序号，或 QUIC 已收到的包号范围 | 链路内重传与拥塞控制。QUIC ACK frame 可以与数据同包，纯 ACK 包本身不要求对端再确认。 |
| Dual Session | 每个方向、每条 lane 连续收到的块序号 `ack`，以及仍在接收缓存的块数 `held` | 释放重放缓存、限制慢读者、切换链路时继续交付，接收端按 `seq` 去重。 |
| 游戏业务 | 具体请求的响应或输入回执 | 由 handler、Lockstep 或 Room 业务协议定义。 |

以实时 lane 为例，最新会话确认是 99，随后 QUIC 已经确认过承载第 100 块的数据包。如果此时切到 TCP，发送端仍会重放第 100 块。接收端若已收过该块会按序号去重，再带回最新确认。QUIC 在同一连接内验证新路径时，由 QUIC 保留流偏移与包恢复状态。

原有 KCP RD04 将 `seq`、`ack` 各编码为 8 字节，位于加密载荷中的 32 字节 Dual 消息头。KCP 协商 RD05 后的内层消息体，与 QUIC stream 和备用 TLS/TCP 固定使用的紧凑消息体相同。QUIC 不执行 RH04 协商，也不使用 RD05 外层记录。KCP 自带消息边界，省去流帧的 2 字节长度。独立的 Dual ACK 可直接走经过认证的 UDP 控制记录。QUIC 入口由流帧承载同一套会话语义，长度占 2 字节，标志占 1 字节，DATA 的 `seq`、累计 `ack` 和 `held` 使用变长整数。当三个整数都小于 128 时，DATA 的 Dual 头是 6 字节，独立 ACK 是 5 字节。这些数字只含 Dual 编码。QUIC stream、QUIC 包保护、UDP 和 IP 的开销另计。

紧凑 KCP 与 QUIC 在反向 DATA 上捎带同 lane 的累计确认。累计推进 4 块可立即发独立 ACK，较少的块在 `min(20ms, failover_timeout/8)` 后由调度器发出。KCP 的待发送队列仍有数据时保留独立 ACK，避免拥塞窗口挡住回执。RD04、TCP-only 及已由 TCP 接管的会话沿用即时的 **Dual 会话确认**，不是额外的 KCP 段 ACK。QUIC 的包级确认及密钥协商见 [RFC 9000](https://www.rfc-editor.org/rfc/rfc9000.html#section-13.2) 与 [RFC 9001](https://www.rfc-editor.org/rfc/rfc9001.html)。

**KCP 段确认完全交由原生实现。** Go 收包使用本地固定版本的 `Input(..., false)`，Native 使用 `ikcp_input`；不再采用每包或每批收包后额外触发 ACK-only 刷新的策略，也不暴露运行时 KCP 调参接口。原生 KCP 自身仍按正常输入、发送与周期更新输出 ACK/UNA，并处理快速重传与超时重传；“无自定义快 ACK”既不表示没有 ACK，也不意味着每个 ACK 都固定等待 10 ms。上面的 Dual 累计确认和业务回执属于另外两层。

**Gate KCP 不主动重复发送数据报。** 不发送保护性小包副本，也不捎带旧 KCP 段；传输层丢包由原生 KCP 重传恢复，换路时未确认的 Dual 块按原序号续传。哪些游戏信息需要业务冗余由玩法语义决定：Lockstep 可在新广播中回带前两帧，Room 的输入边沿和依赖基线的状态增量则不能当作可随意重复的数据包。当前原生 KCP 基线、旧调参接口迁移及分玩法验收方法见[Gate 原生 KCP 基线与分玩法验收](kcp-native-room-lockstep.md)。

## 8. KCP 线协议与紧凑包头

RH04 的 Open / Confirm 在已签名的第 92～95 字节中用 `RC01` 声明紧凑编码能力。支持该能力的 Gate 在 Ready 的 `failover_ms` 最高位确认。两端验证握手并确认该标志后，整条 Session 固定使用 RD05。对端运行旧版时继续使用 RD04。Go 的 `Conn.Stats().CompactKCP` 可检查本次结果。

KCP Hybrid 可额外在 TCP Open 的第 56～59 字节声明 `RM01`，Gate 在 Ready 的 bit 30 确认。网络恢复握手使用独立的 128 字节认证控制报文。只有换路时才发送，稳态 RD05 游戏数据包保持原有布局。客户端使用固定的服务端 X25519 公钥，恢复密钥从原 Session 派生。

RD05 把类型、lane、epoch、分块标志合并为 1 字节。DATA 随后写绝对 `seq`、累计 `ack`、`held`，控制帧只写 `ack` 和 `held`。三个整数采用最短无符号 LEB128 编码。0 到 127 各占 1 字节，128 到 16383 各占 2 字节。绝对序号允许两端从任一完整记录恢复解码；丢包、重排和接管均沿用原确认前沿。

外层认证记录包含 4 字节 `RD05`、1 字节 link、1 字节 flags 和一个变长的绝对加密计数器。共享 UDP socket 另带 16 字节 Session ID 供 Gate 分发，已绑定的 TCP 省去该字段。完整记录头进入 AEAD 认证，保留原 16 字节认证标签。只有验证成功才更新防重放窗口。UDP 总长继续受 1200 字节限制。

| 小包示例（序号、累计确认、计数器均在 1～127，held < 128） | 原 RD04 | 紧凑 RD05 |
| --- | ---: | ---: |
| DATA 的 Dual 消息头 | 32 B | 4 B |
| 独立 Dual ACK 的消息头 | 32 B | 3 B |
| 1 字节业务数据经单个 KCP PUSH 的 UDP payload | 105 B | 68 B |
| 单个纯 KCP ACK 段的 UDP payload | 72 B | 63 B |
| 独立 Dual ACK 的完整 UDP payload | 80 B | 42 B |

计数包含 KCP 段头（如有）和 AEAD 标签。IP/UDP 头、以太网帧由下层添加。长会话里整数跨过编码边界后，按实际值增加字节。128 位 UDP Session ID、KCP 流控与两层 ACK 均继续使用。

### 原 RD04 固定编码

<details>
<summary>展开查看握手、认证记录与会话消息字节布局</summary>

以下为协商选择 RD04 时的记录格式。固定宽度整数采用大端序，内部 KCP 段使用小端序。

- **握手（固定 128 字节）**：`RH04` [0:4] | 类型 [4]（Open=1 / Cookie=2 / Confirm=3 / Ready=4） | 模式 [5]（TCP=1 / UDP=2 / Hybrid=3） | Ready 会话超时 u16 [6:8]（100ms 向上取整，其余类型须为 0） | 客户端临时公钥 [8:40] | nonce [40:56] | Cookie 或 Ready 服务端随机 salt [56:88] | 最大缓存字节 u32 [88:92] | Ready failover 毫秒 u32 [92:96] | BLAKE2b-256 认证 MAC [96:128]。
- **密钥派生**：`master = BLAKE2b-256("roost-dual-v4" || X25519_shared || client_public || server_public || nonce)`（拒绝全零 shared）；`session_key = BLAKE2b-256(master || salt || "session")`；`session_id = BLAKE2b-128(session_key || "id")`；四向记录密钥为 `BLAKE2b-256(session_key || "c2s-tcp" / "s2c-tcp" / "c2s-udp" / "s2c-udp")`。
- **加密记录头（32 字节）**：`RD04` [0:4] | Link [4]（TCP=1 / UDP=2） | flags [5] | 保留零 [6:8] | session_id [8:24] | 递增计数 u64 [24:32]，后接 XChaCha20-Poly1305 密文与 16 字节 MAC（AAD 为完整 32 字节头，nonce 为 16 字节零 + 计数大端 8 字节）。UDP `flags=0` 为实时 KCP（conv 取 `session_id[:4]` 小端），`flags=2` 为 Bulk KCP（conv 异或 `0x80000000`），`flags=1` 携带不进 KCP 队列的单条 `epoch=1` 控制消息（Ack/Ping/Pong/Close）。
- **会话消息头（32 字节）**：类型 [0]（Data=1 / Ack=2 / Ping=3 / Pong=4 / Switch=5 / Close=6） | 通道 [1]（Realtime=0 / Bulk=1） | more [2]（0=尾块，1=后续还有分块） | 保留零 [3] | epoch u32 [4:8] | seq u64 [8:16] | ack u64 [16:24] | payload_len u32 [24:28] | held u32 [28:32]（须 ≤ ack 且 ≤ 4096）。

</details>

## 9. 弱网实测摘要与验证入口

以下为历史对照，不是本次双栈冻结版的百席成绩。Wire v4 的 Linux arm64 VM 样本为 20 玩家 × 20Hz，每方向 20ms±5ms 延迟、20Mbit/s 限速；完整矩阵、阶段诊断与复跑参数见[Gate TCP 与 Dual 弱网对照](../performance/gate-dual-weaknet.md)。Room 双向输入/状态、Lockstep 权威帧逐席应用的口径见[分玩法验收](kcp-native-room-lockstep.md#分玩法用带宽判交付)。

| 场景 | 核心表现与取舍 |
| --- | --- |
| 普通丢包（1% / 5% 双向） | Dual 的输入 ACK P99 整体低于 TCP（如 5% 丢包下 Lockstep 约 236～258ms vs TCP 340～348ms），但 KCP 并非零长尾，个别 5% 丢包样本的最大值仍可能高于 TCP |
| 4MiB 后台下载（1% 双向丢包） | 双 lane 隔离保护正在运行的模拟：Dual 目标玩家最大收帧间隔 122～134ms（TCP 227～447ms），输入 ACK P99 115～165ms（TCP 609～1262ms）；整份下载总耗时与 TCP 接近或略慢 |
| 4MiB 强制恢复（1% 双向丢包） | 缺基线时必须等完整快照与追帧完成，Dual 恢复耗时（约 12.5～15.1s）目前慢于 TCP（约 9.1～11.2s），主要受限于弱网单流 TCP 吞吐、64KiB/拍限速与确认背压 |
| 链路中断（UDP 断 4s / 双链路断 1.5s） | 20/20 玩家全部无感完成接管且零提前断线；UDP 中断约 0.8s 恢复（含 750ms 默认检测阈值），双链路全断 1.5s 后最长约 2.5s 恢复收帧 |

本地功能与竞态验证命令：

```sh
scripts/test-gate-dual.sh
scripts/test-gate-quic.sh
go test -race ./infra/network/dualconn ./infra/network/gateway ./framework/sync/lockstep -count=1
go test ./codegen/internal/roost -run 'Test(PlayerDual|GeneratedPlayerDual)' -count=1
```

### 测量口径

下面的历史 20 人样本使用 quic-go v0.65.0，在同一个 4 vCPU Linux arm64 VM 中通过独立的 veth 和 network namespace 连接真实 Gate 与 Go Robot。每档 20 人，每人每秒发 20 条输入。强网不注入额外延迟、丢包或限速。弱网在每个方向分别注入 20ms±5ms 延迟、20Mbit/s 限速，以及 1% 或 5% 的随机丢包。每格独立执行一次，预热 2 秒、采集输入 8 秒、收尾 6 秒。

下表的 P99 从客户端实际将输入入队算到收到对应业务回执（原始报告的 `ack_enqueue_ms`）。流量为两个方向的 Linux netem qdisc 字节数之和，用十进制 MB，包含登录握手、预热、计量、收尾、协议头和经过计数点的重传。每个样本含 3,200 条计量期业务回执。Room 运行 PhysX；Lockstep 以 20Hz 发帧。表内是稳态模拟，各档使用独立随机丢包序列。

| 场景 · 网络 | TCP 流量 MB | KCP RD04 MB | KCP RD05 MB | KCP 节省 | QUIC Hybrid MB | 输入回执 P99 毫秒（TCP / RD04 / RD05 / QUIC） |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| Lockstep · 强网 | 4.22 | 10.78 | 9.00 | 16.53% | 5.99 | 0.51 / 2.10 / 0.51 / 0.46 |
| Lockstep · 1% 丢包 | 4.03 | 10.63 | 8.85 | 16.80% | 5.77 | 144.40 / 142.74 / 123.50 / 133.36 |
| Lockstep · 5% 丢包 | 3.85 | 9.76 | 8.06 | 17.37% | 5.51 | 298.10 / 226.33 / 249.99 / 207.33 |
| PhysX Room · 强网 | 3.23 | 9.85 | 8.00 | 18.83% | 4.96 | 0.79 / 0.71 / 0.43 / 0.46 |
| PhysX Room · 1% 丢包 | 3.10 | 9.81 | 7.81 | 20.44% | 4.99 | 144.81 / 126.24 / 122.03 / 129.18 |
| PhysX Room · 5% 丢包 | 3.27 | 9.37 | 7.79 | 16.88% | 5.07 | 552.40 / 266.90 / 251.77 / 203.34 |

24 格共收到 76,800 / 76,800 条业务回执。6 个紧凑 KCP 档的 120 个客户端都实际协商为 RD05。紧凑编码使本轮每档上下行总字节减少 16.53%～20.44%，六档合计由 60,206,603 B 降至 49,501,047 B（减少 17.78%）。5% 丢包的 Lockstep 样本中，KCP 回执 P99 从 226.33ms 升至 249.99ms；压小包头有稳定的字节收益，单次随机丢包测试不足以判定延迟优劣。这里的 QUIC 为正式 Dual/QUIC Hybrid，包含备用 TLS/TCP 和 Dual 会话确认。

### 紧凑 KCP 的流量与回执

下表为早期紧凑编码演进时的历史版本对照（非当前原生 KCP 确认路径实测），比较加入累计 ACK 合并、备用链路低频探活和 RM01 前后的 KCP Hybrid。每档一轮。120 个客户端均协商 RD05 与 RM01，稳态期间未触发迁移，共收到 19,200 / 19,200 个业务回执。

| 场景 | 上版 → 当前双向流量（MB） | 减少 | 上版 → 当前业务回执 P99（ms） |
| --- | ---: | ---: | ---: |
| Lockstep 强网 | 9.00 → 6.79 | 24.5% | 0.51 → 0.47 |
| Lockstep 1% 丢包 | 8.85 → 6.74 | 23.8% | 123.50 → 124.84 |
| Lockstep 5% 丢包 | 8.06 → 6.60 | 18.2% | 249.99 → 226.39 |
| PhysX Room 强网 | 8.00 → 5.73 | 28.3% | 0.43 → 0.61 |
| PhysX Room 1% 丢包 | 7.81 → 5.88 | 24.7% | 122.03 → 125.19 |
| PhysX Room 5% 丢包 | 7.79 → 5.63 | 27.8% | 251.77 → 292.20 |

六档合计 49,501,047 B → 37,371,387 B，减少 24.5%。Room 5% 丢包档在节省流量的同时出现回执长尾增长。每格的丢包序列独立，这轮结果适合比较量级，延迟分布需多轮采样。

**换源后的第一条业务回执。** Linux 回环上，Go Robot 与真实 Gate 交替交换 24 B 和 20 KiB 的 PB 业务载荷，在上一笔大消息后换到另一个源 IP 和端口。以“换网前最后一条成功回执 → 换网后第一条成功回执”计算，修正 Gate 首包发送时机前后各 20 次，P50 从 159.63ms 降至 0.43ms，P95 从 161.36ms 降至 0.80ms，最大值从 163.41ms 降至 1.07ms。抓包显示修正后 Gate 只在客户端接好新代 UDP 后才发 KCP DATA。20 次首个回执都走 UDP，业务继续使用同一次鉴权和 Binding。这衡量可用新路由上的协议开销；真机搜索蜂窝网络和运营商路由建立的时间要另计。

提前探测实现前，Linux arm64 原生客户端使用默认 750ms 故障检测、5s Session 窗口，三个切网场景各跑五轮。主动通知切换时，10 个 20 KiB 请求的回执间隔为 2.35～2.93ms。仅黑洞 UDP 时，原 TCP 继续交付大块，随后首个 128 B 小包的回执间隔为 750～753ms。两条旧链同时失效且新 UDP 也不通时，在途请求经新 TCP 恢复，回执间隔为 1.535～1.540s。15 轮每轮完成 32 个业务回复和 32 个推送，业务断线回调为零；空闲客户端也能收到换网后的服务器主动推送。

上面的数据用于对照紧凑编码与主动通知换源，不代表最新无通知恢复的多轮结果。当时的 20 人 Go 业务对照、故障首笔、误切 TCP 次数和未通过的尝试见[默认 KCP 与 QUIC 弱网实测](../performance/gate-dual-weaknet.md#kcp-quic-20261203)。

可在已准备好的弱网 VM 上运行以下命令生成新结果。历史二进制的版本以及按方向的计数应随测试结果一起保留。

```sh
python3 scripts/client/weaknet/compare.py --suite full --profiles baseline,loss1,loss5 --repeats 1 --duration 8 --warmup 2 --drain 6 --output artifacts/gate-weaknet/dual-comparison-new
python3 scripts/client/weaknet/summarize.py artifacts/gate-weaknet/dual-comparison-new
```

重跑脚本、VM 配置及逐档指标的计算方法见[弱网压测手册](../../scripts/client/weaknet/README.md)。测试覆盖本地模拟链路，移动设备 Wi-Fi/蜂窝真实换网和移动电耗需另行验证。

## 限制

- 纯 UDP 大快照高吞吐、可丢弃状态 lane、FEC 和跨 Gate 会话迁移尚待支持。切至健康 TCP 后保持该承载，客户端可在路由变化时重新验证 UDP。
- 独立 Gate 经 NATS 的内部通道不透传端到端客户端写回执，上述双 lane 分页确认与屏障仅覆盖嵌入接入路径。
- 弱网对照仅在隔离 Linux VM 上验证了 Go 与 C ABI native 链路，不能直接推导生产公网 WAN、移动蜂窝网、Unity Editor/真机渲染或高并发单机容量上限。
