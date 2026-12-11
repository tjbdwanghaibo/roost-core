//go:build integration

package gate_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Observe the actual NATS delivery at the destination. Skip exactly one dispatch
// after the broker delivered it, analogous to a lost subscriber entry. This is
// controlled omission, not a claim that TCP reordered a frame or Core NATS lost it.
type omitDelivered struct {
	fnats.RawClient
	lost              chan gateway.OutboundPacket
	withReply, oneWay atomic.Int32
}

func (x *omitDelivered) SubscribeBounded(subject string, l fnats.PendingLimits, cb fnats.MsgHandler) (fnats.DrainSubscription, error) {
	return x.RawClient.SubscribeBounded(subject, l, func(m *fnats.Msg) {
		if strings.HasSuffix(m.Subject, ".outbound") {
			var v gateway.OutboundPacket
			if (bus.MessagePackCodec{}).Unmarshal(m.Data, &v) == nil && v.Push {
				if m.Reply == "" {
					x.oneWay.Add(1)
				} else {
					x.withReply.Add(1)
				}
				if string(v.Payload) == "omitted" && v.Binding.PlayerID == 123 {
					if l.OnError != nil {
						l.OnError(fnats.ErrSubscriptionDropped)
					}
					x.lost <- v
					return
				}
			}
		}
		cb(m)
	})
}
func TestRealOrderedGamePushLossRecovery(t *testing.T) {
	for _, tail := range []bool{false, true} {
		t.Run(map[bool]string{false: "middle", true: "tail"}[tail], func(t *testing.T) {
			var rev atomic.Int32
			rev.Store(1)
			var probe *omitDelivered
			h := realGateHarnessWith(t, func(_ context.Context, _ gateway.Session, id, seq uint32, _ wire.PayloadKind, _ []byte) (any, error) {
				return &gateway.TCPResponse{MessageID: id, Sequence: seq, Payload: []byte(fmt.Sprintf("authoritative:%d", rev.Load()))}, nil
			}, func(c *gateway.Config) {
				c.RenewInterval = 100 * time.Millisecond
				c.Lease = 2 * time.Second
				c.RequestTimeout = time.Second
			}, func(d *gateway.GateDependencies) {
				probe = &omitDelivered{RawClient: d.Client, lost: make(chan gateway.OutboundPacket, 1)}
				d.Client = probe
			})
			fetch := func(c net.Conn, seq uint32, want string) {
				t.Helper()
				c.SetDeadline(time.Now().Add(4 * time.Second))
				if err := wire.Write(c, []*wire.Packet{{MsgID: 101, Seq: seq, Payload: []byte("get latest")}}, h.config.MaxPayloadBytes); err != nil {
					t.Fatal(err)
				}
				p, e := wire.Read(c, h.config.MaxPayloadBytes)
				if e != nil || p.MsgID != 101 || p.Seq != seq || string(p.Payload) != want {
					t.Fatal("wrong latest", p, e)
				}
			}
			readPush := func(c net.Conn, want string) {
				t.Helper()
				c.SetReadDeadline(time.Now().Add(3 * time.Second))
				p, e := wire.Read(c, h.config.MaxPayloadBytes)
				if e != nil || p.MsgID != 102 || string(p.Payload) != want {
					t.Fatal("wrong ordered push", p, e)
				}
			}
			old := h.connect(t)
			other := h.connectTicket(t, "companion")
			fetch(old, 2, "authoritative:1")
			fetch(other, 2, "authoritative:1")
			oldBinding, _, ok := h.game.SessionReceiver("session")
			if !ok {
				t.Fatal("old binding")
			}
			for _, s := range []string{"first", "second"} {
				if err := h.game.PushSyncSession(t.Context(), "session", 102, []byte(s)); err != nil {
					t.Fatal(err)
				}
			}
			readPush(old, "first")
			readPush(old, "second")
			rev.Store(2)
			if err := h.game.PushSyncSession(t.Context(), "session", 102, []byte("omitted")); err != nil {
				t.Fatal(err)
			}
			select {
			case v := <-probe.lost:
				if v.Binding != oldBinding || v.OutSeq == 0 {
					t.Fatal("wrong omission")
				}
			case <-time.After(time.Second):
				t.Fatal("no real outbound omission")
			}
			if !tail {
				if err := h.game.PushSyncSession(t.Context(), "session", 102, []byte("later, must not apply")); err != nil {
					t.Fatal(err)
				}
			}
			old.SetReadDeadline(time.Now().Add(4 * time.Second))
			if p, e := wire.Read(old, h.config.MaxPayloadBytes); e == nil || errors.Is(e, os.ErrDeadlineExceeded) {
				t.Fatalf("expected actual disconnect, not later delta/timeout: packet=%v err=%v", p, e)
			}
			if err := h.game.PushSyncSession(t.Context(), "companion", 102, []byte("unaffected")); err != nil {
				t.Fatal(err)
			}
			readPush(other, "unaffected")
			fresh := h.connect(t)
			fetch(fresh, 2, "authoritative:2")
			next, _, ok := h.game.SessionReceiver("session")
			if !ok || next == oldBinding || next.BindID == oldBinding.BindID || next.ConnectionNonce == oldBinding.ConnectionNonce {
				t.Fatal("not a new lifetime")
			}
			if err := h.game.PushBound(t.Context(), oldBinding, 102, wire.PayloadSync, []byte("stale")); !errors.Is(err, gateway.ErrBindingStale) {
				t.Fatal("old binding reused", err)
			}
			for _, s := range []string{"new-1", "new-2"} {
				if err := h.game.PushSyncSession(t.Context(), "session", 102, []byte(s)); err != nil {
					t.Fatal(err)
				}
				readPush(fresh, s)
			}
			if probe.withReply.Load() != 0 || probe.oneWay.Load() < 6 {
				t.Fatal("not one-way", probe.withReply.Load(), probe.oneWay.Load())
			}
			t.Logf("observed one-way pushes on real NATS: %d; missing frame discarded, old TCP closed, companion remained usable, replacement pulled latest revision 2 and read new ordered deltas", probe.oneWay.Load())
		})
	}
}
