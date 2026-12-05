package relay

import (
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
)

// DeliveryStats 是一个 Server 内所有 DL1 连接的累计值。它没有房号、席位或业务 ID，
// 不保留已退出席位。各字段独立原子读取；并发写入时不是跨字段的一致性快照。
// 队列准入、写入本地 net.Conn、玩法应用是三个边界；应用/显示的延迟只能由玩法探针测量。
type DeliveryStats struct {
	Enqueued         int64         // 成功排队的 DL1 逻辑消息 × 收件人，含替换和回执，不含旧协议控制/社交帧
	EnqueuedBytes    int64         // 上述消息的完整 RS 帧字节和（含后被替换的消息），不是实发流量
	Replaced         int64         // 真正被同席更新值替换的未写逻辑消息数；分片基线也只算一次
	QueueRefused     int64         // 驻留额度不足而未入队的逻辑消息数，含 DL1 连接上的控制/社交帧
	SlowConsumers    int64         // DL1 连接首次因超额或写超时进入 slow_consumer 终态
	ResumeReceipts   int64         // 成功入队的 resume_required 回执（含发现旧流）；不是欠操作的唯一席位数
	GapReceipts      int64         // 成功入队的 gap 回执；明确缺口，与可继续追赶不同
	RejectReceipts   int64         // 成功入队的显式拒绝回执（含查询/重放的 rejected）；不是唯一请求数
	QueuePeakBytes   int64         // 单席尚未交给 writer 的完整 RS 字节峰值，不含在写
	WritingPeakBytes int64         // 单席已交给 writer、尚未结算的一批 RS 字节峰值（整组已交接的分片计入）
	FanoutBytes      int64         // 所有 DL1 连接在 net.Conn.Write 路径实际报告的字节，含短写、控制/社交帧；不计 TLS/TCP/IP 开销
	StoreSaves       int64         // recoverable 房 Store.Save 确认期望下一 revision 的次数
	StoreUnconfirmed int64         // Save 返回错误（可能结果未知）或 revision 不符；不把它称为未落盘
	StoreBytes       int64         // 确认成功的 Save 快照正文长度和，不含存储编码、复制及磁盘写放大
	StoreSaveTime    time.Duration // 所有 Save 调用总耗时，含未确认；不含本地序列化
	StoreSaveMax     time.Duration // 单次 Save 最大耗时
}

// 热路径只更新固定数量的原子数值，不取注册表、房间锁，也不启新 goroutine。
type deliveryMetrics struct {
	enqueued, enqueuedBytes, replaced, queueRefused                atomic.Int64
	slowConsumers, resumeReceipts, gapReceipts, rejectReceipts     atomic.Int64
	queuePeak, writingPeak, fanoutBytes                            atomic.Int64
	storeSaves, storeUnconfirmed, storeBytes, storeNanos, storeMax atomic.Int64
}

func deliveryPeak(dst *atomic.Int64, value int64) {
	for old := dst.Load(); value > old && !dst.CompareAndSwap(old, value); old = dst.Load() {
	}
}

func (m *deliveryMetrics) admitted(bytes int) {
	m.enqueued.Add(1)
	m.enqueuedBytes.Add(int64(bytes))
}

// receipt 只认服务端枚举；不把不受信任的 code 带到指标名称或标签。
func (m *deliveryMetrics) receipt(code string) {
	switch code {
	case "resume_required":
		m.resumeReceipts.Add(1)
	case "gap":
		m.gapReceipts.Add(1)
	case "rejected", "not_ready", "need_checkpoint", "stale", "too_big", "busy", "capacity", "timeout":
		m.rejectReceipts.Add(1)
	}
}

