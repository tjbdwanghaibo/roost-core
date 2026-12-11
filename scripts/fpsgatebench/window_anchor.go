package main

import (
	"errors"
	"os"
	"path/filepath"
)

// A single completed physics step. SourceNS is the exact on-wire wall stamp;
// SourceMonoNS is the elapsed monotonic time in that world, never a wall value.
// Only a constant number of anchors per world are retained.
type windowAnchor struct {
	Room         int    `json:"room"`
	Tick         uint64 `json:"tick"`
	SourceNS     int64  `json:"sourceNS"`
	SourceMonoNS int64  `json:"sourceMonoNS"`
	OriginTick   uint64 `json:"originTick"`
	OriginUnixNS int64  `json:"originUnixNS"`
}

func (s *ownerSim) phaseAnchor(f ownerTick) windowAnchor {
	return windowAnchor{s.cfg.roomIndex + 1, f.Tick, f.SampleNS, f.SourceMonoNS, s.clockStartTick, s.clockStart.UnixNano()}
}

// Called only by the existing report loop, after the external players have
// all received their baselines and before the runner has published any window.
// Disk I/O never holds the simulation lock.
func offerWindowAnchors(cfg benchConfig, meters []*ownerSim) (bool, error) {
	if _, err := os.Stat(filepath.Join(cfg.Dir, "phase-request.json")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	anchors := make([]windowAnchor, 0, len(meters))
	for _, s := range meters {
		s.mu.Lock()
		a := s.beforeEdge
		s.mu.Unlock()
		if a.SourceNS <= 0 || a.SourceMonoNS <= 0 || a.Tick <= a.OriginTick {
			return false, nil
		}
		anchors = append(anchors, a)
	}
	return true, cfg.Publish("phase-anchors.json", anchors)
}
