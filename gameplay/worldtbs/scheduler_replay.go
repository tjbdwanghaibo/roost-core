package worldtbs

import "context"

type replayGroup struct {
	complete bool
	verify   *dagNode // only for a front with BOTH receipts and missing participants
}

// Only a partial replay needs this O(members + orders) pass over its sealed
// inputs. Fronts are the connected components of that manifest's directed lines
// ignoring direction; no store scan, no dependency between disconnected fronts.
func recoveryGroups(p Plan, published map[UnitID]bool) map[UnitID]*replayGroup {
	if len(published) == 0 {
		return nil
	}
	adjacent := make(map[UnitID][]UnitID, len(p.Members))
	for _, o := range p.Orders {
		adjacent[o.Source] = append(adjacent[o.Source], o.Target)
		adjacent[o.Target] = append(adjacent[o.Target], o.Source)
	}
	groups := make(map[UnitID]*replayGroup, len(p.Members))
	var frontier []UnitID
	for _, m := range p.Members {
		if groups[m.ID] != nil {
			continue
		}
		g := &replayGroup{}
		groups[m.ID] = g
		frontier = append(frontier[:0], m.ID)
		receipts := 0
		for i := 0; i < len(frontier); i++ {
			id := frontier[i]
			if published[id] {
				receipts++
			}
			for _, other := range adjacent[id] {
				if groups[other] == nil {
					groups[other] = g
					frontier = append(frontier, other)
				}
			}
		}
		g.complete = receipts == len(frontier)
		if receipts > 0 && !g.complete {
			g.verify = &dagNode{zone: m.Zone, fast: true, work: func(context.Context) error { return nil }}
		}
	}
	return groups
}
