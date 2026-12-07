package lockstep_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

func TestTCPSenderOrderedStreamConstructor(t *testing.T) {
	// Existing users can store the constructor as a function value, not just call it with five arguments.
	var newSender func(uint32, int, func(nettransport.SessionID) (string, bool),
		func(context.Context, string, uint32, []byte) error,
		func(context.Context, string, uint32, []byte) error) (*lockstep.TCPSender, error) = lockstep.NewTCPSender
	var writes []string
	push := func(kind string) func(context.Context, string, uint32, []byte) error {
		return func(ctx context.Context, session string, route uint32, data []byte) error {
			if ctx == nil || session != "stream" || route != 42 {
				t.Fatalf("wrong route: ctx=%v session=%q route=%d", ctx, session, route)
			}
			writes = append(writes, kind+string(data))
			return nil
		}
	}
	resolves := 0
	resolve := func(id nettransport.SessionID) (string, bool) {
		resolves++
		if id == 7 {
			return "stream", true
		}
		return "", id == 8 // both an empty binding and an unknown ID are detached
	}
	s, err := newSender(42, 0, resolve, push("admit:"), push("written:"))
	if err != nil {
		t.Fatal(err)
	}
	if !s.PacesReliableToLink() || s.MaxDatagramPayload() != wire.DefaultMaxPayload || s.MaxReliableBytes() != wire.DefaultMaxPayload {
		t.Fatal("lost the write-paced reliable path or the default packet limit")
	}
	if err := s.SendReliable(nil, 7, []byte("tail")); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushReliable(nil, 7); err != nil {
		t.Fatal(err)
	}
	if err := s.SendDatagram(nil, 7, []byte("live")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(writes, []string{"written:tail", "admit:live"}) {
		t.Fatalf("single ordered stream: %v", writes)
	}
	for _, id := range []nettransport.SessionID{8, 9} {
		if err := s.FlushReliable(context.Background(), id); !errors.Is(err, lockstep.ErrPlayerDetached) {
			t.Fatalf("flush of detached session %d: %v", id, err)
		}
	}
	before := resolves
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.FlushReliable(ctx, 7); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled flush: %v", err)
	}
	func() {
		_, release := fctx.NewContext(fctx.WithShortWorker())
		defer release()
		if err := s.FlushReliable(context.Background(), 7); !errors.Is(err, fctx.ErrBlockingInBusinessWorker) {
			t.Fatalf("worker flush: %v", err)
		}
	}()
	if resolves != before {
		t.Fatal("canceled/worker flush touched the resolver")
	}
}

func TestTCPSenderWithFlushReturnsBarrierFailure(t *testing.T) {
	ctx := context.Background()
	barrierErr := errors.New("tail not acknowledged")
	resolve := func(id nettransport.SessionID) (string, bool) { return "recovery", id == 7 }
	push := func(context.Context, string, uint32, []byte) error { return nil }
	calls := 0
	s, err := lockstep.NewTCPSenderWithFlush(42, 0, resolve, push, push, func(got context.Context, session string) error {
		calls++
		if got != ctx || session != "recovery" {
			t.Fatalf("barrier called for the wrong session/context: %q %v", session, got)
		}
		return barrierErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FlushReliable(ctx, 7); !errors.Is(err, barrierErr) || calls != 1 {
		t.Fatalf("missing transport failure: err=%v calls=%d", err, calls)
	}
}
