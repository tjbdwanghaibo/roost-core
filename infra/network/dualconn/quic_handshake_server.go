package dualconn

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"io"
	"net"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"golang.org/x/time/rate"
)

// quicOpening 只在 Hybrid 首次认证期间存在；两条连接使用不同的 TLS exporter。
type quicOpening struct {
	master []byte
	config Config
	link   *quicLink // mu 保护；成功提交后所有权交给 Conn。
}

type quicListener struct {
	config     Config
	tls        *tls.Config
	tcp        net.Listener
	socket     *net.UDPConn
	transport  *quic.Transport
	udp        *quic.Listener
	ctx        context.Context
	cancel     context.CancelFunc
	accepts    chan net.Conn
	budget     budget
	tcpRate    *rate.Limiter
	quicRate   *rate.Limiter
	handshakes chan struct{}
	once       sync.Once
	wait       sync.WaitGroup
	mu         sync.Mutex
	live       map[*Conn]struct{}
	pending    map[sessionID]*quicOpening
	resumable  map[sessionID]*quicResume
	// Session 和 TLS 前的 QUIC 连接分别限额，Hybrid 的两条链路只占一个逻辑 Session。
	sessions      admissionCount
	tcpHandshakes admissionCount
	quicPeers     admissionCount
}
type admissionCount struct {
	total int
	hosts map[string]int
}

func (a *admissionCount) take(host string, cfg Config) bool {
	if a.total >= cfg.MaxSessions || a.hosts[host] >= cfg.MaxSessionsPerIP {
		return false
	}
	a.total++
	a.hosts[host]++
	return true
}
func (a *admissionCount) release(host string) {
	a.total--
	a.releaseHost(host)
}

func (a *admissionCount) releaseHost(host string) {
	a.hosts[host]--
	if a.hosts[host] == 0 {
		delete(a.hosts, host)
	}
}

