package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// net.Pipe gives the peer explicit control of the Accept boundary (including never replying).
// Read the actual stream; no assertion depends on inspecting session flags or on a sleep.
func sh1Pair(t *testing.T, optIn, advertised bool, profile DeliveryPolicy, dataLimit int) (*Client, *dlPeer) {
	t.Helper()
	local, remote := net.Pipe()
	_ = remote.SetDeadline(time.Now().Add(5 * time.Second))
	ticket := Ticket{Token: "rt1.test", Room: Room{ID: "room"}, RelayAddr: "loop:1"}
	if profile != DeliveryLegacy {
		ticket = dlTicket(profile, "1")
	}
	ticket.ShortHeader = advertised
	c := NewClient(nil, Options{ShortHeader: optIn, Delivery: profile, MaxPayloadBytes: dataLimit, SnapshotMaxBytes: 90 << 10,
		HostPingInterval: time.Hour, PingInterval: time.Hour, Dial: func(context.Context, string, string) (net.Conn, error) { return local, nil }})
	p := &dlPeer{t: t, sock: remote, c: c}
	t.Cleanup(func() { _ = remote.Close(); _ = local.Close(); _ = c.Close(); dlTake(t, c.Done()) })
	ready := make(chan error, 1)
	go func() { _, e := c.Connect(context.Background(), ticket); ready <- e }()
	token := "rt1.test"
	if profile != DeliveryLegacy {
		token = "DL1\nrt2.test"
	}
	hello, err := wire.ReadRelay(remote, wire.DefaultMaxPayload)
	if err != nil || hello.Flags != 0 || hello.MsgID != 0 || hello.Seq != 0 || string(hello.Payload) != token {
		t.Fatalf("wrong token frame: %+v, %v", hello, err)
	}
	p.control(wire.RelayOpWelcome, 1, wire.EncodeRelayWelcome(wire.RelayWelcome{Host: true, HostSlot: 1}))
	if optIn && advertised && profile == DeliveryLegacy {
		f, e := wire.ReadRelay(remote, 1024)
		if e != nil || f.Flags != wire.FlagRelayControl || f.MsgID != 88 || f.Seq != 0 || !bytes.Equal(f.Payload, []byte{1}) {
			t.Fatalf("not one RS Offer after Welcome: %+v, %v", f, e)
		}
	}
	if e := dlTake(t, ready); e != nil {
		t.Fatal(e)
	}
	if profile != DeliveryLegacy {
		f, e := wire.ReadRelay(remote, wire.DefaultMaxPayload)
		if e != nil || f.MsgID != wire.RelayOpDeliveryUp {
			t.Fatalf("expected RS DL1 discovery, not an Offer: %+v %v", f, e)
		}
	}
	return c, p
}

// A control marker proves the reader processed all preceding RS frames before the next Send.
func sh1Barrier(t *testing.T, p *dlPeer) {
	t.Helper()
	ch := make(chan struct{}, 1)
	p.c.OnControl(507, func(Frame) { ch <- struct{}{} })
	p.control(507, 0, nil)
	dlTake(t, ch)
}

func sh1SendBytes(t *testing.T, c *Client, p *dlPeer, f Frame, want []byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- c.Send(f) }()
	got := make([]byte, len(want))
	if _, e := io.ReadFull(p.sock, got); e != nil || !bytes.Equal(got, want) {
		t.Fatalf("frame id=%d: got %d bytes (prefix %x), want %d (prefix %x), err=%v", f.MsgID, len(got), got[:min(16, len(got))], len(want), want[:min(16, len(want))], e)
	}
	if err := dlTake(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestSH1OptInAndDL1Exclusion(t *testing.T) {
	b, e := json.Marshal(Ticket{})
	if e != nil || bytes.Contains(b, []byte("short_header")) {
		t.Fatalf("legacy ticket should omit short_header: %s %v", b, e)
	}
	for _, tc := range []struct {
		name           string
		option, advert bool
		policy         DeliveryPolicy
	}{
		{"default_ignores_advert", false, true, DeliveryLegacy},
		{"missing_advert", true, false, DeliveryLegacy},
		{"session", true, true, DeliverySession},
		{"recoverable", true, true, DeliveryRecoverable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := sh1Pair(t, tc.option, tc.advert, tc.policy, 1024)
			f := Frame{Channel: wire.RelayRoom, MsgID: 5, Slot: 7, Payload: []byte("ok")}
			want, _ := encodeFrame(f, c.frameLimit)
			sh1SendBytes(t, c, p, f, want)
			sh1Refused(t, c, wire.ErrInvalidPacket, func() { p.control(73, 0, []byte{1}) })
		})
	}
}

// The peer leaves the transport open. A single forbidden prefix or an oversized length with
// no body must fail *now*, not as an idle timeout, and no internal op may reach OnControl.
func sh1Refused(t *testing.T, c *Client, want error, send func()) {
	t.Helper()
	disconnected := make(chan Disconnect, 1)
	c.OnDisconnected(func(d Disconnect) { disconnected <- d })
	for _, op := range []uint32{73, 88} {
		c.OnControl(op, func(Frame) { t.Error("internal negotiation reached app") })
	}
	send()
	d := dlTake(t, disconnected)
	if d.Reason != wire.RelayReasonProtocol || !errors.Is(d.Err, want) || d.Reconnecting {
		t.Fatalf("wrong disconnect %+v, want protocol/%v", d, want)
	}
}

