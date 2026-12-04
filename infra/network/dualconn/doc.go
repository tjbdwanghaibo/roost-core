// Package dualconn 把 TCP 与 KCP/UDP 包成同一个可靠 Session。
// Gate 的身份、Binding、业务协议与关闭回调属于这条逻辑连接，而不是某个 socket。
// v4 的实时与大块通道各自有序、确认和重放。Write/WriteMessage 使用实时通道，
// WriteBulkMessage 显式选择大块通道；两者均接纳完整上层消息，跨通道没有顺序。
// Hybrid 小写入默认 UDP，大块通道及 >=16KiB 的普通写入优先原 TCP；
// UDP-only 或 TCP 失效时，两通道使用独立 KCP，继续共用原会话驻留预算。
// TCP bulk 软停滞时仅对已排队前沿经 KCP 补发一次，后续大块仍可走 TCP；
// TCP 硬关闭才永久禁用 bulk TCP，恢复均不延长原交付期限。UDP 失效则进入 epoch2，
// 在原 TCP 上重放全部未确认数据，不重新鉴权，也不自动切回。
// 两端在 RH04 中协商 RD05 紧凑记录或 RD04 固定格式。KCP 段确认与重传由原生
// KCP 调度，不主动发送保护副本。会话层累计确认独立于 KCP ACK，用于两条 lane
// 的流控和接管；UDP 累计 ACK 和探测不占 KCP 业务顺序队列。
package dualconn
