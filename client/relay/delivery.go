package relay

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

var (
	ErrDeliveryTicket   = errors.New("relay: delivery policy, token version or room identity mismatch")
	ErrDeliveryMode     = errors.New("relay: operation not available under the negotiated delivery policy")
	ErrDeliveryStale    = errors.New("relay: delivery connection or host term has changed")
	ErrDeliveryNotReady = errors.New("relay: candidate has not applied the recovery boundary")
)

func (p DeliveryPolicy) validate() error {
	switch p {
	case DeliveryLegacy, DeliverySession, DeliveryRecoverable:
		return nil
	}
	return fmt.Errorf("%w: unknown policy %q", ErrDeliveryTicket, p)
}

type deliveryContext struct {
	policy            DeliveryPolicy
	room, incarnation string
	generation        uint64
}

func (t Ticket) deliveryContext(want DeliveryPolicy) (deliveryContext, error) {
	if err := want.validate(); err != nil {
		return deliveryContext{}, err
	}
	// Room is also returned by list/state APIs. When it repeats a ticket claim it must agree.
	if t.Delivery != want || t.Room.Delivery != "" && t.Room.Delivery != t.Delivery ||
		t.Room.Incarnation != "" && t.Room.Incarnation != t.Incarnation ||
		t.Room.Generation != "" && t.Room.Generation != t.Generation {
		return deliveryContext{}, ErrDeliveryTicket
	}
	if want == DeliveryLegacy {
		if !strings.HasPrefix(t.Token, "rt1.") || t.Generation != "" || t.Incarnation != "" {
			return deliveryContext{}, ErrDeliveryTicket
		}
		return deliveryContext{}, nil
	}
	gen, err := strconv.ParseUint(t.Generation, 10, 64)
	if err != nil || gen == 0 || want == DeliverySession && gen != 1 || strconv.FormatUint(gen, 10) != t.Generation || t.Incarnation == "" || t.Room.ID == "" ||
		!strings.HasPrefix(t.Token, "rt2.") || len(t.Token) == len("rt2.") || strings.ContainsAny(t.Token, "\r\n") {
		return deliveryContext{}, ErrDeliveryTicket
	}
	return deliveryContext{want, t.Room.ID, t.Incarnation, gen}, nil
}

func (d deliveryContext) sameRoom(p deliveryContext) bool {
	return p.policy != DeliveryLegacy && p.policy == d.policy && p.room == d.room && p.incarnation == d.incarnation
}
func (d deliveryContext) canReplace(p deliveryContext, rejoin bool) bool {
	if p.policy == DeliveryLegacy {
		return true
	}
	if !d.sameRoom(p) {
		return !rejoin
	}
	return d.generation == p.generation || d.policy == DeliveryRecoverable && d.generation > p.generation
}

// DeliveryProgress is game-side progress, not the relay's ACK watermarks. Persist the state and
// these cursors atomically (or deduplicate by business ID) if process restarts are to be supported.
type DeliveryProgress struct {
	RoomID, Incarnation string
	Slot                uint32
	Applied             map[string]uint64
}

type deliveryKey struct {
	stream, group, key string
	from, target, msg  uint32
}

type resumeRequest struct {
	cursor  uint64
	gap     bool          // do not loop on a gap replay that gameplay still cannot apply
	stalled bool          // a fresh discovery hint may retry even at the same cursor
	writing chan struct{} // a reservation is not a successful write; wait before coalescing
}

type resumeMode uint8

const (
	resumeExplicit resumeMode = iota
	resumeHint                // eager, discovery or an applied page boundary
	resumeGap
)

type deliveryState struct {
	serial   uint64 // changes when same-epoch candidacy/role changes
	context  deliveryContext
	progress DeliveryProgress
	versions map[deliveryKey]uint64
	floors   map[string]uint64         // server-ended obligations, NOT gameplay progress
	acked    map[string]uint64         // relay 在本连接上确认过的 Applied 游标；换任期不清
	requests map[string]*resumeRequest // outstanding named Resumes on this connection/term
	// The authority recovery stream is separate from the candidate's ordinary seat streams.
	recoveryStream                  string
	recoveryCursor                  uint64
	checkpoint, boundary, readySent bool
}

// DeliveryProgress returns an independent snapshot of this seat's applied strict streams.
func (c *Client) DeliveryProgress() DeliveryProgress {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.dl.progress
	p.Applied = maps.Clone(p.Applied)
	return p
}

