# Gate Dual 传输设计与接入

Dual 让一个 Client ↔ Gate 传输 Session 同时管理 TCP 和 KCP/UDP：小消息优先 UDP，大块优先 TCP；UDP 失效时，TCP 续传未确认数据，保留原登录、Binding 与订阅，不触发业务断线。实时消息与恢复消息分别有序，完整快照仍是恢复模拟的前提。

本文描述当前 **Wire v4** 的实现、设计意图和使用边界。能力位于 `[Unreleased]`，Gate、生成器与客户端须使用同一份源码；原 TCP、WebSocket、内部 NATS/RPC 和 PB / Entity Sync / Room Chunk / Lockstep 业务载荷不变。

## 设计目标与分层

Session 解决“同一逻辑连接怎样在两条链路间续传”；有序通道解决“哪些消息必须互相等待”；TCP/KCP 解决各自链路上的传输。这三层不能混为一谈。

```mermaid
flowchart TB
    B[业务：PB / Sync / Room / Lockstep] --> S[一个 Dual Session：身份、预算、期限、接管]
    S --> R[实时 lane：独立序号和累计确认]
    S --> Q[恢复 lane：独立序号和累计确认]
    R --> U[UDP / KCP：小消息优先]
    R --> T[TCP：大消息或故障接管]
    Q --> T
    Q -. TCP 不可用或 UDP-only .-> K[UDP / 独立 Bulk KCP]
```

业务仍看到一条连接。换 Link 不等于重连，不需要重新发登录请求、重新创建 Entity 或重新建立 Sync 订阅。服务内部仍按既有 NATS/RPC 方式通信；Dual 不提供 Gate 之间的会话迁移。

## 监听入口与三种模式

原 TCP、WebSocket、Dual 是三个独立入口。Dual 自身提供以下模式，客户端在握手中明确指定，服务器验证；它不是凭消息内容猜测 TCP 或 UDP。

| Dual 模式 | 建立的 Link | 数据承载 | 链路失效时 |
| --- | --- | --- | --- |
| TCP-only（1） | 一条 TCP | 全部经 TCP | 没有 UDP 备用链路 |
| UDP-only（2） | 一条 KCP/UDP | 全部经 KCP | 没有 TCP 备用链路 |
| Hybrid（3） | TCP 与 KCP/UDP 同时存在 | 小消息默认 UDP，大块优先 TCP | UDP 失效由既有 TCP 接管；TCP 失效可继续 KCP |

Hybrid 握手经 TCP 建立共享身份，UDP 使用同一 Session 的认证信息。UDP-only 使用 Cookie 往返确认地址。KCP 本身不提供登录身份或业务 Session；这些由外层 Dual 实现。

**Dual TCP-only 与原 TCP 入口不是同一种线协议。** Dual 端口上始终有 Dual 握手、认证加密和会话消息封装。原客户端不能直接连接 Dual 端口。Dual 的 TCP/UDP 使用相同端口号，部署必须把二者路由到同一个 Gate 进程。浏览器继续使用 WebSocket。

## Session、Link、lane 与序号

| 概念 | 管理的内容 | 作用域 |
| --- | --- | --- |
| Session | 身份、缓存预算、超时、承载切换 | 一次客户端与 Gate 的逻辑连接 |
| Link | TCP socket 或认证 UDP 路径 | 一个 Session 的具体承载 |
| lane | 连续确认、乱序缓存、消息重组与交付顺序 | 一个 Session、一个方向中的一条通道 |
| epoch | 初始承载与接管代际 | 识别旧承载数据，避免接管后重复交付 |

每个 Session 的**每个方向**有两条可靠有序 lane，各自从 1 开始分配序号。没有全服共用的全局序号，也不在不同玩家之间互等。上行、下行的序号独立；实时与恢复 lane 的序号也独立。同一 lane 通过 TCP 和 UDP 发出的数据仍共用该 lane 的序号，不会因换 Link 清零。

有序等待本身是正确性要求。例如恢复 lane 的第 2 块缺失，第 3 块必须等它；实时 lane 的消息没有这个依赖，可以独立交付。不能为了降低延迟跳过同 lane 的缺口，也不能让依赖某个快照的增量越过该快照。

KCP 段序号、Dual lane 序号、RS 请求/推送 Seq、业务状态版本是不同概念。RS 下行推送 Seq 按 Gate 写入次序分配，跨 lane 到达时不保证递增，不能据此判断状态缺失；状态依赖仍用领域帧号和版本。客户端上行请求仍走默认 lane，Gate 对请求 Seq 的递增校验不变。

## 可靠交付与回执

发送端缓存不可变的未确认块，接收端去重、暂存乱序块，只确认每条 lane 的连续前缀。一次消息的所有块收齐后才交付上层；半个消息不会与另一 lane 的消息字节交错。

例如接收方已经收到 1、2，确认 2 的包丢了；之后收到 3 并返回累计确认 3，发送方就能释放 1～3，不必再等那条丢失的传输 ACK。若实际缺了 2，即便 3 已到达，累计确认也只能停在 1，缺口仍需补齐。控制 ACK 不进入 KCP 的有序队列，后续控制消息或 Data 的累计确认可以补上丢失的 ACK。这里说的是传输 ACK；不同业务请求的 PB 响应仍各自交付，不能用后一笔响应代替前一笔。

