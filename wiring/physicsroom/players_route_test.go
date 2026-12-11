package physicsroom

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// 故意让两个 owner 使用相同的 Ref 和不同的刚体、输入及帧。路由必须靠绑定上的 client，不能靠 Ref。
type routedTestOwner struct {
	singleFrameRooms
	binding gateway.Binding
	body    uint64
	ref     domain.Ref
	joinErr error // 一次 Join 回包未知；其重试仍须落回此 owner。
}

func (r *routedTestOwner) Join(ctx context.Context, ref domain.Ref, b gateway.Binding, body uint64) (domain.Member, error) {
	if r.body != body || r.binding != b || r.ref != ref {
		return domain.Member{}, domain.ErrMember
	}
	if err := r.joinErr; err != nil {
		r.joinErr = nil
		return domain.Member{}, err
	}
	return r.singleFrameRooms.Join(ctx, ref, b, body)
}

func TestPlayerIngressPinsTwoOwnerClientsToBindings(t *testing.T) {
	ctx := t.Context()
	a, b := ingressBinding(), ingressBinding()
	b.PlayerID, b.SessionID, b.BindID, b.ConnectionNonce = 2, "b", "3123456789abcdef0123456789abcdef", "2123456789abcdef0123456789abcdef"
	ref := domain.Ref{ID: "same-room", Epoch: 7}
	first := &routedTestOwner{binding: a, ref: ref, body: 41, joinErr: context.DeadlineExceeded}
	second := &routedTestOwner{binding: b, ref: ref, body: 73}
	first.payload, second.payload = []byte("frame-A"), []byte("frame-B")
	lookup := map[gateway.Binding]*routedTestOwner{a: first, b: second}
	game := mixedGame{}
	calls := 0
	p, err := NewPlayerIngress(PlayerIngressConfig{InputMessageID: 2, FrameMessageID: 1,
		Route: func(_ context.Context, binding gateway.Binding) (domain.Rooms, domain.Ref, uint64, error) {
			calls++
			if owner := lookup[binding]; owner != nil {
				return owner, owner.ref, owner.body, nil
			}
			return nil, domain.Ref{}, 0, domain.ErrMember
		}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Attach(nil, game); err != nil || !p.Ready() {
		t.Fatalf("dynamic attach: %v, ready=%v", err, p.Ready())
	}
	t.Cleanup(func() {
		drain, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := p.Close(drain); err != nil {
			t.Error(err)
		}
	})
	for _, peer := range []gateway.Binding{a, b} {
		game[peer.SessionID] = &recordingGame{fakeGame: fakeGame{binding: peer}}
		if err := p.OnActive(peer, 1); err != nil {
			t.Fatal(err)
		}
	}
	send := func(peer gateway.Binding, seq uint32) error {
		t.Helper()
		reply, err := p.Dispatch(ctx, fakeSession{id: peer.SessionID}, 2, seq, wire.PayloadProtobuf, inputPayload(uint64(seq)))
		if err == nil {
			if ack, ok := reply.(*gateway.TCPResponse); !ok || ack.MessageID != 2 || ack.Sequence != seq {
				t.Fatalf("%s: wrong ack: %+v", peer.SessionID, reply)
			}
		}
		return err
	}
	if err := send(a, 11); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first Join: %v", err)
	}
	delete(lookup, a) // 路由不可再查询，但原 owner 上的 Join 重试必须成功。
	if err := send(a, 11); err != nil {
		t.Fatal(err)
	}
	if err := send(b, 21); err != nil {
		t.Fatal(err)
	}
	delete(lookup, b)
	waitFor(t, func() bool { return first.ack.Load() == 1 && second.ack.Load() == 1 })
	game[a.SessionID].checkOnlyPush(t, push{1, wire.PayloadSync, "frame-A"})
	game[b.SessionID].checkOnlyPush(t, push{1, wire.PayloadSync, "frame-B"})
	if first.input.Sequence != 11 || second.input.Sequence != 21 {
		t.Fatalf("crossed inputs: %d, %d", first.input.Sequence, second.input.Sequence)
	}
	p.OnClosed(a, 1)
	waitFor(t, func() bool { return first.leaves.Load() == 1 })
	if err := send(a, 12); !errors.Is(err, gateway.ErrBindingStale) {
		t.Fatalf("disconnected binding: %v", err)
	}
	before := second.polls.Load()
	if err := send(b, 22); err != nil || second.leaves.Load() != 0 || second.input.Sequence != 22 {
		t.Fatalf("surviving seat: err=%v leaves=%d sequence=%d", err, second.leaves.Load(), second.input.Sequence)
	}
	waitFor(t, func() bool { return second.polls.Load() > before })
	p.OnClosed(b, 1)
	waitFor(t, func() bool { return second.leaves.Load() == 1 })
	if calls != 2 || first.joins.Load() != 1 || second.joins.Load() != 1 || first.submits.Load() != 1 || second.submits.Load() != 2 {
		t.Fatalf("routes=%d; joins=%d,%d; submits=%d,%d", calls, first.joins.Load(), second.joins.Load(), first.submits.Load(), second.submits.Load())
	}
}

// 部署的路由查询可能正在等待 RPC；Close 取消该查询并等它退出，才允许后面的依赖停服。
func TestPlayerIngressDrainsPendingRoute(t *testing.T) {
	started, finished := make(chan struct{}), make(chan struct{})
	p, err := NewPlayerIngress(PlayerIngressConfig{InputMessageID: 2, FrameMessageID: 1,
		Route: func(ctx context.Context, _ gateway.Binding) (domain.Rooms, domain.Ref, uint64, error) {
			close(started)
			<-ctx.Done()
			close(finished)
			return nil, domain.Ref{}, 0, ctx.Err()
		}})
	if err != nil {
		t.Fatal(err)
	}
	b := ingressBinding()
	if err := p.Attach(nil, fakeGame{binding: b}); err != nil {
		t.Fatal(err)
	}
	if err := p.OnActive(b, 1); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Dispatch(request, fakeSession{id: b.SessionID}, 2, 1, wire.PayloadProtobuf, inputPayload(1))
		done <- err
	}()
	drain, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	select {
	case <-started:
	case <-drain.Done():
		t.Fatal("route never started")
	}
	if err := p.Close(drain); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("Close returned before route stopped using deployment dependencies")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("route did not see binding cancellation", err)
	}
}

