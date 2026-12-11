package main

import (
	"sync"
	"time"
)

// Integrate measured wall intervals where both rooms are inside the real node.Push call.
// A peak includes attempts that may be refused; it is not transport-slot occupancy.
type roomPushOverlap struct {
	mu              sync.Mutex
	rooms           [2]int
	last            int64
	overlapNS       int64
	peak, mixedPeak int
}

func (g *roomPushOverlap) update(now, start, end int64, i, delta int) {
	if start > 0 && g.last > 0 && g.rooms[0] > 0 && g.rooms[1] > 0 {
		g.overlapNS += max(int64(0), min(now, end)-max(g.last, start))
	}
	if g.last < end && now > start && g.last != 0 && start > 0 {
		g.peaks()
	}
	g.rooms[i] += delta
	if start > 0 && now >= start && now < end {
		g.peaks()
	}
	g.last = now
}
func (g *roomPushOverlap) peaks() {
	total := g.rooms[0] + g.rooms[1]
	g.peak = max(g.peak, total)
	if g.rooms[0] > 0 && g.rooms[1] > 0 {
		g.mixedPeak = max(g.mixedPeak, total)
	}
}
func (g *roomPushOverlap) change(cfg benchConfig, i, delta int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, e := cfg.Window()
	g.update(time.Now().UnixNano(), s, e, i, delta)
}
func (g *roomPushOverlap) snapshot(cfg benchConfig) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, e := cfg.Window()
	g.update(time.Now().UnixNano(), s, e, 0, 0)
	return map[string]any{"startNS": s, "endNS": e, "bothRoomsInsidePushNS": g.overlapNS, "peakTotalInWindow": g.peak, "peakWhenBothActive": g.mixedPeak, "method": "Actual outer node.Push attempts in [start,end); measured simultaneous work, not synchronized source ticks or necessarily admitted RPCs."}
}
