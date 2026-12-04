//go:build worldtbsperf

package main

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

type stageValue struct {
	Count uint64 `json:"count"`
	SumNS uint64 `json:"sum_ns"`
}
type stageReport struct {
	Begin       stageValue `json:"begin"`
	SealEffects stageValue `json:"seal_effects"`
	Commit      stageValue `json:"commit"`
}
type stageCounter struct{ count, ns atomic.Uint64 }

func (s *stageCounter) add(start time.Time) {
	s.ns.Add(uint64(time.Since(start).Nanoseconds()))
	s.count.Add(1)
}
func (s *stageCounter) read() stageValue {
	return stageValue{Count: s.count.Load(), SumNS: s.ns.Load()}
}

type storeBinding struct {
	store               *worldtbs.MemoryStore
	begin, seal, commit stageCounter
}

// holder switches only after every previous Wait and external Check has returned.
// Atomic publication also makes its forwarding pointer race-safe. It deliberately
// forwards Finish and proof sealing as well as SnapshotStore collection.
// Trace clocks and atomic counters are entirely bypassed in the normal path.
type holder struct {
	current atomic.Pointer[storeBinding]
	trace   bool
}

func (h *holder) bind(store *worldtbs.MemoryStore) error {
	if store == nil {
		return fmt.Errorf("effects: cannot bind nil store")
	}
	if old := h.current.Load(); old != nil && old.store.ActivePlans() != 0 {
		return fmt.Errorf("effects: refusing rebind with pending plan")
	}
	h.current.Store(&storeBinding{store: store})
	return nil
}
func (h *holder) Begin(p worldtbs.Plan) (map[worldtbs.UnitID]worldtbs.Unit, error) {
	b := h.current.Load()
	if !h.trace {
		return b.store.Begin(p)
	}
	t := time.Now()
	defer b.begin.add(t)
	return b.store.Begin(p)
}
func (h *holder) Commit(id string, o worldtbs.Outcome) error {
	b := h.current.Load()
	if !h.trace {
		return b.store.Commit(id, o)
	}
	t := time.Now()
	defer b.commit.add(t)
	return b.store.Commit(id, o)
}
func (h *holder) Lookup(id worldtbs.UnitID) (worldtbs.Unit, bool) {
	return h.current.Load().store.Lookup(id)
}
func (h *holder) Results(id string) ([]worldtbs.Outcome, bool) {
	return h.current.Load().store.Results(id)
}
func (h *holder) Finish(p worldtbs.Plan, cause error) error {
	return h.current.Load().store.Finish(p, cause)
}
func (h *holder) SealEffects(id string, p worldtbs.EffectsSettlement) error {
	b := h.current.Load()
	if !h.trace {
		return b.store.SealEffects(id, p)
	}
	t := time.Now()
	defer b.seal.add(t)
	return b.store.SealEffects(id, p)
}
func (h *holder) stages() *stageReport {
	if !h.trace {
		return nil
	}
	b := h.current.Load()
	return &stageReport{Begin: b.begin.read(), SealEffects: b.seal.read(), Commit: b.commit.read()}
}
func (h *holder) ActivePlans() int { return h.current.Load().store.ActivePlans() }

var _ worldtbs.EffectsStore = (*holder)(nil)
