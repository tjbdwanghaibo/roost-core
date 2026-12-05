package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

type sample struct {
	Sequence     uint64 `json:"sequence"`
	PlannedNS    int64  `json:"planned_ns"`
	EnqueuedNS   int64  `json:"enqueued_ns"`
	WriteStartNS int64  `json:"write_start_ns"`
	WriteEndNS   int64  `json:"write_end_ns"`
	AckNS        int64  `json:"ack_ns"`
	AppliedNS    int64  `json:"applied_ns"`
	Rejected     bool   `json:"rejected"`
	WriteError   string `json:"write_error,omitempty"`
}
type frameEvent struct {
	Frame uint64 `json:"frame"`
	NS    int64  `json:"ns"`
}
type snapshotEvent struct {
	NS    int64 `json:"ns"`
	Bytes int   `json:"bytes"`
}
type linkEvent struct {
	NS       int64
	Active   dualconn.Mode
	Switches uint64
}

// 诊断单独启用。NS 都是客户端本地 elapsed；不能与服务端 NS 相减。
// PlainTCP 包含 socket 部分读写；DualStats 的物理计数由 Dual 实现提供。
type clientProgress struct {
	NS                                                                 int64
	ReadStartedNS, ReadCompletedNS, WriteStartedNS, WriteCompletedNS   int64
	PacketsRead, PacketsWritten, LogicalReadBytes, LogicalWrittenBytes uint64
	LastReadMessage, LastReadSequence, WritingMessage, WritingSequence uint32
	PlainTCP                                                           transport.TrafficReport
	Dual                                                               *dualconn.Stats `json:",omitempty"`
}
type clientDiagnostic struct {
	LocalAddr, RemoteAddr, Clock, ByteSemantics string
	Progress                                    []clientProgress
	DroppedSamples                              uint64
	CloseKind, CloseCause                       string
	CloseNS                                     int64
}
type outbound struct {
	packet *wire.Packet
	sample *sample
}
type benchClient struct {
	mu                              sync.Mutex
	player                          int
	conn                            transport.Conn
	observe                         observer
	writes                          chan outbound
	samples                         []*sample
	frames                          []frameEvent
	snapshots                       []snapshotEvent
	errors                          []string
	snapshotRequestNS               int64
	recoveryResumedNS               int64
	closedNS                        int64
	captureEndNS                    int64
	start                           time.Time
	links                           []linkEvent
	peakUnacknowledged, peakReceive int
	diagnostic                      *clientDiagnostic
	progress                        clientProgress
	traffic                         *transport.Traffic
}

