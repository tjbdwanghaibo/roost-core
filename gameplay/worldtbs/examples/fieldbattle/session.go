package fieldbattle

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"sync"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Session is a single-owner, in-process encounter. Step seals one proposal and
// publishes host state ONLY after all its engine receipts. Execution failures
// end this encounter after workers drain; Step never resumes an old proposal.
// Replay below is an offline deterministic calculation, not restart recovery.
type Session struct {
	in      Input
	cat     catalog
	units   map[w.UnitID]w.Unit // confirmed prefix only, never partial store.Lookup
	charges map[w.UnitID]uint16
	pending []Cast
	index   int
	failed  error
	store   w.SnapshotStore
	engine  *w.Engine
	obs     *observations
	closed  bool
}
type observation struct {
	sourceHP, targetHP int64
	hit                w.Hit
}
type observations struct {
	mu    sync.Mutex
	byKey map[w.TaskKey]observation
}

func (o *observations) compute(ctx context.Context, t w.Task) (w.Hit, error) {
	h, err := Compute(ctx, t)
	if err == nil {
		o.mu.Lock()
		o.byKey[t.Key] = observation{t.Source.HP, t.Target.HP, h}
		o.mu.Unlock()
	}
	return h, err
}

type proposal struct {
	trace RoundTrace
	due   map[uint64]Cast
}

func NewSession(in Input, workers int) (*Session, error) {
	return newSession(in, workers, func(seeds []w.Unit) (w.SnapshotStore, error) { return w.NewMemoryStore(seeds) })
}
func newSession(in Input, workers int, open func([]w.Unit) (w.SnapshotStore, error)) (*Session, error) {
	in = cloneInput(in)
	c, err := inspect(in)
	if err != nil {
		return nil, err
	}
	s := &Session{in: in, cat: c, units: map[w.UnitID]w.Unit{}, charges: map[w.UnitID]uint16{}, obs: &observations{byKey: map[w.TaskKey]observation{}}}
	seeds := make([]w.Unit, 0, len(c.ids))
	for _, id := range c.ids {
		v := c.seeds[id]
		s.units[id] = v.Unit
		s.charges[id] = v.Charges
		seeds = append(seeds, v.Unit)
	}
	store, err := open(seeds)
	if err != nil {
		return nil, err
	}
	s.store = store
	s.engine, err = w.NewEngine(w.Config{RuleID: RuleID, Compute: s.obs.compute, ZoneWorkers: workers, ComputeWorkers: workers, MaxActive: 1, MaxAttempts: 2}, store)
	if err != nil {
		return nil, err
	}
	return s, nil
}
func (s *Session) Close() {
	if !s.closed {
		s.closed = true
		s.engine.Close()
		if closer, ok := s.store.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
		s.store = nil
		s.units, s.charges, s.pending = nil, nil, nil
		s.obs.mu.Lock()
		s.obs.byKey = nil
		s.obs.mu.Unlock()
	}
}

// Pending returns a copy of paid casts not yet retired by a confirmed round.
func (s *Session) Pending() []Cast { return slices.Clone(s.pending) }

