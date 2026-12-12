package fpsroute

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

type method byte

const (
	describe method = iota + 1
	openRun
	freeze
	end
	prepare
	revoke
	install
	uninstall
	ready
	input
	push
	seatGrant
	capHoldGate
	capDropGate
	capOpenOwner
	statePush // fpsr2 one-way downstream; not an RPC method
)

func (m method) data() bool { return m >= ready && m <= push }
func (m method) allowed(src, dst Role) bool {
	switch m {
	case describe, openRun, freeze, end, prepare, revoke, seatGrant, capOpenOwner:
		return src == Game && dst == FPS
	case install, uninstall, capHoldGate, capDropGate:
		return src == Game && dst == Gate
	case ready, input:
		return src == Gate && dst == FPS
	case push:
		return src == FPS && dst == Gate
	}
	return false
}
func lane(key string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return fmt.Sprintf("io%d", h.Sum32()%lanes)
}
func ack(data bool) string {
	if data {
		return "acki"
	}
	return "ackc"
}

// One immutable byte payload (not base64) follows bounded control metadata. The broker already
// delimits messages. No source, destination or caller-controlled reply subject is decoded.
const header = 23

type packet struct {
	op         method
	code       byte
	id         uint64
	until      int64
	meta, body []byte
}

func (p packet) encode() []byte {
	b := make([]byte, header+len(p.meta)+len(p.body))
	b[0] = 1
	b[1] = byte(p.op)
	b[2] = p.code
	binary.BigEndian.PutUint64(b[3:], p.id)
	binary.BigEndian.PutUint64(b[11:], uint64(p.until))
	binary.BigEndian.PutUint32(b[19:], uint32(len(p.meta)))
	copy(b[header:], p.meta)
	copy(b[header+len(p.meta):], p.body)
	return b
}
func unpack(b []byte, limit int) (packet, bool) {
	if len(b) < header || len(b) > limit || b[0] != 1 {
		return packet{}, false
	}
	n := uint64(binary.BigEndian.Uint32(b[19:]))
	if n > uint64(len(b)-header) {
		return packet{}, false
	}
	p := packet{method(b[1]), b[2], binary.BigEndian.Uint64(b[3:]), int64(binary.BigEndian.Uint64(b[11:])), b[header : header+n], b[header+n:]}
	return p, p.id != 0 && p.until > 0
}

// Stable wire codes, never remote error strings (which can include credentials or implementation details).
var codes = []error{nil, ErrRemote, ErrDenied, ErrWire, ErrBusy, ErrClosed, context.DeadlineExceeded, context.Canceled, managed.ErrInvalid, managed.ErrOwner, managed.ErrExpired, managed.ErrEnded, managed.ErrMember, managed.ErrBusy, managed.ErrClosed, managed.ErrGrant, gateway.ErrRouteFencePending, gateway.ErrRouteUnsupported, gateway.ErrBindingStale, gateway.ErrInvalidRequest, gateway.ErrAdmissionFull, gateway.ErrDraining, ErrCapacity, ErrCapacityMode}

func code(err error) byte {
	if err == nil {
		return 0
	}
	for i := 2; i < len(codes); i++ {
		if errors.Is(err, codes[i]) {
			return byte(i)
		}
	}
	return 1
}

type pending struct {
	peer  Peer
	op    method
	until int64
	ch    chan packet
}
type nodeConnection interface {
	IsConnected() bool
	Publish(string, []byte) error
	Subscribe(string, nats.MsgHandler) (*nats.Subscription, error)
	FlushWithContext(context.Context) error
}

type Node struct {
	nc              nodeConnection
	cfg             Config
	known           map[Peer]bool
	limit           int
	ctx             context.Context
	cancel          context.CancelFunc
	lifecycle       chan struct{} // serializes subscription ownership; waits are cancellable
	subs            []*nats.Subscription
	mu              sync.Mutex
	running, closed bool
	handlers        Handlers
	next            uint64
	active          int
	drained         chan struct{}
	calls           map[uint64]pending
	ctl, io         int
	capacity        *capacityLedger // nil is the original transport; otherwise guarded by mu
}

