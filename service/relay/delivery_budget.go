package relay

import (
	"errors"
	"math"
	"strconv"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// DefaultDeliveryRoomBytesPerSecond is the per-DL1-room budget for originating
// gameplay publications (RS bytes across recipients), with a one-second burst.
// It is independent of per-connection social ingress and per-writer queues.
const DefaultDeliveryRoomBytesPerSecond = 8 << 20

var errDeliveryBusy = errors.New("relay: insufficient DL1 room publication bandwidth")

// errDeliveryOversize：一笔发布的扇出报价超过房间一秒的额度。桶的容量就是一秒，等多久都凑不够，
// 所以这是确定的拒绝（回执 too_big），不能回 busy 让发布方一直重试。
var errDeliveryOversize = errors.New("relay: DL1 publication exceeds the room's one-second publication budget")

// deliveryRSBytes counts all outer headers, including the individual RS and
// fragment headers of chunked Latest. Admission need not copy or hash any body.
func deliveryRSBytes(size int64, maxPayload int) int64 {
	if size <= int64(maxPayload) {
		return size + wire.HeaderSize
	}
	span := int64(maxPayload) - wire.DeliveryChunkHeaderSize
	if span <= 0 {
		return math.MaxInt64
	}
	return size + (1+(size-1)/span)*(wire.HeaderSize+wire.DeliveryChunkHeaderSize)
}

// quoteDelivery runs under the room transaction against the SAME roster and
// ledger as Handle, not client-supplied group members. Strict event debts and
// cached full-state copies are prepaid even for offline or lagging readers.
// Resume or a later Applied can release these without any new publication.
func (r *room) quoteDelivery(a delivery.Actor, m wire.DeliveryMessage) (one, total int64, err error) {
	l, x := r.delivery.ledger, m.Meta
	probe := m
	probe.Body = nil
	probe.Meta.Epoch, probe.Meta.Generation = r.epoch, r.delivery.generation
	if m.Kind != wire.DeliveryEvent || x.From == 0 {
		probe.Meta.From = a.Slot
	}
	if m.Kind == wire.DeliveryEvent {
		probe.Meta.Cursor = 1 // account for each actual cursor width below
	}
	header, err := wire.EncodeDelivery(probe)
	if err != nil {
		return 0, 0, err
	}
	one = deliveryRSBytes(int64(len(header))+int64(len(m.Body)), r.server.config.MaxPayloadBytes)
	if one == math.MaxInt64 {
		return 0, 0, wire.ErrPacketTooBig
	}
	if !a.Host || m.Kind == wire.DeliveryIntent {
		return one, one, nil // a member's permitted publications only go to the ready host
	}
	group := l.Groups[x.Group]
	var scratch [20]byte
	for _, seat := range a.Seats {
		if seat.Slot == a.Slot || x.Target != 0 && x.Target != seat.Slot || x.Group != "" && !group[seat.Slot] {
			continue
		}
		if m.Kind == wire.DeliveryEvent {
			if reader := l.Readers[seat.Slot]; reader != nil {
				if lane := reader.Streams[x.Stream]; lane != nil {
					total += int64(len(strconv.AppendUint(scratch[:0], lane.High+1, 10)) - 1)
				}
			}
		} else if !seat.Online && m.Kind != wire.DeliveryLatest {
			continue
		}
		total += one
	}
	return one, total, nil
}

// Receipt/query, Applied, group/term changes, NeedFull, checkpoint and replay
// are not new gameplay fanouts. Their existing auth, queue and storage limits
// still apply. Actual net.Conn.Write bytes remain a separate writer metric;
// this bucket limits the bytes the sender is allowed to originate, not just
// those that survive a slow socket or Latest replacement.
func (r *room) handleBudgetedDelivery(a delivery.Actor, m wire.DeliveryMessage) ([]delivery.Output, error) {
	l := r.delivery.ledger
	switch m.Kind {
	case wire.DeliveryEvent, wire.DeliveryIntent, wire.DeliveryLatest, wire.DeliveryDelta, wire.DeliveryTransient:
	default:
		return l.Handle(a, m)
	}
	one, total, err := r.quoteDelivery(a, m)
	if err != nil {
		return nil, err
	}
	b := &r.delivery.budget
	if b.rate == 0 {
		*b = newBucket(r.server.config.DeliveryRoomBytesPerSecond)
	}
	b.ready(r.server.now(), 0)
	if float64(total) > b.tokens {
		// A retry of an existing strict ID must receive its original verdict
		// (or rejection on payload mismatch), not a fictitious new refusal.
		// Query is read-only; Handle still validates the authenticated digest.
		if m.Meta.Request != "" && (m.Kind == wire.DeliveryEvent || m.Kind == wire.DeliveryIntent) {
			q := wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: m.Meta.Request, Epoch: a.Epoch, Generation: r.delivery.generation}}
			if out, err := l.Handle(a, q); err == nil && len(out) == 1 && out[0].Message.Kind == wire.DeliveryReceipt {
				switch out[0].Message.Meta.Code {
				case "admitted", "committed", "rejected":
					return l.Handle(a, m)
				}
			}
		}
		if float64(total) > b.rate {
			return nil, errDeliveryOversize
		}
		return nil, errDeliveryBusy
	}
	tail := l.Tail
	out, err := l.Handle(a, m)
	if err != nil {
		return nil, err
	}
	if m.Kind == wire.DeliveryEvent {
		if l.Tail != tail { // dedup only returns the stored receipt
			b.tokens -= float64(total)
		}
	} else {
		// Delta/transient/intent: only actual gameplay outputs, not receipts.
		var charge int64
		for _, o := range out {
			if o.Message.Kind == m.Kind {
				charge += one
			}
		}
		if m.Kind == wire.DeliveryLatest && charge < total {
			// A full value can fan out after an Applied or reconnect. The
			// common all-live path needs no lookup. For deferred delivery use
			// the ledger's actually frozen targets (a same-version repair can
			// retain a smaller domain than today's roster), not replay outputs.
			charge = total
			for _, state := range l.States {
				x, want := state.Message.Meta, m.Meta
				if !state.Uplink && x.From == a.Slot && x.Msg == want.Msg && x.Key == want.Key && x.Stream == want.Stream && x.Group == want.Group && x.Target == want.Target {
					charge = one * int64(len(state.Targets))
					break
				}
			}
		}
		b.tokens -= float64(charge)
	}
	return out, nil
}
