package fieldbattle

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func play(t *testing.T, in Input, workers int) Trace {
	t.Helper()
	tr, err := Run(t.Context(), in, workers)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}
func attack(t *testing.T, r RoundTrace, line uint64) Attack {
	t.Helper()
	for _, a := range r.Attacks {
		if a.Order.Line == line {
			return a
		}
	}
	t.Fatalf("round %d missing line %d", r.Round, line)
	return Attack{}
}
func row(t *testing.T, r RoundTrace, id w.UnitID) w.Outcome {
	t.Helper()
	for _, v := range r.Outcomes {
		if v.Unit.ID == id {
			return v
		}
	}
	t.Fatalf("round %d missing unit %d", r.Round, id)
	return w.Outcome{}
}
func choice(t *testing.T, r RoundTrace, id w.UnitID, slot uint16) Choice {
	t.Helper()
	for _, v := range r.Choices {
		if v.Source == id && v.Slot == slot {
			return v
		}
	}
	t.Fatalf("round %d missing slot %d/%d", r.Round, id, slot)
	return Choice{}
}
func seed(in *Input, id w.UnitID) *Seed {
	for i := range in.Units {
		if in.Units[i].Unit.ID == id {
			return &in.Units[i]
		}
	}
	panic("bad test seed")
}

func TestCommittedTimeline(t *testing.T) {
	tr := play(t, DefaultInput(), 3)
	r1, r2, r3 := tr.Rounds[0], tr.Rounds[1], tr.Rounds[2]
	if a := attack(t, r1, 1); a.Skill != "intercept" || a.HPLoss != 12 || row(t, r1, 11).Unit.HP != 12 {
		t.Fatal(a)
	}
	if a := attack(t, r1, 2); a.SourceHP != 12 || a.Hit.Damage != 9 || a.HPLoss != 9 || row(t, r1, 100).Unit.HP != 16 {
		t.Fatal(a)
	}
	if !slices.Contains(r1.Arrived, 42) || attack(t, r1, 3).HPLoss != 3 || !slices.Contains(r2.Waiting, 53) || choice(t, r2, 53, 1).Reason != "source-not-arrived" || !slices.Contains(r3.Arrived, 53) || attack(t, r3, 9).HPLoss != 1 {
		t.Fatal("cutoff or simultaneous strike")
	}
	const line = DelayedLine | 7
	paid := Cast{2, 3, 31, 20, line, 2, 1}
	if choice(t, r2, 31, 1).Target != 20 || choice(t, r2, 31, 2).Line != line || !reflect.DeepEqual(r2.PendingAfter, []Cast{paid}) || !reflect.DeepEqual(r2.CastEvents, []CastEvent{{paid, "queued", ""}}) || !reflect.DeepEqual(r2.Balances, []Balance{{31, 0}}) {
		t.Fatal(r2)
	}
	if a := attack(t, r2, line); a.Status != "fired" || a.Hit.Damage != 0 || a.HPLoss != 0 {
		t.Fatal(a)
	}
	if !reflect.DeepEqual(r3.PendingBefore, []Cast{paid}) || len(r3.PendingAfter) != 0 || !reflect.DeepEqual(r3.CastEvents, []CastEvent{{paid, "released", ""}}) || choice(t, r3, 31, 1).Target != 53 || len(r3.Balances) != 1 || r3.Balances[0].Charges != 0 {
		t.Fatal(r3)
	}
	if a := attack(t, r3, line); a.Order.Source != 31 || a.Order.Slot != 2 || a.Hit.Target != 20 || a.Hit.Damage != 7 || a.HPLoss != 7 || row(t, r3, 20).Unit.HP != 5 {
		t.Fatal(a)
	}
	if a := attack(t, r3, 6); a.Hit.Damage != 6 || a.HPLoss != 5 || row(t, r3, 53).Unit.HP != 0 {
		t.Fatal(a)
	}
	city := row(t, r3, 100)
	if city.Unit.HP != 0 || city.Unit.Faction != 1 || len(city.Facts) != 3 || city.Facts[0].Amount != 7 || city.Facts[1].Kind != w.FactDeath || city.Facts[2].Kind != w.FactCapture || city.Facts[2].Source != 11 || city.Facts[2].Amount != 1 {
		t.Fatal(city)
	}
}
func TestReplayAcrossWorkerCounts(t *testing.T) {
	in := DefaultInput()
	want := play(t, in, 1)
	b, err := json.Marshal(want.Input)
	if err != nil {
		t.Fatal(err)
	}
	var archived Input
	if err = json.Unmarshal(b, &archived); err != nil {
		t.Fatal(err)
	}
	for _, workers := range []int{1, 2, 4, 4} {
		got, err := Replay(t.Context(), archived, workers)
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("%d workers: trace divergence: %v", workers, err)
		}
	}
	// Changing initial state really changes target, bound line, damage and occupancy.
	seed(&in, 22).Unit.HP = 9
	seed(&in, 100).Unit.HP = 40
	got := play(t, in, 4)
	if got.Rounds[1].PendingAfter[0].Target != 22 || got.Rounds[1].PendingAfter[0].Line != DelayedLine|8 || row(t, got.Rounds[2], 100).Unit.HP != 13 {
		t.Fatal(got.Rounds[2])
	}
}
func TestCancellationDoesNotBuyReplacement(t *testing.T) {
	for _, reason := range []string{"target-dead", "target-withdrawn", "prior-phase-death", "source-withdrawn"} {
		t.Run(reason, func(t *testing.T) {
			in := DefaultInput()
			in.Rounds[2].Commands = append(in.Rounds[2].Commands, Command{31, 2, []uint64{DelayedLine | 8}})
			switch reason {
			case "target-dead":
				seed(&in, 20).Unit.HP = 4
			case "target-withdrawn":
				in.Rounds[2].Unavailable = []w.UnitID{20}
			case "source-withdrawn":
				in.Rounds[2].Unavailable = []w.UnitID{31}
			case "prior-phase-death":
				seed(&in, 20).Unit.HP = 6
				in.Fronts = append(in.Fronts, Front{10, 42, 20, 1, w.Intercept})
				in.Rounds[2].Commands = append(in.Rounds[2].Commands, Command{42, 1, []uint64{10}})
			}
			tr := play(t, in, 3)
			paid := tr.Rounds[1].PendingAfter[0]
			r := tr.Rounds[2]
			if pay := r.Balances[0]; pay.Charges != 0 || len(r.PendingAfter) != 0 || !reflect.DeepEqual(r.CastEvents, []CastEvent{{paid, "cancelled", reason}}) || choice(t, r, 31, 2).Reason != "reserved-by-cast" {
				t.Fatal(r)
			}
			for _, a := range r.Attacks {
				if a.Order.Slot == paid.Slot && a.Order.Source == paid.Source && (a.Hit != nil || a.Order.Target != paid.Target || a.Order.Line != paid.Line) {
					t.Fatal(a)
				}
			}
			if reason == "prior-phase-death" && attack(t, r, paid.Line).Status != "not-fired-prior-phase-death" {
				t.Fatal(r.Attacks)
			}
		})
	}
}

