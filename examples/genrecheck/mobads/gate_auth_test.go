//go:build mobagate

package mobads

import (
	"context"
	"net"
	"sync/atomic"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
)

// 仅观测实际认证调用。票据、远端地址、正式认证器生成的 SessionID 和错误均原样传递。
// Gate 与 Game 持有各自的 Accounts RPC 客户端，不共享也不缓存某次认证决定。
type mobaRoleAuth struct {
	auth     gatewiring.AccountAuthenticator
	accepted atomic.Int64
	rejected atomic.Int64
}

func (a *mobaRoleAuth) Authenticate(ctx context.Context, ticket string, remote net.Addr) (gateway.Principal, error) {
	p, err := a.auth.Authenticate(ctx, ticket, remote)
	if err == nil {
		a.accepted.Add(1)
	} else {
		a.rejected.Add(1)
	}
	return p, err
}
