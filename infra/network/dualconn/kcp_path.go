package dualconn

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"time"
)

// NotifyNetworkChanged 由客户端在操作系统路由变化后调用。local=nil 使用新默认路由。
// 成功表示仍在原 Gate Session 内；业务鉴权、Binding 和 lane 的确认前沿继续有效。
func (c *Conn) NotifyNetworkChanged(ctx context.Context, local *net.UDPAddr) error {
	if c.secureStreams {
		return c.MigrateQUIC(ctx, local)
	}
	if c.roam == nil || c.roam.dial == nil {
		return errors.New("dualconn: KCP Hybrid migration was not negotiated on this client")
	}
	c.mu.Lock()
	closed := c.closing || c.closeErr != nil || !c.started
	c.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	return c.attemptKCPMove(ctx, local, "network_change", c.config.FailoverTimeout)
}

// KCPMigrationStats 的拨号指标来自客户端。两端分别统计在新路径上实际再次提交的
// 业务字节，同一代次内每块只计一次，独立于 KCP 分段重传和加密线长。
type KCPMigrationStats struct {
	Attempts, Failures uint64
	LastTrigger        string
	LastResult         string
	LastDuration       time.Duration
	ReplayedBytes      uint64
}

func (c *Conn) attemptKCPMove(ctx context.Context, local *net.UDPAddr, trigger string, udpBudget time.Duration) error {
	started := time.Now()
	err := c.roam.dial(ctx, local, udpBudget)
	result := "ok"
	var networkError net.Error
	switch {
	case errors.Is(err, context.Canceled):
		result = "canceled"
	case errors.Is(err, net.ErrClosed):
		result = "closed"
	case errors.As(err, &networkError) && networkError.Timeout():
		result = "timeout"
	case errors.Is(err, ErrProtocol):
		result = "protocol"
	case errors.Is(err, ErrCapacity):
		result = "capacity"
	case err != nil:
		result = "unavailable"
	}
	c.mu.Lock()
	s := &c.migrationStats
	s.Attempts++
	if err != nil {
		s.Failures++
	}
	s.LastTrigger, s.LastResult, s.LastDuration = trigger, result, time.Since(started)
	c.mu.Unlock()
	return err
}

type roamLink struct {
	generation uint64
	udp        net.PacketConn // 仅客户端持有可替换的 UDP socket，Gate 复用监听器。
	peer       net.Addr
	tcp        net.Conn
	standby    bool
}

type roamRequest struct {
	roamLink
	ctx    context.Context
	result chan error
}

func (c *Conn) installRoam(ctx context.Context, link roamLink) error {
	r := roamRequest{roamLink: link, ctx: ctx, result: make(chan error, 1)}
	select {
	case c.recovery.roamInstall <- r:
		return <-r.result
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return net.ErrClosed
	}
}

// activateRoam 只在 Session.run 中执行。新代次替换物理承载、密钥和 KCP 实例，
// 原 tx/rx、连续前沿、乱序块、消费窗口及驻留预算都属于同一业务 Session。
func (c *Conn) activateRoam(move roamRequest, now time.Time) error {
	if err := move.ctx.Err(); err != nil {
		return err
	}
	if c.roam == nil || move.generation == 0 {
		return ErrProtocol
	}
	c.mu.Lock()
	if c.closing || c.closeErr != nil {
		c.mu.Unlock()
		return net.ErrClosed
	}
	if move.standby {
		if move.generation != c.pathGeneration || c.epoch != 1 || c.standbyAttached || move.tcp == nil {
			c.mu.Unlock()
			return ErrProtocol
		}
		c.standbyAttached = true
		c.installRoamSocket(move.tcp, now)
		c.signalLocked()
		c.mu.Unlock()
		return nil
	}
	if move.generation <= c.pathGeneration || (move.tcp == nil && (move.peer == nil || (c.ownUDP && move.udp == nil))) {
		c.mu.Unlock()
		return ErrProtocol
	}
	oldTCP, oldUDP := c.tcp, c.udp
	if c.tcpRetired != nil {
		close(c.tcpRetired)
		c.tcpRetired = nil
	}
	c.tcp, c.tcpAlive, c.standbyAttached = nil, false, false
	c.tcpOutput = make(chan []byte, tcpOutputCapacity)
	if c.ownUDP {
		c.udp = move.udp
	}
	c.udpPeer = move.peer
	var epoch [8]byte
	binary.BigEndian.PutUint64(epoch[:], move.generation)
	key := digest(32, c.roam.key, []byte("traffic"), epoch[:])
	c.protect = newProtector(key, c.roam.server)
	c.protect.id, c.protect.compact = c.roam.id, true
	c.pathGeneration = move.generation
	c.recovery.standby = standbyCheck{}
	// 新代的 ACK 和 Ping 可以先发。应用数据须等客户端安装 Ready，否则新的
	// KCP SN=0 可能被仍在等握手的 socket 丢掉，后续小包也要等它重传。
	c.waitForRoamPeer = c.roam.server && move.tcp == nil
	c.lastUDP, c.lastTCP = now, now
	c.standbyProbePending = false
	c.recovery.deadline = time.Time{}
	c.recovery.requested = false
	c.kcpPending = 0
	for _, lane := range []*orderedLane{&c.orderedLane, &c.bulk} {
		lane.kcp = nil
		lane.kcpNextSegment = 0
		lane.replayAfter, lane.replayThrough = lane.txAck, lane.highestSent
		lane.udpSubmittedThrough, lane.sentSeq, lane.bulkTCPRescueThrough = 0, 0, 0
		lane.ackPending, lane.ackDue = true, now
		lane.lastAck = now
	}
	previous := c.active
	if move.tcp != nil {
		c.epoch, c.active, c.udpFailed = 2, TCP, true
		c.installRoamSocket(move.tcp, now)
	} else {
		c.epoch, c.active, c.udpFailed = 1, UDP, false
		c.bulkTCPDisabled = true
		c.ensureKCP(laneRealtime)
		if c.ownUDP {
			c.startUDPReader()
		}
	}
	if c.active != previous {
		c.switches++
	}
	c.signalLocked()
	c.mu.Unlock()
	// 旧 reader / writer 绑定了原 socket；迟到的 UDP 记录也不能通过新代次 AEAD。
	if oldTCP != nil {
		_ = oldTCP.Close()
	}
	if c.ownUDP && oldUDP != nil {
		_ = oldUDP.Close()
	}
	return nil
}

func (c *Conn) installRoamSocket(tcp net.Conn, now time.Time) {
	c.recovery.standby = standbyCheck{}
	c.tcp = &trackedTCP{Conn: tcp}
	c.tcpAlive, c.bulkTCPDisabled, c.standbyProbePending = true, false, false
	c.lastTCP = now
	c.startTCPWorkers()
}
