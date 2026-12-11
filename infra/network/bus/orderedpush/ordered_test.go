package orderedpush

import (
	"math"
	"testing"
	"time"
)

func TestPrefix(t *testing.T) {
	for _, c := range []struct {
		last, next uint64
		want       Verdict
	}{{0, 0, Invalid}, {0, 1, Next}, {0, 2, Gap}, {7, 7, Duplicate}, {7, 6, Duplicate}, {7, 8, Next}, {7, 9, Gap}, {math.MaxUint64 - 1, math.MaxUint64, Next}, {math.MaxUint64, 0, Invalid}} {
		if got := Classify(c.last, c.next); got != c.want {
			t.Errorf("%d -> %d: %v", c.last, c.next, got)
		}
	}
}
func TestTailWithoutPerFrameReceipts(t *testing.T) {
	var c Checkpoint
	n := time.Now()
	const grace = time.Second
	for _, v := range []struct {
		a, p uint64
		ms   int
		want bool
	}{{0, 0, 0, false}, {1, 1, 50, false}, {1, 3, 100, false}, {2, 10, 600, false}, {2, 20, 1100, true}, {3, 20, 1200, false}, {20, 20, 1500, false}, {20, 20, 9000, false}, {20, 21, 10000, false}, {20, 20, 11000, true}, {21, 21, 11001, false}} {
		if got := c.Behind(v.a, v.p, n.Add(time.Millisecond*time.Duration(v.ms)), grace); got != v.want {
			t.Errorf("applied=%d published=%d at %d close=%t", v.a, v.p, v.ms, got)
		}
	}
}