// Let exactly one receipt persist, then fail subsequent commits until released.
// This exercises a real partial manifest against MemoryStore's retained starts.
type gateStore struct {
	w.SnapshotStore
	mu       sync.Mutex
	id       string
	passed   bool
	unlocked bool
}

var errCommit = errors.New("test partial commit")

func (g *gateStore) Commit(id string, o w.Outcome) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == g.id && !g.unlocked {
		if g.passed {
			return errCommit
		}
		g.passed = true
	}
	return g.SnapshotStore.Commit(id, o)
}
func TestRetryFromPartialPublication(t *testing.T) {
	for _, fail := range []string{"field-2", "field-3"} {
		t.Run(fail, func(t *testing.T) {
			in := DefaultInput()
			want := play(t, in, 1)
			var gate *gateStore
			s, err := newSession(in, 3, func(seeds []w.Unit) (w.SnapshotStore, error) {
				m, e := w.NewMemoryStore(seeds)
				gate = &gateStore{SnapshotStore: m, id: fail}
				return gate, e
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			for i := range in.Rounds {
				old := s.Pending()
				oldCharge := s.charges[31]
				got, e := s.Step(t.Context())
				if want.Rounds[i].Plan.ID == fail {
					if !errors.Is(e, errCommit) || s.index != i || s.staged == nil || !reflect.DeepEqual(old, s.Pending()) || oldCharge != s.charges[31] {
						t.Fatalf("partial failure advanced host state: %+v %v", got, e)
					}
					rows, complete := gate.Results(fail)
					if complete || len(rows) != 1 {
						t.Fatalf("not partial: %+v", rows)
					}
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					if _, e = s.Step(ctx); !errors.Is(e, context.Canceled) || s.index != i {
						t.Fatalf("cancelled retry: %v", e)
					}
					gate.mu.Lock()
					gate.unlocked = true
					gate.mu.Unlock()
					got, e = s.Step(t.Context())
				}
				if e != nil || !reflect.DeepEqual(want.Rounds[i], got) {
					t.Fatalf("round %d replay differs: %v\nwant %+v\ngot %+v", i+1, e, want.Rounds[i], got)
				}
			}
			if _, e := s.Step(t.Context()); e != io.EOF {
				t.Fatalf("completed session: %v", e)
			}
		})
	}
}
func TestEndDoesNotDropPending(t *testing.T) {
	in := DefaultInput()
	in.Rounds = in.Rounds[:2]
	got, err := Run(t.Context(), in, 2)
	if err == nil || len(got.Rounds) != 2 || len(got.Rounds[1].PendingAfter) != 1 {
		t.Fatal(got, err)
	}
}
func TestRuleDispatchAndBounds(t *testing.T) {
	cases := []struct {
		s, d  w.UnitID
		city  bool
		phase w.Phase
		line  uint64
		want  int64
	}{
		{math.MaxInt64 - 1, math.MaxInt64, false, w.Intercept, 1, 15}, {math.MaxInt64, math.MaxInt64 - 1, false, w.Clash, 1, 7}, {1, 3, false, w.Clash, 1, 10}, {1, 2, true, w.Siege, 2, 7}, {2, 4, true, w.Siege, 2, 12}, {2, 1, false, w.Intercept, math.MaxUint64, 0}, {2, 1, false, w.Clash, math.MaxUint64, 17},
	}
	for _, c := range cases {
		task := w.Task{Key: w.TaskKey{Plan: "p", Round: 1, Line: c.line, Phase: c.phase}, Source: w.Unit{ID: c.s, HP: 10, Power: 55}, Target: w.Unit{ID: c.d, HP: 20, City: c.city}}
		h, e := Compute(t.Context(), task)
		if e != nil || h.Damage != c.want || h.Key != task.Key || h.Source != c.s || h.Target != c.d {
			t.Fatal(c, h, e)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := Compute(ctx, w.Task{}); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestRejectsUntrustedTape(t *testing.T) {
	cases := map[string]func(*Input){"version": func(in *Input) { in.Version = "unknown" }, "rule": func(in *Input) { in.Rule = w.DefaultRuleID }, "unknown-line": func(in *Input) { in.Rounds[0].Commands[0].Lines = []uint64{999} }, "wrong-owner": func(in *Input) { in.Rounds[0].Commands[0].Source = 42 }, "duplicate-slot": func(in *Input) { in.Rounds[0].Commands = append(in.Rounds[0].Commands, in.Rounds[0].Commands[0]) }, "friendly": func(in *Input) { in.Fronts[0].Target = 22 }, "stale-cutoff": func(in *Input) { in.Rounds[1].Cutoff = 10 }, "forged-volley": func(in *Input) { in.Fronts[6].Phase = w.Clash }}
	for label, change := range cases {
		t.Run(label, func(t *testing.T) {
			in := DefaultInput()
			change(&in)
			if tr, e := Run(t.Context(), in, 1); e == nil || len(tr.Rounds) != 0 {
				t.Fatal(e, tr)
			}
		})
	}
}
