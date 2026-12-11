package fpsroom

import (
	"context"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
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
func (s *Server) onWorldTick(tick uint64, due time.Time) error {
	var frame worldFrame
	if s.cfg.Telemetry != nil {
		frame.began = time.Now()
	}
	s.processJoins()
	if err := s.advanceWorld(tick, &frame); err != nil {
		return err
	}
	return s.finishWorldTick(due, &frame)
}

// Only the owner receives joins while running. Snapshot the count, not the
// queue contents: FIFO; new arrivals cannot grow this round's budget.
func (s *Server) processJoins() {
	for n := len(s.joins); n > 0; n-- {
		s.admit(<-s.joins)
	}
}

type worldFrame struct {
	mapAtTick     *navmanager.Snapshot
	snap          fpsarena.Snapshot
	shots         []fpsarena.ExecutedShot
	began, source time.Time
	stepTime      time.Duration
}

func (s *Server) advanceWorld(tick uint64, f *worldFrame) error {
	h := s.cfg.Navigation
	if h != nil {
		f.mapAtTick = h.Manager.Pin()
		if h.RequireWalkSurface && f.mapAtTick != s.walkPin {
			if err := s.world.SetImportedWalkMesh(f.mapAtTick.Mesh()); err != nil {
				return fmt.Errorf("fpsroom: tick %d walk surface revision %d: %w", tick, f.mapAtTick.Revision(), err)
			}
			s.walkPin = f.mapAtTick
		}
	}
	graphics := s.drain()
	if h != nil && h.Before != nil {
		h.Before(tick, s.world, f.mapAtTick)
	}
	if before := s.cfg.BeforeStep; before != nil {
		before(tick, s.world)
	}
	f.source = time.Now() // same pre-Step instant for wire and owner measurements
	m := s.cfg.Telemetry
	if graphics || m != nil && m.Observe != nil {
		f.snap, f.shots = s.world.StepWithShots()
	} else {
		f.snap = s.world.Step()
	}
	if m != nil {
		f.stepTime = time.Since(f.source)
	}
	if f.snap.Tick != tick {
		return fmt.Errorf("fpsroom: expected tick %d, got %d", tick, f.snap.Tick)
	}
	return nil
}

func (s *Server) finishWorldTick(due time.Time, f *worldFrame) error {
	snap := f.snap
	if h := s.cfg.Navigation; h != nil && h.After != nil {
		h.After(snap, f.mapAtTick)
	}
	if observe := s.cfg.OnSnapshot; observe != nil {
		observe(snap)
	}
	m := s.cfg.Telemetry
	if m != nil && m.Observe != nil {
		m.Observe(snap, f.shots)
	}
	var idx *fpsrep.Index
	if snap.Tick%2 == 0 {
		var err error
		idx, err = fpsrep.Build(snap)
		if err != nil {
			return err
		}
	}
	s.publishStep(snap.Events, f.source.UnixNano(), idx, f.shots, snap.Entities)
	if m != nil && m.EndStep != nil {
		end := time.Now()
		m.EndStep(TickTiming{Tick: snap.Tick, End: end, Source: f.source, Work: end.Sub(f.began), WorldStep: f.stepTime, StartLate: max(time.Duration(0), f.began.Sub(due))})
	}
	return nil
}
