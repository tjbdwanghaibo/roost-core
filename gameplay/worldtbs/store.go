package worldtbs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Both backends keep every accepted identity, its original snapshots and receipts.
// Budget is charged at admission, including space for ALL possible unit commits;
// nothing is evicted to make room. This is a bounded reference, not a rolling archive.
const (
	MaxStoreUnits       = 1 << 18
	MaxStorePlans       = 1 << 16
	MaxStoreBytes int64 = 512 << 20 // conservative encoded-history budget, not heap RSS
)

var ErrStoreFull = errors.New("worldtbs: retained ledger history full")

// MemoryStore is an in-process authority. Only participants in a sealed plan are indexed.
type MemoryStore struct{ *storeState }

type storeState struct {
	mu           sync.RWMutex
	world        map[UnitID]Unit
	held         map[UnitID]string
	plans        map[string]*sealedPlan
	pending      map[string]*sealedPlan
	charged      int64
	limit        int64
	closed       bool
	broken       error // an ambiguous I/O outcome fences writes until validated reopen
	appendRecord func(ledgerRecord) error
}
type sealedPlan struct {
	plan   Plan
	hash   [sha256.Size]byte
	starts map[UnitID]Unit
	seats  map[UnitID]*storeSeat
	lines  map[uint64]Order
	done   int
}
type storeSeat struct {
	member    Member
	factLimit int
	receipt   *Outcome
}

func newStoreState(seeds []Unit) (*storeState, error) {
	if len(seeds) > MaxStoreUnits {
		return nil, ErrStoreFull
	}
	s := &storeState{world: make(map[UnitID]Unit, len(seeds)), held: make(map[UnitID]string), plans: make(map[string]*sealedPlan), pending: make(map[string]*sealedPlan), charged: 512 + 384*int64(len(seeds)), limit: MaxStoreBytes}
	for _, u := range seeds {
		if err := ValidateUnit(u); err != nil {
			return nil, err
		}
		if _, ok := s.world[u.ID]; ok {
			return nil, fmt.Errorf("worldtbs: duplicate seed %d", u.ID)
		}
		s.world[u.ID] = u
	}
	return s, nil
}
func NewMemoryStore(units []Unit) (*MemoryStore, error) {
	s, err := newStoreState(units)
	if err != nil {
		return nil, err
	}
	return &MemoryStore{s}, nil
}

func (s *storeState) writable() error {
	if s.closed {
		return errors.New("worldtbs: store closed")
	}
	return s.broken
}
func (s *storeState) persist(r ledgerRecord) error {
	if s.appendRecord != nil {
		if err := s.appendRecord(r); err != nil {
			s.broken = fmt.Errorf("worldtbs: ledger write failed; close and reopen before retry: %w", err)
			return s.broken
		}
	}
	return nil
}

