package relay

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// 只报告第一次真正进入 Write，不改变写入内容、短写或 deadline 行为。
type metricNoticedConn struct {
	net.Conn
	started chan struct{}
	once    sync.Once
}

func (c *metricNoticedConn) Write(b []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	return c.Conn.Write(b)
}

// 真实 queue + writer + 双 net.Pipe。快席每次解出玩法帧，慢席的第一帧卡在 Write。
// 不用 sleep 猜谁慢；不把这些解码/收帧时刻称为玩法应用或显示延迟。
func TestDeliveryMetricsFastSlow(t *testing.T) {
	fast, fastPeer := newDeliveryQueueTestConn(t, 128, 1<<20)
	slow, slowPeer := newDeliveryQueueTestConn(t, 128, 1<<20)
	slow.server = fast.server
	s := fast.server
	block := &metricNoticedConn{Conn: slow.netConn, started: make(chan struct{})}
	slow.netConn = block
	for _, c := range []*conn{fast, slow} {
		go c.writeLoop()
		t.Cleanup(func() { c.finish(wire.RelayReasonDisconnected, false); <-c.writerDone })
	}
	const size = 128
	push := func(kind uint8, version uint64) {
		t.Helper()
		m := wire.DeliveryMessage{Kind: kind, Meta: wire.DeliveryMeta{Key: "ball", Version: version}}
		data := dlTestEncoded(t, m, size)
		if !fast.enqueueDelivery(m, data) || !slow.enqueueDelivery(m, data) {
			t.Fatal("DL1 enqueue refused")
		}
		got := dlTestMessage(t, dlTestReadPacket(t, fastPeer))
		if got.Kind != kind || got.Meta.Version != version {
			t.Fatalf("fast received %+v, want kind=%d version=%d", got, kind, version)
		}
	}
	push(wire.DeliveryLatest, 1)
	select {
	case <-block.started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow writer did not start")
	}
	for i := uint64(2); i <= 6; i++ {
		push(wire.DeliveryLatest, i)
	}
	push(wire.DeliveryEvent, 1)
	for i := uint64(7); i <= 12; i++ {
		push(wire.DeliveryLatest, i)
	}
	push(wire.DeliveryEvent, 2)
	before := s.DeliveryStats()
	if before.Enqueued != 28 || before.EnqueuedBytes != 28*size || before.Replaced != 9 || before.QueuePeakBytes != 4*size || before.WritingPeakBytes != size || before.SlowConsumers != 0 {
		t.Fatalf("while slow writer blocked: %+v", before)
	}
	for _, want := range []struct {
		kind uint8
		v    uint64
	}{{wire.DeliveryLatest, 1}, {wire.DeliveryLatest, 6}, {wire.DeliveryEvent, 1}, {wire.DeliveryLatest, 12}, {wire.DeliveryEvent, 2}} {
		m := dlTestMessage(t, dlTestReadPacket(t, slowPeer))
		if m.Kind != want.kind || m.Meta.Version != want.v {
			t.Fatalf("slow received %+v, want %+v", m, want)
		}
	}
	for _, c := range []*conn{fast, slow} {
		c.finish(wire.RelayReasonDisconnected, false)
		<-c.writerDone
	}
	after := s.DeliveryStats()
	if after.FanoutBytes != 19*size || after.WritingPeakBytes != 4*size || before.WritingPeakBytes != size || after.QueueRefused != 0 {
		t.Fatalf("after drain: %+v; earlier snapshot %+v", after, before)
	}
}

// 返回部分字节和错误，模拟截断的 RS 帧；不能四舍五入为一整帧、也不能忽略那部分字节。
type metricShortConn struct{ net.Conn }

func (metricShortConn) Write([]byte) (int, error) { return 7, errors.New("test: failed after prefix") }

func TestDeliveryMetricsPartialWriteAndLag(t *testing.T) {
	c, _ := newDeliveryQueueTestConn(t, 8, 4096)
	c.netConn = metricShortConn{c.netConn}
	dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryEvent}, 128)
	c.writeLoop()
	if got := c.server.DeliveryStats(); got.FanoutBytes != 7 || got.SlowConsumers != 0 || got.EnqueuedBytes != 128 {
		t.Fatalf("short write: %+v", got)
	}
	c, _ = newDeliveryQueueTestConn(t, 8, 4096)
	for range 16 {
		c.enqueueDelivery(wire.DeliveryMessage{Kind: wire.DeliveryEvent}, make([]byte, 128))
	}
	c.finish(wire.RelayReasonSlowConsumer, false)
	if got := c.server.DeliveryStats(); got.SlowConsumers != 1 || got.QueueRefused != 1 || got.Enqueued != 6 || got.FanoutBytes != 0 {
		t.Fatalf("one queue overflow, not one per subsequent enqueue: %+v", got)
	}
}

