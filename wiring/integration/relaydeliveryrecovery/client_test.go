//go:build integration

package relaydeliveryrecovery

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// The host is a wire-level oracle: an early Event really reaches relay B instead
// of being rejected by a client SDK's role check. The other seat uses the real Go SDK.
type hostConn struct {
	net.Conn
	generation uint64
	slot       uint32
	w          wire.RelayWelcome
}

func ticketCheck(t *testing.T, v sdk.Ticket, p relayProcess, key, account, room, incarnation string, generation uint64) {
	t.Helper()
	if v.RelayAddr != p.ad.TCPAddr || v.Delivery != sdk.DeliveryRecoverable || v.Incarnation == "" || v.Generation != strconv.FormatUint(generation, 10) || v.Room.ID == "" || (room != "" && v.Room.ID != room) || (incarnation != "" && v.Incarnation != incarnation) {
		t.Fatalf("wrong Lobby ticket: addr=%q mode=%q room=%q inc=%q gen=%q", v.RelayAddr, v.Delivery, v.Room.ID, v.Incarnation, v.Generation)
	}
	c, err := token.Verify([]byte(key), v.Token, p.ad.Instance, time.Now())
	if err != nil || c.Room != v.Room.ID || c.Account != account || c.Incarnation != v.Incarnation || c.Generation != generation || c.Policy != policy || c.Delivery != "recoverable" {
		t.Fatalf("ticket claims disagree for %q generation %d: %v", account, generation, err)
	}
}