// ListenQUIC 在同一端口号监听 QUIC/UDP 和备用 TLS/TCP，各 Session 只 Accept 一次。
func ListenQUIC(config Config, tlsConfig *tls.Config) (net.Listener, error) {
	if err := config.ValidateQUIC(); err != nil {
		return nil, err
	}
	cert, err := quicTLSConfig(tlsConfig, true)
	if err != nil {
		return nil, err
	}
	config = config.normalized()
	tcp, err := net.Listen("tcp", config.Addr)
	if err != nil {
		return nil, err
	}
	addr := tcp.Addr().(*net.TCPAddr)
	socket, err := net.ListenUDP("udp", &net.UDPAddr{IP: addr.IP, Port: addr.Port, Zone: addr.Zone})
	if err != nil {
		_ = tcp.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &quicListener{
		config: config, tls: cert, tcp: tcp, socket: socket, ctx: ctx, cancel: cancel,
		accepts: make(chan net.Conn, min(128, config.MaxSessions)), budget: budget{limit: config.ResidentBytes},
		live: make(map[*Conn]struct{}), pending: make(map[sessionID]*quicOpening), resumable: make(map[sessionID]*quicResume),
		tcpHandshakes: admissionCount{hosts: make(map[string]int)},
		sessions:      admissionCount{hosts: make(map[string]int)}, quicPeers: admissionCount{hosts: make(map[string]int)},
		tcpRate: rate.NewLimiter(1000, 1000), quicRate: rate.NewLimiter(1000, 1000),
		handshakes: make(chan struct{}, min(1024, config.MaxSessions)*2),
	}
	// 先验证来源地址，再计入按 IP 分配的 QUIC 握手额度。
	l.transport = &quic.Transport{
		Conn: socket, ConnectionIDLength: 8, ConnContext: l.admitQUICPeer,
		VerifySourceAddress: func(net.Addr) bool { return true },
	}
	l.udp, err = l.transport.Listen(cert, quicSettings(config.HandshakeTimeout, config.SessionTimeout, config.MaxBufferedBytes))
	if err != nil {
		cancel()
		_ = tcp.Close()
		_ = l.transport.Close()
		_ = socket.Close()
		return nil, err
	}
	l.wait.Go(l.acceptTCP)
	l.wait.Go(l.acceptQUIC)
	return l, nil
}

func (l *quicListener) admitQUICPeer(ctx context.Context, info *quic.ClientInfo) (context.Context, error) {
	host := ipOf(info.RemoteAddr)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil || !l.quicRate.Allow() || !l.quicPeers.take(host, l.config) {
		return nil, ErrCapacity
	}
	context.AfterFunc(ctx, func() { l.mu.Lock(); l.quicPeers.release(host); l.mu.Unlock() })
	return ctx, nil
}

func (l *quicListener) Addr() net.Addr { return l.tcp.Addr() }
func (l *quicListener) Accept() (net.Conn, error) {
	select {
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	case c := <-l.accepts:
		if l.ctx.Err() != nil {
			return nil, net.ErrClosed
		}
		return c, nil
	}
}
func (l *quicListener) Close() error {
	l.once.Do(func() {
		l.cancel()
		_ = l.tcp.Close()
		_ = l.udp.Close()
		_ = l.transport.Close()
		_ = l.socket.Close()
		l.mu.Lock()
		active := make([]*Conn, 0, len(l.live))
		for c := range l.live {
			active = append(active, c)
		}
		l.mu.Unlock()
		for _, c := range active {
			c.closeWith(net.ErrClosed)
		}
	})
	l.wait.Wait()
	return nil
}

func (l *quicListener) reserve(host string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctx.Err() == nil && l.sessions.take(host, l.config)
}
func (l *quicListener) release(host string) { l.mu.Lock(); l.sessions.release(host); l.mu.Unlock() }
func (l *quicListener) startHandshake(run func()) bool {
	select {
	case l.handshakes <- struct{}{}:
		l.wait.Go(func() { defer func() { <-l.handshakes }(); run() })
		return true
	default:
		return false
	}
}
func (l *quicListener) reserveTCPHandshake(host string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctx.Err() == nil && l.tcpRate.Allow() && l.tcpHandshakes.take(host, l.config)
}
func (l *quicListener) releaseTCPHandshake(host string) {
	l.mu.Lock()
	l.tcpHandshakes.release(host)
	l.mu.Unlock()
}
func (l *quicListener) acceptTCP() {
	for {
		raw, err := l.tcp.Accept()
		if err != nil {
			return
		}
		host := ipOf(raw.RemoteAddr())
		if !l.reserveTCPHandshake(host) {
			_ = raw.Close()
			continue
		}
		if !l.startHandshake(func() {
			defer l.releaseTCPHandshake(host)
			if !l.handshakeTCP(raw, host) {
				_ = raw.Close()
			}
		}) {
			l.releaseTCPHandshake(host)
			_ = raw.Close()
		}
	}
}

func (l *quicListener) handshakeTCP(raw net.Conn, host string) (accepted bool) {
	stop := context.AfterFunc(l.ctx, func() { _ = raw.Close() })
	defer stop()
	tcp := tls.Server(raw, l.tls)
	_ = raw.SetDeadline(time.Now().Add(l.config.HandshakeTimeout))
	if err := tcp.HandshakeContext(l.ctx); err != nil {
		return false
	}
	master, err := quicSecret(tcp.ConnectionState())
	if err != nil {
		return false
	}
	mode, size, err := readQUICOpen(tcp)
	if err != nil || mode == UDP {
		return false
	}
	if mode == resumeQUIC {
		return l.resumeTCP(tcp, host, size, master)
	}
	if !l.reserve(host) {
		return false
	}
	defer func() {
		if !accepted {
			l.release(host)
		}
	}()
	cfg := l.config
	cfg.MaxBufferedBytes = min(cfg.MaxBufferedBytes, int(size))
	var opening *quicOpening
	id := identify(master)
	if mode == Hybrid {
		opening = &quicOpening{master: master, config: cfg}
		l.mu.Lock()
		l.pending[id] = opening
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			delete(l.pending, id)
			unused := opening.link
			l.mu.Unlock()
			if unused != nil {
				unused.close()
			}
		}()
	}
	if err = writeQUICReady(tcp, cfg); err != nil {
		return false
	}
	var selected [1]byte
	if _, err = io.ReadFull(tcp, selected[:]); err != nil {
		return false
	}
	var link *quicLink
	switch Mode(selected[0]) {
	case TCP: // 客户端明确确认本次仅走已认证 TCP。
	case UDP:
		if opening == nil {
			return false
		}
		l.mu.Lock()
		link, opening.link = opening.link, nil
		delete(l.pending, id)
		l.mu.Unlock()
		if link == nil {
			return false
		}
	default:
		return false
	}
	conn, err := newQUICConn(cfg, mode, tcp, link, &l.budget)
	if err != nil {
		if link != nil {
			link.close()
		}
		return false
	}
	if err = writeAll(tcp, selected[:]); err != nil {
		conn.closeWith(err)
		return false
	}
	_ = raw.SetDeadline(time.Time{})
	return l.publish(conn, host, master)
}

