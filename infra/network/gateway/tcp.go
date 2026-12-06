// TCP 接入共用运行实现；业务协议与部署接线由调用方注入。
package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/wsconn"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	"golang.org/x/time/rate"
)

// TCPDispatch 由本地 ProtocolRegistry 或 Gate forwarder 注入。它只接原始完整包；
// 业务解码和 Entity local 锁仍属于 Game 的正式 Sender/Nest 调用链。
type TCPDispatch func(context.Context, Session, uint32, uint32, wire.PayloadKind, []byte) (any, error)

// ConnectionSession 仅供接入基础设施使用，业务端点仍使用最小的 Session。
// 每连接随机 nonce 不来自客户端。写入只接受完整包，复用唯一的 socket 写临界区。
// Admission 是连接被接受时取得的序号（本进程内严格递增、从 1 开始），同一 SessionID 的新旧以它为准：
// 嵌入 TCP 在 registerSession 比较，独立 Gate 把它带进 Bind，由 Game 的绑定表在同一 Gate 实例内比较。
// Generation 是客户端在认证帧里带来的连接代号（wire.EncodeAuth，没带为 0）；独立 Gate 把它带进 Bind，Game 只在
// 同一 SessionID 的两条连接来自不同 Gate 实例、接受序号不可比较时用它判新旧（GATEWAY §3）。
type ConnectionSession interface {
	Session
	ConnectionID() string
	Admission() uint64
	Generation() uint64
	WritePacket(context.Context, uint32, uint32, wire.PayloadKind, bool, []byte) error
}

// connectionAdmissions 给本进程所有 TCPServer 接受的连接统一编号。按进程而不是按监听计数，独立 Gate 带进 Bind 的
// 序号在同一 Gate 实例（同一进程代际）内就总是可比较的，不依赖一个 Gate 只挂一个监听。
var connectionAdmissions atomic.Uint64

// TCPHandshake 让独立 Gate 在同一个握手预算内完成 Bind → ACK → Activate。
// Closed 必须快速返回，通知丢失由绑定租期兜底，不能阻塞连接排空。
type TCPHandshake interface {
	BeforeACK(context.Context, ConnectionSession, string) error
	AfterACK(context.Context, ConnectionSession) error
	Closed(ConnectionSession)
}

func (server *TCPServer) ConnectHandshake(hooks TCPHandshake) error {
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.started {
		return errors.New("player tcp: handshake connected after start")
	}
	if server.handshake != nil {
		return errors.New("player tcp: handshake already connected")
	}
	if hooks == nil {
		return errors.New("player tcp: handshake is nil")
	}
	server.handshake = hooks
	return nil
}

// TCPResponse 是已经编码的外部 PB 响应；业务类型通过 TCPReply 显式转换。
type TCPResponse struct {
	MessageID uint32
	Sequence  uint32
	Payload   []byte
}

type TCPReply interface{ TCPResponse() *TCPResponse }

func (reply *TCPResponse) TCPResponse() *TCPResponse { return reply }

// ConnectRuntime 仅在监听开始前接线。Server 与 Runtime 在整个连接寿命中配对，
// Stop 超时保留实例，真实排空后才结束关闭通知。
func (server *TCPServer) ConnectRuntime(runtime *TCPRuntime) error {
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.started {
		return errors.New("player tcp: runtime connected after start")
	}
	if runtime == nil {
		return errors.New("player tcp: runtime is nil")
	}
	if server.transport != nil && server.transport != runtime {
		return errors.New("player tcp: server already has a runtime")
	}
	if owner := runtime.owner.Load(); owner != server && !runtime.owner.CompareAndSwap(nil, server) {
		return errors.New("player tcp: runtime already belongs to another server")
	}
	server.transport = runtime
	return nil
}

func (server *TCPServer) Addr() net.Addr {
	server.mu.RLock()
	defer server.mu.RUnlock()
	if server.listener == nil {
		return nil
	}
	return server.listener.Addr()
}

type Authenticator interface {
	Authenticate(context.Context, string, net.Addr) (Principal, error)
}

type AuthenticatorFunc func(context.Context, string, net.Addr) (Principal, error)

func (fn AuthenticatorFunc) Authenticate(ctx context.Context, token string, remote net.Addr) (Principal, error) {
	return fn(ctx, token, remote)
}

type TCPServer struct {
	config   TCPConfig
	dispatch TCPDispatch
	// transport is the application-facing TCPRuntime this server feeds tcpSession
	// lifecycle events into. It is set by the Mod before the server starts
	// accepting, and nil in a test that builds a TCPServer directly.
	transport     *TCPRuntime
	authenticator Authenticator
	handshake     TCPHandshake

	mu              sync.RWMutex
	listener        net.Listener
	quic            net.Listener
	dual            net.Listener
	webSocket       net.Listener // TCPConfig.WebSocket 开着时的 WebSocket 监听（wsconn.Listener）
	ctx             context.Context
	cancel          context.CancelFunc
	connections     map[net.Conn]struct{}
	ipConnections   map[string]int
	sessions        map[string]*tcpSession
	playerSessions  map[int64]map[string]*tcpSession
	connectionSlots chan struct{}
	handshakeSlots  chan struct{}
	wait            sync.WaitGroup
	payloadPool     sync.Pool
	// outbound 是全进程出站驻留预算，本服务器的全部连接共用（tcpSession.enqueue 预留、writeLoop 归还）。
	outbound *outboundBudget
	stopping bool
	started  bool
}