func (s *storeState) Begin(p Plan) (map[UnitID]Unit, error) {
	p, err := NormalizePlan(p)
	if err != nil {
		return nil, err
	}
	digest, err := planDigest(p)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if err := s.writable(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	r, _, err := s.admit(p, digest)
	s.mu.Unlock() // frozen starts remain immutable even after the reservation ends
	if err != nil {
		return nil, err
	}
	return maps.Clone(r.starts), nil
}

func planDigest(p Plan) ([sha256.Size]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

// admit takes ownership of a normalized manifest. Called under the writer lock or at open.
func (s *storeState) admit(p Plan, digest [sha256.Size]byte) (*sealedPlan, bool, error) {
	if old := s.plans[p.ID]; old != nil {
		if digest != old.hash || old.plan.RuleID != p.RuleID || old.plan.Round != p.Round || !slices.Equal(old.plan.Members, p.Members) || !slices.Equal(old.plan.Orders, p.Orders) {
			return nil, false, fmt.Errorf("worldtbs: conflicting sealed plan %q", p.ID)
		}
		return old, false, nil
	}
	// Bounds cover the JSON frame, IDs, member + receipt and the order + at most
	// four primary and three return facts. Neither fact strings nor IDs are unbounded.
	cost := int64(512 + 1024*len(p.Members) + 2048*len(p.Orders))
	if len(s.plans) >= MaxStorePlans || cost > s.limit-s.charged {
		return nil, false, ErrStoreFull
	}
	starts := make(map[UnitID]Unit, len(p.Members))
	for _, m := range p.Members {
		u, ok := s.world[m.ID]
		if !ok || s.held[m.ID] != "" {
			return nil, false, fmt.Errorf("worldtbs: missing or reserved unit %d", m.ID)
		}
		starts[m.ID] = u
	}
	if err := validateRoster(p, starts); err != nil { // p 已由 Begin 或账本恢复归一化
		return nil, false, err
	}
	// A short valid ID may itself be a substring of a much larger caller buffer.
	p.ID = strings.Clone(p.ID)
	p.RuleID = strings.Clone(p.RuleID)
	r := &sealedPlan{plan: p, hash: digest, starts: starts, seats: make(map[UnitID]*storeSeat, len(starts)), lines: make(map[uint64]Order, len(p.Orders))}
	for _, m := range p.Members {
		r.seats[m.ID] = &storeSeat{member: m}
	}
	for _, o := range p.Orders {
		r.lines[o.Line] = o
		r.seats[o.Target].factLimit += 4
		r.seats[o.Source].factLimit += 3
	}
	if err := s.persist(ledgerRecord{Op: "begin", Plan: &p}); err != nil {
		return nil, false, err
	}
	for id := range starts {
		s.held[id] = p.ID
	}
	s.charged += cost
	s.plans[p.ID] = r
	s.pending[p.ID] = r
	return r, true, nil
}
func (s *storeState) Commit(planID string, out Outcome) error {
	_, err := s.publish(planID, out)
	return err
}
func sameReceipt(old *Outcome, out Outcome) (bool, error) {
	if old.Unit != out.Unit || !slices.Equal(old.Facts, out.Facts) {
		return false, errors.New("worldtbs: divergent unit receipt")
	}
	return false, nil
}

func (s *storeState) publish(id string, out Outcome) (bool, error) {
	s.mu.RLock()
	if err := s.writable(); err != nil {
		s.mu.RUnlock()
		return false, err
	}
	r := s.plans[id]
	if r == nil {
		s.mu.RUnlock()
		return false, errors.New("worldtbs: no such sealed plan")
	}
	seat := r.seats[out.Unit.ID]
	if seat == nil || len(out.Facts) > seat.factLimit {
		s.mu.RUnlock()
		return false, errors.New("worldtbs: unauthorized unit or too many facts")
	}
	old := seat.receipt
	s.mu.RUnlock()
	if old != nil {
		return sameReceipt(old, out)
	}
	// Large fan-in audits and their deep copies run in parallel on immutable inputs,
	// outside the publication lock. No per-commit scan or copy of the world/manifest.
	if err := r.checkOutcome(seat, out); err != nil {
		return false, err
	}
	out.Facts = slices.Clone(out.Facts)
	for i := range out.Facts {
		out.Facts[i].Kind = canonicalFactKind(out.Facts[i].Kind)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writable(); err != nil {
		return false, err
	}
	if old := seat.receipt; old != nil {
		return sameReceipt(old, out)
	} // historical duplicates never reinstall state
	if s.held[out.Unit.ID] != id {
		return false, errors.New("worldtbs: no claim")
	}
	if err := s.persist(ledgerRecord{Op: "commit", ID: id, Outcome: &out}); err != nil {
		return false, err
	}
	seat.receipt = &out
	s.world[out.Unit.ID] = out.Unit
	delete(s.held, out.Unit.ID)
	r.done++
	if r.done == len(r.seats) {
		delete(s.pending, id)
	}
	return true, nil
}
func (s *storeState) Lookup(id UnitID) (Unit, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.world[id]
	return u, ok
}
func (s *storeState) Results(id string) ([]Outcome, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.plans[id]
	if r == nil {
		return nil, false
	}
	var results []Outcome
	for _, m := range r.plan.Members {
		if o := r.seats[m.ID].receipt; o != nil {
			results = append(results, Outcome{Unit: o.Unit, Facts: slices.Clone(o.Facts)})
		}
	}
	return results, r.done == len(r.seats)
}

// PendingPlans returns immutable inputs for explicit recovery by resubmission, not a world scan.
func (s *storeState) PendingPlans() []Plan {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := slices.Sorted(maps.Keys(s.pending))
	out := make([]Plan, 0, len(keys))
	for _, id := range keys {
		p := s.pending[id].plan
		p.Members = slices.Clone(p.Members)
		p.Orders = slices.Clone(p.Orders)
		out = append(out, p)
	}
	return out
}

var _ SnapshotStore = (*MemoryStore)(nil)
