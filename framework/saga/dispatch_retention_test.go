package saga

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/mongo/mongotest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const testRetention = time.Minute

func retentionSaga(t *testing.T) (*simEngine, Command) {
	t.Helper()
	s := newSimEngine(t, func(o *Options) { o.TerminalRetention, o.ReceiptRetention = testRetention, testRetention })
	_, err := s.StartSaga(context.Background(), StartRequest{Type: "rally", BusinessKey: "retention", DefinitionVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	return s, s.waitCommand()
}

func resultFor(c Command) Completion {
	return Completion{CommandID: c.ID, IdempotencyKey: c.IdempotencyKey, SagaID: c.SagaID, Success: true}
}

func TestDispatchRetentionCoversWholeCommand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delta    time.Duration
		dispatch bool
	}{
		{"before", -time.Millisecond, true}, {"equal-exclusive-deadlines", 0, true}, {"after", time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, first := retentionSaga(t)
			s.advance(time.Second) // awaiting retry; replay only committed events, no in-memory clocks
			s.restart()
			s.clock.Set(first.CreatedAt.Add(testRetention - 2*time.Second + tc.delta))
			s.step()
			if tc.dispatch {
				retry := s.waitCommand()
				if retry.Attempt != 2 || retry.IdempotencyKey != first.IdempotencyKey || !retry.DeadlineAt.Equal(first.CreatedAt.Add(testRetention-time.Second+tc.delta)) {
					t.Fatalf("retry = %+v", retry)
				}
				return
			}
			s.restart()
			r, err := s.e.Get(context.Background(), first.SagaID)
			if err != nil || r.Status != StatusManualRequired || r.Phase != first.Phase || r.Step != first.Step || r.Attempt != 1 || r.LastError == "" || !r.NextRunAt.IsZero() || len(s.commands) != 0 {
				t.Fatalf("unsafe redelivery: status=%v attempt=%d commands=%d err=%v", r.Status, r.Attempt, len(s.commands), err)
			}
			cold, err := toColdRecordDoc(r).validated()
			if err != nil || cold.ReceiptHold != first.IdempotencyKey {
				t.Fatalf("cold projection lost receipt hold: %+v %v", cold, err)
			}
			before := r.Version
			if _, err = s.Resume(context.Background(), ResumeRequest{ID: r.ID}); !errors.Is(err, ErrReceiptsExpired) || s.record(r.ID).Version != before {
				t.Fatalf("fenced resume: %v", err)
			}
			if r, err = s.Complete(context.Background(), resultFor(first)); err != nil || r.Status != StatusManualRequired || r.LateStep != 1 {
				t.Fatalf("late result = %+v %v", r, err)
			}
			if _, err = s.Resume(context.Background(), ResumeRequest{ID: r.ID}); err != nil {
				t.Fatalf("known late success: first compensation refused: %v", err)
			}
			if c := s.waitCommand(); c.Phase != PhaseCompensate || c.Step != first.Step {
				t.Fatalf("not a first compensation: %+v", c)
			}
		})
	}
}

