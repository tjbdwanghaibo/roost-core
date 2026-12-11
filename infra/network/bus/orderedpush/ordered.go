// Package orderedpush defines the receiving rules for an ordered, one-way stream
// over Core NATS. It has no dependency on a game, packet codec, broker instance,
// or socket, and never starts a worker. Each caller authenticates and freezes the
// full stream lifetime before applying these rules; sequence numbers alone are
// not identities. Use a new zero value on replacement, never across lifetimes.
package orderedpush

import "time"

// Verdict classifies one frame, before the destination's bounded local enqueue.
// Advance last only after that enqueue succeeded. A duplicate is not replayed.
type Verdict uint8

const (
	Invalid Verdict = iota
	Next
	Duplicate
	Gap
)

func Classify(last, next uint64) Verdict {
	switch {
	case next == 0:
		return Invalid
	case next <= last:
		return Duplicate
	case next-last == 1:
		return Next
	default:
		return Gap
	}
}

// Checkpoint detects a missing tail without a receipt per packet or idle
// disconnects. A trusted publisher occasionally advertises its last successful
// local publish (not its last queued item). A control message may overtake
// data: first save the advertised prefix, then give its data a grace period.
// Newer advertisements never extend the deadline for that same missing prefix.
// Call under the binding lock. now must be from the receiver's monotonic clock.
type Checkpoint struct {
	want  uint64
	since time.Time
}

func (c *Checkpoint) Behind(applied, published uint64, now time.Time, grace time.Duration) bool {
	if c.want != 0 && applied < c.want {
		return now.Sub(c.since) >= grace
	}
	if applied >= published {
		*c = Checkpoint{}
		return false
	}
	c.want, c.since = published, now
	return grace <= 0
}
