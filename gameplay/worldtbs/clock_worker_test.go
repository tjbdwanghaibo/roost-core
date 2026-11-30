package worldtbs_test

import (
	"context"
	"errors"
	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"sync"
	"testing"
	"time"
)

// Use a blocking admission, not sleep, to force one queued pulse and prove backpressure.
type gatedAdmission struct {
	tb.SnapshotStore
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (g *gatedAdmission) Begin(p tb.Plan) (map[tb.UnitID]tb.Unit, error) {
	g.once.Do(func() { close(g.started); <-g.release })
	return g.SnapshotStore.Begin(p)
}

func TestClockWorkerBackpressureWaitAndGracefulDrain(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 20, 4), unit(2, 2, 2, 20, 0), unit(3, 3, 1, 20, 2), unit(4, 4, 2, 20, 0)}
	s, err := tb.NewMemoryStore(us)
	if err != nil {
		t.Fatal(err)
	}
	g := &gatedAdmission{SnapshotStore: s, started: make(chan struct{}), release: make(chan struct{})}
	e, err := tb.NewEngine(config(2, nil), g)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	a, _ := tb.NewAgenda(4)
	w, err := tb.NewClockWorker(a, e, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var once sync.Once
	unlock := func() { once.Do(func() { close(g.release) }) }
	defer unlock()
	for i, id := range []string{"early", "late"} {
		j := i * 2
		p := tb.Plan{ID: id, Round: 1, Members: members(us[j : j+2]), Orders: []tb.Order{order(1, tb.Clash, us[j].ID, us[j+1].ID)}}
		if err = a.Schedule(int64(5+i), p); err != nil {
			t.Fatal(err)
		}
	}
	p, err := w.Post(5)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.started:
	case <-time.After(4 * time.Second):
		t.Fatal("no scheduler worker entered admission")
	}
	q, err := w.Post(6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Post(7); !errors.Is(err, tb.ErrClockBusy) {
		t.Fatal("unbounded or silently coalesced clock queue", err)
	}
	lost, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = p.Wait(lost); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	unlock()
	w.Close()
	if _, err = w.Post(7); !errors.Is(err, tb.ErrClockClosed) {
		t.Fatal(err)
	}
	for i, x := range []*tb.Pulse{p, q} {
		jobs, err := x.Wait(context.Background())
		if err != nil || len(jobs) != 1 || jobs[0].Err != nil {
			t.Fatalf("pulse %d not serviced: %v %v", i, jobs, err)
		}
		wait(t, jobs[0].Run)
		jobs[0].ID = "tamper"
		again, err := x.Wait(context.Background())
		if err != nil || again[0].ID == "tamper" {
			t.Fatal("receipt alias")
		}
	}
	if state(t, s, 2).HP != 16 || state(t, s, 4).HP != 18 {
		t.Fatal("closed scheduler lost an accepted pulse")
	}
}
