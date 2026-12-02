package gateway

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// release 模拟读池立即把同一块内存交给另一连接，确定性覆盖异步复用窗口。
// 原样响应及子切片响应都允许引用当前同步 dispatch 的输入；Gate 负责保持租期。
func TestTCPDispatchKeepsPayloadUntilReplyWritten(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "direct"
		if queued {
			name = "queued"
		}
		t.Run(name, func(t *testing.T) {
			session, peer := pipeSession(t, 2*time.Second)
			if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if queued {
				if err := session.pushKind(context.Background(), 201, []byte("earlier push"), 0); err != nil {
					t.Fatal(err)
				}
				waitOutbound(t, session, "earlier push writing", func(w bool, q int) bool { return w && q == 0 })
			}
			payload := []byte("pooled request bytes")
			expected := bytes.Clone(payload[3:])
			var released atomic.Int32
			server := &TCPServer{config: DefaultTCPConfig(), dispatch: func(_ context.Context, _ Session, _ uint32, seq uint32, _ wire.PayloadKind, in []byte) (any, error) {
				return &TCPResponse{MessageID: 101, Sequence: seq, Payload: in[3:]}, nil
			}}
			done := make(chan bool, 1)
			go func() {
				done <- server.dispatchRequest(context.Background(), session, 7, frame{messageID: 100, sequence: 187, payload: payload}, func() {
					released.Add(1)
					for i := range payload {
						payload[i] = 0xee
					}
				})
			}()
			waitOutbound(t, session, "reply waiting for peer", func(w bool, q int) bool {
				if queued {
					return w && q == 1
				}
				return w
			})
			if got := released.Load(); got != 0 {
				t.Errorf("request payload released before pending reply: releases=%d", got)
			}
			if queued {
				got, err := wire.Read(peer, 0)
				if err != nil {
					t.Fatal(err)
				}
				if string(got.Payload) != "earlier push" {
					t.Fatalf("push order changed: %+v", got)
				}
			}
			got, err := wire.Read(peer, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got.MsgID != 101 || got.Seq != 187 || !bytes.Equal(got.Payload, expected) {
				t.Errorf("reply changed after input release: id=%d seq=%d payload=%x want=%x", got.MsgID, got.Seq, got.Payload, expected)
			}
			select {
			case success := <-done:
				if !success {
					t.Fatal("dispatch failed")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("dispatch did not finish")
			}
			if released.Load() != 1 || !bytes.Equal(payload, bytes.Repeat([]byte{0xee}, len(payload))) {
				t.Fatal("request buffer was not returned exactly once after writing")
			}
		})
	}
}

func TestTCPDispatchReleasesPayloadOnEveryExit(t *testing.T) {
	for _, name := range []string{"empty", "dispatch-error", "canceled-dispatch", "canceled-reply", "invalid-reply"} {
		t.Run(name, func(t *testing.T) {
			session, _ := pipeSession(t, time.Second)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var released atomic.Int32
			server := &TCPServer{config: DefaultTCPConfig(), dispatch: func(dispatchCtx context.Context, _ Session, _ uint32, seq uint32, _ wire.PayloadKind, in []byte) (any, error) {
				switch name {
				case "empty":
					return nil, nil
				case "dispatch-error":
					return nil, errors.New("handler failed")
				case "canceled-dispatch":
					cancel()
					return nil, dispatchCtx.Err()
				case "canceled-reply":
					cancel()
					return &TCPResponse{MessageID: 101, Sequence: seq, Payload: in}, nil
				default:
					return &TCPResponse{Sequence: seq, Payload: in}, nil
				}
			}}
			success := server.dispatchRequest(ctx, session, 7, frame{messageID: 100, sequence: 2, payload: []byte("borrowed")}, func() { released.Add(1) })
			if success != (name == "empty") || released.Load() != 1 {
				t.Fatalf("success=%v releases=%d", success, released.Load())
			}
		})
	}
}

func TestTCPDispatchReleasesPayloadWhenQueuedReplyIsCanceled(t *testing.T) {
	session, _ := pipeSession(t, 2*time.Second)
	if err := session.pushKind(context.Background(), 201, []byte("blocked push"), 0); err != nil {
		t.Fatal(err)
	}
	waitOutbound(t, session, "push stalled", func(w bool, q int) bool { return w && q == 0 })
	var released atomic.Int32
	payload := []byte("borrowed queued reply")
	server := &TCPServer{config: DefaultTCPConfig(), dispatch: func(_ context.Context, _ Session, _ uint32, seq uint32, _ wire.PayloadKind, in []byte) (any, error) {
		return &TCPResponse{MessageID: 101, Sequence: seq, Payload: in}, nil
	}}
	done := make(chan bool, 1)
	go func() {
		done <- server.dispatchRequest(context.Background(), session, 7, frame{messageID: 100, sequence: 2, payload: payload}, func() { released.Add(1); clear(payload) })
	}()
	waitOutbound(t, session, "reply queued", func(w bool, q int) bool { return w && q == 1 })
	if released.Load() != 0 {
		t.Error("request buffer released while dispatch still owns queued reply")
	}
	_ = session.Close(context.Canceled)
	select {
	case success := <-done:
		if success {
			t.Fatal("closed queued reply reported success")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not release dispatch")
	}
	if released.Load() != 1 {
		t.Fatalf("releases=%d want 1", released.Load())
	}
}
