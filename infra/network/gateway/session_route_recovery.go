package gateway

import (
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus/orderedpush"
)

// EnableStateStreamRecovery 声明某一清单组从 Ready 起应连续收到 owner 状态帧。
// silence 是可容忍的最长停顿；没有其他消息时由已有 Gate sweep 发现超时。
// 可在启动前后重复接线，但不允许重复调用续时或悄悄改变时限。后启用的活跃流从启用时起计时。
func (g *Gate) EnableStateStreamRecovery(group string, silence time.Duration) error {
	if g == nil || g.routes == nil {
		return ErrRouteUnsupported
	}
	if _, ok := g.routes.Group(group); !ok || silence <= 0 {
		return fmt.Errorf("%w: unknown state route group or nonpositive silence", ErrInvalidRequest)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return ErrDraining
	}
	if old, ok := g.routes.stateSilence[group]; ok {
		if old != silence {
			return fmt.Errorf("%w: state route silence already configured at %s", ErrInvalidRequest, old)
		}
		return nil
	}
	if g.routes.stateSilence == nil {
		g.routes.stateSilence = make(map[string]time.Duration)
	}
	g.routes.stateSilence[group] = silence
	by := time.Now().Add(silence)
	for _, c := range g.connections {
		if !c.active || c.routes == nil {
			continue
		}
		if st := c.routes.groups[group]; st != nil && st.stream != nil && st.stream.ready {
			st.stream.stateBy = by
		}
	}
	return nil
}

func (g *Gate) advanceStateDeadlineLocked(r *routeStream) {
	if silence := g.routes.stateSilence[r.grant.Group]; silence > 0 {
		r.stateBy = time.Now().Add(silence)
	}
}

func (r *routeStream) acceptsFrame(source RoutePeer, f RouteFrame) bool {
	return r.ready && r.fence == "" && source == r.grant.Owner && f.MessageID == r.grant.FrameMessageID && sameRoute(r.grant, f.Grant)
}

// DisconnectStateRoute 用于已认证传输发现某一状态帧未能送达 Gate 准入点（例如已过期）。
// 只接受当前完整授权下尚未准入的帧，且仅影响原物理绑定；迟到的旧包/重复包不能触发断线。
// 返回 true 表示此调用已封住该连接并发起关闭；不表示对端已收到 EOF。
func (g *Gate) DisconnectStateRoute(source RoutePeer, f RouteFrame) bool {
	if g == nil || g.routes == nil || source != f.Grant.Owner {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	c, _, err := g.routeConnectionLocked(f.Grant.Binding)
	if err != nil || c.routes == nil {
		return false
	}
	st := c.routes.groups[f.Grant.Group]
	if st == nil || st.stream == nil || !st.stream.acceptsFrame(source, f) {
		return false
	}
	switch orderedpush.Classify(st.stream.last, f.Seq) {
	case orderedpush.Next, orderedpush.Gap:
		return g.fenceStateRouteLocked(c, st, "undelivered")
	default:
		return false
	}
}

// 必须在清理 st.stream / tag 之前调用。持 Gate.mu 立即拒绝后续准入；当前任务也可能是持
// tcpSession.writeMu 的 writer，不能同步 Close。每个实际连接只提交一次，Stop 等待其收口。
func (g *Gate) fenceStateRouteLocked(c *gateConnection, st *routeGroupState, reason string) bool {
	r := st.stream
	if r == nil || r.stateBy.IsZero() || !c.active || g.closing || g.connections[r.grant.Binding.ConnectionNonce] != c || c.binding != r.grant.Binding {
		return false
	}
	c.active = false
	delete(c.routes.tags, r.tag)
	st.stream = nil
	observeResult("gate", "state_route_disconnect_"+reason, Completed)
	g.forwards.Go(func() { g.closeConnection(c, fmt.Errorf("%w: state route %s", ErrBindingStale, reason)) })
	return true
}