func TestPlayerIngressRouteWiring(t *testing.T) {
	seat := func(context.Context, gateway.Binding) (domain.Ref, uint64, error) { return domain.Ref{}, 0, nil }
	cfg := PlayerIngressConfig{InputMessageID: 1, FrameMessageID: 2, RouteDependencies: []app.ModName{"business.rooms"},
		Route: func(context.Context, gateway.Binding) (domain.Rooms, domain.Ref, uint64, error) {
			return nil, domain.Ref{}, 0, domain.ErrMember
		}}
	p, err := NewPlayerIngress(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RouteDependencies[0] = "changed"
	if !slices.Equal(p.DependsOn(), []app.ModName{gatewiring.GameIngressName, mods.ModNats, "business.rooms"}) {
		t.Fatal("dynamic route dependency graph:", p.DependsOn())
	}
	cfg.Seat = seat
	if _, err := NewPlayerIngress(cfg); !errors.Is(err, domain.ErrRequestInvalid) {
		t.Fatal("accepted Seat and Route", err)
	}
	cfg.Route, cfg.Seat, cfg.RouteDependencies = nil, nil, nil
	if _, err := NewPlayerIngress(cfg); !errors.Is(err, domain.ErrRequestInvalid) {
		t.Fatal("accepted neither Seat nor Route", err)
	}
	cfg.Seat = seat
	fixed, err := NewPlayerIngress(cfg)
	if err != nil || !slices.Equal(fixed.DependsOn(), []app.ModName{gatewiring.GameIngressName, domain.CapabilityName}) {
		t.Fatalf("fixed route dependency graph changed: %v", err)
	}
	game := new(gateway.GameIngress)
	if err := p.Attach(&fakeRooms{}, game); !errors.Is(err, domain.ErrRequestInvalid) || p.Ready() {
		t.Fatal("dynamic attach accepted a fallback owner", err)
	}
	registry := app.NewRegistry(viper.New())
	if err := registry.Register(gatewiring.GameIngressName, game); err != nil {
		t.Fatal(err)
	}
	if p.Provide(registry) == nil || p.Ready() {
		t.Fatal("provided dynamic route before bus")
	}
	if err := registry.Register(mods.ModBus, new(bus.Bus)); err != nil {
		t.Fatal(err)
	}
	if err := p.Provide(registry); err != nil || !p.Ready() {
		t.Fatal("route should not require a fixed rooms capability", err)
	}
	if err := p.Attach(nil, game); !errors.Is(err, domain.ErrStopping) {
		t.Fatal("duplicate dynamic attach", err)
	}
	if fixed.Provide(registry) == nil || fixed.Ready() {
		t.Fatal("fixed Seat accepted missing Rooms")
	}
	if err := registry.Register(domain.CapabilityName, &fakeRooms{}); err != nil {
		t.Fatal(err)
	}
	if err := fixed.Provide(registry); err != nil || !fixed.Ready() {
		t.Fatal("fixed Provide", err)
	}
}
