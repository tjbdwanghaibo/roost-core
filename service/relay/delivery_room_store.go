package relay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// Live sockets, former candidate readiness and the legacy opaque Snapshot deliberately do not
// survive takeover. A restored room ALWAYS starts frozen, in a new host term. Durable identity is
// independent of the reusable lobby room number, generation, host term and connection lifetime.
type durableRoom struct {
	Schema                                  int
	Room, Incarnation, Policy, PolicyDigest string
	Generation, Epoch, HostEpoch, Seq       uint64
	LeaveSeq                                uint64 `json:",omitempty"`
	HostAccount                             string
	HostSlot, NextSlot                      uint32
	MaxMembers                              int
	Phase                                   phase
	Seats                                   map[string]uint32
	Kicked, Muted                           map[string]bool
	Successors                              []uint32
}

func (r *room) encodeDurableLocked() ([]byte, error) {
	d := r.delivery
	ledger, err := d.ledger.MarshalBinary()
	if err != nil {
		return nil, err
	}
	meta, err := json.Marshal(durableRoom{Schema: 1, Room: r.id, Incarnation: d.incarnation, Policy: d.policy,
		PolicyDigest: d.policyDigest, Generation: d.generation,
		Epoch: r.epoch, HostEpoch: r.hostEpoch, Seq: r.seq, LeaveSeq: r.leaveSeq, HostAccount: r.hostAccount, HostSlot: r.hostSlot,
		NextSlot: r.nextSlot, MaxMembers: r.maxMembers, Phase: r.phase, Seats: r.seats, Kicked: r.kicked, Muted: r.muted,
		Successors: r.successors})
	if err != nil {
		return nil, err
	}
	// Prefix the small metadata block, then append the opaque ledger bytes directly. A large
	// checkpoint is not base64-encoded a second time by the outer snapshot.
	if len(meta)+len(ledger)+4 > delivery.MaxStoreDataBytes {
		return nil, delivery.ErrStoreCapacity
	}
	data := make([]byte, 4, 4+len(meta)+len(ledger))
	binary.BigEndian.PutUint32(data, uint32(len(meta)))
	data = append(data, meta...)
	return append(data, ledger...), nil
}

func (r *room) decodeDurable(data []byte) error {
	d := r.delivery
	var i durableRoom
	if len(data) < 5 || len(data) > delivery.MaxStoreDataBytes {
		return delivery.ErrStoreCorrupt
	}
	n := int(binary.BigEndian.Uint32(data))
	if n <= 0 || n >= len(data)-4 {
		return delivery.ErrStoreCorrupt
	}
	meta, ledger := data[4:4+n], data[4+n:]
	if json.Unmarshal(meta, &i) != nil ||
		i.Schema != 1 || i.Room != r.id || i.Incarnation != d.incarnation || i.Policy != d.policy ||
		i.PolicyDigest != d.policyDigest || i.Generation == 0 || i.Generation > d.generation ||
		i.NextSlot < 2 || i.Seq == 0 || i.Seq == math.MaxUint64 || i.LeaveSeq > i.Seq || i.HostEpoch > i.Epoch || i.Epoch == math.MaxUint64 ||
		i.MaxMembers != r.maxMembers || i.HostAccount == "" || i.HostSlot == 0 || i.HostSlot >= i.NextSlot ||
		i.Phase > phaseMigrating || (i.Phase == phaseStable && (i.Seats[i.HostAccount] != i.HostSlot || i.Epoch != i.HostEpoch)) ||
		len(i.Seats) == 0 || len(i.Seats) > r.maxMembers || i.Kicked == nil || i.Muted == nil {
		return delivery.ErrStoreCorrupt
	}
	seen := make(map[uint32]bool, len(i.Seats))
	for account, slot := range i.Seats {
		if account == "" || slot == 0 || slot >= i.NextSlot || i.Kicked[account] || seen[slot] {
			return delivery.ErrStoreCorrupt
		}
		seen[slot] = true
	}
	if err := d.ledger.UnmarshalBinaryForRoom(ledger, i.Seats, i.NextSlot, i.Epoch); err != nil {
		return err
	}
	r.seats, r.kicked, r.muted, r.nextSlot, r.successors = i.Seats, i.Kicked, i.Muted, i.NextSlot, i.Successors
	r.hostAccount, r.hostSlot, r.hostEpoch, r.seq, r.leaveSeq = i.HostAccount, i.HostSlot, i.HostEpoch, i.Seq, i.LeaveSeq
	r.epoch, r.phase, r.tried = i.Epoch+1, phaseMigrating, make(map[uint32]bool)
	return nil
}

