package handler_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/handler"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
)

func TestWorldtbsOwnerRealSettledCancellationDrains(t *testing.T) {
	h := openOwnerFixture(t, "settled")
	h.bootstrap(t, 801, 1, 3)
	before := h.claim(t, 801, "cancel.executor")
	request := commitRequest(before, 1)
	gate := &handler.WorldTbsOwnerHold{Entered: make(chan struct{}), Release: make(chan struct{}), Completed: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(gate.Release) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, err := handler.NewWorldTbsHeldClient(h.scheduler, gate)
	if err != nil {
		t.Fatal(err)
	}
	type reply struct {
		value any
		err   error
		early bool
	}
	done := make(chan reply, 1)
	go func() {
		value, err := client.Commit(ctx, int64(before.State.Unit.ID), request)
		early := false
		select {
		case <-gate.Completed:
		default:
			early = true
		}
		done <- reply{value, err, early}
	}()
	receiveOwner(t, gate.Entered)
	cancel()
	// Positive barrier establishes that the real handler holds its entity lock.
	// A bounded negative observation checks cancellation cannot return early.
	select {
	case result := <-done:
		t.Fatal("settled request returned while accepted handler was still blocked", result.err)
	case <-time.After(25 * time.Millisecond):
	}
	release()
	result := receiveOwner(t, done)
	if result.early {
		t.Fatal("request observed return before actual handler completion")
	}
	after := h.read(t, 801)
	committed := result.err == nil
	if committed {
		row, ok := result.value.(state.Snapshot)
		if !ok || row != after || after.Revision != before.Revision+1 || after.State.Unit.HP != before.State.Unit.HP-1 || after.State.Charge != before.State.Charge-1 {
			t.Fatal("successful settled reply differs from authority")
		}
	} else {
		if !errors.Is(result.err, context.Canceled) || after != before {
			t.Fatal("cancelled transaction left partial authority", result.err)
		}
	}
	h.assertMongo(t, after)
	// Both future cancellation policies are safe only if the actual final reply
	// agrees with the complete transaction. Persist the observed outcome rather
	// than claiming RequestSettled forces success or increases durability.
	writeOwnerJSON(t, filepath.Join(h.root, "settled.json"), map[string]any{"returned_before_handler": result.early, "committed": committed, "before_revision": before.Revision, "after_revision": after.Revision, "mongodb_equal": true})
}