// Recover the authoritative state from a checksummed snapshot (no test-only
// fields are carried to the recovered partition).
func restoreReceiptSnapshot(t *testing.T, s *simEngine, st *sagaState) {
	t.Helper()
	body, err := json.Marshal([]sagaState{*st})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	states, err := decodeSnapshotBody(body, snapshotManifest{Size: len(body), SHA256: hex.EncodeToString(sum[:])}, s.e.layout, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.p.sagas[st.Record.ID] = &states[0]
}

func TestDispatchRetentionLegacySnapshotAndCommands(t *testing.T) {
	s, first := retentionSaga(t)
	// Strip only the additive dispatch evidence from the *actual* committed v4 event.
	ev := s.events[len(s.events)-1]
	ev.Saga.Dispatches = nil
	ev.Command.ReceiptWindow = DispatchWindow{}
	raw, err := encodeEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := decodeCommandEvent(&fnats.JetStreamMsg{Data: raw})
	if err != nil {
		t.Fatal(err)
	}
	// Even a first command already in the stream might be a redelivery. No
	// historical retention is known. The signed deadline is still in the future.
	client := mongotest.NewClient()
	inbox, err := NewMongoStepInbox(client, "test", "receipts", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	inbox.now = s.clock.Now
	calls := 0
	handler := func(context.Context, Command) (Completion, error) { calls++; return Completion{Success: true}, nil }
	if o, err := inbox.Handle(t.Context(), legacy, handler); err != nil || o.Kind != StepExpired || calls != 0 {
		t.Fatalf("unproven signed v4 command: %v, calls=%d err=%v", o.Kind, calls, err)
	}
	_, err = client.Database("test").Collection("receipts").InsertOne(t.Context(), bson.M{"_id": first.IdempotencyKey, "command_id": first.ID, "success": true, "at": first.CreatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if o, err := inbox.Handle(t.Context(), legacy, handler); err != nil || o.Kind != StepReplayed || o.Completion.CommandID != first.ID || calls != 0 {
		t.Fatalf("v4 receipt did not replay: %+v calls=%d err=%v", o, calls, err)
	}
	restoreReceiptSnapshot(t, s, &ev.Saga)
	s.advance(time.Second)
	s.advance(backoffPassed)
	if r := s.record(first.SagaID); r.Status != StatusManualRequired || len(s.commands) != 0 {
		t.Fatalf("legacy history treated as new/current-R: %v, commands=%d", r.Status, len(s.commands))
	}
}

func TestDispatchRetentionAfterBounceAndLateSuccess(t *testing.T) {
	for _, bounce := range []bool{false, true} {
		s, first := retentionSaga(t)
		if _, err := s.Complete(t.Context(), resultFor(first)); err != nil {
			t.Fatal(err)
		}
		original := s.waitCommand()
		s.advance(time.Second)
		s.advance(backoffPassed)
		retry := s.waitCommand()
		if retry.ReceiptWindow != original.ReceiptWindow {
			t.Fatal("attempt moved the receipt window")
		}
		s.clock.Advance(2 * testRetention)
		c := resultFor(retry)
		c.Success, c.Retryable, c.Bounced, c.Error = false, true, bounce, "retry later"
		if bounce {
			c.Route = "another-owner"
		}
		r, err := s.Complete(t.Context(), c)
		if err != nil || r.ReceiptHold != original.IdempotencyKey || s.p.sagas[r.ID].Ops[r.ReceiptHold].Closure != OperationAbandoned || len(s.commands) != 0 {
			t.Fatalf("retryable/bounced result did not leave an abandoned manual operation: %+v %v", r, err)
		}
		s.restart()
		assertRetentionOperatorsRefused(t, s, r)
		r, err = s.Complete(t.Context(), resultFor(original))
		if err != nil || r.Status != StatusManualRequired || r.ReceiptHold != "" || r.LateStep != original.Step+1 || len(s.commands) != 0 {
			t.Fatalf("lost late success of the original attempt: %+v %v", r, err)
		}
	}
}

func assertRetentionOperatorsRefused(t *testing.T, s *simEngine, before Record) {
	t.Helper()
	_, resume := s.Resume(t.Context(), ResumeRequest{ID: before.ID})
	_, comp := s.Compensate(t.Context(), before.ID, "operator", time.Time{})
	r := s.record(before.ID)
	if !errors.Is(resume, ErrReceiptsExpired) || !errors.Is(comp, ErrReceiptsExpired) || r.Version != before.Version || r.Incarnation != before.Incarnation || len(s.commands) != 0 {
		t.Fatalf("manual route escaped hold: resume=%v compensate=%v record=%+v", resume, comp, r)
	}
}

func TestDispatchRetentionUnrelatedLateSuccessKeepsCompensationHold(t *testing.T) {
	s, first := retentionSaga(t)
	if _, err := s.Complete(t.Context(), resultFor(first)); err != nil {
		t.Fatal(err)
	}
	abandoned := s.waitCommand()
	s.advance(time.Second)
	s.advance(backoffPassed)
	s.waitCommand()
	s.advance(time.Second)
	s.step()
	undo := s.waitCommand()
	s.advance(2 * testRetention)
	r, err := s.Complete(t.Context(), resultFor(abandoned))
	if err != nil || r.ReceiptHold != undo.IdempotencyKey || r.LateStep != abandoned.Step+1 || r.Status != StatusManualRequired {
		t.Fatalf("late success of a DIFFERENT key cleared the hold: %+v %v", r, err)
	}
	restoreReceiptSnapshot(t, s, s.p.sagas[r.ID])
	assertRetentionOperatorsRefused(t, s, r)
}

func TestDispatchRetentionRouteAndResumeDoNotMoveWindow(t *testing.T) {
	s := newSimEngine(t, func(o *Options) { o.TerminalRetention, o.ReceiptRetention = testRetention, testRetention })
	d := testDefinition()
	d.Type = "routed-retention"
	d.Steps[0].Routed = true
	if err := s.e.Register(d); err != nil {
		t.Fatal(err)
	}
	r, err := s.StartSaga(t.Context(), StartRequest{Type: d.Type, BusinessKey: "route", DefinitionVersion: 1, Route: "a", DeadlineAt: s.clock.Now().Add(3 * testRetention)})
	if err != nil {
		t.Fatal(err)
	}
	first := s.waitCommand()
	w := first.ReceiptWindow
	s.clock.Advance(20 * time.Second)
	bounce := resultFor(first)
	bounce.Success, bounce.Bounced, bounce.Retryable, bounce.Error, bounce.Route = false, true, true, "moved", "b"
	if _, err = s.Complete(t.Context(), bounce); err != nil {
		t.Fatal(err)
	}
	s.advance(backoffPassed)
	moved := s.waitCommand()
	if moved.Route != "b" || moved.ReceiptWindow != w {
		t.Fatalf("route reset the window: %+v", moved)
	}
	refused := resultFor(moved)
	refused.Success, refused.Error = false, "declined"
	if _, err = s.Complete(t.Context(), refused); err != nil {
		t.Fatal(err)
	}
	s.clock.Advance(20 * time.Second)
	if _, err = s.Resume(t.Context(), ResumeRequest{ID: r.ID}); err != nil {
		t.Fatal(err)
	}
	reopened := s.waitCommand()
	if reopened.Attempt != 1 || reopened.ReceiptWindow != w {
		t.Fatalf("resume reset the window: %+v", reopened)
	}
	s.advance(time.Second)
	s.restart()
	s.e.opts.ReceiptRetention *= 10 // no retroactive extension
	s.clock.Set(w.Until)
	s.step()
	if r := s.record(r.ID); r.ReceiptHold != first.IdempotencyKey || len(s.commands) != 0 {
		t.Fatalf("increased R revived the operation: %+v", r)
	}
}

func TestDispatchRetentionLegacyAttemptZero(t *testing.T) {
	s, first := retentionSaga(t)
	no := resultFor(first)
	no.Success, no.Error = false, "refused"
	if _, err := s.Complete(t.Context(), no); err != nil {
		t.Fatal(err)
	}
	future := s.clock.Now().Add(10 * time.Second)
	r, err := s.Resume(t.Context(), ResumeRequest{ID: first.SagaID, Now: future})
	if err != nil || r.Attempt != 0 || r.Incarnation == 0 {
		t.Fatalf("setup: %+v %v", r, err)
	}
	legacy := s.p.sagas[r.ID].clone()
	legacy.Dispatches = nil
	restoreReceiptSnapshot(t, s, legacy)
	s.clock.Set(future)
	s.step()
	if r := s.record(r.ID); r.Status != StatusManualRequired || len(s.commands) != 0 {
		t.Fatalf("legacy reopened attempt zero was treated as a first dispatch: %+v", r)
	}

	// A real v4 start record, unlike the reopened one, has never opened or closed any operation.
	start, err := newStartRecord(StartRequest{Type: "rally", DefinitionVersion: 1, BusinessKey: "unissued"}, IDOf("rally", "unissued"), "old-start", future)
	if err != nil {
		t.Fatal(err)
	}
	s.seed(start)
	restoreReceiptSnapshot(t, s, s.p.sagas[start.ID])
	s.advance(5 * testRetention)
	if c := s.waitCommand(); c.SagaID != start.ID || c.Attempt != 1 || !c.ReceiptWindow.First.Equal(s.clock.Now()) {
		t.Fatalf("old, never-issued start: %+v", c)
	}
}

func runReceiptAt(t *testing.T, h *nativeHarness, c Command, at time.Time, retention time.Duration) (StepOutcome, error) {
	t.Helper()
	run := newNativeRun(c, retention)
	run.now = func() time.Time { return at }
	err := h.body(t.Context(), NativeStep{command: c, run: run})
	return run.result(), err
}

func TestDispatchRetentionPinnedNativeAndLegacyReceipt(t *testing.T) {
	s, first := retentionSaga(t)
	h := newNativeHarness()
	at := s.clock.Now()
	const short = 10 * time.Second
	if o, err := runReceiptAt(t, h, first, at, short); err != nil || o.Kind != StepExecuted {
		t.Fatalf("new receipt: %v %v", o, err)
	}
	// Another normal saga committing on the same entity under the shorter
	// retention would prune a relative receipt now; the signed (longer) promise survives.
	makeOther := func(at time.Time) Command {
		other, _ := retentionSaga(t)
		r, err := other.StartSaga(t.Context(), StartRequest{Type: "rally", BusinessKey: "other", DefinitionVersion: 1, Now: at})
		if err != nil {
			t.Fatal(err)
		}
		c := other.waitCommand()
		if c.SagaID != r.ID {
			t.Fatal("wrong other command")
		}
		return c
	}
	later := at.Add(30 * time.Second)
	if o, err := runReceiptAt(t, h, makeOther(later), later, short); err != nil || o.Kind != StepExecuted {
		t.Fatalf("shorter setting did not run prune: %+v %v", o, err)
	}
	if got := h.stored(t, first).ExpiresAt; got < first.ReceiptWindow.Until.UnixMilli() {
		t.Fatalf("lost pinned expiry: %d", got)
	}
	legacy := first
	legacy.ReceiptWindow = DispatchWindow{}
	if o, err := runReceiptAt(t, h, legacy, later, testRetention); err != nil || o.Kind != StepReplayed {
		t.Fatalf("restored setting lost receipt: %+v %v", o, err)
	}
	after := at.Add(2 * testRetention)
	if _, err := runReceiptAt(t, h, makeOther(after), after, short); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.entity.receipts[first.IdempotencyKey]; ok {
		t.Fatal("pinned receipt was not finite")
	}
	if o, err := runReceiptAt(t, h, legacy, at, testRetention); err != nil || o.Kind != StepExpired {
		t.Fatalf("old command with missing proof should be replay only even inside its deadline: %+v %v", o, err)
	}
	h.entity.receipts[first.IdempotencyKey] = legacyStepReceipt(StepReceipt{CommandID: first.ID, At: at.UnixMilli(), Success: true})
	if o, err := runReceiptAt(t, h, legacy, after, testRetention); err != nil || o.Kind != StepReplayed || o.Completion.CommandID != first.ID {
		t.Fatalf("legacy success: %+v %v", o, err)
	}
}

func TestDispatchRetentionMalformedNativeReceiptsNotPruned(t *testing.T) {
	s, c := retentionSaga(t)
	h := newNativeHarness()
	at := s.clock.Now()
	for key, raw := range map[string]string{"missing": `{"v":2,"command_id":"old","success":true,"at":3}`, "backwards": `{"v":2,"command_id":"old","success":true,"at":3,"expires_at":2}`, "unreadable": `{"v":2,"command_id":"old","success":true,"at":3,"expires_at":"unknown"}`} {
		h.entity.receipts[key] = []byte(raw)
	}
	if o, err := runReceiptAt(t, h, c, at, testRetention); err != nil || o.Kind != StepExecuted {
		t.Fatalf("pruning transaction: %+v %v", o, err)
	}
	for _, key := range []string{"missing", "backwards", "unreadable"} {
		if _, ok := h.entity.receipts[key]; !ok {
			t.Fatalf("corrupt v2 receipt %q pruned", key)
		}
		bad := c
		bad.IdempotencyKey = key
		if _, err := runReceiptAt(t, h, bad, at, testRetention); !errors.Is(err, ErrInvalidRecord) || h.business != 1 {
			t.Fatalf("bad receipt %q permitted business: %v runs=%d", key, err, h.business)
		}
	}
}

func TestDispatchRetentionMongoExpirySurvivesConfigurationChange(t *testing.T) {
	s, first := retentionSaga(t)
	client := mongotest.NewClient()
	inbox, err := NewMongoStepInbox(client, "test", "receipts", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = inbox.EnsureInfrastructure(t.Context()); err != nil {
		t.Fatal(err)
	}
	inbox.now = s.clock.Now
	runs := 0
	handler := func(context.Context, Command) (Completion, error) { runs++; return Completion{Success: true}, nil }
	if o, err := inbox.Handle(t.Context(), first, handler); err != nil || o.Kind != StepExecuted {
		t.Fatalf("absolute receipt: %+v %v", o, err)
	}
	var doc bson.M
	if err = client.Database("test").Collection("receipts").FindOne(t.Context(), bson.M{"_id": first.IdempotencyKey}, &doc); err != nil {
		t.Fatal(err)
	}
	if _, relative := doc["at"]; relative {
		t.Fatal("new document still subject to relative TTL")
	}
	var receipt mongoStepReceiptDoc
	if err = client.Database("test").Collection("receipts").FindOne(t.Context(), bson.M{"_id": first.IdempotencyKey}, &receipt); err != nil || receipt.ExpiresAt.Before(first.ReceiptWindow.Until) {
		t.Fatalf("short setting shortened the absolute expiry: %s %v", receipt.ExpiresAt, err)
	}
	inbox.retention = testRetention
	s.clock.Advance(30 * time.Second)
	if o, err := inbox.Handle(t.Context(), first, handler); err != nil || o.Kind != StepReplayed || runs != 1 {
		t.Fatalf("restored setting: %+v runs=%d err=%v", o, runs, err)
	}
}

func TestDispatchRetentionIsPerOperation(t *testing.T) {
	s, first := retentionSaga(t)
	s.clock.Advance(3 * testRetention)
	// Success queued during downtime settles before timers. The next step and direction have never been sent.
	if _, err := s.Complete(context.Background(), resultFor(first)); err != nil {
		t.Fatal(err)
	}
	second := s.waitCommand()
	if second.Step != 1 || second.Attempt != 1 {
		t.Fatalf("first dispatch of the second step: %+v", second)
	}
	failure := resultFor(second)
	failure.Success, failure.Error = false, "refused"
	if _, err := s.Complete(context.Background(), failure); err != nil {
		t.Fatal(err)
	}
	undo := s.waitCommand()
	if undo.Phase != PhaseCompensate || undo.Step != first.Step {
		t.Fatalf("first undo: %+v", undo)
	}
	s.advance(time.Second)
	s.advance(2 * testRetention)
	r := s.record(first.SagaID)
	if r.Status != StatusManualRequired || r.Phase != PhaseCompensate || len(s.commands) != 0 {
		t.Fatalf("unsafe undo: status=%v commands=%d", r.Status, len(s.commands))
	}
	if _, err := s.Compensate(context.Background(), r.ID, "operator", time.Time{}); !errors.Is(err, ErrReceiptsExpired) || s.record(r.ID).Version != r.Version {
		t.Fatalf("fenced compensation: %v", err)
	}
}
