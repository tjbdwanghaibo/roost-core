// Package fixedstep drives fixed-rate simulation steps on the caller's owner.
// It does not create goroutines, register global callbacks or skip overdue steps.
package fixedstep

import (
	"context"
	"errors"
	"math"
	"time"
)

// Clock is a local schedule anchored by New. Create one per run; the zero
// value is invalid. The caller owns the simulation and its concurrency policy.
type Clock struct {
	origin time.Time
	hz     int
}

// New captures the monotonic origin before any start hook or simulation work.
// hz is an integer number of steps per second (1..1e9, nanosecond resolution).
func New(hz int) (Clock, error) {
	if hz < 1 || hz > int(time.Second) {
		return Clock{}, errors.New("fixedstep: rate outside 1..1e9 Hz")
	}
	return Clock{origin: time.Now(), hz: hz}, nil
}

// Origin is step zero's scheduled instant for local elapsed-time measurements.
func (c Clock) Origin() time.Time { return c.origin }

// Run calls onTick on the calling goroutine, beginning at lastTick+1 one period
// after Origin. due is the scheduled instant, not the actual wake or work time.
// A late owner catches up one step at a time. Cancellation returns nil, including
// during catch-up; it does not interrupt an in-flight callback. A callback error
// stops the schedule unchanged. Panics are left to the owner's lifecycle boundary.
func (c Clock) Run(ctx context.Context, lastTick uint64, onTick func(tick uint64, due time.Time) error) error {
	if c.hz == 0 || ctx == nil || onTick == nil {
		return errors.New("fixedstep: uninitialized clock, nil context or nil callback")
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	// Keep an exact whole-second origin; never add a truncated 1/hz period.
	// phase <= hz <= 1e9, so the intermediate ns product fits in int64.
	second := c.origin
	for phase := 1; ctx.Err() == nil; phase++ {
		if lastTick == math.MaxUint64 {
			return errors.New("fixedstep: tick number exhausted")
		}
		due := second.Add(time.Duration(phase) * time.Second / time.Duration(c.hz))
		if wait := time.Until(due); wait > 0 {
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
			if ctx.Err() != nil {
				return nil
			}
		}
		lastTick++
		if err := onTick(lastTick, due); err != nil {
			return err
		}
		if phase == c.hz {
			second = due
			phase = 0
		}
	}
	return nil
}
