// Package skillbattle connects an in-process skill cast controller to WorldTBS.
// An interrupted encounter is abandoned, never resumed from a battle journal.
package skillbattle

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

const VolleyLine uint64 = 1 << 63

var ErrFenced = errors.New("skillbattle: encounter abandoned; read authoritative entities and create a new battle")

// OwnerCommit is one complete, independently validated business projection.
// Before is the ORIGINAL entity snapshot on the first round, not its rebased
// combat-clock copy. Entity revision/CAS must be supplied by the host; combat
// Round is NOT a persistent entity version. BattleID is unique to this instance.
type OwnerCommit struct {
	BattleID, PlanID          string
	Before                    w.Unit
	Outcome                   w.Outcome
	ChargeBefore, ChargeAfter int64
}

// OwnerCommitKey identifies a business projection without retaining a battle
// history. PlanID is a caller label and may be reused in a later logical round.
type OwnerCommitKey struct {
	BattleID string
	Round    uint64
	UnitID   w.UnitID
}

func (c OwnerCommit) Key() OwnerCommitKey {
	return OwnerCommitKey{BattleID: c.BattleID, Round: c.Outcome.Unit.Round, UnitID: c.Outcome.Unit.ID}
}

// Config's optional Commit runs synchronously, in UnitID order, only after the
// entire pure calculation succeeds. The host validates its entity revision and
// commits Outcome and the charge balance together through its normal handler /
// transaction boundary. nil means business success under that boundary's
// durability contract. An error (including an ambiguous acknowledgement) ends
// this battle without retrying or rolling back earlier owners. No background
// writes or reentry into Campaign are permitted. With nil Commit this is an
// explicitly memory-only simulation, NOT durable business state.
type Config struct {
	Program       *skill.Program
	Commit        func(context.Context, OwnerCommit) error
	Workers       int
	CombatProfile string
	CombatSeed    string
}

type Round struct {
	ID          string
	Number      uint64
	Orders      []w.Order
	Casts       []w.Order
	Withdrawn   []w.UnitID
	Statuses    []w.StatusIntent `json:",omitempty"`
	Chains      []w.Chain        `json:",omitempty"`
	CastEffects []CastEffects    `json:",omitempty"`
}
type CastEffects struct {
	Line     uint64           `json:",omitempty"`
	Statuses []w.StatusIntent `json:",omitempty"`
	Chain    *w.Chain         `json:",omitempty"`
}
type Result struct {
	Number           uint64
	Plan             w.Plan
	Outcomes         []w.Outcome
	Started          []skillcast.Binding
	Released         []skillcast.Binding
	Cancelled        []skillcast.Binding
	StartedEffects   []CastEffects `json:",omitempty"`
	ReleasedEffects  []CastEffects `json:",omitempty"`
	CancelledEffects []CastEffects `json:",omitempty"`
}

// Snapshot/Restore below the controller boundary are private copy operations,
// not saved battle progress. candidate is never retained for a later Resume.
type state struct {
	RuleID        string
	Units         []w.Unit
	Control       controlBoundary
	ActiveEffects []CastEffects
	candidate     *Result
	CombatProfile string
	CombatSeed    string
}
type Campaign struct {
	mu               sync.Mutex
	cfg              Config
	state            state
	store            *w.MemoryStore
	business         map[w.UnitID]w.Unit
	battleID         string
	fenced           error
	closed           bool
	memoryCandidates bool
}

func New(cfg Config, current []w.Unit, charges map[w.UnitID]int64) (*Campaign, error) {
	return newCampaign(cfg, current, charges, false)
}

func newCampaign(cfg Config, current []w.Unit, charges map[w.UnitID]int64, memoryCandidates bool) (*Campaign, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	original := slices.Clone(current)
	slices.SortFunc(original, compareUnits)
	if err := validateUnits(original); err != nil {
		return nil, err
	}
	units, baseline, err := w.FreshBattleUnits(original)
	if err != nil {
		return nil, err
	}
	if err := validateCombatRoster(units, cfg.CombatProfile, cfg.CombatSeed); err != nil {
		return nil, err
	}
	if len(charges) != len(units) {
		return nil, fmt.Errorf("skillbattle: each roster unit needs an explicit charge balance")
	}
	for _, u := range units {
		if _, ok := charges[u.ID]; !ok {
			return nil, fmt.Errorf("skillbattle: missing charges for %d", u.ID)
		}
	}
	control, err := skillcast.New(cfg.Program, charges)
	if err != nil {
		return nil, err
	}
	if _, err = control.Advance(baseline); err != nil {
		return nil, err
	}
	snapshot, err := sealControl(control, memoryCandidates)
	if err != nil {
		return nil, err
	}
	store, err := w.NewMemoryStore(units)
	if err != nil {
		return nil, err
	}
	c := &Campaign{cfg: cfg, store: store, memoryCandidates: memoryCandidates, business: make(map[w.UnitID]w.Unit, len(original)), battleID: rand.Text(), state: state{
		RuleID: combatRuleID(cfg.Program, cfg.CombatProfile), Units: units, Control: snapshot,
		CombatProfile: cfg.CombatProfile, CombatSeed: cfg.CombatSeed,
	}}
	for _, u := range original {
		c.business[u.ID] = u
	}
	return c, nil
}
func validateConfig(cfg Config) error {
	if err := w.ValidateCombatProfile(cfg.CombatProfile, cfg.CombatSeed); err != nil {
		return err
	}
	if cfg.Program == nil || cfg.Workers < 1 || cfg.Workers > 256 {
		return fmt.Errorf("skillbattle: program and 1..256 workers required")
	}
	return nil
}
func ruleID(p *skill.Program) string {
	return "worldtbs.skillvolley.v1." + skill.Inspect(p).Identity.GameplayDigest
}
func (c *Campaign) check() error {
	if c.closed {
		return fmt.Errorf("skillbattle: closed")
	}
	if c.fenced != nil {
		return errors.Join(ErrFenced, c.fenced)
	}
	return nil
}
func (c *Campaign) fence(err error) error {
	c.fenced = err
	_ = c.store.Close() // every Engine callback has already been joined
	c.state = state{}
	c.business = nil
	return errors.Join(ErrFenced, err)
}

