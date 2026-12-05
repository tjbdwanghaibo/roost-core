package relay_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// Stall only the leader check for an already opened room. A blocked check is not a
// successful heartbeat and must not stall the heartbeat of a completely unrelated room.
type slowHeartbeatStore struct {
	delivery.Store
	armed          atomic.Bool
	checks, saves  atomic.Int64
	first, release chan struct{}
}

func (s *slowHeartbeatStore) Acquire(ctx context.Context, k string, g uint64, owner string, create bool) (delivery.Record, error) {
	if !create && s.armed.Load() {
		if s.checks.Add(1) == 1 {
			close(s.first)
		}
		select {
		case <-ctx.Done():
			return delivery.Record{}, ctx.Err()
		case <-s.release:
		}
	}
	return s.Store.Acquire(ctx, k, g, owner, create)
}
func (s *slowHeartbeatStore) Save(ctx context.Context, k string, g, rev uint64, owner string, data []byte) (uint64, error) {
	s.saves.Add(1)
	return s.Store.Save(ctx, k, g, rev, owner, data)
}

func TestDeliveryRoomBlockedLeaseCheckDoesNotStallOtherRoom(t *testing.T) {
	s := &slowHeartbeatStore{Store: delivery.NewMemoryStore(), first: make(chan struct{}), release: make(chan struct{})}
	h := newHarness(t, false, func(c *relay.Config) {
		c.DeliveryBootID = "heartbeat-isolation"
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1 << 2}}
		c.DeliveryStore = s
		c.HeartbeatInterval = 15 * time.Millisecond
		c.AdmitTimeout = 5 * time.Second
		c.HostIdleTimeout = 30 * time.Second
	})
	dlrConnect(h, "blocked", "host", "recoverable", 1)
	h.connect("unrelated", "host", token.RoleHost, 2)
	before := s.saves.Load()
	s.armed.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.server.Run(ctx) }()
	defer func() { cancel(); close(s.release); <-done }()
	select {
	case <-s.first:
	case <-time.After(time.Second):
		t.Fatal("no durable fence read")
	}
	// Two or more later ticks, not merely the initial admission heartbeat.
	h.reports.wait(t, func(r relay.Report) bool {
		return r.Room == "unrelated" && r.Type == relay.EventHeartbeat && r.Seq >= 4
	})
	if s.checks.Load() != 1 || s.saves.Load() != before {
		t.Fatalf("blocked checks=%d; saves %d -> %d", s.checks.Load(), before, s.saves.Load())
	}
	h.reports.mu.Lock()
	defer h.reports.mu.Unlock()
	for _, r := range h.reports.reports {
		if r.Room == "blocked" && r.Type == relay.EventHeartbeat && r.Seq > 1 {
			t.Fatal("unconfirmed lease renewed", r)
		}
	}
}
