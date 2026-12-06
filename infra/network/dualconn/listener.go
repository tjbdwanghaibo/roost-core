package dualconn

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type opening struct {
	conn  *Conn
	reply hello
}

// Listener 同时监听同端口的 TCP/UDP；Accept 每个逻辑 Session 只返回一次。
// 初始握手限流、有界并有期限，UDP cookie 验证地址后才分配 KCP/会话。
// 握手限流按入口分三份：TCP 握手（对方必须完成三次握手）、UDP Open（源地址可伪造）、
// 带有效 cookie 的 UDP Confirm。伪造源地址的 UDP 洪水只消耗 Open 的配额，
// 不影响 TCP / Hybrid 握手和已拿到 cookie 的 UDP 客户端。
type Listener struct {
	config        Config
	tcp           net.Listener
	udp           net.PacketConn
	private       *ecdh.PrivateKey
	cookieKey     [32]byte
	mu            sync.Mutex
	sessions      map[sessionID]*Conn
	openings      map[sessionID]opening
	ips           map[string]int
	pending       map[net.Conn]struct{}
	pendingHosts  map[string]int
	initialTCP    int
	roamWorkers   chan struct{}
	roamRate      *rate.Limiter
	accepts       chan net.Conn
	done          chan struct{}
	once          sync.Once
	wait          sync.WaitGroup
	budget        budget
	tcpHandshakes *rate.Limiter
	udpOpens      *rate.Limiter
	udpConfirms   *rate.Limiter

	// testBeforeHandOff 只给测试用（生产为 nil），在 mu 下读取：UDP 握手放进 Accept 队列之前执行，
	// 用来确定性地让 TCP 握手插进“UDP 已过队列容量检查、还没入队”的窗口。
	testBeforeHandOff func()
}