func TestSH1RejectBadNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		op, slot uint32
		body     []byte
		active   bool
	}{
		{"wrong_direction", 88, 0, []byte{1}, false}, {"nonzero_slot", 73, 2, []byte{1}, false},
		{"empty", 73, 0, nil, false}, {"other_version", 73, 0, []byte{2}, false},
		{"trailing_byte", 73, 0, []byte{1, 0}, false}, {"duplicate", 73, 0, []byte{1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := sh1Pair(t, true, true, DeliveryLegacy, 8)
			sh1Refused(t, c, wire.ErrInvalidPacket, func() {
				if tc.active {
					p.control(73, 0, []byte{1})
				}
				p.control(tc.op, tc.slot, tc.body)
			})
		})
	}
}

func TestSH1RejectPrefixAndDeclaredSizeWithoutBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		header []byte
		want   error
	}{
		{"short_before_accept", false, []byte{8}, wire.ErrInvalidPacket},
		{"invalid_flags", true, []byte{0xff}, wire.ErrInvalidPacket},
		{"short_past_normal_limit", true, []byte{8, 37, 1, 9}, wire.ErrPacketTooBig},
		{"rs_past_normal_limit", true, []byte{'R', 'S', 2, 8, 0, 0, 0, 37, 0, 0, 0, 1, 0, 0, 0, 9}, wire.ErrPacketTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := sh1Pair(t, true, true, DeliveryLegacy, 8)
			if tc.active {
				p.control(73, 0, []byte{1})
				sh1Barrier(t, p)
			}
			if e := c.SendGame(1, 37, make([]byte, 9)); !errors.Is(e, wire.ErrPacketTooBig) {
				t.Fatalf("oversized Send: %v", e)
			}
			sh1Refused(t, c, tc.want, func() {
				if _, e := p.sock.Write(tc.header); e != nil {
					t.Fatal(e)
				}
			})
		})
	}
}

func TestSH1AcceptBoundaryAndRSFallback(t *testing.T) {
	c, p := sh1Pair(t, true, true, DeliveryLegacy, 70<<10)
	c.OnControl(73, func(Frame) { t.Error("internal Accept reached the application") })
	for _, op := range []uint32{88, 73} {
		if err := c.SendControl(op, 0, []byte{1}); err == nil {
			t.Fatal("raw control forged internal negotiation")
		}
		if err := c.Send(Frame{Channel: wire.RelayControl, MsgID: op, Payload: []byte{1}}); err == nil {
			t.Fatal("raw Send forged internal negotiation")
		}
	}
	f := Frame{Channel: wire.RelayRoom, MsgID: 5, Slot: 7}
	rs, _ := encodeFrame(f, c.frameLimit)
	sh1SendBytes(t, c, p, f, rs)                                                                           // no reply needed to keep working
	p.control(wire.RelayOpWelcome, 1, wire.EncodeRelayWelcome(wire.RelayWelcome{Host: true, HostSlot: 1})) // not another socket, no second Offer
	sh1Barrier(t, p)
	sh1SendBytes(t, c, p, f, rs)
	got := make(chan Frame, 1)
	c.OnRoom(func(f Frame) { got <- f })
	// Coalesced Accept and a complete, empty short frame. With nothing else written, Peek(16) hangs.
	accept, _ := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: 73, Payload: []byte{1}}}, 1024)
	if _, err := p.sock.Write(append(accept, 0x10, 5, 7, 0)); err != nil {
		t.Fatal(err)
	}
	if v := dlTake(t, got); v.Channel != f.Channel || v.MsgID != f.MsgID || v.Slot != f.Slot || len(v.Payload) != 0 {
		t.Fatal(v)
	}
	sh1SendBytes(t, c, p, f, []byte{0x10, 5, 7, 0})
	large := bytes.Repeat([]byte{0x52}, (64<<10)+1)
	for _, legacy := range []Frame{
		{Channel: wire.RelayGame, MsgID: 5, Slot: All},
		{Channel: wire.RelayRoom, MsgID: 5, Slot: 7, Payload: large},
		{Channel: wire.RelayControl, MsgID: 509, Payload: large},
	} {
		want, _ := encodeFrame(legacy, c.frameLimit)
		sh1SendBytes(t, c, p, legacy, want)
	}
	c.OnControl(509, func(f Frame) { got <- f })
	controlBody := make([]byte, c.opts.MaxPayloadBytes+1)
	controlFrame := Frame{Channel: wire.RelayControl, MsgID: 509, Payload: controlBody}
	controlRS, _ := encodeFrame(controlFrame, c.frameLimit)
	sh1SendBytes(t, c, p, controlFrame, controlRS)
	p.control(509, 0, controlBody)
	if v := dlTake(t, got); !bytes.Equal(v.Payload, controlBody) {
		t.Fatal("lost RS control beyond 64 KiB")
	}
	if err := c.SendRoom(7, 5, controlBody); !errors.Is(err, wire.ErrPacketTooBig) {
		t.Fatalf("RS fallback bypassed normal data limit: %v", err)
	}
	for _, channel := range []wire.RelayChannel{wire.RelayGame, wire.RelayControl} {
		if err := c.Send(Frame{Channel: channel, MsgID: 5, Slot: 7, Payload: make([]byte, c.frameLimit+1)}); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Fatalf("lost RS limit: %v", err)
		}
	}
}
