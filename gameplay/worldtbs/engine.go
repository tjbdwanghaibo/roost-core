package worldtbs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
)

var (
	ErrEngineClosed = errors.New("worldtbs: engine closed")
	ErrMaxActive    = errors.New("worldtbs: active manifest limit reached")
)

// Engine owns both fixed pools across all runs. mu protects only admission and
// ready-queue metadata; no store method, callback or combat fold runs under it.
type Engine struct {
	mu            sync.Mutex
	cfg           Config
	store         SnapshotStore
	active        map[string]*execution
	closed        bool
	zones         []*readyPool
	compute       *readyPool
	workers, live sync.WaitGroup
}

// Run retains only the published result (never the dependency graph or engine).
type Run struct {
	done chan struct{}
	out  []Outcome
	err  error
}

type execution struct {
	plan      Plan
	run       *Run
	ctx       context.Context
	cancel    context.CancelFunc
	admitted  chan struct{}
	admitErr  error
	preparing bool
	begun     bool
	finishing bool
	running   int
	failed    error
	combat    *combatRules // immutable sealed attributes and random domain for owner folds
}

// NewEngine requires explicit positive limits; the caps also reject accidental
// huge allocations (e.g. converting a negative worker count to unsigned first).
func NewEngine(cfg Config, store SnapshotStore) (*Engine, error) {
	if store == nil {
		return nil, errors.New("worldtbs: missing store")
	}
	v := reflect.ValueOf(store)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
		if v.IsNil() {
			return nil, errors.New("worldtbs: nil store")
		}
	}
	if cfg.ZoneWorkers < 1 || cfg.ZoneWorkers > 1024 || cfg.ComputeWorkers < 1 || cfg.ComputeWorkers > 1024 || cfg.MaxActive < 1 || cfg.MaxActive > MaxMembers || cfg.MaxAttempts < 1 || cfg.MaxAttempts > 1024 {
		return nil, errors.New("worldtbs: need 1..1024 workers per pool, 1..8192 active plans, 1..1024 attempts")
	}
	if err := ValidateCombatProfile(cfg.CombatProfile, ""); err != nil {
		return nil, err
	}
	if err := validateCombatRuleID(cfg.CombatProfile, cfg.RuleID); err != nil {
		return nil, err
	}
	if cfg.CombatProfile == SkillCombatV2 {
		if cfg.DirectSiegeCommit {
			return nil, errors.New("worldtbs: direct siege commit is unavailable for v2")
		}
		if _, ok := store.(EffectsStore); !ok {
			return nil, errors.New("worldtbs: v2 requires EffectsStore")
		}
	}
	if cfg.Compute == nil {
		defaultRule := defaultRuleForProfile(cfg.CombatProfile)
		if cfg.RuleID != "" && cfg.RuleID != defaultRule {
			return nil, errors.New("worldtbs: built-in compute requires default rule ID")
		}
		cfg.RuleID = defaultRule
		cfg.Compute = DefaultCompute
	} else if !validPlanID(cfg.RuleID) {
		return nil, errors.New("worldtbs: custom compute requires an explicit valid rule ID")
	}
	e := &Engine{cfg: cfg, store: store, active: make(map[string]*execution)}
	for i := 0; i < cfg.ZoneWorkers; i++ {
		e.zones = append(e.zones, e.newPool())
	}
	e.compute = e.newPool()
	e.workers.Add(cfg.ZoneWorkers + cfg.ComputeWorkers)
	for _, z := range e.zones {
		go e.worker(z)
	}
	for i := 0; i < cfg.ComputeWorkers; i++ {
		go e.worker(e.compute)
	}
	return e, nil
}

func sameEnginePlan(a, b Plan) bool {
	return a.ID == b.ID && a.RuleID == b.RuleID && a.Round == b.Round && a.CombatProfile == b.CombatProfile && a.CombatSeed == b.CombatSeed && slices.Equal(a.Members, b.Members) && slices.Equal(a.Orders, b.Orders) && sameEffectsPlan(a, b)
}

