package fixedstep_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/base/fixedstep"
)

func TestFixedRateAndCatchUp(t *testing.T) {
	for _, hz := range []int{1, 7, 30, 60, 144} {
		t.Run(fmt.Sprint(hz), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, err := fixedstep.New(hz)
				if err != nil {
					t.Fatal(err)
				}
				stop := errors.New("callback failure")
				var n int
				err = c.Run(t.Context(), 17, func(tick uint64, due time.Time) error {
					n++
					want := c.Origin().Add(time.Duration(n) * time.Second / time.Duration(hz))
					if tick != 17+uint64(n) || !due.Equal(want) || time.Now().Before(due) {
						t.Fatalf("step %d: tick %d, due %v want %v now %v", n, tick, due, want, time.Now())
					}
					if n == 1 {
						time.Sleep(60 * time.Millisecond)
					}
					if n == 2*hz {
						return stop
					}
					return nil
				})
				if err != stop || n != 2*hz || time.Since(c.Origin()) != 2*time.Second {
					t.Fatalf("n=%d elapsed=%v err=%v", n, time.Since(c.Origin()), err)
				}
			})
		})
	}
}

func TestCancellationWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c, _ := fixedstep.New(1)
		go func() { time.Sleep(5 * time.Millisecond); cancel() }()
		err := c.Run(ctx, 0, func(uint64, time.Time) error { t.Fatal("unexpected tick"); return nil })
		if err != nil || time.Since(c.Origin()) != 5*time.Millisecond {
			t.Fatalf("cancellation was not immediate: %v %v", time.Since(c.Origin()), err)
		}
	})
}

func TestCancellationDuringOverdueSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c, _ := fixedstep.New(60)
		// Simulate slow startup. Already due callbacks must neither wait for
		// the next timer notification nor continue dispatching after cancel.
		time.Sleep(time.Second)
		var n int
		err := c.Run(ctx, 0, func(tick uint64, due time.Time) error {
			n++
			if n == 3 {
				cancel()
			}
			return nil
		})
		if err != nil || n != 3 || time.Since(c.Origin()) != time.Second {
			t.Fatal(n, err, time.Since(c.Origin()))
		}
	})
}

func TestConfigurationAndTickOverflow(t *testing.T) {
	for _, hz := range []int{-1, 0, 1_000_000_001} {
		if _, err := fixedstep.New(hz); err == nil {
			t.Fatal("bad rate accepted", hz)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		c, _ := fixedstep.New(1_000_000_000)
		calls := 0
		cb := func(n uint64, due time.Time) error {
			calls++
			if n != math.MaxUint64 || due.Sub(c.Origin()) != time.Nanosecond {
				t.Fatal(n, due)
			}
			return nil
		}
		if (fixedstep.Clock{}).Run(t.Context(), 0, cb) == nil || c.Run(nil, 0, cb) == nil || c.Run(t.Context(), 0, nil) == nil {
			t.Fatal("accepted invalid arguments")
		}
		if err := c.Run(t.Context(), math.MaxUint64-1, cb); err == nil || calls != 1 {
			t.Fatal(err, calls)
		}
	})
}