// Step validates and prepares on a detached controller. Pure validation errors
// leave the encounter usable. Once execution starts, any calculation, wait or
// business commit error abandons this instance; there is no pending replay.
func (c *Campaign) Step(ctx context.Context, round Round) (Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.check(); err != nil {
		return Result{}, err
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("skillbattle: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	next, err := c.prepare(round)
	if err != nil {
		return Result{}, err
	}
	result := *next.candidate
	next.candidate = nil
	if len(result.Plan.Members) != 0 {
		engine, err := w.NewEngine(w.Config{RuleID: result.Plan.RuleID, CombatProfile: result.Plan.CombatProfile, Compute: volleyCompute, ZoneWorkers: c.cfg.Workers, ComputeWorkers: c.cfg.Workers, MaxActive: 1, MaxAttempts: 2}, c.store)
		if err != nil {
			return Result{}, c.fence(err)
		}
		run, err := engine.Submit(ctx, result.Plan)
		if err == nil {
			result.Outcomes, err = run.Wait(ctx)
		}
		engine.Close() // no old callbacks may survive into a new encounter
		if err != nil {
			return Result{}, c.fence(err)
		}
	}
	byID := make(map[w.UnitID]w.Outcome, len(result.Outcomes))
	for _, out := range result.Outcomes {
		byID[out.Unit.ID] = out
	}
	for id, after := range next.Control.Charges {
		if _, ok := byID[id]; !ok && after != c.state.Control.Charges[id] {
			return Result{}, c.fence(fmt.Errorf("skillbattle: charge changed without owner outcome %d", id))
		}
	}
	for _, out := range result.Outcomes {
		if err := ctx.Err(); err != nil {
			return Result{}, c.fence(err)
		}
		if c.cfg.Commit != nil {
			owned := out
			owned.Facts = slices.Clone(out.Facts)
			commit := OwnerCommit{BattleID: c.battleID, PlanID: result.Plan.ID, Before: c.business[out.Unit.ID], Outcome: owned,
				ChargeBefore: c.state.Control.Charges[out.Unit.ID], ChargeAfter: next.Control.Charges[out.Unit.ID]}
			if err := callCommit(ctx, c.cfg.Commit, commit); err != nil {
				return Result{}, c.fence(err)
			}
		}
	}
	next.Units = slices.Clone(next.Units)
	for i, u := range next.Units {
		if out, ok := byID[u.ID]; ok {
			next.Units[i] = out.Unit
			c.business[u.ID] = out.Unit
		}
	}
	next.ActiveEffects = cloneCastEffects(result.StartedEffects)
	c.state = next
	return cloneResult(result), nil
}
func callCommit(ctx context.Context, commit func(context.Context, OwnerCommit) error, owner OwnerCommit) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("skillbattle: business commit panic: %v", v)
		}
	}()
	return commit(ctx, owner)
}
func volleyCompute(ctx context.Context, task w.Task) (w.Hit, error) {
	hit, err := w.DefaultCompute(ctx, task)
	if err != nil {
		return w.Hit{}, err
	}
	if task.Key.Line&VolleyLine != 0 {
		switch task.Key.Phase {
		case w.Intercept:
			hit.Damage = 0
		case w.Clash:
			hit.Damage = min(w.MaxStat, hit.Damage*150/100)
		default:
			return w.Hit{}, fmt.Errorf("skillbattle: invalid volley phase")
		}
	}
	return hit, nil
}
func (c *Campaign) NextRound() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.check(); err != nil {
		return 0, err
	}
	if c.state.Control.Round >= math.MaxInt64 {
		return 0, fmt.Errorf("skillbattle: clock exhausted: %w", skillcast.ErrRound)
	}
	return c.state.Control.Round + 1, nil
}
func (c *Campaign) Units() []w.Unit {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.check() != nil {
		return nil
	}
	return slices.Clone(c.state.Units)
}
func (c *Campaign) Charge(id w.UnitID) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.check() != nil {
		return 0, false
	}
	amount, ok := c.state.Control.Charges[id]
	return amount, ok
}
func (c *Campaign) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.store.Close()
	c.state = state{}
	c.business = nil
}
func cloneResult(r Result) Result {
	r.Plan = clonePlan(r.Plan)
	r.StartedEffects = cloneCastEffects(r.StartedEffects)
	r.ReleasedEffects = cloneCastEffects(r.ReleasedEffects)
	r.CancelledEffects = cloneCastEffects(r.CancelledEffects)
	r.Outcomes = slices.Clone(r.Outcomes)
	for i := range r.Outcomes {
		r.Outcomes[i].Facts = slices.Clone(r.Outcomes[i].Facts)
	}
	r.Started, r.Released, r.Cancelled = slices.Clone(r.Started), slices.Clone(r.Released), slices.Clone(r.Cancelled)
	return r
}