// New only freezes local wiring. Reconnecting with the same credentials is allowed only for this
// process incarnation. Do not reuse its identity/credentials after process restart.
func New(nc *nats.Conn, c Config) (*Node, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if nc == nil || !nc.IsConnected() {
		return nil, fmt.Errorf("%w: NATS connection is nil or not connected", ErrConfig)
	}
	if c.Catalog == nil || c.Catalog.FrameLimit() <= 0 || c.Catalog.FrameLimit() > maxFrame {
		return nil, fmt.Errorf("%w: Catalog missing or its frame limit is outside 1..%d", ErrConfig, maxFrame)
	}
	if need := int64(c.Catalog.FrameLimit() + metaAllowance); need > nc.MaxPayload() {
		return nil, fmt.Errorf("%w: broker max_payload %d is below frame limit plus metadata (%d)", ErrConfig, nc.MaxPayload(), need)
	}
	if c.Timeout == 0 {
		c.Timeout = 3 * time.Second
	}
	if c.DataTimeout == 0 {
		c.DataTimeout = min(c.Timeout, 250*time.Millisecond)
	}
	// Large frames can flush under the NATS connection mutex. A minute-long default
	// kernel write could otherwise hold every lane regardless of the RPC budget.
	if nc.Opts.FlusherTimeout <= 0 || nc.Opts.FlusherTimeout > c.DataTimeout {
		return nil, fmt.Errorf("%w: NATS FlusherTimeout must be in (0, DataTimeout=%v], got %v", ErrConfig, c.DataTimeout, nc.Opts.FlusherTimeout)
	}
	if nc.Opts.AllowReconnect && nc.Opts.ReconnectBufSize >= 0 {
		return nil, fmt.Errorf("%w: NATS reconnect buffering must be off (nats.ReconnectBufSize(-1) or nats.NoReconnect())", ErrConfig)
	}
	c.Peers = slices.Clone(c.Peers)
	n := &Node{nc: nc, cfg: c, known: map[Peer]bool{c.Local: true}, limit: int(min(nc.MaxPayload(), int64(max(maxCold, c.Catalog.FrameLimit()+metaAllowance)))), calls: map[uint64]pending{}, drained: make(chan struct{}), lifecycle: make(chan struct{}, 1)}
	for _, p := range c.Peers {
		n.known[p] = true
	}
	if err := n.configureCapacity(nc.MaxPayload(), nc.Opts.WriteBufferSize); err != nil {
		return nil, err
	}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	return n, nil
}

// Start subscribes only to literal peer subjects and allocates one serialized NATS reader per
// lane. A slow frame handler has no control reader or control call slots in common with Install/Revoke.
func (n *Node) Start(ctx context.Context, h Handlers) error {
	if ctx == nil || !h.valid(n.cfg.Local.Role) {
		return ErrConfig
	}
	select {
	case n.lifecycle <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-n.lifecycle }()
	n.mu.Lock()
	if n.running || n.closed {
		n.mu.Unlock()
		return ErrClosed
	}
	n.mu.Unlock()
	if err := n.enableStreamRecovery(h); err != nil {
		return err
	}
	if err := n.checkCapacityHandlers(h); err != nil {
		return err
	}
	n.mu.Lock()
	n.handlers = h
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, n.cfg.Timeout)
	stopCancel := context.AfterFunc(n.ctx, cancel)
	defer stopCancel()
	defer cancel()
	if h.Owner != nil {
		instance, err := h.Owner.Describe(ctx)
		if err != nil {
			return err
		}
		if instance != n.cfg.Local.Process.Incarnation {
			return managed.ErrOwner
		}
	}
	cleanup := func() {
		for _, s := range n.subs {
			_ = s.Unsubscribe()
		}
		n.subs = nil
	}
	for _, l := range linksFor(n.cfg) {
		if l.dst != n.cfg.Local {
			continue
		}
		sub, err := n.nc.Subscribe(n.cfg.subject(l.src, l.dst, l.ch), func(m *nats.Msg) { n.receive(l, m) })
		if err != nil {
			cleanup()
			return err
		}
		n.subs = append(n.subs, sub)
		var e CapacityEstimate
		if n.capacity != nil {
			e = n.capacity.estimate
		}
		limits, err := incomingLimit(l, n.cfg, n.limit, e)
		if err == nil {
			err = sub.SetPendingLimits(limits.messages, limits.bytes)
		}
		if err == nil && e.Enabled {
			var msgs, bytes int
			msgs, bytes, err = sub.PendingLimits()
			if err == nil && (msgs != limits.messages || bytes != limits.bytes) {
				err = ErrCapacity
			}
		}
		if err != nil {
			cleanup()
			return err
		}
	}
	if err := n.nc.FlushWithContext(ctx); err != nil {
		cleanup()
		return err
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		cleanup()
		return ErrClosed
	}
	n.running = true
	n.mu.Unlock()
	return nil
}