func NewTCPServer(config TCPConfig, dispatch TCPDispatch, authenticator Authenticator) (*TCPServer, error) {
	if dispatch == nil {
		return nil, errors.New("player tcp: runtime is nil")
	}
	if authenticator == nil {
		return nil, errors.New("player tcp: authenticator is nil")
	}
	// 未显式声明请求预算时采用当前默认值；登录预算不得超过整条 dispatch 预算。
	if config.DispatchTimeout == 0 {
		config.DispatchTimeout = defaultDispatchTimeout
	}
	if config.LoginTimeout == 0 {
		config.LoginTimeout = min(defaultLoginTimeout, config.DispatchTimeout)
	}
	if config.OutboundResidentBytes == 0 {
		config.OutboundResidentBytes = defaultOutboundResidentBytes
	}
	if err := ValidateTCPConfig(config); err != nil {
		return nil, err
	}
	server := &TCPServer{
		config: config, dispatch: dispatch, authenticator: authenticator,
		connections:     make(map[net.Conn]struct{}),
		ipConnections:   make(map[string]int),
		sessions:        make(map[string]*tcpSession),
		playerSessions:  make(map[int64]map[string]*tcpSession),
		connectionSlots: make(chan struct{}, config.MaxConnections),
		handshakeSlots:  make(chan struct{}, config.MaxHandshakes),
		outbound:        &outboundBudget{limit: config.OutboundResidentBytes},
	}
	server.payloadPool.New = func() any { return make([]byte, 4096) }
	return server, nil
}

func (server *TCPServer) Start() error {
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.started {
		return errors.New("player tcp: server cannot be restarted")
	}
	listener, err := net.Listen("tcp", server.config.Addr)
	if err != nil {
		return fmt.Errorf("player tcp: listen %s: %w", server.config.Addr, err)
	}
	// 任一可选监听开启失败时，一起回收已经打开的端口，调用方可以修正配置后重试。
	var webSocket, dual, quic net.Listener
	defer func() {
		if !server.started {
			closeListeners(listener, webSocket, dual, quic)
		}
	}()
	if server.config.WebSocket.Addr != "" {
		opened, err := wsconn.Listen(server.config.WebSocket.Addr, server.webSocketConfig())
		if err != nil {
			return fmt.Errorf("player websocket: listen: %w", err)
		}
		webSocket = opened
	}
	if server.config.Dual.Addr != "" {
		opened, err := dualconn.Listen(server.config.Dual)
		if err != nil {
			return fmt.Errorf("player dual: listen: %w", err)
		}
		dual = opened
	}
	if cfg := server.config.QUIC; cfg.Addr != "" {
		tlsConfig, err := cfg.tlsConfig()
		if err != nil {
			return fmt.Errorf("player QUIC: TLS: %w", err)
		}
		opened, err := dualconn.ListenQUIC(cfg.DualConfig, tlsConfig)
		if err != nil {
			return fmt.Errorf("player QUIC: listen: %w", err)
		}
		quic = opened
	}
	server.dual, server.quic = dual, quic
	server.ctx, server.cancel = context.WithCancel(context.Background())
	server.listener = listener
	server.webSocket = webSocket
	server.stopping = false
	server.started = true
	if server.transport != nil {
		server.transport.startLifecycle()
		server.transport.server.Store(server)
	}
	metrics.SetGauge("player_tcp_connections", nil, 0)
	server.wait.Add(1)
	go server.acceptLoop(listener)
	if quic != nil {
		server.wait.Add(1)
		go server.acceptLoop(quic)
		slog.Info("player QUIC listener started", "addr", quic.Addr().String())
	}
	if dual != nil {
		server.wait.Add(1)
		go server.acceptLoop(dual)
		slog.Info("player dual listener started", "addr", dual.Addr().String())
	}
	slog.Info("player tcp listener started", "addr", listener.Addr().String(), "max_connections", server.config.MaxConnections)
	if webSocket != nil {
		server.wait.Add(1)
		go server.acceptLoop(webSocket)
		slog.Info("player websocket listener started", "addr", webSocket.Addr().String(), "path", server.config.WebSocket.path())
	}
	return nil
}

