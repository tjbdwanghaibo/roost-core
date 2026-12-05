//go:build !linux || !single_room_study || !repair_measure || !rolling_history || !lockstep_history5 || repair_oracle

package main

import (
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
)

// Compile-time-false call sites: no clock, hashing, callbacks, allocation or
// extra report field on ordinary builds and earlier measurement arms.
const ls5LedgerEnabled = false

type ls5Authority struct{}
type ls5Consumer struct{}
type ls5ClientReport struct{}

func newLS5Authority(time.Time) *ls5Authority                             { return nil }
func (*ls5Authority) created(lockstep.MatchConfig)                        {}
func (*ls5Authority) beforeTick() int64                                   { return 0 }
func (*ls5Authority) commit(lockstep.Frame, int64)                        {}
func (*ls5Authority) terminalDetails(m map[string]any) map[string]any     { return m }
func newLS5Consumer(time.Time) *ls5Consumer                               { return nil }
func (*ls5Consumer) consumed(lockstep.Delivery, *lockstep.FrameAssembler) {}
func (*ls5Consumer) report(int64) *ls5ClientReport                        { return nil }
