package dualconn

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"slices"
	"time"
)

func (c *Conn) makeRoamDial(address string, peer *net.UDPAddr, timeout time.Duration) func(context.Context, *net.UDPAddr, time.Duration) error {
	// 主路径的每次尝试都占一个新 generation。Ready 可能在 Gate 已提交之后丢失；
	// 后续 TCP 主路径必须用更高的一代，覆盖那个不确定结果。
	var generation uint64
	serial := make(chan struct{}, 1)
	return func(ctx context.Context, local *net.UDPAddr, udpBudget time.Duration) error {
		ctx, cancel := context.WithTimeout(ctx, c.config.SessionTimeout)
		defer cancel()
		stop := context.AfterFunc(c.recovery.lifetime, cancel)
		defer stop()
		start := c.Stats().PathGeneration
		select {
		case serial <- struct{}{}:
			defer func() { <-serial }()
		case <-ctx.Done():
			return ctx.Err()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.Stats().PathGeneration != start {
			return nil
		}
		c.roam.repair.Store(nil)
		if generation >= math.MaxUint64-1 {
			return ErrCapacity
		}
		generation++
		deadline, _ := ctx.Deadline()
		try, stopProbe := context.WithTimeout(ctx, min(c.config.FailoverTimeout, time.Until(deadline)/2, timeout))
		err := c.probeRoamUDP(try, generation, peer, local, udpBudget)
		stopProbe()
		if err == nil {
			// UDP 已可用；备用 TCP 独立限时，建立失败不影响主路径。
			standby, stopAttach := context.WithTimeout(ctx, min(c.config.FailoverTimeout, timeout))
			canRetry, attachErr := c.dialRoamTCP(standby, address, local, generation, standbyRole)
			stopAttach()
			if attachErr != nil && canRetry {
				var source *net.UDPAddr
				if local != nil {
					source = &net.UDPAddr{IP: slices.Clone(local.IP), Zone: local.Zone, Port: local.Port}
				}
				c.scheduleRoamStandby(serial, address, source, generation, min(c.config.FailoverTimeout, timeout))
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		generation++
		primary, stopDial := context.WithTimeout(ctx, timeout)
		defer stopDial()
		_, err = c.dialRoamTCP(primary, address, local, generation, 0)
		return err
	}
}

func (c *Conn) probeRoamUDP(ctx context.Context, generation uint64, peer, local *net.UDPAddr, firstResponse time.Duration) error {
	network := "udp6"
	if peer.IP.To4() != nil {
		network = "udp4"
	}
	socket, err := net.ListenUDP(network, local)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	defer stop()
	adopted := false
	defer func() {
		if !adopted {
			_ = socket.Close()
		}
	}()
	p := c.roam.open(linkUDP, 0, generation)
	deadline, _ := ctx.Deadline()
	phaseDeadline := minTime(deadline, time.Now().Add(firstResponse))
	buffer := make([]byte, 1201)
	for ctx.Err() == nil {
		if !time.Now().Before(phaseDeadline) {
			return context.DeadlineExceeded
		}
		if _, err = socket.WriteToUDP(p[:], peer); err != nil {
			return err
		}
		expires := minTime(phaseDeadline, time.Now().Add(100*time.Millisecond))
		_ = socket.SetReadDeadline(expires)
		for time.Now().Before(expires) {
			n, source, readErr := socket.ReadFromUDP(buffer)
			if readErr != nil {
				var e net.Error
				if errors.As(readErr, &e) && e.Timeout() {
					break
				}
				return readErr
			}
			if n != helloSize || source.String() != peer.String() {
				continue
			}
			reply := roamPacket(buffer[:n])
			if p[4] == roamOpen && reply.replyMatches(&p, roamChallenge, c.roam.key) {
				// 新网已回应认证挑战。保留原握手的绝对上限，给第二个往返留出时间。
				phaseDeadline = deadline
				p = reply
				p[4] = roamConfirm
				p.sign(c.roam.key)
				break
			}
			if p[4] != roamConfirm || !reply.replyMatches(&p, roamReady, c.roam.key) {
				continue
			}
			if !stop() {
				return ctx.Err()
			}
			_ = socket.SetDeadline(time.Time{})
			if err = c.installRoam(ctx, roamLink{generation: generation, udp: socket, peer: peer}); err != nil {
				return err
			}
			adopted = true
			return nil
		}
	}
	return ctx.Err()
}

func (c *Conn) dialRoamTCP(ctx context.Context, address string, local *net.UDPAddr, generation uint64, role byte) (canRetry bool, err error) {
	var dialer net.Dialer
	if local != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: local.IP, Zone: local.Zone}
	}
	tcp, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return true, err
	}
	stop := context.AfterFunc(ctx, func() { _ = tcp.Close() })
	defer stop()
	adopted := false
	defer func() {
		if !adopted {
			_ = tcp.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	_ = tcp.SetDeadline(deadline)
	p := c.roam.open(linkTCP, role, generation)
	for _, kind := range [...]byte{roamChallenge, roamReady} {
		// Confirm 发出后即使没收到 Ready，Gate 也可能已占用本代备用 TCP。
		safeRetry := kind == roamChallenge
		if err = writeAll(tcp, p[:]); err != nil {
			return safeRetry, err
		}
		var reply roamPacket
		if _, err = io.ReadFull(tcp, reply[:]); err != nil {
			return safeRetry, err
		}
		if !reply.replyMatches(&p, kind, c.roam.key) {
			return false, ErrProtocol
		}
		if kind == roamChallenge {
			p = reply
			p[4] = roamConfirm
			p.sign(c.roam.key)
		}
	}
	if !stop() {
		return false, ctx.Err()
	}
	_ = tcp.SetDeadline(time.Time{})
	if err = c.installRoam(ctx, roamLink{generation: generation, tcp: tcp, standby: role == standbyRole}); err != nil {
		return false, err
	}
	adopted = true
	return false, nil
}