// webSocketConfig 是 WebSocket 监听的接入规则：单条消息上限是一个最大帧，升级请求的期限是握手期限。
func (server *TCPServer) webSocketConfig() wsconn.Config {
	return wsconn.Config{
		Path:             server.config.WebSocket.path(),
		AllowedOrigins:   server.config.WebSocket.Origins(),
		TrustedProxies:   server.config.WebSocket.Proxies(),
		MaxMessageBytes:  int64(server.config.MaxPayloadBytes) + headerSize,
		HandshakeTimeout: server.config.HandshakeTimeout,
		Rejected: func(_ *http.Request, err error) {
			reason := "upgrade"
			if errors.Is(err, wsconn.ErrOriginRejected) {
				reason = "origin"
			}
			metrics.IncCounter("player_tcp_websocket_rejected_total", map[string]string{"reason": reason}, 1)
		},
		// 对端是可信代理却取不出客户端地址：这条连接按代理的地址计数（更严）。持续增长多半是负载均衡没加 X-Forwarded-For。
		ForwardedFallback: func(request *http.Request, reason string) {
			metrics.IncCounter("player_tcp_websocket_forwarded_fallback_total", map[string]string{"reason": reason}, 1)
			slog.Debug("player websocket: trusted proxy sent no usable X-Forwarded-For; counting the connection on the proxy's address",
				"peer", request.RemoteAddr, "reason", reason)
		},
	}
}

// WebSocketAddr 是 WebSocket 监听的实际地址；没开或未启动时为 nil。
func (server *TCPServer) WebSocketAddr() net.Addr {
	server.mu.RLock()
	defer server.mu.RUnlock()
	if server.webSocket == nil {
		return nil
	}
	return server.webSocket.Addr()
}

// Stop closes the listener and every connection, then waits within ctx for
// the accept loop and connection goroutines to return. The first call does
// the closing; a call after a ctx that ended first only waits again, so it
// reports success only once everything has actually returned. Stop on a
// server that never started returns nil.
func (server *TCPServer) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	server.mu.Lock()
	listeners := []net.Listener{server.listener, server.webSocket, server.dual, server.quic}
	cancel := server.cancel
	server.listener, server.webSocket, server.dual, server.quic, server.cancel = nil, nil, nil, nil, nil
	server.stopping = true
	if server.transport != nil {
		server.transport.server.CompareAndSwap(server, nil)
	}
	started := server.started
	if cancel != nil {
		cancel()
	}
	connections := make([]net.Conn, 0, len(server.connections))
	for connection := range server.connections {
		connections = append(connections, connection)
	}
	server.mu.Unlock()
	if !started {
		return nil
	}
	closeListeners(listeners...)
	for _, connection := range connections {
		_ = connection.Close()
	}
	done := make(chan struct{})
	go func() { server.wait.Wait(); close(done) }()
	select {
	case <-done:
		if server.transport != nil {
			return server.transport.stopLifecycleContext(ctx)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("player tcp: shutdown: %w", ctx.Err())
	}
}

