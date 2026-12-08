package relay

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// The WS and DL1 unit fixtures don't consume load. Only the single-script write is allowed.
type redisWriteAck struct{ fredis.IRedis }

func (redisWriteAck) Eval(context.Context, string, []string, ...any) (any, error) { return "OK", nil }

func registerTestRedis(t *testing.T, r *app.Registry) {
	t.Helper()
	if err := r.Register(mods.ModRedis, redisWriteAck{}); err != nil {
		t.Fatal(err)
	}
}

type loadSample struct {
	ref   relayload.Ref
	rooms int
	ttl   time.Duration
}

type sampleWriter chan loadSample

func (w sampleWriter) Write(ctx context.Context, r relayload.Ref, rooms int, ttl time.Duration) error {
	select {
	case w <- loadSample{r, rooms, ttl}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w sampleWriter) wait(t *testing.T, ref relayload.Ref, rooms int) {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case s := <-w:
			if s.ref == ref && s.rooms == rooms {
				if s.ttl != loadTTL {
					t.Fatalf("wrong TTL: %+v", s)
				}
				return
			}
		case <-timeout:
			t.Fatalf("missing sample %+v rooms=%d", ref, rooms)
		}
	}
}

type gatedEtcd struct {
	*fakeEtcd
	deny atomic.Bool
}

func (e *gatedEtcd) PutWithLease(ctx context.Context, k, v string, lease int64) error {
	if e.deny.Load() {
		return errors.New("etcd write unavailable")
	}
	return e.fakeEtcd.PutWithLease(ctx, k, v, lease)
}

type statsSource struct{ rooms int }

func (s statsSource) Stats() domain.Stats { return domain.Stats{Rooms: s.rooms} }

type loadFunc func(context.Context, relayload.Ref, int, time.Duration) error

func (f loadFunc) Write(ctx context.Context, r relayload.Ref, n int, ttl time.Duration) error {
	return f(ctx, r, n, ttl)
}

func TestAdvertiserWritesOnlyCommittedLeases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &gatedEtcd{fakeEtcd: newFakeEtcd()}
		e.deny.Store(true)
		writes := make(sampleWriter, 16)
		a := newAdvertiser(e, "/p/", 10*time.Second, Advertisement{Instance: "relay-1", TCPAddr: "r:80"}, statsSource{7}, writes)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.run(ctx)
		for _, expectedLease := range []int64{1, 2} {
			time.Sleep(2 * advertiseInterval)
			synctest.Wait()
			if _, ok := e.value(a.key); ok || len(writes) != 0 {
				t.Fatalf("uncommitted lease %d became eligible", expectedLease)
			}
			e.deny.Store(false)
			time.Sleep(advertiseInterval)
			synctest.Wait()
			writes.wait(t, relayload.Ref{Instance: a.base.Instance, Lease: expectedLease}, 7)
			if puts, ok := e.value(a.key); !ok || puts != a.value() {
				t.Fatalf("missing static ad: %q", puts)
			}
			e.deny.Store(true)
			e.loseLease()
		}
	})
}

// 即使驱动迟迟不响应 context，旧代的慢写不能挡住新地址注册、停机或撤租。
func TestAdvertiserRedisFailureAndStallLeaveEtcdIndependent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newFakeEtcd()
		started := make(chan relayload.Ref, 8)
		release := make(chan struct{})
		defer close(release)
		var block atomic.Bool
		a := newAdvertiser(e, "/p/", 10*time.Second, Advertisement{Instance: "relay-1", TCPAddr: "r:80"}, statsSource{}, loadFunc(func(_ context.Context, ref relayload.Ref, _ int, _ time.Duration) error {
			started <- ref
			if block.Load() {
				<-release
			}
			return errors.New("Redis unavailable")
		}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() { a.run(ctx); close(done) }()
		synctest.Wait()
		if ref := <-started; ref.Lease != 1 {
			t.Fatalf("wrong first lease: %+v", ref)
		}
		block.Store(true)
		time.Sleep(advertiseInterval)
		synctest.Wait()
		if ref := <-started; ref.Lease != 1 {
			t.Fatalf("Redis failure discarded address: %+v", ref)
		}
		if lease := e.waitValue(t, a.key, a.base); lease != 1 {
			t.Fatalf("address not retained: lease=%d", lease)
		}
		e.loseLease()
		synctest.Wait()
		if lease := e.waitValue(t, a.key, a.base); lease != 2 {
			t.Fatalf("not re-registered during Redis stall: lease=%d", lease)
		}
		time.Sleep(3 * advertiseInterval)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("more than one in-flight write")
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("advertiser shutdown waited for Redis")
		}
		if err := a.withdraw(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.value(a.key); ok {
			t.Fatal("address not withdrawn during Redis stall")
		}
	})
}
