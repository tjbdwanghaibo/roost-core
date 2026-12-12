package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	sr "github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
)

// A replaced Grant and a disconnected socket may still have a batch in writeLoop.
// The successor cannot double-spend that seat; the old batch retires exactly once.
func TestFPSWriterCreditSurvivesDequeuedBatchAndRebind(t *testing.T) {
	base := RouteGrant{RunID: "run", Seat: 1, GrantID: "first"}
	b := &fpsWriterBudget{perSeat: 100, seats: map[fpsWriteSeat]int64{}, runs: map[fpsWriteRun]int64{}}
	old := &routeStream{grant: base, writerBudget: b, writerSeat: keyForWrite(base)}
	base.GrantID = "replacement"
	next := &routeStream{grant: base, writerBudget: b, writerSeat: keyForWrite(base)}
	global := &outboundBudget{limit: 4096}
	socket := func() *tcpSession {
		return &tcpSession{wake: make(chan struct{}, 1), maxQueuedBytes: 4096, maxPayloadBytes: 512, budget: global}
	}
	put := func(s *tcpSession, r *routeStream) error {
		_, err := s.enqueue(context.Background(), outboundFrame{route: true, routeEntries: 8, routeBytes: 1024, routeGlobalBytes: 4096, routeStream: r, payload: make([]byte, 44)}, enqueueAdmit)
		return err
	}
	a, c := socket(), socket()
	if err := put(a, old); err != nil {
		t.Fatal(err)
	}
	batch := a.queue
	a.queue = nil // writer has the frame but has not completed the write
	if err := put(c, next); !errors.Is(err, ErrAdmissionFull) || global.resident() != 60 {
		t.Fatal("wrote past rebind or charged refused bytes", err, global.resident())
	}
	key := keyForWrite(base).fpsWriteRun
	if b.runs[key] != 60 {
		t.Fatal("batch released on dequeue")
	}
	a.releaseOutbound()
	if err := put(c, next); err != nil {
		t.Fatal(err)
	}
	c.dequeuedLocked(c.queue[0])
	c.queue = nil
	c.releaseOutbound()
	if len(b.runs) != 0 || len(b.seats) != 0 || global.resident() != 0 || len(batch) != 1 {
		t.Fatal("credit leak or double release")
	}
}

// 续期同一授权（只延长期限）与 writer 回收写预算并发：writer 按安装时定下的席位记账，
// 不读会被续期改写的 grant。-race 下验证两边没有数据竞争，账最后归零。
func TestFPSWriterCreditDoesNotReadTheGrantARenewalRewrites(t *testing.T) {
	f := newRouteFixture(t)
	b := &fpsWriterBudget{perSeat: 1 << 20, seats: map[fpsWriteSeat]int64{}, runs: map[fpsWriteRun]int64{}}
	f.gate.fpsWriterBudget.Store(b)
	ctx := t.Context()
	g := f.grant("a", 1, false, 0)
	f.install(g, "", 1)
	f.active(g, 1)
	done := make(chan error, 1)
	go func() {
		for seq := uint64(2); seq < 120; seq++ {
			if err := f.gate.DeliverRoute(ctx, g.Owner, RouteFrame{g, g.FrameMessageID, seq, false, []byte("delta")}); err != nil {
				done <- err
				return
			}
			f.read(sr.FPSFrame) // 一帧写完再发下一帧，不让路由帧条数上限先把流关掉
		}
		done <- nil
	}()
	renewed := g
	for v := uint64(2); v < 120; v++ {
		renewed.ExpiresUnixMilli++
		if _, err := f.gate.InstallRoute(ctx, g.Binding.Game, renewed, "", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		left := len(b.seats) + len(b.runs)
		b.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writer credit not returned after every frame was written")
		}
		time.Sleep(time.Millisecond)
	}
}