func (s *Server) admitDelivery(claims token.Claims, c *conn, fence admissionFence) (*room, wire.RelayReason) {
	for {
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			return nil, wire.RelayReasonShutdown
		}
		if r := s.rooms[claims.Room]; r != nil {
			s.mu.Unlock()
			return r, r.join(claims, c, s.now(), fence)
		}
		if pending := s.opening[claims.Room]; pending != nil {
			s.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-s.stopped.Done():
				return nil, wire.RelayReasonShutdown
			}
		}
		if fence.room != nil || s.now().Before(s.closed[claims.Room]) || (claims.Generation == 1 && claims.Role != token.RoleHost) || !s.supportsDelivery(claims) || !s.supportsFrame(claims) {
			s.mu.Unlock()
			return nil, wire.RelayReasonRoomNotFound
		}
		opening := make(chan struct{})
		s.opening[claims.Room] = opening
		s.mu.Unlock()
		d := &roomDelivery{mode: claims.Delivery, policy: claims.Policy, policyDigest: delivery.PolicyDigest(s.config.DeliveryPolicies[claims.Policy]), incarnation: claims.Incarnation, generation: claims.Generation, ledger: delivery.NewLedger()}
		r := &room{server: s, delivery: d, id: claims.Room, maxMembers: claims.MaxMembers, members: make(map[uint32]*conn), seats: make(map[string]uint32),
			kicked: make(map[string]bool), muted: make(map[string]bool)}
		if claims.FramePolicy != "" {
			r.clock = newFrameClock(s.frameRules[claims.FramePolicy], time.Now())
		}
		// Even a timer expiring during the first store call cannot race publication.
		d.tx.Lock()
		e := effects{}
		reason := r.openDelivery(claims, c, &e)
		s.mu.Lock()
		if s.stopping {
			reason = wire.RelayReasonShutdown
		}
		if reason == wire.RelayReasonNone {
			s.rooms[claims.Room] = r
		}
		delete(s.opening, claims.Room)
		close(opening)
		s.mu.Unlock()
		if reason == wire.RelayReasonNone {
			for _, fn := range e.publish {
				fn()
			}
			if r.clock != nil {
				r.mu.Lock()
				r.armFrameClockLocked()
				r.mu.Unlock()
			}
		} else {
			r.mu.Lock()
			r.closed = true
			r.stopTimerLocked()
			r.mu.Unlock()
		}
		d.tx.Unlock()
		if reason == wire.RelayReasonNone {
			r.emit(e.reports)
			return r, reason
		}
		return nil, reason
	}
}

func (r *room) openDelivery(claims token.Claims, c *conn, e *effects) wire.RelayReason {
	d := r.delivery
	var rec delivery.Record
	if d.mode == "recoverable" {
		ctx, cancel := context.WithTimeout(r.server.stopped, r.server.config.AdmitTimeout)
		var err error
		rec, err = r.server.config.DeliveryStore.Acquire(ctx, d.incarnation, d.generation, r.server.config.DeliveryBootID, d.generation == 1)
		cancel()
		if err != nil || rec.Generation != d.generation {
			if errors.Is(err, delivery.ErrStoreEnded) || errors.Is(err, delivery.ErrStoreNotFound) {
				return wire.RelayReasonRoomNotFound
			}
			return wire.RelayReasonLobbyUnavailable
		}
		d.revision = rec.Revision
	}
	r.stage = e
	defer func() { r.stage = nil }()
	if d.generation > 1 || len(rec.Data) > 0 || rec.Revision > 0 {
		if rec.Revision == 0 || r.decodeDurable(rec.Data) != nil {
			return wire.RelayReasonLobbyRejected
		}
		slot := r.seats[c.account]
		if r.kicked[c.account] || slot == 0 {
			return wire.RelayReasonLobbyRejected
		}
		r.members[slot], c.slot = c, slot
		r.welcomeLocked(c)
		r.offerLocked(c, r.server.now())
		// A higher lease alone is not proof of recoverability. No Welcome/offer, heartbeat,
		// replacement authority or new initial image when the durable checkpoint is missing.
		if !d.offered && !d.restoring {
			return wire.RelayReasonLobbyRejected
		}
	} else {
		if claims.Role != token.RoleHost {
			return wire.RelayReasonLobbyRejected
		}
		r.hostAccount, r.hostSlot, r.host, r.aloneSince = c.account, firstSlot, c, r.server.now()
		r.seats[c.account], r.members[firstSlot], r.nextSlot, c.slot = firstSlot, c, firstSlot+1, firstSlot
		c.setIdleLimit(r.server.config.HostIdleTimeout)
		r.welcomeLocked(c)
	}
	e.report(r.reportLocked(EventHeartbeat))
	if !r.commitEffects(e, false) {
		return wire.RelayReasonLobbyUnavailable
	}
	return wire.RelayReasonNone
}