func (c *benchClient) fail(err error) {
	c.mu.Lock()
	if len(c.errors) < 8 {
		c.errors = append(c.errors, err.Error())
	}
	if c.closedNS == 0 {
		c.closedNS = time.Since(c.start).Nanoseconds()
	}
	if c.diagnostic != nil && c.diagnostic.CloseKind == "" {
		c.diagnostic.CloseKind, c.diagnostic.CloseCause = "failure", err.Error()
		c.diagnostic.CloseNS = time.Since(c.start).Nanoseconds()
	}
	c.mu.Unlock()
	// 读侧校验失败也要打断可能阻塞的写入；生产时钟继续生成样本并记录拒绝，
	// 不能因一条连接提前退出就缩小 offered 分母。
	if c.conn != nil {
		_ = c.conn.Close()
	}
}
func (c *benchClient) read(ctx context.Context) {
	for {
		if c.diagnostic != nil {
			c.mu.Lock()
			c.progress.ReadStartedNS = time.Since(c.start).Nanoseconds()
			c.mu.Unlock()
		}
		p, err := c.conn.ReadPacket()
		if err != nil {
			if ctx.Err() == nil {
				c.fail(fmt.Errorf("read packet: %w", err))
			}
			return
		}
		now := time.Since(c.start).Nanoseconds()
		c.mu.Lock()
		if c.diagnostic != nil && c.captureEndNS == 0 {
			c.progress.ReadCompletedNS = now
			c.progress.PacketsRead++
			c.progress.LogicalReadBytes += uint64(wire.HeaderSize + len(p.Payload))
			c.progress.LastReadMessage, c.progress.LastReadSequence = p.MsgID, p.Seq
		}
		captureEnded := c.captureEndNS != 0 && now > c.captureEndNS
		c.mu.Unlock()
		if captureEnded {
			continue
		}
		if p.MsgID == inputReply {
			seq, e := parseInput(p.Payload)
			if e != nil {
				c.fail(e)
				return
			}
			c.mu.Lock()
			if c.captureEndNS != 0 && now > c.captureEndNS {
				c.mu.Unlock()
				continue
			}
			if seq == 0 || seq > uint64(len(c.samples)) || c.samples[seq-1].Rejected || c.samples[seq-1].AckNS != 0 {
				c.mu.Unlock()
				c.fail(errors.New("unknown, rejected or duplicate input reply"))
				return
			}
			c.samples[seq-1].AckNS = now
			c.mu.Unlock()
			continue
		}
		if p.MsgID == snapshotReply || p.MsgID == 0 {
			continue
		}
		got, e := c.observe.Observe(p)
		if e != nil {
			c.fail(fmt.Errorf("observe message %d: %w", p.MsgID, e))
			return
		}
		// 应用时间包含正式 Observe 的解码、校验与状态安装，不能使用入包时刻。
		now = time.Since(c.start).Nanoseconds()
		c.mu.Lock()
		if c.captureEndNS != 0 && now > c.captureEndNS {
			c.mu.Unlock()
			continue
		}
		if got.Frame > 0 && (len(c.frames) == 0 || got.Frame > c.frames[len(c.frames)-1].Frame) {
			c.frames = append(c.frames, frameEvent{got.Frame, now})
		}
		for _, seq := range got.InputSequences {
			if seq > 0 && seq <= uint64(len(c.samples)) && c.samples[seq-1].AppliedNS == 0 {
				c.samples[seq-1].AppliedNS = now
			}
		}
		if got.SnapshotComplete {
			c.snapshots = append(c.snapshots, snapshotEvent{now, got.SnapshotBytes})
		}
		if got.RecoveryResumed && c.recoveryResumedNS == 0 {
			c.recoveryResumedNS = now
		}
		c.mu.Unlock()
	}
}
func (c *benchClient) write(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case out, ok := <-c.writes:
			if !ok {
				return
			}
			began := time.Since(c.start).Nanoseconds()
			if c.diagnostic != nil {
				c.mu.Lock()
				c.progress.WriteStartedNS = began
				c.progress.WritingMessage, c.progress.WritingSequence = out.packet.MsgID, out.packet.Seq
				c.mu.Unlock()
			}
			if out.sample != nil {
				c.mu.Lock()
				out.sample.WriteStartNS = began
				c.mu.Unlock()
			}
			err := c.conn.WritePackets([]*wire.Packet{out.packet})
			ended := time.Since(c.start).Nanoseconds()
			if c.diagnostic != nil {
				c.mu.Lock()
				if c.captureEndNS == 0 {
					c.progress.WriteCompletedNS = ended
					if err == nil {
						c.progress.PacketsWritten++
						c.progress.LogicalWrittenBytes += uint64(wire.HeaderSize + len(out.packet.Payload))
					}
				}
				c.mu.Unlock()
			}
			if out.sample != nil {
				c.mu.Lock()
				out.sample.WriteEndNS = ended
				if err != nil {
					out.sample.WriteError = err.Error()
				}
				c.mu.Unlock()
			}
			if err != nil {
				if ctx.Err() == nil {
					c.fail(fmt.Errorf("write message %d: %w", out.packet.MsgID, err))
				}
				return
			}
		}
	}
}
func (c *benchClient) offer(ctx context.Context, o options) {
	defer close(c.writes)
	period := 50 * time.Millisecond
	until := o.Warmup + o.Duration
	offset := time.Duration(c.player-1) * period / time.Duration(o.Players)
	var seq uint64
	snapshotSent := false
	for planned := offset; planned < until; planned += period {
		wait := time.Until(c.start.Add(planned))
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !snapshotSent && c.player == 1 && o.SnapshotAfter > 0 && planned >= o.SnapshotAfter {
			c.mu.Lock()
			c.snapshotRequestNS = time.Since(c.start).Nanoseconds()
			c.mu.Unlock()
			select {
			case c.writes <- outbound{packet: &wire.Packet{MsgID: snapshotMessage, Seq: math.MaxUint32}}:
				snapshotSent = true
			default:
				c.fail(errors.New("snapshot producer queue exhausted"))
				snapshotSent = true
			}
		}
		seq++
		s := &sample{Sequence: seq, PlannedNS: int64(planned), EnqueuedNS: time.Since(c.start).Nanoseconds()}
		c.mu.Lock()
		c.samples = append(c.samples, s)
		c.mu.Unlock()
		p := &wire.Packet{MsgID: inputMessage, Seq: uint32(seq), Payload: inputPayload(seq)}
		select {
		case c.writes <- outbound{packet: p, sample: s}:
		default:
			c.mu.Lock()
			s.Rejected = true
			c.mu.Unlock()
		}
	}
}

