package relay

import (
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// canReplay(base) means EVERY cut base+1...head is present, including empty cuts.
func (f *frameClock) canReplay(base uint64) bool {
	return base <= f.head && f.head-base <= frameHistory
}

func (r *room) frameSyncLocked(c *conn, timeline, cursor uint64, now time.Time) {
	f := r.clock
	if !c.fc.syncOps.take(now, 1) || !f.syncOps.take(now, 1) {
		rejectFrame(c, frameSync, wire.RelayRejectTooSoon, cursor)
		return
	}
	cold := timeline == 0 && cursor == 0
	if !cold && timeline != f.timeline {
		rejectFrame(c, frameSync, wire.RelayRejectStaleEpoch, cursor)
		return
	}
	if cursor > f.head {
		rejectFrame(c, frameSync, wire.RelayRejectStaleSeq, cursor)
		return
	}
	c.fc.wanted = true
	base, key := cursor, []byte(nil)
	if f.key != nil && f.canReplay(f.keyAt) {
		// 即使自报游标较新，也可能在断线期间漏收对旧帧的修正。冷、热订阅都优先用可重放的最新全量。
		base, key = f.keyAt, f.key
	} else if f.needsKey || !f.canReplay(base) {
		// Begin 暴露当前边界，尤其让新/重连房主即便没有恢复基线也能发布自己的全量。
		// Rejected 而不是一条假装从 head 开始的直播；该席等候下一份可用全量或显式重试。
		r.waitForFrameKeyLocked(c)
		return
	}
	r.sendFrameReplayLocked(c, base, key, now)
}

// 整段先核对全房扇出额度，再按 Begin、Key（若有）、逐条 Cut 的顺序加入同一可靠 FIFO。
// 房锁保证最后一条重放和下一条直播之间没有孔。队列含在途写，放不下就断开，不能跳帧继续。
func (r *room) sendFrameReplayLocked(c *conn, base uint64, key []byte, now time.Time) {
	f := r.clock
	size := wire.HeaderSize + 21 + len(key)
	for n := base + 1; n <= f.head; n++ {
		size += len(f.history[n%frameHistory])
	}
	if r.delivery != nil {
		frames := 1 + int(f.head-base)
		if key != nil {
			frames++
		}
		maxFrames, maxBytes := c.frameDLLimits()
		if frames > maxFrames || size > maxBytes {
			r.waitForFrameKeyLocked(c)
			return
		}
	}
	if !f.replay.take(now, size) {
		rejectFrame(c, frameSync, wire.RelayRejectTooSoon, base)
		return
	}
	c.fc.live = false
	if !c.enqueueClock(frameRS(frameBegin, encodeFrameBegin(f.timeline, base, f.rules.hz, f.lastSeq[c.slot]+1))) {
		return
	}
	if key != nil && !c.enqueueClock(key) {
		return
	}
	for n := base + 1; n <= f.head; n++ {
		if !c.enqueueClock(f.history[n%frameHistory]) {
			return
		}
	}
	c.fc.live = true
}

func (r *room) frameCheckpointLocked(c *conn, timeline, k uint64, payload []byte, now time.Time) {
	f := r.clock
	if timeline != f.timeline {
		rejectFrame(c, frameCheckpoint, wire.RelayRejectStaleEpoch, k)
		return
	}
	if r.phase != phaseStable || r.host != c {
		rejectFrame(c, frameCheckpoint, wire.RelayRejectNotHost, k)
		return
	}
	live := 0
	for _, m := range r.members {
		if m.fc.live {
			live++
		}
	}
	// Include the retained copy plus all live deliveries. A waiting seat's Key + tail is
	// separately charged as replay. A Key by itself can never resurrect a missing tail.
	size := wire.HeaderSize + len(payload)
	var code wire.RelayRejectCode
	switch {
	case len(payload)-16 > min(frameKeyBytes, r.server.config.SnapshotMaxBytes) || size > frameAuxBPS/(live+1):
		code = wire.RelayRejectTooBig
	case !f.canReplay(k) || (f.key != nil && k <= f.keyAt):
		code = wire.RelayRejectStaleSeq
	case f.key != nil && now.Sub(f.keyTime) < r.server.config.SnapshotMinInterval:
		code = wire.RelayRejectTooSoon
	case !f.keys.take(now, size*(live+1)):
		code = wire.RelayRejectTooSoon
	}
	if code != 0 {
		rejectFrame(c, frameCheckpoint, code, k)
		return
	}
	f.needsKey = false
	f.key, f.keyAt, f.keyTime = frameRS(frameKey, payload), k, now
	for _, m := range r.members {
		if m.fc.live {
			// 直播席本地已有 K+1..head。Key 是修正 K，不是清掉已收尾部并跳到 head。
			m.fc.live = m.enqueueClock(f.key)
		} else if m.fc.wanted {
			r.sendFrameReplayLocked(m, k, f.key, now)
		}
	}
}
