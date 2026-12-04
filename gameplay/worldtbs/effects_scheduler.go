package worldtbs

import (
	"context"
	"fmt"
)

// V2 uses one CPU task per independent front, not one task per root. Only pure
// private resolution and proof sealing run there. Owner-zone nodes publish
// exact projections afterwards. Parallelism is across fronts; throughput has
// not been performance-validated. The legacy/v1 dependency graph is unchanged.
func (e *Engine) buildEffectsGraph(x *execution, starts map[UnitID]Unit) []*dagNode {
	p := x.plan
	store := e.store.(EffectsStore)
	result := &dagNode{zone: p.Members[0].Zone, fast: true, collect: true}
	result.work = func(context.Context) error {
		rows, ok := e.store.Results(p.ID)
		if !ok {
			return fmt.Errorf("worldtbs: incomplete ledger result for %q", p.ID)
		}
		if _, err := checkPublished(p, rows, ok); err != nil {
			return err
		}
		result.result = sortedEngineResults(rows)
		return nil
	}
	for _, front := range effectsFronts(p) {
		f := front
		initial := make(map[UnitID]Unit, len(f.Members))
		for _, m := range f.Members {
			initial[m.ID] = starts[m.ID]
		}
		var expected map[UnitID]Outcome
		cpu := &dagNode{zone: f.Members[0].Zone, cpu: true}
		cpu.work = func(ctx context.Context) error {
			out, tape, err := resolveEffects(ctx, agendaCopy(f), initial, e.computeHit)
			if err != nil {
				return err
			}
			if _, err := checkPublished(f, out, true); err != nil {
				return err
			}
			expected = make(map[UnitID]Outcome, len(out))
			for _, o := range out {
				expected[o.Unit.ID] = cloneEffectsOutcome(o)
			}
			// Independent proof validation protects publication within this run;
			// it is not a persistent checkpoint or a restart protocol.
			return store.SealEffects(p.ID, EffectsSettlement{Front: f.Members[0].ID, Proposals: tape})
		}
		for _, m := range f.Members {
			id := m.ID
			n := &dagNode{zone: m.Zone, fast: true, after: []*dagNode{cpu}}
			n.work = func(context.Context) error {
				out, ok := expected[id]
				if !ok {
					return fmt.Errorf("worldtbs: missing effects owner projection %d", id)
				}
				return e.store.Commit(p.ID, out)
			}
			result.after = append(result.after, n)
		}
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
