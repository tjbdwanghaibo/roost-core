package worldtbs

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Limits bound current units and admitted work, never accumulated battle history.
// MaxStoreBytes is a conservative encoded working-set budget, not heap RSS.
const (
	MaxStoreUnits       = 1 << 18
	MaxStorePlans       = 1 << 16
	MaxStoreBytes int64 = 512 << 20
)

var (
	ErrStoreFull   = errors.New("worldtbs: active battle state full")
	ErrBattleEnded = errors.New("worldtbs: battle participants fenced; create a fresh battle from authoritative entities")
	ErrPlanExpired = errors.New("worldtbs: execution is no longer active")
)

// MemoryStore owns one disposable battle's snapshots and active executions.
// It does not persist business entities. Engine returns owned Outcomes for the
// host to commit through its normal entity/transaction boundary. Never use this
// object as a source of truth after a process restart or an ambiguous business write.
type MemoryStore struct{ *storeState }

type storeState struct {
	mu      sync.RWMutex
	world   map[UnitID]Unit
	held    map[UnitID]string
	plans   map[string]*sealedPlan
	blocked map[UnitID]bool
	charged int64
	limit   int64
	closed  bool
}
type sealedPlan struct {
	plan      Plan
	starts    map[UnitID]Unit
	seats     map[UnitID]*storeSeat
	lines     map[uint64]Order
	combat    *combatRules
	done      int
	effects   map[UnitID]*effectsFrontProof
	remaining int64 // reservation not yet transferred into current world state
}
type storeSeat struct {
	member    Member
	factLimit int
	receipt   *Outcome
	front     UnitID
}

func currentUnitCost(u Unit) int64 {
	if hasEffectsAttributes(u) {
		return 1024 + int64(len(u.EffectsState))*6
	}
	if hasCombatAttributes(u) {
		return 768
	}
	return 384
}

