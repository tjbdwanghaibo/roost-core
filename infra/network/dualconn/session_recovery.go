package dualconn

import (
	"context"
	"errors"
	"time"
)

// linkRecovery 归属于 Session。拨号协程只交付认证后的候选链路，实际切换由 run 完成。
type linkRecovery struct {
	lifetime          context.Context
	cancel            context.CancelFunc
	roamInstall       chan roamRequest
	finished          chan struct{}
	dialing           bool
	deadline, nextTry time.Time
	standby           standbyCheck
}

// 快速探测独占备用 TCP 上的 bulk Ping/Pong。最多一个在途，上一轮迟到的 Pong
// 无法确认在它之后才出现的 UDP 静默。时间取自发出探测时，而非收到回执时。
type standbyCheck struct {
	pending, confirmed time.Time
}

func (s *standbyCheck) onPong() {
	if !s.pending.IsZero() {
		s.confirmed, s.pending = s.pending, time.Time{}
	}
}

func (c *Conn) kcpRecoveryDelay() time.Duration {
	for _, lane := range []*orderedLane{&c.orderedLane, &c.bulk} {
		if lane.kcp != nil {
			if rtt, variation := lane.kcp.PathRTT(); rtt > 0 {
				guard := (3*time.Duration(rtt) + 4*time.Duration(variation) + 20) * time.Millisecond
				return min(c.config.FailoverTimeout, max(200*time.Millisecond, guard))
			}
		}
	}
	return min(c.config.FailoverTimeout, 250*time.Millisecond)
}

// 有业务段在途并且 UDP 持续静默时，同时探测两条链路。UDP 的新进展取消本轮判断。
// 只有本轮发出的认证探测得到 TCP 回应，才可在配置的故障期限之前切过去。
func (c *Conn) checkKCPStandby(now time.Time) (canSwitch, needsNewLink bool) {
	silence := now.Sub(c.lastUDP)
	if c.roam == nil || c.epoch != 1 || c.waitForRoamPeer || silence < min(100*time.Millisecond, c.config.FailoverTimeout/2) {
		return false, false
	}
	hasData := (c.kcp != nil && c.kcp.WaitSnd() > 0) || (c.bulk.kcp != nil && c.bulk.kcp.WaitSnd() > 0)
	if !hasData {
		return false, false
	}
	guard := c.kcpRecoveryDelay()
	if !c.tcpAlive {
		return false, silence >= guard
	}
	s := &c.recovery.standby
	if !s.confirmed.IsZero() && !s.confirmed.Before(c.lastUDP) {
		return silence >= guard, false
	}
	if silence >= guard/2 && s.pending.IsZero() {
		if c.sendTCP(message{kind: msgPing, epoch: 1, lane: laneBulk, ack: c.bulk.recvSeq}) {
			s.pending = now
			c.send(message{kind: msgPing, epoch: 1, ack: c.recvSeq})
		}
	}
	return false, false
}

func newLinkRecovery() linkRecovery {
	ctx, cancel := context.WithCancel(context.Background())
	return linkRecovery{
		lifetime:    ctx,
		cancel:      cancel,
		roamInstall: make(chan roamRequest),
		finished:    make(chan struct{}, 1),
	}
}

func (c *Conn) retireTCP() {
	if c.tcpRetired != nil {
		close(c.tcpRetired)
		c.tcpRetired = nil
	}
	c.tcpAlive = false
	if c.tcp != nil {
		_ = c.tcp.SetDeadline(time.Now())
		_ = c.tcp.Close()
	}
}

// TCP 在本轮静默的后半程仍收到有效记录，才有证据表明它能承接重放。
// UDP 静默与应用 ACK 停滞是两个计时器，选备用路径必须用同一条件。
func (c *Conn) standbyProgressSince(stalledAt time.Time) bool {
	return c.tcpAlive && !c.lastTCP.Before(stalledAt.Add(c.config.FailoverTimeout/2))
}

// 两条旧链路同时消失时仅占用有界恢复窗口。server 保留 Session 等待带证明的接管，
// client 同时只进行一次自动恢复拨号。两端仍处理传入帧和关闭事件。
func (c *Conn) pumpRecovery(now time.Time) (bool, error) {
	r := &c.recovery
	canSwitch, lostStandby := c.checkKCPStandby(now)
	if canSwitch {
		return false, c.switchTCP(now)
	}
	udpStalled := c.udpFailed || now.Sub(c.lastUDP) >= c.config.FailoverTimeout
	tcpStalled := !c.tcpAlive || now.Sub(c.lastTCP) >= min(2*c.config.FailoverTimeout, c.config.SessionTimeout)
	stranded := lostStandby || (c.epoch == 2 && tcpStalled)
	if c.epoch == 1 && udpStalled {
		// 备用 TCP 在 UDP 停滞期间有新进展才直接接管，否则先保留原 Session 等待新路径。
		stranded = tcpStalled || (!c.udpFailed && !c.standbyProgressSince(c.lastUDP))
	}
	if !stranded {
		r.deadline = time.Time{}
		return false, nil
	}
	if r.deadline.IsZero() {
		r.deadline = now.Add(c.config.SessionTimeout)
		// 对端可能正在完成本次换路的最终确认，避免同时再拨一次。
		if !lostStandby {
			r.nextTry = now.Add(min(100*time.Millisecond, c.config.FailoverTimeout/4))
		}
	}
	if !now.Before(r.deadline) {
		return true, errors.New("dualconn: authenticated link recovery timed out")
	}
	canDial := c.roam != nil && c.roam.dial != nil
	if canDial && !r.dialing && !now.Before(r.nextTry) {
		r.dialing = true
		ctx, cancel := context.WithDeadline(r.lifetime, r.deadline)
		udpBudget := c.kcpRecoveryDelay()
		c.workers.Go(func() {
			defer cancel()
			_ = c.attemptKCPMove(ctx, nil, "link_loss", udpBudget)
			select {
			case r.finished <- struct{}{}:
			case <-c.done:
			}
		})
	}
	return true, nil
}
