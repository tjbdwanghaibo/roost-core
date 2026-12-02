package lockstep

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
)

func TestSnapshotDownloadKeepsLiveFramesAndDoesNotRestore(t *testing.T) {
	live, downloads := newLaneLog(), newLaneLog()
	m := newSnapshotMatch(t, live, &referenceProvider{size: 512}, func(c *MatchConfig) {
		c.Snapshots.DownloadSender = pacedLog{downloads}
		c.Snapshots.ChunkBytes, c.Snapshots.BytesPerTick = 32, 64
	})
	if err := m.Attach(1, 101); err != nil {
		t.Fatal(err)
	}
	if err := m.StartSnapshotDownload(1); err != nil {
		t.Fatal(err)
	}
	if err := m.StartSnapshotDownload(1); !errors.Is(err, ErrSnapshotDownloadBusy) {
		t.Fatalf("duplicate: %v", err)
	}
	if m.CatchingUp(1) || !m.SnapshotDownloading(1) {
		t.Fatal("download was exposed as recovery")
	}
	if _, pinned := recoveryPin(m.catchups[101]); pinned {
		t.Fatal("download pinned history")
	}
	client, receiver := NewFrameAssembler(0), NewSnapshotReceiver(0)
	var complete *ReceivedSnapshot
	for tick := 1; tick <= 20; tick++ {
		if err := tickInputs(t, m); err != nil {
			t.Fatal(err)
		}
		for _, packet := range live.take(101) {
			if packet.reliable {
				t.Fatal("download used the recovery route")
			}
			if _, err := client.Receive(packet.data); err != nil {
				t.Fatal(err)
			}
		}
		if client.Next() != m.History().Latest()+1 {
			t.Fatalf("live paused on tick %d", tick)
		}
		for _, packet := range downloads.take(101) {
			if !IsSnapshotChunk(packet.data) {
				t.Fatal("background download emitted recovery history")
			}
			image, err := receiver.Accept(packet.data)
			if err != nil {
				t.Fatal(err)
			}
			if image != nil {
				complete = image
			}
		}
		if tick == 1 {
			awaitFetch(t, m)
		}
		if !m.SnapshotDownloading(1) {
			break
		}
	}
	if complete == nil || !bytes.Equal(complete.Data, referenceData(complete.Frame, 512)) {
		t.Fatal("download did not complete intact")
	}
	if m.SnapshotDownloading(1) || m.CatchingUp(1) || client.SnapshotInProgress() {
		t.Fatal("download changed the active assembler or left recovery pending")
	}
}

func TestRecoverySupersedesSnapshotDownload(t *testing.T) {
	for _, force := range []bool{false, true} {
		live, downloads := newLaneLog(), newLaneLog()
		m := newSnapshotMatch(t, live, &referenceProvider{size: 256}, func(c *MatchConfig) {
			c.Snapshots.DownloadSender = pacedLog{downloads}
		})
		if err := m.Attach(1, 101); err != nil {
			t.Fatal(err)
		}
		if err := m.StartSnapshotDownload(1); err != nil {
			t.Fatal(err)
		}
		if err := tickInputs(t, m); err != nil {
			t.Fatal(err)
		}
		awaitFetch(t, m)
		var err error
		if force {
			err = m.StartSnapshot(1)
		} else {
			err = m.StartCatchup(1, 1)
		}
		if err != nil {
			t.Fatal(err)
		}
		if m.SnapshotDownloading(1) || !m.CatchingUp(1) {
			t.Fatal("recovery did not supersede download")
		}
		if err := m.StartSnapshotDownload(1); !errors.Is(err, ErrSnapshotDownloadBusy) {
			t.Fatalf("download replaced recovery: %v", err)
		}
		m.Close()
	}
}

func TestSnapshotDownloadFailureUsesSeparateRoute(t *testing.T) {
	live, downloads := newLaneLog(), newLaneLog()
	provider := SnapshotProviderFunc(func(context.Context, SnapshotRequest) (Snapshot, error) {
		return Snapshot{}, ErrSnapshotUnavailable
	})
	m := newSnapshotMatch(t, live, provider, func(c *MatchConfig) {
		c.Snapshots.DownloadSender = pacedLog{downloads}
		c.CatchupMaxFailures = 1
	})
	if err := m.Attach(1, 101); err != nil {
		t.Fatal(err)
	}
	if err := m.StartSnapshotDownload(1); err != nil {
		t.Fatal(err)
	}
	if err := tickInputs(t, m); err != nil {
		t.Fatal(err)
	}
	awaitFetch(t, m)
	if err := tickInputs(t, m); !errors.Is(err, ErrCatchupUnservable) {
		t.Fatalf("failure: %v", err)
	}
	if err := tickInputs(t, m); err != nil {
		t.Fatal(err)
	}
	client := NewFrameAssembler(0)
	for _, p := range live.take(101) {
		if _, err := client.Receive(p.data); err != nil {
			t.Fatal("live route failed:", err)
		}
	}
	if client.Next() != m.History().Latest()+1 {
		t.Fatal("download failure paused live stream")
	}
	packets := downloads.take(101)
	if len(packets) != 1 || !IsCatchupNotice(packets[0].data) {
		t.Fatal("failure did not use download route")
	}
}