// RestoreDeliveryProgress restores cursors saved WITH the game state, before Connect/Rejoin. A
// different incarnation or a different slot at Welcome always starts with empty progress.
func (c *Client) RestoreDeliveryProgress(p DeliveryProgress) error {
	if p.Incarnation == "" || p.RoomID == "" || p.Slot == 0 {
		return ErrDeliveryTicket
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if c.running {
		return ErrConnected
	}
	p.Applied = maps.Clone(p.Applied)
	c.dl.progress = p
	c.dl.floors = nil // a save contains only gameplay truth; rediscover subscription boundaries
	return nil
}

func (c *Client) installDeliveryLocked(s *session) {
	d, p := s.dl, c.dl.progress
	if d.policy == DeliveryLegacy {
		c.dl = deliveryState{}
		return
	}
	floors := c.dl.floors
	if p.RoomID != d.room || p.Incarnation != d.incarnation || p.Slot != s.welcome.Slot {
		p = DeliveryProgress{RoomID: d.room, Incarnation: d.incarnation, Slot: s.welcome.Slot}
		floors = nil
	}
	if floors == nil {
		floors = make(map[string]uint64)
	}
	if p.Applied == nil {
		p.Applied = make(map[string]uint64)
	}
	// Strict cursors survive same-seat reconnect and takeover. Baselines, pending Resume and
	// candidate readiness do not: never patch or write using an old connection's authority.
	c.dl = deliveryState{context: d, progress: p, floors: floors, acked: make(map[string]uint64), versions: make(map[deliveryKey]uint64), requests: make(map[string]*resumeRequest)}
}

func (c *Client) resetTermLocked() {
	c.dl.serial++
	c.current.assembly.Reset()
	clear(c.dl.versions)
	clear(c.dl.requests)
	c.dl.checkpoint, c.dl.boundary, c.dl.readySent = false, false, false
	c.dl.recoveryStream, c.dl.recoveryCursor = "", 0
}

// with a role control parsed under c.mu: legacy role handling stays exactly as before.
func (c *Client) acceptTermLocked(epoch uint64) bool {
	if c.current == nil || c.current.dl.policy == DeliveryLegacy {
		return true
	}
	if epoch < c.role.Epoch {
		return false
	}
	if epoch != c.role.Epoch {
		c.resetTermLocked()
	}
	return true
}

// Delivery is a capability for ONE live connection and ONE host term. Capture it before starting
// asynchronous work. Do not obtain a fresh handle just to submit an obsolete result after a switch.
type Delivery struct {
	c             *Client
	s             *session
	epoch, serial uint64
}

// Delivery returns an epoch-fenced sender; it works for session and recoverable rooms only.
func (c *Client) Delivery() (*Delivery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deliveryLocked()
}
func (c *Client) deliveryLocked() (*Delivery, error) {
	if c.closed {
		return nil, ErrClosed
	}
	if c.current == nil {
		return nil, ErrNotConnected
	}
	if c.current.dl.policy == DeliveryLegacy {
		return nil, ErrDeliveryMode
	}
	return &Delivery{c, c.current, c.role.Epoch, c.dl.serial}, nil
}
func (d *Delivery) currentLocked() bool { return !d.c.closed && d.boundLocked() }

// boundLocked 只看句柄是否仍对应这条连接和这个任期，不看 Client 是否已 Close。
func (d *Delivery) boundLocked() bool {
	return d.c.current == d.s && d.c.role.Epoch == d.epoch && d.c.dl.serial == d.serial
}
func (d *Delivery) Epoch() uint64       { return d.epoch }
func (d *Delivery) Generation() uint64  { return d.s.dl.generation }
func (d *Delivery) Incarnation() string { return d.s.dl.incarnation }

// OnDelivery receives decoded DOWN messages serially on the reader goroutine. For Event, State
// (Latest/Delta) and Checkpoint, return true ONLY after applying the bytes successfully. Merely
// enqueueing work must return false. Nothing acknowledges a missing handler. Receipts (including
// explicit gap/reset/rejection), intents, repair requests and transients are notifications.
func (c *Client) OnDelivery(fn func(*Delivery, wire.DeliveryMessage) bool) {
	c.mu.Lock()
	c.h.delivery = fn
	c.mu.Unlock()
}

// deliveryFrameLimit 是 DL1 上行单帧的载荷上限：relay 的单帧上限（DeliveryFrameBytes），且不超过本端的帧上限。
func (c *Client) deliveryFrameLimit() int {
	return min(c.opts.DeliveryFrameBytes, c.opts.MaxPayloadBytes)
}

// envelopeFits 判断 size 字节的 DL1 信封（或它的一部分）能否发出：单帧装不下的只有基线可以分片，
// 基线另有完整信封上限，分片时每片还得装得下片头之外至少一个字节。
func (c *Client) envelopeFits(kind uint8, size int) error {
	frame := c.deliveryFrameLimit()
	limit := frame
	if kind == wire.DeliveryLatest || kind == wire.DeliveryCheckpoint {
		limit = c.opts.DeliveryBaselineMaxBytes
	}
	if size > limit || size > frame && frame <= wire.DeliveryChunkHeaderSize {
		return wire.ErrPacketTooBig
	}
	return nil
}

// authorize 核对句柄仍对应当前连接与任期，且此刻的角色可以发这个 kind。句柄有效期间角色不会变：
// 候选、就任、降级都会换角色序号，使旧句柄过期。
func (d *Delivery) authorize(kind uint8) error {
	c := d.c
	c.mu.Lock()
	if !d.currentLocked() {
		c.mu.Unlock()
		return ErrDeliveryStale
	}
	host, candidate := c.role.Host, c.host.candidate
	c.mu.Unlock()
	switch kind {
	case wire.DeliveryEvent, wire.DeliveryGroup, wire.DeliveryCheckpoint, wire.DeliveryRejectIntent:
		if !host {
			return ErrNotRoomHost
		}
	case wire.DeliveryIntent:
		if host || candidate {
			return ErrDeliveryMode
		}
	case wire.DeliveryReady:
		if !candidate {
			return ErrDeliveryNotReady
		}
	}
	return nil
}

// fence 是写 socket 之前不看正文内容的本地判断：大小、句柄与角色、调用方自带的任期、发送方字段。
// 通过后返回带上本句柄任期的元数据。
func (d *Delivery) fence(kind uint8, meta wire.DeliveryMeta, body int) (wire.DeliveryMeta, error) {
	if err := d.c.envelopeFits(kind, body); err != nil {
		return meta, err
	}
	if err := d.authorize(kind); err != nil {
		return meta, err
	}
	if meta.Epoch != 0 && meta.Epoch != d.epoch || meta.Generation != 0 && meta.Generation != d.s.dl.generation {
		return meta, ErrDeliveryStale
	}
	if err := validatePublication(kind, meta); err != nil {
		return meta, err
	}
	meta.Epoch, meta.Generation = d.epoch, d.s.dl.generation
	return meta, nil
}

// admissible 不写 socket、不需要正文字节，给出 send 对同一条发布的本地结论：fence 的各项，加上带任期的
// 元数据能否编码、编码后的信封大小。这些条件在句柄有效期间都不变，所以这里通过的发布 send 不会再在本地
// 拒绝，这里拒绝的 send 也一定拒绝；DeliveryOutbox 据此在入队时就挡掉发不出去的发布。
func (d *Delivery) admissible(kind uint8, meta wire.DeliveryMeta, body int) error {
	meta, err := d.fence(kind, meta, body)
	if err != nil {
		return err
	}
	header, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: meta})
	if err != nil {
		return err
	}
	return d.c.envelopeFits(kind, len(header)+body) // 信封就是这段头部后面接正文
}