// Close stops admission, cancels every handler and caller, unsubscribes this node (not other
// users of nc), and waits for already admitted work. A second Close can finish a timed-out wait.
func (n *Node) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrConfig
	}
	n.mu.Lock()
	if !n.closed {
		n.running = false
		n.closed = true
		n.cancel()
		if n.active == 0 {
			close(n.drained)
		}
	}
	n.mu.Unlock()
	select {
	case n.lifecycle <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, s := range n.subs {
		_ = s.Unsubscribe()
	}
	n.subs = nil
	<-n.lifecycle
	select {
	case <-n.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (n *Node) leave() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.active--
	if n.closed && n.active == 0 {
		close(n.drained)
	}
}
func (n *Node) timeout(m method) time.Duration {
	if m.data() {
		return n.cfg.DataTimeout
	}
	return n.cfg.Timeout
}
func (n *Node) call(ctx context.Context, dst Peer, m method, key string, meta any, body []byte, out any) error {
	if ctx == nil || !n.known[dst] || !m.allowed(n.cfg.Local.Role, dst.Role) || m == push && !n.cfg.LegacyPushACK {
		return ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(n.timeout(m))
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	p := packet{op: m, until: deadline.UnixNano(), body: body}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return ErrClosed
	}
	pool, limit := &n.ctl, maxCtl
	if m.data() {
		pool, limit = &n.io, maxIO
		if n.capacity != nil {
			if err := n.supersededLocked(dst, m, meta); err != nil {
				n.mu.Unlock()
				return err
			}
			limit = n.capacity.estimate.LiveSlots
			if *pool >= limit {
				n.mu.Unlock()
				return ErrCapacity
			}
		}
	}
	if *pool >= limit || n.next == ^uint64(0) {
		n.mu.Unlock()
		return ErrBusy
	}
	p.id = n.next + 1
	var credit *dataCredit
	var cold *controlCredit
	if n.capacity != nil {
		var err error
		if m.data() {
			credit, err = n.takeCredit(dst, p, meta)
		} else {
			cold, err = n.capacity.takeControl(dst, p, out != nil)
		}
		if err != nil {
			n.mu.Unlock()
			return err
		}
	}
	(*pool)++
	n.next = p.id
	wait := pending{dst, m, p.until, make(chan packet, 1)}
	n.calls[p.id] = wait
	n.active++
	n.mu.Unlock()
	attempted := false
	defer func() {
		n.mu.Lock()
		delete(n.calls, p.id)
		(*pool)--
		if credit != nil {
			n.capacity.finish(credit, attempted)
		}
		if cold != nil {
			n.capacity.finishControl(cold, attempted)
		}
		n.mu.Unlock()
		n.leave()
	}()
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	p.meta = raw
	if header+len(raw)+len(body) > n.limit || m.data() && len(raw)+header > metaAllowance {
		return ErrWire
	}
	ch := "control"
	if m.data() {
		ch = lane(key)
	}
	if !n.nc.IsConnected() {
		return ErrClosed
	}
	// A failed flush may already have exposed the packet to the transport. Only
	// failures that prove nothing was buffered can return credit without a
	// terminal ACK.
	attempted = true
	if err := n.nc.Publish(n.cfg.subject(n.cfg.Local, dst, ch), p.encode()); err != nil {
		attempted = !refusedBeforeSend(err)
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-n.ctx.Done():
		return ErrClosed
	case r := <-wait.ch:
		if err := ctx.Err(); err != nil {
			return err
		}
		if int(r.code) >= len(codes) {
			return ErrWire
		}
		if r.code != 0 {
			return codes[r.code]
		}
		if out != nil && json.Unmarshal(r.meta, out) != nil {
			return ErrWire
		}
		return nil
	}
}
func (n *Node) receive(l permission, m *nats.Msg) {
	if m.Reply != "" || (n.capacity != nil || !n.cfg.LegacyPushACK) && len(m.Header) != 0 {
		return
	}
	p, ok := unpack(m.Data, n.limit)
	if !ok {
		return
	}
	// fpsr2 has no reply capability on FPS -> Gate data lanes, including for
	// expired or malformed messages. Never interpret a legacy push as one-way.
	oneWay := !n.cfg.LegacyPushACK && l.src.Role == FPS && l.dst.Role == Gate && !l.reply
	if (p.op == statePush) != oneWay || !n.cfg.LegacyPushACK && p.op == push {
		return
	}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return
	}
	if l.reply {
		if n.capacity != nil {
			valid := false
			if l.ch == "acki" {
				valid = n.capacity.dataACK(l, p)
			} else if l.ch == "ackc" {
				valid = n.capacity.controlACK(l, p)
			}
			if !valid {
				n.mu.Unlock()
				return
			}
		}
		c, ok := n.calls[p.id]
		if ok && c.peer == l.src && c.op == p.op && c.until == p.until && l.ch == ack(p.op.data()) && len(p.body) == 0 {
			select {
			case c.ch <- p:
			default:
			}
		}
		n.mu.Unlock()
		return
	}
	n.active++
	n.mu.Unlock()
	defer n.leave()
	if oneWay {
		n.receiveState(l, p)
		return
	}
	var err error
	var value any
	if !p.op.allowed(l.src.Role, n.cfg.Local.Role) || p.code != 0 || p.op.data() != (l.ch != "control") {
		err = ErrDenied
	} else if !p.op.data() && len(p.body) != 0 || p.op.data() && (len(p.meta)+header > metaAllowance || len(p.body) > max(n.cfg.Catalog.FrameLimit(), 53)) {
		err = ErrWire
	} else {
		until := time.Unix(0, p.until)
		maxUntil := time.Now().Add(n.timeout(p.op))
		if until.After(maxUntil) {
			until = maxUntil
		}
		ctx, cancel := context.WithDeadline(n.ctx, until)
		defer cancel()
		if err = ctx.Err(); err == nil {
			value, err = n.dispatch(ctx, l.src, l.ch, p)
		}
	}
	r := packet{op: p.op, id: p.id, until: p.until, code: code(err)}
	if err == nil && value != nil {
		r.meta, err = json.Marshal(value)
		if err != nil || len(r.meta)+header > n.limit {
			r.meta = nil
			r.code = code(ErrWire)
		}
	}
	if n.ctx.Err() == nil && n.nc.IsConnected() {
		_ = n.nc.Publish(n.cfg.subject(n.cfg.Local, l.src, ack(l.ch != "control")), r.encode())
	}
}

// refusedBeforeSend reports a Publish error that nats.go returns before it
// appends the packet to its write buffer (nats.go v1.53 Conn.publish): the
// packet never left this process, so no ACK can ever settle it. Any other
// error may follow a partial append and keeps the credit as debt.
func refusedBeforeSend(err error) bool {
	for _, refused := range []error{
		nats.ErrInvalidConnection,
		nats.ErrBadSubject,
		nats.ErrHeadersNotSupported,
		nats.ErrConnectionClosed,
		nats.ErrConnectionDraining,
		nats.ErrMaxPayload,
		nats.ErrReconnectBufExceeded,
	} {
		if errors.Is(err, refused) {
			return true
		}
	}
	return false
}
