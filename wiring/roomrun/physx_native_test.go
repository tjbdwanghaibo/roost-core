//go:build physx && cgo

package roomrun

import (
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"testing"
)

func TestNativePhysXRunUsesConfiguredDynamicBody(t *testing.T) {
	ctx := t.Context()
	loop := &fixedBus{handlers: map[string]bus.RpcHandlerFunc{}}
	opens := 0
	svc := owner(t, loop, &opens)
	b, err := NewPhysics(loop, physConfig())
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, b, lineup())
	receipt := mustOpen(t, b, plan)
	if receipt != mustOpen(t, b, plan) {
		t.Fatal("duplicate PhysX generation")
	}
	ref, s, body, err := b.resolve(ctx, plan, receipt, 2002)
	if err != nil || s.Slot != 3 || body != 72 {
		t.Fatalf("wrong body %v %v %d %v", ref, s, body, err)
	}
	m, err := svc.Join(ctx, ref, binding(2002), body)
	if err != nil {
		t.Fatal(err)
	}
	if m.Play != "" {
		t.Fatal("not a PhysX room")
	}
	if err = svc.Submit(ctx, m, domain.Input{Sequence: 1, Acceleration: [3]float32{1, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	d, err := svc.Poll(ctx, m, 0)
	if err != nil || len(d.Payload) == 0 || d.Room != ref {
		t.Fatalf("PhysX baseline missing: %v %v", d, err)
	}
	if err = b.End(ctx, plan, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Poll(ctx, m, d.Sequence); err == nil {
		t.Fatal("destroyed room still serves native frames")
	}
}
