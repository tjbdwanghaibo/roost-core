package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus/orderedpush"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

var errMissingOutbound = errors.New("gateway: published outbound prefix did not arrive")

// 同一绑定的 Renew 最多一个在途，水位不可倒退，也不能在 Renew 偷换 Bind 选定的模式。
func (c *gateConnection) renewOutboundLocked(result ControlResponse, now time.Time, grace time.Duration) error {
	if result.PublishOutbound != c.publishOutbound || result.PublishedOutSeq < c.publishedOut || (!c.publishOutbound && result.PublishedOutSeq != 0) {
		return ErrBindingStale
	}
	c.publishedOut = result.PublishedOutSeq
	if c.missingOutboundLocked(now, grace) {
		return errMissingOutbound
	}
	c.lease = time.Unix(0, result.LeaseUntilUnixNano)
	return nil
}

// 只有可信 Renew 的水位领先才启动宽限；绝不把 socket 安静、或 Game 仅入队当作丢尾。
// 由同一 Gate.mu 下的 Renew 和现有 sweep 调用，不为每个连接起定时器。
func (c *gateConnection) missingOutboundLocked(now time.Time, grace time.Duration) bool {
	return c.lastOut < c.publishedOut && c.outCheckpoint.Behind(c.lastOut, c.publishedOut, now, grace)
}

