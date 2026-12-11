package fpsroom

import (
	"context"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// An explicit start gate can depend on welcomes. Admit here even though there
// is not yet a simulation clock; never advance the world before Start.
func (s *Server) awaitWorldStart(ctx context.Context) bool {
	for s.cfg.Start != nil {
		select {
		case <-ctx.Done():
			return false
		case <-s.cfg.Start:
			return true
		case j := <-s.joins:
			s.admit(j)
		}
	}
	return ctx.Err() == nil
}

// One physical tick: admit pending requests, advance the authoritative world,
// then observe and publish its immutable result. No phase waits for a client.
func (s *Server) onWorldTick(tick uint64, _ time.Time) error {
	var frame worldFrame
	s.processJoins()
	if err := s.advanceWorld(tick, &frame); err != nil {
		return err
	}
	return s.finishWorldTick(&frame)
}

// Only the owner receives joins while running. Snapshot the count, not the
// queue contents: FIFO; new arrivals cannot grow this round's budget.
func (s *Server) processJoins() {
	for n := len(s.joins); n > 0; n-- {
		s.admit(<-s.joins)
	}
}

type worldFrame struct {
	snap   fpsarena.Snapshot
	source time.Time
}

func (s *Server) advanceWorld(tick uint64, f *worldFrame) error {
	s.drain()
	if before := s.cfg.BeforeStep; before != nil {
		before(tick, s.world)
	}
	f.source = time.Now()
	f.snap = s.world.Step()
	if f.snap.Tick != tick {
		return fmt.Errorf("fpsroom: expected tick %d, got %d", tick, f.snap.Tick)
	}
	return nil
}

func (s *Server) finishWorldTick(f *worldFrame) error {
	snap := f.snap
	if observe := s.cfg.OnSnapshot; observe != nil {
		observe(snap)
	}
	var idx *fpsrep.Index
	if snap.Tick%2 == 0 {
		var err error
		idx, err = fpsrep.Build(snap)
		if err != nil {
			return err
		}
	}
	s.publish(snap.Events, f.source.UnixNano(), idx)
	return nil
}
