package handler_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
)

type openedOwnerSession struct {
	session *worldowners.Session
	err     error
}

func receiveOwner[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("barrier timeout")
		var zero T
		return zero
	}
}
func waitOwnerClosed(t *testing.T, s *worldowners.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		_, _, err := s.Inputs()
		if errors.Is(err, state.ErrClosed) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("session did not close admission")
		default:
			runtime.Gosched()
		}
	}
}
func openOwnerGate(t *testing.T, h *ownerFixture, unique int64) (*worldowners.Session, func(), func(), <-chan struct{}, <-chan openedOwnerSession) {
	t.Helper()
	entered := make(chan *worldowners.Session, 1)
	buildGate := make(chan struct{})
	closeEntered := make(chan struct{})
	closeGate := make(chan struct{})
	result := make(chan openedOwnerSession, 1)
	var buildOnce, closeOnce sync.Once
	releaseBuild := func() { buildOnce.Do(func() { close(buildGate) }) }
	releaseCloser := func() { closeOnce.Do(func() { close(closeGate) }) }
	t.Cleanup(func() { releaseBuild(); releaseCloser() })
	go func() {
		s, err := h.owners.Open(t.Context(), []int64{unique}, func(_ context.Context, s *worldowners.Session) (func(), error) {
			entered <- s
			<-buildGate
			return func() { close(closeEntered); <-closeGate }, nil
		})
		result <- openedOwnerSession{s, err}
	}()
	s := receiveOwner(t, entered)
	return s, releaseBuild, releaseCloser, closeEntered, result
}
func TestWorldtbsOwnerRealConstructionCloseRetainsOwners(t *testing.T) {
	h := openOwnerFixture(t, "construct")
	h.bootstrap(t, 401, 1, 3)
	s, releaseBuild, releaseCloser, closerEntered, opened := openOwnerGate(t, h, 401)
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	waitOwnerClosed(t, s)
	checkBusy := func() {
		t.Helper()
		extra, err := h.owners.Open(t.Context(), []int64{401}, func(context.Context, *worldowners.Session) (func(), error) { return func() {}, nil })
		if extra != nil {
			extra.Close()
		}
		if !errors.Is(err, state.ErrBusy) {
			t.Fatal("old construction/closer released owners early", err)
		}
		select {
		case <-closed:
			t.Fatal("Close completed before construction and closer drained")
		default:
		}
	}
	checkBusy()
	releaseBuild()
	receiveOwner(t, closerEntered)
	checkBusy()
	releaseCloser()
	result := receiveOwner(t, opened)
	if !errors.Is(result.err, state.ErrClosed) {
		t.Fatal(result.err)
	}
	receiveOwner(t, closed)
	next, err := h.owners.Open(t.Context(), []int64{401}, func(context.Context, *worldowners.Session) (func(), error) { return func() {}, nil })
	if err != nil {
		t.Fatal("owner was not released after actual close", err)
	}
	next.Close()
	current := h.read(t, 401)
	if current.State.Unit.HP != 1000 || current.State.Charge != 3 {
		t.Fatal("construction/close changed business resources")
	}
	h.assertMongo(t, current)
}
func TestWorldtbsOwnerRealIngressDeadlineKeepsConstruction(t *testing.T) {
	h := openOwnerFixture(t, "drain")
	h.bootstrap(t, 501, 1, 3)
	s, releaseBuild, releaseCloser, closerEntered, opened := openOwnerGate(t, h, 501)
	deadline, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	err := h.owners.CloseIngress(deadline)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("uncompleted construction reported drained", err)
	}
	waitOwnerClosed(t, s)
	drained := make(chan error, 1)
	go func() { drained <- h.owners.CloseIngress(t.Context()) }()
	select {
	case err := <-drained:
		t.Fatal("second drain returned before construction", err)
	default:
	}
	releaseBuild()
	receiveOwner(t, closerEntered)
	select {
	case err := <-drained:
		t.Fatal("drain returned before actual closer", err)
	default:
	}
	releaseCloser()
	result := receiveOwner(t, opened)
	if !errors.Is(result.err, state.ErrClosed) {
		t.Fatal(result.err)
	}
	if err := receiveOwner(t, drained); err != nil {
		t.Fatal(err)
	}
	if _, err := h.owners.Open(t.Context(), []int64{501}, func(context.Context, *worldowners.Session) (func(), error) { return func() {}, nil }); !errors.Is(err, state.ErrClosed) {
		t.Fatal("shutdown reopened admission", err)
	}
}