func (server *TCPServer) acceptLoop(listener net.Listener) {
	defer server.wait.Done()
	backoff := 5 * time.Millisecond
	for {
		connection, err := listener.Accept()
		if err != nil {
			if server.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Error("player tcp accept", "err", err)
			timer := time.NewTimer(backoff)
			select {
			case <-server.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if backoff < time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 5 * time.Millisecond
		select {
		case server.connectionSlots <- struct{}{}:
			server.mu.Lock()
			if server.stopping || server.ctx.Err() != nil {
				server.mu.Unlock()
				<-server.connectionSlots
				_ = connection.Close()
				return
			}
			// 按 IP 计数的键是客户端地址：WebSocket 连接经可信代理时是 X-Forwarded-For 取出的地址（wsconn.Conn.RemoteAddr）。
			host := remoteHost(connection.RemoteAddr())
			if server.ipConnections[host] >= server.config.MaxConnectionsPerIP {
				server.mu.Unlock()
				<-server.connectionSlots
				metrics.IncCounter("player_tcp_connection_rejected_total", map[string]string{"reason": "per_ip"}, 1)
				// 客户端地址与 TCP 对端地址一起写：经负载均衡时看得出是哪个代理转来的哪个客户端。
				slog.Debug("player tcp connection rejected: per-IP connection limit reached",
					"client", host, "peer", peerAddr(connection), "limit", server.config.MaxConnectionsPerIP)
				_ = connection.Close()
				continue
			}
			server.connections[connection] = struct{}{}
			server.ipConnections[host]++
			server.wait.Add(1)
			server.mu.Unlock()
			// 接受序号在连接登记进连接表后、启动服务协程前取得：同一 SessionID 的新旧以它为准（registerSession、Bind）。
			go server.serveConnection(connection, connectionAdmissions.Add(1))
		default:
			metrics.IncCounter("player_tcp_connection_rejected_total", nil, 1)
			_ = connection.Close()
		}
	}
}

// serveConnection 服务一条已接受的连接：取得握手槽 → 认证 → BeforeACK 与 ack → 注册会话 → AfterACK →
// 归还握手槽 → 读循环按序分发请求。admission 是 acceptLoop 给的接受序号（connectionAdmissions），注册时据此判断同一 SessionID 的新旧；
// 同一 SessionID 已登记的是更晚接受的连接时，本连接在 ack 之后被拒登记、直接结束。
//
// 资源所有权：连接槽、连接表与按 IP 计数、wait 由 acceptLoop 取得，这里在返回时归还。握手槽从取得起持有到
// AfterACK 完成（handshakeHeld），中途返回由 defer 归还。会话创建后，返回时先从查找表移除（已注册时，之后的推送
// 找不到它）、再关闭会话并等写协程退出、然后发布关闭事件（已注册时）并通知 handshake.Closed。
func (server *TCPServer) serveConnection(connection net.Conn, admission uint64) {
	defer func() {
		if value := recover(); value != nil {
			_ = connection.Close()
			reportBoundaryPanic(func(context.Context, any) {
				slog.Error("player tcp callback panicked", "panic", value, "stack", string(debug.Stack()))
			}, context.Background(), value)
		}
	}()
	defer server.wait.Done()
	defer func() { <-server.connectionSlots }()
	metrics.AddGauge("player_tcp_connections", nil, 1)
	defer metrics.AddGauge("player_tcp_connections", nil, -1)
	defer server.forgetConnection(connection)
	tuneTCPConnection(connection)
	// connectionCtx is this connection's lifetime: the server stopping or the
	// tcpSession closing (a replacing login, CloseSessions, a network error) ends
	// it, and with it whatever request the connection is still running.
	connectionCtx, cancel := context.WithCancelCause(server.ctx)
	defer cancel(ErrSessionClosed)
	handshakeCtx, handshakeCancel := context.WithTimeout(connectionCtx, server.config.HandshakeTimeout)
	defer handshakeCancel()
	if !server.acquireHandshakeSlot(connectionCtx, handshakeCtx, connection) {
		_ = connection.Close()
		return
	}
	handshakeHeld := true
	defer func() {
		if handshakeHeld {
			<-server.handshakeSlots
		}
	}()
	authFrame, release, principal, generation, ok := server.authenticateConnection(handshakeCtx, connection)
	if !ok {
		return
	}
	session := newTCPSession(connectionCtx, cancel, connection, principal, server.config, server.outbound)
	session.admission = admission
	session.generation = generation
	registered := false
	defer func() { server.closeConnectionSession(session, registered) }()
	if !server.acknowledgeHandshake(handshakeCtx, session, authFrame, release) {
		return
	}
	if !server.registerSession(session) {
		return
	}
	registered = true
	defer server.forgetSession(session)
	if server.handshake != nil {
		if err := server.handshake.AfterACK(handshakeCtx, session); err != nil || handshakeCtx.Err() != nil {
			return
		}
	}
	handshakeCancel()
	<-server.handshakeSlots
	handshakeHeld = false
	server.readRequests(connectionCtx, connection, session, principal.PlayerID, authFrame.sequence)
}

// forgetConnection 把连接移出连接表并减少它所属 IP 的计数（acceptLoop 登记的反操作）。
func (server *TCPServer) forgetConnection(connection net.Conn) {
	server.mu.Lock()
	delete(server.connections, connection)
	host := remoteHost(connection.RemoteAddr())
	if server.ipConnections[host] <= 1 {
		delete(server.ipConnections, host)
	} else {
		server.ipConnections[host]--
	}
	server.mu.Unlock()
}

// tuneTCPConnection 为玩家 TCP 连接打开保活并关闭 Nagle。
func tuneTCPConnection(connection net.Conn) {
	if tcpConnection, ok := connection.(*net.TCPConn); ok {
		_ = tcpConnection.SetKeepAlive(true)
		_ = tcpConnection.SetKeepAlivePeriod(30 * time.Second)
		_ = tcpConnection.SetNoDelay(true)
	}
}

// acquireHandshakeSlot 把读截止时间设为握手截止时间，并在握手期限内排队取得握手槽。返回 false 时没有取得槽，
// 调用方关闭连接。
func (server *TCPServer) acquireHandshakeSlot(connectionCtx, handshakeCtx context.Context, connection net.Conn) bool {
	handshakeDeadline, _ := handshakeCtx.Deadline()
	if err := connection.SetReadDeadline(handshakeDeadline); err != nil {
		return false
	}
	select {
	case server.handshakeSlots <- struct{}{}:
		return true
	case <-connectionCtx.Done():
		return false
	case <-handshakeCtx.Done():
		metrics.IncCounter("player_tcp_auth_failure_total", map[string]string{"reason": "handshake_capacity"}, 1)
		return false
	}
}

// authenticateConnection 读取并校验认证帧，交给 authenticator 认证。成功时返回认证帧（载荷已换成票据原文）、它的
// 缓冲归还函数（由调用方在 BeforeACK 之后归还）与客户端带来的连接代号（没带为 0）；失败时已在这里关闭连接并归还
// 缓冲，ok 为 false。
func (server *TCPServer) authenticateConnection(handshakeCtx context.Context, connection net.Conn) (authFrame frame, release func(), principal Principal, generation uint64, ok bool) {
	authFrame, release, err := server.readFrameLimit(connection, server.config.MaxHandshakeBytes)
	if err != nil {
		metrics.IncCounter("player_tcp_frame_error_total", nil, 1)
		_ = connection.Close()
		return frame{}, nil, Principal{}, 0, false
	}
	if authFrame.flags != 0 || authFrame.messageID != 0 || authFrame.sequence == 0 || len(authFrame.payload) == 0 {
		metrics.IncCounter("player_tcp_auth_failure_total", nil, 1)
		release()
		_ = connection.Close()
		return frame{}, nil, Principal{}, 0, false
	}
	// 剥掉连接代号信封（wire.DecodeAuth）：Authenticator 与独立 Gate 转给 Game 的 Bind 只看到票据原文。
	ticket, generation, err := wire.DecodeAuth(authFrame.payload)
	if err != nil {
		metrics.IncCounter("player_tcp_auth_failure_total", nil, 1)
		release()
		_ = connection.Close()
		return frame{}, nil, Principal{}, 0, false
	}
	authFrame.payload = ticket
	principal, err = server.authenticator.Authenticate(handshakeCtx, string(ticket), connection.RemoteAddr())
	if err != nil || !principal.Authenticated() || handshakeCtx.Err() != nil {
		metrics.IncCounter("player_tcp_auth_failure_total", nil, 1)
		_ = connection.Close()
		release()
		return frame{}, nil, Principal{}, 0, false
	}
	return authFrame, release, principal, generation, true
}

// closeConnectionSession 在连接返回时关闭会话、等它的 writeLoop 退出（关闭 socket 会打断正在进行的写），
// 已注册的会话随后发布关闭事件，最后通知 handshake.Closed；连接槽与 Stop 的排空因此也覆盖出站写协程。
// 关闭事件必须在写协程退出之后：writeLoop 退出时才把这条连接排队与在途的字节还给全进程驻留预算
// （releaseOutbound），订阅方收到关闭时预算已归还，不会紧接着因为一条已经关闭的连接被拒（GATEWAY §4）。
func (server *TCPServer) closeConnectionSession(session *tcpSession, registered bool) {
	_ = session.Close(ErrSessionClosed)
	if session.writerDone != nil {
		<-session.writerDone
	}
	if registered {
		server.publishSessionClosed(session)
	}
	if server.handshake != nil {
		server.handshake.Closed(session)
	}
}

// acknowledgeHandshake 执行 BeforeACK、归还认证帧缓冲，然后写回 ack（序号沿用认证帧）。返回 false 表示握手
// 没有完成，调用方结束连接。
func (server *TCPServer) acknowledgeHandshake(handshakeCtx context.Context, session *tcpSession, authFrame frame, release func()) bool {
	var err error
	if server.handshake != nil {
		err = server.handshake.BeforeACK(handshakeCtx, session, string(authFrame.payload))
	}
	release()
	if err != nil || handshakeCtx.Err() != nil {
		return false
	}
	if err := session.writeFrame(handshakeCtx, 0, 0, authFrame.sequence, nil); err != nil {
		return false
	}
	// Dual 的实时 AUTH 与恢复数据在独立通道排队。先确认 AUTH 已到对端，
	// 再向并发推送方注册 Session、开放 AfterACK 追帧。TCP/WebSocket 写入已保证顺序。
	if transport, ok := session.connection.(interface{ FlushRealtimeWrites(context.Context) error }); ok {
		return transport.FlushRealtimeWrites(handshakeCtx) == nil
	}
	return true
}

// readRequests 是握手完成后的读循环：同一连接上的请求按到达顺序同步处理（不为每个请求开 goroutine）。
// 序号必须严格递增；心跳也消耗限流令牌。任何读、校验、分发或写回失败都结束循环，由 serveConnection 收尾。
func (server *TCPServer) readRequests(connectionCtx context.Context, connection net.Conn, session *tcpSession, playerID int64, lastSequence uint32) {
	var limiter *rate.Limiter
	if server.config.RequestRate > 0 {
		limiter = rate.NewLimiter(rate.Limit(server.config.RequestRate), server.config.RequestBurst)
	}
	for {
		if err := connection.SetReadDeadline(time.Now().Add(server.config.IdleTimeout)); err != nil {
			return
		}
		request, releasePayload, err := server.readFrame(connection)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				metrics.IncCounter("player_tcp_frame_error_total", nil, 1)
			}
			return
		}
		if (request.flags != 0 && request.flags != flagLockstep) || request.sequence == 0 || int32(request.sequence-lastSequence) <= 0 {
			metrics.IncCounter("player_tcp_frame_error_total", nil, 1)
			releasePayload()
			return
		}
		lastSequence = request.sequence
		// 心跳也消耗令牌，防止保活帧绕过每连接限流；同一读循环内保持顺序。
		if limiter != nil && !limiter.Allow() {
			metrics.IncCounter("player_tcp_rate_limited_total", nil, 1)
			// 客户端只会看到连接断开（EOF），这一行让运维能按玩家查到原因；客户端造成的断开只记 Debug，不能被刷成 Warn。
			slog.Debug("player tcp rate limit exceeded, closing connection", "player_id", playerID, "sequence", request.sequence,
				"request_rate", server.config.RequestRate, "request_burst", server.config.RequestBurst)
			releasePayload()
			return
		}
		if request.messageID == 0 {
			if !server.answerHeartbeat(connectionCtx, session, request, releasePayload) {
				return
			}
			continue
		}
		if !server.dispatchRequest(connectionCtx, session, playerID, request, releasePayload) {
			return
		}
	}
}

