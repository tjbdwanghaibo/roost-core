//go:build !linux

package main

import "time"

func monotonicOrigin(time.Time) (int64, int64) { return 0, 0 }
