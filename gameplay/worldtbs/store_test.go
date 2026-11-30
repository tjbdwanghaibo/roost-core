package worldtbs

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
)

type contractLedger interface {
	SnapshotStore
	PendingPlans() []Plan
}

func ledgerFixture() ([]Unit, Plan, Outcome, Outcome) {
	a := Unit{ID: 1, Zone: 1, Epoch: 1, HP: 20, Power: 7, Faction: 1, Actions: 1}
	b := Unit{ID: 2, Zone: 2, Epoch: 3, HP: 8, Shield: 2, Counter: 3, Faction: 2}
	c := Unit{ID: 3, Zone: 3, Epoch: 1, HP: 1, Faction: 1}
	p := Plan{ID: "first", RuleID: "custom.v1", Round: 7, Members: []Member{{ID: 3, Zone: 3, Epoch: 1}, {ID: 2, Zone: 2, Epoch: 3, MoveTo: 4}, {ID: 1, Zone: 1, Epoch: 1}}, Orders: []Order{{Line: 27, Slot: 1, Phase: Clash, Source: 1, Target: 2}}}
	seeds := []Unit{a, b, c}
	a.Round = 7
	a.HP -= 3
	b.Round = 7
	b.Zone = 4
	b.Epoch++
	b.HP -= 5
	b.Shield = 0
	attacker := Outcome{Unit: a, Facts: []Fact{{Round: 7, Phase: Clash, Line: 27, Source: 2, Unit: 1, Kind: FactCounterDamage, Amount: 3}}}
	defender := Outcome{Unit: b, Facts: []Fact{{Round: 7, Phase: Clash, Line: 27, Source: 1, Unit: 2, Kind: FactShield, Amount: 2}, {Round: 7, Phase: Clash, Line: 27, Source: 1, Unit: 2, Kind: FactDamage, Amount: 5}}}
	return seeds, p, attacker, defender
}
func exerciseLedger(t *testing.T, s contractLedger, seeds []Unit, p Plan, attacker, defender Outcome) {
	t.Helper()
	if err := s.Commit(p.ID, defender); err == nil {
		t.Fatal("unadmitted commit")
	}
	starts, err := s.Begin(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(starts[2], seeds[1]) {
		t.Fatal(starts)
	}
	delete(starts, 2)
	// The caller's manifest and every getter are detached from the frozen plan.
	p.Orders[0].Line = 55
	p.Members[0].ID = 99
	q := s.PendingPlans()[0]
	if q.Orders[0].Line != 27 || q.Members[0].ID != 1 {
		t.Fatal("aliased or noncanonical manifest", q)
	}
	p = q
	p.Orders = slices.Clone(q.Orders)
	p.Members = slices.Clone(q.Members)
	q.Orders[0].Line = 66
	for _, change := range []func(*Plan){func(x *Plan) { x.RuleID = "custom.v2" }, func(x *Plan) { x.Orders[0].Line++ }, func(x *Plan) { x.Members[1].MoveTo++ }, func(x *Plan) { x.Round++ }} {
		x := p
		x.Orders = slices.Clone(p.Orders)
		x.Members = slices.Clone(p.Members)
		change(&x)
		if _, err = s.Begin(x); err == nil {
			t.Fatal("changed sealed plan accepted", x)
		}
	}
	x := p
	x.ID = "overlap"
	if _, err = s.Begin(x); err == nil {
		t.Fatal("reservation lost")
	}
	slices.Reverse(p.Members)
	if _, err = s.Begin(p); err != nil {
		t.Fatal("reordered manifest", err)
	}
	for _, change := range []func(*Outcome){func(o *Outcome) { o.Unit.Zone++ }, func(o *Outcome) { o.Unit.Epoch++ }, func(o *Outcome) { o.Unit.ID = 55 }, func(o *Outcome) { o.Unit.Round++ }, func(o *Outcome) { o.Unit.Actions++ }, func(o *Outcome) { o.Unit.Power++ }, func(o *Outcome) { o.Unit.Counter++ }, func(o *Outcome) { o.Unit.City = true }, func(o *Outcome) { o.Unit.Faction++ }, func(o *Outcome) { o.Unit.HP++ }, func(o *Outcome) { o.Facts[0].Line++ }, func(o *Outcome) { o.Facts[0].Phase++ }, func(o *Outcome) { o.Facts[0].Source++ }, func(o *Outcome) { o.Facts[0].Unit++ }, func(o *Outcome) { o.Facts[0].Round++ }, func(o *Outcome) { o.Facts[0].Kind = "mint" }, func(o *Outcome) { o.Facts[0].Amount++ }, func(o *Outcome) { slices.Reverse(o.Facts) }, func(o *Outcome) { o.Facts = append(o.Facts, o.Facts[1]) }} {
		bad := defender
		bad.Facts = slices.Clone(bad.Facts)
		change(&bad)
		if err = s.Commit(p.ID, bad); err == nil {
			t.Fatal("accepted unauthorized/malformed receipt", bad)
		}
	}
	if got, _ := s.Lookup(2); got != seeds[1] {
		t.Fatal("partial mutation", got)
	}
	if rows, done := s.Results(p.ID); len(rows) != 0 || done {
		t.Fatal(rows, done)
	}
	if err = s.Commit(p.ID, defender); err != nil {
		t.Fatal(err)
	}
	defender.Facts[0].Amount = 100
	rows, done := s.Results(p.ID)
	if len(rows) != 1 || done || rows[0].Facts[0].Amount != 2 {
		t.Fatal(rows, done)
	}
	rows[0].Facts[0].Amount = 90
	if err = s.Commit(p.ID, defender); err == nil {
		t.Fatal("divergent receipt accepted")
	}
	defender.Facts[0].Amount = 2
	next := Plan{ID: "next", Round: 8, Members: []Member{{ID: 2, Zone: 4, Epoch: 4}}}
	wrong := next
	wrong.Members = []Member{{ID: 2, Zone: 2, Epoch: 3}}
	if _, err = s.Begin(wrong); err == nil {
		t.Fatal("accepted stale route")
	}
	fresh, err := s.Begin(next)
	if err != nil || fresh[2] != defender.Unit {
		t.Fatal("did not release individual participant", fresh, err)
	}
	u := fresh[2]
	u.Round++
	if err = s.Commit(next.ID, Outcome{Unit: u}); err != nil {
		t.Fatal(err)
	}
	pending := s.PendingPlans()
	if len(pending) != 1 || pending[0].ID != p.ID {
		t.Fatal(pending)
	}
	orig, err := s.Begin(p)
	if err != nil || orig[2] != seeds[1] {
		t.Fatal("replay did not start from genesis seat", orig, err)
	}
	if err = s.Commit(p.ID, defender); err != nil {
		t.Fatal(err)
	}
	if latest, _ := s.Lookup(2); latest != u {
		t.Fatal("historical duplicate rolled back state", latest)
	}
	if err = s.Commit(p.ID, attacker); err != nil {
		t.Fatal(err)
	}
	idle := seeds[2]
	idle.Round = p.Round
	if err = s.Commit(p.ID, Outcome{Unit: idle}); err != nil {
		t.Fatal(err)
	}
	rows, done = s.Results(p.ID)
	if !done || len(rows) != 3 || rows[0].Unit.ID != 1 || rows[1].Unit.ID != 2 || rows[2].Unit.ID != 3 || rows[1].Facts[0].Amount != 2 || len(s.PendingPlans()) != 0 {
		t.Fatal(rows)
	}
}
func TestLedgerStoreContract(t *testing.T) {
	for _, backend := range []string{"memory", "file"} {
		t.Run(backend, func(t *testing.T) {
			seeds, p, a, b := ledgerFixture()
			var s contractLedger
			var err error
			if backend == "file" {
				f, e := OpenFileStore(t.TempDir(), seeds)
				if e != nil {
					t.Fatal(e)
				}
				defer f.Close()
				s = f
			} else {
				s, err = NewMemoryStore(seeds)
				if err != nil {
					t.Fatal(err)
				}
			}
			exerciseLedger(t, s, seeds, p, a, b)
		})
	}
}
func TestLedgerAdmissionBudgetReservesEveryReceipt(t *testing.T) {
	seeds, p, a, b := ledgerFixture()
	s, err := NewMemoryStore(seeds)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Begin(p); err != nil {
		t.Fatal(err)
	}
	s.limit = s.charged // precisely full, including the pending plan
	if err = s.Commit(p.ID, b); err != nil {
		t.Fatal(err)
	}
	next := Plan{ID: "too-big", Round: 8, Members: []Member{{ID: 2, Zone: 4, Epoch: 4}}}
	if _, err = s.Begin(next); !errors.Is(err, ErrStoreFull) {
		t.Fatal(err)
	}
	if xs, err := s.Begin(p); err != nil || xs[2] != seeds[1] {
		t.Fatal(xs, err)
	}
	if err = s.Commit(p.ID, a); err != nil {
		t.Fatal(err)
	}
	if len(s.PendingPlans()) != 1 {
		t.Fatal("lost recovery input")
	}
	if got, done := s.Results(p.ID); len(got) != 2 || done {
		t.Fatal(got, done)
	}
}
func TestLedgerConcurrentReservationAndIdempotency(t *testing.T) {
	seeds, p, _, out := ledgerFixture()
	s, err := NewMemoryStore(seeds)
	if err != nil {
		t.Fatal(err)
	}
	competing := p
	competing.ID = "competitor"
	start := make(chan struct{})
	winners := make(chan string, 2)
	var wg sync.WaitGroup
	for _, plan := range []Plan{p, competing} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, e := s.Begin(plan); e == nil {
				winners <- plan.ID
			}
		}()
	}
	close(start)
	wg.Wait()
	close(winners)
	if len(winners) != 1 {
		t.Fatal("want exactly one successful claim")
	}
	winner := <-winners
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := s.Commit(winner, out); e != nil {
				t.Error(e)
			}
			results, _ := s.Results(winner)
			results[0].Facts[0].Amount++
		}()
	}
	wg.Wait()
	results, _ := s.Results(winner)
	if len(results) != 1 || results[0].Facts[0].Amount != 2 {
		t.Fatal(results)
	}
}
func TestLedgerSeedAndDefaultIdentity(t *testing.T) {
	us, _, _, _ := ledgerFixture()
	if _, err := NewMemoryStore([]Unit{us[0], us[0]}); err == nil {
		t.Fatal("duplicate seed")
	}
	if _, err := NewMemoryStore([]Unit{{}}); err == nil {
		t.Fatal("invalid seed")
	}
	if _, err := NewMemoryStore(make([]Unit, MaxStoreUnits+1)); !errors.Is(err, ErrStoreFull) {
		t.Fatal(err)
	}
	s, err := NewMemoryStore(us)
	if err != nil {
		t.Fatal(err)
	}
	p := Plan{ID: "defaults", Round: 1, Members: []Member{{ID: 1, Zone: 1, Epoch: 1}}}
	if _, err = s.Begin(p); err != nil {
		t.Fatal(err)
	}
	p.RuleID = DefaultRuleID
	p.Orders = []Order{}
	if _, err = s.Begin(p); err != nil {
		t.Fatal(err)
	}
	if s.PendingPlans()[0].RuleID != DefaultRuleID {
		t.Fatal("blank rules identity")
	}
}
