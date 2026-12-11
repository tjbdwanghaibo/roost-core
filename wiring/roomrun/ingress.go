package roomrun

import (
	"context"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	physicswiring "github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
)

// PhysicsRoute 把一个 Game 入口接到多种物理模式。active 只从服务端读取该绑定的 Running 局；
// 同一个后端验证 plan、receipt 和成员，并提供开局时固定到 owner SID 的 client，不另做发现或回退。
func (r *Registry) PhysicsRoute(active ActiveRun) physicswiring.SeatRoute {
	return func(ctx context.Context, binding gateway.Binding) (domain.Rooms, domain.Ref, uint64, error) {
		if active == nil || binding.Validate() != nil {
			return nil, domain.Ref{}, 0, ErrInvalid
		}
		mode, plan, receipt, err := active(ctx, binding)
		if err != nil {
			return nil, domain.Ref{}, 0, err
		}
		backend, _ := r.Lookup(mode)
		b, ok := backend.(*Physics)
		if !ok || b == nil || mode != b.cfg.Mode {
			return nil, domain.Ref{}, 0, ErrInvalid
		}
		ref, _, body, err := b.resolve(ctx, plan, receipt, binding.PlayerID)
		if err != nil {
			return nil, domain.Ref{}, 0, err
		}
		return b.rooms, ref, body, nil
	}
}
