package worldtbs

import (
	"container/heap"
	"context"
	"errors"
	"math"
	"slices"
	"sync"
)

// Agenda is an active-only admission queue, not a world tick loop. A host gives it a logical
// time at Dispatch. Only deadlines at the heap head are visited; no idle zone is scanned.
// Entries before Engine.Submit are in memory. A host needing crash recovery before admission
// should replay its authoritative input log. After admission the store owns recovery.
type Agenda struct {
	mu              sync.Mutex
	watermark       int64
	capacity        int
	members, orders int
	slots           map[string]*agendaSlot
	due             deadlineHeap
	// lastRevision 是整个 Agenda 发出过的最大修订号。修订号从这一个计数器取，
	// 撤回后用同一 ID 重排的名单拿到的号一定没被旧名单用过，旧请求因此只能得到 ErrRevision。
	lastRevision uint64
}

var (
	ErrCutoff      = errors.New("worldtbs: admission cutoff has passed")
	ErrRevision    = errors.New("worldtbs: agenda revision conflict")
	ErrAgendaFull  = errors.New("worldtbs: agenda capacity exceeded")
	ErrUnknownSlot = errors.New("worldtbs: unknown agenda slot")
)

type agendaSlot struct {
	plan     Plan
	due      int64
	revision uint64
	// previous 是最近一次 Replace 之前的修订号，只用来认出同一笔编辑的重试；没有编辑过时为 0。
	previous          uint64
	index             int
	launching, parked bool
}

type deadlineHeap []*agendaSlot

func (h deadlineHeap) Len() int { return len(h) }
func (h deadlineHeap) Less(i, j int) bool {
	if h[i].due != h[j].due {
		return h[i].due < h[j].due
	}
	return h[i].plan.ID < h[j].plan.ID
}
func (h deadlineHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *deadlineHeap) Push(x any)   { s := x.(*agendaSlot); s.index = len(*h); *h = append(*h, s) }
func (h *deadlineHeap) Pop() any {
	a := *h
	s := a[len(a)-1]
	a[len(a)-1] = nil
	*h = a[:len(a)-1]
	s.index = -1
	return s
}

func NewAgenda(capacity int) (*Agenda, error) {
	if capacity < 1 || capacity > 4096 {
		return nil, ErrAgendaFull
	}
	return &Agenda{watermark: -1, capacity: capacity, slots: make(map[string]*agendaSlot)}, nil
}
func agendaEqual(a, b Plan) bool {
	// Admission retries and engine retries must use the same complete identity,
	// including the combat profile and deterministic random seed.
	return sameEnginePlan(a, b)
}
func agendaCopy(p Plan) Plan {
	p.Members = slices.Clone(p.Members)
	p.Orders = slices.Clone(p.Orders)
	return cloneEffectsPlan(p)
}
func (a *Agenda) fits(m, o int) bool { return a.members+m <= 4*MaxMembers && a.orders+o <= 4*MaxOrders }

// Schedule creates a slot with a revision this agenda has never issued, so a revision read before
// a Withdraw cannot address a slot later rescheduled under the same ID. An exact duplicate is
// read-only while the slot is open.
// Multiple spatially independent manifests may have the same due time and round.
func (a *Agenda) Schedule(due int64, p Plan) error {
	p, err := NormalizePlan(p)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if due <= a.watermark {
		return ErrCutoff
	}
	if s := a.slots[p.ID]; s != nil {
		if s.due == due && agendaEqual(s.plan, p) {
			return nil
		}
		return ErrRevision
	}
	if len(a.slots) >= a.capacity || !a.fits(len(p.Members), agendaEffectsCost(p)) {
		return ErrAgendaFull
	}
	s := &agendaSlot{plan: p, due: due, revision: a.nextRevision()}
	a.members += len(p.Members)
	a.orders += agendaEffectsCost(p)
	a.slots[p.ID] = s
	heap.Push(&a.due, s)
	return nil
}

