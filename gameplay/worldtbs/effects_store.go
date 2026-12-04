package worldtbs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Reservations include escaped canonical state, full owner receipts and their
// retained proof projection, plus the bounded root tape. They are conservative
// encoded-history bounds, not a claim about heap allocation or throughput.
func effectsPlanCost(p Plan) int64 {
	return 512 + int64(len(p.Members))*(128<<10) + int64(len(p.Orders))*(64<<10) + int64(len(p.Statuses))*(4<<10) + int64(len(p.Chains))*(32<<10)
}

func agendaEffectsCost(p Plan) int {
	return len(p.Orders) + len(p.Statuses) + len(p.Chains)*MaxChainTargets
}

type effectsFrontProof struct {
	plan     Plan
	starts   map[UnitID]Unit
	proof    *EffectsSettlement // immutable once published, protected by store.mu
	expected map[UnitID]Outcome // immutable once published
}

func initEffectsStorePlan(r *sealedPlan) {
	r.effects = make(map[UnitID]*effectsFrontProof)
	for _, p := range effectsFronts(r.plan) {
		f := &effectsFrontProof{plan: p, starts: make(map[UnitID]Unit, len(p.Members))}
		for _, m := range p.Members {
			f.starts[m.ID] = r.starts[m.ID]
			r.seats[m.ID].front = p.Members[0].ID
			r.seats[m.ID].factLimit = 128
		}
		r.effects[p.Members[0].ID] = f
	}
	for _, o := range r.plan.Orders {
		r.seats[o.Source].factLimit += 64
		r.seats[o.Target].factLimit += 64
	}
	for _, c := range r.plan.Chains {
		for _, id := range c.Targets {
			r.seats[id].factLimit += 16
		}
	}
	for _, s := range r.plan.Statuses {
		r.seats[s.Source].factLimit += 8
		r.seats[s.Target].factLimit += 8
	}
}

func validateEffectsTape(p Plan, tape []Hit) error {
	if len(tape) != len(p.Orders) {
		return errors.New("worldtbs: incomplete effects proposal tape")
	}
	for i, o := range p.Orders {
		h := tape[i]
		if h.Key != (TaskKey{Plan: p.ID, Round: p.Round, Phase: o.Phase, Line: o.Line}) || h.Source != o.Source || h.Target != o.Target || !inStatRange(h.Damage) {
			return fmt.Errorf("worldtbs: invalid effects proposal on line %d", o.Line)
		}
	}
	return nil
}

func cloneEffectsTape(tape []Hit) []Hit {
	tape = append([]Hit(nil), tape...)
	for i := range tape {
		tape[i].Key.Plan = strings.Clone(tape[i].Key.Plan)
	}
	return tape
}

// Replay is deliberately outside the store lock; the front inputs and starts
// never change. The resolver may request roots in target/line settlement order,
// while the tape itself is always in canonical Plan.Orders order.
func replayEffectsProof(f *effectsFrontProof, proof EffectsSettlement) (map[UnitID]Outcome, error) {
	if err := validateEffectsTape(f.plan, proof.Proposals); err != nil {
		return nil, err
	}
	byLine := make(map[uint64]Hit, len(proof.Proposals))
	for _, h := range proof.Proposals {
		byLine[h.Key.Line] = h
	}
	rows, tape, err := resolveEffects(context.Background(), agendaCopy(f.plan), maps.Clone(f.starts), func(_ context.Context, t Task) (Hit, error) {
		h, ok := byLine[t.Key.Line]
		if !ok || h.Key != t.Key || h.Source != t.Source.ID || h.Target != t.Target.ID {
			return Hit{}, errors.New("worldtbs: replay requested an unknown root")
		}
		return h, nil
	})
	if err != nil {
		return nil, err
	}
	if !slices.Equal(tape, proof.Proposals) {
		return nil, errors.New("worldtbs: effects replay tape mismatch")
	}
	if _, err := checkPublished(f.plan, rows, true); err != nil {
		return nil, err
	}
	expected := make(map[UnitID]Outcome, len(rows))
	for _, o := range rows {
		o = cloneEffectsOutcome(o)
		expected[o.Unit.ID] = o
	}
	return expected, nil
}