func (m *deliveryMetrics) saved(elapsed time.Duration, bytes int, confirmed bool) {
	m.storeNanos.Add(int64(elapsed))
	deliveryPeak(&m.storeMax, int64(elapsed))
	if confirmed {
		m.storeBytes.Add(int64(bytes))
		m.storeSaves.Add(1)
	} else {
		m.storeUnconfirmed.Add(1)
	}
	// Store 调用结束才观察一次。所有 Server 共用此无标签耗时分布，实例总量仍可独立读取。
	metrics.ObserveHistogram("relay.delivery.store.save", nil, elapsed)
}

// DeliveryStats 返回不持锁、无分配的数值副本。读取不会清零，也不影响其他 Server。
func (s *Server) DeliveryStats() DeliveryStats {
	m := &s.dlMetrics
	return DeliveryStats{
		Enqueued: m.enqueued.Load(), EnqueuedBytes: m.enqueuedBytes.Load(), Replaced: m.replaced.Load(), QueueRefused: m.queueRefused.Load(),
		SlowConsumers: m.slowConsumers.Load(), ResumeReceipts: m.resumeReceipts.Load(), GapReceipts: m.gapReceipts.Load(), RejectReceipts: m.rejectReceipts.Load(),
		QueuePeakBytes: m.queuePeak.Load(), WritingPeakBytes: m.writingPeak.Load(), FanoutBytes: m.fanoutBytes.Load(),
		StoreSaves: m.storeSaves.Load(), StoreUnconfirmed: m.storeUnconfirmed.Load(), StoreBytes: m.storeBytes.Load(),
		StoreSaveTime: time.Duration(m.storeNanos.Load()), StoreSaveMax: time.Duration(m.storeMax.Load()),
	}
}

// Metrics 把单实例快照转成固定的无标签序列，可直接传给 metrics.PrometheusText，
// 或在单实例抓取端点追加到 metrics.Snapshot()。纯读取，不会重复上报，不能把多个实例的同名样本直接拼接。
func (s DeliveryStats) Metrics() []metrics.Metric {
	return []metrics.Metric{
		{Name: "relay.delivery.enqueued.total", Kind: metrics.KindCounter, Value: s.Enqueued},
		{Name: "relay.delivery.enqueued_bytes.total", Kind: metrics.KindCounter, Value: s.EnqueuedBytes},
		{Name: "relay.delivery.replaced.total", Kind: metrics.KindCounter, Value: s.Replaced},
		{Name: "relay.delivery.queue_refused.total", Kind: metrics.KindCounter, Value: s.QueueRefused},
		{Name: "relay.delivery.slow_consumer.total", Kind: metrics.KindCounter, Value: s.SlowConsumers},
		{Name: "relay.delivery.resume_receipts.total", Kind: metrics.KindCounter, Value: s.ResumeReceipts},
		{Name: "relay.delivery.gap_receipts.total", Kind: metrics.KindCounter, Value: s.GapReceipts},
		{Name: "relay.delivery.reject_receipts.total", Kind: metrics.KindCounter, Value: s.RejectReceipts},
		{Name: "relay.delivery.queue_peak_bytes", Kind: metrics.KindGauge, Value: s.QueuePeakBytes},
		{Name: "relay.delivery.writing_peak_bytes", Kind: metrics.KindGauge, Value: s.WritingPeakBytes},
		{Name: "relay.delivery.fanout_bytes.total", Kind: metrics.KindCounter, Value: s.FanoutBytes},
		{Name: "relay.delivery.store.saves.total", Kind: metrics.KindCounter, Value: s.StoreSaves},
		{Name: "relay.delivery.store.unconfirmed.total", Kind: metrics.KindCounter, Value: s.StoreUnconfirmed},
		{Name: "relay.delivery.store.confirmed_bytes.total", Kind: metrics.KindCounter, Value: s.StoreBytes},
		{Name: "relay.delivery.store.save_nanos.total", Kind: metrics.KindCounter, Value: int64(s.StoreSaveTime)},
		{Name: "relay.delivery.store.save_max_nanos", Kind: metrics.KindGauge, Value: int64(s.StoreSaveMax)},
	}
}
