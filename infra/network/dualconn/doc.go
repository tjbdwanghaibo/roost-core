// Package dualconn 把 TCP 与可靠 UDP（KCP 或 QUIC）包成同一个可靠 Session。
// Gate 的身份、Binding、业务协议与关闭回调属于这条逻辑连接，而不是某个 socket。
// 实时与大块通道各自有序、确认和重放。Write/WriteMessage 使用实时通道，
// WriteBulkMessage 显式选择大块通道；两者均接纳完整上层消息，跨通道没有顺序。
// Hybrid 小写入默认 UDP，大块通道及 >=16KiB 的普通写入优先原 TCP；
// UDP-only 或 TCP 失效时，两通道使用独立 KCP，继续共用原会话驻留预算。
// TCP bulk 软停滞时仅对已排队前沿经 KCP 补发一次，后续大块仍可走 TCP；
// TCP 硬关闭时停用该物理链路。UDP 失效可由原 TCP 接管两条 lane。
// Listen / Dial 使用 KCP，凭固定 X25519 公钥建立 Session。两端在 RH04 中协商
// RD05 紧凑记录或 RD04 固定格式。KCP 段确认与重传由原生 KCP 调度，
// 不主动发送保护副本。会话层累计确认独立于 KCP ACK，用于两条 lane 的流控和接管。
// 支持 RM01 的 Hybrid 可在旧双链失效或客户端
// 调用 NotifyNetworkChanged 后，用新源地址接回原 Gate Session。
//
// ListenQUIC / DialQUIC 选择独立的 TLS 1.3 入口。两条 QUIC stream 复用同一套
// 每 lane 累计确认、重放与流控；Hybrid 可验证新 UDP 路径或由新的 TLS/TCP
// 挂回原 Gate Session。
package dualconn