// answerHeartbeat 处理已认证控制帧，不进入 Nest。校时返回 Gate 的 UTC 时间，
// 不是任意 Game/场景的业务时钟；跨主机使用前必须确认时钟域一致。
func (server *TCPServer) answerHeartbeat(connectionCtx context.Context, session *tcpSession, request frame, releasePayload func()) bool {
	received := time.Now().UnixNano()
	valid := request.flags == 0 && server.config.HeartbeatEnabled
	var reply []byte
	if len(request.payload) != 0 {
		valid = valid && string(request.payload) == "RCN1"
		if valid {
			reply = make([]byte, 20)
			copy(reply, "RCN1")
			binary.BigEndian.PutUint64(reply[4:12], uint64(received))
			binary.BigEndian.PutUint64(reply[12:20], uint64(time.Now().UnixNano()))
		}
	}
	releasePayload()
	if !valid {
		metrics.IncCounter("player_tcp_frame_error_total", nil, 1)
		return false
	}
	return session.writeQueued(connectionCtx, 0, 0, request.sequence, reply) == nil
}

// dispatchRequest 在分发预算内处理一个请求并写回应答。返回 false 时调用方结束连接。
//
// One request, one deadline. Without it a handler
// waiting on something that never finishes — a cold load behind a
// projection that keeps failing — held this goroutine, this socket's
// reads and the connection slot until the process stopped. The read
// loop is synchronous on purpose (per-connection order, no goroutine
// per request); the deadline is what keeps that from being unbounded.
// It bounds waiting, not work: a request the handler already had
// admitted is not undone by it.
func (server *TCPServer) dispatchRequest(connectionCtx context.Context, session *tcpSession, playerID int64, request frame, releasePayload func()) bool {
	// 同步 handler 的响应可以引用请求载荷（包括子切片）。等回复写完或失败后
	// 才归还读池，避免其他连接在 writeQueued 直写或复制入队前覆写这块内存。
	defer releasePayload()
	dispatchStarted := time.Now()
	dispatchCtx, cancelDispatch := context.WithTimeout(connectionCtx, server.config.DispatchTimeout)
	response, dispatchErr := server.dispatch(dispatchCtx, session, request.messageID, request.sequence, wire.PayloadKind((request.flags>>1)&3), request.payload)
	overBudget := errors.Is(dispatchCtx.Err(), context.DeadlineExceeded)
	cancelDispatch()
	metrics.ObserveDuration("player_tcp_dispatch_duration", nil, time.Since(dispatchStarted))
	if overBudget {
		metrics.IncCounter("player_tcp_dispatch_timeout_total", nil, 1)
	}
	if dispatchErr != nil {
		metrics.IncCounter("player_tcp_dispatch_error_total", nil, 1)
		slog.Warn("player tcp dispatch failed", "player_id", playerID, "message_id", request.messageID, "sequence", request.sequence, "over_budget", overBudget, "err", dispatchErr)
		return false
	}
	// The answer goes out on the connection's context, not the request's:
	// a handler that finished at its deadline is reporting what happened,
	// and dropping that report would leave the client guessing.
	if response != nil {
		if err := session.replyWritten(connectionCtx, response); err != nil {
			return false
		}
	}
	return true
}

