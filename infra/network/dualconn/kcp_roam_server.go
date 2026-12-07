package dualconn

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// 找到 Session 后验证原 Session 的凭证。公开 ID 与 cookie 都不能替代身份认证。
func (l *Listener) roamingConn(p *roamPacket, link byte) *Conn {
	l.mu.Lock()
	c := l.sessions[sessionID(p[8:24])]
	l.mu.Unlock()
	if c == nil || c.roam == nil || !p.valid(c.roam.key, link) {
		return nil
	}
	return c
}

func (l *Listener) handshakeRoamUDP(p roamPacket, peer net.Addr) {
	if p[4] != roamOpen && p[4] != roamConfirm {
		return
	}
	c := l.roamingConn(&p, linkUDP)
	if c == nil || !l.roamRate.Allow() {
		return
	}
	if p[4] == roamOpen {
		challenge := l.challenge(p, peer, c.roam)
		_, _ = l.udp.WriteTo(challenge[:], peer)
		return
	}
	if !l.validRoamCookie(&p, peer) {
		return
	}
	// 安装新路径可能等待 Session 的单写者；共享 UDP 读循环继续服务其他玩家。
	select {
	case l.roamWorkers <- struct{}{}:
		l.wait.Go(func() {
			defer func() { <-l.roamWorkers }()
			if l.commitRoam(c, p, peer, nil) {
				p[4] = roamReady
				p.sign(c.roam.key)
				_, _ = l.udp.WriteTo(p[:], peer)
			}
		})
	default:
	}
}

// 在 Ready 写完前阻止 Session 的读写协程碰新 TCP；关闭时也要解除等待。
type handshakeBarrier struct {
	net.Conn
	ready chan struct{}
	once  sync.Once
}

func (c *handshakeBarrier) release()                    { c.once.Do(func() { close(c.ready) }) }
func (c *handshakeBarrier) Read(p []byte) (int, error)  { <-c.ready; return c.Conn.Read(p) }
func (c *handshakeBarrier) Write(p []byte) (int, error) { <-c.ready; return c.Conn.Write(p) }
func (c *handshakeBarrier) Close() error                { err := c.Conn.Close(); c.release(); return err }

func (l *Listener) handshakeRoamTCP(tcp net.Conn, open roamPacket) bool {
	if open[4] != roamOpen {
		return false
	}
	c := l.roamingConn(&open, linkTCP)
	if c == nil {
		return false
	}
	peer := tcp.RemoteAddr()
	challenge := l.challenge(open, peer, c.roam)
	if err := writeAll(tcp, challenge[:]); err != nil {
		return false
	}
	var confirm roamPacket
	if _, err := io.ReadFull(tcp, confirm[:]); err != nil {
		return false
	}
	if !confirm.replyMatches(&challenge, roamConfirm, c.roam.key) || [16]byte(confirm[48:64]) != [16]byte(challenge[48:64]) || !l.validRoamCookie(&confirm, peer) {
		return false
	}
	held := &handshakeBarrier{Conn: tcp, ready: make(chan struct{})}
	if !l.commitRoam(c, confirm, peer, held) {
		return false
	}
	confirm[4] = roamReady
	confirm.sign(c.roam.key)
	_ = tcp.SetWriteDeadline(time.Now().Add(l.config.HandshakeTimeout))
	if err := writeAll(tcp, confirm[:]); err != nil {
		_ = held.Close()
		return true
	}
	_ = tcp.SetDeadline(time.Time{})
	held.release()
	return true
}

func (l *Listener) commitRoam(c *Conn, p roamPacket, peer net.Addr, tcp net.Conn) bool {
	r := c.roam
	if !r.mu.TryLock() {
		return false
	}
	defer r.mu.Unlock()
	generation := p.generation()
	standby := p[6] == standbyRole
	if standby {
		if generation != r.committed || r.lastUDP[4] != roamConfirm || r.standby {
			return false
		}
	} else if generation <= r.committed {
		if generation != r.committed || p[5] != linkUDP || r.peer != peer.String() || p != r.lastUDP {
			return false
		}
		c.mu.Lock()
		current := !c.closing && c.closeErr == nil && c.active == UDP && c.pathGeneration == generation
		c.mu.Unlock()
		return current
	}
	host := ipOf(peer)
	l.mu.Lock()
	moved := !standby && r.host != host
	if l.sessions[r.id] != c || (moved && l.ips[host] >= l.config.MaxSessionsPerIP) {
		l.mu.Unlock()
		return false
	}
	if moved {
		l.ips[host]++
	}
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.recovery.lifetime, l.config.HandshakeTimeout)
	defer cancel()
	link := roamLink{generation: generation, tcp: tcp, standby: standby}
	if tcp == nil {
		link.peer = peer
	}
	err := c.installRoam(ctx, link)
	if moved {
		l.mu.Lock()
		if err == nil && l.sessions[r.id] == c {
			releaseIP(l.ips, r.host)
			r.host = host
		} else {
			releaseIP(l.ips, host)
		}
		l.mu.Unlock()
	}
	if err != nil {
		return false
	}
	r.committed = generation
	r.standby = standby
	if !standby {
		r.lastUDP = roamPacket{}
		r.peer = ""
		if p[5] == linkUDP {
			r.lastUDP = p
			r.peer = peer.String()
		}
	}
	return true
}
