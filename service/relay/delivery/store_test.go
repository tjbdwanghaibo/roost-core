package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

func expectStoreErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v; want %v", got, want)
	}
}

// Run this unchanged against each backend, including the private R3 cluster.
func runStoreContract(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	const key, a, b = "room.*/现场#one", "relay-a", "relay-b"
	for _, tc := range []struct {
		gen    uint64
		create bool
	}{{1, false}, {2, false}, {2, true}} {
		_, err := s.Acquire(ctx, key, tc.gen, a, tc.create)
		expectStoreErr(t, err, ErrStoreNotFound)
	}
	if _, err := s.Save(ctx, key, 1, 0, a, nil); !errors.Is(err, ErrStoreNotFound) {
		t.Fatalf("save missing: %v", err)
	}
	expectStoreErr(t, s.End(ctx, key, 1, 0, a), ErrStoreNotFound)
	r, err := s.Acquire(ctx, key, 1, a, true)
	if err != nil || r.Generation != 1 || r.Revision != 0 || len(r.Data) != 0 {
		t.Fatalf("create: %+v, %v", r, err)
	}
	// An unacquired higher generation is not a write credential.
	_, err = s.Save(ctx, key, 2, 0, b, nil)
	expectStoreErr(t, err, ErrStoreFenced)
	expectStoreErr(t, s.End(ctx, key, 2, 0, b), ErrStoreFenced)
	data := []byte("committed")
	rev, err := s.Save(ctx, key, 1, 0, a, data)
	if err != nil || rev != 1 {
		t.Fatalf("save: %d, %v", rev, err)
	}
	data[0] = 'X'
	for _, create := range []bool{true, false} {
		r, err = s.Acquire(ctx, key, 1, a, create)
		if err != nil || r.Generation != 1 || r.Revision != rev || string(r.Data) != "committed" {
			t.Fatalf("reopen: %+v, %v", r, err)
		}
		r.Data[0] = 'Z'
		_, err = s.Acquire(ctx, key, 1, b, create)
		expectStoreErr(t, err, ErrStoreFenced)
	}
	_, err = s.Save(ctx, key, 1, 0, a, nil)
	expectStoreErr(t, err, ErrStoreConflict)
	expectStoreErr(t, s.End(ctx, key, 1, 0, a), ErrStoreConflict)
	r, err = s.Acquire(ctx, key, 3, b, false) // generations may skip, not reset revision
	if err != nil || r.Generation != 3 || r.Revision != rev || string(r.Data) != "committed" {
		t.Fatalf("takeover: %+v, %v", r, err)
	}
	for _, tc := range []struct {
		gen   uint64
		owner string
	}{{1, a}, {3, a}, {1, b}} {
		_, err = s.Acquire(ctx, key, tc.gen, tc.owner, true)
		expectStoreErr(t, err, ErrStoreFenced)
		_, err = s.Save(ctx, key, tc.gen, rev, tc.owner, []byte("stale"))
		expectStoreErr(t, err, ErrStoreFenced)
		expectStoreErr(t, s.End(ctx, key, tc.gen, rev, tc.owner), ErrStoreFenced)
	}
	if err = s.End(ctx, key, 3, rev, b); err != nil {
		t.Fatalf("end: %v", err)
	}
	for _, gen := range []uint64{1, 3, 4} {
		for _, create := range []bool{false, true} {
			_, err = s.Acquire(ctx, key, gen, b, create)
			expectStoreErr(t, err, ErrStoreEnded)
		}
		_, err = s.Save(ctx, key, gen, rev, b, nil)
		expectStoreErr(t, err, ErrStoreEnded)
		expectStoreErr(t, s.End(ctx, key, gen, rev, b), ErrStoreEnded)
	}

	t.Run("oneCASWinner", func(t *testing.T) {
		const k = "race.save"
		r, err := s.Acquire(ctx, k, 1, a, true)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			value string
			err   error
		}
		out := make(chan result, 16)
		start := make(chan struct{})
		for n := range 16 {
			go func() {
				<-start
				v := fmt.Sprint(n)
				_, e := s.Save(ctx, k, 1, r.Revision, a, []byte(v))
				out <- result{v, e}
			}()
		}
		close(start)
		winner := ""
		wins := 0
		for range 16 {
			v := <-out
			if v.err == nil {
				winner = v.value
				wins++
			} else {
				expectStoreErr(t, v.err, ErrStoreConflict)
			}
		}
		got, err := s.Acquire(ctx, k, 1, a, false)
		if err != nil || wins != 1 || got.Revision != r.Revision+1 || string(got.Data) != winner {
			t.Fatalf("winners=%d winner=%q got=%+v err=%v", wins, winner, got, err)
		}
	})
	t.Run("concurrentFirstOpen", func(t *testing.T) {
		const k = "open"
		start := make(chan struct{})
		out := make(chan error, 8)
		for range 8 {
			go func() {
				<-start
				r, e := s.Acquire(ctx, k, 1, a, true)
				if e == nil && (r.Generation != 1 || r.Revision != 0) {
					e = fmt.Errorf("wrong record: %+v", r)
				}
				out <- e
			}()
		}
		close(start)
		for range 8 {
			if e := <-out; e != nil {
				t.Fatal(e)
			}
		}
	})
}

func TestDeliveryStoreMemoryContract(t *testing.T) { runStoreContract(t, NewMemoryStore()) }