// Called with the per-room transaction gate, but NOT room.mu. Every observable DL1 receipt or
// durable membership change goes through the fenced store, including query/replay on an old relay.
func (r *room) commitEffects(e *effects, closed bool) bool {
	d := r.delivery
	if e.invalid {
		return false
	}
	if d.mode != "recoverable" || (!e.changed && len(e.publish) == 0 && len(e.reports) == 0) {
		return true
	}
	if closed && (e.shutdown || r.server.stopped.Err() != nil) {
		// Stopping one relay is not ending a recoverable game. Leave the last complete image for
		// a higher-generation writer; do not publish room.closed and destroy its lobby route.
		e.reports = []Report{r.routeLostReport()}
		return true
	}
	ctx, cancel := context.WithTimeout(r.server.stopped, r.server.config.AdmitTimeout)
	defer cancel()
	s := r.server.config.DeliveryStore
	owner := r.server.config.DeliveryBootID
	if e.readFence && !closed && !e.changed {
		// Same-owner Acquire(false) reads the leader; it does not increment the revision or
		// append an entire snapshot. Refuse even read replies from fenced or diverged writers.
		rec, err := s.Acquire(ctx, d.incarnation, d.generation, owner, false)
		return err == nil && rec.Generation == d.generation && rec.Revision == d.revision
	}
	if closed {
		return s.End(ctx, d.incarnation, d.generation, d.revision, owner) == nil
	}
	// tx excludes every mutation (including membership and report counters). Serializing here
	// avoids holding room.mu across the potentially large image or the network round trip.
	data, err := r.encodeDurableLocked()
	if err != nil {
		return false
	}
	started := time.Now()
	revision, err := s.Save(ctx, d.incarnation, d.generation, d.revision, owner, data)
	confirmed := err == nil && revision == d.revision+1
	r.server.dlMetrics.saved(time.Since(started), len(data), confirmed)
	if !confirmed {
		return false
	}
	d.revision = revision
	return true
}

// The lobby treats ONLY this identity-fenced shutdown report as route loss for recoverable rooms.
// Never copy speculative host/seat state or business receipts into a loss notification.
func (r *room) routeLostReport() Report {
	r.seq++
	return Report{Type: EventClosed, Room: r.id, Relay: r.server.config.Instance, Seq: r.seq, Reason: wire.RelayReasonShutdown.String(),
		Incarnation: r.delivery.incarnation, Generation: r.delivery.generation, BootID: r.server.config.DeliveryBootID}
}

func (r *room) doDelivery(fn func(*effects)) bool {
	d := r.delivery
	d.tx.Lock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		d.tx.Unlock()
		return false
	}
	var e effects
	r.stage = &e
	fn(&e)
	r.stage = nil
	closed := r.closed
	r.mu.Unlock()
	ok := r.commitEffects(&e, closed)
	if ok {
		for _, publish := range e.publish {
			publish()
		}
	} else {
		// Unknown outcome is never rolled back or rebased in memory. Stop this authority;
		// suppress every staged output/report. A new generation can recover the actual image.
		r.mu.Lock()
		r.closed = true
		r.stopTimerLocked()
		if r.clock != nil {
			r.clock.stop()
		}
		for _, member := range r.members {
			e.retired = append(e.retired, member)
		}
		clear(r.members)
		r.host, r.candidate = nil, nil
		r.mu.Unlock()
		for _, c := range e.retired {
			c.finish(wire.RelayReasonLobbyUnavailable, true)
		}
		e.reports = nil
		if d.mode == "recoverable" {
			e.reports = []Report{r.routeLostReport()}
		} else {
			e.reports = []Report{r.reportLocked(EventClosed)}
		}
		closed = true
	}
	d.tx.Unlock()
	if closed {
		r.server.forgetRoom(r)
	}
	r.emit(e.reports)
	return ok
}
