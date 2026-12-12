package relay

import (
	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// Session + FC1 only. A separate ordered FC lane consumes the NON-reserved DL queue allowance,
// never hides a strict/control packet behind a full FC replay, and never coalesces a Cut. The
// writer gives the original DL FIFO and recovery-page callback first refusal before EVERY FC RS.
func (c *conn) frameDLLimits() (frames, bytes int) {
	cfg := c.server.config
	return min(256, max(1, cfg.SendQueueFrames/8)), min(1<<20, max(1, cfg.SendQueueBytes/8))
}
func (c *conn) enqueueClock(data []byte) bool {
	if c.claims.Delivery == "" {
		return c.enqueueFrame(data, deliveryControl)
	}
	c.mu.Lock()
	for {
		if c.closing || c.deliveryQ == nil || c.fc == nil || c.fc.dlSlow || c.fc.charge.room == nil {
			c.mu.Unlock()
			return false
		}
		frames, size := c.frameDLLimits()
		ownFull := c.fc.dlUsed.frames >= frames || len(data) > size-c.fc.dlUsed.bytes || !c.fitsDeliveryLocked(deliveryLossy, 1, len(data))
		if !ownFull && c.reserveFrameQueueLocked(len(data)) {
			break
		}
		if !ownFull {
			// 全房额度满而自己放得下：占得更多的同房连接先让位（见 evictLargerFrameQueueHolder）。
			c.mu.Unlock()
			evicted := c.evictLargerFrameQueueHolder()
			c.mu.Lock()
			if evicted {
				continue
			}
			if c.closing || c.fc == nil || c.fc.dlSlow {
				c.mu.Unlock()
				return false
			}
		}
		// Stop the FC stream, not its DL1 writer. Already admitted strict obligations,
		// recovery callbacks and control packets still precede the explicit disconnect.
		c.retireFrameLaneLocked()
		c.mu.Unlock()
		c.signal()
		return false
	}
	c.fc.dlPending = append(c.fc.dlPending, data)
	c.fc.dlUsed.frames++
	c.fc.dlUsed.bytes += len(data)
	c.chargeDeliveryLocked(deliveryLossy, 1, len(data))
	c.mu.Unlock()
	c.signal()
	return true
}
func (c *conn) retireFrameLaneLocked() {
	if !c.fc.dlSlow {
		c.server.dlMetrics.slowConsumers.Add(1)
		c.fc.dlSlow = true
	}
	c.discardFrameDLLocked()
}
func (c *conn) takeFrameDLLocked() (batch [][]byte, used deliveryUsage, charge frameQueueCharge) {
	f := c.fc
	if len(f.dlPending) == 0 {
		return
	}
	data := f.dlPending[0]
	f.dlPending[0] = nil
	f.dlPending = f.dlPending[1:]
	charge = frameQueueCharge{room: f.charge.room, frames: 1, bytes: len(data)}
	f.charge.frames--
	f.charge.bytes -= len(data)
	used.add(deliveryLossy, 1, len(data))
	c.deliveryQ.writingBytes = len(data)
	return [][]byte{data}, used, charge
}
func (c *conn) discardFrameDLLocked() {
	if c.fc == nil || c.deliveryQ == nil || len(c.fc.dlPending) == 0 {
		return
	}
	q := c.detachFrameChargeLocked()
	c.fc.dlPending = nil
	c.fc.dlUsed.frames -= q.frames
	c.fc.dlUsed.bytes -= q.bytes
	c.chargeDeliveryLocked(deliveryLossy, -q.frames, -q.bytes)
	q.release()
}

// All calls happen under a DL transaction. A missed/no-longer-authorized candidate can never
// arm this clock. Non-DL rooms keep their ordinary host handoff semantics.
func (r *room) pauseFrameForRecoveryLocked() {
	f := r.clock
	if f == nil || r.delivery == nil {
		return
	}
	if f.timer != nil {
		f.timer.Stop()
	}
	for _, item := range f.pending {
		if c := r.members[item.slot]; c != nil {
			seq := item.seq
			r.stage.publish = append(r.stage.publish, func() { rejectFrame(c, frameInput, wire.RelayRejectStaleEpoch, uint64(seq)) })
		}
	}
	clear(f.pending)
	f.pending = f.pending[:0]
	f.pendingSize = 0
	clear(f.pendingSeats)
	clear(f.history[:])
	f.key = nil
	for _, c := range r.members {
		c.fc.live = false
		c.mu.Lock()
		lostBegin := false
		for _, data := range c.fc.dlPending {
			if h, err := wire.ParseRelayHeader(data, len(data)); err == nil && h.MsgID == frameBegin {
				lostBegin = true
				break
			}
		}
		c.discardFrameDLLocked() // in-flight precedes role/recovery; no queued old cut may follow it
		c.mu.Unlock()
		if lostBegin {
			// A role change may have retracted an unwritten first Begin. Complete any
			// outstanding Sync handshake without treating it as a restore or role grant.
			r.stage.publish = append(r.stage.publish, func() { rejectFrame(c, frameSync, wire.RelayRejectTooSoon, 0) })
		}
	}
}

func (r *room) beginRecoveredFrameTermLocked() {
	f := r.clock
	f.needsKey = true
	for _, c := range r.members {
		if !c.fc.wanted {
			continue
		}
		c.fc.live = false
		// HostChanged and DL restore proof are published through the DL transaction first. FC
		// gets a fresh namespace; frame 0 is NOT evidence the old world survived the handoff.
		data := frameRS(frameBegin, encodeFrameBegin(f.timeline, 0, f.rules.hz, 1))
		// Revoke before staging any new-role writes; an already committed write
		// finishes on this sole writer before it can take HostChanged.
		c.mu.Lock()
		c.discardFrameDLLocked()
		c.mu.Unlock()
		r.stage.publish = append(r.stage.publish, func() {
			c.enqueueClock(data)
			rejectFrame(c, frameSync, wire.RelayRejectStaleSeq, 0)
		})
	}
	r.armFrameClockLocked()
}
func (r *room) waitForFrameKeyLocked(c *conn) {
	f := r.clock
	c.fc.live = false
	c.enqueueClock(frameRS(frameBegin, encodeFrameBegin(f.timeline, f.head, f.rules.hz, f.lastSeq[c.slot]+1)))
	rejectFrame(c, frameSync, wire.RelayRejectStaleSeq, f.head)
}