需要区分三种完成：

- `WriteMessage` 成功：数据已进入有界传输缓存，不等于对端收到。
- Dual 累计确认：对端已接收连续数据前缀，不等于业务执行完成。
- 业务 PB 响应或领域确认：按对应业务协议解释，例如请求已处理、某一状态版本已应用。

累计确认只说明对端收下，不说明对端读走。每条消息头带 `held`：该 lane 已确认、但对端应用还没读走的块数（含未收齐的消息前缀）。发送方把这些块的大小记为对端占用，准入按“未确认 + 对端已确认未读 + 本次”不超过协商的 `max_buffered_bytes` 与 4096 块判断。所以慢读者让写方在 `Write` 上等写期限（背压），而不是把对端接收缓存写满后被当作协议错误关掉会话。对端读走至少 1/4 缓存或 1024 块后主动补发一次确认。容量是两条 lane 共用的：Go 任一写入受阻期间，按探活间隔向每条仍有对端占用的 lane 发 Ping，Pong 带回其最新 `held`。不能只探测正在写入的 lane，否则读完的恢复数据仍可能挡住实时消息。等待者按 Session 计数，成功、超时或关闭后退出，最后一个等待者退出才停止按需探测。

Link 续传重发的是相同序号的数据，不是重新调用业务 handler。已有 Session 内的重复数据会被吸收。业务请求超时不会自动撤回已发送的数据，也不意味着服务端一定未执行；跨新 Session 的业务重试仍需业务幂等键。可靠传输受期限和容量限制，不承诺断网无限久后仍保留所有请求。

## Hybrid 的大块与小消息

**承载选择与顺序选择分开。** 消息大小决定优先走哪个 Link；显式的消息用途决定进入哪个 lane。

| 写入方式 | lane | Hybrid 初始承载策略 |
| --- | --- | --- |
| `Write` / `WriteMessage`，总长小于 16KiB | 实时 | UDP/KCP |
| `Write` / `WriteMessage`，总长至少 16KiB | 实时 | TCP |
| `WriteBulkMessage` | 恢复 | TCP，即使该消息较小 |

16KiB 按一次完整写入的总长度判断。普通大消息不会因为大就自动改变 lane；否则同一业务流程的大小消息可能无意中乱序。`WriteBulkMessage` 是传输 API，不解析 PB 或 DAO 内容。

嵌入接入中，Gate 的 `PushLockstepSessionWritten` 使用恢复 lane：快照、随后的追帧、恢复失败通知全部留在这条 lane。普通回复、心跳和实时广播走默认 lane。**两个 lane 之间没有全局顺序保证**；调用方必须显式保持有依赖消息的顺序关系。

Gate 将 RS 头和正文合为一次消息写入。直接使用 `net.Conn` 的调用方若混用 lane，也必须用 `WriteMessage` / `WriteBulkMessage` 写完整应用消息；不能把包头和正文拆成两次写入，再假设另一 lane 不会插在两次写入之间。只用默认 `Write` 的普通字节流调用方仍保持原顺序。

TCP-only 或 Hybrid 接管到 TCP 后，两条 lane 共用同一物理 TCP 字节流。TCP 前部缺段时，后续字节仍要等待，逻辑 lane 无法消除这层队头阻塞。UDP-only 或 TCP 不可用时，两条 lane 分别使用独立 KCP；Bulk KCP 按需创建，避免快照占用实时 KCP 的有序队列，但两者仍共享实际带宽和 Session 总预算。

## 链路切换与断线边界

| 状态 | 处理 |
| --- | --- |
| UDP 无活性，或 UDP 上未交付数据的确认不前进 | 达到 failover 阈值后由 TCP 接管，重发两条 lane 的未确认数据 |
| TCP 大块确认停滞，UDP 仍正常 | 将当时该 lane 的未确认范围经 KCP 补发；迟到 TCP 副本去重 |
| TCP 明确关闭或记录认证失败，UDP 仍正常 | 关掉这条 TCP、归还它的中转预留，禁用该 Session 的 TCP 大块分流，未确认数据及后续消息改用 KCP |
| UDP 发送暂时失败（如 `ENOBUFS`）或收到 ICMP 引起的读错误 | 按丢包处理，由 KCP 重传；只有 socket 已关闭才算 UDP 不可用 |
| 两条 Link 短暂都不通 | 在既有期限内尝试恢复；不因为没有立即收到回执就重建业务 Session |
| 无法在期限内恢复、协议错误、接收预算耗尽或 Gate 退出 | 结束逻辑连接，触发业务断线处理 |

UDP 活性与数据交付进度分开判断；收到探活包不能无限掩盖数据停滞。TCP 软停滞补发只针对记录下来的范围，不在前缀未确认时反复扩大；已经交给 KCP 的块在 TCP 断开后不再重复入 KCP。切换保留两个 lane 的接收序号、乱序块和未完成消息，不重复交付已收到的数据。

Hybrid 的 UDP→TCP 接管完成后保持 TCP，不自动反复切回 UDP；新建 Session 才重新优先 UDP。只有真正断线才进入客户端业务重连流程。换 Link 不增加登录、Binding 或业务 Closed 回调，也不重新计时上层请求期限。

