package roomrun

import (
	"context"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// BoundAccess 中只有 Profile 和 ReplaceAdmission 是客户端协商值。Binding 来自当前 Game 的
// GameIngress（不能反序列化自请求），Round 是 Room 实体已经验证的绝对轮次。
type BoundAccess struct {
	Binding                   gateway.Binding
	Round, SeatEpoch          uint64 // SeatEpoch 是业务 Room 已通过 access 校验的席位连接代次，不是客户端自由指定的版本
	Profile, ReplaceAdmission string
}

// BoundBackend 用于必须绑定到真实 Gate 连接的玩法；无此能力的后端继续使用原 Access。
// AbortAccess 仅作废这次返回的授权；迟到清理不能撤掉同一绑定已经取得的新授权。
type BoundBackend interface {
	Backend
	AccessBinding(context.Context, string, string, BoundAccess) (string, error)
	AbortAccess(context.Context, string, string, BoundAccess, string) error
}

// BindingLookup 是 GameIngress 的只读投影。SessionID 相同并不代表连接仍是同一代。
type BindingLookup interface {
	SessionReceiver(string) (gateway.Binding, uint64, bool)
}

func ResolveAccessBinding(game BindingLookup, session gateway.Session, player int64, connection string) (gateway.Binding, error) {
	if nilValue(game) || nilValue(session) || connection == "" || player <= 0 {
		return gateway.Binding{}, ErrInvalid
	}
	p := session.Principal()
	if p.SessionID == "" || p.PlayerID != player {
		return gateway.Binding{}, ErrMember
	}
	b, _, ok := game.SessionReceiver(p.SessionID)
	if !ok || b.Validate() != nil || b.PlayerID != player || b.SessionID != p.SessionID || b.ConnectionNonce != connection {
		return gateway.Binding{}, gateway.ErrBindingStale
	}
	return b, nil
}