func (s *Session) prepare() (*proposal, error) {
	r := cloneRound(s.in.Rounds[s.index])
	round := uint64(s.index + 1)
	d := &proposal{trace: RoundTrace{Round: round, Input: r, PendingBefore: s.Pending()}, due: map[uint64]Cast{}}
	tr := &d.trace
	p := w.Plan{ID: fmt.Sprintf("field-%d", round), Round: round, RuleID: RuleID}
	unavailable := map[w.UnitID]bool{}
	for _, id := range r.Unavailable {
		unavailable[id] = true
	}
	reason := func(id w.UnitID) string {
		switch {
		case s.cat.seeds[id].ReceivedAt > r.Cutoff:
			return "not-arrived"
		case s.units[id].HP == 0:
			return "dead"
		case unavailable[id]:
			return "withdrawn"
		default:
			return ""
		}
	}
	for _, id := range s.cat.ids {
		at := s.cat.seeds[id].ReceivedAt
		if at > r.Cutoff {
			tr.Waiting = append(tr.Waiting, id)
		} else if s.index == 0 || at > s.in.Rounds[s.index-1].Cutoff {
			tr.Arrived = append(tr.Arrived, id)
		}
		if reason(id) == "" {
			u := s.units[id]
			p.Members = append(p.Members, w.Member{ID: id, Zone: u.Zone, Epoch: u.Epoch})
		}
	}
	reserved := map[slot]bool{}
	for _, cast := range s.pending {
		if cast.DueRound != round {
			return nil, fmt.Errorf("fieldbattle: unexpected due round %+v", cast)
		}
		reserved[slot{cast.Source, cast.Slot}] = true // cancellation isn't a free replacement action
		why := ""
		if v := reason(cast.Source); v != "" {
			why = "source-" + v
		} else if v := reason(cast.Target); v != "" {
			why = "target-" + v
		}
		if why != "" {
			tr.CastEvents = append(tr.CastEvents, CastEvent{cast, "cancelled", why})
			continue
		}
		d.due[cast.Line] = cast
		p.Orders = append(p.Orders, w.Order{Line: cast.Line, Slot: cast.Slot, Phase: w.Clash, Source: cast.Source, Target: cast.Target})
	}
	cmds := slices.Clone(r.Commands)
	slices.SortFunc(cmds, orderCommand)
	allocated := map[w.UnitID]uint16{}
	for _, cmd := range cmds {
		choice := Choice{Source: cmd.Source, Slot: cmd.Slot}
		switch {
		case reserved[slot{cmd.Source, cmd.Slot}]:
			choice.Reason = "reserved-by-cast"
		case reason(cmd.Source) != "":
			choice.Reason = "source-" + reason(cmd.Source)
		case cmd.Lines[0]&DelayedLine != 0 && allocated[cmd.Source] >= s.charges[cmd.Source]:
			choice.Reason = "no-charge"
		default:
			var best Front
			for _, line := range cmd.Lines {
				f := s.cat.fronts[line]
				if reason(f.Target) != "" || s.units[f.Target].Faction == s.units[f.Source].Faction {
					continue
				}
				if best.Line == 0 || cmp.Or(cmp.Compare(s.units[f.Target].HP, s.units[best.Target].HP), cmp.Compare(f.Target, best.Target), cmp.Compare(line, best.Line)) < 0 {
					best = f
				}
			}
			if best.Line == 0 {
				choice.Reason = "no-eligible-enemy"
				break
			}
			choice.Line, choice.Target, choice.Reason = best.Line, best.Target, "lowest-committed-hp"
			if best.Line&DelayedLine != 0 {
				allocated[cmd.Source]++
			}
			p.Orders = append(p.Orders, w.Order{Line: best.Line, Slot: best.Slot, Phase: best.Phase, Source: best.Source, Target: best.Target})
		}
		tr.Choices = append(tr.Choices, choice)
	}
	if len(p.Members) != 0 {
		var err error
		tr.Plan, err = w.NormalizePlan(p)
		if err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Step returns io.EOF at the end of a complete tape. An unfinished tape is
// an error, not a silent discard of the last paid cast. If nobody is eligible,
// the round is a host-only cutoff (zero Plan), with no invented hit or receipt.
func (s *Session) Step(ctx context.Context) (RoundTrace, error) {
	if s.failed != nil {
		return RoundTrace{}, s.failed
	}
	if s.closed || ctx == nil {
		return RoundTrace{}, fmt.Errorf("fieldbattle: closed session or nil context")
	}
	if err := ctx.Err(); err != nil {
		return RoundTrace{}, err
	}
	if s.index == len(s.in.Rounds) {
		if len(s.pending) != 0 {
			return RoundTrace{}, fmt.Errorf("fieldbattle: tape ends with %d unresolved cast(s)", len(s.pending))
		}
		return RoundTrace{}, io.EOF
	}
	d, err := s.prepare()
	if err != nil {
		return RoundTrace{}, err
	}
	var rows []w.Outcome
	if len(d.trace.Plan.Members) > 0 {
		run, err := s.engine.Submit(ctx, d.trace.Plan)
		if err == nil {
			rows, err = run.Wait(ctx)
		}
		if err != nil {
			s.failed = fmt.Errorf("%w: %w", w.ErrBattleEnded, err)
			s.Close()
			return RoundTrace{}, s.failed
		}
	}
	tr := s.confirm(d, rows)
	s.index++
	return tr, nil
}

func (s *Session) confirm(d *proposal, rows []w.Outcome) RoundTrace {
	tr := d.trace
	tr.Outcomes = rows
	type losses struct{ shield, hp int64 }
	damage := map[uint64]losses{}
	for _, row := range rows {
		s.units[row.Unit.ID] = row.Unit
		for _, f := range row.Facts {
			v := damage[f.Line]
			switch f.Kind {
			case w.FactDamage:
				v.hp += f.Amount
			case w.FactShield:
				v.shield += f.Amount
			default:
				continue
			}
			damage[f.Line] = v
		}
	}
	s.obs.mu.Lock()
	observed := s.obs.byKey
	s.obs.byKey = map[w.TaskKey]observation{}
	s.obs.mu.Unlock()
	for _, o := range tr.Plan.Orders {
		a := Attack{Order: o, Skill: skill(o.Line, o.Phase), Status: "not-fired-prior-phase-death"}
		key := w.TaskKey{Plan: tr.Plan.ID, Round: tr.Round, Phase: o.Phase, Line: o.Line}
		seen, fired := observed[key]
		if fired {
			a.Status = "fired"
			a.SourceHP, a.TargetHP = seen.sourceHP, seen.targetHP
			a.Hit = &seen.hit
			a.ShieldLoss, a.HPLoss = damage[o.Line].shield, damage[o.Line].hp
		}
		tr.Attacks = append(tr.Attacks, a)
		if cast, ok := d.due[o.Line]; ok {
			if fired {
				tr.CastEvents = append(tr.CastEvents, CastEvent{cast, "released", ""})
			} else {
				tr.CastEvents = append(tr.CastEvents, CastEvent{cast, "cancelled", "prior-phase-death"})
			}
		} else if a.Skill == "windup" && fired {
			cast := Cast{CastRound: tr.Round, DueRound: tr.Round + 1, Source: o.Source, Target: o.Target, Line: o.Line, Slot: o.Slot, Cost: 1}
			s.charges[o.Source] -= cast.Cost
			tr.PendingAfter = append(tr.PendingAfter, cast)
			tr.CastEvents = append(tr.CastEvents, CastEvent{cast, "queued", ""})
		}
	}
	for _, id := range s.cat.ids {
		if s.cat.seeds[id].Charges > 0 {
			tr.Balances = append(tr.Balances, Balance{id, s.charges[id]})
		}
	}
	s.pending = slices.Clone(tr.PendingAfter)
	return tr
}

// Run executes the supplied tape from seeds. On failure it returns the input
// and only the fully confirmed prefix, never a speculative next-round state.
func Run(ctx context.Context, in Input, workers int) (Trace, error) {
	tr := Trace{Input: cloneInput(in)}
	s, err := NewSession(in, workers)
	if err != nil {
		return tr, err
	}
	defer s.Close()
	for {
		r, err := s.Step(ctx)
		if err == io.EOF {
			return tr, nil
		}
		if err != nil {
			return tr, err
		}
		tr.Rounds = append(tr.Rounds, r)
	}
}

// Replay recomputes the tape on a fresh store; no prior trace is trusted.
func Replay(ctx context.Context, in Input, workers int) (Trace, error) { return Run(ctx, in, workers) }