func (c *gateConnection) notifyOutboundLocked() {
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

func (gate *Gate) receiveOutbound(msg *fnats.Msg) {
	if msg == nil || len(msg.Data) > gate.config.Outbound.MaxPacketBytes {
		return
	}
	var packet OutboundPacket
	if gate.codec.Unmarshal(msg.Data, &packet) != nil || packet.Version != InternalVersion || packet.Binding.Validate() != nil {
		return
	}
	subject, err := ChannelSubject(gate.config.Namespace, "gate", gate.identity, "game", packet.Binding.Game, "outbound")
	oneWay := msg.Reply == ""
	if err != nil || subject != msg.Subject || packet.Binding.Gate != gate.identity || (!oneWay && !replyMatches(gate.config.Namespace, "game", packet.Binding.Game, msg.Reply)) {
		return
	}
	gate.mu.Lock()
	connection := gate.connections[packet.Binding.ConnectionNonce]
	result := ExecutionResult{Version: InternalVersion, Outcome: NotAdmitted, Reason: "inactive binding or delivery mode"}
	if connection != nil && connection.binding == packet.Binding && connection.active && connection.publishOutbound == oneWay && gate.ready() {
		err = gate.admitOutboundLocked(connection, packet, msg.Data)
		if err == nil {
			result = ExecutionResult{Version: InternalVersion, Outcome: Completed, OutSeq: packet.OutSeq}
		} else {
			connection.active = false // 锁外清理之前也不允许后继越过缺口。
			result.Reason = "outbound refused"
		}
	}
	gate.mu.Unlock()
	if err != nil {
		gate.closeConnection(connection, err)
	}
	observeResult("gate", "outbound", result.Outcome)
	if oneWay {
		return // 单向投递永不发业务包回执。
	}
	if data, err := gate.codec.Marshal(result); err == nil {
		if gate.deps.Client.PublishOnce(msg.Reply, data) != nil {
			observeFailure("gate", "reply")
		}
	}
}

// 先匹配完整身份与冻结的模式，再检查一个连续前缀。重复（包括迟到过期的重复）不回放；
// 只有下一帧还在预算内且进入本地有界队列才前移水位，拒绝/过期不允许跳过继续写。
func (gate *Gate) admitOutboundLocked(c *gateConnection, p OutboundPacket, data []byte) error {
	switch orderedpush.Classify(c.lastOut, p.OutSeq) {
	case orderedpush.Duplicate:
		return nil
	case orderedpush.Next:
	default:
		return errMissingOutbound
	}
	if err := p.validateBody(gate.config.MaxPayloadBytes); err != nil {
		return err
	}
	if _, reserved := gate.routeMessage(p.MessageID); reserved {
		return ErrInvalidRequest
	}
	ctx, cancel, err := p.Budget.Context(gate.ctx, gate.config.Outbound.MaxAge, gate.config.ClockSkew)
	if err != nil {
		return err
	}
	defer cancel()
	if err := gate.queue.Enqueue(ctx, c.receiverID, data); err != nil {
		return err
	}
	c.lastOut = p.OutSeq
	c.notifyOutboundLocked()
	return nil
}

func (gate *Gate) writeOutbound(ctx context.Context, receiverID uint64, data []byte) error {
	gate.mu.Lock()
	connection := gate.receivers[receiverID]
	if connection == nil {
		gate.mu.Unlock()
		return ErrBindingStale
	}
	binding := connection.binding
	gate.mu.Unlock()
	var packet OutboundPacket
	if err := gate.codec.Unmarshal(data, &packet); err != nil {
		return err
	}
	if packet.Binding != binding {
		return ErrBindingStale
	}
	sendCtx, cancel, err := packet.Budget.Context(ctx, gate.config.Outbound.SendTimeout, gate.config.ClockSkew)
	if err != nil {
		return err
	}
	defer cancel()
	return connection.session.WritePacket(sendCtx, packet.MessageID, packet.Sequence, packet.Kind, packet.Push, packet.Payload)
}
func (gate *Gate) outboundFailed(receiverID uint64, err error) {
	observeFailure("gate", "socket")
	gate.mu.Lock()
	connection := gate.receivers[receiverID]
	gate.mu.Unlock()
	if connection != nil {
		gate.closeConnection(connection, err)
	}
}
func (gate *Gate) receiveClose(msg *fnats.Msg) {
	if msg == nil || len(msg.Data) > 16<<10 {
		return
	}
	var request CloseRequest
	if gate.codec.Unmarshal(msg.Data, &request) != nil || request.Version != InternalVersion || request.Binding.Validate() != nil || len(request.Reason) > 128 {
		return
	}
	subject, err := ChannelSubject(gate.config.Namespace, "gate", gate.identity, "game", request.Binding.Game, "close")
	if err != nil || subject != msg.Subject || request.Binding.Gate != gate.identity {
		return
	}
	ctx, cancel, err := request.Budget.Context(gate.ctx, gate.config.RequestTimeout, gate.config.ClockSkew)
	if err != nil {
		return
	}
	cancel()
	_ = ctx
	gate.mu.Lock()
	connection := gate.connections[request.Binding.ConnectionNonce]
	if connection != nil && connection.binding != request.Binding {
		connection = nil
	}
	gate.mu.Unlock()
	if connection != nil {
		gate.closeConnection(connection, ErrSessionClosed)
	}
}

func (gate *Gate) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := gate.stopSerial.Lock(ctx); err != nil {
		return err
	}
	defer gate.stopSerial.Unlock()
	gate.mu.Lock()
	gate.closing = true
	started := gate.started
	gate.mu.Unlock()
	// 保留 outbound 订阅，使已经进入 Game 的业务能完成响应准入。
	if err := waitRuntime(ctx, &gate.forwards); err != nil {
		return err
	}
	for _, sub := range gate.subscriptions {
		if err := sub.DrainContext(ctx); err != nil {
			return err
		}
	}
	if err := waitRuntime(ctx, &gate.broadcastWait); err != nil {
		return err
	}
	if err := gate.queue.Drain(ctx); err != nil {
		return err
	}
	gate.mu.Lock()
	remaining := make([]*gateConnection, 0, len(gate.connections))
	for _, connection := range gate.connections {
		remaining = append(remaining, connection)
	}
	gate.mu.Unlock()
	for _, connection := range remaining {
		gate.closeConnection(connection, ErrDraining)
	}
	gate.mu.Lock()
	if !gate.controlsClosed {
		close(gate.controls)
		gate.controlsClosed = true
	}
	gate.mu.Unlock()
	if started {
		if err := waitRuntime(ctx, &gate.controlWait); err != nil {
			return err
		}
	}
	gate.cancel()
	if started {
		select {
		case <-gate.sweepDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Snapshot 是低基数运维快照，不暴露票据或连接身份。
type GateStats struct {
	Bindings, ForwardRequests int
	ForwardBytes              int64
}

func (gate *Gate) Stats() GateStats {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return GateStats{len(gate.connections), gate.residentRequests, gate.residentBytes}
}