func cloneEffectsOutcome(o Outcome) Outcome {
	o.Unit.EffectsState = strings.Clone(o.Unit.EffectsState)
	o.Facts = slices.Clone(o.Facts)
	for i := range o.Facts {
		f := &o.Facts[i]
		f.Kind = strings.Clone(f.Kind)
		f.Stage = strings.Clone(f.Stage)
		f.Cause = strings.Clone(f.Cause)
	}
	return o
}

func (s *storeState) SealEffects(id string, proof EffectsSettlement) error {
	_, err := s.sealEffects(id, proof)
	return err
}

func (s *storeState) sealEffects(id string, proof EffectsSettlement) (bool, error) {
	s.mu.RLock()
	if err := s.writable(); err != nil {
		s.mu.RUnlock()
		return false, err
	}
	r := s.plans[id]
	if r == nil || r.plan.CombatProfile != SkillCombatV2 {
		s.mu.RUnlock()
		return false, errors.New("worldtbs: effects proof requires sealed v2 plan")
	}
	f := r.effects[proof.Front]
	if f == nil {
		s.mu.RUnlock()
		return false, errors.New("worldtbs: unknown effects front")
	}
	old := f.proof
	s.mu.RUnlock()
	if err := validateEffectsTape(f.plan, proof.Proposals); err != nil {
		return false, err
	}
	if old != nil {
		if !slices.Equal(old.Proposals, proof.Proposals) {
			return false, errors.New("worldtbs: duplicate or divergent effects proof")
		}
		return false, nil
	}
	proof.Proposals = cloneEffectsTape(proof.Proposals)
	expected, err := replayEffectsProof(f, proof)
	if err != nil {
		return false, err
	}
	for id, want := range expected {
		if len(want.Facts) > r.seats[id].factLimit {
			return false, errors.New("worldtbs: effects fact reservation exceeded")
		}
	}
	s.mu.Lock()
	if err := s.writable(); err != nil {
		s.mu.Unlock()
		return false, err
	}
	if s.plans[id] != r {
		s.mu.Unlock()
		return false, ErrPlanExpired
	}
	if old = f.proof; old != nil {
		s.mu.Unlock()
		if !slices.Equal(old.Proposals, proof.Proposals) {
			return false, errors.New("worldtbs: duplicate or divergent effects proof")
		}
		return false, nil
	}
	defer s.mu.Unlock()
	// A receipt cannot precede its proof; publication below is the first
	// visibility point. Only the immutable proof pointer needs rechecking.
	f.proof = &proof
	f.expected = expected
	return true, nil
}

func (s *storeState) publishEffects(id string, out Outcome) (bool, error) {
	s.mu.RLock()
	if err := s.writable(); err != nil {
		s.mu.RUnlock()
		return false, err
	}
	r := s.plans[id]
	if r == nil || r.plan.CombatProfile != SkillCombatV2 {
		s.mu.RUnlock()
		return false, errBadReceipt
	}
	seat := r.seats[out.Unit.ID]
	if seat == nil {
		s.mu.RUnlock()
		return false, errBadReceipt
	}
	f := r.effects[seat.front]
	if f == nil || f.proof == nil {
		s.mu.RUnlock()
		return false, errors.New("worldtbs: effects proof must precede commit")
	}
	want, ok := f.expected[out.Unit.ID]
	old := seat.receipt
	s.mu.RUnlock()
	if !ok {
		return false, errBadReceipt
	}
	if _, err := sameReceipt(&want, out); err != nil {
		return false, err
	}
	if old != nil {
		return sameReceipt(old, out)
	}
	out = cloneEffectsOutcome(want)
	s.mu.Lock()
	if err := s.writable(); err != nil {
		s.mu.Unlock()
		return false, err
	}
	if s.plans[id] != r {
		s.mu.Unlock()
		return false, ErrPlanExpired
	}
	if old := seat.receipt; old != nil {
		s.mu.Unlock()
		return sameReceipt(old, out)
	}
	defer s.mu.Unlock()
	if s.held[out.Unit.ID] != id {
		return false, errors.New("worldtbs: no claim")
	}
	if err := s.install(r, seat, out); err != nil {
		return false, err
	}
	return true, nil
}

var _ EffectsStore = (*MemoryStore)(nil)