func (d *Delivery) send(kind uint8, meta wire.DeliveryMeta, body []byte) error {
	c := d.c
	meta, err := d.fence(kind, meta, len(body))
	if err != nil {
		return err
	}
	payload, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: meta, Body: body})
	if err != nil {
		return err
	}
	if err := c.envelopeFits(kind, len(payload)); err != nil {
		return err
	}
	frame := c.deliveryFrameLimit()
	var data []byte
	if len(payload) > frame {
		parts, splitErr := wire.SplitDelivery(payload, frame, c.opts.DeliveryBaselineMaxBytes)
		if splitErr != nil {
			return splitErr
		}
		frames := make([]*wire.Packet, len(parts))
		for i, part := range parts {
			frames[i] = &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpDeliveryChunkUp, Payload: part}
		}
		// One writer critical section covers every chunk, including concurrent Latest/Checkpoint sends.
		data, err = wire.EncodeRelay(frames, frame)
	} else {
		data, err = encodeFrame(Frame{Channel: wire.RelayControl, MsgID: wire.RelayOpDeliveryUp, Payload: payload}, frame)
	}
	if err != nil {
		return err
	}
	// Explicitly pin the socket: SendControl here would accidentally redirect a late write to
	// the next room. A racing change after this check is fenced on the relay by epoch/generation.
	return c.write(d.s, data)
}

