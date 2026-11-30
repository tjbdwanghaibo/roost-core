package worldtbs

import (
	"context"
	"errors"
	"fmt"
)

// Graph construction is private to Submit. Dependency counts and ready edges
// are subsequently touched only under Engine.mu, establishing the happens-before
// edge from each writer to its readers. The combat data itself needs no locks.
type dagNode struct {
	zone, dispatchTo      ZoneID
	task                  *Task // live compute goes to the shared CPU pool, never a zone lane
	fast, collect, needed bool
	work                  func(context.Context) error
	after, next           []*dagNode
	wait                  int
	result                []Outcome
}
type ownerGraph struct {
	member Member
	start  phaseFrame
	stages []*stageGraph
	// 只在 Config.DirectSiegeCommit 打开时使用。Siege 相的出击方不建本相 stage：本相无人
	// 来袭、城市不反击，主击与反击归并都是恒等。提交的前驱在此显式列出：前相端点（如有），
	// 再按出线顺序列每个目标的主击。
	direct []*dagNode
}

func (o *ownerGraph) last() *stageGraph {
	if l := len(o.stages); l > 0 {
		return o.stages[l-1]
	}
	return nil
}

type stageGraph struct {
	owner                     *ownerGraph
	phase                     Phase
	prev                      *stageGraph
	primary, returns          dagNode
	incoming, outgoing        []*lineGraph
	middle, end               phaseFrame
	primaryFacts, returnFacts []Fact
	counter                   *Hit
}
type lineGraph struct {
	task   Task
	hit    Hit
	target *stageGraph
}

func (s *stageGraph) before() phaseFrame {
	if s.prev != nil {
		return s.prev.end
	}
	return s.owner.start
}
func (n *dagNode) afterPrior(s *stageGraph) {
	if s.prev != nil {
		n.after = append(n.after, &s.prev.returns)
	}
}

