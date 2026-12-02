package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

type measuredConn struct {
	packets      chan *wire.Packet
	done         chan struct{}
	once         sync.Once
	writeErr     error
	blockWrite   bool
	readWaiting  chan struct{}
	writeWaiting chan struct{}
}

func (c *measuredConn) ReadPacket() (*wire.Packet, error) {
	if c.readWaiting != nil {
		select {
		case c.readWaiting <- struct{}{}:
		default:
		}
	}
	select {
	case p := <-c.packets:
		return p, nil
	case <-c.done:
		return nil, io.EOF
	}
}
func (c *measuredConn) WritePackets([]*wire.Packet) error {
	if c.writeWaiting != nil {
		c.writeWaiting <- struct{}{}
	}
	if c.blockWrite {
		<-c.done
	}
	return c.writeErr
}

func TestDiagnosticShowsBlockedWriteAndPreservesCaptureCutoff(t *testing.T) {
	conn := &measuredConn{done: make(chan struct{}), blockWrite: true, writeErr: io.ErrClosedPipe, writeWaiting: make(chan struct{}, 1)}
	c := &benchClient{player: 1, conn: conn, start: time.Now(), writes: make(chan outbound, 1), diagnostic: &clientDiagnostic{}}
	c.writes <- outbound{packet: &wire.Packet{MsgID: inputMessage, Seq: 7, Payload: inputPayload(7)}}
	close(c.writes)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { c.write(ctx); close(finished) }()
	<-conn.writeWaiting
	if !c.sampleDiagnostic() {
		t.Fatal("diagnostic stopped before capture ended")
	}
	sample := c.diagnostic.Progress[0]
	if sample.WriteStartedNS == 0 || sample.WriteCompletedNS != 0 || sample.PacketsWritten != 0 || sample.WritingSequence != 7 {
		t.Fatalf("blocked write was reported complete: %+v", sample)
	}
	c.mu.Lock()
	c.captureEndNS = time.Since(c.start).Nanoseconds()
	c.mu.Unlock()
	cancel()
	_ = conn.Close()
	<-finished
	if c.sampleDiagnostic() || len(c.diagnostic.Progress) != 1 {
		t.Fatal("post-capture sample leaked into measurement")
	}
}
func (c *measuredConn) Close() error     { c.once.Do(func() { close(c.done) }); return nil }
func (*measuredConn) RemoteAddr() string { return "measurement-test" }

func TestCommonWriteFailureAndMissingSamplesAreNotSuccess(t *testing.T) {
	conn := &measuredConn{done: make(chan struct{}), writeErr: errors.New("failed write")}
	c := &benchClient{player: 1, conn: conn, start: time.Now(), writes: make(chan outbound, 1)}
	s := &sample{Sequence: 1, EnqueuedNS: 1}
	c.samples = []*sample{s}
	c.writes <- outbound{packet: &wire.Packet{}, sample: s}
	close(c.writes)
	c.write(context.Background())
	row := c.result(options{Players: 1, Duration: 100 * time.Millisecond})
	if row.Written != 0 || row.WriteFailed != 1 || row.ExpectedOffered != 2 || row.NotGenerated != 1 || row.Unacknowledged != 1 || row.ACKComplete || row.AppliedComplete {
		t.Fatalf("failed/censored samples passed: %+v", row)
	}
}

func TestCommonReadFailureUnblocksWriter(t *testing.T) {
	conn := &measuredConn{done: make(chan struct{}), packets: make(chan *wire.Packet, 1), blockWrite: true, writeErr: io.ErrClosedPipe}
	conn.packets <- &wire.Packet{MsgID: inputReply, Payload: []byte("bad PB")}
	c := &benchClient{player: 1, conn: conn, start: time.Now(), writes: make(chan outbound, 1)}
	c.writes <- outbound{packet: &wire.Packet{}}
	close(c.writes)
	written := make(chan struct{})
	go func() { c.write(context.Background()); close(written) }()
	c.read(context.Background())
	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("reader failure left writer blocked")
	}
}

type pausedObserver struct{ entered, release chan struct{} }

func (o pausedObserver) Observe(*wire.Packet) (observed, error) {
	close(o.entered)
	<-o.release
	return observed{Frame: 1, InputSequences: []uint64{1}, SnapshotComplete: true, SnapshotBytes: 8}, nil
}
func TestCommonAppliedClockIncludesObserver(t *testing.T) {
	conn := &measuredConn{done: make(chan struct{}), packets: make(chan *wire.Packet, 1), readWaiting: make(chan struct{}, 1)}
	observe := pausedObserver{make(chan struct{}), make(chan struct{})}
	c := &benchClient{player: 1, conn: conn, observe: observe, start: time.Now(), samples: []*sample{{Sequence: 1}}}
	conn.packets <- &wire.Packet{MsgID: stateMessage}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() { c.read(ctx); close(finished) }()
	<-conn.readWaiting
	<-observe.entered
	released := time.Since(c.start).Nanoseconds()
	close(observe.release)
	<-conn.readWaiting // 第二次 Read 在 Observe 及时间记录之后进入。
	cancel()
	_ = conn.Close()
	<-finished
	if c.samples[0].AppliedNS < released || c.snapshots[0].NS < released || c.frames[0].NS < released {
		t.Fatal("applied/frame/snapshot timestamp predates completed observer")
	}
}

func TestCommonOpenLoopResultKeepsRejectionsAndPlanLatency(t *testing.T) {
	c := &benchClient{player: 1, samples: []*sample{
		{Sequence: 1, PlannedNS: 0, EnqueuedNS: 10_000_000, WriteStartNS: 11_000_000, WriteEndNS: 12_000_000, AckNS: 20_000_000, AppliedNS: 30_000_000},
		{Sequence: 2, PlannedNS: 50_000_000, EnqueuedNS: 50_000_000, Rejected: true},
	}}
	row := c.result(options{Players: 1, Duration: 100 * time.Millisecond})
	if row.Offered != 2 || row.ProducerRejected != 1 || row.Acknowledged != 1 || row.Applied != 1 || row.ACKComplete || row.InputAckMS.Max != 10 || row.InputAckFromPlanMS.Max != 20 || row.InputAppliedMS.Max != 20 || row.InputAppliedFromPlanMS.Max != 30 {
		t.Fatalf("open-loop denominator/clock changed: %+v", row)
	}
}
