package roomrun

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

// 一个早已发出的 Create 在 owner 前的队列里延迟，迟到的执行不受客户端超时控制。
type queuedFirst struct {
	domain.Rooms
	blocked       atomic.Bool
	ready, resume chan struct{}
}

func (q *queuedFirst) Create(ctx context.Context, spec domain.Spec) (domain.Ref, error) {
	if q.blocked.CompareAndSwap(false, true) {
		close(q.ready)
		<-q.resume
		ctx = context.WithoutCancel(ctx)
	}
	return q.Rooms.Create(ctx, spec)
}

func TestQueuedCreateCannotReviveAfterEndAndTombstoneGC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop := &fixedBus{handlers: map[string]bus.RpcHandlerFunc{}}
		opens := 0
		s := owner(t, loop, &opens)
		q := &queuedFirst{Rooms: s, ready: make(chan struct{}), resume: make(chan struct{})}
		b, err := newPhysics(q, playConfig())
		if err != nil {
			t.Fatal(err)
		}
		p := mustPlan(t, b, lineup())
		done := make(chan error, 1)
		go func() { _, err := b.Open(t.Context(), p); done <- err }()
		<-q.ready
		if err = b.End(t.Context(), p, ""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		close(q.resume)
		if err = <-done; !errors.Is(err, domain.ErrCreateExpired) || opens != 1 {
			t.Fatalf("queued create crossed End after tombstone expiry: opens=%d err=%v", opens, err)
		}
	})
}

type legacyOwner struct{ domain.Rooms }

func (legacyOwner) Describe(context.Context) (string, error) {
	return "ab0123456789abcdef0123456789cdef", nil
}
func TestCannotPlanAgainstUnfencedOwner(t *testing.T) {
	b, err := newPhysics(legacyOwner{}, playConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Plan(t.Context(), lineup()); err == nil {
		t.Fatal("silently used old server that ignores absolute deadlines")
	}
}

func TestBuildRejectsBrokenConfiguration(t *testing.T) {
	b := &fixedBus{}
	c := playConfig()
	if _, err := (Config{Physics: []PhysicsConfig{c, c}}).Build(b, nil, nil); err == nil {
		t.Fatal("duplicate mode")
	}
	if _, err := (Config{Physics: []PhysicsConfig{c}}).Build(nil, nil, nil); err == nil {
		t.Fatal("missing bus")
	}
	registry, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup("default"); ok {
		t.Fatal("unknown mode fallback")
	}
	if _, err = NewRegistry(map[string]Backend{"broken": (*Physics)(nil)}); err == nil {
		t.Fatal("typed nil backend")
	}
}
