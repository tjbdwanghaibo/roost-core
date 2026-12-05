package main

import (
	"time"

	"golang.org/x/sys/unix"
)

// The netem controller lives in the same Linux time namespace. Bracket the
// syscall so its process-independent monotonic clock can be aligned with start.
func monotonicOrigin(start time.Time) (int64, int64) {
	before := time.Since(start).Nanoseconds()
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		return 0, 0
	}
	after := time.Since(start).Nanoseconds()
	return now.Nano() - (before + (after-before)/2), (after - before + 1) / 2
}
