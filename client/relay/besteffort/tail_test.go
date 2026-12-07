package besteffort

import (
	"bytes"
	"math"
	"sync"
	"testing"
)

var round = Scope{"room-instance-19/round-3", 2}

func tail(t *testing.T, n, b int) *Tail {
	t.Helper()
	x, err := NewTail(round, n, b)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestOnlyApplyKnownPrefixFromSameHistory(t *testing.T) {
	x := tail(t, 8, 64)
	one := []byte("score")
	for _, r := range []Result{{6, one}, {8, []byte("round over")}, {5, nil}} {
		if !x.Observe(round, r.Revision, r.Body) {
			t.Fatalf("did not retain %d", r.Revision)
		}
	}
	one[0] = '!'
	for _, other := range []Scope{{"other-room", round.Epoch}, {round.Timeline, round.Epoch + 1}} {
		if x.Observe(other, 7, nil) || len(x.After(other, 5)) != 0 {
			t.Fatal("mixed rooms or host terms")
		}
	}
	if x.Observe(round, 6, []byte("duplicate")) || x.Observe(round, 0, nil) {
		t.Fatal("accepted duplicate or zero revision")
	}
	got := x.After(round, 5)
	if len(got) != 1 || got[0].Revision != 6 || string(got[0].Body) != "score" {
		t.Fatalf("gap or source ownership ignored: %+v", got)
	}
	got[0].Body[0] = '?'
	if !x.Observe(round, 7, nil) {
		t.Fatal("discarded a late but still useful entry")
	}
	got = x.After(round, 5)
	if len(got) != 3 || string(got[0].Body) != "score" || got[2].Revision != 8 || len(x.After(round, 8)) != 0 {
		t.Fatalf("bad replay after gap filled: %+v", got)
	}
}

func TestBoundedTail(t *testing.T) {
	x := tail(t, 3, 6)
	for i := uint64(1); i <= 3; i++ {
		x.Observe(round, i, []byte("ab"))
	}
	if x.Observe(round, 4, bytes.Repeat([]byte{1}, 7)) || len(x.After(round, 0)) != 3 {
		t.Fatal("oversized result disturbed retained prefix")
	}
	x.Observe(round, 5, []byte("four"))     // retain 3 and 5
	if x.Observe(round, 4, []byte("xyz")) { // cannot evict 5 to fit 4
		t.Fatal("late result displaced a newer entry")
	}
	if len(x.After(round, 0)) != 0 || len(x.After(round, 2)) != 1 || len(x.After(round, 4)) != 1 {
		t.Fatal("bad eviction or loss of entries on rejected admission")
	}
	for i := uint64(6); i <= 9; i++ {
		x.Observe(round, i, nil)
	}
	if len(x.After(round, 5)) != 0 || len(x.After(round, 6)) != 3 {
		t.Fatal("zero-byte entries must still count toward entry cap")
	}
}

func TestLimitsAndConcurrentAccess(t *testing.T) {
	for _, opt := range []struct {
		s    Scope
		n, b int
	}{{Scope{}, 1, 1}, {round, 0, 1}, {round, 1, 0}} {
		if _, err := NewTail(opt.s, opt.n, opt.b); err == nil {
			t.Fatal("invalid options accepted")
		}
	}
	x := tail(t, 33, 33)
	var g sync.WaitGroup
	for i := uint64(1); i <= 32; i++ {
		g.Go(func() { x.Observe(round, i, []byte{byte(i)}); _ = x.After(round, 0) })
	}
	g.Wait()
	if len(x.After(round, 0)) != 32 || !x.Observe(round, math.MaxUint64, nil) || len(x.After(round, math.MaxUint64)) != 0 {
		t.Fatal("concurrent prefix or cursor boundary broken")
	}
}
