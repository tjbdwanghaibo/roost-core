package roomrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

// 和 service/account 的总线契约夹具一样，走生成 handler、请求/应答序列化、远端稳定错误码。
// 另强制只准投一个 SID；可在 handler 确实执行后丢掉那次回包。
type fixedBus struct {
	bus.IBus
	handlers      map[string]bus.RpcHandlerFunc
	lose, offline string
	calls         int
}

func (b *fixedBus) HandleRpc(method string, h bus.RpcHandlerFunc) error {
	b.handlers[method] = h
	return nil
}
func (b *fixedBus) CallTo(ctx context.Context, service string, sid int32, method string, req, resp any) error {
	b.calls++
	if service != domain.ServiceType || sid != 7801 {
		return fmt.Errorf("wrong owner %s/%d", service, sid)
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("no RPC budget")
	}
	if b.offline == method {
		return context.DeadlineExceeded
	}
	codec := bus.MessagePackCodec{}
	raw, err := codec.Marshal(req)
	if err != nil {
		return err
	}
	h := b.handlers[method]
	if h == nil {
		return errors.New("no handler")
	}
	answer, err := h(bus.NewRPCContext(ctx, method, raw, codec))
	if err != nil {
		return err
	}
	if b.lose == method {
		b.lose = ""
		return context.DeadlineExceeded
	}
	raw, err = codec.Marshal(answer)
	if err != nil {
		return err
	}
	return codec.Unmarshal(raw, resp)
}

type playWorld struct{}

func (playWorld) Interval() time.Duration                       { return time.Second }
func (playWorld) Join(uint64) error                             { return nil }
func (playWorld) Leave(uint64)                                  {}
func (playWorld) Submit(uint64, uint64, domain.PlayInput) error { return nil }
func (playWorld) Frame(uint64) ([]byte, error)                  { return []byte{8, 1}, nil }
func (playWorld) Step(time.Time) error                          { return nil }
func (playWorld) Close()                                        {}
func (playWorld) ValidSeat(seat uint64) bool                    { return seat >= 1 && seat <= 5 }

func owner(t *testing.T, loop *fixedBus, opens *int) *domain.Service {
	t.Helper()
	cfg := domain.DefaultConfig(func(context.Context, domain.Ref, domain.Tick) (domain.Settled, error) { return domain.Settled{}, nil })
	cfg.OpenPlay = func(play string) (domain.PlayWorld, error) {
		if play != "hunt" {
			return nil, domain.ErrRequestInvalid
		}
		(*opens)++
		return playWorld{}, nil
	}
	s, err := domain.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err = domain.RegisterHandlers(loop, s); err != nil {
		t.Fatal(err)
	}
	return s
}
func playConfig() PhysicsConfig {
	return PhysicsConfig{Mode: "squad", OwnerSID: 7801, MinPlayers: 2, Lifetime: 8 * time.Second, Timeout: time.Second, OpenWindow: 2 * time.Second, Scene: domain.Spec{Play: "hunt"}, SlotBodies: map[int32]uint64{1: 4, 2: 3, 3: 1}}
}
func lineup() Request {
	return Request{Key: "shard/room/18/run/3", Mode: "squad", HostID: 1001, Seats: []Seat{{2002, 3}, {1001, 1}}}
}
func binding(player int64) gateway.Binding {
	return gateway.Binding{PlayerID: player, SessionID: "game-session", BindID: strings.Repeat("b", 32), ConnectionNonce: strings.Repeat("c", 32), Gate: gateway.ProcessIdentity{ServerID: 1, Incarnation: strings.Repeat("g", 16)}, Game: gateway.ProcessIdentity{ServerID: 2, Incarnation: strings.Repeat("i", 16)}}
}
func mustPlan(t *testing.T, b Backend, req Request) string {
	t.Helper()
	p, err := b.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func mustOpen(t *testing.T, b Backend, p string) string {
	t.Helper()
	v, err := b.Open(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestJoltRunThroughFixedOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		loop := &fixedBus{handlers: map[string]bus.RpcHandlerFunc{}}
		opens := 0
		svc := owner(t, loop, &opens)
		cfg := playConfig()
		b, err := NewPhysics(loop, cfg)
		if err != nil {
			t.Fatal(err)
		}
		cfg.SlotBodies[1] = 99 // 已冻结
		backends := map[string]Backend{"squad": b}
		reg, err := NewRegistry(backends)
		if err != nil {
			t.Fatal(err)
		}
		delete(backends, "squad")
		caps := app.NewRegistry(viper.New())
		if err = reg.Register(caps); err != nil {
			t.Fatal(err)
		}
		reg, ok := app.Lookup[*Registry](caps, Capability)
		if !ok || reg.Register(caps) == nil {
			t.Fatal("app registration can be replaced")
		}
		if _, ok := reg.Lookup("squad"); !ok {
			t.Fatal("caller mutated registry")
		}
		req := lineup()
		solo := req
		solo.Seats = solo.Seats[1:]
		if _, err = b.Plan(ctx, solo); err == nil || loop.calls != 0 {
			t.Fatal("MinPlayers not enforced before backend I/O")
		}
		plan := mustPlan(t, b, req)
		if opens != 0 || loop.calls != 1 {
			t.Fatal("Plan was not read-only")
		}
		loop.lose = domain.MethodCreate
		if _, err = b.Open(ctx, plan); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected lost create receipt: %v", err)
		}
		// 已过创建窗，但真实 owner 上仍是同一房间；重试不得开第二个实例。
		time.Sleep(3 * time.Second)
		receipt := mustOpen(t, b, plan)
		if receipt != mustOpen(t, b, plan) || opens != 1 {
			t.Fatal("duplicate world")
		}
		other := req
		other.Key += "-other"
		p2 := mustPlan(t, b, other)
		if _, err = b.Access(ctx, p2, receipt, 1001); err == nil {
			t.Fatal("receipt crossed runs")
		}
		if err = b.End(ctx, p2, receipt); err == nil {
			t.Fatal("cross-run close")
		}
		if _, err = b.Access(ctx, plan, receipt, 808); !errors.Is(err, ErrMember) {
			t.Fatal(err)
		}
		info, err := b.Access(ctx, plan, receipt, 1001)
		if err != nil {
			t.Fatal(err)
		}
		var public map[string]any
		if err = json.Unmarshal([]byte(info), &public); err != nil || len(public) != 4 || public["body"] != "4" || public["slot"] != float64(1) || public["play"] != "hunt" {
			t.Fatalf("not private seat-only handoff: %s", info)
		}
		active := func(_ context.Context, bd gateway.Binding) (string, string, string, error) {
			if bd != binding(2002) {
				return "", "", "", ErrMember
			}
			return "squad", plan, receipt, nil
		}
		if _, _, err = reg.PhysicsSeat(7802, active)(ctx, binding(2002)); err == nil {
			t.Fatal("sent to another owner")
		}
		if _, _, err = reg.PhysicsSeat(7801, active)(ctx, binding(1001)); err == nil {
			t.Fatal("ignored active membership")
		}
		ref, seat, err := reg.PhysicsSeat(7801, active)(ctx, binding(2002))
		if err != nil || seat != 1 {
			t.Fatalf("resolve %v %d %v", ref, seat, err)
		}
		if _, err = svc.Join(ctx, ref, binding(2002), 4); !errors.Is(err, domain.ErrMember) {
			t.Fatal("owner accepted another member's seat", err)
		}
		m, err := svc.Join(ctx, ref, binding(2002), seat)
		if err != nil || m.Token == "" || strings.Contains(plan+receipt+info, m.Token) {
			t.Fatal("member mint or credential isolation failed", err)
		}
		// 丢失销毁回执不能被当作完成。原 Ref/空 receipt 的恢复也不重建。
		loop.lose = domain.MethodDestroy
		if err = b.End(ctx, plan, receipt); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err = b.End(ctx, plan, ""); err != nil {
			t.Fatal(err)
		}
		if _, err = b.Access(ctx, plan, receipt, 1001); err == nil {
			t.Fatal("closed run still issues access")
		}
		if _, err = b.Open(ctx, plan); err == nil || opens != 1 {
			t.Fatal("late open revived world")
		}
	})
}

