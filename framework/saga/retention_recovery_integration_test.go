//go:build integration

package saga

import (
	"context"
	"strings"
	"testing"
	"time"

	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// Wait only for an observable commit / snapshot, never for business time to
// pass. The clock is frozen while polling, and only moved by the scenario.
func retentionRecoveryAwait(t *testing.T, label string, done func() bool) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for !done() {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", label)
		}
	}
}

// 两笔相同流程都已经派出第一步、正常等结果超时、进入退避。停所有者后只回送其中
// 一笔在第一次派发时已有的成功结果。重启时，时钟已走过完整的回执保留期。既不能
// 再给旧步骤执行权限，也不能丢掉已有效的结果或拦下它所开启的真正新步骤。
func TestRealRetentionRecoveryFromCommittedSnapshot(t *testing.T) {
	// scripts/nats-cluster.sh test selects TestReal* on a disposable test cluster;
	// realLayout allocates distinct streams, snapshots and consumers for each run.
	endpoint := realJSURL(t)
	layout := realLayout(t, endpoint, 1, 1)
	conn := dialRealJS(t, endpoint)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	clock := &testClock{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	const stepTime = 10 * time.Second
	step := func(name string) Step {
		return Step{Name: name, ForwardTopic: "sample." + name, Timeout: stepTime, MaxAttempts: 3, BackoffMin: time.Second, BackoffMax: time.Second}
	}
	def := Definition{Type: "sample", Version: 1, Steps: []Step{step("prepare"), step("finish")}}
	opts := realEngineOptions(layout, []int{0})
	opts.Replicas, opts.Clock, opts.StreamMaxBytes = 1, clock.Now, 8<<20
	opts.ReceiptRetention = DefaultOptions().ReceiptRetention
	opts.SnapshotInterval = stepTime
	opts.Writer = "before"
	owner := startRealEngineWith(t, dialRealJS(t, endpoint), opts, def)
	clientOpts := opts
	clientOpts.Owned, clientOpts.Writer = nil, "client"
	client := startRealEngineWith(t, conn, clientOpts, def) // sender / query client, never an owner

	start := func(key string) Record {
		t.Helper()
		r, err := client.StartSaga(ctx, StartRequest{Type: def.Type, DefinitionVersion: def.Version, BusinessKey: key})
		if err != nil || r.Status != StatusWaiting || r.Step != 0 || r.Attempt != 1 {
			t.Fatalf("start %s: status=%s step=%d attempt=%d err=%v", key, r.Status, r.Step, r.Attempt, err)
		}
		return r
	}
	a, b := start("requires-review"), start("result-in-transit")

	// The command stream is observed, not executed. Keep a dummy result from
	// each original command while it is valid; only their delivery is delayed.
	original := map[string]Completion{}
	for _, event := range readPartitionEvents(t, conn.log, layout, 0) {
		c := event.Command
		if c == nil {
			continue
		}
		if _, repeat := original[c.SagaID]; repeat || c.Phase != PhaseForward || c.StepName != "prepare" || c.Attempt != 1 {
			t.Fatalf("unexpected command before downtime: %+v", c)
		}
		original[c.SagaID] = Completion{CommandID: c.ID, IdempotencyKey: c.IdempotencyKey, SagaID: c.SagaID, Success: true, Data: []byte("prepared:" + c.BusinessKey)}
	}
	if len(original) != 2 || original[a.ID].CommandID != a.CommandID || original[b.ID].CommandID != b.CommandID {
		t.Fatalf("committed first-step commands do not match both start verdicts: %v", original)
	}

	clock.Advance(stepTime) // Both commands time out normally, with retries left.
	get := func(id string) Record {
		t.Helper()
		r, err := client.Get(ctx, id)
		if err != nil {
			t.Fatalf("query %s: %v", id, err)
		}
		return r
	}
	retentionRecoveryAwait(t, "both pending retries and a persisted snapshot", func() bool {
		return get(a.ID).Status == StatusPending && get(b.ID).Status == StatusPending && owner.Stats().Snapshots > 0
	})
	if err := owner.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(opts.ReceiptRetention + time.Hour) // owner is stopped; no real wait and no deadline edits
	if err := client.Complete(ctx, original[b.ID]); err != nil {
		t.Fatalf("append an existing result while the owner is offline: %v", err)
	}
	durable, pending, err := InspectPartitions(ctx, conn.log, layout, opts.Replicas)
	if err != nil || len(durable) != 2 || pending != 1 {
		t.Fatalf("offline inspection: records=%d unapplied inputs=%d err=%v", len(durable), pending, err)
	}
	for _, r := range durable {
		if (r.ID != a.ID && r.ID != b.ID) || r.Status != StatusPending || r.Attempt != 1 || r.Step != 0 {
			t.Fatalf("unexpected committed record before recovery: %+v", r)
		}
	}

	stream, filter := layout.StreamOf(0), layout.EventFilter(0)
	cut, err := conn.log.LastMsg(ctx, stream, filter)
	if err != nil {
		t.Fatal(err)
	}
	opts.Writer = "after"
	recovered := startRealEngineWith(t, dialRealJS(t, endpoint), opts, def)
	// The offline result is replayed before a new execution decision. With the
	// clock still frozen, a newer record version means the recovery decision
	// has committed, not merely that the process has started.
	for _, old := range durable {
		retentionRecoveryAwait(t, "a recovery decision for "+old.BusinessKey, func() bool { return get(old.ID).Version > old.Version })
	}
	manual := get(a.ID)
	if manual.Status != StatusManualRequired || !strings.Contains(strings.ToLower(manual.LastError), "receipt") {
		t.Fatalf("unresolved step must be queryable for manual review with a receipt reason: status=%s reason=%q", manual.Status, manual.LastError)
	}
	next := get(b.ID)
	if next.Status != StatusWaiting || next.Step != 1 || next.CompletedSteps != 1 || next.Attempt != 1 || string(next.Data) != string(original[b.ID].Data) {
		t.Fatalf("the existing success must open the previously unissued next step: %+v", next)
	}
	if err := client.Complete(ctx, Completion{SagaID: b.ID, CommandID: next.CommandID, IdempotencyKey: next.OperationKey, Success: true}); err != nil {
		t.Fatal(err)
	}
	if end := waitTerminal(t, client, b.ID, 10*time.Second); end.Status != StatusCompleted || end.CompletedSteps != len(def.Steps) {
		t.Fatalf("fresh step did not complete the old saga: %+v", end)
	}

	// Once manual, a success for the abandoned forward command is recorded for
	// review (the ordinary late-success contract); it is not permission to act.
	if err := client.Complete(ctx, original[a.ID]); err != nil {
		t.Fatal(err)
	}
	retentionRecoveryAwait(t, "delivery of the delayed success to manual review", func() bool { return get(a.ID).Version > manual.Version })
	review := get(a.ID)
	if review.Status != StatusManualRequired || review.LateStep != 1 || string(review.LateData) != string(original[a.ID].Data) {
		t.Fatalf("manual review lost the existing first-step result: %+v", review)
	}

	// Stop the new writer before sampling its committed command history. With
	// no business-clock advance and only these few events after restart, no
	// post-recovery snapshot/purge can hide an extra dispatch.
	if err := recovered.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := recovered.Stats(); s.Snapshots != 0 || s.Purges != 0 {
		t.Fatalf("post-recovery command history cannot be counted unambiguously: snapshots=%d purges=%d", s.Snapshots, s.Purges)
	}
	end, err := conn.log.LastMsg(ctx, stream, filter)
	if err != nil || end.Seq <= cut.Seq {
		t.Fatalf("no committed recovery interval: before=%d after=%d err=%v", cut.Seq, end.Seq, err)
	}
	var after []Command
	err = conn.log.ReadRange(ctx, stream, []string{filter}, cut.Seq+1, end.Seq, func(msg fnats.LogMsg) error {
		ev, err := decodeEvent(msg.Data, layout, 0)
		if err == nil && ev.Command != nil {
			after = append(after, *ev.Command)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].ID != next.CommandID || after[0].SagaID != b.ID || after[0].Phase != PhaseForward || after[0].StepName != "finish" || after[0].Attempt != 1 || string(after[0].Payload) != string(original[b.ID].Data) {
		t.Fatalf("want exactly one committed command after recovery, the fresh next step; got %+v", after)
	}
	t.Logf("2 original commands; after %s offline: 0 reissues, 1 fresh step, manual reason=%q; both delayed results accounted for", opts.ReceiptRetention+time.Hour, manual.LastError)
}