func newStoreState(seeds []Unit) (*storeState, error) {
	if len(seeds) > MaxStoreUnits {
		return nil, ErrStoreFull
	}
	s := &storeState{world: make(map[UnitID]Unit, len(seeds)), held: make(map[UnitID]string), plans: make(map[string]*sealedPlan), blocked: make(map[UnitID]bool), charged: 512, limit: MaxStoreBytes}
	for _, u := range seeds {
		if err := ValidateUnit(u); err != nil {
			return nil, err
		}
		if _, ok := s.world[u.ID]; ok {
			return nil, fmt.Errorf("worldtbs: duplicate seed %d", u.ID)
		}
		u.EffectsState = strings.Clone(u.EffectsState)
		cost := currentUnitCost(u)
		if cost > s.limit-s.charged {
			return nil, ErrStoreFull
		}
		s.world[u.ID] = u
		s.charged += cost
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
	return nil
}
func (s *storeState) Begin(p Plan) (map[UnitID]Unit, error) {
	return s.begin(p, true)
}

// Only the exact built-in MemoryStore may lend its immutable starts to Engine.
// Public Begin and wrappers still receive detached maps. The manifest itself
// is always normalized into a private copy before string canonicalization.
func (s *storeState) begin(p Plan, detached bool) (map[UnitID]Unit, error) {
	p, err := NormalizePlan(p)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writable(); err != nil {
		return nil, err
	}
	r, _, err := s.admit(p)
	if err != nil {
		return nil, err
	}
	if detached {
		return maps.Clone(r.starts), nil
	}
	return r.starts, nil
}

// admit owns a normalized manifest under the store lock. Exact duplicates are
// valid only while that execution is still active; Finish removes its identity.
func (s *storeState) admit(p Plan) (*sealedPlan, bool, error) {
	if old := s.plans[p.ID]; old != nil {
		if !sameEnginePlan(old.plan, p) {
			return nil, false, fmt.Errorf("worldtbs: conflicting active plan %q", p.ID)
		}
		return old, false, nil
	}
	perMember, perOrder := 1024, 2048
	if p.CombatProfile == SkillCombatV1 {
		perMember, perOrder = 1536, 3072
	}
	cost := int64(512 + perMember*len(p.Members) + perOrder*len(p.Orders))
	if p.CombatProfile == SkillCombatV2 {
		cost = effectsPlanCost(p)
	}
	if len(s.plans) >= MaxStorePlans || cost > s.limit-s.charged {
		return nil, false, ErrStoreFull
	}
	starts := make(map[UnitID]Unit, len(p.Members))
	for _, m := range p.Members {
		if s.blocked[m.ID] {
			return nil, false, fmt.Errorf("%w: unit %d", ErrBattleEnded, m.ID)
		}
		u, ok := s.world[m.ID]
		if !ok || s.held[m.ID] != "" {
			return nil, false, fmt.Errorf("worldtbs: missing or reserved unit %d", m.ID)
		}
		starts[m.ID] = u
	}
	if err := validateRoster(p, starts); err != nil {
		return nil, false, err
	}
	p.ID, p.RuleID, p.CombatSeed = strings.Clone(p.ID), strings.Clone(p.RuleID), strings.Clone(p.CombatSeed)
	switch p.CombatProfile {
	case SkillCombatV1:
		p.CombatProfile = SkillCombatV1
	case SkillCombatV2:
		p.CombatProfile = SkillCombatV2
	}
	for i := range p.Statuses {
		p.Statuses[i].Kind = strings.Clone(p.Statuses[i].Kind)
	}
	var rules *combatRules
	if p.CombatProfile == SkillCombatV1 {
		var err error
		rules, err = newCombatRules(p, starts)
		if err != nil {
			return nil, false, err
		}
	}
	r := &sealedPlan{plan: p, starts: starts, seats: make(map[UnitID]*storeSeat, len(starts)), lines: make(map[uint64]Order, len(p.Orders)), combat: rules, remaining: cost}
	seats := make([]storeSeat, len(p.Members))
	for i, m := range p.Members {
		seats[i].member = m
		r.seats[m.ID] = &seats[i]
	}
	primaryLimit, returnLimit := 4, 3
	if p.CombatProfile == SkillCombatV1 {
		primaryLimit, returnLimit = 6, 5
	}
	for _, o := range p.Orders {
		r.lines[o.Line] = o
		r.seats[o.Target].factLimit += primaryLimit
		r.seats[o.Source].factLimit += returnLimit
	}
	if p.CombatProfile == SkillCombatV2 {
		initEffectsStorePlan(r)
	}
	for id := range starts {
		s.held[id] = p.ID
	}
	s.charged += cost
	s.plans[p.ID] = r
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
		return false, ErrPlanExpired
	}
	if r.plan.CombatProfile == SkillCombatV2 {
		s.mu.RUnlock()
		return s.publishEffects(id, out)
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
	if s.plans[id] != r {
		return false, ErrPlanExpired
	}
	if old := seat.receipt; old != nil {
		return sameReceipt(old, out)
	}
	if s.held[out.Unit.ID] != id {
		return false, errors.New("worldtbs: no claim")
	}
	if err := s.install(r, seat, out); err != nil {
		return false, err
	}
	return true, nil
}

// install transfers the new world snapshot's encoded cost out of the active
// reservation. Discarding a completed plan must not uncharge its live effects.
// Caller holds mu and has independently validated the complete owner outcome.
func (s *storeState) install(r *sealedPlan, seat *storeSeat, out Outcome) error {
	delta := currentUnitCost(out.Unit) - currentUnitCost(s.world[out.Unit.ID])
	if delta > r.remaining {
		return ErrStoreFull
	}
	if delta > 0 {
		r.remaining -= delta
	} else {
		s.charged += delta
	}
	seat.receipt = &out
	s.world[out.Unit.ID] = out.Unit
	// A partially finished plan still owns every participant. Releasing one
	// early would allow its next round to outrun another owner's failure.
	r.done++
	return nil
}
func (s *storeState) Lookup(id UnitID) (Unit, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.world[id]
	return u, ok && !s.closed
}

// Results is an execution-internal collector, not a historical query. Once
// Finish returns, use the owning Run.Wait result instead of querying this store.
func (s *storeState) Results(id string) ([]Outcome, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.plans[id]
	if r == nil {
		return nil, false
	}
	if r.done == 0 {
		return nil, false
	}
	results := make([]Outcome, 0, r.done)
	for _, m := range r.plan.Members {
		if o := r.seats[m.ID].receipt; o != nil {
			results = append(results, Outcome{Unit: o.Unit, Facts: slices.Clone(o.Facts)})
		}
	}
	return results, r.done == len(r.seats)
}

// Finish runs only after Engine has joined all work for this exact plan. A
// failure fences its participants, even when no receipt was produced: retrying
// the abandoned round is not permitted. Other disjoint plans may continue.
func (s *storeState) Finish(p Plan, cause error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.plans[p.ID]
	if r == nil || !sameEnginePlan(r.plan, p) {
		return ErrPlanExpired
	}
	var err error
	if cause == nil && r.done != len(r.seats) {
		err = errors.New("worldtbs: successful finish without all owner results")
		cause = err
	}
	for id := range r.starts {
		if s.held[id] == p.ID {
			delete(s.held, id)
		}
		if cause != nil {
			s.blocked[id] = true
		}
	}
	s.charged -= r.remaining
	delete(s.plans, p.ID)
	return err
}

// Close releases the entire battle. Close its Engine first; no worker or
// admission may still own a plan. New encounters require a new MemoryStore.
func (s *MemoryStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if len(s.plans) != 0 {
		return errors.New("worldtbs: close the engine before its battle store")
	}
	s.closed = true
	s.world, s.held, s.plans, s.blocked = nil, nil, nil, nil
	s.charged = 0
	return nil
}

// ActivePlans reports retained execution state, not a replay/recovery queue.
func (s *MemoryStore) ActivePlans() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.plans)
}

var _ SnapshotStore = (*MemoryStore)(nil)