func (l *quicListener) publish(c *Conn, host string, master []byte) bool {
	l.mu.Lock()
	if l.ctx.Err() != nil {
		l.mu.Unlock()
		c.closeWith(net.ErrClosed)
		return false
	}
	l.live[c] = struct{}{}
	id := identify(master)
	var resume *quicResume
	if c.mode == Hybrid {
		resume = &quicResume{master: master, conn: c, host: host}
		l.resumable[id] = resume
	}
	c.onClose = func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.live, c)
		if resume != nil {
			delete(l.resumable, id)
			host = resume.host
		}
		l.sessions.release(host)
	}
	c.listenerWait = &l.wait
	l.mu.Unlock()
	c.start()
	select {
	case l.accepts <- c:
	case <-l.ctx.Done():
		c.closeWith(net.ErrClosed)
	}
	return true
}

func (l *quicListener) acceptQUIC() {
	for {
		q, err := l.udp.Accept(l.ctx)
		if err != nil {
			return
		}
		if !l.startHandshake(func() {
			if !l.handshakeQUIC(q) {
				_ = q.CloseWithError(1, "handshake rejected")
			}
		}) {
			_ = q.CloseWithError(1, "handshake capacity")
		}
	}
}

func (l *quicListener) handshakeQUIC(q *quic.Conn) bool {
	ctx, cancel := context.WithTimeout(l.ctx, l.config.HandshakeTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	master, err := quicSecret(q.ConnectionState().TLS)
	if err != nil {
		return false
	}
	real, err := q.AcceptStream(ctx)
	if err != nil || real.StreamID() != 0 {
		return false
	}
	_ = real.SetDeadline(deadline)
	mode, size, err := readQUICOpen(real)
	if err != nil || (mode != UDP && mode != Hybrid) {
		return false
	}
	var id sessionID
	var proof [sha256.Size]byte
	if mode == Hybrid {
		if _, err = io.ReadFull(real, id[:]); err != nil {
			return false
		}
		if _, err = io.ReadFull(real, proof[:]); err != nil {
			return false
		}
	}
	bulk, err := q.AcceptStream(ctx)
	if err != nil || bulk.StreamID() != 4 {
		return false
	}
	_ = bulk.SetDeadline(deadline)
	if err = expectByte(bulk, laneBulk); err != nil {
		return false
	}
	_ = bulk.SetDeadline(time.Time{})
	link := newQUICLink(q, real, bulk)
	if mode == Hybrid {
		l.mu.Lock()
		opening := l.pending[id]
		if opening == nil || opening.link != nil || !hmac.Equal(proof[:], attachProof(opening.master, master)) {
			l.mu.Unlock()
			return false
		}
		cfg := opening.config
		opening.link = link
		l.mu.Unlock()
		if err = writeQUICReady(real, cfg); err != nil {
			return false
		}
		_ = real.SetDeadline(time.Time{})
		return true
	}
	host := ipOf(q.RemoteAddr())
	if !l.reserve(host) {
		return false
	}
	cfg := l.config
	cfg.MaxBufferedBytes = min(cfg.MaxBufferedBytes, int(size))
	c, err := newQUICConn(cfg, mode, nil, link, &l.budget)
	if err != nil {
		l.release(host)
		return false
	}
	if err = writeQUICReady(real, cfg); err != nil {
		c.closeWith(err)
		l.release(host)
		return false
	}
	_ = real.SetDeadline(time.Time{})
	if !l.publish(c, host, master) {
		l.release(host)
		return false
	}
	return true
}
