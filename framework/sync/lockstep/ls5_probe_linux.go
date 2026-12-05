//go:build linux && single_room_study && repair_measure && rolling_history && lockstep_history5 && !repair_oracle

package lockstep

import "context"

const ls5ProbeEnabled = true

type ls5ProbeKey struct{}

// WithLS5CommitObserver scopes the study probe to this owner's Tick. The callback
// runs synchronously after history append and before encoding or sending; the
// frame and its inputs are read-only. No process-wide hook or wire metadata.
func WithLS5CommitObserver(ctx context.Context, observe func(Frame)) context.Context {
	return context.WithValue(ctx, ls5ProbeKey{}, observe)
}

func ls5ProbeCommit(ctx context.Context, f Frame) {
	if observe, _ := ctx.Value(ls5ProbeKey{}).(func(Frame)); observe != nil {
		observe(f)
	}
}
