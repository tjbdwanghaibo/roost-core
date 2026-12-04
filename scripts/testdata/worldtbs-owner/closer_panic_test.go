package handler_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
)

func TestWorldtbsOwnerRealCloserPanicRetainsOwnership(t *testing.T) {
	for _, mode := range []string{"direct", "builder", "ingress"} {
		t.Run(mode, func(t *testing.T) {
			h := openOwnerFixture(t, "panic"+mode)
			h.bootstrap(t, 601, 1, 3)
			h.syntheticCloserFailure = true // no controller workers/resources exist in this probe
			rejected := errors.New("controlled builder rejection")
			var calls atomic.Int32
			var inside *worldowners.Session
			s, err := h.owners.Open(t.Context(), []int64{601}, func(_ context.Context, session *worldowners.Session) (func(), error) {
				inside = session
				closer := func() { calls.Add(1); panic("controlled closer panic") }
				if mode == "builder" {
					return closer, rejected
				}
				return closer, nil
			})
			if mode == "builder" {
				if s != nil || !errors.Is(err, rejected) || !errors.Is(err, state.ErrCloseIncomplete) {
					t.Fatal("builder failure lost cleanup failure", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if mode == "ingress" {
				if err := app.CloseRegisteredIngress(t.Context(), h.registry); !errors.Is(err, app.ErrDrainIncomplete) || !errors.Is(err, state.ErrCloseIncomplete) || !strings.Contains(err.Error(), "controlled closer panic") {
					t.Fatal("App did not preserve failed drain and its cause", err)
				}
			}
			for range 2 {
				if err := inside.Close(); !errors.Is(err, state.ErrCloseIncomplete) {
					t.Fatal("repeated Close lost failure or returned success", err)
				}
			}
			if calls.Load() != 1 {
				t.Fatal("retried partially executed closer", calls.Load())
			}
			if mode != "ingress" {
				extra, err := h.owners.Open(t.Context(), []int64{601}, func(context.Context, *worldowners.Session) (func(), error) { return func() {}, nil })
				if extra != nil {
					_ = extra.Close()
				}
				if !errors.Is(err, state.ErrBusy) {
					t.Fatal("failed closer released ownership", err)
				}
			}
			for range 2 {
				// Explicit ingress failure preserves both the owner cause and the App
				// marker. The coordinator itself no longer raises a second panic.
				if err := h.owners.CloseIngress(t.Context()); !errors.Is(err, app.ErrDrainIncomplete) || !errors.Is(err, state.ErrCloseIncomplete) {
					t.Fatal("direct ingress close lost failure classification", err)
				}
				if err := app.CloseRegisteredIngress(t.Context(), h.registry); !errors.Is(err, app.ErrDrainIncomplete) || !errors.Is(err, state.ErrCloseIncomplete) || !strings.Contains(err.Error(), "controlled closer panic") {
					t.Fatal("App forgot failed drain", err)
				}
			}
			if !h.runtime.Ready() {
				t.Fatal("failed drain changed persistence readiness")
			}
			if _, err := h.owners.Open(t.Context(), []int64{601}, func(context.Context, *worldowners.Session) (func(), error) { return func() {}, nil }); !errors.Is(err, state.ErrClosed) {
				t.Fatal("failed ingress reopened admission", err)
			}
		})
	}
}