// Validate sender-owned fields before queueing; Relay still authenticates roles and registered message semantics.
func validatePublication(kind uint8, m wire.DeliveryMeta) error {
	// 状态的 After 是某一个席位在该流上的序号，各席从自己获得读权时起算、互不相同：只能配单席 Target。
	// 广播或组发布带 After，relay 答 rejected。
	state := kind == wire.DeliveryLatest || kind == wire.DeliveryDelta || kind == wire.DeliveryTransient
	if state && m.After != 0 && (m.Stream == "" || m.Target == 0) {
		return wire.ErrInvalidPacket
	}
	switch kind {
	case wire.DeliveryIntent:
		if m.Request == "" {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryEvent:
		if m.Request == "" || m.Cursor != 0 || (m.From == 0) != (m.Ref == "") {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryLatest, wire.DeliveryDelta:
		if m.Key == "" || m.Version == 0 || m.Cursor != 0 || m.From != 0 || kind == wire.DeliveryDelta && m.Base >= m.Version {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryTransient:
		if m.TTL == 0 || m.Cursor != 0 || m.From != 0 {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryGroup:
		if m.Group == "" {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryQuery:
		if m.Request == "" {
			return wire.ErrInvalidPacket
		}
	case wire.DeliveryRejectIntent:
		if m.Ref == "" || m.From == 0 {
			return wire.ErrInvalidPacket
		}
	}
	return nil
}

func (d *Delivery) SubmitIntent(request string, msg uint32, body []byte) error {
	return d.send(wire.DeliveryIntent, wire.DeliveryMeta{Request: request, Msg: msg}, body)
}

// CommitEvent publishes one authoritative event, optionally resolving an intent with Ref+From.
// meta contains Request, Msg, Stream and Target or Group. A successful write is not a commit receipt.
func (d *Delivery) CommitEvent(meta wire.DeliveryMeta, body []byte) error {
	return d.send(wire.DeliveryEvent, meta, body)
}
func (d *Delivery) PublishLatest(meta wire.DeliveryMeta, body []byte) error {
	return d.send(wire.DeliveryLatest, meta, body)
}
func (d *Delivery) PublishDelta(meta wire.DeliveryMeta, body []byte) error {
	return d.send(wire.DeliveryDelta, meta, body)
}
func (d *Delivery) EmitTransient(meta wire.DeliveryMeta, body []byte) error {
	return d.send(wire.DeliveryTransient, meta, body)
}
func (d *Delivery) SetGroup(group string, slots []uint32) error {
	return d.send(wire.DeliveryGroup, wire.DeliveryMeta{Group: group, Slots: slots}, nil)
}
func (d *Delivery) Checkpoint(cursor uint64, state []byte) error {
	return d.send(wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: cursor}, state)
}
func (d *Delivery) Query(request string) error {
	return d.send(wire.DeliveryQuery, wire.DeliveryMeta{Request: request}, nil)
}
func (d *Delivery) RejectIntent(from uint32, ref string) error {
	return d.send(wire.DeliveryRejectIntent, wire.DeliveryMeta{From: from, Ref: ref}, nil)
}
func (d *Delivery) NeedFull(meta wire.DeliveryMeta) error {
	return d.send(wire.DeliveryNeedFull, wire.DeliveryMeta{Msg: meta.Msg, Stream: meta.Stream, Key: meta.Key, Group: meta.Group, Target: meta.Target, Version: meta.Version}, nil)
}

// Resume may start at an authenticated subscription floor. Applied can only repeat a real
// gameplay ACK from the current subscription, never the floor or a gap/caught_up watermark.
func (d *Delivery) Resume(stream string) error { return d.resume(stream, resumeExplicit, 0) }
func (d *Delivery) resume(stream string, mode resumeMode, cursor uint64) error {
	write := func(cursor uint64) error {
		return d.send(wire.DeliveryResume, wire.DeliveryMeta{Stream: stream, Cursor: cursor}, nil)
	}
	if stream == "" {
		return write(0) // global discovery never coalesces
	}
	return d.resumeNamed(stream, mode, cursor, write)
}

func (d *Delivery) resumeNamed(stream string, mode resumeMode, cursor uint64, write func(uint64) error) error {
	c := d.c
	c.mu.Lock()
	var prev *resumeRequest
	recovery := false
	for {
		if !d.currentLocked() {
			c.mu.Unlock()
			return ErrDeliveryStale
		}
		// 候选在恢复流上的进度是它连续应用到的权威游标，哪种 Resume 都从那里续读；席位流的 Applied
		// 在这条保留流上恒为 0，落在检查点之前。
		recovery = c.host.candidate && c.dl.checkpoint && stream == c.dl.recoveryStream
		if recovery {
			cursor = c.dl.recoveryCursor
		} else if mode != resumeGap {
			cursor = max(c.dl.progress.Applied[stream], c.dl.floors[stream])
		}
		prev = c.dl.requests[stream]
		if prev == nil {
			break
		}
		if done := prev.writing; done != nil {
			// Coalesce only a successful write. A failed reservation may be the
			// only other hint for this stream; retry it from current local progress.
			c.mu.Unlock()
			<-done
			c.mu.Lock()
			continue
		}
		if prev.cursor == cursor && (mode == resumeHint && !prev.stalled || mode == resumeGap && prev.gap) {
			c.mu.Unlock()
			return nil
		}
		break
	}
	if recovery {
		c.dl.boundary = false // relay 收到这条 Resume 就作废此前给出的追平边界，等它重新给
	}
	req := &resumeRequest{cursor: cursor, gap: mode == resumeGap, writing: make(chan struct{})}
	c.dl.requests[stream] = req // reserve before the peer can respond
	c.mu.Unlock()
	err := write(cursor)
	c.mu.Lock()
	close(req.writing)
	req.writing = nil
	if err != nil && d.currentLocked() && c.dl.requests[stream] == req {
		if prev != nil && !req.stalled {
			c.dl.requests[stream] = prev
		} else {
			delete(c.dl.requests, stream)
		}
	}
	c.mu.Unlock()
	return err
}

func (d *Delivery) Applied(stream string) error {
	c := d.c
	c.mu.Lock()
	if !d.currentLocked() {
		c.mu.Unlock()
		return ErrDeliveryStale
	}
	cursor, floor := c.dl.progress.Applied[stream], c.dl.floors[stream]
	if stream == "" || cursor <= floor {
		c.mu.Unlock()
		return errors.New("relay: no applied event in this subscription")
	}
	c.mu.Unlock()
	return d.send(wire.DeliveryApplied, wire.DeliveryMeta{Stream: stream, Cursor: cursor}, nil)
}

// resumeStreams 让本席在连接 s 上重新开始读：先发全局发现，再对每条已知流从本地游标 Resume。
// 每条新连接跑一次；任期重置清掉在途请求与基线之后、本席仍是读者时再跑一次——旧任期发出的
// 上行已被 relay 按过期任期拒收，而 relay 分页到一半的回放要等到一条它认可任期的具名 Resume 才继续，
// 在那之前这条流的实时事件不会下发。
//
// reack 为 true 时，对 relay 在本连接上还没确认的累计 Applied 再发一次（换主期间发的那一条已被拒收）。
// 新连接不重发：离线期间流的授权可能已变，要先从 Resume 的答复里得知。
func (c *Client) resumeStreams(s *session, reack bool) {
	c.mu.Lock()
	if c.current != s {
		c.mu.Unlock()
		return
	}
	d, err := c.deliveryLocked()
	streams := slices.Sorted(maps.Keys(c.dl.progress.Applied))
	unconfirmed := make(map[string]bool)
	if reack {
		for _, stream := range streams {
			unconfirmed[stream] = c.dl.progress.Applied[stream] > max(c.dl.floors[stream], c.dl.acked[stream])
		}
	}
	c.mu.Unlock()
	if err == nil {
		if err := d.send(wire.DeliveryResume, wire.DeliveryMeta{}, nil); err != nil {
			return
		} // discover even streams that appeared entirely while offline
		for _, stream := range streams {
			if stream == "" {
				continue
			}
			if unconfirmed[stream] {
				if err := d.Applied(stream); err != nil {
					return
				}
			}
			if err := d.resume(stream, resumeHint, 0); err != nil {
				return
			}
		}
	}
}

// Ready acknowledges the recovery boundary only after the game has applied the checkpoint and
// contiguous authority tail. HostChanged, not this send, grants the host role.
func (d *Delivery) Ready(cursor uint64) error {
	c := d.c
	c.mu.Lock()
	if !d.currentLocked() {
		c.mu.Unlock()
		return ErrDeliveryStale
	}
	if !c.host.candidate || !c.dl.checkpoint || !c.dl.boundary || c.dl.recoveryCursor != cursor {
		c.mu.Unlock()
		return ErrDeliveryNotReady
	}
	if c.dl.readySent {
		c.mu.Unlock()
		return nil
	}
	c.dl.readySent = true
	c.mu.Unlock()
	err := d.send(wire.DeliveryReady, wire.DeliveryMeta{Cursor: cursor}, nil)
	if err != nil {
		c.mu.Lock()
		if d.currentLocked() {
			c.dl.readySent = false
		}
		c.mu.Unlock()
	}
	return err
}