func openHost(t *testing.T, v sdk.Ticket, gen uint64) *hostConn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", v.RelayAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	h := &hostConn{Conn: c, generation: gen}
	h.write(t, &wire.Packet{Payload: []byte("DL1\n" + v.Token)})
	p := h.frame(t)
	if p.MsgID != wire.RelayOpWelcome || p.Seq == 0 {
		t.Fatalf("relay gen=%d first packet id=%d slot=%d, want Welcome", gen, p.MsgID, p.Seq)
	}
	h.w, err = wire.DecodeRelayWelcome(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	h.slot = p.Seq
	return h
}
func (h *hostConn) write(t *testing.T, p *wire.Packet) {
	t.Helper()
	_ = h.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := wire.WriteRelay(h.Conn, []*wire.Packet{p}, 1<<20); err != nil {
		t.Fatal(err)
	}
}
func (h *hostConn) frame(t *testing.T) *wire.Packet {
	t.Helper()
	_ = h.SetReadDeadline(time.Now().Add(6 * time.Second))
	p, err := wire.ReadRelay(h.Conn, 1<<20)
	if err != nil {
		t.Fatalf("generation %d TCP read: %v", h.generation, err)
	}
	if p.RelayChannel() != wire.RelayControl {
		t.Fatalf("unexpected non-control frame id=%d", p.MsgID)
	}
	if p.MsgID == wire.RelayOpClosed {
		if len(p.Payload) == 1 {
			t.Fatalf("generation %d relay closed: %s", h.generation, wire.RelayReason(p.Payload[0]))
		}
		t.Fatal("malformed Closed")
	}
	return p
}
func (h *hostConn) send(t *testing.T, k uint8, m wire.DeliveryMeta, body []byte) {
	t.Helper()
	m.Generation = h.generation
	m.Epoch = h.w.Epoch
	p, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: k, Meta: m, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	h.write(t, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpDeliveryUp, Payload: p})
}
func (h *hostConn) down(t *testing.T, p *wire.Packet) wire.DeliveryMessage {
	t.Helper()
	if p.MsgID != wire.RelayOpDeliveryDown || p.Seq != 0 {
		t.Fatalf("unexpected frame id=%d seq=%d", p.MsgID, p.Seq)
	}
	m, err := wire.DecodeDelivery(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if m.Meta.Generation != h.generation || m.Meta.Epoch != h.w.Epoch {
		t.Fatalf("wrong down generation/epoch: %+v", m.Meta)
	}
	return m
}
func (h *hostConn) receipt(t *testing.T, id, code string) wire.DeliveryMeta {
	t.Helper()
	for i := 0; i < 32; i++ {
		p := h.frame(t)
		if p.MsgID == wire.RelayOpMemberJoined || p.MsgID == wire.RelayOpMemberLeft || p.MsgID == wire.RelayOpMemberPresence {
			continue
		}
		m := h.down(t, p)
		if m.Kind == wire.DeliveryReceipt && m.Meta.Request == id {
			if m.Meta.Code != code {
				t.Fatalf("receipt %s: got %s, want %s", id, m.Meta.Code, code)
			}
			return m.Meta
		}
		if m.Kind == wire.DeliveryReceipt && m.Meta.Request == "" {
			continue
		}
		t.Fatalf("unexpected DL1 while waiting for %s: kind=%d %+v", id, m.Kind, m.Meta)
	}
	t.Fatalf("no receipt for %s", id)
	return wire.DeliveryMeta{}
}

var points = []uint32{0, 11, 3, 8, 5}

func score(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
func eventID(i int) string  { return fmt.Sprintf("play-%d", i) }
func (h *hostConn) event(t *testing.T, i int) {
	t.Helper()
	h.send(t, wire.DeliveryEvent, wire.DeliveryMeta{Request: eventID(i), Stream: "score", Msg: msgID}, score(points[i]))
	r := h.receipt(t, eventID(i), "committed")
	// DL1 permits receipts without a cursor. A present position must agree; the
	// actual cursor is always proven on the replayed/live gameplay Event as well.
	if r.Cursor != 0 && r.Cursor != uint64(i) {
		t.Fatalf("committed %s cursor=%d want %d", eventID(i), r.Cursor, i)
	}
}

// The gameplay state is independent of SDK/Relay watermarks. The callback validates and
// applies before it returns true. A missing, duplicate or reordered gameplay effect fails.
type counter struct {
	last   int
	total  uint32
	stream string
}

func (c *counter) apply(m wire.DeliveryMessage) error {
	i := c.last + 1
	if i >= len(points) || m.Kind != wire.DeliveryEvent || m.Meta.Request != eventID(i) || m.Meta.Msg != msgID || m.Meta.Cursor != uint64(i) || !bytes.Equal(m.Body, score(points[i])) {
		return fmt.Errorf("after cursor %d got kind=%d meta=%+v body=%x", c.last, m.Kind, m.Meta, m.Body)
	}
	if c.last != 0 && c.stream != m.Meta.Stream {
		return fmt.Errorf("stream changed %q -> %q", c.stream, m.Meta.Stream)
	}
	c.last = i
	c.total += points[i]
	c.stream = m.Meta.Stream
	return nil
}

type seen struct {
	state counter
	err   error
}
type sdkSeat struct {
	c        *sdk.Client
	observed chan seen
}

func openSeat(t *testing.T, l *sdk.Lobby, ticket sdk.Ticket, state counter, progress *sdk.DeliveryProgress) sdkSeat {
	t.Helper()
	c := sdk.NewClient(l, sdk.Options{Game: game, Delivery: sdk.DeliveryRecoverable})
	ch := make(chan seen, 32)
	c.OnDelivery(func(_ *sdk.Delivery, m wire.DeliveryMessage) bool {
		if m.Kind != wire.DeliveryEvent {
			return false
		}
		err := state.apply(m)
		ch <- seen{state, err}
		return err == nil
	})
	if progress != nil {
		if err := c.RestoreDeliveryProgress(*progress); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	welcome, err := c.Connect(ctx, ticket)
	if err != nil {
		t.Fatalf("SDK member connect gen=%s: %v", ticket.Generation, err)
	}
	if welcome.Host || welcome.Slot == 0 {
		t.Fatalf("member unexpectedly host or unseated: %+v", welcome)
	}
	t.Cleanup(func() { _ = c.Close(); <-c.Done() })
	return sdkSeat{c, ch}
}
func (s sdkSeat) applied(t *testing.T, i int, total uint32) counter {
	t.Helper()
	select {
	case v := <-s.observed:
		if v.err != nil || v.state.last != i || v.state.total != total {
			t.Fatalf("SDK member expected applied %d/%d, got %+v err=%v", i, total, v.state, v.err)
		}
		return v.state
	case <-s.c.Done():
		t.Fatalf("member disconnected before applying %d", i)
	case <-time.After(6 * time.Second):
		t.Fatalf("missing SDK gameplay callback for %d; progress=%+v", i, s.c.DeliveryProgress())
	}
	return counter{}
}
