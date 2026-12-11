package gateway

import (
	"context"
	"net"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus/orderedpush"
	"github.com/tjbdwanghaibo/roost-core/infra/network/wsconn"
)

// 只在确知双向单一有序通道的连接上公布授权；Dual 的跨 lane 投递无法用同一个 ACK 作证。
func (s *tcpSession) orderedRoutes() bool {
	switch s.connection.(type) {
	case *net.TCPConn, *wsconn.Conn:
		return true
	}
	return false
}

// forwardRoute 在同一连接读循环内捕获完整授权，返回即完成本包准入。拒绝一条通知不结束大厅连接。
func (g *Gate) forwardRoute(ctx context.Context, s ConnectionSession, m sessroute.Entry, seq uint32, kind wire.PayloadKind, payload []byte) error {
	if seq == 0 || kind != wire.PayloadProtobuf || len(payload) > g.config.MaxPayloadBytes || m.Direction != sessroute.Uplink {
		return ErrInvalidRequest
	}
	var tag uint16
	var nonce string
	var body []byte
	var err error
	if m.Routed {
		tag, body, err = sessroute.Decode(payload)
		if err != nil || len(body) < m.MinBody || len(body) > m.MaxBody {
			return ErrInvalidRequest
		}
	} else if m.ID == g.routes.ids.RouteReuseFenceAck {
		tag, nonce, err = sessroute.DecodeFence(payload)
		if err != nil {
			return err
		}
	} else {
		return ErrInvalidRequest
	}
	g.mu.Lock()
	c := g.connections[s.ConnectionID()]
	if c == nil || c.session != s || c.routes == nil || !c.active || g.closing || !g.ready() || (!c.lease.IsZero() && time.Until(c.lease) <= g.config.ClockSkew) {
		g.mu.Unlock()
		return ErrBindingStale
	}
	r := c.routes.tags[tag]
	if r == nil {
		g.mu.Unlock()
		return ErrBindingStale
	}
	st := c.routes.groups[r.grant.Group]
	if g.expired(r) {
		g.retireLocked(c, st, "expired")
		g.mu.Unlock()
		return ErrBindingStale
	}
	if nonce != "" {
		ok := r.fence == nonce && r.fenceQueued
		if ok {
			r.acked = true
		}
		g.mu.Unlock()
		if !ok {
			return ErrBindingStale
		}
		return nil
	}
	if r.fence != "" || r.grant.Group != m.Group || (!m.Ready && r.last == 0) {
		g.mu.Unlock()
		return ErrBindingStale
	}
	if m.Ready && r.ready {
		g.mu.Unlock()
		return nil
	}
	size := int64(len(payload))
	// 与普通转发共用执行槽和驻留上限；路由最多使用半数执行槽，不挤占整个大厅。
	ok := false
	if g.routeInFlight < max(1, g.config.ForwardWorkers/2) && g.residentRequests < g.config.MaxForwardRequests && size <= g.config.MaxForwardBytes-g.residentBytes {
		select {
		case g.forwardSlots <- struct{}{}:
			ok = true
		default:
		}
	}
	if !ok {
		g.removeRouteLocked(c, st, "forward-capacity")
		g.mu.Unlock()
		return ErrAdmissionFull
	}
	if m.Ready {
		r.ready = true
		g.advanceStateDeadlineLocked(r)
	}
	g.routeInFlight++
	g.residentRequests++
	g.residentBytes += size
	g.forwards.Add(1)
	grant := r.grant
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		<-g.forwardSlots
		g.routeInFlight--
		g.residentRequests--
		g.residentBytes -= size
		if err != nil && g.connections[grant.Binding.ConnectionNonce] == c && st.stream == r {
			g.removeRouteLocked(c, st, "owner-unavailable")
		}
		g.mu.Unlock()
		g.forwards.Done()
	}()
	err = g.routes.options.Forward(ctx, grant, m.ID, body)
	return err
}

// DeliverRoute 只确认有界准入，不等 socket。source 来自认证通道，不取自 frame.Grant。
// 基线以前不接纳输入；增量不连续或积压就退役本流，绝不跳过损坏的前缀继续解码。
func (g *Gate) DeliverRoute(ctx context.Context, source RoutePeer, f RouteFrame) error {
	if ctx == nil || g.routes == nil {
		return ErrRouteUnsupported
	}
	if source != f.Grant.Owner {
		return ErrBindingStale
	}
	m, ok := g.routes.Lookup(f.MessageID)
	if !ok || !m.Routed || m.Direction != sessroute.Downlink || m.Group != f.Grant.Group || f.MessageID != f.Grant.FrameMessageID {
		return ErrInvalidRequest
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	c, s, err := g.routeConnectionLocked(f.Grant.Binding)
	if err != nil {
		return err
	}
	if c.routes == nil {
		return ErrBindingStale
	}
	st := c.routes.groups[m.Group]
	if st == nil || st.stream == nil {
		return ErrBindingStale
	}
	r := st.stream
	if !r.acceptsFrame(source, f) {
		return ErrBindingStale
	}
	verdict := orderedpush.Classify(r.last, f.Seq)
	if verdict == orderedpush.Invalid || verdict == orderedpush.Duplicate {
		return ErrBindingStale
	}
	if g.expired(r) {
		g.retireLocked(c, st, "expired")
		return ErrBindingStale
	}
	if verdict == orderedpush.Gap || (r.last == 0 && !f.Baseline) || len(f.Body) < m.MinBody || len(f.Body) > m.MaxBody {
		g.retireLocked(c, st, "invalid-frame")
		return ErrInvalidRequest
	}
	p, err := sessroute.Encode(r.tag, f.Body)
	if err == nil {
		err = g.queueRouteLocked(ctx, c, s, f.MessageID, p, r)
	}
	if err != nil {
		g.retireLocked(c, st, "outbound-capacity")
		return err
	}
	r.last = f.Seq
	g.advanceStateDeadlineLocked(r)
	return nil
}

// Gate 不另起 writer。已获准的帧引用不可变流实例（不再按短号解析）；writer 写每一帧前再次核对。
// 控制和业务用同一条 socket；积压超龄时普通组只退役授权，连续状态组须从新连接恢复。
func (g *Gate) queueRouteLocked(ctx context.Context, c *gateConnection, s *tcpSession, id uint32, p []byte, r *routeStream) error {
	n := outboundFrame{flags: flagServerPush, messageID: id, payload: p, route: true, routeGlobalBytes: g.config.Outbound.ResidentBytes}
	if r != nil {
		deadline := time.Now().Add(g.config.Outbound.MaxAge)
		n.routeStream = r
		n.routeEntries = min(g.config.Outbound.QueueEntries, outboundQueueFrames/2)
		n.routeBytes = min(int64(g.config.Outbound.PerSessionBytes), s.maxQueuedBytes/2)
		n.routeValid = func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.connections[c.binding.ConnectionNonce] != c || !c.active || !g.ready() || g.closing || (!c.lease.IsZero() && time.Until(c.lease) <= g.config.ClockSkew) {
				return false
			}
			st := c.routes.groups[r.grant.Group]
			if st.stream != r {
				return false
			}
			if g.expired(r) || !time.Now().Before(deadline) {
				g.retireLocked(c, st, "writer-expired")
				return false
			}
			return true
		}
	}
	_, err := s.enqueue(ctx, n, enqueueAdmit)
	return err
}
