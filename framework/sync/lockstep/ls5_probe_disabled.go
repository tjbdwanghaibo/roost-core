//go:build !linux || !single_room_study || !repair_measure || !rolling_history || !lockstep_history5 || repair_oracle

package lockstep

import "context"

const ls5ProbeEnabled = false

func ls5ProbeCommit(context.Context, Frame) {}