// 只建封口清单上的依赖：前相端点 -> 源区派线 -> 纯计算 -> 目标区主击归并
// -> 源区归并已选反击。没有入线/出线的相直接沿用上一快照；双向攻击不会成环。
func (e *Engine) buildGraph(x *execution, starts map[UnitID]Unit, published map[UnitID]bool) []*dagNode {
	p := x.plan
	groups := recoveryGroups(p, published)
	owners := make(map[UnitID]*ownerGraph, len(p.Members))
	factions := make(map[UnitID]int32, len(p.Members))
	for _, m := range p.Members {
		if g := groups[m.ID]; g != nil && g.complete {
			continue // a fully receipted front needs no stage/line graph
		}
		u := starts[m.ID]
		u.Round = p.Round
		owners[m.ID] = &ownerGraph{member: m, start: phaseFrame{Unit: u}}
		factions[m.ID] = u.Faction
	}
	pos := 0
	for phase := Intercept; phase <= Siege; phase++ {
		stageFor := func(id UnitID) *stageGraph {
			o := owners[id]
			prev := o.last()
			if prev != nil && prev.phase == phase {
				return prev
			}
			s := &stageGraph{owner: o, phase: phase, prev: prev}
			o.stages = append(o.stages, s)
			s.primary = dagNode{zone: o.member.Zone, fast: true}
			s.primary.afterPrior(s)
			s.primary.work = func(context.Context) error {
				hits := make([]Hit, 0, len(s.incoming))
				for _, l := range s.incoming {
					hits = append(hits, l.hit)
				}
				var err error
				s.middle, s.primaryFacts, s.counter, err = foldPrimary(s.before(), phase, hits, factions)
				return err
			}
			s.returns = dagNode{zone: o.member.Zone, fast: true, after: []*dagNode{&s.primary}}
			s.returns.work = func(context.Context) error {
				var hits []Hit
				for _, l := range s.outgoing {
					if h := l.target.counter; h != nil && h.Key == l.task.Key {
						hits = append(hits, *h)
					}
				}
				var err error
				s.end, s.returnFacts, err = foldReturns(s.middle, phase, hits)
				return err
			}
			return s
		}
		for pos < len(p.Orders) && p.Orders[pos].Phase == phase {
			o := p.Orders[pos]
			pos++
			if g := groups[o.Source]; g != nil && g.complete {
				continue
			}
			so, t := owners[o.Source], stageFor(o.Target)
			// ValidateRoster：城市不出击，且只在 Siege 相被攻击。所以 Siege 的出击方
			// 本相不会成为目标，也等不到反击；开关打开时不给它建本相 stage。
			prior := so.last()
			var s *stageGraph
			if !e.cfg.DirectSiegeCommit || phase != Siege || so.start.Unit.City || !t.owner.start.Unit.City {
				s = stageFor(o.Source)
				prior = s.prev
			}
			l := &lineGraph{target: t}
			l.task.Key = TaskKey{Plan: p.ID, Round: p.Round, Phase: phase, Line: o.Line}
			dispatch := &dagNode{zone: so.member.Zone, dispatchTo: t.owner.member.Zone, work: func(context.Context) error {
				from := so.start
				if prior != nil {
					from = prior.end
				}
				l.task.Source, l.task.Target = from.Unit, t.before().Unit
				return nil
			}}
			if prior != nil {
				dispatch.after = append(dispatch.after, &prior.returns)
			}
			dispatch.afterPrior(t)
			cpu := &dagNode{zone: t.owner.member.Zone, task: &l.task, after: []*dagNode{dispatch}}
			cpu.work = func(ctx context.Context) error {
				var err error
				l.hit, err = e.computeHit(ctx, l.task)
				return err
			}
			t.incoming = append(t.incoming, l)
			t.primary.after = append(t.primary.after, cpu)
			if s != nil {
				s.outgoing = append(s.outgoing, l)
				s.returns.after = append(s.returns.after, &t.primary)
				continue
			}
			if len(so.direct) == 0 && prior != nil {
				so.direct = append(so.direct, &prior.returns)
			}
			so.direct = append(so.direct, &t.primary)
		}
	}
	// Completely published fronts need no worker. A partially published front
	// reconstructs from its original starts; its old receipts must match before
	// this front publishes missing ones. Other fronts have no such dependency.
	planID := p.ID
	result := &dagNode{zone: p.Members[0].Zone, fast: true, collect: true}
	result.work = func(context.Context) error {
		rows, ok := e.store.Results(p.ID)
		if !ok {
			return fmt.Errorf("worldtbs: missing final receipts for %q", p.ID)
		}
		if _, err := checkPublished(p, rows, ok); err != nil {
			return err
		}
		result.result = sortedEngineResults(rows)
		return nil
	}
	for _, m := range p.Members {
		g := groups[m.ID]
		if g != nil && g.complete {
			continue
		}
		o := owners[m.ID]
		n := &dagNode{zone: m.Zone, fast: true, work: func(context.Context) error { return e.commitOwner(planID, o) }}
		if len(o.direct) > 0 {
			n.after = o.direct
		} else if last := o.last(); last != nil {
			n.after = []*dagNode{&last.returns}
		}
		if g != nil && g.verify != nil {
			if published[m.ID] {
				// The store checks equality, without reinstalling the old state.
				g.verify.after = append(g.verify.after, n)
				continue
			}
			n.after = append(n.after, g.verify)
		}
		result.after = append(result.after, n)
	}
	var roots []*dagNode
	var visit func(*dagNode)
	visit = func(n *dagNode) {
		if n.needed {
			return
		}
		n.needed = true
		n.wait = len(n.after)
		if n.wait == 0 {
			roots = append(roots, n)
		}
		for _, d := range n.after {
			visit(d)
			d.next = append(d.next, n)
		}
		n.after = nil
	}
	visit(result)
	return roots
}

func (e *Engine) commitOwner(plan string, o *ownerGraph) error {
	u := o.start.Unit
	var facts []Fact
	for _, s := range o.stages {
		u = s.end.Unit
		facts = append(facts, s.primaryFacts...)
		facts = append(facts, s.returnFacts...)
	}
	// Handoff is a boundary operation, even if a troop died this round.
	if m := o.member; m.MoveTo != 0 && m.MoveTo != m.Zone {
		u.Zone = m.MoveTo
		u.Epoch++
	} // overflow rejected by ValidateRoster
	return e.store.Commit(plan, Outcome{Unit: u, Facts: facts})
}

func (e *Engine) computeHit(ctx context.Context, t Task) (Hit, error) {
	if t.Source.HP == 0 || t.Target.HP == 0 {
		return Hit{Key: t.Key, Source: t.Source.ID, Target: t.Target.ID}, nil
	}
	var err error
	for attempt := 0; attempt < e.cfg.MaxAttempts; attempt++ {
		if err = ctx.Err(); err != nil {
			return Hit{}, err
		}
		var h Hit
		h, err = e.cfg.Compute(ctx, t)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				break
			}
			continue
		}
		if h.Key != t.Key || h.Source != t.Source.ID || h.Target != t.Target.ID || h.Damage < 0 || h.Damage > MaxStat {
			return Hit{}, fmt.Errorf("worldtbs: invalid hit for plan %q line %d", t.Key.Plan, t.Key.Line)
		}
		return h, nil
	}
	return Hit{}, fmt.Errorf("worldtbs: compute %q line %d: %w", t.Key.Plan, t.Key.Line, err)
}
