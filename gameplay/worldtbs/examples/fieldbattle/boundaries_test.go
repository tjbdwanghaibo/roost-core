package fieldbattle

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func TestChoiceTiesChargeAndCutoff(t *testing.T) {
	in := DefaultInput()
	seed(&in, 22).Unit.HP = 19    // early support takes 3: both candidates have 16 at seal
	seed(&in, 42).ReceivedAt = 10 // exactly at the cutoff, not late
	in.Rounds[1].Commands[2].Lines = []uint64{5, 4}
	in.Rounds = append(in.Rounds, RoundInput{Cutoff: 40, Commands: []Command{{31, 2, []uint64{DelayedLine | 8}}}})
	got := play(t, in, 2)
	if !slices.Contains(got.Rounds[0].Arrived, 42) || row(t, got.Rounds[0], 22).Unit.HP != 16 {
		t.Fatal(got.Rounds[0])
	}
	if choice(t, got.Rounds[1], 31, 1).Target != 20 || got.Rounds[1].PendingAfter[0].Target != 20 {
		t.Fatal("candidate order broke tie")
	}
	if c := choice(t, got.Rounds[3], 31, 2); c.Reason != "no-charge" || c.Line != 0 || len(got.Rounds[3].PendingAfter) != 0 {
		t.Fatalf("free repeat cast: %+v", c)
	}
}

// Wait cancellation is not an engine rollback. Hold an actual commit so the
// caller abandons the admitted run, then verify the next Step attaches/replays
// that ID with the same paid cast and exactly matches the undisturbed trace.
type slowStore struct {
	w.SnapshotStore
	entered, proceed chan struct{}
	first            sync.Once
}

func (s *slowStore) Commit(id string, o w.Outcome) error {
	if id == "field-3" {
		s.first.Do(func() { close(s.entered); <-s.proceed })
	}
	return s.SnapshotStore.Commit(id, o)
}
func TestCancelledWaitReattachesToSameRound(t *testing.T) {
	in := DefaultInput()
	want := play(t, in, 1)
	slow := &slowStore{entered: make(chan struct{}), proceed: make(chan struct{})}
	s, err := newSession(in, 2, func(seeds []w.Unit) (w.SnapshotStore, error) {
		m, e := w.NewMemoryStore(seeds)
		slow.SnapshotStore = m
		return slow, e
	})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { close(slow.proceed) }) }
	defer func() { release(); s.Close() }()
	for i := 0; i < 2; i++ {
		if _, err = s.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := s.Step(ctx); done <- e }()
	select {
	case <-slow.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("never entered commit")
	}
	cancel()
	select {
	case e := <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not cancel")
	}
	if !reflect.DeepEqual(s.Pending(), want.Rounds[2].PendingBefore) {
		t.Fatal("wait cancellation ate cast")
	}
	release()
	got, e := s.Step(t.Context())
	if e != nil || !reflect.DeepEqual(want.Rounds[2], got) {
		t.Fatalf("reattached trace: %+v %v", got, e)
	}
}