func TestPhysicsEndBeforeOpenAndOwnerLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		loop := &fixedBus{handlers: map[string]bus.RpcHandlerFunc{}}
		opens := 0
		old := owner(t, loop, &opens)
		cfg := playConfig()
		b, err := NewPhysics(loop, cfg)
		if err != nil {
			t.Fatal(err)
		}
		req := lineup()
		p := mustPlan(t, b, req)
		if err = b.End(ctx, p, ""); err != nil {
			t.Fatal(err)
		}
		if _, err = b.Open(ctx, p); err == nil || opens != 1 {
			t.Fatal("End before Open did not fence it")
		}
		req.Key += "-never-started"
		p = mustPlan(t, b, req)
		time.Sleep(3 * time.Second)
		loop.offline = domain.MethodCreate
		if err = b.End(ctx, p, ""); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lost owner response mistaken for absence: %v", err)
		}
		loop.offline = ""
		if err = b.End(ctx, p, ""); err != nil || opens != 1 {
			t.Fatalf("late cleanup created a world: opens=%d err=%v", opens, err)
		}
		req.Key += "-before-restart"
		p = mustPlan(t, b, req)
		r := mustOpen(t, b, p)
		if err = old.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		owner(t, loop, &opens)
		if _, err = b.Open(ctx, p); err == nil {
			t.Fatal("old plan recreated after owner restart")
		}
		if _, err = b.Access(ctx, p, r, 1001); err == nil {
			t.Fatal("stale owner access")
		}
		if err = b.End(ctx, p, ""); err != nil || opens != 2 {
			t.Fatal("clear dead owner without reopening", err, opens)
		}
	})
}

func physConfig() PhysicsConfig {
	cfg := playConfig()
	cfg.SlotBodies = map[int32]uint64{1: 41, 3: 72}
	cfg.Scene = domain.Spec{Bodies: []physx.Body{{ID: 41, Shape: physx.Sphere, Mass: 1, Dimensions: physx.Vec3{.5}}, {ID: 72, Shape: physx.Sphere, Mass: 1, Dimensions: physx.Vec3{.5}, Position: physx.Vec3{2}}, {ID: 99, Shape: physx.Box, Dimensions: physx.Vec3{1, 1, 1}}}, Players: []uint64{41, 72}}
	return cfg
}

func TestPhysicsRejectsInvalidControllableBodies(t *testing.T) {
	loop := &fixedBus{}
	for _, bad := range []struct {
		key  int32
		body uint64
	}{{2, 41}, {3, 99}, {3, 12345}, {0, 72}, {1, 0}} {
		cfg := physConfig()
		cfg.SlotBodies[bad.key] = bad.body
		if _, err := NewPhysics(loop, cfg); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	cfg := physConfig()
	cfg.Scene.Players = cfg.Scene.Players[:1]
	if _, err := NewPhysics(loop, cfg); err == nil {
		t.Fatal("non-player body accepted")
	}
}
