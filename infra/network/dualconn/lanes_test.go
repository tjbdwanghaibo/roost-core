package dualconn

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestBulkGapDoesNotBlockRealtimeOrInterleaveMessages(t *testing.T) {
	c := idleConn(t, Hybrid)
	defer c.Close()
	feed := func(lane byte, seq uint64, more bool, text string) {
		t.Helper()
		if err := c.receive(message{kind: msgData, epoch: 1, lane: lane, seq: seq, more: more, payload: []byte(text)}, linkTCP, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	feed(laneBulk, 2, false, "-tail")
	feed(laneRealtime, 1, false, "live")
	data := make([]byte, 4)
	if _, err := io.ReadFull(c, data); err != nil || string(data) != "live" {
		t.Fatalf("live blocked by bulk gap: %q %v", data, err)
	}
	feed(laneBulk, 1, true, "snapshot")
	feed(laneRealtime, 2, false, "next")
	data = make([]byte, len("snapshot-tailnext"))
	if _, err := io.ReadFull(c, data); err != nil || string(data) != "snapshot-tailnext" {
		t.Fatalf("interleaved application frame: %q %v", data, err)
	}
	if c.rxBytes != 0 || c.rxChunks != 0 || len(c.bulk.rxPending) != 0 {
		t.Fatal("receive ownership leaked")
	}
}

func TestBulkPartialMessageAndACKRemainIndependent(t *testing.T) {
	c := idleConn(t, Hybrid)
	defer c.Close()
	now := time.Now()
	if err := c.receive(message{kind: msgData, epoch: 1, lane: laneBulk, seq: 1, more: true, payload: []byte("head")}, linkTCP, now); err != nil {
		t.Fatal(err)
	}
	if len(c.rx) != 0 || c.bulk.recvSeq != 1 || c.recvSeq != 0 {
		t.Fatal("partial bulk escaped or advanced realtime prefix")
	}
	for range 6 {
		if _, err := c.WriteBulkMessage(bytes.Repeat([]byte{1}, chunkSize)); err != nil {
			t.Fatal(err)
		}
	}
	c.bulk.highestSent = c.bulk.txSeq
	if err := c.acknowledge(1, now); !errors.Is(err, ErrProtocol) {
		t.Fatalf("bulk ACK accepted as realtime ACK: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := c.PaceWrites(ctx); err != nil {
		t.Fatalf("realtime pacing waited for bulk: %v", err)
	}
	if err := c.PaceBulkWrites(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bulk not paced: %v", err)
	}
	if err := c.acknowledgeLane(&c.bulk, c.bulk.txSeq, 0, now); err != nil || c.txBytes != 0 {
		t.Fatalf("bulk ACK did not release its ownership: %v", err)
	}
	if c.ensureKCP(laneBulk) == c.kcp {
		t.Fatal("bulk and realtime share KCP's ordered receive queue")
	}
}

func TestTakeoverPreservesBothLanePrefixes(t *testing.T) {
	c := idleConn(t, Hybrid)
	defer c.Close()
	now := time.Now()
	for _, id := range []byte{laneRealtime, laneBulk} {
		if err := c.receive(message{kind: msgData, epoch: 1, lane: id, seq: 2, payload: []byte{byte('a' + id)}}, linkTCP, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.switchTCP(now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []byte{laneRealtime, laneBulk} {
		m := message{kind: msgData, epoch: 2, lane: id, seq: 1, payload: []byte{byte('A' + id)}}
		if err := c.receive(m, linkTCP, now); err != nil {
			t.Fatal(err)
		}
		if err := c.receive(m, linkTCP, now); err != nil {
			t.Fatal(err)
		}
	}
	data := make([]byte, 4)
	if _, err := io.ReadFull(c, data); err != nil || string(data) != "AaBb" {
		t.Fatalf("lane replay lost/duplicated data: %q %v", data, err)
	}
}

func TestBulkAdmissionReservesRealtimeCapacity(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.config.MaxBufferedBytes = 2 * (chunkSize + messageHeader)
	data := bytes.Repeat([]byte{1}, chunkSize)
	if _, err := c.WriteBulkMessage(data); err != nil {
		t.Fatal(err)
	}
	_ = c.SetWriteDeadline(time.Now().Add(time.Millisecond))
	if _, err := c.WriteBulkMessage(data); err == nil {
		t.Fatal("bulk exhausted the realtime reserve")
	}
	_ = c.SetWriteDeadline(time.Time{})
	if _, err := c.WriteMessage([]byte("live")); err != nil {
		t.Fatal("bulk prevented realtime admission:", err)
	}
	if err := c.Close(); err != nil || c.txBytes != 0 || len(c.bulk.tx) != 0 {
		t.Fatal("close retained bulk replay ownership")
	}
}

func TestLaneWireValidation(t *testing.T) {
	valid := message{kind: msgData, epoch: 1, lane: laneBulk, seq: 1, more: true, payload: []byte{1}}
	decoded, err := decodeMessage(encodeMessage(valid))
	if err != nil || decoded.lane != laneBulk || !decoded.more {
		t.Fatalf("lane/message boundary not encoded: %+v %v", decoded, err)
	}
	for _, invalid := range []message{
		{kind: msgData, epoch: 1, lane: 2, seq: 1, payload: []byte{1}},
		{kind: msgAck, epoch: 1, more: true},
	} {
		if _, err := decodeMessage(encodeMessage(invalid)); !errors.Is(err, ErrProtocol) {
			t.Fatalf("invalid lane/header accepted: %+v %v", invalid, err)
		}
	}
}

// FlushBulkWrites 是跨 lane 屏障：调用时已写入恢复 lane 的数据全部被对端确认前不返回。
func TestFlushBulkWritesWaitsForEveryBulkAcknowledgement(t *testing.T) {
	c := idleConn(t, TCP)
	if _, err := c.WriteBulkMessage([]byte("snapshot tail")); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := c.FlushBulkWrites(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("flush returned before the tail was acknowledged: %v", err)
	}
	if err := c.acknowledgeLane(&c.bulk, c.bulk.txSeq, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.FlushBulkWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
}
