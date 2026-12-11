// Package gateclient is an ordered TCP Gate SDK for the fps.play/v1 profile.
// One Client is one login. A replacement connection never inherits its handles.
package gateclient

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

var (
	ErrStale     = errors.New("gateclient: stale stream handle")
	ErrNotActive = errors.New("gateclient: awaiting full baseline")
	ErrSequence  = errors.New("gateclient: input sequence invalid or exhausted")
)

type Config struct {
	Catalog    *sessroute.Catalog
	MaxPayload int
	Timeout    time.Duration
}
type Client struct {
	conn           net.Conn
	cfg            Config
	readMu, mu     sync.Mutex
	stop           func() bool
	seq            uint32
	dead           bool
	access         *pending
	accessResponse uint32
	current        *Handle
	slots          map[uint16]slot
}
type slot struct {
	last, blocked, fenceNonce string
	fenced                    bool
}
type pending struct {
	seq     uint32
	request AccessRequest
	until   time.Time
}

// Handle is an admission identity, not just a reusable tag. Keep this pointer
// with every asynchronous action, animation or UI completion.
type Handle struct {
	client  *Client
	a       sessroute.Admission
	done    chan struct{}
	reason  string
	active  bool
	lastSeq uint32
	decoder fpsrep.Decoder
	timer   *time.Timer
}

func (h *Handle) Admission() sessroute.Admission { return h.a }
func (h *Handle) Done() <-chan struct{}          { return h.done }
func (h *Handle) Status() (active bool, reason string) {
	h.client.mu.Lock()
	defer h.client.mu.Unlock()
	return h.active, h.reason
}

// Retire faults only this exact stream. A late timeout cannot kill its successor.
func (h *Handle) Retire(reason string) {
	c := h.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == h {
		c.retire(reason)
	}
}

// Dial authenticates and checks the empty RS ack. ctx owns the connection's
// lifetime including the handshake, not only DNS/dial.
func Dial(ctx context.Context, address, ticket string, generation uint64, cfg Config) (*Client, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return Open(ctx, conn, ticket, generation, cfg)
}

