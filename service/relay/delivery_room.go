package relay

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// tx orders membership, the ledger, the durable compare-and-swap and queue publication. Neither
// the room mutex nor the server mutex is held during store I/O. Separate rooms never share tx.
type roomDelivery struct {
	tx                                      sync.Mutex
	mode, incarnation, policy, policyDigest string
	generation, revision                    uint64
	ledger                                  *delivery.Ledger
	budget                                  bucket // DL1 origin bandwidth, guarded by tx; transient across takeover
	offered                                 bool   // Restore supplied a checkpoint AND a contiguous boundary to this candidate
	offeredCursor                           uint64
	beating                                 bool // guarded by server.mu; at most one durable heartbeat outstanding
}

func clonePolicies(p map[string]map[uint32]uint32) map[string]map[uint32]uint32 {
	out := maps.Clone(p)
	for k, v := range out {
		out[k] = maps.Clone(v)
	}
	return out
}

func (s *Server) supportsDelivery(c token.Claims) bool {
	if c.Delivery == "" {
		return true
	}
	if c.Generation == 0 || c.Incarnation == "" || len(s.config.DeliveryPolicies[c.Policy]) == 0 {
		return false
	}
	return (c.Delivery == "session" && c.Generation == 1) || (c.Delivery == "recoverable" && s.config.DeliveryStore != nil)
}

func (r *room) matchesDelivery(c token.Claims) bool {
	d := r.delivery
	if d == nil {
		return c.Delivery == ""
	}
	return c.Delivery == d.mode && c.Policy == d.policy && c.Incarnation == d.incarnation && c.Generation == d.generation && c.MaxMembers == r.maxMembers
}

func (r *room) controlLocked(c *conn, op, slot uint32, payload []byte) {
	if e := r.stage; e != nil {
		e.publish = append(e.publish, func() { c.enqueueControl(op, slot, payload) })
		return
	}
	c.enqueueControl(op, slot, payload)
}

func (r *room) retireLocked(c *conn, reason wire.RelayReason) {
	if e := r.stage; e != nil {
		purgeRetired(c)
		e.retired = append(e.retired, c)
		e.publish = append(e.publish, func() { c.finish(reason, true) })
		return
	}
	c.finish(reason, true)
}

func purgeRetired(c *conn) {
	c.mu.Lock()
	if c.deliveryQ != nil {
		c.discardDeliveryLocked()
	}
	c.mu.Unlock()
}

func (r *room) releaseSeatLocked(slot uint32, account string) {
	r.delivery.ledger.Revoke(slot)
	delete(r.seats, account)
	delete(r.muted, account)
}

func (r *room) restartHostLocked(c *conn, now time.Time) {
	// A replaced or reconnected host is another game process. It gets no authority simply by
	// presenting the same account. Even returning during grace needs the checkpoint/tail proof.
	r.host, r.phase, r.aloneSince = nil, phaseMigrating, time.Time{}
	r.epoch++
	r.changeGen++
	r.tried = make(map[uint32]bool)
	r.welcomeLocked(c)
	r.offerLocked(c, now)
}

func (r *room) actorLocked(c *conn) delivery.Actor {
	a := delivery.Actor{Slot: c.slot, Host: r.phase == phaseStable && r.host == c,
		Candidate: r.phase == phaseMigrating && r.candidate == c, Epoch: r.epoch,
		Seats: make([]delivery.Seat, 0, len(r.seats))}
	for account, slot := range r.seats {
		a.Seats = append(a.Seats, delivery.Seat{Slot: slot, Account: account, Online: r.members[slot] != nil})
	}
	return a
}

func (r *room) offerDeliveryLocked(c *conn) {
	out, err := r.delivery.ledger.Restore(r.actorLocked(c))
	if err == nil {
		checkpoint := false
		for _, o := range out {
			if o.Slot != c.slot {
				continue
			}
			if o.Message.Kind == wire.DeliveryCheckpoint && len(o.Message.Body) != 0 {
				checkpoint = true
			}
			if checkpoint && o.Message.Kind == wire.DeliveryReceipt && o.Message.Meta.Code == "caught_up" {
				r.delivery.offered, r.delivery.offeredCursor = true, o.Message.Meta.Cursor
			}
		}
	}
	if !r.delivery.offered {
		r.rejectLocked(c, "", "need_checkpoint")
		return
	}
	r.routeDeliveryLocked(out, true)
}

// The queue tag is not serialized or accepted as a client group. It lets demotion revoke the
// old role's pending checkpoint, private authority tail and intents without losing seat events.
const dlRoleQueue = "\x00authority"

func (r *room) rejectLocked(c *conn, request, code string) {
	r.deliverLocked([]delivery.Output{{Slot: c.slot, Message: wire.DeliveryMessage{Kind: wire.DeliveryReceipt, Meta: wire.DeliveryMeta{Request: request, Code: code}}}})
}

