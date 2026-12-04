package worldtbs

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"
)

// Independent driver: only the public engine/store boundary, no mocked folding,
// artificial compute loop, submission-only timing, or goroutine per order.
const benchRoundCount = 32
const benchCityID UnitID = 1000

type benchRound struct {
	main Plan // absent for the far-only control
	far  Plan // present in mixed and far
}

func benchInputs(scene string, count int) ([]Unit, []benchRound) {
	var seeds []Unit
	unit := func(id UnitID, z ZoneID, side int32) Unit {
		u := Unit{ID: id, Zone: z, Epoch: 1, HP: 10000, Shield: 4, Power: 3, Counter: 1, Faction: side, Actions: 1}
		seeds = append(seeds, u)
		return u
	}
	member := func(u Unit) Member { return Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch} }
	a, f := Plan{RuleID: DefaultRuleID}, Plan{RuleID: DefaultRuleID}
	pair := func(p *Plan, base UnitID, origin, destination ZoneID) {
		x, y := unit(base, origin, 1), unit(base+1, destination, 2)
		p.Members = append(p.Members, member(x), member(y))
		line := uint64(len(p.Orders) + 1)
		p.Orders = append(p.Orders, Order{Line: line, Slot: 1, Phase: Intercept, Source: x.ID, Target: y.ID}, Order{Line: line + 1, Slot: 1, Phase: Clash, Source: y.ID, Target: x.ID})
	}
	switch scene {
	case "wide":
		for i := 0; i < 64; i++ {
			pair(&a, UnitID(2*i+1), ZoneID(1+i%16), ZoneID(1+(i+1)%16))
		}
	case "city", "mixed":
		city := Unit{ID: benchCityID, Zone: 4, Epoch: 1, HP: 100000, Shield: 32, Faction: 2, City: true}
		seeds = append(seeds, city)
		a.Members = append(a.Members, member(city))
		for i := 1; i <= 128; i++ {
			u := unit(UnitID(i), ZoneID(1+(i-1)%3), 1)
			a.Members = append(a.Members, member(u))
			a.Orders = append(a.Orders, Order{Line: uint64(i), Slot: 1, Phase: Siege, Source: u.ID, Target: city.ID})
		}
	case "far":
	default:
		panic("unknown benchmark scene")
	}
	if scene == "mixed" || scene == "far" {
		pair(&f, 10001, 97, 97)
	}
	rounds := make([]benchRound, count)
	for i := range rounds {
		r := uint64(i + 1)
		if len(a.Members) != 0 {
			rounds[i].main = a
			rounds[i].main.ID, rounds[i].main.Round = fmt.Sprintf("bench-main-%d", r), r
		}
		if len(f.Members) != 0 {
			rounds[i].far = f
			rounds[i].far.ID, rounds[i].far.Round = fmt.Sprintf("bench-far-%d", r), r
		}
	}
	return seeds, rounds
}

func benchWorld(t testing.TB, units []Unit, z, c int, compute Compute) (*Engine, *MemoryStore) {
	t.Helper()
	s, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(Config{RuleID: DefaultRuleID, ZoneWorkers: z, ComputeWorkers: c, MaxActive: 2, MaxAttempts: 1, Compute: compute}, s)
	if err != nil {
		t.Fatal(err)
	}
	return e, s
}