// registerSession 把会话登记为它的 SessionID 的当前连接，并关闭被替换的上一条连接；返回 false 表示没有登记。
//
// 同一 SessionID 的新旧按连接被接受的先后（admission）定，不按握手完成的先后：已登记的是更晚接受的连接时，
// 本连接是一次迟到完成的旧登录（客户端放弃这次握手后已经重连，或认证慢于新连接），不登记、不关闭任何人，由调用方
// 结束它；若让后登记者胜出，这次旧登录会把正在服务的新连接关掉。判定与写入在同一把锁里，两条连接无论怎样交错，
// 留下的都是接受得更晚的那条。admission 为 0（包内测试直接登记）时退化为后登记者胜出。
func (server *TCPServer) registerSession(current *tcpSession) bool {
	server.mu.Lock()
	previous := server.sessions[current.principal.SessionID]
	if previous != nil && previous != current && previous.admission > current.admission {
		server.mu.Unlock()
		slog.Debug("player tcp: a login finished after a newer connection of the same session; closing it",
			"player_id", current.principal.PlayerID, "session_id", current.principal.SessionID)
		return false
	}
	server.sessions[current.principal.SessionID] = current
	byPlayer := server.playerSessions[current.principal.PlayerID]
	if byPlayer == nil {
		byPlayer = make(map[string]*tcpSession)
		server.playerSessions[current.principal.PlayerID] = byPlayer
	}
	byPlayer[current.principal.SessionID] = current
	server.mu.Unlock()
	if previous != nil && previous != current {
		_ = previous.Close(ErrSessionClosed)
	}
	return true
}