// Open takes ownership of a dedicated bidirectionally ordered byte stream. Do
// not wrap a multi-lane transport or reuse the underlying connection elsewhere.
func Open(ctx context.Context, conn net.Conn, ticket string, generation uint64, cfg Config) (*Client, error) {
	if conn == nil {
		return nil, errors.New("gateclient: nil connection")
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	if cfg.Catalog == nil || cfg.Catalog.Directory() == nil {
		return nil, errors.New("gateclient: missing catalog")
	}
	if cfg.MaxPayload <= 0 {
		cfg.MaxPayload = 512 << 10
	}
	if err := cfg.Catalog.CheckPayloadBudget(cfg.MaxPayload); err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	payload, err := wire.EncodeAuth(ticket, generation)
	if err != nil {
		return nil, err
	}
	if len(payload) > cfg.MaxPayload {
		return nil, wire.ErrPacketTooBig
	}
	c := &Client{conn: conn, cfg: cfg, slots: make(map[uint16]slot), seq: 1}
	c.mu.Lock()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	c.stop = stop
	c.mu.Unlock()
	if err = conn.SetDeadline(time.Now().Add(cfg.Timeout)); err != nil {
		stop()
		return nil, err
	}
	err = wire.Write(conn, []*wire.Packet{{Seq: 1, Payload: payload}}, cfg.MaxPayload)
	if err == nil {
		var p *wire.Packet
		p, err = wire.Read(conn, cfg.MaxPayload)
		if err == nil && (p.MsgID != 0 || p.Flags != 0 || p.Seq != 1 || len(p.Payload) != 0) {
			err = fmt.Errorf("gateclient: invalid authentication ack")
		}
	}
	if err != nil {
		stop()
		return nil, err
	}
	if err = conn.SetDeadline(time.Time{}); err != nil {
		stop()
		return nil, err
	}
	ok = true
	return c, nil
}

// retire, fail and write run under mu. Deliberately no SDK queue: an action
// waiting on mu is revalidated by pointer, never re-tagged at socket write.
func (c *Client) retire(reason string) {
	h := c.current
	if h == nil {
		return
	}
	if h.timer != nil {
		h.timer.Stop()
	}
	h.decoder = fpsrep.Decoder{}
	h.active = false
	h.reason = reason
	c.current = nil
	close(h.done)
}
func (c *Client) fail() {
	if c.dead {
		return
	}
	c.dead = true
	c.retire("connection closed")
	c.access = nil
	if c.stop != nil {
		c.stop()
	}
	_ = c.conn.Close()
}

// Close interrupts a concurrent blocked write or read without waiting on mu.
func (c *Client) Close() error {
	err := c.conn.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail()
	return err
}
func (c *Client) write(id uint32, p []byte) (uint32, error) {
	if c.dead {
		return 0, net.ErrClosed
	}
	if len(p) > c.cfg.MaxPayload {
		return 0, wire.ErrPacketTooBig
	}
	if c.seq == math.MaxUint32 {
		c.fail()
		return 0, errors.New("gateclient: wire sequence exhausted")
	}
	seq := c.seq + 1
	if err := c.conn.SetWriteDeadline(time.Now().Add(c.cfg.Timeout)); err != nil {
		c.fail()
		return 0, err
	}
	if err := wire.Write(c.conn, []*wire.Packet{{MsgID: id, Seq: seq, Payload: p}}, c.cfg.MaxPayload); err != nil {
		c.fail()
		return 0, err
	}
	c.seq = seq
	return seq, nil
}
func (c *Client) ordinary(id uint32) bool {
	_, reserved := c.cfg.Catalog.Lookup(id)
	return id != 0 && !reserved
}

// Heartbeat sends Gate's ordinary empty control packet. The ack (ID=0, same
// Seq, empty payload) is delivered through Read as GamePacket.
func (c *Client) Heartbeat() (uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(0, nil)
}

// Game sends a fixed ordinary PB packet unchanged, returning its actual RS Seq.
func (c *Client) Game(id uint32, body []byte) (uint32, error) {
	if !c.ordinary(id) {
		return 0, sessroute.ErrWire
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(id, body)
}

// Access supersedes a previous pending request. Only its exact RS result on
// this connection can install an admission. Retrying never replays an input.
func (c *Client) Access(a AccessRequest) (uint32, error) {
	if !c.ordinary(a.RequestID) || !c.ordinary(a.ResponseID) {
		return 0, sessroute.ErrWire
	}
	p, err := requestBody(a, c.cfg.Catalog.Profile())
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accessResponse != 0 && c.accessResponse != a.ResponseID {
		return 0, sessroute.ErrWire
	}
	seq, err := c.write(a.RequestID, p)
	if err != nil {
		return 0, err
	}
	c.accessResponse = a.ResponseID
	c.access = &pending{seq, a, time.Now().Add(c.cfg.Timeout)}
	return seq, nil
}

// CancelAccess is for a scene/round change or caller deadline. It won't cancel a newer request.
func (c *Client) CancelAccess(seq uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != nil && c.access.seq == seq {
		c.access = nil
	}
}

func (h *Handle) send(body []byte) error {
	c := h.client
	if c.current != h {
		return ErrStale
	}
	if !h.active {
		return ErrNotActive
	}
	if len(body) != sessroute.InputSize || h.lastSeq == math.MaxUint32 || be.Uint32(body) != h.lastSeq+1 {
		return ErrSequence
	}
	p, err := sessroute.Encode(h.a.RouteTag, body)
	if err != nil {
		return err
	}
	if _, err = c.write(c.cfg.Catalog.IDs().FPSInput, p); err == nil {
		h.lastSeq++
	}
	return err
}
func (h *Handle) SendInput(body []byte) error {
	c := h.client
	c.mu.Lock()
	defer c.mu.Unlock()
	return h.send(body)
}

// Submit numbers one new intent at submission. No automatic retry; success is
// a socket write and not a claim of acceptance by the authoritative world.
func (h *Handle) Submit(in fpsarena.Input) (uint32, error) {
	c := h.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current != h {
		return 0, ErrStale
	}
	if !h.active {
		return 0, ErrNotActive
	}
	if h.lastSeq == math.MaxUint32 {
		return 0, ErrSequence
	}
	in.Seq = h.lastSeq + 1
	p, err := InputBody(in)
	if err == nil {
		err = h.send(p)
	}
	if err != nil {
		return 0, err
	}
	return in.Seq, nil
}

// Event identifies how one packet was consumed. Fault is scoped to this
// operation/stream; a non-nil Read error is a transport failure. Raw Game
// packets stay on their original path and are never wrapped.
type Event struct {
	Kind       string
	Seq, MsgID uint32
	Handle     *Handle
	Frame      *Frame
	Game       *wire.Packet
	Fault      error
	WireBytes  int
}

const (
	GamePacket    = "game"
	Installed     = "installed"
	FrameReceived = "frame"
	Closed        = "closed"
	Fenced        = "fence-acked"
	Rejected      = "rejected"
	Ignored       = "ignored"
)

// Read dispatches exactly one packet in wire order; keep a read loop running
// while the binding lives. No asynchronous callback can install an old Access.
func (c *Client) Read() (Event, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	p, err := wire.Read(c.conn, c.cfg.MaxPayload)
	if err != nil {
		c.Close()
		return Event{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return Event{}, net.ErrClosed
	}
	e := Event{Kind: Ignored, Seq: p.Seq, MsgID: p.MsgID, WireBytes: wire.HeaderSize + len(p.Payload)}
	ids := c.cfg.Catalog.IDs()
	fault := func(err error) Event { e.Kind = Rejected; e.Fault = err; return e }
	if c.accessResponse != 0 && p.MsgID == c.accessResponse {
		if p.Flags != 0 {
			return fault(sessroute.ErrWire), nil
		}
		op := c.access
		if op == nil || p.Seq != op.seq {
			return e, nil
		}
		c.access = nil
		if !time.Now().Before(op.until) {
			return fault(context.DeadlineExceeded), nil
		}
		data, err := accessResult(p.Payload)
		if err != nil {
			return fault(err), nil
		}
		a, err := sessroute.ParseAdmission(data, c.cfg.Catalog.Profile(), op.request.Round, op.request.FrameMode)
		if err != nil {
			return fault(err), nil
		}
		h, err := c.install(a)
		if err != nil {
			if c.dead {
				return Event{}, err
			}
			return fault(err), nil
		}
		e.Kind = Installed
		e.Handle = h
		return e, nil
	}
	m, ok := c.cfg.Catalog.Lookup(p.MsgID)
	if !ok {
		e.Kind = GamePacket
		e.Game = p
		return e, nil
	}
	if m.Direction != sessroute.Downlink || p.Flags != wire.FlagPush {
		return fault(sessroute.ErrWire), nil
	}
	switch p.MsgID {
	case ids.RouteClosed:
		g, t, a, r, err := sessroute.DecodeClosed(p.Payload)
		if err != nil {
			return fault(err), nil
		}
		if g != sessroute.Group {
			return e, nil
		}
		s := c.slots[t]
		s.blocked = a
		c.slots[t] = s
		if h := c.current; h != nil && h.a.RouteTag == t && h.a.AdmissionID == a {
			e.Handle = h
			e.Kind = Closed
			c.retire(r)
		}
		return e, nil
	case ids.RouteReuseFence:
		tag, nonce, err := sessroute.DecodeFence(p.Payload)
		if err != nil {
			return fault(err), nil
		}
		s := c.slots[tag]
		if nonce != s.fenceNonce {
			s.fenced, s.fenceNonce = true, nonce
			c.slots[tag] = s
			if h := c.current; h != nil && h.a.RouteTag == tag {
				e.Handle = h
				c.retire("tag reuse fence")
			}
		}
		// Retry the same acknowledgement, never invalidate a later handle twice.
		ack, err := sessroute.EncodeFence(tag, nonce)
		if err != nil {
			return fault(err), nil
		}
		if _, err = c.write(ids.RouteReuseFenceAck, ack); err != nil {
			return Event{}, err
		}
		e.Kind = Fenced
		return e, nil
	case ids.FPSFrame, ids.FPSFrameShots:
		tag, body, err := sessroute.Decode(p.Payload)
		if err != nil {
			c.retire("invalid frame envelope")
			return fault(err), nil
		}
		h := c.current
		if h == nil || h.a.RouteTag != tag {
			return e, nil
		}
		e.Handle = h
		if (p.MsgID == ids.FPSFrameShots) != (h.a.FrameMode == sessroute.FrameShots) || len(body) > c.cfg.Catalog.FrameLimit() {
			c.retire("frame contract mismatch")
			return fault(sessroute.ErrWire), nil
		}
		f, err := decodeFrame(&h.decoder, h.a, body)
		if err != nil {
			c.retire("frame decode: " + err.Error())
			return fault(err), nil
		}
		f.PayloadBytes = len(p.Payload)
		f.WireBytes = e.WireBytes
		h.active = true
		if h.timer != nil {
			h.timer.Stop()
			h.timer = nil
		}
		e.Kind = FrameReceived
		e.Frame = &f
		return e, nil
	default:
		// This facade negotiates only FPS. Never present another registered
		// group's payload to either the game or the FPS decoder.
		return e, nil
	}
}
func (c *Client) install(a sessroute.Admission) (*Handle, error) {
	slot := c.slots[a.RouteTag]
	h := c.current
	if slot.blocked == a.AdmissionID {
		return nil, ErrStale
	}
	if h != nil && h.a.AdmissionID == a.AdmissionID {
		if h.a != a {
			return nil, sessroute.ErrWire
		}
		if !h.active {
			p, _ := sessroute.Encode(a.RouteTag, nil)
			if _, err := c.write(c.cfg.Catalog.IDs().FPSStreamReady, p); err != nil {
				return nil, err
			}
		}
		return h, nil
	}
	if slot.last == a.AdmissionID || (slot.last != "" && !slot.fenced) {
		return nil, ErrStale
	}
	c.retire("replaced")
	slot.last = a.AdmissionID
	slot.fenced = false
	c.slots[a.RouteTag] = slot
	h = &Handle{client: c, a: a, lastSeq: a.LastAcceptedSeq, done: make(chan struct{})}
	c.current = h
	p, _ := sessroute.Encode(a.RouteTag, nil)
	if _, err := c.write(c.cfg.Catalog.IDs().FPSStreamReady, p); err != nil {
		return nil, err
	}
	h.timer = time.AfterFunc(c.cfg.Timeout, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.current == h && !h.active {
			c.retire("baseline timeout")
		}
	})
	return h, nil
}

// Dispatch is for deferred render/UI callbacks. Check and commit under the
// same lifecycle lock, so a fence can't interleave. apply must be brief and
// must not call back into Client/Handle; do expensive preparation beforehand.
func (c *Client) Dispatch(e Event, apply func(*Frame)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if apply == nil || e.Frame == nil || e.Handle == nil || c.current != e.Handle || !e.Handle.active {
		return false
	}
	apply(e.Frame)
	return true
}