func (r *room) handleDelivery(c *conn, m wire.DeliveryMessage) wire.RelayReason {
	if r.delivery == nil || !r.matchesDelivery(c.claims) {
		return wire.RelayReasonProtocol
	}
	reason := wire.RelayReasonNone
	if !r.do(func(e *effects) {
		if r.closed || r.members[c.slot] != c || r.seats[c.account] != c.slot {
			reason = wire.RelayReasonReplaced
			return
		}
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			reason = wire.RelayReasonDisconnected
			return
		}
		e.readFence = true // early refusals are stateless but still sequenced against takeover
		a := r.actorLocked(c)
		if m.Meta.Epoch != a.Epoch || m.Meta.Generation != r.delivery.generation {
			r.rejectLocked(c, m.Meta.Request, "stale")
			return
		}
		if m.Meta.Group == dlRoleQueue {
			r.rejectLocked(c, m.Meta.Request, "rejected")
			return
		}
		if m.Kind == wire.DeliveryEvent && !a.Host || m.Kind == wire.DeliveryIntent && (a.Host || a.Candidate) ||
			(m.Kind == wire.DeliveryGroup || m.Kind == wire.DeliveryCheckpoint || m.Kind == wire.DeliveryRejectIntent) && !a.Host {
			r.rejectLocked(c, m.Meta.Request, "rejected")
			return
		}
		if !r.forwardable(m) {
			r.rejectLocked(c, m.Meta.Request, "too_big")
			return
		}
		switch m.Kind {
		case wire.DeliveryIntent, wire.DeliveryEvent, wire.DeliveryLatest, wire.DeliveryDelta, wire.DeliveryTransient:
			if r.server.config.DeliveryPolicies[r.delivery.policy][m.Meta.Msg]&(uint32(1)<<m.Kind) == 0 {
				r.rejectLocked(c, m.Meta.Request, "rejected")
				return
			}
			if r.phase != phaseStable {
				r.rejectLocked(c, m.Meta.Request, "not_ready")
				return
			}
		case wire.DeliveryReady:
			if !a.Candidate || !r.delivery.offered || m.Meta.Cursor != r.delivery.offeredCursor {
				r.rejectLocked(c, m.Meta.Request, "not_ready")
				return
			}
		case wire.DeliveryReceipt:
			reason = wire.RelayReasonProtocol
			return
		}
		out, err := r.handleBudgetedDelivery(a, m)
		if err != nil {
			code := "rejected"
			switch err {
			case errDeliveryBusy:
				code = "busy"
			case delivery.ErrCapacity:
				code = "capacity"
			}
			r.rejectLocked(c, m.Meta.Request, code)
			return
		}
		e.readFence = m.Kind == wire.DeliveryQuery
		e.changed = !e.readFence
		if m.Kind == wire.DeliveryGroup {
			// Purge only removed seats (keeping a retained seat's queued obligations). A writer
			// batch already handed off before the revocation is no longer retractable.
			for slot, member := range r.members {
				if !slices.Contains(m.Meta.Slots, slot) {
					member.revokeDelivery(m.Meta.Group)
				}
			}
		}
		if m.Kind == wire.DeliveryReady {
			// Stage the role grant before re-offering unresolved intents. The new
			// host must be able to decide them inside its first gameplay callback.
			r.hostReadyLocked(c, a.Epoch, e)
		}
		r.deliverLocked(out)
	}) {
		return wire.RelayReasonLobbyUnavailable
	}
	return reason
}

// Reserve room for the server-assigned sender, term, stream and cursor before admitting an
// opaque body. Otherwise a valid full-size upstream event could become an undeliverable debt
// when replay adds a cursor. Chunkable baselines use their separate assembly/room limit.
func (r *room) forwardable(m wire.DeliveryMessage) bool {
	limit := r.server.config.MaxPayloadBytes
	if m.Kind == wire.DeliveryLatest || m.Kind == wire.DeliveryCheckpoint {
		if len(m.Body) > r.server.config.SnapshotMaxBytes {
			return false
		}
		limit = max(limit, min(wire.DeliveryMaxAssembly, r.server.config.SnapshotMaxBytes+8192))
	}
	// For small bodies the DL1 metadata cap already bounds the whole downstream envelope.
	if len(m.Body)+4100 <= limit {
		return true
	}
	if m.Kind == wire.DeliveryIntent || m.Kind == wire.DeliveryEvent || m.Kind == wire.DeliveryLatest || m.Kind == wire.DeliveryDelta || m.Kind == wire.DeliveryCheckpoint || m.Kind == wire.DeliveryTransient {
		probe := m
		probe.Body = nil
		probe.Meta.From = ^uint32(0)
		probe.Meta.Epoch = ^uint64(0)
		probe.Meta.Generation = ^uint64(0)
		if m.Kind == wire.DeliveryEvent || m.Kind == wire.DeliveryCheckpoint {
			probe.Meta.Cursor = ^uint64(0)
			if probe.Meta.Stream == "" {
				probe.Meta.Stream = "authority"
			}
		}
		fits := func() bool {
			header, err := wire.EncodeDelivery(probe)
			return err == nil && len(header)+len(m.Body) <= limit
		}
		if !fits() {
			return false
		}
		if m.Kind == wire.DeliveryEvent {
			// Restore sends the same body on the reserved authority stream and puts
			// the original business stream in Code. Budget BOTH representations before commit.
			probe.Meta.Code, probe.Meta.Stream = m.Meta.Stream, "authority"
			return fits()
		}
		return true
	}
	return true
}

