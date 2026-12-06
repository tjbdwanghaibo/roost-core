package dualconn

import (
	"bytes"
	"context"
	"errors"
	"io"

	"slices"
	"testing"
	"time"
)

func TestQUICFrameAndCumulativeACK(t *testing.T) {
	m := message{kind: msgData, epoch: 1, seq: 127, ack: 51, held: 1, payload: []byte("a")}
	small := appendQUICFrame(m)
	if got := len(small) - len(m.payload); got != 6 {
		t.Fatalf("small header %d", got)
	}
	big := message{kind: msgData, epoch: 2, lane: laneBulk, seq: 1 << 57, ack: 1 << 35, held: 31, more: true, payload: bytes.Repeat([]byte{30}, chunkSize)}
	wire := bytes.NewReader(append(small, appendQUICFrame(big)...))
	for _, want := range []message{m, big} {
		got, err := readQUICFrame(wire)
		if err != nil || got.kind != want.kind || got.epoch != want.epoch || got.lane != want.lane || got.seq != want.seq || got.ack != want.ack || got.held != want.held || got.more != want.more || !bytes.Equal(got.payload, want.payload) {
			t.Fatalf("decode seq %d: %v", want.seq, err)
		}
	}
	if wire.Len() != 0 {
		t.Fatal("extra bytes after decoding")
	}
	for _, invalid := range [][]byte{{0, 2, 1, 1}, {0, 3, 0xff, 0, 0}, {0, 3, msgAck, 10, 11}, {0, 3, msgAck | 32, 0, 0}, {0, 4, msgData, 0, 0, 0}, {0xff, 0xff}, {0, 3, msgAck, 0xff, 0xff}} {
		if _, err := readQUICFrame(bytes.NewReader(invalid)); !errors.Is(err, ErrProtocol) {
			t.Fatalf("accepted %x: %v", invalid, err)
		}
	}
}

func TestQUICMigrationMovesPeerWithoutLeavingUDP(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode Mode
	}{
		{"udp", UDP}, {"hybrid", Hybrid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, trust := quicHandshakeFixture(t)
			c, s := dialQUICPair(t, l, trust, DialOptions{Address: l.Addr().String(), Mode: tc.mode})
			for step := range 12 {
				before := s.quicLink.conn.RemoteAddr().String()
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				err := c.MigrateQUIC(ctx, nil)
				cancel()
				if err != nil {
					t.Fatalf("migration %d: %v", step, err)
				}
				sendQUICPayload(t, c, s, "changed-source")
				sendQUICPayload(t, s, c, "downlink")
				// 服务端观察到的地址以及双向回显一并验证，避免把 TCP 接管算成切网通过。
				if got := s.quicLink.conn.RemoteAddr().String(); got == before || c.Stats().Active != UDP || s.Stats().Active != UDP {
					t.Fatalf("migration %d: %s -> %s, links %d/%d", step, before, got, c.Stats().Active, s.Stats().Active)
				}
			}
			c.quicLink.paths.mu.Lock()
			sockets := len(c.quicLink.paths.sockets)
			c.quicLink.paths.mu.Unlock()
			if sockets != 2 {
				t.Fatalf("default-route migrations retained %d sockets", sockets)
			}
		})
	}
}

func TestQUICBothOldLinksLostPreservesPendingData(t *testing.T) {
	l, trust := quicHandshakeFixture(t)
	proxy := newBlackholeProxy(t, l.Addr().String())
	c, s := dialQUICPair(t, l, trust, DialOptions{Address: proxy.tcp.Addr().String(), Mode: Hybrid})
	sendQUICPayload(t, c, s, "before-loss")
	proxy.drop.Store(true)
	proxy.mu.Lock()
	old := slices.Clone(proxy.connections)
	proxy.mu.Unlock()
	for _, tcp := range old {
		_ = tcp.Close()
	}
	// 旧 socket 已断，仍用原 Conn 写入两条 lane，包括未确认的多块消息。
	bulk := bytes.Repeat([]byte{0x40}, chunkSize*3+1)
	if _, err := c.WriteBulkMessage(bulk); err != nil {
		t.Fatal(err)
	}
	if _, err := c.WriteMessage([]byte("!")); err != nil {
		t.Fatal(err)
	}
	_ = s.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(bulk)+1)
	if _, err := io.ReadFull(s, got); err != nil {
		t.Fatal(err)
	}
	if got[0] == '!' {
		got = got[1:]
	} else if got[len(got)-1] == '!' {
		got = got[:len(bulk)]
	} else {
		t.Fatal("interleaved lanes")
	}
	if !bytes.Equal(got, bulk) {
		t.Fatal("replayed payload changed")
	}
	sendQUICPayload(t, s, c, "on-new-TLS")
	if c.Stats().Active != TCP || s.Stats().Active != TCP || len(l.accepts) != 0 {
		t.Fatalf("unexpected recovery %v %v", c.Stats(), s.Stats())
	}
	sendQUICPayload(t, c, s, "next")
	// 网络变化通知在 TCP 已接管后也可以迁移；同一 Conn 的两侧继续服务。
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.MigrateQUIC(ctx, nil); err != nil {
		t.Fatal(err)
	}
	sendQUICPayload(t, c, s, "second-address")
}
