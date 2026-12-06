package dualconn

import (
	"context"
	"errors"
	"net"
	"sync"

	"github.com/quic-go/quic-go"
)

// quic-go 将注册过的 Transport 和连接关联到连接关闭；提前关 Transport 会关掉
// 整条连接。重复切网复用空闲 socket，显式绑定不同地址也受每 Session 上限保护。
const maxQUICTransports = 4

type pathSocket struct {
	socket    *net.UDPConn
	transport *quic.Transport
	path      *quic.Path
}

type quicPaths struct {
	mu      sync.Mutex
	sockets []*pathSocket
	active  *pathSocket
}

func (q *quicLink) initialSocket(t *quic.Transport, s *net.UDPConn) {
	first := &pathSocket{socket: s, transport: t}
	q.paths.active = first
	q.paths.sockets = []*pathSocket{first}
}

func (p *quicPaths) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sockets {
		_ = s.transport.Close()
		_ = s.socket.Close()
	}
	p.active = nil
	p.sockets = nil
}

// MigrateQUIC 由客户端网络变化通知调用，local 为 nil 时按当前默认路由建路径。
// 业务 Session、stream 和未确认队列保留；只有新源地址通过 QUIC 挑战后才切换。
func (c *Conn) MigrateQUIC(ctx context.Context, local *net.UDPAddr) error {
	c.mu.Lock()
	active, generation, closed := c.active, c.tcpGeneration, !c.started || c.closing || c.closeErr != nil
	c.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	ctx, cancel := context.WithTimeout(ctx, c.config.SessionTimeout)
	defer cancel()
	if active == UDP && c.quicLink != nil {
		q := c.quicLink
		timeout := c.config.SessionTimeout
		if c.resumeTCP != nil {
			timeout = c.config.FailoverTimeout
		}
		probe, stopProbe := context.WithTimeout(ctx, timeout)
		stopClose := context.AfterFunc(q.conn.Context(), stopProbe)
		err := q.migrate(probe, local)
		stopClose()
		stopProbe()
		if err == nil || c.resumeTCP == nil {
			return err
		}
	}
	if c.resumeTCP == nil {
		return errors.New("dualconn: no migratable client link")
	}
	return c.waitForNewTCP(ctx, generation)
}

func (q *quicLink) migrate(ctx context.Context, local *net.UDPAddr) error {
	p := &q.paths
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.active == nil {
		return errors.New("dualconn: only a QUIC client can initiate migration")
	}
	network := "udp6"
	if p.active.socket.LocalAddr().(*net.UDPAddr).IP.To4() != nil {
		network = "udp4"
	}
	if local == nil {
		local = &net.UDPAddr{}
	}
	var next *pathSocket
	for _, s := range p.sockets {
		addr := s.socket.LocalAddr().(*net.UDPAddr)
		// nil 在 net.ListenUDP 中表示通配地址，IP.IsUnspecified 对 nil 返回 false。
		wildcard := len(local.IP) == 0 || local.IP.IsUnspecified()
		sameIP := local.IP.Equal(addr.IP) || (wildcard && addr.IP.IsUnspecified())
		if sameIP && local.Zone == addr.Zone && (local.Port == 0 || local.Port == addr.Port) {
			if s != p.active {
				next = s
				break
			}
			if local.Port != 0 {
				return nil
			}
		}
	}
	if next == nil {
		if len(p.sockets) >= maxQUICTransports {
			return ErrCapacity
		}
		s, err := net.ListenUDP(network, local)
		if err != nil {
			return err
		}
		next = &pathSocket{socket: s, transport: &quic.Transport{Conn: s, ConnectionIDLength: p.active.transport.ConnectionIDLength}}
		p.sockets = append(p.sockets, next)
	}
	path, err := q.conn.AddPath(next.transport)
	if err != nil {
		return err
	}
	if err = path.Probe(ctx); err != nil {
		_ = path.Close()
		return err
	}
	if err = path.Switch(); err != nil {
		_ = path.Close()
		return err
	}
	if p.active.path != nil {
		_ = p.active.path.Close()
		p.active.path = nil
	}
	next.path = path
	p.active = next
	return nil
}