// Submit's context covers admission only. Once Begin has claimed a manifest,
// abandoning a caller (including a duplicate caller) never cancels its work.
func (e *Engine) Submit(ctx context.Context, p Plan) (*Run, error) {
	if e == nil || e.compute == nil {
		return nil, ErrEngineClosed
	}
	if ctx == nil {
		return nil, errors.New("worldtbs: nil submit context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := NormalizePlan(p)
	if err != nil {
		return nil, err
	}
	if p.RuleID != e.cfg.RuleID {
		return nil, fmt.Errorf("worldtbs: plan rule %q does not match engine rule %q", p.RuleID, e.cfg.RuleID)
	}
	if p.CombatProfile != e.cfg.CombatProfile {
		return nil, fmt.Errorf("worldtbs: plan combat profile %q does not match engine %q", p.CombatProfile, e.cfg.CombatProfile)
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, ErrEngineClosed
	}
	if x := e.active[p.ID]; x != nil {
		e.mu.Unlock()
		if !sameEnginePlan(x.plan, p) {
			return nil, fmt.Errorf("worldtbs: conflicting active manifest %q", p.ID)
		}
		select {
		case <-x.admitted:
			if x.admitErr != nil {
				return nil, x.admitErr
			}
			return x.run, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if len(e.active) >= e.cfg.MaxActive {
		e.mu.Unlock()
		return nil, ErrMaxActive
	}
	if err := ctx.Err(); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	workCtx, cancel := context.WithCancel(context.Background())
	x := &execution{plan: p, run: &Run{done: make(chan struct{})}, ctx: workCtx, cancel: cancel, preparing: true, admitted: make(chan struct{})}
	e.active[p.ID] = x
	e.live.Add(1)
	e.mu.Unlock()

	roots, out, err := e.prepare(x)
	e.mu.Lock()
	x.preparing = false
	if x.failed != nil {
		err = x.failed
	}
	x.admitErr = err
	close(x.admitted)
	switch {
	case err != nil:
		x.failed = err
		e.finishLocked(x, nil)
	case out != nil:
		e.finishLocked(x, out) // complete replay: no zone/compute work
	default:
		for _, n := range roots {
			e.enqueueLocked(x, n)
		}
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return x.run, nil
}

func (e *Engine) prepare(x *execution) (roots []*dagNode, out []Outcome, err error) {
	p := x.plan
	// A broken application-supplied store must not strand an admission slot
	// (or leave Close waiting forever) if it panics in Begin/Results.
	defer func() {
		if v := recover(); v != nil {
			roots, out, err = nil, nil, fmt.Errorf("worldtbs: preparing %q: %v", p.ID, v)
		}
	}()
	if err = x.ctx.Err(); err != nil {
		return
	}
	if p.CombatProfile == SkillCombatV2 {
		if e.cfg.DirectSiegeCommit {
			return nil, nil, errors.New("worldtbs: direct siege commit is unavailable for v2")
		}
		if _, ok := e.store.(EffectsStore); !ok {
			return nil, nil, errors.New("worldtbs: v2 requires EffectsStore")
		}
	}
	var starts map[UnitID]Unit
	if memory, ok := e.store.(*MemoryStore); ok {
		starts, err = memory.begin(p, false)
	} else {
		// Never use an embedded/promoted marker interface: wrappers may add
		// admission policy and their Begin must remain observable.
		starts, err = e.store.Begin(p)
	}
	if err != nil {
		return nil, nil, err
	}
	x.begun = true
	if err = validateRoster(p, starts); err != nil { // Submit 已归一化 p
		return nil, nil, err
	}
	rows, complete := e.store.Results(p.ID)
	if complete || len(rows) != 0 {
		return nil, nil, errors.New("worldtbs: cannot resume an already published execution")
	}
	if err = x.ctx.Err(); err != nil {
		return nil, nil, err
	}
	if p.CombatProfile == SkillCombatV2 {
		return e.buildEffectsGraph(x, starts), nil, nil
	}
	if p.CombatProfile != "" {
		x.combat, err = newCombatRules(p, starts)
		if err != nil {
			return nil, nil, err
		}
	}
	return e.buildGraph(x, starts), nil, nil
}

func checkPublished(p Plan, rows []Outcome, complete bool) (map[UnitID]bool, error) {
	if len(rows) > len(p.Members) || complete != (len(rows) == len(p.Members)) {
		return nil, fmt.Errorf("worldtbs: inconsistent ledger results for %q", p.ID)
	}
	seen := make(map[UnitID]bool, len(rows))
	for _, o := range rows {
		i, ok := slices.BinarySearchFunc(p.Members, o.Unit.ID, func(m Member, id UnitID) int { return cmp.Compare(m.ID, id) })
		if !ok || seen[o.Unit.ID] || o.Unit.Round != p.Round {
			return nil, fmt.Errorf("worldtbs: invalid receipt %d for %q", o.Unit.ID, p.ID)
		}
		m := p.Members[i]
		zone, epoch := m.Zone, m.Epoch
		if m.MoveTo != 0 && m.MoveTo != m.Zone {
			zone, epoch = m.MoveTo, m.Epoch+1
		}
		if o.Unit.Zone != zone || o.Unit.Epoch != epoch {
			return nil, fmt.Errorf("worldtbs: invalid receipt route for %d", o.Unit.ID)
		}
		seen[o.Unit.ID] = true
	}
	return seen, nil
}

func cloneEngineResults(in []Outcome) []Outcome {
	out := slices.Clone(in)
	for i := range out {
		out[i].Facts = slices.Clone(out[i].Facts)
	}
	return out
}

// sortedEngineResults 把账本返回的回执按单位 ID 排好。SnapshotStore.Results 返回的内存归
// 调用方所有，这里不再深拷贝；只有顺序不对时才复制外层切片再排序，不改动账本给的那份。
// 每个 Wait 调用方拿到的仍是 cloneEngineResults 的独立副本。
func sortedEngineResults(in []Outcome) []Outcome {
	byID := func(a, b Outcome) int { return cmp.Compare(a.Unit.ID, b.Unit.ID) }
	if slices.IsSortedFunc(in, byID) {
		return in
	}
	out := slices.Clone(in)
	slices.SortFunc(out, byID)
	return out
}

func (r *Run) Wait(ctx context.Context) ([]Outcome, error) {
	if r == nil || r.done == nil || ctx == nil {
		return nil, errors.New("worldtbs: invalid run or wait context")
	}
	select {
	case <-r.done:
	default:
		select {
		case <-r.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return cloneEngineResults(r.out), r.err
}

// Close rejects new work, removes queued work, cancels in-flight callbacks and
// joins every worker and admission. Compute and store implementations must return.
func (e *Engine) Close() {
	if e == nil || e.compute == nil {
		return
	}
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		for _, x := range e.active {
			e.failLocked(x, ErrEngineClosed)
		}
		for _, z := range e.zones {
			z.wake.Broadcast()
		}
		e.compute.wake.Broadcast()
	}
	e.mu.Unlock()
	e.live.Wait()
	e.workers.Wait()
}

func (e *Engine) finishLocked(x *execution, out []Outcome) {
	if x.finishing {
		return
	}
	x.finishing = true
	x.cancel()
	// No store call runs under Engine.mu. Keep the active handle installed
	// until cleanup is complete so duplicates cannot start another execution.
	if x.begun {
		cause := x.failed
		e.mu.Unlock()
		err := finishStore(e.store, x.plan, cause)
		e.mu.Lock()
		if err != nil {
			x.failed = errors.Join(x.failed, err)
			out = nil
		}
	}
	if x.failed != nil {
		out = nil
	}
	delete(e.active, x.plan.ID)
	x.run.err = x.failed
	x.run.out = out
	close(x.run.done)
	e.live.Done()
}

func finishStore(store SnapshotStore, p Plan, cause error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("worldtbs: finishing %q: %v", p.ID, v)
		}
	}()
	return store.Finish(p, cause)
}

func (e *Engine) failLocked(x *execution, err error) {
	// Selecting the terminal outcome precedes unlocking for Finish. Close
	// joins that cleanup; it cannot retroactively turn a success into failure.
	if x.finishing {
		return
	}
	if x.failed == nil {
		x.failed = err
		x.cancel()
		for _, z := range e.zones {
			z.remove(x)
		}
		e.compute.remove(x)
	}
	// Abandonment cannot release claims until all old callbacks have drained.
	if !x.preparing && x.running == 0 {
		e.finishLocked(x, nil)
	}
}