func runClient(ctx context.Context, o options) error {
	if err := currentWorkload(o); err != nil {
		return err
	}
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	clients := make([]*benchClient, o.Players)
	var connect sync.WaitGroup
	failures := make(chan error, o.Players)
	for i := range clients {
		connect.Add(1)
		go func(i int) {
			defer connect.Done()
			conn, traffic, e := dialBenchClient(lifetime, o, i+1)
			if e != nil {
				failures <- e
				return
			}
			var observe observer
			if o.Scenario == "lockstep" {
				observe, e = newLockstepObserver(i + 1)
			} else {
				observe, e = newRoomObserver(i + 1)
			}
			if e != nil {
				conn.Close()
				failures <- e
				return
			}
			c := &benchClient{player: i + 1, conn: conn, observe: observe, writes: make(chan outbound, 128), traffic: traffic}
			if o.Diagnostic {
				c.diagnostic = &clientDiagnostic{RemoteAddr: conn.RemoteAddr(), Clock: "client monotonic elapsed nanoseconds; independent of server clock",
					ByteSemantics: "PlainTCP socket returns include auth and partial reads/writes, exclude kernel retransmissions; logical packets count only after RS parsing"}
				if local, ok := conn.(interface{ LocalAddr() string }); ok {
					c.diagnostic.LocalAddr = local.LocalAddr()
				}
			}
			clients[i] = c
		}(i)
	}
	connect.Wait()
	close(failures)
	var connectErrors []string
	for e := range failures {
		connectErrors = append(connectErrors, e.Error())
	}
	if len(connectErrors) > 0 {
		for _, c := range clients {
			if c != nil {
				c.conn.Close()
			}
		}
		_ = writeJSON(o.Out, map[string]any{"benchmark_schema": benchmarkSchema, "transport_contract": transportContract(o.Mode), "connect_errors": connectErrors, "options": o})
		return errors.New("one or more connections failed")
	}
	start := time.Now()
	ready := map[string]any{"benchmark_schema": benchmarkSchema, "transport_contract": transportContract(o.Mode), "started_unix_ns": start.UnixNano(), "players": o.Players, "warmup_ns": int64(o.Warmup), "duration_ns": int64(o.Duration)}
	var frameClock *rollingFrameClock
	if ls5LedgerEnabled && o.SingleRoomStudy && o.Scenario == "lockstep" {
		monoStart, monoError := monotonicOrigin(start)
		var err error
		// 与 ready 共用一次 CLOCK_MONOTONIC 标定，所有玩家共用 start。
		ready["started_monotonic_ns"], ready["monotonic_uncertainty_ns"] = monoStart, monoError
		frameClock, err = readRollingFrameClock(monoStart, monoError)
		if err != nil {
			for _, c := range clients {
				c.conn.Close()
			}
			return err
		}
	}
	var workers, producers sync.WaitGroup
	for _, c := range clients {
		c.start = start
		if ls5LedgerEnabled && o.SingleRoomStudy && o.Scenario == "lockstep" {
			c.observe.(*lockstepObserver).ls5 = newLS5Consumer(c.start)
		}
		workers.Add(3)
		go func() { defer workers.Done(); c.read(lifetime) }()
		go func() { defer workers.Done(); c.write(lifetime) }()
		go func() { defer workers.Done(); c.watchLink(lifetime) }()
		producers.Add(1)
		go func() { defer producers.Done(); c.offer(lifetime, o) }()
	}
	if err := writeJSON(o.Ready, ready); err != nil {
		cancel()
		for _, c := range clients {
			c.conn.Close()
		}
		producers.Wait()
		workers.Wait()
		return err
	}
	producers.Wait()
	timer := time.NewTimer(o.Drain)
	select {
	case <-ctx.Done():
		timer.Stop()
	case <-timer.C:
	}
	captureEnd := time.Since(start).Nanoseconds()
	for _, c := range clients {
		c.sampleLink()
		c.mu.Lock()
		c.captureEndNS = captureEnd
		c.mu.Unlock()
	}
	// 编排器收到 drained 后在独立控制面停止场景发送，再写 stopped。
	// 只用于基准的计划退出；测量与 drain 期间的异常仍照常记录。
	var finishErr error
	if o.Ready != "" && ctx.Err() == nil {
		finishErr = writeJSON(o.Ready+".drained", map[string]any{"at_unix_ns": time.Now().UnixNano()})
		if finishErr == nil {
			deadline := time.NewTimer(10 * time.Second)
			poll := time.NewTicker(10 * time.Millisecond)
		waitForStop:
			for {
				if _, err := os.Stat(o.Ready + ".stopped"); err == nil {
					break
				} else if !errors.Is(err, os.ErrNotExist) {
					finishErr = err
					break
				}
				select {
				case <-ctx.Done():
					finishErr = ctx.Err()
					break waitForStop
				case <-deadline.C:
					finishErr = errors.New("benchmark controller did not stop scene")
					break waitForStop
				case <-poll.C:
				}
			}
			deadline.Stop()
			poll.Stop()
		}
	}
	cancel()
	for _, c := range clients {
		c.sampleLink()
		if c.diagnostic != nil {
			c.mu.Lock()
			if c.diagnostic.CloseKind == "" {
				c.diagnostic.CloseKind = "planned_after_capture"
				c.diagnostic.CloseNS = time.Since(start).Nanoseconds()
			}
			c.mu.Unlock()
		}
		c.conn.Close()
	}
	workers.Wait()
	var rows []clientRow
	for _, c := range clients {
		rows = append(rows, c.result(o))
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	report := map[string]any{"benchmark_schema": benchmarkSchema, "transport_contract": transportContract(o.Mode), "options": o, "started_unix_ns": start.UnixNano(), "elapsed_seconds": time.Since(start).Seconds(), "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "gomaxprocs": runtime.GOMAXPROCS(0), "heap_bytes": mem.HeapAlloc, "clients": rows}
	if frameClock != nil {
		report["frame_clock"] = frameClock
	}
	if err := writeJSON(o.Out, report); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if finishErr != nil {
		return finishErr
	}
	for _, row := range rows {
		if len(row.Errors) > 0 || !row.ACKComplete {
			return errors.New("client failure or incomplete offered/ACK sample set; inspect output")
		}
	}
	return nil
}

type distribution struct {
	Count                    int `json:"count"`
	P50, P95, P99, P999, Max float64
}

func distributionOf(v []float64) distribution {
	if len(v) == 0 {
		return distribution{}
	}
	slices.Sort(v)
	get := func(p float64) float64 { return v[max(0, int(math.Ceil(float64(len(v))*p))-1)] }
	return distribution{len(v), get(.5), get(.95), get(.99), get(.999), v[len(v)-1]}
}

type clientRow struct {
	LockstepLedger                                                        *ls5ClientReport    `json:"lockstep_ledger,omitempty"`
	Native                                                                *nativeClientReport `json:",omitempty"`
	Diagnostic                                                            *clientDiagnostic   `json:",omitempty"`
	ExpectedOffered, NotGenerated, WriteFailed, Unacknowledged, Unapplied int
	ACKComplete, AppliedComplete                                          bool
	InputAckFromPlanMS, InputAppliedFromPlanMS                            distribution
	Links                                                                 []linkEvent
	PeakUnacknowledgedBytes, PeakReceiveBytes                             int
	Player                                                                int
	Offered, Written, Acknowledged, Applied, ProducerRejected             int
	Errors                                                                []string
	ClosedNS                                                              int64
	CaptureEndNS                                                          int64
	InputAckMS, InputAppliedMS, SendQueueMS, SchedulerLateMS, FrameGapMS  distribution
	EndSilenceMS                                                          float64
	SnapshotRequestedNS                                                   int64
	RecoveryResumedNS                                                     int64
	Snapshots                                                             []snapshotEvent
	Samples                                                               []*sample
	Frames                                                                []frameEvent
}

func (c *benchClient) result(o options) clientRow {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := clientRow{Player: c.player, Links: c.links, PeakUnacknowledgedBytes: c.peakUnacknowledged, PeakReceiveBytes: c.peakReceive, Errors: c.errors, ClosedNS: c.closedNS, SnapshotRequestedNS: c.snapshotRequestNS, Snapshots: c.snapshots, Samples: c.samples, Frames: c.frames}
	r.RecoveryResumedNS = c.recoveryResumedNS
	if source, ok := c.conn.(interface{ NativeReport() nativeClientReport }); ok {
		report := source.NativeReport()
		r.Native = &report
	}
	r.Diagnostic = c.diagnostic
	r.CaptureEndNS = c.captureEndNS
	if ls5LedgerEnabled {
		if consumer, ok := c.observe.(*lockstepObserver); ok && consumer.ls5 != nil {
			r.LockstepLedger = consumer.ls5.report(c.captureEndNS)
		}
	}
	var ack, applied, ackFromPlan, appliedFromPlan, queue, late, gaps []float64
	end := int64(o.Warmup + o.Duration)
	period := 50 * time.Millisecond
	offset := time.Duration(c.player-1) * period / time.Duration(o.Players)
	for planned := offset; planned < o.Warmup+o.Duration; planned += period {
		if planned >= o.Warmup {
			r.ExpectedOffered++
		}
	}
	for _, s := range c.samples {
		if s.PlannedNS < int64(o.Warmup) || s.PlannedNS >= end {
			continue
		}
		r.Offered++
		if s.Rejected {
			r.ProducerRejected++
		}
		if s.WriteError != "" {
			r.WriteFailed++
		} else if s.WriteEndNS > 0 {
			r.Written++
		}
		late = append(late, float64(s.EnqueuedNS-s.PlannedNS)/1e6)
		if s.WriteStartNS > 0 {
			queue = append(queue, float64(s.WriteStartNS-s.EnqueuedNS)/1e6)
		}
		if s.AckNS > 0 {
			r.Acknowledged++
			ack = append(ack, float64(s.AckNS-s.EnqueuedNS)/1e6)
			ackFromPlan = append(ackFromPlan, float64(s.AckNS-s.PlannedNS)/1e6)
		}
		if s.AppliedNS > 0 {
			r.Applied++
			applied = append(applied, float64(s.AppliedNS-s.EnqueuedNS)/1e6)
			appliedFromPlan = append(appliedFromPlan, float64(s.AppliedNS-s.PlannedNS)/1e6)
		}
	}
	for i := 1; i < len(c.frames); i++ {
		before, after := c.frames[i-1].NS, c.frames[i].NS
		if after >= int64(o.Warmup) && before < end {
			gaps = append(gaps, float64(after-before)/1e6)
		}
	}
	last := int64(o.Warmup)
	for _, f := range c.frames {
		if f.NS > last && f.NS <= end {
			last = f.NS
		}
	}
	r.EndSilenceMS = float64(max(0, end-last)) / 1e6
	// 分位数只来自已观察样本；完整率同时输出，缺样本不能被当作低延迟成功。
	r.NotGenerated = max(0, r.ExpectedOffered-r.Offered)
	r.Unacknowledged = r.Offered - r.Acknowledged
	r.Unapplied = r.Offered - r.Applied
	r.ACKComplete = r.NotGenerated == 0 && r.ProducerRejected == 0 && r.WriteFailed == 0 && r.Unacknowledged == 0
	r.AppliedComplete = r.NotGenerated == 0 && r.Unapplied == 0
	r.InputAckFromPlanMS = distributionOf(ackFromPlan)
	r.InputAppliedFromPlanMS = distributionOf(appliedFromPlan)
	r.InputAckMS = distributionOf(ack)
	r.InputAppliedMS = distributionOf(applied)
	r.SendQueueMS = distributionOf(queue)
	r.SchedulerLateMS = distributionOf(late)
	r.FrameGapMS = distributionOf(gaps)
	return r
}

func (c *benchClient) sampleLink() bool {
	if source, ok := c.conn.(interface {
		BenchmarkLink() (dualconn.Mode, uint64)
	}); ok {
		active, switches := source.BenchmarkLink()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.captureEndNS != 0 {
			return false
		}
		if len(c.links) == 0 || c.links[len(c.links)-1].Active != active || c.links[len(c.links)-1].Switches != switches {
			c.links = append(c.links, linkEvent{time.Since(c.start).Nanoseconds(), active, switches})
		}
		return true
	}
	stats, ok := c.conn.(interface{ DualStats() (dualconn.Stats, bool) })
	if !ok {
		return false
	}
	state, dual := stats.DualStats()
	if !dual {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.captureEndNS != 0 {
		return false
	}
	c.peakUnacknowledged = max(c.peakUnacknowledged, state.UnacknowledgedBytes)
	c.peakReceive = max(c.peakReceive, state.BufferedReceiveBytes)
	if len(c.links) == 0 || c.links[len(c.links)-1].Active != state.Active || c.links[len(c.links)-1].Switches != state.Switches {
		c.links = append(c.links, linkEvent{time.Since(c.start).Nanoseconds(), state.Active, state.Switches})
	}
	return true
}

func (c *benchClient) watchLink(ctx context.Context) {
	if c.diagnostic != nil {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			c.sampleLink()
			if !c.sampleDiagnostic() {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for c.sampleLink() {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *benchClient) sampleDiagnostic() bool {
	plain := c.traffic.Snapshot()
	var dual *dualconn.Stats
	if source, ok := c.conn.(interface{ DualStats() (dualconn.Stats, bool) }); ok {
		if state, yes := source.DualStats(); yes {
			dual = &state
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.diagnostic == nil || c.captureEndNS != 0 {
		return false
	}
	sample := c.progress
	sample.NS = time.Since(c.start).Nanoseconds()
	sample.PlainTCP, sample.Dual = plain, dual
	// 最多约 6.8 分钟诊断；满后停止添加并明确报告，避免遥测无限驻留。
	if len(c.diagnostic.Progress) < 4096 {
		c.diagnostic.Progress = append(c.diagnostic.Progress, sample)
	} else {
		c.diagnostic.DroppedSamples++
	}
	return true
}
