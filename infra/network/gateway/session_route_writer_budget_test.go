package gateway

import (
	"context"
	"errors"
	"testing"
)

// A replaced Grant and a disconnected socket may still have a batch in writeLoop.
// The successor cannot double-spend that seat; the old batch retires exactly once.
func TestFPSWriterCreditSurvivesDequeuedBatchAndRebind(t *testing.T) {
	base := RouteGrant{RunID: "run", Seat: 1, GrantID: "first"}
	b := &fpsWriterBudget{perSeat: 100, seats: map[fpsWriteSeat]int64{}, runs: map[fpsWriteRun]int64{}}
	old := &routeStream{grant: base, writerBudget: b}
	base.GrantID = "replacement"
	next := &routeStream{grant: base, writerBudget: b}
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
