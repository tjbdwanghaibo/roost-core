// Package kcp 是 dualconn 使用的固定版本 KCP 核心；上游文件保持逐字节一致，
// 来源、许可证与哈希见 UPSTREAM.json。所有方法由 Conn.run 单 owner 调用。
package kcp

// mtuLimit 原值来自上游 sess.go；bufferpool.go 以它初始化并校验固定大小缓冲。
// 只提取该常量，不引入 UDPSession 的 reader、调度器或额外输出队列。
const mtuLimit = 1500

// Flush 立即执行上游完整刷新，仍服从窗口、拥塞控制和重传算法。
// 它不调整内部周期刷新时间；调用方先做一次空 Update 完成初始窗口初始化。
// 新数据批次调用一次即可，不能先 Update 再无条件重复 Flush。
func (kcp *KCP) Flush() { kcp.flush(IKCP_FLUSH_FULL) }

// HasUnsent 表示仍有数据等待进入发送窗口，用于决定捎带 ACK 是否需要独立补发。
func (kcp *KCP) HasUnsent() bool { return kcp.snd_queue.Len() != 0 }

// PathRTT 返回当前 KCP 实例观测到的平滑 RTT 和偏差（毫秒）。首个 RTT 样本前两者为零。
func (kcp *KCP) PathRTT() (srtt, variation int32) { return kcp.rx_srtt, kcp.rx_rttvar }
