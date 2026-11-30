package worldtbs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// Failed validation must leave the missing half missing. A fully receipted
// unrelated fight must not be computed again (even just for comparison).
func TestEnginePartialRecoveryChecksExistingReceiptBeforePublishing(t *testing.T) {
	us := []Unit{engineUnit(1, 1, 1), engineUnit(2, 2, 2), engineUnit(3, 3, 1), engineUnit(4, 4, 2)}
	p := enginePlan("partial-check", us, engineLine(1, 1, 2), engineLine(2, 3, 4))
	s := engineStore(t, us)
	if _, err := s.Begin(p); err != nil {
		t.Fatal(err)
	}
	// Mixed front (1->2): defender's receipt only. Finished front (3->4): both.
	for _, id := range []UnitID{2, 3, 4} {
		u := us[id-1]
		u.Round = 1
		var fs []Fact
		if id%2 == 0 {
			u.HP -= 4
			fs = []Fact{{Round: 1, Unit: id, Phase: Clash, Kind: FactDamage, Source: id - 1, Line: uint64(id / 2), Amount: 4}}
		}
		if err := s.Commit(p.ID, Outcome{Unit: u, Facts: fs}); err != nil {
			t.Fatal(err)
		}
	}
	// Prove that replay compares old receipts, not the defender's current state.
	next := enginePlan("later", us[1:2])
	next.Round = 2
	next.Members[0].MoveTo = 9
	ordinary := engineStart(t, engineConfig(nil), s)
	if _, err := engineWait(t, engineSubmit(t, ordinary, next)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var diverge atomic.Bool
	diverge.Store(true)
	wrapped := engineStart(t, engineConfig(func(ctx context.Context, q Task) (Hit, error) {
		calls.Add(1)
		if q.Key.Line == 2 {
			return Hit{}, errors.New("recomputed settled independent front")
		}
		h, err := DefaultCompute(ctx, q)
		if diverge.Load() {
			h.Damage++
		}
		return h, err
	}), s)
	if _, err := engineWait(t, engineSubmit(t, wrapped, p)); err == nil {
		t.Fatal("divergent receipt accepted")
	}
	if rows, all := s.Results(p.ID); all || len(rows) != 3 {
		t.Fatal("missing source published before mismatch detected", rows, all)
	}
	diverge.Store(false)
	if _, err := engineWait(t, engineSubmit(t, wrapped, p)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("unnecessary replay calls", calls.Load())
	}
	if u, _ := s.Lookup(2); u.Round != 2 || u.Zone != 9 || u.Epoch != 2 || u.HP != 16 {
		t.Fatal("replay rewound newer unit", u)
	}
}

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