func TestDeliveryMetricsBoundedExportAndStore(t *testing.T) {
	s := new(Server)
	beforeCount := metrics.HistogramCount("relay.delivery.store.save", nil)
	s.dlMetrics.saved(3*time.Millisecond, 900, true)
	s.dlMetrics.saved(7*time.Millisecond, 99999, false)
	s.dlMetrics.receipt("gap")
	s.dlMetrics.receipt("rejected")
	s.dlMetrics.receipt("resume_required")
	for i := range 32768 {
		s.dlMetrics.receipt(string(rune(i)))
	} // 未知值不生成序列
	got := s.DeliveryStats()
	if got.StoreSaves != 1 || got.StoreUnconfirmed != 1 || got.StoreBytes != 900 || got.StoreSaveTime != 10*time.Millisecond || got.StoreSaveMax != 7*time.Millisecond || got.GapReceipts != 1 || got.RejectReceipts != 1 || got.ResumeReceipts != 1 {
		t.Fatalf("bad snapshot: %+v", got)
	}
	if count := metrics.HistogramCount("relay.delivery.store.save", nil); count != beforeCount+2 {
		t.Fatalf("Save histogram count advanced by %d, want 2", count-beforeCount)
	}
	if other := new(Server).DeliveryStats(); other != (DeliveryStats{}) {
		t.Fatalf("another Server inherited counters: %+v", other)
	}
	series := got.Metrics()
	if len(series) != 16 {
		t.Fatalf("exported %d series, want fixed schema", len(series))
	}
	for _, m := range series {
		if len(m.Labels) != 0 {
			t.Fatalf("unexpected labels %+v", m)
		}
	}
	text := string(metrics.PrometheusText(series))
	for _, want := range []string{"relay_delivery_store_confirmed_bytes_total 900\n", "relay_delivery_store_unconfirmed_total 1\n", "relay_delivery_store_save_max_nanos 7000000\n", "relay_delivery_gap_receipts_total 1\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q from %q", want, text)
		}
	}
	series[0].Value = -1
	if s.DeliveryStats().Metrics()[0].Value != 0 {
		t.Fatal("caller mutated Server via exported slice")
	}
}

func BenchmarkDeliveryMetricsFastPath(b *testing.B) {
	var s Server
	b.ReportAllocs()
	for b.Loop() {
		s.dlMetrics.admitted(128)
		deliveryPeak(&s.dlMetrics.queuePeak, 1024)
		s.dlMetrics.replaced.Add(1)
	}
}

// 用真实房间保存路径，比对存储取回的镜像长度，并在更高代次接管后强制下一次 Save 拒绝。
// 内存 Store 只用于可重复地控制 CAS，不证明 R3 确认、磁盘字节或机器故障恢复。
func TestDeliveryMetricsStoreBoundary(t *testing.T) {
	ctx := context.Background()
	store := delivery.NewMemoryStore()
	const key, owner = "metric-incarnation", "old-owner"
	if _, err := store.Acquire(ctx, key, 1, owner, true); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: Config{DeliveryBootID: owner, DeliveryStore: store}.WithDefaults(), stopped: ctx}
	r := &room{id: "metrics", server: s, delivery: &roomDelivery{mode: "recoverable", incarnation: key, generation: 1, ledger: delivery.NewLedger()}}
	if !r.commitEffects(&effects{changed: true}, false) {
		t.Fatal("initial Save unexpectedly failed")
	}
	rec, err := store.Acquire(ctx, key, 2, "next-owner", false)
	if err != nil || rec.Revision != 1 || len(rec.Data) == 0 {
		t.Fatalf("second writer: %+v, err=%v", rec, err)
	}
	if r.commitEffects(&effects{changed: true}, false) {
		t.Fatal("fenced writer claimed confirmation")
	}
	got := s.DeliveryStats()
	if got.StoreSaves != 1 || got.StoreUnconfirmed != 1 || got.StoreBytes != int64(len(rec.Data)) || got.StoreSaveMax <= 0 || got.StoreSaveTime < got.StoreSaveMax {
		t.Fatalf("commit stats %+v vs %d accepted bytes", got, len(rec.Data))
	}
}

func BenchmarkDeliveryMetricsContended(b *testing.B) {
	var s Server
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.dlMetrics.admitted(128)
			deliveryPeak(&s.dlMetrics.queuePeak, 1024)
			s.dlMetrics.replaced.Add(1)
		}
	})
}

func BenchmarkDeliveryMetricsRead(b *testing.B) {
	var s Server
	b.ReportAllocs()
	for b.Loop() {
		_ = s.DeliveryStats()
	}
}