// encodeDeliveryFrames produces complete immutable RS frames. A fragmented baseline is handed
// to the peer queue as ONE logical message; no recipient sees an admitted prefix on overflow.
func encodeDeliveryFrames(kind uint8, payload []byte, cfg Config) ([][]byte, error) {
	parts := [][]byte{payload}
	op := wire.RelayOpDeliveryDown
	if len(payload) > cfg.MaxPayloadBytes {
		if kind != wire.DeliveryLatest && kind != wire.DeliveryCheckpoint {
			return nil, wire.ErrPacketTooBig
		}
		var err error
		parts, err = wire.SplitDelivery(payload, cfg.MaxPayloadBytes, min(wire.DeliveryMaxAssembly, cfg.SnapshotMaxBytes+8192))
		if err != nil {
			return nil, err
		}
		op = wire.RelayOpDeliveryChunkDown
	}
	frames := make([][]byte, 0, len(parts))
	for _, part := range parts {
		frame, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Payload: part}}, cfg.MaxPayloadBytes)
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
	}
	return frames, nil
}

// equalDeliveryMeta avoids boxing two metadata structs for every broadcast recipient.
// Compare all wire fields: the same body is not enough when progress, audience or role differs.
// TestDeliveryFanoutMetaFields checks each DeliveryMeta field independently, including new ones.
func equalDeliveryMeta(a, b *wire.DeliveryMeta) bool {
	return a.Cursor == b.Cursor && a.Target == b.Target && a.From == b.From &&
		a.Msg == b.Msg && a.Epoch == b.Epoch && a.Generation == b.Generation &&
		a.Version == b.Version && a.Base == b.Base && a.After == b.After && a.TTL == b.TTL &&
		a.Request == b.Request && a.Stream == b.Stream && a.Key == b.Key &&
		a.Group == b.Group && a.Code == b.Code && a.Ref == b.Ref &&
		(a.Slots == nil) == (b.Slots == nil) && slices.Equal(a.Slots, b.Slots)
}

// deliverLocked caches the last envelope in a fan-out; only identical metadata and the same
// immutable body share bytes. Distinct seat cursors are not accidentally broadcast as one cursor.
func (r *room) deliverLocked(out []delivery.Output) { r.routeDeliveryLocked(out, false) }

func (r *room) routeDeliveryLocked(out []delivery.Output, restoration bool) {
	type item struct {
		to      *conn
		message wire.DeliveryMessage
		encoded [][]byte
	}
	batch := make([]item, 0, len(out))
	var prev wire.DeliveryMessage
	var encoded [][]byte
	for _, o := range out {
		to := r.members[o.Slot]
		if o.Slot == 0 {
			to = r.host
		} // authority routing sentinel; never trust a client-supplied role
		if to == nil {
			continue
		}
		m := o.Message
		m.Meta.Epoch, m.Meta.Generation = r.epoch, r.delivery.generation
		sameBody := len(prev.Body) == len(m.Body) && (len(m.Body) == 0 || &prev.Body[0] == &m.Body[0])
		if encoded == nil || m.Kind != prev.Kind || !sameBody || !equalDeliveryMeta(&prev.Meta, &m.Meta) {
			p, err := wire.EncodeDelivery(m)
			if err != nil {
				r.stage.invalid = true
				return
			}
			encoded, err = encodeDeliveryFrames(m.Kind, p, r.server.config)
			if err != nil {
				r.stage.invalid = true
				return
			}
			prev = m
		}
		if restoration || o.Slot == 0 || (to == r.host && (m.Kind == wire.DeliveryIntent || m.Kind == wire.DeliveryNeedFull)) {
			m.Meta.Group = dlRoleQueue
		}
		batch = append(batch, item{to, m, encoded})
	}
	if len(batch) == 0 {
		return
	}
	r.stage.publish = append(r.stage.publish, func() {
		for _, i := range batch {
			if len(i.encoded) == 1 {
				i.to.enqueueDelivery(i.message, i.encoded[0])
			} else {
				i.to.enqueueDeliveryChunks(i.message, i.encoded)
			}
		}
	})
}
