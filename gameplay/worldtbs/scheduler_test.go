package worldtbs

import (
	"context"
	"testing"
	"time"
)

// Failed validation must leave the missing half missing. A fully receipted
// unrelated fight must not be computed again (even just for comparison).

// Deliberately create a ready backlog, THEN admit a second run so a fast test
// cannot pass just because the hot callbacks all finished during Submit.
func TestEngineRoundRobinAdmitsFarComputeAndCommitAmidHotBacklog(t *testing.T) {
	const count = 24
	hotUnits := []Unit{engineUnit(100, 2, 2)}
	hotUnits[0].City = true
	var orders []Order
	for i := 1; i <= count; i++ {
		id := UnitID(i)
		hotUnits = append(hotUnits, engineUnit(id, 1, 1))
		orders = append(orders, Order{Line: uint64(i), Phase: Siege, Slot: 1, Source: id, Target: 100})
	}
	coldUnits := []Unit{engineUnit(201, 3, 1), engineUnit(202, 4, 2)}
	s := engineStore(t, append(hotUnits, coldUnits...))
	starts := make(chan string, 1)
	permit := make(chan struct{})
	defer closeIfOpen(permit)
	cfg := engineConfig(func(ctx context.Context, q Task) (Hit, error) {
		select {
		case starts <- q.Key.Plan:
		case <-ctx.Done():
			return Hit{}, ctx.Err()
		}
		select {
		case <-permit:
		case <-ctx.Done():
			return Hit{}, ctx.Err()
		}
		return DefaultCompute(ctx, q)
	})
	cfg.ComputeWorkers = 1
	e := engineStart(t, cfg, s)
	hot := enginePlan("hot", hotUnits, orders...)
	cold := enginePlan("cold", coldUnits, engineLine(1000, 201, 202))
	engineSubmit(t, e, hot)
	if name := engineReceive(t, starts); name != "hot" {
		t.Fatal(name)
	}
	cr := engineSubmit(t, e, cold)
	// Ensure the cold run actually has a ready CPU node before testing its turn.
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.Lock()
		x := e.active[cold.ID]
		ready := e.compute.index[x] != nil
		e.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cold dispatch stuck behind hot compute")
		}
		time.Sleep(time.Millisecond)
	}
	seen := false
	for i := 0; i < 2; i++ {
		permit <- struct{}{}
		if engineReceive(t, starts) == cold.ID {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("new run starved behind hot backlog")
	}
	permit <- struct{}{}
	engineReceive(t, starts) // next hot callback is blocked
	if _, err := engineWait(t, cr); err != nil {
		t.Fatal(err)
	}
	if rows, all := s.Results(hot.ID); all || len(rows) != 0 {
		t.Fatal("hot front published without its required line", rows)
	}
}

func TestPoolRunAndZoneRotationIsWorkConserving(t *testing.T) {
	e := &Engine{}
	e.zones = []*readyPool{e.newPool()}
	e.compute = e.newPool()
	a, b := &execution{}, &execution{}
	add := func(x *execution, z ZoneID, count int) {
		for i := 0; i < count; i++ {
			e.enqueueLocked(x, &dagNode{zone: z, task: &Task{Source: Unit{HP: 1}, Target: Unit{HP: 1}}})
		}
	}
	add(a, 1, 100)
	add(a, 2, 100)
	add(b, 3, 100)
	for _, want := range []ZoneID{1, 3, 2, 3, 1, 3, 2, 3} {
		_, n := e.compute.take()
		if n == nil || n.zone != want {
			t.Fatalf("want ready zone %d, got %v", want, n)
		}
	}
	for i := 0; i < 292; i++ {
		_, n := e.compute.take()
		if n == nil {
			t.Fatal("idle despite ready work")
		}
	}
	if x, n := e.compute.take(); x != nil || n != nil || len(e.compute.index) != 0 {
		t.Fatal("empty queue retained run", x, n)
	}
}