// Inspect returns a detached copy. Accepted edits before the cutoff are ordered by revision,
// never by the order in which compute workers happen to finish.
func (a *Agenda) Inspect(id string) (p Plan, rev uint64, sealed bool, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.slots[id]
	if s == nil {
		return Plan{}, 0, false, false
	}
	return agendaCopy(s.plan), s.revision, s.due <= a.watermark, true
}

// Replace is the atomic roster/order edit for reinforcements, withdrawals and retargeting.
// expected is the revision read by the caller. An identical retry of the most recent edit is safe.
func (a *Agenda) Replace(expected uint64, p Plan) (uint64, error) {
	p, err := NormalizePlan(p)
	if err != nil {
		return 0, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.slots[p.ID]
	if s == nil {
		return 0, ErrUnknownSlot
	}
	if s.due <= a.watermark {
		return s.revision, ErrCutoff
	}
	if expected != 0 && expected == s.previous && agendaEqual(s.plan, p) {
		return s.revision, nil
	}
	if expected != s.revision || expected == math.MaxUint64 || p.Round != s.plan.Round || p.RuleID != s.plan.RuleID {
		return s.revision, ErrRevision
	}
	dm, do := len(p.Members)-len(s.plan.Members), agendaEffectsCost(p)-agendaEffectsCost(s.plan)
	if !a.fits(dm, do) {
		return s.revision, ErrAgendaFull
	}
	a.members += dm
	a.orders += do
	s.plan = p
	s.previous = s.revision
	s.revision = a.nextRevision()
	return s.revision, nil
}

func (a *Agenda) nextRevision() uint64 {
	a.lastRevision++
	return a.lastRevision
}

type DispatchResult struct {
	ID  string
	Run *Run
	Err error
}

// Dispatch closes ALL slots due by now to further amendments, but submits at most limit of
// them. It does NOT wait for battle completion. Admission failures park their immutable plans,
// preventing a broken head from starving unrelated slots. Retry un-parks one explicitly.
func (a *Agenda) Dispatch(ctx context.Context, e *Engine, now int64, limit int) ([]DispatchResult, error) {
	if ctx == nil || e == nil || now < 0 || limit < 1 || limit > 4096 {
		return nil, errors.New("worldtbs: invalid dispatch arguments")
	}
	a.mu.Lock()
	if now < a.watermark {
		a.mu.Unlock()
		return nil, errors.New("worldtbs: agenda clock moved backwards")
	}
	a.watermark = now
	var batch []*agendaSlot
	for len(batch) < limit && len(a.due) > 0 && a.due[0].due <= now {
		s := heap.Pop(&a.due).(*agendaSlot)
		s.launching = true
		batch = append(batch, s)
	}
	a.mu.Unlock()
	out := make([]DispatchResult, 0, len(batch))
	for _, s := range batch {
		r, err := e.Submit(ctx, s.plan)
		a.mu.Lock()
		s.launching = false
		if err != nil {
			s.parked = true
		} else {
			a.remove(s)
		}
		a.mu.Unlock()
		out = append(out, DispatchResult{s.plan.ID, r, err})
	}
	return out, nil
}
func (a *Agenda) remove(s *agendaSlot) {
	delete(a.slots, s.plan.ID)
	a.members -= len(s.plan.Members)
	a.orders -= agendaEffectsCost(s.plan)
	if s.index >= 0 {
		heap.Remove(&a.due, s.index)
	}
}
func (a *Agenda) Retry(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.slots[id]
	if s == nil {
		return ErrUnknownSlot
	}
	if !s.parked {
		return errors.New("worldtbs: slot is not parked")
	}
	s.parked = false
	heap.Push(&a.due, s)
	return nil
}

// Withdraw removes an unsealed slot or a parked admission failure. It never removes
// committed facts, cancels an active round, or edits a plan already admitted by the store.
func (a *Agenda) Withdraw(id string, expected uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.slots[id]
	if s == nil {
		return ErrUnknownSlot
	}
	if expected != s.revision {
		return ErrRevision
	}
	if s.launching || (s.due <= a.watermark && !s.parked) {
		return ErrCutoff
	}
	a.remove(s)
	return nil
}