默认 failover 为 **750ms**，探活间隔为 `min(100ms, failover_timeout/4)`；备用 TCP 最多保留一条未应答探活，避免断网时堆积控制消息。Session 默认失活/交付停滞期限 **10s**，由 Ready 协商且必须大于 failover；它不是连接的总寿命，Go 调用方可以进一步收紧。Gate 写期限、客户端请求/心跳期限仍然有效，因此应用期限也必须能容纳切换与 RTT。

Go 的 `Conn.Close` 是优雅关闭：之后本端 `Read`/`Write` 立即返回 `net.ErrClosed`，会话继续把已写入的数据送到对端，直到两条 lane 都被确认或等满 `min(session_timeout, 2×failover_timeout)`，再在 TCP 和 UDP（2 份）上发 Close 消息。对端收到 Close 或 TCP 正常结束时，先把已收齐的数据交给 `Read`，读完才返回 `io.EOF`。`Listener.Close` 是中止，不等待排空。native / C# 释放传输时只发 Close 通知、不等待排空；收到对端 Close 后，已收齐的数据读完再报会话关闭。最后一条消息若要保证送达，靠业务回执，不靠关闭。

续传仅覆盖**同一个 Gate 进程内仍存活的 Session**，不覆盖进程重启、跨 Gate 迁移或新 Session 的请求恢复。

## 快照与模拟恢复

### 强制恢复为什么必须等待

缺基线或已经失步的客户端，必须依次完成“完整快照校验与安装 → 追帧 → 接收实时帧”。输入回执先到只能说明传输可用，不能让本地模拟在未知状态上运行。正式游戏应冻结或拒绝恢复期间依赖局内状态的操作；这不是传输层自动判断的业务权限。

即使回执通道畅通，恢复仍可能等待数秒。通道隔离保护的是独立消息，例如心跳、恢复进度或取消；它没有创造额外带宽，也没有绕过状态依赖。压测在恢复期间持续发输入，是为了观测网络，不能作为“允许玩家无基线操作”的接入示例。

### 已有基线时为什么能继续同步

已有有效状态的客户端可以后台下载一个检查点，正在运行的模拟继续接收实时帧。使用 `SnapshotConfig.DownloadSender` 与 `StartSnapshotDownload` / `SpectatorSnapshotDownload`，通过独立消息路由重组、校验，完成后交给下载回调或缓存。

