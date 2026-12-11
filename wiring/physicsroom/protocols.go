package physicsroom

import (
	"errors"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/network/playeraccess"
)

// RegisterInputs 在业务 Game 的 ProtocolRegistry.Seal 前登记这个入口的客户端请求。
// 已生成的登录、业务房协议保持原路；这些额外的请求也经过同一组鉴权与写闸门中间件。
// 只登记配置的输入/内容请求，不把向玩家推送的帧开放为请求；所有消息号应由部署统一分配。
// 出错时调用方须终止本次启动并丢弃未发布的注册表，不能带着部分登记继续服务。
// 与直接把 Dispatch 作为 GameIngress 的 dispatcher 是两种装配方式，不要同时使用。
func (p *PlayerIngress) RegisterInputs(registry *playeraccess.ProtocolRegistry) error {
	if p == nil || registry == nil {
		return errors.New("physicsroom: player ingress and protocol registry required")
	}
	for _, id := range []uint32{p.cfg.InputMessageID, p.cfg.PlayInputMessageID, p.cfg.ContentMessageID} {
		if id == 0 {
			continue
		}
		err := playeraccess.RegisterProtocol(registry, id, id,
			func(payload []byte) ([]byte, error) { return payload, nil },
			func(reply *gateway.TCPResponse) ([]byte, error) { return reply.Payload, nil },
			func(ctx *playeraccess.Context, payload []byte) (*gateway.TCPResponse, error) {
				return p.dispatchResponse(ctx.BaseCtx, ctx.Session, ctx.MsgID, ctx.Seq, wire.PayloadProtobuf, payload)
			})
		if err != nil {
			return err
		}
	}
	return nil
}