func TestSnapshotDownloadRejectsUnpacedSender(t *testing.T) {
	lanes := newLaneLog()
	_, err := NewMatch(MatchConfig{
		Sequencer: SequencerConfig{Players: []PlayerID{1}}, Datagrams: lanes,
		Snapshots: SnapshotConfig{Provider: &referenceProvider{size: 1}, DownloadSender: nettransport.TransportFunc{}},
	})
	if !errors.Is(err, ErrMatchConfigInvalid) {
		t.Fatalf("unpaced download: %v", err)
	}
}

// 后台下载与恢复 / 实时帧共用一个消息号时，客户端会把下载分块当成恢复快照交给正在运行的 FrameAssembler；
// 能看出路由的发送器（TCPSender）在 NewMatch 时就拒绝这种配置。
func TestSnapshotDownloadRejectsSharedMessageRoute(t *testing.T) {
	resolve := func(nettransport.SessionID) (string, bool) { return "s", true }
	push := func(context.Context, string, uint32, []byte) error { return nil }
	flush := func(context.Context, string) error { return nil }
	sender := func(id uint32) *TCPSender {
		s, err := NewTCPSender(id, 0, resolve, push, push, flush)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	live := sender(50002)
	for _, tc := range []struct {
		name     string
		download *TCPSender
		valid    bool
	}{
		{"same route", sender(50002), false},
		{"own route", sender(50003), true},
	} {
		_, err := NewMatch(MatchConfig{
			Sequencer: SequencerConfig{Players: []PlayerID{1}}, Datagrams: live, Reliable: live,
			Snapshots: SnapshotConfig{Provider: &referenceProvider{size: 1}, DownloadSender: tc.download},
		})
		if tc.valid != (err == nil) || (!tc.valid && !errors.Is(err, ErrMatchConfigInvalid)) {
			t.Fatalf("%s: NewMatch = %v", tc.name, err)
		}
	}
}

// snapshotCounter 把名为 name、标签含 labels 全部键值的计数加总。
func snapshotCounter(name string, labels map[string]string) int64 {
	var total int64
	for _, metric := range metrics.Snapshot() {
		if metric.Name != name {
			continue
		}
		matched := true
		for key, value := range labels {
			if metric.Labels[key] != value {
				matched = false
			}
		}
		if matched {
			total += metric.Value
		}
	}
	return total
}

// 后台下载不替换正在运行的模拟，失败时玩家照常在玩；强制恢复失败时玩家卡住。两者的字节与失败按
// transfer 标签分开计，失败告警只看 transfer="recovery" 就不会被下载噪声淹没。
func TestSnapshotDownloadMetricsAreLabelledApartFromRecovery(t *testing.T) {
	previous := metrics.DefaultRegistry()
	t.Cleanup(func() { metrics.SetDefaultRegistry(previous) })
	metrics.SetDefaultRegistry(metrics.NewRegistry())
	live, downloads := newLaneLog(), newLaneLog()
	m := newSnapshotMatch(t, live, &referenceProvider{size: 512}, func(c *MatchConfig) {
		c.Snapshots.DownloadSender = pacedLog{downloads}
		c.Snapshots.ChunkBytes, c.Snapshots.BytesPerTick = 32, 64
	})
	for player, session := range map[PlayerID]nettransport.SessionID{1: 101, 2: 102} {
		if err := m.Attach(player, session); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.StartSnapshotDownload(1); err != nil {
		t.Fatal(err)
	}
	for tick := 1; tick <= 40 && m.SnapshotDownloading(1); tick++ {
		if err := tickInputs(t, m); err != nil {
			t.Fatal(err)
		}
		if tick == 1 {
			awaitFetch(t, m)
		}
		live.take(101)
		downloads.take(101)
	}
	if m.SnapshotDownloading(1) {
		t.Fatal("download did not finish")
	}
	if got := snapshotCounter(MetricSnapshotBytes, map[string]string{"transfer": "download"}); got != 512 {
		t.Fatalf("lockstep.snapshot.bytes.total{transfer=download} = %d, want 512", got)
	}
	if got := snapshotCounter(MetricSnapshotBytes, map[string]string{"transfer": "recovery"}); got != 0 {
		t.Fatalf("a finished download counted %d recovery bytes", got)
	}
	// 下载传到一半断开：记在下载名下，不算恢复失败。
	if err := m.StartSnapshotDownload(2); err != nil {
		t.Fatal(err)
	}
	if err := tickInputs(t, m); err != nil {
		t.Fatal(err)
	}
	awaitFetch(t, m)
	if err := tickInputs(t, m); err != nil {
		t.Fatal(err)
	}
	if !m.SnapshotDownloading(2) {
		t.Fatal("second download finished before the detach")
	}
	m.Detach(2)
	if got := snapshotCounter(MetricSnapshotFailed, map[string]string{"reason": "detached", "transfer": "download"}); got != 1 {
		t.Fatalf("lockstep.snapshot.failed.total{reason=detached,transfer=download} = %d, want 1", got)
	}
	if got := snapshotCounter(MetricSnapshotFailed, map[string]string{"transfer": "recovery"}); got != 0 {
		t.Fatalf("a detached download counted %d recovery failures", got)
	}
}