下载结果不会直接覆盖当前较新的状态，也不会触发恢复追帧。若业务要替换运行状态，需要另行在影子状态重放到当前帧后切换。每会话最多一个下载或恢复，真正恢复优先取消后台下载。接线见 [Sync 手册](guide/04-sync.md#正常运行时下载检查点)。

### 背压与内部链路边界

Written 路径将一条完整 RS 消息交给恢复 lane，然后在 Gate writer 和写锁之外调用 `PaceBulkWrites`。它捕获当前发送前沿，等待这部分未确认编码字节不超过 **65,664B**（四个 16KiB 块及记录头），再允许后续分页推进。等待受调用方 context 限制；取消不撤回已写出的数据，不跳过缺口。此窗口不是整个 Session 的总上限，也不阻止另一 lane 准入实时消息。

两条 lane 互不等待，所以快照尾块之后的实时帧可能先到客户端。客户端在快照收齐前丢弃实时帧，这些帧之后就补不回来了。Match 发完最后一个快照分块后调用可靠发送器的 `nettransport.ReliableFlusher.FlushReliable`：嵌入 TCP 的 `TCPSender` 经 `TCPRuntime.FlushLockstepSessionWritten` 到 `Conn.FlushBulkWrites`，等 bulk lane 已写入的数据全部被对端确认，之后才把会话转回实时帧。纯 TCP / WebSocket 两条通道是同一条流，屏障直接返回。屏障失败按一次发送失败计，下一 Tick 只重做屏障，不重发分块。后台下载不替换实时模拟，不走屏障。

独立 Gate 的 **NATS 内部接线不变**，`wiring/gate.Transport` 仍使用既有快照节流，没有端到端客户端确认的 Written 接口。本文自动选择恢复 lane 的快照链路和末尾测量，指嵌入接入的正式 Written 路径；不能据此宣称独立 Gate 经 NATS 的快照已经具有相同的分页确认和 lane 接线。

## 有界缓存与执行方式

两条 lane 共享预算，不因分通道翻倍：

| 限制 | 默认值或规则 |
| --- | --- |
| 每方向缓存 | 4MiB，最多 4096 个块 |
| 每块 payload | 最多 16KiB |
| Gate 全部 Session 驻留预算 | 256MiB，计入发送、接收与 TCP 中转预留 |
| TCP/Hybrid 每 Session 中转预留 | 181,104B，纯 UDP 不占此项 |
| Bulk 发送给实时消息保留的容量 | `min(16KiB + 32B, max_buffered_bytes / 4)` |
| 发送窗口 | 未确认 + 对端已确认未读的字节与块数，同样受上面两项上限约束 |
| UDP payload（含认证封装） | 最多 1200B |
| 每条 KCP 窗口 / 定时推进 | 128 / 10ms |

发送预算耗尽时等待容量和写期限；接收预算耗尽明确失败，不静默丢可靠数据。乱序、半消息、已完成待业务读取的消息都计入接收预算；重复块不重复计费。`resident_bytes` 不包含全部 KCP/对象/内核开销，不是进程 RSS 硬上限。默认 256MiB 仅按 TCP 预留计算最多约 1482 条，实际还要留业务缓存；`max_sessions=4096` 不表示默认内存预算可容纳 4096 条。

Go 的会话推进由唯一 run 处理，写入唤醒它；有新 KCP 消息时立即 Flush，其余轮次按定时推进，避免同轮重复 Flush。native 的请求、取消、停止通知网络线程，唤醒 socket 等待；socket、KCP、加密计数器仍由网络线程独占。通知合并且有界，定时器保留兜底。业务回调仍经 SDK 原有投递接口，不因新增网络唤醒改成直接从任意生产线程执行。

KCP 使用 `NoDelay(1,10,2,0)`，快速重传 2，保留拥塞控制，未启用 FEC。及时推进能减少人为等待，但不能绕过拥塞窗口、接收窗口和预算。更激进参数会改变带宽占用与拥塞行为，不能据“小包应更快”推断关闭拥塞控制一定更好。Go 固定上游核心并只开放原 Flush，来源和升级要求见 [KCP 依赖说明](../../infra/network/dualconn/internal/kcp/README.md)；native 依赖和许可见 [third_party](../../client/cpp/third_party/README.md)。

## 安全与观测

客户端固定服务端 X25519 公钥，服务端私钥从安全配置注入。不能接受未认证响应提供的新公钥。记录使用 XChaCha20-Poly1305，握手使用 BLAKE2b，UDP 先认证再进入 KCP，Cookie 校验地址并限制放大，计数器窗口拒绝重放。临时客户端密钥与静态服务端密钥不提供服务端私钥泄露后的历史前向保密；轮换密钥需重新连接。传输认证不代替 Account 票据与业务 Binding。

握手限流按入口分三份，各 1000 次/秒：TCP 握手、UDP open、UDP confirm。UDP 包先做不花钱的格式与模式检查，不像握手的包不消耗配额；confirm 先验 Cookie 的 HMAC，再取配额、再做密钥派生。任何人都能发的 UDP 垃圾包因此挤不掉 TCP / Hybrid 握手。已绑定会话的 UDP 包只接受来自绑定地址的，其他地址的包在解密前丢弃，不推进防重放窗口。

`dualconn.Conn.Stats()` / Robot `DualStats` 可观察主承载、接管次数、缓存字节（`PeerUnreadBytes` 是对端已确认未读、仍占发送窗口的部分）、最老未确认年龄、TCP 进度和关闭原因。Hybrid 主承载为 UDP 时，大块仍可能同时走 TCP。`BulkTCPDisabled` 表示不再使用 TCP 大块分流；`BulkTCPRescueThrough` 为两条 lane 补发前沿的最大值，只是汇总诊断值，不能拿它确认任一具体 lane。

`TCPWriteTrace` 记录逻辑 RS 写入；Dual 写成功是准入，不是物理 ACK。`ConnectionDiagnostics()` 可在慢写期间采样。KCP `WaitSnd` 是积压数，不是拥塞窗口。真实带宽必须包含加密头、ACK、探活和重传，使用 OS/netem/网卡数据；TCP socket 计数本身不含内核重传。

## Gate 配置


Dual 的 TCP/UDP 端口不能与原 TCP/WebSocket 监听冲突。生成器和运行库使用同版本；生成工程先 `roost add gate` / `roost project sync`，在 Gate 配置中增加：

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
```

空 `addr` 不开启，也不要求配置私钥。新工程生成的 `ValidateConfig` 对 Mod Init 交给 Gate 的同一份配置跑 `gateway.ValidateTCPConfigSection`，`--check-config` 与启动拒绝同样的值：Dual 段自身的写法、与原 TCP / WebSocket 同端口，以及 `max_buffered_bytes` 放不下最大合法 RS 帧。最后一条按 bulk 通道算：恢复快照与追帧页走 bulk，它要先扣掉给实时通道留的一块，所以下限是“最大帧 + 分块头 + 16KiB + 32B”。`dualconn.GenerateKey()` 返回 private / public 两个 hex 值；私钥仅放 Gate，客户端只拿对应公钥，不能信任未经认证的网络应答给出的新公钥。`GateMod.DualAddr()` 返回实际监听地址（`:0` 场景用它获取实际端口）。Account 发现仍返回原入口，Dual 公网地址与公钥由部署配置提供，没有额外 Dual 发现字段。

手工装配独立 Gate 时设置 `options.TCP.Dual = gateway.DualConfig{Addr: "…", PrivateKey: "…"}`；直接用 `gateway.NewTCPServer` 时设置 `TCPConfig.Dual`。业务身份认证、Binding 和原来的出站限额继续生效，不能用传输握手替代登录。

## 客户端


三种模式都通过同一个 Dual 端口：`TCP=1`、`UDP=2`、`Hybrid=3`。客户端原 TCP 仍为缺省；需要同会话 UDP→TCP 接管时选择 Hybrid。承载性能取舍见文末弱网结果，不能默认认为 KCP 在所有网络和快照规模下更快。浏览器没有原生 UDP，继续用 WebSocket。

C# `GameClient` / `Connection` 的原有初始化流程只增加这些 `ConnectionOptions`：

```csharp
var options = new ConnectionOptions {
    Host = "gate.example.com", Port = 7400,
    DualMode = DualMode.Hybrid,
    DualServerPublicKey = pinnedPublicKey,
    DualMaxBufferedBytes = 4 * 1024 * 1024,
};
```

连接地址指向 Dual 端口，票据仍按原登录流程取得。底层使用 `DualGateTransport`，加载同版本 `roost_client` 原生插件，复用 C++ KCP 与加密，不另实现一套 C# 传输协议。纯托管 TCP / WebSocket 不依赖这个插件。Unity 原生路线也可用 `NativeClient.ConnectDual(address, port, ticket, publicKey)` 或 `NativeGameClient.ConnectDual`，默认 Hybrid；Unity WebGL 不支持 Dual。`scripts/client/build-unity.py` 的完整包会包含托管类型和原生插件，`--managed-only` 包不能启用 Dual。

C# 的驱动线程把 native 接收字节移入有界 inbox；满时停止读取，继续推进网络。`roost_transport_poll` 等待新 socket 事件、显式 wake 或至多 10ms 的协议定时器，已有的未读字节本身不唤醒 poll；因此应用停读不会把网络线程变成忙循环。应用腾出接收空间、提交发送和 Dispose 都能用现有 wake 提前结束等待。对端正常关闭后，有未读数据时只等消费或释放，不反复轮询 socket EOF；读完再报告关闭。原生高层客户端的 `step` 后紧接 `read`，仍立即消费已有字节。这两种驱动方式共用协议状态机，区别只在什么事件结束等待。

C++ 低层客户端保持原用法，只增加 mode / key：

```cpp
client.connect(address, port, ticket, ROOST_DUAL_HYBRID, public_key);
// client.active_link()：主承载，1=TCP，2=UDP；Hybrid 为 2 时大块也可走 TCP。
```

高层 C++ `game_client` 使用 `connection_ticket.mode` / `server_key`，首次连接和重连取票都传递；Unity `NativeReconnect.Ticket` 对应 `Mode` / `ServerPublicKey`。默认仍是原 TCP，Hybrid 内部换 Link 不进入重连流程。

C ABI 对应 `roost_connect_dual` / `roost_active_link`；托管传输适配使用 `roost_transport_*`，不负责 PB 或业务鉴权。新增函数不改变现有 ABI 2 结构布局，但调用新入口必须使用支持 Wire v4 的插件。第三方版本和许可见 [third_party](../../client/cpp/third_party/README.md)。

Go Robot 使用现有场景与 AuthPacket：

```go
cfg := transport.Config{
    Type: transport.PlayerDualType,
    Endpoint: "127.0.0.1:7400",
    Dual: transport.PlayerDualConfig{
        ServerPublicKey: publicKey,
        Mode: dualconn.Hybrid, // 省略也选 Hybrid
    },
}
conn, err := transport.DialPlayerDual(ctx, cfg)
```

Runner 可以用 `robot.RegisterPlayerDualDialer` 接入同一个 `PlayerConn` 请求/推送映射。原业务 PB、Entity Sync、Room Chunk、Lockstep 编解码与变化回调照旧。

## Wire v4（Go / native 共用）

以下字段供实现协议适配、排查抓包时使用；普通业务使用前述 SDK 接口即可。

<details>
<summary>握手、认证记录与会话消息字段</summary>


Gate 与 native 插件必须使用同一 Wire v4；其他版本直接拒绝。所有下述整数使用大端；原版 KCP 段仍用其自身小端格式，不启用 kcp-go 的 FEC、加密前缀或 OOB 扩展。

握手固定 128 字节：`RH04` [0:4]，类型 [4]（Open=1 / Cookie=2 / Confirm=3 / Ready=4），模式 [5]（TCP=1 / UDP=2 / Hybrid=3），Ready 的会话超时 u16 [6:8]（以 100ms 为单位向上取整，其他握手类型必须为零），客户端临时公钥 [8:40]，随机 nonce [40:56]，cookie 或 Ready 的服务器随机 salt [56:88]，最大缓存字节 u32 [88:92]，Ready 的 failover 毫秒 u32 [92:96]，认证 MAC [96:128]。

`master = BLAKE2b-256("roost-dual-v4" || X25519_shared || client_public || server_public || nonce)`；握手 MAC 是以 master 为 key 的 BLAKE2b-256(first96)。拒绝全零 shared。TCP / hybrid 为 Open → Ready；UDP 为 Open → Cookie → Confirm → Ready，250ms 重发直到握手期限。Cookie 是到期秒数 u64 + HMAC-SHA256(server_cookie_secret, peer_address || hello[5:64]) 前 24 字节，30 秒有效；无状态 Cookie 应答不放大请求。Ready 重新生成 32-byte salt，重复 UDP Confirm 返回同一个存活会话的 Ready。

`session_key = BLAKE2b-256(master || salt || "session")`；`session_id = BLAKE2b-128(session_key || "id")`。

加密记录头 32 字节：`RD04` [0:4]，Link [4]（TCP=1 / UDP=2），flags [5]，保留零 [6:8]，session_id [8:24]，递增包计数 u64 [24:32]。后面为 XChaCha20-Poly1305 密文和 16 字节 MAC，AAD 是完整记录头。nonce 是 16 字节零 + 计数器的大端 8 字节。四个密钥分别为 `BLAKE2b-256(session_key || "c2s-tcp" / "s2c-tcp" / "c2s-udp" / "s2c-udp")`；各 Link 各方向独立计数、防重放窗口 1024。TCP 记录前有 u32 长度，UDP 一条 datagram 是一条记录。flags=0 时 UDP 明文是实时通道的原版 KCP 段，conv 是 session_id 前 4 字节按小端取值；flags=2 时为大块通道 KCP，conv 为前述值 XOR 0x80000000。flags=1 仅允许 UDP 携带一条 epoch=1 的 Ack/Ping/Pong/Close。控制包不占 KCP 的可靠队列，丢失后由后续控制或 Data 的累计 ACK 补齐；标记参与 AEAD 认证，并共用同一 UDP 防重放窗口。直接 Data/Switch、非零 TCP flags 与未知标记拒绝。

会话消息头 32 字节：类型 [0]（Data=1 / Ack=2 / Ping=3 / Pong=4 / Switch=5 / Close=6），通道 [1]（Realtime=0 / Bulk=1），more [2]（0=本消息尾块，1=仍有后续块），保留零 [3]，epoch u32 [4:8]，消息序号 u64 [8:16]，累计接收确认 u64 [16:24]，payload 长度 u32 [24:28]，held u32 [28:32]（本端在该通道已确认但应用未读走的块数，必须 ≤ 累计确认且 ≤ 4096，否则按协议错误拒绝）。Pong 回在 Ping 所在的通道上，带该通道的 `held`。RS 推送 Seq 按 Gate 的写入次序分配，但不能用它判断跨通道的缺包或状态版本；业务依赖使用领域帧号/版本。Data 序号在各通道内分别从 1 起、payload 非空且 <=16KiB；ACK 只确认消息头所标识的通道。控制消息 seq=0、more=0、无 payload。

TCP 记录的明文是一条会话消息，KCP 的一个 message 也是一条会话消息。epoch=1 是初始承载；hybrid 在 TCP 上传 Switch/任意 epoch=2 消息完成单向接管，两端从尚未确认的首块重发，旧 UDP epoch=1 不再交付。两通道的接收序号、半消息与乱序块都不因换 Link 重置。Hybrid 初始 epoch 允许 TCP 大块与 KCP 小块交错抵达，暂存有限乱序块，只在各自通道累计确认连续前缀，收齐完整消息后交付。已交付或已暂存的重复块不重复分配预算；超出 4096 块窗口的跳号、越界确认、未知模式与坏认证拒绝。纯 TCP / UDP 模式继续要求各通道自身的数据连续。KCP 数据的消息通道必须与外层 flags 选择的 KCP 通道一致。

</details>

## 验证入口与使用边界

```sh
scripts/test-gate-dual.sh
go test -race ./infra/network/dualconn ./infra/network/gateway ./framework/sync/lockstep ./scripts/client/weaknet-bench -count=1
go test ./codegen/internal/roost -run 'Test(PlayerDual|GeneratedPlayerDual)' -count=1
```

统一脚本构建 native/C#，实际运行 Go/native/C# 的三种模式、真实 Gate 鉴权请求/推送、Hybrid UDP 黑洞后的同会话接管，以及 C++/Unity 绑定的 PB、Lockstep 和真正断线后的重连。回归还验证 lane 缺口不阻塞另一 lane、消息不交错、接管保留接收前缀、容量边界和非法协议；普通 `go test` 缺 SDK 时可能 SKIP，不能替代统一脚本。

窗口与驱动的组合回归保持以下边界（[修复验证记录](../performance/benchmarks/gate-dual-window-20261202/verification.json)）：

| 场景 | 根因与必须保持的结果 | 正式回归 |
| --- | --- | --- |
| 读走不足 1/4 窗口的恢复数据，下一条写入属于实时 lane | lane 独立不代表容量独立；由 Session 等待者触发全部占用 lane 的窗口探测，消息最终交付，不能超时断线 | `TestConsumedBulkWindowUnblocksRealtime`，TCP / UDP / Hybrid |
| C# inbox 满，native 仍有未读数据 | 驱动只等待新网络事件和定时器；未读字节仍保留，正常关闭后也不忙转，读完再报告关闭 | `test_raw_poll_waits_with_unread_data`，连接存活 / 对端 EOF |
| TCP 接管补回缺失前缀，后续重放 record 尚未被读取 | 完整载荷可由“补回的前缀 + 先前已缓存的后缀”组成；这不证明每个重放副本都已经读取。夹具每次消费一个 record，在原有期限内分别验证完整交付、重放到达和字节不重复 | `test_udp_failure_with_mixed_pending` |

本实现已在 macOS 做相关功能/race 验证，并在 Linux VM 实跑 Go/native 弱网；Unity 绑定通过 .NET 运行不等于 Unity Editor/Player 真机验收。尚不能由这些结果推导生产连接容量、跨机长期稳定性或 Windows/Android/iOS 设备表现。没有验证纯 UDP 大快照达到 TCP 吞吐，也没有提供可丢弃状态 lane、FEC、跨 Gate 会话迁移或自动回切 UDP。

## Benchmark：TCP 与 Dual Hybrid

### 场景与口径

2026-12-02，main `8344c2d9` 加当前 Wire v4 工作树。Apple M5 宿主上的专用 Linux arm64 VM（4 vCPU、4GiB），Go 1.27.3，GOMAXPROCS 自动；服务端、Go 客户端与 native 插件均在 VM 中运行，数据不经过宿主用户态 TCP 转发。生产二进制在测试前冻结，测试期间没有并跑编译、race 或索引。

每行 **20 玩家 × 20Hz 输入**，3s 预热、12s 计量、8s 收包，共 4800 条计量输入。每方向 20ms 延迟、5ms 抖动、20Mbit/s 限速，丢包档为双向独立 1%/5%。快照档双向 1% 丢包；中断档不额外随机丢包。相同参数不等于相同丢包轨迹，netem 未固定种子。

| 场景 | 正式业务链路 | 负载 |
| --- | --- | --- |
| Lockstep | Gate → Match → TCPSender → FrameAssembler / SnapshotReceiver | 20Hz；每玩家每帧取首笔输入 |
| Room | Gate → Room API → PhysX → Nest EntityHost → Relay → AOI / Chunk | 物理 50Hz、复制 20Hz；20 受控球、50 胶囊、1 大球及静态几何，共 256 刚体；AOI 半径 12、边缘 2 |
| 4MiB 快照 | Lockstep 玩家 1 请求完整检查点 | 256 个 16KiB 块，64KiB/拍，校验 SHA-256；其余玩家继续运行 |

4MiB 是压测指定的完整基线体积，玩家 1 在第 7s 请求一次；不是每个 20Hz 状态包的大小，也不是所有玩家每拍都发送 4MiB。Room 普通状态负载使用自己的 AOI/Chunk 链路。

TCP 指原 Gate TCP 入口，Dual 指带认证加密的 Hybrid，不是 Dual TCP-only。真实 Gate 使用本次测试票据，未接 Account 与内部 NATS/RPC。native 使用真实 C ABI 网络线程与 1ms 事件轮询，领域解码复用相同 Go observer；不是 Unity/UE 渲染测试。

**40 行全部完成：192,000/192,000 条业务回执，16/16 份快照，零提前断线。** 包括 Go/native 大快照各两轮、普通丢包各一轮，以及 Go 链路中断一轮。native 的故障功能由跨客户端回归覆盖，本表没有另跑 native 故障延迟矩阵。SDK 期限、窗口和预算未为通过测试而扩大。

输入 ACK 是客户端入队到业务接纳回执到达，不等于最终状态应用；Room 输入合并与 Lockstep 每帧择一会使 Applied 数量小于 ACK。收帧间隔是完成正式解码的递增帧间隔，包含正常 50ms 节奏，不是画面 FPS。以下 P99 使用原始样本的最近秩，范围表示独立轮次范围，不是平均值。

### 普通小消息：丢包下的回执延迟

每个承载每格 4800 条回执。P99 与最大值同时列出，避免用平均或 P99 隐藏偶发长尾。

| 客户端 | 场景 | 双向丢包 | TCP P99 / 最大 ms | Dual P99 / 最大 ms |
| --- | --- | --- | --- | --- |
| go | lockstep | 1% | 145.5 / 205.2 | 132.1 / 240.9 |
| go | lockstep | 5% | 347.7 / 1055.5 | 258.2 / 405.8 |
| go | room | 1% | 135.6 / 224.3 | 120.8 / 214.1 |
| go | room | 5% | 263.0 / 532.3 | 259.0 / 674.4 |
| native | lockstep | 1% | 149.0 / 463.7 | 126.8 / 230.0 |
| native | lockstep | 5% | 339.9 / 570.2 | 236.0 / 465.2 |
| native | room | 1% | 148.6 / 411.6 | 127.2 / 212.2 |
| native | room | 5% | 446.4 / 1993.4 | 324.6 / 488.6 |

本样本 Dual 的 P99 较低，但不保证最大值也更低：Go Room / 5% 丢包下 Dual 最大值为 674.4ms，高于 TCP 的 532.3ms。KCP 不等于无长尾；重传、拥塞、调度和链路切换仍需时间。

### 4MiB 后台下载：保护正在运行的模拟

已有有效基线的玩家下载检查点，正常帧继续接收。下表只看下载目标玩家，两轮范围；其余玩家的分组数据保留在原始 CSV。

| 客户端 | 承载 | 最大收帧间隔 ms | 输入 ACK P99 ms | 完整下载 s |
| --- | --- | --- | --- | --- |
| go | TCP | 404.5–447.3 | 759.9–908.3 | 10.61–12.32 |
| go | Dual | 122.0–133.2 | 114.5–165.4 | 9.96–12.28 |
| native | TCP | 227.3–260.7 | 608.9–1262.1 | 8.45–9.31 |
| native | Dual | 125.4–134.3 | 118.2–130.2 | 11.03–15.27 |

收益体现为下载期间实时消息更少受阻，**不体现为整份快照下载更快**。Dual 目标玩家最大收帧间隔约 122～134ms，TCP 为 227～447ms；native Dual 的快照下载本身仍可能达到约 15s。

### 4MiB 强制恢复：基线就绪后才能继续

“首个实时帧”从请求起算，必须经过完整快照安装及追帧，再由实时路由收到并解码帧；不把快照校验完成或收到输入 ACK 当成恢复完成。

| 客户端 | 承载 | 完整快照 s | 安装/追帧后首个实时帧 s | 快照完成后额外等待 ms |
| --- | --- | --- | --- | --- |
| go | TCP | 9.62–10.93 | 9.77–10.98 | 51.6–142.6 |
| go | Dual | 12.03–12.38 | 12.45–12.70 | 318.2–418.4 |
| native | TCP | 8.99–11.07 | 9.09–11.20 | 108.6–130.1 |
| native | Dual | 12.93–14.70 | 13.27–15.13 | 332.3–426.0 |

**此场景 Dual 恢复比 TCP 慢，仍是当前边界。** 独立诊断显示，大块实际都主要走 TCP：有待发送数据时拥塞窗口为 1～33 MSS、RTT 44～64ms，仍有重传，接收窗口没有耗尽。TCP 的等待落在 socket 写入；Dual 本地写是准入，等待更多体现为分块确认背压与 Tick 调度。20Mbit/s 是上限，不能直接用它推算实际吞吐；64KiB/拍本身也限制发送速率。通道隔离不能绕过这些成本，更不能绕过缺基线的业务依赖。

### 链路中断：切换能续传，但不是零停顿

Go 客户端，原 TCP 与 Dual 同负载各一轮。UDP 中断对纯 TCP 是对照组；全链路中断同时阻断 TCP 和 UDP。表中的间隔是场景内所有玩家的最大值，包含故障检测和重传，不是单独测得的切换函数耗时。

| 场景 | 故障 | TCP 最大收帧间隔 ms | Dual 最大收帧间隔 ms | Dual 完成接管玩家 | 提前断线 |
| --- | --- | --- | --- | --- | --- |
| lockstep | UDP 中断 4s | 72.9 | 802.7 | 20/20 | 0 |
| lockstep | 双链路中断 1.5s | 2287.5 | 2533.4 | 20/20 | 0 |
| room | UDP 中断 4s | 67.1 | 824.8 | 20/20 | 0 |
| room | 双链路中断 1.5s | 4102.1 | 2462.9 | 20/20 | 0 |

UDP 中断后约 0.8s 的收帧间隔符合默认 750ms 检测加网络交付的量级。双链路中断时，Dual 最长约 2.5s 才再次收到递增帧；连接存活不等于期间持续有帧，也不代表输入立即生效。

[逐行数据](../performance/benchmarks/gate-dual-lanes-20261202/results.csv)、[环境和源码摘要](../performance/benchmarks/gate-dual-lanes-20261202/results-environment.json)、[冻结二进制](../performance/benchmarks/gate-dual-lanes-20261202/frozen-binaries.json)、[回执与恢复完整性核对](../performance/benchmarks/gate-dual-lanes-20261202/verification.json)、[普通丢包长尾分母](../performance/benchmarks/gate-dual-lanes-20261202/ordinary-tails.json)、[恢复阶段与 TCP 采样](../performance/benchmarks/gate-dual-lanes-20261202/recovery-diagnostic.json)。原始日志在 `artifacts/gate-weaknet/lanes-matrix-20261202/`，复跑参数见[命令清单](../performance/benchmarks/gate-dual-lanes-20261202/commands.json)与[弱网工具说明](../../scripts/client/weaknet/README.md)。短时隔离弱网结果不等于生产 WAN、手机网络或长期连接容量保证。

### 慢消费时的客户端 CPU

macOS arm64，Go 1.27.3，Release 托管客户端与 RelWithDebInfo native 插件。Go 向一个 C# Dual TCP 客户端写入 12 × 8192B，协商窗口与 inbox 均为 64KiB；客户端暂停消费，待 inbox 满后测量约 1.2 秒的进程 CPU 时间，再读完全部 98304B 做对照。测量期间没有并跑编译、race 或索引；不是网络吞吐或弱网矩阵。

| 状态 | 修前 CPU 时间 / 墙钟时间 | 修后 CPU 时间 / 墙钟时间（三轮范围） |
| --- | --- | --- |
| inbox 满且 native 有未读数据 | 1196.2ms / 1204.9ms | 6.2～7.4ms / 1208.6～1210.0ms |
| 已读空 | 6.5ms / 1201.2ms | 5.3～8.1ms / 1199.2～1200.8ms |

满队列的单核占用由约 99% 降至约 0.5%～0.6%，接收数据全部保留。数据与源码摘要见[窗口及驱动验证记录](../performance/benchmarks/gate-dual-window-20261202/verification.json)。本轮没有重跑上面的 Linux 弱网性能矩阵。