func benchSubmit(t testing.TB, e *Engine, p Plan) *Run {
	t.Helper()
	r, err := e.Submit(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func benchWait(t testing.TB, r *Run) []Outcome {
	t.Helper()
	o, err := r.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

type benchReceipt struct {
	plan Plan
	out  []Outcome
}

func benchVerify(t testing.TB, s *MemoryStore, receipts []benchReceipt) {
	t.Helper()
	for _, q := range receipts {
		if len(q.out) != len(q.plan.Members) {
			t.Fatalf("%s: Wait omitted owners", q.plan.ID)
		}
		if stored, complete := s.Results(q.plan.ID); complete || len(stored) != 0 {
			t.Fatal("finished plan retained", q.plan.ID)
		}
		// The fixed rule deals 3 on each admitted line, split between shield
		// and HP when necessary. Validate the numerator against actual facts,
		// not just receipt length; counters never inflate it.
		expected := make(map[uint64]Order, len(q.plan.Orders))
		settled := make(map[uint64]int64, len(q.plan.Orders))
		for _, order := range q.plan.Orders {
			expected[order.Line] = order
		}
		for _, o := range q.out {
			if o.Unit.Round != q.plan.Round || o.Unit.HP <= 0 {
				t.Fatalf("%s: unexpected round or dead endpoint: %+v", q.plan.ID, o.Unit)
			}
			for _, f := range o.Facts {
				if f.Kind != FactShield && f.Kind != FactDamage {
					continue
				}
				order, ok := expected[f.Line]
				if !ok || f.Unit != o.Unit.ID || f.Unit != order.Target || f.Source != order.Source || f.Phase != order.Phase || f.Round != q.plan.Round || f.Amount <= 0 {
					t.Fatalf("%s: unexpected primary fact: %+v", q.plan.ID, f)
				}
				settled[f.Line] += f.Amount
			}
		}
		for line := range expected {
			if settled[line] != 3 {
				t.Fatalf("%s: line %d settled %d, want 3", q.plan.ID, line, settled[line])
			}
		}
	}
}

func BenchmarkWorldRound(b *testing.B) {
	for _, scene := range []string{"wide", "city", "mixed", "far"} {
		for _, lanes := range [][2]int{{1, 1}, {2, 1}, {2, 2}} {
			b.Run(fmt.Sprintf("%s/z%dc%d", scene, lanes[0], lanes[1]), func(b *testing.B) {
				b.StopTimer()
				seeds, rounds := benchInputs(scene, benchRoundCount)
				var elapsed time.Duration
				var lines, before, after int64
				var remote []time.Duration
				for n := 0; n < b.N; n++ {
					e, s := benchWorld(b, seeds, lanes[0], lanes[1], DefaultCompute)
					func() {
						defer e.Close()
						receipts := make([]benchReceipt, 0, 2*len(rounds))
						b.StartTimer()
						start := time.Now()
						for _, p := range rounds {
							var main *Run
							if p.main.ID != "" {
								main = benchSubmit(b, e, p.main)
							}
							if p.far.ID != "" {
								if main != nil {
									if u, ok := s.Lookup(benchCityID); ok && u.Round < p.main.Round {
										before++
									}
								}
								t0 := time.Now()
								o := benchWait(b, benchSubmit(b, e, p.far))
								remote = append(remote, time.Since(t0))
								if main != nil {
									if u, ok := s.Lookup(benchCityID); ok && u.Round < p.main.Round {
										after++
									}
								}
								receipts = append(receipts, benchReceipt{p.far, o})
								lines += int64(len(p.far.Orders))
							}
							if main != nil {
								receipts = append(receipts, benchReceipt{p.main, benchWait(b, main)})
								lines += int64(len(p.main.Orders))
							}
						}
						elapsed += time.Since(start)
						b.StopTimer()
						benchVerify(b, s, receipts)
					}()
				}
				b.ReportMetric(float64(lines)/elapsed.Seconds(), "closed-lines/s")
				b.ReportMetric(float64(elapsed.Nanoseconds())/1000/(float64(b.N)*benchRoundCount), "us/round")
				if len(remote) != 0 {
					sort.Slice(remote, func(i, j int) bool { return remote[i] < remote[j] })
					b.ReportMetric(float64(remote[(len(remote)-1)/2].Nanoseconds())/1000, "far-p50-us")
					b.ReportMetric(float64(remote[(len(remote)*95+99)/100-1].Nanoseconds())/1000, "far-p95-us")
					if scene == "mixed" {
						b.ReportMetric(100*float64(before)/float64(len(remote)), "pct-city-pending-at-issue")
						b.ReportMetric(100*float64(after)/float64(len(remote)), "pct-city-pending-at-return")
					}
				}
			})
		}
	}
}

// Same sealed inputs in independently seeded real ledgers; compare complete
// state, ordered facts and ownership. Read the caller-owned oldest Run after
// newer rounds too; it must agree without retained history or reverting state.
func TestWorldRoundWorkerReplay(t *testing.T) {
	for _, scene := range []string{"wide", "mixed"} {
		seeds, inputs := benchInputs(scene, 3)
		run := func(workers int) []benchReceipt {
			e, s := benchWorld(t, seeds, 2, workers, DefaultCompute)
			defer e.Close()
			var receipts []benchReceipt
			var firstRun *Run
			for _, pair := range inputs {
				for _, p := range []Plan{pair.main, pair.far} {
					if p.ID != "" {
						run := benchSubmit(t, e, p)
						if firstRun == nil {
							firstRun = run
						}
						receipts = append(receipts, benchReceipt{p, benchWait(t, run)})
					}
				}
			}
			benchVerify(t, s, receipts)
			p := inputs[0].main
			if got := benchWait(t, firstRun); !reflect.DeepEqual(got, receipts[0].out) {
				t.Fatalf("%s: replay diverged", p.ID)
			}
			for _, u := range seeds {
				if got, ok := s.Lookup(u.ID); !ok || got.Round != uint64(len(inputs)) {
					t.Fatalf("%s: stale replay reset unit %d", p.ID, u.ID)
				}
			}
			return receipts
		}
		if !reflect.DeepEqual(run(1), run(2)) {
			t.Fatalf("%s: worker count changed replay", scene)
		}
	}
}

// Both real Compute callbacks must ENTER before either may return. The timeout
// fails a stalled scheduler; no sleep, duration or speedup proves overlap.
func TestWorldRoundComputeOverlap(t *testing.T) {
	t.Run("distinct-zones-c2", func(t *testing.T) {
		seeds, inputs := benchInputs("wide", 1)
		p := inputs[0].main
		p.Orders = []Order{p.Orders[0], p.Orders[2]} // independent intercepts
		p.Members = p.Members[:4]
		benchCheckOverlap(t, p, seeds[:4], 2)
	})
	t.Run("same-city-c2", func(t *testing.T) {
		seeds, inputs := benchInputs("city", 1)
		p := inputs[0].main
		p.Orders, p.Members = p.Orders[:2], p.Members[:3]
		benchCheckOverlap(t, p, seeds[:3], 2)
	})
}

func benchCheckOverlap(t *testing.T, p Plan, seeds []Unit, workers int) {
	t.Helper()
	entered := make(chan TaskKey, 2)
	gate := make(chan struct{})
	e, s := benchWorld(t, seeds, 2, workers, func(ctx context.Context, task Task) (Hit, error) {
		entered <- task.Key
		select {
		case <-gate:
			return DefaultCompute(ctx, task)
		case <-ctx.Done():
			return Hit{}, ctx.Err()
		}
	})
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := benchSubmit(t, e, p)
	seen := map[TaskKey]bool{}
	for len(seen) != 2 {
		select {
		case k := <-entered:
			if seen[k] {
				t.Fatalf("duplicate gated line: %+v", k)
			}
			seen[k] = true
		case <-ctx.Done():
			t.Fatalf("second compute did not enter while the first was held: %v", seen)
		}
	}
	close(gate)
	o, err := r.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	benchVerify(t, s, []benchReceipt{{p, o}})
}
