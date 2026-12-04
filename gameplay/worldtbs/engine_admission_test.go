package worldtbs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type engineFaultStore struct {
	SnapshotStore
	begin   func(Plan) (map[UnitID]Unit, error)
	results func(string) ([]Outcome, bool)
	commit  func(string, Outcome) error
}

func (s *engineFaultStore) Begin(p Plan) (map[UnitID]Unit, error) {
	if s.begin != nil {
		return s.begin(p)
	}
	return s.SnapshotStore.Begin(p)
}
func (s *engineFaultStore) Results(id string) ([]Outcome, bool) {
	if s.results != nil {
		return s.results(id)
	}
	return s.SnapshotStore.Results(id)
}
func (s *engineFaultStore) Commit(id string, o Outcome) error {
	if s.commit != nil {
		return s.commit(id, o)
	}
	return s.SnapshotStore.Commit(id, o)
}

func TestEngineRejectsBrokenSnapshotsAndReleasesSlot(t *testing.T) {
	us, p := enginePair()
	s := engineStore(t, us)
	boom := errors.New("admission fault")
	var calls atomic.Int32
	faulty := &engineFaultStore{SnapshotStore: s}
	faulty.begin = func(p Plan) (map[UnitID]Unit, error) {
		switch calls.Add(1) {
		case 1:
			return nil, boom
		case 2:
			panic("broken adapter")
		case 3:
			return nil, nil
		case 4:
			return map[UnitID]Unit{1: us[1], 2: us[0]}, nil
		default:
			return s.Begin(p)
		}
	}
	c := engineConfig(nil)
	c.MaxActive = 1
	e := engineStart(t, c, faulty)
	for i := 0; i < 4; i++ {
		if _, err := e.Submit(context.Background(), p); err == nil || errors.Is(err, ErrMaxActive) || (i == 0 && !errors.Is(err, boom)) {
			t.Fatal(i, err)
		}
	}
	// Inconsistent complete bit/receipt count cannot produce a successful Run.
	faulty.results = func(string) ([]Outcome, bool) { return nil, true }
	if _, err := e.Submit(context.Background(), p); err == nil {
		t.Fatal("inconsistent ledger accepted")
	}
	faulty.results = nil
	if _, err := e.Submit(t.Context(), p); !errors.Is(err, ErrBattleEnded) {
		t.Fatal("accepted failure not fenced", err)
	}
	e.Close()
	fresh := engineStart(t, c, engineStore(t, us))
	if _, err := engineWait(t, engineSubmit(t, fresh, p)); err != nil {
		t.Fatal(err)
	}
}

func TestEngineCanceledDuplicateDuringRegistrationDoesNotAbortFirst(t *testing.T) {
	us, p := enginePair()
	s := engineStore(t, us)
	enter := make(chan struct{})
	leave := make(chan struct{})
	defer closeIfOpen(leave)
	faulty := &engineFaultStore{SnapshotStore: s, begin: func(p Plan) (map[UnitID]Unit, error) { close(enter); <-leave; return s.Begin(p) }}
	c := engineConfig(nil)
	c.MaxActive = 1
	e := engineStart(t, c, faulty)
	type registration struct {
		run *Run
		err error
	}
	first := make(chan registration, 1)
	go func() { r, err := e.Submit(context.Background(), p); first <- registration{r, err} }()
	engineReceive(t, enter)
	wait, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.Submit(wait, p); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	other := p
	other.ID = "different"
	if _, err := e.Submit(context.Background(), other); !errors.Is(err, ErrMaxActive) {
		t.Fatal("blocked admission didn't retain capacity", err)
	}
	close(leave)
	got := engineReceive(t, first)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if _, err := engineWait(t, got.run); err != nil {
		t.Fatal(err)
	}
}

func TestEngineCommitFailurePropagatesAndFencesSamePlan(t *testing.T) {
	us, p := enginePair()
	s := engineStore(t, us)
	boom := errors.New("commit fault")
	var fail atomic.Bool
	fail.Store(true)
	adapter := &engineFaultStore{SnapshotStore: s, commit: func(id string, out Outcome) error {
		if fail.Load() {
			return boom
		}
		return s.Commit(id, out)
	}}
	e := engineStart(t, engineConfig(nil), adapter)
	if _, err := engineWait(t, engineSubmit(t, e, p)); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if rows, done := s.Results(p.ID); done || len(rows) != 0 {
		t.Fatal(rows, done)
	}
	fail.Store(false)
	if _, err := e.Submit(t.Context(), p); !errors.Is(err, ErrBattleEnded) {
		t.Fatal("failed plan resumed", err)
	}
}