// publishSessionClosed says, once and asynchronously, that a registered
// connection is gone. Everything that maintains an "online" set needs this,
// and the alternative — noticing by failing to push — never fires if nothing
// tries. It runs from closeConnectionSession after the writer exited, so the
// connection's resident outbound bytes are already returned.
func (server *TCPServer) publishSessionClosed(current *tcpSession) {
	if server.transport != nil {
		server.transport.publishClosed(TCPSessionClosed{PlayerID: current.principal.PlayerID, SessionID: current.principal.SessionID, ConnectionID: current.nonce})
	}
}

// forgetSession takes a tcpSession out of the lookup maps, if it is still the
// one registered under its id. It is the only place that does; the tcpSession's
// close event is published by publishSessionClosed, once, from the connection's
// own teardown.
func (server *TCPServer) forgetSession(current *tcpSession) {
	server.mu.Lock()
	if server.sessions[current.principal.SessionID] == current {
		delete(server.sessions, current.principal.SessionID)
	}
	if byPlayer := server.playerSessions[current.principal.PlayerID]; byPlayer != nil {
		if byPlayer[current.principal.SessionID] == current {
			delete(byPlayer, current.principal.SessionID)
		}
		if len(byPlayer) == 0 {
			delete(server.playerSessions, current.principal.PlayerID)
		}
	}
	server.mu.Unlock()
}

// dropBrokenSession closes a connection a push could not be written to.
// It is forgotten first, so the push's caller already sees
// it gone (ActiveSessions, the next push); closing the socket then ends its
// read loop, whose teardown releases the connection slot and the per-IP count
// and publishes the session-close event — the same single release path as any
// other disconnect.
func (server *TCPServer) dropBrokenSession(current *tcpSession, cause error) {
	server.forgetSession(current)
	metrics.IncCounter("player_tcp_push_closed_total", nil, 1)
	slog.Debug("player tcp: closing a connection that could not take a push", "player_id", current.principal.PlayerID, "session_id", current.principal.SessionID, "err", cause)
	_ = current.Close(fmt.Errorf("%w: push not written: %w", ErrSessionClosed, cause))
}

// pushPlayer queues one frame on every connection of the player; it never waits
// for a socket (each connection's writeLoop writes it, see tcpSession.enqueue).
//
// A connection that cannot take the frame — already closed, or its outbound
// queue full because the client stopped reading — is closed and forgotten
// (dropBrokenSession), so it does not stay registered failing every push until
// its read loop notices. A frame the writeLoop later fails to write closes that
// connection the same way. The push is a success if another connection took
// it: the player is reachable, and the closed connection's client has to
// reconnect anyway. It fails when no connection took it (all of them are closed
// by then), and when a connection refused it before queueing (context already
// done, payload too large, the process outbound budget exhausted —
// ErrResidentBudgetExhausted) — that is not the connection's fault, so nothing is
// closed and the caller learns the frame did not go out everywhere.
func (server *TCPServer) pushPlayer(ctx context.Context, playerID int64, messageID uint32, payload []byte) error {
	return server.pushPlayerKind(ctx, playerID, messageID, payload, 0)
}

func (server *TCPServer) pushPlayerKind(ctx context.Context, playerID int64, messageID uint32, payload []byte, kind byte) error {
	if messageID == 0 {
		return fmt.Errorf("%w: push message id is zero", errInvalidFrame)
	}
	server.mu.RLock()
	byPlayer := server.playerSessions[playerID]
	sessions := make([]*tcpSession, 0, len(byPlayer))
	for _, current := range byPlayer {
		sessions = append(sessions, current)
	}
	server.mu.RUnlock()
	// Counted apart from push errors: a push to a player with no tcpSession is the
	// "who is still addressing a gone player" signal, and it used to leave no trace.
	if len(sessions) == 0 {
		metrics.IncCounter("player_tcp_push_no_session_total", nil, 1)
		return fmt.Errorf("%w: player %d", ErrSessionNotFound, playerID)
	}
	var joined error
	delivered, refused := 0, false
	for _, current := range sessions {
		err := current.pushKind(ctx, messageID, payload, kind)
		switch {
		case err == nil:
			delivered++
			continue
		case errors.Is(err, errConnectionBroken):
			server.dropBrokenSession(current, err)
		default:
			refused = true
		}
		joined = errors.Join(joined, fmt.Errorf("tcpSession %s: %w", current.principal.SessionID, err))
	}
	if delivered > 0 {
		metrics.IncCounter("player_tcp_push_total", nil, int64(delivered))
	}
	if joined == nil {
		return nil
	}
	metrics.IncCounter("player_tcp_push_error_total", nil, 1)
	if delivered > 0 && !refused {
		return nil
	}
	return joined
}