func Listen(config Config) (*Listener, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	config = config.normalized()
	privateBytes, _ := parseKey(config.PrivateKey)
	key, err := ecdh.X25519().NewPrivateKey(privateBytes)
	if err != nil {
		return nil, err
	}
	tcp, err := net.Listen("tcp", config.Addr)
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenPacket("udp", tcp.Addr().String())
	if err != nil {
		_ = tcp.Close()
		return nil, err
	}
	l := &Listener{
		config: config, tcp: tcp, udp: udp, private: key,
		sessions: make(map[sessionID]*Conn), openings: make(map[sessionID]opening),
		ips: make(map[string]int), pending: make(map[net.Conn]struct{}), pendingHosts: make(map[string]int),
		accepts: make(chan net.Conn, min(128, config.MaxSessions)), done: make(chan struct{}),
		budget: budget{limit: config.ResidentBytes}, roamWorkers: make(chan struct{}, min(128, config.MaxSessions)),
		tcpHandshakes: rate.NewLimiter(1000, 1000), udpOpens: rate.NewLimiter(1000, 1000),
		udpConfirms: rate.NewLimiter(1000, 1000), roamRate: rate.NewLimiter(1000, 1000),
	}
	if _, err = rand.Read(l.cookieKey[:]); err != nil {
		_ = udp.Close()
		_ = tcp.Close()
		return nil, err
	}
	l.wait.Add(2)
	go l.acceptTCP()
	go l.readUDP()
	return l, nil
}
func (l *Listener) Addr() net.Addr { return l.tcp.Addr() }
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	default:
	}
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case conn := <-l.accepts:
		return conn, nil
	}
}
func (l *Listener) Close() error {
	l.once.Do(func() {
		close(l.done)
		_ = l.tcp.Close()
		_ = l.udp.Close()
		l.mu.Lock()
		sessions := make([]*Conn, 0, len(l.sessions))
		for _, c := range l.sessions {
			sessions = append(sessions, c)
		}
		pending := make([]net.Conn, 0, len(l.pending))
		for c := range l.pending {
			pending = append(pending, c)
		}
		l.mu.Unlock()
		// 关闭监听立即中止所有 Session，不等待各自 Close 的后台送达。
		for _, c := range sessions {
			c.closeWith(net.ErrClosed)
		}
		for _, c := range pending {
			_ = c.Close()
		}
	})
	l.wait.Wait()
	return nil
}
func ipOf(addr net.Addr) string {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}
func (l *Listener) derive(h *hello) ([]byte, error) {
	if !h.valid() {
		return nil, ErrProtocol
	}
	peer, err := ecdh.X25519().NewPublicKey(h[8:40])
	if err != nil {
		return nil, ErrProtocol
	}
	key, err := masterKey(l.private, peer, h[8:40], l.private.PublicKey().Bytes(), h[40:56])
	if err != nil || !h.verify(key) {
		return nil, ErrProtocol
	}
	return key, nil
}
func (l *Listener) acceptTCP() {
	defer l.wait.Done()
	for {
		conn, err := l.tcp.Accept()
		if err != nil {
			return
		}
		if !l.tcpHandshakes.Allow() {
			_ = conn.Close()
			continue
		}
		host := ipOf(conn.RemoteAddr())
		l.mu.Lock()
		select {
		case <-l.done:
			l.mu.Unlock()
			_ = conn.Close()
			return
		default:
		}
		if len(l.pending) >= min(1024, l.config.MaxSessions) || l.pendingHosts[host] >= l.config.MaxSessionsPerIP {
			l.mu.Unlock()
			_ = conn.Close()
			continue
		}
		l.pending[conn] = struct{}{}
		l.pendingHosts[host]++
		l.wait.Add(1)
		l.mu.Unlock()
		go l.handshakeTCP(conn, host)
	}
}
func (l *Listener) handshakeTCP(tcp net.Conn, host string) {
	defer l.wait.Done()
	installed, reserved := false, false
	defer func() {
		l.mu.Lock()
		delete(l.pending, tcp)
		releaseIP(l.pendingHosts, host)
		if reserved {
			l.initialTCP--
			releaseIP(l.ips, host)
		}
		l.mu.Unlock()
		if !installed {
			_ = tcp.Close()
		}
	}()
	_ = tcp.SetDeadline(time.Now().Add(l.config.HandshakeTimeout))
	var h hello
	if _, err := io.ReadFull(tcp, h[:]); err != nil {
		return
	}
	if string(h[:4]) == roamMagic {
		installed = l.handshakeRoamTCP(tcp, roamPacket(h))
		return
	}
	l.mu.Lock()
	if len(l.sessions)+l.initialTCP >= l.config.MaxSessions || l.ips[host] >= l.config.MaxSessionsPerIP {
		l.mu.Unlock()
		return
	}
	l.initialTCP++
	l.ips[host]++
	reserved = true
	l.mu.Unlock()
	key, err := l.derive(&h)
	if err != nil || h[4] != helloOpen || h.mode() == UDP {
		return
	}
	conn, reply, err := l.makeConn(h, key, tcp, nil)
	if err != nil {
		return
	}
	// 登记在完成握手写出之前，使 Listener.Close 能关闭阻塞的握手。
	l.mu.Lock()
	select {
	case <-l.done:
		l.mu.Unlock()
		_ = conn.Close()
		return
	default:
	}
	l.initialTCP--
	reserved = false
	id := conn.protect.id
	if conn.roam != nil {
		conn.roam.host = host
	}
	l.sessions[id] = conn
	conn.onClose = func() { l.remove(conn, host, id, sessionID{}) }
	installed = true
	l.mu.Unlock()
	if err = writeAll(tcp, reply[:]); err != nil {
		_ = conn.Close()
		return
	}
	_ = tcp.SetDeadline(time.Time{})
	conn.start()
	select {
	case l.accepts <- conn:
	case <-l.done:
		_ = conn.Close()
	}
}
func (l *Listener) makeConn(h hello, key []byte, tcp net.Conn, peer net.Addr) (*Conn, hello, error) {
	capacity := binary.BigEndian.Uint32(h[88:92])
	if capacity < chunkSize+messageHeader || capacity > 64<<20 {
		return nil, hello{}, ErrCapacity
	}
	compact := h.offersCompact()
	roam := compact && h.mode() == Hybrid && string(h[56:60]) == roamMagic
	h[4] = helloReady
	binary.BigEndian.PutUint16(h[6:8], uint16((l.config.SessionTimeout+100*time.Millisecond-1)/(100*time.Millisecond)))
	if _, err := rand.Read(h[56:88]); err != nil {
		return nil, hello{}, err
	}
	cfg := l.config
	cfg.MaxBufferedBytes = min(cfg.MaxBufferedBytes, int(capacity))
	binary.BigEndian.PutUint32(h[88:92], uint32(cfg.MaxBufferedBytes))
	failover := uint32(cfg.FailoverTimeout / time.Millisecond)
	if compact {
		failover |= compactReadyBit
	}
	if roam {
		failover |= roamReadyBit
	}
	binary.BigEndian.PutUint32(h[92:96], failover)
	h.sign(key)
	sessionKey := digest(32, nil, key, h[56:88], []byte("session"))
	conn, err := newConn(cfg, h.mode(), sessionKey, true, tcp, l.udp, peer, &l.budget)
	if err != nil {
		return nil, hello{}, err
	}
	conn.protect.compact = compact
	if roam {
		conn.roam = newKCPRoam(sessionKey, true)
		conn.recovery = newLinkRecovery()
	}
	conn.listenerWait = &l.wait
	return conn, h, nil
}
func (l *Listener) remove(c *Conn, host string, id, openingID sessionID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sessions[id] != c {
		return
	}
	delete(l.sessions, id)
	if c.roam != nil {
		host = c.roam.host
	}
	if l.openings[openingID].conn == c {
		delete(l.openings, openingID)
	}
	releaseIP(l.ips, host)
}
func (l *Listener) cookie(h *hello, peer net.Addr) []byte {
	mac := hmac.New(sha256.New, l.cookieKey[:])
	_, _ = mac.Write([]byte(peer.String()))
	_, _ = mac.Write(h[5:64])
	return mac.Sum(nil)[:24]
}
func (l *Listener) readUDP() {
	defer l.wait.Done()
	buf := make([]byte, 2048)
	for {
		n, peer, err := l.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		if id, compact, ok := udpRecordSession(buf[:n]); ok {
			l.mu.Lock()
			conn := l.sessions[id]
			l.mu.Unlock()
			if conn != nil && conn.mode != TCP && (conn.roam != nil || conn.protect.compact) == compact {
				conn.feedUDP(append([]byte(nil), buf[:n]...), peer)
			}
			continue
		}
		if n != helloSize {
			continue
		}
		var h hello
		copy(h[:], buf[:n])
		if string(h[:4]) == roamMagic {
			l.handshakeRoamUDP(roamPacket(h), peer)
			continue
		}
		if !h.valid() || h.mode() != UDP {
			continue
		}
		l.handshakeUDP(h, peer)
	}
}
func (l *Listener) handshakeUDP(h hello, peer net.Addr) {
	switch h[4] {
	case helloOpen:
		if !l.udpOpens.Allow() {
			return
		}
		key, err := l.derive(&h)
		if err != nil {
			return
		}
		h[4] = helloCookie
		binary.BigEndian.PutUint64(h[56:64], uint64(time.Now().Add(30*time.Second).Unix()))
		copy(h[64:88], l.cookie(&h, peer))
		h.sign(key)
		_, _ = l.udp.WriteTo(h[:], peer)
	case helloConfirm:
		// cookie 只用 HMAC 校验，先于 X25519 运算与限流，没有有效 cookie 的包不占 Confirm 配额。
		expiry := int64(binary.BigEndian.Uint64(h[56:64]))
		now := time.Now().Unix()
		if expiry < now || expiry > now+30 || !hmac.Equal(h[64:88], l.cookie(&h, peer)) || !l.udpConfirms.Allow() {
			return
		}
		key, err := l.derive(&h)
		if err != nil {
			return
		}
		openingID := identify(key)
		host := ipOf(peer)
		l.mu.Lock()
		if old, ok := l.openings[openingID]; ok {
			l.mu.Unlock()
			if old.conn.remote.String() == peer.String() {
				_, _ = l.udp.WriteTo(old.reply[:], peer)
			}
			return
		}
		select {
		case <-l.done:
			l.mu.Unlock()
			return
		default:
		}
		if len(l.sessions)+l.initialTCP >= l.config.MaxSessions || l.ips[host] >= l.config.MaxSessionsPerIP || len(l.accepts) == cap(l.accepts) {
			l.mu.Unlock()
			return
		}
		conn, reply, err := l.makeConn(h, key, nil, peer)
		if err != nil {
			l.mu.Unlock()
			return
		}
		l.sessions[conn.protect.id] = conn
		l.openings[openingID] = opening{conn, reply}
		l.ips[host]++
		id := conn.protect.id
		conn.onClose = func() { l.remove(conn, host, id, openingID) }
		beforeHandOff := l.testBeforeHandOff
		l.mu.Unlock()
		_, _ = l.udp.WriteTo(reply[:], peer)
		conn.start()
		if beforeHandOff != nil {
			beforeHandOff()
		}
		// 这里在共享 UDP 读循环里：上面的容量检查之后，TCP 握手（不经这项检查、在自己的协程里入队）
		// 可能先占掉最后一格。Accept 积压满时不能阻塞，否则所有 Session 的 UDP 都停住。
		select {
		case l.accepts <- conn:
		default:
			conn.closeWith(net.ErrClosed)
		}
	}
}

var _ net.Listener = (*Listener)(nil)
var _ net.Conn = (*Conn)(nil)
