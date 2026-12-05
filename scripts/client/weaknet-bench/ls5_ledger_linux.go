//go:build linux && single_room_study && repair_measure && rolling_history && lockstep_history5 && !repair_oracle

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
)

const (
	ls5LedgerEnabled = true
	ls5Schema        = "lockstep_frame_ledger_v1"
	// Per list, per observer; a 75s run at 20Hz commits ~1500 frames. Never
	// rotate or replace a retained record. Overflow invalidates the ledger.
	ls5RecordLimit = 8192
)

type ls5Coverage struct {
	Overflow       bool   `json:"overflow"`
	DroppedRecords uint64 `json:"dropped_records"`
}

func (c *ls5Coverage) space(used int) bool {
	if used < ls5RecordLimit {
		return true
	}
	c.Overflow = true
	c.DroppedRecords++
	return false
}

type ls5Frame struct {
	Frame  lockstep.FrameID `json:"frame"`
	NS     int64            `json:"ns"`
	Ops    int              `json:"ops"`
	SHA256 string           `json:"sha256"`
}

func ls5FrameRecord(f lockstep.Frame, ns int64) ls5Frame {
	// Includes the frame ID, even for empty frames. Do not sort/filter inputs,
	// hash the packet of redundant predecessors, or export input payloads.
	sum := sha256.Sum256(lockstep.EncodeBroadcast([]lockstep.Frame{f}))
	return ls5Frame{Frame: f.ID, NS: ns, Ops: len(f.Inputs), SHA256: hex.EncodeToString(sum[:])}
}

// One recorder per server run (not per Match). Construction and Tick are
// serialized by the owner. Only the terminal report reads it, after scene stop.
// start is exactly serverRecorder.start, the root frame_clock origin.
type ls5Authority struct {
	ls5Coverage
	start              time.Time
	Schema             string     `json:"schema"`
	MatchesCreated     int        `json:"matches_created"`
	Seats              int        `json:"seats"`
	GameBroadcastDepth int        `json:"game_broadcast_depth"`
	Committed          []ls5Frame `json:"committed"`
}

func newLS5Authority(start time.Time) *ls5Authority {
	return &ls5Authority{start: start, Schema: ls5Schema, Committed: []ls5Frame{}}
}

// Called only after NewMatch succeeds, with its actual constructor arguments.
func (a *ls5Authority) created(cfg lockstep.MatchConfig) {
	a.MatchesCreated++
	a.Seats = len(cfg.Sequencer.Players)
	a.GameBroadcastDepth = lockstep.NormalizeRedundancyDepth(cfg.RedundancyDepth)
}

// The owner reads the clock immediately before Match.Tick and records the frame
// Tick returns. Tick cuts and appends the frame before it encodes or sends, so
// this instant is never later than the commit and never later than any seat's
// release of that frame; a frame cut despite a send error is still recorded.
func (a *ls5Authority) beforeTick() int64 { return time.Since(a.start).Nanoseconds() }

func (a *ls5Authority) commit(f lockstep.Frame, ns int64) {
	if a.space(len(a.Committed)) {
		a.Committed = append(a.Committed, ls5FrameRecord(f, ns))
	}
}

func (a *ls5Authority) terminalDetails(details map[string]any) map[string]any {
	if details == nil { // NewMatch failed: keep an observed zero creations.
		details = make(map[string]any)
	}
	details["lockstep_ledger"] = a
	return details
}

type ls5Gap struct {
	NS   int64            `json:"ns"`
	Open bool             `json:"open"`
	Next lockstep.FrameID `json:"next"` // assembler.Next AFTER processing this delivery
}

type ls5Events struct {
	Applied   []ls5Frame   `json:"applied"`
	Gaps      []ls5Gap     `json:"gaps"`
	Snapshots []frameEvent `json:"snapshots"` // successful ResumeAfterSnapshot only
}

type ls5ClientReport struct {
	ls5Coverage
	ls5Events
	Schema          string     `json:"schema"`
	AfterCaptureEnd *ls5Events `json:"after_capture_end,omitempty"`
}

// Single owner: filled only by this client's read worker, read after it joins.
type ls5Consumer struct {
	ls5Coverage
	ls5Events
	start   time.Time // same client.start as root frame_clock, shared by all players
	gapOpen bool
}

func newLS5Consumer(start time.Time) *ls5Consumer {
	return &ls5Consumer{start: start, ls5Events: ls5Events{Applied: []ls5Frame{}, Gaps: []ls5Gap{}, Snapshots: []frameEvent{}}}
}

// The actual consumer has completed validation, application and any snapshot
// installation. Timestamp that boundary once, before hashing, not packet arrival.
// A reliable page can release both page frames and older buffered live frames.
func (c *ls5Consumer) consumed(d lockstep.Delivery, a *lockstep.FrameAssembler) {
	ns := time.Since(c.start).Nanoseconds()
	for _, f := range d.Frames {
		if c.space(len(c.Applied)) {
			c.Applied = append(c.Applied, ls5FrameRecord(f, ns))
		}
	}
	if d.Snapshot != nil && c.space(len(c.Snapshots)) {
		c.Snapshots = append(c.Snapshots, frameEvent{Frame: uint64(d.Snapshot.Frame), NS: ns})
	}
	if open := a.Gap(); open != c.gapOpen {
		if c.space(len(c.Gaps)) {
			c.Gaps = append(c.Gaps, ls5Gap{NS: ns, Open: open, Next: a.Next()})
		}
		c.gapOpen = open
	}
}

// captureEnd is one common deadline; workers learn it one at a time. Partition
// immutable, time-ordered evidence at the deadline rather than trusting the
// publication order or silently dropping the post-deadline race tail.
func (c *ls5Consumer) report(captureEnd int64) *ls5ClientReport {
	i := sort.Search(len(c.Applied), func(i int) bool { return c.Applied[i].NS > captureEnd })
	j := sort.Search(len(c.Gaps), func(i int) bool { return c.Gaps[i].NS > captureEnd })
	k := sort.Search(len(c.Snapshots), func(i int) bool { return c.Snapshots[i].NS > captureEnd })
	r := &ls5ClientReport{Schema: ls5Schema, ls5Coverage: c.ls5Coverage,
		ls5Events: ls5Events{Applied: c.Applied[:i], Gaps: c.Gaps[:j], Snapshots: c.Snapshots[:k]}}
	if i < len(c.Applied) || j < len(c.Gaps) || k < len(c.Snapshots) {
		r.AfterCaptureEnd = &ls5Events{Applied: c.Applied[i:], Gaps: c.Gaps[j:], Snapshots: c.Snapshots[k:]}
	}
	return r
}
