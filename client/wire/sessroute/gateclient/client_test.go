package gateclient

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"google.golang.org/protobuf/encoding/protowire"
)

type stalled struct {
	net.Conn
	mu             sync.Mutex
	enter, release chan struct{}
}

func (c *stalled) Write(p []byte) (int, error) {
	c.mu.Lock()
	enter, release := c.enter, c.release
	c.enter = nil
	c.mu.Unlock()
	if enter != nil {
		close(enter)
		<-release
	}
	return c.Conn.Write(p)
}
func (c *stalled) hold() (<-chan struct{}, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	started := make(chan struct{})
	release := make(chan struct{})
	c.enter, c.release = started, release
	return started, func() { close(release) }
}

type counted struct {
	net.Conn
	read int
}

func (c *counted) Read(p []byte) (int, error) { n, e := c.Conn.Read(p); c.read += n; return n, e }

type pair struct {
	t    *testing.T
	c    *Client
	peer *counted
	link *stalled
	cat  *sessroute.Catalog
	last uint32
}

func openPair(t *testing.T) *pair {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	ch := make(chan net.Conn, 1)
	go func() {
		c, e := ln.Accept()
		if e == nil {
			ch <- c
		} else {
			close(ch)
		}
	}()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server := <-ch
	t.Cleanup(func() { server.Close() })
	_ = server.SetDeadline(time.Now().Add(10 * time.Second))
	link := &stalled{Conn: raw}
	peer := &counted{Conn: server}
	handshake := make(chan error, 1)
	go func() {
		p, e := wire.Read(peer, 65536)
		if e == nil && (p.Seq != 1 || p.MsgID != 0) {
			e = sessroute.ErrWire
		}
		if e == nil {
			ticket, g, err := wire.DecodeAuth(p.Payload)
			if err != nil || string(ticket) != "ticket" || g != 42 {
				e = sessroute.ErrWire
			}
		}
		if e == nil {
			e = wire.Write(peer, []*wire.Packet{{Seq: 1}}, 65536)
		}
		handshake <- e
	}()
	ids := sessroute.DefaultIDs()
	ids.FPSInput = 12097
	c, err := sessroute.Freeze(ids, 16384, 800, 801)
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := Open(ctx, link, "ticket", 42, Config{Catalog: c, MaxPayload: 65536, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err = <-handshake; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdk.Close() })
	return &pair{t, sdk, peer, link, c, 1}
}
func (p *pair) got(id uint32) (*wire.Packet, int) {
	p.t.Helper()
	n := p.peer.read
	v, e := wire.Read(p.peer, 65536)
	if e != nil || v.Flags != 0 || v.MsgID != id || v.Seq != p.last+1 {
		p.t.Fatalf("expected uplink id=%d seq=%d, got %+v err=%v", id, p.last+1, v, e)
	}
	p.last = v.Seq
	return v, p.peer.read - n
}
func (p *pair) down(v *wire.Packet) {
	p.t.Helper()
	if err := wire.Write(p.peer, []*wire.Packet{v}, 65536); err != nil {
		p.t.Fatal(err)
	}
}
func (p *pair) read(kind string) Event {
	p.t.Helper()
	e, err := p.c.Read()
	if err != nil || e.Kind != kind {
		p.t.Fatalf("want %s, got %+v err=%v", kind, e, err)
	}
	return e
}
func (p *pair) access(round uint64, mode string) uint32 {
	p.t.Helper()
	q := AccessRequest{RequestID: 800, ResponseID: 801, RoomID: 81, Epoch: 41, Round: round, FrameMode: mode}
	s, e := p.c.Access(q)
	if e != nil {
		p.t.Fatal(e)
	}
	v, _ := p.got(800)
	if v.Seq != s || !bytes.Contains(v.Payload, []byte(p.cat.Profile())) {
		p.t.Fatal(v)
	}
	return s
}
func (p *pair) response(seq uint32, a sessroute.Admission) {
	p.t.Helper()
	raw, e := json.Marshal(a)
	if e != nil {
		p.t.Fatal(e)
	}
	p.down(&wire.Packet{MsgID: 801, Seq: seq, Payload: protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), raw)})
}
func (p *pair) ad(id string, tag uint16, round uint64) sessroute.Admission {
	return sessroute.Admission{Group: sessroute.Group, Profile: p.cat.Profile(), RouteTag: tag, AdmissionID: id, Round: round, Seat: 1, WorldEpoch: 91 + round, LastAcceptedSeq: 8, FrameMode: sessroute.FrameNormal}
}
func (p *pair) install(a sessroute.Admission) *Handle {
	p.t.Helper()
	p.response(p.access(a.Round, a.FrameMode), a)
	e := p.read(Installed)
	v, _ := p.got(p.cat.IDs().FPSStreamReady)
	t, b, err := sessroute.Decode(v.Payload)
	if err != nil || t != a.RouteTag || len(b) != 0 {
		p.t.Fatal(v, err)
	}
	return e.Handle
}
func update(t *testing.T, enc *fpsrep.Encoder, a sessroute.Admission, tick uint64) []byte {
	t.Helper()
	idx, e := fpsrep.Build(fpsarena.Snapshot{Epoch: a.WorldEpoch, Tick: tick, Entities: []fpsarena.Entity{{ID: a.Seat, Kind: fpsarena.Player, HP: 100}}})
	if e != nil {
		t.Fatal(e)
	}
	r, e := enc.Encode(idx, a.Seat, fpsrep.TieredDelta)
	if e != nil {
		t.Fatal(e)
	}
	p := make([]byte, 14)
	be.PutUint64(p, 12345)
	be.PutUint32(p[8:], uint32(len(r)))
	p = append(p, r...)
	if a.FrameMode == sessroute.FrameShots {
		p = append([]byte{0, 0}, p...)
	}
	return p
}
func (p *pair) pushFrame(a sessroute.Admission, body []byte) {
	p.t.Helper()
	v, e := sessroute.Encode(a.RouteTag, body)
	if e != nil {
		p.t.Fatal(e)
	}
	id := p.cat.IDs().FPSFrame
	if a.FrameMode == sessroute.FrameShots {
		id = p.cat.IDs().FPSFrameShots
	}
	p.down(&wire.Packet{Flags: wire.FlagPush, MsgID: id, Seq: 41, Payload: v})
}
func (p *pair) close(a sessroute.Admission) {
	p.t.Helper()
	b, _ := sessroute.EncodeClosed(sessroute.Group, a.RouteTag, a.AdmissionID, "end")
	p.down(&wire.Packet{Flags: wire.FlagPush, MsgID: p.cat.IDs().RouteClosed, Payload: b})
}
func TestRoundFenceAndWriter(t *testing.T) {
	p := openPair(t)
	ids := p.cat.IDs()
	a := p.ad("first", 1, 1)
	h := p.install(a)
	if _, e := h.Submit(fpsarena.Input{}); !errors.Is(e, ErrNotActive) {
		t.Fatal(e)
	}
	enc := new(fpsrep.Encoder)
	p.pushFrame(a, update(t, enc, a, 12))
	oldEvent := p.read(FrameReceived)
	if oldEvent.Frame.Tick != 12 || oldEvent.Frame.Objects[1].HP != 100 || oldEvent.Handle != h {
		t.Fatal(oldEvent)
	}
	seq, e := h.Submit(fpsarena.Input{Action: "fire", SeenTick: 12})
	if e != nil || seq != 9 {
		t.Fatal(seq, e)
	}
	v, n := p.got(ids.FPSInput)
	tag, b, err := sessroute.Decode(v.Payload)
	if tag != 1 || be.Uint32(b) != 9 || b[4] != 1 || len(b) != 53 || n != 73 || err != nil {
		t.Fatal(tag, b, n, err)
	}
	p.response(p.access(a.Round, a.FrameMode), a)
	if again := p.read(Installed); again.Handle != h {
		t.Fatal("duplicate Access recreated encoder")
	}
	p.pushFrame(a, update(t, enc, a, 14))
	p.read(FrameReceived)
	p.close(a)
	p.read(Closed)
	// Two normal switches have no Fence or Ack on the actual TCP stream.
	for i := uint16(2); i <= 3; i++ {
		b := p.ad("middle", i, uint64(i))
		p.install(b)
		p.close(b)
		p.read(Closed)
	}
	oldRender := false
	if p.c.Dispatch(oldEvent, func(*Frame) { oldRender = true }) || oldRender {
		t.Fatal("old render applied")
	}
	// Before the fence even an otherwise valid new Game reply cannot reuse 1.
	next := p.ad("fourth", 1, 4)
	p.response(p.access(4, next.FrameMode), next)
	p.read(Rejected)
	fence, _ := sessroute.EncodeFence(1, "nonce-for-1")
	p.down(&wire.Packet{Flags: wire.FlagPush, MsgID: ids.RouteReuseFence, Payload: fence})
	p.read(Fenced)
	v, _ = p.got(ids.RouteReuseFenceAck)
	if !bytes.Equal(v.Payload, fence) {
		t.Fatal(v)
	}
	newHandle := p.install(next)
	p.pushFrame(next, update(t, new(fpsrep.Encoder), next, 40))
	p.read(FrameReceived)
	if _, e = h.Submit(fpsarena.Input{Action: "fire"}); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
	p.close(a)
	p.read(Ignored)
	p.down(&wire.Packet{Flags: wire.FlagPush, MsgID: ids.RouteReuseFence, Payload: fence})
	p.read(Fenced)
	v, _ = p.got(ids.RouteReuseFenceAck)
	if !bytes.Equal(v.Payload, fence) {
		t.Fatal("bad duplicate ack")
	}
	if ok, _ := newHandle.Status(); !ok {
		t.Fatal("old close retired new handle")
	}
	// Old action already *inside* socket write: withhold that write while the
	// ordered reader receives Fence. Byte counts and nonce are checked at peer.
	started, release := p.link.hold()
	writes := make(chan error, 1)
	go func() { _, err := newHandle.Submit(fpsarena.Input{Action: "use"}); writes <- err }()
	<-started
	fence, _ = sessroute.EncodeFence(1, "second-nonce")
	p.down(&wire.Packet{Flags: wire.FlagPush, MsgID: ids.RouteReuseFence, Payload: fence})
	events := make(chan Event, 1)
	go func() { e, _ := p.c.Read(); events <- e }()
	release()
	v, _ = p.got(ids.FPSInput)
	if err := <-writes; err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.Kind != Fenced {
		t.Fatal(ev)
	}
	v, _ = p.got(ids.RouteReuseFenceAck)
	if !bytes.Equal(v.Payload, fence) {
		t.Fatal("bad fence ack")
	}
	if _, err := newHandle.Submit(fpsarena.Input{Action: "use"}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	fixed := []byte{8, 97}
	s, e := p.c.Game(91, fixed)
	if e != nil {
		t.Fatal(e)
	}
	v, n = p.got(91)
	if !bytes.Equal(v.Payload, fixed) || s != v.Seq || n != len(fixed)+16 {
		t.Fatal(v, n)
	}
	p.down(&wire.Packet{MsgID: 91, Seq: s, Payload: fixed})
	if got := p.read(GamePacket); !bytes.Equal(got.Game.Payload, fixed) {
		t.Fatal(got)
	}
}
func TestAdmissionChecksAndFrameRecovery(t *testing.T) {
	p := openPair(t)
	a := p.ad("old", 128, 3)
	s1 := p.access(3, a.FrameMode)
	s2 := p.access(3, a.FrameMode)
	p.response(s1, a)
	p.read(Ignored)
	bad := a
	bad.Profile = "wrong"
	p.response(s2, bad)
	p.read(Rejected)
	bad = a
	bad.Round = 4
	p.response(p.access(3, a.FrameMode), bad)
	p.read(Rejected)
	bad = a
	bad.FrameMode = sessroute.FrameShots
	p.response(p.access(3, a.FrameMode), bad)
	p.read(Rejected)
	s1 = p.access(3, a.FrameMode)
	p.c.CancelAccess(s1)
	p.response(s1, a)
	p.read(Ignored)
	h := p.install(a)
	enc := new(fpsrep.Encoder)
	_ = update(t, enc, a, 2)
	p.pushFrame(a, update(t, enc, a, 4))
	p.read(Rejected)
	select {
	case <-h.Done():
	default:
		t.Fatal("missing baseline accepted")
	}
	p.response(p.access(3, a.FrameMode), a)
	p.read(Rejected)
	next := p.ad("new", 16383, 3)
	next.FrameMode = sessroute.FrameShots
	next.LastAcceptedSeq = math.MaxUint32 - 1
	h = p.install(next)
	enc = new(fpsrep.Encoder)
	p.pushFrame(next, update(t, enc, next, 8))
	ev := p.read(FrameReceived)
	if ev.Frame.BodyBytes <= 0 || !p.c.Dispatch(ev, func(*Frame) {}) {
		t.Fatal(ev)
	}
	seq, e := h.Submit(fpsarena.Input{})
	if e != nil || seq != math.MaxUint32 {
		t.Fatal(seq, e)
	}
	v, n := p.got(p.cat.IDs().FPSInput)
	tag, b, _ := sessroute.Decode(v.Payload)
	if tag != 16383 || binary.BigEndian.Uint32(b) != seq || n != 74 {
		t.Fatal(tag, n)
	}
	if _, e := h.Submit(fpsarena.Input{}); !errors.Is(e, ErrSequence) {
		t.Fatal(e)
	}
	p.pushFrame(next, update(t, enc, next, 12))
	p.read(Rejected)
	if ok, _ := h.Status(); ok {
		t.Fatal("continued across gap")
	}
}