func (server *TCPServer) pushSession(ctx context.Context, sessionID string, messageID uint32, payload []byte) error {
	return server.pushSessionKind(ctx, sessionID, messageID, payload, 0)
}

func (server *TCPServer) pushSessionKind(ctx context.Context, sessionID string, messageID uint32, payload []byte, kind byte) error {
	return server.pushOneSession(ctx, sessionID, messageID, payload, kind, false)
}

// pushSessionWritten 与 pushSessionKind 相同，但入队后等这一帧写出（tcpSession.pushWritten）；
// 只给 Lockstep 追帧页这类可以阻塞的调用方。连接坏了照样注销；ctx 结束只是不再等，不关闭连接。
func (server *TCPServer) pushSessionWritten(ctx context.Context, sessionID string, messageID uint32, payload []byte, kind byte) error {
	return server.pushOneSession(ctx, sessionID, messageID, payload, kind, true)
}

func (server *TCPServer) flushSessionWritten(ctx context.Context, sessionID string) error {
	server.mu.RLock()
	current := server.sessions[sessionID]
	server.mu.RUnlock()
	if current == nil {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	err := current.flushWritten(ctx)
	if errors.Is(err, errConnectionBroken) {
		server.dropBrokenSession(current, err)
	}
	return err
}

func (server *TCPServer) pushOneSession(ctx context.Context, sessionID string, messageID uint32, payload []byte, kind byte, written bool) error {
	if messageID == 0 {
		return fmt.Errorf("%w: push message id is zero", errInvalidFrame)
	}
	server.mu.RLock()
	current := server.sessions[sessionID]
	server.mu.RUnlock()
	if current == nil {
		metrics.IncCounter("player_tcp_push_no_session_total", nil, 1)
		return fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	var err error
	if written {
		err = current.pushWritten(ctx, messageID, payload, kind)
	} else {
		err = current.pushKind(ctx, messageID, payload, kind)
	}
	if err == nil {
		metrics.IncCounter("player_tcp_push_total", nil, 1)
		return nil
	}
	metrics.IncCounter("player_tcp_push_error_total", nil, 1)
	if errors.Is(err, errConnectionBroken) {
		server.dropBrokenSession(current, err)
	}
	return err
}

func (server *TCPServer) activeSessions(playerID int64) int {
	server.mu.RLock()
	defer server.mu.RUnlock()
	return len(server.playerSessions[playerID])
}

// connectionActive 报告 playerID 名下是否还登记着 nonce 为 connectionID 的会话。
func (server *TCPServer) connectionActive(playerID int64, connectionID string) bool {
	server.mu.RLock()
	defer server.mu.RUnlock()
	for _, current := range server.playerSessions[playerID] {
		if current.nonce == connectionID {
			return true
		}
	}
	return false
}

// closeSessions snapshots the player's sessions under the lock and closes
// them outside it: Close runs the connection's teardown, which ends up taking
// this same lock to unregister the tcpSession.
func (server *TCPServer) closeSessions(playerID int64, reason error) int {
	server.mu.RLock()
	byPlayer := server.playerSessions[playerID]
	targets := make([]*tcpSession, 0, len(byPlayer))
	for _, current := range byPlayer {
		targets = append(targets, current)
	}
	server.mu.RUnlock()
	// Counted by whether this call is the one that closed the tcpSession, not
	// by Close returning nil: Close returns the close reason, which is never
	// nil. A tcpSession another path already closed is not counted again.
	closed := 0
	for _, current := range targets {
		if current.close(reason) {
			closed++
		}
	}
	return closed
}

// peerAddr 是连接的 TCP 对端地址（日志用）：WebSocket 连接（wsconn.Conn）的 RemoteAddr 可能是转发的客户端地址，
// 对端另由 PeerAddr 给出；其余连接两者相同。
func peerAddr(connection net.Conn) string {
	address := connection.RemoteAddr()
	if forwarded, ok := connection.(interface{ PeerAddr() net.Addr }); ok {
		address = forwarded.PeerAddr()
	}
	if address == nil {
		return "unknown"
	}
	return address.String()
}

func remoteHost(address net.Addr) string {
	if address == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(address.String())
	if err == nil && host != "" {
		return host
	}
	return address.String()
}

// DualAddr 是 TCP/UDP 共端口的续传监听地址；没启用时返回 nil。
func (server *TCPServer) DualAddr() net.Addr {
	server.mu.RLock()
	defer server.mu.RUnlock()
	if server.dual == nil {
		return nil
	}
	return server.dual.Addr()
}

func closeListeners(listeners ...net.Listener) {
	for _, l := range listeners {
		if l != nil {
			_ = l.Close()
		}
	}
}

// QUICAddr 返回可选的 QUIC/TCP 双链路端点；未启动时返回 nil。
func (server *TCPServer) QUICAddr() net.Addr {
	server.mu.RLock()
	defer server.mu.RUnlock()
	if server.quic == nil {
		return nil
	}
	return server.quic.Addr()
}
