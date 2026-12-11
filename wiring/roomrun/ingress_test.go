package roomrun

import (
	"context"
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

func TestPhysicsRouteUsesTheBackendThatValidatedTheRun(t *testing.T) {
	ctx := t.Context()
	backends := map[string]Backend{"relay": &Relay{}}
	type run struct {
		mode, plan, receipt string
		owner               domain.Rooms
		body                uint64
	}
	var runs []run
	for i, mode := range []string{"arena", "hunt"} {
		cfg := playConfig()
		cfg.Mode, cfg.OwnerSID = mode, int32(7801+i)
		cfg.SlotBodies[3] = uint64(1 + i)
		opens := 0
		svc := owner(t, &fixedBus{handlers: map[string]bus.RpcHandlerFunc{}}, &opens)
		b, err := newPhysics(svc, cfg)
		if err != nil {
			t.Fatal(err)
		}
		backends[mode] = b
		req := lineup()
		req.Mode = mode
		plan := mustPlan(t, b, req)
		runs = append(runs, run{mode, plan, mustOpen(t, b, plan), svc, cfg.SlotBodies[3]})
	}
	reg, err := NewRegistry(backends)
	if err != nil {
		t.Fatal(err)
	}
	var active run
	var activeErr error
	route := reg.PhysicsRoute(func(_ context.Context, b gateway.Binding) (string, string, string, error) {
		if b.Validate() != nil {
			t.Fatalf("invalid binding reached ActiveRun: %+v", b)
		}
		return active.mode, active.plan, active.receipt, activeErr
	})
	for _, active = range runs {
		bd := binding(2002) // 业务席 3，不是刚体号或 owner SID。
		rooms, ref, body, err := route(ctx, bd)
		if err != nil || rooms != active.owner || body != active.body {
			t.Fatalf("mode %s: owner=%T body=%d err=%v", active.mode, rooms, body, err)
		}
		m, err := rooms.Join(ctx, ref, bd, body)
		if err != nil || m.Room != ref || m.PlayerID != bd.PlayerID {
			t.Fatalf("mode %s returned unusable seat: member=%+v err=%v", active.mode, m, err)
		}
		if err := rooms.Leave(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(b gateway.Binding, want error) {
		t.Helper()
		rooms, ref, body, err := route(ctx, b)
		if !errors.Is(err, want) || rooms != nil || ref != (domain.Ref{}) || body != 0 {
			t.Fatalf("rejected route exposed seat: owner=%T ref=%+v body=%d err=%v, want %v", rooms, ref, body, err, want)
		}
	}
	active = runs[0]
	reject(gateway.Binding{}, ErrInvalid)
	reject(binding(9999), ErrMember)
	active.receipt = runs[1].receipt
	reject(binding(2002), ErrInvalid)
	active = runs[0]
	for _, active.mode = range []string{runs[1].mode, "relay", "unknown"} {
		reject(binding(2002), ErrInvalid)
	}
	activeErr = context.Canceled
	reject(binding(2002), context.Canceled)
}