// Pause a writer after the ownership read but before its CAS reaches the
// backend. It must not commit over a takeover, even with the same logical
// revision, and End must not delete the successor's record either.
type storeDelayedCAS struct {
	storeCAS
	read, deliver chan struct{}
}

func (d *storeDelayedCAS) swap(ctx context.Context, key string, seq uint64, v []byte) error {
	close(d.read)
	<-d.deliver
	return d.storeCAS.swap(ctx, key, seq, v)
}

func TestDeliveryStoreTakeoverFencesInFlightCAS(t *testing.T) {
	for _, end := range []bool{false, true} {
		t.Run(fmt.Sprintf("end=%t", end), func(t *testing.T) {
			ctx := t.Context()
			s := NewMemoryStore().(roomStore)
			if _, err := s.Acquire(ctx, "k", 1, "old", true); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Save(ctx, "k", 1, 0, "old", []byte("committed")); err != nil {
				t.Fatal(err)
			}
			d := &storeDelayedCAS{s.db, make(chan struct{}), make(chan struct{})}
			old := roomStore{d}
			result := make(chan error, 1)
			go func() {
				if end {
					result <- old.End(ctx, "k", 1, 1, "old")
					return
				}
				_, err := old.Save(ctx, "k", 1, 1, "old", []byte("late"))
				result <- err
			}()
			<-d.read
			_, err := s.Acquire(ctx, "k", 2, "new", false)
			close(d.deliver)
			if err != nil {
				t.Fatal(err)
			}
			expectStoreErr(t, <-result, ErrStoreFenced)
			r, err := s.Acquire(ctx, "k", 2, "new", false)
			if err != nil || r.Revision != 1 || string(r.Data) != "committed" {
				t.Fatalf("stale CAS changed successor: %+v, %v", r, err)
			}
		})
	}
}

func TestDeliveryStoreCapacityAndTombstones(t *testing.T) {
	ctx := t.Context()
	// Byte limit fits exactly one two-byte key, envelope, one-byte owner and 3 data bytes.
	s := newMemoryStore(2, 2+imageHeader+1+3)
	if _, err := s.Acquire(ctx, "aa", 1, "x", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "aa", 1, 0, "x", []byte("123")); err != nil {
		t.Fatal(err)
	}
	_, err := s.Save(ctx, "aa", 1, 1, "x", []byte("1234"))
	expectStoreErr(t, err, ErrStoreCapacity)
	_, err = s.Acquire(ctx, "aa", 2, "xx", false)
	expectStoreErr(t, err, ErrStoreCapacity)
	r, err := s.Acquire(ctx, "aa", 1, "x", false)
	if err != nil || r.Revision != 1 || string(r.Data) != "123" {
		t.Fatalf("rejected admission damaged record: %+v, %v", r, err)
	}
	_, err = s.Acquire(ctx, "b", 1, "x", true)
	expectStoreErr(t, err, ErrStoreCapacity)
	s = newMemoryStore(1, 100)
	if _, err = s.Acquire(ctx, "a", 1, "x", true); err != nil {
		t.Fatal(err)
	}
	if err = s.End(ctx, "a", 1, 0, "x"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Acquire(ctx, "b", 1, "x", true)
	expectStoreErr(t, err, ErrStoreCapacity)
	_, err = s.Acquire(ctx, "a", 1, "x", true)
	expectStoreErr(t, err, ErrStoreEnded)
}

func TestDeliveryStoreBoundsAndCorruption(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()
	for _, tc := range []struct {
		k, owner string
		gen      uint64
	}{{"", "w", 1}, {"k", "", 1}, {"k", "w", 0}, {strings.Repeat("a", maxStoreIDBytes+1), "w", 1}, {"k", strings.Repeat("w", maxStoreIDBytes+1), 1}} {
		_, err := s.Acquire(ctx, tc.k, tc.gen, tc.owner, true)
		expectStoreErr(t, err, ErrStoreInvalid)
	}
	dead, cancel := context.WithCancel(ctx)
	cancel()
	_, err := s.Acquire(dead, "c", 1, "w", true)
	expectStoreErr(t, err, context.Canceled)
	_, err = s.Acquire(ctx, "c", 1, "w", false)
	expectStoreErr(t, err, ErrStoreNotFound)
	if _, err = s.Acquire(ctx, "v", 1, "x", true); err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte{'a'}, MaxStoreDataBytes+1)
	_, err = s.Save(ctx, "v", 1, 0, "x", large)
	expectStoreErr(t, err, ErrStoreCapacity)
	if _, err = s.Save(ctx, "v", 1, 0, "x", large[:MaxStoreDataBytes]); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Acquire(ctx, "v", math.MaxUint64, strings.Repeat("w", maxStoreIDBytes), false); err != nil {
		t.Fatal(err)
	}
	m := s.(roomStore).db
	if err = m.swap(ctx, "corrupt", 0, []byte("")); err != nil {
		t.Fatal(err)
	}
	_, err = s.Acquire(ctx, "corrupt", 1, "x", true)
	expectStoreErr(t, err, ErrStoreCorrupt)
	if err = m.swap(ctx, "overflow", 0, (storeImage{Record: Record{Generation: 1, Revision: math.MaxUint64}, owner: "x"}).encode()); err != nil {
		t.Fatal(err)
	}
	_, err = s.Save(ctx, "overflow", 1, math.MaxUint64, "x", nil)
	expectStoreErr(t, err, ErrStoreCapacity)
}
