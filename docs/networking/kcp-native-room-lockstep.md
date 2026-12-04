# Gate 紧凑 KCP：迁移和分玩法验收

**KCP 负责可靠交付，玩法决定哪些信息值得重复。** Gate Dual 在签名握手中协商紧凑编码：新对端使用 RD05，旧对端继续 RD04。实时和大块两条通道各自按序交付；TCP 接管未确认块、接收方按序号去重，不是主动复制 UDP 包。Room 和 Lockstep 的消息格式不变。

## 传输和 SDK 的边界

- **KCP 段确认**由原生实现处理。Go 使用 `Input(..., false)`，Native 使用 `ikcp_input`：不在每个包或一批包结束时额外刷 ACK。原生 ACK/UNA、快速重传、超时重传仍有效。`NoDelay(1,10,2,0)` 表示快速模式、10 ms 更新间隔、快速重传阈值 2、保留拥塞控制；收发窗口各 128 段，KCP MTU 1152 B。10 ms 不是每个包的延迟保证。
- **Dual 累计确认**表示对端这条通道已连续收下的块，负责释放重放缓存和传达接收窗口；它不代表游戏已执行输入。RD05 可在反向数据上捎带确认，单向或拥塞时仍可独立反馈。不缓存密文来发保护副本，不在新数据报里拼旧 KCP 段。
- **用过未发布调参接口的客户端要删调用、重新构建。** `KCPTuning`、C 层的 setter / 带 tuning 的构造函数、配套统计及 C++ 包装不是本版 API，不保留兼容壳。继续使用普通拨号、监听、`roost_transport_create` 或 `roost_connect_dual`；移除开发版 `kcp_tuning` 配置和旧基准策略参数，而不是填零。只替换动态库不能修复指向旧符号的调用。线协议回落与 SDK 源码兼容是两件事。

## 先测哪条链路

| 玩法 | 调优顺序 | 验收依据 |
|---|---|---|
| **Room：上下行都重要** | 固定房间人数、物理 tick、输入序列和视野，分别限制上行与下行，再限制双向。上行先查输入在客户端排队到权威接纳的耗时；下行先查每成员出站字节、基线依赖和两次状态应用的间隔。 | 对账每席输入及其处置。较新控制状态可以覆盖旧值，但一次性动作不能重复生效。逐席核对实际应用的基线和增量，分别报告输入到服、状态提交到应用的 P95/P99、缺失数与最长停顿。收到业务回执不等于下行流畅。 |
| **Lockstep：优先保证下行** | 固定权威轨迹、帧率、席位和既有三帧回带（当前帧＋至多前两帧），只改共享下行；另用真实上行输入检查到服和入帧。先看每帧广播的实际字节和队列，有余量却发不满才单测原生窗口。 | 以权威帧或操作 × 参测席位为分母，从第 1 帧验证连续、唯一、内容相同；报告截止前全席交齐帧数、提交后 1 秒内的交付率和最慢席停顿。掉线和缺帧保留在分母里；不能用最大帧号、ACK 或快照安装代替逐席交付。 |

为每个新实验记录双方构建标识、人数、方向、带宽、RTT、丢包、队列和失败场次。每次只改一个变量；正确性、延迟和开销分开判定，1 秒是报告窗口，不是通用及格线。旧 `no-repair` 实验关闭副本但仍使用当时的 ACK 策略，不能作为本版实测。本文给出验收方法，不提供新版百人弱网性能结论。

## 公开配置能证明什么

[Mirror KcpTransport](https://github.com/MirrorNetworking/Mirror/blob/master/Assets/Mirror/Transports/KCP/KcpTransport.cs) 的公开默认值包括 10 ms、快重传阈值 2、4096 段窗口和关闭拥塞控制；不要把窗口与拥塞设置照搬到全房共享下行。[Syncthing v0.14.44](https://github.com/syncthing/syncthing/blob/v0.14.44/lib/connections/kcp_dial.go) 的历史拨号代码反而单独关闭立即 ACK。已发行游戏 [The Ultimate Game 的公告](https://steamcommunity.com/app/1437370/allnews/)确认了 KCP 组件升级，但没有公开线上窗口或 ACK 参数。

实现参考：[Go 会话传输](../../infra/network/dualconn/conn.go) · [Native 传输](../../client/cpp/src/stream_transport.cpp) · [Room 输入](../../service/physicsroom/service.go) · [Lockstep 广播](../../framework/sync/lockstep/wire.go)。
